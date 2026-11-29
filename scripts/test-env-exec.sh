#!/usr/bin/env bash
# Contract for stepanel-env-exec: it must hand the command exactly the values
# the panel encoded (encodeSystemdEnvironmentValue escapes \ " ` and $).
set -Eeuo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "env-exec contract: $*" >&2; exit 1; }
[[ $EUID -ne 0 ]] || { echo 'env-exec contract: skipped as root (the loader refuses root)'; exit 0; }

mkdir -p "$work/etc/stepanel/environment"
sed "s#/etc/stepanel/environment/#$work/etc/stepanel/environment/#g" deploy/integrations/stepanel-env-exec > "$work/loader"
chmod 0755 "$work/loader"
encode() { local v=$1; v=${v//\\/\\\\}; v=${v//\"/\\\"}; v=${v//\`/\\\`}; v=${v//\$/\\\$}; printf '"%s"' "$v"; }
declare -A want=(
  [PLAIN]='hello world' [QUOTE]='say "hi"' [BACKSLASH]='C:\path\to\file' [DOLLAR]='cost $5 and ${HOME}'
  [TICK]='run `id`' [HASH]='# not a comment' [SINGLE]="it's" [EQUALS]='a=b=c' [EMPTY]='' [TRAIL]='ends with \'
)
env_file=$work/etc/stepanel/environment/demo.env
: > "$env_file"
for name in "${!want[@]}"; do printf '%s=%s\n' "$name" "$(encode "${want[$name]}")" >> "$env_file"; done
for name in "${!want[@]}"; do
  got=$(env -i PATH=/usr/bin:/bin "$work/loader" "$env_file" /usr/bin/env | sed -n "s/^$name=//p")
  [[ $got == "${want[$name]}" ]] || fail "$name = '$got', want '${want[$name]}'"
done
env -i PATH=/usr/bin:/bin "$work/loader" "$work/etc/stepanel/environment/missing.env" /usr/bin/true || fail 'a missing environment file was refused'
printf 'not a valid line\n' > "$env_file"
if env -i PATH=/usr/bin:/bin "$work/loader" "$env_file" /usr/bin/true 2>/dev/null; then fail 'a malformed environment file was accepted'; fi
if "$work/loader" /tmp/elsewhere.env /usr/bin/true 2>/dev/null; then fail 'a file outside the environment directory was accepted'; fi
echo 'env-exec contract passed'
