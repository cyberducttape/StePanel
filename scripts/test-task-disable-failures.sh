#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "${tmp:?}"' EXIT

sed -n '/^task_state_dir() {$/,/^}$/p; /^task_systemd_property() {$/,/^}$/p; /^task_stop_verified_unit() {$/,/^}$/p; /^task_stop_timer_and_service() {$/,/^}$/p; /^disable_task_timer() {$/,/^}$/p; /^task_verify_timer_removed() {$/,/^}$/p; /^enable_task_timer() {$/,/^}$/p; /^list_pending_task_disables() {$/,/^}$/p; /^reconcile_pending_task_disables() {$/,/^}$/p' \
  "$root/deploy/integrations/stepanel-appctl" > "$tmp/functions.sh"
# shellcheck disable=SC1091
source "$tmp/functions.sh"

task_state_root="$tmp/tasks"
task_systemd_unit_dir="$tmp/units"
task_systemd_runtime_unit_dir="$tmp/run-systemd"
task_site_lock_root="$tmp/site-locks"
mkdir -p "$task_site_lock_root"
mkdir -p "$task_systemd_unit_dir"
mkdir -p "$task_systemd_runtime_unit_dir"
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
lock_depth=0
systemd_lock() { lock_depth=$((lock_depth + 1)); }
systemd_unlock() { lock_depth=$((lock_depth - 1)); }
fail_enable_link_remove=0
fail_enable_link_sync=0
enable_link_sync_calls=0
sync() {
  local path
  for path in "$@"; do
    if [[ $path == "$task_systemd_unit_dir/timers.target.wants" ||
          $path == "$task_systemd_runtime_unit_dir/timers.target.wants" ]]; then
      enable_link_sync_calls=$((enable_link_sync_calls + 1))
      if (( fail_enable_link_sync )); then
        fail_enable_link_sync=0
        return 73
      fi
    fi
  done
  command sync "$@"
}
rm() {
  local path
  for path in "$@"; do
    if (( fail_enable_link_remove )) &&
       [[ $path == "$task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer" ||
          $path == "$task_systemd_runtime_unit_dir/timers.target.wants/stepanel-task-ci-job.timer" ]]; then
      fail_enable_link_remove=0
      return 73
    fi
  done
  command rm "$@"
}

stop_rc=0
show_rc=0
mock_active_state=inactive
disable_rc=0
reload_rc=0
mock_absent_disable_fails=0
mock_reload_unloads_absent=0
reload_calls=0
mock_enabled_state=disabled
enabled_rc=1
start_rc=0
mock_load_state=loaded
mock_show_snapshot_rc=0
mock_post_reload_inspection_fail=0
stop_changes_state=0
stop_calls=0
reset_failed_rc=0
reset_failed_calls=0
reset_failed_unloads=0
systemctl() {
  case "$1" in
    stop)
      stop_calls=$((stop_calls + 1))
      if (( stop_rc == 0 && stop_changes_state )); then mock_active_state=inactive; fi
      return "$stop_rc" ;;
    reset-failed)
      reset_failed_calls=$((reset_failed_calls + 1))
      (( reset_failed_rc == 0 )) || return "$reset_failed_rc"
      mock_active_state=inactive
      if (( reset_failed_unloads )); then
        mock_load_state=not-found
        mock_fragment_path=''
        mock_description=''
      fi
      return 0 ;;
    start) return "$start_rc" ;;
    show)
      if [[ " $* " == *' --property=LoadState '* ]]; then
        if (( mock_post_reload_inspection_fail )) && [[ $mock_load_state == not-found ]]; then
          mock_post_reload_inspection_fail=0
          return 1
        fi
        (( mock_show_snapshot_rc == 0 )) || return "$mock_show_snapshot_rc"
        mock_fragment_path=${mock_fragment_path:-$task_systemd_unit_dir/$2}
        if [[ $2 == *.timer ]]; then
          mock_description=${mock_description:-'StePanel scheduled task timer ci/job'}
        else
          mock_description=${mock_description:-'StePanel scheduled task ci/job'}
        fi
        printf 'LoadState=%s\nActiveState=%s\nFragmentPath=%s\nDescription=%s\n' \
          "$mock_load_state" "$mock_active_state" "$mock_fragment_path" "$mock_description"
      else
        printf '%s\n' "$mock_active_state"
      fi
      return "$show_rc" ;;
    --no-reload)
      if (( mock_absent_disable_fails )) && [[ ! -e $task_systemd_unit_dir/stepanel-task-ci-job.timer ]]; then
        echo 'Failed to disable unit: Unit file stepanel-task-ci-job.timer does not exist.' >&2
        return 1
      fi
      return "$disable_rc" ;;
    daemon-reload)
      reload_calls=$((reload_calls + 1))
      if (( reload_rc == 0 && mock_reload_unloads_absent )) && [[ ! -e $task_systemd_unit_dir/stepanel-task-ci-job.timer ]]; then
        mock_load_state=not-found
        mock_active_state=inactive
        mock_fragment_path=''
        mock_description=''
      fi
      return "$reload_rc" ;;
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
mock_load_state=not-found
mock_fragment_path=''
mock_description=''
mock_enabled_state='Failed to get unit file state: No such file or directory'
enabled_rc=1
disable_task_timer ci job || fail 'already absent timer was rejected'
pass 'absent timer is idempotently disabled when systemd reports its unloaded state'

