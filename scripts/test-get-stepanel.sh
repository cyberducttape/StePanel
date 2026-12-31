#!/usr/bin/env bash
set -Eeuo pipefail
unset GOTMPDIR

# Exercises the one-command bootstrap (scripts/get-stepanel.sh) with stub
# git, sudo, and package managers. It never touches the real host.
ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
get="$ROOT_DIR/scripts/get-stepanel.sh"
"$ROOT_DIR/scripts/test-bootstrap-package-managers.sh"

# A failed root-only account bootstrap must not leave its downloaded temporary
# checkout consuming space on the host.
grep -Fq "trap 'rm -rf -- \"\$bootstrap_dir\"' EXIT" "$get"
grep -Fq 'trap - EXIT' "$get"

# A fresh-VPS doctor must run before Git, the application, or a checkout exists,
# emit valid JSON and leave package/build commands untouched.
doctor_stubs="$tmp/doctor-stubs"
mkdir -p "$doctor_stubs"
for tool in git go make; do
  cat > "$doctor_stubs/$tool" <<'STUB'
#!/usr/bin/env bash
printf '%s %s\n' "${0##*/}" "$*" >> "$DOCTOR_MUTATION_LOG"
exit 99
STUB
  chmod 0755 "$doctor_stubs/$tool"
done
doctor_os_release="$tmp/doctor-ubuntu-os-release"
cat >"$doctor_os_release" <<'OS_RELEASE'
ID=ubuntu
VERSION_ID=24.04
PRETTY_NAME="Ubuntu 24.04"
OS_RELEASE
doctor_path_root_absent="$tmp/doctor host absent"
doctor_path_root_present="$tmp/doctor host present"
minimal_doctor_path="$tmp/minimal-doctor-path"
mkdir -p "$doctor_path_root_absent/home" "$doctor_path_root_present/home" \
  "$doctor_path_root_present/var/www" "$minimal_doctor_path"
run_minimal_doctor() {
  local label=$1 path_root=$2 mode=$3 rc=0 output="$tmp/minimal-$1.$3"
  if [[ $mode == json ]]; then
    HOME="$tmp/home" PATH="$minimal_doctor_path" \
      STEPANEL_GET_OS_RELEASE="$doctor_os_release" STEPANEL_GET_SYSTEMD_DIR="$tmp/systemd" \
      STEPANEL_GET_DOCTOR_PATH_ROOT="$path_root" STEPANEL_GET_VIRT=none \
      /bin/bash "$get" --doctor --json >"$output" 2>"$output.err" || rc=$?
    python3 - "$output" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as report_file:
    report = json.load(report_file)
assert report["schema_version"] == 1
assert report["status"] == "UNSUPPORTED", report
assert report["host_readiness"] == "UNSUPPORTED", report
checks = {check["name"]: check for check in report["checks"]}
assert checks["Linux distribution and package manager"]["status"] == "UNSUPPORTED", checks
assert checks["Filesystem for /var/www"]["status"] == "INCOMPLETE", checks
assert checks["User quotas for /var/www"]["status"] == "INCOMPLETE", checks
PY
  else
    HOME="$tmp/home" PATH="$minimal_doctor_path" \
      STEPANEL_GET_OS_RELEASE="$doctor_os_release" STEPANEL_GET_SYSTEMD_DIR="$tmp/systemd" \
      STEPANEL_GET_DOCTOR_PATH_ROOT="$path_root" STEPANEL_GET_VIRT=none \
      /bin/bash "$get" --doctor >"$output" 2>"$output.err" || rc=$?
    grep -Fq 'StePanel bootstrap doctor (read-only)' "$output"
    grep -Fq 'Linux distribution and package manager:' "$output"
    grep -Fq 'Filesystem for /var/www:' "$output"
    grep -Fq 'User quotas for /var/www:' "$output"
    grep -Fq 'This host is unsupported. Nothing was installed or changed.' "$output"
  fi
  [[ $rc == 3 ]] || { echo "$label/$mode returned $rc, expected unsupported (3)" >&2; exit 1; }
  if grep -Fq 'command not found' "$output.err"; then
    echo "$label/$mode leaked a missing-tool failure instead of reporting the doctor result" >&2
    cat "$output.err" >&2
    exit 1
  fi
}
# The PATH contains no external utilities: this covers missing dirname,
# stat, findmnt, package managers, uname, and the complete minimal-shell case.
# Filesystem roots make /var/www absent or present deterministically.
run_minimal_doctor absent "$doctor_path_root_absent" json
run_minimal_doctor absent "$doctor_path_root_absent" text
run_minimal_doctor present "$doctor_path_root_present" json
run_minimal_doctor present "$doctor_path_root_present" text
doctor_rc=0
HOME="$tmp/doctor-home" PATH="$doctor_stubs" DOCTOR_MUTATION_LOG="$tmp/doctor-mutations" \
  STEPANEL_GET_OS_RELEASE="$doctor_os_release" STEPANEL_GET_DOCTOR_PATH_ROOT="$doctor_path_root_absent" \
  /bin/bash "$get" --doctor --json > "$tmp/doctor.json" || doctor_rc=$?
[[ $doctor_rc == 3 ]] || { echo "Ubuntu doctor without apt-get returned $doctor_rc, expected unsupported (3)" >&2; exit 1; }
python3 - "$tmp/doctor.json" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as report_file:
    report = json.load(report_file)
assert report["schema_version"] == 1
assert report["source"] == "get-stepanel-bootstrap-doctor"
assert report["read_only"] is True
assert report["status"] == "UNSUPPORTED", report
assert report["host_readiness"] == "UNSUPPORTED", report
check = next(item for item in report["checks"] if item["name"] == "Linux distribution and package manager")
assert check["status"] == "UNSUPPORTED", check
assert "apt-get" in check["remediation"], check
assert report["checks"] and all({"name", "status", "message", "remediation"} <= check.keys() for check in report["checks"])
PY
[[ ! -e $tmp/doctor-mutations ]] || { echo 'bootstrap doctor attempted installation or compilation' >&2; exit 1; }
doctor_rc=0
HOME="$tmp/doctor-home" PATH="$doctor_stubs" DOCTOR_MUTATION_LOG="$tmp/doctor-mutations" \
  STEPANEL_GET_OS_RELEASE="$doctor_os_release" STEPANEL_GET_DOCTOR_PATH_ROOT="$doctor_path_root_absent" \
  /bin/bash "$get" --doctor > "$tmp/doctor.txt" || doctor_rc=$?
[[ $doctor_rc == 3 ]] || { echo "text Ubuntu doctor without apt-get returned $doctor_rc, expected unsupported (3)" >&2; exit 1; }
grep -Eq '^UNSUPPORTED[[:space:]]+Linux distribution and package manager:' "$tmp/doctor.txt"
grep -Fq 'This host is unsupported. Nothing was installed or changed.' "$tmp/doctor.txt"
grep -Fq 'Restore apt-get (Ubuntu/Debian) or dnf (RHEL family), then rerun the doctor.' "$tmp/doctor.txt"
[[ ! -e $tmp/doctor-mutations ]] || { echo 'text bootstrap doctor attempted installation or compilation' >&2; exit 1; }
doctor_apt_path="$tmp/doctor-ubuntu-apt-only"
mkdir -p "$doctor_apt_path"
cat > "$doctor_apt_path/apt-get" <<'APT_GET'
#!/usr/bin/env bash
printf 'apt-get %s\n' "$*" >> "$DOCTOR_MUTATION_LOG"
exit 99
APT_GET
chmod 0755 "$doctor_apt_path/apt-get"
for output_mode in json text; do
  doctor_rc=0
  if [[ $output_mode == json ]]; then
    HOME="$tmp/doctor-home" PATH="$doctor_apt_path" DOCTOR_MUTATION_LOG="$tmp/doctor-mutations" \
      STEPANEL_GET_OS_RELEASE="$doctor_os_release" STEPANEL_GET_DOCTOR_PATH_ROOT="$doctor_path_root_absent" \
      /bin/bash "$get" --doctor --json > "$tmp/doctor-apt.json" || doctor_rc=$?
    python3 - "$tmp/doctor-apt.json" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as report_file:
    report = json.load(report_file)
