#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
# shellcheck source=deploy/lib/route-batch-journal.sh
source "$root/deploy/lib/route-batch-journal.sh"

journal_dir="$work/journals"
route_root="$work/routes"
mkdir -m 0755 "$route_root"
owner_id=$(id -u)
group_id=$(id -g)
domains=(one.example.test two.example.test three.example.test)
transaction=0123456789abcdef0123456789abcdef
route_batch_journal_require_clear "$journal_dir" caddy 'Caddy cache policy update' "$owner_id"
route_batch_journal_begin "$journal_dir" caddy "$transaction" demo "$owner_id" "$group_id" 0 0 "${domains[@]}"
route_batch_journal_read "$journal_dir" caddy "$owner_id"
[[ $route_batch_journal_transaction == "$transaction" && $route_batch_journal_site == demo && ${#route_batch_journal_domains[@]} == 3 && $route_batch_journal_view_existed == 0 && $route_batch_journal_view_mounted == 0 ]]
if route_batch_journal_require_clear "$journal_dir" caddy 'Caddy cache policy update' "$owner_id" 2>"$work/pending-cache-sync.err"; then
  echo 'FAIL: cache policy update was allowed to reload an incomplete Caddy route batch' >&2
  exit 1
fi
grep -Fq 'interrupted caddy route batch is pending' "$work/pending-cache-sync.err"
cache_guard_line=$(grep -n "route_batch_journal_require_clear \"\$route_batch_journal_dir\" caddy 'Caddy cache policy update'" "$root/deploy/integrations/stepanel-caddy-vhostctl" | cut -d: -f1)
cache_mutation_line=$(grep -n '^  cache_files=()' "$root/deploy/integrations/stepanel-caddy-vhostctl" | cut -d: -f1)
[[ $cache_guard_line =~ ^[0-9]+$ && $cache_mutation_line =~ ^[0-9]+$ && $cache_guard_line -lt $cache_mutation_line ]] || {
  echo 'FAIL: the live Caddy cache-sync action does not check the batch journal before mutation or reload' >&2
  exit 1
}
printf 'ok: cache-sync refuses pending route batches before changing files or reloading Caddy\n'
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
route_file="$route_root/site-demo-one_example_test.conf"
printf '# Managed by StePanel. Manual changes will be replaced.\n%s\n' "$domains[0]" > "$route_file"
if route_batch_journal_remove_routes "$journal_dir" apache "$route_root" .conf "$owner_id"; then
  echo 'FAIL: changed route was removed despite a missing transaction identity marker' >&2
  exit 1
fi
[[ -f $route_file && -f $journal_dir/apache.pending ]]
printf 'ok: ambiguous route remnants and their journal are preserved for review\n'
