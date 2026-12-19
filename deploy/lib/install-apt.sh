#!/usr/bin/env bash

# install_apt_packages PACKAGE... retries only transient dpkg frontend-lock
# failures. unattended-upgrades can acquire this lock immediately after boot,
# including after recovery from an interrupted StePanel upgrade.
install_apt_packages() {
  local output status attempt
  output=$(mktemp "${TMPDIR:-/tmp}/stepanel-apt-install.XXXXXX") || {
    echo 'Could not create an APT diagnostic file.' >&2
    return 1
  }
  for attempt in {1..20}; do
    if apt-get -o DPkg::Lock::Timeout=5 install -y "$@" >"$output" 2>&1; then
      cat -- "$output"
      rm -f -- "$output"
      return 0
    else
      status=$?
    fi
    cat -- "$output" >&2 || true
    if ! grep -Eq 'Could not get lock /(var/lib/dpkg/lock-frontend|var/lib/apt/lists/lock)|Unable to acquire the dpkg frontend lock' "$output"; then
      rm -f -- "$output"
      return "$status"
    fi
    if (( attempt == 20 )); then
      echo 'APT remained locked by another package transaction after 20 attempts; wait for it to finish, then rerun the installer.' >&2
      rm -f -- "$output"
      return "$status"
    fi
    echo "APT is locked by another package transaction; retrying in 10 seconds (attempt $((attempt + 1)) of 20)." >&2
    sleep 10
  done
}
