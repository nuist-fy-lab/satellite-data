import importlib.util
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location("apply_release", Path(__file__).parents[1] / "apply-release.py")
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)


class InstallTests(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        root = Path(scratch.name).resolve()
        self.revision = "b" * 40
        self.bundle = root / "bundle"
        self.site = root / "site"
        self.template = root / "template"
        self.releases = root / "releases"
        self.previous = self.releases / "previous"
        self.runtime = root / "runtime"
        for directory in (self.bundle, self.site, self.template, self.previous, self.runtime):
            directory.mkdir(parents=True)
        self.link = self.site / "release"
        self.link.symlink_to(self.previous)
        self.template_link = self.template / "release"
        self.template_link.symlink_to(self.previous)
        self.ctl = ["process-compose", "--unix-socket", str(self.runtime / "control.sock")]
        for helper in ("ensure_proxy_metrics", "check_proxy_metrics"):
            patcher = patch.object(installer, helper)
            setattr(self, helper, patcher.start())
            self.addCleanup(patcher.stop)
        for helper in ("verify_runtime", "reconcile"):
            patcher = patch.object(installer, helper, return_value=self.runtime)
            setattr(self, helper, patcher.start())
            self.addCleanup(patcher.stop)
        for name in installer.SERVICES:
            (self.previous / name).write_text("previous " + name)

    def stage(self, *names):
        assets = {}
        for name in names:
            binary = self.bundle / name
            binary.write_text("updated " + name)
            assets[name] = {"sha256": installer.digest(binary), "source_sha": self.revision}
        manifest = self.bundle / "build-manifest.json"
        manifest.write_text(json.dumps({"schema": 1, "target_sha": self.revision, "assets": assets}))
        (self.bundle / "SHA256SUMS").write_text("".join(
            installer.digest(self.bundle / name) + "  " + name + "\n" for name in (*names, manifest.name)
        ))

    def activate(self):
        installer.activate(self.bundle, self.revision, self.site, self.template,
                           self.releases, None, self.ctl)

    def test_partial_release_retains_other_services_and_retry_skips_restart(self):
        control, *others = installer.SERVICES
        self.stage(control)
        with patch.object(installer, "restart") as restart, patch.object(installer, "check_running"):
            self.activate()
            current = self.link.resolve()
            self.assertNotEqual(current, self.previous)
            self.assertEqual(self.template_link.resolve(), current)
            self.assertEqual((current / control).read_bytes(), (self.bundle / control).read_bytes())
            for name in others:
                self.assertEqual((current / name).read_bytes(), (self.previous / name).read_bytes())
            self.activate()
        restart.assert_called_once_with(self.ctl, self.runtime, current, control)

    def test_new_release_with_inherited_binaries_updates_both_links(self):
        control = installer.SERVICES[0]
        self.stage(control)
        (self.previous / control).write_bytes((self.bundle / control).read_bytes())
        with patch.object(installer, "restart") as restart, patch.object(installer, "check_running"):
            self.activate()
        restart.assert_not_called()
        current = self.link.resolve()
        self.assertNotEqual(current, self.previous)
        self.assertEqual(self.template_link.resolve(), current)
        self.assertEqual(json.loads((current / "ci-build-manifest.json").read_text())["target_sha"], self.revision)

    def test_metrics_only_checks_forwarder_without_touching_release_links(self):
        installer.activate(None, None, self.site, self.template, self.releases, self.runtime, self.ctl)
        self.ensure_proxy_metrics.assert_called_once_with(self.ctl, self.runtime, self.site, self.template)
        self.assertEqual(self.link.resolve(), self.previous)
        self.assertEqual(self.template_link.resolve(), self.previous)

    def test_failed_downloader_restart_restores_link_and_restarts_affected_services(self):
        control, downloader, sidecar = installer.SERVICES
        self.stage(control, downloader, sidecar)
        calls = []

        def restart(_, runtime, directory, name):
            self.assertEqual(self.link.resolve(), directory)
            calls.append((directory, name))
            if directory != self.previous and name == downloader:
                raise RuntimeError("simulated downloader activation failure")

        with patch.object(installer, "restart", side_effect=restart), patch.object(installer, "check_running"):
            with self.assertRaisesRegex(RuntimeError, "simulated downloader activation failure"):
                self.activate()
        self.assertEqual(self.link.resolve(), self.previous)
        self.assertEqual(self.template_link.resolve(), self.previous)
        current = calls[0][0]
        self.assertEqual(calls, [(current, control), (current, downloader),
                                 (self.previous, control), (self.previous, downloader)])

    def test_corrupted_bundle_leaves_previous_release_active(self):
        control = installer.SERVICES[0]
        self.stage(control)
        (self.bundle / control).write_text("corrupted")
        with patch.object(installer, "restart") as restart:
            with self.assertRaisesRegex(ValueError, "checksum does not match"):
                self.activate()
        restart.assert_not_called()
        self.assertEqual(self.link.resolve(), self.previous)

    def test_process_status_reads_the_supervisor_socket_without_starting_a_cli(self):
        rows = {"data": [
            {"name": "satellited", "status": "Running", "pid": 42},
            {"name": "satellite-checksum-sidecar", "status": "Stopped", "pid": 0},
        ]}
        with patch.object(installer, "read_json", return_value=rows) as request:
            self.assertEqual(installer.process_executables(self.ctl), {"satellited": Path("/proc/42/exe")})
        request.assert_called_once_with("http://localhost/processes", self.ctl[-1])

    def test_satellite_runtime_uses_service_socket_environment_over_login_defaults(self):
        service = self.runtime / "release" / "satellited"
        service.parent.mkdir()
        service.write_text("binary")
        configured = self.runtime / "service-runtime"
        (configured / "satellite-data").mkdir(parents=True)
        (configured / "satellite-data-downloader").mkdir()
        env = {
            b"SLURM_JOB_ID": b"99501",
            b"XDG_RUNTIME_DIR": os.fsencode(self.runtime / "wrong-login-runtime"),
            b"SATELLITE_CENTRAL_SOCKET": os.fsencode(configured / "satellite-data/central.sock"),
            b"SATELLITE_DOWNLOADER_SOCKET": os.fsencode(configured / "satellite-data-downloader/downloader.sock"),
            b"SATELLITE_ARCHIVE_EVENT_SOCKET": os.fsencode(configured / "satellite-data/archive-events.sock"),
            b"SATELLITE_PROXY_EGRESS_METRICS_SOCKET": os.fsencode(configured / installer.METRICS_SOCKET),
        }
        with patch.object(installer, "process_executables", return_value={"satellited": service}), \
                patch.object(installer, "process_environment", return_value=env):
            paths = installer.satellite_runtime(self.ctl, "99501")
        self.assertIsInstance(paths, installer.RuntimePaths)
        self.assertEqual(paths.root, configured)
        self.assertEqual(paths.central, configured / "satellite-data/central.sock")
        self.assertEqual(paths.downloader, configured / "satellite-data-downloader/downloader.sock")
        self.assertEqual(paths.metrics, configured / installer.METRICS_SOCKET)

    def test_restart_allows_graceful_shutdown_before_checking_running_binary(self):
        name = "satellite-checksum-sidecar"
        with patch.object(installer.subprocess, "run") as run, \
                patch.object(installer, "process_executables", return_value={name: self.previous / name}), \
                patch.object(installer, "check_health") as health:
            installer.restart(self.ctl, self.runtime, self.previous, name)
        self.assertGreater(run.call_args.kwargs["timeout"], 30)
        health.assert_called_once_with(self.runtime, name)

    def test_main_installs_in_the_current_slurm_site(self):
        test_home = self.site.parent
        allocation = test_home / ".local/state/infra-pool/jobs/99501"
        site = allocation / "stack/science-satellite"
        site.mkdir(parents=True)
        (site / "release").symlink_to(self.previous)
        (allocation / "allocation").write_text("99501\tc25017\tdate\t1234\n")
        active = site.parent / "active"
        active.touch()
        with patch.dict(installer.os.environ, {"SLURM_JOB_ID": "99501"}), \
                patch.object(installer.socket, "gethostname", return_value="c25017.cluster"), \
                patch.object(installer.Path, "home", return_value=test_home), \
                patch.object(installer.signal, "signal"), \
                patch.object(installer.sys, "argv", ["apply-release.py", str(self.bundle), self.revision]), \
                patch.object(installer, "pool_supervisor", return_value=self.ctl), \
                patch.object(installer, "satellite_runtime", return_value=self.runtime), \
                patch.object(installer, "activate") as activate:
            with self.assertRaisesRegex(SystemExit, "infra-pool stack is inactive"):
                installer.main()
            activate.assert_not_called()
            active.write_text("enabled\n")
            installer.main()
        activate.assert_called_once_with(self.bundle, self.revision, site,
                                         test_home / ".config" / site.name,
                                         test_home / ".local/opt/satellite-data/releases", None, self.ctl, check=False)


class RuntimeTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.site = self.root / "stack/science-satellite"
        self.template = self.root / "config/science-satellite"
        self.old = self.root / "science-satellite-123"
        self.new = self.root / "satellite-runtime-123"
        self.ctl = ["pc", "--unix-socket", "control"]
        self.runtime = installer.RuntimePaths(self.new, *(installer.runtime_path(self.new, name)
            for name in ("central", "downloader", "archive_events", "metrics")))
        for tree in (self.site, self.template):
            tree.mkdir(parents=True)
            (tree / "launch_service.py").write_text(f'RUNTIME = Path("{self.old}")\n')
            (tree / "network").write_text(f"runtime={self.old}\n")
            (tree / "network").chmod(0o700)
            pg = installer.postgres_site(tree)
            pg.mkdir()
            (pg / "paths").write_text(f"role=satellite\nsocket={self.old}/nsmc-postgresql\n")
            (pg / "postgresql.conf").write_text(f"unix_socket_directories = '{self.old}/nsmc-postgresql'\n")
        self.command = f"exec gost -L unix://{self.old}/{installer.METRICS_SOCKET} -F tcp://relay:25196"
        self.config = {"name": installer.METRICS_PROCESS, "command": self.command}
        self.text = f'processes:\n  {installer.METRICS_PROCESS}:\n    command: "{self.command}"\n'
        self.compose = self.site.parent / "process-compose.yaml"
        self.compose.write_text(self.text)
        (self.template / "apps.yaml").write_text(self.text)
        self.prepared = self.site.parent / "prepared"
        self.node = installer.socket.gethostname().split(".")[0]
        self.prepared.write_text(f"429\t{self.node}\t{installer.digest(self.compose)}\n")
        self.enterContext(patch.dict(os.environ, {"SLURM_JOB_ID": "429"}))
        self.switch = installer.switch_services
        for name in ("switch_services", "check_proxy_metrics", "check_health", "proxy_snapshot",
                     "verify_runtime", "read_json"):
            setattr(self, name, self.enterContext(patch.object(installer, name)))
        self.read_json.return_value = self.config

    def apply(self, **kwargs):
        changes = installer.runtime_changes(self.site, self.template, self.new, self.old)
        installer.ensure_proxy_metrics(self.ctl, self.runtime, self.site, self.template,
                                       legacy=self.old, changes=changes, **kwargs)

    def test_read_only_rejects_drift_without_writes_or_restart(self):
        with self.assertRaisesRegex(RuntimeError, "repair required"):
            self.apply(check=True)
        self.assertEqual(self.compose.read_text(), self.text)
        self.assertEqual(self.read_json.call_count, 1)
        self.switch_services.assert_not_called()
        self.assertFalse(list(self.root.glob("runtime-backup-*")))

    def test_migration_preserves_log_inode_permissions_and_second_run_is_idle(self):
        log = self.site.parent / "logs"
        log.mkdir()
        entry = log / "service.log"
        entry.write_text(str(self.old))
        inode = entry.stat().st_ino
        self.apply(migrate=True, move_pg=True)
        self.assertEqual(entry.stat().st_ino, inode)
        self.assertEqual(entry.read_text(), str(self.old))
        self.assertEqual((self.site / "network").stat().st_mode & 0o777, 0o700)
        self.assertEqual(self.switch_services.call_count, 2)
        self.assertEqual(self.prepared.read_text().split()[2], installer.digest(self.compose))
        self.assertIn(str(self.new), self.compose.read_text())
        self.config["command"] = self.command.replace(str(self.old), str(self.new))
        self.apply(check=True)
        self.apply()
        self.assertEqual(self.switch_services.call_count, 2)
        self.assertEqual(len(list(self.root.glob("runtime-backup-*"))), 1)

    def test_only_proven_interrupted_listener_change_repairs_marker(self):
        self.compose.write_text(self.text.replace(str(self.old), str(self.new)))
        self.apply()
        self.assertEqual(self.prepared.read_text().split()[2], installer.digest(self.compose))
        self.compose.write_text(self.compose.read_text() + "unexpected: value\n")
        with self.assertRaisesRegex(ValueError, "digest"):
            self.apply()

    def test_failed_validation_restores_supervisor_and_both_templates(self):
        self.verify_runtime.side_effect = RuntimeError("unhealthy")
        with self.assertRaisesRegex(RuntimeError, "unhealthy"):
            self.apply(migrate=True, move_pg=True)
        self.assertEqual(self.compose.read_text(), self.text)
        self.assertEqual(self.prepared.read_text().split()[2], installer.digest(self.compose))
        self.assertEqual(self.switch_services.call_count, 4)
        self.assertEqual(json.loads(self.read_json.call_args.args[2]), self.config)
        for tree in (self.site, self.template):
            self.assertIn(str(self.old), (tree / "network").read_text())
            self.assertIn(str(self.old), (installer.postgres_site(tree) / "paths").read_text())

    def test_symlink_or_different_database_is_rejected_before_writes(self):
        network = self.site / "network"
        network.unlink()
        network.symlink_to(self.template / "network")
        with self.assertRaisesRegex(RuntimeError, "Invalid Satellite"):
            self.apply()
        network.unlink()
        network.write_text(f"runtime={self.old}\n")
        (installer.postgres_site(self.site) / "paths").write_text("role=other\n")
        with self.assertRaisesRegex(RuntimeError, "role"):
            self.apply()
        self.read_json.assert_not_called()

    def test_migration_stops_consumers_first_and_starts_database_first(self):
        with patch.object(installer, "service_action") as action, patch.object(installer, "wait_service"), \
                patch.object(installer, "process_executables", return_value=dict.fromkeys(
                    (*installer.SERVICES, installer.POSTGRES))) as running:
            # Exercise the actual ordering, not the cutover mock.
            self.switch(self.ctl, self.site, self.old, True, True)
            running.return_value = {}
            self.switch(self.ctl, self.site, self.new, False, True)
        order = [installer.POSTGRES, *installer.SERVICES]
        self.assertEqual([c.args[1:] for c in action.call_args_list],
                         [("stop", n) for n in reversed(order)] + [("start", n) for n in order])


class ProxyMetricsTests(unittest.TestCase):
    def test_updates_only_the_metrics_command_and_prepared_digest(self):
        with tempfile.TemporaryDirectory() as scratch:
            root = Path(scratch)
            runtime = root / "runtime"
            site = root / "stack/site"
            template = root / "template"
            site.mkdir(parents=True)
            template.mkdir()
            command = f"exec /opt/gost -L unix://{runtime / installer.METRICS_SOCKET} -F tcp://relay:25195"
            config = {"name": installer.METRICS_PROCESS, "command": command}
            text = (f'processes:\n  {config["name"]}:\n    command: "{command}"\n'
                    '  unrelated:\n    command: "echo tcp://relay:25195"\n')
            compose = site.parent / "process-compose.yaml"
            marker = site.parent / "prepared"
            apps = template / "apps.yaml"
            for path in (compose, apps):
                path.write_text(text)
            node = installer.socket.gethostname().split(".", 1)[0]
            with patch.dict(os.environ, {"SLURM_JOB_ID": "429"}), \
                    patch.object(installer, "read_json", return_value=config) as request, \
                    patch.object(installer, "proxy_snapshot") as snapshot, \
                    patch.object(installer, "check_proxy_metrics") as check:
                marker.write_text(f"429\t{node}\t{installer.digest(compose)}\n")
                installer.ensure_proxy_metrics(["pc", "--unix-socket", "socket"], runtime, site, template)
            snapshot.assert_called_once_with("http://relay:25196/snapshot", None)
            check.assert_called_once_with(runtime)
            posted = request.call_args.args
            self.assertEqual(posted[:2], ("http://localhost/process", "socket"))
            self.assertEqual(json.loads(posted[2])["command"], command.replace("25195", "25196"))
            self.assertEqual(compose.read_text(), apps.read_text())
            self.assertIn("echo tcp://relay:25195", compose.read_text())
            self.assertEqual(marker.read_text(), f"429\t{node}\t{installer.digest(compose)}\n")


if __name__ == "__main__":
    unittest.main()
