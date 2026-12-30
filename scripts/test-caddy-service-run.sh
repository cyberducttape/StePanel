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
printf 'Environment=%s\n' "$MOCK_ENVIRONMENT"
cat <<PROPERTIES
EnvironmentFiles=$MOCK_ENV_FILE (ignore_errors=yes)
EnvironmentFiles=/etc/caddy/service.env (ignore_errors=no)
User=${MOCK_USER:-}
Group=${MOCK_GROUP:-}
SupplementaryGroups=caddy ssl-cert
WorkingDirectory=${MOCK_WORKING_DIRECTORY:-/var/lib/caddy}
RootDirectory=
RootImage=
PassEnvironment=${MOCK_PASS_ENVIRONMENT:-}
UnsetEnvironment=$MOCK_UNSET_ENVIRONMENT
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
export MOCK_ENV_FILE="$work/caddy 'service'.env"
export MOCK_CADDY_PATH="$work/bin/caddy"
export MOCK_SYSTEMD_RUN_LOG="$work/systemd-run.log"
export MOCK_ENVIRONMENT='DOCROOT=/home/customer/public_html SAFE=/srv/www SITE_NAME="my site" DOLLAR="cost\$5" BACKTICK="use \`now\`" BACKSLASH="path\\tname" QUOTED="say \"hi\""'
export MOCK_UNSET_ENVIRONMENT='REMOVE_THIS="old value" PERCENT=100% DOLLAR="cost\$5" BACKTICK="use \`now\`" BACKSLASH="path\\tname" QUOTED="say \"hi\""'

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
grep -Fxq -- '--property=SupplementaryGroups=caddy ssl-cert' "$MOCK_SYSTEMD_RUN_LOG"
grep -Fxq -- '--setenv=SITE_NAME=my site' "$MOCK_SYSTEMD_RUN_LOG"
grep -Fxq -- '--setenv=DOLLAR=cost$5' "$MOCK_SYSTEMD_RUN_LOG"
grep -Fxq -- '--setenv=BACKTICK=use `now`' "$MOCK_SYSTEMD_RUN_LOG"
grep -Fxq -- '--setenv=BACKSLASH=path\tname' "$MOCK_SYSTEMD_RUN_LOG"
grep -Fxq -- '--setenv=QUOTED=say "hi"' "$MOCK_SYSTEMD_RUN_LOG"
grep -Fxq -- '--property=UnsetEnvironment=REMOVE_THIS=old\x20value PERCENT=100% DOLLAR=cost$5 BACKTICK=use\x20`now` BACKSLASH=path\\tname QUOTED=say\x20\"hi\"' "$MOCK_SYSTEMD_RUN_LOG"
python3 - "$root/deploy/lib/caddy-service-run.py" <<'PY'
import importlib.util
import io
import pwd
import subprocess
import sys
from types import SimpleNamespace

spec = importlib.util.spec_from_file_location("caddy_service_run", sys.argv[1])
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
nbsp_path = "/srv/my\u00a0site"
assert module.systemd_show_words(f"DOCROOT={nbsp_path}", "Environment") == [
    f"DOCROOT={nbsp_path}"
]
assert module.systemd_show_words('DOCROOT="/srv/my\\tsite"', "Environment") == [
    "DOCROOT=/srv/my\tsite"
]
assert module.systemd_show_words('DOCROOT="/srv/my\\\\tsite"', "Environment") == [
    "DOCROOT=/srv/my\\tsite"
]
try:
    module.environment_assignments('DOCROOT="/srv/my\\tsite"')
except module.PreflightError as error:
    assert "control character" in str(error)
else:
    raise AssertionError("encoded tab was not rejected from Environment")
expected = [
    "REMOVE_THIS=old value",
    "PERCENT=100%",
    "DOLLAR=cost$5",
    "BACKTICK=use `now`",
    "BACKSLASH=path\\tname",
    'QUOTED=say "hi"',
]
encoded = module.systemd_property_words("UnsetEnvironment", expected)
value = encoded.split("=", 2)[2]
parsed = []
word = []
i = 0
while i < len(value):
    if value[i] == " ":
        parsed.append("".join(word))
        word = []
        i += 1
        continue
    if value[i] != "\\":
        word.append(value[i])
        i += 1
        continue
    i += 1
    if value[i] == "x":
        word.append(chr(int(value[i + 1:i + 3], 16)))
        i += 3
    else:
        word.append({"\\": "\\", '"': '"', "'": "'"}.get(value[i], value[i]))
        i += 1
