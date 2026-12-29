#!/usr/bin/env bash
set -Eeuo pipefail
ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-appctl-preflight.sh
. "$ROOT_DIR/deploy/lib/install-appctl-preflight.sh"

tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
pass() { printf 'ok: %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

helper="$tmp/current-appctl"
cat > "$helper" <<'SH'
#!/usr/bin/env bash
[[ $# == 1 && $1 == task-pending-list ]] || { echo 'invalid site' >&2; exit 1; }
printf 'customer-site\tnightly\n'
SH
chmod 0700 "$helper"
install_preflight_appctl_task_inventory "$helper" "$helper" || fail 'current site-less inventory contract was rejected'
pass 'current helper accepts site-less task inventory'

expected="$tmp/expected-appctl"
cp -- "$helper" "$expected"
cat > "$helper" <<'SH'
#!/usr/bin/env bash
echo 'invalid site' >&2
exit 1
SH
chmod 0700 "$helper"
if diagnostic=$(install_preflight_appctl_task_inventory "$helper" "$expected" 2>&1); then
  fail 'helper with different bytes passed candidate identity validation'
fi
grep -Fq 'does not match the installer candidate' <<< "$diagnostic" || fail 'candidate mismatch was not reported'
grep -Eq 'installed SHA-256 [[:xdigit:]]{64}; candidate SHA-256 [[:xdigit:]]{64}' <<< "$diagnostic" || fail 'candidate mismatch omitted usable digests'
! grep -Fq 'invalid site' <<< "$diagnostic" || fail 'mismatched helper was executed before candidate identity validation'
pass 'installed helper must match the candidate before it is executed'

cat > "$helper" <<'SH'
#!/usr/bin/env bash
printf 'customer-site\tnightly\n'
echo 'invalid site' >&2
exit 1
SH
chmod 0700 "$helper"
if diagnostic=$(install_preflight_appctl_task_inventory "$helper" 2>&1); then
  fail 'legacy helper passed the site-less inventory check'
fi
grep -Fq 'exit 1' <<< "$diagnostic" || fail 'legacy helper status was omitted'
grep -Fq 'invalid site' <<< "$diagnostic" || fail 'legacy helper diagnostic was omitted'
! grep -Fq 'customer-site' <<< "$diagnostic" || fail 'customer inventory output leaked into diagnostics'
pass 'legacy helper mismatch is reported without exposing inventory output'

cat > "$helper" <<'SH'
#!/usr/bin/env bash
echo 'Failed to connect to bus' >&2
exit 1
SH
chmod 0700 "$helper"
if diagnostic=$(install_preflight_appctl_task_inventory "$helper" 2>&1); then
  fail 'D-Bus failure passed the site-less inventory check'
fi
grep -Fq 'Failed to connect to bus' <<< "$diagnostic" || fail 'D-Bus failure detail was discarded'
pass 'systemd infrastructure errors remain actionable'

ln -s "$helper" "$tmp/unsafe-appctl"
if diagnostic=$(install_preflight_appctl_task_inventory "$tmp/unsafe-appctl" 2>&1); then
  fail 'symbolic-link helper passed the inventory check'
fi
grep -Fq 'missing or unsafe' <<< "$diagnostic" || fail 'unsafe helper was not identified'
pass 'symbolic-link helper paths fail closed'

copy_line=$(grep -nF 'install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-appctl" /usr/local/sbin/stepanel-appctl' "$ROOT_DIR/install.sh" | cut -d: -f1)
location_line=$(grep -nF 'install -m 0644 -o root -g root "$ROOT_DIR/deploy/integrations/stepanel-site-location.sh" /usr/local/lib/stepanel/site-location.sh' "$ROOT_DIR/install.sh" | cut -d: -f1)
preflight_line=$(grep -nF 'install_preflight_appctl_task_inventory \' "$ROOT_DIR/install.sh" | cut -d: -f1)
broker_start_line=$(grep -nF 'systemctl enable --now stepanel-root-broker.service' "$ROOT_DIR/install.sh" | cut -d: -f1)
[[ $location_line =~ ^[0-9]+$ && $copy_line =~ ^[0-9]+$ && $preflight_line =~ ^[0-9]+$ && $broker_start_line =~ ^[0-9]+$ &&
   $copy_line -lt $location_line && $location_line -lt $preflight_line && $preflight_line -lt $broker_start_line ]] ||
  fail 'site-location dependency and helper contract are not published before service activation in dependency order'
pass 'site-location dependency is published before the helper contract check and broker activation'
