# Python app rollback with an unloaded prior unit — `80beeae2`

**Date:** 2026-12-20 UTC  
**Fix source:** `80beeae2`  
**Failure source:** `c92f0a90`  
**Failure run:** [50671353573](https://github.com/cyberducttape/StePanel/actions/runs/50671353573)  
**Result:** Root cause reproduced; local regression and exact-source installed-systemd-container app lifecycle smoke pass; KVM and multi-host verification remain in progress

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

Exact-source CI on `4da96b58`
[50685395273](https://github.com/cyberducttape/StePanel/actions/runs/50685395273),
CodeQL
[50685395268](https://github.com/cyberducttape/StePanel/actions/runs/50685395268),
and release evidence
[50685425221](https://github.com/cyberducttape/StePanel/actions/runs/50685425221)
passed. This source includes the rollback fix and subsequent dependency
updates. The six-host installed-host matrix
[50686428604](https://github.com/cyberducttape/StePanel/actions/runs/50686428604)
is running on `4da96b58`; N-1
[50686448467](https://github.com/cyberducttape/StePanel/actions/runs/50686448467)
is queued, and the 500-site capacity rerun
[50686732183](https://github.com/cyberducttape/StePanel/actions/runs/50686732183)
is pending behind the prior capacity job. The original single-host smoke
[50683307026](https://github.com/cyberducttape/StePanel/actions/runs/50683307026)
passed on `80beeae2`. Its uploaded log explicitly records that the occupied-
port replacement failed with diagnostics and preserved the previous working
release, followed by `app lifecycle smoke passed`. That smoke also verifies
the previously disabled unit remains disabled and inactive after rollback,
then starts and serves the previous release; it runs concurrent Python
deployments and a restart check as well. This runner uses a systemd container
and reports that nftables/application-port routing is unavailable, so it is
not KVM or host-kernel validation. The current-main six-host installed-host
matrix [50686428604](https://github.com/cyberducttape/StePanel/actions/runs/50686428604)
is still running. Repeated recovery, capacity, external connectivity, and
stable-release gates remain open; production is **NO-GO**.
