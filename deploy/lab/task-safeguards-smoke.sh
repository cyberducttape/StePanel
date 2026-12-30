#!/usr/bin/env bash
set -Eeuo pipefail

[[ $EUID -eq 0 ]] || { echo 'task safeguards smoke must run as root' >&2; exit 1; }
command -v systemd-analyze >/dev/null
command -v python3 >/dev/null

site=${1:-ci-smoke}
appctl=/usr/local/sbin/stepanel-appctl
name=smoke-task
unit="stepanel-task-$site-$name.service"
timer="stepanel-task-$site-$name.timer"
cleanup() {
  "$appctl" task-delete "$site" "$name" >/dev/null 2>&1 || true
  [[ -z ${kill_bin:-} ]] || rm -rf -- "${kill_bin:?}"
  [[ -z ${STEPANEL_TEST_STATE_DIR:-} ]] || rm -rf -- "${STEPANEL_TEST_STATE_DIR:?}"
}
diagnose() {
  local status=$1 failed_command=$2 failed_line=$3
  echo "scheduled task smoke failed at line $failed_line (exit $status): $failed_command" >&2
  systemctl status "$unit" "$timer" --no-pager >&2 || true
  journalctl -u "$unit" -u "$timer" --no-pager -n 100 >&2 || true
  echo 'system manager state at scheduled task failure:' >&2
  ps -p 1 -o pid,stat,comm,args >&2 || true
  systemctl is-system-running >&2 || true
  systemctl show --property=Version --property=Features --no-pager >&2 || true
  systemctl status dbus.service systemd-journald.service --no-pager >&2 || true
  journalctl -b _PID=1 --no-pager -n 100 >&2 || true
  journalctl -b -u dbus.service -u systemd-journald.service --no-pager -n 100 >&2 || true
  dmesg --ctime 2>&1 | tail -n 100 >&2 || true
  free -h >&2 || true
  df -h /run /var/lib/systemd >&2 || true
  return "$status"
}
trap cleanup EXIT
trap 'diagnose "$?" "$BASH_COMMAND" "$LINENO"' ERR
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=task-apply-retry.sh
. "$script_dir/task-apply-retry.sh"

apply_task() {
  stepanel_retry_task_apply "$appctl" task-apply "$site" "$name" shell '*-*-* 00:00:00' "${4:-0}" 30 "$1" 60 "${2:-run_once}" 100 128 64 "${3:-}"
}
apply_task_once() {
  "$appctl" task-apply "$site" "$name" shell '*-*-* 00:00:00' "${4:-0}" 30 "$1" 60 "${2:-run_once}" 100 128 64 "${3:-}"
}

kill_bin=$(mktemp -d)
cat > "$kill_bin/mv" <<'MOCK_MV'
#!/usr/bin/env bash
set -euo pipefail
destination=${!#}
matched=0
phase=${STEPANEL_TASK_TEST_KILL_PHASE:-}
case $phase in
  service-fail)
    if [[ $destination == /etc/systemd/system/"$STEPANEL_TEST_UNIT" ]]; then
      echo 'injected scheduled-task service publication failure' >&2
      exit 73
    fi
    ;;
  timer-fail)
    if [[ $destination == /etc/systemd/system/"$STEPANEL_TEST_TIMER" ]]; then
      echo 'injected scheduled-task timer publication failure' >&2
      exit 73
    fi
    ;;
  script) if [[ $destination == /var/lib/stepanel/tasks/"$STEPANEL_TEST_SITE"/"$STEPANEL_TEST_NAME".*.sh ]]; then matched=1; fi ;;
  notify) if [[ $destination == /var/lib/stepanel/tasks/"$STEPANEL_TEST_SITE"/"$STEPANEL_TEST_NAME".*.env ]]; then matched=1; fi ;;
  disable-intent|journal)
    if [[ $destination == /var/lib/stepanel/tasks/"$STEPANEL_TEST_SITE"/"$STEPANEL_TEST_NAME".disable-pending ]]; then
      count_file="$STEPANEL_TEST_STATE_DIR/journals"
      count=0
      [[ ! -f $count_file ]] || read -r count < "$count_file"
      count=$((count + 1))
      printf '%s\n' "$count" > "$count_file"
      if [[ $phase == disable-intent && $count == 1 ]] || [[ $phase == journal && $count == 2 ]]; then matched=1; fi
    fi
    ;;
  publication-intent)
    [[ $destination == /var/lib/stepanel/tasks/"$STEPANEL_TEST_SITE"/"$STEPANEL_TEST_NAME".publish-pending ]] && matched=1
    ;;
  publication-service|publication-timer)
    if [[ $phase == publication-service && $destination == /etc/systemd/system/"$STEPANEL_TEST_UNIT" ]] ||
       [[ $phase == publication-timer && $destination == /etc/systemd/system/"$STEPANEL_TEST_TIMER" ]]; then
      echo "injected scheduled-task $phase rename failure" >&2
      exit 73
    fi
    ;;
  service) if [[ $destination == /etc/systemd/system/"$STEPANEL_TEST_UNIT" ]]; then matched=1; fi ;;
  timer) if [[ $destination == /etc/systemd/system/"$STEPANEL_TEST_TIMER" ]]; then matched=1; fi ;;
