# Repository production gate — 2026-12-18

**Source:** `09ca1886465885fa78efe6bdc6f57833d263dae1`

The full repository-level production gate passed locally with Go 1.26.12:

```sh
TMPDIR=/dev/shm/s \
COVERAGE_PROFILE=/dev/shm/stepanel-cov-09ca1886.out \
RECOVERY_DRILL_OUTPUT=/dev/shm/stepanel-recovery-09ca1886.md \
PATH="/home/stephanl/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.12.linux-amd64/bin:$PATH" \
bash scripts/production-gate.sh
```

## Results

- `go vet ./...` passed.
- `go test -p 1 -timeout 10m ./... -covermode=atomic` passed across all packages. Aggregate coverage was 62.9%; every configured per-package floor passed.
- All four race-test shards, workflow interruption tests, and race tests for the remaining packages passed.
- Repository recovery drills passed: partial SQL import cleanup, interrupted transaction recovery, configuration rollback, and pending runtime reconciliation.
- Control-plane benchmarks completed for 10, 100, and 500 sites, panel/worker and process contention, 50 backup/restore jobs, and audit-heavy mutations.
- Mixed HTTP load passed with 200 sites, 180 requests, four readers, and 20 backup jobs. p95 latency was 40.680 ms; maximum was 231.371 ms.
- Documentation links and references, smoke-workflow bounds, Grafana dashboard, quota fixtures and contracts, action pins, rollback input contract, embedded assets, and Bash syntax checks passed.

## Limits

This gate verifies repository software behavior on one development host. It does not certify fresh installs, N-1 upgrades, rollback against historical installations, public DNS or trusted HTTPS, external customer login, backups across rollback, production filesystem quotas, restricted virtualization providers, physical power loss, or representative customer capacity. Those remain separate release gates.
