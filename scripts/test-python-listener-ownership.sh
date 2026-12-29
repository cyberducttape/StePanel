#!/usr/bin/env bash
set -Eeuo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
command awk '/^python_listener_owned\(\) \{/,/^\}/' "$root/deploy/integrations/stepanel-appctl" > "$work/functions"
command awk '/^reset_failed_python_unit\(\) \{/,/^\}/' "$root/deploy/integrations/stepanel-appctl" >> "$work/functions"
command awk '/^restart_restored_python_unit\(\) \{/,/^\}/' "$root/deploy/integrations/stepanel-appctl" >> "$work/functions"
. "$work/functions"
# A normal test runner may use the root cgroup; emulate a named unit by
# rewriting only the proc-cgroup read. The socket PID and group must match.
ss() { printf 'LISTEN 0 128 127.0.0.1:8000 *:* users:(("gunicorn",pid=%s,fd=5))\n' "$$"; }
test_group=/system.slice/test-python.service
systemctl() { printf '%s\n' "$test_group"; }
awk() {
  if [[ ${*: -1} == /proc/$$/cgroup ]]; then
    printf '0::%s\n' "$test_group" | command awk "${@:1:$#-1}"
  else command awk "$@"; fi
}
python_listener_owned test-python.service 8000
# Account and site names with hyphens produce literal systemd \x2d
# components. awk -v must not decode these into a different cgroup path.
test_group='/stepanel-account-ci\x2dapp.slice/stepanel-account-ci\x2dapp-site-shop.slice/test-python.service'
python_listener_owned test-python.service 8000
systemctl() { printf '/system.slice/another.service\n'; }
if python_listener_owned test-python.service 8000; then echo 'foreign listener accepted' >&2; exit 1; fi
ss() { printf 'LISTEN 0 128 127.0.0.1:8000 *:*\n'; }
if python_listener_owned test-python.service 8000; then echo 'unattributed listener accepted' >&2; exit 1; fi

# reset_failed_python_unit decides by ActiveState: only a failed unit is
# reset. show answers --property=ActiveState, so the stub answers in order.
states_file="$work/states"
systemctl() {
  case $1 in
    show)
      printf 'show\n' >>"$work/systemctl.calls"
      local state
      state=$(head -n 1 "$states_file")
      sed -i 1d "$states_file"
      [[ $state == ERROR ]] && return 1
      printf '%s\n' "$state"
      ;;
    reset-failed)
      printf 'reset-failed\n' >>"$work/systemctl.calls"
      if [[ ${reset_fails:-0} == 1 ]]; then printf 'Failed to reset failed state: Unit not loaded.\n' >&2; return 1; fi
      ;;
    *) return 1 ;;
  esac
}
run_reset() { # expected-result states... ; prints the call sequence
  local expected=$1; shift
  printf '%s\n' "$@" >"$states_file"
  : >"$work/systemctl.calls"
  if reset_failed_python_unit test-python.service 2>"$work/reset.err"; then result=ok; else result=fail; fi
  [[ $result == "$expected" ]] || { echo "reset_failed_python_unit with states [$*] returned $result, want $expected: $(cat "$work/reset.err")" >&2; exit 1; }
  calls=$(paste -sd, "$work/systemctl.calls")
}
reset_fails=0

# An active service restored after a failed candidate must clear the
# systemd failed/start-limit state before the rollback restart. If reset
# cannot be verified, do not claim the restored service was restarted.
printf 'failed\n' >"$states_file"
: >"$work/systemctl.calls"
systemctl() {
  case $1 in
    show)
      printf 'show\n' >>"$work/systemctl.calls"
      cat "$states_file"
      ;;
    reset-failed)
      printf 'reset-failed\n' >>"$work/systemctl.calls"
      : >"$states_file"
      ;;
    restart)
      printf 'restart\n' >>"$work/systemctl.calls"
      ;;
    *) return 1 ;;
  esac
}
restart_restored_python_unit test-python.service
calls=$(paste -sd, "$work/systemctl.calls")
[[ $calls == show,reset-failed,restart ]] || {
  echo "restored failed Python unit was not reset before restart: $calls" >&2
  exit 1
}

reset_fails=1
printf 'failed\n' >"$states_file"
: >"$work/systemctl.calls"
systemctl() {
  case $1 in
    show)
      printf 'show\n' >>"$work/systemctl.calls"
      cat "$states_file"
      ;;
    reset-failed)
      printf 'reset-failed\n' >>"$work/systemctl.calls"
      printf 'Failed to reset failed state: Unit remains failed.\n'
      return 1
      ;;
    restart)
      printf 'restart\n' >>"$work/systemctl.calls"
      ;;
    *) return 1 ;;
  esac
}
if restart_restored_python_unit test-python.service 2>"$work/rollback.err"; then
  echo 'rollback restarted the restored Python unit despite an uncleared failed state' >&2
  exit 1
