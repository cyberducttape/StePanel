#!/usr/bin/env bash
# One-command StePanel setup.
#
# Interactive welcome menu (choose compatibility check, local demo, or staging install):
#   curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash
# Latest successfully tested, pre-built Edge install on a staging host:
#   curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash -s -- --edge --staging-only
#
# Preview the interface on your own Linux machine, with no system configuration changes:
#   curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash -s -- --preview
#
# What it does, in order:
#   1. Shows and confirms the bootstrap plan before changing the host.
#   2. Installs the packages the guided installer needs (git, curl, tar,
#      python3, flock, ss), plus rclone for production and GitHub CLI for
#      verified Edge binaries.
#   3. On a server that only has root, creates a normal sudo account
#      (stepanel-admin) through scripts/bootstrap-root-user.sh, then continues
#      as that account. The build never runs as root.
#   4. Clones the explicitly selected source into ~/StePanel, or fast-forwards
#      a matching, clean checkout there.
#   5. Starts scripts/install-guided.sh, which checks the host, shows every
#      change, and asks before it makes any. With --preview it downloads and
#      builds a local demo, without configuring system services.
#
# The whole script is wrapped in main so a partially downloaded copy never
# runs, and interactive steps read from the terminal rather than the pipe.
set -Eeuo pipefail

tty=/dev/tty
bootstrap_menu_args=()
bootstrap_input_fd=''

# The no-argument entry point is interactive only when a controlling terminal
# is available. Tests and automation can keep the historical no-argument
# stable-channel refusal by supplying STEPANEL_GET_TTY, or exercise the menu
# with STEPANEL_GET_MENU=always and a fixture input file.
bootstrap_welcome_menu() {
  local selection menu_fd
  local -a advanced_args=()
  if [[ ${STEPANEL_GET_MENU:-auto} != always ]]; then
    [[ -z ${STEPANEL_GET_TTY:-} ]] || return 2
  fi
  if ! { exec {menu_fd}<"$tty"; } 2>/dev/null; then return 2; fi

  while :; do
    cat <<'MENU'

Welcome to StePanel

Choose what you would like to do:
  1) Check server compatibility (recommended, read-only)
  2) Try the latest tested build on a disposable staging server
  3) Explore the local demo (no hosting services installed)
  4) Advanced installation options
  q) Quit

The tested fresh-install flow uses the Edge channel and is restricted to
staging. A versioned Operator Beta release exists, but it is not supported for
fresh installation; production installation remains gated.
MENU
    if ! IFS= read -r -u "$menu_fd" -p 'Selection [1-4/q]: ' selection; then
      exec {menu_fd}<&-
      return 0
    fi
    case ${selection,,} in
      1) bootstrap_menu_args=(--doctor); break ;;
      2) bootstrap_menu_args=(--edge --staging-only); break ;;
      3) bootstrap_menu_args=(--preview); break ;;
      q|quit) exec {menu_fd}<&-; return 0 ;;
      4)
        while :; do
          cat <<'MENU'

Advanced installation options:
  1) Tested Edge binaries (staging only)
  2) Nightly development build (staging only)
  3) Build from source (staging only)
  h) Show command-line help
  b) Back
  q) Quit
