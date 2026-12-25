#!/usr/bin/env bash
# Connect an AI agent to the installed panel the way Claude does: discover the
# OAuth metadata, sign in, approve the built-in Claude Code client with PKCE,
# exchange the code, call MCP tools with the agent token, rotate the refresh
# token, and prove that replaying a spent refresh token disconnects the agent.
# Requires STEPANEL_MCP_ENABLED=1, which install-smoke.sh passes to install.sh
# so this also proves the installer writes and keeps the setting.
set -Eeuo pipefail

[[ $EUID -eq 0 ]] || { echo 'agent MCP smoke must run as root' >&2; exit 1; }
command -v python3 >/dev/null || { echo 'agent MCP smoke requires python3' >&2; exit 77; }

: "${PANEL:=http://127.0.0.1:8090}"
: "${STEPANEL_ADMIN_USERNAME:=admin}"
export STEPANEL_ADMIN_USERNAME
lab_dir=$(dirname -- "${BASH_SOURCE[0]}")
. "$lab_dir/test-credentials.sh"
lab_ensure_admin_test_credentials

grep -qx 'STEPANEL_MCP_ENABLED="1"' /etc/ste-panel.env || {
  echo 'the installer did not write STEPANEL_MCP_ENABLED="1" to /etc/ste-panel.env' >&2
  exit 1
}
hostname=$(sed -n 's/^STEPANEL_PANEL_HOSTNAME="\(.*\)"$/\1/p' /etc/ste-panel.env)
[[ -n $hostname ]] || { echo 'STEPANEL_PANEL_HOSTNAME is missing from /etc/ste-panel.env' >&2; exit 1; }

# Earlier lab drills log in with the same TOTP identity. Wait for the next
# counter so replay protection does not reject this login.
sleep $((31 - $(date +%s) % 30))

PANEL=$PANEL PANEL_HOSTNAME=$hostname python3 -I - <<'PY'
import base64, hashlib, hmac, html.parser, json, os, secrets, struct, sys, time
import urllib.error, urllib.parse, urllib.request

panel = os.environ["PANEL"].rstrip("/")
issuer = "https://" + os.environ["PANEL_HOSTNAME"]
resource = issuer + "/mcp"
client_id = "stepanel-claude-code"
redirect_uri = "http://localhost:33418/callback"


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


opener = urllib.request.build_opener(NoRedirect)


def fail(message):
    print(f"agent MCP smoke: {message}", file=sys.stderr)
    sys.exit(1)


def call(method, path, body=None, headers=None, form=None):
    data = None
    headers = dict(headers or {})
    if form is not None:
        data = urllib.parse.urlencode(form).encode()
        headers["Content-Type"] = "application/x-www-form-urlencoded"
    elif body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    request = urllib.request.Request(panel + path, data=data, method=method, headers=headers)
    try:
        with opener.open(request, timeout=20) as response:
            return response.status, response.headers, response.read().decode()
    except urllib.error.HTTPError as error:
        return error.code, error.headers, error.read().decode()


def expect(condition, message):
    if not condition:
        fail(message)


