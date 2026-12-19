#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-journal.sh
. "$root/deploy/lib/install-journal.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
directory="$work/install-journal"
mkdir -m 0700 -- "$directory"

install_journal_sync_directory "$directory"

failbin="$work/failbin"
mkdir -m 0700 -- "$failbin"
cat > "$failbin/sync" <<'EOF'
#!/usr/bin/env bash
[[ ${FAIL_SYNC:-0} == 0 ]] || exit 97
exec /usr/bin/sync "$@"
EOF
chmod 0700 "$failbin/sync"
if PATH="$failbin:$PATH" FAIL_SYNC=1 install_journal_sync_directory "$directory" 2>/dev/null; then
  echo 'installer journal directory sync failure was ignored' >&2
  exit 1
fi

echo 'installer journal creation requires a durable directory sync'
