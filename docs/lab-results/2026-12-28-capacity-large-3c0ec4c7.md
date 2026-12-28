# Large Caddy capacity diagnostic — 2026-12-28

Workflow run: [52254230204](https://github.com/cyberducttape/StePanel/actions/runs/52254230204)  
Source: `3c0ec4c7a123812d688cb2bb285444f3eba6cd93` (product-equivalent, not current PR head)  
Host: KVM, Caddy, HTTPS  
Profile: 500 sites, 2,000 domains, 100 customer accounts, 600-second measured period, eight site clients, four customer probes, two concurrent 512 MiB backups.

## Result

The workflow passed the measured capacity profile. This is one diagnostic run, not production certification or exact-head evidence.

- All 2,002 routes became active. Preview and apply requests took 7,021.637 seconds total: **0.29 routes/second**. This is the main operational concern and makes bulk route provisioning a concrete scalability follow-up.
- Site-page traffic had zero failures: 55,238 baseline requests at p95 121.9 ms and 6,892 requests during the backup workload at p95 147.8 ms.
- A representative PHP/MariaDB site passed before scale-out and after scale-out. The workload confirmed 3,485 database writes and zero failed writes outside the panel restart window.
- The two backups completed in 41.5 and 78.5 seconds, with queue waits of 0.59 and 0.55 seconds.
- PHP-FPM idle-boundary checks passed 9/9 at 62 seconds idle, with no failed or misidentified response. No sampled pool was saturated and no listen queue was observed.
- All 2,000 domain probes succeeded. Tenant isolation probes found no cross-account site-list differences.
- An intentional restart of `stepanel.service` and `stepanel-worker.service` under load returned readiness after 5.1 seconds. It caused 17 admin and 16 customer probe failures inside that restart window; no probe failures were recorded outside it. The panel restart is therefore an observable management-plane interruption, even though it did not disrupt site-page traffic.

## Resource observations

Peak sampled PHP-FPM RSS was 11,901 MiB across 674 children; minimum available host memory was 6,085 MiB. Peak disk write await was 2,125.84 ms and weighted queue depth was 134.81 on `vda`. No FPM `Too many open files`, `fork() failed`, `process.max`, or `max_children` warnings were observed. The write-latency tail warrants investigation; this run does not attribute it to StePanel or establish a certified resource envelope.

## Limits and follow-up

This is one Caddy run on an older product-equivalent source. It does not verify the current PR head, Apache under 500-site load, repeatability, all six installation shapes, quotas, N-1 rollback, externally trusted HTTPS, or production backup/restore certification. The 0.29 routes/second setup result should be addressed with a safe batch route transaction or explained by instrumentation before declaring the 500-site provisioning target ready. The measured restart interruption and disk latency should remain explicit in future profiles.

Raw workflow artifacts were `capacity-report.md`, `capacity-report.json`, `capacity.log`, `install.log`, `results.tsv`, and `console.log` from run 52254230204.
