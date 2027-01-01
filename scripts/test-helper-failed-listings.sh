#!/usr/bin/env bash
# A privileged helper that cannot list what it must act on has to stop, not
# treat the failure as an empty list. Runs the helpers' own functions against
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
