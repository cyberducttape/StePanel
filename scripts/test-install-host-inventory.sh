#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck disable=SC1091
. "$ROOT_DIR/deploy/lib/install-host-inventory.sh"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/existing"
touch "$tmp/existing/one" "$tmp/existing/two"

[[ $(install_count_directory_entries "$tmp/missing") == 0 ]]
[[ $(install_count_directory_entries "$tmp/existing") == 2 ]]
grep -Fq ". \"\$ROOT_DIR/deploy/lib/install-host-inventory.sh\"" "$ROOT_DIR/install.sh"
grep -Fq "site_entries=\$(install_count_directory_entries /var/www/sites)" "$ROOT_DIR/install.sh"

echo 'installer host-inventory contract passed'

# Release fixtures retain the exact legacy writer's quoted assignments.
mkdir -p "$tmp/root/etc/systemd/system" "$tmp/root/etc/apache2/sites-available" "$tmp/app" "$tmp/data"
printf '#!/bin/sh\n' > "$tmp/app/stepanel"; chmod 755 "$tmp/app/stepanel"
printf 'ExecStart=%s/stepanel\n' "$tmp/app" > "$tmp/root/etc/systemd/system/stepanel.service"
cp "$ROOT_DIR/deploy/apache/stepanel.conf" "$tmp/root/etc/apache2/sites-available/stepanel.conf"
for release in v0.6.0 v0.7.0; do
  git -C "$ROOT_DIR" show "$release:install.sh" | grep -Fq 'write_env STEPANEL_WEBSERVER "$WEB_SERVER"'
  printf 'STEPANEL_WEBSERVER="apache"\nSTEPANEL_WEB_ROOT="/var/www"\n' > "$tmp/legacy.env"
  install_legacy_web_service_managed apache2 "$tmp/legacy.env" "$tmp/app" "$tmp/data" "$tmp/root"
  if install_legacy_web_service_managed caddy "$tmp/legacy.env" "$tmp/app" "$tmp/data" "$tmp/root"; then exit 1; fi
  mv "$tmp/root/etc/systemd/system/stepanel.service" "$tmp/unit"
  if install_legacy_web_service_managed apache2 "$tmp/legacy.env" "$tmp/app" "$tmp/data" "$tmp/root"; then exit 1; fi
  mv "$tmp/unit" "$tmp/root/etc/systemd/system/stepanel.service"
done