esac
/usr/bin/mv "$@"
if (( matched )); then kill -KILL "$PPID"; fi
MOCK_MV
cat > "$kill_bin/sync" <<'MOCK_SYNC'
#!/usr/bin/env bash
set -euo pipefail
phase=${STEPANEL_TASK_TEST_KILL_PHASE:-}
matched=0
for path in "$@"; do
  case $phase in
    units-stage-sync)
      [[ $path == /etc/systemd/system/stepanel-task-"$STEPANEL_TEST_SITE"-"$STEPANEL_TEST_NAME".*.service ||
         $path == /etc/systemd/system/stepanel-task-"$STEPANEL_TEST_SITE"-"$STEPANEL_TEST_NAME".*.timer ]] && matched=1
      ;;
    generation-sync)
      [[ $path == /var/lib/stepanel/tasks/"$STEPANEL_TEST_SITE"/.stepanel-task.* ||
         $path == /var/lib/stepanel/tasks/"$STEPANEL_TEST_SITE"/.stepanel-task-env.* ]] && matched=1
      ;;
    publication-intent-sync)
      [[ $path == /var/lib/stepanel/tasks/"$STEPANEL_TEST_SITE"/."$STEPANEL_TEST_NAME".publish-pending.* ]] && matched=1
      ;;
    task-root-sync)
      [[ $path == /var/lib/stepanel/tasks/"$STEPANEL_TEST_SITE" ]] && matched=1
      ;;
    unit-dir-sync)
      [[ $path == /etc/systemd/system ]] && matched=1
      ;;
  esac
done
/usr/bin/sync "$@"
if (( matched )); then kill -KILL "$PPID"; fi
MOCK_SYNC
cat > "$kill_bin/systemctl" <<'MOCK_SYSTEMCTL'
#!/usr/bin/env bash
set -euo pipefail
phase=${STEPANEL_TASK_TEST_KILL_PHASE:-}
target="stepanel-task-$STEPANEL_TEST_SITE-$STEPANEL_TEST_NAME.timer"
matched=0
case "$phase:$*" in
  "disable-stop:stop $target") matched=1 ;;
  "disable-link:--no-reload disable $target") matched=1 ;;
  "enable-link:--no-reload enable $target") matched=1 ;;
  "enable-start:start $target") matched=1 ;;
  disable-reload:daemon-reload)
    count_file="$STEPANEL_TEST_STATE_DIR/daemon-reloads"
    count=0
    [[ ! -f $count_file ]] || read -r count < "$count_file"
    count=$((count + 1))
    printf '%s\n' "$count" > "$count_file"
    (( count == 1 )) && matched=1
    ;;
  publication-reload:daemon-reload)
    count_file="$STEPANEL_TEST_STATE_DIR/daemon-reloads"
    count=0
    [[ ! -f $count_file ]] || read -r count < "$count_file"
    count=$((count + 1))
    printf '%s\n' "$count" > "$count_file"
    (( count == 2 )) && matched=1
    ;;
  publication-reload-fail:daemon-reload)
    count_file="$STEPANEL_TEST_STATE_DIR/daemon-reloads"
    count=0
    [[ ! -f $count_file ]] || read -r count < "$count_file"
    count=$((count + 1))
    printf '%s\n' "$count" > "$count_file"
    if (( count == 2 )); then
      echo 'injected systemd publication reload failure' >&2
      exit 74
    fi
    ;;
  publication-reload-dbus:daemon-reload)
    count_file="$STEPANEL_TEST_STATE_DIR/daemon-reloads"
    count=0
    [[ ! -f $count_file ]] || read -r count < "$count_file"
    count=$((count + 1))
    printf '%s\n' "$count" > "$count_file"
    if (( count == 2 )); then
      echo 'Reload daemon failed: Message recipient disconnected from message bus without replying' >&2
      exit 1
    fi
    ;;
  enable-reload:daemon-reload)
    count_file="$STEPANEL_TEST_STATE_DIR/daemon-reloads"
    count=0
    [[ ! -f $count_file ]] || read -r count < "$count_file"
    count=$((count + 1))
    printf '%s\n' "$count" > "$count_file"
    (( count == 3 )) && matched=1
    ;;
