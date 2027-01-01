#!/usr/bin/env bash
# shellcheck disable=SC2154 # values are populated by route-batch-journal.sh
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
# shellcheck source=../deploy/lib/route-batch-journal.sh
source "$root/deploy/lib/route-batch-journal.sh"

SECONDS=100
route_batch_budget_begin 540 180 180 || { echo 'FAIL: could not initialize route batch phase budgets' >&2; exit 1; }
route_batch_budget_before_staging || { echo 'FAIL: initial route staging budget was unavailable' >&2; exit 1; }
SECONDS=280
route_batch_budget_before_staging || { echo 'FAIL: staging proceeded without the reserved activation and rollback budgets' >&2; exit 1; }
route_batch_budget_begin_activation || { echo 'FAIL: route activation budget did not start' >&2; exit 1; }
[[ $route_batch_phase_deadline == 460 ]] || { echo 'FAIL: activation phase deadline was not bounded' >&2; exit 1; }
SECONDS=281
if route_batch_budget_phase_has_time 180; then
  echo 'FAIL: activation phase was allowed to start with less than its declared budget' >&2
  exit 1
fi
route_batch_budget_begin_recovery || { echo 'FAIL: recovery reserve was not available' >&2; exit 1; }
route_batch_budget_phase_has_time 160 || { echo 'FAIL: recovery phase did not retain its reserved time' >&2; exit 1; }
SECONDS=641
if route_batch_budget_begin_recovery; then
  echo 'FAIL: expired route batch recovery deadline was accepted' >&2
  exit 1
fi
SECONDS=0
printf 'ok: route batches reserve separate bounded activation and recovery windows before publication\n'

