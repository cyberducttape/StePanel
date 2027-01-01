# StePanel API Guide

This guide documents the API as an operator uses it. It focuses on request
flows, authentication, permissions, and safe mutation patterns. The
[OpenAPI contract](openapi.yaml) remains the machine-readable reference for
schemas and complete response definitions. See the
[API compatibility policy](API_COMPATIBILITY.md) for beta guarantees,
post-1.0 compatibility rules, and deprecation timing.

Set the panel address before running the examples:

```sh
export PANEL=https://panel.example.com
```

## Authentication

### Capability evidence

`GET /api/capabilities` requires administrator authentication and reports
`unsupported`, `configured`,
`locally_validated`, `remote_verified`, `available`, `degraded`, `partial`,
and `manual` modes. The legacy
`available` boolean is true only for the `available` mode. In particular,
`remote_verified` means a bounded connectivity probe succeeded at request time;
it does not guarantee future access or prove a particular backup can be
restored. Restore artifact verification remains part of each restore request.

### Browser session

The web login is a form POST to `/login`. It sets two cookies:

- `stepanel_session`: HttpOnly authenticated session cookie.
- `stepanel_csrf`: CSRF value used for browser mutations. It is derived from the session with the server secret, so only the value issued for the current session is accepted; a cookie set by another subdomain is not.

Production login requires the administrator or customer username, password,
and TOTP code. Recovery codes can be supplied in the TOTP field when a
customer is using a one-time recovery code.

```sh
curl -fsS -c cookies.txt "$PANEL/login" >/dev/null
curl -fsS -i -L -b cookies.txt -c cookies.txt \
  -d 'username=admin' \
  --data-urlencode 'password=use-a-password-manager' \
  -d 'totp=123456' \
  "$PANEL/login"
```

Read the CSRF cookie before a mutating request:

```sh
csrf=$(awk '$6 == "stepanel_csrf" {print $7}' cookies.txt)
```

Send it in `X-CSRF-Token`. Multipart requests must use the header; they must
not put the token in the multipart body.

```sh
curl -fsS -b cookies.txt \
  -H "X-CSRF-Token: $csrf" \
  "$PANEL/api/sites/overview"
```

End the browser session with:

```sh
curl -fsS -b cookies.txt -X POST \
  -H "X-CSRF-Token: $csrf" \
  "$PANEL/logout"
```

### API tokens

Use a bearer token for automation:

```sh
export STEPANEL_TOKEN='returned-once-when-the-token-was-created'
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" \
  "$PANEL/api/jobs"
```

Customer tokens are limited to the owning account's assigned sites and jobs.
Administrator tokens are explicitly scoped as `admin:read` or
`admin:operate`. Read tokens cannot perform mutations. Token creation and
revocation require the administrator or customer browser session and the
CSRF token; the secret is returned only when created.

Manage customer tokens with `GET`/`POST /api/account/tokens` and
`DELETE /api/account/tokens/{id}`. Administrators manage scoped tokens with
`GET`/`POST /api/admin/tokens` and `DELETE /api/admin/tokens/{id}`.
A token creation sent with an `Idempotency-Key` replays the same token and
secret if retried within 24 hours. After that the record, and its sealed
copy of the secret, is deleted and the same key creates a new token.

### AI agents (MCP)

When the hosting provider sets `STEPANEL_MCP_ENABLED=1`, Claude and other
MCP clients connect at `https://<panel host>/mcp` and sign in with OAuth;
see [CLAUDE_INTEGRATION.md](CLAUDE_INTEGRATION.md). Their access tokens are
bound to `/mcp` and are refused by every other route. A signed-in user
lists connected agents with `GET /api/account/agents` and disconnects one
with `DELETE /api/account/agents/{id}` (browser session and CSRF token only).

## Response and safety rules

- Every response includes `X-Request-ID`; retain it when opening an incident.
- Every `/api/` error response uses one JSON envelope:
  `{"error": "message", "code": 422, "request_id": "..."}`. For `5xx`
  responses the message is generic and never includes internal paths or
  helper output; the detail is in the server log under the same request ID.
