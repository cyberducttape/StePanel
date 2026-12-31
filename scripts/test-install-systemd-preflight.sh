#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# The installer puts the selected web-server helper at the shared vhostctl
# path. For Caddy, that path must point at the Caddy implementation before its
# service startup hook runs grouped recovery.
caddy_helper_line=$(grep -nF 'install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-caddy-vhostctl" /usr/local/sbin/stepanel-vhostctl' \
  "$ROOT_DIR/install.sh" | cut -d: -f1)
caddy_recovery_line=$(grep -nF "'ExecStartPre=+/usr/local/sbin/stepanel-vhostctl recover-batch'" \
  "$ROOT_DIR/install.sh" | cut -d: -f1)
[[ $caddy_helper_line =~ ^[0-9]+$ && $caddy_recovery_line =~ ^[0-9]+$ && $caddy_helper_line -lt $caddy_recovery_line ]] || {
  echo 'Caddy startup must run grouped recovery through the installed Caddy vhostctl helper' >&2
  exit 1
}
grep -Fq 'caddy_recover_pending_batch' "$ROOT_DIR/deploy/integrations/stepanel-caddy-vhostctl" || {
  echo 'the Caddy vhostctl helper does not provide pending route-batch recovery' >&2
  exit 1
}
# Durable lock and audit identities read the boot ID from procfs. Keep the
# systemd sandbox's kernel-tunable protection and explicitly expose only that
# file, read-only, to each service that needs it.
boot_id_path=/proc/sys/kernel/random/boot_id
for unit in stepanel.service stepanel-worker.service stepanel-root-broker.service; do
  unit_path="$ROOT_DIR/deploy/$unit"
  grep -Fxq 'ProtectKernelTunables=true' "$unit_path" || {
    echo "$unit dropped kernel-tunable protection" >&2
    exit 1
  }
  grep -Fxq "BindReadOnlyPaths=$boot_id_path" "$unit_path" || {
    echo "$unit does not expose the boot ID read-only for process identity" >&2
    exit 1
  }
