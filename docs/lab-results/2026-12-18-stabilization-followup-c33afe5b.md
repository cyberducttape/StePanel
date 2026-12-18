# Stabilization follow-up — 2026-12-18

Production readiness is **not established**. This report records repository
gate evidence for exact source `c33afe5b` and keeps installed-host and upgrade
acceptance separate.

## Completed repository evidence

`PATH=/home/stephanl/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.12.linux-amd64/bin:$PATH bash scripts/production-gate.sh`
passed on source `c33afe5b`.

- `go vet ./...` passed.
- `go test -p 1 -timeout 10m ./... -coverprofile=... -covermode=atomic`
  passed. Aggregate root-package coverage was 60.9%; every configured
  per-package floor passed.
- All four root-package race shards, workflow interruption races, and races
  for the remaining packages passed.
- Benchmarks, mixed HTTP load, asset validation, Bash syntax checks, and the
  repository script checks passed.
- The mixed-load case served 200 sites with 180 requests, four readers, and
  20 backup jobs. It passed with p95 39.721 ms and maximum latency 194.5 ms.
- `TestBackupRehearsalReservesExpandedSpaceBeforeExtraction` passed 50
  consecutive race-enabled runs after its free-space fixture was moved away
  from an equality boundary.

This verifies the repository software gate. It does not certify performance
on representative customer hosts, physical power loss, all supported
virtualization providers, or a release archive.

## Findings carried into this follow-up

| Finding | Current code status | Evidence and remaining limit |
| --- | --- | --- |
| SP-001: account enumeration can fail open | Fixed in `fc4c6a85` | Passwd/group enumeration errors and malformed snapshots stop destructive cleanup. Focused account recovery tests and the repository gate pass. |
| SP-002: interrupted cleanup can hit replacement identities | Fixed in `fc4c6a85` | Deletion snapshots bind original UID/GID and home device/inode; ambiguous legacy markers require operator review. Focused replacement-state tests pass. |
| SP-003: ShellCheck warnings block CI | Fixed in `fc4c6a85` | Both reported warnings were corrected; the current repository static checks pass. |
| SP-004: bootstrap APT updates lack strict retries | Fixed in `fc4c6a85` | Bootstrap uses strict update error handling and bounded retries; bootstrap tests pass. |
| SP-005: visitor withdrawal may be lost on combined outage and restart | Fixed in `39c0937d` | Unclean startup invalidates persisted confirmations; child-process failure/restart tests cover a readable empty spool after DB and spool write failures. |
| SP-006: historical site fixture lacks application-level coverage | Partially addressed | The fixture requests a PHP endpoint using a SELECT-only database user and checks site identity. The N-1 run exposed v0.7's numeric PHP-FPM boolean flags, which PHP-FPM 8.3 rejects; the installer now converts only root-owned, StePanel-marked pools to equivalent textual booleans before package-triggered restarts. The N-1 fixture injects the historical numeric representation and checks the value and PHP/database behavior through upgrade and rollback. Trusted HTTPS, SFTP/login, and scheduled-backup behavior across rollback remain open. |
| SP-A01: PHP-FPM migration command failures | Hardened; hosted rerun pending | Each staging, transform, sync, compare, and rename operation has an explicit result check; pre-rename failures keep the original file. CI on `09ca1886` exposed that Ubuntu's `stat -c %C` fails when a file has no SELinux label ([run 50272720426](https://github.com/cyberducttape/StePanel/actions/runs/50272720426)); the helper now reads context with `ls -Z`, preserves labeled contexts, and accepts `?` for unlabeled files. Regression tests cover the no-label case and injected command failures. |
| SP-A09: upgrade pool assertion could pass without inspecting a pool | Fixed in follow-up | The extracted assertion requires at least one regular pool and rejects symlinks, duplicate settings, and partial migration; a focused contract test covers these cases. Hosted N-1 certification is pending. |

## Current hosted evidence

