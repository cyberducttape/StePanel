#!/usr/bin/env bash
# Abrupt whole-guest loss in the middle of a mutating operation, driven by
# deploy/lab/local-kvm-certification.sh (phase abrupt-loss-operations):
#
#   abrupt-loss-operation-drill.sh SCENARIO prepare   build the scenario's site and data
#   abrupt-loss-operation-drill.sh SCENARIO start     begin the operation and return once
#                                                     it is at the boundary to kill
#   (the harness kills the QEMU guest and boots it again)
#   abrupt-loss-operation-drill.sh SCENARIO verify    check customer data, the site over
#                                                     HTTP, and the job outcome
#
# Scenarios and the outcome each verify requires:
#
#   file-restore     Guest dies at restore:commit, after the restored files are
#                    live but before the restore journal commits. The site must
#                    hold exactly the pre-restore or the backed-up content, never
#                    a mix, and must hold the backed-up content if the job
#                    completed. HTTP must serve whichever is on disk.
#   database-restore Guest dies while the dump is loading into the live
#                    database. If the job completed, every table matches the
#                    backup. Otherwise the job must name the pre-restore safety
#                    backup, and restoring that backup must return every table
#                    to its pre-restore state. The site's PHP page must report
#                    the database state.
#   git-deploy       Guest dies at deploy:activate, after the new release
#                    replaced the site but before the activation journal
#                    recorded it. The original release must be back, the job
#                    must report the interruption, and no activation journal
#                    may remain. A fresh deploy must then succeed.
#   app-deploy       Guest dies at node-deploy:deploy-app, after a Node
#                    deployment moved the app to a new port but before the
#                    proxy followed. Recovery must roll back to the snapshot
#                    and the retried job must complete: manifest, systemd
#                    unit, listener and proxy all on the new port.
#   app-stop         Guest dies at app-stop:runtime-applied, after the panel
#                    stopped a running Node app but before the manifest
#                    recorded it. Startup recovery must restore the previous
#                    generation: manifest running, unit active, listener up
#                    and the proxy serving the app, with no activation journal
#                    left. A fresh stop must then succeed.
#   app-start        Guest dies at app-start:runtime-applied, after the panel
#                    started a stopped app but before the manifest recorded
#                    it. Recovery must return to the stopped generation
#                    (manifest stopped, unit inactive, no journal); a fresh
#                    start must then succeed.
#   app-restart      Guest dies at app-restart:runtime-applied. Recovery must
#                    leave the running generation whole (manifest running,
#                    unit active, proxy serving, no journal); a fresh restart
#                    must then succeed.
#   app-rollback     Guest dies at app-rollback:runtime-applied (or the point
#                    in DRILL_APP_POINT: manifest-written, proxy-applied,
#                    committed), while a rollback moves a Node app and its
#                    loopback proxy to the previous release's port. Before
#                    commit, recovery must return to the current release; at
#                    committed it must keep the previous release. Manifest,
#                    listener and proxy must agree, no journal may remain, and
#                    a fresh rollback must succeed.
#   retention        Guest dies at backup:prune, while scheduled-backup
#                    retention is deleting an old backup (renamed out of the
#                    inventory, not yet removed). Every backup the site still
#                    has must be whole (with its manifest), and retention must
#                    converge on its own: the half-deleted backup goes and the
#                    site keeps exactly keep_last backups.
#   backup-interrupted Guest dies at backup:commit, after a new backup's archive
#                    is verified but before it is published, while an earlier
#                    backup holds older content. The earlier backup must still
#                    be listed and verify, no partial backup may be listed, the
#                    site content must be unchanged, restoring the earlier
#                    backup must produce exactly its content, and a fresh backup
#                    must succeed.
#   control-plane    Guest dies while a client is updating a backup schedule in
#                    a loop. The stored value must be the last acknowledged
#                    write or the one in flight: no acknowledged write is lost
#                    and none appears that was never sent. Readiness, including
#                    the control-plane integrity check, must recover.
#
# The pause boundaries use STEPANEL_PAUSE_AT, which StePanel honors only with
# STEPANEL_UNSAFE_LAB=1. It is set in a /run systemd drop-in, so the reboot
# removes it. Run only on a disposable lab guest installed with --unsafe-lab.
set -Eeuo pipefail

[[ $EUID -eq 0 ]] || { echo 'abrupt-loss operation drill must run as root' >&2; exit 1; }
scenario=${1:?usage: abrupt-loss-operation-drill.sh file-restore|database-restore|git-deploy|app-deploy|app-stop|app-start|app-restart|app-rollback|retention|control-plane|backup-interrupted prepare|start|verify}
action=${2:?usage: abrupt-loss-operation-drill.sh SCENARIO prepare|start|verify}

: "${PANEL:=http://127.0.0.1:8090}"
: "${STEPANEL_ADMIN_USERNAME:=admin}"
: "${STEPANEL_ADMIN_PASSWORD:=ci-install-only-password}"
: "${STEPANEL_ADMIN_TOTP_SECRET:=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP}"
: "${DRILL_CONTENT_MB:=50}"
: "${DRILL_DB_DOUBLINGS:=18}"
: "${DRILL_LOAD_DELAY:=3}"
: "${DRILL_GIT_REPOSITORY:=https://github.com/octocat/Hello-World.git}"
: "${DRILL_GIT_REF:=master}"

grep -q '^STEPANEL_UNSAFE_LAB="\?1"\?$' /etc/ste-panel.env || {
  echo 'refusing to run: /etc/ste-panel.env is not an --unsafe-lab install' >&2
  exit 1
}

: "${DRILL_RUN_SUFFIX:=$(date -u +%y%m%d%H%M)}"
[[ $DRILL_RUN_SUFFIX =~ ^[a-zA-Z0-9_-]{1,16}$ ]] || { echo 'invalid DRILL_RUN_SUFFIX' >&2; exit 1; }
state_dir=/var/lib/stepanel-cert/$scenario-$DRILL_RUN_SUFFIX
recovery_root=/var/www/sites/.stepanel-recovery
pause_dir=/var/lib/ste-panel/pause-markers
install -d -m 0700 "$state_dir"
site_scenario=$scenario
[[ $site_scenario != database-restore ]] || site_scenario=dbrestore
# Site names are at most 32 characters; keep this one short.
[[ $site_scenario != backup-interrupted ]] || site_scenario=bkintr
[[ $site_scenario != app-deploy ]] || site_scenario=appdeploy
[[ $site_scenario != app-stop ]] || site_scenario=appstop
[[ $site_scenario != app-start ]] || site_scenario=appstart
[[ $site_scenario != app-restart ]] || site_scenario=apprestart
[[ $site_scenario != app-rollback ]] || site_scenario=approllback
site=drill-${site_scenario}-${DRILL_RUN_SUFFIX}
domain=$site.localhost
# shellcheck source=../integrations/stepanel-site-location.sh
. /usr/local/lib/stepanel/site-location.sh
stepanel_site_location "$site" || { echo "could not resolve location for $site" >&2; exit 1; }
public=$public_root

