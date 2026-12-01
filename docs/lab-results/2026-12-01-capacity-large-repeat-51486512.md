# Repeated Rocky Linux 9 500-site capacity profile — 51486512

**Workflow:** [Capacity profile (KVM), run 46591350224](https://github.com/cyberducttape/StePanel/actions/runs/46591350224)  
**Source:** `514865127071d85f71b2689747bd70c75b894d9c` (same executable code as the first current-code profile at `f0112223`; intervening changes were documentation and screenshot assets)  
**Result:** workflow PASS; second installed Rocky Linux 9 KVM pass on the same four-logical-CPU runner type.

## Environment and workload

The VM used the Rocky Linux 9 kernel `5.14.0-741.22.1.el9_9.x86_64`, x86_64, and four logical CPUs. Boot, all 24 install smoke/matrix phases, and the large capacity phase passed. The installed service provisioned 500 sites, 2,000 served domains, and 100 customer accounts, then measured 600 seconds with eight HTTPS PHP-site clients, four customer probes, two concurrent 512 MiB backups, and scheduled jobs. The full boot/install/capacity workflow took 9,108 seconds; profile setup took 7,050 seconds.

## Results

- **PHP site traffic:** 72,055 requests, zero HTTP or transport errors. Baseline p50/p95/p99 were 62/93/115 ms; during the two backups they were 68/113/159 ms. The largest baseline response took 14.37 seconds, entirely in time to first byte; the largest during backup took 325 ms. Static probes had zero errors (564 requests).
- **Control-plane APIs:** During the heavy-backup window, `/api/sites`, `/api/jobs`, `/api/sites/overview`, `/api/accounts`, and `/readyz` all had zero errors; p95 ranged from 23.6 to 37.1 ms. The report's baseline admin failures are the connection refusals and readiness 503 inside the intentional restart window.
- **Customer APIs and isolation:** Four customer probes showed no tenant-listing differences. Both customer endpoints had zero errors during backups; p95 was 35.8 ms for hosting and 80.3 ms for site overview. Four customer probe failures occurred inside the intentional restart window.
- **Restart and scheduled work:** The panel and worker were restarted under load. Readiness returned in 1.6 seconds; probes recorded 6 admin and 4 customer failures in that restart window. Five scheduled backups completed without problems.
- **Resources:** CPU averaged 46.7% and peaked at 99.5%. Minimum available memory was 6,568 MiB. PHP-FPM RSS peaked at 9,037 MiB; the master had 3,030 peak descriptors against a 131,072 limit and 523 peak children. No “too many open files,” `fork() failed`, `process.max`, or `max_children` warnings occurred. Metrics covered all 504 available pools at peak, with no site missing an FPM sample.

## Scope and limits

This is the second zero-error pass on the same four-CPU Rocky Linux 9 KVM runner type as [run 46570989998](https://github.com/cyberducttape/StePanel/actions/runs/46570989998). Together the runs provide repeat evidence for the stated workload, including backup traffic, scheduled jobs, tenant probes, and a controlled service restart. They do not certify a production capacity limit: there is no physical-host or different-runner comparison, and the 14.37-second baseline time-to-first-byte outlier needs investigation and repeatability comparison even though it completed successfully. The 10-minute scheduled workload completed five jobs, not a sustained 60/hour trial. The host power-loss and production mount gates also remain open.
