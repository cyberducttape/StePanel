# Audit Contract

Every audit call in StePanel belongs to exactly one of two classes. The class
is visible at the call site because each class has its own API
(`audit_contract.go`); the older `recordAudit`, `AuditAs`, `MustAudit` and
`ShouldAudit` functions no longer exist.

## Class A: security ledger events

Before extending the signed JSONL chain, the writer checks its authenticated
size/modification-time checkpoint. A changed file triggers validation of every
event signature and chain link; active append traffic also forces a complete
validation at least every 15 minutes. This detects ordinary same-size edits
before a later event is appended. Local checkpoints do not replace the
independently administered remote signed checkpoints described in the
production gates.

These are high-impact operations: they grant or change access, expose or
change credentials, destroy data, or change the code or configuration a site
serves.

```
intent  := BeginSecurityAudit(log, actor, action, target, detail)  // "<action>.initiated"
            ↳ error → refuse the request (HTTP 503); nothing has changed
mutation
err := intent.Completed(detail)   // "<action>"
err := intent.Failed(detail)      // "<action>.failed"
```

- **No mutation without a durable intent.** If the intent cannot be recorded,
  the operation is refused and nothing changes.
- **Every intent gets an outcome or remains explicitly pending.** Handlers with several exit paths
  `defer intent.Finish(&outcome, failure)` and set `outcome` at the point
  where the change takes effect (for example, right after a release is
  activated), so a later error cannot mislabel a live change as failed.
  `outcome` must start empty: any other value records a failed operation as
  completed. A handler may record a more specific outcome first with
  `Failed` or `Completed`; the deferred `Finish` then does nothing.
- **Outcome persistence failures are returned.** The operation ID, initiating
  actor, action, target, and start time remain in the `security_audit_operations`
  table with `state=pending`. Do not retry the host mutation because its audit
  outcome failed. Review pending records through the administrator-only
  `/api/security/audit/reconciliation` endpoint, then reconcile with evidence;
  this closes the audit record and never replays the operation.
- **Publication retries are distinct from outcome persistence.** Once the
  outcome event and operation-state transition commit to SQLite, signed-log
  publication is retried by the outbox. A publication delay does not mean the
  outcome write failed.
- `SecurityAuditRequired` records a single Class A event without an outcome.
  It is used for pre-mutation gates: the per-request `http.request` record,
  `auth.login.succeeded` before a session is issued, startup-recovery records,
  and the termination sequence in `internal/sitelifecycle`.

### Revocations

Operations that only **remove** access are Class A ledger events, but they
are never blocked by the ledger. An audit outage, or an attacker who fills the
disk, must not be able to stop an administrator from cutting off a
compromised account. Revocations run first and are then recorded with
`RevocationAudit`, which records durably and logs `[CRITICAL]` if it cannot.
Restoring access (unsuspending) is a grant and is recorded intent-first.

### What "durably recorded" means

The event is persisted in the SQLite audit outbox. For operations using
`BeginSecurityAudit`, the intent and pending operation record commit in one
SQLite transaction, and the terminal event plus state transition commit in a
second transaction. Publishing the event to the
signed, hash-chained audit file is retried by the outbox and is not part of
the durability decision: an event that is in the outbox but not yet
published is still recorded. (Treating a publication failure as "not
recorded" would refuse the operation while the outbox later published an
intent for something that never ran.) Processes without an outbox, such as
CLI subcommands and tests, append to the signed log directly.

Successfully published outbox rows are retained for 90 days and pruned in
batches of at most 500 during normal flushes. Undelivered rows are never
pruned by this policy. The signed, hash-chained audit log is the long-term
evidence source: protect it and its verification key with the same backup and
retention care as other security records. Periodic pruning reduces control
database growth; it does not shorten the signed log's retention.

## Class B: telemetry

`TelemetryAudit` records informational events: login failures, reconciliation
results, background job progress, scans, service restarts. It is best effort
and never affects the operation; failures are logged.

## Classification

