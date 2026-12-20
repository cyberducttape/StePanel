# Repository production gate — `b0e52dd2`

**Date:** 2026-12-19  
**Source:** `b0e52dd28e90e13f83d217379ed473d222789c03`  
**Result:** Local repository production gate passed; installed-host gates remain open

## Verification

Ran `PATH=/tmp/stepanel-local-toolchain/go/bin:$PATH bash scripts/production-gate.sh`
with Go 1.26.12. The gate passed:

- `go vet ./...` and the complete Go test suite.
- 62.9% total statement coverage and all package coverage floors.
- All four race shards, workflow interruption tests, and remaining package race tests.
- Repository recovery drills and control-plane benchmarks.
- 200-site mixed HTTP load: 180 requests, four readers, 20 backup jobs;
  average 7.8 ms, p95 33.1 ms, maximum 123.7 ms.
- Documentation links and references, quota contracts, workflow bounds,
  action pinning, assets, and shell syntax.

The report is local exact-source evidence, not an installed-host certification.
It does not close the queued N-1 upgrade matrix, installed-host SELinux and
quota checks, 500-site KVM capacity run, external DNS/HTTPS/login, repeated
recovery, or physical power-loss gates. Production remains **NO-GO** until
those separate operational requirements have current reviewed evidence.
