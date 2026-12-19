#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# install.sh sources the quota-state helpers too (stepanel_existing_path);
# the stubs below replace only the enforcement probe.
# shellcheck source=../deploy/integrations/stepanel-quota-state.sh
. "$ROOT_DIR/deploy/integrations/stepanel-quota-state.sh"
# shellcheck source=../deploy/lib/install-quota-preflight.sh
. "$ROOT_DIR/deploy/lib/install-quota-preflight.sh"
quota_check_line=$(grep -n 'install_preflight_user_quotas /var/www /home' "$ROOT_DIR/install.sh" | sed -n '1p' | cut -d: -f1)
guided_setup_line=$(grep -n 'stepanel" setup --output' "$ROOT_DIR/install.sh" | head -n1 | cut -d: -f1)
package_mutation_line=$(grep -n 'install_apt_packages php php-cli php-fpm' "$ROOT_DIR/install.sh" | cut -d: -f1)
(( quota_check_line < guided_setup_line && quota_check_line < package_mutation_line ))
web_root=/tmp/stepanel-test-web
test_home_mount=/tmp/stepanel-test-home
quota_failure=
findmnt() { printf '%s\n' "$test_home_mount"; }
stepanel_user_quota_active() {
  if [[ $quota_failure == tools ]]; then
    printf 'quotaon is required to inspect ext4 user quotas' >&2
    return 1
  fi
  if [[ -n $quota_failure && $1 == "$quota_failure" ]]; then
    printf 'user quotas are not enabled on mount %s' "$1" >&2
    return 1
  fi
}

result=$(install_preflight_user_quotas "$web_root" /home)
[[ $result == "user quotas are active on $web_root and $test_home_mount" ]]

quota_failure=$web_root
if message=$(install_preflight_user_quotas "$web_root" /home 2>&1); then
  echo 'missing web-root quota was accepted' >&2
  exit 1
fi
grep -Fq "$web_root" <<<"$message"
grep -Fq 'Enable and verify user quotas on this filesystem' <<<"$message"
grep -Fq 'docs/INSTALLATION.md#prepare-filesystem-quotas' <<<"$message"

quota_failure=$test_home_mount
if message=$(install_preflight_user_quotas "$web_root" /home 2>&1); then
  echo 'missing home quota was accepted' >&2
  exit 1
fi
grep -Fq "$test_home_mount" <<<"$message"
grep -Fq 'Enable and verify user quotas on this filesystem' <<<"$message"
grep -Fq 'docs/INSTALLATION.md#prepare-filesystem-quotas' <<<"$message"

quota_failure=tools
message=$(install_preflight_user_quotas "$web_root" /home)
grep -Fq 'Enforcement will be checked again before setup continues' <<<"$message"
grep -Fq 'at least one quota check is deferred' <<<"$message"
report=$(install_print_quota_preflight "$message")
grep -Fq 'HOST REQUIREMENT (VERIFICATION DEFERRED):' <<<"$report"
quota_report_count=$(grep -Fc 'install_print_quota_preflight "$quota_preflight"' "$ROOT_DIR/install.sh")
[[ $quota_report_count == 2 ]]
quota_check_line=$(grep -n 'install_preflight_user_quotas /var/www /home' "$ROOT_DIR/install.sh" | sed -n '1p' | cut -d: -f1)
guided_setup_line=$(grep -n 'stepanel" setup --output' "$ROOT_DIR/install.sh" | head -n1 | cut -d: -f1)
(( quota_check_line < guided_setup_line ))
if quota_report=$(install_print_quota_preflight 'user quotas are active'); then
  [[ $quota_report == 'HOST REQUIREMENT: user quotas are active' ]]
else
  echo 'active quota check did not report a normal host requirement' >&2
  exit 1
fi

echo 'installer quota preflight contract passed'
