#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
python3 - "$root/install.sh" "$root/deploy/lib/install-rollback.sh" <<'PY'
from pathlib import Path
import sys

installer = Path(sys.argv[1]).read_text()
rollback = Path(sys.argv[2]).read_text()

install_start = installer.index("# The installed executable and the Caddy service drop-in now describe the")
install_end = installer.index('  /usr/local/sbin/stepanel-vhostctl cache-sync', install_start)
install_block = installer[install_start:install_end]
install_steps = [
    'systemctl daemon-reload',
    'caddy_active_state=$(systemctl show caddy.service -p ActiveState --value)',
    'systemctl stop caddy.service',
    'migrate-legacy --defer-stopped',
    'systemctl restart caddy',
    'stepanel-caddy-vhostctl" verify-views',
]
positions = [install_block.find(step) for step in install_steps]
if any(position < 0 for position in positions) or positions != sorted(positions):
    raise SystemExit(
        "Caddy upgrade must reload systemd, stop the old runtime, migrate routes while stopped, "
        "restart the candidate, then verify live views"
    )

rollback_start = rollback.index('for (( index=${#TXN_TARGETS[@]}-1; index>=0; index-- ))')
rollback_end = rollback.index('if (( STEPANEL_SERVICES_STOPPED && ! INSTALL_TXN_PRESERVE ))', rollback_start)
rollback_block = rollback[rollback_start:rollback_end]
rollback_steps = [
    'TXN_TARGETS[$index]} == /usr/local/lib/stepanel/site-location.sh',
    'TXN_TARGETS[$index]} == /usr/local/lib/stepanel/caddy-legacy-permissions.sh',
    'migrate-legacy --defer-stopped',
    'stepanel-caddy-vhostctl" verify-views',
    'for index in "${CADDY_DEFERRED_HELPER_INDEXES[@]}"',
    'HOST_SERVICE_RESTORE_FAILURES+=(caddy-helper-library-restore)',
]
positions = [rollback_block.find(step) for step in rollback_steps]
if any(position < 0 for position in positions) or positions != sorted(positions):
    raise SystemExit(
        "Rollback must retain the trusted site-location resolver through Caddy route migration "
        "and live view verification"
    )

print("Caddy upgrade and rollback activation order preserves the running configuration contract")
PY

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
# shellcheck source=deploy/lib/install-rollback.sh
source "$root/deploy/lib/install-rollback.sh"

# A helper file absent before the failed upgrade must be removed cleanly.
TXN_TARGETS=("$work/previously-absent")
TXN_BACKUPS=("$work/unused-backup")
TXN_EXISTED=(0)
printf candidate >"${TXN_TARGETS[0]}"
restore_managed_target 0
[[ ! -e ${TXN_TARGETS[0]} ]]

# Existing helpers must be restored byte-for-byte from the transaction copy.
TXN_TARGETS=("$work/previously-present")
TXN_BACKUPS=("$work/original")
TXN_EXISTED=(1)
printf original >"${TXN_BACKUPS[0]}"
printf candidate >"${TXN_TARGETS[0]}"
restore_managed_target 0
[[ $(cat "${TXN_TARGETS[0]}") == original ]]

# A failed snapshot copy is surfaced and leaves the transaction available.
cp() { return 1; }
if restore_managed_target 0; then
  echo 'failed Caddy helper snapshot restore was reported successful' >&2
  exit 1
fi
unset -f cp
[[ -f ${TXN_BACKUPS[0]} ]]
