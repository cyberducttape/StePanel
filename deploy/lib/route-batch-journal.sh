#!/usr/bin/env bash
# shellcheck disable=SC2034 # journal fields are returned to the sourced helper caller
# Small durable journal for the host-side publication window of a grouped
# route change. The caller holds the web-server configuration lock.

route_batch_journal_path() {
  printf '%s/%s.pending\n' "$1" "$2"
}

route_batch_journal_dir_safe() {
  local directory=$1 expected_owner=${2:-0} owner mode
  [[ -d $directory && ! -L $directory ]] || return 1
  owner=$(stat -c '%u' -- "$directory") || return 1
  mode=$(stat -c '%a' -- "$directory") || return 1
  [[ $owner == "$expected_owner" && $(( 8#$mode & 022 )) == 0 ]]
}

route_batch_journal_read() {
  local directory=$1 server=$2 expected_owner=${3:-0} path line key value owner mode
  local seen_version=0 seen_server=0 seen_transaction=0 seen_site=0 seen_expected_count=0 expected_count=0
  local seen_view_existed=0 seen_view_mounted=0
  local domain
  local -A seen_domains=()
  route_batch_journal_transaction=''
  route_batch_journal_site=''
  route_batch_journal_domains=()
  route_batch_journal_view_existed=1
  route_batch_journal_view_mounted=1
  route_batch_journal_version=0
  if [[ ! -e $directory && ! -L $directory ]]; then return 2; fi
  route_batch_journal_dir_safe "$directory" "$expected_owner" || {
    echo "route batch journal directory has unsafe ownership or permissions: $directory" >&2
    return 1
  }
  path=$(route_batch_journal_path "$directory" "$server")
  [[ -e $path || -L $path ]] || return 2
  [[ -f $path && ! -L $path ]] || { echo "route batch journal is not a regular file: $path" >&2; return 1; }
  owner=$(stat -c '%u' -- "$path") || return 1
  mode=$(stat -c '%a' -- "$path") || return 1
  [[ $owner == "$expected_owner" && $(( 8#$mode & 022 )) == 0 ]] || { echo "route batch journal has unsafe ownership or permissions: $path" >&2; return 1; }
  while IFS= read -r line || [[ -n $line ]]; do
    [[ $line == *=* ]] || { echo "malformed route batch journal: $path" >&2; return 1; }
    key=${line%%=*}
    value=${line#*=}
    case $key in
      version) [[ $seen_version == 0 && ( $value == 1 || $value == 2 || $value == 3 ) ]] || return 1; seen_version=1; route_batch_journal_version=$value ;;
      webserver) [[ $seen_server == 0 && $value == "$server" ]] || return 1; seen_server=1 ;;
      transaction) [[ $seen_transaction == 0 && $value =~ ^[0-9a-f]{32}$ ]] || return 1; route_batch_journal_transaction=$value; seen_transaction=1 ;;
      site) [[ $seen_site == 0 && $value =~ ^[a-z0-9_-]{1,32}$ ]] || return 1; route_batch_journal_site=$value; seen_site=1 ;;
      expected_count) [[ $route_batch_journal_version == 3 && $seen_expected_count == 0 && $value =~ ^([2-9]|[12][0-9]|3[0-2])$ ]] || return 1; expected_count=$value; seen_expected_count=1 ;;
      view_existed) [[ ( $route_batch_journal_version == 2 || $route_batch_journal_version == 3 ) && $seen_view_existed == 0 && ( $value == 0 || $value == 1 ) ]] || return 1; route_batch_journal_view_existed=$value; seen_view_existed=1 ;;
      view_mounted) [[ ( $route_batch_journal_version == 2 || $route_batch_journal_version == 3 ) && $seen_view_mounted == 0 && ( $value == 0 || $value == 1 ) ]] || return 1; route_batch_journal_view_mounted=$value; seen_view_mounted=1 ;;
      domain)
        [[ $value =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ && -z ${seen_domains[$value]+x} ]] || return 1
        seen_domains[$value]=1
        route_batch_journal_domains+=("$value")
        ;;
      *) echo "unknown route batch journal field '$key' in $path" >&2; return 1 ;;
    esac
  done < "$path"
  [[ $seen_version == 1 && $seen_server == 1 && $seen_transaction == 1 && $seen_site == 1 && ${#route_batch_journal_domains[@]} -ge 2 && ${#route_batch_journal_domains[@]} -le 32 ]] || {
    echo "incomplete route batch journal: $path" >&2
    return 1
  }
  if [[ $route_batch_journal_version == 2 && ( $seen_view_existed != 1 || $seen_view_mounted != 1 ) ]]; then
    echo "incomplete Caddy view state in route batch journal: $path" >&2
    return 1
  fi
  if [[ $route_batch_journal_version == 3 && ( $seen_expected_count != 1 || $expected_count != "${#route_batch_journal_domains[@]}" ) ]]; then
    echo "route batch journal membership does not match its expected count: $path" >&2
    return 1
  fi
}

# This gate must run before every helper action, including migration, deletion,
# and maintenance actions that can activate the shared server configuration.
route_batch_journal_guard_action() {
  local directory=$1 server=$2 action=$3 transaction=${4:-} expected_owner=${5:-0} status
  if route_batch_journal_read "$directory" "$server" "$expected_owner"; then
    case $action in
      apply-staged)
        [[ $transaction == "$route_batch_journal_transaction" ]] && return 0
        ;;
      apply-batch|verify-batch|recover-batch)
        return 0
        ;;
    esac
    echo "an interrupted $server route batch is pending; action '$action' is refused until grouped recovery" >&2
    return 1
  else
    status=$?
  fi
  if (( status != 2 )); then
    echo "cannot safely inspect the $server route batch journal before action '$action'" >&2
    return 1
  fi
}

