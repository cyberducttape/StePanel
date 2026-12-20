# Python app rollback with an unloaded prior unit — `80beeae2`

**Date:** 2026-12-20 UTC  
**Fix source:** `80beeae2`  
**Failure source:** `c92f0a90`  
**Failure run:** [50671353573](https://github.com/cyberducttape/StePanel/actions/runs/50671353573)  
**Result:** Root cause reproduced from the installed-host artifact; local regression passes; exact-source installed-host verification is pending

## Failure

The quota-enabled Ubuntu 24.04/Caddy installation completed its quota checks,
including an `EDQUOT` rejection. It then failed the Python app lifecycle smoke
when a deliberately occupied port caused a candidate release to fail. The
rollback restored a previously disabled unit, but `systemctl reset-failed`
returned `Unit ... not loaded`. The smoke consequently could not verify the
restored state and exited with failure.

The artifact log shows the listener collision, candidate Gunicorn failure,
and the reset-failed error. The occupied port was the intended fault fixture;
the defect was rollback treating an unloaded, disabled unit as a failed
cleanup operation.

## Fix and regression coverage

`stepanel-appctl` now inspects the restored unit's `LoadState` before clearing
the failed state. It calls `reset-failed` for loaded units, treats `not-found`
as having no loaded failed state to clear, and fails closed if inspection
fails or systemd reports an unexpected state. The Python listener ownership
test covers loaded, not-found, unexpected-state, and inspection-failure
responses.

Local checks passed:

- `bash scripts/test-python-listener-ownership.sh`
- `bash -n deploy/integrations/stepanel-appctl scripts/test-python-listener-ownership.sh`
- `git diff --check`

## Verification still pending

Exact-source CI [50683307048](https://github.com/cyberducttape/StePanel/actions/runs/50683307048)
and installed-host smoke
[50683307026](https://github.com/cyberducttape/StePanel/actions/runs/50683307026)
are running on `80beeae2`. CodeQL
[50683307079](https://github.com/cyberducttape/StePanel/actions/runs/50683307079)
passed. The installed-host app lifecycle smoke must pass its occupied-port
case before the fix is considered validated on a real systemd installation.
This finding does not close the repeated-recovery, capacity, external
connectivity, or stable-release gates; production remains **NO-GO**.
