#!/usr/bin/env bash

# Guided native setup requires the rclone executable. Do not inspect remotes
# here: this check runs as root, while the interactive setup wizard runs as
# the invoking administrator and uses that account's private rclone config.
# The wizard validates the selected config and probes the destination before
# collecting credentials; install.sh validates it again before host changes.
install_preflight_offsite() {
  local rclone_cmd=${1:-rclone}
  if ! command -v "$rclone_cmd" >/dev/null 2>&1; then
    printf '%s' 'rclone is not installed. Install it with sudo apt-get install -y rclone (or sudo dnf install -y rclone), then rerun setup. The setup wizard can configure a remote as your administrator account. For a local UI preview, use bash scripts/evaluate-local.sh.'
    return 1
  fi
  printf '%s' 'rclone is installed; the setup wizard will use your administrator account configuration and verify offsite access before setup continues.'
}
