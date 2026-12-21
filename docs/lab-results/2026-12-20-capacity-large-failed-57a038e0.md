# 500-site KVM capacity profile failure — `57a038e0`

**Date:** 2026-12-20  
**Source:** `57a038e0fb63c292667c38c24463d3cd1a9c9f11`  
**Run:** [50645778341](https://github.com/cyberducttape/StePanel/actions/runs/50645778341)  
**Host:** Rocky Linux 9 KVM guest, four logical CPUs, 10 GiB RAM  
**Result:** installation passed; capacity gate failed

## Workload and result

The run installed StePanel and completed 24 install/recovery checks, then
created 500 PHP sites, 1,500 aliases, and 100 customer accounts. All 2,000
domains responded before the 600-second profile with eight site clients,
database-backed PHP writes, scheduled backups, two concurrent 512 MiB backup
operations, and a panel restart under load.

The profile recorded 59,760 website requests and failed the capacity gate on
two requests that reached the 15-second read timeout: `cap-369.localhost` at
472.8 seconds and `alias1-cap-277.localhost` at 591.0 seconds. Both were
outside the planned panel restart window. Static-file probes had no failures.
The database-backed PHP fixture confirmed 3,442 commits with no failed writes.
Five scheduled backups completed without reported problems. The panel became
ready 4.9 seconds after the planned restart; admin and customer connection
refusals were confined to that restart window.

## Diagnostic evidence and limits

The sampled FPM data showed no saturated pools, queued requests, slow requests,
or FPM limit warnings. There were no control-plane database-lock errors. One
FPM sample was unavailable and the oldest sample reached 77.9 seconds, so the
samples cannot rule out a short event at either timeout.

The guest's `vda` write latency peaked at 1,742.68 ms, with a weighted queue
depth of 129.45; its write throughput peaked at 251.3 MiB/s. Those measurements
show severe storage pressure during the run, but do not establish that storage
caused the later request timeouts. The run is on older source and does not by
itself prove a defect in the current product tree.

## Follow-up

The exact-source large KVM run
[50671355472](https://github.com/cyberducttape/StePanel/actions/runs/50671355472)
on product source `c92f0a90` was later cancelled by the workflow owner after
2h41m; it produced an artifact but no completed capacity result. A new
500-site run on current source `3c663bc0`
([50711747072](https://github.com/cyberducttape/StePanel/actions/runs/50711747072))
has been queued. Review a completed current-source run before drawing
conclusions about capacity. No request timeout was increased to make a run
pass.

The [failed run artifacts](https://github.com/cyberducttape/StePanel/actions/runs/50645778341)
include `capacity-report.json`, resource samples, `iostat`, `pidstat`, cgroup,
socket, journal, Caddy, and PHP diagnostics. The guest was disposable; no
customer data was involved.