done
# shellcheck source=../deploy/lib/install-systemd-preflight.sh
. "$ROOT_DIR/deploy/lib/install-systemd-preflight.sh"
systemd_check_line=$(grep -n 'install_preflight_systemd); then' "$ROOT_DIR/install.sh" | sed -n '1p' | cut -d: -f1)
guided_setup_line=$(grep -n 'stepanel" setup --output' "$ROOT_DIR/install.sh" | head -n1 | cut -d: -f1)
package_mutation_line=$(grep -n 'install_apt_packages php php-cli php-fpm' "$ROOT_DIR/install.sh" | cut -d: -f1)
(( systemd_check_line < guided_setup_line && systemd_check_line < package_mutation_line ))
apache_policy_target_line=$(grep -nF 'managed_targets+=("/etc/systemd/system/$APACHE_SERVICE.service.d/stepanel-restart.conf")' "$ROOT_DIR/install.sh" | cut -d: -f1)
snapshot_loop_line=$(grep -nF 'for managed_target in "${managed_targets[@]}"; do' "$ROOT_DIR/install.sh" | head -n1 | cut -d: -f1)
apache_policy_apply_line=$(grep -nF 'install_apache_restart_policy \' "$ROOT_DIR/install.sh" | head -n1 | cut -d: -f1)
(( apache_policy_target_line < snapshot_loop_line && snapshot_loop_line < apache_policy_apply_line )) || {
  echo 'Apache restart policy is not registered transactionally before it is applied' >&2
  exit 1
}
grep -Fq 'install_apache_restart_policy /etc/systemd/system "$APACHE_SERVICE" ensure >/dev/null; then' "$ROOT_DIR/install.sh"
grep -Fq 'install_apache_ensure_loaded_nofile_limit "$APACHE_SERVICE" >/dev/null; then' "$ROOT_DIR/install.sh"
grep -Fq '"$migration_service" remove); then' "$ROOT_DIR/install.sh"
mapfile -t apache_live_limit_lines < <(grep -nF 'install_apache_raise_live_nofile_limit "$APACHE_SERVICE"' "$ROOT_DIR/install.sh" | cut -d: -f1)
apache_activation_line=$(grep -nF 'systemctl enable --now "$APACHE_SERVICE" "$DB_SERVICE"' "$ROOT_DIR/install.sh" | cut -d: -f1)
[[ ${#apache_live_limit_lines[@]} == 2 && ${apache_live_limit_lines[0]} -lt $apache_activation_line &&
  ${apache_live_limit_lines[1]} -gt $apache_activation_line ]] || {
  echo 'Apache live descriptor limits must be verified both before and after host-service activation' >&2
  exit 1
}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/systemd"
cat > "$tmp/bin/systemctl" <<'EOF'
#!/bin/sh
exit 0
EOF
chmod 0700 "$tmp/bin/systemctl"
cat > "$tmp/bin/systemd-run" <<'EOF'
#!/bin/sh
printf '%s\n' "$@" > "$SYSTEMD_RUN_ARGS"
if [ "${SYSTEMD_RUN_STATUS:-0}" != 0 ]; then
  printf '%s\n' "${SYSTEMD_RUN_ERROR:-systemd infrastructure failure}" >&2
fi
exit "${SYSTEMD_RUN_STATUS:-0}"
EOF
chmod 0700 "$tmp/bin/systemd-run"
cat > "$tmp/bin/unshare" <<'EOF'
#!/bin/sh
exit 0
EOF
chmod 0700 "$tmp/bin/unshare"
cat > "$tmp/bin/timeout" <<'EOF'
#!/bin/sh
if [ "${TIMEOUT_STATUS:-0}" != 0 ]; then
  printf '%s\n' 'namespace command exceeded the test deadline' >&2
  exit "$TIMEOUT_STATUS"
fi
exec /usr/bin/timeout "$@"
EOF
chmod 0700 "$tmp/bin/timeout"

PATH="$tmp/bin:$PATH"
export PATH
[[ $(install_preflight_systemd "$tmp/systemd" systemctl) == 'systemd manager detected' ]]
if message=$(install_preflight_systemd "$tmp/missing" 2>&1); then
  echo 'missing systemd runtime directory was accepted' >&2
  exit 1
fi
grep -Fq 'use `bash scripts/evaluate-local.sh` for a local UI-only demo' <<<"$message"

if message=$(install_preflight_systemd "$tmp/systemd" missing-stepanel-systemctl 2>&1); then
  echo 'missing systemctl was accepted' >&2
  exit 1
fi
grep -Fq 'systemctl is missing' <<<"$message"
grep -Fq 'use `bash scripts/evaluate-local.sh` for a local UI-only demo' <<<"$message"

restart_policy_root="$tmp/restart-systemd"
restart_uid=$(id -u)
restart_gid=$(id -g)
[[ $(install_apache_restart_policy "$restart_policy_root" httpd ensure "$restart_uid" "$restart_gid") == changed ]]
restart_policy="$restart_policy_root/httpd.service.d/stepanel-restart.conf"
[[ $(<"$restart_policy") == $'# Managed by StePanel: recover from a clean Apache exit after reload.\n[Service]\nExecStartPre=+/usr/local/sbin/stepanel-vhostctl recover-batch\nRestart=on-success\nRestartSec=1s\nLimitNOFILE=65536' ]]
[[ $(stat -c '%a' -- "$restart_policy") == 644 ]]
[[ $(install_apache_restart_policy "$restart_policy_root" httpd ensure "$restart_uid" "$restart_gid") == unchanged ]]
chmod 0700 "$restart_policy_root/httpd.service.d"
[[ $(install_apache_restart_policy "$restart_policy_root" httpd ensure "$restart_uid" "$restart_gid") == unchanged ]]
[[ $(stat -c '%a' -- "$restart_policy_root/httpd.service.d") == 700 ]]
[[ $(install_apache_restart_policy "$restart_policy_root" httpd remove "$restart_uid" "$restart_gid") == changed ]]
[[ ! -e $restart_policy ]]

# The previous managed version shipped the restart policy without a file
# descriptor limit. Upgrade that exact file content while continuing to reject
# arbitrary operator-owned changes.
mkdir -p "$restart_policy_root/httpd.service.d"
printf '%s\n' '# Managed by StePanel: recover from a clean Apache exit after reload.' \
  '[Service]' 'Restart=on-success' 'RestartSec=1s' >"$restart_policy"
[[ $(install_apache_restart_policy "$restart_policy_root" httpd ensure "$restart_uid" "$restart_gid") == changed ]]
[[ $(<"$restart_policy") == $'# Managed by StePanel: recover from a clean Apache exit after reload.\n[Service]\nExecStartPre=+/usr/local/sbin/stepanel-vhostctl recover-batch\nRestart=on-success\nRestartSec=1s\nLimitNOFILE=65536' ]]
[[ $(install_apache_restart_policy "$restart_policy_root" httpd remove "$restart_uid" "$restart_gid") == changed ]]

printf '%s\n' 'operator override' > "$restart_policy"
if message=$(install_apache_restart_policy "$restart_policy_root" httpd ensure "$restart_uid" "$restart_gid" 2>&1); then
  echo 'unexpected Apache restart policy was overwritten' >&2
  exit 1
fi
grep -Fq 'Refusing to replace an unexpected Apache restart drop-in' <<<"$message"
[[ $(<"$restart_policy") == 'operator override' ]]
if message=$(install_apache_restart_policy "$restart_policy_root" httpd remove "$restart_uid" "$restart_gid" 2>&1); then
  echo 'unexpected Apache restart policy was removed during migration cleanup' >&2
  exit 1
fi
[[ $(<"$restart_policy") == 'operator override' ]]
rm -f -- "$restart_policy"

mkdir -p "$restart_policy_root/apache2.service.d"
outside_policy="$tmp/outside-restart-policy"
printf '%s\n' 'operator-owned file' > "$outside_policy"
ln -s "$outside_policy" "$restart_policy_root/apache2.service.d/stepanel-restart.conf"
if message=$(install_apache_restart_policy "$restart_policy_root" apache2 ensure "$restart_uid" "$restart_gid" 2>&1); then
  echo 'symlinked Apache restart policy was accepted' >&2
  exit 1
fi
grep -Fq 'Refusing an unsafe Apache restart drop-in' <<<"$message"
[[ $(<"$outside_policy") == 'operator-owned file' ]]

# Exercise live descriptor-limit adoption without a systemd host. The fixture
# models a package-started Apache master and two workers still at 1024 files.
proc_root="$tmp/proc"
mkdir -p "$proc_root/4242/task/4242" "$proc_root/4243" "$proc_root/4244" "$proc_root/bin"
: >"$proc_root/bin/httpd"
for pid in 4242 4243 4244; do
  ln -s "$proc_root/bin/httpd" "$proc_root/$pid/exe"
  cat >"$proc_root/$pid/limits" <<'EOF'
Limit                     Soft Limit           Hard Limit           Units
Max open files            1024                 4096                 files
EOF
done
printf '4243 4244\n' >"$proc_root/4242/task/4242/children"
cat >"$tmp/bin/apache-systemctl" <<'EOF'
#!/bin/sh
if [ "$1" = show ] && [ "$3" = --property=LimitNOFILE ] && [ "$4" = --value ]; then
  if [ "${SYSTEMD_SHOW_FAIL:-0}" = 1 ]; then
    echo 'injected systemd show failure' >&2
    exit 1
  fi
  cat "$SYSTEMD_EFFECTIVE_LIMIT_FILE"
  exit 0
fi
if [ "$1" = show ] && [ "$3" = --property=Restart ] && [ "$4" = --value ]; then
  if [ "${SYSTEMD_SHOW_FAIL:-0}" = 1 ]; then
    echo 'injected systemd show failure' >&2
    exit 1
  fi
  cat "$SYSTEMD_EFFECTIVE_RESTART_FILE"
  exit 0
fi
if [ "$1" = daemon-reload ]; then
  printf '%s\n' daemon-reload >>"$SYSTEMD_RELOAD_CALLS"
  if [ "${SYSTEMD_RELOAD_STATUS:-0}" != 0 ]; then
    echo 'injected daemon-reload failure' >&2
    exit "$SYSTEMD_RELOAD_STATUS"
  fi
  printf '%s\n' 65536 >"$SYSTEMD_EFFECTIVE_LIMIT_FILE"
  printf '%s\n' on-success >"$SYSTEMD_EFFECTIVE_RESTART_FILE"
  exit 0
fi
printf '%s\n' 'ActiveState=active' 'MainPID=4242'
printf 'LimitNOFILE=%s\n' "${SYSTEMD_NOFILE_LIMIT:-65536}"
EOF
cat >"$tmp/bin/apache-prlimit" <<'EOF'
#!/bin/sh
pid=
if [ "${PRLIMIT_FAIL:-0}" = 1 ]; then
  echo 'injected CAP_SYS_RESOURCE denial' >&2
  exit 1
fi
while [ "$#" -gt 0 ]; do
  case $1 in --pid) pid=$2; shift 2 ;; *) shift ;; esac
