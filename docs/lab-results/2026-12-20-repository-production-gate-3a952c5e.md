# Repository production gate (`3a952c5e`)

**Source:** `3a952c5ea4bde730c45e4c447d51dacd92bda12c`  
**Command:** `bash scripts/production-gate.sh`  
**Result:** Passed

The gate ran on Fedora 45 x86_64 with Go 1.26.12. The toolchain archive was
verified against the SHA-256 published by the official Go download metadata.
The test temporary directory used a short path on the home filesystem because
the runner's `/tmp` filesystem has a 1.7 GiB quota and Unix-domain socket paths
must remain below the Linux pathname limit. No product files were changed to
accommodate the runner.

The gate passed `go vet`, the complete coverage-enabled Go test suite, all
configured package coverage floors, all four root race shards, workflow
interruption tests under the race detector, race tests for the remaining
packages, synthetic recovery drills, control-plane benchmarks, 200-site mixed
load, documentation links and code references, workflow bounds, Grafana
dashboard checks, quota fixture/state/boot contracts, action pin checks, app
rollback input checks, Caddy legacy-permission checks, asset validation, and
shell syntax checks.

Overall Go coverage was 62.9%, above the 50% repository floor. Every package
floor passed, including 95.1% for audit, 90.9% for backup, 90.6% for session,
66.4% for rootbroker, and 60.6% for the root package. The 200-site mixed-load
probe completed 180 requests across four readers and 20 backup jobs; average
latency was 20.6 ms, p95 was 116.7 ms, and maximum observed latency was 145.7
ms. Four synthetic recovery drills passed: partial SQL import cleanup,
interrupted transaction recovery, configuration rollback, and pending runtime
reconciliation.

These are repository-level checks and a synthetic local load test. They do not
prove public DNS, trusted external HTTPS, external customer login, installed-
host recovery repetition, physical power-loss behavior, or a 500-site capacity
envelope. Those remain separate release gates.
