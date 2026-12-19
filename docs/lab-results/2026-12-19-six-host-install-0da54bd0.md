# Exact-product-source six-host install matrix — `0da54bd0`

**Date:** 2026-12-19  
**Product source:** `0da54bd0fdb2b619018441c0b79ff9918bbecce8`  
**Run:** [50520759119](https://github.com/cyberducttape/StePanel/actions/runs/50520759119)  
**Result:** Six of six disposable-host install and recovery smokes passed; not production certification

## Matrix results

The run covered Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9, each with
Apache and Caddy plus MariaDB. Every host completed installation, one
recovery-matrix iteration, and the account lifecycle interruption smoke.
Database-backed WordPress recovery proofs passed with these measured RTOs:

| Host | Web server | WordPress recovery RTO |
|---|---|---:|
| Ubuntu 24.04 | Apache | 3,793 ms |
| Ubuntu 24.04 | Caddy | 4,673 ms |
| AlmaLinux 9 | Apache | 4,753 ms |
| AlmaLinux 9 | Caddy | 8,239 ms |
| Rocky Linux 9 | Apache | 4,712 ms |
| Rocky Linux 9 | Caddy | 8,999 ms |

The account interruption smoke passed on all six hosts. Its randomized
24-attempt runs observed between 18 and 24 confirmed interruptions; attempts
that completed before SIGKILL were followed by successful ensure and delete
recovery. Control-plane and worker recovery checks also passed as part of the
installed-host run.

## Limits observed in the run

Each smoke used a disposable systemd host and one recovery iteration. Project
quota enforcement was unavailable, so Git deployment was refused safely
without changing the live site. The test hostname had no public DNS; trusted
HTTPS and external login remained pending on every host. The results do not
establish repeated-recovery reliability, external connectivity, project quota
enforcement, a production capacity envelope, or behavior on physical
production hosts.

The run used product source `0da54bd0`. Subsequent changes through
`b9250314` affect release-gate documentation and the QEMU upgrade harness,
not the installed product code exercised here.

Production remains **NO-GO**. See the [authoritative release gates](../V1_PRODUCTION_GATES.md).