service=stepanel.service
# App start, stop, restart and rollback run in the panel's request handler;
# every other drilled operation is a durable job in the worker when one runs.
if [[ $scenario != app-stop && $scenario != app-start && $scenario != app-restart && $scenario != app-rollback ]] && systemctl is-enabled --quiet stepanel-worker.service 2>/dev/null; then
  service=stepanel-worker.service
fi
dropin_dir=/run/systemd/system/$service.d
dropin=$dropin_dir/abrupt-loss-drill.conf

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
cookies=$work/cookies.txt

fail() { echo "$scenario $action: $*" >&2; exit 1; }

wait_panel_ready() {
  for _ in $(seq 1 300); do
    curl --fail --silent --max-time 5 "$PANEL/readyz" >/dev/null && return 0
    sleep 1
  done
  fail "panel readiness did not recover: $(curl --silent --max-time 5 "$PANEL/readyz" || true)"
}

login() {
  # A TOTP code is accepted once; start each login in a fresh 30 s window.
  sleep $((31 - $(date +%s) % 30))
  local totp
  totp=$(python3 - "$STEPANEL_ADMIN_TOTP_SECRET" <<'PY'
import base64, hashlib, hmac, struct, sys, time
secret = sys.argv[1].strip().upper()
secret += "=" * ((8 - len(secret) % 8) % 8)
digest = hmac.new(base64.b32decode(secret), struct.pack(">Q", int(time.time()) // 30), hashlib.sha1).digest()
offset = digest[-1] & 0x0f
print(f"{(struct.unpack('>I', digest[offset:offset + 4])[0] & 0x7fffffff) % 1000000:06d}")
PY
)
  rm -f -- "$cookies"
  curl --fail --silent --show-error --max-time 10 -c "$cookies" "$PANEL/login" >/dev/null
  curl --fail --silent --show-error --max-time 10 -L -b "$cookies" -c "$cookies" \
    --data-urlencode "username=$STEPANEL_ADMIN_USERNAME" \
    --data-urlencode "password=$STEPANEL_ADMIN_PASSWORD" \
    --data-urlencode "totp=$totp" "$PANEL/login" >/dev/null
  session=$(awk '$6 == "stepanel_session" {print $7}' "$cookies")
  csrf=$(awk '$6 == "stepanel_csrf" {print $7}' "$cookies")
  [[ -n $session && -n $csrf ]] || fail 'login did not issue session and CSRF cookies'
  cookie_header="stepanel_session=$session; stepanel_csrf=$csrf"
}

api() {
  local method=$1 path=$2 body=${3:-}
  if [[ -n $body ]]; then
    curl --fail --silent --show-error --max-time 60 -X "$method" -H "Cookie: $cookie_header" -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' --data "$body" "$PANEL$path"
  else
    curl --fail --silent --show-error --max-time 60 -X "$method" -H "Cookie: $cookie_header" -H "X-CSRF-Token: $csrf" "$PANEL$path"
  fi
}

json() { python3 -c "import json, sys; print(json.dumps(dict(zip(sys.argv[1::2], sys.argv[2::2]))))" "$@"; }
field() { python3 -c 'import json, sys; value = json.loads(sys.argv[1]).get(sys.argv[2], ""); print(value if isinstance(value, str) else json.dumps(value))' "$1" "$2"; }
job_id_of() { field "$1" job_id; }
job_state() { field "$(api GET "/api/jobs/$1")" state; }
job_error() { field "$(api GET "/api/jobs/$1")" error; }

wait_terminal() {
  local job=$1 state=''
  for _ in $(seq 1 900); do
    state=$(job_state "$job")
    case "$state" in completed|failed|dead-letter|cancelled) printf '%s' "$state"; return 0 ;; esac
    sleep 1
  done
  printf '%s' "${state:-unknown}"
  return 1
}

require_completed() {
  local job=$1 what=$2 final
  [[ -n $job ]] || fail "$what was not queued"
  final=$(wait_terminal "$job") || fail "$what job $job did not finish ($final)"
  [[ $final == completed ]] || fail "$what job $job ended $final: $(job_error "$job")"
}

create_site() {
  local response
  response=$(api POST /api/sites "$(json site "$site" template php)")
  require_completed "$(job_id_of "$response")" "site creation for $site"
  stepanel_site_location "$site" || fail "could not resolve document root for $site"
  public=$public_root
  [[ -d $public && ! -L $public ]] || fail "document root for $site is missing or unsafe: $public"
}

latest_backup() {
  api GET "/api/backups?site=$site" | python3 -c 'import json, sys; items = json.load(sys.stdin).get("backups", []); print(items[0]["path"].rstrip("/").rsplit("/", 1)[-1] if items else "")'
}

backup_site() {
  local include=$1 response
  response=$(api POST /api/backups "{\"site\":\"$site\",\"include_databases\":$include}")
  require_completed "$(job_id_of "$response")" "backup of $site"
  latest_backup
}

# snapshot prints a sorted checksum list of every regular file under public,
# relative to it, so two snapshots compare equal only for identical trees.
snapshot() { (cd "$public" && find . -type f -print0 | sort -z | xargs -0 -r sha256sum); }

publish_route() {
  # This lab calls the helper directly rather than through the root broker.
  # Pass the persisted account identity for account-placed sites; retain the
  # legacy helper shape only for legacy sites created by the smoke fixture.
  stepanel_site_location "$site" || fail "could not resolve location for $site"
  if (( site_placed )); then
    STEPANEL_UNSAFE_LAB=1 /usr/local/sbin/stepanel-sitectl seal "$site" "$site_location_user"
  else
    STEPANEL_UNSAFE_LAB=1 /usr/local/sbin/stepanel-sitectl seal "$site"
  fi
  if command -v selinuxenabled >/dev/null 2>&1 && selinuxenabled; then
    label=$(stat -c %C -- "$public")
    [[ $label == *:httpd_user_content_t:* ]] || fail "document root has non-web SELinux label $label"
  fi
  /usr/local/sbin/stepanel-vhostctl apply "$site" "$domain"
}

# probe fetches a page of the site through the configured web server.
probe() {
  local path=$1 scheme=http port=80
  if [[ $(sed -n 's/^STEPANEL_WEBSERVER="\{0,1\}\([^"]*\)"\{0,1\}$/\1/p' /etc/ste-panel.env) == caddy ]]; then
    scheme=https port=443
  fi
  for _ in $(seq 1 30); do
    if curl --fail --silent --insecure --location --max-time 5 --resolve "$domain:$port:127.0.0.1" "$scheme://$domain$path"; then
      return 0
    fi
    sleep 1
  done
  return 1
}

set_pause() {
  rm -rf -- "$pause_dir"
  mkdir -p "$dropin_dir"
  printf '%s\n' '[Service]' "Environment=STEPANEL_PAUSE_AT=$1" "Environment=STEPANEL_PAUSE_MARKER_DIR=$pause_dir" > "$dropin"
  systemctl daemon-reload
  systemctl restart "$service"
  wait_panel_ready
}

wait_pause() {
  local marker=$pause_dir/${1/:/-} job state iteration=0
  for _ in $(seq 1 600); do
    [[ -f $marker ]] && { sync; return 0; }
    iteration=$((iteration + 1))
    if (( iteration % 4 == 0 )) && [[ -s $state_dir/job ]]; then
      job=$(<"$state_dir/job")
      state=$(job_state "$job" 2>/dev/null || true)
      case $state in
        queued|running|'') ;;
        *) fail "operation $job ended $state before pause boundary $1" ;;
      esac
    fi
    sleep 0.5
  done
  fail "operation never reached pause boundary $1"
}

