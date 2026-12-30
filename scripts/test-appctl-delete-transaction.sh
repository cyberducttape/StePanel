#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
helper=$root/deploy/integrations/stepanel-appctl
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "appctl delete transaction test: $*" >&2; exit 1; }
rm() {
  command rm "$@"
  if [[ ${4:-} == "${committed_stage:-}/item.0" ]]; then
    : >"$work/committed-cleanup-interrupted"
    while :; do sleep 0.01; done
  fi
}

awk '/^delete_site_dropins_are_managed\(\)/,/^}/; /^site_unit_description\(\)/,/^}/; /^delete_site_unit_files\(\)/,/^}/; /^rollback_site_units\(\)/,/^}/; /^site_deletion_path_is_valid\(\)/,/^}/; /^remove_empty_site_unit_stage\(\)/,/^}/; /^cleanup_committed_site_unit_stage\(\)/,/^}/; /^recover_site_unit_deletion\(\)/,/^}/; /^delete_site_unit_services\(\)/,/^}/' "$helper" >"$work/delete.sh"
grep -q '^delete_site_unit_services()' "$work/delete.sh" || fail 'site deletion lifecycle helper is missing'
grep -q '^delete_site_unit_files()' "$work/delete.sh" || fail 'transactional site unit removal helper is missing'
grep -q '^recover_site_unit_deletion()' "$work/delete.sh" || fail 'interrupted site unit removal recovery helper is missing'
grep -q 'delete_site_unit_services systemctl stop_units disable_units task_service_units' "$helper" || fail 'site deletion does not use checked lifecycle helper'
grep -q 'task_description=$(site_unit_description "$site" "$task_service")' "$helper" || fail 'task service ownership does not strip the timer suffix'
if grep -qE 'rm -rf --? "/etc/systemd/system/\$unit\.d"' "$helper"; then
  fail 'site deletion recursively removes unit drop-in directories'
fi
grep -q 'delete_site_dropins_are_managed /etc/systemd/system' "$helper" || fail 'site deletion does not verify drop-in ownership'
if grep -qF 'unit_owned "/etc/systemd/system/$site_slice" "StePanel resource boundary for $site" && rm -f' "$helper"; then
  fail 'site slice removal can ignore ownership or filesystem errors'
fi
grep -qF 'site resource boundary ownership is unclear; preserving $site_slice_file' "$helper" || fail 'site slice ownership is not validated before service stop'
grep -qF 'delete_site_unit_files /etc/systemd/system "$site" systemctl delete_units' "$helper" || fail 'site deletion does not use transactional unit removal'

unit_owned() { [[ -f $1 && ! -L $1 ]] && grep -qxF -- "Description=$2" "$1"; }
slice_component() { printf '%s' "${1//-/\\x2d}"; }

state=$work/manager
mkdir -p "$work/systemd/stepanel-app-demo.service.d"
for unit in stepanel-app-demo.service stepanel-worker-demo-queue.service stepanel-task-demo-nightly.timer stepanel-task-demo-nightly.service; do
  printf 'active\n' >"$state.$unit.active"
done
printf 'active\n' >"$state.stepanel-task-demo-nightly.timer.active"
printf 'inactive\n' >"$state.stepanel-task-demo-nightly.service.active"
for unit in stepanel-app-demo.service stepanel-worker-demo-queue.service stepanel-task-demo-nightly.timer; do
  printf 'enabled\n' >"$state.$unit.enabled"
done

