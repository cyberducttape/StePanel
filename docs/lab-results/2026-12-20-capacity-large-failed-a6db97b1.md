# Large KVM capacity run stopped before measurement — `a6db97b1`

**Date:** 2026-12-20  
**Source:** `a6db97b1`  
**Run:** [50537628115](https://github.com/cyberducttape/StePanel/actions/runs/50537628115)  
**Result:** Failed during fixture validation; no capacity measurements were taken

## Observed result

The Rocky Linux 9 KVM guest completed installation and recovery checks, then
created 500 PHP sites and 1,500 alias domains. All 2,000 domains answered.
Before the measured workload began, the least-privilege database-backed PHP
probe returned HTTP 200 with the generic `Site ready` HTML page instead of the
expected database-backed response. The run failed after 11,941 seconds in the
capacity phase.

The captured diagnostic artifact contains no matching SELinux AVC denial.
Therefore, SELinux labeling remains a possible explanation, not a confirmed
cause. The logs show the failure symptom but do not yet identify whether the
request reached the expected PHP file or why the fallback page was returned.

## Follow-up

The later capacity profile validates one representative PHP/database route
before scaling up and collects SELinux, AVC, PHP-FPM, and host pressure data
when that probe fails. A newer exact-source run, [50550978486](https://github.com/cyberducttape/StePanel/actions/runs/50550978486),
was queued on source `a2630c52` at the time of this report. Its result must be
reviewed before treating the fixture issue as resolved. Neither run provides
capacity measurements or production capacity evidence.

The [failed run artifacts](https://github.com/cyberducttape/StePanel/actions/runs/50537628115)
include the capacity log, guest journal, Caddy diagnostics, and install log.
The guest was disposable; no customer data was involved.
