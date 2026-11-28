# Response to the 2026-11-28 architecture and security review

The review listed twelve findings and a tenant isolation contract. Some
findings described code that later changes had already replaced; this
record answers each one against the branches as they now stand.

| # | Finding | Status | Where |
|---|---|---|---|
| 1 | Port allocation is check-then-act across sites | **Fixed.** Node deploy, Node rollback, Python deploy and Python recovery hold a host-wide `app-port:registry` lease (in-process and SQLite, the same fenced lock used for sites) from the check until the manifest names the port. A relational claims table would also remove the scan (finding 8); not done yet. | #118 |
| 2 | Manifest ownership does not prove the listener's identity | **Mitigated at the source.** Tenant units may listen only on their own port (`SocketBindAllow=tcp:<port>`, `SocketBindDeny=any`); workers, tasks and package commands may not listen at all. This needs systemd's BPF framework, which RHEL-family systemd lacks (`-BPF_FRAMEWORK` on Rocky Linux 9, KVM run 46189223538), so it holds on Ubuntu but not on Rocky or AlmaLinux, and never for SSH shells. Closing it everywhere needs per-site Unix sockets or an SELinux port policy. Verifying the listener's cgroup before routing, and Unix sockets for runtimes that support them, remain open. | `tenant-isolation` |
| 3 | Loopback stays reachable | **Open, documented.** Loopback services must authenticate (MariaDB does; Redis/Valkey customer allocations stay fail-closed until an isolation adapter exists). Per-tenant network namespaces are the long-term fix; the [threat model](../THREAT_MODEL.md) keeps hostile multi-tenant isolation out of scope. The nameserver exception is address-based because `IPAddressAllow=` cannot restrict ports. | — |
| 4 | Node and Python manifests collide | **Fixed.** Python manifests live in `python/<site>.json`, migrated at startup; regression test for site `foo`'s Python app beside site `foo-python`'s Node app. | #118 |
| 5 | Python reconciliation does not revalidate | **Fixed.** Lock first, re-read the manifest, check its identity, resolve the document root again, recheck the port under the port lock, then apply; a suspended site is refused by the lock. | `tenant-isolation` |
| 6 | Corrupt manifests fail open | **Fixed.** Ownership becomes unknown and no port is assigned; site deletion still proceeds. | `tenant-isolation` |
| 7 | IPv6 allow-list validation | **Fixed.** Entries are parsed (groups, one `::`, embedded IPv4); malformed forms such as `::::` are refused. The installed host's tenant egress smoke checks actual connectivity. | `tenant-isolation` |
| 8 | Port discovery scans every manifest | **Open.** Bounded by the port lock; the claims table in finding 1 would remove it. | — |
| 9 | Root package size | **Open.** Follows the incremental extraction in [CODE_ORGANIZATION.md](../CODE_ORGANIZATION.md). | — |
| 10 | Node and Python lifecycles differ | **Open.** Python recovery now shares the lock, port and identity checks; one runtime lifecycle contract is the next step. | — |
| 11 | Overview cache waits ignore the context | **Fixed** for the waiting caller; a bounded build deadline is open. | `tenant-isolation` |
| 12 | Support bundle cost | **Open**, low priority. | — |

## Tenant isolation contract

| Area | State |
|---|---|
| CPU, memory, processes | Site slice for apps, workers, tasks, package commands and, on plans with dedicated PHP, the site's PHP-FPM master. Slices nest by account and no longer by `-` (#119). Other plans' PHP pools share the distribution's PHP-FPM service; SSH/SFTP sessions run in the user's logind slice. |
| Disk capacity | User and project quotas. |
| Disk throughput | `IOWeight` only; per-device `io.max` open. |
| Filesystem visibility | Units: read-only system, own site tree only (`/var/www/sites` is an empty tmpfs with the site bound in; placed sites see only their home paths). PHP: `open_basedir` and Unix permissions. SSH/SFTP: Unix permissions, no chroot. |
| Temporary directories | `PrivateTmp` for every unit; PHP uses its per-site state directory; SSH sessions share `/tmp`. |
| Network | Egress policy on every unit, PHP-FPM, package commands and (new) SSH/SFTP sessions; units may listen only on their own port where systemd has its BPF framework (Ubuntu; not RHEL-family; never SSH shells). Loopback reachable (finding 3). |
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
