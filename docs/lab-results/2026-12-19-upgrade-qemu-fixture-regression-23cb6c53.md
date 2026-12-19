# QEMU upgrade guest-loss fixture regression — `23cb6c53`

**Date:** 2026-12-19  
**Failed source:** `23cb6c53a3d5228a528c5e7c4143b8fc22f488e2`  
**Current rerun source:** `18df36aa84109bb04c63edb7b55705d19c8e26c9`  
**Production decision:** NO-GO; exact-current N-1 verification is pending

## Observed failure

The eight-case N-1 run
[50485533484](https://github.com/cyberducttape/StePanel/actions/runs/50485533484)
passed seven cases. Its only failure was the v0.7.0 QEMU guest-loss case at
`filesystem_migration`.

The candidate reached the requested journal phase and the QEMU guest was
killed. After reboot, the install journal itself was present at
`/var/lib/stepanel/install-journal/20261219T125636Z-18669.tsv`, but the smoke
harness state file did not contain its `interrupted_journal` reference. The
resume smoke therefore stopped with `missing interrupted journal; operator
investigation required`, before acknowledging or rerunning the candidate
installer. This run does not establish a failed candidate recovery.

The run log and source comparison identify the cause: `23cb6c53` removed the
`sync -- "$smoke_state" /var/lib` operation between appending that journal
reference and creating the guest-loss-ready marker. Current main restores the
sync-before-marker ordering from `8511a073`, and
`scripts/check-smoke-workflow-bounds.sh` now checks that ordering. The local
workflow-bound check and `bash -n deploy/lab/upgrade-smoke.sh` pass.

The reboot log also contains repeated worker startup failures while the
historical v0.7.0 binary reads the fixture's top-level array job state. Since
the upgrade smoke exited before its reviewed recovery and candidate retry,
those messages are diagnostic evidence for the rerun, not a separately
isolated product defect. The earlier all-eight-pass N-1 run
[50491104151](https://github.com/cyberducttape/StePanel/actions/runs/50491104151)
on `8511a073` did complete both guest-loss cases.

## Verification in progress

The complete eight-case N-1 matrix has been dispatched against current main:
[50506844883](https://github.com/cyberducttape/StePanel/actions/runs/50506844883).
It was still running when this report was written. No current-source upgrade
result is claimed until every container and QEMU scenario, including both
guest-loss cases, completes successfully.

See the [authoritative production gates](../V1_PRODUCTION_GATES.md).