# Batch helpers reserve time for rollback before activation begins. The broker
# gives apply-batch 540 seconds: at most 180 seconds for inspection/staging,
# 180 for one service timeout plus route verification, and 180 for restoring
# and verifying the previous configuration. A slow staging pass stops before
# activation rather than consuming the recovery window.
route_batch_budget_begin() {
  local total=$1 activation=$2 recovery=$3
  [[ $total =~ ^[1-9][0-9]*$ && $activation =~ ^[1-9][0-9]*$ && $recovery =~ ^[1-9][0-9]*$ ]] || return 64
  (( activation + recovery <= total )) || return 64
  route_batch_budget_deadline=$((SECONDS + total))
  route_batch_budget_activation=$activation
  route_batch_budget_recovery=$recovery
  route_batch_phase_deadline=0
}

route_batch_budget_before_staging() {
  local remaining=$((route_batch_budget_deadline - SECONDS))
  (( remaining >= route_batch_budget_activation + route_batch_budget_recovery )) || {
    printf 'route batch stopped staging with %ss remaining; %ss activation and %ss recovery must remain\n' \
      "$remaining" "$route_batch_budget_activation" "$route_batch_budget_recovery" >&2
    return 1
  }
}

route_batch_budget_begin_activation() {
  route_batch_budget_before_staging || return 1
  route_batch_phase_deadline=$((SECONDS + route_batch_budget_activation))
}

route_batch_budget_begin_recovery() {
  if [[ ! ${route_batch_budget_deadline:-} =~ ^[1-9][0-9]*$ ]]; then
    route_batch_phase_deadline=0
    return 0
  fi
  route_batch_phase_deadline=$route_batch_budget_deadline
  (( route_batch_phase_deadline > SECONDS )) || {
    echo 'route batch recovery budget has expired; durable journal retained for startup reconciliation' >&2
    return 1
  }
}

route_batch_budget_phase_has_time() {
  local needed=$1
  [[ $needed =~ ^[0-9]+$ && $route_batch_phase_deadline =~ ^[1-9][0-9]*$ ]] || return 1
  (( route_batch_phase_deadline - SECONDS >= needed ))
}

