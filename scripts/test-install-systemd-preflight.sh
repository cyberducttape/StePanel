#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-systemd-preflight.sh
. "$ROOT_DIR/deploy/lib/install-systemd-preflight.sh"
systemd_check_line=$(grep -n 'install_preflight_systemd); then' "$ROOT_DIR/install.sh" | sed -n '1p' | cut -d: -f1)
guided_setup_line=$(grep -n 'stepanel" setup --output' "$ROOT_DIR/install.sh" | head -n1 | cut -d: -f1)
package_mutation_line=$(grep -n 'install_apt_packages php php-cli php-fpm' "$ROOT_DIR/install.sh" | cut -d: -f1)
(( systemd_check_line < guided_setup_line && systemd_check_line < package_mutation_line ))
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/systemd"
cat > "$tmp/bin/systemctl" <<'EOF'
#!/bin/sh
exit 0
EOF
chmod 0700 "$tmp/bin/systemctl"
cat > "$tmp/bin/systemd-run" <<'EOF'
#!/bin/sh
printf '%s\n' "$@" > "$SYSTEMD_RUN_ARGS"
if [ "${SYSTEMD_RUN_STATUS:-0}" != 0 ]; then
  printf '%s\n' "${SYSTEMD_RUN_ERROR:-systemd infrastructure failure}" >&2
fi
exit "${SYSTEMD_RUN_STATUS:-0}"
EOF
chmod 0700 "$tmp/bin/systemd-run"
cat > "$tmp/bin/unshare" <<'EOF'
#!/bin/sh
exit 0
EOF
chmod 0700 "$tmp/bin/unshare"
cat > "$tmp/bin/timeout" <<'EOF'
#!/bin/sh
if [ "${TIMEOUT_STATUS:-0}" != 0 ]; then
  printf '%s\n' 'namespace command exceeded the test deadline' >&2
  exit "$TIMEOUT_STATUS"
fi
exec /usr/bin/timeout "$@"
EOF
chmod 0700 "$tmp/bin/timeout"

PATH="$tmp/bin:$PATH"
export PATH
[[ $(install_preflight_systemd "$tmp/systemd" systemctl) == 'systemd manager detected' ]]
if message=$(install_preflight_systemd "$tmp/missing" 2>&1); then
  echo 'missing systemd runtime directory was accepted' >&2
  exit 1
fi
grep -Fq 'use `bash scripts/evaluate-local.sh` for a local UI-only demo' <<<"$message"

if message=$(install_preflight_systemd "$tmp/systemd" missing-stepanel-systemctl 2>&1); then
  echo 'missing systemctl was accepted' >&2
  exit 1
fi
grep -Fq 'systemctl is missing' <<<"$message"
grep -Fq 'use `bash scripts/evaluate-local.sh` for a local UI-only demo' <<<"$message"

export SYSTEMD_RUN_ARGS="$tmp/systemd-run.args"
[[ $(install_preflight_mount_namespace "$tmp/bin/systemd-run" "$tmp/bin/unshare") == \
  'private mount namespace creation passed the early systemd policy check; the broker self-test will verify its full sandbox before accepting operations' ]]
grep -Fxq -- '--property=RestrictNamespaces=mnt' "$SYSTEMD_RUN_ARGS"
grep -Fxq -- '--mount' "$SYSTEMD_RUN_ARGS"
grep -Fxq -- '--propagation' "$SYSTEMD_RUN_ARGS"
grep -Fxq -- 'private' "$SYSTEMD_RUN_ARGS"
grep -Fxq -- 'true' "$SYSTEMD_RUN_ARGS"

if message=$(SYSTEMD_RUN_STATUS=1 SYSTEMD_RUN_ERROR='Failed to connect to bus' install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted a denied systemd mount namespace' >&2
  exit 1
fi
grep -Fq 'Failed to connect to bus' <<<"$message"
grep -Fq 'systemd, D-Bus, unit-policy, or execution failure' <<<"$message"
grep -Fq 'journalctl -u stepanel-mount-namespace-check-' <<<"$message"

if message=$(SYSTEMD_RUN_STATUS=1 SYSTEMD_RUN_ERROR='Failed to connect to bus: Permission denied' install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted an inaccessible systemd bus' >&2
  exit 1
fi
grep -Fq 'Failed to connect to bus: Permission denied' <<<"$message"
grep -Fq 'systemd, D-Bus, unit-policy, or execution failure' <<<"$message"
! grep -Fq 'Ask the VPS provider to enable mount namespaces' <<<"$message"

if message=$(SYSTEMD_RUN_STATUS=1 SYSTEMD_RUN_ERROR='unshare: Operation not permitted' install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted a denied systemd mount namespace' >&2
  exit 1
fi
grep -Fq 'Operation not permitted' <<<"$message"
grep -Fq 'Ask the VPS provider to enable mount namespaces and CAP_SYS_ADMIN' <<<"$message"

if message=$(SYSTEMD_RUN_STATUS=1 SYSTEMD_RUN_ERROR='unshare: Permission denied' install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted an unshare permission denial' >&2
  exit 1
fi
grep -Fq 'unshare: Permission denied' <<<"$message"
grep -Fq 'Ask the VPS provider to enable mount namespaces and CAP_SYS_ADMIN' <<<"$message"

if message=$(SYSTEMD_RUN_STATUS=1 SYSTEMD_RUN_ERROR='Failed to start transient unit: Operation not permitted' install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted a transient-unit infrastructure failure' >&2
  exit 1
fi
grep -Fq 'Failed to start transient unit: Operation not permitted' <<<"$message"
grep -Fq 'systemd, D-Bus, unit-policy, or execution failure' <<<"$message"
! grep -Fq 'Ask the VPS provider to enable mount namespaces' <<<"$message"

if message=$(TIMEOUT_STATUS=124 install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" "$tmp/bin/timeout" 2>&1); then
  echo 'namespace check accepted an expired execution deadline' >&2
  exit 1
fi
grep -Fq 'timed out after 30 seconds' <<<"$message"
grep -Fq 'namespace command exceeded the test deadline' <<<"$message"

if message=$(install_preflight_mount_namespace "$tmp/bin/missing-systemd-run" \
    "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted missing systemd-run' >&2
  exit 1
fi
grep -Fq 'systemd-run to verify the broker namespace policy' <<<"$message"

if message=$(install_preflight_mount_namespace "$tmp/bin/systemd-run" \
    "$tmp/bin/missing-unshare" 2>&1); then
  echo 'namespace check accepted missing unshare' >&2
  exit 1
fi
grep -Fq 'unshare from util-linux' <<<"$message"

echo 'installer systemd preflight contract passed'
