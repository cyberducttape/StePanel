#!/usr/bin/env bash
# A privileged helper that cannot list, stop or remove what it must act on has
# to say so and keep what a retry needs, not report success. Runs the helpers' own functions against
# a private directory and stubbed service and database commands.
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
extract() { # HELPER FUNCTION, with /etc moved into the work directory
  local body
  body=$(sed -n "/^$2() {/,/^}/p" "$root/deploy/integrations/$1")
  [[ -n $body ]] || fail "could not extract $2 from $1"
  printf '%s\n' "${body//\/etc\//$work/etc/}"
}

# --- stepanel-sitectl: a site's PHP is disabled only once PHP-FPM dropped it. ---
# shellcheck disable=SC2034 # read by the extracted functions
site=demo dedicated_php_root=$work/etc/stepanel/php-fpm/demo
for function in dedicated_php_units remove_dedicated_php reload_running_php_fpm remove_site_pools; do
  eval "$(extract stepanel-sitectl "$function")"
done
pools=$work/etc/php/8.3/fpm/pool.d
mkdir -p "$pools" "$work/etc/php-fpm.d" "$work/etc/systemd/system"
fault='' unit_state=active
systemctl() {
  case "$*" in
    list-unit-files*) [[ $fault != list ]] || return 1; printf 'php8.3-fpm.service enabled enabled\n' ;;
    show*) [[ $fault != show ]] || return 1; echo "$unit_state" ;;
    reload-or-restart*) [[ $fault != reload ]] || return 1; echo reload >> "$work/reloads" ;;
    stop*) [[ $fault != stop ]] || return 1; echo stop >> "$work/stops" ;;
  esac
}
for fault_case in list show reload; do
  printf '[demo]\n' > "$pools/stepanel-demo.conf"
  : > "$work/reloads"
  fault=$fault_case
  for attempt in first second; do
    if remove_site_pools 2>/dev/null; then fail "$attempt attempt reported the pool removed although $fault_case failed"; fi
    [[ ! -e $pools/stepanel-demo.conf ]] || fail "pool stayed configured after a $fault_case failure"
  done
  fault=''
  remove_site_pools || fail "retry after a $fault_case failure did not finish"
  [[ $(wc -l < "$work/reloads") == 1 ]] || fail "retry after a $fault_case failure did not reload PHP-FPM"
  [[ -z $(ls -A "$pools") ]] || fail "finished removal left files in $pools"
  remove_site_pools || fail 'repeating a finished removal failed'
  [[ $(wc -l < "$work/reloads") == 1 ]] || fail 'repeating a finished removal reloaded PHP-FPM'
done
printf '[demo]\n' > "$pools/stepanel-demo.conf"
unit_state=inactive fault=reload
remove_site_pools || fail 'a stopped PHP-FPM service blocked pool removal'

# A PHP version that is not installed is refused before the profile is written.
eval "$(extract stepanel-sitectl php_version_available)"
php_version_available 8.3 || fail 'an installed PHP version was refused'
if php_version_available 7.4; then fail 'a PHP version that is not installed was accepted'; fi
mv "$work/etc/php" "$work/etc/php.away"
php_version_available 8.0 || fail 'a host with a single PHP refused a version'
mv "$work/etc/php.away" "$work/etc/php"

unit=$work/etc/systemd/system/stepanel-php8.3-fpm@demo.service
printf '[Unit]\nDescription=StePanel PHP-FPM 8.3 for demo\n' > "$unit"
fault=stop
if remove_site_pools 2>/dev/null; then fail 'a dedicated PHP service that could not be stopped was reported removed'; fi
[[ -f $unit ]] || fail 'the unit of a running dedicated PHP service was deleted'
fault=''
remove_site_pools || fail 'stopping the dedicated PHP service was not retried'
[[ ! -e $unit ]] || fail 'the stopped dedicated PHP unit was kept'
printf 'ok: a site is reported disabled only after PHP-FPM dropped it, and retries finish the work\n'

