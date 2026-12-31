#!/usr/bin/env python3
"""Installed-host capacity profile for StePanel.

Runs on a disposable host where StePanel is installed (the lab install smoke
leaves the panel at 127.0.0.1:8090 with known lab credentials). It:

  1. creates N live PHP sites through the API, each with a route served by
     the real web server and PHP-FPM, then adds alias domain routes until the
     host carries CAPACITY_DOMAINS domains (four per site by default, the
     envelope's 2,000 for 500 sites), checks that every domain answers, and
     creates CAPACITY_ACCOUNTS customer accounts (one per five sites by
     default, the envelope's 100 for 500 sites) that own those sites;
  2. for CAPACITY_DURATION seconds, sends customer traffic to every domain,
     performs concurrent committed database writes through a least-privilege
     PHP site, continuously probes the administrative API, and runs logged-in
     customer probes that time tenant-scoped API calls and check that each
     customer sees exactly its own sites;
  3. a quarter of the way in, starts two heavy customer operations at once
     (backups of large incompressible sites) and measures their queue wait
     and duration; meanwhile CAPACITY_SCHEDULED_SITES sites carry backup
     schedules every CAPACITY_SCHEDULE_MINUTES (five sites every five
     minutes by default, 60 scheduled jobs an hour against the envelope's
     50), and every scheduled job must complete exactly once;
  3b. three quarters of the way in (CAPACITY_RESTART=1, the default),
     restarts the panel and worker under load, measures the time until the
     host is ready again, and requires site traffic to keep succeeding and
     admin and customer probes to succeed outside the restart window;
  4. samples CPU, memory, disk I/O, process RSS, and control-plane
     database-lock errors throughout;

and prints a Markdown report (also written as JSON next to it). Profiles:
small (25 sites), node (150), large (500); CAPACITY_SITES overrides.

This produces measurements for one host and run, not a certified limit.
Lab only: it creates and leaves sites named cap-* and cap-heavy-*, alias
domains alias*-cap-*.localhost, and customer accounts named capacct*.
"""

import base64
import glob
import hashlib
import hmac
import http.cookiejar
import json
import os
import random
import re
import socket
import ssl
import struct
import subprocess
import sys
import threading
import time
import platform
import urllib.error
import urllib.parse
import urllib.request
from collections import Counter

