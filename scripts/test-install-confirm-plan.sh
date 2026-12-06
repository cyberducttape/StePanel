#!/usr/bin/env bash
# Contract: a saved-settings install started with --confirm-plan (as the guided
# wrapper does) asks before changing the host, and declining changes nothing.
set -Eeuo pipefail
ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
installer="$ROOT_DIR/install.sh"
fail() { echo "install confirm-plan contract: $*" >&2; exit 1; }

grep -Fq -- '--confirm-plan) CONFIRM_PLAN=1 ;;' "$installer" || fail 'install.sh does not accept --confirm-plan'
grep -Fq 'if (( GUIDED || CONFIRM_PLAN )); then CONFIRM_HOST_CHANGES=1; fi' "$installer" ||
  fail '--confirm-plan does not enable the host-change confirmation'

prompt=$(grep -n 'read -r -p "Install StePanel with the changes above?' "$installer" | cut -d: -f1)
[[ -n $prompt ]] || fail 'final confirmation prompt not found'
gate=$(awk -v p="$prompt" 'NR < p && /^if \(\( CONFIRM_HOST_CHANGES == 1 \)\); then$/ { line = NR } END { print line }' "$installer")
[[ -n $gate && $gate -eq $((prompt - 2)) ]] || fail 'final confirmation is not gated by CONFIRM_HOST_CHANGES'
grep -Fq 'TAKE_OVER_HOST == 0 && CONFIRM_HOST_CHANGES == 1 && DRY_RUN == 0' "$installer" ||
  fail 'the web-server takeover question is not asked for --confirm-plan'

# Declining must happen before promotion of the settings, the journal, and any
# package, service, account or filesystem change.
mutation=$(awk -v p="$prompt" 'NR < p && $0 !~ /^[[:space:]]*(echo|printf|#)/ && /(apt-get|dnf) (install|update|makecache)|systemctl (start|stop|enable|disable|restart|reload|daemon-reload)|useradd|groupadd|secure_install_settings_file "|install_journal_begin|install -d |mkdir -p|chown |chmod |mv -f/ { print NR": "$0 }' "$installer")
[[ -z $mutation ]] || fail "host change before the final confirmation: $mutation"
promote=$(grep -n '^  secure_install_settings_file "$CONFIG_FILE" "$CONFIG_SNAPSHOT"' "$installer" | cut -d: -f1)
[[ -n $promote && $promote -gt $prompt ]] || fail 'settings are promoted before the final confirmation'

# The decline path exits successfully without reaching any of them.
decline=$(awk -v p="$prompt" 'NR > p && NR < p + 14' "$installer")
grep -Fq 'Installation cancelled: no packages, services or configuration were changed' <<<"$decline" || fail 'decline message missing'
grep -Fq 'exit 0' <<<"$decline" || fail 'declining does not stop the installer'

# The guided wrapper asks the native installer to confirm the plan.
guided="$ROOT_DIR/scripts/install-guided.sh"
[[ $(grep -c 'install.sh .*--confirm-plan' "$guided") -eq 3 ]] || fail 'guided wrapper does not request --confirm-plan for every final install'

echo 'install confirm-plan contract passed'