# --- stepanel-dbctl: definitions are complete before the live tables move. ---
for function in mysql_export_definitions stop_restore_load; do eval "$(extract stepanel-dbctl "$function")"; done
# shellcheck disable=SC2034 # read by the extracted functions
engine=mysql
mysql_base_table_count() { echo 1; }
mysql_schema_object_count() { echo 1; }
mysql_accounts_query() { :; }
mysqldump() { echo "dump $*"; }
mariadb-dump() { echo "dump $*"; }
sql() {
  case $1 in
    *information_schema.VIEWS*) [[ $fault != views ]] || return 1; [[ $fault == noviews ]] || echo 7669657731 ;;
    *PROCESSLIST*) [[ $fault != sessions ]] || return 1; echo 42 ;;
    *'ACCOUNT LOCK'*) [[ $fault != lock ]] || return 1 ;;
    KILL*) echo "$1" >> "$work/killed" ;;
  esac
}
journal=$work/journal
mkdir "$journal"
fault=views status=0
( set -e; mysql_export_definitions shadow "$journal" live ) 2>"$work/views.err" || status=$?
[[ $status != 0 && ! -e $journal/views.sql && ! -e $journal/tables ]] || fail 'a failed view listing was exported as a database without views'
grep -Fq 'the live database was not changed' "$work/views.err" || fail 'the failed view listing was not reported'
fault=''
mysql_export_definitions shadow "$journal" live
grep -Fq 'shadow view1' "$journal/views.sql" || fail 'the view definition was not exported'
fault=noviews
mysql_export_definitions shadow "$journal" live
[[ ! -s $journal/views.sql ]] || fail 'a database without views exported some'
for fault_case in lock sessions; do
  fault=$fault_case
  if stop_restore_load shadow loader; then fail "a load whose $fault_case step failed was reported stopped"; fi
done
fault=''
stop_restore_load shadow loader
grep -Fqx 'KILL CONNECTION 42' "$work/killed" || fail 'the loader session was not ended'
printf 'ok: a failed view listing stops a restore before the live database changes\n'

# A failed creation keeps its pending record until its objects are gone.
# shellcheck disable=SC2034 # read by the extracted functions
registry=$work/registry
mkdir "$registry"
for function in remove_record drop_objects discard_failed_creation; do eval "$(extract stepanel-dbctl "$function")"; done
for engine in mysql postgresql; do
  echo pending-panel:demo:user > "$registry/db"
  sql() { [[ $1 != 'DROP DATABASE'* ]]; }
  if discard_failed_creation db user "$registry/db" 2>/dev/null; then fail "$engine cleanup with the server down reported success"; fi
  [[ -f $registry/db ]] || fail "$engine cleanup forgot a database it could not drop"
  sql() { :; }
  discard_failed_creation db user "$registry/db"
  [[ ! -e $registry/db ]] || fail "$engine cleanup kept a finished record"
done
[[ $(grep -c 'discard_failed_creation "' "$root/deploy/integrations/stepanel-dbctl") == 3 ]] || fail 'a database creation path does not use the checked cleanup'
printf 'ok: a partly created database stays recorded until it is removed\n'

# --- stepanel-appctl: a unit counts as stopped only when systemd says so. ---
eval "$(extract stepanel-appctl stop_unit)"
systemctl() { case $1 in stop) return "$stop_status" ;; show) [[ $unit_state != unreadable ]] && echo "$unit_state" ;; esac; }
stop_status=0 unit_state=active
stop_unit demo.service || fail 'a stopped unit was refused'
stop_status=5
for unit_state in inactive failed; do stop_unit demo.service || fail "a unit that is already $unit_state was refused"; done
for unit_state in active deactivating unreadable; do
  if stop_unit demo.service 2>/dev/null; then fail "a unit in state $unit_state was reported stopped"; fi
done
printf 'ok: a worker that did not stop is not deleted\n'

# --- stepanel-sitectl: deleting a site ends its sessions and removes its user. ---
eval "$(extract stepanel-sitectl delete_site_user)"
# shellcheck disable=SC2034 # read by the extracted function
site_user=sp-demo-00000000
sessions=1 present=1 stuck=0
pkill() { sessions=0; }
userdel() { if (( sessions || stuck )); then return 8; fi; present=0; }
getent() { (( present )); }
sleep() { :; }
delete_site_user || fail 'a site user with an open session was not deleted'
present=1 stuck=1
if delete_site_user 2>/dev/null; then fail 'a site user that could not be deleted was reported deleted'; fi
printf 'ok: a site user with open sessions is deleted, or the deletion fails\n'
