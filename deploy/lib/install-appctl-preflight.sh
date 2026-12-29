#!/usr/bin/env bash

# Verify the installed helper accepts the global, site-less scheduled-task
# inventory call before starting panel services. A stale helper otherwise
# reports "invalid site" after the candidate is running and leaves readiness
# degraded until the installer rolls the host back.
install_preflight_appctl_task_inventory() {
  local helper=$1 expected_source=${2:-} output status installed_hash expected_hash

  if [[ ! -f $helper || -L $helper || ! -x $helper ]]; then
    printf 'The installed application helper is missing or unsafe: %s\n' "$helper" >&2
    return 1
  fi

  if [[ -n $expected_source ]]; then
    if [[ ! -f $expected_source || -L $expected_source ]]; then
      printf 'The installer application helper source is missing or unsafe: %s\n' "$expected_source" >&2
      return 1
    fi
    installed_hash=$(sha256sum < "$helper") || return 1
    expected_hash=$(sha256sum < "$expected_source") || return 1
    installed_hash=${installed_hash%% *}
    expected_hash=${expected_hash%% *}
    if [[ $installed_hash != "$expected_hash" ]]; then
      printf 'The installed application helper does not match the installer candidate (installed SHA-256 %s; candidate SHA-256 %s). Refusing to activate StePanel services.\n' \
        "$installed_hash" "$expected_hash" >&2
      printf 'Installed helper: %s\nInstaller candidate: %s\n' "$helper" "$expected_source" >&2
      return 1
    fi
  fi

  if output=$("$helper" task-pending-list 2>&1 >/dev/null); then
    return 0
  else
    status=$?
  fi

  printf 'The installed application helper failed its site-less scheduled-task inventory check (exit %s): %s\n' \
    "$status" "${output:-no diagnostic output}" >&2
  printf 'Expected helper: %s\n' "$helper" >&2
  if [[ -n $expected_source ]]; then
    printf 'Installer helper SHA-256: ' >&2
    sha256sum -- "$expected_source" >&2 || true
    printf 'Installed helper SHA-256: ' >&2
    sha256sum -- "$helper" >&2 || true
  fi
  if [[ ${output:-} == *'invalid site'* ]]; then
    local trace trace_status
    if trace=$(bash -x "$helper" task-pending-list 2>&1 >/dev/null); then
      trace_status=0
    else
      trace_status=$?
    fi
    printf 'Helper argument-validation trace (exit %s):\n' "$trace_status" >&2
    # The failing branch exits during global argument validation. Keep only
    # that prefix and remove printf trace lines, which may contain tenant IDs.
    sed -n '1,30{/^[[:space:]]*+[[:space:]]*printf /d;p;}' <<<"$trace" >&2
  fi
  return 1
}
