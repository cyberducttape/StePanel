#!/usr/bin/env bash
# Exercise source-build checks with deterministic RAM, cgroup, and disk probes.
set -Eeuo pipefail
ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "${tmp:?}"' EXIT
fail() { echo "build preflight test: $*" >&2; exit 1; }
preflight="$ROOT_DIR/scripts/install-build-preflight.sh"
mkdir -p "$tmp/cgroup-open" "$tmp/cgroup-limited" "$tmp/cgroup-v1" \
  "$tmp/cgroup-parent/leaf" "$tmp/cgroup-v1-parent/leaf" \
  "$tmp/bin" "$tmp/tmp" "$tmp/home" "$tmp/xdg" "$tmp/go-cache" \
  "$tmp/mod-cache" "$tmp/custom-checkout/scripts"
cp "$preflight" "$tmp/custom-checkout/scripts/install-build-preflight.sh"
echo max >"$tmp/cgroup-open/memory.max"
echo $(( 1024 * 1024 * 1024 )) >"$tmp/cgroup-limited/memory.max"
echo $(( 1024 * 1024 * 1024 )) >"$tmp/cgroup-v1/memory.limit_in_bytes"
printf 'MemTotal: 2015000 kB\nSwapTotal: 1048576 kB\n' >"$tmp/enough"
printf 'MemTotal: 1000000 kB\nSwapTotal: 0 kB\n' >"$tmp/small"
printf '0::/\n' >"$tmp/proc-cgroup-v2"

cat >"$tmp/bin/df" <<'DF'
#!/usr/bin/env bash
set -Eeuo pipefail
path=${@: -1}
while IFS='|' read -r fixture_path filesystem available device_id; do
  [[ $path == "$fixture_path" ]] || continue
  printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\n'
  printf '%s 10000000 100 %s 1%% /fixture\n' "$filesystem" "$available"
  exit 0
done <"$STEPANEL_DF_FIXTURE"
exit 1
DF
chmod 0755 "$tmp/bin/df"
cat >"$tmp/bin/stat" <<'STAT'
#!/usr/bin/env bash
set -Eeuo pipefail
[[ ${1:-} == -L && ${2:-} == -c && ${3:-} == %d ]] || exit 2
path=${@: -1}
while IFS='|' read -r fixture_path filesystem available device_id; do
  [[ $path == "$fixture_path" ]] || continue
  printf '%s\n' "${device_id:-$filesystem}"
  exit 0
done <"$STEPANEL_DF_FIXTURE"
exit 1
STAT
chmod 0755 "$tmp/bin/stat"
cat >"$tmp/bin/go" <<'GO'
#!/usr/bin/env bash
[[ ${GOTOOLCHAIN:-} == local && ${1:-} == env ]] || exit 2
case ${2:-} in
  GOCACHE) printf '%s\n' "${STEPANEL_EFFECTIVE_GOCACHE:-$HOME/.cache/go-build}" ;;
  GOPATH) printf '%s\n' "${STEPANEL_EFFECTIVE_GOPATH:-$HOME/go}" ;;
  GOMODCACHE) printf '%s\n' "${STEPANEL_EFFECTIVE_GOMODCACHE:-$HOME/go/pkg/mod}" ;;
  *) exit 2 ;;
esac
GO
chmod 0755 "$tmp/bin/go"

write_space_fixture() {
  local target=$1 tmp_fs=$2 tmp_free=$3 repo_fs=$4 repo_free=$5 cache_fs=$6 cache_free=$7 mod_fs=$8 mod_free=$9
  printf '%s|%s|%s|%s\n%s|%s|%s|%s\n%s|%s|%s|%s\n%s|%s|%s|%s\n' \
    "$tmp/tmp" "$tmp_fs" "$tmp_free" "$tmp_fs" \
    "$target" "$repo_fs" "$repo_free" "$repo_fs" \
    "$tmp/go-cache" "$cache_fs" "$cache_free" "$cache_fs" \
    "$tmp/mod-cache" "$mod_fs" "$mod_free" "$mod_fs" >"$tmp/df-fixture"
}