touch "$pending"
mock_show_snapshot_rc=1
if disable_task_timer ci job; then fail 'systemd inspection failure for an absent timer was reported as disabled'; fi
[[ -f $pending ]] || fail 'systemd inspection failure cleared the absent timer journal'
mock_show_snapshot_rc=0
pass 'an unavailable systemd inventory keeps absent timer disable pending'

touch "$pending"
mock_load_state=loaded
mock_fragment_path="$task_systemd_unit_dir/stepanel-task-ci-job.timer"
mock_description='StePanel scheduled task timer ci/job'
mock_active_state=active
stop_changes_state=1
mock_enabled_state=disabled
enabled_rc=1
mkdir -p "$task_systemd_unit_dir/timers.target.wants"
ln -s ../stepanel-task-ci-job.timer "$task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer"
stop_calls_before=$stop_calls
mock_absent_disable_fails=1
mock_reload_unloads_absent=1
reloads_before=$reload_calls
disable_task_timer ci job || fail 'an absent but loaded managed timer did not recover to disabled'
[[ $stop_calls == $((stop_calls_before + 1)) && $reload_calls == $((reloads_before + 1)) && ! -e $pending ]] ||
  fail 'a loaded managed timer was not stopped, unloaded, and reconciled'
[[ ! -e $task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer &&
   ! -L $task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer ]] ||
  fail 'verified stale timer enable link survived recovery'
mock_absent_disable_fails=0
mock_reload_unloads_absent=0
mock_load_state=not-found
mock_fragment_path=''
mock_description=''
mock_active_state=inactive
stop_changes_state=0
pass 'an absent but loaded StePanel timer is stopped and disabled before clearing recovery state'

prepare_absent_loaded_timer() {
  rm -f -- "$task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer" \
    "$task_systemd_runtime_unit_dir/timers.target.wants/stepanel-task-ci-job.timer"
  mkdir -p "$task_systemd_unit_dir/timers.target.wants"
  touch "$pending"
  mock_load_state=loaded
  mock_fragment_path="$task_systemd_unit_dir/stepanel-task-ci-job.timer"
  mock_description='StePanel scheduled task timer ci/job'
  mock_active_state=inactive
  mock_reload_unloads_absent=1
  mock_absent_disable_fails=1
  ln -s ../stepanel-task-ci-job.timer "$task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer"
}
assert_absent_loaded_failure_recovers() {
  local failure=$1 syncs_before_retry
  prepare_absent_loaded_timer
  case "$failure" in
    remove) fail_enable_link_remove=1 ;;
    sync) fail_enable_link_sync=1 ;;
    reload) reload_rc=1 ;;
    inspect) mock_post_reload_inspection_fail=1 ;;
  esac
  if disable_task_timer ci job; then fail "absent timer $failure failure was reported as success"; fi
  [[ -f $pending ]] || fail "absent timer $failure failure cleared its journal"
  [[ $lock_depth == 0 ]] || fail "absent timer $failure failure left the systemd lock held"
  syncs_before_retry=$enable_link_sync_calls
  fail_enable_link_remove=0
  fail_enable_link_sync=0
  reload_rc=0
  mock_post_reload_inspection_fail=0
  disable_task_timer ci job || fail "absent timer did not recover after $failure failure"
  [[ ! -e $pending && ! -L $pending && $lock_depth == 0 ]] ||
    fail "absent timer retry after $failure failure did not clear state and release the lock"
  if [[ $failure == sync ]]; then
    [[ $enable_link_sync_calls -gt $syncs_before_retry ]] ||
      fail 'absent timer retry did not sync the link directory after the link was already removed'
  fi
  pass "absent timer cleanup recovers after injected $failure failure"
}
assert_absent_loaded_failure_recovers remove
assert_absent_loaded_failure_recovers sync
assert_absent_loaded_failure_recovers reload
assert_absent_loaded_failure_recovers inspect