- `401` means authentication is missing or expired. `403` means the identity
  is authenticated but lacks the required role, scope, site assignment, or
  CSRF proof.
- `409` means the requested state conflicts with a current operation or
  durable lifecycle state. Inspect the resource or job before retrying.
- `422` means validation or an explicit confirmation value failed.
- Mutations that perform asynchronous work return `202` with a `job_id` and
  `status_url`. Do not submit the same destructive request repeatedly.
- Use `Idempotency-Key` on cPanel restore requests. Reusing the same valid key
  returns the original restore job instead of starting a second restore.
- Cloud mutation endpoints accept an optional `Idempotency-Key`. Without it,
  every deliberate action is enqueued as a new attempt. With it, only an exact
  request retry is deduplicated for 24 hours from its first admission, across
  UTC date boundaries. A still-active attempt remains deduplicated until it
  becomes terminal; reusing a key with a different request returns `409`.
- Destructive operations require exact confirmation strings documented by the
  endpoint and are audited before execution.

Linode snapshot inventory is read-only and instance-scoped:
`GET /api/cloud/snapshots?linode_id=123`. Linode snapshot creation through
`POST /api/cloud/action` requires `action: "snapshot"`, a validated
`snapshot_label`, and `confirm_snapshot_replacement: true`, because the
provider may replace the current manual snapshot. Snapshot deletion is not
offered until a supported provider lifecycle operation is available.

For Linode DNS writes, MX `target` and `priority` are separate fields. SRV
records use separate `service`, `protocol`, `target`, `port`, `priority`, and
`weight` fields. NodeBalancer node creation uses separate IP `address` and
`port` inputs, which StePanel combines into the provider's address-with-port
representation; a node `label` and weight from 1 through 255 are required.
DNS validation follows Linode's owner-label constraints, rejects wildcard NS
records, and supports Null MX only with empty `name` and `target` and priority
zero. SRV requests omit `name`; `service` and `protocol` define the owner.

## Health and observability

These endpoints do not require authentication:

```sh
curl -i "$PANEL/livez"                 # process liveness
curl -fsS "$PANEL/readyz" | jq         # safe to receive new work
curl -fsS "$PANEL/api/health" | jq     # process health
curl -fsS "$PANEL/metrics"              # Prometheus text format
```

`/readyz` returns `503` when the control plane cannot safely serve requests or
when production-required dependencies such as the root broker or configured
offsite target are unavailable—
for example, while startup recovery is running, persistent storage is
unavailable, the SQLite integrity check fails, or session persistence is
unavailable. A fresh install can become ready before its first backup; backup
and restore history is evaluated by the authenticated operational endpoint,
which returns `503` and
`ok:false` whenever any operational check is degraded, including dead letters,
capacity, backup, reconciliation, audit-outbox backlog, or broker health. The
response separately reports whether operator alert destinations passed a
recent delivery test; that install checklist item does not change core
operational readiness:

```sh
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" \
  "$PANEL/api/health/operational" | jq
```

The response still includes the detailed checks so an operator can inspect or
requeue a failed background job.

Administrator diagnostics and security posture:

```sh
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" "$PANEL/api/admin/production-readiness" | jq
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" "$PANEL/api/security/center" | jq
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" "$PANEL/api/security/audit" | jq
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" \
  "$PANEL/api/audit/events?limit=100" | jq
```

If a terminal security-audit write fails after a host operation, StePanel keeps
the operation pending. Compare its ID with the durable job and host state
before recording evidence-based reconciliation. Reconciliation closes the
audit record and never replays the original mutation:

```sh
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" \
  "$PANEL/api/security/audit/reconciliation" | jq
curl -fsS -X POST -H "Authorization: Bearer $STEPANEL_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"operation_id":"<32-character-id>","evidence":"Compared the durable job and host state; site is active at the requested generation."}' \
  "$PANEL/api/security/audit/reconciliation" | jq
```

## Jobs

List and poll durable work:

