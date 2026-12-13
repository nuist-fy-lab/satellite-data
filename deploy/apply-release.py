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
from dataclasses import dataclass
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
    """Resolve explicit sockets or derive defaults for a new runtime."""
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
        if not all(runtime_path(runtime, key).is_socket() for key in ("central", "archive_events")):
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


def metrics_command(command, runtime, legacy=None, *, keep_port=False):
    prefix, separator, target = command.partition(" -F ")
    if legacy is not None and prefix.endswith(f" -L unix://{legacy / METRICS_SOCKET}"):
        prefix = prefix.removesuffix(str(legacy / METRICS_SOCKET)) + str(runtime_path(runtime, "metrics"))
    if not separator or not prefix.endswith(f" -L unix://{runtime_path(runtime, 'metrics')}"):
        raise ValueError("Unexpected proxy summary forwarder command")
    if not re.fullmatch(r"tcp://[a-zA-Z0-9.-]+:(25195|25196)", target):
        raise ValueError("Unexpected proxy summary relay endpoint")
    relay = urlsplit(target).hostname
    destination = target if keep_port else f"tcp://{relay}:25196"
    return f"{prefix} -F {destination}", f"http://{relay}:25196/snapshot"


def metrics_file_update(text, runtime, legacy=None, *, keep_port=False):
    pattern = rf"(?m)(^  {METRICS_PROCESS}:\n    command: )(\"[^\n]+\")$"
    matches = list(re.finditer(pattern, text))
    if len(matches) != 1:
        raise ValueError("Expected one proxy summary command in the Process Compose configuration")
    match = matches[0]
    updated, _ = metrics_command(json.loads(match[2]), runtime, legacy, keep_port=keep_port)
    return text[:match.start(2)] + json.dumps(updated) + text[match.end(2):]


def replace_contents(path, content):
    with tempfile.TemporaryDirectory(prefix=".proxy-metrics-", dir=path.parent) as scratch:
        staged = Path(scratch) / path.name
        staged.write_text(content)
        staged.chmod(0o700 if path.stat().st_mode & 0o100 else 0o600)
        os.replace(staged, path)


POSTGRES = "satellite-postgresql"


def peer_pid(path):
    with socket.socket(socket.AF_UNIX) as connection:
        connection.settimeout(3)
        connection.connect(str(path))
        peer = connection.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("3i"))
    pid, uid, _ = struct.unpack("3i", peer)
    if uid != os.getuid() or pid <= 1:
        raise RuntimeError(f"Unexpected peer for {path.name}")
    return pid