prepare_absent_loaded_timer
rm -f -- "$task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer"
mkdir -p "$task_systemd_runtime_unit_dir/timers.target.wants"
ln -s "$task_systemd_unit_dir/stepanel-task-ci-job.timer" \
  "$task_systemd_runtime_unit_dir/timers.target.wants/stepanel-task-ci-job.timer"
disable_task_timer ci job || fail 'runtime-only absent timer enable link did not recover'
[[ ! -e $task_systemd_runtime_unit_dir/timers.target.wants/stepanel-task-ci-job.timer &&
   ! -L $task_systemd_runtime_unit_dir/timers.target.wants/stepanel-task-ci-job.timer &&
   ! -e $pending && $lock_depth == 0 ]] || fail 'runtime-only enable link or recovery journal survived disable'
pass 'runtime-only enable link for absent timer is removed and reconciled'

touch "$pending"
mock_load_state=loaded
mock_fragment_path="$task_systemd_unit_dir/stepanel-task-ci-job.timer"
mock_description='StePanel scheduled task timer ci/job'
mock_active_state=inactive
ln -s ../stepanel-task-ci-other.timer "$task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer"
if disable_task_timer ci job; then fail 'an unexpected enable link target was removed for an absent timer'; fi
[[ -L $task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer && -f $pending ]] ||
  fail 'unexpected enable link was not preserved with pending reconciliation'
rm -f -- "$task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer"
mock_load_state=not-found
mock_fragment_path=''
mock_description=''
mock_active_state=inactive
rm -f -- "$pending"
pass 'an unexpected enable link for an absent timer is preserved for operator review'

touch "$pending"
mock_load_state=loaded
mock_fragment_path="$task_systemd_unit_dir/stepanel-task-foreign.timer"
mock_description='Foreign scheduled task'
mock_active_state=active
stop_calls_before=$stop_calls
if disable_task_timer ci job; then fail 'a foreign loaded timer was treated as an absent StePanel timer'; fi
[[ -f $pending && $stop_calls == "$stop_calls_before" ]] || fail 'foreign loaded timer was stopped or its journal was cleared'
mock_load_state=not-found
mock_fragment_path=''
mock_description=''
mock_active_state=inactive
rm -f -- "$pending"
pass 'a foreign loaded timer is preserved with its pending marker'

mock_load_state=loaded
mock_fragment_path="$task_systemd_unit_dir/stepanel-task-ci-job.service"
mock_description='StePanel scheduled task ci/job'
mock_active_state=active
stop_changes_state=1
stop_calls_before=$stop_calls
task_stop_verified_unit stepanel-task-ci-job.service 'StePanel scheduled task ci/job' ||
  fail 'an absent but loaded managed task service did not stop'
[[ $stop_calls == $((stop_calls_before + 1)) && $mock_active_state == inactive ]] ||
  fail 'an absent loaded task service was not verified inactive'
pass 'task deletion can stop an absent but loaded StePanel service before removing task data'

mock_active_state=failed
stop_changes_state=0
reset_failed_rc=0
reset_failed_before=$reset_failed_calls
task_stop_verified_unit stepanel-task-ci-job.service 'StePanel scheduled task ci/job' ||
  fail 'an identity-verified failed task service did not reset to inactive'
[[ $reset_failed_calls == $((reset_failed_before + 1)) && $mock_active_state == inactive ]] ||
  fail 'failed task service was not reset and verified inactive'
pass 'task deletion resets a failed but identity-verified loaded service before cleanup'

mock_active_state=failed
reset_failed_unloads=1
task_stop_verified_unit stepanel-task-ci-job.service 'StePanel scheduled task ci/job' ||
  fail 'a failed but identity-verified unit that unloaded after reset was not accepted as stopped'
[[ $mock_load_state == not-found && $mock_active_state == inactive ]] ||
  fail 'post-reset unloaded unit did not remain not-found and inactive'
pass 'task deletion accepts a verified failed unit unloaded by reset-failed'
reset_failed_unloads=0
mock_load_state=loaded
mock_fragment_path="$task_systemd_unit_dir/stepanel-task-ci-job.service"
mock_description='StePanel scheduled task ci/job'

