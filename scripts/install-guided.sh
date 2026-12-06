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
    --take-over-host|--dry-run|--staging-only) install_args+=("$arg") ;;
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
        echo "usage: $0 [--config FILE] [--dry-run] [--take-over-host] [--staging-only] [--caddy-cache | --no-caddy-cache]" >&2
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
        echo "usage: $0 [--config FILE] [--dry-run] [--take-over-host] [--staging-only] [--caddy-cache | --no-caddy-cache]" >&2
        exit 64
      }
      [[ $config_path == /* ]] || config_path="$invoking_directory/$config_path"
      install_args+=(--config "$config_path")
      config_seen=1
      ;;
    -h|--help)
      echo "usage: $0 [--config FILE] [--dry-run] [--take-over-host] [--staging-only] [--caddy-cache | --no-caddy-cache]"
      exit 0
      ;;
    *) echo "usage: $0 [--config FILE] [--dry-run] [--take-over-host] [--staging-only] [--caddy-cache | --no-caddy-cache]" >&2; exit 64 ;;
  esac
  shift
done

if (( EUID == 0 )); then
  echo 'Run this command as your normal user; it uses sudo for host checks and installation.' >&2
  exit 1
fi
if [[ " ${install_args[*]} " == *' --staging-only '* ]]; then
  echo 'STAGING ONLY selected: backup storage setup is skipped. This host must not host customer production data; user quotas and isolation checks remain mandatory.'
fi
if [[ " ${install_args[*]} " == *' --dry-run '* ]]; then
  echo 'Dry-run previews host installation changes only; this wrapper still downloads or builds local binaries, and guided setup may save settings or rclone credentials.'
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

# Preserve the original SSH account/session across sudo for first-login
# guidance. These values help construct a tunnel command; they do not grant
# SSH access and are never used for authorization.
original_ssh_user=${STEPANEL_ORIGINAL_SSH_USER:-${SUDO_USER:-$(id -un)}}
original_ssh_connection=${STEPANEL_ORIGINAL_SSH_CONNECTION:-${SSH_CONNECTION:-}}
privileged_install() {
  "$sudo_bin" env \
    STEPANEL_ORIGINAL_SSH_USER="$original_ssh_user" \
    STEPANEL_ORIGINAL_SSH_CONNECTION="$original_ssh_connection" \
    "$@"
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
publish_binaries=(stepanel stepanel-root stepanelctl)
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

if (( config_seen )); then
  # Read the profile as root through the installer's own no-follow parser: a
  # settings file the installer secured is root-owned 0600 and unreadable here.
  config_profile=$(privileged_install "$repo_root/install.sh" --print-install-profile --config "$config_path") || {
    echo "Could not read the install profile from $config_path." >&2
    exit 1
  }
  case $config_profile in
    production) ;;
    staging-only)
      if [[ " ${install_args[*]} " != *' --staging-only '* ]]; then
        install_args+=(--staging-only)
      fi
      ;;
    *) echo "$config_path has unsupported STEPANEL_INSTALL_PROFILE '$config_profile'." >&2; exit 1 ;;
  esac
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

case "$(uname -m)" in
  x86_64|amd64) host_arch=amd64 ;;
  aarch64|arm64) host_arch=arm64 ;;
  *) host_arch=unsupported ;;
esac

preflight_failed=0
existing_install=0
# An attempt that stopped while only inspecting the host is safe to retry.
# A mutating journal without a completed commit requires recovery review,
# even if the environment file was already staged before the interruption.
leftovers=$("$sudo_bin" bash "$repo_root/deploy/lib/install-leftovers.sh") || leftovers=ambiguous
case $leftovers in
  read-only)
    echo 'An earlier installation attempt stopped while only inspecting this host (no changes were made); continuing.'
    ;;
  recovered)
    echo 'An operator reviewed and acknowledged the previous recovery journal; continuing with a fresh host preflight.'
    ;;
  none|'') ;;
  *)
    if "$sudo_bin" test -f /etc/ste-panel.env; then
      echo 'Installation state is ambiguous: the newest journal moved beyond read-only preflight but did not record a completed commit.' >&2
    else
      echo 'Installation state is ambiguous: an earlier installation attempt changed this host but /etc/ste-panel.env is missing.' >&2
    fi
    echo 'This can indicate an interrupted or damaged installation. Review the newest journal under /var/lib/stepanel/install-journal and follow docs/INSTALLER_RECOVERY.md before starting a fresh setup or upgrade.' >&2
    exit 1
    ;;
esac

if "$sudo_bin" test -f /etc/ste-panel.env; then
  existing_install=1
  echo 'Existing StePanel installation detected; preparing the standard upgrade path.'
else
  # Fail before downloading a compiler or building binaries when this host
  # cannot run a fresh native installation. The check is read-only; install.sh
  # repeats it before making any host changes.
  if [[ " ${install_args[*]} " == *' --staging-only '* ]]; then
    if ! "$sudo_bin" env STEPANEL_INSTALL_PROFILE=staging-only bash "$repo_root/scripts/install-host-preflight.sh"; then
      preflight_failed=1
    fi
  elif ! "$sudo_bin" bash "$repo_root/scripts/install-host-preflight.sh"; then
    preflight_failed=1
  fi
fi
# Prefer the verified pre-built binaries for this exact commit: no compiler
# download and no compile, which is what makes a small VPS slow or fail. Only
# when they are unavailable does the build need its memory and disk check.
prebuilt=0
prebuilt_dir="$build_dir/prebuilt"
prebuilt_status=0
if (( ! preflight_failed )); then
  . "$repo_root/scripts/prebuilt-binaries.sh"
  mkdir -p -- "$prebuilt_dir"
  if stepanel_fetch_prebuilt "$repo_root" "$prebuilt_dir" "$host_arch"; then
    prebuilt=1
  else
    prebuilt_status=$?
  fi
  if (( prebuilt_status == 2 )); then
    echo 'Pre-built artifact integrity or provenance validation failed. The installer stopped without executing it or substituting a source build.' >&2
    exit 1
  fi
  if (( ! prebuilt )) && [[ ${STEPANEL_REQUIRE_PREBUILT:-0} == 1 ]]; then
    echo 'The selected Edge channel requires its verified pre-built bundle, but the bundle could not be verified. Retry later or select --nightly --staging-only or --source --staging-only to build current source.' >&2
    exit 1
  fi
fi
if (( ! prebuilt )) && ! bash "$repo_root/scripts/install-build-preflight.sh"; then
  preflight_failed=1
fi
if (( preflight_failed )); then
  echo 'Prerequisite checks found blockers. Resolve every item above before downloading Go or building StePanel.' >&2
  exit 1
fi

if (( prebuilt )); then
  for binary in stepanel stepanel-root stepanelctl; do
    install -m 0755 -- "$prebuilt_dir/$binary" "$build_dir/$binary"
  done
else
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
  )
fi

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
if (( ! existing_install && ! config_seen )); then
  # Collect the final web-server choice before compiling optional Caddy. This
  # setup-only pass performs the same read-only host checks and wizard as the
  # installer, then exits before changing host configuration.
  echo 'Core build complete. Collecting setup choices before building the selected web server...'
  privileged_install ./install.sh --guided --setup-only "${install_args[@]}"
  config_path="$repo_root/stepanel-install.env"
fi

# Check selected package availability before an optional web-server build. The
# installer repeats all host and package checks before mutation to account for
# host changes during compilation.
if [[ " ${install_args[*]} " != *' --dry-run '* ]]; then
  echo 'Checking selected package availability before the web-server build...'
  if (( existing_install || config_seen )); then
    privileged_install ./install.sh --package-preflight-only "${install_args[@]}"
  else
    privileged_install ./install.sh --package-preflight-only --config "$config_path" "${install_args[@]}"
  fi
fi

# A host-plan preview does not need the optional Caddy binary. In fresh guided
# mode, setup intentionally saves the answers first; then the native installer
# validates the exact selected profile and prints its read-only plan.
if [[ " ${install_args[*]} " == *' --dry-run '* ]]; then
  echo 'Dry-run: skipping the selected web-server build and previewing the host plan.'
  if (( existing_install )); then
    privileged_install ./install.sh "${install_args[@]}"
  elif (( config_seen )); then
    privileged_install ./install.sh "${install_args[@]}"
  else
    privileged_install ./install.sh --config "$config_path" "${install_args[@]}"
  fi
  exit $?
fi

selected_web_server=caddy
if (( existing_install )); then
  selected_web_server=$("$sudo_bin" awk -F '"' '$1 == "STEPANEL_WEBSERVER=" { print $2; exit }' /etc/ste-panel.env)
elif [[ -n ${config_path:-} ]]; then
  selected_web_server=$("$sudo_bin" awk -F '"' '$1 == "STEPANEL_WEBSERVER=" { print $2; exit }' "$config_path")
fi
selected_web_server=${selected_web_server:-caddy}
if [[ $selected_web_server == caddy ]]; then
  [[ $host_arch != unsupported ]] || { echo "Caddy build does not support $(uname -m)." >&2; exit 1; }
  caddy_arch=$host_arch
  if (( prebuilt )); then
    echo "Using the verified pre-built Caddy cache binary for linux/$caddy_arch."
    caddy_source="$prebuilt_dir/caddy"
  else
    echo "Building only the selected native Caddy cache binary for linux/$caddy_arch..."
    (
      cd "$repo_root"
      # Build Caddy with the same verified compiler as StePanel itself.
      GOTOOLCHAIN=local STEPANEL_CADDY_TARGETS="$caddy_arch" STEPANEL_CADDY_BUILD_DIR="$build_dir/caddy-build" GO="$STEPANEL_GO_BIN" bash scripts/build-caddy.sh
    )
    caddy_source="$build_dir/caddy-build/caddy_linux_$caddy_arch"
  fi
  caddy_tmp=$(mktemp "$repo_root/.caddy.XXXXXX")
  publish_tmps+=("$caddy_tmp")
  install -m 0755 "$caddy_source" "$caddy_tmp"
  mv -f -- "$caddy_tmp" "$repo_root/caddy"
  publish_tmps=()
fi

# Saving the answers is not approval of the host change plan: the native
# installer shows that plan and asks before it changes anything.
if (( existing_install )); then
  echo 'Build complete. Starting the native upgrade.'
  privileged_install ./install.sh --confirm-plan "${install_args[@]}"
elif (( config_seen )); then
  echo 'Build complete. Starting the native installer with the saved settings.'
  privileged_install ./install.sh --confirm-plan "${install_args[@]}"
else
  echo 'Build complete. Starting the native installer with the collected settings.'
  privileged_install ./install.sh --config "$config_path" --confirm-plan "${install_args[@]}"
fi
