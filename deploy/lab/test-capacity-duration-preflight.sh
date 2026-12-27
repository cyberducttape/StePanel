#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
certification="$root/deploy/lab/local-kvm-certification.sh"
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
missing_image="$tmp/not-downloaded.qcow2"

expect_duration_error() {
  local duration=$1 timeout=$2 margin=$3 expected=$4 output status=0
  if output=$(env PHASES=capacity CAPACITY_DURATION="$duration" \
      CAPACITY_FPM_IDLE_TIMEOUT_S="$timeout" CAPACITY_FPM_IDLE_MARGIN_S="$margin" \
      bash "$certification" "$missing_image" "$tmp/run-$duration" 2>&1); then
    echo "capacity duration $duration unexpectedly passed preflight" >&2
    exit 1
  else
    status=$?
  fi
  [[ $status == 64 ]] || {
    echo "capacity duration $duration returned $status instead of preflight status 64: $output" >&2
    exit 1
  }
  grep -Fq -- "$expected" <<<"$output" || {
    echo "capacity duration $duration did not report '$expected': $output" >&2
    exit 1
  }
  [[ ! -e $tmp/run-$duration ]] || {
    echo "capacity duration $duration created a run directory before preflight" >&2
    exit 1
  }
}

expect_duration_passes_preflight() {
  local duration=$1 timeout=$2 margin=$3 output status=0
  if output=$(env PHASES=capacity CAPACITY_DURATION="$duration" \
      CAPACITY_FPM_IDLE_TIMEOUT_S="$timeout" CAPACITY_FPM_IDLE_MARGIN_S="$margin" \
      bash "$certification" "$missing_image" "$tmp/valid-$duration" 2>&1); then
    echo "missing guest image unexpectedly passed after duration preflight" >&2
    exit 1
  else
    status=$?
  fi
  [[ $status == 1 && $output == *'guest image '* ]] || {
    echo "capacity duration $duration did not pass duration validation before image validation: $output" >&2
    exit 1
  }
  [[ $output != *'CAPACITY_DURATION must be at least'* ]] || {
    echo "capacity duration $duration was incorrectly rejected: $output" >&2
    exit 1
  }
}

expect_duration_error 60 60 2 'at least 62s'
expect_duration_error 94 90 5 'at least 95s'
expect_duration_passes_preflight 62 60 2
expect_duration_passes_preflight 95 90 5

echo 'capacity duration preflight rejects short PHP-FPM boundary windows before guest setup'
