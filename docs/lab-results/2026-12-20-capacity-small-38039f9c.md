# Small Rocky KVM capacity profile — `38039f9c`

**Date:** 2026-12-20  
**Run:** [50575502383](https://github.com/cyberducttape/StePanel/actions/runs/50575502383)  
**Result:** Passed the 25-site profile; not a 100+ site capacity certification

## Workload and results

The Rocky Linux 9 KVM guest installed StePanel and ran a 60-second measured
profile with 25 PHP sites, 100 domains, five customer accounts, four tenant
probes, two concurrent database-write clients, and two 512 MiB backup jobs.
All 7,630 site requests returned HTTP 200. Under the heavy-backup phase, total
request p95 was 86.8 ms and p99 was 105.8 ms. The least-privilege PHP database
probe completed 282 committed writes without a failed request. Both heavy
backups completed, and the panel became ready 1.3 seconds after its restart.

One `/readyz` request returned 503 inside the measured panel restart window
while the off-site backup target probe was still in progress. No admin or
customer probe failed outside the restart window. There were no saturated
PHP-FPM pools, queued FPM requests, control-plane database-lock errors, or
PHP-FPM resource warnings in the report.

## Limits

This run used source `38039f9c`, before the capacity probe safety helper and
regression test in `695b9926` and the later Caddy routing contract test in
`9166f2bd`. It validates the small profile and the Caddy-readable PHP probe
permissions at that source. It does not resolve the previously observed
timeouts in a 500-site profile, certify a supported site-count envelope, or
provide production capacity evidence. The report and host diagnostics are
preserved as the workflow artifact.