| Operation | Class | Events |
|---|---|---|
| Customer and administrator API token creation | A, intent-first | `auth.api_token.created`, `auth.admin_api_token.created` |
| API token revocation, legacy-token hard cutoff | A, revocation | `auth.api_token.revoked`, `auth.admin_api_token.revoked`, `auth.api_token.legacy_revoked` |
| Hosting account creation, plan or site assignment | A, intent-first | `hosting.account.created`, `hosting.account.updated` |
| AI agent connection approved on the consent page | A, intent-first | `auth.agent.authorized` |
| AI agent disconnected by its user, or revoked automatically on refresh-token reuse | A, revocation | `auth.agent.revoked` |
| AI agent connection declined, client registered, access token issued or refreshed | B | `auth.agent.denied`, `auth.agent.client_registered`, `auth.agent.token_issued` |
| AI agent tool call (each mutating call also gets the `http.request` record from `Auth.Require`, and the operation its own Class A events) | B | `mcp.tool.called` |
| Account suspension (admin, PATCH, automatic) | A, revocation | `account.suspended`, `account.suspension.temporary`, `account.suspended.auto`, `hosting.account.suspended` |
| Account unsuspension | A, intent-first | `account.unsuspended`, `hosting.account.unsuspended` |
| Credential recovery, MFA reset, recovery codes, password change, MFA enrollment | A, intent-first | `hosting.account.*` |
| Session revocation (admin or self-service) | A, revocation | `hosting.account.sessions-revoked*` |
| Login removal, tenant member creation, removal, role change | A, intent-first | `hosting.account.login-removed`, `tenant.member.*` |
| Tenant member suspension only | A, revocation | `tenant.member.updated` |
| Git deployment (session or webhook), rollback (its detail records the content integrity, and any `accept_unverified` override with its reason), release pipeline | A, intent-first | `site.git-deployed`, `site.git-rolled-back`, `site.release.pipeline` |
| Queuing a long site operation (`site.operation` job) | A (request ledger) | the `http.request` event `Auth.Require` writes; the operation's own events are written by the worker with the original actor |
| Webhook configuration update | A, intent-first | `webhook.config.updated` |
| Webhook disable | A, revocation | `webhook.config.disabled` |
| Local operator alert destination configuration or removal (`stepanelctl alerts configure|clear`) | A, intent-first; CLI appends directly to the signed ledger | `operator.alerts.configured`, `operator.alerts.cleared` |
| Dead-letter job deleted after `STEPANEL_DEAD_LETTER_RETENTION_DAYS` | B | `job.dead_letter.expired` |
| Queued browser-session operation refused because the account's sessions were revoked after it was queued | B | `session.queued_work.revoked` |
| Webhook delivery refused because the site's signing secret is shared with another site | B | `webhook.auth.shared-secret` |
| Git rollback refused because the copy of the retained release does not match the digest recorded at retirement, or the retained release can no longer be read | B | `site.git-rollback.refused` |
| Disabling webhooks whose sealed secret does not open (`stepanel webhook-secrets disable-unreadable`) | A, intent-first | `webhook.secrets.disable-unreadable` |
| Queued webhook delivery refused because the signing secret was rotated, re-enabled, or revoked (site termination) after it was accepted | B | `webhook.deploy.revoked` |
| Site creation | A, intent-first | `site.created` |
| WordPress recovery proof (throwaway site, database, and route created and removed during a rehearsal) | A, intent-first | `recovery.proof.site` |
| Site route publication and removal | A, intent-first | `site.deployed`, `site.deleted` |
| Site termination | A, journaled sequence | `site.termination.initiated`, `site.terminated` |
| Startup removal of settings, routes and domain claims that an earlier release left behind for a deleted site | A, revocation | `site.leftovers.removed` |
| Site suspension and resume (ADR-0008) | A, intent-first; the job records the host outcome | `site.suspend.initiated`, `site.suspend`, `site.suspend.failed`, `site.suspended`, `site.resume.initiated`, `site.resume`, `site.resume.failed`, `site.resumed` |
| App, Python and proxy deployments, proxy removal | A, intent-first | `app.deployed`, `python.deployed`, `proxy.deployed`, `proxy.deleted` |
| `.htaccess` migration into the web server | A, intent-first | `site.htaccess-migrated` |
| Database provisioning, credential rotation, deletion | A, intent-first | `database.provisioned`, `database.credentials_rotated`, `database.deleted` |
| Database session termination | A, revocation | `database.session_terminated` |
| Backup, cpMove and WordPress restores | A, intent-first | `backup.<mode>`, `cpmove.restore`, `wordpress.restore` |
| Archive import (new site, placement and database from a remote archive; the detail names the source host, never the URL path or query) | A, intent-first, recorded by the worker | `archive.import` |
| Cloud provider mutations: instance start, stop, reboot and snapshot; DNS record create, update and delete; load-balancer node add and remove | A, intent-first, recorded by the worker before the provider call | `cloud.<action>`, `cloud.dns.<action>`, `cloud.loadbalancer.<action>` |
| Remote SSH service actions | B | `ssh.<action>` |
| TLS certificate issuance | B | `certificate.issued` |
| Browser confirmation of a domain's visitor access, and its withdrawal by the route reconciler when current evidence contradicts it | B | `domain.visitor_access.confirmed`, `domain.visitor_access.withdrawn` |
| Backup schedule changes and removal | B | `backup.schedule.updated`, `backup.schedule.deleted` |
| SSH access policy, SSH key addition, Git deploy key creation | A, intent-first | `site.ssh-access.updated`, `site.ssh-key.added`, `site.git-deploy-key.created` |
| SSH key removal, Git deploy key deletion | A, revocation | `site.ssh-key.removed`, `site.git-deploy-key.deleted` |
| FTPS enablement (password install) | A, intent-first | `site.ftps.enabled` |
| FTPS revocation | A, revocation | `site.ftps.disabled` |
| Environment variable changes and removal | A, intent-first | `site.environment.updated`, `site.environment.deleted` |
| Redis allocation removal | A, intent-first | `site.redis.deleted` |
| File manager changes in a hosting-account site (write, resumable upload publication, new directory, rename, delete) | A, intent-first | `site.files.write`, `site.files.upload.completed`, `site.files.mkdir`, `site.files.rename`, `site.files.delete` |
| Ending WordPress maintenance mode left by an interrupted backup (startup and periodic recovery) | A, recovery record | `wordpress.maintenance.recovered` |
| Offline site identity collision repair (`stepanel-root identity-repair`, panel stopped) | A, journaled sequence outside the panel ledger | the root-owned repair journal and pre-commit SQLite snapshot in the recovery root (see `docs/SITE_IDENTITY_RECOVERY.md`) |
| Audit-chain key rotation: first startup with a new `STEPANEL_AUDIT_KEY` and the old key in `STEPANEL_AUDIT_PREVIOUS_KEYS` | B (the event itself is the first one signed with the new key) | `security.audit_key.rotated` |
| Startup re-seal of secrets under the current `STEPANEL_ACCOUNT_KEY` or `STEPANEL_ENVIRONMENT_KEY` after a key rotation (target is the store) | B | `security.key_rotation.resealed` |
| Backups, verification, rehearsals, restore-to-staging, retention | B | `site.backup.*`, `backup.verify`, `backup.rehearsal.*`, ... |
| Service start/stop/restart, Node version, PHP, resources, tasks, workers | B | `app.<action>`, `python.<action>`, `site.php.updated`, `task.*`, ... |
| Login failures, logout, throttling, tenant access denials, scans | B | `auth.login.failed`, `*.throttled`, `tenant.access_denied`, ... |

When adding an operation, classify it here in the same change.

The [completeness review](./AUDIT_COMPLETENESS_REVIEW.md) records how every
mutating HTTP route was checked against this table.

## Actor attribution

The actor is `Auth.AuditActor(r)`: the authenticated requester, or
`auth-disabled` when authentication is turned off (non-production only).
Unattended paths use `webhook`, `scheduler` or `system`. With authentication
enabled and no identity, the actor is empty and Class A operations are
refused rather than recorded unattributed. The configured panel
administrator name (`Auth.Username`) is never used as an actor; a test
enforces this.
