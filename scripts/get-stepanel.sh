#!/usr/bin/env bash
# One-command StePanel setup.
#
# Install on a fresh Ubuntu 24.04 server (as root or as a sudo user):
#   curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash
#   Add --staging-only only for a test server that must never host customer data.
#
# Preview the interface on your own Linux machine, with no host changes:
#   curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash -s -- --preview
#
# What it does, in order:
#   1. Installs the few packages the guided installer needs (git, curl, tar,
#      rclone, python3, flock, ss) with the system package manager.
#   2. On a server that only has root, creates a normal sudo account
#      (stepanel-admin) through scripts/bootstrap-root-user.sh, then continues
#      as that account. The build never runs as root.
#   3. Clones StePanel into ~/StePanel, or fast-forwards an existing clean
#      checkout there.
#   4. Starts scripts/install-guided.sh, which checks the host, shows every
#      change, and asks before it makes any. With --preview it starts the
#      loopback-only preview instead.
#
# The whole script is wrapped in main so a partially downloaded copy never
# runs, and interactive steps read from the terminal rather than the pipe.
set -Eeuo pipefail

tty=/dev/tty

main() {
  local repo_url=${STEPANEL_GET_REPO:-https://github.com/cyberducttape/StePanel.git}
  local branch=${STEPANEL_GET_BRANCH:-main}
  local os_release=${STEPANEL_GET_OS_RELEASE:-/etc/os-release}
  local admin_user=${STEPANEL_BOOTSTRAP_USER:-stepanel-admin}
  # Interactive steps read from the terminal, not from the curl pipe.
  tty=${STEPANEL_GET_TTY:-/dev/tty}
  local mode=install dir='' dir_set=0
  local -a passthrough=()

  while (($#)); do
    case $1 in
      --preview) mode=preview ;;
      --dir)
        [[ $# -ge 2 && -n $2 ]] || usage_error
        dir=$2; dir_set=1; shift
        ;;
      --dir=*) dir=${1#--dir=}; [[ -n $dir ]] || usage_error; dir_set=1 ;;
      --dry-run|--take-over-host|--caddy-cache|--no-caddy-cache|--staging-only) passthrough+=("$1") ;;
      -h|--help) usage; return 0 ;;
      *) usage_error ;;
    esac
    shift
  done
  local dry_run=0
  [[ " ${passthrough[*]} " != *' --dry-run '* ]] || dry_run=1
  if [[ $mode == preview && ${#passthrough[@]} -gt 0 ]]; then
    fail '--preview cannot be combined with installer options.'
  fi

  step 'StePanel setup'
  if [[ " ${passthrough[*]} " == *' --staging-only '* ]]; then
    note 'STAGING ONLY selected: no offsite backup readiness; never host customer production data. User quotas and service isolation remain required.'
  fi
  if [[ $mode == preview ]]; then
    (( EUID != 0 )) || fail 'Run the preview as your normal user, not root.'
    need_commands git || fail 'The preview needs Git. Install it with your package manager (for example: sudo apt-get install -y git), then run this command again.'
    [[ $dir_set == 1 ]] || dir="$HOME/StePanel"
    fetch_checkout "$repo_url" "$branch" "$dir"
    step 'Starting the local preview (no host changes)'
    cd "$dir"
    exec bash scripts/evaluate-local.sh
  fi

  [[ $(uname -s) == Linux ]] || fail 'The native installer runs on a Linux server. To look around on this machine, rerun with --preview.'
  [[ -r $os_release ]] || fail "Cannot identify this Linux distribution ($os_release is missing)."
  local id='' id_like='' version_id=''
  # shellcheck disable=SC1090
  id=$(. "$os_release" && printf '%s' "${ID:-}")
  # shellcheck disable=SC1090
  id_like=$(. "$os_release" && printf '%s' "${ID_LIKE:-}")
  # shellcheck disable=SC1090
  version_id=$(. "$os_release" && printf '%s' "${VERSION_ID:-}")
  local family
  case " $id $id_like " in
    *' ubuntu '*|*' debian '*) family=apt ;;
    *' rhel '*|*' fedora '*|*' centos '*|*' rocky '*|*' almalinux '*) family=dnf ;;
    *) fail "Unsupported distribution: ${id:-unknown}. Use Ubuntu 24.04 (recommended), Debian 12, AlmaLinux 9, or Rocky Linux 9." ;;
  esac
  if [[ $id != ubuntu || $version_id != 24.04 ]]; then
    note "This host is ${id:-unknown} ${version_id:-}. The recommended, best-tested choice is Ubuntu 24.04; the installer will show this host's support tier before changing anything."
  fi

  { : <"$tty"; } 2>/dev/null || fail 'The guided installer asks questions, so it needs a terminal. Connect over SSH or the provider console and run this command again.'

  if (( EUID == 0 )); then
    root_handoff "$family" "$repo_url" "$branch" "$admin_user" "$dir" "$dir_set" "${passthrough[@]}"
    return
  fi

  command -v sudo >/dev/null 2>&1 || fail 'sudo is missing. Run this same command as root once; it will create a sudo account for you.'
  if (( dry_run )); then
    command -v git >/dev/null 2>&1 || fail "--dry-run does not install packages. Install Git first (for example: sudo apt-get install -y git), then retry."
    note '--dry-run skips package installation; the later preflight will list any missing requirements.'
  else
    install_packages "$family" sudo
  fi
  [[ $dir_set == 1 ]] || dir="$HOME/StePanel"
  fetch_checkout "$repo_url" "$branch" "$dir"
  step 'Starting the guided installer'
  note 'It checks this host first, shows every change it plans, and asks before making any.'
  cd "$dir"
  offer_quotas "$dry_run" <"$tty"
  exec ./scripts/install-guided.sh "${passthrough[@]}" <"$tty"
}

