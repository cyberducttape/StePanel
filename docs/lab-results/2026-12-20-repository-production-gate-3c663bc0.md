# Repository production gate (`3c663bc0`)

**Source:** `3c663bc0aba83ffdb59a4d3d3aa1f8d2f8e541a8`  
**Command:** `PATH=/home/stephanl/stepanel-go-toolchain/go/bin:$PATH GOTMPDIR=/tmp/gotmp scripts/production-gate.sh`  
**Result:** Passed  
**Host:** Fedora 45 Workstation, x86_64  
**Go:** 1.26.12

The gate passed `go vet`, the full coverage-enabled Go test suite, all package
coverage floors, four root race shards, workflow-interruption tests under the
race detector, race tests for the remaining packages, synthetic recovery
drills, control-plane benchmarks, 200-site mixed load, documentation links and
references, workflow bounds, Grafana dashboard checks, quota contracts, action
pin checks, rollback input checks, Caddy legacy-permission checks, asset
validation, and shell syntax checks.

Overall Go coverage was 62.9%. Every configured package floor passed,
including 95.1% for audit, 90.9% for backup, 90.6% for session, 66.4% for
rootbroker, and 60.6% for the root package. The 200-site mixed-load probe
completed 180 requests across four readers and 20 backup jobs; average latency
was 7.2 ms, p95 was 29.4 ms, and maximum observed latency was 117.3 ms. This
synthetic local workload is not a production capacity certification.

An initial run of this gate exposed a stale source-contract test for the
Apache migration fixture after its test-only `apache2-utils` dependency was
made explicit. The assertion was updated in this exact source commit and the
full gate then passed. The same stale assertion caused the earlier exact-source
CI run on `9d52955d` to fail; that result must not be reported as a product
failure or as a passing CI run. Current exact-source CI
([50711093900](https://github.com/cyberducttape/StePanel/actions/runs/50711093900))
was queued at report time.

The full six-host install matrix
([50711680240](https://github.com/cyberducttape/StePanel/actions/runs/50711680240)),
N-1 upgrade matrix
([50711714270](https://github.com/cyberducttape/StePanel/actions/runs/50711714270)),
and 500-site KVM profile
([50711747072](https://github.com/cyberducttape/StePanel/actions/runs/50711747072))
were queued at report time. This repository gate does not prove installed-host
compatibility, customer data preservation through upgrade and rollback,
external DNS/HTTPS/login, repeated recovery, or a production capacity envelope.
Production remains **NO-GO** until those separate gates have completed and
been reviewed.
