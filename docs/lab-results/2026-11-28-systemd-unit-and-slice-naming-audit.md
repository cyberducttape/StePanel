# systemd unit and slice naming audit (2026-11-28, `3213273f`)

This is an internal audit, not the independent security review the release
gates require. It continues
[the app deployment security audit](./2026-11-28-app-deployment-security-audit-6011c7f.md):
that audit found application manifests colliding because site names may
contain `-`. The same ambiguity runs through the systemd units and slices that
the root helper `stepanel-appctl` renders.

Site names match `^[a-z0-9_-]{1,32}$` and are chosen by tenant owners
(`POST /api/sites`, `site:deploy`); worker and task names may also contain
`-` and are customer-supplied.

## Findings

### 1. Unit names do not identify their site

| Unit | Name | Collides with |
|---|---|---|
| Node app | `stepanel-app-<site>.service` | the Python app of site `<site minus -python>` |
| Python app | `stepanel-app-<site>-python.service` | the Node app of site `<site>-python` |
| Worker | `stepanel-worker-<site>-<name>.service` | site `<site>-x`'s worker `<rest>` |
| Task | `stepanel-task-<site>-<name>.service`/`.timer` | site `<site>-x`'s task `<rest>` |

Effects, all in root-owned state:

- **Overwrite.** A Python deploy for `foo` writes the unit of site
  `foo-python`'s Node app; site `shop`'s worker `blog-x` writes site
  `shop-blog`'s worker `x`. The rendered unit runs as the acting site's
  user, so no privilege is gained, but the other tenant's service is
  replaced.
- **Suspend, resume and delete act on other sites.** `site_units`, the
  `delete` action and `env-apply`'s restart list glob
  `stepanel-worker-<site>-*` and `stepanel-task-<site>-*`, which also match
  every site whose name starts with `<site>-`. Deleting site `shop` stops,
  disables and removes `shop-blog`'s workers and tasks, and the Python unit
  name of `shop`, which may be `shop-python`'s Node app. Suspending `shop`
  stops them and records them for resume.
- **Python actions.** `python-start`/`stop`/`restart` for `foo` act on
  `stepanel-app-foo-python.service` even when it is `foo-python`'s Node app.

Every unit already carries an unambiguous `Description=` (`StePanel Node app
<site>`, `StePanel Python app <site>`, `StePanel worker <site>/<name>`,
`StePanel scheduled task <site>/<name>`, `StePanel scheduled task timer
<site>/<name>`), so the helper can check ownership without renaming units.

### 2. Site slices nest inside other sites' slices

systemd encodes the slice tree in the name: `stepanel-site-a-b.slice` is a
child of `stepanel-site-a.slice` (systemd.slice(5)). Site `a-b`'s processes
therefore count against, and are limited by, site `a`'s CPU, memory, IO and
task limits, and site `a`'s usage figures include `a-b`. The two sites can
belong to different tenants. Account slices (`stepanel-account-<account>`)
nest the same way when an account name contains `-`.

### 3. Hosting-plan account limits are not enforced

`resource-apply` gives a site placed in a hosting account
`Slice=stepanel-account-<account>.slice` inside its own slice unit. systemd
refuses a parent other than the one the name implies:

```
$ systemd-analyze verify stepanel-site-shop.slice      # systemd 259
stepanel-site-shop.slice:4: Failed to assign slice stepanel-account-alice.slice
to unit stepanel-site-shop.slice, ignoring: Invalid argument
```

The account's aggregate slice is created with the plan's limits, but no site
runs inside it, so a hosting account's sites together are not held to the
plan's aggregate CPU, memory, IO or task limits. Each site's own limits still
apply.

## Fix direction

- **Units:** before writing, starting, stopping, disabling or removing a unit,
  the helper checks that an existing unit's `Description=` names this site
  (and name), and refuses or skips otherwise; the globs filter by the same
  check. No unit is renamed, so existing installations keep working.
- **Slices:** name slices with systemd-escaped components so that `-` in a
  site or account name cannot create nesting, and place a site in its account
  by name (`stepanel-account-<account>-site-<site>.slice`, each component
  escaped) rather than with `Slice=`. Units' `Slice=` lines and the
  resource-status lookup follow the new name, and existing slices migrate on
  the next resource reconcile.
