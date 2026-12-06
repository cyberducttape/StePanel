#!/usr/bin/env bash
set -Eeuo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
. "$repo_root/deploy/lib/install-support-tier.sh"
. "$repo_root/deploy/lib/install-systemd-preflight.sh"
. "$repo_root/deploy/lib/install-offsite-preflight.sh"
. "$repo_root/deploy/lib/install-doctor.sh"
. "$repo_root/deploy/integrations/stepanel-quota-state.sh"
. "$repo_root/deploy/lib/install-quota-preflight.sh"

if ! install_doctor_require_root "$repo_root/scripts/install-host-preflight.sh"; then
  exit 1
fi

echo 'Checking host requirements before downloading the Go toolchain or building StePanel.'
INSTALL_DOCTOR_FAILURES=0
install_doctor_check \
  'Linux distribution detected and package manager available' \
  'Use a systemd Linux distribution supported by the installer; review docs/INSTALLATION.md#supported-operating-systems.' \
  install_guided_host_support || true
install_doctor_check \
  'Running systemd manager' \
  'Boot the host with systemd and confirm /run/systemd/system is available; native installation cannot safely configure services without systemd.' \
  install_preflight_systemd || true
install_doctor_check \
  'Python 3 for setup admission and configuration checks' \
  'Install python3 (Ubuntu/Debian: sudo apt-get install python3; RHEL/Fedora: sudo dnf install python3), then rerun the preflight.' \
  command -v python3 || true
install_doctor_check \
  'Socket inspection tool for protected web ports' \
  'Install iproute2 (Ubuntu/Debian: sudo apt-get install iproute2) or iproute (RHEL/Fedora: sudo dnf install iproute), then rerun the preflight.' \
  command -v ss || true
install_doctor_check \
  'Enforceable user quotas on hosting filesystems' \
  'Enable and verify user quotas on the filesystems containing /var/www and /home. See docs/INSTALLATION.md#prepare-filesystem-quotas; StePanel will not disable this requirement.' \
  install_preflight_user_quotas /var/www /home || true
if [[ ${STEPANEL_INSTALL_PROFILE:-production} == staging-only ]]; then
  echo 'STAGING ONLY: rclone and offsite backup readiness are intentionally deferred; user quotas remain mandatory.'
else
  install_doctor_check \
    'Offsite backup tooling' \
    'Install rclone (Ubuntu/Debian: sudo apt-get install rclone; RHEL/Fedora: sudo dnf install rclone). The setup wizard configures or reads your administrator account remote and verifies write/read/delete access.' \
    install_preflight_offsite || true
fi

install_doctor_finish "$repo_root"
