# StePanel state and disaster-recovery contract

This document is the canonical inventory for StePanel state. The production
control-plane database is authoritative; legacy JSON files are migration inputs
only and must not be treated as an independent live source after migration.

| State | Canonical storage | Backup | Secret-bearing | Recovery action |
| --- | --- | --- | --- | --- |
| Jobs, leases, retries, cancellation | `STEPANEL_CONTROL_PLANE_DB` (`jobs`) | Required | May contain encrypted payloads | Restore DB, then reconcile leases |
| Customer accounts and site ownership | Control-plane DB (`accounts`, `tenant_sites`) | Required | Password hashes, encrypted TOTP | Restore DB and `STEPANEL_ACCOUNT_KEY` |
| Sessions and API tokens | Control-plane DB (`sessions`, `api_tokens`) | Required | Session/token hashes | Restore DB; rotate credentials if exposed |
| TOTP replay counters | Control-plane DB (`totp_replay`) | Required | No | Restore DB; stale codes remain rejected |
| Transactional panel state | Control-plane DB (`state_blobs`) | Required | Depends on feature | Restore DB and encryption keys |
| Audit chain | `STEPANEL_AUDIT_LOG` and `.state` | Required | HMAC key required | Restore together with audit key and verify |
| Runtime configuration | `/etc/ste-panel.env` or deployment secret store | Required | Yes | Restore with matching keys |
| Site recovery journals and prior web-server configurations | `STEPANEL_RECOVERY_ROOT` | Required during active changes | May include HTTP-auth hashes | Reconcile journals; use retained vhost snapshots for operator-guided route rollback |
| Site data and local backups | `STEPANEL_WEB_ROOT`, `STEPANEL_HOME_ROOT` (hosting-account homes, ADR-0007), `STEPANEL_BACKUP_ROOT` | Required | Customer data | Restore files and database data separately |
| Git trust and deploy keys | `/etc/stepanel/git-known-hosts`, `/etc/stepanel/git-keys` | Review/regenerate | Yes | Review or regenerate per site |
| rclone/provider configuration | `RCLONE_CONFIG` and provider secret store | External requirement | Yes | Re-provision and validate destination |
| Legacy JSON stores | Paths beside `STEPANEL_JOB_STATE` | Migration-only | Some are sensitive | Preserve during upgrade until migration verified |
| Pre-migration snapshots | `<control-plane DB>.snapshots/` | Optional (rollback point) | Same as the control-plane DB | Restore with `restore-control-plane` to roll back an upgrade |

The current legacy paths (`jobs.json`, `sessions.json`, `accounts.json`, and
feature-specific JSON files) remain configurable for one-time import and
backward-compatible tooling. New production mutations use the SQLite database.

The installer initializes the SQLite database as the `stepanel` service user
before enabling the root broker. The broker opens the existing database in
read-write mode and fails startup rather than creating a root-owned database
that the panel and worker cannot update.

## Durable operation and host-state authority

The control-plane database is the authority for whether an operation was
admitted, who owns its lease, its retry/cancellation state, and its durable
reported outcome. Process-local job maps and event channels are caches and
notifications only; they must never turn a failed database read into an
authoritative status. A recovery journal records the intended host transition
and its commit boundary. The host is authoritative only for observed effects
(for example, which site tree is active or whether a service is running); an
observation does not by itself mean the requested operation was committed.

State-changing workflows follow this order:

1. **Validate** the request, actor, target, and current preconditions before
   admitting work.
2. **Reserve and lock** capacity and the affected resource, then durably record
   the operation and its recovery intent before performing external effects.
3. **Execute** idempotent or explicitly reconcilable host/provider changes,
   checking lease ownership before crossing irreversible boundaries.
4. **Commit and verify** the workflow-specific commit point, observe the
   resulting host state, and persist the terminal job outcome only after that
   verification succeeds.

