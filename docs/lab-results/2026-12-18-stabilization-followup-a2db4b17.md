# Stabilization follow-up — 2026-12-18

**Source:** `a2db4b17a8dfacd107bf795c0509f2abbbc2c228`

This report records exact-source hosted evidence after the trusted Caddy
permission-helper fix. It updates the earlier Dec 18 stabilization reports;
it does not certify StePanel for production.

## Exact-source hosted results

| Check | Run | Result |
| --- | --- | --- |
| Ubuntu 24.04 Caddy/MariaDB installation smoke | [50365655064](https://github.com/cyberducttape/StePanel/actions/runs/50365655064) | Passed. Historical Caddy route migration completed using the installed trusted helper. The installed WordPress recovery proof passed with RTO 4,554 ms. |
| N-1 upgrade smoke | [50365712836](https://github.com/cyberducttape/StePanel/actions/runs/50365712836) | Passed all 8 scenarios for v0.6.0/v0.7.0 container and QEMU installations. Includes interrupted filesystem migration and guest-loss recovery. |
| CI integration | [50365654701](https://github.com/cyberducttape/StePanel/actions/runs/50365654701) | Passed UI E2E, Go tests, and hosted race tests. |
| CodeQL | [50365654634](https://github.com/cyberducttape/StePanel/actions/runs/50365654634) | Passed. |
| Release evidence workflow | [50372275730](https://github.com/cyberducttape/StePanel/actions/runs/50372275730) | Passed for this source. This generates evidence; it does not publish a release. |

The N-1 fixture checked that existing static content and a PHP endpoint using a
restricted database account continued to work. It also checked the legacy
backup schedule and backup layout, rolled back to the prior release, verified
the site and database again, then upgraded the rolled-back host a second time.
The smoke's HTTP requests use local routing and `curl -k`; they do not verify
certificate trust or public connectivity. Backup encryption created by a
newer release is explicitly outside the older release's ability to verify.

The install smoke's WordPress recovery proof and the N-1 fixture are useful
application-level evidence. They do not prove external DNS, trusted public
HTTPS, external customer login/MFA, SFTP credential continuity, or every
backup signature across every rollback path.

## Local repository checks

The full repository production gate passed on `09ca1886465885fa78efe6bdc6f57833d263dae1`,
which predates this report's exact source. Its scope and limitations are in the
[repository gate report](./2026-12-18-repository-production-gate-09ca1886.md).
The following focused checks were run against `a2db4b17` and passed:

- Account interrupted-creation/deletion recovery contract.
- PHP-FPM pool boolean migration, including injected `grep`, `mktemp`, `cp`,
  `sed`, `sync`, and `mv` failures.
- Historical PHP-FPM pool assertions for missing, symlinked, duplicate, and
  partially migrated pool files.
- Caddy legacy permission helper checks, Bash syntax validation, and
  `git diff --check`.

Hosted CI supplies static checks; ShellCheck was not installed on the local
development host.

## Readiness status

The N-1 matrix now passes on one exact current source. This closes the
immediate upgrade-matrix regression recorded in the earlier follow-up, within
the stated test scope. The installed-host test is one Ubuntu/Caddy run, and
the upgrade matrix does not cover every supported OS, filesystem, PHP version,
virtualization provider, or production topology.

Production remains **NO-GO**. Open evidence includes external DNS and trusted
HTTPS/login, repeated installed-host recovery, physical power-loss and broad
ENOSPC behavior, representative 100+ site capacity under concurrent work,
filesystem and virtualization compatibility, production rollback and backup
certification, and an independently reviewed security/release process. The
stable fresh-install channel and versioned, verifiable Beta artifact path also
remain release/adoption work. See the [authoritative production gates](../V1_PRODUCTION_GATES.md)
for the current gate tracker.