done
[ -n "$pid" ] || exit 64
if [ "$pid" = 4242 ] && [ ! -e "$PROC_ROOT/4242/forked-after-raise" ]; then
  : >"$PROC_ROOT/4242/forked-after-raise"
  mkdir -p "$PROC_ROOT/4245"
  ln -s "$PROC_ROOT/bin/httpd" "$PROC_ROOT/4245/exe"
  cat >"$PROC_ROOT/4245/limits" <<'LIMITS'
Limit                     Soft Limit           Hard Limit           Units
Max open files            1024                 4096                 files
LIMITS
  printf '4243 4244 4245\n' >"$PROC_ROOT/4242/task/4242/children"
fi
printf '%s\n' "$pid" >>"$PRLIMIT_CALLS"
cat >"$PROC_ROOT/$pid/limits" <<'LIMITS'
Limit                     Soft Limit           Hard Limit           Units
Max open files            65536                65536                files
LIMITS
EOF
chmod 0700 "$tmp/bin/apache-systemctl" "$tmp/bin/apache-prlimit"
export PROC_ROOT="$proc_root" PRLIMIT_CALLS="$tmp/prlimit.calls"
export SYSTEMD_EFFECTIVE_LIMIT_FILE="$tmp/systemd-effective-limit" \
  SYSTEMD_EFFECTIVE_RESTART_FILE="$tmp/systemd-effective-restart" \
  SYSTEMD_RELOAD_CALLS="$tmp/systemd-reload.calls"
