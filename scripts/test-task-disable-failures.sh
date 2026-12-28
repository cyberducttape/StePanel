#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "${tmp:?}"' EXIT

sed -n '/^task_state_dir() {$/,/^}$/p; /^disable_task_timer() {$/,/^}$/p; /^enable_task_timer() {$/,/^}$/p; /^list_pending_task_disables() {$/,/^}$/p; /^reconcile_pending_task_disables() {$/,/^}$/p' \
  "$root/deploy/integrations/stepanel-appctl" > "$tmp/functions.sh"
# shellcheck disable=SC1091
source "$tmp/functions.sh"

task_state_root="$tmp/tasks"
task_systemd_unit_dir="$tmp/units"
task_site_lock_root="$tmp/site-locks"
mkdir -p "$task_site_lock_root"
mkdir -p "$task_systemd_unit_dir"
mkdir -p "$task_state_root/ci"
touch "$task_systemd_unit_dir/stepanel-task-ci-job.timer"
task_state_dir() { printf '%s/%s' "$task_state_root" "$1"; }
unit_owned() { [[ $unit_owned_result == true ]]; }
unit_owned_result=true
stat() {
  case "$1" in
    -c) [[ $2 == %u ]] && { printf '0\n'; return; }; [[ $2 == %a ]] && { printf '600\n'; return; } ;;
  esac
  command stat "$@"
}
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
start_rc=0
systemctl() {
  case "$1" in
    stop) return "$stop_rc" ;;
    start) return "$start_rc" ;;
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

mv "$task_state_root" "$tmp/tasks-real"
ln -s "$tmp/tasks-real" "$task_state_root"
if reconcile_pending_task_disables; then fail 'symlinked task state root was treated as empty'; fi
rm "$task_state_root"
mv "$tmp/tasks-real" "$task_state_root"
pass 'unsafe task state root is rejected rather than treated as empty'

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

touch "$task_systemd_unit_dir/stepanel-task-ci-job.timer" "$task_state_root/ci/job.disable-pending"
stop_rc=1
if reconcile_pending_task_disables; then fail 'pending marker recovery hid a stop failure'; fi
[[ -f "$task_state_root/ci/job.disable-pending" ]] || fail 'failed recovery removed pending marker'
pass 'pending timer disable survives systemd failure'

stop_rc=0
show_rc=0
mock_active_state=inactive
disable_rc=0
reload_rc=0
mock_enabled_state=disabled
enabled_rc=1
reconcile_pending_task_disables || fail 'pending timer disable did not recover after systemd returned'
[[ ! -e "$task_state_root/ci/job.disable-pending" ]] || fail 'recovered disable marker was not cleared'
[[ -f "$task_site_lock_root/ci.lock" ]] || fail 'pending disable recovery did not take the per-site mutation lock'
pass 'pending timer disable recovers and clears its journal'

enable_units() { [[ $1 == stepanel-task-ci-job.timer ]]; }
touch "$task_state_root/ci/job.disable-pending"
unit_owned_result=true
start_rc=1
mock_active_state=inactive
mock_enabled_state=enabled
enabled_rc=0
if enable_task_timer ci job; then fail 'failed timer start cleared the old disable journal'; fi
[[ -f "$task_state_root/ci/job.disable-pending" ]] || fail 'failed timer start lost the old disable journal'
pass 'failed task enable preserves the prior disable journal'

start_rc=0
mock_active_state=active
enable_task_timer ci job || fail 'verified task enable did not clear the stale disable journal'
[[ ! -e "$task_state_root/ci/job.disable-pending" ]] || fail 'verified task enable retained the stale disable journal'
pass 'verified task enable supersedes stale disable intent'

touch "$task_state_root/ci/job.disable-pending"
unit_owned_result=false
if reconcile_pending_task_disables; then fail 'foreign timer ownership was accepted'; fi
[[ -f "$task_state_root/ci/job.disable-pending" ]] || fail 'ownership conflict removed pending marker'
pass 'foreign timer ownership conflict is preserved for operator review'

mkdir -p "$task_state_root/other"
touch "$task_state_root/ci/job.disable-pending" "$task_state_root/other/backup.disable-pending"
inventory=$(list_pending_task_disables) || fail 'pending marker inventory failed'
[[ $inventory == $'ci\tjob\nother\tbackup' ]] || fail "unexpected pending marker inventory: $inventory"
mkdir -p "$task_state_root/limit"
for index in $(seq 1 33); do printf -v suffix '%02d' "$index"; touch "$task_state_root/limit/pending-$suffix.disable-pending"; done
bounded_inventory=$(list_pending_task_disables) || fail 'bounded pending marker inventory failed'
[[ $(printf '%s\n' "$bounded_inventory" | wc -l) -eq 33 && $(printf '%s\n' "$bounded_inventory" | tail -n 1) == __more__ ]] || fail 'pending marker inventory did not signal its 32-item bound'
rm -rf -- "$task_state_root/limit"
unit_owned_result=true
stop_rc=0; show_rc=0; mock_active_state=inactive; disable_rc=0; reload_rc=0
mock_enabled_state=disabled; enabled_rc=1
reconcile_pending_task_disables ci job || fail 'scoped marker reconciliation failed'
[[ ! -e "$task_state_root/ci/job.disable-pending" && -e "$task_state_root/other/backup.disable-pending" ]] || fail 'scoped reconciliation changed another site marker'
pass 'pending marker inventory is read-only and reconciliation is site scoped'