run() {
  local script=$1 meminfo=$2 cgroup=$3
  local -a go_cache_env=("GOCACHE=$tmp/go-cache" "GOMODCACHE=$tmp/mod-cache")
  local -a unset_go_env=(-u GOTMPDIR)
  shift 3
  if [[ ${STEPANEL_TEST_PERSISTED_GO:-0} == 1 ]]; then
    go_cache_env=()
    unset_go_env+=(-u GOCACHE -u GOMODCACHE -u GOPATH)
  fi
  env "${unset_go_env[@]}" PATH="$tmp/bin:$PATH" STEPANEL_DF_FIXTURE="$tmp/df-fixture" \
    STEPANEL_MIN_BUILD_TMP_KIB=2097152 STEPANEL_MIN_BUILD_REPO_KIB=524288 \
    STEPANEL_MIN_BUILD_CACHE_KIB=2097152 STEPANEL_MIN_BUILD_MEMORY_KIB=2097152 \
    STEPANEL_BUILD_MEMINFO="$meminfo" STEPANEL_BUILD_CGROUP_DIR="$cgroup" \
    STEPANEL_BUILD_CGROUP_ROOT="$cgroup" STEPANEL_BUILD_PROC_CGROUP="$tmp/proc-cgroup-v2" \
    STEPANEL_BUILD_CGROUP_V1_DIR="$cgroup" \
    TMPDIR="$tmp/tmp" HOME="$tmp/home" XDG_CACHE_HOME="$tmp/xdg" \
    "${go_cache_env[@]}" \
    "$@" \
    bash "$script" 2>&1
}

gib=$(( 1024 * 1024 ))
mib=$(( 1024 * 1024 ))
write_space_fixture "$ROOT_DIR" tmpfs "$((3 * gib))" repo "$gib" cache "$gib" modules "$gib"
out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-open") || fail "enough resources refused: $out"
grep -Fq 'PASS: Git, Bash, Python 3, downloader, tar, SHA-256, flock, build memory, and build disk space are available.' <<<"$out" || fail 'pass message is incomplete'

# A tiny /tmp must fail even when home and all cache locations have room.
write_space_fixture "$ROOT_DIR" tmpfs "$mib" repo "$gib" cache "$gib" modules "$gib"
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-open"); then fail 'tiny TMPDIR accepted because home had space'; fi
grep -Fq 'temporary build' <<<"$out" || fail "tiny TMPDIR was not identified: $out"

# GOTMPDIR takes precedence over TMPDIR because it is where go build creates
# temporary compilation files.
mkdir -p "$tmp/go-tmp"
printf '%s|%s|%s|%s\n%s|%s|%s|%s\n%s|%s|%s|%s\n%s|%s|%s|%s\n%s|%s|%s|%s\n' \
  "$tmp/tmp" tmpfs "$((3 * gib))" tmp-device \
  "$tmp/go-tmp" tmpfs "$mib" go-tmp-device \
  "$ROOT_DIR" repo "$((4 * gib))" repo-device \
  "$tmp/go-cache" cache "$((4 * gib))" cache-device \
  "$tmp/mod-cache" modules "$((4 * gib))" module-device >"$tmp/df-gotmp"
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-open" \
  STEPANEL_DF_FIXTURE="$tmp/df-gotmp" GOTMPDIR="$tmp/go-tmp"); then
  fail 'a small GOTMPDIR was ignored in favor of TMPDIR'
fi
grep -Fq 'temporary Go build files' <<<"$out" || fail "small GOTMPDIR was not identified: $out"

# Compiler staging still uses TMPDIR even when GOTMPDIR has enough room.
printf '%s|%s|%s|%s\n%s|%s|%s|%s\n%s|%s|%s|%s\n%s|%s|%s|%s\n%s|%s|%s|%s\n' \
  "$tmp/tmp" tmpfs "$mib" tmp-device \
  "$tmp/go-tmp" tmpfs "$((3 * gib))" go-tmp-device \
  "$ROOT_DIR" repo "$((4 * gib))" repo-device \
  "$tmp/go-cache" cache "$((4 * gib))" cache-device \
  "$tmp/mod-cache" modules "$((4 * gib))" module-device >"$tmp/df-tmp-staging"
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-open" \
  STEPANEL_DF_FIXTURE="$tmp/df-tmp-staging" GOTMPDIR="$tmp/go-tmp"); then
  fail 'small TMPDIR was ignored when GOTMPDIR had enough space'