clear_pause_after_reboot() {
  # The drop-in lived on /run; it must be gone after the reboot.
  [[ ! -e $dropin ]] || fail "pause drop-in $dropin survived the reboot"
  rm -rf -- "$pause_dir"
}

# --- file-restore ------------------------------------------------------------
write_file_state() {
  local label=$1 owner
  owner=$(stat -c %U:%G "$public")
  find "$public" -mindepth 1 -delete
  printf '<?php echo "DRILL_STATE_%s";\n' "$label" > "$public/index.php"
  for i in $(seq 1 $((DRILL_CONTENT_MB / 10))); do
    head -c $((10 << 20)) /dev/urandom > "$public/asset-$label-$i.bin"
  done
  chown -R "$owner" "$public"
}

file_restore() {
  case "$action" in
    prepare)
      login
      create_site
      write_file_state A
      snapshot > "$state_dir/backup.sha256"
      backup_site false > "$state_dir/backup-name"
      [[ -s $state_dir/backup-name ]] || fail 'backup of state A is not listed'
      write_file_state B
      snapshot > "$state_dir/before.sha256"
      publish_route
      probe / | grep -Fq DRILL_STATE_B || fail 'site does not serve state B before the restore'
      echo "prepared $site: backup holds state A, site serves state B"
      ;;
    start)
      set_pause "${DRILL_PAUSE_AT:-restore:commit}"
      login
      response=$(api POST /api/backups/restore-files "$(json site "$site" backup "$(<"$state_dir/backup-name")" confirm RESTORE_FILES)")
      job=$(job_id_of "$response")
      [[ -n $job ]] || fail "file restore was not queued: $response"
      printf '%s\n' "$job" > "$state_dir/job"
      sync
      wait_pause "${DRILL_PAUSE_AT:-restore:commit}"
      echo "file restore $job paused at ${DRILL_PAUSE_AT:-restore:commit}"
      ;;
    verify)
      clear_pause_after_reboot
      wait_panel_ready
      login
      job=$(<"$state_dir/job")
      final=$(wait_terminal "$job") || fail "interrupted restore $job did not finish ($final)"
      snapshot > "$work/after.sha256"
      if cmp -s "$work/after.sha256" "$state_dir/backup.sha256"; then
        on_disk=A
      elif cmp -s "$work/after.sha256" "$state_dir/before.sha256"; then
        on_disk=B
      else
        diff "$state_dir/backup.sha256" "$work/after.sha256" >&2 || true
        fail 'site content is neither the backed-up nor the pre-restore tree'
      fi
      [[ $final != completed || $on_disk == A ]] || fail "restore job completed but the site holds state $on_disk"
      probe / | grep -Fq "DRILL_STATE_$on_disk" || fail "site does not serve state $on_disk, which is on disk"
      response=$(api POST /api/backups/restore-files "$(json site "$site" backup "$(<"$state_dir/backup-name")" confirm RESTORE_FILES)")
      require_completed "$(job_id_of "$response")" 'fresh file restore'
      snapshot | cmp -s - "$state_dir/backup.sha256" || fail 'fresh file restore did not produce the backed-up tree'
      probe / | grep -Fq DRILL_STATE_A || fail 'site does not serve state A after the fresh restore'
      echo "interrupted file restore $job ended $final with state $on_disk intact; fresh restore served state A"
      ;;
  esac
}

# --- database-restore --------------------------------------------------------
db_name=$(printf 'dr_%s_%s' "$DRILL_RUN_SUFFIX" "${scenario//-/_}")
db_user=$(printf 'du_%s_%s' "$DRILL_RUN_SUFFIX" "${scenario//-/_}")
db_password=drill-database-restore-password-1234

sql() {
  local client
  client=$(command -v mariadb || command -v mysql) || fail 'no MariaDB client'
  "$client" --no-defaults --protocol=socket -N -B "$db_name" -e "$1"
}

# db_checksum prints one line per table: name, row count, and a checksum over
# every column, so a partly restored database cannot match either state.
db_checksum() {
  local i
  for i in $(seq 1 8); do
    printf 't%s %s\n' "$i" "$(sql "SELECT COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT_WS('|', id, state, pad))), 0) FROM t$i" | tr '\t' ' ')"
  done
}

database_restore() {
  case "$action" in
    prepare)
      login
      create_site
      api POST /api/databases "$(json name "$db_name" user "$db_user" site "$site" password "$db_password" encoding utf8mb4)" >/dev/null \
        || fail "could not create managed database $db_name"
      {
        for i in $(seq 1 8); do
          printf 'CREATE TABLE t%s (id INT AUTO_INCREMENT PRIMARY KEY, state VARCHAR(16) NOT NULL, pad CHAR(64) NOT NULL);\n' "$i"
          printf "INSERT INTO t%s (state, pad) VALUES ('backup', SHA2(RAND(), 256));\n" "$i"
          for _ in $(seq 1 "$DRILL_DB_DOUBLINGS"); do
            printf "INSERT INTO t%s (state, pad) SELECT 'backup', SHA2(RAND(), 256) FROM t%s;\n" "$i" "$i"
          done
        done
      } | /usr/local/sbin/stepanel-dbctl restore-dump "$db_name" "$site"
      db_checksum > "$state_dir/backup.sum"
      backup_site true > "$state_dir/backup-name"
      [[ -s $state_dir/backup-name ]] || fail 'database backup is not listed'
      for i in $(seq 1 8); do sql "UPDATE t$i SET state = 'pre'"; done
      db_checksum > "$state_dir/before.sum"
      owner=$(stat -c %U:%G "$public")
      cat > "$public/index.php" <<PHP
