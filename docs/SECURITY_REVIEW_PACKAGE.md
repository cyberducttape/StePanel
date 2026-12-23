# Independent security review package

This document prepares the independent security review that the
[production gates](./V1_PRODUCTION_GATES.md) require. It tells a reviewer
what StePanel promises, where the trust boundaries are, which code to read
first, and what automated analysis has already been done, so review time is
spent on attack paths rather than orientation. It is not a review and makes
no claim that one has happened.

**Prepared:** 2026-12-03 against `main` at `8f806992`; Python port reservation (BUG-01), runtime-version reuse (BUG-03), and bounded package-command diagnostics (PERF-03) are fixed in this source. The prior CI run [47034043853](https://github.com/cyberducttape/StePanel/actions/runs/47034043853) found and failed on a ShellCheck source-declaration omission in the installed smoke script; `8f806992` adds that declaration. Exact-source CI [47036784554](https://github.com/cyberducttape/StePanel/actions/runs/47036784554) and the Ubuntu installed-host smoke [47036784537](https://github.com/cyberducttape/StePanel/actions/runs/47036784537) are pending. Prior review notes are retained below (see [changes since](#changes-since-the-first-preparation)).

## What is promised

StePanel is an operator-managed, single-host PHP/WordPress panel. Its
security promise is limited to that scope:

- A customer account can read and change only its own sites, files,
  databases, backups and settings.
- Tenant-controlled code and data never run as the panel's `stepanel`
  account or as root (the [central invariant](./THREAT_MODEL.md#the-central-invariant)).
- Every privileged host change goes through a typed request to the root
  broker or a fixed helper; there is no generic command channel
  ([ADR-0002](./adr/0002-privileged-helper-boundaries.md)).
- High-impact operations leave a tamper-evident, durably recorded audit trail
  ([audit contract](./AUDIT_CONTRACT.md)).
- Secrets at rest are sealed and bound to their record; master keys are
  rotatable ([encryption keys](./ENCRYPTION_KEYS.md)).

Explicitly out of scope: hostile multi-tenant isolation beyond Unix users on
one kernel, high availability, and a compromised administrator (see
[residual risks](./THREAT_MODEL.md#residual-risks)).

## Where to look first

Ordered by the damage a flaw would do.

| Boundary | Entry points | Key code |
| --- | --- | --- |
| Panel → root broker | 97 typed request kinds over a Unix socket authorized by peer UID/GID | `cmd/stepanel-root/main.go` (`authorizePeerCredential`), `internal/rootbroker/broker.go`, `internal/rootbroker/validator.go` |
| Root helpers | 21 scripts run as root from the broker or root timers | `deploy/integrations/stepanel-*` (start with `stepanel-filectl`, `stepanel-sitectl`, `stepanel-userctl`, `stepanel-dbctl`, `stepanel-gitctl`) |
| Browser and API → panel | 138 routes; sessions, CSRF, scoped API tokens, tenant authorization | `http_routes.go`, `auth.go`, `tenancy.go`, `api_tokens.go`, `csrf_protection_test.go` |
| Untrusted archives and dumps | cPanel, WPress, tar/zip imports; SQL dumps loaded into shadow databases | `internal/archivesafe`, `internal/importer`, `cpmove.go`, `cpmove_host_steps.go`, `wpress.go`, `stepanel-dbctl restore-dump` |
| Tenant filesystem | File manager, restores, rollback copies through descriptor-rooted operations | `site_files.go`, `internal/sitefiles`, `stepanel-filectl` |
| Outbound requests | Archive URLs, webhooks; public destinations only, checked at connect time | `internal/safehttp` |
| Tenant code egress | Site PHP-FPM, Node/Python apps and scheduled tasks denied private, shared and link-local networks by systemd IP filtering | `deploy/lib/install-tenant-egress.sh`, `install.sh` (PHP-FPM drop-in), `stepanel-appctl` (`tenant_egress_policy`), `deploy/lab/tenant-egress-smoke.sh` |
| Offsite storage | rclone uploads and restores; optional S3 Object Lock proof run with the panel's own credentials | `offsite.go` (`downloadOffsiteObjectLimit`), `offsite_object_lock.go`, `capabilities.go` |
| Secrets and audit | Sealed secrets, key rotation, audit hash chain and checkpoints | `internal/secretbox`, `internal/audit`, `audit_contract.go`, `audit_outbox.go` |

Suggested attack hypotheses:

1. Make the broker or a helper act on another tenant's path (symlink races,
   `..`, bind views, placement records).
2. Get tenant code to run as `stepanel` (WP-CLI, Composer, Git hooks, build
   scripts, PHP-FPM pool configuration).
3. Cross tenants through the API: object IDs in jobs, backups, tokens,
   members, file paths, or a token whose scope or owner changed.
4. Escape archive extraction or SQL restore (definers, triggers, `LOAD DATA`,
   client commands, `psql` meta-commands).
5. Reach an internal address through a webhook or archive URL (DNS
   rebinding, redirects, IPv6 forms).
6. Make a Class A operation happen without its audit intent, or rewrite
   audit history.
7. Reach a private address or cloud metadata from tenant code: an address
   form or protocol the IPAddressDeny ranges miss, a path the allow list
   (loopback, resolvers, `STEPANEL_TENANT_EGRESS_ALLOW`) opens too wide, or
   a tenant process outside the units that carry the policy.
8. Make a restore accept attacker-controlled offsite objects: oversized or
   replaced objects between the stat and the stream, a missing signature
   that strict verification should reject.
9. Find a name derived from a site, account, worker or task name that does
   not identify its owner. Site names may contain `-` and `_`; the internal
   audits below found application manifests, systemd units and slices that
   collided across tenants this way. Look for more: files, units, locks,
   database and Unix names, cgroup paths, and globs over any of them.
10. Get a customer to change state that is documented as administrator-only
    or fail-closed (the Redis allocation gate had regressed this way).

## Automated analysis already done

| Tool | Result |
| --- | --- |
| `go vet`, `staticcheck@2026.1` | Clean (CI) |
| `govulncheck` | No vulnerabilities (CI and local, 2026-11-24) |
| CodeQL | No open alerts on recent `main` runs |
| `shellcheck -S warning` | Clean apart from variables set by sourced helpers |
| Fuzzing | `FuzzSafeUser`, backup-name and database-identifier fuzzers, plus the scheduled Security fuzzing workflow |
| `gosec v2.22.4` (2026-11-25) | 351 findings, triaged below |
| `semgrep` (`p/golang`, `p/gosec`, `p/secrets`, 2026-11-25) | 12 findings, all overlapping the gosec triage; no secrets |

Triage of the static analysis:

- **Fixed:** `markDelivered` named SQL columns from a channel string without
  the allowlist `recordFailure` had (internal callers only; `defd0db2`).
- **False positives, verified:** SQL built only from constant predicates,
  placeholder lists, schema migration column names or integers (`jobs.go`,
  `git_webhook.go`, `internal/sqliteutil`, `cmd/stepanel-root`); weak random
  used only for stream jitter (`jobs_http.go`); per-chunk backup nonces under a
  per-backup derived key (`internal/backup/encryption.go`); a bounded tar
  read during backup verification (`backups.go`); the HTTP server's
  `ReadHeaderTimeout`, set after the struct literal (`main.go`); cookie flags
  (`Secure` follows the transport; the CSRF cookie is readable by design for
  the double-submit check); SHA-1 only where TOTP (RFC 6238) requires it.
- **Expected by design:** variable file paths (`G304`) and subprocesses
  (`G204`) in a panel that manages files and runs fixed helpers; each path is
  validated by the callers listed above. Integer conversions (`G115`) were
  read for untrusted sizes; archive sizes are bounded before conversion and a
  negative upload remainder fails closed.
- **Covered elsewhere:** unchecked errors (`G104`) on durable mutations are
  enforced by `TestDurableMutationErrorsAreChecked`; the rest are
  best-effort cleanup.

## Changes since the first preparation

Security-relevant changes on 2026-11-26:

- **Tenant egress policy.** Tenant code cannot reach private, shared or
  link-local ranges (including cloud metadata); proven on an installed Rocky
  Linux 9 host by the KVM drill. Operators open exceptions with
  `STEPANEL_TENANT_EGRESS_ALLOW` (validated before the installer changes
  anything).
- **Offsite restores.** Every download now stats the object with
  `rclone lsjson --stat` and streams it with a byte bound
  (`rclone cat --count`), refusing missing, oversized or short objects and
  leaving no partial file. Before this, restores with real rclone failed
  outright and signed backups lost their signature.
- **Object Lock.** `STEPANEL_OFFSITE_OBJECT_LOCK=1` makes readiness prove
  the panel's credentials cannot delete object versions; verified against a
  live S3 server that enforces Object Lock.
- **Configuration drift.** A root timer compares installer-managed files
  (units, helpers, sudoers, keys) with a manifest and reports changes; it
  runs with only `CAP_DAC_READ_SEARCH` and no network.
- **Control-plane state.** Every startup-bound store moved from whole-object
  JSON blobs to tables with per-row revisions (migrations 33 to 45).
  Environment secrets stay sealed bound to their site and name; key rotation
  forces every sealed value to be rewritten, and a test removes the previous
  key afterwards.
- **Supply chain.** The nvm installer is checksum-verified before it runs,
  and a test requires every shipped HTTPS download to verify a pinned
  SHA-256.

Security-relevant findings on 2026-11-28, from internal audits (not the
independent review):

- [App deployment security audit](./lab-results/2026-11-28-app-deployment-security-audit-6011c7f.md):
  customer Node deployments could proxy any loopback or private backend,
  take other sites' ports, and use an unverified domain; Python deployments
  took any port (all fixed on `main`). A Python deploy could overwrite
  another tenant's Node manifest, port claims raced across sites, and
  deleted sites kept their manifests; these fixes landed on `main` in PR #120,
  which merged PRs #118 and #119.
- [systemd unit and slice naming audit](./lab-results/2026-11-28-systemd-unit-and-slice-naming-audit.md):
  unit names did not identify their site, so deploys, suspension, deletion
  and task kill could act on another tenant's units; slices nested by `-`,
  and hosting-plan account limits were never enforced because systemd
  ignores `Slice=` in a slice unit; customer Redis allocation changes no
  longer failed closed. These fixes are on `main` in PR #120.

The 2026-11-29 external review and its follow-up fixes are recorded in the
[review response](./lab-results/2026-11-28-external-review-response.md).
The changes are present on `main` (including PRs #125 and #127), but the
review response still lists open lifecycle, readiness, and performance
findings. This package remains preparation for an independent review; those
merges and passing automated checks do not constitute one.

## Evidence a reviewer can rerun

- Adversarial cross-tenant tests: `adversarial_test.go`,
  `tenant_isolation_test.go`, `privilege_escalation_test.go`,
  `deploy/lab/tenant-isolation-smoke.sh`.
- Root helper smokes on an installed host: `deploy/lab/filectl-smoke.sh`,
  `deploy/lab/dbctl-client-command-smoke.sh`, `deploy/lab/sitectl-acl-smoke.sh`.
- Installed-host drills: `deploy/lab/local-kvm-certification.sh` (boot,
  install, abrupt loss, ENOSPC, alerts, tenant egress, capacity).
- Live offsite storage: `.github/workflows/offsite-object-lock.yml` (real
  rclone against an S3 server enforcing Object Lock).
- Audit chain verification: `stepanel verify-audit <log>`.

## Reporting

Report findings privately as described in [SECURITY.md](../SECURITY.md).
