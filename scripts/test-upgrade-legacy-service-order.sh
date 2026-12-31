#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# Load the exact readiness and legacy service lifecycle functions without
# executing the destructive installed-host upgrade smoke.
{
  sed -n '/^wait_ready() {/,/^start_legacy_services_serially() {/p' \
    "$root/deploy/lab/upgrade-smoke.sh" | sed '$d'
  sed -n '/^start_legacy_services_serially() {/,/^if (( ! resume )); then$/p' \
    "$root/deploy/lab/upgrade-smoke.sh" | sed '$d'
} > "$work/functions"
source "$work/functions"

events="$work/events"
previous_root="$work/previous-release"
mkdir -p "$previous_root/deploy"
worker_unit="$previous_root/deploy/stepanel-worker.service"
: > "$worker_unit"
worker_active=0
fail_worker_start=0
systemctl() {
  printf 'systemctl %s\n' "$*" >> "$events"
  case "$*" in
    # Simulate a stale disabled candidate unit remaining visible after a
    # downgrade. Capability detection must use the selected release tree.
    'cat stepanel-worker.service') return 0 ;;
    'start stepanel.service'|'restart stepanel.service') return 0 ;;
    'start stepanel-worker.service')
      (( fail_worker_start )) && return 1
      worker_active=1
      return 0
      ;;
    'stop stepanel-worker.service') worker_active=0; return 0 ;;
    'is-active --quiet stepanel-worker.service') (( worker_active )) ;;
    *) echo "unexpected systemctl invocation: $*" >&2; return 90 ;;
  esac
}
curl() {
  printf 'readyz\n' >> "$events"
  return 0
}
journalctl() { return 0; }
assert_events() {
  local expected=$1
  printf '%s\n' "$expected" > "$work/expected"
  diff -u "$work/expected" "$events"
  : > "$events"
}

start_legacy_services_serially 'initial legacy start'
assert_events $'systemctl start stepanel.service\nreadyz\nsystemctl start stepanel-worker.service\nsystemctl is-active --quiet stepanel-worker.service\nreadyz'

restart_legacy_services_serially 'legacy fixture restart'
assert_events $'systemctl stop stepanel-worker.service\nsystemctl restart stepanel.service\nreadyz\nsystemctl start stepanel-worker.service\nsystemctl is-active --quiet stepanel-worker.service\nreadyz'

rm -- "$worker_unit"
start_legacy_services_serially 'legacy release without a worker'
assert_events $'systemctl start stepanel.service\nreadyz'
restart_legacy_services_serially 'legacy release without a worker restart'
assert_events $'systemctl restart stepanel.service\nreadyz'

: > "$worker_unit"
fail_worker_start=1
if start_legacy_services_serially 'failed legacy worker start'; then
  echo 'legacy service start reported success after the worker failed to start' >&2
  exit 1
fi

echo 'legacy service lifecycle starts the control plane before the worker and propagates worker startup failures'
