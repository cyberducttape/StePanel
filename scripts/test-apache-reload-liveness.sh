#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
helper="$root/deploy/integrations/stepanel-vhostctl"
source_file=$(mktemp)
trap 'rm -f -- "$source_file"' EXIT
sed -n '/^apache_wait_active() {$/,/^}$/p; /^apache_wait_reload_settled() {$/,/^}$/p; /^apache_reload() {$/,/^}$/p' "$helper" > "$source_file"
[[ -s $source_file ]] || { echo 'could not extract apache_reload from stepanel-vhostctl' >&2; exit 1; }
# shellcheck disable=SC1090
source "$source_file"

export apache_service=httpd
service_state=active
drop_during_reload=0
reload_fails=0
start_fails=0
reload_calls=0
start_calls=0
recover_after_checks=0
delayed_stop_after_sleeps=0
sleep_calls=0

sleep() {
  sleep_calls=$((sleep_calls + 1))
  if (( delayed_stop_after_sleeps > 0 )); then
    delayed_stop_after_sleeps=$((delayed_stop_after_sleeps - 1))
    if (( delayed_stop_after_sleeps == 0 )); then service_state=inactive; fi
  fi
}

systemctl() {
  case $1 in
    is-active)
      if [[ $service_state == inactive && $recover_after_checks -gt 0 ]]; then
        recover_after_checks=$((recover_after_checks - 1))
        if (( recover_after_checks == 0 )); then service_state=active; fi
      fi
      [[ $service_state == active ]]
      ;;
    reload)
      reload_calls=$((reload_calls + 1))
      (( reload_fails == 0 )) || return 1
      if (( drop_during_reload )); then service_state=inactive; fi
      return 0
      ;;
    start)
      start_calls=$((start_calls + 1))
      (( start_fails == 0 )) || return 1
      service_state=active
      ;;
    *)
      echo "unexpected systemctl command: $*" >&2
      return 99
      ;;
  esac
}

fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok: $*"; }

if apache_reload; then :; else fail 'active Apache reload failed'; fi
[[ $service_state == active && $reload_calls == 1 && $start_calls == 0 ]] ||
  fail 'active Apache reload changed unexpected service state or called start'
pass 'active reload remains active without restart'

service_state=inactive
recover_after_checks=3
drop_during_reload=0
reload_calls=0
start_calls=0
if apache_reload; then :; else fail 'Apache did not wait for a pending systemd-managed restart'; fi
[[ $service_state == active && $reload_calls == 1 && $start_calls == 0 ]] ||
  fail 'pending systemd recovery was not allowed to finish before reload'
pass 'pending systemd restart completes before route reload'

service_state=active
recover_after_checks=3
delayed_stop_after_sleeps=3
sleep_calls=0
reload_calls=0
start_calls=0
if apache_reload; then :; else fail 'Apache did not wait for a delayed systemd restart'; fi
[[ $service_state == active && $reload_calls == 1 && $start_calls == 0 && $sleep_calls -ge 3 ]] ||
  fail 'delayed systemd recovery was missed after reload'
pass 'reload does not report success before delayed systemd recovery settles'

service_state=active
drop_during_reload=1
recover_after_checks=0
reload_calls=0
start_calls=0
if apache_reload; then :; else fail 'Apache did not recover when it stopped during reload'; fi
[[ $service_state == active && $reload_calls == 1 && $start_calls == 1 ]] ||
  fail 'Apache reload recovery did not start and verify the service'
pass 'service that stops during reload is started and verified'

service_state=inactive
recover_after_checks=0
drop_during_reload=0
reload_calls=0
start_calls=0
if apache_reload; then fail 'pre-stopped Apache was accepted'; fi
[[ $reload_calls == 0 && $start_calls == 0 && $service_state == inactive ]] ||
  fail 'pre-stopped Apache was started or reloaded'
pass 'pre-stopped Apache is left untouched and rejected'

service_state=active
drop_during_reload=1
start_fails=1
reload_calls=0
start_calls=0
if apache_reload; then fail 'failed Apache restart was accepted'; fi
[[ $reload_calls == 1 && $start_calls == 1 && $service_state == inactive ]] ||
  fail 'failed Apache restart changed unexpected state or call count'
pass 'failed recovery is reported'

service_state=active
drop_during_reload=0
start_fails=0
reload_fails=1
reload_calls=0
start_calls=0
if apache_reload; then fail 'failed Apache reload was accepted'; fi
[[ $reload_calls == 1 && $start_calls == 0 && $service_state == active ]] ||
  fail 'failed reload unexpectedly tried to start Apache'
pass 'failed reload is propagated without an unrequested start'
