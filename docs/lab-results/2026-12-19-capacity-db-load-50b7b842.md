# Capacity profile database-write workload — `50b7b842`

**Date:** 2026-12-19  
**Code source:** `50b7b842e794c3f30a99f9164eec9256369e1f38`  
**Production decision:** NO-GO; runtime validation is pending

## Change

The KVM capacity profile now creates a disposable site-owned database and
serves a PHP probe through the site's real web-server route and PHP-FPM pool.
The probe uses only its least-privilege site credentials. During the measured
load, two clients issue bounded inserts against one counter row and read the
counter back. The report records successful commits, latency, failures, and
whether errors fell inside the planned panel/worker restart window. The run
fails if it cannot confirm at least one measured commit.

SQL setup is done once before measurement. Every measured request checks the
write and read results, so an HTTP 200 without a verified database mutation is
not counted. The PHP fixture is owner-readable only and is created on the
disposable capacity guest.

## Verification

- `python3 -m py_compile deploy/lab/capacity-profile.py deploy/lab/test_capacity_profile.py` passed.
- `python3 -m unittest deploy/lab/test_capacity_profile.py` passed all 25 tests, including engine-specific probe generation, credential non-disclosure in generated source, malformed responses, database client admission, and bounded HTTP diagnostics.
- `git diff --check` passed.
- Commits `bf3dc6bd` and `50b7b842` were pushed to `main` as `stephan.loesevitz@gmail.com` over SSH.

Exact-source [CodeQL 50505108323](https://github.com/cyberducttape/StePanel/actions/runs/50505108323)
passed. The CI integration
[50505108379](https://github.com/cyberducttape/StePanel/actions/runs/50505108379)
and installed-host smoke
[50505108341](https://github.com/cyberducttape/StePanel/actions/runs/50505108341)
were still running when this report was written.
The runtime capacity profile was queued as
[50505167055](https://github.com/cyberducttape/StePanel/actions/runs/50505167055)
against this exact source. The earlier capacity profile
[50485829481](https://github.com/cyberducttape/StePanel/actions/runs/50485829481)
was still running on `23cb6c53` and does not exercise these new requests.

## Limits

This profile provides concurrent database-backed PHP traffic while measuring
one KVM host. It does not by itself establish the certified production
capacity envelope, test public DNS or trusted external HTTPS, or replace
separate worker-interruption, disk-exhaustion, rollback, and repeated recovery
drills. SQL semantics and the generated PHP must still pass the queued
installed KVM run before this workload is treated as runtime evidence.

See the [authoritative production gates](../V1_PRODUCTION_GATES.md).
