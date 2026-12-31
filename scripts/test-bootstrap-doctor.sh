#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
"$root/scripts/test-bootstrap-package-managers.sh"
stubs="$tmp/stubs"
doctor_path_root="$tmp/doctor host"
mkdir -p "$stubs" "$doctor_path_root" "$tmp/systemd"
for tool in apt-get dnf git go make; do
  cat > "$stubs/$tool" <<'STUB'
#!/usr/bin/env bash
printf '%s %s\n' "${0##*/}" "$*" >> "$DOCTOR_MUTATION_LOG"
exit 99
STUB
  chmod 0755 "$stubs/$tool"
done

# Both modes are usable from the streamed bootstrap before a checkout exists.
doctor_rc=0
HOME="$tmp/home" PATH="$stubs" DOCTOR_MUTATION_LOG="$tmp/mutations" \
  STEPANEL_GET_ARCH=$'odd"\\arch\nline' STEPANEL_GET_DOCTOR_PATH_ROOT="$doctor_path_root" \
  STEPANEL_GET_SYSTEMD_DIR="$tmp/systemd" STEPANEL_GET_VIRT=none \
  /bin/bash "$root/scripts/get-stepanel.sh" --doctor --json > "$tmp/report.json" || doctor_rc=$?
[[ $doctor_rc =~ ^[0-4]$ ]] || { echo "unexpected doctor exit: $doctor_rc" >&2; exit 1; }
python3 - "$tmp/report.json" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as report_file:
    report = json.load(report_file)
assert report["schema_version"] == 1
assert report["source"] == "get-stepanel-bootstrap-doctor"
assert report["read_only"] is True
assert report["status"] in {"READY", "NEEDS_ATTENTION", "INCOMPLETE", "UNSUPPORTED", "UNVALIDATED"}
assert report["host_readiness"] in {"READY", "NEEDS_ATTENTION", "INCOMPLETE", "UNSUPPORTED"}
assert report["support_status"] in {"BASELINE", "UNVALIDATED"}
assert report["checks"]
assert all({"name", "status", "message", "remediation"} <= check.keys() for check in report["checks"])
assert any('odd"\\arch\nline' in check["message"] for check in report["checks"])
PY
[[ ! -e $tmp/mutations ]] || { echo 'doctor invoked a package manager, Git, or compiler' >&2; exit 1; }

doctor_rc=0
HOME="$tmp/home" PATH="$stubs" DOCTOR_MUTATION_LOG="$tmp/mutations" \
  STEPANEL_GET_DOCTOR_PATH_ROOT="$doctor_path_root" STEPANEL_GET_SYSTEMD_DIR="$tmp/systemd" STEPANEL_GET_VIRT=none \
  /bin/bash "$root/scripts/get-stepanel.sh" --doctor > "$tmp/report.txt" || doctor_rc=$?
[[ $doctor_rc =~ ^[0-4]$ ]]
grep -Fq 'StePanel bootstrap doctor (read-only)' "$tmp/report.txt"
grep -Fq 'Nothing was installed or changed' "$tmp/report.txt" || grep -Fq 'Installation will recheck requirements' "$tmp/report.txt"
[[ ! -e $tmp/mutations ]]

if HOME="$tmp/home" PATH="$stubs" DOCTOR_MUTATION_LOG="$tmp/mutations" \
  STEPANEL_GET_DOCTOR_PATH_ROOT="$doctor_path_root" STEPANEL_GET_SYSTEMD_DIR="$tmp/systemd" STEPANEL_GET_VIRT=none \
  /bin/bash "$root/scripts/get-stepanel.sh" --json > /dev/null 2>&1; then
  echo '--json without --doctor was accepted' >&2
  exit 1
fi
[[ ! -e $tmp/mutations ]]
echo 'bootstrap doctor JSON and read-only contract passed'
