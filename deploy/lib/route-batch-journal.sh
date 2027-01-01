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
  local seen_version=0 seen_server=0 seen_transaction=0 seen_site=0
  local seen_view_existed=0 seen_view_mounted=0 seen_count=0 seen_end=0 expected_count=0 terminated=1
  local domain
  local -A seen_domains=()
  route_batch_journal_transaction=''
  route_batch_journal_site=''
  route_batch_journal_domains=()
  route_batch_journal_view_existed=1
  route_batch_journal_view_mounted=1
  route_batch_journal_version=0
  route_batch_journal_legacy=0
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
  while IFS= read -r line || { [[ -n $line ]] && terminated=0; }; do
    [[ $line == *=* ]] || { echo "malformed route batch journal: $path" >&2; return 1; }
    # Version 3 ends with a completion marker; nothing may follow it.
    [[ $seen_end == 0 ]] || { echo "route batch journal has data after its completion marker: $path" >&2; return 1; }
    key=${line%%=*}
    value=${line#*=}
    case $key in
      version) [[ $seen_version == 0 && ( $value == 1 || $value == 2 || $value == 3 ) ]] || return 1; seen_version=1; route_batch_journal_version=$value ;;
      webserver) [[ $seen_server == 0 && $value == "$server" ]] || return 1; seen_server=1 ;;
      transaction) [[ $seen_transaction == 0 && $value =~ ^[0-9a-f]{32}$ ]] || return 1; route_batch_journal_transaction=$value; seen_transaction=1 ;;
      site) [[ $seen_site == 0 && $value =~ ^[a-z0-9_-]{1,32}$ ]] || return 1; route_batch_journal_site=$value; seen_site=1 ;;
      view_existed) [[ $route_batch_journal_version -ge 2 && $seen_view_existed == 0 && ( $value == 0 || $value == 1 ) ]] || return 1; route_batch_journal_view_existed=$value; seen_view_existed=1 ;;
      view_mounted) [[ $route_batch_journal_version -ge 2 && $seen_view_mounted == 0 && ( $value == 0 || $value == 1 ) ]] || return 1; route_batch_journal_view_mounted=$value; seen_view_mounted=1 ;;
      domains) [[ $route_batch_journal_version == 3 && $seen_count == 0 && ${#route_batch_journal_domains[@]} == 0 && $value =~ ^[1-9][0-9]?$ ]] || return 1; expected_count=$value; seen_count=1 ;;
      end) [[ $route_batch_journal_version == 3 && $seen_transaction == 1 && $value == "$route_batch_journal_transaction" ]] || return 1; seen_end=1 ;;
      domain)
        [[ $route_batch_journal_version != 3 || $seen_count == 1 ]] || return 1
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
  if [[ $route_batch_journal_version -ge 2 && ( $seen_view_existed != 1 || $seen_view_mounted != 1 ) ]]; then
    echo "incomplete Caddy view state in route batch journal: $path" >&2
    return 1
  fi
  # Version 3 is self-checking: an independent member count and a final,
  # newline-terminated completion marker naming the transaction. A record that
  # lost any line (first, middle or last member, or the marker) is refused
  # before recovery acts on it instead of yielding a smaller valid group.
  if [[ $route_batch_journal_version == 3 ]]; then
    [[ $seen_count == 1 && $seen_end == 1 && $terminated == 1 && $expected_count == "${#route_batch_journal_domains[@]}" ]] || {
      echo "damaged route batch journal (member count or completion marker does not match): $path" >&2
      return 1
    }
  else
    # Records from earlier releases carry no member count; recovery must
    # cross-check them against the route files that carry the transaction
    # marker (route_batch_journal_membership_complete).
    route_batch_journal_legacy=1
  fi
}

