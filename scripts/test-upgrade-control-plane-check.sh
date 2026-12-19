#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lab/upgrade-control-plane-check.sh
. "$root/deploy/lab/upgrade-control-plane-check.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "interrupted control-plane check: $*" >&2; exit 1; }

validator="$work/validator"
cat > "$validator" <<'EOF'
#!/usr/bin/env bash
[[ $1 == restore-control-plane && $2 == "$EXPECTED_DATABASE" && $3 == --dry-run ]] || exit 97
[[ ${VALIDATOR_FAIL:-0} == 0 ]] || exit 42
printf '%s\n' "$1 $2 $3" >> "$VALIDATOR_LOG"
EOF
chmod 0700 "$validator"
export VALIDATOR_LOG="$work/validator.log"

# v0.6.0 has no control-plane database before migration. This state is
# recoverable only because the completed upgrade performs a mandatory check.
upgrade_verify_interrupted_control_plane "$work/not-created.db" 0 "$validator"
[[ ! -e $VALIDATOR_LOG ]] || fail 'validator ran for a database that did not exist'

database="$work/control.db"
export EXPECTED_DATABASE="$database"
printf 'SQLite fixture\n' > "$database"
upgrade_verify_interrupted_control_plane "$database" 0 "$validator"
upgrade_verify_interrupted_control_plane "$database" 1 "$validator"
[[ $(wc -l < "$VALIDATOR_LOG") == 2 ]] || fail 'existing database was not validated'

if upgrade_verify_interrupted_control_plane "$work/missing.db" 1 "$validator" 2>/dev/null; then
  fail 'a missing pre-upgrade database passed'
fi
ln -s -- "$database" "$work/linked.db"
if upgrade_verify_interrupted_control_plane "$work/linked.db" 1 "$validator" 2>/dev/null; then
  fail 'a symlinked database passed'
fi
if VALIDATOR_FAIL=1 upgrade_verify_interrupted_control_plane "$database" 1 "$validator"; then
  fail 'validator failure was ignored'
fi
echo 'interrupted upgrade checks only defer databases absent in the original release'
