#!/usr/bin/env python3
"""Install verified CI service binaries in the active production site."""

import argparse
from dataclasses import dataclass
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
from datetime import datetime, timezone
from urllib.parse import urlsplit


SERVICES = ("satellited", "satellite-data-downloader", "satellite-checksum-sidecar")
METRICS_PROCESS = "satellite-gost-metrics-production"
METRICS_SOCKET = "east-hpc-metrics.sock"


@dataclass(frozen=True)
class RuntimePaths:
    root: Path
    central: Path
    downloader: Path
    archive_events: Path
    metrics: Path


def runtime_path(runtime, name):
    """Use configured service sockets while keeping test Path values supported."""
    if isinstance(runtime, RuntimePaths):
        return getattr(runtime, name)
    return {
        "central": runtime / "satellite-data/central.sock",
        "downloader": runtime / "satellite-data-downloader/downloader.sock",
        "archive_events": runtime / "satellite-data/archive-events.sock",
        "metrics": runtime / METRICS_SOCKET,
    }[name]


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
    rows = read_json("http://localhost/processes", ctl[-1])
    if isinstance(rows, dict):
        rows = rows.get("data", rows.get("processes", []))
    return {row["name"]: Path("/proc") / str(row["pid"]) / "exe" for row in rows
            if row.get("status") == "Running" and isinstance(row.get("pid"), int) and row["pid"] > 1}


