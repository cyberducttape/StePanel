# Version compatibility and rollback policy

The automation API version and deprecation contract is documented in the
[API compatibility policy](API_COMPATIBILITY.md).

This page states which StePanel versions can be upgraded to the current
source, what each version stores, and how an upgrade is rolled back. It only
claims paths that have recorded evidence; everything else is untested.

## Versions, state and schema

| Version | Published | Control-plane state | Schema version | Site layout |
| --- | --- | --- | --- | --- |
| v0.6.0 | GitHub release, 2026-09-05 | JSON state files | none | `/var/www/sites/SITE/public` |
| v0.7.0 | GitHub release (latest), 2026-09-15 | JSON state files | none | `/var/www/sites/SITE/public` |
| `0.8` | GitHub pre-release named "updates", 2026-09-22 | SQLite control plane | 4 | `/var/www/sites/SITE/public` |
| v0.9.0 (in development on `main`) | Not published. `v0.9.0-beta.1` and `v0.9.0-beta.2` were tagged but their releases failed | SQLite control plane | 54 | New sites in hosting accounts: `/home/USER/public_html` or `/home/USER/DOMAIN` ([ADR-0007](adr/0007-home-account-layout.md)); existing legacy sites keep `/var/www/sites` |

The `0.8` tag lacks the `v` prefix used by every other release and has no
[CHANGELOG](../CHANGELOG.md) entry. Treat it as a pre-release snapshot, not a
supported upgrade source, and give the next release a new version so it is
not confused with it.

## Supported upgrade paths

