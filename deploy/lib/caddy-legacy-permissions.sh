#!/usr/bin/env bash

# ensure_legacy_caddy_read_access SERVICE SITE_HOME PUBLIC_ROOT repairs the
# narrow read access required by historical site trees. Older Debian installs
# used www-data as the file group even when Caddy served the route. Grant the
# service identity traversal to the site home and read access only beneath the
# public document root; private site state remains inaccessible.
legacy_caddy_can_read_site() {
  local service_user=$1 site_home=$2 public_root=$3 unreadable
  if ! runuser -u "$service_user" -- test -x "$site_home" ||
     ! runuser -u "$service_user" -- test -r "$public_root"; then
    return 1
  fi
  unreadable=$(runuser -u "$service_user" -- find -P "$public_root" -type f ! -readable -print -quit) || return 1
  [[ -z $unreadable ]]
}

ensure_legacy_caddy_read_access() {
  local service=$1 site_home=$2 public_root=$3 service_user uid
  service_user=$(systemctl show "$service" --property=User --value) || {
    echo "could not inspect the $service service identity" >&2
    return 1
  }
  # An empty systemd User= means the service runs as root and needs no ACL.
  [[ -n $service_user ]] || return 0
  uid=$(id -u "$service_user") || {
    echo "service user $service_user does not exist" >&2
    return 1
  }
  (( uid != 0 )) || return 0
  command -v runuser >/dev/null 2>&1 || {
    echo 'runuser is required to verify Caddy access to historical sites' >&2
    return 1
  }
  [[ -d $site_home && ! -L $site_home && -d $public_root && ! -L $public_root ]] || {
    echo 'historical Caddy site paths are unavailable or unsafe' >&2
    return 1
  }
  if [[ $site_home == /var/www/sites/* ]]; then
    [[ ! -L /var && ! -L /var/www && ! -L /var/www/sites ]] || {
      echo 'historical Caddy site path contains an unsafe parent symlink' >&2
      return 1
    }
  fi
  if (( EUID == 0 )) && legacy_caddy_can_read_site "$service_user" "$site_home" "$public_root"; then
    return 0
  fi
  command -v setfacl >/dev/null 2>&1 || {
    echo 'setfacl is required to preserve Caddy access to historical sites' >&2
    return 1
  }
  setfacl -P -m "u:$service_user:--x" "$site_home" || {
    echo "could not grant Caddy traversal to $site_home" >&2
    return 1
  }
  find -P "$public_root" -type d -exec setfacl -P -m "u:$service_user:rx" -- {} + || {
    echo "could not grant Caddy directory access under $public_root" >&2
    return 1
  }
  find -P "$public_root" -type f -exec setfacl -P -m "u:$service_user:r--" -- {} + || {
    echo "could not grant Caddy file read access under $public_root" >&2
    return 1
  }
  find -P "$public_root" -type d -exec setfacl -P -m "d:u:$service_user:rx" -- {} + || {
    echo "could not preserve Caddy access for new content under $public_root" >&2
    return 1
  }
  # Production callers run as root and verify the actual service identity.
  # Unprivileged contract tests can still verify the ACL entries themselves.
  if (( EUID == 0 )); then
    if ! legacy_caddy_can_read_site "$service_user" "$site_home" "$public_root"; then
      echo "Caddy cannot traverse or read all content under $public_root" >&2
      return 1
    fi
  fi
}
