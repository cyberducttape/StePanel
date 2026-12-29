# StePanel Project Status

**Released version:** v0.7.0 (Operator Beta)
**Branch:** `main` carries unreleased work on top of v0.7.0
**Production decision:** **NO-GO** for v1.0
**Last reviewed:** 2026-12-28

This page is a short summary. It does not approve releases and does not
repeat details kept elsewhere. Production remains **NO-GO**.

As of 2026-12-28 21:37 UTC, `main` is `835454cc` (PR #194). PR #190 merged
crash-safe scheduled-task publication and verified timer disable/recovery;
PR #191 merged the shared Apache lifecycle fix; PR #193 added Python
deployment/restart overlap coverage; PR #194 fixed recovery of a partially
normalized site-placement stage after broker interruption. Apache's earlier
clean MainPID exit under load remains unexplained. See the [reload failure analysis](./lab-results/2026-12-28-capacity-large-apache-52313906070.md)
and [clean-exit report](./lab-results/2026-12-26-capacity-large-apache-52013737607.md).

Current-main CI [52378833043](https://github.com/cyberducttape/StePanel/actions/runs/52378833043),
CodeQL [52378833136](https://github.com/cyberducttape/StePanel/actions/runs/52378833136),
and documentation [52378833079](https://github.com/cyberducttape/StePanel/actions/runs/52378833079)
passed. Local pinned Go 1.26.12 unit tests and `go vet ./...` passed, as did
the shell-contract target on this source. One full `make check` attempt had a
non-reproducible `test-evaluation-bootstrap.sh` failure; that test passed on
direct rerun and in the subsequent shell-contract run.

Exact-source installed-host evidence on `1d068d2e` remains incomplete. The
six-host install [52379536054](https://github.com/cyberducttape/StePanel/actions/runs/52379536054)
had a confirmed Ubuntu/Caddy failure: broker interruption left a valid,
root-owned staged placement record at mode 0660; account recovery rejected
that safe intermediate mode. PR #194 merged after all required test, race,
UI, analysis, and CodeQL checks passed. The main push smoke
[52389424497](https://github.com/cyberducttape/StePanel/actions/runs/52389424497)
on `835454cc` is running Ubuntu/Caddy; the previous six-host run has
four other hosts passed and two still running, but those do not validate the
merged fix.

The N-1 upgrade/rollback run [52379536328](https://github.com/cyberducttape/StePanel/actions/runs/52379536328)
finished with all eight cases failed. Their logs show post-upgrade reconciliation returning
`task pending inventory failed: exit status 1: invalid site`, holding
`/readyz` at 503 and triggering rollback. The current helper source exempts
`task-pending-list` from site-argument validation, so this points to an
unresolved helper/version handoff during upgrade; it is not yet root-caused.
Do not treat this as the same defect as PR #194. PR #195 adds automatic
runtime recovery for durable application activation journals; it is separate
from this task-inventory failure and remains under required CI.

XFS quota [52379536366](https://github.com/cyberducttape/StePanel/actions/runs/52379536366)
and 500-site Caddy/Apache capacity [52379536138](https://github.com/cyberducttape/StePanel/actions/runs/52379536138),
[52379712460](https://github.com/cyberducttape/StePanel/actions/runs/52379712460)
remain in progress on `1d068d2e`. These results are not certification of
`0b5b0d5b`.

Main branch protection now requires `test`, `Race tests (sharded)`, `ui-e2e`,
and `CodeQL`, with strict up-to-date checks enforced for administrators too.
Open auto-merge PRs are #192 (this gate snapshot) and #195 (runtime application
activation reconciliation). PRs #193 and #194 are merged. PR #195 was rebased
onto `835454cc` and its required checks are queued or running. PR #192 is
up-to-date with main; its required checks are queued or running. Production remains **NO-GO** pending the exact-source
installation, N-1, quota, capacity, external connectivity, and recovery gates.

The XFS failure [52061670121](https://github.com/cyberducttape/StePanel/actions/runs/52061670121)
was a scheduled-task smoke failure, not a quota rejection. Its output records
`systemctl daemon-reload` failing because the message-bus recipient disconnected;
the guest journal records systemd reexecution during `apt-daily-upgrade`
shortly beforehand. XFS project quota enforcement was enabled and `/var/www`
had substantial free space. Treat this as a transient systemd/D-Bus interruption
with durable task recovery under validation in PR #190, not as an XFS quota
product defect or a passing quota run.

The 500-site Caddy capacity run 52254230204 completed on product-equivalent
source `3c0ec4c7`. All 2,002 routes activated, but provisioning took 7,021.6
seconds (0.29 routes/second), a material scalability issue for bulk setup.
During the 600-second workload, site-page traffic had zero errors (p95 121.9
ms baseline and 147.8 ms during two backups), 3,485 database writes were
confirmed, and all nine PHP-FPM idle-boundary probes passed. An intentional
panel and worker restart caused 33 admin/customer probe failures inside its
restart window; none occurred outside it. This is one older-source Caddy run,
not current-main certification or Apache evidence. See the
[reviewed report](./lab-results/2026-12-28-capacity-large-3c0ec4c7.md).

The repository production gate passed locally on earlier candidate product
code, including Go tests, vet, coverage floors, race shards, recovery drills,
benchmarks, mixed load, and Apache lifecycle regressions. That result does not
replace installed-host capacity, exact-head N-1, external connectivity, or
release evidence. Existing six-host, quota, and capacity passes are on older
product-equivalent revisions and are not exact-head certification. Production
remains **NO-GO**. See the [authoritative gate tracker](./V1_PRODUCTION_GATES.md)
for the current run-by-run status.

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
