# 500-site KVM capacity run — 2026-12-20

**Workflow:** [50631786447](https://github.com/cyberducttape/StePanel/actions/runs/50631786447)  
**Source:** `0cd9251f9fd4d8460a7da336679cc6e316cb4ace`  
**Host:** Rocky Linux 9 KVM, four logical CPUs  
**Result:** workload completed successfully; one run, not production certification

## Installed-host checks before load

The same guest completed the 24-check installation phase with SELinux
enforcing. Its SFTP upload, cPanel/cpmove imports, backup and restore, and
WordPress recovery smokes passed; the checks validate expected labels when
SELinux is active. The Git release smoke explicitly reported that its
activated-file SELinux labels passed. These checks cover representative upload,
migration, restore, and deployment paths on this Rocky guest, not every
customer workflow or SELinux policy.

## Workload

- 500 PHP sites, 2,000 domains, and 100 hosting accounts.
- 600 seconds of customer website traffic at eight clients per site.
- Two concurrent 512 MiB backup operations.
- Four customer probes and five scheduled backup jobs.
- Panel restart during load, followed by readiness and request checks.

## Results

- 70,093 website requests; zero errors.
- 3,708 database-backed PHP requests and committed writes; zero errors outside
  the planned panel restart window.
- Customer endpoint probes recorded 10 connection-refused observations during
  the planned restart window, and none outside it. Admin probes recorded 10
  connection-refused observations and one temporary readiness 503 during the
  same recovery window. Panel readiness returned after 3.3 seconds.
- Both concurrent 512 MiB backup operations completed (22.7 and 53.2 seconds).
- Five scheduled jobs completed; four customer probes ran; no tenant isolation
  failures; no control-plane lock errors; all 39 FPM diagnostic scrapes passed.
- CPU peaked at 99.7%; available memory stayed above 6,531 MiB. The highest
  sampled device write latency was 313 ms during the workload. No PHP/FPM
  saturation or request timeout was recorded.

The recorded failures are confined to the intentionally restarted panel's
availability window. They are not evidence of a zero-interruption restart.
This single run does not establish a production capacity envelope, repeated
recovery reliability, performance on other VM shapes, or physical-host
behavior. See the run artifact `capacity-report.json` and per-sample resource
diagnostics for full details.