<?php
\$db = new mysqli('localhost', '$db_user', '$db_password', '$db_name');
\$row = \$db->query('SELECT state FROM t1 WHERE id = 1')->fetch_row();
echo 'DRILL_DB_STATE=' . \$row[0];
PHP
      chown "$owner" "$public/index.php"
      publish_route
      probe / | grep -Fq DRILL_DB_STATE=pre || fail 'site does not report the pre-restore database state'
      echo "prepared $db_name with $((8 << DRILL_DB_DOUBLINGS)) rows; backup holds state 'backup', database holds 'pre'"
      ;;
    start)
      login
      response=$(api POST /api/backups/restore-database "$(json site "$site" backup "$(<"$state_dir/backup-name")" database "$db_name" confirm RESTORE_DATABASE)")
      job=$(job_id_of "$response")
      [[ -n $job ]] || fail "database restore was not queued: $response"
      printf '%s\n' "$job" > "$state_dir/job"
      sync
      # The restore writes this marker just before it starts loading the dump.
      for _ in $(seq 1 1200); do
        [[ -f $recovery_root/database-restore-$job.json ]] && break
        [[ $(job_state "$job") == running || $(job_state "$job") == queued ]] || fail "database restore ended $(job_state "$job") before its load started"
        sleep 0.5
      done
      [[ -f $recovery_root/database-restore-$job.json ]] || fail 'database restore load never started'
      field "$(<"$recovery_root/database-restore-$job.json")" safety_backup > "$state_dir/first-safety"
      [[ -s $state_dir/first-safety ]] || fail 'database restore marker does not name its safety backup'
      sleep "$DRILL_LOAD_DELAY"
      [[ $(job_state "$job") == running ]] || fail "database restore finished within ${DRILL_LOAD_DELAY}s of starting its load; raise DRILL_DB_DOUBLINGS so the kill lands mid-load"
      sync
      echo "database restore $job is loading into $db_name"
      ;;
    verify)
      wait_panel_ready
      # The helper loads into a shadow database and swaps it in, so the live
      # tables are only ever the pre-restore or the restored state, even
      # while a retry of the job is loading.
      db_checksum > "$work/boot.sum"
      if cmp -s "$work/boot.sum" "$state_dir/before.sum"; then
        live='untouched'
      elif cmp -s "$work/boot.sum" "$state_dir/backup.sum"; then
        live='fully restored'
      else
        fail 'database holds neither its pre-restore nor its restored state after the kill'
      fi
      login
      job=$(<"$state_dir/job")
      first_safety=$(<"$state_dir/first-safety")
      final=$(wait_terminal "$job") || fail "interrupted database restore $job did not finish ($final)"
      db_checksum > "$work/after.sum"
      leftovers=$(find /var/lib/stepanel-privileged/db-managed -maxdepth 1 -name 'stepanel_restore_*' -printf '%f ')
      [[ -z $leftovers ]] || fail "restore records remain after the job ended: $leftovers"
      [[ -z $(sql "SELECT SCHEMA_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME LIKE 'stepanel\\_%'") ]] || fail 'restore shadow or retired databases remain after the job ended'
      if [[ $final == completed ]]; then
        cmp -s "$work/after.sum" "$state_dir/backup.sum" || fail 'restore job completed but the database does not match the backup'
        [[ ! -e $recovery_root/database-restore-$job.json ]] || fail 'completed restore left its in-progress marker'
        result_safety=$(python3 -c 'import json, os, sys; print(os.path.basename((json.loads(sys.argv[1]).get("restore") or {}).get("safety_backup", "")))' "$(api GET "/api/jobs/$job")")
        [[ $result_safety == "$first_safety" ]] || fail "retried restore reports safety backup '$result_safety', not the first attempt's $first_safety"
        probe / | grep -Fq DRILL_DB_STATE=backup || fail 'site does not report the restored database state'
        echo "interrupted database restore $job left the database $live after the kill and completed on retry with the first safety backup $first_safety; all 8 tables match the backup"
        return
      fi
      error=$(job_error "$job")
      [[ $error == *'the live database was not changed'* || $error == *'did not report completion'* ]] || fail "database restore $job ended $final without its restore outcome: $error"
      [[ $error == *"$first_safety"* ]] || fail "database restore error does not name the first safety backup $first_safety: $error"
      cmp -s "$work/after.sum" "$state_dir/before.sum" || cmp -s "$work/after.sum" "$state_dir/backup.sum" || fail 'failed restore left the database in neither state'
      api POST /api/backups/verify "$(json site "$site" backup "$first_safety")" >/dev/null || fail "named safety backup $first_safety does not verify"
      response=$(api POST /api/backups/restore-database "$(json site "$site" backup "$first_safety" database "$db_name" confirm RESTORE_DATABASE)")
      require_completed "$(job_id_of "$response")" "restore of safety backup $first_safety"
      db_checksum | cmp -s - "$state_dir/before.sum" || fail "restoring safety backup $first_safety did not return the database to its pre-restore state"
      probe / | grep -Fq DRILL_DB_STATE=pre || fail 'site does not report the recovered pre-restore state'
      echo "interrupted database restore $job left the database $live and ended $final; restoring named safety backup $first_safety recovered all 8 tables"
      ;;
  esac
}

# --- git-deploy ----------------------------------------------------------------
git_deploy() {
  case "$action" in
    prepare)
      login
      create_site
      owner=$(stat -c %U:%G "$public")
      printf '<?php echo "DRILL_GIT_ORIGINAL";\n' > "$public/index.php"
      printf '%s\n' 'original release survives an interrupted deployment' > "$public/original-release.txt"
      chown -R "$owner" "$public"
      snapshot > "$state_dir/original.sha256"
      publish_route
      probe / | grep -Fq DRILL_GIT_ORIGINAL || fail 'site does not serve the original release'
      echo "prepared $site with its original release"
      ;;
    start)
      set_pause "${DRILL_PAUSE_AT:-deploy:activate}"
      login
      response=$(api POST /api/sites/git-deploy "$(json site "$site" repository "$DRILL_GIT_REPOSITORY" ref "$DRILL_GIT_REF")")
      job=$(job_id_of "$response")
      [[ -n $job ]] || fail "Git deploy was not queued: $response"
      printf '%s\n' "$job" > "$state_dir/job"
      sync
      wait_pause "${DRILL_PAUSE_AT:-deploy:activate}"
      echo "Git deploy $job paused at ${DRILL_PAUSE_AT:-deploy:activate}"
      ;;
    verify)
      clear_pause_after_reboot
      wait_panel_ready
      login
      job=$(<"$state_dir/job")
      final=$(wait_terminal "$job") || fail "interrupted deploy $job did not finish ($final)"
      [[ $final == failed || $final == dead-letter ]] || fail "interrupted deploy $job ended $final; activation was not committed"
      [[ $(job_error "$job") == *interrupted* ]] || fail "interrupted deploy $job does not report the interruption: $(job_error "$job")"
      snapshot | cmp -s - "$state_dir/original.sha256" || fail 'site does not hold exactly the original release'
      probe / | grep -Fq DRILL_GIT_ORIGINAL || fail 'site does not serve the original release'
      if find "$recovery_root" -maxdepth 1 -type f -name 'release-activation-*.json' -print -quit | grep -q .; then
        fail 'a release activation journal remains after recovery'
      fi
      response=$(api POST /api/sites/git-deploy "$(json site "$site" repository "$DRILL_GIT_REPOSITORY" ref "$DRILL_GIT_REF")")
      require_completed "$(job_id_of "$response")" 'fresh Git deploy'
      echo "interrupted deploy $job ended $final with the original release served; fresh deploy completed"
      ;;
  esac
}

