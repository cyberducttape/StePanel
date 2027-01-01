#!/usr/bin/env bash
# Capture Caddy routing evidence after a capacity run fails. Read-only;
# intended for the disposable KVM guest. A failed route batch has already been
# rolled back, so this probes the site's primary domain (still live) to show
# how plain HTTP and HTTPS are actually answered, and summarizes the loaded
# server configuration from the root-only admin socket.
set -u

site=${CAPACITY_DIAGNOSTIC_SITE:-cap-000}
[[ $site =~ ^cap-[0-9]{3}$ ]] || { echo 'invalid capacity diagnostic site' >&2; exit 64; }
domain="$site.localhost"
admin=/run/caddy/stepanel-admin.sock

echo '=== Caddy service ==='
systemctl status caddy --no-pager 2>&1 | sed -n '1,14p'
systemctl show caddy --property=ActiveState,SubState,MainPID,Result,NRestarts,MemoryCurrent,MemoryPeak,TasksCurrent,LimitNOFILE,LimitNOFILESoft --no-pager 2>&1
ss -lntp 2>&1 | grep -E ':(80|443)( |$)'

echo '=== Effective top-level Caddyfile ==='
sed -n '1,80p' /etc/caddy/Caddyfile 2>&1
echo '=== StePanel route files for the site ==='
find /etc/caddy/stepanel.d -maxdepth 1 -name "site-$site-*" -printf '%f %s bytes\n' 2>&1 | sort | sed -n '1,20p'
for route in /etc/caddy/stepanel.d/site-"$site"-*.caddy; do
  [[ -f $route ]] || continue
  echo "--- $route"
  sed -n '1,30p' "$route"
  break
done

echo '=== Loaded HTTP servers (admin API) ==='
if config=$(curl --fail --silent --show-error --max-time 10 --unix-socket "$admin" http://localhost/config/apps/http/servers 2>&1); then
  DOMAIN=$domain python3 -I -c '
import json, os, sys
domain = os.environ["DOMAIN"]
servers = json.loads(sys.stdin.read())
def hosts(route):
    out = []
    for match in route.get("match", []) or []:
        out.extend(match.get("host", []) or [])
    return out
for name, server in sorted(servers.items()):
    routes = server.get("routes", []) or []
    auto = server.get("automatic_https", {})
    listen = server.get("listen")
    print("server %s: listen=%s routes=%d automatic_https=%s" % (name, listen, len(routes), json.dumps(auto)))
    for index, route in enumerate(routes[:6]):
        handlers = [h.get("handler") for h in route.get("handle", []) or []]
        terminal = route.get("terminal", False)
        print("  route[%d] hosts=%s terminal=%s handlers=%s" % (index, hosts(route)[:4], terminal, handlers))
    for index, route in enumerate(routes):
        if domain in hosts(route):
            print("  %s is matched by route[%d] of %d" % (domain, index, len(routes)))
' <<< "$config" 2>&1
else
  echo "could not read $admin: $config"
fi

echo "=== Probes of $domain ==="
for url in "http://$domain/" "https://$domain/"; do
  echo "--- $url (no redirects followed)"
  curl --noproxy '*' --silent --show-error --insecure --max-time 5 \
    --resolve "$domain:80:127.0.0.1" --resolve "$domain:443:127.0.0.1" \
    --dump-header - --output /tmp/stepanel-caddy-diagnose.body "$url" 2>&1 | tr -d '\r' | sed -n '1,14p'
  printf 'body: %s\n' "$(head -c 200 /tmp/stepanel-caddy-diagnose.body 2>/dev/null | tr -c '[:print:]' ' ')"
done
rm -f /tmp/stepanel-caddy-diagnose.body

echo '=== Caddy log, last 30 minutes, without certificate retries ==='
journalctl -u caddy -b --since '-30 min' --no-pager 2>&1 |
  grep -vE '"logger":"(tls|tls\.obtain|tls\.issuance\.acme|http\.acme_client)"|rate limiter|ACME account' | tail -n 200
echo '=== Caddy certificate log for lab domains, last 30 minutes ==='
journalctl -u caddy -b --since '-30 min' --no-pager 2>&1 |
  grep -E '"logger":"tls' | grep -F '.localhost"' | grep -v '"domains":' | tail -n 120
echo '=== Kernel OOM events ==='
journalctl -k -b --since '-30 min' --no-pager 2>&1 | grep -Ei 'oom|killed process|out of memory'
exit 0
