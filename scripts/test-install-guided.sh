#!/usr/bin/env bash
set -Eeuo pipefail

# This suite verifies guided-installer control flow. Resource threshold and
# disk-topology behavior are asserted with deterministic fixtures in
# test-install-build-preflight.sh, so keep this contract independent of the
# runner's real /tmp size and cgroup ceiling.
export STEPANEL_MIN_BUILD_TMP_KIB=1 STEPANEL_MIN_BUILD_REPO_KIB=1 \
  STEPANEL_MIN_BUILD_CACHE_KIB=1 STEPANEL_MIN_BUILD_MEMORY_KIB=1

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
mkdir -p "$tmp/cgroup-fixture"
echo max >"$tmp/cgroup-fixture/memory.max"
printf '0::/\n' >"$tmp/proc-cgroup-fixture"
export STEPANEL_BUILD_PROC_CGROUP="$tmp/proc-cgroup-fixture" \
  STEPANEL_BUILD_CGROUP_DIR="$tmp/cgroup-fixture" STEPANEL_BUILD_CGROUP_ROOT="$tmp/cgroup-fixture"
cleanup() {
  if [[ ${KEEP_GUIDED_TEST_TMP:-0} == 1 ]]; then
    printf 'Preserved guided installer test artifacts in %s\n' "$tmp" >&2
  else
    rm -rf -- "$tmp"
  fi
}
trap cleanup EXIT
# The forced-kill cases below SIGKILL the guided installer, so its own
# cleanup trap never removes its build directory; keep that directory, and
# anything else it creates with mktemp, inside this test's directory.
export TMPDIR="$tmp"
# This contract test uses stub compilers and never writes build payloads.
# Keep it independent of the disposable runner's real free-space capacity;
# scripts/test-install-build-preflight.sh tests the production thresholds.
export STEPANEL_MIN_BUILD_TMP_KIB=1 STEPANEL_MIN_BUILD_REPO_KIB=1 STEPANEL_MIN_BUILD_CACHE_KIB=1
fake_repo="$tmp/repo"
fake_bin="$tmp/bin"
export FAKE_REPO="$fake_repo"
mkdir -p "$fake_repo/scripts" "$fake_bin"
cp "$repo/scripts/install-guided.sh" "$fake_repo/scripts/install-guided.sh"
cp "$repo/scripts/install-build-preflight.sh" "$fake_repo/scripts/install-build-preflight.sh"
cp "$repo/scripts/install-host-preflight.sh" "$fake_repo/scripts/install-host-preflight.sh"
cp "$repo/scripts/go-toolchain.sh" "$fake_repo/scripts/go-toolchain.sh"
cp "$repo/scripts/prebuilt-binaries.sh" "$fake_repo/scripts/prebuilt-binaries.sh"
cat > "$fake_repo/scripts/build-caddy.sh" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
: "${CADDY_LOG:=$FAKE_REPO/caddy-build.log}"
[[ ${STEPANEL_CADDY_TARGETS:-} == amd64 || ${STEPANEL_CADDY_TARGETS:-} == arm64 ]] || {
  echo 'guided setup must build exactly one native Caddy architecture' >&2
  exit 1
}
printf '%s\n' "${STEPANEL_CADDY_TARGETS:-amd64 arm64}" >> "$CADDY_LOG"
grep -Fq -- '--package-preflight-only' "$SUDO_LOG" || {
  echo 'Caddy build started before selected package availability was checked' >&2
  exit 1
}
mkdir -p "$STEPANEL_CADDY_BUILD_DIR"
for arch in ${STEPANEL_CADDY_TARGETS:-amd64 arm64}; do
  printf '%s\n' '#!/usr/bin/env bash' 'exit 0' > "$STEPANEL_CADDY_BUILD_DIR/caddy_linux_$arch"
  chmod 0755 "$STEPANEL_CADDY_BUILD_DIR/caddy_linux_$arch"
done
SH
chmod 0755 "$fake_repo/scripts/build-caddy.sh"
printf 'module guided-test\n\ntoolchain go1.26.12\n' > "$fake_repo/go.mod"
touch "$fake_repo/install.sh"
chmod 0755 "$fake_repo/install.sh"

