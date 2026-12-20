# Small KVM capacity profile — `4384ae19`

**Date:** 2026-12-20  
**Source:** `4384ae198b5503c2d4a1341c2ba93f994c1f9ef3`  
**Run:** [50583475619](https://github.com/cyberducttape/StePanel/actions/runs/50583475619)  
**Result:** Passed the 25-site profile

The Rocky Linux 9 KVM guest completed install and a 60-second measured
profile with 25 PHP sites, 100 domains, five customer accounts, eight site
clients, four customer probes, and two concurrent 512 MiB backups. The
representative PHP/database write-read succeeded before scale-out and again
after all sites and routes were created.

- All 8,039 HTTPS site-page requests returned HTTP 200; no site request failed.
- The least-privilege database-backed PHP probe confirmed 285 committed writes
  with no failed requests.
- Both heavy backups completed in 22.5 and 55.7 seconds.
- No PHP-FPM pool saturation, listen-queue growth, slow requests, or
  control-plane database-lock errors were observed.
- During the deliberately triggered service restart, admin and customer
  probes recorded 11 and 8 connection failures inside the restart window.
  Readiness returned after 2.1 seconds; no failures occurred outside the
  restart window. The site-page workload continued to return HTTP 200.
- Five sites received five-minute backup schedules. None ran during the
  60-second measured interval; the harness reported no schedule problems.

This verifies the small profile and the restart-window fix on one disposable
Rocky Linux 9 KVM guest. It does not validate the 500-site workload, a
production capacity envelope, external DNS/HTTPS, project-quota enforcement,
or repeated runs. See the JSON and console artifacts in the linked workflow
run for host samples and diagnostics.