def verify_runtime(ctl, runtime, site):
    job = os.environ["SLURM_JOB_ID"]
    if satellite_runtime(ctl, job) != runtime:
        raise RuntimeError("Running control plane uses different sockets")
    running = process_executables(ctl)
    for name in (*SERVICES, POSTGRES, METRICS_PROCESS):
        if name not in running:
            raise RuntimeError(name + " is not running")
        env = process_environment(running[name].parent)
        if env.get(b"SLURM_JOB_ID") != job.encode():
            raise RuntimeError(name + " belongs to a different allocation")
        if name in SERVICES[1:]:
            root = Path(os.fsdecode(env.get(b"XDG_RUNTIME_DIR", b"")))
            for key, attr in ((b"SATDOWN_SOCKET", "downloader"), (b"SATDOWN_CENTRAL_SOCKET", "central"),
                              (b"SATDOWN_ARCHIVE_EVENT_SOCKET", "archive_events")):
                if name == SERVICES[2] and attr != "downloader":
                    continue
                configured = Path(os.fsdecode(env[key])) if env.get(key) else runtime_path(root, attr)
                if configured != getattr(runtime, attr):
                    raise RuntimeError(name + " socket configuration mismatch: " + attr)
    for path, name in ((runtime.central, SERVICES[0]), (runtime.archive_events, SERVICES[0]),
                       (runtime.downloader, SERVICES[1]), (runtime.metrics, METRICS_PROCESS),
                       (runtime.root / "nsmc-postgresql/.s.PGSQL.5432", POSTGRES)):
        if path.resolve() != path or not path.is_socket() or peer_pid(path) != int(running[name].parent.name):
            raise RuntimeError(f"Unexpected {path.name} listener for {name}")
    subprocess.run([str(postgres_site(site) / "service"), "health"], check=True, timeout=6,
                   stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
    read_json("http://localhost/v1/egress/status", runtime.central)
    print("Verified allocation, PostgreSQL, central, archive events, downloader, sidecar and metrics",
          "at", runtime.root, flush=True)


def postgres_site(site):
    return site.with_name(site.name.removesuffix("-satellite") + "-postgresql")


def runtime_changes(site, template, target, legacy):
    """Only edit known Satellite inputs. Never walk the shared stack or its logs."""
    changes = {}

    def include(path, required, rewrite):
        if path.is_symlink() or path.parent.is_symlink() or not path.is_file() or path.stat().st_uid != os.getuid():
            raise RuntimeError("Invalid Satellite configuration: " + path.name)
        text = path.read_text()
        updated = rewrite(text)
        if required not in updated:
            raise RuntimeError("Unexpected runtime configuration in " + path.name)
        if updated != text:
            changes[path] = (text, updated)

    def migrate(text):
        return re.sub(re.escape(str(legacy)) + r"""(?=/|["'\s]|$)""", lambda _: str(target), text)

    def postgres_paths(text):
        if "role=satellite" not in text.splitlines():
            raise RuntimeError("Unexpected PostgreSQL role")
        old_rt = legacy.with_name(f"{postgres_site(site).name}-{os.getuid()}")
        return migrate(text).replace(f"rt={old_rt}\n", f"rt={target}\n")

    for base in (site, template):
        include(base / "launch_service.py", f'RUNTIME = Path("{target}")', migrate)
        include(base / "network", f"runtime={target}\n", migrate)
        pg = postgres_site(base)
        include(pg / "paths", f"socket={target}/nsmc-postgresql\n", postgres_paths)
        include(pg / "postgresql.conf", f"unix_socket_directories = '{target}/nsmc-postgresql'", migrate)
    for name in ("start", "ctl", "postgres-direct"):
        if (template / name).exists():
            include(template / name, str(target), migrate)
    return changes


def service_action(ctl, action, name):
    subprocess.run([*ctl, "process", action, name], timeout=210, check=True, stderr=subprocess.PIPE)


def wait_service(ctl, name, probe):
    deadline = time.monotonic() + 60
    while True:
        try:
            if name in process_executables(ctl):
                probe()
                return
        except (OSError, RuntimeError, ValueError, subprocess.SubprocessError):
            pass
        if time.monotonic() >= deadline:
            raise RuntimeError(name + " did not become ready")
        time.sleep(1)


def switch_services(ctl, site, root, stop, restart_pg):
    if stop:
        for name in reversed(SERVICES):
            if name in process_executables(ctl):
                service_action(ctl, "stop", name)
        if restart_pg and POSTGRES in process_executables(ctl):
            service_action(ctl, "stop", POSTGRES)
        return
    if restart_pg and POSTGRES not in process_executables(ctl):
        service_action(ctl, "start", POSTGRES)
    wait_service(ctl, POSTGRES, lambda: subprocess.run(
        [str(postgres_site(site) / "service"), "health"], timeout=6, check=True, stderr=subprocess.PIPE))
    for name in SERVICES:
        if name not in process_executables(ctl):
            service_action(ctl, "start", name)
        wait_service(ctl, name, lambda: check_health(root, name))


def reconcile(ctl, site, template, *, check=False):
    job = os.environ["SLURM_JOB_ID"]
    legacy = Path("/tmp") / f"{site.name}-{os.getuid()}"
    target = Path("/tmp") / f"satellite-runtime-{os.getuid()}"
    running = process_executables(ctl)
    current = satellite_runtime(ctl, job) if SERVICES[0] in running else None
    if current and current.root not in (target, legacy):
        # Independently configured sites keep their explicit socket layout.
        ensure_proxy_metrics(ctl, current, site, template, check=check)
        verify_runtime(ctl, current, site)
        return current
    changes = runtime_changes(site, template, target, legacy)
    pg = target / "nsmc-postgresql/.s.PGSQL.5432"
    move_pg = not pg.is_socket()
    if move_pg:
        previous_pg = legacy / "nsmc-postgresql/.s.PGSQL.5432"
        if POSTGRES not in running or peer_pid(previous_pg) != int(running[POSTGRES].parent.name):
            raise RuntimeError("Cannot identify the running Satellite database")
    migrate = move_pg or current is None or current.root == legacy
    for name in SERVICES[1:]:
        if name in running:
            env = process_environment(running[name].parent)
            if env.get(b"XDG_RUNTIME_DIR") == os.fsencode(legacy):
                migrate = True
    if check and (changes or migrate):
        raise RuntimeError("Runtime migration required. Run ./deploy.sh --repair-runtime")
    if target.is_symlink() or (target.exists() and (
            target.resolve() != target or not target.is_dir() or target.stat().st_uid != os.getuid()
            or target.stat().st_mode & 0o777 != 0o700)):
        raise RuntimeError("Unsafe Satellite runtime directory")
    for directory in ("nsmc-postgresql", "satellite-data", "satellite-data-downloader", "tmp"):
        child = target / directory
        if child.is_symlink() or (child.exists() and (not child.is_dir() or child.stat().st_uid != os.getuid())):
            raise RuntimeError("Unsafe runtime subdirectory")
    runtime = current if current and current.root == target else RuntimePaths(
        target, *(runtime_path(target, key) for key in ("central", "downloader", "archive_events", "metrics")))
    for path in (runtime.central, runtime.archive_events, runtime.downloader, runtime.metrics, pg):
        if path.is_symlink() or (path.exists() and (not path.is_socket() or path.stat().st_uid != os.getuid())):
            raise RuntimeError("Invalid runtime socket: " + path.name)
    if not move_pg and (POSTGRES not in running or peer_pid(pg) != int(running[POSTGRES].parent.name)):
        raise RuntimeError("Unexpected PostgreSQL socket owner")
    for name in (*SERVICES, POSTGRES, METRICS_PROCESS):
        if name in running and process_environment(running[name].parent).get(b"SLURM_JOB_ID") != job.encode():
            raise RuntimeError(name + " belongs to a different allocation")
    ensure_proxy_metrics(ctl, runtime, site, template, check=check, legacy=legacy,
                         changes=changes, migrate=migrate, move_pg=move_pg)
    return runtime


def ensure_proxy_metrics(ctl, runtime, site, template, *, check=False, legacy=None,
                         changes=None, migrate=False, move_pg=False):
    compose = site.parent / "process-compose.yaml"
    prepared = site.parent / "prepared"
    template_config = template / "apps.yaml"
    changes = dict(changes or {})
    for path in (compose, prepared, template_config):
        if path.is_symlink() or not path.is_file() or path.stat().st_uid != os.getuid():
            raise RuntimeError("Invalid deployment file: " + path.name)
    marker = prepared.read_text()
    fields = marker.strip().split("\t")
    if len(fields) != 3 or fields[:2] != [os.environ["SLURM_JOB_ID"], socket.gethostname().split(".", 1)[0]]:
        raise ValueError("The prepared allocation marker does not match this job")
    compose_text = compose.read_text()
    if fields[2] != digest(compose):
        # An interrupted cutover may have written just the new listener path.
        if legacy is None:
            raise ValueError("Unexpected Compose digest")
        previous = metrics_file_update(compose_text, legacy, runtime_path(runtime, "metrics").parent,
                                       keep_port=True)
        if hashlib.sha256(previous.encode()).hexdigest() != fields[2]:
            raise ValueError("Unexpected Compose digest")
    next_compose = metrics_file_update(compose_text, runtime, legacy)
    template_text = template_config.read_text()
    next_template = metrics_file_update(template_text, runtime, legacy)
    fields[2] = hashlib.sha256(next_compose.encode()).hexdigest()
    for path, old, new in ((compose, compose_text, next_compose), (template_config, template_text, next_template),
                           (prepared, marker, "\t".join(fields) + "\n")):
        if old != new:
            changes[path] = (old, new)
    config = read_json(f"http://localhost/process/info/{METRICS_PROCESS}", ctl[-1])
    if config["name"] != METRICS_PROCESS:
        raise ValueError("Unexpected Process Compose process")
    command, relay_probe = metrics_command(config["command"], runtime, legacy)
    if json.dumps(command) not in next_compose or json.dumps(command) not in next_template:
        raise RuntimeError("Proxy command differs between supervisor, stack and template")
    replace_process = command != config["command"]
    if check and (changes or replace_process or migrate):
        raise RuntimeError("Runtime repair required. Run ./deploy.sh --repair-runtime")
    if replace_process:
        try:
            proxy_snapshot(relay_probe, None)
        except (KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError) as error:
            raise RuntimeError("Dedicated proxy summary relay on TCP 25196 is unavailable") from error
    if changes or replace_process or migrate:
        backup = Path(tempfile.mkdtemp(prefix="runtime-backup-", dir=site.parent.parent))
        for index, (path, (text, _)) in enumerate(changes.items()):
            (backup / f"{index}-{path.name}").write_text(text)
        (backup / "files.json").write_text(json.dumps([str(p) for p in changes]))
        (backup / "metrics-command").write_text(config["command"])
        print("Runtime backup:", backup.name, flush=True)
    if migrate:
        runtime.root.mkdir(mode=0o700, exist_ok=True)
        if (runtime.root.is_symlink() or runtime.root.stat().st_uid != os.getuid()
                or runtime.root.stat().st_mode & 0o777 != 0o700):
            raise RuntimeError("Unsafe Satellite runtime directory")
    updated = []
    stopped = posted = started = False
    try:
        if replace_process:
            posted = True
            read_json("http://localhost/process", ctl[-1], json.dumps({**config, "command": command}).encode())
        check_proxy_metrics(runtime)
        if migrate:
            stopped = True
            switch_services(ctl, site, runtime.root, True, move_pg)
        for path, (old, new) in changes.items():
            if path.read_text() != old:
                raise RuntimeError("Concurrent change to " + path.name)
            replace_contents(path, new)
            updated.append((path, old))
        if migrate:
            started = True
            switch_services(ctl, site, runtime.root, False, move_pg)
            for name in SERVICES[:2]:
                check_health(runtime, name)
        if legacy is not None:
            verify_runtime(ctl, runtime, site)
    except BaseException:
        if started:
            try:
                switch_services(ctl, site, legacy, True, move_pg)
            except Exception as error:
                print("Rollback shutdown failed:", error, file=sys.stderr)
        for path, old in reversed(updated):
            try:
                replace_contents(path, old)
            except OSError:
                print("Could not restore", path.name, file=sys.stderr)
        try:
            if posted:
                read_json("http://localhost/process", ctl[-1], json.dumps(config).encode())
        finally:
            if stopped:
                switch_services(ctl, site, legacy if move_pg else runtime.root, False, move_pg)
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


def activate(bundle, revision, site, template, releases, runtime, ctl, *, check=False):
    selected = bundle_digests(bundle, revision) if bundle is not None else None
    link = site / "release"
    template_link = template / "release"
    lock_path = site / ".release-deploy.lock"
    if lock_path.is_symlink():
        raise RuntimeError("Invalid deployment lock")
    with lock_path.open("r" if check else "a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RuntimeError("Another deployment holds the release lock")
        if runtime is not None:  # --proxy-metrics-only
            ensure_proxy_metrics(ctl, runtime, site, template)
            return
        previous_link = os.readlink(link)
        previous_template = os.readlink(template_link)
        previous = link.resolve(strict=True)
        releases = releases.resolve(strict=True)
        if previous.parent != releases or template_link.resolve(strict=True).parent != releases:
            raise RuntimeError("A release link points outside the installed release directory")
        existing = {name: digest(previous / name) for name in SERVICES}
        installed = previous / "installed.SHA256SUMS"
        if installed.is_file() and installed.read_text().splitlines() != [
                existing[name] + "  " + name for name in SERVICES]:
            raise RuntimeError("Installed service checksum mismatch")
        if template.is_symlink() or (template / "active").exists() or (postgres_site(template) / "active").exists():
            raise RuntimeError("Satellite source site is active or ambiguous")
        runtime = reconcile(ctl, site, template, check=check)
        check_running(ctl, runtime, existing)
        if bundle is None:
            if template_link.resolve(strict=True) != previous:
                raise RuntimeError("Release template differs from active site")
            print("Verified active release", previous.name, "(no binary deployment)", flush=True)
            return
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
            verify_runtime(ctl, runtime, site)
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
                    verify_runtime(ctl, runtime, site)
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
    sites = [site for site in stack.glob("*-satellite") if not site.is_symlink() and (site / "release").is_symlink()]
    if len(sites) != 1:
        raise RuntimeError("Expected one Satellite site in the active infra-pool")
    return sites[0]


def pool_supervisor(job):
    control = Path(f"/tmp/infra-pool-{os.getuid()}/control.sock")
    pid = peer_pid(control)
    process = Path("/proc") / str(pid)
    if process_environment(process).get(b"SLURM_JOB_ID") != job.encode():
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
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument("--proxy-metrics-only", action="store_true")
    modes.add_argument("--check", action="store_true")
    modes.add_argument("--repair-runtime", action="store_true")
    parser.add_argument("bundle", type=Path, nargs="?")
    parser.add_argument("revision", nargs="?")
    args = parser.parse_args()
    job = os.environ.get("SLURM_JOB_ID", "")
    if not re.fullmatch(r"[0-9]+", job):
        parser.error("Run the installer inside the active infra-pool allocation")
    if args.proxy_metrics_only or args.check or args.repair_runtime:
        if args.bundle is not None:
            parser.error("Operational modes do not take a bundle or revision")
    elif args.bundle is None or not re.fullmatch(r"[0-9a-f]{40}", args.revision or ""):
        parser.error("Expected a full commit SHA")
    signal.signal(signal.SIGHUP, interrupted)
    signal.signal(signal.SIGTERM, interrupted)
    service_home = Path.home()
    try:
        site = pool_site(service_home, job)
        ctl = pool_supervisor(job)
        runtime = satellite_runtime(ctl, job) if args.proxy_metrics_only else None
        print("Checking host", socket.gethostname().split(".", 1)[0],
              "for infra-pool job", job, flush=True)
        activate(args.bundle, args.revision, site, service_home / ".config" / site.name,
                 service_home / ".local/opt/satellite-data/releases", runtime, ctl, check=args.check)
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError) as error:
        sys.exit("deploy: " + str(error))


if __name__ == "__main__":
    main()
