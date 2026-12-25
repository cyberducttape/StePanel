# Connecting Claude (MCP)

StePanel can let customers and the administrator connect Claude to their
account, in the same way cPanel and Plesk offer it: the user adds the
panel to Claude as a connector, signs in to the panel in the browser,
approves the connection, and can then ask Claude to look after their sites.
For example, Claude can explain why a site is returning errors, read the
logs, deploy a Git ref, or take a backup.

The panel speaks the [Model Context Protocol](https://modelcontextprotocol.io)
directly. Nothing is sent to a third-party relay: Claude talks to
`https://<panel host>/mcp`, and the panel is its own OAuth authorization
server.

## Enabling it (hosting provider)

The feature is off by default. To turn it on, pass `STEPANEL_MCP_ENABLED=1`
to `install.sh`, or set the following in the panel environment file
(`/etc/ste-panel.env`) and restart the panel. Upgrades keep the setting.

```sh
STEPANEL_MCP_ENABLED=1
STEPANEL_PANEL_HOSTNAME=<the panel's public host name>   # the installer already writes this
```

The panel must be reachable over HTTPS at that host name, including from
Anthropic's servers if customers will connect from Claude on the web,
desktop or mobile. Claude Code connects from the customer's own computer.

Startup refuses `STEPANEL_MCP_ENABLED=1` without a valid
`STEPANEL_PANEL_HOSTNAME`. While the feature is off, every endpoint below
answers 404 and the Connect Claude section stays hidden.

## Connecting (customers and administrators)

Open **Connect Claude** in the account area of the panel. It shows the
connector URL and the exact commands.

- **Claude on the web, desktop or mobile:** Settings → Connectors → Add
  custom connector, paste the connector URL, then Connect and approve.
- **Claude Code:** run
  `claude mcp add --transport http stepanel https://<panel host>/mcp`, start
  Claude Code, type `/mcp`, choose `stepanel` and sign in. If automatic
  client registration is blocked on the network, add
  `--client-id stepanel-claude-code --callback-port 8765` to use the
  built-in Claude Code client.

On the approval page the user chooses **Read only** or **Read and manage**.
The page names the application and where the approval is sent. When the
approval goes to a program on the user's own computer, as it does for
Claude Code, the page says so.

## What an agent can do

| Tool | Access level | Panel route it uses |
|---|---|---|
| `list_sites`, `get_site`, `site_diagnostics`, `site_usage` | Read | `/api/sites/overview`, `/api/sites/diagnostics/{site}`, `/api/sites/usage/{site}` |
| `get_php_settings` | Read | `/api/sites/php/{site}` |
| `list_scheduled_tasks` | Read | `/api/tasks/{site}` |
| `check_domain` | Read | `/api/sites/domain-connection/{site}?domain=` |
| `read_logs` | Read | `/api/sites/logs/{site}` |
| `list_files`, `read_file` | Read | `/api/sites/files/{site}` |
| `list_backups`, `list_deployments`, `list_databases`, `job_status` | Read | `/api/backups`, `/api/deployments`, `/api/databases`, `/api/jobs/{id}` |
| `git_deploy` | Read and manage | `POST /api/sites/git-deploy` |
| `create_backup` | Read and manage | `POST /api/backups` |
| `write_file` | Read and manage | `PUT /api/sites/files/{site}/content` |

Every tool call is an in-process request to the panel's own API, made with
the agent's access token. Site ownership, member roles, scopes, rate limits,
account suspension and the audit ledger therefore apply exactly as they do
to any other API client. A team member with the viewer role who approves
**Read and manage** still cannot deploy.

Version 1 deliberately leaves out restores, database changes, environment
variables and SSH access. An agent can look, deploy, back up and edit files.
It cannot roll data back or reach credentials. For the administrator, Read
maps to `admin:read` and Read and manage maps to `admin:operate`.

## Security model

- **OAuth 2.1 with PKCE (S256 only).** Authorization codes last two minutes
  and can be used once. A replayed code revokes the connection it created.
- **Audience-bound tokens (RFC 8707).** Access tokens are `stp_` API tokens
  bound to the connection and to `https://<panel host>/mcp`. The REST API
  refuses them, and `/mcp` refuses every token that was not issued for it.
- **Short-lived access tokens, rotating refresh tokens.** Access tokens
  last one hour. Refresh tokens last 30 days and rotate on every use.
  Presenting a spent refresh token revokes the whole connection. Each
  refresh re-reads the account, so a suspended or removed account gets no
  new token.
- **Queued work.** A deployment or backup queued by an agent keeps running
  after its one-hour access token expires, as long as the connection is
  still in place. Disconnecting the agent stops work that has not started.
- **Client identification.** The panel accepts three kinds of client, in
  this order: the built-in Claude Code client; HTTPS
  [client ID metadata documents](https://modelcontextprotocol.io/specification/2025-11-25/basic/authorization),
  fetched through the outbound policy (public addresses only, 64 KiB, cached
  for 10 minutes); and dynamic client registration, which is rate limited
  per address and capped. Redirect URIs must use HTTPS, or HTTP to
  localhost, and must match exactly; only the port of a loopback URI may
  vary.
- **Sign-in.** The session cookie is `SameSite=Strict`, so the browser does
  not send it when Claude opens the approval page from another site. The
  page then asks the user to continue to sign-in, and a user who is already
  signed in is returned straight to the approval page. The login form
  returns only to `/oauth/authorize`.
- **Transport.** `/mcp` accepts only POST. GET and DELETE answer 405,
  because the server keeps no sessions and has no server-initiated stream.
  A browser `Origin` other than the panel's own is refused, and so is an
  unsupported `MCP-Protocol-Version`.
- **Revocation.** **Disconnect** in Connect Claude revokes the connection,
  its access tokens and its refresh tokens in one transaction. Removing a
  login or a team member does the same for all of that user's agents.
- **Audit.** Approval is a Class A event recorded before the code is
  issued. Disconnection is a Class A revocation. Token issue and every tool
  call are recorded as telemetry. See [AUDIT_CONTRACT.md](AUDIT_CONTRACT.md).

## Endpoints

| Endpoint | Purpose |
|---|---|
| `GET /.well-known/oauth-protected-resource` (and `/mcp` suffix) | RFC 9728 protected resource metadata |
| `GET /.well-known/oauth-authorization-server` | RFC 8414 authorization server metadata |
| `POST /oauth/register` | RFC 7591 dynamic registration (public clients) |
| `GET`/`POST /oauth/authorize` | Sign-in prompt, consent page, decision |
| `POST /oauth/token` | `authorization_code` and `refresh_token` grants |
| `POST /mcp` | MCP Streamable HTTP endpoint (protocol versions 2025-11-25, 2025-06-18, 2025-03-26) |
| `GET /api/account/agents`, `DELETE /api/account/agents/{id}` | List and disconnect agents (browser session only) |

## Verification

Every installation smoke runs `deploy/lab/agent-mcp-smoke.sh` against the
installed panel. It covers discovery, sign-in and approval with PKCE, token
exchange, MCP tool calls, refresh rotation, and revocation when a spent
refresh token is replayed. A connection from a real Claude client over the
public internet still needs a host with a trusted HTTPS certificate.
