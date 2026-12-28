# StePanel Project Status

**Released version:** v0.7.0 (Operator Beta)
**Branch:** `main` carries unreleased work on top of v0.7.0
**Production decision:** **NO-GO** for v1.0
**Last reviewed:** 2026-12-28

This page is a short summary. It does not approve releases and does not
repeat details kept elsewhere. Production remains **NO-GO**.

As of 2026-12-28 19:52 UTC, `main` is `62cc9c85` (PR #191). PR #189 adds
separate route preview and apply measurements and merged after its Go, UI,
docs, CodeQL, and sharded race checks passed. Its 500-site Rocky/Apache
capacity run
[52313906070](https://github.com/cyberducttape/StePanel/actions/runs/52313906070)
failed while applying route 176. The panel returned HTTP 503 because the
Apache probe treated systemd's transient `ActiveState=reloading` as a service
failure. Apache remained active with the same MainPID, no restart, a valid
configuration, and prior routes in place. PR #191 merged after its hosted
test, UI, docs, CodeQL, and race checks passed. It waits through the bounded
transition and resets route stability observations. Its exact-head 500-site
Rocky/Apache rerun is running as
[52363165381](https://github.com/cyberducttape/StePanel/actions/runs/52363165381);
no capacity result is available yet.
See the
[failure analysis](./lab-results/2026-12-28-capacity-large-apache-52313906070.md).
An earlier candidate run, [52321442394](https://github.com/cyberducttape/StePanel/actions/runs/52321442394),
reproduced the same false-negative at site 26: systemd reported `reloading`
while Apache retained its PID, listener, and valid configuration. This is
corroborating evidence for PR #191's fix, not a second capacity measurement;
see its [run report](./lab-results/2026-12-28-capacity-large-apache-52321442394.md).
The older clean-exit failure in [52013737607](https://github.com/cyberducttape/StePanel/actions/runs/52013737607)
is now traced to the distribution `ExecReload` racing with an already-exited
Apache MainPID: the helper attempted to start a daemon, systemd killed it,
and the unit stayed inactive. The reason the original MainPID exited cleanly
is still unknown. PR #191 avoids that ExecReload path and fails closed if the
tracked process is gone; see the
[failure report](./lab-results/2026-12-26-capacity-large-apache-52013737607.md).
PR #188's fenced scheduled-task reconciliation and PR #191's Apache
systemd-directed graceful signal are merged. PR #191 passed test, UI, docs,
CodeQL, and race checks. The exact-head KVM capacity run
[52363165381](https://github.com/cyberducttape/StePanel/actions/runs/52363165381)
is running. PR #190's CodeQL and docs passed; test and race are running, while
UI passed. PR #192's test, UI, docs, and CodeQL passed and race is running; this
documentation update triggers a new PR check run. PR #193 adds a Python
deployment/restart overlap regression; CodeQL passed, CI is running, and the
exact-head six-host install run
[52367522297](https://github.com/cyberducttape/StePanel/actions/runs/52367522297)
is queued. Auto-merge is enabled on the open PRs.

On `c732eea4`, main CI integration
[52312713669](https://github.com/cyberducttape/StePanel/actions/runs/52312713669),
CodeQL
[52312713614](https://github.com/cyberducttape/StePanel/actions/runs/52312713614),
and Documentation
[52312713635](https://github.com/cyberducttape/StePanel/actions/runs/52312713635)
passed. The single-host install run
[52312713969](https://github.com/cyberducttape/StePanel/actions/runs/52312713969)
was cancelled when the new main push started another install run; it is not a
pass. The replacement install run
[52336705896](https://github.com/cyberducttape/StePanel/actions/runs/52336705896)
and exact-source release evidence
[52336715742](https://github.com/cyberducttape/StePanel/actions/runs/52336715742)
are pending. The quota run
[52312713641](https://github.com/cyberducttape/StePanel/actions/runs/52312713641)
is pending with no jobs. Full install, quota, N-1, capacity, and release gates
remain open.

For prior main `b0fb3dd9`, CI integration
[52336705825](https://github.com/cyberducttape/StePanel/actions/runs/52336705825),
CodeQL
[52336705858](https://github.com/cyberducttape/StePanel/actions/runs/52336705858),
and Documentation
[52336705795](https://github.com/cyberducttape/StePanel/actions/runs/52336705795)
were queued before PR #191 merged. On current main `62cc9c85`, CI integration
[52372813346](https://github.com/cyberducttape/StePanel/actions/runs/52372813346),
CodeQL
[52372813402](https://github.com/cyberducttape/StePanel/actions/runs/52372813402),
documentation
[52372813418](https://github.com/cyberducttape/StePanel/actions/runs/52372813418),
six-host installation
[52372813532](https://github.com/cyberducttape/StePanel/actions/runs/52372813532),
and exact-source release evidence
[52372876587](https://github.com/cyberducttape/StePanel/actions/runs/52372876587)
are queued. Local `make check` and four-shard `make test-race` passed on
`b0fb3dd9` with the pinned Go 1.26.12 toolchain. `make release-check` also
passes, including the single-build draft publication, artifact byte-check,
and stable-channel gate contracts. These local checks do not replace hosted
or installed-host evidence; stable release remains blocked by the recorded
production NO-GO decision.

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
