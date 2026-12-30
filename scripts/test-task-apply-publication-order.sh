#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
helper="$root/deploy/integrations/stepanel-appctl"
section=$(sed -n '/^  task-apply)/,/^  task-validate)/p' "$helper")
[[ -n $section ]] || { echo 'could not read task-apply implementation' >&2; exit 1; }

line_of() {
  local needle=$1 line
  line=$(grep -nF -- "$needle" <<<"$section" | head -n 1 | cut -d: -f1)
  [[ $line =~ ^[0-9]+$ ]] || { echo "task-apply is missing publication boundary: $needle" >&2; exit 1; }
  printf '%s\n' "$line"
}

validate=$(line_of 'systemd-analyze verify "$staged_unit" "$staged_timer"')
journal=$(line_of 'task_publication_pending "$task_root" "$name" "$task_generation"')
script_generation=$(line_of 'mv -f -- "$staged" "$script"')
notify_generation=$(line_of 'mv -f -- "$notify_staged" "$notify_env"')
disable=$(line_of 'if ! disable_task_timer "$site" "$name"; then')
disable_journal=$(line_of 'if ! task_disable_pending "$task_root" "$name"; then')
service=$(line_of 'mv -f -- "$staged_unit" "/etc/systemd/system/$unit"')
timer=$(line_of 'mv -f -- "$staged_timer" "/etc/systemd/system/$timer"')
durable=$(line_of 'sync -- "$task_systemd_unit_dir"')
reload=$(line_of 'systemctl daemon-reload')
activate=$(line_of 'if [[ $enabled == 1 ]]; then')

if ! (( validate < journal && journal < script_generation && script_generation < notify_generation &&
        notify_generation < disable && disable < disable_journal && disable_journal < service &&
        service < timer && timer < durable && durable < reload && reload < activate )); then
  echo 'task-apply must validate staged units, journal before publishing either generation artifact, disable and journal the timer, publish both unit files durably, reload systemd, then activate desired state' >&2
  exit 1
fi

smoke="$root/deploy/lab/task-safeguards-smoke.sh"
grep -Fq 'trap '\''diagnose "$?" "$BASH_COMMAND" "$LINENO"'\'' ERR' "$smoke" || {
  echo 'installed-host task smoke does not preserve the failing command and line in diagnostics' >&2
  exit 1
}
grep -Fq 'scheduled task smoke failed at line $failed_line (exit $status): $failed_command' "$smoke" || {
  echo 'installed-host task smoke does not report its failing assertion' >&2
  exit 1
}
failure_trap=$(sed -n "s/^trap '\(.*\)' ERR$/\1/p" "$smoke")
failure_context=$(bash -c '
diagnose() { printf "line=%s command=%s\\n" "$3" "$2"; }
trap "$1" ERR
false
' _ "$failure_trap" 2>&1 || true)
grep -Fxq 'line=4 command=false' <<< "$failure_context" || {
  echo "failure trap did not preserve command and source line: $failure_context" >&2
  exit 1
}
grep -Fq 'STEPANEL_TASK_TEST_KILL_PHASE="$phase"' "$smoke" || {
  echo 'installed-host task smoke no longer interrupts scheduled-task publication' >&2
  exit 1
}
grep -Fq '[[ $kill_status == 137 ]]' "$smoke" || {
  echo 'installed-host task smoke accepts ordinary helper failures as SIGKILL interruptions' >&2
  exit 1
}
for phase in units-stage-sync generation-sync publication-intent-sync publication-intent script task-root-sync notify disable-intent disable-stop disable-link disable-reload journal service timer unit-dir-sync publication-reload enable-link enable-reload enable-start service-fail timer-fail; do
  grep -Fq "$phase" "$smoke" || {
    echo "installed-host task smoke is missing the $phase interruption boundary" >&2
    exit 1
  }
done
for phase in service-fail timer-fail publication-service publication-timer publication-reload-fail; do
  grep -Fq "for phase in service-fail timer-fail publication-service publication-timer publication-reload-fail; do" "$smoke" || {
    echo "installed-host task smoke is missing injected publication failure coverage for $phase" >&2
    exit 1
  }
done
grep -Fq 'timer remained active during interrupted publication at $phase' "$smoke" || {
  echo 'installed-host task smoke does not verify timer inactivity after publication interruption' >&2
  exit 1
}
grep -Fq 'publication interruption at $phase lost its durable reconciliation marker' "$smoke" || {
  echo 'installed-host task smoke does not verify durable recovery after publication interruption' >&2
  exit 1
}
grep -Fq 'task_publication_complete "$task_root" "$name"' "$helper" || {
  echo 'successful task activation does not clear its durable publication journal' >&2
  exit 1
}
grep -Fq 'Message recipient disconnected from message bus without replying' "$smoke" &&
  grep -Fq 'STEPANEL_TASK_TEST_KILL_PHASE=publication-reload-dbus' "$smoke" &&
  grep -Fq 'stepanel_retry_task_apply' "$smoke" || {
    echo 'installed-host task smoke does not exercise recovery from the observed systemd D-Bus disconnect' >&2
    exit 1
  }
grep -Fq '"/var/lib/stepanel/tasks/$site/$name.publish-pending"' "$helper" || {
  echo 'task deletion does not include an interrupted publication journal' >&2
  exit 1
}

echo 'scheduled-task publication ordering and interruption assertions passed'
