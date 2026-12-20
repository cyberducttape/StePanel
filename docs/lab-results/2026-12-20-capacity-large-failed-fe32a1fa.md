# 500-site KVM capacity profile failure (`fe32a1fa`)

Run: [GitHub Actions 50599731932](https://github.com/cyberducttape/StePanel/actions/runs/50599731932)  
Source: `fe32a1fa4c24ac3d4145706517063136ba4238d2`  
Environment: Rocky Linux 9 KVM guest, four logical CPUs, 10 GiB RAM  
Profile: 500 sites, 2,000 domains, 100 accounts, 600 seconds measured load

## Result

Installation completed, but the capacity gate failed. Of 72,544 HTTPS site
requests, 72,543 returned HTTP 200 and one request for `cap-379.localhost`
timed out. The request took 15.036 seconds, including 14.2 seconds establishing
TCP and 15.015 seconds to first byte. This was outside the planned panel
restart window. The single timeout is a capacity-gate failure; the run is not
a pass.

The MariaDB-backed PHP probe completed 3,657 requests and confirmed 3,657
committed writes. Five scheduled backup jobs completed without reported
problems. Both heavy backup operations completed in 30.3 and 54.8 seconds.
Panel readiness returned 4.2 seconds after the planned restart.

## Diagnostic evidence and limits

The request's most recent per-site PHP-FPM sample reported one active worker,
no saturation, and an empty listen queue, but the sample was 63.5 seconds old.
The overall sample set recorded a CPU peak of 99.8%. On `vda`, maximum sampled
write latency was 499.34 ms and weighted queue depth reached 119.13 during the
run. These are correlations and do not establish that CPU or storage caused
the timeout. At the timeout observation, the per-site sample was stale, so it
cannot rule out a short FPM or request-queue event.

The run persisted its report and raw resource samples after failure. The
artifact contains `capacity-report.json`, `resource-samples.jsonl`, and
`iostat`, `pidstat`, PSI, socket, cgroup, journal, Caddy, and PHP diagnostics.
No product or test timeout was increased to make the gate pass.

## Follow-up

The current-source large KVM rerun was dispatched as
[50631786447](https://github.com/cyberducttape/StePanel/actions/runs/50631786447)
on `0cd9251f` and was queued when this report was written. It must complete and
be reviewed before drawing conclusions about the later instrumentation. A
repeat pass would still be one measurement, not a certified production
capacity envelope.
