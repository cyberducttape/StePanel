# StePanel troubleshooting

This guide is for operators of an installed host. Run commands as a sudo user
on that host.

The API examples need an administrator API token; `/livez`, `/readyz` and
`/api/health` do not. Create one in the browser and export it, as described in
the [API guide](API_GUIDE.md). Set the panel's address as well:

```sh
export PANEL=http://127.0.0.1:8090
export STEPANEL_TOKEN=...
```

Settings live in `/etc/ste-panel.env`. Exporting a variable in your shell does
not change the running service. Edit the file, then restart both services:

```sh
sudoedit /etc/ste-panel.env
sudo systemctl restart stepanel stepanel-worker
```

Some settings are written by the installer and are replaced on the next
upgrade; see [INSTALLATION.md](INSTALLATION.md).

## Start here

```sh
curl -s "$PANEL/readyz" | jq .          # which check is failing, and why
sudo systemctl status stepanel stepanel-worker stepanel-root-broker
sudo journalctl -u stepanel -u stepanel-worker -n 100 --no-pager
sudo stepanelctl doctor                 # host checks with next steps
```

## Startup

### Configuration errors in production

The log lists every setting that is missing or invalid, not only the first.
Production needs these, among others:

- `STEPANEL_ADMIN_PASSWORD_HASH` (or `STEPANEL_ADMIN_PASSWORD`) and
  `STEPANEL_ADMIN_TOTP_SECRET`
- `STEPANEL_SESSION_SECRET`, `STEPANEL_AUDIT_KEY`, `STEPANEL_ACCOUNT_KEY`,
  `STEPANEL_ENVIRONMENT_KEY`, `STEPANEL_BACKUP_SIGNING_KEY` and
  `STEPANEL_BACKUP_ENCRYPTION_KEY`
- `STEPANEL_REQUIRE_OFFSITE_BACKUP=1` and `STEPANEL_OFFSITE_TARGET`, except on a
  staging-only install

**Do not generate a new key to get past an error on an existing host.** Backups,
customer MFA seeds and site environment values cannot be read without the key
that encrypted them. Restore the original from your secret store; see
[ENCRYPTION_KEYS.md](ENCRYPTION_KEYS.md).

`production authentication requires administrator credentials` means neither
administrator password setting is present. Running without a login is possible
only with `STEPANEL_ENV=development` on a loopback `STEPANEL_LISTEN` address. Do
not use that on a shared or public host.

### "acquire process lock: resource temporarily unavailable"

Another panel or worker process is already running. Find it:

```sh
pgrep -af /opt/stepanel/stepanel
```

The kernel releases the lock when the process exits, so a leftover lock file
never blocks startup. Do not delete lock files: that lets two processes run at
once on the same state.

### "cannot inspect executable"

A privileged helper is missing or its path is wrong. Helpers are root-owned
files in `/usr/local/sbin`. Compare them with the release and run the installer
again to restore them, rather than changing modes by hand.

### Startup recovery does not finish

