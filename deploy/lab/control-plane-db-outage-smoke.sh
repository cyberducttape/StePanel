#!/usr/bin/env bash
# Verify that installed services fail closed while their shared SQLite
# control-plane database is unavailable, then recover the exact database files.
set -Eeuo pipefail

[[ $EUID -eq 0 ]] || { echo 'control-plane database outage smoke must run as root' >&2; exit 1; }
[[ ${STEPANEL_UNSAFE_LAB:-0} == 1 ]] || {
  echo 'control-plane database outage smoke is restricted to the disposable install lab' >&2
  exit 1
}
for command in curl systemctl journalctl python3 runuser; do
  command -v "$command" >/dev/null || { echo "control-plane outage smoke requires $command" >&2; exit 77; }
done

env_file=/etc/ste-panel.env
db_path=$(awk -F '"' '$1 == "STEPANEL_CONTROL_PLANE_DB=" { print $2; exit }' "$env_file")
[[ $db_path == /var/lib/ste-panel/stepanel-control.db ]] || {
  echo "unexpected control-plane database path for this lab: ${db_path:-unset}" >&2
  exit 77
}
[[ -f $db_path && ! -L $db_path ]] || { echo "control-plane database is missing or unsafe: $db_path" >&2; exit 1; }
original_database_identity=$(stat -c '%d:%i:%u:%g:%a' -- "$db_path") || {
  echo "could not record the original control-plane database identity: $db_path" >&2
  exit 1
}

work=$(mktemp -d /var/lib/ste-panel/.db-outage-smoke.XXXXXX)
chmod 0700 "$work"
stashed=0
services_stopped=0

recovery_diagnostics() {
  local reason=${1:-control-plane database recovery failed} suffix
  printf '%s\n' "$reason" >&2
  printf 'Database path and parent metadata:\n' >&2
  ls -ldn -- "$(dirname -- "$db_path")" "$db_path" "$db_path-wal" "$db_path-shm" "$db_path-journal" >&2 || true
  stat -c '%n type=%F device=%d inode=%i owner=%u:%g mode=%a size=%s' -- \
    "$(dirname -- "$db_path")" "$db_path" "$db_path-wal" "$db_path-shm" "$db_path-journal" >&2 || true
  if command -v namei >/dev/null 2>&1; then namei -l -- "$db_path" >&2 || true; fi
  printf 'Preserved outage fixture contents (%s):\n' "$work" >&2
  find "$work" -maxdepth 1 -mindepth 1 -printf '%f type=%y owner=%u:%g mode=%m size=%s inode=%i\n' >&2 || true
  printf 'StePanel service state:\n' >&2
  systemctl show stepanel-root-broker.service stepanel.service stepanel-worker.service \
    --property=ActiveState --property=SubState --property=Result --property=MainPID \
    --property=NRestarts --no-pager >&2 || true
  systemctl status stepanel-root-broker.service stepanel.service stepanel-worker.service \
    --no-pager >&2 || true
  journalctl -u stepanel-root-broker.service -u stepanel.service -u stepanel-worker.service \
    --no-pager -n 120 >&2 || true
  df -h -- "$(dirname -- "$db_path")" >&2 || true
  for suffix in '' -wal -shm -journal; do
    [[ ! -e $work/database$suffix && ! -L $work/database$suffix ]] ||
      printf 'Recovery copy remains: %s/database%s\n' "$work" "$suffix" >&2
  done
}

verify_restored_database() {
  local restored_identity
  [[ -f $db_path && ! -L $db_path ]] || {
    recovery_diagnostics "restored control-plane database is missing or unsafe: $db_path"
    return 1
  }
  restored_identity=$(stat -c '%d:%i:%u:%g:%a' -- "$db_path") || {
    recovery_diagnostics "could not inspect restored control-plane database: $db_path"
    return 1
  }
  [[ $restored_identity == "$original_database_identity" ]] || {
    recovery_diagnostics "control-plane database identity changed during outage recovery (expected $original_database_identity, got $restored_identity)"
    return 1
  }
  if ! runuser -u stepanel -- python3 - "$db_path" <<'PY'
import sqlite3
import sys

path = sys.argv[1]
connection = sqlite3.connect("file:" + path + "?mode=ro", uri=True, timeout=5)
try:
    result = connection.execute("PRAGMA quick_check").fetchone()
    if result != ("ok",):
        raise SystemExit(f"control-plane database quick_check failed: {result!r}")
    version = connection.execute(
        "SELECT COALESCE(MAX(version), 0) FROM control_plane_migrations"
    ).fetchone()[0]
    if version <= 0:
        raise SystemExit("control-plane database has no applied migrations")
finally:
    connection.close()
PY
  then
    recovery_diagnostics 'restored control-plane database failed read-only integrity verification as the stepanel service user'
    return 1
  fi
}

