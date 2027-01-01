#!/usr/bin/env bash
# shellcheck disable=SC2034 # fixture globals are read by sourced Caddy helper functions
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
caddy_helper="$root/deploy/integrations/stepanel-caddy-vhostctl"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
# rollback_caddy_batch now consults the same durable journal used by the
# production helper. Keep its state isolated from the host and other tests.
# shellcheck disable=SC1091
source "$root/deploy/lib/route-batch-journal.sh"
route_batch_journal_dir="$work/journals"
mkdir -p "$route_batch_journal_dir"
# Production journals are root-owned. The extracted shell contract test uses
# a private user-owned journal, so adapt only the expected owner argument.
eval "$(declare -f route_batch_journal_read | sed '1s/route_batch_journal_read/route_batch_journal_read_original/')"
eval "$(declare -f route_batch_journal_clear | sed '1s/route_batch_journal_clear/route_batch_journal_clear_original/')"
eval "$(declare -f route_batch_journal_routes_owned | sed '1s/route_batch_journal_routes_owned/route_batch_journal_routes_owned_original/')"
eval "$(declare -f route_batch_journal_remove_routes | sed '1s/route_batch_journal_remove_routes/route_batch_journal_remove_routes_original/')"
route_batch_journal_read() { route_batch_journal_read_original "$1" "$2" "${3:-$(id -u)}"; }
route_batch_journal_clear() { route_batch_journal_clear_original "$1" "$2" "$3" "${4:-$(id -u)}"; }
route_batch_journal_routes_owned() { route_batch_journal_routes_owned_original "$1" "$2" "$3" "$4" "${5:-$(id -u)}"; }
route_batch_journal_remove_routes() { route_batch_journal_remove_routes_original "$1" "$2" "$3" "$4" "${5:-$(id -u)}"; }
sed -n '/^restore_caddy_route_after_failed_apply() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" > "$work/restore.sh"
sed -n '/^restore_caddy_route_after_failed_delete() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^stage_caddy_route_delete_snapshot() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^caddy_response_route_domain() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^caddy_loaded_config_has_hosts() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^caddy_probe_summary() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^caddy_certificate_pending() {/,/^}/p; /^caddy_certificate_wait=/p; /^verify_caddy_batch_routes() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^caddy_batch_routes_absent() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^caddy_site_has_route() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^rollback_caddy_batch() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^caddy_cleanup_interrupted_batch_view() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^caddy_recover_pending_batch() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^index_caddy_batch_routes() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^caddy_batch_route_matches_site() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^caddy_site_tree_scan_required() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
sed -n '/^caddy_site_tree_symlink() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >> "$work/restore.sh"
[[ -s $work/restore.sh ]] || { echo 'could not extract Caddy route rollback helper' >&2; exit 1; }
# shellcheck disable=SC1091
source "$work/restore.sh"
pass() { printf 'ok: %s\n' "$1"; }
fail() { echo "FAIL: $*" >&2; exit 1; }

route_domain=$(caddy_response_route_domain $'HTTP/1.1 200 OK\r\nX-StePanel-Route-Domain: expected.example\r\n\r\n') || {
  echo 'single Caddy route marker was rejected' >&2
  exit 1
}
[[ $route_domain == expected.example ]] || { echo 'Caddy route marker was parsed incorrectly' >&2; exit 1; }
if caddy_response_route_domain $'HTTP/1.1 200 OK\r\nX-StePanel-Route-Domain: expected.example\r\nX-StePanel-Route-Domain: attacker.example\r\n\r\n' >/dev/null; then
  echo 'duplicate Caddy route markers must be rejected' >&2
  exit 1
fi
if caddy_response_route_domain $'HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\n' >/dev/null; then
  echo 'missing Caddy route marker must be rejected' >&2
  exit 1
fi
grep -Fq 'header >X-StePanel-Route-Domain' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" || {
    echo 'Caddy route marker must be deferred until after upstream response headers' >&2
    exit 1
  }
printf 'ok: Caddy route verification rejects spoofable and ambiguous markers\n'

mkdir -p "$work/bin"
caddy_admin_socket="$work/admin.sock"
cat > "$work/bin/curl" <<'CURL_STUB'
#!/usr/bin/env bash
set -eu
# The admin-socket request returns the loaded server configuration: every
# probed route unless NOT_LOADED names one that the reload did not pick up.
for arg in "$@"; do
  if [[ $arg == --unix-socket ]]; then
    [[ ${ADMIN_DOWN:-0} != 1 ]] || { echo 'curl: (7) Failed to connect to admin socket' >&2; exit 7; }
    printf '{"srv0":{"routes":['
    for (( i=0; i<32; i++ )); do
      [[ route-$i.example == "${NOT_LOADED:-}" ]] && continue
      printf '{"match":[{"host":["route-%s.example"]}]},' "$i"
    done
    printf '{}]}}'
    exit 0
  fi