journal_dir="$work/journals"
route_root="$work/routes"
mkdir -m 0755 "$route_root"
owner_id=$(id -u)
group_id=$(id -g)
domains=(one.example.test two.example.test three.example.test)
transaction=0123456789abcdef0123456789abcdef
route_batch_journal_begin "$journal_dir" caddy "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
route_batch_journal_read "$journal_dir" caddy "$owner_id"
[[ $route_batch_journal_transaction == "$transaction" && $route_batch_journal_site == demo && ${#route_batch_journal_domains[@]} == 3 && $route_batch_journal_view_existed == 0 && $route_batch_journal_view_mounted == 0 ]]
for action in delete migrate-legacy cache-sync; do
  if route_batch_journal_guard_action "$journal_dir" caddy "$action" '' "$owner_id" 2>"$work/guard-$action.err"; then
    echo "FAIL: Caddy $action bypassed the pending batch journal" >&2
    exit 1
  fi
  grep -Fq "action '$action' is refused" "$work/guard-$action.err"
done
route_batch_journal_guard_action "$journal_dir" caddy apply-batch '' "$owner_id"
route_batch_journal_guard_action "$journal_dir" caddy verify-batch '' "$owner_id"
route_batch_journal_guard_action "$journal_dir" caddy recover-batch '' "$owner_id"
route_batch_journal_guard_action "$journal_dir" caddy apply-staged "$transaction" "$owner_id"
if route_batch_journal_guard_action "$journal_dir" caddy apply-staged wrong-transaction "$owner_id" 2>/dev/null; then
  echo 'FAIL: staged Caddy routes accepted a mismatched transaction identity' >&2
  exit 1
fi
guard_line=$(grep -n 'route_batch_journal_guard_action "\$route_batch_journal_dir" caddy' "$root/deploy/integrations/stepanel-caddy-vhostctl" | cut -d: -f1)
for action_branch in 'if \[\[ \$action == delete \]\]' 'if \[\[ \$action == migrate-legacy \]\]' 'if \[\[ \$action == cache-sync \]\]'; do
  branch_line=$(grep -n "$action_branch" "$root/deploy/integrations/stepanel-caddy-vhostctl" | head -1 | cut -d: -f1)
  [[ $guard_line =~ ^[0-9]+$ && $branch_line =~ ^[0-9]+$ && $guard_line -lt $branch_line ]] || {
    echo "FAIL: Caddy journal guard does not precede action branch $action_branch" >&2
    exit 1
  }
done
[[ $guard_line =~ ^[0-9]+$ ]] || {
  echo 'FAIL: Caddy actions have no early route-batch journal guard' >&2
  exit 1
}
printf 'ok: every Caddy action is guarded before pending route batches can be mutated or reloaded\n'

for action in apply delete; do
  if route_batch_journal_guard_action "$journal_dir" caddy "$action" '' "$owner_id" 2>"$work/guard-caddy-proxy-$action.err"; then
    echo "FAIL: Caddy proxy $action bypassed the pending route batch journal" >&2
    exit 1
  fi
done
for helper in stepanel-proxyctl stepanel-certbot; do
  grep -Fq 'apache_lifecycle_route_batch_guard || exit 1' "$root/deploy/integrations/$helper" || {
    echo "FAIL: Apache helper $helper does not reject reloads while a route batch is pending" >&2
    exit 1
  }
done
grep -Fq 'route_batch_journal_guard_action /var/lib/ste-panel/route-batches caddy "$action"' \
  "$root/deploy/integrations/stepanel-caddy-proxyctl" || {
  echo 'FAIL: Caddy proxy apply/delete do not reject a pending route batch' >&2
  exit 1
}
grep -Fq 'apache_lifecycle_route_batch_guard || {' \
  "$root/deploy/integrations/stepanel-apache-lifecycle.sh" || {
  echo 'FAIL: Apache lifecycle reload does not check pending route batches' >&2
  exit 1
}
printf 'ok: proxy and certificate reload paths refuse incomplete route batches\n'
printf 'ok: route batch journal is atomically persisted with complete membership\n'

for domain in "${domains[@]}"; do
  printf '# Managed by StePanel. Manual changes will be replaced.\n# StePanel Batch Transaction: %s\n%s {\n}\n' "$transaction" "$domain" > "$route_root/site-demo-${domain//./_}.caddy"
done
route_batch_journal_routes_owned "$journal_dir" caddy "$route_root" .caddy "$owner_id"
rm -f -- "$route_root/site-demo-three_example_test.caddy"
if route_batch_journal_routes_owned "$journal_dir" caddy "$route_root" .caddy "$owner_id"; then
  echo 'FAIL: partial transaction-owned route set was mistaken for a complete batch' >&2
  exit 1
fi
printf 'ok: recovery distinguishes a complete transaction set from partial staging\n'
printf '# Managed by StePanel. Manual changes will be replaced.\n# StePanel Batch Transaction: %s\n%s {\n}\n' "$transaction" three.example.test > "$route_root/site-demo-three_example_test.caddy"
route_batch_journal_remove_routes "$journal_dir" caddy "$route_root" .caddy "$owner_id"
[[ ! -e $route_root/site-demo-one_example_test.caddy && ! -e $route_root/site-demo-two_example_test.caddy && ! -e $route_root/site-demo-three_example_test.caddy ]]
route_batch_journal_clear "$journal_dir" caddy "$transaction" "$owner_id"
[[ ! -e $journal_dir/caddy.pending ]]
printf 'ok: interrupted route publication removes only transaction-owned files and clears durably\n'

unsafe_journal_dir="$work/unsafe-journal-link"
ln -s "$journal_dir" "$unsafe_journal_dir"
if route_batch_journal_read "$unsafe_journal_dir" caddy "$owner_id"; then
  echo 'FAIL: symlinked route batch journal directory was trusted' >&2
  exit 1
fi
printf 'ok: recovery rejects a symlinked journal directory\n'

route_batch_journal_begin "$journal_dir" apache "$transaction" demo "$owner_id" "$group_id" 1 1 "${domains[@]}"
if route_batch_journal_guard_action "$journal_dir" apache apply-staged '' "$owner_id" 2>/dev/null; then
  echo 'FAIL: Apache reload path was accepted without a route-batch transaction identity' >&2
  exit 1
fi
route_batch_journal_guard_action "$journal_dir" apache apply-staged "$transaction" "$owner_id"
route_file="$route_root/site-demo-one_example_test.conf"
printf '# Managed by StePanel. Manual changes will be replaced.\n%s\n' "${domains[0]}" > "$route_file"
if route_batch_journal_remove_routes "$journal_dir" apache "$route_root" .conf "$owner_id"; then
  echo 'FAIL: changed route was removed despite a missing transaction identity marker' >&2
  exit 1
fi
[[ -f $route_file && -f $journal_dir/apache.pending ]]
printf 'ok: ambiguous route remnants and their journal are preserved for review\n'

# --- Publication failures must never leave a shorter journal that parses. ---
journal_case=0
fresh_journal_dir() {
  journal_case=$((journal_case + 1))
  dir="$work/journal-case-$journal_case"
}
assert_no_journal() {
  local dir=$1 server=$2 label=$3 status=0
  route_batch_journal_read "$dir" "$server" "$owner_id" 2>/dev/null || status=$?
  [[ $status == 2 ]] || { echo "FAIL: $label left a readable or unsafe $server journal (status $status)" >&2; exit 1; }
  if compgen -G "$dir/.stepanel-route-batch-$server.*" >/dev/null; then
    echo "FAIL: $label left a $server journal temporary behind" >&2
    exit 1
  fi
}
for server in apache caddy; do
  # A failed write of the record is reported and nothing is published.
  for target in 'version=3' one.example.test two.example.test three.example.test; do
    fresh_journal_dir
    if (
      printf() {
        if [[ "$*" == *"$target"* ]]; then return 1; fi
        builtin printf "$@"
      }
      route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
    ) 2>/dev/null; then
      echo "FAIL: $server journal begin succeeded after the write containing $target failed" >&2
      exit 1
    fi
    assert_no_journal "$dir" "$server" "failed write of $target"
  done
  # A silent short write (truncation at the header, first, middle or last
  # record) is caught by the read-back before the rename.
  for cut in 'webserver=' 'domain=one' 'domain=two' 'domain=three'; do
    fresh_journal_dir
    if (
      printf() {
        if [[ ${1:-} == '%s' && ${2:-} == version=3* ]]; then
          builtin printf '%s' "${2%%"$cut"*}"
          return 0
        fi
        builtin printf "$@"
      }
      route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
    ) 2>/dev/null; then
      echo "FAIL: $server journal begin published a record truncated before $cut" >&2
      exit 1
    fi
    assert_no_journal "$dir" "$server" "truncation before $cut"
  done
  # Invalid or duplicate input is refused before anything is written.
  fresh_journal_dir
  status=0
  route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 one.example.test two.example.test one.example.test 2>/dev/null || status=$?
  [[ $status == 64 ]] || { echo "FAIL: $server journal accepted duplicate domains (status $status)" >&2; exit 1; }
  [[ ! -e $dir ]] || { echo "FAIL: duplicate $server input touched the journal directory" >&2; exit 1; }
  status=0
  route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 one.example.test 'Bad_Domain' 2>/dev/null || status=$?
  [[ $status == 64 && ! -e $dir ]] || { echo "FAIL: $server journal accepted an invalid trailing domain (status $status)" >&2; exit 1; }
  # Boundary sizes: 2 and 32 members succeed, 1 and 33 are refused.
  for size in 2 32; do
    fresh_journal_dir
    members=()
    for ((i = 1; i <= size; i++)); do members+=("m$i.example.test"); done
    route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 "${members[@]}"
    route_batch_journal_read "$dir" "$server" "$owner_id"
    [[ "${route_batch_journal_domains[*]}" == "${members[*]}" ]] || { echo "FAIL: $server $size-member journal membership differs" >&2; exit 1; }
  done
  for size in 1 33; do
    fresh_journal_dir
    members=()
    for ((i = 1; i <= size; i++)); do members+=("m$i.example.test"); done
    status=0
    route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 "${members[@]}" 2>/dev/null || status=$?
    [[ $status == 64 ]] || { echo "FAIL: $server journal accepted $size members (status $status)" >&2; exit 1; }
  done
  # Directory sync failure after the rename: the record is visible, so it is
  # retained for recovery and the caller is told to stop.
  fresh_journal_dir
  if (
    sync() {
      if [[ ${2:-} == "$dir" ]]; then return 1; fi
      command sync "$@"
    }
    route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
  ) 2>/dev/null; then
    echo "FAIL: $server journal begin succeeded although the directory sync failed" >&2
    exit 1
  fi
  route_batch_journal_read "$dir" "$server" "$owner_id"
  [[ "${route_batch_journal_domains[*]}" == "${domains[*]}" ]] || { echo "FAIL: $server visible journal was not retained after directory sync failure" >&2; exit 1; }
done
printf 'ok: journal write failures, truncation, duplicates and sync failures never publish a partial batch (apache, caddy)\n'

# --- Cleanup inspects every present member before removing any. ---
write_owned_route() {
  printf '# Managed by StePanel. Manual changes will be replaced.\n# StePanel Batch Transaction: %s\n%s {\n}\n' "$transaction" "$2" > "$1"
}
for server in apache caddy; do
  if [[ $server == apache ]]; then extension=.conf; else extension=.caddy; fi
  for conflict in 0 1 2; do
    for absent in none 0 1 2; do
      [[ $absent != "$conflict" ]] || continue
      fresh_journal_dir
      roots="$work/routes-$journal_case"
      mkdir -m 0755 "$roots"
      route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
      for index in 0 1 2; do
        [[ $absent != "$index" ]] || continue
        path="$roots/site-demo-${domains[$index]//./_}$extension"
        if [[ $index == "$conflict" ]]; then
          printf '# Managed by StePanel. Manual changes will be replaced.\n%s {\n}\n' "${domains[$index]}" > "$path"
        else
          write_owned_route "$path" "${domains[$index]}"
        fi
      done
      if route_batch_journal_remove_routes "$dir" "$server" "$roots" "$extension" "$owner_id" 2>/dev/null; then
        echo "FAIL: $server cleanup succeeded with a changed member at position $conflict" >&2
        exit 1
      fi
      for index in 0 1 2; do
        [[ $absent != "$index" ]] || continue
        [[ -f $roots/site-demo-${domains[$index]//./_}$extension ]] || {
          echo "FAIL: $server cleanup removed member $index before finding the conflict at position $conflict (absent: $absent)" >&2
          exit 1
        }
      done
      [[ -f $dir/$server.pending ]] || { echo "FAIL: $server cleanup dropped the journal on ambiguity" >&2; exit 1; }
    done
  done
  # Missing members of an interrupted batch are tolerated.
  fresh_journal_dir
  roots="$work/routes-$journal_case"
  mkdir -m 0755 "$roots"
  route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
  write_owned_route "$roots/site-demo-two_example_test$extension" two.example.test
  route_batch_journal_remove_routes "$dir" "$server" "$roots" "$extension" "$owner_id"
  [[ ! -e $roots/site-demo-two_example_test$extension && -f $dir/$server.pending ]]
  # A member replaced between the inspection and removal passes stops cleanup.
  fresh_journal_dir
  roots="$work/routes-$journal_case"
  mkdir -m 0755 "$roots"
  route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
  for domain in "${domains[@]}"; do write_owned_route "$roots/site-demo-${domain//./_}$extension" "$domain"; done
  if (
    grep_calls=0
    grep() {
      grep_calls=$((grep_calls + 1))
      # Calls 1-3 are the inspection pass; call 4 revalidates member one.
      if (( grep_calls == 4 )); then
        printf 'replaced\n' > "$roots/site-demo-three_example_test$extension"
      fi
      command grep "$@"
    }
    route_batch_journal_remove_routes "$dir" "$server" "$roots" "$extension" "$owner_id"
  ) 2>/dev/null; then
    echo "FAIL: $server cleanup removed a member replaced between passes" >&2
    exit 1
  fi
  [[ -f $roots/site-demo-three_example_test$extension && -f $dir/$server.pending ]] || { echo "FAIL: $server replaced member or journal was not preserved" >&2; exit 1; }
  # A failed second unlink still syncs the directory and keeps the journal.
  fresh_journal_dir
  roots="$work/routes-$journal_case"
  mkdir -m 0755 "$roots"
  route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
  for domain in "${domains[@]}"; do write_owned_route "$roots/site-demo-${domain//./_}$extension" "$domain"; done
  synced="$work/synced-$journal_case"
  if (
    rm() {
      if [[ ${3:-} == *two_example_test* ]]; then return 1; fi
      command rm "$@"
    }
    sync() {
      [[ ${2:-} != "$roots" ]] || : > "$synced"
      command sync "$@"
    }
    route_batch_journal_remove_routes "$dir" "$server" "$roots" "$extension" "$owner_id"
  ) 2>/dev/null; then
    echo "FAIL: $server cleanup reported success after a failed unlink" >&2
    exit 1
  fi
  [[ -f $synced ]] || { echo "FAIL: $server cleanup did not sync the route directory after a partial failure" >&2; exit 1; }
  [[ ! -e $roots/site-demo-one_example_test$extension && -f $roots/site-demo-two_example_test$extension && -f $dir/$server.pending ]] || {
    echo "FAIL: $server partial unlink failure left an unexpected file or journal state" >&2
    exit 1
  }
done
printf 'ok: route cleanup preserves the whole set on visible ambiguity and keeps the journal through failures (apache, caddy)\n'

# Published version 3 records are self-checking: a record damaged after
# publication is refused by the reader, so no recovery action (cleanup,
# reload or clearance) can run against a smaller group.
journal_lines_except() { # FILE LINE-NUMBER: drop one line
  sed -i "${2}d" "$1"
}
for server in apache caddy; do
  if [[ $server == apache ]]; then extension=.conf; else extension=.caddy; fi
  for size in 2 3 32; do
    members=()
    for ((i = 1; i <= size; i++)); do members+=("m$i.example.test"); done
    for damage in last-member middle-member duplicate unterminated end-marker count; do
      fresh_journal_dir
      route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 "${members[@]}" ||
        { echo "FAIL: $server $size-member journal could not be written" >&2; exit 1; }
      path=$(route_batch_journal_path "$dir" "$server")
      header=7 # version, webserver, transaction, site, view_existed, view_mounted, domains
      case $damage in
        last-member) journal_lines_except "$path" $((header + size)) ;;
        middle-member) journal_lines_except "$path" $((header + (size + 1) / 2)) ;;
        duplicate) sed -i "$((header + 1))p" "$path" ;;
        unterminated) truncate -s -1 "$path" ;;
        end-marker) journal_lines_except "$path" $((header + size + 1)) ;;
        count) sed -i "s/^domains=.*/domains=$((size - 1))/" "$path"; journal_lines_except "$path" $((header + size)) ;;
      esac
      # A consistent rewrite of the count and membership is not detectable by
      # the record itself; the marker cross-check below must still stop it.
      if [[ $damage != count ]]; then
        status=0
        route_batch_journal_read "$dir" "$server" "$owner_id" 2>/dev/null || status=$?
        [[ $status == 1 ]] || { echo "FAIL: $server accepted a $size-member journal with $damage damage (status $status)" >&2; exit 1; }
      fi
      # Cleanup and clearance refuse the damaged record and keep it.
      roots="$work/routes-damaged-$journal_case"
      mkdir -m 0755 "$roots"
      for domain in "${members[@]}"; do write_owned_route "$roots/site-demo-${domain//./_}$extension" "$domain"; done
      if route_batch_journal_remove_routes "$dir" "$server" "$roots" "$extension" "$owner_id" 2>/dev/null ||
         { [[ $damage != count ]] && route_batch_journal_clear "$dir" "$server" "$transaction" "$owner_id" 2>/dev/null; }; then
        echo "FAIL: $server recovery acted on a $size-member journal with $damage damage" >&2
        exit 1
      fi
      [[ -f $path && $(find "$roots" -type f | wc -l) == "$size" ]] || { echo "FAIL: $server $damage damage changed routes or journal" >&2; exit 1; }
    done
  done
