# Stabilization follow-up — 2026-12-18

Production readiness is **not established**. This report separates exact-source
repository checks from installed-host release evidence.

## Exact-source repository evidence

Source: `60955c43f76d437dd1a1c01f38668d1056cf22e4`.

`PATH=/home/stephanl/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.12.linux-amd64/bin:$PATH bash scripts/production-gate.sh`
passed.

- `go vet ./...`, package tests, aggregate and per-package coverage thresholds
  passed.
- All four root-package race shards, workflow interruption races, and the
  remaining package race tests passed.
- Recovery drills, benchmarks, mixed HTTP load, documentation checks, quota
  contracts, GitHub Action pin checks, asset validation, and shell syntax checks
  passed.
- The mixed-load case served 200 sites with 180 requests, four readers, and 20
  backup jobs; p95 latency was 31.6 ms and maximum latency was 161.8 ms.
- The PHP-FPM migration regression test passed injected failures for `grep`,
  `mktemp`, `cp`, `sed`, `sync`, and `mv`, plus parent-directory sync failure
  and unlabeled SELinux context. The historical pool assertion test rejected
  missing pools, symlinks, duplicate settings, and partial migration.

The PHP-FPM migration helper explicitly checks every pre-replacement operation
and leaves the original pool intact on those failures. A failure syncing the
parent directory occurs after atomic replacement and is reported as uncertain
durability; the installer transaction and service-state recovery remain the
recovery mechanisms. Hosted N-1 validation is still required.

## Hosted evidence at report time

| Check | Run | State |
| --- | --- | --- |
| N-1 upgrade matrix on `60955c43` | [50291272477](https://github.com/cyberducttape/StePanel/actions/runs/50291272477) | Queued; no scenario has started |
| Installation smoke on `60955c43` | [50291202220](https://github.com/cyberducttape/StePanel/actions/runs/50291202220) | Queued; no host has started |
| Previous N-1 matrix on `68d691b7` | [50283085772](https://github.com/cyberducttape/StePanel/actions/runs/50283085772) | Failed; eight scenarios failed. The v0.6.0 QEMU Apache case returned 404 for the legacy site after candidate upgrade/rollback. This run predates the new Apache configuration diagnostics and the worker credential fixture correction. |

The earlier N-1 failure is not resolved by a successful panel readiness check:
the customer-facing Apache/PHP fixture returned 404. The latest matrix adds
Apache vhost and error-log diagnostics, but until it starts and completes the
source does not yet have a validated upgrade result. The previous container
matrix also had fixture credential and local TLS trust problems; those are not
proof of an installer defect, and they must be retested with the corrected
fixture.

## Remaining release gates

1. Complete all eight v0.6.0/v0.7.0 N-1 scenarios on an exact source, including
   interrupted migration, guest loss, rollback, and a second upgrade.
2. Complete the supported OS and web-server installation matrix on an exact
   source.
3. Demonstrate customer PHP/database traffic, trusted HTTPS, SFTP credentials
   and permissions, authentication/MFA, and scheduled backup/signature
   continuity across upgrade and rollback.
4. Repeat recovery and capacity tests under realistic multi-site workloads,
   including disk exhaustion and worker interruption.
5. Validate account mount namespace behavior on KVM and restricted container
   providers, and finish the broader filesystem/virtualization matrix.
6. Publish a versioned Beta from verified artifacts and provide external
   DNS/TLS/login verification before describing fresh installation as
   supported.

The local repository gate is green, but it does not certify external
connectivity, release artifacts, installed-host upgrade/rollback, production
capacity, all virtualization providers, or physical power-loss recovery.
Production remains **NO-GO**.