esac
/usr/bin/systemctl "$@"
if (( matched )); then kill -KILL "$PPID"; fi
MOCK_SYSTEMCTL
chmod 0755 "$kill_bin/mv" "$kill_bin/sync" "$kill_bin/systemctl"
STEPANEL_TEST_STATE_DIR=$(mktemp -d)
export STEPANEL_TEST_STATE_DIR

apply_task dHJ1ZQ== run_once https://example.test/task-notification
task_site_user=$(sed -n 's/^User=//p' "/etc/systemd/system/$unit" | head -n 1)
[[ $task_site_user =~ ^sp-[a-z0-9][a-z0-9-]{1,28}$ ]]
grep -Fq "task-notify $site $task_site_user $name " "/etc/systemd/system/$unit"
notify_generation=$(sed -n "s#^ExecStopPost=.*task-notify $site $task_site_user $name \([0-9][0-9-]*\) .*#\1#p" "/etc/systemd/system/$unit" | head -n 1)
[[ $notify_generation =~ ^[0-9]{1,20}-[0-9]+$ && -f "/var/lib/stepanel/tasks/$site/$name.$notify_generation.env" ]]
apply_task dHJ1ZQ== run_once '' 1

for phase in units-stage-sync generation-sync publication-intent-sync publication-intent script task-root-sync notify disable-intent disable-stop disable-link disable-reload journal service timer unit-dir-sync publication-reload enable-link enable-reload enable-start; do
  # Start each attempt from a live enabled timer. Before disable is durable,
  # interruption must preserve its old unit pair; after disable starts, the
  # journal must survive until the desired task has been reapplied.
  apply_task dHJ1ZQ== run_once https://example.test/task-notification 1
  old_service_sha=$(sha256sum "/etc/systemd/system/$unit")
  old_timer_sha=$(sha256sum "/etc/systemd/system/$timer")
  old_generation=''
  if PATH="$kill_bin:$PATH" STEPANEL_TASK_TEST_KILL_PHASE="$phase" STEPANEL_TEST_SITE="$site" STEPANEL_TEST_NAME="$name" STEPANEL_TEST_UNIT="$unit" STEPANEL_TEST_TIMER="$timer" apply_task dHJ1ZQ== run_once https://example.test/task-notification 1; then
    echo "scheduled task publication interruption at $phase was not observed" >&2
    exit 1
  else
    kill_status=$?
  fi
  [[ $kill_status == 137 ]] || {
    echo "scheduled task publication at $phase failed with status $kill_status instead of being SIGKILLed" >&2
    exit 1
  }
  if [[ -f "/var/lib/stepanel/tasks/$site/$name.publish-pending" ]]; then
    old_generation=$(<"/var/lib/stepanel/tasks/$site/$name.publish-pending")
  fi
  [[ ! -e "$STEPANEL_TEST_STATE_DIR/daemon-reloads" ]] || rm -f -- "$STEPANEL_TEST_STATE_DIR/daemon-reloads"
  [[ ! -e "$STEPANEL_TEST_STATE_DIR/journals" ]] || rm -f -- "$STEPANEL_TEST_STATE_DIR/journals"
  if [[ $phase == units-stage-sync || $phase == generation-sync || $phase == script ||
        $phase == task-root-sync || $phase == notify || $phase == disable-intent ||
        $phase == disable-stop || $phase == disable-link || $phase == disable-reload || $phase == journal ]]; then
    [[ $(sha256sum "/etc/systemd/system/$unit") == "$old_service_sha" &&
       $(sha256sum "/etc/systemd/system/$timer") == "$old_timer_sha" ]] || {
      echo "interruption at $phase changed the stable units before publication" >&2
      exit 1
    }
  fi
  if [[ $phase == disable-intent ]]; then
    [[ $(systemctl show "$timer" --property=ActiveState --value) == active ]] && systemctl is-enabled --quiet "$timer" || {
      echo 'disable intent interruption unexpectedly stopped or disabled the prior timer' >&2
      exit 1
    }
  fi
  if [[ $phase == disable-intent || $phase == disable-stop || $phase == disable-link || $phase == disable-reload ||
        $phase == journal || $phase == service || $phase == timer || $phase == unit-dir-sync ||
        $phase == publication-reload || $phase == enable-link || $phase == enable-reload ||
        $phase == enable-start ]]; then
    [[ $(systemctl show "$timer" --property=ActiveState --value) == inactive ||
       $phase == enable-start || $phase == disable-intent ]] || {
      echo "timer remained active during interrupted publication at $phase" >&2
      exit 1
    }
    [[ -f "/var/lib/stepanel/tasks/$site/$name.disable-pending" ]] || {
      echo "publication interruption at $phase lost its durable reconciliation marker" >&2
      exit 1
    }
  fi
  if [[ $phase == enable-start ]]; then
    systemctl is-enabled --quiet "$timer" || {
      echo 'timer did not remain enabled after an interruption at its activation boundary' >&2
      exit 1
    }
  fi
  apply_task dHJ1ZQ== run_once https://example.test/task-notification 1
  if [[ -n $old_generation && $phase != service && $phase != timer && $phase != unit-dir-sync &&
        $phase != publication-reload && $phase != enable-link && $phase != enable-reload && $phase != enable-start ]]; then
    [[ ! -e "/var/lib/stepanel/tasks/$site/$name.$old_generation.sh" &&
       ! -e "/var/lib/stepanel/tasks/$site/$name.$old_generation.env" ]] || {
      echo "unreferenced scheduled-task generation survived recovery at $phase" >&2
      exit 1
    }
  fi
  active_script=$(sed -n 's#^ExecStart=.* /bin/bash \(/var/lib/stepanel/tasks/[^ ]*\.sh\)$#\1#p' "/etc/systemd/system/$unit" | head -n 1)
  [[ -f $active_script && ! -L $active_script ]] || {
    echo "scheduled task recovery at $phase did not leave a complete referenced script" >&2
    exit 1
  }