fi
grep -Fq 'temporary build staging (TMPDIR)' <<<"$out" || fail "small bootstrap staging directory was not identified: $out"

# Separate temporary paths on the same device share one 2 GiB budget.
printf '%s|%s|%s|%s\n%s|%s|%s|%s\n%s|%s|%s|%s\n%s|%s|%s|%s\n%s|%s|%s|%s\n' \
  "$tmp/tmp" tmpfs "$((3 * gib))" tmp-device \
  "$tmp/go-tmp" tmpfs "$((3 * gib))" tmp-device \
  "$ROOT_DIR" repo "$gib" repo-device \
  "$tmp/go-cache" cache "$((4 * gib))" cache-device \
  "$tmp/mod-cache" modules "$((4 * gib))" module-device >"$tmp/df-temp-shared-device"
out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-open" \
  STEPANEL_DF_FIXTURE="$tmp/df-temp-shared-device" GOTMPDIR="$tmp/go-tmp") ||
  fail "shared temporary device was double-counted: $out"

# A custom checkout and separate caches work even if HOME's filesystem is tiny.
write_space_fixture "$tmp/custom-checkout" tmpfs "$((3 * gib))" custom-repo "$gib" cache-a "$gib" cache-b "$gib"
out=$(run "$tmp/custom-checkout/scripts/install-build-preflight.sh" "$tmp/enough" "$tmp/cgroup-open") || fail "custom checkout with split cache filesystems refused: $out"

# Requirements sharing one filesystem are summed, rather than checked as if
# each path had the full available space independently.
write_space_fixture "$ROOT_DIR" shared "$((4 * gib))" shared "$((4 * gib))" shared "$((4 * gib))" shared "$((4 * gib))"
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-open"); then fail 'shared filesystem accepted less than combined requirements'; fi
grep -Fq 'combined disk space on shared' <<<"$out" || fail "shared filesystem requirement was not aggregated: $out"

# An uninspectable cache mount is a prerequisite failure, not an implicit pass.
printf '%s|tmpfs|%s\n%s|repo|%s\n%s|tmpfs|%s\n' \
  "$tmp/tmp" "$((3 * gib))" "$ROOT_DIR" "$gib" "$tmp/go-cache" "$gib" >"$tmp/df-fixture"
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-open"); then fail 'uninspectable Go module cache was accepted'; fi
grep -Fq 'could not inspect free space for Go module cache' <<<"$out" || fail "cache inspection failure not explained: $out"

write_space_fixture "$ROOT_DIR" tmpfs "$((3 * gib))" repo "$gib" cache "$gib" modules "$gib"
if out=$(run "$preflight" "$tmp/small" "$tmp/cgroup-open"); then fail '1 GB without swap accepted'; fi
grep -Fq 'NEEDS ACTION: build memory (1000000 KiB of RAM plus swap' <<<"$out" || fail "low memory not explained: $out"
grep -Fq 'sudo mkswap /swapfile' <<<"$out" || fail 'no swap remedy offered'

if out=$(run "$preflight" "$tmp/does-not-exist" "$tmp/cgroup-open"); then fail 'unreadable memory inventory was accepted'; fi
grep -Fq 'could not inspect RAM and swap totals' <<<"$out" || fail "memory inspection failure not explained: $out"

if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-limited"); then fail 'a 1 GiB cgroup v2 limit was accepted'; fi
grep -Fq 'build memory limit' <<<"$out" || fail "cgroup v2 limit not explained: $out"

