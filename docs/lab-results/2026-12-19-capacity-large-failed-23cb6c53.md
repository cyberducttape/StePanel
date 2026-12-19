# 500-site KVM capacity profile — gate failure

**Date:** 2026-12-19  
**Product source:** `23cb6c53a3d5228a528c5e7c4143b8fc22f488e2`  
**Host:** Rocky Linux 9, four-CPU GitHub Actions KVM runner  
**Result:** Failed capacity gate; investigation remains open

## Run

[Capacity profile 50485829481](https://github.com/cyberducttape/StePanel/actions/runs/50485829481)
passed boot and installation, then failed the 500-site capacity phase. The
profile carried 500 PHP sites, 2,000 domains, 100 customer accounts, eight
site clients, two concurrent 512 MiB backups, scheduled backups, and a
panel/worker restart under load.

## Observed behavior

- Four of 43,663 PHP page requests timed out without an HTTP response at the
  15-second client limit. Three occurred outside the panel restart window.
- Static-file probes had no failures. The four failures were PHP responses,
  with long time-to-first-byte stalls.
- Both concurrent heavy backups completed (42.8 s and 81.6 s).
- The run did not observe PHP-FPM pool saturation, `fork()` failures, open-file
  exhaustion, `process.max`/`max_children` warnings, or control-plane database
  lock errors.
- During restart, the panel became ready 5.8 s after service restart. Admin
  and customer probes recorded temporary connection refusals within the
  restart window; these were excluded from the outside-window API error gate.

The logs do not establish the cause of the PHP request stalls. This is a real
capacity-gate failure, not a harness-only restart-window failure. A follow-up
profile on `50b7b842` adds concurrent committed PHP database writes and remains
the next evidence point; see
[run 50505167055](https://github.com/cyberducttape/StePanel/actions/runs/50505167055).

This single run does not establish a certified site capacity or production
operating envelope.