| Check | Run | State when recorded |
| --- | --- | --- |
| N-1 upgrade matrix on c33 | [50252075096](https://github.com/cyberducttape/StePanel/actions/runs/50252075096) | Completed failed: all eight scenarios failed while the historical release published the pre-upgrade route; no candidate upgrade was tested |
| N-1 diagnostic rerun on 4f | [50258514203](https://github.com/cyberducttape/StePanel/actions/runs/50258514203) | Cancelled before scenarios started when the newer source was pushed |
| N-1 application-coverage run on 8f | [50259853183](https://github.com/cyberducttape/StePanel/actions/runs/50259853183) | Cancelled before scenarios started when the newer source was pushed |
| N-1 application-coverage run on f4 | [50260988063](https://github.com/cyberducttape/StePanel/actions/runs/50260988063) | Cancelled after partial execution; v0.7.0 fixtures failed before candidate upgrade because PHP-FPM 8.3 rejected `display_errors = 0`, and v0.6.0 container setup could not invoke its sudo helper under `RestrictSUIDSGID=true` |
| Diagnostic N-1 run on a5896e4 | [50263418209](https://github.com/cyberducttape/StePanel/actions/runs/50263418209) | In progress; logs confirmed the PHP-FPM boolean incompatibility and the container-only sudo restriction before candidate upgrade |
| N-1 on d4877235 | [50270922033](https://github.com/cyberducttape/StePanel/actions/runs/50270922033) | Queued without scenarios starting when the PHP-FPM failure handling and assertion tests were added; rerun the complete matrix on the new exact source |
| Ubuntu 24.04 Caddy/MariaDB installation smoke on c33 | [50251967633](https://github.com/cyberducttape/StePanel/actions/runs/50251967633) | Passed |
| CI integration on c33 | [50251967581](https://github.com/cyberducttape/StePanel/actions/runs/50251967581) | Failed container vulnerability scan on high-severity shadow-utils CVE-2026-150246; f4 upgrades the affected `login` and `passwd` packages |
| CI integration on f4 | [50260958481](https://github.com/cyberducttape/StePanel/actions/runs/50260958481) | Queued |
| Installation smoke on f4 | [50260958629](https://github.com/cyberducttape/StePanel/actions/runs/50260958629) | Queued |
| CodeQL on c33, 8f, and f4 | [50251967434](https://github.com/cyberducttape/StePanel/actions/runs/50251967434), [50259825297](https://github.com/cyberducttape/StePanel/actions/runs/50259825297), [50260958659](https://github.com/cyberducttape/StePanel/actions/runs/50260958659) | c33 and 8f passed; f4 queued |

The c33 matrix reproduced the same HTTP 503 in every scenario before candidate
upgrade began. Later logs showed two fixture setup failures before any candidate
upgrade: v0.7 emits numeric PHP-FPM boolean flags rejected by PHP-FPM 8.3, and
the historical systemd unit blocks its own sudo-based route helper. The
candidate now performs a semantics-preserving, root-owned pool migration before
APT/DNF can restart PHP-FPM. The fixture normalizes the legacy helper's default
flags only to get the old site running, then restores the exact historical 0/1
values before candidate installation; the candidate must migrate them back and
preserve the PHP/database site through upgrade and rollback. It seeds the route
using the previous release's installed root helper rather than relaxing that
release's systemd sandbox. The QEMU cleanup path includes root-broker and
PHP-FPM journals and kernel namespace/mount messages. No matrix counts as
upgrade evidence until a full run passes on one exact source.

## Remaining release gates

1. Complete all eight v0.6.0/v0.7.0 N-1 scenarios on the current source,
   including interrupted filesystem migration, QEMU guest loss, and rollback.
2. Complete the current installation and CI workflows; run the full supported
   OS/web-server installation matrix on one exact source.
3. Pass the new application-level PHP request with restricted database
   credentials; add trusted HTTPS, SFTP/login, and scheduled-backup checks
   across rollback. The fixture change is not verified until the N-1 run passes.
4. Finish repeated installed-host recovery and mount-topology certification,
   including restricted container providers and production filesystem
   behavior. The Rocky KVM account-interruption pass is useful evidence but
   does not cover those environments.
5. Re-run every required hosted gate after any product or test-harness change
   that affects its scope. Older-source passes remain historical evidence.

Production remains **NO-GO** until these release gates have reviewed evidence.
