#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
doctor=$root/scripts/get-stepanel.sh
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT

# The fixture PATH contains only commands the doctor is expected to inspect.
# In particular, host apt-get/dnf binaries cannot leak into a case that omits
# them. Package managers, Git, curl, sudo, and compiler tools fail and record
# any attempt to execute them.
bin=$tmp/bin
mkdir -p "$bin" "$tmp/systemd" "$tmp/host" "$tmp/home"
write_stub() {
  local name=$1 body=$2
  printf '#!/bin/bash\n%s\n' "$body" >"$bin/$name"
  chmod 0755 "$bin/$name"
}
for tool in git curl tar sha256sum python3 flock sudo; do
  write_stub "$tool" 'printf "%s %s\\n" "${0##*/}" "$*" >>"$DOCTOR_FORBIDDEN_CALLS"; exit 97'
done
write_stub uname 'case ${1:-} in -s) echo Linux ;; -m) echo x86_64 ;; *) exit 2 ;; esac'
write_stub stat '[[ $1 == -f && $2 == -c && $3 == %T ]] || exit 2; echo ext4'
write_stub findmnt 'printf "%s\\n" "${@: -1}" >>"$DOCTOR_FINDMNT_PATHS"; case ${2:-} in TARGET) echo / ;; OPTIONS) echo rw,usrquota ;; SOURCE) echo /dev/fixture ;; FSTYPE) echo "${DOCTOR_FIXTURE_FS:-ext4}" ;; *) exit 2 ;; esac'
write_stub quotaon 'source=${@: -1}; case ${DOCTOR_QUOTA_MODE:-on} in fail) echo "quotaon: permission denied" >&2; exit 1 ;; off) printf "user quota on %s (%s) is off\\n" "$source" "$source" ;; unknown) printf "localized quota status\\n" ;; on|on-fail) printf "user quota on %s (%s) is on\\n" "$source" "$source"; exit 1 ;; *) printf "user quota on %s (%s) is on\\n" "$source" "$source" ;; esac'
write_stub xfs_quota 'case ${DOCTOR_QUOTA_MODE:-on} in fail) echo "xfs_quota: permission denied" >&2; exit 1 ;; off) printf "User quota state on %s (/dev/fixture)\\nAccounting: ON\\nEnforcement: OFF\\n" "${@: -1}" ;; unknown) printf "localized quota status\\n" ;; *) printf "User quota state on %s (/dev/fixture)\\nAccounting: ON\\nEnforcement: ON\\n" "${@: -1}" ;; esac'
write_stub df 'printf "Filesystem 1024-blocks Used Available Capacity Mounted on\\n/dev/fixture 20000000 100 19999900 1%% /\\n"'
write_stub ss 'exit 0'
write_stub apt-get 'printf "apt-get\\n" >>"$DOCTOR_FORBIDDEN_CALLS"; exit 97'
write_stub dnf 'printf "dnf\\n" >>"$DOCTOR_FORBIDDEN_CALLS"; exit 97'
# The quota probe and df pipeline need awk. Filesystem path traversal must not
# depend on dirname being present in the hermetic doctor PATH.
for tool in awk; do
  source=$(command -v "$tool")
  ln -s "$source" "$bin/$tool"
done

cat >"$tmp/meminfo" <<'MEMINFO'
MemTotal:        4194304 kB
SwapTotal:             0 kB
MEMINFO

