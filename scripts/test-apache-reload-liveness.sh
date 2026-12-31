#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
# shellcheck source=deploy/lib/route-batch-journal.sh
source "$root/deploy/lib/route-batch-journal.sh"
route_batch_journal_dir="$work/route-batches"
# shellcheck source=deploy/integrations/stepanel-apache-lifecycle.sh
source "$root/deploy/integrations/stepanel-apache-lifecycle.sh"
sed -n '/^apache_batch_route_matches_site() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-vhostctl" > "$work/apache-route-identity.sh"
sed -n '/^domain_in_use() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-vhostctl" >> "$work/apache-route-identity.sh"
sed -n '/^apache_domain_index_build() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-vhostctl" >> "$work/apache-route-identity.sh"
sed -n '/^apache_domain_batch_check() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-vhostctl" >> "$work/apache-route-identity.sh"
sed -n '/^apache_recover_pending_batch() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-vhostctl" >> "$work/apache-route-identity.sh"
# shellcheck disable=SC1090
source "$work/apache-route-identity.sh"

export apache_service=httpd
state_file=$(mktemp)
reload_error_log=$(mktemp)
trap 'rm -rf -- "$work"; rm -f -- "$state_file" "$reload_error_log"' EXIT
if ! bash --noprofile --norc -c '
  set -Eeuo pipefail
  # Match install.sh and rollback callers, which source the lifecycle library
  # directly before asking it to guard an Apache reload.
  source "$1"
  route_batch_journal_dir=$2
  apache_lifecycle_route_batch_guard
' _ "$root/deploy/integrations/stepanel-apache-lifecycle.sh" "$work/guard-empty"; then
  echo 'FAIL: Apache lifecycle could not load its route-batch guard for a direct installer caller' >&2
  exit 1
fi
printf 'ok: Apache lifecycle loads its route-batch guard for direct installer and rollback callers\n'

state_get() { awk -F= -v key="$1" '$1 == key { print substr($0, index($0, "=") + 1); exit }' "$state_file"; }
state_set() {
  local key=$1 value=$2
  if grep -q "^$key=" "$state_file"; then
    sed -i "s/^$key=.*/$key=$value/" "$state_file"
  else
    printf '%s=%s\n' "$key" "$value" >> "$state_file"
  fi
}

apache_lifecycle_diagnostics() { printf 'diagnostic: %s\n' "$*" >&2; }

apache_route_identity_file=$(mktemp)
printf '    DocumentRoot /home/demo/public_html\n' > "$apache_route_identity_file"
apache_batch_route_matches_site "$apache_route_identity_file" /home/demo/public_html || {
  echo 'Apache route matching the expected site root was rejected' >&2
  exit 1
}
if apache_batch_route_matches_site "$apache_route_identity_file" /home/other/public_html; then
  echo 'Apache route pointing at another site root was accepted' >&2
  exit 1
fi
printf 'ok: Apache recovery validates the expected site document root\n'

config_root="$work/apache-sites"
proxy_root="$work/apache-proxies"
apache_external_config_roots=("$work/apache-sites-enabled" "$work/httpd-conf")
mkdir -p "$config_root" "$proxy_root" "${apache_external_config_roots[@]}" "$work/awk-bin"
for (( index=0; index<100; index++ )); do
  printf 'ServerName existing-%03d.example.test\n' "$index" > "$config_root/route-$index.conf"
done
real_awk=$(command -v awk)
awk_calls="$work/apache-domain-index-awk-calls"
cat > "$work/awk-bin/awk" <<AWK_STUB
#!/usr/bin/env bash
printf 'parse\\n' >> '$awk_calls'
[[ \${STEPANEL_APACHE_TEST_AWK_FAILURE:-0} != 1 ]] || exit 2
exec '$real_awk' "\$@"
AWK_STUB
chmod 0755 "$work/awk-bin/awk"
PATH="$work/awk-bin:$PATH" apache_domain_index_build || { echo 'Apache domain inventory could not be built' >&2; exit 1; }
for (( index=0; index<32; index++ )); do
  apache_domain_batch_check "new-$index.example.test" '' || { echo 'new Apache batch domain was incorrectly rejected' >&2; exit 1; }
done
[[ $(wc -l < "$awk_calls") == 1 ]] || { echo 'Apache batch inventory spawned more than one awk process' >&2; exit 1; }
if apache_domain_batch_check existing-001.example.test ''; then
  echo 'FAIL: Apache batch accepted a domain owned by an existing configuration' >&2
  exit 1
fi
apache_domain_batch_check existing-001.example.test "$config_root/route-1.conf" || {
  echo 'FAIL: Apache post-stage inventory rejected the batch-owned route' >&2
  exit 1
}
export action=apply-staged
route_batch_journal_transaction=0123456789abcdef0123456789abcdef
export STEPANEL_APACHE_BATCH_TXN=$route_batch_journal_transaction
export STEPANEL_APACHE_BATCH_PREFLIGHTED=$route_batch_journal_transaction
if domain_in_use existing-001.example.test "$config_root/new-route.conf"; then
  echo 'FAIL: matching staged Apache batch child repeated the full conflict scan' >&2
  exit 1