cat >"$work/systemctl" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
state=$DELETE_TEST_MANAGER
op=$1
shift
case $op in
  show)
    unit=$1
    case " $* " in
      *' --property=Slice '*|*' -p Slice '*) printf '%s\n' stepanel-site-demo.slice; exit 0 ;;
    esac
    [[ -f $state.$unit.active ]] || { echo "Unit $unit not found" >&2; exit 4; }
    value=$(<"$state.$unit.active")
    printf 'ActiveState=%s\nMainPID=%s\n' "$value" "$([[ $value == active ]] && echo 4242 || echo 0)"
    ;;
  is-enabled)
    unit=$1
    [[ -f $state.$unit.enabled ]] || { echo 'not-found'; exit 1; }
    value=$(<"$state.$unit.enabled")
    echo "$value"
    [[ $value == enabled ]]
    ;;
  stop)
    if [[ ${DELETE_TEST_FAIL_STOP:-} ]]; then echo 'injected stop failure' >&2; exit 1; fi
    if [[ ${DELETE_TEST_REMAIN_ACTIVE:-} ]]; then exit 0; fi
    for unit in "$@"; do [[ ! -f $state.$unit.active ]] || printf 'inactive\n' >"$state.$unit.active"; done
    ;;
  start)
    if [[ ${DELETE_TEST_FAIL_START:-} ]]; then echo 'injected restart failure' >&2; exit 1; fi
    if [[ ${DELETE_TEST_FAIL_START_ONCE:-} && ! -e $state.start-failed ]]; then
      : >"$state.start-failed"
      echo 'injected one-time restart failure' >&2
      exit 1
    fi
    if [[ ${DELETE_TEST_START_NOOP:-} ]]; then exit 0; fi
    for unit in "$@"; do printf 'active\n' >"$state.$unit.active"; done
    ;;
  --no-reload)
    action=$1
    shift
    if [[ $action == disable && ${DELETE_TEST_FAIL_DISABLE:-} ]]; then echo 'injected disable failure' >&2; exit 1; fi
    for unit in "$@"; do printf '%s\n' "$([[ $action == enable ]] && echo enabled || echo disabled)" >"$state.$unit.enabled"; done
    ;;
  daemon-reload)
    if [[ ${DELETE_TEST_FAIL_FILE_RELOAD_ONCE:-} && ! -e $state.file-reload-failed ]]; then
      : >"$state.file-reload-failed"
      echo 'injected post-removal reload failure' >&2
      exit 1
    fi
    if [[ ${DELETE_TEST_FAIL_RELOAD_ONCE:-} && ! -e $state.reload-failed ]]; then
      : >"$state.reload-failed"
      echo 'injected transient reload failure' >&2
      exit 1
    fi
    if [[ ${DELETE_TEST_FAIL_RELOAD:-} ]]; then echo 'injected reload failure' >&2; exit 1; fi
    ;;
  *) echo "unexpected systemctl operation: $op $*" >&2; exit 64 ;;
esac
MOCK
chmod 0700 "$work/systemctl"
export DELETE_TEST_MANAGER=$state
systemd_lock() { :; }
systemd_unlock() { :; }

unit_root=$work/systemd
cat >"$unit_root/stepanel-app-demo.service" <<'UNIT'
[Unit]
Description=StePanel Node app demo
[Service]
ExecStart=/bin/sleep 1000
[Install]
WantedBy=multi-user.target
UNIT
cat >"$unit_root/stepanel-app-demo.service.d/50-stepanel-slice.conf" <<'DROPIN'
[Service]
Slice=stepanel-site-demo.slice
DROPIN
cat >"$unit_root/stepanel-app-demo.service.d/40-stepanel-env.conf" <<'DROPIN'
[Service]
EnvironmentFile=
ExecStart=
ExecStart=/usr/local/lib/stepanel/env-exec /etc/stepanel/environment/demo.env /usr/bin/node server.js
DROPIN

# shellcheck source=/dev/null
. "$work/delete.sh"
[[ $(site_unit_description demo stepanel-app-demo.service) == 'StePanel Node app demo' ]] || fail 'Node unit ownership description mismatch'
[[ $(site_unit_description demo stepanel-task-demo-nightly.service) == 'StePanel scheduled task demo/nightly' ]] || fail 'task unit ownership description mismatch'
site_deletion_path_is_valid "$work/systemd" demo "$work/systemd/stepanel-account-hosting\\x2dgroup-site-demo.slice" || fail 'account-owned site slice path was rejected by the deletion journal validator'
if site_deletion_path_is_valid "$work/systemd" demo "$work/systemd/stepanel-site-another.slice"; then fail 'another site slice was accepted by the deletion journal validator'; fi
if site_unit_description demo stepanel-app-foreign.service >/dev/null; then fail 'foreign unit name was accepted'; fi
delete_site_dropins_are_managed "$unit_root" demo stepanel-app-demo.service "$work/systemctl" || fail 'exact StePanel drop-ins were not recognized'

