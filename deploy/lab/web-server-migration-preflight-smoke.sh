#!/usr/bin/env bash
set -Eeuo pipefail

[[ $EUID -eq 0 && ${STEPANEL_UNSAFE_LAB:-0} == 1 ]] || {
  echo 'web-server migration preflight smoke requires the disposable root lab host' >&2
  exit 1
}
[[ ${STEPANEL_WEBSERVER:-} == apache ]] || {
  echo 'web-server migration preflight smoke requires an installed Apache profile' >&2
  exit 1
}

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
cd "$root"
site=ci-smoke
apache_config=/etc/apache2/sites-available/stepanel.conf
panel_env=/etc/ste-panel.env
caddy_route_path="/etc/caddy/stepanel.d/site-${site}-ci-smoke_localhost.caddy"
[[ -f $apache_config && ! -L $apache_config && -f $panel_env && ! -L $panel_env ]] || {
  echo 'managed Apache configuration or StePanel environment is missing' >&2
  exit 1
}
command -v htpasswd >/dev/null 2>&1 || {
  echo 'web-server migration smoke requires htpasswd from apache2-utils' >&2
  exit 77
}
auth_user=stepanel-migration-smoke
auth_password="migration-smoke-${RANDOM}-${RANDOM}"
auth_hash=$(htpasswd -nbB "$auth_user" "$auth_password" | cut -d: -f2-) || exit 1
/usr/local/sbin/stepanel-vhostctl apply-auth "$site" ci-smoke.localhost "$auth_user" "$auth_hash"
web_group=$(sed -n 's/^STEPANEL_WEB_GROUP="\([a-z_][a-z0-9_-]*\)"$/\1/p' "$panel_env")
auth_file=/etc/apache2/stepanel-sites/.stepanel-auth-$site
[[ $(stat -c '%U:%G:%a' -- "$auth_file") == "root:$web_group:640" ]] || {
  echo "Apache Basic Auth file must be root-owned, readable by $web_group, and mode 0640" >&2
  stat -c '%U:%G:%a %n' -- "$auth_file" >&2 || true
  exit 1
}
systemctl is-active --quiet apache2
systemctl is-enabled --quiet apache2
grep -Fxq 'STEPANEL_WEBSERVER="apache"' "$panel_env"
grep -Fxq 'STEPANEL_WEB_SERVER_MANAGED="apache2"' "$panel_env"

apache_hash=$(sha256sum -- "$apache_config")
env_hash=$(sha256sum -- "$panel_env")
apache_unit=$(systemctl show apache2 -p FragmentPath --value)
[[ -n $apache_unit && -f $apache_unit && ! -L $apache_unit ]] || {
  echo 'Apache loaded unit is unavailable before migration preflight' >&2
  exit 1
}
unit_hash=$(sha256sum -- "$apache_unit")

same_server_log=$(mktemp)
migration_refusal_log=$(mktemp)
authorized_migration_log=$(mktemp)
migration_run_log=$(mktemp)
rollback_dir=''
database_password_mode=''
restore_candidate_binary() {
  if [[ -n $rollback_dir && -f $rollback_dir/stepanel.real ]]; then
    cp --preserve=mode,ownership,timestamps -- "$rollback_dir/stepanel.real" \
      "$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/stepanel"
  fi
  [[ -z $rollback_dir ]] || rm -rf -- "$rollback_dir"
}
cleanup() {
  restore_candidate_binary
  if [[ -n $database_password_mode ]]; then
    chmod "$database_password_mode" /etc/stepanel-db.password
  fi
  rm -f -- "$same_server_log" "$migration_refusal_log" \
    "$authorized_migration_log" "$migration_run_log"
}
trap cleanup EXIT

STEPANEL_WEBSERVER=apache ./install.sh --unsafe-lab --dry-run >"$same_server_log" 2>&1 || {
  cat "$same_server_log" >&2
  echo 'same-web-server upgrade preflight unexpectedly failed' >&2
  exit 1
}
database_password_mode=$(stat -c %a -- /etc/stepanel-db.password)
chmod 0660 /etc/stepanel-db.password
if STEPANEL_WEBSERVER=apache ./install.sh --unsafe-lab --dry-run \
  >"$same_server_log" 2>&1; then
  echo 'installer accepted a group-writable database password credential' >&2
  exit 1