```sh
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" "$PANEL/api/jobs" | jq
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" \
  "$PANEL/api/jobs/$JOB_ID" | jq
```

Each job includes a monotonically increasing `revision`. When combining status
responses, snapshots, and event-stream updates, keep the highest revision for
each job ID. A dead-letter retry is an explicit transition back to `queued`
and receives a newer revision.

Request cancellation with `POST /api/jobs/{id}`. Cancellation is durable, but
the worker may finish its current safe checkpoint first:

```sh
curl -fsS -X POST -H "Authorization: Bearer $STEPANEL_TOKEN" \
  "$PANEL/api/jobs/$JOB_ID" | jq
```

Administrators may requeue a dead-letter job only after investigating the
failure and repairing the underlying condition:

```sh
curl -fsS -X POST \
  -H "Authorization: Bearer $STEPANEL_TOKEN" \
  -H "X-CSRF-Token: $csrf" \
  "$PANEL/api/jobs/$JOB_ID/retry" | jq
```

## Site workflow

Inspect assigned site workspaces:

```sh
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" \
  "$PANEL/api/sites/overview" | jq
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" \
  "$PANEL/api/sites/overview/$SITE" | jq
```

Administrators and active tenant owners can create a site from a template. The
site gets its own system account and PHP-FPM pool and a placeholder page;
creation runs as a durable job and leaves nothing behind if it fails. A tenant
owner's request also assigns the site to that account under its plan before
the job is queued:

```sh
curl -fsS -X POST -H "Authorization: Bearer $STEPANEL_TOKEN" \
  -H 'Content-Type: application/json' -H "Idempotency-Key: create-$SITE" \
  -d "{\"site\":\"$SITE\",\"template\":\"php\"}" \
  "$PANEL/api/sites" | jq   # returns job_id and status_url
```

`template` is `php` (a blank PHP site, the default), `wordpress` (below),
`git`, or `node`. A `git` site needs `repository` (a public HTTPS `.git` URL on
an allowed host) and optionally `ref` (default `main`). A `node` site needs
`domain`, `node_version`, `port`, and `backend`, as for `POST /api/deployments`;
a customer must have verified the domain for the site first. A `git` site
starts empty; a `node` site starts with a dependency-free starter application
(a `package.json` with an `npm start` script and a small HTTP server) to
replace with your own. The creation job queues the deployment just before it
commits and names it as
`deployment_job_id` in its output; the deployment runs only if creation
completed, and `stepanelctl site create --wait` follows both jobs. An SSH
repository needs the site's deploy key, so
create such a site with `php`, add its key at the provider, then deploy with
`/api/sites/git-deploy`. Creation of a `php` or `git` site does not publish
a route. Publish a route with `/api/sites/deploy`; customer requests must also
complete domain ownership verification before route activation. `GET
/api/sites` returns the administrator route inventory, or the authenticated
tenant's assigned sites for customer sessions.

Common site resources:

