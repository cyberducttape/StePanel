#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
fail() { echo "PHP-FPM idle timeout contract: $*" >&2; exit 1; }

pool_template="$root/deploy/integrations/stepanel-sitectl"
admin_template="$root/install.sh"
smoke="$root/deploy/lab/install-smoke.sh"

[[ $(grep -Fxc 'pm.process_idle_timeout = 60s' "$pool_template") == 1 ]] ||
  fail 'site and dedicated-site pools do not set exactly one 60-second idle timeout'
[[ $(grep -Fxc 'pm.process_idle_timeout = 60s' "$admin_template") == 1 ]] ||
  fail 'database-admin pool does not set exactly one 60-second idle timeout'
! grep -Fq 'pm.process_idle_timeout = 10s' "$pool_template" "$admin_template" ||
  fail 'a managed pool template retains the old 10-second idle timeout'
grep -Fq "grep -Fxq 'pm.process_idle_timeout = 60s' \"\$pool\"" "$smoke" ||
  fail 'installed-host smoke does not verify the generated pool value'

echo 'PHP-FPM managed pools use the tested 60-second idle timeout'
