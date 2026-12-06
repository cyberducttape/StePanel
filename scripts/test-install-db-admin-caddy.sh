#!/usr/bin/env bash
set -Eeuo pipefail

# Render install.sh's own database-admin Caddy site block with sample values.
# Once it omitted the hostname, which made Caddy read the block as global
# options and broke every panel route. Set STEPANEL_TEST_CADDY to a caddy
# binary to have Caddy itself validate the result.
ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
block=$(awk '/# Match the URL itself and paths below it only/{f=1} f&&/printf .\\t\}\\n\\treverse_proxy/{print; exit} f' "$ROOT_DIR/install.sh")
[[ -n $block ]] || { echo 'install.sh no longer has the database-admin Caddy block this test renders' >&2; exit 1; }
render() {
  PANEL_HOSTNAME=panel.example.test DB_ADMIN_URL=$1 DB_ADMIN_ALLOW='203.0.113.0/24 ::1' \
    DB_ADMIN_PATH=/usr/share/phpmyadmin DB_ADMIN_SOCKET=/run/php/stepanel-db-admin.sock bash -c "$block"
}
for url in /phpmyadmin /dbadmin; do
  config=$(render "$url")
  [[ $(head -n1 <<<"$config") == 'panel.example.test {' ]] || { echo "site block does not start with the panel hostname: $(head -n1 <<<"$config")" >&2; exit 1; }
  grep -Fq "path $url $url/*" <<<"$config" || { echo "path matcher for $url is not exact" >&2; exit 1; }
  grep -Fq 'remote_ip 203.0.113.0/24 ::1' <<<"$config"
  grep -Fq "uri strip_prefix $url" <<<"$config"
  grep -Fq 'root * /usr/share/phpmyadmin' <<<"$config" || { echo "custom URL $url is not served from the package directory" >&2; exit 1; }
  auth_line=$(grep -n 'forward_auth 127.0.0.1:8090' <<<"$config" | cut -d: -f1)
  php_line=$(grep -n 'php_fastcgi unix//run/php/stepanel-db-admin.sock' <<<"$config" | cut -d: -f1)
  [[ -n $auth_line && -n $php_line ]] && (( auth_line < php_line ))
  [[ $(tail -n2 <<<"$config") == $'\treverse_proxy 127.0.0.1:8090\n}' ]]
  if [[ -n ${STEPANEL_TEST_CADDY:-} ]]; then
    output=$("$STEPANEL_TEST_CADDY" validate --adapter caddyfile --config /dev/stdin <<<"$config" 2>&1) || { printf '%s\n' "$output" >&2; exit 1; }
  fi
done
echo 'database-admin Caddy route contract passed'
