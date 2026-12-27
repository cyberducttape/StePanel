# StePanel Project Status

**Released version:** v0.7.0 (Operator Beta)
**Branch:** `main` carries unreleased work on top of v0.7.0
**Production decision:** **NO-GO** for v1.0
**Last reviewed:** 2026-12-27

This page is a short summary. It does not approve releases and does not
repeat details kept elsewhere. Production remains **NO-GO**.

As of 2026-12-27 02:21 UTC, `main` is `26b3bc54`. PR #170 merged after its
required test, analysis, race, UI, and CodeQL checks passed. It adds guarded
Apache recovery after a clean daemon exit and rejects an undersized
PHP-FPM-boundary profile before guest setup. No exact-source release evidence
has been generated for `26b3bc54`; production remains **NO-GO**.

Current-source installed-host checks are underway. The push-triggered install
smoke (52043181621) covers Ubuntu 24.04/Caddy only. The full six-host
installation matrix (52044086936) is queued on `26b3bc54`. The N-1 upgrade
matrix (52043584427) has started on the same commit. It covers v0.6.0 and
v0.7.0 container and QEMU cases, including interrupted migration. None of
these matrix runs has a result yet.

The small Apache capacity run (52041169580) is still active on the merged PR
#170 tree with a 180-second window. The 500-site Apache capacity run
(52043042606) is pending behind it, configured for 600 seconds. The small run
is not 500-site certification. A previous 500-site Apache run failed after
`httpd.service` became inactive during a graceful reload; the cause of that
exit remains unestablished. PR #170 adds service recovery, but the capacity
gate stays open until the large run passes.

The ext4 quota run (52034673178) remains active on product-equivalent source
`78e0feb7`; an exact-current-main ext4 run (52043181631) is pending. The XFS
quota run (52027130030) passed on `31e04283`, including concurrent project
quota enforcement and account operations, but is not exact-current-source
evidence. The Ubuntu 24.04/Caddy installed-host smoke (52034673262) passed on
`78e0feb7`, including account interruption and concurrency, application
lifecycle, and one WordPress HTTPS/database recovery proof (6,222 ms). That
single disposable-container run does not close repeated recovery or quota
gates. See the [authoritative gate tracker](./V1_PRODUCTION_GATES.md) for
scope and limits.

The repository production gate record from 2026-12-21 is on source
`7f8ea47f`; it is historical. Current hosted results and remaining release
gates are tracked in the
[authoritative gate tracker](./V1_PRODUCTION_GATES.md). Production remains
**NO-GO**.

## Where to find what

