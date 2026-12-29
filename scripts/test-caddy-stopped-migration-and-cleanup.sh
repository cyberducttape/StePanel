#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
sed -n \
  -e '/^view_path() {/ ,/^}/p' \
  -e '/^caddy_service_runtime_state() {/,/^}/p' \
  -e '/^verify_migrated_view() {/,/^}/p' \
  -e '/^activate_migrated_routes() {/,/^}/p' \
  -e '/^verify_managed_views() {/,/^}/p' \
  -e '/^remove_legacy_view() {/,/^}/p' \
  -e '/^remove_empty_view_directory() {/,/^}/p' \
  -e '/^remove_view() {/,/^}/p' \
  -e '/^host_mount_target() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" > "$work/functions.sh"
[[ -s $work/functions.sh ]] || { echo 'could not extract Caddy migration and cleanup helpers' >&2; exit 1; }
# shellcheck disable=SC1091
. "$work/functions.sh"

service=caddy
view_root="$work/views"
mkdir -p "$view_root"
runtime_state=active
runtime_pid=100
runtime_load_state=loaded
reload_calls=0
mount_remove_fails=0
detach_calls=0
mount_inspection_fails=0

systemctl() {
  if [[ $1 == show && $2 == "$service" && $3 == --property=LoadState &&
        $4 == --property=ActiveState && $5 == --property=MainPID && $6 == --no-pager ]]; then
    printf 'LoadState=%s\nActiveState=%s\nMainPID=%s\n' "$runtime_load_state" "$runtime_state" "$runtime_pid"
    return 0
  fi
  if [[ $1 == reload && $2 == "$service" ]]; then
    reload_calls=$((reload_calls + 1))
    return 0
  fi
  echo "unexpected systemctl call: $*" >&2
  return 97
}
caddy() { [[ $1 == validate && $2 == --config && $3 == /etc/caddy/Caddyfile ]]; }
verify_caddy_view_visible() { verify_calls=$((verify_calls + 1)); }
stepanel_site_location() { site_directory=$1; site_home="$work/source"; }
remove_mount_unit() { [[ $mount_remove_fails == 0 ]]; }
detach_caddy_view() { detach_calls=$((detach_calls + 1)); }
host_findmnt() {
  (( mount_inspection_fails == 0 )) || { echo 'injected mount table read failure' >&2; return 1; }
  printf '/some/other/mount\n'
}
pass() { printf 'ok: %s\n' "$1"; }
fail() { echo "FAIL: $1" >&2; exit 1; }

verify_calls=0
verify_migrated_view "$view_root/site-a" "$work/source" || fail 'active Caddy migration view was not verified'
[[ $verify_calls == 1 ]] || fail 'active Caddy migration did not verify the namespace view'
pass 'active Caddy migration verifies the live namespace view'

root="$work/routes"
mkdir -p "$root"
printf '%s\n' '# Managed by StePanel. Manual changes will be replaced.' \
  'site-a.localhost {' 'root * /var/www/.stepanel-caddy-views/site-a/site-a' '}' > "$root/site-a-localhost.caddy"
verify_calls=0
verify_managed_views || fail 'post-start verification rejected a migrated site view'
[[ $verify_calls == 1 ]] || fail 'post-start verification skipped a managed route view'
[[ $site_directory == site-a && $site_home == "$work/source" ]] ||
  fail 'post-start verification did not use the authoritative site location'
pass 'post-start verification inspects every migrated managed view'

printf '%s\n' '# Managed by StePanel. Manual changes will be replaced.' \
  'site-a.localhost {' 'root * /var/www/sites/site-a/public' '}' > "$root/site-a-localhost.caddy"
if verify_managed_views; then fail 'post-start verification accepted an unmigrated legacy route'; fi
pass 'post-start verification rejects a route that remained on its legacy document root'

runtime_state=inactive
runtime_pid=0
verify_calls=0
if verify_migrated_view "$view_root/site-a" "$work/source"; then
  fail 'manual migration accepted an inactive service without deferred-start authorization'
fi
verify_migrated_view "$view_root/site-a" "$work/source" 1 || fail 'installer migration could not defer inactive-service verification'
[[ $verify_calls == 0 ]] || fail 'stopped Caddy migration attempted live namespace verification'
pass 'installer migration defers live verification only for a confirmed stopped service'

runtime_state=activating
if verify_migrated_view "$view_root/site-a" "$work/source" 1; then
  fail 'transitional Caddy state was treated as safely stopped'
fi
pass 'transitional Caddy state fails closed during migration'

runtime_state=inactive
runtime_pid=0
runtime_load_state=not-found
if verify_migrated_view "$view_root/site-a" "$work/source" 1; then
  fail 'an absent Caddy unit was classified as safely stopped'
fi
runtime_load_state=loaded
pass 'an absent Caddy systemd unit is not mistaken for an intentionally stopped service'

runtime_state=inactive
runtime_pid=0
activate_migrated_routes 1 || fail 'validated installer migration did not defer activation for stopped Caddy'
[[ $reload_calls == 0 ]] || fail 'stopped Caddy migration attempted a live reload'
if activate_migrated_routes; then fail 'manual migration reported live activation while Caddy was stopped'; fi
pass 'stopped Caddy route activation is deferred only with explicit installer authorization'

runtime_state=active
runtime_pid=100
activate_migrated_routes || fail 'active Caddy migration did not reload its validated configuration'
[[ $reload_calls == 1 ]] || fail 'active Caddy migration did not issue exactly one reload'
pass 'active Caddy migration validates before reloading'

view=$(view_path site-a)
remove_legacy_view site-a || fail 'an already-absent legacy mountpoint blocked cleanup'
pass 'an already-absent legacy mountpoint is treated as completed cleanup'

mkdir -p "$view/public"
touch "$view/public/retained"
if remove_legacy_view site-a; then fail 'nonempty legacy mountpoint cleanup was reported as success'; fi
pass 'nonempty legacy mountpoint cleanup remains a failure'

rm -f "$view/public/retained"
rmdir "$view/public"
mkdir "$view/public"
mount_inspection_fails=1
if remove_legacy_view site-a; then fail 'mount inspection failure was treated as an absent Caddy view'; fi
[[ -d $view/public ]] || fail 'legacy cleanup removed a directory after mount inspection failed'
mount_inspection_fails=0
pass 'mount inspection failure blocks legacy directory removal'

mount_remove_fails=1
if remove_view site-a; then fail 'failed mount removal was reported as successful view cleanup'; fi
[[ $detach_calls == 1 ]] || fail 'view cleanup did not attempt verified namespace detachment first'
pass 'view cleanup propagates mount-removal failures'