MENU
          if ! IFS= read -r -u "$menu_fd" -p 'Selection [1-3/h/b/q]: ' selection; then
            exec {menu_fd}<&-
            return 0
          fi
          case ${selection,,} in
            1) advanced_args=(--edge --staging-only) ;;
            2) advanced_args=(--nightly --staging-only) ;;
            3) advanced_args=(--source --staging-only) ;;
            h|help) exec {menu_fd}<&-; usage; return 0 ;;
            b|back) break ;;
            q|quit) exec {menu_fd}<&-; return 0 ;;
            *) printf 'Choose 1, 2, 3, h, b, or q.\n' ;;
          esac
          if ((${#advanced_args[@]})); then
            bootstrap_menu_args=("${advanced_args[@]}")
            break 2
          fi
        done
        ;;
      *) printf 'Choose 1, 2, 3, 4, or q.\n' ;;
    esac
  done

  # Keep the same open stream for the bootstrap plan confirmation. Reopening
  # /dev/tty works for a real terminal, but would discard buffered input from
  # a piped terminal session and can lose the operator's next answer.
  bootstrap_input_fd=$menu_fd
  return 0
}

main() {
  local repo_url=${STEPANEL_GET_REPO:-https://github.com/cyberducttape/StePanel.git}
  local branch=${STEPANEL_GET_BRANCH:-main}
  local os_release=${STEPANEL_GET_OS_RELEASE:-/etc/os-release}
  local admin_user=${STEPANEL_BOOTSTRAP_USER:-stepanel-admin}
  # Interactive steps read from the terminal, not from the curl pipe.
  tty=${STEPANEL_GET_TTY:-/dev/tty}
  if (($# == 0)) && bootstrap_welcome_menu; then
    ((${#bootstrap_menu_args[@]})) || return 0
    set -- "${bootstrap_menu_args[@]}"
  fi
  local mode=install channel=stable channel_selected=0 dir='' dir_set=0 edge_commit='' edge_pending=0 doctor_json=0 caddy_cache_option=''
  local mode_selected=0
  local -a passthrough=()

  while (($#)); do
    case $1 in
      --preview)
        (( mode_selected == 0 )) || usage_error
        mode=preview; mode_selected=1
        ;;
      --plan-only)
        (( mode_selected == 0 )) || usage_error
        mode=plan; mode_selected=1
        ;;
      --doctor)
        (( mode_selected == 0 )) || usage_error
        mode=doctor; mode_selected=1
        ;;
      --json) doctor_json=1 ;;
      --edge|--stable|--nightly|--source)
        (( channel_selected == 0 )) || usage_error
        channel=${1#--}
        channel_selected=1
        ;;
      --dir)
        [[ $# -ge 2 && -n $2 ]] || usage_error
        dir=$2; dir_set=1; shift
        ;;
      --dir=*) dir=${1#--dir=}; [[ -n $dir ]] || usage_error; dir_set=1 ;;
      --caddy-cache)
        [[ $caddy_cache_option != 0 ]] || usage_error '--caddy-cache and --no-caddy-cache cannot be combined'
        caddy_cache_option=1
        passthrough+=("$1")
        ;;
      --no-caddy-cache)
        [[ $caddy_cache_option != 1 ]] || usage_error '--caddy-cache and --no-caddy-cache cannot be combined'
        caddy_cache_option=0
        passthrough+=("$1")
        ;;
      --dry-run|--take-over-host|--staging-only) passthrough+=("$1") ;;
      -h|--help) usage; return 0 ;;
      *) usage_error ;;
    esac
    shift
  done
  if [[ -n ${STEPANEL_GET_PINNED_COMMIT:-} && ( $mode != install || $channel != edge ) ]]; then
    fail 'STEPANEL_GET_PINNED_COMMIT is accepted only with the --edge install channel.'
  fi
  if [[ $mode == plan ]]; then
    (( dir_set == 0 && ${#passthrough[@]} == 0 && doctor_json == 0 )) || usage_error
    bootstrap_plan_only "$channel"
    return $?
  fi
  if [[ $mode == doctor ]]; then
    (( channel_selected == 0 && dir_set == 0 && ${#passthrough[@]} == 0 )) || usage_error
    bootstrap_doctor "$doctor_json"
    return $?
  fi
  (( doctor_json == 0 )) || usage_error
  local dry_run=0
  [[ " ${passthrough[*]} " != *' --dry-run '* ]] || dry_run=1
  if [[ $mode == preview && ${#passthrough[@]} -gt 0 ]]; then
    fail '--preview cannot be combined with installer options.'
  fi
  if [[ $mode != preview && $channel != edge ]]; then
    case $channel in
      stable) fail 'No supported stable release is published for fresh installation. Stable installation remains unavailable until a release passes its production gates. For a disposable staging host, explicitly choose --edge, --nightly, or --source with --staging-only.' ;;
      nightly|source) ;;
    esac
  fi
  if [[ -n ${STEPANEL_GET_BRANCH:-} && $channel != edge ]]; then
    fail 'STEPANEL_GET_BRANCH is only accepted with explicit --edge.'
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
    step 'Starting the local preview (no system configuration changes)'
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
  bootstrap_package_manager_available "$family" || fail "The $family package manager required by ${id:-unknown} is unavailable; restore the distribution's package manager before installation."
  if [[ $id != ubuntu || $version_id != 24.04 ]]; then
    note "This host is ${id:-unknown} ${version_id:-}. The recommended, best-tested choice is Ubuntu 24.04; the installer will show this host's support tier before changing anything."
  fi

  { : <"$tty"; } 2>/dev/null || fail 'The guided installer asks questions, so it needs a terminal. Connect over SSH or the provider console and run this command again.'

  if [[ ( $channel == nightly || $channel == source ) && " ${passthrough[*]} " != *' --staging-only '* ]]; then
    fail "The $channel channel is an untested development build. Add --staging-only; never host customer production data on it."
  fi
  if [[ $channel == edge ]]; then
    [[ $branch == main ]] || fail 'The --edge channel always uses the tested main-branch publication; STEPANEL_GET_BRANCH must be unset or main.'
    local host_arch=${STEPANEL_GET_ARCH:-$(uname -m)}
    export STEPANEL_REQUIRE_PREBUILT=1
    if [[ -n ${STEPANEL_GET_PINNED_COMMIT:-} ]]; then
      [[ $STEPANEL_GET_PINNED_COMMIT =~ ^[0-9a-f]{40}$ ]] ||
        fail 'STEPANEL_GET_PINNED_COMMIT must be a full lowercase commit SHA.'
      edge_commit=$STEPANEL_GET_PINNED_COMMIT
      note "Using the verified bootstrap artifact's pinned commit ${edge_commit:0:12}."
    elif command -v curl >/dev/null 2>&1; then
      edge_commit=$(resolve_edge_commit "$repo_url" "$host_arch") ||
        fail 'Could not resolve a tested Edge binary publication. Retry after CI publishes it, or explicitly choose --nightly --staging-only or --source --staging-only.'
    else
      # Minimal VPS images may lack Git and curl. Resolve the HTTPS manifest
      # only after the operator confirms and bootstrap prerequisites install.
      edge_pending=1
    fi
  elif [[ $channel == source ]]; then
    export STEPANEL_BUILD_FROM_SOURCE=1
  fi

  if [[ $channel == edge && $edge_pending == 1 && $dry_run == 1 ]]; then
    fail 'An Edge dry-run needs curl to resolve the tested commit. Install curl yourself and retry, or use a valid STEPANEL_GET_PINNED_COMMIT from a verified Edge bootstrap; the dry-run will not install dependencies or choose mutable main.'
  fi

  # Read-only: refuse a host StePanel cannot run on before installing a
  # package, creating an account, or touching quotas.
  local build_home=${HOME:-/} build_checkout=''
  if (( EUID == 0 )); then
    local account_home
    account_home=$(getent passwd "$admin_user" | cut -d: -f6 || true)
    [[ -n $account_home ]] || account_home="/home/$admin_user"
    build_home=$account_home
  fi
  if [[ $dir_set == 1 ]]; then
    if [[ $dir == /* ]]; then build_checkout=$dir
    elif (( EUID == 0 )); then build_checkout="$build_home/$dir"
    else build_checkout="$PWD/$dir"
    fi
  else
    build_checkout="$build_home/StePanel"
  fi
  check_host_compatibility "$repo_url" "$branch" "$edge_commit" "$edge_pending" "$build_home" "$build_checkout" "$admin_user"

  if (( EUID == 0 )); then
    root_handoff "$family" "$repo_url" "$branch" "$admin_user" "$dir" "$dir_set" "$channel" "$edge_commit" "${passthrough[@]}"
    return
  fi

  command -v sudo >/dev/null 2>&1 || fail 'sudo is missing. Run this same command as root once; it will create a sudo account for you.'
  [[ $dir_set == 1 ]] || dir="$HOME/StePanel"
  show_bootstrap_plan "$family" "$branch" "$dir" "$dry_run" 0 "$repo_url" "$channel" "$edge_commit"
  confirm_bootstrap_plan
  if (( dry_run )); then
    command -v git >/dev/null 2>&1 || fail "--dry-run does not install packages. Install Git first (for example: sudo apt-get install -y git), then retry."
    note '--dry-run skips package installation; the later preflight will list any missing requirements.'
  else
    install_packages "$family" sudo "$channel"
    if [[ $channel == edge && -z $edge_commit ]]; then
      edge_commit=$(resolve_edge_commit "$repo_url" "${STEPANEL_GET_ARCH:-$(uname -m)}") ||
        fail 'Could not resolve a tested Edge binary publication after installing curl. No source build was started.'
    fi
  fi
  fetch_checkout "$repo_url" "$branch" "$dir" "$edge_commit"
  step 'Starting the guided installer'
  note 'It checks this host first, shows every change it plans, and asks before making any.'
  cd "$dir"
  offer_quotas "$dry_run" <"$tty"
  exec ./scripts/install-guided.sh "${passthrough[@]}" <"$tty"
}

usage() {
  cat <<'USAGE'
usage: get-stepanel.sh [--doctor [--json] | --plan-only] | [--stable | --edge | --nightly | --source] [--preview] [--dir DIR] [--dry-run] [--take-over-host] [--staging-only] [--caddy-cache | --no-caddy-cache]

  --doctor       Run read-only host diagnostics before installation; no checkout, packages, or build required.
  --plan-only    Show the host checks and installation stages without downloading, building, prompting, or changing files.
  --json         With --doctor, write machine-readable JSON diagnostics.
  --stable       Use the certified production release (default; currently unavailable until a release passes its production gates).
  --edge         Use the latest successfully tested main commit with published, pre-built binaries.
  --nightly      Use the newest main commit; it may not have passed CI and may compile from source.
  --source       Use the newest main commit and explicitly compile it from source.
  --preview      Run a loopback-only preview; downloads/builds files and creates local demo data, but does not configure system services.
  --dir DIR      Checkout location (default: ~/StePanel).
  --staging-only Required for --nightly and --source. Skip offsite-backup setup for a clearly labeled test host. User quotas stay required; never host customer production data.
  Other options are passed to scripts/install-guided.sh.
USAGE
}

bootstrap_plan_only() {
  local channel=$1 doctor_status=0
  printf 'StePanel installation plan (read-only; no checkout, packages, credentials, build, or host changes)\n\n'
  printf 'Selected release channel: %s\n' "$channel"
  if [[ $channel == stable ]]; then
    printf '  Stable release: unavailable until a production release passes its gates.\n'
  fi
  printf '\nInstallation progress (the same 10 phases are shown by stepanelctl install status):\n'
  printf '  01/10  Host discovery\n'
  printf '  02/10  Choose your hosting setup\n'
  printf '  03/10  Check required software and resources\n'
  printf '  04/10  Create the administrator account\n'
  printf '  05/10  Set up backups and alerts\n'
  printf '  06/10  Review planned changes\n'
  printf '  07/10  Install and configure services\n'
  printf '  08/10  Verify panel access\n'
  printf '  09/10  Create your first website\n'
  printf '  10/10  Test backup recovery\n\n'
  bootstrap_doctor 0 || doctor_status=$?
  printf '\nPlan only complete. No files or host settings were changed.\n'
  return "$doctor_status"
}

# Bootstrap doctor deliberately uses only the shell and common host utilities:
# it is available before Git, Python, stepanelctl, or the panel is installed.
# It shares the same host facts and policy used by the installer admission
# checks, and never installs packages or downloads/builds application code.
bootstrap_package_manager_available() {
  case ${1:-} in
    apt) command -v apt-get >/dev/null 2>&1 ;;
    dnf) command -v dnf >/dev/null 2>&1 ;;
    *) return 1 ;;
  esac
}

bootstrap_nearest_existing_parent() {
  local existing=${1:-} parent
  [[ -n $existing ]] || return 1
  while [[ ! -e $existing && ! -L $existing && $existing != / ]]; do
    parent=${existing%/*}
    if [[ $parent == "$existing" ]]; then
      # A relative single-component path has the current directory as parent.
      existing=.
      break
    fi
    existing=${parent:-/}
  done
  printf '%s\n' "$existing"
}

bootstrap_doctor() {
  local json=$1 os_release=${STEPANEL_GET_OS_RELEASE:-/etc/os-release}
  local id='' id_like='' version='' family='' arch virt mem_kib=0 swap_kib=0 key value path existing fstype mount source options status detail remediation quota_state quota_rc
  local action_required=0 incomplete=0 unsupported=0 unvalidated=0 exit_status=0 result_status=READY host_readiness=READY support_status=BASELINE i
  local -a names=() statuses=() details=() remediations=()
  doctor_add() {
    names+=("$1"); statuses+=("$2"); details+=("$3"); remediations+=("$4")
    case $2 in
      PASS|INFO) ;;
      UNVALIDATED) unvalidated=$((unvalidated + 1)) ;;
      ACTION_REQUIRED) action_required=$((action_required + 1)) ;;
      INCOMPLETE) incomplete=$((incomplete + 1)) ;;
      UNSUPPORTED) unsupported=$((unsupported + 1)) ;;
      *) incomplete=$((incomplete + 1)) ;;
    esac
  }
  if [[ -r $os_release ]]; then
    # shellcheck disable=SC1090
    . "$os_release"
    id=${ID:-unknown}; id_like=${ID_LIKE:-}; version=${VERSION_ID:-unknown}
    case " $id $id_like " in
      *' ubuntu '*|*' debian '*) family=apt ;;
      *' rhel '*|*' fedora '*|*' centos '*|*' rocky '*|*' almalinux '*) family=dnf ;;
    esac
    if [[ -n $family ]]; then
      case "$id:$version" in
        ubuntu:24.04|almalinux:9*|rocky:9*)
          if bootstrap_package_manager_available "$family"; then
            doctor_add 'Linux distribution and package manager' PASS "$id $version has the package manager used by the installer ($family). The selected stack's smoke-test coverage is shown during setup." ''
          else
            doctor_add 'Linux distribution and package manager' UNSUPPORTED "$id $version is recognized, but its package manager is unavailable." 'Restore apt-get (Ubuntu/Debian) or dnf (RHEL family), then rerun the doctor.'
          fi ;;
        debian:12)
          if bootstrap_package_manager_available "$family"; then
            doctor_add 'Linux distribution and package manager' PASS 'Debian 12 has the required apt-get package manager; Debian remains an experimental, unvalidated platform.' 'Use a documented baseline for production or continue only on a disposable staging host.'
            unvalidated=$((unvalidated + 1))
          else
            doctor_add 'Linux distribution and package manager' UNSUPPORTED 'Debian 12 is recognized, but apt-get is unavailable.' 'Restore apt-get, then rerun the doctor.'
          fi ;;
        *)
          if bootstrap_package_manager_available "$family"; then
            doctor_add 'Linux distribution and package manager' UNVALIDATED "$id $version has an installer-supported package manager ($family) but is outside the documented host baseline." 'Use a baseline distribution or proceed only on a disposable staging host after reviewing package and feature compatibility.'
          else
            doctor_add 'Linux distribution and package manager' UNSUPPORTED "$id $version package manager is unavailable." 'Use a Linux host with apt-get or dnf.'
          fi ;;
      esac
    else
      doctor_add 'Linux distribution and package manager' UNSUPPORTED "$id $version is outside the distributions admitted by the automated installer, even if a package manager is present." 'Use Ubuntu, Debian, AlmaLinux, or Rocky Linux for automated installation; use --preview for local evaluation.'
    fi
  else
    doctor_add 'Linux distribution and package manager' UNSUPPORTED "Cannot read $os_release." 'Use a Linux host with a readable /etc/os-release and apt-get or dnf.'
  fi
  if [[ $(uname -s 2>/dev/null || printf unknown) == Linux ]]; then
    doctor_add 'Operating system' PASS 'Linux kernel detected.' ''
  else
    doctor_add 'Operating system' UNSUPPORTED 'The native installer requires Linux.' 'Use the local preview on a Linux host or a supported Linux VM.'
  fi
  arch=${STEPANEL_GET_ARCH:-$(uname -m 2>/dev/null || printf unknown)}
  case $arch in
    x86_64|amd64|aarch64|arm64) doctor_add 'CPU architecture' PASS "$arch is supported." '' ;;
    *) doctor_add 'CPU architecture' UNSUPPORTED "$arch is not supported." 'Use an x86_64 or arm64 Linux server.' ;;
  esac
  if [[ -d ${STEPANEL_GET_SYSTEMD_DIR:-/run/systemd/system} ]]; then
    doctor_add 'systemd' PASS 'The systemd runtime directory is present.' ''
  else
    doctor_add 'systemd' UNSUPPORTED 'systemd is not running.' 'Use a full Linux VM or VPS booted with systemd.'
  fi
  virt=${STEPANEL_GET_VIRT:-}
  if [[ -z $virt ]]; then
    if command -v systemd-detect-virt >/dev/null 2>&1; then virt=$(systemd-detect-virt --container 2>/dev/null) || virt=none
    elif [[ -e /.dockerenv || -e /run/.containerenv ]]; then virt=container
    else virt=none; fi
  fi
  if [[ $virt == none ]]; then doctor_add 'Virtualization' PASS 'No container virtualization was detected.' ''
  else doctor_add 'Virtualization' UNSUPPORTED "Detected $virt; container hosts cannot provide the required filesystem quota isolation." 'Use a full VPS/VM or bare metal server.'; fi
  local marker found_panel=''
  for marker in /usr/local/cpanel /usr/local/psa /usr/local/directadmin /usr/local/hestia /usr/local/vesta /usr/local/ispconfig /www/server/panel /home/clp /usr/local/CyberCP; do
    if [[ -e ${STEPANEL_GET_ROOT:-}$marker ]]; then found_panel=$marker; break; fi
  done
  if [[ -z $found_panel ]]; then doctor_add 'Existing hosting control panel' PASS 'No known conflicting hosting panel was detected.' ''
  else doctor_add 'Existing hosting control panel' UNSUPPORTED "Found $found_panel; StePanel requires a dedicated host." 'Choose a fresh server.'; fi

  local -a tools=(git curl tar sha256sum python3 flock ss sudo)
  local missing=() package
  for value in "${tools[@]}"; do
    command -v "$value" >/dev/null 2>&1 && continue
    case $value in
      git|curl|tar|python3|sudo|rclone) package=$value ;;
      sha256sum) package=coreutils ;;
      flock) package=util-linux ;;
      ss) [[ $family == dnf ]] && package=iproute || package=iproute2 ;;
      *) package=$value ;;
    esac
    missing+=("$package")
  done
  if ((${#missing[@]} == 0)); then doctor_add 'Bootstrap prerequisites' PASS 'Git, HTTPS download, archive, Python, locking, socket, and sudo are present.' ''
  else
    local manager remediation_text
    if [[ $family == apt ]]; then manager='sudo apt-get -o APT::Update::Error-Mode=any update && sudo apt-get install -y'; remediation_text="$manager ${missing[*]}"
    elif [[ $family == dnf ]]; then manager='sudo dnf install -y'; remediation_text="$manager ${missing[*]}"
    else remediation_text='Install the missing commands using your distribution package manager.'; fi
    doctor_add 'Bootstrap prerequisites' ACTION_REQUIRED "Missing: ${missing[*]}." "$remediation_text"
  fi
  if command -v rclone >/dev/null 2>&1; then
    doctor_add 'Offsite backup tooling' PASS 'rclone is available for production backup setup.' ''
  else
    doctor_add 'Offsite backup tooling' INFO 'rclone is not installed; the bootstrap installs it for production profile setup.' 'A clearly labeled --staging-only installation can defer offsite backup setup.'
  fi
  if [[ -r ${STEPANEL_GET_MEMINFO:-/proc/meminfo} ]]; then
    while IFS=': ' read -r key value _; do case $key in MemTotal) mem_kib=$value ;; SwapTotal) swap_kib=$value ;; esac; done <"${STEPANEL_GET_MEMINFO:-/proc/meminfo}"
  fi
  if [[ $mem_kib =~ ^[0-9]+$ && $swap_kib =~ ^[0-9]+$ ]]; then
    if (( mem_kib + swap_kib >= 2 * 1024 * 1024 )); then doctor_add 'Build resources' INFO "$((mem_kib / 1024)) MiB RAM and $((swap_kib / 1024)) MiB swap detected; source-build needs are checked only if a matching verified binary is unavailable." ''
    else doctor_add 'Build resources' INFO "$(( (mem_kib + swap_kib) / 1024 )) MiB combined RAM and swap; source fallback may require adding memory/swap." 'A source build needs at least 2 GiB RAM plus swap; prebuilt availability is checked during setup.'; fi
  else doctor_add 'Build resources' INFO 'Memory and swap totals could not be read.' 'Check /proc/meminfo.'; fi

  local doctor_path_root=${STEPANEL_GET_DOCTOR_PATH_ROOT:-} probe_path
  for path in /var/www /home; do
    if [[ -n $doctor_path_root ]]; then
      probe_path="${doctor_path_root%/}$path"
    else
      probe_path=$path
    fi
    if ! existing=$(bootstrap_nearest_existing_parent "$probe_path"); then
      doctor_add "Filesystem for $path" INCOMPLETE "Could not determine an existing parent for $path." 'Check the configured absolute path and rerun the doctor.'
      doctor_add "User quotas for $path" INCOMPLETE "Could not inspect quota state because no existing parent for $path could be determined." 'Check the configured absolute path and rerun the doctor.'
      continue
    fi
    fstype=''
    if command -v stat >/dev/null 2>&1; then fstype=$(stat -f -c %T -- "$existing" 2>/dev/null) || fstype=; fi
    case $fstype in
      ext2/ext3|ext4|xfs) doctor_add "Filesystem for $path" PASS "$fstype detected using existing path $existing." '' ;;
      '') doctor_add "Filesystem for $path" INCOMPLETE "Could not identify the filesystem containing $path." 'Check the mount before installation.' ;;
      *) doctor_add "Filesystem for $path" UNSUPPORTED "$fstype cannot provide the supported user-quota setup." 'Use ext4 or XFS.' ;;
    esac
    status=ACTION_REQUIRED; detail="User quota enforcement could not be verified for $path."; remediation='Enable and verify user quotas; StePanel requires quotas for tenant isolation.'
    if command -v findmnt >/dev/null 2>&1; then
      mount=$(findmnt -no TARGET -T "$existing" 2>/dev/null) || mount=
      options=$(findmnt -no OPTIONS -T "$existing" 2>/dev/null) || options=
      source=$(findmnt -no SOURCE -T "$existing" 2>/dev/null) || source=
      fstype=$(findmnt -no FSTYPE -T "$existing" 2>/dev/null) || fstype=
      if [[ -n $mount && $options =~ (^|,)(usrquota|uquota)(,|$) ]]; then
        case $fstype in
          ext4)
            if command -v quotaon >/dev/null 2>&1; then
              if quota_state=$(quotaon -p -u "$source" 2>&1); then quota_rc=0; else quota_rc=$?; fi
              if [[ $quota_state == *"user quota on "*" ($source) is on"* ]]; then
                status=PASS; detail="Enforced ext4 user quotas are active for $path ($mount)."; remediation=''
              elif [[ $quota_state == *"user quota on "*" ($source) is off"* ]]; then
                detail="Ext4 reports user quota enforcement is off for $path ($mount)."
              else
                status=INCOMPLETE; detail="quotaon could not confirm enforcement for $path ($mount) (exit $quota_rc): ${quota_state:-no diagnostic output}"; remediation='Rerun this doctor with sudo and verify quota tools are installed; do not proceed until enforcement is confirmed.'
              fi
            else status=INCOMPLETE; detail="Quota mount options exist for $path ($mount), but quota tools are unavailable to verify enforcement."; remediation='Rerun with sudo after installing quota utilities.'; fi
            ;;
          xfs)
            if command -v xfs_quota >/dev/null 2>&1 && quota_state=$(xfs_quota -x -c 'state -u' "$mount" 2>&1); then
              if [[ $quota_state == *"User quota state on $mount ("* && $quota_state == *'Accounting: ON'* && $quota_state == *'Enforcement: ON'* ]]; then status=PASS; detail="Enforced XFS user quotas are active for $path ($mount)."; remediation=''
              elif [[ $quota_state == *"User quota state on $mount ("* && $quota_state == *'Accounting: '* && $quota_state == *'Enforcement: '* && ( $quota_state == *'Accounting: OFF'* || $quota_state == *'Enforcement: OFF'* ) ]]; then
                detail="XFS user quota accounting or enforcement is off for $path ($mount)."
              else status=INCOMPLETE; detail="xfs_quota returned an unrecognized status for $path ($mount); enforcement is unconfirmed."; remediation='Rerun this doctor with permissions to inspect quotas and verify the quota tools output.'; fi
            else status=INCOMPLETE; detail="Quota mount options exist for $path ($mount), but XFS enforcement could not be verified."; remediation='Rerun with sudo after installing xfs_quota.'; fi
            ;;
          *) status=UNSUPPORTED; detail="User-quota mount options exist, but $fstype is not a supported quota filesystem for $path ($mount)." ;;
        esac
      elif [[ -n $mount ]]; then
        detail="User-quota mount options are missing for $path ($mount)."
      else
        status=INCOMPLETE; detail="findmnt could not identify the filesystem and quota state for $path."; remediation='Verify that mount inspection works, then rerun this doctor.'
      fi
    else
      status=INCOMPLETE; detail="findmnt is unavailable, so quota state for $path is unconfirmed."; remediation='Install util-linux, then rerun this doctor.'
    fi
    doctor_add "User quotas for $path" "$status" "$detail" "$remediation"
  done

  local tmp_available_kib=''
  if command -v df >/dev/null 2>&1; then
    tmp_available_kib=$(df -Pk -- "${TMPDIR:-/tmp}" 2>/dev/null | awk 'NR == 2 { print $4 }') || tmp_available_kib=
  fi
  if [[ $tmp_available_kib =~ ^[0-9]+$ ]]; then
    doctor_add "Free space on ${TMPDIR:-/tmp}" INFO "$((tmp_available_kib / 1024)) MiB available; source-build storage is checked against the selected checkout and Go cache paths after channel selection." ''
  else
    doctor_add "Free space on ${TMPDIR:-/tmp}" INFO 'Could not read temporary-directory free space.' 'The detailed source-build preflight reports an inspection failure before downloading a compiler.'
  fi

  local listeners=''
  if command -v ss >/dev/null 2>&1; then
    listeners=$(ss -ltnH '( sport = :80 or sport = :443 )' 2>/dev/null) || listeners=unknown
    case $listeners in
      '') doctor_add 'Web ports 80/443' PASS 'No process is listening on the web ports.' '' ;;
      unknown) doctor_add 'Web ports 80/443' INCOMPLETE 'Could not inspect port listeners.' 'Install iproute2 (Debian/Ubuntu) or iproute (RHEL family), then rerun.' ;;
      *) doctor_add 'Web ports 80/443' ACTION_REQUIRED 'One or both web ports already have listeners; the installer needs explicit adoption/takeover review.' 'Identify the owning service and choose its adoption or takeover plan before installing.' ;;
    esac
  else
    doctor_add 'Web ports 80/443' INCOMPLETE 'The ss socket inspection tool is missing.' 'Install iproute2 (Ubuntu/Debian) or iproute (RHEL family), then rerun.'
  fi

  if (( unsupported > 0 )); then host_readiness=UNSUPPORTED; exit_status=3
  elif (( incomplete > 0 )); then host_readiness=INCOMPLETE; exit_status=2
  elif (( action_required > 0 )); then host_readiness=NEEDS_ATTENTION; exit_status=1
  fi
  result_status=$host_readiness
  if (( unvalidated > 0 )); then
    support_status=UNVALIDATED
    if [[ $host_readiness == READY ]]; then
      result_status=UNVALIDATED
      exit_status=4
    fi
  fi

  if (( json )); then
    printf '{"schema_version":1,"source":"get-stepanel-bootstrap-doctor","read_only":true,"status":"%s","host_readiness":"%s","support_status":"%s","checks":[' "$result_status" "$host_readiness" "$support_status"
    for ((i=0; i<${#names[@]}; i++)); do
      (( i == 0 )) || printf ','
      printf '{"name":"%s","status":"%s","message":"%s","remediation":"%s"}' \
        "$(doctor_json_escape "${names[i]}")" "${statuses[i]}" "$(doctor_json_escape "${details[i]}")" "$(doctor_json_escape "${remediations[i]}")"
    done
    printf ']}'$'\n'
  else
    printf 'StePanel bootstrap doctor (read-only)\n\n'
    printf 'Distribution support: %s\n\n' "$support_status"
    for ((i=0; i<${#names[@]}; i++)); do
      printf '%-17s %s: %s\n' "${statuses[i]}" "${names[i]}" "${details[i]}"
      [[ -z ${remediations[i]} ]] || printf '  Fix: %s\n' "${remediations[i]}"
    done
    case $result_status in
      UNSUPPORTED) printf '\nThis host is unsupported. Nothing was installed or changed.\n' ;;
      INCOMPLETE) printf '\nSome required host checks could not be confirmed. Nothing was installed or changed.\n' ;;
      NEEDS_ATTENTION) printf '\n%d check(s) need changes before installation. Nothing was installed or changed.\n' "$action_required" ;;
      UNVALIDATED) printf '\nHost prerequisites pass, but this distribution is unvalidated. Use a documented baseline or a disposable staging host. Nothing was installed or changed.\n' ;;
      READY) printf '\nHost checks passed. Installation will recheck requirements before any changes.\n' ;;
    esac
  fi
  return "$exit_status"
}

doctor_json_escape() {
  local LC_ALL=C value=$1 output='' char ord encoded i
  for ((i=0; i<${#value}; i++)); do
    char=${value:i:1}
    case $char in
      \\) output+='\\' ;;
      '"') output+='\"' ;;
      *)
        printf -v ord '%d' "'$char"
        case $ord in
          8) output+='\b' ;;
          9) output+='\t' ;;
          10) output+='\n' ;;
          12) output+='\f' ;;
          13) output+='\r' ;;
          *)
            if (( ord < 32 )); then printf -v encoded '\\u%04x' "$ord"; output+=$encoded
            else output+=$char; fi
            ;;
        esac
        ;;
    esac
  done
  printf '%s' "$output"
}

usage_error() {
  [[ $# == 0 ]] || printf '%s\n' "$*" >&2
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

# The edge-builds release publishes this pointer only after both architecture
# bundles for a successful CI commit are uploaded. Resolving it pins the
# checkout to tested binaries instead of a newer main commit without assets.
resolve_edge_commit() {
  local repo_url=$1 arch=$2 base manifest commit
  case $arch in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) echo "Unsupported architecture for Edge binaries: $arch" >&2; return 1 ;;
  esac
  case $repo_url in
    https://github.com/cyberducttape/StePanel|https://github.com/cyberducttape/StePanel.git|\
    git@github.com:cyberducttape/StePanel|git@github.com:cyberducttape/StePanel.git|\
    ssh://git@github.com/cyberducttape/StePanel|ssh://git@github.com/cyberducttape/StePanel.git) ;;
    *) echo 'The --edge channel is available only from the official StePanel repository.' >&2; return 1 ;;
  esac
  if [[ ${STEPANEL_GET_TEST_EDGE_COMMIT:-} =~ ^[0-9a-f]{40}$ ]]; then
    printf '%s\n' "$STEPANEL_GET_TEST_EDGE_COMMIT"
    return 0
  fi
  command -v curl >/dev/null 2>&1 || { echo 'curl is required to resolve tested Edge binaries.' >&2; return 1; }
  base=${STEPANEL_PREBUILT_BASE_URL:-https://github.com/cyberducttape/StePanel/releases/download/edge-builds}
  manifest=$(mktemp "${TMPDIR:-/tmp}/stepanel-edge-latest.XXXXXX") || return 1
  if ! curl --fail --silent --show-error --location --proto '=https' --tlsv1.2 --max-time 30 --max-filesize 4096 \
      -o "$manifest" "$base/edge-latest.txt"; then
    rm -f -- "$manifest"
    echo 'The Edge binary publication pointer is unavailable.' >&2
    return 1
  fi
  commit=$(sed -n 's/^commit=\([0-9a-f]\{40\}\)$/\1/p' "$manifest" | head -n 1)
  if [[ ! $commit =~ ^[0-9a-f]{40}$ ]] || ! grep -Fxq "arch=$arch" "$manifest"; then
    rm -f -- "$manifest"
    echo 'The Edge binary publication does not include a valid commit and this architecture.' >&2
    return 1
  fi
  rm -f -- "$manifest"
  if ! curl --fail --silent --location --head --proto '=https' --tlsv1.2 --max-time 30 \
      "$base/stepanel-edge-$commit-linux-$arch.tar.gz" >/dev/null ||
     ! curl --fail --silent --location --head --proto '=https' --tlsv1.2 --max-time 30 \
      "$base/stepanel-edge-$commit-linux-$arch.tar.gz.sha256" >/dev/null; then
    echo "The published Edge pointer has no complete $arch bundle for $commit." >&2
    return 1
  fi
  printf '%s\n' "$commit"
}

# prebuilt_bundle_published REPO_URL BRANCH ARCH reports, read-only, whether
# verified pre-built binaries exist for the commit this run will install, so
# the server does not need to compile. Anything uncertain answers no, which
# keeps the build requirements. STEPANEL_GET_PREBUILT=1|0 pins the answer for
# scripts/test-get-stepanel.sh.
prebuilt_bundle_published() {
  local repo_url=$1 branch=$2 arch=$3 commit=${4:-} base
  case ${STEPANEL_GET_PREBUILT:-} in
    1) return 0 ;;
    0) return 1 ;;
  esac
  [[ ${STEPANEL_BUILD_FROM_SOURCE:-0} != 1 ]] || return 1
  case $repo_url in
    https://github.com/cyberducttape/StePanel|https://github.com/cyberducttape/StePanel.git|\
    git@github.com:cyberducttape/StePanel|git@github.com:cyberducttape/StePanel.git|\
    ssh://git@github.com/cyberducttape/StePanel|ssh://git@github.com/cyberducttape/StePanel.git) ;;
    *) return 1 ;;
  esac
  case $arch in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) return 1 ;;
  esac
  if [[ -z $commit ]]; then
    command -v git >/dev/null 2>&1 || return 1
    commit=$(git ls-remote -- "$repo_url" "refs/heads/$branch" 2>/dev/null | awk 'NR == 1 { print $1 }') || return 1
  fi
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || return 1
  command -v curl >/dev/null 2>&1 || return 1
  base=${STEPANEL_PREBUILT_BASE_URL:-https://github.com/cyberducttape/StePanel/releases/download/edge-builds}
  curl --fail --silent --head --location --proto '=https' --max-time 15 --output /dev/null \
    "$base/stepanel-edge-$commit-linux-$arch.tar.gz" 2>/dev/null &&
    curl --fail --silent --head --location --proto '=https' --max-time 15 --output /dev/null \
    "$base/stepanel-edge-$commit-linux-$arch.tar.gz.sha256" 2>/dev/null
}

# bootstrap_source_build_resource_issues mirrors the measured checks in
# install-build-preflight.sh so source-only hosts are rejected before bootstrap
# installs packages, creates an account, or prepares quotas. The guided checker
# repeats the checks at the actual checkout immediately before compiler use.
bootstrap_source_build_resource_issues() {
  local build_home=$1 checkout=$2 build_user=${3:-}
  local tmp_root=${TMPDIR:-/tmp} go_tmp_root cache_root=${XDG_CACHE_HOME:-$build_home/.cache}
  go_tmp_root=${GOTMPDIR:-$tmp_root}
  local go_cache go_path module_cache go_path_first existing record filesystem available device_id index path required is_temp
  local cgroup_path cgroup_dir cgroup_limit memory_path cgroup_root current_cgroup limit_file limit parent_cgroup cgroup_problem cgroup_file_name
  local index2 found meminfo=${STEPANEL_GET_MEMINFO:-/proc/meminfo} cgroup_file=${STEPANEL_GET_CGROUP_FILE:-/proc/self/cgroup}
  local mem_kib minimum_tmp minimum_repo minimum_cache minimum_memory
  local -a missing=() paths=() labels=() required_kib=() devices=() filesystems=() disk_required=() disk_free=() disk_labels=() disk_has_temp=()
  minimum_tmp=${STEPANEL_MIN_BUILD_TMP_KIB:-2097152}
  minimum_repo=${STEPANEL_MIN_BUILD_REPO_KIB:-524288}
  minimum_cache=${STEPANEL_MIN_BUILD_CACHE_KIB:-2097152}
  minimum_memory=${STEPANEL_MIN_BUILD_MEMORY_KIB:-2097152}
  for required in "$minimum_tmp" "$minimum_repo" "$minimum_cache" "$minimum_memory"; do
    if [[ ! $required =~ ^[1-9][0-9]*$ ]]; then
      printf 'invalid source-build resource threshold: %s\n' "$required"
      return 0
    fi
  done
  if [[ $EUID == 0 && -n $build_user ]]; then
    if command -v go >/dev/null 2>&1 && command -v runuser >/dev/null 2>&1 &&
      [[ $(id -u "$build_user" 2>/dev/null || true) =~ ^[0-9]+$ ]]; then
      go_cache=${GOCACHE:-$(runuser -u "$build_user" -- env HOME="$build_home" GOTOOLCHAIN=local bash -c 'cd "$HOME" && exec go env GOCACHE' 2>/dev/null || true)}
      go_path=${GOPATH:-$(runuser -u "$build_user" -- env HOME="$build_home" GOTOOLCHAIN=local bash -c 'cd "$HOME" && exec go env GOPATH' 2>/dev/null || true)}
      module_cache=${GOMODCACHE:-$(runuser -u "$build_user" -- env HOME="$build_home" GOTOOLCHAIN=local bash -c 'cd "$HOME" && exec go env GOMODCACHE' 2>/dev/null || true)}
    else
      # The target account may not exist yet; do not use root's persisted Go
      # settings to predict its eventual source-build paths.
      go_cache=${GOCACHE:-$cache_root/go-build}
      go_path=${GOPATH:-$build_home/go}
      go_path_first=${go_path%%:*}
      module_cache=${GOMODCACHE:-$go_path_first/pkg/mod}
    fi
  elif command -v go >/dev/null 2>&1; then
    go_cache=${GOCACHE:-$(GOTOOLCHAIN=local go env GOCACHE 2>/dev/null || true)}
    go_path=${GOPATH:-$(GOTOOLCHAIN=local go env GOPATH 2>/dev/null || true)}
    module_cache=${GOMODCACHE:-$(GOTOOLCHAIN=local go env GOMODCACHE 2>/dev/null || true)}
  else
    go_cache=${GOCACHE:-$cache_root/go-build}
    go_path=${GOPATH:-$build_home/go}
    go_path_first=${go_path%%:*}
    module_cache=${GOMODCACHE:-$go_path_first/pkg/mod}
  fi
  go_path_first=${go_path%%:*}
  if [[ -z $go_cache || -z $go_path || -z $module_cache ]]; then
    missing+=("could not resolve effective Go build and module cache paths")
  fi
  paths=("$tmp_root" "$go_tmp_root" "$checkout" "$go_cache" "$module_cache")
  labels=('temporary build staging (TMPDIR)' 'temporary Go build files (GOTMPDIR)' 'checkout' 'Go build cache' 'Go module cache')
  required_kib=("$minimum_tmp" "$minimum_tmp" "$minimum_repo" "$((minimum_cache / 2))" "$((minimum_cache - minimum_cache / 2))")

  mem_kib=$(awk '$1 == "MemTotal:" { m = $2 } $1 == "SwapTotal:" { s = $2; have_swap = 1 } END { if (m && have_swap) print m + s }' "$meminfo" 2>/dev/null || true)
  if [[ ! $mem_kib =~ ^[0-9]+$ ]]; then
    missing+=("could not inspect RAM and swap totals from $meminfo")
  elif (( mem_kib < minimum_memory )); then
    missing+=("source build needs ${minimum_memory} KiB of RAM plus swap; this host has ${mem_kib} KiB. Add swap before installing (see docs/INSTALLATION.md#build-resources)")
  fi
  cgroup_membership=
  cgroup_path=
  memory_path=
  cgroup_limit=
  cgroup_problem=
  if ! cgroup_membership=$(cat "$cgroup_file" 2>/dev/null); then
    cgroup_problem="could not inspect cgroup membership from $cgroup_file"
  else
    # Check for v1 memory first because hybrid hosts also have a unified entry.
    memory_path=$(awk -F: '$2 ~ /(^|,)memory(,|$)/ {print $3; exit}' <<<"$cgroup_membership")
    cgroup_path=$(awk -F: '$1 == "0" {print $3; exit}' <<<"$cgroup_membership")
  fi
  if [[ -n $memory_path ]]; then
    cgroup_root=${STEPANEL_GET_CGROUP_V1_ROOT:-/sys/fs/cgroup/memory}
    cgroup_dir=${STEPANEL_GET_CGROUP_V1_DIR:-/sys/fs/cgroup/memory$memory_path}
    current_cgroup=$cgroup_dir
    cgroup_file_name=memory.limit_in_bytes
  elif [[ -n $cgroup_path ]]; then
    cgroup_root=${STEPANEL_GET_CGROUP_ROOT:-/sys/fs/cgroup}
    cgroup_dir=${STEPANEL_GET_CGROUP_DIR:-/sys/fs/cgroup$cgroup_path}
    current_cgroup=$cgroup_dir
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
        # cgroup v2 omits memory.max where its memory controller is not
        # enabled. Walk up to find any imposed ancestor limit; the mount root
        # itself may not expose the controller file.
        [[ $current_cgroup == "$cgroup_root" ]] && break
        parent_cgroup=${current_cgroup%/*}
        parent_cgroup=${parent_cgroup:-/}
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
          :
        elif [[ -z $cgroup_limit ]] || (( limit < cgroup_limit )); then
          cgroup_limit=$limit
        fi
      elif [[ $cgroup_file_name == memory.max && $limit != max ]]; then
        cgroup_problem="unrecognized cgroup memory limit '$limit' at $limit_file"
        break
      fi
      [[ $current_cgroup == "$cgroup_root" ]] && break
      parent_cgroup=${current_cgroup%/*}
      parent_cgroup=${parent_cgroup:-/}
      if [[ $parent_cgroup == "$current_cgroup" || $current_cgroup != "$cgroup_root"/* ]]; then
        cgroup_problem="could not walk cgroup memory limits from $current_cgroup to $cgroup_root"
        break
      fi
      current_cgroup=$parent_cgroup
    done
  fi
  [[ -z $cgroup_problem ]] || missing+=("$cgroup_problem")
  if [[ $cgroup_limit =~ ^[0-9]+$ ]] && (( cgroup_limit / 1024 < minimum_memory )); then
    missing+=("source build cgroup memory limit is $((cgroup_limit / 1024)) KiB; ${minimum_memory} KiB required")
  fi

  for index in "${!paths[@]}"; do
    path=${paths[index]}
    is_temp=0
    [[ ${labels[index]} != temporary* ]] || is_temp=1
    existing=$(bootstrap_nearest_existing_parent "$path") || {
      missing+=("could not find an existing parent for ${labels[index]} at $path")
      continue
    }
    if ! record=$(df -Pk -- "$existing" 2>/dev/null | awk 'NR == 2 { print $1 "\t" $4 }'); then
      missing+=("could not inspect free space for ${labels[index]} at $path")
      continue
    fi
    IFS=$'\t' read -r filesystem available <<<"$record"
    if [[ -z $filesystem || ! $available =~ ^[0-9]+$ ]]; then
      missing+=("could not inspect free space for ${labels[index]} at $path")
      continue
    fi
    device_id=$(stat -L -c '%d' -- "$existing" 2>/dev/null) || {
      missing+=("could not inspect filesystem identity for ${labels[index]} at $path")
      continue
    }
    found=0
    for index2 in "${!filesystems[@]}"; do
      if [[ ${devices[index2]} == "$device_id" ]]; then
        if (( ! is_temp || ! disk_has_temp[index2] )); then
          disk_required[index2]=$((disk_required[index2] + required_kib[index]))
        fi
        (( ! is_temp )) || disk_has_temp[index2]=1
        disk_labels[index2]+="; ${labels[index]} ($path)"
        if (( available < disk_free[index2] )); then disk_free[index2]=$available; fi
        found=1
        break
      fi
    done
    if (( ! found )); then
      devices+=("$device_id")
      filesystems+=("$filesystem")
      disk_required+=("${required_kib[index]}")
      disk_free+=("$available")
      disk_labels+=("${labels[index]} ($path)")
      disk_has_temp+=("$is_temp")
    fi
  done
  for index in "${!filesystems[@]}"; do
    if (( disk_free[index] < disk_required[index] )); then
      missing+=("combined build storage on ${filesystems[index]}: ${disk_free[index]} KiB free for ${disk_labels[index]}, ${disk_required[index]} KiB required. Move TMPDIR, GOTMPDIR, checkout, GOCACHE, or GOMODCACHE to a filesystem with enough space, or free space there")
    fi
  done
  printf '%s\n' "${missing[@]}"
}

# check_host_compatibility inspects the host without changing it. Problems the
# installer cannot fix (wrong architecture, no systemd, a container, another
# control panel, an unsupported filesystem) stop here, before the first change.
# Missing packages, quotas and swap are listed as things to prepare. Each fact
# can be supplied by STEPANEL_GET_* for scripts/test-get-stepanel.sh.
check_host_compatibility() {
  local repo_url=${1:-} branch=${2:-main} expected_commit=${3:-} edge_pending=${4:-0}
  local build_home=${5:-${HOME:-/}} build_checkout=${6:-} admin_user=${7:-}
  local -a unsupported=() prepare=()
  local arch virt value fstype path existing marker prebuilt=0 resource_issue
  local root=${STEPANEL_GET_ROOT:-}
  step 'Checking this server (read-only)'

  arch=${STEPANEL_GET_ARCH:-$(uname -m)}
  case $arch in
    x86_64|amd64|aarch64|arm64) note "Architecture: $arch" ;;
    *) unsupported+=("CPU architecture $arch is not supported; use an x86_64 or arm64 server.") ;;
  esac

  if [[ -d ${STEPANEL_GET_SYSTEMD_DIR:-/run/systemd/system} ]]; then
    note 'Service manager: systemd'
  else
    unsupported+=('systemd is not running, so StePanel cannot manage its services. Use a full Linux VM or VPS booted with systemd.')
  fi

  virt=${STEPANEL_GET_VIRT:-}
  if [[ -z $virt ]]; then
    if command -v systemd-detect-virt >/dev/null 2>&1; then
      virt=$(systemd-detect-virt --container 2>/dev/null) || virt=none
    elif [[ -e /.dockerenv || -e /run/.containerenv ]]; then
      virt=container
    else
      virt=none
    fi
  fi
  if [[ $virt != none ]]; then
    unsupported+=("This is a $virt container. Containers cannot enable the filesystem quotas StePanel requires; use a full VM or VPS (KVM, VMware, Hyper-V, Xen or bare metal).")
  fi

  for marker in /usr/local/cpanel /usr/local/psa /usr/local/directadmin /usr/local/hestia /usr/local/vesta /usr/local/ispconfig /www/server/panel /home/clp /usr/local/CyberCP; do
    if [[ -e $root$marker ]]; then
      unsupported+=("Another hosting control panel is installed ($marker). StePanel needs a server of its own; use a fresh one.")
      break
    fi
  done

  # Compiling is what needs 2 GiB of memory and 3 GiB of disk. When this
  # commit's verified binaries are published, nothing is compiled here; if
  # they turn out to be unusable later, the guided installer repeats the
  # build checks before downloading a compiler.
  if [[ -n $expected_commit || $edge_pending == 1 ]]; then
    # Edge is binary-only. A resolved commit came from the publication
    # manifest/artifact check or a verified bootstrap pin; a deferred commit
    # is resolved after the operator confirms and curl is installed. Neither
    # state may turn into a source-build resource prerequisite.
    prebuilt=1
    note 'Edge is binary-only; source-build memory and disk requirements do not apply.'
  elif prebuilt_bundle_published "$repo_url" "$branch" "$arch"; then
    prebuilt=1
    note 'Pre-built binaries are published for this version, so nothing is compiled on this server.'
  fi

  if (( ! prebuilt )); then
    if [[ -n $admin_user && $EUID == 0 ]]; then
      local passwd_record target_home
      passwd_record=$(getent passwd "$admin_user" 2>/dev/null || true)
      target_home=$(cut -d: -f6 <<<"$passwd_record")
      [[ -n $target_home ]] || target_home="/home/$admin_user"
      build_home=${STEPANEL_GET_BUILD_HOME:-$target_home}
    else
      build_home=${STEPANEL_GET_BUILD_HOME:-$build_home}
    fi
    if [[ -n ${STEPANEL_GET_BUILD_DIR:-} ]]; then
      build_checkout=$STEPANEL_GET_BUILD_DIR
    elif [[ -z $build_checkout ]]; then
      build_checkout="$build_home/StePanel"
    elif [[ $build_checkout != /* ]]; then
      if [[ $EUID == 0 ]]; then build_checkout="$build_home/$build_checkout"; else build_checkout="$PWD/$build_checkout"; fi
    fi
    note "Checking source-build storage for TMPDIR, GOTMPDIR, checkout, Go build cache, and module cache before bootstrap changes."
    while IFS= read -r resource_issue; do
      [[ -n $resource_issue ]] && prepare+=("$resource_issue")
    done < <(bootstrap_source_build_resource_issues "$build_home" "$build_checkout" "$admin_user")
  fi

  for path in /var/www /home; do
    value=STEPANEL_GET_FSTYPE_${path//[^a-z]/_}
    fstype=${!value:-}
    if [[ -z $fstype ]] && command -v stat >/dev/null 2>&1; then
      existing=$(bootstrap_nearest_existing_parent "$path") || {
        note "Could not find an existing parent for $path while checking its filesystem type."
        continue
      }
      fstype=$(stat -f -c %T -- "$existing" 2>/dev/null) || fstype=
    fi
    case $fstype in
      '') ;;
      ext2/ext3|ext4) note "Filesystem for $path: ext4 (quotas can be enabled in place)" ;;
      xfs) note "Filesystem for $path: XFS (quotas need a mount option and a reboot; the installer explains how)" ;;
      *) unsupported+=("$path is on a $fstype filesystem, which cannot enforce the per-user disk quotas StePanel requires. Use ext4 or XFS.") ;;
    esac
  done

  if (( ${#unsupported[@]} )); then
    printf '
This server cannot run StePanel:
' >&2
    printf '  - %s
' "${unsupported[@]}" >&2
    fail 'Nothing was changed. Choose a server that meets the requirements in docs/INSTALLATION.md#supported-operating-systems.'
  fi
  if (( ${#prepare[@]} )); then
    printf '
Prepare this before installing:
' >&2
    printf '  - %s
' "${prepare[@]}" >&2
    fail 'Nothing was changed. Rerun this command after preparing the server.'
  fi
  note 'Compatible. Missing packages and disk quotas are set up in the next steps, each after you confirm it.'
}

bootstrap_package_names() {
  local family=$1 channel=${2:-}
  local -a packages
  if [[ $family == apt ]]; then
    packages=(git curl tar coreutils python3 util-linux iproute2 sudo)
  else
    packages=(git curl tar coreutils python3 util-linux iproute sudo)
  fi
  [[ " ${passthrough[*]:-} " == *' --staging-only '* ]] || packages+=(rclone)
  [[ $channel != edge ]] || packages+=(gh)
  printf '%s\n' "${packages[*]}"
}

show_bootstrap_plan() {
  local family=$1 branch=$2 dir=$3 dry_run=$4 root_bootstrap=$5 repo_url=$6 channel=$7 commit=${8:-}
  local package_list
  package_list=$(bootstrap_package_names "$family" "$channel")
  step 'Bootstrap change plan'
  case $channel in
    edge)
      if [[ -n $commit ]]; then
        note "Source channel: latest tested Edge publication (${commit:0:12})"
      else
        note 'Source channel: latest tested Edge publication (resolved after bootstrap packages are installed)'
      fi
      ;;
    nightly) note "Source channel: newest development snapshot (branch $branch; not necessarily CI-tested)" ;;
    source) note "Source channel: newest source snapshot (branch $branch; binaries will be compiled here)" ;;
    *) note "Source channel: $channel (branch $branch)" ;;
  esac
  note "Repository: $repo_url"
  [[ $channel != edge ]] || note 'Edge artifact verification: install the official GitHub CLI package and its signed package source.'
  if [[ $channel == edge ]]; then
    if [[ -n $commit ]]; then
      note "Checkout: $dir (clean official checkout pinned to tested commit ${commit:0:12})"
    else
      note "Checkout: $dir (clean official checkout pinned after the HTTPS publication manifest is resolved)"
    fi
  else
    note "Checkout: $dir (existing checkouts must match this remote/branch and be clean)"
  fi
  if (( dry_run )); then
    note 'System packages and bootstrap sudo account: no changes (--dry-run).'
    note 'The checkout/build and guided settings may still be written; the later host plan is a preview.'
  else
    note "Package manager: $([[ $family == apt ]] && printf apt-get || printf dnf); packages checked/installed: $package_list"
    if (( root_bootstrap )); then
      note "Sudo account: reuse an existing $admin_user only if it already has sudo/wheel authorization and passes an authenticated sudo check; the bootstrap will not grant access to an existing account. If the account does not exist, the bootstrap creates it and asks you to set its password."
    else
      note 'Sudo account: already exists; no account changes are planned.'
    fi
  fi
  note 'Quota setup, if needed, is a separate step that shows its exact change and asks again.'
  note 'The guided host installer later shows and confirms its own package, service, and configuration plan.'
}

confirm_bootstrap_plan() {
  local answer
  if [[ -n $bootstrap_input_fd ]]; then
    read -r -u "$bootstrap_input_fd" -p 'Continue with these bootstrap steps? [y/N]: ' answer || answer=
    exec {bootstrap_input_fd}<&-
    bootstrap_input_fd=''
  else
    read -r -p 'Continue with these bootstrap steps? [y/N]: ' answer <"$tty" || answer=
  fi
  [[ ${answer,,} == y || ${answer,,} == yes ]] || fail 'Bootstrap cancelled before package, account, quota, or checkout changes.'
}

canonical_repo_url() {
  local value=${1%/}
  value=${value%.git}
  case $value in
    git@github.com:*) value="https://github.com/${value#git@github.com:}" ;;
    ssh://git@github.com/*) value="https://github.com/${value#ssh://git@github.com/}" ;;
  esac
  printf '%s\n' "$value"
}

verify_checkout_identity() {
  local dir=$1 repo_url=$2 branch=$3 target_commit=${4:-} allow_other_revision=${5:-0}
  local remote_url active_branch upstream changes divergence ahead actual_commit
  [[ -d $dir && ! -L $dir && -d $dir/.git && -f $dir/go.mod ]] ||
    fail "$dir is not a supported StePanel Git checkout. Use --dir with a fresh directory."
  grep -Fq 'module github.com/cyberducttape/StePanel' "$dir/go.mod" ||
    fail "$dir does not declare the StePanel Go module; use --dir with a fresh directory."
  remote_url=$(git -C "$dir" remote get-url origin 2>/dev/null) ||
    fail "$dir has no origin remote; use --dir with a fresh directory."
  [[ $(canonical_repo_url "$remote_url") == "$(canonical_repo_url "$repo_url")" ]] ||
    fail "$dir points to a different Git repository ($remote_url); use --dir with a separate StePanel checkout."
  changes=$(git -C "$dir" status --porcelain --untracked-files=all) ||
    fail "Could not inspect changes in $dir."
  [[ -z $changes ]] ||
    fail "$dir contains tracked or untracked changes. Preserve them and rerun with --dir pointing to a separate clean checkout."
  if [[ -n $target_commit ]]; then
    if [[ $allow_other_revision == 1 ]]; then return 0; fi
    actual_commit=$(git -C "$dir" rev-parse --verify 'HEAD^{commit}' 2>/dev/null) ||
      fail "Could not identify the commit checked out in $dir."
    [[ $actual_commit == "$target_commit" ]] ||
      fail "$dir is not checked out at the selected tested commit ${target_commit:0:12}."
    return 0
  fi
  active_branch=$(git -C "$dir" symbolic-ref --quiet --short HEAD 2>/dev/null) ||
    fail "$dir is on a detached revision; use --dir with a fresh checkout of $branch."
  [[ $active_branch == "$branch" ]] ||
    fail "$dir is on branch $active_branch, but this install selected $branch; use --dir with a separate checkout."
  upstream=$(git -C "$dir" rev-parse --abbrev-ref --symbolic-full-name '@{upstream}' 2>/dev/null) ||
    fail "$dir's branch has no upstream; use --dir with a fresh checkout of $branch."
  [[ $upstream == "origin/$branch" ]] ||
    fail "$dir tracks $upstream instead of origin/$branch; use --dir with a separate checkout."
  divergence=$(git -C "$dir" rev-list --left-right --count HEAD..."$upstream" 2>/dev/null) ||
    fail "Could not compare $dir with $upstream; use --dir with a fresh checkout."
  read -r ahead _ <<<"$divergence"
  [[ $ahead == 0 ]] ||
    fail "$dir contains $ahead local commit(s) not in $upstream. Preserve them and use --dir with a separate clean checkout."
}

# Packages the source bootstrap and host preflight check for. Installing them
# up front turns the most common preflight blockers into nothing to do.
install_packages() {
  local family=$1 runner=${2:-} channel=${3:-} package_list gh_key_tmp gh_repo_tmp gh_repo_contents gh_existing need_gh=0
  local -a packages base_packages
  package_list=$(bootstrap_package_names "$family" "$channel")
  read -r -a packages <<<"$package_list"
  base_packages=()
  local package
  for package in "${packages[@]}"; do
    [[ $package == gh ]] || base_packages+=("$package")
  done
  local -a required=(git curl tar sha256sum python3 flock ss sudo)
  [[ " ${passthrough[*]:-} " == *' --staging-only '* ]] || required+=(rclone)
  if [[ $channel == edge ]] && ! { command -v gh >/dev/null 2>&1 && gh attestation verify --help >/dev/null 2>&1; }; then
    need_gh=1
  fi
  if need_commands "${required[@]}" && (( ! need_gh )); then
    step 'Required packages are already installed'
    return 0
  fi
  step "Installing required packages: ${packages[*]}"
  local -a run=()
  [[ -z $runner ]] || run=("$runner")
  if [[ $family == apt ]]; then
    apt_update() {
      local attempt
      for attempt in 1 2 3 4; do
        if "${run[@]}" env DEBIAN_FRONTEND=noninteractive apt-get \
          -o APT::Update::Error-Mode=any -o Acquire::Retries=3 -q update </dev/null; then
          return 0
        fi
        (( attempt < 4 )) || break
        step "APT repository metadata was incomplete; retrying update (attempt $((attempt + 1)) of 4)"
        sleep $((attempt * 5))
      done
      fail 'APT could not refresh every configured repository index after four attempts. Check repository URLs, proxy settings and system time, then rerun the installer.'
    }
    if (( need_gh )); then
      apt_update
      "${run[@]}" env DEBIAN_FRONTEND=noninteractive apt-get -q install -y "${base_packages[@]}" </dev/null
    fi
    if (( need_gh )); then
      # Use GitHub CLI's signed package repository; the keyring itself is
      # pinned to the published SHA-256 so HTTPS alone is not the trust root.
      gh_key_tmp=$(mktemp "${TMPDIR:-/tmp}/stepanel-gh-key.XXXXXX")
      trap 'rm -f -- "$gh_key_tmp"' RETURN
      curl --fail --silent --show-error --location --proto '=https' --tlsv1.2 --max-time 30 \
        -o "$gh_key_tmp" https://cli.github.com/packages/githubcli-archive-keyring.gpg ||
        fail 'Could not download the GitHub CLI signing key needed to verify Edge binary provenance.'
      echo '6084d5d7bd8e288441e0e94fc6275570895da18e6751f70f057485dc2d1a811b  '"$gh_key_tmp" | sha256sum --check --status ||
        fail 'The GitHub CLI signing key did not match its published SHA-256.'
      gh_repo_tmp=$(mktemp "${TMPDIR:-/tmp}/stepanel-gh-repo.XXXXXX")
      printf 'deb [arch=%s signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main\n' \
        "$(dpkg --print-architecture)" > "$gh_repo_tmp"
      gh_repo_contents=$(<"$gh_repo_tmp")
      "${run[@]}" install -d -m 0755 /etc/apt/keyrings /etc/apt/sources.list.d
      if "${run[@]}" test -e /etc/apt/keyrings/githubcli-archive-keyring.gpg; then
        gh_existing=$("${run[@]}" sha256sum -- /etc/apt/keyrings/githubcli-archive-keyring.gpg | awk '{print $1}')
        [[ $gh_existing == 6084d5d7bd8e288441e0e94fc6275570895da18e6751f70f057485dc2d1a811b ]] ||
          fail 'An existing GitHub CLI signing keyring differs from the pinned key; it was left unchanged.'
      else
        "${run[@]}" install -m 0644 "$gh_key_tmp" /etc/apt/keyrings/githubcli-archive-keyring.gpg
      fi
      if "${run[@]}" test -e /etc/apt/sources.list.d/github-cli.list; then
        gh_existing=$("${run[@]}" cat /etc/apt/sources.list.d/github-cli.list)
        [[ $gh_existing == "$gh_repo_contents" ]] || fail 'An existing GitHub CLI package source differs from the expected signed source; it was left unchanged.'
      else
        "${run[@]}" install -m 0644 "$gh_repo_tmp" /etc/apt/sources.list.d/github-cli.list
      fi
      rm -f -- "$gh_repo_tmp" "$gh_key_tmp"
      trap - RETURN
    fi
    apt_update
    "${run[@]}" env DEBIAN_FRONTEND=noninteractive apt-get -q install -y "${packages[@]}" </dev/null
  else
    if (( need_gh )); then
      "${run[@]}" dnf -q install -y "${base_packages[@]}" </dev/null
      gh_repo_tmp=$(mktemp "${TMPDIR:-/tmp}/stepanel-gh-repo.XXXXXX")
      curl --fail --silent --show-error --location --proto '=https' --tlsv1.2 --max-time 30 \
        -o "$gh_repo_tmp" https://cli.github.com/packages/rpm/gh-cli.repo ||
        fail 'Could not download the GitHub CLI repository configuration needed to verify Edge binary provenance.'
      if "${run[@]}" test -e /etc/yum.repos.d/gh-cli.repo; then
        gh_existing=$("${run[@]}" cat /etc/yum.repos.d/gh-cli.repo)
        [[ $gh_existing == "$(<"$gh_repo_tmp")" ]] || fail 'An existing GitHub CLI package source differs from the expected official source; it was left unchanged.'
      else
        "${run[@]}" install -D -m 0644 "$gh_repo_tmp" /etc/yum.repos.d/gh-cli.repo
      fi
      rm -f -- "$gh_repo_tmp"
    fi
    "${run[@]}" dnf -q install -y "${packages[@]}" </dev/null
  fi
}

# Clone the selected checkout, or fast-forward only when repository, branch,
# upstream, and the full tracked/untracked worktree match the requested source.
fetch_checkout() {
  local repo_url=$1 branch=$2 dir=$3 target_commit=${4:-}
  if [[ -e $dir || -L $dir ]]; then
    if [[ -n $target_commit ]]; then
      verify_checkout_identity "$dir" "$repo_url" "$branch" "$target_commit" 1
      step "Checking out tested Edge commit ${target_commit:0:12} in $dir"
      checkout_edge_revision "$dir" "$branch" "$target_commit"
      verify_checkout_identity "$dir" "$repo_url" "$branch" "$target_commit"
    else
      verify_checkout_identity "$dir" "$repo_url" "$branch"
      step "Updating the verified $branch checkout in $dir"
      git -C "$dir" pull --ff-only --quiet origin "$branch" ||
        fail "Could not fast-forward $dir. Resolve it with git, or pass --dir with a fresh location."
      verify_checkout_identity "$dir" "$repo_url" "$branch"
    fi
    return 0
  fi
  step "Downloading StePanel into $dir"
  if [[ -n $target_commit ]]; then
    git clone --quiet --depth 100 --single-branch --branch "$branch" "$repo_url" "$dir"
    verify_checkout_identity "$dir" "$repo_url" "$branch" "$target_commit" 1
    checkout_edge_revision "$dir" "$branch" "$target_commit"
    verify_checkout_identity "$dir" "$repo_url" "$branch" "$target_commit"
  else
    git clone --quiet --depth 1 --single-branch --branch "$branch" "$repo_url" "$dir"
    verify_checkout_identity "$dir" "$repo_url" "$branch"
  fi
}

checkout_edge_revision() {
  local dir=$1 branch=$2 commit=$3 attempt
  git -C "$dir" fetch --quiet --depth=100 origin "+refs/heads/$branch:refs/remotes/origin/$branch" ||
    fail "Could not fetch the source history for tested Edge commit ${commit:0:12}."
  for ((attempt = 0; attempt < 20; attempt++)); do
    if git -C "$dir" cat-file -e "$commit^{commit}" 2>/dev/null; then break; fi
    git -C "$dir" fetch --quiet --deepen=100 origin "+refs/heads/$branch:refs/remotes/origin/$branch" ||
      fail "Could not retrieve tested Edge commit ${commit:0:12}."
  done
  if ! git -C "$dir" cat-file -e "$commit^{commit}" 2>/dev/null &&
    [[ $(git -C "$dir" rev-parse --is-shallow-repository 2>/dev/null) == true ]]; then
    git -C "$dir" fetch --quiet --unshallow origin "+refs/heads/$branch:refs/remotes/origin/$branch" ||
      fail "Could not retrieve full source history for tested Edge commit ${commit:0:12}."
  fi
  git -C "$dir" cat-file -e "$commit^{commit}" 2>/dev/null ||
    fail "Tested Edge commit ${commit:0:12} is no longer available from origin/$branch."
  git -C "$dir" merge-base --is-ancestor "$commit" "origin/$branch" ||
    fail "Tested Edge commit ${commit:0:12} is not part of origin/$branch."
  git -C "$dir" checkout --quiet --detach "$commit" ||
    fail "Could not check out tested Edge commit ${commit:0:12}."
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
# Test sudo as the target identity, so both effective sudoers authorization
# and authentication/PAM/account state are exercised. sudo -v prompts on the
# controlling terminal when this account needs its password; NOPASSWD rules
# pass without prompting.
sudo_account_usable() {
  local user=$1
  runuser -u "$user" -- sudo -v || return 1
  [[ $(runuser -u "$user" -- sudo -n /usr/bin/id -u 2>/dev/null) == 0 ]]
}

root_handoff() {
  local family=$1 repo_url=$2 branch=$3 admin_user=$4 dir=$5 dir_set=$6 channel=$7 edge_commit=$8
  local original_ssh_user=${STEPANEL_ORIGINAL_SSH_USER:-${SUDO_USER:-EXISTING_SSH_USER}}
  local original_ssh_connection=${STEPANEL_ORIGINAL_SSH_CONNECTION:-${SSH_CONNECTION:-}}
  shift 8
  local -a passthrough=("$@")
  local dry_run=0 build_from_source=0 require_prebuilt=0
  [[ " ${passthrough[*]} " != *' --dry-run '* ]] || dry_run=1
  [[ $channel != source ]] || build_from_source=1
  [[ $channel != edge ]] || require_prebuilt=1
  [[ $admin_user =~ ^[a-z_][a-z0-9_-]{0,30}$ ]] || fail 'STEPANEL_BOOTSTRAP_USER must be a simple Linux username.'
  if [[ $dir_set == 0 ]]; then
    local planned_home
    planned_home=$(getent passwd "$admin_user" | cut -d: -f6 || true)
    [[ -n $planned_home ]] || planned_home="/home/$admin_user"
    dir="$planned_home/StePanel"
  fi
  show_bootstrap_plan "$family" "$branch" "$dir" "$dry_run" 1 "$repo_url" "$channel" "$edge_commit"
  confirm_bootstrap_plan
  if (( dry_run )); then
    command -v git >/dev/null 2>&1 || fail "--dry-run does not install packages. Install Git first (for example: apt-get install -y git), then retry."
    note '--dry-run will not install packages or create a sudo account.'
  else
    install_packages "$family" '' "$channel"
  fi
  command -v runuser >/dev/null 2>&1 || fail 'runuser (util-linux) is required to continue as the new account.'

  if getent passwd "$admin_user" >/dev/null; then
    step "Checking sudo access for $admin_user"
    note "Enter this account's password if sudo asks for it; the installer will not change the password or sudoers rules."
    if ! sudo_account_usable "$admin_user"; then
      fail "The existing account $admin_user did not pass an authenticated sudo check. Grant it sudo authorization and confirm its account/PAM policy, then rerun; no password or sudoers change was made."
    fi
    step "Using the verified sudo account $admin_user"
  else
    (( dry_run == 0 )) || fail "--dry-run needs an existing sudo account. No account was created; rerun as that account or use a normal installation to bootstrap one."
    step "Creating the sudo account $admin_user (StePanel is built and installed from a normal account, not root)"
    if [[ $channel == edge && -z $edge_commit ]]; then
      edge_commit=$(resolve_edge_commit "$repo_url" "${STEPANEL_GET_ARCH:-$(uname -m)}") ||
        fail 'Could not resolve a tested Edge binary publication. No source build was started.'
    fi
    local bootstrap_dir
    bootstrap_dir=$(mktemp -d)
    # The downloaded bootstrap checkout can be large. Remove it if cloning or
    # account creation fails as well as after a successful bootstrap.
    trap 'rm -rf -- "$bootstrap_dir"' EXIT
    if [[ -n $edge_commit ]]; then
      git clone --quiet --depth 100 --single-branch --branch "$branch" "$repo_url" "$bootstrap_dir/StePanel"
      checkout_edge_revision "$bootstrap_dir/StePanel" "$branch" "$edge_commit"
    else
      git clone --quiet --depth 1 --single-branch --branch "$branch" "$repo_url" "$bootstrap_dir/StePanel"
    fi
    STEPANEL_BOOTSTRAP_USER=$admin_user bash "$bootstrap_dir/StePanel/scripts/bootstrap-root-user.sh" <"$tty"
    rm -rf -- "$bootstrap_dir"
    trap - EXIT
    sudo_account_usable "$admin_user" || fail "$admin_user could not authenticate and run a privileged command through sudo. Check sudoers and account/PAM restrictions."
  fi

  # For an existing account, prove sudo authorization and authentication
  # before resolving release metadata or fetching/building application code.
  if [[ $channel == edge && -z $edge_commit ]]; then
    edge_commit=$(resolve_edge_commit "$repo_url" "${STEPANEL_GET_ARCH:-$(uname -m)}") ||
      fail 'Could not resolve a tested Edge binary publication. No source build was started.'
  fi

  local home
  home=$(getent passwd "$admin_user" | cut -d: -f6)
  [[ -n $home && -d $home ]] || fail "Could not find the home directory of $admin_user."
  [[ $dir_set == 1 ]] || dir="$home/StePanel"
  local quoted_args='' arg
  local -a go_environment=(GOTOOLCHAIN=local)
  [[ -n ${GOCACHE:-} ]] && go_environment+=("GOCACHE=$GOCACHE")
  [[ -n ${GOPATH:-} ]] && go_environment+=("GOPATH=$GOPATH")
  [[ -n ${GOMODCACHE:-} ]] && go_environment+=("GOMODCACHE=$GOMODCACHE")
  [[ -n ${GOTMPDIR:-} ]] && go_environment+=("GOTMPDIR=$GOTMPDIR")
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
  exec runuser -u "$admin_user" -- env HOME="$home" TMPDIR="${TMPDIR:-/tmp}" XDG_CACHE_HOME="${XDG_CACHE_HOME:-$home/.cache}" "${go_environment[@]}" USER="$admin_user" LOGNAME="$admin_user" STEPANEL_ORIGINAL_SSH_USER="$original_ssh_user" STEPANEL_ORIGINAL_SSH_CONNECTION="$original_ssh_connection" STEPANEL_BUILD_FROM_SOURCE="$build_from_source" STEPANEL_REQUIRE_PREBUILT="$require_prebuilt" STEPANEL_PREBUILT_BASE_URL="${STEPANEL_PREBUILT_BASE_URL:-}" bash -c "set -Eeuo pipefail
$(declare -f step note fail need_commands canonical_repo_url verify_checkout_identity checkout_edge_revision fetch_checkout offer_quotas)
fetch_checkout $(printf '%q' "$repo_url") $(printf '%q' "$branch") $(printf '%q' "$dir") $(printf '%q' "$edge_commit")
cd $(printf '%q' "$dir")
offer_quotas $dry_run
step 'Starting the guided installer'
note 'It checks this host first, shows every change it plans, and asks before making any.'
exec ./scripts/install-guided.sh$quoted_args" <"$tty"
}

main "$@"