slice_path=$unit_root/stepanel-site-demo.slice
printf 'Description=StePanel resource boundary for demo\n' >"$slice_path"
# shellcheck disable=SC2034
units_for_delete=(stepanel-app-demo.service)
# shellcheck disable=SC2034
transaction_running=(stepanel-app-demo.service)
# shellcheck disable=SC2034
transaction_enabled=(stepanel-app-demo.service)
printf 'active\n' >"$state.stepanel-app-demo.service.active"
printf 'enabled\n' >"$state.stepanel-app-demo.service.enabled"
mv_count=0
mv_failed=0
mv() {
  mv_count=$((mv_count + 1))
  if [[ ${DELETE_TEST_FAIL_FILE_MOVE_AT:-0} == "$mv_count" && $mv_failed == 0 ]]; then
    mv_failed=1
    return 1
  fi
  command mv "$@"
}
move_rollback_log=$work/move-transaction.log
if DELETE_TEST_FAIL_FILE_MOVE_AT=2 delete_site_unit_files "$unit_root" demo "$work/systemctl" units_for_delete transaction_running transaction_enabled stepanel-site-demo.slice 2>"$move_rollback_log"; then
  fail 'unit staging rename failure returned success'
fi
unset -f mv
[[ -f $unit_root/stepanel-app-demo.service && -f $unit_root/stepanel-app-demo.service.d/40-stepanel-env.conf && -f $unit_root/stepanel-app-demo.service.d/50-stepanel-slice.conf && -f $slice_path ]] || fail 'paths were not restored after a staging rename failure'
[[ $(<"$state.stepanel-app-demo.service.active") == active && $(<"$state.stepanel-app-demo.service.enabled") == enabled ]] || fail 'service availability was not restored after a staging rename failure'
if compgen -G "$unit_root/.stepanel-delete-demo.*" >/dev/null; then
  fail 'staging rename rollback left transaction files behind'
fi

sync() {
  if [[ ${DELETE_TEST_FAIL_STAGE_SYNC_ONCE:-} && ! -e $work/sync-failed ]]; then
    : >"$work/sync-failed"
    return 1
  fi
  command sync "$@"
}
if DELETE_TEST_FAIL_STAGE_SYNC_ONCE=1 delete_site_unit_files "$unit_root" demo "$work/systemctl" units_for_delete transaction_running transaction_enabled stepanel-site-demo.slice; then
  fail 'staged-directory sync failure returned success'
fi
unset -f sync
[[ -f $unit_root/stepanel-app-demo.service && -f $unit_root/stepanel-app-demo.service.d/40-stepanel-env.conf && -f $unit_root/stepanel-app-demo.service.d/50-stepanel-slice.conf && -f $slice_path ]] || fail 'paths were not restored after staged-directory sync failure'
[[ $(<"$state.stepanel-app-demo.service.active") == active && $(<"$state.stepanel-app-demo.service.enabled") == enabled ]] || fail 'service availability was not restored after staged-directory sync failure'
if compgen -G "$unit_root/.stepanel-delete-demo.*" >/dev/null; then
  fail 'staged-directory sync rollback left transaction files behind'
fi

if DELETE_TEST_FAIL_FILE_RELOAD_ONCE=1 delete_site_unit_files "$unit_root" demo "$work/systemctl" units_for_delete transaction_running transaction_enabled stepanel-site-demo.slice; then
  fail 'post-removal daemon-reload failure returned success'
fi
[[ $(<"$unit_root/stepanel-app-demo.service") == *'Description=StePanel Node app demo'* ]] || fail 'unit file was not restored after reload failure'
[[ -f $unit_root/stepanel-app-demo.service.d/40-stepanel-env.conf && -f $unit_root/stepanel-app-demo.service.d/50-stepanel-slice.conf ]] || fail 'drop-in directory was not restored after reload failure'
[[ $(<"$slice_path") == 'Description=StePanel resource boundary for demo' ]] || fail 'site slice was not restored after failed transaction'
[[ $(<"$state.stepanel-app-demo.service.active") == active && $(<"$state.stepanel-app-demo.service.enabled") == enabled ]] || fail 'service availability was not restored after reload failure'
if compgen -G "$unit_root/.stepanel-delete-demo.*" >/dev/null; then
  fail 'completed rollback left transaction files behind'
fi
printf 'Description=StePanel resource boundary for demo\n' >"$slice_path"

