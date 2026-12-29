# Apache capacity route failure (2026-12-29)

## Result

The Rocky Linux 9 KVM Apache capacity run [52505291176](https://github.com/cyberducttape/StePanel/actions/runs/52505291176), source `358114444040a42d00e1221256a2373b87fc3803`, is a failure and provides no completed 500-site capacity result. Boot and installation passed. The profile created 500 sites and stopped while applying the first heavy-backup site's route, before its measured workload.

At 12:28:07 UTC systemd sent Apache PID 24648 `SIGUSR1`; Apache logged that it had configured and resumed listening. Two seconds later systemd recorded `httpd.service: Deactivated successfully`. The route verifier then observed `ActiveState=activating` and `MainPID=0`, and the API correctly returned a retryable HTTP 503 rather than reporting success.

The route transaction restored the previous configuration and service availability. Rollback observed Apache's new PID 1679034 (`NRestarts=1`) and verified the previous route over seven stable observations for 1.56 seconds. This is evidence of recovery, not uninterrupted availability; the duration of any customer-visible interruption was not measured.

## Root-cause status

Confirmed: Apache's main process exited cleanly shortly after acknowledging a graceful reload, and systemd began the configured clean-exit restart. The captured final snapshot showed 16 GiB free disk and 8.7 GiB available memory; the retained kernel tail contained no OOM-kill record. The evidence does not identify why Apache exited, so attributing this to site count, memory exhaustion, or a specific Apache defect would be speculation.

The existing lifecycle helper rejected the operation and rolled it back. Its deterministic delayed-exit test previously used eight polls; the regression was tightened to six polls in the follow-up so the former settling-window boundary is exercised directly. The current error diagnostics also collect systemd exit properties, cgroup task/memory limits, host memory and disk, process state, Linux pressure, service/kernel journals, and Apache's error log. A repeat capacity run with these diagnostics is still needed to establish the trigger.

## Readiness impact

- No route success was reported after Apache left its active state.
- The attempted route was rolled back and the prior route was verified after Apache recovered.
- The 500-site workload did not reach its measurement phase; this run is not a capacity pass.
- Apache exit causality and zero-disruption behavior remain unverified release gates.
