#!/usr/bin/env bash
# The source-build preflight refuses hosts without the measured build memory
# (RAM plus swap, and no tighter cgroup limit) before any download or build.
set -Eeuo pipefail
ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
fail() { echo "build preflight test: $*" >&2; exit 1; }
preflight="$ROOT_DIR/scripts/install-build-preflight.sh"
mkdir -p "$tmp/cgroup-open" "$tmp/cgroup-limited"
echo max >"$tmp/cgroup-open/memory.max"
echo $(( 1024 * 1024 * 1024 )) >"$tmp/cgroup-limited/memory.max"
printf 'MemTotal: 2015000 kB\nSwapTotal: 1048576 kB\n' >"$tmp/enough"
printf 'MemTotal: 1000000 kB\nSwapTotal: 0 kB\n' >"$tmp/small"
# Disk thresholds are lowered so only memory decides the outcome here.
run() { env STEPANEL_MIN_BUILD_TMP_KIB=1 STEPANEL_MIN_BUILD_REPO_KIB=1 STEPANEL_MIN_BUILD_CACHE_KIB=1 "$@" bash "$preflight" 2>&1; }

out=$(run STEPANEL_BUILD_MEMINFO="$tmp/enough" STEPANEL_BUILD_CGROUP_DIR="$tmp/cgroup-open") || fail "enough memory refused: $out"
grep -Fq 'build memory' <<<"$out" || fail 'pass message does not mention build memory'

if out=$(run STEPANEL_BUILD_MEMINFO="$tmp/small" STEPANEL_BUILD_CGROUP_DIR="$tmp/cgroup-open"); then
  fail '1 GB without swap accepted'
fi
grep -Fq 'NEEDS ACTION: build memory (1000000 KiB of RAM plus swap' <<<"$out" || fail "low memory not explained: $out"
grep -Fq 'sudo mkswap /swapfile' <<<"$out" || fail 'no swap remedy offered'

if out=$(run STEPANEL_BUILD_MEMINFO="$tmp/enough" STEPANEL_BUILD_CGROUP_DIR="$tmp/cgroup-limited"); then
  fail 'a 1 GiB cgroup limit was accepted'
fi
grep -Fq 'build memory limit' <<<"$out" || fail "cgroup limit not explained: $out"

echo 'build preflight memory tests passed'