route_batch_journal_begin() {
  local directory=$1 server=$2 transaction=$3 site=$4 owner_id=$5 group_id=$6 view_existed=$7 view_mounted=$8 temporary domain path
  local line_index=7
  local -A seen_domains=()
  local -a written_lines=()
  shift 8
  [[ $server == apache || $server == caddy ]] || return 64
  [[ $transaction =~ ^[0-9a-f]{32}$ && $site =~ ^[a-z0-9_-]{1,32}$ && ( $view_existed == 0 || $view_existed == 1 ) && ( $view_mounted == 0 || $view_mounted == 1 ) && $# -ge 2 && $# -le 32 ]] || return 64
  for domain in "$@"; do
    [[ $domain =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]] || return 64
    [[ -z ${seen_domains[$domain]+x} ]] || { echo "duplicate route batch member: $domain" >&2; return 64; }
    seen_domains[$domain]=1
  done
  install -d -m 0700 -o "$owner_id" -g "$group_id" -- "$directory" || return 1
  route_batch_journal_dir_safe "$directory" "$owner_id" || { echo "route batch journal directory is unsafe: $directory" >&2; return 1; }
  path=$(route_batch_journal_path "$directory" "$server")
  [[ ! -e $path && ! -L $path ]] || { echo "an earlier $server route batch needs reconciliation: $path" >&2; return 1; }
  for temporary in "$directory"/.stepanel-route-batch-"$server".*; do
    [[ -e $temporary || -L $temporary ]] || continue
    [[ -f $temporary && ! -L $temporary && $(stat -c '%u' -- "$temporary") == "$owner_id" ]] || { echo "unsafe stale route batch journal temporary: $temporary" >&2; return 1; }
    rm -f -- "$temporary" || return 1
  done
  temporary=$(mktemp "$directory/.stepanel-route-batch-$server.XXXXXX") || return 1
  if ! printf 'version=3\nexpected_count=%s\nwebserver=%s\ntransaction=%s\nsite=%s\nview_existed=%s\nview_mounted=%s\n' \
    "$#" "$server" "$transaction" "$site" "$view_existed" "$view_mounted" > "$temporary"; then
    rm -f -- "$temporary"
    echo "could not durably record route batch publication intent at $path" >&2
    return 1
  fi
  for domain in "$@"; do
    if ! printf 'domain=%s\n' "$domain" >> "$temporary"; then
      rm -f -- "$temporary"
      echo "could not durably record route batch publication intent at $path" >&2
      return 1
    fi
  done
  if ! mapfile -t written_lines < "$temporary" || (( ${#written_lines[@]} != $# + 7 )) ||
    [[ ${written_lines[0]:-} != version=3 || ${written_lines[1]:-} != "expected_count=$#" ||
       ${written_lines[2]:-} != "webserver=$server" || ${written_lines[3]:-} != "transaction=$transaction" ||
       ${written_lines[4]:-} != "site=$site" || ${written_lines[5]:-} != "view_existed=$view_existed" ||
       ${written_lines[6]:-} != "view_mounted=$view_mounted" ]]; then
    rm -f -- "$temporary"
    echo "route batch journal staging did not preserve its header and exact member count at $path" >&2
    return 1
  fi
  for domain in "$@"; do
    if [[ ${written_lines[$line_index]:-} != "domain=$domain" ]]; then
      rm -f -- "$temporary"
      echo "route batch journal staging did not preserve exact member $domain at $path" >&2
      return 1
    fi
    line_index=$((line_index + 1))
  done
  if ! chmod 0600 -- "$temporary" || ! chown "$owner_id:$group_id" -- "$temporary" || ! sync -- "$temporary" || ! mv -fT -- "$temporary" "$path" || ! sync -- "$directory"; then
    rm -f -- "$temporary"
    echo "could not durably record route batch publication intent at $path" >&2
    return 1
  fi
}

route_batch_journal_clear() {
  local directory=$1 server=$2 transaction=$3 owner_id=${4:-0} path
  route_batch_journal_read "$directory" "$server" "$owner_id" || return 1
  [[ $route_batch_journal_transaction == "$transaction" ]] || { echo 'route batch journal transaction changed before cleanup' >&2; return 1; }
  path=$(route_batch_journal_path "$directory" "$server")
  rm -f -- "$path" && sync -- "$directory"
}

# Remove only route files carrying this transaction's private marker. Any
# changed or unmarked file is left untouched and keeps the journal for review.
route_batch_journal_remove_routes() {
  local directory=$1 server=$2 route_root=$3 extension=$4 owner_id=${5:-0} transaction site domain path marker removed=0
  route_batch_journal_read "$directory" "$server" "$owner_id" || return 1
  transaction=$route_batch_journal_transaction
  site=$route_batch_journal_site
  marker="# StePanel Batch Transaction: $transaction"
  # Inspect the entire set before unlinking anything. A changed later member
  # must not make recovery delete earlier members and then stop at the conflict.
  for domain in "${route_batch_journal_domains[@]}"; do
    path="$route_root/site-${site}-${domain//./_}$extension"
    [[ -e $path || -L $path ]] || continue
    [[ -f $path && ! -L $path ]] || { echo "ambiguous route batch remnant; refusing to remove $path" >&2; return 1; }
    grep -Fxq -- "$marker" "$path" || { echo "route batch remnant changed; refusing to remove $path" >&2; return 1; }
  done
  # The caller serializes route writers. Revalidate immediately before each
  # unlink as a defense against external edits between preflight and removal.
  for domain in "${route_batch_journal_domains[@]}"; do
    path="$route_root/site-${site}-${domain//./_}$extension"
    [[ -e $path || -L $path ]] || continue
    if [[ ! -f $path || -L $path ]] || ! grep -Fxq -- "$marker" "$path"; then
      if (( removed )) && ! sync -- "$route_root"; then
        echo "could not sync already removed route batch members in $route_root; journal retained" >&2
      fi
      echo "route batch remnant changed after preflight; refusing to remove $path" >&2
      return 1
    fi
    if ! rm -f -- "$path"; then
      if ! sync -- "$route_root"; then
        echo "could not sync partial route batch cleanup in $route_root; journal retained" >&2
      fi
      echo "could not remove route batch remnant $path; journal retained" >&2
      return 1
    fi
    removed=1
  done
  sync -- "$route_root" || { echo "could not sync removed route batch members in $route_root; journal retained" >&2; return 1; }
}

# Return success only when every member is still present as a regular file
# tagged by this exact transaction. A complete staged set can be validated
# before service startup and then resolved by normal live-route reconciliation;
# deleting it before systemd starts would lose an activation that may already
# have succeeded before the host or broker stopped.
route_batch_journal_routes_owned() {
  local directory=$1 server=$2 route_root=$3 extension=$4 owner_id=${5:-0}
  local transaction site domain path marker
  route_batch_journal_read "$directory" "$server" "$owner_id" || return 1
  transaction=$route_batch_journal_transaction
  site=$route_batch_journal_site
  marker="# StePanel Batch Transaction: $transaction"
  for domain in "${route_batch_journal_domains[@]}"; do
    path="$route_root/site-${site}-${domain//./_}$extension"
    [[ -f $path && ! -L $path ]] || return 1
    grep -Fxq -- "$marker" "$path" || return 1
  done
}
