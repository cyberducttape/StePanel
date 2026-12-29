#!/usr/bin/env bash
set -Eeuo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
: > "$work/stepanel-control.db"
# Execute the actual admission gate with a busy-job response. It must clear
# its drain and exit before creating a mutating installer journal.
awk '/^# Refuse a busy upgrade/{copy=1} copy && /^INSTALL_JOURNAL_DIR=/{exit} copy{print}' "$root/install.sh" > "$work/gate"
cat > "$work/test" <<'SH'
set -Eeuo pipefail
DATA_DIR=$1
ROOT_DIR=$2
systemctl() {
  case "$*" in
    *LoadState*) printf 'loaded\n' ;;
    *ActiveState*) printf 'active\n' ;;
  esac
  return 0
}
upgrade_cli() {
  printf '%s\n' "$*" >> "$DATA_DIR/calls"
  if [[ $1 == upgrade-drain && $2 == begin ]]; then return 19; fi
}
. "$ROOT_DIR/deploy/lib/install-service-state.sh"
. "$DATA_DIR/gate"
echo mutation > "$DATA_DIR/mutated"
SH
status=0
bash "$work/test" "$work" "$root" || status=$?
[[ $status == 19 && ! -e $work/mutated ]] || { echo 'busy upgrade reached mutations' >&2; exit 1; }
[[ $(wc -l < "$work/calls") == 3 ]] || exit 1
grep -Fq 'upgrade-drain end ' "$work/calls"
# The gate must be above the first package mutation record.
gate=$(grep -n '^# Refuse a busy upgrade' "$root/install.sh" | cut -d: -f1)
mutation=$(grep -n '^install_journal_record dependency_installation started' "$root/install.sh" | cut -d: -f1)
(( gate < mutation ))
echo 'upgrade admission refuses busy work before mutation and clears its drain'