- **Evidence:** an installed-host check that a placed site's slice reports
  the account slice as its parent (`systemctl show -p Slice`), and that two
  sites named `a` and `a-b` have sibling slices.

## Other per-site names checked

- **Sound:** PHP-FPM pool files and sockets (`stepanel-<site>.conf`, and
  sockets with a dotted PHP version that no site name can contain),
  release stages (`.stepanel-release-<site>-<decimal>`), WordPress
  database names (hashed), site Unix users (hashed).
- **Collide, but refused:** route and proxy files `site-<site>-<domain>`;
  every helper refuses a file that serves another domain. WPress import
  database names (`<site>_<suffix>`); `stepanel-dbctl` refuses to create or
  restore over a database that exists or is registered to another site.

## Regression found on the way: customer Redis allocations

`docs/SHARED_HOSTING.md` promises that customer Redis/Valkey `PUT` and
`DELETE` fail closed until a reviewed adapter enforces ACL, namespace and
memory isolation. `cce70ebd` (2026-09-20) replaced that gate with a token
scope check, so a customer could record an allocation, any database number
0–15 included, on a shared server that gives a site no ACL user or memory
limit. Nothing enforced it (the installer does not install Redis), but the
panel promised an isolation that does not exist. The gate is restored on
branch `unit-ownership` (`TestCustomerRedisMutationsFailClosed`).

## Customer endpoint pass

- **SSH keys (`ssh:write`): fixed on the same branch.** `parseSSHKey` read
  the first key with `ssh.ParseAuthorizedKey` and ignored the rest, but
  stored the whole submission. A second key line passed the root helper's
  per-line check (which does refuse options) and was authorized without
  being listed or fingerprinted. Only the tenant's own members could do
  this. An entry is now exactly one key, stored canonically. Keys already
  stored keep their submitted text until replaced.
- **Domain claims: sound.** Claim requests are lowercased and validated;
  checks look up the exact claim, so a differently cased domain elsewhere
  fails closed rather than matching another claim. A claim is bound to the
  site and the tenant that verified it.
- Databases (registration enforced by `stepanel-dbctl`), customer backups,
  tasks (webhooks through `safehttp`) and the build runner were reviewed
  earlier and not re-examined in depth here.

## Status

- **Finding 1 (units):** fixed on branch `unit-ownership`, not yet on
  `main`. `stepanel-appctl` decides ownership by `Description=`
  (`unit_owned`, `claim_unit`, `owned_site_units`): apply refuses to write
  over another site's unit; suspend, resume, delete and the environment
  restart act only on the site's own units; start, stop, restart and task
  kill refuse a unit the site does not own. The root broker's task kill now
  goes through the helper's check instead of calling `systemctl kill` on the
  name. Contract: `scripts/test-appctl-unit-ownership.sh`. The `Description=`
  lines have not changed since each unit kind was introduced, so existing
  units keep their owner.
- **Findings 2 and 3 (slices):** fixed on the same branch. Slice names
  escape each component as `systemd-escape` does (`stepanel-site-shop\x2dblog.slice`),
  and a site whose resource profile names an account is named below that
  account's slice (`stepanel-account-<account>-site-<site>.slice`) instead
  of setting `Slice=`, which systemd ignores in a slice unit.
  `resource-apply` records the account in `/etc/stepanel/resources/<site>.account`;
  every unit of the site takes its `Slice=` from that record, and
  `resource-apply` moves existing services with a `50-stepanel-slice.conf`
  drop-in and a restart, then removes the slice the site left. Sites whose
  names have no `-` and no account keep their slice name. A transient-unit
  probe under the systemd 259 user manager confirmed the escaped account
  site slice sits in `stepanel-account-smoke\x2dacct-site.slice` inside
  `stepanel-account-smoke\x2dacct.slice`. The install smoke now checks the
  same chain on the installed host, and that the site returns to
  `stepanel-site.slice` when the account is removed.

A code change on `main` restarts the recovery cohort.
