# Quota-enabled Ubuntu 24.04 XFS install smoke — `c6286967`

**Date:** 2026-12-19  
**Source:** `c6286967ba5decc78bac9fb935b618a00d270e27`  
**Run:** [50518525667](https://github.com/cyberducttape/StePanel/actions/runs/50518525667)  
**Result:** Passed on one disposable Ubuntu 24.04 XFS guest; not production certification

The workflow booted Ubuntu 24.04 in a QEMU guest with a quota-enabled XFS
volume at `/var/www` and user quotas on `/home`, then installed StePanel with
Caddy and MariaDB. The full install smoke passed. Its quota-specific branch
verified the aggregate Git staging project limit by accepting a first 700 KiB
write and requiring a second 700 KiB write to fail under a 1 MiB project
limit. The customer-site smoke also reported that the starter account quota
was enforced. These results came from the integrated smoke script and a
successful job; the log did not record the kernel's quota error text.

The run also passed account lifecycle interruption recovery (21 confirmed
SIGKILLs and three completed attempts out of 24), root-broker interruption
recovery, install/recovery checks, SFTP/FTPS checks, and application lifecycle
smokes. The database-backed WordPress recovery proof measured **129,536 ms**
in this emulated guest. That is one observed recovery time, not an RTO target.

This source predates the bootstrap-only commits and the capacity lab fixture
correction. The later PHP-FPM migration code was extracted into a helper with
rollback tests; it does not change quota behavior. The result is one XFS guest
pass and does not establish physical-host performance or a supported quota
capacity limit. The earlier [ext4 quota run](https://github.com/cyberducttape/StePanel/actions/runs/47525775198)
is documented separately.
