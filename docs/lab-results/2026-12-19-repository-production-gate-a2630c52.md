# Repository production gate — 2026-12-19

**Source:** `a2630c52` (`test: keep namespace preflight stubs POSIX compatible`)  
**Toolchain:** Go 1.26.12  
**Command:** `PATH=<Go 1.26.12 toolchain>/bin:$PATH bash scripts/production-gate.sh`  
**Result:** PASS

The exact-source repository gate passed `go vet`, the complete Go test suite,
overall and per-package coverage thresholds, all four root race-test shards,
workflow interruption race tests, race tests for remaining packages,
repository recovery drills, control-plane benchmarks, mixed HTTP load,
documentation checks, quota contracts, workflow-bound checks, action pin
checks, rollback input checks, legacy Caddy permission checks, asset
validation, and shell syntax checks. Overall coverage was 62.9%.

The recovery drills passed partial SQL import cleanup, interrupted transaction
recovery, configuration rollback, and pending runtime reconciliation. The
mixed-load profile exercised 200 sites, 180 requests, four readers, and 20
backup jobs: average request time was 7.4 ms, p95 was 31.9 ms, and the maximum
was 121.9 ms. These are repository-level synthetic measurements, not an
installed-host capacity certification.

The full `make shell-contract-check` target also passed on this source. The
systemd namespace-preflight contract passed in an Ubuntu 24.04 container using
its `dash` `/bin/sh`, covering the CI portability correction.

## Limits

This gate does not prove installed-host behavior, N-1 upgrade or rollback
success, public DNS or trusted external HTTPS, external customer login,
SELinux customer workflows, quota persistence on supported host filesystems,
physical power-loss durability, or a certified capacity envelope. At report
time, exact-source hosted CI run `50550949532` was still running, N-1 run
`50550976086` was queued, and large Rocky KVM run `50550978486` was pending
behind an older live capacity run. Those gates remain open until their runs
complete and their artifacts are reviewed.