done

# A systemd D-Bus disconnect can make daemon-reload's outcome uncertain. The
# helper leaves the timer disabled with a durable publication journal; retry
# the same idempotent operation and require the task to converge to active.
apply_task dHJ1ZQ== run_once https://example.test/task-notification 1
if PATH="$kill_bin:$PATH" STEPANEL_TASK_TEST_KILL_PHASE=publication-reload-dbus STEPANEL_TEST_SITE="$site" STEPANEL_TEST_NAME="$name" STEPANEL_TEST_UNIT="$unit" STEPANEL_TEST_TIMER="$timer" apply_task dHJ1ZQ== run_once https://example.test/task-notification 1; then
  [[ $(systemctl show "$timer" --property=ActiveState --value) == active ]] || {
    echo 'scheduled task did not become active after a transient D-Bus disconnect' >&2
    exit 1
  }
else
  echo 'scheduled task did not recover after a transient systemd D-Bus disconnect' >&2
  exit 1
fi
rm -f -- "$STEPANEL_TEST_STATE_DIR/daemon-reloads"

# Ordinary command failures must be reported just like interruptions. Once
# the old timer is stopped, a failed unit publication must leave the durable
# marker available and let the next apply reconcile to a complete active pair.
for phase in service-fail timer-fail publication-service publication-timer publication-reload-fail; do
  apply_task dHJ1ZQ== run_once https://example.test/task-notification 1
  if PATH="$kill_bin:$PATH" STEPANEL_TASK_TEST_KILL_PHASE="$phase" STEPANEL_TEST_SITE="$site" STEPANEL_TEST_NAME="$name" STEPANEL_TEST_UNIT="$unit" STEPANEL_TEST_TIMER="$timer" apply_task_once dHJ1ZQ== run_once https://example.test/task-notification 1; then
    echo "scheduled task unit publication failure at $phase was reported as success" >&2
    exit 1
  else
    publication_status=$?
  fi
  [[ $publication_status != 0 ]] || { echo "publication failure at $phase returned success" >&2; exit 1; }
  [[ $(systemctl show "$timer" --property=ActiveState --value) == inactive &&
     -f "/var/lib/stepanel/tasks/$site/$name.publish-pending" ]] || {
    echo "publication failure at $phase did not preserve a disabled timer and recovery journal" >&2
    exit 1
  }
  apply_task dHJ1ZQ== run_once https://example.test/task-notification 1
  [[ $(systemctl show "$timer" --property=ActiveState --value) == active ]] || {
    echo "publication recovery after $phase did not reactivate the timer" >&2
    exit 1
  }
