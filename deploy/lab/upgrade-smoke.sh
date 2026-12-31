#!/usr/bin/env bash
set -Eeuo pipefail
upgrade_smoke_error() {
  local status=$1 line=$2 command=$3
  trap - ERR
  echo "upgrade smoke failed at line $line (status $status): $command" >&2
  exit "$status"
}
trap 'upgrade_smoke_error "$?" "$LINENO" "$BASH_COMMAND"' ERR

# shellcheck source=upgrade-php-pool-check.sh
. "$(dirname "${BASH_SOURCE[0]}")/upgrade-php-pool-check.sh"
# shellcheck source=upgrade-control-plane-check.sh
. "$(dirname "${BASH_SOURCE[0]}")/upgrade-control-plane-check.sh"

[[ $EUID -eq 0 ]] || { echo 'upgrade smoke must run as root' >&2; exit 1; }
previous_root=${1:?previous release tree is required}
candidate_root=${2:?candidate release tree is required}
broken_root=${3:-}
# STEPANEL_UPGRADE_INTERRUPT_AT names an installer journal phase. When set,
# the first candidate install is killed with SIGKILL as soon as that phase
# starts, so no rollback runs, and the smoke then requires a plain rerun of
# the candidate installer to complete the upgrade.
interrupt_at=${STEPANEL_UPGRADE_INTERRUPT_AT:-}
[[ -z $interrupt_at || $interrupt_at =~ ^[a-z_]+$ ]] || { echo "invalid installer phase: $interrupt_at" >&2; exit 1; }
# Whole-guest loss during the upgrade is a two-run exercise driven by
# deploy/lab/upgrade-vm.sh. With STEPANEL_UPGRADE_GUEST_LOSS_AT=PHASE the
# smoke prepares the previous release, starts the candidate installer
# detached, and exits once the installer journal records PHASE; the harness
# then kills the guest. After the reboot, STEPANEL_UPGRADE_RESUME=1 skips the
# preparation, reruns the candidate installer, and runs every check.
guest_loss_at=${STEPANEL_UPGRADE_GUEST_LOSS_AT:-}
[[ -z $guest_loss_at || $guest_loss_at =~ ^[a-z_]+$ ]] || { echo "invalid installer phase: $guest_loss_at" >&2; exit 1; }
resume=${STEPANEL_UPGRADE_RESUME:-0}
[[ $resume == 0 || $resume == 1 ]] || { echo 'STEPANEL_UPGRADE_RESUME must be 0 or 1' >&2; exit 1; }
[[ -z $guest_loss_at || $resume == 0 ]] || { echo 'guest loss and resume are separate runs' >&2; exit 1; }
smoke_state=/var/lib/stepanel-upgrade-smoke.state
# STEPANEL_UPGRADE_ROLLBACK=1 finally undoes the committed upgrade with the
# documented procedure (docs/COMPATIBILITY.md), proves the previous release
# runs again, and upgrades once more.
post_upgrade_rollback=${STEPANEL_UPGRADE_ROLLBACK:-0}
[[ $post_upgrade_rollback == 0 || $post_upgrade_rollback == 1 ]] || { echo 'STEPANEL_UPGRADE_ROLLBACK must be 0 or 1' >&2; exit 1; }
previous_version=${STEPANEL_PREVIOUS_VERSION:?STEPANEL_PREVIOUS_VERSION (for example 0.7.0) is required}
[[ $previous_version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "invalid previous version: $previous_version" >&2; exit 1; }

[[ -x "$previous_root/install.sh" && -x "$previous_root/stepanel" ]] || { echo "invalid previous release tree: $previous_root" >&2; exit 1; }
[[ -x "$candidate_root/install.sh" && -x "$candidate_root/stepanel" && -x "$candidate_root/stepanel-root" && -x "$candidate_root/stepanelctl" ]] || { echo "invalid candidate release tree: $candidate_root" >&2; exit 1; }
if [[ -n "$broken_root" && ( ! -x "$broken_root/install.sh" || ! -x "$broken_root/stepanel" ) ]]; then
  echo "invalid deliberately broken release tree: $broken_root" >&2
  exit 1
fi
# Lab only: the smoke installs and replaces StePanel and prints diagnostics
# on failure, so it refuses a host that already has an installation.
if (( ! resume )) && [[ -e /etc/ste-panel.env || -e /opt/stepanel ]]; then
  echo 'upgrade smoke refuses a host with an existing StePanel installation; run it on a disposable host' >&2
  exit 1
fi
if [[ ! -f /sys/fs/cgroup/cgroup.controllers && ! -d /sys/fs/cgroup/systemd ]]; then
  echo 'upgrade smoke requires a systemd-compatible cgroup hierarchy' >&2
  exit 77
fi

export STEPANEL_ENV=production
export STEPANEL_LISTEN=127.0.0.1:8090
export STEPANEL_TLS_TERMINATED=1
. "$(dirname -- "${BASH_SOURCE[0]}")/test-credentials.sh"
lab_ensure_admin_test_credentials


export STEPANEL_SESSION_SECRET=ci-upgrade-session-secret-012345678901234567890123
export STEPANEL_AUDIT_KEY=ci-upgrade-audit-key-012345678901234567890123456789
export STEPANEL_ACCOUNT_KEY=ci-upgrade-account-key-012345678901234567890123456
# This disposable host has no project quota filesystem; production installs
# retain the default quota enforcement.
export STEPANEL_SKIP_QUOTA_CHECK=1
# Keep the systemd credential file non-empty even though local socket database
# administration does not use a database password. The service deliberately
# rejects an invalid credential file during startup.
export STEPANEL_DB_PASSWORD=ci-upgrade-db-credential
export STEPANEL_DB_ENGINE=${STEPANEL_DB_ENGINE:-mariadb}
export STEPANEL_WEBSERVER=${STEPANEL_WEBSERVER:-caddy}
export STEPANEL_DB_VERSION=default
export STEPANEL_PANEL_HOSTNAME=panel.example.test
export STEPANEL_INSTALL_DB_ADMIN=0
export STEPANEL_INSTALL_MAIL=0
export STEPANEL_INSTALL_FTP=0
export STEPANEL_INSTALL_NODE=0
export STEPANEL_INSTALL_SECURITY=0
export STEPANEL_REQUIRE_OFFSITE_BACKUP=1
export STEPANEL_OFFSITE_TARGET=local:/tmp/stepanel-offsite

# The published releases require the administrator's MFA token for the later
# worker-drain exercise. Wait for a fresh counter each time so replay
# protection remains part of that test.
admin_login_jar() {
  local jar=$1 totp response http_status response_body
  wait_ready 'panel before administrator login'
  sleep $((31 - $(date +%s) % 30))
  totp=$(python3 -c '
import base64, hashlib, hmac, struct, sys, time
secret = sys.argv[1].strip().upper()
secret += "=" * ((8 - len(secret) % 8) % 8)
digest = hmac.new(base64.b32decode(secret), struct.pack(">Q", int(time.time()) // 30), hashlib.sha1).digest()
offset = digest[-1] & 0x0f
code = (struct.unpack(">I", digest[offset:offset + 4])[0] & 0x7fffffff) % 1000000
print("%06d" % code)
' "$STEPANEL_ADMIN_TOTP_SECRET")
  rm -f -- "$jar"
  curl --fail --silent --show-error --max-time 10 -c "$jar" http://127.0.0.1:8090/login >/dev/null
  if ! response=$(curl --silent --show-error --max-time 10 -L -b "$jar" -c "$jar" \
    -H 'Accept: application/json' \
    --data-urlencode "username=${STEPANEL_ADMIN_USERNAME:-admin}" \
    --data-urlencode "password=$STEPANEL_ADMIN_PASSWORD" \
    --data-urlencode "totp=$totp" \
    -w $'\nSTEPANEL_HTTP_STATUS=%{http_code}' \
    http://127.0.0.1:8090/login); then
    echo 'administrator login request failed before receiving an HTTP response' >&2
    return 1
  fi
  http_status=${response##*$'\nSTEPANEL_HTTP_STATUS='}
  response_body=${response%$'\nSTEPANEL_HTTP_STATUS='*}
  if [[ ! $http_status =~ ^2[0-9][0-9]$ ]]; then
    printf 'administrator login returned HTTP %s' "${http_status:-unknown}" >&2
    if detail=$(python3 - "$response_body" <<'PY'
import json
import sys

try:
    payload = json.loads(sys.argv[1])
except (json.JSONDecodeError, TypeError):
    raise SystemExit(0)
fields = {
    key: payload.get(key)
    for key in ("error_code", "error", "request_id", "retry_after_seconds")
    if payload.get(key) is not None
}
if fields:
    print(json.dumps(fields, sort_keys=True))
PY
    ); then
      [[ -z $detail ]] || printf ': %s' "$detail" >&2
    fi
    printf '\n' >&2
    return 1
  fi
}

upgrade_backup_schedule_cookies=$(mktemp)
upgrade_backup_schedule_api() {
  local method=$1 path=$2 body=${3:-} csrf
  local -a data=()
  csrf=$(awk '$6 == "stepanel_csrf" {print $7}' "$upgrade_backup_schedule_cookies")
  [[ -z $body ]] || data=(-H 'Content-Type: application/json' --data "$body")
  curl --fail --silent --show-error --max-time 30 -X "$method" -b "$upgrade_backup_schedule_cookies" \
    -H "X-CSRF-Token: $csrf" "${data[@]}" "http://127.0.0.1:8090$path"
}
assert_legacy_backup_schedule() {
  local response
  if ! response=$(upgrade_backup_schedule_api GET /api/backup-schedules); then
    # A release transition may invalidate the cookie. Reauthentication with
    # the existing administrator credentials remains part of the proof.
    admin_login_jar "$upgrade_backup_schedule_cookies"
    response=$(upgrade_backup_schedule_api GET /api/backup-schedules) || {
      echo 'could not read the customer backup schedule after the release transition' >&2
      return 1
    }
  fi
  python3 - "$legacy_site" "$response" <<'PY'
import json
import sys

site = sys.argv[1]
payload = json.loads(sys.argv[2])
schedule = next((item for item in payload.get("schedules", []) if item.get("site") == site), None)
if schedule is None:
    raise SystemExit(f"customer backup schedule for {site} was lost")
if (schedule.get("interval_minutes"), schedule.get("keep_last"), schedule.get("include_databases"), schedule.get("enabled")) != (1440, 11, False, True):
    raise SystemExit(f"customer backup schedule for {site} changed: {schedule}")
PY
}
exercise_scheduled_backup_after_upgrade() {
  local response state deadline schedule_wait next_run_epoch wait_seconds operation_key artifact expected_sha256 job_id
  if ! response=$(upgrade_backup_schedule_api PUT /api/backup-schedules \
      "{\"site\":\"$legacy_site\",\"interval_minutes\":5,\"keep_last\":11,\"include_databases\":false}"); then
    echo 'could not arm a post-upgrade scheduled backup' >&2
    return 1
  fi
  if ! schedule_wait=$(python3 - "$response" <<'PY'
import calendar
import datetime
import json
import re
import sys
import time

schedule = json.loads(sys.argv[1])
next_run = schedule.get("next_run")
if not isinstance(next_run, str):
    raise SystemExit("backup schedule response omitted next_run")
match = re.fullmatch(r"(.*?)(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})", next_run)
if not match:
    raise SystemExit("backup schedule response contained an invalid next_run")
whole, fraction, zone = match.groups()
parsed = datetime.datetime.fromisoformat(whole + ("+00:00" if zone == "Z" else zone))
due = calendar.timegm(parsed.utctimetuple())
scheduled_ns = due * 1_000_000_000 + int((fraction or "").ljust(9, "0") or "0")
operation_key = f"schedule:{schedule.get('site')}:{scheduled_ns}"
# The scheduler polls once a minute. Allow that tick and then give the actual
# backup a separate bounded 450-second completion window.
wait_seconds = max(0, due - int(time.time())) + 60 + 450
print(due, wait_seconds, operation_key)
PY
  ); then
    echo 'could not determine the scheduled backup due time' >&2
    return 1
  fi
  read -r next_run_epoch wait_seconds operation_key <<<"$schedule_wait"
  [[ $next_run_epoch =~ ^[0-9]+$ && $wait_seconds =~ ^[0-9]+$ &&
     $operation_key == "schedule:$legacy_site:"* ]] || {
    echo "invalid scheduled backup wait values: $schedule_wait" >&2
    return 1
  }
  deadline=$((SECONDS + wait_seconds))
  while (( SECONDS < deadline )); do
    response=$(upgrade_backup_schedule_api GET /api/jobs)
    state=$(python3 - "$legacy_site" "$operation_key" "$response" <<'PY'
import json
import sys

site = sys.argv[1]
operation_key = sys.argv[2]
payload = json.loads(sys.argv[3])
job = next((job for job in payload.get("jobs", [])
            if job.get("kind") == "site.backup" and job.get("user") == site
            and job.get("operation_key") == operation_key), None)
if job is None:
    print("pending")
elif job.get("state") == "completed":
    # /api/jobs intentionally returns summaries without completed output.
    # Fetch the matching job's detail record below before validating artifacts.
    print("completed\t" + job["id"])
elif job.get("state") in {"failed", "dead-letter", "cancelled"}:
    failed = job
    print(f"failed: {failed.get('state')} {failed.get('error', '')}")
else:
    print("pending")
PY
)
    case $state in
      completed$'\t'*)
        IFS=$'\t' read -r _ job_id <<<"$state"
        response=$(upgrade_backup_schedule_api GET "/api/jobs/$job_id") || {
          echo "completed scheduled backup job $job_id has no readable detail record" >&2
          return 1
        }
        state=$(python3 - "$job_id" "$operation_key" "$response" <<'PY'
import json
import sys

job_id, operation_key, payload = sys.argv[1:]
job = json.loads(payload)
if job.get("id") != job_id or job.get("kind") != "site.backup" or job.get("operation_key") != operation_key:
    print("failed: scheduled backup detail does not match the expected operation")
elif job.get("state") != "completed":
    print(f"failed: scheduled backup detail changed state to {job.get('state', 'unknown')}")
else:
    backup = job.get("backup")
    if not isinstance(backup, dict) or not backup.get("path") or not backup.get("archive_sha256"):
        print("failed: completed scheduled job has no durable backup artifact result")
    else:
        print("completed\t" + backup["path"] + "\t" + backup["archive_sha256"])
PY
)
        case $state in
          completed$'\t'*) IFS=$'\t' read -r _ artifact expected_sha256 <<<"$state"; break ;;
          failed:*) echo "post-upgrade scheduled backup $state" >&2; return 1 ;;
          *) echo "invalid scheduled backup detail response: $state" >&2; return 1 ;;
        esac
        ;;
      failed:*) echo "post-upgrade scheduled backup $state" >&2; return 1 ;;
    esac
    sleep 10
  done
  [[ $state == completed$'\t'* && -n ${artifact:-} && -n ${expected_sha256:-} ]] || {
    echo 'post-upgrade scheduled backup timed out; persisted schedule state follows' >&2
    if response=$(upgrade_backup_schedule_api GET /api/backup-schedules); then
      python3 - "$legacy_site" "$response" <<'PY' >&2
import json
import sys

site = sys.argv[1]
payload = json.loads(sys.argv[2])
for schedule in payload.get("schedules", []):
    if schedule.get("site") == site:
        print(json.dumps({key: schedule.get(key) for key in (
            "site", "enabled", "interval_minutes", "next_run", "last_run",
            "keep_last", "include_databases",
        )}, sort_keys=True))
        break
else:
    print(f"no persisted schedule found for {site}")
PY
    else
      echo 'could not read persisted schedule state at timeout' >&2
    fi
    echo 'matching durable backup jobs follow' >&2
    if response=$(upgrade_backup_schedule_api GET /api/jobs); then
      python3 - "$legacy_site" "$operation_key" "$response" <<'PY' >&2
import json
import sys

site = sys.argv[1]
operation_key = sys.argv[2]
payload = json.loads(sys.argv[3])
matches = [
    {key: job.get(key) for key in (
        "id", "kind", "user", "operation_key", "state", "created_at",
        "started_at", "updated_at", "error", "backup",
    )}
    for job in payload.get("jobs", [])
    if job.get("kind") == "site.backup" and job.get("user") == site
    and job.get("operation_key") == operation_key
]
for job in matches:
    error = job.get("error")
    if isinstance(error, str) and len(error) > 400:
        job["error"] = error[:400] + "..."
print(json.dumps(matches, sort_keys=True))
PY
    else
      echo 'could not read durable job state at timeout' >&2
    fi
    echo "the post-upgrade scheduled backup did not complete within its due-time and 450-second execution window (next_run_epoch=$next_run_epoch, operation_key=$operation_key)" >&2
    return 1
  }
  response=$(upgrade_backup_schedule_api GET "/api/backups?site=$legacy_site&limit=500") || {
    echo 'scheduled backup job completed, but its backup artifact could not be listed' >&2
    return 1
  }
  python3 - "$artifact" "$expected_sha256" "$response" <<'PY' || return 1
import json
import sys

artifact, expected_sha256, response = sys.argv[1:]
payload = json.loads(response)
match = next((backup for backup in payload.get("backups", [])
              if backup.get("path") == artifact), None)
if match is None:
    raise SystemExit("completed scheduled job artifact is absent from the durable backup inventory")
if match.get("archive_sha256") != expected_sha256:
    raise SystemExit("scheduled job artifact digest differs from the durable backup inventory")
PY
  upgrade_backup_schedule_api PUT /api/backup-schedules \
    "{\"site\":\"$legacy_site\",\"interval_minutes\":1440,\"keep_last\":11,\"include_databases\":false}" >/dev/null
  assert_legacy_backup_schedule
  echo 'post-upgrade scheduled backup completed and the customer daily schedule was restored'
}
wait_ready() {
  local label=$1
  for _ in {1..30}; do
    curl --fail --silent --max-time 2 http://127.0.0.1:8090/readyz >/dev/null && return 0
    sleep 1
  done
  echo "$label did not become ready" >&2
  curl --silent --show-error --max-time 5 http://127.0.0.1:8090/readyz >&2 || true
  return 1
}
# A previous release can leave a disabled candidate unit file behind after a
# documented downgrade. systemctl cat reports that stale file as present, but
# it does not mean the historical release owns or supports the worker. The
# release tree is the authoritative capability record for these N-1 fixtures.
legacy_release_has_worker() {
  [[ -f $previous_root/deploy/stepanel-worker.service && ! -L $previous_root/deploy/stepanel-worker.service ]]
}
# v0.6/v0.7 launch a separate worker that shares SQLite and the audit log with
# the control plane. Bring the control plane to readiness before starting the
# worker so this compatibility fixture does not create concurrent legacy
# startup writes while verifying the versioned jobs.json format.
start_legacy_services_serially() {
  local label=$1
  systemctl start stepanel.service || return 1
  wait_ready "$label (control plane)" || return 1
  if legacy_release_has_worker; then
    systemctl start stepanel-worker.service || return 1
    systemctl is-active --quiet stepanel-worker.service || {
      echo "$label: historical worker did not remain active after startup" >&2
      journalctl -u stepanel-worker.service -n 40 --no-pager >&2 || true
      return 1
    }
    wait_ready "$label (worker)" || return 1
  fi
}
restart_legacy_services_serially() {
  local label=$1
  if legacy_release_has_worker; then
    systemctl stop stepanel-worker.service || return 1
  fi
  systemctl restart stepanel.service || return 1
  wait_ready "$label (control plane)" || return 1
  if legacy_release_has_worker; then
    systemctl start stepanel-worker.service || return 1
    systemctl is-active --quiet stepanel-worker.service || {
      echo "$label: historical worker did not remain active after restart" >&2
      journalctl -u stepanel-worker.service -n 40 --no-pager >&2 || true
      return 1
    }
    wait_ready "$label (worker)" || return 1
  fi
}

if (( ! resume )); then
# Test-only OpenSSH packages provide an isolated server/client for proving
# the historical customer's SFTP key still works after upgrade and rollback.
if command -v apt-get >/dev/null 2>&1; then
  export DEBIAN_FRONTEND=noninteractive
  # GitHub-hosted systemd containers can transiently receive mirror/proxy
  # errors (for example HTTP 520) before the upgrade exercise starts. Let
  # apt retry individual index and package downloads rather than recording
  # an infrastructure outage as a product failure.
  apt-get -o APT::Update::Error-Mode=any -o Acquire::Retries=3 update
  apt-get -o Acquire::Retries=3 install -y rclone openssh-client openssh-server
  systemctl start ssh 2>/dev/null || systemctl start sshd
else
  dnf install -y epel-release
  dnf install -y rclone openssh-clients openssh-server
  systemctl start sshd
fi

cd "$previous_root"
# Older installers ignore arguments; current ones require the explicit lab opt-in.
./install.sh --unsafe-lab
systemctl is-active --quiet stepanel.service
# The disposable offsite target is a configured rclone local remote. Without
# this file, rclone interprets `local:/path` as an unknown remote and the
# recovery smoke would fail before testing backup durability.
install -d -m 0755 -o root -g root /etc/stepanel
printf '[local]\ntype = local\n' > /etc/stepanel/rclone.conf
chown root:root /etc/stepanel/rclone.conf
chmod 0644 /etc/stepanel/rclone.conf
fi
# A verification-stage interruption happens after rclone credentials move.
# Do not keep exporting the deleted legacy input over the installed setting.
upgrade_rclone_source() {
  local legacy=${1:-/etc/stepanel/rclone.conf}
  local managed=${2:-/var/lib/ste-panel/credentials/rclone/rclone.conf}
  if [[ -f $managed && ! -L $managed ]]; then printf '%s\n' "$managed"
  elif [[ -f $legacy && ! -L $legacy ]]; then printf '%s\n' "$legacy"
  else echo 'upgrade rclone credential source is missing or unsafe' >&2; return 1
  fi
}
RCLONE_CONFIG=$(upgrade_rclone_source /etc/stepanel/rclone.conf /var/lib/ste-panel/credentials/rclone/rclone.conf) || exit 1
export RCLONE_CONFIG
if (( ! resume )); then
# Avoid taking the running daemon's process lock just to verify the immutable
# previous-release build identity; the release version is compiled into the executable.
grep -aFq "$previous_version" /opt/stepanel/stepanel || { echo "installed binary is not release $previous_version" >&2; exit 1; }
curl --fail --silent --max-time 5 http://127.0.0.1:8090/readyz >/dev/null

# Prove the previous release's audit chain before the candidate installer touches the
# service. If the candidate later reports a signature failure, this separates
# an incompatible legacy state from state mutation during the upgrade. v0.6.0
# and v0.7.0 serialize audit writes only within one process, so stop both legacy
# writers before taking this verification snapshot.
legacy_audit_services=(stepanel.service)
if legacy_release_has_worker; then
  legacy_audit_services+=(stepanel-worker.service)
fi
legacy_audit=/var/lib/ste-panel/audit.jsonl
systemctl stop "${legacy_audit_services[@]}"
# The candidate verifier is authoritative for upgrade admission: historical
# releases may not understand later audit-chain compatibility metadata. Never
# proceed unless the current verifier validates the complete persisted chain.
if ! "$candidate_root/stepanel" verify-audit "$legacy_audit"; then
  echo 'The candidate release cannot verify the pre-upgrade audit chain; refusing to run the upgrade fixture.' >&2
  echo 'Non-secret audit file metadata and fingerprints:' >&2
  stat -c '%n mode=%a uid=%u gid=%g size=%s' \
    "$legacy_audit" /etc/stepanel-audit.key /var/lib/ste-panel/audit.jsonl.state 2>&1 >&2 || true
  sha256sum -- "$legacy_audit" /etc/stepanel-audit.key \
    /var/lib/ste-panel/audit.jsonl.state 2>&1 >&2 || true
  start_legacy_services_serially "release $previous_version recovery after audit verification" || \
    echo 'Could not restart historical StePanel services after audit verification failed.' >&2
  exit 1
fi
if ! "$previous_root/stepanel" verify-audit "$legacy_audit"; then
  echo 'Historical release verifier rejected the chain; the candidate verifier validated it and upgrade testing will continue.' >&2
fi
start_legacy_services_serially "release $previous_version after pre-upgrade audit verification"

# Exercise the previous release's state path with the versioned object format
# actually written by v0.6.0 and v0.7.0. An empty top-level array is accepted
# by newer candidates as a much older legacy format, but those historical
# binaries reject it when rollback restarts them; using it here made an
# interruption test fail on its synthetic fixture before it could test the
# candidate's rollback. The candidate's empty-array migration remains covered
# independently by TestOpenJobsImportsEmptyLegacyArray.
install -d -m 0750 -o stepanel -g stepanel /var/lib/ste-panel
printf '%s\n' '{"version":1,"jobs":[]}' > /var/lib/ste-panel/jobs.json
chown stepanel:stepanel /var/lib/ste-panel/jobs.json
chmod 0600 /var/lib/ste-panel/jobs.json
if ! restart_legacy_services_serially "release $previous_version with versioned durable job state"; then
  echo "historical release $previous_version could not restart with its versioned job-state fixture" >&2
  journalctl -u stepanel.service -u stepanel-worker.service -n 80 --no-pager >&2 || true
  exit 1
fi
fi

# Upgrade a host containing actual customer-like data, not only an empty
# control plane. The legacy layout is intentionally retained across the N-1
# upgrade and documented downgrade.
legacy_site=upgrade-customer
legacy_site_root="/var/www/sites/$legacy_site/public"
legacy_site_marker=customer-content-survives-upgrade-and-rollback
legacy_domain=upgrade.example.localhost
legacy_db=stepanel_upgrade_customer
if (( ! resume )); then
# Create a site with the release's real identity/PHP helper, then publish its
# route through the release API. A bare directory misses the route state and
# web-server configuration that a customer upgrade must preserve.
legacy_site_user=$(/usr/local/sbin/stepanel-sitectl prepare "$legacy_site")
[[ $legacy_site_user =~ ^sp-[a-z0-9-]+$ ]] || { echo 'previous release did not create an isolated site identity' >&2; exit 1; }
install -d -m 0755 "$legacy_site_root"
printf '%s\n' "$legacy_site_marker" > "$legacy_site_root/index.html"
/usr/local/sbin/stepanel-sitectl seal "$legacy_site"
cat > /tmp/stepanel-upgrade-database-check.php <<'PHP'
<?php
$db = @new mysqli('localhost', 'stepanel_upgrade_site', 'ci-upgrade-site-db-password', 'stepanel_upgrade_customer');
if ($db->connect_errno) {
    http_response_code(500);
    exit('database connection failed');
}
$result = $db->query('SELECT value FROM recovery_fixture LIMIT 1');
$row = $result ? $result->fetch_assoc() : null;
if (!$row) {
    http_response_code(500);
    exit('database query failed');
}
echo $row['value'];
PHP
install -m 0644 -o "$legacy_site_user" -g "$(id -gn "$legacy_site_user")" \
  /tmp/stepanel-upgrade-database-check.php "$legacy_site_root/database-check.php"
rm -f -- /tmp/stepanel-upgrade-database-check.php
# The v0.6/v0.7 systemd unit sets RestrictSUIDSGID=true, which prevents its
# unprivileged API process from invoking its allow-listed root helper through
# sudo on current systemd. Seed the historical route by calling that exact
# installed helper as the root smoke harness; this preserves the release's
# generated routing configuration without changing its service sandbox.
legacy_vhostctl=/usr/local/sbin/stepanel-vhostctl
[[ -f $legacy_vhostctl && ! -L $legacy_vhostctl && -x $legacy_vhostctl && $(stat -c '%u' -- "$legacy_vhostctl") == 0 ]] || {
  echo 'previous release route helper is missing or unsafe' >&2
  exit 1
}
"$legacy_vhostctl" apply "$legacy_site" "$legacy_domain"
mariadb --protocol=socket --user=root --batch --skip-column-names <<SQL
CREATE DATABASE $legacy_db;
CREATE TABLE $legacy_db.recovery_fixture (value VARCHAR(128) NOT NULL);
INSERT INTO $legacy_db.recovery_fixture VALUES ('customer-database-survives-upgrade-and-rollback');
DROP USER IF EXISTS 'stepanel_upgrade_site'@'localhost';
CREATE USER 'stepanel_upgrade_site'@'localhost' IDENTIFIED BY 'ci-upgrade-site-db-password';
GRANT SELECT ON $legacy_db.* TO 'stepanel_upgrade_site'@'localhost';
SQL
# Persist an actual customer schedule through the historical API before the
# candidate upgrade. The daily interval avoids racing the disposable smoke.
admin_login_jar "$upgrade_backup_schedule_cookies"
upgrade_backup_schedule_csrf=$(awk '$6 == "stepanel_csrf" {print $7}' "$upgrade_backup_schedule_cookies")
if ! schedule_response=$(curl --silent --show-error --max-time 30 -X PUT \
  -b "$upgrade_backup_schedule_cookies" -H "X-CSRF-Token: $upgrade_backup_schedule_csrf" \
  -H 'Content-Type: application/json' \
  --data "{\"site\":\"$legacy_site\",\"interval_minutes\":1440,\"keep_last\":11,\"include_databases\":false}" \
  -w '\n%{http_code}' http://127.0.0.1:8090/api/backup-schedules); then
  echo 'could not create the pre-upgrade customer backup schedule: request failed' >&2
  exit 1
fi
schedule_status=${schedule_response##*$'\n'}
schedule_body=${schedule_response%$'\n'*}
[[ $schedule_status == 200 ]] || {
  printf 'could not create the pre-upgrade customer backup schedule (HTTP %s): %s\n' \
    "$schedule_status" "$schedule_body" >&2
  exit 1
}
assert_legacy_backup_schedule
fi
assert_populated_upgrade_fixture() {
  [[ $(<"$legacy_site_root/index.html") == "$legacy_site_marker" ]] || {
    echo 'upgrade or rollback changed the existing customer site marker' >&2
    return 1
  }
  local database_value
  database_value=$(mariadb --protocol=socket --user=root --batch --skip-column-names \
    --execute "SELECT value FROM $legacy_db.recovery_fixture")
  [[ $database_value == customer-database-survives-upgrade-and-rollback ]] || {
    echo 'upgrade or rollback changed the existing customer database fixture' >&2
    return 1
  }
}
assert_served_upgrade_fixture() {
  local response database_response
  for _ in {1..15}; do
    if response=$(curl --fail --silent --show-error --max-time 5 -L -k --noproxy '*' \
      --resolve "$legacy_domain:80:127.0.0.1" --resolve "$legacy_domain:443:127.0.0.1" \
      "http://$legacy_domain/") && [[ $response == "$legacy_site_marker" ]]; then
      if database_response=$(curl --fail --silent --show-error --max-time 5 -L -k --noproxy '*' \
        --resolve "$legacy_domain:80:127.0.0.1" --resolve "$legacy_domain:443:127.0.0.1" \
        "http://$legacy_domain/database-check.php") &&
        [[ $database_response == customer-database-survives-upgrade-and-rollback ]]; then
        [[ $(stat -c %U "$legacy_site_root/database-check.php") == "$legacy_site_user" ]] || {
          echo 'PHP database fixture lost its isolated site ownership' >&2
          return 1
        }
        return 0
      fi
    fi
    sleep 1
  done
  echo "the installed $STEPANEL_WEBSERVER web server did not serve the static and restricted-database PHP fixtures for $legacy_domain after upgrade or rollback" >&2
  printf 'PHP response: %s\n' "${database_response:-unavailable}" >&2
  stat -c '%A %U:%G %n' "$legacy_site_root/index.html" \
    "$legacy_site_root/database-check.php" 2>&1 >&2 || true
  if [[ $STEPANEL_WEBSERVER == apache ]]; then
    echo '--- Apache upgrade fixture diagnostics ---' >&2
    apachectl -S >&2 || true
    find /etc/apache2/stepanel-sites /etc/httpd/conf.d/stepanel-sites \
      -maxdepth 1 -type f -name "*${legacy_site}*" -print -exec sed -n '1,180p' {} \; 2>/dev/null >&2 || true
    namei -l "$legacy_site_root/database-check.php" >&2 || true
    if command -v getfacl >/dev/null 2>&1; then
      getfacl -p /var /var/www /var/www/sites "$(dirname "$legacy_site_root")" \
        "$legacy_site_root" "$legacy_site_root/database-check.php" >&2 || true
    fi
    if command -v runuser >/dev/null 2>&1; then
      if runuser -u "$legacy_site_user" -- test -r "$legacy_site_root/database-check.php"; then
        echo "PHP fixture is readable by its PHP-FPM identity $legacy_site_user" >&2
      else
        echo "PHP fixture is not readable by its PHP-FPM identity $legacy_site_user" >&2
      fi
    fi
    tail -n 100 "/var/log/apache2/stepanel-${legacy_site}-error.log" \
      "/var/log/apache2/stepanel-${legacy_site}-access.log" \
      /var/log/apache2/error.log /var/log/php*-fpm.log 2>&1 >&2 || true
    curl --noproxy '*' -i -sS -v --max-time 10 \
      --resolve "$legacy_domain:80:127.0.0.1" \
      "http://$legacy_domain/database-check.php" >&2 || true
  fi
  if [[ $STEPANEL_WEBSERVER == caddy ]]; then
    local route_file="/etc/caddy/stepanel.d/site-${legacy_site}-${legacy_domain//./_}.caddy"
    echo '--- Caddy upgrade fixture diagnostics ---' >&2
    printf 'Caddyfile imports:\n' >&2
    grep -nE '^[[:space:]]*import ' /etc/caddy/Caddyfile >&2 || true
    if [[ -f $route_file && ! -L $route_file ]]; then
      sed -n '1,180p' "$route_file" >&2
    else
      echo "expected route is missing or unsafe: $route_file" >&2
    fi
    namei -l "$legacy_site_root" >&2 || true
    stat -c '%A %U:%G %n' "$legacy_site_root" "$legacy_site_root/index.html" \
      /var/www/.stepanel-caddy-views/"$legacy_site"/public 2>&1 >&2 || true
    caddy adapt --config /etc/caddy/Caddyfile --adapter caddyfile --pretty >&2 || true
    curl --noproxy '*' -k -i -sS -v --max-time 10 --resolve "$legacy_domain:443:127.0.0.1" \
      "https://$legacy_domain/database-check.php" >&2 || true
  fi
  return 1
}
assert_isolated_site_parent() {
  local site_root_mode
  site_root_mode=$(stat -c '%a' -- /var/www/sites)
  [[ $site_root_mode == 2711 ]] || {
    echo "shared site root mode is $site_root_mode; isolated PHP-FPM accounts require execute-only mode 2711" >&2
    return 1
  }
  runuser -u "$legacy_site_user" -- test -x /var/www/sites || {
    echo "isolated site account $legacy_site_user cannot traverse /var/www/sites" >&2
    return 1
  }
  runuser -u "$legacy_site_user" -- test -r "$legacy_site_root/database-check.php" || {
    echo "PHP-FPM account $legacy_site_user cannot read its own historical PHP fixture" >&2
    return 1
  }
}
stage_legacy_php_pool_flags() {
  local pool found=0
  for pool in /etc/php/*/fpm/pool.d/stepanel-"$legacy_site".conf /etc/php-fpm.d/stepanel-"$legacy_site".conf; do
    [[ -f $pool && ! -L $pool ]] || continue
    grep -Fxq '; Managed by StePanel. Manual changes will be replaced.' "$pool" || continue
    grep -Eq '^php_admin_flag\[(display_errors|opcache\.enable)\][[:space:]]*=[[:space:]]*(on|off)[[:space:]]*$' "$pool" || continue
    sed -E -i \
      -e 's/^(php_admin_flag\[display_errors\][[:space:]]*=[[:space:]]*)off$/\10/' \
      -e 's/^(php_admin_flag\[display_errors\][[:space:]]*=[[:space:]]*)on$/\11/' \
      -e 's/^(php_admin_flag\[opcache\.enable\][[:space:]]*=[[:space:]]*)off$/\10/' \
      -e 's/^(php_admin_flag\[opcache\.enable\][[:space:]]*=[[:space:]]*)on$/\11/' \
      -- "$pool"
    if ! grep -Eq '^php_admin_flag\[display_errors\][[:space:]]*=[[:space:]]*0$' "$pool" ||
      ! grep -Eq '^php_admin_flag\[opcache\.enable\][[:space:]]*=[[:space:]]*1$' "$pool"; then
      echo "could not stage the exact v0.7.0 PHP-FPM boolean values in $pool" >&2
      return 1
    fi
    found=1
  done
  if [[ $STEPANEL_PREVIOUS_VERSION == 0.7.0 && $found != 1 ]]; then
    echo 'v0.7.0 did not create the expected managed PHP-FPM boolean settings' >&2
    return 1
  fi
  (( ! found )) || echo 'staged historical numeric PHP-FPM flags for candidate upgrade migration'
}
assert_legacy_php_pool_settings_migrated() {
  local pool
  local -a pools=()
  for pool in /etc/php/*/fpm/pool.d/stepanel-"$legacy_site".conf /etc/php-fpm.d/stepanel-"$legacy_site".conf; do
    [[ -e $pool || -L $pool ]] || continue
    pools+=("$pool")
  done
  upgrade_assert_legacy_php_pool_settings_migrated \
    "$legacy_site" "$STEPANEL_PREVIOUS_VERSION" "${pools[@]}"
}
if (( ! resume )); then
  # A historical pool may use flags rejected by the host's current PHP-FPM,
  # and an old Caddy sandbox may not traverse its direct tenant-storage root.
  # Verify customer data before migration; require static and DB-backed PHP
  # requests immediately after the candidate repairs those legacy configs.
  assert_populated_upgrade_fixture
  stage_legacy_php_pool_flags
fi

web_service=apache2
[[ $STEPANEL_WEBSERVER != caddy ]] || web_service=caddy
[[ $STEPANEL_WEBSERVER != openlitespeed ]] || web_service=lsws
if (( resume )); then
  # shellcheck disable=SC1090
  . "$smoke_state"
else
  web_active_before_candidate=$(systemctl is-active "$web_service")
  web_enabled_before_candidate=$(systemctl is-enabled "$web_service")
  legacy_control_plane_db=/var/lib/ste-panel/stepanel-control.db
  legacy_control_plane_db_existed=0
  [[ -f $legacy_control_plane_db && ! -L $legacy_control_plane_db ]] && legacy_control_plane_db_existed=1
  printf 'web_active_before_candidate=%q\nweb_enabled_before_candidate=%q\nlegacy_site_user=%q\nlegacy_control_plane_db_existed=%q\n' \
    "$web_active_before_candidate" "$web_enabled_before_candidate" "$legacy_site_user" \
    "$legacy_control_plane_db_existed" > "$smoke_state"
fi

# v0.7.0 introduced managed SFTP keys. Keep a test customer's key outside
# StePanel's managed trees so every upgrade, rollback, and guest-loss resume
# must preserve and continue accepting the same credential. v0.6.0 predates
# this capability and has no SFTP state to preserve.
if (( ! resume )); then legacy_sftp_enabled=0; fi
if [[ $previous_version == 0.7.0 ]]; then
  legacy_sftp_enabled=1
  if (( ! resume )); then
    legacy_sftp_user=$legacy_site_user
    legacy_sftp_key_dir=/var/lib/stepanel-upgrade-smoke-sftp
    legacy_sftp_key="$legacy_sftp_key_dir/customer"
    install -d -m 0700 -o root -g root "$legacy_sftp_key_dir"
    ssh-keygen -q -t ed25519 -N '' -f "$legacy_sftp_key"
    # v0.7.0 stages SFTP-only keys below the site's existing .ssh directory,
    # although its normal prepare path does not create that directory. Seed
    # the valid historical state for a site whose SFTP credentials existed.
    install -d -m 0700 -o "$legacy_sftp_user" -g "$legacy_sftp_user" \
      "/var/www/sites/$legacy_site/.ssh"
    cat "$legacy_sftp_key.pub" | /usr/local/sbin/stepanel-sitectl access "$legacy_site" 1 0
    # v0.7.0 writes the key policy but leaves the system account locked.
    # Model a previously working key-only account whose password was unlocked
    # administratively, using an unknown hash so the fixture creates no usable
    # password credential of its own.
    legacy_sftp_random_password=$(openssl rand -base64 48)
    legacy_sftp_password_hash=$(openssl passwd -6 -stdin <<< "$legacy_sftp_random_password")
    unset legacy_sftp_random_password
    usermod --password "$legacy_sftp_password_hash" "$legacy_sftp_user"
    legacy_sftp_key_fingerprint=$(ssh-keygen -lf "$legacy_sftp_key.pub" | awk '{print $2}')
    [[ $legacy_sftp_key_fingerprint =~ ^SHA256:[A-Za-z0-9+/]+$ ]] || {
      echo 'could not record the historical SFTP client-key fingerprint' >&2
      exit 1
    }
    printf 'legacy_sftp_enabled=%q\nlegacy_sftp_user=%q\nlegacy_sftp_key=%q\nlegacy_sftp_key_fingerprint=%q\n' \
      "$legacy_sftp_enabled" "$legacy_sftp_user" "$legacy_sftp_key" \
      "$legacy_sftp_key_fingerprint" >> "$smoke_state"
  elif [[ ${legacy_sftp_enabled:-0} != 1 || -z ${legacy_sftp_user:-} ||
          -z ${legacy_sftp_key:-} || -z ${legacy_sftp_key_fingerprint:-} ]]; then
    echo 'resumed v0.7.0 upgrade is missing its SFTP continuity fixture state' >&2
    exit 1
  fi
fi

assert_legacy_sftp_continuity() {
  [[ ${legacy_sftp_enabled:-0} == 1 ]] || return 0
  [[ $legacy_sftp_user == "$legacy_site_user" ]] || {
    echo 'the SFTP credential no longer belongs to the historical site identity' >&2
    return 1
  }
  bash "$(dirname -- "${BASH_SOURCE[0]}")/upgrade-sftp-continuity-smoke.sh" \
    "$legacy_sftp_user" "$legacy_sftp_key" "$legacy_sftp_key_fingerprint"
}
assert_legacy_sftp_key_preserved() {
  [[ ${legacy_sftp_enabled:-0} == 1 ]] || return 0
  local authorized_keys="/etc/stepanel/ssh/authorized_keys/$legacy_sftp_user"
  [[ $legacy_sftp_user == "$legacy_site_user" && -f $authorized_keys && ! -L $authorized_keys ]] || {
    echo 'the historical SFTP key file is missing or unsafe before upgrade' >&2
    return 1
  }
  local key_fingerprints
  key_fingerprints=$(ssh-keygen -lf "$authorized_keys" | awk '{print $2}') || {
    echo 'could not inspect the historical SFTP key before upgrade' >&2
    return 1
  }
  grep -Fxq -- "$legacy_sftp_key_fingerprint" <<< "$key_fingerprints" || {
    echo 'the historical SFTP key does not match the recorded customer credential' >&2
    return 1
  }
}
# v0.7.0 created its AuthorizedKeysFile directory as 0700, so sshd cannot
# authenticate against that historical state until the candidate migrates
# its permissions. Prove the existing credential before upgrade, then test
# real SFTP authentication after each migration/rollback checkpoint.
assert_legacy_sftp_key_preserved

# Operators configure these runtime values in /etc/ste-panel.env. The
# candidate installer must preserve them while regenerating installer-owned
# settings. Use non-secret values with no external side effects in this lab.
if (( ! resume )); then
  printf '%s\n' 'STEPANEL_GIT_ALLOWED_HOSTS="git.example.test,code.example.test"' >> /etc/ste-panel.env
  printf '%s\n' 'STEPANEL_HSTS_PRELOAD="0"' >> /etc/ste-panel.env
  chmod 0600 /etc/ste-panel.env
fi

# interrupt_candidate_install PHASE starts the candidate installer in its own
# process group and kills the whole group once its journal records PHASE.
interrupt_candidate_install() {
  local phase=$1 marker journal='' candidate pid pgid log=/tmp/stepanel-interrupted-install.log
  marker=$(mktemp)
  (cd "$candidate_root" && exec setsid ./install.sh --unsafe-lab) >"$log" 2>&1 &
  pid=$!
  # Package installation can take minutes; the phase itself may be short,
  # so poll finely. Inspect every journal created or updated by this attempt:
  # selecting the first newer journal once can pin the watcher to a stale run
  # and miss the candidate's actual phase record.
  for _ in {1..12000}; do
    for candidate in /var/lib/stepanel/install-journal/*.tsv; do
      [[ -f $candidate && ! -L $candidate && $candidate -nt $marker ]] || continue
      if grep -q $'\t'"$phase"$'\tstarted\t' "$candidate"; then
        journal=$candidate
        break 2
      fi
    done
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "candidate installer exited before reaching phase $phase" >&2
      tail -n 40 "$log" >&2 || true
      return 1
    fi
    sleep 0.1
  done
  if [[ -z $journal ]]; then
    echo "candidate installer never reached phase $phase" >&2
    tail -n 80 "$log" >&2 || true
    for candidate in /var/lib/stepanel/install-journal/*.tsv; do
      [[ -f $candidate && ! -L $candidate && $candidate -nt $marker ]] || continue
      echo "--- latest installer journal: $candidate ---" >&2
      tail -n 30 "$candidate" >&2 || true
    done
    namei -l -- /opt/stepanel/stepanel >&2 || true
    stat -c '%n mode=%a uid=%u gid=%g' /opt/stepanel /opt/stepanel/stepanel >&2 || true
    return 1
  fi
  pgid=$(ps -o pgid= -p "$pid" | tr -d ' ')
  [[ $pgid =~ ^[0-9]+$ && $pgid != 1 ]] || { echo "could not find the installer process group" >&2; return 1; }
  kill -KILL -- "-$pgid"
  wait "$pid" 2>/dev/null || true
  rm -f -- "$marker"
  # A kill that landed after the commit record would not test an interrupted
  # upgrade.
  if grep -q $'\tcommit\t' "$journal"; then
    echo "installer committed before it was killed; the interruption was not exercised" >&2
    return 1
  fi
  interrupted_journal=$journal
  echo "candidate installer killed at phase $phase; journal $journal:"
  cut -f2-4 "$journal"
}

if [[ -n $interrupt_at ]]; then
  interrupt_candidate_install "$interrupt_at"
fi

if [[ -n $guest_loss_at ]]; then
  marker=$(mktemp)
  journal=''
  (cd "$candidate_root" && exec setsid nohup ./install.sh --unsafe-lab) >/var/log/stepanel-guest-loss-install.log 2>&1 </dev/null &
  installer=$!
  for _ in {1..12000}; do
    [[ -n $journal ]] || journal=$(find /var/lib/stepanel/install-journal -maxdepth 1 -name '*.tsv' -newer "$marker" -print -quit 2>/dev/null || true)
    if [[ -n $journal ]] && grep -q $'\t'"$guest_loss_at"$'\tstarted\t' "$journal"; then break; fi
    kill -0 "$installer" 2>/dev/null || { echo "candidate installer exited before reaching phase $guest_loss_at" >&2; tail -n 40 /var/log/stepanel-guest-loss-install.log >&2 || true; exit 1; }
    sleep 0.1
  done
  [[ -n $journal ]] && grep -q $'\t'"$guest_loss_at"$'\tstarted\t' "$journal" || { echo "candidate installer never reached phase $guest_loss_at" >&2; exit 1; }
  ! grep -q $'\tcommit\t' "$journal" || { echo 'installer committed before the guest loss point' >&2; exit 1; }
  printf 'interrupted_journal=%q\n' "$journal" >> "$smoke_state"
  # The host kills the entire guest as soon as the ready marker appears. Make
  # the path needed to resume recovery durable before advertising that point;
  # otherwise a power loss can preserve the install journal but lose this
  # test harness's final append.
  sync -- "$smoke_state" /var/lib
  printf '%s\n' "$guest_loss_at" > /run/stepanel-upgrade-guest-loss-ready
  echo "candidate installer is in phase $guest_loss_at (journal $journal); ready for guest loss"
  exit 0
fi

if (( resume )); then
  echo "resuming after guest loss; the interrupted installer journal ${interrupted_journal:-was not recorded}:"
  if [[ -n ${interrupted_journal:-} && -f $interrupted_journal ]]; then
    cut -f2-4 "$interrupted_journal"
    ! grep -q $'\tcommit\t' "$interrupted_journal" || { echo 'the interrupted installer journal records a commit; the guest loss did not interrupt the upgrade' >&2; exit 1; }
  else
    echo '  (journal not on disk after the guest loss)'
    echo 'Installer journal storage after reboot:' >&2
    ls -ld /var/lib /var/lib/stepanel /var/lib/stepanel/install-journal 2>&1 || true
    if [[ -n ${interrupted_journal:-} ]]; then
      printf 'expected_journal=%s\n' "$interrupted_journal" >&2
      stat -- "$interrupted_journal" >&2 || true
    fi
    find /var/lib/stepanel/install-journal -maxdepth 1 -type f -name '*.tsv' \
      -printf '%f %s bytes %TY-%Tm-%TdT%TH:%TM:%TS\n' 2>&1 | sort >&2 || true
    if [[ -f /var/lib/stepanel/installation-state.json && ! -L /var/lib/stepanel/installation-state.json ]]; then
      python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print("derived_state=" + json.dumps({k:d.get(k) for k in ("state","current_phase","source_journal")},sort_keys=True))' \
        /var/lib/stepanel/installation-state.json >&2 || true
    fi
  fi
  # The previous or partly upgraded panel may or may not be running; the
  # rerun below must converge either way.
  systemctl --no-pager --plain list-units 'stepanel*' || true
fi

# A hard kill requires the documented operator-reviewed recovery flow.
# First prove that the guard refuses a plain retry, then verify the seeded
# customer data and control-plane integrity before acknowledging this exact
# deliberately interrupted transaction. Never acknowledge an unknown journal.
if [[ -n $interrupt_at ]] || (( resume )); then
  [[ -n ${interrupted_journal:-} && -f $interrupted_journal && ! -L $interrupted_journal ]] || { echo 'missing interrupted journal; operator investigation required' >&2; exit 1; }
  ! grep -q $'\tcommit\tcomplete\t' "$interrupted_journal" || { echo 'cannot recover a committed interruption fixture' >&2; exit 1; }
  if (cd "$candidate_root" && ./install.sh --unsafe-lab --dry-run) > /tmp/stepanel-interruption-refusal.log 2>&1; then
    echo 'unreviewed interrupted transaction was incorrectly accepted' >&2; exit 1
  fi
  if ! grep -Fq 'Installation state is ambiguous' /tmp/stepanel-interruption-refusal.log; then
    echo 'installer did not refuse the retry as an ambiguous interrupted transaction' >&2
    echo 'leftover classifier output:' >&2
    STEPANEL_INSTALL_JOURNAL_DIR=/var/lib/stepanel/install-journal \
      STEPANEL_INSTALL_ENV_FILE=/etc/ste-panel.env \
      bash "$candidate_root/deploy/lib/install-leftovers.sh" >&2 || true
    echo 'installer journals:' >&2
    find /var/lib/stepanel/install-journal -maxdepth 1 -type f -name '*.tsv' \
      -printf '%f %TY-%Tm-%TdT%TH:%TM:%TS\n' 2>&1 | sort >&2 || true
    cat /tmp/stepanel-interruption-refusal.log >&2
    exit 1
  fi
  echo 'Verifying the existing customer site and database after interruption.'
  if ! assert_populated_upgrade_fixture; then
    echo 'Customer data verification failed before recovery acknowledgement.' >&2
    exit 1
  fi
  echo 'Verifying the pre-upgrade control-plane database when one existed.'
  if ! upgrade_verify_interrupted_control_plane \
    /var/lib/ste-panel/stepanel-control.db \
    "${legacy_control_plane_db_existed:-0}" \
    "$candidate_root/stepanel"; then
    echo 'Control-plane verification failed before recovery acknowledgement.' >&2
    exit 1
  fi
  echo 'Acknowledging the explicitly reviewed interrupted installer journal.'
  if ! printf 'ACKNOWLEDGE %s\ny\n' "$(basename -- "$interrupted_journal")" | \
      "$candidate_root/stepanelctl" install acknowledge-recovery; then
    echo 'Installer recovery acknowledgement failed.' >&2
    exit 1
  fi
  grep -q $'\trecovery\tacknowledged\t' "$interrupted_journal" || { echo 'recovery review was not recorded' >&2; exit 1; }
fi

RCLONE_CONFIG=$(upgrade_rclone_source /etc/stepanel/rclone.conf /var/lib/ste-panel/credentials/rclone/rclone.conf) || exit 1
export RCLONE_CONFIG
cd "$candidate_root"
if ! ./install.sh --unsafe-lab; then
  # Key names only: the environment holds the session, audit and account
  # keys, which must never reach CI logs.
  echo 'candidate installer failed; runtime environment keys (values withheld):' >&2
  sed -n -e 's/^\([A-Z_][A-Z0-9_]*\)=$/  \1 empty/p' -e 's/^\([A-Z_][A-Z0-9_]*\)=.\{1,\}/  \1 set/p' /etc/ste-panel.env >&2 || true
  systemctl show stepanel.service -p FragmentPath -p ExecStart -p EnvironmentFiles -p MainPID --no-pager >&2 || true
  echo 'candidate audit files:' >&2
  stat -c '%n mode=%a uid=%u gid=%g size=%s' /var/lib/ste-panel/audit.jsonl /var/lib/ste-panel/audit.jsonl.state /var/lib/ste-panel/audit.jsonl.lock 2>&1 || true
  sha256sum /var/lib/ste-panel/audit.jsonl /var/lib/ste-panel/audit.jsonl.state 2>&1 || true
  sed -n '1,3p' /var/lib/ste-panel/audit.jsonl.state 2>&1 || true
  echo 'candidate audit verification:' >&2
  "$candidate_root/stepanel" verify-audit /var/lib/ste-panel/audit.jsonl 2>&1 || true
  exit 1
fi
systemctl is-active --quiet stepanel.service stepanel-worker.service
curl --fail --silent --max-time 5 http://127.0.0.1:8090/readyz >/dev/null
# A resumed install must clear a drain persisted by the installer that lost
# power, even if the services were inactive when this installer started.
python3 - /var/lib/ste-panel/stepanel-control.db <<'PY'
import sqlite3
import sys

db = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
exists = db.execute(
    "SELECT 1 FROM sqlite_master WHERE type='table' AND name='upgrade_drain'"
).fetchone()
if exists and db.execute("SELECT 1 FROM upgrade_drain WHERE id=1").fetchone():
    raise SystemExit("successful installer left an upgrade drain active")
PY
assert_populated_upgrade_fixture
test -s /var/lib/ste-panel/stepanel-control.db
assert_served_upgrade_fixture
assert_legacy_sftp_continuity
assert_isolated_site_parent
assert_legacy_backup_schedule
assert_legacy_php_pool_settings_migrated
exercise_scheduled_backup_after_upgrade
grep -Fxq 'STEPANEL_GIT_ALLOWED_HOSTS="git.example.test,code.example.test"' /etc/ste-panel.env || {
  echo 'candidate upgrade dropped operator-managed Git host configuration' >&2
  exit 1
}
grep -Fxq 'STEPANEL_HSTS_PRELOAD="0"' /etc/ste-panel.env || {
  echo 'candidate upgrade dropped operator-managed HSTS configuration' >&2
  exit 1
}

# The installed service environment is root-owned. Load it for the CLI so the
# commands examine the production paths rather than development defaults.
set -a
# shellcheck disable=SC1091
set +u
. /etc/ste-panel.env
set -u
set +a
/opt/stepanel/stepanel dr-check >/tmp/stepanel-upgrade-dr.json
/opt/stepanel/stepanel backup-control-plane /tmp/stepanel-upgrade-control.db
/opt/stepanel/stepanel restore-control-plane /tmp/stepanel-upgrade-control.db --dry-run

# The upgrade drain must not cut off a running job. Hold a backup in the
# worker (lab pause injection), then reinstall the candidate with a short
# drain wait: the installer must refuse before stopping anything, leave the
# release serving and accepting changes, and the backup must still finish.
drain_cookies=$(mktemp)
drain_login() {
  admin_login_jar "$drain_cookies"
}
drain_api() {
  local method=$1 path=$2 body=${3:-} csrf
  local -a data=()
  csrf=$(awk '$6 == "stepanel_csrf" {print $7}' "$drain_cookies")
  [[ -z $body ]] || data=(-H 'Content-Type: application/json' --data "$body")
  curl --fail --silent --show-error --max-time 60 -X "$method" -b "$drain_cookies" -H "X-CSRF-Token: $csrf" \
    "${data[@]}" "http://127.0.0.1:8090$path"
}
drain_job_state() { drain_api GET "/api/jobs/$1" | python3 -c 'import json, sys; print(json.load(sys.stdin).get("state", ""))'; }
drain_dropin=/run/systemd/system/stepanel-worker.service.d/upgrade-drain-smoke.conf
drain_pause_dir=/var/lib/ste-panel/pause-markers
rm -rf -- "$drain_pause_dir"
install -d -m 0755 "$(dirname "$drain_dropin")"
printf '%s\n' '[Service]' 'Environment=STEPANEL_UNSAFE_LAB=1' 'Environment=STEPANEL_PAUSE_AT=backup:init' "Environment=STEPANEL_PAUSE_MARKER_DIR=$drain_pause_dir" > "$drain_dropin"
systemctl daemon-reload
systemctl restart stepanel-worker.service
wait_ready 'the candidate with a held worker'
drain_login
drain_job=$(drain_api POST /api/backups "{\"site\":\"$legacy_site\",\"include_databases\":false}" | python3 -c 'import json, sys; print(json.load(sys.stdin)["job_id"])')
for _ in $(seq 1 120); do [[ -f $drain_pause_dir/backup-init ]] && break; sleep 0.5; done
[[ -f $drain_pause_dir/backup-init ]] || { echo "backup $drain_job never reached its held point" >&2; exit 1; }
[[ $(drain_job_state "$drain_job") == running ]] || { echo "held backup $drain_job is not running" >&2; exit 1; }
binary_before_drain=$(sha256sum /opt/stepanel/stepanel)
worker_before_drain=$(systemctl show --property=MainPID --value stepanel-worker.service)
if (cd "$candidate_root" && STEPANEL_UPGRADE_DRAIN_SECONDS=20 ./install.sh --unsafe-lab) > /tmp/stepanel-drain-refusal.log 2>&1; then
  echo 'an upgrade started although a job was running past the drain wait' >&2
  exit 1
fi
grep -q 'still running after' /tmp/stepanel-drain-refusal.log || { echo 'the upgrade failed, but not by the drain:' >&2; tail -20 /tmp/stepanel-drain-refusal.log >&2; exit 1; }
systemctl is-active --quiet stepanel.service stepanel-worker.service || { echo 'a refused upgrade stopped StePanel' >&2; exit 1; }
[[ $(sha256sum /opt/stepanel/stepanel) == "$binary_before_drain" ]] || { echo 'a refused upgrade replaced the binary' >&2; exit 1; }
[[ $(drain_job_state "$drain_job") == running ]] || { echo "a refused upgrade disturbed backup $drain_job" >&2; exit 1; }
[[ $(systemctl show --property=MainPID --value stepanel-worker.service) == "$worker_before_drain" ]] || { echo 'a refused upgrade restarted the worker' >&2; exit 1; }
# The refused drain is cleared (the gate caches it for a second): the panel
# accepts changes again. The held backup keeps its site locked, so probe with
# a change for a site that does not exist: the drain gate would answer 503
# before the handler; once cleared, the handler rejects the site with 422.
sleep 2
drain_csrf=$(awk '$6 == "stepanel_csrf" {print $7}' "$drain_cookies")
drain_probe=$(curl --silent --show-error --max-time 30 -o /dev/null -w '%{http_code}' -X PUT -b "$drain_cookies" \
  -H "X-CSRF-Token: $drain_csrf" -H 'Content-Type: application/json' \
  --data '{"site":"drain-probe-missing","interval_minutes":60,"keep_last":2}' http://127.0.0.1:8090/api/backup-schedules)
[[ $drain_probe == 422 ]] || { echo "the panel refuses changes after a refused upgrade (HTTP $drain_probe)" >&2; exit 1; }
# Release the held backup: the pause holds until the process is killed, and
# crash recovery resumes the job in the restarted worker.
rm -f -- "$drain_dropin"
systemctl daemon-reload
systemctl kill --kill-who=main --signal=SIGKILL stepanel-worker.service
systemctl restart stepanel-worker.service
wait_ready 'the candidate after releasing the held worker'
drain_state=''
for _ in $(seq 1 180); do
  drain_state=$(drain_job_state "$drain_job" || true)
  [[ $drain_state == queued || $drain_state == running || -z $drain_state ]] || break
  sleep 2
done
[[ $drain_state == completed ]] || { echo "backup $drain_job ended ${drain_state:-unknown} after the refused upgrade" >&2; exit 1; }
rm -f -- "$drain_cookies"
assert_populated_upgrade_fixture
assert_served_upgrade_fixture
assert_legacy_sftp_continuity
assert_legacy_backup_schedule
assert_legacy_php_pool_settings_migrated
echo 'upgrade drain refused while a job ran, and the job completed afterwards'

# Exercise the installer's transaction rollback using a release tree whose
# service binary damages the control-plane database and fails its
# post-install health check (deploy/lab/broken-candidate.sh). The previously
# upgraded candidate must be active and ready on the restored database.
if [[ -n "$broken_root" ]]; then
  candidate_version=$("$candidate_root/stepanel" version | awk 'NR == 1 { print $2 }')
  control_db=/var/lib/ste-panel/stepanel-control.db
  rm -f "$control_db".failed-upgrade-*
  if (cd "$broken_root" && ./install.sh --unsafe-lab); then
    echo 'broken candidate unexpectedly installed successfully' >&2
    exit 1
  fi
  systemctl is-active --quiet stepanel.service stepanel-worker.service
  [[ $(systemctl is-active "$web_service") == "$web_active_before_candidate" ]] || {
    echo "installer rollback did not restore $web_service active state" >&2
    exit 1
  }
  [[ $(systemctl is-enabled "$web_service") == "$web_enabled_before_candidate" ]] || {
    echo "installer rollback did not restore $web_service enabled state" >&2
    exit 1
  }
  assert_populated_upgrade_fixture
  /opt/stepanel/stepanel version | grep -Fx "StePanel $candidate_version"
  ready_after_rollback=0
  for _ in {1..30}; do
    if curl --fail --silent --max-time 2 http://127.0.0.1:8090/readyz >/dev/null; then
      ready_after_rollback=1
      break
    fi
    sleep 1
  done
  if (( ready_after_rollback != 1 )); then
    echo 'The previous release did not become ready after installer rollback.' >&2
    curl --silent --show-error --max-time 5 http://127.0.0.1:8090/readyz >&2 || true
    echo >&2
    exit 1
  fi
  assert_served_upgrade_fixture
  assert_legacy_sftp_continuity
  assert_legacy_backup_schedule
  assert_legacy_php_pool_settings_migrated
  # The broken candidate really did damage the database (its copy was kept
  # aside), and the database now in place is the sound pre-upgrade one.
  compgen -G "$control_db.failed-upgrade-*" >/dev/null || { echo 'broken candidate never reached the database; rollback was not exercised' >&2; exit 1; }
  /opt/stepanel/stepanel restore-control-plane "$control_db" --dry-run
  # The expected failed candidate deliberately leaves a manual recovery
  # journal. Record review only after the assertions above proved restored
  # service state, readiness, customer data and database integrity. A legacy
  # reinstall cannot acknowledge journals introduced by the newer release.
  recovery_journal=$(find /var/lib/stepanel/install-journal -maxdepth 1 -type f -name '*.tsv' -printf '%f\n' | LC_ALL=C sort | tail -n 1)
  [[ -n $recovery_journal ]] || { echo 'missing failed-candidate recovery journal' >&2; exit 1; }
  grep -q $'\trecovery\trequired\t' "/var/lib/stepanel/install-journal/$recovery_journal" || { echo 'failed candidate did not record its recovery requirement' >&2; exit 1; }
  ! grep -q $'\tcommit\tcomplete\t' "/var/lib/stepanel/install-journal/$recovery_journal" || { echo 'broken candidate incorrectly committed' >&2; exit 1; }
  printf 'ACKNOWLEDGE %s\ny\n' "$recovery_journal" | "$candidate_root/stepanelctl" install acknowledge-recovery
fi

# Undo the committed upgrade as docs/COMPATIBILITY.md instructs: restore the
# previous release's configuration (its installer may refuse the new one) and
# its pre-migration database snapshot, then reinstall it. A release from
# before the SQLite control plane (v0.6.0, v0.7.0) reads its own state files,
# which the upgrade leaves in place, and predates the root broker, which must
# be disabled so it does not return at the next boot.
# verify_backup_as_service runs BINARY verify-backup PATH with the service's
# environment. /etc/ste-panel.env is a systemd environment file, not shell:
# generated keys may contain "$", so it is read by systemd, never sourced.
verify_backup_as_service() {
  systemd-run --quiet --wait --pipe --collect --property=EnvironmentFile=/etc/ste-panel.env -- "$1" verify-backup "$2" >/dev/null
}

if (( post_upgrade_rollback )); then
  control_db=/var/lib/ste-panel/stepanel-control.db
  # Backups the candidate keeps in per-site directories (at least the one the
  # drain check took) must survive the downgrade and the repeat upgrade.
  backup_root=/var/backups/stepanel
  mapfile -t layout_backups < <(find "$backup_root/sites" -mindepth 2 -maxdepth 2 -type d ! -name '.*' -printf '%f\n' 2>/dev/null | sort)
  (( ${#layout_backups[@]} > 0 )) || { echo 'no backup in per-site directories to carry through the downgrade' >&2; exit 1; }
  echo "carrying ${#layout_backups[@]} backup(s) through the downgrade: ${layout_backups[*]}"
  # The copy to restore is the one made when the release now installed
  # replaced the previous one.
  installed_sha=$(sha256sum /opt/stepanel/stepanel | cut -d' ' -f1)
  marker=$(grep -lFx "replaced_by_sha256=$installed_sha" /var/lib/stepanel/upgrade-rollback/*/upgrade 2>/dev/null | sort | tail -n 1 || true)
  [[ -n $marker ]] || { echo 'the upgrade kept no copy of the previous release configuration' >&2; exit 1; }
  echo "restoring the previous release configuration from $(dirname "$marker")"
  retained_upgrade_dir=$(dirname "$marker")
  if [[ -d $retained_upgrade_dir/caddy-sites ]]; then
    install -d -o root -g root -m 0755 /etc/caddy/stepanel.d
    for retained_route in "$retained_upgrade_dir"/caddy-sites/site-*.caddy; do
      [[ -e $retained_route || -L $retained_route ]] || continue
      [[ -f $retained_route && ! -L $retained_route ]] || { echo "unsafe retained Caddy route: $retained_route" >&2; exit 1; }
      route_target="/etc/caddy/stepanel.d/${retained_route##*/}"
      [[ ! -e $route_target && ! -L $route_target || -f $route_target && ! -L $route_target ]] || {
        echo "refusing unsafe Caddy route destination during rollback: $route_target" >&2
        exit 1
      }
      cp -a -- "$retained_route" "$route_target"
    done
  fi
  # Filesystem migration survives the downgrade. A historical route restored
  # from the retained release can therefore point at a directory which the
  # current Caddy sandbox can no longer traverse. Reapply the isolated-view
  # route before the older panel is installed and the website is verified.
  if [[ $STEPANEL_WEBSERVER == caddy ]]; then
    bash "$candidate_root/deploy/integrations/stepanel-caddy-vhostctl" migrate-legacy
  fi
  systemctl stop stepanel.service stepanel-worker.service stepanel-root-broker.service
  if [[ ! -f $previous_root/deploy/stepanel-worker.service ]]; then
    # v0.6.0 predates the separate worker unit. Do not leave the candidate's
    # worker enabled on a release that cannot operate it; it would retain the
    # candidate's root-broker preflight even though that broker is disabled.
    systemctl disable stepanel-worker.service
  fi
  install -m 0600 -o root -g root "$(dirname "$marker")/ste-panel.env" /etc/ste-panel.env
  aside=/var/lib/ste-panel/post-upgrade-$(date -u +%Y%m%dT%H%M%SZ)
  install -d -m 0700 -o root -g root "$aside"
  for file in "$control_db" "$control_db-wal" "$control_db-shm"; do
    [[ ! -e $file ]] || cp -p -- "$file" "$aside/"
  done
  snapshot=$(find "$control_db.snapshots" -maxdepth 1 -name 'pre-migration-v*.db' -printf '%T@ %p\n' 2>/dev/null | sort -n | tail -n 1 | cut -d' ' -f2- || true)
  if [[ -n $snapshot ]]; then
    echo "restoring pre-migration snapshot $snapshot"
    install -m 0600 -o stepanel -g stepanel -- "$snapshot" "$control_db"
  else
    echo 'no pre-migration snapshot: the previous release predates the SQLite control plane'
    rm -f -- "$control_db"
  fi
  rm -f -- "$control_db-wal" "$control_db-shm"
  # The previous release reads backups only from the backup root; the
  # installed (current) release moves them back out of per-site directories.
  runuser -u stepanel -- /opt/stepanel/stepanel backup-layout flatten /var/backups/stepanel
  if [[ ! -f $previous_root/deploy/stepanel-root-broker.service ]]; then
    systemctl disable stepanel-root-broker.service
  fi
  (cd "$previous_root" && ./install.sh --unsafe-lab)
  # Published v0.6.0/v0.7.0 installers reset this shared parent to 2750,
  # which blocks per-site PHP-FPM users from traversing to their own trees.
  # This is the documented compatibility repair required after downgrading.
  chmod 2711 /var/www/sites
  systemctl is-active --quiet stepanel.service
  grep -aFq "$previous_version" /opt/stepanel/stepanel || { echo "rollback did not reinstall release $previous_version" >&2; exit 1; }
  if [[ ! -f $previous_root/deploy/stepanel-worker.service ]]; then
    ! systemctl is-active --quiet stepanel-worker.service || { echo "release $previous_version left the candidate worker active" >&2; exit 1; }
    ! systemctl is-enabled --quiet stepanel-worker.service || { echo "release $previous_version left the candidate worker enabled" >&2; exit 1; }
  fi
  ! systemctl is-active --quiet stepanel-root-broker.service || { echo 'the root broker is still running under the previous release' >&2; exit 1; }
  wait_ready "release $previous_version after the post-upgrade rollback"
  assert_populated_upgrade_fixture
  assert_served_upgrade_fixture
  assert_legacy_sftp_continuity
  assert_isolated_site_parent
  assert_legacy_backup_schedule
  assert_legacy_php_pool_settings_migrated
  # Take a quiescent audit snapshot: v0.6/v0.7 do not coordinate writes from
  # the panel and worker across processes, and the verifier itself does not
  # lock the log. Checking while those legacy writers are active can observe
  # an append in progress instead of validating a stable on-disk chain.
  systemctl stop stepanel.service stepanel-worker.service
  if ! "$previous_root/stepanel" verify-audit /var/lib/ste-panel/audit.jsonl; then
    echo 'previous-release audit verification failed; nearby chain metadata follows (event details omitted):' >&2
    python3 - /var/lib/ste-panel/audit.jsonl <<'PY' >&2 || true
import json
import sys

path = sys.argv[1]
try:
    with open(path, encoding="utf-8") as audit:
        events = [json.loads(line) for line in audit if line.strip()]
except Exception as exc:
    print(f"unable to read audit events: {type(exc).__name__}: {exc}")
    raise SystemExit(0)

for index, event in enumerate(events):
    if event.get("sequence") == 29:
        for item in events[max(0, index - 2):index + 3]:
            print(json.dumps({key: item.get(key) for key in (
                "sequence", "actor", "action", "target", "previous_hash", "hash"
            )}, sort_keys=True))
        break
else:
    print(f"event 29 not present; total events={len(events)}")
PY
    echo 'audit state metadata:' >&2
    python3 - /var/lib/ste-panel/audit.jsonl.state <<'PY' >&2 || true
import json
import sys

try:
    with open(sys.argv[1], encoding="utf-8") as state_file:
        state = json.load(state_file)
    print(json.dumps({key: state.get(key) for key in (
        "version", "sequence", "hash", "first_sequence", "first_previous_hash"
    )}, sort_keys=True))
except Exception as exc:
    print(f"unable to read audit state: {type(exc).__name__}: {exc}")
PY
    exit 1
  fi
  start_legacy_services_serially "release $previous_version after rollback"
  if [[ ! -f $previous_root/deploy/stepanel-worker.service ]]; then
    ! systemctl is-active --quiet stepanel-worker.service || {
      echo "release $previous_version unexpectedly activated a worker unit it does not provide" >&2
      exit 1
    }
  fi
  wait_ready "release $previous_version after audit verification"
  # Every backup is back where the previous release reads backups. Backups
  # the candidate encrypted cannot be read by a release without backup
  # encryption (docs/COMPATIBILITY.md); any others must still verify.
  [[ ! -e $backup_root/sites ]] || { echo "$backup_root/sites remains after the downgrade" >&2; exit 1; }
  for name in "${layout_backups[@]}"; do
    [[ -f $backup_root/$name/manifest.json ]] || { echo "backup $name is not in $backup_root after the downgrade" >&2; exit 1; }
    if [[ -f $backup_root/$name/backup.tar.gz.enc ]]; then
      echo "backup $name is encrypted by the newer release; $previous_version cannot read it, as documented"
    else
      verify_backup_as_service "$previous_root/stepanel" "$backup_root/$name" || { echo "$previous_version cannot verify backup $name after the downgrade" >&2; exit 1; }
    fi
  done
  echo "post-upgrade rollback to $previous_version passed"

  # The rolled-back host must accept the same upgrade again.
  if ! (cd "$candidate_root" && ./install.sh --unsafe-lab); then
    echo 'repeat upgrade after rollback failed; audit chain diagnostics follow (event details omitted):' >&2
    stat -c '%n mode=%a uid=%u gid=%g size=%s' \
      /var/lib/ste-panel/audit.jsonl /var/lib/ste-panel/audit.jsonl.state 2>&1 >&2 || true
    python3 - /var/lib/ste-panel/audit.jsonl <<'PY' >&2 || true
import json
import sys

try:
    with open(sys.argv[1], encoding="utf-8") as audit:
        events = [json.loads(line) for line in audit if line.strip()]
except Exception as exc:
    print(f"unable to read audit events: {type(exc).__name__}: {exc}")
    raise SystemExit(0)

for event in events[-5:]:
    print(json.dumps({key: event.get(key) for key in (
        "sequence", "actor", "action", "target", "previous_hash", "hash"
    )}, sort_keys=True))
if not events:
    print("audit event log is empty")
PY
    python3 - /var/lib/ste-panel/audit.jsonl.state <<'PY' >&2 || true
import json
import sys

try:
    with open(sys.argv[1], encoding="utf-8") as state_file:
        state = json.load(state_file)
    print(json.dumps({key: state.get(key) for key in (
        "version", "sequence", "hash", "first_sequence", "first_previous_hash"
    )}, sort_keys=True))
except Exception as exc:
    print(f"unable to read audit state: {type(exc).__name__}: {exc}")
PY
    exit 1
  fi
  systemctl is-active --quiet stepanel.service stepanel-worker.service
  wait_ready 'the candidate after upgrading the rolled-back host'
  assert_populated_upgrade_fixture
  assert_served_upgrade_fixture
  assert_legacy_sftp_continuity
  assert_isolated_site_parent
  assert_legacy_backup_schedule
  assert_legacy_php_pool_settings_migrated
  /opt/stepanel/stepanel restore-control-plane "$control_db" --dry-run
  # The repeat upgrade moves the backups into per-site directories again,
  # and the candidate verifies each one, archive included.
  for name in "${layout_backups[@]}"; do
    path=$backup_root/sites/${name:26}/$name
    [[ -f $path/manifest.json ]] || { echo "backup $name was not moved back into its site directory" >&2; exit 1; }
    verify_backup_as_service /opt/stepanel/stepanel "$path" || { echo "the candidate cannot verify backup $name after the round trip" >&2; exit 1; }
  done
  echo 'repeat upgrade after rollback passed'
fi
