# Stabilization follow-up — `0affa4fa`

**Date:** 2026-12-19  
**Test source:** `0affa4fa8401ee702fd5ea6ad08b67b1013dc027`  
**Production decision:** NO-GO

## Change and exact-source verification

This test-only follow-up makes the replacement private-GID fixture fail closed
if complete passwd or group enumeration fails. It avoids choosing a GID by
interpreting a failed `getent | awk` pipeline as an unused identity. The
production account lifecycle implementation was not changed by this commit.

The focused local `scripts/test-userctl-interrupted-creation.sh` and `bash -n`
checks passed before the commit. Exact-source hosted checks passed:

- [CI integration 50499303358](https://github.com/cyberducttape/StePanel/actions/runs/50499303358): Go tests, race tests, recovery/ENOSPC drills, static checks, vulnerability scan, UI E2E and ShellCheck passed.
- [CodeQL 50499303323](https://github.com/cyberducttape/StePanel/actions/runs/50499303323) passed.
- [Installed-host smoke 50499303317](https://github.com/cyberducttape/StePanel/actions/runs/50499303317) passed on Ubuntu 24.04/Caddy/MariaDB. The real account interruption smoke passed, including fail-closed NSS enumeration, late mount creation while waiting for the account lock, and preservation of a replacement private GID. Database-backed WordPress recovery passed with measured RTO **8,269 ms**. This is one disposable-host run.

The full eight-case [N-1 matrix 50491104151](https://github.com/cyberducttape/StePanel/actions/runs/50491104151) passed on `8511a073`; the later commits changed only the root-bootstrap APT retry and a test fixture, not the upgrade implementation or fixtures.

The six-host recovery cohort [50485530630](https://github.com/cyberducttape/StePanel/actions/runs/50485530630) and 500-site KVM capacity profile [50485829481](https://github.com/cyberducttape/StePanel/actions/runs/50485829481) are still running on `23cb6c53`; no result is claimed.

## Remaining production limits

Production remains **NO-GO**. Public DNS, trusted external HTTPS and customer
login are not proven by a local test hostname. Repeated recovery, a measured
production capacity envelope, SFTP and backup-signature continuity across
rollback, real-host virtualization/mount-namespace compatibility, and
physical power-loss behavior still need reviewed evidence. The conditional
mount-topology race needs a stronger kernel-enforced deletion boundary or
installed-host evidence sufficient to bound its risk.

See the [authoritative production gates](../V1_PRODUCTION_GATES.md).
