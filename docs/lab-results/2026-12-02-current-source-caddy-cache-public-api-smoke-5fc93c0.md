# Current-source Caddy cache and public API smoke

**Result:** PASS for the scoped installed-host smoke. Production readiness
remains **NO-GO**.

## Run

- Source: `5fc93c09e0ade4acbf6f79313a879a77d3a6ecc5`
- Workflow: [Installation smoke run 46820131094](https://github.com/cyberducttape/StePanel/actions/runs/46820131094)
- Host: Ubuntu 24.04, Caddy, MariaDB, disposable systemd container
- Outcome: successful install, installed-host smoke, and cleanup
- WordPress HTTPS/database recovery RTO: **8,088 ms**

## Caddy cache checks

The installed Caddy build loaded the configured Otter storage with a pool size
of 1,024. The smoke fetched a CSS fixture, changed its contents at the same
URL, and verified that Caddy still served the first version with
`Cache-Status: Souin; hit; ... detail=OTTER`.

The smoke then required both a public `GET` of the cache-management listing
endpoint and a public `PURGE` of its flush endpoint to return an error status.
The cached CSS response remained the first version after those requests. After
the privileged `stepanel-proxyctl cache-clear` helper ran, the same URL served
the updated version. The workflow completed successfully, so all of these
assertions passed.

## Limits

The disposable host did not enforce project quotas; Git deployment was refused
and the existing site remained unchanged. This is one Ubuntu disposable-host
pass. It does not establish repeated recovery, real production-mount, physical
power-loss, six-host, or production-capacity certification. Production remains
**NO-GO**; see [the production gates](../V1_PRODUCTION_GATES.md).