done
url=${!#}
domain=${url#http://}
domain=${domain%%/*}
sleep 0.3
if [[ ${FAIL_ROUTE:-} == "$domain" ]]; then
  echo 'simulated route probe failure' >&2
  exit 22
fi
# NO_CERTIFICATE names a route that redirects but has no certificate yet, until
# its probe has run CERTIFICATE_AFTER times.
if [[ ${NO_CERTIFICATE:-} == "$domain" ]]; then
  echo probe >> "$CERTIFICATE_PROBES"
  if (( $(wc -l < "$CERTIFICATE_PROBES") <= ${CERTIFICATE_AFTER:-1000000} )); then
    printf 'HTTP/1.1 308 Permanent Redirect\r\nLocation: %s\r\nServer: %s\r\n\r\n' "${REDIRECT_TO:-https://$domain/}" "${REDIRECT_SERVER:-Caddy}"
    echo "curl: (35) ${TLS_ERROR:-error:0A000438:SSL routines::tlsv1 alert internal error}"
    exit 35
  fi
fi
if [[ ${CADDY_ABSENT:-0} == 1 ]]; then
  printf 'HTTP/1.1 404 Not Found\r\n\r\n\nSTEPANEL_STATUS=404'
  exit 0
fi
printf 'HTTP/1.1 200 OK\r\nX-StePanel-Route-Domain: %s\r\n\r\n\nSTEPANEL_STATUS=200' "$domain"
CURL_STUB
chmod 0755 "$work/bin/curl"
batch_domains=()
for (( i=0; i<32; i++ )); do batch_domains+=("route-$i.example"); done
start_ns=$(date +%s%N)
PATH="$work/bin:$PATH" verify_caddy_batch_routes "$work" "${batch_domains[@]}" || fail 'bounded Caddy route verification rejected valid routes'
elapsed_ns=$(( $(date +%s%N) - start_ns ))
(( elapsed_ns < 6000000000 )) || { echo "FAIL: 32 route checks were not bounded in parallel (${elapsed_ns}ns)" >&2; exit 1; }
printf 'ok: 32 Caddy route checks complete in bounded parallel waves\n'
if PATH="$work/bin:$PATH" FAIL_ROUTE=route-3.example verify_caddy_batch_routes "$work" "${batch_domains[@]}"; then
  echo 'FAIL: Caddy route verification hid a failed route probe' >&2
  exit 1
fi
printf 'ok: failed Caddy route probes remain visible to batch rollback\n'
# A route that lacks only its certificate is kept: Caddy can obtain one only
# while the route exists. Anything else about the same probe still fails.
verify_pending() {
  : > "$work/certificate-probes"
  ( export "${@?}" NO_CERTIFICATE=route-3.example CERTIFICATE_PROBES="$work/certificate-probes" PATH="$work/bin:$PATH"
    # shellcheck disable=SC2034 # read by verify_caddy_batch_routes
    caddy_certificate_wait=${CERTIFICATE_WAIT:-2}
    verify_caddy_batch_routes "$work" "${batch_domains[@]:0:6}" ) 2>"$work/pending.err"
}
# The full window: this case ends as soon as the certificate appears.
verify_pending CERTIFICATE_AFTER=2 CERTIFICATE_WAIT=15 || fail 'a certificate issued shortly after the reload failed the batch'
[[ ! -s $work/pending.err && $(wc -l < "$work/certificate-probes") == 3 ]] || fail 'an issued certificate was still reported as pending'
verify_pending CERTIFICATE_AFTER=1000 || fail 'a route waiting for its certificate was rejected'
grep -Fq '1 certificate(s) are not issued yet: route-3.example.' "$work/pending.err" || fail 'the pending certificate was not reported'
for other in REDIRECT_TO=https://other.example/ REDIRECT_SERVER=nginx 'TLS_ERROR=Recv failure: Connection reset by peer'; do
  if verify_pending "$other"; then fail "a probe with $other was taken for a pending certificate"; fi
  [[ $(wc -l < "$work/certificate-probes") == 1 ]] || fail "a probe with $other was retried"
done
if verify_pending FAIL_ROUTE=route-5.example; then fail 'a pending certificate hid another failed route'; fi
printf 'ok: routes waiting only for a certificate are retried, then kept and named\n'
if PATH="$work/bin:$PATH" NOT_LOADED=route-7.example verify_caddy_batch_routes "$work" "${batch_domains[@]}" 2>"$work/not-loaded.err"; then
  fail 'Caddy route verification accepted a route missing from the loaded configuration'
fi
grep -Fq 'does not contain 1 of 32 batch route(s): route-7.example' "$work/not-loaded.err" || fail 'unloaded Caddy route was not named in the verification error'
if PATH="$work/bin:$PATH" ADMIN_DOWN=1 verify_caddy_batch_routes "$work" "${batch_domains[@]}" 2>"$work/admin-down.err"; then
  fail 'Caddy route verification passed without reading the loaded configuration'
fi
grep -Fq "could not read Caddy's loaded configuration" "$work/admin-down.err" || fail 'unreadable Caddy admin endpoint was not reported'
printf 'HTTP/1.1 308 Permanent Redirect\r\nLocation: https://x.example/\r\nServer: Caddy\r\n\r\nHTTP/2 200\r\ncontent-type: text/html\r\n\r\n\nSTEPANEL_STATUS=200' > "$work/probe-chain"
printf '\nSTEPANEL_URL=https://x.example/' >> "$work/probe-chain"
printf '<!DOCTYPE html>\n<title>Caddy works!</title>' > "$work/probe-chain.body"
summary=$(caddy_probe_summary "$work/probe-chain" 2>&1)
[[ $summary == *'HTTP/1.1 308'* && $summary == *'Location: https://x.example/'* && $summary == *'HTTP/2 200'* && $summary != *'content-type'* ]] || fail "Caddy probe summary did not report the response chain: $summary"
[[ $summary == *'Server: Caddy'* && $summary == *'STEPANEL_URL=https://x.example/'* && $summary == *'body: <!DOCTYPE html> <title>Caddy works!</title>'* ]] || fail "Caddy probe summary did not identify the answering site: $summary"
printf 'ok: Caddy batch verification names routes missing from the loaded configuration and reports each probe hop\n'

route_file="$work/site-demo-expected_example_test.caddy"
printf '# Managed by StePanel. Manual changes will be replaced.\nexpected.example.test {\n\troot * /var/www/.stepanel-caddy-views/demo/public_html\n\theader >X-StePanel-Route-Domain "expected.example.test"\n}\n' > "$route_file"
caddy_batch_route_matches_site "$route_file" expected.example.test /var/www/.stepanel-caddy-views/demo/public_html || fail 'Caddy route identity and site root were not accepted'
if caddy_batch_route_matches_site "$route_file" expected.example.test /var/www/.stepanel-caddy-views/other/public_html; then fail 'Caddy route with another site root was accepted'; fi
if caddy_batch_route_matches_site "$route_file" other.example.test /var/www/.stepanel-caddy-views/demo/public_html; then fail 'Caddy route with another domain identity was accepted'; fi
ln -s "$route_file" "$work/unsafe-route.caddy"
if caddy_batch_route_matches_site "$work/unsafe-route.caddy" expected.example.test /var/www/.stepanel-caddy-views/demo/public_html; then fail 'symlinked Caddy route configuration was accepted'; fi
printf 'ok: Caddy recovery validates route domain, site root, and regular-file identity\n'

route_batch_journal_transaction=0123456789abcdef0123456789abcdef
STEPANEL_CADDY_BATCH_PREFLIGHTED=$route_batch_journal_transaction
if caddy_site_tree_scan_required; then
  fail 'transaction-matched batch child repeated the parent site-tree scan'
fi
STEPANEL_CADDY_BATCH_PREFLIGHTED=ffffffffffffffffffffffffffffffff
caddy_site_tree_scan_required || fail 'a different batch transaction skipped its site-tree scan'
unset STEPANEL_CADDY_BATCH_PREFLIGHTED route_batch_journal_transaction
batch_preflight_line=$(grep -n 'batch_symlink=$(caddy_site_tree_symlink "\$public_root")' "$root/deploy/integrations/stepanel-caddy-vhostctl" | cut -d: -f1)
batch_journal_line=$(grep -n 'route_batch_journal_begin .* caddy "\$batch_transaction"' "$root/deploy/integrations/stepanel-caddy-vhostctl" | cut -d: -f1)
batch_child_line=$(grep -n 'STEPANEL_CADDY_BATCH_PREFLIGHTED="\$batch_transaction"' "$root/deploy/integrations/stepanel-caddy-vhostctl" | cut -d: -f1)
[[ $batch_preflight_line =~ ^[0-9]+$ && $batch_journal_line =~ ^[0-9]+$ && $batch_child_line =~ ^[0-9]+$ && $batch_preflight_line -lt $batch_journal_line && $batch_journal_line -lt $batch_child_line ]] || {
  fail 'Caddy batch must scan once before journaling and pass the exact identity to each staged child'
}
printf 'ok: only a transaction-matched Caddy batch child skips the repeated site-tree scan\n'

root="$work/caddy-route-index"
mkdir -p "$root"
# verify-batch reaches the index without apply-batch's declarations.
unset batch_existing_domains
for (( index=0; index<100; index++ )); do
  domain=$(printf 'existing-%03d.example.test' "$index")
  printf '%s {\n}\n' "$domain" > "$root/site-demo-${domain//./_}.caddy"
done
awk_calls=0
awk_count_file="$work/awk-count"
real_awk=$(command -v awk)
mkdir -p "$work/awk-bin"
cat > "$work/awk-bin/awk" <<AWK_STUB
#!/usr/bin/env bash
printf 'parse\n' >> '$awk_count_file'
exec '$real_awk' "\$@"
AWK_STUB
chmod 0755 "$work/awk-bin/awk"
PATH="$work/awk-bin:$PATH" index_caddy_batch_routes || fail 'valid existing Caddy routes were rejected by the batch index'
awk_calls=$(wc -l < "$awk_count_file")
# shellcheck disable=SC2154 # the extracted index function assigns it
[[ ${#batch_existing_domains[@]} == 100 && $awk_calls == 1 ]] || fail "existing Caddy routes were not indexed in one pass: indexed=${#batch_existing_domains[@]} awk_calls=$awk_calls"
[[ ${batch_existing_domains[existing-099.example.test]} == "$root/site-demo-existing-099_example_test.caddy" ]] || fail 'Caddy batch index mapped a domain to the wrong route'
printf 'ok: Caddy batch indexes 100 existing routes in one pass\n'

root="$work/caddy-route-index-duplicate"
mkdir -p "$root"
printf 'same.example.test {\n}\n' > "$root/site-demo-same_example_test.caddy"
printf 'same.example.test {\n}\n' > "$root/site-other-same_example_test.caddy"
if index_caddy_batch_routes; then fail 'duplicate existing Caddy domains were accepted'; fi
printf 'ok: Caddy batch rejects ambiguous duplicate domain ownership\n'

root="$work/caddy-route-index-malformed"
mkdir -p "$root"
printf 'not a site block\n' > "$root/site-demo-malformed.caddy"
if index_caddy_batch_routes; then fail 'malformed existing Caddy route was accepted'; fi
printf '# comment\n\nfirst.example.test {\n}\n' > "$root/site-demo-malformed.caddy"
: > "$root/site-demo-empty.caddy"
if index_caddy_batch_routes; then fail 'empty existing Caddy route was accepted'; fi
rm -- "$root/site-demo-empty.caddy"
index_caddy_batch_routes || fail 'a route with a leading comment was rejected'
[[ ${batch_existing_domains[first.example.test]} == "$root/site-demo-malformed.caddy" ]] || fail 'a leading comment hid the domain'
printf 'ok: Caddy batch rejects malformed existing route configuration\n'

events=()
validation_fails=0
reload_fails=0
remove_fails=0
move_fails=0
ensure_fails=0
view_fails=0
sync_fails=0
cp_fails=0
view_removed=0

caddy() {
  [[ $1 == validate && $2 == --config && $3 == /etc/caddy/Caddyfile ]] || return 97
  events+=(validate)
  if (( validation_fails > 0 )); then
    validation_fails=$((validation_fails - 1))
    return 1
  fi
  return 0
}
activate_caddy() {
  events+=(reload)
  (( reload_fails == 0 ))
}
validate_and_activate_caddy() { activate_caddy; }
remove_view() {
  events+=(remove-view)
  (( remove_fails == 0 )) || return 1
  view_removed=1
}
mv() {
  if (( move_fails )); then return 1; fi
  command mv "$@" || return 1
  events+=(move-route)
}
ensure_view() {
  events+=(ensure-view)
  (( ensure_fails == 0 ))
}
verify_caddy_view_visible() {
  events+=(verify-view)
  (( view_fails == 0 ))
}
sync() {
  events+=(sync)
  if (( sync_fails > 0 )); then
    sync_fails=$((sync_fails - 1))
    return 1
  fi
}
cp() {
  if (( cp_fails )); then return 1; fi
  command cp "$@" || return 1
  events+=(copy-route)
}
reset_case() {
  events=()
  validation_fails=0
  reload_fails=0
  remove_fails=0
  move_fails=0
  ensure_fails=0
  view_fails=0
  sync_fails=0
  cp_fails=0
  view_removed=0
}

reset_case
site_root="$work/existing"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/backup"
printf 'candidate route\n' > "$route"
printf 'previous route\n' > "$backup"
restore_caddy_route_after_failed_apply existing "$route" "$backup" 1 1 || fail 'existing route rollback failed'
[[ $(cat "$route") == 'previous route' ]] || fail 'existing route snapshot was not restored'
[[ ${events[*]} == 'move-route validate reload' && $view_removed == 0 ]] || fail "existing route rollback order or view preservation was wrong: ${events[*]}"
pass 'existing route is restored before Caddy reload and keeps its view'

reset_case
root="$work/batch-new-view"
mkdir -p "$root/views/site-a"
batch_site='site-a'
batch_view_path="$root/views/site-a"
batch_view_path_existed=0
batch_paths=("$root/site-site-a-one_example.test.caddy" "$root/site-site-a-two_example.test.caddy")
batch_cleanup_paths=("${batch_paths[@]}")
printf 'first staged route\n' > "${batch_paths[0]}"
batch_view_was_mounted=0
batch_activation_started=0
batch_failed=0
rollback_caddy_batch || fail 'new view was not cleaned after pre-activation batch failure'
[[ ! -e ${batch_paths[0]} && $view_removed == 1 && ${events[*]} == remove-view ]] || fail "new view cleanup after staging failure was unsafe: ${events[*]}"
pass 'failed first batch removes only staged routes, then removes its unused new view'

reset_case
root="$work/batch-existing-view"
mkdir -p "$root/views/site-a"
batch_site='site-a'
batch_view_path="$root/views/site-a"
batch_view_path_existed=1
batch_paths=("$root/site-site-a-one_example.test.caddy")
batch_cleanup_paths=("${batch_paths[@]}")
printf 'first staged route\n' > "${batch_paths[0]}"
batch_view_was_mounted=1
batch_activation_started=0
batch_failed=0
rollback_caddy_batch || fail 'existing view batch rollback failed'
[[ ! -e ${batch_paths[0]} && $view_removed == 0 && ${#events[@]} == 0 ]] || fail "rollback removed an existing site view: ${events[*]}"
pass 'failed batch preserves a view that existed before staging'

reset_case
root="$work/batch-final-route-failure"
mkdir -p "$root/views/site-a"
batch_site='site-a'
batch_view_path="$root/views/site-a"
batch_view_path_existed=0
batch_paths=("$root/site-site-a-one_example.test.caddy" "$root/site-site-a-two_example.test.caddy")
batch_cleanup_paths=("${batch_paths[@]}")
printf 'first staged route\n' > "${batch_paths[0]}"
printf 'final staged route\n' > "${batch_paths[1]}"
batch_view_was_mounted=0
batch_activation_started=0
batch_failed=0
rollback_caddy_batch || fail 'final route staging failure rollback failed'
[[ ! -e ${batch_paths[0]} && ! -e ${batch_paths[1]} && $view_removed == 1 ]] || fail 'final route staging failure left a route or unused view behind'
pass 'failed final batch member removes all staged routes and the unused new view'

reset_case
root="$work/batch-preserve-view"
mkdir -p "$root/views/site-a"
batch_site='site-a'
batch_view_path="$root/views/site-a"
batch_view_path_existed=0
batch_paths=("$root/site-site-a-one_example.test.caddy")
batch_cleanup_paths=("${batch_paths[@]}")
printf 'first staged route\n' > "${batch_paths[0]}"
printf 'surviving site route\n' > "$root/site-site-a-existing_example.test.caddy"
batch_view_was_mounted=0
batch_activation_started=1
batch_failed=0
CADDY_ABSENT=1 PATH="$work/bin:$PATH" rollback_caddy_batch || fail 'rollback with a surviving site route failed'
[[ ! -e ${batch_paths[0]} && $view_removed == 0 && ${events[*]} == reload ]] || fail "surviving route lost its site view: ${events[*]}"
pass 'failed batch preserves its new view when another route still uses it'

reset_case
root="$work/batch-reload-failure"
mkdir -p "$root/views/site-a"
batch_site='site-a'
batch_view_path="$root/views/site-a"
batch_view_path_existed=0
batch_paths=("$root/site-site-a-one_example.test.caddy")
batch_cleanup_paths=("${batch_paths[@]}")
printf 'first staged route\n' > "${batch_paths[0]}"
batch_view_was_mounted=0
batch_activation_started=1
batch_failed=0
reload_fails=1
if rollback_caddy_batch; then fail 'failed rollback activation was reported as success'; fi
[[ ! -e ${batch_paths[0]} && $view_removed == 0 && ${events[*]} == reload ]] || fail "view was removed despite uncertain live Caddy config: ${events[*]}"
pass 'failed batch reload preserves its view while live route state is uncertain'

reset_case
root="$work/batch-expired-recovery"
mkdir -p "$root/views/site-a"
batch_site='site-a'
batch_view_path="$root/views/site-a"
batch_view_path_existed=0
batch_paths=("$root/site-site-a-one_example.test.caddy")
batch_cleanup_paths=("${batch_paths[@]}")
printf 'route must remain for reconciliation\n' > "${batch_paths[0]}"
batch_view_was_mounted=0
batch_activation_started=1
batch_failed=0
transaction=abcdef0123456789abcdef0123456789
route_batch_journal_begin "$route_batch_journal_dir" caddy "$transaction" "$batch_site" "$(id -u)" "$(id -g)" 0 0 one.example.test two.example.test || fail 'could not persist expired rollback journal fixture'
events=()
route_batch_budget_begin 540 180 180 || fail 'could not initialize expired rollback budget fixture'
SECONDS=$((SECONDS + 540))
if rollback_caddy_batch; then fail 'expired Caddy recovery budget was reported as successful'; fi
[[ -f ${batch_paths[0]} && -f $route_batch_journal_dir/caddy.pending && $batch_failed == 1 && ${#events[@]} == 0 ]] || fail "expired recovery budget changed state (route=$( [[ -f ${batch_paths[0]} ]] && echo present || echo missing ), journal=$( [[ -f $route_batch_journal_dir/caddy.pending ]] && echo present || echo missing ), failed=$batch_failed, events=${events[*]})"
pass 'expired Caddy recovery budget retains route files and journal for reconciliation'
route_batch_journal_clear "$route_batch_journal_dir" caddy "$transaction" "$(id -u)" || fail 'could not clean up expired rollback journal fixture'
SECONDS=0

reset_case
root="$work/batch-preflight-failure"
mkdir -p "$root"
batch_site='site-a'
batch_view_path="$root/views/site-a"
batch_view_path_existed=0
batch_paths=()
batch_cleanup_paths=()
batch_view_was_mounted=0
batch_activation_started=0
batch_failed=0
rollback_caddy_batch || fail 'empty preflight rollback unexpectedly failed'
[[ $view_removed == 0 && ${#events[@]} == 0 ]] || fail "preflight failure tried to remove an untouched view: ${events[*]}"
pass 'preflight failure does not mutate an untouched site view'

reset_case
site_root="$work/existing-route-unmounted-view"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/backup"
printf 'candidate route\n' > "$route"
printf 'previous route\n' > "$backup"
restore_caddy_route_after_failed_apply existing-site "$route" "$backup" 1 0 || fail 'existing route with a newly established view rollback failed'
[[ ${events[*]} == 'move-route validate reload' && $view_removed == 0 ]] || fail "existing route lost its newly established view: ${events[*]}"
pass 'existing route retains a newly established view during rollback'

reset_case
site_root="$work/new-route"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/backup"
view_removed=0
printf 'candidate route\n' > "$route"
restore_caddy_route_after_failed_apply new-site "$route" "$backup" 0 0 || fail 'new route rollback failed'
[[ ! -e $route ]] || fail 'new route file remained after successful rollback'
[[ ${events[*]} == 'validate reload remove-view' && $view_removed == 1 ]] || fail "new view was not removed after live route restoration: ${events[*]}"
pass 'new route view is removed only after the prior live config is reloaded'

reset_case
site_root="$work/reload-failure"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/backup"
printf 'candidate route\n' > "$route"
reload_fails=1
if restore_caddy_route_after_failed_apply new-site "$route" "$backup" 0 0; then fail 'failed Caddy rollback reload was reported as success'; fi
[[ ! -e $route && ${events[*]} == 'validate reload' && $view_removed == 0 ]] || fail "new view was removed before failed live reload recovery: ${events[*]}"
pass 'failed Caddy rollback reload preserves the view used by any still-live candidate'

reset_case
site_root="$work/validation-failure"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/backup"
printf 'candidate route\n' > "$route"
validation_fails=1
if restore_caddy_route_after_failed_apply new-site "$route" "$backup" 0 0; then fail 'failed previous-config validation was reported as success'; fi
[[ ${events[*]} == validate && $view_removed == 0 ]] || fail "Caddy reloaded or removed the view after validation failure: ${events[*]}"
pass 'invalid restored config leaves Caddy and its document view untouched'

reset_case
site_root="$work/cleanup-failure"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/backup"
printf 'candidate route\n' > "$route"
remove_fails=1
if restore_caddy_route_after_failed_apply new-site "$route" "$backup" 0 0; then fail 'failed view cleanup was reported as success'; fi
[[ ${events[*]} == 'validate reload remove-view' ]] || fail "view cleanup did not follow live config restoration: ${events[*]}"
pass 'post-reload view cleanup failures remain visible'

reset_case
site_root="$work/file-restore-failure"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/backup"
printf 'candidate route\n' > "$route"
printf 'previous route\n' > "$backup"
move_fails=1
if restore_caddy_route_after_failed_apply existing "$route" "$backup" 1 1; then fail 'route file restoration failure was reported as success'; fi
[[ ${events[*]} == '' && $(cat "$route") == 'candidate route' ]] || fail 'Caddy activated a candidate after route file restoration failed'
pass 'route file restoration failure prevents reload and view removal'

reset_case
site_root="$work/delete-route"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/backup"
printf 'previous route\n' > "$backup"
restore_caddy_route_after_failed_delete site-a "$route" "$backup" /view/site-a /home/site-a || fail 'deleted route rollback failed'
[[ $(cat "$route") == 'previous route' && ! -e $backup ]] || fail 'route deletion snapshot was not restored'
[[ ${events[*]} == 'move-route sync ensure-view verify-view validate reload' ]] || fail "delete rollback did not durably restore and verify the live view in order: ${events[*]}"
pass 'delete rollback restores the route and verifies its view before reload'

reset_case
site_root="$work/delete-route-move-failure"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/backup"
printf 'previous route\n' > "$backup"
move_fails=1
if restore_caddy_route_after_failed_delete site-a "$route" "$backup" /view/site-a /home/site-a; then fail 'failed delete rollback move was reported as success'; fi
[[ -e $backup && ! -e $route && ${events[*]} == '' ]] || fail 'failed delete rollback discarded its recoverable snapshot or activated Caddy'
pass 'failed delete rollback retains its route snapshot for recovery'

reset_case
site_root="$work/delete-route-sync-failure"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/backup"
printf 'previous route\n' > "$backup"
sync_fails=1
if restore_caddy_route_after_failed_delete site-a "$route" "$backup" /view/site-a /home/site-a; then fail 'delete rollback directory sync failure was reported as success'; fi
[[ -f $route && ${events[*]} == 'move-route sync' ]] || fail 'Caddy activated the route before its rollback directory was durable'
pass 'delete rollback does not activate an unconfirmed directory restoration'

reset_case
site_root="$work/delete-snapshot"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/.stepanel-delete.XXXXXX"
printf 'previous route\n' > "$route"
stage_caddy_route_delete_snapshot "$route" "$backup" "$site_root" || fail 'durable route snapshot staging failed'
[[ $(cat "$backup") == 'previous route' && ${events[*]} == 'copy-route sync sync' ]] || fail 'route snapshot was not copied and synced before deletion'
pass 'delete snapshot is copied and made durable before route removal'

reset_case
site_root="$work/delete-snapshot-sync-failure"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/.stepanel-delete.XXXXXX"
printf 'previous route\n' > "$route"
sync_fails=1
if stage_caddy_route_delete_snapshot "$route" "$backup" "$site_root"; then fail 'snapshot sync failure was reported as success'; fi
[[ ! -e $backup && $(cat "$route") == 'previous route' ]] || fail 'route changed or partial snapshot remained after sync failure'
pass 'snapshot sync failure leaves the route unchanged'

reset_case
site_root="$work/delete-snapshot-copy-failure"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/.stepanel-delete.XXXXXX"
printf 'previous route\n' > "$route"
cp_fails=1
if stage_caddy_route_delete_snapshot "$route" "$backup" "$site_root"; then fail 'snapshot copy failure was reported as success'; fi
[[ ! -e $backup && $(cat "$route") == 'previous route' && ${events[*]} == '' ]] || fail 'route changed after snapshot copy failure'
pass 'snapshot copy failure leaves the route unchanged'

reset_case
root="$work/recover-caddy-batch"
mkdir -p "$root"
service=caddy
view_root="$root/views"
mkdir -p "$view_root"
view_path() { printf '%s/%s\n' "$view_root" "$1"; }
systemd_state=activating
systemctl() {
  [[ $1 == show && $2 == caddy && $3 == --property=ActiveState && $4 == --value && $5 == --no-pager ]] || return 97
  printf '%s\n' "$systemd_state"
}
transaction=abcdef0123456789abcdef0123456789
route_batch_journal_begin "$route_batch_journal_dir" caddy "$transaction" site-a "$(id -u)" "$(id -g)" 0 0 one.example.test two.example.test
mkdir -p "$view_root/site-a"
for domain in one.example.test two.example.test; do
  printf '# StePanel Batch Transaction: %s\n%s {\n}\n' "$transaction" "$domain" > "$root/site-site-a-${domain//./_}.caddy"
done
caddy_recover_pending_batch || fail 'complete staged batch could not pass startup recovery'
[[ -f $route_batch_journal_dir/caddy.pending && -f $root/site-site-a-one_example_test.caddy && -f $root/site-site-a-two_example_test.caddy ]] || fail 'startup recovery discarded a complete batch before grouped verification'
pass 'validated complete Caddy batch remains journaled through service startup for grouped verification'

rm -f -- "$root/site-site-a-two_example_test.caddy"
systemd_state=inactive
caddy_recover_pending_batch || fail 'partial Caddy batch cleanup failed'
[[ ! -e $root/site-site-a-one_example_test.caddy && ! -e $route_batch_journal_dir/caddy.pending && $view_removed == 1 ]] || fail 'partial Caddy batch remnants, journal, or unused new view survived verified cleanup'
pass 'partial Caddy batch and its newly created unused view are removed before startup'

transaction=0123abcdef4567890123abcdef456789
reset_case
mkdir -p "$view_root/site-a"
route_batch_journal_begin "$route_batch_journal_dir" caddy "$transaction" site-a "$(id -u)" "$(id -g)" 1 1 one.example.test two.example.test
for domain in one.example.test two.example.test; do
  printf '# StePanel Batch Transaction: %s\n%s {\n}\n' "$transaction" "$domain" > "$root/site-site-a-${domain//./_}.caddy"
done
systemd_state=inactive
caddy_recover_pending_batch || fail 'recovery with an existing site view failed'
[[ $view_removed == 0 && -d $view_root/site-a ]] || fail 'a site view that predated the batch was removed'
pass 'interrupted batch preserves a pre-existing site view'

reset_case
mkdir -p "$view_root/site-a"
transaction=0123abcdef4567890123abcdef456789
route_batch_journal_begin "$route_batch_journal_dir" caddy "$transaction" site-a "$(id -u)" "$(id -g)" 0 0 one.example.test two.example.test
for domain in one.example.test two.example.test; do
  printf '# StePanel Batch Transaction: %s\n%s {\n}\n' "$transaction" "$domain" > "$root/site-site-a-${domain//./_}.caddy"
done
systemd_state=activating
validation_fails=1
caddy_recover_pending_batch || fail 'invalid complete Caddy batch prevented restoration of a valid prior configuration'
[[ ! -e $root/site-site-a-one_example_test.caddy && ! -e $root/site-site-a-two_example_test.caddy && ! -e $route_batch_journal_dir/caddy.pending && $view_removed == 1 ]] || fail 'invalid batch or its unused new view was not removed before service startup'
pass 'invalid complete Caddy batch and its unused new view are rolled back before service startup'

echo 'PASS: Caddy route rollback preserves live views until the previous route is validated and reloaded'

# --- verify-batch dispatch: run the real action block, stubbing only the live
# probe and grouped recovery, so journal-status handling is exercised end to end.
verify_block=$(awk '/^if \[\[ \$action == verify-batch \]\]; then$/{on=1} on{print} on&&/^fi$/{exit}' "$caddy_helper")
[[ $verify_block == *'journal_read_status=$?'* ]] || fail 'could not extract the Caddy verify-batch dispatch block'
run_verify_batch() {
  # $1 journal directory, $2 live probe result (0/1); domains on stdin.
  (
    set +e
    route_batch_journal_dir=$1
    live_result=$2
    live_calls="$work/verify-live-calls"
    recover_calls="$work/verify-recover-calls"
    : > "$live_calls"
    : > "$recover_calls"
    caddy_batch_routes_live() { printf '%s\n' "$*" >> "$live_calls"; return "$live_result"; }
    caddy_recover_pending_batch() { echo recover >> "$recover_calls"; return 0; }
    action=verify-batch
    set -- verify-batch demo
    eval "$verify_block"
  )
}
verify_domains_input=$'one.example.test\ntwo.example.test'
vtxn=0123456789abcdef0123456789abcdef
expect_verify() {
  local label=$1 want_status=$2 want_live=$3 want_recover=$4 want_message=${5:-} status=0
  run_verify_batch "$vdir" "$vlive" <<< "$verify_domains_input" >"$work/verify.out" 2>"$work/verify.err" || status=$?
  [[ $status == "$want_status" ]] || fail "verify-batch $label: exit $status, want $want_status ($(cat "$work/verify.err"))"
  [[ $(wc -l < "$work/verify-live-calls") == "$want_live" ]] || fail "verify-batch $label: $(wc -l < "$work/verify-live-calls") live checks, want $want_live"
  [[ $(wc -l < "$work/verify-recover-calls") == "$want_recover" ]] || fail "verify-batch $label: recovery ran $(wc -l < "$work/verify-recover-calls") times, want $want_recover"
  [[ -z $want_message ]] || grep -Fq -- "$want_message" "$work/verify.err" || fail "verify-batch $label: missing message '$want_message'"
}
# Absent directory and empty directory: normal absence -> exactly one live check.
vdir="$work/verify-absent"; vlive=0
expect_verify 'absent journal directory' 0 1 0
vdir="$work/verify-empty"; mkdir -m 0700 "$vdir"; vlive=0
expect_verify 'empty journal directory' 0 1 0
vlive=1
expect_verify 'absent journal with a failed live probe' 1 1 0
# Malformed journal: refused before any live check.
vdir="$work/verify-malformed"; mkdir -m 0700 "$vdir"; vlive=0
printf 'not a journal\n' > "$vdir/caddy.pending"; chmod 0600 "$vdir/caddy.pending"
expect_verify 'malformed journal' 1 0 0 'journal is invalid'
# A different pending group: refused.
vdir="$work/verify-other"; vlive=0
route_batch_journal_begin "$vdir" caddy "$vtxn" other "$(id -u)" "$(id -g)" 0 0 one.example.test two.example.test
expect_verify 'different pending group' 1 0 0 'a different Caddy route batch is pending'
# The matching group: a live group clears the journal; otherwise it is recovered.
vdir="$work/verify-match"; vlive=0
route_batch_journal_begin "$vdir" caddy "$vtxn" demo "$(id -u)" "$(id -g)" 0 0 one.example.test two.example.test
expect_verify 'matching live group' 0 1 0
[[ ! -e $vdir/caddy.pending ]] || fail 'verify-batch left the journal of a verified live group'
vdir="$work/verify-match-down"; vlive=1
route_batch_journal_begin "$vdir" caddy "$vtxn" demo "$(id -u)" "$(id -g)" 0 0 one.example.test two.example.test
expect_verify 'matching group that is not live' 1 1 1 'rolled back'
printf 'ok: Caddy verify-batch dispatch probes a live group once when no journal exists and keeps refusing damaged or foreign journals\n'
