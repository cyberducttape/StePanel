#!/usr/bin/env bash
set -Eeuo pipefail

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

run_unprivileged() {
  if [[ $EUID -eq 0 ]]; then
    command -v runuser >/dev/null 2>&1 || { echo 'runuser is required for the unprivileged installer argument test' >&2; exit 1; }
    runuser -u nobody -- bash "$repo/install.sh" "$@"
  else
    bash "$repo/install.sh" "$@"
  fi
}

run_guided_unprivileged() {
  if [[ $EUID -eq 0 ]]; then
    command -v runuser >/dev/null 2>&1 || { echo 'runuser is required for the guided installer argument test' >&2; exit 1; }
    runuser -u nobody -- bash "$repo/scripts/install-guided.sh" "$@"
  else
    bash "$repo/scripts/install-guided.sh" "$@"
  fi
}

help_output=$(run_unprivileged --help)
[[ $help_output == *'usage: sudo ./install.sh'* ]] || {
  echo 'installer --help did not print usage for an unprivileged user' >&2
  exit 1
}

if conflict_output=$(run_unprivileged --caddy-cache --no-caddy-cache 2>&1); then
  echo 'installer accepted contradictory Caddy cache options' >&2
  exit 1
fi
[[ $conflict_output == *'--caddy-cache and --no-caddy-cache cannot be combined'* ]] || {
  echo "installer did not explain the conflicting Caddy cache options: $conflict_output" >&2
  exit 1
}

guided_help=$(run_guided_unprivileged --help)
[[ $guided_help == *'usage:'* ]] || {
  echo 'guided installer --help did not print usage for an unprivileged user' >&2
  exit 1
}

if guided_conflict_output=$(run_guided_unprivileged --no-caddy-cache --caddy-cache 2>&1); then
  echo 'guided installer accepted contradictory Caddy cache options' >&2
  exit 1
fi
[[ $guided_conflict_output == *'--caddy-cache and --no-caddy-cache cannot be combined'* ]] || {
  echo "guided installer did not explain the conflicting Caddy cache options: $guided_conflict_output" >&2
  exit 1
}

echo 'installer help and Caddy cache option contracts passed'
