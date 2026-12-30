#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin"
cat > "$work/bin/caddy" <<'EOF'
#!/usr/bin/env bash
set -Eeuo pipefail
[[ ${1:-} == adapt && ${2:-} == --config && ${4:-} == --adapter && ${5:-} == caddyfile ]] || exit 64
printf '%s\n' "${MOCK_CADDY_OUTPUT}"
exit "${MOCK_CADDY_STATUS:-0}"
EOF
chmod 0755 "$work/bin/caddy"
export PATH="$work/bin:$PATH"
# shellcheck source=../deploy/lib/install-caddy-home-isolation.sh
. "$root/deploy/lib/install-caddy-home-isolation.sh"
config="$work/Caddyfile"
: > "$config"

export MOCK_CADDY_OUTPUT='{"apps":{"http":{"servers":{}}}}'
stepanel_caddy_home_isolation_preflight "$config"

export MOCK_CADDY_OUTPUT='{"handler":"file_server","root":"/home/customer/public_html"}'
if stepanel_caddy_home_isolation_preflight "$config" >"$work/out" 2>&1; then
  echo 'Caddy home route was not rejected before ProtectHome migration' >&2
  exit 1
fi
grep -Fq 'contains a path under /home' "$work/out"

export MOCK_CADDY_OUTPUT='{"handler":"file_server","root":"/homepage/site"}'
stepanel_caddy_home_isolation_preflight "$config"

export MOCK_CADDY_OUTPUT='parse failed'
export MOCK_CADDY_STATUS=1
if stepanel_caddy_home_isolation_preflight "$config" >"$work/out" 2>&1; then
  echo 'Caddy adaptation failure was not rejected before ProtectHome migration' >&2
  exit 1
fi
grep -Fq 'configuration could not be inspected' "$work/out"

echo 'Caddy home isolation preflight tests passed'