usage() {
  cat <<'USAGE'
usage: get-stepanel.sh [--preview] [--dir DIR] [--dry-run] [--take-over-host] [--staging-only] [--caddy-cache | --no-caddy-cache]

  (no options)   Install StePanel on this server with the guided installer.
  --preview      Run a loopback-only preview on this machine; changes nothing.
  --dir DIR      Checkout location (default: ~/StePanel).
  --staging-only Skip offsite-backup setup for a clearly labeled test host. User quotas stay required; never host customer production data.
  Other options are passed to scripts/install-guided.sh.
USAGE
}

usage_error() {
  usage >&2
  exit 64
}

step() { printf '\n==> %s\n' "$*"; }
note() { printf '    %s\n' "$*"; }
fail() {
  printf '\nStePanel setup stopped: %s\n' "$*" >&2
  exit 1
}

need_commands() {
  local name
  for name in "$@"; do
    command -v "$name" >/dev/null 2>&1 || return 1
  done
}

# Packages the source bootstrap and host preflight check for. Installing them
# up front turns the most common preflight blockers into nothing to do.
install_packages() {
  local family=$1 runner=${2:-} packages
  if [[ $family == apt ]]; then
    packages=(git curl tar coreutils python3 util-linux iproute2 sudo)
  else
    packages=(git curl tar coreutils python3 util-linux iproute sudo)
  fi
  [[ " ${passthrough[*]:-} " == *' --staging-only '* ]] || packages+=(rclone)
  local -a required=(git curl tar sha256sum python3 flock ss sudo)
  [[ " ${passthrough[*]:-} " == *' --staging-only '* ]] || required+=(rclone)
  if need_commands "${required[@]}"; then
    step 'Required packages are already installed'
    return 0
  fi
  step "Installing required packages: ${packages[*]}"
  local -a run=()
  [[ -z $runner ]] || run=("$runner")
  if [[ $family == apt ]]; then
    "${run[@]}" env DEBIAN_FRONTEND=noninteractive apt-get -q update </dev/null
    "${run[@]}" env DEBIAN_FRONTEND=noninteractive apt-get -q install -y "${packages[@]}" </dev/null
  else
    "${run[@]}" dnf -q install -y "${packages[@]}" </dev/null
  fi
}

# Clone the checkout, or fast-forward an existing clean one. A checkout with
# local changes is used as it is, so this never discards anyone's work.
fetch_checkout() {
  local repo_url=$1 branch=$2 dir=$3
  if [[ -e $dir || -L $dir ]]; then
    [[ -d $dir && ! -L $dir && -d $dir/.git && -f $dir/go.mod ]] &&
      grep -Fq 'module github.com/cyberducttape/StePanel' "$dir/go.mod" ||
      fail "$dir already exists and is not a StePanel checkout. Move it aside or pass --dir with another location."
    if [[ -n $(git -C "$dir" status --porcelain --untracked-files=no) ]]; then
      step "Using the existing checkout in $dir (it has local changes, so it was not updated)"
      return 0
    fi
    step "Updating the existing checkout in $dir"
    git -C "$dir" pull --ff-only --quiet ||
      fail "Could not fast-forward $dir. Resolve it with git, or pass --dir with a fresh location."
    return 0
  fi
  step "Downloading StePanel into $dir"
  git clone --quiet --depth 1 --branch "$branch" "$repo_url" "$dir"
}

