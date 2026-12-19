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
if [[ ${FAIL_SYNC:-0} != 0 ]]; then
  for argument in "$@"; do
    [[ $argument != "$FAIL_SYNC_TARGET" ]] || exit 97
  done
fi
exec /usr/bin/sync "$@"
EOF
chmod 0700 "$failbin/sync"
cat > "$failbin/chmod" <<'EOF'
#!/usr/bin/env bash
[[ ${FAIL_CHMOD:-0} == 0 ]] || exit 97
exec /usr/bin/chmod "$@"
EOF
chmod 0700 "$failbin/chmod"
if PATH="$failbin:$PATH" FAIL_SYNC=1 FAIL_SYNC_TARGET="$directory" install_journal_sync_directory "$directory" 2>/dev/null; then
  echo 'installer journal directory sync failure was ignored' >&2
  exit 1
fi

journal="$directory/attempt.tsv"
: > "$journal"
JOURNAL_FILE=$journal

if JOURNAL_FILE=/dev/full install_journal_record configuration started reversible test 2>/dev/null; then
  echo 'installer journal append failure was ignored inside a conditional call' >&2
  exit 1
fi

if PATH="$failbin:$PATH" FAIL_CHMOD=1 install_journal_record configuration started reversible test 2>/dev/null; then
  echo 'installer journal permission failure was ignored inside a conditional call' >&2
  exit 1
fi

if PATH="$failbin:$PATH" FAIL_SYNC=1 FAIL_SYNC_TARGET="$journal" install_journal_record configuration started reversible test 2>/dev/null; then
  echo 'installer journal file sync failure was ignored inside a conditional call' >&2
  exit 1
fi

if PATH="$failbin:$PATH" install_journal_record configuration started reversible $'detail\twith\ncontrols'; then
  :
else
  echo 'installer journal record failed without an injected failure' >&2
  exit 1
fi
grep -Fq $'\tconfiguration\tstarted\treversible\tdetail with controls' "$journal" || {
  echo 'installer journal record was not sanitized and persisted' >&2
  exit 1
}
[[ $(stat -c '%a' -- "$journal") == 600 ]] || {
  echo 'installer journal record did not restore private permissions' >&2
  exit 1
}

echo 'installer journal append and directory/file sync fail closed even in conditional calls'