| Method | Endpoint | Purpose |
| --- | --- | --- |
| `GET` | `/api/sites` | Administrator route inventory or tenant-assigned sites |
| `POST` | `/api/sites` | Create a site from a template (administrator or tenant owner; durable job) |
| `GET` | `/api/sites/logs/{site}` | Allowlisted, bounded site logs |
| `GET`/`PUT`/`DELETE` | `/api/sites/environment/{site}` | Encrypted site environment metadata |
| `GET`/`POST`/`PUT` | `/api/sites/php/{site}` | PHP-FPM runtime profile; POST previews include the theoretical aggregate PHP memory ceiling and any available measured worker RSS evidence before applying |
| `GET`/`POST`/`PUT` | `/api/sites/resources/{site}` | CPU, memory, I/O, task, and PHP-worker limits plus observed cgroup usage and private PHP-FPM counters; POST previews changes and PUT requires its current preview token |
| `GET` | `/api/sites/usage/{site}` | Bounded site-tree bytes/files/directories and an explicitly estimated account-quota upper bound when a quota is configured |
| `GET` | `/api/sites/domain-connection/{site}?domain=example.com` | Check recorded ownership, DNS answers seen by this host, and local Apache certificate metadata; public HTTP/HTTPS reachability is reported as unverified. Diagnostic and non-configurational: it changes no setting, and its only side effect is the reconciliation of operational evidence described in the next row (withdrawing a visitor confirmation the observation contradicts) |
| `POST` | `/api/sites/domain-connection/{site}` | `site:deploy`. Save `{domain, network_mode}` (`direct`, `proxy` or `nat`; a different mode clears the visitor confirmation), with an optional `origin_transport` behind a proxy or NAT gateway: how it reaches this server, `http`, `https` (without verifying the certificate), `https_verified` or `""` (not known). Omitting it keeps the saved value; a direct connection has none; changing it clears the visitor confirmation and changes the route evidence. Or record a browser confirmation with `visitor_access_verified: true` plus the `network_mode` and `readiness.evidence` of the result reviewed. A confirmation is refused with 409 when the route is not published, a current DNS or certificate check fails, or the evidence has changed; it counts only while later observations carry the same evidence (route, network mode, DNS answers and the SHA-256 of the certificate's leaf, recorded as `origin_certificate` behind a proxy; with `origin_transport: "http"` the unused origin certificate is not evidence, so it neither withdraws nor blocks a confirmation). A confirmation is also refused with 409 while DNS or the certificate cannot be observed. A route that leaves the applied state loses it. When a GET or the panel's sweep observes contradictory evidence in any component (different DNS answers, no address records, a failing check or another certificate), it withdraws that exact confirmation durably before it answers, so restoring the original setup needs a new confirmation; this is the GET's only write, and it changes no configuration. The withdrawal runs under its own 10-second deadline, so a disconnected browser does not abandon it, and it is held as pending, in memory and in a spool file under the recovery root, before it is saved. If it cannot be saved (for example during a control-plane database outage), it stays pending and is retried with backoff, and the confirmation is reported `stale` until the withdrawal is saved, even after a restart or a DNS rollback; a newer confirmation is never cleared by it. A component that could not be observed (a resolver timeout, an uninspectable certificate) neither withdraws nor confirms it. Its `readiness` object is the single verdict: `dns`, `certificate` and `origin_certificate` report only what this server observed (`dns` is `unverified` when IPv4 matches but a published AAAA record has no `STEPANEL_PUBLIC_IPV6` to compare with); `dns` is `unavailable` and `dns_problem` is `resolver_failure` when this server's resolver did not answer; otherwise `dns_problem` is `no_records` (no usable A or AAAA record was returned; a name that does not exist and one without address records are not told apart) or `mismatch` when DNS fails. Behind a proxy, `origin_transport` is the saved value or `unknown`, and `origin_problem` is `certificate_rejected` (the proxy verifies the origin certificate and it fails) or `transport_unknown` (it fails and the transport is not known); either keeps `configured` false and refuses a confirmation. `visitor_access` is `confirmed`, `pending`, `stale` or `unverified` (a component could not be re-checked just now). `can_confirm_visitor_access` says whether a confirmation of this result would be accepted, with `confirmation_blocked_reason` when not; `configured` means the server-side checks pass, and `ready` additionally requires a browser confirmation of visitor access that nothing observed since contradicts. `ready` says visitors could open the website when it was confirmed; it is not current availability, which StePanel does not probe (`availability` is always `not_monitored`) |
| `POST` | `/api/sites/files/{site}/uploads` | Start a tenant-bound resumable upload with size, SHA-256, and storage admission checks |
| `GET`/`PUT`/`DELETE` | `/api/sites/files/{site}/uploads/{uploadID}` | Read durable offset, append the next chunk, or cancel the upload |
| `POST` | `/api/sites/files/{site}/uploads/{uploadID}/complete` | Verify the full checksum and atomically publish the file |
| `GET`/`PUT`/`DELETE` | `/api/sites/access/{site}` | SSH/SFTP policy and public keys |
| `GET`/`PUT`/`DELETE` | `/api/sites/redis/{site}` | Logical Redis/Valkey allocation |
| `GET`/`PUT`/`DELETE` | `/api/tasks/{site}/{name}` | Systemd task with bounded interval, single-run concurrency, timeout/resources, missed-run policy, webhook, failure auto-disable, and 20-run history |
| `POST` | `/api/tasks/{site}/{name}/kill` | Stop the active task run |
| `GET`/`PUT`/`POST`/`DELETE` | `/api/workers/{site}/{name}` | Managed site worker |

Large customer file transfers use the resumable upload endpoints above. Start a
session with the relative destination, total byte count, SHA-256 digest, and
optional `expected_revision`. Append raw `application/octet-stream` chunks of
up to 4 MiB with `Upload-Offset` set to the returned durable offset. Sessions
are scoped to the authenticated tenant and site, can resume from their offset
after a panel restart, and expire after 24 hours. Completion verifies the
assembled digest and atomically publishes the file; the total upload limit is
100 MiB. Insufficient disk admission is rejected before the session is
accepted.

Customer route activation requires a DNS ownership proof:

```sh
curl -fsS -X POST -H "Authorization: Bearer $STEPANEL_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"site":"example","domain":"www.example.com"}' \
  "$PANEL/api/sites/domains/claim" | jq

# Publish the returned value as TXT at _stepanel.www.example.com, then:
curl -fsS -X POST -H "Authorization: Bearer $STEPANEL_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"site":"example","domain":"www.example.com"}' \
  "$PANEL/api/sites/domains/verify" | jq
```

A tenant owner creating a **new** WordPress site claims and verifies its
domain first, naming the site that does not exist yet. That claim reserves
the site name for the owner's tenant for 72 hours (`reserved_until` in the
response): no other account can claim, verify, or create that name meanwhile.
Then `POST /api/sites` with `"template":"wordpress"` and the same site and
domain creates the site and assigns it to the owner; an unused reservation
expires, and a failed creation re-arms it. A DNS verification result is
applied only if the claim it started for is still current, and route
publication and site creation re-check access and ownership once they hold
the site's lock.

