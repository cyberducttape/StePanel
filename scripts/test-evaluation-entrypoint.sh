#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
SOURCE_ROOT=$ROOT_DIR
grep -Fq '| Preview StePanel locally, no system configuration | [Run it locally](#local-evaluation) |' "$ROOT_DIR/README.md" || {
  echo 'README quick-start does not point local preview users to the evaluation flow' >&2
  exit 1
}
evaluation_docs=$(awk '
  /^### Local evaluation$/ { in_evaluation = 1 }
  /^### / && in_evaluation && $0 != "### Local evaluation" { exit }
  in_evaluation { print }
' "$ROOT_DIR/README.md")
grep -Fq "Requirements: Git, Bash, and \`flock\` from util-linux" <<<"$evaluation_docs" || {
  echo 'README local evaluation instructions omit the supported compiler/bootstrap prerequisites' >&2
  exit 1
}
grep -Fq 'launcher downloads the repository-pinned Go 1.26.12 toolchain' <<<"$evaluation_docs" || {
  echo 'README local evaluation instructions omit the temporary toolchain bootstrap behavior' >&2
  exit 1
}
grep -Fxq 'bash scripts/evaluate-local.sh' <<<"$evaluation_docs" || {
  echo 'README local evaluation instructions omit the one-command launcher' >&2
  exit 1
}
development_docs=$(awk '
  /^### Local development$/ { in_development = 1 }
  /^### / && in_development && $0 != "### Local development" { exit }
  in_development { print }
' "$ROOT_DIR/README.md")
grep -Fq "development commands such as \`make check\` and \`go run\` require an installed Go" <<<"$development_docs" || {
  echo 'README must distinguish the local preview bootstrap from full development toolchain requirements' >&2
  exit 1
}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/repo/scripts"
cp "$ROOT_DIR/scripts/evaluate.sh" "$ROOT_DIR/scripts/evaluation-lock.sh" "$tmp/repo/scripts/"
ROOT_DIR="$tmp/repo"
binary="$tmp/fake-stepanel"
report="$tmp/environment"
mkdir -p "$tmp/bin"
cat > "$tmp/bin/make" <<'EOF'
#!/usr/bin/env bash
printf 'unexpected make invocation\n' > "$EVALUATION_TEST_MAKE_MARKER"
exit 99
EOF
chmod 0700 "$tmp/bin/make"
if EVALUATION_TEST_MAKE_MARKER="$tmp/make-invoked" PATH="$tmp/bin:$PATH" \
  bash "$ROOT_DIR/scripts/evaluate.sh" "$tmp/missing-stepanel" >"$tmp/missing-output" 2>&1; then
  echo 'missing evaluation binary was accepted' >&2
  exit 1
fi
grep -Fq 'binary is not executable' "$tmp/missing-output"
grep -Fq "run \`bash scripts/evaluate-local.sh\` from the checkout" "$tmp/missing-output"
[[ ! -e $tmp/make-invoked ]] || {
  echo 'evaluation error message unexpectedly executed make' >&2
  exit 1
}
cat > "$binary" <<'EOF'
#!/usr/bin/env bash
env | sort > "$EVALUATION_TEST_REPORT"
EOF
chmod 0700 "$binary"

export STEPANEL_PREVIEW_NO_BROWSER=1
EVALUATION_TEST_REPORT=$report \
STEPANEL_ENV=production \
STEPANEL_DEVELOPMENT_ADMIN=0 \
STEPANEL_LISTEN=0.0.0.0:443 \
STEPANEL_ADMIN_PASSWORD=should-not-leak \
bash "$ROOT_DIR/scripts/evaluate.sh" "$binary" > "$tmp/output"

grep -Fxq 'STEPANEL_ENV=development' "$report"
grep -Fxq 'STEPANEL_DEVELOPMENT_ADMIN=1' "$report"
grep -Eq '^STEPANEL_LISTEN=127\.0\.0\.1:[0-9]+$' "$report"
audit_key=$(sed -n 's/^STEPANEL_AUDIT_KEY=//p' "$report")
[[ $audit_key =~ ^[[:xdigit:]]{64}$ ]]
state_dir="$ROOT_DIR/data/.evaluation"
while IFS=' ' read -r name relative; do
  [[ -n $name ]] || continue
  grep -Fxq "$name=$state_dir/$relative" "$report" || {
    echo "evaluation did not isolate $name" >&2
    exit 1
  }
done <<'PATHS'
STEPANEL_AUDIT_LOG stepanel-audit.jsonl
STEPANEL_JOB_STATE jobs.json
STEPANEL_SESSION_STATE sessions.json
STEPANEL_ACCOUNT_STATE accounts.json
STEPANEL_CONTROL_PLANE_DB stepanel-control.db
STEPANEL_ENVIRONMENT_STATE site-environments.json
STEPANEL_REDIS_STATE redis-allocations.json
STEPANEL_IMPORT_ROOT imports
STEPANEL_BACKUP_ROOT backups
STEPANEL_WEB_ROOT www
STEPANEL_HOME_ROOT home
STEPANEL_MAIL_ROOT mail
STEPANEL_NVM_DIR nvm
STEPANEL_PROXY_ROOT proxy
STEPANEL_VHOST_ROOT vhosts
STEPANEL_APP_ROOT apps
STEPANEL_MALWARE_ROOT quarantine
STEPANEL_RECOVERY_ROOT www/sites/.stepanel-recovery
PATHS
if grep -Eq 'should-not-leak|STEPANEL_ADMIN_PASSWORD=' "$report"; then
  echo 'evaluation inherited a production credential' >&2
  exit 1
fi
grep -Fq 'Do not expose this listener or use customer data.' "$tmp/output"
[[ $(stat -c %a "$ROOT_DIR/data/.evaluation/audit.key") == 600 ]]
[[ ! -e "$ROOT_DIR/data/stepanel-control.db" && ! -e "$ROOT_DIR/data/stepanel-audit.jsonl" ]] || {
  echo 'evaluation fixture unexpectedly wrote into the normal data directory' >&2
  exit 1
}
EVALUATION_TEST_REPORT=$report \
STEPANEL_AUDIT_KEY=inherited-key \
bash "$ROOT_DIR/scripts/evaluate.sh" "$binary" > "$tmp/restart-output"
[[ $(sed -n 's/^STEPANEL_AUDIT_KEY=//p' "$report") == "$audit_key" ]]

# A busy preferred port moves the preview to the next free loopback port
# instead of failing, and the preview-only port setting survives the
# STEPANEL_* environment reset.
if command -v python3 >/dev/null 2>&1; then
  python3 -c '
import socket, sys, time
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", 0)); s.listen(1)
print(s.getsockname()[1], flush=True)
time.sleep(60)
' > "$tmp/busy-port" &
  busy_pid=$!
  for _ in $(seq 1 50); do [[ -s $tmp/busy-port ]] && break; sleep 0.1; done
  busy_port=$(<"$tmp/busy-port")
  EVALUATION_TEST_REPORT=$report STEPANEL_PREVIEW_PORT=$busy_port \
    bash "$ROOT_DIR/scripts/evaluate.sh" "$binary" > "$tmp/busy-output"
  kill "$busy_pid" 2>/dev/null || true # best-effort: test listener cleanup
  wait "$busy_pid" 2>/dev/null || true
  listen=$(sed -n 's/^STEPANEL_LISTEN=//p' "$report")
  [[ $listen == 127.0.0.1:* && ${listen#127.0.0.1:} != "$busy_port" ]] || {
    echo "evaluation did not move off busy port $busy_port (got $listen)" >&2
    exit 1
  }
  grep -Fq "http://$listen" "$tmp/busy-output"
fi
cat > "$tmp/bin/ss" <<'EOF'
#!/usr/bin/env bash
case " $* " in
  *'sport = :65535'*) echo 'LISTEN 0 1 127.0.0.1:65535 0.0.0.0:*' ;;
  *'sport = :65536'*) printf 'out-of-range probe\n' > "$EVALUATION_TEST_PORT_PROBE" ;;
esac
EOF
chmod 0700 "$tmp/bin/ss"
if EVALUATION_TEST_PORT_PROBE="$tmp/out-of-range-probe" STEPANEL_PREVIEW_PORT=65535 \
  EVALUATION_TEST_REPORT="$report" PATH="$tmp/bin:$PATH" \
  bash "$ROOT_DIR/scripts/evaluate.sh" "$binary" > "$tmp/exhausted-ports" 2>&1; then
  echo 'evaluation accepted an occupied final TCP port' >&2
  exit 1
fi
grep -Fq 'Could not find a free loopback port' "$tmp/exhausted-ports"
[[ ! -e $tmp/out-of-range-probe ]] || {
  echo 'evaluation probed a port above 65535' >&2
  exit 1
}
if STEPANEL_PREVIEW_PORT=80 bash "$ROOT_DIR/scripts/evaluate.sh" "$binary" >"$tmp/bad-port" 2>&1; then
  echo 'privileged preview port was accepted' >&2
  exit 1
fi
grep -Fq 'STEPANEL_PREVIEW_PORT must be a port number' "$tmp/bad-port"

# Only one preview may use this checkout's state at a time. Hold the same
# advisory lock as the real preview process; the PID file is only diagnostic.
pid_file="$ROOT_DIR/data/.evaluation/preview.pid"
[[ -s $pid_file ]] || { echo 'preview did not record its process' >&2; exit 1; }
lock_file="$ROOT_DIR/data/.evaluation/preview.lock"
flock --no-fork -n "$lock_file" sleep 30 &
running_pid=$!
for _ in $(seq 1 50); do
  flock -n "$lock_file" true 2>/dev/null || break
  sleep 0.1
done
flock -n "$lock_file" true 2>/dev/null && { echo 'could not acquire the preview fixture lock' >&2; exit 1; }
printf '%s http://127.0.0.1:8081\n' "$running_pid" > "$pid_file"
if EVALUATION_TEST_REPORT=$report bash "$ROOT_DIR/scripts/evaluate.sh" "$binary" > "$tmp/second-output" 2>&1; then
  kill "$running_pid" 2>/dev/null || true # best-effort: test process cleanup
  echo 'a second preview started against the same state directory' >&2
  exit 1
fi
kill "$running_pid" 2>/dev/null || true # best-effort: test process cleanup
wait "$running_pid" 2>/dev/null || true
grep -Fq 'already running for this checkout' "$tmp/second-output" || { cat "$tmp/second-output" >&2; exit 1; }
printf '%s http://127.0.0.1:8081\n' "$running_pid" > "$pid_file"
EVALUATION_TEST_REPORT=$report bash "$ROOT_DIR/scripts/evaluate.sh" "$binary" > "$tmp/stale-output" 2>&1 ||
  { cat "$tmp/stale-output" >&2; echo 'a stale preview PID blocked the preview' >&2; exit 1; }
sleep 30 &
unrelated_pid=$!
printf '%s http://127.0.0.1:8081\n' "$unrelated_pid" > "$pid_file"
EVALUATION_TEST_REPORT=$report bash "$ROOT_DIR/scripts/evaluate.sh" "$binary" > "$tmp/reused-output" 2>&1 ||
  { kill "$unrelated_pid" 2>/dev/null; echo 'an unrelated process with a recorded PID blocked the preview' >&2; exit 1; }
kill "$unrelated_pid" 2>/dev/null || true # best-effort: test process cleanup
wait "$unrelated_pid" 2>/dev/null || true

# The advertised launcher creates a different binary path for every build.
# Lock it before that build: a second invocation must fail without producing
# another temporary binary while the first preview is serving.
mock_root="$tmp/mock-checkout"
mkdir -p "$mock_root/scripts" "$mock_root/cmd/stepanel"
cp "$SOURCE_ROOT/scripts/evaluate-local.sh" "$SOURCE_ROOT/scripts/evaluate.sh" \
  "$SOURCE_ROOT/scripts/evaluation-lock.sh" "$mock_root/scripts/"
printf 'module preview-lock-fixture\n' > "$mock_root/go.mod"
cat > "$mock_root/scripts/go-toolchain.sh" <<'EOF'
stepanel_prepare_go() { :; }
stepanel_go() {
  local output=''
  while (($#)); do
    if [[ $1 == -o ]]; then output=$2; shift 2; else shift; fi
  done
  [[ -n $output ]]
  printf '%s\n' "$output" >> "$EVALUATION_TEST_BUILD_LOG"
  cat > "$output" <<'BINARY'
#!/usr/bin/env bash
printf '%s\n' "$0" >> "$EVALUATION_TEST_SERVER_LOG"
sleep 5
BINARY
  chmod 0700 "$output"
}
EOF
build_log="$tmp/preview-builds"
server_log="$tmp/preview-servers"
EVALUATION_TEST_BUILD_LOG=$build_log EVALUATION_TEST_SERVER_LOG=$server_log \
  bash "$mock_root/scripts/evaluate-local.sh" >"$tmp/local-first-output" 2>&1 &
first_preview=$!
for _ in $(seq 1 100); do [[ -s $server_log ]] && break; sleep 0.1; done
[[ -s $server_log ]] || { kill "$first_preview" 2>/dev/null || true; echo 'first local preview did not start' >&2; exit 1; }
[[ $(wc -l < "$build_log") == 1 ]] || { echo 'first local preview did not create exactly one temporary binary' >&2; exit 1; }
if EVALUATION_TEST_BUILD_LOG=$build_log EVALUATION_TEST_SERVER_LOG=$server_log \
  bash "$mock_root/scripts/evaluate-local.sh" >"$tmp/local-second-output" 2>&1; then
  kill "$first_preview" 2>/dev/null || true
  echo 'a second local preview built and started against the same state directory' >&2
  exit 1
fi
grep -Fq 'already running for this checkout' "$tmp/local-second-output" || { cat "$tmp/local-second-output" >&2; exit 1; }
[[ $(wc -l < "$build_log") == 1 ]] || { echo 'the second local preview compiled before lock rejection' >&2; exit 1; }
wait "$first_preview"

echo 'local evaluation entrypoint contract passed'
