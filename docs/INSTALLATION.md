# Installation guide

## Choose the right first step

| If you want to… | Start here |
| --- | --- |
| Check whether a fresh server is suitable | Run the bootstrap doctor below; it works before StePanel or `stepanelctl` is installed. |
| Preview the interface without changing a host | [Local evaluation](../README.md#local-evaluation). It needs Git, Bash, `flock` from util-linux, and either Go 1.21+ with automatic toolchain selection or curl/wget, tar, and sha256sum to bootstrap the pinned compiler. GNU Make is optional. |
| Try real host integration | Use the [tested-binary Operator Beta path](#guided-install-from-current-source) on a disposable or staging server. Recommended profile: Ubuntu 24.04 + Caddy + MariaDB. |
| Install customer production workloads | **Stop here for now.** No published stable archive is certified for a fresh install; production remains NO-GO pending the gates below. |

### Read-only compatibility check

Use the independently verified bootstrap procedure below before running
installer code. For development or evaluation only, the mutable-main shortcut
can check a new server without installing packages or building StePanel:

```sh
curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash -s -- --doctor
```

Add `--json` for a machine-readable, credential-free host report. The doctor
is read-only and returns a nonzero exit status when a requirement needs
attention. Quota state that cannot be verified without root or quota tools is
reported for follow-up, never treated as ready.

The report separates `host_readiness` from `support_status`. A host can have
all prerequisites confirmed while its distribution remains `UNVALIDATED`; in
that case the overall status is `UNVALIDATED` and the doctor exits 4. Use a
documented baseline for normal installation, or reserve unvalidated systems
for disposable staging. Exit statuses are 0 ready, 1 changes needed, 2
required checks incomplete, 3 unsupported, and 4 unvalidated distribution.

### Verify the bootstrap before running it

The verified bootstrap path is the recommended staging installation method.
It downloads the commit-specific
artifact and verify its GitHub provenance before executing the script. This
requires `curl`, `tar`, `sha256sum`, and the GitHub CLI (`gh`) to be installed
already:

```sh
set -eu
base=https://github.com/cyberducttape/StePanel/releases/download/edge-builds
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
curl -fsSL "$base/edge-latest.txt" -o "$work/edge-latest.txt"
commit=$(sed -n 's/^commit=\([0-9a-f]\{40\}\)$/\1/p' "$work/edge-latest.txt")
test "${#commit}" = 40
archive="stepanel-bootstrap-$commit.tar.gz"
curl -fsSL "$base/$archive" -o "$work/$archive"
curl -fsSL "$base/$archive.sha256" -o "$work/$archive.sha256"
(cd "$work" && sha256sum --check "$archive.sha256")
gh attestation verify "$work/$archive" --repo cyberducttape/StePanel \
  --cert-identity 'https://github.com/cyberducttape/StePanel/.github/workflows/edge-binaries.yml@refs/heads/main' \
  --source-ref refs/heads/main
test "$(tar -tzf "$work/$archive")" = "commit.txt
scripts/get-stepanel.sh"
test "$(tar -xOf "$work/$archive" commit.txt)" = "commit=$commit"
tar -xzf "$work/$archive" -C "$work" --no-same-owner --no-same-permissions
STEPANEL_GET_PINNED_COMMIT="$commit" bash "$work/scripts/get-stepanel.sh" --edge --staging-only
```

The archive contains only the bootstrap script and its full source commit.
The Edge workflow creates it from the exact commit that passed CI, then
checksums and attests it. The bootstrap pins the checkout and required binary
bundle to that commit, even if a newer commit is published before setup
finishes. The normal Edge bundle still verifies its own provenance before
installation. The versioned v0.7.0 release predates this bootstrap artifact
and does not support a fresh install; production remains blocked by the
release gates below.

On a fresh Ubuntu 24.04 staging server, as root or as a sudo user:

Run the bootstrap without options for an interactive welcome menu. It offers
the read-only compatibility check, a local demo, a tested staging install, and
advanced staging options. Each choice enters the same guarded command-line
flow shown below. This tested Edge channel is for staging; a versioned Beta
release has not been published.

```sh
curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash -s -- --edge --staging-only
```

This selects the latest main commit that passed CI and has published binaries
for your server architecture. The checkout is pinned to that tested commit,
even if a newer push has not finished CI. It creates a
clearly labeled test installation without requiring backup provider credentials. It keeps quota and service-isolation checks enabled.
The panel displays a persistent staging warning; never put customer production
data on this host. To configure and verify offsite backup storage during staging tests, omit
`--staging-only`. Do not use this Beta path for customer production. The default
stable channel exits before host changes until a supported fresh-install release
is published.

[`scripts/get-stepanel.sh`](../scripts/get-stepanel.sh) installs the
bootstrap and preflight packages (`git curl tar coreutils python3 util-linux
iproute2 sudo`, plus `rclone` for the production profile), offers the guided
[quota helper](#enable-quotas-on-a-typical-vps) when `/var/www` or `/home`
lacks enforced user quotas (skipped with `--dry-run`), creates a
`stepanel-admin` sudo account with
[`bootstrap-root-user.sh`](../scripts/bootstrap-root-user.sh) when run as root
for a normal installation,
shows and confirms a bootstrap plan before host modifications, then clones or
fast-forwards `~/StePanel` only if its remote, branch, upstream, and complete
worktree match the request; mismatched or modified checkouts are refused, and
`--dir` selects a separate checkout. Quota changes have their own confirmation.
It then runs the [guided installer](#guided-install-from-current-source)
below. The guided installer presents a separate host plan and confirmation.
`--dry-run` skips automatic package installation and account creation; when run as root it requires an existing sudo account. It still
downloads or updates the checkout, builds local binaries, and may save guided
settings or rclone credentials, so it is a host-installation plan preview, not
a read-only run of the entire bootstrap. Options such as `--take-over-host` and
`--no-caddy-cache` are passed through, and `--dir DIR` chooses the checkout.
The `--staging-only` option omits rclone from bootstrap prerequisites and
selects the persistent non-production profile described above.
Add `--preview` (`… | bash -s -- --preview`) to run the loopback-only
[local evaluation](../README.md#local-evaluation) instead. Prefer to read the
script before running it? Download it with `curl -fsSLO` and read it before running it with `bash`.

### Verify the Edge bootstrap before running it

The one-line command above fetches the bootstrap from the moving `main` branch.
For a verifiable alternative, install the GitHub CLI on the target host and
run the following commands there. They download the commit-specific bootstrap
archive published by the Edge workflow. The workflow publishes a SHA-256 file
and a GitHub build-provenance attestation for the archive. Verify both before
extracting or executing it:

```bash
set -Eeuo pipefail
work=$(mktemp -d)
cleanup() {
  python3 - "$work" <<'PY'
from pathlib import Path
import sys

root = Path(sys.argv[1])
for path in [root / "edge-latest.txt", *root.glob("stepanel-bootstrap-*.tar.gz*"),
             root / "commit.txt", root / "scripts/get-stepanel.sh"]:
    path.unlink(missing_ok=True)
for path in [root / "scripts", root]:
    try:
        path.rmdir()
    except OSError:
        pass
PY
}
trap cleanup EXIT
gh release download edge-builds --repo cyberducttape/StePanel \
  --pattern edge-latest.txt --dir "$work"
commit=$(sed -n 's/^commit=\([0-9a-f]\{40\}\)$/\1/p' "$work/edge-latest.txt")
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo 'Invalid Edge commit pointer' >&2; exit 1; }
archive="stepanel-bootstrap-${commit}.tar.gz"
gh release download edge-builds --repo cyberducttape/StePanel \
  --pattern "$archive" --pattern "$archive.sha256" --dir "$work"
(cd "$work" && sha256sum --quiet -c -- "$archive.sha256")
gh attestation verify "$work/$archive" --repo cyberducttape/StePanel \
  --cert-identity 'https://github.com/cyberducttape/StePanel/.github/workflows/edge-binaries.yml@refs/heads/main' \
  --source-ref refs/heads/main
mapfile -t members < <(tar -tzf "$work/$archive")
[[ ${#members[@]} == 2 && ${members[0]} == commit.txt &&
   ${members[1]} == scripts/get-stepanel.sh ]] || {
  echo 'Unexpected bootstrap archive contents' >&2
  exit 1
}
[[ $(tar -xOf "$work/$archive" commit.txt) == "commit=$commit" ]] || {
  echo 'Bootstrap archive commit does not match the published pointer' >&2
  exit 1
}
tar -xzf "$work/$archive" -C "$work" --no-same-owner --no-same-permissions
echo "Verified StePanel bootstrap source commit $commit"
bash "$work/scripts/get-stepanel.sh" --edge --staging-only
```

The Edge bootstrap prints the selected tested source commit and its installation
plan, then asks before host changes. Keep `--staging-only` for evaluation; it
does not make the installation suitable for customer production. Source
compilation remains a separate explicit channel.

The rest of this guide describes each step that command automates.

The local preview has no production login and must stay on loopback. The native
installer changes host services and requires verified offsite backup storage;
it is not needed just to look around. The source-based Beta installer builds
the matching binaries as a normal sudo user before requesting root access, but still requires a
checkout and a first-build toolchain download. See the evidence matrix below
before choosing a host or stack.

## Supported operating systems

The installer supports systems with `apt-get` (Debian/Ubuntu) or `dnf` (Fedora, Rocky, Alma, and compatible RHEL-family systems). It installs Caddy, Apache, or OpenLiteSpeed, MySQL/MariaDB/PostgreSQL, PHP-FPM, ACL and archive utilities, and StePanel.

Support tiers are intentionally explicit. The following combinations have
passed disposable installed-host smoke checks, but StePanel remains Operator
Beta until the production gates in [V1_PRODUCTION_GATES.md](V1_PRODUCTION_GATES.md)
are closed. The latest packaged Ubuntu 24.04 + Caddy run completed one
recovery-matrix iteration; the latest Rocky Linux 9 + Caddy KVM run exercised
native nftables routing and one app rollback guest-loss boundary. AlmaLinux 9
+ Apache and Rocky Linux 9 + Apache have earlier exact-source install evidence;
the other table combinations rely on earlier six-host smoke evidence. These
results do not meet the documented repeated-certification requirement. A
smoke pass is not production certification. For the most evidence-backed
first installation, use **Ubuntu 24.04 + Caddy + MariaDB**:

| Platform combination | Tier | Evidence / policy |
| --- | --- | --- |
| Ubuntu 24.04 + Apache + MariaDB | Beta; repeat acceptance pending | Earlier [six-host run](lab-results/2026-11-20-six-host-install-smoke-059ba72.md), 1 iteration |
| Ubuntu 24.04 + Caddy + MariaDB | Recommended Beta profile | Exact-source `7090024f` passed the packaged install smoke, Python 3.12 runtime-change check, and one recovery-matrix iteration; WordPress recovery measured 6.986 s ([run 47088061839](https://github.com/cyberducttape/StePanel/actions/runs/47088061839)). Its container lacked project quotas and nftables. Native owner-port routing and app rollback recovery also passed on Rocky Linux 9 KVM ([run 47067259098](https://github.com/cyberducttape/StePanel/actions/runs/47067259098)); that is one guest-loss iteration, not physical-host or repeated certification. The end-to-end cache-hit and public-purge checks are documented separately for source `5fc93c09` in the [reviewed cache smoke report](lab-results/2026-12-02-current-source-caddy-cache-public-api-smoke-5fc93c0.md). |
| AlmaLinux 9 + Apache + MariaDB | Beta; repeat acceptance pending | Exact-source `07726007` install smoke; WordPress recovery measured 7.522 s ([report](lab-results/2026-11-23-el9-first-install-phpcurl-fallback-07726007.md)); repeat acceptance pending |
| AlmaLinux 9 + Caddy + MariaDB | Beta; repeat acceptance pending | Earlier [six-host run](lab-results/2026-11-20-six-host-install-smoke-059ba72.md), 1 iteration |
| Rocky Linux 9 + Apache + MariaDB | Beta; repeat acceptance pending | Exact-source `07726007` install smoke; WordPress recovery measured 7.576 s ([report](lab-results/2026-11-23-el9-first-install-phpcurl-fallback-07726007.md)); repeat acceptance pending |
| Rocky Linux 9 + Caddy + MariaDB | Beta; repeat acceptance pending | Earlier [six-host run](lab-results/2026-11-20-six-host-install-smoke-059ba72.md), 1 iteration |
| Debian 12 | Experimental | Installer coverage exists; not in the six-combination installed-host matrix |
| Debian 13 | Unsupported until certified | No current install evidence |
| AlmaLinux 8, Ubuntu 22.04 | Unsupported | No current release certification |

Caddy and MariaDB are the installer defaults, matching the recommended
Ubuntu 24.04 + Caddy + MariaDB profile. The smoke matrix validates distro-default
PHP-FPM packages with MariaDB; it does not certify PHP minor versions,
PostgreSQL/MySQL alternatives, OpenLiteSpeed, or every SELinux/filesystem
configuration. OpenLiteSpeed remains operator-integrated and uncertified until
its repository, listener/template, PHP routing, and upgrade paths receive
equivalent disposable-host coverage. The executable matrix is published in
`.github/workflows/install-smoke.yml` and
`.github/workflows/quota-install-smoke.yml`.

Caddy installations enable the bounded static asset cache by default. The
administrator workspace shows its status and provides **Clear Caddy cache**
under **Customer & database administration → Caddy performance**. Use
`--no-caddy-cache` with either installer to opt out; a later upgrade can turn
it back on with `--caddy-cache`. Dynamic PHP pages and reverse-proxy apps are
excluded from this cache.

Production installs require user quotas on `/var/www`. Git deployments and
release pipelines also need project quotas there. The exact mount options
depend on the filesystem; follow the checklist below before installation.
Without project quotas the installer prints a warning and completes, but Git
deployment and release-pipeline features refuse to run.

### Prepare filesystem quotas

#### Enable quotas on a typical VPS

Most VPS images use a single ext4 root filesystem without quotas. On those,
run (the one-command installer offers this for you):

```sh
sudo bash scripts/enable-quotas.sh          # shows the change, asks first
sudo bash scripts/enable-quotas.sh --check  # report only, changes nothing
```

[`scripts/enable-quotas.sh`](../scripts/enable-quotas.sh) installs the
`quota` tools (and, on Ubuntu kernels that lack the module,
`linux-modules-extra-$(uname -r)`), adds `usrquota,grpquota` to the matching
`/etc/fstab` entries after saving a timestamped backup, verifies the edited
file with `findmnt --verify`, remounts in place, builds the journaled quota
files with `quotacheck`, and turns quotas on. Before changing filesystems it
stores a root-only recovery transaction under `/var/lib/stepanel-quota-setup`
with the original fstab, live mount options, per-type user/group quota state,
and existing quota databases. A failed command attempts rollback immediately;
if the process or host stops abruptly, the next apply invocation reconciles
that journal before starting another change. Existing quota databases are
refreshed without `quotacheck -c` and are restored from their snapshots if the
transaction fails. `--check` reports an interrupted transaction without
changing it. The helper does not handle XFS, which can only enable quotas while
mounting; it prints the manual steps instead. Project quotas for Git
deployment still need the ext4 `project` feature, which can only be added
offline, so follow the manual steps below for those.


The installer checks that user quotas are actively enforced on the filesystems
containing both `/var/www` and `/home`. This protects sites and restore staging
from consuming unbounded disk space. Git deployment additionally needs project
quotas on `/var/www`. The preflight is read-only; it will not rewrite
`/etc/fstab`, remount filesystems, or change filesystem features.

Inspect the actual mounts first:

```sh
findmnt -no SOURCE,FSTYPE,TARGET,OPTIONS -T /var/www
findmnt -no SOURCE,FSTYPE,TARGET,OPTIONS -T /home
```

For **ext4**, the mount options must enable user quotas (`usrquota`) and, for
Git deployment, project quotas (`prjquota`). The filesystem also needs the
ext4 `quota` and `project` features. For **XFS**, use its mount-option names
`uquota` and, for Git deployment, `pquota`. Record the current mount and
`/etc/fstab` configuration before changing it. If `/var/www` or `/home` shares
the root filesystem, quota changes affect that whole filesystem; plan a
maintenance window and ensure you have console access before remounting or
rebooting.

Do not run `mkfs`, `tune2fs`, or a quota initialization command copied from a
generic example against a filesystem containing data. Enabling ext4 quota
features on an existing filesystem may require unmounting it and can require
filesystem-specific recovery steps. Follow the [RHEL ext4 quota procedure](https://docs.redhat.com/en/documentation/red_hat_enterprise_linux/9/html/managing_file_systems/limiting-storage-space-usage-on-ext4-with-quotas_managing-file-systems)
or [RHEL XFS quota procedure](https://docs.redhat.com/en/documentation/red_hat_enterprise_linux/9/html/managing_file_systems/assembly_limiting-storage-space-usage-on-xfs-with-quotas_managing-file-systems)
for the matching filesystem, adapted to your distribution. Then rerun the
installer preflight. If you cannot enable quotas safely, stop and use a
loopback-only `bash scripts/evaluate-local.sh` preview; it does not install host services or
manage real websites. Do not bypass production quota checks.

With the ext4 `quota` feature, and on XFS, the kernel enables quotas while
mounting, so the distribution `quotaon.service` (`quotaon -aug`) fails with
`File exists` at boot although enforcement is active. The installer adds the
drop-in `/etc/systemd/system/quotaon.service.d/stepanel-kernel-quota.conf`,
which runs the same command through `/usr/local/sbin/stepanel-quotaon-boot`.
The wrapper still logs quotaon's output and keeps the unit failed when any
mounted filesystem whose `/etc/fstab` entry requests user or group quotas
does not report them on. If `quotaon.service` is failed after installation,
inspect `journalctl -b -u quotaon.service` for the named filesystem.

The default is `STEPANEL_WEBSERVER=caddy`. Set `STEPANEL_WEBSERVER=apache` or
`STEPANEL_WEBSERVER=openlitespeed` to opt into another webserver. OpenLiteSpeed
installations require the OpenLiteSpeed package repository to be configured;
the installer verifies that `lswsctrl` is available. Apache-specific optional
integrations (ModSecurity and the Certbot Apache plugin) require an explicitly
selected Apache install and are rejected for Caddy or OpenLiteSpeed.
OpenLiteSpeed reverse-proxy snippets are managed by the bundled helper and
written below `/usr/local/lsws/conf/vhosts/stepanel/proxy`; include that
directory from the target OLS listener/vhost rewrite configuration before
serving traffic. PHP site-vhost provisioning uses the root-owned
`stepanel-ols-vhostctl` helper and requires `/etc/stepanel-ols-vhost.template`.
The template is rendered with `{{SITE}}`, `{{DOMAIN}}`, and `{{ROOT}}`
placeholders and must be included by the target OLS listener/vhost. Validate
the template against the host's OpenLiteSpeed configuration before enabling
customer traffic.
Caddy installs import `/etc/caddy/stepanel.d/*.caddy`. Root-owned helpers write
validated, rollback-safe PHP site and `reverse_proxy` definitions there and
validate/reload the complete Caddyfile after each change. Caddy manages HTTPS
certificates automatically. So that reloads do not reset waiting connections, the
installer enables `net.ipv4.tcp_migrate_req` in
`/etc/sysctl.d/60-stepanel-caddy.conf`; kernels before 5.14 do not have it.
Apache route and proxy helpers share one lifecycle
lock. They validate the complete Apache configuration, reload only a service
that was already active, and verify the requested route revision through a
loopback request before reporting success. Apache graceful activation sends
`SIGUSR1` through systemd to the tracked main process instead of invoking the
unit's `ExecReload` command, which could start Apache outside its service if
the original process exited during a reload race. If systemd cannot deliver
the signal, the operation fails and its rollback path verifies service and
route recovery. A failed activation restores the
previous file from a same-filesystem snapshot, reapplies its SELinux label,
validates again, and checks the old route revision when the previous file has
one. For a legacy route without a marker, the helper says that it cannot
distinguish the old response from Apache's fallback vhost. If Apache was
already stopped, route changes fail without starting it. Operators can inspect the
Apache unit journal, configuration validation output, path permissions, SELinux
labels, recent kernel messages, and host disk/memory state from the reported
failure diagnostics. These checks improve the mutation contract but do not
replace the pending Rocky KVM and six-host installation runs listed above.
Apache `.htaccess` migrations are described in
[`HTACCESS_MIGRATION.md`](HTACCESS_MIGRATION.md).

## Guided install from current source

The guided installer is available on current `main`, but is **not included in
the published v0.7.0 release archive**. The latest non-publishing versioned
`v0.9.0` candidate from exact source `9f04157` passed a disposable Ubuntu
24.04 + Caddy + MariaDB install and WordPress HTTPS/database recovery proof
(7.236 s); see the [candidate report](lab-results/2026-11-24-v0.9.0-ubuntu-install-45365861546.md).
The candidate host lacked project quotas, so Git deployment correctly refused
to run; this result does not prove quota enforcement. The candidate is Beta
evidence, not a supported tagged release or production certification. It was
not published. The currently published stable archive cannot perform a fresh
installation on Ubuntu 24.04; see [tagged release status](#tagged-release-status).
For current-source Beta installation, use the guided path below only on a
disposable or staging host.

### Pre-built binaries

For each `main` commit that passes CI integration, the **Edge binaries**
workflow publishes static Linux binaries (amd64 and arm64) of StePanel, its
root broker, `stepanelctl` and StePanel's Caddy build on the `edge-builds`
pre-release. The `--edge` bootstrap resolves the latest successful CI
publication, then checks out the exact commit named by its `edge-latest.txt`
pointer. When that checkout is clean, the guided installer downloads the
matching bundle instead of installing Go and compiling. It uses the bundle
only if:

- the download is complete and matches its SHA-256 file;
- `gh attestation verify` confirms the archive digest and the exact StePanel
  Edge workflow identity; Edge bootstrap installs GitHub CLI from its official
  signed package repository (the Ubuntu/Debian keyring is SHA-256 pinned);
- it contains exactly the four expected programs, as regular files;
- the StePanel programs record, in Go's build information, that they were
  built from this exact commit with no local changes.
- Caddy reports the pinned `v2.11.4` version and contains the required cache
  and Otter storage modules at their pinned versions.

The `--edge` channel stops with a clear error if its bundle cannot be verified;
it never unexpectedly falls back to a memory-intensive source build. The
`--nightly` channel may compile when the newest commit has no bundle, and
`--source` always compiles. The bundle comes from
the same GitHub repository over HTTPS as the source checkout, so it rests on
the same trust. Each bundle also carries a GitHub build-provenance
attestation you can check independently:
`gh attestation verify stepanel-edge-COMMIT-linux-amd64.tar.gz --repo cyberducttape/StePanel`.
Bundles appear shortly after CI passes, and the 30 newest commits are kept.
Use `--nightly --staging-only` for the newest development snapshot or
`--source --staging-only` to explicitly build it on the host.

### Build resources

When no pre-built bundle is used, installing from source compiles StePanel
and a custom Caddy on the server. The one-command bootstrap checks first
whether the bundle exists and applies the limits below only when it does not.
Measured on 2026-12-06 with two compile jobs and cold build caches, as a
2-CPU VPS runs it:

| Build step | Peak memory | Time | Build cache |
| --- | --- | --- | --- |
| StePanel, broker and CLI | 1.1 GiB | 2 min | 209 MiB |
| Caddy with StePanel's modules | 2.0 GiB | 3 min | 725 MiB |

The peaks are cgroup totals, including reclaimable page cache, so they are an
upper bound. The one-command bootstrap and `scripts/install-build-preflight.sh`
therefore require at least **2 GiB of RAM plus swap**, with no tighter cgroup
memory limit on the session; 2 GiB free in the active temporary directory;
512 MiB free on the checkout filesystem; and 2 GiB across the Go build and
module cache filesystems. The bootstrap staging directory uses `TMPDIR`; Go's
temporary compilation files use `GOTMPDIR`, which defaults to `TMPDIR`. Each
temporary filesystem must have the 2 GiB temporary-space budget. If both paths
share a filesystem, that budget is counted once. The preflight also reads
`GOCACHE`, `GOMODCACHE`, `GOPATH`, and `XDG_CACHE_HOME`, so separate `/tmp`,
checkout, and cache mounts are checked where they will actually be used. A
1 GB VPS can build after
adding swap:

```bash
sudo fallocate -l 2G /swapfile && sudo chmod 600 /swapfile
sudo mkswap /swapfile && sudo swapon /swapfile
```

Add `/swapfile none swap sw 0 0` to `/etc/fstab` to keep it after a reboot.
The running panel needs far less memory than the build.

The build uses only the Go version `go.mod` pins. An installed Go of exactly
that version is used. Otherwise the pinned release is downloaded and checked
against its SHA-256 sum, and every build, Caddy included, runs with
`GOTOOLCHAIN=local` so the environment cannot switch compilers.

On Ubuntu 24.04, install Git and the small host utilities used by the
bootstrap (curl, tar, and coreutils):

```sh
sudo apt-get update
sudo apt-get install -y git curl tar coreutils rclone
```

You do not need to configure a remote first. The wizard can open `rclone config`
after it confirms the host support tier, then tests write, read, and
delete access before asking for administrator credentials. The `rclone`
program itself must be installed; the read-only preflight prints the package
command if it is missing. See
[Prepare offsite storage](#prepare-offsite-storage) for provider and
headless-server guidance.

The source bootstrap checks its build requirements before downloading a
compiler: Git, Bash, Python 3, curl or wget, tar, sha256sum, flock, and at least
2 GiB free in temporary storage plus 512 MiB in the checkout. Install them on
Ubuntu/Debian with `sudo apt-get install git bash python3 curl tar coreutils
util-linux`; on RHEL/Fedora use `sudo dnf install git bash python3 curl tar
coreutils util-linux`. The host preflight separately checks the supported OS,
systemd, filesystem quotas, rclone, Python 3, and `ss` (package `iproute2` on
Ubuntu/Debian or `iproute` on RHEL/Fedora). It reports all detected blockers
and repair commands together. If Go is missing, too old, unrecognized, or forced
toolchain mode, it downloads the repository-pinned Go 1.26.12 compiler into a
temporary directory, verifies its published SHA-256, and removes it after the
build. It does not install Go or modify host packages. Automatic bootstrap
supports Linux amd64 and arm64. With a suitable installed Go version, Go's
default automatic toolchain selection downloads the pinned compiler as usual.
The build and installer must stay together because the installer uses helpers
and assets from that checkout:

```sh
git clone --depth 1 --branch main https://github.com/cyberducttape/StePanel.git
cd StePanel
./scripts/install-guided.sh
```

#### VPS providers that initially give you only root

Use the provider's web console for this one-time bootstrap. On Ubuntu/Debian:

```sh
apt-get update && apt-get install -y git
git clone --depth 1 --branch main https://github.com/cyberducttape/StePanel.git /opt/StePanel
bash /opt/StePanel/scripts/bootstrap-root-user.sh
```

On Rocky/Alma/Fedora, install Git with `dnf install -y git` first. The helper
installs `sudo`, creates `stepanel-admin`, prompts you to set its password,
and adds it to the system's sudo group. Connect as that account, clone the
checkout into its home directory, and run `bash scripts/install-guided.sh`.
The build runs as the normal user. This does not enable root SSH or password
SSH login; add SSH keys through the provider console before disconnecting if
you use key-based access.

The guided path has four phases:

1. **Read-only preflight.** It checks build tools first, then through `sudo`
   checks the OS support tier, systemd, user quotas on `/var/www` and `/home`,
   `rclone`, Python 3, and the socket inspection tool `ss`.
   It lists all blockers together with a repair and copyable recheck command.
   Missing requirements stop setup before Go downloads or host changes. To
   rerun the check later, use `sudo bash scripts/install-host-preflight.sh`.
2. **Build.** For a clean checkout of a published `main` commit, the script
   downloads and verifies that commit's [pre-built binaries](#pre-built-binaries)
   and skips the rest of this step. Otherwise it builds the panel, privileged
   broker, and automation CLI as your normal user. If needed, it downloads the pinned Go toolchain to
   a temporary directory and verifies its checksum; it does not install Go or
   run Go as root. After setup, it builds only the native Caddy cache binary
   when Caddy is the selected web server.
3. **Setup.** The wizard shows the support evidence for the selected host and
   stack before asking for credentials. If no rclone remote is configured, it
   offers to open `rclone config`, then verifies write, read, and delete access
   at the selected destination before setup continues. See
   [Prepare offsite storage](#prepare-offsite-storage) for headless-server
   setup. Your administrator account's private rclone config is copied during
   installation to
   `/var/lib/ste-panel/credentials/rclone/rclone.conf`, owned by the StePanel
   service account with mode `0600` so OAuth token refreshes can be persisted.
   The credential directory is mode `0700`; `/root` is not made readable to
   StePanel. The wizard looks the panel hostname up in public DNS (asking
   1.1.1.1 or 8.8.8.8 directly, so `/etc/hosts` cannot hide a missing record)
   and compares the answer with this server's public addresses. A missing A
   record, an A record pointing at another machine, or a stale AAAA record is
   explained with the fix; you can check again, enter another name, or
   continue and fix DNS later. It does not test the firewall: allow inbound
   ports 80 and 443 before expecting trusted HTTPS. SMTP or HTTPS webhook alerts can be configured in
   the wizard; if skipped, operational health reports them as pending.
4. **Install.** The native installer repeats the preflight before making host
   changes and shows its change plan. It asks before adopting or stopping any
   previously unmanaged web server, including one matching the selected stack.
   Unknown processes listening on ports 80 or 443 must be inspected and stopped
   before installation. Pass `--take-over-host` only when you intend StePanel to take ports
   80 and 443 from that service.

The production profile requires a tested offsite backup destination and
enforced user quotas. The explicit `--staging-only` profile defers backup
storage but retains enforced user quotas, production security settings, and
tenant service isolation; it displays an always-visible warning and should be
used only for test workloads. The local evaluation command above is the safe way to
preview without host changes; it has no production login and must not receive
customer data or be exposed to a network. If installation stops after host
changes begin, do not immediately rerun it. The installer names a root-only
journal under `/var/lib/stepanel/install-journal/`; read its final records and
follow `docs/INSTALLER_RECOVERY.md`. Package/repository changes and some service
or filesystem effects need manual review even if StePanel files were rolled
back.

**Alternative manual build:** use `make build` followed by
`sudo ./install.sh --guided` from the same checkout.
The installer places the API automation client at
`/usr/local/bin/stepanelctl`; release archives include the same client for
manual use. See the [API guide](API_GUIDE.md) for token setup and commands.

After core readiness succeeds, the installer prints a separate verification
report. Its local reverse-proxy and local TLS checks do not prove external
connectivity. Its **Public DNS** line queries public resolvers with `dig`
and reports PASS, ACTION NEEDED (with the fix for each wrong or missing
record), or PENDING when DNS could not be queried from the host. Login from
another network remains pending until you verify it yourself.

#### Configure operator alerts after installation

If you skipped alert setup or need to change providers later, run the guided
configuration command as root:

```sh
sudo stepanelctl alerts configure email
sudo stepanelctl alerts configure webhook
```

The command asks for provider settings, hides passwords and signing secrets,
shows the destination before applying it, and restarts the panel and worker.
Email and webhook settings can be configured independently; configuring one
keeps the other destination. Settings are stored in a root-only override file. Afterward, open
**Admin → Security** and choose **Send test alert**. To remove all destinations,
run `sudo stepanelctl alerts clear` and confirm the change.

If you only want to explore the interface, stop before this step and run
`bash scripts/evaluate-local.sh` from the checkout. It is a loopback-only demo
and does not install host services, require offsite storage, or change the
server. It has no
production login and must never receive customer data or be exposed to a
network. The native guided installer below is for a real host and requires
verified offsite backup storage.

### Prepare offsite storage

The native install requires an offsite destination. Configure it as the same
administrator account that runs `scripts/install-guided.sh`, or let the wizard
open rclone's setup after you review the supported host and stack. Do not run
`sudo rclone config`: the wizard runs as your administrator account and would
not see root's private configuration.

```sh
rclone config
rclone listremotes
```

In the interactive setup, choose **New remote**, give it a short name such as
`backups`, and select your storage provider. Follow that provider's prompts
for its bucket/container, region, and credentials. Keep the configuration
private; do not paste credentials into a shell command or make `/root`
readable by the `stepanel` service. The installer stores a mode `0600` copy
at `/var/lib/ste-panel/credentials/rclone/rclone.conf` in a mode `0700`
directory so the service can safely persist OAuth token refreshes.

#### Choose the provider in rclone

Use the storage account you already have, then select its matching entry in
rclone's provider list. If you are not sure which details to enter, ask the
storage provider for these before starting:

| Storage provider | Select in rclone | Have ready |
| --- | --- | --- |
| Amazon S3 or S3-compatible storage | **Amazon S3** | Bucket name, region, and an access key for that bucket. For a non-AWS provider, also have its S3 endpoint. |
| Backblaze B2 | **Backblaze B2** | Bucket name and an application key restricted to that bucket. |
| Google Drive | **Google Drive** | Access to the Google account in a browser to approve rclone. |
| Microsoft OneDrive | **Microsoft OneDrive** | Access to the Microsoft account in a browser to approve rclone. |
| SFTP storage | **SSH/SFTP** | Server name, username, port (usually 22), and password or private key. Check the server's SSH host key the first time it connects. |

Read the matching [rclone S3](https://rclone.org/s3/),
[Backblaze B2](https://rclone.org/b2/), [Google Drive](https://rclone.org/drive/),
[OneDrive](https://rclone.org/onedrive/), or [SFTP](https://rclone.org/sftp/)
guide for provider-specific screens and options. StePanel's test needs to
write, read, and remove a small temporary object at the chosen path, so the
credential must allow those actions there. StePanel does not remove completed
backups from your provider. If you enable immutable storage, configure its
retention policy separately and review [the Object Lock guide](OFFSITE_OBJECT_LOCK.md).

On a headless server, a provider may ask rclone to open a browser. Use rclone's
[headless setup instructions](https://rclone.org/remote_setup/) for that
provider's authorization flow, or configure the remote on a trusted machine
and transfer the private config file securely to the server. The wizard lists
configured remote names; choose a destination such as
`backups:stepanel-backups`. It then writes, reads, and deletes a temporary
probe object at that exact destination before it asks for administrator
credentials, so permissions or configuration problems fail early. See
rclone's [interactive configuration guide](https://rclone.org/commands/rclone_config/)
for provider-specific options.

The guide walks through seven steps. You can accept the recommended choices
where shown; the installer explains each item before asking for confirmation:

1. **Panel address**: a full hostname whose DNS points at the server.
2. **Install profile**: press Enter for the recommended Caddy + MariaDB stack
   with automatic HTTPS, or choose Custom to select a web server and database
   individually. The exact host and stack evidence appears before continuing.
3. **Offsite backups**: choose an rclone remote and path; the guide writes,
   reads back, and deletes a small test file there before collecting admin
   credentials.
4. **Administrator**: username and password. Press Enter at the password
   prompt to have one generated (100 bits, shown once in groups such as
   `abcd-efgh-...`); type it back to confirm you saved it. A password you
   type yourself is entered twice and never shown. Only its hash is stored.
5. **Authenticator app**: scan the QR code printed in the terminal, or use
   the grouped setup key or `otpauth://` link as a fallback. Enter the current
   code before setup continues, so a mistyped key cannot lock you out.
6. **Optional features**: Fail2ban (with your trusted addresses), Node.js,
   malware scanning, and a database tool.
7. **Operator alerts**: configure email using your mail provider's SMTP
   settings, configure an HTTPS webhook, or choose **Set up later**. Alerts
   are not considered ready until you send a test alert after installation.

Before asking for administrator credentials, the guide checks that rclone is
installed and that the selected host/stack support tier has been reviewed. If
no remote exists, it offers to launch rclone's interactive configuration on
the same terminal. During Step 3, the wizard tests the selected backup location
by writing, reading, and deleting a small object before it asks for the
administrator password or MFA setup.

It then generates the six keys StePanel needs, saves everything to
`stepanel-install.env` next to the installer (mode 600), shows the host
preflight, and asks for confirmation before changing anything. If another web
server is already running, it asks before stopping it. Keep a copy of the
settings file offline: it holds the backup encryption key, and encrypted
backups cannot be restored without it.

To prepare settings on one machine and install later, or to review them first,
run setup from the built checkout:

```sh
./stepanel setup --output stepanel-install.env      # answer the questions
./scripts/install-guided.sh --config stepanel-install.env --dry-run
./scripts/install-guided.sh --config stepanel-install.env
```

The guided source script rebuilds the matching panel, broker, and CLI as your
user, runs the read-only host preflight, then passes the saved settings to the
privileged installer. Relative config paths are resolved from the directory
where you started the command. The wrapper checks file ownership, privacy,
link count, and file type before downloading the toolchain or compiling.
GNU Make and a separately installed Go compiler are not required. Use the
direct `sudo ./install.sh --config ...` commands when the matching binaries
are already built in the checkout.

Saving the setup answers does not approve the host changes. The guided script
starts the privileged installer with `--confirm-plan`, which prints the full
host change plan and asks `Install StePanel with the changes above?` before it
installs packages, changes services, or promotes the settings file; answering
no leaves the host unchanged. Add `--confirm-plan` to a direct
`sudo ./install.sh --config ...` run to get the same question. Without it, a
`--config` run is unattended, for automation.

The setup command creates a private file owned by the user who ran it. The
installer reads a no-follow snapshot for the host-plan preview without
changing its owner or mode. After confirmation, it verifies that the file is
unchanged and makes it root-owned before installation begins.
The setup command prints the preview and install commands with the output path
quoted. The integrated `sudo ./install.sh --guided` workflow uses the same
validation. The guide refuses to run on a server where StePanel is already
installed, because new keys would make existing backups unreadable; upgrade
with `sudo ./install.sh` instead.

## After installation: first sign-in

The installer prints the exact sign-in URL and next steps for the selected web
server. Before opening it, point the hostname's A record at this host, publish
an AAAA record only if public IPv6 reaches it, and allow inbound ports 80 and
443. Caddy obtains HTTPS automatically after public DNS resolves. For Apache,
if Certbot integration was installed, issue the first certificate with
`sudo stepanel-certbot panel.example.com you@example.com`; otherwise configure
trusted TLS termination before signing in. OpenLiteSpeed needs its TLS
termination configured before login. Secure cookies are mandatory.

### Sign in before DNS or HTTPS is ready

The panel listens only on `127.0.0.1:8090` on the server. To use it while
DNS propagates or before a certificate exists, open an SSH tunnel from your
own computer instead of exposing that port:

```bash
ssh -N -L 8090:127.0.0.1:8090 your-ssh-user@SERVER_PUBLIC_IP
```

Then open `http://localhost:8090` in Chrome, Firefox or Edge and sign in as
usual. The traffic is encrypted by SSH, and these browsers treat
`http://localhost` as a secure context, so the panel's Secure session
cookies keep working; Safari does not, so use another browser for the
tunnel. The installer prints this command with the detected address. Close
the tunnel with Ctrl-C when public HTTPS works.

Sign in with the administrator credentials and authenticator code. The
overview's **First-run checklist**
checks operational health, confirms that site inventory loaded, and looks for
an integrity-verified backup belonging to an active site. For the first site,
it separately checks whether the newest recovery point passed application-
level restore proof. It refreshes while the page is open. A failed API request
is shown as unavailable, not as an empty server or a completed step.

Work through the checklist in order:

1. Resolve any reported broker, worker, storage, audit, or queue issue before
   provisioning a site. The health-details link opens the individual checks.
2. Create a WordPress site or inspect a cPanel archive in the migration center.
   Before WordPress creation, point the domain's A record at this host, publish
   an AAAA record only when public IPv6 reaches this host, and allow inbound
   ports 80 and 443. StePanel cannot verify public DNS or firewall reachability
   before the site exists. Save the WordPress administrator password in a
   password manager. Follow the resulting durable job from **Activity / Jobs**.
3. Open the site workspace, confirm its domain and application health, then
   create a backup and confirm its integrity. Integrity verification proves
   the stored archive can be checked; it does not by itself prove that the
   application can be restored and served.
4. Open that site's **Backups** tab and run **Rehearse restore** on the newest
   verified backup. Count recovery as application-proven only when the result
   includes database import and application HTTP proof for that same backup.
   Archive-only success is useful evidence, but leaves the application restore
   step incomplete.

The checklist is guidance, not a production certification. Review the
[release gates](V1_PRODUCTION_GATES.md) before placing customer workloads on a
host.

## Tagged release status

**No currently published stable release archive supports a fresh installation
on Ubuntu 24.04.** The latest stable release, v0.7.0, has known defects that
prevent a fresh install on that platform. The `0.8` tag is an unsupported
pre-release snapshot. Do not use these archives for a new host. The older
archives remain relevant only to the tested upgrade and rollback procedures
in [version compatibility](COMPATIBILITY.md#supported-upgrade-paths).

For a disposable host or staging environment, use the current-source guided
path above. Its exact-source snapshot has passed one installed-host recovery
smoke, but it remains an Operator Beta workflow, not a production-certified
release. Before installing, verify the host against the support matrix at the
top of this guide. A tagged archive may be recommended for fresh installation
only after its exact packaged tree passes the repeated release and
installed-host gates. The release workflow now makes publication depend on a
fresh-host install of the exact tagged source and a database-backed WordPress
HTTPS recovery proof on the recommended Ubuntu 24.04 + Caddy + MariaDB profile.
That single release smoke improves package usability evidence; it does not
replace the repeated recovery, quota, power-loss, capacity, or other production
gates.

**IMPORTANT:** Encryption keys must be machine-generated random values. See [**docs/ENCRYPTION_KEYS.md**](ENCRYPTION_KEYS.md) for detailed requirements, generation methods, and security best practices.

### Preflight, dry run, and host takeover

Before changing anything, the installer prints a host preflight:

- **HOST REQUIREMENT**: confirms that `systemctl` and a running systemd
  manager are present before package or service changes. For a local UI-only
  evaluation without host integration, use `bash scripts/evaluate-local.sh` instead. It also
  checks user-quota mount configuration on `/var/www` and the filesystem
  containing `/home` before package changes. If quota tools are already
  installed, it also checks enforcement now; otherwise it reports that check
  as deferred and verifies it immediately after installing those tools.
  Missing project quotas are reported as a limitation for Git deployments
  rather than a blocker for basic hosting.
- **SUPPORT TIER**: identifies the recommended Ubuntu 24.04 + Caddy + MariaDB
  profile, the six current-code Operator Beta smoke combinations, or a
  package-compatible combination outside that smoke matrix. This is evidence
  guidance, not production certification or a package-availability promise.
- **DETECTED**: existing web servers, listeners on ports 80/443, `/var/www`
  content, vhost directories, database services, and login accounts.
- **PROPOSED CHANGES**: the packages it will install, the services it will
  start, and any web server it would stop and disable.
- **DATABASE CHANGE PLAN**: the detected server package/version and the
  requested package-manager default or exact version. For a server package or
  major-version change, take and verify an engine-native customer database
  backup first. Installer rollback covers the StePanel control-plane
  transaction; it does not restore MariaDB/MySQL/PostgreSQL data directories.
- **CONTROL-PLANE RECOVERY**: on an existing installation, the installer
  snapshots the SQLite control-plane database before schema migration. See
  [state recovery](STATE.md#pre-migration-snapshots) for restore and rollback.

Add `--dry-run` with the same environment to validate the configuration and
print the preflight without making any change.
Package candidates shown by dry-run come from the host's current package
metadata; refresh package indexes and rerun the preview immediately before an
upgrade. The preview is a point-in-time plan, not a reservation of package
repository state.

If a different web server (Apache, httpd, Caddy, or OpenLiteSpeed) is already
active or enabled, the installer refuses to continue. Rerun with
`--take-over-host` only when this host is dedicated to StePanel and stopping
and disabling that server is intended. Web servers pulled in by the
installer's own package installation are stopped without the flag, because
they were not serving anything before the run.

Before installing packages or stopping host services, the installer checks
that the required base/PHP/database/web-server packages and the packages for
selected optional features are available in current repository metadata.
Missing packages are reported together with repository or metadata refresh
guidance. Explicit database versions are checked at the same stage. Refresh
package indexes before `--dry-run` when the host metadata is stale.

Building from source is for contributors and development hosts; release
archives include the binary, installer, helpers, service files, and web assets.

For a fresh installation, the installer requires an admin password, stores only
its bcrypt hash, generates a session secret when one is not supplied, and starts in production mode. It
supports `mysql`, `mariadb`, and `postgresql`. Use `default` for the
distribution-provided version, or provide an exact repository version for
MySQL/MariaDB or an available AppStream stream for PostgreSQL on RHEL-family
systems. The installer verifies requested versions before installing the
database package and fails rather than silently selecting another version. For
a local MySQL/MariaDB database it installs a root-owned restore helper and does
not place a global database credential in the control-plane environment. The
helper creates only validated new schemas, imports through a temporary account
restricted to that schema, and records managed objects for cleanup. Local
PostgreSQL is verified through peer-authenticated socket access. Set
`STEPANEL_DB_HOST`, `STEPANEL_DB_USER`, and `STEPANEL_DB_PASSWORD` together
when using a pre-provisioned remote database; remote credential scope remains
the operator's responsibility. cPanel and WordPress SQL restore remains
MySQL/MariaDB-only; PostgreSQL dump conversion must be performed separately.
When upgrading an older installation, verify that `STEPANEL_DBCTL` is active
and restores succeed before manually removing the legacy `stepanel_admin`
database account; the installer does not delete an existing account implicitly.
It also requires the panel's fully qualified hostname and writes it into the
selected webserver route. Caddy obtains a certificate automatically. For an
explicit Apache install, complete TLS termination before attempting to sign in.
When Certbot integration is installed, issuance can be bootstrapped from the host with
`sudo stepanel-certbot panel.example.com admin@example.com`.

## Upgrades and rollback boundary

Use the installed binary to confirm the release, commit, and build timestamp
before and after an upgrade:

```sh
/opt/stepanel/stepanel version
```

Running the installer over an existing installation preserves values from the
root-owned, non-writable `/etc/ste-panel.env` unless the corresponding
`STEPANEL_*` variable is explicitly supplied. This preserves the administrator
hash, session secret, database selection and credentials, hostname, and runtime
paths; an upgrade therefore does not require the plaintext administrator
password.

Before replacing StePanel-owned files, the installer snapshots the binary, web
assets, helpers, environment, root-broker and panel systemd units, logrotate policy,
and selected panel webserver configuration into a private
`/var/tmp/stepanel-install.*` transaction. It stops the old daemon, installs
the candidate, validates the complete selected webserver configuration, starts
the candidate, and requires the local health endpoint to succeed. A failure
restores those files and the prior StePanel service state. Runtime Caddy and
Apache changes share their respective lock with site and proxy operations;
Apache certificate operations use the Apache lock too.

Package-manager transactions and optional third-party mail, FTP, ModSecurity,
Fail2ban, Node, ClamAV, or Certbot package configuration are outside that file
rollback boundary. Snapshot the host and verified backup artifacts before an
upgrade, and review package-manager history if dependency installation fails.

## Administrator MFA and audit key

Set `STEPANEL_ADMIN_TOTP_SECRET` to an unpadded base32 secret representing at
least 20 random bytes to require a six-digit authenticator code at every login.
Production configuration validation rejects startup without this setting.
Generate a secret on the host and enroll the same value manually in the
operator's authenticator before running the installer:

```sh
umask 077
totp_secret=$(head -c 20 /dev/urandom | base32 | tr -d '=\n')
sudo STEPANEL_ADMIN_TOTP_SECRET="$totp_secret" ./install.sh
```

Test a fresh login before closing the recovery console. If the authenticator is
lost, a local root operator recovers by generating a **new** secret and
enrolling it, the same way as initial setup - not by removing MFA. Production
installations reject a blank `STEPANEL_ADMIN_TOTP_SECRET` (`install.sh` and
startup configuration validation both refuse it), so rerunning the installer
with an empty value will not work and is not the supported recovery path:

```sh
umask 077
totp_secret=$(head -c 20 /dev/urandom | base32 | tr -d '=\n')
sudo STEPANEL_ADMIN_TOTP_SECRET="$totp_secret" ./install.sh
```

Enroll `$totp_secret` in the operator's authenticator before restarting the
service, then test a fresh login before closing the recovery console. StePanel
remains a single-administrator system; teams should not share the account when
individual attribution is required.

Customer accounts are provisioned after installation by an authenticated
administrator, not by installer variables. They require their own TOTP seed
and explicit site assignments. Set `STEPANEL_ACCOUNT_KEY` before enabling
customer accounts; it encrypts their TOTP secrets at rest. The service stores
their authoritative private account state in the SQLite control-plane database.
`STEPANEL_ACCOUNT_STATE` remains a one-time legacy import source, defaulting to
`/var/lib/ste-panel/accounts.json`. Back up the account key and control-plane
state together, and never expose either through a site or support archive. See
[`SHARED_HOSTING.md`](SHARED_HOSTING.md) for the enforced beta scope and
limitations.

The installer generates a separate audit HMAC key, stores a root-only copy at
`/etc/stepanel-audit.key`, and supplies it through the protected service
environment. Preserve both in the host's secret backup.

Production validation also requires `STEPANEL_REQUIRE_OFFSITE_BACKUP=1` and a
valid `STEPANEL_OFFSITE_TARGET` (for example `s3:my-bucket/stepanel`). Configure
and test the rclone destination before running the installer; rclone 1.57 or
newer must be installed and available on `PATH` (restores stat each object
with `rclone lsjson --stat`, and the readiness probe fails on an older
rclone). To keep backups out of reach of a
compromised panel, use an S3 bucket with Object Lock and set
`STEPANEL_OFFSITE_OBJECT_LOCK=1`; readiness then proves the panel's credentials
cannot delete what they wrote ([OFFSITE_OBJECT_LOCK.md](OFFSITE_OBJECT_LOCK.md)).

Production also requires stable `STEPANEL_ENVIRONMENT_KEY`,
`STEPANEL_BACKUP_SIGNING_KEY`, and `STEPANEL_BACKUP_ENCRYPTION_KEY` values, each
at least 32 characters. The installer generates them on a fresh installation
and preserves them during upgrades; the signing key authenticates manifests and
the encryption key protects archive contents from offsite storage providers.

FTP is opt-in. Installation alone leaves a newly installed vsftpd service
disabled. Activation requires `STEPANEL_ACTIVATE_FTP=1` and readable certificate
and private-key paths; the resulting configuration requires TLS for both login
and data channels. The installer does not create FTP accounts. Mail packages
are likewise installed without activating newly installed daemons unless
`STEPANEL_ACTIVATE_MAIL=1` is explicit. Configure domains, TLS, DNS, anti-relay
rules, firewall policy, and monitoring before activating mail.

In an interactive terminal, the installer asks for the database engine and version. For automation, use:

| Variable | Values | Meaning |
| --- | --- | --- |
| `STEPANEL_DB_ENGINE` | `mysql`, `mariadb`, `postgresql` | Database distribution |
| `STEPANEL_ADMIN_TOTP_SECRET` | Unpadded base32, 160 bits or more | Require TOTP MFA for administrator login |
| `STEPANEL_PANEL_HOSTNAME` | Fully qualified domain | Required panel route hostname |
| `STEPANEL_DB_VERSION` | `default` or an exact package version | Requested repository version |
| `STEPANEL_INSTALL_DB_ADMIN` | `0` or `1` | Install phpMyAdmin or phpPgAdmin for the selected engine |
| `STEPANEL_DB_ADMIN_ALLOW` | IP/CIDR list | Apache access allowlist for the database administrator; defaults to `127.0.0.1 ::1` |
| `STEPANEL_INSTALL_MAIL` | `0` or `1` | Install Exim, Dovecot, SpamAssassin, and enable mailbox staging |
| `STEPANEL_ACTIVATE_MAIL` | `0` or `1` | Explicitly enable/start the installed mail services |
| `STEPANEL_INSTALL_FTP` | `0` or `1` | Install vsftpd with local-user chrooting; newly installed service remains disabled |
| `STEPANEL_ACTIVATE_FTP` | `0` or `1` | Require FTPS configuration and enable/start vsftpd |
| `STEPANEL_FTP_CERT_FILE` / `STEPANEL_FTP_KEY_FILE` | Absolute paths | Required certificate and key when activating FTPS |
| `STEPANEL_FTP_PASSIVE_MIN` / `STEPANEL_FTP_PASSIVE_MAX` | Port range | Passive FTP port range; defaults to `40100-40200` |
| `STEPANEL_INSTALL_NODE` | `0` or `1` | Install NVM for the StePanel service account |
| `STEPANEL_INSTALL_WPCLI` | `1` (default) or `0` | Install the tested WP-CLI release (SHA-256 verified) at `/usr/local/bin/wp`, which WordPress site creation needs. An existing WP-CLI there is kept. A failed download does not fail the install; rerun `deploy/integrations/install-wp-cli.sh` as root |
| `STEPANEL_NODE_VERSIONS` | Comma-separated versions | Node versions to install through NVM |
| `STEPANEL_GIT_ALLOWED_HOSTS` | Comma-separated hostnames | Exact public HTTPS/private SSH repository hosts allowed for Git deployment; defaults to GitHub, GitLab, and Bitbucket |
| `STEPANEL_GIT_WEBHOOK_SECRET` | Legacy shared secret (deprecated) | Retained for configuration compatibility; webhook deployment requires a distinct per-site control-plane secret. |
| `STEPANEL_GITCTL` | Absolute helper path | Root-owned per-site deploy-key and private SSH clone helper; defaults to `/usr/local/sbin/stepanel-gitctl` |
| `STEPANEL_GIT_RELEASE_RETENTION` | `1`–`100` | Number of preserved Git rollback releases per site; defaults to `3` |
| `STEPANEL_GIT_RELEASE_MAX_AGE_HOURS` | Positive hours | Remove older non-current rollback releases; defaults to `168` (7 days) |
| `STEPANEL_GIT_RELEASE_MAX_BYTES` | Positive bytes | Maximum retained previous-release storage per site; defaults to `5368709120` (5 GiB) |
| `STEPANEL_GIT_RELEASE_MAX_TREE_BYTES` | Positive bytes | Maximum unpacked size of one Git checkout/build artifact; defaults to `1073741824` (1 GiB). A deploy reserves three times this for its staging quota plus `STEPANEL_MIN_FREE_BYTES`, so the default needs 8 GiB free; raise it only for repositories that need it |
| `STEPANEL_RUNNERCTL` | Absolute helper path | Rootless Podman build-runner helper; defaults to `/usr/local/sbin/stepanel-runnerctl` |
| `STEPANEL_INSTALL_SECURITY` | `0` or `1` | Install ClamAV and the PHP malware guard. The guard watches sites in `/var/www/sites` and in hosting accounts under `/home` |
| `STEPANEL_INSTALL_PROFILE` | `production` or `staging-only` | The guided `--staging-only` mode skips offsite-backup setup but retains production security settings and quotas. It shows a persistent warning and must not host customer production data. Production requires verified offsite backup storage. |
| `STEPANEL_OFFSITE_TARGET` | rclone destination | Offsite copy target, required for production installs, for example `s3:bucket/stepanel` |
| `STEPANEL_OFFSITE_OBJECT_LOCK` | `0` or `1`, default `0` | `1` declares the target an S3 bucket with Object Lock and a default retention: uploads write straight to the final prefix (no staging copy to retain), and readiness fails unless the panel's credentials are refused when deleting an object version ([OFFSITE_OBJECT_LOCK.md](OFFSITE_OBJECT_LOCK.md)) |
| `STEPANEL_AUDIT_CHECKPOINT_TARGET` | rclone destination | Optional destination for daily signed audit-chain checkpoints. Production startup requires a dedicated checkpoint-signing key when this target is set. Use a separately administered remote/account and restrict its policy to append/read where supported; do not point it at the backup target if independent evidence is required. A checkpoint proves the signed chain head at publication time, not completeness before the first checkpoint. |
| `STEPANEL_AUDIT_CHECKPOINT_KEY_ID` | 1–64 safe identifier characters; default `primary` | Identifier embedded in published audit checkpoints. Retain historical verification keys in the protected keyring when rotating the checkpoint signing key. |
| `STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY` | Secret, at least 32 bytes | Dedicated checkpoint HMAC key, independent of the audit-chain and session keys. Production startup requires it whenever `STEPANEL_AUDIT_CHECKPOINT_TARGET` is configured. Nonproduction compatibility callers may fall back to the audit key. Rotate this key by retaining each prior key as `<key-id>.key` in the protected keyring and changing the key ID and secret together. This does not rotate the audit-chain key. |
| `STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR` | Absolute path | Optional directory containing historical checkpoint keys named `<key-id>.key`. Use a root-owned directory readable by the `stepanel` group (for example mode `0750`) and root-owned key files mode `0640`; group/other write access is rejected. Retain old keys for as long as their checkpoints must remain verifiable. |
| `STEPANEL_OFFSITE_TRANSFER_TIMEOUT` | Go duration, default `168h` | Maximum total time for one offsite transfer workflow; configurable from `1m` through `720h`. Rclone's separate 30-minute I/O timeout detects stalled transfers. |
| `STEPANEL_REQUIRE_OFFSITE_BACKUP` | `0` or `1` | Reject production startup unless an offsite target is configured |
| `STEPANEL_CLOUD_PROVIDER` | `linode`, `aws`, or `openstack` | Optional provider for cloud inventory and lifecycle actions |
| `STEPANEL_SSH_SERVERS` | comma-separated SSH aliases | Optional strict-host-key inventory and allowlisted actions |
| `STEPANEL_INSTALL_TLS` | `0` or `1` | Install Certbot and the Apache certificate integration |
| `STEPANEL_STAGE_RETENTION_HOURS` | Positive hours | Retain completed restore staging directories for audit |
| `STEPANEL_REHEARSAL_INTERVAL_HOURS` | `0`–`8760` hours (default `24`) | Minimum spacing of automatic restore rehearsals, which follow successful scheduled backups; `0` disables them |
| `STEPANEL_RECOVERY_PROOF_COMMAND` | Absolute executable path | Optional application-level recovery proof command; invoked as `<site> <temporary-stage>` and must restore the database, regenerate configuration, activate services, and verify application HTTP success. Runs as the `stepanel` account; the file and every parent directory must be root-owned and not group/world-writable (see SECURITY.md, Recovery proof hooks) |
| `STEPANEL_WORDPRESS_RECOVERY_PROOF` | `manual` (default), `always`, `off` | When rehearsals run the built-in WordPress application proof (a throwaway site, database, and route on this host; see OPERATIONS.md). `manual`: operator-requested rehearsals; `always`: also automatic post-backup rehearsals |
| `STEPANEL_MIN_FREE_BYTES` | Bytes | Refuse new restores below this free-space threshold |
| `STEPANEL_MAX_UPLOAD_BYTES` | Bytes, up to 20 GiB | Maximum ordinary restore request size; uploads without `Content-Length` are reserved progressively up to this ceiling |
| `STEPANEL_CPMOVE_MAX_UPLOAD_BYTES` | Bytes, up to 40 GiB | Separate compressed cPanel archive limit. The import still enforces the 80 GiB expanded-tree and entry-count limits and requires capacity for the archive, extracted staging trees, database growth, and configured free-space reserve. |
| `STEPANEL_DB_DATA_DIR` | Absolute directory | Local database data filesystem used for restore admission and cross-process capacity reservations; defaults to `/var/lib/mysql` (or the PostgreSQL data root) when the database is local. Set this explicitly for a nonstandard data directory. |
| `STEPANEL_MAX_ARCHIVE_ENTRIES` | `1`–`1000000` | Maximum filesystem entries in a restore or backup |
| `STEPANEL_MAX_CONCURRENT_JOBS` | `1`–`32` | Global restore, backup, and certificate job slots |
| `STEPANEL_MAX_PENDING_JOBS` | `100`–`100000` (default `10000`) | Admission limit on queued plus running durable jobs; new jobs get `503` with `Retry-After` at the limit. See CAPACITY.md, Durable queue limits |
| `STEPANEL_DEAD_LETTER_RETENTION_DAYS` | `1`–`3650` (default `90`) | Days a dead-letter job waits for operator review before it is deleted; each deletion is audited (`job.dead_letter.expired`) |
| `STEPANEL_WORKER_MODE` | `embedded` or `external` | Run jobs in the panel process or in the separately supervised worker service; the installer selects `external` |
| `STEPANEL_CONTROL_PLANE_DB` | Absolute path in production | SQLite control-plane database for durable jobs, customer accounts, site ownership, and sessions |
| `STEPANEL_ACCOUNT_STATE` | Absolute path in production | Optional private customer-account state file; defaults beside session state |
| `STEPANEL_ENVIRONMENT_KEY` | Secret string, at least 32 characters in production | AES-GCM key for encrypted site environment storage; keep stable and back it up securely |
| `STEPANEL_ACCOUNT_KEY` | Secret string | Encrypts customer TOTP secrets and sensitive durable job payloads (including WordPress restore credentials); required for those features and must be backed up with the control-plane database |
| `STEPANEL_TENANT_EGRESS_ALLOW` | Comma-separated IPv4/IPv6 addresses or CIDR ranges | Private addresses site PHP, apps and scheduled tasks may reach, such as a remote database or SMTP relay on the LAN or VPC. Tenant code is otherwise denied private and link-local networks (loopback and the host's nameservers are always allowed). Re-run the installer to apply a change; preserved on upgrade |
| `STEPANEL_AUDIT_PREVIOUS_KEYS` | Comma-separated retired audit-chain keys, newest first, each at least 32 characters | Verify audit history signed before a `STEPANEL_AUDIT_KEY` rotation; keep while that history is retained. Preserved by the installer on upgrade. See [rotation](ENCRYPTION_KEYS.md#stepanel_audit_key) |
| `STEPANEL_ACCOUNT_PREVIOUS_KEYS`, `STEPANEL_ENVIRONMENT_PREVIOUS_KEYS` | Comma-separated retired keys, newest first, each at least 32 characters | Still open secrets sealed before a rotation of `STEPANEL_ACCOUNT_KEY` or `STEPANEL_ENVIRONMENT_KEY`; startup re-seals them under the current key. Preserved by the installer on upgrade. See [rotation](ENCRYPTION_KEYS.md#rotating-the-account-and-environment-keys) |
| `STEPANEL_BACKUP_SIGNING_KEY` | Secret string, at least 32 characters in production | Signs backup manifests with HMAC-SHA256; keep outside the backup root and escrow separately for disaster recovery |
| `STEPANEL_BACKUP_ENCRYPTION_KEY` | Secret string, at least 32 characters in production | Encrypts new backup archive payloads (per-backup HKDF subkey, AES-256-GCM); keep outside the backup root and escrow separately for disaster recovery |
| `STEPANEL_BACKUP_ENCRYPTION_PREVIOUS_KEYS` | Comma-separated retired keys, each at least 32 characters | Still decrypt backups made before a key rotation; preserved by the installer on upgrade. See [rotation](ENCRYPTION_KEYS.md#rotating-the-backup-encryption-key) |
| `STEPANEL_ENVIRONMENT_STATE` | Filesystem path | Site environment state file; defaults beside the job state |
| `STEPANEL_REDIS_STATE` | Filesystem path | Redis/Valkey site allocation state; defaults beside the job state |
| `STEPANEL_ADMIN_USERNAME` | `[A-Za-z0-9._-]{1,64}` | Administrator account name; defaults to `admin` |
| `STEPANEL_TLS_CERT_FILE` / `STEPANEL_TLS_KEY_FILE` | Absolute paths | Serve HTTPS directly from StePanel; both are required together. Leave unset when a reverse proxy terminates TLS |
| `STEPANEL_PANEL_HOSTNAME` | Fully qualified host name | The panel's public host name; written by the installer. Used as the OAuth issuer and MCP endpoint for AI agent connections |
| `STEPANEL_MCP_ENABLED` | `1` to enable | Lets customers connect Claude and other MCP clients to the panel (see [CLAUDE_INTEGRATION.md](CLAUDE_INTEGRATION.md)); off by default and requires `STEPANEL_PANEL_HOSTNAME` |
| `STEPANEL_TRUSTED_PROXY_CIDRS` | Comma-separated CIDRs | Proxies whose `X-Forwarded-For` and `X-Real-IP` headers are trusted; with `STEPANEL_TLS_TERMINATED=1` and no value, only loopback is trusted |
| `STEPANEL_RUNNER_ALLOWED_REGISTRIES` | Comma-separated registries | Registries build-runner images may come from; defaults to `docker.io,ghcr.io,quay.io` |
| `STEPANEL_RUNNER_ALLOWED_IMAGES` | Comma-separated image patterns | Optional, narrower allowlist of build-runner images within the allowed registries |
| `STEPANEL_RUNNER_NETWORK_MODE` | `none` or `egress` | Network access for build-runner containers; defaults to `none` |
| `STEPANEL_DB_ADMIN_URL` | Local URL path | Where phpMyAdmin or phpPgAdmin is served; defaults to `/phpmyadmin` or `/phppgadmin` |
| `STEPANEL_LINODE_TOKEN` | Secret token | Linode API token used when `STEPANEL_CLOUD_PROVIDER=linode` |
| `STEPANEL_IMPORT_ROOT`, `STEPANEL_APP_ROOT`, `STEPANEL_MAIL_ROOT`, `STEPANEL_NVM_DIR`, `STEPANEL_PROXY_ROOT`, `STEPANEL_VHOST_ROOT`, `STEPANEL_MALWARE_ROOT`, `STEPANEL_SESSION_STATE` | Paths | Working directories and legacy state files. The installer sets them; change them only on development hosts |
| `STEPANEL_APPCTL`, `STEPANEL_PROXYCTL`, `STEPANEL_SITECTL`, `STEPANEL_VHOSTCTL`, `STEPANEL_TASKCTL`, `STEPANEL_CERTBOT` | Absolute helper paths | Root helper locations written by the installer; do not change on production hosts |

For Apache installations, it enables proxy, proxy_http, proxy_fcgi, setenvif,
rewrite, and headers modules on Debian-family systems. For Caddy installations,
it writes the panel hostname into a managed Caddy site and enables automatic
HTTPS. The installer creates:

On SELinux systems the installer restores the standard file contexts and
enables `httpd_can_network_connect`, which is required for Apache reverse
proxying. Review that boolean against the server's PHP execution model and
outbound-network policy.

| Path | Purpose |
| --- | --- |
| `/opt/stepanel` | Binary and web assets |
| `/var/lib/ste-panel/imports` | Private cpmove staging |
| `/var/backups/stepanel` | Private, verified site backup artifacts, one directory per site under `sites/` |
| `/var/lib/ste-panel/mail` | Private staged mailbox data |
| `/etc/caddy/stepanel.d` | Default root-owned Caddy panel, PHP-site, and reverse-proxy definitions |
| `/etc/apache2/stepanel-proxy` or `/etc/httpd/conf.d/stepanel-proxy` | Optional root-owned managed Apache reverse-proxy snippets |
| `/etc/apache2/stepanel-sites` or `/etc/httpd/conf.d/stepanel-sites` | Optional root-owned managed Apache PHP site vhosts |
| `/var/lib/ste-panel/apps` | Managed Node application manifests |
| `/var/lib/ste-panel/quarantine` | Recoverable malware quarantine |
| `STEPANEL_CONTROL_PLANE_DB` (default `/var/lib/ste-panel/stepanel-control.db`) | Authoritative SQLite control-plane state; legacy JSON paths are import-only |
| `/var/www/sites/.stepanel-recovery` | Panel-owned site transaction workspace |
| `/var/lib/stepanel/recovery` | Root-owned privileged broker recovery journals |
| `/etc/ste-panel.env` | Runtime configuration |
| `/etc/stepanel-audit.key` | Root-only HMAC key for audit verification |
| `/etc/systemd/system/stepanel.service` | Panel service definition |
| `/etc/systemd/system/stepanel-worker.service` | Durable job worker service definition |
| `/etc/logrotate.d/stepanel` | Audit-log retention policy |

Caddy obtains and renews HTTPS certificates automatically. On an explicitly
selected Apache installation, the installer enables Certbot integration only
when `STEPANEL_INSTALL_TLS=1`. Metrics are authenticated by default; set
`STEPANEL_METRICS_PUBLIC=1` only on a protected monitoring network.

## Site isolation

Before a host restore writes a document root, the root-owned site helper creates
a deterministic system user and unique primary group, establishes inherited
ACL access for the unprivileged control plane, and renders private PHP-FPM
pools for installed PHP versions. Restored files are sealed to the site user
and selected webserver group afterward. Site users are not added to the shared
webserver group; Caddy or Apache receives group read access to static files and
PHP-FPM sockets instead. The installer records the selected web-server group
and PHP socket root in the root-owned `/etc/ste-panel.env`; the root broker and
site helper consume that same identity. The Caddy vhost helper and site
sealing refuse a document root that contains a symlink (`node_modules`, which
managed routes never serve, is exempt), so a published route cannot follow a
link out of its site. Sealing first sets directories to `0750` and files to
`0640`, then the site helper applies ownership, the setgid web group, and the
panel's ACL entry. That order matters: a `chmod` after the ACLs would reset
their masks and remove the panel's write access, and the site's next release
activation would fail. Sealing is not atomic: it changes one entry at a
time, so an interrupted seal leaves some entries sealed and the rest
unchanged (never any other mode). Running it again completes it, and every operation that seals owns the recovery: an
interrupted release activation is rolled back to the previous release on
startup, and site creation, restore, and promotion fail and discard or roll
back the tree. Python virtualenvs live beside the document root at
`/var/www/sites/<site>/.venv`. The installer does not install Python: managed
Python applications need `python3.12` or `python3.13` with its `venv` module.
RHEL-family packages include it; on Debian and Ubuntu also install the
matching `python3.12-venv` or `python3.13-venv` package. The site deployment API renders a validated Caddy or
Apache vhost that routes PHP requests to an active pool and refuses conflicting
domains. OpenLiteSpeed PHP routing remains operator-integrated.

## Reverse proxy

The default host installation creates a Caddy panel route and imports managed
definitions from `/etc/caddy/stepanel.d`. Apache users can instead copy
`deploy/apache/stepanel.conf` to the Apache configuration directory, replace
the example hostname, enable the required modules, and configure TLS.
Container deployments must either mount application TLS certificates or set
`STEPANEL_TLS_TERMINATED=1` only behind an ingress that enforces HTTPS. The
Kubernetes, Helm, and Terraform examples assume that trusted ingress boundary;
generic Docker deployments still require the operator to provide it explicitly.
Production, TLS-terminated, and direct-TLS deployments set the `Secure`
attribute on session and CSRF cookies. A listener without TLS may bind only to
loopback; authenticated non-loopback listeners are rejected unless HTTPS is
served directly or terminated by a trusted ingress. Plain HTTP is intended only
for local development and isolated installation smoke tests.

**Important:** When proxying StePanel, configure your reverse proxy to allow
long-running requests. Uploads stay open until the transfer finishes; the
panel allows enough time for the largest configured archive at 50 Mbps (115
minutes for the default 40 GiB cPanel limit). Proxy timeouts below bound idle
time between reads/writes, so they do not need to cover the whole transfer. Builds, deployments, and
restore-to-staging are durable jobs and answer immediately. Set timeouts to
at least an hour: Apache's
`ProxyTimeout 3700` or Nginx's `proxy_read_timeout 3700s`. Caddy's
`reverse_proxy` has no such limit by default. See [TROUBLESHOOTING.md](TROUBLESHOOTING.md)
for configuration examples.

### Database engine and administration UI

Set `STEPANEL_DB_ENGINE=postgresql` to install PostgreSQL instead of MySQL or
MariaDB. On RHEL-family systems, set `STEPANEL_DB_VERSION` to any PostgreSQL
stream shown by `dnf module list postgresql --all`; the installer validates the
stream, enables it, installs the server, initializes the cluster, and enables
the PostgreSQL service. `default` uses the distribution default. Debian and
Ubuntu installations support the default PostgreSQL package; explicit
PostgreSQL streams are intentionally restricted to AppStream-capable DNF
systems.

Set `STEPANEL_INSTALL_DB_ADMIN=1` to install the matching browser management
tool: phpMyAdmin for MySQL/MariaDB or phpPgAdmin for PostgreSQL. The dashboard
shows the selected engine, version, service state, client, and a link when a
protected route is configured. Apache uses an IP-restricted route. Caddy uses
PHP-FPM on the panel hostname and requires both a StePanel administrator
session and the configured IP allowlist. The database tool still requires
its own database credentials.

The installer restricts database administration to loopback by default. The
security dashboard reports the managed Apache or Caddy configuration and
marks effective enforcement unverified. Verify the effective policy with
requests from both an allowed and a denied client before relying on remote
access restrictions. Set
`STEPANEL_DB_ADMIN_ALLOW` to a space- or comma-separated list of trusted IP
addresses or CIDR networks only when remote browser access is required. The
installer validates the values and selected webserver configuration before
service reload.
Prefer a VPN or management network; never expose either administrator to the
public internet solely because it has its own login form.
The generated Alias is included only inside the StePanel virtual host; Debian
package-wide phpMyAdmin/phpPgAdmin aliases are disabled to prevent the console
from appearing on customer domains.

## Operations

```sh
systemctl status stepanel
journalctl -u stepanel -f
curl -i http://127.0.0.1:8090/livez
curl -fsS http://127.0.0.1:8090/readyz | jq
```

## Uninstall

Stop and disable the service, remove `/opt/stepanel`, and decide separately whether staged imports under `/var/lib/ste-panel` should be retained for audit or deleted after verification.