`POST /api/sites` honours `Idempotency-Key`: a retry with the same key and
the same request returns the original job, even after the site was created;
the same key with a different request is refused with `409`.

The TXT record is revalidated when the customer activates the route. This is
panel ownership proof, not registrar, DNS-zone, DNSSEC, or ACME lifecycle
management. Administrators have an explicit operator bypass where documented.

## Backups and restores

List backups and queue a verified backup:

```sh
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" "$PANEL/api/backups" | jq
curl -fsS -X POST -H "Authorization: Bearer $STEPANEL_TOKEN" \
  -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' \
  -d '{"site":"example","include_databases":true}' \
  "$PANEL/api/backups" | jq
```

Verify an archive before restoring it:

```sh
curl -fsS -X POST -H "Authorization: Bearer $STEPANEL_TOKEN" \
  -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' \
  -d '{"backup":"/var/lib/ste-panel/backups/example.tar.zst"}' \
  "$PANEL/api/backups/verify" | jq
```

Administrator-only restore operations include:

- `POST /api/backups/restore-files`
- `POST /api/backups/restore-database`
- `POST /api/backups/restore-offsite-files`
- `POST /api/backups/restore-offsite-database`
- `POST /api/backups/restore-to-staging`
- `POST /api/backups/restore-offsite-to-staging`

Restore-to-staging creates an isolated, no-index site. It does not promote a
staging site to production and does not provide transactional live snapshot
cloning.

## Migration and delivery

Inspect a cPanel archive without restoring it:

```sh
curl -fsS -X POST -b cookies.txt -H "X-CSRF-Token: $csrf" \
  -F 'backup=@account.tar.gz' "$PANEL/api/cpmove/inspect" | jq
```