fi
export STEPANEL_APACHE_BATCH_PREFLIGHTED=ffffffffffffffffffffffffffffffff
if ! domain_in_use existing-001.example.test "$config_root/new-route.conf"; then
  echo 'FAIL: mismatched Apache batch identity skipped the domain conflict scan' >&2
  exit 1
fi
unset STEPANEL_APACHE_BATCH_TXN STEPANEL_APACHE_BATCH_PREFLIGHTED route_batch_journal_transaction action
printf 'ok: Apache batch indexes 100 existing routes with one awk process for 32 incoming domains\n'
printf 'ServerName new-0.example.test\n' > "$proxy_root/concurrent.conf"
PATH="$work/awk-bin:$PATH" apache_domain_index_build || { echo 'Apache domain inventory revalidation failed' >&2; exit 1; }
if apache_domain_batch_check new-0.example.test "$config_root/site-shop-new_0_example_test.conf"; then
  echo 'FAIL: Apache batch ignored conflicting domain ownership added during staging' >&2
  exit 1
fi
[[ $(wc -l < "$awk_calls") == 2 ]] || { echo 'Apache batch did not perform exactly one preflight and one revalidation index pass' >&2; exit 1; }
printf 'ok: Apache batch revalidates domain ownership once after staging\n'
if PATH="$work/awk-bin:$PATH" STEPANEL_APACHE_TEST_AWK_FAILURE=1 apache_domain_index_build; then
  echo 'FAIL: incomplete Apache domain inventory was accepted' >&2
  exit 1
fi

systemctl() {
  case "$1" in
    show)
      local shown_state shown_substate reloading_from reloading_through stop_at_snapshot
      snapshot_calls=$(($(state_get snapshot_calls) + 1))
      state_set snapshot_calls "$snapshot_calls"
      recover_at_snapshot=$(state_get recover_at_snapshot)
      if (( recover_at_snapshot > 0 && snapshot_calls >= recover_at_snapshot )); then
        state_set unit_state active
        state_set unit_pid 200
        state_set unit_restarts "$(($(state_get unit_restarts) + 1))"
        state_set recover_at_snapshot 0
      fi
      shown_state=$(state_get unit_state)
      reloading_from=$(state_get reloading_from_snapshot)
      reloading_through=$(state_get reloading_through_snapshot)
      stop_at_snapshot=$(state_get stop_at_snapshot)
      if (( $(state_get reload_ack_pending) )) &&
         (( snapshot_calls >= $(state_get reload_ack_at_snapshot) )); then
        printf '[notice] [pid 100] AH00163: Apache configured -- resuming normal operations\n' >> "$reload_error_log"
        state_set reload_ack_pending 0
      fi
      if (( stop_at_snapshot > 0 && snapshot_calls == stop_at_snapshot )); then
        shown_state=deactivating
        state_set unit_state inactive
        state_set unit_pid 0
      fi
      if (( reloading_from > 0 && snapshot_calls >= reloading_from &&
            snapshot_calls <= reloading_through )); then
        shown_state=reloading
      fi
      shown_substate=$shown_state
      [[ $shown_state == active ]] && shown_substate=running
      [[ $shown_state == inactive ]] && shown_substate=dead
      printf 'ActiveState=%s\nSubState=%s\nMainPID=%s\nNRestarts=%s\nRestart=%s\nRestartUSec=%s\nTimeoutStartUSec=%s\nResult=%s\n' \
        "$shown_state" "$shown_substate" \
        "$(state_get unit_pid)" "$(state_get unit_restarts)" \
        "$(state_get unit_restart)" "$(state_get restart_usec)" \
        "$(state_get timeout_start_usec)" "$(state_get unit_result)"
      ;;
    list-jobs)
      (( $(state_get list_jobs_fails) == 0 )) || {
        echo 'temporary systemd manager failure' >&2
        return 1
      }
      if (( $(state_get stop_job_pending) )); then
        printf '123 %s stop running\n' "$apache_service"
      fi
      ;;
    kill)
      [[ $2 == --kill-whom=main && $3 == --signal=SIGUSR1 && $4 == "$apache_service" ]] || {
        echo "unexpected Apache lifecycle signal: $*" >&2
        return 99
      }
      state_set reload_calls "$(($(state_get reload_calls) + 1))"
      if (( $(state_get reload_ack_after_signal) )) && [[ $(state_get reload_ack_mode) == file ]]; then
        if (( $(state_get reload_ack_at_snapshot) == 0 )); then
          printf '[notice] [pid 100] AH00163: Apache configured -- resuming normal operations\n' >> "$reload_error_log"
        else
          state_set reload_ack_pending 1
        fi
      fi
      if (( $(state_get signal_fails) )); then
        # Model Apache exiting after the pre-signal snapshot but before
        # systemd can deliver SIGUSR1 to the unit's main process.
        state_set unit_state inactive
        state_set unit_pid 0
        return 1
      fi
      if (( $(state_get reload_stops) )); then state_set unit_state inactive; state_set unit_pid 0; fi
      ;;
    start)
      state_set start_calls "$(($(state_get start_calls) + 1))"
      (( $(state_get start_fails) == 0 )) || return 1
      state_set unit_state active
      state_set unit_pid 300
      state_set unit_restarts "$(($(state_get unit_restarts) + 1))"
      ;;
    *) echo "unexpected systemctl command: $*" >&2; return 99 ;;
  esac
}

