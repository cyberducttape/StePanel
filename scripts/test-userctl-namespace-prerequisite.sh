#!/usr/bin/env bash
set -Eeuo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
# Run only the pre-mutation namespace gate, without requiring root or touching
# installed account databases. These assertions also run in restricted CI.
awk '/^account_enter_namespace\(\) \{/,/^\}/' "$root/deploy/integrations/stepanel-userctl" > "$work/gate"
printf '\naccount_enter_namespace\n' >> "$work/gate"
printf '#!/bin/sh\necho "Operation not permitted" >&2\nexit 1\n' > "$work/unshare"
chmod 755 "$work/unshare"
for scenario in missing denied; do
  test_path=$work
  [[ $scenario != missing ]] || test_path=$work/missing
  status=0
  PATH=$test_path /bin/bash "$work/gate" account-ensure example > "$work/output" 2>&1 || status=$?
  [[ $status == 78 ]] || { cat "$work/output" >&2; exit 1; }
  if [[ $scenario == missing ]]; then
    grep -Fq 'install it and retry' "$work/output"
  else
    grep -Fq 'No account changes were made' "$work/output"
    grep -Fq 'CAP_SYS_ADMIN' "$work/output"
  fi
done
# Remaining namespaces must continue to be disallowed by both unit policies.
for unit in deploy/stepanel-root-broker.service deploy/lab/stepanel-root-broker.service; do
  grep -Fxq 'RestrictNamespaces=mnt' "$root/$unit"
  grep -Fxq 'NoNewPrivileges=true' "$root/$unit"
  grep -Fxq 'ExecStartPre=/usr/local/sbin/stepanel-userctl --self-test-mounts' "$root/$unit"
done
echo 'account namespace prerequisite tests passed'