done
printf 'ok: damaged version 3 journals are refused before cleanup or clearance (2, 3 and 32 members; apache, caddy)\n'

# Records from earlier releases still parse; their membership is checked
# against the route files that carry the transaction marker.
for server in apache caddy; do
  if [[ $server == apache ]]; then extension=.conf; else extension=.caddy; fi
  for version in 1 2; do
    fresh_journal_dir
    mkdir -m 0700 "$dir"
    path=$(route_batch_journal_path "$dir" "$server")
    {
      printf 'version=%s\nwebserver=%s\ntransaction=%s\nsite=demo\n' "$version" "$server" "$transaction"
      [[ $version == 1 ]] || printf 'view_existed=0\nview_mounted=0\n'
      printf 'domain=one.example.test\ndomain=two.example.test\n'
    } > "$path"
    chmod 0600 "$path"
    route_batch_journal_read "$dir" "$server" "$owner_id" || { echo "FAIL: intact $server version $version journal was refused" >&2; exit 1; }
    [[ $route_batch_journal_legacy == 1 && ${#route_batch_journal_domains[@]} == 2 ]] || { echo "FAIL: $server version $version journal was read incorrectly" >&2; exit 1; }
    roots="$work/routes-legacy-$journal_case"
    mkdir -m 0755 "$roots"
    for domain in one.example.test two.example.test three.example.test; do
      write_owned_route "$roots/site-demo-${domain//./_}$extension" "$domain"
    done
    # The journal lost three.example.test: recovery stops for review.
    if route_batch_journal_routes_owned "$dir" "$server" "$roots" "$extension" "$owner_id" 2>/dev/null ||
       route_batch_journal_remove_routes "$dir" "$server" "$roots" "$extension" "$owner_id" 2>"$work/legacy.err"; then
      echo "FAIL: $server version $version recovery ignored a marked route missing from the journal" >&2
      exit 1
    fi
    grep -Fq 'does not list' "$work/legacy.err" || { echo "FAIL: $server missing-member diagnostic was not reported" >&2; exit 1; }
    [[ $(find "$roots" -type f | wc -l) == 3 && -f $path ]] || { echo "FAIL: $server legacy review stop changed files" >&2; exit 1; }
    # Once the complete set is listed, legacy cleanup proceeds normally.
    rm -f -- "$roots/site-demo-three_example_test$extension"
    route_batch_journal_remove_routes "$dir" "$server" "$roots" "$extension" "$owner_id" || { echo "FAIL: intact $server version $version cleanup failed" >&2; exit 1; }
    [[ $(find "$roots" -type f | wc -l) == 0 ]] || { echo "FAIL: $server version $version cleanup left routes" >&2; exit 1; }
  done
done
printf 'ok: legacy version 1 and 2 journals still recover and stop for review when a marked route is unlisted (apache, caddy)\n'

# --- A failed inspection is never read as "nothing unlisted". ---
# write_journal VERSION: a two-member record, in the format of that release.
write_journal() {
  if [[ $1 == 3 ]]; then
    route_batch_journal_begin "$dir" "$server" "$transaction" demo "$owner_id" "$group_id" 1 1 one.example.test two.example.test
    return
  fi
  mkdir -m 0700 "$dir"
  {
    printf 'version=%s\nwebserver=%s\ntransaction=%s\nsite=demo\n' "$1" "$server" "$transaction"
    [[ $1 == 1 ]] || printf 'view_existed=1\nview_mounted=1\n'
    printf 'domain=one.example.test\ndomain=two.example.test\n'
  } > "$dir/$server.pending"
  chmod 0600 "$dir/$server.pending"
}
inject_scan_failure() {
  case $1 in
    'scan fails at once') find() { return 1; } ;;
    'scan fails after partial output') find() { command find "$1" -name '*one_example*' -print0; return 1; } ;;
    'scan dies without a status') find() { exit 0; } ;;
    'unlisted candidate is unreadable')
      # The scan reads every candidate in one call; single-member checks pass.
      grep() { if (( $# > 4 )); then command grep "$@"; return 2; fi; command grep "$@"; } ;;
  esac
}
for server in apache caddy; do
  if [[ $server == apache ]]; then extension=.conf; else extension=.caddy; fi
  for version in 1 2 3; do
    for failure in 'scan fails at once' 'scan fails after partial output' 'scan dies without a status' 'unlisted candidate is unreadable'; do
      fresh_journal_dir
      write_journal "$version"
      roots="$work/routes-scan-$journal_case"
      mkdir -m 0755 "$roots"
      for name in one two; do write_owned_route "$roots/site-demo-${name}_example_test$extension" "$name.example.test"; done
      status=0
      (inject_scan_failure "$failure"; route_batch_journal_remove_routes "$dir" "$server" "$roots" "$extension" "$owner_id") 2>/dev/null || status=$?
      [[ $status == 1 && $(command find "$roots" -type f | wc -l) == 2 && -f $dir/$server.pending ]] || {
        echo "FAIL: $server version $version cleanup acted although the $failure (status $status)" >&2; exit 1; }
      status=0
      (inject_scan_failure "$failure"; route_batch_journal_routes_owned "$dir" "$server" "$roots" "$extension" "$owner_id") 2>/dev/null || status=$?
      [[ $status == 2 ]] || { echo "FAIL: $server version $version reported a set as inspected although the $failure (status $status)" >&2; exit 1; }
    done
    # Healthy scans with other sites' files, and with no candidate at all.
    printf 'other.example.test {\n}\n' > "$roots/site-demo-other_example_test$extension"
    route_batch_journal_routes_owned "$dir" "$server" "$roots" "$extension" "$owner_id" || { echo "FAIL: $server version $version refused a healthy complete set" >&2; exit 1; }
    route_batch_journal_remove_routes "$dir" "$server" "$roots" "$extension" "$owner_id"
    [[ $(command find "$roots" -type f | wc -l) == 1 ]] || { echo "FAIL: $server version $version cleanup removed the wrong files" >&2; exit 1; }
    route_batch_journal_remove_routes "$dir" "$server" "$roots" "$extension" "$owner_id" || { echo "FAIL: $server version $version refused a scan without a match" >&2; exit 1; }
    rm -f -- "${roots:?}"/*
    route_batch_journal_remove_routes "$dir" "$server" "$roots" "$extension" "$owner_id" || { echo "FAIL: $server version $version refused an empty route directory" >&2; exit 1; }
  done
done
printf 'ok: a failed or partial route scan removes nothing and is not an incomplete set (versions 1-3; apache, caddy)\n'

# --- The same failure, once, at each helper's startup recovery. The retained
# batch is complete and may be live: nothing may be removed, reloaded or cleared. ---
for server in apache caddy; do
  if [[ $server == apache ]]; then
    extension=.conf helper=stepanel-vhostctl function=apache_recover_pending_batch
  else
    extension=.caddy helper=stepanel-caddy-vhostctl function=caddy_recover_pending_batch
  fi
  recovery=$(sed -n "/^$function() {/,/^}/p" "$root/deploy/integrations/$helper")
  [[ -n $recovery ]] || { echo "FAIL: could not extract $function" >&2; exit 1; }
  for version in 1 2 3; do
    fresh_journal_dir
    write_journal "$version"
    roots="$work/routes-startup-$journal_case"
    mkdir -m 0755 "$roots"
    for name in one two; do write_owned_route "$roots/site-demo-${name}_example_test$extension" "$name.example.test"; done
    actions="$work/actions-$journal_case"
    : > "$actions"
    status=0
    (
      eval "$recovery"
      # shellcheck disable=SC2034 # read by the extracted function
      route_batch_journal_dir=$dir config_root=$roots service=caddy
      # Journals are root-owned in production; use the test's owner.
      # The name must differ from the library's own local owner_id.
      journal_owner=$owner_id
      eval "original_$(declare -f route_batch_journal_read)"
      route_batch_journal_read() { original_route_batch_journal_read "$1" "$2" "$journal_owner"; }
      for action in apache_test apache_lifecycle_snapshot apache_lifecycle_reload apache_lifecycle_recover caddy systemctl validate_and_activate_caddy caddy_cleanup_interrupted_batch_view route_batch_journal_clear; do
        eval "$action() { echo $action >> '$actions'; }"
      done
      find() {
        if [[ ! -e $actions.failed ]]; then : > "$actions.failed"; return 1; fi
        command find "$@"
      }
      root=$roots
      "$function"
    ) 2>"$work/startup.err" || status=$?
    [[ $status == 1 && ! -s $actions && -e $actions.failed && $(command find "$roots" -type f | wc -l) == 2 && -f $dir/$server.pending ]] || {
      echo "FAIL: $server version $version startup recovery acted after a failed inspection (status $status; $(tr '\n' ' ' < "$actions"))" >&2
      exit 1
    }
    grep -Fq 'could not inspect the interrupted' "$work/startup.err" || { echo "FAIL: $server startup recovery did not report the failed inspection" >&2; exit 1; }
  done
done
printf 'ok: startup recovery keeps a complete batch when its inspection fails once (versions 1-3; apache, caddy)\n'
