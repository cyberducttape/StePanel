# Physical host test plan: power loss and production mounts

Two release gates in [V1_PRODUCTION_GATES.md](./V1_PRODUCTION_GATES.md) need
real hardware and an operator: **physical power loss** during mutating
operations, and **real production mounts** (the filesystems and quota
options a production host uses). The KVM drills already pass on emulated
guests; this plan reuses the same scripts on real machines so the results
are directly comparable. Record each run as a file in
[lab-results](./lab-results/) named `YYYY-MM-DD-physical-<test>-<commit>.md`.

Use only dedicated test machines. The power-loss drills require an
`--unsafe-lab` install, which enables pause markers, and they destroy data
on the host.

## What to have ready

- A machine you can power-cut without warning: a switched PDU outlet, IPMI
  or Redfish `power off` (not `soft`), or the physical switch. A clean
  shutdown does not count.
- Disks representative of production: one SSD or NVMe with its volatile
  write cache in its default state (record `hdparm -W` or `nvme get-feature
  -f 6`), and, if you can, one RAID controller with a battery or flash
  cache.
- Rocky Linux 9 or AlmaLinux 9 and Ubuntu 24.04, the supported targets in
  [COMPATIBILITY.md](./COMPATIBILITY.md).
- The exact commit under test, checked out on the host. Record `git
  rev-parse HEAD` in the result.

## Part 1: power loss during mutating operations

### Install

```sh
sudo bash install.sh --unsafe-lab   # plus the webserver/database options under test
sudo systemctl is-active stepanel stepanel-root-broker
```

### Each scenario

Run every scenario in
`deploy/lab/abrupt-loss-operation-drill.sh` (file-restore, database-restore,
git-deploy, app-deploy, app-stop, app-start, app-restart, app-rollback,
retention, control-plane, backup-interrupted). For app-rollback also run
`DRILL_APP_POINT=manifest-written` and `DRILL_APP_POINT=committed`.

```sh
sudo bash deploy/lab/abrupt-loss-operation-drill.sh SCENARIO prepare
sudo bash deploy/lab/abrupt-loss-operation-drill.sh SCENARIO start
# start returns once the operation is paused at its kill point.
# Cut power now: PDU off, or `ipmitool chassis power off`. Wait 10 s.
# Power on and let the host boot normally.
sudo bash deploy/lab/abrupt-loss-operation-drill.sh SCENARIO verify
```

`verify` prints `PASS`, or the first broken invariant and exits non-zero.
The invariants are listed at the top of the drill script; they are the
same ones the KVM runs check.

### Repetitions and what to record

- At least **three** passes of every scenario on each disk type, and at
  least one full set on each distribution.
- For each run: scenario, kill point, disk and cache state, filesystem and
  mount options, power-cut method, `verify` output, and on failure
  `journalctl -b -1` plus `journalctl -b` for `stepanel*` units.
- A failure is a release blocker until it is explained. Do not rerun it
  until it passes and record only the pass.

### Beyond the drill script

Cut power once each, without a pause marker, during:

1. A large site backup (several GB), mid-write.
2. An upgrade: running `install.sh` of a newer commit over the installed
   host ([upgrades](./INSTALLATION.md#upgrades-and-rollback-boundary)).
3. Heavy control-plane load (`deploy/lab/control-plane-db-outage-smoke.sh`
   or the capacity profile), to stress SQLite WAL recovery.

After each boot: `stepanelctl doctor --production`, `/opt/stepanel/stepanel
verify-audit /var/lib/ste-panel/audit.jsonl`, and the panel's
readiness endpoint must all be healthy, or report a specific, recoverable
fault.

## Part 2: real production mounts

The KVM runs use loopback ext4 and XFS images. These tests use the mount
layout a production host would have. Follow
[INSTALLATION.md](./INSTALLATION.md#prepare-filesystem-quotas) to set the mounts up; never
initialise quotas on a filesystem holding data you need.

| Layout | `/var/www` | `/home` | Quota options |
|---|---|---|---|
| A | on `/` (ext4) | on `/` | `usrquota,prjquota` with the ext4 `quota,project` features |
| B | separate ext4 volume | separate ext4 volume | as A |
| C | separate XFS volume | separate XFS volume | `uquota,pquota` |
| D | LVM thin volume (ext4 or XFS) | same volume group | as A or C |

For each layout:

1. Record `findmnt -no SOURCE,FSTYPE,TARGET,OPTIONS -T /var/www` and `-T
   /home`, and `/etc/fstab`.
2. Install normally (not `--unsafe-lab`) and run the installer's preflight.
   It must pass, or refuse with an exact instruction.
3. Run the install smoke the KVM harness uses: copy the checkout to
   `/work` (the smoke reads its helpers from there) and run `sudo env
   STEPANEL_UNSAFE_LAB=1 STEPANEL_QUOTA_SMOKE=1 bash
   /work/deploy/lab/install-smoke.sh` on a disposable copy of the layout. It
   exercises customer quotas, Git staging project quotas (`Disk quota
   exceeded` must appear) and the resource slices, including a site placed
   under a hosting account's slice. Then reinstall without `--unsafe-lab`
   for steps 4 to 6.
4. Reboot. Check `systemctl status quotaon.service` (the StePanel drop-in
   must make it succeed), `repquota -a`, and that a quota is still enforced
   by writing past a test site's limit as its Unix user.
5. Fill the volume with a file owned by root until `df` shows it full, then
   run a backup and a file restore. Each must fail cleanly or complete;
   neither may leave a partial site.
6. On layout D, also fill the thin pool, not just the filesystem, and repeat
   step 5.

## Reporting

A result file must name the commit, hardware, distribution, kernel,
filesystem, mount options, and every scenario with its outcome. Link it
from the matching rows of [V1_PRODUCTION_GATES.md](./V1_PRODUCTION_GATES.md)
("VM crash testing: power loss …" and the quota rows). A gate closes only
when every scenario has passed on the release candidate's exact source.