On failure, first inspect the durable operation record and journal, then
observe actual host state. If the commit point was not crossed, compensate and
verify the prior state. If it was crossed, finish forward reconciliation and
verify the committed state. When neither outcome can be established, retain the
journal and expose an explicit pending-reconciliation/operator-intervention
state; do not claim success, silently roll back only the database record, or
delete evidence needed for recovery. Each workflow must document its commit
point and recovery action. Site transactions persist a `recovery_required`
reason when compensation cannot be verified. Startup recovery reports those
journals as degraded and retention never prunes them; an operator must
reconcile the host, preserve the journal as evidence, and explicitly resolve
the intervention using the stopped-services CLI procedure in
[`OPERATIONS.md`](OPERATIONS.md#resolving-a-retained-recovery-intervention).
Repository tests exercise these contracts, but they do not replace
installed-host interruption and power-loss evidence required by
[`V1_PRODUCTION_GATES.md`](V1_PRODUCTION_GATES.md).

## Pre-migration snapshots

Before applying schema migrations to an existing control-plane database,
StePanel writes a snapshot to `<control-plane DB>.snapshots/` (mode 0700),
named `pre-migration-v<schema>-<unix-ns>.db`, and refuses to migrate if it
cannot. Each snapshot is written under a temporary name, fsynced, checked
with `PRAGMA quick_check` and its recorded schema version, then renamed into
place with the directory fsynced, so a crash never leaves a truncated file
that looks like a recovery point. The newest three snapshots are kept;
older ones, including `<db>.pre-migration-<ns>.bak` files written beside the
database by earlier releases, are removed at the next migration.

## Upgrade rollback

`install.sh` treats the binary, control-plane database, and audit continuity
pair as one rollback transaction. It treats systemd `activating` and other
transitional live states as running, drains the panel and worker, then stops
and verifies the panel, worker, and root broker have no live process before
copying the database file set (database, `-wal`, `-shm`) and the configured
audit log plus its `.state` file into the install transaction.
`LoadState=not-found` alone does not prove that no runtime process remains.
For an absent unit, the installer also verifies `ActiveState` and `MainPID`;
it stops a live orphaned service and will not snapshot until the service is
inactive or failed with PID 0. Query failures and ambiguous states abort the
snapshot.
If a stop or state check fails, the transaction does not take a SQLite file
snapshot. This needs no StePanel binary and runs no migration. If the candidate then fails its
post-install health check, the installer stops it, moves the candidate's
database aside as `stepanel-control.db.failed-upgrade-<UTC time>` for
diagnosis, restores the copied database and audit pair, then restarts the
previous release with its own files, units and configuration. The candidate's
audit log and matching state are retained together at
`<audit-log>.failed-upgrade-<UTC time>` and that path plus `.state`; this
preserves failed-candidate audit evidence without making the restored database
replay its older audit outbox against a newer active chain. Keep these files
with the install journal until the failed upgrade has been investigated; they
may contain the same sensitive event details as the active audit log. If the
audit pair cannot be restored or made durable, rollback retains the installer
transaction and does not restart StePanel services.

The snapshot carries a versioned manifest (`control-plane/meta`, `format=3`)
recording, for the database, `-wal`, `-shm`, audit log and audit state, whether
each file existed and, if so, its size, SHA-256, owner, group, mode and extended
ACL. Rollback and
`control_plane_txn_resume` validate the whole retained snapshot against it
before touching any active file: a missing, extra, truncated or altered member
is reported by name and nothing is changed. The database file set and the audit
pair are each restored under a durable progress record (`db-restore`,
`audit-restore`) that pins the candidate-evidence path and is removed only
after the restored files and their directory are synced and compared with the
snapshot, so a retry always repeats a failed durability step. Every attempt also
re-syncs a visible progress record before relying on it. Files whose bytes are
unchanged but whose owner, group, mode or ACL differ are repaired in place.
SELinux labels are neither compared nor changed: check them with
`restorecon -nv` on the data directory if the candidate altered them. A
`format=2` transaction from an earlier release is still accepted; it uses the
owner, group and mode of the snapshot files and does not check ACLs. A
transaction recorded by an older installer has no manifest; resume refuses it and the
files must be compared and restored by hand with every service stopped.
`deploy/lab/upgrade-smoke.sh` exercises a disposable upgrade and rollback.

To roll back an upgrade that succeeded, stop the panel and worker, reinstall
the previous release, then restore the pre-migration snapshot for its schema
version with that release's binary:
`stepanel restore-control-plane <snapshot> --dry-run`, then
`stepanel restore-control-plane <snapshot> --replace`. Writes made since the
upgrade are lost. Some migrations are one-way for older binaries (for
example the context-bound encryption in SECRETS.md), so the snapshot is the
supported rollback path.

## Required backup procedure

1. Stop or drain panel and worker mutations for a maintenance-window backup.
2. Run `stepanel backup-control-plane DEST` and then `restore-control-plane DEST --dry-run`.
3. Preserve the database's WAL/SHM files when copying a live SQLite database,
   or use the verified control-plane backup command instead.
4. Preserve the audit log, audit state, audit key, runtime configuration,
   encryption keys, site recovery journals, site data, and verified backups.
5. Validate an offsite copy and perform a restore on a disposable host.

`dr-check` inventories these obligations without copying secret values. It is
an inventory gate, not proof that a blank host has been recovered. Production
acceptance additionally requires destructive power-loss, disk-exhaustion,
database-failure, offsite-transfer, and blank-host restore drills.
The required fault matrix and assertions are defined in
[`DESTRUCTIVE_RECOVERY_LAB.md`](DESTRUCTIVE_RECOVERY_LAB.md).

## Restore contract

Control-plane restores are forward-compatible only. Restore the database with
the binary and encryption keys that created it, run the candidate's startup
migrations, and verify readiness, audit continuity, job state, and managed
site reconciliation before deleting the pre-restore copy. Downgrades require
restoring the previous binary and its compatible database backup; automatic
schema downgrade is not supported.
