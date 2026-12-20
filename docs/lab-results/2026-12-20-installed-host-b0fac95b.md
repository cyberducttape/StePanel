# Installed-host account and recovery smoke — `b0fac95b`

**Date:** 2026-12-20 UTC  
**Source:** `b0fac95b3a5223dbb46abe741aacedb28c911a63`  
**Workflow:** [Installation smoke run 50555044465](https://github.com/cyberducttape/StePanel/actions/runs/50555044465)  
**Host:** Ubuntu 24.04, Caddy, MariaDB; one installed-host shard and one recovery-matrix iteration  
**Result:** Passed

## Evidence from the installed host

- The exact-source broker unit configures its mount self-test as `ExecStartPre`
  under the loaded systemd sandbox. Installation and subsequent broker-backed
  operations succeeded. The success-path systemd journal was not retained, so
  this run does not provide a separate journal line for the self-test itself.
- The root-broker interruption smoke passed all three broker kill/recovery
  rounds.
- The account lifecycle interruption smoke passed after **23 confirmed
  SIGKILL interruptions in 24 randomized attempts**. The subsequent ensure
  completed the interrupted account creation and the subsequent delete left
  no user, group, or home behind.
- Missing site inventory and incomplete passwd/group NSS enumerations failed
  closed without changing the account identity, home, or data.
- A mount created while account deletion waited for its lifecycle lock was
  preserved, and deletion was refused.
- cPanel import, backup recovery, restore, termination, account suspension,
  deployment recovery, and installed identity-collision repair passed in the
  one-iteration recovery matrix.
- The database-backed WordPress recovery proof passed with a measured **7,711
  ms** restore-to-ready interval on this disposable host.

## Limits

This is one Ubuntu 24.04 host and one recovery iteration on the exact source
above. It is not cross-distribution evidence, does not validate restricted
LXC/OpenVZ/Virtuozzo providers, and does not establish a repeated-recovery or
production RTO guarantee. It also predates the later quota and SELinux test
fixture changes. Production remains **NO-GO** pending current N-1, quota,
cross-platform, capacity, external-connectivity, and operational recovery
evidence.
