# Repository production gate — 2026-12-21

**Source:** `62999f930ac5d947e75825c86cf4a656c81ede85`\
**Result:** PASS for the repository-level gate\
**Host:** Fedora 45, x86_64, Linux 7.3.9-300.fc45\
**Go:** 1.26.12

The exact-source repository gate passed using `bash scripts/production-gate.sh`.
Its temporary directory, Go module cache, build cache, coverage output, and
recovery report were placed under the home filesystem because the runner's
per-user `/tmp` quota was exhausted.

## Verified checks

- `gofmt` check and `go vet ./...` passed.
- `go test -p 1 -timeout 10m ./... -coverprofile=... -covermode=atomic`
  passed. Aggregate statement coverage was 62.9%; all configured per-package
  floors passed, including 100% in `internal/accounts`.
- All four root-package race shards passed, as did workflow interruption tests
  and race tests across the remaining packages.
- Repository recovery drills passed: partial SQL import cleanup, interrupted
  transaction recovery, configuration rollback, and pending runtime
  reconciliation. The generated report SHA-256 is
  `b020eb7182d0e0a4ec1f0020ac80330489125b8b72892f78196406ece798a6be`.
- Control-plane benchmarks completed. Site mutation times were 7.28 ms for 10
  sites, 9.48 ms for 100 sites, and 11.60 ms for 500 sites with 10 mutators.
- The 200-site mixed HTTP load test passed: 180 requests, four readers, 20
  backup jobs, 24.4 ms average, 114.0 ms p95, and 191.1 ms maximum latency.
- Documentation links and references, smoke workflow bounds, Grafana dashboard,
  quota fixtures and state contracts, action pins, rollback input, Caddy legacy
  permissions, embedded assets, and shell syntax checks all passed.

## Limits

This verifies repository contracts on one Fedora development host. It does not
replace installed-host or hosted CI evidence. At 19:25 UTC, all eight N-1
scenario jobs for current-code-equivalent source showed success in their
individual GitHub job records, including the four v0.6.0/v0.7.0 QEMU upgrade
and guest-loss cases. The workflow summary still reported `in_progress` with
an update timestamp from 18:35 UTC; its workflow-level conclusion had not
refreshed. Current-source hosted CI, installation, CodeQL, and documentation
workflows were queued. Three of the six-host installation jobs were active and
three queued; capacity and ext4 quota runs were active; the 20-repeat recovery
cohort was queued. External DNS and trusted HTTPS/login, repeated installed-host
recovery, quota platform certification, and the 500-site capacity gate remain
open. Production remains **NO-GO**.