mock_active_state=failed
reset_failed_rc=1
if task_stop_verified_unit stepanel-task-ci-job.service 'StePanel scheduled task ci/job'; then
  fail 'failed-state reset failure was reported as successful task stop'
fi
[[ $mock_active_state == failed ]] || fail 'failed-state reset error changed the fixture state'
pass 'task deletion preserves artifacts when failed-state reset fails'
reset_failed_rc=0

(
  timer_active=1
  stop_order=()
  task_stop_verified_unit() {
    stop_order+=("$1")
    if [[ $1 == *.timer ]]; then
      timer_active=0
      return 0
    fi
    [[ $timer_active == 0 ]] || return 1
    return 0
  }
  task_stop_timer_and_service ci job || fail 'timer-first task shutdown failed'
  [[ ${stop_order[*]} == 'stepanel-task-ci-job.timer stepanel-task-ci-job.service' ]] ||
    fail "task units were stopped in the wrong order: ${stop_order[*]}"
) || fail 'scheduled task service was not protected from timer reactivation'
pass 'task deletion stops the timer before the service to prevent expiry races'

mock_fragment_path="$task_systemd_unit_dir/stepanel-task-other-job.service"
mock_description='StePanel scheduled task other/job'
mock_active_state=active
stop_calls_before=$stop_calls
if task_stop_verified_unit stepanel-task-ci-job.service 'StePanel scheduled task ci/job'; then
  fail 'task deletion accepted another task service loaded under the requested unit name'
fi
[[ $stop_calls == "$stop_calls_before" && $mock_active_state == active ]] ||
  fail 'task deletion stopped a service with an identity mismatch'
pass 'task deletion preserves a loaded service whose unit identity does not match'
mock_load_state=not-found
mock_fragment_path=''
mock_description=''
mock_active_state=inactive
stop_changes_state=0
task_verify_timer_removed stepanel-task-ci-job.timer ||
  fail 'an unloaded inactive timer was not accepted after task deletion'
pass 'removed timer verification accepts systemd not-found/inactive without parsing localized is-enabled output'
mock_load_state=loaded
mock_fragment_path="$task_systemd_unit_dir/stepanel-task-ci-job.timer"
mock_description='StePanel scheduled task timer ci/job'
if task_verify_timer_removed stepanel-task-ci-job.timer; then
  fail 'removed timer verification accepted a still-loaded unit'
fi
mock_load_state=not-found
mock_fragment_path=''
mock_description=''
mkdir -p "$task_systemd_unit_dir/timers.target.wants"
ln -s "$task_systemd_unit_dir/stepanel-task-ci-job.timer" \
  "$task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer"
if task_verify_timer_removed stepanel-task-ci-job.timer; then
  fail 'removed timer verification accepted a leftover enable link'
fi
rm -f -- "$task_systemd_unit_dir/timers.target.wants/stepanel-task-ci-job.timer"
pass 'removed timer verification rejects stale manager state and residual enable links'
grep -Fq 'task_verify_timer_removed "$timer" || exit 1' "$root/deploy/integrations/stepanel-appctl" ||
  fail 'task deletion does not verify absent timer state from systemd and both enable-link directories'
pass 'task deletion uses authoritative removed-timer verification after daemon-reload'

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

grep -Fq 'task_stop_verified_unit "$unit" "StePanel scheduled task $site/$name"' "$root/deploy/integrations/stepanel-appctl" ||
  fail 'task deletion does not verify a missing-but-loaded service unit before removing artifacts'
grep -Fq 'task_stop_verified_unit "$timer" "StePanel scheduled task timer $site/$name"' "$root/deploy/integrations/stepanel-appctl" ||
  fail 'task deletion does not verify a missing-but-loaded timer unit before removing artifacts'
pass 'task deletion checks loaded systemd service and timer identity even when unit files disappeared'

missing_file_recovery=$(sed -n '/# Keep the timer active while its file is removed/,/# Deletion above deliberately removed/p' "$root/deploy/lab/task-safeguards-smoke.sh")
grep -Fq "apply_task dHJ1ZQ== run_once '' 1" <<< "$missing_file_recovery" ||
  fail 'missing-file smoke does not create an active timer before removing its unit file'
grep -Fq 'apply_task dHJ1ZQ==' <(sed -n '/# Deletion above deliberately removed/,/if "\$appctl" task-validate/p' "$root/deploy/lab/task-safeguards-smoke.sh") ||
  fail 'missing-file smoke does not recreate the task before subsequent history checks'
pass 'missing-file smoke exercises an active timer and recreates the deleted task'
