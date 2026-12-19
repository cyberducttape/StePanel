#!/usr/bin/env bash
set -Eeuo pipefail

# Classifies what an earlier installation attempt left behind, using real
# journal files in a temporary directory.
ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export STEPANEL_INSTALL_JOURNAL_DIR="$tmp/journal"
export STEPANEL_INSTALL_ENV_FILE="$tmp/ste-panel.env"
export STEPANEL_INSTALL_UNIT_FILE="$tmp/stepanel.service"
export STEPANEL_INSTALL_APP_BINARY="$tmp/opt/stepanel"
classify() { bash "$ROOT_DIR/deploy/lib/install-leftovers.sh"; }
expect() {
  local got
  got=$(classify)
  [[ $got == "$1" ]] || { echo "$2: got $got, want $1" >&2; exit 1; }
}

expect none 'clean host'
mkdir -m 0700 "$STEPANEL_INSTALL_JOURNAL_DIR"
expect ambiguous 'empty journal directory'
printf '2026-12-04T12:41:48Z\tinventory\tstarted\tretained\tos=ubuntu:24.04\n2026-12-04T12:41:49Z\tinventory\tpackage\tretained\tcaddy=not_installed\n2026-12-04T12:41:50Z\tpreflight\tcomplete\tretained\ttake_over_host=0\n' > "$STEPANEL_INSTALL_JOURNAL_DIR/a.tsv"
expect read-only 'inventory and preflight only'
printf '2026-12-04T12:41:51Z\tdependency_installation\tstarted\tmanual\tpackages\n' > "$STEPANEL_INSTALL_JOURNAL_DIR/b.tsv"
expect ambiguous 'a later attempt reached dependency installation'
rm "$STEPANEL_INSTALL_JOURNAL_DIR/b.tsv"
mkdir "$STEPANEL_INSTALL_JOURNAL_DIR/snapshot"
expect ambiguous 'unexpected non-journal entry'
rmdir "$STEPANEL_INSTALL_JOURNAL_DIR/snapshot"
ln -s "$STEPANEL_INSTALL_JOURNAL_DIR/a.tsv" "$STEPANEL_INSTALL_JOURNAL_DIR/link.tsv"
expect ambiguous 'symlinked journal'
rm "$STEPANEL_INSTALL_JOURNAL_DIR/link.tsv"
touch "$STEPANEL_INSTALL_UNIT_FILE"
expect ambiguous 'service unit without environment file'
rm "$STEPANEL_INSTALL_UNIT_FILE"
touch "$STEPANEL_INSTALL_ENV_FILE"
expect none 'existing installation is handled as an upgrade'
printf '2026-12-04T12:42:00Z\tdependency_installation\tstarted\tmanual\tpackages\n' > "$STEPANEL_INSTALL_JOURNAL_DIR/c.tsv"
expect ambiguous 'environment file does not hide an interrupted mutation'
printf '2026-12-04T12:42:00Z\tinventory\tstarted\tretained\tos=ubuntu:24.04\n2026-12-04T12:42:01Z\tpreflight\tcomplete\tretained\tread-only\n' > "$STEPANEL_INSTALL_JOURNAL_DIR/d.tsv"
expect ambiguous 'a later read-only journal does not hide an interrupted mutation'
printf '2026-12-04T12:42:01Z\tcommit\tcomplete\tretained\tinstallation committed\n' >> "$STEPANEL_INSTALL_JOURNAL_DIR/c.tsv"
expect none 'a later completed mutation resolves the interruption'
rm "$STEPANEL_INSTALL_JOURNAL_DIR/d.tsv"
rm "$STEPANEL_INSTALL_ENV_FILE"
printf '2026-12-04T12:42:02Z\trecovery\tacknowledged\tmanual\toperator reviewed host recovery\n' >> "$STEPANEL_INSTALL_JOURNAL_DIR/c.tsv"
expect recovered 'reviewed recovery can resume a fresh install'

echo 'installer leftover classification passed'