cat > "$fake_bin/go" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
if [[ ${1:-} == version ]]; then
  printf 'go version %s linux/amd64\n' "${GO_TEST_VERSION:-go1.26.12}"
  exit 0
fi
if [[ ${1:-} == env ]]; then
  case ${2:-} in
    GOCACHE) printf '%s/.cache/go-build\n' "$HOME" ;;
    GOPATH) printf '%s/go\n' "$HOME" ;;
    GOMODCACHE) printf '%s/go/pkg/mod\n' "$HOME" ;;
    *) exit 2 ;;
  esac
  exit 0
fi
if [[ ${VERIFY_RECOVERED_SET:-0} == 1 && " $* " == *' build '* ]]; then
  [[ $($FAKE_REPO/stepanel) == previous-panel ]]
  [[ $($FAKE_REPO/stepanel-root) == previous-root ]]
  [[ $($FAKE_REPO/stepanelctl) == previous-cli ]]
fi
printf '%s\n' "$*" >> "$GO_LOG"
output=
while (($#)); do
  if [[ $1 == -o ]]; then output=$2; shift 2; else shift; fi
done
[[ -n $output ]]
printf '%s\n' '#!/usr/bin/env bash' "printf '%s\\n' '${BUILD_ID:-fake-build}'" > "$output"
chmod 0755 "$output"
SH
cat > "$fake_bin/sudo" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
logged_args=("$@")
if [[ ${logged_args[0]:-} == env ]]; then
  env_index=1
  while (( env_index < ${#logged_args[@]} )) &&
    [[ ${logged_args[env_index]} == STEPANEL_ORIGINAL_SSH_USER=* ||
       ${logged_args[env_index]} == STEPANEL_ORIGINAL_SSH_CONNECTION=* ]]; do
    printf '%s\n' "${logged_args[env_index]}" >> "${SUDO_ENV_LOG:-/dev/null}"
    ((env_index += 1))
  done
  logged_args=("${logged_args[@]:env_index}")
fi
printf '%s\n' "${logged_args[*]}" >> "$SUDO_LOG"
if [[ -n ${SUDO_ARGV_LOG:-} ]]; then printf '%s\n' "${logged_args[@]}" >> "$SUDO_ARGV_LOG"; fi
if [[ ${1:-} == env ]]; then
  shift
  while [[ ${1:-} == STEPANEL_ORIGINAL_SSH_USER=* ||
           ${1:-} == STEPANEL_ORIGINAL_SSH_CONNECTION=* ]]; do
    export "$1"
    shift
  done
fi
if [[ ${1:-} == test && ${2:-} == -f && ${3:-} == /etc/ste-panel.env ]]; then
  [[ ${EXISTING_INSTALL:-0} == 1 ]]
  exit
fi
if [[ ${1:-} == awk ]]; then
  printf '%s\n' "${SELECTED_WEBSERVER:-caddy}"
  exit
fi
# The real installer reads the profile as root; stand in for it here.
if [[ ${1:-} == */install.sh && ${2:-} == --print-install-profile ]]; then
  printf '%s\n' "${CONFIG_TEST_PROFILE:-production}"
  exit
fi
# The leftovers classifier reports a clean host unless a case sets one.
if [[ ${2:-} == */install-leftovers.sh ]]; then
  echo "${LEFTOVERS_STATE:-none}"
  exit
fi
if [[ ${2:-} == */install-host-preflight.sh && ${PREFLIGHT_FAIL:-0} == 1 ]]; then
  exit 42
fi
if [[ " $* " == *' --setup-only '* ]]; then
  printf 'STEPANEL_WEBSERVER="caddy"\n' > "$FAKE_REPO/stepanel-install.env"
  chmod 0600 "$FAKE_REPO/stepanel-install.env"
fi
SH
cat > "$fake_bin/curl" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
printf '%s\n' "$*" >> "$DOWNLOAD_LOG"
while (($#)); do
  if [[ $1 == --output ]]; then : > "$2"; exit 0; fi
  shift
done
exit 1
SH
cat > "$fake_bin/sha256sum" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
read -r expected archive
printf 'verify:%s\n' "$expected" >> "$BOOTSTRAP_LOG"
[[ ${BAD_CHECKSUM:-0} != 1 && -f ${archive#*  } ]]
SH
cat > "$fake_bin/tar" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
printf 'extract\n' >> "$BOOTSTRAP_LOG"
dest=
while (($#)); do
  if [[ $1 == -C ]]; then dest=$2; shift 2; else shift; fi
done
mkdir -p "$dest/go/bin"
cat > "$dest/go/bin/go" <<'GO'
#!/usr/bin/env bash
set -Eeuo pipefail
if [[ ${1:-} == version ]]; then echo 'go version go1.26.12 linux/amd64'; exit 0; fi
[[ ${GOTOOLCHAIN:-} == local ]]
printf '%s\n' "$*" >> "$GO_LOG"
output=
while (($#)); do
  if [[ $1 == -o ]]; then output=$2; shift 2; else shift; fi
done
printf '%s\n' '#!/usr/bin/env bash' "printf '%s\\n' '${BUILD_ID:-fake-build}'" > "$output"
chmod 0755 "$output"
GO
chmod 0755 "$dest/go/bin/go"
SH
chmod 0755 "$fake_bin"/*

GO_LOG="$tmp/go.log" SUDO_LOG="$tmp/sudo.log" SUDO_ENV_LOG="$tmp/sudo-env.log" \
  STEPANEL_ORIGINAL_SSH_USER=ssh-operator \
  STEPANEL_ORIGINAL_SSH_CONNECTION='203.0.113.5 5555 192.0.2.1 22' GO=go SUDO=sudo \
  GOTOOLCHAIN=auto PATH="$fake_bin:$PATH" \
  bash "$fake_repo/scripts/install-guided.sh" --take-over-host
[[ -x $fake_repo/stepanel && -x $fake_repo/stepanel-root ]]
[[ -x $fake_repo/stepanelctl ]]
grep -Fq './cmd/stepanel' "$tmp/go.log"
grep -Fq './cmd/stepanel-root' "$tmp/go.log"
grep -Fq './cmd/stepanelctl' "$tmp/go.log"
[[ $(wc -l < "$tmp/sudo.log") == 7 ]]
grep -Fq 'test -f /etc/ste-panel.env' "$tmp/sudo.log"
grep -Fq 'install-host-preflight.sh' "$tmp/sudo.log"
[[ $(tail -n 1 "$tmp/sudo.log") == "./install.sh --config $fake_repo/stepanel-install.env --confirm-plan --take-over-host" ]]
[[ $(tail -n 2 "$tmp/sudo-env.log") == "$(printf '%s\n' \
  'STEPANEL_ORIGINAL_SSH_USER=ssh-operator' \
  'STEPANEL_ORIGINAL_SSH_CONNECTION=203.0.113.5 5555 192.0.2.1 22')" ]]
if grep -Fq sudo "$tmp/go.log"; then
  echo 'Go build unexpectedly ran with sudo' >&2
  exit 1
fi

# A guided dry-run saves setup answers and previews the plan without building
# the selected Caddy binary or mutating host configuration.
rm -f -- "$fake_repo/caddy" "$fake_repo/stepanel" "$fake_repo/stepanel-root" "$fake_repo/stepanelctl"
env GO=go GO_LOG="$tmp/guided-dry-run-go.log" SUDO_LOG="$tmp/guided-dry-run-sudo.log" \
  SUDO=sudo GOTOOLCHAIN=auto PATH="$fake_bin:$PATH" \
  bash "$fake_repo/scripts/install-guided.sh" --dry-run > "$tmp/guided-dry-run.out"
grep -Fq 'skipping the selected web-server build' "$tmp/guided-dry-run.out"
[[ ! -e $fake_repo/caddy ]]
[[ $(tail -n 1 "$tmp/guided-dry-run-sudo.log") == "./install.sh --config $fake_repo/stepanel-install.env --dry-run" ]]
grep -Fq './install.sh --guided --setup-only --dry-run' "$tmp/guided-dry-run-sudo.log"

if env GO=go GO_LOG="$tmp/preflight-fail-go.log" \
  SUDO_LOG="$tmp/preflight-fail-sudo.log" SUDO=sudo PREFLIGHT_FAIL=1 \
  PATH="$fake_bin:$PATH" bash "$fake_repo/scripts/install-guided.sh" \
  >"$tmp/preflight-fail.out" 2>&1; then
  echo 'bootstrap continued after a failed host preflight' >&2
  exit 1
fi
grep -Fq 'install-host-preflight.sh' "$tmp/preflight-fail-sudo.log"
[[ ! -e $tmp/preflight-fail-go.log ]]

# Leftovers of an earlier, interrupted install stop a fresh setup before any
# build and point at the recovery guide.
if env GO=go GO_LOG="$tmp/leftover-go.log" SUDO_LOG="$tmp/leftover-sudo.log" SUDO=sudo \
  LEFTOVERS_STATE=ambiguous PATH="$fake_bin:$PATH" bash "$fake_repo/scripts/install-guided.sh" \
  >"$tmp/leftover.out" 2>&1; then
  echo 'fresh setup continued with ambiguous leftovers' >&2
  exit 1
fi
grep -Fq 'Installation state is ambiguous' "$tmp/leftover.out"
grep -Fq 'INSTALLER_RECOVERY.md' "$tmp/leftover.out"
[[ ! -e $tmp/leftover-go.log ]]
# A read-only earlier attempt (it only inspected the host) does not block.
env GO=go GO_LOG="$tmp/readonly-go.log" SUDO_LOG="$tmp/readonly-sudo.log" SUDO=sudo \
  GOTOOLCHAIN=auto \
  LEFTOVERS_STATE=read-only PATH="$fake_bin:$PATH" bash "$fake_repo/scripts/install-guided.sh" \
  >"$tmp/readonly.out" 2>&1
grep -Fq 'no changes were made); continuing' "$tmp/readonly.out"
[[ -s $tmp/readonly-go.log ]]

# The build uses only the go.mod-pinned compiler: an installed Go that is
# exactly that version is used (whatever GOTOOLCHAIN says); a missing, older
# or newer one is replaced by the verified download.
for compiler_mode in missing old newer local matching; do
  rm -f -- "$fake_repo/stepanel" "$fake_repo/stepanel-root" "$fake_repo/stepanelctl"
  : > "$tmp/bootstrap.log"
  env_args=(GO=go GO_LOG="$tmp/$compiler_mode-go.log" SUDO_LOG="$tmp/$compiler_mode-sudo.log"
    BOOTSTRAP_LOG="$tmp/bootstrap.log" DOWNLOAD_LOG="$tmp/download.log"
    SUDO=sudo PATH="$fake_bin:$PATH")
  case "$compiler_mode" in
    missing) env_args+=(GO="$tmp/missing-go") ;;
    old) env_args+=(GO_TEST_VERSION=go1.20.14) ;;
    newer) env_args+=(GO_TEST_VERSION=go1.27.2 GOTOOLCHAIN=auto) ;;
    local) env_args+=(GOTOOLCHAIN=local) ;;
    matching) env_args+=(GOTOOLCHAIN=auto) ;;
  esac
  env "${env_args[@]}" bash "$fake_repo/scripts/install-guided.sh"
  [[ -x $fake_repo/stepanel && -x $fake_repo/stepanel-root && -x $fake_repo/stepanelctl ]]
  case $compiler_mode in
    local|matching) [[ ! -s $tmp/bootstrap.log ]] || { echo "$compiler_mode: downloaded a compiler although the installed Go matches the pin" >&2; exit 1; } ;;
    *) [[ $(<"$tmp/bootstrap.log") == $'verify:'* && $(tail -n 1 "$tmp/bootstrap.log") == extract ]] || { echo "$compiler_mode: did not use the verified pinned compiler" >&2; exit 1; } ;;
  esac
  [[ $(wc -l < "$tmp/$compiler_mode-sudo.log") == 7 ]]
  grep -Fq 'test -f /etc/ste-panel.env' "$tmp/$compiler_mode-sudo.log"
  grep -Fq 'install-host-preflight.sh' "$tmp/$compiler_mode-sudo.log"
  [[ $(tail -n 1 "$tmp/$compiler_mode-sudo.log") == "./install.sh --config $fake_repo/stepanel-install.env --confirm-plan" ]]
  grep -Fq './cmd/stepanel' "$tmp/$compiler_mode-go.log"
  if [[ $compiler_mode == missing ]]; then
    grep -Fq -- '--progress-bar' "$tmp/download.log"
  fi
done

rm -f -- "$fake_repo/stepanel" "$fake_repo/stepanel-root" "$fake_repo/stepanelctl"
env GO=go GO_LOG="$tmp/existing-go.log" SUDO_LOG="$tmp/existing-sudo.log" \
  BOOTSTRAP_LOG="$tmp/existing-bootstrap.log" DOWNLOAD_LOG="$tmp/existing-download.log" \
  GOTOOLCHAIN=auto SUDO=sudo EXISTING_INSTALL=1 PATH="$fake_bin:$PATH" \
  bash "$fake_repo/scripts/install-guided.sh" >"$tmp/existing.out"
[[ $(wc -l < "$tmp/existing-sudo.log") == 5 ]]
grep -Fq 'test -f /etc/ste-panel.env' "$tmp/existing-sudo.log"
grep -Fq 'awk -F' "$tmp/existing-sudo.log"
! grep -Fq 'install-host-preflight.sh' "$tmp/existing-sudo.log"
[[ $(tail -n 1 "$tmp/existing-sudo.log") == './install.sh --confirm-plan' ]]
grep -Fq 'Starting the native upgrade.' "$tmp/existing.out"

# A setup file generated by `stepanel setup --output` can flow through the
# same pinned build and read-only preflight, with argv boundaries preserved.
config_path="$tmp/operator setup.env"
: > "$config_path"
chmod 0600 "$config_path"
rm -f -- "$fake_repo/caddy"
env GO=go SUDO=sudo SUDO_LOG="$tmp/config-sudo.log" \
  SUDO_ARGV_LOG="$tmp/config-sudo-argv.log" GO_LOG="$tmp/config-go.log" \
  PATH="$fake_bin:$PATH" BUILD_ID=config-build GOTOOLCHAIN=auto \
  bash "$fake_repo/scripts/install-guided.sh" --config "$config_path" --dry-run \
  > "$tmp/config.out"
[[ $(tail -n 4 "$tmp/config-sudo-argv.log") == "$(printf './install.sh\n--config\n%s\n--dry-run' "$config_path")" ]]
grep -Fq 'skipping the selected web-server build' "$tmp/config.out"
[[ ! -e $fake_repo/caddy ]]
grep -Fq 'install-host-preflight.sh' "$tmp/config-sudo.log"

# A settings file the installer already secured is root-owned 0600, so the
# wrapper cannot read it. It must read the profile through the privileged
# installer, never by itself (an owner-unreadable mode stands in for root ownership),
# and carry a staging-only profile through to the install.
unreadable_config="$tmp/secured.env"
printf 'STEPANEL_INSTALL_PROFILE="staging-only"\n' > "$unreadable_config"
chmod 0200 "$unreadable_config"
env GO=go SUDO=sudo SUDO_LOG="$tmp/secured-sudo.log" GO_LOG="$tmp/secured-go.log" \
  PATH="$fake_bin:$PATH" BUILD_ID=secured-build GOTOOLCHAIN=auto CONFIG_TEST_PROFILE=staging-only \
  bash "$fake_repo/scripts/install-guided.sh" --config "$unreadable_config" --dry-run \
  > "$tmp/secured.out" 2>&1 || { cat "$tmp/secured.out" >&2; echo 'a root-secured settings file could not be reused' >&2; exit 1; }
grep -Fq -- "install.sh --print-install-profile --config $unreadable_config" "$tmp/secured-sudo.log"
[[ $(tail -n 1 "$tmp/secured-sudo.log") == "./install.sh --config $unreadable_config --dry-run --staging-only" ]] || {
  echo "staging-only profile was not carried through: $(tail -n 1 "$tmp/secured-sudo.log")" >&2; exit 1; }
chmod 0600 "$unreadable_config"

# A saved Apache profile must not compile or publish the optional Caddy binary.
apache_config="$tmp/apache.env"
printf 'STEPANEL_WEBSERVER="apache"\n' > "$apache_config"
chmod 0600 "$apache_config"
rm -f -- "$fake_repo/caddy" "$fake_repo/caddy-build.log"
env GO=go SUDO=sudo SUDO_LOG="$tmp/apache-sudo.log" GO_LOG="$tmp/apache-go.log" \
  SELECTED_WEBSERVER=apache PATH="$fake_bin:$PATH" GOTOOLCHAIN=auto \
  bash "$fake_repo/scripts/install-guided.sh" --config "$apache_config" \
  > "$tmp/apache.out"
[[ ! -e $fake_repo/caddy && ! -e $fake_repo/caddy-build.log ]]
[[ $(tail -n 1 "$tmp/apache-sudo.log") == "./install.sh --confirm-plan --config $apache_config" ]]

# Resolve relative settings against the caller's directory before the wrapper
# changes into the checkout for compilation and installation.
relative_dir="$tmp/relative config"
mkdir -p "$relative_dir"
printf 'STEPANEL_PANEL_HOSTNAME="example.test"\n' > "$relative_dir/settings.env"
chmod 0600 "$relative_dir/settings.env"
(
  cd "$relative_dir"
  env GO=go SUDO=sudo SUDO_LOG="$tmp/relative-sudo.log" \
    SUDO_ARGV_LOG="$tmp/relative-sudo-argv.log" GO_LOG="$tmp/relative-go.log" \
    PATH="$fake_bin:$PATH" GOTOOLCHAIN=auto bash "$fake_repo/scripts/install-guided.sh" \
    --config settings.env --dry-run > "$tmp/relative.out"
)
[[ $(tail -n 4 "$tmp/relative-sudo-argv.log") == "$(printf './install.sh\n--config\n%s\n--dry-run' "$relative_dir/settings.env")" ]]

for invalid_config in missing linked; do
  invalid_path="$tmp/$invalid_config.env"
  if [[ $invalid_config == linked ]]; then
    ln -s "$config_path" "$invalid_path"
  fi
  if env GO=go SUDO=sudo GO_LOG="$tmp/invalid-$invalid_config-build.log" \
    SUDO_LOG="$tmp/invalid-$invalid_config-sudo.log" PATH="$fake_bin:$PATH" \
    bash "$fake_repo/scripts/install-guided.sh" --config "$invalid_path" \
    > "$tmp/$invalid_config.out" 2>&1; then
    echo "guided installer accepted $invalid_config setup settings" >&2
    exit 1
  fi
  [[ ! -e $tmp/invalid-$invalid_config-build.log && ! -e $tmp/invalid-$invalid_config-sudo.log ]]
done

if env GO=go SUDO=sudo GO_LOG="$tmp/duplicate-config-go.log" \
  SUDO_LOG="$tmp/duplicate-config-sudo.log" PATH="$fake_bin:$PATH" \
  bash "$fake_repo/scripts/install-guided.sh" --config a.env --config=b.env \
  > "$tmp/duplicate-config.out" 2>&1; then
  echo 'guided installer accepted conflicting setup files' >&2
  exit 1
fi
[[ ! -e $tmp/duplicate-config-go.log && ! -e $tmp/duplicate-config-sudo.log ]]

# If publishing the final executable fails, earlier renames are rolled back.
# A subsequent complete run must publish all binaries from one build identity.
cat > "$fake_repo/stepanel" <<'SH'
#!/usr/bin/env bash
echo previous-panel
SH
cat > "$fake_repo/stepanel-root" <<'SH'
#!/usr/bin/env bash
echo previous-root
SH
cat > "$fake_repo/stepanelctl" <<'SH'
#!/usr/bin/env bash
echo previous-cli
SH
chmod 0755 "$fake_repo/stepanel" "$fake_repo/stepanel-root" "$fake_repo/stepanelctl"
real_mv=$(command -v mv)
cat > "$fake_bin/mv" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
target=${@: -1}
if [[ ${FAIL_FINAL_PUBLISH:-0} == 1 && $target == */stepanelctl ]]; then exit 1; fi
"$REAL_MV" "$@"
if [[ ${KILL_AFTER_PANEL_PUBLISH:-0} == 1 && $target == */stepanel ]]; then
  kill -KILL "$PPID"
fi
if [[ ${KILL_AFTER_ROOT_PUBLISH:-0} == 1 && $target == */stepanel-root ]]; then
  kill -KILL "$PPID"
fi
SH
chmod 0755 "$fake_bin/mv"
if env GO=go SUDO=sudo SUDO_LOG="$tmp/interrupted-sudo.log" \
  GO_LOG="$tmp/interrupted-go.log" PATH="$fake_bin:$PATH" \
  GOTOOLCHAIN=auto BUILD_ID=interrupted-build \
  REAL_MV="$real_mv" FAIL_FINAL_PUBLISH=1 \
  bash "$fake_repo/scripts/install-guided.sh" >"$tmp/interrupted.out" 2>&1; then
  echo 'guided build continued after the final binary publication failed' >&2
  exit 1
fi
[[ $("$fake_repo/stepanel") == previous-panel ]]
[[ $("$fake_repo/stepanel-root") == previous-root ]]
[[ $("$fake_repo/stepanelctl") == previous-cli ]]
env GO=go SUDO=sudo SUDO_LOG="$tmp/restart-sudo.log" \
  GO_LOG="$tmp/restart-go.log" PATH="$fake_bin:$PATH" \
  GOTOOLCHAIN=auto BUILD_ID=restart-build \
  REAL_MV="$real_mv" bash "$fake_repo/scripts/install-guided.sh" >"$tmp/restart.out"
[[ $("$fake_repo/stepanel") == restart-build ]]
[[ $("$fake_repo/stepanel-root") == restart-build ]]
[[ $("$fake_repo/stepanelctl") == restart-build ]]

# A hard process kill after the first rename leaves a durable journal. On the
# next invocation recovery must restore the old matched set before the Go
# build starts, then publish the new set by one build identity.
cat > "$fake_repo/stepanel" <<'SH'
#!/usr/bin/env bash
echo previous-panel
SH
cat > "$fake_repo/stepanel-root" <<'SH'
#!/usr/bin/env bash
echo previous-root
SH
cat > "$fake_repo/stepanelctl" <<'SH'
#!/usr/bin/env bash
echo previous-cli
SH
chmod 0755 "$fake_repo/stepanel" "$fake_repo/stepanel-root" "$fake_repo/stepanelctl"
if env GO=go SUDO=sudo SUDO_LOG="$tmp/killed-sudo.log" \
  GO_LOG="$tmp/killed-go.log" PATH="$fake_bin:$PATH" \
  GOTOOLCHAIN=auto BUILD_ID=killed-build REAL_MV="$real_mv" \
  KILL_AFTER_PANEL_PUBLISH=1 \
  bash "$fake_repo/scripts/install-guided.sh" >"$tmp/killed.out" 2>&1; then
  echo 'guided installer survived a forced kill during binary publication' >&2
  exit 1
fi
[[ -d $fake_repo/.stepanel-guided-publish ]]
[[ $("$fake_repo/stepanel") == killed-build ]]
[[ $("$fake_repo/stepanel-root") == previous-root ]]
[[ $("$fake_repo/stepanelctl") == previous-cli ]]
env GO=go SUDO=sudo SUDO_LOG="$tmp/recovered-sudo.log" \
  GO_LOG="$tmp/recovered-go.log" PATH="$fake_bin:$PATH" \
  GOTOOLCHAIN=auto BUILD_ID=recovered-build REAL_MV="$real_mv" \
  FAKE_REPO="$fake_repo" VERIFY_RECOVERED_SET=1 \
  bash "$fake_repo/scripts/install-guided.sh" >"$tmp/recovered.out" 2>&1
[[ ! -e $fake_repo/.stepanel-guided-publish ]]
[[ $("$fake_repo/stepanel") == recovered-build ]]
[[ $("$fake_repo/stepanel-root") == recovered-build ]]
[[ $("$fake_repo/stepanelctl") == recovered-build ]]
grep -Fq 'Recovering an interrupted guided binary publication' "$tmp/recovered.out"

# Also interrupt after the second of three publishes. Recovery must restore all
# old artifacts before the next build, including the CLI that had not yet been
# published when the process died.
cat > "$fake_repo/stepanel" <<'SH'
#!/usr/bin/env bash
echo previous-panel
SH
cat > "$fake_repo/stepanel-root" <<'SH'
#!/usr/bin/env bash
echo previous-root
SH
cat > "$fake_repo/stepanelctl" <<'SH'
#!/usr/bin/env bash
echo previous-cli
SH
chmod 0755 "$fake_repo/stepanel" "$fake_repo/stepanel-root" "$fake_repo/stepanelctl"
if env GO=go SUDO=sudo SUDO_LOG="$tmp/killed-middle-sudo.log" \
  GO_LOG="$tmp/killed-middle-go.log" PATH="$fake_bin:$PATH" \
  GOTOOLCHAIN=auto BUILD_ID=killed-middle-build REAL_MV="$real_mv" \
  KILL_AFTER_ROOT_PUBLISH=1 \
  bash "$fake_repo/scripts/install-guided.sh" >"$tmp/killed-middle.out" 2>&1; then
  echo 'guided installer survived a forced kill during binary-set publication' >&2
  exit 1
fi
[[ $("$fake_repo/stepanel") == killed-middle-build ]]
[[ $("$fake_repo/stepanel-root") == killed-middle-build ]]
[[ $("$fake_repo/stepanelctl") == previous-cli ]]
env GO=go SUDO=sudo SUDO_LOG="$tmp/recovered-middle-sudo.log" \
  GO_LOG="$tmp/recovered-middle-go.log" PATH="$fake_bin:$PATH" \
  GOTOOLCHAIN=auto BUILD_ID=recovered-middle-build REAL_MV="$real_mv" \
  FAKE_REPO="$fake_repo" VERIFY_RECOVERED_SET=1 \
  bash "$fake_repo/scripts/install-guided.sh" >"$tmp/recovered-middle.out" 2>&1
[[ $("$fake_repo/stepanel") == recovered-middle-build ]]
[[ $("$fake_repo/stepanel-root") == recovered-middle-build ]]
[[ $("$fake_repo/stepanelctl") == recovered-middle-build ]]
rm -f -- "$fake_bin/mv"

rm -f -- "$fake_repo/stepanel" "$fake_repo/stepanel-root" "$fake_repo/stepanelctl" "$tmp/bad-sudo.log"
if env GO="$tmp/missing-go" SUDO=sudo SUDO_LOG="$tmp/bad-sudo.log" \
  BOOTSTRAP_LOG="$tmp/bad-bootstrap.log" DOWNLOAD_LOG="$tmp/bad-download.log" \
  BAD_CHECKSUM=1 PATH="$fake_bin:$PATH" \
  bash "$fake_repo/scripts/install-guided.sh" >"$tmp/bad-checksum.out" 2>&1; then
  echo 'bootstrap accepted an archive with a failed SHA-256 check' >&2
  exit 1
fi
grep -Fq 'failed its SHA-256 check' "$tmp/bad-checksum.out"
if grep -Fq extract "$tmp/bad-bootstrap.log"; then
  echo 'bootstrap extracted an archive before verifying its checksum' >&2
  exit 1
fi
[[ ! -e $fake_repo/stepanel && ! -e $fake_repo/stepanel-root && ! -e $fake_repo/stepanelctl ]]
grep -Fq 'install-host-preflight.sh' "$tmp/bad-sudo.log"
if grep -Fq './install.sh' "$tmp/bad-sudo.log"; then
  echo 'bootstrap handed off to the installer after a failed checksum' >&2
  exit 1
fi

printf 'module guided-test\n\ntoolchain go1.27.0\n' > "$fake_repo/go.mod"
if env GO="$tmp/missing-go" SUDO=sudo SUDO_LOG="$tmp/unsupported-sudo.log" \
  PATH="$fake_bin:$PATH" bash "$fake_repo/scripts/install-guided.sh" \
  >"$tmp/unsupported-pin.out" 2>&1; then
  echo 'bootstrap accepted a pinned toolchain without a verified checksum' >&2
  exit 1
fi
grep -Fq 'No verified Go archive checksum is configured for go1.27.0 linux/amd64' "$tmp/unsupported-pin.out"
grep -Fq 'install-host-preflight.sh' "$tmp/unsupported-sudo.log"
if grep -Fq './install.sh' "$tmp/unsupported-sudo.log"; then
  echo 'bootstrap handed off after an unverified Go toolchain pin' >&2
  exit 1
fi

if GO_LOG="$tmp/invalid-go.log" SUDO_LOG="$tmp/invalid-sudo.log" GO=go SUDO=sudo PATH="$fake_bin:$PATH" \
  bash "$fake_repo/scripts/install-guided.sh" --unsafe-lab >/dev/null 2>&1; then
  echo 'bootstrap accepted an unsupported installer option' >&2
  exit 1
fi
[[ ! -e $tmp/invalid-go.log && ! -e $tmp/invalid-sudo.log ]]

echo 'Guided source installer bootstrap tests passed.'