apachectl() {
  [[ $1 == -t && $2 == -D && $3 == DUMP_RUN_CFG ]] || return 99
  state_set apachectl_calls "$(($(state_get apachectl_calls) + 1))"
  if [[ $(state_get reload_ack_mode) == journal ]]; then
    printf 'Syntax OK\nMain ErrorLog: "syslog"\n'
  else
    printf 'Syntax OK\nMain ErrorLog: "%s"\n' "$reload_error_log"
  fi
}

httpd() {
  [[ $1 == -t && $2 == -D && $3 == DUMP_RUN_CFG ]] || return 99
  state_set httpd_calls "$(($(state_get httpd_calls) + 1))"
  if [[ $(state_get reload_ack_mode) == journal ]]; then
    printf 'Syntax OK\nMain ErrorLog: "syslog"\n'
  else
    printf 'Syntax OK\nMain ErrorLog: "%s"\n' "$reload_error_log"
  fi
}

journalctl() {
  if [[ " $* " == *' --show-cursor '* ]]; then
    printf '%s\n' '-- cursor: apache-test-cursor'
    return 0
  fi
  if [[ " $* " == *' --after-cursor=apache-test-cursor '* ]]; then
    if (( $(state_get reload_ack_after_signal) )) && [[ $(state_get reload_ack_mode) == journal ]]; then
      printf '%s\n' 'Server configured, listening on: port 80'
    fi
    return 0
  fi
  return 0
}

systemd-analyze() {
  [[ $1 == timespan && $# == 2 ]] || return 99
  case $2 in
    1s) printf 'Original: 1s\n      us: 1000000\n   Human: 1s\n' ;;
    250ms) printf 'Original: 250ms\n      us: 250000\n   Human: 250ms\n' ;;
    '1s 250ms') printf 'Original: 1s 250ms\n      us: 1250000\n   Human: 1s 250ms\n' ;;
    20s) printf 'Original: 20s\n      us: 20000000\n   Human: 20s\n' ;;
    90s) printf 'Original: 90s\n      us: 90000000\n   Human: 1min 30s\n' ;;
    *) printf 'Failed to parse time span %s\n' "$2" >&2; return 1 ;;
  esac
}

