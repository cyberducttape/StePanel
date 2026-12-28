# Disposable end-to-end lab

This lab starts StePanel, MySQL, Prometheus, and Grafana. It is designed for
local demonstrations and migration testing, not production hosting.

The full lab requires a disposable VM or host that exposes a functional
systemd-compatible cgroup hierarchy. OpenVZ/LXC guests that do not expose
cgroups cannot run the systemd/resource-enforcement portion of this lab; use a
KVM/Cloud VM or a CI runner with nested container and cgroup support instead.

```sh
docker compose -f deploy/lab/docker-compose.yml up --build -d
bash deploy/lab/run.sh
```

Open:

- StePanel: <http://localhost:8080>
- Prometheus: <http://localhost:9090>
- Grafana: <http://localhost:3000>

Podman can build and run the individual images, but this repository does not
ship a Podman Compose wrapper. If `podman compose` is unavailable, use Docker
Compose on a cgroup-capable VM or translate the service definitions into an
equivalent Podman pod there. Do not disable cgroups to force the lab to run:
resource and systemd results would not be representative.

To submit the generated archive, use the dashboard or the API with
`confirm=IMPORT`. The lab contains no real credentials or customer data;
destroy it with `docker compose -f deploy/lab/docker-compose.yml down -v`.

## Recovery evidence

Run the repository-level recovery drills from the project root:

```sh
bash deploy/lab/run-recovery-drills.sh
```

The command writes a dated Markdown result under `docs/lab-results/`. These
tests use synthetic temporary data and document local contracts; they do not
replace the Docker/systemd failure-injection scenarios or a real disposable
host screenshot.

`install-smoke.sh` also runs `cpmove-import-smoke.sh`, which logs into the
installed panel, uploads a synthetic cpmove archive, waits for the durable
restore job, and verifies the imported file under `/var/www/sites/ci-import`.
Set `CPMOVE_SMOKE_SITE` to use a different disposable site name.

It installs with `STEPANEL_MCP_ENABLED=1` and runs `agent-mcp-smoke.sh`,
which connects an agent the way Claude does: OAuth discovery, sign-in and
approval of the built-in Claude Code client with PKCE, token exchange, MCP
`initialize`, `tools/list` and `list_sites`, and refresh-token rotation. It
then replays the spent refresh token and checks that the connection is
revoked. It also checks that the installer wrote the setting to
`/etc/ste-panel.env`.

The hosted install workflow downloads the digest-pinned WordPress and WP-CLI
fixtures on the runner before creating or mutating its disposable systemd
host, then mounts them read-only into the recovery drill. This keeps external
download failures out of the installed-host recovery phase. Local KVM runs
may fetch the same pinned fixtures directly when
`STEPANEL_WORDPRESS_FIXTURES_DIR` is unset.

The same smoke run exercises worker-kill/restart recovery for cpmove import,
backup, file restore, and termination, plus panel-kill/restart recovery for
durable account suspension. The account drill uses the disposable
`ci-suspension-recovery` account by default.

### KVM certification run

`local-kvm-certification.sh` runs the install smoke, the full recovery
matrix, the rootless build runner checks, abrupt whole-guest loss (idle,
during a backup via `abrupt-loss-backup-drill.sh`, and during file restore,
database restore, Git activation, and control-plane writes via
`abrupt-loss-operation-drill.sh`), and a real ENOSPC drill
inside a disposable Rocky Linux 9 KVM guest with SELinux enforcing. It needs
a usable `/dev/kvm`, QEMU, and a run directory on disk (not tmpfs); a full
run takes about four hours. A fresh run also requires at least `VM_MEMORY_MB`
plus `VM_HOST_RESERVE_MB` (default 2048 MiB) in `/proc/meminfo`'s
`MemAvailable`; install runs reject a host reserve below 2048 MiB because a
lower reserve has allowed the host OOM killer to terminate QEMU. The default
4096 MiB guest allocation is required by the Git clone admission check in the
install smoke. Increase the host reserve if other workloads need more memory.
Nothing is installed on the workstation itself.

