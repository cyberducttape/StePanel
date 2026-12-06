#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT_DIR"

shard_count=${STEPANEL_RACE_SHARDS:-4}
package_timeout=${GO_RACE_PACKAGE_TIMEOUT:-10m}
[[ $shard_count =~ ^[1-9][0-9]*$ ]] || { echo 'STEPANEL_RACE_SHARDS must be a positive integer.' >&2; exit 64; }
report_dir=$(mktemp -d "${TMPDIR:-/tmp}/stepanel-race-json.XXXXXX")
trap 'rm -rf -- "$report_dir"' EXIT

root_package=$(go list .)
mapfile -t test_names < <(go test -list '^(Test|Example|Fuzz)' . | sed -n '/^\(Test\|Example\|Fuzz\)/p' | sed '/^TestWorkflowInterruption_/d')
(( ${#test_names[@]} > 0 )) || { echo 'No root-package tests were discovered for race sharding.' >&2; exit 1; }

declare -a shards=()
for ((i = 0; i < shard_count; i++)); do shards[i]=''; done
for ((i = 0; i < ${#test_names[@]}; i++)); do
  shard=$((i % shard_count))
  if [[ -n ${shards[shard]} ]]; then shards[shard]+='|'; fi
  shards[shard]+=${test_names[i]}
done

run_race() {
  local report status
  report="$report_dir/report.$RANDOM"
  if go test -p 1 -race -timeout "$package_timeout" -json "$@" >"$report"; then
    status=0
  else
    status=$?
  fi
  if (( status != 0 )); then
    python3 scripts/summarize-go-test-json.py --failures "$report" || true
  fi
  python3 scripts/summarize-go-test-json.py "$report" || true
  rm -f -- "$report"
  return "$status"
}

for ((i = 0; i < shard_count; i++)); do
  [[ -n ${shards[i]} ]] || continue
  echo "Race shard $((i + 1))/$shard_count: root tests distributed by test name"
  run_race -run "^(${shards[i]})$" .
done

# Keep the expensive workflow-interruption group in its own test binary and
# timeout. Its runtime is then visible independently from ordinary root tests.
echo 'Race shard: workflow interruption tests'
run_race -run '^TestWorkflowInterruption_' .

mapfile -t packages < <(go list ./... | awk -v root="$root_package" '$0 != root')
if (( ${#packages[@]} )); then
  echo 'Race tests: remaining packages'
  run_race "${packages[@]}"
fi