check = next(item for item in report["checks"] if item["name"] == "Linux distribution and package manager")
assert check["status"] == "PASS", check
assert not check["remediation"], check
PY
  else
    HOME="$tmp/doctor-home" PATH="$doctor_apt_path" DOCTOR_MUTATION_LOG="$tmp/doctor-mutations" \
      STEPANEL_GET_OS_RELEASE="$doctor_os_release" STEPANEL_GET_DOCTOR_PATH_ROOT="$doctor_path_root_absent" \
      /bin/bash "$get" --doctor > "$tmp/doctor-apt.txt" || doctor_rc=$?
    grep -Eq '^PASS[[:space:]]+Linux distribution and package manager:' "$tmp/doctor-apt.txt"
  fi
  [[ $doctor_rc -le 4 ]] || { echo "Ubuntu doctor with apt-get only returned $doctor_rc" >&2; exit 1; }
  [[ ! -e $tmp/doctor-mutations ]] || { echo 'bootstrap doctor executed a package manager or compiler' >&2; exit 1; }
done
# The bootstrap doctor and guided installer must agree on package-manager
# admission for identical host fixtures. Smoke-test coverage is advisory, not
# a second installer admission rule.
support_lib="$ROOT_DIR/deploy/lib/install-support-tier.sh"
for fixture in 'ubuntu 24.04 PASS' 'debian 12 PASS' 'ubuntu 22.04 UNVALIDATED'; do
  read -r fixture_id fixture_version expected <<<"$fixture"
  release="$tmp/os-release-$fixture_id-$fixture_version"
  printf 'ID=%s\nVERSION_ID=%s\nPRETTY_NAME="%s %s"\n' "$fixture_id" "$fixture_version" "$fixture_id" "$fixture_version" >"$release"
  policy_manager_path="$tmp/support-manager-$fixture_id-$fixture_version"
  mkdir -p "$policy_manager_path"
  if [[ $fixture_id == ubuntu || $fixture_id == debian ]]; then
    ln -s /bin/true "$policy_manager_path/apt-get"
  else
    ln -s /bin/true "$policy_manager_path/dnf"
  fi
  if ! PATH="$policy_manager_path" /bin/bash -c 'source "$1"; install_guided_host_support "$2"' bash "$support_lib" "$release" >"$tmp/admission.out" 2>&1; then
    echo "guided installer rejected package-manager fixture $fixture_id $fixture_version" >&2
    exit 1
  fi
  PATH="$policy_manager_path" STEPANEL_GET_OS_RELEASE="$release" /bin/bash "$get" --doctor --json >"$tmp/policy.json" || [[ $? -le 4 ]]
  # Overall host readiness also inspects the real test runner's filesystems;
  # that may be unsupported even when the supplied OS fixture is admitted.
  # Compare the distribution check itself, which is the policy under test.
  python3 - "$tmp/policy.json" "$expected" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as report_file:
    report = json.load(report_file)
check = next(item for item in report["checks"] if item["name"] == "Linux distribution and package manager")
assert check["status"] == sys.argv[2], (check, sys.argv[2])
if sys.argv[2] == "UNVALIDATED":
    assert report["support_status"] == "UNVALIDATED"
    assert report["status"] != "READY"
PY
done

# Guided and native installers use the same recognized distro family and its
# matching package manager. A random manager must not make an unknown host
# appear installable or rescue a mismatched family.
for fixture in 'ubuntu apt apt' 'debian apt apt' 'rocky dnf dnf' 'ubuntu dnf reject' 'rocky apt reject' 'unknownlinux apt reject'; do
  read -r fixture_id expected_manager result <<<"$fixture"
  release="$tmp/policy-$fixture_id"
  printf 'ID=%s\nVERSION_ID=1\nPRETTY_NAME="%s fixture"\n' "$fixture_id" "$fixture_id" >"$release"
  manager_path="$tmp/managers-$expected_manager"
  mkdir -p "$manager_path"
  case $expected_manager in
    apt) ln -sf /bin/true "$manager_path/apt-get" ;;
    dnf) ln -sf /bin/true "$manager_path/dnf" ;;
  esac
  rc=0
  PATH="$manager_path" /bin/bash -c 'source "$1"; install_guided_host_support "$2"' bash "$support_lib" "$release" >"$tmp/policy.out" 2>&1 || rc=$?
  if [[ $result == reject ]]; then
    [[ $rc != 0 ]] || { echo "guided installer accepted unknown distribution $fixture_id" >&2; exit 1; }
  else
    [[ $rc == 0 ]] || { echo "guided installer rejected supported family $fixture_id" >&2; exit 1; }
  fi
done
reject_mode_pair() {
  local first=$1 second=$2 rc=0
  HOME="$tmp/doctor-home" PATH="$doctor_stubs:$PATH" DOCTOR_MUTATION_LOG="$tmp/doctor-mutations" \
    bash "$get" "$first" "$second" > /dev/null 2>&1 || rc=$?
  [[ $rc == 64 ]] || { echo "$first $second returned status $rc, expected 64" >&2; exit 1; }
}
reject_mode_pair --doctor --preview
reject_mode_pair --preview --doctor
reject_mode_pair --preview --plan-only
reject_mode_pair --plan-only --preview
reject_mode_pair --doctor --plan-only
reject_mode_pair --plan-only --doctor
[[ ! -e $tmp/doctor-mutations ]] || { echo 'invalid mode combination attempted a mutation' >&2; exit 1; }
incomplete_stubs="$tmp/incomplete-doctor-stubs"
mkdir -p "$incomplete_stubs"
for tool in findmnt ss; do
  cat > "$incomplete_stubs/$tool" <<'STUB'
#!/usr/bin/env bash
exit 1
STUB
  chmod 0755 "$incomplete_stubs/$tool"
done
incomplete_rc=0
PATH="$incomplete_stubs:$PATH" STEPANEL_GET_VIRT=none STEPANEL_GET_ROOT="$tmp/empty-root" \
  STEPANEL_GET_SYSTEMD_DIR=/run/systemd/system bash "$get" --doctor --json > "$tmp/incomplete-doctor.json" || incomplete_rc=$?
[[ $incomplete_rc == 2 || $incomplete_rc == 3 ]] || { echo "unconfirmed quota inspection returned doctor status $incomplete_rc" >&2; exit 1; }
python3 - "$tmp/incomplete-doctor.json" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as report_file:
    report = json.load(report_file)
assert report["status"] != "READY"
quota_checks = [check for check in report["checks"] if check["name"].startswith("User quotas for ")]
assert quota_checks and all(check["status"] == "INCOMPLETE" for check in quota_checks)
PY
control_os="$tmp/control-os-release"
printf 'ID="host\013name"\nVERSION_ID="1"\n' > "$control_os"
control_rc=0
PATH="$doctor_stubs:$PATH" STEPANEL_GET_OS_RELEASE="$control_os" bash "$get" --doctor --json > "$tmp/control-doctor.json" || control_rc=$?
[[ $control_rc =~ ^[0-4]$ ]] || { echo "control-character host returned invalid doctor status $control_rc" >&2; exit 1; }
python3 - "$tmp/control-doctor.json" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as report_file:
    report = json.load(report_file)
assert any("host\vname" in check["message"] for check in report["checks"])
PY
if HOME="$tmp/doctor-home" PATH="$doctor_stubs:$PATH" DOCTOR_MUTATION_LOG="$tmp/doctor-mutations" bash "$get" --json > /dev/null 2>&1; then
  echo '--json without --doctor was accepted' >&2
  exit 1
fi
[[ ! -e $tmp/doctor-mutations ]]
plan_rc=0
HOME="$tmp/doctor-home" PATH="$doctor_stubs:$PATH" DOCTOR_MUTATION_LOG="$tmp/doctor-mutations" \
  bash "$get" --plan-only > "$tmp/plan.txt" || plan_rc=$?
[[ $plan_rc =~ ^[0-3]$ ]] || { echo "unexpected plan-only exit: $plan_rc" >&2; exit 1; }
grep -Fq 'StePanel installation plan (read-only' "$tmp/plan.txt"
grep -Fq '07/10  Install and configure services' "$tmp/plan.txt"
grep -Fq '10/10  Test backup recovery' "$tmp/plan.txt"
grep -Fq 'Plan only complete. No files or host settings were changed.' "$tmp/plan.txt"
grep -Fq 'the bootstrap will not grant access to an existing account' "$get"
if grep -Fq "An existing account's password is replaced only if it is locked or empty" "$get"; then
  echo 'bootstrap plan promises to change an existing account password' >&2
  exit 1
fi
if grep -Fq 'if it exists without sudo access, add it to the sudo/wheel group' "$get"; then
  echo 'bootstrap plan promises to grant sudo authorization to an existing account' >&2
  exit 1
fi
[[ ! -e $tmp/doctor-mutations ]] || { echo 'plan-only invoked a package manager or build tool' >&2; exit 1; }
[[ ! -e $tmp/doctor-home/StePanel ]] || { echo 'plan-only created a checkout' >&2; exit 1; }

