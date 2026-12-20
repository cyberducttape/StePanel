# Repository production gate — `4384ae19`

**Date:** 2026-12-20  
**Source:** `4384ae198b5503c2d4a1341c2ba93f994c1f9ef3`  
**Result:** Passed

The full `scripts/production-gate.sh` completed against this source using Go
1.26.12 in a disposable Debian container. Tests ran as an unprivileged user;
the workspace was writable for the mixed-load build, and the preexisting
ignored panel/root/CLI binaries were restored byte-for-byte afterward.

The gate passed `go vet`, the complete Go test suite, the overall and
per-package coverage floors, all four root-package race shards, workflow
interruption race tests, race tests for the remaining packages, repository
recovery drills, control-plane benchmarks, and the 200-site mixed HTTP load
test. The load test completed 180 requests with four readers and 20 backup
jobs; mean latency was 2.8 ms and p95 was 14.449 ms on this development host.
Documentation links and references, smoke-workflow bounds, dashboard
validation, quota contracts, action pins, rollback-drill inputs, assets, and
shell syntax checks also passed.

The broad gate initially skipped `scripts/test-caddy-legacy-permissions.sh`
because `setfacl` was absent from its container. The test was then run
separately after installing the `acl` package, as the same unprivileged user,
and passed its public-readability and private-state-isolation checks.

This is repository-level evidence. It does not certify external DNS or HTTPS,
restricted-container mount namespace support, physical power-loss durability,
or a 500-site operating envelope. Those gates remain open.