run_case() {
  local id=$1 version=$2 manager=$3 expected_check=$4 expected_overall=$5 expected_rc=$6 mode=$7
  local quota_mode=${8:-on} expected_quota=${9:-PASS} filesystem=${10:-ext4}
  local webroot_state=${11:-absent}
  local case_dir="$tmp/$id-$version-$manager-$mode-$quota_mode-$filesystem-$webroot_state" casebin="$tmp/bin-$id-$version-$manager-$mode-$quota_mode-$filesystem-$webroot_state" release="$tmp/os-$id-$version"
  local path_root="$case_dir/host root"
  local rc=0 before after output="$tmp/report-$id-$version-$manager-$mode-$quota_mode-$filesystem"
  mkdir -p "$case_dir" "$casebin" "$path_root/home"
  if [[ $webroot_state == present ]]; then mkdir -p "$path_root/var/www"; fi
  printf 'ID=%s\nVERSION_ID=%s\nPRETTY_NAME="%s %s"\n' "$id" "$version" "$id" "$version" >"$release"

  # Copy the read-only probe and required-command fixtures. Add exactly one
  # package manager when requested; the unrelated manager and the host PATH
  # are unavailable to the doctor process.
  for tool in awk curl df findmnt flock git python3 quotaon rclone sha256sum ss stat sudo tar uname xfs_quota; do
    [[ -x $bin/$tool ]] && ln -s "$bin/$tool" "$casebin/$tool"
  done
  case $manager in
    apt) ln -s "$bin/apt-get" "$casebin/apt-get" ;;
    dnf) ln -s "$bin/dnf" "$casebin/dnf" ;;
  esac

  before=$(find "$tmp/host" "$tmp/home" "$path_root" -printf '%P %y %s\\n' | LC_ALL=C sort)
  if [[ $mode == json ]]; then
    rc=0
    env HOME="$tmp/home" PATH="$casebin" DOCTOR_FORBIDDEN_CALLS="$tmp/forbidden" DOCTOR_FINDMNT_PATHS="$case_dir/findmnt-paths" DOCTOR_QUOTA_MODE="$quota_mode" \
      DOCTOR_FIXTURE_FS="$filesystem" STEPANEL_GET_OS_RELEASE="$release" \
      STEPANEL_GET_SYSTEMD_DIR="$tmp/systemd" STEPANEL_GET_ROOT="$tmp/host" \
      STEPANEL_GET_DOCTOR_PATH_ROOT="$path_root" \
      STEPANEL_GET_VIRT=none STEPANEL_GET_ARCH=x86_64 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
      /bin/bash "$doctor" --doctor --json >"$output" || rc=$?
    python3 - "$output" "$id" "$version" "$expected_check" "$expected_overall" "$expected_rc" "$expected_quota" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as handle:
    report = json.load(handle)
checks = [check for check in report["checks"] if check["name"] == "Linux distribution and package manager"]
assert len(checks) == 1, checks
check = checks[0]
assert check["status"] == sys.argv[4], (check, sys.argv[4])
assert report["status"] == sys.argv[5], (report["status"], sys.argv[5])
assert report["host_readiness"] == ("READY" if sys.argv[5] == "UNVALIDATED" else sys.argv[5]), report
if sys.argv[1].find("debian") >= 0:
    assert report["support_status"] == "UNVALIDATED", report
if sys.argv[4] == "UNSUPPORTED":
    assert check["remediation"], check
if sys.argv[2] == "unknownlinux":
    assert "--preview" in check["remediation"] and "manual source-install" not in check["remediation"], check
