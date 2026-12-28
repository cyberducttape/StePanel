#!/usr/bin/env bash

# Verify the installed helper accepts the global, site-less scheduled-task
# inventory call before starting panel services. A stale helper otherwise
# reports "invalid site" after the candidate is running and leaves readiness
# degraded until the installer rolls the host back.
install_preflight_appctl_task_inventory() {
  local helper=$1 output status

  if [[ ! -f $helper || -L $helper || ! -x $helper ]]; then
    printf 'The installed application helper is missing or unsafe: %s\n' "$helper" >&2
    return 1
  fi

  if output=$("$helper" task-pending-list 2>&1 >/dev/null); then
    return 0
  else
    status=$?
  fi

  printf 'The installed application helper failed its site-less scheduled-task inventory check (exit %s): %s\n' \
    "$status" "${output:-no diagnostic output}" >&2
  printf 'Expected helper: %s\n' "$helper" >&2
  return 1
}
