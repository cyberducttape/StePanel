#!/usr/bin/env bash
set -Eeuo pipefail

# Build StePanel as the checkout owner, then use sudo for the read-only host
# preflight and privileged install or upgrade. This keeps the Go toolchain and
# module cache out of the root account while keeping source setup one command.
install_args=()
config_seen=0
caddy_cache_option=""
invoking_directory=$PWD
while (($#)); do
  arg=$1
  case "$arg" in
    --take-over-host|--dry-run) install_args+=("$arg") ;;
    --caddy-cache)
      [[ $caddy_cache_option != 0 ]] || {
        echo '--caddy-cache and --no-caddy-cache cannot be combined' >&2
        exit 64
      }
      caddy_cache_option=1
      install_args+=("$arg")
      ;;
    --no-caddy-cache)
      [[ $caddy_cache_option != 1 ]] || {
        echo '--caddy-cache and --no-caddy-cache cannot be combined' >&2
        exit 64
      }
      caddy_cache_option=0
      install_args+=("$arg")
      ;;
    --config)
      [[ $# -ge 2 && -n $2 && $2 != --* && $config_seen == 0 ]] || {
        echo "usage: $0 [--config FILE] [--dry-run] [--take-over-host] [--caddy-cache | --no-caddy-cache]" >&2
        exit 64
      }
      config_path=$2
      [[ $config_path == /* ]] || config_path="$invoking_directory/$config_path"
      install_args+=(--config "$config_path")
      config_seen=1
      shift
      ;;
    --config=*)
      config_path=${arg#--config=}
      [[ -n $config_path && $config_seen == 0 ]] || {
        echo "usage: $0 [--config FILE] [--dry-run] [--take-over-host] [--caddy-cache | --no-caddy-cache]" >&2
        exit 64
      }
      [[ $config_path == /* ]] || config_path="$invoking_directory/$config_path"
      install_args+=(--config "$config_path")
      config_seen=1
      ;;
    -h|--help)
      echo "usage: $0 [--config FILE] [--dry-run] [--take-over-host] [--caddy-cache | --no-caddy-cache]"
      exit 0
      ;;
    *) echo "usage: $0 [--config FILE] [--dry-run] [--take-over-host] [--caddy-cache | --no-caddy-cache]" >&2; exit 64 ;;
  esac
  shift
done

if (( EUID == 0 )); then
  echo 'Run this command as your normal user; it uses sudo for host checks and installation.' >&2
  exit 1
fi

if (( config_seen )); then
  [[ -f $config_path && ! -L $config_path ]] || {
    echo "$config_path must be an existing regular, non-symlink setup file." >&2
    exit 1
  }
  config_owner=$(stat -c %u -- "$config_path")
  config_mode=$(stat -c %a -- "$config_path")
  config_links=$(stat -c %h -- "$config_path")
  invoking_uid=$(id -u)
  [[ ( $config_owner == 0 || $config_owner == "$invoking_uid" ) &&
     $config_mode =~ ^[0-7]{3,4}$ && $(( 8#$config_mode & 077 )) == 0 &&
     $config_links == 1 ]] || {
    echo "$config_path must be owned by root or the invoking user, private, and have one link." >&2
    exit 1
  }
fi

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
[[ -f "$repo_root/go.mod" && -f "$repo_root/install.sh" ]] || {
  echo 'Run this command from a StePanel source checkout.' >&2
  exit 1
}

# Serialize builds and recover an interrupted binary-set publication before
# checking or building anything. The journal lives in the checkout so it
# survives a killed process and /tmp cleanup.
command -v flock >/dev/null 2>&1 || {
  echo 'flock is required to publish guided build artifacts safely.' >&2
  exit 1
}
exec 9>"$repo_root/.stepanel-guided.lock"
flock -x 9

publish_journal="$repo_root/.stepanel-guided-publish"
publish_binaries=(stepanel stepanel-root stepanelctl caddy)
restore_journal_binary() {
  local name=$1 target="$repo_root/$1" restore_tmp
  if [[ -f "$publish_journal/$name.existed" ]]; then
    restore_tmp=$(mktemp "$repo_root/.${name}.restore.XXXXXX")
    cp -p -- "$publish_journal/$name" "$restore_tmp"
    mv -f -- "$restore_tmp" "$target"
  else
    rm -f -- "$target"
  fi
}
recover_interrupted_publish() {
  [[ -d $publish_journal && ! -L $publish_journal ]] || return 0
  echo 'Recovering an interrupted guided binary publication before continuing.' >&2
  local name
  for name in "${publish_binaries[@]}"; do
    restore_journal_binary "$name"
  done
  sync -f "$repo_root"
  rm -rf -- "$publish_journal"
  sync -f "$repo_root"
}
recover_interrupted_publish

sudo_bin=${SUDO:-sudo}
command -v -- "$sudo_bin" >/dev/null 2>&1 || {
  echo 'sudo is required to configure host services.' >&2
  exit 1
}

existing_install=0
if "$sudo_bin" test -f /etc/ste-panel.env; then
  existing_install=1
  echo 'Existing StePanel installation detected; preparing the standard upgrade path.'
else
  # Fail before downloading a compiler or building binaries when this host
  # cannot run a fresh native installation. The check is read-only; install.sh
  # repeats it before making any host changes.
  "$sudo_bin" bash "$repo_root/scripts/install-host-preflight.sh"
fi

build_dir=$(mktemp -d "${TMPDIR:-/tmp}/stepanel-guided-build.XXXXXX")
publish_tmps=()
pending_journal=
cleanup() {
  local status=$?
  recover_interrupted_publish || echo 'Could not recover the previous binary set; rerun the guided build to retry recovery.' >&2
  local temporary
  for temporary in "${publish_tmps[@]}"; do
    [[ -z $temporary ]] || rm -f -- "$temporary"
  done
  [[ -z $pending_journal ]] || rm -rf -- "$pending_journal"
  rm -rf -- "$build_dir"
  return "$status"
}
trap cleanup EXIT

. "$repo_root/scripts/go-toolchain.sh"
stepanel_prepare_go "$repo_root" "$build_dir"

run_go() {
  stepanel_go "$@"
}

echo 'Building StePanel with the repository-pinned Go toolchain as your user...'
(
  cd "$repo_root"
  for binary in stepanel stepanel-root stepanelctl; do
    run_go build -trimpath -o "$build_dir/$binary" "./cmd/$binary"
  done
  STEPANEL_CADDY_BUILD_DIR="$build_dir/caddy-build" GO="$STEPANEL_GO_BIN" bash scripts/build-caddy.sh
  case "$(uname -m)" in
    x86_64|amd64) caddy_arch=amd64 ;;
    aarch64|arm64) caddy_arch=arm64 ;;
    *) echo "Caddy build does not support $(uname -m)." >&2; exit 1 ;;
  esac
  install -m 0755 "$build_dir/caddy-build/caddy_linux_$caddy_arch" "$build_dir/caddy"
)

# Prepare a durable rollback journal before any binary is published. If the
# process is interrupted between renames, the next invocation restores the
# previous complete set before it builds or invokes the installer.
for binary in "${publish_binaries[@]}"; do
  temporary=$(mktemp "$repo_root/.$binary.XXXXXX")
  publish_tmps+=("$temporary")
  install -m 0755 -- "$build_dir/$binary" "$temporary"
done
pending_journal=$(mktemp -d "$repo_root/.stepanel-guided-publish.new.XXXXXX")
for binary in "${publish_binaries[@]}"; do
  if [[ -e $repo_root/$binary || -L $repo_root/$binary ]]; then
    : > "$pending_journal/$binary.existed"
    cp -p -- "$repo_root/$binary" "$pending_journal/$binary"
  fi
done
sync -f "$pending_journal"
[[ ! -e $publish_journal ]] || {
  echo 'An unrecovered guided publication journal remains; refusing to overwrite it.' >&2
  exit 1
}
mv -- "$pending_journal" "$publish_journal"
pending_journal=
sync -f "$repo_root"
for index in "${!publish_binaries[@]}"; do
  binary=${publish_binaries[$index]}
  mv -f -- "${publish_tmps[$index]}" "$repo_root/$binary"
  publish_tmps[$index]=
  sync -f "$repo_root"
done
rm -rf -- "$publish_journal"
sync -f "$repo_root"

cd "$repo_root"
if (( existing_install )); then
  echo 'Build complete. Starting the native upgrade.'
  "$sudo_bin" ./install.sh "${install_args[@]}"
else
  if (( config_seen )); then
    echo 'Build complete. Starting the native installer with the saved settings.'
    "$sudo_bin" ./install.sh "${install_args[@]}"
  else
    echo 'Build complete. Starting the guided native installer.'
    "$sudo_bin" ./install.sh --guided "${install_args[@]}"
  fi
fi
