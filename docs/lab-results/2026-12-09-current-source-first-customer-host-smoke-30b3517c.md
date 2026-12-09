# Current-source first-customer host smoke — 2026-12-09

## Result

The six-host installation matrix
([run 48221057132](https://github.com/cyberducttape/StePanel/actions/runs/48221057132))
and quota-enabled install smoke
([run 48220308793](https://github.com/cyberducttape/StePanel/actions/runs/48220308793))
passed on exact product source
[`30b3517c6424273b47f432d0dbd1e92f7680abba`](https://github.com/cyberducttape/StePanel/commit/30b3517c6424273b47f432d0dbd1e92f7680abba).
The matching integration CI
([48220308772](https://github.com/cyberducttape/StePanel/actions/runs/48220308772)),
CodeQL
([48220308866](https://github.com/cyberducttape/StePanel/actions/runs/48220308866)),
and push-triggered Ubuntu/Caddy installation smoke
([48220308823](https://github.com/cyberducttape/StePanel/actions/runs/48220308823))
also passed.

The six-host matrix ran the installed-host workflow once for each combination
of Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 with Apache or Caddy, using
MariaDB. Its disposable systemd hosts exercised the customer sign-in and MFA,
site creation, SFTP, backup and restore, WordPress recovery, and cPanel import
and recovery smoke paths.

The separate quota run used a disposable Ubuntu 24.04 QEMU guest with ext4.
It verified user and project quota enforcement on `/var/www`, user quota
enforcement on `/home`, and a customer site created under its starter quota.
It passed WordPress database-backed HTTPS recovery, cPanel import/recovery,
SFTP and FTPS checks, backup and restore recovery after injected worker loss,
rootless release-pipeline checks, and backup/file-restore recovery from real
`ENOSPC` conditions. After killing and rebooting the QEMU process with the same
disks, it rechecked service readiness and active quota enforcement. The
WordPress recovery measured 130,455 ms under QEMU TCG emulation; this is a lab
measurement, not a customer RTO guarantee.

## Limits

- This is one pass per host combination and one quota-enabled ext4 guest. It
  does not constitute repeated recovery certification.
- QEMU guest termination is not physical host power-loss evidence. XFS and
  real production mounts were not tested.
- The test hostname was `panel.example.test`. The install report correctly
  left trusted public HTTPS, public DNS, and external login access pending.
  No public DNS record, certificate issuance, or off-network browser login
  was verified.
- This run installed a release-shaped source tree; it did not test an official
  tagged production release.
- These results do not close the P0 gates or change the production decision.
  StePanel remains Operator Beta / NO-GO for the v1 production promise until
  the remaining gates are evidenced and reviewed.

The CI logs, install output, and disposable-guest diagnostics are attached to
the linked workflow runs.
