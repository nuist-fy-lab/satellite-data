import importlib.util
import json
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
        self.releases = root / "releases"
        self.previous = self.releases / "previous"
        self.runtime = root / "runtime"
        for directory in (self.bundle, self.site, self.previous, self.runtime):
            directory.mkdir(parents=True)
        self.link = self.site / "release"
        self.link.symlink_to(self.previous)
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
        installer.activate(self.bundle, self.revision, self.site, self.releases, self.runtime)

    def test_partial_release_retains_other_services_and_retry_skips_restart(self):
        control, *others = installer.SERVICES
        self.stage(control)
        with patch.object(installer, "restart") as restart, patch.object(installer, "check_running"):
            self.activate()
            current = self.link.resolve()
            self.assertNotEqual(current, self.previous)
            self.assertEqual((current / control).read_bytes(), (self.bundle / control).read_bytes())
            for name in others:
                self.assertEqual((current / name).read_bytes(), (self.previous / name).read_bytes())
            self.activate()
        restart.assert_called_once_with(self.site / "ctl", self.runtime, current, control)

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

    def test_restart_allows_graceful_shutdown_before_checking_running_binary(self):
        ctl = self.site / "ctl"
        name = "satellite-checksum-sidecar"
        with patch.object(installer.subprocess, "run") as run, \
                patch.object(installer, "process_executables", return_value={name: self.previous / name}), \
                patch.object(installer, "check_health") as health:
            installer.restart(ctl, self.runtime, self.previous, name)
        self.assertGreater(run.call_args.kwargs["timeout"], 30)
        health.assert_called_once_with(self.runtime, name)

    def test_main_installs_at_the_active_c2ln7_site(self):
        home = self.site.parent
        site = home / ".config/c2ln7-satellite"
        site.mkdir(parents=True)
        with patch.object(installer.socket, "gethostname", return_value="c2ln7.cluster"), \
                patch.object(installer.os, "getuid", return_value=3012), \
                patch.object(installer.Path, "home", return_value=home), \
                patch.object(installer.signal, "signal"), \
                patch.object(installer.sys, "argv", ["apply-release.py", str(self.bundle), self.revision]), \
                patch.object(installer, "activate") as activate:
            with self.assertRaisesRegex(SystemExit, "site on c2ln7 is inactive"):
                installer.main()
            activate.assert_not_called()
            (site / "active").touch()
            installer.main()
        activate.assert_called_once_with(self.bundle, self.revision, site,
                                         home / ".local/opt/satellite-data/releases",
                                         Path("/tmp/c2ln7-satellite-3012"))


if __name__ == "__main__":
    unittest.main()