PANEL = os.environ.get("PANEL", "http://127.0.0.1:8090")
USER = os.environ.get("STEPANEL_ADMIN_USERNAME", "admin")
PASSWORD = os.environ.get("STEPANEL_ADMIN_PASSWORD", "")
TOTP_SECRET = os.environ.get("STEPANEL_ADMIN_TOTP_SECRET", "")
PROFILES = {"small": 25, "node": 150, "large": 500}
PROFILE = os.environ.get("CAPACITY_PROFILE", "small")
WEB_SERVER = os.environ.get("CAPACITY_WEBSERVER", "caddy")
SITE_SCHEME = "http" if WEB_SERVER == "apache" else "https"
SITES = int(os.environ.get("CAPACITY_SITES", PROFILES.get(PROFILE, 25)))
DURATION = int(os.environ.get("CAPACITY_DURATION", "600"))
CLIENTS = int(os.environ.get("CAPACITY_SITE_CLIENTS", "8"))
HEAVY_MIB = int(os.environ.get("CAPACITY_HEAVY_MIB", "512"))
REPORT = os.environ.get("CAPACITY_REPORT", "/var/log/stepanel-cert/capacity-report.json")
DOMAINS = int(os.environ.get("CAPACITY_DOMAINS", 4 * SITES))
# The professional plan allows five sites per account.
ACCOUNT_SITE_LIMIT = 5
ACCOUNTS = int(os.environ.get("CAPACITY_ACCOUNTS", SITES // ACCOUNT_SITE_LIMIT))
CUSTOMER_PROBES = int(os.environ.get("CAPACITY_CUSTOMER_PROBES", "4"))
DATABASE_CLIENTS = int(os.environ.get("CAPACITY_DATABASE_CLIENTS", "2"))
DATABASE_INTERVAL = float(os.environ.get("CAPACITY_DATABASE_INTERVAL", "0.25"))
SCHEDULED_SITES = int(os.environ.get("CAPACITY_SCHEDULED_SITES", "5"))
SCHEDULE_MINUTES = int(os.environ.get("CAPACITY_SCHEDULE_MINUTES", "5"))
RESTART = os.environ.get("CAPACITY_RESTART", "1") == "1"
RESTART_AT = float(os.environ.get("CAPACITY_RESTART_AT", "0.75"))
# Keep one PHP pool out of ordinary traffic and probe it just after FPM's
# configured worker idle timeout. Each cold request is followed by a short
# burst so the same site also exercises the warm-worker path.
FPM_IDLE_TIMEOUT_S = int(os.environ.get("CAPACITY_FPM_IDLE_TIMEOUT_S", "60"))
FPM_IDLE_MARGIN_S = int(os.environ.get("CAPACITY_FPM_IDLE_MARGIN_S", "2"))
FPM_IDLE_BURST_REQUESTS = int(os.environ.get("CAPACITY_FPM_IDLE_BURST_REQUESTS", "5"))
# Probes are retried while the panel restarts; failures within this many
# seconds after readiness returns are part of the restart window.
RESTART_SETTLE_S = 5


def idle_boundary_schedule(duration_s, idle_timeout_s=FPM_IDLE_TIMEOUT_S,
                           margin_s=FPM_IDLE_MARGIN_S):
    """Return offsets for probes held idle just past the configured timeout."""
    if duration_s < 0 or idle_timeout_s <= 0 or margin_s < 1:
        raise ValueError("duration must be non-negative, idle timeout positive, and margin at least one second")
    interval = idle_timeout_s + margin_s
    offsets = []
    due = interval
    while due <= duration_s:
        offsets.append(due)
        due += interval
    return offsets


def summarize_seconds(values):
    return {
        "count": len(values),
        "p50_s": round(percentile(values, 50), 3) if values else None,
        "p95_s": round(percentile(values, 95), 3) if values else None,
        "max_s": round(max(values), 3) if values else None,
    }


def parse_job_time(value):
    """Parse the API's RFC 3339 timestamps (Z suffix, nanoseconds) to epoch
    seconds without third-party modules."""
    if not value:
        return None
    text = value.replace("Z", "+00:00")
    main, _, zone = text.partition("+")
    if "." in main:
        whole, fraction = main.split(".", 1)
        main = whole + "." + fraction[:6].ljust(6, "0")
    from datetime import datetime
    return datetime.fromisoformat(main + ("+" + zone if zone else "")).timestamp()


def errors_outside_windows(results, windows):
    """Count failed probes (status outside 200-399) not inside any window."""
    def inside(t):
        return any(begin <= t <= end for begin, end in windows)
    return sum(1 for (t, status, _) in results if not 200 <= status < 400 and not inside(t))


def record_heavy_job_state(job, state, observed_at):
    """Record the first observed running and terminal states for one job."""
    current = state.get("state")
    if current != "queued" and "running_at" not in job:
        job["running_at"] = observed_at
    if current in ("completed", "failed", "dead-letter", "cancelled"):
        job["state"] = current
        job["finished_at"] = observed_at
        return True
    return False


def scheduled_job_findings(jobs, sites, since, min_gap_s, require_run=True, until=None):
    """Check scheduled backup jobs for the given sites that started at or
    after since: every site ran, every job completed, and no site ran twice
    before until: every job completed, and no site ran twice within min_gap_s
    (a duplicated schedule slot). Returns (count, problems)."""
    by_site = {site: [] for site in sites}
    for job in jobs:
        if job.get("kind") != "site.backup" or job.get("user") not in by_site:
            continue
        started = parse_job_time(job.get("started_at"))
        if started is None or started < since or (until is not None and started > until):
            continue
        by_site[job["user"]].append((started, job.get("state"), job.get("id")))
    problems = []
    count = 0
    for site, runs in sorted(by_site.items()):
        runs.sort()
        count += len(runs)
        if require_run and not runs:
            problems.append(f"{site}: no scheduled backup ran")
        for started, state, job_id in runs:
            if state != "completed":
                problems.append(f"{site}: scheduled backup {job_id} ended {state}")
        for (first, _, _), (second, _, second_id) in zip(runs, runs[1:]):
            if second - first < min_gap_s:
                problems.append(f"{site}: scheduled backup {second_id} ran {round(second - first)}s after the previous one")
    return count, problems


def alias_domains(site_names, total_domains):
    """Alias domains to add so the host carries total_domains routes: one
    primary per site already exists; the rest are spread round-robin."""
    extra = max(total_domains - len(site_names), 0)
    if not site_names:
        return []
    return [(site_names[i % len(site_names)], f"alias{i // len(site_names) + 1}-{site_names[i % len(site_names)]}.localhost")
            for i in range(extra)]


def plan_accounts(site_names, accounts, per_account):
    """Assign consecutive sites to accounts named capacct000...; every site
    goes to at most one account, no account exceeds its plan limit, and sites
    beyond accounts * per_account stay with the administrator."""
    if accounts <= 0 or per_account <= 0:
        return {}
    plan = {}
    for index in range(accounts):
        owned = site_names[index * per_account:(index + 1) * per_account]
        plan[f"capacct{index:03d}"] = owned
    return plan


def isolation_violation(expected, listed):
    """A tenant-scoped listing must show exactly the sites the customer owns.
    Returns a description of the difference, or None."""
    expected, listed = set(expected), set(listed)
    if listed == expected:
        return None
    return f"unexpected {sorted(listed - expected)[:5]}, missing {sorted(expected - listed)[:5]}"


def log(message):
    print(f"[capacity {time.strftime('%H:%M:%S')}] {message}", file=sys.stderr, flush=True)


def caddy_service_identity():
    """Return Caddy's PID and invocation ID to detect every service restart."""
    result = subprocess.run(
        ["systemctl", "show", "caddy.service", "--property=MainPID",
         "--property=InvocationID", "--value"],
        capture_output=True, text=True, timeout=5)
    if result.returncode != 0:
        raise SystemExit(f"could not inspect Caddy service identity: {result.stderr.strip()}")
    values = result.stdout.splitlines()
    if len(values) != 2 or not values[1].strip():
        raise SystemExit(f"Caddy returned an incomplete service identity: {result.stdout!r}")
    try:
        pid = int(values[0].strip())
    except ValueError as error:
        raise SystemExit(f"Caddy returned an invalid MainPID: {result.stdout!r}") from error
    if pid <= 0:
        raise SystemExit("Caddy is not running while route provisioning is active")
    return pid, values[1].strip()


def totp(secret):
    secret = secret.strip().upper()
    secret += "=" * ((8 - len(secret) % 8) % 8)
    key = base64.b32decode(secret)
    digest = hmac.new(key, struct.pack(">Q", int(time.time()) // 30), hashlib.sha1).digest()
    offset = digest[-1] & 0x0F
    return f"{(struct.unpack('>I', digest[offset:offset + 4])[0] & 0x7FFFFFFF) % 1000000:06d}"


class Panel:
    def __init__(self):
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar))
        self.csrf = ""

    def login(self, user=USER, password=PASSWORD, secret=TOTP_SECRET, fresh_window=True):
        # A fresh TOTP window, so an earlier lab login's code is not replayed.
        if fresh_window:
            time.sleep(31 - int(time.time()) % 30)
        self.opener.open(PANEL + "/login", timeout=10).read()
        body = urllib.parse.urlencode({"username": user, "password": password, "totp": totp(secret)}).encode()
        self.opener.open(urllib.request.Request(PANEL + "/login", data=body), timeout=10).read()
        for cookie in self.jar:
            if cookie.name == "stepanel_csrf":
                self.csrf = cookie.value
        if not self.csrf:
            raise SystemExit("login did not issue a CSRF cookie")

    def call(self, method, path, payload=None, timeout=120):
        data = json.dumps(payload).encode() if payload is not None else None
        request = urllib.request.Request(PANEL + path, data=data, method=method)
        request.add_header("X-CSRF-Token", self.csrf)
        if data is not None:
            request.add_header("Content-Type", "application/json")
        try:
            with self.opener.open(request, timeout=timeout) as response:
                body = response.read()
                return response.status, (json.loads(body) if body.strip().startswith(b"{") else body)
        except urllib.error.HTTPError as error:
            return error.code, error.read()

    def wait_job(self, job_id, limit=3600, poll=1.0):
        deadline = time.time() + limit
        while time.time() < deadline:
            status, job = self.call("GET", "/api/jobs/" + job_id)
            if status == 200 and job.get("state") in ("completed", "failed", "dead-letter", "cancelled"):
                return job
            time.sleep(poll)
        raise SystemExit(f"job {job_id} did not finish in {limit}s")


def failure_detail(body):
    """The failing readiness checks, or the start of an error body."""
    if isinstance(body, dict):
        checks = body.get("checks")
        if isinstance(checks, dict):
            failing = [f"{name}: {check.get('detail', '')}" for name, check in checks.items()
                       if isinstance(check, dict) and not check.get("ready")]
            if failing:
                return "; ".join(failing)
        return json.dumps(body)[:300]
    if isinstance(body, bytes):
        try:
            return failure_detail(json.loads(body))
        except ValueError:
            return body[:300].decode(errors="replace")
    return str(body)[:300]


def site_get(domain, path="/", scheme=SITE_SCHEME):
    """GET a path and separate connection, optional TLS, and response timings."""
    if scheme not in ("http", "https"):
        raise ValueError(f"unsupported capacity site scheme: {scheme}")
    port = 80 if scheme == "http" else 443
    started = time.perf_counter()
    phase_started = started
    phase = "tcp_connect"
    timings = {"tcp_connect_s": None, "tls_handshake_s": None,
               "time_to_first_byte_s": None, "response_transfer_s": None,
               "client_setup_s": None}
    captured = bytearray()
    try:
        context = None
        if scheme == "https":
            phase = "client_setup"
            context = ssl.create_default_context()
            context.check_hostname = False
            context.verify_mode = ssl.CERT_NONE
            timings["client_setup_s"] = time.perf_counter() - started
        else:
            timings["client_setup_s"] = 0
        phase = "tcp_connect"
        phase_started = time.perf_counter()
        with socket.create_connection(("127.0.0.1", port), timeout=15) as raw:
            connected = time.perf_counter()
            timings["tcp_connect_s"] = connected - phase_started
            connection = raw
            request_started = connected
            if scheme == "https":
                phase = "tls_handshake"
                phase_started = connected
                connection = context.wrap_socket(raw, server_hostname=domain)
                request_started = time.perf_counter()
                timings["tls_handshake_s"] = request_started - phase_started
            phase = "server_response"
            phase_started = request_started
            try:
                connection.sendall(f"GET {path} HTTP/1.1\r\nHost: {domain}\r\nConnection: close\r\n\r\n".encode())
                while len(captured) < 4096 and b"\r\n" not in captured:
                    chunk = connection.recv(4096 - len(captured))
                    if not chunk:
                        break
                    if timings["time_to_first_byte_s"] is None:
                        first_byte = time.perf_counter()
                        timings["time_to_first_byte_s"] = first_byte - phase_started
                        phase = "response_transfer"
                        phase_started = first_byte
                    captured.extend(chunk)
                while len(captured) < 1024:
                    chunk = connection.recv(min(65536, 1024 - len(captured)))
                    if not chunk:
                        break
                    if timings["time_to_first_byte_s"] is None:
                        first_byte = time.perf_counter()
                        timings["time_to_first_byte_s"] = first_byte - request_started
                        phase = "response_transfer"
                        phase_started = first_byte
                    captured.extend(chunk)
                for _ in iter(lambda: connection.recv(65536), b""):
                    pass
                if timings["time_to_first_byte_s"] is None:
                    timings["time_to_first_byte_s"] = time.perf_counter() - request_started
                timings["response_transfer_s"] = time.perf_counter() - phase_started
            finally:
                if connection is not raw:
                    connection.close()
        first_line = bytes(captured).split(b"\r\n", 1)[0]
        status = int(first_line.split(b" ", 2)[1])
        detail = bytes(captured).decode(errors="replace")[:512]
    except Exception as error:
        status = 0
        if phase == "client_setup":
            timings["client_setup_s"] = time.perf_counter() - phase_started
        elif phase == "tcp_connect":
            timings["tcp_connect_s"] = time.perf_counter() - phase_started
        elif phase == "tls_handshake":
            timings["tls_handshake_s"] = time.perf_counter() - phase_started
        elif phase == "server_response":
            timings["time_to_first_byte_s"] = time.perf_counter() - phase_started
        elif phase == "response_transfer":
            timings["response_transfer_s"] = time.perf_counter() - phase_started
        detail = f"{type(error).__name__}: {error}; response={bytes(captured).decode(errors='replace')[:400]}"
    timings["total_s"] = time.perf_counter() - started
    return status, timings["total_s"], detail, {**timings, "failed_phase": phase if status == 0 else ""}


def route_continuity_probe(domain, path, expected_marker):
    """Verify that an established route still serves its own content."""
    status, elapsed, detail, timings = site_get(domain, path)
    body = detail.split("\r\n\r\n", 1)[-1]
    marker_present = expected_marker in body
    return {
        "sampled_at": time.time(),
        "status": status,
        "elapsed_s": round(elapsed, 4),
        "marker_present": marker_present,
        "failed_phase": timings.get("failed_phase"),
        "detail": "" if status == 200 and marker_present else detail[:300],
    }


def route_continuity_worker(domain, path, expected_marker, stop, results,
                            interval_s=0.5):
    """Probe one live site while unrelated routes are being provisioned."""
    while not stop.is_set():
        results.append(route_continuity_probe(domain, path, expected_marker))
        stop.wait(interval_s)


def percentile(values, p):
    if not values:
        return None
    ordered = sorted(values)
    return ordered[min(len(ordered) - 1, int(round(p / 100 * (len(ordered) - 1))))]


def summarize(latencies):
    return {
        "count": len(latencies),
        "p50_ms": round(percentile(latencies, 50) * 1000, 1) if latencies else None,
        "p95_ms": round(percentile(latencies, 95) * 1000, 1) if latencies else None,
        "p99_ms": round(percentile(latencies, 99) * 1000, 1) if latencies else None,
        "max_ms": round(max(latencies) * 1000, 1) if latencies else None,
    }


def retain_slowest_site_sample(samples, sample, limit=20):
    """Keep a bounded list of the slowest successful PHP page requests."""
    samples.append(sample)
    samples.sort(key=lambda item: item["latency_ms"], reverse=True)
    del samples[limit:]


def capacity_database_probe_source(engine, database, user, password, site="cap-000"):
    """Return a bounded PHP request that commits and reads one database row."""
    import base64
    values = [base64.b64encode(value.encode()).decode() for value in (database, user, password)]
    database_b64, user_b64, password_b64 = values
    if engine in ("mysql", "mariadb"):
        connect = ("$db = new mysqli('localhost', base64_decode('%s'), "
                   "base64_decode('%s'), base64_decode('%s'));" %
                   (user_b64, password_b64, database_b64))
        setup = """if (($_GET['initialize'] ?? '') === '1') {
if (!$db->query('CREATE TABLE IF NOT EXISTS stepanel_capacity_probe (id TINYINT UNSIGNED NOT NULL PRIMARY KEY, writes BIGINT UNSIGNED NOT NULL) ENGINE=InnoDB')) { http_response_code(503); exit('database setup failed'); }
}
if (!$db->query('INSERT INTO stepanel_capacity_probe (id, writes) VALUES (1, 1) ON DUPLICATE KEY UPDATE writes = writes + 1')) { http_response_code(503); exit('database write failed'); }
$result = $db->query('SELECT writes FROM stepanel_capacity_probe WHERE id = 1');
if (!$result) { http_response_code(503); exit('database read failed'); }
$row = $result->fetch_assoc(); $writes = (int)$row['writes']; $db->close();"""
    elif engine == "postgresql":
        connect = ("$db = pg_connect('host=localhost dbname=' . base64_decode('%s') . "
                   "' user=' . base64_decode('%s') . ' password=' . base64_decode('%s') . ' connect_timeout=5');" %
                   (database_b64, user_b64, password_b64))
        setup = """if (($_GET['initialize'] ?? '') === '1') {
if (pg_query($db, 'CREATE TABLE IF NOT EXISTS stepanel_capacity_probe (id SMALLINT PRIMARY KEY, writes BIGINT NOT NULL)') === false) { http_response_code(503); exit('database setup failed'); }
}
if (pg_query($db, 'INSERT INTO stepanel_capacity_probe (id, writes) VALUES (1, 1) ON CONFLICT (id) DO UPDATE SET writes = stepanel_capacity_probe.writes + 1') === false) { http_response_code(503); exit('database write failed'); }
$result = pg_query($db, 'SELECT writes FROM stepanel_capacity_probe WHERE id = 1');
if ($result === false) { http_response_code(503); exit('database read failed'); }
$row = pg_fetch_assoc($result); $writes = (int)$row['writes']; pg_close($db);"""
    else:
        raise ValueError(f"unsupported capacity database engine: {engine}")
    failure_check = "if ($db->connect_errno) { http_response_code(503); exit('database connect failed'); }" if engine in ("mysql", "mariadb") else "if ($db === false) { http_response_code(503); exit('database connect failed'); }"
    site_json = json.dumps(site)
    return "<?php\nheader('Content-Type: application/json');\n" + connect + "\n" + failure_check + "\n" + setup + "\n" + f"echo json_encode(['ok' => true, 'site' => {site_json}, 'writes' => $writes]);\n"


def create_capacity_database_probe(path, source, owner_uid, owner_gid):
    """Create the PHP probe with Caddy-readable group access and no other access."""
    flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_NOFOLLOW", 0)
    descriptor = os.open(path, flags, 0o640)
    try:
        os.fchown(descriptor, owner_uid, owner_gid)
        os.fchmod(descriptor, 0o640)
        with os.fdopen(descriptor, "w", encoding="utf-8") as handle:
            handle.write(source)
    except BaseException:
        try:
            os.close(descriptor)
        except OSError:
            pass
        raise


def selinuxfs_is_mounted(selinux_mount="/sys/fs/selinux",
                         mountinfo_path="/proc/self/mountinfo"):
    """Return true only when mountinfo identifies selinuxfs at the runtime path."""
    try:
        with open(mountinfo_path, encoding="utf-8") as mountinfo:
            records = mountinfo.readlines()
    except OSError as error:
        raise SystemExit(f"could not verify SELinux mount state from {mountinfo_path}: {error}") from error

    expected_mount = os.path.realpath(selinux_mount)
    for record in records:
        before, separator, after = record.partition(" - ")
        if not separator:
            continue
        fields = before.split()
        filesystem = after.split()
        if len(fields) < 5 or not filesystem or filesystem[0] != "selinuxfs":
            continue
        mountpoint = re.sub(
            r"\\([0-7]{3})",
            lambda match: chr(int(match.group(1), 8)),
            fields[4],
        )
        if os.path.realpath(mountpoint) == expected_mount:
            return True
    return False


def restore_selinux_context(path, selinux_mount="/sys/fs/selinux",
                            mountinfo_path="/proc/self/mountinfo"):
    """Apply the host's default SELinux label to a lab-created site file."""
    if not selinuxfs_is_mounted(selinux_mount, mountinfo_path):
        return
    try:
        result = subprocess.run(
            ["restorecon", "-F", path], check=False, capture_output=True,
            text=True, timeout=30,
        )
    except subprocess.TimeoutExpired as error:
        raise SystemExit(
            f"restorecon timed out after 30 seconds for capacity probe {path}"
        ) from error
    except OSError as error:
        raise SystemExit(f"could not run restorecon for capacity probe {path}: {error}") from error
    if result.returncode != 0:
        detail = (result.stderr or result.stdout).strip()
        raise SystemExit(
            f"could not restore SELinux context for capacity probe {path}: "
            f"{detail or f'exit status {result.returncode}'}"
        )


def decode_chunked_body(body):
    """Decode the HTTP/1.1 chunked transfer coding in a captured response."""
    decoded = bytearray()
    position = 0
    while True:
        line_end = body.find(b"\r\n", position)
        if line_end < 0:
            return None
        size_text = body[position:line_end].split(b";", 1)[0].strip()
        try:
            size = int(size_text, 16)
        except ValueError:
            return None
        position = line_end + 2
        if size == 0:
            return decoded.decode("utf-8")
        chunk_end = position + size
        if chunk_end + 2 > len(body) or body[chunk_end:chunk_end + 2] != b"\r\n":
            return None
        decoded.extend(body[position:chunk_end])
        position = chunk_end + 2


def parse_capacity_database_response(status, detail, expected_site=None):
    """Parse a successful DB-backed PHP response, rejecting false observations."""
    if not 200 <= status < 300:
        return None
    try:
        header_block, body = detail.split("\r\n\r\n", 1)
        headers = [line.partition(":") for line in header_block.split("\r\n")[1:]]
        transfer_encoding = next(
            (value.strip().lower() for name, separator, value in headers
             if separator and name.strip().lower() == "transfer-encoding"),
            "",
        )
        if "chunked" in [item.strip() for item in transfer_encoding.split(",")]:
            decoded = decode_chunked_body(body.encode("utf-8", errors="replace"))
            if decoded is None:
                return None
            body = decoded
        response = json.loads(body)
    except (ValueError, json.JSONDecodeError):
        return None
    if not isinstance(response, dict) or response.get("ok") is not True or type(response.get("writes")) is not int:
        return None
    if expected_site is not None and response.get("site") != expected_site:
        return None
    return response


def window_latencies(results, inside, begin, end):
    """Return successful sample latencies in or outside an operation window.

    Site samples have a fourth timing-details field while administrative
    samples do not. The common timestamp/status/latency prefix is intentional.
    """
    return [row[2] for row in results
            if 200 <= row[1] < 400 and ((begin <= row[0] <= end) == inside)]


def window_status_counts(results, inside, begin, end):
    """Count successful and failed requests in one measurement window."""
    selected = [row for row in results
                if ((begin <= row[0] <= end) == inside)]
    return {
        "requests": len(selected),
        "errors": sum(not 200 <= row[1] < 400 for row in selected),
        "status_counts": dict(sorted(Counter(row[1] for row in selected).items())),
    }


def request_timeline(results, started, bucket_s=5):
    """Count successes and failures per bucket of request start time.

    Each row is [bucket start s, successes, failures]. A host-wide stall
    shows as buckets where every client's requests fail together; a per-site
    fault shows as failures spread across otherwise healthy buckets.
    """
    buckets = {}
    for finished, status, seconds, _ in results:
        start = max(0.0, finished - seconds - started)
        row = buckets.setdefault(int(start // bucket_s) * bucket_s, [0, 0])
        row[0 if 200 <= status < 400 else 1] += 1
    return [[key, ok, failed] for key, (ok, failed) in sorted(buckets.items())]


def parse_site_runtime_diagnostic(body, site_name, now=None):
    """Return bounded FPM and resource evidence for one site from /metrics."""
    if isinstance(body, bytes):
        body = body.decode(errors="replace")
    now = time.time() if now is None else now
    values = {}
    for line in body.splitlines():
        match = SITE_METRIC.match(line)
        if not match:
            continue
        metric, labels, raw_value = match.groups()
        site = SITE_LABEL.search(labels)
        if not site or site.group(1) != site_name:
            continue
        try:
            value = float(raw_value)
        except ValueError:
            continue
        values.setdefault(metric, []).append(value)
    if not values:
        return {"site": site_name, "sampled": False}

    timestamps = values.get("stepanel_site_fpm_sample_timestamp_seconds", [])
    memory = list(zip(values.get("stepanel_site_resource_memory_current_bytes", []),
                      values.get("stepanel_site_resource_memory_max_bytes", [])))
    memory_pct = [100 * current / limit for current, limit in memory if limit > 0]
    return {
        "site": site_name,
        "sampled": True,
        "fpm_probe_up": max(values.get("stepanel_site_fpm_probe_up", []), default=None),
        "fpm_saturated": any(v != 0 for v in values.get("stepanel_site_fpm_saturated", [])),
        "fpm_active_workers": sum(values.get("stepanel_site_fpm_active_workers", [])),
        "fpm_listen_queue": sum(values.get("stepanel_site_fpm_listen_queue", [])),
        "fpm_slow_requests": sum(values.get("stepanel_site_fpm_slow_requests", [])),
        "cpu_quota_utilization_pct": max(
            values.get("stepanel_site_resource_cpu_quota_utilization_percent", []), default=None),
        "memory_limit_utilization_pct": round(max(memory_pct), 1) if memory_pct else None,
        "fpm_sample_age_s": round(max(0, now - max(timestamps)), 1) if timestamps else None,
    }


def site_for_domain(domain):
    """The site that serves a capacity domain: alias domains are named
    aliasN-<site>.localhost (see alias_domains)."""
    label = domain.split(".", 1)[0]
    prefix, separator, rest = label.partition("-")
    if separator and prefix.startswith("alias") and prefix[5:].isdigit() and rest:
        return rest
    return label


def site_runtime_evidence(status, seconds, domain, metrics_body, metrics_sampled_at, now=None):
    """Attach the nearest FPM snapshot to failed and slow successful requests."""
    if 200 <= status < 400 and seconds < 1:
        return None
    if metrics_body is None:
        return None
    now = time.time() if now is None else now
    evidence = parse_site_runtime_diagnostic(
        metrics_body, site_for_domain(domain), now=now)
    evidence["scrape_age_s"] = (
        round(max(0, now - metrics_sampled_at), 1)
        if metrics_sampled_at is not None else None)
    return evidence


def new_route_provision_metrics():
    return {
        "attempted": 0,
        "completed": 0,
        "failed": 0,
        "activation_batches_attempted": 0,
        "activation_batches_completed": 0,
        "elapsed_s": 0.0,
        "preview_elapsed_s": 0.0,
        "apply_elapsed_s": 0.0,
        "preview_failed": 0,
        "apply_failed": 0,
        "_preview_samples_s": [],
        "_apply_samples_s": [],
        "_apply_batch_samples_s": [],
    }


def add_route(panel, name, domain, metrics=None):
    started = time.monotonic()
    preview_elapsed = 0.0
    apply_elapsed = 0.0
    phase = "preview"
    succeeded = False
    try:
        phase_started = time.monotonic()
        try:
            status, preview = panel.call("POST", "/api/sites/deploy", {"site": name, "domain": domain})
        finally:
            preview_elapsed = time.monotonic() - phase_started
        if status != 200:
            raise SystemExit(f"route preview {name} {domain}: HTTP {status} {preview!r}")
        phase = "apply"
        phase_started = time.monotonic()
        try:
            status, applied = panel.call("POST", "/api/sites/deploy", {"site": name, "domain": domain, "preview_token": preview["preview_token"]})
        finally:
            apply_elapsed = time.monotonic() - phase_started
        if status != 202:
            raise SystemExit(f"route apply {name} {domain}: HTTP {status} {applied!r}")
        succeeded = True
    finally:
        if metrics is not None:
            metrics["attempted"] += 1
            metrics["completed"] += int(succeeded)
            metrics["failed"] += int(not succeeded)
            metrics["activation_batches_attempted"] += 1
            metrics["activation_batches_completed"] += int(succeeded)
            metrics["elapsed_s"] += time.monotonic() - started
            metrics["preview_elapsed_s"] += preview_elapsed
            metrics["apply_elapsed_s"] += apply_elapsed
            metrics["_preview_samples_s"].append(preview_elapsed)
            metrics["_apply_samples_s"].append(apply_elapsed)
            if not succeeded:
                metrics[f"{phase}_failed"] += 1


def add_route_batch(panel, name, domains, metrics=None):
    """Preview and atomically publish 2–32 new domains for one site."""
    domains = list(domains)
    if not 2 <= len(domains) <= 32 or len({domain.lower() for domain in domains}) != len(domains):
        raise SystemExit(f"route batch {name}: expected 2–32 distinct domains")
    started = time.monotonic()
    preview_elapsed = 0.0
    apply_elapsed = 0.0
    phase = "preview"
    succeeded = False
    try:
        phase_started = time.monotonic()
        try:
            status, preview = panel.call(
                "POST", "/api/sites/deploy", {"site": name, "domains": domains})
        finally:
            preview_elapsed = time.monotonic() - phase_started
        if status != 200:
            raise SystemExit(f"route batch preview {name}: HTTP {status} {preview!r}")
        phase = "apply"
        phase_started = time.monotonic()
        try:
            status, applied = panel.call(
                "POST", "/api/sites/deploy",
                {"site": name, "domains": domains,
                 "preview_token": preview["preview_token"]})
        finally:
            apply_elapsed = time.monotonic() - phase_started
        if status != 202:
            raise SystemExit(f"route batch apply {name}: HTTP {status} {applied!r}")
        succeeded = True
    finally:
        if metrics is not None:
            metrics["attempted"] += len(domains)
            metrics["completed"] += len(domains) if succeeded else 0
            metrics["failed"] += 0 if succeeded else len(domains)
            metrics["activation_batches_attempted"] += 1
            metrics["activation_batches_completed"] += int(succeeded)
            metrics["elapsed_s"] += time.monotonic() - started
            metrics["preview_elapsed_s"] += preview_elapsed
            metrics["apply_elapsed_s"] += apply_elapsed
            metrics["_preview_samples_s"].append(preview_elapsed)
            metrics["_apply_batch_samples_s"].append(apply_elapsed)
            if not succeeded:
                metrics[f"{phase}_failed"] += len(domains)


def create_site(panel, name, domain, route_metrics=None):
    status, created = panel.call("POST", "/api/sites", {"site": name, "template": "php"})
    if status != 202:
        raise SystemExit(f"create {name}: HTTP {status} {created!r}")
    job = panel.wait_job(created["job_id"])
    if job.get("state") != "completed":
        raise SystemExit(f"create {name}: {job.get('state')} {job.get('error')}")
    document_root = created.get("document_root")
    if not isinstance(document_root, str) or not document_root.startswith("/"):
        raise SystemExit(f"create {name}: API did not return an absolute document_root: {created!r}")
    if not os.path.isdir(document_root) or os.path.islink(document_root):
        raise SystemExit(f"create {name}: returned document_root is missing or unsafe: {document_root!r}")
    add_route(panel, name, domain, route_metrics)
    return document_root


def proc_cpu():
    with open("/proc/stat") as stat:
        fields = [int(v) for v in stat.readline().split()[1:]]
    idle = fields[3] + fields[4]
    return sum(fields), idle


def rss_mib(match):
    total = 0
    for pid in os.listdir("/proc"):
        if not pid.isdigit():
            continue
        try:
            with open(f"/proc/{pid}/cmdline", "rb") as handle:
                command = handle.read().replace(b"\0", b" ").decode(errors="replace")
            if match not in command:
                continue
            with open(f"/proc/{pid}/status") as handle:
                for line in handle:
                    if line.startswith("VmRSS:"):
                        total += int(line.split()[1])
        except OSError:
            continue
    return round(total / 1024, 1)


def fpm_master_stats():
    """Return (open fds, soft fd limit, live children) summed over PHP-FPM masters.

    One master serves every pool on the host, holding a listening socket per
    pool and log pipes per child, so its descriptor headroom bounds how many
    children it can start."""
    fds = limit = children = 0
    for pid in os.listdir("/proc"):
        if not pid.isdigit():
            continue
        try:
            with open(f"/proc/{pid}/cmdline", "rb") as handle:
                command = handle.read().replace(b"\0", b" ").decode(errors="replace")
            if command.startswith("php-fpm: pool "):
                children += 1
                continue
            if not command.startswith("php-fpm: master process"):
                continue
            fds += len(os.listdir(f"/proc/{pid}/fd"))
            with open(f"/proc/{pid}/limits") as handle:
                for line in handle:
                    if line.startswith("Max open files"):
                        limit += int(line.split()[3])
        except (OSError, ValueError, IndexError):
            continue
    return fds, limit, children


FPM_LOG_PATTERNS = ("Too many open files", "fork() failed", "process.max", "max_children")


def fpm_log_offsets():
    offsets = {}
    for path in glob.glob("/var/log/php-fpm/*.log") + glob.glob("/var/log/php*-fpm.log"):
        try:
            offsets[path] = os.path.getsize(path)
        except OSError:
            continue
    return offsets


def fpm_log_errors(offsets, since):
    """Count PHP-FPM master warnings written since the measurement began."""
    counts = {pattern: 0 for pattern in FPM_LOG_PATTERNS}
    examples = []
    texts = []
    for path in glob.glob("/var/log/php-fpm/*.log") + glob.glob("/var/log/php*-fpm.log"):
        try:
            with open(path, errors="replace") as handle:
                handle.seek(offsets.get(path, 0))
                texts.append(handle.read())
        except OSError:
            continue
    units = subprocess.run(
        ["systemctl", "list-units", "--type=service", "--no-legend", "--plain", "php*-fpm.service", "php-fpm.service"],
        capture_output=True, text=True).stdout.split()
    units = [unit for unit in units if unit.endswith(".service")]
    if units:
        args = ["journalctl", "--since", since, "--no-pager", "-q"]
        for unit in units:
            args += ["-u", unit]
        texts.append(subprocess.run(args, capture_output=True, text=True).stdout)
    for text in texts:
        for line in text.splitlines():
            matched = [pattern for pattern in FPM_LOG_PATTERNS if pattern in line]
            for pattern in matched:
                counts[pattern] += 1
            if matched and len(examples) < 10:
                examples.append(line[-300:])
    return {"counts": counts, "examples": examples}


WHOLE_DISK = re.compile(r"^(vd[a-z]+|sd[a-z]+|xvd[a-z]+|nvme[0-9]+n[0-9]+)$")
SITE_METRIC = re.compile(
    r'^(stepanel_site_(?:fpm_[a-z_]+|resource_[a-z_]+))\{([^}]*)\}\s+([0-9.eE+-]+)$'
)
SITE_LABEL = re.compile(r'(?:^|,)site="([a-z0-9_-]{1,32})"(?:,|$)')


def parse_site_runtime_metrics(body, now=None):
    """Summarize the current bounded per-site Prometheus snapshot."""
    if isinstance(body, bytes):
        body = body.decode(errors="replace")
    now = time.time() if now is None else now
    values = {}
    for line in body.splitlines():
        match = SITE_METRIC.match(line)
        if not match:
            continue
        metric, labels, raw_value = match.groups()
        site = SITE_LABEL.search(labels)
        if not site:
            continue
        try:
            value = float(raw_value)
        except ValueError:
            continue
        values.setdefault(site.group(1), {}).setdefault(metric, []).append(value)

    timestamps = [stamp
                  for site in values.values()
                  for stamp in site.get("stepanel_site_fpm_sample_timestamp_seconds", [])]
    memory_ratios = [100 * current / limit
                     for site in values.values()
                     for current, limit in zip(
                         site.get("stepanel_site_resource_memory_current_bytes", []),
                         site.get("stepanel_site_resource_memory_max_bytes", []))
                     if limit > 0]
    all_values = lambda metric: [value for site in values.values()
                                 for value in site.get(metric, [])]
    fpm_unavailable_sites = sorted(
        site for site, metrics in values.items()
        if max(metrics.get("stepanel_site_fpm_probe_up", [0])) != 1)
    saturated_site_names = sorted(
        site for site, metrics in values.items()
        if any(value == 1 for value in metrics.get("stepanel_site_fpm_saturated", [])))
    return {
        "sites_sampled": len(values),
        "fpm_available_sites": sum(
            max(site.get("stepanel_site_fpm_probe_up", [0])) == 1
            for site in values.values()),
        "saturated_sites": sum(
            any(value == 1 for value in site.get("stepanel_site_fpm_saturated", []))
            for site in values.values()),
        "max_active_workers": max(all_values("stepanel_site_fpm_active_workers"), default=0),
        "max_listen_queue": max(all_values("stepanel_site_fpm_listen_queue"), default=0),
        "max_slow_requests": max(all_values("stepanel_site_fpm_slow_requests"), default=0),
        "max_site_cpu_quota_utilization_pct": max(
            all_values("stepanel_site_resource_cpu_quota_utilization_percent"), default=0),
        "max_site_memory_limit_utilization_pct": round(max(memory_ratios, default=0), 1),
        "oldest_fpm_sample_age_s": round(max((max(0, now - stamp) for stamp in timestamps), default=0), 1),
        "fpm_unavailable_site_count": len(fpm_unavailable_sites),
        "fpm_unavailable_sites": fpm_unavailable_sites[:25],
        "saturated_site_names": saturated_site_names[:25],
    }


def summarize_runtime_metrics(samples):
    usable = [sample["metrics"] for sample in samples if sample.get("status") == 200 and sample.get("metrics")]
    numeric = ("sites_sampled", "fpm_available_sites", "saturated_sites", "max_active_workers",
               "max_listen_queue", "max_slow_requests", "max_site_cpu_quota_utilization_pct",
               "max_site_memory_limit_utilization_pct", "oldest_fpm_sample_age_s")
    return {
        "scrapes": len(samples),
        "failed_scrapes": sum(sample.get("status") != 200 for sample in samples),
        "peak": {key: max((entry.get(key, 0) for entry in usable), default=0) for key in numeric},
        "max_sites_without_fpm_sample": max(
            (entry.get("fpm_unavailable_site_count", 0) for entry in usable), default=0),
        "fpm_unavailable_site_samples": sorted({
            site for entry in usable for site in entry.get("fpm_unavailable_sites", [])
        })[:25],
        "saturated_site_samples": sorted({
            site for entry in usable for site in entry.get("saturated_site_names", [])
        })[:25],
    }


def read_job_state_during_restart(panel, job_id, restart, now=None):
    """Allow job polling to cross only the deliberate service restart gap."""
    now = time.time() if now is None else now
    try:
        return panel.call("GET", "/api/jobs/" + job_id)
    except OSError as error:
        started = restart["started"]
        if started is None or restart["ready"] is not None:
            raise
        if restart["error"]:
            raise SystemExit(
                f"could not poll backup {job_id} during a failed panel restart: "
                f"{restart['error']} ({error})"
            ) from error
        if now - started > 300:
            raise SystemExit(
                f"could not poll backup {job_id}: panel did not become ready "
                f"within 300s after restart ({error})"
            ) from error
        # The restart thread owns readiness verification and will record a
        # failure after its bounded deadline. Treat this one short connection
        # gap as expected, then let the caller retry on its next polling tick.
        return None


def disk_stats():
    """I/O counters for whole disks, including service and busy time."""
    with open("/proc/diskstats", encoding="ascii") as stats:
        text = stats.read()
    return parse_diskstats(text), parse_diskstats_devices(text)


def disk_device_counters(parts):
    """Return counters used for a single Linux whole-disk row."""
    return {
        "reads": int(parts[3]), "read_sectors": int(parts[5]),
        "read_ms": int(parts[6]), "writes": int(parts[7]),
        "write_sectors": int(parts[9]), "write_ms": int(parts[10]),
        "io_ms": int(parts[12]), "weighted_io_ms": int(parts[13]),
    }


def parse_diskstats_devices(text):
    """Keep whole-device counters separate so one saturated disk is visible."""
    devices = {}
    for line in text.splitlines():
        parts = line.split()
        if len(parts) > 13 and WHOLE_DISK.match(parts[2]):
            devices[parts[2]] = disk_device_counters(parts)
    return devices


def parse_diskstats(text):
    """Aggregate whole-device disk counters from /proc/diskstats text."""
    counters = {
        "reads": 0, "read_sectors": 0, "read_ms": 0,
        "writes": 0, "write_sectors": 0, "write_ms": 0,
        "io_ms": 0, "weighted_io_ms": 0,
    }
    for device in parse_diskstats_devices(text).values():
        for key in counters:
            counters[key] += device[key]
    return counters


def disk_device_interval(current, previous, elapsed_s):
    """Calculate per-device latency and utilization from diskstats deltas."""
    elapsed = max(elapsed_s, 0.001)
    delta = {key: max(0, current[key] - previous[key]) for key in current}
    elapsed_ms = elapsed * 1000
    return {
        "read_mib_s": round(delta["read_sectors"] * 512 / 1048576 / elapsed, 1),
        "write_mib_s": round(delta["write_sectors"] * 512 / 1048576 / elapsed, 1),
        "read_await_ms": round(delta["read_ms"] / delta["reads"], 2) if delta["reads"] else 0,
        "write_await_ms": round(delta["write_ms"] / delta["writes"], 2) if delta["writes"] else 0,
        "busy_pct": round(delta["io_ms"] / elapsed_ms * 100, 1),
        "weighted_queue_depth": round(delta["weighted_io_ms"] / elapsed_ms, 2),
    }


def summarize_disk_devices(samples):
    """Summarize each device independently across the measurement window."""
    devices = {}
    for sample in samples:
        for name, metrics in sample.get("disk_devices", {}).items():
            devices.setdefault(name, []).append(metrics)
    return {
        name: {
            metric: {
                "max": max(row[metric] for row in rows),
                "mean": round(sum(row[metric] for row in rows) / len(rows), 2),
            }
            for metric in rows[0]
        }
        for name, rows in sorted(devices.items()) if rows
    }


def append_resource_sample(output, sample, sample_number):
    """Append one JSONL sample, syncing the stream every thirty seconds."""
    output.write(json.dumps(sample, separators=(",", ":")) + "\n")
    output.flush()
    if sample_number % 15 == 0:
        os.fsync(output.fileno())


def pressure_stats(text):
    """Parse Linux PSI some/full averages and cumulative stall time."""
    result = {}
    for line in text.splitlines():
        fields = line.split()
        if not fields or fields[0] not in ("some", "full"):
            continue
        values = {}
        for field in fields[1:]:
            key, separator, value = field.partition("=")
            if separator:
                values[key] = value
        for key in ("avg10", "avg60", "avg300", "total"):
            raw = values.get(key)
            if raw is None:
                continue
            try:
                result[f"{fields[0]}_{key}"] = int(raw) if key == "total" else float(raw)
            except ValueError:
                continue
    return result


def read_pressure():
    """Return pressure metrics and per-resource availability diagnostics."""
    result = {}
    availability = {}
    for resource in ("cpu", "memory", "io"):
        path = f"/proc/pressure/{resource}"
        try:
            with open(path, encoding="ascii") as handle:
                parsed = pressure_stats(handle.read())
        except OSError as error:
            availability[resource] = {
                "available": False,
                "error": f"{type(error).__name__}: {error}",
            }
            continue
        availability[resource] = {
            "available": bool(parsed),
            "error": None if parsed else "pressure file contained no recognized metrics",
        }
        for key, value in parsed.items():
            result[f"{resource}_{key}"] = value
    return result, availability


def pressure_stall_pct(current_total, previous_total, elapsed_s):
    """Convert a PSI total-time delta (microseconds) to interval percent."""
    if previous_total is None:
        return None
    return round(max(0, current_total - previous_total) / (max(elapsed_s, 0.001) * 10_000), 2)


class Sampler(threading.Thread):
    def __init__(self, stop, sample_path):
        super().__init__(daemon=True)
        self.stop, self.samples = stop, []
        self.error = None
        self.pressure_availability = {}
        sample_dir = os.path.dirname(sample_path)
        if sample_dir:
            os.makedirs(sample_dir, exist_ok=True)
        try:
            self.sample_log = open(sample_path, "w", encoding="utf-8", buffering=1)
        except OSError as error:
            raise SystemExit(f"could not create durable capacity resource samples at {sample_path}: {error}") from error

    def persist(self, sample):
        append_resource_sample(self.sample_log, sample, len(self.samples))

    def run(self):
        last_total, last_idle = proc_cpu()
        last_disk, last_disk_devices = disk_stats()
        last_pressure, last_pressure_availability = read_pressure()
        self.pressure_availability = last_pressure_availability
        last_time = time.time()
        while not self.stop.wait(2):
            total, idle = proc_cpu()
            disk, disk_devices = disk_stats()
            now = time.time()
            with open("/proc/meminfo") as meminfo:
                memory = {line.split(":")[0]: int(line.split()[1]) for line in meminfo}
            elapsed = max(now - last_time, 0.001)
            def delta(key):
                return max(0, disk[key] - last_disk[key])

            read_count, write_count = delta("reads"), delta("writes")
            elapsed_ms = elapsed * 1000
            fpm_fds, fpm_fd_limit, fpm_children = fpm_master_stats()
            sample = {
                "fpm_master_fds": fpm_fds,
                "fpm_master_fd_limit": fpm_fd_limit,
                "fpm_children": fpm_children,
                "t": now,
                "cpu_pct": round(100 * (1 - (idle - last_idle) / max(total - last_total, 1)), 1),
                "mem_available_mib": round(memory["MemAvailable"] / 1024),
                "panel_worker_rss_mib": rss_mib("/opt/stepanel/stepanel"),
                "php_fpm_rss_mib": rss_mib("php-fpm"),
                "mariadb_rss_mib": rss_mib("mariadbd"),
                "disk_read_mib_s": round(delta("read_sectors") * 512 / 1048576 / elapsed, 1),
                "disk_write_mib_s": round(delta("write_sectors") * 512 / 1048576 / elapsed, 1),
                "disk_read_await_ms": round(delta("read_ms") / read_count, 2) if read_count else 0,
                "disk_write_await_ms": round(delta("write_ms") / write_count, 2) if write_count else 0,
                "disk_weighted_queue_depth": round(delta("weighted_io_ms") / elapsed_ms, 2),
                "disk_devices": {
                    name: disk_device_interval(current, last_disk_devices[name], elapsed)
                    for name, current in disk_devices.items()
                    if name in last_disk_devices
                },
            }
            pressure, pressure_availability = read_pressure()
            self.pressure_availability = pressure_availability
            sample["pressure_availability"] = pressure_availability
            for key, value in pressure.items():
                if key.endswith("_total"):
                    previous = last_pressure.get(key)
                    stall_pct = pressure_stall_pct(value, previous, elapsed)
                    if stall_pct is not None:
                        sample[key.removesuffix("_total") + "_stall_pct"] = stall_pct
                else:
                    sample[key] = value
            self.samples.append(sample)
            try:
                self.persist(sample)
            except OSError as error:
                self.error = f"could not persist capacity resource sample {len(self.samples)}: {error}"
                self.stop.set()
                break
            last_total, last_idle, last_disk, last_disk_devices, last_pressure, last_time = (
                total, idle, disk, disk_devices, pressure, now)
        try:
            self.sample_log.flush()
            os.fsync(self.sample_log.fileno())
        except OSError as error:
            self.error = self.error or f"could not finalize capacity resource samples: {error}"
        finally:
            self.sample_log.close()


def main():
    if FPM_IDLE_TIMEOUT_S <= 0 or FPM_IDLE_MARGIN_S < 1 or FPM_IDLE_BURST_REQUESTS < 1:
        raise SystemExit("PHP-FPM idle timeout must be positive, margin at least one second, and burst requests positive")
    boundary_schedule = idle_boundary_schedule(DURATION)
    if not boundary_schedule:
        raise SystemExit(
            f"capacity duration {DURATION}s is too short for an idle-boundary probe "
            f"after the {FPM_IDLE_TIMEOUT_S}s PHP-FPM idle timeout"
        )
    if WEB_SERVER not in ("apache", "caddy"):
        raise SystemExit("CAPACITY_WEBSERVER must be apache or caddy")
    if not PASSWORD or not TOTP_SECRET:
        raise SystemExit("STEPANEL_ADMIN_PASSWORD and STEPANEL_ADMIN_TOTP_SECRET must come from the disposable install run")
    if DATABASE_CLIENTS < 1 or DATABASE_INTERVAL <= 0:
        raise SystemExit("CAPACITY_DATABASE_CLIENTS must be positive and CAPACITY_DATABASE_INTERVAL must be greater than zero")
    started_at = time.strftime("%Y-%m-%d %H:%M:%S", time.gmtime())
    since = time.strftime("%Y-%m-%d %H:%M:%S")
    panel = Panel()
    panel.login()
    log(f"profile {PROFILE}: {SITES} sites, {DOMAINS} domains, {ACCOUNTS} accounts, {DURATION}s measurement, {CLIENTS} site clients, {CUSTOMER_PROBES} customer probes, two {HEAVY_MIB} MiB heavy backups")

    setup_started = time.time()
    route_metrics = new_route_provision_metrics()
    domains = ["cap-000.localhost"]
    static_docroot = create_site(panel, "cap-000", domains[0], route_metrics)
    log(f"representative site document root: {static_docroot}")
    status, _, detail, _ = site_get(domains[0])
    if not 200 <= status < 400:
        raise SystemExit(f"representative PHP site failed before scale-out: HTTP {status} {detail[:300]}")
    log("representative PHP site answered before scale-out")
    continuity_marker = "stepanel-capacity-route-identity"
    continuity_path = os.path.join(static_docroot, "stepanel-capacity-route.txt")
    with open(continuity_path, "x", encoding="utf-8") as marker_file:
        marker_file.write(continuity_marker + "\n")
    continuity_owner = os.stat(static_docroot)
    os.chown(continuity_path, continuity_owner.st_uid, continuity_owner.st_gid)
    restore_selinux_context(continuity_path)
    continuity_probe_path = "/stepanel-capacity-route.txt"
    initial_continuity = route_continuity_probe(
        domains[0], continuity_probe_path, continuity_marker)
    if initial_continuity["status"] != 200 or not initial_continuity["marker_present"]:
        raise SystemExit(
            "representative route identity check failed before scale-out: "
            f"{initial_continuity!r}")
    continuity_stop = threading.Event()
    continuity_results = []
    continuity_thread = threading.Thread(
        target=route_continuity_worker,
        args=(domains[0], continuity_probe_path, continuity_marker,
              continuity_stop, continuity_results),
        name="capacity-route-continuity", daemon=True)
    continuity_thread.start()

    # Validate a real least-privilege PHP-to-database write/read on cap-000
    # before creating the remaining sites. A broken base installation stops
    # here instead of spending hours provisioning an invalid 500-site fixture.
    database_status, database_inventory = panel.call("GET", "/api/databases")
    if database_status != 200 or not isinstance(database_inventory, dict):
        raise SystemExit(f"capacity database inventory: HTTP {database_status} {database_inventory!r}")
    database_engine = database_inventory.get("engine")
    if database_engine not in ("mysql", "mariadb", "postgresql"):
        raise SystemExit(f"unsupported capacity database engine: {database_engine!r}")
    database_name = "cap_capacity_probe"
    database_user = "cap_capacity_probe"
    database_password = base64.urlsafe_b64encode(os.urandom(24)).decode().rstrip("=")
    database_status, database_result = panel.call("POST", "/api/databases", {
        "name": database_name, "user": database_user, "site": "cap-000",
        "password": database_password,
    })
    if database_status != 201:
        raise SystemExit(f"provision capacity database: HTTP {database_status} {database_result!r}")
    database_probe_path = os.path.join(static_docroot, "stepanel-capacity-db.php")
    database_owner = os.stat(static_docroot)
    # Keep database credentials unreadable by other users while allowing the
    # configured web server and PHP-FPM pool to route the probe through the
    # site's isolated view.
    create_capacity_database_probe(
        database_probe_path,
        capacity_database_probe_source(database_engine, database_name,
                                       database_user, database_password),
        database_owner.st_uid,
        database_owner.st_gid,
    )
    restore_selinux_context(database_probe_path)
    if not os.path.isfile(database_probe_path) or os.path.islink(database_probe_path):
        raise SystemExit(f"representative database PHP probe was not created safely: {database_probe_path}")
    database_domain = "cap-000.localhost"
    database_status, _, database_detail, _ = site_get(
        database_domain, "/stepanel-capacity-db.php?initialize=1")
    initial_database_response = parse_capacity_database_response(
        database_status, database_detail, "cap-000")
    if not initial_database_response or initial_database_response["writes"] != 1:
        raise SystemExit(f"representative database-backed PHP check failed before scale-out: root={static_docroot!r}, probe={database_probe_path!r}, HTTP {database_status} {database_detail[:500]}")
    log(f"representative PHP/database write-read passed ({database_engine}) before scale-out")

    # Creating the first modern site may establish the shared Caddy home view.
    # After that one-time setup, ordinary account and route changes must not
    # restart the shared listener and interrupt unrelated websites.
    caddy_identity_before_scale = caddy_service_identity() if WEB_SERVER == "caddy" else None

    boundary_site = f"cap-{SITES - 1:03d}"
    boundary_docroot = static_docroot if boundary_site == "cap-000" else None
    for index in range(1, SITES):
        name = f"cap-{index:03d}"
        domain = f"{name}.localhost"
        document_root = create_site(panel, name, domain, route_metrics)
        if name == boundary_site:
            boundary_docroot = document_root
        domains.append(domain)
        if caddy_identity_before_scale is not None and caddy_service_identity() != caddy_identity_before_scale:
            raise SystemExit(f"Caddy restarted while provisioning unrelated route {domain}")
        if (index + 1) % 25 == 0:
            log(f"created {index + 1}/{SITES} sites")
    heavy = []
    for index in range(2):
        name = f"cap-heavy-{index}"
        docroot = create_site(panel, name, f"{name}.localhost", route_metrics)
        if not docroot:
            raise SystemExit("site creation did not report the document root")
        owner = os.stat(docroot)
        with open(os.path.join(docroot, "payload.bin"), "wb") as payload:
            for _ in range(HEAVY_MIB):
                payload.write(os.urandom(1 << 20))
        os.chown(os.path.join(docroot, "payload.bin"), owner.st_uid, owner.st_gid)
        heavy.append(name)
    site_names = [f"cap-{index:03d}" for index in range(SITES)]
    aliases = alias_domains(site_names, DOMAINS)
    aliases_by_site = {}
    for name, domain in aliases:
        aliases_by_site.setdefault(name, []).append(domain)
    alias_count = 0
    for name, site_domains in aliases_by_site.items():
        add_route_batch(panel, name, site_domains, route_metrics)
        domains.extend(site_domains)
        alias_count += len(site_domains)
        if caddy_identity_before_scale is not None and caddy_service_identity() != caddy_identity_before_scale:
            raise SystemExit(f"Caddy restarted while adding alias route batch for {name}")
        if alias_count % 100 == 0 or alias_count == len(aliases):
            log(f"added {alias_count}/{len(aliases)} alias domains in {route_metrics['activation_batches_completed']} combined activations")
    continuity_stop.set()
    continuity_thread.join(timeout=17)
    if continuity_thread.is_alive():
        raise SystemExit("route continuity probe did not stop within its 17-second deadline")
    continuity_failures = [
        result for result in continuity_results
        if result["status"] != 200 or not result["marker_present"]
    ]
    log(
        f"route continuity during provisioning: {len(continuity_results)} "
        f"identity-checked requests, {len(continuity_failures)} failures")
    if continuity_failures:
        raise SystemExit(
            "established cap-000 route was unavailable or served the wrong site "
            f"during provisioning: {continuity_failures[:5]!r}")
    # Every route must actually be served before it carries measured traffic.
    unserved = []
    for domain in domains:
        status, _, detail, _ = site_get(domain)
        if not 200 <= status < 400:
            unserved.append(f"{domain}: HTTP {status} {detail[:120]}")
    if unserved:
        raise SystemExit(f"{len(unserved)} of {len(domains)} domains are not served: {unserved[:5]}")
    log(f"all {len(domains)} domains answered")
    if not boundary_docroot:
        raise SystemExit(f"the dedicated idle-boundary site {boundary_site} has no document root")
    boundary_domain = f"{boundary_site}.localhost"
    boundary_domains = {boundary_domain}
    boundary_domains.update(domain for name, domain in aliases if name == boundary_site)
    traffic_domains = [domain for domain in domains if domain not in boundary_domains]
    if not traffic_domains:
        raise SystemExit("no domains remain for ordinary site traffic after reserving the idle-boundary site")
    boundary_database_name = "cap_idle_probe"
    boundary_database_user = "cap_idle_probe"
    boundary_database_password = base64.urlsafe_b64encode(os.urandom(24)).decode().rstrip("=")
    boundary_status, boundary_result = panel.call("POST", "/api/databases", {
        "name": boundary_database_name, "user": boundary_database_user,
        "site": boundary_site, "password": boundary_database_password,
    })
    if boundary_status != 201:
        raise SystemExit(f"provision idle-boundary database: HTTP {boundary_status} {boundary_result!r}")
    boundary_probe_path = os.path.join(boundary_docroot, "stepanel-idle-boundary-db.php")
    boundary_owner = os.stat(boundary_docroot)
    create_capacity_database_probe(
        boundary_probe_path,
        capacity_database_probe_source(
            database_engine, boundary_database_name, boundary_database_user,
            boundary_database_password, site=boundary_site),
        boundary_owner.st_uid, boundary_owner.st_gid,
    )
    restore_selinux_context(boundary_probe_path)
    if not os.path.isfile(boundary_probe_path) or os.path.islink(boundary_probe_path):
        raise SystemExit(f"idle-boundary database PHP probe was not created safely: {boundary_probe_path}")
    boundary_status, _, boundary_detail, _ = site_get(
        boundary_domain, "/stepanel-idle-boundary-db.php?initialize=1")
    boundary_initial = parse_capacity_database_response(
        boundary_status, boundary_detail, boundary_site)
    if not boundary_initial or boundary_initial["writes"] != 1:
        raise SystemExit(
            f"idle-boundary database-backed PHP fixture failed before measurement: "
            f"HTTP {boundary_status} {boundary_detail[:300]}"
        )
    log(f"reserved {boundary_site} and validated its database-backed PHP response for idle-boundary probes")
    database_status, _, database_detail, _ = site_get(
        database_domain, "/stepanel-capacity-db.php?initialize=1")
    initial_database_response = parse_capacity_database_response(
        database_status, database_detail, "cap-000")
    if not initial_database_response or initial_database_response["writes"] != 2:
        raise SystemExit(f"initial database-backed PHP request failed: HTTP {database_status} {database_detail[:300]}")
    log(f"database-backed PHP write/read remained healthy after scale-out ({database_engine})")
    account_plan = plan_accounts(site_names, ACCOUNTS, ACCOUNT_SITE_LIMIT)
    account_credentials = {}
    for count, (username, owned) in enumerate(account_plan.items(), 1):
        password = base64.urlsafe_b64encode(os.urandom(24)).decode()
        secret = base64.b32encode(os.urandom(20)).decode().rstrip("=")
        status, created = panel.call("POST", "/api/accounts", {"username": username, "password": password,
                                                               "totp_secret": secret, "plan": "professional", "sites": owned})
        if status != 201:
            raise SystemExit(f"create account {username}: HTTP {status} {created!r}")
        account_credentials[username] = (password, secret)
        if count % 25 == 0:
            log(f"created {count}/{len(account_plan)} customer accounts")
    setup_seconds = round(time.time() - setup_started)
    route_elapsed = round(route_metrics["elapsed_s"], 3)
    log(f"setup finished in {setup_seconds}s: {len(domains)} domains, {len(account_plan)} accounts")

    # Start measuring from a ready host. Setup can leave a transient readiness
    # check running (for example a scheduled off-site target probe); any
    # readiness failure after this point still counts against the run.
    ready_deadline = time.time() + 180
    while True:
        try:
            ready_status, ready_body = panel.call("GET", "/readyz", timeout=30)
        except OSError as error:
            ready_status, ready_body = 0, str(error)
        if 200 <= ready_status < 400:
            break
        if time.time() >= ready_deadline:
            raise SystemExit(f"host not ready 180s after setup: HTTP {ready_status} {failure_detail(ready_body)}")
        time.sleep(2)

    scheduled_sites = site_names[:max(SCHEDULED_SITES, 0)]
    for name in scheduled_sites:
        status, schedule = panel.call("PUT", "/api/backup-schedules", {
            "site": name, "interval_minutes": SCHEDULE_MINUTES, "keep_last": 2})
        if status != 200:
            raise SystemExit(f"backup schedule {name}: HTTP {status} {schedule!r}")
    if scheduled_sites:
        log(f"{len(scheduled_sites)} sites back up every {SCHEDULE_MINUTES} min ({len(scheduled_sites) * 60 // SCHEDULE_MINUTES} scheduled jobs/hour)")

    stop = threading.Event()
    fpm_offsets = fpm_log_offsets()
    fpm_since = time.strftime("%Y-%m-%d %H:%M:%S")
    diagnostics_dir = os.environ.get(
        "CAPACITY_DIAGNOSTICS_DIR", "/var/log/stepanel-cert/capacity-diagnostics")
    sampler = Sampler(stop, os.path.join(diagnostics_dir, "resource-samples.jsonl"))
    sampler.start()
    lock = threading.Lock()
    site_results, site_failures, admin_results, admin_failures = [], [], {}, []
    database_results, database_failures, database_write_counts = [], [], []
    slow_site_samples = []
    runtime_metric_samples = []
    customer_results, customer_failures, isolation_failures = {}, [], []
    latest_runtime_metrics = {"sampled_at": None, "body": None}
    measurement_started = time.time()
    measurement_deadline = measurement_started + DURATION
    heavy_window = [None, None]

    def site_client():
        while not stop.is_set():
            domain = random.choice(traffic_domains)
            status, seconds, detail, timings = site_get(domain)
            if not 200 <= status < 400 or seconds >= 1:
                with lock:
                    metrics_body = latest_runtime_metrics["body"]
                    metrics_sampled_at = latest_runtime_metrics["sampled_at"]
            else:
                metrics_body = None
                metrics_sampled_at = None
            runtime_evidence = site_runtime_evidence(
                status, seconds, domain, metrics_body, metrics_sampled_at)
            with lock:
                completed_at = time.time()
                site_results.append((completed_at, status, seconds, timings))
                if 200 <= status < 400 and seconds >= 1:
                    phase_ms = {key.removesuffix("_s"): round(value * 1000, 1)
                                for key, value in timings.items() if key.endswith("_s") and value is not None}
                    retain_slowest_site_sample(slow_site_samples, {
                        "started_s": round(max(0, completed_at - seconds - measurement_started), 1),
                        "completed_s": round(completed_at - measurement_started, 1),
                        "domain": domain,
                        "status": status,
                        "latency_ms": round(seconds * 1000, 1),
                        "phase_ms": phase_ms,
                        "runtime_evidence": runtime_evidence,
                    })
                if not 200 <= status < 400 and len(site_failures) < 50:
                    site_failures.append({"t": round(time.time() - measurement_started, 1), "domain": domain,
                                          "status": status, "latency_ms": round(seconds * 1000, 1),
                                          "failed_phase": timings["failed_phase"],
                                          "phase_ms": {key: round(value * 1000, 1) if value is not None else None
                                                       for key, value in timings.items() if key.endswith("_s")},
                                          "runtime_evidence": runtime_evidence,
                                          "detail": detail})

    def database_client():
        while not stop.is_set():
            status, seconds, detail, _timings = site_get(
                database_domain, "/stepanel-capacity-db.php")
            completed_at = time.time()
            response = parse_capacity_database_response(status, detail)
            valid = response is not None and response["writes"] > 1
            with lock:
                database_results.append((completed_at, status if valid else 500, seconds))
                if valid:
                    database_write_counts.append(response["writes"])
                if not valid and len(database_failures) < 50:
                    database_failures.append({"t": round(completed_at - measurement_started, 1),
                                              "status": status, "detail": detail[:300]})
            stop.wait(DATABASE_INTERVAL)

    def admin_probe():
        probe = Panel()
        probe.jar, probe.opener, probe.csrf = panel.jar, panel.opener, panel.csrf
        paths = ["/api/sites", "/api/jobs", "/readyz", "/api/sites/overview", "/api/accounts"]
        next_metrics_scrape = 0
        while not stop.is_set():
            for path in paths:
                begin = time.perf_counter()
                try:
                    status, body = probe.call("GET", path, timeout=60)
                except OSError as error:
                    status, body = 0, str(error)
                with lock:
                    admin_results.setdefault(path, []).append((time.time(), status, time.perf_counter() - begin))
                    if not 200 <= status < 400 and len(admin_failures) < 50:
                        admin_failures.append({"t": round(time.time() - measurement_started, 1), "path": path,
                                               "status": status, "detail": failure_detail(body)})
            if time.time() >= next_metrics_scrape:
                metrics_started = time.perf_counter()
                try:
                    status, body = probe.call("GET", "/metrics", timeout=60)
                except OSError as error:
                    status, body = 0, str(error)
                sample = {"t": round(time.time() - measurement_started, 1), "status": status,
                          "latency_ms": round((time.perf_counter() - metrics_started) * 1000, 1)}
                if status == 200:
                    sample["metrics"] = parse_site_runtime_metrics(body)
                    with lock:
                        latest_runtime_metrics["sampled_at"] = time.time()
                        latest_runtime_metrics["body"] = body
                else:
                    sample["detail"] = failure_detail(body)
                with lock:
                    runtime_metric_samples.append(sample)
                next_metrics_scrape = time.time() + 15
            stop.wait(0.5)

    # A static file through the same web server and TLS path but no PHP. If
    # it stalls together with the PHP pages, the stall is in the web server
    # or host; if it does not, it is in PHP-FPM.
    static_path = "/stepanel-static-probe.txt"
    static_file = os.path.join(static_docroot, static_path.lstrip("/"))
    with open(static_file, "w", encoding="utf-8") as handle:
        handle.write("static probe\n")
    owner = os.stat(static_docroot)
    os.chown(static_file, owner.st_uid, owner.st_gid)
    os.chmod(static_file, 0o644)
    static_results = []

    def static_probe():
        while not stop.is_set():
            status, seconds, _, timings = site_get(domains[0], static_path)
            with lock:
                static_results.append((time.time(), status, seconds, timings))
            stop.wait(1)

    customer_sessions = []
    for username in list(account_plan)[:max(CUSTOMER_PROBES, 0)]:
        session = Panel()
        password, secret = account_credentials[username]
        session.login(username, password, secret, fresh_window=False)
        customer_sessions.append((username, session))

    boundary_status, _, boundary_detail, _ = site_get(
        boundary_domain, "/stepanel-idle-boundary-db.php")
    boundary_pre_measure = parse_capacity_database_response(
        boundary_status, boundary_detail, boundary_site)
    if not boundary_pre_measure or boundary_pre_measure["writes"] != boundary_initial["writes"] + 1:
        raise SystemExit(
            f"idle-boundary PHP/database warm-up failed before measurement: "
            f"HTTP {boundary_status} {boundary_detail[:300]}"
        )
    boundary_warm_at = time.monotonic()
    def customer_probe(username, session):
        owned = account_plan[username]
        while not stop.is_set():
            for path, key in (("/api/account/hosting", "sites"), ("/api/sites/overview", "sites")):
                begin = time.perf_counter()
                try:
                    status, body = session.call("GET", path, timeout=60)
                except OSError as error:
                    status, body = 0, str(error)
                elapsed = time.perf_counter() - begin
                violation = None
                if status == 200 and isinstance(body, dict):
                    violation = isolation_violation(owned, [item.get("site") for item in body.get(key) or []])
                with lock:
                    customer_results.setdefault(path, []).append((time.time(), status, elapsed))
                    if not 200 <= status < 400 and len(customer_failures) < 50:
                        customer_failures.append({"t": round(time.time() - measurement_started, 1), "account": username,
                                                  "path": path, "status": status, "detail": failure_detail(body)})
                    if violation and len(isolation_failures) < 50:
                        isolation_failures.append({"t": round(time.time() - measurement_started, 1), "account": username,
                                                   "path": path, "difference": violation})
            stop.wait(1)

    idle_boundary_results = []

    def idle_boundary_probe():
        last_completion = boundary_warm_at
        expected_writes = boundary_pre_measure["writes"] + 1
        interval = FPM_IDLE_TIMEOUT_S + FPM_IDLE_MARGIN_S
        for cycle in range(1, len(boundary_schedule) + 1):
            if stop.wait(interval):
                return
            for request_index in range(FPM_IDLE_BURST_REQUESTS + 1):
                request_started = time.monotonic()
                status, seconds, detail, _timings = site_get(
                    boundary_domain, "/stepanel-idle-boundary-db.php")
                response = parse_capacity_database_response(
                    status, detail, boundary_site)
                expected = expected_writes
                error = None
                if not 200 <= status < 300:
                    error = f"HTTP {status}: {detail[:300]}"
                elif response is None:
                    error = f"invalid database-backed response: {detail[:300]}"
                elif response["writes"] != expected:
                    error = (f"expected committed write counter {expected}, "
                             f"got {response['writes']}")
                if response is not None and response["writes"] == expected:
                    expected_writes += 1
                completed = time.monotonic()
                record = {
                    "cycle": cycle,
                    "kind": "idle_boundary" if request_index == 0 else "warm_burst",
                    "burst_index": request_index,
                    "idle_s": round(request_started - last_completion, 3) if request_index == 0 else 0,
                    "status": status,
                    "latency_ms": round(seconds * 1000, 1),
                    "expected_writes": expected,
                    "observed_writes": response.get("writes") if response else None,
                    "error": error,
                }
                with lock:
                    idle_boundary_results.append(record)
                last_completion = completed

    threads = [threading.Thread(target=site_client, daemon=True) for _ in range(CLIENTS)]
    threads.extend(threading.Thread(target=database_client, daemon=True)
                   for _ in range(DATABASE_CLIENTS))
    threads.extend(threading.Thread(target=customer_probe, args=probe, daemon=True) for probe in customer_sessions)
    threads.append(threading.Thread(target=admin_probe, daemon=True))
    threads.append(threading.Thread(target=static_probe, daemon=True))
    threads.append(threading.Thread(target=idle_boundary_probe, daemon=True))
    restart = {"started": None, "ready": None, "error": None}

    def restart_under_load():
        if stop.wait(DURATION * RESTART_AT):
            return
        units = ["stepanel.service"]
        if subprocess.run(["systemctl", "is-enabled", "--quiet", "stepanel-worker.service"]).returncode == 0:
            units.append("stepanel-worker.service")
        log(f"restarting {' '.join(units)} under load")
        restart["started"] = time.time()
        result = subprocess.run(["systemctl", "restart", *units], capture_output=True, text=True)
        if result.returncode != 0:
            restart["error"] = f"systemctl restart failed: {result.stderr.strip()[:300]}"
            return
        deadline = time.time() + 300
        while time.time() < deadline:
            try:
                ready_status, _ = Panel().call("GET", "/readyz", timeout=10)
            except OSError:
                ready_status = 0
            if 200 <= ready_status < 400:
                restart["ready"] = time.time()
                log(f"ready again {round(restart['ready'] - restart['started'], 1)}s after the restart")
                return
            time.sleep(0.5)
        restart["error"] = "the host was not ready 300s after the restart"

    if RESTART:
        threads.append(threading.Thread(target=restart_under_load, daemon=True))
    for thread in threads:
        thread.start()

    if stop.wait(DURATION / 4) and sampler.error:
        for thread in threads:
            thread.join(timeout=30)
        sampler.join(timeout=10)
        raise SystemExit(sampler.error)
    log("starting two heavy backups")
    heavy_jobs = []
    for name in heavy:
        enqueued = time.time()
        status, response = panel.call("POST", "/api/backups", {"site": name, "include_databases": False})
        if status not in (200, 202):
            raise SystemExit(f"heavy backup {name}: HTTP {status} {response!r}")
        heavy_jobs.append({"site": name, "job": response["job_id"], "enqueued": enqueued})
    heavy_window[0] = time.time()
    while time.time() < measurement_deadline and not sampler.error:
        for job in heavy_jobs:
            if "state" in job:
                continue
            result = read_job_state_during_restart(panel, job["job"], restart)
            if result is None:
                continue
            status, state = result
            if status == 200 and isinstance(state, dict):
                record_heavy_job_state(job, state, time.time())
        remaining = measurement_deadline - time.time()
        if remaining > 0:
            time.sleep(min(0.5, remaining))
    measurement_ended = time.time()
    if all("finished_at" in job for job in heavy_jobs):
        heavy_window[1] = min(max(job["finished_at"] for job in heavy_jobs), measurement_ended)
    else:
        heavy_window[1] = measurement_ended
    if sampler.error:
        stop.set()
        for thread in threads:
            thread.join(timeout=30)
        sampler.join(timeout=10)
        raise SystemExit(sampler.error)
    stop.set()
    for thread in threads:
        thread.join(timeout=30)
    sampler.join(timeout=10)
    if sampler.error:
        raise SystemExit(sampler.error)

    # Backup completion is recorded outside the fixed traffic window. Long
    # backups must not silently extend the configured measurement duration.
    for job in heavy_jobs:
        job_deadline = time.time() + DURATION * 4
        while "running_at" not in job:
            result = read_job_state_during_restart(panel, job["job"], restart)
            if result is None:
                time.sleep(0.5)
                continue
            status, state = result
            if status == 200 and isinstance(state, dict):
                record_heavy_job_state(job, state, time.time())
            if "running_at" not in job:
                if time.time() >= job_deadline:
                    raise SystemExit(f"heavy backup {job['site']} did not start within {DURATION * 4}s")
                time.sleep(0.5)
        if "state" not in job:
            final = panel.wait_job(job["job"], limit=max(1, job_deadline - time.time()), poll=0.5)
            record_heavy_job_state(job, final, time.time())

    restart_windows = []
    if restart["started"] is not None:
        restart_windows.append((restart["started"], (restart["ready"] or time.time()) + RESTART_SETTLE_S))
    scheduled_count, scheduled_problems = 0, []
    if scheduled_sites:
        for name in scheduled_sites:
            status, _ = panel.call("DELETE", "/api/backup-schedules?site=" + urllib.parse.quote(name))
            if not 200 <= status < 300:
                scheduled_problems.append(f"{name}: could not remove the schedule (HTTP {status})")
        # Jobs straddling the restart must still finish; none may be lost.
        settle_deadline = time.time() + 600
        while True:
            status, listing = panel.call("GET", "/api/jobs", timeout=60)
            jobs = listing.get("jobs", []) if status == 200 and isinstance(listing, dict) else []
            pending = [job for job in jobs if job.get("kind") == "site.backup" and job.get("user") in scheduled_sites
                       and job.get("state") in ("queued", "running")]
            if status == 200 and not pending:
                break
            if time.time() >= settle_deadline:
                scheduled_problems.append(f"{len(pending)} scheduled backup(s) were still queued or running 600s after measurement")
                break
            time.sleep(2)
        # A short diagnostic run may end before the scheduler's next tick.
        # Still validate any scheduled jobs that did run, but only require
        # per-site coverage when the measurement spans a full schedule period.
        scheduled_count, findings = scheduled_job_findings(
            jobs, scheduled_sites, measurement_started, SCHEDULE_MINUTES * 60 * 0.5,
            require_run=DURATION >= SCHEDULE_MINUTES * 60, until=measurement_ended)
        scheduled_problems.extend(findings)

    lock_errors = subprocess.run(
        ["journalctl", "--since", since, "-u", "stepanel", "-u", "stepanel-worker", "--no-pager", "-q"],
        capture_output=True, text=True).stdout
    fpm_errors = fpm_log_errors(fpm_offsets, fpm_since)
    lock_error_count = sum(1 for line in lock_errors.splitlines() if "database is locked" in line or "SQLITE_BUSY" in line)

    def window(results, inside):
        begin, end = heavy_window
        return window_latencies(results, inside, begin, end)

    def phase_window(results, inside):
        begin, end = heavy_window
        return [timings for (t, _status, _seconds, timings) in results
                if ((begin <= t <= end) == inside)]

    def summarize_phases(results):
        phases = {}
        for key in ("client_setup_s", "tcp_connect_s", "tls_handshake_s",
                    "time_to_first_byte_s", "response_transfer_s", "total_s"):
            measured = [item[key] for item in results if item.get(key) is not None]
            phases[key.removesuffix("_s")] = summarize(measured)
        return phases

    boundary_errors = [record for record in idle_boundary_results if record["error"]]
    boundary_completed_cycles = len({record["cycle"] for record in idle_boundary_results})
    boundary_expected_requests = len(boundary_schedule) * (FPM_IDLE_BURST_REQUESTS + 1)
    cold_boundary_results = [record for record in idle_boundary_results
                             if record["kind"] == "idle_boundary"]
    warm_boundary_results = [record for record in idle_boundary_results
                             if record["kind"] == "warm_burst"]

    report = {
        "profile": PROFILE, "web_server": WEB_SERVER, "site_scheme": SITE_SCHEME,
        "sites": SITES,
        "domains": len(domains), "accounts": len(account_plan),
        "customer_probes": len(customer_sessions), "duration_s": DURATION, "site_clients": CLIENTS,
        "heavy_mib": HEAVY_MIB, "started_utc": started_at, "setup_s": setup_seconds,
        "route_provisioning": {
            **{key: value for key, value in route_metrics.items()
               if not key.startswith("_")},
            "elapsed_s": route_elapsed,
            "routes_per_second": round(route_metrics["completed"] / route_elapsed, 2) if route_elapsed > 0 else None,
            "phase_latency_s": {
                "preview": summarize_seconds(route_metrics["_preview_samples_s"]),
                "apply_single": summarize_seconds(route_metrics["_apply_samples_s"]),
                "apply_batch": summarize_seconds(route_metrics["_apply_batch_samples_s"]),
            },
            "continuity_probe": {
                "domain": domains[0],
                "path": continuity_probe_path,
                "requests": len(continuity_results),
                "failures": len(continuity_failures),
                "max_elapsed_s": round(max(
                    (result["elapsed_s"] for result in continuity_results),
                    default=0), 4),
                "failure_samples": continuity_failures[:20],
            },
        },
        "host": {"kernel": platform.release(), "machine": platform.machine(),
                 "logical_cpus": os.cpu_count()},
        "site_requests": {
            "total": len(site_results),
            "timeline_5s": request_timeline(site_results, measurement_started),
            "static_probe": {
                "path": static_path,
                "total": len(static_results),
                "errors": sum(1 for (_, status, _, _) in static_results if not 200 <= status < 400),
                "timeline_5s": request_timeline(static_results, measurement_started),
            },
            "errors": sum(1 for (_, status, _, _) in site_results if not 200 <= status < 400),
            "status_counts": dict(sorted(Counter(status for (_, status, _, _) in site_results).items())),
            "transport_failure_phase_counts": dict(sorted(Counter(
                timings["failed_phase"] for (_, status, _, timings) in site_results
                if status == 0).items())),
            "error_samples": site_failures,
            "baseline": summarize(window(site_results, False)),
            "during_heavy": summarize(window(site_results, True)),
            "baseline_outcomes": window_status_counts(
                site_results, False, *heavy_window),
            "during_heavy_outcomes": window_status_counts(
                site_results, True, *heavy_window),
            "phase_latency_baseline": summarize_phases(phase_window(site_results, False)),
            "phase_latency_during_heavy": summarize_phases(phase_window(site_results, True)),
            "slow_success_samples": slow_site_samples,
        },
        "database_backed_php": {
            "engine": database_engine,
            "clients": DATABASE_CLIENTS,
            "interval_s": DATABASE_INTERVAL,
            "total": len(database_results),
            "errors": sum(1 for (_, status, _) in database_results
                          if not 200 <= status < 400),
            "errors_outside_restart_window": errors_outside_windows(
                database_results, restart_windows),
            "confirmed_committed_writes": len(database_write_counts),
            "max_write_counter_observed": max(database_write_counts, default=1),
            "latency_s": summarize([seconds for (_, _, seconds) in database_results]),
            "status_counts": dict(sorted(Counter(status for (_, status, _)
                                                  in database_results).items())),
            "error_samples": database_failures,
        },
        "php_fpm_idle_boundary": {
            "site": boundary_site,
            "domain": boundary_domain,
            "database": boundary_database_name,
            "idle_timeout_s": FPM_IDLE_TIMEOUT_S,
            "margin_s": FPM_IDLE_MARGIN_S,
            "burst_requests_after_cold_start": FPM_IDLE_BURST_REQUESTS,
            "planned_cycles": len(boundary_schedule),
            "completed_cycles": boundary_completed_cycles,
            "expected_requests": boundary_expected_requests,
            "completed_requests": len(idle_boundary_results),
            "errors": len(boundary_errors),
            "idle_duration_s": summarize_seconds([record["idle_s"] for record in cold_boundary_results]),
            "cold_start_latency_ms": summarize([record["latency_ms"] / 1000 for record in cold_boundary_results]),
            "warm_burst_latency_ms": summarize([record["latency_ms"] / 1000 for record in warm_boundary_results]),
            "error_samples": boundary_errors[:25],
            "requests": idle_boundary_results,
        },
        "admin": {path: {
            "errors": sum(1 for (_, status, _) in results if not 200 <= status < 400),
            "baseline": summarize(window(results, False)),
            "during_heavy": summarize(window(results, True)),
        } for path, results in admin_results.items()},
        "customer": {path: {
            "errors": sum(1 for (_, status, _) in results if not 200 <= status < 400),
            "baseline": summarize(window(results, False)),
            "during_heavy": summarize(window(results, True)),
        } for path, results in customer_results.items()},
        "customer_failures": customer_failures,
        "tenant_isolation_failures": isolation_failures,
        "restart_under_load": {
            "enabled": RESTART,
            "ready_after_s": round(restart["ready"] - restart["started"], 1) if restart["ready"] and restart["started"] else None,
            "error": restart["error"],
            "admin_errors_in_window": sum(1 for results in admin_results.values() for (t, status, _) in results
                                          if not 200 <= status < 400 and any(b <= t <= e for b, e in restart_windows)),
            "customer_errors_in_window": sum(1 for results in customer_results.values() for (t, status, _) in results
                                             if not 200 <= status < 400 and any(b <= t <= e for b, e in restart_windows)),
        },
        "scheduled_jobs": {
            "sites": len(scheduled_sites), "interval_minutes": SCHEDULE_MINUTES,
            "rate_per_hour": len(scheduled_sites) * 60 // SCHEDULE_MINUTES if SCHEDULE_MINUTES else 0,
            "completed_in_window": scheduled_count, "problems": scheduled_problems,
        },
        "site_runtime_diagnostics": {
            **summarize_runtime_metrics(runtime_metric_samples),
            "samples": runtime_metric_samples,
        },
        "heavy_operations": [{
            "site": job["site"], "state": job.get("state"),
            "queue_wait_s": round(job.get("running_at", job["enqueued"]) - job["enqueued"], 2),
            "duration_s": round(job.get("finished_at", 0) - job.get("running_at", job["enqueued"]), 1),
        } for job in heavy_jobs],
        "resources": {
            key: {"max": max(s[key] for s in sampler.samples), "mean": round(sum(s[key] for s in sampler.samples) / len(sampler.samples), 1)}
            for key in ("cpu_pct", "panel_worker_rss_mib", "php_fpm_rss_mib", "mariadb_rss_mib", "disk_read_mib_s", "disk_write_mib_s",
                        "disk_read_await_ms", "disk_write_await_ms", "disk_weighted_queue_depth",
                        "cpu_some_avg10", "cpu_some_stall_pct", "memory_some_avg10", "memory_some_stall_pct",
                        "memory_full_avg10", "memory_full_stall_pct", "io_some_avg10", "io_some_stall_pct",
                        "io_full_avg10", "io_full_stall_pct", "fpm_master_fds", "fpm_master_fd_limit", "fpm_children")
            if any(key in sample for sample in sampler.samples)
        } if sampler.samples else {},
        "disk_devices": summarize_disk_devices(sampler.samples),
        "resource_samples": sampler.samples,
        "pressure_availability": sampler.pressure_availability,
        "min_mem_available_mib": min((s["mem_available_mib"] for s in sampler.samples), default=None),
        "control_plane_lock_errors": lock_error_count,
        "fpm_log_errors": fpm_errors,
        "admin_failures": admin_failures,
    }
    os.makedirs(os.path.dirname(REPORT), exist_ok=True)
    with open(REPORT, "w") as handle:
        json.dump(report, handle, indent=2)

    print(f"# Capacity profile `{PROFILE}` on `{WEB_SERVER}` over `{SITE_SCHEME.upper()}`: {SITES} sites, {len(domains)} domains, {len(account_plan)} customer accounts\n")
    print(f"Started {started_at} UTC; setup {setup_seconds}s; {DURATION}s measured with {CLIENTS} site clients; two {HEAVY_MIB} MiB backups started at {DURATION // 4}s.\n")
    preview_elapsed = round(route_metrics["preview_elapsed_s"], 3)
    apply_elapsed = round(route_metrics["apply_elapsed_s"], 3)
    print(
        f"Route provisioning: {route_metrics['completed']}/{route_metrics['attempted']} routes "
        f"in {route_elapsed}s ({report['route_provisioning']['routes_per_second']} routes/s; "
        f"preview {preview_elapsed}s, apply {apply_elapsed}s; "
        f"activations={route_metrics['activation_batches_completed']}/{route_metrics['activation_batches_attempted']}; "
        f"phase failures preview={route_metrics['preview_failed']} "
        f"apply={route_metrics['apply_failed']}).\n"
    )
    print("| Traffic | Window | Requests | p50 ms | p95 ms | p99 ms | max ms | Errors |")
    print("| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |")
    rows = ([("site pages", report["site_requests"], site_results)]
            + [(path, data, admin_results[path]) for path, data in report["admin"].items()]
            + [(f"customer {path}", data, customer_results[path]) for path, data in report["customer"].items()])
    for name, data, results in rows:
        for label in ("baseline", "during_heavy"):
            stats = data[label]
            outcomes = window_status_counts(results, label == "during_heavy", *heavy_window)
            print(f"| {name} | {label.replace('_', ' ')} | {stats['count']} | {stats['p50_ms']} | {stats['p95_ms']} | {stats['p99_ms']} | {stats['max_ms']} | {outcomes['errors']} |")
    print("\n| Heavy operation | State | Queue wait s | Duration s |")
    print("| --- | --- | ---: | ---: |")
    for job in report["heavy_operations"]:
        print(f"| backup {job['site']} | {job['state']} | {job['queue_wait_s']} | {job['duration_s']} |")
    print("\n| Resource | Mean | Max |")
    print("| --- | ---: | ---: |")
    for key, values in report["resources"].items():
        print(f"| {key} | {values['mean']} | {values['max']} |")
    for label in ("baseline", "during_heavy"):
        print(f"\n| Site-request phase latency, {label.replace('_', ' ')} | p50 ms | p95 ms | p99 ms | max ms | samples |")
        print("| --- | ---: | ---: | ---: | ---: | ---: |")
        for phase, stats in report["site_requests"][f"phase_latency_{label}"].items():
            print(f"| {phase} | {stats['p50_ms']} | {stats['p95_ms']} | {stats['p99_ms']} | {stats['max_ms']} | {stats['count']} |")
    print(f"\nSite transport failure phases: {report['site_requests']['transport_failure_phase_counts']}")
    timeline = report["site_requests"]["timeline_5s"]
    stalled = sum(1 for _, ok, failed in timeline if failed and ok <= 1)
    static = report["site_requests"]["static_probe"]
    print(f"\nSite request timeline: {stalled} of {len(timeline)} five-second windows had failures with at most one success. "
          f"Static file probe (no PHP, {static['path']}): {static['errors']} of {static['total']} requests failed.")
    print(f"\nMinimum available memory: {report['min_mem_available_mib']} MiB. Control-plane database-lock errors in the panel and worker journals: {lock_error_count}.")
    fpm_resources = report["resources"]
    disk_resources = ("disk_read_await_ms", "disk_write_await_ms", "disk_weighted_queue_depth")
    if any(key in fpm_resources for key in disk_resources):
        disk_summary = ", ".join(
            f"{key} max {fpm_resources[key]['max']}" for key in disk_resources if key in fpm_resources)
        print(f"Disk I/O latency and queue: {disk_summary}.")
    if report["disk_devices"]:
        print("\n| Disk device | Read await max ms | Write await max ms | Busy max % | Queue depth max | Read max MiB/s | Write max MiB/s |")
        print("| --- | ---: | ---: | ---: | ---: | ---: | ---: |")
        for name, metrics in report["disk_devices"].items():
            print(
                f"| {name} | {metrics['read_await_ms']['max']} | "
                f"{metrics['write_await_ms']['max']} | {metrics['busy_pct']['max']} | "
                f"{metrics['weighted_queue_depth']['max']} | "
                f"{metrics['read_mib_s']['max']} | {metrics['write_mib_s']['max']} |"
            )
    pressure_resources = ("cpu_some_avg10", "cpu_some_stall_pct", "memory_some_avg10", "memory_some_stall_pct",
                          "memory_full_avg10", "memory_full_stall_pct", "io_some_avg10", "io_some_stall_pct",
                          "io_full_avg10", "io_full_stall_pct")
    pressure_summary = ", ".join(
        f"{key} max {fpm_resources[key]['max']}%" for key in pressure_resources if key in fpm_resources)
    if pressure_summary:
        print(f"Linux pressure stall: {pressure_summary}.")
    print("Linux pressure stall sources: " + ", ".join(
        f"{resource}={'available' if details['available'] else details['error']}"
        for resource, details in report["pressure_availability"].items()) + ".")
    if "fpm_master_fds" in fpm_resources:
        print(f"\nPHP-FPM master descriptors: peak {fpm_resources['fpm_master_fds']['max']} of a {fpm_resources['fpm_master_fd_limit']['max']} limit; peak live children {fpm_resources['fpm_children']['max']}.")
    print(f"PHP-FPM master warnings during measurement: {fpm_errors['counts']}")
    for line in fpm_errors["examples"]:
        print(f"- `{line}`")
    runtime = report["site_runtime_diagnostics"]
    peak = runtime["peak"]
    print("\n| Site runtime diagnostics | Value |")
    print("| --- | ---: |")
    print(f"| /metrics scrapes (failed) | {runtime['scrapes']} ({runtime['failed_scrapes']}) |")
    print(f"| Peak sampled sites / available FPM pools | {peak['sites_sampled']} / {peak['fpm_available_sites']} |")
    print(f"| Peak saturated pools / listen queue | {peak['saturated_sites']} / {peak['max_listen_queue']} |")
    print(f"| Peak active workers / slow requests | {peak['max_active_workers']} / {peak['max_slow_requests']} |")
    print(f"| Peak site CPU quota / memory limit use | {peak['max_site_cpu_quota_utilization_pct']}% / {peak['max_site_memory_limit_utilization_pct']}% |")
    print(f"| Oldest FPM sample age | {peak['oldest_fpm_sample_age_s']} s |")
    runtime_diagnostics = report["site_runtime_diagnostics"]
    print(f"| Maximum sites without an FPM sample | {runtime_diagnostics['max_sites_without_fpm_sample']} |")
    if runtime_diagnostics["fpm_unavailable_site_samples"]:
        print(f"| FPM-unavailable site examples (up to 25) | {', '.join(runtime_diagnostics['fpm_unavailable_site_samples'])} |")
    if runtime_diagnostics["saturated_site_samples"]:
        print(f"| Saturated site examples (up to 25) | {', '.join(runtime_diagnostics['saturated_site_samples'])} |")
    if site_failures:
        print("\nSite HTTP failures (first 20):")
        for failure in site_failures[:20]:
            print(f"- t={failure['t']}s {failure['domain']} HTTP {failure['status']} ({failure['latency_ms']} ms; phase={failure['failed_phase']}; timings={failure['phase_ms']}): {failure['detail'][:300].replace('|', '/')}")
    slow_site_samples = report["site_requests"]["slow_success_samples"]
    if slow_site_samples:
        print("\n| Slow successful PHP request start s | Complete s | Domain | HTTP | Total ms | TTFB ms | Connect ms | TLS ms |")
        print("| ---: | ---: | --- | ---: | ---: | ---: | ---: | ---: |")
        for sample in slow_site_samples:
            phases = sample["phase_ms"]
            print(f"| {sample['started_s']} | {sample['completed_s']} | {sample['domain']} | {sample['status']} | {sample['latency_ms']} | {phases.get('time_to_first_byte')} | {phases.get('tcp_connect')} | {phases.get('tls_handshake')} |")
    if admin_failures:
        print("\n| Admin failure at s | Path | Status | Detail |")
        print("| ---: | --- | ---: | --- |")
        for failure in admin_failures[:20]:
            print(f"| {failure['t']} | {failure['path']} | {failure['status']} | {failure['detail'][:200].replace('|', '/')} |")
    print(f"\nTenant isolation: {len(customer_sessions)} customer probe(s); {len(isolation_failures)} listing(s) differed from the account's own sites.")
    database_report = report["database_backed_php"]
    print(f"\nDatabase-backed PHP: {database_report['engine']}, {database_report['clients']} client(s), "
          f"{database_report['confirmed_committed_writes']} confirmed commits "
          f"(counter {database_report['max_write_counter_observed']}), {database_report['errors']} failed request(s) "
          f"({database_report['errors_outside_restart_window']} outside the panel restart window).")
    for failure in database_failures[:20]:
        print(f"- t={failure['t']}s HTTP {failure['status']}: {failure['detail'][:200]}")
    for failure in isolation_failures[:20]:
        print(f"- t={failure['t']}s {failure['account']} {failure['path']}: {failure['difference']}")
    boundary_report = report["php_fpm_idle_boundary"]
    print(f"\nPHP-FPM idle-boundary database probe: {boundary_report['site']} at "
          f"{boundary_report['idle_timeout_s']}s + {boundary_report['margin_s']}s; "
          f"{boundary_report['completed_cycles']}/{boundary_report['planned_cycles']} cold-start cycles, "
          f"{boundary_report['errors']} failed or misidentified responses.")
    print(f"Cold-start latency ms: {boundary_report['cold_start_latency_ms']}; "
          f"warm burst latency ms: {boundary_report['warm_burst_latency_ms']}; "
          f"observed idle s: {boundary_report['idle_duration_s']}.")
    for failure in boundary_errors[:20]:
        print(f"- cycle {failure['cycle']} {failure['kind']} HTTP {failure['status']}: {failure['error']}")
    if customer_failures:
        print("\n| Customer failure at s | Account | Path | Status | Detail |")
        print("| ---: | --- | --- | ---: | --- |")
        for failure in customer_failures[:20]:
            print(f"| {failure['t']} | {failure['account']} | {failure['path']} | {failure['status']} | {failure['detail'][:200].replace('|', '/')} |")
    restart_report = report["restart_under_load"]
    if RESTART:
        print(f"\nRestart under load: ready again after {restart_report['ready_after_s']} s; "
              f"{restart_report['admin_errors_in_window']} admin and {restart_report['customer_errors_in_window']} customer probe failure(s) inside the restart window"
              + (f"; error: {restart_report['error']}" if restart_report["error"] else ""))
    scheduled_report = report["scheduled_jobs"]
    if scheduled_sites:
        print(f"\nScheduled jobs: {scheduled_report['sites']} sites every {SCHEDULE_MINUTES} min ({scheduled_report['rate_per_hour']}/hour); "
              f"{scheduled_count} scheduled backup(s) ran during measurement; {len(scheduled_problems)} problem(s).")
        for problem in scheduled_problems[:20]:
            print(f"- {problem}")
    admin_errors = sum(errors_outside_windows(results, restart_windows) for results in admin_results.values())
    customer_errors = sum(errors_outside_windows(results, restart_windows) for results in customer_results.values())
    failed = (report["site_requests"]["errors"] or admin_errors or customer_errors or isolation_failures
              or database_report["errors_outside_restart_window"]
              or database_report["confirmed_committed_writes"] < 1
              or boundary_errors or boundary_completed_cycles != len(boundary_schedule)
              or len(idle_boundary_results) != boundary_expected_requests
              or any(j["state"] != "completed" for j in report["heavy_operations"])
              or restart_report["error"] or scheduled_problems)
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
