#!/usr/bin/env bash
# Dedicated PHP-FPM on an installed host: a site whose plan needs hard limits
# runs its pool under its own master in the site's resource slice. A request
# served through the web server must run in that master's cgroup and see only
# its own site; a profile the site's account planted must not be read; and the
# site must return to the shared pool, still served, when the mode is removed.
set -Eeuo pipefail

[[ $EUID -eq 0 ]] || { echo 'dedicated PHP smoke must run as root' >&2; exit 1; }
site=${1:?usage: php-dedicated-smoke.sh SITE WEBSERVER}
webserver=${2:?usage: php-dedicated-smoke.sh SITE WEBSERVER}
helper=/usr/local/sbin/stepanel-sitectl
site_home=/var/www/sites/$site
public_root=$site_home/public
php_state=$site_home/.php
probe=$public_root/stepanel-dedicated-probe.php
escaped_site=${site//-/\\x2d}
site_user=$(getent passwd | awk -F: -v home="$site_home" '$6 == home { print $1; exit }')
[[ -n $site_user ]] || { echo "dedicated PHP smoke: no account has home $site_home" >&2; exit 1; }
fail() { echo "dedicated PHP smoke: $*" >&2; exit 1; }

cleanup() {
  set +e
  rm -f -- "$probe"
  "$helper" resources "$site" 5 shared >/dev/null 2>&1
}
trap cleanup EXIT

http_get() {
  local path=$1 body
  for _ in {1..20}; do
    if [[ $webserver == caddy ]]; then
      body=$(curl --insecure --silent --fail --max-time 5 --resolve "$site.localhost:443:127.0.0.1" "https://$site.localhost$path" 2>/dev/null) && { printf '%s' "$body"; return 0; }
    else
      body=$(curl --silent --fail --max-time 5 --resolve "$site.localhost:80:127.0.0.1" "http://$site.localhost$path" 2>/dev/null) && { printf '%s' "$body"; return 0; }
    fi
    sleep 1
  done
  return 1
}

# open_basedir keeps PHP inside its own site, so the probe only reports its
# worker's PID; root then reads that worker's cgroup and mount namespace.
# Idle workers live for ten seconds (pm.process_idle_timeout), long enough.
cat > "$probe" <<'PHP'
<?php
header('Content-Type: text/plain');
echo getmypid(), "\n";
PHP
chown "$site_user:$site_user" "$probe"; chmod 0644 "$probe"

# Shared: the pool runs in the distribution's PHP-FPM service.
# worker_view PATH requests the probe and prints "CGROUP|SITES" for the PHP
# worker that served it: its cgroup and what it sees under /var/www/sites.
worker_view() {
  local pid
  pid=$(http_get /stepanel-dedicated-probe.php) || return 1
  pid=${pid//[^0-9]/}
  [[ -n $pid && -d /proc/$pid ]] || return 1
  printf '%s|%s\n' "$(cat "/proc/$pid/cgroup")" "$(ls -A "/proc/$pid/root/var/www/sites" | tr '\n' ',')"
}
shared=$(worker_view) || fail 'the probe is not served from the shared pool'
[[ $shared == 0::/system.slice/php* ]] || fail "shared PHP runs outside the distribution service: $shared"

# Dedicated: its own master, in the site's slice, seeing only its own site.
"$helper" resources "$site" 5 dedicated || fail 'switching to dedicated PHP failed'
mapfile -t units < <(find /etc/systemd/system -maxdepth 1 -name "stepanel-php*-fpm@$site.service" -printf '%f\n')
(( ${#units[@]} > 0 )) || fail 'no dedicated PHP-FPM unit was written'
for unit in "${units[@]}"; do
  systemctl is-active --quiet "$unit" || { systemctl status "$unit" --no-pager >&2 || true; journalctl -u "$unit" --no-pager -n 40 >&2 || true; fail "$unit is not running"; }
  slice=$(systemctl show "$unit" --property=Slice --value)
  [[ $slice == "stepanel-site-$escaped_site.slice" || $slice == stepanel-account-*-site-"$escaped_site".slice ]] || fail "$unit runs in $slice"
done
for pool in /etc/php/*/fpm/pool.d/stepanel-"$site".conf /etc/php-fpm.d/stepanel-"$site".conf; do
  [[ ! -e $pool ]] || fail "the shared pool $pool is still installed"
done
dedicated=$(worker_view) || fail 'the probe is not served from the dedicated master'
[[ ${dedicated%%|*} == *"/stepanel-php"*"-fpm@$site.service" ]] || fail "dedicated PHP runs outside its unit: $dedicated"
[[ ${dedicated#*|} == "$site," ]] || fail "dedicated PHP sees other sites: $dedicated"

# A profile the account planted (it owns the state directory) is refused, and
# an explicit mode from the panel still rewrites it.
mv -f -- "$php_state/resources.env" "$php_state/resources.env.root"
printf 'php_max_children=512\nphp_isolation=shared\n' > "$php_state/resources.env"
chown "$site_user:$site_user" "$php_state/resources.env"
if "$helper" resources "$site" 5 >/dev/null 2>&1; then fail 'a profile owned by the site account was trusted'; fi
"$helper" resources "$site" 5 dedicated || fail 'the panel could not rewrite a tampered profile'
[[ $(stat -c %u "$php_state/resources.env") == 0 ]] || fail 'the rewritten profile is not root-owned'
grep -qx 'php_max_children=5' "$php_state/resources.env" || fail 'the tampered worker limit survived'
rm -f -- "$php_state/resources.env.root"

# Back to shared: the master is gone and the site is served again.
"$helper" resources "$site" 5 shared || fail 'switching back to shared PHP failed'
[[ -z $(find /etc/systemd/system -maxdepth 1 -name "stepanel-php*-fpm@$site.service" -print -quit) ]] || fail 'a dedicated unit survived the switch back'
[[ ! -e /etc/stepanel/php-fpm/$site ]] || fail 'dedicated PHP configuration survived the switch back'
back=$(worker_view) || fail 'the probe is not served after returning to the shared pool'
[[ $back == 0::/system.slice/php* ]] || fail "PHP did not return to the shared service: $back"
echo 'dedicated PHP-FPM smoke passed: own master in the site slice, own site only, planted profile refused, shared pool restored'