assert int(sys.argv[6]) == {"READY": 0, "NEEDS_ATTENTION": 1, "INCOMPLETE": 2, "UNSUPPORTED": 3, "UNVALIDATED": 4}[report["status"]]
quota = next(item for item in report["checks"] if item["name"] == "User quotas for /var/www")
assert quota["status"] == sys.argv[7], (quota, sys.argv[7])
PY
  else
    env HOME="$tmp/home" PATH="$casebin" DOCTOR_FORBIDDEN_CALLS="$tmp/forbidden" DOCTOR_FINDMNT_PATHS="$case_dir/findmnt-paths" DOCTOR_QUOTA_MODE="$quota_mode" \
      DOCTOR_FIXTURE_FS="$filesystem" STEPANEL_GET_OS_RELEASE="$release" \
      STEPANEL_GET_SYSTEMD_DIR="$tmp/systemd" STEPANEL_GET_ROOT="$tmp/host" \
      STEPANEL_GET_DOCTOR_PATH_ROOT="$path_root" \
      STEPANEL_GET_VIRT=none STEPANEL_GET_ARCH=x86_64 STEPANEL_GET_MEMINFO="$tmp/meminfo" \
      /bin/bash "$doctor" --doctor >"$output" || rc=$?
    grep -Eq "^${expected_check}[[:space:]]+Linux distribution and package manager:" "$output"
    grep -Eq "^${expected_quota}[[:space:]]+User quotas for /var/www:" "$output"
    grep -Fq 'StePanel bootstrap doctor (read-only)' "$output"
    case $expected_overall in
      READY) grep -Fq 'Host checks passed.' "$output" ;;
      UNVALIDATED) grep -Fq 'Host prerequisites pass, but this distribution is unvalidated.' "$output" ;;
      UNSUPPORTED) grep -Fq 'This host is unsupported. Nothing was installed or changed.' "$output" ;;
    esac
    [[ $rc == "$expected_rc" ]] || { echo "$id $version $manager/$mode returned $rc, expected $expected_rc" >&2; exit 1; }
  fi
  [[ $rc == "$expected_rc" ]] || { echo "$id $version $manager/$mode returned $rc, expected $expected_rc" >&2; exit 1; }
  after=$(find "$tmp/host" "$tmp/home" "$path_root" -printf '%P %y %s\\n' | LC_ALL=C sort)
  [[ $before == "$after" ]] || { echo "$id $version $manager/$mode modified the host fixture" >&2; exit 1; }
  [[ ! -s $tmp/forbidden ]] || { echo "$id $version $manager/$mode executed a package manager or network tool" >&2; cat "$tmp/forbidden" >&2; exit 1; }
  if [[ $webroot_state == present ]]; then
    grep -Fxq "$path_root/var/www" "$case_dir/findmnt-paths" || { echo "$id $version $manager/$mode did not inspect the present /var/www fixture" >&2; exit 1; }
  else
    grep -Fxq "$path_root" "$case_dir/findmnt-paths" || { echo "$id $version $manager/$mode did not walk absent /var/www to its existing parent" >&2; exit 1; }
    if grep -Fxq "$path_root/var/www" "$case_dir/findmnt-paths"; then
      echo "$id $version $manager/$mode inspected absent /var/www instead of its existing parent" >&2
      exit 1
    fi
  fi

}

# Each row runs in JSON and human mode with a hermetic PATH. Ubuntu/Debian
# never see dnf; EL never sees apt-get; unrelated managers cannot rescue a host.
for mode in json text; do
  run_case ubuntu 24.04 apt PASS READY 0 "$mode"
  run_case ubuntu 24.04 dnf UNSUPPORTED UNSUPPORTED 3 "$mode"
  run_case ubuntu 24.04 none UNSUPPORTED UNSUPPORTED 3 "$mode"
  run_case debian 12 apt PASS UNVALIDATED 4 "$mode"
  run_case ubuntu 22.04 apt UNVALIDATED UNVALIDATED 4 "$mode"
  run_case almalinux 9 dnf PASS READY 0 "$mode"
  run_case rocky 9 dnf PASS READY 0 "$mode"
  run_case rocky 9 apt UNSUPPORTED UNSUPPORTED 3 "$mode"
  run_case unknownlinux 1 none UNSUPPORTED UNSUPPORTED 3 "$mode"
  run_case unknownlinux 1 apt UNSUPPORTED UNSUPPORTED 3 "$mode"
  run_case ubuntu 24.04 apt PASS INCOMPLETE 2 "$mode" fail INCOMPLETE ext4
  run_case ubuntu 24.04 apt PASS NEEDS_ATTENTION 1 "$mode" off ACTION_REQUIRED ext4
  run_case ubuntu 24.04 apt PASS INCOMPLETE 2 "$mode" unknown INCOMPLETE ext4
  run_case ubuntu 24.04 apt PASS READY 0 "$mode" on-fail PASS ext4
  run_case almalinux 9 dnf PASS INCOMPLETE 2 "$mode" fail INCOMPLETE xfs
  run_case almalinux 9 dnf PASS NEEDS_ATTENTION 1 "$mode" off ACTION_REQUIRED xfs
  run_case almalinux 9 dnf PASS INCOMPLETE 2 "$mode" unknown INCOMPLETE xfs
  if [[ $mode == json ]]; then
    run_case ubuntu 24.04 apt PASS READY 0 "$mode" on PASS ext4 present
  fi
done
echo 'bootstrap package-manager distribution contract passed'
