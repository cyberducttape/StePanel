#!/usr/bin/env bash
set -Eeuo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
awk '/^upgrade_rclone_source\(\) \{/,/^\}/' "$root/deploy/lab/upgrade-smoke.sh" > "$work/functions"
. "$work/functions"
legacy="$work/legacy.conf"; managed="$work/managed.conf"
printf '[local]\ntype = local\n' > "$legacy"
[[ $(upgrade_rclone_source "$legacy" "$managed") == "$legacy" ]]
mv "$legacy" "$managed"
[[ $(upgrade_rclone_source "$legacy" "$managed") == "$managed" ]]
ln -s "$managed" "$legacy"
[[ $(upgrade_rclone_source "$legacy" "$managed") == "$managed" ]]
rm "$legacy" "$managed"
if upgrade_rclone_source "$legacy" "$managed" 2>/dev/null; then exit 1; fi
printf 'data' > "$work/foreign"
ln -s "$work/foreign" "$managed"
if upgrade_rclone_source "$legacy" "$managed" 2>/dev/null; then exit 1; fi
echo 'upgrade retry selects migrated credentials and rejects missing or linked sources'