if (( EUID == 0 )); then
  echo 'skipping get-stepanel test as root: the non-root paths are the ones under test'
  exit 0
fi

# A PATH holding only the tools the script itself needs, so the package
# check sees rclone and friends as missing.
base="$tmp/base"
mkdir -p "$base"
for tool in bash env grep cut tr mktemp rm cat dirname uname id getent printf sed mkdir chmod df awk; do
  resolved=$(command -v "$tool") || continue
  [[ $resolved == /* ]] || continue
  ln -s "$resolved" "$base/$tool"
done

stubs="$tmp/stubs"
mkdir -p "$stubs" "$tmp/tmp" "$tmp/home" "$tmp/cgroup-open"
echo max >"$tmp/cgroup-open/memory.max"
printf '0::/\n' >"$tmp/cgroup-membership"
real_df=$(command -v df)
cat >"$stubs/df" <<'DF'
#!/usr/bin/env bash
if [[ -z ${STEPANEL_GET_DF_FIXTURE:-} ]]; then exec "$STEPANEL_REAL_DF" "$@"; fi
path=${@: -1}
while IFS='|' read -r fixture_path filesystem available device_id; do
  [[ $path == "$fixture_path" || $path == "$fixture_path/"* ]] || continue
  printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\n'
  printf '%s 10000000 100 %s 1%% /fixture\n' "$filesystem" "$available"
  exit 0
done <"$STEPANEL_GET_DF_FIXTURE"
exit 1
DF
chmod 0755 "$stubs/df"
real_stat=$(command -v stat)
cat >"$stubs/stat" <<'STAT'
#!/usr/bin/env bash
if [[ ${1:-} != -L || ${2:-} != -c || ${3:-} != %d || -z ${STEPANEL_GET_DF_FIXTURE:-} ]]; then
  exec "$STEPANEL_REAL_STAT" "$@"
fi
path=${@: -1}
while IFS='|' read -r fixture_path filesystem available device_id; do
  [[ $path == "$fixture_path" || $path == "$fixture_path/"* ]] || continue
  printf '%s\n' "${device_id:-$filesystem}"
  exit 0
done <"$STEPANEL_GET_DF_FIXTURE"
exit 1
STAT
chmod 0755 "$stubs/stat"
printf '%s|%s|%s\n%s|%s|%s\n%s|%s|%s\n' \
  "$tmp/tmp" tmpfs "$((3 * 1024 * 1024))" "$tmp/home" homefs "$((10 * 1024 * 1024))" \
  "$tmp" homefs "$((10 * 1024 * 1024))" >"$tmp/df-default"
export STEPANEL_GET_DF_FIXTURE="$tmp/df-default" STEPANEL_REAL_DF="$real_df" STEPANEL_REAL_STAT="$real_stat" \
  STEPANEL_GET_CGROUP_FILE="$tmp/cgroup-membership" STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-open" \
  STEPANEL_GET_CGROUP_ROOT="$tmp/cgroup-open"
cat > "$stubs/git" <<'GIT'
#!/usr/bin/env bash
printf 'git %s\n' "$*" >> "$GET_TEST_LOG"
if [[ $1 == clone ]]; then
  dir=${!#}
  mkdir -p "$dir/.git" "$dir/scripts"
  printf 'module github.com/cyberducttape/StePanel\n' > "$dir/go.mod"
  printf '#!/usr/bin/env bash\nprintf "install-guided %%s\\n" "$*" >> "$GET_TEST_LOG"\n' > "$dir/scripts/install-guided.sh"
  printf '#!/usr/bin/env bash\nprintf "evaluate-local\\n" >> "$GET_TEST_LOG"\n' > "$dir/scripts/evaluate-local.sh"
  printf '#!/usr/bin/env bash\nprintf "enable-quotas %%s\\n" "$*" >> "$GET_TEST_LOG"\n[[ ${1:-} != --check || ${QUOTAS_READY:-0} == 1 ]]\n' > "$dir/scripts/enable-quotas.sh"
  chmod 0755 "$dir/scripts/install-guided.sh" "$dir/scripts/evaluate-local.sh" "$dir/scripts/enable-quotas.sh"
  exit 0
fi
if [[ $1 == -C && $3 == remote && $4 == get-url ]]; then
  [[ ${WRONG_REMOTE:-0} == 1 ]] && echo https://github.com/other/StePanel.git || echo https://github.com/cyberducttape/StePanel.git
  exit 0
fi
if [[ $1 == -C && $3 == symbolic-ref ]]; then
  [[ ${WRONG_BRANCH:-0} == 1 ]] && echo other || echo main
  exit 0
fi
if [[ $1 == -C && $3 == rev-parse ]]; then
  if [[ ${5:-} == 'HEAD^{commit}' ]]; then
    echo "${STEPANEL_GET_TEST_EDGE_COMMIT:-1111111111111111111111111111111111111111}"
    exit 0
  fi
  echo origin/main
  exit 0
fi
if [[ $1 == -C && $3 == rev-list ]]; then
  [[ ${AHEAD_COMMITS:-0} == 1 ]] && echo '1 0' || echo '0 0'
  exit 0
fi
if [[ $1 == -C && $3 == status ]]; then
  [[ -f $2/DIRTY || ${DIRTY:-0} == 1 ]] && echo '?? unexpected-file'
  exit 0
fi
exit 0
GIT
cat > "$stubs/sudo" <<'SUDO'
#!/usr/bin/env bash
printf 'sudo %s\n' "$*" >> "$GET_TEST_LOG"
exec "$@"
SUDO
for manager in apt-get dnf; do
  cat > "$stubs/$manager" <<MANAGER
#!/usr/bin/env bash
printf '$manager %s\n' "\$*" >> "\$GET_TEST_LOG"
MANAGER
done
chmod 0755 "$stubs"/*
cat > "$stubs/gh" <<'GH'
#!/usr/bin/env bash
[[ $1 == attestation && $2 == verify && $3 == --help ]]
GH
cat >"$stubs/go" <<'GO'
#!/usr/bin/env bash
[[ ${1:-} == env ]] || exit 2
case ${2:-} in
  GOCACHE) printf '%s\n' "${STEPANEL_TEST_GO_CACHE:-$HOME/.cache/go-build}" ;;
  GOPATH) printf '%s\n' "${STEPANEL_TEST_GO_PATH:-$HOME/go}" ;;
  GOMODCACHE) printf '%s\n' "${STEPANEL_TEST_GO_MODCACHE:-$HOME/go/pkg/mod}" ;;
  *) exit 2 ;;
esac
GO
chmod 0755 "$stubs/gh"
chmod 0755 "$stubs/go"

ubuntu="$tmp/os-ubuntu"
printf 'ID=ubuntu\nID_LIKE=debian\nVERSION_ID="24.04"\n' > "$ubuntu"
rocky="$tmp/os-rocky"
printf 'ID="rocky"\nID_LIKE="rhel centos fedora"\nVERSION_ID="9.4"\n' > "$rocky"
arch="$tmp/os-arch"
printf 'ID=arch\n' > "$arch"

# Pin the facts the read-only compatibility check inspects to a supported
# server, so the test does not depend on the machine running it.
mkdir -p "$tmp/systemd" "$tmp/root"
printf 'MemTotal:        2015000 kB\nSwapTotal:        1048576 kB\n' > "$tmp/meminfo"
export STEPANEL_GET_ARCH=x86_64 STEPANEL_GET_SYSTEMD_DIR="$tmp/systemd" STEPANEL_GET_VIRT=none \
  STEPANEL_GET_ROOT="$tmp/root" STEPANEL_GET_MEMINFO="$tmp/meminfo" STEPANEL_GET_FREE_KIB=20000000 \
  STEPANEL_GET_FSTYPE__var_www=ext4 STEPANEL_GET_FSTYPE__home=ext4 STEPANEL_GET_PREBUILT=0 \
  STEPANEL_GET_TEST_EDGE_COMMIT=1111111111111111111111111111111111111111

run_get() {
  local log=$1 os=$2
  shift 2
  : > "$log"
  HOME="$tmp/home" TMPDIR="$tmp/tmp" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_REAL_DF="$real_df" \
    STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-open" STEPANEL_GET_CGROUP_ROOT="$tmp/cgroup-open" STEPANEL_GET_OS_RELEASE="$os" STEPANEL_GET_TTY="$tmp/answers" \
    bash "$get" --edge "$@"
}
run_source_get() {
  local log=$1 os=$2
  shift 2
  : > "$log"
  HOME="$tmp/home" TMPDIR="$tmp/tmp" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_REAL_DF="$real_df" \
    STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-open" STEPANEL_GET_CGROUP_ROOT="$tmp/cgroup-open" STEPANEL_GET_OS_RELEASE="$os" STEPANEL_GET_TTY="$tmp/answers" \
    bash "$get" --source --staging-only "$@"
}
mkdir -p "$tmp/home"
printf 'yes\n' > "$tmp/answers"
log="$tmp/install.log"

# Contradictory cache options are command-line errors at the streamed and
# direct guided entry points. They must be rejected before host preparation,
# prompts, network/package tools, account setup, quota checks, or checkout.
guided="$ROOT_DIR/scripts/install-guided.sh"
for pair in '--caddy-cache --no-caddy-cache' '--no-caddy-cache --caddy-cache'; do
  read -r first second <<<"$pair"
  : >"$log"
  rc=0
  out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" \
    STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" \
    bash "$get" --edge --dry-run "$first" "$second" 2>&1) || rc=$?
  [[ $rc == 64 ]] || { echo "bootstrap $pair returned $rc, expected usage status 64" >&2; exit 1; }
  grep -Fq -- '--caddy-cache and --no-caddy-cache cannot be combined' <<<"$out"
  [[ ! -s $log ]] || { echo "bootstrap $pair reached a host or network operation" >&2; cat "$log" >&2; exit 1; }

  : >"$log"
  rc=0
  out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" \
    bash "$guided" "$first" "$second" 2>&1) || rc=$?
  [[ $rc == 64 ]] || { echo "guided installer $pair returned $rc, expected usage status 64" >&2; exit 1; }
  grep -Fq -- '--caddy-cache and --no-caddy-cache cannot be combined' <<<"$out"
  [[ ! -s $log ]] || { echo "guided installer $pair performed work before rejecting options" >&2; cat "$log" >&2; exit 1; }
done

# Repeating one setting is valid. --help keeps the check side-effect free and
# distinguishes identical options from contradictory options.
for option in --caddy-cache --no-caddy-cache; do
  out=$(HOME="$tmp/home" PATH="$stubs:$base" bash "$get" --edge "$option" "$option" --help 2>&1)
  grep -Fq 'usage: get-stepanel.sh' <<<"$out"
  out=$(HOME="$tmp/home" PATH="$stubs:$base" bash "$guided" "$option" "$option" --help 2>&1)
  grep -Fq 'usage:' <<<"$out"
done

# Stable is the default and must refuse before package, account, or checkout changes.
: > "$log"
if out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" bash "$get" 2>&1); then
  echo 'unsupported stable channel accepted' >&2; exit 1
fi
grep -Fq 'No supported stable release is published' <<<"$out"
[[ ! -s $log ]]
if out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" bash "$get" --stable 2>&1); then
  echo 'explicit unsupported stable channel accepted' >&2; exit 1
fi
[[ ! -s $log ]]

# With a terminal-backed no-argument invocation, show the guided welcome
# menu. Choosing the tested build still routes through the normal host checks
# and explicit bootstrap confirmation, and never enables production mode.
printf '2\nno\n' > "$tmp/menu-answers"
: > "$log"
if out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" \
  STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_MENU=always \
  STEPANEL_GET_TTY="$tmp/menu-answers" bash "$get" 2>&1); then
  echo 'welcome menu continued without bootstrap confirmation' >&2; exit 1
fi
grep -Fq 'Welcome to StePanel' <<<"$out"
grep -Fq 'Check server compatibility (recommended, read-only)' <<<"$out"
grep -Fq 'latest tested build on a disposable staging server' <<<"$out"
grep -Fq 'A versioned Operator Beta release exists, but it is not supported for' <<<"$out"
grep -Fq 'STAGING ONLY selected' <<<"$out"
grep -Fq 'Bootstrap cancelled before package, account, quota, or checkout changes' <<<"$out"
[[ ! -s $log ]]

# Quitting the welcome menu exits cleanly without selecting an install mode.
printf 'q\n' > "$tmp/menu-quit"
: > "$log"
out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" \
  STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_MENU=always \
  STEPANEL_GET_TTY="$tmp/menu-quit" bash "$get" 2>&1)
grep -Fq 'Welcome to StePanel' <<<"$out"
[[ ! -s $log ]]

# Exercise the real controlling-terminal path as curl|bash uses it. The
# operator waits for each prompt, selects staging, then declines its ordinary
# plan prompt. A timeout, signal, or unexpected child exit must fail this test.
out=$(HOME="$tmp/home" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" \
  python3 - "$get" "$stubs:$base" 2>&1 <<'PY'
import errno, os, pty, select, signal, sys, time

script, path = sys.argv[1:]
env = os.environ.copy()
env["PATH"] = path
pid, terminal = pty.fork()
if pid == 0:
    os.execvpe("bash", ["bash", script], env)
output = bytearray()
deadline = time.monotonic() + 15
responses = [(b"Selection [1-4/q]:", b"2\n"),
             (b"Continue with these bootstrap steps", b"no\n")]
def wait_for(needle):
    while needle not in output:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            os.kill(pid, signal.SIGKILL)
            os.waitpid(pid, 0)
            raise SystemExit("welcome menu PTY test timed out waiting for " + repr(needle))
        readable, _, _ = select.select([terminal], [], [], remaining)
        if not readable:
            os.kill(pid, signal.SIGKILL)
            os.waitpid(pid, 0)
            raise SystemExit("welcome menu PTY test timed out waiting for " + repr(needle))
        try:
            chunk = os.read(terminal, 4096)
            if not chunk:
                break
            output.extend(chunk)
        except OSError as error:
            if error.errno == errno.EIO:
                break
            raise
    if needle not in output:
        raise SystemExit("welcome menu exited before prompt " + repr(needle))
for prompt, response in responses:
    wait_for(prompt)
    os.write(terminal, response)
while True:
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        os.kill(pid, signal.SIGKILL)
        os.waitpid(pid, 0)
        raise SystemExit("welcome menu PTY test timed out")
    readable, _, _ = select.select([terminal], [], [], remaining)
    if not readable:
        os.kill(pid, signal.SIGKILL)
        os.waitpid(pid, 0)
        raise SystemExit("welcome menu PTY test timed out")
    try:
        chunk = os.read(terminal, 4096)
        if not chunk:
            break
        output.extend(chunk)
    except OSError as error:
        if error.errno == errno.EIO:
            break
        raise
_, status = os.waitpid(pid, 0)
sys.stdout.buffer.write(output)
exit_code = os.waitstatus_to_exitcode(status)
if exit_code != 1 or b"Bootstrap cancelled before package, account, quota, or checkout changes" not in output:
    raise SystemExit(f"expected explicit bootstrap cancellation (exit 1), got exit {exit_code}")
PY
)
grep -Fq 'Welcome to StePanel' <<<"$out"
grep -Fq 'Bootstrap cancelled before package, account, quota, or checkout changes' <<<"$out"
[[ ! -s $log ]]

# Declining the bootstrap plan makes no package, account, or checkout changes.
printf 'no\n' > "$tmp/decline"
if out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/decline" bash "$get" --edge 2>&1); then
  echo 'declined bootstrap plan continued' >&2; exit 1
fi
! grep -Eq '^(sudo|apt-get|dnf|git clone)' "$log"
grep -Fq 'Bootstrap cancelled before package, account, quota, or checkout changes' <<<"$out"
printf 'yes\n' > "$tmp/answers"

# An unpinned Edge dry-run cannot defer commit resolution and fall back to a
# mutable branch checkout when curl is absent. It fails before showing a
# confirmation prompt, invoking tools, or touching either a fresh or existing
# checkout.
: >"$log"
if out=$(run_get "$log" "$ubuntu" --dry-run 2>&1); then
  echo 'unresolved Edge dry-run was accepted without curl' >&2
  exit 1
fi
grep -Fq 'An Edge dry-run needs curl to resolve the tested commit' <<<"$out"
[[ ! -s $log ]] || { echo 'unresolved Edge dry-run performed bootstrap work' >&2; cat "$log" >&2; exit 1; }
[[ ! -e $tmp/home/StePanel ]] || { echo 'unresolved Edge dry-run created a checkout' >&2; exit 1; }

mkdir -p "$tmp/home/StePanel"
printf 'preserve this checkout\n' >"$tmp/home/StePanel/KEEP"
: >"$log"
if out=$(run_get "$log" "$ubuntu" --dry-run 2>&1); then
  echo 'unresolved Edge dry-run was accepted with an existing checkout' >&2
  exit 1
fi
grep -Fq 'An Edge dry-run needs curl to resolve the tested commit' <<<"$out"
[[ ! -s $log && $(<"$tmp/home/StePanel/KEEP") == 'preserve this checkout' ]] || {
  echo 'unresolved Edge dry-run changed an existing checkout or performed bootstrap work' >&2
  exit 1
}
rm -rf -- "$tmp/home/StePanel"

# A caller with a valid verified pin may dry-run without curl. The exact
# commit, not the mutable branch head, is used by the checkout. Even when the
# publication probe is unavailable, Edge must not apply source-build resource
# requirements to a binary-only installation.
pinned_commit=1111111111111111111111111111111111111111
curl_fixture="$tmp/curl-unavailable"
mkdir -p "$curl_fixture"
cat >"$curl_fixture/curl" <<'CURL'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$CURL_CALL_LOG"
exit 22
CURL
chmod 0755 "$curl_fixture/curl"
printf 'MemTotal:        500000 kB\nSwapTotal:              0 kB\n' >"$tmp/edge-lowmem"
curl_call_log="$tmp/curl-calls"
out=$(env STEPANEL_GET_PREBUILT=0 STEPANEL_GET_PINNED_COMMIT="$pinned_commit" \
  STEPANEL_GET_MEMINFO="$tmp/edge-lowmem" STEPANEL_GET_FREE_KIB=1000000 \
  CURL_CALL_LOG="$curl_call_log" HOME="$tmp/home" PATH="$curl_fixture:$stubs:$base" \
  GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" \
  bash "$get" --edge --dry-run 2>&1)
grep -Fq 'Edge is binary-only; source-build memory and disk requirements do not apply.' <<<"$out"
if grep -Fq 'needs at least 2 GiB of RAM plus swap' <<<"$out" || grep -Fq 'needs about 3 GiB free' <<<"$out"; then
  echo "Edge dry-run applied source-build requirements: $out" >&2
  exit 1
fi
[[ ! -s $curl_call_log ]] || { echo 'a verified pinned Edge dry-run performed an unnecessary availability request' >&2; cat "$curl_call_log" >&2; exit 1; }
if grep -Eq 'apt-get -q (update|install)|dnf -q install' "$log"; then
  echo '--dry-run invoked a package manager' >&2
  exit 1
fi
grep -Fq "git clone --quiet --depth 100 --single-branch --branch main https://github.com/cyberducttape/StePanel.git $tmp/home/StePanel" "$log"
grep -Fq "checkout --quiet --detach $pinned_commit" "$log"
grep -Fxq 'install-guided --dry-run' "$log"
# --dry-run only checks quotas; it never offers to change the host.
grep -Fxq 'enable-quotas --check' "$log"
! grep -Fxq 'enable-quotas ' "$log"
grep -Fq 'Starting the guided installer' <<<"$out"
grep -Fq -- 'System packages and bootstrap sudo account: no changes (--dry-run)' <<<"$out"
grep -Fq 'Ubuntu 24.04' <<<"$out" && { echo 'recommended host was warned about' >&2; exit 1; }

# An attested bootstrap archive may pin its own tested commit instead of
# trusting the mutable latest pointer.
pinned_commit=1111111111111111111111111111111111111111
rm -rf -- "$tmp/home/StePanel"
out=$(env STEPANEL_GET_PREBUILT=1 STEPANEL_GET_PINNED_COMMIT="$pinned_commit" HOME="$tmp/home" PATH="$stubs:$base" \
  GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" \
  bash "$get" --edge --dry-run 2>&1)
grep -Fq "verified bootstrap artifact's pinned commit ${pinned_commit:0:12}" <<<"$out"
grep -Fq "git clone --quiet --depth 100 --single-branch --branch main https://github.com/cyberducttape/StePanel.git $tmp/home/StePanel" "$log"
grep -Fq "checkout --quiet --detach $pinned_commit" "$log"
: > "$log"
if out=$(env STEPANEL_GET_PINNED_COMMIT=not-a-commit HOME="$tmp/home" PATH="$stubs:$base" \
  GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" \
  bash "$get" --edge 2>&1); then
  echo 'malformed pinned bootstrap commit was accepted' >&2
  exit 1
fi
grep -Fq 'must be a full lowercase commit SHA' <<<"$out"
[[ ! -s $log ]] || { echo 'malformed pinned commit changed the host' >&2; exit 1; }
if out=$(env STEPANEL_GET_PINNED_COMMIT="$pinned_commit" HOME="$tmp/home" PATH="$stubs:$base" \
  GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" \
  bash "$get" --stable 2>&1); then
  echo 'pinned commit was accepted outside the Edge channel' >&2
  exit 1
fi
grep -Fq 'accepted only with the --edge install channel' <<<"$out"
[[ ! -s $log ]] || { echo 'pinned non-Edge channel changed the host' >&2; exit 1; }
printf 'yes\n' > "$tmp/answers"

grep -Fq '(( dry_run == 0 )) || fail "--dry-run needs an existing sudo account.' "$get"

# Rerun: a clean checkout is moved to the published tested commit, never to
# whichever newer source commit happens to be at the tip of main.
out=$(run_get "$log" "$ubuntu" 2>&1)
grep -Fq 'sudo env DEBIAN_FRONTEND=noninteractive apt-get -q install -y git curl tar coreutils python3 util-linux iproute2 sudo rclone' "$log"
grep -Fq 'apt-get -o APT::Update::Error-Mode=any -o Acquire::Retries=3 -q update' "$log" || { echo 'bootstrap package setup did not use strict, retried APT metadata updates' >&2; exit 1; }
grep -Fq "git -C $tmp/home/StePanel checkout --quiet --detach 1111111111111111111111111111111111111111" "$log"
! grep -Fq 'git clone' "$log"
grep -Fxq 'install-guided ' "$log"
# Missing quotas are offered before the installer starts.
grep -Fxq 'enable-quotas ' "$log"
[[ $(grep -n 'enable-quotas \|install-guided' "$log" | head -1) == *enable-quotas* ]]
# A staging-only bootstrap must not install rclone just to get through setup.
out=$(run_get "$log" "$ubuntu" --staging-only 2>&1)
! grep -Eq 'apt-get -q install.*rclone|dnf -q install.*rclone' "$log"
grep -Fxq 'install-guided --staging-only' "$log"
grep -Fq 'STAGING ONLY' <<<"$out"
# Ready quotas are left alone.
out=$(QUOTAS_READY=1 run_get "$log" "$ubuntu" 2>&1)
grep -Fxq 'enable-quotas --check' "$log"
! grep -Fxq 'enable-quotas ' "$log"

# Dirty, wrong-origin, and wrong-branch checkouts are refused before pull.
touch "$tmp/home/StePanel/DIRTY"
if out=$(run_get "$log" "$ubuntu" 2>&1); then echo 'dirty checkout accepted' >&2; exit 1; fi
! grep -Fq 'pull' "$log"
grep -Fq 'tracked or untracked changes' <<<"$out"
rm -f "$tmp/home/StePanel/DIRTY"
if out=$(WRONG_REMOTE=1 run_get "$log" "$ubuntu" 2>&1); then echo 'wrong-origin checkout accepted' >&2; exit 1; fi
! grep -Fq 'pull' "$log"
grep -Fq 'different Git repository' <<<"$out"
if out=$(WRONG_BRANCH=1 run_source_get "$log" "$ubuntu" 2>&1); then echo 'wrong-branch checkout accepted' >&2; exit 1; fi
! grep -Fq 'pull' "$log"
grep -Fq 'but this install selected main' <<<"$out"
if out=$(AHEAD_COMMITS=1 run_source_get "$log" "$ubuntu" 2>&1); then echo 'ahead checkout accepted' >&2; exit 1; fi
! grep -Fq 'pull' "$log"
grep -Fq 'local commit(s) not in origin/main' <<<"$out"

# RHEL family uses dnf and is told about the recommended host.
out=$(run_get "$log" "$rocky" --dir "$tmp/rocky-checkout" 2>&1)
grep -Fq 'sudo dnf -q install -y git curl tar coreutils python3 util-linux iproute sudo rclone' "$log"
grep -Fq "$tmp/rocky-checkout" "$log"
grep -Fq 'recommended, best-tested choice is Ubuntu 24.04' <<<"$out"

# Preview: no package installation and the loopback preview launcher.
out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" bash "$get" --preview --dir "$tmp/preview" 2>&1)
grep -Fxq 'evaluate-local' "$log"
! grep -Eq '^(sudo|apt-get|dnf) ' "$log"

# Refusals: unknown distribution, a foreign directory, mixed options, no tty.
if out=$(run_get "$log" "$arch" 2>&1); then echo 'unsupported distribution accepted' >&2; exit 1; fi
grep -Fq 'Unsupported distribution: arch' <<<"$out"
mkdir -p "$tmp/foreign"
if out=$(run_get "$log" "$ubuntu" --dir "$tmp/foreign" 2>&1); then echo 'foreign directory accepted' >&2; exit 1; fi
grep -Fq 'not a supported StePanel Git checkout' <<<"$out"
if out=$(run_get "$log" "$ubuntu" --preview --dry-run 2>&1); then echo 'mixed options accepted' >&2; exit 1; fi
grep -Fq 'cannot be combined' <<<"$out"
if out=$(run_get "$log" "$ubuntu" --bogus 2>&1); then echo 'unknown option accepted' >&2; exit 1; fi
grep -Fq 'usage: get-stepanel.sh' <<<"$out"
if out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" \
  STEPANEL_GET_TTY="$tmp/no-such-tty" bash "$get" --edge 2>&1); then
  echo 'install without a terminal accepted' >&2
  exit 1
fi
grep -Fq 'needs a terminal' <<<"$out"

# The README and installation guide advertise the same command.
command_line='curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash'
grep -Fq "$command_line -s -- --edge --staging-only" "$ROOT_DIR/README.md"
grep -Fq "$command_line -s -- --edge --staging-only" "$ROOT_DIR/docs/INSTALLATION.md"
grep -Fq "$command_line -s -- --edge --staging-only" "$get"

# The compatibility check runs before the first change and refuses servers
# StePanel cannot run on, or that need preparing, without changing anything.
expect_refused() {
  local label=$1 message=$2; shift 2
  local out
  if out=$(env HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_REAL_DF="$real_df" STEPANEL_REAL_STAT="$real_stat" TMPDIR="$tmp/tmp" STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-open" STEPANEL_GET_CGROUP_ROOT="$tmp/cgroup-open" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" "$@" bash "$get" --edge 2>&1 </dev/null); then
    echo "$label: incompatible server accepted" >&2; exit 1
  fi
  grep -Fq -- "$message" <<<"$out" || { echo "$label: missing '$message' in: $out" >&2; exit 1; }
  grep -Fq 'Nothing was changed' <<<"$out" || { echo "$label: did not say nothing changed" >&2; exit 1; }
  if grep -Eq '^(sudo|apt-get|dnf|git clone|enable-quotas|install-guided)' "$log"; then
    echo "$label: changed the host before refusing: $(cat "$log")" >&2; exit 1
  fi
  grep -Fq 'Continue with these bootstrap steps' <<<"$out" && { echo "$label: asked for the bootstrap plan before refusing" >&2; exit 1; }
  : > "$log"
}
expect_source_refused() {
  local label=$1 message=$2; shift 2
  local out
  : > "$log"
  if out=$(env HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_REAL_DF="$real_df" STEPANEL_REAL_STAT="$real_stat" TMPDIR="$tmp/tmp" STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-open" STEPANEL_GET_CGROUP_ROOT="$tmp/cgroup-open" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" "$@" bash "$get" --source --staging-only 2>&1 </dev/null); then
    echo "$label: incompatible source-build server accepted" >&2; exit 1
  fi
  grep -Fq -- "$message" <<<"$out" || { echo "$label: missing '$message' in: $out" >&2; exit 1; }
  grep -Fq 'Nothing was changed' <<<"$out" || { echo "$label: did not say nothing changed" >&2; exit 1; }
  if grep -Eq '^(sudo|apt-get|dnf|git clone|enable-quotas|install-guided)' "$log"; then
    echo "$label: changed the host before refusing: $(cat "$log")" >&2; exit 1
  fi
  grep -Fq 'Continue with these bootstrap steps' <<<"$out" && { echo "$label: asked for the bootstrap plan before refusing" >&2; exit 1; }
  : > "$log"
}
: > "$log"
expect_refused container 'This is a lxc container' STEPANEL_GET_VIRT=lxc
expect_refused arch 'CPU architecture riscv64 is not supported' STEPANEL_GET_ARCH=riscv64
expect_refused systemd 'systemd is not running' STEPANEL_GET_SYSTEMD_DIR="$tmp/no-systemd"
mkdir -p "$tmp/root/usr/local/cpanel"
expect_refused panel 'Another hosting control panel is installed (/usr/local/cpanel)'
rm -rf "$tmp/root/usr/local/cpanel"
expect_refused filesystem '/home is on a btrfs filesystem' STEPANEL_GET_FSTYPE__home=btrfs
printf 'MemTotal:        1000000 kB\nSwapTotal:              0 kB\n' > "$tmp/lowmem"
expect_source_refused memory 'source build needs 2097152 KiB of RAM plus swap' STEPANEL_GET_MEMINFO="$tmp/lowmem"
# Bootstrap and guided build preflight use the same path-specific thresholds.
# A tiny TMPDIR is rejected before package preparation even with a large HOME.
printf '%s|%s|%s\n%s|%s|%s\n' \
  "$tmp/tmp" tmpfs "$((1024 * 1024))" "$tmp/home" homefs "$((10 * 1024 * 1024))" >"$tmp/df-low-tmp"
expect_source_refused temp-space 'temporary build' \
  STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_DF_FIXTURE="$tmp/df-low-tmp" STEPANEL_GET_BUILD_HOME="$tmp/home" \
  STEPANEL_GET_BUILD_DIR="$tmp/home/StePanel" TMPDIR="$tmp/tmp" \
  STEPANEL_REAL_DF="$real_df" STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-open"

mkdir -p "$tmp/go-tmp"
printf '%s|%s|%s\n%s|%s|%s\n%s|%s|%s\n' \
  "$tmp/tmp" tmpfs "$((3 * 1024 * 1024))" \
  "$tmp/go-tmp" gotmpfs "$((1024 * 1024))" \
  "$tmp/home" homefs "$((10 * 1024 * 1024))" >"$tmp/df-gotmp"
expect_source_refused gotmp-space 'temporary Go build files' \
  STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_DF_FIXTURE="$tmp/df-gotmp" STEPANEL_GET_BUILD_HOME="$tmp/home" \
  STEPANEL_GET_BUILD_DIR="$tmp/home/StePanel" TMPDIR="$tmp/tmp" GOTMPDIR="$tmp/go-tmp" \
  STEPANEL_REAL_DF="$real_df" STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-open"

printf '%s|%s|%s\n%s|%s|%s\n%s|%s|%s\n' \
  "$tmp/tmp" tmpfs "$((1024 * 1024))" \
  "$tmp/go-tmp" gotmpfs "$((3 * 1024 * 1024))" \
  "$tmp/home" homefs "$((10 * 1024 * 1024))" >"$tmp/df-tmp-staging"
expect_source_refused tmp-staging-space 'temporary build staging (TMPDIR)' \
  STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_DF_FIXTURE="$tmp/df-tmp-staging" STEPANEL_GET_BUILD_HOME="$tmp/home" \
  STEPANEL_GET_BUILD_DIR="$tmp/home/StePanel" TMPDIR="$tmp/tmp" GOTMPDIR="$tmp/go-tmp" \
  STEPANEL_REAL_DF="$real_df" STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-open"

# Separate mounts are accepted when each has its own required space, even if
# HOME is below the former 3 GiB aggregate threshold.
printf '%s|%s|%s\n%s|%s|%s\n' \
  "$tmp/tmp" tmpfs "$((3 * 1024 * 1024))" "$tmp/home" homefs "$((2600 * 1024))" >"$tmp/df-split"
: >"$log"
if ! split_space_out=$(env STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_DF_FIXTURE="$tmp/df-split" STEPANEL_GET_BUILD_HOME="$tmp/home" \
  STEPANEL_GET_BUILD_DIR="$tmp/home/StePanel" STEPANEL_REAL_DF="$real_df" \
  STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-open" TMPDIR="$tmp/tmp" HOME="$tmp/home" \
  PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" \
  STEPANEL_GET_TTY="$tmp/answers" bash "$get" --source --staging-only 2>&1 </dev/null); then
  echo "source-build host with split sufficient filesystems did not reach setup: $split_space_out" >&2; exit 1
fi
if ! grep -Fq 'Compatible.' <<<"$split_space_out" || grep -Fq 'Prepare this before installing' <<<"$split_space_out"; then
  echo "split source-build filesystems were misclassified: $split_space_out" >&2; exit 1
fi
grep -Fq 'install-guided ' "$log" || { echo 'low-HOME source-build run did not reach the guided installer' >&2; exit 1; }

# An ancestor cgroup cap applies even when the process leaf says unlimited.
mkdir -p "$tmp/cgroup-parent/leaf"
echo max >"$tmp/cgroup-parent/leaf/memory.max"
echo $((1024 * 1024 * 1024)) >"$tmp/cgroup-parent/memory.max"
printf '0::/leaf\n' >"$tmp/cgroup-v2"
expect_source_refused cgroup-ancestor 'source build cgroup memory limit' \
  STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_CGROUP_FILE="$tmp/cgroup-v2" STEPANEL_GET_CGROUP_ROOT="$tmp/cgroup-parent" \
  STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-parent/leaf"

# A root membership path with a trailing slash is the same cgroup mount root.
mkdir -p "$tmp/cgroup-root-empty"
printf '0::/\n' >"$tmp/cgroup-root-membership"
root_cgroup_out=$(env STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_CGROUP_FILE="$tmp/cgroup-root-membership" \
  STEPANEL_GET_CGROUP_ROOT="$tmp/cgroup-root-empty/" \
  STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-root-empty/" \
  STEPANEL_GET_DF_FIXTURE="$tmp/df-default" STEPANEL_GET_BUILD_HOME="$tmp/home" \
  STEPANEL_GET_BUILD_DIR="$tmp/home/StePanel" STEPANEL_REAL_DF="$real_df" \
  STEPANEL_REAL_STAT="$real_stat" HOME="$tmp/home" TMPDIR="$tmp/tmp" \
  PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" \
  STEPANEL_GET_TTY="$tmp/answers" bash "$get" --source --staging-only 2>&1 </dev/null)
grep -Fq 'Compatible.' <<<"$root_cgroup_out" || { echo "root cgroup path with trailing slash was rejected: $root_cgroup_out" >&2; exit 1; }

mkdir -p "$tmp/cgroup-v1-root"
echo 9223372036854771712 >"$tmp/cgroup-v1-root/memory.limit_in_bytes"
printf '5:memory:/\n' >"$tmp/cgroup-v1-root-membership"
v1_root_out=$(env STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_CGROUP_FILE="$tmp/cgroup-v1-root-membership" \
  STEPANEL_GET_CGROUP_V1_ROOT="$tmp/cgroup-v1-root/" \
  STEPANEL_GET_CGROUP_V1_DIR="$tmp/cgroup-v1-root/" \
  STEPANEL_GET_DF_FIXTURE="$tmp/df-default" STEPANEL_GET_BUILD_HOME="$tmp/home" \
  STEPANEL_GET_BUILD_DIR="$tmp/home/StePanel" STEPANEL_REAL_DF="$real_df" \
  STEPANEL_REAL_STAT="$real_stat" HOME="$tmp/home" TMPDIR="$tmp/tmp" \
  PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" \
  STEPANEL_GET_TTY="$tmp/answers" bash "$get" --source --staging-only 2>&1 </dev/null)
grep -Fq 'Compatible.' <<<"$v1_root_out" || { echo "cgroup v1 root path with trailing slash was rejected: $v1_root_out" >&2; exit 1; }

# A missing membership directory is not an unlimited cgroup.
mkdir -p "$tmp/cgroup-missing-root"
printf '0::/missing\n' >"$tmp/cgroup-missing-membership"
expect_source_refused cgroup-missing-directory 'could not inspect cgroup directory' \
  STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_CGROUP_FILE="$tmp/cgroup-missing-membership" \
  STEPANEL_GET_CGROUP_ROOT="$tmp/cgroup-missing-root" \
  STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-missing-root/missing"

# A selected cgroup v1 memory controller with a missing leaf limit is not an
# unlimited host; the bootstrap must report incomplete inspection.
mkdir -p "$tmp/cgroup-v1-parent/leaf"
echo 9223372036854771712 >"$tmp/cgroup-v1-parent/memory.limit_in_bytes"
printf '5:memory:/leaf\n' >"$tmp/cgroup-v1"
expect_source_refused cgroup-v1-inspection 'could not inspect cgroup memory limit' \
  STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_CGROUP_FILE="$tmp/cgroup-v1" STEPANEL_GET_CGROUP_V1_ROOT="$tmp/cgroup-v1-parent" \
  STEPANEL_GET_CGROUP_V1_DIR="$tmp/cgroup-v1-parent/leaf"

mkdir -p "$tmp/cgroup-hybrid-v1/leaf"
echo 9223372036854771712 >"$tmp/cgroup-hybrid-v1/leaf/memory.limit_in_bytes"
echo $((1024 * 1024 * 1024)) >"$tmp/cgroup-hybrid-v1/memory.limit_in_bytes"
printf '0::/leaf\n5:memory:/leaf\n' >"$tmp/cgroup-hybrid"
expect_source_refused cgroup-hybrid-v1 'source build cgroup memory limit' \
  STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_CGROUP_FILE="$tmp/cgroup-hybrid" \
  STEPANEL_GET_CGROUP_V1_ROOT="$tmp/cgroup-hybrid-v1" \
  STEPANEL_GET_CGROUP_V1_DIR="$tmp/cgroup-hybrid-v1/leaf"

expect_source_refused cgroup-membership-unreadable 'could not inspect cgroup membership' \
  STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_CGROUP_FILE="$tmp/missing-cgroup-membership"
: >"$tmp/cgroup-membership-empty"
empty_cgroup_out=$(env STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_CGROUP_FILE="$tmp/cgroup-membership-empty" STEPANEL_GET_DF_FIXTURE="$tmp/df-default" \
  STEPANEL_GET_BUILD_HOME="$tmp/home" STEPANEL_GET_BUILD_DIR="$tmp/home/StePanel" \
  STEPANEL_REAL_DF="$real_df" HOME="$tmp/home" TMPDIR="$tmp/tmp" PATH="$stubs:$base" \
  GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" \
  bash "$get" --source --staging-only 2>&1 </dev/null)
grep -Fq 'Compatible.' <<<"$empty_cgroup_out" || { echo 'readable empty cgroup membership was rejected' >&2; exit 1; }

# A source label shared by bind mounts is split by device identity.
printf '%s|%s|%s|device-tmp\n%s|%s|%s|device-home\n' \
  "$tmp/tmp" common-source "$((3 * 1024 * 1024))" \
  "$tmp/home" common-source "$((3 * 1024 * 1024))" >"$tmp/df-distinct-devices"
split_devices_out=$(env STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_DF_FIXTURE="$tmp/df-distinct-devices" STEPANEL_GET_BUILD_HOME="$tmp/home" \
  STEPANEL_GET_BUILD_DIR="$tmp/home/StePanel" STEPANEL_REAL_DF="$real_df" TMPDIR="$tmp/tmp" \
  HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" \
  STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" \
  bash "$get" --source --staging-only 2>&1 </dev/null) || {
  echo "distinct filesystems with a shared source label were combined: $split_devices_out" >&2; exit 1
}

# Persisted Go cache settings must be inspected even without environment overrides.
mkdir -p "$tmp/persisted-go-build" "$tmp/home/go/pkg/mod"
printf '%s|%s|%s\n%s|%s|%s\n%s|%s|%s\n' \
  "$tmp/tmp" tmpfs "$((3 * 1024 * 1024))" \
  "$tmp/home" homefs "$((10 * 1024 * 1024))" \
  "$tmp/persisted-go-build" cachefs 512 >"$tmp/df-persisted-go"
expect_source_refused persisted-go-cache 'Go build cache' \
  STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_DF_FIXTURE="$tmp/df-persisted-go" STEPANEL_GET_BUILD_HOME="$tmp/home" \
  STEPANEL_GET_BUILD_DIR="$tmp/home/StePanel" STEPANEL_TEST_GO_CACHE="$tmp/persisted-go-build" \
  STEPANEL_TEST_GO_PATH="$tmp/home/go" STEPANEL_TEST_GO_MODCACHE="$tmp/home/go/pkg/mod"

# Requirements that share a filesystem are added before comparing free space.
printf '%s|%s|%s\n%s|%s|%s\n' \
  "$tmp/tmp" shared "$((4 * 1024 * 1024))" "$tmp/home" shared "$((4 * 1024 * 1024))" >"$tmp/df-shared"
expect_source_refused shared-space 'combined build storage on shared' \
  STEPANEL_GET_PREBUILT=0 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
  STEPANEL_GET_DF_FIXTURE="$tmp/df-shared" STEPANEL_GET_BUILD_HOME="$tmp/home" \
  STEPANEL_GET_BUILD_DIR="$tmp/home/StePanel" TMPDIR="$tmp/tmp" \
  STEPANEL_REAL_DF="$real_df" STEPANEL_GET_CGROUP_DIR="$tmp/cgroup-open"

# With this commit's verified binaries published nothing is compiled, so a
# small server is not asked for build memory or build disk space.
small_out=$(env STEPANEL_GET_PREBUILT=1 STEPANEL_GET_MEMINFO="$tmp/lowmem" STEPANEL_GET_FREE_KIB=1000000 HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" bash "$get" --edge 2>&1 </dev/null) || true
grep -Fq 'Edge is binary-only; source-build memory and disk requirements do not apply.' <<<"$small_out" || { echo "small server: pre-built binaries not noted: $small_out" >&2; exit 1; }
if grep -Fq 'needs at least 2 GiB of RAM plus swap' <<<"$small_out" || grep -Fq 'needs about 3 GiB free' <<<"$small_out"; then
  echo "small server: build requirements applied although nothing is compiled: $small_out" >&2; exit 1
fi
: > "$log"
# The real lookup trusts only the official repository.
# shellcheck disable=SC1090
. <(sed -n '/^prebuilt_bundle_published() {/,/^}/p' "$get")
# A release-manifest commit lets the compatibility check find a matching
# archive using HTTPS alone. A fresh minimal VPS need not have Git installed
# before this check (Git is installed in the confirmed bootstrap phase).
mkdir -p "$tmp/https-only"
cat > "$tmp/https-only/curl" <<'CURL'
#!/usr/bin/env bash
exit 0
CURL
chmod 0755 "$tmp/https-only/curl"
if ! STEPANEL_GET_PREBUILT='' PATH="$tmp/https-only:$base" prebuilt_bundle_published \
    https://github.com/cyberducttape/StePanel.git main x86_64 \
    1111111111111111111111111111111111111111; then
  echo 'a tested Edge bundle could not be detected without preinstalled Git' >&2; exit 1
fi
if STEPANEL_GET_PREBUILT='' prebuilt_bundle_published https://github.com/someone/fork.git main x86_64; then
  echo 'a fork was treated as having published binaries' >&2; exit 1
fi
if STEPANEL_GET_PREBUILT='' STEPANEL_BUILD_FROM_SOURCE=1 prebuilt_bundle_published https://github.com/cyberducttape/StePanel.git main x86_64; then
  echo 'STEPANEL_BUILD_FROM_SOURCE=1 still skipped the build checks' >&2; exit 1
fi

# The bootstrap refuses a checkout with untracked files, so everything the
# guided installer builds into the checkout must be ignored, or rerunning the
# advertised command after a failed install would be refused.
guided="$ROOT_DIR/scripts/install-guided.sh"
read -r -a built <<<"$(sed -n 's/^publish_binaries=(\(.*\))$/\1/p' "$guided")"
(( ${#built[@]} >= 3 )) || { echo 'could not read the guided installer binaries' >&2; exit 1; }
built+=(caddy .caddy.ABC123 .stepanel.ABC123 .stepanel-guided.lock .stepanel-guided-publish stepanel-install.env)
for name in "${built[@]}"; do
  git -C "$ROOT_DIR" check-ignore -q --no-index -- "$name" || { echo "guided installer output $name is not ignored by .gitignore" >&2; exit 1; }
done

# An existing sudo-group account is reused only when it can pass sudo: a
# usable password (P on Debian, PS on RHEL) or a passwordless sudo rule.
usable_stubs="$tmp/usable"
mkdir -p "$usable_stubs"
printf '#!/usr/bin/env bash\nprintf "%%s %%s 2026-01-01\\n" "$2" "$PASSWD_STATUS"\n' > "$usable_stubs/passwd"
cat > "$usable_stubs/sudo" <<'SUDO'
#!/usr/bin/env bash
if [[ ${SUDO_RULES:-} == *NOPASSWD* ]]; then
  [[ ${1:-} != -n ]] || printf '0\n'
  exit 0
fi
case ${PASSWD_STATUS:-} in
  P|PS) [[ ${1:-} != -n ]] || printf '0\n'; exit 0 ;;
  *) exit 1 ;;
esac
SUDO
cat > "$usable_stubs/runuser" <<'RUNUSER'
#!/usr/bin/env bash
while (($#)) && [[ $1 != -- ]]; do shift; done
[[ $# -gt 0 ]] && shift
exec "$@"
RUNUSER
chmod 0755 "$usable_stubs"/*
usable_fn=$(sed -n '/^sudo_account_usable() {$/,/^}$/p' "$get")
[[ -n $usable_fn ]] || { echo 'sudo_account_usable not found' >&2; exit 1; }
account_usable() { PATH="$usable_stubs:$PATH" PASSWD_STATUS=$1 SUDO_RULES=${2:-} bash -c "$usable_fn"$'\n''sudo_account_usable operator'; }
account_usable P || { echo 'a Debian account with a password was refused' >&2; exit 1; }
account_usable PS || { echo 'a RHEL account with a password was refused' >&2; exit 1; }
if account_usable L; then echo 'a locked account without passwordless sudo was reused' >&2; exit 1; fi
if account_usable NP '    (ALL) ALL'; then echo 'a passwordless account needing a sudo password was reused' >&2; exit 1; fi
account_usable LK '    (ALL) NOPASSWD: ALL' || { echo 'a passwordless-sudo account was refused' >&2; exit 1; }
# Replacing an existing account's password always needs its own confirmation.
grep -Fq 'Set a new password for $username now? This replaces its current login password. [y/N]: ' "$ROOT_DIR/scripts/bootstrap-root-user.sh"
grep -Fq "[[ \$password_status != P && \$password_status != PS ]]" "$ROOT_DIR/scripts/bootstrap-root-user.sh"

# Root handoff must keep the target user's saved Go environment unless the
# caller explicitly overrides one of those settings for this invocation.
handoff_bin="$tmp/handoff-bin"
mkdir -p "$handoff_bin"
cat >"$handoff_bin/getent" <<'GETENT'
#!/usr/bin/env bash
[[ ${1:-} == passwd && ${2:-} == operator ]] || exit 2
printf 'operator:x:1000:1000::%s/home:/bin/bash\n' "$HANDOFF_ROOT"
GETENT
cat >"$handoff_bin/runuser" <<'RUNUSER'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$HANDOFF_ARGS"
RUNUSER
cat >"$handoff_bin/git" <<'GIT'
#!/usr/bin/env bash
exit 0
GIT
chmod 0755 "$handoff_bin/getent" "$handoff_bin/runuser" "$handoff_bin/git"
sed -n '/^root_handoff() {$/,/^}$/p' "$get" >"$tmp/root-handoff-function.sh"
cat >>"$tmp/root-handoff-function.sh" <<'HANDOFF'
step() { :; }
note() { :; }
fail() { echo "$*" >&2; return 1; }
show_bootstrap_plan() { :; }
confirm_bootstrap_plan() { :; }
sudo_account_usable() { return 0; }
need_commands() { :; }
canonical_repo_url() { :; }
verify_checkout_identity() { :; }
checkout_edge_revision() { :; }
fetch_checkout() { :; }
offer_quotas() { :; }
tty=/dev/null
root_handoff apt https://github.com/cyberducttape/StePanel main operator "$HANDOFF_ROOT/home/StePanel" 1 source '' --dry-run
HANDOFF
handoff_root="$tmp/handoff-home"
mkdir -p "$handoff_root/home"
env -u GOCACHE -u GOPATH -u GOMODCACHE HOME="$handoff_root/home" HANDOFF_ROOT="$handoff_root" \
  HANDOFF_ARGS="$tmp/handoff-default.args" PATH="$handoff_bin:$base" \
  bash "$tmp/root-handoff-function.sh"
if grep -Eq '^(GOCACHE|GOPATH|GOMODCACHE)=' "$tmp/handoff-default.args"; then
  echo 'root handoff overrode the target account Go environment with defaults' >&2
  exit 1
fi
grep -Fxq 'GOTOOLCHAIN=local' "$tmp/handoff-default.args" || {
  echo 'root handoff did not disable toolchain auto-download before the preflight' >&2; exit 1;
}
env -u GOCACHE -u GOMODCACHE GOPATH=/mnt/go-data HOME="$handoff_root/home" \
  HANDOFF_ROOT="$handoff_root" HANDOFF_ARGS="$tmp/handoff-explicit.args" PATH="$handoff_bin:$base" \
  bash "$tmp/root-handoff-function.sh"
grep -Fxq 'GOPATH=/mnt/go-data' "$tmp/handoff-explicit.args" || {
  echo 'root handoff dropped an explicit GOPATH override' >&2; exit 1;
}

echo 'one-command bootstrap contract passed'
