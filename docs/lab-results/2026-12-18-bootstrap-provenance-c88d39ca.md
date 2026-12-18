# Bootstrap provenance and current-head validation — `c88d39ca`

**Date:** 2026-12-18  
**Source:** `c88d39ca6b203fac9de7404e9228c6e857957483`  
**Production decision:** NO-GO

## Changes and completed checks

The Edge workflow now packages the bootstrap script from the same tested
commit as its prebuilt bundles. The archive is commit-named, checksummed and
included in GitHub build-provenance attestations. The installation guide
documents a verify-before-execute route and the bootstrap accepts the
artifact's pinned full commit SHA for Edge installs. Versioned release
archives include the bootstrap script and the artifact verifier checks its
presence and syntax.

On this exact source:

- [CI integration run 50405976159](https://github.com/cyberducttape/StePanel/actions/runs/50405976159) passed, including Go tests, race tests, coverage floors, recovery/ENOSPC drills, static checks, container checks, and UI E2E.
- [CodeQL run 50405976174](https://github.com/cyberducttape/StePanel/actions/runs/50405976174) passed.
- [Documentation run 50405976186](https://github.com/cyberducttape/StePanel/actions/runs/50405976186) passed.
- Local bootstrap packaging, deterministic archive, pinned checkout, release-contract, documentation-link, PHP-FPM migration failure-injection, and historical pool assertion tests passed.
- [Edge publication run 50408759496](https://github.com/cyberducttape/StePanel/actions/runs/50408759496) published the c88d39ca bootstrap and both architecture bundles. I downloaded the published bootstrap, verified its SHA-256, ran `gh attestation verify` with the documented workflow identity and `refs/heads/main`, and checked its exact two archive members and embedded commit.

## Hosted tests still running

- [Push installation smoke 50405976205](https://github.com/cyberducttape/StePanel/actions/runs/50405976205) is testing Ubuntu 24.04, Caddy, and MariaDB.
- [Six-host installation matrix 50409189155](https://github.com/cyberducttape/StePanel/actions/runs/50409189155) was dispatched for all Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 Apache/Caddy combinations; its host-selection job is queued.
- [Exact-head N-1 matrix 50406017753](https://github.com/cyberducttape/StePanel/actions/runs/50406017753) is queued behind the previous N-1 run.
- At 23:20 UTC, prior N-1 run [50400755066](https://github.com/cyberducttape/StePanel/actions/runs/50400755066), on `9eb7fa7e`, had passed six of eight scenarios, with two QEMU filesystem-migration scenarios active. It was cancelled at 23:28 UTC after the exact-source c88d39ca matrix was dispatched. This partial run is not certification.

## Release limits

This evidence validates repository changes and CI, not a production host.
Public DNS, trusted HTTPS from an external network, and external login remain
unverified. SFTP continuity through rollback, repeated recovery on production
hosts, physical power-loss behavior, and a certified capacity envelope also
remain open. No release gate is closed by this report; production remains
**NO-GO**.
