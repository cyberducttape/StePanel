# Release gate evidence log (to 2026-12-29)

These dated updates were kept at the top of
[V1_PRODUCTION_GATES.md](../V1_PRODUCTION_GATES.md) until 2027-01-01. They are
kept verbatim, apart from link paths, as history. "Current", "open" and
"pending" describe the time of writing; they are not current evidence and must
not be used for release approval. Earlier snapshots are in
[EVIDENCE_HISTORY.md](./EVIDENCE_HISTORY.md).

**Stabilization update (2026-12-29 14:59 UTC):** Main is `28faa304` (PR #203).
PR #203 merged after its normal CI, race, UI, CodeQL, documentation, and review
checks passed, and all eight v0.6/v0.7 container and QEMU N-1 upgrade/interruption
scenarios passed in [run 52514944433](https://github.com/cyberducttape/StePanel/actions/runs/52514944433).
PR #202 is open at `c2c02d58` (latest product changes are at `18513581`; the
newer commit updates rollback security contract tests). It adds Caddy route isolation and rollback
verification. Review found that route-delete rollback used a `/tmp` snapshot
and removed that snapshot on exit even when restore failed. It now stages and
syncs the snapshot beside the route, retains it after incomplete rollback, and
does not reload Caddy until the restored route and view are verified. The
focused rollback contract and full local shell-contract suite pass. The local
Go tests, vet, and full race suite also pass. PR CI and docs checks are pending;
CodeQL is queued. Exact-source six-host install (52537142598), N-1 upgrade
(52537147034), and ext4 quota (52537151934) are pending/queued; XFS quota
(52537156538) and 500-site Apache capacity (52537160849) are in progress;
500-site Caddy capacity (52537165654) is queued. No new host result is
available yet. Production remains **NO-GO** until those gates and the
unexplained Apache exit under capacity are resolved.

**Follow-up audit (2026-12-29 16:19 UTC):** fetched `origin/main` is
`28faa304e8c49ae2b466fbbbf69dd4524a04307f` (PR #203). The 500-site Apache
diagnostic run on product source `18513581`
([52505291176](https://github.com/cyberducttape/StePanel/actions/runs/52505291176))
has a confirmed `EMFILE` failure: three event-MPM children failed
`apr_pollset_create` with `Too many open files`, then the master exited and
systemd restarted it. The route helper rejected success, rolled back its
configuration, and verified service recovery. That run did not capture the
old process soft/hard `RLIMIT_NOFILE`. PR #206 adds `LimitNOFILE=65536`, raises
the active master before enumerating workers, and verifies the process limits
without restarting Apache. Exact-host and 500-site verification remains
pending.

Open PRs #202 and #205 have checks queued. PR #206 (`1ab6e0cc`) is stacked on
PR #207, which corrects a quota rollback fixture that previously failed on
both the injected forward remount and its compensation remount. The combined
shell contract, pinned Go tests, formatting check and vet passed locally; the
race suite was still running, and hosted CI, CodeQL, docs and installed-host
checks were queued at this snapshot. Six-host install, N-1 upgrade, ext4/XFS
quota, and Apache/Caddy 500-site workflows were dispatched on the exact PR
#206 head but had not started. These runs are not certification evidence until
their results are reviewed.

Source review confirms other requested fixes already present: PR #190 staged
and journaled scheduled-task publication with interruption-boundary tests;
PR #191 consolidated Apache lifecycle management; PR #195 added periodic
durable host reconciliation with bounded retry/backoff and metrics; and the
upgrade smoke correlates the exact scheduled-backup operation key with its
artifact. Route batching at 2,000 domains remains open. The release workflow
reuses the install-tested archive and blocks stable publication while this
document says NO-GO.

The XFS workflow run
[52061670121](https://github.com/cyberducttape/StePanel/actions/runs/52061670121)
is not evidence of quota failure. Its task smoke saw
`Reload daemon failed: Message recipient disconnected from message bus without
replying`; the same guest journal records systemd re-executing for
`apt-daily-upgrade.service` before the lost D-Bus replies. The helper retained
pending reconciliation state and returned failure. This is a transient
systemd-manager reconnection window in the test host, not a confirmed quota
defect. A retry/recovery smoke during that manager re-exec remains useful.

**Apache retry follow-up (2026-12-29 16:35 UTC):** a source review of PR #206
found that a retry after a successful drop-in write and failed `daemon-reload`
could see the file as unchanged and skip reloading systemd. The installer now
checks the loaded `LimitNOFILE` and `Restart=on-success` properties on every
run, reloads only when either is stale, and verifies both afterward. This
preserves recovery policy correctness even when the first install is
interrupted. Deterministic tests cover stale loaded properties, failed reload,
inspection failure, live process limit adoption, and worker fork during
adoption. The full shell contract suite passes locally on the combined PR #206
and #207 source.

Current PR #206 head is `42605d3e470546f61b11d84cac69387de86e15df`. Its CI,
CodeQL, and documentation jobs remain queued. The exact-head six-host install,
N-1 upgrade, ext4/XFS quota, and Apache/Caddy 500-site workflows were
redispatched and remain queued. The earlier exact-head runs were cancelled
after this shell-only correction, so they are not current evidence. Production
remains **NO-GO** until all exact-source installed-host and capacity evidence
is reviewed and the other gates are closed.

## Current release status

Production is **NO-GO**. The [P0 table](../V1_PRODUCTION_GATES.md#p0--required-before-10) is the
record of each gate's status and remaining work.

Task deletion follow-up for PR #205: the timer-removal smoke now explicitly
re-enables the timer before its active-state assertion and recreates the task
after deletion before later execution/history checks. The helper also resets
an identity-verified loaded task unit from `failed` to `inactive` after stop,
then re-reads and verifies its systemd identity and state before deleting
artifacts. A failed reset preserves task files. Unit regressions cover both
successful and failed reset paths. Installed-host task smoke remains required
before this behavior is certified.

As of 2026-12-29 14:59 UTC, main is `28faa304` (PR #203). PR #203 merged
after its normal CI, race, UI, CodeQL, documentation, and review checks passed,
and all eight v0.6/v0.7 container and QEMU N-1 upgrade/interruption scenarios
passed in [run 52514944433](https://github.com/cyberducttape/StePanel/actions/runs/52514944433).
PR #202 is open at `c2c02d58` with the PR #203 installer changes included.
Its CI and docs checks are pending and CodeQL is queued. Exact-source runs are
queued or pending: six-host installation 52537142598; N-1 upgrade 52537147034;
ext4 quota 52537151934; and 500-site Caddy capacity 52537165654. XFS quota
52537156538 and 500-site Apache capacity 52537160849 are in progress. No
finished result is available yet. Focused local Apache and Caddy regressions
pass, including delayed Apache-exit recovery, Caddy mount-inspection failures,
and Caddy apply/delete rollback failure injection. Production remains **NO-GO**
until installed-host and capacity gates complete and the unexplained Apache
exit is resolved.

The latest 500-site Apache KVM failure
[52505291176](https://github.com/cyberducttape/StePanel/actions/runs/52505291176)
was on source `358114444040a42d00e1221256a2373b87fc3803`, before the measured
workload. Apache exited cleanly two seconds after `SIGUSR1`; the API returned
a retryable 503 and rollback restored the previous route and service. The
collected evidence does not explain why Apache exited. See
[`2026-12-29-apache-capacity-clean-exit-3581144440.md`](../lab-results/2026-12-29-apache-capacity-clean-exit-3581144440.md).

The current-source six-host install [52441066837](https://github.com/cyberducttape/StePanel/actions/runs/52441066837),
N-1 upgrade/rollback [52441070458](https://github.com/cyberducttape/StePanel/actions/runs/52441070458),
ext4 quota [52441073723](https://github.com/cyberducttape/StePanel/actions/runs/52441073723),
XFS quota [52441076881](https://github.com/cyberducttape/StePanel/actions/runs/52441076881),
small Caddy KVM [52441093992](https://github.com/cyberducttape/StePanel/actions/runs/52441093992),
and 500-site Apache KVM [52441063874](https://github.com/cyberducttape/StePanel/actions/runs/52441063874)
were dispatched at `bc15ca75`, which contains the appctl fix but predates the
Apache restart-interval normalization fix. Those guest runs do not validate
the current PR product code and were cancelled; fresh runs must target the
current head. The prior small Apache KVM run
[52433892357](https://github.com/cyberducttape/StePanel/actions/runs/52433892357)
completed and reproduced the scheduled-task helper failure during install.
Its VM log showed that the candidate and installed helper matched, then the
real `task-pending-list` action still returned `invalid site`: the action
passed the initial site-argument exemption but continued into later
site-placement and site-unit initialization, which requires a site. This is
a confirmed product defect, not an image or quota failure. PR #200 now handles
the global task inventory before site-specific setup and adds an isolated
regression that executes the actual helper. The targeted contract and full
shell-contract suite passed locally on the updated branch. The six-host,
upgrade, quota, and capacity runs remain necessary; the earlier ext4/XFS
failures are not evidence of quota defects. In the reproduced disposable
guest, package installation had begun, panel services had not activated, and
the install journal reported that host-level rollback was incomplete; no
customer data existed in that fixture, so this run demonstrates partial host
state rather than customer-data loss.

The 500-site Caddy result on older product-equivalent source `3c0ec4c7`
remains 2,002 active routes in 7,021.6 seconds (0.29 routes/second), a
confirmed provisioning scalability concern. Apache's clean MainPID exit under
load also remains unexplained; see the [reload failure analysis](../lab-results/2026-12-28-capacity-large-apache-52313906070.md)
and [clean-exit report](../lab-results/2026-12-26-capacity-large-apache-52013737607.md).

**Bulk route provisioning follow-up (2026-12-29):** PR #201 adds per-route
preview/apply timing to the capacity report; no before/after batch result
exists yet. Current Caddy route files are durable inputs under
`/etc/caddy/stepanel.d`, and ordinary changes call `systemctl reload caddy`,
which sends the assembled configuration through Caddy's admin API. The admin
endpoint is already restricted to the root-only Unix socket
`/run/caddy/stepanel-admin.sock`. A direct incremental API mutation would need
to keep the persistent route files, Caddy's live JSON configuration, durable
per-route outcomes, ownership checks, and rollback in sync. That transaction
contract is not implemented, so changing to API patches would currently risk
runtime/disk drift. The safe next implementation is a bounded same-site route
batch with sorted site/route locks, one combined validation and activation,
and per-route durable commit or recovery. Cross-site batching remains out of
scope until the broker has equivalent multi-tenant fencing. Route batching and
an exact-source 500-site result remain open; the historical 0.29 routes/s
measurement is the only comparable baseline.

**Caddy mount-policy failure (2026-12-29):** The exact-source Rocky 9 large
capacity install on `2d8f44f1` failed the installed smoke when Caddy returned
HTTP 200 with the contents of a symlink inside the document root. The host
mount showed `nosymfollow`, but the running Caddy process has a private mount
namespace and the smoke had not verified that mount attribute there. The
2026-12-29 installed-host matrix then showed that newly created per-site bind
mounts were not consistently visible in Caddy's already-running namespace.
Route publication now checks the host mount against its authoritative site
home, attaches a missing view in Caddy's live namespace without restarting the
shared server, and verifies `nosymfollow` there before activating the route.
Because Caddy's `ProtectHome` policy hides `/home` from its namespace, the
root broker clones the already verified source mount, applies read-only and
`nosymfollow` attributes, then moves the detached mount into Caddy's live
namespace with the Linux mount API. It checks the mounted device/inode before
publication. Unexpected existing mounts and inspection errors fail closed.
Site cleanup detaches only a verified view. This requires kernel support for
`open_tree` and `mount_setattr`; unsupported hosts receive an actionable error
and do not publish the route. The source-level contract test passes;
installed-host matrix validation is still required before this is considered
fixed. The first exact-source run then exposed a Go-specific namespace issue:
`setns` returned `EINVAL` because Go runtime threads share `CLONE_FS` state.
The attachment thread now detaches its filesystem state before joining Caddy's
mount namespace and restores the broker namespace before it is reused. The
next run found that the broker's own `ProtectSystem` namespace also does not
see mount units created by PID 1; identity checks now use `/proc/1/root` for
the authoritative host mount and source. The shell regression deliberately
gives the broker-local view a different inode so it catches this mistake.
The recovery proof then exposed the matching teardown check still comparing a
PID 1 mount with the broker-local source path. Detach now checks source
identity through PID 1 as well, and the regression gives that local source a
different inode too.
The corrected exact-source six-host matrix is running; no host-level pass is
claimed yet.

**Apache reload follow-up (2026-12-29):** A deterministic PR #200 branch test
found that a clean exit on route probe 8 could occur just after the prior
seven-sample probe returned success. The follow-up now verifies the route and
unchanged systemd process through the effective `RestartUSec` interval plus
polling headroom, and refuses success if the managed clean-exit restart policy
is missing. The delayed-exit-at-probe-8 and rollback contracts pass locally.
This adds one 200 ms liveness observation under StePanel's current one-second
Apache restart policy. The follow-up also shares the lifecycle implementation
with manual Apache reload and requires installed-helper candidate identity
before scheduled-task inventory. PR #200's hosted checks and exact-source
Apache capacity run remain pending; this does not identify why Apache exits
during repeated graceful reloads. A later state review found that `deactivating`
alone cannot distinguish an operator-requested stop from an unexpected process
exit. The lifecycle helper now checks systemd's pending job type: a pending
`stop` job preserves the stopped state, while an unplanned deactivation is
eligible for recovery. Deterministic tests cover both branches and successful
recovery; installed-host validation of this final change is still pending.

The liveness guard initially treated `RestartUSec` as decimal microseconds.
`systemctl show` actually emits a systemd timespan such as `1s`, so that guard
would reject the installed restart policy on real hosts; the prior fixture's
numeric mock missed the compatibility defect. PR #200 now normalizes the
formatted value with `systemd-analyze timespan`, checks that it is finite and
within the configured bound, and fails closed if it cannot be parsed. The
regression covers `1s`, a composite `1s 250ms` value, and malformed input. The
Apache lifecycle suite passes locally with the formatted value; hosted CI and
installed-host confirmation are still pending.

A small Caddy capacity run on PR #200's earlier source (`723f5dcb`, not current
`main`) provisioned 25 sites and 100 domains, but 16 of 250 identity-checked
requests to the already-established site failed during provisioning. Source
tracing found that each new per-site bind mount forced `systemctl restart
caddy`, briefly removing the shared listener. The route helper now retains
per-site views under `/var/www/.stepanel-caddy-views/$site`; it binds each
site's home into the host view and attaches a missing view into Caddy's mount
namespace without restarting the listener. The capacity profile also checks
Caddy's MainPID throughout site and alias route provisioning. Exact-source KVM
capacity validation is still required before this closes the availability
gate.

Exact-source installed-host evidence on `1d068d2e` remains incomplete. The
six-host install [52379536054](https://github.com/cyberducttape/StePanel/actions/runs/52379536054)
had a confirmed Ubuntu/Caddy failure: broker interruption left a valid,
root-owned staged placement record at mode 0660; account recovery rejected
that safe intermediate mode. PR #194 merged after all required test, race,
UI, analysis, and CodeQL checks passed. The main push smoke
[52389424497](https://github.com/cyberducttape/StePanel/actions/runs/52389424497)
on `835454cc` failed in the Python deployment/restart overlap fixture because
it omitted the persisted site account argument; `stepanel-appctl` correctly
rejected the request. In six-host run
[52391069291](https://github.com/cyberducttape/StePanel/actions/runs/52391069291),
both Ubuntu jobs failed at the installed-host step; both AlmaLinux jobs and
both Rocky Linux jobs passed. The Ubuntu logs show the same test-harness
failure: the Python overlap smoke invoked `python-restart` without the
required `site_user`, and the helper correctly rejected it with
`site belongs to account ci-app-smoke, not`. PR #197 fixes that invocation
and adds a shell-contract assertion. The six-host rerun on the corrected
fixture branch is running in [52401843327](https://github.com/cyberducttape/StePanel/actions/runs/52401843327);
it was dispatched before #196 merged. A post-merge six-host rerun is still
required before the exact-main installation matrix is green.

The N-1 upgrade/rollback run [52379536328](https://github.com/cyberducttape/StePanel/actions/runs/52379536328)
finished with all eight cases failed. Their logs show post-upgrade reconciliation returning
`task pending inventory failed: exit status 1: invalid site`, holding
`/readyz` at 503 and triggering rollback. The current helper source exempts
`task-pending-list` from site-argument validation, so this points to an
unresolved helper/version handoff during upgrade; it is not yet root-caused.
Do not treat this as the same defect as PR #194. PR #195 adds automatic
runtime recovery for durable application activation journals. PR #196 adds a
site-less task-inventory preflight before activation, plus diagnostics for the
installed helper and running broker binary. Full N-1 run
[52400751916](https://github.com/cyberducttape/StePanel/actions/runs/52400751916)
on the exact PR #196 source is still running; its v0.7.0 QEMU filesystem
migration case failed, and the run has not exposed failure logs yet. The helper
handoff is not considered resolved until the complete matrix and diagnostics
are reviewed.

XFS quota [52379536366](https://github.com/cyberducttape/StePanel/actions/runs/52379536366)
and 500-site Caddy capacity [52379536138](https://github.com/cyberducttape/StePanel/actions/runs/52379536138)
remain in progress on `1d068d2e`. Apache capacity
[52379712460](https://github.com/cyberducttape/StePanel/actions/runs/52379712460)
failed during setup after 500 base sites: Apache's parent exited cleanly
after repeated graceful reloads, systemd restarted it, and the operation
restored the prior route. The failure cause is not established; see the
[run report](../lab-results/2026-12-28-capacity-large-apache-52379712460.md).
A post-PR-191 Apache capacity rerun on `835454cc`
[52398199363](https://github.com/cyberducttape/StePanel/actions/runs/52398199363)
is running; it predates PRs #195 and #196. None of these runs is production
certification.

Main branch protection now requires `test`, `Race tests (sharded)`, `ui-e2e`,
and `CodeQL`, with strict up-to-date checks enforced for administrators too.
Open auto-merge PRs are #192 (this gate snapshot), #197 (Python restart smoke
fixture correction), and #198 (task-inventory preflight dependency order),
targeting `0912dced`. PRs #193, #194, #195, and #196 are merged. Required
checks for #192, #197, and #198 are queued or running.
Production remains **NO-GO** pending the exact-source
installation, N-1, quota, capacity, external connectivity, and recovery gates.

The XFS workflow failure
[52061670121](https://github.com/cyberducttape/StePanel/actions/runs/52061670121)
was not a failed quota assertion. Its scheduled-task smoke failed because
`systemctl daemon-reload` reported that the message-bus recipient disconnected;
the guest journal shows systemd reexecution during `apt-daily-upgrade` shortly
beforehand. The filesystem had project quota enforcement enabled and substantial
free space. This is evidence of a transient systemd/D-Bus interruption, not an
XFS quota product defect. PR #190 adds durable task-publication recovery, but
its hosted checks and installation smoke remain pending.

The repository production gate and 200-site mixed-load evidence cited below
were run on earlier product-equivalent code, not `62cc9c85`; they do not replace
current-head hosted CI or installed-host release evidence. Full install, quota,
N-1, capacity, external connectivity, and exact-source release evidence remain
incomplete. Local results on a PR branch are reported with that PR and must not
be treated as merged-main validation.

The six-host install matrix
[52254259908](https://github.com/cyberducttape/StePanel/actions/runs/52254259908)
passed on product-equivalent source `3c0ec4c7`. Ext4 quota run
[52254605899](https://github.com/cyberducttape/StePanel/actions/runs/52254605899)
and XFS quota run
[52254609877](https://github.com/cyberducttape/StePanel/actions/runs/52254609877)
passed on older product-equivalent source `0e637cb6`; neither validates the
current PR head. The 500-site Caddy capacity run
[52254230204](https://github.com/cyberducttape/StePanel/actions/runs/52254230204)
completed on product-equivalent source `3c0ec4c7`. Its 600-second measured
workload had zero site-page errors (p95 121.9 ms baseline and 147.8 ms during
two concurrent backups), 3,485 confirmed MariaDB writes, and 9/9 PHP-FPM
idle-boundary probes passed. The intentional panel/worker restart caused 33
admin/customer probes to fail within the restart window; no failures were
recorded outside it. All 2,002 routes activated, but route provisioning took
7,021.637 seconds (0.29 routes/second), making bulk provisioning a measured
scalability problem. This is one older-source Caddy run, not repeat or exact-
head evidence and not Apache capacity evidence. The new Apache run
`52313906070` identified a separate false failure: systemd's transient
`reloading` state is treated as fatal during route verification. It did not
show an Apache process exit; the unit stayed active at the same MainPID with
zero restarts. PR #191 merged with the reload-state fix after hosted required
checks passed; its exact-head full scale rerun is now in progress. The earlier
clean exit during a graceful reload remains unexplained. Production remains
**NO-GO**. See the [run report](../lab-results/2026-12-28-capacity-large-3c0ec4c7.md).

**Previous hosted snapshot (2026-12-27 02:21 UTC):** `main` was
`26b3bc54` after PR #170 merged at 02:16 UTC. Its required test, analysis,
race, UI, and CodeQL checks passed. There is not yet exact-source release-gate
evidence for this commit. Production remains **NO-GO**.

The push-triggered installation smoke
[52043181621](https://github.com/cyberducttape/StePanel/actions/runs/52043181621)
covers Ubuntu 24.04/Caddy only. The full six-host installation matrix
[52044086936](https://github.com/cyberducttape/StePanel/actions/runs/52044086936)
is pending. The N-1 matrix
[52043584427](https://github.com/cyberducttape/StePanel/actions/runs/52043584427)
has started on `26b3bc54`. The N-1 matrix covers v0.6.0 and v0.7.0 container
and QEMU cases, including interrupted migration; no result is available yet.
The exact-current-main ext4 quota run
[52043181631](https://github.com/cyberducttape/StePanel/actions/runs/52043181631)
is pending. The older product-equivalent ext4 run
[52034673178](https://github.com/cyberducttape/StePanel/actions/runs/52034673178)
is still active on `78e0feb7`.

The small Apache capacity run
[52041169580](https://github.com/cyberducttape/StePanel/actions/runs/52041169580)
is active on the merged PR #170 code tree with a 180-second profile. It is not
500-site certification. The large Apache profile
[52043042606](https://github.com/cyberducttape/StePanel/actions/runs/52043042606)
is pending behind it, configured for 500 sites and 600 seconds. The large
capacity gate remains open until that run completes successfully. The cause
of the earlier `httpd.service` clean exit during reload is not established;
PR #170 adds guarded service recovery and real-host validation remains
necessary.

**Prior exact-source evidence snapshot (2026-12-27 01:48 UTC):** `main` was at
`4a345574`, which includes PR #168's stricter concurrent quota proof and
PR #169's Apache reload-test ShellCheck fix. Exact-source release evidence
for `4a345574` [52038946443](https://github.com/cyberducttape/StePanel/actions/runs/52038946443)
finished with NO-GO: 0 executable checks passed, 9 incomplete, 0 failed, and
6 without equivalent-source evidence.
CodeQL reports zero open alerts on the repository. Recent evidence still does
not close capacity, quota, repeat-recovery, trusted external HTTPS, or rollback
qualification gates. On the preceding code tree,
`bash scripts/production-gate.sh` passed locally with Go 1.26.12: `go vet`,
the full Go suite and all coverage floors, all root race shards, workflow
interruption and remaining-package race tests, repository recovery drills,
benchmarks, the 200-site mixed-load test, and the script/documentation
contracts. The mixed-load test recorded 180 requests over 200 sites with four
readers and 20 backup jobs; p95 was 29.2 ms and the maximum was 130.5 ms.
These are repository-level checks, not installed-host, production filesystem,
power-loss, or capacity certification.
Exact-source release evidence
[52037103085](https://github.com/cyberducttape/StePanel/actions/runs/52037103085)
was generated at 01:24 UTC on `78e0feb7`: decision **NO-GO**, with 0
executable checks passed, 8 incomplete, 1 failed, and 4 without equivalent
evidence. The failed check is CI integration 52034673131 (the ShellCheck
SC2034 finding recorded below). The replacement commit `4a345574` has a green
CodeQL run [52038621377](https://github.com/cyberducttape/StePanel/actions/runs/52038621377);
its CI integration [52038621384](https://github.com/cyberducttape/StePanel/actions/runs/52038621384)
is still running. Exact-source release evidence 52038946443 completed with the
NO-GO result recorded above.
The six-host installation matrix on product source `4079019e`, run
[51986042201](https://github.com/cyberducttape/StePanel/actions/runs/51986042201),
passed all Ubuntu 24.04, AlmaLinux 9, and Rocky 9 Apache/Caddy jobs. Its
account interruption and concurrent account-operation checks passed on all
six hosts. The exact-source ext4 quota run
[51980140516](https://github.com/cyberducttape/StePanel/actions/runs/51980140516)
and N-1 upgrade run
[51986012913](https://github.com/cyberducttape/StePanel/actions/runs/51986012913)
passed on `4079019e`; these are product-code-equivalent to `10d62e63` but not
exact-head runs. The ext4 artifact shows five simultaneous account ensures
succeeded, with lock waits up to 26.9 seconds.

PR #159's code tree passed required test, CodeQL, race, and UI checks before
merge. On the prior commit `c4b0bbda`, CodeQL passed in
[52000317885](https://github.com/cyberducttape/StePanel/actions/runs/52000317885)
with zero open code-scanning alerts, and documentation passed in
[52000317810](https://github.com/cyberducttape/StePanel/actions/runs/52000317810).
CI integration
[52000317840](https://github.com/cyberducttape/StePanel/actions/runs/52000317840)
failed one race-suite assertion in
`TestOperatorNotificationChannelsUseIndependentRetryDeadlines`. This was a
wall-clock boundary in the test and exposed second-precision retry-deadline
truncation; the run had no data-race report. PR #163 rounds retry deadlines up
and removes the wall-clock-sensitive channel assertion. Its targeted tests
passed 100 consecutive runs locally, and all operator-notification tests
passed locally. It merged as `d44e8706` after test, CodeQL, race, and UI checks
passed. The Ubuntu 24.04/Caddy
installed-host smoke
[51997104167](https://github.com/cyberducttape/StePanel/actions/runs/51997104167)
completed successfully on product source `10d62e63`: 22 SIGKILL interruptions
and two completed account operations recovered, simultaneous account ensures
passed, and the installed WordPress HTTPS/database recovery proof reported
6,107 ms RTO. This was one recovery iteration in a disposable container; it
does not provide project-quota, nftables, or `+BPF_FRAMEWORK` evidence. Exact
source release evidence [52000847022](https://github.com/cyberducttape/StePanel/actions/runs/52000847022)
still recorded NO-GO, with 18 of 22 P0 gates incomplete.

The XFS quota run
[51987730378](https://github.com/cyberducttape/StePanel/actions/runs/51987730378)
passed on `4079019e`. Its concurrent test observed XFS `ENOSPC` for one
writer and a completed write for the other, then verified the configured
project limit, host free space, and allocated blocks. The same run passed
randomized account interruption and concurrent account-operation checks; its
longest account-lock wait was 24.5 seconds. The Caddy 500-site KVM capacity
run [51986255349](https://github.com/cyberducttape/StePanel/actions/runs/51986255349)
passed on source `4079019e`. Its ten-minute measured interval served 68,491
site requests with zero failed requests across 500 sites and 2,000 domains;
page p95 was 101.2 ms at baseline and 141.3 ms during two concurrent 512 MiB
backups. The 60-second PHP-FPM idle-boundary probe passed 9/9 cycles and all
54 database-backed responses. 3,697 database-backed writes were confirmed,
with no errors outside the panel restart window. Under the deliberate restart,
readiness returned in 3.3 seconds; 16 admin and 12 customer probes failed
inside that restart window. Minimum reported available memory was 6,252 MiB;
`systemd-cgtop` sampled the PHP-FPM service at about 1.7 GiB with 617 children.
The report's summed per-process RSS is not unique memory use because shared
mappings are counted in multiple processes. Runtime sampling found all 504
expected pools with no saturated pool or listen queue. This is one Caddy run
on an older product source, not a repeat or exact-current-head certification.
The 100-site Apache KVM run
[52006258895](https://github.com/cyberducttape/StePanel/actions/runs/52006258895)
also passed on product-code-equivalent source `d1c99d92`. Across its ten-minute
HTTP profile, 100 sites and 400 domains served 2,885,776 requests with zero
site failures; p95 was 3.5 ms at baseline and 3.9 ms during two concurrent
512 MiB backups. It recorded 4,457 confirmed MariaDB writes with zero errors,
and the 60-second PHP-FPM idle-boundary probe passed 9/9 cycles and 54
responses. No FPM pool was sampled saturated; the PHP-FPM service cgroup
peaked at about 589 MiB with 335 children. Available memory stayed at or above
3,522 MiB. The profiler recorded up to 664 ms disk write await and queue depth
72.06 during the backup workload, with no site request failures. Restart
readiness returned in 5.6 seconds; 12 admin and 11 customer probes failed
inside that deliberate restart window. This HTTP Apache profile is not HTTPS
certification.
The first Apache
500-site harness run
[51990306029](https://github.com/cyberducttape/StePanel/actions/runs/51990306029)
failed its representative-site precheck because it used HTTPS on port 443
while the lab Apache configuration served HTTP on port 80. It stopped before
scale-out and provides no PHP capacity result. PR #159 corrects the probe
scheme; its small Apache KVM validation
[51994220532](https://github.com/cyberducttape/StePanel/actions/runs/51994220532)
failed before scale-out because Apache's valid chunked JSON response was not decoded by the profiler. PR #159 adds
chunked-transfer decoding and a regression test; local capacity-profile tests
passed 44/44. Its replacement small Apache run
[51999734115](https://github.com/cyberducttape/StePanel/actions/runs/51999734115)
passed on `e9c90d7e`. That small profile is a protocol precheck, not 500-site
capacity certification. PR #159 merged as `3a5e4cb1` after its test, UI,
CodeQL, and race checks passed.

PR #162 merged as `c4b0bbda`. The effective main ruleset requires `test`,
`Analyze Go`, `Race tests (sharded)`, and `ui-e2e`. Main CI on `c4b0bbda`
failed only `TestOperatorNotificationChannelsUseIndependentRetryDeadlines`:
the test compared a one-second retry to the live clock, and the persisted
second-precision deadline could become due between assertions. PR #163 rounds
retry deadlines up and checks webhook state before/after email delivery; its
targeted tests passed 100 local repetitions and 20 race-enabled repetitions.
PR #163 merged as `d44e8706` after all required checks passed. The XFS quota
gate passed. Caddy 500-site capacity has since passed one profile as described
above; repeat runs and Apache scale validation remain open.

PR #164 merged as `de5f7015` after test, UI, docs, CodeQL, Go analysis, and
race checks passed. It adds optional 100- and 250-site profile overrides while
preserving the existing 25/150/500 defaults. It also strengthens the
concurrent quota test to require enough initial filesystem free space for both
writers and reports failed free-space inspection explicitly. The focused
quota-report suite passes 12/12, and shell syntax, ShellCheck, and whitespace
checks pass. The 100-site Apache KVM run `52006258895` passed. The 250-site
Apache run
[52009590239](https://github.com/cyberducttape/StePanel/actions/runs/52009590239)
failed before measurement on `13fac8c6`. The repeat 500-site Caddy run
[52009968394](https://github.com/cyberducttape/StePanel/actions/runs/52009968394)
is active on `6076deb0`; and the 500-site Apache run
[52013737607](https://github.com/cyberducttape/StePanel/actions/runs/52013737607)
created all 500 sites but failed before workload measurement on documentation
branch `docs/dec26-capacity-runs` at `1484a5ff` (product code `de5f7015`). Its
host state shows `httpd.service` inactive after a clean MainPID exit, with
`NRestarts=0`; the old unit had no StePanel clean-exit restart policy. This
artifact predates PR #170, which added `Restart=on-success` and an installed-
host policy check. The collected journal starts too late to establish why the
master exited. The old graceful reload then reported success despite the
inactive service, and the next route failed with HTTP 503. PR #191 separately
removes the `ExecReload` fallback that could spawn an untracked daemon after
such an exit. Its current-source hosted capacity rerun remains pending.

PR [#170](https://github.com/cyberducttape/StePanel/pull/170) adds an
`httpd.service` clean-exit restart policy with installer transaction support,
and removes it only during an explicit Apache-to-Caddy migration. The
focused installer contract test passed locally. Its first small Apache KVM
run [52034171324](https://github.com/cyberducttape/StePanel/actions/runs/52034171324)
failed because the transient smoke probe exited successfully on every restart
and raced its intentional-stop assertion. A corrected probe exits cleanly
once and stays alive after restart. Its first rerun
[52035427107](https://github.com/cyberducttape/StePanel/actions/runs/52035427107)
confirmed that the service remained inactive after `systemctl stop`, but the
smoke incorrectly failed on a changed `NRestarts` counter. The test now checks
inactive state and zero main PID, not the counter. The latest small Apache run
[52036467112](https://github.com/cyberducttape/StePanel/actions/runs/52036467112)
completed installation successfully but failed before measurement because its
60-second duration could not reach the 62-second PHP-FPM idle-boundary probe.
PR #170 now validates the duration before guest setup and validates the
profile again before site provisioning. Its target tests pass locally. PR
#170 merged as `26b3bc54` after its required checks passed. The
180-second small Apache rerun
[52041169580](https://github.com/cyberducttape/StePanel/actions/runs/52041169580)
is active, while the 500-site Apache rerun
[52043042606](https://github.com/cyberducttape/StePanel/actions/runs/52043042606)
is pending behind it. Neither small run is capacity certification.
The exact-source 500-site Apache run
[52022757990](https://github.com/cyberducttape/StePanel/actions/runs/52022757990)
failed after provisioning 500 sites: the representative PHP/database check
passed, then a later route apply returned HTTP 503 after `httpd.service`
became inactive following a successful graceful reload. The cause of the
daemon exit is not established. The small-run probe is not 500-site evidence.

**Historical hosted-runs snapshot (2026-12-27 01:58 UTC):** `main` was at `4a345574`.
The previous-source six-host install matrix
[52016575481](https://github.com/cyberducttape/StePanel/actions/runs/52016575481)
passed all six hosts on `953d8a4`. The N-1 matrix
[52016546263](https://github.com/cyberducttape/StePanel/actions/runs/52016546263)
passed all eight v0.6.0/v0.7.0 container and QEMU cases, including interrupted
filesystem migration and guest-loss recovery. The recovery cohort
[52017571959](https://github.com/cyberducttape/StePanel/actions/runs/52017571959)
is active in its first repetition. The strict XFS quota run
[52027130030](https://github.com/cyberducttape/StePanel/actions/runs/52027130030)
passed on the PR #168 head `31e04283`; its quota, account, and workflow files
are identical to main `4a345574`. Both concurrent writers reported XFS
`ENOSPC`, quota and host-space verification passed, and concurrent account
operations passed with maximum lock wait 21.8 seconds. The strict ext4 run
[52027126918](https://github.com/cyberducttape/StePanel/actions/runs/52027126918)
remains active.
The default Ubuntu 24.04/Caddy installed-host smoke
[52013244524](https://github.com/cyberducttape/StePanel/actions/runs/52013244524)
passed account interruption and concurrency, application lifecycle, and one
recovery iteration. Its container did not provide project-quota, nftables, or
`+BPF_FRAMEWORK` evidence. The quota and repeated recovery runs remain in
progress and do not yet close their corresponding gates.

The Ubuntu 24.04/Caddy installed-host smoke
[52034673262](https://github.com/cyberducttape/StePanel/actions/runs/52034673262)
completed successfully on `78e0feb7`: 23 SIGKILL interruptions, simultaneous
account operations, application lifecycle, and WordPress HTTPS/database
recovery with 6,222 ms RTO. This was one recovery iteration in a disposable
container without project-quota or nftables evidence. The ext4 quota smoke
[52034673178](https://github.com/cyberducttape/StePanel/actions/runs/52034673178)
is still running on product-equivalent source `78e0feb7`; PR #169 changes
only regression-test and workflow files. Main CI integration
[52034673131](https://github.com/cyberducttape/StePanel/actions/runs/52034673131)
failed in ShellCheck on SC2034 for `apache_service` in the Apache reload
regression test. PR #169 exports the variable, adds the test to warning-level
ShellCheck, passed all required checks, and merged as `4a345574`. The new
main-source integration run 52038621384 is active.

**SP-001–SP-007 audit update (2026-12-27):** The concurrent quota test now
passes the filesystem type to each writer, distinguishes `EDQUOT` from XFS
project-quota `ENOSPC`, checks initial host free space, and validates the
configured project limit, remaining host free space, and actual allocated
blocks before accepting rejection. This does not accept arbitrary `ENOSPC`.
The focused quota-report suite passed 13/13 locally. The strict XFS quota run
[52027130030](https://github.com/cyberducttape/StePanel/actions/runs/52027130030)
completed successfully on `31e04283`. Its quota, account, and workflow files
are identical to `4a345574`; this is product-equivalent evidence, not an
exact-commit run. Both concurrent writers reported XFS `ENOSPC`, and account
concurrency checks passed with a maximum observed lock wait of 21.8 seconds.
The strict ext4 run [52027126918](https://github.com/cyberducttape/StePanel/actions/runs/52027126918)
is still active, so ext4 certification for the merged behavior remains open.

Concurrent account smoke invocations preserve output, exit status, elapsed
time, and lock-wait diagnostics; retry the helper's explicit recoverable
contention status up to three times. Earlier ext4/XFS host runs passed, with
maximum lock waits of 26.9 and 24.5 seconds against the 30-second helper
window. The helper now returns a distinct contention status and the broker
allows a two-minute account lifecycle deadline for bounded retries. The strict
XFS run above verifies the merged behavior on XFS. The strict ext4 run remains
active; the 30-second helper lock window and heavy-load behavior still warrant
monitoring.

The PHP-FPM `ondemand` idle-worker risk remains open. Existing 500-site Caddy
evidence is one successful ten-minute run on older product code; repeat Caddy
and exact-head Apache capacity evidence are still required. PR #170's small
Apache KVM precheck does not substitute for the 500-site run.
No release claim
should treat raising the idle timeout to 60 seconds as eliminating the race.
The file replacement API documents the remaining race against uncooperative
external writers after its final metadata check. OAuth authorization admission
has per-source/client fairness and a global concurrency bound. Ext4 and XFS
quota workflows have distinct concurrency groups. Main ruleset requirements
are recorded above in this document's prior audit reconciliation.

The merged quota/account hardening in PR #168 distinguishes XFS quota
`ENOSPC` from unrelated write errors and verifies the project limit, free
filesystem space, and allocated blocks before accepting the concurrent quota
result. Its focused quota report tests pass. Production remains **NO-GO**:
repeated recovery, 500-site capacity, external DNS/trusted
HTTPS/login, rollback qualification, and physical power-loss evidence remain
open.

**SP-001–SP-007 audit reconciliation (2026-12-26):**
- **SP-001, concurrent quota classification — resolved in PR #152.** XFS run
  `51987730378` passed. Its artifact records the expected XFS `ENOSPC` path,
  a successful competing write, and a passing project-quota/free-space/
  allocation verification. Ext4 run `51980140516` also passed.
- **SP-002, concurrent account provisioning — instrumentation and bounded
  contention retry are present.** Ext4 and XFS artifacts preserve per-call
  status, elapsed time, and lock wait. Both runs passed concurrent account
  operations; observed maximum lock waits were 26.9 seconds (ext4) and 24.5
  seconds (XFS) against the 30-second helper window. This is passing evidence,
  but the margin is narrow under heavier host load and should remain visible
  in future capacity runs.
- **SP-003, PHP-FPM scalability — partially validated, still open.** The
  500-site Caddy KVM run `51986255349` passed one ten-minute profile: 68,491
  site requests, zero failures, 9/9 idle-boundary cycles, and no saturated
  pools. Available memory stayed at or above 6,252 MiB; the PHP-FPM service
  cgroup peaked at about 1.7 GiB with 617 children. The summed per-process RSS
  metric overcounts shared mappings and is not unique memory use. This is one
  run on source `4079019e`, not repeated evidence or a current-head run. The
  100-site Apache profile `52006258895` passed with zero site errors; 250-site
  Apache `52009590239` and repeat 500-site Caddy `52009968394` are historical
  completed runs described above. Apache 500-site run `52013737607` created
  the sites but failed before workload measurement as described above. The
  newer route-phase Apache run `52313906070` failed at route 176 because the
  probe treated systemd's transient `reloading` state as an immediate service
  failure. Apache remained active and the prior route set was still present;
  this is a confirmed false-negative in route activation, not evidence of an
  Apache outage. PR #191 is merged with deterministic state-transition
  coverage. Its exact-head KVM capacity rerun is active; repeat evidence and a
  complete Apache scale workload are still required before closing this gate.
- **SP-004, conditional file replacement — mitigated and bounded.** PR #149
  added a final inode/metadata recheck; PR #154 injects an external write at
  that boundary and proves it is rejected. The API documentation explicitly
  records that an uncooperative writer can still race after the final check;
  this implementation does not claim filesystem compare-and-swap semantics.
- **SP-005, OAuth admission fairness — implemented in PR #155.** Authorization
  validates inexpensive parameters first, uses per-source and per-client/source
  budgets, and caps concurrent work at 32 with retryable responses and
  rejection metrics.
- **SP-006, quota workflow interference — resolved.** The workflow concurrency
  group includes the filesystem input, so ext4 and XFS runs do not replace
  one another while pending.
- **SP-007, required main CI — resolved in repository configuration.** The
  active main ruleset strictly requires `test`, `Analyze Go`,
  `Race tests (sharded)`, and `ui-e2e`; branch deletion and non-fast-forward
  updates are blocked.

**Later re-review supersedes parts of that reconciliation:** PR #168 fixes a
gap in the concurrent quota writer path that the PR #152 run did not exercise;
its fresh XFS host run passed and its ext4 host run remains active. The account
smoke already has per-call diagnostics and bounded retry for the helper's
explicit lock contention status, and the account broker deadline is now two
minutes. Those changes do not close capacity evidence: maximum lock waits of
24.5–26.9 seconds on older ext4/XFS runs still warrant monitoring under load.
The 500-site Apache clean-exit failure remains under investigation as
described above.

**XFS installed-host failure review (2026-12-27):** The XFS quota checks in
[run 52061670121](https://github.com/cyberducttape/StePanel/actions/runs/52061670121)
verified a 1 MiB project hard limit, rejected the aggregate write with the
expected XFS `ENOSPC`, and reported about 24 GiB of free filesystem space. The
full install smoke later failed in scheduled-task setup when
`systemctl daemon-reload` returned “Message recipient disconnected from
message bus without replying.” The run is not a successful full XFS smoke and
does not establish a quota defect. Its diagnostics did not preserve enough
PID 1, D-Bus, systemd-manager, kernel, or resource state to determine the
disconnect cause. A later full XFS smoke
[52254609877](https://github.com/cyberducttape/StePanel/actions/runs/52254609877)
passed on `0e637cb6`; its task smoke and `task-apply` publication path match
the failed run, while the `stepanel-appctl` source difference is limited to
pending-disable inventory and filtering. This is evidence that the disconnect
did not reproduce and was not a deterministic XFS failure, but it does not
identify the original cause or certify the release-candidate source. The
[reviewed failure report](../lab-results/2026-12-27-xfs-task-dbus-disconnect-52061670121.md)
records these limits. PR #190 adds manager diagnostics for a future
occurrence; exact-source full XFS evidence remains required.

**Hosted evidence reconciliation (2026-12-25; supersedes the queued and
pending wording in the entries below):** The runs that the 2026-12-21
entries list as queued or pending have finished:

- **Six-host install matrix**
  [50859704600](https://github.com/cyberducttape/StePanel/actions/runs/50859704600)
  on `ad49012d`: passed on all six Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9
  Apache/Caddy hosts.
- **20-repeat six-host recovery cohort**
  [50859762910](https://github.com/cyberducttape/StePanel/actions/runs/50859762910)
  on `ad49012d`: passed every host job in all 20 repetitions (120 of 120). It is
  the first complete cohort. Product code has changed since `ad49012d`
  (account store extraction, read-only token bound, Claude/MCP agent access),
  so the cohort must be repeated on the release candidate before the repeated
  recovery gate closes.
- **500-site KVM capacity**
  [50861688523](https://github.com/cyberducttape/StePanel/actions/runs/50861688523)
  on `19ccf990` (product code identical to `ad49012d`): failed on 3 of 58,276
  site requests. Each was a 15-second first-byte timeout on a single pool.
  Everything else passed: database writes, heavy and scheduled backups,
  tenant isolation, restart under load, and lock errors. The failures match
  the documented PHP-FPM `ondemand` idle-worker race (see the
  [reviewed report](../lab-results/2026-12-21-capacity-large-failed-19ccf990.md)
  and [PERFORMANCE.md](../PERFORMANCE.md#php-fpm-idle-workers-known-limitation)).
  New managed pools use a 60-second idle timeout, and the installer atomically
  migrates existing trusted StePanel pools before package scripts can restart
  PHP-FPM. This reduces worker teardown frequency while retaining `ondemand`
  memory reclamation. Exact-source 500-site capacity evidence must verify
  that the race is no longer observed and memory stays inside the tested host
  envelope; this gate remains open until that result is recorded.
- **Cancelled when newer commits superseded their source:** CI, CodeQL, the
  quota run, Edge binaries, and release evidence on `7f8ea47f`; the XFS quota
  run [50859828826](https://github.com/cyberducttape/StePanel/actions/runs/50859828826);
  and the installation smoke on `6d4e2994`. None of them is evidence.
- **Current `main`:** at `3289580b` the default-host installation smoke and
  the quota-enabled ext4 install smoke passed
  ([51667177131](https://github.com/cyberducttape/StePanel/actions/runs/51667177131),
  [51667177181](https://github.com/cyberducttape/StePanel/actions/runs/51667177181)),
  and CI, CodeQL, and release evidence passed on `bd1d060e`.

XFS quota certification, repeated recovery on the release candidate,
capacity, trusted public DNS/HTTPS and external login, and physical power
loss remain open. Production is **NO-GO**.

**Exact-source repository gate (2026-12-21 20:22 UTC, source `7f8ea47f`):**
`bash scripts/production-gate.sh` passed locally with Go 1.26.12. This covered
`go vet`, the full coverage-enabled Go suite (62.9% overall and every
configured package floor), all four root race shards, workflow-interruption
and remaining package race tests, synthetic recovery drills, control-plane
benchmarks, 200-site mixed load, documentation/workflow/quota/action-pin
contracts, asset validation, and shell syntax checks. The mixed-load test
recorded 19.1 ms average, 67.5 ms p95, and 119.2 ms maximum latency. The
recovery drills passed all four repository-level scenarios. These are local
repository tests, not installed-host, power-loss, external-connectivity, or
capacity certification.

Exact-source hosted CI integration [50886892394](https://github.com/cyberducttape/StePanel/actions/runs/50886892394)
and CodeQL [50886892495](https://github.com/cyberducttape/StePanel/actions/runs/50886892495)
remain queued; the ext4 quota run
[50886892601](https://github.com/cyberducttape/StePanel/actions/runs/50886892601),
Edge binaries [50886905053](https://github.com/cyberducttape/StePanel/actions/runs/50886905053),
and release evidence
[50886904949](https://github.com/cyberducttape/StePanel/actions/runs/50886904949)
remain pending. The separate capacity diagnostic run
[50861688523](https://github.com/cyberducttape/StePanel/actions/runs/50861688523)
is still in progress on older source `19ccf990`; it is not evidence for
`7f8ea47f`. The N-1 matrix on code-equivalent source `a0c86c74` passed all
eight upgrade scenarios, as confirmed by exact-source release evidence.
Installed-host matrices, quota-platform certification, repeated recovery,
trusted public DNS/HTTPS and external login, and production capacity
certification remain open; production is **NO-GO**.

At 19:26 UTC, the N-1 workflow
[50853406828](https://github.com/cyberducttape/StePanel/actions/runs/50853406828)
completed successfully on code-equivalent source `a0c86c74`: all eight v0.6.0
and v0.7.0 container/QEMU upgrade scenarios passed, including interrupted
verification, filesystem-migration guest loss, rollback, and second upgrade.
Current-source hosted CI integration, installation smoke, CodeQL, and
documentation workflows were queued. Three of the six-host installation jobs
are active and three are queued; the capacity and quota-enabled ext4 runs are
active, and the 20-repeat recovery cohort is queued. Installed-host recovery
repetition, quota platform certification, external DNS/trusted HTTPS/login,
and capacity certification remain open; production remains **NO-GO**.

**Current-source Rocky KVM install follow-up (2026-12-21 17:03 UTC, source
`4f9c6f60`):** A focused Rocky Linux 9 KVM run completed boot and install
smoke successfully. The guest booted with user and project quotas enabled; the
install phase completed 24 smoke/matrix checks in 1,665 seconds. This included
account lifecycle recovery after all deterministic phases, 19 randomized
SIGKILL interruptions, simultaneous account operations, fail-closed inventory
checks, mount creation while deletion waited, root-broker interruption, and
customer-site/quota checks. The account lifecycle smoke passed. The Python
3.12/3.13 runtime-change subtest was skipped because those interpreters are
not installed on this Rocky image. This is one KVM install host, not the
complete six-host installation matrix or N-1 upgrade matrix.

**Current-source repository and hosted verification (2026-12-21 17:37 UTC,
source `ad49012d`):** The repository production gate passed locally on this
checkout: `go vet`, the full Go suite, 62.9% overall coverage and every
configured package floor, all four root race shards, workflow interruption
and package race tests, synthetic recovery drills, control-plane benchmarks,
200-site mixed load, and the documentation, workflow, quota, action-pin, and
asset contracts. The 200-site probe averaged 23.4 ms, had 124.0 ms p95 and a
185.7 ms maximum. The product code is unchanged from `4f9c6f60`; the two
subsequent commits only updated this gate record.

Exact-source CI integration
[50845154295](https://github.com/cyberducttape/StePanel/actions/runs/50845154295),
CodeQL
[50845154347](https://github.com/cyberducttape/StePanel/actions/runs/50845154347),
and release evidence
[50845167448](https://github.com/cyberducttape/StePanel/actions/runs/50845167448)
passed on `4f9c6f60`. The push-triggered installation smoke
[50845154396](https://github.com/cyberducttape/StePanel/actions/runs/50845154396)
has only its default Ubuntu/Caddy host queued. A full six-host install matrix
was dispatched on `ad49012d` as
[50859704600](https://github.com/cyberducttape/StePanel/actions/runs/50859704600)
and remains queued. The fresh N-1 matrix
[50853406828](https://github.com/cyberducttape/StePanel/actions/runs/50853406828)
is in progress on `a0c86c74`, whose only changes from `4f9c6f60` are
documentation updates. A 20-repeat six-host recovery cohort was dispatched on
`ad49012d` as
[50859762910](https://github.com/cyberducttape/StePanel/actions/runs/50859762910)
and remains queued.

Quota evidence remains open. The ext4 dispatch
[50859822786](https://github.com/cyberducttape/StePanel/actions/runs/50859822786)
was cancelled when the xfs run was dispatched into the same non-cancelling
concurrency group; the XFS run
[50859828826](https://github.com/cyberducttape/StePanel/actions/runs/50859828826)
is pending. The ext4 run must be resubmitted after the XFS run finishes. Local
repository checks and one Rocky KVM install do not close external
connectivity, trusted HTTPS/login, repeated recovery, quota-platform, or
500-site capacity gates. Production remains **NO-GO**.

**Hosted gate queue update (2026-12-21 17:54 UTC; supersedes the earlier
queued/in-progress wording above):** `main` is at `6d4e2994`, which adds
deterministic recovery cases for a replacement same-name group and a
replacement residual home. The changed smoke script passes `bash -n` and
`git diff --check`; its destructive installed-host cases have not run yet.
Exact-commit CI integration
[50862371262](https://github.com/cyberducttape/StePanel/actions/runs/50862371262),
installation smoke
[50862371017](https://github.com/cyberducttape/StePanel/actions/runs/50862371017),
and CodeQL
[50862370817](https://github.com/cyberducttape/StePanel/actions/runs/50862370817)
are queued. The quota-enabled ext4 run
[50845154428](https://github.com/cyberducttape/StePanel/actions/runs/50845154428)
is in its guest boot/install step; it has not completed. The XFS run
[50859828826](https://github.com/cyberducttape/StePanel/actions/runs/50859828826)
is pending. The eight-case N-1 matrix
[50853406828](https://github.com/cyberducttape/StePanel/actions/runs/50853406828),
six-host install matrix
[50859704600](https://github.com/cyberducttape/StePanel/actions/runs/50859704600),
20-repeat recovery cohort
[50859762910](https://github.com/cyberducttape/StePanel/actions/runs/50859762910),
and capacity diagnostic rerun
[50861688523](https://github.com/cyberducttape/StePanel/actions/runs/50861688523)
remain queued. None of these pending runs is evidence of a pass. External
connectivity and production recovery/capacity certification remain open;
production is **NO-GO**.

**Rocky KVM account-recovery run (2026-12-21 18:27 UTC):** The local Rocky 9
KVM install phase passed 24 smoke/matrix checks in 1,635 seconds. The account
interruption smoke passed all deterministic lifecycle phases, 20 confirmed
random SIGKILL interruptions, NSS/site inventory failures, mount and placement
races, foreign-account protections, and the newly added replacement-group and
replacement-home cases. The full recovery matrix was disabled for this
focused run; Python 3.12/3.13 runtime migration was unavailable, and this one
host does not close repeated recovery or platform coverage. See the
[run report](../lab-results/2026-12-21-rocky-account-replacement-6d4e2994.md).
Reviewing the run also found that the local KVM harness copied two untracked
host directories into its guest source archive. The packager now archives
committed files plus tracked edits only; its regression test passed locally.
The host run predates that harness fix and is recorded with this limitation.
The change does not close the queued hosted matrices or production **NO-GO**.

**Large-capacity diagnostic follow-up (2026-12-21 17:44 UTC):** Inspection of
the raw artifact from the failed 500-site run
[50779296358](https://github.com/cyberducttape/StePanel/actions/runs/50779296358)
(`52ddb7cf`) confirms the cause is still undetermined. Two slow successful
PHP requests (11.7 s at t=127.7 and 13.3 s at t=357.9) occurred with sampled
CPU around 39% and disk write-await below 1 ms. The readiness failure at
t=202 coincided with a separate disk write-await sample of 546 ms and queue
depth 21.1. All 504 FPM pools were sampled in 39 scrapes with no reported
saturation, but the oldest per-site FPM observation was 79 seconds old, so a
short-lived queue event was not excluded. These measurements are correlations,
not a root-cause finding.

The capacity profiler now attaches the nearest site-specific FPM status and
both FPM-sample and metrics-scrape ages to each failed request and each slow
successful request (at least one second). Its focused Python test suite passes
all 39 tests when run directly or through unittest discovery. This improves
the next run's diagnostic evidence; it does not close
the capacity gate. The previous run's markdown summary artifact was empty, so
the KVM harness now falls back to its captured capacity log when the guest has
not written a separate Markdown report. A new large KVM run using the
updated diagnostics was dispatched on `19ccf990` as
[50861688523](https://github.com/cyberducttape/StePanel/actions/runs/50861688523)
and is queued.

**Prior hosted-run snapshot (2026-12-21 15:55 UTC, source `295e09d4`):** The
application change at that snapshot fixed the observed Python application rollback race where
systemd can unload a disabled unit between the `LoadState` query and
`reset-failed`. A regression test covers that transition and confirms that a
reset failure is still fatal when the unit remains loaded. The focused test
passed locally; ShellCheck 0.11.0 and `bash -n` passed using the cached
containerized ShellCheck tool.

Exact-source CI integration
[50839495663](https://github.com/cyberducttape/StePanel/actions/runs/50839495663),
CodeQL
[50839495591](https://github.com/cyberducttape/StePanel/actions/runs/50839495591),
and the previous CI integration run
[50838354401](https://github.com/cyberducttape/StePanel/actions/runs/50838354401)
are queued for commits containing `295e09d4` and its test follow-up. The
installation smoke
[50838354293](https://github.com/cyberducttape/StePanel/actions/runs/50838354293),
was dispatched on `295e09d4`. The previous successful CI integration run
[50781276119](https://github.com/cyberducttape/StePanel/actions/runs/50781276119)
completed successfully on `a2ca6087`, including Go tests, UI E2E, and sharded
race tests; it does not validate the current rollback fix.

The N-1 upgrade matrix
[50777828391](https://github.com/cyberducttape/StePanel/actions/runs/50777828391)
completed all eight v0.6.0/v0.7.0 container and QEMU scenarios successfully on
`02e9c266`, including interrupted upgrades and guest-loss filesystem migration
recovery. This is strong upgrade evidence, but predates the current source and
does not replace final current-source installation verification. The 20-repeat
six-host recovery cohort
[50777012043](https://github.com/cyberducttape/StePanel/actions/runs/50777012043)
has completed iteration 1/20 across all six Ubuntu/AlmaLinux/Rocky × Apache/Caddy
hosts successfully; iteration 2 is in progress.

Quota evidence is not green. The ext4 smoke
[50777911807](https://github.com/cyberducttape/StePanel/actions/runs/50777911807)
confirmed project-quota enforcement with `EDQUOT`, then failed in the Python
occupied-port rollback smoke. A rerun on `51eef65b`
[50798481549](https://github.com/cyberducttape/StePanel/actions/runs/50798481549)
reproduced the same systemd unload race. The XFS run
[50777917372](https://github.com/cyberducttape/StePanel/actions/runs/50777917372)
failed because the write returned `ENOSPC` before the expected `EDQUOT`; that
fixture must be corrected and the quota behavior reverified. Fresh ext4
[50838377693](https://github.com/cyberducttape/StePanel/actions/runs/50838377693)
and XFS
[50838384044](https://github.com/cyberducttape/StePanel/actions/runs/50838384044)
runs are queued against `295e09d4`.

The latest 500-site KVM capacity run
[50779296358](https://github.com/cyberducttape/StePanel/actions/runs/50779296358)
failed. It completed the 600-second workload, served 66,004 PHP requests and
3,592 confirmed MariaDB writes, and had zero PHP HTTP errors or FPM pool
saturation. It still recorded successful PHP requests taking up to 13.3
seconds, disk write-await up to 1,389 ms, queue depth up to 156, and a
`/readyz` deadline breach during heavy backup I/O. The controlled panel restart
caused a 4-second interruption, but the out-of-window readiness failure and
severe I/O tail latencies keep the capacity gate open. Instrumentation has
narrowed the evidence; it has not established or resolved the root cause.

CI integration
[50770559823](https://github.com/cyberducttape/StePanel/actions/runs/50770559823)
passed all jobs, including race shards, on `9565e4a7` product-equivalent
source. The focused Ubuntu/Apache migration run
[50770579460](https://github.com/cyberducttape/StePanel/actions/runs/50770579460)
and Caddy run
[50770559639](https://github.com/cyberducttape/StePanel/actions/runs/50770559639)
also passed with the same product code. Public DNS, trusted external
HTTPS/login, repeated recovery reliability, quota evidence, and measured
capacity remain open; production is **NO-GO**.

**Latest repository and hosted evidence (2026-12-20):** On source
`3c2e66c5`, the local repository production gate passed with Go 1.26.12: the
complete Go suite, coverage floors, all four root race shards, workflow
interruption tests, remaining package race tests, recovery drills, control-
plane benchmarks, 200-site mixed load, documentation checks, and installer
contracts passed. The Caddy legacy-permissions contract passed after installing
its `acl` test dependency in a disposable container. Exact-source hosted runs
also passed: CI integration [50593827379](https://github.com/cyberducttape/StePanel/actions/runs/50593827379)
(3/3 jobs), installation smoke [50593827475](https://github.com/cyberducttape/StePanel/actions/runs/50593827475)
(2/2 jobs), CodeQL [50593827408](https://github.com/cyberducttape/StePanel/actions/runs/50593827408),
Edge binaries [50595818361](https://github.com/cyberducttape/StePanel/actions/runs/50595818361),
and exact-source release evidence [50597640517](https://github.com/cyberducttape/StePanel/actions/runs/50597640517).
The release-evidence report still identifies six checks without equivalent-
content runs, so it does not certify production readiness.

The complete repository gate was rerun on current source `b344bddf` after the
capacity evidence and SELinux test additions. It passed `go vet`, the complete
coverage-enabled suite, all package coverage floors, four root race shards,
workflow interruption and recovery drills, benchmarks, 200-site mixed load,
documentation, quota contracts, and shell checks. The unprivileged container
run and its limits are recorded in the [exact-source report](../lab-results/2026-12-20-repository-production-gate-b344bddf.md).
Exact-source CI and the Ubuntu 24.04/Caddy/MariaDB installed-host smoke also
passed on `ff346cb0`, which has the same product code as `b344bddf`; the
installed-host run was [50632046996](https://github.com/cyberducttape/StePanel/actions/runs/50632046996)
and CI was [50632047093](https://github.com/cyberducttape/StePanel/actions/runs/50632047093).
The large 500-site KVM rerun [50631786447](https://github.com/cyberducttape/StePanel/actions/runs/50631786447)
completed on `0cd9251f`: 70,093 website requests and 3,708 database-backed PHP
writes completed with no errors outside the planned panel restart window.
Two concurrent 512 MiB backups completed and readiness returned in 3.3 seconds
after restart. Its 24-check installed-host phase ran with SELinux enforcing and
covered SFTP upload, cPanel/cpmove import, backup/restore, WordPress recovery,
and Git deployment label checks. See the [reviewed report](../lab-results/2026-12-20-capacity-large-0cd9251f.md).
This closes the previous timeout as a reproducible current-code failure for
this workload; it does not certify interruption-free restarts, repeatability,
other host shapes, or a production capacity envelope. Production remains
**NO-GO**.

**Current-source status (2026-12-20 21:29 UTC, product source `c92f0a90`):**
The earlier Ubuntu 24.04/Caddy installed-host run
[50664963374](https://github.com/cyberducttape/StePanel/actions/runs/50664963374)
found that a failed Python candidate start left the restored, previously
disabled unit in systemd's failed state. Product commit `344b20eb` clears that
transient state when rollback restores an inactive generation; `c92f0a90`
limits that operation to cases where the previous unit file existed. The
current-source Ubuntu 24.04/Caddy installed-host smoke
[50671298395](https://github.com/cyberducttape/StePanel/actions/runs/50671298395)
passed in 32m59s. Its uploaded log explicitly confirms an occupied-port
replacement failed with diagnostics and preserved the previous working Python
release; the app lifecycle smoke and one-iteration recovery matrix also passed.
It completed the installed WordPress HTTPS/database recovery proof in 4,827
ms. This is one host result, not repeated or multi-host certification.
Exact-source CI
[50671298381](https://github.com/cyberducttape/StePanel/actions/runs/50671298381)
passed all three jobs, including sharded race tests. CodeQL
[50671485552](https://github.com/cyberducttape/StePanel/actions/runs/50671485552)
passed on `e5f841f6`, which has identical product code to `c92f0a90`. The
six-host install matrix
[50671350644](https://github.com/cyberducttape/StePanel/actions/runs/50671350644),
N-1 upgrade matrix
[50671352730](https://github.com/cyberducttape/StePanel/actions/runs/50671352730),
ext4 quota install
[50671353573](https://github.com/cyberducttape/StePanel/actions/runs/50671353573),
500-site capacity profile
[50671355472](https://github.com/cyberducttape/StePanel/actions/runs/50671355472),
and 20-repeat recovery cohort
[50671357695](https://github.com/cyberducttape/StePanel/actions/runs/50671357695)
were triggered on `c92f0a90`.
The exact-source six-host install matrix
[50671350644](https://github.com/cyberducttape/StePanel/actions/runs/50671350644)
passed all six Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 Apache/Caddy
combinations. Each host completed one installation and recovery iteration;
this is not repeated recovery certification. Quota installation is still
running, and the 20-repeat recovery cohort is active across six host shards.
The exact-source N-1 matrix
[50671352730](https://github.com/cyberducttape/StePanel/actions/runs/50671352730)
has now passed all eight scenarios. Both v0.6.0 and v0.7.0 container upgrades
passed with and without interruption, and both QEMU filesystem-migration
guest-loss cases and both no-interruption QEMU upgrades passed. This closes
the upgrade matrix for this source and test environment; it does not establish
rollback against every customer workload or platform.

The repository production gate passed on the exact current checkout
`3a952c5e`, with Go 1.26.12 on Fedora 45. It passed `go vet`, the complete
coverage-enabled suite and every configured package floor, all four root race
shards, workflow-interruption and package race tests, synthetic recovery
drills, benchmarks, 200-site mixed load, documentation checks, and installer,
quota, release-workflow, action-pin, and asset contracts. Overall Go coverage
was 62.9%. The 200-site mixed-load probe completed 180 requests across four
readers and 20 backup jobs; average latency was 20.6 ms and p95 was 116.7 ms.
See the [exact-source report](../lab-results/2026-12-20-repository-production-gate-3a952c5e.md).
These repository and synthetic load checks do not replace installed-host
recovery repetition, external connectivity, physical power-loss, or the
500-site capacity run.

The supported fresh-install release channel remains an explicit adoption
gate. `scripts/get-stepanel.sh` rejects `--stable` until a release passes the
production gates. The public release inventory currently lists v0.7.0 as
Operator Beta, v0.8 as a prerelease with no assets, and `edge-builds` as a
prerelease; this does not provide a production-certified stable fresh-install
channel. No release was published while the installation, capacity, repeated
recovery, and external-connectivity gates remain open. See the [release
inventory](https://github.com/cyberducttape/StePanel/releases) and the
[bootstrap channel check](../../scripts/get-stepanel.sh).

**Python rollback follow-up (2026-12-20 21:46 UTC, source `80beeae2`):** The
quota-enabled install run above exposed an additional rollback failure: a
failed Python candidate on an occupied port could leave `reset-failed` trying
to clear a previously disabled unit that systemd had unloaded. The helper now
checks `LoadState` and skips that operation for `not-found`; its focused local
regression passes. Exact-source CI and installed-host smoke are running for
`80beeae2`, and CodeQL passed. The installed-host failure-path check is still
pending; see the [reviewed report](../lab-results/2026-12-20-python-app-rollback-80beeae2.md).

The focused installed-host smoke
[50683307026](https://github.com/cyberducttape/StePanel/actions/runs/50683307026)
has now passed on `80beeae2`. Its systemd-container artifact confirms the
occupied-port failure preserved and served the previous Python release; the
full app lifecycle smoke, including disabled-unit rollback, concurrent
deployments, and restart checks, passed. It does not exercise host-kernel
nftables or establish KVM compatibility. The current-main six-host matrix is
still running. Production remains **NO-GO** pending the current-source
matrices and the remaining external and repeated-recovery gates.

**Current-main verification follow-up (2026-12-20 22:12 UTC, source
`4da96b58`):** Exact-source CI
[50685395273](https://github.com/cyberducttape/StePanel/actions/runs/50685395273),
CodeQL
[50685395268](https://github.com/cyberducttape/StePanel/actions/runs/50685395268),
and release evidence
[50685425221](https://github.com/cyberducttape/StePanel/actions/runs/50685425221)
passed. The six-host install matrix
[50686428604](https://github.com/cyberducttape/StePanel/actions/runs/50686428604)
passed all six Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 combinations. The
N-1 matrix
[50686448467](https://github.com/cyberducttape/StePanel/actions/runs/50686448467)
also completed all eight v0.6.0/v0.7.0 container and QEMU scenarios,
including both QEMU filesystem-migration guest-loss cases. A 500-site
capacity rerun
[50686732183](https://github.com/cyberducttape/StePanel/actions/runs/50686732183)
remains active. The focused systemd-container app rollback assertion has
passed on `80beeae2`; current-source multi-host verification remains open.
Production remains **NO-GO**; see the
[rollback follow-up report](../lab-results/2026-12-20-python-app-rollback-80beeae2.md).

**Installer credential and migration verification (2026-12-21 00:07 UTC,
source `1c810072`):** The installed-host migration test exposed a mismatch:
the installer wrote its database password file as root:`stepanel` mode 0640,
then rejected that same mode on a subsequent preflight. The validator now
accepts only root:root mode 0600 or root:`stepanel` mode 0640 and rejects
group-writable or foreign-group files. The regression smoke is designed to
check both accepted and rejected modes, exercise an authorized
Apache-to-Caddy transition, and inject a failed reverse migration to check
that rollback restores the Caddy service, environment, and customer route.
Exact-source CI
[50696873052](https://github.com/cyberducttape/StePanel/actions/runs/50696873052)
and CodeQL
[50696873094](https://github.com/cyberducttape/StePanel/actions/runs/50696873094)
passed. The single-host install smoke
[50696873061](https://github.com/cyberducttape/StePanel/actions/runs/50696873061)
is running; the six-host matrix
[50697395647](https://github.com/cyberducttape/StePanel/actions/runs/50697395647)
is pending, and the current-source N-1 matrix
[50697385083](https://github.com/cyberducttape/StePanel/actions/runs/50697385083)
is active. The current source has not yet passed those installed-host gates.
The older-source capacity run and repeated recovery cohort remain open.
Production remains **NO-GO**.

**Stale-run replacement (2026-12-20 22:28 UTC):** The capacity run
[50671355472](https://github.com/cyberducttape/StePanel/actions/runs/50671355472)
and the 20-repeat recovery cohort
[50671357695](https://github.com/cyberducttape/StePanel/actions/runs/50671357695)
on `c92f0a90` were cancelled because that source predates the Python rollback
fix and its quota-enabled installation smoke reproduced the disabled-unit
rollback failure. Neither cancelled run counts as capacity or repeated-
recovery evidence. The 500-site run
[50686732183](https://github.com/cyberducttape/StePanel/actions/runs/50686732183)
is now active on `4da96b58`; the 20-repeat recovery cohort
[50688578280](https://github.com/cyberducttape/StePanel/actions/runs/50688578280)
is queued on `340a653b`, which has the same product code as `4da96b58`. The
six-host install matrix and N-1 matrix on `4da96b58` are now complete as
recorded above. The capacity and repeated-recovery runs must complete
successfully before their respective gates can close.

The previous KVM capacity run
[50645778341](https://github.com/cyberducttape/StePanel/actions/runs/50645778341)
failed on older source `57a038e0`: two PHP requests timed out at the 15-second
read limit outside the planned restart window. Its artifact recorded a
1,742.68 ms peak `vda` write latency and queue depth 129.45, but does not
establish that storage caused those timeouts. See the [reviewed report](../lab-results/2026-12-20-capacity-large-failed-57a038e0.md).
The exact-source 500-site capacity run
[50671355472](https://github.com/cyberducttape/StePanel/actions/runs/50671355472)
was later cancelled after the occupied-port rollback failure was reproduced
on that source; the current-source rerun is tracked above.

**Six-host current-source install result (2026-12-20 22:43 UTC; product
source `4da96b58`):** The exact-source installation matrix
[50686428604](https://github.com/cyberducttape/StePanel/actions/runs/50686428604)
passed all six Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 combinations with
Apache and Caddy plus MariaDB. Each host completed the installed-host recovery
smoke, broker and readiness checks, and one recovery-matrix iteration. The
installed WordPress recovery proof passed with observed RTOs from 3.766 to
9.356 seconds. Both Ubuntu runs also confirmed that an occupied Python port
fails with diagnostics while preserving the previous working release. The
artifact logs are available from the workflow run. This is one iteration per
combination on disposable systemd containers; it does not establish repeated
recovery reliability, KVM or physical-host behavior, quota enforcement, or
public DNS and trusted HTTPS. The N-1 upgrade run
[50686448467](https://github.com/cyberducttape/StePanel/actions/runs/50686448467),
20-repeat cohort
[50688578280](https://github.com/cyberducttape/StePanel/actions/runs/50688578280),
and 500-site KVM profile
[50686732183](https://github.com/cyberducttape/StePanel/actions/runs/50686732183)
remain open. Production remains **NO-GO**.

The preceding six-host run
[50654720053](https://github.com/cyberducttape/StePanel/actions/runs/50654720053)
completed with four of six combinations passing; both Ubuntu 24.04 shards
failed the Python occupied-port disabled-unit rollback assertion. The failure
artifacts show the listener collision and assertion output. The N-1 upgrade
matrix [50654384930](https://github.com/cyberducttape/StePanel/actions/runs/50654384930)
passed all eight v0.6.0/v0.7.0 container and QEMU scenarios, including
interrupted filesystem migration and guest-loss recovery; it predates the
subsequent source changes and does not count as exact-source evidence.
Production remains **NO-GO** until the current-source installed-host, upgrade,
quota, and capacity evidence is complete and reviewed, and the remaining
external and repeated-certification gates are closed.

**Account quota retirement and current-source checks (2026-12-20, 16:02 UTC, source
`2797779a`):** Account deletion now keeps its original UID and home-filesystem
identity snapshot through recovery and clears the deleted UID's user quota
before it removes the durable deletion journal. A quota-enabled installed-host
smoke creates a disposable account, verifies its 64 MiB/1,000-inode quota,
deletes it, and requires the identity, home, and lifecycle journal to be gone.
Exact-source CI [50640173541](https://github.com/cyberducttape/StePanel/actions/runs/50640173541),
CodeQL [50640173560](https://github.com/cyberducttape/StePanel/actions/runs/50640173560),
and release evidence [50640684015](https://github.com/cyberducttape/StePanel/actions/runs/50640684015)
passed. The real ext4 quota run
[50640173499](https://github.com/cyberducttape/StePanel/actions/runs/50640173499)
completed with failure during the later rootless Git release-pipeline smoke.
Its explicit ext4 user/project quota checks passed, including `EDQUOT` for
project writes and inode creation, but release activation failed with
`permission denied`. This is an unresolved release-pipeline failure, not a
pass for the full acceptance workflow. The XFS run is queued behind it. The
N-1 matrix
[50642376586](https://github.com/cyberducttape/StePanel/actions/runs/50642376586)
completed successfully on this source: all eight v0.6.0/v0.7.0 container and
QEMU cases passed, including both QEMU filesystem-migration guest-loss cases.
The six-host install matrix
[50642403589](https://github.com/cyberducttape/StePanel/actions/runs/50642403589)
completed with five host combinations passing and AlmaLinux 9/Caddy failing
in the broker interruption smoke. That smoke killed the broker after the
hosting group and user were created; the first site job dead-lettered and the
immediate retry also dead-lettered. Its original output omitted the retry job
error and account journal state, so the cause is not yet established. The
smoke now records both on failure. Exact-source diagnostic rerun
[50649433861](https://github.com/cyberducttape/StePanel/actions/runs/50649433861)
on `fd1a3edb` is queued at host selection; its result is not yet available.
These results do not change the production **NO-GO** decision: the account
recovery failure remains unexplained, the quota workflow's release activation
failure needs investigation, and external/repeated recovery certification
remains incomplete.

The most recent completed N-1 matrix
[50581210822](https://github.com/cyberducttape/StePanel/actions/runs/50581210822)
passed all eight v0.6.0/v0.7.0 scenarios on `b03f89a1`, including QEMU
filesystem-migration guest-loss cases; it predates the latest exact source.
Similarly, the latest six-host installation matrix
[50583601845](https://github.com/cyberducttape/StePanel/actions/runs/50583601845)
passed Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 with Apache and Caddy on
`4384ae19`, with one recovery iteration per host, database-backed WordPress
recovery (4.563–9.338 s in disposable guests), SFTP/FTPS smoke, and 24 account
interruption attempts. Those are not latest-source repeats. Project quotas
were unavailable in that matrix, so Git deployment refused safely; public DNS
and trusted HTTPS remained pending. The 25-site KVM capacity profile
[50583475619](https://github.com/cyberducttape/StePanel/actions/runs/50583475619)
passed with 8,039 site-page requests, 285 database-backed writes, two heavy
backups, and readiness restored 2.1 seconds after a planned service restart.
The 500-site KVM profile [50590304924](https://github.com/cyberducttape/StePanel/actions/runs/50590304924)
passed on older source. A later lab-only change on `fe32a1fa`
retains per-device disk latency, busy time, throughput, queue depth, and timed
resource samples to per-run JSONL in the diagnostics directory, flushed after
each sample and synced every 30 seconds; persistence errors fail the profile
with an explicit diagnostic. It also removes an ambiguous aggregate busy-
percentage field. Its targeted capacity tests and the diagnostic monitor
lifecycle test pass. The exact-source large KVM profile
[50599731932](https://github.com/cyberducttape/StePanel/actions/runs/50599731932)
completed with one timeout among 72,544 HTTPS site requests: the TCP connect
phase took 14.2 seconds and time to first byte was 15.015 seconds. Sampled FPM
queue and saturation were zero but the affected site's FPM sample was 63.5
seconds old; CPU peaked at 99.8%, and the `vda` sample set included write
latency and queue spikes during backup work. The evidence does not establish a
cause. See the [reviewed report](../lab-results/2026-12-20-capacity-large-failed-fe32a1fa.md).
A current-source rerun [50631786447](https://github.com/cyberducttape/StePanel/actions/runs/50631786447)
on `0cd9251f` completed the full 10-minute workload: 70,093 website requests
and 3,708 database-backed PHP writes had no errors outside the planned panel
restart window. Two concurrent 512 MiB backups completed. See the [reviewed
report](../lab-results/2026-12-20-capacity-large-0cd9251f.md). A separate
500-site run on current `main` (`57a038e0`)
was dispatched at 15:45 UTC as
[50645778341](https://github.com/cyberducttape/StePanel/actions/runs/50645778341)
and is pending behind that run. Earlier pending profiles on `3c2e66c5`,
`0fdceb7c`, and `65fb4521` were canceled before starting when GitHub's
concurrency group admitted a newer source. The previous 500-site PHP timeouts,
restricted LXC/Virtuozzo
compatibility, external connectivity, repeated recovery, and physical power-
loss behavior remain unresolved. Production remains **NO-GO**.

**Current-source stabilization follow-up (2026-12-19):** Product source
`c92b8fa2` passed CI, CodeQL, and its exact-source Ubuntu installed-host smoke;
database-backed WordPress recovery measured **6,568 ms** RTO. The later
`0affa4fa` commit only hardened the account interruption test fixture. It
passed exact-source CI and CodeQL, and its exact-source Ubuntu installed-host
smoke passed the updated account interruption tests and WordPress recovery
proof at **8,269 ms** RTO. These are individual disposable-host runs, not
production RTO guarantees. The full eight-case v0.6.0/v0.7.0 N-1 matrix passed
on `8511a073`, including both QEMU filesystem-migration guest-loss recoveries.
The six-host account recovery matrix [50485530630](https://github.com/cyberducttape/StePanel/actions/runs/50485530630)
completed successfully on `23cb6c53`, with one installed recovery iteration for
each Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 Apache/Caddy combination.
All six interruption-smoke logs report success. The account lifecycle product
code matches current main, while the smoke fixture subsequently received
additional fail-closed NSS enumeration checks; this is useful cross-platform
evidence, not an exact-latest-source repeat. The original 500-site KVM profile
[50485829481](https://github.com/cyberducttape/StePanel/actions/runs/50485829481)
completed on `23cb6c53` with a capacity-gate failure: four PHP page requests
timed out at 15 seconds, including three outside the panel restart window.
Static probes succeeded, two heavy backups completed, and no FPM pool
saturation or worker/database-lock errors were observed. The failure remains
unexplained and is not treated as a pass; see the [reviewed run report](../lab-results/2026-12-19-capacity-large-failed-23cb6c53.md).
A follow-up 500-site profile with concurrent database-backed PHP writes
([50505167055](https://github.com/cyberducttape/StePanel/actions/runs/50505167055))
passed installation but failed before measured load because the generated PHP
fixture returned the placeholder page. Missing SELinux relabeling was a
hypothesis, not a confirmed cause. Installer preflight now
also probes `unshare` inside a transient systemd unit using the root broker's
`RestrictNamespaces=mnt` policy; unit tests cover success and provider-denied
namespace creation. Current-source installed-host/KVM evidence and restricted
LXC/Virtuozzo validation remain open. Public DNS, trusted external HTTPS,
external customer login, repeated production recovery, physical power-loss
behavior, and a certified capacity envelope remain unproven.
Production remains **NO-GO**. See the [scoped report](../lab-results/2026-12-19-stabilization-followup-0affa4fa.md)
and [capacity workload follow-up](../lab-results/2026-12-19-capacity-db-load-50b7b842.md)
for run links and limits.

**Rocky 9 quota-enabled install smoke (`2f42817e`, 2026-12-20):** The exact-
source local KVM run passed boot and the complete install phase with SELinux
enforcing and ext4 user/project quotas on `/var/www` and `/home`. Customer
quota setup, account interruption recovery, root-broker recovery, interrupted
Git deployment recovery, and WordPress database recovery passed. The test
confirmed `EDQUOT` for project aggregate writes and inode exhaustion. A
separate retained-guest check verified that account quota usage remains
readable from Rocky's quota output while over limit. The report records the
scope and limitations: [run report](../lab-results/2026-12-20-rocky9-quota-parser-pass-2f42817e.md).
This closes the earlier Rocky customer-quota parser failure for this host and
source; it is not N-1 or large-capacity evidence.

**Capacity fixture follow-up (`f364c248`, 2026-12-20):** The fixture now
validates the API-returned document root before writing its PHP probe and
includes the path in failures. Failure diagnostics resolve the installed site
through StePanel's location library instead of assuming a legacy path. The
26-test capacity-profile unit suite and local shell/Python syntax checks pass.
Exact-source CI, install smoke, and a 25-site KVM profile with a 60-second
measurement window are queued at the time of this update. The earlier failed
capacity artifacts used a hard-coded legacy diagnostic path that did not
exist; this made the captured path and PHP-FPM evidence inconclusive. The
reason the routed request returned the placeholder response remains
unestablished, and no capacity workload has yet passed. Production remains
**NO-GO**.
**Superseded:** The later exact-source 500-site run
[50631786447](https://github.com/cyberducttape/StePanel/actions/runs/50631786447)
passed its measured workload; see the [reviewed report](../lab-results/2026-12-20-capacity-large-0cd9251f.md).

**Small capacity profile (`38039f9c`, 2026-12-20):** The Rocky Linux 9 KVM
run [50575502383](https://github.com/cyberducttape/StePanel/actions/runs/50575502383)
passed its 25-site, 100-domain, 60-second profile: 7,630 site requests and
282 database-backed writes succeeded, both concurrent heavy backups completed,
and the panel returned to readiness 1.3 seconds after restart. One `/readyz`
503 occurred inside the restart window while an off-site target probe was in
progress; there were no admin or customer failures outside that window. This
run predates the later capacity probe helper and is not evidence for the
500-site workload or a certified capacity envelope. See the
[run report](../lab-results/2026-12-20-capacity-small-38039f9c.md). The 500-site
capacity gate was still open at the time of this run. It later passed once on
the 500-site profile; repeated capacity certification remains open and
production remains **NO-GO**.

**Correction — Caddy PHP routing from `/home` (`ad6fa84b`, 2026-12-20):** A
local exact-source Rocky 9 KVM run passed installation (24 smoke/matrix
checks) and stopped 31 seconds into capacity preflight when a PHP probe under
`/home/cap-000/public_html` returned the placeholder page. This reproduced the
earlier 500-site fixture failure before scale-out. The generated file had the
expected `httpd_user_content_t` SELinux label, and the guest had no matching
AVC denial. The route's `php_fastcgi` root pointed at `/home`, but Caddy runs
with `ProtectHome=yes`; Caddy therefore could not find the script and rewrote
the request to the default `index.php`. On that disposable guest, changing the
route to check through the isolated Caddy view and pass the matched script
path plus canonical `DOCUMENT_ROOT` to PHP-FPM restored execution while
keeping `ProtectHome=yes`. Source `ad6fa84b` implements that mapping and
extends failure diagnostics with the Caddy view, route, and service namespace.
A manual PHP request confirmed canonical `__FILE__` and `DOCUMENT_ROOT` under
the normal sandbox. This fixes a reproduced routing defect; it is not a
passing capacity run. Exact-source CI, install smoke, and the capacity rerun
are still pending. See the [reviewed report](../lab-results/2026-12-20-capacity-home-route-failed-fixed-ad6fa84b.md).
Production remains **NO-GO**.

**Exact-source repository gate (`b0e52dd2`, 2026-12-19):** The full local
`scripts/production-gate.sh` passed with Go 1.26.12, including the complete Go
suite, all coverage floors, all four race shards, recovery drills, 200-site
mixed load, quota contracts, and shell/workflow/documentation checks. The
[report](../lab-results/2026-12-19-repository-production-gate-b0e52dd2.md)
records exact timings and limits. It does not substitute for the queued N-1,
installed-host quota/SELinux, or 500-site KVM gates; production remains
**NO-GO**.

**Installed-host account recovery and broker namespace check (`b0fac95b`,
2026-12-20):** Ubuntu 24.04 with Caddy and MariaDB passed the exact-source
installed-host smoke ([run 50555044465](https://github.com/cyberducttape/StePanel/actions/runs/50555044465)).
The installed unit configures the broker's startup self-test under its loaded
systemd sandbox; the installation and subsequent root-broker operations
succeeded. The success-path systemd journal was not retained, so the test does
not provide a separate journal line for the self-test itself. The host passed
the root-broker interruption drill and account lifecycle checks,
including 23 confirmed randomized SIGKILL interruptions in 24 attempts,
missing site inventory and incomplete NSS enumeration failing closed, and a
mount appearing while deletion waited for its lock. The WordPress recovery
proof completed with a measured 7,711 ms RTO. This is one Ubuntu host and one
recovery iteration; it does not establish restricted LXC/Virtuozzo
compatibility, cross-distribution recovery, repeated recovery, or a production
RTO guarantee. See the [run report](../lab-results/2026-12-20-installed-host-b0fac95b.md).
Production remains **NO-GO**.

**Current stabilization work (2026-12-19, source `c242a132`):** The account
broker now runs a disposable bind-mount/unmount self-test as `ExecStartPre`
inside the actual broker unit sandbox; the earlier installer preflight retains
systemd diagnostics and is explicitly preliminary. Capacity validation now
checks a representative PHP route and least-privilege database write/read
before creating the remaining sites. SELinux relabeling verifies an active
`selinuxfs` mount, and capacity runs collect `iostat`, `vmstat`, `pidstat`,
socket, cgroup, and PSI samples. The quota smoke requires the write failure to
be `EDQUOT`. Targeted local contract tests pass, but exact-source host evidence
is pending: CI run [50546449410](https://github.com/cyberducttape/StePanel/actions/runs/50546449410),
installed-host run [50546449543](https://github.com/cyberducttape/StePanel/actions/runs/50546449543),
and the large KVM capacity run
[50546623223](https://github.com/cyberducttape/StePanel/actions/runs/50546623223)
have not completed. The earlier capacity run [50537628115](https://github.com/cyberducttape/StePanel/actions/runs/50537628115)
completed with failure from source `a6db97b1`: after creating 500 sites and
1,500 aliases, its initial database-backed PHP probe received the `Site ready`
placeholder with HTTP 200, before workload measurement. The artifact had no
matching SELinux AVC denial, so the cause remains unestablished. A newer
capacity run on `a2630c52` ([50550978486](https://github.com/cyberducttape/StePanel/actions/runs/50550978486))
also failed before the measured workload. Its failure diagnostic resolved a
hard-coded legacy path that did not exist, so its PHP/FPM path evidence is
inconclusive. The corrected diagnostic and document-root validation are in
`f364c248`; its exact-source 25-site KVM rerun [50568852937](https://github.com/cyberducttape/StePanel/actions/runs/50568852937)
is queued. None of these runs supplies capacity evidence.
See the [failure report](../lab-results/2026-12-20-capacity-large-failed-a6db97b1.md).
The failed run [50505167055](https://github.com/cyberducttape/StePanel/actions/runs/50505167055)
spent 9,249 seconds creating 500 sites and 1,500 aliases before the PHP
database fixture returned the placeholder page. Its captured journals contain
no AVC denial, so SELinux labeling remains a hypothesis rather than an
established root cause. None of these changes alters the production **NO-GO**
decision.

Follow-up source `b47a23cd` adds SELinux label, AVC, and per-site PHP-FPM
diagnostic capture when the capacity probe fails; its monitor lifecycle test
also verifies that all spawned collectors stop and the measured command's exit
status is preserved. These follow-up tests have not yet completed hosted CI.

**Rocky 9 SELinux/quota KVM run (2026-12-20, exact source `a6c80eec`):** The
disposable KVM guest booted with SELinux enforcing and project/user quota mount
options. The installed-host checks passed Caddy cache isolation, WordPress
database-backed HTTPS recovery (23.6 s RTO), 21 randomized account-operation
SIGKILLs in 24 attempts, root-broker interruption, and interrupted Git deploy
recovery followed by a successful deployment. The follow-up deployment's
regular file passed `matchpathcon` in enforcing mode. The full install phase
still failed later: the customer-site smoke could not obtain a current account
quota record for `/home/cismokecust/public_html`. This does not invalidate the
passing Git/SELinux checks, and it means the complete quota-enabled install
matrix has not passed on this host. Local run details are in
the [run report](../lab-results/2026-12-20-rocky9-git-selinux-partial-a6c80eec.md);
the underlying run directory was `/var/tmp/stepanel-selinux-git-a6c80eec` on
the test runner and no hosted artifact was produced. The exact-source hosted
Installation smoke, CI integration, and quota smoke are still pending.

**Repository gate (2026-12-19, exact source `bb4186cf`):** The full
`scripts/production-gate.sh` passed with Go 1.26.12. This included `go vet`,
the complete Go suite and coverage floors, all race shards, repository
recovery drills, control-plane benchmarks, 200-site mixed HTTP load, docs,
quota contracts, workflow bounds, and shell syntax. The [exact-source
report](../lab-results/2026-12-19-repository-production-gate-bb4186cf.md)
records results and limitations. The N-1 matrix `50547560304` was still
queued, installed-host run `50547198716` pending, and large KVM capacity run
`50546623223` pending when checked; repository tests do not close these
installed-host or operational P0 gates. Production remains **NO-GO**.

**Repository gate rerun (2026-12-19, exact source `a2630c52`):** The full
production gate passed again after the broker `cmp` portability fix and the
dash-compatible preflight test fix. All race shards, repository recovery
drills, and 200-site mixed load passed; the [exact-source report](../lab-results/2026-12-19-repository-production-gate-a2630c52.md)
records coverage, timings, and limits. Hosted CI run `50550949532` was still
running, N-1 run `50550976086` queued, and large Rocky KVM run `50550978486`
pending at the time checked. These results do not close installed-host,
upgrade, external connectivity, or operational P0 gates. Production remains
**NO-GO**.

**Latest exact-source installed-host smoke (2026-12-19):** Source
`0da54bd0fdb2b619018441c0b79ff9918bbecce8` passed CI integration
([50519910347](https://github.com/cyberducttape/StePanel/actions/runs/50519910347)),
CodeQL
([50519910386](https://github.com/cyberducttape/StePanel/actions/runs/50519910386)),
and the Ubuntu 24.04/Caddy/MariaDB installed-host smoke
([50519910435](https://github.com/cyberducttape/StePanel/actions/runs/50519910435)).
The host passed its one-iteration recovery matrix and account lifecycle
interruption test, with 24 confirmed SIGKILL interruptions in 24 attempts.
Its database-backed WordPress recovery proof measured **14,151 ms**. The
installer left public DNS, trusted HTTPS, and external login pending for the
test hostname; project quotas were unavailable and Git deployment refused
safely. This is one disposable-host pass, not production certification. The
reviewed [report](../lab-results/2026-12-19-installed-host-0da54bd0.md) records
the details. The exact-source N-1 matrix
([50519957391](https://github.com/cyberducttape/StePanel/actions/runs/50519957391))
completed with seven of eight scenarios passing; the remaining v0.7.0 QEMU
fixture reached its historical rollback step, where the historical installer
encountered an unrelated apt lock held by Ubuntu's first-boot package activity.
The harness was updated to wait for active package-manager transactions before
starting the historical fixture. Its first rerun
([50524292792](https://github.com/cyberducttape/StePanel/actions/runs/50524292792))
then exposed an over-broad readiness check that mistook Ubuntu's persistent
`unattended-upgrade-shutdown --wait-for-signal` service for an active package
transaction. The check now waits on apt-daily services and actual apt-get/dpkg
processes, without treating that shutdown waiter as a package transaction. The
corrected exact-source rerun
([50526060206](https://github.com/cyberducttape/StePanel/actions/runs/50526060206))
completed all eight scenarios, including v0.6.0/v0.7.0 QEMU filesystem-
migration guest-loss recovery. The matrix exercised the historical customer
PHP/database fixture, backup schedule, rollback, and a second upgrade. See the
[reviewed run report](../lab-results/2026-12-19-n1-upgrade-8ba62cd4.md). The 8ba62cd4
CI integration run exposed a race-test fixture with a 50 ms lease that could
expire before its initial validity assertion. The fixture now uses a five
second lease and explicitly expires it for takeover; 100 targeted race runs
and the full `internal/operations` race suite passed locally. The current-source
CI integration [50528352493](https://github.com/cyberducttape/StePanel/actions/runs/50528352493)
and CodeQL [50528352521](https://github.com/cyberducttape/StePanel/actions/runs/50528352521)
passed on test-fix commit `c5a6ada3`. The six-host installation matrix
([50530676613](https://github.com/cyberducttape/StePanel/actions/runs/50530676613))
completed successfully on `348d16a4`: all six Ubuntu 24.04, AlmaLinux 9.9,
and Rocky Linux 9.9 Apache/Caddy combinations passed installation, one
recovery iteration, and account lifecycle interruption recovery. The
database-backed WordPress recovery proofs measured 4.507–8.221 seconds; each
host observed 23 or 24 confirmed SIGKILL interruptions in 24 attempts, then
passed ensure/delete recovery. Trusted HTTPS and public DNS remained pending,
project quotas were unavailable, and Python 3.12/3.13 runtime-change checks
were unavailable on EL. See the [reviewed six-host report](../lab-results/2026-12-19-six-host-install-348d16a4.md).
The bootstrap welcome-menu commits `d1e54625` through `915186f7` followed this
matrix; they do not alter the installed panel runtime. Their local contract
and PTY tests pass. Current-source CI [50533292706](https://github.com/cyberducttape/StePanel/actions/runs/50533292706)
found ShellCheck warning SC2188 in the PTY test; the redirection is fixed in
the working tree and needs a CI rerun. The installed-host smoke
[50533292649](https://github.com/cyberducttape/StePanel/actions/runs/50533292649)
is still running. The earlier six-host
installation matrix
([50520759119](https://github.com/cyberducttape/StePanel/actions/runs/50520759119))
completed successfully as recorded below.

**Exact-product-source installed-host smoke (2026-12-19):** Product source
`8ba62cd43bbb4edadc6f9883450b8a62dbe9fa87` passed the Ubuntu 24.04/Caddy/MariaDB
installed-host smoke
([50526048609](https://github.com/cyberducttape/StePanel/actions/runs/50526048609))
and CodeQL
([50526048613](https://github.com/cyberducttape/StePanel/actions/runs/50526048613)).
It passed one recovery-matrix iteration, SFTP/FTPS checks, restore-helper
interruption recovery, and account lifecycle interruption testing (18
confirmed SIGKILL interruptions in 24 attempts). Database-backed WordPress
recovery measured **6,344 ms**. Public DNS, trusted HTTPS, external login, and
project quotas remained pending or unavailable on the disposable host. See
the [reviewed report](../lab-results/2026-12-19-installed-host-8ba62cd4.md).

**Exact-product-source six-host install matrix (2026-12-19):** The full
Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 matrix with Apache and Caddy
([50520759119](https://github.com/cyberducttape/StePanel/actions/runs/50520759119))
completed successfully on product source `0da54bd0`. All six disposable hosts
passed installation, one recovery-matrix iteration, and account lifecycle
interruption testing. Database-backed WordPress recovery measured 3.793–8.999
seconds. Public DNS, trusted HTTPS, and external login remained pending; the
hosts had no project quota enforcement. This is one iteration per host, not
repeated or physical-host certification. See the reviewed
[six-host report](../lab-results/2026-12-19-six-host-install-0da54bd0.md).

**Current-source installed-host verification (2026-12-19):** Installation
smoke [50505108341](https://github.com/cyberducttape/StePanel/actions/runs/50505108341)
passed on source `50b7b842e794c3f30a99f9164eec9256369e1f38` (Ubuntu 24.04,
Caddy, MariaDB). The run completed the installed recovery matrix, account
interruption test (23 confirmed interruptions in 24 randomized attempts), and
database-backed WordPress recovery proof (7,792 ms). The host diagnostics
explicitly left trusted HTTPS and external login pending because the smoke
uses a test hostname. This is one disposable-host run, not external access or
repeated recovery certification. See the [reviewed report](../lab-results/2026-12-19-installed-host-50b7b842.md).
The earlier N-1 rerun [50506844883](https://github.com/cyberducttape/StePanel/actions/runs/50506844883)
and capacity profile were still in progress when this section was written;
their later results are recorded below.

The large 500-site KVM profile
([50505167055](https://github.com/cyberducttape/StePanel/actions/runs/50505167055))
later passed boot and installation, including 25 smoke/matrix checks, but
failed before the measured workload. After creating 500 sites and 1,500 alias
domains, the database-backed PHP fixture request returned the blank-site
"Site ready" page instead of executing the probe. Code review found that site
sealing restores SELinux labels, while the capacity script created this extra
PHP file after sealing and did not relabel it. That is a plausible cause of
PHP-FPM falling back to the placeholder page on this SELinux host; the logs do
not independently prove the denial. The lab now calls `restorecon` for the
generated file and fails with an explicit error if relabeling cannot be done.
A current-source KVM rerun is still required to verify the diagnosis and
complete the workload. This result does not count as capacity evidence. The
[reviewed run report](../lab-results/2026-12-19-capacity-large-failed-50b7b842.md)
and [run artifacts](https://github.com/cyberducttape/StePanel/actions/runs/50505167055)
include the KVM journal and Caddy diagnostics.

**Latest exact-source installed-host smoke (2026-12-19):** Source
`4aece66b3fcb03dabe0406e55d83943990f999da` passed CI integration
([50512409905](https://github.com/cyberducttape/StePanel/actions/runs/50512409905)),
CodeQL
([50512409961](https://github.com/cyberducttape/StePanel/actions/runs/50512409961)),
and the Ubuntu 24.04/Caddy/MariaDB installed-host smoke
([50512409836](https://github.com/cyberducttape/StePanel/actions/runs/50512409836)).
The host run passed its one-iteration recovery matrix, SFTP/FTPS checks,
backup/restore interruption tests, and account lifecycle interruption smoke
(22 confirmed SIGKILL interruptions in 24 randomized attempts). Its
database-backed WordPress recovery proof measured **6,574 ms**. The smoke
explicitly reported public DNS, trusted HTTPS, and external login as pending;
project quotas were unavailable and Git deployment refused safely. See the
[reviewed report](../lab-results/2026-12-19-installed-host-4aece66b.md).
The eight-case N-1 rerun
([50512722820](https://github.com/cyberducttape/StePanel/actions/runs/50512722820))
passed all eight scenarios, including v0.6.0/v0.7.0 QEMU guest-loss recovery
and both container interruption cases. This closes that exact-source matrix
run; it does not certify external connectivity, repeated recovery, or
production rollback.

**N-1 guest-loss rerun (2026-12-19):** The eight-case matrix
[50485533484](https://github.com/cyberducttape/StePanel/actions/runs/50485533484)
had seven passing scenarios and one failing v0.7.0 QEMU guest-loss scenario.
That scenario stopped because the harness's interrupted-journal reference was
not durably saved before the guest was killed; its installer journal itself
survived. The test had regressed when the sync-before-ready operation was
removed. Current main restores that sync and has a static ordering guard. The
follow-up [50506844883](https://github.com/cyberducttape/StePanel/actions/runs/50506844883)
then exposed a second harness issue: historical v0.7 writers remained active
during the audit-chain verification, causing a false verification failure.
The harness now quiesces the historical panel and any installed worker before
verification, then restores service state and readiness. The exact-source
eight-case rerun [50512722820](https://github.com/cyberducttape/StePanel/actions/runs/50512722820)
passed all scenarios, including both QEMU guest-loss cases. See the
[guest-loss follow-up](../lab-results/2026-12-19-upgrade-qemu-fixture-regression-23cb6c53.md)
and the [exact-source run report](../lab-results/2026-12-19-installed-host-4aece66b.md).

**Exact-source stabilization follow-up (2026-12-18):** Source
`a2db4b17a8dfacd107bf795c0509f2abbbc2c228` passed hosted CI, CodeQL, the
Ubuntu 24.04 Caddy/MariaDB installed-host smoke, and all eight v0.6.0/v0.7.0
N-1 container and QEMU upgrade scenarios. The install smoke completed its
database-backed WordPress recovery proof (RTO 4,554 ms). The N-1 fixture
verified static and PHP pages using a restricted database user, backup
schedule preservation, rollback to the prior release, and a repeat upgrade.
It uses local routing and `curl -k`; it does not prove trusted certificate
validation, public DNS, external login, SFTP continuity, or backup signatures
across rollback. The [scoped report](../lab-results/2026-12-18-stabilization-followup-a2db4b17.md)
records exact runs and remaining limits. Repository production-gate evidence
is recorded separately in the [09ca1886 report](../lab-results/2026-12-18-repository-production-gate-09ca1886.md)
and predates this source. These results improve upgrade confidence but do not
change the production **NO-GO** decision.

**Current-head bootstrap validation (2026-12-18):** Exact-source CI, CodeQL,
and documentation checks passed on `c88d39ca`. The CI run includes the
repository Go, race, recovery, ENOSPC, coverage, UI, and static checks. The
Edge workflow published the commit-pinned bootstrap; its checksum, provenance
identity, two-file archive layout, and embedded commit were independently
verified. The c88d39ca installed-host and N-1 runs were superseded before
completion by the diagnostics update on `058a3f50`; current-source runs are
tracked separately in CI. See the
[current-source report](../lab-results/2026-12-18-bootstrap-provenance-c88d39ca.md).
This does not close an installation, upgrade, external access, recovery, or
capacity gate. Production remains **NO-GO**.

**Current-source first-customer smoke (2026-12-09):** The six-host install
matrix and quota-enabled Ubuntu/ext4 run passed on exact source
`30b3517c6424273b47f432d0dbd1e92f7680abba`. This adds current-source evidence
for the installer, customer sign-in/site setup, WordPress and cPanel recovery,
SFTP, quota enforcement, abrupt guest restart, and backup/file-restore ENOSPC
recovery. It is one run per host combination, not repeated certification.
Public DNS, trusted HTTPS, and external login remained explicitly pending on
the test hostname. The reviewed [scoped report](../lab-results/2026-12-09-current-source-first-customer-host-smoke-30b3517c.md)
records the exact runs and limitations; this evidence does not close P0 gates
or change the production **NO-GO** decision.

### Release evidence

The latest nonpublishing versioned `v0.9.0` candidate
[46308026293](https://github.com/cyberducttape/StePanel/actions/runs/46308026293)
passed on exact source `cfb7d4d0f0b1a77c2c0c8c6b96bd26c788908365`. Both Linux
architecture archives, checksums and contents, exact-source release evidence,
and the SPDX SBOM verified. The Ubuntu 24.04 + Caddy + MariaDB disposable
systemd host installed the versioned archive and completed cleanup. The
database-backed WordPress HTTPS recovery proof passed with a measured RTO of
**7,559 ms**; one recovery-matrix iteration passed. The disposable host did not
enforce project quotas; Git deployment refused safely. The generated
exact-source evidence records 3 executable checks passed and 6 incomplete.
See the [reviewed candidate report](../lab-results/2026-11-29-v0.9.0-ubuntu-install-cfb7d4d.md).
The candidate was retained for review and was not published. Production
remains NO-GO; this one-host result does not close repeated recovery or other
P0 gates.

The preceding non-publishing versioned `v0.9.0` candidate
[45317837019](https://github.com/cyberducttape/StePanel/actions/runs/45317837019)
passed on exact source `93c60aa581e5339ca0fbc9f78da1d3eaa0c81cb9`. The Ubuntu
24.04 + Caddy + MariaDB disposable systemd container installed the archive,
completed cleanup, and passed WordPress HTTPS/database recovery with a
measured RTO of **4,367 ms**. One recovery-matrix iteration passed. Both
architecture archives, checksums, package contents, exact-source evidence,
and SPDX SBOM passed verification. This candidate container lacked project
quotas; Git deployment refused safely. See the [candidate report](../lab-results/2026-11-24-v0.9.0-ubuntu-install-45317837019.md).

The previous exact-source candidate
[45202075337](https://github.com/cyberducttape/StePanel/actions/runs/45202075337)
also passed its packaged Ubuntu install and recovery smoke on product source
`5da789bb`; its earlier RTO was **7,668 ms**. These candidates were not
published; the current nonpublishing result is documented above.

A separate quota-enabled Ubuntu 24.04/ext4 install smoke [45203221241](https://github.com/cyberducttape/StePanel/actions/runs/45203221241)
passed on the same product source. It verified active user/project quotas on
`/var/www` and user quotas on `/home`, enforced the Git staging project limit,
created a customer site with its starter quota, then killed the QEMU guest and
verified service/readiness recovery and quota enforcement after reboot. It
also passed the WordPress HTTPS/database recovery proof (188,757 ms under TCG
emulation) and backup/file-restore ENOSPC drills. The scoped
[quota report](../lab-results/2026-11-23-ubuntu-ext4-quota-install-45203221241.md)
records an unrelated generic `quotaon.service` boot failure despite the
explicit quota checks passing; investigate that diagnostic. This is one
emulated Ubuntu/ext4 run, not physical power-loss or repeated certification.

Production remains **NO-GO**. XFS, real production mounts, repeated recovery,
physical host power-loss, broader ENOSPC, capacity, and a clean-host test of
the official tagged archive remain open. No tag was pushed and no release was
published. See the [candidate report](../lab-results/2026-11-23-v0.9.0-ubuntu-install-45202075337.md)
and [quota report](../lab-results/2026-11-23-ubuntu-ext4-quota-install-45203221241.md).

The uncushioned Rocky Linux 9 KVM run [45150861029](https://github.com/cyberducttape/StePanel/actions/runs/45150861029)
passed six guest-loss operation scenarios, database ENOSPC, and operator-alert
delivery/retry on source `edd11d47`; see the [reviewed drill report](../lab-results/2026-11-23-rocky-kvm-abrupt-loss-edd11d47.md).
It is one guest-loss iteration, not physical power-loss or repeated recovery
certification. The source-current-at-run-time KVM follow-up
[45158813904](https://github.com/cyberducttape/StePanel/actions/runs/45158813904)
passed on source `4e9ca58a`: 23 install smoke/matrix passes, six guest-loss
operation scenarios, database ENOSPC, and alert-delivery retry; WordPress
HTTPS/database recovery measured 8,831 ms. The reviewed [follow-up report](../lab-results/2026-11-23-rocky-kvm-abrupt-loss-4e9ca58.md)
records scope and limitations. The later KVM run
[45305278135](https://github.com/cyberducttape/StePanel/actions/runs/45305278135)
passed six guest-loss workflows, database ENOSPC, operator-alert outage/retry,
and 23 install/matrix checks on source `f6c9e9ab`; see the [reviewed report](../lab-results/2026-11-24-rocky-kvm-abrupt-loss-f6c9e9ab.md).
That source predates subsequent privileged broker, upload, installer, and
durable-job changes, so it is not exact-current-source recovery evidence. Each
KVM run is one guest-loss iteration, not physical power-loss or repeated
certification. The P0 decision remains **NO-GO**.

The previous packaged Ubuntu 24.04 + Caddy + MariaDB installed-host smoke
passed on source `07726007b1c835b2fa34b55ba6bb7e806ccff196` ([host run
45108095187](https://github.com/cyberducttape/StePanel/actions/runs/45108095187)).
The GoReleaser snapshot installed in a disposable systemd container and
cleanup completed. Installed control-plane database outage recovery and the
WordPress database/HTTPS recovery proof passed; measured RTO was **4,380 ms**.
One recovery-matrix iteration passed. Matching exact-source integration
([45108095198](https://github.com/cyberducttape/StePanel/actions/runs/45108095198)),
documentation ([45108095073](https://github.com/cyberducttape/StePanel/actions/runs/45108095073)),
CodeQL ([45108095255](https://github.com/cyberducttape/StePanel/actions/runs/45108095255)),
and release-evidence ([45110032312](https://github.com/cyberducttape/StePanel/actions/runs/45110032312))
checks passed. See the [scoped installed-host report](../lab-results/2026-11-23-ubuntu-packaged-first-host-smoke-07726007.md).
Exact-source AlmaLinux 9 + Apache and Rocky Linux 9 + Apache install smokes
also passed on the same code source ([45108134199](https://github.com/cyberducttape/StePanel/actions/runs/45108134199),
[45108134385](https://github.com/cyberducttape/StePanel/actions/runs/45108134385));
both used the `php-common` curl-module fallback and passed one recovery
iteration. The [EL 9 report](../lab-results/2026-11-23-el9-first-install-phpcurl-fallback-07726007.md)
records per-host recovery times and limits.

This is one disposable-host smoke, not repeated certification; quota
enforcement was skipped in lab mode. Repeated recovery, physical-host and
power-loss evidence, broad ENOSPC/quota and capacity certification, and a
clean-host test of the official tagged archive remain open.

An earlier exact-source Ubuntu 24.04 + Caddy + MariaDB snapshot install smoke
passed on source `e04235f838834f32b6a54d40cc57e50648c00339` ([host run
44990700250](https://github.com/cyberducttape/StePanel/actions/runs/44990700250));
matching integration CI passed ([run
44990700232](https://github.com/cyberducttape/StePanel/actions/runs/44990700232)).
The disposable systemd container completed a database-backed WordPress HTTPS
restore proof with measured RTO 4.351 seconds, database and broker outage
recovery, and one recovery-matrix iteration. It is one pass using a
release-shaped snapshot, not a tagged release or production certification.
Repeated recovery, physical-host and power-loss evidence, broad ENOSPC/quota
and capacity certification, and a clean-host test of the official tagged
archive remain open. See the [reviewed host report](../lab-results/2026-11-22-ubuntu-first-host-smoke-e04235f.md).

The exact-source Ubuntu 24.04 + Caddy + MariaDB installed-host smoke passed
once on source `67b40760e575e0dd2d626b64010c496d9245f0da` ([host run
44985692207](https://github.com/cyberducttape/StePanel/actions/runs/44985692207));
the matching integration workflow passed ([run
44985692286](https://github.com/cyberducttape/StePanel/actions/runs/44985692286)).
The disposable host completed its WordPress recovery proof with a measured
RTO of 4.327 seconds and one recovery-matrix iteration. The identity-repair
drill also killed the broker at the durable SQLite checkpoint, resumed the
repair, and verified distinct site identities plus cross-site read/write
denial. This is one disposable-host pass, not repeated certification. Physical
power-loss, broader ENOSPC, quota and capacity certification, repeated
recovery, and the clean-host workflow using the official tagged release
archive remain open. Details and artifact location are recorded in the
[`67b40760` host-smoke report](../lab-results/2026-11-21-ubuntu-first-host-smoke-67b4076.md).

Per-commit release evidence is generated from an exact full source SHA, not
written by hand. After each tracked workflow completes on `main`, the
[Release evidence workflow](https://github.com/cyberducttape/StePanel/actions/workflows/evidence.yml)
publishes a downloadable `release-evidence-<full-sha>` artifact and a run
summary. The report includes the source identity, equivalent workflow results
and run ages, the production decision, the P0 gate list from that exact commit,
and the date of the reviewed gate table. A release tag workflow regenerates
this report from the tagged source and attaches it as `RELEASE_EVIDENCE.md`;
artifact verification fails if its source SHA differs from the tag. To report
on any commit locally, run `go run ./cmd/stepanel-evidence --commit <full-sha>`.

A run counts for a commit when it ran on the same content: an identical tree
for documentation, identical non-Markdown files for code checks. This covers
rebase merges and multi-commit pushes, whose code was tested under a
different SHA. A workflow whose latest run used different code is reported as
not counting, with that run's result for context.

The table states CI facts; it does not close gates. A gate changes status only
through a reviewed change to the P0 table below, citing its runs and, for
host-level evidence, a reviewed report in [`lab-results/`](../lab-results/).
Hand-written snapshots kept until 2026-10-27 are in
[the evidence history](./EVIDENCE_HISTORY.md).

**Exact-source verification update (2026-12-05; source
`98ff993264b07a69844cb0105d6cd55e2040e26c`):** CI integration
([47525765381](https://github.com/cyberducttape/StePanel/actions/runs/47525765381)),
CodeQL
([47525765367](https://github.com/cyberducttape/StePanel/actions/runs/47525765367)),
and documentation validation
([47525765356](https://github.com/cyberducttape/StePanel/actions/runs/47525765356))
passed. CI includes the full Go suite, race detection, recovery and ENOSPC
drills, installer contracts, database restore fault injection, vulnerability
and static analysis, container and deployment-manifest checks, and browser
end-to-end/accessibility checks. This is repository and container evidence;
it does not establish native host quota enforcement, repeated host recovery,
physical power-loss recovery, production capacity, or independent security
review. The exact-source quota-enabled Ubuntu install
([47525775198](https://github.com/cyberducttape/StePanel/actions/runs/47525775198))
passed. Artifact review confirms user and project quota checks before
installation and after abrupt QEMU guest loss, an enforced customer starter
quota, a Git staging write rejected with `Disk quota exceeded`, and backup/file
restore ENOSPC drills. See the [scoped report](../lab-results/2026-12-05-ubuntu-ext4-quota-install-47525775198.md).
This is one disposable ext4 guest run; repeated recovery, physical host
power-loss durability, production-mount behavior, and XFS remain open.

**Quota-enabled XFS follow-up (2026-12-19):** Ubuntu 24.04 quota install
smoke [50518525667](https://github.com/cyberducttape/StePanel/actions/runs/50518525667)
passed on source `c6286967`. The guest exercised the Git staging project
limit and the customer starter quota, along with the install and account
interruption checks. It is one emulated XFS guest pass; recovery measured
129.536 seconds, and physical-host performance and repeated quota recovery
remain open. See the [reviewed report](../lab-results/2026-12-19-quota-xfs-install-c6286967.md).
Production remains **NO-GO**.

The 20-repeat six-host installed recovery cohort
([47529714794](https://github.com/cyberducttape/StePanel/actions/runs/47529714794))
failed on source `ffcea952c8780bab73f8f410ae6fe93c2e387988` (product code
identical to `98ff993264b07a69844cb0105d6cd55e2040e26c`). In repetition 18,
the Ubuntu 24.04/Apache shard could not complete a retried account/site
creation after the root broker was interrupted during `useradd`; the test
reported a dead-letter job. This is a real failure on stale source and is not
counted as a current-source result. Later account-lifecycle code passed the
six-host interruption smokes recorded above, including the root-broker
interruption smoke on all six hosts. A full repeated cohort on current source
is still required. No partial repetitions count toward that gate until the
full cohort passes and every host result and diagnostic artifact is reviewed.
The earlier cohort
([47252468218](https://github.com/cyberducttape/StePanel/actions/runs/47252468218))
was cancelled on 2026-12-05 during repetition 11, after repetitions 1–10 had
completed, because it used stale source
`b7753ed25062dd79b5862000ffd3a874791db2e2`. None of its repetitions count
toward current-source certification.

The latest local repository-level production-gate run is recorded in
[`2026-12-18-repository-production-gate-09ca1886.md`](../lab-results/2026-12-18-repository-production-gate-09ca1886.md)
on exact source `09ca1886`. Vet, full Go tests, package coverage floors, all
race shards, workflow interruption tests, repository recovery drills,
benchmarks, mixed load, documentation checks, quota contracts, shell syntax,
and repository script checks passed. This remains software-gate evidence, not
installed-host certification; N-1 upgrade, installation, external access,
repeated recovery, and capacity gates remain open. The previous report on
`c33afe5b` remains historical context. Earlier local gate evidence is recorded in
[`2026-10-30-repository-production-gate-cab5cd4.md`](../lab-results/2026-10-30-repository-production-gate-cab5cd4.md)
and [`2026-10-30-repository-production-gate-1ad78a6.md`](../lab-results/2026-10-30-repository-production-gate-1ad78a6.md).
