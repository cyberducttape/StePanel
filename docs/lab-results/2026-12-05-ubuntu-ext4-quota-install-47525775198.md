# Ubuntu 24.04 ext4 quota-enabled install smoke

**Run:** [47525775198](https://github.com/cyberducttape/StePanel/actions/runs/47525775198)  
**Product source:** `98ff993264b07a69844cb0105d6cd55e2040e26c`  
**Result:** Passed on 2026-12-05; the uploaded install and VM-console artifacts were reviewed.

The workflow booted a disposable Ubuntu 24.04 QEMU guest with dedicated ext4
volumes for `/var/www`, `/home`, and an ENOSPC test filesystem. Its cloud-init
assertions checked active user and project quotas on `/var/www` and user quotas
on `/home` before installation. The installer completed with Caddy and MariaDB,
and the installed smoke exercised the customer starter quota. A Git release
staging write was rejected with `Disk quota exceeded`.

The workflow then killed the QEMU process, restarted the same guest disks, and
verified that systemd and StePanel readiness recovered. It checked the quota
mount options and active quota state again after reboot. The final ENOSPC drill
used the dedicated test filesystem to exercise backup and file-restore
recovery. The rootless runner and release-pipeline smoke also passed.

This is one disposable QEMU guest run on ext4. It does not establish physical
host power-loss durability, repeated recovery reliability, behavior on real
production mounts, or XFS behavior. The separate listening-port limit remains
unenforced on this host because its systemd lacks `+BPF_FRAMEWORK`; that result
does not affect the quota assertions. Production remains **NO-GO**.
