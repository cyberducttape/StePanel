#!/usr/bin/env bash
# Classify what an earlier installation attempt left on this host.
#
# Sourced by install.sh and run (through sudo) by scripts/install-guided.sh:
#   bash deploy/lib/install-leftovers.sh   # prints none, read-only, or ambiguous
#
# read-only means installer journals exist but every record in them is from
# the inventory or preflight phases, which only inspect the host (see
# docs/INSTALLER_RECOVERY.md). Such an attempt stopped before any package,
# file, or service change, so a fresh installation can safely proceed.
# Anything else without /etc/ste-panel.env is ambiguous and needs review.

STEPANEL_INSTALL_JOURNAL_DIR=${STEPANEL_INSTALL_JOURNAL_DIR:-/var/lib/stepanel/install-journal}
STEPANEL_INSTALL_ENV_FILE=${STEPANEL_INSTALL_ENV_FILE:-/etc/ste-panel.env}
STEPANEL_INSTALL_UNIT_FILE=${STEPANEL_INSTALL_UNIT_FILE:-/etc/systemd/system/stepanel.service}
STEPANEL_INSTALL_APP_BINARY=${STEPANEL_INSTALL_APP_BINARY:-/opt/stepanel/stepanel}

# Succeeds when the journal directory holds at least one journal and every
# entry is a regular .tsv file whose records are all read-only phases.
stepanel_install_journals_read_only() {
  local dir=$STEPANEL_INSTALL_JOURNAL_DIR entry found=0
  [[ -d $dir && ! -L $dir ]] || return 1
  for entry in "$dir"/* "$dir"/.[!.]*; do
    [[ -e $entry || -L $entry ]] || continue
    [[ $entry == *.tsv && -f $entry && ! -L $entry ]] || return 1
    awk -F '\t' 'NF && $2 != "inventory" && $2 != "preflight" { mutated = 1 } END { exit mutated }' "$entry" || return 1
    found=1
  done
  (( found ))
}

stepanel_install_leftovers() {
  if [[ -f $STEPANEL_INSTALL_ENV_FILE ]]; then
    echo none
  elif [[ -e $STEPANEL_INSTALL_UNIT_FILE || -e $STEPANEL_INSTALL_APP_BINARY ]]; then
    echo ambiguous
  elif [[ ! -e $STEPANEL_INSTALL_JOURNAL_DIR && ! -L $STEPANEL_INSTALL_JOURNAL_DIR ]]; then
    echo none
  elif stepanel_install_journals_read_only; then
    echo read-only
  else
    echo ambiguous
  fi
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  stepanel_install_leftovers
fi