fi
grep -Fq 'Database password credential must be root:root mode 0600 or root:stepanel mode 0640.' \
  "$same_server_log" || {
  cat "$same_server_log" >&2
  echo 'insecure database credential mode did not fail with its ownership policy' >&2
  exit 1
}
chmod "$database_password_mode" /etc/stepanel-db.password
database_password_mode=''
! grep -Fq 'requires --migrate-web-server' "$same_server_log" || {
  echo 'same-web-server upgrade incorrectly requested migration authorization' >&2
  exit 1
}

if STEPANEL_WEBSERVER=caddy ./install.sh --unsafe-lab --dry-run >"$migration_refusal_log" 2>&1; then
  echo 'Apache-to-Caddy migration was accepted without explicit authorization' >&2
  exit 1
fi
grep -Fq 'changing the managed web server from apache2 to caddy requires --migrate-web-server' \
  "$migration_refusal_log" || {
  cat "$migration_refusal_log" >&2
  echo 'unauthorized migration did not fail with the explicit migration requirement' >&2
  exit 1
}
if grep -Fq 'rerun with --take-over-host' "$migration_refusal_log"; then
  echo 'managed Apache migration was incorrectly classified as foreign-host takeover' >&2
  exit 1
fi

STEPANEL_WEBSERVER=caddy ./install.sh --unsafe-lab --migrate-web-server --dry-run \
  >"$authorized_migration_log" 2>&1 || {
  if grep -Fq 'requires --migrate-web-server' "$authorized_migration_log"; then
    cat "$authorized_migration_log" >&2
    echo 'explicit migration authorization did not clear the migration blocker' >&2
    exit 1
  fi
  # Caddy can be unavailable in the package index before its installer repo is
  # configured. That is a separate package blocker; the migration-specific
  # refusal must still have been cleared by the explicit flag.
  echo 'explicit migration authorization cleared the migration blocker; remaining dry-run blockers follow:'
  sed -n '/REFUSING TO CONTINUE:/,$p' "$authorized_migration_log"
}
if grep -Fq 'changing the managed web server from apache2 to caddy requires --migrate-web-server' \
  "$authorized_migration_log"; then
  cat "$authorized_migration_log" >&2
  echo 'explicit migration authorization left the migration blocker in place' >&2
  exit 1
fi
if grep -Fq 'rerun with --take-over-host' "$authorized_migration_log"; then
  cat "$authorized_migration_log" >&2
  echo 'managed migration still requested foreign-service takeover authorization' >&2
  exit 1
fi

systemctl is-active --quiet apache2
systemctl is-enabled --quiet apache2
! systemctl is-active --quiet caddy
! systemctl is-enabled --quiet caddy
[[ $(sha256sum -- "$apache_config") == "$apache_hash" ]]
[[ $(sha256sum -- "$panel_env") == "$env_hash" ]]
[[ $(sha256sum -- "$apache_unit") == "$unit_hash" ]]
echo 'web-server migration preflight preserved Apache and its configuration; Caddy migration requires --migrate-web-server'

probe_customer_site() {
  local scheme=${1:-http} body
  [[ $scheme == http || $scheme == https ]] || return 2
  body=$(curl --noproxy '*' --insecure --location --fail --silent --show-error \
    --max-redirs 3 --max-time 10 \
    --user "$auth_user:$auth_password" \
    --resolve ci-smoke.localhost:80:127.0.0.1 \
    --resolve ci-smoke.localhost:443:127.0.0.1 \
    "$scheme://ci-smoke.localhost/") || return 1
  [[ $body == smoke ]]
}

