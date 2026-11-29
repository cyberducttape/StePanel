# StePanel Production Readiness

**Last Updated:** 2026-11-20
**Status:** Operator Beta; release approval is governed by [V1_PRODUCTION_GATES.md](./V1_PRODUCTION_GATES.md)

For a one-page status summary and a map of which document owns what, see
[CURRENT_STATUS.md](./CURRENT_STATUS.md). Release approval belongs only to
[V1_PRODUCTION_GATES.md](./V1_PRODUCTION_GATES.md).

This document describes deployment capabilities and limitations. It is not a release approval; the sole current release-gate document is [V1_PRODUCTION_GATES.md](./V1_PRODUCTION_GATES.md). Older scorecards and audits are historical evidence only.

Release evidence is generated for an exact full commit by the
[Release evidence workflow](https://github.com/cyberducttape/StePanel/actions/workflows/evidence.yml).
The downloadable per-commit report includes equivalent CI run results and ages,
the production decision, and P0 gate statuses read from that same commit.
Historical results below are deployment context only; use the generated report
and [V1_PRODUCTION_GATES.md](./V1_PRODUCTION_GATES.md) for current release
approval. The release workflow attaches `RELEASE_EVIDENCE.md` to each release.

## Certified operating envelope

**Current status: not certified.** StePanel does not yet publish an
evidence-backed capacity envelope. The proposed initial target is documented
in [CERTIFIED_ENVELOPE.md](./CERTIFIED_ENVELOPE.md); those figures are targets,
not promises, until a reproducible run records capacity, latency, recovery,
and data-integrity evidence. The first measured control-plane target (session
validation at 500 sites) is in
[lab-results/2026-10-02-control-plane-load-baseline.md](./lab-results/2026-10-02-control-plane-load-baseline.md); it is a
synthetic single-process measurement, not a certified envelope.

The full host-management architecture is a single native systemd host with
local SQLite state. Docker and Kubernetes are control-plane packaging for
evaluation or limited integration mode: one `Recreate` replica, no HA or
automatic failover, and no local Apache/PHP/database/systemd provisioning.
Packaging a single control-plane process in Kubernetes does not change that
operating model.

## Deployment Classification

- **Development**: Local development only
- **Operator Beta**: Limited single-host deployment; operator expertise required
- **Single-Host Production (1.0)**: Target after the open production gates are evidenced; see [Path to 1.0](#path-to-10)
- **Multi-Tenant Production (2.0)**: Not supported; the single-host panel now has tenant isolation and delegated roles, but requires the multi-host platform described in [After 1.0](#after-10-shared-hosting-platform-20)

## Installed configuration is not verified enforcement

A setting being written is not evidence that the kernel enforces it. Two
examples found on installed hosts:

- `SocketBindAllow`/`SocketBindDeny` in StePanel's units are ignored by the
  systemd of every supported distribution, which is built without the BPF
  framework they need; the listening limit is therefore not enforced.
- nftables application port routing exists only while its table is loaded;
  it is rebuilt at boot and on application start and stop, but not after an
  arbitrary firewall flush.

Claims of isolation in this document and in [SHARED_HOSTING.md](./SHARED_HOSTING.md)
are backed by installed-host checks in `deploy/lab/` (for example the
dedicated PHP, application lifecycle, tenant egress and SFTP smokes), and
their results are recorded per commit in [lab-results](./lab-results/).
Treat any control without such a check as configured, not enforced.

## Current Status: Operator Beta

StePanel v0.7.0 is suitable for controlled evaluation and operator-led staging. It is not approved as a general single-host production release until the open gates in `V1_PRODUCTION_GATES.md` have recorded evidence.

### ✅ Strengths

- **Security**: Comprehensive TOTP, token rate-limiting, SSRF protection, archive validation
- **Isolation**: Process-tree isolation, filesystem bounds, symlink rejection, container security
- **Reliability**: Durable job system, recovery journals, backup verification
- **Operational**: Audit logging, real-time metrics, and operator-visible lifecycle workflows

### ⚠️ Single-Host Limitations

- **No active-active HA**: Durable jobs tied to local database; no cross-host failover
- **No backup HA**: Scheduled backups with a required offsite copy, but no automatic failover to a standby host
- **Downtime on deploy**: Updates require restart; no canary/rolling deployment
- **Single point of failure**: All control-plane data on single host

### ⛔️ Not Ready For

- **Multi-tenant SaaS**: Requires cross-host session/job state, provider-specific quota enforcement, and reseller/support policy boundaries
- **High-availability**: No stateless API, no shared session store, no cross-region replication
- **Automated recovery**: Restore rehearsals run automatically at the archive level; restoring a site remains an operator action with no auto-remediation
- **Enterprise support**: SLA tracking, escalation routing not implemented

## Migration Capabilities by Workflow

| Workflow | Files | Database | Mail | Config | Rollback | Notes |
|----------|-------|----------|------|--------|----------|-------|
| **cpmove** | ✅ Implemented | ✅ Staged | ✅ Yes | ✅ Transform | ✅ Journaled | Most complete; recovery-tested |
| **WordPress Import** | ✅ Implemented | ✅ Implemented | N/A | ✅ Transform | ✅ Journaled | WP-specific optimizations; pending certification gate |
| **Generic Archive** | ✅ Implemented | ✅ Optional automated | ⚠️ Manual when no credentials | ✅ Transform | ✅ Journaled | Automatic managed restore requires `auto_restore_db` and valid database password; pending certification gate |
| **Git Deployment** | ✅ Implemented | N/A | N/A | ✅ Config | ✅ Git-based | Application-driven; pending certification gate |

**Legend:**
- ✅ **Implemented** = Code complete; feature is functional
- ⚠️ **Partially supported** = Implemented with manual workarounds or conditional requirements
- ❌ **Not supported** = Not implemented
- **Journaled** = Staged filesystem activation with recovery journal; not ACID across all resources
- N/A = Not applicable to this workflow

### Generic Archive Importer

The generic archive importer supports file migration and optional automated managed database restoration:

- ✅ Archive inspection and validation
- ✅ File extraction with permission preservation
- ✅ Configuration file updates
- ✅ Database dump location and validation
- ✅ Recovery journal staging (v0.7.0) — enables rollback on failure
- ✅ Automated database restoration when `auto_restore_db` and a valid database password are supplied
- ⚠️ Without credentials, the SQL dump remains an explicit operator follow-up
- ❌ Mail system migration
- ✅ Journaled staged activation with rollback — filesystem and database operations staged, recovery journal enables rollback on failure before activation to production

**About "Journaled Staged Activation":**
StePanel provides filesystem and database staging with recovery journals that enable rollback *before* activating to production. This is NOT an ACID transaction across the entire system (filesystem, database, systemd services, webserver, audit log, state store). An SRE must understand that:
- Filesystem is staged in a private directory before rename to production
- Database is prepared and validated before connection switch
- If activation is interrupted, recovery journals enable cleanup and retry
- Once activated to production, there is no automatic rollback; restoration uses backup workflows

Use generic archive import for:
- Migrating sites from other hosting providers
- Restoring StePanel-exported backups
- Extracting files with database dump support
- Single-host deployments with DBA assistance

Do NOT use for:
- Mail system migrations (use external mail provider)
- Zero-downtime cutover (requires manual database import step)
- Multi-host distributed deployments (v0.7.0 single-host only)

## Deployment Prerequisites

### System Requirements

- **OS**: Linux (kernel 5.4+) with systemd
- **Storage**: 100GB+ for backups + archives
- **Memory**: 4GB minimum, 8GB recommended
- **Network**: One reachable address with public HTTPS for this single-host
  deployment. A second address or automatic failover is not required or
  provided; host failure recovery is operator-managed.

### Security Prerequisites

- TLS certificates (Let's Encrypt or internal CA)
- Offsite backup target (S3, B2, or similar)
- Admin TOTP devices configured
- SSH key rotation policy

### Operational Prerequisites

- **Backup tests**: Monthly verification of recovery drills
- **Monitoring**: Prometheus + Grafana or equivalent
- **Runbooks**: Documented procedures for common issues
- **On-call**: 24/7 availability for critical incidents

## Production Readiness Validation

StePanel provides tools to verify deployment prerequisites are met:

### Startup Validation

In production mode (`STEPANEL_ENV=production`), StePanel performs mandatory checks on startup:

- ✅ **Filesystem quotas enforced**: Validates that `STEPANEL_WEB_ROOT` filesystem has usrquota/grpquota enabled. Required because StePanel advertises disk quotas in plans; quotas that aren't enforced create false security guarantees. Startup fails if quotas unavailable; remediation: `mount -o remount,usrquota /var/www`
- ✅ **Encryption keys configured**: Ensures backup encryption keys are loaded (minimum 32 characters)
- ⚠️ **Offsite backups**: `/api/capabilities` distinguishes target configuration, local rclone availability, and a bounded remote listing check. A successful listing is a point-in-time reachability check; it does not prove future upload permission or backup restorability. Upload and restore with the real rclone are exercised against a live S3 server (`.github/workflows/offsite-object-lock.yml`), which on 2026-11-26 found and then verified a fix for restores that had failed with real rclone; earlier offsite evidence used a fake rclone and does not count.

### Production Readiness Endpoint

Administrators can verify production prerequisites at runtime via:

```
GET /api/admin/production-readiness
```

Returns JSON with overall_status (healthy/degraded/critical) and per-check details:

```json
{
  "is_production": true,
  "overall_status": "healthy",
  "checks": [
    {
      "name": "Filesystem Quotas",
      "status": "pass",
      "severity": "critical",
      "message": "Quotas enforced via usrquota"
    },
    {
      "name": "Encryption Keys",
      "status": "pass",
      "severity": "critical"
    },
    {
      "name": "Offsite Backups",
      "status": "warning",
      "severity": "warning",
      "message": "No offsite backup policy detected"
    },
    {
      "name": "TLS Configuration",
      "status": "pass",
      "severity": "critical"
    }
  ]
}
```

Use this endpoint in deployment automation to validate prerequisites before routing traffic to StePanel.

## Blocking Issues for Multi-Tenant Production (2.0)

The following must be resolved before multi-tenant deployment. They do not
gate the single-host 1.0 release:

1. ✅ SSRF protection with DNS resolution (RESOLVED in v0.7.0)
2. ✅ Shell injection prevention (RESOLVED in v0.7.0)
3. ✅ Safe config file updates (RESOLVED in v0.7.0)
4. ✅ Archive type validation (RESOLVED in v0.7.0)
5. ✅ Path traversal prevention (RESOLVED in v0.7.0)
6. ⚠️ Customer RBAC (OWNER, MANAGER, DEVELOPER, and VIEWER roles shipped; reseller/support scopes remain)
7. ⚠️ Audit log segregation (CUSTOMER ACTIVITY SCOPING SHIPPED; the operator audit chain remains global)
8. ⚠️ Cross-host session validation (shared control-plane DB reads are authoritative; HA datastore and failover remain open)
9. ⚠️ Resource quota enforcement (HOST CPU/memory/process/PHP-worker/disk/inode envelopes shipped; provider-specific bandwidth/database/mail/Redis quotas remain)
10. ❌ Multi-region replication (NOT STARTED)

## Path to 1.0

StePanel 1.0 is the **production-ready contract for operator-managed,
single-host hosting** defined in [ROADMAP.md](./ROADMAP.md). It is not a
high-availability hosting platform: the control plane, SQLite state, host
resources, and service activation remain tied to one host, with offsite copies
providing disaster-recovery material rather than an automatic standby.

It is complete when:

- every gate in [V1_PRODUCTION_GATES.md](./V1_PRODUCTION_GATES.md) has
  recorded evidence for the release-candidate source (Gate 5 is the main open
  item: single installed-host recovery matrices have passed, but the 20–50
  run repeat cohort, broader ENOSPC, and physical power-loss evidence remain;
  [DEVELOPMENT_PLAN.md](../DEVELOPMENT_PLAN.md) orders this work as M1–M6); and
- the roadmap 1.0 items ship: stable API and migration policy, signed
  multi-platform releases, upgrade and rollback tooling, a full accessibility
  review, and a security review with a documented support policy.

Nothing else is a 1.0 requirement. In particular, 1.0 does **not** include
high availability, multi-host operation, multi-region replication, SLA
monitoring or escalation, automated incident response, or enterprise support
tiers. The single-host limitations listed above remain documented limitations
of 1.0, not blockers.

## After 1.0: shared-hosting platform (2.0)

These items belong to the 2.0 shared-hosting platform milestone in
[ROADMAP.md](./ROADMAP.md). They are tracked here so the 1.0 scope stays fixed;
none of them gates a 1.0 release.

| Capability | Current position | Product direction |
|---|---|---|
| cPanel migration | Importer, preflight, cutover tooling, and evidence reporting exist | Improve fidelity comparison and target-side application proof; see M7 |
| WordPress lifecycle | Creation and staging/promotion are in beta; recovery proof is a 1.0 gate | Certify install, backup, clean-host restore, and promotion end to end |
| Disaster recovery | Backups, offsite workflows, and recovery journals exist | Repeat installed-host application recovery; archive verification alone is insufficient |
| Email | Optional/operator-managed integration; no complete customer mail lifecycle | Keep external for 1.0; decide first-party versus provider integration through a 2.0 ADR |
| File manager | Partial customer-facing workflow | High-priority panel-parity work after 1.0, with strict path/race and quota evidence |
| DNS | Partial provider integration | Add provider coverage, zone import/export, reconciliation, and DNSSEC lifecycle |
| Billing and resellers | Incomplete | Build for hosting-provider adoption, not the initial single-host release |
| WebAuthn and OIDC | Not production-complete | Enterprise identity work after core lifecycle certification |
| Point-in-time database recovery | WAL/binlog workflows remain operator-managed | Future managed recovery capability with rehearsed RPO/RTO evidence |
| Multi-server clustering | Outside the certified architecture | Separate distributed 2.0 initiative |
| Hostile tenant isolation | Shared-kernel controls only | Require per-tenant VMs or comparably strong isolation before supporting mutually untrusted workloads |

The detailed ordered milestones and acceptance criteria are in
[`DEVELOPMENT_PLAN.md`](../DEVELOPMENT_PLAN.md) (M7–M8) and
[`ROADMAP.md`](./ROADMAP.md). Existing beta features and partial integrations
must not be described as certified customer lifecycle support.

Multi-host foundation:

- [ ] High-availability datastore (etcd or PostgreSQL)
- [~] Stateless API servers with load balancing (session validation supports shared control-plane instances; HA datastore is still required)
- [ ] Cross-host durable job routing
- [ ] Canary deployment support

Multi-tenant controls:

- [~] Multi-tenant RBAC (owner, manager, developer, and viewer roles are implemented; support/reseller roles remain)
- [ ] Per-customer audit log isolation
- [~] Resource quota enforcement (host envelopes implemented; provider-specific quotas remain)
- [ ] Automated compliance reporting

Platform operations:

- [ ] Multi-region replication
- [ ] SLA monitoring and escalation
- [ ] Automated incident response
- [ ] Enterprise support tiers

## Support Matrix

| Issue Type | Single-Host (1.0) | Multi-Tenant (2.0) | Hosted platform (2.0+) |
|-----------|-------------|--------------|---------|
| Security patches | 72 hours | 24 hours | 4 hours |
| Bug fixes | 2 weeks | 1 week | 2 days |
| Feature requests | Quarterly | Monthly | Continuous |

## Deprecation Policy

- **Upcoming deprecations** are announced 2 releases in advance
- **Removed features** are retired 3 releases after deprecation
- **Security fixes** backported 1 year to prior minor versions

---

## Related Documents

- [SECURITY.md](./SECURITY.md) - Security features and threat model
- [V1_PRODUCTION_GATES.md](./V1_PRODUCTION_GATES.md) - current release gates and evidence
- [PRODUCTION_SCORECARD.md](archive/PRODUCTION_SCORECARD.md) - historical scorecard; not a release gate
- [PRODUCTION_GAP_ANALYSIS.md](archive/PRODUCTION_GAP_ANALYSIS.md) - historical gap analysis; verify against the gates
