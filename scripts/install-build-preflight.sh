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
go_tmp_root=${GOTMPDIR:-$tmp_root}
# Measured thresholds; see docs/INSTALLATION.md#build-resources. Account for
# each actual build path and add requirements that share a filesystem.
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
# Resolve persisted `go env -w` settings when Go is already installed. Before
# installing Go, use its documented defaults and any explicit environment.
if command -v go >/dev/null 2>&1; then
  gocache_root=${GOCACHE:-$(GOTOOLCHAIN=local go env GOCACHE 2>/dev/null || true)}
  gopath_root=${GOPATH:-$(GOTOOLCHAIN=local go env GOPATH 2>/dev/null || true)}
  gomodcache_root=${GOMODCACHE:-$(GOTOOLCHAIN=local go env GOMODCACHE 2>/dev/null || true)}
else
  gocache_root=${GOCACHE:-$cache_root/go-build}
  gopath_root=${GOPATH:-${HOME:-/}/go}
  gopath_root=${gopath_root%%:*}
  gomodcache_root=${GOMODCACHE:-$gopath_root/pkg/mod}
fi
gopath_root=${gopath_root%%:*}
if [[ -z $gocache_root || -z $gopath_root || -z $gomodcache_root ]]; then
  missing+=('could not resolve effective Go build and module cache paths')
fi

existing_path() {
  local path=$1
  while [[ ! -e $path && ! -L $path && $path != / ]]; do path=$(dirname -- "$path"); done
  printf '%s\n' "$path"
}

# Memory: RAM plus swap, and no tighter cgroup limit on this session.
meminfo=${STEPANEL_BUILD_MEMINFO:-/proc/meminfo}
mem_kib=$(awk '$1 == "MemTotal:" { m = $2 } $1 == "SwapTotal:" { s = $2; have_swap = 1 } END { if (m && have_swap) print m + s }' "$meminfo" 2>/dev/null || true)
if [[ ! $mem_kib =~ ^[0-9]+$ ]]; then
  missing+=("could not inspect RAM and swap totals from $meminfo")
elif (( mem_kib < minimum_memory_kib )); then
  missing+=("build memory (${mem_kib} KiB of RAM plus swap; ${minimum_memory_kib} KiB required). Add swap: sudo fallocate -l 2G /swapfile && sudo chmod 600 /swapfile && sudo mkswap /swapfile && sudo swapon /swapfile")
fi
cgroup_file=${STEPANEL_BUILD_PROC_CGROUP:-/proc/self/cgroup}
cgroup_membership=
cgroup_path=
memory_path=
cgroup_limit=
cgroup_problem=
if ! cgroup_membership=$(cat "$cgroup_file" 2>/dev/null); then
  cgroup_problem="could not inspect cgroup membership from $cgroup_file"
else
  # In hybrid mode the unified entry may coexist with a v1 memory controller.
  # Prefer the hierarchy that actually owns memory accounting.
  memory_path=$(awk -F: '$2 ~ /(^|,)memory(,|$)/ {print $3; exit}' <<<"$cgroup_membership")
  cgroup_path=$(awk -F: '$1 == "0" {print $3; exit}' <<<"$cgroup_membership")
fi
if [[ -n $memory_path ]]; then
  cgroup_root=${STEPANEL_BUILD_CGROUP_V1_ROOT:-/sys/fs/cgroup/memory}
  current_cgroup=${STEPANEL_BUILD_CGROUP_V1_DIR:-/sys/fs/cgroup/memory$memory_path}
  cgroup_file_name=memory.limit_in_bytes
elif [[ -n $cgroup_path ]]; then
  cgroup_root=${STEPANEL_BUILD_CGROUP_ROOT:-/sys/fs/cgroup}
  current_cgroup=${STEPANEL_BUILD_CGROUP_DIR:-/sys/fs/cgroup$cgroup_path}
  cgroup_file_name=memory.max