printf '%s\n' 65536 >"$SYSTEMD_EFFECTIVE_LIMIT_FILE"
printf '%s\n' on-success >"$SYSTEMD_EFFECTIVE_RESTART_FILE"
[[ $(install_apache_ensure_loaded_nofile_limit httpd 65536 "$tmp/bin/apache-systemctl") == unchanged ]]
[[ ! -e $SYSTEMD_RELOAD_CALLS ]]
printf '%s\n' 1024 >"$SYSTEMD_EFFECTIVE_LIMIT_FILE"
printf '%s\n' no >"$SYSTEMD_EFFECTIVE_RESTART_FILE"
[[ $(install_apache_ensure_loaded_nofile_limit httpd 65536 "$tmp/bin/apache-systemctl") == reloaded ]]
[[ $(<"$SYSTEMD_RELOAD_CALLS") == daemon-reload ]]
printf '%s\n' no >"$SYSTEMD_EFFECTIVE_RESTART_FILE"
[[ $(install_apache_ensure_loaded_nofile_limit httpd 65536 "$tmp/bin/apache-systemctl") == reloaded ]]
[[ $(wc -l <"$SYSTEMD_RELOAD_CALLS") == 2 ]]
printf '%s\n' 1024 >"$SYSTEMD_EFFECTIVE_LIMIT_FILE"
printf '%s\n' no >"$SYSTEMD_EFFECTIVE_RESTART_FILE"
if message=$(SYSTEMD_RELOAD_STATUS=1 install_apache_ensure_loaded_nofile_limit \
    httpd 65536 "$tmp/bin/apache-systemctl" 2>&1); then
  echo 'failed systemd daemon-reload was reported as success' >&2
  exit 1
fi
grep -Fq 'injected daemon-reload failure' <<<"$message"
if message=$(SYSTEMD_SHOW_FAIL=1 install_apache_ensure_loaded_nofile_limit \
    httpd 65536 "$tmp/bin/apache-systemctl" 2>&1); then
  echo 'systemd property inspection failure was reported as success' >&2
  exit 1
fi
grep -Fq 'injected systemd show failure' <<<"$message"
[[ $(install_apache_raise_live_nofile_limit httpd 65536 \
    "$tmp/bin/apache-systemctl" "$tmp/bin/apache-prlimit" "$proc_root") == \
  'active Apache master and current workers use the managed open-file limit' ]]
[[ $(<"$PRLIMIT_CALLS") == $'4242\n4243\n4244\n4245' ]]
if message=$(SYSTEMD_NOFILE_LIMIT=1024 install_apache_raise_live_nofile_limit httpd 65536 \
    "$tmp/bin/apache-systemctl" "$tmp/bin/apache-prlimit" "$proc_root" 2>&1); then
  echo 'an unloaded Apache unit descriptor limit was accepted' >&2
  exit 1
fi
grep -Fq 'systemd has not loaded the managed httpd open-file limit' <<<"$message"
cat >"$proc_root/4242/limits" <<'EOF'
Limit                     Soft Limit           Hard Limit           Units
Max open files            1024                 4096                 files
EOF
if message=$(PRLIMIT_FAIL=1 install_apache_raise_live_nofile_limit httpd 65536 \
    "$tmp/bin/apache-systemctl" "$tmp/bin/apache-prlimit" "$proc_root" 2>&1); then
  echo 'descriptor limit failure was reported as success' >&2
  exit 1
