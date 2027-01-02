# StePanel Code Organization

## Current Structure

Verified against the tree on 2027-01-01. Four binaries are built from
`cmd/`:

- `cmd/stepanel` — the panel and worker; a thin `main` that calls into the
  root package
- `cmd/stepanel-root` — the root broker
- `cmd/stepanelctl` — the operator and automation CLI for the authenticated
  API, including state-changing workflows that create durable jobs
- `cmd/stepanel-evidence` — prints which release workflows ran on a commit; used
  by CI and not installed on hosts

### Root package (`package stepanel`, 163 non-test files)

The root package holds the HTTP application, its handlers, and workflow
orchestration:

- **Bootstrap and configuration**: `main.go` (startup, subcommands),
  `http_routes.go` (the route table), `routes.go` (proxy route state),
  `config.go`, `assets.go`, `version.go`, `helpers.go`, `setup.go` (guided
  setup command), `api_errors.go` (client-safe error responses),
  `http_middleware.go` (request logging, method and concurrency limits, JSON
  helpers, normalized API errors), `change_preview.go` (preview tokens),
  `installation_progress.go`, `upgrade_drain.go`
- **Authentication and accounts**: `auth.go`, `accounts.go` (account model
  aliases and the administrator accounts endpoint), `account_store.go`
  (aliases for the store in `internal/accounts`), `account_self_service.go`
  (invitation acceptance and customer credential endpoints),
  `account_management.go`, `account_activity.go`, `api_tokens.go` (token
  endpoints and aliases for the store in `internal/apitokens`),
  `api_token_limiter.go`, `tenancy.go`
