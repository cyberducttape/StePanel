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
minimum_tmp_kib=${STEPANEL_MIN_BUILD_TMP_KIB:-2097152}
minimum_repo_kib=${STEPANEL_MIN_BUILD_REPO_KIB:-524288}
if [[ ! $minimum_tmp_kib =~ ^[1-9][0-9]*$ || ! $minimum_repo_kib =~ ^[1-9][0-9]*$ ]]; then
  echo 'STEPANEL_MIN_BUILD_TMP_KIB and STEPANEL_MIN_BUILD_REPO_KIB must be positive KiB values.' >&2
  exit 64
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
  if [[ ! $repo_available =~ ^[0-9]+$ ]]; then
    missing+=("free-space report for $repo_root")
  elif (( repo_available < minimum_repo_kib )); then
    missing+=("checkout disk space (${repo_available} KiB free at $repo_root; ${minimum_repo_kib} KiB required)")
  fi
fi

printf 'Source-build prerequisites (%s):\n' "$repo_root"
if ((${#missing[@]} == 0)); then
  echo 'PASS: Git, Bash, Python 3, downloader, tar, SHA-256, flock, and build disk space are available.'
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