While recovery runs, changes are refused with `503`. If it fails, the panel
stays not ready on purpose. Read the `startup_reconciliation` and
`recovery_state` checks in `/readyz`, then follow the
[startup recovery barrier](OPERATIONS.md#startup-recovery-barrier) section.

Never delete files under `/var/www/sites/.stepanel-recovery` or
`/var/lib/stepanel/recovery`. They hold the previous site content and the
records needed to roll back.

## Installer

### "install.sh: line N: command exited with status S: COMMAND"

A command in the installer failed. The installer stops at the first failing
command and names the line and command. The message can repeat for an enclosing
command substitution.

- Run the named command by hand to see its own error output.
- If the failure happened before the preflight finished, nothing on the host was
  changed.
- If the installer also printed `Installer stopped before commit; recovery
  journal: …`, follow [INSTALLER_RECOVERY.md](INSTALLER_RECOVERY.md) before
  retrying: packages and service state may have changed.
- Include the full line in any issue report.

## Signing in

### The TOTP code is refused

Codes depend on the clock of both the server and the device. Check the server:

```sh
timedatectl status
sudo timedatectl set-ntp true
```

Each code works once, so wait for the next one after a successful login.

### Lost authenticator

Production refuses an empty `STEPANEL_ADMIN_TOTP_SECRET`, so MFA cannot be
switched off to get back in. Generate and enrol a new secret as described in
[INSTALLATION.md](INSTALLATION.md#administrator-mfa-and-audit-key).

### Lost administrator password

Run the installer from the source tree of the installed version and supply a new
password of at least 12 characters. Other settings are kept, and existing
sessions end:

```sh
read -rs -p 'New administrator password: ' STEPANEL_ADMIN_PASSWORD; echo
export STEPANEL_ADMIN_PASSWORD
sudo --preserve-env=STEPANEL_ADMIN_PASSWORD ./install.sh
unset STEPANEL_ADMIN_PASSWORD
```

### Too many login attempts

Five failed attempts within 15 minutes block a client address. Wait for the
window to pass. Failed and blocked logins are in the audit log as
`auth.login.failed` and `auth.login.throttled`.

### Signed out unexpectedly

Sessions are stored in the control-plane database, so a restart does not end
them. They end when `STEPANEL_SESSION_SECRET` or the password changes, when they
expire, or when they are revoked.

## API requests

| Status | Meaning | What to do |
| --- | --- | --- |
| `401` | No session or token, or it has expired or been revoked | Create a new token in the browser |
| `403` | Signed in, but not allowed: the token lacks the scope, the endpoint is for administrators, the site belongs to another account, or a browser request has no valid `X-CSRF-Token` | Check the token's scopes, the account's sites and the CSRF header |
| `404` | The site does not exist, or stopped being yours before the change could start | Check the site name and its account |
| `409` | The state changed after a preview, or the site is busy | Request a new preview, or wait for the running job |
| `503` | Startup recovery is running or a dependency is unavailable | Check `/readyz` |

API tokens are created and revoked only from a browser session, at
`/api/admin/tokens` for the administrator and `/api/account/tokens` for a
customer. Requests with a token do not need a CSRF header.

## Databases

### The database is shown as unavailable

```sh
sudo systemctl status mariadb     # or mysql, postgresql
sudo /usr/local/sbin/stepanel-dbctl inventory
sudo /usr/local/sbin/stepanel-dbctl diagnostics
```

`local database lifecycle helper is unavailable` means `STEPANEL_DBCTL` is not
set or the helper is missing. Run the installer again.

## Jobs

### "too many long-running jobs or target is already active"

Either all job slots are in use or the site already has a job. List the running
jobs:

```sh
curl -s -H "Authorization: Bearer $STEPANEL_TOKEN" "$PANEL/api/jobs" |
  jq '.jobs[] | select(.state=="running")'
```

`STEPANEL_MAX_CONCURRENT_JOBS` (1–32, default 2) sets the number of slots. Raise
it only if the host has spare disk and memory.

### "durable job actor no longer owns the site"

The account that queued the job was suspended or lost the site before the job
ran, so it was stopped. Check the account:

```sh
curl -s -H "Authorization: Bearer $STEPANEL_TOKEN" "$PANEL/api/accounts" |
  jq '.accounts[] | {username, suspended, sites}'
```

Correct the assignment under **Customer & database administration**, then start
the operation again.

### Dead-letter jobs

A job that used all its attempts is kept in the `dead-letter` state and makes
`/readyz` fail until someone deals with it. Read its error and fix the cause,
then queue it again as an administrator:

```sh
curl -s -X POST -H "Authorization: Bearer $STEPANEL_TOKEN" "$PANEL/api/jobs/JOB_ID/retry" | jq .
```

This needs a token with the `admin:operate` scope.

## Backups and imports

### A backup does not verify

Backups are under `/var/backups/stepanel/sites/SITE/`. Verification needs the
installed keys:

```sh
sudo bash -c 'set -a; . /etc/ste-panel.env; set +a;
  exec /opt/stepanel/stepanel verify-backup /var/backups/stepanel/sites/SITE/BACKUP'
```

If it fails, use another backup or the offsite copy, and check the disk. Keep
the damaged backup until you have a good one; schedules remove old backups
themselves.

### An archive is too large

`STEPANEL_MAX_UPLOAD_BYTES` (default and maximum 20 GiB) limits ordinary uploads.
`STEPANEL_CPMOVE_MAX_UPLOAD_BYTES` (default and maximum 40 GiB) limits cPanel
archives. The destination plan also checks that the unpacked files fit.

### A large upload stops partway

The panel allows at least 60 minutes, and longer for large archives, but ends an
upload that receives no data for two minutes. See
[HTTP timeouts](OPERATIONS.md#http-timeouts). A reverse proxy in front of it may
be stricter:

- **Caddy**, as installed, sets no upload timeout.
- **Apache** waits 300 seconds by default. Set `ProxyTimeout 3700` in the panel's
  virtual host, and check `RequestReadTimeout`.
- **Nginx**, if you run your own, needs `proxy_read_timeout 3700s`,
  `proxy_send_timeout 3700s` and a large enough `client_max_body_size`.

Validate the configuration before reloading the server.

## Domains and PHP

### A route is active but its certificate is pending

Caddy requests certificates in the background, so a new domain can be published
before its certificate exists. The panel keeps the route, and the helper's log
names the pending domains. Check that each domain's DNS points to this server
and that ports 80 and 443 are reachable. See [CERTIFICATES.md](CERTIFICATES.md).

### A PHP version is refused

Only installed PHP-FPM versions can be selected; the error lists them. Install
the version's packages first.

### An SSH key is refused

Add a plain public key. SSH certificates (`*-cert-v01@openssh.com`) are not
accepted as site keys.

## Disk space

```sh
df -h /var/lib/ste-panel /var/backups/stepanel /var/www /home
df -i /var/lib/ste-panel /var/www /home
sudo du -xsh /var/lib/ste-panel/* /var/backups/stepanel/sites/* | sort -h | tail
```

The panel removes import stages, finished recovery transactions, old Git releases
and old backups by itself. To free space, lower the retention settings
(`STEPANEL_STAGE_RETENTION_HOURS`, the `STEPANEL_GIT_RELEASE_*` limits and each
schedule's `keep_last`) or enlarge the disk. Do not delete stages or recovery
files by hand, because a running or interrupted job may still need them.

## Metrics

`/metrics` needs an administrator session or token unless
`STEPANEL_METRICS_PUBLIC=1` is set:

```sh
curl -s -H "Authorization: Bearer $STEPANEL_TOKEN" "$PANEL/metrics" | grep '^stepanel_jobs'
```

### `stepanel_site_resource_cpu_quota_utilization_percent` is missing for a site

The value appears only when it can be measured honestly: the site has a CPU
quota, the resource probe succeeded in two consecutive samples 10 seconds to 5
minutes apart, the quota did not change, and the CPU counter did not reset.

```sh
systemctl show "stepanel-site-SITE.slice" --property=CPUQuotaPerSecUSec --property=CPUUsageNSec
curl -s -H "Authorization: Bearer $STEPANEL_TOKEN" "$PANEL/metrics" |
  grep -E 'stepanel_site_resource_(probe_up|sample_timestamp_seconds)\{site="SITE"'
```

It is expected to be missing for a site without a quota. For a site with one,
check `StePanelSiteResourceProbeUnavailable` and `StePanelSiteRuntimeSamplesStale`.

## Audit log

```sh
sudo bash -c 'set -a; . /etc/ste-panel.env; set +a;
  exec /opt/stepanel/stepanel verify-audit /var/lib/ste-panel/audit.jsonl'
sudo tail -n 100 /var/lib/ste-panel/audit.jsonl | jq -c '{time, actor, action, target, detail}'
sudo grep '"action":"auth.login.failed"' /var/lib/ste-panel/audit.jsonl | jq .
```

## Restoring the control plane

Restoring replaces all panel state, so treat it as the last step, not a way to
get the service started. Stop both services, validate the backup with `--dry-run`
and then restore it, as described in
[OPERATIONS.md](OPERATIONS.md#control-plane-disaster-recovery).

## Getting help

Attach the redacted support bundle (`GET /api/admin/support-bundle`) and the
output of `stepanel version` to an
[issue](https://github.com/cyberducttape/StePanel/issues). Site names in the
bundle are not redacted, so review it first. Report suspected vulnerabilities
privately as described in [SECURITY.md](../SECURITY.md).
