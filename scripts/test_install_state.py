#!/usr/bin/env python3
"""Regression checks for journal-derived installer phase claims."""
import importlib.util
import json
import pathlib
import unittest


ROOT = pathlib.Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location(
    "update_install_state", ROOT / "deploy/lib/update-install-state.py"
)
STATE_MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(STATE_MODULE)


class InstallationStateTests(unittest.TestCase):
    def test_derived_status_never_includes_raw_secrets_or_journal_detail(self):
        records = [
            ["2026-12-05T00:00:00Z", "inventory", "started", "retained",
             "os=ubuntu:24.04 package_manager=apt web_server=caddy database=mariadb:11 admin_password=administrator-secret"],
            ["2026-12-05T00:01:00Z", "preflight", "complete", "retained",
             "panel_hostname=panel.example.test offsite_target=backup:stepanel encryption_key=backup-encryption-secret"],
        ]

        encoded = json.dumps(STATE_MODULE.derive_state(records, {}, "run.tsv"))

        self.assertNotIn("administrator-secret", encoded)
        self.assertNotIn("backup-encryption-secret", encoded)
        self.assertNotIn("admin_password", encoded)
        self.assertNotIn("encryption_key", encoded)

    def test_profile_is_visible_in_secret_free_installation_state(self):
        records = [
            ["2026-12-05T00:00:00Z", "inventory", "started", "retained",
             "os=ubuntu:24.04 package_manager=apt web_server=caddy database=mariadb:11"],
            ["2026-12-05T00:01:00Z", "preflight", "complete", "retained",
             "install_profile=staging-only panel_hostname=panel.example.test offsite_target="],
        ]

        state = STATE_MODULE.derive_state(records, {}, "run.tsv")

        self.assertEqual(state["profile"]["install_profile"], "staging-only")
        self.assertNotIn("backup-encryption-secret", json.dumps(state))

    def test_new_journal_does_not_inherit_completed_phases(self):
        records = [
            ["2026-12-05T00:00:00Z", "inventory", "started", "retained",
             "os=ubuntu:24.04 package_manager=apt web_server=caddy database=mariadb:11"],
        ]
        old = {
            "installation_id": "prior-installation",
            "completed_phases": list(STATE_MODULE.PHASES),
            "profile": {"web_server": "apache", "stale_option": "old"},
            "panel_hostname": "old.example.test",
            "offsite_target": "old-remote:bucket",
            "installer_path": "/old/install.sh",
            "settings_path": "/old/secrets.env",
        }

        state = STATE_MODULE.derive_state(records, old, "new-run.tsv")

        self.assertEqual(state["installation_id"], "prior-installation")
        self.assertEqual(state["current_phase"], "host_discovery")
        self.assertEqual(state["completed_phases"], [])
        self.assertIn("host_discovery", state["pending_phases"])
        self.assertIn("installation_transaction", state["pending_phases"])
        self.assertEqual(state["state"], "partially_configured")
        self.assertEqual(state["profile"], {
            "os": "ubuntu:24.04", "package_manager": "apt",
            "web_server": "caddy", "database": "mariadb:11",
        })
        self.assertEqual(state["panel_hostname"], "")
        self.assertEqual(state["offsite_target"], "")
        self.assertEqual(state["installer_path"], "")
        self.assertEqual(state["settings_path"], "")

    def test_recovery_paths_are_persisted_without_settings_contents(self):
        records = [["2026-12-05T00:00:00Z", "recovery", "required", "manual", "inspect host"]]
        state = STATE_MODULE.derive_state(
            records, {}, "run.tsv", "/srv/StePanel/install.sh",
            "/srv/StePanel/stepanel-install.env",
        )

        self.assertEqual(state["installer_path"], "/srv/StePanel/install.sh")
        self.assertEqual(state["settings_path"], "/srv/StePanel/stepanel-install.env")
        self.assertNotIn("password", json.dumps(state))
        self.assertNotIn("encryption_key", json.dumps(state))

    def test_preflight_and_core_readiness_do_not_claim_first_use_complete(self):
        records = [
            ["2026-12-04T00:00:00Z", "inventory", "started", "retained",
             "os=ubuntu:24.04 package_manager=apt web_server=caddy database=mariadb:11"],
            ["2026-12-04T00:01:00Z", "preflight", "complete", "retained",
             "panel_hostname=panel.example.test offsite_target=backup:stepanel"],
            ["2026-12-04T00:02:00Z", "commit", "complete", "manual", "core installation committed"],
            ["2026-12-04T00:03:00Z", "verification", "complete", "partial", "local readiness passed"],
        ]

        # Upgrade a status file written by the earlier updater, which marked
        # these phases complete based on weaker evidence.
        old = {
            "completed_phases": [
                "host_discovery", "installation_profile", "dependency_preflight",
                "administrator_enrollment", "storage_and_notifications",
                "change_review", "installation_transaction",
                "first_login_verification",
            ]
        }
        state = STATE_MODULE.derive_state(records, old, "run.tsv")
        completed = set(state["completed_phases"])

        self.assertEqual(state["state"], "core_ready")
        self.assertIn("installation_transaction", completed)
        self.assertNotIn("storage_and_notifications", completed)
        self.assertNotIn("first_login_verification", completed)
        self.assertIn("storage_and_notifications", state["pending_phases"])
        self.assertIn("first_login_verification", state["pending_phases"])

    def test_external_login_confirmation_is_derived_from_private_journal(self):
        records = [
            ["2026-12-05T00:00:00Z", "preflight", "complete", "retained",
             "panel_hostname=panel.example.test offsite_target=backup:stepanel"],
            ["2026-12-05T00:01:00Z", "commit", "complete", "manual",
             "core installation committed"],
            ["2026-12-05T00:02:00Z", "verification", "external_login_verified", "retained",
             "external_login=operator_confirmed_from_separate_network"],
        ]

        state = STATE_MODULE.derive_state(records, {}, "run.tsv")

        self.assertEqual(state["external_login_hostname"], "panel.example.test")
        self.assertEqual(state["external_login_verified_at"], "2026-12-05T00:02:00Z")
        self.assertNotIn("external_login", state["needs_revalidation"])

    def test_external_login_confirmation_does_not_survive_hostname_change(self):
        records = [
            ["2026-12-05T00:00:00Z", "preflight", "complete", "retained",
             "panel_hostname=old.example.test offsite_target=backup:stepanel"],
            ["2026-12-05T00:01:00Z", "verification", "external_login_verified", "retained",
             "external_login=operator_confirmed_from_separate_network"],
            ["2026-12-05T00:02:00Z", "preflight", "complete", "retained",
             "panel_hostname=new.example.test offsite_target=backup:stepanel"],
        ]

        state = STATE_MODULE.derive_state(records, {}, "run.tsv")

        self.assertNotIn("external_login_hostname", state)
        self.assertNotIn("external_login_verified_at", state)
        self.assertIn("external_login", state["needs_revalidation"])

    def test_interrupted_transaction_requires_operator_attention(self):
        records = [
            ["2026-12-04T00:00:00Z", "inventory", "started", "retained", "os=ubuntu:24.04"],
            ["2026-12-04T00:01:00Z", "recovery", "required", "manual", "inspect host"],
        ]

        state = STATE_MODULE.derive_state(records, {}, "run.tsv")

        self.assertEqual(state["state"], "requires_attention")
        self.assertEqual(state["current_phase"], "installation_transaction")


if __name__ == "__main__":
    unittest.main()