# --- app-deploy ----------------------------------------------------------------
app_manifest=/var/lib/ste-panel/apps
# Each app scenario has its own ports: an earlier scenario's app keeps its
# port, and StePanel refuses a port another site's app uses or that is busy.
case $scenario in
  app-stop) app_port_base=38220 ;;
  app-start) app_port_base=38230 ;;
  app-restart) app_port_base=38240 ;;
  app-rollback) app_port_base=38250 ;;
  *) app_port_base=38210 ;;
esac
: "${DRILL_APP_PORT_BEFORE:=$((app_port_base + 1))}"
: "${DRILL_APP_PORT_AFTER:=$((app_port_base + 2))}"

# install_app_runtime puts a Node application in the site and prints the Node
# version to deploy: the installed one, or (with STEPANEL_INSTALL_NODE=0) a
# stand-in runtime in nvm's layout whose node serves the site directory, as
# in app-lifecycle-smoke.sh.
install_app_runtime() {
  local nvm_dir=/opt/stepanel/.nvm version stub_dir owner
  owner=$(stat -c %U:%G "$public")
  printf '{"private": true, "scripts": {"start": "node server.js"}}\n' > "$public/package.json"
  printf "require('http').createServer((req, res) => res.end('DRILL_APP\\\\n')).listen(Number(process.env.PORT), '127.0.0.1');\n" > "$public/server.js"
  printf 'DRILL_APP\n' > "$public/index.html"
  chown "$owner" "$public/package.json" "$public/server.js" "$public/index.html"
  if [[ -f $nvm_dir/nvm.sh ]]; then
    version=$(find "$nvm_dir/versions/node" -mindepth 1 -maxdepth 1 -type d -name 'v*' -printf '%f\n' 2>/dev/null | sort -V | tail -n 1)
    version=${version#v}
    [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "no installed Node version under $nvm_dir"
  else
    version=22.0.0
    stub_dir="$nvm_dir/versions/node/v$version"
    install -d -m 0755 "$nvm_dir" "$stub_dir/bin" "$stub_dir/lib/node_modules/npm/bin"
    printf '#!/bin/sh\nif [ "$1" = --version ]; then echo v%s; exit 0; fi\nexec python3 -m http.server "$PORT" --bind 127.0.0.1 --directory "$PWD"\n' "$version" > "$stub_dir/bin/node"
    printf '// stand-in npm\n' > "$stub_dir/lib/node_modules/npm/bin/npm-cli.js"
    chmod 0755 "$stub_dir/bin/node"
    chmod 0644 "$stub_dir/lib/node_modules/npm/bin/npm-cli.js"
  fi
  printf '%s' "$version"
}

deploy_app() {
  local port=$1 version=$2
  api POST /api/deployments "$(python3 -c 'import json, sys; print(json.dumps({"site": sys.argv[1], "domain": sys.argv[2], "node_version": sys.argv[3], "port": int(sys.argv[4]), "backend": "http://127.0.0.1:" + sys.argv[4]}))' "$site" "$domain" "$version" "$port")"
}

manifest_port() {
  python3 -c 'import json, sys; print(json.load(open(sys.argv[1])).get("port", ""))' "$app_manifest/$site.json" 2>/dev/null || true
}

listening_on() {
  ss -ltnH "sport = :$1" | grep -q .
}

app_deploy() {
  case "$action" in
    prepare)
      login
      create_site
      version=$(install_app_runtime)
      printf '%s\n' "$version" > "$state_dir/node-version"
      require_completed "$(job_id_of "$(deploy_app "$DRILL_APP_PORT_BEFORE" "$version")")" 'initial app deployment'
      [[ $(manifest_port) == "$DRILL_APP_PORT_BEFORE" ]] || fail "initial manifest port is $(manifest_port)"
      probe / | grep -Fq DRILL_APP || fail 'the app is not served through the proxy'
      echo "prepared $site with its app on port $DRILL_APP_PORT_BEFORE"
      ;;
    start)
      set_pause "${DRILL_PAUSE_AT:-node-deploy:deploy-app}"
      login
      response=$(deploy_app "$DRILL_APP_PORT_AFTER" "$(<"$state_dir/node-version")")
      job=$(job_id_of "$response")
      [[ -n $job ]] || fail "app deployment was not queued: $response"
      printf '%s\n' "$job" > "$state_dir/job"
      sync
      wait_pause "${DRILL_PAUSE_AT:-node-deploy:deploy-app}"
      echo "app deployment $job paused at ${DRILL_PAUSE_AT:-node-deploy:deploy-app}"
      ;;
    verify)
      clear_pause_after_reboot
      wait_panel_ready
      login
      job=$(<"$state_dir/job")
      final=$(wait_terminal "$job") || fail "interrupted app deployment $job did not finish ($final)"
      # Recovery rolls back to the pre-deployment snapshot, then the retried
      # job deploys again, so the requested deployment must be complete and
      # every layer must agree on it.
      [[ $final == completed ]] || fail "interrupted app deployment $job ended $final: $(job_error "$job")"
      [[ $(manifest_port) == "$DRILL_APP_PORT_AFTER" ]] || fail "the manifest records port $(manifest_port), not the deployed $DRILL_APP_PORT_AFTER"
      systemctl is-active --quiet "stepanel-app-$site.service" || fail "stepanel-app-$site.service is not running"
      for _ in $(seq 1 30); do listening_on "$DRILL_APP_PORT_AFTER" && break; sleep 1; done
      listening_on "$DRILL_APP_PORT_AFTER" || fail "nothing listens on the deployed port $DRILL_APP_PORT_AFTER"
      ! listening_on "$DRILL_APP_PORT_BEFORE" || fail "the previous port $DRILL_APP_PORT_BEFORE is still served"
      probe / | grep -Fq DRILL_APP || fail 'the app is not served through the proxy after recovery'
      echo "interrupted app deployment $job completed after recovery; manifest, unit, listener and proxy agree on port $DRILL_APP_PORT_AFTER"
      ;;
  esac
}

# --- app-stop ------------------------------------------------------------------
unit_active() { systemctl is-active --quiet "stepanel-app-$site.service"; }

app_state() {
  python3 -c 'import json, sys; print(json.load(open(sys.argv[1])).get("state", ""))' "$app_manifest/$site.json" 2>/dev/null || true
}