# A service restart failure during rollback must keep a durable recovery
# journal so the next delete invocation can restore availability.
printf 'inactive\n' >"$state.stepanel-app-demo.service.active"
printf 'disabled\n' >"$state.stepanel-app-demo.service.enabled"
command rm -f -- "$state.start-failed" "$state.file-reload-failed"
rollback_log=$work/file-rollback-runtime-failure.log
if DELETE_TEST_FAIL_FILE_RELOAD_ONCE=1 DELETE_TEST_FAIL_START_ONCE=1 delete_site_unit_files \
  "$unit_root" demo "$work/systemctl" units_for_delete transaction_running transaction_enabled stepanel-site-demo.slice \
  2>"$rollback_log"; then
  fail 'unit-file rollback service restart failure returned success'
fi
grep -q 'site service rollback is incomplete' "$rollback_log" || fail 'unit-file rollback service failure was not reported'
rollback_stage=$(find "$unit_root" -maxdepth 1 -type d -name '.stepanel-delete-demo.*' -print -quit)
[[ -n $rollback_stage && -f $rollback_stage/manifest ]] || fail 'unit-file rollback discarded its recovery journal after service restart failure'
recover_site_unit_deletion "$unit_root" demo "$work/systemctl" || fail 'retained unit-file rollback journal did not recover on retry'
retry_active=$(<"$state.stepanel-app-demo.service.active")
retry_enabled=$(<"$state.stepanel-app-demo.service.enabled")
[[ $retry_active == active && $retry_enabled == enabled ]] || fail "retry did not restore service availability after unit-file rollback failure (active=$retry_active, enabled=$retry_enabled)"
[[ ! -e $rollback_stage ]] || fail 'successful unit-file rollback retry left its journal behind'
command rm -f -- "$state.start-failed"
printf 'active\n' >"$state.stepanel-app-demo.service.active"
printf 'enabled\n' >"$state.stepanel-app-demo.service.enabled"

# A failed directory sync after restoring unit paths must keep the journal.
printf 'inactive\n' >"$state.stepanel-app-demo.service.active"
printf 'disabled\n' >"$state.stepanel-app-demo.service.enabled"
command rm -f -- "$state.file-reload-failed"
sync_count=0
sync() {
  sync_count=$((sync_count + 1))
  if [[ $sync_count == 3 ]]; then return 1; fi
  command sync "$@"
}
rollback_log=$work/file-rollback-sync-failure.log
if DELETE_TEST_FAIL_FILE_RELOAD_ONCE=1 delete_site_unit_files \
  "$unit_root" demo "$work/systemctl" units_for_delete transaction_running transaction_enabled stepanel-site-demo.slice \
  2>"$rollback_log"; then
  fail 'restored unit directory sync failure returned success'
fi
grep -q 'could not make restored site unit paths durable' "$rollback_log" || fail 'restored unit directory sync failure was not reported'
rollback_stage=$(find "$unit_root" -maxdepth 1 -type d -name '.stepanel-delete-demo.*' -print -quit)
[[ -n $rollback_stage && -f $rollback_stage/manifest ]] || fail 'restored unit directory sync failure discarded its journal'
unset -f sync
recover_site_unit_deletion "$unit_root" demo "$work/systemctl" || fail 'unit directory sync failure journal did not recover on retry'
[[ $(<"$state.stepanel-app-demo.service.active") == active && $(<"$state.stepanel-app-demo.service.enabled") == enabled ]] || fail 'sync failure retry did not restore service availability'
[[ ! -e $rollback_stage ]] || fail 'sync failure recovery left its journal behind'
printf 'active\n' >"$state.stepanel-app-demo.service.active"
printf 'enabled\n' >"$state.stepanel-app-demo.service.enabled"

printf 'operator override\n' >"$unit_root/stepanel-app-demo.service.d/99-operator.conf"
if delete_site_dropins_are_managed "$unit_root" demo stepanel-app-demo.service "$work/systemctl"; then
  fail 'an operator drop-in was accepted as StePanel-owned'
fi
[[ $(<"$unit_root/stepanel-app-demo.service.d/99-operator.conf") == 'operator override' ]] || fail 'operator drop-in changed during validation'
command rm -f -- "$unit_root/stepanel-app-demo.service.d/99-operator.conf"
printf '[Service]\nSlice=stepanel-site-other.slice\n' >"$unit_root/stepanel-app-demo.service.d/50-stepanel-slice.conf"
if delete_site_dropins_are_managed "$unit_root" demo stepanel-app-demo.service "$work/systemctl"; then
  fail 'modified StePanel slice drop-in was accepted'
