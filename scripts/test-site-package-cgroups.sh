#!/usr/bin/env bash
set -Eeuo pipefail

helper=deploy/integrations/stepanel-appctl
smoke=deploy/lab/site-package-cgroup-smoke.sh
require() {
  local expected=$1
  if ! grep -Fq -- "$expected" "$helper"; then
    echo "site package command isolation contract is missing: $expected" >&2
    exit 1
  fi
}

# A detached child remains inside this transient unit's cgroup. The site slice
# carries configured CPU/memory ceilings; this unit adds task and time bounds
# and only exposes the site's public/private writable trees.
require 'systemd-run --quiet --wait --collect --service-type=exec'
require '--property=KillMode=control-group --property=TasksMax=256'
require '--property=RuntimeMaxSec=15min --property=TimeoutStopSec=10s'
require '--property="Slice=$site_slice"'
require '--property="ReadWritePaths=$public_root $site_private"'
# Package commands run site code: they get the tenant sandbox and egress
# policy, and transient units need localhost spelled as loopback ranges.
require '"${sandbox_properties[@]}" -- "$@"'
require 'line=${line// localhost / 127.0.0.0/8 ::1/128 }'
require '--property="SupplementaryGroups=$supplementary_groups"'
require "trap 'stop_package_unit_on_signal 143' TERM"
require 'exit "$1"'
require 'systemctl stop "$active_package_unit"'

# The administrator incident probe must report the managed site slice and
# read OOM evidence only beneath the ControlGroup path returned by systemd.
require 'unit=$site_slice'
require '--property=ActiveState --property=SubState --property=Result'
require '[[ $control_group == /* && $control_group != *..* && $control_group =~'
require 'cgroup_dir="/sys/fs/cgroup$control_group"'
require 'memory.events'
require 'OOMKillEvents=%s'

# These entry points execute package-provided scripts or build backends.
require 'run_site_package_command "$root" /usr/bin/env -i HOME="$site_private"'
require '"$venv_stage/bin/pip" install --quiet --require-hashes -r "$lockfile"'
require 'run_site_package_command "$root" /usr/bin/env -i HOME="$root" NODE_ENV=production'
require 'run_site_package_command "$root" /usr/bin/env -i HOME="$root" COMPOSER_HOME="$root/.composer"'
grep -Fq 'PATH="/usr/local/bin:/usr/bin:/bin"' "$smoke" || {
  echo 'site package cgroup smoke must set a deterministic Composer lookup path' >&2
  exit 1
}

echo 'site package command cgroup contract passed'