app_stop() {
  case "$action" in
    prepare)
      login
      create_site
      version=$(install_app_runtime)
      require_completed "$(job_id_of "$(deploy_app "$DRILL_APP_PORT_BEFORE" "$version")")" 'app deployment'
      [[ $(app_state) == running ]] || fail "deployed app state is $(app_state)"
      unit_active || fail "stepanel-app-$site.service is not running after deployment"
      probe / | grep -Fq DRILL_APP || fail 'the app is not served through the proxy'
      echo "prepared $site with a running app on port $DRILL_APP_PORT_BEFORE"
      ;;
    start)
      set_pause app-stop:runtime-applied
      login
      # The request blocks at the pause until the guest dies; run it detached
      # so this step returns once the boundary is reached.
      setsid curl --silent --max-time 600 -X POST -H "Cookie: $cookie_header" -H "X-CSRF-Token: $csrf" \
        "$PANEL/api/apps/$site/stop" > "$state_dir/stop-response" 2>&1 < /dev/null &
      disown
      wait_pause app-stop:runtime-applied
      ! unit_active || fail 'the app unit is still active at the pause boundary'
      [[ $(app_state) == running ]] || fail "the manifest already records $(app_state) at the pause boundary"
      echo "app stop for $site paused at app-stop:runtime-applied: unit stopped, manifest still running"
      ;;
    verify)
      clear_pause_after_reboot
      wait_panel_ready
      login
      [[ $(app_state) == running ]] || fail "the manifest records $(app_state) after recovery, want the previous running generation"
      for _ in $(seq 1 30); do unit_active && break; sleep 1; done
      unit_active || fail "stepanel-app-$site.service is not running after recovery"
      for _ in $(seq 1 30); do listening_on "$DRILL_APP_PORT_BEFORE" && break; sleep 1; done
      listening_on "$DRILL_APP_PORT_BEFORE" || fail "nothing listens on the app port $DRILL_APP_PORT_BEFORE after recovery"
      probe / | grep -Fq DRILL_APP || fail 'the app is not served through the proxy after recovery'
      if compgen -G "$app_manifest/.activation-*.json" > /dev/null; then
        fail "an activation journal survived recovery: $(ls "$app_manifest"/.activation-*.json)"
      fi
      api POST "/api/apps/$site/stop" > /dev/null || fail 'a fresh app stop after recovery failed'
      [[ $(app_state) == stopped ]] || fail "a fresh stop left the manifest at $(app_state)"
      ! unit_active || fail 'a fresh stop left the app unit active'
      echo "interrupted app stop recovered to the running generation (manifest, unit, listener and proxy agree); a fresh stop succeeded"
      ;;
  esac
}

# --- app-start / app-restart -----------------------------------------------------
# post_app_action_detached sends an app action that will block at its pause
# boundary until the guest dies, so this step returns once the boundary is
# reached.
post_app_action_detached() {
  setsid curl --silent --max-time 600 -X POST -H "Cookie: $cookie_header" -H "X-CSRF-Token: $csrf" \
    "$PANEL/api/apps/$site/$1" > "$state_dir/$1-response" 2>&1 < /dev/null &
  disown
}

no_activation_journal() {
  if compgen -G "$app_manifest/.activation-*.json" > /dev/null; then
    fail "an activation journal survived recovery: $(ls "$app_manifest"/.activation-*.json)"
  fi
}

app_start() {
  case "$action" in
    prepare)
      login
      create_site
      version=$(install_app_runtime)
      require_completed "$(job_id_of "$(deploy_app "$DRILL_APP_PORT_BEFORE" "$version")")" 'app deployment'
      api POST "/api/apps/$site/stop" > /dev/null || fail 'could not stop the deployed app'
      [[ $(app_state) == stopped ]] || fail "stopped app state is $(app_state)"
      ! unit_active || fail "stepanel-app-$site.service is still active after the stop"
      echo "prepared $site with a stopped app on port $DRILL_APP_PORT_BEFORE"
      ;;
    start)
      set_pause app-start:runtime-applied
      login
      post_app_action_detached start
      wait_pause app-start:runtime-applied
      unit_active || fail 'the app unit is not active at the pause boundary'
      [[ $(app_state) == stopped ]] || fail "the manifest already records $(app_state) at the pause boundary"
      echo "app start for $site paused at app-start:runtime-applied: unit active, manifest still stopped"
      ;;
    verify)
      clear_pause_after_reboot
      wait_panel_ready
      login
      [[ $(app_state) == stopped ]] || fail "the manifest records $(app_state) after recovery, want the previous stopped generation"
      ! unit_active || fail "stepanel-app-$site.service is active after recovery, want the stopped generation"
      ! listening_on "$DRILL_APP_PORT_BEFORE" || fail "the app port $DRILL_APP_PORT_BEFORE is served after recovery"
      no_activation_journal
      api POST "/api/apps/$site/start" > /dev/null || fail 'a fresh app start after recovery failed'
      [[ $(app_state) == running ]] || fail "a fresh start left the manifest at $(app_state)"
      for _ in $(seq 1 30); do unit_active && break; sleep 1; done
      unit_active || fail 'a fresh start left the app unit inactive'
      probe / | grep -Fq DRILL_APP || fail 'the app is not served through the proxy after a fresh start'
      echo "interrupted app start recovered to the stopped generation; a fresh start succeeded and the proxy serves the app"
      ;;
  esac
}

app_restart() {
  case "$action" in
    prepare)
      login
      create_site
      version=$(install_app_runtime)
      require_completed "$(job_id_of "$(deploy_app "$DRILL_APP_PORT_BEFORE" "$version")")" 'app deployment'
      [[ $(app_state) == running ]] || fail "deployed app state is $(app_state)"
      unit_active || fail "stepanel-app-$site.service is not running after deployment"
      echo "prepared $site with a running app on port $DRILL_APP_PORT_BEFORE"
      ;;
    start)
      set_pause app-restart:runtime-applied
      login
      post_app_action_detached restart
      wait_pause app-restart:runtime-applied
      [[ $(app_state) == running ]] || fail "the manifest records $(app_state) at the pause boundary"
      echo "app restart for $site paused at app-restart:runtime-applied"
      ;;
    verify)
      clear_pause_after_reboot
      wait_panel_ready
      login
      [[ $(app_state) == running ]] || fail "the manifest records $(app_state) after recovery"
      for _ in $(seq 1 30); do unit_active && break; sleep 1; done
      unit_active || fail "stepanel-app-$site.service is not running after recovery"
      for _ in $(seq 1 30); do listening_on "$DRILL_APP_PORT_BEFORE" && break; sleep 1; done
      listening_on "$DRILL_APP_PORT_BEFORE" || fail "nothing listens on the app port $DRILL_APP_PORT_BEFORE after recovery"
      probe / | grep -Fq DRILL_APP || fail 'the app is not served through the proxy after recovery'
      no_activation_journal
      api POST "/api/apps/$site/restart" > /dev/null || fail 'a fresh app restart after recovery failed'
      [[ $(app_state) == running ]] || fail "a fresh restart left the manifest at $(app_state)"
      for _ in $(seq 1 30); do unit_active && break; sleep 1; done
      unit_active || fail 'a fresh restart left the app unit inactive'
      echo "interrupted app restart recovered to the running generation; a fresh restart succeeded"
      ;;
  esac
}

# --- app-rollback ----------------------------------------------------------------
backup_port() {
  python3 -c 'import json, sys; print(json.load(open(sys.argv[1])).get("port", ""))' "$app_manifest/$site.json.bak" 2>/dev/null || true
}

