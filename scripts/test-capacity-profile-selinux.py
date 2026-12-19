#!/usr/bin/env python3
"""SELinux labeling checks for the installed-host capacity fixture."""

import importlib.util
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
    @mock.patch.object(CAPACITY.subprocess, "run")
    @mock.patch.object(CAPACITY.os.path, "isfile", return_value=False)
    def test_non_selinux_host_does_not_call_restorecon(self, _isfile, run):
        CAPACITY.restore_selinux_context("/site/probe.php", "/selinux")
        run.assert_not_called()

    @mock.patch.object(CAPACITY.subprocess, "run")
    @mock.patch.object(CAPACITY.os.path, "isfile", return_value=True)
    def test_selinux_host_restores_default_file_context(self, _isfile, run):
        run.return_value.returncode = 0
        CAPACITY.restore_selinux_context("/site/probe.php", "/selinux")
        run.assert_called_once_with(
            ["restorecon", "-F", "/site/probe.php"], check=False,
            capture_output=True, text=True, timeout=30,
        )

    @mock.patch.object(CAPACITY.subprocess, "run")
    @mock.patch.object(CAPACITY.os.path, "isfile", return_value=True)
    def test_selinux_relabel_failure_stops_capacity_profile(self, _isfile, run):
        run.return_value.returncode = 1
        run.return_value.stderr = "permission denied"
        with self.assertRaisesRegex(SystemExit, "permission denied"):
            CAPACITY.restore_selinux_context("/site/probe.php", "/selinux")

    @mock.patch.object(CAPACITY.subprocess, "run", side_effect=FileNotFoundError("restorecon"))
    @mock.patch.object(CAPACITY.os.path, "isfile", return_value=True)
    def test_selinux_without_restorecon_fails_with_actionable_error(self, _isfile, _run):
        with self.assertRaisesRegex(SystemExit, "could not run restorecon"):
            CAPACITY.restore_selinux_context("/site/probe.php", "/selinux")

    @mock.patch.object(CAPACITY.subprocess, "run", side_effect=CAPACITY.subprocess.TimeoutExpired("restorecon", 30))
    @mock.patch.object(CAPACITY.os.path, "isfile", return_value=True)
    def test_selinux_relabel_timeout_is_bounded_and_actionable(self, _isfile, _run):
        with self.assertRaisesRegex(SystemExit, "timed out after 30 seconds"):
            CAPACITY.restore_selinux_context("/site/probe.php", "/selinux")


if __name__ == "__main__":
    unittest.main()
