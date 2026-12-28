# StePanel

**An open-source Linux hosting control panel that proves its backups work.**
Manage PHP and WordPress sites, databases, TLS, deployments, and backups on
your own server, and move off cPanel with a migration that checks every
archive before it touches your host.

[![CI](https://github.com/cyberducttape/StePanel/actions/workflows/ci.yml/badge.svg)](https://github.com/cyberducttape/StePanel/actions/workflows/ci.yml)
[![Installation smoke](https://github.com/cyberducttape/StePanel/actions/workflows/install-smoke.yml/badge.svg)](https://github.com/cyberducttape/StePanel/actions/workflows/install-smoke.yml)
[![Release](https://img.shields.io/github/v/release/cyberducttape/StePanel?display_name=tag)](https://github.com/cyberducttape/StePanel/releases)
[![License](https://img.shields.io/github/license/cyberducttape/StePanel)](LICENSE)

> **Status: Operator Beta.** StePanel runs real single-server installations
> today and is ready for experienced Linux administrators who test restores
> before trusting them. It is not yet certified for production hosting:
> repeated failure-recovery runs and a measured capacity limit are still in
> progress. Everything we claim is backed by a CI run you can open; see
> [what is proven](docs/PROOF.md) and the [release gates](docs/V1_PRODUCTION_GATES.md).

![A tour of StePanel: operator overview, sites, a site workspace, backups and recovery, durable jobs, and the customer panel](docs/assets/screenshots/tour.gif)

<table>
<tr>
<td width="50%"><img src="docs/assets/screenshots/site-workspace.png" alt="Site workspace with connected domains"><br><sub>Each site has its own workspace: domains, runtime, deployments, databases, backups, logs, workers, and tasks.</sub></td>
<td width="50%"><img src="docs/assets/screenshots/site-backups.png" alt="Backups and recovery status for a site"><br><sub>Recovery status says what has actually been proven: signed backups, restore rehearsals, and recovery point.</sub></td>
</tr>
<tr>
<td><img src="docs/assets/screenshots/customer-overview.png" alt="Customer view of an assigned site and plan"><br><sub>Customers sign in with MFA and see only their assigned sites, plan, and usage.</sub></td>
<td><img src="docs/assets/screenshots/activity.png" alt="Durable job activity"><br><sub>Every backup, restore, and site change runs as a durable job you can follow.</sub></td>
</tr>
</table>

The preview images use StePanel's dark appearance and CyberDuctTape demo
branding. These are screenshots of the real UI, captured with synthetic data by
[`scripts/capture-screenshots.sh`](scripts/capture-screenshots.sh). See
[SCREENSHOTS.md](docs/SCREENSHOTS.md) for every view and how they are produced.

## Who it is for

- **Freelancers and small agencies** running client sites on one VPS who want
  a clean panel without a per-account licence.
- **Teams leaving cPanel** who need their sites and databases moved, and
  their mailboxes staged, with a plan they can review first.
- **Administrators who care about recovery**: every backup is signed and
  verified, and restore rehearsals report what has actually been proven.

It is not yet the right choice for hosting providers that sell space to
untrusted customers: sites share one kernel, and multi-server high
availability is not on the 1.0 roadmap.

## Why StePanel?

- **Recovery you can check, not assume.** Backups are signed and verified,
  restores run as durable jobs that survive restarts, database restores take
  a safety backup first, and the panel shows which restores have been
  rehearsed. The project publishes its own
  [crash and recovery test results](docs/PROOF.md).
- **Migrations that look before they leap.** cPanel archives are inspected,
  staged privately, and checked against the destination before anything is
  imported. Unsafe entries are rejected, not skipped silently.
- **Small and understandable.** One Go control plane, narrow root-owned
  helpers, systemd services, and plain documentation.
- **An audit trail you can trust.** Security-relevant actions are recorded in
  a tamper-evident chain, with optional signed checkpoints off the host.
- **Stack choices with explicit evidence.** Ubuntu 24.04, AlmaLinux 9, and
  Rocky Linux 9 with Caddy or Apache and MariaDB have one-iteration Beta
  install evidence; Ubuntu 24.04 + Caddy + MariaDB is the recommended profile.
  Debian 12 is experimental. PostgreSQL, alternate MySQL configurations, and
  OpenLiteSpeed are outside the current installed-host matrix. Check the
  [platform evidence](docs/INSTALLATION.md#supported-operating-systems) before
  choosing a host or database.

## Get started

Pick one. Each is a single command.

**Recommended bootstrap:** For staging, use the
[commit-specific, attested Edge bootstrap](docs/INSTALLATION.md#verify-the-bootstrap-before-running-it).
It verifies the bootstrap archive before execution and pins the checkout and
application bundle to the tested commit. The mutable `main` commands below
are for development and evaluation only; the stable production channel is not
yet available.

| I want to… | Run this | What happens |
| --- | --- | --- |
| Choose a verified staging path | [Verify and run the commit-specific bootstrap](docs/INSTALLATION.md#verify-the-bootstrap-before-running-it) | Verifies the bootstrap archive and pins installation to the exact tested commit. |
| Choose a next step interactively (development/evaluation) | `curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash` | Offers a read-only compatibility check, local demo, tested staging install, advanced options, or quit. It requires a terminal and makes no changes before the selected flow's normal confirmations. |
| Check whether a server is suitable | `curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash -s -- --doctor` | Runs a read-only host check before StePanel or `stepanelctl` is installed. Add `--json` for a redacted machine-readable report. |
| See the full setup stages without changing anything | `curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash -s -- --plan-only` | Shows the ten installation phases and host diagnostics. It does not download code, install packages, prompt for credentials, build binaries, or write files. |
| Preview StePanel locally, no system configuration | [Run it locally](#local-evaluation) | Downloads/builds the panel and keeps disposable demo data in the checkout; does not configure system services. |
| Try StePanel on a server | [Install on a server](#install-on-a-server) | Starts the latest tested Edge build on a disposable staging host after showing a bootstrap plan. This is not a versioned Beta or production release. |

### Preview on your computer (no system configuration changes)

On Linux, as your normal user:

```sh
curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash -s -- --preview
```

The command downloads and builds StePanel, then stores disposable demo data
under `data/.evaluation` in the checkout. It does not install packages,
configure services, or connect to real websites, databases, or WordPress.
The panel opens in your browser (or go to the address it prints). Press
Ctrl-C to stop. Warnings about the web server, databases, and WordPress are
expected in the preview.

### Install on a server

Use a **fresh, disposable Ubuntu 24.04 server** that you can reach over SSH or
the provider's web console. Follow the [verified bootstrap procedure](docs/INSTALLATION.md#verify-the-bootstrap-before-running-it), as root or as a sudo user.

For development and evaluation only, the mutable-main convenience command is:

```sh
curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash -s -- --edge --staging-only
```

To check a server first, run the same bootstrap with `--doctor`. It works
before installing packages or downloading/building StePanel, makes no host
changes, and exits nonzero when a requirement needs attention. Add `--json`
to receive a support report without credentials or personal account data:

```sh
curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash -s -- --doctor --json
```

Use `--plan-only` when you want the complete ten-phase installation outline
alongside the host diagnostics without starting a checkout or setup session.
The same phase names appear later in `sudo stepanelctl install status`.

The JSON report includes OS family/version, architecture, virtualization,
known conflicting panels, required command availability, filesystem types,
quota verification and resource notes. Review it for infrastructure details
before attaching it to a public issue.

This selects the latest main commit that passed CI and has published binaries. The installer pins the checkout to that exact commit, so a new untested push cannot silently change what this command installs. This Operator Beta channel is not production-certified. The default stable channel stops before host changes because no supported stable fresh-install release is published. Versioned beta and stable release rules are documented in [Release channels](docs/RELEASE_CHANNELS.md). `--nightly --staging-only` selects the newest development snapshot; `--source --staging-only` explicitly compiles that snapshot on the host.

Before it changes the host, the bootstrap displays and asks you to confirm its own plan. That plan lists packages, any root-only sudo account creation, and the checkout. Quota setup has a separate confirmation; the guided installer then shows its host change plan.

After confirmation, it:

1. installs the few packages it needs (Git, curl, Python 3; no backup provider is needed for staging);
2. on a root-only server, creates a `stepanel-admin` sudo account and asks you
   to set its password (StePanel is never built as root);
3. downloads StePanel into `~/StePanel`;
4. starts the guided installer, which checks the host, asks for your panel
   hostname and admin login, shows every change it will make, and only then
   installs. The panel labels this server **STAGING ONLY** and warns every
   operator and customer not to use it for production data.

When it finishes it prints your sign-in address. During setup, choose whether
your hostname points directly to this server or reaches it through a CDN,
reverse proxy, NAT gateway, or load balancer. Direct DNS can be compared with
the server's addresses; proxy and gateway routing is reported as unconfirmed
until you check its forwarding rules. Allow ports 80 and 443 through the
relevant firewall, sign in, and follow the **First-run checklist** on the
overview page. Re-running with `--edge` follows the latest
tested binary publication and pins that checkout. If setup stops partway, it
says what happened and what to do next; see
[installer recovery](docs/INSTALLER_RECOVERY.md).

For a host-plan preview, add `--dry-run`. It skips automatic package
installation and account creation (root must already have a sudo account), but
still downloads or updates the checkout, builds local binaries, and may save
guided settings or rclone credentials. It previews host installation changes;
it does not make the whole bootstrap read-only.

**What you need ready:** a domain name for the panel and an authenticator app
for two-factor sign-in. To test backup and restore workflows, also prepare an
off-site destination such as S3, Backblaze B2, Google Drive, OneDrive, or SFTP,
for staging backup tests. Never put customer production data on a staging-only
host. A production install command is intentionally unavailable until a supported
stable release is published. StePanel also needs disk quotas, which
most fresh servers do not have yet: on the usual ext4 disk the command offers
to turn them on for you (it shows the one-line `/etc/fstab` change and asks
first; no reboot). On other filesystems the installer stops before changing
anything and explains what to do. See the
[installation guide](docs/INSTALLATION.md) for details, other Linux
distributions, and recovery steps.

> **Not for customer production yet.** StePanel is Operator Beta: use a
> staging server and test restores before trusting it. See the
> [production gates](docs/V1_PRODUCTION_GATES.md). For cPanel migration, see the
> [migration guide](docs/CPMOVE_IMPORTS.md); for comparisons, see
> [StePanel and other panels](docs/COMPARISON.md).

## Current capabilities

| Area | Included today |
| --- | --- |
| Installation | Current-source Beta path; recommended Ubuntu 24.04 + Caddy + MariaDB. Other OS, web-server, and database combinations have different evidence tiers; check the [platform matrix](docs/INSTALLATION.md#supported-operating-systems). |
| Migration | cPanel `.tar.gz` inspection, safe staging, website, SQL, staged mailbox restore, and fail-closed `.htaccess` conversion for Caddy |
| Operations | Dashboard, health endpoint, metrics endpoint, audit log, asynchronous restore jobs |
| Control plane | Durable SQLite state, independently supervised worker, leases/retries/cancellation, dead-letter readiness gate, desired-state reconciliation, and recovery inventory |
| Security | bcrypt credentials, signed sessions, CSRF protection, archive traversal checks, restricted service user, API token scopes, cross-tenant authorization boundaries, privilege escalation prevention, adversarial test coverage |
| Production Readiness | Startup validation of filesystem quotas, encryption keys, TLS configuration; diagnostic endpoint for production prerequisites; comprehensive security test matrix |
| Delivery | Dockerfile, ARM64/AMD64 release workflow, checksums, CI, vulnerability scanning |

The supported-by-evidence Operator Beta combinations and certification limits
are listed in the [installation platform matrix](docs/INSTALLATION.md#supported-operating-systems).

For cloud inventory/actions, DNS adapters, SSH inventory, WAF capability
constraints, off-site backups, and operational configuration, see the
[integration guide](docs/INTEGRATIONS.md), [installation guide](docs/INSTALLATION.md),
[operations runbook](docs/OPERATIONS.md), [customer workflows](docs/CUSTOMER_WORKFLOWS.md), and [version compatibility and rollback](docs/COMPATIBILITY.md).

<details>
<summary>Tenant isolation and production limits in detail</summary>

> **Status:** StePanel supports single-host operation with tenant-scoped account provisioning (TOTP MFA, assigned-site limits, plan-limited site creation by tenant owners, delegated roles, scoped access, resource profiles, and a customer plan/usage panel). Tenants are separated in the control plane and by Unix user and cgroup on the host, but sites share one kernel and network, so StePanel is not a security boundary between hostile customers; see [what tenant isolation covers](SECURITY.md#what-tenant-isolation-does-and-does-not-mean). Multi-tenant production deployment is NOT RECOMMENDED yet: provider-wide audit segregation, HA datastore/failover, and cross-host durable job routing remain open platform requirements. See [PRODUCTION_READINESS.md](docs/PRODUCTION_READINESS.md) for detailed capability status. Administrators can inspect verified local restore dependencies through the authenticated `/api/capabilities` endpoint; remote backup access and each artifact's integrity are checked when an operation runs. Always run behind authenticated HTTPS and test restores against a disposable server before using production data.

</details>

## Architecture at a glance

```text
Browser / API client
        │ authenticated HTTPS
        ▼
Go control plane ── durable jobs, audit chain, desired state
        │ narrow typed helper calls
        ▼
Root-owned platform helpers ── Caddy/Apache, PHP-FPM, databases, systemd
        │ isolated site identities and cgroup profiles
        ▼
Web applications, databases, verified backups, recoverable releases
```

See [SCREENSHOTS.md](docs/SCREENSHOTS.md) for every dashboard view, captured
from the real UI with synthetic data.

Operational key backup and rotation procedures are documented in
[`docs/SECRETS.md`](docs/SECRETS.md).

### Local development

Requirements: Go 1.21 or later with automatic toolchain selection. Full
development commands such as `make check` and `go run` require an installed Go
command. The no-Go bootstrap is available for the guided native installer and
the one-command local evaluation below.

```sh
git clone --depth 1 https://github.com/cyberducttape/StePanel.git
cd StePanel
make check
go run ./cmd/stepanel
```

Open <http://localhost:8080>. Local development uses `data/imports` and `data/www`, so root access is not required.

### Local evaluation

To look around without installing services or changing system configuration,
use the development server from a checkout. It downloads/builds the app and
creates isolated demo files under `data/.evaluation` in that checkout:

Requirements: Git, Bash, and `flock` from util-linux, plus either Go 1.21 or later with automatic
toolchain selection, or `curl`/`wget`, `tar`, and `sha256sum`. If Go is missing
or too old, the launcher downloads the repository-pinned Go 1.26.12 toolchain
to a temporary directory, verifies its SHA-256, builds the preview, and removes
the compiler when you stop it. The initial download requires internet access.

```sh
git clone --depth 1 https://github.com/cyberducttape/StePanel.git
cd StePanel
bash scripts/evaluate-local.sh
```

If GNU Make is installed, `make evaluate` is a shorter equivalent.

This builds with the repository's pinned Go toolchain, serves
<http://127.0.0.1:8080> (or the next free port), and opens it in your browser
when a desktop session is available. Set `STEPANEL_PREVIEW_PORT` to choose a
port or `STEPANEL_PREVIEW_NO_BROWSER=1` to skip the browser. Stop it with
Ctrl-C. This is a local UI and workflow
evaluation only: development mode is not production-authenticated, does not
install the root broker, web server, PHP-FPM, or database service, and does not
establish backup recoverability. The evaluation launcher opts into a synthetic
administrator with no login barrier, and is accepted only for unauthenticated
development on the validated loopback listener. Keep that listener at its
default; do not expose this mode to a network or use it for customer or
production data. It writes isolated state below
`data/.evaluation/`; this state is separate from the normal development data
and managed-site roots. For a host-level
Operator Beta evaluation, follow the guided native installation below and
review its preflight before accepting any changes.

### Container

The container packages the control plane and `stepanelctl` API client. It does not run Apache, PHP, or
a database server inside the container. Database administrator packages are
host integrations and are not installed in the container image. Treat Docker
and Kubernetes as control-plane packaging for evaluation or limited
integration mode: they are not highly available and cannot provide the native
host-management surface. Use the systemd installation for full single-host
hosting. The production readiness report detects a Docker, Podman or
Kubernetes runtime and flags it with a Deployment Mode warning.

```sh
docker build -t stepanel:local .
ADMIN_TOTP_SECRET="$(openssl rand 20 | base32 | tr -d '=\n')"
printf 'Save and enroll this administrator TOTP secret before continuing: %s\n' "$ADMIN_TOTP_SECRET"
docker run --rm -p 127.0.0.1:8080:8080 \
  -e STEPANEL_TLS_TERMINATED=1 \
  -e STEPANEL_ADMIN_PASSWORD='use-a-password-manager' \
  -e STEPANEL_SESSION_SECRET="$(openssl rand -hex 32)" \
  -e STEPANEL_AUDIT_KEY="$(openssl rand -hex 32)" \
  -e STEPANEL_ADMIN_TOTP_SECRET="$ADMIN_TOTP_SECRET" \
  -e STEPANEL_ACCOUNT_KEY="$(openssl rand -hex 32)" \
  -e STEPANEL_ENVIRONMENT_KEY="$(openssl rand -hex 32)" \
  -e STEPANEL_BACKUP_SIGNING_KEY="$(openssl rand -hex 32)" \
  -e STEPANEL_BACKUP_ENCRYPTION_KEY="$(openssl rand -hex 32)" \
  -e STEPANEL_REQUIRE_OFFSITE_BACKUP=1 \
  -e STEPANEL_OFFSITE_TARGET='s3:bucket/stepanel' \
  -e STEPANEL_SKIP_QUOTA_CHECK=1 \
  -e RCLONE_CONFIG=/run/secrets/rclone.conf \
  -v "$PWD/rclone.conf:/run/secrets/rclone.conf:ro" \
  stepanel:local
```

The image can run with production safety settings and requires TOTP, an account key, an
environment key, a backup signing key (each at least 32 machine-generated
characters), a backup encryption key, and a working offsite rclone target. The
Docker example sets `STEPANEL_SKIP_QUOTA_CHECK=1` because ordinary container
filesystems do not provide the native `/var/www` user-quota contract; this is
evaluation/integration mode, not a substitute for the native production
installer. The generated keys above are
for a throwaway trial: for a real installation generate them once, store them in
your secret manager, and back them up, because encrypted environment state and
signed backups cannot be read without them. This local example binds the
published port to host loopback. `STEPANEL_TLS_TERMINATED=1` means the container
must be reachable only through a trusted HTTPS reverse proxy. For production
reverse-proxy deployments, use a private container network or explicit firewall
policy and configure `STEPANEL_TRUSTED_PROXY_CIDRS` for the proxy's actual
addresses; never publish the HTTP port directly to an untrusted network. Mount
provider credentials through your secret manager; do not bake them into the
image.

### Native installation status

There is no currently published stable release archive supported for a fresh
installation on Ubuntu 24.04. The latest stable archive, v0.7.0, has known
fresh-install defects on that platform; the `0.8` tag is an unsupported
pre-release snapshot. Do not use either archive to create a new host. See the
[version compatibility record](docs/COMPATIBILITY.md#supported-upgrade-paths)
before using an older archive for an existing installation.

For a disposable host or staging environment, the current-source guided
installer builds the panel, privileged broker, and automation CLI as your user
and starts the native installer.
It requires Git and either Go 1.21 or later, or curl/wget, tar, and sha256sum; the
[installation guide](docs/INSTALLATION.md#guided-install-from-current-source)
has copyable Ubuntu 24.04 prerequisite commands and explains the first-build
toolchain download. The latest packaged Ubuntu 24.04 + Caddy + MariaDB smoke
completed installation and a database-backed WordPress HTTPS recovery proof
([evidence](docs/lab-results/2026-11-22-ubuntu-packaged-first-host-smoke-a309055d.md));
this is a single disposable-host run, not certification of a published release
or production deployment:

```sh
git clone --depth 1 --branch main https://github.com/cyberducttape/StePanel.git
cd StePanel
./scripts/install-guided.sh
```

This is an Operator Beta path, not a production-certified release. Its
recommended profile is Ubuntu 24.04 + Caddy + MariaDB; review the current
[platform evidence and prerequisites](docs/INSTALLATION.md#supported-operating-systems)
before using a host. To explore only the interface without host changes, use
[`bash scripts/evaluate-local.sh`](#local-evaluation) instead.

The installer records the selected database engine/version, creates a restricted `stepanel` service account, writes the requested panel hostname into the selected webserver, and binds the control plane to `127.0.0.1:8090`. Caddy provisions HTTPS automatically; Apache installations must complete TLS termination before signing in.

Caddy installs include StePanel's pinned cache-enabled Caddy build. Managed
file-backed Caddy sites cache existing static assets (CSS, JavaScript, images,
and fonts) in a bounded in-memory cache for one hour; each object is capped at
128 KiB and the Otter cache pool is configured with a size of 1,024. PHP and
reverse-proxy app responses are not cached.
Administrators can clear the cache from **Customer & database administration →
Caddy performance**. Caching is enabled by default. Pass `--no-caddy-cache` to
`install.sh` or `scripts/install-guided.sh` to turn it off; pass `--caddy-cache`
to turn it back on during a later upgrade.

Native installation requires a working offsite target. For the guided source
path above, install rclone before starting setup. After you review the exact
host and stack support tier, the wizard offers to open `rclone config` if no
remote exists. It verifies the selected destination by writing, reading, and
deleting a probe object.
The installer safely copies the root configuration to
`/var/lib/ste-panel/credentials/rclone/rclone.conf`, which is owned by the
service account so OAuth token refreshes persist. Do not create
`/etc/stepanel/rclone.conf` by hand. For unattended `--config` installs,
`RCLONE_CONFIG` may point to an existing absolute rclone configuration file;
the installer stages it for the service and verifies the destination during
post-install readiness.

Safety-invariant bypasses (`STEPANEL_SKIP_QUOTA_CHECK`,
`STEPANEL_SKIP_STARTUP_DB_RECONCILE`, `STEPANEL_SKIP_STARTUP_HOST_RECONCILE`,
`STEPANEL_LAB_HTTP_COOKIES`, `STEPANEL_LAB_DIRECT_ROOT_BROKER`) exist only for
disposable lab hosts. The installer refuses to run while any of them is set in
the environment or in an existing `/etc/ste-panel.env`, unless you pass
`./install.sh --unsafe-lab`, which also records `STEPANEL_UNSAFE_LAB=1`. A
production panel refuses to start with a bypass but without that marker; with
it, startup logs a critical warning, writes a
`control_plane.safety_bypass_active` audit event, and
`/api/admin/production-readiness` reports a critical failure.

Nightly/manual installation smoke CI exercises real disposable systemd hosts
for AlmaLinux, Rocky Linux, Ubuntu, and Debian, including package installation,
service restart, synthetic site creation, and selected-webserver validation.

Verify release provenance and the GitHub attestation before installing on a
production host. The checksum authenticates download integrity; the release
page's SBOM and build-provenance attestation provide the corresponding supply
chain evidence. Building from source is a developer/contributor workflow:
see [Local development](#local-development) and keep it separate from the
normal operator installation path.

After installation, inspect the running binary and build provenance with:

```sh
/opt/stepanel/stepanel version
```

Run `stepanel dr-check` on a host to emit a secret-safe control-plane disaster
recovery manifest. It inventories state files, keys, Git trust material,
external rclone dependencies, site data, and regeneration-only helpers without
copying secret values. Use `stepanel backup-control-plane DEST` to create a
verified SQLite backup, and `stepanel restore-control-plane SOURCE --dry-run`
to validate a candidate before the guarded maintenance-window restore:
`stepanel restore-control-plane SOURCE --replace`.

The GoReleaser archive and native installer include `stepanelctl`, the
operator API client. Source builds create it with `make build`. Set
`STEPANEL_URL` and `STEPANEL_TOKEN` to use read-only inspection and
state-changing workflows such as site creation, backup/restore, migration,
and provisioning. `doctor` prints a readable checklist with each check's
result, diagnostic message, and next step; add `--json` for scripts. Without
`STEPANEL_TOKEN` (for example on a server you just installed), `sudo
stepanelctl doctor` checks the host's installation, services and local routes
instead, and says how to create the read-only token the full report needs.
Other inspection
commands return JSON:

```sh
stepanelctl doctor --production
stepanelctl doctor --json
stepanelctl sites list
stepanelctl site inspect example
stepanelctl jobs list
stepanelctl jobs watch site-create-<id>
```

`doctor --production` checks the production prerequisite report and exits
nonzero when readiness is critical, not configured, or unrecognized. `jobs
watch` polls durable job state until it reaches a terminal result.

## Quick workflows

- Migrate a cPanel account with the [cpmove guide](docs/CPMOVE_IMPORTS.md).
- Restore a WordPress `.wpress` archive with the [WordPress guide](docs/WPRESS_IMPORTS.md).
- Deploy and roll back a site through [Git releases](docs/GIT_DEPLOYMENTS.md).
- Run the [disposable lab](deploy/lab/README.md) before touching production data.

## Documentation

### Core References (Canonical Sources)

Read these to understand what StePanel is, does, and can do:

- **[docs/FEATURES.md](docs/FEATURES.md)** — Authoritative capability matrix and feature status
- **[docs/SECURITY.md](docs/SECURITY.md)** — Threat model, security boundaries, known limitations  
- **[docs/ROADMAP.md](docs/ROADMAP.md)** — Medium-term direction and planned work
- **[docs/CURRENT_STATUS.md](docs/CURRENT_STATUS.md)** — Where each 1.0 release gate stands today
- **[docs/V1_PRODUCTION_GATES.md](docs/V1_PRODUCTION_GATES.md)** — Authoritative 1.0 release gates

### Getting Started

- **[docs/INSTALLATION.md](docs/INSTALLATION.md)** — Installation, configuration, production setup
- **[docs/OPERATIONS.md](docs/OPERATIONS.md)** — Running and managing StePanel
- **[docs/SECRETS.md](docs/SECRETS.md)** — Backup, rotation, and disaster recovery procedures
- **[docs/TROUBLESHOOTING.md](docs/TROUBLESHOOTING.md)** — Diagnosing failed jobs, services, and installs

### Workflows by Use Case

- **[docs/CPMOVE_IMPORTS.md](docs/CPMOVE_IMPORTS.md)** — Migrate from cPanel
- **[docs/WPRESS_IMPORTS.md](docs/WPRESS_IMPORTS.md)** — Restore WordPress `.wpress` archives
- **[docs/ARCHIVE_IMPORTER.md](docs/ARCHIVE_IMPORTER.md)** — Import sites from other hosting providers
- **[docs/GIT_DEPLOYMENTS.md](docs/GIT_DEPLOYMENTS.md)** — Deploy and roll back via Git
- **[docs/CUSTOMER_WORKFLOWS.md](docs/CUSTOMER_WORKFLOWS.md)** — Multi-tenant operations and workflows
- **[docs/SHARED_HOSTING.md](docs/SHARED_HOSTING.md)** — Customer accounts, plans, and the shared-hosting beta boundary

### Architecture & Design

- **[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)** — System design and components
- **[docs/CODE_ORGANIZATION.md](docs/CODE_ORGANIZATION.md)** — Where code lives: root package, `internal/` packages, binaries
- **[docs/adr/](docs/adr/)** — Architecture Decision Records (immutable design history)
- **[docs/THREAT_MODEL.md](docs/THREAT_MODEL.md)** — Detailed threat analysis and mitigations

### API & Development

- **[docs/API_GUIDE.md](docs/API_GUIDE.md)** — API authentication, permissions, copyable workflows
- **[docs/openapi.yaml](docs/openapi.yaml)** — Machine-readable OpenAPI contract
- **[docs/DEVELOPER_WORKFLOWS.md](docs/DEVELOPER_WORKFLOWS.md)** — Contributor guide and local development

### Evidence & Case Studies

- **[docs/lab-results/2026-10-09-rocky9-kvm-certification.md](docs/lab-results/2026-10-09-rocky9-kvm-certification.md)** — Full recovery matrix, abrupt guest loss, and ENOSPC on a SELinux-enforcing KVM guest
- **[docs/REAL_HOST_FAILURE_MATRIX.md](docs/REAL_HOST_FAILURE_MATRIX.md)** — Which failure scenarios have real-host evidence
- **[docs/lab-results/](docs/lab-results/)** — All dated recovery and certification results
- **[docs/CASE_STUDY.md](docs/CASE_STUDY.md)** — Real-world backup and recovery example

### Integrations & Operations

- **[docs/INTEGRATIONS.md](docs/INTEGRATIONS.md)** — Cloud provider, DNS, and third-party integrations
- **[docs/RELEASING.md](docs/RELEASING.md)** — Release process and artifact generation
- **[docs/INCIDENT_LAB.md](docs/INCIDENT_LAB.md)** — Incident response procedures and drills

### Other Resources

- **[CHANGELOG.md](CHANGELOG.md)** — Version history and release notes
- **[docs/DOCUMENTATION_GUIDE.md](docs/DOCUMENTATION_GUIDE.md)** — How documentation is organized and maintained
- **[CONTRIBUTING.md](CONTRIBUTING.md)** — Contribution guidelines
- **[observability/README.md](observability/README.md)** — Metrics, logging, and monitoring
- **[Release artifacts](https://github.com/cyberducttape/StePanel/releases)** — Binary releases, checksums, SBOM

## API reference

The [API guide](docs/API_GUIDE.md) explains authentication, permissions,
copyable `curl` workflows, asynchronous jobs, backups, migrations, databases,
and customer scope. Use the versioned [OpenAPI contract](docs/openapi.yaml) as
the machine-readable endpoint, schema, response, and authorization reference.

## Configuration

Configuration is intentionally documented in the [installation guide](docs/INSTALLATION.md)
and [secrets/DR guide](docs/SECRETS.md), rather than duplicated on the landing
page. Those references include the complete environment-variable table,
production validation rules, key backup and rotation procedures.

Invalid numeric limits and unsafe production paths are rejected at startup
instead of silently falling back to defaults. Production state paths must be
absolute so service behavior does not depend on its working directory.

Set `STEPANEL_INSTALL_MAIL=1` during installation to install Exim, Dovecot,
and SpamAssassin.

Set `STEPANEL_INSTALL_FTP=1` to install and enable vsftpd. The panel reports
vsftpd in the service inventory. Local users are chrooted to their site root
and passive ports default to `40100-40200`; configure FTPS and create
least-privilege site users before allowing external access. Plain FTP should
only be used on a trusted management network.

Set `STEPANEL_INSTALL_NODE=1 STEPANEL_NODE_VERSIONS=20.18.0,22.14.0` to install
Node versions through NVM. The panel can select an installed version per site
and generate a validated reverse proxy for a local app backend in the selected
webserver.
Managed apps are supervised by per-site systemd units and can be started,
stopped, or restarted through the authenticated API.

Set `STEPANEL_INSTALL_SECURITY=1` to install ClamAV, inotify-based PHP
monitoring, and recoverable quarantine handling. This is a defense-in-depth
layer, not a guarantee against all malware; keep applications patched and use
least-privilege service accounts.
Mailbox contents are preserved in the private mail root and reported by the
restore job; activation still requires destination domain, mailbox, DNS, TLS,
and credential mapping.

## Roadmap

The road to 1.0 is about evidence, not new features: repeated real-host
failure-recovery runs, upgrade and rollback tooling, a stable API policy, and
a security review. [CURRENT_STATUS.md](docs/CURRENT_STATUS.md) tracks where
each release gate stands; see the [roadmap](docs/ROADMAP.md) for the full
plan.

## License

StePanel is released under the [MIT License](LICENSE).