app_rollback() {
  local point=${DRILL_APP_POINT:-runtime-applied} current=$DRILL_APP_PORT_AFTER previous=$DRILL_APP_PORT_BEFORE
  case $point in runtime-applied|manifest-written|proxy-applied|committed) ;; *) fail "unknown DRILL_APP_POINT $point" ;; esac
  case "$action" in
    prepare)
      login
      create_site
      version=$(install_app_runtime)
      require_completed "$(job_id_of "$(deploy_app "$previous" "$version")")" 'first app deployment'
      require_completed "$(job_id_of "$(deploy_app "$current" "$version")")" 'second app deployment'
      [[ $(manifest_port) == "$current" ]] || fail "the manifest records port $(manifest_port), want $current"
      [[ $(backup_port) == "$previous" ]] || fail "the rollback manifest records port $(backup_port), want $previous"
      probe / | grep -Fq DRILL_APP || fail 'the app is not served through the proxy'
      echo "prepared $site on port $current with a previous release on port $previous"
      ;;
    start)
      set_pause "app-rollback:$point"
      login
      post_app_action_detached rollback
      wait_pause "app-rollback:$point"
      for _ in $(seq 1 30); do listening_on "$previous" && break; sleep 1; done
      listening_on "$previous" || fail "the previous release's port $previous is not served at the pause boundary"
      case $point in
        runtime-applied|manifest-written)
          # At these journal boundaries the single app unit already serves
          # the previous port, while Caddy intentionally still targets the
          # current port. The proxy switch is the next transaction step.
          ;;
        proxy-applied|committed)
          probe / | grep -Fq DRILL_APP || fail 'the rollback proxy does not serve the app at the pause boundary'
          ;;
      esac
      echo "app rollback for $site paused at app-rollback:$point with the runtime on port $previous"
      ;;
    verify)
      clear_pause_after_reboot
      wait_panel_ready
      login
      local want=$current want_backup=$previous gone=$previous
      if [[ $point == committed ]]; then
        want=$previous want_backup=$current gone=$current
      fi
      [[ $(manifest_port) == "$want" ]] || fail "the manifest records port $(manifest_port) after recovery, want $want"
      [[ $(backup_port) == "$want_backup" ]] || fail "the rollback manifest records port $(backup_port) after recovery, want $want_backup"
      for _ in $(seq 1 30); do unit_active && break; sleep 1; done
      unit_active || fail "stepanel-app-$site.service is not running after recovery"
      for _ in $(seq 1 30); do listening_on "$want" && break; sleep 1; done
      listening_on "$want" || {
        systemctl status "stepanel-app-$site.service" --no-pager >&2 || true
        journalctl --no-pager -n 60 -u "stepanel-app-$site.service" >&2 || true
        ss -ltnp >&2 || true
        fail "nothing listens on port $want after recovery"
      }
      ! listening_on "$gone" || fail "port $gone is still served after recovery"
      no_activation_journal
      probe / | grep -Fq DRILL_APP || fail 'the recovered app is not served through its proxy'
      api POST "/api/apps/$site/rollback" > /dev/null || fail 'a fresh app rollback after recovery failed'
      [[ $(manifest_port) == "$want_backup" ]] || fail "a fresh rollback left the manifest on port $(manifest_port), want $want_backup"
      for _ in $(seq 1 30); do listening_on "$want_backup" && break; sleep 1; done
      listening_on "$want_backup" || fail "a fresh rollback left nothing listening on port $want_backup"
      # A fresh rollback must move the proxy with the app generation.
      probe / | grep -Fq DRILL_APP || fail 'the app is not served through the proxy after a fresh rollback'
      echo "interrupted app rollback at $point recovered to port $want with every layer agreeing; a fresh rollback moved the app and its proxy to port $want_backup"
      ;;
  esac
}

# --- control-plane -------------------------------------------------------------
# --- retention ---------------------------------------------------------------
backup_root=$(sed -n 's/^STEPANEL_BACKUP_ROOT="\{0,1\}\([^"]*\)"\{0,1\}$/\1/p' /etc/ste-panel.env)
: "${backup_root:=/var/backups/stepanel}"

# site_backup_dirs prints the site's backups in its per-site backup
# directory (no dot prefix), and fails on one without its manifest.
site_backup_dirs() {
  local dir
  for dir in "$backup_root/sites/$site"/*-"$site"; do
    [[ -d $dir ]] || continue
    [[ -f $dir/manifest.json ]] || fail "backup ${dir##*/} is in the inventory without its manifest"
    printf '%s\n' "${dir##*/}"
  done
}

retention() {
  case "$action" in
    prepare)
      login
      create_site
      printf '<?php echo "DRILL_RETENTION";\n' > "$public/index.php"
      chown "$(stat -c %U:%G "$public")" "$public/index.php"
      backup_site false > /dev/null
      backup_site false > /dev/null
      (( $(site_backup_dirs | wc -l) == 2 )) || fail 'prepare did not leave two backups'
      echo "prepared $site with two backups"
      ;;
    start)
      set_pause backup:prune
      login
      # The schedule's first run is due in five minutes; retention then
      # keeps one backup and deletes the two older ones.
      response=$(api PUT /api/backup-schedules "{\"site\":\"$site\",\"interval_minutes\":5,\"keep_last\":1,\"include_databases\":false}")
      [[ $(field "$response" site) == "$site" ]] || fail "schedule was not stored: $response"
      for _ in $(seq 1 960); do
        [[ -f $pause_dir/backup-prune ]] && break
        sleep 0.5
      done
      [[ -f $pause_dir/backup-prune ]] || fail 'scheduled retention never reached backup:prune'
      compgen -G "$backup_root/sites/$site/.pruning-*-$site" > /dev/null || fail 'retention paused without a retired backup'
      sync
      echo "retention for $site paused with $(site_backup_dirs | wc -l) backups in the inventory and one retired"
      ;;
    verify)
      clear_pause_after_reboot
      wait_panel_ready
      login
      # Whatever finishes retention (the resumed job or the next scheduled
      # run), the inventory must stay whole and converge on keep_last.
      converged=0
      for _ in $(seq 1 120); do
        count=$(site_backup_dirs | wc -l)
        if (( count == 1 )) && ! compgen -G "$backup_root/sites/$site/.pruning-*" > /dev/null; then converged=1; break; fi
        sleep 5
      done
      (( converged )) || fail "retention did not converge: $(site_backup_dirs | wc -l) backups, retired: $(compgen -G "$backup_root/sites/$site/.pruning-*" | tr '\n' ' ')"
      listed=$(api GET "/api/backups?site=$site" | python3 -c 'import json, sys; print(len(json.load(sys.stdin).get("backups", [])))')
      [[ $listed == 1 ]] || fail "the panel lists $listed backups for $site, want 1"
      readyz=$(curl --silent --max-time 10 "$PANEL/readyz")
      [[ $(field "$readyz" ready) == true ]] || fail "readiness did not recover: $readyz"
      api DELETE "/api/backup-schedules?site=$site" >/dev/null
      echo "retention converged after the guest loss: one whole backup, no retired backup left"
      ;;
  esac
}

