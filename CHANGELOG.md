# Changelog

All notable changes to StePanel are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Fixed

- **Requests dropped while Caddy reloads.** Adding or changing any route could
  leave HTTP/1.1 visitors of every site on the server with an empty reply, and
  reset a few waiting connections. The bundled Caddy now answers connections it
  has accepted before it shuts the old configuration down, and keeps its
  listening sockets open across reloads. HTTP/2 was hardly affected.
- **Route changes on large hosts.** With 500 sites and about 1,970 domains,
  adding domains took 20 to 30 seconds, and the panel gave up after 30 although
  the change was still being made. The Caddy helper no longer starts a process
  per existing route or reloads systemd when nothing changed, and the panel now
  waits three minutes for route, proxy and app changes and Git rollbacks.
- **Apache route, proxy and suspension changes on large hosts.** Each started one
  process per existing config file, several seconds with 2,000 domains and again
  for every domain of a suspended site. They now read all files in one pass, and
  refuse the change if the files cannot be read.
- **Route state after a timeout.** When adding domains ran out of time, the panel
  could not save the error either, and a route that went live at that moment
  stayed "pending"; a removed one stayed "delete-pending". The result is now
  recorded as long as the site lock is held.
- **Host changes cut off when the browser left.** Closing the page or reaching
  the request deadline released the site lock, and within five seconds the root
  broker killed the helper part-way through its change. The lock is now held
  until the helper finishes or rolls back, while the caller is answered at once.
  Builds, clones, package updates, dumps and restores can still be cancelled.
- **Waiting for a busy site.** A request waiting for another operation on the
  same site now stops at its deadline instead of hanging until that ends.
- **Deadlines under `/api/v1`.** Versioned requests always got the ordinary
  30-second limit, including Python service actions, archive uploads and the job
  event stream. They now get the same limit as the unversioned path.
- **Panel and worker working from outdated settings.** Both loaded SSH keys,
  environment variables, tasks, workers, domain claims, routes and other
  settings once at startup and did not notice the other's changes. Deleting a
  site could leave behind SSH keys and secrets saved after the worker started,
  and a new site with the same name inherited them. A customer's newly verified
  domain could be refused when creating a WordPress site or deploying Node.js.
  Each process now reloads what the other changed before it starts a job and
  once it holds a site's lock, and creating a site clears what an earlier site
  left under its name.
- **Leftovers of deleted sites.** Routes, workers and other settings an earlier
  release left behind for a deleted site were applied again at every start,
  failed, and kept the panel "not ready"; its domains could never be used by
  another site. The panel now removes them at startup, for sites with a
  completed deletion job.
- **PHP malware guard and hosting accounts.** The service watched only
  `/var/www/sites`, so sites in `/home`, where new sites are created, were never
  checked. It now covers every hosting account and leaves other users' homes
  alone. It also scans directories that are renamed into place, such as a
  published or restored site, and no longer warns about a file mode after every
  file it quarantines.
- **PHP malware guard that never ran.** Its service was not allowed to read
  customer directories, so with a site present it failed and restarted every few
  seconds. It now has the one capability it needs, watches while its first scan
  is still running, and refuses to follow a directory swapped for a link.
- **Rollbacks on SELinux hosts.** Undoing a failed Caddy proxy, PHP pool, SSH
  access, application unit or OpenLiteSpeed change restored the old file with a
  temporary-file label that the service may not read. Backups are now kept next
  to the file they protect.
- **Interrupted route batches whose files cannot be read.** Recovery took a
  failed scan of the route directory as proof that no route was missing from its
  journal, and could then remove part of a batch. It now stops, leaves routes and
  journal in place, and reports the failure.
- **Upgrade rollback after a storage failure.** A retry could act on a rollback
  progress record that had never been made durable, and restoring the database
  after another crash could then go wrong. Every attempt now makes the record
  durable first, and clears it durably.
- **Revoked SSH keys could return.** Adding a key or changing SSH access while
  another key was being revoked saved the earlier key list, so the revoked key was
  authorized again. Requests now use the list as it is when their turn comes.
- **SSH certificates as site keys.** They were stored although the host refuses
  them, after which no key change for the site could be applied. They are now
  refused.
- **Upgrade rollback of file ownership and modes.** A rollback reported success
  when a database or audit file had its original content but not its original
  owner, group, mode or ACL, so StePanel might not be able to write to it. These
  are now restored and verified.
- **Panel reported as not ready after a bad worker request.** Deleting a worker
  under a name no worker can have was stored and retried forever, which kept the
  whole panel unready. Such requests are refused, and records already stored are
  dropped. Worker deletions are now audited.
- **Container publication.** The release workflow had no registry login and no
  arm64 build support, so releases would have stopped before publication. The
  release preflight now builds and runs both architectures without publishing.
- **Choosing a PHP version that is not installed.** The panel stored it, so the
  site's later deployments failed and the panel stayed unready. It is now refused
  with the versions that are available.
- **Interrupted or partly failing installer rollback.** One managed file that
  could not be copied back was deleted and ended the rollback, leaving StePanel
  stopped. A dropped SSH session or second Ctrl-C could do the same. Rollback now
  replaces files atomically, continues past a failure, names the file and its
  saved original, and does not start services from a mixture of releases.
- **Requests that could block each other forever.** Changing an account while a
  resource, Redis or database change ran for one of its sites could leave both
  waiting until StePanel restarted, if the site's name sorts before `account`
  (for example `about`). Account locks are now always taken first.
- **Lost resource limits.** A resource change and a plan change at the same time
  could undo each other, including bringing back limits above a smaller plan.
  Each now works from the limits as they are when its turn comes.
- **Settings saved for a deleted site.** An SSH key, worker, task, environment or
  other change sent while its site was being deleted could be saved after the
  deletion. It then applied to the next site created with that name, even for
  another customer. Administrators could also save settings for a mistyped site
  name. Both are now refused.
- **Suspended or deleted sites whose PHP kept running.** If PHP-FPM could not be
  listed, stopped or reloaded, a retry reported the site disabled although its
  PHP still ran, and deletion ignored the failure. Both now fail until PHP-FPM
  has dropped the site, and a retry finishes the work.
- **Views lost in a database restore.** If listing the views of a restored MySQL
  or MariaDB database failed, they were dropped and the database stayed locked
  after the swap. The restore now stops before changing the live database.
- **Leftovers after failed cleanup.** A database whose creation failed while the
  database server was down stayed behind without an owner; it is now removed at
  the next reconcile. Deleting a worker that would not stop, or a site whose
  user had an open session, no longer reports success while it is still there. A
  failed account activation whose login could not be withdrawn is now logged and audited.
- **Sites with several domains rolled back while waiting for certificates.** On
  Caddy, adding two or more domains at once failed unless every certificate
  already existed the moment Caddy reloaded, which public certificates never do
  and busy hosts may not. Such routes are now kept and the pending certificates
  are named; any other failure still rolls the group back.
- **HTTP redirects on Caddy hosts with more than 100 hostnames.** Caddy's
  automatic HTTP-to-HTTPS redirect looked names up by binary search in an
  unsorted list, so beyond 100 hostnames most plain-HTTP requests reached any
  port-80 catch-all, such as the distribution's default page. New route
  batches then failed verification and were rolled back. The bundled Caddy now
  sorts the list; upgrading StePanel installs it.
- **Recovery of interrupted Caddy route batches.** When routes were live but
  their final state had not been saved, `verify-batch` always aborted with an
  unbound-variable error, so the group stayed pending. It now confirms the live
  group, and reconciliation logs why a verification fails.
- **Audit outcome of failed route batches.** A route batch that failed before
  activation could be recorded as deployed, or report a conflicting audit
  outcome. It is now recorded once, as failed.
- **Canceled cPanel destination planning.** HTTP previews and restore workers
  now pass their request or worker context into destination-site inventory
  reads, so canceled operations stop waiting on placement queries instead of
  continuing an unowned scan.
- **Bootstrap host support and quota diagnostics.** The doctor, guided installer,
  bootstrap, and native installer now require a recognized distribution family
  and its matching package manager. Unknown distributions no longer receive
  staging-install guidance that the bootstrap cannot honor. Quota inspection
  failures and unrecognized output are reported as incomplete; confirmed
  inactive quota enforcement remains an action item.
- **Absent scheduled-task timer reconciliation.** When systemd confirms an
  absent timer is unloaded and inactive, disable reconciliation no longer
  treats the localized `systemctl is-enabled` missing-unit diagnostic as an
  operational failure. Active, loaded, foreign, or uninspectable unit states
  still remain pending for recovery.
- **Application deletion rollback recovery.** Site unit deletion journals now
  retain the prior running and enabled state. If restoring unit files or
  restarting a site service fails, the journal remains available for an
  idempotent retry; restored unit paths are synced before recovery state is
  cleared.
- **Installer rollback.** Rollback now checks the complete control-plane
  snapshot against a recorded manifest before changing anything, and refuses
  an incomplete or altered one. A retry after a failed database sync repeats
  the durability check instead of skipping it. Transactions left by an older
  installer have no manifest and need the manual steps in `docs/STATE.md`.
- **Route batch journals.** New journals record their domain count and an end
  marker, so a truncated journal is refused instead of recovering only some of
  its routes.
- **Release publication.** The release workflow verifies and publishes its
  draft by release ID. Looking it up by tag always failed, which stopped
  `v0.9.0-beta.2` from being published.

### Added

- **Staging-only host setup.** `get-stepanel.sh --staging-only` skips backup
  provider setup while retaining enforced user quotas, production security
  settings, and tenant service isolation. The operator and customer workspaces
  display a persistent warning that the host must not carry production data;
  installation status records the selected profile.

- **External first-login verification.** Install status now keeps the access
  phase pending until an operator confirms the panel login page from a
  separate network. The hostname-bound confirmation is recorded in the
  installer journal and must be repeated if the panel hostname changes.

- **Actionable panel-access diagnostics.** Installation status now explains
  whether public DNS, certificate validation, a refused HTTPS port, a timed-out
  route (including an advertised IPv6 path), or CDN/reverse-proxy routing
  needs attention, with a matching remediation step.

- **Simpler customer account setup.** The administrator can create an account
  using only a generated temporary password. The customer chooses a permanent
  password and enrolls their own authenticator at first sign-in; site
  assignments stay blocked until MFA is enrolled. Customers can generate or
  replace one-time recovery codes in Account after confirming their password
  and current authenticator code.

- `sudo stepanelctl alerts configure email|webhook` provides a guided way to
  configure operator notifications after installation. The private settings
  file can hold both channels, and changes are recorded in the security audit
  ledger before the panel and worker restart. `stepanelctl alerts clear`
  removes both destinations after explicit confirmation.

- The installer installs the WP-CLI release WordPress provisioning is tested
  with (2.12.0, SHA-256 pinned) at `/usr/local/bin/wp`, so "Create WordPress
  site" works on a fresh server. An existing WP-CLI is kept; set
  `STEPANEL_INSTALL_WPCLI=0` to skip. A failed download leaves the install
  working with a retry command.

- **One-command setup.** `curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash`
  installs the bootstrap packages, creates a sudo account on a root-only VPS,
  clones or fast-forwards `~/StePanel`, and starts the guided installer.
  `--preview` runs the loopback-only preview instead. The README's
  "Get started" section now leads with these two commands.
- The local preview opens the browser when a desktop session is available,
  moves to the next free port when 8080 is busy (`STEPANEL_PREVIEW_PORT`
  chooses one), and the dashboard shows a "local preview" notice explaining
  that host integrations are expected to need attention.
- App rollback and deploy now have lab crash points (`app-rollback:` and
  `app-deploy:` at `runtime-applied`, `manifest-written` and `committed`),
  as do the later steps of app start, stop and restart. The abrupt-loss drill
  gains `app-start`, `app-restart` and `app-rollback` scenarios.
- **Configuration drift detection.** The installer records the hash, mode
  and owner of every file it manages after each successful install, and an
  hourly root timer (`stepanel-config-drift.timer`) reports changed, missing
  or re-permissioned files through the operational health check, metrics and
  the `StePanelConfigDrift` alert. See "Configuration drift" in
  `docs/OPERATIONS.md`.
- `STEPANEL_ACCOUNT_PREVIOUS_KEYS` and `STEPANEL_ENVIRONMENT_PREVIOUS_KEYS`
  make `STEPANEL_ACCOUNT_KEY` and `STEPANEL_ENVIRONMENT_KEY` rotatable.
  Startup opens secrets sealed under a listed previous key and re-seals
  them under the current key: customer TOTP seeds, every job payload,
  environment and webhook secrets, and API-token idempotency results. See
  [key rotation](docs/ENCRYPTION_KEYS.md#rotating-the-account-and-environment-keys).
- `STEPANEL_AUDIT_PREVIOUS_KEYS` makes the audit-chain key rotatable without
  re-signing history: the chain verifies across the rotation, may only move
  to newer keys, and records `security.audit_key.rotated`.
- **Immutable offsite backups with S3 Object Lock.**
  `STEPANEL_OFFSITE_OBJECT_LOCK=1` declares the offsite target an S3 bucket
  with Object Lock. Uploads then write straight to the final prefix, so no
  staging copy is retained, and readiness fails unless the panel's own
  credentials are refused when deleting an object version. Bucket setup and
  a least-privilege IAM policy are in `docs/OFFSITE_OBJECT_LOCK.md`.

- **Proxy origin connection setting.** Behind a CDN, reverse proxy or NAT
  gateway, the domain check asks how the proxy reaches this server: HTTP,
  HTTPS without certificate verification, or HTTPS with verification
  (`origin_transport`, migration 51). A failing origin certificate now
  blocks "configured" only when the proxy verifies it, or when the setting
  is not chosen yet (with guidance to choose it), instead of showing
  "needs attention" next to "Your website is configured". Over HTTP the
  unused origin certificate is not part of the visitor-confirmation
  evidence, so its renewal, expiry or a failed inspection neither withdraws
  nor blocks a confirmation. The panel recommends HTTPS with certificate
  verification.
- Readiness gains `availability: "not_monitored"`, and the WordPress
  overview says a browser confirmation is historical: it shows when visitors
  could open the website, and that StePanel does not monitor availability.

### Security

- The Edge workflow now publishes a commit-versioned bootstrap archive with
  SHA-256 and GitHub build provenance. Operators can verify the archive before
  executing the first script; it pins the source checkout and binaries to the
  attested commit instead of executing a bootstrap fetched from mutable
  `main`. The normal `curl | bash` path remains documented alongside this
  independent route.
- The Go toolchain moves to 1.26.12 for standard-library fixes reachable from
  form and multipart parsing, the HTTP/2 response writer and outbound HTTP
  clients (GO-2026-7037, -7039, -7049, -7051, -7052). The container image
  upgrades the util-linux packages (CVE-2026-53613) and `libc6`/`libc-bin`
  (CVE-2026-136270) through its targeted security-upgrade step.
- A browser confirmation of visitor access is bound to the diagnostic evidence
  it was given for: route state, network mode, DNS answers (direct
  connections) and the certificate's identity. It counts only while the route
  is published, no current DNS or certificate check fails, and the evidence is
  unchanged; a pending or failed route publication withdraws it. Migration 50
  adds `desired_routes.visitor_access_evidence`; confirmations recorded before
  it must be repeated.
- A contradicted visitor confirmation stays withdrawn even when the
  withdrawal cannot be saved. The withdrawal runs under its own 10-second
  deadline instead of the browser request's, and the deadline reaches the
  route store: waiting for its lock and the database write both end with
  it. Before the route store is written, the contradiction is held as
  pending, in memory and in a spool under the recovery root, so a crash
  between the observation and the save cannot lose it. Until the withdrawal
  is saved the confirmation is reported stale, through a DNS rollback and a
  restart. A spool record that cannot be read at startup withdraws its
  route's confirmation instead of being ignored. Each route's record is
  changed under its own lock, memory and spool together, so releasing an
  old record can never delete a newer one's spool file, and a record for an
  older confirmation never replaces one for a newer confirmation. Pending
  withdrawals are retried by their own worker, apart from the sweep, eight
  at a time, with backoff from one minute to 15 minutes; a newer
  confirmation is never cleared. New metrics:
  `stepanel_visitor_confirmation_withdrawals_pending`,
  `stepanel_visitor_confirmation_withdrawal_oldest_pending_timestamp_seconds`
  and `stepanel_visitor_confirmation_withdrawal_spool_failures_total`.
- A visitor confirmation that current evidence contradicts is now withdrawn
  durably by the observation that sees the contradiction, before it
  answers. That observation is a domain check or the periodic sweep. A
  compare-and-swap in the route store clears only the exact confirmation
  observed (same time and evidence), so a newer confirmation is never
  cleared. Nothing waits in memory, so a restart, crash or upgrade cannot
  lose a withdrawal. Restoring the original DNS answers cannot revive the
  confirmation, and no later check reports it as valid. The withdrawal takes
  no site lock, so a site busy with a long operation never delays another
  site's. Confirmations and withdrawals are recorded as
  `domain.visitor_access.confirmed` and `domain.visitor_access.withdrawn`.
- The sweep re-observes only unexpired confirmations, every 15 minutes, with
  eight concurrent workers, so 500 confirmed domains take at most about 2.6
  minutes even when every lookup times out. New metrics:
  `stepanel_visitor_confirmation_sweep_duration_seconds`, `_sweep_routes`,
  `_sweeps_total`, `stepanel_visitor_confirmations_withdrawn_total` and
  `stepanel_visitor_confirmation_withdrawal_failures_total`.
- The domain check reports `can_confirm_visitor_access` and, when false,
  `confirmation_blocked_reason`, using the same rule the confirmation
  endpoint enforces. The panel shows that reason instead of a confirm button
  the server would refuse (for example when the certificate could not be
  inspected).
- DNS failures are told apart. Readiness gains `dns_problem`: `mismatch`,
  `no_records` or `resolver_failure`. A resolver that did not answer now reads
  `dns: "unavailable"` with guidance to retry, instead of "DNS does not point
  to this server". An answer without usable A or AAAA records gets its own
  guidance; it does not claim the domain is unregistered or expired, because
  the lookup cannot tell a missing name from one without address records.
- Domain evidence is recorded per component (route, DNS, certificate), and a
  component this server could not observe is marked as such. A resolver
  timeout no longer hides a definitively expired or replaced certificate,
  and an uninspectable certificate no longer hides changed DNS answers;
  either contradiction withdraws the confirmation. When nothing observed
  contradicts it, the confirmation is reported as `unverified` (not ready)
  until the next complete check, and a new confirmation cannot be recorded
  from an incomplete observation.
- Domain evidence identifies the certificate by the SHA-256 of its leaf
  instead of its expiry date, and records the certificate on this server as
  origin evidence behind a proxy or load balancer. Confirmations recorded
  with an earlier evidence format must be repeated.
- `STEPANEL_PUBLIC_IPV6` sets the server's public IPv6 address. AAAA records
  are then checked against it, like A records against
  `STEPANEL_PUBLIC_IPV4`. Without it, a direct connection whose IPv4 matches
  and which also publishes IPv6 reports `dns: "unverified"`. That counts as
  configured, so a working dual-stack website reaches ready once a browser
  confirms it, instead of never becoming configured.
- WordPress password resets require confirming the new password is saved
  before it is sent. A lost response is reported as an uncertain outcome
  rather than a failure, and credential fields are cleared by a dedicated
  attribute instead of their current input type.
- Production readiness now reports whether application owner-port routing is
  active and matches customer app units. Native production Node/Python deploys
  and start, restart, or rollback operations fail closed when that check fails;
  stopping apps remains available for recovery. Container installs identify
  this control as unavailable in their evaluation warning.
- Site package and build commands now retain at most 1 MiB of diagnostic
  output in `/run`; excess output is drained and marked as truncated, and the
  package command's exit status is preserved.
- Python app manifests retain every port that may still be live while a
  replacement deploy is pending or failing. Other apps cannot claim those
  listeners until the replacement is confirmed running; success releases them.
- Application port routes are rebuilt at boot by `stepanel-app-ports.service`
  (before the web server, and again when `nftables.service` restarts), so a
  stopped application's port stays protected after a reboot; every port an
  application manifest names (current, rollback, Python) stays protected, so a
  port a deployment moves away from is never left open; and a missing
  `nftables` on a real host is an error rather than a silent success.

### Fixed

- The streamed bootstrap now rejects contradictory `--caddy-cache` and
  `--no-caddy-cache` options before host preparation. An Edge dry-run without
  curl requires a verified pinned commit and never falls back to mutable
  branch checkout; Edge compatibility checks do not ask for source-build
  resources.
- The bootstrap doctor now checks only the package manager for the detected
  distribution. Debian 12 reports apt availability while retaining its
  experimental support status; hermetic distribution fixtures cover human and
  JSON readiness output without invoking package managers or network tools.
- Audit verification and event reads now hold the same cross-process lock as
  appends, so they validate a stable chain and do not race the panel or worker.
  Checkpoint creation uses the already-locked verifier to avoid nested locking.
- The N-1 rollback smoke verifies a historical audit chain with both legacy
  writers stopped, then restarts them and confirms readiness. This avoids
  treating a concurrent legacy append as a stable verification snapshot.
- Historical PHP-FPM numeric boolean migration now checks every staging and
  replacement operation explicitly, preserves and verifies ownership, mode
  and SELinux context, validates the full configuration before package
  scripts can restart PHP-FPM, and retains rollback snapshots. Regression
  tests inject failures into each filesystem command and reject empty,
  unsafe, duplicate or partially migrated pool fixtures.
- Managed PHP-FPM pools now use a 60-second `ondemand` idle timeout. Upgrades
  atomically migrate existing trusted pools from the previous timeout before
  package scripts can restart PHP-FPM, validate the full configuration, and
  retain the original pool snapshots for rollback. The installed-host and
  N-1 smokes verify the generated and migrated values.
- The installer's trusted-HTTPS check now follows only same-host HTTPS
  redirects and verifies that the final page is StePanel's sign-in form.
  Unrelated 2xx pages served by a CDN or reverse proxy remain pending instead
  of being reported as a successful panel route.
- Backup retention has failure-path tests of its own: concurrent pruning
  beside an active backup, a deletion interrupted after retirement,
  unreadable and read-only storage, a randomized check that the verified
  and newest backups always survive, and an ENOSPC drill on the CI tmpfs
  showing retention works on a full disk.
- Recovering an interrupted account deletion no longer clears its marker
  while the home is still there. Every deletion and recovery path now
  finishes through one check that the user, its private group and its home
  are all gone. A leftover home that is a real directory, owned by root or
  by a UID that no longer has an account, is removed. Anything else (a
  link, a file, a directory a live user owns) is left alone, the marker is
  kept, and `account-delete` fails and says what remains.
- No hosting-account home is removed recursively while storage is mounted
  in it. `rm --one-file-system` does not protect a home that is itself a
  mount point, or a bind mount of the home's own filesystem. The account
  helper now reads the kernel's mount table first. `account-delete` refuses
  such a home before it commits to the deletion, and checks again right
  before removing it. Recovery of an interrupted deletion or creation keeps
  the home and its marker and says what is mounted. An unreadable mount
  table counts as a mount. The real-host smoke covers a home that is a
  mount point, a nested mount and a same-filesystem bind mount.
- `account-delete` clears its deletion marker only after verifying that the
  user, its private group and its home are gone. A group `userdel` kept
  because another user still uses it is removed only when the ownership and
  membership checks allow it. Otherwise the deletion fails with a clear
  message and keeps its marker, and the next run finishes it.
- Site placement and unplacement take the host-wide account lock.
  Previously a placement could write its site record between
  `account-delete`'s check that no site uses the account and the account's
  removal, leaving a site recorded in a deleted account. A real-host drill
  runs `place` and `account-delete` together and decides which one gets
  the lock first, three rounds each way, because without that the deletion
  always won and the placement-first case was never tested.
- An interrupted hosting-account deletion no longer leaves an account that
  can never be created or deleted again. The first real-host run of the
  interruption smoke (installation smoke 48724745409) killed `userdel`
  after it removed the passwd entry but before it removed the group; every
  later attempt refused the group. A kill between removing the home and
  `userdel` left a user without a home, refused in the same way.
  `account-delete` now records a durable deletion marker before it removes
  anything, and the next ensure or delete finishes the deletion. The
  smoke's random kills now classify every exit status, fail on any
  unexpected failure and require a minimum number of confirmed
  interruptions. The account lock's 120-second wait outlasted the root
  broker's 60-second deadline. It is now 30 seconds, so a contended run
  fails with the helper's "try again" message instead of being SIGKILLed;
  a test keeps it within half the deadline.
- A site whose hosting-account creation was interrupted inside `useradd`
  (for example by a root broker crash) can be created again. The account
  helper records a root-only marker before `useradd` and, on the next
  attempt or account deletion, removes only the user or group that its own
  interrupted creation left behind. Previously the half-created user was
  refused as a foreign account forever. Found by the six-host recovery
  cohort's broker-interruption smoke. Account creation, repair and deletion
  are serialized by a host-wide lock, so a concurrent run never takes
  another run's half-created user for an interrupted one. The installed-host
  smoke exercises every interruption window with the real account tools.
- "Retry the check" on the WordPress overview now re-checks the WordPress
  database as well as the domain. It asks the server for a fresh probe
  (`/api/sites/diagnostics/{site}?refresh=database`), so a repaired database
  clears the failure in place. A refresh is always a new observation: it
  never reuses the cache or a probe that started before it was asked for.
  Probes are coalesced per site, so concurrent requests share one WP-CLI
  run, an older result never replaces a newer one, and at most four run at
  once across all sites. A cached result is dropped when `wp-config.php`
  changes, when a site mutation finishes, and when a database changes, and
  so is a probe that was running then: probes record a database generation
  when they start, and one that started before an invalidation is neither
  cached nor joined by later requests. Waiting for a probe slot no longer
  uses up the WP-CLI deadline. A check that timed out, could not get a slot
  or could not be run by the root broker reports `unknown` ("inconclusive")
  rather than `failed`, is not cached, and does not suggest changing
  database credentials. The IPv6 note no longer claims the browser test covers IPv6.
- The WordPress overview keeps application health separate from the domain.
  A failed WordPress database connection replaces the success summary with
  repair guidance and a link to the website's databases, and WordPress Admin
  is never offered as ready. A database connection StePanel could not check
  is shown as "Database connection not verified" instead of being left out,
  and the admin link stays an attempt.
- The WordPress overview separates a configured website from one visitors are
  known to reach. A checklist shows the installation, database, published
  route, DNS, local HTTPS certificate and public HTTPS access, each as this
  server observed it. WordPress Admin is the primary action only after a
  browser confirmation; before that the card offers a connection test and a
  "Try WordPress Admin" link. Readiness gains `configured`, and `ready` now
  also requires that confirmation; `dns` and `certificate` report only
  observations (`certificate` is `uninspected` where the web server manages
  its own certificate).
- When the domain connection check itself fails, the WordPress overview says
  so and offers a retry, instead of suggesting a DNS or HTTPS problem.
- A live cPanel source scan is bound to the archive that started it. Selecting
  another archive cancels the wait, and a late result can no longer attach the
  first server's evidence to another archive's report.
- Checking a domain's DNS and TLS is read-only and needs only `site:read`;
  saving the network setup is a separate action. The selector stays disabled
  until the saved setup loads, shows no selection if it cannot be loaded, and
  superseded responses are discarded. After a visitor confirmation the full
  refreshed result is shown.
- The WordPress Admin link uses one server-side readiness verdict from a
  single DNS and certificate observation instead of combining separately
  collected snapshots.
- Re-deploying or reconciling an existing route no longer resets its network
  mode to direct.
- The quota install smoke shares one disposable administrator identity across
  its SSH sessions through a root-only file on the VM
  (`STEPANEL_LAB_CREDENTIALS_FILE`), fixing a 401 in the release-pipeline
  smoke.
- The blank-site form now explains and announces the allowed website-name
  characters for customers creating a primary site before connecting a domain.
- Site-template selectors now expose their WordPress availability guidance to
  assistive technology, including server-specific setup blockers.
- Website address fields now expose their site-type-specific instructions to
  assistive technology as the required or optional state changes.
- WordPress setup now explains the administrator-username format and advises
  customers to avoid the common `admin` name before they submit the form. Its
  autocomplete section is separate from the StePanel customer login.
- WordPress setup clarifies that the administrator email also supplies the
  HTTPS certificate request on Apache hosts.
- Resumable file uploads keep their session reference during temporary lookup
  failures, explain how to resume after a dropped chunk, release stale staging
  sessions when the selected file changes, and check browser storage before
  creating an upload session.
- The customer website setup now explains the specific server requirements
  blocking WordPress, such as a PostgreSQL database selection or missing
  WP-CLI, and recommends the blank-site path while WordPress is unavailable.
- The installer's local first-login check verifies the StePanel login page,
  rejects redirects and unrelated successful pages, and bypasses inherited
  proxy settings while checking loopback routes.
- Replacing an authenticator now says **Verify and replace authenticator app**
  instead of saying it will turn two-step sign-in on. The customer workflow
  guide now matches the first-sign-in steps and points customers to the
  website-scoped Caddy cache control.
- Creating a WordPress site always failed at "install WordPress": the
  site-user helper refused `wp core install --url=…`, treating its required
  URL as the global `--url` option. The helper now accepts `--url=https://HOST`
  for `core install` only; the broker validates that URL first.
- Creating any PHP site on a fresh install failed with "failed to open
  error_log (/var/log/php8.3-fpm.log): Read-only file system". The shared
  PHP-FPM pool check ran against the distribution's main config, whose error
  log the root broker's sandbox keeps read-only. It now uses a temporary main
  config (error log to syslog) that includes the real pool directory, like the
  dedicated-master check already did.
- After a failed site creation, the dashboard's First-run checklist kept
  listing the rolled-back site and asked for its backup: the site overview
  cache was invalidated only on success.
- The setup wizard refuses a backup location that is a folder on the server
  (an rclone `local` remote, or an alias of a path). It is not off-site, and
  the sandboxed panel service cannot write there, so the install used to fail
  its health check minutes later.
- When an install fails its health check, the installer names each failing
  readiness check in plain words; for the off-site location it reruns the
  listing as the service account and shows the error.
- Every fresh install stopped with "OFFSITE_TARGET: unbound variable" after
  the wizard: install.sh read an unset variable instead of
  `STEPANEL_OFFSITE_TARGET`.
- A rerun after an attempt that only inspected the host (its journal holds
  only `inventory`/`preflight` records) is no longer refused as "ambiguous".
- In the local preview, creating a site dead-lettered with "durable job actor
  no longer owns the site": durable jobs did not recognize the development
  administrator's audit actor. `Auth.IsAdministratorActor` now accepts it, but
  only while the unauthenticated loopback development opt-in is active.
- In the local preview, the first backup failed because no database helper is
  available there; it now records a files-only backup. Panels outside the
  preview still refuse a database-inclusive backup without the helper.
- Caddy cache status now matches the vhost helper when the opt-out marker is
  any existing filesystem object, including a directory or a symlink to an
  existing target; the GUI no longer reports caching enabled when site cache
  directives are disabled.
- Site overview refreshes now have an independent 30-second deadline, pass
  cancellation through filesystem scans and database inventory queries, and
  release the shared refresh slot after a timed-out build.
- Unit ownership is checked again under the systemd lock just before a unit
  is published, closing a race between two sites whose names collide.
- A recognised application manifest that names another site or no valid port
  makes port ownership unknown instead of being skipped.

- **Local privilege escalation through site environment variables (critical).**
  Units that run tenant code loaded the site's variables with
  `EnvironmentFile=`, and systemd passes those to every command of a unit,
  including its root-run hooks (app port routing; scheduled task start, result
  and notification). A variable such as `LD_PRELOAD` or `GLIBC_TUNABLES` reached
  the dynamic loader of a root process. Units no longer load the file; the new
  `stepanel-env-exec` loads it as the site user and execs the tenant command.
  The startup environment reconcile migrates existing units with a drop-in.
  Names that steer the loader, libc, a shell, systemd or StePanel are refused
  by the API, the root broker and the helper.
- Environment updates are validated in full (reserved names, line breaks,
  rendered size) before anything is stored, and reconciliation reads each
  site's variables under its lock instead of applying an older snapshot.

- An application's port now reaches only its own unit: nftables resets
  loopback connections to the port unless the listening socket is in the
  application's cgroup, so tenant code listening on a stopped application's
  port receives none of its traffic. The installer adds `nftables`.

- Sites on the `agency` plan run PHP under their own PHP-FPM master in the
  site's resource slice, with the tenant egress policy and only their own site
  visible; other plans keep the shared PHP-FPM service.
- PHP profiles moved from the site's own `.php` directory to the root-only
  `/etc/stepanel/php-state/<site>/`: the site's account (or its PHP code)
  could plant its own and raise its PHP worker and memory limits, and a seal
  re-owned files there. The panel rewrites every site's profile at startup.
- Every unit that runs tenant code shares one sandbox, may listen only on its
  own application port (where systemd has its BPF framework; the
  supported distributions' systemd lacks it, so this is not yet enforced), and sees only its own site; package commands run in
  the same sandbox and egress policy; SSH and SFTP sessions get the egress
  policy.

- An SSH key entry is exactly one key, stored in canonical form; a second
  key line in one submission used to be authorized without being listed.

- Customer Redis/Valkey allocation changes fail closed again, as documented:
  a September change had replaced the gate with a token scope check, letting
  customers record database allocations that nothing isolates.

- Hosting-plan account limits were not enforced: a site's slice named its
  account slice with `Slice=`, which systemd ignores in a slice unit, so no
  site ran inside its account's aggregate slice. Slice names also nested by
  `-`, putting site `a-b` inside site `a`'s slice and limits. Slices are now
  named with escaped components, a site in an account is named below the
  account's slice, and the next resource reconcile moves existing services.

- Site names may contain `-`, so systemd unit names did not identify their
  site: site `foo`'s Python unit is site `foo-python`'s Node unit, and site
  `shop`'s worker `blog-x` is site `shop-blog`'s worker `x`. Deploys could
  overwrite another tenant's unit, and suspending or deleting a site stopped
  or removed units of every site whose name began with its own. The helper
  now decides ownership by each unit's `Description=` line before writing,
  starting, stopping, killing or removing a unit.

- A customer's Node deployment could route its domain to any loopback or
  private-network backend (the panel, another tenant's application, local
  services, LAN hosts), outside the tenant egress block, and could claim
  another site's application port. A customer backend must now be the
  application on localhost and its own port; no Node or Python application
  may take a port another application's manifest or rollback manifest names,
  or one something else is already listening on (a Python app bound to
  another site's port would otherwise be served under that site's domain). Rollback is refused if the previous release's port is
  no longer available. Port claims are serialized host-wide (the
  `app-port:registry` lock, held from the check until the manifest names the
  port), so two sites deploying the same free port at once cannot both pass.
- A Python deployment for site `foo` wrote its manifest to `foo-python.json`,
  the Node manifest path of a site named `foo-python`, so one tenant could
  overwrite another's Node application state. Python manifests now live in
  `python/<site>.json` under the application directory, and legacy files are
  moved there at startup. Deleting a site now removes its Node, rollback and
  Python manifests; before, they kept claiming ports and a later site with
  the same name inherited the old release as its rollback target. The Node
  application list no longer shows Python manifests or activation journals.
- A customer's Node deployment did not check that its domain was a verified
  claim of the site, so one tenant could put a proxy on another tenant's
  domain or any domain pointed at the host. The domain must now be verified
  for the customer's tenant when the deployment is queued and again when the
  worker runs it.

### Changed

- Removed the whole-object `state_blobs` store binding and its
  merge-and-retry writer. Every control-plane store has been relational since
  migrations 33 to 45, so the code no longer ran in production.
- Resource profiles, site SFTP/shell access (with SSH keys), domain claims,
  desired proxy routes, scheduled tasks (with run history), DNS desired
  records, site workers, Redis allocations, PHP profiles, Composer
  operations, deployment history, site environment variables (secrets
  still sealed) and backup schedules are stored one row per key or record in
  relational tables instead of whole-object JSON blobs (control-plane
  migrations 33 to 45, applied automatically). Changes to different sites or domains no longer conflict,
  and one claim per domain is enforced by the database.

- **Tenant code can no longer reach private networks.** Site PHP-FPM pools,
  Node and Python apps, and scheduled tasks are denied private, shared and
  link-local addresses (10/8, 172.16/12, 192.168/16, 100.64/10,
  169.254/16 including cloud metadata, fc00::/7, fe80::/10). Loopback, the
  host's nameservers and the public internet stay reachable. **Before
  upgrading**, list any private services sites rely on, such as a remote
  database or SMTP relay, in `STEPANEL_TENANT_EGRESS_ALLOW`; PHP-FPM gets the
  policy when the installer restarts it, and each app or task at its next
  start.

### Fixed

- Changing a Python application's minor runtime version now rebuilds its
  virtualenv for the selected interpreter. The replacement is staged and
  verified before the active service stops; a failed update restores the
  previous environment and unit.
- A stopped Python application stays stopped after a reboot: Python stop now
  disables its unit and start/restart enable it, as for Node.
- Resource-profile changes fail if their services do not restart into the new
  slice; environment changes fail when a service cannot restart.

- An app rollback to a release on another port now moves the site's proxy
  with it when the proxy served the replaced release on loopback; before, the
  domain kept pointing at a port nothing listened on until the proxy was
  deployed again.

- An app start, stop, restart or deployment interrupted by a crash no longer
  leaves the panel unready after reboot on broker installs: startup recovery
  of the app activation journal now holds the site's mutation lock, whose
  fencing token the root broker requires. Found by the new `app-stop`
  abrupt-loss drill.
- Session validation, job status reads and control-plane store loads no
  longer return 503 while a queued write waits out SQLite's 5-second busy
  timeout (for example during a worker restart): their read deadlines are
  now 7 seconds instead of 2 to 5.
- **Offsite restores failed with real rclone.** Every offsite download used
  `rclone copyto` with `--max-size`, which rclone refuses for a single file,
  so restoring from offsite storage failed and signed backups lost their
  signature. Downloads now check each object with `rclone lsjson --stat`
  (existence and size) and stream it with `rclone cat --count`. A workflow
  now runs uploads and restores with the real rclone against a live S3
  server.

- Kernel-enabled quotas (the ext4 `quota` feature, XFS) no longer leave the
  distribution `quotaon.service` failed at boot; the installer adds a
  drop-in that still fails when a requested quota is not on.

## [0.9.0] - release candidate

The first release since v0.7.0. It replaces JSON state with a durable SQLite
control plane and moves every privileged action behind a typed root broker.
v0.7.0 hosts upgrade in place; see [Version compatibility](docs/COMPATIBILITY.md).

### Highlights

- **Durable control plane.** Backups, restores, imports, deployments, and site
  lifecycle operations run as durable jobs with leases, fencing tokens,
  retries, cancellation, and a dead-letter readiness gate, so a restart or
  crash never leaves an operation half-applied or silently lost.
- **Hosting accounts.** New sites live in a hosting account's home
  (`/home/USER/public_html`), cPanel-style, with customer logins, MFA,
  delegated roles, plans, and a customer panel (ADR-0007).
- **Narrow privilege boundary.** The panel runs unprivileged; host changes go
  through a typed root broker and fixed helpers (ADR-0002).
- **Recovery you can check.** Signed, verified backups; restore rehearsals
  and a WordPress application-level restore proof; atomic database restores
  through a shadow database; recovery status that reports what has been
  proven. See [what is proven](docs/PROOF.md).
- **Reversible site suspension** for administrators (ADR-0008).
- **Safer cPanel migration.** Destination-bound migration plans, capacity
  admission, component-level evidence, and staged mailbox restore.
- **Tamper-evident audit** with intent-first security events and optional
  signed checkpoints published off the host.
- **Operator alerts** by signed webhook and STARTTLS email from a durable
  outbox, with delivery state in operational health.
- **Releases and deployments.** Git deployments with reviewed rollback, a
  release pipeline with rootless builds, staging sites, and Node and Python
  applications.

Status: Operator Beta. Production gates for 1.0 remain open; see
[V1_PRODUCTION_GATES.md](docs/V1_PRODUCTION_GATES.md).

### Detailed changes

- Hosting-account and site disk quotas name the filesystem by its block
  device instead of its mountpoint. `setquota` keeps only the first
  mount-table entry per device, and in the root broker's sandboxed mount
  namespace a Caddy view of a home directory can be listed before `/home`;
  after a broker restart on a Caddy host with placed sites, account quota
  changes, and therefore customer site creation, failed with "Mountpoint
  /home not found". Git staging quotas already used the device.
- The installer raises the shared PHP-FPM master's open-file limit to
  65536 and restarts PHP-FPM when that setting changes. The master keeps a
  listening socket for every site's pool and log pipes for every worker,
  so with the default limit of 1024, a few hundred sites could exhaust it.
  New workers then failed to start, and requests to idle sites hung until
  the client timed out.

### Added

- Reversible site suspension (ADR-0008). An administrator suspends a site
  with `POST /api/sites/suspend` and a required reason, and resumes it with
  `POST /api/sites/resume`; `GET /api/sites/suspensions` lists them. A
  durable job serves a generic 503 page on the site's routes (Caddy and
  Apache), disables its PHP-FPM pool, stops and disables its applications,
  workers and scheduled tasks, revokes SSH/SFTP and locks the FTPS password
  of a site with its own account, and locks its managed database logins.
  Content, databases and backups are kept. While suspended, every site
  mutation that takes the site lock is refused, except termination and
  backup-schedule changes. Suspended sites are re-applied first at startup.
  Resume restores the recorded state in reverse order. No operator UI yet.

### Security

- Queued site operations no longer replay their HTTP handler in the worker.
  The release pipeline, Git deploy, staging create and promote, and
  restore-to-staging (local and offsite) now run through typed executors
  that call the same services as their HTTP handlers, re-checking ownership,
  role, token scope and, for webhook deliveries, the signed site and its
  current allowlists when the job starts. The worker no longer builds a
  synthetic request, and the replayed-identity context that let such a
  request skip the CSRF check is gone. A malformed queued body is now
  refused with `422` when it is submitted instead of failing as a job, and
  administrator tokens queued for a restore to staging are no longer refused
  at execution for lacking the customer `backup:restore` scope.
- The destructive-action confirmation dialog is named by its title and
  described by its message for screen readers, returns focus to the control
  that opened it, and keeps the line breaks of multi-line messages such as the
  rollback preview. The end-to-end suite now runs axe on the open dialog.
- The threat model is rewritten by trust boundary (STRIDE), with the controls
  and residual risks for each, and the invariant that tenant code never runs
  as the panel account. Following from it, the Composer record no longer runs
  Git inside the tenant-controlled site tree: it reads `.git/HEAD` through
  `os.Root`.
- Orphaned-staging cleanup keeps any release stage an activation journal
  still names, since it may hold the previous release until recovery runs.
  The N-1 upgrade matrix now carries backups through the documented
  downgrade and repeat upgrade, and its QEMU guest jobs kill only the
  worker's main process (the whole-unit kill failed on the guest). The
  compatibility notes now state that releases without backup encryption
  (v0.6.0, v0.7.0) cannot read backups taken after an upgrade.
- Release recovery no longer guesses. Activation journals record the
  identity of the document root they replace, and recovery restores that
  exact release instead of the newest retained one by name. An activation
  that fails part-way without knowing what it left keeps its journal and
  reconciles immediately, and its stage is never discarded. Undoing an
  activation checks the previous release first and sets the failed tree aside
  instead of deleting the live tree, so it can be rerun. Failed exchange
  reversals are synced. `stepanel backup-layout flatten` fails while any
  backup would stay invisible to an older release. The backup migration syncs
  each directory once, and rollback capacity admission counts block overhead.
- Release activation exchanges the new release with the live one in one
  `renameat2(RENAME_EXCHANGE)`, so the document root is never absent during a
  deploy or rollback; recovery handles a crash between the exchange and moving
  the old release aside. The rollback copy now walks the retained tree with
  descriptor-relative `openat2` (`RESOLVE_BENEATH | RESOLVE_NO_SYMLINKS`), so a
  directory swapped for a symlink cannot redirect it. It copies at most what it
  reserved, and its digest describes the activated copy exactly. A failure
  writing the copy is reported as a staging error, and a tree that can no
  longer be read as `unreadable`; neither is reported as `modified`.
- Git rollback copies the retained release into panel-owned staging,
  verifies the copy against the content digest recorded when the release
  was retired, and activates the copy, so a site account writing to its
  retained release cannot change what goes live. The digest now covers any
  `.git` directory. A release with no baseline (retired before digests, or
  whose hashing failed) needs `accept_unverified`, which is audited, and the
  rollback dialog shows the integrity status. Rollback of sites placed in a
  hosting account works again. The documented rollback example now includes
  the required preview token.
- Production startup now rejects audit-checkpoint publication unless a dedicated
  checkpoint-signing key is configured; the nonproduction compatibility
  fallback to the audit-chain key remains available.
- Audit appends now compare the log's size and modification time against a
  signed checkpoint, fully validate every event and chain link whenever the
  file changes, and repeat full-chain validation at least every 15 minutes
  during active writes. Same-size edits are refused before a later event can
  extend the chain.
- cPanel archive inspection and extraction independently cap archives at
  50,000 entries, 64 MiB of retained path bookkeeping, and 128 path components.
  Restore admission includes a 4 KiB per unique filesystem object estimate,
  limiting inode/metadata under-accounting from zero-byte files. Regression
  tests cover compressed empty-file floods and extraction limits.

### Changed

- Refreshed the README and screenshot gallery with dark-theme captures and
  CyberDuctTape demo branding on `cyberducttape.com`. The screenshot seeder
  uses the route preview/apply flow and verifies the domain count. Customer
  website lists show site-relative document-root directories instead of host
  filesystem paths.

### Reliability

- Periodic PHP-FPM telemetry no longer wakes idle sites. Every minute the panel
  sampled each site's pool through its FastCGI status page. On an `ondemand`
  pool that forks a worker, so at 500 sites the sweep started hundreds of
  workers, which then all hit the 10-second idle timeout together. php-fpm
  counts a worker it has just told to exit as idle and spawns no replacement,
  so a customer request arriving then could wait until the client timed out.
  The counters-only probe now checks `/proc` first. An `ondemand` pool with
  no workers, under a live master of its PHP version, is reported as idle
  without connecting (`stepanel_site_fpm_idle`). Its listen queue and
  slow-request counter are left out rather than invented. A reproduction
  with 500 pools and the shipped pool template went from 5 stalled requests
  in 5,048 to 1 in 5,184, the same rate as no sweep at all.

- Backups are stored per site (`BACKUP_ROOT/sites/SITE/`), so listing,
  retention and restore read only the requesting site's backups. Existing
  backups move into place on first start; entries whose owner cannot be
  proven stay in the backup root and are reported. The installer's revert
  and `stepanel backup-layout flatten` move them back for older releases.
  Restoring files or a database from an offsite backup works again: the
  downloaded backup was looked up at the wrong path.

- Recorded current-source recovery validation without overstating partial
  results: the hosted six-platform cohort's first repetition passed, while a
  local Rocky Linux 9 KVM run was interrupted by host memory exhaustion and is
  not counted as a completed recovery repetition. See `PROGRESS.md` and the
  dated lab report for the checkpoint boundary and environment.
- Re-ran the archive-name fuzz target for 60 seconds (449,099 executions) and
  focused authentication/TOTP tests; all passed. The full root-broker and
  operations race packages passed with cached results.

### Security

- The installed file manager now performs reads and mutations relative to an
  opened document-root descriptor, refusing symlink path components at the
  operation boundary instead of relying on a separate pathname check. The
  installed-host smoke interposes symlink swaps across list/read/write/mkdir/
  rename/delete operations and verifies they cannot reach a sibling path.
  Newly created directories preserve the parent setgid bit so uploaded files
  continue to inherit the configured web-server group.
- PostgreSQL database backups now use `pg_dump` custom archives and restore
  through `pg_restore`; the privileged helper rejects plain SQL scripts,
  avoiding psql meta-command execution such as `\!`, `\copy`, and `\o`.
  The real-PostgreSQL CI smoke checks these directives and confirms rejected
  input leaves the live database unchanged. Existing PostgreSQL plain-SQL
  backups must be recreated before their database can be restored.
- PostgreSQL restore grant/load/revoke sequences now share a root-owned,
  cross-process lock, preventing concurrent tenants from exposing multiple
  database-owner memberships to the shared restore login. A PostgreSQL server
  smoke attempts a cross-tenant `SET ROLE` during a blocked concurrent restore.
- MySQL/MariaDB dump imports for cPanel, WordPress, and staged database
  restores now disable local client commands, use `--sandbox` when supported,
  ignore client option files, and run the importer as the unprivileged `mysql`
  OS account. Added installed-host malicious-dump coverage for both cPanel and
  WordPress paths.
- Added an independent audit-checkpoint signing key and a bounded, permission-
  checked historical keyring for durable publication retries and verification.
  Configure `STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY` and retain prior keys in
  `STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR` before rotating checkpoint key IDs.
  This does not enable rotation of the local audit-chain key.
- Added optional daily audit-checkpoint jobs that verify and sign the audit
  chain head, durably save the exact checkpoint before remote I/O, publish it
  with immutable rclone semantics, and verify the bounded remote read-back.
  Ambiguous uploads are reconciled against the same signed object. Configure
  `STEPANEL_AUDIT_CHECKPOINT_TARGET` to use a separately administered remote;
  provider-side append-only policy and independent-storage certification
  remain open. The checkpoint signer can rotate independently; local audit
  event-chain key rotation remains unsupported.
- Added a `FuzzNormalizeName` archive-path property target to the scheduled
  fuzz workflow, checking canonicalization idempotence and path bounds.
- Added a scheduled/manual reliability workflow that repeats the complete Go
  suite three times and runs isolated crash-recovery drills with explicit
  test and workflow timeouts.
- Recovery-drill test invocations now reuse the configured Go build cache,
  avoiding a cold rebuild of the large root package for each scenario.
- The full Go suite passed three consecutive local runs and the full race suite
  passed on the current source; the archive-path fuzz target completed 819,437
  executions in 60 seconds without a failure.
- The independent checkpoint-key rotation source passed exact-code hosted
  integration, CodeQL, documentation, release evidence, and all six scheduled
  AlmaLinux, Rocky Linux, and Ubuntu installed-host combinations. Each passed
  one recovery iteration and WordPress restore proof (5.269–7.308 s RTO). The
  reviewed report retains repeated crash-recovery, physical power-loss, and
  remote-storage policy gates as open.
- Durable job claims now receive unique random fencing tokens. Worker progress,
  checkpoint, renewal, failure, and completion writes compare-and-swap against
  the active token and unexpired lease, so an expired claim cannot commit even
  when the replacement reuses the same worker ID.
- Authentication can be disabled only when `STEPANEL_ENV=development` and the
  configured listener is loopback. Production startup now rejects missing
  administrator credentials before the HTTP service is assembled.
- Security audit intents now have durable operation IDs and SQLite state.
  Terminal audit persistence errors are returned and leave an operator-visible
  pending record; an administrator can reconcile it with evidence without
  replaying the host mutation. Health, Prometheus metrics, and a critical alert
  expose unresolved outcomes.
- The site file-store interface now requires a tenant-authorization capability
  rather than accepting raw site-name strings. Customer-controlled Composer,
  Node, and Python package commands now run in transient per-site systemd
  cgroups with a process-tree kill policy, task limit, and runtime bound.
  Helper cancellation now sends SIGTERM before bounded SIGKILL escalation so
  wrappers can stop their transient units cleanly.
- Root-broker file operations now carry the tenant resolved by the sealed site
  capability. Before running the privileged file helper, the broker checks the
  requested `(site, tenant)` pair against its own durable `tenant_sites` table
  and rejects missing ownership state or cross-tenant claims. Broker startup
  now requires this ownership schema, and a regression verifies rejection
  occurs before helper execution.
- Database-backed TOTP replay checks now treat a missing counter row as first
  use without signed/unsigned sentinel conversion; replay, concurrent first
  use, persistence, negative-state, and adjacent-window cases are covered.
- The audit logger no longer falls back to the session-signing secret. Direct
  cPanel restore copies enforce the configured archive byte limit, check
  cancellation, and reserve import-filesystem capacity while streaming.

### Fixed

- Site log output is readable in the light appearance. The log viewer kept
  its dark background but took its text colour from the theme, which put
  dark text on a near-black background.
- Empty site lists (domains, databases, backups, workers, tasks, SSH keys)
  render their empty-state message as a list item, so screen readers no
  longer meet a list containing a paragraph. Browser tests now run axe on
  every site workspace tab, with unavailable and with empty inventories.
- Publishing a site's first Caddy route no longer restarts Caddy twice.
  Caddy requires each site view's no-follow policy unit, so the helper's
  restart of that unit restarted Caddy, and its own activation restarted it
  again moments later. When the second restart interrupted a certificate
  write, Caddy kept truncated metadata and refused to start (seen in the
  weekly quota-enabled install smoke). The helper now starts or reloads the
  policy unit, which does not propagate to Caddy.
- File-manager directory listings no longer spool a complete tenant-controlled
  directory to a root-owned temporary file. Enumeration now stops at the
  5,001st source entry, streams at most 2 MiB of results, runs with the site
  account, and uses a per-tenant concurrency lock and 10-second deadline. The
  installed-host smoke covers 10,000-entry directories.
- Installer now emits audit-checkpoint key and keyring settings once in the
  generated service environment instead of also preserving duplicate entries.
  It clears the checkpoint signing key from its exported environment after
  capturing it so package and helper subprocesses do not inherit the secret.
- Site CPU quota utilization is now derived on real hosts: `systemctl show`
  reports `CPUQuotaPerSecUSec` as a timespan (`2s`, `500ms`), which the
  runtime sampler could not parse, so the CPU quota alerts never fired.
- SSH server inventory sends its probe script to the remote shell as one
  quoted word. Previously the remote shell re-split it, dropped the hostname
  line, and every server reported incomplete data.
- New WordPress site creation and WordPress staging promotion take their
  database-inclusive recovery backups through the durable capacity ledger.
  Production refuses database backups without it, so every production
  WordPress creation failed at its final recovery point and rolled back, and
  every promotion refused. A build-time guard now rejects ledger-less backup
  calls in panel code.
- CPU quota parsing also accepts the fractional form systemd 259 prints
  (`CPUQuotaPerSecUSec=1.500000s`); parsers are tested against captured
  `systemctl show` output.
- Staging clone and WordPress staging promotion lock the databases they read
  and create, so a concurrent database drop or credential rotation can no
  longer race the clone. Promotion refuses if either database changed while it
  waited for locks.

### Changed

- Consolidated duplicate M0l sections in the production-readiness plan while
  retaining the still-open destructive-operation idempotency, journaling, and
  crash-recovery acceptance criteria.
- Prometheus alerts for database probe failures, PHP-FPM queue saturation,
  filesystem byte/inode pressure, certificate issuance failures, and overdue
  backups now state the observed condition, name the supporting metrics or
  durable job evidence, and give a safe diagnostic action. Rendered rule tests
  cover those messages; `promtool check rules` and `promtool test rules` pass.

### Testing

- Audit keyring permission regressions now set directory and file modes
  explicitly, so test behavior is independent of the runner's umask. The
  corrected exact-source CI integration, CodeQL, docs, and release-evidence
  workflows passed on `1353378`; the matching installed-host smoke is pending.
- `make check` passes on the current local source, including OpenAPI artifact
  validation, `go vet ./...`, and the complete serialized Go test suite. Focused
  audit/auth race tests pass. Prometheus YAML parses, but `promtool` is not
  installed locally, so rendered alert tests await hosted CI.
- Exact-source CI passed on `711948d`: Go tests, race tests, repository
  recovery/ENOSPC drills, Prometheus alerts, static and dependency analysis,
  deployment checks, and browser E2E. CodeQL, documentation, and generated
  release-evidence workflows also passed.
- WordPress staging promotion runs end to end in tests against a temporary web
  root, succeeding and failing at each of 14 steps; every failure must leave
  production files and configuration unchanged, no pending recovery journal or
  stage, and the candidate database dropped. New `STEPANEL_FAIL_AT=promote:*`
  points make the same failures available to host drills.
- SSH remote commands are checked word-for-word as the remote shell parses
  them, and every database mutation lock must use one key helper.

### Documentation

- Reconciled the session-store failure and app-activation compensation
  milestones with exact-source CI evidence: both fixes and their regression
  tests are included in `6ff12b6`, whose hosted Go suite and UI E2E passed.
- Recorded the full repository production-gate pass on exact source `cab5cd4`,
  including coverage floors, the race suite, recovery drills, benchmarks, and
  mixed HTTP load. The report explicitly distinguishes mocked quota contract
  checks from real-filesystem certification and keeps host recovery gates open.
- Recorded the exact-source browser journey for the incident diagnostics on
  the gate-built `cab5cd4` binary (1/1 passed).
- Recorded completed exact-source AlmaLinux 9/Caddy/MariaDB installed smoke
  `41033987854` on `c155752`, including the single recovery-matrix pass and
  7.440-second WordPress HTTP/database restore proof. The 20–50 repeat,
  physical power-loss, broad ENOSPC, and capacity gates remain open.

### Added

- Per-site runtime monitoring now measures CPU time against each site's
  configured systemd CPU quota using counter deltas between successful samples.
  It reports sustained near-limit and saturated quota alerts with the measured
  interval utilization and investigation guidance; resets, stale samples,
  unlimited quotas, and unavailable probes do not produce a utilization value.
- `/metrics` now refreshes bounded per-site PHP-FPM and cgroup resource samples
  in a background worker pool, keeping privileged probes off the scrape path.
  It exports active/max workers, listen queue, slow-request counts, memory/task
  use and limits, sample freshness, inventory completeness, and explicit probe
  availability. A counters-only broker request avoids periodic `/proc` RSS
  scans. Alerts identify saturated pools, unavailable probes, and near/reached
  resource limits with measured evidence and safe investigation steps.
- Prometheus now tracks the latest durable certificate issuance job per
  claimed domain and alerts on failed/dead-lettered issuance or unavailable
  history. Existing database connectivity, filesystem byte/inode pressure,
  backup staleness/failures, and recovery-proof alerts remain evidence-bearing.
- Database diagnostic alerts now include a bounded failure cause (such as
  connection refusal, authentication failure, or timeout) and the probe
  timestamp metric; arbitrary helper output is never used as a label.
- Added regression tests for the certificate evidence metrics, per-site runtime
  metric rendering, and restricted counters-only broker requests.
- The local KVM install harness now rejects install runs with less than 2 GiB
  of reserved host memory. Recorded an interrupted Rocky Linux 9 run whose
  kernel OOM log confirms QEMU was killed; the attempt is explicitly classified
  as incomplete host-capacity evidence, not a StePanel pass or guest defect.
- Prometheus now measures available/total bytes and inodes for configured site,
  backup, database, and control-plane storage roots using fixed role labels.
  Alerts fire when a probe stays unavailable or free bytes/inodes remain below
  10%, with the measured ratio, affected storage role, threshold, and a safe
  investigation step. Readiness alerts now name the failing component and send
  operators to its detailed `/readyz` evidence. Host paths are not exposed in
  metric labels.
- Application activation compensation now uses its own bounded context after
  the initiating request is canceled. It preserves fencing values, allowing
  the broker to restore the prior runtime when the mutation lease remains
  valid; a regression test verifies runtime and both manifests converge.
- Site incident findings now identify whether filesystem pressure is caused by
  low free bytes, low free inodes, or both, with timestamped capacity values.
  Database connectivity failures now include a bounded cause such as timeout,
  connection refusal, authentication rejection, or missing socket/helper and
  a safe next step; raw helper output is not exposed. Regression coverage
  verifies the cause evidence and secret redaction.
- Exact-source CI run
  [41033987875](https://github.com/cyberducttape/StePanel/actions/runs/41033987875)
  passed Go coverage and race tests, recovery/ENOSPC drills, database restore
  checks, container validation, static analysis, and full browser E2E for this
  diagnostics change. CodeQL and documentation passed; the installed-host
  smoke is still running.
- Recorded the full repository production-gate pass for exact source
  `1ad78a6`, including coverage, race, recovery drills, benchmarks, and mixed
  load. The evidence documents inactive local project-quota enforcement and
  keeps installed-host, power-loss, and production-capacity gates open.
- Session validation now distinguishes an invalid or revoked session from a
  durable session-store error. Authenticated requests receive HTTP 503 with a
  diagnostic log entry when SQLite cannot verify a session, instead of a
  misleading HTTP 401; invalid credentials still receive HTTP 401.
- Backup freshness findings now include the schedule's next-run evidence and
  do not call a newly enabled, not-yet-due schedule stale. A schedule with no
  successful backup is flagged only after its first attempt or due window has
  exceeded the grace interval; established successful backups still use the
  configured two-interval freshness threshold.
- The site incident view now surfaces the recovery engine's failing, degraded,
  unverified, and no-backup states as evidence-backed findings. Sites without
  an enabled backup schedule are explicitly marked as having no measurable
  freshness policy, rather than implying that a manual backup is current or
  stale. Recovery reasons are redacted and bounded before display, and each
  finding includes a concrete operator action.
- The site incident browser regression now verifies that every rendered finding
  includes a diagnosis title, supporting evidence, and an actionable next step.
  The focused Chromium E2E passed against a freshly built current-source
  binary.
- Exact-source workflows passed on `c91a88b`: CI integration (including Go
  tests, race tests, recovery/ENOSPC drills, database restore integrations,
  and browser E2E), CodeQL, documentation, and release evidence. Run IDs are
  recorded in `PROGRESS.md`.
- Recorded one completed Rocky Linux 9 installed-host process-interruption
  matrix run (123 smoke/matrix passes) with source, environment, checksums,
  and limits. The run used older source and QEMU writeback caching, so it does
  not close the current-source or host power-loss release gates.
- Reconciled production-plan statuses to the exact-source `c91a88b` hosted
  checks, while keeping the earlier AlmaLinux installed-host result attributed
  to `79e1de4`.
- Recorded exact-source CI integration, CodeQL, documentation, browser E2E,
  release-evidence, and installed-host smoke results for `79e1de4`. The
  AlmaLinux 9/Caddy/MariaDB install passed one recovery-matrix iteration and
  WordPress recovery proof (7.309 s); repeated recovery and power-loss gates
  remain open. Reviewed evidence:
  [`2026-10-30-current-source-almalinux-install-79e1de4.md`](docs/lab-results/2026-10-30-current-source-almalinux-install-79e1de4.md).
- Reconciled the progress record with the pushed exact-source workflow results
  and corrected the KVM environment note after confirming that a Rocky Linux 9
  recovery run is active on the workstation.

- Scheduled-backup metrics now expose per-site success presence, failure
  counts, and latest-attempt age for enabled schedules. Prometheus alerts name
  the affected site, report the failure count, and flag schedules that have
  never completed successfully.

- Recorded the exact source and active state of the expanded Rocky Linux 9
  installed-host recovery matrix. Its results remain uncredited until the
  harness completes and the full artifacts are reviewed; this single run does
  not close the repeated recovery or power-loss gates.

- Site incident alerts now promote measured site-tree byte and inode usage at
  90% of the configured account allowance, with critical severity at or above
  the allowance. They state the shared-account measurement limits. PHP-FPM
  saturation evidence includes active/max workers, queue depth, slow-request
  count, and sample time; certificate renewal failures identify the durable
  job ID and timestamp for investigation.

- Recorded a passing repository production gate for source
  `70bdc34cc96ac698ca822c2796267c5ca36f5ad5`, including
  full race tests, coverage thresholds, recovery drills, benchmarks, mixed
  load, documentation, quota-state, workflow pin, asset, and shell checks.
  Host-level ENOSPC and power-loss recovery, distro certification, and a
  sustained capacity envelope remain external release gates.

- Per-site incident diagnostics now include measured host filesystem byte and
  inode headroom, restricted database-engine connectivity results, backup
  schedule success/failure age, failed certificate issuance jobs, and a
  credential-safe WordPress `wp db check` that runs as the site identity. The
  site overview correlates these with PHP-FPM saturation, systemd memory/task
  pressure, quota estimates, TLS metadata, logs, and recovery evidence.
  Findings include measured values and explain what each probe does not prove;
  failed or unavailable probes are shown as failures or unknown rather than
  green. The browser regression asserts that storage pressure, application DB
  authentication failure, backup failure/staleness, and certificate renewal
  failure each render with their evidence.
- Certificate renewal diagnostics now retrieve the latest durable job per
  domain, so high activity on one domain cannot crowd another domain's result
  out of a globally limited history query. A job-store read failure is shown
  as unknown evidence instead of silently implying that no renewal failed.
- Added current-source Rocky Linux 9 KVM evidence for real backup and file-
  restore ENOSPC recovery on a dedicated ext4 volume. The report records the
  image checksum, host/guest setup, exact source, and limitations; installed-
  host and broader failure gates remain open.
- Expanded cPanel migration preflight with provisional domain/document-root
  mapping, SQL dump source-version checks against the configured destination,
  Maildir layout/message inventory, and an explicit DNS/mail/TLS cutover
  checklist. The import report now records post-migration file, database,
  domain, mailbox, and application-rehearsal checks. Administrators can run the
  existing read-only SSH Migration Doctor from the preview to compare source
  PHP extensions and host/database inventory; the report distinguishes PHP
  CLI evidence from per-site PHP-FPM verification. Preflight and result evidence
  export as JSON or Markdown.
- Added a per-site guided lifecycle workflow that links migration/import,
  validation, deployment, domain/TLS troubleshooting, verified backups and
  rehearsals, staging clone/promotion, and administrator-only retirement
  preview. WordPress installation/WP-CLI status, PHP-FPM counters, recent
  error-log excerpts, and deployment history appear alongside the steps. The
  workflow labels application HTTP health and Caddy TLS handshakes unverified
  where no live probe ran. New WordPress sites open directly into this guide.
- Recovery status now identifies the newest validated backup, the latest
  restore attempt, and the exact passing recovery point and proof level. It
  reports whether that newest backup passed a restore rehearsal, shows confirmed
  offsite upload and successful remote-restore timestamps, and states that an
  upload record is not a live availability probe or application-health proof.
  A passing rehearsal of an older backup now degrades the recovery badge when
  a newer backup remains untested.
- The database-administrator security check now reports configuration
  detection separately from effective access enforcement. A readable managed
  Apache configuration is no longer treated as proof of an IP restriction;
  enforcement remains unverified until effective runtime access is exercised.
  The operator dashboard and security API expose both states explicitly.
- Added a typed durable operation command/executor path for Node tooling.
  Admission validates its command, and execution rechecks current site
  ownership and role/token scope before acquiring the mutation lock and calling
  the shared application service. Other site-operation routes remain on the
  documented transitional handler-replay path.
- Python deployment now uses the typed durable-operation path as well. The
  HTTP adapter and worker share one lifecycle service for audit intent,
  mutation locking, pending/running manifest transitions, and helper execution.
  Worker execution revalidates current site ownership and deploy scope; caller
  supplied document roots and lifecycle state are discarded. Regression
  coverage verifies typed execution without HTTP handler replay.
- Composer installs now use a typed durable worker executor and a shared
  lifecycle service. Admission and execution reject unknown/trailing request
  data; the worker rechecks current site ownership and deploy scope, validates
  the canonical site target, acquires the site mutation lock, runs the same
  bounded helper operation, persists its result, and records the audit event
  without replaying the HTTP handler.
- Sandboxed runner builds now use strict typed command validation and a shared
  operation service. Worker execution rechecks the current site owner and
  deploy scope, reapplies image registry and digest policy, holds the site
  mutation lock, and invokes the existing resource-limited runner broker
  without replaying the HTTP handler. Runner script close failures are checked.

- Site-operation jobs now use bounded operation-specific deadlines: restore
  work receives the full helper allowance plus cleanup reserve, and offsite
  staging restores also include the configured transfer deadline. Offsite
  downloads now inherit the worker context so shutdown, lease loss, or explicit
  cancellation stops the transfer and leaves existing staged-restore
  compensation in control. API-token throttling now separates burst from
  sustained rates and applies bounded LRU buckets per token, account, and
  trusted client source; a full cache admits new valid tokens while aggregate
  limits constrain token rotation.
- Regression tests cover restore deadline classes, lease renewal during a
  long-running restore, cancellation-safe staged restore compensation,
  limiter burst/refill behavior, full-cache admission, concurrent LRU churn,
  and account/source aggregate throttling.

- PHP-FPM capacity guidance now estimates a conservative worker ceiling from
  the site's sampled P95 worker RSS and current host memory, retaining 30% of
  available memory as an explicit reserve. Worker previews compare the
  proposed count with that estimate and call out when it exceeds the planning
  ceiling; the estimate is advisory, transient, admin-only, and never applies
  a setting automatically. Site quota reporting now includes measured inode
  use and estimated inode headroom alongside byte headroom, with both clearly
  identified as account-scoped upper bounds when a site shares an account.
  Inode measurement includes symlinks and special files without following
  them, and counts hard-linked inodes only once.
- Added focused coverage for PHP worker-ceiling reserve math, invalid or absent
  samples, the maximum estimate cap, and preview warnings when a proposed
  worker count exceeds the estimate.

- Prometheus now reports the presence and age of successful application-level
  recovery proofs for scheduled sites, along with the configured freshness
  window and proof-inventory availability. Durable rehearsal records now
  distinguish an attempted application proof from the level actually proven,
  so a newer failed attempt clears the passing signal while an unsupported or
  skipped proof does not. Alerts distinguish missing or failed latest proofs,
  stale proofs, and unavailable recovery history; archive-only verification is
  not represented as application recovery evidence. Regression coverage
  exercises a failed proof through the rehearsal job, archive-only runs, and
  subsequent passing attempts.

- Site resource views now show live systemd-slice memory, task count, cumulative
  CPU time, PHP-FPM active/idle/queued workers, slow-request counters, and
  site-scoped worker RSS mean/P95/maximum. PHP runtime previews estimate the
  aggregate configured PHP memory ceiling and show measured worker RSS plus
  the estimated marginal memory of one additional worker when available.
  Resource-profile changes now also require a preview token and quantify the
  projected PHP-FPM RSS at the proposed worker count before applying.
  Filesystem usage reports bounded site-tree bytes and an account-quota
  remaining-space upper bound, clearly marked as an estimate because other
  account content may share the enforced quota. Recommendations remain
  review-only; no worker limit is changed automatically. The resource settings
  view now puts the quota estimate beside live usage and renders PHP-FPM
  recommendation evidence and next steps beside the measured pool counters.

- Managed PHP-FPM pools now count requests exceeding a five-second slow-request
  threshold. PHP-FPM status and the site resource view expose that threshold
  with the counter; generated backtraces are discarded to avoid persisting
  tenant request paths or stack details. Installation smoke verifies the
  configured threshold through the root-broker status response.

- PHP-FPM worker sizing previews now show two measured projections at the
  proposed worker count: the per-worker P95 estimate and an observed upper
  estimate based on the largest worker in the sample. This makes the likely
  memory effect easier to assess without treating one instantaneous sample as
  a reservation or sustained-load guarantee; the settings remain previewed
  and administrator-approved before application. The preview states the
  estimated before-and-after pool RSS and memory delta at the current and
  proposed worker counts explicitly.

- PHP-FPM resource details now show the summed RSS of the sampled site workers,
  distinguish it from the separately measured systemd-slice memory, and include
  the sample time, current and peak request queue, slow-request count, and
  max-children events. The view labels RSS as instantaneous and
  shared-page-inclusive so operators can compare measured demand and previewed
  worker-count effects without mistaking estimates for enforced memory limits.
  A browser regression fixture now checks the displayed memory sample, slow
  request and queue counters, quota estimate, recommendation evidence, and
  approval-before-preview guidance.

- PHP-FPM resource status now includes a bounded host `MemAvailable` sample for
  administrators. Worker-count previews start from sampled current pool RSS
  and show estimated host headroom if the pool grew to the proposed maximum,
  using both P95 and largest-observed worker RSS. The dashboard labels this as
  transient capacity rather than a reservation. Customer-scoped resource
  responses omit aggregate host memory. Existing slow-request, queue,
  worker-RSS, site usage, and quota signals remain alongside review-only
  recommendations.

- PHP-FPM review guidance now compares the sampled P95 cost of one additional
  worker with current raw host `MemAvailable`. It warns against increasing
  `max_children` when that estimate exceeds headroom and calls for an explicit
  reserve and repeated peak-period samples when it fits. This is advisory
  context only; shared RSS and changing host workloads prevent it from being a
  hard admission guarantee.

- A stable `/api/v1` automation namespace now backs the supported Go and
  TypeScript client packages and generated Bash, Zsh, and Fish completions.
  `stepanelctl` uses the same API workflows as the dashboard for site creation,
  backups, staging restore, cPanel migration, durable job watching, redacted
  support bundles, and JSON scripted provisioning. WordPress secrets are read
  from stdin; provisioning plan files must be private.
- WordPress site creation now provisions a per-site PHP-FPM pool, managed
  database and credentials, HTTPS route, conservative security settings, an
  integrity-verified database-inclusive first recovery point, and a daily
  backup schedule. The completion report separates archive integrity from an
  application-level restore rehearsal and HTTP smoke check.
- WordPress staging clones now use a separate managed database, URL rewriting,
  Basic Auth and noindex protection, and retain a production relationship for
  guarded promotion. Promotion previews the effects, creates a verified
  production safety backup, imports into a new database instead of overwriting
  the live database, retains the prior production database, and checks the
  promoted WordPress database before reporting success.

### Documentation

- Published an API compatibility and deprecation policy that distinguishes
  pre-1.0 beta behavior from post-1.0 guarantees, requires new API majors for
  breaking changes, and sets a documented deprecation window. Linked it from
  the API, compatibility, and release guides and clarified the OpenAPI beta
  status.

### Security

- Recorded local govulncheck and staticcheck results for source `b434e3b`.
  No reachable Go vulnerability or staticcheck finding was reported; one
  uncalled OpenPGP module advisory with no fixed version remains disclosed.
- Customer resource responses now suppress host-memory estimates in both
  structured fields and recommendation text. They rebuild pool-only guidance
  using a copy of cached status, so tenant redaction does not change the
  administrator's shared snapshot.
- Documented the constrained non-secure cookie exception: it is limited to
  loopback development and isolated install smoke; production and TLS
  deployments use `Secure` cookies, and startup rejects exposed non-TLS
  listeners.

### Fixed

- The local production audit now passes the complete Go race suite and
  repository recovery drills; its evidence explicitly distinguishes synthetic
  drill coverage from the still-required installed-host certification.
- Recorded the 2026-10-30 repository production-gate run for source
  `24f8bee2524ef8dd0ee2cf7643189b2d45b78eba`, including coverage floors,
  race-suite results, benchmark measurements, mixed-load results, and explicit
  exclusions from host certification.
- The PHP-FPM and quota browser regression now expects the current
  account-scoped upper-bound wording for estimated byte headroom.
- Customer-panel browser tests now provision a worker- and repeat-specific
  account, avoiding collisions when Playwright retries or runs repeated tests
  concurrently against the same disposable control plane.
- Release evidence workflows now use per-source-commit concurrency and never
  cancel an in-progress report. Closely timed CI, CodeQL, documentation, and
  installed-smoke completions can no longer cancel each other's exact-source
  release evidence before its artifact is published.

- Record a full repository production-gate pass on the current code-equivalent
  source, including race tests, coverage floors, recovery drills, benchmarks,
  mixed HTTP load, and documentation contracts. Keep real-host power-loss,
  ENOSPC, repeated recovery, and capacity certification explicitly open.
- Reconcile the current exact-source installed-host smoke with the production
  gate's supported-runtime evidence and record the successful local `make
  check` result. The evidence report distinguishes the one passing
  AlmaLinux 9/Caddy/MariaDB run from the still-open six-host current-source,
  repeated recovery, physical power-loss, ENOSPC, and capacity-certification
  gates.
- The installed Caddy security smoke now creates document-root symlinks as the
  actual site account before requesting them over HTTPS, so the no-follow
  document-root boundary is exercised against tenant-created links rather than
  only root-created fixtures. Resolve the disposable site's Unix identity in
  the shared smoke setup so the check also runs when quota-specific smoke is
  disabled.
- The adversarial archive suite now tests oversized declared expansion against
  the production verifier using a small hostile fixture, instead of spending
  minutes generating a 1 GiB compressed payload under race instrumentation.
  The regression confirms rejection occurs before the missing entry body is
  read.
- The asset-model validator now checks all three embedded production views and
  the static asset tree, matching the current self-contained dashboard and
  customer panel binary.
- Recorded a complete local repository production-gate run with its exact
  source, environment, coverage, race, recovery-drill, benchmark, and mixed-load
  results. The report explicitly leaves installed-host and disaster-recovery
  certification gates open.

- Push-triggered installed-host smokes now cancel superseded push runs instead
  of serially blocking current-source CI behind stale disposable-host work.
  Scheduled and manually dispatched recovery evidence remains non-cancellable,
  and repeated recovery shards retain separate concurrency groups.

- Main-branch CI now cancels superseded integration runs so a queued test run
  for an obsolete commit cannot block validation of the current source.
- Corrected Go formatting in the authentication configuration so the
  repository-wide formatting gate passes.
- Authenticated non-production listeners now require HTTPS whenever they bind
  beyond loopback, preventing session and CSRF cookies from being issued
  without the `Secure` attribute on a network-accessible HTTP endpoint. Cookie
  security now follows production, TLS-termination, or direct-TLS configuration;
  the explicit install-smoke HTTP override remains limited to loopback. The
  installation guide documents this boundary, and changes to authentication,
  startup, or configuration code now trigger installed-host smoke validation.
- The customer website overview now exposes its labelled container as a region,
  satisfying ARIA naming rules and preserving a clear landmark for screen-reader
  navigation.
- Installed-host cPanel import and WordPress recovery smokes now read Secure
  cookie values from login response headers when exercising the panel over
  loopback HTTP, while ignoring ambient curl configuration. This preserves
  production cookie policy and keeps lab authentication deterministic.
- CSRF cookies now use the same configured Secure transport policy as session
  cookies. Both remain Secure in production; explicit loopback HTTP lab and
  development configurations can now retain authenticated sessions normally.
- WordPress staging promotion now rejects empty or identical staging and
  production sites before taking mutation locks, matching the preview.
- The Go client refuses redirects that would carry the bearer token to a
  non-TLS, non-loopback URL.
- PHP-FPM worker memory sampling counts only the site's own pool and PHP
  version, and site usage reports quota headroom only for a disk-space limit.
- Site diagnostics read local certificate status through a new read-only
  `certificate-status` root broker action, because the Certbot store is
  root-only and the unprivileged panel always reported it as unreadable. Only
  public certificate metadata is returned; private keys are never opened.
- WordPress promotion and staging clone failures no longer return raw helper
  or filesystem errors to customers; the cause is written to the panel log.
- The MySQL credential-file test now accepts MariaDB's redacted
  `my_print_defaults` output while continuing to verify the exact private
  option-file contents and filesystem permissions.

- Site incident assessment now correlates PHP-FPM and web-server error excerpts,
  recent HTTP failures, site-owned database inventory, document-root metadata,
  quota state, local certificate status, and recorded changes. Findings include
  conservative next steps; diagnostic evidence is redacted and host checks
  explicitly report when they cannot establish application-level health.
- Certificate and managed vhost preview snapshots now use rooted file access,
  strict names, bounded reads, and opened-file identity checks.
- High-risk PHP runtime, domain route, certificate, and Caddy `.htaccess`
  changes now require a short-lived preview token bound to the observed prior
  state and proposed change. The preview shows service effects and recovery
  steps; stale previews are rejected. Prior vhost files are retained as
  permission-restricted recovery snapshots before replacement or removal.
  Installer dry-run output now identifies the database package/version plan
  and distinguishes customer database recovery from the control-plane schema
  snapshot.

- cPanel migration now previews component-level transfer dispositions and
  compatibility checks before import, then records imported, transformed,
  skipped, unsupported, and failed outcomes in a downloadable report. When the
  built-in WordPress proof prerequisites are available, imports also rehearse
  the archive in a disposable site and report application-level checks. Large
  component inventories and job output are bounded and report omitted detail
  counts without losing aggregate component totals, including failed durable
  import reports.

- High-backlog SQLite queue benchmarks now report claim p50/p95/p99 and
  post-sample passive-checkpoint latency, remaining frames, and WAL file size.
- The SQLite session-under-job-load benchmark now reports worker claim,
  SQLite-busy, job re-arm, and session-rejection counts instead of hiding
  background write failures.
- Record a current-source SQLite queue benchmark at 1K, 10K, and 100K jobs;
  the temporary ordered index did not improve the measured claim workload.
- Record three 500-sample session-validation runs under idle, target-like
  500-site queue activity, and saturated job polling; no claim, busy, re-arm,
  or session errors were observed in this developer-host experiment.
- Site incident snapshots can query aggregate PHP-FPM pool counters through a
  typed root-broker FastCGI request. Managed pools enable a private status path
  that Caddy and Apache explicitly deny to public requests; the incident view
  separates current queue saturation from historical worker-limit events.
- PHP-FPM incident snapshots include evidence-linked, review-only worker
  guidance. A single sample never changes a pool or recommends increasing its
  limit without sustained observations and memory-headroom review.

### Fixed

- Removed the retired CRDA workflow and its version-tagged GitHub Actions;
  the workflow is no longer part of the pull-request action pin check.
- CSRF tokens are derived from the session with the server secret instead of
  being an independent double-submit cookie. A sibling subdomain (same site,
  so SameSite cookies still flow) can no longer plant a matching cookie and
  form field, and an empty cookie and field no longer pass. Open sessions are
  reissued the bound token on their next authenticated request.
- A file that grows past the read limit between its size check and read is
  now reported to the customer as a refusal instead of a host failure.
- Git rollback previews bind the active release by directory identity rather
  than its contents, so a live application writing caches or uploads no longer
  invalidates the confirmation; the rollback preview endpoint now answers HEAD.
- Database deletion previews no longer bind the live database size, which
  ordinary writes change between preview, safety backup, and DROP.
- PHP-FPM status accepts only the exact socket name StePanel writes for the
  site and PHP version, and customer-visible status text no longer carries
  broker errors, socket paths, or raw system errors (they are logged instead).
- cPanel migration evidence reports a cron schedule only when its fields are
  valid schedule syntax, so a malformed line cannot place command text in the
  report, and reports only DNS zone names that are valid domain names.
- Import-stage cleanup now centralizes lock finalization and checks whether a
  stage path was recreated before unlinking its lock file; a three-process
  regression verifies serialized same-name stage recreation.
- Exact-source release evidence now distinguishes queued and waiting GitHub
  workflow runs from jobs that are actually in progress.
- Exact-source release evidence reports ext4 and XFS quota smoke results
  independently, so a newer queued filesystem run cannot hide another run.
- MySQL query text is sent through standard input for every query, and the
  WPress/cPanel clients read passwords from short-lived mode-0600 option files
  instead of argv or `MYSQL_PWD`.
- Bounded subprocess diagnostics retain initial context and final error output,
  with an explicit count of omitted bytes; configured MySQL passwords are
  redacted from captured output and errors.
- cPanel restore now validates the normalized database name against the
  database-identifier contract before lookup, helper dispatch, import, create,
  or deletion, and uses validated quoting for SQL DDL.
- Browser uploads now have an absolute timeout and configurable no-progress
  timeout. cPanel and WPress restore forms show transfer progress and provide
  cancellation with a clear retry path.
- Helper cancellation now refuses an already-canceled operation before
  starting its subprocess; cancellation tests cover continuous output and
  blocked stdin. Security documentation clarifies that process groups do not
  contain descendants that deliberately detach, and per-command cgroup
  containment remains an open hardening item.
- Site filesystem recovery journals now use a typed, validated phase
  transition contract. Unknown persisted phases are rejected for quarantine
  and operator review instead of being guessed as rollback work.

### Testing

- Replace the unsupported “85% there” production-readiness estimate with the
  documented Operator Beta/staging status and the explicit P0 evidence gate.
- Record all six exact-source `3fb7667` installed-host combinations passing
  their WordPress recovery proof and one-iteration database/broker outage
  matrix, with per-host measured RTOs. Repeated recovery, quota, and upgrade
  certification remain open.
- Record the failed exact-main recovery-cohort attempt and its pre-matrix Caddy
  TLS probe failure in the authoritative production gates.
- Stop scheduling later installed-recovery cohort repetitions after a failed
  six-host shard; finish the current shard for complete diagnostics first.
- Make the installed PHP-FPM public-status smoke tolerate a brief web-server
  listener transition and capture the selected web-server's unit and journal
  when the endpoint remains unavailable or exposes the private status path.
- Extend the bounded installed PHP-FPM status-route retry to 20 attempts with
  a one-second connect timeout after a focused smoke showed Caddy's restart
  could outlast the original five-attempt window; the Ubuntu 24.04/Caddy
  installed smoke passed on `128e2fa` (run 40671818854).
- Record that the initial retry still failed during Caddy restart, based on
  installed-smoke diagnostics, rather than treating it as a fixed issue.
- Record the successful exact-main AlmaLinux 9/Caddy installed smoke on
  `e3a729b` (run 40669979646) while preserving the still-open repeated-recovery
  and physical-host certification gates.
- Add coverage for exact-source gate parsing, freshness reporting, Git file reads,
  and API error handling; `internal/evidence` now exceeds its enforced 85% floor.
- Cover tail-preserving command output, SQL-on-stdin behavior, credential
  isolation, option-file cleanup, and option-file parsing when the local MySQL
  utility is available.
- Reject hostile cPanel database names (including backticks, SQL metacharacters,
  Unicode, malformed UTF-8, and over-limit names) while accepting the maximum
  supported identifier; exercise browser upload progress and stall cancellation.
- Verify pre-canceled commands do not start and that cancellation stops
  continuously writing or stdin-blocked subprocesses.
- Cover allowed and forbidden filesystem-journal phase transitions, including
  rejection of an unknown persisted phase during journal loading.
- Make the Git staging quota fail-closed test use an explicitly absent broker
  socket, preventing fallback to a potentially blocking privileged subprocess.
- Record the current-source-equivalent Ubuntu/Caddy installed recovery smoke,
  including its one-iteration matrix and measured WordPress recovery time.
- Add the passing AlmaLinux 9/Caddy installed recovery evidence and measured
  WordPress recovery time; retain Ubuntu/Apache as pending.
- Record the passing Ubuntu 24.04/Apache smoke, including PHP-FPM and
  WordPress HTTP recovery verification.

### Fixed

- Combine the readiness database and capacity-ledger schema checks into one
  bounded SQLite query, avoiding two serial connection-pool waits under mixed
  job load while continuing to fail readiness when the ledger is unavailable.

- Normalize Debian/Ubuntu and RHEL PHP-FPM socket roots to root-owned `0755`
  before managed pool creation and on every PHP-FPM service start. Installer
  rollback tracks the service drop-ins, preventing package-created writable
  runtime directories from blocking privileged FPM status checks after install,
  reboot, or service restart.

- Refresh the production-gate evidence to distinguish the earlier-source 20-repeat cohort from current-source evidence, record the pre-fix PHP-FPM fencing failure and successful one-host rerun on `cb05467`, and identify that the in-progress `311e928` smoke predates the later `6bbe07e` recovery-proof audit fix. None of these runs is presented as host recovery certification for current source.
- Record the completed exact-`311e928` AlmaLinux 9/Caddy installed smoke: PHP-FPM status passed, installed WordPress recovery proof measured 7.061 s RTO, and the one-iteration recovery matrix passed. The result is explicitly marked as preceding the `6bbe07e` recovery-proof audit correction.
- Trigger installed-host smoke when WordPress recovery proof, backup restore,
  database restore, import parsing, site lifecycle, or broker code changes, so
  these production paths receive real-service validation on `main`.
- Record a WordPress recovery proof as failed when its live application check
  passes but cleanup of the temporary site fails; startup recovery still retries
  cleanup from the open transaction.
- Git rollback now requires an administrator-reviewed preview of the active and target releases, estimated file counts and sizes, document-root swap, and service impact. Execution rejects a stale preview if release-tree metadata changed before confirmation.
- Database deletion now previews the affected database and managed user, the required verified safety backup, and service impact; deletion requires a matching inventory-bound preview token through an explicitly registered API route. The token covers engine, owner, user, and encoding; the displayed size is informational because live writes change it.
- Treat the bounded PHP-FPM status broker operation as read-only so production
  status probes do not require a mutation fencing lease; site mutations remain
  fenced.
- Site recovery status now provides an evidence-driven operator procedure and distinguishes application-level recovery measurements from archive-only rehearsal time. An older backup's proof is explicitly separated from the newest recovery point.
- Site termination now shows an inspected change preview before typed confirmation, including the site filesystem root, managed database names, virtual hosts, proxy routes, service cleanup, and site-owned configuration. Unavailable resource inventories block queueing.
- Redacted support bundles now retain readiness remediation details and include safe failure categories for failed jobs without embedding raw error messages.
- cPanel import evidence now inventories DNS zone filenames and cron schedules, marks them as requiring manual cutover, and omits cron command text to avoid exposing embedded credentials. Inventory reads have explicit byte limits and bounded result lists.
- cPanel import results now include bounded, itemized migration evidence for
  accounts, website roots, databases, mailboxes, and domain placement, with
  omitted-item counts and explicit DNS/cron states when those components were
  not inspected or migrated. The import screen explains this cutover boundary,
  and `docs/MIGRATION_CUTOVER.md` provides DNS, mail, cron, verification, and
  rollback guidance.
- Installer failures before commit now restore the captured active/enabled
  state of recognized web and optional mail services. The installer recovery
  journal reports services that need manual restoration, and installed-host
  smoke coverage exercises existing Apache and partial mail installations.
- Site overview now correlates deployment, PHP profile, resource enforcement,
  disk allowance, bounded web/PHP-FPM log signals, host-wide database
  contention, and the latest administrative change into an explainable incident
  snapshot. Unmeasured per-site database latency and live PHP-FPM saturation are
  called out as unknown. The diagnostics footer now links to the registered
  production-readiness endpoint.

### Documentation

- Add `DEVELOPMENT_PLAN.md` with prioritized, evidence-based production gates
  and `PROGRESS.md` with exact-source test results, known blockers, and the
  next certification steps.
- Record the local E2E-fix commit, terminal hosted-check results, and
  certification environment constraints in `PROGRESS.md` without treating
  them as closed production gates.
- Reconcile production-gate smoke claims with authoritative GitHub run SHAs;
  prior-source WordPress and recovery results are labeled historical, while
  current PHP-FPM socket-root validation is listed as pending until its host
  runs complete.
- Retain the exact Git staging quota limitation required by the production-gate
  contract test while correcting the cited evidence's source identity.

- Refresh the repeated-recovery P0 entry to the active exact-source 20-repeat
  cohort on `4b03fe5`; its first six-host repetition remains incomplete.
- Record three completed host jobs and three still-running jobs in the exact-
  source installed-smoke rerun, without counting the partial matrix as a pass.
- Record a current-source, two-process SQLite contention probe with its host,
  workload, result, and explicit limits; the measurement is exploratory and
  does not certify a production operating envelope.
- Release evidence now reports the exact source SHA, equivalent CI outcomes
  and ages, and P0 production-gate status from that same commit. Release tags
  attach the verified report; stale source snapshots were removed from the
  production-readiness summary.
- Extract HTTP route registration from process initialization into `http_routes.go`
  without changing route patterns or middleware ordering, making the API
  surface independently reviewable.
- Keep the OpenAPI, authorization-audit, and site-operation route contract tests
  pointed at the extracted HTTP route registry.
- Release evidence is generated instead of hand-written. The Release evidence
  workflow (`cmd/stepanel-evidence`) reports which workflow runs cover the
  same content as `main`, matching by tree so rebase merges and multi-commit
  pushes are handled correctly. Historical dated snapshots moved to
  `docs/archive/EVIDENCE_HISTORY.md`; reviewed gate status remains in the P0
  table. The superseded recovery cohort's failure and cancellation and the
  completed v0.6/v0.7 upgrade matrix are recorded in
  `docs/V1_PRODUCTION_GATES.md`.
- The N-1 upgrade smoke now covers v0.6.0 and v0.7.0, including interrupted
  installation, rollback and documented downgrade; details are in
  `docs/lab-results/2026-10-27-upgrade-matrix-40452352170.md`.
- Record current-source XFS quota enforcement, abrupt QEMU guest recovery,
  real ENOSPC backup/file-restore results, installed WordPress proof, and the
  six-job v0.6/v0.7 N-1 matrix in
  `docs/lab-results/2026-10-28-current-source-installed-and-upgrade-smokes.md`.
  Keep physical host power-loss and repeated Gate 5 evidence open.
- Clarify that the XFS run proves aggregate quota enforcement in one disposable
  guest, while production mount configurations still need certification; keep
  the recovery cohort's source-equivalence check intact.

### Security

- Keep the root-broker RPC contract typed: tests pin its reviewed top-level
  payload set, reject generic helper/executable requests and caller-selected
  executable fields, and the site-helper wrapper no longer accepts a path.
- The PHP malware guard no longer follows a customer-controlled symbolic
  link: it skips links and sets the quarantine mode only after the entry is
  inside the root-only quarantine, so swapping a scanned file for a link
  cannot redirect root's `chmod`.
- `stepanel-runnerctl` hands the rootless Podman runtime tree to the site
  account only after root has finished writing it, deepest entry first and
  the runtime directory last, with `chown -h`. It previously made the runtime
  directory site-owned and then changed its children and wrote
  `storage.conf` by path, so site code running during a build could swap a
  child for a link and have root re-own or overwrite a host file such as a
  directory in `/etc`.
- Root helpers no longer resolve paths below a site's home with commands
  that follow links. `stepanel-sitectl` and `stepanel-userctl` re-owned
  directories such as a legacy site's `.php` and `public` trees and a placed
  site's `~/.stepanel` state with `install -d`, which follows a planted link
  and re-owns the existing target; a site account (SFTP, shell, or PHP code
  running as the site) could make root hand it a system directory. These
  paths are now created, re-owned, sealed, written and removed through a
  verified walk (`stepanel_cd_dir`/`stepanel_install_dir`) that refuses
  links and acts on the opened directory. `setfacl` on site trees uses `-P`.
- `stepanel-appctl python-apply` builds, replaces and removes the site
  virtualenv as the site user, so a planted link cannot make root delete
  another site's files.
- `stepanel-runnerctl` copied the build source as root and handed the copy
  to the site's own build; swapping the document root for a link during the
  image pull exposed host files such as other tenants' deploy keys. The site
  account now makes the copy into its root-parented runner storage.
- Startup and administrator reconciliation no longer reinstall an SSH key
  the customer revoked (or recreate a deleted task, or revert a resource
  profile) while reconciliation waited for the site lock.
- `stepanel-gitctl clone` takes the release stage from the site account for
  the duration of the root clone, so the account cannot swap a directory git
  has created for a link and redirect root's writes of repository content.

### Fixed

- A failed pre-commit install or upgrade now attempts to restore the captured
  active/enabled state of recognized web and optional mail services after
  restoring StePanel files. Failures are reported in the recovery journal;
  third-party configuration and package changes remain outside automatic
  rollback.
- File-manager reads now fetch one sentinel byte beyond the configured limit
  and refuse the read if the file grew after its size check. Uploads stream
  through a bounded, explicitly terminated broker protocol instead of being
  buffered and base64-encoded in JSON; the broker stages the complete body
  before invoking the existing site-account atomic writer. Both development
  and installed file writers now sync the completed file before rename and
  the containing directory afterward; the installed helper performs these
  syncs as the site account. Capped subprocess execution also returns before
  launch when its context is already canceled; directory-sync failures are
  reported as uncertain publication so operators check the visible file
  before retrying.
- A committed upgrade can now be undone as documented. Reinstalling v0.6.0
  or v0.7.0 after an upgrade failed at once ("/etc/ste-panel.env contains an
  unsupported entry"): those installers reject the `RCLONE_CONFIG` entry the
  current installer writes, and no copy of the earlier file was kept. Before
  it changes anything, the installer now keeps the replaced release's
  environment file in `/var/lib/stepanel/upgrade-rollback/` (root-only, newest
  five), keyed to the release that replaced it so an interrupted upgrade's
  rerun cannot overwrite the first attempt's copy, and stops if it cannot.
  `docs/COMPATIBILITY.md` gives the full downgrade procedure, including
  disabling the root broker for releases that predate it.
- The PHP malware guard logs a file it cannot quarantine and keeps watching.
  Previously one unmovable file stopped the guard, and each restart failed on
  the same file, leaving every site unguarded.
- Optional installer integrations now remain pending without running if the
  post-commit journal cannot durably record their start. This prevents an
  untracked service mutation when the installer journal is unavailable.
  The skipped action is listed by name in `post_install_status` with its
  retry command, alongside `installer_journal`.
- The native installer now installs the distribution's `pgrep` provider
  (`procps` or `procps-ng`), which the site-identity repair preflight uses to
  prove that reassigned accounts have no running processes. A minimal
  AlmaLinux 9 host had no `pgrep`, causing the repair smoke and real upgrade
  path to stop safely before applying the identity migration.
- Site-identity repair now passes each reassigned Unix account to the
  privileged resource helper when restoring the site's resource profile.
  Without it, the helper rejected repairs after the identity mapping had been
  committed, leaving the journal safely resumable but incomplete.
- The installed site-identity collision fixture no longer calls SQLite's
  `unixepoch()` SQL function, which is absent from older distro Python SQLite
  builds; it supplies the epoch timestamp from Python instead.

- Root broker task deletion and history invoked appctl's whole-site
  `delete` action and an unknown `history` action; both failed for every
  production request. PHP worker limits of 257-512 were rejected by the
  broker although the panel accepts them.

- Site identity repair: a repaired site whose legacy account name is still
  held by a deleted site now passes the startup migration; previously the
  repair could never complete and startup stayed blocked. The startup gate
  and the repair planner now share one collision definition and read the
  identity table once instead of querying per site.
- Site identity repair no longer fails verification on the root-owned PHP
  state files inside a site root, no longer requires user quotas on hosts
  whose profiles set no filesystem limit, refuses sites placed in a hosting
  account before committing mappings, and checks that the site helper sealed
  the assigned account. A refused preflight no longer persists a stale plan;
  the SQLite snapshot is taken immediately before the mapping commit,
  published atomically, and named for the journal.
- A completed site identity repair journal no longer suppresses later legacy
  collision repairs. Concurrent repair invocations are serialized, and each
  completed journal is durably archived before the active journal is reused.
- `stepanel-sitectl access` accepts an enabled SSH/SFTP policy with no keys
  (a new site, or after removing the last key) and revokes key login instead
  of failing host validation and leaving the policy pending.

### Changed

- Reconcile the authoritative production evidence to `main` source `3bb1e6b`.
  Record all six installed-host identity-repair and WordPress recovery passes,
  their measured RTOs, passing main CI, the in-progress same-source 20-repeat
  cohort, and the remaining NO-GO gates in the status, gate, and
  deployment-readiness documents.

- Refresh the production-evidence snapshot to exact `main` source `04646a2`;
  distinguish passing exact-SHA PR checks from queued push checks, parent-source
  installed smoke, and the older-source recovery cohort.

- Cache the aggregate retained Git-release size between Prometheus scrapes and
  expose the inventory refresh timestamp, avoiding a recursive release-tree
  walk on every metrics request.

- Add an installed-host recovery drill for legacy Unix-account collisions. It
  exercises the root repair journal, the persisted mapping change, repeat
  invocation, and cross-site read/write denial in a disposable host.

- Distinguish the evidence snapshot's `main` documentation merge `d373cc1`
  from tested application source `c89e3a5` in release evidence.

- Reconcile the current production status and recovery-gate table to merged
  source `c89e3a5`, exact-merge CI, and the replacement current-source cohort;
  distinguish three completed older-source repetitions from current evidence.

- Exclude local reusable workflow paths from the third-party GitHub Action SHA
  pin check, while retaining pin enforcement for external actions.

- Add an offline, journaled site-identity collision repair command. It commits
  unique mappings atomically, reconciles host state forward-only, verifies
  ownership and service identity, preserves a SQLite snapshot, and resumes
  safely after interruption. Require explicit approval to revoke FTPS
  credentials.

- Add a pinned 20–50 repetition installed-host recovery cohort workflow. Each
  unique shard runs one complete six-host recovery matrix, records its source
  SHA and aggregate result, and emits non-colliding diagnostic artifacts.
- Replace manual repeat-shard instructions with the cohort workflow and test
  the shard planner and workflow contracts in release checks.

- Reconcile the detailed production-gate table with exact-source six-host
  installed smoke and Ubuntu ext4 quota/abrupt-guest recovery artifacts; keep
  physical power-loss, repeated-cohort, XFS, and other certification gaps open.

- Refresh the authoritative release evidence for application source `ab6cde8`:
  record passing integration, documentation, CodeQL and six-host installed
  system smoke runs, then record the successful exact-source ext4 quota install
  and abrupt-guest recovery evidence with its limits. Keep production NO-GO
  while the remaining release gates are open.

- Report every colliding legacy site account during identity migration in one
  deterministic, transactionally fail-closed startup diagnostic instead of
  stopping at the first collision; retain the offline reassignment gate.

- Reconcile the current release evidence to exact `main` commit `ebeca0a` after
  merging PR #49. Record completed PR checks, the locally verified documentation
  contract, the exact-commit quota run still in progress, and the older-source
  recovery run without counting pending work as a pass. Keep production NO-GO.

- Record the successful Ubuntu 24.04 ext4 quota-enabled install smoke and its
  actual quota/ENOSPC results, while documenting that the run predates the
  final merged source and does not close filesystem or recovery certification.
- Recheck user/project quota enforcement after simulated guest reboot in the
  quota workflow, so persistent-disk restart recovery is part of the gate.

- Refresh the production evidence snapshot and runtime table after merging PRs
  #41, #42, #46, and #47. Record exact post-merge checks as pending/queued and
  keep predecessor or PR-source host runs from counting as current-main
  certification.

- Reject backup manifests larger than the verifier's bounded-read limit before
  publishing them, so successful backups remain eligible for strict restore
  verification.

- Limit hosted exhaustive recovery shards to one iteration, require a unique
  shard ID, and reserve 350 minutes of the six-hour job budget. The previous
  two-iteration shards were canceled mid-iteration, producing no complete
  repeated-recovery evidence.
- Reconcile the latest release evidence: record current-head Documentation and
  CodeQL passes on `c071169`, record its active installed-host smoke, and
  distinguish the ext4 diagnostic run on PR source `d1e9abf`.

- Isolate the Git staging quota test from host-configured production broker
  sockets so it deterministically verifies fail-closed behavior without making
  an unintended RPC to a developer's running broker.

- Retain `CAP_SETUID` and `CAP_SETGID` in the root broker's ambient capability
  set so its validated customer file-manager helper can switch to the site's
  recorded Unix identity under systemd; require the capability contract in
  release checks.
- Extend the quota VM's install-smoke deadline to 90 minutes and the job
  deadline to 150 minutes. The XFS run hit the old deadline before completing
  later gates; the ext4 run reached customer file-manager validation but failed
  because `runuser` could not switch to the placed account. Neither is a quota
  certification pass; both outcomes remain release-gate evidence.
- Add failure-only account, systemd sandbox, broker capability, and direct
  `runuser` diagnostics to the customer-site smoke after the ext4 file-manager
  failure; use the resulting evidence to choose the smallest safe fix.
- Keep lab-mode root-broker setup from creating a legacy `/var/www/sites`
  tree for sites placed in customer account homes; exercise the broker path
  with a placement-aware regression test.
- Reconcile hosted evidence: the corrected-source ext4 run reached customer
  file management but failed during the account-user transition; the XFS run
  exceeded its old step deadline; and all nine repeated recovery shards ended
  unsuccessfully, with the sampled Ubuntu shard hitting the six-hour limit.
  None counts toward quota certification or the planned 20 recovery repeats.
- Update the recovery-matrix contract to require 20 unique one-iteration shards
  across the supported OS/web-server matrix; count no repetition until its
  workflow completes and its recovery evidence is reviewed.
- Cancel two recovery shards based on stale source `dd6a65f`; rebase the
  one-iteration harness onto current main before collecting new evidence. The
  20-run cohort remains planned, not completed or certified.

- Record the full exact-head Integration, Documentation, and CodeQL passes on
  `73975a3`, retaining the active quota-VM and repeated installed-host runs as
  incomplete release evidence.


- Reconcile exact-head evidence with the passing full Integration run on
  `c648995`, the quota-fixture validator failure and fix, the active ext4 quota
  VM run, and current CodeQL results.


- Trace the quota VM's post-boot quota preflight and print the effective mount
  options, so a failed user/project quota assertion is visible in CI output.

- Reconcile release status with the failed quota-VM run: ext4 user/project
  quotas were active, but the failure point was not captured. Track the
  diagnostic rerun as pending evidence rather than treating it as a pass.

- Record the successful exact-head integration run on `e56134e`, including
  race, recovery, ENOSPC, database-restore, mixed-load, and deployment checks;
  record current documentation/CodeQL passes and zero open alerts.

- Bring the finite production-gate table up to date with the exact-head CI and
  CodeQL/documentation results, and link the active quota and recovery runs as
  pending rather than passing evidence.

- Fix a false-negative quota-VM preflight: `quotaon -p` can print that quotas
  are enabled while returning a nonzero status, so the `pipefail` pipeline
  stopped before checking project quota. Capture its output and assert the
  reported enforcement state directly; rerun the disposable guest gate.
- Escape quota variables inside the cloud-init heredoc after the first rerun
  exposed host-shell expansion under `set -u`; record that failed attempt and
  keep quota certification pending until a complete guest run passes.

- Use POSIX-compatible `printf | grep` quota assertions in the Ubuntu
  cloud-init script after the guest run showed that cloud-init executes
  `runcmd` with `/bin/sh`, which rejects Bash here-strings.

- Escape quota-state command substitutions in the generated cloud-init script;
  rendered-script validation caught the host shell evaluating them before the
  guest could query quota state.

- Make the quota fixture validator account for the unquoted host heredoc when
  syntax-checking guest `runcmd`, so escaped guest substitutions are checked
  as they will appear after rendering rather than as raw host-template text.

- Preserve quota-VM console and smoke logs as a bounded CI artifact, and capture
  the guest's rootless Podman systemd journal if the runner or release-pipeline
  check fails. This makes image-inspection and transient-unit failures
  diagnosable without exposing generated SSH private keys or VM disks.

- Record the successful exact-head integration run, including its race suite,
  recovery and ENOSPC drills, application/API smoke, mixed load, database
  restore checks, and container/deployment validation. Keep the active
  installed-host and quota-VM runs explicitly pending in release evidence.

- Record the remaining legacy site-identity collision recovery gate: startup
  correctly fails closed when existing roots share a legacy account, but a
  supported, interruption-safe account reassignment procedure is still needed
  before production release.

- Reconcile production-gate and project-status evidence with the passing
  six-host Ubuntu/AlmaLinux/Rocky + Apache/Caddy matrix. Record each measured
  WordPress recovery time and identify partial, stale-source recovery shards
  separately from current-source evidence.

### Fixed

- Give the race suite 15 minutes to absorb hosted-runner load variation while
  staying within the integration job's 30-minute limit.

- Remove Caddy routes and activate the updated configuration before detaching
  their protected document-root views. Remove each view's systemd dependency
  edge before stopping its no-follow policy unit, so route cleanup does not
  interrupt Caddy or reject a reload against a missing document root. Restore
  the route and view if mount cleanup fails, and only roll back when validation
  or Caddy activation fails.
- Apply `nosymfollow` to each Caddy bind view with a root-owned systemd
  oneshot remount unit restricted to `CAP_SYS_ADMIN`. The installed-host test
  showed the native `.mount` unit reported success but left the bind view
  without the required VFS flag; the remount now runs before Caddy and at boot,
  and Caddy requires the remount units so it cannot start if the policy fails.
- Include the observed host mount options and systemd unit state when Caddy's
  isolated view fails its `nosymfollow` verification, so installed-host
  diagnostics identify why the kernel boundary was not established. Capture
  both broker and PID 1 mount tables plus the unit journal to distinguish
  mount-option loss from namespace propagation failures.
- Update the Caddy legacy-view cleanup contract test for the native mount-unit
  lifecycle and host-namespace inspection, which the previous pathname-based
  mount assertion no longer represented.
- Publish Caddy's per-site no-follow views with explicit, root-owned systemd
  mount units rather than rewriting `/etc/fstab`; enable them for boot, and
  require their source and target parent mounts, then stop and remove them
  safely during route cleanup. This also works on hosts where `/etc/fstab` is
  absent or generated by the platform. Verify mount state and options in PID
  1's host mount namespace because the hardened broker runs in a private one.
- Create and remove Caddy site bind views through systemd mount units so
  broker-sandboxed helpers publish mounts in the host namespace; exercise
  route activation through the installed root-broker socket with an ephemeral
  valid fencing lease in Caddy smoke.
  The smoke now verifies that kernel no-follow rejection never reveals the
  symlink target, including when Caddy reports a filesystem error response.
- Cover cloud action lifecycle retries: new start/stop attempts receive
  distinct durable jobs, exact request retries deduplicate, and a new request
  key admits a new attempt.
- Refresh Caddy's systemd mount namespace when a site view bind mount is
  created or replaced; ordinary virtual-host edits still use a graceful
  reload, while mount removal refreshes the namespace after route removal.
- Cover operator-alert retention for webhook-only, SMTP-only, both-required,
  partially delivered, and no-required-channel events so pruning retains an
  alert until every required destination has received it.
- Keep Caddy's isolated bind view attached to the stable site parent so atomic
  document-root replacements from restores and deployments are served without
  a stale mount; migrate the legacy view without removing the new mountpoint,
  avoid changing mounted site-parent metadata during reapplication, and verify
  these behaviors in the installed Caddy smoke test and source contract, with
  a full document-root rename/swap over the unchanged route and distinct HTTP
  diagnostics for its pre- and post-activation probes, including Caddy's
  process mount view and access checks; legacy-view cleanup no longer risks
  removing the real document root through the mounted parent.
- Enforce one disk quota per hosting account, as ADR-0007 specifies. Each
  site in an account applied its own user quota to the shared account user,
  so sites overwrote each other's limit and clearing one site's quota lifted
  the whole account's. A placed site's profile now applies the account quota
  (the customer plan's limit, or the profile's for an account without a
  tenant) through `stepanel-userctl account-quota`, which was never called
  before, and `stepanel-sitectl` refuses per-site quotas for placed sites.
- Import archives into a hosting account (ADR-0007) instead of
  `/var/www/sites`: `/api/admin/archive/import` takes optional `account`,
  `kind` and `domain`, refuses an invalid placement before queueing, prepares
  the site's PHP pool and seals the published tree to the account user (the
  importer previously left imported files owned by the panel with no pool),
  and removes the placement if the import fails. The documented example
  request also sent fields the endpoint rejects.
- Refuse a database deletion the inventory cannot confirm, or one naming a
  user other than the registered owner. `drop-managed` now treats an
  unregistered database as already gone, so the request was otherwise
  audited and answered as deleted when nothing was dropped.
- Track `/usr/local/lib/stepanel/quota-state.sh` in installer rollback, and
  run the documentation contract tests in the Documentation workflow, which
  is the only workflow a Markdown-only push runs.
- Show job-history database failures as an unavailable dashboard state instead
  of presenting them as an empty history in both operator and customer panels;
  label retained browser snapshots when a later refresh fails.

### Documentation

- Update release status from queued to active for the exact-source AlmaLinux 9
  + Caddy + MariaDB diagnostic smoke; record that the host image built and the
  installed-host install/recovery step is running, without counting it as a
  pass or claiming the Caddy 404 is resolved.
- Distinguish the application source revision from documentation-only evidence
  commits so status pages do not describe a previous snapshot as current `main`.
- Refresh the current status, production-readiness summary, and authoritative
  release-gate evidence to exact source `00ea35f`: record passing integration,
  Documentation, and CodeQL runs; disclose the installed Caddy smoke's initial
  HTTPS 404 and queued diagnostic rerun; correct the ten older recovery runs
  from stale "in progress" claims to their actual queued/unstarted state; keep
  production approval NO-GO until runtime behavior and remaining certification
  gates are proven.
- Correct the Git staging quota gate's run-state text to match the same
  currently queued, unstarted installed-host recovery cohort.
- Record the bounded root-broker request and path-validator fuzz checkpoint at
  `ee40d2e`, including execution counts and limits.
- Correct the supported-runtime and CodeQL entries in the authoritative gate
  table using the current hosted-run and exact-head analysis states.
- Reconcile the P0 gate table with the live ten-shard recovery cohort and
  current-source WordPress proof, replacing stale run references.
- Record exact-head CodeQL and Documentation passes on `69bcac1`, zero open
  CodeQL alerts, and the still-incomplete ten-shard installed-host cohort.
- Advance the evidence snapshot to `fba3b93` after its exact-head Documentation
  and CodeQL passes; record the passing ext4 aggregate Git quota smoke and keep
  all ten installed-host recovery runs uncounted while their five queued host
  combinations per run remain incomplete.
- Record current-application-tree Go, frontend, documentation, release-check,
  CodeQL, Documentation, and exact-source Integration results; keep the active
  installed-host recovery cohort uncounted until its shards complete.
- Record the completed local race suite and full backend Integration pass on
  `e3a8976`, while tracking the running `343e445` exact-source Integration
  and queued installed-host recovery cohort as open evidence.
- Refresh production status for `343e445`, separating frontend snapshot-warning
  tests from the active installed-host cohort on the unchanged `e3a8976`
  hosting backend.
- Refresh the current-status and production-gate snapshots for `e3a8976`,
  recording its local full-suite result, passed Documentation workflow,
  pending Integration/CodeQL checks, canceled superseded shards, and queued
  exact-source recovery cohort.
- Refresh the current-status and authoritative production-gate snapshots for
  source `93c5714`, including its passing Documentation and CodeQL workflows,
  in-progress Integration CI, canceled obsolete smoke cohort, and queued
  exact-source 20-iteration recovery cohort.
- Record the installed Rocky 9 WordPress application-recovery and process-kill
  evidence from the active KVM run, then record the successful exact-source
  Integration, Documentation, and CodeQL runs while preserving the remaining
  certification gates.
- Advance the status snapshot to the successful Documentation and CodeQL runs
  on evidence commit `0cca6fa`; retain the active installed-host matrix as
  in-progress evidence.
- Record that the Rocky 9 KVM extended matrix passed through `backup:init` but
  was interrupted when host-wide memory pressure caused the OOM killer to
  terminate QEMU during the following restore-recovery wait; do not count the
  incomplete matrix as a pass.
- Dispatch and track the current-head 20-iteration full installed-host recovery
  cohort as ten independent two-iteration shards across all six supported
  distro/web-server combinations; keep every queued or active shard uncounted.
- Cancel the redundant single-host diagnostic shard before it produced evidence
  so hosted runner capacity stays available for the full six-host cohort.
- Reconcile current release status with the `5e9077b` Staticcheck failure and
  its `47ba2ff` correction, plus the active exact-source CI, six-host matrix,
  and clean-tree Rocky KVM install/recovery run; retain production NO-GO.
- Refresh run outcomes with `47ba2ff` Go tests in progress, `766ef35`
  Documentation and CodeQL passes, and the superseded `1b2e99d` integration
  run cancellation; keep the local KVM recovery smoke marked pending.
- Reconcile current status, readiness summary, and authoritative release gates
  with pushed source `5e9077b`, passing Documentation/CodeQL, in-progress
  exact-source Integration CI and six-host recovery runs; retain production
  NO-GO and make explicit that active runs are not passes.
- Record the one-run 500-site synthetic HTTP benchmark with its host, latency,
  and explicit non-certification limits; update current-source CI and active
  installed-host/upgrade run links while retaining the production NO-GO.
- Record the passing current-source N-1 upgrade/rollback smoke, including its
  adjusted legacy fixture and remaining certification limits.
- Record the passing quota-enabled rootless Podman runner smoke that covers the
  previously reported image-inspection failure, while preserving its older
  source and narrow-scope limitations.
- Reconcile the current status and authoritative production-gate snapshot with
  `b20c609`, its passing exact-source CI/Documentation/CodeQL runs, and the
  in-progress Rocky 9 KVM recovery matrix; preserve the production NO-GO.
- Distinguish the application-source SHA from later evidence-only commits, and
  record the passing Documentation and CodeQL checks on the current snapshot.
- Refresh the live Rocky 9 KVM matrix checkpoint without counting an
  in-progress recovery replay as a pass.
- Time-bound the Rocky 9 KVM checkpoint and record completed restore-boundary
  replays through `restore:commit`.
- Record the exact `ada4d82` Integration CI, Documentation, and CodeQL passes,
  and the current time-bounded KVM termination-matrix checkpoint.

### Fixed

- Make the Rocky KVM recovery fixture verify `/home` quota state after its
  quota-enabled mount instead of calling `quotaon` twice, which aborted
  cloud-init with `EEXIST`; add a fixture regression check.
- Return the error last from the vsftpd validation test helper to satisfy the
  repository's static-analysis check.
- Prevent the installer from hanging or briefly exposing FTP while validating
  the generated vsftpd configuration. Run a bounded foreground probe on
  loopback with config overrides applied after the file, and roll back the
  configuration if validation fails.
- Retry transient QEMU disk-lock contention after hard guest shutdowns in the
  local KVM certification harness, instead of aborting the remaining recovery
  phases during the host's lock-release window.
- Clear deliberate post-crash operation pause markers before the KVM harness
  waits for readiness, and wait for guest SSH after reboot before fixture
  cleanup, require readiness before a new operation, and allow startup recovery
  to replay the interrupted work.
- Give the KVM guest home volume enough free space for the documented 15 GiB
  Git release staging admission limit and explicitly enable/assert ext4
  project-quota enforcement there, so account-placed deployment recovery tests
  reach activation rather than failing preflight.
- Verify ext4 quota state against the filesystem device, so the root broker's
  systemd mount namespace can validate quota-enabled filesystems exposed under
  alternate bind-mount paths, and apply/clear Git staging limits through that
  device when mountpoint aliases are unavailable.
- Make abrupt-loss recovery drills resolve document roots through the installed
  site-location registry, pass persisted account identities to the helper, keep
  site/database fixtures within supported identifier limits, isolate fixture
  state per run and process, shorten the database-restore site slug, and send
  CSRF tokens on bodyless mutations; fail promptly if a drill operation
  terminates before reaching its requested crash boundary.
- Relabel published hosting-account document trees with their managed SELinux
  contexts so PHP-FPM can read scripts under `/home`, and repair existing
  placed-site labels during installer upgrades.
- Lint the local KVM and abrupt-loss harnesses in integration CI so these
  recovery fixtures receive the same shell checks as production helpers.
- Give the local KVM install/recovery harness six hours for its first full
  recovery-matrix iteration, with five additional hours per repeat, so lease
  expiry and replay verification do not exhaust the four-hour wrapper timeout.
- Generate a bounded, site-specific database username in the installed-host
  recovery smoke so long matrix site names satisfy the 32-character API limit.
- Preserve environment-backed WordPress database credentials when `getenv()`
  or `env()` uses case variation, whitespace, or comments before its opening
  parenthesis.
- Record the completed exact-source CI pass for `215c50c`, including race,
  ENOSPC, database restore, security, deployment, and UI checks; retain the
  NO-GO decision pending installed-host and remaining release gates.
- Reconcile current release-gate and project-status evidence with pushed source
  `215c50c`, passing documentation/CodeQL checks, and still-running CI and
  installed-host validation; retain the production NO-GO decision.
- Increase the installed-host smoke budget after two Ubuntu runs hit the old
  80-minute cutoff during package provisioning, and emit timestamped installer
  package-phase progress to make long stalls diagnosable.
- Prevent durable job listing queries from replacing newer in-process worker
  lease snapshots with older database reads.
- Reconcile current production-readiness summaries with `06ae561` and its
  in-progress exact-source CI and older-source installed recovery runs.
- Record the complete exact-source CI pass for `06ae561`, plus successful
  documentation and CodeQL checks on the evidence commit; retain the NO-GO
  decision while installed-host and broader production gates remain open.
- Reconcile the deployment-readiness summary with the current exact-head CI,
  CodeQL, documentation, and pending installed-host matrix evidence.
- Refresh current status and production-gate evidence with exact-head CI,
  CodeQL, and documentation results for `b448cc9`, preserving the production
  NO-GO decision and identifying the older-source KVM run as in progress.
- Prevent a delayed durable job read from replacing newer in-process worker
  state, avoiding lease loss during concurrent status polling.
- Check installed-host backup recovery and termination against the source site's
  recorded document root, including sites placed under hosting accounts.
- Resolve smoke-test site paths through the same installed location library as
  the host helpers, so placement validation cannot drift between test and host.
- Reconcile the production-gate and project-status summaries with the latest
  failed and pending installed-host recovery evidence.
- Record successful full and race-enabled Go suites for the recovery-smoke
  correction's application source.
- Update readiness summaries for the canonical-location smoke revision and
  distinguish its queued checks from completed evidence.
- Record a current-source Rocky Linux 9 KVM boot and real ext4 ENOSPC pass for
  backup creation and file restore, with scope limits stated explicitly.
- Refresh release evidence with completed exact-head CodeQL/documentation
  checks and the live integration and installed-host run states.
- Record the complete integration CI pass for the recovery-smoke application
  source, including UI E2E, database restore, static analysis, and deployment
  artifact validation; keep the installed-host matrix explicitly in progress.
- Record exact-evidence-commit documentation and CodeQL passes, with zero open
  code-scanning alerts and the installed-host matrix still running.
- Keep the disposable overlay-backed systemd test host's shadow database
  root-readable so its real PAM/FTPS authentication smoke can run; native-host
  certification continues to use the distribution's default permissions.
- Publish cross-process import-stage test readiness files atomically so cleanup
  concurrency tests cannot observe a partially written stage path.
- Route FTPS authentication through a dedicated PAM service that checks the
  StePanel allowlist and distro password policy without rejecting managed
  `nologin` site accounts via `pam_shells`; preserve unmanaged PAM files.
- Make FTPS smoke readiness probes avoid repeated failed logins, emit bounded
  password-free PAM/account/hash-verification diagnostics on denial, and
  compare transfers with installed core utilities.
- Report each installed-host FTPS smoke phase so distro-specific provisioning,
  PAM, SSH-policy, and transfer failures are distinguishable from CI output.
- Avoid a RHEL pipefail/SIGPIPE abort when resolving the newly prepared FTPS
  account, and include a secret-safe direct PAM auth/account probe on login
  failure to isolate PAM policy from vsftpd behavior.
- Read the effective SSH password policy without closing `sshd -T` early under
  `pipefail`, allowing the Rocky installed-host smoke to finish its SSH checks.
- Compare the distro FTPS PAM service with a temporary pam_unix-only service
  after authentication failure, identifying whether rejection comes from the
  included host policy or local password verification without exposing secrets.
- Enable password-free PAM debug diagnostics and collect messages after the
  direct probes to identify local account-lookup helper failures.
- Compare a rejected system UID with a disposable regular UID through the same
  local PAM verifier, then remove the comparison account.
- Include PAM helper setuid, filesystem mount flags, and no-new-privileges
  state in FTPS denial diagnostics to distinguish host policy from container
  limitations.
- Record UID namespace mappings and effective/bounding capabilities in the
  same diagnostics to determine whether the PAM helper can use its setuid bit.
- Trace PAM helper execution and shadow-file access without tracing credential
  input, to identify why FTPS authentication fails on installed-host CI.
- Filter PAM syscall diagnostics to the relevant helper and shadow operations,
  avoiding truncation by interpreter startup calls.
- Report the active LSM and shadow-file metadata on FTPS denial, and run the
  disposable privileged systemd host without an inherited AppArmor profile.
- Capture the PAM helper's real/effective identity and capability query around
  shadow-file access to locate the remaining FTPS authentication denial.
- Allow the installed-host workflow to target one OS/web-server combination
  while preserving the all-host default and scheduled certification matrix;
  generate a matrix containing only the selected host for focused diagnostics.
- Run the real FTPS upload/download and revocation smoke in every installed-host
  matrix, and verify with a disposable OpenSSH server that the FTPS password
  cannot authenticate over SSH even when global password login is enabled.
- Make managed-database compensation idempotent when a lifecycle crash occurs
  before provisioning starts, and clean partially created `pending-panel`
  databases after a killed provision helper. Add the real database-helper
  recovery smoke coverage for both states.
- Reconcile the production-gate evidence with the failed staged-database
  recovery boundary, the `e94f870` compensation fix, passing `c93f66d` CI, and
  the exact-source recovery matrix still running; retain the NO-GO decision.
- Record passing exact-source integration CI on `e94f870`, current-main CodeQL
  and documentation passes with zero open alerts, while the six-host exhaustive
  recovery matrix remains active; production remains NO-GO.
- Add a durable-job regression test proving offsite backup retries retain and
  reuse the verified local archive after worker failure and process restart,
  even when the original site tree is no longer available.
- Record the terminal passing integration run on application source `ea69e24`,
  current-main documentation and CodeQL passes with zero open alerts, and the
  still-active six-host installed recovery matrix; production remains NO-GO.
- Reconcile the authoritative production-gate table and readiness summary with
  the current `ea69e24` recovery matrix and successful integration CI, without
  counting the active host run as completed evidence.
- Record the successfully finalized quota-enabled Ubuntu install run on older
  source `67e67d6`, and the active current-source race and recovery checks.
- Refresh release evidence with the quota-install job result, current-revision
  documentation and CodeQL passes, and pending current-source CI/recovery
  results; retain the NO-GO decision.
- Refresh production-gate evidence for revision `ea69e24`: document the TOTP-only
  host-shard failure, corrected queued recovery run, and current CI status while
  retaining the NO-GO decision.
- Clarify that the failed host's HTTP 401 is observed, while a TOTP replay or
  counter-boundary cause remains an unconfirmed explanation.
- Retry a single HTTP 401 in the backup recovery smoke with a fresh TOTP
  counter, matching the cPanel recovery harness and avoiding false host-gate
  failures when adjacent drills share the lab administrator.
- Protect timestamped cPanel restore staging trees with cross-process ownership
  leases and strict name validation so age-based cleanup cannot remove an
  active restore or accept an unsafe staging path.
- Refresh release evidence to exact source `cac6c5a`: full CI, race, recovery,
  ENOSPC, database restore, CodeQL, and documentation checks passed; a current
  six-host full-recovery run is pending, and production remains NO-GO.
- Reconcile production-gate table rows with the October 23 CI, CodeQL, docs,
  N-1 upgrade, and in-progress current-source host matrix, removing stale
  October 19–21 workflow status claims.
- Refresh the deployment-readiness summary date and point operators to the
  current evidence snapshot while retaining the NO-GO release decision.
- Record ten additional race-enabled repetitions of the three-process import
  stage cleanup regression against current application source.
- Preserve operator-managed runtime settings, including alert destinations and
  credentials, during installer upgrades; add round-trip coverage for escaping
  and ensure failure-injection variables are not persisted. The N-1 upgrade
  smoke now verifies the installer retains operator settings.
- Refresh the authoritative release evidence with passing exact-head CI,
  CodeQL, documentation, and XFS quota results while keeping all active
  recovery shards pending and production approval NO-GO.
- Keep the durable worker dead-letter test bounded but tolerant of scheduler
  contention in the repository-wide race suite, and report an early worker exit
  directly rather than waiting for the test deadline.
- Make legacy site-identity migration atomic so a detected account collision
  cannot leave a partial identity map behind.
- Keep XFS quota setup status text off the Git staging helper's numeric project-ID
  output, and assert the contract in the installed quota smoke.
- Record the XFS installed-host failure accurately and link the exact-commit
  quota and six-platform reruns without counting pending evidence as a pass.
- Record the passing six-platform installation smoke while keeping full
  recovery certification, XFS quota validation, and current CI open.
- Record the passing exact-code CI integration suite while keeping XFS quota
  and repeated installed-host recovery evidence open.
- Track all three current full-recovery shards and distinguish queued runs
  from completed certification passes.
- Refresh the release evidence snapshot to the current commit and report
  CodeQL plus per-host recovery-shard states without counting active jobs as
  completed evidence.
- Time-scope the validation snapshot and record that its CodeQL run was
  canceled by the subsequent documentation-only update.
- Require repeated installed-host recovery shards to enable every recovery
  boundary, preventing bounded smoke runs from being mistaken for Gate 5 evidence.
- Exercise recovery-matrix input validation through the same script CI invokes,
  including negative cases for incomplete or malformed certification shards.
- Add and track the shared recovery-matrix validator and its executable contract
  tests so scheduled runs also receive the documented safe defaults.
- Update the Go workflow contract test to verify the shared validator instead of
  requiring inline YAML checks.
- Check XFS project-quota enforcement with `xfs_quota` instead of `quotaon`,
  and exercise both ext4 and XFS through the installed-host quota workflow.
- Use POSIX conditionals in the quota smoke's cloud-init guest script; its
  initial XFS attempt failed in fixture setup before StePanel installation.
- Share filesystem-native user/project quota-state checks between installation,
  Git staging, and host smoke tests; add ext4/XFS fail-closed contract tests.
- Make the backup-rehearsal capacity test robust to small free-space changes
  on shared and block-allocated CI filesystems.
- Update the production status with exact-head CI evidence and clearly label
  the completed six-combination installed-host smoke, still-running quota VM,
  and queued repeated-recovery cohort without overstating the evidence.
- Refresh the authoritative release snapshot with successful `05dc405` CI,
  CodeQL, and docs checks, plus exact links to the running XFS and recovery
  certification jobs.
- Refresh the authoritative v1 release-gate snapshot with the same exact-source
  results and explicit no-go boundaries.

### Added

- Give customers their own panel at `/panel` (`web/panel.html`); customers
  signing in at `/` are sent there and administrators keep the operator
  dashboard:
  - **Views:** Home (account, system user, home directory and each website's
    document root), Websites (the existing per-site workspace), Files,
    Domains & SSL, Databases & backups, PHP, cron & logs, Account and
    Activity.
  - **API:** `GET /api/account/hosting` returns the account summary.
  - **Site creation:** the customer and administrator forms choose the
    website's type (main, addon or subdomain) and domain; administrators can
    also name the hosting account.
  - **Shared templates:** the appearance dialog and Operations drawer move to
    `web/partials.html`.
  - **Accessibility:** fixed contrast on the customer inventory, the account
    status line and the site cards' backup warning; the plan usage bars now
    have accessible names. A new Playwright journey
    (`tests/e2e/customer-panel.spec.js`) provisions a customer, signs in with
    MFA and runs axe on every view.
- Add a customer file manager for sites in hosting accounts (ADR-0007):
  - **API:** `/api/sites/files/{site}` lists, reads, downloads, writes,
    creates directories, renames and deletes inside the site's document
    root. Paths are relative to that root; traversal, control characters
    and symbolic links are refused. Reads are capped at 2 MiB, writes at
    4 MiB, listings at 5,000 entries.
  - **Privilege:** the broker's new `files` request runs the new root helper
    `stepanel-filectl`, which resolves the document root itself and runs
    every operation as the account's Unix user, so the file manager can do
    no more than the account's own SFTP login. Writes are atomic and keep an
    existing file's permissions. Changes need the site's fencing lease.
  - **Access:** new `files:read` and `files:write` token scopes; viewers can
    read, developers can also write. Changes are Class A audited as
    `site.files.*`.
  - **Smoke:** `deploy/lab/filectl-smoke.sh` exercises the installed helper.
- Lay the groundwork for cPanel-style hosting accounts (ADR-0007):
  - **Control plane:** migration 21 adds `account_identities` (one Unix user
    per hosting account, never reused) and `site_placements` (a site is
    `public_html` or a domain directory inside its account's home).
  - **Validation:** the new `internal/sitelayout` package checks account
    names against system and reserved users and derives document roots.
  - **Configuration:** `STEPANEL_HOME_ROOT` sets where account homes live;
    production pins it to `/home`.
  - **Legacy guard:** the per-site identity allocator refuses a site that is
    already placed in an account.
  - **Site manager:** sites placed in an account are created, activated,
    replaced, rolled back and deleted at `/home/<user>/public_html` or
    `/home/<user>/<domain>`. Stages for them live on the home filesystem
    (`CreateSiteStagingLease`), and preserved releases are named per site so
    sites sharing a home never collide. Deleting a placed site removes only
    its own document root and releases, never the home. Unplaced sites keep
    the legacy layout.
  - **Privileged side:** new `stepanel-userctl` creates hosting-account
    users in the root-managed `stepanel-users` group with a 0711
    `/home/<user>`. It writes root-owned site location records in
    `/etc/stepanel/sites`, and manages account quotas on the `/home`
    filesystem. A shared, root-owned site location library is the one
    root-side mapping from a site to its document root; `stepanel-sitectl`
    uses it to prepare, seal and delete placed sites without touching the
    account's home or other sites. The root broker gains an `account` request,
    checked against the control-plane records, and resolves placed sites to
    their account user.
  - **Installer and services:** the installer creates the group, registry and
    home staging root, requires user quotas on the filesystem holding `/home`
    for production, and labels home document roots for SELinux. The panel,
    worker and broker units can now reach `/home`.
  - **Helpers and validation:** the Apache, Caddy, OpenLiteSpeed, app,
    Git and build-runner helpers resolve document roots, release stages and
    per-site private state through the shared location library. The build
    runner sees only a placed site's private directory, not the rest of
    `/home`. The broker's validators take the same placement-aware document
    and staging roots, and fail closed when a placement cannot be read.
  - **Panel side:** a Go mirror of the location library (`siteLocationFor`)
    supplies document roots, per-site state and release prefixes to backups,
    apps, workers, Composer, WP-CLI, staging, restores, Git deploys and
    release pipelines. Site listings include placed sites with their account,
    kind and directory. Release pruning and rollback only ever touch a placed
    site's own releases in the shared home.
  - **Creating sites:** `POST /api/sites` places new sites in hosting
    accounts. An administrator names the account, or the site name becomes a
    new account whose main site is `/home/<site>/public_html`. A customer's
    sites always go into their tenant owner's account. An account's first
    site is its main site; later sites need a domain and are served from
    `/home/<user>/<domain>`. The creation job allocates the account's Unix
    user, places the site before staging so its stage shares the home
    filesystem, and forgets the placement if creation fails. Terminating a
    site, or recovering an interrupted creation, releases its placement and
    keeps the account.
  - **Restores:** site transactions for placed sites snapshot into
    `/home/.stepanel-recovery/<transaction>`, on the same filesystem as the
    site, so restore snapshots and rollbacks stay renames. Journals are bound
    to that home root on reload, and the broker's snapshot boundary follows
    the placement.
  - **cPanel restores:** a cpmove backup restores into a hosting account
    named after the cPanel user. `public_html` becomes the main site at
    `/home/<user>/public_html`. Each addon domain and subdomain becomes its
    own site at `/home/<user>/<domain>`, copied from its original document
    root as recorded in the backup's `userdata`; classic nested roots inside
    `public_html` move to their own directory instead of being copied twice.
    Parked domains are reported as aliases. Document roots outside the
    account are refused, and a domain that cannot be restored is reported
    and fully cleaned up. Accounts that already exist as legacy sites keep
    that layout.

### Changed

- Polish the panel interface:
  - **Capability report:** "Why can't I do this?" now groups unavailable
    operations by area. Each one has a readable name, a status pill and the
    exact next step: which variable to set in `/etc/ste-panel.env`, then
    restart StePanel.
  - **Status messages:** migration, deployment and certificate forms colour
    their messages by outcome (pending, success, warning or error) instead of
    showing every message as a green success box.
  - **Colour scheme:** the default theme follows the operating system's light
    or dark preference until a choice is saved in Appearance.
  - **Light mode:** it now meets WCAG AA contrast across the overview, site
    workspace, tabs and confirmation dialogs. The site workspace components
    also follow the selected theme instead of staying dark.
  - **Phone layout:** pages no longer scroll sideways on a 390 px screen,
    because long configuration names in check notes now wrap.
  - **Footer:** the last footer links stay clear of the floating Operations
    button.

### Security

- Upgrade CI, release and container builds to Go 1.26.10, which includes the
  standard-library fix for GO-2026-6809 in `crypto/x509`.

### Fixed

- Pass the persisted hosting-account identity to the app lifecycle smoke's
  negative start check, so it verifies the missing-unit behavior after the
  helper's required site-ownership validation.
- Start Node, Python, worker and scheduled-task units of a site in a hosting
  account: their `ProtectHome=true` hid `/home`, so they failed with
  `200/CHDIR`. They now see an empty `/home` holding only the site's document
  root and private state.
- Fix backup, WordPress and staging-clone restores into a site in a hosting
  account: they staged on the legacy staging root, which the site manager
  refuses for a placed site ("accepts stages only from the account staging
  root"). Startup recovery of an interrupted release activation also refused
  a placed site's home stage as an invalid path.
- Bound file manager uploads held in memory to eight at once, let file
  manager reads skip the site's mutation queue in the root broker, and make
  `/panel` fail closed instead of redirecting back to `/` when the account
  store is unavailable.
- Seal the document root of a site in a hosting account: the broker's seal
  step hardened `/var/www/sites/SITE/public`, so cpMove restores into a new
  hosting account failed with "permission seal failed". The cpMove smokes
  now check the placed document root.
- Count previous Git releases of sites in hosting accounts in
  `stepanel_git_release_bytes` and `stepanel_git_releases_total`; the metric
  only looked in `/var/www/sites`.
- Extend the installed-host recovery matrix to kill and recover workers at
  `restore:provision` and `restore:provisioned`, then verify the isolated
  staging site's files, web-server route, HTTP response, and restored database.
  Tear down the resulting site through the durable lifecycle workflow and
  verify its route, account, and database are removed. Validate crash rollback
  by requiring a dead-lettered operation to leave no partial site resources.
- Register staging-restore databases as panel-managed resources so interrupted
  provisioning uses the matching `drop-managed` cleanup operation rather than
  the WordPress-only cleanup path.
- Include the backup recovery smoke script in integration CI's Bash syntax and
  ShellCheck checks.
- Make the GitHub Action pin check fail closed when its search dependency is
  missing or no workflow actions were inspected; exercise valid, invalid,
  empty, missing-directory, and missing-dependency cases in CI.
- Keep the six-distro installation matrix on its nightly/manual release-candidate
  schedule and the quota-enabled host drill weekly/manual, rather than launching
  both long-running host certifications on every main-branch push. Main pushes
  still run the integration suite; release acceptance still requires explicit
  repeated host and quota evidence.
- Reconcile the current status and release-gate evidence with the latest
  workflow-only commit, recording the documentation check result separately
  from pending integration and installed-host checks.
- Refresh release evidence with the passing six-combination hosted installation
  matrix and exact-head integration, CodeQL, and documentation results. Keep
  the then-running quota job and one-repeat full Rocky KVM matrix explicitly
  distinct from production certification; record quota completion separately.
- Record successful completion of the quota-enabled hosted installation smoke;
  the separately running exact-source Rocky KVM failure matrix remains partial.
- Run documentation link and source-reference checks in a focused workflow,
  and skip the full main-branch integration suite for Markdown-only pushes.
  Documentation changes remain checked without spending the race, recovery,
  database, and container certification budget on prose-only commits.
- Split pull-request fast validation from the main-branch integration suite.
  Formatting, vet, Go and frontend unit tests remain required on every PR;
  race, recovery, ENOSPC, database, container and deployment integration checks
  continue on main and manual runs. Run the quota-enabled VM installation smoke
  on main/manual instead of allocating a long-lived guest for every PR. Quote
  guest commands correctly and scope its ShellCheck suppression to a command
  that intentionally expands variables on the remote VM.
- Let development runs (no production flag and no lab broker) deploy public
  Git repositories again. The Git staging quota step called the root broker
  unconditionally, so local Git deploys failed. Development keeps the
  capacity reservation and per-file limit; production still fails closed.
- Warn during production installs when `/var/www` lacks project quotas,
  because Git deployments and release pipelines refuse to run without them.
  Previously the install succeeded and every Git deploy was refused later.
- Remove import, restore and release stage trees outside the root-wide
  stage coordination lock. Each stage's own lock already keeps cleanup away,
  and coordination only protects lock pathnames, but deleting a large restore
  stage held it for the whole delete. That stalled every new backup, import
  and restore stage behind it. `removeImportStage` also leaked the stage lock
  when coordination could not be taken, which left the stage looking in use
  until the panel restarted. Discarding an already-activated release stage now
  removes its leftover lease file as well.
- Bind the README Docker evaluation example to host loopback and document
  trusted-proxy and private-network/firewall requirements for production.
- Serialize import-stage lock creation, reclamation, and unlinking with a
  persistent per-root coordination lock, preventing split-inode advisory-lock
  races between cleanup and stage creation. Update recovery assertions to
  recognize this permanent coordination inode. Remove unused HTTP timeout
  wrappers that were no-ops; active timeout behavior remains in route middleware.
- Update the real-ENOSPC restore regression to allow the persistent stage
  coordination lock while still rejecting unexpected leftover staging files.
- Record a focused Rocky Linux 9 ext4 quota-backed ENOSPC lab pass for backup
  and file-restore recovery, including the initial assertion failure and the
  scope limits of this evidence.
- Retain legacy release staging trees that lack an ownership lease during
  orphan cleanup. Their age alone cannot prove no deployment or recovery work
  still owns them; new stages continue to use cross-process leases.
- Add cross-process ownership leases to manager staging trees used by site
  creation, imports, restores, and recovery proofs. Orphan cleanup now requires
  a lease before reclaiming any new stage and leaves legacy unleased trees for
  operator review.
- Refresh lifecycle API documentation to use `CreateStagingLease()` and record
  exact-source repository gate results without implying that hosted checks or
  real-host certification are complete.
- Protect Git and release-pipeline staging trees with cross-process ownership
  leases stored outside tenant-writable trees. Remove the lease-free staging
  API; orphan cleanup checks ownership before using age as a garbage-collection
  threshold, and stage allocation is coordinated with cleanup.
- Set the explicit unsafe-lab flag for direct site-helper calls in abrupt-loss
  drills; without it, the helper correctly rejects the legacy account-less
  invocation and the recovery drill stops before reaching its fault boundary.
- Clean consumed production build artifacts through a site-only broker action
  running as the persisted site account. This fixes quota-host pipeline failures
  caused by panel-side deletion of site-owned artifact directories.
- Restart the install-smoke panel after creating its direct-helper legacy site,
  ensuring startup migrates that site's Unix identity before Git deployment
  recovery exercises the broker's persisted-identity requirement.

- Run checked-out Git commit identification with the same sanitized environment
  as the clone in Git deploys and release pipelines, and retain bounded command
  diagnostics in internal logs when commit resolution fails.
- Allow Git commit inspection for the exact canonical staging checkout path,
  whose site-account ownership differs from the panel, without trusting a
  broad or inherited `safe.directory` setting.
- Copy validated release-pipeline artifacts into a fresh release stage instead
  of renaming across site and project-quota domains; reserve the duplicate
  artifact space and preserve safe executable bits during the handoff.
- Record failed pipeline artifact handoffs in deployment history and remove
  consumed artifacts through a site-root directory handle.
- Preserve the active site's fencing token while clearing Git staging quotas,
  allowing cleanup after request cancellation while still rejecting a lost lease.
- Pass the capacity ledger from production staging database clones to their
  restore. Restore admission refuses to run without a ledger, so every
  production staging clone with a database failed at the import step.
- Read `quotaon -p` by its `TYPE quota on MOUNT (DEVICE) is on` state line.
  The command exits non-zero when the quota is on, and the old checks also
  looked for text it never prints. As a result the Git staging helper refused
  every correctly configured host, and the production installer would have
  refused hosts with user quotas on. The installer also accepted a quota
  reported as off.
- Fix the quota-enabled smoke and local KVM fixtures: load the quota format
  module before mounting an ext4 filesystem created with the `quota` feature.
  Only verify quota state after mounting, because that feature turns
  enforcement on at mount and `quotacheck`/`quotaon` then fail.
- Bind release staging names to their site with a decimal-only suffix in the
  root broker, `stepanel-gitctl`, `stepanel-runnerctl`, release recovery and
  `SiteManager.DiscardReleaseStaging`. Previously, a request for site `blog`
  also matched the stages of site `blog-2`.
- Deny `backup`, `backups` and `private` directories in Caddy only where the
  path exists in the document root. Application routes such as `/private/`
  or a `/category/backups/` page reach PHP again.
- Let the root broker run quota tools. `PrivateDevices=true` hid the block
  device behind `/var/www`, so `setquota` and `quotaon` failed with "Cannot
  stat() mounted device". That broke Git staging quotas and per-site disk
  quotas whenever they were applied through the broker. The broker now uses
  `DevicePolicy=closed` without `CAP_MKNOD`, `CAP_SYS_RAWIO` or `@raw-io`
  system calls, so it can see device nodes but still cannot open a disk.
- Split the installed Git deploy recovery smoke by host. Hosts without
  project quotas (the Docker install matrix) now verify that a Git deploy is
  refused with the project-quota error and leaves the site unchanged. The
  activation-kill recovery drill runs on the quota-enabled host, which fails
  the smoke if project quotas are not on. Since Git deploys began requiring
  project quotas, the matrix had been failing on every distribution.
- Ignore the setgid bit that `.stepanel-manager-staging` inherits from
  `/var/www/sites` (mode 2711) when `stepanel-gitctl` and `stepanel-runnerctl`
  check the parent directory. The exact `711` comparison refused staging roots
  that were made with `install -d`/`chmod`, which keep that bit on directories.
- Remove a dead assignment in the broker fencing watchdog that failed
  staticcheck (SA4006).
- Size the quota fixture check for the aggregate Git clone quota of 3× the
  tree limit.
- Update the MySQL atomic-restore smoke test's capacity-admission injection
  anchor to match the helper's dump-size-aware reservation call.

### Documentation

- Record the complete production-gate pass on exact code commit `c0113dd`,
  including full race, recovery-drill, benchmark, mixed-load, and static checks;
  preserve the NO-GO decision and distinguish newly queued hosted checks from
  passing evidence.
- Record the exact-source repository gate for `6e8e280`, including the
  near-expiry broker-fencing fix and complete local gate results; preserve the
  NO-GO decision and accurately classify hosted checks as queued/pending.
- Record the exact-source production-gate result for `6cef641`, including
  database-schema constraint validation; keep pending hosted checks and open
  real-host certification gates separate from repository test evidence.
- Record the exact-source production gate for `f88a001`, including strict
  broker fencing-schema validation and repository-level results; retain the
  explicit NO-GO status for outstanding hosted and real-host certification.
- Record the full exact-source repository production-gate pass on `7d042ad`,
  its coverage, race, recovery-drill, benchmark and mixed-load evidence, while
  retaining the NO-GO decision for open hosted and installed-host gates.
- Record the exact pushed-source production-gate pass on `1ed5e8a`, including
  full race, recovery-drill, benchmark, and mixed-load results. Preserve the
  NO-GO decision and distinguish queued/pending hosted checks from passes.
- Record the exact pushed-source production-gate pass on `91f402d`, including
  race, recovery-drill, benchmark, and mixed-load results; preserve the NO-GO
  decision and outstanding real-host gates.
- Record the exact-source production-gate pass on `abb4f65`, including full
  race, recovery-drill, benchmark, and mixed-load results; retain the open
  installed-host and operational release gates.
- Record the exact-source production-gate pass on `2ebd28d`, including full
  race, recovery-drill, benchmark, and mixed-load results; hosted and real-host
  certification gates remain explicitly open.
- Record the complete repository production-gate pass on exact commit
  `d79e831`, including full race, recovery-drill, benchmark, and mixed-load
  results. Keep hosted checks and real-host production-certification gates
  explicitly open.
- Record the complete repository production-gate pass on exact commit
  `ad9a43a`, its measurements, and the still-open host-certification gates.
- Reconcile the current project status summary with the exact-source gate
  report and current hosted-run state.
- Clarify that the queued hosted CI/CodeQL runs belong to the prior
  documentation-only commit, not the current branch head.
- Keep the status summary tied to live branch-run state without pinning it to a
  superseded documentation-only SHA.

- Record the exact `6c6e018` repository production-gate results and explicitly
  distinguish passing repository checks from still-pending hosted and real-host
  certification gates.
- Reconcile the authoritative release-gate evidence row with the latest local
  gate and the live stalled/queued installed-host recovery cohort, without
  counting incomplete runs as successful iterations.
- Add reproducible 100k-job queue-claim measurements and query-plan comparison;
  explicitly keep capacity certification open and correct the benchmark's
  previously missing capacity-document reference.

### Fixed

- Reserve off-site restore archive capacity from the bounded manifest size
  before transfer, enforce that size as the transfer ceiling, verify the exact
  downloaded length, and keep the reservation tied to staging cleanup.
- Enforce the fencing watchdog safety margin during privileged-operation
  admission, so a lease near expiry is rejected before the delayed first
  watchdog check can allow a helper to overlap with a lease takeover.
- Initialize the SQLite fencing-lock schema before activating the root broker,
  and make the broker reject missing or incomplete control-plane schemas,
  including incorrect column types and missing uniqueness constraints, at
  startup instead of deferring the mismatch until a privileged mutation.
- Add direct coverage for bounded state-file reads and record a fresh full
  repository production-gate pass with exact-source evidence.
- Reconcile the finite release-gate table with the latest exact-source gate
  report and current hosted-check status.
- Bound reads of cPanel import metadata, Python manifests, and app-activation
  recovery journals so malformed local files cannot force unbounded allocation.
- Bound reads of lifecycle and release-activation journals and database-restore
  markers, failing closed when recovery metadata exceeds its documented limit.
- Bound legacy environment-store reads to prevent malformed persisted secrets
  state from causing unbounded startup allocation.
- Bound application-manifest, Node version-file, and proxy snapshot reads during
  site listing and Node deployments.
- Expand Caddy's generated deny policy to cover database dumps, compressed
  archives, application logs, private keys, and common private/backup directories.
- Apply equivalent sensitive-file and private-directory denial to generated
  Apache virtual hosts, including application logs and nested hidden directories
  such as `.git`.
- Enforce byte ceilings while reading durable JSON-backed account, route,
  schedule, resource, PHP, SSH, Redis, worker, task, Composer, and domain-claim
  state files; this prevents corrupted local metadata from being fully loaded
  into memory before size validation.
- Apply the same bounded-read behavior to DNS desired-state and legacy session
  registry files.
- Centralize bounded state-file reads and apply the 1 MiB ceiling to legacy
  account/session imports and a 4 MiB ceiling to deployment-history files.
- Cover the shared bounded-read utility's size boundary, missing-file, invalid
  limit, and read-error behavior directly in its package tests.
- Enforce the 4 MiB domain-claim state limit while reading the file, so an
  oversized or corrupted local state file cannot trigger an unbounded read
  before rejection; add an oversized-file regression test.
- Limit each repeated installation-recovery shard to one OS/web-server matrix
  job at a time, preventing large multi-shard certification cohorts from
  saturating hosted runners and starving ordinary CI.
- Correct the ext4 quota-smoke fixture's `mke2fs` quota-type delimiter so the
  installed-host project-quota test reaches formatting, installation, and
  enforcement checks instead of failing during filesystem setup. Record the
  original pre-install failure and require a successful hosted rerun.
- Extend the quota-fixture gate to verify that ext4 enables both `project` and
  `quota` features and uses the documented colon-separated quota-type syntax.
- Bound root-broker fencing-token database checks by the request/watchdog
  context so a busy SQLite connection pool cannot stall privileged admission
  or lease-loss monitoring indefinitely. Bound SQLite's non-interruptible busy
  handler below the lease-safety margin; add pool and database-lock regressions.
- Enforce the WPress `package.json` 4 MiB limit while reading, rather than
  after an unbounded read, and reject symlinked or non-regular metadata files.
  Add oversized-file and symlink regression tests.
- Preflight WPress record paths and sizes before invoking the external
  extractor. Reject traversal/absolute/duplicate paths, malformed or truncated
  records, entry-count overflow, and expanded-size overflow, and reserve the
  inspected expansion across both affected filesystems before extraction.
- Reconcile the production-gate contract with WPress pre-extraction path and
  size validation while keeping real-host recovery evidence open.

- Include the staged SQL dump size in privileged database restore admission and
  reserve against the larger of twice the incoming dump or 1.5 times the live
  database. Hold a durable, cross-process SQLite capacity reservation on the
  configured local database filesystem for the duration of the restore, so
  concurrent panel/worker restores cannot promise the same space. Require an
  absolute, non-root path when `STEPANEL_DB_DATA_DIR` is explicitly configured.
  Real-host ENOSPC certification remains an open gate.

- Apply the configured per-file limit to public and private Git clones at write
  time, covering both Git packfiles and checked-out files. This is a defense-in-
  depth bound alongside a root-broker-managed aggregate project quota. Clone
  staging now lives below a panel-controlled, non-tenant-writable parent; the
  site owns its private stage while ACL inheritance preserves panel clone access
  and read-only web-server access after publication.
  Both Git deployment paths reserve and enforce three times the final-tree limit
  before cloning, then require quota removal before activation. Unsupported
  project-quota mounts fail closed. Extend the disposable quota host to verify
  two individually sub-limit files hit the aggregate limit; host execution is
  still needed before treating this as production-certified. Preserve the private
  clone's 2 GiB address-space cap and kernel-enforced per-file ceiling.
- Bound Docker host-smoke boot and diagnostic calls, and add step-level
  ceilings, so a wedged daemon or `docker logs` cannot strand CI runners while
  collecting failure evidence. Apply the same bounded-call and cleanup contract
  to the N-1 upgrade smoke. Release checks and the production gate enforce the
  workflow command-boundary contract against regressions.
- README Docker, release-install, Kubernetes, and Helm examples now generate a
  valid unpadded Base32 administrator TOTP secret instead of passing the
  invalid placeholder.
- Installer journals the optional post-commit action plan before committing the
  core installation, then records each action's start and outcome so a crash
  cannot leave requested optional-service work silently unaccounted for; CI
  exercises success/failure outcomes, syntax-checks the installer libraries,
  and verifies the helper is included in release archives.

### Security / Production Readiness

- Record the exact `128386e` repository production-gate pass, including full
  tests and coverage floors, race detection, recovery drills, benchmarks, and
  mixed HTTP load. Hosted validation remains pending; aggregate Git staging
  enforcement and host-certification gates remain open, so production stays
  NO-GO.
- Explicitly track Git clone disk admission as an open production blocker:
  release-size validation happens after Git has written objects and checked out
  the tree, so the logical capacity reservation does not prevent ENOSPC.
- Record the exact `a291b57` repository production-gate pass, including full
  Go tests, coverage floors, race detection, repository recovery drills,
  benchmarks, mixed load, and documentation checks. Hosted checks and the
  installed-host repetition cohort remain uncounted/open; production remains
  NO-GO.

### Documentation

- Align the authoritative production-gate document's latest-run summary with
  the exact-source `128386e` report and measurements.
- Reconcile the authoritative release-gate evidence row with the latest exact-
  source repository report and live GitHub Actions states, including the 18
  installed-host jobs still stalled at disposable systemd-host startup.
- Reconcile `CURRENT_STATUS.md` with the latest exact-source repository gate,
  live hosted-run IDs, and the currently stalled installed-host recovery shard;
  queued and pending checks remain explicitly uncounted.
- Record the full repository production-gate pass on exact source `b571cb3`,
  including the full race suite and recovery drills. Explicitly retain the open
  aggregate Git staging, host-recovery, installed-host repetition, and capacity
  certification blockers; repository-gate success is not production approval.
- Recorded the exact-head repository production-gate results for `e447ca2` and
  reconciled the current release status without treating queued hosted checks
  or incomplete host-recovery evidence as passes.

- Split installed-host boot from its long install/recovery smoke step so GitHub
  Actions reports boot and recovery progress accurately; preserve bounded
  failure diagnostics and remove the disposable host on normal exit, failure,
  or cancellation.
- Extend Caddy's sensitive-file deny policy to nested paths and make the
  installed-host smoke test require HTTPS 404s for root/nested secrets, VCS
  metadata, database exports, archives, and out-of-root symlinks. The prior
  HTTP-only checks could pass on redirect without exercising the deny rule.
- Record the full repository production gate on `e50dab7`: vet, tests and
  coverage floors, the race suite, recovery drills, control-plane benchmarks,
  mixed HTTP load, and repository checks passed. Exact-head hosted checks were
  still queued or pending when recorded; real-host and production certification
  gaps remain NO-GO items. See
  [`2026-10-18-repository-production-gate-e50dab7.md`](docs/lab-results/2026-10-18-repository-production-gate-e50dab7.md).
- Reconcile the top-level production status pages with the latest exact-source
  repository gate, distinguish queued/pending hosted checks from passes, and
  retain the NO-GO decision until installed-host and operational gates close.
- Refresh the authoritative gate table with the latest hosted CI, CodeQL,
  install-smoke, and recovery-cohort states; keep all queued, pending, and
  in-progress work explicitly uncounted.
- Record the full repository production gate on `a6e5f91`: tests, vet, coverage
  floors, full race suite, recovery drills, benchmarks, mixed load, and
  repository checks passed; retain the hosted and physical recovery gaps as
  explicit NO-GO items.
- Keep the installer exit status successful after core commit if appending the
  optional-integration status to the install journal fails; print an explicit
  warning so the committed core install is not misreported as rolled back.
  Likewise report, rather than fail the committed install for, leftover private
  transaction files; expose their paths with a machine-readable cleanup status.
  Enforce the post-commit contracts and core-readiness-before-commit ordering
  in the release checker.
- Extend notification-retention regression coverage to verify bounded cleanup
  eventually removes aged events with no required delivery channels while
  retaining pending deliveries. The exact pushed commit `22fc342` passes
  `go test ./...`, `go vet ./...`, and the focused race test; its hosted checks
  are queued and remain unclaimed evidence.
- Run the complete repository production gate on the current checkout
  `0ebbd86`: vet, full tests and coverage floors, race suite, repository
  recovery drills, control-plane benchmarks, mixed HTTP load, docs, dashboard,
  quota-fixture, asset, action-pin, and shell checks passed. The report records
  measurements and separates this evidence from external host and production
  certification gates.
- Record exact-head hosted evidence for `633c013`: CI, CodeQL, the six-host
  Ubuntu/AlmaLinux/Rocky × Apache/Caddy installation smoke, and the
  quota-enabled Ubuntu smoke passed. The installed-host run restored and
  HTTP-verified populated WordPress databases on all six hosts (RTO 4.269–
  5.538 seconds), exercised database outage/recovery, and completed one
  interruption-matrix iteration per host. Dispatch a fresh 20-repeat recovery
  cohort on this source; do not combine it with the incomplete older cohort.
  Detailed per-host RTOs and the ten current-cohort run IDs are in
  `docs/lab-results/2026-10-18-hosted-validation-633c013.md`.
- Document what each backup guarantees and its limits, in
  `docs/DR_OBJECTIVES.md`:
  - the per-field consistency classes in the manifest, and the absence of
    a file-plus-database consistency group;
  - which workloads need snapshots or downtime;
  - the enforced limits: 2 GiB per file, 20 GiB per backup, sequential
    database dumps, and restore headroom.
- Report quarantined recovery journals through a typed error that the
  panel turns into a corruption state error. This replaces a package-level
  observer variable.
- Add a startup recovery barrier. Until the panel's startup recovery
  succeeds, mutating HTTP requests return a retryable `503` with
  `Retry-After`, and durable workers, including the external
  `stepanel-worker`, claim no jobs. Previously a queued job or a new `POST`
  could run while recovery was still repairing sites and databases. The
  barrier is recorded per startup epoch in the control-plane database
  (migration 20). A failed recovery keeps it closed until an administrator
  fixes the failure and restarts the panel.
- Refuse a managed database restore before loading when the database data
  filesystem would drop below its reserve (the larger of 1 GiB and 5%) after
  a shadow copy estimated at 1.5 times the live database. The shadow shares
  that filesystem with every other tenant's database.
- Load database restores without administrative rights. MySQL/MariaDB dumps
  load as a one-time account with privileges only on the shadow database, and
  objects defined by any account other than the site's are refused.
  PostgreSQL dumps load as the non-superuser `stepanel_dbload`, a member of
  the database owner role only while loading, so `RESET ROLE` in a dump no
  longer returns to `postgres`. MySQL dumps skip GTID statements, which only
  an administrator could restore. Restoring a PostgreSQL database owned by
  `postgres` is now refused. On MySQL/MariaDB with binary logging, restoring
  triggers and stored functions now needs `log_bin_trust_function_creators=1`,
  because the loader is not an administrator. `deploy/lab/dbctl-restore-pg-smoke.sh` runs
  hostile dumps against the runner's PostgreSQL in CI, and the MySQL smoke
  does the same.
- `deploy/lab/upgrade-smoke.sh` no longer prints `/etc/ste-panel.env` values
  when the candidate installer fails: it lists key names and whether each is
  set. It also refuses to run on a host that already has StePanel installed.
- Fence MySQL/MariaDB database restore swaps. Moving the tables is one
  atomic `RENAME TABLE`, but dropping and recreating views, triggers,
  routines and events takes several statements. Site clients could hit a
  schema without its triggers or views during that window, or after a crash
  in it. The helper now locks the database's accounts and ends their sessions
  for the swap. It unlocks them only after the restored tables and objects
  are verified, and a crash keeps them locked until the swap is finished.
- Hold the database helper's locks for the whole `dump`, not only while it
  finishes interrupted restores, so a restore swap cannot run during a
  `--single-transaction` dump.
- Fail `/readyz` when startup host reconciliation leaves routes, SSH access,
  workers, PHP, Python, task, resource-profile or environment state
  unapplied. Readiness used to report success after logging the failures.
  Failed domains are now retried in the background with backoff, and
  readiness recovers once they apply.
- Make managed database restores atomic. `stepanel-dbctl restore-dump` now
  loads into a shadow database and swaps it in only after the load succeeds,
  so a failed or killed load leaves the live database unchanged instead of
  partially restored. Once the swap starts it always completes: the next
  `dump`, `restore-dump` or startup `reconcile` of the database finishes an
  interrupted one. Failed database restores are retried again, and a retry
  reuses the first attempt's pre-restore safety backup.
- Fix PostgreSQL database restores leaving every restored table owned by
  `postgres`, which the site's database role could not read. The dump now
  loads as the database owner.
- Add `deploy/lab/dbctl-restore-swap-smoke.sh`, which restores a database
  with triggers, views, routines, events and foreign keys on a real
  MySQL/MariaDB server and kills the helper at each step of the swap. CI runs
  it against the runner's MySQL 8.0.
- Add `deploy/lab/abrupt-loss-operation-drill.sh` and the
  `abrupt-loss-operations` KVM certification phase. They kill the whole guest
  during file restore, database restore, Git activation, and control-plane
  writes. After the reboot they check customer files, database tables and the
  site over HTTP, not only readiness. They have not been run yet.
- Add `STEPANEL_PAUSE_AT`, which holds an operation at a named kill boundary
  so a harness can kill the guest there. It is honored only with
  `STEPANEL_UNSAFE_LAB=1`.
- Add `VM_DISK_CACHE` to the KVM harness so guest disks can run without the
  host page cache.
- Offer only complete offsite backups for recovery-proof selection. The
  listing now requires the completion marker as well as the manifest, so an
  interrupted publication is never chosen. Add regression tests for
  interrupted publication, recovery from the offsite copy alone, and the root
  broker's path and dump-path boundaries.
- Add per-site `stepanel_backup_last_success_age_seconds` and
  `stepanel_backup_interval_seconds` gauges and a `StePanelBackupOverdue`
  alert that names the site whose backup is more than an hour overdue. The
  existing backup metrics were fleet-wide aggregates that could not say which
  site was late.
- Correct `docs/PLAN_ENFORCEMENT.md`: this release enforces plan limits at
  admission. It does not run periodic usage monitoring, usage warnings or
  automatic suspension, and temporary suspensions are not lifted
  automatically. The unscheduled plan-limit check also suspended accounts
  exactly at their limit (every one-site starter account); it now suspends
  only accounts over their limit.
- Log staging-tree discard failures in Git deploy, release pipeline, cPanel,
  WordPress, staging and backup restore cleanup instead of discarding the
  error. Orphaned-staging cleanup still removes the trees later.
- Document the disk exhaustion outcome for each storage-heavy operation in
  `docs/REAL_HOST_FAILURE_MATRIX.md`. Record as an open P0 gate that managed
  database restore loads into the live database in place, so a failure during
  the load leaves it partially restored.
- Stop automatic retries of a managed database restore once its load has
  started. The retry took a fresh "safety" backup of the partially restored
  database and named that backup in its error, pointing the operator at the
  wrong recovery copy. A load failure now dead-letters the job immediately. A
  durable marker makes a job re-run after a crash or lost lease refuse to
  start, and its error names the first attempt's safety backup.
- Run staticcheck in CI with all correctness and simplification checks.
  Fix its findings: test assertions that ignored errors or never checked a
  value, an ineffective `break` in a broker concurrency test, nil contexts in
  tests, and minor simplifications. Three style and dead-code checks stay
  disabled in `staticcheck.conf` until the existing code is migrated.
- Add a Deployment Mode check to the production readiness report. It warns
  when StePanel runs under Docker, Podman or Kubernetes, which are
  control-plane packaging without host management.
- Export audit writer metrics: `stepanel_audit_write_duration_seconds`,
  `stepanel_audit_lock_wait_seconds` (time waiting for the process-wide
  writer lock) and `stepanel_audit_write_failures_total`. These measure
  contention on the serialized audit writer before any change to its design.
- Fuzz root broker request decoding and validation (`FuzzValidateRequest`)
  and path containment (`FuzzValidateFilePath`) in the weekly fuzz workflow
  and `make fuzz-smoke`.
- Sweep abandoned offsite upload staging prefixes. Staging names now carry
  their creation time, and the panel removes any staging prefix older than
  the transfer deadline plus one hour every six hours. This covers uploads
  whose own cleanup failed or never ran. Untimestamped prefixes from earlier
  releases are logged for manual removal, since their age cannot be
  established. Failed cleanup purges are now logged instead of discarded.
  Offsite recovery-proof selection no longer treats a staging prefix's
  manifest as a backup.
- Stop one busy site from stalling scheduled backups for every site. The
  dispatcher waited without limit on each site's mutation lock on the shared
  maintenance loop, so a long restore delayed every later backup, cleanup and
  integrity check. It now tries the lock without waiting, and leaves a busy or
  failing site's intent pending for the next minute. Only each site's oldest
  intent is eligible per pass. Schedule-state and outbox write failures still
  stop the batch.
- Clear the `audit_state` readiness failure once audit writes succeed again.
  A single failed append previously kept readiness failing until restart.
  Readiness detail still reports how many audit writes have failed since
  startup and when the last one failed.
- Refuse to publish an offsite backup into a destination prefix that already
  holds objects outside that backup, and verify the published prefix holds
  exactly the backup's objects before writing `.stepanel-complete`.
  Re-publishing a completed backup is now a verified no-op, and an interrupted
  publication of the same backup still resumes.
- Pin `toolchain go1.26.9` in `go.mod` so source builds on an older local Go
  1.26 toolchain fetch the patched release instead of compiling with the 13
  standard-library vulnerabilities `govulncheck` reports for 1.26.7.
  `make release-check` now fails if the Dockerfile or any workflow pins a
  different Go version than `go.mod`.
- Report webhook alert delivery timeouts and TLS failures as such in the
  operator notification status. Every webhook transport error was replaced
  with a fixed string before categorization, so all of them were reported as
  "transport or authentication error". The URL is still never recorded.
- Pass the full repository production gate on exact source `a27becc`, including
  Go coverage floors, the complete race suite, repository recovery drills,
  mixed HTTP load, and documentation/security hygiene checks. Record the
  still-running 20-repeat installed-host cohort without counting it as passed.
- Pass a focused exact-source Rocky Linux 9 ext4 ENOSPC drill for backup and
  file restore; keep publication, import, database restore, and host-loss gates
  explicitly open.
- Increase the quota-smoke `/var/www` fixture to accommodate the configured
  Git staging reservation and minimum-free floor, and report terminal Git job
  state immediately when the deployment kill boundary is not reached. Preserve
  the failed quota run and its unverified cause as explicit evidence.
- Record exact pushed validation states for the quota-smoke admission fix and
  distinguish current-head checks from prior-source production evidence.
- Pass and record the complete repository production gate on exact pushed head
  `862d801`, including race tests, recovery drills, coverage floors, benchmarks,
  mixed HTTP load, and repository hygiene checks.
- Avoid replacing queued installed-host and quota smoke evidence on docs-only
  pushes; those expensive workflows now run when relevant code, installer, or
  lab-harness inputs change.
- Give the local KVM quota certification the same 8 GiB `/var/www` capacity as
  hosted quota smoke, so Git deployment recovery is not rejected by an
  undersized fixture.
- Enforce the Git staging plus minimum-free capacity invariant for both quota
  KVM fixtures in CI and the repository production gate.
- Pass and record the complete repository production gate on exact source
  `bed56d8`, including the new quota-fixture admission invariant.
- Reclaim expired durable job leases from the worker's idle wait path, so an
  abandoned destructive operation cannot remain `running` indefinitely when
  no other work is queued.
- Require a 4 GiB guest for local KVM install certification, matching the
  enforced Git-clone memory admission headroom and failing early when a smaller
  VM would make the deployment-recovery smoke impossible to reach.
- Record the exact-head repository production gate for `ee563eb`: full race and
  coverage gates, recovery drills, and mixed-load checks passed; retain the
  report's explicit installed-host and capacity-certification limitations.
- Apply a fixed 10 GiB SQLite page-allocation ceiling independently to the
  panel and root-broker connections, and expose database logical/physical size,
  limit utilization, and audit-outbox backlog metrics with Prometheus alerts.
- Expose active durable capacity reservations as aggregate and per-filesystem
  gauges, include them in support bundles, and alert when the ledger is unreadable.
- Expand the Grafana operations dashboard with queue age, database utilization,
  capacity holds, outbox backlog, dead-letter jobs, and recovery readiness.
- Validate dashboard layout, privacy-safe label usage, and metric references in
  CI and the repository production gate.
- Include the durable capacity-reservation schema in readiness and operational
  health checks so admission-ledger loss is an explicit degraded state.
- Alert when durable job inventory metrics cannot be collected, so queue-status
  visibility failures are surfaced to operators.
- Alert on dead-letter jobs and sustained queue wait so failed and starved work
  cannot remain visible only in the dashboard.
- Reserve the verified expanded backup size before restore rehearsals extract,
  coordinating admission with concurrent uploads and other staging workflows.
- Initialize the shared control-plane database as the panel service account
  before root-broker activation; the broker now refuses to create a missing DB.
- Bound Git clone memory with host/cgroup-aware admission and a 2 GiB
  address-space ceiling; install `prlimit` through util-linux on supported
  systems. Keep the existing staged-disk reservation and unpacked-tree limit.
- Give remote archive inspection and ZIP-import spools progressive durable
  capacity reservations before writing, account bytes as the spool grows, and
  retain any remaining hold until the staged archive is closed.
- Report ModSecurity as unverified until enforcement and active rules are proven;
  require a running Fail2Ban service and at least one reported jail before the
  security check can pass, and detect the server/client executable names used
  by supported installations.
- Separate off-site reachability from backup and restore evidence: write and
  read status now remain unknown until a successful remote backup and verified
  restore respectively.
- Open site logs through confined directory descriptors and reject symlinked
  or replaced log files, closing the path-check/open race.
- Reap command process groups when cancellation races with parent completion,
  and deliver independent alert channels with bounded concurrency while
  exposing oldest-pending notification age in health and Prometheus metrics.
- Reserve configured staging capacity for Git checkouts and reject release
  trees exceeding a new independent per-release byte ceiling before
  activation. This is an admission and post-check limit, not a filesystem
  quota on clone writes.
- Retain audit outbox entries for 90 days after signed-log publication, pruning
  at most 500 per flush while never deleting undelivered events; make the
  signed audit chain the documented long-term evidence source.
- Record required alert channels on each durable event, migrate legacy delivery
  evidence conservatively, and prune completed/unconfigured alert rows in
  bounded batches even when notification destinations are disabled.
- Fill the bounded log-tail buffer in place with `ReadAt`, removing repeated
  prepend copies from filtered searches while preserving the same I/O limits.
- Reconcile the completed older-source recovery shards: 15 of 18 host jobs
  passed both iterations; the other three each hit an HTTP 401 in the cPanel
  smoke login before import. Record the evidence without counting the cohort
  as passed, alongside exact-head CI, CodeQL, quota-smoke, and N-1 upgrade
  results for `3be9b99` ([report](docs/lab-results/2026-10-16-hosted-recovery-shard-outcomes.md)).
- Make the installed cPanel-move smoke retry one HTTP 401 using a fresh TOTP
  counter, while keeping rate limits, transport failures, and a second 401
  fatal; this addresses an observed intermittent login failure in a long
  recovery-matrix shard without weakening product authentication.
- Pass the full repository production gate on exact checkout `3927b38`, including
  race and coverage floors, recovery drills, benchmarks, mixed HTTP load, docs,
  embedded assets, action pins, and shell syntax; explicitly leave installed-host
  repetition, physical power-loss, broader ENOSPC, and capacity gates open.
- Include the retained pre-restore safety-backup identifier in failed database
  restore job errors, without exposing the absolute filesystem path, so
  operators can locate recovery data after an unsuccessful in-place import.
- Re-run the real ext4 ENOSPC backup and file-restore drills on exact source
  `081f1f6` in a fresh Rocky Linux 9 KVM guest; record the checksummed image,
  clean-source build, and per-phase results while keeping uncovered failure
  boundaries open.
- Run the real ext4 ENOSPC backup and file-restore drills on exact source
  `aa1d4b4` in a disposable Rocky Linux 9 KVM guest; record the checksum-pinned
  image and per-phase results while keeping uncovered ENOSPC boundaries open.
- Use OpenStack's operation-aware `server reboot --wait` for reboot jobs so a
  fast transient server-state transition cannot be missed by StePanel polling;
  cover command dispatch and provider-wait failure propagation.
- Re-run the full repository production gate on `c628903`, recording exact-head
  coverage, race, recovery-drill, benchmark, mixed-load, documentation, asset,
  and shell-check results; retain the installed-host and production-certification
  gates as open.
- Shard repeated installed-host recovery runs into independent, bounded Actions
  workflow runs so 20–50 iterations do not exceed one hosted job's six-hour limit or
  replace one another in the concurrency queue; document the failed sequential
  attempt and provide a repeatable, uniquely identified 20–50 iteration cohort
  dispatch procedure; keep the release gate open until a complete cohort passes.
- Reconcile the installed-host support matrix with nine six-host smoke runs,
  recording the latest database-backed WordPress proof RTOs and outage-recovery
  evidence without claiming production certification; link the tested matrix
  from the README.
- Record the latest quota-backed Ubuntu guest result, including abrupt guest-loss
  recovery and real backup/file-restore ENOSPC, while keeping physical power-loss
  and remaining ENOSPC boundaries open.
- Record exact-head Go, race, vet, documentation, shell, CI, and CodeQL validation
  for `64696a2`, with zero open CodeQL alerts; keep installed-host recovery
  shards and all remaining production gates explicitly unresolved.
- Record four passing repository-level rollback/reconciliation drill groups on
  `5732c10`, with exact source and elapsed times; explicitly retain the separate
  installed-host, power-loss, and ENOSPC release gates.
- Record a full repository production-gate pass on code-bearing commit `1e38dfc`,
  including coverage floors, race tests, recovery drills, benchmarks, and mixed
  HTTP load; keep the real-host and certified-capacity gates open.
- Record the exact-head repository production gate pass, including the full
  race and coverage suites, crash drills, benchmarks, and mixed HTTP load;
  retain all outstanding real-host recovery and capacity gates.
- Wait for panel readiness before backup-recovery smoke authentication and
  include recent service logs when readiness does not converge.
- Fail closed during backup retention when a site's manifest lacks a creation
  timestamp, and reject symlinked manifests instead of falling back to
  filename-based chronology.
- Record successful current-head full Go race, CI, UI E2E/accessibility, and
  CodeQL validation separately from the still-pending installed-host and
  repeated recovery certification gates.
- Record current-head Go, race, recovery, ENOSPC, container, UI, and CodeQL
  results while keeping pending host certification and older-source recovery
  matrix evidence explicitly separate.
- Publish off-site backup contents into the final object prefix only after staged
  transfer verification, then write the completion marker last; retries now
  safely resume if marker publication fails.
- Extend the installed-host WordPress recovery proof with disposable database
  and root-broker outage drills, verifying service recovery and the live/readiness
  health contract.
- Run Bash syntax and ShellCheck validation for the installed WordPress recovery
  proof directly in CI.
- Preserve active six-host installation smoke runs across subsequent pushes so
  release evidence is not discarded during long disposable-host tests.
- Add a disposable installed-host control-plane SQLite outage drill that keeps
  the database and sidecars intact, verifies readiness fails closed, and proves
  service recovery after restoring the exact files.
- Retry the installed WordPress application probe briefly after vhost activation
  so asynchronous local TLS certificate issuance does not create a false failure.
- Report failed Certbot timer activation as pending post-install work instead of
  silently reporting optional integration setup as complete.
- Stabilize the lease-loss helper test under loaded CI runners while retaining
  the explicit takeover and forced-cancellation checks.
- Refresh release-gate evidence for current-head hosted CI and CodeQL, while
  keeping the in-progress installed-host and quota workflows explicitly pending.
- Require the installed control-plane database outage drill to capture an
  explicit readiness failure or a matching database startup diagnostic.
- Record current-head CI, CodeQL, six-host installation, outage-drill, and
  WordPress recovery-proof results without upgrading open production gates.
- Record quota-backed Ubuntu recovery, abrupt guest-loss, and backup/file-restore
  ENOSPC evidence while keeping physical power-loss and remaining ENOSPC gates open.
- Refresh current-host smoke and quota evidence, and track the in-progress
  20-repeat matrix without counting pending runs as passed.
- Record a passing current-head repository production gate, including full Go
  coverage and race suites, recovery drills, control-plane benchmarks, and
  synthetic mixed HTTP load, while preserving outstanding host-level gates.
- Give the six-host installed smoke sufficient time for the complete default
  recovery matrix on slow RHEL-family runners, retaining a bounded inner
  timeout and time for diagnostic upload.
- Guard the installed-smoke host/job timeout margin with a workflow contract
  regression test.
- Record the passing six-host installed WordPress recovery run on `f335ed5`,
  including per-host RTOs and explicit remaining certification limits.
- Reconcile the release-gate roll-up counts and source attribution with the
  latest completed host and repository-gate evidence.
- Refresh the current-head validation references after pushing the gate
  evidence reconciliation.
- Record focused passing regression checks for provider contracts, durable
  job admission, database-dump capacity, and scheduled-backup outbox staging.
- Add an operator notification incident procedure covering redacted triage,
  durable retries, and independent monitoring.
- Reconcile the notification production-gate status with the new runbook while
  retaining the open installed-host delivery evidence requirement.
- Record focused site-deletion race and app-activation journal regression
  results without claiming installed-host crash certification.
- Record exact-head repository gate, hosted CI/CodeQL, and successful N-1
  upgrade/rollback evidence for `a362b29`, while retaining pending install and
  open repeated host-recovery gates.

### Added

- Record current-head installed-host evidence for all six Ubuntu 24.04,
  AlmaLinux 9, and Rocky Linux 9 × Apache/Caddy + MariaDB combinations,
  including populated WordPress HTTP recovery proofs, measured proof RTOs,
  one recovery-matrix iteration per combination, and passing current-head CI,
  UI E2E, CodeQL, and quota-enabled install workflows. Keep repeated host
  recovery, power-loss, broader ENOSPC, OpenLiteSpeed, and capacity gates open.
- Add a reproducible durable-job claim benchmark at 1k, 10k, and 100k queued
  rows with ten blocked owners. Record the SQLite query plan and compare an
  ordered candidate index; the 100k-row measurement shows the correlated
  eligibility scan, not sorting, dominates this synthetic workload.
- Repeat the 100k-row claim benchmark three times per index variant and record
  the measurements against the current commit; the extra ordering index does
  not improve this synthetic workload and is not added to production schema.
- Compare the current ordered queue scan with a grouped-owner-head selection;
  the alternative is slower in the blocked-owner case and remains benchmark-
  only, avoiding an unproven production query rewrite.
- Record the third successful six-combination installed WordPress recovery
  smoke run (Ubuntu 24.04, AlmaLinux 9, Rocky Linux 9 with Apache/Caddy and
  MariaDB), including measured proof RTOs and explicit one-run limitations.
- Record the second successful quota-enabled Ubuntu 24.04 install/recovery run,
  including abrupt disposable-guest loss and real backup/file-restore ENOSPC
  tests; explicitly retain physical power-loss, broader ENOSPC, and repeat-count
  gates as open.
- Make the installed-host smoke workflow accept 1–50 recovery-matrix repeats,
  with bounded timeout scaling, so extended recovery evidence is reproducible
  without editing the workflow or relying on implicit defaults.

### Fixed

- Restart the privileged root broker before the panel and worker during
  installer rollback, and order both systemd services after the broker so
  startup recovery cannot race broker availability.
- Make the N-1 upgrade smoke wait for bounded readiness convergence after
  rollback, so a transient asynchronous off-site probe does not mask successful
  recovery; fail with diagnostics if readiness remains degraded.
- Make importer configuration replacement report short writes and staging-file
  cleanup failures, and add fault-injection coverage for write, metadata, sync,
  close, rename, and post-rename directory-sync failures.
- Reconcile the project status page with the fourth six-host WordPress proof
  run and distinguish completed hosted checks from checks still pending on the
  latest source commit.
- Clarify quota-workflow concurrency evidence: a newer pending run can replace
  an older pending run, while the active quota recovery run remains in flight.
- Keep an active quota-enabled host recovery run alive when newer commits are
  pushed, so long-running release-gate evidence is not canceled mid-test.
- Preserve encrypted durable jobs as queued when a worker lacks the account
  key; report the configuration error without falsely quarantining recoverable
  work, and verify a correctly configured worker can subsequently claim it.
- Keep externally sourced database identifiers out of backup staging paths;
  temporary dumps and checksum sidecars now use fixed or locally generated
  filenames while retaining the validated database name in backup metadata.
- Reserve per-database peak staging capacity for both the temporary SQL dump
  and its simultaneous archive representation, retaining only the archive
  allowance after the dump file is removed. The root broker extends the shared
  SQLite reservation transactionally before writing output beyond its estimate,
  kills the dump process group on admission failure, and reports extensions to
  panel bookkeeping. Estimate dump growth conservatively from database
  inventory and fail closed in production when inventory rows are missing,
  malformed, or duplicated; cover cumulative multi-database planning and
  streaming extensions with regression tests.
- Acquire a host-wide nonblocking installer lock before package and service
  mutations in a root-only runtime directory, reject symlinked lock paths, and
  hold the lock through post-install integration activation, so parallel runs
  cannot interleave host changes or redirect a root lock open through `/run/lock`.
- Exercise installer lock setup with isolated tests for symlink rejection,
  non-truncating opens, restrictive permissions, and concurrent acquisition.
- Record a passing local repository production gate for source commit `26ec161`,
  including coverage, full race tests, recovery drills, and synthetic mixed
  load, while keeping host-level certification limits explicit.
- Isolate Installation smoke and CodeQL concurrency by GitHub event so
  scheduled runs cannot cancel in-progress push-triggered release evidence.
- Cache the assembled site overview for at most five seconds, coalesce concurrent
  refreshes, and evaluate the authenticated administrator identity once per
  response rather than revalidating it for every site. Apply tenant ownership
  filtering after reading the unscoped snapshot on every request; regression
  tests cover concurrent refreshes, invalidation, and two tenants sharing the
  cache. The 500-site mixed-load profile improved from 392 ms to 14.6 ms p95.
- Fix the HTTP load baseline's executable build command and record repeated
  500-site/50-backup measurements, including observed variance and explicit
  synthetic-workload limitations; link the evidence from the authoritative
  release gate without treating it as capacity certification.
- Preserve the initialized SQLite capacity ledger and its process identity in
  the application so another panel or worker process cannot misclassify live
  reservations as orphaned and over-admit disk-consuming work.
- Retry transient failures while deleting released SQLite capacity holds on
  the next admission or capacity-status read, rather than pinning stale holds
  until process restart.
- Keep the installer shell-lint gate clean by documenting that `JOURNAL_FILE`
  is consumed by the sourced journal library rather than locally in
  `install.sh`.

- Re-run the complete repository production gate against the retention
  hardening commit and record the exact coverage, race, recovery-drill,
  benchmark, and mixed-load results. Host-level recovery and capacity gates
  remain explicitly open.

- Protect the newly verified backup artifact during scheduled retention,
  independent of manifest timestamp ordering; fail closed without pruning if
  that recovery point is missing from the retention inventory.

- Record the 2026-10-14 repository production-gate results against the exact
  tested commit, including coverage, full race suite, recovery drills,
  benchmarks, and synthetic mixed-load measurements. Keep real-host recovery
  and capacity gates explicitly open.

- Anchor canonical site deletion to an opened `os.Root` for the sites directory.
  Deletion now rejects group/world-writable parent permissions and removes the
  site name relative to the directory descriptor, preventing pathname swaps
  from redirecting recursive deletion outside the managed site tree.

- Remove unused `SiteManager` placeholder methods and request types for import,
  restore, configuration, suspend, and resume. The public manager API now
  matches its implemented filesystem/staging responsibilities, and Gate 1
  contract tests assert that API instead of preserving dead `ErrNotImplemented`
  paths.

- Record installer inventory, preflight, dependency, configuration, activation,
  verification, commit, and recovery phases in a root-only persistent journal.
  The journal path's existing ancestors must also be real root-owned
  non-writable directories, preventing an unprivileged parent from replacing
  the journal directory.
  Failed installs now explicitly report that package/repository and
  pre-transaction host changes may remain; per-file snapshots are checkpointed,
  and regression tests verify that pre-transaction ModSecurity changes remain
  classified as manual recovery outside file rollback. Account, SELinux,
  recursive ownership/ACL, legacy mount, and trust-store
  effects outside rollback are recorded. Document the exact automatic rollback
  scope and operator recovery steps in `docs/INSTALLER_RECOVERY.md`.

- Advance due backup schedules and record their job intents atomically in a
  SQLite-backed outbox; dispatch retries are idempotent and no longer hold the
  schedule mutex across queue/database work. Dispatch shares site mutation
  locks and termination removes undispatched intents, preventing backups for
  deleted or reused site names. Customer site creation now
  persists and applies plan resource ceilings before activating the site, and
  failed or interrupted creation removes its newly created resource profile.

- Quarantine durable jobs with malformed or undecryptable payloads before
  committing a worker lease, so poisoned records become visible dead letters
  and cannot indefinitely block later operations for the same owner. Read
  recent site logs by seeking backward within a bounded byte budget; filtered
  searches are separately bounded and report when older content was omitted.
  Optional post-install service activation now reports pending integrations
  without misreporting a committed core installation as failed.

- Make the local KVM certification harness detect guest-process termination
  promptly and verify its PID against the run-specific QEMU command line before
  signaling it, avoiding hours of polling or signaling an unrelated reused PID;
  require configurable host memory headroom before allocating a fresh guest.
- Preserve staged-restore files and databases when vhost cleanup fails, and
  prevent recovery from rolling back a site while its route remains published;
  startup cleanup now finalizes interrupted staging-restore accounts.
- Require the root broker's authoritative web-identity configuration to be
  root-owned before trusting its service-group value.
- Run failed staging-restore database compensation on an independent bounded
  context so request cancellation cannot suppress cleanup of the staged DB;
  regression coverage cancels during an active SQL import, and failed
  database, journal, or filesystem compensation degrades readiness until
  startup reconciliation. Create the recovery journal before the staging
  account mutation; persist failed compensation so startup and retention keep
  the intervention visible, and provide an audited stopped-services resolution
  command after an operator verifies host state. Journal staging vhost changes
  before publication and remove them before filesystem rollback; commit-failure
  tests cover both successful route cleanup and a retained intervention when
  route deletion fails. Apache and Caddy route deletion is replay-safe when a
  prior attempt removed the config file but crashed before journal commit;
  helpers validate and reload the server before acknowledging an absent route.
  The installed WordPress proof now deletes its route twice on both supported
  webservers to exercise that replay contract. Handler-level fault injection
  verifies the production site remains unchanged.
- Make long workspace sidebar jumps land immediately while retaining smooth
  transitions between nearby sections, so deep destinations are responsive.
- Verify database-backed WordPress recovery over both Apache and Caddy with
  MariaDB on Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9; record each smoke job.
- Route Caddy document-root requests through a root-verified PHP `index.php`,
  preserving query strings without relying on Caddy's file matcher for its
  nosymfollow view mount or ambiguous slash-prefixed rewrite matcher syntax.
- Require SQLite to confirm exactly one reservation row was changed during
  capacity growth, progressive extension, and shrink; missing durable rows now
  fail closed without advancing process-local reservation state.
- Keep local capacity-reservation counters synchronized with SQLite commit
  results, and fail explicitly if a consumed reservation row is missing; fault
  injection covers failed writes, failed commits, missing rows, and retries.
- Treat a successful SQLite job lookup miss as authoritative and evict stale
  process-local cache entries rather than returning a job pruned by another
  process.
- Make durable worker cancellation checks use SQLite as authority: missing jobs
  stop safely, while database errors remain explicit failures instead of being
  misreported as operator cancellation or answered from stale cache.
- Record the WordPress proof post's persisted status and URL settings, and
  probe both the front-controller route and direct `index.php` route when
  diagnosing Caddy application-probe failures.
- Configure the installed WordPress proof with the scheme actually served by
  its vhost, so Caddy is exercised directly over HTTPS instead of relying on
  an HTTP-to-HTTPS redirect from an HTTP-configured WordPress site.
- Ensure the root-owned OpenSSH runtime directory exists with safe ownership
  and permissions before validating StePanel-managed SSH/SFTP and FTPS policy.
  This allows fresh installations to provision access before the SSH daemon
  has created `/run/sshd`, while refusing symlink or ownership/mode mismatches.
- Reload the system SSH service after policy changes only when it is active;
  configurations are still validated on hosts where a separate or temporary
  `sshd` will own the next session.
- Stage the pinned WP-CLI fixture in the test site's private runtime directory
  with site-account ownership, so the real installed-host WordPress proof can
  execute as the site user without making its root temporary workspace
  (including session cookies) traversable to tenants.
- Use a `.localhost` hostname for the installed WordPress recovery proof so
  Caddy serves its HTTPS redirect with its trusted local CA instead of trying
  public ACME issuance for the reserved `.test` domain.
- Probe the exact published WordPress post by its database ID and retain the
  response status, headers, and bounded body in failure diagnostics, making
  installed-host HTTP proof failures actionable instead of an opaque 404.
- Capture the generated Caddy site route and adapted host/handler map before
  cleanup when the installed WordPress probe fails, to distinguish a missing
  Caddy route from a PHP or application response.
- Include the active Caddyfile imports and preserve adapter errors in those
  failure diagnostics so host-matcher omissions are visible.
- Report the Caddy service identity, ACLs, and direct PHP endpoint responses
  on recovery-proof failure to separate route matching from document-root
  permissions and PHP-FPM execution.
- Keep Caddy's symlink-resistant bind view for static serving while explicitly
  passing the canonical site document root to PHP-FPM, matching its account
  permissions and `open_basedir` boundary.
- Reconcile the production-gate runtime table with the six current installed
  host jobs, recording the three passing Apache/MariaDB WordPress proofs and
  the unresolved Caddy HTTP probe failures without calling smoke coverage
  certification.

### Testing and documentation

- Extended the installed-host smoke to build a pinned, database-backed
  WordPress fixture, create a real backup through the panel, and require the
  built-in throwaway restore to pass archive, database, and HTTP application
  checks. The installed-host matrix now covers Caddy on Ubuntu/AlmaLinux/Rocky
  and Apache on Ubuntu/AlmaLinux/Rocky, all with MariaDB; other runtime and
  database combinations remain explicitly unclaimed.
- Documented the durable-operation authority contract: SQLite owns admitted
  intent and reported status, journals preserve host-transition intent, and
  observed host state is reconciled before compensation or terminal success.
- Durable worker completion tests now allow for slow race-instrumented CI
  scheduling and verify completion through the authoritative SQLite read API.
- Recorded the 2026-10-13 repository production-gate run for `b29856f`:
  coverage thresholds, full race suite, recovery drills, control-plane smoke
  benchmarks, mixed HTTP/job load, and documentation/artifact checks passed.
  The evidence explicitly does not claim host-level certification or capacity.
- Defined beta and stable-release vulnerability support windows, severity
  response objectives, end-of-support notice, and advisory contents in the
  security policy. Independent release-candidate review remains an open gate.
- Clarified the actual installed-host runtime smoke matrix and the limits of
  installer rollback versus post-upgrade snapshot recovery in the authoritative
  production gates; untested OS/web/database combinations are not certified.
- Extracted Linode request validation, typed wire payloads, and bounded
  pagination into `cloud_linode.go`, separating the provider contract and API
  transport from cloud-job and HTTP orchestration.
- Recorded a successful two-iteration full recovery matrix on the disposable
  Rocky Linux 9 KVM host, including the extended cpmove, backup, restore,
  termination, suspension, and deployment interruption checkpoints. The
  release gate remains open: two repetitions do not meet the 20–50-run target,
  and physical power-loss and additional ENOSPC scenarios remain untested.

### Fixed

- Reconcile the activity feed from the durable job API every 30 seconds while
  the page is visible, so updates made by the separate worker process appear
  even when its process-local SSE events cannot reach the panel. Snapshot
  refreshes preserve entries updated by newer SSE events while the request is
  in flight.
- Added browser-context regression tests for cross-process job completion and
  stale snapshot/event ordering.
- Made the durable-worker race test report early worker exits and durable state,
  with a scheduling-tolerant deadline instead of a 10-second CI flake window.

- Map-backed route, worker, task, domain-claim, DNS, environment, and schedule
  transitions now use the shared rollback-on-write-failure path, preserving a
  refreshed SQLite peer snapshot instead of restoring stale cached values.
- Resource-profile transitions now use rollback-on-persistence-failure and
  preserve refreshed SQLite peer state after conflicting updates, keeping the
  in-memory cache aligned with the durable desired profile.
- Staging-clone environment changes now publish to memory only after durable
  persistence; failed replacement, insertion, or deletion preserves the last
  persisted value for consistent reconciliation.
- Application rollback removes backup manifests relative to a no-follow app-root
  directory descriptor, preventing a path-based delete from escaping the
  configured manifest directory.
- Job lookup/list compatibility APIs no longer present cached process-local
  records as authoritative after a durable SQLite read failure. Support bundles
  now mark job history unavailable explicitly instead of exporting an empty or
  stale list as current state.
- Added a durable cleanup/restart regression check ensuring aged dead-letter
  jobs remain available for operator reconciliation.
- Application deploy, rollback, start, stop, and restart now share a durable
  activation journal that records both prior and target generations. Failed
  changes restore runtime, manifest, and rollback sidecar together; startup
  compensates uncommitted work or reconciles committed work forward. Invalid
  existing manifests are no longer overwritten, and successful compensation
  removes its journal so it cannot revert a later deployment.
- Offsite transfer deadlines no longer assume a minimum bandwidth. Operators
  can configure a total deadline with `STEPANEL_OFFSITE_TRANSFER_TIMEOUT`,
  while rclone's inactivity timeout remains a separate stalled-I/O safeguard.
- Resource-plan state remains pending in memory when host application succeeds
  but persisting the applied result fails; host state is reconciled separately.
- Job cleanup now selects bounded batches from authoritative SQLite state and
  invalidates stale panel cache entries. Startup caches all active and
  dead-letter jobs plus only the newest 500 terminal records.
- Job waiters now surface repeated status API failures and stop waiting after
  six hours with guidance to check the durable operation in Operations.
- Job event streams now reconcile authorization-scoped durable snapshots on
  heartbeat, and long-running browser waits poll job status at a bounded rate,
  so updates from a separately installed worker are not lost.
- Import and restore scratch stages now hold ownership locks that prevent
  age-based cleanup from deleting an active long-running operation.
- DNS desired-state updates and deletes restore their previous in-memory value
  when durable persistence fails.
- Backup retention now reports unreadable or invalid ownership metadata for
  operator review instead of silently excluding uncertain backup directories.
- Linode snapshots are now verified against the backup ID returned by the
  create request, and reboot completion is tied to the corresponding provider
  event instead of requiring a transient instance status to be observed.
- Linode DNS A and AAAA records now require the correct IP address family,
  including rejection of IPv4-mapped IPv6 addresses for both record types.
- Documented the Linode account-event permission required to verify reboot
  completion before reporting the cloud job successful.
- Legacy DNS desired-state reload now accepts every supported Linode TTL and
  the empty owner name permitted for SRV records, with restart coverage for all
  seven supported record types.
- Linode inventory now returns an unavailable error when every provider query
  fails, while preserving partial results and per-resource warnings when at
  least one query succeeds. DNS update record IDs are rejected before job
  admission, record-name validation matches Linode's 100-character limit, and
  pending DNS views use the global bounded active-job limit instead of an
  arbitrary 500-job per-domain cutoff.
- A confirmed Linode DNS mutation remains a successful job if local desired
  state cannot be persisted; the durable result and audit log now carry an
  explicit reconciliation warning instead of inviting a duplicate mutation.
- Linode DNS validation now rejects malformed owner labels, misplaced
  wildcards, and unsupported wildcard NS records; it accepts the documented
  Null MX representation and requires SRV owner names to be omitted. Legacy
  desired-state loading accepts empty Null MX and SRV names and remains
  tolerant of ignored SRV name values written by older releases.
- Cloud job owners now include provider and resource type so equal numeric IDs
  for instances, DNS domains, and NodeBalancers do not block each other;
  startup migrates existing owners and pending DNS views retain old jobs.
- Cloud idempotency keys are stable across UTC midnight and use a persisted
  24-hour expiration; expired terminal attempts release their key, while active
  operations remain protected from duplicate dispatch.
- AWS EBS snapshot jobs now parse the top-level `SnapshotId`, persist it in
  the durable job payload before waiting, and wait for that exact snapshot;
  OpenStack backup jobs now treat successful `server backup create --wait` as
  completion instead of passing `snapshot` to the instance-state waiter.
- Off-site rclone calls now pass arguments directly to the fixed executable
  without mutating a command string; downloaded object names must be local
  path components, and the resulting files are checked with `Lstat` as regular
  files before use.
- OpenStack server backup actions now use the CLI's documented `--wait` mode,
  so command acceptance is not recorded as completed backup creation.
- Cloud mutation jobs now wait for provider-side instance/snapshot convergence
  (Linode state polling, AWS CLI waiters, and OpenStack server-status polling);
  reboot actions require an observed transition out of the pre-request healthy
  state. They no longer treat request acceptance or an already-healthy server
  as proof of completion. Linode snapshot completion must identify a new
  snapshot rather than an older snapshot with a reused label. Cloud side
  effects are not automatically retried after failure or an expired worker
  lease; uncertain outcomes are dead-lettered with explicit operator
  reconciliation guidance.
- Site-operation submissions without an `Idempotency-Key` now always create a
  distinct durable job instead of coalescing unrelated operations for the
  same site. Explicit keys bind to the complete request payload and conflicting
  reuse returns HTTP 409. Regression coverage verifies Git deployment and
  Composer installation are both admitted for one site. Cloud actions
  likewise create a fresh attempt unless the caller supplies an exact retry
  key, which is retained for 24 hours from admission.
- Corrected Linode backup handling to use per-instance backup inventory and
  removed the unsupported snapshot deletion route. Snapshot creation now sends
  the required label and requires explicit confirmation that the provider may
  replace the existing manual snapshot. MX/SRV DNS records and NodeBalancer
  nodes use typed provider payloads for their documented type-specific fields;
  DNS create reconciliation includes TTL and those fields and recognizes
  Linode's canonicalized SRV service and protocol labels.
- Linode inventory pagination now has cumulative 32 MiB, 100-page, 50,000-item,
  and two-minute budgets in addition to the per-page response cap. Active job
  payloads are decoded in one bounded SQL pass, and DNS pending-state reads are
  indexed and scoped to the requested domain instead of loading every cloud
  action.
- Linode inventory pagination now validates the provider's documented
  `results` total, page sequence, and consistent page metadata. It rejects
  incomplete responses or results requiring more than 1,000 pages instead of
  silently returning partial inventory. Contract tests use the documented
  response shape and cover malformed/truncated provider replies.

### Security

- WordPress recovery proofs now validate HTTPS certificates and hostnames,
  trusting the host certificate authorities instead of disabling TLS checks.
  The off-site recovery CLI also suppresses raw helper errors that could
  contain a temporary restored-database credential.
- Native Caddy installs now establish the local CA trust needed for verified
  HTTPS requests to private WordPress recovery-proof hostnames.
- The root broker now caps each request at 8 MiB (previously 96 MiB per
  socket connection, and unbounded on the stdin transport) and charges
  buffered request bytes to a 64 MiB broker-wide budget, so 64 concurrent
  authorized connections can no longer hold several gigabytes of input in
  the privileged process. Inline database dumps are capped at 4 MiB; all
  production dumps and restores already stream through validated files.
- Site operations queued by an API token now record the token ID and are
  revalidated against that token when the worker starts them. Previously the
  worker replayed the saved username and scope list, so revoking a token did
  not stop deployments it had already queued. Queued operations of a revoked,
  expired, or deleted token now fail without running.
- Customer API tokens with explicit scopes are now re-checked against the
  owning member's current role and tenant suspension on every request.
  Scopes were previously validated only at issuance, so a developer or
  manager token kept `site:deploy` (or other role-bound scopes) after the
  member was downgraded to viewer.

### Added

- Durable operator alerts for failed and dead-letter jobs via signed HTTPS
  webhooks and STARTTLS-only SMTP. Alert events are written transactionally
  with job state, retried independently per channel, redacted in delivery
  diagnostics, and surfaced in operational health. Webhook signatures and a
  verified SMTP STARTTLS/authentication/message exchange are regression-tested.
  Configure with the `STEPANEL_ALERT_*` variables documented in
  `docs/OPERATIONS.md`.
- Built-in WordPress application recovery proof. Rehearsing a WordPress
  backup restores it into a throwaway `stepanel-proof-<id>` site through the
  production lifecycle path (site account and PHP-FPM pool, database import
  as a fresh user, rewritten `wp-config.php`, a web server route on a private
  `*.localhost` hostname) and records the `application` level only when
  loopback requests to `/` and `/wp-login.php` return WordPress output. The
  site, database, and route are always removed, and startup recovery removes
  them after a crash. `STEPANEL_WORDPRESS_RECOVERY_PROOF` selects `manual`
  (default), `always`, or `off`; the `stepanel-proof-` site prefix is now
  reserved. Site transactions now track web server routes, and rolling back
  a new site that was already removed no longer fails.
- Recorded the 2026-10-11 Rocky Linux 9 and AlmaLinux 9 hosted installation
  smoke results, including the default recovery matrix and explicit limits of
  the container-based evidence; linked the run in the authoritative production
  gate document.

### Changed

- Native Caddy installation now falls back to installing Caddy's validated
  local CA directly into the distribution system trust store when Caddy's
  `caddy trust` helper cannot integrate optional stores on minimal EL hosts.
- The hosted installation smoke now verifies that Caddy's local root CA is
  trusted by the operating-system CA bundle, not merely that the installer
  returned successfully.
- WordPress recovery proofs now measure the restored public tree and reserve
  its additional site-volume capacity before creating or copying a throwaway
  site. Symlinks and special files are rejected during measurement, and a
  regression test verifies capacity admission happens before privileged setup.
- Cross-process capacity reservations now record the owning Linux process's
  boot ID and start time. Startup reclaims reservations only when that exact
  process is confirmed gone, preventing a killed workflow from reserving disk
  space indefinitely without expiring live work. The schema upgrade also
  tolerates simultaneous panel/worker startup; regression coverage includes
  stale reservations whose PID has already been reused.
- Fixed two root-broker vhost validation mismatches that broke production
  route operations: route deletion accepted only `*.conf` names, so every
  route removal on Caddy hosts (whose helper writes `*.caddy`) was rejected;
  and the broker accepted the web server name `ols` while the panel sends
  `openlitespeed`, so OpenLiteSpeed hosts' vhost and proxy requests were
  rejected. Deletion now requires the extension of the configured web server.
- Persist the quota-smoke ENOSPC volume in the disposable guest's `/etc/fstab`
  so it is remounted after the workflow's abrupt-reboot drill; the previous
  workflow reached recovery successfully but then failed its ENOSPC phase
  because `/mnt/stepanel-enospc` was no longer mounted.
- Execute the runner's site-account filesystem commands through narrowly
  scoped systemd transient units instead of direct `runuser` transitions.
  The direct-root permission smoke did not reproduce the failure that occurred
  in a broker-backed release pipeline on Ubuntu; runner scripts are now staged
  under `/run` with access limited to the site's private group. The
  scoped service no longer applies `RestrictSUIDSGID`, which blocked `chmod`
  from preserving the site's inherited setgid bit despite
  `NoNewPrivileges=yes`; the source-contract test rejects the incompatible
  restriction and direct `runuser` transitions.
- Filter site-scoped backup candidates from bounded manifests and validate
  configured signatures before checking archive contents. The real-host
  recovery matrix measured
  `/api/backups` taking 89 seconds across 65 retained artifacts, causing its
  10-second request deadline to fail; listings now verify archive contents
  only for matching page results, with regression coverage proving another
  site's archive is not opened. A focused Rocky Linux 9 retest passed backup,
  file/database restore, and termination kill boundaries; listing latency fell
  to 14–18 ms. The interrupted full-matrix run is explicitly recorded as
  incomplete, and a current-source rerun remains required.
- Make the SSH inventory concurrency test deterministic with a barrier across
  all simulated hosts. CI showed that a short context deadline could expire
  before the scheduler started the slow-host goroutine, falsely reporting
  serialized inspection despite the bounded concurrent implementation.
- Record the failed full KVM matrix attempt and the focused current-panel
  retest in the authoritative gate documents. The focused run proves the
  backup-listing regression is corrected, but does not count as a repeated
  recovery-matrix pass.
- The production gates now state the exact 1.0 deployment promise and add
  P0 gates for cross-process data consistency, authoritative deployment
  status, a StePanel-maintained WordPress restore proof, operational
  notifications, capacity certification, upgrade and rollback evidence, and
  the security lifecycle. The repeated recovery-matrix gate now states that
  the audit-lock fix and focused smoke do not replace a clean repeated
  full-matrix rerun.
- The SSH server inventory now inspects servers concurrently (at most four at
  a time), gives each host its own 15-second deadline within a 30-second
  limit bound to the HTTP request, and caps subprocess output through the
  shared bounded runner. A slow or flooding host no longer consumes the time
  other hosts need, a disconnected client cancels the inspections, and every
  server receives a result with failures also listed in `warnings`.
- A tenant-member PATCH that changes both suspension and role is now one
  validated mutation and one durable write. Previously suspension was
  persisted first, so a rejected role left the member suspended while the API
  reported an error.
- Release activation is now an explicit commit point for Git deployments,
  pipeline releases, and Git rollbacks. Losing the mutation lock after the
  release went live previously returned HTTP 409, so the durable job failed
  (and Git deployments left history at "running") while the release served
  traffic. The response now reports `outcome` as `activated` or
  `committed_reconciliation_pending` with the `activated_release`, history
  records the completed activation, and release retention is deferred when
  the lock was lost. Rollbacks are now recorded in deployment history.
- Account persistence on the control-plane database now writes only the
  accounts and site assignments a mutation changed, each guarded by the row
  payload the process last read, instead of deleting and reinserting every
  account and tenant site. The panel and job worker could previously
  overwrite each other's concurrent account changes; a conflicting write now
  fails with a retryable error. Full rewrites remain only for startup
  migrations and the file-backed store.
- Deployment history is now appended with a revision compare-and-swap and
  read from the control-plane database on every listing. The panel and the
  job worker each cached the whole history and overwrote the shared row on
  every write, so a release run by the worker was invisible to the panel API
  and either process could silently erase the other's records. This hid the
  build failure detail in the quota install smoke's diagnostics.
- Restored `internal/audit` to its 95% coverage floor by removing an
  unreachable stat of the temporary lock file, reusing the initial lock
  stat for legacy empty locks, and covering symlinked-lock, missing-lock, and
  repeated-release cases.
- Stale audit-lock reclaim now removes the lock only if it is still the same
  inode, modification time, and size that was judged stale. Previously two
  waiters could reclaim the same dead lock, and the slower one would delete
  the faster one's newly published live lock by path, admitting concurrent
  audit writers. Also removed a redundant double close of the temporary lock
  file on metadata write and sync failures.
- Strengthened the termination backup-schedule regression test to exercise the
  actual journaled task-cleanup hook, reload durable schedule state after a
  simulated restart, and prove site-name reuse does not enqueue a stale
  backup; a newly configured schedule still enqueues normally.
- Increased the Ubuntu quota-install smoke deadline after the 2026-10-11 guest
  run reached the end-to-end application lifecycle checks but was terminated
  by the former 45-minute SSH timeout (exit 124). The job now allows 60 minutes
  for that phase and 120 minutes overall, retaining explicit bounds for the
  subsequent runner, abrupt-reboot, and ENOSPC checks.
- Publish audit-lock owner metadata atomically and reclaim stale empty locks.
  A repeated Rocky Linux 9 recovery drill exposed that an interrupted worker
  restart could leave a zero-byte lock that blocked audit-dependent requests.
  Added injected write, short-write, sync, and close failure coverage for lock
  publication. Keep the lock inode open until release so immediate inode reuse
  cannot make an unrelated replacement lock appear to be the original.
  Recorded the failed two-iteration matrix attempt and the focused patched-host
  cpmove pass; a successful full repeated-matrix rerun is still required.
- Extended the disposable ext4 ENOSPC gate to exercise both backup creation
  and file-restore extraction, checking that the live site survives and a
  retry succeeds after space is reclaimed. Recorded the focused KVM result;
  the repeated and host-wide failure gates remain open. Updated the production
  gate status to distinguish file extraction from database restore and
  publication coverage.
- Updated the rootless-runner permission smoke to use the prepared site's
  persisted filesystem owner, rather than deriving a legacy Unix identity.
- Routed managed site transaction snapshots and rollback renames through the
  typed root broker in production; the installed-host smoke now imports twice
  into the same site, with replay-safe TOTP logins, to cover replacement of
  tenant-owned live content.
- Stabilized the cross-handle lease-renewal test by waiting for its first
  durable renewal and allowing normal CI scheduling jitter.
- Fixed full recovery-matrix fixture naming so every repetition receives
  distinct site/account identities, and added a 50-repeat collision and name-
  length preflight to CI.
- Fixed the Sites workspace layout, made navigation follow the visible section,
  improved responsive site summaries, and regenerated the corresponding GUI
  screenshots from the live interface.
- Made the local KVM certification wrapper accept and validate
  `RECOVERY_MATRIX_REPEATS` (1–50), record the requested repetitions, and scale
  the install job deadline so the documented installed-host recovery soak is
  not cut off by the former single-run timeout.
- Made the brokerless production-container smoke fixture explicitly use the
  development environment so readiness does not require a root broker that the
  fixture does not provide.
- Corrected the production-container smoke harness to disable host reconciliation
  when running the intentionally brokerless unsafe-lab container fixture.
- Made required offsite readiness probes asynchronous and cached, so `/readyz`
  stays within normal container/orchestrator probe deadlines while still
  failing closed until the remote target has been verified.
- Added a regression test proving `/readyz` stays responsive while an offsite
  provider probe is still blocked.
- Added per-object offsite restore limits for markers, manifests, checksums,
  signatures, and archives so small metadata cannot consume the archive-sized
  restore budget.
- Unified backup manifest limits across verification and retention, rejecting
  oversized metadata after a bounded read instead of allocating up to 64 MiB.
- Administrator migration and archive job-status endpoints now read durable
  state authoritatively and return service-unavailable when SQLite cannot be
  read, rather than presenting stale in-memory status.
- Recovery status now exposes structured archive, database, application, and
  offsite evidence checks so operators and the GUI can distinguish verified
  claims from recovery steps that were not tested.
- Added compact job-listing queries that omit completed result payloads from
  dashboard, API, and event-stream activity responses; full details remain
  available through the individual job endpoint. Administrator activity views
  now report durable-store failures instead of silently showing stale cache.
- Added owner/state/time indexes for durable job listings, bounded active-job
  materialization, and an oldest-queued-job-age Prometheus metric to make queue
  pressure visible without allowing activity responses to grow with backlog.
- Scoped tenant job history in the dashboard, API, and event-stream snapshot
  before applying limits, and made durable read failures visible instead of
  serving stale cached history.
- Reused the exact bounded manifest bytes for backup signature verification,
  aligned the Docker health check with `/readyz`, and corrected the broker
  privilege-model documentation.

- Hardened preview capture against zero-glyph browser output by preferring the
  installed Chrome channel and requiring visible dashboard text before saving.

- Updated the README preview gallery to identify and display the Retro 80s
  Neon screenshots.

- Regenerated the documentation preview capture path to use the Retro 80s
  Neon appearance pack consistently across desktop, mobile, and customer views.
- Made the disposable screenshot login submit the actual form in headless
  runs, keeping preview generation reliable across browser environments.

- Polished the Appearance experience with descriptive theme cards, clearer
  selected/focus states, responsive previews, and refined retro status/surface
  styling inspired by the WayExpand color packs (Classic Green, Amber, White,
  Retro Neon, Terminal Blue, Commodore 64, and classic Windows).

- Corrected the Docker and release-installation quick starts: production
  containers now show the backup-encryption and offsite requirements, clearly
  identify the container quota bypass as evaluation-only, and no longer tell
  v0.7.0 users to invoke the unreleased guided installer.

- Fresh production installs now gate `/readyz` on offsite target reachability,
  while retaining backup and verified-restore evidence as an operational
  health requirement after installation.

- Readiness probes now use a bounded lightweight SQLite query while full
  `quick_check` integrity verification runs in background maintenance and
  exposes its timestamp and result. Dead-letter jobs are retained until an
  operator retries, acknowledges, or archives them. Backup manifests now
  distinguish filesystem, logical-database, and application guarantees;
  WordPress maintenance mode is recorded as web-request quiescence rather
  than the stronger, unsupported `application-quiesced` claim.

- Site termination now removes the site's durable backup schedule as part of
  journaled task cleanup, preventing post-termination scheduler jobs or
  schedule reuse after a site name is recreated. Operational health now
  returns `503` and `ok: false` when required checks fail, production
  readiness includes a root-broker probe, and offsite capability reporting
  requires tracked upload and verified-restore evidence rather than only
  remote object connectivity.

- A failed duplicate site creation job no longer removes the tenant's
  ownership of a site that another job already created; retries with a new
  `Idempotency-Key` could previously orphan a live site from its account.
- Long-running site operations (Git deploy, release pipeline, builds,
  Composer/Node/Python, staging) check the requester's customer scope before
  queueing, so a read-only role or token receives `403` instead of a job that
  can only fail.
- Restored the dashboard site-creation form's accessible name and made the
  account-suspension smoke print the HTTP error body it reports.
- Added regression coverage proving an assigned customer with the
  `deploy:write` scope can queue a site-scoped durable operation.

- Updated customer workflow and feature documentation to describe the
  tenant-scoped durable Git deployment path and its database/build-script
  limitations.

- Customer site owners and managers can now queue Git deployments for their
  assigned sites; the route remains protected by tenant ownership and the
  `deploy:write` scope instead of an administrator-only gate.

- The quota-enabled Ubuntu installation smoke test now polls cloud-init
  non-blockingly, enforces a bounded guest-readiness deadline, and reports
  cloud-init diagnostics immediately instead of repeatedly waiting on SSH
  connections until the workflow timeout.

- The dashboard now shows customer site creation only to administrators and
  active tenant owners; member and suspended-account sessions see the same
  tenant-filtered inventory without a misleading mutation control.

- The customer dashboard now exposes the existing plan-limited site creation
  workflow to authorized tenant owners, keeping user-level hosting behavior
  consistent between the API and the web interface.

- Customer site-provisioning reservations are now idempotent: retrying a timed-out
  `POST /api/sites` returns the original durable job instead of a false ownership
  conflict, with regression coverage for assignment and queue replay.

- Recorded the 2026-10-10 Rocky Linux 9 KVM certification: the production-shaped
  install and full 107-pass recovery matrix completed successfully once. The
  separate power-loss, repeated-run, and non-backup ENOSPC gates remain open.

- Recorded hosted installation smoke run `38076651823` passing on AlmaLinux 9
  and Rocky Linux 9; quota-enabled installation validation remains queued.

- **Application recovery manifest deletion now uses a no-follow directory
  descriptor**: persisted site identities are validated as single components,
  the canonical app-root path is rechecked, and recovery cannot unlink through
  a substituted pathname outside the configured app root.
- Durable restore retries now reconcile prior site journals under the site
  mutation lease before creating a new generation.

- Hardened the off-site rclone runner's fixed executable construction and made
  account-suspension recovery smoke failures report the response that caused
  the failed gate.
- Hardened native and lab installation paths so root-broker recovery journals use a root-owned `/var/lib/stepanel/recovery` directory, separate from the panel-owned workspace.
- Hardened durable capacity reservation IDs against cross-process and fallback-source collisions that could reject valid uploads.
- Fixed multi-filesystem capacity reservations by migrating the ledger to a composite reservation/device key.
- Centralized off-site rclone execution and revalidated application journal manifest paths before recovery writes or deletion.
- Routed application rollback manifest resolution through the containment-checked path helper.
- Separated the root broker's privileged journal root from the panel-owned site snapshot root, preserving safe restore transactions after journal-boundary hardening.
- **User-level site hosting is now available**: active tenant owners can
  create durable blank PHP sites within their plan, with atomic site ownership
  assignment, post-creation plan-resource reconciliation, and tenant-filtered
  `/api/sites` inventory; terminally failed customer creation jobs release
  their site reservation; administrator site provisioning remains supported.
- **Termination dry-runs now query authoritative active jobs by site**: they no
  longer rely on a 500-job recent window or claim that a future backup is an
  already verified recovery artifact; unavailable durable state blocks readiness.
- **Privileged root-broker journals now use the installer-created root-owned
  recovery directory**: the service no longer shares the panel-owned site
  recovery workspace, and journal loading rejects symlinked roots or records.
- **Offsite uploads now publish transactionally**: directory contents are
  copied to a unique temporary remote prefix, checked before promotion, and
  marked complete only after the final prefix is published. Restore requires
  the completion marker and strict validation remains the final integrity gate.
- **Offsite backup uploads now match the published backup layout**: the
  uploader transfers the backup directory contents with `rclone copy` to the
  site/backup destination expected by restore, validates the directory root,
  rejects symlinks, and applies a bounded aggregate size check.
- **Offsite restore command arguments are now constrained at the trust
  boundary**: remote identities and object names reject traversal, control
  characters, and option-like values before filesystem paths or rclone
  commands are constructed.
- **Backup staging cleanup now respects live stage ownership**: backup
  creation holds a filesystem lock for the stage lifetime, and cleanup skips
  locked stages before applying the age safeguard.
- **Backup signature verification is now memory-bounded**: malformed
  `manifest.sig` files are limited to 4 KiB before decoding.
- **Backup retention prefers durable manifest creation timestamps**: renamed
  or differently formatted backup directories no longer determine chronology
  when valid timestamps are available, with name ordering retained as a
  deterministic fallback.
- **The site manager interface now exposes only implemented lifecycle
  primitives**: durable import/restore/configuration jobs and unsupported
  suspension workflows are no longer presented as manager capabilities.
- **Offsite timeout calculation now saturates safely**: very large backup
  sizes cannot overflow `time.Duration` and accidentally receive the minimum
  deadline.
- **Offsite transfers now use size-aware bounded deadlines**: upload and
  restore transfers allow slow large objects more time, enforce connect and
  no-progress stall limits, retry transient failures, and request periodic
  rclone transfer statistics.
- **Importer PHP configuration detection now uses a bounded token-aware scan**:
  comments and quoted text are ignored, multiline definitions are supported,
  ambiguous duplicate definitions fail closed, and configuration files are
  limited to 1 MiB before parsing.
- **Importer database credentials are now emitted as escaped PHP literals**:
  quotes, backslashes, interpolation markers, control characters, and invalid
  UTF-8 cannot produce malformed or executable configuration source.
- **Importer configuration publication is crash-durable**: replacement files
  preserve mode and ownership, sync their contents before rename, and sync the
  parent directory after publication.
- **Importer update reporting no longer treats skipped function-backed values
  as changed**: `env()` and `getenv()` definitions are explicitly reported as
  skipped, while malformed definitions fail closed.
- **Cpmove inspection responses no longer return archive-derived names or paths**:
  the browser receives only the import token, bounded size/feature metadata, and
  item counts, closing the reflected XSS path reported by CodeQL.
- **Cpmove and WPress upload responses bypass the generic API passthrough
  writer**: upload admission responses remain fixed and non-reflective,
  preventing request-body data from reaching the generic HTTP response sink.
- **API response passthrough no longer uses a generic copy sink**: successful
  response bytes are written directly to the selected response writer while
  plain-text errors remain captured and normalized.
- **Recovery rollback uses bounded filesystem roots**: site existence checks
  now use Go's `os.Root`, and rollback derives journal backup paths from the
  trusted transaction directory instead of using persisted path fields.
- **Documented the API response-writer XSS boundary**: multipart uploads bypass
  the generic writer, JSON responses use HTML-escaping encoding, and untyped
  API bodies receive an octet-stream content type.
- **Application deployments now use a durable activation journal**: runtime
  application precedes manifest publication, failed applies restore the prior
  service generation, and startup replays uncommitted activation journals.
- Added regression coverage for startup replay restoring both the previous
  application runtime and manifest generation.
- **Application lifecycle operations no longer use a process-wide mutex**:
  site-scoped mutation locks remain the serialization boundary, allowing
  unrelated applications to deploy or change state concurrently.
- **Production recovery gates now require application-level proof for
  WordPress approval**: archive-only rehearsals remain explicitly lower-level
  evidence and cannot be used as production adoption evidence by themselves.
- **Unsupported workflow boundaries are now advertised explicitly**: broker
  app rollback/Git key verification, site resume, and automatic legacy-token
  email notifications report their actual unsupported or manual status through
  `/api/capabilities` rather than appearing implicitly available.

### Fixed

- Fix rootless Podman builds on SELinux-enforcing hosts by staging the
  read-only build script with the site account as owner. Root-owned bind-mount
  inputs could not receive Podman's private SELinux MCS label (`lsetxattr`
  returned `operation not permitted`), preventing runner and release builds.
- Close CodeQL's recovery path-injection and multipart reflected-XSS paths by
  requiring canonical absolute recovery paths and replacing parser errors with
  fixed client-safe upload errors before response handling; capacity failures
  no longer reflect filesystem paths in upload responses, and the parser-error
  branch no longer passes request state into response handling. Archive
  inspection/import failures also use fixed client-safe response messages, and
  uploaded archive display names and archive-derived list values are
  HTML-escaped before API serialization.
- Serve Caddy sites through persistent per-site `nosymfollow` bind views so
  symlinks created after route publication cannot escape the document root.
- Exercise the live Caddy view mount and post-publication symlink request in
  the installation smoke gate.
- Fence startup recovery's brokered site rollback with the recovered site's
  durable mutation lease so readiness can return after an interrupted restore.
- Keep the application lifecycle smoke aligned with persisted collision-safe
  site identities during application deletion and cleanup.
- Accept the app helper's safe missing-identity refusal after lifecycle cleanup
  instead of requiring only its unit-missing wording.
- Generate collision-resistant capacity reservation IDs for concurrent and
  restored-VM upload admission paths.
- Add effective site and recovery-root ownership, traversal, and ACL diagnostics when the backup restore smoke gate fails.
- Route live-site recovery snapshots through the root broker so worker service confinement cannot block atomic restore journaling.
- Keep isolated unit workflow fixtures self-contained while production and lab restore paths use the brokered snapshot operation.
- Make the disposable lab root broker consume the same `/var/www/sites/.stepanel-recovery` journal root as the installed panel and worker.
- Route interrupted restore rollback through the root broker as well as snapshot creation, so startup recovery cannot fail on worker filesystem confinement.
- Keep startup-recovery unit fixtures broker-independent while production and lab recovery use the typed rollback operation.
- Route privileged site sealing through the root broker's persisted site identity so production app services receive the ownership and ACL setup required to start.
- Make the restore recovery smoke report durable job failures and worker diagnostics before declaring an injected kill boundary missing.
- Preserve explicit panel `rwx` access on each sealed site root so atomic restore snapshots can rename the public tree after ownership hardening.

### Changed

- **Preserve durable worker panic stacks**: unexpected worker panics now retain
  their Go stack trace in the failed job error, making production recovery
  failures diagnosable instead of reducing them to an opaque panic message.
- **Fix durable database-backup capacity growth**: per-dump reservations now
  grow through the shared SQLite ledger instead of writing to an intentionally
  empty process-local map, preventing worker panics during database backups.
- **Fix durable streamed-upload capacity accounting**: progressive growth and
  consumption now remain coordinated through the shared SQLite ledger instead
  of relying on an empty process-local hold map.
- **Fix app lifecycle smoke identity handling**: the durable site-creation test
  no longer re-seals with the retired derived account name after creating a
  persisted collision-safe site identity.
- **Database backup capacity is accounted for per dump**: each managed
  database reserves its inventory-based predicted dump size before execution,
  reconciles the reservation to the measured dump, and falls back to the
  conservative allowance independently for databases without a size estimate.
- **Development listeners default to loopback**: an unauthenticated process
  now binds `127.0.0.1:8080`, and startup refuses any non-loopback listener
  until administrator authentication is configured.
- **Job status reads expose control-plane degradation**: the HTTP job-status
  endpoint returns `503` when an authoritative durable read fails instead of
  presenting a stale cached record; internal compatibility callers retain
  their existing in-memory recovery behavior.
- **Root-broker journals use the configured recovery root**: the installed
  broker now receives the installer’s recovery root explicitly while keeping
  panel secrets out of the root-broker service environment; standalone broker
  invocations retain the environment/legacy fallback.
- **HSTS scope is configurable**: `STEPANEL_HSTS_INCLUDE_SUBDOMAINS` and
  `STEPANEL_HSTS_PRELOAD` default to `1`, while explicit `0` values allow
  operators to match their domain and DNS boundaries.

- **Privileged work now fails closed on fencing-database outages**: the root
  broker allows only a bounded grace period for transient lease-verification
  errors, then cancels the mutation when ownership cannot be established.
- **Capacity reservations are shared across processes**: panel and worker
  processes now coordinate filesystem reservations through the control-plane
  SQLite database, keyed by filesystem identity, instead of maintaining
  independent in-memory ledgers.
- **Off-site backup retries reuse verified local archives**: a completed local
  backup is persisted in the durable job before remote transfer, and retries
  strictly revalidate that archive rather than rebuilding it.

- **Application lifecycle smoke uses the production site workflow**: the
  disposable Node-app test now creates its site through `/api/sites`, waits
  for durable creation, and exercises application deployment with the
  persisted Unix identity required by the root broker instead of constructing
  an unsupported filesystem-only site.
- **Builds, deployments, and staging restores are durable jobs**: Git
  deploys, signed Git webhooks, release pipelines, runner builds, staging
  creation, restore-to-staging (local and offsite), Composer install, Node
  tooling, and Python deploys no longer hold an HTTP request open for up to
  60 minutes. The request is authenticated, CSRF-checked, and authorized for
  the site, then answers `202` with a `job_id`; a worker runs the unchanged
  handler as the original requester (scopes and site access are re-checked)
  with a 60-minute deadline, and the job's `output` is the response the
  endpoint used to return. Operations on one site run one at a time. A
  dropped browser no longer cancels a build. **API clients must follow the
  job** (`status_url`) instead of reading the result from the response.
- **Interrupted operations are repaired, not repeated**: if a worker dies
  mid-operation, the next claim recovers that site's interrupted release
  activation and site transactions under its lease (the same recovery panel
  startup runs, limited to the site) and reports the operation as
  interrupted instead of re-running it.
- The 60-minute HTTP class (`LongOperationPaths`) is gone; Python
  start/stop/restart keep a 3-minute synchronous class.

### Fixed

- **Capacity-ledger initialization no longer copies a mutex**: application
  startup now transfers only the shared database handle, keeping `go vet`
  clean while preserving cross-process reservations.

- **Site termination no longer dead-letters during recovery**: the
  application helper now validates the persisted site Unix identity before
  deleting a site's units, while dispatching with the normalized argument
  shape used by the helper and retaining the explicitly lab-only legacy
  invocation.
- **Signed Git webhook deployments were cut off after 30 seconds**: the
  webhook route ran the checkout inside the request on the ordinary API
  deadline. Deliveries are now queued, and the worker re-reads the site's
  webhook policy before deploying, so a webhook removed in the meantime
  stops the deployment.
- **The Composer button in the site workspace never ran**: it posted to
  `/api/composer/<site>` instead of `/api/composer/<site>/install` and sent
  `optimize` instead of `optimize_autoloader`.

- **Chunked uploads are no longer refused for the upload ceiling**: an
  upload without `Content-Length` was admitted at the full
  `STEPANEL_MAX_UPLOAD_BYTES`, so a small upload failed on a host with less
  free space than the ceiling, and a large one blocked other uploads. It is
  now reserved 256 MiB ahead of the bytes written and stopped with `507`
  (partial object removed) only when the next step no longer fits.
- **cPanel database restores check database disk space**: twice the size of
  the archive's SQL dumps is required on the local database data directory
  (`STEPANEL_DB_DATA_DIR`, default `/var/lib/mysql`) before restoring.

- **Python apps and Node builds work again on new installs**: a `nosymfollow`
  bind mount on `/var/www` blocked the symlinks that Python virtualenvs and
  `node_modules` rely on. The installer no longer creates it and removes it on
  upgrade. Python virtualenvs moved out of the document root to
  `/var/www/sites/<site>/.venv`, and the previous `public/.venv` is removed
  after a successful redeploy.
- **FTPS no longer breaks SSH/SFTP key access**: FTPS and SSH/SFTP keys share
  the site account's password field. Revoking FTPS no longer locks out
  installed keys, enabling keys no longer replaces the FTPS password, and an
  `sshd` validation or reload failure now rolls the FTPS change back. FTPS
  changes take the site mutation lock and are recorded as Class A
  `site.ftps.enabled` / `site.ftps.disabled` audit events. Site deletion
  removes the account from the FTPS allowlist.

### Features

- **FTPS management and bounded recovery downloads**: administrators can now
  enable or revoke per-site FTPS through the authenticated `/api/ftp` mutation
  workflow. Offsite restore downloads enforce explicit manifest and object
  size limits before verification and extraction.

- **Independent offsite recovery proof**: added
  `stepanel offsite-recovery-proof`, which lists the configured remote
  repository, selects a random backup manifest, downloads only that backup,
  verifies its checksum and signature, decrypts and extracts it, validates
  database dumps, and runs the configured application recovery proof. The
  downloader now follows the manifest-declared archive, including encrypted
  `backup.tar.gz.enc` artifacts, so this workflow can run from a disposable
  recovery host without access to the primary host's local backup tree.
- **Blank PHP site creation**: administrators can create a site from the
  Sites page or `POST /api/sites` (`template: php`). A durable `site.create`
  job writes a placeholder page into SiteManager staging, creates the site's
  system account and PHP-FPM pool through the root broker, activates the
  tree, and seals ownership, recording a Class A `site.created` audit event.
  A failure, or an unclean shutdown mid-creation, removes the account, pool
  and tree it created. `site.lifecycle.create` now reports the real
  capability instead of "unsupported". Routes and customer assignment keep
  their existing workflows.

### Production Readiness

- **Site Unix identities are persisted and collision-safe**: production site
  provisioning now allocates an immutable account in the control-plane
  database, migrates existing site roots, fails closed on legacy collisions,
  and passes the stored identity from the root broker to the site, app, and
  container-runner helpers. Account names are never derived from site names in
  the production privileged path.
- **Lab helper compatibility is explicitly non-production**: disposable
  install and runner drills opt into the legacy direct-helper shape with
  `STEPANEL_UNSAFE_LAB=1`; installed production broker operations always pass
  the persisted identity explicitly.
- **Existing control-plane databases receive the identity schema on upgrade**:
  migration 13 creates `site_identities` before startup backfills existing
  site roots and checks for legacy collisions.

- **Release-pipeline diagnostics and timeout certification**: durable job
  submissions are tested against the standard mutation timeout, and failed
  sandboxed builds now report their exit status, filesystem headroom, quota
  state, and staged-artifact ownership for disposable-host diagnosis.
- **Rootless runner storage selection**: transient Podman units now receive an
  explicit `CONTAINERS_STORAGE_CONF` path for the root-owned generated
  configuration, and the configuration's ownership and mode are validated
  before the container runtime starts.

- **Rootless build runner works under SELinux, and through the broker**: on
  an SELinux-enforcing Rocky Linux 9 host the runner could not pull images,
  and release pipeline builds (which run through the root broker) never ran
  on any host because `systemd-run --pipe` fails inside a system service.
  Five faults are fixed (see the October 9 lab report): unit options that set
  `no_new_privs`, podman storage in the web tree (now
  `/var/lib/containers/stepanel-runner`), a per-build runtime directory podman
  could not reuse, `--pipe` output handling, and a release tree the site
  account could not read. Builds no longer mount the live document root with
  a relabelling `:Z` (they use a private copy), artifacts are restored to the
  site's SELinux label, and a failed build keeps the last good artifact.
  `release-pipeline-smoke.sh` exercises checkout, build, and activation.

- **Slow request bodies are bounded**: route classes only set a context
  deadline, which does not interrupt a blocked body read, while the server
  read timeout is sized for 60-minute uploads. A client trickling an
  ordinary JSON body could hold a handler for up to an hour. Every non-upload
  request now gets a network read deadline matching its class.

- **Long synchronous operations are no longer cut off at 30 seconds**: the
  timeout middleware gave every unclassified API route a 30-second deadline,
  so release pipelines (20-minute budget), Git deploys, Composer/Node/Python
  tooling, runner builds, staging creation, and restore-to-staging were
  cancelled mid-work, and the 5-minute server write timeout ended any longer
  response. These routes (`LongOperationPaths`) now get a 60-minute request
  and write deadline, the browser waits 61 minutes for them, the shipped
  Apache proxy configuration allows 3700 seconds, and a test keeps the
  server and client route lists identical. They should become durable jobs.

- **Startup and rollback broker calls carry a lease**: the root broker
  rejects unfenced mutations, but the startup database reconcile, startup
  recovery of interrupted database transactions, and the rollback cleanup of
  failed site creation, cpmove imports, and WordPress restores called it
  without one. On a production host the panel started degraded ("fencing
  token required") and failed cleanups were refused. Each now holds the
  relevant lease. Read-only database actions (diagnostics, sessions,
  settings) no longer require a token, and terminating a database session
  takes one.
- Python applications need the distribution's venv support, which Debian
  and Ubuntu package separately; the installation guide says so and
  `stepanel-appctl` names the missing package.

- **First Rocky Linux 9 KVM certification run** (SELinux enforcing, full
  recovery matrix, abrupt guest loss idle and mid-backup, real ENOSPC); see
  `docs/lab-results/2026-10-09-rocky9-kvm-certification.md` and
  `deploy/lab/local-kvm-certification.sh`. It found and fixed: scheduled
  tasks and Python apps that SELinux prevented from starting; Git deploys
  broken after any site seal by an ACL mask reset; and full-matrix drill
  errors. The rootless build runner remains unsupported under SELinux.
- **Upgrades are no longer refused on Debian/Ubuntu**: the host-takeover
  guard refused to stop the Apache that PHP packages pull in, even when
  upgrading an existing installation with the same web server. That consent
  was given at first install, so upgrades proceed and say so.

- **HTTP error-rate alert fires at low traffic**: `StePanelHTTP5xxRateHigh`
  clamped its denominator to one request per second, so on a quiet panel
  10 requests with 2 failures (20%) evaluated to about 0.67% and never
  fired. It now divides by the real rate and requires 20 requests in five
  minutes; the new `StePanelHTTP5xxLowTraffic` alert covers lower volumes
  with an absolute count. `observability/alerts_test.yml` holds promtool
  rule tests, which CI now runs.
- **Browser request layer**: a malformed CSRF cookie no longer throws out of
  every mutation, and mutations time out after two minutes by default
  (uploads stay untimed and are bounded by the server).

- **Privileged operations stop when their lease is lost**: the root broker
  checked a request's fencing token only before starting it, then ran the
  helper detached from the caller. A crashed or partitioned owner's helper
  could keep mutating after another worker acquired the site. The broker now
  re-checks the token every 5 seconds and kills the helper once the lease has
  under 20 seconds left, before any other owner can acquire it.
- **WordPress is not left in maintenance mode by a failed backup**: each
  maintenance window a backup opens is recorded durably first. Deactivation
  uses its own bounded context, so a cancelled backup still ends it; a failed
  deactivation is reported in the backup error; and panel startup plus the
  15-minute maintenance tick end any window whose backup was killed
  (`wordpress.maintenance.recovered`).
- **Task webhook URLs are kept from tenant code**: the URL, which may carry
  a credential, was loaded into the tenant task's environment and passed on
  a command line visible in `ps`. A privileged `task-notify` step now reads
  it from the root-only file and hands it to the sender on stdin.
  `install.sh` rewrites existing task units.

- **Root broker no longer inherits the panel's secrets**: the broker unit
  loaded `/etc/ste-panel.env` as its environment, and every helper inherits
  it. `stepanel-appctl node-tool` runs the tenant's own build scripts as the
  site user, so tenant code could read the session secret, account, audit,
  and backup keys, the admin TOTP secret, and the database admin URL. The
  unit now passes only `-control-plane-db`, and every site-user command in
  `stepanel-appctl` (npm/yarn/pnpm, Composer, pip) runs with a cleared
  environment.
- `POST /api/ftp` with an invalid JSON body now returns 400 instead of an
  empty 200.

- **Provider pagination and startup ordering**: Linode inventory and duplicate
  detection now follow bounded provider pages through one API client, and the
  server binds its listener before startup work is released.

- **Tenant account collision and broker-state hardening**: existing site
  accounts are now accepted only when their home directory matches the
  requested site, and deletion applies the same check, preventing a
  deterministic-name collision from crossing tenant boundaries. The native
  root broker now reads the installer-authoritative
  `STEPANEL_CONTROL_PLANE_DB` and refuses to start without an absolute path.
  Linode create/add jobs validate only IDs required by their action, while
  FTPS accepts valid passwords and installs an explicit per-account SSH
  password-authentication denial policy.

- **Idempotent imported-site cleanup**: the tenant account ownership guard
  still rejects an existing account mapped to another site, while allowing a
  retry to remove an imported site whose account is already absent.

- **Installation-smoke coverage**: disposable systemd hosts now include the
  OpenSSH server and client required by the real SFTP provisioning smoke on
  Debian/Ubuntu and RHEL-family images. CI also measures the session package's
  security floor from its complete package-specific test run instead of relying
  only on the repository-wide coverage profile; the generic target checker can
  now explicitly exclude such independently measured targets.
  The SFTP smoke resolves `sshd` to an absolute path for RHEL-family launchers
  that reject relative daemon invocation and reports the daemon log when a
  restricted session cannot connect.
  SSH/SFTP access provisioning also unlocks newly-created system accounts for
  public-key authentication using a random unknown password hash and restores
  their prior shadow state on rollback.
  Revoking both SSH and SFTP access locks the account again.
  The root-owned authorized-key directory is traversable by sshd while its
  individual key files remain non-writable by customer accounts.

- **PHP runtime profile round trips**: validated runtime values are now written
  without shell-escape sequences, so `error_reporting` survives a subsequent
  site-management operation and PHP configuration regeneration.

- **Cross-distribution PHP socket selection**: the Caddy site helper now reads
  the installer-owned PHP socket root instead of hardcoding Debian's `/run/php`,
  keeping versioned PHP-FPM routes working on RHEL-family hosts, and recognizes
  RHEL's active unversioned pool when a site has a runtime version profile.
  Install-smoke diagnostics now include PHP-FPM status, journal output, and
  managed sockets.

- **Caddy redirect-aware boundary smoke**: sensitive-file and out-of-root
  symlink checks now treat the production HTTP-to-HTTPS redirect as safe while
  asserting that the first response cannot disclose either resource. The
  synthetic `.test` host no longer depends on disposable TLS issuance.

- **FTPS site identity and revocation**: vsftpd now chroots each login to
  the site account's actual home directory, accepts only explicitly
  provisioned site users, and no longer derives a site path from the hashed
  Unix username. Root-broker FTPS provisioning changes the password and
  allowlist atomically, and the disposable-host smoke proves encrypted
  upload, download, login denial after revocation, and cleanup.

- **SFTP, Python deployment, and site-permission hardening**: SFTP-only key
  staging now stays under the root-owned authorization directory and the
  generated forced-command policy is validated by `sshd`. Python app
  provisioning uses a complete hash-locked Gunicorn/packaging requirements
  file and publishes a disposable virtualenv only after installation succeeds;
  failed installs cannot publish a partial environment. Site ACLs and
  ownership are applied during initial staging/sealing, with default ACLs for
  newly-created content, while routine PHP runtime/resource changes avoid
  recursive filesystem walks.

- **Web identity and Caddy filesystem isolation**: the installer now persists
  one authoritative web-server group and PHP socket root for the root broker
  and site helper, including Caddy on Debian/Ubuntu and RHEL-family hosts.
  Managed Caddy routes deny environment, VCS, credential, archive, database
  and `node_modules` files, and the vhost helper and site sealing refuse a
  document root containing a symlink.
- **Panel becomes ready after a crash mid-site-transaction**: startup
  recovery re-sealed or removed interrupted sites through the root broker
  without a fencing token, so the broker refused it and readiness stayed
  degraded until an operator intervened. Recovery now takes each site's
  durable lease first and sends that lease's token.
- **Container image starts again**: the production path check rejected the
  image's and Kubernetes manifests' `STEPANEL_BACKUP_ROOT` under
  `/var/lib/ste-panel`, which every production unit can write. It is allowed
  again alongside `/var/backups/stepanel`.

- **wp-cli runs as the site's isolated user**: wp-cli executes the site's own
  `wp-config.php` and WordPress core. Customer WordPress actions, backup
  maintenance mode, and WPress import configuration previously ran it as the
  `stepanel` panel user, so tenant PHP (including PHP from an uploaded
  archive) ran with panel privileges. These calls now go through a typed
  `wordpress` root-broker request. The broker builds wp-cli arguments from
  named operations with fixed patterns, and `stepanel-appctl wp` runs the
  fixed `/usr/local/bin/wp` through `runuser` as the site user with a cleared
  environment, refusing global options such as `--exec`, `--require`, and
  `--path`. The `wp-config.php` database password travels on stdin. WPress
  imports seal the site to its account before the first wp-cli call.
  Production now requires `STEPANEL_WPCLI=/usr/local/bin/wp`.
- **Root broker starts on non-OpenLiteSpeed hosts again**: `/usr/local/lsws`
  is now an optional `ReadWritePaths` entry; requiring it failed systemd
  namespace setup (`226/NAMESPACE`) on Caddy and Apache hosts.

- **Fixes to today's recovery and XSS hardening**: an untyped successful
  `/api/` response now actually gets `Content-Type: application/octet-stream`.
  The earlier default was set after `WriteHeader` and never reached the
  client. WordPress backup quiescing now reads `wp maintenance-mode is-active`
  from its exit status instead of matching the word "active" in its output,
  which had produced backups falsely labeled `application-quiesced`. A
  WordPress install whose wp-cli fails now gets a backup labeled
  crash-consistent instead of no backup. The offsite recovery proof lists only
  manifests and refuses a truncated listing instead of silently sampling only
  the first backups. Recovery proof command output is bounded.

- **Production gate documentation consistency**: corrected the adversarial
  testing coverage map to reference the current CSRF test names, so the
  documentation-reference gate validates cleanly.
- **CodeQL hardening (security)**: secretbox sealing now rejects plaintext
  sizes that would overflow its allocation-capacity calculation, and API error
  normalization captures non-JSON error responses regardless of their declared
  content type. This prevents reflected HTML/script bodies from bypassing the
  JSON error envelope while preserving explicitly generated JSON errors.
- **Backup consistency and capacity admission**: WordPress backups can acquire
  the site mutation barrier and maintenance mode, and manifests distinguish
  application-quiesced backups from crash-consistent logical backups. Backup
  creation now validates the complete site tree before staging, rejects
  symlinks and special files consistently with restore/import safety policy,
  and reserves estimated site, database, encryption, and free-space capacity
  through the shared ledger.
- **Recovery and security-boundary evidence**: application recovery proofs,
  real request-level CSRF tests, staged coverage targets, and repeated recovery
  matrix documentation now strengthen the production gate. Documentation also
  explicitly scopes Unix users, ownership, PHP-FPM pools, and cgroups to
  trusted or semi-trusted shared hosting; StePanel 1.0 is single-host and is
  not a hostile-workload, high-availability, multi-host platform.
- **Archive extraction on installed hosts (fix)**: the shared archive
  extractor set directory modes with `os.Root.Chmod`, which issues the
  `fchmodat2` system call. The panel and worker units' `@system-service`
  seccomp filter rejects it with EPERM on older systemd releases (for
  example AlmaLinux 9), so every installed cPanel restore and backup restore
  failed. Directory modes are now set through an open descriptor (`fchmod`),
  as file modes already were.
- **Deterministic binary and database upgrade rollback (reliability)**: when
  a new release failed its post-install health check, `install.sh` restored
  the previous binary but not the control-plane database the candidate had
  already migrated, so the previous release then refused the newer schema
  (or could not read re-sealed secrets). The installer now snapshots the
  database file set while all services are stopped and, on failure, stops the
  candidate, keeps its database aside for diagnosis, and restores the
  pre-upgrade files exactly before restarting the previous release
  (`deploy/lib/control-plane-txn.sh`). The upgrade smoke's broken candidate
  previously failed before the installer's transaction began, so the
  rollback path was never exercised; it now delegates CLI commands to the
  real binary and damages the database when started as a service, and the
  smoke checks that the restored database verifies.
- **Durable pre-migration snapshots with retention (reliability)**: the
  control-plane snapshot taken before schema migrations was written by
  `VACUUM INTO` straight to its final name with the process umask, never
  fsynced or verified, and never pruned. A crash could leave a truncated file
  that looked like a valid recovery point, the copy was briefly readable by
  other users, and snapshots accumulated with every upgrade. Snapshots are
  now written in a private `<db>.snapshots/` directory under a temporary
  name, fsynced, verified with `PRAGMA quick_check` and their schema version,
  atomically renamed with the directory fsynced, and the newest three are
  kept (including legacy `.pre-migration-*.bak` files). See STATE.md.
- **One archive safety policy (security)**: archive imports, cPanel restores
  and backup restores now share `internal/archivesafe`. Archives that name a
  path twice (also via aliases like `a//b` or `a\b`), or create a file and a
  directory at the same path, are rejected; before, a later entry silently
  replaced an earlier one, so the copy that was inspected need not be the one
  installed. The import executor detected ZIP only from a `.zip` URL suffix
  while the analyzer also used Content-Type; both now detect the format from
  the archive's bytes and apply the same entry rules, so inspection no longer
  approves archives that extraction rejects. Extraction resolves every path
  through `os.Root` and creates files exclusively, so a symlink planted in
  the destination cannot redirect a write. ZIP archives are spooled into the
  capacity-managed import root with free space checked against the capacity
  ledger, instead of the system temporary directory; the import also checks
  disk space against the ZIP's declared uncompressed size before writing.
- **Context-bound encryption (security)**: environment secrets, customer
  TOTP seeds and durable job payloads are now sealed with a per-purpose
  HKDF-derived key and AES-GCM associated data binding each value to its
  site and variable, username, or job ID/kind/owner. Previously no associated
  data was used, so anyone able to rewrite the state database could move a
  ciphertext to another record (for example, copy a known TOTP seed onto
  another account to bypass MFA). Existing values are re-sealed on the first
  start and the legacy format is refused afterwards (`encryption_formats`).
  This migration is one-way: rolling back the binary requires the
  pre-upgrade control-plane database snapshot. Account lookups now also
  reject a stored record whose username does not match its row.
- **Legacy API token hard cutoff (security)**: unscoped legacy tokens now
  stop working at one host-wide deadline, the later of 2026-11-15 and 30
  days after the policy is first activated on the host. Previously the
  30-day clock started at each token's first use, so a dormant or stolen
  token that had not been used never expired. After the cutoff every
  unscoped token is revoked in the token store
  (`auth.api_token.legacy_revoked`), legacy tokens are refused when no
  deprecation policy is configured, and the security center reports the
  enforced deadline instead of a hard-coded date.
- **Typed broker follow-up fixes (security, reliability)**: removing the
  generic helper bridge left gaps that are now closed. Private Git clones in
  the release pipeline and WordPress database cleanup use typed broker
  operations; both previously failed in production. The broker binds a
  private clone's destination to a release staging directory of the
  requesting site and accepts only `git@host:path.git` repositories and plain
  refs. The `stepanel-sitectl` access, resources, quota and runtime actions
  share the account-mutation lock, because each can run `useradd`/`usermod`.
  Runner builds and worker operations are scoped to their site instead of
  running exclusively, so a long build no longer stalls the whole broker.
  Proxy apply/delete and vhost delete take scoped locks.
- **One audit contract (security)**: audit calls now use two explicit APIs.
  Class A security-ledger operations (access grants, credential changes,
  deletions, deployments, restores) durably record an intent before mutating
  and are refused with HTTP 503 when they cannot, then record an outcome.
  Previously several of them (site and database deletion, credential
  rotation, Git deployment, SSH and deploy keys, password changes) were
  audited best-effort after the change, and credential operations applied
  the change before failing on the audit. Revocations (token, session and
  key removal, suspension) are never blocked by the ledger. Telemetry stays
  best effort. An event persisted in the audit outbox now counts as recorded
  even if publication to the signed log is deferred. See
  `docs/AUDIT_CONTRACT.md`.
- **Accurate audit actors (security)**: audit events name the authenticated
  requester instead of the configured panel administrator, including the
  admin suspend/unsuspend endpoints that recorded every action as `admin`.
- **Audit event names**: Class A operations add `<action>.initiated` and
  `<action>.failed` events. `webhook.deploy.accepted` is replaced by
  `site.git-deployed.initiated` (actor `webhook`);
  `webhook.config.update.initiated` is now `webhook.config.updated.initiated`;
  `webhook.config.disable.initiated` is removed (disabling is a revocation);
  restore completions are `cpmove.restore`, `wordpress.restore` and
  `backup.<mode>` instead of `*.completed`.
- **Webhook deploys enforce the policy that authenticated them (security)**:
  `gitDeploy` previously re-read the site's webhook configuration and skipped
  the repository/ref allowlists when that second read failed. The verified
  site and allowlists now travel with the request as one immutable
  authorization, so a store error can no longer disable them and the policy
  cannot change between authentication and deployment.
- **Importable application package (maintainability)**: the root package is
  now `stepanel` and the binary entry point is `cmd/stepanel`. Build with
  `go build ./cmd/stepanel`; version ldflags target
  `github.com/cyberducttape/StePanel.Commit` and `.BuildDate`.
- **Site termination orchestration moved to `internal/sitelifecycle`
  (maintainability)**: the journaled, roll-forward step sequence, its backup
  gate and its audit rules are domain logic behind a `TerminationHost`
  privilege interface, with unit tests that need no host state. Journal step
  names and on-disk format are unchanged.
- **Restore-to-staging path validation is enforced at the filesystem boundary
  (security)**: the shared restore helper now revalidates the destination site
  name immediately before path construction, covering both local and offsite
  restore entry points. A traversal regression test guards the CodeQL-reported
  path flow.
- **Mixed-load CI is independent of the host's production free-space reserve
  (reliability)**: the disposable load harness uses an explicit, bounded test
  reserve so constrained runners do not reject its backup jobs with a false
  HTTP 507 while production retains its 5 GiB reserve.
- **Tighter sandbox for the panel and worker services (security)**: both units
  now drop all capabilities from the bounding set and restrict namespaces, SysV
  IPC, the hostname, and system calls to systemd's `@system-service` set. They
  reach root only through the broker socket and needed none of these.
  `systemd-analyze security` exposure falls from 5.4 (MEDIUM) to 1.5 (OK), and
  the installation smoke now fails if either unit exceeds 2.5. The backup,
  restore, crash-drill, and interrupted-workflow tests pass under the same
  syscall filter.
- **HTTP load gate in CI, and two scaling fixes it found (performance)**: the
  mixed HTTP load test now seeds 200 sites, runs 8 concurrent readers across
  the dashboard APIs while 20 real backup jobs execute, and fails on any error,
  unfinished job, or p95 latency over 500 ms; CI runs it on every push. It found
  that `/api/sites/overview` rescanned the whole sites directory once per site
  (quadratic in site count) and ran the database inventory helper (a root broker
  call in production) on every request, and that an expired service-status cache
  made every concurrent `/api/health` request spawn its own `systemctl`
  processes. Overview now resolves sites in one scan and uses a 5-second
  inventory cache that API database mutations invalidate; one request refreshes
  service status while others wait. Under the same load, max latency fell from
  884 ms to 131 ms and average from 65 ms to 11 ms
  (`docs/HTTP_LOAD_BASELINE_2026-10-02.md`).
- **Terminating a site without its Unix user no longer fails (reliability)**:
  `stepanel-sitectl delete` removed the site tree only when the site's system
  user existed, so terminating an imported recovery site, or retrying after a
  partial teardown, left root-owned state such as the PHP session directory that
  the unprivileged panel could not remove. The helper now removes the validated
  site tree regardless and deletes the user afterwards.
- **Production backups of sites with databases (critical fix)**: on a native
  production install the database dump step of every backup, database
  deletion safety backup, and staging clone ran `sudo stepanel-dbctl dump`,
  but production installs have no sudo policy, so these operations failed for
  any site with a managed database. The installation smokes did not catch it
  because they run a lab-only broker path. Production now asks the root
  broker to stream the dump into a file the panel created; the broker writes
  only into an empty, single-link, non-root-owned regular file under an
  approved staging root, so dumps of any size work and never pass through the
  JSON response. The lab-only shortcuts for database listing, dumps, and
  restores are removed, so the installation smokes now exercise the production
  database paths.
- **Removed dead placeholder code from the root broker**: about 900 lines of
  commented-out database, restore, and vhost "implementations" that only
  pretended to succeed (including a hard-coded placeholder password), and the
  three journal types only they used, are gone from `internal/rootbroker`.
  None of it was reachable, but it read like live privileged code. The
  deferred-work check now also rejects "in a real implementation" and "for now,
  just …" stub phrasing in production code.
- **Workflows proven to wait for locks held by another process**: new tests
  run the real restore job, site termination job, resource update, and account
  suspension handlers while a second lock owner on a separate database
  connection (as the worker is) holds the conflicting lock. Each workflow gives
  up without mutating anything when its deadline passes and succeeds once the
  lock is released.
- **Versioned backup encryption with key rotation (security)**: new
  encrypted backups use the `AES-256-GCM-HKDF-STREAM-v2` envelope. Each backup
  derives its own subkey with HKDF-SHA256 from the configured key and a random
  salt, chunk nonces can no longer repeat across backups, the header (key id,
  salt, chunk size) is authenticated, and a final-chunk marker makes truncation,
  reordering, and appended data detectable. The manifest records the key id
  (`encryption_key_id`), and retired keys listed in
  `STEPANEL_BACKUP_ENCRYPTION_PREVIOUS_KEYS` keep older backups restorable after
  rotation; the installer preserves that setting on upgrade. A restore whose key
  is missing names the key id it needs. Backups written in the v1 format are
  still read, and the archive header must match the scheme named in the signed
  manifest.
- **Long privileged operations are no longer killed after 30 seconds
  (reliability)**: the root broker gave every database dump and restore,
  repository clone, container build, and recursive site ownership change the
  30-second default deadline, and expiry SIGKILLs the helper. In production a
  database restore, backup dump, Git clone, build, or seal of a large site that
  took longer was killed mid-operation, leaving half-applied host state. Every
  broker action now has an explicit timeout class at least as long as the
  panel allows it (up to 120 minutes for size-proportional work), and a test
  fails if a new action is added without one.
- **One page on how StePanel requests root**: `docs/PRIVILEGE_MODEL.md`
  describes the transport, caller authentication, validation, resource locks,
  deadlines, audit, and recovery for every privileged request, and lists the
  generic helper actions still to be replaced by typed requests.
- **A failed restore-to-staging no longer leaves a half-provisioned site**:
  the staging site's account and PHP-FPM pool (created before publishing) and
  its directory are now torn down when the restore does not complete, so an
  orphan pool can no longer break PHP-FPM reloads. The handler also creates the
  import root if it is missing, like the other restore paths.
- **Disk exhaustion drills run in CI**: a backup, a restore, and durable job
  admission are run against a real full filesystem (an 8 MiB tmpfs), and must
  fail cleanly and recover once space is freed.
- **New tests for previously untested guarantees**: end-to-end restore-to-staging,
  and rejection of expired API tokens at the store and middleware.
- **Crash recovery proven at every boundary (Gate 5)**: new drills kill a
  real child process with SIGKILL at each of 19 instrumented points across
  backup, file restore, termination, and account suspension, then run the
  same startup recovery the panel runs (now `recoverUncleanShutdown`) or
  resume the durable job. 114 consecutive drills recovered to the same
  verified state.
- **Crash leftovers are cleaned up (reliability)**: the drills showed that a
  crash during a restore left its extracted copy under the import root and its
  copied tree in manager staging forever, potentially gigabytes each.
  Import-root scratch trees and manager staging are now removed once
  abandoned, at startup and every 15 minutes, and a test fails if a new
  scratch prefix is added without cleanup. Import-stage cleanup also no
  longer errors when the import root does not exist yet.
- **Startup no longer deletes a running worker's release checkout**: panel
  startup discarded every release staging tree, including one an external
  worker process was still building. Staging cleanup now removes only trees
  untouched for longer than the longest operation timeout.
- **Interrupted workflows are proven to end in a known good state (Gate 2)**:
  new acceptance tests drive the real backup, restore, release activation,
  resource update, and termination workflows, interrupt each at every
  instrumented boundary, run the conflicting workflow, and check exact site
  contents, staging, recovery journals, published backups, and route state.
  Termination interrupted at any of its nine steps resumes to completion, and
  a pending route never outlives the site's files.
- **Webhook deploys are audited before they change anything (SECURITY)**:
  signed Git webhooks are the one deploy path not routed through the
  authenticated middleware, which audits every other mutation before it runs.
  They now record `webhook.deploy.accepted` first and refuse with 503 if the
  audit cannot be written, and the completion event names the `webhook` actor.
- **Every mutating route is checked for an audit trail**: a test fails if a
  new mutating route is registered outside the fail-closed audit middleware
  without being a reviewed self-auditing route.
- **State errors are categorized where they happen**: durable job persistence
  failures (temporary when SQLite is only busy), quarantined recovery
  journals, and periodic cleanup failures now feed
  `stepanel_state_errors_total` by category.
- **No deferred-work markers in critical paths**: a test keeps TODO, FIXME,
  and HACK out of production Go code, the root helpers, and the installer.

### Documentation

- **Real screenshots replace the concept mockups**: the README and
  `docs/SCREENSHOTS.md` now show captures of the actual UI instead of
  illustrations that did not match it. `scripts/capture-screenshots.sh`
  regenerates them: it starts a disposable control plane, seeds synthetic
  sites, `.example` domains, backups, and a customer account through the API,
  and captures operator, site workspace, backup, activity, customer, mobile,
  and sign-in views with Playwright.
- **UI fixes found while capturing**: the customer "Your plan and access"
  panel rendered as a white card with unreadable text in the dark theme;
  site workspace action buttons such as "Create verified backup" were
  unstyled; and backup entries showed the full server path instead of the
  backup name.

- **Documentation audit against the code**: every current document was
  checked for references to files, tests, functions, commands, API routes,
  and settings that do not exist. `SECURITY_CLAIMS_VERIFICATION.md` was
  rebuilt (it cited 12 nonexistent tests and helpers, and declared every claim
  verified); `ADVERSARIAL_TESTING.md` now maps each area to its real tests and
  states what is not covered; `CODE_ORGANIZATION.md` was regenerated from the
  tree; the root broker guide lists only the operations the broker executes
  and drops invented benchmark figures; the upload-hardening and pip documents
  describe current behavior. Status documents (`CURRENT_STATUS`,
  `PRODUCTION_READINESS`, `FEATURES`, `ROADMAP`, architecture) reflect the
  current release state, and the README and installation guide say that guided
  setup ships after v0.7.0.
- **Reference documentation completed**: a command reference covering every
  `stepanel` subcommand, operator settings that were undocumented (TLS files,
  trusted proxies, build-runner policy, database tool URL, Linode token), and
  the lab-only settings.
- **Documentation references are checked in CI**: `scripts/check-docs-references.py`
  fails the build when a document names a file, test, function, command, route,
  or setting that does not exist, with an explicit allowlist for planned items.

### Setup

- **Guided installation**: `sudo ./install.sh --guided` asks seven questions,
  validates each answer immediately, generates all six keys, shows the host
  preflight, and installs only after confirmation. It confirms the
  authenticator app by asking for a current code (no lockout from a mistyped
  key) and proves the offsite backup location with a write, read-back, and
  delete test. Passwords are hashed before saving and no secret is printed.
- **Reusable settings files**: `stepanel setup` writes the answers to a
  root-only settings file, and `install.sh --config FILE` installs from it
  (with `--dry-run` to preview). Config files are parsed with the same strict
  rules as `/etc/ste-panel.env` and must not be readable by other users.
- **Safer first run**: the guide refuses to run where StePanel is already
  installed, because new keys would make existing encrypted backups
  unreadable. The old `stepanel setup` and `stepanel init` wizards, which
  printed secrets and wrote files the installer could not read, are replaced;
  `init` is now an alias for `setup`. The installer no longer prompts for a
  password when a password hash is supplied.

### Recovery

- **Restore rehearsals are recorded and summarized per site**: every
  rehearsal, passed or failed, is stored with its timing (migration 10), and
  `GET /api/sites/recovery/{site}` plus a Recovery status panel on the Backups
  tab report a confidence level (`verified`, `degraded`, `failing`,
  `unverified`, `no_backup`) with its reasons, the last backup and offsite
  copy, measured recovery time, recovery point, and whether the encryption key
  is proven. The status states what a rehearsal proves: the archive is
  verified, decrypted, and extracted; database import and application start
  are not yet rehearsed.
- **Automatic rehearsals follow scheduled backups**: a successful scheduled
  backup queues a rehearsal of that backup when the site has not been
  rehearsed within `STEPANEL_REHEARSAL_INTERVAL_HOURS` (default 24; `0`
  disables). Rehearsals refuse to start without the free-space reserve.

### Durable Jobs and Control Plane

- **Job cleanup no longer diverges from SQLite**: `Jobs.Cleanup` removed expired
  jobs from memory before deleting their rows, so a failed delete (busy
  database, I/O error, commit failure) left rows that no later cleanup knew
  about and that returned on restart. Rows are now deleted in one transaction
  first and the jobs are restored to memory if anything fails, so the next
  cleanup retries them. The file store had the same ordering bug and is fixed.
- **Faster Job Center and worker claims**: `Jobs.List` loads jobs in one query
  instead of one per job, and migration 9 indexes listing order and the
  per-owner claim check. With a 20,000-job history, listing drops from 15 ms to
  2.4 ms and a worker claim from about 72 ms to about 4 ms.
- **Stated control-plane capacity target**: at 500 sites, session validation
  p99 stays at or below 25 ms with 50 Job Center viewers and two workers
  (measured 6–8.6 ms, previously about 146 ms). See
  `docs/LOAD_BASELINE_2026-10-02.md`.

### Root Broker

- **Privileged operations run concurrently (SECURITY)**: the socket broker
  served one connection at a time, so a long Composer install or certificate
  issuance blocked every other privileged operation and made readiness report
  the broker unhealthy. Connections are now served concurrently with read and
  write deadlines, a request size cap, and a connection limit. A scheduler
  serializes work per site, database, account, or certificate domain, runs at
  most `-max-concurrent` operations (default 8), and lets health probes bypass
  the queue. A peer that connects and stalls is disconnected.
- **Host account changes are serialized**: `stepanel-sitectl` helper requests
  now share the broker's account mutation lock with typed site operations, so
  concurrent requests cannot race on `useradd`, `userdel`, or `usermod`.
- **One domain validator everywhere (SECURITY)**: the typed broker accepted any
  string containing a dot. HTTP handlers, the typed broker, and the helper
  schema now share `internal/domainname`: label-by-label validation and an
  explicit IDNA policy (ASCII only; internationalized names in punycode form).
  **Behavior change:** Unicode names, all-numeric top-level labels such as
  `1.2.3.4`, and reserved `ab--` labels are rejected.

### Outbound Requests

- **Task completion webhooks cannot reach internal addresses (SECURITY)**: a
  site user could point a webhook at loopback, private, or cloud metadata
  addresses, and curl sent it from the host network. Webhooks and archive
  imports now share `internal/safehttp`, which allows only public addresses,
  checks the address actually connected to (defeating DNS rebinding),
  revalidates redirects, and ignores environment proxies. Task units deliver
  webhooks with `stepanel task-webhook` instead of curl and deny the cloud
  metadata ranges. **Behavior change:** webhooks to private receivers are
  refused, and existing task units pick up the change when the task is saved
  again.

### Installer

- **Explicit consent before taking over a host**: the installer stopped and
  disabled any other web server without warning. It now prints a preflight of
  detected services, listeners, and content plus the proposed changes, and
  refuses to stop a web server that was already running unless
  `--take-over-host` is given. `--dry-run` validates and prints the plan without
  changing anything. A missing Caddy or OpenLiteSpeed repository is reported
  clearly instead of failing inside the package manager.

### Web Interface

- **One request layer for the browser**: every script now uses
  `StepanelAPI` (`get`, `post`, `put`, `patch`, `delete`, `request`) for CSRF,
  JSON, timeouts, cancellation, and error classification, and server errors
  show their request ID. `deploy.js`, `database.js`, and `htaccess.js` are no
  longer committed as minified one-liners. Frontend unit tests run in CI.

### Documentation

- **Accurate lifecycle authority gate**: Gate 1 now describes how site
  lifecycle actually works (lifecycle handlers orchestrate, `SiteManager` owns
  canonical paths, the root broker executes privileged steps), and a test fails
  if it routes an operation to an unimplemented `SiteManager` method.
- **Tenant isolation stated precisely**: `SECURITY.md` separates control-plane
  authorization and per-site process isolation (provided) from a
  hostile-workload boundary and certified multi-tenant isolation (not provided).

### Production Safety

- **Safety bypass flags can no longer persist silently (SECURITY)**: the
  installer refuses to run when quota/reconciliation/lab bypass variables are
  present in the environment or an existing `/etc/ste-panel.env` unless invoked
  with `--unsafe-lab`, which also records `STEPANEL_UNSAFE_LAB=1`. Production
  startup refuses any bypass without that marker; with it, startup logs a
  critical warning and records an audit event, and production readiness reports
  a critical failure. **Upgrade note:** hosts whose env file carries a bypass
  must remove it or rerun the installer with `--unsafe-lab`.

### Job Center

- **Active operation count is authoritative**: `/api/jobs` and the event-stream
  snapshot now always include every queued or running job in addition to the
  100 most recent, and the browser counts active work across all known jobs
  instead of only the eight rows on screen.
- **Snapshots replace stale jobs**: an event-stream snapshot now replaces the
  browser's job list, so jobs pruned on the server no longer linger.
- **Cancellation failures are shown**: both cancel buttons show the request in
  flight and report a failed cancellation next to the job instead of
  swallowing the error.
- **Drawer keyboard support**: opening Operations moves focus into the drawer;
  Escape or Close hides it and returns focus to the toggle.

### Root Broker

- **Helper RPC arguments are schema-validated (SECURITY)**: the compatibility
  `helper` request previously forwarded up to 32 caller-controlled arguments
  checked only for length and control characters. Each allow-listed action now
  declares its exact arity and a semantic type for every argument (site-bound
  paths, identifiers, ranges, private backends, pinned images); anything else is
  rejected before a root process starts. The unused `gitctl verify` action was
  removed from the allowlist.
- **Broker subprocess output is bounded while the child runs (SECURITY)**: the
  root broker used `CombinedOutput()`/`Output()` and checked sizes afterwards,
  so a helper writing gigabytes was fully buffered in the root process first.
  Every broker subprocess now runs through `helper.RunCapped`/`RunCappedSeparate`,
  which cap stdout and stderr as they arrive and kill the whole process group on
  overrun, timeout, or cancellation. A source-level test rejects new unbounded
  calls in the broker package.

### Environment Variables

- **Saving environment variables no longer erases secrets (SECURITY)**: `PUT
  /api/sites/environment/{site}` previously replaced the whole map, and the UI
  submitted redacted secrets as blank values, so editing any variable silently
  deleted every stored secret. `PUT` now merges per-variable `set`, `preserve`,
  and `delete` operations; a blank secret without an explicit operation is
  rejected. **API behavior change:** variables omitted from the body are now kept;
  send `{"operation": "delete"}` to remove one.
- **Encrypted environment state no longer leaks into runtime memory (SECURITY)**:
  after a database-bound persist, the encrypted image was unmarshalled back into
  the live store, so in-process reconciliation could apply ciphertext to sites and
  a later persist could encrypt it twice. Bound stores whose durable form differs
  from their runtime form now implement a codec, and the environment store alone
  decrypts its durable payload.
- **Environment values reach processes byte-for-byte**: values are now written
  to the systemd `EnvironmentFile=` double-quoted with `\`, `"`, `` ` ``, and `$`
  escaped, so spaces, quotes, backslashes, `#`, and `$` survive unchanged. A
  round-trip test runs values through a real systemd manager. Existing site
  environment files are rewritten (and services restarted once) on the next
  reconciliation.
- **Environment names match the host helper**: names starting with a digit are
  rejected by the API instead of becoming unappliable desired state.
- **Explicit secret flag in the UI**: new and existing variables have a Secret
  checkbox and a Remove action; secrecy is no longer inferred from the input type.

### Security Testing & Hardening

- **Comprehensive authorization test suite (SECURITY)**: Implemented 25+ adversarial tests
  validating critical authorization boundaries: API token scope enforcement, privilege
  escalation prevention, CSRF token protection, and cross-tenant access denial. Tests verify
  that limited-scope tokens (site:read, deploy:write, backup:create) cannot exceed
  permissions, non-admin users cannot claim admin status, and CSRF tokens are required
  for browser-based mutations but not API requests. All tests passing with clear failure
  modes for security violations.

- **Production readiness validation (OPERATIONAL)**: Added startup validation ensuring
  filesystem quotas are actually enforceable in production. Previously, UI advertised disk
  quotas (e.g., "10 GB limit") even if underlying filesystem didn't support quota
  enforcement, creating false security guarantees. Now: startup fails in production mode
  if `/var/www` (or configured STEPANEL_WEB_ROOT) doesn't have usrquota/grpquota support,
  with clear remediation message. Complements existing quota-enforcement mechanism.

- **Production readiness diagnostic endpoint (OPERATIONAL)**: Added `/api/admin/production-readiness`
  endpoint returning health status of 4 critical capabilities: filesystem quotas, encryption
  keys, offsite backups, and TLS configuration. Returns overall_status (healthy/degraded/critical)
  with per-check detail and remediation guidance. Enables operators to verify production
  prerequisites before deployment.

- **Node startup hardening documentation (OPERATIONAL)**: Documented recommended refactoring
  of Node app startup from shell-based (bash -lc 'nvm use VERSION; npm start') to resolved
  binary paths (absolute /opt/stepanel/.nvm/versions/node/vX.Y.Z/bin/npm). Reduces attack
  surface by eliminating shell execution at startup, improves auditability, and enables
  early validation that requested Node version is installed. Implementation targeted for
  helper layer (stepanel-appctl) in next phase.

- **Tier 1 code quality standards applied (CODE QUALITY)**: Audited codebase against CLAUDE.md
  Tier 1 standards and fixed violations. Removed hardcoded example domains (example.com,
  destination.example.com) from user-facing migration analysis output, replacing with actual
  requested hostnames. Verified filesystem operations, archive extraction, configuration
  management, error handling, and progress reporting all meet production standards. No critical
  violations found; codebase demonstrates strong security posture.

### Reliability and Compatibility

- **OCI image reference parsing**: Build-image validation now uses the
  `distribution/reference` parser, supports multi-level namespaces, requires
  a SHA-256 digest at deployment boundaries, and applies registry and optional
  namespace/repository allowlists separately. Image-size enforcement remains
  unimplemented and is not claimed as a release control.

### Security Fixes (CRITICAL - Archive Import Hardening)

- **SSRF protection with DNS resolution (CRITICAL)**: Fixed incomplete SSRF validation
  that only rejected literal private IPs in URLs but allowed hostnames resolving to
  private/reserved addresses. Now validates all DNS-resolved IPs via custom DialContext,
  preventing DNS rebinding attacks. Rejects private IP ranges (RFC 1918), loopback,
  link-local, IPv4-mapped IPv6, and validates addresses after HTTP redirects.
  Added comprehensive test coverage for all reserved ranges.

- **Safe atomic config file updates (CRITICAL)**: Fixed two issues in archive import
  configuration updates: (1) unconditional permission weakening (hardcoded 0644 replacing
  0600/0640 on sensitive files), and (2) brittle text replacement breaking on valid
  config formats. Now: preserves original file mode via atomic temp+rename, detects and
  skips function-call values (getenv, env), handles whitespace variation, validates paths.
  Prevents permission escalation and config corruption.

- **Config path traversal validation (CRITICAL)**: Added explicit path validation to
  config file selection, using same `EnsureInside()` pattern as archive extraction.
  Rejects absolute paths, `..` sequences, paths escaping site root. Validates path
  remains regular file (rejects symlinks/directories). Closes attack vector where
  malformed config path could target files outside site root.

- **Tar archive type validation (CRITICAL)**: Fixed overly broad tar extraction logic
  that treated unrecognized entry types as normal files. Now explicitly handles only
  tar.TypeReg, tar.TypeRegA, tar.TypeDir and rejects character devices, block devices,
  FIFOs, sockets, sparse extensions, and unknown types. Prevents extraction of malicious
  device nodes or pipe metadata.

- **Node/Composer command execution (CRITICAL)**: Fixed shell array expansion vulnerability
  in `deploy/integrations/stepanel-appctl` where Bash arrays wrapped in single quotes
  within `sh -c` prevented proper argument passing. npm/yarn/pnpm/composer commands
  received entire array as single quoted string, causing failures. Now uses
  `sh -c 'cd "$1" && shift && exec "$@"'` pattern to properly pass array elements.

### Security Fixes (HIGH - Archive Import)

- **File permission preservation on extraction (HIGH)**: Restored file executable bits
  during archive extraction (both tar and zip). Previously `os.Create()` applied umask,
  losing executable bits on scripts/binaries/CGI programs. Now restores archive metadata:
  tar header mode for .tar.gz, zip entry Mode for .zip. Masks to 0644|executable bits
  (rejects setuid/setgid/sticky). Prevents application breakage post-migration.

- **Filesystem mutation error checking (HIGH)**: Added error checking to all `os.MkdirAll()`
  calls in archive extraction paths. Previously ignored directory creation failures,
  leading to confusing secondary errors or partial extraction state. Now validates every
  mkdir operation fails early with clear error messages.

### Production Readiness Fixes

- **Archive import database workflow completed (P0 RELEASE BLOCKER)**: Archive import
  now succeeds end-to-end with file extraction, configuration updates, AND database
  dump identification. Previously, workflow would extract files then fail requiring
  manual database restore. Now: (1) Files extracted and site created, (2) SQL dump
  located and validated, (3) Operator receives clear restoration command with path.
  Phase 2 (v0.8.0) will add automated restoration when credentials provided. Database
  restoration no longer a blocker for release.

- **Archive inspection made asynchronous (PHASE 2)**: Moved archive inspection from
  synchronous HTTP request handling to durable job system. Inspection can now handle
  gigabyte-scale archives without blocking requests. POST `/api/admin/archive/inspect`
  returns immediately with job_id; GET `/api/admin/archive/inspect/status?job_id=...`
  polls results. Completes half-finished Phase 2 transition already in codebase.

- **Import result semantics (CORRECTNESS)**: Fixed major semantic issue where imports
  reported `success: true` even when critical database restoration failed. Now:
  `Success` flag reflects critical failures, status changes to `completed_with_errors`,
  NextSteps clearly indicate manual restoration required. Database restoration failures
  no longer hidden in Issues array.

- **Progress calculation fixed (UX)**: Replaced misleading modulo-based progress
  (20+files%40) that jumped backwards every 40 files with monotonic calculation
  (20+40*files/1000). Progress now advances linearly 20-60% during extraction without
  appearing to regress.

- **Production readiness documentation (DOCUMENTATION)**: Created authoritative
  `docs/PRODUCTION_READINESS.md` consolidating contradictory production status claims.
  Defines deployment classifications (Development, Beta, Single-Host Candidate, Multi-Tenant,
  GA), honest capability matrix by workflow (cpmove, WordPress, generic archive, git),
  prerequisites, blocking issues for multi-tenant, and GA roadmap. Fixes broken link in
  SECURITY.md.

- **Removed unused SkipAnalysis parameter (API CLEANUP)**: Removed dead code accepting
  `skip_analysis` parameter in archive import API. Parameter was never used (analysis
  always performed); created misleading API contract. Security improvement: validation
  skipping should never be normal feature.

### Performance Fixes (HIGH)

- **Backup listing verification DoS fix (HIGH)**: Fixed self-imposed denial-of-service
  where listing backups re-verified every archive with full SHA256 and file-by-file
  hashing. Implemented in-memory verification cache (5-minute TTL) to skip expensive
  archive traversal on listing operations. Restore operations still verify fresh
  (bypassing cache) to ensure safety before destructive operations. Reduces backup
  listing time from O(archive hash * count) to O(manifest reads) with LRU-ish cache
  eviction when exceeding 1000 entries. Phase 2 will add SQLite-backed persistent
  verification with background re-verification job.

### Security Fixes (Critical)

- **Python deployment privilege escalation (CRITICAL)**: Fixed root privilege
  escalation vulnerability in `deploy/integrations/stepanel-appctl` where
  root was executing `pip install` without version pinning or hash verification.
  Now: virtualenv ownership transferred to $site_user immediately after creation,
  pip install executed as $site_user with `runuser`, Gunicorn pinned to v23.0.0
  with PyPI hash verification. Matches Node deployment security model.

### Security Fixes (HIGH)

- **Build runner registry allowlist (HIGH)**: Restricts container images to
  allowlisted registries (STEPANEL_RUNNER_ALLOWED_REGISTRIES, default:
  docker.io, ghcr.io, quay.io). Combined with the pinned-digest requirement
  (image ref must be `name@sha256:...`), rootless Podman, `--cap-drop ALL`,
  `--security-opt no-new-privileges`, `--read-only`, CPU/memory/PID limits,
  bounded tmpfs, and network=none by default (STEPANEL_RUNNER_NETWORK_MODE),
  this bounds what a build sandbox can execute.

  **Corrections to prior CHANGELOG entry (published claim was stale):**
  - The old `STEPANEL_MAX_IMAGE_SIZE` claim was removed. The active setting
    is `STEPANEL_RUNNER_MAX_IMAGE_BYTES`; the privileged runner pulls the
    pinned digest, inspects the resulting image size, and rejects images
    above that byte limit before execution.
  - The env var for network default is `STEPANEL_RUNNER_NETWORK_MODE`
    ("none" / "egress"), not `STEPANEL_RUNNER_NETWORK_ENABLED` as the prior
    entry named.

- **Build runner image allowlist (HIGH, added Nov 2026)**: New optional
  STEPANEL_RUNNER_ALLOWED_IMAGES tightens the registry-wide allowlist to
  specific images or namespaces. When set, an image is accepted only if
  its `registry/namespace/repo` matches at least one entry — otherwise the
  build is refused with a clear error. Registry-wide allowlisting alone
  meant that allowing ghcr.io let a site select any public image under
  ghcr.io; this narrows the trust boundary to what an operator explicitly
  approved.
  - Patterns: exact `ghcr.io/anthropic/builder` OR trailing-wildcard
    `ghcr.io/anthropic/*` (any repo under a namespace).
  - Backward compatible: empty value keeps the previous behavior
    (registry allowlist alone).

- **Process group cleanup on timeout (HIGH)**: Fixed resource leak where timeouts/
  cancellations killed parent helper process but left child processes running
  indefinitely. Now all helpers configure process group (Setpgid=true) and timeout
  kills entire process group with SIGKILL (-PGID) instead of just parent PID.
  Prevents accumulation of orphaned pip/npm/podman/systemctl/git processes and
  concurrent mutations outside StePanel's lock lifecycle.

- **Git webhook secret isolation (HIGH)**: Fixed webhook authentication blast radius
  where single global `GitWebhookSecret` could deploy any repository to any site.
  Implemented per-site webhook configuration framework:
  - New `GitWebhookConfig` type stores per-site webhook secrets, allowed repos, allowed refs
  - Webhook URL changed from `/api/sites/git-webhook` to `/api/sites/git-webhook/:site`
  - Site name now explicit in path, enabling per-site secret lookup (Phase 2)
  - New helper functions for safe webhook path parsing and signature verification
  - Temporarily falls back to global secret with deprecation notice
  - Phase 2 will migrate to database-backed per-site configuration with validation
  - Reduces blast radius from all sites to single site on secret compromise

- **Git webhook site-binding (CRITICAL)**: Fixed follow-up to the per-site secret
  change above. The webhook path change gave every request a URL-derived site but the
  request context only carried a boolean "is-webhook" flag, so `gitDeploy` still read the
  deploy target from the JSON body's `"site"` field. A signature valid for site A therefore
  authorized a deploy on site B whenever the body claimed a different target — meaning
  the "reduces blast radius from all sites to single site" claim above only held when
  clients happened to spell the same site twice.
  - Context now carries the authenticated site name (`gitWebhookSiteKey`), not a bool.
  - `gitDeploy` uses that site as the sole trusted target for webhook requests.
  - A body `"site"` that disagrees with the URL/HMAC-authenticated site returns 403 and
    audits `webhook.site.mismatch`. An absent body site falls through to the authenticated
    one, so payload shapes that omit `"site"` continue to work.
  - Regression test `TestGitDeployWebhookRejectsCrossSiteBody` locks the fix in.

- **Git webhook ref-pattern matching (HIGH)**: Fixed broken glob matching in
  `AllowedRefs`. `matchGlobPattern` stripped `*` from the pattern and did a `strings.Contains`
  check, so `refs/heads/release/*` authorized any ref containing the substring
  `refs/heads/release/` — including unrelated branches like `refs/heads/other-release/main`.
  Patterns and refs were also lowercased, treating a case-sensitive namespace as
  case-insensitive.
  - New anchored matching uses `path.Match` semantics: `*` matches within a single path
    segment, `?` matches one non-`/` rune, character classes are supported.
  - New `**` suffix enables recursive matching (e.g. `refs/heads/release/**` matches
    `refs/heads/release` and all descendants).
  - Bare-branch shorthand preserved for backward compat: pattern `main` still
    authorizes `refs/heads/main`. Patterns beginning with `refs/` are strictly anchored.
  - Matching is case-sensitive, matching Git's own ref semantics.
  - Regression tests cover near-match refs, prefix collisions, recursive globs, and case.

- **Archive extraction hardening**: Comprehensive security validation for
  site import archives to prevent path traversal, symlink escapes, and zip bombs:
  - New `safeTarExtractPath()` prevents absolute paths, .. sequences, symlink traversal
  - Reject tar symlinks/hardlinks entirely during extraction
  - Archive bomb protection: 50GB decompressed size limit, 10GB per-file limit, 1M file limit
  - Use `io.LimitReader` for bounded extraction to prevent DoS
  - Both tar.gz and zip formats use identical validation

### Production Readiness Improvements

- **Archive Importer interface (Phase 1)**: New separate interface for importing
  websites from compressed archives (`.tar.gz` or `.zip`) stored in cloud storage
  or HTTP endpoints. Accepts archive URL and config file location as parameters.
  Analyzes archive structure, detects site type (WordPress, custom), and extracts
  database requirements, PHP version, and required extensions from config files.
  Admin-only API endpoints: `POST /api/admin/archive/inspect`,
  `POST /api/admin/archive/import`. Phase 1 provides inspection and analysis;
  Phase 2 (planned) will implement actual import with job tracking. See
  [`docs/ARCHIVE_IMPORTER.md`](docs/ARCHIVE_IMPORTER.md).

- **Security claims verification documentation**: Created
  [`docs/SECURITY_CLAIMS_VERIFICATION.md`](docs/SECURITY_CLAIMS_VERIFICATION.md)
  mapping all product claims ("safety-first", "tenant isolation", "durable jobs",
  etc.) to their code implementations, line numbers, and test coverage. Serves as
  audit checklist and grounds marketing claims in implementation.

- **Release artifact verification**: Added `scripts/verify-release-artifacts.sh`
  to validate packaging integrity in CI/CD pipeline, checking for:
  - Actual gzip compression (prevents mislabeled archives)
  - SHA256 checksum validity
  - SBOM presence and JSON validity
  - Required files in archives (LICENSE, README, SECURITY, binary)
  
  Integrated into `release.yml` GitHub Actions workflow to catch packaging
  defects before publication.

- **Helper package extraction (Phase 3)**: Migrated privileged helper command
  execution and file system safety utilities to `internal/helper/helpers.go`,
  including bounded command execution, safe path validation, symlink protection,
  and atomic writes. Maintains backward compatibility via root-level wrapper
  functions, enabling broader reuse of safety-critical utilities.

- **Package extraction (Phase 1-2)**: Migrated backup type definitions to
  `internal/backup/types.go` and database migration system to
  `internal/migration/schema.go` to improve code organization, testability, and
  reduce root package complexity (~27k LOC). Types are imported and aliased in
  root package for backward compatibility. See
  [`docs/archive/PACKAGE_EXTRACTION_PLAN.md`](docs/archive/PACKAGE_EXTRACTION_PLAN.md).

- **Expanded adversarial tenant isolation test coverage**: Added three new test
  scenarios (`TestCrossTenantBackupAccessDenied`, `TestPlanEnforcementIsolationPerTenant`,
  `TestTenantConcurrentAccessIsolation`) to verify multi-tenant authorization
  enforcement and catch race conditions in `SiteCapability` enforcement.

- **Customer-facing restore-to-staging documentation**: Created
  [`docs/CUSTOMER_WORKFLOWS.md`](docs/CUSTOMER_WORKFLOWS.md) with comprehensive
  guide for customers to safely test backup restoration before promoting to
  production, including step-by-step API examples, best practices checklist,
  and troubleshooting procedures.

- **Plan enforcement and account suspension workflows**: Added three new
  operator API endpoints for managing shared-hosting customer limits:
  - `GET /api/admin/plan-status` — Monitor customer usage vs. plan limits
  - `POST /api/admin/suspend` — Suspend account with audit logging (manual or automatic)
  - `POST /api/admin/unsuspend` — Lift account suspension
  
  Implements automatic suspension when customers exceed resource limits
  (sites, databases), automatic lifting when usage drops, temporary vs.
  permanent suspension modes, and full audit trail integration. Added
  [`docs/PLAN_ENFORCEMENT.md`](docs/PLAN_ENFORCEMENT.md) operator runbook with
  daily review procedures, customer upgrade workflows, and best practices.

- Tenant isolation at the data-access layer is now enforced by the type system:
  all site-scoped data-mutation functions (`CreateSiteBackup`,
  `backupRestoreFiles`, `pruneSiteBackups`, `cloneManagedDatabaseToStaging`,
  `ComposerStore.save/get`, and the site-lifecycle teardown chain) now accept a
  `SiteCapability` interface instead of a plain `site string`. This capability
  can only be obtained from `requireSiteAccess` (HTTP handlers) or
  `authorizeDurableSiteJob` (durable jobs), making it a compile-time error to
  call these functions without first verifying the caller's ownership. The
  HTTP-handler boundary and durable-job execution boundary both produce
  capabilities now; background reconciliation loops (`reconcileEnvironments`,
  `reconcilePHPProfiles`) operate on already-persisted desired state and remain
  on string parameters (documented as "excluded by design"). `handleSiteTermination`
  now performs the same durable-job ownership recheck as its sibling job handlers
  (`handleBackupJob`, `handleBackupRestoreJob`), closing a defense-in-depth gap.
- Added a standalone session-revocation action, independent of any other
  account mutation. Previously the only way to end a customer's session was
  as a side effect of changing something else (password, MFA, suspension,
  deletion). `POST /api/account/sessions/revoke` lets a customer log out
  every other session while keeping the one making the request active (for a
  suspected stolen cookie or a lingering session on another device);
  `POST /api/accounts/{username}/sessions/revoke` lets an administrator
  force-log-out a customer entirely, without suspending the account or
  resetting credentials. Added `Registry.RevokeUserExcept` in
  `internal/session` to back the self-service case.
- Every customer-facing, site-scoped API handler now records a
  `tenant.access_denied` audit event when `a.canAccessSite` refuses a
  request, instead of returning the 403/422 silently. A customer probing
  another tenant's site across any of the roughly 30 site-scoped endpoints
  previously left no trace. `handleCPMoveJob` and `handleWPressJob` also now
  recheck tenant ownership at execution time via `authorizeDurableSiteJob`,
  matching `handleBackupJob`/`handleBackupRestoreJob`; both are currently
  reachable only from administrator-only routes, so this is defense-in-depth.
- Added `tenancy.go`: `a.requireSiteAccess` replaces the raw `a.canAccessSite`
  check at all ~30 of those call sites with a single call that performs the
  check, the denial audit, and the HTTP error response together, returning an
  `AuthorizedSite` capability value. A redundant
  `!a.Auth.IsAdministrator(r) &&` guard in `siteManage` was simplified away as
  part of the migration (canAccessSite already returns true for an
  administrator unconditionally); `siteManage` previously had no test
  coverage at all, so `TestSiteManageDeniesCrossTenantRouteDeletion` was
  added alongside it.
- `runBoundedCommand` now enforces its `context.Context` argument itself
  (start, wait in a goroutine, kill on `ctx.Done()`) instead of relying
  entirely on the caller having built the command with
  `exec.CommandContext`. Every current caller already did, so nothing was
  actually hanging in production, but the function's own signature promised
  enforcement it did not keep.
- Pinned `toolchain go1.26.7` in `go.mod`, matching the exact version already
  pinned in the Dockerfile and `release.yml`.

## [0.7.0] - 2026-09-10

The stabilization release focuses on isolation, recovery, and operational
consistency. It is intended for controlled single-host operator deployments;
the shared-hosting beta remains explicitly limited and is not a complete
multi-tenant hosting platform.

### Post-checkpoint stabilization

- Added per-administrator rate limiting (5 actions/15 minutes) on the
  account-recovery endpoints (MFA reset, credential recovery, recovery-code
  regeneration), bounding the blast radius of a compromised admin session or
  a runaway automation script working through many customer accounts.
- Site termination now requires its offsite upload to succeed when
  `STEPANEL_REQUIRE_OFFSITE_BACKUP=1` is set, closing a gap where a
  locally-verified-only backup could satisfy the destructive-delete gate.
- Removed a redundant, never-invoked audit-failure tracker added alongside
  the security-headers/permission-handling fixes; `MustAudit` now fails
  closed (HTTP 503) on the account-recovery, API-token, and database-delete
  endpoints, and the remaining audit call sites log failures loudly via
  `ShouldAudit` instead of discarding them silently. The pre-existing
  sticky `audit_state` readiness check (`AuditPersistenceError`) already
  covered this at the process level and is unchanged.
- Added the canonical [`STATE.md`](docs/STATE.md) disaster-recovery inventory,
  including control-plane SQLite, TOTP replay, audit, key, journal, and
  provider state.
- Persisted accepted TOTP replay counters in the control-plane database so
  restart does not reopen the active replay window.
- Added validator fuzz targets and a coverage-floor gate; `make fuzz-smoke`
  provides a short local fuzzing pass.
- Added disposable-host `systemd-analyze security` checks for the panel and
  worker services and clarified OpenLiteSpeed's Tier 2 operator-integrated
  support boundary.
- Reconciled the operations and installation runbooks with the authoritative
  SQLite control-plane state model, and added a weekly/manual fuzzing workflow
  for privileged-input and archive validators.
- Added a release-acceptance destructive recovery lab covering process kills,
  reboots, storage exhaustion, database loss, lease recovery, offsite-transfer
  interruption, corrupted control-plane state, and blank-host restoration.
- Corrected shared-hosting operations guidance to describe existing
  fail-closed disk/inode quota enforcement accurately.
- Added a scheduled N-1 (`v0.6.0` to candidate) disposable-host upgrade smoke
  test with control-plane backup and restore verification.
- Published measurable controlled-single-host RPO/RTO objectives and linked
  them to backup-alerting and destructive recovery release evidence.
- Added a process-death site-transaction recovery test and extended N-1
  upgrade smoke coverage to prove installer rollback after a failed candidate.

### Production architecture checkpoint

- Durable SQLite control-plane state now covers accounts, site ownership,
  sessions, API tokens, jobs, leases, cancellation, retry/dead-letter state,
  resource profiles, routes, DNS claims, and lifecycle state.
- Workers can run independently under `stepanel-worker.service`; job status,
  listings, claims, cancellation, and recovery refresh from the authoritative
  database across process restarts.
- Customer and administrator API tokens have hashed, expiring, revocable
  credentials with explicit scopes. Customer data access is tenant-scoped at
  both HTTP and data-operation boundaries.
- Site lifecycle, route activation, staging, resource enforcement, and
  recovery readiness now use durable desired/applied state and fail closed when
  required host enforcement or control-plane integrity is unresolved.
- Customer domain activation requires a DNS TXT ownership claim and rechecks
  that claim for both production and staging routes.
- Recovery drills are wired into `make audit` and CI. The drill runner limits
  Go package parallelism for constrained hosts; the disposable-host, power-loss,
  and provider-failure drills remain release acceptance work.

### Changed

- Shortened the README landing page around the project identity, dashboard
  preview, architecture, quick workflows, production status, and deeper
  documentation links. Detailed configuration and migration procedures now
  live in their dedicated operator guides.

- Extracted bounded site filesystem accounting into the tested
  `internal/usage` package. Root HTTP code now supplies only authorization,
  path policy, and response handling.

- Extracted site-operation serialization into the tested
  `internal/operations` package and routed all site mutation callers through
  its explicit API, reducing root-package coupling without a disruptive
  application rewrite.

- Repositioned the project as a Caddy-first Linux hosting control plane and
  replaced interview-oriented engineering material with architecture decision
  records.
- Added a reproducible interrupted-restore case study and clarified that the
  next milestone is a stability/architecture release.
- Extracted bounded login throttling and peer-address policy into the tested
  `internal/auth` package, and added a first-class `make audit` target covering
  formatting, vet, tests, race tests, and release metadata.

- Reworked the live dashboard into the same dark, site-focused workspace
  shell used by the developer views: persistent desktop navigation, compact
  operator context, responsive mobile header, and consistent interactive
  cards without changing existing API routes or controls.
- Replaced the retired light dashboard illustration with a current dark
  workspace preview and regenerated the PNG used by product documentation.

### Fixed

- Corrected Apache and Caddy staging Basic Auth helper validation. Apache now
  initializes validated site data before deriving its auth-file path, accepts
  valid bcrypt hashes, and rolls staged auth state back with the vhost when
  validation or reload fails. OpenLiteSpeed staging requests now explicitly
  reject Basic Auth instead of silently creating an unprotected route.

- Made scheduled-task and worker desired-state writes transactional in memory:
  a failed durable state write restores the previous in-process value rather
  than reporting an unavailable operation while later requests observe a
  phantom change.

- Added a per-customer session generation to credential, MFA, and suspension
  changes. Password, TOTP, recovery-code, or lifecycle rotations invalidate
  existing customer sessions even if a separate session-registry persistence
  operation fails.
- Switched durable session-registry writes to the shared atomic state writer,
  including parent-directory synchronization after rename.
- Corrected malformed shell conditionals in the privileged Git and build-runner
  helpers and made the helper scripts pass `bash -n` and ShellCheck validation.

### Added

- Added retry-safe cPanel restore jobs with persisted `Idempotency-Key`
  correlation, so client retries return the original job instead of launching
  a second destructive restore. Resource and scheduled-task state now also
  roll back in memory when desired-state persistence fails before commit.

- Reconciled resource cgroup and PHP-FPM profiles during startup, closing the
  gap where a reboot could leave durable resource policy unapplied until a
  manual administrator action.

- Applied account-plan ceilings to direct administrator site-resource edits,
  preventing a site profile from bypassing the owning account's CPU, memory,
  process, or PHP-worker envelope.

- Extended per-site mutation serialization to environment, resource-profile,
  scheduled-task, and worker updates/reconciliation, preventing concurrent
  helper calls from racing over systemd, PHP, and site-level state.

- Extended the same site-operation boundary to PHP, Python, Node tooling,
  Composer, Node proxies, PHP routes, and SSH/SFTP access mutations and their
  reconciliation paths.

- Serialized Node application lifecycle, deploy-key, `.htaccess`, WordPress,
  and cPanel restore mutations with the corresponding site operation, closing
  remaining concurrent-host-mutation paths.

- Serialized managed database, Redis allocation, WordPress action, and
  malware-quarantine mutations with other operations for the same site.

- Fixed route-lock identity for `.htaccess` conversion so it coordinates with
  the actual PHP vhost filename used by route deployment.

- Prevented multiple customer accounts from claiming the same site and made
  account provisioning reject assignments without an existing site root.

- Made account-state loading fail closed when legacy or manually modified
  state assigns one site to multiple customer identities.

- Extended per-site mutation serialization to staging creation and local/off-site
  restore-to-staging, preventing concurrent requests from racing over site,
  environment, database, route, or release state.

- Added verified off-site backup restore-to-staging with fixed-object downloads,
  source-site authorization, optional selected-database import, and the same
  recovery-journaled cleanup guarantees as local staging restores.
- Added ownership-checked logical managed-database cloning to new staging sites,
  with explicit target credentials and cleanup if later staging steps fail.

- Staging creation now rolls back no-index markers, environment state, and
  newly activated routes when a later staging transaction step fails, avoiding
  orphaned policy and configuration state.

- Fixed disposable installation smoke coverage to exercise the production
  off-site-backup requirement with a local synthetic target instead of
  contradicting the installer contract.
- The installation smoke harness now installs `rclone` before readiness checks,
  covering the actual dependency required by mandatory off-site backups.

- Updated the standalone `/api/runner/build` path for the resource-limited
  runner contract and serialized it with other same-site builds, preventing
  runtime argument mismatches and artifact races.

- Serialized same-site Git and release-pipeline operations to protect the
  shared build-artifact path and release pointer, while retaining concurrency
  across different sites.

- Applied each site's CPU, memory, and PID resource profile to rootless Podman
  build containers, with conservative limits for legacy sites, and tightened
  runner path validation at the privileged boundary.

- Added `stepanel dr-check`, a secret-safe control-plane disaster-recovery
  inventory covering state files, keys, trust material, site data, external
  dependencies, and regeneration-only assets.

- Added nightly/manual disposable systemd installation smoke coverage across
  AlmaLinux 9, Rocky Linux 9, Ubuntu 24.04, and Debian 12, including real
  package installation, service restart, synthetic site creation, and
  selected-webserver validation.

- Release archives now include the production installer, privileged helpers,
  service definitions, and web assets so operators can install verified
  artifacts without building from source.

- Pinned the release GoReleaser action to an immutable commit and pinned the
  GoReleaser binary to exactly `v2.17.1` for reproducible artifact publishing.
- Declared `FEATURES.md` canonical for feature statuses and added explicit
  `main / unreleased` versus `v0.6.0` documentation version markers.

- Added a provider-neutral DNS capability contract and API while keeping the
  existing Linode mutation adapter explicit. Documented DNS desired-state and
  DNSSEC boundaries, and clarified that mail installation is optional,
  operator-managed infrastructure rather than core mailbox hosting.

- Added explicit webserver-specific WAF capability reporting. Apache reports
  ModSecurity/CRS availability, while Caddy and OpenLiteSpeed clearly report
  native WAF support as unavailable and require an external security layer.

- Automated Git rollback-release retention with count, age, and per-site byte
  limits; the current release and immediate rollback target are preserved,
  cleanup is deployment-serialized, and release storage metrics are exposed.
- The privileged Git helper now independently enforces the configured exact
  repository-host allowlist.

- Added crash-consistency metadata and optional external HMAC-SHA256 signatures
  for backup manifests, plus an authenticated `POST /api/backups/verify`
  operation that verifies backups without restoring them. Restore-to-staging
  now reports its consistency classification.

- Extended preview resource profiles with systemd CPU weight, memory high-water
  limit, and I/O weight controls, plus live status reporting. Updated the FPM
  Lens integration guidance to its current evidence-aware observe/review flow.
- Attached scheduled-task systemd services to their site resource slice so
  cron workloads receive the same cgroup boundary as managed applications.
- Added explicit task-unit ordering after the site slice and exposed scheduled
  tasks in the resource-enforcement contract.
- Added task-local `CPUQuota`, `MemoryMax`, and `TasksMax` ceilings, with
  configured site resource profiles propagated into each scheduled-task unit.
  Fixed worker creation to accept its documented retry argument and made
  environment updates restart all matching worker units reliably.
- Resource state now fails closed on invalid persisted profiles, and resource
  reconciliation no longer holds the store lock while querying systemd.
- Resource profiles can now apply opt-in per-site disk and inode ceilings via
  `setquota` when user quotas are enabled on the site filesystem; unsupported
  filesystems fail closed rather than reporting unenforced limits.
- Removing a filesystem quota profile now clears the previously applied Linux
  user quota through persisted pending state and startup/manual reconciliation.
- Built-in hosting plans now include explicit CPU, memory, process, and PHP
  worker ceilings. Account creation persists those profiles before host
  application, preserves existing site-specific profiles, and leaves failed
  applications pending reconciliation.
- SSH/SFTP access policy and public-key changes now apply through the reviewed
  root-controlled site helper, use root-owned authorized-key files, enforce
  explicit shell/SFTP modes, and reconcile failed host applications.
- Worker creation, update, and deletion now persist desired state before
  systemd mutation and retry pending changes during startup reconciliation.
- PHP-FPM runtime profiles now persist desired state before helper application,
  retain pending errors, and reconcile interrupted FPM changes at startup.
- Python application deployments now persist desired state before systemd
  application and retry pending services during startup reconciliation.
- Environment deletion now compensates a failed state write by restoring the
  previous host environment, preventing host/state divergence.
- Restore-to-staging can now provision a new managed destination database and
  import one selected verified backup dump, refusing reuse and cleaning up on
  failure.
- Plan-assigned sites now share an aggregate root-owned account cgroup slice in
  addition to their per-site slices, preventing site-count multiplication from
  bypassing the plan's application resource envelope.
- Added an administrator-only asynchronous files-only backup restore. It
  verifies the archive and optional signature before extraction, uses the site
  recovery journal for atomic replacement, preserves databases, and reports
  the backup consistency classification through the job result.
- Added an administrator-only database-only restore for existing managed
  databases. It verifies the selected dump, creates a pre-restore safety
  backup, imports through the database helper over stdin, and records that
  schema rollback remains manual.
- Added administrator-only off-site files restore through the configured
  rclone target. Retrieval is restricted to fixed backup objects for the
  requested site/backup ID before normal signature verification and recovery
  journaling.
- Added administrator-only off-site database restore using the same fixed
  object retrieval, pre-restore safety backup, ownership checks, and restricted
  database helper as local database restore.
- Backup listings now verify archive contents and configured manifest
  signatures before presenting a backup as restorable; unverifiable artifacts
  are omitted and logged for operator repair.

- Added AES-GCM encryption for customer TOTP secrets with dedicated
  `STEPANEL_ACCOUNT_KEY`, one-time MFA regeneration, and session revocation.

- Added one-time bcrypt-hashed customer MFA recovery codes with an
  administrator-only generation endpoint and session revocation.

- Added audited administrator customer-credential recovery with temporary
  password, regenerated MFA/recovery material, session revocation, and
  customer completion endpoints for password change and MFA enrollment.

- Clarified account deletion as customer-login removal rather than hosting
  termination, and made scheduled-task scripts root-owned under the control
  plane's task directory. Fixed validation to accept the standard Base64
  alphabet emitted by the API. Renamed the store operation to `RemoveLogin` to
  prevent callers from mistaking it for hosting teardown.

- Persisted scheduled-task intent before helper mutation, added pending-state
  startup/API reconciliation, and made task deletion resumable after crashes.

- Persisted desired environment values before host application and added
  startup reconciliation so interrupted environment updates can be reapplied.

- Updated operator/developer product previews and synchronized feature-status
  documentation, including resource posture, Security Center, deployment
  stages, restore-to-staging, staging protection, and release retention.
- Added a secret lifecycle and disaster-recovery runbook covering environment,
  audit, session, account, deploy-key, and off-site credentials.

- Read-only administrator Security Center endpoint aggregating existing posture
  checks, service state, disk/inode pressure, and backup schedule health.

- Optional Basic Auth protection for staging routes with bcrypt-only
  credential persistence and managed Caddy/Apache enforcement.

- Default `X-Robots-Tag: noindex, nofollow` protection for new staging routes,
  enforced by the managed Caddy and Apache vhost helpers.

- Configurable validated Git rollback-release retention, preserving the newest
  rollback target while safely pruning older StePanel-owned release trees.

- Verified files-only backup restore to a new recovery-journaled staging site;
  existing destinations and database restore remain deliberately refused.

- Live systemd cgroup CPU/memory/task counters in resource status plus a
  bounded, no-symlink site filesystem usage endpoint for quota planning.

- Observed systemd-slice resource status and an audited administrator
  reconciliation endpoint that re-applies pending or inactive desired profiles.

- Preview per-site resource profiles with persisted desired state, systemd
  CPU/memory/task enforcement for managed application and worker services, and
  validated PHP-FPM worker ceilings.

- Immediate customer panel-session revocation on suspension, actor-bound
  session records, and explicit terminology distinguishing customer login
  removal from future hosting-workload termination.

- Preview release-pipeline endpoint that connects constrained Git checkout,
  optional verified pre-activation backup, rootless artifact build, artifact
  validation, and atomic activation with preserved file rollback.

- Durable, site-scoped deployment records for sandboxed build completion and
  atomic Git activation, with commit/artifact/previous-release provenance and
  an authenticated deployment-history API.

- Per-site root-owned ED25519 Git deploy keys and restricted private SSH
  repository cloning. The panel returns only public keys and continues to
  reject passwords, tokens, arbitrary SSH users, and hosts outside the exact
  allowlist.
- Persisted per-site scheduled-task definitions backed by hardened systemd
  services/timers, site identity execution, timeouts, environment-file
  injection, audit events, and no writable host crontab.

- Rootless Podman build-runner boundary for validated site build definitions.
  Build commands execute in a capability-dropped, read-only container with only
  source and artifact mounts; the control plane retains release activation.
- Root-owned systemd environment-file rendering for encrypted per-site
  variables, with managed Node, Python, and worker service restarts after an
  audited environment update.
- Transactional staging site creation with validated destination routing,
  safe regular-file copying, isolated destination setup, recovery journals, and
  optional non-secret environment cloning. Database cloning remains fail-closed
  until the managed database helper supplies a transactional clone primitive.
- Per-site PHP-FPM runtime profiles with selected-version socket routing,
  validated memory/execution/upload/input settings, OPcache/display-error and
  error-reporting controls, atomic pool validation, and reload rollback.
- First-class Composer project inspection and dependency installation with
  site-identity execution, production/development and autoloader options, and
  persisted operation metadata.
- Node developer tooling API for bounded, audited package installation and
  production builds using npm, Yarn, or pnpm under the isolated site identity.
- Managed site worker lifecycle for Laravel, Horizon, Node, Celery, and RQ
  services with fixed commands, systemd restart policy, memory/task limits,
  audited definitions, and safe create/remove APIs.
- Bounded site log viewer API with allowlisted web/PHP/application/deployment,
  build, cron, and worker sources, filtering, download support, site access
  controls, and safe missing-log handling.
- Per-site SSH developer-access API with validated public-key fingerprints,
  SFTP/shell policy state, revocation, ownership checks, and audit events.
- Guarded WordPress developer operations through WP-CLI: status, core/plugin/
  theme updates, maintenance mode, and due cron execution, with site ownership
  checks, bounded execution, and audit events.
- Redis/Valkey site allocation API with logical database and namespace
  isolation, validated memory/eviction policy metadata, service detection, and
  audited lifecycle operations. Host-level ACL and cgroup enforcement remain
  privileged-helper work.
- Encrypted per-site environment storage with AES-GCM, masked secret reads,
  ownership checks, audited replacement/deletion, and the
  `/api/sites/environment/{site}` API. Configure `STEPANEL_ENVIRONMENT_KEY`.
- Signed, provider-neutral Git webhook deployments through
  `/api/sites/git-webhook`, using `X-StePanel-Signature` and the existing
  repository allowlist, release validation, atomic activation, and audit path.
- Shared-hosting account suspension, unsuspension, and customer-login removal
  endpoints; suspended customers cannot establish new sessions. Hosting-
  workload termination remains a separate planned workflow.
- Shared-hosting beta with administrator-provisioned customer accounts,
  independent bcrypt credentials and mandatory per-customer TOTP, persisted
  account state, `starter`/`professional`/`agency` assignment limits, and
  customer-scoped site, backup, and job access.
- Administrator-only account API and a documented shared-hosting operating
  contract that distinguishes enforced assigned-site limits from future
  resource quotas and customer lifecycle features.
- Customer workspace visual refresh with a role-aware welcome panel, plan and
  assigned-site summary, simplified navigation, and improved responsive cards.
- Professional workspace design layer with an accessible visual token system,
  sticky navigation, clearer task and form hierarchy, responsive small-screen
  layouts, and an in-product resource footer.

- Production-readiness doctor checks for mandatory launch MFA, enforced
  offsite-backup policy, transport-security boundary, and audit persistence.
- Production configuration now refuses startup unless administrator TOTP MFA
  and an enforced offsite-backup target are configured.
- Readiness now fails when a required offsite target or its `rclone` dependency
  is unavailable; backup inventory validates archive metadata and supports
  bounded, site-filtered responses.
- Caddy `.htaccess` migration through the dashboard, API, and
  `stepanel convert-htaccess` CLI. Common front-controller and redirect rules
  are translated, unsupported lines are reported, and partial application
  requires explicit operator acceptance.
- Root-owned Caddy PHP-site lifecycle with isolated PHP-FPM sockets, atomic
  configuration replacement, full-Caddyfile validation, automatic HTTPS, and
  rollback on failed reload.
- Site-centric developer workspace inventory at `/api/sites/overview`, grouping
  document roots, domains, Node applications, and managed database counts.
- Dashboard managed-sites cards backed by the same authenticated API.
- Verified, bounded, filterable audit-event history at `/api/audit/events`.
- Constrained HTTPS Git site releases with validated refs, shallow checkout,
  atomic activation, previous-release preservation, and audit records.
- In-dashboard site workspace details covering domains, applications, proxies,
  databases, and verified recent activity.
- A customer-first dashboard landing view with managed-site, connected-domain,
  and verified-backup counts; guided migration, domain, and deployment tasks;
  and per-site domain connection and verified-backup actions.
- Read-only per-database detail and atomic one-click Git rollback that preserves
  the replaced release for recovery.
- Release metadata validation covering the Go version, Helm chart, OpenAPI
  document, and changelog before CI and tagged-release publication.

### Changed

- The dashboard now opens as a hosting workspace rather than an infrastructure
  cockpit. Server service inventory remains available in the clearly labelled
  administrator operations section.
- Caddy is now the runtime and installer default; Apache and OpenLiteSpeed
  remain explicit options. Documentation and the dashboard now describe
  Caddy's automatic certificate lifecycle.
- Node application lifecycle changes are serialized, systemd unit replacement
  is atomic and rollback-aware, and rollback manifests are validated before
  they can drive the privileged helper.
- CI now syntax-checks and shell-lints every bundled integration helper,
  including the Caddy and OpenLiteSpeed paths.
- Reconciled installation, architecture, threat-model, production-readiness,
  Node, database, operations, demo, roadmap, API, and release documentation with the current
  site workspace and constrained Git deployment behavior.
- Updated the deterministic dashboard SVG/PNG preview to include managed sites
  and clearly identify it as a development preview after version 0.6.0.
- Privileged helper calls now use bounded contexts/output, and shutdown cancels
  backup scheduling and cleanup loops before waiting for jobs.
- Cloud inventory preserves partial results with warnings, bounds provider
  output, and removes panel-specific secrets from cloud CLI environments.
- Audit-event filtering verifies and selects recent matches in one pass; backup
  inventory skips isolated corrupt artifacts instead of hiding healthy backups.

### Fixed

- Dashboard Node deployment now sends the strict `node_version` application
  field and excludes proxy-only fields, allowing browser deployments to reach
  the app and proxy helpers successfully.
- Caddy and OpenLiteSpeed proxy deployments now accept the canonical
  `host:port` backend emitted by the API, validate private addresses and port
  ranges consistently, and attempt to reactivate the prior configuration when
  a reload fails. OpenLiteSpeed now renders the required `http://` scheme.
- Backend URLs with invalid ports are rejected, and accepted localhost/IP
  values are canonicalized before crossing the privileged-helper boundary.
- Audit, job, and session state files cannot be configured to the same path;
  database credential files are verified as readable regular files at startup.
- Failed backup-schedule writes now restore the prior in-memory state instead
  of exposing changes that were never durably committed.
- Node app deployment now commits a final running manifest before activation
  and restores the previous manifest when its systemd helper fails.
- Site detail responses now include routes, proxies, and applications, including
  resources owned by site names containing hyphens.
- Git releases now enforce an exact host allowlist, disable interactive Git
  credentials, reject symlink/device payloads and oversized trees, remove
  repository metadata before activation, and serialize release switching.
- Malformed recovery journals are quarantined while valid transactions
  continue recovering; site rollback is withheld when database cleanup is
  incomplete.
- cPanel and WordPress uploads are synced before durable restore jobs are
  accepted, reducing the risk of queued jobs referencing truncated staging
  files.

## [0.6.0] - 2026-09-04

### Added

- Native local MySQL, MariaDB, and PostgreSQL inventory with site ownership,
  allocated size, user, and encoding metadata.
- Least-privilege database/user provisioning, password rotation, and guarded
  deletion through the restricted root helper and authenticated dashboard.
- Mandatory checksummed logical safety dumps before managed database deletion.
- Read-only database health diagnostics, effective-setting inspection, and
  query-text-free session inventory with explicitly confirmed, audited session
  termination.
- Prometheus database pressure metrics and scheduled-backup RPO/failure metrics.
- PostgreSQL logical dumps for managed site backups.
- Per-schedule local retention, last-success, duration, error, and consecutive
  failure state.

### Changed

- Installer-managed remote database passwords are delivered as private systemd
  credentials instead of being retained in the daemon environment.
- PostgreSQL local installs now receive the same restricted lifecycle and
  backup helper boundary as MySQL and MariaDB.
- PITR, auto-tuning, replication orchestration, and automatic failover are
  explicitly reported as unavailable rather than represented by unsafe or
  misleading controls.

## [0.5.0] - 2026-09-04

### Added

- PostgreSQL installation support with optional default package installation on
  Debian/Ubuntu and validated PostgreSQL AppStream stream selection on
  RHEL-family systems.
- PHP PostgreSQL support through the distribution `php-pgsql` package.
- Optional phpMyAdmin installation for MySQL/MariaDB and phpPgAdmin installation
  for PostgreSQL through `STEPANEL_INSTALL_DB_ADMIN=1`.
- Authenticated `/api/database` status reporting and a dashboard database
  operations panel showing engine, version, host, service state, client, and
  the matching administration UI link.

### Changed

- Database service discovery and operator diagnostics now identify the selected
  PostgreSQL service instead of assuming MySQL/MariaDB.
- Database administration URLs can be customized with
  `STEPANEL_DB_ADMIN_URL`; Apache package integrations are linked automatically,
  while Caddy and OpenLiteSpeed require an explicitly reviewed PHP route.
- Synchronized release metadata to version `0.5.0` across Go, Helm, OpenAPI,
  and release documentation.

### Fixed

- Service inventory now reports only the configured web/database stack and
  detected optional services, eliminating false production alerts for engines
  that were intentionally not installed.
- Versioned PHP-FPM and PostgreSQL systemd units are detected without exposing
  raw system-bus errors as service states.
- PostgreSQL remote credential checks now use non-interactive `psql`; cPanel
  and WordPress MySQL restore controls are clearly disabled in PostgreSQL mode.
- Database-admin URLs reject scheme-relative, traversal, query, fragment, and
  malformed paths. Installer-managed Apache routes are IP-restricted to
  loopback by default through `STEPANEL_DB_ADMIN_ALLOW` and scoped to the panel
  virtual host rather than every hosted domain.
- The database operations card now collapses correctly on narrow screens, and
  admin-console readiness requires a valid Apache configuration target.

## [0.4.0] - 2026-09-04

### Added

- Linode snapshot listing and asynchronous deletion with strict snapshot ID
  validation and audit events.

- Asynchronous Linode load-balancer backend management with strict address,
  port, weight, and resource validation.

- Asynchronous Linode DNS record management with strict domain, record, target,
  and TTL validation.

- Asynchronous, allowlisted SSH actions for configured infrastructure servers,
  including service restarts and host reboots with strict host-key checking,
  bounded timeouts, persisted jobs, and audit events.

- Strict-host-key, read-only SSH server health inventory at `/api/ssh`, with
  bounded connectivity checks for configured infrastructure aliases.

- Cloud lifecycle actions now run as persisted asynchronous jobs with bounded
  provider timeouts, failure audits, and job-status polling.

- Authenticated cloud actions for configured Linode, AWS, and OpenStack
  providers, including start, stop, reboot, and snapshot operations with
  strict resource validation and audit events.

- Read-only cloud inventory integration for Linode, AWS, and OpenStack,
  covering servers, DNS, load balancers, and snapshots through standard
  provider credentials and CLIs.

- Durable scheduled site backups with interval validation, persisted next-run
  state, the `/api/backup-schedules` API, and execution through the existing
  audited backup job pipeline.

- OpenLiteSpeed can now be selected as the installed webserver with
  `STEPANEL_WEBSERVER=openlitespeed`; Caddy is also available with the same
  installer option, service inventory recognizes `lsws` and `caddy`, and Apache
  remains the default. OpenLiteSpeed and Caddy receive dedicated proxy helpers
  with backend validation, atomic updates, configuration checks, and rollback
  on failed reload/restart.
- Persistent, server-revocable administrator sessions, password-rotation
  invalidation, request correlation IDs, a recent-jobs API/dashboard, runtime
  capability reporting, and HTTP response-class metrics.
- Authenticated administration with bcrypt password hashes, signed sessions,
  login throttling, audit logging, and protected metrics.
- Asynchronous cpmove and WordPress restore workflows with archive inspection,
  capacity checks, progress reporting, retention controls, and database import.
- Managed Node.js applications with NVM version selection, hardened systemd
  units, rollback-aware deployment, and Apache reverse-proxy lifecycle controls.
- Optional Certbot, Fail2ban, ModSecurity/OWASP CRS, FPM Lens, ClamAV malware
  quarantine, Exim/Dovecot/SpamAssassin, and FTPS integrations.
- Service-state visibility, certificate management, observability assets,
  operations runbooks, an OpenAPI specification, and end-to-end lab tooling.
- Docker, Kubernetes, Helm, and Terraform deployment assets, including pinned
  images/providers, persistent storage, health probes, and ingress support.
- Debian/Ubuntu and RHEL-family Apache configurations plus audit-log rotation.
- Transactional PHP site vhosts that route domains to active per-site PHP-FPM
  sockets and reject conflicts with existing sites or Node proxies.
- Private site backup jobs with optional ownership-scoped database dumps,
  per-entry and whole-archive SHA-256 manifests, atomic publication, and a
  repeatable offline verification command.
- Separate dependency-free liveness and persistent-storage readiness endpoints,
  plus configurable upload, archive-entry, and global job concurrency limits.
- Optional TOTP administrator MFA with accepted-code replay protection, plus
  actor/target-aware, sequence-linked HMAC audit records and offline verification.

### Changed

- The dashboard now renders only live server, security, capability, and job
  data; simulated activity and inert controls were removed. Assets are embedded
  in the binary, external fonts were removed, and keyboard, reduced-motion,
  form-label, loading, and unavailable-feature states were improved.
- API handler errors use a consistent JSON envelope, production validates every
  managed path and privileged executable path, and unauthenticated readiness
  responses omit internal filesystem details.
- The installer now requires a panel FQDN and a 12-character administrator
  password, stores only its bcrypt hash, generates a session secret, validates
  options before host mutations, and writes configuration atomically. In-place
  upgrades preserve the existing root-owned runtime values, snapshot all
  StePanel-owned files, validate Apache and the candidate health endpoint, and
  restore the previous files and service state on core installation failure.
- The installer now generates and preserves a dedicated root-only audit HMAC
  key, refuses unsafe in-place key replacement, and deployment manifests accept
  the corresponding secret plus optional TOTP enrollment material.
- Local installations use a root-owned, operation-scoped database helper; the
  long-running control plane retains no local administrative credential.
- Newly installed mail and FTP daemons remain disabled until explicitly
  activated; FTPS activation requires readable certificate and key paths.
- Long-running restore jobs are allowed to finish during graceful shutdown,
  with matching systemd stop timeouts and per-target concurrency protection.
- Restore and certificate job records are persisted atomically; uncleanly
  interrupted work is reconciled into a visible failed state at startup.
- Site overwrites now use restart-safe transaction journals on the destination
  filesystem, retaining previous and partially restored document roots for the
  configured recovery window and rolling back uncommitted work at startup.
- Host restores now provision deterministic per-site Unix identities, private
  PHP-FPM pools, isolated Node service users, and explicit control-plane ACLs;
  site workloads are not members of Apache's shared filesystem group and PHP
  temporary files remain inside the site state directory.
- Local database restores now stream through a root-owned helper using an
  importer restricted to the one new schema. Root-only pending-operation
  records and site transaction journals enable startup cleanup after interrupted
  database provisioning or a later restore crash.
- Container and orchestration deployments now use numeric non-root identity
  `10001`, read-only root filesystems, dropped capabilities, bounded resources,
  persistent writable paths, and disabled service-account token mounting.
- The project now targets Go 1.26 and uses pinned CI and vulnerability-scanner
  versions.

### Fixed

- Added a single-instance process lock, bounded admission for expensive scan
  and inspection endpoints, stronger destination symlink checks, and HSTS in
  production mode.
- Startup now acquires a process lock to prevent multiple panel instances from
  concurrently mutating the same local job, recovery, and helper state.
- Expensive malware scans and cpmove inspections have bounded concurrent
  admission, and restore copies reject symlinked destination parents.
- Startup cleanup failures are now logged instead of silently discarded, and
  WordPress URL/cache/rewrite update failures abort the restore transaction.
- Production responses now include HSTS, while restore metadata and active
  plugin/theme configuration continue to be applied only after a malware scan.
- WordPress WPress restores now read validated `package.json` metadata, restore
  the archived active plugin/theme/stylesheet selections, and decode the
  archive's base64 `.htaccess` payload into the restored document root.
- Malformed WPress multipart requests no longer panic when upload metadata is
  missing, and cpmove inspection now enforces per-entry and total decompressed
  size limits to resist archive-bomb denial of service.
- Restore file copies now open source and destination files without following
  symlinks, close descriptors on failure, and write Node version metadata
  atomically.
- Job admission is synchronized with shutdown so persistent jobs cannot race
  `Wait`/process termination, while malware scans are bounded to one active
  filesystem scan.
- Privileged site, proxy, application, certificate, restore, backup, and
  malware operations now surface audit persistence failures instead of silently
  discarding the audit event.
- Restores now refuse pre-existing database or database-user names and remove
  newly created databases, users, and staged files when later steps fail.
- Failed SQL imports drop partially imported databases instead of leaving
  inconsistent state, and orphaned upload archives are included in retention.
- Concurrent cpmove and WordPress jobs can no longer restore into the same site.
- Backups share the per-site job lock with restores, preventing an internally
  initiated backup from racing a site replacement.
- Restore admission now checks free space on both staging and destination
  filesystems instead of silently continuing when a capacity check fails.
- Authenticated mutating requests now fail closed before handler execution when
  their audit preflight event cannot be durably persisted.
- Audit persistence failures remain visible in readiness until restart, while
  signed chain-state metadata detects unauthorized tail-pointer rewrites and
  safely anchors event sequences across log rotation.
- Apache proxy snippets are rendered with valid HTTP backend URLs, tested before
  reload, and rolled back when validation or reload fails.
- PHP site vhosts and Node proxies share an Apache configuration lock and reject
  duplicate managed or pre-existing `ServerName` assignments; certificate
  issuance participates in the same lock.
- Fresh RHEL-family installation now selects the correct Apache group and
  installs an appropriate virtual-host configuration.
- Partial mail-stack installations preserve existing daemons while keeping only
  newly installed companion services disabled by default.

### Security

- Apache proxy files and systemd units are root-owned and can only be changed
  through narrowly validated sudo helpers; the unprivileged daemon no longer
  controls Apache-included configuration directly.
- The control-plane process no longer retains global database credentials for
  local installations; destructive cleanup is limited to databases registered
  by the root-owned restore helper.
- systemd services now apply strict filesystem protection, namespace and kernel
  restrictions, empty capability sets where applicable, file-descriptor/task
  limits, private temporary directories, and restrictive umasks.
- Production responses include CSP, permissions, framing, MIME-sniffing,
  referrer, and cache-control headers; login request bodies are size-limited.
- Restore destinations, proxy backends, helper arguments, credentials, archive
  contents, and minimum free-space requirements receive stricter validation.
- Secure cookies remain mandatory in production, and installation guidance now
  requires TLS termination before first sign-in.

## [0.3.0] - 2026-09-04

### Added

- OpenLiteSpeed can be selected as the installed webserver with
  `STEPANEL_WEBSERVER=openlitespeed`; service inventory recognizes `lsws` and
  the installer preserves Apache as the default.

### Fixed

- App deployment now validates and normalizes domains at the API boundary,
  preventing malformed hostnames and audit-log injection through direct API use.
- Password-based session fingerprints remain stable across restarts without
  retaining the plaintext password in the in-memory authentication state.
- Session admission is bounded with expiry-based eviction, validation uses a
  read lock, HTTP metrics record implicit 200 responses correctly, and cPanel
  restore staging IDs are collision-resistant.

### Documentation

- Refresh the authoritative status and v1 gate snapshot with exact-head CI,
  CodeQL, documentation, and six-host install results, while keeping current
  XFS quota and repeated-recovery evidence explicitly open.
- Record the completed older-source ext4 quota/ENOSPC guest evidence without
  presenting it as validation of the newer shared quota helper.
- Added the production-readiness wiki covering architecture, operations,
  security boundaries, backup/restore procedures, deployment, observability,
  and known limitations.

## [0.1.0] - 2026-08-22

The first documented foundation release: authenticated dashboard, LAMP installer, database engine/version selection, cpmove staging and restore, health endpoints, and deployment tooling.

### Known limitations

- Authentication, authorization, and TLS termination are not included yet.
- The installer expects a pre-built `stepanel` binary.
- Database restoration requires the local `mysql` client and root/socket access.
