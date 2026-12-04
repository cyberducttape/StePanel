#!/usr/bin/env bash
set -Eeuo pipefail

# Prepare the normal sudo account used by the guided source installer on a
# fresh VPS that initially exposes only its root console/login.
if (( EUID != 0 )); then
  echo 'Run this one-time account bootstrap as root.' >&2
  exit 1
fi
if [[ ! -r /etc/os-release ]]; then
  echo 'Cannot identify this Linux distribution; create a normal sudo user using its documented account tools.' >&2
  exit 1
fi
. /etc/os-release
case ${ID:-} in
  ubuntu|debian|linuxmint)
    apt-get -q update
    DEBIAN_FRONTEND=noninteractive apt-get -q install -y sudo git
    sudo_group=sudo
    ;;
  rhel|rocky|almalinux|fedora|centos)
    dnf -q install -y sudo git
    sudo_group=wheel
    ;;
  *)
    echo "Unsupported bootstrap distribution: ${ID:-unknown}. Install sudo and git, then create a normal sudo user with your distribution's tools." >&2
    exit 1
    ;;
esac

username=${STEPANEL_BOOTSTRAP_USER:-stepanel-admin}
if [[ ! $username =~ ^[a-z_][a-z0-9_-]{0,30}$ ]]; then
  echo 'STEPANEL_BOOTSTRAP_USER must be a simple Linux username.' >&2
  exit 64
fi
if ! getent passwd "$username" >/dev/null; then
  useradd --create-home --shell /bin/bash "$username"
  echo "Set a password for $username. Use the VPS provider's console; this does not enable root SSH or password SSH login."
  passwd "$username"
fi
getent group "$sudo_group" >/dev/null || groupadd "$sudo_group"
usermod -aG "$sudo_group" "$username"
if ! visudo -c >/dev/null; then
  echo 'Sudo configuration is invalid; repair it before continuing.' >&2
  exit 1
fi
printf '\nBootstrap complete. Connect as %s, clone the StePanel checkout into that user\x27s home, and run:\n' "$username"
printf '  bash scripts/install-guided.sh\n'
printf 'Do not run the guided build as root. Production installation still requires enforced quotas and verified offsite backup storage.\n'
