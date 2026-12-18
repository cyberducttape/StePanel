#!/usr/bin/env bash
set -Eeuo pipefail

ROOT=$(cd -- "$(dirname -- "$0")/.." && pwd)
# shellcheck source=../deploy/lib/install-upgrade-retention.sh
. "$ROOT/deploy/lib/install-upgrade-retention.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }
old="$work/old"
new="$work/new"
env_file="$work/ste-panel.env"
routes="$work/caddy"
rollback_root="$work/rollback"
mkdir -m 0700 "$routes"
printf 'old binary\n' > "$old"
printf 'new binary\n' > "$new"
printf 'STEPANEL_WEBSERVER="caddy"\n' > "$env_file"
printf '# Managed by StePanel. Manual changes will be replaced.\nold route\n' > "$routes/site-customer-example_test.caddy"

retained=$(install_retain_replaced_configuration "$rollback_root" "$env_file" "$old" "$new" 0.9.0 5 "$routes") || fail 'retention failed'
[[ -f $retained/ste-panel.env && -f $retained/caddy-sites/site-customer-example_test.caddy ]] || fail 'environment or managed Caddy route was not retained'
cmp -s "$routes/site-customer-example_test.caddy" "$retained/caddy-sites/site-customer-example_test.caddy" || fail 'retained route differs from the pre-upgrade route'

printf 'candidate route\n' > "$routes/site-customer-example_test.caddy"
second=$(install_retain_replaced_configuration "$rollback_root" "$env_file" "$new" "$new" 0.9.0 5 "$routes") || fail 'same-release retention check failed'
[[ -z $second ]] || fail 'same-release rerun created a redundant retention snapshot'
grep -Fxq 'old route' "$retained/caddy-sites/site-customer-example_test.caddy" || fail 'same-release rerun replaced the pre-upgrade route snapshot'

unsafe_routes="$work/unsafe-caddy"
mkdir -m 0700 "$unsafe_routes"
ln -s "$routes/site-customer-example_test.caddy" "$unsafe_routes/site-untrusted.caddy"
if install_retain_replaced_configuration "$work/unsafe-rollback" "$env_file" "$old" "$new" 0.9.1 5 "$unsafe_routes" >/dev/null 2>&1; then
  fail 'retention accepted a symbolic-link Caddy route'
fi

echo 'upgrade rollback retention preserves actual managed Caddy routes and rejects unsafe entries'
