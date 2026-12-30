#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin"
cat >"$work/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
set -Eeuo pipefail
[[ ${MOCK_SYSTEMCTL_FAIL:-0} == 0 ]] || { echo 'mock systemctl failure' >&2; exit 1; }
cat <<PROPERTIES
Environment=DOCROOT=/home/customer/public_html SAFE=/srv/www SITE_NAME="my site"
EnvironmentFiles="$MOCK_ENV_FILE" (ignore_errors=yes)
EnvironmentFiles=/etc/caddy/service.env (ignore_errors=no)
User=caddy
Group=caddy
WorkingDirectory=/var/lib/caddy
RootDirectory=
RootImage=
PassEnvironment=${MOCK_PASS_ENVIRONMENT:-}
UnsetEnvironment=REMOVE_THIS="old value"
SetLoginEnvironment=
NeedDaemonReload=${MOCK_NEED_DAEMON_RELOAD:-no}
ExecStart={ path=$MOCK_CADDY_PATH ; argv[]=$MOCK_CADDY_PATH run ; ignore_errors=no ; }
PROPERTIES
EOF
cat >"$work/bin/systemd-run" <<'EOF'
#!/usr/bin/env bash
set -Eeuo pipefail
printf '%s\n' "$@" >>"$MOCK_SYSTEMD_RUN_LOG"
for arg in "$@"; do
  case $arg in
    --setenv=DOCROOT=*) export "${arg#--setenv=}" ;;
    --setenv=SAFE=*) export "${arg#--setenv=}" ;;
  esac
done
while [[ $# -gt 0 && $1 != -- ]]; do shift; done
[[ $# -gt 0 ]] || exit 64
shift
exec "$@"
EOF
cat >"$work/bin/caddy" <<'EOF'
#!/usr/bin/env bash
set -Eeuo pipefail
case ${1:-} in
  adapt) printf '{"root":"%s"}\n' "${DOCROOT:-}" ;;
  validate) printf 'validated:%s\n' "${DOCROOT:-}" ;;
  *) exit 64 ;;
esac
EOF
chmod 0755 "$work/bin/systemctl" "$work/bin/systemd-run" "$work/bin/caddy"
export PATH="$work/bin:$PATH"
export MOCK_ENV_FILE="$work/caddy service.env"
export MOCK_CADDY_PATH="$work/bin/caddy"
export MOCK_SYSTEMD_RUN_LOG="$work/systemd-run.log"

output=$(python3 "$root/deploy/lib/caddy-service-run.py" -- caddy adapt --config /etc/caddy/Caddyfile)
[[ $output == '{"root":"/home/customer/public_html"}' ]]
conflict=$(python3 "$root/deploy/lib/caddy-home-isolation-check.py" <<<"$output")
[[ $conflict == '/home/customer/public_html' ]]
validated=$(python3 "$root/deploy/lib/caddy-service-run.py" -- caddy validate --config /etc/caddy/Caddyfile)
[[ $validated == 'validated:/home/customer/public_html' ]]
grep -Fq -- '--property=ProtectHome=true' "$MOCK_SYSTEMD_RUN_LOG"
grep -Fxq -- "--property=EnvironmentFile=-$MOCK_ENV_FILE" "$MOCK_SYSTEMD_RUN_LOG"
grep -Fxq -- '--property=EnvironmentFile=/etc/caddy/service.env' "$MOCK_SYSTEMD_RUN_LOG"
grep -Fq -- '--property=WorkingDirectory=/var/lib/caddy' "$MOCK_SYSTEMD_RUN_LOG"
grep -Fxq -- '--setenv=SITE_NAME=my site' "$MOCK_SYSTEMD_RUN_LOG"
grep -Fxq -- '--property=UnsetEnvironment=REMOVE_THIS=old\x20value' "$MOCK_SYSTEMD_RUN_LOG"

if MOCK_PASS_ENVIRONMENT=HOST_SETTING python3 "$root/deploy/lib/caddy-service-run.py" -- caddy validate >"$work/out" 2>&1; then
  echo 'PassEnvironment was accepted without reproducing manager environment' >&2
  exit 1
fi
grep -Fq 'uses PassEnvironment' "$work/out"

if MOCK_NEED_DAEMON_RELOAD=yes python3 "$root/deploy/lib/caddy-service-run.py" -- caddy validate >"$work/out" 2>&1; then
  echo 'unapplied systemd unit changes were accepted' >&2
  exit 1
fi
grep -Fq 'systemctl daemon-reload' "$work/out"

echo 'Caddy service environment runner tests passed'
