# Installer phases and recovery contract

Every mutating installer run writes an append-only, root-owned journal to
`/var/lib/stepanel/install-journal/<UTC timestamp>-<pid>.tsv` (directory mode
0700, file mode 0600). Each existing path component is checked to be a real,
root-owned directory not writable by group or other users. Records are
tab-separated UTC timestamp, phase, status,
recovery class, and a bounded detail label. They contain no credentials. Keep
the journal with the host's installation and incident records.

After preflight and operator confirmation, the installer acquires the
nonblocking host-wide lock `/run/stepanel-installer/installer.lock` before its
first package or service mutation. The directory is root-owned mode 0700 and
symlink paths are rejected; the lock file is opened without truncation. This
avoids placing a root-opened lock file in the commonly world-writable sticky
`/run/lock` directory. The lock remains held through optional post-install
activation and is released automatically when the installer process exits. A
concurrent install or upgrade exits with status 75 without starting host
mutations.

The journal describes progress; it is not a snapshot of the whole host and it
does not make every host change reversible.

## An attempt that only inspected the host

If an earlier run stopped while its journal records only the read-only
`inventory` and `preflight` phases, nothing on the host was changed. The
installer and `scripts/install-guided.sh` recognise this
([`deploy/lib/install-leftovers.sh`](../deploy/lib/install-leftovers.sh)),
say so, and continue with a fresh installation; the old journal is kept.
Any record from a later phase, an unexpected file in the journal directory,
or a StePanel unit or binary without `/etc/ste-panel.env` still stops setup
until you review it as described below.

The installer also checks the newest journal when `/etc/ste-panel.env` exists.
If a journal moved beyond read-only inventory/preflight but has no completed `commit`,
the environment file may have been staged by an interrupted transaction; the
installer refuses to treat it as proof of a complete installation. Review the
journal and host state before retrying an upgrade. After repairing or
confirming the host state, record that review with
`sudo stepanelctl install acknowledge-recovery`; it requires you to type the
journal name and say whether a working StePanel installation existed before
the interrupted attempt. For a fresh install, it preserves any staged
`/etc/ste-panel.env` in a root-only recovery directory and removes it from the
upgrade-detection path. It appends the recovery acknowledgement under the
installer lock, then lets guided setup or upgrade repeat host preflight using
saved settings. This acknowledgement records an operator decision; it does not
repair packages, services, data, or configuration, or verify the recovery.

## Installation state and resume commands

Each journal append also atomically refreshes the derived, secret-free
`/var/lib/stepanel/installation-state.json` record (root-owned, mode `0644`).
It contains an installation ID, selected non-secret profile labels, completed
and pending phase names, the current phase, selected offsite destination path,
the installer and saved-settings paths needed for a recovery retry, and checks
that still need revalidation. These paths identify files but do not store their
contents. It never contains administrator passwords, encryption keys, SMTP
credentials, backup credentials, or raw journal detail. The append-only
journal remains authoritative if the derived file is missing or stale. A
separate-network login check records only the panel hostname and confirmation
time; the journal records that an operator attested to the check.

Use the local CLI to inspect progress or retry validation without rerunning
package installation and the setup questions:

```sh
stepanelctl install doctor
stepanelctl install plan
stepanelctl install status
stepanelctl install verify
stepanelctl install resume
stepanelctl install report
sudo stepanelctl install confirm-external-login
sudo stepanelctl install acknowledge-recovery
```

