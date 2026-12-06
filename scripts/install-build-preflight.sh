#!/usr/bin/env bash
set -Eeuo pipefail

# Check everything the source build, Caddy patch, and settings admission need
# before downloading a Go toolchain or compiling any binaries.
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
missing=()
for command_name in git bash python3 tar sha256sum flock df; do
  command -v "$command_name" >/dev/null 2>&1 || missing+=("$command_name")
done
if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
  missing+=('curl or wget')
fi

tmp_root=${TMPDIR:-/tmp}
# Measured thresholds; see docs/INSTALLATION.md#build-resources. The Caddy
# build peaks near 2 GiB with two compile jobs, and the Go build and module
# caches in the user's cache directory grow by about 1 GiB.
minimum_tmp_kib=${STEPANEL_MIN_BUILD_TMP_KIB:-2097152}
minimum_repo_kib=${STEPANEL_MIN_BUILD_REPO_KIB:-524288}
minimum_cache_kib=${STEPANEL_MIN_BUILD_CACHE_KIB:-2097152}
minimum_memory_kib=${STEPANEL_MIN_BUILD_MEMORY_KIB:-2097152}
if [[ ! $minimum_tmp_kib =~ ^[1-9][0-9]*$ || ! $minimum_repo_kib =~ ^[1-9][0-9]*$ ||
  ! $minimum_cache_kib =~ ^[1-9][0-9]*$ || ! $minimum_memory_kib =~ ^[1-9][0-9]*$ ]]; then
  echo 'STEPANEL_MIN_BUILD_TMP_KIB, _REPO_KIB, _CACHE_KIB and _MEMORY_KIB must be positive KiB values.' >&2
  exit 64
fi
cache_root=${XDG_CACHE_HOME:-${HOME:-/}/.cache}
while [[ ! -e $cache_root && $cache_root != / ]]; do cache_root=$(dirname -- "$cache_root"); done

# Memory: RAM plus swap, and no tighter cgroup limit on this session.
meminfo=${STEPANEL_BUILD_MEMINFO:-/proc/meminfo}
mem_kib=$(awk '$1 == "MemTotal:" { m = $2 } $1 == "SwapTotal:" { s = $2 } END { if (m) print m + s }' "$meminfo" 2>/dev/null || true)
if [[ $mem_kib =~ ^[0-9]+$ ]] && (( mem_kib < minimum_memory_kib )); then
  missing+=("build memory (${mem_kib} KiB of RAM plus swap; ${minimum_memory_kib} KiB required). Add swap: sudo fallocate -l 2G /swapfile && sudo chmod 600 /swapfile && sudo mkswap /swapfile && sudo swapon /swapfile")
fi
cgroup_dir=${STEPANEL_BUILD_CGROUP_DIR:-/sys/fs/cgroup$(cut -d: -f3 /proc/self/cgroup 2>/dev/null | head -n 1)}
cgroup_limit=$(cat "$cgroup_dir/memory.max" 2>/dev/null || true)
if [[ $cgroup_limit =~ ^[0-9]+$ ]] && (( cgroup_limit / 1024 < minimum_memory_kib )); then
  missing+=("build memory limit (this session is limited to $(( cgroup_limit / 1024 )) KiB by its cgroup; ${minimum_memory_kib} KiB required). Run the installer from a normal SSH login rather than a limited container or service")
fi
available_kib() {
  df -Pk -- "$1" 2>/dev/null | awk 'NR == 2 {print $4}'
}
if command -v df >/dev/null 2>&1; then
  tmp_available=$(available_kib "$tmp_root" || true)
  repo_available=$(available_kib "$repo_root" || true)
  if [[ ! $tmp_available =~ ^[0-9]+$ ]]; then
    missing+=("free-space report for $tmp_root")
  elif (( tmp_available < minimum_tmp_kib )); then
    missing+=("temporary disk space (${tmp_available} KiB free at $tmp_root; ${minimum_tmp_kib} KiB required)")
  fi
  cache_available=$(available_kib "$cache_root" || true)
  if [[ $cache_available =~ ^[0-9]+$ ]] && (( cache_available < minimum_cache_kib )); then
    missing+=("Go build cache space (${cache_available} KiB free at $cache_root; ${minimum_cache_kib} KiB required)")
  fi
  if [[ ! $repo_available =~ ^[0-9]+$ ]]; then
    missing+=("free-space report for $repo_root")
  elif (( repo_available < minimum_repo_kib )); then
    missing+=("checkout disk space (${repo_available} KiB free at $repo_root; ${minimum_repo_kib} KiB required)")
  fi
fi

printf 'Source-build prerequisites (%s):\n' "$repo_root"
if ((${#missing[@]} == 0)); then
  echo 'PASS: Git, Bash, Python 3, downloader, tar, SHA-256, flock, build memory, and build disk space are available.'
  exit 0
fi
for requirement in "${missing[@]}"; do printf 'NEEDS ACTION: %s\n' "$requirement"; done

. /etc/os-release
case ${ID:-unknown} in
  ubuntu|debian|linuxmint)
    echo 'Fix build prerequisites with:'
    echo '  sudo apt-get update && sudo apt-get install -y git bash python3 curl tar coreutils util-linux'
    ;;
  rhel|rocky|almalinux|fedora|centos)
    echo 'Fix build prerequisites with:'
    echo '  sudo dnf install -y git bash python3 curl tar coreutils util-linux'
    ;;
  *)
    echo "Install Git, Bash, Python 3, curl or wget, tar, coreutils (sha256sum and df), util-linux (flock), and free disk space using this distribution's package manager."
    ;;
esac
printf 'Free at least %s KiB on %s and %s KiB on %s, or set STEPANEL_MIN_BUILD_TMP_KIB / STEPANEL_MIN_BUILD_REPO_KIB to a justified lower threshold.\n' \
  "$minimum_tmp_kib" "$tmp_root" "$minimum_repo_kib" "$repo_root"
exit 1
