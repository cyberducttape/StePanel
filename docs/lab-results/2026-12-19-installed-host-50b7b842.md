# Exact-source installed-host smoke — `50b7b842`

**Date:** 2026-12-19  
**Product source:** `50b7b842e794c3f30a99f9164eec9256369e1f38`  
**Host:** Ubuntu 24.04, Caddy, MariaDB; disposable systemd host  
**Result:** Pass for the exercised install and recovery scenarios; not production certification

## Hosted evidence

- [CI integration 50505108379](https://github.com/cyberducttape/StePanel/actions/runs/50505108379) passed on this exact source, including the migration failure-injection and historical PHP-FPM pool assertion tests.
- [CodeQL 50505108323](https://github.com/cyberducttape/StePanel/actions/runs/50505108323) passed.
- [Installed-host smoke 50505108341](https://github.com/cyberducttape/StePanel/actions/runs/50505108341) passed. The host installed StePanel and completed its one-iteration recovery matrix, account lifecycle smoke, SFTP/FTPS checks, and database-backed WordPress recovery proof.
- The account interruption test recorded 23 confirmed SIGKILL interruptions in 24 randomized attempts; subsequent ensure and delete operations recovered successfully. Fail-closed site-registry and NSS enumeration checks passed.
- The WordPress recovery proof passed after database outage and restore, with a measured RTO of **7,792 ms**.

## Limits observed in the run

The host did not verify public DNS, trusted HTTPS, or external login. Its
installer output explicitly reported those checks as pending because the test
hostname was not publicly routed. The panel's local reverse-proxy route was
also pending for that test hostname. The deployment recovery smoke reported
that project quotas were unavailable and confirmed that Git deployment was
refused without changing the live site. This is one disposable-host run; it
does not establish repeated recovery behavior, customer login from the public
internet, or a production capacity envelope.

The current `main` product/runtime code is unchanged from this source; later
commits update documentation and add diagnostics to the upgrade smoke
harness. The exact-source N-1 rerun
[50506844883](https://github.com/cyberducttape/StePanel/actions/runs/50506844883)
and the 500-site capacity profiles are tracked separately and were still
running when this report was prepared.

Production remains **NO-GO**. See the [authoritative release gates](../V1_PRODUCTION_GATES.md).