probe_authentication_required() {
  local status
  status=$(curl --noproxy '*' --insecure --silent --output /dev/null --write-out '%{http_code}' \
    --location --max-redirs 3 --max-time 10 \
    --resolve ci-smoke.localhost:80:127.0.0.1 \
    --resolve ci-smoke.localhost:443:127.0.0.1 \
    http://ci-smoke.localhost/) || return 1
  [[ $status == 401 ]]
}

wait_for_customer_site() {
  local service=$1 scheme=http
  [[ $service != caddy.service ]] || scheme=https
  for _ in {1..60}; do
    if systemctl is-active --quiet "$service" && probe_customer_site "$scheme"; then
      return 0
    fi
    sleep 1
  done
  echo "web-server migration did not restore ci-smoke.localhost through $service" >&2
  systemctl status apache2.service caddy.service --no-pager >&2 || true
  journalctl -u apache2.service -u caddy.service --no-pager -n 100 >&2 || true
  return 1
}

run_authorized_migration() {
  local target=$1
  if ! STEPANEL_WEBSERVER=$target ./install.sh --unsafe-lab --migrate-web-server \
    >"$migration_run_log" 2>&1; then
    echo "authorized migration to $target failed; installer output follows (credential values redacted):" >&2
    sed -E 's/^([^=]*(PASSWORD|TOKEN|SECRET|KEY)[^=]*=).*/\1[redacted]/I' \
      "$migration_run_log" | tail -n 120 >&2
    return 1
  fi
}

probe_customer_site || {
  echo 'the original Apache service stopped serving the migration fixture before the transition test' >&2
  exit 1
}
probe_authentication_required || {
  echo 'Apache staging authentication was not required before migration' >&2
  exit 1
}
run_authorized_migration caddy
if [[ ! -f $caddy_route_path || -L $caddy_route_path ]] ||
   ! grep -Fq -- "$auth_user $auth_hash" "$caddy_route_path"; then
  echo 'Apache-to-Caddy migration did not preserve the exact staging authentication identity and hash' >&2
  if [[ -f $caddy_route_path && ! -L $caddy_route_path ]]; then
    sed -E 's/\$2[aby]\$[0-9]{2}\$[./A-Za-z0-9]{53}/[bcrypt-redacted]/g' "$caddy_route_path" >&2
  fi
  exit 1
fi
wait_for_customer_site caddy.service
probe_authentication_required || {
  echo 'Caddy migration did not preserve the customer route authentication requirement' >&2
  exit 1
}
systemctl is-enabled --quiet caddy.service
! systemctl is-active --quiet apache2.service
! systemctl is-enabled --quiet apache2.service
[[ $(sha256sum -- "$apache_config") == "$apache_hash" ]] || {
  echo 'Apache customer configuration changed during the authorized migration' >&2
  exit 1
}
grep -Fxq 'STEPANEL_WEBSERVER="caddy"' "$panel_env"
grep -Fxq 'STEPANEL_WEB_SERVER_MANAGED="caddy"' "$panel_env"
echo 'authorized Apache-to-Caddy migration kept the customer route serving'

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
broken_candidate_dir="$repo_root/broken"
[[ ! -e $broken_candidate_dir ]] || {
  echo "refusing to overwrite pre-existing disposable broken-candidate path $broken_candidate_dir" >&2
  exit 1
}
install -d -m 0755 -- "$broken_candidate_dir"
rollback_dir=$broken_candidate_dir
cp --preserve=mode,ownership,timestamps -- "$repo_root/stepanel" "$rollback_dir/stepanel.real"
cp -- "$repo_root/deploy/lab/broken-candidate.sh" "$repo_root/stepanel"
chmod 0755 "$repo_root/stepanel"
env_hash=$(sha256sum -- "$panel_env")
caddy_config_hash=$(sha256sum -- /etc/caddy/Caddyfile)
[[ -f $caddy_route_path && ! -L $caddy_route_path ]] || {
  echo 'Apache customer route was not materialized as a managed Caddy route' >&2
  exit 1
}
caddy_route_hash=$(sha256sum -- "$caddy_route_path")
if STEPANEL_WEBSERVER=apache ./install.sh --unsafe-lab --migrate-web-server \
  >"$migration_run_log" 2>&1; then
  echo 'deliberately broken Apache migration candidate unexpectedly succeeded' >&2
  exit 1
fi
restore_candidate_binary
rollback_dir=''
[[ $(sha256sum -- "$panel_env") == "$env_hash" ]] || {
  echo 'failed Apache migration rollback changed StePanel environment configuration' >&2
  exit 1
}
[[ $(sha256sum -- /etc/caddy/Caddyfile) == "$caddy_config_hash" ]] || {
  echo 'failed Apache migration rollback changed the original Caddy configuration' >&2
  exit 1
}
[[ $(sha256sum -- "$caddy_route_path") == "$caddy_route_hash" ]] || {
  echo 'failed Apache migration rollback changed the customer Caddy route' >&2
  exit 1
}
systemctl is-active --quiet caddy.service
systemctl is-enabled --quiet caddy.service
! systemctl is-active --quiet apache2.service
! systemctl is-enabled --quiet apache2.service
compgen -G '/var/lib/ste-panel/stepanel-control.db.failed-upgrade-*' >/dev/null || {
  echo 'broken migration did not reach service health validation and database rollback' >&2
  exit 1
}
wait_for_customer_site caddy.service
echo 'failed Apache migration restored Caddy service, environment, routing and customer response'
