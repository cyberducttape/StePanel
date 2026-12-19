# Six-host installed-host matrix — `348d16a4`

**Date:** 2026-12-19  
**Source:** `348d16a403fec894da04590b4e1b15e515b5266f`  
**Run:** [50530676613](https://github.com/cyberducttape/StePanel/actions/runs/50530676613)  
**Result:** Six of six installed-host install and recovery smokes passed; not production certification

## Matrix results

The run covered Ubuntu 24.04, AlmaLinux 9.9, and Rocky Linux 9.9, each with
Apache or Caddy and MariaDB. Every host completed installation, one
recovery-matrix iteration, database-backed WordPress recovery, and the account
interruption smoke.

| Host | Web server | WordPress recovery RTO | Confirmed account SIGKILLs |
| --- | --- | ---: | ---: |
| Ubuntu 24.04 | Apache | 5,479 ms | 24/24 |
| Ubuntu 24.04 | Caddy | 4,507 ms | 23/24 |
| AlmaLinux 9.9 | Apache | 4,657 ms | 24/24 |
| AlmaLinux 9.9 | Caddy | 8,221 ms | 23/24 |
| Rocky Linux 9.9 | Apache | 4,715 ms | 24/24 |
| Rocky Linux 9.9 | Caddy | 5,394 ms | 23/24 |

All six interruption tests report that the next `account-ensure` completed the
account and the next `account-delete` removed it. Mount-protection checks,
including same-filesystem bind mounts, also passed on all six hosts. SFTP,
FTPS, password isolation, and credential revocation checks passed.
The root-broker interruption smoke also passed on all six hosts, including
three broker interruption delays per host.

## Limits

Each host used a disposable systemd container and one recovery iteration. The
WordPress RTOs are individual smoke measurements, not service objectives or a
production capacity claim. Project quotas were unavailable; Git deployment
was refused without changing the live site. The test hostname had no public
DNS, so trusted HTTPS and external login remained pending. Python 3.12/3.13
runtime-change checks were skipped on the three Enterprise Linux hosts because
those runtimes were unavailable.

This matrix ran on `348d16a4`. The subsequent `d1e54625`, `508d373f`, and
`915186f7` commits add the TTY-only bootstrap welcome menu and its tests and
documentation; they do not change the installed panel, broker, or account
runtime exercised by this matrix. The bootstrap PTY and contract tests passed
locally on `915186f7`. Current-source CI then found ShellCheck warning SC2188
in the PTY test; the redirection is corrected locally and awaiting a CI rerun.

Production remains **NO-GO**. See the [authoritative release gates](../V1_PRODUCTION_GATES.md).
