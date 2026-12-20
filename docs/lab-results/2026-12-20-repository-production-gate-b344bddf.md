# Repository production gate (`b344bddf`)

**Source:** `b344bddf6f0764714bde63cc90698a53c6085fa3`  
**Command:** `bash scripts/production-gate.sh`  
**Result:** Passed

The gate ran in the cached Go 1.26.12 container on Debian 13. It ran as the
workspace owner's unprivileged UID through Podman's `keep-id` mapping so
permission and ownership tests observed normal user semantics. The volume was
mounted with container SELinux labeling disabled; workspace labels were not
changed.

The exact-source run passed `go vet`, the complete coverage-enabled Go test
suite, all package coverage floors, all four root race shards, workflow
interruption tests, package race tests, recovery drills, control-plane
benchmarks, 200-site mixed load, documentation links and code references,
workflow bounds, Grafana dashboard checks, quota fixture/state/boot contracts,
action pin checks, app rollback input checks, Caddy legacy-permission checks,
asset validation, and shell syntax checks.

Overall Go coverage was 62.9%, above the 50% repository floor. Every configured
package floor passed, including 95.1% for audit, 90.9% for backup, 90.6% for
session, and 66.5% for rootbroker. The 200-site mixed-load probe completed 180
requests across four readers and 20 backup jobs; observed average latency was
2.8 ms and p95 was 15.9 ms. These are repository-level checks and a synthetic
local mixed-load test, not installed-host, public connectivity, power-loss, or
500-site capacity certification.