fi
while [[ ${cgroup_root:-} != / && ${cgroup_root:-} == */ ]]; do cgroup_root=${cgroup_root%/}; done
while [[ ${current_cgroup:-} != / && ${current_cgroup:-} == */ ]]; do current_cgroup=${current_cgroup%/}; done
if [[ -n ${current_cgroup:-} ]]; then
  while :; do
    if [[ ! -d $current_cgroup ]]; then
      cgroup_problem="could not inspect cgroup directory $current_cgroup"
      break
    fi
    limit_file=$current_cgroup/$cgroup_file_name
    if [[ ! -e $limit_file && $cgroup_file_name == memory.max ]]; then
      # In cgroup v2 an unenabled memory controller omits memory.max from a
      # directory. Continue upward to find any imposed ancestor limit; the
      # cgroup mount root may itself omit the controller file.
      [[ $current_cgroup == "$cgroup_root" ]] && break
      parent_cgroup=$(dirname -- "$current_cgroup")
      if [[ $parent_cgroup == "$current_cgroup" || $current_cgroup != "$cgroup_root"/* ]]; then
        cgroup_problem="could not walk cgroup memory limits from $current_cgroup to $cgroup_root"
        break
      fi
      current_cgroup=$parent_cgroup
      continue
    fi
    if ! limit=$(cat "$limit_file" 2>/dev/null); then
      cgroup_problem="could not inspect cgroup memory limit at $limit_file"
      break
    fi
    if [[ $limit =~ ^[0-9]+$ ]]; then
      if [[ $cgroup_file_name == memory.limit_in_bytes ]] && (( limit > 9000000000000000000 )); then
        : # cgroup v1 uses a very large value for unlimited.
      elif [[ -z $cgroup_limit ]] || (( limit < cgroup_limit )); then
        cgroup_limit=$limit
      fi
    elif [[ $cgroup_file_name == memory.max && $limit != max ]]; then
      cgroup_problem="unrecognized cgroup memory limit '$limit' at $limit_file"
      break
    fi
    [[ $current_cgroup == "$cgroup_root" ]] && break
    parent_cgroup=$(dirname -- "$current_cgroup")
    if [[ $parent_cgroup == "$current_cgroup" || $current_cgroup != "$cgroup_root"/* ]]; then
      cgroup_problem="could not walk cgroup memory limits from $current_cgroup to $cgroup_root"
      break
    fi
    current_cgroup=$parent_cgroup
  done
fi
[[ -z $cgroup_problem ]] || missing+=("$cgroup_problem")
if [[ $cgroup_limit =~ ^[0-9]+$ ]] && (( cgroup_limit / 1024 < minimum_memory_kib )); then
  missing+=("build memory limit (this session is limited to $(( cgroup_limit / 1024 )) KiB by its cgroup; ${minimum_memory_kib} KiB required). Run the installer from a normal SSH login rather than a limited container or service")
fi
disk_requirements=()
disk_filesystems=()
disk_devices=()
disk_free=()
disk_locations=()
disk_has_temp=()
disk_requirement_for() {
  local label=$1 path=$2 required_kib=$3 existing record filesystem available device_id index is_temp=0
  [[ $label != temporary* ]] || is_temp=1
  existing=$(existing_path "$path")
  if ! record=$(df -Pk -- "$existing" 2>/dev/null | awk 'NR == 2 {print $1 "\t" $4}'); then
    missing+=("could not inspect free space for $label at $path")
    return
  fi
  IFS=$'\t' read -r filesystem available <<<"$record"
  if [[ -z $filesystem || ! $available =~ ^[0-9]+$ ]]; then
    missing+=("could not inspect free space for $label at $path")
    return
  fi
  device_id=$(stat -L -c '%d' -- "$existing" 2>/dev/null) || {
    missing+=("could not inspect filesystem identity for $label at $path")
    return
  }
  for index in "${!disk_filesystems[@]}"; do
    if [[ ${disk_devices[index]} == "$device_id" ]]; then
      if (( ! is_temp || ! disk_has_temp[index] )); then
        disk_requirements[index]=$(( disk_requirements[index] + required_kib ))
      fi
      (( ! is_temp )) || disk_has_temp[index]=1
      disk_locations[index]+="; $label ($path)"
      if (( available < disk_free[index] )); then disk_free[index]=$available; fi
      return
    fi
  done
  disk_filesystems+=("$filesystem")
  disk_devices+=("$device_id")
  disk_requirements+=("$required_kib")
  disk_free+=("$available")
  disk_locations+=("$label ($path)")
  disk_has_temp+=("$is_temp")
}
if command -v df >/dev/null 2>&1; then
  disk_requirement_for 'temporary build staging (TMPDIR)' "$tmp_root" "$minimum_tmp_kib"
  disk_requirement_for 'temporary Go build files (GOTMPDIR)' "$go_tmp_root" "$minimum_tmp_kib"
  disk_requirement_for 'checkout' "$repo_root" "$minimum_repo_kib"
  go_cache_kib=$(( minimum_cache_kib / 2 ))
  module_cache_kib=$(( minimum_cache_kib - go_cache_kib ))
  disk_requirement_for 'Go build cache' "$gocache_root" "$go_cache_kib"
  disk_requirement_for 'Go module cache' "$gomodcache_root" "$module_cache_kib"
  for index in "${!disk_filesystems[@]}"; do
    if (( disk_free[index] < disk_requirements[index] )); then
  missing+=("combined disk space on ${disk_filesystems[index]}: ${disk_free[index]} KiB free for ${disk_locations[index]}, ${disk_requirements[index]} KiB required. Move TMPDIR, GOTMPDIR, the checkout, GOCACHE, or GOMODCACHE to filesystems with more space, or free space on this filesystem")
    fi
  done
else
  missing+=('df is unavailable; cannot verify build disk space')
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
printf 'Free the required space on each filesystem listed above. Resource thresholds are configurable only for validated build environments.\n'
exit 1
