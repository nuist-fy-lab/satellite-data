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
import struct
import subprocess
import sys
import tempfile
import time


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
        [*ctl, "process", "list", "-o", "json"], stderr=subprocess.PIPE, timeout=5,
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
    if json.loads(subprocess.check_output(args, stderr=subprocess.PIPE, timeout=4)).get("status") != "ok":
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
    subprocess.run([*ctl, "process", "restart", name], check=True, stderr=subprocess.PIPE, timeout=90)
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
    directory = Path(tempfile.mkdtemp(prefix=f"satellite-ci-{revision[:12]}-", dir=releases))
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


def activate(bundle, revision, site, template, releases, runtime, ctl):
    selected = bundle_digests(bundle, revision)
    link = site / "release"
    template_link = template / "release"
    with (site / ".release-deploy.lock").open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RuntimeError("Another deployment holds the release lock")
        previous_link = os.readlink(link)
        previous_template = os.readlink(template_link)
        previous = link.resolve(strict=True)
        releases = releases.resolve(strict=True)
        if previous.parent != releases or template_link.resolve(strict=True).parent != releases:
            raise RuntimeError("A release link points outside the installed release directory")
        existing = {name: digest(previous / name) for name in SERVICES}
        check_running(ctl, runtime, existing)
        expected = {name: selected.get(name, existing[name]) for name in SERVICES}
        changed = [name for name in SERVICES if expected[name] != existing[name]]
        current_manifest = previous / "ci-build-manifest.json"
        active_revision = json.loads(current_manifest.read_text()).get("target_sha") if current_manifest.is_file() else None
        if not changed and active_revision == revision:
            if template_link.resolve() != previous:
                point_release(template_link, previous)
            print("Release", revision, "is already active at", previous, "(verified; no restarts)", flush=True)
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
            point_release(template_link, directory)
        except BaseException as error:
            if os.readlink(link) == str(directory):
                print("Activation failed: {}. Restoring {}".format(error, previous), file=sys.stderr, flush=True)
                point_release(link, previous_link)
                try:
                    if os.readlink(template_link) == str(directory):
                        point_release(template_link, previous_template)
                finally:
                    for name in attempted:
                        try:
                            restart(ctl, runtime, previous, name)
                        except Exception as restart_error:
                            print(f"Rollback restart failed for {name}: {restart_error}", file=sys.stderr)
                    check_running(ctl, runtime, existing)
                print("Previous release is healthy", file=sys.stderr)
            raise
        print("Active", revision, "restarted", ", ".join(changed) or "none", flush=True)


def interrupted(number, _frame):
    raise RuntimeError("Deployment interrupted by signal " + str(number))


def process_environment(process):
    return dict(field.split(b"=", 1)
                for field in (process / "environ").read_bytes().split(b"\0") if b"=" in field)


def pool_site(home, job):
    allocation = home / ".local/state/infra-pool/jobs" / job
    node = socket.gethostname().split(".", 1)[0]
    recorded = (allocation / "allocation").read_text().strip().split("\t", 2)
    stack = allocation / "stack"
    if recorded[:2] != [job, node] or not (stack / "active").read_text().strip():
        raise RuntimeError("The selected infra-pool stack is inactive on this node")
    sites = [site for site in stack.glob("*-satellite") if (site / "release").is_symlink()]
    if len(sites) != 1:
        raise RuntimeError("Expected one Satellite site in the active infra-pool")
    return sites[0]


def pool_supervisor(job):
    control = Path(f"/tmp/infra-pool-{os.getuid()}/control.sock")
    with socket.socket(socket.AF_UNIX) as connection:
        connection.settimeout(5)
        connection.connect(str(control))
        peer = connection.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("3i"))
    pid, uid, _ = struct.unpack("3i", peer)
    process = Path("/proc") / str(pid)
    if uid != os.getuid() or process_environment(process).get(b"SLURM_JOB_ID") != job.encode():
        raise RuntimeError("Process Compose socket does not belong to the selected infra-pool")
    return [str(process / "exe"), "--unix-socket", str(control)]


def satellite_runtime(ctl, job):
    executable = process_executables(ctl).get("satellited")
    if executable is None:
        raise RuntimeError("satellited is not running in the selected infra-pool")
    env = process_environment(executable.parent)
    if env.get(b"SLURM_JOB_ID") != job.encode():
        raise RuntimeError("satellited belongs to a different Slurm allocation")
    runtime = Path(os.fsdecode(env.get(b"XDG_RUNTIME_DIR", b"")))
    if not runtime.is_absolute() or runtime.is_symlink() or not runtime.is_dir() or runtime.stat().st_uid != os.getuid():
        raise RuntimeError("satellited has no owner-controlled runtime directory")
    return runtime


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("bundle", type=Path)
    parser.add_argument("revision")
    args = parser.parse_args()
    job = os.environ.get("SLURM_JOB_ID", "")
    if not re.fullmatch(r"[0-9]+", job):
        parser.error("Run the installer inside the active infra-pool allocation")
    if not re.fullmatch(r"[0-9a-f]{40}", args.revision):
        parser.error("Expected a full commit SHA")
    signal.signal(signal.SIGHUP, interrupted)
    signal.signal(signal.SIGTERM, interrupted)
    service_home = Path.home()
    try:
        site = pool_site(service_home, job)
        ctl = pool_supervisor(job)
        runtime = satellite_runtime(ctl, job)
        activate(args.bundle, args.revision, site, service_home / ".config" / site.name,
                 service_home / ".local/opt/satellite-data/releases", runtime, ctl)
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError) as error:
        sys.exit("deploy: " + str(error))


if __name__ == "__main__":
    main()
