#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
helper=$root/deploy/integrations/stepanel-appctl
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "appctl delete transaction test: $*" >&2; exit 1; }

awk '/^delete_site_dropins_are_managed\(\)/,/^}/; /^site_unit_description\(\)/,/^}/; /^delete_site_unit_files\(\)/,/^}/; /^rollback_site_units\(\)/,/^}/; /^delete_site_unit_services\(\)/,/^}/' "$helper" >"$work/delete.sh"
grep -q '^delete_site_unit_services()' "$work/delete.sh" || fail 'site deletion lifecycle helper is missing'
grep -q '^delete_site_unit_files()' "$work/delete.sh" || fail 'transactional site unit removal helper is missing'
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

printf 'operator override\n' >"$unit_root/stepanel-app-demo.service.d/99-operator.conf"
if delete_site_dropins_are_managed "$unit_root" demo stepanel-app-demo.service "$work/systemctl"; then
  fail 'an operator drop-in was accepted as StePanel-owned'
fi
[[ $(<"$unit_root/stepanel-app-demo.service.d/99-operator.conf") == 'operator override' ]] || fail 'operator drop-in changed during validation'
rm -f -- "$unit_root/stepanel-app-demo.service.d/99-operator.conf"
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
rm "$unit_root/stepanel-app-demo.service.d/50-stepanel-slice.conf"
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
echo 'appctl delete transaction checks passed'
