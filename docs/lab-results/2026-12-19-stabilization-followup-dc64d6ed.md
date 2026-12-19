# Stabilization follow-up — `dc64d6ed`

**Date:** 2026-12-19  
**Current source:** `dc64d6ed`  
**Production decision:** NO-GO

## Changes and exact-source checks

The historical PHP-FPM pool upgrade assertion now distinguishes “setting not
found” from an inspection error. It fails if no expected pool was inspected,
and rejects unsafe links, duplicate settings, partial migrations, and grep
failures. The regression script passes on this source.

- [CI integration run 50471609312](https://github.com/cyberducttape/StePanel/actions/runs/50471609312) passed, including Go tests, race tests, coverage, recovery/ENOSPC drills, static checks, shell lint, and UI E2E.
- [CodeQL run 50471609226](https://github.com/cyberducttape/StePanel/actions/runs/50471609226) passed.
- [Default installed-host smoke 50471609234](https://github.com/cyberducttape/StePanel/actions/runs/50471609234) passed on Ubuntu 24.04, Caddy, and MariaDB.
- [Six-host installation matrix 50469242105](https://github.com/cyberducttape/StePanel/actions/runs/50469242105) passed on the immediately preceding source `b63afeb8`: Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 with Apache and Caddy. The subsequent source changes only QEMU test durability and the PHP-FPM assertion's error handling.
- [N-1 upgrade matrix 50470287399](https://github.com/cyberducttape/StePanel/actions/runs/50470287399) passed on `e8eb3d1c` across all eight v0.6.0/v0.7.0 scenarios: container and QEMU, ordinary upgrades and interruption recovery. Both QEMU filesystem-migration guest-loss cases passed with direct-sync guest storage. The final assertion-only change was separately exercised by current-head CI and its focused regression script.
- The local `make production-gate` passed: Go tests and race shards, coverage targets, recovery drills, control-plane benchmarks, 200-site mixed load, docs checks, workflow contracts, and shell checks. The focused PHP-FPM migration and upgrade assertion scripts also passed, including injected command failures.

## Remaining release limits

These runs improve installer and upgrade confidence; they are not production
certification. Public DNS, trusted HTTPS and external login remain unverified.
SFTP credentials and permissions, backup schedules and signatures across
rollback, repeated production recovery, real-host namespace/filesystem
compatibility, physical power-loss behavior, and a measured 100+ site capacity
envelope still need evidence. The N-1 fixture's local HTTPS checks use
`curl -k`, so they do not prove certificate trust from an external network.

Production remains **NO-GO**. See the [authoritative production gates](../V1_PRODUCTION_GATES.md).