- **AI agent connections** ([CLAUDE_INTEGRATION.md](CLAUDE_INTEGRATION.md)):
  `agent_oauth.go` (OAuth endpoints, consent page, connection management) and
  `agent_mcp.go` (the `/mcp` endpoint and its tools, dispatched in process
  through the panel's own routes)
- **Hosting accounts and the customer panel** ([ADR-0007](adr/0007-home-account-layout.md)):
  `hosting_accounts.go` (account users and site placement), `site_location.go`
  (where a site lives), `account_hosting.go` (account summary API),
  `customer_panel.go` (`/panel`), `site_files.go` (file manager API)
- **Sites and routing**: `sites.go`, `site_lifecycle.go`,
  `site_lifecycle_journal.go`, `site_lock.go`,
  `site_creation.go` (the `POST /api/sites` handler), `site_creation_job.go`
  (the `site.create` job), `site_creation_wordpress.go`, `site_templates.go`,
  `site_creation_deployment.go`, `site_operations.go`, `site_manager_bridge.go`,
  `site_operation_service.go`, `site_suspension.go` (ADR-0008),
  `site_diagnostics.go`, `site_runtime_metrics.go`, `site_cache.go`,
  `site_usage.go`, `domain_claims.go`, `domain_connection.go` (readiness),
  `domain_visitor_reconciler.go`, `visitor_confirmation_lifecycle.go`,
  `route_identity.go`, `caddy_cache.go`,
  `certificates.go`, `node_proxy.go`, `staging.go`, `staging_cleanup.go`,
  `staging_promotion.go`,
  `htaccess.go`
- **Backups and recovery**: `backups.go`, `internal/backup` (archive
  encryption, backup naming and per-site layout, tree validation, staging
  locks and cleanup, per-site retention and tombstoned deletion),
  `backup_restore.go`, `backup_restore_validation.go`, `backup_retention.go`
  (bridges to `internal/backup` retention),
  `backup_schedule.go`, `offsite.go`, `recovery.go`, `recovery_status.go`,
  `dr.go`, `retention.go`, `startup_recovery.go`, `startup_barrier.go`
  (cross-process startup recovery barrier), `startup_reconcile.go`,
  `recovery_proof_wordpress.go` (WordPress restore proof),
  `recovery_proof_command.go`, `backup_layout.go`, `offsite_object_lock.go`
- **Migrations and imports**: `cpmove.go` (cPanel inspection and restore),
  `cpmove_report.go` (migration report model and evidence builders),
  `cpmove_host_steps.go` (mail, SQL, archive, and tree-copy restore steps),
  `cpmove_domains.go` (addon and subdomain sites), `cpmove_plan.go`,
  `cpmove_uploads.go` (resumable uploads), `importer.go`, `wpress.go`,
  `wordpress.go`, `wordpress_maintenance.go`, `wpcli.go`, `migration_scan.go`,
  `doctor.go`, `upload_admission.go`
- **Deployments and runtimes**: `deployments.go`, `git_deploy.go` (Git
  deploys, rollback, and release retention), `git_webhook.go` (webhook
  replay cache, signatures, configuration, and receiver),
  `webhook_secrets.go`, `git_keys.go`, `release_digest.go` (rollback content
  checks), `release_pipeline.go`, `release_activation_journal.go`,
  `app_activation_journal.go`,
  `node_deployment.go`, `node_tooling.go`, `apps.go`, `app_ports.go`, `workers.go`, `runner.go`,
  `container.go`, `php.go`, `python.go`, `composer.go`, `environment.go`,
  `redis.go`, `resource.go`, `resources.go`
- **Jobs and tasks**: `jobs.go` (durable queue, claims, persistence),
  `jobs_worker.go` (worker loop and leases), `jobs_payload_seal.go`
  (payload encryption and re-sealing), `durable_job_handlers.go` (worker
  handlers and dispatch), `jobs_http.go` (job status, list, and event
  stream endpoints), `tasks.go`, `task_webhook.go`,
  `event_streams.go`
- **Databases**: `database.go`, `database_operations.go`,
  `database_restore_capacity.go`, `mysql_client.go`
- **Control plane state**: `controlplane.go`, `state_persistence.go`,
  `state_file.go`, `keyed_rows.go` and `reflect_rows.go` (relational row
  stores), relational stores (`environment_table.go`,
  `flat_state_tables.go`, `domain_claims_table.go`, `resource_profiles_table.go`,
  `routes_table.go`, `site_access_table.go`, `tasks_table.go`),
  `sqlite_immediate.go`, `lock_reclaim.go`,
  `metadata_cache.go`, `encryption_format.go` (aliases for
  `internal/encryptionformat`)
- **Security and audit**: `security.go`, `security_center.go`,
  `security_headers.go`, `malware.go`, `audit_events.go`, `audit_outbox.go`,
  `audit_checkpoint_jobs.go`, `audit_contract.go` (see
  [AUDIT_CONTRACT.md](AUDIT_CONTRACT.md))
- **Operations and observability**: `health.go`, `capabilities.go`, `logs.go`,
  `metrics.go`, `services.go`, `support_bundle.go`, `failure_injection.go`,
  `operator_notifications.go` (failure alert outbox),
  `operator_notifications_http.go`
- **Infrastructure integrations**: `cloud.go`, `cloud_linode.go`, `dns.go`, `dns_desired.go`,
  `ssh_access.go`, `ssh_inventory.go`

### Internal packages (`internal/`)

| Package | Responsibility |
|---------|----------------|
| `accounts` | Hosting accounts: built-in plans, account records and public summaries, tenant and role rules, validation, and the account store (site assignments, invitations, sealed TOTP seeds, recovery codes, relational persistence with cross-process conflict detection) |
| `apitokens` | API token store: hashed bearer secrets, scopes, expiry and revocation, AI agent access tokens tied to their connection, and sealed idempotent create/revoke results |
| `archivesafe` | The single policy for reading untrusted archives: format detection, entry-type rules, path normalization, confined extraction |
| `audit` | HMAC-chained audit logger, audit levels and handlers |
| `auth` | Authentication policy independent of the HTTP assembly: login rate limiting, legacy token deprecation |
| `backup` | Backup manifest, result, and restore request types; backup layout, staging locks, stage cleanup, and per-site retention |
| `configdrift` | Result of the root configuration drift check |
| `deployment` | Durable deployment-history state |
| `diagnostics` | Shared contracts for consistent diagnostic observations |
| `doctor` | Server inventory types and analysis for the migration doctor |
| `encryptionformat` | Per-store record of the context-bound secret format migration (`encryption_formats`) |
| `evidence` | Release workflow results and gate status for an exact commit |
| `domainname` | The single host-name validator and IDNA policy |
| `htaccess` | Translation of the supported Apache `.htaccess` subset into Caddy directives (the migration handler remains in the root `htaccess.go`) |
| `helper` | Bounded subprocess execution (`RunCapped`), safe paths, atomic writes, process locks |
| `http` | Route-class HTTP timeout configuration, including the event-stream class |
| `importer` | Archive analysis and extraction for generic archive imports |
| `jobs` | Concurrency primitives for asynchronous work |
| `mcp` | Stateless Model Context Protocol server over Streamable HTTP (JSON-RPC handling, version negotiation, tool listing and calls) |
| `metadata` | SQLite indexes for backups (including offsite state) and tasks |
| `migration` | Versioned control-plane schema migrations |
| `oauth` | OAuth 2.1 authorization server pieces for AI agents: PKCE, redirect URI rules, scopes, discovery metadata, client ID metadata documents, and the store for clients, codes, grants and refresh tokens |
| `operations` | Durable distributed locks shared by host operations |
| `operatoralerts` | Validation of alert settings, shared by setup and runtime |
| `password` | Shared password constraints |
| `recovery` | Restore rehearsal history and per-site recovery assessment |
| `rootbroker` | Root broker: typed requests, validation, helper schema, scheduler, journals, and the client |
| `secretbox` | Context-bound sealing of small secrets at rest (environment secrets, MFA seeds, durable job payloads) |
| `safehttp` | Outbound HTTP policy (public destinations only) |
| `session` | Durable, revocable session registry |
| `setup` | Guided first-time setup |
| `sitefiles` | Customer file manager: document-root path rules, listing format, the `Store` interface and its development implementation |
| `siteidentity` | The Go definition of a site's Unix identity |
| `sitelayout` | Hosting-account identities and site placements in `/home/<user>` (ADR-0007) |
| `sitelifecycle` | Site lifecycle orchestration as domain logic, independent of HTTP (currently termination) |
| `sites` | Site lifecycle filesystem primitive (`SiteManager`) |
| `sqliteutil` | SQLite safety limits shared by the panel and the broker |
| `startup` | Startup phase timeline |
| `state` | Durability primitives for control-plane state stores |
| `testing` | Failure-injection helpers for recovery tests |
| `upload` | Single-pass multipart archive staging (hash, size limit, in-flight free-space checks) |
| `usage` | Bounded site filesystem usage measurement |

### Privileged helpers

Root-owned helper scripts live in `deploy/integrations/stepanel-*` and are
installed to `/usr/local/sbin`. In production the panel never runs them
directly: it sends requests to `stepanel-root` over a peer-authorized Unix
socket, and the broker validates each request before running a helper. See
[ROOT_BROKER_INTEGRATION.md](ROOT_BROKER_INTEGRATION.md).

### Placement guidance

If a file touches root, the database, and HTTP handlers, it stays in the root
package for now. Logic that does not depend on the HTTP layer belongs in an
`internal/` package with its own tests.

## Refactoring direction

The root package is already importable (`package stepanel`) and the binaries
are thin wrappers in `cmd/`. Further extraction is incremental: when a domain
is touched, its logic moves into an `internal/` package behind an interface,
while HTTP handlers stay in the root package for now. See
[ADR 0005](adr/0005-incremental-go-package-boundaries.md) and the
"Package Refactoring Strategy" section of [CLAUDE.md](../CLAUDE.md).

## Guidelines for New Code

1. **New domain logic?** → An `internal/` package with its own tests
2. **HTTP handlers?** → Root package
3. **Shared utilities?** → `internal/helper` or another `internal/` package
4. **Privileged host work?** → A typed request in `internal/rootbroker`

## Related Documents

- [ARCHITECTURE.md](ARCHITECTURE.md) - System design and components
- [ROOT_BROKER_INTEGRATION.md](ROOT_BROKER_INTEGRATION.md) - Privilege separation and the typed broker
- [adr/](adr/) - Architecture decision records