fi
calls=$(paste -sd, "$work/systemctl.calls")
[[ $calls == show,reset-failed,show ]] || {
  echo "rollback did not stop after failed-state reset failure: $calls" >&2
  exit 1
}
reset_fails=0
systemctl() {
  case $1 in
    show)
      printf 'show\n' >>"$work/systemctl.calls"
      local state
      state=$(head -n 1 "$states_file")
      sed -i 1d "$states_file"
      [[ $state == ERROR ]] && return 1
      printf '%s\n' "$state"
      ;;
    reset-failed)
      printf 'reset-failed\n' >>"$work/systemctl.calls"
      if [[ ${reset_fails:-0} == 1 ]]; then printf 'Failed to reset failed state: Unit not loaded.\n' >&2; return 1; fi
      ;;
    *) return 1 ;;
  esac
}

run_reset ok failed
[[ $calls == show,reset-failed ]] || { echo "failed unit was not reset: $calls" >&2; exit 1; }
# A stopped, disabled unit (the occupied-port rollback) is never reset, so
# its unloading cannot fail the rollback.
for state in inactive active; do
  run_reset ok "$state"
  [[ $calls == show ]] || { echo "$state unit was reset: $calls" >&2; exit 1; }
done
run_reset fail bad-state
run_reset fail ''
run_reset fail ERROR
reset_fails=1
# A reset that fails while the unit is still failed is a rollback failure.
run_reset fail failed failed
[[ $calls == show,reset-failed,show ]] || { echo "failed reset was not rechecked: $calls" >&2; exit 1; }
# The failed state was cleared by something else meanwhile.
run_reset ok failed inactive
run_reset fail failed ERROR
reset_fails=0

# A unit may already have moved from failed to inactive while systemd still
# retains the start-limit counter. Explicit recovery starts force reset-failed
# for that state before they issue start/restart.
printf 'inactive\n' >"$states_file"
: >"$work/systemctl.calls"
if ! reset_failed_python_unit test-python.service 1; then
  echo 'explicit Python recovery did not clear the inactive unit start limit' >&2
  exit 1
fi
calls=$(paste -sd, "$work/systemctl.calls")
[[ $calls == show,reset-failed ]] || {
  echo "inactive Python recovery did not clear the start limit: $calls" >&2
  exit 1
}

# For explicit recovery, a failed reset remains a failure even if another
# inspection sees inactive: that state alone does not prove the limiter was
# cleared.
printf 'inactive\ninactive\n' >"$states_file"
: >"$work/systemctl.calls"
systemctl() {
  case $1 in
    show)
      printf 'show\n' >>"$work/systemctl.calls"
      local state
      state=$(head -n 1 "$states_file")
      sed -i 1d "$states_file"
      printf '%s\n' "$state"
      ;;
    reset-failed)
      printf 'reset-failed\n' >>"$work/systemctl.calls"
      printf 'Failed to reset start limit.\n' >&2
      return 1
      ;;
    *) return 1 ;;
  esac
}
if reset_failed_python_unit test-python.service 1 2>"$work/forced-reset.err"; then
  echo 'explicit Python recovery accepted an unverified start-limit reset' >&2
  exit 1
fi
calls=$(paste -sd, "$work/systemctl.calls")
[[ $calls == show,reset-failed,show ]] || {
  echo "failed forced reset did not recheck systemd state: $calls" >&2
  exit 1
}

# If an inactive unit unloads between show and reset-failed, the exact
# "not loaded" response is an idempotent success: systemd has no loaded failed
# state to clear. Other reset errors remain failures above.
printf 'inactive\ninactive\n' >"$states_file"
: >"$work/systemctl.calls"
systemctl() {
  case $1 in
    show)
      printf 'show\n' >>"$work/systemctl.calls"
      local state
      state=$(head -n 1 "$states_file")
      sed -i 1d "$states_file"
      printf '%s\n' "$state"
      ;;
    reset-failed)
      printf 'reset-failed\n' >>"$work/systemctl.calls"
      printf 'Failed to reset failed state of unit %s: Unit %s not loaded.\n' \
        test-python.service test-python.service >&2
      return 1
      ;;
    *) return 1 ;;
  esac
}
reset_failed_python_unit test-python.service 1
calls=$(paste -sd, "$work/systemctl.calls")
[[ $calls == show,reset-failed,show ]] || {
  echo "inactive unloaded-unit state was not handled idempotently: $calls" >&2
  exit 1
}

# The same message must not be accepted if the unit still reports failed.
printf 'failed\nfailed\n' >"$states_file"
: >"$work/systemctl.calls"
if reset_failed_python_unit test-python.service 1 2>"$work/unloaded-failed.err"; then
  echo 'reset-failed accepted an unloaded unit that still reported failed' >&2
  exit 1
fi
calls=$(paste -sd, "$work/systemctl.calls")
[[ $calls == show,reset-failed,show ]] || {
  echo "failed unit state was not preserved for operator recovery: $calls" >&2
  exit 1
}

echo 'Python listener ownership tests passed'
