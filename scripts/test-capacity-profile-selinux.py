#!/usr/bin/env python3
"""SELinux labeling checks for the installed-host capacity fixture."""

import importlib.util
import tempfile
import unittest
from pathlib import Path
from unittest import mock


ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location(
    "capacity_profile", ROOT / "deploy/lab/capacity-profile.py"
)
CAPACITY = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(CAPACITY)


class CapacityProfileSELinuxTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.selinux = self.root / "selinux"
        self.selinux.mkdir()
        self.mountinfo = self.root / "mountinfo"
        self.mountinfo.write_text(
            f"36 25 0:32 / {self.selinux} rw,nosuid - selinuxfs selinuxfs rw\n",
            encoding="utf-8",
        )

    def tearDown(self):
        self.tmp.cleanup()

    @mock.patch.object(CAPACITY.subprocess, "run")
    def test_unmounted_selinux_directory_does_not_call_restorecon(self, run):
        self.mountinfo.write_text("31 20 8:1 / / rw,relatime - ext4 /dev/vda rw\n")
        CAPACITY.restore_selinux_context("/site/probe.php", str(self.selinux), str(self.mountinfo))
        run.assert_not_called()

    @mock.patch.object(CAPACITY.subprocess, "run")
    def test_selinux_mount_restores_default_file_context(self, run):
        run.return_value.returncode = 0
        CAPACITY.restore_selinux_context("/site/probe.php", str(self.selinux), str(self.mountinfo))
        run.assert_called_once_with(
            ["restorecon", "-F", "/site/probe.php"], check=False,
            capture_output=True, text=True, timeout=30,
        )

    @mock.patch.object(CAPACITY.subprocess, "run")
    def test_selinux_relabel_failure_stops_capacity_profile(self, run):
        run.return_value.returncode = 1
        run.return_value.stderr = "permission denied"
        with self.assertRaisesRegex(SystemExit, "permission denied"):
            CAPACITY.restore_selinux_context("/site/probe.php", str(self.selinux), str(self.mountinfo))

    def test_selinux_without_restorecon_fails_with_actionable_error(self):
        with self.assertRaisesRegex(SystemExit, "could not run restorecon"):
            with mock.patch.object(CAPACITY.subprocess, "run", side_effect=FileNotFoundError("restorecon")):
                CAPACITY.restore_selinux_context("/site/probe.php", str(self.selinux), str(self.mountinfo))

    @mock.patch.object(CAPACITY.subprocess, "run", side_effect=CAPACITY.subprocess.TimeoutExpired("restorecon", 30))
    def test_selinux_relabel_timeout_is_bounded_and_actionable(self, _run):
        with self.assertRaisesRegex(SystemExit, "timed out after 30 seconds"):
            CAPACITY.restore_selinux_context("/site/probe.php", str(self.selinux), str(self.mountinfo))

    def test_mountinfo_read_failure_is_not_interpreted_as_unmounted(self):
        with self.assertRaisesRegex(SystemExit, "could not verify SELinux mount state"):
            CAPACITY.selinuxfs_is_mounted(str(self.selinux), str(self.root / "missing"))

    def test_selinux_mountinfo_escaped_space_is_decoded(self):
        path = self.root / "selinux mount"
        path.mkdir()
        escaped = str(path).replace(" ", r"\040")
        self.mountinfo.write_text(
            f"36 25 0:32 / {escaped} rw,nosuid - selinuxfs selinuxfs rw\n",
            encoding="utf-8",
        )
        self.assertTrue(CAPACITY.selinuxfs_is_mounted(str(path), str(self.mountinfo)))


class CapacityProfileCaddyTest(unittest.TestCase):
    @mock.patch.object(CAPACITY.subprocess, "run")
    def test_caddy_identity_includes_pid_and_invocation_id(self, run):
        run.return_value.returncode = 0
        run.return_value.stdout = "1234\n0123456789abcdef0123456789abcdef\n"
        self.assertEqual(
            CAPACITY.caddy_service_identity(),
            (1234, "0123456789abcdef0123456789abcdef"),
        )
        run.assert_called_once_with(
            ["systemctl", "show", "caddy.service", "--property=MainPID",
             "--property=InvocationID", "--value"],
            capture_output=True, text=True, timeout=5,
        )

    @mock.patch.object(CAPACITY.subprocess, "run")
    def test_caddy_identity_rejects_inactive_service(self, run):
        run.return_value.returncode = 0
        run.return_value.stdout = "0\n0123456789abcdef0123456789abcdef\n"
        with self.assertRaisesRegex(SystemExit, "Caddy is not running"):
            CAPACITY.caddy_service_identity()

    @mock.patch.object(CAPACITY.subprocess, "run")
    def test_caddy_identity_reports_systemd_failure(self, run):
        run.return_value.returncode = 1
        run.return_value.stderr = "Failed to connect to bus"
        with self.assertRaisesRegex(SystemExit, "Failed to connect to bus"):
            CAPACITY.caddy_service_identity()

    @mock.patch.object(CAPACITY.subprocess, "run")
    def test_caddy_identity_rejects_missing_invocation_id(self, run):
        run.return_value.returncode = 0
        run.return_value.stdout = "1234\n\n"
        with self.assertRaisesRegex(SystemExit, "incomplete service identity"):
            CAPACITY.caddy_service_identity()


if __name__ == "__main__":
    unittest.main()
