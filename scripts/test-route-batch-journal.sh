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
[[ $route_batch_journal_transaction == "$transaction" && $route_batch_journal_site == demo && ${#route_batch_journal_domains[@]} == 3 && $route_batch_journal_view_existed == 0 && $route_batch_journal_view_mounted == 0 && $route_batch_journal_version == 3 ]]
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

# A failed header or domain record write must not be masked by a later
# successful printf in the same journal writer. The helper is exercised in a
# subshell so the printf fault injection cannot affect the remainder of this
# contract test.
for fail_write in 1 2 3 4; do
  failure_dir="$work/journal-write-failure-$fail_write"
  mkdir -m 0700 "$failure_dir"
  if (
    journal_domain_calls=0
    printf() {
      if [[ ${1:-} == version=* ]] && (( fail_write == 1 )); then
        return 1
      fi
      if [[ ${1:-} == 'domain=%s\n' ]]; then
        journal_domain_calls=$((journal_domain_calls + 1))
        if (( journal_domain_calls + 1 == fail_write )); then
          return 1
        fi
      fi
      builtin printf "$@"
    }
    route_batch_journal_begin "$failure_dir" apache "$transaction" demo "$owner_id" "$group_id" 0 0 \
      one.example.test two.example.test three.example.test
  ); then
    echo "FAIL: route journal write failure at record $fail_write was reported as success" >&2
    exit 1
  fi
  [[ ! -e $failure_dir/apache.pending ]] || {
    echo "FAIL: incomplete route journal was published after write failure at record $fail_write" >&2
    exit 1
  }
  [[ -z $(find "$failure_dir" -mindepth 1 -maxdepth 1 -print -quit) ]] || {
    echo "FAIL: temporary route journal remained after write failure at record $fail_write" >&2
    exit 1
  }
done
printf 'ok: failed route journal header and member writes abort without publishing partial state\n'

duplicate_dir="$work/journal-duplicate"
mkdir -m 0700 "$duplicate_dir"
if route_batch_journal_begin "$duplicate_dir" apache "$transaction" demo "$owner_id" "$group_id" 0 0 \
  one.example.test two.example.test one.example.test 2>/dev/null; then
  echo 'FAIL: duplicate route batch members were accepted' >&2
  exit 1
fi
[[ ! -e $duplicate_dir/apache.pending && -z $(find "$duplicate_dir" -mindepth 1 -maxdepth 1 -print -quit) ]] || {
  echo 'FAIL: duplicate route batch input created journal state' >&2
  exit 1
}
printf 'ok: duplicate route batch members are rejected before journal publication\n'

for member_count in 2 32; do
  count_dir="$work/journal-count-$member_count"
  mkdir -m 0700 "$count_dir"
  count_domains=()
  for (( index = 0; index < member_count; index++ )); do count_domains+=("route-$index.example.test"); done
  route_batch_journal_begin "$count_dir" apache "$transaction" demo "$owner_id" "$group_id" 0 0 "${count_domains[@]}"
  route_batch_journal_read "$count_dir" apache "$owner_id"
  [[ ${#route_batch_journal_domains[@]} == "$member_count" ]] || {
    echo "FAIL: journal member count ${#route_batch_journal_domains[@]} != $member_count" >&2
    exit 1
  }
done
printf 'ok: versioned route journals preserve exact membership for 2 and 32 members\n'

for legacy_version in 1 2; do
  legacy_dir="$work/journal-legacy-$legacy_version"
  mkdir -m 0700 "$legacy_dir"
  {
    printf 'version=%s\nwebserver=apache\ntransaction=%s\nsite=demo\n' "$legacy_version" "$transaction"
    if [[ $legacy_version == 2 ]]; then printf 'view_existed=1\nview_mounted=0\n'; fi
    printf 'domain=one.example.test\ndomain=two.example.test\n'
  } > "$legacy_dir/apache.pending"
  chmod 0600 "$legacy_dir/apache.pending"
  chown "$owner_id:$group_id" "$legacy_dir/apache.pending"
  route_batch_journal_read "$legacy_dir" apache "$owner_id"
  [[ $route_batch_journal_version == "$legacy_version" && ${#route_batch_journal_domains[@]} == 2 ]] || {
    echo "FAIL: legacy version $legacy_version journal did not recover" >&2
    exit 1
  }
done
printf 'ok: valid version 1 and version 2 journals remain recoverable\n'

truncated_dir="$work/journal-truncated"
mkdir -m 0700 "$truncated_dir"
route_batch_journal_begin "$truncated_dir" caddy "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
sed -i '/^domain=two\.example\.test$/d' "$truncated_dir/caddy.pending"
if route_batch_journal_read "$truncated_dir" caddy "$owner_id" 2>/dev/null; then
  echo 'FAIL: versioned route journal accepted missing batch membership' >&2
  exit 1
fi
printf 'ok: truncated versioned journal membership is rejected\n'

sync_failure_dir="$work/journal-directory-sync-failure"
mkdir -m 0700 "$sync_failure_dir"
if (
  sync() {
    if [[ ${2:-} == "$sync_failure_dir" ]]; then return 1; fi
    command sync "$@"
  }
  route_batch_journal_begin "$sync_failure_dir" caddy "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
); then
  echo 'FAIL: route journal directory sync failure was reported as success' >&2
  exit 1
fi
[[ -f $sync_failure_dir/caddy.pending ]] || {
  echo 'FAIL: visible recovery journal was removed after directory sync failure' >&2
  exit 1
}
route_batch_journal_read "$sync_failure_dir" caddy "$owner_id"
[[ ${#route_batch_journal_domains[@]} == 3 ]] || {
  echo 'FAIL: directory-sync failure left a malformed visible journal' >&2
  exit 1
}
printf 'ok: post-rename directory sync failure retains a complete recovery record\n'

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

for server in apache caddy; do
  if [[ $server == apache ]]; then extension=.conf; else extension=.caddy; fi
  for conflict_index in 0 1 2; do
    cleanup_dir="$work/cleanup-conflict-$server-$conflict_index"
    cleanup_root="$cleanup_dir/routes"
    cleanup_journals="$cleanup_dir/journals"
    mkdir -m 0700 "$cleanup_dir"
    mkdir -m 0700 "$cleanup_root" "$cleanup_journals"
    route_batch_journal_begin "$cleanup_journals" "$server" "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
    for member_index in 0 1 2; do
      route_path="$cleanup_root/site-demo-${domains[$member_index]//./_}$extension"
      route_marker=$transaction
      if (( member_index == conflict_index )); then route_marker=ffffffffffffffffffffffffffffffff; fi
      printf '# StePanel Batch Transaction: %s\n%s\n' "$route_marker" "${domains[$member_index]}" > "$route_path"
    done
    if route_batch_journal_remove_routes "$cleanup_journals" "$server" "$cleanup_root" "$extension" "$owner_id" 2>/dev/null; then
      echo "FAIL: $server cleanup ignored the member-$conflict_index ownership conflict" >&2
      exit 1
    fi
    for member_index in 0 1 2; do
      route_path="$cleanup_root/site-demo-${domains[$member_index]//./_}$extension"
      [[ -f $route_path ]] || {
        echo "FAIL: $server cleanup removed member $member_index before discovering conflict $conflict_index" >&2
        exit 1
      }
    done
    [[ -f $cleanup_journals/$server.pending ]] || {
      echo "FAIL: $server cleanup removed its journal on conflict $conflict_index" >&2
      exit 1
    }
  done
done
printf 'ok: Apache and Caddy cleanup preserve every member when an entry-time conflict occurs at any position\n'

# Model an external editor replacing a later file after whole-set preflight,
# while the writer lock protects StePanel operations. Revalidation must stop
# the next unlink, retain the journal, and sync the already removed first file.
race_dir="$work/cleanup-replacement-between-passes"
race_root="$race_dir/routes"
race_journals="$race_dir/journals"
mkdir -m 0700 "$race_dir"
mkdir -m 0700 "$race_root" "$race_journals"
route_batch_journal_begin "$race_journals" caddy "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
for member_index in 0 1 2; do
  route_path="$race_root/site-demo-${domains[$member_index]//./_}.caddy"
  printf '# StePanel Batch Transaction: %s\n%s\n' "$transaction" "${domains[$member_index]}" > "$route_path"
done
replacement_target="$race_root/site-demo-${domains[1]//./_}.caddy"
if (
  grep_calls=0
  grep() {
    grep_calls=$((grep_calls + 1))
    if (( grep_calls == 4 )); then
      printf '# operator replacement\n%s\n' "${domains[1]}" > "$replacement_target"
    fi
    command grep "$@"
  }
  route_batch_journal_remove_routes "$race_journals" caddy "$race_root" .caddy "$owner_id"
); then
  echo 'FAIL: Caddy cleanup ignored a replacement between preflight and unlink' >&2
  exit 1
fi
[[ ! -e $race_root/site-demo-one_example_test.caddy && -f $replacement_target &&
   -f $race_root/site-demo-three_example_test.caddy && -f $race_journals/caddy.pending ]] || {
  echo 'FAIL: replacement race did not stop cleanup with its journal retained' >&2
  exit 1
}
printf 'ok: an external replacement between cleanup passes is rechecked and keeps the journal for reconciliation\n'

unlink_failure_dir="$work/cleanup-unlink-failure"
unlink_failure_root="$unlink_failure_dir/routes"
unlink_failure_journals="$unlink_failure_dir/journals"
mkdir -m 0700 "$unlink_failure_dir"
mkdir -m 0700 "$unlink_failure_root" "$unlink_failure_journals"
route_batch_journal_begin "$unlink_failure_journals" apache "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
for member_index in 0 1 2; do
  route_path="$unlink_failure_root/site-demo-${domains[$member_index]//./_}.conf"
  printf '# StePanel Batch Transaction: %s\n%s\n' "$transaction" "${domains[$member_index]}" > "$route_path"
done
failed_unlink="$unlink_failure_root/site-demo-${domains[1]//./_}.conf"
if (
  rm() {
    if [[ ${!#} == "$failed_unlink" ]]; then return 1; fi
    command rm "$@"
  }
  route_batch_journal_remove_routes "$unlink_failure_journals" apache "$unlink_failure_root" .conf "$owner_id"
); then
  echo 'FAIL: Apache cleanup ignored a second-member unlink failure' >&2
  exit 1
fi
[[ ! -e $unlink_failure_root/site-demo-one_example_test.conf && -f $failed_unlink &&
   -f $unlink_failure_root/site-demo-three_example_test.conf && -f $unlink_failure_journals/apache.pending ]] || {
  echo 'FAIL: partial unlink failure did not retain remaining routes and journal' >&2
  exit 1
}
printf 'ok: second-member unlink failure syncs partial cleanup and retains remaining routes and journal\n'
