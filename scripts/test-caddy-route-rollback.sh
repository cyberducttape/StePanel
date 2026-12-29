#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
sed -n '/^restore_caddy_route_after_failed_apply() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" > "$work/restore.sh"
[[ -s $work/restore.sh ]] || { echo 'could not extract Caddy route rollback helper' >&2; exit 1; }
# shellcheck disable=SC1091
source "$work/restore.sh"

events=()
validation_fails=0
reload_fails=0
remove_fails=0
move_fails=0
view_removed=0

caddy() {
  [[ $1 == validate && $2 == --config && $3 == /etc/caddy/Caddyfile ]] || return 97
  events+=(validate)
  (( validation_fails == 0 ))
}
activate_caddy() {
  events+=(reload)
  (( reload_fails == 0 ))
}
remove_view() {
  events+=(remove-view)
  (( remove_fails == 0 )) || return 1
  view_removed=1
}
mv() {
  if (( move_fails )); then return 1; fi
  command mv "$@"
}
pass() { printf 'ok: %s\n' "$1"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
reset_case() {
  events=()
  validation_fails=0
  reload_fails=0
  remove_fails=0
  move_fails=0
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
[[ ${events[*]} == 'validate reload' && $view_removed == 0 ]] || fail "existing route rollback order or view preservation was wrong: ${events[*]}"
pass 'existing route is restored before Caddy reload and keeps its view'

reset_case
site_root="$work/existing-route-unmounted-view"
mkdir -p "$site_root"
route="$site_root/route.caddy"
backup="$site_root/backup"
printf 'candidate route\n' > "$route"
printf 'previous route\n' > "$backup"
restore_caddy_route_after_failed_apply existing-site "$route" "$backup" 1 0 || fail 'existing route with a newly established view rollback failed'
[[ ${events[*]} == 'validate reload' && $view_removed == 0 ]] || fail "existing route lost its newly established view: ${events[*]}"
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

echo 'PASS: Caddy route rollback preserves live views until the previous route is validated and reloaded'
