# Response to the 2026-11-28 architecture and security review

The review listed twelve findings and a tenant isolation contract. Some
findings described code that later changes had already replaced; this
record answers each one against the branches as they now stand.

| # | Finding | Status | Where |
|---|---|---|---|
| 1 | Port allocation is check-then-act across sites | **Fixed.** Node deploy, Node rollback, Python deploy and Python recovery hold a host-wide `app-port:registry` lease (in-process and SQLite, the same fenced lock used for sites) from the check until the manifest names the port. A relational claims table would also remove the scan (finding 8); not done yet. | #118 |
| 2 | Manifest ownership does not prove the listener's identity | **Mitigated for routing; lifecycle gaps found by the 2026-11-29 review (SEC-02/03/05) are fixed in review.** Each application port is routed on loopback only to a listener inside that application's unit cgroup (nftables `socket cgroupv2`, table `inet stepanel_app_ports`, refreshed by each application unit's start and stop hooks), so a squatter on a stopped application's port is reset and never receives its traffic. Binding itself cannot be prevented on the supported distributions (their systemd lacks the BPF framework `SocketBindDeny` needs), so a squatter can still keep the application from starting; that is a denial of service, not a takeover. Skipped inside containers. | app-port-routing |
| 3 | Loopback stays reachable | **Open, documented.** Loopback services must authenticate (MariaDB does; Redis/Valkey customer allocations stay fail-closed until an isolation adapter exists). Per-tenant network namespaces are the long-term fix; the [threat model](../THREAT_MODEL.md) keeps hostile multi-tenant isolation out of scope. The nameserver exception is address-based because `IPAddressAllow=` cannot restrict ports. | — |
| 4 | Node and Python manifests collide | **Fixed.** Python manifests live in `python/<site>.json`, migrated at startup; regression test for site `foo`'s Python app beside site `foo-python`'s Node app. | #118 |
| 5 | Python reconciliation does not revalidate | **Fixed.** Lock first, re-read the manifest, check its identity, resolve the document root again, recheck the port under the port lock, then apply; a suspended site is refused by the lock. | `tenant-isolation` |
| 6 | Corrupt manifests fail open | **Fixed.** Ownership becomes unknown and no port is assigned; site deletion still proceeds. | `tenant-isolation` |
| 7 | IPv6 allow-list validation | **Fixed.** Entries are parsed (groups, one `::`, embedded IPv4); malformed forms such as `::::` are refused. The installed host's tenant egress smoke checks actual connectivity. | `tenant-isolation` |
| 8 | Port discovery scans every manifest | **Open.** Bounded by the port lock; the claims table in finding 1 would remove it. | — |
| 9 | Root package size | **Open.** Follows the incremental extraction in [CODE_ORGANIZATION.md](../CODE_ORGANIZATION.md). | — |
| 10 | Node and Python lifecycles differ | **Open.** Python recovery now shares the lock, port and identity checks; one runtime lifecycle contract is the next step. | — |
| 11 | Overview cache waits ignore the context | **Fixed** for the waiting caller; a bounded build deadline is open. | `tenant-isolation` |
| 12 | Support bundle cost | **Partly fixed.** One bundle is generated at a time; a concurrent request gets 429 with `Retry-After`. Durable bundle jobs, preview and anonymization remain open. | #122 |

## Tenant isolation contract

| Area | State |
|---|---|
| CPU, memory, processes | Site slice for apps, workers, tasks, package commands and, on plans with dedicated PHP, the site's PHP-FPM master. Slices nest by account and no longer by `-` (#119). Other plans' PHP pools share the distribution's PHP-FPM service; SSH/SFTP sessions run in the user's logind slice. |
| Disk capacity | User and project quotas. |
| Disk throughput | `IOWeight` only; per-device `io.max` open. |
| Filesystem visibility | Units: read-only system, own site tree only (`/var/www/sites` is an empty tmpfs with the site bound in; placed sites see only their home paths). PHP: `open_basedir` and Unix permissions. SSH/SFTP: Unix permissions, no chroot. |
| Temporary directories | `PrivateTmp` for every unit; PHP uses its per-site state directory; SSH sessions share `/tmp`. |
| Network | Egress policy on every unit, PHP-FPM, package commands and (new) SSH/SFTP sessions; units may listen only on their own port where systemd has its BPF framework, which no supported distribution's systemd has (so currently unenforced). Loopback reachable (finding 3). |
| Units of one tenant vs. another | Ownership by `Description=`, not by name (#119). |

### PHP-FPM

Decided: per-site masters for plans that need hard limits (the `agency`
plan, `DedicatedPHP`), the shared pool for the rest. A dedicated master,
`stepanel-php<version>-fpm@<site>.service`, runs in the site's slice with
the egress and listening policies, other sites hidden, and only the
capabilities needed to start the pool and hand over its socket. It runs as
root like the distribution's master; `NoNewPrivileges` and a read-only `/var`
are not used because PHP's `mail()` runs the setgid `sendmail`/`postdrop`.
The socket path is unchanged. The install smoke checks that a request served
through the web server runs in the master's cgroup and sees only its site.

While adding it, a further problem turned up: PHP profiles
(`resources.env`, `runtime.env`) live in the site account's own `.php`
directory, inside `open_basedir`, and were read without checking their
owner. The account (or its PHP code) could plant its own and raise its
worker count and memory limit at the next pool rewrite, and the seal step's
recursive chown re-owned whatever was there. Profiles now live in the
root-only `/etc/stepanel/php-state/<site>/`; an old copy in `.php` is read
only while it is still a root-owned, unlinked file.

## Installed-host evidence

KVM run [46191468489](https://github.com/cyberducttape/StePanel/actions/runs/46191468489)
(Rocky Linux 9, branch `tenant-isolation`) passed boot, install with 24
smoke passes, every abrupt-loss scenario, ENOSPC, operator alerts and
tenant egress. The install smokes now check on the host that:

- a request served through the web server runs in the site's dedicated
  PHP-FPM master, in its slice, seeing only its own site; a profile planted
  in the site's `.php` directory has no effect; and the site is served again
  from the shared pool afterwards;
- package commands run in the site slice inside the sandbox;
- a running application sees only its own site under `/var/www/sites` and
  can connect out;
- an SSH/SFTP session of a site user cannot reach the cloud metadata address.

The runs before it found five defects, all fixed: transient units reject
`localhost` in `IPAddressAllow`; site deletion called a function before it
was defined; PHP-FPM cannot reopen journald's stderr socket; the seal step
re-owned PHP profiles kept in the site tree; and Rocky's systemd ignores
socket-bind rules (`-BPF_FRAMEWORK`). Install smoke run 46200831968 then
showed Ubuntu 24.04's systemd lacks the framework too, so the listening
limit is unenforced on every supported distribution; the same run passed the
dedicated PHP and app lifecycle smokes on all six cohort hosts.

## Second review (2026-11-29)

| ID | Finding | Status |
|---|---|---|
| SEC-01 | Site environment reaches root unit hooks (`EnvironmentFile=` + `+` hooks) | **Fixed in #125.** Units no longer load the file; `stepanel-env-exec` loads it as the site user; existing units migrated by drop-in; reserved names refused at API, broker and helper. The scheduled-task hooks had this exposure before the port-routing hooks did. |
| SEC-02 | Port routes lost after reboot when applications are stopped | **Fixed in review.** `stepanel-app-ports.service` rebuilds them at boot before the web server and when `nftables.service` restarts. |
| SEC-03 | A port changed by a deployment leaves the old port unprotected | **Fixed in review.** Every port a Node, rollback or Python manifest names stays protected. Ports named only by proxies are not. |
| SEC-04 | Unit ownership checked before the systemd lock | **Fixed in review.** Rechecked under the lock before publication. Immutable site IDs in unit names remain the long-term fix. |
| SEC-05 | Missing nftables treated as success | **Fixed in review.** A real host without nftables fails; containers are an explicit evaluation warning. Production readiness checks the routing service and current owner-matched nftables rules. Native production app deployments and start/restart/rollback operations fail closed while routing cannot be verified; stop remains available for recovery. |
| BUG-01 | Python deploy replaces the port claim before the new process runs | **Fixed in the current `main` change.** Python manifests retain all ports that may still be live through pending and failed deployments, and release those claims only after the replacement is confirmed running. Regression tests cover failed replacement and retry after an ambiguous pending state. Exact-source CI and installation smoke are pending. |
| BUG-02 | Invalid environment persisted before validation | **Fixed in #125.** |
| BUG-03 | Python version change keeps the old virtualenv | **Fixed in `2dbd44ab`.** Deployment verifies the existing venv's `pyvenv.cfg` version, builds and verifies a matching environment before switching, and restores the prior environment and unit if deployment fails. The installed-host app-lifecycle smoke now exercises a real Python runtime switch; exact-source run [47032204141](https://github.com/cyberducttape/StePanel/actions/runs/47032204141) is pending. |
| BUG-04 | Stopped Python apps restart after reboot | **Fixed in #128.** Python stop disables the unit; start and restart enable it. The installed app-lifecycle smoke checks stop/start/restart state. |
| BUG-05 | Resource and environment restarts discard failures | **Fixed in #128.** Resource changes report restart failures and verify moved services enter the requested slice; environment changes report failed restarts. |
| BUG-06 | Environment reconcile applies a stale snapshot | **Fixed in #125.** |
| BUG-07 | Valid-JSON manifests with the wrong site or no port fail open | **Fixed in review.** |
| PERF-01 | Global nftables rebuild | Open. |
| PERF-02 | Manifest scans for port allocation | Open. |
| PERF-03 | Unbounded site package-command output | **Fixed in `3e23e57d`.** Output is drained while retaining no more than 1 MiB in `/run`; the truncation marker fits inside the cap, and the command's failure status is preserved. A behavioral contract covers large output, truncation, small-output fidelity and exit status. CI [47034043853](https://github.com/cyberducttape/StePanel/actions/runs/47034043853) found a separate ShellCheck failure in the installed smoke script, corrected in `8f806992`; exact-source CI [47036784554](https://github.com/cyberducttape/StePanel/actions/runs/47036784554) and installed-host smoke [47036784537](https://github.com/cyberducttape/StePanel/actions/runs/47036784537) are pending. |
| PERF-04 | Synchronous support bundles | Open. |
| PERF-05 | Overview build without a context | **Fixed in review.** Shared refreshes now have an independent 30-second deadline; filesystem scans and placement/database queries observe that context, while callers can cancel their own wait without canceling the shared refresh. |
| Architecture | Unix domain sockets for backends; package decomposition | Open. Unix sockets would remove the shared TCP port space for apps that support them and are the preferred next step over extending nftables. |

## Status update (2026-12-03)

SEC-05 now has a read-only `ports-check` through the root broker. `doctor`
reports missing or stale owner routing, and native production Node/Python
deploy and start/restart/rollback paths refuse to proceed until the service
and the rules for every protected/active app port are present. Container
installs retain their evaluation warning. Exact-source CI
([47045367863](https://github.com/cyberducttape/StePanel/actions/runs/47045367863))
and the Ubuntu 24.04/Caddy/MariaDB packaged install smoke
([47045367814](https://github.com/cyberducttape/StePanel/actions/runs/47045367814))
passed on `836190dd`; the installed app lifecycle smoke, including Python
runtime switching, passed. The disposable systemd host lacked nftables, so
native owner-rule enforcement remains unverified and SEC-05 is not a closed
production host gate.

The fixes for BUG-04 and BUG-05 are on `main` in #128. The Ubuntu 24.04 +
Caddy + MariaDB installed-host smoke [47021611412](https://github.com/cyberducttape/StePanel/actions/runs/47021611412)
passed the app-lifecycle smoke, including Python stop/start/restart and
resource-slice movement. It ran on source `13543824`; the product files for
these checks are unchanged through `8c04c278` and `671116e6`. This is one
disposable-container run, not repeated recovery certification or proof of
host nftables enforcement. The six-host recovery cohort
[47022528253](https://github.com/cyberducttape/StePanel/actions/runs/47022528253)
on `8c04c278` was canceled before any host completed an iteration because
later Python fixes superseded the source; it does not count as certification.
PERF-01, PERF-02, PERF-04, PERF-05 and independent review
remain open. BUG-01 is fixed in `6a3af16a`. CI
[47034043853](https://github.com/cyberducttape/StePanel/actions/runs/47034043853)
passed its full Go and race suites, recovery drills, real tmpfs ENOSPC recovery,
200-site mixed load, startup and authenticated control-plane checks, and UI
E2E. It failed at the final shell lint because ShellCheck did not know that
the site-location helper assigns `site_private`; `8f806992` declares that source relationship.
Exact-source CI [47036784554](https://github.com/cyberducttape/StePanel/actions/runs/47036784554)
and installed-host smoke
[47036784537](https://github.com/cyberducttape/StePanel/actions/runs/47036784537)
are pending. PERF-03's local behavioral contract passes; the new CI and smoke
will verify that change. A 20-repeat six-host recovery cohort
[47035875920](https://github.com/cyberducttape/StePanel/actions/runs/47035875920)
and 500-site KVM capacity profile
[47035940570](https://github.com/cyberducttape/StePanel/actions/runs/47035940570)
are queued on the same product source; neither is evidence until it completes.