fi
printf '[Service]\nSlice=stepanel-site-demo.slice\n' >"$unit_root/stepanel-app-demo.service.d/50-stepanel-slice.conf"
printf 'external operator data\n' >"$work/operator-dropin"
mv "$unit_root/stepanel-app-demo.service.d/50-stepanel-slice.conf" "$work/managed-slice-dropin"
ln -s "$work/operator-dropin" "$unit_root/stepanel-app-demo.service.d/50-stepanel-slice.conf"
if delete_site_dropins_are_managed "$unit_root" demo stepanel-app-demo.service "$work/systemctl"; then
  fail 'symlinked unit drop-in was accepted'
fi
[[ $(<"$work/operator-dropin") == 'external operator data' ]] || fail 'symlink validation touched external data'
command rm "$unit_root/stepanel-app-demo.service.d/50-stepanel-slice.conf"
mv "$work/managed-slice-dropin" "$unit_root/stepanel-app-demo.service.d/50-stepanel-slice.conf"

# shellcheck disable=SC2034
stop_units=(stepanel-app-demo.service stepanel-worker-demo-queue.service stepanel-task-demo-nightly.timer stepanel-task-demo-nightly.service)
# shellcheck disable=SC2034
disable_units=(stepanel-app-demo.service stepanel-worker-demo-queue.service stepanel-task-demo-nightly.timer)
# shellcheck disable=SC2034
task_service_units=(stepanel-task-demo-nightly.service)
# shellcheck disable=SC2034
previously_running=()
# shellcheck disable=SC2034
previously_enabled=()
if DELETE_TEST_FAIL_STOP=1 delete_site_unit_services "$work/systemctl" stop_units disable_units task_service_units previously_running previously_enabled; then
  fail 'failed systemctl stop returned success'
fi
[[ $(<"$state.stepanel-app-demo.service.active") == active && $(<"$state.stepanel-worker-demo-queue.service.active") == active ]] || fail 'stop failure did not preserve active services'
[[ $(<"$state.stepanel-app-demo.service.enabled") == enabled ]] || fail 'stop failure changed enablement'

if DELETE_TEST_REMAIN_ACTIVE=1 delete_site_unit_services "$work/systemctl" stop_units disable_units task_service_units previously_running previously_enabled; then
  fail 'unit still active after stop returned success'
fi
[[ $(<"$state.stepanel-app-demo.service.active") == active && $(<"$state.stepanel-task-demo-nightly.timer.active") == active ]] || fail 'failed stop verification did not restore active units'

if DELETE_TEST_FAIL_DISABLE=1 delete_site_unit_services "$work/systemctl" stop_units disable_units task_service_units previously_running previously_enabled; then
  fail 'failed systemctl disable returned success'
fi
[[ $(<"$state.stepanel-app-demo.service.active") == active && $(<"$state.stepanel-worker-demo-queue.service.active") == active ]] || fail 'disable failure did not restore active services'
[[ $(<"$state.stepanel-task-demo-nightly.timer.active") == active ]] || fail 'disable failure did not restore the timer'
[[ $(<"$state.stepanel-app-demo.service.enabled") == enabled && $(<"$state.stepanel-task-demo-nightly.timer.enabled") == enabled ]] || fail 'disable failure did not restore unit enablement'

rollback_log=$work/rollback.log
if DELETE_TEST_FAIL_DISABLE=1 DELETE_TEST_START_NOOP=1 delete_site_unit_services "$work/systemctl" stop_units disable_units task_service_units previously_running previously_enabled 2>"$rollback_log"; then
  fail 'disable failure with an inactive restored service returned success'
fi
grep -q 'previously active site service stepanel-app-demo.service remains inactive after rollback' "$rollback_log" || fail 'rollback did not detect a service left inactive after systemctl start succeeded'
grep -q 'site service rollback is incomplete' "$rollback_log" || fail 'incomplete service restoration was not surfaced'
[[ $(<"$state.stepanel-app-demo.service.active") == inactive ]] || fail 'the start-noop fixture did not leave the service inactive'
printf 'active\n' >"$state.stepanel-app-demo.service.active"
printf 'active\n' >"$state.stepanel-worker-demo-queue.service.active"
printf 'active\n' >"$state.stepanel-task-demo-nightly.timer.active"

