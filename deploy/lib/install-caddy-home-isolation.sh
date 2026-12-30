# shellcheck shell=bash
stepanel_caddy_home_isolation_preflight() {
  local config=$1 adapted
  [[ -f $config ]] || return 0

  if ! adapted=$(caddy adapt --config "$config" --adapter caddyfile 2>&1); then
    echo 'Cannot safely hide /home from Caddy because its current configuration could not be inspected.' >&2
    printf '%s\n' "$adapted" >&2
    echo 'Keep the existing Caddy configuration available and resolve the adaptation error before retrying the upgrade.' >&2
    return 1
  fi
  if grep -Eq '"/home(/|")' <<< "$adapted"; then
    echo 'The existing Caddy configuration contains a path under /home.' >&2
    echo 'ProtectHome=true would make that route unavailable. Move it outside /home or migrate it to a StePanel isolated site view before retrying.' >&2
    return 1
  fi
}
