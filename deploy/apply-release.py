#!/usr/bin/env python3
"""Install verified CI service binaries in the active production site."""

import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time


PRODUCTION_NODE = "c2ln7"
SERVICES = ("satellited", "satellite-data-downloader", "satellite-checksum-sidecar")


def digest(path):
    sha = hashlib.sha256()
    with path.open("rb") as stream:
        for block in iter(lambda: stream.read(1 << 20), b""):
            sha.update(block)
    return sha.hexdigest()


def bundle_digests(bundle, revision):
    manifest_path = bundle / "build-manifest.json"
    manifest = json.loads(manifest_path.read_text())
    if manifest["schema"] != 1 or manifest["target_sha"] != revision:
        raise ValueError("Staged manifest does not match the requested commit")
    checksums = (bundle / "SHA256SUMS").read_text().splitlines()
    if checksums.count(digest(manifest_path) + "  build-manifest.json") != 1:
        raise ValueError("Staged manifest checksum does not match")
    assets = manifest["assets"]
    selected = {}
    for name in SERVICES:
        if name in assets:
            checksum = digest(bundle / name)
            if checksum != assets[name]["sha256"] or checksums.count(checksum + "  " + name) != 1:
                raise ValueError("Staged checksum does not match: " + name)
            selected[name] = checksum
    if not selected:
        raise ValueError("No service binaries in the staged release")
    return selected


def process_executables(ctl):
    rows = json.loads(subprocess.check_output(
        [str(ctl), "process", "list", "-o", "json"], timeout=5,
    ))
    if isinstance(rows, dict):
        rows = rows.get("data", rows.get("processes", []))
    return {row["name"]: Path("/proc") / str(row["pid"]) / "exe" for row in rows
            if row.get("status") == "Running" and isinstance(row.get("pid"), int) and row["pid"] > 1}


def check_health(runtime, name):
    args = ["curl", "--noproxy", "*", "-fsS", "--max-time", "3"]
    if name == "satellited":
        if not (runtime / "satellite-data/central.sock").is_socket():
            raise RuntimeError("Control plane socket is unavailable")
        args.append("http://127.0.0.1:8787/healthz")
    elif name == "satellite-data-downloader":
        args.extend(["--unix-socket", str(runtime / "satellite-data-downloader/downloader.sock"),
                     "http://localhost/healthz"])
    else:
        return
    if json.loads(subprocess.check_output(args, timeout=4)).get("status") != "ok":
        raise RuntimeError(name + " health check failed")


def check_running(ctl, runtime, expected):
    running = process_executables(ctl)
    for name, checksum in expected.items():
        if name not in running or digest(running[name]) != checksum:
            raise RuntimeError(name + " is not running the expected executable")
        check_health(runtime, name)


def restart(ctl, runtime, directory, name):
    # Process Compose waits through graceful shutdown before starting the
    # replacement. The checksum sidecar may use all 30 seconds.
    subprocess.run([str(ctl), "process", "restart", name], check=True, timeout=90)
    deadline = time.monotonic() + 50
    while time.monotonic() < deadline:
        try:
            executable = process_executables(ctl)[name]
            if executable.samefile(directory / name):
                check_health(runtime, name)
                return
        except (OSError, KeyError, RuntimeError, ValueError, subprocess.SubprocessError):
            pass
        time.sleep(1)
    raise RuntimeError(name + " did not become healthy with the new executable")


def point_release(link, target):
    with tempfile.TemporaryDirectory(prefix=".release-link-", dir=str(link.parent)) as scratch:
        next_link = Path(scratch) / "release"
        next_link.symlink_to(target)
        os.replace(str(next_link), str(link))


def install(bundle, selected, previous, releases, revision, expected):
    node = PRODUCTION_NODE.removeprefix("c2")
    directory = Path(tempfile.mkdtemp(prefix=f"satellite-{node}-ci-{revision[:12]}-", dir=str(releases)))
    try:
        for name, checksum in expected.items():
            source = bundle if name in selected else previous
            binary = directory / name
            shutil.copyfile(str(source / name), str(binary))
            binary.chmod(0o755)
            if digest(binary) != checksum:
                raise ValueError("Installed checksum does not match: " + name)
        for name in ("build-manifest.json", "SHA256SUMS"):
            shutil.copyfile(str(bundle / name), str(directory / ("ci-" + name)))
        (directory / "installed.SHA256SUMS").write_text("".join(
            expected[name] + "  " + name + "\n" for name in SERVICES
        ))
    except BaseException:
        shutil.rmtree(str(directory))
        raise
    return directory


def activate(bundle, revision, site, releases, runtime):
    selected = bundle_digests(bundle, revision)
    link, ctl = site / "release", site / "ctl"
    with (site / ".release-deploy.lock").open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RuntimeError("Another deployment holds the release lock")
        previous_link = os.readlink(str(link))
        previous = link.resolve(strict=True)
        releases = releases.resolve(strict=True)
        if previous.parent != releases:
            raise RuntimeError("Active release is outside the installed release directory")
        existing = {name: digest(previous / name) for name in SERVICES}
        check_running(ctl, runtime, existing)
        expected = {name: selected.get(name, existing[name]) for name in SERVICES}
        changed = [name for name in SERVICES if expected[name] != existing[name]]
        if not changed:
            print("Service binaries already active at", previous)
            return

        directory = install(bundle, selected, previous, releases, revision, expected)
        print("Activating", directory, "from", previous, flush=True)
        attempted = []
        try:
            point_release(link, directory)
            for name in changed:
                attempted.append(name)
                restart(ctl, runtime, directory, name)
            check_running(ctl, runtime, expected)
        except BaseException as error:
            if os.readlink(str(link)) == str(directory):
                print("Activation failed: {}. Restoring {}".format(error, previous), file=sys.stderr, flush=True)
                point_release(link, previous_link)
                for name in attempted:
                    try:
                        restart(ctl, runtime, previous, name)
                    except Exception as error:
                        print("Rollback restart failed for " + name + ": " + str(error), file=sys.stderr)
                check_running(ctl, runtime, existing)
                print("Previous release is healthy", file=sys.stderr)
            raise
        print("Active", revision, "restarted", ", ".join(changed))


def interrupted(number, _frame):
    raise RuntimeError("Deployment interrupted by signal " + str(number))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("bundle", type=Path)
    parser.add_argument("revision")
    args = parser.parse_args()
    if socket.gethostname().split(".", 1)[0] != PRODUCTION_NODE:
        parser.error(f"Run the installer on {PRODUCTION_NODE}")
    if not re.fullmatch(r"[0-9a-f]{40}", args.revision):
        parser.error("Expected a full commit SHA")
    signal.signal(signal.SIGHUP, interrupted)
    signal.signal(signal.SIGTERM, interrupted)
    home = Path.home()
    site = home / ".config" / f"{PRODUCTION_NODE}-satellite"
    runtime = Path(f"/tmp/{PRODUCTION_NODE}-satellite-{os.getuid()}")
    try:
        if not (site / "active").is_file():
            raise RuntimeError(f"The Satellite site on {PRODUCTION_NODE} is inactive")
        activate(args.bundle, args.revision, site, home / ".local/opt/satellite-data/releases", runtime)
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError) as error:
        sys.exit("deploy: " + str(error))


if __name__ == "__main__":
    main()
