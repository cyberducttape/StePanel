#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
source_file=$(mktemp)
detail_requests=$(mktemp)
trap 'rm -f -- "$source_file" "$detail_requests"' EXIT
sed -n '/^exercise_scheduled_backup_after_upgrade() {$/,/^}$/p' \
  "$root/deploy/lab/upgrade-smoke.sh" > "$source_file"
[[ -s $source_file ]] || { echo 'could not extract scheduled-backup smoke' >&2; exit 1; }
# shellcheck disable=SC1090
source "$source_file"

legacy_site=upgrade-customer
backup_mode=completed
restored_schedule=0
job_polls=0

assert_legacy_backup_schedule() { :; }

upgrade_backup_schedule_api() {
  local method=$1 path=$2 body=${3:-}
  if [[ $method == PUT && $body == *'"interval_minutes":5'* ]]; then
    printf '%s\n' '{"site":"upgrade-customer","next_run":"2020-01-01T00:00:00Z"}'
  elif [[ $method == PUT && $body == *'"interval_minutes":1440'* ]]; then
    restored_schedule=1
    printf '%s\n' '{}'
  elif [[ $method == GET && $path == /api/backup-schedules ]]; then
    printf '{"schedules":[{"site":"%s","enabled":true,"interval_minutes":5,"next_run":"2020-01-01T00:00:00Z","last_run":null,"keep_last":11,"include_databases":false}]}\n' "$legacy_site"
  elif [[ $method == GET && $path == /api/jobs ]]; then
    job_polls=$((job_polls + 1))
    if [[ $backup_mode == completed || $backup_mode == missing-artifact ]]; then
      python3 - <<'PY'
import json

print(json.dumps({"jobs": [{
    "id": "scheduled-job-current",
    "kind": "site.backup",
    "user": "upgrade-customer",
    "operation_key": "schedule:upgrade-customer:1577836800000000000",
    "state": "completed",
}, {
    "id": "scheduled-job-unrelated",
    "kind": "site.backup",
    "user": "upgrade-customer",
    "operation_key": "schedule:upgrade-customer:1577836800000000001",
    "state": "completed",
}]}))
PY
    elif [[ $backup_mode == unrelated ]]; then
      printf '%s\n' '{"jobs":[{"id":"scheduled-job-unrelated","kind":"site.backup","user":"upgrade-customer","operation_key":"schedule:upgrade-customer:1577836800000000001","state":"completed"}]}'
    else
      printf '%s\n' 'durable job poll' >&2
      printf '%s\n' '{"jobs":[]}'
    fi
  elif [[ $method == GET && $path == /api/jobs/scheduled-job-current ]]; then
    printf '%s\n' "$path" >> "$detail_requests"
    if [[ $backup_mode == missing-artifact ]]; then
      printf '%s\n' '{"id":"scheduled-job-current","kind":"site.backup","user":"upgrade-customer","operation_key":"schedule:upgrade-customer:1577836800000000000","state":"completed"}'
    else
      printf '%s\n' '{"id":"scheduled-job-current","kind":"site.backup","user":"upgrade-customer","operation_key":"schedule:upgrade-customer:1577836800000000000","state":"completed","backup":{"path":"/var/backups/upgrade-customer/2020-01-01T00:00:00Z.tar.zst","archive_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}'
    fi
  elif [[ $method == GET && $path == /api/backups\?* ]]; then
    if [[ $backup_mode == missing-artifact ]]; then
      printf '%s\n' '{"backups":[]}'
    else
      printf '%s\n' '{"backups":[{"path":"/var/backups/upgrade-customer/2020-01-01T00:00:00Z.tar.zst","archive_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]}'
    fi
  else
    echo "unexpected backup API request: $method $path" >&2
    return 99
  fi
}

fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok: $*"; }

if exercise_scheduled_backup_after_upgrade; then :; else fail 'completed scheduled backup was rejected'; fi
[[ $restored_schedule == 1 ]] ||
  fail 'completed scheduled backup did not restore the customer schedule'
[[ $(wc -l < "$detail_requests") == 1 ]] || fail 'completed job summary was not expanded through its exact detail endpoint'
pass 'completed scheduled backup is accepted and daily schedule is restored'

sleep() { SECONDS=$((SECONDS + 10)); }
backup_mode=unrelated
restored_schedule=0
SECONDS=100
if output=$(exercise_scheduled_backup_after_upgrade 2>&1); then
  fail 'a different scheduled occurrence satisfied the upgrade smoke'
fi
[[ $restored_schedule == 0 ]] || fail 'unrelated backup completion unexpectedly restored the daily schedule'
[[ $(wc -l < "$detail_requests") == 1 ]] || fail 'an unrelated schedule occurrence was fetched as the target job'
grep -Fq '450-second execution window' <<<"$output" || fail 'unrelated backup diagnostic omitted the completion window'
pass 'a completed job from a different scheduled occurrence is ignored'

backup_mode=missing-artifact
restored_schedule=0
if output=$(exercise_scheduled_backup_after_upgrade 2>&1); then
  fail 'a completed job without a listed artifact satisfied the upgrade smoke'
fi
[[ $restored_schedule == 0 ]] || fail 'missing backup artifact unexpectedly restored the daily schedule'
grep -Fq 'completed scheduled job has no durable backup artifact result' <<<"$output" || fail "missing artifact diagnostic was not actionable: $output"
pass 'completed scheduled job must reference a durable listed backup artifact'

backup_mode=timeout
restored_schedule=0
job_polls=0
SECONDS=100
if timeout_output=$(exercise_scheduled_backup_after_upgrade 2>&1); then
  fail 'missing scheduled backup was accepted'
fi
[[ $restored_schedule == 0 ]] || fail 'timed-out backup unexpectedly restored the daily schedule'
poll_count=$(grep -c '^durable job poll$' <<<"$timeout_output" || true)
[[ $poll_count -gt 1 ]] || fail 'timed-out backup did not continue polling the durable job list'
grep -Fq 'persisted schedule state follows' <<<"$timeout_output" ||
  fail 'timeout omitted persisted schedule diagnostics'
grep -Fq 'matching durable backup jobs follow' <<<"$timeout_output" ||
  fail 'timeout omitted durable job diagnostics'
grep -Fq '450-second execution window' <<<"$timeout_output" ||
  fail 'timeout omitted the bounded post-due execution window'
pass 'missing scheduled backup remains a failure and emits schedule/job diagnostics'
