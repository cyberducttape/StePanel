# shellcheck shell=bash
stepanel_caddy_home_isolation_preflight() {
  local config=$1 checker=$2 adapted conflicts
  [[ -f $config ]] || return 0

  if ! adapted=$(caddy adapt --config "$config" --adapter caddyfile 2>&1); then
    echo 'Cannot safely hide /home from Caddy because its current configuration could not be inspected.' >&2
    printf '%s\n' "$adapted" >&2
    echo 'Keep the existing Caddy configuration available and resolve the adaptation error before retrying the upgrade.' >&2
    return 1
  fi
  if ! conflicts=$(python3 "$checker" <<< "$adapted"); then
    echo 'Cannot safely hide customer homes from Caddy because the adapted configuration could not be inspected.' >&2
    echo 'Keep the existing Caddy configuration available and resolve the inspection error before retrying the upgrade.' >&2
    return 1
  fi
  [[ -z $conflicts ]] && return 0
  echo 'Existing Caddy resources depend on paths hidden by ProtectHome=true:' >&2
  printf '%s\n' "$conflicts" >&2
  echo 'Move these resources outside home directories or migrate them to StePanel isolated site views before retrying.' >&2
  return 1
}