done
rm -rf -- "${STEPANEL_TEST_STATE_DIR:?}"
[[ -z $(find "/var/lib/stepanel/tasks/$site" -maxdepth 1 -type f \( -name '.stepanel-task.*' -o -name '.stepanel-task-env.*' -o -name ".$name.publish-pending.*" \) -print -quit) ]] || {
  echo 'scheduled task recovery left a verified staging remnant' >&2
  exit 1
}

apply_task dHJ1ZQ==
systemd-analyze verify "/etc/systemd/system/$unit" "/etc/systemd/system/$timer"
grep -Fxq 'Persistent=true' "/etc/systemd/system/$timer"
task_site_user=$(sed -n 's/^User=//p' "/etc/systemd/system/$unit" | head -n 1)
[[ $task_site_user =~ ^sp-[a-z0-9][a-z0-9-]{1,28}$ ]]
grep -Fq "task-start $site $task_site_user $name" "/etc/systemd/system/$unit"
grep -Fq "task-result $site $task_site_user $name" "/etc/systemd/system/$unit"
grep -Fq "/var/lib/stepanel/tasks/$site/$name." "/etc/systemd/system/$unit"
apply_task dHJ1ZQ== skip
grep -Fxq 'Persistent=false' "/etc/systemd/system/$timer"
# Keep the timer active while its file is removed below. The far-future
# schedule avoids running the task during the smoke test.
apply_task dHJ1ZQ== run_once '' 1

# Deleting a unit file does not unload an active timer from systemd. Exercise
# the real manager state that the disable/delete paths must reconcile instead
# of assuming an absent file means the timer is stopped.
[[ $(systemctl show "$timer" --property=LoadState --value) == loaded &&
   $(systemctl show "$timer" --property=ActiveState --value) == active ]] || {
  echo 'scheduled-task timer was not loaded and active before the missing-file recovery test' >&2
  exit 1
}
grep -Fxq "Description=StePanel scheduled task timer $site/$name" "/etc/systemd/system/$timer" || {
  echo 'scheduled-task timer identity changed before the missing-file recovery test' >&2
  exit 1
}
rm -f -- "/etc/systemd/system/$timer"
[[ $(systemctl show "$timer" --property=LoadState --value) == loaded &&
   $(systemctl show "$timer" --property=ActiveState --value) == active ]] || {
  echo 'systemd unloaded or stopped the timer before the missing-file recovery test' >&2
  exit 1
}
"$appctl" task-delete "$site" "$name"
[[ $(systemctl show "$timer" --property=ActiveState --value) == inactive ]] || {
  echo 'task deletion left a loaded timer active after its unit file disappeared' >&2
  exit 1
}
[[ ! -e "/etc/systemd/system/$unit" && ! -e "/etc/systemd/system/$timer" &&
   ! -e "/var/lib/stepanel/tasks/$site/$name.disable-pending" ]] || {
  echo 'task deletion left unit files or a pending-disable journal after missing-file recovery' >&2
  exit 1
}

# Deletion above deliberately removed the unit needed by the history and
# failure-threshold checks. Recreate the same task before exercising them.
apply_task dHJ1ZQ==

if "$appctl" task-validate "$site" '*-*-* *:00/1:00' 120 >/dev/null 2>&1; then
  echo 'task schedule below the minimum interval was accepted' >&2
  exit 1
fi

systemctl start "$unit"
history=$("$appctl" task-history "$site" "$name")
[[ $(python3 -c 'import json,sys; print(json.load(sys.stdin)["executions"][0]["result"])' <<< "$history") == success ]]

apply_task ZmFsc2U=
for _ in $(seq 1 10); do
  systemctl reset-failed "$unit" || true
  systemctl start "$unit" >/dev/null 2>&1 || true
done
history=$("$appctl" task-history "$site" "$name")
[[ $(python3 -c 'import json,sys; print(json.load(sys.stdin)["consecutive_failures"])' <<< "$history") == 10 ]]
[[ $(python3 -c 'import json,sys; print(json.load(sys.stdin)["auto_disabled_at"] > 0)' <<< "$history") == True ]]
[[ $(python3 -c 'import json,sys; print(json.load(sys.stdin)["enabled"])' <<< "$history") == False ]]

apply_task dHJ1ZQ==
for _ in $(seq 1 22); do systemctl reset-failed "$unit" || true; systemctl start "$unit"; done
history=$("$appctl" task-history "$site" "$name")
[[ $(python3 -c 'import json,sys; print(len(json.load(sys.stdin)["executions"]))' <<< "$history") == 20 ]]
[[ $(python3 -c 'import json,sys; print(json.load(sys.stdin)["consecutive_failures"])' <<< "$history") == 0 ]]

echo 'scheduled task safeguards smoke passed'
