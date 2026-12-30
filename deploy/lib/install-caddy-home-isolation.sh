# shellcheck shell=bash
stepanel_caddy_home_isolation_preflight() {
  local config=$1 checker=$2 adapted conflicts diagnostics adapt_status
  local -a runner=()
  if [[ -n ${3:-} ]]; then runner=(python3 "$3" --); fi
  [[ -f $config ]] || return 0

  diagnostics=$(mktemp "${TMPDIR:-/tmp}/stepanel-caddy-adapt.XXXXXX") || {
    echo 'Cannot allocate a private temporary file for Caddy adaptation diagnostics.' >&2
    return 1
  }
  if adapted=$("${runner[@]}" caddy adapt --config "$config" --adapter caddyfile 2>"$diagnostics"); then
    if [[ -s $diagnostics ]]; then cat "$diagnostics" >&2; fi
  else
    adapt_status=$?
    echo 'Cannot safely hide /home from Caddy because its configuration could not be inspected under the effective caddy.service environment.' >&2
    if [[ -n $adapted ]]; then printf '%s\n' "$adapted" >&2; fi
    cat "$diagnostics" >&2
    echo 'Keep the existing Caddy configuration available and resolve the adaptation error before retrying the upgrade.' >&2
    rm -f -- "$diagnostics"
    return "$adapt_status"
  fi
  rm -f -- "$diagnostics"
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
