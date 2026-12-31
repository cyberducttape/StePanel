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