`doctor` checks local host and build commands, reports an `apt` or `dnf`
install command for missing packages on supported distributions, and requires
2 GiB in the configured temporary directory and 512 MiB on `/var`. The guided
source bootstrap performs its own pre-build check before downloading Go and
also checks free space in the checkout. `doctor` marks quota status for
authoritative host-preflight review; it does not claim quota enforcement from
mount options.
`plan` combines the journal snapshot with current checks for each workflow
phase. Before the first installation journal exists, it shows the workflow
stages; the installer change plan remains authoritative for exact packages,
files, and services. If a transaction stopped before commit and needs recovery
review, `plan` prints the journal-review and saved-settings retry instructions
without probing services or storage. `status` and `report` show the same live
phase checks for committed installs. When recovery review is required, `status`
and `report` show the recovery instructions without probing services, the panel
API, or backup storage. `verify` and `resume` also stop at the recovery gate
until the operator reviews and acknowledges the interrupted transaction.
An `ambiguous` installation (StePanel files or services exist without a
trustworthy state record) also stops before live probes; inspect the journal,
services, and files using the manual recovery guidance before retrying setup.
This avoids changing OAuth credentials while the host's install state is
unknown. `verify` runs live checks only after the recovery gate is clear and
returns an error while required checks are pending.
For an explicitly selected `staging-only` profile, missing offsite storage is
shown as `DEFERRED` and does not block the storage phase; the notification
check still applies. Production profiles continue to require offsite access,
and staging hosts must be moved to a separate production installation before
hosting customer production data.
For an interrupted pre-commit transaction, `resume` prints the journal-review
and acknowledgement steps, followed by the saved-settings installer command
when one was recorded. Review and repair the host before acknowledging; the
retry reuses the saved answers and does not ask the setup questions again.
For a committed installation, `resume` retries live checks without replaying
package, service, or filesystem changes. Correct the named issue first, then
run it again. `plan`, `status`, `verify`, `resume`, and `report` query public
DNS and the configured backup remote during live checks. Rclone may refresh and
save an OAuth token in the private credential file; the remote listing itself
is read-only and does not verify upload permission. Text output calls this out,
and the report includes it in the backup-access check detail.

The first-login phase remains pending until a person opens
`https://PANEL_HOSTNAME/login` from a device on a different network and records
that check with `sudo stepanelctl install confirm-external-login`. The command
requires typing the hostname from the installed settings and writes an
operator-attestation record to the installer journal. It cannot independently
prove that an outside network reached the host. A later installation with a
different panel hostname requires a new confirmation.

The final website and recovery phases use the administrator-only
`/api/install/progress` endpoint. Set `STEPANEL_TOKEN` to an administrator
API token with the `admin:read` scope to include those checks. In the admin
dashboard, open **Security → Temporary read-only API access**, create a
short-lived token, and copy it into your shell:

```sh
export STEPANEL_TOKEN='paste-the-token-here'
stepanelctl install status
```

