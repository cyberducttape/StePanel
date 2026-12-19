# Exact-product-source installed-host smoke — `8ba62cd4`

**Date:** 2026-12-19  
**Product source:** `8ba62cd43bbb4edadc6f9883450b8a62dbe9fa87`  
**Host:** Ubuntu 24.04, Caddy, MariaDB; disposable systemd host  
**Result:** Pass for the exercised install and recovery scenarios; not production certification

## Hosted evidence

- [Installed-host smoke 50526048609](https://github.com/cyberducttape/StePanel/actions/runs/50526048609) passed on this product source.
- [CodeQL 50526048613](https://github.com/cyberducttape/StePanel/actions/runs/50526048613) passed.
- The host completed its one-iteration recovery matrix and account lifecycle interruption smoke. The randomized account test recorded 18 confirmed SIGKILL interruptions and six completed operations in 24 attempts; subsequent ensure and delete completed successfully.
- SFTP-only OpenSSH, FTPS upload/download, password isolation, and revocation checks passed. Restore-helper interruption recovery also passed.
- The database-backed WordPress recovery proof passed with a measured RTO of **6,344 ms**.
- CI integration [50526048636](https://github.com/cyberducttape/StePanel/actions/runs/50526048636) on this source failed only at `TestFencingTokenRejectsTakenOverLease`: its 50 ms lease expired before the first validity assertion under race instrumentation. The test now uses a five-second lease and explicitly expires it for takeover. The targeted test passed 100 race-instrumented repetitions and the full `internal/operations` package passed under `-race`. The corrected current-source CI integration [50528352493](https://github.com/cyberducttape/StePanel/actions/runs/50528352493) and CodeQL [50528352521](https://github.com/cyberducttape/StePanel/actions/runs/50528352521) passed on `c5a6ada3`.

## Limits observed in the run

The disposable hostname was `panel.example.test`; public DNS, trusted HTTPS,
and external login remained pending. Project quotas were unavailable, and the
Git deployment smoke verified deployment was refused without changing the
live site. This is one disposable-host run and does not establish external
reachability, repeated recovery behavior, or a production capacity envelope.

Production remains **NO-GO**. See the [authoritative release gates](../V1_PRODUCTION_GATES.md).
