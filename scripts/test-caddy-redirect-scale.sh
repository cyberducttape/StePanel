#!/usr/bin/env bash
# Check that a Caddy binary redirects plain HTTP for every site when it serves
# more than 100 hostnames next to a port-80 catch-all, as on a host that keeps
# the distribution's default page. Unpatched Caddy misses most of them; see the
# redirect patch in scripts/build-caddy.sh. Needs no root and no network.
#
# usage: test-caddy-redirect-scale.sh CADDY_BINARY [SITES]
set -Eeuo pipefail

caddy=${1:?usage: test-caddy-redirect-scale.sh CADDY_BINARY [SITES]}
sites=${2:-150}
[[ -x $caddy ]] || { echo "not an executable Caddy binary: $caddy" >&2; exit 64; }
[[ $sites =~ ^[1-9][0-9]{0,3}$ ]] || { echo "invalid site count: $sites" >&2; exit 64; }

work=$(mktemp -d "${TMPDIR:-/tmp}/stepanel-caddy-redirect.XXXXXX")
pid=
cleanup() {
  if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
  rm -rf -- "${work:?}"
}
trap cleanup EXIT
export HOME=$work XDG_DATA_HOME=$work/data XDG_CONFIG_HOME=$work/config

read -r http_port https_port < <(python3 -c '
import socket
held = [socket.socket() for _ in range(2)]
for s in held: s.bind(("127.0.0.1", 0))
print(*(s.getsockname()[1] for s in held))')
{
  printf '{\n\tadmin off\n\thttp_port %s\n\thttps_port %s\n\tlocal_certs\n\tskip_install_trust\n}\n' "$http_port" "$https_port"
  printf ':%s {\n\trespond "default page"\n}\n' "$http_port"
  # A wildcard must stay ahead of the exact names in the sorted list.
  printf '*.wild.localhost {\n\trespond "wildcard"\n}\n'
  for (( i=1; i<=sites; i++ )); do printf 'site%s.localhost {\n\trespond "site %s"\n}\n' "$i" "$i"; done
} > "$work/Caddyfile"

"$caddy" run --config "$work/Caddyfile" --adapter caddyfile >"$work/log" 2>&1 &
pid=$!
ready=0
for (( i=0; i<150; i++ )); do
  kill -0 "$pid" 2>/dev/null || break
  if curl --noproxy '*' -s -o /dev/null --max-time 1 "http://127.0.0.1:$http_port/"; then ready=1; break; fi
  sleep 0.1
done
(( ready )) || { echo 'Caddy did not start for the redirect check' >&2; tail -n 20 "$work/log" >&2; exit 1; }

probe() {
  curl --noproxy '*' -s -o /dev/null --max-time 5 -H "Host: $1" -w '%{http_code} %{redirect_url}' "http://127.0.0.1:$http_port/" || true
}
missed=()
for (( i=1; i<=sites; i++ )); do
  name="site$i.localhost"
  [[ $(probe "$name") == "308 https://$name"* ]] || missed+=("$name")
done
[[ $(probe any.wild.localhost) == '308 https://any.wild.localhost'* ]] || missed+=('any.wild.localhost')
if (( ${#missed[@]} )); then
  echo "Caddy did not redirect plain HTTP for ${#missed[@]} of $((sites + 1)) hostnames (first: ${missed[0]})" >&2
  exit 1
fi
# The catch-all must still answer names that no site owns.
[[ $(probe unknown.example) == 200* ]] || { echo 'the port-80 catch-all no longer answers unknown names' >&2; exit 1; }
echo "Caddy redirects plain HTTP for all $((sites + 1)) hostnames next to a port-80 catch-all"