| From | To | Status | Evidence |
| --- | --- | --- | --- |
| v0.6.0 | current source | Tested | [Upgrade matrix run](lab-results/2026-10-27-upgrade-matrix-40452352170.md): upgrade, an upgrade killed before commit and completed by a rerun, installer rollback of a broken candidate, the documented downgrade back to v0.6.0, and a repeat upgrade, on an Ubuntu 24.04 QEMU guest (Apache) and in a systemd container (Caddy). The release is adapted only as far as it needs to install at all (see below). |
| v0.7.0 | current source | Tested | Same run and checks as v0.6.0. |
| `0.8` | current source | Unsupported | Pre-release snapshot (see above). |
| current source | v0.6.0, v0.7.0 | Tested, by the documented procedure only | Same run: the procedure in [Rollback](#rollback) restored each release, which then served `/readyz` and verified the audit log. A binary never opens a newer schema on its own (see [Downgrades](#downgrades)). |

The latest N-1 run, [53145602755](https://github.com/cyberducttape/StePanel/actions/runs/53145602755)
on source `d8e5115a` (2026-12-31), passed all eight jobs.

An earlier run, [41066237188](https://github.com/cyberducttape/StePanel/actions/runs/41066237188)
on source `1ff3233` (2026-10-30), passed all six jobs: v0.6.0 and v0.7.0
upgrades in a systemd container with no interruption and with an interrupted
verification step, plus the Apache QEMU guest upgrade from each release.
Scheduled N-1 runs had failed every job from the installer preflight change in
`b6ce902` (2026-10-28) until that fix. The candidate installer stopped
silently while looking up the database package's candidate version, and the
installer now names its failing line if it ever exits that way again.

The release notes and operator checklist for the v0.6.0 → v0.7.0 step are in
[UPGRADE_v0.6.0_to_v0.7.0.md](UPGRADE_v0.6.0_to_v0.7.0.md).

v0.6.0 and v0.7.0 cannot complete a fresh install as published on a current
Ubuntu 24.04 host: their local database helper runs through `sudo`, which
their own service sandbox refuses, and with Caddy the PHP packages they
install start `apache2` on port 80 first. The upgrade tests therefore drop
only their `STEPANEL_DBCTL` entry and use Apache on the QEMU guest; the
systemd `LoadCredential` credential handoff the upgrade migrates is as
published ([fixture](../deploy/lab/upgrade-fixture.sh)). The upgrade itself
does not depend on either defect.

Upgrades are in place: re-run `install.sh` from the new source tree. The
installer keeps the explicitly listed operator runtime settings in
`/etc/ste-panel.env` and rewrites installer-owned settings
([INSTALLATION.md](INSTALLATION.md)).

### Upgrade sequence

When it upgrades a running installation, the installer:

1. **Checks health and capacity.** `stepanel upgrade-preflight` (run from
   the candidate release as the service user, without migrating anything)
   requires the control-plane database to pass SQLite's integrity check and
   its filesystem to have room for twice the database plus 512 MiB (the
   installer's snapshot and the migrated copy). Otherwise the upgrade stops
   before anything changes.
2. **Drains running work.** `stepanel upgrade-drain begin` sets a durable
   flag: running panels and workers stop claiming new jobs, and new
   mutating requests get `503` with `Retry-After` while reads stay
   available. The installer waits up to `STEPANEL_UPGRADE_DRAIN_SECONDS`
   (default 900) for running jobs to finish. If they do not, it clears the
   flag and refuses the upgrade without stopping or restarting any StePanel
   service, so the running jobs carry on; `STEPANEL_UPGRADE_DRAIN_FORCE=1` proceeds
   anyway, and the interrupted jobs resume through crash recovery. The flag
   expires two hours after the wait on its own, so an installer that dies
   cannot leave changes paused. A running release from before the drain
   ignores the flag; the installer still waits for its running jobs.
3. **Snapshots** the registered files and the control-plane database with
   every StePanel process stopped.
4. **Installs and migrates**, then starts the services.
5. **Probes** `/readyz` until it reports ready, before the commit point.
6. **Reverts automatically** if anything fails before the commit point:
   files, the control-plane database, and unit state are restored, and the
   drain is cleared on the restored database.
7. **Commits** and clears the drain. After the commit point there is no
   automatic revert; see the second rollback case below. Undoing a committed
   upgrade by restoring the pre-migration snapshot is a disaster-recovery
   restore that loses the control-plane changes made after the upgrade, not
   a rollback.

## What an upgrade changes

- **Control-plane schema.** On first start, the new binary applies every
  migration newer than the database's recorded version, each in its own
  transaction, under a migration lock shared by the panel and worker. Before
  migrating an already-populated database it writes a snapshot
  `pre-migration-vN-TIMESTAMP.db` into the private (0700) directory
  `STEPANEL_CONTROL_PLANE_DB.snapshots`, keeping the newest three.
- **Hosting accounts (schema 21).** Existing sites stay in `/var/www/sites`
  and keep working. Sites created, imported or restored from cPanel after the
  upgrade are placed in `/home`. Production requires user quotas on the
  filesystem holding `/home` as well as `/var/www`.
- **Backup layout.** On first start, backups in `/var/backups/stepanel` move
  into per-site directories (`sites/SITE/`); entries whose owner cannot be
  proven stay in place and are logged. An automatic revert moves them back;
  a manual downgrade does so in step 6 below
  ([Backup layout](OPERATIONS.md#backup-layout)).
- **Privileged helpers.** Helpers and their shared libraries in
  `/usr/local/sbin` and `/usr/local/lib/stepanel` are replaced together; a
  helper refuses to run if a library it sources is missing or unsafe.

## Rollback

There are two cases.

**The upgrade fails before it commits.** The installer restores the files it
registered (binaries, helpers, units, configuration), the control-plane
SQLite file set and the previous state of the StePanel units, as described in
the [installer recovery contract](INSTALLER_RECOVERY.md). Package,
repository, account and SELinux changes are not reversed. Read the install
journal under `/var/lib/stepanel/install-journal/` before restarting
anything.

**The upgrade committed and must be undone.** There is no automatic
downgrade. Before an upgrade changes anything, the installer keeps a copy of
the replaced release's `/etc/ste-panel.env` in
`/var/lib/stepanel/upgrade-rollback/` (root-only; the newest five are kept)
and prints `Kept the replaced release's configuration in …`. An older
installer may refuse the newer environment file (v0.6.0 and v0.7.0 reject the
`RCLONE_CONFIG` entry the current installer writes), so the downgrade restores
that copy. Managed Caddy site routes that existed before the upgrade are kept
beside it in `caddy-sites/`; restore them before starting the older installer,
or the old Caddy setup may continue pointing at newer isolated-view paths.
The session registry is migrated into the control-plane database and its
legacy JSON file is cleared, so an older release will require users to sign in
again after rollback. To return to the previous version:

1. Find the copy made when the installed release replaced the previous one:

   ```sh
   grep -lFx "replaced_by_sha256=$(sha256sum /opt/stepanel/stepanel | cut -d' ' -f1)" \
     /var/lib/stepanel/upgrade-rollback/*/upgrade | sort | tail -n 1
   ```

   Its directory holds `ste-panel.env`. After an interrupted upgrade this is
   still the copy of the previous release's file, made by the first attempt.
   Restore its previous managed Caddy site routes before reinstalling the
   older release:

   ```sh
   rollback_marker=$(grep -lFx "replaced_by_sha256=$(sha256sum /opt/stepanel/stepanel | cut -d' ' -f1)" \
     /var/lib/stepanel/upgrade-rollback/*/upgrade | sort | tail -n 1)
   rollback_dir=$(dirname "$rollback_marker")
   if [ -d "$rollback_dir/caddy-sites" ]; then
     sudo install -d -o root -g root -m 0755 /etc/caddy/stepanel.d
     sudo cp -a "$rollback_dir"/caddy-sites/. /etc/caddy/stepanel.d/
     # The upgrade's filesystem permissions remain in effect. Repoint any
     # restored historical document roots through Caddy's isolated views.
     sudo /usr/local/sbin/stepanel-caddy-vhostctl migrate-legacy
   fi
   ```
2. Stop `stepanel`, `stepanel-worker` and `stepanel-root-broker`.
3. Take a copy of the current control-plane database and its `-wal` and
   `-shm` files.
4. Restore the kept `ste-panel.env` to `/etc/ste-panel.env` (owner root,
   mode 0600).
5. Restore the newest `pre-migration-v*` snapshot from
   `STEPANEL_CONTROL_PLANE_DB.snapshots` over the control-plane database and
   remove its `-wal` and `-shm` files. A release from before the SQLite
   control plane (v0.6.0, v0.7.0) ignores the database and reads its own
   state files, which the upgrade leaves in place.
6. Move backups back into the backup root, where releases before per-site
   backup directories read them. Use the current release's binary, as the
   service user:
   `/opt/stepanel/stepanel backup-layout flatten /var/backups/stepanel`.
7. Disable services the previous release does not provide. For v0.6.0 and
   v0.7.0, disable the root broker so it does not start at the next boot. For
   v0.6.0, also disable the separate worker unit; that release embeds jobs in
   the panel process and cannot use the candidate worker's broker preflight:

   ```sh
   sudo systemctl disable stepanel-root-broker.service
   sudo systemctl disable stepanel-worker.service
   ```

8. Re-run the previous release's `install.sh`.
   v0.6.0 and v0.7.0 reset `/var/www/sites` to mode `2750`, which prevents
   isolated per-site PHP-FPM users from traversing to their own site trees.
   Restore the execute-only shared parent required by those pools before
   checking the site:

   ```sh
   sudo chmod 2711 /var/www/sites
   ```

9. Check `/readyz` and verify the audit log with the previous release's
   `stepanel verify-audit`.

Control-plane changes made after the upgrade (jobs, accounts, settings,
audit records) are lost. Sites placed in `/home` after the upgrade cannot be
served by a release older than schema 21; delete or migrate them before
downgrading. Site files and databases are not changed by the downgrade, and
backups are only moved back into the backup root (step 6). Backups taken by the newer release are
encrypted (`backup.tar.gz.enc`). v0.6.0 and v0.7.0 have no backup encryption
and can neither verify nor restore them: after a downgrade, only backups taken
before the upgrade are usable by the older release. Keep those, or restore
from a newer backup with the newer release before downgrading. The upgrade
matrix checks that every backup is back in the backup root after the
downgrade, and that the newer release verifies all of them again after a
repeat upgrade. A host rolled back this way can be upgraded again; if it is
upgraded to the same release, the copy from the first upgrade is reused, so
settings changed under the older release in between must be reapplied.

## Downgrades

A binary refuses to open a control-plane database stamped with a schema
version newer than it knows ("schema version N is newer than this binary
supports"), so an older release cannot silently run against migrated state.
Downgrading always means restoring a pre-migration snapshot as above.

## Open before 1.0

- Run the upgrade matrix on each release candidate, and extend it to
  AlmaLinux and Rocky guests, other interruption points, and a previous
  release with populated sites, databases and backups.
- Decide the supported upgrade window (for example, N-1 minor releases) and
  publish it here with each release.