parsed.append("".join(word))
assert parsed == expected, (parsed, expected)

environment = {
    "REMOVE_THIS": "old value",
    "PERCENT": "100%",
    "DOLLAR": "cost$5",
    "BACKTICK": "use `now`",
    "BACKSLASH": "path\\tname",
    "QUOTED": 'say "hi"',
}
for assignment in parsed:
    name, _, expected_value = assignment.partition("=")
    if environment.get(name) == expected_value:
        del environment[name]
assert not environment, environment

# Verify that the transient validation unit receives the service account's
# login HOME, while preserving explicit Environment= and systemd properties.
captured = []
base_properties = {
    "ExecStart": "{ path=/usr/bin/caddy ; argv[]=/usr/bin/caddy run ; }",
    "User": "caddy",
    "Group": "caddy",
    "WorkingDirectory": "/var/lib/caddy",
    "SetLoginEnvironment": "",
    "Environment": "DOCROOT=/srv/www",
    "EnvironmentFiles": [],
    "SupplementaryGroups": "",
    "UnsetEnvironment": "REMOVE_ME",
}
module.get_service_properties = lambda: dict(base_properties)
module.service_binary_matches = lambda _raw, _binary: None
module.shutil.which = lambda _command: "/usr/bin/caddy"
module.pwd.getpwnam = lambda _user: SimpleNamespace(pw_dir="/var/lib/caddy")
module.subprocess.run = lambda args, **_kwargs: (
    captured.extend(args) or SimpleNamespace(returncode=0, stdout=b"", stderr=b"")
)
module.sys.stdout = SimpleNamespace(buffer=io.BytesIO(), flush=lambda: None)
assert module.main(["--", "caddy", "validate"]) == 0
assert "--property=Environment=HOME=/var/lib/caddy" in captured, captured
assert "--property=UnsetEnvironment=REMOVE_ME" in captured, captured
assert "--setenv=DOCROOT=/srv/www" in captured, captured

captured.clear()
module.get_service_properties = lambda: {
    **base_properties,
    "Environment": "HOME=/custom/caddy DOCROOT=/srv/www",
}
assert module.main(["--", "caddy", "validate"]) == 0
assert "--property=Environment=HOME=/var/lib/caddy" not in captured, captured
assert "--setenv=HOME=/custom/caddy" in captured, captured

captured.clear()
module.get_service_properties = lambda: {
    **base_properties,
    "SetLoginEnvironment": "no",
}
assert module.main(["--", "caddy", "validate"]) == 0
assert "--property=Environment=HOME=/var/lib/caddy" in captured, captured

captured.clear()
module.get_service_properties = lambda: {
    **base_properties,
    "User": "",
    "Environment": "DOCROOT=/srv/www",
}
assert module.main(["--", "caddy", "validate"]) == 0
assert not any(arg.endswith("=HOME=/var/lib/caddy") for arg in captured), captured
PY

: >"$MOCK_SYSTEMD_RUN_LOG"
MOCK_WORKING_DIRECTORY='!/var/lib/caddy' python3 "$root/deploy/lib/caddy-service-run.py" -- caddy validate >/dev/null
grep -Fq -- '--property=WorkingDirectory=-/var/lib/caddy' "$MOCK_SYSTEMD_RUN_LOG"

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

: >"$MOCK_SYSTEMD_RUN_LOG"
if MOCK_ENVIRONMENT='DOCROOT="/srv/my\tsite"' python3 "$root/deploy/lib/caddy-service-run.py" -- caddy validate >"$work/out" 2>&1; then
  echo 'encoded Environment tab was forwarded to the validation unit' >&2
  exit 1
fi
grep -Fq 'Environment contains a control character' "$work/out"
[[ ! -s $MOCK_SYSTEMD_RUN_LOG ]]

if MOCK_UNSET_ENVIRONMENT='REMOVE_THIS="/srv/my\tsite"' python3 "$root/deploy/lib/caddy-service-run.py" -- caddy validate >"$work/out" 2>&1; then
  echo 'encoded UnsetEnvironment tab was forwarded to the validation unit' >&2
  exit 1
fi
grep -Fq 'UnsetEnvironment contains an encoded control character' "$work/out"
[[ ! -s $MOCK_SYSTEMD_RUN_LOG ]]

echo 'Caddy service environment runner tests passed'
