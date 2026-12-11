#!/usr/bin/env bash
set -Eeuo pipefail

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lab/test-credentials.sh
. "$repo_root/deploy/lab/test-credentials.sh"

unset STEPANEL_ADMIN_PASSWORD STEPANEL_ADMIN_TOTP_SECRET
lab_ensure_admin_test_credentials
first_password=$STEPANEL_ADMIN_PASSWORD
first_totp=$STEPANEL_ADMIN_TOTP_SECRET
[[ $first_password =~ ^[A-Za-z0-9_-]{40,}$ ]] || { echo 'generated lab password is not a safe high-entropy token' >&2; exit 1; }
[[ $first_totp =~ ^[A-Z2-7]{32}$ ]] || { echo 'generated lab TOTP seed is not 160-bit unpadded base32' >&2; exit 1; }

unset STEPANEL_ADMIN_PASSWORD STEPANEL_ADMIN_TOTP_SECRET
lab_ensure_admin_test_credentials
[[ $first_password != "$STEPANEL_ADMIN_PASSWORD" ]] || { echo 'lab password generation repeated a value' >&2; exit 1; }
[[ $first_totp != "$STEPANEL_ADMIN_TOTP_SECRET" ]] || { echo 'lab TOTP generation repeated a value' >&2; exit 1; }

STEPANEL_ADMIN_PASSWORD=provided-lab-password
STEPANEL_ADMIN_TOTP_SECRET=$first_totp
lab_ensure_admin_test_credentials
[[ $STEPANEL_ADMIN_PASSWORD == provided-lab-password ]] || { echo 'helper replaced an explicit lab password' >&2; exit 1; }
[[ $STEPANEL_ADMIN_TOTP_SECRET == "$first_totp" ]] || { echo 'helper replaced an explicit lab TOTP seed' >&2; exit 1; }

# Separate processes targeting one host share an identity through a private
# credentials file; it is never sourced, and only a private file is trusted.
shared_dir=$(mktemp -d)
trap 'rm -rf -- "$shared_dir"' EXIT
shared_file="$shared_dir/admin-credentials"
first_process=$(unset STEPANEL_ADMIN_PASSWORD STEPANEL_ADMIN_TOTP_SECRET
  STEPANEL_LAB_CREDENTIALS_FILE=$shared_file lab_ensure_admin_test_credentials
  printf '%s %s' "$STEPANEL_ADMIN_PASSWORD" "$STEPANEL_ADMIN_TOTP_SECRET")
second_process=$(unset STEPANEL_ADMIN_PASSWORD STEPANEL_ADMIN_TOTP_SECRET
  STEPANEL_LAB_CREDENTIALS_FILE=$shared_file lab_ensure_admin_test_credentials
  printf '%s %s' "$STEPANEL_ADMIN_PASSWORD" "$STEPANEL_ADMIN_TOTP_SECRET")
[[ -n $first_process && $first_process == "$second_process" ]] || { echo 'separate lab processes did not share one identity' >&2; exit 1; }
[[ $(stat -c '%a' -- "$shared_file") == 600 ]] || { echo 'lab credentials file is not mode 0600' >&2; exit 1; }
[[ -z $(find "$shared_dir" -name '.stepanel-lab-credentials.*') ]] || { echo 'lab credentials left a temporary file' >&2; exit 1; }
chmod 0644 "$shared_file"
if (unset STEPANEL_ADMIN_PASSWORD STEPANEL_ADMIN_TOTP_SECRET
    STEPANEL_LAB_CREDENTIALS_FILE=$shared_file lab_ensure_admin_test_credentials) 2>/dev/null; then
  echo 'helper trusted a group- or world-readable credentials file' >&2; exit 1
fi
chmod 0600 "$shared_file"
printf 'touch %s/sourced\n' "$shared_dir" >> "$shared_file"
if (unset STEPANEL_ADMIN_PASSWORD STEPANEL_ADMIN_TOTP_SECRET
    STEPANEL_LAB_CREDENTIALS_FILE=$shared_file lab_ensure_admin_test_credentials) 2>/dev/null; then
  echo 'helper accepted an unexpected credentials entry' >&2; exit 1
fi
[[ ! -e $shared_dir/sourced ]] || { echo 'helper executed the credentials file' >&2; exit 1; }

python3 - "$repo_root" <<'PY'
from pathlib import Path
import sys

root = Path(sys.argv[1])
markers = (
    "JBSWY3DPEHPK3PXP" + "JBSWY3DPEHPK3PXP",
    "ci-install-only" + "-password",
    "ci-upgrade-only" + "-password",
    "E2E-UI-Password" + "-123!",
    "E2E-Test-Password" + "-123!",
    "E2E-Load-Password" + "-123!",
)
scan_roots = (root / ".github/workflows", root / "deploy/lab", root / "scripts")
offenders = []
for scan_root in scan_roots:
    for path in scan_root.rglob("*"):
        if path.is_file() and path.suffix in {".sh", ".py", ".js", ".yml"}:
            text = path.read_text(errors="replace")
            if any(marker in text for marker in markers):
                offenders.append(str(path.relative_to(root)))
if offenders:
    raise SystemExit("static lab administrator credentials found: " + ", ".join(offenders))
PY

echo 'lab credentials are unique per run, shared per host file, and explicit values are preserved'
