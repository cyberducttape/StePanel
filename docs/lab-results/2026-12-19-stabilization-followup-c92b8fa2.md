# Stabilization follow-up — `c92b8fa2`

**Date:** 2026-12-19  
**Code source:** `c92b8fa2a1f3ef0bf7502a6c3e715bae1b92140f`  
**Production decision:** NO-GO

## Code review and regression checks

The account lifecycle changes already present in this source fail closed when
passwd/group enumeration or the site registry is unavailable. Their recovery
tests cover replacement group IDs, replacement home inodes, residual cleanup,
and interrupted account creation/deletion. The PHP-FPM upgrade migration
checks each filesystem operation, preserves pool metadata, validates the
complete PHP-FPM configuration before service restart, and has injected
failure coverage. The historical pool assertion rejects missing, linked,
duplicate, and partially migrated pools.

Two WordPress diagnostic findings from the stabilization review are also
resolved in the current tree. Probe generations are persisted in the shared
control-plane SQLite database, so a worker-process invalidation makes the
HTTP process reject an older in-flight observation;
`TestWordPressInvalidationAcrossProcesses` uses a real child process and
shared database. Broker failures carry a versioned `tenant_wpcli` observation
and a defined category. The consumer accepts it only when the schema, source,
and category agree, keeps execution and validation failures inconclusive, and
never recommends a destructive repair solely from the tenant-controlled
observation. Broker subprocess tests cover database authentication, missing
database, connectivity, damaged tables, permissions, a missing client program,
and unexpected output; socket end-to-end tests cover malformed, absent,
unsupported-version, and missing-provenance responses.

This follow-up also applies strict APT metadata handling to the root-to-admin
bootstrap. It fails on partial repository-index errors and retries at most
four times. Its fault-injection test verifies retry success, exhaustion,
arguments, and bounded delays.

Local checks passed:

- `scripts/test-apt-update.sh`
- `scripts/test-userctl-interrupted-creation.sh`
- `scripts/test-php-pool-boolean-migration.sh`
- `scripts/test-upgrade-php-pool-check.sh`
- `scripts/test-get-stepanel.sh`
- `scripts/test-install-apt-retry.sh`
- `scripts/check-smoke-workflow-bounds.sh`
- `scripts/test-install-guided-preflight-order.sh`

## Hosted evidence

- [CI integration run 50494560708](https://github.com/cyberducttape/StePanel/actions/runs/50494560708) passed on `c92b8fa2`, including Go tests, race tests, recovery/ENOSPC drills, static analysis, vulnerability scan, UI E2E, the new APT metadata retry test, and ShellCheck.
- [CodeQL run 50494560675](https://github.com/cyberducttape/StePanel/actions/runs/50494560675) passed on `c92b8fa2`.
- [Installation smoke 50494560672](https://github.com/cyberducttape/StePanel/actions/runs/50494560672) passed on exact source `c92b8fa2`. The Ubuntu 24.04/Caddy/MariaDB host completed the installed recovery matrix, account identity repair, and database-backed WordPress recovery proof with measured RTO **6,568 ms**. This is a single disposable-host run.
- [N-1 upgrade matrix 50491104151](https://github.com/cyberducttape/StePanel/actions/runs/50491104151) passed on `8511a073` across all eight v0.6.0/v0.7.0 container and QEMU scenarios, including interrupted upgrades, rollback/re-upgrade, and both QEMU filesystem-migration guest-loss recoveries. The only later source change is the root-user bootstrap APT retry helper and its CI coverage; the upgrade installer and fixture did not change.
- The six-host account recovery matrix [50485530630](https://github.com/cyberducttape/StePanel/actions/runs/50485530630) and 500-site capacity profile [50485829481](https://github.com/cyberducttape/StePanel/actions/runs/50485829481) are still running on `23cb6c53`; they are not passing evidence yet.

## Remaining production limits

Production remains **NO-GO**. Public DNS, trusted HTTPS and external login
have not been proven. The installed-host fixture uses a local test hostname
and does not prove public certificate trust. Repeated recovery, the measured 100+ site
operating envelope, SFTP/backup signature continuity across rollback, real
KVM/container mount-namespace compatibility, and physical power-loss behavior
still need reviewed evidence. The conditional mount-topology race also needs
installed-host validation or a stronger kernel-enforced deletion boundary.

See the [authoritative production gates](../V1_PRODUCTION_GATES.md).
