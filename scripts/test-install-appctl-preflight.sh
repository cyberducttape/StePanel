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

# Exercise the actual appctl action dispatcher. The production helper is root
# only and uses fixed host paths, so adapt only those host-boundary checks in
# a temporary copy. A site resolver that always fails proves the global task
# inventory action does not try to resolve an empty site identity.
actual_helper="$tmp/actual-appctl"
actual_site_location="$tmp/site-location.sh"
actual_task_root="$tmp/tasks"
actual_lock_root="$tmp/locks"
cat > "$actual_site_location" <<'SH'
stepanel_site_location() {
  echo 'site resolver was called for a site-less task inventory' >&2
  return 1
}
SH
chmod 0600 "$actual_site_location"
python3 - "$ROOT_DIR/deploy/integrations/stepanel-appctl" "$actual_helper" \
  "$actual_site_location" "$actual_task_root" "$actual_lock_root" <<'PY'
from pathlib import Path
import sys

source, destination, location_lib, task_root, lock_root = sys.argv[1:]
text = Path(source).read_text()
replacements = {
    "if [[ $EUID -ne 0 ]]; then echo 'must run as root' >&2; exit 1; fi": ": # root check disabled in isolated helper contract fixture",
    "install -d -o root -g root -m 0755 /run/lock/stepanel/app /run/lock/stepanel/account": f"mkdir -p {lock_root}/app {lock_root}/account",
    "task_state_root=/var/lib/stepanel/tasks": f"task_state_root={task_root}",
    "location_lib=/usr/local/lib/stepanel/site-location.sh": f"location_lib={location_lib}",
    "[[ -f $location_lib && ! -L $location_lib && $(stat -c '%u' -- \"$location_lib\") == 0 && $(( 8#$(stat -c '%a' -- \"$location_lib\") & 022 )) == 0 ]] || { echo 'site location library is missing or unsafe' >&2; exit 1; }": "[[ -f $location_lib && ! -L $location_lib ]] || { echo 'site location library is missing or unsafe' >&2; exit 1; }",
}
for old, new in replacements.items():
    if old not in text:
        raise SystemExit(f"appctl test fixture could not adapt expected host boundary: {old}")
    text = text.replace(old, new, 1)
Path(destination).write_text(text)
PY
chmod 0700 "$actual_helper"
if actual_output=$("$actual_helper" task-pending-list 2>&1); then
  [[ -z $actual_output ]] || fail 'actual site-less inventory unexpectedly printed fixture output'
else
  fail "actual appctl site-less inventory failed: $actual_output"
fi
pass 'actual appctl task-pending-list bypasses site placement resolution'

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
grep -Fq 'Helper argument-validation trace (exit 1):' <<< "$diagnostic" || fail 'legacy helper argument trace was omitted'
! grep -Fq 'customer-site' <<< "$diagnostic" || fail 'customer inventory output leaked into diagnostics'
pass 'legacy helper mismatch includes argument diagnostics without exposing inventory output'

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
