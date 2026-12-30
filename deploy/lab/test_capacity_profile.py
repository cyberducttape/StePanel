"""Fast tests for the capacity probe's bounded HTTP diagnostics."""

import importlib.util
import json
import os
import subprocess
import tempfile
import unittest
import urllib.error
from pathlib import Path
from unittest.mock import Mock, patch


MODULE_PATH = Path(__file__).with_name("capacity-profile.py")
SPEC = importlib.util.spec_from_file_location("capacity_profile", MODULE_PATH)
capacity_profile = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(capacity_profile)


class FakeTLS:
    def __init__(self, response):
        self.response = response

    def __enter__(self):
        return self

    def __exit__(self, *_args):
        return None

    def close(self):
        pass

    def sendall(self, _data):
        pass

    def recv(self, size):
        chunk, self.response = self.response[:size], self.response[size:]
        return chunk


class FakeContext:
    check_hostname = True
    verify_mode = None

    def wrap_socket(self, _raw, server_hostname):
        return FakeTLS(self.response)

    def __init__(self, response):
        self.response = response


class FakeRaw:
    def __init__(self, response=b""):
        self.response = response

    def __enter__(self):
        return self

    def __exit__(self, *_args):
        return None

    def sendall(self, _data):
        pass

    def recv(self, size):
        chunk, self.response = self.response[:size], self.response[size:]
        return chunk


