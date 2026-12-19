# Exact-source installed-host smoke — `4aece66b`

**Date:** 2026-12-19  
**Product source:** `4aece66b3fcb03dabe0406e55d83943990f999da`  
**Host:** Ubuntu 24.04, Caddy, MariaDB; disposable systemd host  
**Result:** Pass for the exercised install and recovery scenarios; not production certification

## Hosted evidence

- [CI integration 50512409905](https://github.com/cyberducttape/StePanel/actions/runs/50512409905) passed on this exact source, including the shell and PHP-FPM regression tests.
- [CodeQL 50512409961](https://github.com/cyberducttape/StePanel/actions/runs/50512409961) passed.
- [Installed-host smoke 50512409836](https://github.com/cyberducttape/StePanel/actions/runs/50512409836) passed. The host completed its one-iteration recovery matrix and account lifecycle interruption smoke.
- The account test recorded 22 confirmed SIGKILL interruptions in 24 randomized attempts; subsequent ensure and delete recovered successfully. Missing site inventory and incomplete NSS enumeration both failed closed.
- SFTP-only OpenSSH, FTPS upload/download, password isolation, and revocation checks passed.
- Backup, restore, and database-restore worker interruption checks passed.
- The database-backed WordPress recovery proof passed with a measured RTO of **6,574 ms**.

## Limits observed in the run

Installer output explicitly left public DNS, trusted HTTPS, and external login
pending because the disposable host used `panel.example.test`. Project quotas
were unavailable; the Git deployment smoke verified deployment was refused
without changing the live site. This is one disposable-host run and does not
establish external reachability, repeated recovery behavior, or a production
capacity envelope.

The product/runtime code on current `main` matches this tested source. The
later `7d87ba9e` and `4aece66b` changes harden the upgrade smoke harness for
quiescent historical audit verification and v0.6.0's missing worker unit;
CI integration and CodeQL cover those changes. The full eight-case N-1 rerun
[50512722820](https://github.com/cyberducttape/StePanel/actions/runs/50512722820)
passed all eight scenarios, including both v0.6.0 and v0.7.0 QEMU guest-loss
recovery cases and the container interruption cases. This closes the current
N-1 matrix run, but does not establish external connectivity, repeated
recovery, or production rollback certification.

Production remains **NO-GO**. See the [authoritative release gates](../V1_PRODUCTION_GATES.md).
