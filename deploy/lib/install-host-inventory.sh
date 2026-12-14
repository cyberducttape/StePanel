#!/usr/bin/env bash

install_count_directory_entries() {
  local directory=$1
  if [[ ! -d $directory ]]; then
    printf '0\n'
    return 0
  fi
  find "$directory" -mindepth 1 -maxdepth 1 2>/dev/null | wc -l
}

# Legacy releases recorded the selected server, but no ownership marker.
# Require independent root-owned installation, unit and routing evidence.
install_legacy_web_service_managed() {
  local service=$1 env=$2 app=$3 data=$4 root=${5:-} selected config path service_uid service_gid
  for path in "$env" "$app" "$app/stepanel" "$root/etc/systemd/system/stepanel.service"; do
    [[ -e $path && ! -L $path && $(stat -c %u -- "$path") == 0 ]] || return 1
    (( (8#$(stat -c %a -- "$path") & 022) == 0 )) || return 1
  done
  [[ -d $app && -f $app/stepanel && -x $app/stepanel ]] || return 1
  # Mutable state is expected to belong to the service identity. It is
  # supporting evidence only; never grant ownership from this path alone.
  service_uid=$(id -u stepanel) || return 1
  service_gid=$(id -g stepanel) || return 1
  [[ -d $data && ! -L $data && $(stat -c %u -- "$data") == "$service_uid" && $(stat -c %g -- "$data") == "$service_gid" ]] || return 1
  (( (8#$(stat -c %a -- "$data") & 022) == 0 )) || return 1
  grep -Fxq "ExecStart=$app/stepanel" "$root/etc/systemd/system/stepanel.service" || return 1
  case $service in
    apache2) selected=apache; config=$root/etc/apache2/sites-available/stepanel.conf ;;
    httpd) selected=apache; config=$root/etc/httpd/conf.d/stepanel.conf ;;
    caddy) selected=caddy; config=$root/etc/caddy/stepanel.d/panel.caddy ;;
    *) return 1 ;;
  esac
  grep -Fxq "STEPANEL_WEBSERVER=\"$selected\"" "$env" || return 1
  [[ -f $config && ! -L $config && $(stat -c %u -- "$config") == 0 ]] || return 1
  (( (8#$(stat -c %a -- "$config") & 022) == 0 )) || return 1
  if [[ $selected == caddy ]]; then
    grep -Eq '^[[:space:]]*reverse_proxy 127\.0\.0\.1:80(80|90)[[:space:]]*$' "$config"
  else
    grep -Eq '^[[:space:]]*ProxyPass / http://127\.0\.0\.1:8090/' "$config"
  fi
}

# Both modern markers and legacy selection must pass the same independent
# evidence checks, including systemd's loaded unit rather than a guessed path.
install_web_service_managed() {
  local service=$1 env=$2 app=$3 data=$4 fragment dropins path command includes root=${5:-}
  install_legacy_web_service_managed "$service" "$env" "$app" "$data" "$root" || return 1
  if grep -q '^STEPANEL_WEB_SERVER_MANAGED=' "$env"; then
    grep -Fxq "STEPANEL_WEB_SERVER_MANAGED=\"$service\"" "$env" || return 1
  fi
  fragment=$(systemctl show "$service" -p FragmentPath --value) || return 1
  [[ $fragment == /* && -f $fragment && ! -L $fragment && $(stat -c %u -- "$fragment") == 0 ]] || return 1
  (( (8#$(stat -c %a -- "$fragment") & 022) == 0 )) || return 1
  dropins=$(systemctl show "$service" -p DropInPaths --value) || return 1
  for path in $dropins; do
    [[ -f $path && ! -L $path && $(stat -c %u -- "$path") == 0 ]] || return 1
    (( (8#$(stat -c %a -- "$path") & 022) == 0 )) || return 1
  done
  command=$(systemctl show "$service" -p ExecStart --value) || return 1
  case $service in
    caddy)
      path="$root/etc/caddy/Caddyfile"
      [[ -f $path && ! -L $path && $(stat -c %u -- "$path") == 0 ]] || return 1
      (( (8#$(stat -c %a -- "$path") & 022) == 0 )) || return 1
      [[ $command == *'/etc/caddy/Caddyfile'* ]] || return 1
      grep -Fxq 'import /etc/caddy/stepanel.d/*.caddy' "$root/etc/caddy/Caddyfile" || return 1 ;;
    apache2|httpd)
      [[ $command == *apache* || $command == *httpd* ]] || return 1
      if [[ $service == apache2 ]]; then
        includes=$(apachectl -t -D DUMP_INCLUDES 2>&1) || return 1
        [[ $includes == *'/etc/apache2/sites-enabled/stepanel.conf'* || $includes == *'/etc/apache2/sites-available/stepanel.conf'* ]] || return 1
      else
        includes=$(httpd -t -D DUMP_INCLUDES 2>&1) || return 1
        [[ $includes == *'/etc/httpd/conf.d/stepanel.conf'* ]] || return 1
      fi ;;
    *) return 1 ;;
  esac
}