class CapacityProbeTest(unittest.TestCase):
    def test_route_continuity_probe_requires_success_and_site_identity(self):
        timings = {"failed_phase": ""}
        with patch.object(
            capacity_profile, "site_get",
            return_value=(200, 0.01,
                          "HTTP/1.1 200 OK\r\nContent-Length: 29\r\n\r\n"
                          "stepanel-capacity-route-identity\n", timings),
        ):
            result = capacity_profile.route_continuity_probe(
                "cap-000.localhost", "/identity.txt",
                "stepanel-capacity-route-identity")
        self.assertEqual(result["status"], 200)
        self.assertTrue(result["marker_present"])
        self.assertEqual(result["detail"], "")

        with patch.object(
            capacity_profile, "site_get",
            return_value=(200, 0.01,
                          "HTTP/1.1 200 OK\r\nContent-Length: 8\r\n\r\nwrong-site", timings),
        ):
            wrong_site = capacity_profile.route_continuity_probe(
                "cap-000.localhost", "/identity.txt",
                "stepanel-capacity-route-identity")
        self.assertFalse(wrong_site["marker_present"])
        self.assertTrue(wrong_site["detail"])

        with patch.object(
            capacity_profile, "site_get",
            return_value=(302, 0.01,
                          "HTTP/1.1 302 Found\r\n\r\n"
                          "stepanel-capacity-route-identity", timings),
        ):
            redirected = capacity_profile.route_continuity_probe(
                "cap-000.localhost", "/identity.txt",
                "stepanel-capacity-route-identity")
        self.assertEqual(redirected["status"], 302)
        self.assertTrue(redirected["detail"])

        with patch.object(
            capacity_profile, "site_get",
            return_value=(0, 15.0, "TimeoutError: unavailable",
                          {"failed_phase": "server_response"}),
        ):
            unavailable = capacity_profile.route_continuity_probe(
                "cap-000.localhost", "/identity.txt",
                "stepanel-capacity-route-identity")
        self.assertEqual(unavailable["status"], 0)
        self.assertEqual(unavailable["failed_phase"], "server_response")

    def test_route_provision_metrics_measure_preview_and_apply_and_failures(self):
        class RoutePanel:
            def __init__(self, responses):
                self.responses = iter(responses)
                self.calls = []

            def call(self, method, path, body):
                self.calls.append((method, path, body))
                return next(self.responses)

        metrics = capacity_profile.new_route_provision_metrics()
        panel = RoutePanel([(200, {"preview_token": "preview"}), (202, {})])
        with patch.object(
            capacity_profile.time, "monotonic",
            side_effect=[10.0, 10.0, 10.1, 10.1, 10.25, 10.4],
        ):
            capacity_profile.add_route(panel, "shop", "shop.example.test", metrics)
        self.assertEqual(
            {
                key: value
                for key, value in metrics.items()
                if key not in {"elapsed_s", "preview_elapsed_s", "apply_elapsed_s",
                               "_preview_samples_s", "_apply_samples_s",
                               "_apply_batch_samples_s"}
            },
            {
                "attempted": 1,
                "completed": 1,
                "failed": 0,
                "activation_batches_attempted": 1,
                "activation_batches_completed": 1,
                "preview_failed": 0,
                "apply_failed": 0,
            },
        )
        self.assertAlmostEqual(metrics["elapsed_s"], 0.4)
        self.assertAlmostEqual(metrics["preview_elapsed_s"], 0.1)
        self.assertAlmostEqual(metrics["apply_elapsed_s"], 0.15)
        self.assertAlmostEqual(metrics["_preview_samples_s"][0], 0.1)
        self.assertAlmostEqual(metrics["_apply_samples_s"][0], 0.15)
        self.assertEqual(len(panel.calls), 2)

        failed_metrics = capacity_profile.new_route_provision_metrics()
        failed_panel = RoutePanel([(503, {"error": "reload failed"})])
        with patch.object(
            capacity_profile.time, "monotonic",
            side_effect=[20.0, 20.0, 21.5, 21.5],
        ):
            with self.assertRaisesRegex(SystemExit, "route preview shop"):
                capacity_profile.add_route(
                    failed_panel, "shop", "shop.example.test", failed_metrics)
        self.assertEqual(failed_metrics, {
            "attempted": 1,
            "completed": 0,
            "failed": 1,
            "activation_batches_attempted": 1,
            "activation_batches_completed": 0,
            "elapsed_s": 1.5,
            "preview_elapsed_s": 1.5,
            "apply_elapsed_s": 0.0,
            "preview_failed": 1,
            "apply_failed": 0,
            "_preview_samples_s": [1.5],
            "_apply_samples_s": [0.0],
            "_apply_batch_samples_s": [],
        })

        apply_metrics = capacity_profile.new_route_provision_metrics()
        apply_panel = RoutePanel([
            (200, {"preview_token": "preview"}),
            (503, {"error": "activation failed"}),
        ])
        with patch.object(
            capacity_profile.time, "monotonic",
            side_effect=[30.0, 30.0, 30.2, 30.2, 31.2, 31.5],
        ):
            with self.assertRaisesRegex(SystemExit, "route apply shop"):
                capacity_profile.add_route(
                    apply_panel, "shop", "shop.example.test", apply_metrics)
        self.assertAlmostEqual(apply_metrics["preview_elapsed_s"], 0.2)
        self.assertAlmostEqual(apply_metrics["apply_elapsed_s"], 1.0)
        self.assertEqual(apply_metrics["preview_failed"], 0)
        self.assertEqual(apply_metrics["apply_failed"], 1)

    def test_route_batch_uses_one_preview_and_one_combined_activation(self):
        class RoutePanel:
            def __init__(self, responses):
                self.responses = iter(responses)
                self.calls = []

            def call(self, method, path, body):
                self.calls.append((method, path, body))
                return next(self.responses)

        domains = ["alias1-shop.localhost", "alias2-shop.localhost", "alias3-shop.localhost"]
        metrics = capacity_profile.new_route_provision_metrics()
        panel = RoutePanel([(200, {"preview_token": "preview"}), (202, {"domains": domains})])
        with patch.object(
            capacity_profile.time, "monotonic",
            side_effect=[10.0, 10.0, 10.1, 10.1, 10.25, 10.4],
        ):
            capacity_profile.add_route_batch(panel, "shop", domains, metrics)
        self.assertEqual(len(panel.calls), 2)
        self.assertEqual(panel.calls[0][2], {"site": "shop", "domains": domains})
        self.assertEqual(panel.calls[1][2], {
            "site": "shop", "domains": domains, "preview_token": "preview"})
        self.assertEqual(metrics["attempted"], 3)
        self.assertEqual(metrics["completed"], 3)
        self.assertEqual(metrics["activation_batches_attempted"], 1)
        self.assertEqual(metrics["activation_batches_completed"], 1)
        self.assertAlmostEqual(metrics["apply_elapsed_s"], 0.15)
        self.assertAlmostEqual(metrics["_apply_batch_samples_s"][0], 0.15)

        failed = capacity_profile.new_route_provision_metrics()
        failed_panel = RoutePanel([
            (200, {"preview_token": "preview"}),
            (503, {"error": "combined reload failed"}),
        ])
        with patch.object(
            capacity_profile.time, "monotonic",
            side_effect=[20.0, 20.0, 20.1, 20.1, 21.1, 21.2],
        ):
            with self.assertRaisesRegex(SystemExit, "route batch apply shop"):
                capacity_profile.add_route_batch(failed_panel, "shop", domains, failed)
        self.assertEqual(failed["attempted"], 3)
        self.assertEqual(failed["failed"], 3)
        self.assertEqual(failed["activation_batches_attempted"], 1)
        self.assertEqual(failed["activation_batches_completed"], 0)
        self.assertEqual(failed["apply_failed"], 3)

    def test_short_measurement_fails_before_panel_setup(self):
        with patch.object(capacity_profile, "DURATION", 60), patch.object(
            capacity_profile, "Panel"
        ) as panel_type:
            with self.assertRaisesRegex(SystemExit, "too short for an idle-boundary probe"):
                capacity_profile.main()
        panel_type.assert_not_called()

    def test_idle_boundary_schedule_repeats_after_timeout_with_margin(self):
        self.assertEqual(
            capacity_profile.idle_boundary_schedule(600, 60, 2),
            [62, 124, 186, 248, 310, 372, 434, 496, 558],
        )
        self.assertEqual(capacity_profile.idle_boundary_schedule(61, 60, 2), [])
        with self.assertRaisesRegex(ValueError, "duration must be non-negative"):
            capacity_profile.idle_boundary_schedule(-1, 60, 2)
        with self.assertRaisesRegex(ValueError, "idle timeout positive"):
            capacity_profile.idle_boundary_schedule(600, 0, 2)

    def test_selinux_mount_check_requires_selinuxfs_at_runtime_path(self):
        with tempfile.TemporaryDirectory() as temporary:
            mount = Path(temporary, "selinux mount")
            mount.mkdir()
            mountinfo = Path(temporary, "mountinfo")

            # A present /sys/fs/selinux-like directory is not sufficient.
            mountinfo.write_text(
                "36 25 0:32 / /other rw,nosuid - selinuxfs selinuxfs rw\n",
                encoding="utf-8",
            )
            self.assertFalse(capacity_profile.selinuxfs_is_mounted(
                str(mount), str(mountinfo)
            ))

            # mountinfo escapes spaces in mount points as octal sequences.
            escaped_mount = mount.as_posix().replace(" ", chr(92) + "040")
            mountinfo.write_text(
                f"36 25 0:32 / {escaped_mount} "
                "rw,nosuid - selinuxfs selinuxfs rw\n",
                encoding="utf-8",
            )
            self.assertTrue(capacity_profile.selinuxfs_is_mounted(
                str(mount), str(mountinfo)
            ))

    def test_selinux_restore_skips_unmounted_selinux_and_times_out(self):
        with tempfile.TemporaryDirectory() as temporary:
            mount = Path(temporary, "selinux")
            mount.mkdir()
            mountinfo = Path(temporary, "mountinfo")
            mountinfo.write_text("", encoding="utf-8")
            with patch.object(capacity_profile.subprocess, "run") as run:
                capacity_profile.restore_selinux_context(
                    str(Path(temporary, "probe.php")), str(mount), str(mountinfo)
                )
                run.assert_not_called()

            mountinfo.write_text(
                f"36 25 0:32 / {mount} rw,nosuid - selinuxfs selinuxfs rw\n",
                encoding="utf-8",
            )
            with patch.object(
                capacity_profile.subprocess,
                "run",
                side_effect=subprocess.TimeoutExpired("restorecon", 30),
            ):
                with self.assertRaisesRegex(SystemExit, "timed out after 30 seconds"):
                    capacity_profile.restore_selinux_context(
                        str(Path(temporary, "probe.php")), str(mount), str(mountinfo)
                    )

    def test_selinux_restore_runs_restorecon_and_propagates_command_failure(self):
        with tempfile.TemporaryDirectory() as temporary:
            mount = Path(temporary, "selinux")
            mount.mkdir()
            mountinfo = Path(temporary, "mountinfo")
            mountinfo.write_text(
                f"36 25 0:32 / {mount} rw,nosuid - selinuxfs selinuxfs rw\n",
                encoding="utf-8",
            )
            path = str(Path(temporary, "probe.php"))
            with patch.object(
                capacity_profile.subprocess,
                "run",
                return_value=subprocess.CompletedProcess(
                    ["restorecon"], 0, stdout="", stderr=""
                ),
            ) as run:
                capacity_profile.restore_selinux_context(
                    path, str(mount), str(mountinfo)
                )
                run.assert_called_once_with(
                    ["restorecon", "-F", path], check=False,
                    capture_output=True, text=True, timeout=30,
                )

            with patch.object(
                capacity_profile.subprocess,
                "run",
                return_value=subprocess.CompletedProcess(
                    ["restorecon"], 1, stdout="", stderr="label denied"
                ),
            ):
                with self.assertRaisesRegex(SystemExit, "label denied"):
                    capacity_profile.restore_selinux_context(
                        path, str(mount), str(mountinfo)
                    )

    def test_linux_pressure_stall_parser_keeps_averages_and_totals(self):
        parsed = capacity_profile.pressure_stats(
            "some avg10=1.25 avg60=0.50 avg300=0.10 total=123456\n"
            "full avg10=0.05 avg60=0.02 avg300=0.01 total=456\n"
            "unknown avg10=99 total=999\n"
            "some avg10=bad total=not-a-number\n"
        )
        self.assertEqual(parsed, {
            "some_avg10": 1.25,
            "some_avg60": 0.5,
            "some_avg300": 0.1,
            "some_total": 123456,
            "full_avg10": 0.05,
            "full_avg60": 0.02,
            "full_avg300": 0.01,
            "full_total": 456,
        })

    def test_linux_pressure_stall_percentage_uses_interval_microseconds(self):
        self.assertEqual(capacity_profile.pressure_stall_pct(300_000, 100_000, 2), 10.0)
        self.assertEqual(capacity_profile.pressure_stall_pct(100, 200, 1), 0)
        self.assertIsNone(capacity_profile.pressure_stall_pct(100, None, 1))

    def test_linux_pressure_reader_reports_missing_sources(self):
        with patch("builtins.open", side_effect=OSError("pressure unavailable")):
            metrics, availability = capacity_profile.read_pressure()

        self.assertEqual(metrics, {})
        self.assertEqual(set(availability), {"cpu", "memory", "io"})
        for source in availability.values():
            self.assertFalse(source["available"])
            self.assertIn("pressure unavailable", source["error"])

    def test_linux_pressure_reader_reports_available_metrics(self):
        from unittest.mock import mock_open

        content = "some avg10=0.25 avg60=0.10 avg300=0.05 total=1000\n"
        with patch("builtins.open", mock_open(read_data=content)):
            metrics, availability = capacity_profile.read_pressure()

        self.assertEqual(metrics["cpu_some_avg10"], 0.25)
        self.assertTrue(all(source["available"] for source in availability.values()))
        self.assertTrue(all(source["error"] is None for source in availability.values()))

    def test_diskstats_parser_aggregates_whole_devices_and_ignores_partitions(self):
        parsed = capacity_profile.parse_diskstats(
            "8 0 sda 100 0 2000 50 80 0 4000 90 2 120 160\n"
            "8 1 sda1 900 0 9000 50 800 0 8000 90 2 120 160\n"
            "259 0 nvme0n1 10 0 100 5 20 0 400 8 0 13 20\n"
        )
        self.assertEqual(parsed, {
            "reads": 110,
            "read_sectors": 2100,
            "read_ms": 55,
            "writes": 100,
            "write_sectors": 4400,
            "write_ms": 98,
            "io_ms": 133,
            "weighted_io_ms": 180,
        })
        devices = capacity_profile.parse_diskstats_devices(
            "8 0 sda 100 0 2000 50 80 0 4000 90 2 120 160\n"
            "8 1 sda1 900 0 9000 50 800 0 8000 90 2 120 160\n"
            "259 0 nvme0n1 10 0 100 5 20 0 400 8 0 13 20\n"
        )
        self.assertEqual(set(devices), {"sda", "nvme0n1"})
        self.assertEqual(devices["sda"], {
            "reads": 100, "read_sectors": 2000, "read_ms": 50,
            "writes": 80, "write_sectors": 4000, "write_ms": 90,
            "io_ms": 120, "weighted_io_ms": 160,
        })

    def test_disk_device_interval_and_summary_keep_devices_separate(self):
        zero = {key: 0 for key in (
            "reads", "read_sectors", "read_ms", "writes", "write_sectors",
            "write_ms", "io_ms", "weighted_io_ms",
        )}
        current = {
            "reads": 2, "read_sectors": 2048, "read_ms": 100,
            "writes": 1, "write_sectors": 1024, "write_ms": 80,
            "io_ms": 500, "weighted_io_ms": 900,
        }
        metrics = capacity_profile.disk_device_interval(current, zero, 2)
        self.assertEqual(metrics, {
            "read_mib_s": 0.5,
            "write_mib_s": 0.2,
            "read_await_ms": 50.0,
            "write_await_ms": 80.0,
            "busy_pct": 25.0,
            "weighted_queue_depth": 0.45,
        })
        summary = capacity_profile.summarize_disk_devices([
            {"disk_devices": {"sda": metrics, "nvme0n1": {**metrics, "busy_pct": 80.0}}},
            {"disk_devices": {"sda": {**metrics, "busy_pct": 50.0}}},
        ])
        self.assertEqual(summary["sda"]["busy_pct"], {"max": 50.0, "mean": 37.5})
        self.assertEqual(summary["nvme0n1"]["busy_pct"], {"max": 80.0, "mean": 80.0})

    def test_resource_samples_are_flushed_and_periodically_synced_as_jsonl(self):
        with tempfile.NamedTemporaryFile(mode="w+", encoding="utf-8") as output:
            with patch.object(capacity_profile.os, "fsync") as fsync:
                capacity_profile.append_resource_sample(output, {"t": 2, "disk_devices": {}}, 1)
                fsync.assert_not_called()
                capacity_profile.append_resource_sample(output, {"t": 32, "disk_devices": {}}, 15)
                fsync.assert_called_once_with(output.fileno())
            output.seek(0)
            rows = [json.loads(line) for line in output]
        self.assertEqual(rows, [
            {"t": 2, "disk_devices": {}},
            {"t": 32, "disk_devices": {}},
        ])

    def test_backup_poll_retries_connection_refusal_only_inside_restart_window(self):
        class FakePanel:
            def call(self, *_args):
                raise urllib.error.URLError(ConnectionRefusedError(111, "refused"))

        restart = {"started": 100, "ready": None, "error": None}
        self.assertIsNone(capacity_profile.read_job_state_during_restart(
            FakePanel(), "backup-1", restart, now=101))

        restart["error"] = "the host was not ready after restart"
        with self.assertRaisesRegex(SystemExit, "failed panel restart"):
            capacity_profile.read_job_state_during_restart(
                FakePanel(), "backup-1", restart, now=102)

        restart["error"] = None
        with self.assertRaisesRegex(SystemExit, "did not become ready within 300s"):
            capacity_profile.read_job_state_during_restart(
                FakePanel(), "backup-1", restart, now=401)

        restart["started"] = None
        with self.assertRaises(urllib.error.URLError):
            capacity_profile.read_job_state_during_restart(
                FakePanel(), "backup-1", restart, now=402)

    def test_database_probe_creation_is_caddy_group_readable_and_private_to_others(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "probe.php"
            capacity_profile.create_capacity_database_probe(
                path, "<?php echo 'ok';\n", os.getuid(), os.getgid())
            metadata = path.stat()
            self.assertEqual(metadata.st_uid, os.getuid())
            self.assertEqual(metadata.st_gid, os.getgid())
            self.assertEqual(metadata.st_mode & 0o777, 0o640)
            self.assertEqual(path.read_text(encoding="utf-8"), "<?php echo 'ok';\n")

            target = Path(directory) / "target.php"
            target.write_text("untouched", encoding="utf-8")
            replacement = Path(directory) / "replacement.php"
            replacement.symlink_to(target)
            with self.assertRaises(FileExistsError):
                capacity_profile.create_capacity_database_probe(
                    replacement, "<?php echo 'bad';\n", os.getuid(), os.getgid())
            self.assertEqual(target.read_text(encoding="utf-8"), "untouched")

    def test_create_site_requires_a_real_document_root_from_the_api(self):
        class FakePanel:
            def __init__(self, document_root):
                self.document_root = document_root

            def call(self, method, path, body):
                if path == "/api/sites":
                    return 202, {"job_id": "job-1", "document_root": self.document_root}
                if method == "POST" and path == "/api/sites/deploy":
                    if "preview_token" in body:
                        return 202, {}
                    return 200, {"preview_token": "preview"}
                raise AssertionError(f"unexpected API call: {method} {path}")

            def wait_job(self, _job_id):
                return {"state": "completed"}

        with patch.object(capacity_profile.os.path, "isdir", return_value=True), \
                patch.object(capacity_profile.os.path, "islink", return_value=False):
            self.assertEqual(capacity_profile.create_site(
                FakePanel("/home/cap-000/public_html"), "cap-000", "cap-000.localhost"),
                "/home/cap-000/public_html")

        with self.assertRaisesRegex(SystemExit, "document_root is missing or unsafe"):
            with patch.object(capacity_profile.os.path, "isdir", return_value=False):
                capacity_profile.create_site(
                    FakePanel("/var/www/sites/cap-000/public"), "cap-000", "cap-000.localhost")

        with self.assertRaisesRegex(SystemExit, "absolute document_root"):
            capacity_profile.create_site(FakePanel(None), "cap-000", "cap-000.localhost")

    def test_capacity_database_php_probe_uses_least_privilege_credentials_and_atomic_writes(self):
        for engine, driver, upsert in (
            ("mariadb", "new mysqli", "ON DUPLICATE KEY UPDATE"),
            ("mysql", "new mysqli", "ON DUPLICATE KEY UPDATE"),
            ("postgresql", "pg_connect", "ON CONFLICT"),
        ):
            source = capacity_profile.capacity_database_probe_source(
                engine, "cap_db", "cap_user", "Secret-Pass_123", "cap-site")
            self.assertIn(driver, source)
            self.assertIn(upsert, source)
            self.assertIn("CREATE TABLE IF NOT EXISTS", source)
            self.assertIn("database write failed", source)
            self.assertIn("database read failed", source)
            self.assertNotIn("Secret-Pass_123", source)
            self.assertIn("json_encode(['ok' => true, 'site' => \"cap-site\", 'writes' => $writes])", source)

    def test_capacity_database_response_decodes_chunked_transfer_encoding(self):
        body = '{"ok":true,"site":"cap-000","writes":1}'
        chunked = (f"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n"
                   f"Content-Type: application/json\r\n\r\n"
                   f"{len(body):x}\r\n{body}\r\n0\r\n\r\n")
        self.assertEqual(
            capacity_profile.parse_capacity_database_response(200, chunked, "cap-000"),
            {"ok": True, "site": "cap-000", "writes": 1},
        )
        self.assertIsNone(capacity_profile.parse_capacity_database_response(
            200, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nzz\r\n"))

    def test_capacity_database_response_requires_success_json_and_write_counter(self):
        good = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n{\"ok\":true,\"writes\":2}"
        self.assertEqual(capacity_profile.parse_capacity_database_response(200, good),
                         {"ok": True, "writes": 2})
        identified = "HTTP/1.1 200 OK\r\n\r\n{\"ok\":true,\"site\":\"cap-000\",\"writes\":1}"
        self.assertEqual(capacity_profile.parse_capacity_database_response(200, identified, "cap-000"),
                         {"ok": True, "site": "cap-000", "writes": 1})
        self.assertIsNone(capacity_profile.parse_capacity_database_response(200, identified, "another-site"))
        self.assertIsNone(capacity_profile.parse_capacity_database_response(503, good))
        self.assertIsNone(capacity_profile.parse_capacity_database_response(
            200, "HTTP/1.1 200 OK\r\n\r\n{\"ok\":false,\"writes\":0}"))
        self.assertIsNone(capacity_profile.parse_capacity_database_response(
            200, "HTTP/1.1 200 OK\r\n\r\n[]"))
        self.assertIsNone(capacity_profile.parse_capacity_database_response(
            200, "HTTP/1.1 200 OK\r\n\r\n{\"ok\":true,\"writes\":true}"))
        self.assertIsNone(capacity_profile.parse_capacity_database_response(
            200, "HTTP/1.1 200 OK\r\n\r\nnot-json"))

    def test_main_requires_the_disposable_install_credentials(self):
        with patch.object(capacity_profile, "PASSWORD", ""), \
                patch.object(capacity_profile, "TOTP_SECRET", ""):
            with self.assertRaisesRegex(SystemExit, "STEPANEL_ADMIN_PASSWORD and STEPANEL_ADMIN_TOTP_SECRET"):
                capacity_profile.main()

    def test_main_requires_database_write_clients(self):
        with patch.object(capacity_profile, "PASSWORD", "test"), \
                patch.object(capacity_profile, "TOTP_SECRET", "test"), \
                patch.object(capacity_profile, "DATABASE_CLIENTS", 0):
            with self.assertRaisesRegex(SystemExit, "CAPACITY_DATABASE_CLIENTS"):
                capacity_profile.main()

    def test_main_stops_on_representative_site_failure_before_scale_out(self):
        panel = Mock()
        with patch.object(capacity_profile, "PASSWORD", "test"), \
                patch.object(capacity_profile, "TOTP_SECRET", "test"), \
                patch.object(capacity_profile, "DATABASE_CLIENTS", 1), \
                patch.object(capacity_profile, "Panel", return_value=panel), \
                patch.object(capacity_profile, "create_site", return_value="/srv/cap-000") as create_site, \
                patch.object(capacity_profile, "site_get", return_value=(503, 0.1, "PHP failed", {})) as site_get, \
                patch.object(capacity_profile, "log"):
            with self.assertRaisesRegex(SystemExit, "representative PHP site failed before scale-out"):
                capacity_profile.main()

        create_site.assert_called_once()
        self.assertEqual(create_site.call_args.args[:3],
                         (panel, "cap-000", "cap-000.localhost"))
        self.assertIsInstance(create_site.call_args.args[3], dict)
        site_get.assert_called_once_with("cap-000.localhost")

    def probe(self, response):
        context = FakeContext(response)
        with patch.object(capacity_profile.ssl, "create_default_context", return_value=context), \
                patch.object(capacity_profile.socket, "create_connection", return_value=FakeRaw()):
            return capacity_profile.site_get("example.localhost")

    def test_http_failure_includes_bounded_response_detail(self):
        status, elapsed, detail, timings = self.probe(
            b"HTTP/1.1 503 Service Unavailable\r\nContent-Type: text/plain\r\n\r\nphp-fpm saturated"
        )
        self.assertEqual(status, 503)
        self.assertGreaterEqual(elapsed, 0)
        self.assertIn("php-fpm saturated", detail)
        self.assertGreaterEqual(timings["tcp_connect_s"], 0)
        self.assertGreaterEqual(timings["tls_handshake_s"], 0)
        self.assertGreaterEqual(timings["time_to_first_byte_s"], 0)
        self.assertGreaterEqual(timings["response_transfer_s"], 0)
        self.assertEqual(timings["failed_phase"], "")

    def test_http_capacity_probe_skips_tls_and_uses_port_80(self):
        response = FakeRaw(b"HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
        with patch.object(capacity_profile.socket, "create_connection", return_value=response) as connect:
            status, _elapsed, _detail, timings = capacity_profile.site_get(
                "example.localhost", scheme="http")
        self.assertEqual(status, 200)
        connect.assert_called_once_with(("127.0.0.1", 80), timeout=15)
        self.assertEqual(timings["client_setup_s"], 0)
        self.assertIsNone(timings["tls_handshake_s"])
        self.assertGreaterEqual(timings["tcp_connect_s"], 0)
        self.assertGreaterEqual(timings["time_to_first_byte_s"], 0)

    def test_slowest_site_samples_are_bounded_and_ranked(self):
        samples = []
        for latency_ms in (1200, 3000, 900, 2200):
            capacity_profile.retain_slowest_site_sample(
                samples, {"latency_ms": latency_ms}, limit=2)
        self.assertEqual([sample["latency_ms"] for sample in samples], [3000, 2200])

    def test_connection_failure_is_reported(self):
        with patch.object(capacity_profile.ssl, "create_default_context", return_value=FakeContext(b"")), \
                patch.object(capacity_profile.socket, "create_connection", side_effect=TimeoutError("probe timeout")):
            status, _elapsed, detail, timings = capacity_profile.site_get("example.localhost")
        self.assertEqual(status, 0)
        self.assertIn("probe timeout", detail)
        self.assertEqual(timings["failed_phase"], "tcp_connect")
        self.assertIsNone(timings["tls_handshake_s"])

    def test_response_detail_is_bounded(self):
        response = b"HTTP/1.1 500 Error\r\nX-Test: yes\r\n\r\n" + b"x" * 4096
        _status, _elapsed, detail, _timings = self.probe(response)
        self.assertLessEqual(len(detail), 512)

    def test_server_response_timeout_is_attributed_to_first_byte_phase(self):
        class TimeoutTLS(FakeTLS):
            def recv(self, _size):
                raise TimeoutError("waiting for first response byte")

        context = FakeContext(b"")
        context.wrap_socket = lambda _raw, server_hostname: TimeoutTLS(b"")
        with patch.object(capacity_profile.ssl, "create_default_context", return_value=context), \
                patch.object(capacity_profile.socket, "create_connection", return_value=FakeRaw()):
            status, _elapsed, detail, timings = capacity_profile.site_get("example.localhost")
        self.assertEqual(status, 0)
        self.assertIn("first response byte", detail)
        self.assertEqual(timings["failed_phase"], "server_response")
        self.assertGreaterEqual(timings["time_to_first_byte_s"], 0)

    def test_tls_handshake_failure_is_attributed_to_tls_phase(self):
        context = FakeContext(b"")
        context.wrap_socket = lambda _raw, server_hostname: (_ for _ in ()).throw(
            TimeoutError("TLS handshake timeout"))
        with patch.object(capacity_profile.ssl, "create_default_context", return_value=context), \
                patch.object(capacity_profile.socket, "create_connection", return_value=FakeRaw()):
            status, _elapsed, detail, timings = capacity_profile.site_get("example.localhost")
        self.assertEqual(status, 0)
        self.assertIn("TLS handshake timeout", detail)
        self.assertEqual(timings["failed_phase"], "tls_handshake")
        self.assertGreaterEqual(timings["tls_handshake_s"], 0)

    def test_site_runtime_metrics_are_aggregated_with_sample_age(self):
        body = "\n".join([
            'stepanel_site_fpm_probe_up{site="cap-001"} 1',
            'stepanel_site_fpm_saturated{site="cap-001",php_version="8.4"} 1',
            'stepanel_site_fpm_active_workers{site="cap-001",php_version="8.4"} 5',
            'stepanel_site_fpm_active_workers{site="cap-001",php_version="8.3"} 8',
            'stepanel_site_fpm_listen_queue{site="cap-001",php_version="8.4"} 3',
            'stepanel_site_fpm_listen_queue{site="cap-001",php_version="8.3"} 0',
            'stepanel_site_fpm_slow_requests{site="cap-001",php_version="8.4"} 2',
            'stepanel_site_fpm_slow_requests{site="cap-001",php_version="8.3"} 11',
            'stepanel_site_fpm_sample_timestamp_seconds{site="cap-001"} 900',
            'stepanel_site_resource_cpu_quota_utilization_percent{site="cap-001"} 87.5',
            'stepanel_site_resource_memory_current_bytes{site="cap-001"} 75',
            'stepanel_site_resource_memory_max_bytes{site="cap-001"} 100',
            'stepanel_site_resource_memory_current_bytes{site="cap-002"} 0',
            'stepanel_site_resource_memory_max_bytes{site="cap-002"} 0',
            'stepanel_site_fpm_active_workers{site="not a site"} 99',
            'unrelated_metric{site="cap-001"} 99',
        ])
        sample = capacity_profile.parse_site_runtime_metrics(body, now=1000)
        self.assertEqual(sample["sites_sampled"], 2)
        self.assertEqual(sample["fpm_available_sites"], 1)
        self.assertEqual(sample["saturated_sites"], 1)
        self.assertEqual(sample["max_active_workers"], 8)
        self.assertEqual(sample["max_listen_queue"], 3)
        self.assertEqual(sample["max_slow_requests"], 11)
        self.assertEqual(sample["max_site_cpu_quota_utilization_pct"], 87.5)
        self.assertEqual(sample["max_site_memory_limit_utilization_pct"], 75.0)
        self.assertEqual(sample["oldest_fpm_sample_age_s"], 100.0)
        self.assertEqual(sample["fpm_unavailable_site_count"], 1)
        self.assertEqual(sample["fpm_unavailable_sites"], ["cap-002"])
        self.assertEqual(sample["saturated_site_names"], ["cap-001"])

    def test_site_runtime_metric_summary_marks_failed_scrapes(self):
        summary = capacity_profile.summarize_runtime_metrics([
            {"status": 200, "metrics": {"saturated_sites": 2, "max_listen_queue": 4,
                                         "fpm_unavailable_site_count": 3,
                                         "fpm_unavailable_sites": ["cap-1", "cap-2"],
                                         "saturated_site_names": ["cap-4"]}},
            {"status": 503, "detail": "metrics unavailable"},
        ])
        self.assertEqual(summary["scrapes"], 2)
        self.assertEqual(summary["failed_scrapes"], 1)
        self.assertEqual(summary["peak"]["saturated_sites"], 2)
        self.assertEqual(summary["peak"]["max_listen_queue"], 4)
        self.assertEqual(summary["max_sites_without_fpm_sample"], 3)
        self.assertEqual(summary["fpm_unavailable_site_samples"], ["cap-1", "cap-2"])
        self.assertEqual(summary["saturated_site_samples"], ["cap-4"])

    def test_window_summary_accepts_site_and_admin_sample_shapes(self):
        site_results = [
            (10, 200, 0.1, {"total_s": 0.1}),
            (20, 503, 0.2, {"total_s": 0.2}),
            (30, 200, 0.3, {"total_s": 0.3}),
        ]
        admin_results = [
            (10, 200, 0.01),
            (20, 503, 0.02),
            (30, 200, 0.03),
        ]

        self.assertEqual(
            capacity_profile.window_latencies(site_results, False, 20, 30),
            [0.1],
        )
        self.assertEqual(
            capacity_profile.window_latencies(admin_results, True, 20, 30),
            [0.03],
        )

    def test_window_status_counts_include_failures_for_each_window(self):
        results = [
            (10, 200, 0.1, {}),
            (15, 0, 15.0, {}),
            (20, 503, 0.2, {}),
            (30, 200, 0.3, {}),
        ]
        baseline = capacity_profile.window_status_counts(results, False, 20, 25)
        heavy = capacity_profile.window_status_counts(results, True, 20, 25)
        self.assertEqual(baseline["requests"], 3)
        self.assertEqual(baseline["errors"], 1)
        self.assertEqual(baseline["status_counts"], {0: 1, 200: 2})
        self.assertEqual(heavy["requests"], 1)
        self.assertEqual(heavy["errors"], 1)
        self.assertEqual(heavy["status_counts"], {503: 1})

    def test_failed_site_runtime_diagnostic_is_site_scoped_and_reports_missing_data(self):
        body = "\n".join([
            'stepanel_site_fpm_probe_up{site="cap-001"} 1',
            'stepanel_site_fpm_saturated{site="cap-001",php_version="8.4"} 1',
            'stepanel_site_fpm_active_workers{site="cap-001",php_version="8.4"} 3',
            'stepanel_site_fpm_active_workers{site="cap-001",php_version="8.3"} 2',
            'stepanel_site_fpm_listen_queue{site="cap-001",php_version="8.4"} 4',
            'stepanel_site_fpm_slow_requests{site="cap-001",php_version="8.4"} 7',
            'stepanel_site_fpm_sample_timestamp_seconds{site="cap-001"} 900',
            'stepanel_site_resource_cpu_quota_utilization_percent{site="cap-001"} 80',
            'stepanel_site_resource_memory_current_bytes{site="cap-001"} 75',
            'stepanel_site_resource_memory_max_bytes{site="cap-001"} 100',
            'stepanel_site_fpm_probe_up{site="cap-002"} 0',
        ])
        details = capacity_profile.parse_site_runtime_diagnostic(
            body, "cap-001", now=1000)
        self.assertEqual(details["fpm_probe_up"], 1)
        self.assertTrue(details["fpm_saturated"])
        self.assertEqual(details["fpm_active_workers"], 5)
        self.assertEqual(details["fpm_listen_queue"], 4)
        self.assertEqual(details["fpm_slow_requests"], 7)
        self.assertEqual(details["cpu_quota_utilization_pct"], 80)
        self.assertEqual(details["memory_limit_utilization_pct"], 75)
        self.assertEqual(details["fpm_sample_age_s"], 100)
        self.assertEqual(
            capacity_profile.parse_site_runtime_diagnostic(body, "cap-003"),
            {"site": "cap-003", "sampled": False},
        )

    def test_slow_success_and_failure_keep_nearest_site_runtime_evidence(self):
        body = "\n".join([
            'stepanel_site_fpm_probe_up{site="cap-001"} 1',
            'stepanel_site_fpm_listen_queue{site="cap-001",php_version="8.4"} 2',
            'stepanel_site_fpm_sample_timestamp_seconds{site="cap-001"} 900',
        ])
        slow = capacity_profile.site_runtime_evidence(
            200, 13.2, "cap-001.localhost", body, 1000, now=1010)
        self.assertEqual(slow["site"], "cap-001")
        self.assertEqual(slow["fpm_listen_queue"], 2)
        self.assertEqual(slow["fpm_sample_age_s"], 110)
        self.assertEqual(slow["scrape_age_s"], 10)

        failed = capacity_profile.site_runtime_evidence(
            503, 1.1, "cap-001.localhost", body, 1000, now=1010)
        self.assertEqual(failed, slow)
        self.assertIsNone(capacity_profile.site_runtime_evidence(
            200, 0.1, "cap-001.localhost", body, 1000, now=1010))

        # Alias domains report the pool of the site that serves them.
        alias = capacity_profile.site_runtime_evidence(
            200, 13.2, "alias3-cap-001.localhost", body, 1000, now=1010)
        self.assertEqual(alias, slow)

    def test_site_for_domain_maps_aliases_to_their_site(self):
        for site, domain in capacity_profile.alias_domains(["cap-001", "cap-002"], 6):
            self.assertEqual(capacity_profile.site_for_domain(domain), site)
        self.assertEqual(capacity_profile.site_for_domain("cap-001.localhost"), "cap-001")
        self.assertEqual(capacity_profile.site_for_domain("cap-heavy-0.localhost"), "cap-heavy-0")


class RequestTimelineTest(unittest.TestCase):
    def test_buckets_by_request_start_time(self):
        started = 1000.0
        results = [
            (1001.0, 200, 0.5, {}),   # started at 0.5 s
            (1018.0, 0, 15.0, {}),    # started at 3 s, timed out
            (1007.0, 200, 0.1, {}),   # started at 6.9 s
        ]
        self.assertEqual(capacity_profile.request_timeline(results, started), [[0, 1, 1], [5, 1, 0]])


class EnvelopeSeedTests(unittest.TestCase):
    def test_alias_domains_reach_the_envelope_ratio(self):
        sites = [f"cap-{index:03d}" for index in range(500)]
        aliases = capacity_profile.alias_domains(sites, 2000)
        self.assertEqual(len(aliases), 1500)
        self.assertEqual(len({domain for _, domain in aliases}), 1500)
        per_site = {}
        for site, domain in aliases:
            self.assertTrue(domain.endswith(f"-{site}.localhost"), domain)
            per_site[site] = per_site.get(site, 0) + 1
        self.assertEqual(set(per_site.values()), {3})

    def test_alias_domains_never_go_negative(self):
        self.assertEqual(capacity_profile.alias_domains(["cap-000", "cap-001"], 1), [])
        self.assertEqual(capacity_profile.alias_domains([], 10), [])

    def test_accounts_own_disjoint_sites_within_the_plan_limit(self):
        sites = [f"cap-{index:03d}" for index in range(500)]
        plan = capacity_profile.plan_accounts(sites, 100, 5)
        self.assertEqual(len(plan), 100)
        owned = [site for assigned in plan.values() for site in assigned]
        self.assertEqual(sorted(owned), sites)
        self.assertTrue(all(len(assigned) <= 5 for assigned in plan.values()))
        self.assertTrue(all(len(name) <= 32 and name.isalnum() for name in plan))

    def test_sites_beyond_the_account_capacity_stay_unassigned(self):
        plan = capacity_profile.plan_accounts([f"s{index}" for index in range(11)], 2, 5)
        self.assertEqual(plan, {"capacct000": ["s0", "s1", "s2", "s3", "s4"], "capacct001": ["s5", "s6", "s7", "s8", "s9"]})
        self.assertEqual(capacity_profile.plan_accounts(["s0"], 0, 5), {})

    def test_isolation_requires_exactly_the_owned_sites(self):
        self.assertIsNone(capacity_profile.isolation_violation(["a", "b"], ["b", "a"]))
        self.assertIn("unexpected ['c']", capacity_profile.isolation_violation(["a", "b"], ["a", "b", "c"]))
        self.assertIn("missing ['b']", capacity_profile.isolation_violation(["a", "b"], ["a"]))


class ScheduledAndRestartTests(unittest.TestCase):
    def test_heavy_job_measurement_records_running_and_completion(self):
        job = {"job": "backup-1", "enqueued": 10.0}
        self.assertFalse(capacity_profile.record_heavy_job_state(
            job, {"state": "queued"}, 11.0))
        self.assertNotIn("running_at", job)
        self.assertFalse(capacity_profile.record_heavy_job_state(
            job, {"state": "running"}, 12.0))
        self.assertEqual(job["running_at"], 12.0)
        self.assertTrue(capacity_profile.record_heavy_job_state(
            job, {"state": "completed"}, 18.0))
        self.assertEqual((job["state"], job["finished_at"]), ("completed", 18.0))

    def test_parse_job_time_handles_nanoseconds_and_z(self):
        self.assertAlmostEqual(capacity_profile.parse_job_time("2026-11-25T02:40:17.123456789Z"),
                               capacity_profile.parse_job_time("2026-11-25T02:40:17.123456Z"), places=5)
        self.assertIsNone(capacity_profile.parse_job_time(""))
        # Go trims trailing zeros; Python 3.9 accepts only 3 or 6 digits.
        self.assertAlmostEqual(capacity_profile.parse_job_time("2026-11-25T02:40:17.5Z") % 60, 17.5, places=5)

    def test_errors_inside_a_restart_window_are_excluded(self):
        results = [(10.0, 200, 0.1), (20.0, 503, 0.1), (21.0, 0, 0.1), (40.0, 500, 0.1)]
        self.assertEqual(capacity_profile.errors_outside_windows(results, [(19.0, 25.0)]), 1)
        self.assertEqual(capacity_profile.errors_outside_windows(results, []), 3)

    def test_scheduled_jobs_must_run_complete_and_not_duplicate(self):
        base = capacity_profile.parse_job_time("2026-11-25T03:00:00Z")
        def job(site, minute, state="completed", kind="site.backup", job_id=None):
            return {"kind": kind, "user": site, "state": state, "id": job_id or f"{site}-{minute}",
                    "started_at": f"2026-11-25T03:{minute:02d}:00Z"}
        jobs = [job("cap-000", 5), job("cap-000", 10), job("cap-001", 5), job("cap-002", 1, kind="site.create")]
        count, problems = capacity_profile.scheduled_job_findings(jobs, ["cap-000", "cap-001"], base, 150)
        self.assertEqual((count, problems), (3, []))
        count, problems = capacity_profile.scheduled_job_findings(
            jobs + [job("cap-001", 6, job_id="dup")], ["cap-000", "cap-001", "cap-002"], base, 150)
        self.assertEqual(count, 4)
        self.assertTrue(any("dup ran 60s" in p for p in problems), problems)
        self.assertTrue(any("cap-002: no scheduled backup ran" in p for p in problems), problems)
        # A short measurement can finish before the next scheduled tick.
        count, problems = capacity_profile.scheduled_job_findings(
            [], ["cap-002"], base, 150, require_run=False)
        self.assertEqual((count, problems), (0, []))
        count, problems = capacity_profile.scheduled_job_findings(
            [job("cap-000", 5)], ["cap-000"], base, 150,
            require_run=False, until=base + 60)
        self.assertEqual((count, problems), (0, []))
        _, problems = capacity_profile.scheduled_job_findings([job("cap-000", 5, state="dead-letter")], ["cap-000"], base, 150)
        self.assertTrue(any("ended dead-letter" in p for p in problems), problems)
        # Jobs that started before measurement are not counted.
        count, problems = capacity_profile.scheduled_job_findings([job("cap-000", 5)], ["cap-000"], base + 3600, 150)
        self.assertEqual(count, 0)


if __name__ == "__main__":
    unittest.main()