def check_health(runtime, name):
    args = ["curl", "--noproxy", "*", "-fsS", "--max-time", "3"]
    if name == "satellited":
        if not runtime_path(runtime, "central").is_socket():
            raise RuntimeError("Control plane socket is unavailable")
        args.append("http://127.0.0.1:8787/healthz")
    elif name == "satellite-data-downloader":
        args.extend(["--unix-socket", str(runtime_path(runtime, "downloader")),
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


def read_json(url, socket_path, payload=None):
    args = ["curl", "--noproxy", "*", "-fsS", "--max-time", "3"]
    if socket_path is not None:
        args.extend(["--unix-socket", str(socket_path)])
    if payload is not None:
        args.extend(["-H", "Content-Type: application/json", "--data-binary", "@-"])
    return json.loads(subprocess.check_output(
        [*args, url], input=payload, stderr=subprocess.PIPE, timeout=4,
    ))


def proxy_snapshot(url, socket_path):
    snapshot = read_json(url, socket_path)
    sampled = datetime.fromisoformat(snapshot["sampled_at"])
    if sampled.tzinfo is None:
        raise ValueError("Missing proxy snapshot timezone")
    age = (datetime.now(timezone.utc) - sampled).total_seconds()
    nodes = snapshot["nodes"]
    protocols = {node["protocol"] for node in nodes}
    if (not -5 <= age <= 15 or not protocols or len(protocols) != len(nodes)
            or not protocols <= {"vless", "hysteria2", "other"}
            or any(node["active_connections"] < 0
                   or any(node.get(key) is not None and node[key] < 0
                          for key in ("download_mbps", "smoothed_mbps"))
                   for node in nodes)):
        raise ValueError("Invalid or stale proxy snapshot")
    return snapshot


def check_proxy_metrics(runtime):
    for attempt in range(4):
        try:
            snapshot = proxy_snapshot("http://metrics/snapshot", runtime_path(runtime, "metrics"))
        except (KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError) as error:
            if attempt == 3:
                raise RuntimeError("Proxy summary unavailable through the Satellite Unix socket") from error
            time.sleep(1)
        else:
            print("Verified proxy summary at", snapshot["sampled_at"], "with",
                  len(snapshot["nodes"]), "protocols and", len(snapshot.get("paths", [])), "WAN paths", flush=True)
            return


def metrics_command(command, runtime):
    prefix, separator, target = command.partition(" -F ")
    if not separator or not prefix.endswith(f" -L unix://{runtime_path(runtime, 'metrics')}"):
        raise ValueError("Unexpected proxy summary forwarder command")
    if not re.fullmatch(r"tcp://[a-zA-Z0-9.-]+:(25195|25196)", target):
        raise ValueError("Unexpected proxy summary relay endpoint")
    relay = urlsplit(target).hostname
    return f"{prefix} -F tcp://{relay}:25196", f"http://{relay}:25196/snapshot"


def metrics_file_update(text, runtime):
    pattern = rf"(?m)(^  {METRICS_PROCESS}:\n    command: )(\"[^\n]+\")$"
    matches = list(re.finditer(pattern, text))
    if len(matches) != 1:
        raise ValueError("Expected one proxy summary command in the Process Compose configuration")
    match = matches[0]
    updated, _ = metrics_command(json.loads(match[2]), runtime)
    return text[:match.start(2)] + json.dumps(updated) + text[match.end(2):]


def replace_contents(path, content):
    with tempfile.TemporaryDirectory(prefix=".proxy-metrics-", dir=path.parent) as scratch:
        staged = Path(scratch) / path.name
        staged.write_text(content)
        staged.chmod(0o600)
        os.replace(staged, path)


def ensure_proxy_metrics(ctl, runtime, site, template):
    compose = site.parent / "process-compose.yaml"
    prepared = site.parent / "prepared"
    compose_text = compose.read_text()
    next_compose = metrics_file_update(compose_text, runtime)
    template_config = template / "apps.yaml"
    template_text = template_config.read_text()
    next_template = metrics_file_update(template_text, runtime)
    marker = prepared.read_text()
    fields = marker.strip().split("\t")
    if (fields[:2] != [os.environ["SLURM_JOB_ID"], socket.gethostname().split(".", 1)[0]]
            or len(fields) != 3 or fields[2] != digest(compose)):
        raise ValueError("The prepared allocation marker does not match the current Compose configuration")
    config = read_json(f"http://localhost/process/info/{METRICS_PROCESS}", ctl[-1])
    if config["name"] != METRICS_PROCESS:
        raise ValueError("Unexpected Process Compose process")
    command, relay_probe = metrics_command(config["command"], runtime)
    replace_process = command != config["command"]
    if replace_process:
        try:
            proxy_snapshot(relay_probe, None)
        except (KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError) as error:
            raise RuntimeError("Dedicated proxy summary relay on TCP 25196 is unavailable") from error
    updated = []
    try:
        if replace_process:
            read_json("http://localhost/process", ctl[-1], json.dumps({**config, "command": command}).encode())
        check_proxy_metrics(runtime)
        fields[2] = hashlib.sha256(next_compose.encode()).hexdigest()
        for path, old, new in ((compose, compose_text, next_compose),
                               (prepared, marker, "\t".join(fields) + "\n"),
                               (template_config, template_text, next_template)):
            if old != new:
                replace_contents(path, new)
                updated.append((path, old))
    except BaseException:
        for path, old in reversed(updated):
            replace_contents(path, old)
        if replace_process:
            read_json("http://localhost/process", ctl[-1], json.dumps(config).encode())
        raise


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
    selected = bundle_digests(bundle, revision) if bundle is not None else None
    link = site / "release"
    template_link = template / "release"
    with (site / ".release-deploy.lock").open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RuntimeError("Another deployment holds the release lock")
        ensure_proxy_metrics(ctl, runtime, site, template)
        if bundle is None:
            return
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
            check_proxy_metrics(runtime)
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
    configured = {
        "central": env.get(b"SATELLITE_CENTRAL_SOCKET"),
        "downloader": env.get(b"SATELLITE_DOWNLOADER_SOCKET"),
        "archive_events": env.get(b"SATELLITE_ARCHIVE_EVENT_SOCKET"),
        "metrics": env.get(b"SATELLITE_PROXY_EGRESS_METRICS_SOCKET"),
    }
    configured_paths = {
        name: Path(os.fsdecode(value)).expanduser()
        for name, value in configured.items() if value
    }
    if configured_paths.get("central") and configured_paths.get("downloader"):
        try:
            runtime = Path(os.path.commonpath([
                str(configured_paths["central"].parent),
                str(configured_paths["downloader"].parent),
                str(configured_paths.get("archive_events", configured_paths["central"]).parent),
                str(configured_paths.get("metrics", configured_paths["central"]).parent),
            ]))
        except ValueError as error:
            raise RuntimeError("satellited socket paths do not share a runtime root") from error
    else:
        runtime = Path(os.fsdecode(env.get(b"XDG_RUNTIME_DIR", b"")))
    if not runtime.is_absolute() or runtime.is_symlink() or not runtime.is_dir() or runtime.stat().st_uid != os.getuid():
        raise RuntimeError("satellited has no owner-controlled runtime directory")
    runtime = runtime.resolve(strict=True)
    paths = RuntimePaths(
        root=runtime,
        central=configured_paths.get("central", runtime / "satellite-data/central.sock"),
        downloader=configured_paths.get("downloader", runtime / "satellite-data-downloader/downloader.sock"),
        archive_events=configured_paths.get("archive_events", runtime / "satellite-data/archive-events.sock"),
        metrics=configured_paths.get("metrics", runtime / METRICS_SOCKET),
    )
    for path in (paths.central, paths.downloader, paths.archive_events, paths.metrics):
        if not path.is_absolute() or path.is_symlink():
            raise RuntimeError("satellited has an invalid configured socket path")
        try:
            path.resolve(strict=False).relative_to(runtime)
        except ValueError as error:
            raise RuntimeError("satellited socket path escapes its runtime directory") from error
    if env.get(b"SATELLITE_PROXY_EGRESS_METRICS_SOCKET") != os.fsencode(paths.metrics):
        raise RuntimeError("satellited is not configured to read the proxy summary socket")
    return paths


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--proxy-metrics-only", action="store_true")
    parser.add_argument("bundle", type=Path, nargs="?")
    parser.add_argument("revision", nargs="?")
    args = parser.parse_args()
    job = os.environ.get("SLURM_JOB_ID", "")
    if not re.fullmatch(r"[0-9]+", job):
        parser.error("Run the installer inside the active infra-pool allocation")
    if args.proxy_metrics_only:
        if args.bundle is not None:
            parser.error("--proxy-metrics-only does not take a bundle or revision")
    elif args.bundle is None or not re.fullmatch(r"[0-9a-f]{40}", args.revision or ""):
        parser.error("Expected a full commit SHA")
    signal.signal(signal.SIGHUP, interrupted)
    signal.signal(signal.SIGTERM, interrupted)
    service_home = Path.home()
    try:
        site = pool_site(service_home, job)
        ctl = pool_supervisor(job)
        runtime = satellite_runtime(ctl, job)
        print("Installing on host", socket.gethostname().split(".", 1)[0],
              "for infra-pool job", job, "using runtime", runtime.root, flush=True)
        activate(args.bundle, args.revision, site, service_home / ".config" / site.name,
                 service_home / ".local/opt/satellite-data/releases", runtime, ctl)
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError) as error:
        sys.exit("deploy: " + str(error))


if __name__ == "__main__":
    main()
