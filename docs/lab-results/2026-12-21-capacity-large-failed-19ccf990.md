# 500-site KVM capacity profile failure — `19ccf990`

**Date:** 2026-12-21 (reviewed 2026-12-25)  
**Source:** `19ccf99039a800fac6bf9d711feab28062687450` (product code identical to `ad49012d`; only capacity lab code differs)  
**Run:** [50861688523](https://github.com/cyberducttape/StePanel/actions/runs/50861688523)  
**Host:** Rocky Linux 9 KVM guest, four logical CPUs, kernel `5.14.0-741.22.1.el9_9`  
**Result:** installation passed (24 smoke/matrix checks); capacity gate failed

## Workload and result

The profile created 500 PHP sites, 1,500 aliases (2,000 served domains), and
100 customer accounts in 11,537 seconds of setup, then measured 600 seconds
with eight site clients, two database-backed PHP writers, five sites on a
five-minute backup schedule, two concurrent 512 MiB backups from 150 seconds,
and a controlled panel restart.

Of 58,276 site requests, 3 failed, all at the 15-second read timeout with no
first byte: `alias1-cap-045.localhost` at 49.4 s and `cap-277.localhost` plus
`alias3-cap-277.localhost` together at 303.6 s. In each, TCP connect and TLS
finished in milliseconds; the whole wait was for the first byte. Ten
successful PHP requests took 2.4–10.6 seconds, also entirely first-byte wait.
Site p95 was 128 ms at baseline and 150 ms during the heavy backups. Static
file probes had 0 failures in 555.

Everything else passed: 3,426 confirmed database commits with no failed
writes, both heavy backups completed (36 s and 76 s), five scheduled backups
ran with no problems, 0 tenant-isolation differences, 0 control-plane lock
errors, and the panel was ready again 4.6 s after the restart. Admin and
customer probe failures all fell inside that restart window. The gate failed
only on the three site timeouts.

## Cause assessment

The failures match the PHP-FPM `ondemand` idle-worker race already documented
as a known limitation in [PERFORMANCE.md](../PERFORMANCE.md#php-fpm-idle-workers-known-limitation)
and reproduced off-host on 2026-11-21 (about 1 in 5,186 requests at this
traffic shape). In php-src `fpm_process_ctl.c`, `fpm_pctl_on_socket_accept`
forks no worker while any child still counts as idle. The `ondemand` branch
of idle maintenance sends SIGQUIT to a child past `pm.process_idle_timeout`
without checking for pending connections. The listening-socket event is
edge-triggered (`FPM_EV_READ | FPM_EV_EDGE`). A connection that arrives
between that SIGQUIT and the child's exit therefore waits until another
connection reaches the same pool.

This run's evidence is consistent with that mechanism:

- The waits are single-pool and all first-byte: `cap-277` and its alias, which
  share one pool, stalled together.
- Pools are mostly quiet: about 97 requests per second over 504 pools is one
  request per pool every ~5 s, close to the 10-second idle timeout, so idle
  kills are frequent.
- Sampled FPM state showed no saturation, listen queue, slow requests, or
  descriptor or `max_children` warnings.

The run does not prove the mechanism: FPM samples were up to 78 s old, and the
PHP-FPM master's per-child exit log is not in the captured journal window.

The lab also mis-attributed FPM evidence for alias domains: it looked up a
site named after the alias's first label (`alias3-cap-052`), so nine of the
ten slow samples recorded `sampled: false`. `site_for_domain` in
`deploy/lab/capacity-profile.py` now maps `aliasN-<site>` to `<site>`, with a
regression test.

## Follow-up

No request timeout was increased. The remaining decision is the product
default (keep a 10-second `ondemand` idle timeout, lengthen it, or change
process manager), recorded in [V1_PRODUCTION_GATES.md](../V1_PRODUCTION_GATES.md).

The [run artifacts](https://github.com/cyberducttape/StePanel/actions/runs/50861688523)
include `capacity-report.json`, resource samples, `iostat`, `pidstat`, cgroup,
socket, journal, Caddy, and PHP diagnostics. The guest was disposable; no
customer data was involved.
