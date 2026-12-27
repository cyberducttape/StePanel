# StePanel Project Status

**Released version:** v0.7.0 (Operator Beta)
**Branch:** `main` carries unreleased work on top of v0.7.0
**Production decision:** **NO-GO** for v1.0
**Last reviewed:** 2026-12-27

This page is a short summary. It does not approve releases and does not
repeat details kept elsewhere. Production remains **NO-GO**.

As of 2026-12-27 01:58 UTC, `main` is `4a345574`. PR #168 merged the
concurrent quota proof; PR #169 merged the Apache reload-test ShellCheck fix.
Exact-source release evidence for `4a345574` (52038946443) completed NO-GO:
0 executable checks passed, 9 incomplete, 0 failed, and 6 without equivalent
evidence. CI integration (52038621384) is still running. The strict XFS quota
run (52027130030) completed successfully on `31e04283`; its quota, account,
and workflow files are identical to `4a345574`. Both concurrent writers hit
the project quota with XFS `ENOSPC`, and the account concurrency checks passed
with a maximum observed lock wait of 21.8 seconds. The strict ext4 quota run
(52027126918) and the 20-repeat recovery cohort (52017571959) remain active
on older but product-equivalent sources.

The Ubuntu 24.04/Caddy installed-host smoke (52034673262) completed on
`78e0feb7`, product-code-equivalent to `4a345574`. It passed account
interruption and concurrent-operation checks, application lifecycle, and one
WordPress HTTPS/database recovery proof (6,222 ms). The disposable container
does not provide project-quota or nftables evidence; this is one recovery
iteration, not repeated-host certification.

The first Apache KVM rerun (52036467112) completed with installation passing
but capacity failing before measurement: the requested 60-second window was
shorter than the PHP-FPM 60-second idle timeout plus its 2-second margin. PR
#170 now rejects such a duration before guest setup and before capacity-site
provisioning. A new small Apache run at 180 seconds (52041169580) is queued.
It still needs a successful real-host result; the 500-site Apache gate remains
open.

The 500-site Apache run 52022757990 failed before measurement after 500 sites
were provisioned: a later route apply returned HTTP 503 after `httpd.service`
became inactive following a successful graceful reload. The cause of the
daemon exit has not been established. The first small Apache KVM run
(52034171324) caught a smoke-probe bug. Its follow-up (52035427107) confirmed
that Apache stayed stopped but failed because a restart counter changed after
the stop request. PR #170 now checks the stopped state and main PID directly.
The six-host install matrix (52016575481) and N-1 upgrade
matrix (52016546263) passed on `953d8a4`, including all eight v0.6.0/v0.7.0
container and QEMU cases. They need exact-current-source reruns before closing
those gates.

PR #170 remains open at `effc6abb` with auto-merge enabled. Its capacity
preflight fix has targeted tests passing locally. The initial rerun
(52036467112, pre-rebase head `84c73606`) failed only after the 23-minute
install phase because its 60-second profile could not reach the 62-second
idle-boundary probe. A 180-second rerun (52041169580) is queued on `effc6abb`;
CI checks are also queued for this head. Neither small run is capacity
certification.

The installed-host run 52034673262 completed on product-equivalent `78e0feb7`
as described above. The ext4 quota run 52034673178 remains active on that
source. Main CI integration 52034673131 failed
ShellCheck SC2034 on `apache_service` in the Apache reload regression test;
PR #169 fixed this and merged after all required checks passed.

The predecessor exact-source release evidence 52037103085 recorded a NO-GO
with one failed ShellCheck check. PR #169 fixed that issue and merged; the
current exact-source report above now has no failed executable checks, but
the required host and release evidence remains incomplete.

The default Ubuntu 24.04/Caddy installed-host smoke (52013244524) passed
account interruption and concurrency, application lifecycle, and one recovery
iteration. Its disposable container did not provide project-quota, nftables,
or `+BPF_FRAMEWORK` evidence. See the [authoritative gate
tracker](./V1_PRODUCTION_GATES.md) for run scope and limits.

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