write_space_fixture "$ROOT_DIR" tmpfs "$((3 * gib))" repo "$gib" cache "$gib" modules "$gib"
printf '5:memory:/leaf\n' >"$tmp/proc-cgroup-v1"
mkdir -p "$tmp/cgroup-v1/leaf"
echo $(( 1024 * 1024 * 1024 )) >"$tmp/cgroup-v1/memory.limit_in_bytes"
echo 9223372036854771712 >"$tmp/cgroup-v1/leaf/memory.limit_in_bytes"
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-v1/leaf" \
  STEPANEL_BUILD_PROC_CGROUP="$tmp/proc-cgroup-v1" \
  STEPANEL_BUILD_CGROUP_V1_ROOT="$tmp/cgroup-v1" \
  STEPANEL_BUILD_CGROUP_V1_DIR="$tmp/cgroup-v1/leaf"); then
  fail 'a 1 GiB cgroup v1 ancestor limit was accepted'
fi
grep -Fq 'build memory limit' <<<"$out" || fail "cgroup v1 limit not explained: $out"

# An unlimited leaf does not override a tighter cgroup v2 ancestor.
printf '0::/leaf\n' >"$tmp/proc-cgroup-v2"
echo max >"$tmp/cgroup-parent/leaf/memory.max"
echo $(( 1024 * 1024 * 1024 )) >"$tmp/cgroup-parent/memory.max"
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-parent/leaf" \
  STEPANEL_BUILD_PROC_CGROUP="$tmp/proc-cgroup-v2" \
  STEPANEL_BUILD_CGROUP_ROOT="$tmp/cgroup-parent"); then
  fail 'a cgroup v2 ancestor limit was ignored'
fi
grep -Fq 'build memory limit' <<<"$out" || fail "cgroup v2 ancestor limit not explained: $out"

# A missing v1 controller limit is incomplete inspection, not unlimited.
mkdir -p "$tmp/cgroup-v1-parent/leaf"
echo 9223372036854771712 >"$tmp/cgroup-v1-parent/memory.limit_in_bytes"
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-v1-parent/leaf" \
  STEPANEL_BUILD_PROC_CGROUP="$tmp/proc-cgroup-v1" \
  STEPANEL_BUILD_CGROUP_V1_ROOT="$tmp/cgroup-v1-parent"); then
  fail 'an unreadable v1 leaf limit was treated as unlimited'
fi
grep -Fq 'could not inspect cgroup memory limit' <<<"$out" || fail "v1 inspection failure not explained: $out"

# A hybrid membership must select the v1 hierarchy that owns memory, even
# when a unified v2 entry appears first in /proc/self/cgroup.
printf '0::/leaf\n5:memory:/leaf\n' >"$tmp/proc-cgroup-hybrid"
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-parent/leaf" \
  STEPANEL_BUILD_PROC_CGROUP="$tmp/proc-cgroup-hybrid" \
  STEPANEL_BUILD_CGROUP_V1_ROOT="$tmp/cgroup-v1" \
  STEPANEL_BUILD_CGROUP_V1_DIR="$tmp/cgroup-v1/leaf"); then
  fail 'hybrid cgroup membership ignored the v1 memory controller'
fi
grep -Fq 'build memory limit' <<<"$out" || fail "hybrid memory limit not explained: $out"

# Membership read failure is incomplete inspection; a readable file with no
# controller path is a valid unconstrained test fixture.
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-open" STEPANEL_BUILD_PROC_CGROUP="$tmp/missing-cgroup-file"); then
  fail 'unreadable cgroup membership was accepted'
fi
grep -Fq 'could not inspect cgroup membership' <<<"$out" || fail "membership read failure not explained: $out"
: >"$tmp/proc-cgroup-empty"
out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-open" STEPANEL_BUILD_PROC_CGROUP="$tmp/proc-cgroup-empty") ||
  fail "readable empty cgroup membership was rejected: $out"

# A root cgroup path with a trailing slash is the same mount root and must
# not cause the ancestor walk to escape above that mount.
mkdir -p "$tmp/cgroup-root-empty"
printf '0::/\n' >"$tmp/proc-cgroup-root"
out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-root-empty/" \
  STEPANEL_BUILD_PROC_CGROUP="$tmp/proc-cgroup-root" \
  STEPANEL_BUILD_CGROUP_ROOT="$tmp/cgroup-root-empty/" \
  STEPANEL_BUILD_CGROUP_DIR="$tmp/cgroup-root-empty/") ||
  fail "root cgroup path with trailing slash was rejected: $out"

