#!/usr/bin/env bash
# Capture PHP path, SELinux, and per-site FPM evidence after the representative
# capacity probe fails. Read-only; intended for the disposable KVM guest.
set -u

site=${CAPACITY_DIAGNOSTIC_SITE:-cap-000}
[[ $site =~ ^cap-[0-9]{3}$ ]] || { echo 'invalid capacity diagnostic site' >&2; exit 64; }
location_lib=/usr/local/lib/stepanel/site-location.sh
if [[ -r $location_lib && ! -L $location_lib ]]; then
  if ! root=$(bash -c 'set -euo pipefail; . "$1"; stepanel_site_location "$2"; printf "%s" "$public_root"' _ "$location_lib" "$site"); then
    echo "Could not resolve StePanel document root for $site using $location_lib" >&2
    exit 1
  fi
else
  echo "StePanel site location library is unavailable: $location_lib" >&2
  exit 1
fi
probe="$root/stepanel-capacity-db.php"
echo "Resolved site document root: $root"

echo '=== SELinux runtime ==='
getenforce 2>&1 || true
sestatus 2>&1 || true
findmnt -T /sys/fs/selinux 2>&1 || true
echo '=== Site path and generated PHP probe ==='
namei -l "$probe" 2>&1 || true
stat -c '%n %F %U:%G %a %d:%i' "$probe" 2>&1 || true
ls -ldZ "$root" "$probe" 2>&1 || true
echo '=== SELinux default-label comparison (no changes) ==='
restorecon -n -v "$root" "$probe" 2>&1 || true
echo '=== Recent SELinux AVC records ==='
ausearch -m AVC -ts recent -i 2>&1 || journalctl -k --since '-30 min' --no-pager 2>&1 | grep -i AVC || true
echo '=== Per-site PHP-FPM state and journal ==='
systemctl status "stepanel-php-fpm@$site.service" --no-pager 2>&1 || true
journalctl -u "stepanel-php-fpm@$site.service" --since '-30 min' --no-pager -n 300 2>&1 || true
echo '=== Shared PHP-FPM fallback state ==='
systemctl status php-fpm.service --no-pager 2>&1 || true
journalctl -u php-fpm.service --since '-30 min' --no-pager -n 150 2>&1 || true