restore_database() {
  local suffix unit
  if ! systemctl stop stepanel-worker.service stepanel.service stepanel-root-broker.service; then
    recovery_diagnostics 'could not stop StePanel services before restoring the control-plane database'
    return 1
  fi
  for unit in stepanel-worker.service stepanel.service stepanel-root-broker.service; do
    if systemctl is-active --quiet "$unit"; then
      recovery_diagnostics "$unit remained active before control-plane database restoration"
      return 1
    fi
  done
  if [[ -d $db_path && ! -L $db_path ]]; then
    rmdir -- "$db_path" || { echo "database outage path is not empty; preserving recovery files in $work" >&2; return 1; }
  elif [[ -e $db_path || -L $db_path ]]; then
    echo "database outage path changed unexpectedly; preserving recovery files in $work" >&2
    return 1
  fi
  for suffix in '' -wal -shm -journal; do
    if [[ -e $work/database$suffix || -L $work/database$suffix ]]; then
      mv -- "$work/database$suffix" "$db_path$suffix" || {
        echo "could not restore $db_path$suffix; recovery files remain in $work" >&2
        return 1
      }
    fi
  done
  verify_restored_database || return 1
  stashed=0
  systemctl reset-failed stepanel-root-broker.service stepanel.service stepanel-worker.service 2>/dev/null || true
  for unit in stepanel-root-broker.service stepanel.service stepanel-worker.service; do
    if ! systemctl start "$unit"; then
      recovery_diagnostics "could not restart $unit after restoring the control-plane database"
      return 1
    fi
    if ! systemctl is-active --quiet "$unit"; then
      recovery_diagnostics "$unit did not remain active after start with the restored database"
      return 1
    fi
  done
  for _ in $(seq 1 120); do
    if systemctl is-active --quiet stepanel.service && \
       systemctl is-active --quiet stepanel-worker.service && \
       systemctl is-active --quiet stepanel-root-broker.service && \
       curl --fail --silent --max-time 2 http://127.0.0.1:8090/readyz >/dev/null; then
      services_stopped=0
      return 0
    fi
    sleep 1
  done
  echo "readiness did not recover after restoring the control-plane database; inspect $work" >&2
  return 1
}

cleanup() {
  local status=$?
  local recovery_status=0
  trap - EXIT INT TERM
  if (( stashed )); then
    restore_database || recovery_status=$?
  elif (( services_stopped )); then
    if ! systemctl start stepanel-root-broker.service stepanel.service stepanel-worker.service; then
      echo 'could not restart StePanel services; operator recovery is required' >&2
      recovery_status=1
    else
      for _ in $(seq 1 120); do
        if curl --fail --silent --max-time 2 http://127.0.0.1:8090/readyz >/dev/null; then
          services_stopped=0
          break
        fi
        sleep 1
      done
      if (( services_stopped )); then
        echo 'readiness did not recover during cleanup; operator recovery is required' >&2
        recovery_status=1
      fi
    fi
  fi
  if (( recovery_status == 0 && stashed == 0 && status == 0 )); then
    rm -rf -- "$work"
  else
    printf 'Recovery evidence and any remaining database files were preserved in %s\n' "$work" >&2
    status=1
  fi
  (( recovery_status == 0 )) || status=1
  return "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

services_stopped=1
systemctl stop stepanel-worker.service stepanel.service stepanel-root-broker.service
for unit in stepanel-worker.service stepanel.service stepanel-root-broker.service; do
  if systemctl is-active --quiet "$unit"; then
    echo "$unit remained active after the outage drill stop request" >&2
    exit 1
  fi
done

# The services are stopped, so moving the database and SQLite sidecars is a
# consistent, reversible fixture operation. Replacing the configured DB path
# with a directory makes opens fail without deleting or corrupting its bytes.
stashed=1
for suffix in '' -wal -shm -journal; do
  if [[ -e $db_path$suffix || -L $db_path$suffix ]]; then
    mv -- "$db_path$suffix" "$work/database$suffix"
  fi
done
mkdir -m 0700 -- "$db_path"
systemctl start --no-block stepanel-root-broker.service stepanel.service stepanel-worker.service

ready_status='unreachable'
for _ in $(seq 1 20); do
  ready_status=$(curl --silent --show-error --max-time 2 --output "$work/ready.json" \
    --write-out '%{http_code}' http://127.0.0.1:8090/readyz 2>/dev/null || true)
  [[ $ready_status != 200 ]] || {
    echo 'panel reported readiness while its control-plane database path was unavailable' >&2
    exit 1
  }
  sleep 1
done
case "$ready_status" in
  503)
    grep -Eq '"ready"[[:space:]]*:[[:space:]]*false' "$work/ready.json" || {
      echo '/readyz returned 503 without an explicit ready=false state' >&2
      exit 1
    }
    grep -Eq '"control_plane_integrity"[[:space:]]*:[[:space:]]*\{"ready"[[:space:]]*:[[:space:]]*false' "$work/ready.json" || {
      echo '/readyz returned 503 without identifying the failed control-plane check' >&2
      exit 1
    }
    echo 'control-plane database outage failed closed with an explicit readiness diagnostic (HTTP 503)'
    ;;
  000|unreachable)
    journalctl -u stepanel.service --no-pager -n 200 >"$work/panel-outage.log" 2>&1 || true
    if grep -Eiq '(open|ping) control-plane database:' "$work/panel-outage.log"; then
      echo 'panel failed startup closed with an explicit control-plane database diagnostic (readiness unreachable)'
    else
      # The systemd ExecStartPre broker health gate can prevent the panel
      # process from starting at all when the shared database is unavailable.
      # In that case, require the privileged broker journal to identify the
      # failed fencing-database open instead of accepting an unexplained 000.
      journalctl -u stepanel-root-broker.service --no-pager -n 200 >"$work/broker-outage.log" 2>&1 || true
      grep -Eiq 'failed to open fencing database: (ping existing fencing database: )?.*database file|control-plane database' "$work/broker-outage.log" || {
        echo 'panel and broker were unavailable during the outage without a control-plane database diagnostic' >&2
        cat "$work/panel-outage.log" "$work/broker-outage.log" >&2 || true
        exit 1
      }
      echo 'panel startup was held by the broker health gate with an explicit fencing-database diagnostic (readiness unreachable)'
    fi
    ;;
  *)
    echo "unexpected readiness response during database outage: HTTP $ready_status" >&2
    cat "$work/ready.json" >&2 || true
    exit 1
    ;;
esac

restore_database
echo 'installed control-plane database outage recovery passed'