fi
grep -Fq 'injected CAP_SYS_RESOURCE denial' <<<"$message"
grep -Fq 'Apache was not restarted' <<<"$message"
if message=$(install_apache_raise_live_nofile_limit caddy 65536 \
    "$tmp/bin/apache-systemctl" "$tmp/bin/apache-prlimit" "$proc_root" 2>&1); then
  echo 'non-Apache service was accepted for the descriptor-limit update' >&2
  exit 1
fi
grep -Fq 'requires apache2 or httpd' <<<"$message"

export SYSTEMD_RUN_ARGS="$tmp/systemd-run.args"
[[ $(install_preflight_mount_namespace "$tmp/bin/systemd-run" "$tmp/bin/unshare") == \
  'private mount namespace creation passed the early systemd policy check; the broker self-test will verify its full sandbox before accepting operations' ]]
grep -Fxq -- '--property=RestrictNamespaces=mnt' "$SYSTEMD_RUN_ARGS"
grep -Fxq -- '--mount' "$SYSTEMD_RUN_ARGS"
grep -Fxq -- '--propagation' "$SYSTEMD_RUN_ARGS"
grep -Fxq -- 'private' "$SYSTEMD_RUN_ARGS"
grep -Fxq -- 'true' "$SYSTEMD_RUN_ARGS"

if message=$(SYSTEMD_RUN_STATUS=1 SYSTEMD_RUN_ERROR='Failed to connect to bus' install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted a denied systemd mount namespace' >&2
  exit 1
fi
grep -Fq 'Failed to connect to bus' <<<"$message"
grep -Fq 'systemd, D-Bus, unit-policy, or execution failure' <<<"$message"
grep -Fq 'journalctl -u stepanel-mount-namespace-check-' <<<"$message"

if message=$(SYSTEMD_RUN_STATUS=1 SYSTEMD_RUN_ERROR='Failed to connect to bus: Permission denied' install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted an inaccessible systemd bus' >&2
  exit 1
fi
grep -Fq 'Failed to connect to bus: Permission denied' <<<"$message"
grep -Fq 'systemd, D-Bus, unit-policy, or execution failure' <<<"$message"
! grep -Fq 'Ask the VPS provider to enable mount namespaces' <<<"$message"

if message=$(SYSTEMD_RUN_STATUS=1 SYSTEMD_RUN_ERROR='unshare: Operation not permitted' install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted a denied systemd mount namespace' >&2
  exit 1
fi
grep -Fq 'Operation not permitted' <<<"$message"
grep -Fq 'Ask the VPS provider to enable mount namespaces and CAP_SYS_ADMIN' <<<"$message"

if message=$(SYSTEMD_RUN_STATUS=1 SYSTEMD_RUN_ERROR='unshare: Permission denied' install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted an unshare permission denial' >&2
  exit 1
fi
grep -Fq 'unshare: Permission denied' <<<"$message"
grep -Fq 'Ask the VPS provider to enable mount namespaces and CAP_SYS_ADMIN' <<<"$message"

if message=$(SYSTEMD_RUN_STATUS=1 SYSTEMD_RUN_ERROR='Failed to start transient unit: Operation not permitted' install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted a transient-unit infrastructure failure' >&2
  exit 1
fi
grep -Fq 'Failed to start transient unit: Operation not permitted' <<<"$message"
grep -Fq 'systemd, D-Bus, unit-policy, or execution failure' <<<"$message"
! grep -Fq 'Ask the VPS provider to enable mount namespaces' <<<"$message"

if message=$(TIMEOUT_STATUS=124 install_preflight_mount_namespace \
    "$tmp/bin/systemd-run" "$tmp/bin/unshare" "$tmp/bin/timeout" 2>&1); then
  echo 'namespace check accepted an expired execution deadline' >&2
  exit 1
fi
grep -Fq 'timed out after 30 seconds' <<<"$message"
grep -Fq 'namespace command exceeded the test deadline' <<<"$message"

if message=$(install_preflight_mount_namespace "$tmp/bin/missing-systemd-run" \
    "$tmp/bin/unshare" 2>&1); then
  echo 'namespace check accepted missing systemd-run' >&2
  exit 1
fi
grep -Fq 'systemd-run to verify the broker namespace policy' <<<"$message"

if message=$(install_preflight_mount_namespace "$tmp/bin/systemd-run" \
    "$tmp/bin/missing-unshare" 2>&1); then
  echo 'namespace check accepted missing unshare' >&2
  exit 1
fi
grep -Fq 'unshare from util-linux' <<<"$message"

echo 'installer systemd preflight contract passed'