# Every staged route file carries its transaction's private marker, which is
# durable intent independent of the journal. Refuse recovery when any file in
# the route root carries this transaction's marker but is not a journal member:
# the journal has lost a member and acting on it would strand that route.
#
# An unreadable directory or file is not evidence that nothing is unlisted, so
# a failed or partial inspection also refuses. Each producer appends its exit
# status as a final NUL-terminated record: process substitution hides it, and
# a producer that died early leaves no status at all.
route_batch_journal_membership_complete() {
  local route_root=$1 extension=$2 marker path domain status
  local -a candidates=() marked=()
  local -A listed=()
  marker="# StePanel Batch Transaction: $route_batch_journal_transaction"
  for domain in "${route_batch_journal_domains[@]}"; do
    listed["$route_root/site-${route_batch_journal_site}-${domain//./_}$extension"]=1
  done
  mapfile -d '' -t candidates < <(
    status=0
    find "$route_root" -maxdepth 1 -type f -name "site-${route_batch_journal_site}-*$extension" -print0 || status=$?
    printf 'status=%s\0' "$status"
  )
  if (( ${#candidates[@]} == 0 )) || [[ ${candidates[-1]} != status=0 ]]; then
    echo "could not list the route files in $route_root; stopping before any recovery action" >&2
    return 1
  fi
  unset 'candidates[-1]'
  (( ${#candidates[@]} > 0 )) || return 0
  # grep exits 1 when no file matches and above 1 when any file is unreadable.
  mapfile -d '' -t marked < <(
    status=0
    grep -lZFx -- "$marker" "${candidates[@]}" || status=$?
    printf 'status=%s\0' "$status"
  )
  if (( ${#marked[@]} == 0 )) || [[ ${marked[-1]} != status=[01] ]]; then
    echo "could not read every route file in $route_root; stopping before any recovery action" >&2
    return 1
  fi
  unset 'marked[-1]'
  for path in "${marked[@]}"; do
    [[ -n ${listed[$path]+x} ]] && continue
    echo "route batch journal does not list $path, which carries transaction $route_batch_journal_transaction; stopping for review before any recovery action" >&2
    return 1
  done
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

# Publish the grouped-route intent only after every requested member has been
# validated and the complete record has been written, read back and synced. A
# failed write must never leave a shorter list that still parses: recovery
# would then overlook a route that staging later publishes. The bytes are
# compared before the rename and the published membership is compared with the
# request afterwards, so the caller never stages against a mismatched journal.
route_batch_journal_begin() {
  local directory=$1 server=$2 transaction=$3 site=$4 owner_id=$5 group_id=$6 view_existed=$7 view_mounted=$8
  local temporary domain path content written index
  local -A requested=()
  shift 8
  [[ $server == apache || $server == caddy ]] || return 64
  [[ $transaction =~ ^[0-9a-f]{32}$ && $site =~ ^[a-z0-9_-]{1,32}$ && ( $view_existed == 0 || $view_existed == 1 ) && ( $view_mounted == 0 || $view_mounted == 1 ) && $# -ge 2 && $# -le 32 ]] || return 64
  for domain in "$@"; do
    [[ $domain =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]] || { echo "invalid route batch domain: $domain" >&2; return 64; }
    [[ -z ${requested[$domain]+x} ]] || { echo "duplicate route batch domain: $domain" >&2; return 64; }
    requested[$domain]=1
  done
  content="version=3"$'\n'"webserver=$server"$'\n'"transaction=$transaction"$'\n'"site=$site"$'\n'"view_existed=$view_existed"$'\n'"view_mounted=$view_mounted"$'\n'"domains=$#"$'\n'
  for domain in "$@"; do
    content+="domain=$domain"$'\n'
  done
  content+="end=$transaction"$'\n'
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
  # Each step is checked explicitly: callers invoke this helper in a
  # conditional, where errexit is suspended and a compound command reports only
  # its final status.
  if ! printf '%s' "$content" > "$temporary"; then
    rm -f -- "$temporary" # best-effort: the unpublished temporary is retried and swept by the next begin
    echo "could not durably record route batch publication intent at $path" >&2
    return 1
  fi
  # Command substitution drops the trailing newline; append a sentinel so the
  # comparison covers every byte, including a truncated final record.
  written=$(cat -- "$temporary" && printf x) || written=''
  if [[ $written != "${content}x" ]]; then
    rm -f -- "$temporary" # best-effort: the unpublished temporary is retried and swept by the next begin
    echo "route batch journal did not read back as written; refusing to publish $path" >&2
    return 1
  fi
  if ! chmod 0600 -- "$temporary" || ! chown "$owner_id:$group_id" -- "$temporary" || ! sync -- "$temporary" || ! mv -fT -- "$temporary" "$path"; then
    rm -f -- "$temporary" # best-effort: the unpublished temporary is retried and swept by the next begin
    echo "could not durably record route batch publication intent at $path" >&2
    return 1
  fi
  # From here the record is visible. If it cannot be made durable or does not
  # match the request, keep it for grouped recovery and stop: no route file has
  # been created yet, so recovery has nothing to remove and clears it.
  if ! sync -- "$directory"; then
    echo "route batch journal $path is visible but its directory could not be synced; stopping before staging" >&2
    return 1
  fi
  route_batch_journal_read "$directory" "$server" "$owner_id" || {
    echo "published route batch journal $path could not be read back; stopping before staging" >&2
    return 1
  }
  [[ $route_batch_journal_transaction == "$transaction" && $route_batch_journal_site == "$site" && ${#route_batch_journal_domains[@]} == "$#" ]] || {
    echo "published route batch journal $path does not match the requested batch; stopping before staging" >&2
    return 1
  }
  index=0
  for domain in "$@"; do
    [[ ${route_batch_journal_domains[$index]} == "$domain" ]] || {
      echo "published route batch journal $path does not match the requested batch; stopping before staging" >&2
      return 1
    }
    index=$((index + 1))
  done
}

route_batch_journal_clear() {
  local directory=$1 server=$2 transaction=$3 owner_id=${4:-0} path
  route_batch_journal_read "$directory" "$server" "$owner_id" || return 1
  [[ $route_batch_journal_transaction == "$transaction" ]] || { echo 'route batch journal transaction changed before cleanup' >&2; return 1; }
  path=$(route_batch_journal_path "$directory" "$server")
  rm -f -- "$path" && sync -- "$directory"
}

# Remove only route files carrying this transaction's private marker.
#
# Recovery contract: the set is removed whole or not at all when ambiguity is
# visible at entry. Every present member is inspected before anything is
# unlinked; one changed, unmarked or non-regular member preserves the entire set
# and the journal for review. Members absent at entry are an interrupted batch
# and are skipped. Ownership is revalidated immediately before each unlink (the
# caller holds the writer lock, so a change between passes is an operator edit
# that also stops removal). The journal survives every failure, and the route
# directory is synced even after a partial I/O failure so the files already
# removed are durably gone.
route_batch_journal_remove_routes() {
  local directory=$1 server=$2 route_root=$3 extension=$4 owner_id=${5:-0} transaction site domain path marker failed=0
  local -a present=()
  route_batch_journal_read "$directory" "$server" "$owner_id" || return 1
  route_batch_journal_membership_complete "$route_root" "$extension" || return 1
  transaction=$route_batch_journal_transaction
  site=$route_batch_journal_site
  marker="# StePanel Batch Transaction: $transaction"
  for domain in "${route_batch_journal_domains[@]}"; do
    path="$route_root/site-${site}-${domain//./_}$extension"
    [[ -e $path || -L $path ]] || continue
    [[ -f $path && ! -L $path ]] || { echo "ambiguous route batch remnant; refusing to remove any member of the batch ($path)" >&2; return 1; }
    grep -Fxq -- "$marker" "$path" || { echo "route batch remnant changed; refusing to remove any member of the batch ($path)" >&2; return 1; }
    present+=("$path")
  done
  for path in "${present[@]}"; do
    if [[ ! -e $path && ! -L $path ]]; then continue; fi
    if [[ ! -f $path || -L $path ]] || ! grep -Fxq -- "$marker" "$path"; then
      echo "route batch remnant changed during cleanup; refusing to remove $path" >&2
      failed=1
      break
    fi
    if ! rm -f -- "$path"; then
      echo "could not remove route batch remnant $path" >&2
      failed=1
      break
    fi
  done
  if ! sync -- "$route_root"; then
    echo "could not sync route directory after removing batch remnants: $route_root" >&2
    return 1
  fi
  (( failed == 0 ))
}

# Return success only when every member is still present as a regular file
# tagged by this exact transaction. A complete staged set can be validated
# before service startup and then resolved by normal live-route reconciliation;
# deleting it before systemd starts would lose an activation that may already
# have succeeded before the host or broker stopped.
#
# Returns 1 when the inspected set is not complete and 2 when it could not be
# inspected. Callers must stop on 2: treating it as an incomplete set would
# remove a batch that may be complete and live.
route_batch_journal_routes_owned() {
  local directory=$1 server=$2 route_root=$3 extension=$4 owner_id=${5:-0}
  local transaction site domain path marker status
  route_batch_journal_read "$directory" "$server" "$owner_id" || return 2
  route_batch_journal_membership_complete "$route_root" "$extension" || return 2
  transaction=$route_batch_journal_transaction
  site=$route_batch_journal_site
  marker="# StePanel Batch Transaction: $transaction"
  for domain in "${route_batch_journal_domains[@]}"; do
    path="$route_root/site-${site}-${domain//./_}$extension"
    [[ -f $path && ! -L $path ]] || return 1
    status=0
    grep -Fxq -- "$marker" "$path" || status=$?
    (( status <= 1 )) || { echo "could not read route batch member $path" >&2; return 2; }
    (( status == 0 )) || return 1
  done
}