if DELETE_TEST_FAIL_RELOAD_ONCE=1 delete_site_unit_services "$work/systemctl" stop_units disable_units task_service_units previously_running previously_enabled; then
  fail 'failed systemd daemon-reload returned success'
fi
[[ $(<"$state.stepanel-app-demo.service.active") == active && $(<"$state.stepanel-task-demo-nightly.timer.active") == active ]] || fail 'reload failure did not restore active units'
[[ $(<"$state.stepanel-app-demo.service.enabled") == enabled && $(<"$state.stepanel-task-demo-nightly.timer.enabled") == enabled ]] || fail 'reload failure did not restore enablement'

printf 'active\n' >"$state.stepanel-task-demo-nightly.service.active"
if delete_site_unit_services "$work/systemctl" stop_units disable_units task_service_units previously_running previously_enabled; then
  fail 'active one-shot task was stopped as part of site deletion'
fi
[[ $(<"$state.stepanel-task-demo-nightly.service.active") == active ]] || fail 'active one-shot task state changed'
printf 'inactive\n' >"$state.stepanel-task-demo-nightly.service.active"

delete_site_unit_services "$work/systemctl" stop_units disable_units task_service_units previously_running previously_enabled
[[ $(<"$state.stepanel-app-demo.service.active") == inactive && $(<"$state.stepanel-worker-demo-queue.service.active") == inactive ]] || fail 'successful deletion did not stop app services'
[[ $(<"$state.stepanel-app-demo.service.enabled") == disabled && $(<"$state.stepanel-task-demo-nightly.timer.enabled") == disabled ]] || fail 'successful deletion did not disable unit links'
# shellcheck disable=SC2034
transaction_running=()
# shellcheck disable=SC2034
transaction_enabled=()
delete_site_unit_files "$unit_root" demo "$work/systemctl" units_for_delete transaction_running transaction_enabled stepanel-site-demo.slice || fail 'verified site unit transaction did not complete'
[[ ! -e $unit_root/stepanel-app-demo.service && ! -e $unit_root/stepanel-app-demo.service.d && ! -e $slice_path ]] || fail 'successful unit transaction left service configuration behind'
if compgen -G "$unit_root/.stepanel-delete-demo.*" >/dev/null; then
  fail 'successful unit transaction left private snapshots behind'
fi
# Kill after an atomic rename has moved one managed file. A second invocation
# must restore the file and the prior service state from the durable journal.
cat >"$unit_root/stepanel-app-demo.service" <<'UNIT'
[Unit]
Description=StePanel Node app demo
[Service]
ExecStart=/bin/sleep 1000
[Install]
WantedBy=multi-user.target
UNIT
printf 'Description=StePanel resource boundary for demo\n' >"$slice_path"
printf 'active\n' >"$state.stepanel-app-demo.service.active"
printf 'enabled\n' >"$state.stepanel-app-demo.service.enabled"
# shellcheck disable=SC2034
interrupted_units=(stepanel-app-demo.service)
# shellcheck disable=SC2034
interrupted_running=(stepanel-app-demo.service)
# shellcheck disable=SC2034
interrupted_enabled=(stepanel-app-demo.service)
stage_marker=$work/first-unit-staged
(
  mv() {
    command mv "$@"
    if [[ ${4:-} == "$unit_root"/.stepanel-delete-demo.*/item.0 ]]; then
      : >"$stage_marker"
      while :; do sleep 0.01; done
    fi
  }
  delete_site_unit_files "$unit_root" demo "$work/systemctl" interrupted_units interrupted_running interrupted_enabled stepanel-site-demo.slice
) &
interrupted_pid=$!
for ((attempt=0; attempt<500; attempt++)); do
  [[ -e $stage_marker ]] && break
  sleep 0.01
done
[[ -e $stage_marker ]] || fail 'interruption fixture never reached the first staged rename'
kill -KILL "$interrupted_pid" 2>/dev/null || fail 'could not interrupt staged site deletion'
wait "$interrupted_pid" 2>/dev/null || :
if ! recover_site_unit_deletion "$unit_root" demo "$work/systemctl"; then
  fail 'interrupted site unit deletion did not recover'
fi
[[ -f $unit_root/stepanel-app-demo.service && -f $slice_path ]] || fail 'interrupted deletion did not restore the original unit paths'
[[ $(<"$state.stepanel-app-demo.service.active") == active && $(<"$state.stepanel-app-demo.service.enabled") == enabled ]] || fail 'interrupted deletion did not restore prior service state'
if compgen -G "$unit_root/.stepanel-delete-demo.*" >/dev/null; then
  fail 'interrupted deletion recovery left an uncommitted stage behind'
