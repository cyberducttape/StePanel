#!/usr/bin/env bash
# A configuration file restored after a failed change must come from a backup
# in its own directory. mv keeps the SELinux label of a file created in /tmp,
# which Caddy, PHP-FPM, sshd and systemd may not read on an enforcing host, so
# the rollback itself would break the service.
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

# No privileged helper backs a file up into the default temporary directory.
if grep -nE 'backup=\$\(mktemp\)' "$root"/deploy/integrations/*; then fail 'a helper keeps a rollback copy in /tmp'; fi

# Run the route helpers with a failing reload and an mv that refuses to cross
# directories, as the label would.
mkdir -p "$work/bin" "$work/routes" "$work/home/demo"
real_mv=$(command -v mv)
cat > "$work/bin/mv" <<EOF
#!/usr/bin/env bash
args=("\$@")
[[ \$(dirname -- "\${args[-2]}") == \$(dirname -- "\${args[-1]}") ]] || { echo "label lost: \$*" >> "$work/crossed"; exit 1; }
exec $real_mv "\$@"
EOF
printf '#!/bin/sh\nexit 1\n' > "$work/bin/systemctl"
printf '#!/bin/sh\nexit 0\n' > "$work/bin/caddy"
printf '#!/bin/sh\nexit 0\n' > "$work/bin/chown"
chmod 0755 "$work/bin"/*
helper=$work/stepanel-caddy-proxyctl
sed -e '/EUID/d' -e "s#^root=.*#root=$work/routes#" -e '/^install -d/d' -e "s#/run/lock/#$work/#" \
  -e '/^if \[\[ \$action == apply || \$action == delete \]\]; then$/,/^fi$/d' \
  "$root/deploy/integrations/stepanel-caddy-proxyctl" > "$helper"
route=$work/routes/demo-app_example_test.caddy
printf 'app.example.test {\n\treverse_proxy 127.0.0.1:3000\n}\n' > "$route"
cp "$route" "$work/original"
for command in 'apply demo app.example.test 127.0.0.1:4000' 'delete demo-app_example_test.caddy'; do
  # shellcheck disable=SC2086 # each command is a list of plain words
  if PATH="$work/bin:$PATH" bash "$helper" $command; then fail "$command succeeded although Caddy did not reload"; fi
  [[ ! -e $work/crossed ]] || fail "$command restored the route from another directory"
  cmp -s "$route" "$work/original" || fail "$command did not restore the previous route"
  [[ $(ls -A "$work/routes") == "${route##*/}" ]] || fail "$command left temporary files"
done
echo 'helper rollbacks restore files from their own directory'