def totp(secret):
    secret = secret.strip().upper()
    key = base64.b32decode(secret + "=" * ((8 - len(secret) % 8) % 8))
    digest = hmac.new(key, struct.pack(">Q", int(time.time()) // 30), hashlib.sha1).digest()
    offset = digest[-1] & 0x0F
    return f"{(struct.unpack('>I', digest[offset:offset + 4])[0] & 0x7FFFFFFF) % 1000000:06d}"


def cookies_from(headers):
    jar = {}
    for value in headers.get_all("Set-Cookie") or []:
        name, _, rest = value.partition("=")
        jar[name.strip()] = rest.split(";", 1)[0]
    return jar


# 1. Discovery, as an MCP client performs it before any sign-in.
status, _, body = call("GET", "/.well-known/oauth-protected-resource/mcp")
expect(status == 200, f"protected resource metadata HTTP {status}: {body[:300]}")
metadata = json.loads(body)
expect(metadata.get("resource") == resource and metadata.get("authorization_servers") == [issuer],
       f"protected resource metadata names the wrong server: {metadata}")
status, _, body = call("GET", "/.well-known/oauth-authorization-server")
expect(status == 200, f"authorization server metadata HTTP {status}")
server = json.loads(body)
expect(server.get("issuer") == issuer and server.get("code_challenge_methods_supported") == ["S256"],
       f"authorization server metadata: {server}")
status, headers, _ = call("POST", "/mcp", {"jsonrpc": "2.0", "id": 1, "method": "ping"})
challenge_header = headers.get("WWW-Authenticate", "")
expect(status == 401 and f'resource_metadata="{issuer}/.well-known/oauth-protected-resource/mcp"' in challenge_header,
       f"unauthenticated MCP returned HTTP {status} with {challenge_header!r}")

# 2. Sign in as the administrator, carrying the authorization request in next.
verifier = secrets.token_urlsafe(48)
code_challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).decode().rstrip("=")
state = secrets.token_urlsafe(12)
authorize = {
    "response_type": "code", "client_id": client_id, "redirect_uri": redirect_uri,
    "code_challenge": code_challenge, "code_challenge_method": "S256", "state": state,
    "scope": "stepanel:read", "resource": resource,
}
query = urllib.parse.urlencode(authorize)
status, _, body = call("GET", "/oauth/authorize?" + query)
expect(status == 200 and "/login?next=" in body, f"signed-out authorize HTTP {status}")
next_path = "/oauth/authorize?" + query
status, headers, _ = call("GET", "/login")
jar = cookies_from(headers)
login_headers = {"Cookie": "; ".join(f"{k}={v}" for k, v in jar.items())}
status, headers, body = call("POST", "/login?next=" + urllib.parse.quote(next_path, safe=""), headers=login_headers, form={
    "username": os.environ["STEPANEL_ADMIN_USERNAME"],
    "password": os.environ["STEPANEL_ADMIN_PASSWORD"],
    "totp": totp(os.environ["STEPANEL_ADMIN_TOTP_SECRET"]),
})
jar.update(cookies_from(headers))
expect(status == 303 and "stepanel_session" in jar, f"login HTTP {status}: {body[:300]}")
location = headers.get("Location", "")
expect(urllib.parse.urlsplit(location).path == "/oauth/authorize",
       f"login did not return to the approval page: {location!r}")
session = {"Cookie": f"stepanel_session={jar['stepanel_session']}; stepanel_csrf={jar.get('stepanel_csrf', '')}"}

# 3. The consent page, then approval.
status, headers, body = call("GET", location, headers=session)
expect(status == 200 and "Approve" in body, f"consent page HTTP {status}: {body[:300]}")
expect("form-action 'self' http://localhost:33418" in headers.get("Content-Security-Policy", ""),
       f"consent CSP: {headers.get('Content-Security-Policy')!r}")


class HiddenInputs(html.parser.HTMLParser):
    def __init__(self):
        super().__init__()
        self.values = {}

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if tag == "input" and attrs.get("type") == "hidden" and attrs.get("name"):
            self.values[attrs["name"]] = attrs.get("value", "")


hidden = HiddenInputs()
hidden.feed(body)
expect(hidden.values.get("csrf"), "consent page has no CSRF field")
form = dict(authorize)
form.update(hidden.values)
form.update({"decision": "approve", "access": "read"})
status, headers, body = call("POST", "/oauth/authorize", headers=session, form=form)
expect(status == 303, f"approve HTTP {status}: {body[:300]}")
callback = urllib.parse.urlsplit(headers.get("Location", ""))
returned = urllib.parse.parse_qs(callback.query)
expect(f"{callback.scheme}://{callback.netloc}{callback.path}" == redirect_uri, f"approval redirected to {headers.get('Location')!r}")
expect(returned.get("state") == [state] and returned.get("iss") == [issuer], f"approval redirect parameters: {returned}")
code = returned.get("code", [""])[0]
expect(code, "approval returned no code")

# 4. Token exchange with the PKCE verifier.
status, _, body = call("POST", "/oauth/token", form={
    "grant_type": "authorization_code", "code": code, "client_id": client_id,
    "redirect_uri": redirect_uri, "code_verifier": verifier, "resource": resource,
})
expect(status == 200, f"token exchange HTTP {status}: {body[:300]}")
tokens = json.loads(body)
expect(tokens.get("token_type") == "Bearer" and tokens.get("scope") == "stepanel:read", f"token response: { {k: v for k, v in tokens.items() if 'token' not in k or k == 'token_type'} }")
access, refresh = tokens["access_token"], tokens["refresh_token"]
bearer = {"Authorization": "Bearer " + access}

# The agent token is bound to the MCP endpoint.
status, _, _ = call("GET", "/api/sites/overview", headers=bearer)
expect(status in (401, 403), f"an agent token authenticated a direct REST request (HTTP {status})")
status, _, body = call("GET", "/api/account/agents", headers=session)
listed = json.loads(body) if status == 200 else {}
expect(listed.get("enabled") is True and listed.get("mcp_url") == resource, f"agent connections HTTP {status}: {body[:300]}")
expect([agent.get("client_id") for agent in listed.get("agents", [])] == [client_id], f"connected agents: {listed.get('agents')}")

# 5. MCP over the installed panel.
status, _, body = call("POST", "/mcp", {"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {
    "protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "stepanel-lab", "version": "1"}}}, headers=bearer)
expect(status == 200 and json.loads(body).get("result", {}).get("protocolVersion") == "2025-06-18", f"initialize HTTP {status}: {body[:300]}")
status, _, _ = call("POST", "/mcp", {"jsonrpc": "2.0", "method": "notifications/initialized"}, headers=bearer)
expect(status == 202, f"initialized notification HTTP {status}")
status, _, body = call("POST", "/mcp", {"jsonrpc": "2.0", "id": 2, "method": "tools/list"}, headers=bearer)
names = {tool["name"] for tool in json.loads(body).get("result", {}).get("tools", [])}
expect("list_sites" in names and "read_logs" in names, f"tools/list: {sorted(names)}")
expect("git_deploy" not in names and "write_file" not in names, f"a read-only connection lists manage tools: {sorted(names)}")
status, _, body = call("POST", "/mcp", {"jsonrpc": "2.0", "id": 3, "method": "tools/call",
                                        "params": {"name": "list_sites", "arguments": {}}}, headers=bearer)
result = json.loads(body).get("result", {})
expect(status == 200 and result.get("isError") is False, f"list_sites HTTP {status}: {body[:500]}")
status, _, _ = call("POST", "/mcp", {"jsonrpc": "2.0", "id": 4, "method": "ping"},
                    headers={**bearer, "Origin": "https://attacker.invalid"})
expect(status == 403, f"a foreign Origin was accepted (HTTP {status})")

# 6. Refresh rotation, then replay of the spent refresh token.
status, _, body = call("POST", "/oauth/token", form={"grant_type": "refresh_token", "refresh_token": refresh, "client_id": client_id})
expect(status == 200, f"refresh HTTP {status}: {body[:300]}")
rotated = json.loads(body)
expect(rotated["refresh_token"] != refresh and rotated["access_token"] != access, "refresh did not rotate the tokens")
status, _, body = call("POST", "/oauth/token", form={"grant_type": "refresh_token", "refresh_token": refresh, "client_id": client_id})
expect(status == 400 and json.loads(body).get("error") == "invalid_grant", f"spent refresh token replay HTTP {status}: {body[:300]}")
status, _, _ = call("POST", "/mcp", {"jsonrpc": "2.0", "id": 5, "method": "ping"},
                    headers={"Authorization": "Bearer " + rotated["access_token"]})
expect(status == 401, f"the rotated access token still works after refresh-token reuse (HTTP {status})")
status, _, body = call("GET", "/api/account/agents", headers=session)
expect(status == 200, f"agent connections HTTP {status}")
remaining = json.loads(body).get("agents", [])
expect(not remaining, f"connections remain after refresh-token reuse: {remaining}")
print(f"agent MCP smoke passed: {issuer}, {len(names)} read tools, refresh reuse revoked the connection")
PY
