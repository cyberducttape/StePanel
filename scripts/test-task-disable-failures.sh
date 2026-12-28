#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "${tmp:?}"' EXIT

sed -n '/^task_state_dir() {$/,/^}$/p; /^disable_task_timer() {$/,/^}$/p' \
  "$root/deploy/integrations/stepanel-appctl" > "$tmp/functions.sh"
# shellcheck disable=SC1091
source "$tmp/functions.sh"

task_systemd_unit_dir="$tmp/units"
mkdir -p "$task_systemd_unit_dir"
touch "$task_systemd_unit_dir/stepanel-task-ci-job.timer"
task_state_dir() { printf '%s/tasks/%s' "$tmp" "$1"; }
task_disable_pending() {
  mkdir -p "$1"
  : > "$1/$2.disable-pending"
}
systemd_lock() { :; }
systemd_unlock() { :; }

stop_rc=0
show_rc=0
mock_active_state=inactive
disable_rc=0
reload_rc=0
mock_enabled_state=disabled
enabled_rc=1
systemctl() {
  case "$1" in
    stop) return "$stop_rc" ;;
    show) printf '%s\n' "$mock_active_state"; return "$show_rc" ;;
    --no-reload) return "$disable_rc" ;;
    daemon-reload) return "$reload_rc" ;;
    is-enabled) printf '%s\n' "$mock_enabled_state"; return "$enabled_rc" ;;
    *) echo "unexpected systemctl call: $*" >&2; return 99 ;;
  esac
}
fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok: $*"; }

pending="$tmp/tasks/ci/job.disable-pending"

stop_rc=1
if disable_task_timer ci job; then fail 'stop failure was reported as success'; fi
[[ -f $pending ]] || fail 'stop failure did not retain pending reconciliation state'
pass 'stop failure remains pending and visible'

stop_rc=0
show_rc=1
if disable_task_timer ci job; then fail 'systemd verification failure was reported as success'; fi
[[ -f $pending ]] || fail 'verification failure did not retain pending reconciliation state'
pass 'systemd query failure remains pending'

show_rc=0
mock_active_state=active
if disable_task_timer ci job; then fail 'active timer was reported disabled'; fi
[[ -f $pending ]] || fail 'active timer did not retain pending reconciliation state'
pass 'still-active timer is rejected'

mock_active_state=inactive
disable_rc=1
if disable_task_timer ci job; then fail 'disable failure was reported as success'; fi
[[ -f $pending ]] || fail 'disable failure did not retain pending reconciliation state'
pass 'disable failure remains pending'

disable_rc=0
reload_rc=1
if disable_task_timer ci job; then fail 'daemon-reload failure was reported as success'; fi
[[ -f $pending ]] || fail 'daemon-reload failure did not retain pending reconciliation state'
pass 'daemon-reload failure remains pending'

reload_rc=0
mock_enabled_state=enabled
enabled_rc=0
if disable_task_timer ci job; then fail 'enabled timer was reported disabled'; fi
[[ -f $pending ]] || fail 'enabled timer did not retain pending reconciliation state'
pass 'enabled state after disable is rejected'

mock_enabled_state=disabled
enabled_rc=1
disable_task_timer ci job || fail 'successful disable was rejected'
[[ ! -e $pending ]] || fail 'successful disable left pending reconciliation state'
pass 'verified disable clears pending state'

rm -f -- "$task_systemd_unit_dir/stepanel-task-ci-job.timer"
disable_task_timer ci job || fail 'already absent timer was rejected'
pass 'absent timer is idempotently disabled'