The `abrupt-loss-operations` phase holds file restore and Git activation at
their commit boundaries with `STEPANEL_PAUSE_AT`. That hook is honored only
on `--unsafe-lab` installs and lives in a `/run` drop-in that the reboot
removes. Database restore is caught after its shadow load has started, and
its verify step requires the live tables to be exactly the pre-restore or the
restored state, no leftover shadow databases, and a retry that keeps the
first safety backup. Control-plane writes are interrupted by a guest kill
partway through a write loop. Each verify step checks customer files or tables and the site over
HTTP. Pick scenarios with `ABRUPT_LOSS_SCENARIOS`. Set
`VM_DISK_CACHE=none` or `directsync` so writes the virtual disk acknowledged
do not survive the kill in the host page cache. A large `DRILL_DB_DOUBLINGS`
(default 18, about two million rows) keeps the database load long enough to
interrupt.

```sh
deploy/lab/local-kvm-certification.sh Rocky-9-GenericCloud.latest.x86_64.qcow2
```

`PHASES` selects a subset (`boot install runner abrupt-loss
abrupt-loss-under-load enospc`), `KEEP_VM=1` leaves the guest running, and
`RESUME=1` runs further phases against that guest. Results from the first run
are in
[`docs/lab-results/2026-10-09-rocky9-kvm-certification.md`](../../docs/lab-results/2026-10-09-rocky9-kvm-certification.md).

The installed-host smoke installs vsftpd without activating its public system
service, then runs `ftps-access-smoke.sh` against a temporary loopback-only
FTPS server with an ephemeral test certificate. It proves encrypted upload
and download, verifies the FTPS password cannot authenticate over SSH, and
checks credential revocation. This exercises the actual site Unix account and
the same helper-managed policy files without requiring public listeners or
operator certificates.

### Capacity profiles

The `capacity-profile.yml` workflow offers 25-site (`small`), 150-site
(`node`), and 500-site (`large`) defaults. Its optional **site-count override**
can run intermediate sizes such as 100 or 250 sites. Choose the profile for
the guest memory allocation (`large` allocates 10 GiB) and use the override
for the measured site count. A successful individual run is evidence for that
guest and workload only; it does not certify a production capacity limit.
The large profile report separates route preview API time from route apply API
time and counts failures in each phase. Apply time includes privileged
web-server configuration activation and route verification, which helps
identify where a future bounded route batch can safely reduce repeated work.

## Lab and test settings

These variables exist for disposable labs and recovery tests. Never set them
on a production host; the installer refuses the safety bypasses unless it is
run with `--unsafe-lab`.

| Variable | Purpose |
|----------|---------|
| `STEPANEL_LAB_DIRECT_ROOT_BROKER`, `STEPANEL_LAB_ROOT_BROKER_SOCKET`, `STEPANEL_LAB_ROOT_BROKER_HELPERS` | Run the root broker directly or over a lab socket where the container runtime blocks setuid transitions (installation smoke tests) |
| `STEPANEL_SKIP_STARTUP_HOST_RECONCILE`, `STEPANEL_SKIP_STARTUP_DB_RECONCILE`, `STEPANEL_SKIP_QUOTA_CHECK`, `STEPANEL_LAB_HTTP_COOKIES` | Safety bypasses for hosts without quotas, a database, or HTTPS |
| `STEPANEL_KILL_AT=operation:point` | Recovery drills: the process kills itself with SIGKILL at the named boundary to prove startup recovery |
| `RECOVERY_MATRIX_REPEATS=1..50` | Repeat the real-host recovery matrix with isolated site/account prefixes; use `20`–`50` for destructive soak evidence |
| `STEPANEL_SUDO` | Non-production compatibility only: prefix helper commands with this `sudo` binary. Production uses the root broker socket |
