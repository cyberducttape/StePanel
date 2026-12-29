# XFS quota smoke stopped by scheduled-task systemd error — `52061670121`

The Ubuntu 24.04 XFS quota-enabled install smoke on source
`8f10261e4622ad9f4f1fe07c9c36a18a534eaa9d` failed on December 27, 2026.
The retained guest artifact is
[workflow run 52061670121](https://github.com/cyberducttape/StePanel/actions/runs/52061670121).

## What the artifact proves

- XFS mounted `/var/www` and `/home` with user and project quota enforcement
  active.
- The concurrent over-limit project-quota write was rejected with `ENOSPC`.
  The guest reported about 24 GiB of free space before that check, and the
  quota report showed the configured project hard limit. This is the expected
  XFS quota path, not evidence of filesystem-wide exhaustion.
- The install smoke continued through account, site suspension, restore
  interruption, FTPS, cgroup, and dedicated PHP-FPM checks.
- The later scheduled-task safeguards smoke stopped at `systemctl daemon-reload`
  with `Reload daemon failed: Message recipient disconnected from message bus
  without replying`.

The failure occurred after the quota checks. The artifact therefore does not
support attributing this run's failure to XFS quota enforcement.

## What remains unknown

The smoke's failure trap retained the task unit and timer status and journal,
but not PID 1, D-Bus, systemd-manager, kernel, or resource state. The artifact
does not establish whether the disconnect came from a transient bus/manager
failure, resource pressure, or another cause. Later `systemctl status` calls
worked, but that does not identify the cause of the failed reload. No product
root cause is claimed from this run.

PR #190 updates the scheduled-task smoke failure diagnostics to retain those
manager, D-Bus, kernel, memory, and filesystem details on a subsequent failure.
The exact cause requires a rerun with the expanded diagnostics.

## Release-gate status

This is a failed installed-host run, not a passing quota certification. Its
quota subchecks passed, but the complete smoke did not. A successful full XFS
run on a later product-equivalent source, `0e637cb6`, passed as
[workflow 52254609877](https://github.com/cyberducttape/StePanel/actions/runs/52254609877).
The later source's task smoke and `task-apply` publication path match this
failed run; its `stepanel-appctl` difference is limited to pending-disable
inventory and filtering. That pass shows the disconnect did not reproduce and
was not a deterministic XFS failure, but it does not identify the original
cause or certify the intended release-candidate source. PR #190 adds manager
diagnostics for a future occurrence; exact-source full XFS evidence remains
required.
