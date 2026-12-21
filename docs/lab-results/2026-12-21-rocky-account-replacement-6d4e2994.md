# Rocky KVM account replacement recovery smoke — 2026-12-21

**Result:** Install phase passed on one disposable Rocky Linux 9 KVM guest; the
account lifecycle smoke passed, including replacement-artifact recovery cases.

| Item | Evidence |
| --- | --- |
| Source commit | `59b09eecdbdb2ba54a167a28c10492277a95866a` (test change is `6d4e2994`) |
| Guest image | Rocky Linux 9 GenericCloud, SHA-256 `4f88f4209de50813d8054ab97309e7169a580206a0c4ea04f375d36c4846d50e` |
| Host / guest | Fedora 45, QEMU 11.1.3 / Rocky 9.9, kernel `5.14.0-741.22.1.el9_9.x86_64` |
| Guest resources | 4 vCPU, 4096 MiB RAM; SELinux enforcing; user and project quotas active on `/var/www` and `/home` |
| Phases | Boot 78 s; install 1,635 s; 24 smoke/matrix passes |
| Outcome | Guest shut down; QEMU PID file removed |

The account interruption smoke passed all deterministic creation phases, 20
confirmed randomized SIGKILL interruptions (24 attempts total), simultaneous
operations, unavailable site and NSS inventory checks, mount creation while a
delete waited on its lock, placement/deletion contention, and foreign-account
protections. The new cases passed: a replacement same-name group with a
different GID was preserved, and a replacement residual home directory was
preserved with its journal left for operator review. Root broker interruption,
backup and restore interruption, WordPress outage recovery, Git deployment
recovery, and application lifecycle checks also passed in the install phase.

This run did not execute the full recovery matrix (`CERT_INSTALL_RECOVERY_MATRIX=0`).
Python 3.12/3.13 runtime migration was skipped because those interpreters were
not installed. The listening-limit check was not enforced because this host's
systemd lacks `+BPF_FRAMEWORK`.

The local KVM source bundler used for this run included two preexisting
untracked workspace directories (`.cache/` and `.config/`) in its guest source
archive. There were no tracked working-tree changes; the account code and test
were from the source commit above. The bundler now uses committed files plus
tracked edits and excludes untracked host files; a regression test covers that
contract. Hosted exact-checkout CI and the broader installation, upgrade,
quota, repeated-recovery, and capacity gates remain pending. This run is
single-host smoke evidence and does not change the production **NO-GO** status.