control_plane() {
  local log=$state_dir/writes.log
  case "$action" in
    prepare)
      login
      create_site
      : > "$log"
      echo "prepared $site for schedule writes"
      ;;
    start)
      login
      : > "$log"
      # The writer survives this script and runs until the guest dies. It
      # logs each attempt before sending and each acknowledgement after the
      # 200 response, syncing the log every time.
      setsid python3 - "$PANEL" "$cookie_header" "$csrf" "$site" "$log" > "$state_dir/writer.out" 2>&1 <<'PY' &
import json, os, sys, urllib.request
panel, cookie, csrf, site, path = sys.argv[1:]
log = open(path, "a")
def record(line):
    log.write(line + "\n"); log.flush(); os.fsync(log.fileno())
for n in range(1, 10070):
    record(f"attempt {n}")
    body = json.dumps({"site": site, "interval_minutes": 5 + n, "keep_last": 7}).encode()
    request = urllib.request.Request(panel + "/api/backup-schedules", data=body, method="PUT",
        headers={"Cookie": cookie, "X-CSRF-Token": csrf, "Content-Type": "application/json"})
    with urllib.request.urlopen(request, timeout=30) as response:
        if response.status != 200:
            sys.exit(f"write {n} returned HTTP {response.status}")
    record(f"ack {n}")
PY
      for _ in $(seq 1 120); do
        (( $(grep -c '^ack ' "$log" || true) >= 20 )) && { echo "schedule writer running ($(grep -c '^ack ' "$log") acknowledged)"; exit 0; }
        sleep 0.5
      done
      fail "schedule writer did not get 20 acknowledgements: $(tail -3 "$state_dir/writer.out" 2>/dev/null)"
      ;;
    verify)
      wait_panel_ready
      readyz=$(curl --silent --max-time 10 "$PANEL/readyz")
      [[ $(field "$readyz" ready) == true ]] || fail "readiness did not recover: $readyz"
      [[ $(field "$(field "$readyz" checks)" control_plane_integrity) == *'"ready": true'* ]] || fail "control-plane integrity check is not ready: $readyz"
      login
      acked=$(sed -n 's/^ack //p' "$log" | tail -1)
      attempted=$(sed -n 's/^attempt //p' "$log" | tail -1)
      [[ -n $acked && -n $attempted ]] || fail 'write log is empty'
      stored=$(api GET /api/backup-schedules | python3 -c 'import json, sys; site = sys.argv[1]; print(next((s["interval_minutes"] - 5 for s in json.load(sys.stdin)["schedules"] if s["site"] == site), ""))' "$site")
      [[ -n $stored ]] || fail "schedule for $site was lost after $acked acknowledged writes"
      (( stored >= acked )) || fail "acknowledged write $acked was lost: the stored schedule is write $stored"
      (( stored <= attempted )) || fail "stored write $stored was never sent (last attempt $attempted)"
      api DELETE "/api/backup-schedules?site=$site" >/dev/null
      echo "schedule holds write $stored after $acked acknowledged and $attempted attempted; control-plane integrity ready"
      ;;
  esac
}

# --- backup-interrupted --------------------------------------------------------
backup_names() {
  api GET "/api/backups?site=$site" | python3 -c 'import json, sys; [print(item["path"].rstrip("/").rsplit("/", 1)[-1]) for item in json.load(sys.stdin).get("backups", [])]'
}

backup_interrupted() {
  case "$action" in
    prepare)
      login
      create_site
      write_file_state A
      snapshot > "$state_dir/backup.sha256"
      backup_site false > "$state_dir/backup-name"
      [[ -s $state_dir/backup-name ]] || fail 'backup of state A is not listed'
      write_file_state B
      snapshot > "$state_dir/before.sha256"
      publish_route
      probe / | grep -Fq DRILL_STATE_B || fail 'site does not serve state B before the new backup'
      echo "prepared $site: earlier backup holds state A, site serves state B"
      ;;
    start)
      set_pause "${DRILL_PAUSE_AT:-backup:commit}"
      login
      response=$(api POST /api/backups "{\"site\":\"$site\",\"include_databases\":false}")
      job=$(job_id_of "$response")
      [[ -n $job ]] || fail "backup was not queued: $response"
      printf '%s\n' "$job" > "$state_dir/job"
      sync
      wait_pause "${DRILL_PAUSE_AT:-backup:commit}"
      echo "backup $job paused at ${DRILL_PAUSE_AT:-backup:commit}, with its archive verified but not published"
      ;;
    verify)
      clear_pause_after_reboot
      wait_panel_ready
      login
      job=$(<"$state_dir/job")
      final=$(wait_terminal "$job") || fail "interrupted backup $job did not finish ($final)"
      earlier=$(<"$state_dir/backup-name")
      mapfile -t listed < <(backup_names)
      printf '%s\n' "${listed[@]}" | grep -Fxq -- "$earlier" || fail "the earlier backup $earlier is no longer listed"
      (( ${#listed[@]} <= 2 )) || fail "the interrupted backup left ${#listed[@]} backups listed"
      for name in "${listed[@]}"; do
        api POST /api/backups/verify "$(json site "$site" backup "$name")" >/dev/null || fail "listed backup $name does not verify"
      done
      if [[ $final == completed ]]; then
        (( ${#listed[@]} == 2 )) || fail "backup job $job completed but published no new backup"
      fi
      snapshot | cmp -s - "$state_dir/before.sha256" || fail 'the interrupted backup changed the site content'
      response=$(api POST /api/backups/restore-files "$(json site "$site" backup "$earlier" confirm RESTORE_FILES)")
      require_completed "$(job_id_of "$response")" 'restore of the earlier backup'
      snapshot | cmp -s - "$state_dir/backup.sha256" || fail 'restoring the earlier backup did not produce state A'
      probe / | grep -Fq DRILL_STATE_A || fail 'site does not serve state A after restoring the earlier backup'
      backup_site false > "$work/fresh-backup"
      [[ -s $work/fresh-backup ]] || fail 'a fresh backup after recovery is not listed'
      echo "interrupted backup $job ended $final with ${#listed[@]} verified backup(s); the earlier backup restored state A; a fresh backup completed"
      ;;
  esac
}

case "$action" in prepare|start|verify) ;; *) fail "unknown action $action" ;; esac
case "$scenario" in
  file-restore) file_restore ;;
  database-restore) database_restore ;;
  git-deploy) git_deploy ;;
  app-deploy) app_deploy ;;
  app-stop) app_stop ;;
  app-start) app_start ;;
  app-restart) app_restart ;;
  app-rollback) app_rollback ;;
  retention) retention ;;
  control-plane) control_plane ;;
  backup-interrupted) backup_interrupted ;;
  *) fail "unknown scenario $scenario" ;;
esac
