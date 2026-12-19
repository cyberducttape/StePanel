#!/usr/bin/env bash
set -Eeuo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=../deploy/lib/apt-update.sh
. "$script_dir/../deploy/lib/apt-update.sh"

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
# shellcheck disable=SC1091
. /etc/os-release
case ${ID:-} in
  ubuntu|debian|linuxmint)
    stepanel_apt_update -- || exit 1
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
account_created=0
if ! getent passwd "$username" >/dev/null; then
  useradd --create-home --shell /bin/bash "$username"
  account_created=1
fi

# A root bootstrap can be interrupted after useradd but before passwd. On a
# retry, do not mistake that half-created account for a login-ready operator.
# Also repair an existing locked or passwordless bootstrap account so the
# guided installer can authenticate its sudo prompts.
# passwd -S reports a usable password as P (Debian family) or PS (RHEL family).
password_status=$(passwd -S "$username" 2>/dev/null | awk 'NR == 1 { print $2 }') || password_status=
if [[ $account_created == 1 ]]; then
  echo "Set a password for $username. Use the VPS provider's console; this does not enable root SSH or password SSH login."
  passwd "$username"
elif [[ $password_status != P && $password_status != PS ]]; then
  # The account already existed: its password belongs to its owner, so ask
  # before replacing it rather than resetting it as part of the bootstrap.
  echo "The existing account $username has a locked or empty password, so it cannot pass sudo."
  read -r -p "Set a new password for $username now? This replaces its current login password. [y/N]: " reset_answer || reset_answer=
  if [[ ${reset_answer,,} != y && ${reset_answer,,} != yes ]]; then
    echo "The password of $username was not changed. Set it with: passwd $username, or choose another account with STEPANEL_BOOTSTRAP_USER, then rerun." >&2
    exit 1
  fi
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
