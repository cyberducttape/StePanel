# StePanel Project Status

**Released version:** v0.7.0 (Operator Beta)
**Branch:** `main` carries unreleased work on top of v0.7.0
**Production decision:** **NO-GO** for v1.0
**Last reviewed:** 2026-12-26

This page is a short summary. It does not approve releases and does not
repeat details kept elsewhere.

The latest six-host installation matrix passed on product source `4079019e`
(all six Ubuntu/AlmaLinux/Rocky × Apache/Caddy combinations). Its account
interruption and concurrent account-operation checks passed on every host.
The current `main` commit is `953d8a45`. PR #159's code tree passed required
test, CodeQL, race, and UI checks before merge. CI integration on parent
`c4b0bbda` failed on a wall-clock-sensitive notification retry assertion.
PR #163 rounds retry deadlines up and removes the test's live-clock race; its
targeted tests passed 100 consecutive local runs, the complete
operator-notification test group passed locally, and it merged after all
required checks passed. The Ubuntu 24.04/Caddy
installed-host smoke on product source `10d62e63` passed one recovery
iteration, including 22 SIGKILL account interruptions, concurrent account
operations, and a WordPress HTTPS/database recovery proof (6,107 ms RTO).
That disposable container did not provide project-quota, nftables, or
`+BPF_FRAMEWORK` evidence. The XFS quota job passed on code-equivalent source
`4079019e`, including concurrent ENOSPC attribution and account lifecycle
checks. The Caddy 500-site capacity run on `4079019e` has now passed one
ten-minute measured interval: 68,491 site requests with no failures, 9/9
PHP-FPM idle-boundary cycles, and no saturated pools. Minimum reported
available memory was 6,252 MiB; `systemd-cgtop` sampled the PHP-FPM cgroup at
about 1.7 GiB with 617 children. Summed per-process RSS counts shared pages
multiple times and is not unique memory use. Panel restart recovered
readiness in 3.3 seconds; admin and customer probes failed only inside that
deliberate restart window. Repeated/current-head validation remains open.
The first Apache 500-site attempts stopped before scale-out: the first used
HTTPS against the lab's HTTP-only Apache setup. The next exposed a profiler
bug decoding Apache's chunked JSON response. PR #159 fixed the parser and
merged after all required checks passed. Its replacement small Apache
validation passed; that precheck is not 500-site capacity certification.
PR #164 merged as `de5f7015` after its test, UI, docs, CodeQL, Go analysis, and
race checks passed. It adds optional 100- and 250-site capacity runs and
strengthens concurrent quota free-space validation. The 100-site Apache KVM
profile passed with 2.89 million site requests and zero failures, 4,457
confirmed database writes with no errors, and 9/9 idle-boundary cycles. Its
500-site Caddy repeat remains active. The 250-site Apache and 500-site Apache
profiles failed before measurement when `httpd` became inactive during a
graceful reload; diagnostics and the follow-up are in the gate tracker.
See the
[authoritative gate tracker](./V1_PRODUCTION_GATES.md) for run IDs, scope,
and limits. Production remains **NO-GO**.

On current `main`, the default Ubuntu 24.04/Caddy installed-host smoke
[52013244524](https://github.com/cyberducttape/StePanel/actions/runs/52013244524)
passed its account interruption/concurrency checks, application lifecycle,
and one recovery-matrix iteration. Its disposable container did not provide
project-quota, nftables, or `+BPF_FRAMEWORK` evidence. The exact-current-main
six-host install matrix [52016575481](https://github.com/cyberducttape/StePanel/actions/runs/52016575481)
passed all six hosts. The exact-source N-1 matrix
[52016546263](https://github.com/cyberducttape/StePanel/actions/runs/52016546263)
passed all eight v0.6.0/v0.7.0 container and QEMU cases, including guest-loss
filesystem migration.
The 20-repeat recovery cohort
[52017571959](https://github.com/cyberducttape/StePanel/actions/runs/52017571959)
has all six host jobs active in its first repetition. Fresh ext4 and XFS quota runs
[52013244494](https://github.com/cyberducttape/StePanel/actions/runs/52013244494)
and [52015768824](https://github.com/cyberducttape/StePanel/actions/runs/52015768824)
are still running. Apache runs [52009590239](https://github.com/cyberducttape/StePanel/actions/runs/52009590239)
and [52013737607](https://github.com/cyberducttape/StePanel/actions/runs/52013737607)
failed before the measured workload: `systemctl reload httpd` exited successfully
while the unit became inactive, then the next route failed with HTTP 503. PR
[#167](https://github.com/cyberducttape/StePanel/pull/167) adds a guarded
post-reload liveness check and recovery; its exact-source 500-site Apache rerun
[52022757990](https://github.com/cyberducttape/StePanel/actions/runs/52022757990)
is queued. The full local repository production gate
passed on the code tree in `main`, including Go tests, all coverage floors,
race suites, recovery drills, and mixed load. It explicitly does not close
real-host quota, power-loss, distro, or capacity gates.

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
