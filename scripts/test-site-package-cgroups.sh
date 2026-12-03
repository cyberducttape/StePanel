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
require 'systemd-run --quiet --wait --collect --pipe --service-type=exec'
require 'capture_package_output()'
require '2>&1 | capture_package_output "$output"'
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

# Exercise the actual output collector extracted from the helper: small output
# is preserved byte-for-byte, while a noisy child is drained and capped.
capture_function=$(sed -n '/^capture_package_output() {/,/^}/p' "$helper")
[[ -n $capture_function ]] || { echo 'bounded package output collector is missing' >&2; exit 1; }
eval "$capture_function"
probe_dir=$(mktemp -d)
trap 'rm -rf -- "$probe_dir"' EXIT
printf 'small package output\n' | capture_package_output "$probe_dir/small"
printf 'small package output\n' > "$probe_dir/small.expected"
cmp "$probe_dir/small.expected" "$probe_dir/small"
dd if=/dev/zero bs=1048576 count=2 status=none | tr '\0' x | capture_package_output "$probe_dir/large"
[[ $(wc -c < "$probe_dir/large") == 1048576 ]] || {
  echo 'package output collector did not cap its retained output at 1 MiB' >&2
  exit 1
}
marker=$'\n[StePanel truncated command output after 1 MiB]\n'
tail -c "${#marker}" "$probe_dir/large" > "$probe_dir/large.marker"
printf '%s' "$marker" > "$probe_dir/large.expected"
cmp "$probe_dir/large.expected" "$probe_dir/large.marker"
if ( printf 'failed package output\n'; exit 42 ) | capture_package_output "$probe_dir/failure"; then
  echo 'package output collector masked the package command failure' >&2
  exit 1
else
  failed_pipeline_status=$?
fi
[[ $failed_pipeline_status == 42 ]] || {
  echo "package output collector changed the command exit status to $failed_pipeline_status" >&2
  exit 1
}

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