| Question | Authoritative document |
| --- | --- |
| Can this source be released? | [V1_PRODUCTION_GATES.md](./V1_PRODUCTION_GATES.md), the only release-gate document |
| What evidence exists for an exact commit? | The [Release evidence workflow](https://github.com/cyberducttape/StePanel/actions/workflows/evidence.yml), or `go run ./cmd/stepanel-evidence --commit <rev>` |
| What work remains, in what order? | [DEVELOPMENT_PLAN.md](../DEVELOPMENT_PLAN.md) |
| What happened recently, with results? | [PROGRESS.md](../PROGRESS.md) and the `[Unreleased]` section of [CHANGELOG.md](../CHANGELOG.md) |
| Which features exist, and at what status? | [FEATURES.md](./FEATURES.md) |
| Where is the product going after 1.0? | [ROADMAP.md](./ROADMAP.md) |
| What can a deployment rely on today? | [PRODUCTION_READINESS.md](./PRODUCTION_READINESS.md) |
| Dated host and recovery evidence | [lab-results/](./lab-results/); older hand-written snapshots are in [the evidence history](./archive/EVIDENCE_HISTORY.md) |

## Summary

StePanel v0.7.0 is suitable for controlled single-host deployments run by
experienced operators. The feature set for a single-host, operator-managed
PHP/WordPress product is in place; what blocks 1.0 is evidence that it
recovers from real host failures, repeatedly, on the supported matrix. The
open P0 work is repeated installed-host recovery cohorts, application
recovery certification, proven alert delivery, a measured capacity envelope,
and upgrade/rollback certification (milestones M1–M5 in the development
plan).

Exact-source N-1 testing on 2026-12-18 passed all eight v0.6.0/v0.7.0
container and QEMU upgrade cases on `a2db4b17`, including interrupted
filesystem migration, rollback to the prior release, and a second upgrade.
The Ubuntu 24.04 Caddy installation smoke also passed its WordPress recovery
proof. These improve upgrade evidence but do not close repeated recovery,
public DNS/trusted HTTPS/external login, production backup and rollback, or
capacity gates. The complete results and limits are in the
[current-source follow-up](./lab-results/2026-12-18-stabilization-followup-a2db4b17.md)
and the [authoritative gate tracker](./V1_PRODUCTION_GATES.md); production
remains **NO-GO**.

On `c88d39ca`, exact-head CI, CodeQL, and documentation checks passed. The
commit adds a commit-pinned, checksummed and attested Edge bootstrap artifact.
The Edge workflow published it; its checksum, provenance identity, archive
contents, and embedded source SHA were independently verified. Its installed-
host and N-1 runs were superseded before completion by the diagnostics update
on `058a3f50`; current-source runs are tracked separately in CI. These c88
results do not add current-source installation or upgrade evidence.
See the [current-source report](./lab-results/2026-12-18-bootstrap-provenance-c88d39ca.md).

Since 2026-11-20 the tenant isolation model changed substantially: one
systemd sandbox for every unit that runs tenant code, account-nested
resource slices, dedicated PHP-FPM masters for hard-limit plans, root-only
PHP profiles, nftables routing of application ports to their own unit, and
separation of site environment variables from root unit hooks. Two
external reviews on 2026-11-28 and 2026-11-29 drove most of it; see
[the review response](./lab-results/2026-11-28-external-review-response.md).
StePanel is still not a security boundary between mutually hostile tenants
(see [THREAT_MODEL.md](./THREAT_MODEL.md)).

## Deployment classification

**Current:** Operator Beta
**Target for v1.0:** Single-host production

| Classification | When ready | Notes |
|----------------|-----------|-------|
| **Development** | ✅ Now | Local development, full feature set |
| **Operator Beta** | ✅ Now (v0.7.0) | Single-host deployment; operator expertise required |
| **Single-host production** | When every P0 gate in V1_PRODUCTION_GATES.md closes | Requires repeated real-host recovery evidence |
| **Multi-tenant production** | v2.0+ | Tenant roles and host resource envelopes exist; requires audit segregation, an HA datastore, and cross-host job routing |

## Known limitations (Operator Beta)

### Single-host constraints

- **No active-active HA:** durable jobs are tied to the local database; there
  is no cross-host failover.
- **No backup HA:** scheduled backups can require an offsite copy, but there
  is no automatic failover to a standby host.
- **Downtime on upgrade:** upgrades restart the panel; there is no canary or
  rolling deployment.
- **Single point of failure:** all control-plane data is on one host.

### Not ready for

- **Multi-tenant SaaS:** requires audit segregation, an HA datastore,
  cross-host job routing, and a hostile-workload isolation boundary.
- **High availability:** no stateless API, shared session store, or
  cross-region replication.
- **Automated recovery:** restore rehearsals run automatically, but
  restoring a production site is an operator action; there is no
  auto-remediation.
- **Enterprise SLAs:** SLA tracking and escalation routing are not
  implemented.

## Site lifecycle workflows

| Workflow | Status | Notes |
|----------|--------|-------|
| **cpmove import** | ✅ Implemented and recovery-tested | Journaled activation; exportable migration evidence |
| **WPress import** | ✅ Implemented; certification pending | Serialized-safe prefix conversion |
| **Generic archive import** | ✅ Implemented | Optional automated database restore |
| **Git deployment** | ✅ Implemented and recovery-tested | Atomic activation and rollback |
| **Backup restore** | ✅ Implemented | Files, databases, and restore to staging |
| **New WordPress site** | ✅ Beta | Durable job with database, HTTPS route, first verified backup, and daily schedule |
| **WordPress staging promotion** | ✅ Beta | Previewed; promotes into a new database and keeps the previous one |

Imports, deployments, restores, and promotions stage work in a private
directory under a recovery journal and roll back before production
activation when a step fails.
