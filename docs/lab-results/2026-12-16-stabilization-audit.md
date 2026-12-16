# Stabilization audit — 2026-12-16

Production readiness is **not established**. This report separates completed
checks from running checks and records the exact source each result covers.

## Completed evidence

| Check | Source | Observed result |
| --- | --- | --- |
| Repository vet, Go tests and coverage | `58aee816` | Passed; aggregate coverage 62.9% against 50% minimum; all package floors passed. Race and subsequent production-gate stages were still running when recorded. |
| Release metadata and publication contracts | `58aee816` | `bash scripts/check-release.sh` passed. This does not publish or certify a release archive. |
| Six-host installation run | `9d102f53` | AlmaLinux 9 and Rocky 9 passed with both Apache and Caddy. Ubuntu Apache/Caddy failed at Python listener verification. |
| Non-interrupted container upgrades | `06ff3892` | v0.6.0 and v0.7.0 scenarios passed, including their rollback drills. The complete matrix has not passed. |
| Escaped-cgroup listener regression | `4d3ddc14` | Test fails against the old implementation and passes after preserving literal systemd path escapes. Installed-host verification remains pending. |
| Combined database/spool outage recovery | `cd658ab6` | Domain/withdrawal tests passed. A fresh application instance with an unreadable spool withholds old confirmations. This models memory loss; it is not a physical power-loss test. |
| Missing diagnostic generation and read-only database | `58aee816` | Invalidation rejects writes that do not persist a generation. |

Hosted evidence:

- [Six-host installation run, 9d102f53](https://github.com/cyberducttape/StePanel/actions/runs/49422551045).
- [Upgrade matrix, 06ff3892](https://github.com/cyberducttape/StePanel/actions/runs/49743363312).
- [Targeted Python installation run, 4d3ddc14](https://github.com/cyberducttape/StePanel/actions/runs/49743520913).
- [Upgrade retry validation, 54fd67cf](https://github.com/cyberducttape/StePanel/actions/runs/49745583938).

The verification-interruption case at `06ff3892` failed because the harness
continued to export `/etc/stepanel/rclone.conf` after the installer migrated
that file into service-owned credential storage. `958338ca` selects the
existing migrated configuration before retry; `54fd67cf` runs its regression
in CI. A passing non-interrupted upgrade does not verify this fix.

## Local KVM certification in progress

The existing `deploy/lab/local-kvm-certification.sh` harness runs from a clean,
detached `58aee816` checkout, isolated from subsequent edits. Requested phases
are boot and installation, with the full recovery matrix enabled.

- Official Rocky 9 cloud-image SHA-256:
  `4f88f4209de50813d8054ab97309e7169a580206a0c4ea04f375d36c4846d50e`.
- Guest kernel: `5.14.0-741.22.1.el9_9.x86_64`.
- Boot passed in 79 seconds with SELinux mount labeling and both user and
  project quotas active on the website filesystem.
- Installation and its drills are running. Quota enforcement, private Git
  clone recovery and SFTP checks have progressed; the overall installation
  and recovery phase is not yet a pass.
- Local evidence directory: `/var/tmp/stepanel-production-audit/`.
  Test credentials are private and are not part of this report.

## Remaining acceptance evidence

1. Pass the complete installation and N-1 matrices for the final candidate,
   including interrupted verification and filesystem migration.
2. Verify Python activation and rollback on installed Ubuntu and native KVM
   after the escaped-cgroup fix, including occupied ports and concurrent
   lifecycle actions.
3. Finish the local repository production gate, including race tests,
   recovery drills, benchmarks, mixed load and documentation checks.
4. Finish native quota, account interruption, mount-topology and full
   recovery certification. Restricted provider environments remain distinct
   from ordinary KVM compatibility.
5. Prove deliberate web-server migration and rollback with real populated
   historical installations; same-server upgrade results alone are insufficient.
6. Repeat the final candidate's required gates after any subsequent fixes;
   older-source passes must not be reported as current-source certification.

The UX consolidation and incremental package extraction recommendations
remain part of the broader audit. They do not replace the reliability and
recovery acceptance evidence above.