curl() {
  local probe_calls delayed_probe_stop recover_at_probe requested_domain route_revision route_domain
  probe_calls=$(($(state_get probe_calls) + 1))
  state_set probe_calls "$probe_calls"
  delayed_probe_stop=$(state_get delayed_probe_stop)
  if (( delayed_probe_stop > 0 && probe_calls == delayed_probe_stop )); then
    state_set unit_state inactive
    state_set unit_pid 0
    return 7
  fi
  recover_at_probe=$(state_get recover_at_probe)
  if (( recover_at_probe > 0 && probe_calls >= recover_at_probe )); then
    state_set unit_state active
    state_set unit_pid 400
    state_set unit_restarts "$(($(state_get unit_restarts) + 1))"
    state_set live_revision new
    state_set recover_at_probe 0
  fi
  [[ $(state_get unit_state) == active ]] || return 7
  if [[ ${STEPANEL_TEST_CAPTURE_PROBE_PID:-0} == 1 ]]; then
    printf '%s\n' "$(state_get unit_pid)" >> "$probe_pid_file"
  fi
  requested_domain=${*: -1}
  requested_domain=${requested_domain#*://}
  requested_domain=${requested_domain%%/*}
  route_revision=$(state_get "live_revision_$requested_domain")
  route_domain=$(state_get "live_domain_$requested_domain")
  [[ -n $route_revision ]] || route_revision=$(state_get live_revision)
  [[ -n $route_domain ]] || route_domain=$(state_get live_domain)
  if [[ $* == *https://* ]]; then
    printf 'HTTP/1.1 %s Mock\r\n\r\n\nSTEPANEL_STATUS=%s' "$(state_get live_tls_status)" "$(state_get live_tls_status)"
  else
    printf 'HTTP/1.1 %s Mock\r\nX-StePanel-Route-Revision: %s\r\nX-StePanel-Route-Domain: %s\r\n\r\n\nSTEPANEL_STATUS=%s' \
      "$(state_get live_http_status)" "$route_revision" "$route_domain" "$(state_get live_http_status)"
  fi
}

selinuxenabled() { return 0; }
restorecon() {
  [[ $1 == -F && $2 == -- && -e $3 && ! -L $3 ]] || return 2
  restorecon_called=$((restorecon_called + 1))
}
matchpathcon_rc=0
matchpathcon() {
  [[ $1 == -V && -e $2 && ! -L $2 ]] || return 2
  return "$matchpathcon_rc"
}
restorecon_called=0

sleep() {
  # Keep polling tests deterministic and fast while letting bounded deadlines
  # advance through the same number of observations as a slow real service.
  SECONDS=$((SECONDS + 1))
  fake_now=$(state_get fake_monotonic)
  state_set fake_monotonic "$(awk -v now="$fake_now" -v step="${1:-1}" 'BEGIN { printf "%.3f", now + step }')"
}

apache_lifecycle_monotonic_seconds() { state_get fake_monotonic; }

fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok: $*"; }
reset_case() {
  unset apache_lifecycle_recovery_allowed
  unset apache_lifecycle_config_dump_valid apache_lifecycle_main_error_log
  unset apache_lifecycle_reload_ack_deadline
  cat > "$state_file" <<'EOF'
unit_state=active
unit_pid=100
unit_restarts=0
restart_usec=1s
timeout_start_usec=90s
unit_restart=on-success
fake_monotonic=0.000
unit_result=success
reload_calls=0
start_calls=0
start_fails=0
reload_stops=0
signal_fails=0
reload_ack_after_signal=1
reload_ack_at_snapshot=0
reload_ack_pending=0
reload_ack_mode=file
apachectl_calls=0
httpd_calls=0
recover_at_snapshot=0
snapshot_calls=0
reloading_from_snapshot=0
reloading_through_snapshot=0
stop_at_snapshot=0
stop_job_pending=0
list_jobs_fails=0
probe_calls=0
delayed_probe_stop=0
recover_at_probe=0
live_revision=old
live_domain=example.test
live_http_status=200
live_tls_status=200
EOF
}

reset_case
normalized=$(apache_lifecycle_timespan_usec '1s') || fail 'systemd RestartUSec=1s was rejected'
[[ $normalized == 1000000 ]] || fail "RestartUSec=1s normalized to ${normalized:-empty} microseconds"
normalized=$(apache_lifecycle_timespan_usec '1s 250ms') || fail 'composite systemd restart interval was rejected'
[[ $normalized == 1250000 ]] || fail "composite RestartUSec normalized to ${normalized:-empty} microseconds"
if apache_lifecycle_timespan_usec unparseable >/dev/null 2>&1; then
  fail 'unparseable systemd restart interval was accepted'
fi
pass 'systemd RestartUSec time spans normalize to bounded microseconds and malformed values fail closed'

reset_case
apache_lifecycle_relabel "$state_file" || fail 'SELinux configuration relabel was rejected'
[[ $restorecon_called == 1 ]] || fail 'new configuration did not receive an explicit restorecon'
pass 'SELinux-managed Apache configurations are explicitly relabeled after publication'

reset_case
state_set live_revision_one.example.test 11111111111111111111111111111111
state_set live_domain_one.example.test one.example.test
state_set live_revision_two.example.test 22222222222222222222222222222222
state_set live_domain_two.example.test two.example.test
apache_lifecycle_probe_batch one.example.test 11111111111111111111111111111111 two.example.test 22222222222222222222222222222222 || fail 'valid route batch did not verify within one shared stability window'
pass 'all Apache batch routes are verified together against one stable systemd process and restart horizon'

reset_case
state_set live_revision_one.example.test 11111111111111111111111111111111
state_set live_domain_one.example.test one.example.test
state_set live_revision_two.example.test 22222222222222222222222222222222
state_set live_domain_two.example.test two.example.test
state_set recover_at_snapshot 4
probe_pid_file=$work/batch-probe-pids
STEPANEL_TEST_CAPTURE_PROBE_PID=1 apache_lifecycle_probe_batch one.example.test 11111111111111111111111111111111 two.example.test 22222222222222222222222222222222 || fail 'batch did not verify after a delayed Apache process transition'
[[ $(state_get unit_pid) == 200 && $(state_get unit_restarts) == 1 ]] || fail 'batch verification did not observe the delayed Apache restart'
if [[ -s $probe_pid_file ]] && [[ $(sort -u "$probe_pid_file") == 200 ]]; then
  pass 'batch routes are first probed after the delayed Apache restart horizon'
else
  fail 'batch route responses were sampled from a process before restart stability'
fi

reset_case
state_set live_revision_one.example.test 11111111111111111111111111111111
state_set live_domain_one.example.test one.example.test
state_set live_revision_two.example.test 99999999999999999999999999999999
state_set live_domain_two.example.test wrong.example.test
if apache_lifecycle_probe_batch one.example.test 11111111111111111111111111111111 two.example.test 22222222222222222222222222222222 >/dev/null 2>&1; then
  fail 'route batch with a misrouted second domain was accepted'
fi
pass 'route batch verification rejects a failed or misrouted member'

reset_case
state_set live_revision 0123456789abcdef0123456789abcdef
state_set live_domain fallback.example.test
apache_lifecycle_probe_batch one.example.test absent two.example.test absent || fail 'unrelated Apache fallback vhost was mistaken for a surviving batch member'
pass 'group rollback verifies every new Apache domain absent within one shared stability window'

reset_case
state_set live_revision 0123456789abcdef0123456789abcdef
state_set live_domain_one.example.test one.example.test
state_set live_revision_one.example.test 11111111111111111111111111111111
state_set live_domain_two.example.test fallback.example.test
if apache_lifecycle_probe_batch one.example.test absent two.example.test absent >/dev/null 2>&1; then
  fail 'a still-active route in the batch was accepted as absent'
fi
pass 'group rollback rejects a still-active member even when another domain reaches a fallback vhost'

reset_case
restore_target=$(mktemp)
restore_backup=$(mktemp)
restore_calls_before=$restorecon_called
printf 'previous Apache configuration\n' > "$restore_backup"
apache_lifecycle_restore_file "$restore_backup" "$restore_target" 1 || fail 'configuration rollback did not restore and label its snapshot'
[[ $(cat "$restore_target") == 'previous Apache configuration' && $restorecon_called == $((restore_calls_before + 1)) ]] || fail 'configuration rollback did not restore the old bytes and destination label'
rm -f -- "$restore_target"
pass 'rollback snapshots are relabeled for the Apache destination'

namei() { printf 'namei fixture inspected %s\n' "${*: -1}"; }
ls() { printf 'ls fixture inspected %s\n' "${*: -1}"; }
access_diagnostics=$(apache_lifecycle_report_config_access \
  'httpd: Could not open configuration file /etc/httpd/conf.d/stepanel-sites/example.conf: Permission denied' 2>&1)
[[ $access_diagnostics == *'namei fixture inspected /etc/httpd/conf.d/stepanel-sites/example.conf'* &&
   $access_diagnostics == *'ls fixture inspected /etc/httpd/conf.d/stepanel-sites/example.conf'* ]] || fail 'httpd permission diagnostics omitted component ownership and label inspection'
pass 'httpd permission errors include actionable path and SELinux diagnostics'

error_log=$(mktemp)
error_log_link="$error_log.link"
printf 'AH00060: parent process exited after graceful restart\n' >"$error_log"
error_output=$(apache_lifecycle_report_error_log "Main ErrorLog: \"$error_log\"" 2>&1)
[[ $error_output == *"Recent Apache error log ($error_log):"* &&
   $error_output == *'AH00060: parent process exited after graceful restart'* ]] || {
  rm -f -- "$error_log" "$error_log_link"
  fail 'Apache lifecycle diagnostics omitted the main error log contents'
}
ln -s -- "$error_log" "$error_log_link"
link_output=$(apache_lifecycle_report_error_log "Main ErrorLog: \"$error_log_link\"" 2>&1)
[[ $link_output == *'not a safe readable regular file'* &&
   $link_output != *'AH00060'* ]] || {
  rm -f -- "$error_log" "$error_log_link"
  fail 'Apache lifecycle diagnostics followed a linked error log'
}
rm -f -- "$error_log" "$error_log_link"
pass 'Apache failure diagnostics capture the configured error log without following a symlink'

reset_case
restorecon_called=0
matchpathcon_rc=1
if apache_lifecycle_relabel "$state_file"; then fail 'SELinux label mismatch was accepted'; fi
[[ $restorecon_called == 1 ]] || fail 'mismatched SELinux label was not rechecked after restorecon'
pass 'Apache activation stops before reload when the effective SELinux label is wrong'

reset_case
apache_lifecycle_config_test >/dev/null || fail 'Apache configuration dump validation failed'
[[ $(state_get httpd_calls) == 1 && $(state_get apachectl_calls) == 0 ]] || fail 'EL configuration dump did not use the native httpd executable'
apache_lifecycle_reload || fail 'Apache reload after configuration validation was rejected'
[[ $(state_get httpd_calls) == 1 && $(state_get apachectl_calls) == 0 ]] || fail 'reload repeated the configuration dump or used the EL-incompatible apachectl wrapper'
pass 'EL configuration validation uses httpd directly and supplies the reload log cursor without a second full parse'

reset_case
apache_lifecycle_reload || fail 'active same-process reload was rejected'
state_set live_revision new
apache_lifecycle_probe example.test new || fail 'new live route revision was not accepted'
[[ $(state_get probe_calls) == 8 ]] || fail 'route activation did not observe the full systemd restart horizon'
pass 'same-process reload requires a stable route and systemd process across the restart horizon'

reset_case
state_set unit_restart no
if apache_lifecycle_probe example.test new; then fail 'route was accepted without clean-exit recovery policy'; fi
[[ $(state_get probe_calls) == 0 ]] || fail 'route was probed before restart-policy verification'
pass 'missing Apache clean-exit recovery policy fails before route success'

reset_case
state_set reload_ack_mode journal
state_set reload_ack_after_signal 0
if apache_lifecycle_reload; then fail 'signal delivery was accepted without an Apache configuration-load acknowledgement'; fi
[[ $(state_get reload_calls) == 1 && $(state_get snapshot_calls) -ge 2 ]] || fail 'reload acknowledgement timeout did not observe systemd state'
state_set reload_ack_after_signal 1
apache_lifecycle_recover || fail 'active Apache was not preserved after an unacknowledged reload'
apache_lifecycle_reload || fail 'Apache reload did not recover after its acknowledgement became available'
pass 'graceful reload waits for Apache configuration-load acknowledgement and can recover'

reset_case
state_set reloading_from_snapshot 2
state_set reloading_through_snapshot 4
apache_lifecycle_probe example.test old || fail 'a transient systemd reload state rejected a route that recovered successfully'
[[ $(state_get probe_calls) == 9 ]] || fail 'route stability samples included responses from the reloading transition or skipped the restart horizon'
pass 'transient systemd reloading state is observed until active and stable route responses resume'

reset_case
state_set reloading_from_snapshot 1
state_set reloading_through_snapshot 100
if apache_lifecycle_probe example.test old; then fail 'a unit stuck reloading was accepted as a stable route'; fi
stuck_reload_snapshots=$(state_get snapshot_calls)
[[ $(state_get probe_calls) == 0 && $stuck_reload_snapshots =~ ^[0-9]+$ &&
   $stuck_reload_snapshots -ge 1 && $stuck_reload_snapshots -le 20 ]] ||
  fail "stuck reload did not fail at the bounded observation deadline (snapshots: ${stuck_reload_snapshots:-unavailable})"
pass 'a unit stuck reloading fails closed with bounded diagnostics and no route probe'

reset_case
apache_lifecycle_reload || fail 'active route reload was rejected'
state_set live_revision new
# Six polls is later than the former fixed settling window. Keep the exit
# inside the configured restart horizon so a route response cannot be treated
# as durable before systemd observes Apache's clean exit.
state_set delayed_probe_stop 6
if apache_lifecycle_probe example.test new; then fail 'route response was accepted before a delayed Apache exit'; fi
[[ $(state_get probe_calls) == 6 && $(state_get unit_state) == inactive ]] || fail 'delayed exit after a correct response was accepted'
apache_lifecycle_recover || fail 'Apache did not recover for rollback after a delayed exit'
state_set live_revision old
apache_lifecycle_probe example.test old || fail 'the previous route did not remain available after recovery'
pass 'delayed exit after the correct route response is detected and rollback availability is verified'

reset_case
apache_lifecycle_reload || fail 'reload before route failure test was rejected'
state_set live_revision new
state_set delayed_probe_stop 8
if apache_lifecycle_probe example.test new; then fail 'failed restart was reported as a live route'; fi
[[ $(state_get unit_state) == inactive ]] || fail 'failed restart unexpectedly changed service state'
pass 'service failure after a correct route response is reported to the rollback caller'

reset_case
state_set unit_state inactive
if apache_lifecycle_reload; then fail 'intentionally stopped Apache was accepted'; fi
[[ $(state_get reload_calls) == 0 && $(state_get start_calls) == 0 ]] || fail 'intentionally stopped Apache was started or signaled'
apache_lifecycle_recover || fail 'rollback rejected the previously stopped service state'
if apache_lifecycle_reload; then fail 'rollback reload accepted an intentionally stopped service'; fi
[[ $(state_get reload_calls) == 0 && $(state_get start_calls) == 0 ]] || fail 'rollback restarted an Apache service that was stopped before the operation'
pass 'intentionally stopped Apache is left untouched'

reset_case
state_set stop_at_snapshot 2
state_set stop_job_pending 1
if apache_lifecycle_reload; then fail 'an intentional stop transition during the operation was accepted'; fi
apache_lifecycle_recover || fail 'rollback rejected the intentional stop transition'
[[ $(state_get reload_calls) == 1 && $(state_get start_calls) == 0 ]] || fail 'rollback restarted Apache after observing an intentional stop transition'
pass 'an observed intentional stop transition stays stopped through rollback'

reset_case
state_set stop_at_snapshot 2
state_set list_jobs_fails 1
if apache_lifecycle_reload; then fail 'Apache reload was accepted after stop-job inspection failed'; fi
apache_lifecycle_recover || fail 'rollback could not preserve Apache while stop intent was unknown'
[[ $(state_get reload_calls) == 1 && $(state_get start_calls) == 0 ]] || fail 'Apache was restarted after systemd stop-job inspection failed'
pass 'systemd stop-job inspection failure preserves the stopped service and blocks false recovery'

reset_case
state_set stop_at_snapshot 2
state_set stop_job_pending 0
apache_lifecycle_reload || fail 'Apache did not recover after an unexpected deactivation'
[[ $(state_get start_calls) == 1 && $(state_get unit_state) == active ]] || fail 'unexpected deactivation did not restore Apache availability'
pass 'an unexpected deactivation without a systemd stop job is recovered and the new configuration is reloaded'

reset_case
state_set reload_stops 1
state_set recover_at_snapshot 4
apache_lifecycle_reload || fail 'successful systemd restart transition was not observed'
[[ $(state_get reload_calls) == 1 && $(state_get start_calls) == 0 && $(state_get unit_pid) == 200 ]] || fail 'systemd restart transition was not verified by process identity'
pass 'successful systemd process replacement is observed'

reset_case
state_set signal_fails 1
if apache_lifecycle_reload; then fail 'failed graceful signal was accepted'; fi
[[ $(state_get unit_state) == inactive && $(state_get unit_pid) == 0 &&
   $(state_get start_calls) == 0 ]] || fail 'failed graceful signal launched an unmanaged or replacement Apache process'
pass 'Apache exit between state check and graceful signal fails without launching an unmanaged process'

reset_case
state_set reload_stops 1
state_set start_fails 1
if apache_lifecycle_reload; then fail 'failed systemd recovery was accepted'; fi
[[ $(state_get start_calls) == 1 && $(state_get unit_state) == inactive ]] || fail 'failed recovery did not preserve the failed state for diagnostics'
pass 'failed restart is attempted and reported'

reset_case
state_set timeout_start_usec 20s
state_set reload_ack_at_snapshot 17
reload_started=$SECONDS
apache_lifecycle_reload || fail 'Apache reload taking longer than the old fixed 12-second limit was rejected despite the unit timeout'
(( SECONDS - reload_started >= 15 )) || fail 'delayed Apache acknowledgement fixture did not cross the former fixed timeout'
pass 'graceful reload acknowledgement uses the bounded systemd unit timeout under slow configuration loading'

reset_case
state_set timeout_start_usec infinity
if apache_lifecycle_reload; then fail 'an unbounded systemd reload timeout was accepted'; fi
[[ $(state_get reload_calls) == 0 ]] || fail 'Apache was signaled despite an unbounded reload budget'
pass 'unbounded Apache reload timeout fails before signaling the service'

reset_case
state_set live_revision new
apache_lifecycle_probe example.test new || fail 'new revision was not live before rollback test'
state_set live_revision old
apache_lifecycle_probe example.test old || fail 'previous route revision did not recover during rollback'
pass 'rollback is verified against the previous live route revision'

reset_case
state_set live_domain other.example.test
state_set live_revision 0123456789abcdef0123456789abcdef
apache_lifecycle_probe example.test absent || fail 'an unrelated default vhost marker was mistaken for the deleted route'
pass 'deleted-route verification accepts an unrelated Apache fallback vhost'

reset_case
state_set live_domain example.test
state_set live_revision 0123456789abcdef0123456789abcdef
if apache_lifecycle_probe example.test absent any 0123456789abcdef0123456789abcdef; then fail 'a still-active route was accepted as deleted'; fi
pass 'deleted-route verification rejects the exact still-active route'

reset_case
state_set live_domain other.example.test
state_set live_revision 0123456789abcdef0123456789abcdef
apache_lifecycle_probe example.test absent any fedcba9876543210fedcba9876543210 || fail 'a legacy fallback revision was mistaken for the deleted route'
pass 'legacy route revisions remain distinguishable from unrelated fallback vhosts'

reset_case
state_set live_domain other.example.test
state_set live_revision 0123456789abcdef0123456789abcdef
if apache_lifecycle_probe example.test absent any 0123456789abcdef0123456789abcdef; then fail 'a legacy marker for the deleted route was accepted'; fi
pass 'a still-active legacy route revision prevents false-success deletion'

reset_case
state_set live_revision current
state_set live_http_status 302
state_set live_tls_status 503
apache_lifecycle_probe example.test current 503 || fail 'HTTPS suspension behind an HTTP redirect was not verified'
pass 'suspension follows only the explicitly local HTTPS route and verifies 503'

state_set live_tls_status 200
apache_lifecycle_probe example.test current non-503 || fail 'HTTPS resume behind an HTTP redirect was not verified'
pass 'resume verifies the HTTPS route is no longer suspended'

diagnostic_state=$(apache_lifecycle_report_service_state 2>&1) || fail 'Apache systemd diagnostics failed'
[[ $diagnostic_state == *'Apache systemd process and resource state:'* &&
   $diagnostic_state == *'Result=success'* ]] || fail 'Apache diagnostics omitted systemd process exit state'
pass 'Apache failure diagnostics include systemd process exit and resource properties'

# Batch route response checks stay bounded as the domain group grows. The
# stub deliberately takes long enough that a serial implementation would
# exceed the deadline asserted below, while the eight-wide waves complete.
probe_bin=$work/probe-bin
mkdir -p -- "$probe_bin" || fail 'could not create batch probe stub directory'
unset -f curl
cat >"$probe_bin/curl" <<'CURL_STUB'
#!/usr/bin/env bash
set -eu
url=${!#}
domain=${url#http://}
domain=${domain%%/*}
sleep 0.15
if [[ ${APACHE_PROBE_FAIL_DOMAIN:-} == "$domain" ]]; then
  printf 'HTTP/1.1 200 OK\r\nX-StePanel-Route-Domain: wrong.example.test\r\nX-StePanel-Route-Revision: 0123456789abcdef0123456789abcdef\r\n\r\n\nSTEPANEL_STATUS=200'
else
  printf 'HTTP/1.1 200 OK\r\nX-StePanel-Route-Domain: %s\r\nX-StePanel-Route-Revision: 0123456789abcdef0123456789abcdef\r\n\r\n\nSTEPANEL_STATUS=200' "$domain"
fi
CURL_STUB
chmod 0755 "$probe_bin/curl" || fail 'could not enable batch probe stub'
probe_pairs=()
for ((probe_index=0; probe_index<32; probe_index++)); do
  probe_pairs+=("site-${probe_index}.example.test" 0123456789abcdef0123456789abcdef)
done
for probe_count in 2 4 8 16 32; do
  probe_started=$(date +%s%N)
  PATH="$probe_bin:$PATH" apache_lifecycle_probe_batch_routes "${probe_pairs[@]:0:probe_count*2}" || fail "$probe_count-domain parallel route verification failed"
  probe_finished=$(date +%s%N)
  probe_elapsed_ms=$(((probe_finished - probe_started) / 1000000))
  (( probe_elapsed_ms < 2500 )) || fail "$probe_count-domain probes exceeded bounded-wave budget (${probe_elapsed_ms}ms)"
  pass "$probe_count-domain Apache route probes complete in bounded parallel waves (${probe_elapsed_ms}ms)"
done
if APACHE_PROBE_FAIL_DOMAIN=site-31.example.test PATH="$probe_bin:$PATH" apache_lifecycle_probe_batch_routes "${probe_pairs[@]}"; then
  fail 'a mismatched final-domain response was accepted by batch verification'
fi
pass 'batch verification rejects a failed response from the final domain'

# Interrupted journal recovery must verify the removed group once, rather
# than spending the restart horizon separately for every route.
route_batch_journal_read() {
  route_batch_journal_transaction=0123456789abcdef0123456789abcdef
  route_batch_journal_site=demo
  route_batch_journal_domains=(one.example.test two.example.test three.example.test)
  return 0
}
route_batch_journal_dir=$work/recovery-journal
config_root=$work/recovery-routes
route_batch_journal_routes_owned() { return 1; }
route_batch_journal_remove_routes() { return 0; }
route_batch_journal_clear() { return 0; }
apache_test() { return 0; }
apache_lifecycle_snapshot() {
  printf 'ActiveState=active\nMainPID=100\n'
}
apache_lifecycle_recover() { return 0; }
apache_lifecycle_reload() { return 0; }
apache_lifecycle_probe_batch() {
  printf '%s\n' "$@" >> "$work/recovery-probes"
}
route_batch_journal_read "$route_batch_journal_dir" apache || fail 'Apache recovery journal fixture was unreadable'
[[ $route_batch_journal_site == demo && ${#route_batch_journal_domains[@]} == 3 ]] ||
  fail 'Apache recovery journal fixture did not preserve its grouped site and member set'
apache_recover_pending_batch || fail 'interrupted Apache route batch recovery failed'
[[ $(wc -l < "$work/recovery-probes") == 6 ]] || fail 'interrupted Apache rollback did not verify all three domains in one grouped call'
[[ $(cat "$work/recovery-probes") == $'one.example.test\nabsent\ntwo.example.test\nabsent\nthree.example.test\nabsent' ]] ||
  fail 'interrupted Apache rollback passed incorrect grouped route expectations'
pass 'interrupted Apache batch recovery verifies every removed route in one grouped probe'
