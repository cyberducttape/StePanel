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
apache_config=/etc/apache2/sites-available/stepanel.conf
panel_env=/etc/ste-panel.env
[[ -f $apache_config && ! -L $apache_config && -f $panel_env && ! -L $panel_env ]] || {
  echo 'managed Apache configuration or StePanel environment is missing' >&2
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
trap 'rm -f -- "$same_server_log" "$migration_refusal_log" "$authorized_migration_log"' EXIT

STEPANEL_WEBSERVER=apache ./install.sh --unsafe-lab --dry-run >"$same_server_log" 2>&1 || {
  cat "$same_server_log" >&2
  echo 'same-web-server upgrade preflight unexpectedly failed' >&2
  exit 1
}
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
