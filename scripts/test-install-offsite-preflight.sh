#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-offsite-preflight.sh
. "$ROOT_DIR/deploy/lib/install-offsite-preflight.sh"

tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
calls="$tmp/rclone.calls"
cat > "$tmp/rclone" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
printf '%s\n' "$*" >> "$RCLONE_TEST_CALLS"
SH
chmod 0755 "$tmp/rclone"

result=$(RCLONE_TEST_CALLS="$calls" install_preflight_offsite "$tmp/rclone")
[[ $result == *'rclone is installed'* && $result == *'administrator account'* ]]
[[ ! -e $calls ]] || {
  echo 'host preflight inspected rclone configuration as root' >&2
  exit 1
}

if missing=$(install_preflight_offsite "$tmp/missing-rclone" 2>&1); then
  echo 'rclone preflight accepted a missing executable' >&2
  exit 1
fi
[[ $missing == *'rclone is not installed'* && $missing == *'setup wizard can configure'* ]]

echo 'installer offsite preflight contract passed'
