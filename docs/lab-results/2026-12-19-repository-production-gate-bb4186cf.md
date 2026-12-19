# Repository production gate — 2026-12-19

**Source:** `bb4186cf3f3f735f42de5b3c6c9031fb9d6976a8`  
**Toolchain:** Go 1.26.12  
**Command:** `PATH=<Go 1.26.12 toolchain>/bin:$PATH bash scripts/production-gate.sh`  
**Result:** PASS

The exact-source repository gate completed successfully. It passed `go vet`,
the complete Go test suite, the overall and per-package coverage thresholds,
all four root race-test shards, workflow interruption race tests, race tests
for the remaining packages, repository recovery drills, control-plane
benchmarks, mixed HTTP load, documentation checks, quota contract tests,
action pin checks, app rollback input checks, legacy Caddy permissions,
embedded asset validation, and shell syntax checks.

Coverage was 62.9% overall. The recovery drills passed partial SQL import
cleanup, interrupted transaction recovery, configuration rollback, and
pending runtime reconciliation. The mixed-load test exercised 200 sites, 180
requests, four readers, and 20 backup jobs; average request time was 9.0 ms,
p95 was 35.4 ms, and the maximum was 143.7 ms. The control-plane benchmark
measured site mutations at 10, 100, and 500 sites and process contention. These
are repository-level synthetic measurements, not an installed-host capacity
certification.

## Limits

This result does not establish installed-host behavior, N-1 upgrade or
rollback success, public DNS or trusted external HTTPS, external customer
login, SELinux workflow compatibility, quota persistence on supported host
filesystems, physical power-loss durability, or a production capacity
envelope. At the time this report was written, the exact-source N-1 workflow
`50547560304` was queued, the installed-host workflow `50547198716` was
pending, and the large KVM capacity workflow `50546623223` was pending. These
gates remain open until their exact-source runs complete and their artifacts
are reviewed.
