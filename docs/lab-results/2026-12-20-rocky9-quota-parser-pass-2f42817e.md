# Rocky 9 quota-enabled install smoke — passed

**Date:** 2026-12-20 UTC  
**Source:** `2f42817e0bc3c1b9cd589f1a121ea1a2f8213f06` (clean)  
**Host:** disposable Rocky Linux 9 KVM guest on Fedora 45  
**Result:** Boot and full installation smoke passed

## Environment and execution

The cloud image checksum was verified against Rocky's published checksum.
The guest had 4 GiB memory, four vCPUs, and ext4 filesystems with project and
user quotas enabled for `/var/www` and `/home`. The guest kernel reported
SELinux labels and quota support. The local certification script recorded a
67-second boot and a 1,576-second install phase with 24 smoke and matrix
checks passing. The run used one recovery-matrix iteration and did not run the
N-1 upgrade matrix.

## Relevant results

- The install smoke passed the customer-site check for account
  `cismokecust`, including the starter quota.
- The account quota usage parser was separately exercised on this retained
  guest against Rocky's `quota` output. It correctly parsed device-plus-mount
  records and returned valid usage and limits when `quota` exited nonzero
  because the account was over its inode limit.
- Project aggregate writes and concurrent project-quota writes were rejected
  with `EDQUOT`. The inode quota rejected file creation with `EDQUOT` after
  987 files.
- The WordPress database outage recovery proof passed with a measured
  **24,618 ms** restore-to-ready interval.
- A Git deployment interrupted at activation recovered; a follow-up deployment
  passed. Its deployed file passed `matchpathcon` with SELinux enforcing.
- Root-broker interruption and account lifecycle interruption smoke passed.
  The account test observed 21 confirmed SIGKILL interruptions in 24 attempts
  and then completed recovery.

## Limits

This is one local disposable KVM guest and one recovery iteration. The exact
source predates the capacity fixture change in `f364c248`; it provides no
capacity workload evidence. It does not establish N-1 upgrade, trusted public
HTTPS, external login, restricted-container compatibility, repeated recovery,
or a production recovery-time guarantee. The account-quota usage check after
exceeding the inode limit was a targeted manual check on the retained guest,
while the installation smoke independently confirmed the configured starter
quota and the test's `EDQUOT` behavior.