fi

# Kill after all unit paths were staged and systemd adopted their removal, but
# before the commit marker is published. Recovery must restore the old units.
systemctl() {
  "$work/systemctl" "$@"
  if [[ ${1:-} == daemon-reload ]]; then
    printf '%s\n' "$BASHPID" >"$work/reload-before-commit"
    while :; do sleep 0.01; done
  fi
}
(
  delete_site_unit_files "$unit_root" demo systemctl interrupted_units interrupted_running interrupted_enabled stepanel-site-demo.slice
) &
interrupted_pid=$!
for ((attempt=0; attempt<500; attempt++)); do
  [[ -e $work/reload-before-commit ]] && break
  sleep 0.01
done
[[ -e $work/reload-before-commit ]] || fail 'interruption fixture never reached the pre-commit reload boundary'
reload_pid=$(<"$work/reload-before-commit")
[[ $reload_pid =~ ^[0-9]+$ ]] || fail 'pre-commit interruption did not record the mock systemd process'
kill -KILL "$reload_pid" "$interrupted_pid" 2>/dev/null || fail 'could not interrupt site deletion before its commit marker'
wait "$interrupted_pid" 2>/dev/null || :
unset -f systemctl
recover_site_unit_deletion "$unit_root" demo "$work/systemctl" || fail 'pre-commit site unit removal did not roll back'
[[ -f $unit_root/stepanel-app-demo.service && -f $slice_path ]] || fail 'pre-commit interruption did not restore every unit path'
[[ $(<"$state.stepanel-app-demo.service.active") == active && $(<"$state.stepanel-app-demo.service.enabled") == enabled ]] || fail 'pre-commit interruption did not restore service state'

empty_stage=$(mktemp -d "$unit_root/.stepanel-delete-demo.XXXXXX")
printf 'version=1\nsite=demo\n' >"$empty_stage/manifest"
chmod 0600 "$empty_stage/manifest"
recover_site_unit_deletion "$unit_root" demo "$work/systemctl" || fail 'empty site deletion journal did not recover'
[[ ! -e $empty_stage ]] || fail 'empty site deletion journal left a staging directory'

# A durable commit marker means systemd has already adopted the removal. A
# crash during cleanup must finish deleting only the verified staged remnants.
committed_stage=$(mktemp -d "$unit_root/.stepanel-delete-demo.XXXXXX")
mv -T -- "$unit_root/stepanel-app-demo.service" "$committed_stage/item.0"
mv -T -- "$slice_path" "$committed_stage/item.1"
printf 'version=1\nsite=demo\npath=%s\npath=%s\nrunning=stepanel-app-demo.service\nenabled=stepanel-app-demo.service\n' \
  "$unit_root/stepanel-app-demo.service" "$slice_path" >"$committed_stage/manifest"
chmod 0600 "$committed_stage/manifest"
printf 'committed\n' >"$committed_stage/committed"
chmod 0600 "$committed_stage/committed"
(
  recover_site_unit_deletion "$unit_root" demo "$work/systemctl"
) &
interrupted_pid=$!
for ((attempt=0; attempt<500; attempt++)); do
  [[ -e $work/committed-cleanup-interrupted ]] && break
  sleep 0.01
done
[[ -e $work/committed-cleanup-interrupted ]] || fail 'committed cleanup fixture never reached item removal'
kill -KILL "$interrupted_pid" 2>/dev/null || fail 'could not interrupt committed site deletion cleanup'
wait "$interrupted_pid" 2>/dev/null || :
unset -f rm
if ! recover_site_unit_deletion "$unit_root" demo "$work/systemctl"; then
  fail 'committed site unit deletion cleanup did not recover'
fi
[[ ! -e $unit_root/stepanel-app-demo.service && ! -e $slice_path ]] || fail 'committed deletion recovery restored removed site units'
[[ ! -e $committed_stage ]] || fail 'committed deletion recovery left staged files behind'

