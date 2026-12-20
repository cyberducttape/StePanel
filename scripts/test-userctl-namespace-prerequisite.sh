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
# The broker gate must exercise the mount operations account deletion relies
# on, under the loaded unit's full sandbox, rather than only testing that an
# unshare syscall succeeds in a transient unit with a reduced policy.
awk '/^account_mount_namespace_self_test\(\) \{/,/^\}/' \
  "$root/deploy/integrations/stepanel-userctl" > "$work/self-test"
grep -Fq 'mktemp -d /run/stepanel-mount-selftest.XXXXXX' "$work/self-test"
grep -Fq 'unshare --mount --propagation private -- bash -Eeuo pipefail -c' "$work/self-test"
grep -Fq 'mount --bind "$1/source" "$1/target"' "$work/self-test"
grep -Fq 'mountpoint -q "$1/target"' "$work/self-test"
grep -Fq 'umount "$1/target"' "$work/self-test"
grep -Fq '! mountpoint -q "$1/target"' "$work/self-test"
grep -Fq 'rm -rf -- "$work"' "$work/self-test"
echo 'account namespace prerequisite tests passed'