Revoke the token from the same dashboard section when finished. The API
workflow is also described in the [API guide](./API_GUIDE.md#api-tokens).
Native installs default to `http://127.0.0.1:8090`; set `STEPANEL_URL` or pass
`--url` to use another panel address.

The storage and notifications phase also requires a successful test alert.
Configure SMTP or a webhook during setup, or later with
`sudo stepanelctl alerts configure email` or
`sudo stepanelctl alerts configure webhook`, then use **Send test alert** in
**Admin → Security**. The test result is stored without
credentials and is bound to a keyed fingerprint of the current alert settings. A
configuration change or a test older than 30 days requires another test.

Hostname validation queries public DNS resolvers rather than the host's local
resolver or `/etc/hosts`. A returned address still does not prove it points to
this server. The HTTPS check runs from the host and validates the trusted
certificate and login route. A login response is accepted only when it serves
a page or redirects to the same hostname over HTTPS; redirects to another host
or back to HTTP remain pending. The check cannot prove access from another
network.
When HTTPS is pending, `verify`, `status`, and `resume` include the next action
for the selected web server: Caddy's automatic certificate prerequisites,
Apache's `stepanel-certbot` command when installed, or the OpenLiteSpeed TLS
configuration step. Fix DNS, firewall, or TLS setup first, then rerun
`sudo stepanelctl install resume`.
Backup restore rehearsal requires separate operator verification. The CLI
records an explicit hostname-bound operator confirmation for external login;
it does not represent that confirmation as a network probe performed by the
host.

The automatic rollback described below is `rollback_install` in
[`deploy/lib/install-rollback.sh`](../deploy/lib/install-rollback.sh), which
`install.sh` installs as its error and exit trap; the optional mail, FTP, and
ModSecurity steps are in
[`deploy/lib/install-optional-stacks.sh`](../deploy/lib/install-optional-stacks.sh).

| Phase | What is recorded | Failure/recovery contract |
| --- | --- | --- |
| Inventory / preflight | OS ID/version, selected package manager/web server/database, installed versions of the selected web/database/PHP-FPM packages before and after package installation, detected web-service states, takeover and optional integration choices | Read-only. The journal stores a concise inventory, not a complete package/repository manifest or copies of arbitrary host configuration. |
| Dependency installation | Start and completion of base and optional package installation | Package installs, repository metadata, and enabled distribution modules are retained. The installer does not uninstall packages or reverse repository/module changes. |
| Configuration | ModSecurity, mail/FTP setup, per-file snapshot checkpoints, system account and SELinux configuration | Configuration completed before or during the transaction may remain after failure. Installer-created account/group membership, PostgreSQL initialization, SELinux labels/booleans, recursive ownership changes, and existing-site ACL migration are not reversed. Per-file checkpoints identify exactly which managed files were snapshotted. |
| Activation | Web-service takeover/normalization, database/PHP-FPM, legacy mount retirement, Caddy trust, and StePanel service activation | A handled pre-commit failure restores registered StePanel-owned files, the control-plane SQLite file set, and the captured active/enabled state of recognized web services, optional mail services, and the three StePanel units where restoration succeeds. Failures before the managed-file transaction also attempt to restore captured web/mail service state. A failed service-state restoration is named in the journal and requires operator action. This does not restore arbitrary foreign configuration, package post-install effects, database/PHP-FPM service state, or an unmounted legacy `/var/www` bind. |
| Verification | Core `/readyz` check and optional integration outcome | Core readiness is the commit gate. Before commit, the journal records the planned post-commit actions. An optional action runs only after its `started` record is durable; if that record cannot be written, the action is not attempted and remains pending. Once started, the action records `complete` or `pending`; an interruption between those records means the actual service state must be checked. The final status is printed as `post_install_status`. |
| Commit | Successful core installation | The installer attempts to discard temporary snapshots and the private transaction directory after commit. Cleanup failures are warnings with `post_install_cleanup_status=pending` and the retained paths; they do not misreport a committed installation as rolled back. Post-commit optional integrations have their own retry instructions and are not covered by the core rollback. The pre-commit action plan makes an interruption after commit visible even if no optional action has started yet. |
| Recovery | Failed/partial or completed recovery-contract record | `required/manual` means operators must inspect the host. A journal ending before `commit` is not evidence that all changes were reverted. |

## On failure

1. Read the newest journal and identify the last completed phase and any
   `recovery required` record.
2. Check package-manager output/history and repository/module state. Do not
   blindly remove packages: they may be shared with pre-existing workloads.
3. Check web server, database, PHP-FPM, mail, FTP, security services, systemd
   units, and any existing host configuration mentioned by the phase details.
4. For failures after the file transaction begins, inspect the installer
   transaction diagnostic output and any `*.failed-upgrade-*` database files
   before restarting services. Preserve these artifacts until the previous
   release and database have been verified.
5. Resolve any pending optional service using the retry command printed by the
   installer, then verify `/readyz` and the actual customer-facing services.

This contract covers handled installer errors. It does not claim recovery from
power loss, package-manager interruption, arbitrary external host changes, or
failure of the recovery actions themselves. Such cases require operator
inspection; the journal is intentionally retained for that purpose.

The following host changes are intentionally outside automatic rollback and
are explicitly journaled when their phase is reached:

- APT/DNF package, repository metadata, and PostgreSQL module changes.
- PostgreSQL data-directory initialization.
- Package-triggered service changes outside the recognized web and optional
  mail services' active/enabled states restored by pre-commit recovery.
- Creation or modification of the `stepanel` system account and group membership.
- Recursive application/data ownership changes and ACL repair across existing
  site trees.
- Persistent SELinux file labels and booleans.
- Retirement of the old `stepanel-nosymfollow` unit and possible `/var/www`
  unmount. A failed install does not recreate that legacy mount.
- Caddy local CA installation into the machine trust store.

Do not reverse these mechanically without checking for pre-existing workloads
and data. The journal's `manual` recovery class is an explicit operator-review
boundary, not a claim that the effect is automatically undone.

For a handled pre-commit failure, the installer attempts to restore the
active/enabled state recorded for recognized web and optional mail services.
This restores service availability when possible; it does not reconstruct
arbitrary third-party virtual-host files or package-manager changes. Confirm
the reported state in systemd and verify each existing site's HTTP response
before closing the incident.