# Recovery must preserve a replacement created at an original path while the
# previous unit remains in the transaction directory for operator review.
conflict_stage=$(mktemp -d "$unit_root/.stepanel-delete-demo.XXXXXX")
printf 'Description=StePanel Node app demo\nsource=replacement\n' >"$unit_root/stepanel-app-demo.service"
printf 'Description=StePanel Node app demo\nsource=staged\n' >"$conflict_stage/item.0"
printf 'version=1\nsite=demo\npath=%s\n' "$unit_root/stepanel-app-demo.service" >"$conflict_stage/manifest"
chmod 0600 "$conflict_stage/manifest"
if recover_site_unit_deletion "$unit_root" demo "$work/systemctl"; then
  fail 'ambiguous replacement path was overwritten during site deletion recovery'
fi
grep -qx 'source=replacement' "$unit_root/stepanel-app-demo.service" || fail 'site deletion recovery changed a replacement unit'
grep -qx 'source=staged' "$conflict_stage/item.0" || fail 'site deletion recovery changed the staged original unit'

# A runtime recovery failure must preserve the journal even after the unit
# files have been restored. A later invocation should retry activation and
# clear the journal only after the original service is healthy.
rm -rf --one-file-system -- "$conflict_stage"
rm -f -- "$unit_root/stepanel-app-demo.service"
retry_stage=$(mktemp -d "$unit_root/.stepanel-delete-demo.XXXXXX")
printf '[Unit]\nDescription=StePanel Node app demo\n[Service]\nExecStart=/bin/sleep 1000\n' >"$retry_stage/item.0"
printf 'version=1\nsite=demo\npath=%s\nrunning=stepanel-app-demo.service\nenabled=stepanel-app-demo.service\n' \
  "$unit_root/stepanel-app-demo.service" >"$retry_stage/manifest"
chmod 0600 "$retry_stage/manifest"
printf 'inactive\n' >"$state.stepanel-app-demo.service.active"
if DELETE_TEST_FAIL_START_ONCE=1 recover_site_unit_deletion "$unit_root" demo "$work/systemctl"; then
  fail 'failed service restart during deletion recovery returned success'
fi
[[ -f $unit_root/stepanel-app-demo.service && -f $retry_stage/manifest ]] || fail 'failed runtime recovery did not preserve the restored unit and journal'
[[ $(<"$state.stepanel-app-demo.service.active") == inactive ]] || fail 'failed runtime recovery unexpectedly reported the service active'
DELETE_TEST_FAIL_START_ONCE=1 recover_site_unit_deletion "$unit_root" demo "$work/systemctl" || fail 'deletion recovery did not succeed on retry after a transient restart failure'
[[ $(<"$state.stepanel-app-demo.service.active") == active ]] || fail 'successful retry did not restore the original service availability'
[[ ! -e $retry_stage ]] || fail 'successful runtime recovery retry left its journal behind'

# Recovery must not activate the restored service before the original unit
# path is durable, and it must retain the journal when that sync fails.
recovery_sync_stage=$(mktemp -d "$unit_root/.stepanel-delete-demo.XXXXXX")
mv -T -- "$unit_root/stepanel-app-demo.service" "$recovery_sync_stage/item.0"
printf 'version=1\nsite=demo\npath=%s\nrunning=stepanel-app-demo.service\nenabled=stepanel-app-demo.service\n' \
  "$unit_root/stepanel-app-demo.service" >"$recovery_sync_stage/manifest"
chmod 0600 "$recovery_sync_stage/manifest"
printf 'inactive\n' >"$state.stepanel-app-demo.service.active"
printf 'disabled\n' >"$state.stepanel-app-demo.service.enabled"
sync() { return 1; }
if recover_site_unit_deletion "$unit_root" demo "$work/systemctl"; then
  fail 'unit path sync failure during recovery returned success'
fi
[[ -f $unit_root/stepanel-app-demo.service && -f $recovery_sync_stage/manifest ]] || fail 'recovery sync failure discarded the journal or unit file'
[[ $(<"$state.stepanel-app-demo.service.active") == inactive ]] || fail 'service started before restored unit durability was confirmed'
unset -f sync
recover_site_unit_deletion "$unit_root" demo "$work/systemctl" || fail 'recovery sync failure did not recover on retry'
[[ $(<"$state.stepanel-app-demo.service.active") == active && $(<"$state.stepanel-app-demo.service.enabled") == enabled ]] || fail 'recovery sync retry did not restore service availability'
[[ ! -e $recovery_sync_stage ]] || fail 'recovery sync retry left its journal behind'
echo 'appctl delete transaction checks passed'
