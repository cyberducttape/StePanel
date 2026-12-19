# Exact-source installed-host smoke — `0da54bd0`

**Date:** 2026-12-19  
**Product source:** `0da54bd0fdb2b619018441c0b79ff9918bbecce8`  
**Host:** Ubuntu 24.04, Caddy, MariaDB; disposable systemd host  
**Result:** Pass for the exercised install and recovery scenarios; not production certification

## Hosted evidence

- [CI integration 50519910347](https://github.com/cyberducttape/StePanel/actions/runs/50519910347) passed on this exact source, including the sharded race tests.
- [CodeQL 50519910386](https://github.com/cyberducttape/StePanel/actions/runs/50519910386) passed.
- [Installed-host smoke 50519910435](https://github.com/cyberducttape/StePanel/actions/runs/50519910435) passed on this exact source.
- The installed host completed one recovery-matrix iteration and its account lifecycle interruption smoke. The randomized interruption test confirmed **24 interruptions in 24 attempts**; ensure then completed provisioning and delete removed the account.
- Control-plane database outage recovery, root-broker interruption, restore-helper interruption, cPanel import/restore interruption, backup/restore interruption, and account suspension recovery checks passed.
- The database-backed WordPress recovery proof passed with a measured RTO of **14,151 ms**. This is one disposable-host measurement, not an RTO guarantee.

## Limits observed in the run

Installer output explicitly left public DNS, trusted HTTPS, and external login
pending because the disposable host used `panel.example.test`. Project quotas
were unavailable; Git deployment was refused without changing the live site.
The host ran one recovery iteration. The result does not establish external
reachability, repeated recovery behavior, quota enforcement, or a production
capacity envelope.

At the time this report was reviewed, the exact-source N-1 matrix
[50519957391](https://github.com/cyberducttape/StePanel/actions/runs/50519957391)
and six-host installation matrix
[50520759119](https://github.com/cyberducttape/StePanel/actions/runs/50520759119)
were still running. Their results are not included here.

Production remains **NO-GO**. See the [authoritative release gates](../V1_PRODUCTION_GATES.md).
