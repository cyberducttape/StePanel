#!/usr/bin/env bash

# stepanel_retry_task_apply APPCTL ARGS...
# Retry only the observed systemd manager disconnect. task-apply leaves a
# durable publication journal and a disabled timer on this error, making the
# same operation safe to replay. Other failures remain visible immediately.
stepanel_retry_task_apply() {
  local appctl=$1 attempts=0 output status
  shift
  while (( attempts < 3 )); do
    attempts=$((attempts + 1))
    if output=$("$appctl" "$@" 2>&1); then
      [[ -z $output ]] || printf '%s\n' "$output"
      return 0
    else
      status=$?
    fi
    [[ -z $output ]] || printf '%s\n' "$output" >&2
    [[ $output == *'Message recipient disconnected from message bus without replying'* ]] || return "$status"
    (( attempts < 3 )) || return "$status"
    printf 'retrying scheduled-task publication after transient systemd D-Bus disconnect (%d/3)\n' "$attempts" >&2
    sleep 0.2
  done
  return 1
}