# Most fresh VPS images ship without the disk quotas StePanel requires. Offer
# the guided helper, which shows its exact change and asks first; a decline
# or an unsupported filesystem leaves the installer's preflight to explain.
offer_quotas() {
  local dry_run=$1
  sudo bash scripts/enable-quotas.sh --check >/dev/null 2>&1 && return 0
  if [[ $dry_run == 1 ]]; then
    note 'Disk quotas are not set up yet; --dry-run leaves them unchanged.'
    return 0
  fi
  step 'Setting up disk quotas'
  sudo bash scripts/enable-quotas.sh ||
    note 'Disk quotas are still missing; the installer check below explains what is needed.'
}

# A fresh VPS often has only root. Install the packages, create a normal sudo
# account with the existing bootstrap helper, and continue there: the build
# and installer must not run as root.
root_handoff() {
  local family=$1 repo_url=$2 branch=$3 admin_user=$4 dir=$5 dir_set=$6
  shift 6
  local -a passthrough=("$@")
  local dry_run=0
  [[ " ${passthrough[*]} " != *' --dry-run '* ]] || dry_run=1
  [[ $admin_user =~ ^[a-z_][a-z0-9_-]{0,30}$ ]] || fail 'STEPANEL_BOOTSTRAP_USER must be a simple Linux username.'
  if (( dry_run )); then
    command -v git >/dev/null 2>&1 || fail "--dry-run does not install packages. Install Git first (for example: apt-get install -y git), then retry."
    note '--dry-run will not install packages or create a sudo account.'
  else
    install_packages "$family"
  fi
  command -v runuser >/dev/null 2>&1 || fail 'runuser (util-linux) is required to continue as the new account.'

  if getent passwd "$admin_user" >/dev/null && id -nG "$admin_user" | tr ' ' '\n' | grep -Eqx 'sudo|wheel'; then
    step "Using the existing sudo account $admin_user"
  else
    (( dry_run == 0 )) || fail "--dry-run needs an existing sudo account. No account was created; rerun as that account or use a normal installation to bootstrap one."
    step "Creating the sudo account $admin_user (StePanel is built and installed from a normal account, not root)"
    local bootstrap_dir
    bootstrap_dir=$(mktemp -d)
    # The downloaded bootstrap checkout can be large. Remove it if cloning or
    # account creation fails as well as after a successful bootstrap.
    trap 'rm -rf -- "$bootstrap_dir"' EXIT
    git clone --quiet --depth 1 --branch "$branch" "$repo_url" "$bootstrap_dir/StePanel"
    STEPANEL_BOOTSTRAP_USER=$admin_user bash "$bootstrap_dir/StePanel/scripts/bootstrap-root-user.sh" <"$tty"
    rm -rf -- "$bootstrap_dir"
    trap - EXIT
  fi

  local home
  home=$(getent passwd "$admin_user" | cut -d: -f6)
  [[ -n $home && -d $home ]] || fail "Could not find the home directory of $admin_user."
  [[ $dir_set == 1 ]] || dir="$home/StePanel"
  local quoted_args='' arg
  for arg in "${passthrough[@]}"; do quoted_args+=" $(printf '%q' "$arg")"; done
  step "Continuing as $admin_user"
  note "sudo will ask for the password you set for $admin_user."
  note "Next time, sign in as $admin_user and rerun this command from there."
  # runuser -u runs the command directly in this session, so this terminal
  # stays the controlling terminal for the installer's own sudo prompts.
  # Avoid `runuser -c`/`su -c` (a new session without one) and `sudo -u`:
  # its extra pseudo-terminal under the installer's sudo leaves hidden
  # password prompts reading one character and echoing the rest.
  cd "$home"
  # Stop at the first failure (for example a failed clone) instead of
  # running later steps from the wrong directory.
  exec runuser -u "$admin_user" -- env HOME="$home" USER="$admin_user" LOGNAME="$admin_user" bash -c "set -Eeuo pipefail
$(declare -f step note fail need_commands fetch_checkout offer_quotas)
fetch_checkout $(printf '%q' "$repo_url") $(printf '%q' "$branch") $(printf '%q' "$dir")
cd $(printf '%q' "$dir")
offer_quotas $dry_run
step 'Starting the guided installer'
note 'It checks this host first, shows every change it plans, and asks before making any.'
exec ./scripts/install-guided.sh$quoted_args" <"$tty"
}

main "$@"