# cgroup v1 root membership follows the same trailing-slash normalization.
mkdir -p "$tmp/cgroup-v1-root"
echo 9223372036854771712 >"$tmp/cgroup-v1-root/memory.limit_in_bytes"
printf '5:memory:/\n' >"$tmp/proc-cgroup-v1-root"
out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-v1-root/" \
  STEPANEL_BUILD_PROC_CGROUP="$tmp/proc-cgroup-v1-root" \
  STEPANEL_BUILD_CGROUP_V1_ROOT="$tmp/cgroup-v1-root/" \
  STEPANEL_BUILD_CGROUP_V1_DIR="$tmp/cgroup-v1-root/") ||
  fail "cgroup v1 root path with trailing slash was rejected: $out"

# A cgroup membership path that is not visible on the filesystem cannot be
# treated as an unlimited, unenabled controller.
printf '0::/missing\n' >"$tmp/proc-cgroup-missing"
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-root-empty/missing" \
  STEPANEL_BUILD_PROC_CGROUP="$tmp/proc-cgroup-missing" \
  STEPANEL_BUILD_CGROUP_ROOT="$tmp/cgroup-root-empty" \
  STEPANEL_BUILD_CGROUP_DIR="$tmp/cgroup-root-empty/missing"); then
  fail 'a missing cgroup directory was accepted as unlimited'
fi
grep -Fq 'could not inspect cgroup directory' <<<"$out" || fail "missing cgroup directory not explained: $out"

# Device IDs group actual filesystems even when their df source labels differ.
printf '%s|mount-tmp|%s|device-1\n%s|mount-home|%s|device-1\n%s|cache|%s|device-1\n%s|modules|%s|device-1\n' \
  "$tmp/tmp" "$((4 * gib))" "$ROOT_DIR" "$((4 * gib))" \
  "$tmp/go-cache" "$((4 * gib))" "$tmp/mod-cache" "$((4 * gib))" >"$tmp/df-fixture"
if out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-open"); then fail 'different df labels for one device escaped aggregation'; fi
grep -Fq 'combined disk space' <<<"$out" || fail "filesystem device IDs were not aggregated: $out"

# Identical df source labels do not combine requirements on distinct devices.
printf '%s|same-source|%s|device-1\n%s|same-source|%s|device-2\n%s|same-source|%s|device-2\n%s|same-source|%s|device-2\n' \
  "$tmp/tmp" "$((3 * gib))" "$ROOT_DIR" "$((3 * gib))" \
  "$tmp/go-cache" "$((3 * gib))" "$tmp/mod-cache" "$((3 * gib))" >"$tmp/df-fixture"
out=$(run "$preflight" "$tmp/enough" "$tmp/cgroup-open") || fail "distinct devices were incorrectly combined: $out"

# Persisted Go settings select cache paths even without environment overrides.
mkdir -p "$tmp/persisted-build" "$tmp/persisted-mod"
printf '%s|tmpfs|%s|tmp-device\n%s|repo|%s|repo-device\n%s|build|%s|build-device\n%s|modules|%s|modules-device\n' \
  "$tmp/tmp" "$((3 * gib))" "$ROOT_DIR" "$gib" "$tmp/persisted-build" "$((gib / 2))" \
  "$tmp/persisted-mod" "$gib" >"$tmp/df-fixture"
if out=$(STEPANEL_TEST_PERSISTED_GO=1 STEPANEL_EFFECTIVE_GOCACHE="$tmp/persisted-build" \
  STEPANEL_EFFECTIVE_GOPATH="$tmp/persisted-mod/.." STEPANEL_EFFECTIVE_GOMODCACHE="$tmp/persisted-mod" \
  run "$preflight" "$tmp/enough" "$tmp/cgroup-open"); then
  fail 'insufficient persisted Go cache path space was ignored'
fi
grep -Fq 'Go build cache' <<<"$out" || fail "persisted Go build cache was not inspected: $out"

echo 'build preflight path, shared-filesystem, cache, and memory tests passed'