The archive streams directly into its staged object (no multipart spool
copy). Free space for the archive, its extracted tree, the site staging tree,
and `STEPANEL_MIN_FREE_BYTES` is checked from `Content-Length` before the body
is read; a short host answers `507` without accepting the upload. A body
without `Content-Length` is admitted progressively: the panel reserves
256 MiB ahead of the bytes received, up to `STEPANEL_MAX_UPLOAD_BYTES`, and
answers `507` mid-stream (removing the partial upload) if the next step no
longer fits.

Build a destination plan for the `upload_id` returned by inspection. The plan
checks site/domain conflicts, database compatibility, and capacity; when its
`status` is `ready` it returns a short-lived `preview_token` bound to the
archive, account, and database choice:

If inspection is still pending, the endpoint returns HTTP `202` with an
`inspection_job_id` and `status_url`. Poll that job until it completes, then
repeat the same plan request to receive the destination plan. A `202` response
is an inspection status, not a blocked or completed destination plan.

```sh
request_plan() {
  curl --silent --show-error -X POST -b cookies.txt \
    -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' \
    -d '{"upload_id":"UPLOAD_ID_FROM_INSPECTION","username":"example","restore_databases":true}' \
    -w '\n%{http_code}' "$PANEL/api/cpmove/plan"
}
response=$(request_plan)
http_status=${response##*$'\n'}
body=${response%$'\n'*}
if [[ $http_status == 202 ]]; then
  inspection_job=$(jq -r .inspection_job_id <<<"$body")
  while :; do
    job=$(curl -fsS -b cookies.txt "$PANEL/api/jobs/$inspection_job")
    state=$(jq -r .state <<<"$job")
    case "$state" in
      completed) break ;;
      failed|cancelled) echo "Archive inspection $state: $(jq -r .error <<<"$job")" >&2; exit 1 ;;
      *) sleep 2 ;;
    esac
  done
  response=$(request_plan)
  http_status=${response##*$'\n'}
  body=${response%$'\n'*}
fi
[[ $http_status == 200 ]] || { echo "Destination plan returned HTTP $http_status: $body" >&2; exit 1; }
token=$(jq -r .preview_token <<<"$body")
```

Queue the cPanel restore with the same inputs and that token. The archive is
uploaded once and retained as an immutable server-side object. The
idempotency key makes client retries safe:

```sh
curl -fsS -X POST -b cookies.txt -H "X-CSRF-Token: $csrf" \
  -H 'Idempotency-Key: restore-example-20260907' \
  -F 'upload_id=UPLOAD_ID_FROM_INSPECTION' \
  -F 'username=example' -F 'confirm=IMPORT' \
  -F 'restore_databases=on' -F "destination_preview_token=$token" \
  "$PANEL/api/cpmove/import" | jq
```

Other delivery endpoints:

| Method | Endpoint | Purpose |
| --- | --- | --- |
| `POST` | `/api/sites/git-deploy` | Checkout and atomically activate a validated release |
| `GET` | `/api/sites/git-rollback/preview?site={site}` | Administrator preview of the active-to-previous release swap |
| `POST` | `/api/sites/git-rollback` | Administrator rollback with the current preview token and typed confirmation. Activates a verified copy of the release; a release without a content baseline needs `accept_unverified` ([Git deployments](GIT_DEPLOYMENTS.md#roll-back)) |
| `POST` | `/api/sites/git-webhook/{site}` | Deploy a signed Git webhook payload |
| `POST` | `/api/runner/build` | Run a bounded immutable-image build |
| `GET` | `/api/deployments` | Read durable build and activation records |
| `POST` | `/api/deployments/run` | Run the preview build-to-activation pipeline |
| `POST` | `/api/staging` | Create a recovery-journaled staging site |
| `POST` | `/api/certificates/preview`, then `/api/certificates/issue` | Apache only: review, then queue, a Let’s Encrypt request |
| `GET` | `/api/wpress/preflight` | Check WordPress restore dependencies |
| `POST` | `/api/wpress/import` | Queue an All-in-One WP Migration restore |

`/api/wpress/import` validates every form field before it accepts archive
bytes, so the `backup` file part must be the last part of the request (with
curl, put `-F 'backup=@site.wpress'` after the other `-F` options).

Long site operations are durable jobs: `POST /api/sites/git-deploy`,
`/api/sites/git-webhook/<site>`, `/api/runner/build`, `/api/deployments/run`,
`/api/staging`, `/api/backups/restore-to-staging`,
`/api/backups/restore-offsite-to-staging`, `/api/composer/<site>/install`,
`/api/node/tooling`, and `/api/python/deploy` check authentication, CSRF,
and site access, then answer `202 Accepted` with
`{"job_id", "status_url", "operation", "site"}`. Follow `status_url` (or
`/api/jobs/events`) until the job is `completed`, when `output` holds the
response the operation used to return, or `dead-letter`, when `error` holds
its message (for example a validation failure or a refused image). The worker
runs the operation as the original requester, so scopes and site access are
checked again when it starts. Operations on one site run one at a time.
`Idempotency-Key` is honoured. A job interrupted by a worker crash is not
repeated: the worker repairs the site and reports the operation as
interrupted. Python start, stop, and restart stay synchronous (3-minute
deadline).

See the dedicated [Git deployment](GIT_DEPLOYMENTS.md), [developer
workflows](DEVELOPER_WORKFLOWS.md), [cPanel import](CPMOVE_IMPORTS.md), and
[WordPress import](WPRESS_IMPORTS.md) guides for request bodies and provider
constraints.

## Databases

Database access is always scoped to the authenticated site/account boundary:

```sh
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" "$PANEL/api/databases" | jq
curl -fsS -H "Authorization: Bearer $STEPANEL_TOKEN" \
  "$PANEL/api/databases/example_db" | jq
```

Customer database operations use `POST /api/databases`,
`PATCH /api/databases/{name}/credentials`, and
`DELETE /api/databases/{name}`. Before deletion, fetch
`GET /api/databases/{name}/deletion-preview` with `database:write` scope. The
preview describes the database and managed user that will be removed, the
verified safety dump, and service impact. Submit its `preview_token` with the
exact `DROP <name>` confirmation. StePanel checks that the inventory still
matches before and after creating the safety dump; it refuses to drop a
database whose previewed state changed. Passwords are never returned by the
API.

Administrator-only database operations include:

- `GET /api/database`: selected engine and administration UI status.
- `GET /api/database/diagnostics`: bounded health counters.
- `GET /api/database/settings`: read-only effective settings allowlist.
- `GET /api/database/sessions`: active session metadata without SQL text.
- `DELETE /api/database/sessions/{id}`: exact-confirmation session termination.

## Administrator operations

The following APIs require administrator identity or the corresponding
administrator token scope:

`/api/accounts`, `/api/services`, `/api/cloud`, `/api/cloud/action`,
`/api/cloud/dns`, `/api/cloud/loadbalancer`, `/api/cloud/snapshots`, `/api/ssh`,
`/api/ssh/action`, `/api/capabilities`, `/api/apps`, `/api/proxy`,
`/api/ftp`, `/api/reconcile/resources`, `/api/reconcile/tasks`,
`/api/security/scan`, `/api/security/center`, `/api/security/audit`,
`/api/audit/events`, `/api/admin/migration-doctor`, the `/api/cpmove/inspect`
and `/api/cpmove/import` endpoints, and the administrator
restore, termination, rollback, and migration endpoints.

Customer accounts are managed with `GET`/`POST /api/accounts`,
`PATCH`/`DELETE /api/accounts/{username}`, and the administrator recovery
endpoints under `/api/accounts/{username}`. Account assignment and resource
changes are durable and may return pending state when host enforcement needs
reconciliation.

## Machine-readable contract

`/api/v1` is the supported stable automation namespace. Existing `/api`
endpoints remain compatibility aliases for the dashboard and current scripts;
new integrations should use `/api/v1`. Compatible additions remain in v1,
while a future incompatible contract will use a new versioned prefix. The API
uses the same durable jobs, authorization scopes, validation, and preview
requirements as dashboard actions.

Use [openapi.yaml](openapi.yaml) with Swagger UI, Redoc, or another OpenAPI
tool. It is the contract source for the generated Go and TypeScript SDK
operation catalogs and the Bash, Zsh, and Fish completions. Regenerate with
`make api-generate`; `make api-check` verifies checked-in artifacts are current.

### CLI automation

`stepanelctl` is included in the Linux release archive and installed to
`/usr/local/bin/stepanelctl` by the native installer; `make build` creates it
for source deployments. It uses a scoped bearer token from `STEPANEL_TOKEN`. It calls the
same API operations as the dashboard; the server remains authoritative for
permissions, capacity admission, confirmation, and durable job state.

Run without `STEPANEL_TOKEN`, `sudo stepanelctl doctor` checks only the
host's installation, services and local routes, and explains how to create a
token for the full readiness report; `doctor --json` requires a token.

```sh
stepanelctl doctor --production
stepanelctl doctor --json
stepanelctl sites list
stepanelctl site create --site example --template php --wait
stepanelctl backup create --site example --include-databases --wait
stepanelctl restore staging --backup BACKUP_NAME --site example-stage \
  --domain stage.example.com --source-site example --wait
stepanelctl restore files --backup BACKUP_NAME --site example \
  --confirm RESTORE_FILES --wait
stepanelctl restore database --backup BACKUP_NAME --site example \
  --database example_wp --confirm RESTORE_DATABASE --wait
stepanelctl migration inspect --file ./cpmove-account.tar.gz
stepanelctl migration plan --upload-id UPLOAD_ID --username example \
  --restore-databases
stepanelctl migration import --upload-id UPLOAD_ID --username example \
  --confirm IMPORT --restore-databases --preview-token TOKEN --wait
stepanelctl diagnostics collect --output ./stepanel-support.zip
```

The doctor command prints an operator-readable checklist by default, including
each check's result, diagnostic message, and suggested remediation. Use `--json`
for automation; critical, not-ready, or unrecognized results return a nonzero
exit status in either mode.

For WordPress creation, add `--domain`, `--title`, `--admin-user`, and
`--admin-email`, then pass the administrator password through stdin with
`--admin-password-stdin`. This keeps it out of process arguments. A migration
inspection response contains the compatibility findings and `upload_id` used
by the plan step. The signed destination plan checks site/domain conflicts,
database compatibility, and current capacity. Import requires the exact
`IMPORT` confirmation and the unexpired `preview_token` returned by that plan.

Scripted site provisioning accepts a JSON plan. Since it can contain
credentials, create it with mode `0600`; the CLI refuses group/world-readable
plan files. Each site submission uses the ordinary `POST /api/v1/sites`
contract and can optionally wait for its durable job:

```json
{
  "sites": [
    {"site": "docs", "template": "php"},
    {"site": "store", "template": "wordpress", "domain": "store.example.com",
     "title": "Store", "admin_user": "siteadmin", "admin_email": "ops@example.com",
     "admin_password": "provide-a-unique-secret-of-at-least-20-characters"}
  ]
}
```

```sh
chmod 600 ./sites.json
stepanelctl provision apply --file ./sites.json --wait
```

Install completions by copying the output into the shell's completion
directory, or source it for the current session:

```sh
stepanelctl completion bash > ~/.local/share/bash-completion/completions/stepanelctl
stepanelctl completion zsh > ~/.zsh/completions/_stepanelctl
stepanelctl completion fish > ~/.config/fish/completions/stepanelctl.fish
```

The Go SDK is in `sdk/go/stepanel`; the generated TypeScript client and
contract operations are in `sdk/typescript/client.gen.ts`. Both use generated
OpenAPI operation IDs for stable routes, and responses expose request IDs for
support correlation. In Go, `Client.JSONOperation(ctx, "createSite", body,
headers)` sends a contract-defined operation; `UploadOperation` streams the
migration archive with its known content length for server-side disk admission.
Mutating API-token calls do not require browser CSRF tokens; a browser session
continues to use the same CSRF flow described above.
