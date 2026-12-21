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

# Simulate release ownership metadata without chown/root privileges. Keep
# real filesystem/type/mode checks; production uses the system stat and id.
fixture_data='' foreign_path='' foreign_uid=0
stat() {
  if [[ $1 == -c && ( $2 == %u || $2 == %g ) ]]; then
    local target=${*: -1}
    if [[ $target == "$foreign_path" ]]; then printf '%s\n' "$foreign_uid"
    elif [[ $target == "$fixture_data" ]]; then printf '12345\n'
    else printf '0\n'; fi
  else command stat "$@"; fi
}
id() {
  if [[ ${2:-} == stepanel && ( $1 == -u || $1 == -g ) ]]; then printf '12345\n'
  else command id "$@"; fi
}
for release in v0.6.0 v0.7.0; do
  base="$tmp/$release"
  app="$base/opt/stepanel"; fixture_data="$base/var/lib/ste-panel"
  mkdir -p "$app" "$fixture_data" "$base/etc/systemd/system" "$base/etc/apache2/sites-available" "$base/etc/caddy/stepanel.d"
  chmod 750 "$fixture_data"
  printf '#!/bin/sh\n' > "$app/stepanel"; chmod 755 "$app/stepanel"
  fixture="$ROOT_DIR/scripts/fixtures/legacy-install/$release"
  sed "s@/opt/stepanel@$app@g" "$fixture/stepanel.service" > "$base/etc/systemd/system/stepanel.service"
  cp "$fixture/apache.conf" "$base/etc/apache2/sites-available/stepanel.conf"
  cp "$fixture/panel.caddy" "$base/etc/caddy/stepanel.d/panel.caddy"
  # Both server configurations exist; only the persisted selection is managed.
  for selected in apache caddy; do
    cp "$fixture/$selected.env" "$base/env"
    chmod 600 "$base/env"
    for service in apache2 caddy; do
      if [[ $selected == apache && $service == apache2 || $selected == caddy && $service == caddy ]]; then
        install_legacy_web_service_managed "$service" "$base/env" "$app" "$fixture_data" "$base"
      elif install_legacy_web_service_managed "$service" "$base/env" "$app" "$fixture_data" "$base"; then
        echo 'unselected service incorrectly adopted' >&2; exit 1
      fi
    done
  done
  # Loaded-unit evidence is mandatory for marked and unmarked installs.
  loaded_unit="$base/etc/systemd/system/caddy.service"
  printf '[Service]\nExecStart=/usr/bin/caddy run --config /etc/caddy/Caddyfile\n' > "$loaded_unit"
  printf 'import /etc/caddy/stepanel.d/*.caddy\n' > "$base/etc/caddy/Caddyfile"
  systemctl() {
    case $4 in
      FragmentPath) printf '%s\n' "$loaded_unit" ;;
      DropInPaths) printf '\n' ;;
      ExecStart) printf '/usr/bin/caddy run --config /etc/caddy/Caddyfile\n' ;;
      *) return 1 ;;
    esac
  }
  install_web_service_managed caddy "$base/env" "$app" "$fixture_data" "$base"
  printf 'STEPANEL_WEB_SERVER_MANAGED="caddy"\n' >> "$base/env"
  install_web_service_managed caddy "$base/env" "$app" "$fixture_data" "$base"
  foreign_path=$loaded_unit; foreign_uid=4242
  if install_web_service_managed caddy "$base/env" "$app" "$fixture_data" "$base"; then exit 1; fi
  foreign_path=
  sed -i 's@stepanel.d/\*.caddy@foreign/*.caddy@' "$base/etc/caddy/Caddyfile"
  if install_web_service_managed caddy "$base/env" "$app" "$fixture_data" "$base"; then exit 1; fi
  for path in "$app/stepanel" "$base/etc/systemd/system/stepanel.service" "$base/etc/caddy/stepanel.d/panel.caddy" "$fixture_data"; do
    foreign_path=$path; foreign_uid=4242
    if install_legacy_web_service_managed caddy "$base/env" "$app" "$fixture_data" "$base"; then
      echo "foreign ownership accepted: $path" >&2; exit 1
    fi
  done
  foreign_path=
  chmod 777 "$app/stepanel"
  if install_legacy_web_service_managed caddy "$base/env" "$app" "$fixture_data" "$base"; then exit 1; fi
  chmod 755 "$app/stepanel"
  sed -i 's/:8080/:9000/' "$base/etc/caddy/stepanel.d/panel.caddy"
  if install_legacy_web_service_managed caddy "$base/env" "$app" "$fixture_data" "$base"; then exit 1; fi
  cp "$fixture/panel.caddy" "$base/etc/caddy/stepanel.d/panel.caddy"
  mv "$fixture_data" "$fixture_data.real"
  ln -s "$fixture_data.real" "$fixture_data"
  if install_legacy_web_service_managed caddy "$base/env" "$app" "$fixture_data" "$base"; then exit 1; fi
  rm "$fixture_data"; mv "$fixture_data.real" "$fixture_data"
  chmod 777 "$fixture_data"
  if install_legacy_web_service_managed caddy "$base/env" "$app" "$fixture_data" "$base"; then exit 1; fi
  chmod 750 "$fixture_data"
  rm "$base/etc/systemd/system/stepanel.service"
  if install_legacy_web_service_managed caddy "$base/env" "$app" "$fixture_data" "$base"; then exit 1; fi
done
echo 'installer legacy host-inventory regression tests passed'
