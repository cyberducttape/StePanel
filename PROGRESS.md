## Close STP-1208/1210 findings, move to Go 1.26.12, and fix interrupted account creation — 2026-12-10

- STP-1210-020 to 026:
  - **Visitor confirmations:** withdrawn from immutable queued
    contradictions, so restoring DNS first no longer revives them.
  - **Evidence:** recorded per component, so an unobserved component never
    hides another component's contradiction.
  - **Dual-stack websites:** become configured, and `STEPANEL_PUBLIC_IPV6`
    lets AAAA records be verified.
  - **Database failures:** a failed WordPress database replaces the
    success summary.
  - **Sweep:** bounded concurrent workers, with duration and backlog
    metrics.
  - **Account lock:** the wait now fits the broker's deadline.
- STP-1211-001 to 009:
  - **Contradicted confirmations:** withdrawn durably by the observation
    that sees them, so a restart cannot lose one, a DNS rollback cannot
    revive one, and a busy site cannot delay another site's.
  - **WordPress retry:** re-checks the database through a cache-bypassing
    refresh.
  - **Confirm button:** follows a server-provided eligibility field.
  - **DNS failures:** resolver failures, NXDOMAIN and mismatches are told
    apart.
  - **Account helper:** account deletion verifies that the group and home
    are gone before it clears its marker, and placement takes the account
    lock.
  - **IPv6 wording:** no longer claims the browser test covers IPv6.
- Installation smoke
  [48730952491](https://github.com/cyberducttape/StePanel/actions/runs/48730952491)
  and CI integration
  [48730952541](https://github.com/cyberducttape/StePanel/actions/runs/48730952541)
  passed on `ba0d07e3`. This was the first complete real-host run of the
  userctl interruption smoke: 17 of 24 random kills confirmed as
  interruptions, and every window recovered.
- The first real-host run of the userctl interruption smoke
  ([48724745409](https://github.com/cyberducttape/StePanel/actions/runs/48724745409))
  passed every deterministic window. It then found that `account-delete`,
  killed inside `userdel`, left a group no later run would remove. A
  deletion marker now makes interrupted deletions resumable. The random
  kill rounds count confirmed interruptions and fail on unexpected exits.
  The host-wide account lock stays until real-host runs pass; per-account
  locks are deferred, as the review recommends.

- Fixed the STP-1208-001/002 and STP-1210-001 to 013 findings in `5ff02637`,
  `af5283c9`, `5aa671f8`, `edee2148` and `5bb9af1a`. They cover:
  - cPanel source scans bound to their archive;
  - WordPress password resets with outcome tracking;
  - domain checks that are read-only, with a separate setup save;
  - visitor confirmations bound to diagnostic evidence (migration 50);
  - one server readiness verdict;
  - targeted container CVE upgrades;
  - a shared lab administrator identity for the quota smoke's SSH sessions.
- `96b5369e` moved the Go toolchain to 1.26.12 after CI integration's
  govulncheck reported five reachable standard-library vulnerabilities fixed
  there. On that commit, CI integration
  [48701012496](https://github.com/cyberducttape/StePanel/actions/runs/48701012496),
  installation smoke
  [48701012544](https://github.com/cyberducttape/StePanel/actions/runs/48701012544),
  CodeQL and documentation all passed. This was the first run since the
  container CVE fix to reach the Trivy scan.
- The quota-enabled Ubuntu/ext4 install smoke
  [48696862721](https://github.com/cyberducttape/StePanel/actions/runs/48696862721)
  passed on `5bb9af1a`, confirming the shared lab credentials fix for the
  401 seen in earlier runs.
- `d404e71d` moved backup retention and staging hygiene into
  `internal/backup/retention.go`. Root bridges keep callers and the
  existing crash-drill tests unchanged, and new package tests were added.
  CI integration [48708017070](https://github.com/cyberducttape/StePanel/actions/runs/48708017070)
  on that commit failed the `internal/backup` 90% coverage floor (86.9%):
  the moved code had been covered only by root-package tests. The floor was
  kept, and further package tests raise it to 90.5%.
- The six-host recovery cohort
  [47529714794](https://github.com/cyberducttape/StePanel/actions/runs/47529714794)
  on `ffcea952` passed 125 of 126 host jobs.
  - Repetition 18 on Ubuntu/Apache failed: the root broker was killed
    inside `useradd`, leaving a half-created hosting-account user, and
    every retry then refused that user.
  - `28f56e4b` makes the account helper recover only what its own
    interrupted creation left, proven by a root-only creation marker.
  - A new cohort is required for repeated-recovery evidence. Production
    remains **NO-GO**.

## Verify current-source nonpublishing install candidate — 2026-11-29

- Exact-source integration CI [46306502743](https://github.com/cyberducttape/StePanel/actions/runs/46306502743)
  passed its Go and UI E2E jobs; CodeQL [46306502762](https://github.com/cyberducttape/StePanel/actions/runs/46306502762)
  passed on `cfb7d4d0`.
- The exact-source nonpublishing `v0.9.0` install preflight
  [46308026293](https://github.com/cyberducttape/StePanel/actions/runs/46308026293)
  passed: amd64/arm64 package contents, checksums and SPDX SBOM verified; the
  Ubuntu 24.04 + Caddy + MariaDB disposable systemd install completed; one
  recovery-matrix iteration passed; WordPress HTTPS/database recovery measured
  **7,559 ms** RTO. Candidate SHA-256 values and precise limits are in the
  [reviewed report](docs/lab-results/2026-11-29-v0.9.0-ubuntu-install-cfb7d4d.md).
- Project quotas were not enforced on the disposable host, and Git deployment
  safely refused. This is not quota, physical-host, repeated-recovery, or
  capacity certification. The generated exact-source release evidence records
  3 checks passed and 6 incomplete; production remains **NO-GO**. No tag or
  public release was created.
- The ongoing six-host recovery cohort is on older source `139971c6`; six full
  rounds had passed at review time, with round seven running. It is not
  current-source evidence. The cohort remains below its 20–50 repetition
  acceptance gate.

## Make Python service lifecycle predictable — 2026-11-29

- PR [#128](https://github.com/cyberducttape/StePanel/pull/128) merged as
  `f0ce3ce6`. The fix makes Python Stop disable its systemd unit, and Start or
  Restart enable it. Resource-profile and environment changes now surface
  failed service restarts instead of silently reporting success.
- Local `make check` passed on the exact PR source `0d295172`. Hosted test,
  CodeQL, Analyze Go, and documentation checks passed; the exact-source
  Ubuntu 24.04 + Caddy + MariaDB installed-host install/recovery smoke
  [46294064216](https://github.com/cyberducttape/StePanel/actions/runs/46294064216)
  passed in 29m47s, including the Python service lifecycle regression.
- This is one disposable-host pass, not repeated recovery certification. The
  PR source commits used `Stephan Loesevitz <stephan.loesevitz@gmail.com>`;
  GitHub authored its squash commit with the account's noreply address. The
  local repository identity is set to the requested name and email for future
  commits.

## Verify clean local first-run preview — 2026-11-24

- Exercised `bash scripts/evaluate-local.sh` from a disposable worktree at
  `b5aa1d2c`, with no existing `data/` state. The binary built as the current
  user; `/` returned HTTP 200, `/livez` returned 204, and `ss` showed only
  `127.0.0.1:8080`. Ctrl-C shut it down, the listener and process exited, and
  only the temporary worktree/state generated for this check was removed.
- This verifies the local no-host-change preview for a clean checkout. It does
  not establish native-install readiness; M0aa remains partial pending a
  published supported fresh-install archive.

## Isolate evaluation data from normal checkout state — 2026-11-24

- The local evaluation wrapper had overridden the audit key but left the
  control-plane database, audit files, JSON stores, and managed roots on their
  normal `data/` defaults. A preview from the main checkout therefore ran
  startup recovery and modified `data/stepanel-control.db`,
  `data/stepanel-audit.jsonl`, and `data/stepanel-audit.jsonl.state`.
- No existing data was deleted. There was no verified pre-run baseline, so I
  did not restore these files from an older migration snapshot. The launcher
  now directs durable state and managed roots into `data/.evaluation/`; its
  contract test asserts every override and checks that normal control-plane
  files are absent from the disposable fixture.
- The bootstrap and shell contracts passed. A fresh temporary source copy
  verified HTTP readiness, loopback binding, graceful shutdown, and that all
  generated state remains under the evaluation directory. The smoke passed:
  home HTTP 200, `/readyz` 200, `/livez` 204, loopback-only listener, clean
  Ctrl-C shutdown, and all ten generated files under `data/.evaluation/`.
  The temporary source was built from current Go code with the updated
  launcher; an exploratory attempt using an older prebuilt binary was
  discarded. This is a transparent local validation incident, not a
  production certification result.
- `make check` passed (shell/bootstrap contracts, `go vet ./...`, and the full
  Go suite; root package completed in 121.282 seconds). Documentation
  reference validation and `git diff --check` passed. `make docs-check` is not
  a defined target and was not counted as a passing check.

## Review exact-source CI and release evidence — 2026-11-24

- The ordinary CI workflow passed on current code source `f49050af` in 3m32s:
  [run 45383153862](https://github.com/cyberducttape/StePanel/actions/runs/45383153862).
  Formatting, release contracts, `go vet`, all Go tests, frontend unit tests,
  and shell syntax passed. Documentation and CodeQL also passed on that
  exact source.
- Generated exact-source report artifact:
  [release-evidence run 45383938947](https://github.com/cyberducttape/StePanel/actions/runs/45383938947).
  It counts 5 executable checks passed, 4 incomplete, 0 failed, and 3 without
  equivalent evidence. The 20-repeat installed recovery cohort remains in
  progress; quotas on ext4/XFS and the N-1 upgrade matrix lack current-source
  equivalents. The report leaves production **NO-GO** with 4/21 P0 requirements
  complete and 17 incomplete.
- The report is retained as a workflow artifact rather than copied into the
  repository, so its source identity remains unambiguous.
- The N-1 gap in that report has since been addressed by starting the
  current-code matrix; results are pending.

## Run current-source installation and capacity gates — 2026-11-24

- The separate six-host installed recovery smoke on source
  `5b9b8586861b0b2a341e42f387327402341eb68f` was canceled after the
  replacement exact-source cohort started the same matrix. Its six-host
  repetition did not finish and contributes no result:
  [run 45372107757](https://github.com/cyberducttape/StePanel/actions/runs/45372107757).
- Dispatched the 500-site, 600-second KVM capacity profile against current
  `main` at `3e976141a6fa92d7f31be32d69d14374af70968d`:
  [run 45380135916](https://github.com/cyberducttape/StePanel/actions/runs/45380135916).
  It is running. This profile measures one runner VM and cannot certify a
  generally supported site limit by itself.
- The prior 20-repeat cohort on `9924fbda` was canceled after the report
  confirmed it was no longer code-equivalent; 9/15 jobs had completed, but no
  unfinished repetition is counted for current code. A replacement 20-repeat
  cohort is running on `b22f007e`:
  [run 45382693783](https://github.com/cyberducttape/StePanel/actions/runs/45382693783).
- Started the full N-1 upgrade, interruption, rollback, and repeat-upgrade
  matrix on current code source `91df7338`:
  [run 45385058001](https://github.com/cyberducttape/StePanel/actions/runs/45385058001).
  All eight container and QEMU cases are still running; no upgrade result is
  counted yet.
- The current-source ordinary CI passed separately; no result is claimed yet
  for either running host profile. Production remains NO-GO until the
  authoritative release gates are satisfied and reviewed.

## Record installed SMTP alert outage and retry evidence — 2026-11-24

- Reviewed Rocky Linux 9 KVM run
  [45332417894](https://github.com/cyberducttape/StePanel/actions/runs/45332417894)
  and its [retained report](docs/lab-results/2026-11-24-rocky-kvm-abrupt-loss-17b62c6.md).
  A real failed-job alert was delivered over verified STARTTLS; stopping the
  SMTP sink produced visible failure state, and restoring it delivered the
  pending event on retry.
- The tested alert/outbox code, relevant config, job path, and smoke script
  match the current candidate source. This is one installed KVM iteration for
  SMTP only. The live webhook path, repeated outage/backlog recovery, and
  webhook receiver evidence remain open. Updated M3 and the authoritative P0
  notification row accordingly; production remains NO-GO.

## Refresh the published install guide from the latest package evidence — 2026-11-24

- Exact-source non-publishing `v0.9.0` preflight
  [45365861546](https://github.com/cyberducttape/StePanel/actions/runs/45365861546)
  passed on code source `9f04157339f695cf36fb1bb783c6bc3ffe69e29c`. The
  amd64/arm64 archive checksums verified, and the Ubuntu 24.04 + Caddy +
  MariaDB disposable install completed with cleanup. WordPress HTTPS/database
  recovery measured 7,236 ms; one recovery-matrix iteration passed.
- The disposable host lacked project quotas, so Git deployment correctly
  refused without changing the live site. This is fail-closed evidence, not
  quota-enforcement evidence. Production remains NO-GO and the candidate was
  not published. The reviewed [candidate report](docs/lab-results/2026-11-24-v0.9.0-ubuntu-install-45365861546.md)
  contains archive hashes and scope limits.
- Updated the installation platform table, current-source install section,
  and production-gate summary to reference the latest candidate. Documentation
  validation [45373617920](https://github.com/cyberducttape/StePanel/actions/runs/45373617920)
  and CodeQL [45373617847](https://github.com/cyberducttape/StePanel/actions/runs/45373617847)
  passed on this documentation source. Full exact-source integration
  [45374082941](https://github.com/cyberducttape/StePanel/actions/runs/45374082941)
  passed on `a2a50927`, including Go tests, race tests, ENOSPC, database
  restore and kill recovery, static analysis, container checks, and browser
  accessibility E2E.
- A separate six-host current-source install/recovery iteration is in progress
  on `5b9b8586861b0b2a341e42f387327402341eb68f`:
  [run 45372107757](https://github.com/cyberducttape/StePanel/actions/runs/45372107757).
  It will be reviewed before any host-matrix result is counted.

## Default the empty operator site form to WordPress — 2026-11-24

- The first-run checklist recommended creating WordPress, but the separate
  site form still defaulted to blank PHP until the operator clicked that
  checklist action. When site inventory confirms there are no active sites,
  the form now selects WordPress and reveals the guided setup. A deliberate
  choice made while inventory is loading is preserved; existing installations
  keep the blank-PHP default for additional sites.
- A freshly built panel passed the four `first-run` seeded Playwright journeys,
  including the no-click default, delayed inventory/user-choice race, and
  existing-site behavior. Frontend unit tests passed (20/20), and JavaScript
  syntax checks passed. Exact-source hosted CI is pending.

## Review current-product-source KVM abrupt-loss evidence — 2026-11-24

- KVM run [45332417894](https://github.com/cyberducttape/StePanel/actions/runs/45332417894)
  passed all six guest-loss operation scenarios, database-filesystem ENOSPC,
  operator alert delivery/outage/retry, 23 install checks, and installed
  WordPress HTTP/database recovery (measured RTO 9,138 ms). The results and
  state invariants are in
  [`2026-11-24-rocky-kvm-abrupt-loss-17b62c6.md`](docs/lab-results/2026-11-24-rocky-kvm-abrupt-loss-17b62c6.md).
- Artifact review found `quotaon.service` failed on boot even though `/var/www`
  and `/home` reported journalled quotas, over-limit Git staging was rejected,
  and the customer starter quota passed. The report records this unresolved
  diagnostic. The workflow artifact also omitted its generated environment
  manifest, so runner/QEMU/image identity is incomplete for this run.
- Added environment-manifest output and retention to the KVM workflow contract.
  Follow-up run [45338602976](https://github.com/cyberducttape/StePanel/actions/runs/45338602976)
  was canceled during QEMU package installation to pick up this artifact fix;
  no scenarios from that run count. A replacement run will also include the
  backup/file-restore ENOSPC phase. This KVM pass is one guest-loss iteration,
  not physical power-loss or repeat-cohort certification.

## Include backup and file-restore ENOSPC in KVM certification — 2026-11-24

- The current abrupt-loss KVM workflow included database-filesystem ENOSPC but
  omitted the existing dedicated-filesystem backup/file-restore ENOSPC phase.
  Added that phase to `PHASES` and made `scripts/check-smoke-workflow-bounds.sh`
  enforce both ENOSPC classes for future runs.
- Shell syntax checks, the smoke-workflow bounds/contract tests, action SHA
  pinning, and `git diff --check` passed. The follow-up run
  [45338602976](https://github.com/cyberducttape/StePanel/actions/runs/45338602976)
  was canceled before any guest scenario began so the environment-manifest
  artifact fix could be included. No extra ENOSPC result is counted yet.

## Make CLI subcommand help succeed — 2026-11-24

- `stepanelctl doctor --help` previously printed its option list but returned
  `flag.ErrHelp`, which `main` treated as an error exit. Flag-based subcommands
  had the same behavior. The CLI now treats that sentinel as successful help
  output at its command boundary.
- Regression tests cover `site create`, `backup list`, and `migration inspect`
  help without a reachable panel; doctor help has a separate no-request test.
  A freshly built `stepanelctl site create --help` printed its usage and exited
  zero.
- On exact code source `18d36eeb`, focused CLI tests, `go test -race
  ./cmd/stepanelctl -count=1`, and full `make check` passed. `make check`
  included `go vet ./...` and all Go package tests; the root package completed
  in 121.0 seconds. Documentation links and code-reference checks passed.
- Exact-source CI run
  [45326445817](https://github.com/cyberducttape/StePanel/actions/runs/45326445817)
  has passed formatting, release checks, installer contracts, vet, full Go
  tests and coverage floors, race tests, recovery drills, real ENOSPC recovery,
  control-plane startup/auth smoke, mixed HTTP load, and seeded
  browser/accessibility E2E. MySQL 8.0 atomic restore and database-filesystem
  exhaustion recovery, Prometheus alert rules, static analysis, and container
  validation also passed; both integration and browser jobs completed
  successfully.
  CodeQL [45326445007](https://github.com/cyberducttape/StePanel/actions/runs/45326445007)
  and documentation validation
  [45326444955](https://github.com/cyberducttape/StePanel/actions/runs/45326444955)
  passed. The six-host recovery cohort
  [45314551538](https://github.com/cyberducttape/StePanel/actions/runs/45314551538)
  was canceled before its first complete repetition; its source commit was
  unavailable for comparison with current `main`, so no repetition counts.

## Start exact-current-source installed recovery cohort — 2026-11-24

- Dispatched the six-host, 20-repeat cohort
  [45335471620](https://github.com/cyberducttape/StePanel/actions/runs/45335471620)
  from exact `main` source `9924fbda1f3d154610e1b8d2b38d9e9f5edd9a3b`.
  Each repetition is a full installed-host recovery matrix across Ubuntu 24.04,
  AlmaLinux 9, and Rocky Linux 9 with Apache and Caddy. The run is in progress;
  no repetition is counted until all six host jobs pass and their artifacts
  are reviewed.
- The previous cohort [45314551538](https://github.com/cyberducttape/StePanel/actions/runs/45314551538)
  was canceled before its first six-host repetition completed. Its source
  commit was unavailable for comparison with current `main`, so it contributes
  no current-source evidence.
- The separate current-source KVM abrupt-loss run
  [45332417894](https://github.com/cyberducttape/StePanel/actions/runs/45332417894)
  is still running; guest-loss results remain distinct from physical host
  power-loss certification.

## Revalidate the current first-run source and repository checks — 2026-11-24

- On `main` at `49c486b6a5d6332ca00e3ccd08f8628cf9bc577a`, `make check`
  passed. This includes the API artifact check, installer and local-evaluation
  bootstrap contracts, `go vet ./...`, and `GOMAXPROCS=2 go test -p 1
  -timeout 10m ./...`; the root package completed in 119.5 seconds.
- On the follow-up documentation-only source `a4369282`, frontend unit tests
  passed (20/20). A fresh panel binary built from that checkout passed the
  seeded Playwright and accessibility suite (33 passed, one expected skip).
  The browser run covered first-run readiness and storage guidance, customer
  panel workflows, migration preview, site diagnostics, and recovery evidence.
- Current-source CodeQL, documentation, and release-evidence workflows passed
  on `a4369282`. The full integration/race workflow passed on code-equivalent
  source `47386470`; the current commit's tracked changes since that run are
  documentation-only.
- The six-host, 20-repeat installed-host cohort
  [45314551538](https://github.com/cyberducttape/StePanel/actions/runs/45314551538)
  was canceled before its first complete repetition. It had run for nearly
  three hours on its first six-host shard, and GitHub no longer exposed its
  source commit for comparison with current `main`. No repetition counts. The
  candidate archive remains unpublished and production is still **NO-GO**.

## Record the 500-site capacity pass after overview optimization — 2026-11-24

- Reviewed capacity profile
  [45312970493](https://github.com/cyberducttape/StePanel/actions/runs/45312970493)
  on source `c6425b05`. Across 600 seconds and 71,606 HTTPS site requests,
  there were zero failures while two 512 MiB backups completed. Site p99 was
  114.1 ms baseline and 126.1 ms during backups. Site-overview API p95/p99
  improved to 50.7/134.7 ms from 302.5/665.8 ms before the route/proxy scan
  optimization. Peak CPU was 99.5%; summed PHP-FPM RSS reached 9.4 GiB.
- This is the third passing 500-site run on one runner VM type, not a certified
  capacity claim. The workload did not exercise real WordPress/database load,
  recovery under load, the full domain/account targets, or varied storage and
  host profiles. Details and limitations are in the
  [reviewed report](docs/lab-results/2026-11-24-capacity-large-c6425b0.md).
- Documentation links, code references, and production gate wording were
  checked in the capacity-evidence commit `815913fd`; this plan/progress
  reconciliation is a follow-up.

## Recheck the clean-checkout local preview — 2026-11-24

- In a detached temporary worktree at `4405dfe3`, ran the documented
  `bash scripts/evaluate-local.sh` command. The UI returned HTTP 200, `/livez`
  returned 204, and `ss` confirmed the process listened only on
  `127.0.0.1:8080`.
- The launcher clearly warned that login is disabled and the listener must
  not be exposed or used with customer data. Ctrl-C stopped the app; the
  temporary worktree and local state were removed, and the main checkout
  remained clean. This verifies local evaluation only, not host installation.

## Verify current-source versioned first-install candidate — 2026-11-24

- The non-publishing `v0.9.0` preflight
  [45317837019](https://github.com/cyberducttape/StePanel/actions/runs/45317837019)
  passed on exact source `93c60aa581e5339ca0fbc9f78da1d3eaa0c81cb9`. The
  versioned Linux amd64/arm64 archives, checksums, exact-source evidence,
  package contents, and SPDX SBOM passed verification.
- The Ubuntu 24.04 + Caddy + MariaDB disposable systemd host installed the
  package, reported installation and cleanup complete, and passed one
  recovery-matrix iteration. WordPress HTTPS/database application recovery
  measured **4,367 ms**. Database outage recovery and broker outage
  degradation/recovery also passed. The host lacked project quotas, so Git
  deployment was refused and the live site stayed unchanged; this proves
  fail-closed behavior, not quota enforcement.
- The candidate was not published. This is one disposable-host pass, not
  repeated recovery or physical power-loss certification. The exact artifact
  hashes and complete limits are in the
  [candidate report](docs/lab-results/2026-11-24-v0.9.0-ubuntu-install-45317837019.md).
- `scripts/check-docs-links.sh docs`, the 93-document reference check, and
  `git diff --check` passed after the report and installation-guide update.
  The six-host recovery cohort [45314551538](https://github.com/cyberducttape/StePanel/actions/runs/45314551538)
  was canceled before its first complete repetition; no repetition evidence
  is counted.
- The exact-source-equivalent integration run
  [45313583538](https://github.com/cyberducttape/StePanel/actions/runs/45313583538)
  passed both jobs: full Go integration/race tests and seeded browser E2E.
  This closes the stale hosted-validation item for typed durable operation
  extraction (M0e); current main differs from that code tree only in
  documentation.

## Review completed Rocky KVM drills and current integration CI — 2026-11-24

- Reviewed the retained artifact for Rocky Linux 9 KVM run
  [45305278135](https://github.com/cyberducttape/StePanel/actions/runs/45305278135)
  on source `f6c9e9ab`. All six abrupt-loss scenarios passed: file restore,
  database restore (8 tables matched the safety backup), Git deployment,
  backup retention, acknowledged control-plane writes (426 acknowledged and
  426 attempted), and interrupted backup. Database ENOSPC recovery and
  operator alert STARTTLS/outage/retry checks passed; 23 install/matrix checks
  passed. Exact measurements and limitations are recorded in the
  [reviewed report](docs/lab-results/2026-11-24-rocky-kvm-abrupt-loss-f6c9e9ab.md).
  This is one guest-loss iteration on a source that predates later production
  code changes; it is not physical host power-loss or repeated certification.
- Integration workflow [45305811748](https://github.com/cyberducttape/StePanel/actions/runs/45305811748)
  was cancelled by a newer push while executing PostgreSQL restore verification.
  Its browser E2E job passed, but the overall run is not counted as a pass.
  The replacement integration run
  [45313583538](https://github.com/cyberducttape/StePanel/actions/runs/45313583538)
  passed Go tests/race tests and browser E2E on `47386470`; current main
  `00004e75` differs from that source only in `docs/V1_PRODUCTION_GATES.md`.
- Documentation links, the 93-document reference check, and `git diff --check`
  passed locally after the evidence update. Production remains **NO-GO**;
  exact-current-source installed-host recovery and repeated/physical-loss
  certification remain open.

## Keep the quota evidence contract aligned with host results — 2026-11-24

- The hosted documentation check [45305617993](https://github.com/cyberducttape/StePanel/actions/runs/45305617993)
  failed because `TestGitCloneDiskQuotaRemainsAnExplicitHostValidationGate`
  still required the previous “no current-source evidence” wording after the
  ext4 quota result was recorded. Updated the contract to require the actual
  current-source ext4 evidence and preserve the remaining XFS and production-
  mount limitations. The focused Go regression passes locally.
- The fix is pushed as `0f62988a`. Full CI integration
  [45305811748](https://github.com/cyberducttape/StePanel/actions/runs/45305811748)
  is running the full suite, race/recovery gates, and seeded browser E2E; its
  hosted result is not yet available.

## Verify installed ext4 quota enforcement after abrupt guest loss — 2026-11-24

- Reviewed the successful quota-enabled Ubuntu workflow
  [45203221241](https://github.com/cyberducttape/StePanel/actions/runs/45203221241)
  on product source `5da789bb51e6da28e5c94667ebc8cf2f27049462`. It installed
  in a disposable Ubuntu 24.04 QEMU guest with ext4 user/project quotas on
  `/var/www` and user quotas on `/home`, checked effective quota state before
  and after reboot, rejected a Git staging write over the project limit, and
  passed the customer starter-quota smoke.
- The workflow killed QEMU, rebooted the same disks, and verified systemd,
  readiness, and quota state recovered. WordPress HTTPS/database recovery
  passed with measured RTO 188,757 ms under TCG; backup and file-restore ENOSPC
  drills passed. This is one emulated ext4 run, not physical host power-loss,
  XFS, or repeated certification. The guest console also showed a generic
  `quotaon.service` boot failure even though explicit pre/post quota checks
  passed; this is recorded as a follow-up diagnostic in the report.
- Added the scoped [quota result](docs/lab-results/2026-11-23-ubuntu-ext4-quota-install-45203221241.md)
  and reconciled the current candidate/quota evidence in
  [`DEVELOPMENT_PLAN.md`](DEVELOPMENT_PLAN.md) and the authoritative
  [`V1_PRODUCTION_GATES.md`](docs/V1_PRODUCTION_GATES.md). Production remains
  **NO-GO**; no tag or release was published.

## Complete the exact-source v0.9.0 install preflight — 2026-11-23

- The non-publishing candidate preflight
  [45202075337](https://github.com/cyberducttape/StePanel/actions/runs/45202075337)
  completed successfully for product source
  `5da789bb51e6da28e5c94667ebc8cf2f27049462`. Its installed-host job,
  versioned archive build, exact-source evidence generation, SPDX SBOM,
  artifact verification, and artifact retention all passed.
- Ubuntu 24.04 + Caddy + MariaDB installed successfully in a disposable
  systemd container, and post-install cleanup completed. The installed
  WordPress HTTPS/database recovery proof measured **7,668 ms**. One recovery
  matrix iteration passed. The host lacked project quotas; Git deployment
  correctly failed closed with the live site unchanged. Repeated recovery,
  quota-enabled host certification, and physical power-loss remain open.
- Both versioned architecture archives and their checksums passed validation;
  exact artifact SHA-256 values, recovery evidence, limitations, and the
  retained artifact digest are recorded in the
  [candidate result](docs/lab-results/2026-11-23-v0.9.0-ubuntu-install-45202075337.md).
  Current `main` differs from tested product source only by documentation and
  progress commits. No tag was pushed and no public release was published.
  Production remains **NO-GO** under the documented gates.

## Run the local preview from a clean checkout — 2026-11-23

- On source `853b65dc`, ran `bash scripts/evaluate-local.sh` in a detached
  temporary worktree. The preview returned HTTP 200 and `ss` confirmed its
  only listener was `127.0.0.1:8080`.
- Stopped the temporary app and removed its build directory and worktree. The
  repository checkout stayed clean and port 8080 was released. This is
  loopback UI-evaluation evidence only, not native install evidence.

## Make the native install guide scannable — 2026-11-23

- Consolidated repeated preflight, support-tier, and rclone explanations in
  `docs/INSTALLATION.md` into one chronological four-step flow: preflight,
  build, setup, and install. It keeps the exact clone/bootstrap command,
  offsite-storage requirement, quota constraints, local-evaluation route, and
  existing-web-server consent.
- Documentation link validation, reference checks (93 documents),
  `make release-check`, and `git diff --check` passed locally. Exact-source
  documentation CI remains pending.

## Candidate install evidence and release-report correction — 2026-11-23

- The exact versioned `v0.9.0` candidate preflight
  [45146220535](https://github.com/cyberducttape/StePanel/actions/runs/45146220535)
  completed successfully for source `2012d87cf5ec2f9f590433524b050f92017f7f75`.
  Ubuntu 24.04 + Caddy + MariaDB install and cleanup completed; installed
  WordPress database/HTTPS recovery measured 7,597 ms; one recovery-matrix
  iteration passed. The disposable container had no project quotas, so quota
  enforcement remains open. No tag or release was published.
- The candidate's embedded evidence report incorrectly omitted the install
  smoke because GitHub attributes the reusable install workflow to its caller.
  The evidence collector now recognizes a caller only when its job list
  contains the install-smoke job, and reports that job's actual status. A
  regression proves an unrelated preflight is excluded and a failed install
  job cannot be masked by a successful caller workflow. A refreshed report
  counts run 45146220535 as a passing install smoke; see
  [the correction record](docs/lab-results/2026-11-23-v0.9.0-evidence-attribution.md).
- `GOMAXPROCS=2 go test -p 1 -timeout 30m ./... -count=3` passed all packages.
  The requested 60-second `FuzzNormalizeName` run passed with 1,996,514
  executions and no failure. After the evidence-collector change,
  `make check`, `go test -race ./internal/evidence`, the documentation link and
  reference checks, generated API artifact checks, and `git diff --check` all
  passed locally.
- The correction was committed and pushed as `ba3fad109d841727465c41b42de948b23c8bb20d`
  with the requested author/committer identity. Hosted Documentation and
  CodeQL passed ([45155198102](https://github.com/cyberducttape/StePanel/actions/runs/45155198102),
  [45155198141](https://github.com/cyberducttape/StePanel/actions/runs/45155198141));
  hosted integration passed ([45155198110](https://github.com/cyberducttape/StePanel/actions/runs/45155198110)),
  including full Go race tests, tmpfs ENOSPC recovery, mixed HTTP load, MySQL
  and PostgreSQL restore integrations, and seeded browser/accessibility E2E.
  Documentation [45159787534](https://github.com/cyberducttape/StePanel/actions/runs/45159787534)
  and CodeQL [45159785529](https://github.com/cyberducttape/StePanel/actions/runs/45159785529)
  also passed on the docs-only descendant `046af5ee`. This progress refresh is
  itself documentation-only; its normal docs and CodeQL checks are pending.
- The standard CI workflow passed on exact source
  `a0b95937d5f796461fe303e0194f7be8589caeaf` in
  [run 45151465626](https://github.com/cyberducttape/StePanel/actions/runs/45151465626):
  formatting, release-tree contract, `go vet`, all Go package/security tests,
  frontend unit tests, and shell syntax checks. The exact-source report
  [45151965434](https://github.com/cyberducttape/StePanel/actions/runs/45151965434)
  records 3 executable checks passed, 6 incomplete, and a **NO-GO** production
  decision. That report predates candidate completion.
- The uncushioned Rocky Linux 9 KVM interruption workflow
  [45150861029](https://github.com/cyberducttape/StePanel/actions/runs/45150861029)
  passed once on source `edd11d472dd856a4da1997118db34fc9b5950c2c`: all six
  selected guest-loss scenarios passed, as did database ENOSPC and operator
  alert delivery/retry. The reviewed [report](docs/lab-results/2026-11-23-rocky-kvm-abrupt-loss-edd11d47.md)
  links the retained logs and records the source relationship and limitations.
  The source-current-at-run-time rerun [45158813904](https://github.com/cyberducttape/StePanel/actions/runs/45158813904)
  passed on `4e9ca58a`: six guest-loss scenarios, database ENOSPC, alert
  outage/retry, and WordPress HTTPS/database recovery (8,831 ms). See the
  [reviewed report](docs/lab-results/2026-11-23-rocky-kvm-abrupt-loss-4e9ca58.md).
  Later installer/setup/quota-preflight changes mean current-main run
  [45305278135](https://github.com/cyberducttape/StePanel/actions/runs/45305278135)
  is running; neither one-pass run proves physical power-loss or repeated
  certification.

## Reverify first-run installer safety — 2026-11-23

- On current `main` (`dd030b6f`), reran `scripts/test-install-guided.sh` and
  `scripts/test-install-guided-settings.sh`; both pass. The guided-build test
  injects a failure on the final binary rename and kills publication after
  either of the first two renames, then verifies recovery before rebuilding
  and confirms all three executables share the new build identity. The
  settings contract verifies that cancellation says host services were not
  changed while identifying the saved settings as secured and reusable.
- The versioned `v0.9.0` candidate install/recovery workflow
  [45146220535](https://github.com/cyberducttape/StePanel/actions/runs/45146220535)
  has passed archive build, package validation, fixture staging, and disposable
  host startup. Its installed-host smoke is still running; no installation or
  recovery result is claimed yet. No release was published.

## Make mobile first-run evidence readable — 2026-11-23

- The seeded operator overview screenshot captured a mobile resize transition:
  the navigation drawer appeared over clipped dashboard content. The screenshot
  journey now verifies the drawer is closed and waits for its final offscreen
  position before capture.
- Visual inspection of the corrected 390px capture exposed a second issue:
  operator security checks squeezed status, title, and evidence into three
  flex columns. Mobile rows now put evidence below the title, with status in a
  separate leading column. The browser regression asserts the grid layout and
  a readable title width.
- Built the panel from current source and ran the focused seeded Chromium
  screenshot journey: 1/1 passed. Visually inspected the saved mobile image;
  navigation no longer obscures content and security labels are readable.
  `npm run test:unit` passed (20/20), JavaScript syntax check and `git diff
  --check` passed. Exact-source CI [45146201250](https://github.com/cyberducttape/StePanel/actions/runs/45146201250)
  passed: full Go suite, race tests, recovery and ENOSPC drills, database
  restore integrations, and seeded browser/accessibility E2E. Documentation
  [45146201189](https://github.com/cyberducttape/StePanel/actions/runs/45146201189),
  CodeQL [45146201216](https://github.com/cyberducttape/StePanel/actions/runs/45146201216),
  and release evidence [45146221785](https://github.com/cyberducttape/StePanel/actions/runs/45146221785)
  passed. The exact-source versioned `v0.9.0` install preflight is still
  running ([45146220535](https://github.com/cyberducttape/StePanel/actions/runs/45146220535));
  its host result is not yet counted.

## Keep first-run actions readable — 2026-11-23

- Restructured setup checklist rows so each remediation action appears below
  its explanation. This prevents long host-health messages from squeezing the
  action label into an unreadable column.
- Added a seeded Playwright geometry assertion for 1440px and 390px viewports.
  In local evaluation, the measured action begins below the description at
  both widths; the 390px page has no horizontal overflow. The desktop preview
  had no uncaught JavaScript errors and was visually inspected.
- `npm run test:unit` passed (20/20), both guided installer contract scripts
  passed, `node --check web/static/onboarding.js` passed, and `git diff
  --check` passed. The installer interruption test kills publication after
  the first and second binary moves, verifies recovery before the next build,
  and confirms matching identities for all three executables. The cancellation
  contract confirms secured settings are identified as reusable.
- The seeded Playwright job requires the hosted disposable account and cannot
  be run against the unauthenticated local preview. Its exact-source hosted
  browser/accessibility job passed in
  [run 45201896488](https://github.com/cyberducttape/StePanel/actions/runs/45201896488).
  The same integration job also passed on `5da789bb`, including Go tests,
  race tests, recovery/ENOSPC, MySQL and PostgreSQL restore integration,
  container checks, and the browser suite. Documentation
  [45201896612](https://github.com/cyberducttape/StePanel/actions/runs/45201896612)
  and CodeQL [45201896556](https://github.com/cyberducttape/StePanel/actions/runs/45201896556)
  passed on that source as well. The exact-source candidate preflight
  [45202075337](https://github.com/cyberducttape/StePanel/actions/runs/45202075337)
  is exercising its disposable install and recovery smoke. Neither is counted
  as passed yet.

## Mark stale integrity evidence in operator doctor output — 2026-11-23

- `stepanelctl doctor` now marks a successful SQLite integrity scan stale after
  30 minutes, matching the 15-minute maintenance cadence with headroom. A scan
  timestamp ahead of the host clock is also reported as a warning. Both cases
  include an actionable next step instead of presenting old evidence as a
  current pass.
- Tests cover current, missing, stale, future-dated, and failed scan evidence.
  Focused normal/race tests and full `make check` passed locally; `git diff
  --check` passed. Hosted CI for this exact follow-up is pending.

## Keep operator doctor checks responsive — 2026-11-23

- `stepanelctl doctor` no longer runs SQLite `PRAGMA quick_check` synchronously
  while answering a readiness report. It uses the existing bounded control-plane
  query, then reports the last full background integrity scan and its timestamp.
  Missing evidence is an explicit warning; failed scans include recovery
  guidance. This avoids making a manual diagnostic compete for the single
  SQLite connection with active job traffic.
- Added regression coverage for the unverified, passed, and failed integrity
  states, and verified the readiness check does not trigger a scan.
- Focused doctor tests, focused race test, full `make check` (including `go vet`
  and all Go packages), and `git diff --check` passed locally. Exact-source hosted
  CI has not run yet. This does not establish SQLite's certified production
  capacity envelope.

## Make the large-file SFTP handoff usable — 2026-11-23

- The customer Files page now has an expandable SFTP guide for transfers beyond
  the resumable browser limit. It shows the hosting account's Unix username,
  the selected site's document root, and a direct link to that site's Security
  workspace. It tells customers to ask their administrator for host and port,
  notes that SFTP depends on host policy, and warns against sharing private
  keys.
- The customer workflow documentation now describes the same limits and
  handoff. Seeded browser coverage verifies the values and security-settings
  link for two different websites.
- `npm run test:unit` passed (20/20), `node --check` passed for the changed
  JavaScript, `make build-panel` passed, `git diff --check` passed, and
  documentation links/references plus `make release-check` passed. Exact-source
  CI passed on `b59461f5`: seeded browser/accessibility tests, full Go tests,
  race tests, recovery and ENOSPC drills, MySQL/PostgreSQL integrations,
  container checks, and infrastructure validation. Documentation, CodeQL, and
  release evidence also passed ([integration 45126292777](https://github.com/cyberducttape/StePanel/actions/runs/45126292777),
  [docs 45126292759](https://github.com/cyberducttape/StePanel/actions/runs/45126292759),
  [CodeQL 45126292768](https://github.com/cyberducttape/StePanel/actions/runs/45126292768),
  [release evidence 45126471128](https://github.com/cyberducttape/StePanel/actions/runs/45126471128)).

## Open SFTP guidance when a browser upload exceeds its limit — 2026-11-23

- Selecting a file over 100 MiB now opens the SFTP guide automatically and
  keeps the selected website's username, document root, and Security link in
  view. If those details are unavailable, the error directs the customer to
  the hosting administrator. Oversized editor saves also reveal the guide.
- Added a seeded browser regression using a synthetic oversized-file entry;
  it checks the fallback without allocating a 100 MiB test artifact.
- Frontend unit tests passed (20/20), JavaScript syntax checks passed, and
  `make build-panel` passed. Exact-source integration passed on `07f83f2a`,
  including the seeded browser/accessibility suite, full Go suite, race tests,
  recovery and ENOSPC drills, database restore checks, static analysis,
  container checks, and infrastructure validation. Documentation, CodeQL, and
  release-evidence workflows also passed ([integration
  45129625487](https://github.com/cyberducttape/StePanel/actions/runs/45129625487),
  [docs 45129625591](https://github.com/cyberducttape/StePanel/actions/runs/45129625591),
  [CodeQL 45129625495](https://github.com/cyberducttape/StePanel/actions/runs/45129625495),
  [release evidence 45132709532](https://github.com/cyberducttape/StePanel/actions/runs/45132709532)).
  The separate packaged Ubuntu 24.04 + Caddy + MariaDB install and WordPress
  recovery smoke on parent source `2e9e06e9` also passed: install and cleanup
  completed, one recovery-matrix iteration passed, and application-level
  recovery measured 4,398 ms ([run
  45129211602](https://github.com/cyberducttape/StePanel/actions/runs/45129211602),
  [report](docs/lab-results/2026-11-23-ubuntu-packaged-first-host-smoke-2e9e06e.md)).
  That snapshot run predates this final UI-only improvement and is not a tagged
  release or production certification.

## Fix a first-paint contrast failure found by hosted browser CI — 2026-11-23

- CI for `db39eb83` failed the seeded customer-panel axe check: the default
  light-theme “Add website” button was sampled mid-transition at 4.16:1, below
  WCAG AA's 4.5:1 requirement. The previous UI run on the parent source had
  passed; this failure was recovered from the Playwright artifact and is
  addressed in the follow-up source.
- Themed primary actions now skip the color tween during theme application and
  use a dedicated foreground token. Windows 95/3.1 use white text on navy;
  other palettes use their dark foreground token. Added a unit test that
  evaluates all ten themes plus light default mode and requires at least 4.5:1.
- `npm run test:unit` passed (20/20). Exact-source integration passed on
  `e7a48b75` ([run 45123113734](https://github.com/cyberducttape/StePanel/actions/runs/45123113734)),
  including the seeded browser accessibility job. Documentation
  ([45123113695](https://github.com/cyberducttape/StePanel/actions/runs/45123113695)),
  CodeQL ([45123113691](https://github.com/cyberducttape/StePanel/actions/runs/45123113691)),
  and release evidence ([45123348368](https://github.com/cyberducttape/StePanel/actions/runs/45123348368))
  also passed. The initial failure on `db39eb83` was fixed and remains visible
  in the evidence history.

## Verify full-size resumable customer uploads with bounded test memory — 2026-11-23

- The existing customer file manager accepts resumable uploads through 100 MiB
  in 4 MiB chunks, checks capacity before admission, scopes sessions to the
  authorized tenant/site, verifies SHA-256 before publishing, and uses the
  rooted store for final path confinement. Existing tests cover quota rejection,
  tenant concurrency, and refusal to overwrite or escape the site root.
- Strengthened the API-path regression to transfer the full 100 MiB limit,
  construct a fresh `App` after 12 chunks, resume from the durable session,
  and stream-hash the published file. The test now holds one 4 MiB chunk in
  memory instead of the 100 MiB input and output buffers. Added explicit
  traversal rejection at upload-session creation.
- `go test . -run '^TestSiteFilesResumableUploadPublishesVerifiedLargeFile$'`
  and `go test ./internal/sitefiles -run
  '^TestResumableUploadSurvivesManagerRestartAndPublishesVerifiedBytes$'`
  passed. `go test -race ./internal/sitefiles -count=1` passed, and full
  `make check` passed (root package 120.4s). Exact-source CI on `e7a48b75`
  passed full Go, race, recovery, ENOSPC, database integration, and browser
  checks ([run 45123113734](https://github.com/cyberducttape/StePanel/actions/runs/45123113734));
  docs, CodeQL, and release-evidence checks passed as well. The test
  reconstructs the app/manager over durable staging; it does not claim a
  physical power-loss or installed-host certification result.

## Reduce first-load work in the site lifecycle workspace — 2026-11-22

- Both site overview and guided lifecycle views use their recovery summary for
  the newest integrity-verified backup, avoiding a separate backup inventory
  scan (up to 500 entries in overview). Both views defer log reads until an
  operator requests them. The overview loads bounded web-server, PHP-FPM, and
  access-log samples together and marks the log state as untested beforehand.
- Browser regressions confirm backup/recovery failure remains visible, the
  500-entry inventory is not requested, and no overview logs are read before
  the request action. The 503 incident journey verifies that loaded access-log
  evidence is correlated with the host snapshot.
- `npm run test:unit` passed (19/19). The rebuilt embedded panel passed the
  complete Playwright suite: 33 passed, one expected skip; focused overview and
  lifecycle journeys also passed. `make check` passed on `ec452be7`; its exact-
  source hosted integration, UI E2E, documentation, CodeQL, and release-evidence
  workflows passed (integration run
  [45116873640](https://github.com/cyberducttape/StePanel/actions/runs/45116873640)).
  These are UI/workload and code-check results, not host certification.

## Defer empty-customer inventory work — 2026-11-23

- The customer landing page now uses its server-rendered site count to skip
  site-overview and backup-list reads for a new account with no sites. If the
  authoritative hosting response shows sites despite a zero render-time count,
  it loads the needed evidence as a fallback. The site grid is loaded only when
  the customer opens Websites (or follows a direct site route); customers no
  longer make the administrator-only suspension request.
- The owner browser journey now begins with a genuinely empty account, asserts
  zero site/backup/suspension inventory requests, then assigns sites and checks
  that the recovery evidence and grid load on demand. It also retains failed
  inventory retry, domain-gated WordPress provisioning, and editor/navigation
  race coverage.
- The focused customer E2E passed; the full rebuilt browser suite passed (33
  passed, one expected skip), frontend unit tests passed (19/19), and JavaScript
  syntax and diff checks passed. `make check`, release checks, documentation
  links, and documentation-reference validation all passed locally. Exact
  source `e7a48b75` passed integration ([run 45123113734](https://github.com/cyberducttape/StePanel/actions/runs/45123113734)),
  documentation, CodeQL, and release-evidence workflows. No host certification
  is implied.

# Production-readiness progress

## Verify customer setup flows on exact source — 2026-11-23

- The exact-source integration workflow passed on `07726007`, including Go
  tests and the seeded browser end-to-end/accessibility job
  ([45108095198](https://github.com/cyberducttape/StePanel/actions/runs/45108095198)).
  This verifies that customer WordPress setup requires the DNS ownership proof
  before collecting credentials and submitting creation, and that the
  current-password/MFA reauthentication flows remain covered in the same
  source snapshot.
- This closes hosted code/UI verification for those workflows. Installed-host
  support and production certification are separate gates and remain open.

## Fix EL 9 fresh-install package detection — 2026-11-23

- The six-host recovery run on source `0cadd0ab` uncovered four EL 9.9
  first-install failures. The installer required a nonexistent `php-curl`
  RPM, and its support-tier message misclassified version `9.9` as outside
  the `9` matrix. All four failed before any StePanel services or packages
  were changed.
- Confirmed in fresh Rocky and AlmaLinux 9 containers that `dnf list
  --available php-curl` fails, while `php-common` provides
  `/usr/lib64/php/modules/curl.so`; after installing `php-common`, PHP reports
  the curl extension enabled. Installer package selection now maps apt to
  `php-curl` and uses DNF's `php-curl` package when available, falling back
  to `php-common`; it verifies the PHP extension after installation. EL
  support-tier matching recognizes minor versions and asks
  operators to check exact-host evidence.
- `make check` passed, including `go vet ./...` and the full Go test suite
  (115.7 seconds for the root package). The final shell changes also passed
  `make shell-contract-check`, focused package/support-tier/preflight-order
  tests, shell syntax, and ShellCheck. Fresh Rocky and AlmaLinux package
  installs verified curl enabled. Exact-source integration
  ([45108095198](https://github.com/cyberducttape/StePanel/actions/runs/45108095198)),
  documentation ([45108095073](https://github.com/cyberducttape/StePanel/actions/runs/45108095073)),
  CodeQL ([45108095255](https://github.com/cyberducttape/StePanel/actions/runs/45108095255)),
  and release-evidence checks ([45110032312](https://github.com/cyberducttape/StePanel/actions/runs/45110032312))
  passed on `07726007`. The exact-source Ubuntu 24.04 + Caddy + MariaDB
  installed-host smoke passed ([45108095187](https://github.com/cyberducttape/StePanel/actions/runs/45108095187));
  WordPress database/HTTPS recovery measured 4,380 ms and one recovery-matrix
  iteration passed. Its scope and limits are recorded in
  [`the host report`](docs/lab-results/2026-11-23-ubuntu-packaged-first-host-smoke-07726007.md).
  Exact-source Rocky Linux 9 + Apache and AlmaLinux 9 + Apache installed-host
  reruns also passed ([45108134385](https://github.com/cyberducttape/StePanel/actions/runs/45108134385),
  [45108134199](https://github.com/cyberducttape/StePanel/actions/runs/45108134199));
  both installed cleanly using the `php-common` fallback and completed one
  WordPress recovery proof and one recovery-matrix iteration. Their measured
  recovery times and limitations are recorded in the
  [EL 9 report](docs/lab-results/2026-11-23-el9-first-install-phpcurl-fallback-07726007.md).
  This resolves the specific package-selection blocker on those tested images,
  not the repeated or physical-host certification requirements. The
  installation guide's platform table now distinguishes the three
  exact-source profile results from older evidence for the other web-server
  combinations.

## Exact-source checks for resumable uploads and setup recovery — 2026-11-23

- Commit `64bb74a4` is pushed to `main` with the requested commit author.
  `make check`, focused race tests, ShellCheck, and frontend unit tests passed.
- Exact-source hosted integration passed, including Go tests, race/recovery
  checks, and shell/install contracts
  ([run 45094688816](https://github.com/cyberducttape/StePanel/actions/runs/45094688816)).
  The seeded customer-panel E2E job passed in that workflow. Documentation
  ([45094688982](https://github.com/cyberducttape/StePanel/actions/runs/45094688982)),
  CodeQL ([45094688849](https://github.com/cyberducttape/StePanel/actions/runs/45094688849)),
  and release-evidence workflows passed. The exact-source Ubuntu 24.04
  installed-host install/recovery smoke is still running
  ([45094688912](https://github.com/cyberducttape/StePanel/actions/runs/45094688912));
  do not treat the installation gate as complete until it finishes.
- This is evidence for the current source checks, not completion of the broader
  production certification gates. The browser E2E could not run locally without
  seeded instance credentials, so the hosted seeded job is the browser evidence.

## Make guided binary publication recover after a hard stop — 2026-11-23

- The guided source installer serializes publication and records the previous
  executable set in a durable journal before replacing any binary. If SIGKILL
  or power loss interrupts publication, the next invocation restores the prior
  complete set before building or installing. Filesystem syncs bracket journal
  creation, each publication, and journal removal.
- Added forced-kill regressions after publishing `stepanel` and
  `stepanel-root`; a restart verifies all three prior executables are restored
  before the fake compiler runs, then checks the new set shares one build
  identity. An injected failure on the final rename also verifies rollback.
- Installer cancellation already reports that system services were untouched
  while naming the secured reusable settings path; the settings ownership
  contract test asserts this wording and rejects the old “Nothing was changed”
  claim.
- `stepanel setup` now recommends `scripts/install-guided.sh` for a source
  checkout, so generated instructions build matching binaries before install;
  direct `install.sh` commands are identified as appropriate only when those
  binaries are already built. Tests cover both instruction paths.
- Passed `scripts/test-install-guided.sh`,
  `scripts/test-install-guided-settings.sh`,
  `scripts/test-install-guided-preflight-order.sh`, and
  `make shell-contract-check`; ShellCheck passed for both changed installer
  scripts. Full `make check` passed, including `go vet ./...` and all Go tests
  (root package 120.7 seconds). Race tests passed for rootbroker, root broker
  command, and sitefiles. Frontend syntax and unit tests (19/19) passed for the
  resumable upload work. Playwright discovered 34 tests; customer E2E was not
  run because the disposable seeded instance credentials are not configured.
  Exact-source integration, CodeQL, documentation, and release-evidence checks
  passed for commit `2d3bebf5`; the package preflight started separately on
  that source. No install was run against the shared host.

## Print setup commands for the matching install context — 2026-11-23

- `stepanel setup` detects source checkouts and extracted release directories,
  then prints only the matching installer path. Commands use a quoted absolute
  directory inside a subshell, so copying them works even after changing the
  caller's current directory. Existing-settings guidance uses the same command
  selection.
- Added regressions for source and release layouts, including directory and
  settings paths with spaces and apostrophes.
- Focused setup tests and full `make check` passed locally; `git diff --check`
  passed. The exact-source integration, browser, and versioned package preflight
  results are tracked separately; the package's installed-host smoke is still
  running. No release was published.

## Aggregate first-install diagnostics — 2026-11-22

- The read-only host preflight now runs OS/package-manager, systemd, quota,
  and offsite-tool checks together. Each unmet prerequisite includes a repair
  instruction; the report ends with the exact recheck command. Any blocker
  still stops the guided build, and the installer repeats checks before host
  changes. Quota and verified-offsite requirements remain mandatory.
- Added an aggregation regression proving later checks still run after a
  failure, plus Makefile, CI shell-syntax, and ShellCheck coverage. The doctor
  contract, installer ordering contract, shell syntax, ShellCheck, and
  `make shell-contract-check` pass locally.
- Pushed commit `d77898ac` had a CI failure in the guided-installer shell
  contract: the new retry fixture inherited CI's `GOTOOLCHAIN=local` and
  unintentionally entered the bootstrap path without a download-log mock.
  The fixture now sets `GOTOOLCHAIN=auto` for its injected publish-failure and
  restart cases. Reproduction with CI's environment passes locally. The fix,
  doctor, and release-archive requirement were pushed as `5c0f842f`; exact-source
  integration, documentation, CodeQL, and installed-host CI are running.

## Require current credentials for customer credential changes — 2026-11-22

- Customer password changes and authenticator enrollment/replacement now
  require the current password. Accounts with MFA also require a fresh code
  from the existing authenticator; verification uses the existing replay
  protection. Credential verification is rate limited by client and account.
- Initial enrollment and rotation are identified separately in the audit log.
  The lost-factor path remains distinct: these endpoints cannot replace an
  authenticator without the currently enrolled factor.
- Added regression coverage for session-only password changes, missing or
  wrong current credentials, and successful password/MFA changes. Focused Go
  tests passed; frontend unit tests (19/19), JS syntax, and focused customer
  browser E2E (1/1) passed. `make check` passed, including Go vet and all Go
  package tests (root package 108.3 seconds). Full browser E2E passed (33,
  one expected skip). API artifact, release, documentation-link/reference,
  installer, and diff checks passed.
- Exact-source hosted CI on parent `0309011f` passed in
  [run 45083014080](https://github.com/cyberducttape/StePanel/actions/runs/45083014080).
  Hosted CI for the combined local changes is pending.

## Gate customer WordPress credentials on domain proof — 2026-11-22

- Customer WordPress setup now keeps the application title and credentials
  hidden until the customer completes required DNS TXT ownership verification.
  Copy actions are provided for the TXT record name and value; changing the
  site name or domain invalidates proof and hides the fields again. Backend
  validation remains mandatory.
- Browser regression coverage checks that creation is not submitted before
  proof, copy controls return the expected values, and changed domain details
  require a fresh claim and verification. Focused Playwright E2E passed (1/1,
  38.3 seconds); frontend unit tests passed (19/19); JavaScript syntax checks
  passed.
- Installer cancellation text now says no system services changed while
  saved setup settings were secured. A shell contract guards against the old
  inaccurate “Nothing was changed” message. Guided binary publication now
  restores the prior pair if the second executable rename fails; an injected
  failure test confirms the next run publishes both executables with one build
  identity.
- Exact-source Go/race/recovery CI for parent `0309011f` remains in
  [run 45083014080](https://github.com/cyberducttape/StePanel/actions/runs/45083014080).
  The UI E2E job passed. The newest local UI refinement has not had hosted CI.
  Installed-host smoke passed on the earlier setup commit in
  [run 45080767553](https://github.com/cyberducttape/StePanel/actions/runs/45080767553).
- This completes the customer WordPress UI gate only; credential
  reauthentication, upload workflow, doctor diagnostics and capacity
  certification remain open.

## Prevent a predictable WordPress domain-verification failure — 2026-11-22

- Tenant owners can now request a domain ownership TXT record, see the exact
  record name and token, and verify it from the WordPress creation form. The
  site creation API is not called before ownership succeeds. Changing the
  website name or domain discards the verified state and requires a fresh
  proof. Administrator-created sites retain the existing operator workflow.
- The preflight copy now distinguishes TXT ownership verification from public
  A/AAAA routing and firewall checks, which still require operator validation.
- Browser coverage passed locally: complete E2E suite (33 passed, one expected
  skip) and a focused rerun of the customer creation journey. Frontend unit
  tests (19) and JavaScript syntax checks passed. Hosted CI for this new change
  has not yet run; the earlier setup change remains in hosted race and
  installed-host checks. No host was modified and no release was published.

## Remove the rclone setup round trip — 2026-11-22

- First-time setup no longer requires an operator to exit the wizard, run
  `rclone config`, and restart. When rclone has no configured remote, the
  wizard offers to launch its interactive terminal UI after the exact host
  and stack support tier is reviewed, then checks that a remote was created
  and continues with the existing destination write/read/delete verification.
  Missing rclone and malformed existing configurations still fail early with
  repair guidance.
- The source installer preflight, README, and installation guide now match
  that behavior. Regression tests cover declining the prompt, configuring a
  remote only after support review, and accepting an unconfigured-but-installed
  rclone preflight state.
- Local validation passed: `go test ./internal/setup -count=1`, setup command
  tests, installer offsite and guided-preflight contract scripts, and full
  `make check` (including `go vet ./...` and `go test ./...`). Hosted
  exact-source CI has not yet run. No host was modified and no release was
  published.

## Make customer MFA enrollment self-service — 2026-11-22

- The account page can now generate a TOTP enrollment QR code and a copyable
  manual key for the signed-in customer. It enables MFA only after a valid
  authenticator code is submitted; the generated secret is not stored before
  verification. The QR/setup response uses `Cache-Control: no-store, private`.
- The native setup wizard now prints a terminal-scannable QR for the
  administrator's authenticator setup, keeping the grouped key and
  `otpauth://` link as fallbacks. The installation guide describes all three
  options. The setup package tests pass.
- Added a regression proving setup data is a valid PNG/otpauth payload, a wrong
  code does not change the saved seed, and a valid code completes enrollment.
  The customer-panel Playwright journey passed, including accessibility checks
  and successful cleanup of the displayed secret. Frontend unit tests (19),
  `make fmt-check api-check`, JavaScript syntax checks, and focused Go race
  tests passed. Full `make check` passed on the final tree, including
  `go vet ./...` and `GOMAXPROCS=2 go test -p 1 -timeout 10m ./...`.
- Exact-source CI passed on `00969432`: [integration](https://github.com/cyberducttape/StePanel/actions/runs/45077529892)
  (Go coverage, race detector, ENOSPC and recovery drills, database checks,
  container and deployment validation), [browser E2E/accessibility](https://github.com/cyberducttape/StePanel/actions/runs/45077529892),
  [documentation](https://github.com/cyberducttape/StePanel/actions/runs/45077529818),
  [CodeQL](https://github.com/cyberducttape/StePanel/actions/runs/45077529901),
  and [release evidence](https://github.com/cyberducttape/StePanel/actions/runs/45077701149).

## Verify the first-install wizard and packaged host path — 2026-11-22

- Exact-source integration CI passed on `220e9cab` ([run
  45071930248](https://github.com/cyberducttape/StePanel/actions/runs/45071930248)),
  including Go tests, race tests, real ENOSPC recovery, database restore
  interruption tests, static/security checks, container validation, and UI
  E2E. Documentation and CodeQL passed on documentation-only descendant
  `fedc617a` ([docs](https://github.com/cyberducttape/StePanel/actions/runs/45072808070),
  [CodeQL](https://github.com/cyberducttape/StePanel/actions/runs/45072808111)).
- The Ubuntu 24.04 + Caddy + MariaDB packaged install smoke passed separately
  on `a309055d`; its one-iteration host evidence is recorded in
  [`2026-11-22-ubuntu-packaged-first-host-smoke-a309055d.md`](docs/lab-results/2026-11-22-ubuntu-packaged-first-host-smoke-a309055d.md).
- This verifies the recommended Beta setup workflow, not a published stable
  install archive, repeated host certification, or production readiness.

## Check native-host blockers before building — 2026-11-22

- The one-command source installer now checks the detected support tier,
  systemd availability, quota readiness, and rclone configuration/remote
  before downloading the pinned Go compiler or building binaries. The native
  installer repeats host checks before mutation; the setup wizard then probes
  the selected offsite destination. Existing installs use the standard
  upgrade path. These checks avoid a wasted build on common first-run blockers.
- Corrected the README's native-install guidance: the guided flow stages the
  root rclone config itself; manually setting `RCLONE_CONFIG` is described only
  for unattended installs. This removes contradictory setup instructions.
- The source bootstrap now labels an existing installation's final handoff as
  an upgrade and explains that `sudo` covers both read-only checks and the
  privileged install. Its isolated bootstrap test asserts the upgrade wording.
- Added a shell contract for preflight ordering and included the new scripts in
  syntax checks. Focused contract and shell syntax checks pass locally; full
  `make shell-contract-check`, documentation-link/reference checks,
  `make release-check`, ShellCheck, and `git diff --check` passed locally for
  the initial preflight change. Hosted CI caught a missing download-log fixture
  in the existing-install regression; that was corrected and pushed, then the
  preflight was extended to catch absent rclone configuration before build.
  Exact-source integration CI passed on `a309055d`
  ([run 45069529444](https://github.com/cyberducttape/StePanel/actions/runs/45069529444)),
  including installer shell contracts, vet, all Go tests, race tests, recovery
  drills, real ENOSPC, MySQL/PostgreSQL restore checks, and UI E2E. Documentation
  and CodeQL passed on the code-equivalent `8050f805` commit ([docs
  run](https://github.com/cyberducttape/StePanel/actions/runs/45070146909),
  [CodeQL](https://github.com/cyberducttape/StePanel/actions/runs/45070146987)).
  The packaged Ubuntu 24.04 + Caddy + MariaDB install/recovery smoke
  ([run 45069529493](https://github.com/cyberducttape/StePanel/actions/runs/45069529493))
  passed on source `a309055d`: installation completed, installed WordPress
  HTTPS/database recovery measured 6.996 seconds, and one recovery-matrix
  iteration passed. The smoke host lacked project quotas; Git deployment was
  refused and the live site remained unchanged, proving fail-closed behavior
  but not quota enforcement. Evidence and limits are in
  [`2026-11-22-ubuntu-packaged-first-host-smoke-a309055d.md`](docs/lab-results/2026-11-22-ubuntu-packaged-first-host-smoke-a309055d.md).
  This is one disposable-host smoke, not production certification. No host was
  modified locally.

## Make quota preflight failures actionable — 2026-11-22

- Quota blockers now point to a focused installation-guide procedure. It
  starts with read-only mount inspection, explains the different ext4 and XFS
  quota options, covers `/var/www` and `/home`, and warns against blindly
  changing existing filesystem features. Added a contract for the diagnostic
  link. Technical details are checked against current Red Hat filesystem
  guidance.
- Focused quota preflight tests, documentation link/reference checks, and
  `git diff --check` pass locally. Hosted CI is pending.

## Fail fast on unsupported native hosts — 2026-11-22

- Integrated `install.sh --guided` checks for a running systemd manager and
  active user quotas before collecting setup answers, then retains the full
  pre-mutation recheck. This exposes hard host blockers before credential
  entry. Added ordering regressions to the systemd and quota preflight tests
  and documented the behavior.
- The already-installed guard still routes to the upgrade command before
  these checks; a regression protects that ordering. `make check`,
  `make release-check`, focused preflight tests, and `git diff --check` pass
  on `8b5e3e24`. The exact-source installed-host smoke is queued.

## Remove avoidable setup retry and correct wizard step guidance — 2026-11-22

- The Ubuntu native-install command sequence now installs and configures rclone
  before building StePanel. A new user no longer reaches the wizard's expected
  “remote required” exit after spending time on the toolchain build. Corrected
  the documented probe step to match the wizard's Step 3.
- Documentation link/reference checks and `git diff --check` pass. Hosted
  documentation CI is pending.

## Gate release packages on a fresh-host install proof — 2026-11-22

- The tag release workflow now calls the disposable Ubuntu 24.04 + Caddy +
  MariaDB package smoke. Publishing waits for installation completion and
  database-backed WordPress HTTPS recovery. Added a release-contract assertion
  and documented the boundary: one package smoke does not close production
  certification gates.
- `make check`, `make release-check`, and `git diff --check` pass locally,
  including `go vet ./...` and `GOMAXPROCS=2 go test -p 1 -timeout 10m ./...`.
  Exact-tag hosted workflow execution remains pending; no release tag was
  created.

## Reduce first-install stack choices — 2026-11-22

- The native wizard now offers one default **Recommended** profile (Caddy +
  MariaDB, automatic HTTPS) and a **Custom** path for individual component
  selection. Custom choices retain their exact host/stack support warning.
- Updated the installation guide to match the six-step wizard. Added transcript
  assertions for the recommended and custom flows.
- Verified: `go test ./internal/setup -count=1`, `make fmt-check`, and full
  `make check` (including shell contracts, `go vet`, and all Go packages).
  Exact-source hosted CI has not yet run for this change.

## Remove the extra installer-settings copy step — 2026-11-22

- `stepanel setup` now prints direct dry-run and install commands using the
  generated file path. The installer applies the same ownership, file-type,
  link-count, and privacy checks to every `--config` entry point, promotes an
  eligible invoking-user file to root ownership, then parses secrets.
- Updated manual setup documentation and the existing-file guidance. Added a
  contract asserting security promotion happens before parsing.
- Verified: setup Go tests; installer settings parser and ownership contracts;
  full `make shell-contract-check`; Bash syntax; ShellCheck at warning level
  (excluding pre-existing SC2154 in unrelated cleanup code); `git diff
  --check`; and `make check` (including `go vet ./...` and all Go packages).
  Exact-source hosted CI has not yet run for this change.

## Explain first-run host readiness failures — 2026-11-22

- The first-run checklist now names backup, import, job, and recovery storage
  checks, formats free and required capacity in GiB/MiB, and gives a safe
  remediation step. Other readiness details keep their original evidence but
  receive human-readable labels.
- Added a seeded browser regression using the operational-health response
  shape. The new case and the existing setup journey passed; frontend unit
  tests (19), `go build`, JavaScript syntax checks, and `git diff --check` also
  passed. Full seeded Chromium and exact-source CI are pending.

## Keep first-run operator view focused — 2026-11-22

- Grouped customer/database administration and migration/application forms into
  two initially collapsed, keyboard-accessible sections. The overview keeps
  readiness, the first-run checklist, site creation, host checks, and recent
  jobs in view; optional controls remain available from the sidebar and footer.
- Sidebar and direct hash navigation now open a collapsed section before
  scrolling to its requested destination. Theme colors and focus styling are
  applied to the new disclosures. Updated database-health browser tests to
  enter through the visible Databases navigation.
- Verification: full seeded Chromium suite passed (31 passed, 1 expected
  customer-context skip); `npm run test:unit` passed (19 tests); `go build`
  passed; JavaScript syntax checks and `git diff --check` passed. Captured and
  reviewed desktop and mobile overview screenshots. Exact-source hosted CI is
  pending; no broader installer or production-readiness gate is implied by
  this UI change.

## Simplify first-run administrator dashboard — 2026-11-22

- The administrator first-run dashboard no longer expands a long list of
  unavailable capabilities beneath the setup checklist. The Platform
  operations disclosure shows the live unavailable/setup-needed count and
  retains the detailed reasons on demand. Infrastructure navigation opens it
  directly; service inventory remains visible.
- Added a browser regression for collapsed initial state and navigation
  expansion. `npm run test:unit` (19 tests), JavaScript syntax checks, and
  `git diff --check` passed locally. A local seeded Chromium run passed both
  the overview axe audit and the new disclosure/navigation test. Its first
  hosted run exposed insufficient contrast in the new subtitle; the color was
  darkened and rechecked.
- Exact-source CI on `665f3df4` passed the full Go, race, recovery, ENOSPC,
  database-restore, container, and browser accessibility suites:
  [run 45049477424](https://github.com/cyberducttape/StePanel/actions/runs/45049477424).
  Documentation passed on the code-equivalent parent and CodeQL passed on
  `665f3df4`. The work is committed and pushed to `main`.

## Verify packaged first install and WordPress recovery on current source — 2026-11-22

- Ran the disposable installed-host workflow against exact source
  `6af93e88`: [run 45037318148](https://github.com/cyberducttape/StePanel/actions/runs/45037318148).
  The GoReleaser archive was validated and installed on Ubuntu 24.04 + Caddy +
  MariaDB; installation and cleanup both completed.
- The installed WordPress HTTPS/database recovery proof passed with measured
  RTO 4.259 seconds. One full recovery-matrix iteration passed, including
  interrupted cPanel import, backup, restore, and termination workflows.
- The container lacked project quotas. Git deployment refused to proceed and
  the live site remained unchanged. This is fail-closed evidence, not quota
  enforcement evidence. This single disposable-container run does not establish
  repeated certification, public DNS/TLS, external offsite restoration, or
  physical power-loss recovery. See
  [`lab-results/2026-11-22-ubuntu-packaged-first-host-smoke-6af93e8.md`](docs/lab-results/2026-11-22-ubuntu-packaged-first-host-smoke-6af93e8.md).

## Show the selected platform's support tier during guided setup — 2026-11-22

- After selecting a web server and database, setup now calls the same
  `install-support-tier.sh` classifier used by the installer; the script is
  embedded so setup works from source, a release archive, or a symlinked
  executable without looking for a helper in the current directory. It displays
  the exact OS/stack evidence and requires explicit confirmation when the
  tuple is outside the installed-host smoke matrix. This occurs before offsite
  storage probing, administrator credentials, or writing the settings file;
  installer preflight still repeats the classification before host changes.
- Added regressions for unsupported-platform confirmation ordering and the
  real wizard's use of the installer classifier. The first root-package run
  exposed tests inheriting the host's Ubuntu 26.04 support tier; the setup test
  fake now provides a deterministic Ubuntu 24.04 profile instead.
- The first hosted integration attempt found one stale test assertion that
  rejected the classifier's valid “Recommended Beta profile” label. Updated
  the assertion to require the selected stack and Beta classification; focused
  and full local Go tests now pass. `go vet ./...`,
  `make shell-contract-check`, and `make release-check` also pass.
- Exact-source integration CI on `59bace77` passed, including Go tests,
  coverage floors, race tests, recovery and ENOSPC drills, MySQL and PostgreSQL
  restore checks, container validation, and browser E2E
  ([45035144650](https://github.com/cyberducttape/StePanel/actions/runs/45035144650)).
  CodeQL [45035144648](https://github.com/cyberducttape/StePanel/actions/runs/45035144648)
  and release evidence
  [45035334625](https://github.com/cyberducttape/StePanel/actions/runs/45035334625)
  also passed on that commit.
- The operator sees the exact support decision earlier; the project still has
  no published stable fresh-install archive and production host certification
  remains open.

## Gate release publication on artifact verification — 2026-11-22

- The tagged-release workflow previously published GoReleaser assets before
  generating exact-source evidence and an SBOM or validating the archives.
  Added a `release --skip=publish` preflight that builds the archives, creates
  source-bound evidence and an SBOM, and verifies all artifacts before any
  release, container, or provenance publication step. The final published
  distribution is still checked afterward.
- Added a release-order contract to `make release-check` so later workflow
  edits cannot silently move verification behind publication.
- `bash -n` on the changed shell scripts, the new publication-order contract,
  `make release-check`, and `git diff --check` all pass locally. Exact-source
  integration CI [45030061090](https://github.com/cyberducttape/StePanel/actions/runs/45030061090), documentation [45030061075](https://github.com/cyberducttape/StePanel/actions/runs/45030061075), CodeQL [45030061024](https://github.com/cyberducttape/StePanel/actions/runs/45030061024), and release-evidence workflows passed for `01d4a2d5`.
- Ran the pinned GoReleaser v2.17.1 preflight command in an isolated checkout
  with a local-only test tag; both Linux archives and checksums were built
  successfully with publication skipped.
- No tag or release was created. The broader first-install production gates
  remain open, including a supported fresh-install release and repeated host
  certification.

## Run first-install contracts in push integration CI — 2026-11-22

- The push integration workflow previously syntax-checked the guided installer
  scripts but did not execute their contract tests. It now runs
  `make shell-contract-check`, covering the guided Go bootstrap, loopback
  evaluation, installer settings parser and first-login instructions. The
  release check also requires this CI step to remain present.
- The first exact-source run failed before Go tests because its global
  `GOTOOLCHAIN=local` setting leaked into two harness cases that intended to
  exercise an already-installed compiler. The guided-bootstrap harness now
  explicitly selects `auto` for that case, and the evaluation harness does the
  same. The separate `local` bootstrap case remains covered explicitly.
- `GOTOOLCHAIN=local GOMAXPROCS=2 GOFLAGS=-p=1 make shell-contract-check`,
  `make release-check`, and `git diff --check` pass locally. On exact source
  `a6dfa99a`, the full integration workflow passed in
  [CI run 45027692263](https://github.com/cyberducttape/StePanel/actions/runs/45027692263),
  including the installer contract step, Go vet/tests, race tests, recovery
  drills, real ENOSPC checks, MySQL/PostgreSQL restore tests, container checks,
  and deployment-manifest validation. The browser suite passed in that run;
  documentation and CodeQL passed on code-equivalent documentation-only
  descendants. The earlier failed harness run is not counted as passing
  evidence.

## Refresh the recommended-profile installed-host evidence — 2026-11-22

- Reviewed the uploaded artifact from the Ubuntu 24.04 + Caddy + MariaDB
  packaged snapshot smoke on `b901b258`. Installation completed, the
  database-backed WordPress HTTPS recovery proof measured 4.490 seconds, and
  one recovery-matrix iteration passed. The source runtime/installer tree is
  unchanged through `a6dfa99a`.
- Recorded the result and limits in
  `docs/lab-results/2026-11-22-ubuntu-packaged-first-host-smoke-b901b25.md` and
  refreshed the installation matrix and production-gate evidence pointer. This
  was a disposable container in lab mode: quota enforcement was skipped, HTTPS
  used local trust, and this is one iteration rather than certification.
- Documentation links/references, API artifact check, release check, and
  `git diff --check` pass locally.

## Correct the installed-host smoke coverage claim — 2026-11-22

- The plan said every source push ran the installed-host smoke. The workflow
  actually uses path filters, so docs-only and unrelated source pushes do not
  trigger it. The plan now states the trigger scope and distinguishes the
  packaged-snapshot host smoke from the source-bootstrap path, which still
  lacks an installed-host execution.
- `make release-check` and `git diff --check` pass locally. The change does not
  treat the active Ubuntu host run
  [45025566462](https://github.com/cyberducttape/StePanel/actions/runs/45025566462)
  as evidence for `scripts/install-guided.sh`; that workflow runs the packaged
  snapshot.

## Verify the account-owner first-run browser journey — 2026-11-22

- The `ui-e2e` job passed in exact-source integration run
  [45025708568](https://github.com/cyberducttape/StePanel/actions/runs/45025708568)
  on `86f17fd6`. Its account-owner journey checks first-login onboarding,
  unavailable-versus-empty inventory, retry, WordPress form initialization,
  suggested site names, and captures uncaught page errors. It also exercises
  delayed file reads and listings while switching site/folder context, then
  verifies that stale content is not written to another site.
- This verifies the browser behavior on that source; the Go race suite for
  the same run remains in progress, and the installed-host smoke
  [45025566462](https://github.com/cyberducttape/StePanel/actions/runs/45025566462)
  has not completed yet.

## Align the feature matrix with the customer file manager — 2026-11-22

- Corrected `docs/FEATURES.md`: customer accounts have the bounded beta file
  manager for browse/edit, file transfer, directory creation, rename, and
  deletion. The document now names permission editing and bulk transfer as
  gaps instead of calling the shipped file manager unavailable.
- Added a release contract that fails if the matrix reintroduces the stale
  “Customer-facing file manager” unfinished claim or omits the shipped scope.
  `make release-check` and `git diff --check` pass locally. Documentation CI
  [45025742840](https://github.com/cyberducttape/StePanel/actions/runs/45025742840),
  CodeQL [45025742944](https://github.com/cyberducttape/StePanel/actions/runs/45025742944),
  and release-evidence checks passed on `4488c80d`. Integration CI
  [45025708568](https://github.com/cyberducttape/StePanel/actions/runs/45025708568)
  is still running on `86f17fd6`; the only later change is this progress
  record. The current-source Ubuntu installed-host run
  [45025566462](https://github.com/cyberducttape/StePanel/actions/runs/45025566462)
  is also still running its install-and-recovery smoke on `b901b258`.

## Verify production file-manager downloads on an installed host — 2026-11-22

- The disposable Ubuntu installation smoke passed the production
  `stepanel-filectl` download path on source `55c1421a` in
  [run 45017173718](https://github.com/cyberducttape/StePanel/actions/runs/45017173718).
  It streamed a file larger than 2 MiB and compared the framed output byte for
  byte; it also checked the listing cap under a 10,000-entry directory,
  conditional writes, traversal rejection, and symlink-swap resistance.
- `git diff 55c1421a..d9456c58 -- site_files.go internal/rootbroker/files.go
  deploy/integrations/stepanel-filectl deploy/lab/filectl-smoke.sh` is empty,
  so this installed-host evidence applies to the current implementation of
  those components. This is one disposable-host run, not repeated
  certification. Current-source integration CI run
  [45024690451](https://github.com/cyberducttape/StePanel/actions/runs/45024690451)
  is still in progress; do not count it as passed yet.

## Bootstrap the pinned Go compiler for first-time source setup — 2026-11-22

- `scripts/install-guided.sh` no longer stops and asks a new operator to
  install Go when the compiler is missing, too old, cannot report a version,
  or `GOTOOLCHAIN=local` is set. On Linux amd64/arm64 it downloads the exact
  Go 1.26.11 archive pinned by `go.mod` into its temporary build directory,
  checks its SHA-256 before extraction, verifies the extracted compiler
  version, builds both binaries as the invoking user, and removes the toolchain
  with the build directory. No host package is installed or modified.
- README and installation instructions now show the compiler-free path and
  its small host prerequisites. This remains a source-based Beta workflow;
  there is still no supported fresh-install release archive.
- Regression contracts cover missing and old Go, `GOTOOLCHAIN=local`, normal
  build-before-sudo behavior, rejected options, and checksum failure before
  extraction or elevation. `bash scripts/test-install-guided.sh`,
  `make shell-contract-check`, `make release-check`, ShellCheck on the changed
  bootstrap scripts, the 93-document reference check, documentation links, and
  `git diff --check` passed. A clean temporary checkout then exercised the
  actual Go 1.26.11 download and SHA-256 verification, built both binaries,
  confirmed the temporary toolchain was removed, and reached a mocked sudo
  handoff. No system services were changed. Exact-source Documentation,
  CodeQL, and release-evidence workflows passed; integration run
  [45020762860](https://github.com/cyberducttape/StePanel/actions/runs/45020762860)
  is still running its full race/recovery sequence at the time of this entry.
  The Go suite was not rerun locally because this change is shell/docs-only.
  A real installed-host execution of the source-bootstrap path remains open;
  the packaged-host smoke does not execute this script.
- Follow-up: removed the duplicated Go version by reading the pin from
  `go.mod`. `make release-check` now requires checksum entries for that exact
  version on both supported architectures, and the contract test confirms an
  unsupported future pin fails before build or sudo. After that change, a
  clean temporary checkout of the current source diff repeated the real
  download, hash check, both builds, temp cleanup, and mocked installer
  handoff successfully.
- The real-download fallback now prints its pinned version/architecture and
  curl progress while downloading, so the initial compiler fetch has visible
  feedback. The bootstrap contract checks for the progress-bar option; focused
  contract, release, ShellCheck, and diff checks pass.
- Corrected the local-preview path to use the same shared
  `scripts/go-toolchain.sh`
  helper as native setup. `make evaluate` now works with no installed Go
  command; README distinguishes this from `make check`/`go run`, which still
  require a Go installation. The end-to-end contract runs the Make target.
  From a clean checkout with `GO` pointing to a nonexistent path, I ran the
  real pinned-toolchain download/hash check and preview build, observed HTTP
  200, confirmed `ss` showed only `127.0.0.1:8080`, stopped it with Ctrl-C,
  and verified the temporary toolchain/build directory was gone. No host
  services were installed or changed. This is local evaluation evidence, not
  native host installation or production evidence.

## Verify exact-source install and integration after rclone config staging — 2026-11-22

- Integration CI [45017173779](https://github.com/cyberducttape/StePanel/actions/runs/45017173779)
  passed on source `55c1421a`. It completed formatting, release checks, vet,
  full Go tests, race tests, recovery drills, real tmpfs ENOSPC recovery,
  authenticated startup and mixed-load checks, database restore drills,
  browser E2E, static analysis, container validation, and deployment manifest
  checks.
- The customer-panel browser job passed, including account-owner website
  creation initialization, uncaught JavaScript error checks, stale-list
  navigation, and delayed file-read/site-switch protection.
- The exact-source Ubuntu 24.04 + Caddy + MariaDB installation smoke
  [45017173718](https://github.com/cyberducttape/StePanel/actions/runs/45017173718)
  also passed. It verified default root config discovery, private source-file
  preservation, staged `root:stepanel` mode `0640`, remote listing as the
  service account, and the required-offsite `/readyz` probe. The same run
  passed WordPress recovery over its disposable HTTPS trust setup in 4.333 s.
  Details and limits are recorded in the [host report](docs/lab-results/2026-11-22-ubuntu-rclone-staging-smoke-55c1421a.md).
- The smoke used a local rclone remote and one disposable-container repetition.
  It does not establish external-provider recovery, public DNS/TLS, physical
  power-loss durability, quota/capacity certification, or production readiness.

## Stage rclone credentials for the service account — 2026-11-22

- The guided installer runs as root and commonly discovers the private config
  under `/root/.config/rclone`. That file is not readable by the unprivileged
  StePanel service. The installer now resolves and validates the source before
  host mutation, snapshots `/etc/stepanel/rclone.conf` in its rollback
  transaction, and stages the config as `root:stepanel` mode `0640` before
  writing the runtime environment. The original config remains untouched.
- The installer checks the staged config with `rclone listremotes` as the
  service account. The installed-host regression fixture now starts from a
  realistic root-owned `0600` config and checks readability, mode, ownership,
  remote loading, and source preservation. `setupHost.RcloneConfigFile()` and
  the installer fallback now preserve config paths containing spaces.
- Focused setup Go tests, settings/bootstrap contracts, shell syntax,
  ShellCheck, 93-document source-reference checks, documentation links, and
  `git diff --check` passed locally. Exact-source integration and installed-host
  smoke subsequently passed on `55c1421a`; see the current-source evidence
  section above. The host result is one disposable-container run and does not
  close the broader production certification gates.

## Keep local-evaluation failure guidance literal — 2026-11-22

- Fixed `scripts/evaluate.sh` so its advice to run `make evaluate` is printed
  literally. Previously, the backticks inside a double-quoted message invoked
  command substitution, producing a confusing extra `make` error when the
  binary was missing (and on the root-user refusal path).
- Extended `scripts/test-evaluation-entrypoint.sh` with a fake `make` executable
  and a missing-binary case. It verifies the recovery instruction is shown
  and the executable is never invoked. `bash -n`, the focused contract test,
  ShellCheck, and `git diff --check` pass.
- Ran the exact documented `make evaluate` command from a clean source archive
  of `5e23f579`, isolated under `/tmp` so the checkout's existing `data/`
  stayed untouched. It built the panel, served HTTP 200, and `ss` confirmed
  the listener was `127.0.0.1:8080`; the process and temporary state were
  removed after the probe.

## Verify first-install settings handoff and parser safety — 2026-11-22

- The manual `stepanel setup` flow prints a copy command that installs its
  user-owned settings file as root-owned mode 0600 at
  `/etc/ste-panel-install.env`; `docs/INSTALLATION.md` documents that same
  sequence. The installer requires a root-owned, private input because it
  contains credentials. This resolves the documented-workflow ownership
  mismatch without asking users to run the setup wizard as root.
- `deploy/lib/install-env-file.sh` rejects unterminated quoted values,
  unsupported escapes, and trailing characters. `scripts/test-install-env-file.sh`
  contains regression cases for truncated and trailing values, and
  `setup_test.go` checks that setup prints the root-copy and installer steps.
- Local verification on Go 1.26.11: focused setup Go tests,
  `scripts/test-install-env-file.sh`, `scripts/test-install-guided.sh`, and
  `make release-check` passed. The source-bootstrap contract also passed in
  exact-source CI run
  [45012500672](https://github.com/cyberducttape/StePanel/actions/runs/45012500672).
  This does not substitute for a full current-source installed-host run of the
  source bootstrap.

## Explain source-install compiler failures before building — 2026-11-22

- `scripts/install-guided.sh` now checks that the installed Go command reports
  version 1.21 or newer before starting either build. Missing and too-old
  compiler errors include the exact recommended Ubuntu 24.04 Git/Go install
  command and link to the supported platform/prerequisite guide; neither case
  reaches build or `sudo`.
- Extended the bootstrap contract test to cover missing Go and Go 1.20, in
  addition to the successful build-before-sudo and unsupported-flag cases.
  `bash scripts/test-install-guided.sh`, full `make shell-contract-check`,
  shell syntax, ShellCheck, and documentation checks pass. Exact-source CI
  [45012500672](https://github.com/cyberducttape/StePanel/actions/runs/45012500672)
  passed on `a3cbb37a`, including Go tests, race tests, ENOSPC and database
  restore drills, and browser E2E; Documentation
  [45012500720](https://github.com/cyberducttape/StePanel/actions/runs/45012500720)
  and CodeQL
  [45012500763](https://github.com/cyberducttape/StePanel/actions/runs/45012500763)
  passed. Exact-source report
  [45014390695](https://github.com/cyberducttape/StePanel/actions/runs/45014390695)
  records three checks passed and six incomplete; the packaged-host smoke is
  not code-equivalent: it passed on `b2e95a3a`, before the bootstrap script
  and its test changed on `a3cbb37a`. The GoReleaser host smoke does not package
  or execute `scripts/install-guided.sh`, so it provides no runtime evidence
  for that source-bootstrap path. The bootstrap contract test did pass in the
  exact-source integration run; no installed-host smoke has been run for the
  changed bootstrap script.
- Copyable README and installation commands now use shallow Git clones for
  development, local evaluation, and the native source bootstrap. The source
  reference/link checks (93 documents), `make release-check`, and
  `git diff --check` pass locally; hosted Documentation and CodeQL for this
  docs-only update are pending.

## Verify the exact-source Ubuntu packaged install — 2026-11-22

- Installation smoke [45009421543](https://github.com/cyberducttape/StePanel/actions/runs/45009421543)
  passed on source `b2e95a3a749b5e0d4b7aa6a6015ea930000516e4`. The workflow
  built and extracted the GoReleaser snapshot, installed it on a disposable
  Ubuntu 24.04 + Caddy + MariaDB systemd container, and reported
  `post_install_status=complete`.
- The installed workflow provisioned WordPress, created and restored a backup,
  imported its database, and served the database-backed HTTPS canary. The
  application recovery proof measured 7,565 ms. The log also records database
  and broker outage recovery and one recovery-matrix iteration. Integration CI
  passed on the same exact source at
  [45008851534](https://github.com/cyberducttape/StePanel/actions/runs/45008851534).
- The reviewed evidence and limitations are recorded in
  [`2026-11-22-ubuntu-packaged-first-host-smoke-b2e95a3.md`](docs/lab-results/2026-11-22-ubuntu-packaged-first-host-smoke-b2e95a3.md).
  This is one disposable-container pass, not repeated certification; public
  DNS/TLS issuance, physical power loss, broad ENOSPC, quota enforcement,
  certified capacity, and a tagged release archive remain unproven. Production
  remains NO-GO.

## Make readiness diagnostics readable from the CLI — 2026-11-22

- `stepanelctl doctor` now prints a concise per-check report with result,
  diagnostic message, and remediation. `--json` preserves machine-readable
  output. Both modes return nonzero for critical/not-ready reports so scripts
  can gate on the result while operators still receive the report; unknown
  status values fail closed.
- Updated README, API guide, and code organization docs to describe the CLI's
  state-changing workflows accurately and explain the doctor output modes.
- Regression tests exercise the actual SDK HTTP request, human/JSON output,
  readiness exit policy, and check rendering. `go test ./cmd/stepanelctl`,
  `go test -race ./cmd/stepanelctl`, `go vet ./cmd/stepanelctl`, and
  `git diff --check` pass. Exact-source integration CI
  [45008851534](https://github.com/cyberducttape/StePanel/actions/runs/45008851534),
  Documentation CI [45008851571](https://github.com/cyberducttape/StePanel/actions/runs/45008851571),
  and CodeQL [45008851596](https://github.com/cyberducttape/StePanel/actions/runs/45008851596)
  passed on `b2e95a3a`. The exact-source Ubuntu packaged-host install and
  recovery smoke [45009421543](https://github.com/cyberducttape/StePanel/actions/runs/45009421543)
  is still in progress; do not count it as installed-host evidence yet.

## Put the first-install decision and restore status up front — 2026-11-22

- The README start table now separates local preview, disposable/staging
  native Beta installation, and customer production. It names the recommended
  Ubuntu 24.04 + Caddy + MariaDB profile and links production readers directly
  to the release gates instead of presenting Beta as an ordinary fresh install.
- The README and installation guide now state the native bootstrap's Git/Go
  prerequisites up front and provide copyable Ubuntu 24.04 package commands.
  `make release-check`, the 93-document source-reference check, documentation
  link checking, and `git diff --check` pass locally. Documentation CI and
  CodeQL for this docs-only source `cc9b4e20` are running; the exact-source
  Ubuntu host smoke for code-equivalent source `b2e95a3a` is still active.
- The installation guide now starts with three direct paths: loopback preview,
  disposable/staging Operator Beta, or stop before customer production. It
  states the preview and source-build prerequisites, the recommended Ubuntu
  24.04 + Caddy + MariaDB profile, and the lack of a supported fresh-install
  stable archive before the lengthy platform matrix.
- Corrected the customer restore-to-staging guide and OpenAPI response text:
  HTTP 202 means the durable job was queued. Operators should follow the
  returned `status_url` and use staging only after the job reaches `completed`.
- `python3 scripts/check-docs-references.py` passed (93 documents),
  `bash scripts/check-docs-links.sh docs` passed, and `git diff --check` passed.
  On exact source `23c74dc8`, Documentation CI
  [45011269994](https://github.com/cyberducttape/StePanel/actions/runs/45011269994)
  and CodeQL
  [45011270018](https://github.com/cyberducttape/StePanel/actions/runs/45011270018)
  passed. Generated release evidence
  [45011460791](https://github.com/cyberducttape/StePanel/actions/runs/45011460791)
  records 3 checks passed and 6 incomplete; the exact-source packaged Ubuntu
  install and recovery smoke
  [45009421543](https://github.com/cyberducttape/StePanel/actions/runs/45009421543)
  is still running and is not yet evidence of host installation success.
- This improves wayfinding, but does not eliminate the source checkout/toolchain
  prerequisite or substitute for a tagged archive passing fresh-host install
  gates. Production remains NO-GO.

## Explain customer file-transfer limits before use — 2026-11-22

- The customer Files view now states the separate limits: 2 MiB for editing,
  4 MiB for upload, and streamed downloads up to 40 GiB. It directs customers
  to SFTP only for transfers beyond those limits. The workflow guide and
  roadmap now describe the same behavior.
- Added an account-owner browser assertion for the visible limits. The full
  disposable Chromium suite passed: 29 passed, 1 skipped, including customer
  onboarding, website creation, file-manager cross-site/edit races, and
  accessibility checks.
- `make build-panel`, Playwright test discovery, JavaScript syntax, docs link
  and reference checks passed. Installed-host file-helper certification
  remains pending.

## Verify first-site ownership and file-operation recovery — 2026-11-22

- Confirmed the setup-file ownership and malformed-quote findings are already
  fixed: guided setup promotes its generated config to root:root mode 0600,
  while the manual path prints the safe private-copy command. The installer
  rejects unterminated quotes, trailing characters, unsupported escapes, and
  dangling escapes. `scripts/test-install-env-file.sh` and
  `scripts/test-install-guided.sh` pass.
- Verified that expired domain claims cannot be revived by another tenant's
  site creation: durable claim updates require the captured tenant and token
  generation; pruning is bounded and preserves confirmed claims. Focused
  domain-claim tests pass.
- Verified local file rename preserves a destination created at publication
  time, returning a conflict while leaving source and destination intact. The
  focused `internal/sitefiles` race regression passes.
- Hosted integration CI [45002811283](https://github.com/cyberducttape/StePanel/actions/runs/45002811283)
  passed on `94fbf293`, including Go, race, recovery, and browser checks. The
  corresponding M0ah–M0ak plan statuses now cite that evidence.

## Refresh authoritative first-install evidence — 2026-11-22

- Updated `docs/V1_PRODUCTION_GATES.md` to make the latest exact-source Ubuntu
  24.04 + Caddy + MariaDB installed-host smoke easy to find. Run
  [45002811271](https://github.com/cyberducttape/StePanel/actions/runs/45002811271)
  passed on `94fbf293`; the installer completed optional `spamd.service`
  handling and the database-backed WordPress HTTPS recovery proof measured
  4.422 seconds. One disposable-host iteration is not repeated certification;
  the release remains NO-GO with the documented host, power-loss, quota,
  capacity, and tagged-archive evidence outstanding.
- Local release metadata, documentation links, source-reference checks, and
  `git diff --check` passed. Exact-source Documentation and generated release
  evidence workflows passed on `8a280372`; CodeQL is running on that docs-only
  commit.

## Correct Ubuntu's optional SpamAssassin service name — 2026-11-22

- The passing installed-host log for run [44998862460](https://github.com/cyberducttape/StePanel/actions/runs/44998862460) exposed `systemctl disable --now spamassassin` failing because Ubuntu 24.04 ships `spamd.service`. Canonical's [Ubuntu 24.04 package file list](https://packages.ubuntu.com/noble/all/spamd/filelist) confirms the unit path; Debian's [Bookworm `spamd` package](https://packages.debian.org/bookworm/spamd) also provides that daemon as a separate package.
- Changed the installer to select and manage `spamd` consistently, and changed Debian/Ubuntu optional-mail preflight and installation to require the `spamd` daemon package. Updated the package-preflight regression contract.
- The exact-source Ubuntu installed-host run [45002811271](https://github.com/cyberducttape/StePanel/actions/runs/45002811271) installed `spamd`, disabled `spamd.service`, and reported `post_install_status=complete`; the full log shows no pending mail-service action. WordPress HTTPS recovery proof passed with a measured 4,422 ms RTO, and one recovery-matrix iteration passed. See `docs/lab-results/2026-11-22-ubuntu-spamd-service-smoke-94fbf293.md`.
- Local `make check`, `make release-check`, documentation checks, and the package-preflight contract pass. Exact-source CI [45002811283](https://github.com/cyberducttape/StePanel/actions/runs/45002811283), including race and recovery tests, passed. This is one disposable-container run and does not meet repeated certification or production readiness.
- Tracked as M0ad in `DEVELOPMENT_PLAN.md`.

## Repeat the current packaged Ubuntu first-install evidence — 2026-11-22

- Installed-host run [44998862460](https://github.com/cyberducttape/StePanel/actions/runs/44998862460) passed on exact source `5d87e6e86c098f467ee92b9e9992231c07121216`. It built and extracted a GoReleaser snapshot, installed it on disposable Ubuntu 24.04 + Caddy + MariaDB, and completed WordPress creation, HTTPS/database application recovery proof, database and broker outage recovery, and one recovery-matrix iteration.
- WordPress restore proof measured 4,627 ms. The diagnostic log is retained in the workflow artifact; a reproducible summary and limits are recorded in `docs/lab-results/2026-11-22-ubuntu-package-first-host-smoke-5d87e6e.md` and linked from the support matrix.
- The host fixture reported a non-blocking pending attempt to disable absent `spamassassin.service`; the installation completed and core configured services were verified.
- This was one disposable container run from a snapshot archive. It does not satisfy repeated certification, test the published tagged archive, or prove physical power-loss, broad ENOSPC, quota, or capacity guarantees.

## Remove the known-broken fresh-install release recipe — 2026-11-22

- Checked the current GitHub release list: `v0.7.0` is the latest stable tag
  and `0.8` is an unsupported prerelease. The compatibility record documents
  that v0.7.0 cannot fresh-install on current Ubuntu 24.04.
- Removed the v0.7.0 fresh-install commands from README and the installation
  guide. New users now see separate paths for loopback evaluation, current-
  source Beta staging, and legacy upgrade/rollback procedures, plus an
  explicit statement that no published stable archive currently supports
  fresh installation on Ubuntu 24.04.
- Changed the README's stack summary to state the recommended profile and link
  to the Beta/experimental/unsupported platform matrix, instead of implying
  that every implemented adapter has equal certification.
- Updated the release contract to reject a return of the known-broken fresh
  install recipe while retaining the actual v0.7 archive command in its
  upgrade guide. Updated the installation-doc contract test to require the
  guided wizard's verified MFA and generated-key explanation. `make check`,
  `make release-check`, the documentation-link check, and the 93-document
  reference check pass locally.
- Exact-source hosted CI is pending. Installed-host smoke remains in progress
  for the prior code commit; these current changes affect documentation,
  release-contract checks, and their documentation test only.
- Tracked as M0ac in `DEVELOPMENT_PLAN.md`; it does not make StePanel
  production-ready or authorize a release.

## Stream large customer file downloads — 2026-11-22

- Replaced the download path's 2 MiB in-memory JSON read with bounded
  descriptor-based streaming through the local store and root broker. The
  privileged helper enforces the 40 GiB cap and streams only from a regular
  file opened beneath the site root without following symlinks.
- Added separate two-per-tenant/eight-per-host download admission, a
  size-aware overall deadline, per-write stall bounds, and safe attachment
  headers. Text editing remains capped at 2 MiB.
- Regression evidence: large HTTP download preserves exact bytes and declared
  length; broker socket framing round-trip passes; download timeout and
  concurrency bounds pass. `make check` passed, including `go vet ./...`, the
  full serialized Go suite (root package 119.0 s), and repository contract
  scripts. `make release-check`, `make build`, helper shell syntax, and
  `git diff --check` passed. Installed-host file helper smoke and hosted
  exact-source CI remain pending.
- Tracked as M0ab in `DEVELOPMENT_PLAN.md`; production readiness remains
  **NO-GO** pending the documented host certification gates.

## Retry customer file listings after transient failures — 2026-11-22

- A folder-listing failure now releases the file manager's loaded latch. The
  error remains visible, and entering Files again retries the current path.
- Added a seeded customer-panel browser regression: the first listing returns
  HTTP 503, the customer leaves and returns to Files, and the retry succeeds.
- `make build-panel` and the focused Chromium customer-panel/accessibility
  journey passed (1 test). Exact-source hosted CI is pending. File downloads
  now stream above the editor's 2 MiB read limit; see M0ab above.

## Correct setup retry instructions for an existing settings file — 2026-11-22

- Fixed `stepanel setup` so an existing user-owned settings file is not
  mistakenly suggested as direct input to the root installer. The error now
  prints a shell-quoted `sudo install -o root -g root -m 0600` copy command,
  then uses the installer's canonical root-owned path.
- Added a regression test for the exact recovery command, shell quoting,
  `--force` guidance, and preservation of the existing file.
- Focused setup tests and full `make check` passed, including API artifact,
  installer contract, `go vet ./...`, and all Go package tests.
- Exact-source hosted integration CI [44993864711](https://github.com/cyberducttape/StePanel/actions/runs/44993864711), CodeQL [44993864715](https://github.com/cyberducttape/StePanel/actions/runs/44993864715), documentation CI [44993864722](https://github.com/cyberducttape/StePanel/actions/runs/44993864722), and release evidence [44994033387](https://github.com/cyberducttape/StePanel/actions/runs/44994033387) passed for commit `7250004d`. The source-based setup retry milestone is verified; a tagged release archive containing this workflow remains a separate release task.

## Exact-source Ubuntu first-install and WordPress recovery passed — 2026-11-22

- The GoReleaser snapshot from source `e04235f838834f32b6a54d40cc57e50648c00339`
  installed on a disposable Ubuntu 24.04 systemd container with Caddy and
  MariaDB. Exact-source integration CI
  [44990700232](https://github.com/cyberducttape/StePanel/actions/runs/44990700232)
  and host smoke
  [44990700250](https://github.com/cyberducttape/StePanel/actions/runs/44990700250)
  passed.
- The installed WordPress restore proof served a database-backed canary over
  HTTPS and measured 4.351 seconds RTO. The host also recovered from MariaDB
  and broker outages and passed one recovery-matrix iteration, plus the
  documented import, backup/restore, termination, suspension, deployment, and
  broker interruption checks.
- Reviewed evidence and artifact location:
  [`2026-11-22-ubuntu-first-host-smoke-e04235f.md`](docs/lab-results/2026-11-22-ubuntu-first-host-smoke-e04235f.md).
  This is one container-host pass, not repeated certification, physical-host
  or power-loss evidence, broad ENOSPC/quota certification, or a clean-host
  test of an official tagged archive. Production remains NO-GO.

## Verify the current local evaluation path end to end — 2026-11-22

- Rebuilt the current panel with `make build-panel`, then launched the
  evaluation entrypoint with an isolated temporary data directory so existing
  checkout data was untouched. The server returned HTTP 200 at
  `127.0.0.1:8080`; sending Ctrl-C shut it down cleanly.
- This confirms the local no-host-mutation demo runs from the current source.
  It is not evidence for native service installation, authentication, backup,
  or restore behavior.

## Keep WordPress recovery fixture downloads out of the host mutation window — 2026-11-21

- Reviewed the first exact-source archive-based install smoke
  [44988484953](https://github.com/cyberducttape/StePanel/actions/runs/44988484953).
  Archive creation/extraction, native install, and lifecycle interruption
  drills passed; the WordPress recovery proof then failed because its
  disposable host timed out fetching WordPress/WP-CLI from external sites.
- Added a bounded, retrying, SHA-256-verifying fixture fetch step on the CI
  runner, before the host image is started. The verified files are mounted
  read-only into the disposable host and consumed by the proof. Local KVM
  runs retain a bounded direct-fetch fallback. The same fixture fetch passed
  locally with both expected hashes.
- Shell syntax, ShellCheck, and `make release-check` passed. Exact-source CI
  and host results are summarized in the 2026-11-22 entry above. The earlier
  fixture-download failure remains documented as a resolved workflow issue;
  it is not counted as a recovery-proof pass.

## Make manual native builds installable — 2026-11-21

- Fixed the manual source-build path: `make build` now builds both the
  unprivileged `stepanel` process and required privileged `stepanel-root`
  broker. `make evaluate` still builds only the panel binary for the local
  demo path, and `make clean` removes both outputs.
- `make build` passed, and both resulting executables were present. The
  installer-related `make shell-contract-check` suite and `make release-check`
  passed. This closes a source-build packaging gap; it is not fresh-host
  installation evidence.

## Simplify the source-based guided installation command — 2026-11-21

- Added `scripts/install-guided.sh`: a new operator clones the current-source
  checkout and runs one command. The script builds both Go binaries as the
  invoking user with the pinned automatic toolchain, publishes each completed
  binary atomically into the checkout, then invokes `sudo ./install.sh
  --guided`. It supports only the explicit `--take-over-host` consent switch,
  reports the missing-Go and disabled-toolchain cases, and refuses to run as
  root.
- Updated the installation guide and README to make this the current-source
  path while retaining the manual build steps. Added a mocked shell test that
  verifies both builds precede sudo and unsafe/unknown flags are rejected.
- Local shell syntax, shellcheck, and the focused bootstrap test pass. Full
  shell-contract, release, documentation, and hosted CI checks are in progress.

## Install the packaged build in installed-host smoke — 2026-11-21

- Changed the recommended Ubuntu installed-host workflow to build an exact-
  source GoReleaser snapshot, extract the amd64 release archive, verify the
  packaged setup command and required installer/runtime assets, then mount
  that package as `/work` for the host installation and recovery drill.
  Previously, the host drill used the source checkout with binaries built
  separately, so it could miss archive omissions or layout differences.
- Added a release-check contract for the archive-based smoke and retained the
  complete multi-platform matrix for manual runs. Local workflow-bound,
  action-SHA, release, shell-syntax, and whitespace checks pass.
- Exact-source hosted run
  [44988484953](https://github.com/cyberducttape/StePanel/actions/runs/44988484953)
  built and extracted the archive but timed out fetching WordPress/WP-CLI
  fixtures from the disposable host. The following entry records the fixture
  staging correction and successful rerun. This tests a release-shaped
  snapshot, not an official tagged archive.

## Exact-source Ubuntu first-install and recovery smoke passed — 2026-11-21

- Exact source `67b40760e575e0dd2d626b64010c496d9245f0da` passed integration CI
  [44985692286](https://github.com/cyberducttape/StePanel/actions/runs/44985692286)
  and installed-host smoke
  [44985692207](https://github.com/cyberducttape/StePanel/actions/runs/44985692207)
  on a disposable Ubuntu 24.04 + Caddy + MariaDB host.
- The host installed successfully, completed one recovery-matrix iteration,
  and passed WordPress application recovery proof with measured RTO 4.327 s.
  Identity repair was killed at the durable SQLite checkpoint, resumed, and
  verified distinct site identities and cross-site read/write denial. The
  SQLite immediate-transaction change fixes the earlier `SQLITE_BUSY` race;
  explicit empty shell assignments fix the earlier `SC1007` lint failure.
- This is one disposable-host run, not release certification. Repeat runs,
  broader failure classes, other platform combinations, quota/capacity
  certification, and a clean-host smoke of the official tagged archive remain
  open. Artifact and scope: [host-smoke report](docs/lab-results/2026-11-21-ubuntu-first-host-smoke-67b4076.md).

## Explain support evidence before host configuration — 2026-11-21

- Guided setup now distinguishes the recommended Ubuntu 24.04 + Caddy +
  MariaDB Beta profile from other one-iteration host-smoke combinations. The
  latter explicitly say repeated acceptance evidence is pending and that they
  are not yet in the recommended first-install tier. The installation support
  table uses the same wording; no profile is called production-certified.
- Updated the support-tier contract to cover Ubuntu, AlmaLinux, and Rocky
  profiles. `bash scripts/test-install-support-tier.sh`, shell syntax, and
  `git diff --check` passed. This is evidence-labeling only; repeated host
  certification remains an open gate.

## Make the recommended install profile the default host smoke — 2026-11-21

- Source pushes now run the installed-host smoke on Ubuntu 24.04 + Caddy +
  MariaDB, matching the recommended first-install path. Manual dispatch still
  selects the complete six-host matrix by default, and can target one host.
- Added a workflow contract check to prevent the push default from drifting
  and to preserve the full manual matrix. `bash
  scripts/check-smoke-workflow-bounds.sh` and `git diff --check` passed. This
  validates workflow selection and bounded-run contracts; hosted installation
  evidence for this workflow edit must come from the exact-source CI run.

## Ask for the domain before its generated site name — 2026-11-21

- Reordered the operator and customer website forms so the domain comes
  first, followed by the suggested site name. The name stays editable, and
  existing logic preserves a manually customized name when the domain changes.
- Added browser assertions for the field order in both roles. `make check`
  passed, including `go vet ./...` and all Go tests; the full disposable UI
  suite passed 29 tests with one optional customer-context test skipped.
  `make build`, JavaScript syntax checks, and all 19 frontend unit tests
  passed. Fresh-host site provisioning was not exercised.

## Reduce operator site-workspace clutter — 2026-11-21

- Operators now see four common workspace tabs first: Overview, Guided
  workflow, Domains, and Backups. Runtime, Deployments, Databases, Logs,
  Workers, Tasks, Security, and Settings stay available under Advanced
  administration. Opening an advanced tab from a bookmark/hash opens that
  section automatically.
- Updated browser coverage to assert the concise default tab row, advanced
  access, deep-link selection, and accessibility for all twelve tabs. `make
  check` passed (including `go vet ./...` and all Go tests); the disposable UI
  harness passed 29 browser tests with one optional customer-context test
  skipped. `make build` and `make release-check` passed. Exact-source CI
  [44980349367](https://github.com/cyberducttape/StePanel/actions/runs/44980349367)
  passed on `f59d2c1f`. This is UI evidence, not fresh-host installation
  evidence.

## Make WordPress setup passwords easier to save — 2026-11-21

- Added a Copy password control beside Generate and Show in both operator and
  customer WordPress creation forms. Clipboard success reminds the user to
  save the value in a password manager; unavailable or denied clipboard access
  gives a manual-copy instruction. This control does not log or persist the
  secret.
- Added the copy interaction to the customer browser journey. `node --check`
  and all 19 frontend unit tests passed. `make check` passed, including
  `go vet ./...` and all Go tests. The focused browser journey was skipped
  because `STEPANEL_E2E_BASE_URL` and administrator credentials were not
  configured at that point. The later full disposable UI suite passed 29
  tests with one optional test skipped, and hosted CI
  [44980349367](https://github.com/cyberducttape/StePanel/actions/runs/44980349367)
  passed against exact source `f59d2c1f`. This does not establish fresh-host
  WordPress setup.

## Make first site creation clearer — 2026-11-21

- The customer-facing website section now uses direct language (“Your
  websites”), and the creation form adapts to the account's active inventory:
  “Create your first website” for an empty account and “Create another
  website” once sites exist. Deleted sites do not count as active inventory.
- Extended the first-run browser journey to assert both states. The seeded
  Chromium E2E passed (1 passed); the complete disposable browser suite then
  passed (28 passed, 1 skipped). The skip is the separate session test that
  requires an externally supplied customer credential; the customer-panel
  journey itself provisions a fresh account and passed. That journey covers
  account-owner onboarding, the WordPress form, workspace navigation, and
  accessibility. `npm run test:unit` passed (19 tests), `node --check` passed
  for the edited JavaScript, and `go test ./... -run '^$'` compiled every Go
  package. No Go behavior changed. Browser coverage verifies UI behavior, not
  real host provisioning or recovery.

## Make site inventory failures recoverable from the page — 2026-11-21

- When the site-overview API fails, the dashboard now states that the sites
  may still exist and presents a Retry button. A successful retry reloads the
  inventory in place; it does not confuse an unavailable inventory with an
  empty account. Existing cards are retained until a fresh response succeeds.
- Added a browser regression that injects a 503, checks the explicit unknown
  state, restores the API response, and retries without a page reload. The
  targeted test passed. The full disposable Chromium suite passed (29 passed,
  1 skipped), the customer-panel journey passed, and `npm run test:unit`
  passed (19 tests). `node --check` and `git diff --check` passed. The one
  skip is an optional second-context test that requires an externally supplied
  customer password. This is local browser evidence; hosted CI and real-host
  operation are not established by this run.

## Verify the documented local evaluation command — 2026-11-21

- Built a temporary checkout at `c5a2765e` and ran the documented
  `make evaluate` command. It built the binary, started StePanel, served the
  dashboard at `http://127.0.0.1:8080` with HTTP 200, and `ss` confirmed the
  listener was bound only to loopback. Ctrl-C stopped the server and a follow-
  up request confirmed the listener was gone. This verifies the no-host-change
  evaluation path; it does not prove native installer behavior, login
  security, or recovery on a managed host.

## Reduce decisions in first-site creation — 2026-11-21

- Optional hosting-account and site-placement controls now live inside a
  collapsed “Optional placement settings” disclosure. The first-use form keeps
  the site name, domain, starting point, and WordPress instructions visible;
  opening the disclosure retains the automatic/main/addon/subdomain choices
  and, for administrators, the optional hosting account field.
- The customer browser journey verifies the disclosure is collapsed by
  default, opens it, and confirms the placement selector remains usable. The
  first-run administrator and customer creation forms initialize without
  JavaScript errors. `npm run test:unit` passed (19 tests); the complete
  disposable Chromium suite passed (29 passed, 1 skipped), including the
  customer panel and accessibility checks. The skip is the optional separate
  customer-session check requiring an externally supplied password. This does
  not verify real host provisioning or production restore.

## Make the installer hand off clearly to first sign-in — 2026-11-21

- Successful native installation now prints concrete next steps: DNS and
  firewall prerequisites, the exact HTTPS URL, and the TLS action for the
  selected server. Caddy instructions explain automatic certificate issuance;
  Apache prints the Certbot command when its helper is installed; Apache
  without it and OpenLiteSpeed are told to configure TLS before login. The
  output then points to administrator credentials, the First-run checklist,
  service status, and secure backup of installer settings.
- Updated the installation guide to match the console output. Added a
  functional contract covering Caddy, Apache with/without Certbot, and
  OpenLiteSpeed, and required the helper in release archives. The focused
  contract, shell syntax, `make release-check`, `make shell-contract-check`,
  and full `make check` all passed. `make check` includes `go vet ./...` and
  the complete Go suite (root package 118.527s). This verifies guidance and
  packaging contracts, not installation on a fresh host.

## Preflight packages for selected optional features — 2026-11-21

- Installer package preflight now includes Fail2ban, mail, FTP, ModSecurity,
  database admin, malware scanning, and Apache TLS dependencies when those
  options are enabled. The preflight plan prints the selected optional package
  names, and unavailable packages join the same before-mutation blocker list.
- Added APT/DNF package-list contracts for both supported database choices,
  all optional packages selected, and no optional packages. The focused
  contract passes. `make check` passed, including `go vet ./...` and the full
  Go suite (root package 117.156s); `make release-check`, focused ShellCheck,
  documentation links/references, syntax checks, and `git diff --check` also
  passed. A GoReleaser v2.17.1 snapshot from source `070cf308` built for amd64
  and arm64; both archives contain the setup/preflight helpers and checksums
  pass. The extracted amd64 setup help runs. GitHub CI and installed-host
  smoke for `070cf308` are queued/pending; no hosted pass is claimed.

## Cover installer settings-file rejection paths — 2026-11-21

- Extracted the existing root-owned env-file parser into a helper required by
  release archives. Its regression contract now exercises generated escaped
  values and environment overrides, plus truncated values, trailing data,
  invalid escapes, unsupported keys, symlinks, wrong ownership, and
  world-readable secret files. This specifically prevents the prior silent
  truncation behavior from returning without an error.
- Added the exact parser helper to the Go installer-configuration contract
  tests and a shell contract covering escapes, environment precedence,
  truncated quotes, trailing data, bad escapes, unsupported keys, symlinks,
  ownership, and secret-file permissions. `make check` passed, including
  `go vet ./...` and the complete Go suite (root package 115.792s);
  `make release-check`, focused ShellCheck, documentation links/references,
  syntax checks, and `git diff --check` passed. A GoReleaser v2.17.1 snapshot
  from source `ea13350d` built for amd64 and arm64; both archives include the
  parser helper, checksums pass, and the extracted amd64 setup help runs. The
  exact-source installation smoke and full CI for `ea13350d` are queued or
  pending; no hosted pass is claimed.

## Reject unavailable database versions during read-only preflight — 2026-11-21

- Explicit MariaDB/MySQL versions are now checked against APT/DNF metadata
  before package installation. PostgreSQL AppStream streams are checked before
  enabling one, and explicit PostgreSQL versions on Debian/Ubuntu are rejected
  before any host mutation with the supported repository guidance. The later
  install phase now executes the already-preflighted request instead of
  discovering these errors after base packages have changed.
- Added mocked APT/DNF pass/failure contracts and source ordering coverage;
  release archive verification requires the helper. Focused shell tests,
  ShellCheck on the new helper/tests, `make release-check`, syntax checks,
  documentation links/references, and `git diff --check` passed. Full
  `make check` passed, including `go vet ./...` and the complete Go suite
  (root package 114.772s). Full-file ShellCheck reports the existing,
  unrelated `public_root` sourced-variable warning at `install.sh:1461`. A
  GoReleaser v2.17.1 snapshot from source `e498b155` built for amd64 and
  arm64; both archives contain the database-version helper, checksums pass,
  and the extracted amd64 setup help runs. Hosted CI and installed-host smoke
  for `e498b155` are queued/pending, so no hosted pass is claimed.

## Check required packages before installer mutations — 2026-11-21

- Native installer preflight now checks required base utilities, PHP runtime
  and extensions, selected database packages, and the selected web server as
  one set before package installation. Missing packages are listed together
  with a repository/index refresh remedy. This checks current package metadata;
  it does not certify every package version or optional service combination.
- Added passing/missing-package shell contracts and a source-order assertion.
  Release archive verification now requires the new helper. `make check`
  passed (including `go vet ./...` and the full Go suite; root package
  119.795s), `make release-check`, all installer shell contracts, syntax
  checks, documentation links, all 93 documentation references, and
  `git diff --check` passed. A GoReleaser v2.17.1 snapshot built from exact
  code source `1f29564b` for amd64 and arm64; both archives include
  `install-package-preflight.sh`, checksums verify, the extracted amd64 setup
  help runs, and the packaged helper passes `bash -n`. This is not a tagged or
  signed release, nor a clean-host installation. Hosted CI runs for
  `1f29564b` are queued/pending; no hosted result is claimed yet.

## Require current preflight helpers in release archives — 2026-11-21

- Release verification now fails if either the systemd or quota preflight
  helper is absent from a platform archive. The source release check requires
  those artifact checks to remain in place.
- Built GoReleaser v2.17.1 snapshot archives from source `0f209ded` for amd64
  and arm64 in an isolated clone, without publishing. Both contained
  `stepanel`, `install.sh`, the installation guide, and all support-tier,
  systemd, and quota preflight helpers. The extracted amd64 binary's
  `stepanel setup --help` exited successfully, and the packaged helper scripts
  passed `bash -n`; both archive checksums verified. `make release-check`,
  docs links, and all 93 docs/code references passed. This is local snapshot
  evidence, not a tagged release, signed package, or clean-host installation.

## Check mandatory quotas before package installation — 2026-11-21

- Installer preflight now checks user-quota mount configuration on `/var/www`
  and the filesystem containing `/home` before package updates. When the
  quota inspection tools already exist, it verifies enforcement immediately;
  when the installer must install those tools, it reports the deferred check
  and revalidates enforcement after package installation, before continuing
  into host service setup. Missing project quota remains an explicit
  Git-deployment limitation rather than a blocker for basic hosting.
- Added mocked passing/failing contracts for both required quota mounts and a
  source-order check proving the guard precedes package installation.
  `make check` passed (`go vet ./...` and the full Go suite; root package
  119.392s); documentation links and all 93 code references passed.

## Reject non-systemd installs before host changes — 2026-11-21

- Native installation now checks for `systemctl` and a live systemd runtime
  directory during preflight. Missing prerequisites produce a blocker before
  package updates or service changes and point UI evaluators to `make evaluate`.
- Added a shell contract for both missing-prerequisite cases and verifies the
  installer check appears before package mutation. Focused shell syntax and
  preflight contract checks passed. Full `make check` is pending for this
  source change.

## Make local evaluation a single safe command — 2026-11-21

- Added `make evaluate` to build and start the development UI on
  `127.0.0.1:8080`. Its launcher strips inherited `STEPANEL_*` settings so a
  production environment cannot redirect the demo or expose it publicly, and
  it refuses to run as root. It creates a private, persistent development
  audit key so local restarts do not break the audit chain.
- The shell contract launches a stub executable with deliberately hostile
  production environment values, checks loopback/development settings and
  secret removal, and confirms the audit key remains stable across restarts.
  `make check` passed, including `go vet ./...` and the full serialized Go
  suite (root package 113.807s); documentation links and all 93 documentation
  references passed. A real process smoke returned dashboard HTTP 200 and
  `/livez` HTTP 204, and startup recovery completed without audit warnings.
- Evaluation remains unauthenticated and has no host integrations; it is only
  for local UI review with disposable data.

## Align installer defaults with the recommended host profile — 2026-11-21

- The direct interactive and unattended installer paths now default to
  MariaDB, matching the guided setup and the documented Ubuntu 24.04 + Caddy +
  MariaDB recommendation. Operators can still explicitly select MySQL or
  PostgreSQL.
- The install support-tier shell contract checks both the prompt and the
  unattended fallback. `bash -n install.sh scripts/test-install-support-tier.sh`,
  `bash scripts/test-install-support-tier.sh`, and `git diff --check` passed.

## Make first-run recovery require application proof — 2026-11-21

- The operator checklist now checks the first active site with a verified
  backup (or the first active site if none is verified) through the existing
  per-site recovery endpoint. It adds a separate restore step: only an
  application-level passing rehearsal for the newest backup completes it.
  Archive-only proof, proof for an older backup, and failed rehearsal remain
  incomplete; an unavailable endpoint is shown as unknown.
- The action links directly to that site's Backups tab, where the existing
  Rehearse restore workflow can be run. This limits onboarding to one status
  query per refresh and does not claim every site's recovery is proven.
- Updated the installation guide to include the full restore rehearsal after
  backup integrity verification. The focused operator Playwright journey passed
  and covers no proof, unavailable evidence, archive-only proof, failed proof,
  and application proof for the newest recovery point. `make check` passed
  (`go vet ./...` and full Go suite; root package 134.019s), frontend units
  passed (19/19), docs links/references passed (93 documents), and the isolated
  customer Playwright journey passed with axe accessibility (1/1, 22s).
- This is UI and documentation evidence only; it does not certify an installed
  host or prove public WordPress recovery.

## Make the first-site action open WordPress setup — 2026-11-21

- When the first-run checklist has no site and site creation is available, its
  action now says **Create WordPress site**, selects the WordPress template,
  and reveals the setup fields before navigating to the form. The customer
  portal follows the same behavior. Other visits still default to blank PHP.
- The operator browser test covers the readiness-gated primary action and
  template change. The customer journey starts from its normal seeded state,
  then exercises the no-site first-run action; both Playwright journeys passed
  (2/2), including customer accessibility checks.
- This verifies the form handoff only. It does not prove a real host can
  provision a site or issue a public certificate; the installed-host
  first-site/backup/restore proof remains open.

## Make first WordPress creation prerequisites clear — 2026-11-21

- The operator and customer WordPress forms now show a short pre-creation
  checklist: point the domain A record at this host, publish AAAA only when
  public IPv6 works, allow inbound ports 80/443, and save the generated or
  chosen WordPress password. The text explicitly says StePanel cannot verify
  public DNS or firewall reachability before the site exists.
- The destructive-action confirmation repeats these prerequisites. This
  prevents the UI from implying that a locally configured route proves public
  DNS or certificate reachability.
- The installation guide now repeats the same checklist. Operator and customer
  Playwright journeys passed (2/2), including the customer axe accessibility
  scan. The first browser run found a nested-landmark issue in the advisory
  block; changing it to a note role resolved the violation.
- `npm run test:unit` passed (19/19), JavaScript syntax and documentation
  link/reference checks passed, and `make check` passed (`go vet ./...` and
  full Go suite; root package 114.959s). A fresh build and the focused browser
  journeys passed after the HTML accessibility correction. No installed-host
  WordPress creation or public certificate issuance was attempted.

## Make the loopback evaluation dashboard usable — 2026-11-21

- A real process smoke initially showed `/livez` healthy but the dashboard
  redirecting into an unavailable customer view: unauthenticated development
  requests had no administrator identity. The final design makes the local
  dashboard an explicit `STEPANEL_DEVELOPMENT_ADMIN=1` opt-in, allowed only
  for unauthenticated `STEPANEL_ENV=development` bound to loopback. Without
  that opt-in, authentication-disabled requests remain identity-less and do
  not gain administrator privileges. Production auth behavior is unchanged.
- The README uses the opt-in command and warns that it has no login barrier.
  Focused security tests verify non-admin default, explicit loopback admin,
  tenant-principal precedence, audit attribution, and rejection on public
  listeners. The isolated runtime smoke passed with the explicit flag: `/livez`
  204 and dashboard 200 on a loopback listener, with all state redirected into
  a temporary directory. `make check` passed, including `go vet` and the full
  Go suite (root package 116.084s); docs links/references and `git diff
  --check` passed.
- A GoReleaser v2.17.1 snapshot built from committed source `97670588` was
  extracted and exercised: packaged setup help succeeded, required setup and
  support docs/helper were present, and the archived binary served the
  loopback dashboard with `/livez` 204. AMD64 and ARM64 archive checksums
  verified. Hosted CI for `97670588` is queued/pending; no public release was
  published.

## Verify the packaged setup command and make help exit cleanly — 2026-11-21

- A local GoReleaser snapshot built both Linux release archives. The amd64
  archive contained the install guide, production gates, current six-host
  smoke evidence, and installer support-tier helper. Running the packaged
  `stepanel setup --help` exposed that it printed help but returned an error.
- `setup --help` now exits successfully, with a regression test. The focused
  test and a freshly built CLI help invocation passed. Full `make check`,
  documentation links/references, and `git diff --check` passed. A rebuilt
  GoReleaser snapshot contains all required support materials; the extracted
  packaged CLI help exits 0, and both archive checksums passed. This was a
  local snapshot from the working tree, not a published release artifact.

## Package setup and support materials in release archives — 2026-11-21

- GoReleaser archives now include the documentation tree, current installation
  and support evidence, progress notes, and project runbooks rather than
  shipping a README whose linked setup instructions are absent.
- Release metadata checks require those documentation patterns, and artifact
  verification requires the installation guide, production gates, current
  six-host result, and support-tier helper in each archive.
- `bash scripts/check-release.sh`, shell syntax checks, and the support-tier
  contract passed. A real GoReleaser archive and clean-host archive install
  have not been produced in this environment; release remains unpublished.

## Show platform evidence in installer preflight — 2026-11-21

- The pre-mutation host preview now classifies the exact OS/web-server/database
  tuple. It highlights Ubuntu 24.04 + Caddy + MariaDB, identifies the six
  current-code Operator Beta smoke combinations, and warns when the chosen
  combination is outside that evidence. This remains advisory and does not
  turn smoke coverage into a production claim.
- Added a shell contract test covering all six matrix entries, the recommended
  profile, non-matrix database/web-server/OS choices, and the Operator Beta
  disclaimer; wired it into `make check`.
- `bash -n install.sh deploy/lib/install-support-tier.sh scripts/test-install-support-tier.sh`,
  the support-tier contract, full `make check` (including `go vet ./...` and
  all Go tests), documentation links/references (93 documents), and
  `git diff --check` passed locally.

## Clarify local evaluation and installer support tiers — 2026-11-21

- Added a clearly scoped local UI evaluation path at the default loopback
  address. It explains that development mode has no production authentication,
  host integrations, or restore guarantee and must not be network-exposed or
  used with customer data.
- Guided setup now states the Operator Beta status and recommends Ubuntu 24.04
  + Caddy + MariaDB. Its choices identify host-smoke-tested combinations and
  options outside the current matrix. Added transcript regression assertions.
- Updated installation evidence to distinguish the current-code one-iteration
  six-host run from the historical nine-run cohort. Documented that v0.7.0
  lacks guided setup and that a future release archive must be smoke-tested
  before advertising the workflow.
- `go test ./internal/setup`, full `make check` (including `go vet ./...` and
  the serialized `go test -p 1 ./...` suite), docs link checks, 93-document
  reference validation, and `git diff --check` passed locally. Release
  packaging, platform-aware installer preflight, and the
  clean-host first-site/backup/restore flow remain open acceptance criteria.

## Make manual first install work from setup output — 2026-11-21

- `stepanel setup` now prints a root-owned, mode-0600 copy command before the
  installer commands, and safely quotes user-selected output paths. The
  installation guide follows the same copy, preview, install sequence.
- Hardened settings parsing to reject unterminated or malformed quoted values,
  trailing characters, invalid escapes, and truncated final lines. Added
  regression coverage for each case and for valid setup output round-tripping.
  Full Go suite passed (108.9s), as did `go vet ./...`, targeted setup
  contract tests, build, shell syntax, documentation links/references, and
  `git diff --check`. Exact-source hosted CI pending.

## Suggest WordPress titles from the domain — 2026-11-21

- WordPress site creation now suggests a readable title from the domain and
  updates it with domain changes until the user edits the title. This removes
  one required manual field while preserving custom branding.
- Operator and customer browser regressions cover title formatting, updating,
  and preserving a manually chosen title. `make build`, focused Playwright
  journeys (2 passed), frontend unit tests (19 passed), JavaScript syntax,
  and `git diff --check` passed locally. Exact-source hosted CI pending.

## Reduce site-creation data entry — 2026-11-21

- Site creation now suggests a valid site name from the entered domain,
  removing a redundant field decision for both operators and customers. A
  leading `www` is ignored, suggestions update as the domain changes, and a
  manually edited name is preserved.
- Added operator and customer browser regressions for domain suggestions and
  preserving custom names. `make build`, both focused Playwright journeys,
  frontend unit tests (19 passed), JavaScript syntax checks, and
  `git diff --check` passed locally. Exact-source hosted CI is pending.

## Easier WordPress administrator credential setup — 2026-11-21

- Both operator and customer WordPress creation forms can generate a random
  24-character password with the Web Crypto API, reveal/hide it, and remind
  the user to save it before creation. Generation is disabled if a secure
  browser API is unavailable. The password stays in the input and is still
  submitted through the existing durable site-creation flow.
- The operator and customer browser journeys verified generation; the
  customer journey also verified reveal/hide and passed axe. Frontend unit
  tests (19 passed), build, JS syntax, and `git diff --check` passed locally.
  Commit `ba1f3ced` is pushed to `main`; its exact-source hosted CI is queued.

## First-run health stays unknown without check evidence — 2026-11-21

- The operator checklist no longer marks host health complete when the
  operational endpoint says `operational: true` but omits its `checks` map.
  It shows an unknown state and directs the operator to inspect details or
  refresh instead of presenting an unsupported green result.
- The first-run browser regression covers this incomplete response. `make
  build`, frontend unit tests (19 passed), JavaScript syntax, and
  `git diff --check` passed locally. Exact-source hosted CI pending.

## First-run backup coverage is checked per site — 2026-11-21

- Operator and customer checklists now compare verified archives against every
  active site. An uncovered site stays a pending step and its Backups tab is
  the primary action. If the newest 100 backups omit a site, the status is
  unknown and directs the operator to inspect full history. Completion still
  says archive integrity does not prove application recovery.
- Expanded operator and customer browser regressions for multi-site gaps and
  direct navigation, truncated history, and complete coverage. Build,
  frontend unit tests (19 passed), and focused operator/customer Playwright
  and axe journeys passed locally. The full browser suite passed 28 tests with
  one optional credential test skipped. A slow repeated axe scan now has a
  60-second test budget; the full suite initially showed it can exceed 30
  seconds under parallel load. Exact-source CI pending.

## Customer domain checklist requires DNS and HTTPS review — 2026-11-21

- A configured route no longer marks domain setup complete. The customer
  checklist now explains that public DNS and HTTPS are unverified and opens the
  first website's Domains tab for review. A missing route still links directly
  to that website to connect it; missing route data remains unknown.
- Extended the customer E2E journey to cover both missing-route and
  configured-route states. `make build`, frontend unit tests (19 passed),
  JavaScript syntax checks, `git diff --check`, and the customer Playwright
  journey with axe (1 passed) passed locally. Exact-source CI pending.

## Readable database health snapshot — 2026-11-21

- Replaced the database diagnostics JSON shortcut with a collapsed, on-demand
  read-only panel. It formats connection and contention counts, deadlocks, and
  storage; identifies the data as host-wide; and displays safe helper
  remediation when the probe is unavailable. A retry can recover the display
  without reloading the dashboard. Corrected the `stepanel setup` runbook link
  to point to the current guided installer section.
- Added browser checks for successful measurements and unavailable diagnostics
  recovering after a retry. `make build`, 19 frontend unit tests, docs checks,
  and the full UI suite passed locally (28 passed, one optional
  customer-credential test skipped). Exact-source CI is pending.

## Dashboard operation links — 2026-11-21

- Removed raw JSON shortcuts from the operator dashboard and changed server-
  rendered operator/customer job history into readable, non-navigating rows.
  The operator dashboard now has an explicit **Open operations** action that
  opens the job drawer. The customer activity view remains readable without
  relying on JavaScript initialization.
- Added browser assertions that the drawer opens and job history contains no
  links to raw job JSON. Local verification passed: `make build`,
  `npm run test:unit` (19 tests), and the full UI suite (27 passed, one
  optional customer-credential test skipped). JavaScript syntax, docs
  link/reference checks, and `git diff --check` passed. Exact-source UI E2E,
  documentation CI, and CodeQL passed; the Go CI job remains in progress.

## Site-creation recovery guidance — 2026-11-21

- Corrected the customer workflow guide: failed site creation normally rolls
  back partial resources, but incomplete compensation leaves a
  recovery-required journal for operator reconciliation. It now directs users
  to check Operations before retrying, instead of promising that every failure
  leaves no resources behind.
- `bash scripts/check-docs-links.sh docs`,
  `python3 scripts/check-docs-references.py` (93 documents), and
  `git diff --check` passed.

## Readable operation history — 2026-11-21

- The Operations drawer now shows a readable disclosure with job ID, start and
  finish times, attempts, and failure detail. Dashboard activity opens the
  matching drawer entry rather than opening the raw JSON API response.
- The first accessibility run found low contrast in the existing light-theme
  failed-job status, plus hover opacity that reduced contrast further. The
  theme-specific text colors and hover treatment were corrected. The focused
  browser/axe regression and full UI suite passed after those fixes: 26 passed,
  one optional customer-session test skipped. Full exact-source CI
  [44943145761](https://github.com/cyberducttape/StePanel/actions/runs/44943145761),
  CodeQL [44943145904](https://github.com/cyberducttape/StePanel/actions/runs/44943145904),
  documentation [44943145744](https://github.com/cyberducttape/StePanel/actions/runs/44943145744),
  and release-evidence [44944984736](https://github.com/cyberducttape/StePanel/actions/runs/44944984736)
  checks passed for `d69e6c4e`.
- The browser fixture now asserts the user-facing job label rather than the
  internal job kind. No failing assertion remains in the focused run.

## Durable site-operation status — 2026-11-21

- Site creation, builds, deployments, dependency installs, and staging actions
  now wait through the shared durable-job client, which retries transient
  status reads and reconciles cross-process worker updates. If status remains
  unavailable, the UI says the operation was accepted, shows the job ID, and
  tells the operator to check Operations before retrying.
- A post-success site-grid refresh error is reported separately; it no longer
  turns a completed create into a generic create failure.
- Regression: `npm run test:unit` passed (19 tests), including recovery after
  transient job-status failures and preserving the job ID when status remains
  unavailable. `make build`,
  `scripts/e2e-ui-test.sh ./stepanel` (25 passed, one optional customer-session
  test skipped), `node --check web/static/sites.js`, and `git diff --check`
  passed. Exact-source CI [44941126573](https://github.com/cyberducttape/StePanel/actions/runs/44941126573)
  passed all Go tests, race tests, recovery/integration checks, and the UI
  suite on `d0bc1f17`.

## First-run setup flow — 2026-11-21

- Commits `e0918674`, `6e97b1f7`, and `b7863b39` add live operator and
  customer setup checklists, with the primary action following the next
  unresolved step. Customer Home distinguishes unavailable site/backup data
  from empty state and does not equate archive integrity with application
  recovery.
- Commit `bd928e50` adds a domain-route check and direct navigation to the
  affected site's Domains tab. It explicitly avoids claiming that a configured
  route proves public DNS or HTTPS. `0cc1eb56` adds operator checklist E2E
  coverage for the changing primary action.
- Focused local account-owner and operator browser tests passed; the 17
  frontend unit tests, `make build`, documentation link check, and documentation
  reference check passed. CI run [44935589869](https://github.com/cyberducttape/StePanel/actions/runs/44935589869)
  passed on `b7863b39`. The domain-check change's browser job passed in
  [44937587330](https://github.com/cyberducttape/StePanel/actions/runs/44937587330);
  its full Go job was canceled when the subsequent checklist-test commit was
  pushed, not reported as a test failure. Exact-source CI for `0cc1eb56` is queued as
  [44937938000](https://github.com/cyberducttape/StePanel/actions/runs/44937938000).
- `docs/INSTALLATION.md` now separates the current-source guided path from
  v0.7.0's environment-variable installer. Current-source CI remains the
  authority for the newest checklist commits; the product is still Operator
  Beta and its production gates remain open.
- Commit `1a4b301f` groups the customer workspace into Overview, Guided
  workflow, Domains, and Backups, with specialist controls under Advanced
  administration; existing deep links expand that group. Focused customer
  Chromium E2E and accessibility checks passed, as did the operator test that
  exercises all tabs. Exact-source CI for this addition is pending.

## Current evidence and install-drill correction — 2026-11-21

- Reviewed cache-disabled abrupt-loss run [44735170833](https://github.com/cyberducttape/StePanel/actions/runs/44735170833): all five scenarios passed once on source `c3e37ebc`; the report is in [`2026-11-20-kvm-abrupt-loss-operations-cache-none-c3e37eb.md`](docs/lab-results/2026-11-20-kvm-abrupt-loss-operations-cache-none-c3e37eb.md). This bypasses the guest host page cache, but remains a QEMU guest-loss test, not physical-host power-loss evidence.
- Reviewed diagnostic capacity run [44737124383](https://github.com/cyberducttape/StePanel/actions/runs/44737124383) on `634e99ce`: 191/9,830 page requests timed out before first response byte; sampled FPM pools showed no queue/saturation but coverage was incomplete. Later evidence isolated the PHP-FPM master descriptor ceiling and fixed its systemd limit. The confirming same-profile run [44897996332](https://github.com/cyberducttape/StePanel/actions/runs/44897996332) passed with 70,715 page requests, zero failures, and 126.9/132.9 ms p99. The earlier post-fix run [44886417491](https://github.com/cyberducttape/StePanel/actions/runs/44886417491) also had zero page failures; its only failure was a readiness probe racing an offsite check before measurement. Two passes on one KVM runner type do not certify a capacity envelope. Details: [`2026-11-21-capacity-large-06f6e94-fpm-descriptor-fix.md`](docs/lab-results/2026-11-21-capacity-large-06f6e94-fpm-descriptor-fix.md).
- Install smoke [44897989372](https://github.com/cyberducttape/StePanel/actions/runs/44897989372) passed its ordinary recovery matrix, then failed in the optional identity-repair database-checkpoint drill. Artifact review found that the smoke killed a shell wrapper while its `stepanel-root` child could continue after SQLite lock release. The drill now launches the helper directly and waits for the pre-commit SQLite snapshot before killing it. Exact-source installed-host rerun is required to verify this correction.
- The six-host 20-repeat cohort [44725816245](https://github.com/cyberducttape/StePanel/actions/runs/44725816245) was canceled on stale source `f464f79d` after nine six-host iterations; its tenth iteration was interrupted. These are useful diagnostic results but count as zero current-source repeats.

## PHP-FPM descriptor exhaustion fixed; backup-interrupted drill passes — 2026-11-21

- Capacity run 44880222946: the new static-file probe never failed (0/572)
  while PHP pages timed out, locating the stall in PHP-FPM.
- Diagnostic run 44886286422 on `5ad16f3f` confirmed the cause: the shared
  PHP-FPM master hit its 1,024 open-file limit ("failed to prepare the
  stderr pipe: Too many open files" 279 times; live workers capped at 257).
- `06f6e94d` sets `LimitNOFILE=65536` for PHP-FPM and restarts it when the
  drop-in changes. Capacity run 44886417491: 81,362 page requests, 0
  failures, p99 97.1 ms baseline / 115.0 ms during backups; 557 live
  workers, 1,622 descriptors. The run was marked failed only by one
  `/readyz` 503 at t=0 (off-site target probe in progress); the probe now
  waits for readiness before measuring. Install smoke 44886416024 passed
  with the new limit check. Report:
  [`2026-11-21-capacity-large-06f6e94-fpm-descriptor-fix.md`](docs/lab-results/2026-11-21-capacity-large-06f6e94-fpm-descriptor-fix.md).
- Confirming capacity run 44897996332 on `3def0129` passed: 70,715 page
  requests, 0 failures, p99 126.9 / 132.9 ms, slowest success 13.3 s.
- KVM run 44880219867 passed install, the five abrupt-loss scenarios, the
  WordPress-shaped database ENOSPC smoke and the SMTP alert smoke; the new
  backup-interrupted scenario failed only because its site name exceeded 32
  characters. After the fix, run 44886289678 passed it: the interrupted
  backup completed on recovery, both backups verified, the earlier one
  restored state A, and a fresh backup completed.

## Post-fix 500-site capacity run and new recovery smokes — 2026-11-21

- Capacity run 44852768241 on `fd14d657`: successful p99 fell from 9.3 s to
  112 ms and every pool reported, but 271/11,810 requests (2.29%) still timed
  out in bursts of eight (one per client) every ~17 s, a host-wide stall that
  predates the FPM fix. Report:
  [`2026-11-21-capacity-large-e19d737-after-fpm-fix.md`](docs/lab-results/2026-11-21-capacity-large-e19d737-after-fpm-fix.md).
  The probe gained a request timeline and a static-file probe.
- Ubuntu 24.04/Apache install smoke 44863669797 passed the new root-broker
  mid-seal restore smoke (job completed, state A, every file owned by the
  site account) and the identity repair smoke with a real SIGKILL at the
  database checkpoint. The AlmaLinux run failed the mid-seal smoke only
  because the host lacks `cmp`/`diff`; fixed.
- N-1 upgrade run 44863673113 passed, including the new whole-guest loss
  during `filesystem_migration`.
- KVM run 44863676671 failed in the existing customer-site smoke (a customer
  site creation did not complete within 180 s; no Go changes since the last
  pass). The smoke now prints the job as the administrator sees it.

## Installed-host suspension, ENOSPC, and alert evidence — 2026-11-21

- Site suspension smoke passed on AlmaLinux 9/Caddy (44860226545) and
  Ubuntu 24.04/Apache (44860227848): 503 with Retry-After, no PHP, pool
  removed, units recorded, database logins and deploys refused, full resume.
  Tenant isolation passed on both. Both runs then failed in the identity
  repair smoke because its 30 s write lock expired before the mapping
  commit; fixed in `16d205cd`.
- KVM run 44859646620 passed database restore ENOSPC and SMTP alert
  delivery/outage/retry on Rocky Linux 9; see
  [`2026-11-21-kvm-db-enospc-alerts-7e2a575.md`](docs/lab-results/2026-11-21-kvm-db-enospc-alerts-7e2a575.md).

## Diagnose 500-site HTTPS timeouts — 2026-11-21

- Run 44725885994's failures came in bursts across unrelated sites, and the
  sites missing FPM data formed contiguous blocks that moved between scrapes.
  Both point to a php-fpm-wide stall, not a single saturated pool.
- Reproduced in a 4-CPU Rocky Linux 9 container (PHP 8.0.30): one master,
  500 pools rendered from the `stepanel-sitectl` template, 8 clients at the
  profile's ~16 req/s, plus the panel's 16-worker status sweep every minute.
  Hangs that ran to the 15-second timeout came about 10 s after each sweep.
  That is the idle timeout of the ~500 workers the sweep had forked. php-src
  `fpm_pctl_on_socket_accept` skips spawning while any child is still idle,
  and a child that was just sent SIGQUIT still counts as idle until reaped.
  PHP 8.3 and master have the same logic.
- Fix: the counters-only broker probe reports an `ondemand` pool with no
  workers (and a live master) as `idle` without connecting. Same 300 s
  workload: waking sweep 5/5,048 stalled, passive sweep 1/5,184, no sweep
  1/5,186.
- Still open: the underlying php-fpm race remains at about 0.02% of requests
  for sites whose traffic gaps match the idle timeout. Decision (2026-12-25):
  raise managed `ondemand` pools from a 10 s to a 60 s idle timeout to reduce
  worker teardown frequency while still reclaiming idle processes. The exact-
  source 500-site capacity run must verify both zero timeout failures and
  memory use before the capacity gate can close. Capacity run 44848048837 on
  pre-fix source supplies a before-fix baseline; the 2026-12-21 failure on
  19ccf990 gives a current 10 s comparison.
- The before-fix run 44848048837 failed 193/9,903 site requests (1.95%), all
  15-second first-byte timeouts; FPM RSS averaged 3.4 GiB. Failure-correlated
  FPM samples showed only weak enrichment (28% of failures vs 17% of sites
  with a failed probe). Report:
  [`2026-11-21-capacity-large-e19d737-before-fpm-fix.md`](docs/lab-results/2026-11-21-capacity-large-e19d737-before-fpm-fix.md).

## Review cache-bypassing abrupt-loss drill — 2026-11-20

- Reviewed the artifacts of KVM drill
  [44735170833](https://github.com/cyberducttape/StePanel/actions/runs/44735170833)
  on `c3e37ebc` (Rocky Linux 9.9, `VM_DISK_CACHE: none`). Boot, install (20
  smoke/matrix checks), and all five abrupt-loss scenarios passed: file
  restore, database restore (safety backup reused, 8/8 tables matched), Git
  deployment (dead-letter, original release served), retention, and
  control-plane writes (write 679 kept after 679 acknowledged / 680
  attempted). Report:
  [`2026-11-20-kvm-abrupt-loss-operations-cache-none-c3e37eb.md`](docs/lab-results/2026-11-20-kvm-abrupt-loss-operations-cache-none-c3e37eb.md).
- The guest boot log shows `Failed to start Enable File System Quotas`, while
  quota enforcement still worked during install smoke; recorded for follow-up.
- One pass on non-current source; not physical power-loss evidence. The gate
  stays open.

## Verify customer workspace and file-manager review findings — 2026-11-20

- Confirmed the account-owner site form includes the WordPress setup fieldset;
  `sites.js` also tolerates forms that omit optional fields. Customer navigation
  uses hash-driven views and disables the operator dashboard's scroll spy.
- The customer-panel browser test verifies no uncaught page errors, WordPress
  form initialization, invalidation of a delayed file read after switching
  sites, and clearing/inerting stale directory actions while navigation is
  pending. The hosted `ui-e2e` job passed on code source
  [`d0ed0fa3`](https://github.com/cyberducttape/StePanel/commit/d0ed0fa361574e037760ecf90c1dd8e5ab14b11a)
  in CI run [44739044630](https://github.com/cyberducttape/StePanel/actions/runs/44739044630).
  Browser coverage includes Chromium and accessibility checks; it is not a
  cross-browser certification.
- Local `make check` passed for the concurrent file-read limiter. The later
  exact-source CI and installed-host results are recorded below. Production
  remains **NO-GO** pending the open release gates.
- The initial docs workflow caught a reference-check false positive from a
  regex written in the progress note. The wording was corrected; the docs
  workflow passed on updated `main` in run
  [44739502546](https://github.com/cyberducttape/StePanel/actions/runs/44739502546).
- Dedicated CI was first dispatched on code-equivalent source `1e66dc58` and
  passed. A later exact-source run on `de6f96f7` also passed; see the current
  CI section below.

## Current-source CI and installed-host smoke passed — 2026-11-20

- Source `de6f96f7a902833397820bc9dd3e8f720327ea73` passed CI integration
  [44741756748](https://github.com/cyberducttape/StePanel/actions/runs/44741756748)
  including the full Go suite, race tests, UI browser/accessibility job, and
  package checks; PR-CI
  [44741882511](https://github.com/cyberducttape/StePanel/actions/runs/44741882511),
  CodeQL [44741756870](https://github.com/cyberducttape/StePanel/actions/runs/44741756870),
  and documentation [44742113006](https://github.com/cyberducttape/StePanel/actions/runs/44742113006)
  also passed.
- The exact-source installed-host smoke
  [44741756889](https://github.com/cyberducttape/StePanel/actions/runs/44741756889)
  passed on AlmaLinux 9/Caddy/MariaDB. It passed one recovery-matrix iteration,
  including filectl, database/import/backup/restore recovery and broker
  interruption checks, and proved a restored WordPress application over HTTPS
  with an 8.929-second measured RTO. This is one host and one iteration; it
  does not close repeated recovery or physical-host failure gates. Production
  remains **NO-GO**.

## Bound concurrent file reads and directory listings — 2026-11-20

- Added a nonblocking admission limiter around authorized file reads and
  directory listings: four concurrent operations per tenant and 32 per panel
  process. Tenant identity comes from the resolved site-access capability,
  so requests across the tenant's different sites share the same budget.
  Saturation returns HTTP 429 and `Retry-After: 5`; active-only map entries
  are removed when requests complete.
- Regression tests cover per-tenant fairness, the host cap, reusable slots,
  idempotent release, empty-identity rejection, and the HTTP retry response.
  Focused package tests, the race-focused limiter tests, and `make check`
  passed. `make check` includes `go vet ./...`, the serial full Go suite, and
  the repository's local validation scripts. `DEVELOPMENT_PLAN.md` M0o records
  the six-host file-manager race result and the added concurrency bound.
  The hosted customer browser journey passed on code-equivalent source
  `d0ed0fa3`; its full Go CI job was still running. Installed-host validation
  of the new limiter remains pending. Production remains **NO-GO**.

## Reconcile installed-host evidence status — 2026-11-20

- Rechecked the tracked workflow handles. Installation smoke
  [44724016501](https://github.com/cyberducttape/StePanel/actions/runs/44724016501)
  is complete and successful on `6e80a189`, with one database-backed
  WordPress restore proof (RTO 5.022 s); it is not current-commit or repeated
  recovery evidence. The six-host 20-repeat cohort
  [44725816245](https://github.com/cyberducttape/StePanel/actions/runs/44725816245)
  remains in progress on `f464f79d`. Main has advanced to `634e99ce`; the
  changes since that cohort are in the capacity harness, documentation, and
  abrupt-loss workflow, so its host results need source mapping and review
  before counting.
- Abrupt-loss run using QEMU writeback
  [44731756198](https://github.com/cyberducttape/StePanel/actions/runs/44731756198)
  completed successfully on `94b90f5e`. Artifact review found all five
  injected-loss scenarios passed; the report is
  [`2026-11-20-kvm-abrupt-loss-operations-94b90f5.md`](docs/lab-results/2026-11-20-kvm-abrupt-loss-operations-94b90f5.md).
  This is one pass, with writeback caching, and does not close the gate. The
  cache-bypassing follow-up
  [44735170833](https://github.com/cyberducttape/StePanel/actions/runs/44735170833)
  and the 20-repeat cohort remain in progress. Exact-source CI Go tests and
  capacity profiling are also in progress. Recovery and production gates
  remain open.

## Investigate 500-site KVM capacity failure — 2026-11-20

- Reviewed the completed Rocky Linux 9 profile
  [44725885994](https://github.com/cyberducttape/StePanel/actions/runs/44725885994)
  and its uploaded report, JSON, capacity log, installation log, and guest
  console. Boot and installation passed; the 500-site, eight-client HTTPS
  phase failed with 196 first-byte timeouts among 9,658 site requests (2.03%).
  Both 512 MiB backup jobs completed in 22.1/40.7 seconds. `/api/sites` and
  `/api/jobs` remained responsive, with zero SQLite lock errors.
- At sampled peaks, FPM reported no saturated pools and a zero listen queue,
  but up to 96 of 504 sites lacked FPM samples and the 15-second scraper was
  not correlated with individual timeouts. CPU peaked at 99.3%; the available
  evidence does not establish the cause. No 500-site capacity claim is
  supported. Details and limits are in
  [`the reviewed report`](docs/lab-results/2026-11-20-capacity-large-f464f79.md).
- Improved the next-run capacity report to break request counts, errors, and
  HTTP statuses out by baseline and backup windows. Retained failed requests
  now include the most recent bounded per-site FPM/cgroup resource snapshot
  and its age. Added regression tests for window accounting, site-scoped FPM
  details, and missing sample reporting.
- Local verification: `python3 -m unittest deploy/lab/test_capacity_profile.py`
  passed 10 tests; Python compilation, `git diff --check`, and full `make
  check` passed (`go vet ./...` and all Go packages; root package
  119.779 seconds). A new
  exact-current-source 500-site KVM run is still required to collect the
  additional diagnostics and determine whether this is a code defect or a
  host/workload capacity boundary. M4 and production readiness remain open;
  production remains **NO-GO**.

## Current-source release validation — 2026-11-20

- Exact-source evidence for current code `94b90f5e7c24a5345e365076da387e962f4b917a`
  is in [release-evidence run 44731402244](https://github.com/cyberducttape/StePanel/actions/runs/44731402244).
  Its artifact confirms documentation, CI integration (including race tests,
  ENOSPC, recovery drills, database integration, and browser E2E), CodeQL, and
  the 6/6 N-1 upgrade matrix passed on identical source content. It recorded
  4/21 P0 gates complete and 17 incomplete; the scheduled six-host smoke and
  20-repeat recovery cohort were still in progress at report time.
- Current-code AlmaLinux 9/Caddy/MariaDB installed smoke
  [44724016501](https://github.com/cyberducttape/StePanel/actions/runs/44724016501)
  passed. I reviewed its uploaded host log: the installed WordPress
  database-backed HTTP recovery proof passed with measured RTO 5.022 s; the
  one-iteration recovery matrix, database outage/recovery, broker restart,
  worker interruption across import/backup/restore/termination, and account
  suspension recovery also passed. This is one host and one repetition only.
- N-1 upgrade matrix
  [44724039602](https://github.com/cyberducttape/StePanel/actions/runs/44724039602)
  passed all six jobs. It covered v0.6.0/v0.7.0 in disposable systemd
  containers and Ubuntu 24.04 QEMU/Apache guests, including verification
  interruption. This is one limited matrix run, not full upgrade certification.
  Six-host recovery cohort
  [44725816245](https://github.com/cyberducttape/StePanel/actions/runs/44725816245),
  and 500-site KVM capacity profile
  [44725885994](https://github.com/cyberducttape/StePanel/actions/runs/44725885994)
  are still running. The cohort has started its first six-host iteration; no
  full repetition is counted until all six jobs and their artifacts are
  reviewed.
- The scheduled six-host install smoke
  [44729127788](https://github.com/cyberducttape/StePanel/actions/runs/44729127788)
  passed on code-equivalent source `059ba72e`. All six Ubuntu 24.04,
  AlmaLinux 9, and Rocky Linux 9 Apache/Caddy combinations passed installed
  file-manager smoke, detached-package-process cgroup containment, installed
  WordPress recovery proof, and a one-iteration recovery matrix. Measured
  WordPress proof RTOs were 4.588–6.866 seconds. Details are in
  `docs/lab-results/2026-11-20-six-host-install-smoke-059ba72.md`.
  This remains one smoke pass, not the 20-repeat recovery cohort or a physical
  host power-loss certification.
- Re-ran the customer account-owner Playwright journey against a fresh binary
  built from current `main` (`c2f976ec`): 1/1 passed. The test verifies the
  WordPress controls initialize with no uncaught browser errors, delayed file
  reads cannot write across a site switch, and old directory rows are cleared
  and inert during navigation. This confirms the customer UI findings already
  fixed in `fdec5c05`/`0afc3c6e`; no additional code change was needed.
- Exact-source evidence generation initially hit the unauthenticated GitHub
  API rate limit locally; the authenticated evidence workflow completed and
  uploaded the artifact. No product failure was observed. An older-source
  recovery cohort was cancelled to free runners; its partial work does not
  count.
- QEMU abrupt-loss operation drill
  [44731756198](https://github.com/cyberducttape/StePanel/actions/runs/44731756198)
  completed on `94b90f5e`. All five injected guest-loss scenarios passed:
  file restore, database restore, Git deployment, retention, and control-plane
  writes. The database stayed unchanged immediately after the interrupted
  restore; retry used the first safety backup and matched all eight tables.
  See the [reviewed artifact report](docs/lab-results/2026-11-20-kvm-abrupt-loss-operations-94b90f5.md).
  This is one pass and not physical host power-loss certification.
- The initial abrupt-loss run uses QEMU `writeback`, so host page cache may
  preserve acknowledged writes after QEMU is killed. Updated the workflow to
  use `VM_DISK_CACHE=none` for follow-up testing and dispatched
  [run 44735170833](https://github.com/cyberducttape/StePanel/actions/runs/44735170833)
  for the same five scenarios. It later passed all five; see the entry
  "Review cache-bypassing abrupt-loss drill" above. `cache=none` strengthens guest-crash
  evidence but does not simulate physical host power loss.

## Current-code N-1 upgrade matrix passed — 2026-11-20

- N-1 matrix [44724039602](https://github.com/cyberducttape/StePanel/actions/runs/44724039602)
  completed 6/6 jobs on source `6e80a189`, whose non-Markdown tree matches
  current `main`. Both v0.6.0 and v0.7.0 were exercised in disposable systemd
  containers and Ubuntu 24.04 QEMU/Apache guests, with ordinary and verification
  interruption paths. All jobs passed.
- This does not certify populated installations, every supported OS/web-server
  combination, every rollback boundary, or a production release. The release
  decision remains **NO-GO** pending the open P0 gates.

## Verify database-restore command defenses and audit integrity — 2026-11-20

- Current-code-equivalent CI integration
  [44724016547](https://github.com/cyberducttape/StePanel/actions/runs/44724016547)
  passed the MySQL 8 client-command smoke and PostgreSQL restore smoke. The
  PostgreSQL test restored a valid custom archive, proved concurrent loader
  role grants are serialized across tenants, and rejected plain SQL and the
  literal `\!`, `\copy`, and `\o` meta-commands without changing the live
  database. Fixtures assert their exact backslash bytes; earlier doubled-slash
  fixtures are excluded from evidence.
- The same run passed the full suite and race tests, and its non-Markdown tree
  matches current `main`. Current-source CodeQL
  [44730175604](https://github.com/cyberducttape/StePanel/actions/runs/44730175604)
  passed. Production remains **NO-GO** because installed-host recovery,
  capacity, repeated failure drills, and other P0 evidence remain incomplete.

## Retry transient package-mirror failures in host test setup — 2026-11-20

- The N-1 run [44712444760](https://github.com/cyberducttape/StePanel/actions/runs/44712444760)
  had a container interruption case fail before StePanel upgrade execution:
  Ubuntu's package mirror returned HTTP 520 while the lab installed its
  `rclone` prerequisite. Updated both installed-host lab scripts to use apt's
  bounded `Acquire::Retries=3` for index and package downloads, so a transient
  mirror response is retried rather than recorded as an installer failure.
- `bash -n` and CI-equivalent `shellcheck -S warning -x -P SCRIPTDIR` passed for
  both modified scripts; `git diff --check` and full `make check` passed (root
  package 119.644 seconds). The original N-1 workflow was cancelled after
  diagnosis; its other matrix cases were incomplete and did not count as a
  result. The retry fix awaits the current-source N-1 run below.
- Current-source N-1 upgrade smoke [44724039602](https://github.com/cyberducttape/StePanel/actions/runs/44724039602)
  and six-host install smoke [44724016501](https://github.com/cyberducttape/StePanel/actions/runs/44724016501)
  are queued. CI integration [44724016547](https://github.com/cyberducttape/StePanel/actions/runs/44724016547)
  has started; CodeQL [44724016529](https://github.com/cyberducttape/StePanel/actions/runs/44724016529)
  and documentation [44724016486](https://github.com/cyberducttape/StePanel/actions/runs/44724016486)
  remain queued. Obsolete queued checks and long-running host tests on older
  commits were cancelled to free runner capacity; their incomplete results
  are not counted. No host certification result is claimed. Production
  remains **NO-GO**.

## Revalidate pushed source and start installed-host smoke — 2026-11-20

- On exact source `498f214235bdb5a30013f9d04ae0e9e5716e4854`, `make check`
  passed generated API artifacts, shell and helper contracts, `go vet ./...`,
  and all Go packages; the root package completed in 120.039 seconds. The
  action-pin policy check also passed.
- Dispatched the standard six-host installation smoke against that exact SHA:
  [run 44722820266](https://github.com/cyberducttape/StePanel/actions/runs/44722820266).
  It is queued at host selection; no installation or recovery result is
  counted yet. This standard smoke is one iteration and does not satisfy the
  20–50 repetition release gate.
- Exact-source CI integration, CodeQL, and documentation runs are also queued.
  The release evidence report on this SHA correctly distinguishes queued
  checks from running jobs and records 4/21 P0 gates complete, 17 incomplete.
  Production remains **NO-GO**.

## Evidence report job-state accuracy — 2026-11-20

- Fixed the release evidence generator so queued, waiting, running, completed,
  and unrecognized GitHub Actions jobs are reported as distinct states. A
  queued CI job is no longer misleadingly counted as running or incomplete
  execution evidence.
- Added tests for state classification and rendered summaries. `go test
  ./internal/evidence -count=1`, `go test -race ./internal/evidence -count=1`,
  `git diff --check`, and full `make check` passed. The full check included
  generated API validation, helper and shell contracts, `go vet ./...`, and
  all Go packages.
- Exact-source hosted CI and host certification for the resulting commit are
  pending; this change does not close any production certification gates.
  Production remains **NO-GO**.

## Run CI-equivalent race suite and inspect upgrade failure — 2026-11-20

- `go test -p 1 -race -timeout 15m ./...` passed all packages on the current
  code. The root package took 790.988 seconds; the focused audit race test also
  passes. An initial local run with `GOMAXPROCS=2` and a 10-minute timeout
  expired at the root-package limit, with the final test just starting; this
  was a too-short local limit, not a failure in that test. The CI command's
  15-minute package timeout completed successfully.
- Inspected N-1 run
  [44712444760](https://github.com/cyberducttape/StePanel/actions/runs/44712444760)
  on source `50e73c7d`: v0.6.0 QEMU passed; the v0.7.0 container with
  verification interruption failed before upgrade execution because Ubuntu
  package fetch returned HTTP 520. One QEMU case is still running and four
  matrix cases are queued. This is an external package-mirror failure, not a
  product result; re-run that case after the matrix terminates. The source is
  not equivalent to current main, so none of its passes certify current code.
- Exact-source local report for `6940c2bc` at 10:38 UTC remains **NO-GO**:
  4/21 P0 gates complete, 17 incomplete, and 0/9 executable checks complete
  on equivalent hosted source. Current-source install smoke
  [44716595496](https://github.com/cyberducttape/StePanel/actions/runs/44716595496),
  CI integration [44716264869](https://github.com/cyberducttape/StePanel/actions/runs/44716264869),
  CodeQL [44716447796](https://github.com/cyberducttape/StePanel/actions/runs/44716447796),
  and capacity run [44711012147](https://github.com/cyberducttape/StePanel/actions/runs/44711012147)
  are queued or still running; the capacity run is on older source.
- No production gate is closed by the software race suite. Repeated installed
  recovery, physical/uncushioned host loss, broad ENOSPC, current-source
  WordPress restore proof, capacity, live alert delivery, and current-source
  N-1 evidence remain open.

## Harden audit scan cadence and refresh exact-source status — 2026-11-20

- Changed the audit full-scan due check so a future-dated persisted timestamp
  (for example, after a host clock rollback) forces a full-chain verification
  instead of delaying scans until wall time catches up. Added deterministic
  fresh/expired/future timestamp tests. Audit tests and `go test -race
  ./internal/audit -count=1` pass; full `make check` passes on the change
  (root package 118.6 seconds).
- Exact-source release evidence for
  [`c18e2a1d`](https://github.com/cyberducttape/StePanel/commit/c18e2a1d51d1f40809227259e9b1014913e8912c)
  generated at 10:06 UTC reports **NO-GO**, 4/21 P0 items complete, 17
  incomplete, 0/9 executable checks complete, and 6 checks without equivalent
  source evidence. CI integration, CodeQL, and documentation are queued for
  this code change. Installation/recovery and capacity runs still available
  are on older code trees and do not count.
- Local installed-host certification cannot run under this account:
  `/dev/kvm` is not writable by the user and `sudo -n` requires interactive
  authentication. The certification scripts only mutate disposable guests,
  but hosted KVM evidence is still needed; no host gate is claimed from local
  unit tests.
- Pushed audit and plan changes as `c18e2a1d`, authored by Stephan Loesevitz.

## Verify audit tamper detection and customer UI findings — 2026-11-20

- Added `TestAppendPeriodicallyVerifiesSameSizeSameMtimeAuditTampering`. It
  preserves the audit file size and mtime, expires the signed full-scan
  checkpoint, alters a middle event, and verifies that the next append fails
  without changing the tampered ledger. The focused regression and
  `go test ./internal/audit -count=1` both pass. This covers local periodic
  detection; independent off-host checkpoints and installed alert delivery
  remain separate production evidence gaps.
- Full `make check` passed on `807d680455f2c57953f76d4e4f6c8f694faa397a`:
  generated API artifacts, shell/helper contracts, `go vet ./...`, and
  `GOMAXPROCS=2 go test -p 1 -timeout 10m ./...`; the root package took
  119.6 seconds. This progress update changes documentation only.
- Rechecked the reported customer workspace and file-manager issues. They are
  already fixed in source: the customer create form includes WordPress fields
  and the initializer handles optional markup; file-editor context is bound to
  site/path/generation; folder navigation clears old rows and makes actions
  inert while loading. Existing Playwright coverage exercises account-owner
  initialization, delayed reads across a site switch, and stale-row clearing.
  The local browser test skipped because no seeded E2E host was configured;
  its E2E job passed on code-equivalent UI source in run
  [44710979526](https://github.com/cyberducttape/StePanel/actions/runs/44710979526).
- Pushed as `c83727f1` (`test: catch same-metadata audit tampering`) with the
  requested author identity. Focused CI integration and exact-source release
  evidence runs are queued:
  [44714460763](https://github.com/cyberducttape/StePanel/actions/runs/44714460763),
  [44714473301](https://github.com/cyberducttape/StePanel/actions/runs/44714473301).

## Verify capacity-report fix and current-source checks — 2026-11-20

- `make check` passed on `ae5b003a00be21150c00292df876fa84e67af0cd`, including
  API artifact validation, shell/helper contracts, `go vet ./...`, and
  `GOMAXPROCS=2 go test -p 1 -timeout 10m ./...`. The root package completed
  in 119.5 seconds. The specifically reported
  `TestGitStageQuotaIsSkippedOnlyInDevelopment` also passed independently in
  6.0 seconds; its earlier long wait is not reproduced on this tree.
- CodeQL [44710979906](https://github.com/cyberducttape/StePanel/actions/runs/44710979906)
  and Documentation [44710979560](https://github.com/cyberducttape/StePanel/actions/runs/44710979560)
  passed on the code-equivalent source. CI integration
  [44710979526](https://github.com/cyberducttape/StePanel/actions/runs/44710979526)
  completed its UI E2E job successfully; its Go job was cancelled before
  completion. Installation smoke
  [44710979561](https://github.com/cyberducttape/StePanel/actions/runs/44710979561)
  remains queued.
- The account-owner UI E2E job passed. A current-main N-1 upgrade matrix
  [44712444760](https://github.com/cyberducttape/StePanel/actions/runs/44712444760)
  was dispatched on `50e73c7d` and is queued; prior passing upgrade runs are
  historical and do not verify the current installer or schema.
- The corrected 500-site KVM profile
  [44711012147](https://github.com/cyberducttape/StePanel/actions/runs/44711012147)
  is running on the exact code tree at `ae5b003a`; its unit test passed before
  provisioning. The earlier run `44699996203` failed only while aggregating
  differently shaped samples and emitted no measurements. No capacity limit
  is certified; host recovery and N-1 release gates remain open.

## Reconcile installed evidence with current source — 2026-11-20

- The phase-instrumented 500-site run
  [44699996203](https://github.com/cyberducttape/StePanel/actions/runs/44699996203)
  on `3acc333c` completed site setup and workload collection but failed during
  report aggregation. The summary helper unpacked admin samples as four-field
  tuples although they contain three fields, so no report artifact was
  produced. Added a regression test covering both site and admin sample
  shapes; all 8 capacity-probe unit tests pass locally. A full profile rerun is
  still required, and the old run provides no usable capacity measurements.
- Generated the exact-source release report for `4ff67a09` at 09:20 UTC. It
  recorded **NO-GO**, 4 complete and 17 incomplete P0 items, with 9 executable
  checks incomplete and 6 without equivalent-source evidence. Current
  installed-host and capacity runs had not produced reviewed results.
- Compared source trees instead of relying on labels in older notes. The
  successful one-host WordPress/cgroup run `44686046786` is from `e1195ccc`;
  22 non-Markdown files changed between that source and current `main`,
  including production file-manager/helper code. The successful upgrade matrix
  `44663143624` is from `3f2580b`; 50 non-Markdown files changed since it.
  Those results are valid for their recorded sources but are not current-source
  certification.
- Corrected `DEVELOPMENT_PLAN.md` and `docs/V1_PRODUCTION_GATES.md` to mark the
  old runs as historical, distinguish runtime-equivalent from exact-source
  results, and retain the required reruns as open. Current release evidence
  still awaits exact-source CI, installed recovery, upgrade, and capacity
  results. Production remains **NO-GO**.
- `bash scripts/check-action-pins.sh` passes; documentation references, links,
  and whitespace checks pass against these corrections.

## Customer website workspace and file-manager race regressions — 2026-11-20

- Rechecked the reported initialization and cross-context file actions on
  current `main` (`6a88aae6`). The customer template includes the WordPress
  fields; file reads and mutations carry their originating site/path/generation;
  folder navigation clears prior rows, invalidates the editor, and makes the
  toolbar inert while the new listing is pending.
- Built a fresh binary from this checkout and ran
  `STEPANEL_E2E_GREP='customer panel: views, file manager and accessibility'
  scripts/e2e-ui-test.sh /tmp/stepanel-ui-current`. The seeded account-owner
  browser flow passed (1/1), including no page errors, WordPress form
  initialization, a delayed read across a site switch with no cross-site
  write, stale-row clearing, and accessibility checks.
- These findings are already fixed and their regression coverage is already in
  the repository; this run adds current-source local evidence. M0y remains
  separate from host certification and production remains **NO-GO** pending
  the open installed-host gates.

## Alert retry persistence across restart — 2026-11-20

- Added a regression that records a webhook outage in the durable alert
  outbox, closes/reopens the control-plane database, verifies pending/failure
  status and retry attempts survive, advances the retry deadline, and confirms
  the event can be marked delivered. This covers database restart recovery,
  not delivery through a real installed SMTP/webhook endpoint.
- Focused normal and race-enabled tests passed. Full `make check` passed on
  the change (root package 119.695s), including generated API validation,
  shell contracts, `go vet ./...`, and all packages.
- M3 remains open until installed-host delivery, endpoint outage/recovery, and
  operator-visible status are exercised against configured endpoints.

## Correct PostgreSQL restore attack fixtures — 2026-11-20

- Review of `deploy/lab/dbctl-restore-pg-smoke.sh` found its purported
  `\\!`, `\\copy`, and `\\o` inputs encoded two literal leading backslashes.
  The smoke could reject plain SQL while never testing the actual `psql`
  client commands named in the test and plan. Earlier PostgreSQL smoke passes
  are not counted as evidence for those exact commands.
- Corrected the inputs to single-backslash `\!`, `\copy`, and multiline `\o`
  fixtures. Added an in-smoke assertion that rejects fixture strings unless
  they start with exactly one backslash. The extracted fixtures passed the
  assertion locally, including the multiline case; `bash -n`, ShellCheck, and
  `git diff --check` passed.
- Applied the same fixture-integrity check to the MySQL/MariaDB import smoke
  for both `\!` and `\.` commands. `bash -n`, ShellCheck, smoke-workflow bounds,
  and a local single-backslash fixture check pass; database execution remains
  part of hosted integration CI.
- The corrected real-server test has not yet run. A current-source CI run must
  pass the PostgreSQL restore smoke before this security regression can be
  considered verified.
- On exact source `0caad3f4`, `make check` passed API artifact validation, shell
  contracts, `go vet ./...`, and all Go packages (root package 119.6s). The
  current hosted integration run is queued. This host has no MySQL server or
  `mysql` OS account, so both real-server database-client smokes remain
  unverified locally.

## Recovery cohort snapshot — 2026-11-20

- The older-source 20-repeat cohort
  [44686066552](https://github.com/cyberducttape/StePanel/actions/runs/44686066552)
  on `e1195ccc` completed repetition 1 across all six OS/web-server pairs.
  All six jobs and their uploaded smoke logs passed review. The second
  repetition has three host jobs running and three queued. Its outputs show
  cPanel import, backup/restore/termination interruption, and account
  suspension recovery passing for that source. It predates current
  file-manager changes, so none of these results count for current `main`.
- The full six-host matrix
  [44701903618](https://github.com/cyberducttape/StePanel/actions/runs/44701903618)
  on `f35e4b71` remains in its first repetition. The 20-repeat cohort
  [44702646288](https://github.com/cyberducttape/StePanel/actions/runs/44702646288)
  on `a7594a45` also remains in its first repetition. Both use non-current
  source trees; no complete repetition is counted for current `main`.
- Code-equivalent current-source installation smoke
  [44710979561](https://github.com/cyberducttape/StePanel/actions/runs/44710979561)
  remains queued. Exact-source CI, recovery, and capacity evidence are tracked
  in the current progress entry above. Production remains **NO-GO**.

## Reverify customer workspace and file-context regressions — 2026-11-20

- Confirmed the reported customer UI defects are fixed in current `main`
  (`f35e4b71`, a documentation-only descendant of UI-tested source
  `3acc333c`): WordPress creation fields are supported in the customer form
  and guarded when absent; editor sessions bind the site/path/revision;
  navigation invalidates pending reads, clears stale rows, and disables folder
  actions while loading; inventory failures preserve the distinction between
  unavailable and empty.
- Exact-source browser E2E and accessibility job passed in
  [CI run 44699909154](https://github.com/cyberducttape/StePanel/actions/runs/44699909154).
  It includes the account-owner workspace, page-error assertions, delayed
  cross-site read, stale folder navigation, and verification that no write is
  sent to the newly selected site. Local `npm run test:unit` passed 17/17.
- The installed-host smoke and current 500-site KVM profile for this commit
  were still running at review time; no host-readiness or capacity conclusion
  is drawn from the UI result. Production remains **NO-GO** pending the open
  release gates in [`docs/V1_PRODUCTION_GATES.md`](docs/V1_PRODUCTION_GATES.md).

## Review exact-source 500-site capacity failure — 2026-11-20

- Confirmed run [44686066350](https://github.com/cyberducttape/StePanel/actions/runs/44686066350)
  completed as **failure** on exact source `e1195ccc`. It recorded 184 of
  9,791 site requests timing out at 15 seconds; successful site p99 was
  8,074.5 ms. Both 512 MiB backups completed, admin APIs remained responsive,
  and no SQLite lock errors appeared.
- Reviewed its JSON/Markdown artifacts and added
  [`the diagnostic report`](docs/lab-results/2026-11-20-capacity-large-e1195ccc.md).
  FPM telemetry showed no saturation, but was available for only 473/504
  sampled sites. Host CPU peaked at 99.9%; available memory remained at least
  7,901 MiB. This does not prove the cause, so no worker or capacity defaults
  were changed. `DEVELOPMENT_PLAN.md` and the authoritative production-gate
  table now describe the run as failed rather than in progress.
- Next capacity evidence needs TCP/TLS/web-server/PHP stage timings, per-site
  availability for every expected pool, and a repeated exact-release run after
  the bottleneck is isolated. Capacity remains uncertified; production remains
  **NO-GO**.
- Added those missing probe measurements: client/TCP setup, TLS handshake,
  time-to-first-byte, response transfer, failure phase counts, and bounded site
  names for unavailable/saturated FPM probes. Regression tests exercise each
  failure phase and telemetry aggregation; `python3 -m unittest
  deploy/lab/test_capacity_profile.py` passed 7 tests, and Python compilation
  passed. The probe has not yet been rerun on a host.

## Reject stale customer file-editor writes — 2026-11-20

- File reads now return a SHA-256 content revision. The editor binds it to the
  selected site/path, sends it as `If-Match`, and receives HTTP 409 if content
  changed before save. The customer can intentionally reload the latest
  version. Both the development store and the descriptor-relative production
  file helper enforce the revision; unconditional upload behavior remains
  available when no revision is supplied.
- Added local-store/API/helper regressions, a production-helper contract test,
  and browser coverage for conflict and reload. `make check` passed, including
  `go vet ./...`, all Go packages, generated API checks, and shell contracts.
  `npm run test:unit` passed 17/17; ShellCheck, shell/JS syntax, and
  `git diff --check` passed.
- The focused customer browser E2E passed against a freshly built binary
  (1/1). Exact-source CI passed the full Go/race and UI suites in
  [44697055872](https://github.com/cyberducttape/StePanel/actions/runs/44697055872);
  CodeQL [44697055748](https://github.com/cyberducttape/StePanel/actions/runs/44697055748),
  documentation [44697055795](https://github.com/cyberducttape/StePanel/actions/runs/44697055795),
  and release evidence [44697340919](https://github.com/cyberducttape/StePanel/actions/runs/44697340919)
  passed. Installed-host validation
  [44697055839](https://github.com/cyberducttape/StePanel/actions/runs/44697055839)
  is still running. Release remains **NO-GO** pending the P0 host recovery, application
  recovery, alert-delivery, and capacity gates in
  [`docs/V1_PRODUCTION_GATES.md`](docs/V1_PRODUCTION_GATES.md).

## Stabilize race-suite lease-renewal regression — 2026-11-20

- Exact-source CI [44690329247](https://github.com/cyberducttape/StePanel/actions/runs/44690329247) on `c127e212` exposed a race-only test failure: the 90 ms lease expired during SQLite work before renewal began. The test was adjusted to use a 2-second lease and a 5-second simulated restore, preserving the multiple-renewal assertion while allowing loaded CI scheduling.
- The focused race test passed five consecutive local runs. The full race suite then passed on exact source `0afc3c6e` in CI [44697055872](https://github.com/cyberducttape/StePanel/actions/runs/44697055872); CodeQL, documentation, and release evidence also passed. Installed-host validation [44697055839](https://github.com/cyberducttape/StePanel/actions/runs/44697055839) is still running. The N-1 upgrade matrix [44692262234](https://github.com/cyberducttape/StePanel/actions/runs/44692262234) completed successfully. The 500-site profile [44686066350](https://github.com/cyberducttape/StePanel/actions/runs/44686066350) completed with a site-request failure and is documented above; the six-host recovery cohort [44686066552](https://github.com/cyberducttape/StePanel/actions/runs/44686066552) remains active.

## Diagnose the 500-site capacity failure with per-site runtime evidence — 2026-11-20

- Reviewed completed Rocky Linux 9 profile [44674647682](https://github.com/cyberducttape/StePanel/actions/runs/44674647682), source `8382e9c4`. The 500-site run failed with 210/9,609 site requests timing out at 15 seconds; management API and job-list p99 stayed below 23 ms, two 512 MiB backups completed, available host memory stayed above 7.8 GiB, and SQLite lock errors were zero. This is evidence against the proposed 500-site envelope; it is not an exact-current-source result and does not isolate the site request bottleneck. Recorded full measurements and limitations in [`the lab report`](docs/lab-results/2026-11-20-capacity-large-8382e9c.md).
- Extended the capacity probe to scrape authenticated `/metrics` every 15 seconds and retain bounded per-site PHP-FPM saturation/queue/worker/slow-request metrics and cgroup CPU/memory use, along with scrape failures and sample age. Aggregation now preserves separate PHP-version pools instead of overwriting metrics for the same site. Added regression coverage for multiple pools, missing resource limits, failed scrapes, and bounded HTTP diagnostics.
- Local evidence: `python3 -m unittest deploy/lab/test_capacity_profile.py` passed 5 tests; Python compilation and `git diff --check` passed. Exact-source CI [44684486774](https://github.com/cyberducttape/StePanel/actions/runs/44684486774) on `3ee6aba2` passed Go tests and UI E2E, then was cancelled during race testing by the follow-up probe fix. Installed smoke [44684486808](https://github.com/cyberducttape/StePanel/actions/runs/44684486808) was cancelled after the same probe defect was confirmed in the capacity run. Next: commit and push the corrected probe, rerun installed-host validation, then rerun the 500-site KVM profile, inspect per-site diagnostics, and measure a targeted correction. M4 remains open; production remains **NO-GO**.

## Fix installed package-containment probe environment — 2026-11-20

- Exact-source KVM capacity run [44684499265](https://github.com/cyberducttape/StePanel/actions/runs/44684499265) and recovery cohort [44685011516](https://github.com/cyberducttape/StePanel/actions/runs/44685011516) both stopped in the shared install smoke before workload/recovery checks: `stepanel-appctl` could not locate the probe's temporary Composer executable because the smoke inherited a restricted `PATH`.
- Set an explicit deterministic Composer lookup path for the temporary probe and added a shell-contract check. Local bash syntax, ShellCheck, cgroup contract, shell contract, and diff checks pass. The failed cohort used this same source and is not counted; a new exact-source installed smoke, recovery cohort, and capacity run must follow the fix.

## Exact-source installed cgroup and WordPress recovery proof — 2026-11-20

- Installed-host smoke [44686046786](https://github.com/cyberducttape/StePanel/actions/runs/44686046786) passed on `e1195ccc` for AlmaLinux 9/Caddy/MariaDB. The probe launched a detached Composer child, confirmed it shared the transient unit and site slice, verified task/runtime/memory limits, and confirmed the child exited when the unit stopped. The installed WordPress database-backed HTTP proof passed with measured RTO 5.273 seconds; the recovery matrix passed one iteration.
- Exact-source CI [44686046784](https://github.com/cyberducttape/StePanel/actions/runs/44686046784), CodeQL [44686046899](https://github.com/cyberducttape/StePanel/actions/runs/44686046899), and documentation [44686046789](https://github.com/cyberducttape/StePanel/actions/runs/44686046789) passed. The 20-repeat six-host cohort [44686066552](https://github.com/cyberducttape/StePanel/actions/runs/44686066552) and instrumented 500-site capacity run [44686066350](https://github.com/cyberducttape/StePanel/actions/runs/44686066350) remain in progress. One host iteration does not close those gates; production remains **NO-GO**.

## Add installed-host package descendant containment probe — 2026-11-20

- Added `deploy/lab/site-package-cgroup-smoke.sh` and wired it into the
  installed-host smoke after applying a site's resource slice. It invokes the
  real `stepanel-appctl composer-install` path using a temporary fake Composer
  executable, launches a detached session, confirms its `/proc` cgroup matches
  the transient unit, checks the unit's site slice and task/runtime bounds,
  verifies the site slice has an effective memory limit, stops the unit, and
  checks the detached process is no longer running. The existing Composer
  executable is restored on normal exit and the disposable host is the target
  for this privileged integration probe.
- Added shell syntax coverage to `make shell-contract-check` and added the
  probe to CI ShellCheck. Local `make shell-contract-check`, ShellCheck of the
  new probe, `scripts/check-action-pins.sh`, and `git diff --check` passed. The
  probe cannot be exercised on this non-systemd development host; exact-source
  installed-host execution is required before M0i can claim host evidence.

## Current-source install recovery evidence — 2026-11-20

- The exact-source AlmaLinux 9/Caddy/MariaDB installation and one-iteration
  recovery run [44679148230](https://github.com/cyberducttape/StePanel/actions/runs/44679148230)
  passed on code `9f8c75ac`, which is identical in non-Markdown files to
  current `main`. Its installed smoke passed control-plane DB outage
  recovery, file-manager and PHP-FPM checks, cPanel and database client-command
  restore checks, broker interruption, app lifecycle, worker interruption
  during import/backup/restore/database restore/termination, account
  suspension, and deployment checks. Installed WordPress recovery proof
  passed with measured RTO 5.084 seconds. This is one iteration on one host
  combination; it does not satisfy Gate 5's repeated six-host cohort or prove
  physical host power-loss durability.
- Exact-source release evidence [44682232548](https://github.com/cyberducttape/StePanel/actions/runs/44682232548)
  reports installation smoke passed and production NO-GO (4/21 P0 gates
  complete). Its generated report is downloadable from the workflow run.
- Dispatched ordinary CI against exact current main source
  [44682398082](https://github.com/cyberducttape/StePanel/actions/runs/44682398082)
  to replace the prior older-source result in release evidence; it is still
  running. The six-host 20-repeat cohort [44662607070](https://github.com/cyberducttape/StePanel/actions/runs/44662607070)
  and Rocky Linux capacity rerun [44674647682](https://github.com/cyberducttape/StePanel/actions/runs/44674647682)
  are also still running and are not counted as passed.

## Fix exact-source staticcheck failure — 2026-11-20

- Exact-source CI integration for `4ef3514a` passed the UI E2E/accessibility,
  race, and tmpfs ENOSPC stages, then failed `staticcheck` on seven
  `SA4006` reports: pre-lock authorization capabilities were assigned but
  intentionally replaced after lock acquisition, and a test marshal error
  was overwritten before checking.
- Kept both pre-lock and post-lock authorization checks; changed the first
  check to discard its unused capability and made the post-lock value the one
  used for mutations. The test now checks each JSON marshal result directly.
- Evidence on the working tree: `go run honnef.co/go/tools/cmd/staticcheck@2026.1 ./...`
  passed; focused tenant/lifecycle tests passed; full `make check` passed
  (vet, all Go packages, API artifacts, shell contracts). Commit `9f8c75ac`
  is pushed with the requested author identity. Exact-source CI integration
  [44679148277](https://github.com/cyberducttape/StePanel/actions/runs/44679148277)
  passed both jobs, including static analysis, race tests, recovery drills,
  real tmpfs ENOSPC recovery, MySQL restore/ENOSPC/server-kill checks,
  PostgreSQL restore privileges, Python deployment, container and manifest
  validation, and the browser E2E/accessibility suite.
- The exact-source AlmaLinux 9/Caddy installation smoke and the large KVM
  capacity rerun are still running; neither is counted as passed. Production
  remains **NO-GO**; M0i and host-certification gates remain incomplete.

## Bind customer site creation to its reserved tenant — 2026-11-20

- Site-creation admission now records the site tenant after customer assignment
  is reserved. The worker validates that immutable tenant before work and again
  after acquiring its site lock. Old unbound jobs fail closed when tenancy is
  configured.
- Added a regression that moves a reserved site to a different tenant before
  worker execution; the queued creation is refused before host changes. Updated
  existing customer provisioning fixtures to use the durable tenant contract.
- Evidence: `make check` passed after the change (vet, all Go packages, API
  artifacts, and shell contracts); focused site-creation and tenant-binding
  tests passed. Hosted exact-source CI is pending.
- The tenant-binding code now covers site operations, Node deployment, backup
  create/restore/rehearsal, termination, cPanel/WPress restore, and site
  creation. M0i still requires review of remaining direct job kinds and
  installed-host cgroup containment evidence; production remains **NO-GO**.

## Bind queued archive restores to their admitting tenant — 2026-11-20

- cPanel and WPress durable restore payloads now include the destination site's
  tenant snapshot captured before queue admission. Workers fail closed for old
  unbound payloads when account ownership is configured, and compare the
  snapshot again after acquiring the site lock before validating or applying
  the import.
- Added reassignment regressions for both archive workflows. The tenant-bound
  backup/termination changes from the preceding commit remain covered by the
  full crash-recovery suite.
- Evidence: focused import reassignment tests passed; `make check` passed,
  including `go vet ./...`, all Go packages, shell contracts, and API artifact
  checks. This is local evidence; hosted exact-source checks will run after
  commit.
- M0i remains partial: site creation and installed-host cgroup behavior still
  require work/evidence. Overall release remains **NO-GO**.

## Investigate 500-site capacity profile failure — 2026-11-20

- Reviewed the Rocky Linux 9 KVM profile [44663139216](https://github.com/cyberducttape/StePanel/actions/runs/44663139216)
  and its report, capacity log, installation log, and guest console. Boot and
  installation passed; the 500-site capacity phase failed with 202 non-success
  HTTPS responses out of 9,829 and long p99 tails. Both 512 MiB backups
  completed within 40 seconds; measured admin APIs and SQLite lock-error count
  were healthy. The artifact does not retain response details, so the 202
  responses have not been attributed to a product or workload cause.
- Added a source-labeled evidence report at
  [`2026-11-20-capacity-large-3f2580b.md`](docs/lab-results/2026-11-20-capacity-large-3f2580b.md)
  and improved `capacity-profile.py` to retain bounded response status counts,
  failure samples, and connection diagnostics. Three fast unit tests cover
  HTTP errors, connection failures, and the response-detail bound; the KVM
  capacity workflow runs them before its long host drill. A rerun is required;
  no 500-site capacity certification is claimed.

## Extend immutable tenant binding to backup and termination jobs — 2026-11-20

- Backup create, scheduled backup, backup restore, scheduled/manual recovery
  rehearsal, and site-termination payloads now snapshot the site's tenant at
  admission. Workers reject a missing/changed tenant binding and recheck after
  acquiring site mutation locks where applicable. Durable worker protocol v5
  prevents v4 and older workers from silently ignoring the expanded payload
  contract.
- Added regression coverage for reassignment during admin backup restore and
  termination. Crash drills and cross-process lock tests retain recovery
  behavior, including the final termination boundary where site ownership has
  already been removed. That exception requires the same admin job's existing
  journal to show site-state removal and refuses a site that has been
  reassigned.
- Evidence: `make check` passed (`go vet ./...`, all Go packages, API artifact
  check, shell syntax, and cgroup/runtime contracts); focused termination
  crash, interruption, reassignment, and cross-process lock tests passed;
  docs reference check (90 documents) and link check passed. Hosted checks for
  this commit are pending.
- M0i remains partial: other site-bound durable job kinds and installed-host
  cgroup evidence are still open. Overall production release remains NO-GO
  until the documented host certification gates pass.

## Bind queued site mutations to their admitting tenant — 2026-11-20

- Site-operation and Node-deployment admission now stores the site tenant ID
  in the encrypted job payload. Workers compare it with durable current site
  ownership and the actor's current tenant before invoking a typed executor;
  Node deployment repeats the check after acquiring its site mutation lock.
  Signed webhook deployments also retain and verify the tenant snapshot when
  account ownership is configured.
- Jobs from a prior payload contract that lack tenant binding cannot be
  executed as customer mutations; interrupted operations may still enter their
  recovery path. The durable worker protocol version advanced from 2 to 3 so
  an older worker cannot accept the new job contract.
- Regression tests transfer both a member and site between tenants after
  enqueue, and verify that site-operation and Node-deployment workers refuse
  the old job while the authorization helper accepts a newly queued job for
  the new tenant.
- Verification on this worktree: focused authorization/site-operation/Node
  tests passed; focused race tests passed; `go vet ./...` passed; full `make
  check` passed, including API artifact checks, shell contracts, vet, and all
  Go packages. This is local evidence only; hosted exact-source CI is pending.
- Remaining M0i work includes binding the other durable job kinds and
  installed-host tests proving detached package/build descendants remain
  contained by their transient systemd cgroups.

## Exact-source CI, KVM crash recovery, and N-1 upgrade results — 2026-11-20

- Exact-source CI integration [44665400225](https://github.com/cyberducttape/StePanel/actions/runs/44665400225) passed 2/2 jobs on `8556e9fe`: full Go tests and coverage floors, race tests, repository recovery and tmpfs ENOSPC drills, MySQL restore/ENOSPC/server-kill checks, PostgreSQL restore privilege checks, security/static scans, container/Helm/Terraform validation, and browser E2E. Browser E2E passed 24 tests with one skipped test; the seeded customer journey exercised WordPress form startup, inventory retry, delayed cross-site editor response, and refusal to write to the newly selected site. CodeQL passed on the same source.
- Reviewed the abrupt-loss artifact for [KVM run 44662674624](https://github.com/cyberducttape/StePanel/actions/runs/44662674624), source `64281ca`. One guest kill/reboot passed for file restore, database restore, Git deploy, backup retention, and control-plane writes; the install phase passed 19 smoke/matrix checks. Database content remained at its pre-restore state immediately after restart, then the retry completed using the first safety backup and matched all eight tables. See [`2026-11-20-kvm-abrupt-loss-operations-64281ca.md`](docs/lab-results/2026-11-20-kvm-abrupt-loss-operations-64281ca.md). QEMU used `writeback` caching, so this is not physical host power-loss evidence; the one-off checks do not satisfy the repeat requirement or cover ENOSPC during database restore/import/publication.
- N-1 upgrade run [44663143624](https://github.com/cyberducttape/StePanel/actions/runs/44663143624) passed 6/6 jobs for v0.6.0 and v0.7.0: containers and Ubuntu 24.04 QEMU/Apache guests, with and without verification interruption, followed by documented downgrade and repeat upgrade. Product code and upgrade scripts match `8556e9fe`; the tested commit differs in docs and the CI manual-dispatch line. See [`2026-11-20-upgrade-matrix-3f2580b.md`](docs/lab-results/2026-11-20-upgrade-matrix-3f2580b.md). During the broken-candidate scenario, automatic installer rollback reported host recovery incomplete; the successful result required the documented operator downgrade procedure. This does not certify automatic rollback on populated customer hosts or other distributions.
- At this update, the 20-repeat six-host recovery cohort [44662607070](https://github.com/cyberducttape/StePanel/actions/runs/44662607070) was still running (2 planning jobs passed, six host shards active, no failed shard), as was the Rocky Linux 9 KVM capacity profile [44663139216](https://github.com/cyberducttape/StePanel/actions/runs/44663139216). No partial cohort result is counted. Release remains **NO-GO**.

## Reviewed six-host recovery iteration — 2026-11-19

- Downloaded and inspected all six host logs from exact-source installation run [44516615547](https://github.com/cyberducttape/StePanel/actions/runs/44516615547). Each reported `recovery matrix passed (1 iteration(s))`, survived worker interruption during import/backup/restore/database restore/termination, passed broker recovery checks, and completed the installed WordPress database-backed HTTP proof.
- Recorded host-specific measured WordPress proof RTOs (4.756–7.106 seconds) and the systemd-container/test boundary in [`2026-11-19-six-host-recovery-64281ca.md`](docs/lab-results/2026-11-19-six-host-recovery-64281ca.md). Updated the M1/M2 plan and authoritative P0 gate evidence date. This is one pass per host, not the required 20–50 repeated cohort or physical-host certification.
- CI integration on the same code tree (run [44662602622](https://github.com/cyberducttape/StePanel/actions/runs/44662602622)) had passed UI E2E and was still running the race suite at this update. The 20-repeat cohort [44662607070](https://github.com/cyberducttape/StePanel/actions/runs/44662607070), abrupt-loss KVM drills [44662674624](https://github.com/cyberducttape/StePanel/actions/runs/44662674624), 500-site capacity profile [44663139216](https://github.com/cyberducttape/StePanel/actions/runs/44663139216), and N-1 upgrade matrix [44663143624](https://github.com/cyberducttape/StePanel/actions/runs/44663143624) had not completed; no result is counted yet.
- Local `make check`, documentation link/reference validation, and the exact-source initial CodeQL/documentation checks passed. Production remains **NO-GO** pending reviewed results and the other open P0 gates.

## Exact-source main validation and recovery certification — 2026-11-19

- Fast-forwarded the clean main worktree to `64281ca87391c54038547b8b9dc002701b2ae125`; the change includes typed executors for all queued site operations, backup naming/layout and encryption package extraction, and accessibility fixes across every site-workspace tab. The customer workspace and file-manager context fixes from M0y are included in this ancestry.
- Local `make check` passed on `64281ca` (API artifact freshness, shell contracts, `go vet ./...`, and serialized `go test -p 1 -timeout 10m ./...`).
- Exact-source installation smoke [44516615547](https://github.com/cyberducttape/StePanel/actions/runs/44516615547) passed all six Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 Apache/Caddy combinations (7/7 jobs). This is an install smoke, not the full repeated recovery cohort.
- Exact-source CodeQL and documentation checks passed; release evidence [44521384715](https://github.com/cyberducttape/StePanel/actions/runs/44521384715) records 4/21 P0 requirements complete and a **NO-GO** decision. The report correctly does not count older host-cohort or quota runs as equivalent source evidence.
- Started exact-source CI integration [44662602622](https://github.com/cyberducttape/StePanel/actions/runs/44662602622), the 20-repeat six-host installed recovery cohort [44662607070](https://github.com/cyberducttape/StePanel/actions/runs/44662607070), and KVM abrupt-loss drills [44662674624](https://github.com/cyberducttape/StePanel/actions/runs/44662674624). These were still running/queued at this update; no result is counted. Guest termination does not establish physical host power-loss durability.
- Next: inspect each exact-source run and artifact, fix any reproduced defect before continuing, then update the release-gate table only with reviewed evidence. Physical power loss, ENOSPC during database restore/publication/import, live alert delivery, and measured capacity remain open unless the corresponding evidence proves otherwise.

## cPanel migration destination plan and recovery evidence — 2026-10-31

- Added a separate `STEPANEL_CPMOVE_MAX_UPLOAD_BYTES` setting (default 40 GiB,
  maximum 40 GiB) without increasing ordinary restore uploads. Archive expanded
  size, entry count, filesystem metadata overhead, database growth, and free
  space checks remain independently enforced.
- Added an authenticated destination-plan API and dashboard step. It resolves
  imported domain names against current site placements/filesystem paths,
  checks target ownership, existing domain routes, MySQL compatibility, and
  capacity, then signs the reviewed archive/target/database/mapping state.
  Import rejects stale/missing previews and the worker repeats capacity and
  conflict checks after the site mutation lock. The CLI now follows the same
  inspect → plan → import contract; generated SDK and completions were updated.
- After import, the migration report fetches per-site recovery status and shows
  the last verified backup, measured rehearsal duration, observed recovery
  point age, recurring rehearsal/application-proof configuration, and
  confidence. The normal site recovery panel also labels observed RPO age and
  measured RTO clearly.
- Verified boundaries: import still does not update public DNS or prove the
  destination's public TLS/HTTP route. The WordPress proof is a disposable
  application rehearsal, and not a pre-activation customer-facing staging
  site. The report and operations docs state these limits instead of implying
  cutover is verified. A site needs a backup schedule and enabled application
  proof for recurring application-level recovery drills.
- Focused destination-plan/config tests and JavaScript syntax checks passed.
  The first full `make check` exposed a legacy no-upload-ceiling fixture after
  the new cPanel limit was introduced; that case was corrected so an explicit
  zero limit still rejects chunked uploads before reading. Final validation:
  `make check` passed (API artifact freshness, shell contract, vet, full Go
  suite), and focused `go test -race` passed for destination plan/token and
  upload admission. `npm run test:unit` passed (17/17), and both changed
  browser modules passed `node --check`. Browser E2E and installed-host 40
  GiB, WordPress, DNS/TLS, and scheduled recovery drills were not run here.

## HTTP 503 incident correlation — 2026-10-31

- Extended the site systemd resource snapshot with active/substate/result and
  cgroup v2 `memory.events` OOM/OOM-kill counters. The helper validates the
  systemd-provided cgroup path before reading it; unsupported/unreadable
  counters remain explicitly unavailable.
- Added a compact 503 evidence panel to the site incident view. It summarizes
  the bounded access-log sample and relates it to current PHP-FPM counters,
  systemd/cgroup state, host and WordPress database probes, quota headroom,
  recent web-server errors, TLS status, and the most recent deployment.
  Cumulative counters and independent sample times are called out; the view
  does not claim causation or render request paths/client addresses in the
  summary.
- Added a status-parsing regression and extended the browser journey with 503,
  saturated FPM, OOM-counter, and deployment evidence fixtures.
- Initial local checks passed: `bash -n deploy/integrations/stepanel-appctl`,
  `node --check web/static/sites.js`, `git diff --check`, focused Go tests,
  full `make check`, and all 17 JavaScript unit tests. The Playwright journey
  was discovered but skipped because this environment has no seeded E2E server
  and credentials. Exact-source CI remains pending. Cgroup/systemd behavior
  still needs installed-host checks on supported distributions.

## Risky configuration change plans and after-state proof — 2026-10-31

- Expanded the shared preview contract used by PHP runtime/resources, route
  apply/delete, certificate issuance, Caddy `.htaccess` translation, WordPress
  staging promotion, and Git release rollback. Confirmation dialogs show
  structured before/proposed data, effects, validation commands with their
  automated/manual status, recoverability, expected interruption outcomes,
  and the proof expected after completion. Preview content is rendered as
  text, with a 64 KiB display bound.
- PHP profile and resource UI messages now report returned applied/pending
  state and the applied values. Route and Caddy mutation responses include
  verification timestamps/checks. Git rollback reports active and retained
  releases. Certificate jobs reread the installed lineage and only complete
  successfully when the leaf certificate matches the requested hostname and
  is unexpired; results include the lineage digest and verification time.
- Added change-plan, Git rollback-plan, and certificate evidence regressions
  plus browser E2E coverage for rendering the review dialog. Focused Go tests,
  JavaScript syntax checks, all 17 JavaScript unit tests, and final-tree
  `make check` passed. Playwright discovered the new E2E case but skipped its
  execution because this environment has no authenticated seeded E2E server.
- Preview gating is limited to the listed workflows. Other risky mutations
  that lack an expiring preview remain open work; expected interruption
  behavior shown in a preview describes the implemented subsystem contract
  and does not constitute host-level crash certification.

## cPanel migration plan, TLS inventory, and rollback evidence — 2026-10-31

- Extended the cpmove preflight and downloadable JSON/Markdown reports with
  bounded public TLS certificate metadata: hostnames, expiry, validity, and
  SHA-256 fingerprint. Certificate PEM and private-key contents are never
  included, and the report states that destination TLS was not installed or
  verified.
- Added explicit DNS source/destination status and preserved the cutover
  checklist. The archive scan detects zone files, but destination provider
  records are not queried; reports identify this as `not_compared` and do not
  claim a record-level diff or DNS verification.
- Import results now expose recovery transaction IDs and checkpoints for
  archive validation, prior-site snapshot, filesystem activation, database
  restore, mailbox staging, route changes, application rehearsal, and rollback
  boundary. Failure compensation checkpoints now survive function return, and
  the job response no longer replaces actual rollback evidence with a generic
  `not_reached` state.
- Existing migration planning continues to include domain/document-root maps,
  source/destination database version checks, optional read-only PHP extension
  comparison, mailbox inventory/validation, per-component dispositions, and
  staged-vs-unsupported behavior.
- Validation passed: focused cpmove Go tests, `node --check` for the changed UI
  and E2E spec, all 17 JavaScript unit tests, and `make check` (API artifacts,
  shell/cgroup checks, `go vet ./...`, and full serialized `go test ./...`).
  Authenticated Playwright E2E was not run in this environment. DNS record
  value comparison and live destination TLS verification remain explicit
  evidence gaps; exact-source hosted CI is pending.

## Per-site evidence-based recovery confidence — 2026-10-31

- The recovery API now reports a confidence level and five explicit checks:
  archive verification, database restore, application boot/HTTP probe,
  synthetic database transaction, and offsite restore. Each successful check
  carries the exact backup identity and timestamp; restore checks also carry
  measured elapsed time. Remote upload alone remains a warning, not proof of
  offsite recoverability.
- Archive-only rehearsals now remain `unverified`; they do not promote the
  database, application, or synthetic-transaction stages. Application proof
  is counted only when it covers the newest backup. Configured offsite storage
  must have a recorded restore for the newest backup before full confidence is
  reported.
- Built-in WordPress recovery proof now writes a cryptographically random
  option value with WP-CLI, reads it back, and requires an exact match. The
  database belongs to the disposable proof site and is removed during teardown.
  Broker action validation, mutation fencing, and timeout classifications are
  covered by regression tests.
- The site lifecycle view surfaces the confidence and evidence level. The
  Backups view shows the full evidence ladder, latest successful test time,
  exact tested recovery point, measured rehearsal duration, and remote restore
  time.
- Validation passed: focused recovery and broker Go tests, focused recovery
  HTTP tests, `go test -race ./internal/recovery ./internal/rootbroker`, all
  17 JavaScript unit tests, and `make check` (API artifact check, shell/cgroup
  contracts, `go vet ./...`, and full serialized `go test ./...`). The two
  changed Playwright recovery tests were discovered but skipped because this
  environment has no authenticated seeded E2E server. Exact-source hosted CI
  and authenticated browser E2E remain pending. This feature does not close
  the installed-host recovery certification gates.

## Separate 1.0 release scope from competitive hosting roadmap — 2026-10-31

- Kept 1.0 focused on the documented operator-managed single-host contract and
  its existing production gates. Repeated installed-host application recovery
  remains a 1.0 blocker; file-manager parity, first-party mail, reseller
  billing, DNSSEC, identity integrations, PITR, and clustering do not become
  implicit release blockers.
- Added post-1.0 M7/M8 acceptance criteria for migration fidelity and
  dispositions, target-side migration proof, the full WordPress lifecycle,
  customer file-manager parity, DNS zone/DNSSEC support, a mail ownership ADR,
  provider functions, identity, PITR, clustering, and stronger tenant
  isolation. Ordered product work starts with migration and WordPress
  confidence, then panel parity, then enterprise/distributed capabilities.
- Clarified that the current importer, WordPress beta workflows, offsite
  backups, and tenant controls are foundations; partial or beta capabilities
  are not certified end-to-end customer lifecycle support.
- Documentation link and code-reference checks passed for all 90 current
  Markdown documents; `git diff --check` passed. No product code or feature
  behavior changed in this planning update.

## Node deployment authorization, recovery, and typed execution — 2026-10-31

- Node deployment jobs now persist whether admission used an API token and its
  token ID. Worker execution revalidates token status, expiry, account
  ownership, and current `site:deploy` scope. Worker-owned checkpoint fields
  supplied in the enqueue request are discarded.
- Before changing state, the worker persists a bounded snapshot of `.nvmrc`,
  app manifests, rollback manifest, and the proxy configuration. It records
  each step as applying/applied. A retry first compensates from that snapshot
  under the new durable job lease and site fencing token. Compensation uses a
  bounded context that survives operation cancellation only while ownership is
  still valid; after lease loss it refuses host mutations and leaves recovery
  state for the next claimant. Invalid prior manifests fail closed, and
  rollback handles both Apache and Caddy proxy configuration.
- Removed Node deployment's synthetic HTTP handler replay. The API handlers
  and durable worker now call shared typed services for Node selection, app
  activation, and proxy deployment, passing the typed authenticated principal;
  each service enforces the current deploy-scope policy. This closes the
  Node-specific portion of the handler-replay debt; the six other listed
  `site.operation` routes remain tracked under M0s/M0e.
- Added regressions for token revocation before worker execution, forged
  checkpoint fields, recovery at each step boundary, and refusal to roll back
  after durable lease loss. Focused tests and `go vet ./...` pass; focused
  Node deployment tests also pass under the race detector. The first full
  check after introducing typed principals exposed three app-deploy unit tests
  that bypassed the authentication middleware; their fixtures now provide the
  authenticated administrator identity. Focused app/Node regressions and the
  corrected full `make check` pass, including vet and the full serialized Go
  suite (root package completed in 87.7 seconds). Focused app/Node regressions
  also pass under `go test -race` on the final typed-principal form.
- This does not certify host crash recovery or prove every multi-resource
  failure sequence. Interrupted Node deployments are compensated and retried
  from a durable snapshot; an unavailable/lost lease leaves explicit recovery
  state rather than authorizing a stale worker to mutate host state.

## Lease-recovery contract and durable queue measurements — 2026-10-31

- Clarified M0l's recovery contract: lease fencing only prevents stale durable
  job commits; it cannot undo a filesystem, database, service, or provider side
  effect. Before production certification, each mutating job/broker/provider
  action must be inventoried by operation ID, with idempotency or reconciliation
  rules, journal transitions around each effect, and injected kills immediately
  before/after effects. Recovery must inspect actual external state and end in
  completed, compensated, or operator-intervention state.
- Source inspection found the legacy root-broker site-create journal uses
  `site-create-<site>` as its journal ID instead of receiving the durable job
  ID. This is now an explicit open identity-contract gap in
  `DEVELOPMENT_PLAN.md`; no claim is made that all broker mutations use a
  unique operation ID or have complete crash certification.
- Refreshed queue evidence on production source `ec88c85` with 30 claims per
  queue-depth sample at 1k/10k/100k rows, `EXPLAIN QUERY PLAN`, and three runs
  each of target and saturated dashboard/two-worker contention. Direct claim
  p95/p99 measurements are now emitted by the multi-worker benchmark and the
  report is in
  [`2026-10-31-queue-claim-benchmark-ec88c85.md`](docs/lab-results/2026-10-31-queue-claim-benchmark-ec88c85.md).
- At 100k queued rows, production indexes measured 211.1 ms mean, 218.9 ms
  p95, and 220.8 ms p99; a temporary ordered index was slower (223.1 ms mean,
  260.4 ms p95, 271.7 ms p99), so no production query/index change was made.
  Under saturated two-worker/two-poller load, claim p99 ranged 62.7–85.1 ms;
  no claim, busy, re-arm, or session errors occurred. The 19–20 target-profile
  claim samples per run are too few for stable tail estimates.
- This is local synthetic evidence, not queue capacity certification. Real
  backup/restore/migration load, supported-host measurements, long-duration
  WAL pressure, and crash/restart validation remain open under M0u and the
  release gates. No destructive host tests were run. `go vet ./...` and
  `make check` pass on this change. A custom race-instrumented contention
  benchmark exceeded 90 seconds under race overhead and was stopped; it is not
  counted as a passing race result.

## Recovery proof isolation, worker compatibility, and login limiter capacity — 2026-10-31

- Recovery-proof commands now receive a minimal environment containing only a
  fixed PATH/locale and the requested site/stage. They are refused when the
  panel process is root, and bounded child output is discarded rather than
  copied into durable errors. A regression sets known session, encryption,
  and audit secrets in the parent and checks the child cannot read them; it
  also verifies child stderr is not preserved.
- Worker heartbeats now persist a durable job-protocol version. Readiness
  requires matching protocol, release version, and commit. External mode
  persists the panel-required contract in SQLite; workers verify it before
  publishing a heartbeat, and all durable job admission fails closed without
  a compatible live worker. Migration, worker-startup, mismatch, and
  admission regressions are added.
- Login limiter capacity now uses an O(1) LRU list: a full bounded table
  admits a new key while preserving recently active keys. A capacity test
  verifies the recent key remains throttled after eviction.
- Validation passed: `go vet ./...`, `go test -race ./internal/auth`,
  `go test ./internal/...`, focused root-package regressions for proof
  environment isolation and worker compatibility/admission, and the complete
  serialized suite `GOMAXPROCS=2 go test -p 1 -timeout 10m ./...` (latest root
  package run completed in 72 seconds). Focused root race tests for the worker
  contract and proof process also pass. Hosted exact-source CI has not yet
  been run.
- Remaining work in this finding set: six site-operation routes still replay
  HTTP handlers. M0s in `DEVELOPMENT_PLAN.md` tracks typed-executor extraction
  and its authorization/recovery acceptance criteria.

## Exact-source CI coverage correction — 2026-10-31

- CI run `41261054648` passed formatting, release checks, vet, the full Go
  suite, disk-exhaustion drills, and UI E2E, but failed the 95% audit-package
  coverage gate at 94.8%. CodeQL and documentation checks passed on the same
  source; installation smoke was still running at the time of this update.
- Added audit regressions for a symlinked log path, an audit-path inspection
  failure, and a dedicated checkpoint key with a missing chain key. The audit
  package now measures 95.0%, and its 95% gate passes locally. Full hosted CI
  for the correction is pending.

## Independent audit-checkpoint signing key — 2026-10-31

- Production config validation now refuses an audit checkpoint destination
  without `STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY`. The existing key-length and
  independence checks remain active; fallback to the chain key is available
  only in nonproduction compatibility use.
- Added production configuration regression coverage for missing and dedicated
  keys. Focused config and audit checkpoint tests and `make check` pass.
- This protects key separation in StePanel configuration; the checkpoint key
  remains process-accessible and should be moved to a separate KMS/HSM identity
  for stronger compromise isolation.

## Audit-chain append integrity — 2026-10-31

- The signed audit-state cache now records the validated log size and nanosecond
  modification time. An append fully checks every event HMAC and adjacent chain
  link when either changes, and performs a full check at least every 15 minutes
  while writes continue. Old cache records safely fall back to full checking.
- Added a regression that edits one byte in a middle event, keeps the JSONL
  length unchanged, and verifies the next append fails without extending the
  tampered log. `go test ./internal/audit -count=1`, `go test -race
  ./internal/audit -count=1`, and `make check` pass.
- Limitation: periodic append-triggered checks do not establish off-host
  immutability or prove resistance to an attacker able to rewrite both file
  contents and filesystem metadata. Independently administered signed
  checkpoints remain necessary for that threat model.

## Bounded cPanel archive resources — 2026-10-31

- Inspection and extraction independently enforce 50,000 tar headers, 64 MiB
  of retained path bookkeeping, and 128 path components. Capacity reservations
  include 4 KiB per unique extracted path object in addition to expanded bytes.
- Added regressions using a gzip archive with 50,001 empty files, independent
  extraction entry/path limits, metadata-budget rejection, and per-object
  capacity accounting. `go vet ./...`, focused regressions, the full
  `GOMAXPROCS=2 go test -p 1 -timeout 10m ./...` suite, and `make check` pass.
- Limitation: the per-object filesystem-overhead allowance is an admission
  estimate. It does not replace a quota-controlled staging filesystem or
  establish host inode-exhaustion behavior.

## Bounded tenant file listings — 2026-10-31

- Removed the root-owned full-list temporary file from `stepanel-filectl`.
  Directory enumeration now runs as the site account through an `O_NOFOLLOW`
  directory descriptor, reads no more than 5,001 entries, streams output under
  a 2 MiB broker cap, and has a 10-second deadline. The broker serializes
  read-only file requests per tenant across sites.
- Added parser coverage for explicit truncated-source markers and an installed
  host smoke that lists a 10,000-entry directory, asserting the 5,001-record
  output bound and 10-second deadline. Local Go package tests, Bash syntax,
  ShellCheck, Python syntax, a 10,000-entry bounded-output fixture, and docs
  reference checks pass. The installed-host smoke has not yet run locally.

## PostgreSQL restore interpreter boundary — 2026-10-31

- PostgreSQL backups are now emitted as custom-format `pg_dump` archives and
  stored as `databases/<name>.dump`. The privileged restore helper uses
  `pg_restore` under `stepanel_dbload` with the database-owner role and rejects
  plain SQL scripts, preventing psql client commands from being interpreted.
  A root-owned persistent `flock` now serializes PostgreSQL restore and
  interrupted-restore role grant/revoke sequences across helper processes.
  The PostgreSQL installed-server smoke now attempts `\!`, `\copy`, and
  `\o` payloads and attempts cross-tenant `SET ROLE` during a blocked
  concurrent restore. It verifies marker files are absent, the other tenant's
  role cannot be assumed, and the original database remains unchanged.
- The updated helper and PostgreSQL smoke pass `bash -n`, ShellCheck, and
  `git diff --check`; documentation references also validate. Live PostgreSQL
  behavior remains unrun locally and needs the hosted integration result.
- `GOMAXPROCS=2 go test -p 1 -timeout 10m ./...`, `go vet ./...`, Go
  formatting, Bash syntax, ShellCheck, documentation reference/link checks,
  and `git diff --check` passed locally. This workstation has no PostgreSQL
  client/server, so the live PostgreSQL smoke remains dependent on CI.
  Existing PostgreSQL plain-SQL backup archives are intentionally not accepted
  for database restore; the source must be available to create a custom-format
  backup. Exact-source hosted CI is pending for these changes.

## Current validation update — 2026-10-31

- Current code source is `77c355a1f04771cce316284d9323754d1cab9480` (the
  working tree is clean; no product code changed during this validation).
  Focused production-authentication and database-backed TOTP replay tests pass.
  `go test -race ./internal/rootbroker/... ./internal/operations/...` passes
  (Go reported cached results). A fresh 60-second `FuzzNormalizeName` run
  passed 449,099 executions and found no failure. `go vet ./...` also passed
  in the earlier `make check` invocation; that full invocation timed out in
  `TestGitStageQuotaIsSkippedOnlyInDevelopment`, whose isolated rerun passed.
  The complete repeated Go suite is being run by the hosted reliability
  workflow below, rather than duplicated during the installed-host run.
- The exact-source hosted 20-repeat recovery cohort
  [41191938794](https://github.com/cyberducttape/StePanel/actions/runs/41191938794)
  completed repetition 1/20 with all six Ubuntu 24.04, AlmaLinux 9, and Rocky
  Linux 9 Apache/Caddy combinations passing. Repetition 2/20 was in progress
  with no failed shards at the time of this update. The cohort remains open;
  one repetition is not certification.
- A local Rocky Linux 9 KVM full-matrix attempt used source `77c355a`, QEMU
  10.2.1, a 4 GiB/four-vCPU guest, and `cache=none`. It ran for 12,637 seconds
  before the host OOM killer terminated QEMU; the guest console also recorded
  a CPU soft-lockup warning. Confirmed checkpoints through
  `terminate:services` passed. The `terminate:site-state` scenario had reached
  its setup/backup/restore stages, but its termination recovery result and
  later checkpoints were not recorded. This attempt is **interrupted and not
  counted** toward any recovery gate. The result and host-resource limitation
  are documented in
  [`2026-10-31-rocky9-kvm-oom-interrupted.md`](docs/lab-results/2026-10-31-rocky9-kvm-oom-interrupted.md).
- Production status remains **NO-GO**. No product source changed during this
  validation; this entry records test evidence and limitations only.

## Independent audit-checkpoint key rotation — 2026-10-31

- Exact current commit `950837d19fd87760182c6ffe3907fb9d400b9c38` passes local
  `go fmt ./...`, `go vet ./...`, the full Go suite three times, and the full
  race suite. `FuzzNormalizeName` passed a 60-second run (819,437 executions);
  focused race runs for `internal/rootbroker` and `internal/operations` also
  pass. The exact-source release-evidence artifact is
  [41192195978](https://github.com/cyberducttape/StePanel/actions/runs/41192195978).
  The 20-repeat installed-host cohort
  [41191938794](https://github.com/cyberducttape/StePanel/actions/runs/41191938794)
  is now running its first six-host repetition; it has not completed and does
  not yet count toward the repeated-recovery gate.

- After the single-host smoke below, the scheduled exact-code six-host matrix
  [41189484718](https://github.com/cyberducttape/StePanel/actions/runs/41189484718)
  passed all Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 combinations with
  Apache and Caddy. Every host passed one interrupted-workflow matrix and an
  installed WordPress restore probe (5.269–7.308 s RTO). Reviewed diagnostics
  and limitations are in
  [`2026-10-31-six-host-install-matrix-1e6db18.md`](docs/lab-results/2026-10-31-six-host-install-matrix-1e6db18.md).
  This is one iteration per combination, not the required 20–50 repeats or
  power-loss certification.

- Added a dedicated `STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY`, separate from the
  local audit-chain HMAC and session key. New checkpoints use signature
  version 2; version 1 checkpoint verification remains supported.
- Durable checkpoint publication now loads a bounded historical keyring from
  `STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR`. It rejects invalid IDs, excessive
  key counts/sizes, symlink/non-regular key files, weak key lengths, and
  group/other-writable storage. A stored old checkpoint remains verifiable
  after the active checkpoint signing key changes, without changing the local
  audit-chain key.
- Installer and runtime configuration propagate the optional key/keyring
  settings; installation docs describe root ownership, service-group read
  access, permissions, and the checkpoint-only rotation procedure. Removed a
  duplicate M0l section from `DEVELOPMENT_PLAN.md` and retained its open
  destructive-operation idempotency, journal, and crash-test criteria.
- `make check` passes, including API artifacts, shell contracts, `go vet ./...`,
  and the complete Go suite. Audit-package coverage is 95.0%, its race suite and
  the root checkpoint/config race tests pass, as do `bash -n install.sh`, the
  GitHub Action SHA check, and `git diff --check`. The first hosted CI attempt
  on `e8a1889` found a test-fixture permissions mismatch caused by runner umask;
  the fixture now explicitly sets modes. Exact-source CI integration
  [41186123944](https://github.com/cyberducttape/StePanel/actions/runs/41186123944),
  CodeQL [41186123895](https://github.com/cyberducttape/StePanel/actions/runs/41186123895),
  documentation [41186123910](https://github.com/cyberducttape/StePanel/actions/runs/41186123910),
  and release evidence
  [41186233296](https://github.com/cyberducttape/StePanel/actions/runs/41186233296)
  pass on `1353378`. The installed-host smoke
  [41185781415](https://github.com/cyberducttape/StePanel/actions/runs/41185781415)
  was later canceled when a newer source was pushed and is not counted as
  evidence. The exact final source `1e6db185e5fc77e034280e9182d30e47c562c190`
  passed CI integration [41187605734](https://github.com/cyberducttape/StePanel/actions/runs/41187605734),
  CodeQL [41187605838](https://github.com/cyberducttape/StePanel/actions/runs/41187605838),
  documentation [41187605775](https://github.com/cyberducttape/StePanel/actions/runs/41187605775),
  and an AlmaLinux 9/Caddy/MariaDB installed-host smoke
  [41187605802](https://github.com/cyberducttape/StePanel/actions/runs/41187605802).
  The subsequent six-host matrix completed one recovery iteration and a
  WordPress restore proof on every supported OS/web-server pair. Neither run
  configured a checkpoint remote or exercised remote publication. See the
  [single-host result](docs/lab-results/2026-10-31-almalinux9-install-1e6db18.md)
  and [six-host results](docs/lab-results/2026-10-31-six-host-install-matrix-1e6db18.md).
  Remote-provider append-only and outage/recovery evidence remains open;
  changing `STEPANEL_AUDIT_KEY` remains unsupported because the event chain
  has no per-record key IDs.

## Durable remote audit-checkpoint publication — 2026-10-31

- Added an optional daily scheduler that admits one `audit.checkpoint` durable
  job per UTC day. The worker signs the verified audit-chain head and binds it
  to its durable job ID.
- The job persists the exact signed checkpoint before remote I/O. It uploads
  with rclone immutable semantics, reads the remote object back under a 64 KiB
  cap, compares exact bytes, verifies the signature, then records a signed
  `audit.checkpoint.published` outcome. A simulated upload that succeeds
  remotely but returns an error is resolved through read-back.
- Added target/key-ID validation, installation environment propagation, and
  installation documentation. The destination is opt-in; operators must use
  separately administered storage to establish independent evidence.
- Local evidence so far: focused publication/config tests passed; race tests
  passed for `internal/audit`, `internal/rootbroker`, and `internal/operations`.
  Full `make check` passed, as did focused race tests and the audit package
  coverage floor (95.3%). Exact-source CI [41182651721](https://github.com/cyberducttape/StePanel/actions/runs/41182651721),
  CodeQL [41182651731](https://github.com/cyberducttape/StePanel/actions/runs/41182651731),
  and documentation [41182651795](https://github.com/cyberducttape/StePanel/actions/runs/41182651795)
  passed on `ccb58c9`. Its exact-source installed-host smoke
  [41182651772](https://github.com/cyberducttape/StePanel/actions/runs/41182651772)
  passed one AlmaLinux 9/Caddy/MariaDB install and recovery run. This does not
  establish repeated crash recovery or remote checkpoint-provider behavior.
- Remaining gaps: provider-side append-only policy verification, remote
  outage/recovery evidence, and release-level proof that the destination is
  independent. Local audit-chain key rotation remains unsupported. M0l and
  production readiness remain open.

## Signed audit-checkpoint artifact primitive — 2026-10-31

- Added an audit checkpoint format binding a verified event-chain sequence,
  final hash, UTC timestamp, key ID, and operation ID. Creation serializes with
  the audit writer, verifies the complete chain and authenticated state, and
  refuses empty or tampered logs. Independent verification uses a key-ID
  indexed historical keyring and rejects missing keys or modified fields.
- Added tests for creation, JSON round-trip, historical key lookup, tampering,
  empty logs, and corrupted chains. `go test ./internal/audit`,
  `go test -race ./internal/audit`, and `go vet ./internal/audit` passed.
- Added `FuzzNormalizeName` to the scheduled fuzz workflow; a 60-second local
  run passed 1.94 million executions with no failure.
- Hosted CI on `53593d7` passed browser E2E, CodeQL, documentation, and release
  evidence, but failed the enforced audit-package coverage floor (94.1% vs
  95%). Added checkpoint invalid-field and identity rejection cases; package
  coverage is now 95.2%, and the exact coverage gate passes locally. `make
  check` passed on the follow-up source. Exact source `d5fe183` then passed CI
  [41179096619](https://github.com/cyberducttape/StePanel/actions/runs/41179096619),
  CodeQL [41179096643](https://github.com/cyberducttape/StePanel/actions/runs/41179096643),
  documentation [41179096618](https://github.com/cyberducttape/StePanel/actions/runs/41179096618),
  and release evidence [41179959544](https://github.com/cyberducttape/StePanel/actions/runs/41179959544).
  CI's coverage, full Go, race, recovery, tmpfs ENOSPC, database, deployment,
  and UI checks all passed. The initial coverage failure is resolved.
- Exact source `eaa51a81fd011f1539dc4a905de56b87315b6b9e` passed complete CI
  [41180461643](https://github.com/cyberducttape/StePanel/actions/runs/41180461643),
  CodeQL [41180461695](https://github.com/cyberducttape/StePanel/actions/runs/41180461695),
  documentation [41180461626](https://github.com/cyberducttape/StePanel/actions/runs/41180461626),
  release evidence [41180486632](https://github.com/cyberducttape/StePanel/actions/runs/41180486632),
  and the three-repeat/recovery run [41180463963](https://github.com/cyberducttape/StePanel/actions/runs/41180463963).
  The CI integration included the full race suite, recovery and tmpfs ENOSPC
  drills, MySQL/PostgreSQL restore checks, static analysis, container checks,
  and browser E2E. Exact-source installed-host smoke
  [41180461647](https://github.com/cyberducttape/StePanel/actions/runs/41180461647)
  remains in progress.
- Added a scheduled/manual reliability workflow for `go test ./... -count=3`
  and the isolated recovery-drill script, each with explicit test limits. Its
  first exact-source hosted run [41180463963](https://github.com/cyberducttape/StePanel/actions/runs/41180463963)
  passed both steps. The existing PR integration also runs the full race suite
  and separate recovery and ENOSPC steps. The workflow passes action-pin and
  release-tree checks locally.
- Local exercise of the scheduled commands passed: the three-repeat full suite
  passed all packages (root package 225.7 s). All four recovery-drill groups
  passed; using the pre-existing Go cache reduced the first drill from 150 s
  to 2 s, with the remaining drills at 2–3 s. Removed the script's forced cold
  `/tmp` cache so CI and operators reuse their configured Go build cache.
- This is a format/verification primitive only. It is not yet scheduled or
  journaled as a durable job, not published to independent storage, and has no
  verified remote acknowledgement or production key-rotation policy. M0l stays
  open and production remains **NO-GO**. On this worktree, final `make check`
  passed (API artifact check, shell contracts, `go vet ./...`, and all Go
  packages), and `FuzzNormalizeName` passed a 60-second run. The checkpoint
  artifact and fuzz target are covered by the exact-source hosted checks above;
  durable off-host publication remains unimplemented.

## Per-claim job lease fencing — 2026-10-31

- Added a random, per-claim fencing token to durable jobs and a schema migration
  for existing control-plane databases. The token is separate from the worker
  name and is omitted from JSON/API output.
- Claim renewals, progress and payload checkpoints, failure transitions, and
  completion now use a SQLite compare-and-swap requiring the same token and an
  unexpired lease. The generic completion helper now uses the same fenced
  transition instead of an unconditional upsert.
- Added regressions proving expired claims cannot finish before or after a
  replacement claim, including replacement by the same worker ID. Added a
  separate test for the generic completion helper and updated claim tests and
  benchmark call sites to use claim tokens.
- Verification: focused durable-job suite passed; focused job race tests,
  `internal/rootbroker` race tests, and `internal/operations` race tests passed.
  Final `make check` passed (API artifact check, shell contracts, `go vet`, and
  all Go packages). `GOMAXPROCS=2 go test -p 1 -timeout 10m ./... -count=3`
  passed all packages in 226.5 seconds for the root package. The full
  `GOMAXPROCS=1 go test -race -p 1 -timeout 15m ./...` passed all packages in
  427.1 seconds for the root package. After those full runs, startup
  reconciliation was changed to update only orphaned lease rows with a
  compare-and-swap rather than rewriting the entire in-memory job cache; the
  regression, focused race tests, and final `make check` passed on that later
  source. The full repeat and race suites were not rerun after this narrow
  reconciliation change. Exact-source hosted CI has not yet run.
- Remaining limits: this prevents stale workers from committing SQLite job
  state, but cannot roll back an external mutation already performed after a
  lease was lost. Operation-specific idempotency, explicit
  `committing`/`reconciliation_required` states, complete per-operation crash
  journals, and independent signed audit-checkpoint replication remain open
  under M0l in `DEVELOPMENT_PLAN.md`. Production remains **NO-GO**.

## Broker-side tenant check for privileged file operations — 2026-10-30

- The sealed site capability now carries the durable tenant owner alongside
  the site ID. Customer file-store requests pass both values to the root broker.
- Before resolving account placement or invoking `stepanel-filectl`, the
  broker requires an exact `(site, tenant)` match in `tenant_sites`. Missing
  ownership state, missing tenant claims, and cross-tenant claims fail closed.
  Root-broker startup now validates the ownership table schema.
- Added a regression that directs a validly shaped request at another tenant's
  placed site and verifies the helper is never invoked. Added validation
  coverage for missing tenant context and capability propagation.
- Local validation: `make check` passed, including API artifact validation,
  shell contracts, `go vet ./...`, and `GOMAXPROCS=2 go test -p 1 -timeout
  10m ./...`. Focused race tests passed for `internal/rootbroker`,
  `internal/sitefiles`, `cmd/stepanel-root`, and root-package site-file and
  tenant authorization tests. Hosted CI has not yet run on this change.
- Scope limitation: The panel process remains trusted. The broker independently
  checks the tenant-to-site ownership mapping for file operations, but this is
  not cryptographic caller attestation against a fully compromised panel and
  does not yet re-evaluate every API-token scope for every broker operation.
  Hostile shared-kernel tenancy remains unsupported.

## TOTP, audit-key separation, and cPanel upload admission — 2026-10-30

- Database-backed TOTP replay reads now distinguish `sql.ErrNoRows` from real
  database errors and only compare unsigned counters when a valid persisted
  row exists. Added regressions for first-use success, duplicate rejection,
  cross-instance persistence, concurrent first use, corrupt negative state,
  and acceptance of the next adjacent counter window.
- The audit logger no longer uses `STEPANEL_SESSION_SECRET` when a dedicated
  audit key is missing. Root-package tests receive a separate test-only key by
  default, while explicit missing-key tests still clear it. Audit log paths
  must be regular files; this also prevents a directory from being renamed as
  a legacy log during first-write initialization.
- `RestoreCPMoveContext` now enforces `Config.MaxUpload` against both declared
  size and actual bytes copied, checks context cancellation while streaming,
  progressively reserves capacity, removes partial files, and releases its
  reservation on all return paths.
- `make check` passed after these changes. Focused TOTP/cPanel tests, audit
  package tests, audit outbox/crash-drill tests, focused root race tests,
  `internal/audit` race tests, and the action-pin check passed. The first full
  suite run identified tests depending on the old session-key fallback and a
  directory-as-audit-path edge; both were corrected before the passing run.
- Audit key IDs and a protected historical verification keyring are not yet
  implemented. In-place key rotation remains explicitly unsupported. Legacy
  token access still follows the documented fixed hard cutoff. A customer
  token regression now proves current role downgrade, member suspension, and
  revocation are enforced during the compatibility window; token
  reissuance/rotation coverage remains open. On exact commit `2497cd3`, hosted
  docs, UI E2E, and Go static analysis passed; full CI integration and the
  installed-host smoke were still running when recorded.

## Tenant capability and package-process containment — 2026-10-30

- Site file-store methods now require `sitefiles.SiteAccess`; the customer
  handler passes the private `AuthorizedSite` value created by the ownership
  resolver through every list/read/write/mkdir/rename/delete path. The local
  store rejects nil and empty capabilities. Existing cross-tenant handler
  tests continue to exercise denial before storage access.
- Composer, Node install/build, and Python pip package/build-backend commands
  now execute in transient systemd services with `KillMode=control-group`, a
  15-minute runtime cap, `TasksMax=256`, and the site's resource slice. Rootless
  container builds already used a bounded transient unit and container.
- The shared helper now sends SIGTERM to the helper process group before
  escalating to SIGKILL after 250 ms. The app helper traps that signal and
  explicitly stops its active transient package unit. A regression confirms
  a cooperative signal handler runs; detached descendants still require and
  are placed within the systemd cgroup.
- Durable jobs already persist actor and site data and revalidate current
  ownership before execution; immutable tenant-ID snapshots are not yet a
  common durable-job contract and remain an open authorization hardening item.
- Added a shell contract regression and included it in `make check` and CI;
  updated security documentation to distinguish cgroup process containment
  from hostile-tenant isolation. A per-operation cgroup smoke on real
  installed systemd hosts is still required.
- Verification on this source: `make check` passed (API artifact checks, shell
  contracts, `go vet ./...`, and `GOMAXPROCS=2 go test -p 1 -timeout 10m ./...`).
  Focused `go test -race` passed for `internal/helper`, `internal/sitefiles`,
  and the changed root file-manager authorization tests. ShellCheck, the GitHub
  Action SHA pin check, and `git diff --check` passed. The complete root-package
  race suite was stopped after several minutes without a test failure; it
  remains unverified in this run. Commit `db18dd0` was pushed to `main`; at
  progress update time, exact-commit hosted CI, CodeQL, documentation, and
  installation-smoke workflows were queued or pending, so hosted CI remains
  unverified.
- The production systemd/cgroup behavior still needs an installed-host test
  with a deliberately detached child on every supported OS. This work does
  not establish hostile multi-tenant isolation or close that release gate.

## Authentication and audit-outcome hardening — 2026-10-30

- Centralized startup authentication policy. Missing credentials now stop
  production startup before routes are assembled; unauthenticated operation
  requires explicit `STEPANEL_ENV=development` and a loopback listener.
- `BeginSecurityAudit` now creates a unique operation ID and atomically stores
  both the initiation event and a pending operation record. `Completed`,
  `Failed`, and `Finish` return persistence errors. Terminal event and state
  transitions commit in one SQLite transaction; a failed write leaves the
  operation pending and does not rerun its host mutation.
- Added an administrator-only reconciliation API, evidence-required manual
  closure, 90-day bounded retention for terminal operation records, operational
  health visibility, a Prometheus gauge and critical alert, OpenAPI/API-guide
  documentation, and auth/audit failure-injection regressions.
- Verification: focused tests passed; focused race tests passed; `go vet
  ./...` passed; `GOMAXPROCS=2 go test -p 1 -timeout 10m ./...` passed all
  packages in 70.5 seconds; `make check` then passed on the final code,
  including API artifact validation, vet, and all packages in 68.6 seconds.
  The first full run exposed the new route missing from OpenAPI; the spec was
  updated and its contract test now passes. A subprocess integration test
  starts the actual `Main()` entry point with production mode and no
  credentials and confirms it exits before service startup. Rule YAML parses
  locally. `promtool` is unavailable in this shell, so rendered alert tests
  remain for hosted CI; exact-source CI and CodeQL are also pending.
- Production remains **NO-GO** pending the release gates in
  `docs/V1_PRODUCTION_GATES.md`; this code change is not a production
  certification.

## Exact-source CI restored — 2026-10-31

- Code commit `711948d` is pushed to `main` as Stephan Loesevitz
  `<stephan.loesevitz@gmail.com>` over SSH. Full CI integration passed on that
  exact commit. The current head `5e2ac8a` adds only changelog, plan, and
  progress documentation; its Documentation
  [41158199552](https://github.com/cyberducttape/StePanel/actions/runs/41158199552),
  CodeQL
  [41158199575](https://github.com/cyberducttape/StePanel/actions/runs/41158199575),
  and Release evidence
  [41158252216](https://github.com/cyberducttape/StePanel/actions/runs/41158252216)
  workflows passed. The docs-only delta does not change the tested Go or web
  application sources.
- Exact-source CI integration
  [41157044343](https://github.com/cyberducttape/StePanel/actions/runs/41157044343),
  CodeQL
  [41157044317](https://github.com/cyberducttape/StePanel/actions/runs/41157044317),
  documentation
  [41157044368](https://github.com/cyberducttape/StePanel/actions/runs/41157044368),
  and release evidence
  [41157205535](https://github.com/cyberducttape/StePanel/actions/runs/41157205535)
  all passed. CI includes Go tests, race tests, recovery drills, tmpfs ENOSPC,
  alert-rule tests, static analysis, vulnerability scanning, container and
  deployment checks, and browser E2E.
- Production remains **NO-GO**. The 20-repeat installed-host cohort
  [41155137017](https://github.com/cyberducttape/StePanel/actions/runs/41155137017)
  and a separate local Rocky 9/Caddy/MariaDB KVM run remain active; neither is
  counted as completed certification yet.

## Evidence-led operational alerts — 2026-10-30

- Clarified fired-alert messages for PHP-FPM saturation, database connectivity
  probe failures, low filesystem bytes/inodes, failed certificate issuance,
  and stale scheduled backups. Messages include the observed value or failure
  reason, the supporting metric/sample or durable job evidence, and a safe
  next diagnostic action.
- Updated Prometheus rendered-message expectations for each changed alert.
- Verified both rule syntax and rendered alert tests with Prometheus 3.5.0
  `promtool`: all 41 rules load and the complete alert test file passes.
- This improves operator diagnosis; it does not prove external notification
  delivery or application-level database connectivity for every site. Existing
  database metrics report the managed engine diagnostic probe and should not
  be interpreted as a per-application query/latency check.

## Audit fixes, failure-injection tests, and host evidence — 2026-10-30

- Reconciled the plan's M0f/M0g statuses against the hosted run: CI integration
  [41076494928](https://github.com/cyberducttape/StePanel/actions/runs/41076494928)
  passed the complete Go suite and UI E2E on `6ff12b6`, which includes both
  fixes and their regressions. The previous “hosted CI pending” labels were
  stale.
- **Runtime metrics on real hosts:** `systemctl show` prints
  `CPUQuotaPerSecUSec` as a timespan (`1.500000s` on systemd 259), so CPU
  quota utilization was never derived and the CPU quota alerts could not
  fire. Fixed in `d2d3e5a`/`2f9b0e2`; parsers are now tested against captured
  `systemctl show` output in `testdata/systemctl/`.
- **CI integration was red** from `05565dc` to `7a85b2c`: the CPU near-limit
  warning overlapped the saturation alert and failed `promtool test rules`,
  which also skipped govulncheck, staticcheck, and the container/Helm/
  Terraform checks for that period. CI integration, including those steps,
  passed on `7a85b2c` and `6ff12b6`.
- **Production-only failures in new workflows:** WordPress site creation and
  staging promotion took their database backups without the capacity ledger,
  which production refuses, so every production WordPress creation rolled
  back and every promotion refused (`bd508e9`, `11c0509`). A source guard now
  rejects ledger-less backup calls in panel code.
- **Other defects fixed:** SSH server inventory always reported incomplete
  data because the remote shell re-split the probe script (`c31a3ae`);
  staging clone and promotion did not hold the database locks used by drops
  and credential rotations (`2db17e8`, `fc97f7b`).
- **New tests:** staging promotion runs end to end against a temporary web
  root and fails at each of 14 steps (`STEPANEL_FAIL_AT=promote:*`); every
  failure must restore production files and configuration, leave no pending
  journal or stage, and drop the candidate database exactly when one was
  created. Mutation checks confirmed the cases fail when cleanup is removed.
- **N-1 upgrade smoke** had failed every job since `b6ce902`: the candidate
  installer stopped silently in its database version lookup. Guarded in
  `1ff3233`, which also makes the installer name any unexpected failing line;
  run [41066237188](https://github.com/cyberducttape/StePanel/actions/runs/41066237188)
  passed all six upgrade jobs.
- **Installed-host gate:** the six-host full recovery matrix shard
  `gate-1ff3233` ([41066287752](https://github.com/cyberducttape/StePanel/actions/runs/41066287752))
  passed on Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 with Apache and
  Caddy. This is one repetition; it does not count toward the cohort.
- **Started** the 20-repetition installed recovery cohort on `6ff12b6`
  ([41155137017](https://github.com/cyberducttape/StePanel/actions/runs/41155137017));
  results are pending.
- **Not run:** the local `abrupt-loss-operations` KVM drill needs at least
  6 GiB available memory; this workstation had 3.9 GiB.

## Per-site CPU quota saturation evidence — 2026-10-30

- Extended the background runtime sampler to calculate per-site CPU-quota
  utilization from the delta in systemd `CPUUsageNSec` divided by the enforced
  `CPUQuotaPerSecUSec` over the observed interval. No value is emitted for
  unavailable probes, unlimited quotas, counter resets, or stale samples.
- Added warning and critical Prometheus alerts for sustained near-limit and
  saturated CPU quotas. Both identify the site, observed utilization interval,
  threshold, relevant sample/slow-request evidence, and a safe operator action.
- Added regression coverage for the counter calculation, invalid samples,
  metric rendering, and rendered warning/critical alerts. The focused Go tests
  passed. Local Prometheus rule validation could not run because `promtool` is
  unavailable in this shell. **Outcome:** hosted CI then failed `promtool test
  rules` on this source: the near-limit warning also fired at 100%. It was
  fixed in `7a85b2c` (see the entry above). The sampler also could not parse
  real systemd quota values; see `d2d3e5a` and `2f9b0e2`.
- This adds CPU quota pressure to the existing PHP-FPM, database, filesystem,
  certificate, backup, memory, and task alerts. It does not provide CPU PSI or
  kernel throttling counters; the measured quota utilization is an interval
  estimate, not proof of customer-visible latency.

## Full repository production gate — 2026-10-30

- `make production-gate` passed on exact source
  `cab5cd41b861cd90681a04752ad260cfe8ed1419`: `go vet`, all Go tests,
  57.9% total coverage and all package floors, complete race suite, recovery
  drills, control-plane benchmarks, 200-site mixed HTTP load, documentation,
  quota-contract fixtures, action pinning, assets, and shell syntax.
- Mixed-load results were 4.5 ms average / 25.1 ms p95 / 34.9 ms maximum;
  `/metrics` maximum was 25.2 ms. The 50-job batch benchmark measured 51.3 ms.
- The current-source browser journey for the site guided workflow and incident
  diagnostics passed 1/1 against the gate-built `cab5cd4` binary.
  Recovery drill details are retained at `/tmp/stepanel-recovery-drills.md`
  on the local test host; reviewed summary and limits are in
  [`2026-10-30-repository-production-gate-cab5cd4.md`](docs/lab-results/2026-10-30-repository-production-gate-cab5cd4.md).
- These are repository and synthetic-load results. They do not certify live
  filesystem quota enforcement, real PHP/database workload, sustained load,
  installed-host ENOSPC, physical power loss, repeat recovery cohorts, or live
  alert delivery; production remains NO-GO.

## Continuous per-site runtime and certificate alerts — 2026-10-30

- Added a one-minute background sampler with a fixed worker pool, per-probe
  deadlines, and a 5,000-site inventory cap. It samples PHP-FPM worker,
  listen-queue, and slow-request counters plus systemd cgroup memory/task
  usage. `/metrics` renders cached samples only; counters-only broker requests
  avoid scanning worker RSS for telemetry. Inventory/sample timestamps and
  explicit probe status make missing evidence visible.
- Added Prometheus alerts for FPM saturation, unavailable/stale runtime
  samples, per-site memory/task pressure, and certificate issuance failures
  identified by domain and durable job state/time. Existing alerts cover DB
  diagnostics/connectivity, byte and inode pressure, backup freshness/failure,
  and application recovery-proof freshness. Alert annotations state the
  triggering evidence and safe next diagnostic action.
- Follow-up review found that the database alert was generic despite existing
  cause classification. It now exports a bounded failure reason and sample
  timestamp, distinguishing authentication rejection from connection refusal
  without leaking raw helper output.
- Full `make check` passed on the final source for this slice (API artifact
  validation, `go vet ./...`, and all Go packages). Focused Go tests and a
  targeted race run passed; Prometheus 3.5.0 validated and rendered all 39
  rules and alert tests. This verifies code and rule behavior, not live alert
  delivery or host capacity; those certification gates remain open.

## KVM install attempt classified and preflight hardened — 2026-10-30

- Inspected the retained run at `/var/tmp/stepanel-kvm-current-6a77e38` and
  correlated its result table and console with the host kernel journal. The
  boot passed; install was interrupted when the host OOM killer terminated
  QEMU after about five minutes. The run used a 4096 MiB guest and only a
  512 MiB host reserve; this closes no installed-host gate.
- The install harness now refuses reserves below 2048 MiB before creating a
  run directory. A preflight regression invocation confirmed the low-reserve
  case fails with an actionable message and leaves no run directory. Detailed
  evidence and limitations: [`2026-10-30-rocky9-kvm-host-oom-6a77e38.md`](docs/lab-results/2026-10-30-rocky9-kvm-host-oom-6a77e38.md).
- The new minimum prevents this known unsafe override but cannot guarantee
  against other host memory consumers during a long run. Retry requires
  adequate free memory and swap; the recovery and power-loss certification
  gates remain open.

## Continuous host storage alerts — 2026-10-30

- `/metrics` now samples filesystem byte and inode headroom for configured
  hosting, backup, database, and control-plane storage roles. It emits only
  fixed role labels, not host paths, and makes failed probes explicit.
- Added Prometheus alerts for unavailable capacity probes and sustained free
  byte/inode headroom below 10%. Alert descriptions identify the role, measured
  ratio or failure result, threshold, evidence metrics, and a safe operator
  action. Readiness alerts now include the specific failing component label.
- Added metrics and rendered-alert regression fixtures. Focused and full checks
  passed: the targeted Go test, `make check` (API artifact validation, vet, and
  all Go packages), Prometheus 3.5.0 rule validation (28 rules), and rendered
  Prometheus alert tests including readiness component attribution.
  Continuous FPM, certificate-renewal, and per-site resource-limit alert series
  remain unimplemented; existing site
  diagnostics still provide those findings on demand.

## App activation compensation survives request cancellation — 2026-10-30

- App activation and app-state transitions now run compensation in a bounded
  context detached from the canceled operation context. Context values,
  including fencing tokens, are preserved; a lost lease is still rejected by
  the root broker. A failed restore leaves the activation journal in place.
- Added a regression that starts with an already-canceled context and proves
  the previous runtime version, current manifest, and rollback sidecar are
  restored and the journal is removed only after successful compensation.
- Focused cancellation regression and full `make check` passed, including API
  artifact validation, `go vet ./...`, and the serialized `go test ./...`
  suite. Host certification remains separate.

## Installed-host smoke completed — 2026-10-30

- GitHub Actions installed-host run
  [41033987854](https://github.com/cyberducttape/StePanel/actions/runs/41033987854)
  completed successfully on exact source `c155752c64979ec1e4fb960a9c04e318047efd73`
  in AlmaLinux 9/Caddy/MariaDB. Downloaded and reviewed its diagnostic
  artifact. The one-iteration matrix passed its import, backup, file restore,
  database restore, termination, and suspension interruption cases; DB and
  broker outage behavior recovered.
- The installed WordPress HTTP/database recovery proof passed in 7,440 ms.
  Report: [`2026-10-30-almalinux9-install-41033987854.md`](docs/lab-results/2026-10-30-almalinux9-install-41033987854.md).
- This is one exact-source disposable-host run, not a repeated cohort or
  physical power-loss/ENOSPC certification. It does not certify later
  `b6af067` as exact-source host evidence.

## Evidence-backed Prometheus alert descriptions — 2026-10-30

- Updated existing Prometheus alerts to include observed metric values and
  triggering thresholds/windows, relevant diagnostic evidence, and a safe
  operator action. Site-specific findings are already correlated in the site
  incident view; continuous per-site metric collection is not claimed here.
- Updated rendered alert expectations for queue delay and backup overdue.
  `promtool check rules observability/alerts.yml` passed with 25 rules;
  `promtool test rules observability/alerts_test.yml` passed; `git diff --check`
  passed. After recording this slice, `make check` also passed on the complete
  local source, including generated API artifact validation, `go vet ./...`,
  and the serialized `go test ./...` suite (about 70 seconds).
- This documentation and alert-text change does not certify Prometheus
  delivery, PHP-FPM host saturation monitoring, or production host readiness.

## Exact-source repository production gate — 2026-10-30

- `make production-gate` passed on `1ad78a62593ef0ee25ef19b452d366a70ba583de`
  using Go 1.26.10. Results include 57.9% total coverage, all package floors,
  race tests, four recovery drills, control-plane benchmarks, synthetic
  200-site mixed load, docs, quota-contract checks, action pins, dashboard and
  asset validation, and Bash syntax. The run exposed that local XFS project
  quota enforcement was off, ext4 project quotas were not enabled, and the
  tested Btrfs mode is unsupported; the passing contract test does not certify
  actual quota enforcement.
- Full report: [`2026-10-30-repository-production-gate-1ad78a6.md`](docs/lab-results/2026-10-30-repository-production-gate-1ad78a6.md).
  This is software-gate evidence only. Installed-host ENOSPC, physical power
  loss, repeated recovery cohort, clean-host application restoration, live
  notification delivery, and capacity certification remain open.

## Session-store outages are no longer reported as bad credentials — 2026-10-30

- Added `Registry.CheckValid` to distinguish an absent/revoked session from a
  SQLite query failure. The HTTP authentication middleware returns 503 and
  logs a concise diagnostic when it cannot verify a session; malformed,
  expired, missing, or revoked sessions retain the 401 behavior. The legacy
  boolean API remains available for long-poll/session rechecks.
- Added registry tests for missing rows versus a closed database and an HTTP
  regression verifying a previously valid signed session receives 503 during
  a store outage. `go test ./internal/session -count=1`, focused root auth
  tests, and full `make check` passed. Exact-source hosted CI remains pending.

## Backup freshness alert timing — 2026-10-30

- Corrected a false positive where an enabled schedule with no prior run was
  immediately labeled stale. Site diagnostics now include `next_run`; the
  incident view allows a two-interval grace after the first due time or last
  attempt before reporting a missing recovery point as stale. Once a success
  exists, freshness is judged against two configured intervals. Stale findings
  include available last-attempt and next-run timestamps, alongside the
  recovery action.
- Added browser regression coverage for a not-yet-due first run and a
  never-successful overdue schedule. Focused Go tests passed, JavaScript unit
  tests passed (17/17), and the focused disposable Chromium journey passed
  (1/1), including the disabled-schedule/no-policy state. `make check` also
  passed, including API artifact validation, vet, and
  every Go package. This source has not yet passed hosted CI. Production
  recovery and certification gates remain open.

## Recovery state in site incident findings — 2026-10-30

- Surfaced failing, degraded, unverified, and no-backup recovery states in the
  site incident assessment, with rehearsal/backup evidence, redaction of
  recovery reason text, and a recommended next action for each state. When no
  backup schedule is enabled, the panel now says freshness cannot be measured
  and asks the operator to configure a recovery-point cadence instead of
  silently treating an unscheduled backup as fresh.
- Extended the incident browser journey to assert the unverified-recovery
  finding; the same journey checks every finding has a title, evidence, and
  next step, and it switches the schedule off to verify the explicit unknown
  freshness state and its recommended action. `go build -trimpath`, JavaScript
  syntax checks, `npm run test:unit` (17/17), and the focused Chromium E2E
  journey (1/1) passed. `git diff --check` passed. On exact source `c91a88b`,
  hosted CI integration [41026353462](https://github.com/cyberducttape/StePanel/actions/runs/41026353462),
  CodeQL [41026353439](https://github.com/cyberducttape/StePanel/actions/runs/41026353439),
  documentation [41026353453](https://github.com/cyberducttape/StePanel/actions/runs/41026353453),
  and release evidence [41028522602](https://github.com/cyberducttape/StePanel/actions/runs/41028522602)
  passed. CI included full Go tests, race tests, ENOSPC/recovery drills,
  database restore integrations, and browser E2E. This improves operator
  visibility; it does not establish backup freshness without an explicit
  policy or close any host recovery certification gate.

## Production plan evidence reconciliation — 2026-10-30

- Updated M0, M0c, and M0d in `DEVELOPMENT_PLAN.md`: the source-exact CI,
  CodeQL, documentation, browser E2E, and release-evidence runs now reference
  `c91a88b`; migration and incident browser checks are included in that
  passing full E2E run. The prior single installed-host smoke remains evidence
  for `79e1de4` only.
- Exact current worktree `c1e8661` is clean and matches `origin/main`. A new
  full local KVM install is deferred until the host has more memory headroom:
  it currently reports about 5.2 GiB available with swap exhausted, below the
  lab's documented 6 GiB guest-plus-host-reserve requirement. This is an
  environment constraint, not a production gate closure.

## Per-site backup alert evidence — 2026-10-30

- Prometheus now exports enabled per-site schedule success presence,
  consecutive failure count, and age of the latest attempt. Failure alerts name
  the affected site and include the measured failure count. A separate alert
  identifies enabled schedules with no successful backup; disabled schedules
  do not emit these series.
- Added metric regression coverage for never-succeeded, recently attempted,
  successful, and disabled schedules, plus Prometheus rule fixtures for the
  per-site alert labels and evidence text. Focused metrics tests, `make check`
  (API artifact validation, `go vet ./...`, and the complete serialized Go
  suite), Prometheus 3.5.0 `check rules` and `test rules`, and
  `git diff --check` all passed locally. Exact-source CI integration, CodeQL,
  documentation, browser E2E, and release evidence also passed on
  `79e1de4`. Its exact-source installed-host smoke and artifact review are
  recorded below; this change does not close any production certification
  gate.

## Exact-source hosted validation — 2026-10-30

- Source `79e1de4ac3799ab5642488b69fd6b7b063d03d9b` is pushed to `main`.
  CI integration passed (run [41019722389](https://github.com/cyberducttape/StePanel/actions/runs/41019722389)),
  including Go coverage and race suites, recovery/ENOSPC drills, database
  restore contracts, static analysis, container checks, and mixed load.
  CodeQL ([41019722342](https://github.com/cyberducttape/StePanel/actions/runs/41019722342)),
  documentation ([41019722422](https://github.com/cyberducttape/StePanel/actions/runs/41019722422)),
  browser E2E (part of CI integration), and release evidence
  ([41021459620](https://github.com/cyberducttape/StePanel/actions/runs/41021459620))
  passed on the same source.
- Installation smoke [41019722358](https://github.com/cyberducttape/StePanel/actions/runs/41019722358)
  passed on AlmaLinux 9/Caddy/MariaDB. Its reviewed artifact records a
  one-iteration installed recovery matrix and WordPress HTTP/database restore
  proof with 7.309 s measured RTO. Details and limits are in the
  [result report](docs/lab-results/2026-10-30-current-source-almalinux-install-79e1de4.md).
- This exact-source evidence does not close the physical power-loss,
  20–50 repeated installed-host matrix, broad ENOSPC, current-source six-host
  matrix, supported capacity, live notification, or independent security
  review gates.

## Repository production gate — 2026-10-29

- Tested source: `70bdc34cc96ac698ca822c2796267c5ca36f5ad5`
  (`fix: preserve certificate alerts across busy domains`).
- `make production-gate` passed, including `go vet ./...`, coverage thresholds
  (57.8% overall), the full serialized race suite (root package 407.4s),
  repository recovery drills, control-plane benchmarks, mixed-load test,
  documentation/reference checks, quota-state contract checks, Action pin
  checks, asset validation, and shell syntax checks.
- Mixed-load evidence: 200 sites, 180 requests, four readers and 20 backup
  jobs; p95 request latency 26.0ms, maximum 35.6ms in this synthetic run.
- These results establish repository-level validation only. The gate itself
  reports real-host ENOSPC, physical power-loss, supported-distro, screenshot,
  and load-capacity evidence as external gates. No production-readiness gate
  is claimed closed by this run.

## Site alert evidence improvements — 2026-10-29

- Site-tree byte and inode consumption now raises explicit warning/critical
  findings at 90% and 100% of configured account allowances. Evidence labels
  the tree measurement and explains that other account data can consume quota.
- PHP-FPM saturation and worker-limit findings include queue/slow-request
  counts and the sample timestamp. Certificate renewal findings identify the
  durable job ID, terminal state, and start time while keeping raw job output
  in authorized job history.
- The incident-view browser regression now verifies that every rendered
  finding has a diagnosis title, supporting evidence, and a recommended next
  action. The focused Chromium E2E passed against a freshly built
  current-source binary. An initial run against the stale existing binary was
  discarded after rebuilding and rerunning successfully.
- Focused Go diagnostics tests and JavaScript syntax/unit checks passed; the
  disposable Playwright incident journey passed with saturation, byte/inode
  quota pressure, database failure, stale backup, and certificate-job evidence.
  The final `make check` passed on this source, including API artifact
  validation, `go vet ./...`, and the serialized Go suite (`go test -p 1
  -timeout 10m ./...`; root package 65.7s). JavaScript syntax/unit checks
  passed (17/17), and the focused disposable Playwright journey passed (1/1).

## Installed-host recovery matrix completed — 2026-10-30

- The Rocky Linux 9 KVM installed-host harness completed one full matrix
  iteration on clean source `1348611198dbb72b5a7099a86f33bf2de43e6012`.
  Boot and installation passed; the harness recorded 123 smoke/matrix passes
  over 12,155 seconds. It covered cPanel imports, backup publication, file and
  database restore, termination checkpoints, staging rollback, account
  suspension, and additional installed-host workflows. Scenario counts,
  environment, artifact hashes, and limitations are recorded in the
  [reviewed run report](docs/lab-results/2026-10-30-rocky9-kvm-recovery-matrix-1348611.md).
- This is one iteration on an older source revision with QEMU writeback cache.
  It tests process interruption, not physical host power loss, and does not
  satisfy the 20–50 repetition or current-source requirements. Gate 5 remains
  open.

## Certificate alert coverage correction — 2026-10-29

- Review found that the incident snapshot fetched only ten certificate jobs
  across all site domains, which could hide a quiet domain's renewal failure
  behind activity on other domains.
- Added a durable SQLite query that returns the latest matching job per owner
  and kind. Diagnostics now use it for certificate issuance; if history cannot
  be read, each domain is explicitly marked unknown with the reason.
- Added a regression fixture with 18 domains and 15 additional terminal jobs
  for one busy domain. The old globally limited query omits owners; the new
  query returns each owner's latest job. `make check` passed on the updated
  source; the focused race test passed; JS syntax and unit tests passed (17/17);
  the complete disposable Playwright suite passed (21 passed, one optional
  customer-auth case skipped); and `git diff --check` passed. The repository
  exact-source `make production-gate` also passed for
  `70bdc34cc96ac698ca822c2796267c5ca36f5ad5`: full coverage and race checks,
  repository recovery drills, benchmarks, mixed load, docs, quota contracts,
  workflow pins, assets, and shell syntax. Host-level certification remains
  open as recorded above.

## Current-source Rocky Linux 9 ENOSPC drill — 2026-10-30

- Verified the Rocky GenericCloud image against its published CHECKSUM file,
  confirmed `/dev/kvm` access, and ran the harness on source
  `1130c071f3c5f1319c004b67580c7ac1e9d538cd` with a clean worktree.
- The KVM guest booted with `/var/www` ext4 quota options and mounted the
  dedicated 96 MiB ENOSPC volume. Both `TestBackupRecoversFromRealENOSPC` and
  `TestRestoreFilesRecoversFromRealENOSPC` passed. Environment, phase results,
  and raw logs are retained in `/var/tmp/stepanel-kvm-enospc-70bdc34`; the
  committed report is `docs/lab-results/2026-10-30-rocky9-kvm-focused-enospc-1130c07.md`.
- Full installed-host certification was not launched: the host's available
  memory was below even the reduced required reserve for the 4 GiB install
  guest. This focused test does not cover systemd install/recovery, database
  restore ENOSPC, import/publication exhaustion, power loss, or the 20–50
  repetition cohort. Production remains NO-GO.

## Current change — per-site WordPress database health (2026-10-29)

- Added an application-level database probe using StePanel's closed, read-only
  WP-CLI `db check` operation. Production calls execute through the broker as
  the site identity; development uses the same restricted argument builder.
- The probe runs only when a regular `wp-config.php` is present, has a 10-second
  request bound, and caches results for 20 seconds (maximum 256 sites) to avoid
  bootstrapping WordPress on every dashboard refresh. It records a timestamp,
  separates passed/failed/unknown/not-applicable, and withholds raw helper
  output while identifying common connection/auth/database failure classes.
- The incident panel now distinguishes host engine reachability from the
  application's configured WordPress credentials and surfaces each result
  with evidence and a safe next action.
- Focused tests passed for success, bounded caching, failure redaction,
  non-WordPress classification, and filesystem status. One initial test reused
  a cached not-applicable result after creating `wp-config.php`; the fixture
  was corrected to use a separate WordPress site. Validation passed: focused
  race test, full `make check`, JavaScript syntax, frontend unit tests (17/17),
  and `git diff --check`. The full Go race suite also passed on the immediately
  preceding typed-worker revision (453.4s).
- Added a browser regression for pressure, application database authentication,
  backup failure/staleness, and certificate job failure evidence. The complete
  disposable seeded browser suite passed: 21 passed, 1 skipped (optional
  customer-auth isolation needs a customer password).

## Current change — typed durable Composer and runner execution (2026-10-29)

- Composer install now validates one strict JSON command at queue admission and
  worker execution. The queued worker rechecks site ownership and current
  `site:deploy` scope, verifies that the path names the same site, obtains the
  site's mutation lease, invokes the existing bounded privileged helper, saves
  the operation result, and audits success through a shared service.
- The synchronous handler route remains compatible and uses the same service;
  status reads remain unchanged. Worker execution no longer needs to replay the
  Composer HTTP handler.
- Sandboxed runner builds now follow the same typed-worker model: strict
  admission/execution decoding, current owner and scope checks, image policy
  revalidation, site lease acquisition, and broker invocation through the
  shared build service. Runner definition write and close failures are both
  checked.
- Added regression coverage for malformed, trailing, unknown, and unsafe build
  request data, plus typed durable-executor registration and rejection without
  an authorized principal.
- Focused Composer and runner Go tests pass. Combined-revision validation passed:
  `make check` (API artifact check, vet, all Go packages), JavaScript syntax,
  frontend unit tests (17/17), and `git diff --check`.
- M0e in `DEVELOPMENT_PLAN.md` tracks remaining replay routes. Production
  readiness is still NO-GO until the host certification gates close.

## Current change — evidence-backed site diagnostics (2026-10-29)

- Extended the per-site diagnostics snapshot with measured host filesystem byte
  and inode headroom, database-engine probe status and timestamp, enabled backup
  schedule cadence/results, and recent failed certificate issuance jobs.
- Expanded the incident panel to explain low filesystem headroom, systemd slice
  memory/task pressure, database connectivity failures, stale or repeatedly
  failing scheduled backups, and certificate renewal failures, alongside its
  existing PHP-FPM, quota, TLS, deployment, log, and recovery findings.
- Evidence distinguishes host database reachability from application
  credentials. Backup failure details remain in authorized job history rather
  than being copied into the site diagnostics response.
- Added tests for measured filesystem evidence and explicit unknown status when
  a filesystem probe fails.
- Validation: `make check` passed (API artifact validation, `go vet ./...`,
  and the complete serialized Go suite); filesystem diagnostic tests passed;
  `node --check web/static/sites.js` passed; frontend unit tests passed (17/17);
  and `git diff --check` passed. The first JavaScript syntax run caught a
  quoting error in the new message, which was corrected before the passing run.
- The new WP-CLI probe checks WordPress's configured database connection as
  the site identity and withholds raw helper output. Non-WordPress applications
  report not applicable; their credentials, live HTTPS behavior for Caddy, and
  a complete restore remain unverified by this check.

**Updated:** 2026-10-30
**Published base:** `ffb9e02419dd8c8ae3218bde60cbdd993349bb6c`  
**Verified local commits:**
`2d2e2cda02022b49aad0fbb44b89fdc6a6585fb8`,
`3d2131293818867388a9f71bd5ba90dbc722edf8`,
`24f8bee2524ef8dd0ee2cf7643189b2d45b78eba`
**Decision:** **NO-GO** for production; see [`docs/V1_PRODUCTION_GATES.md`](docs/V1_PRODUCTION_GATES.md).

## Completed in this work period

- Diagnosed the failing browser E2E assertion from the hosted Playwright trace:
  the test expected old quota copy, while current UI correctly describes an
  account-scoped upper-bound estimate.
- Updated the browser assertion to match the current UI wording and kept the
  repeat/worker-isolated customer fixture from `ffb9e02`.
- Built `./stepanel` from the current worktree and ran the full CI-mode browser
  suite: **18 passed, 1 skipped**. The skip is the optional customer-auth
  isolation test because no customer password is supplied to this disposable
  harness.
- Ran `make check` after the local E2E fix: API artifact check, `go vet`, and
  all Go tests passed.
- Ran `make audit` on the current local source: `go vet ./...`, the full Go
  suite, the full race suite, repository recovery drills, and release-contract
  checks all passed. The root package took 66.9 seconds normally and 408.0
  seconds under `-race`; the full race suite completed successfully.
- Recovery drill artifact `/tmp/stepanel-recovery-drills.md` reports PASS for
  partial SQL import cleanup (164s), interrupted transaction recovery (1s),
  configuration rollback (2s), and pending runtime reconciliation (1s).
  These are synthetic repository-level drills, not installed-host certification.
- Ran `make production-gate` on source `24f8bee`: coverage floors, race tests,
  recovery drills, benchmarks, mixed HTTP load, documentation, quota contracts,
  action pins, assets, and shell syntax all passed. Aggregate coverage was
  57.6%; the synthetic 200-site load had 28.6 ms p95 latency and completed 20
  backup jobs. Detailed results and scope limits are in
  [`docs/lab-results/2026-10-30-repository-production-gate-24f8bee.md`](docs/lab-results/2026-10-30-repository-production-gate-24f8bee.md).
- Ran `make release-check`, `bash scripts/check-action-pins.sh`,
  `node --check tests/e2e/critical-navigation.spec.js`, and `git diff --check`;
  all passed.
- The exact-source GitHub run for `ffb9e02` completed: Go tests, race tests,
  coverage, recovery drills, and other Go CI steps passed; CodeQL,
  documentation, and release-evidence workflows passed. CI integration failed
  only at the stale browser E2E assertion described above. Local commit
  `2d2e2cd` fixes that assertion; hosted CI has not run against it because
  pushing is not authorized.
- Repeated `customer-panel.spec.js` twice with two workers after making its
  account worker/repeat-specific: **2 passed**.
- A full-suite two-repeat stress run exceeded the 30-second test timeout during
  an Axe scan in the customer-panel journey; 35 other cases passed and 2 were
  skipped. This is a resource-contention observation under twice the normal
  suite workload, not the hosted single-run failure. The timeout was not
  increased to mask it.
- `gh issue list --state open` returned no open GitHub issues at review time.

## Current local work

- Expanded backup recovery status into an explicit evidence report. It names the
  latest validated backup and its verification time, last rehearsal attempt,
  exact passing recovery point/proof level, confirmed offsite upload, and last
  successful files/database restore from that offsite copy. The UI states that
  upload records do not prove live remote reachability, and that archive-level
  restore does not prove database import or application health. Recovery
  confidence is now degraded when a newer backup has not itself passed a
  rehearsal, even if an older recovery point passed.
- Added Go regression coverage for offsite upload/restore timestamps and
  current-backup confidence, plus browser cases for both failed-newest/older-
  proven and passing-newest/offsite-present states. Final evidence: `make
  check` passed (API artifact check, `go vet ./...`, all Go packages; root
  package 71.403s); focused race tests passed; JavaScript unit tests passed
  (17/17); the fresh browser suite passed (20 passed, 1 optional auth test
  skipped), including Axe on recovery status; `make build`, syntax checks, and
  `git diff --check` passed. These checks do not establish a real offsite
  provider restore or installed-host application recovery.

- Added the first per-site guided lifecycle workflow. It links existing import
  and create flows, validation, deploy history, TLS troubleshooting, backup
  proof/rehearsals, staging clone/promotion, and administrator retirement
  preview. WordPress/WP-CLI state, PHP-FPM counters, recent bounded error-log
  samples, and deployment status are shown in a diagnostic panel. New site
  creation now opens this guide. The UI explicitly leaves live application
  HTTP health and Caddy HTTPS handshake as unverified without probes.
- Browser regression now exercises the workflow, its unknown-proof messaging,
  WordPress status action, log excerpt, and staging link. Initial E2E review
  caught and fixed a detached-container output reference and invalid direct
  children on the ordered list. `node --check` passed, the UI unit suite passed
  (17/17), and `make build` passed. The final disposable browser run passed
  **19 tests with 1 optional customer-auth test skipped**. It includes the
  lifecycle workflow's Axe scan and all administrator workspace navigation.
  The navigation smoke intentionally avoids repeating a full-page Axe scan on
  every workspace after that made the broad test exceed its timeout; dedicated
  accessibility scans remain on the overview, customer panel, and new workflow.
  `node --check` and `git diff --check` passed. This UI-only change does not
  close any installed-host production certification gate.

- Corrected the database-admin posture check: it no longer parses loose Apache
  `Require` lines and claims they restrict the phpMyAdmin/phpPgAdmin endpoint.
  The security response now exposes `configuration_status` and
  `enforcement_status`; installed config is `detected`, while effective access
  remains `unverified`. The dashboard renders both fields. Apache config
  discovery uses `Lstat` and only recognizes a regular non-symlink file.
- Started the handler-replay migration with Node tooling. Its request has a
  strict typed decoder/validator at queue admission and execution. The worker
  uses a `siteOperationCommand` and `siteOperationPrincipal`, rechecks current
  durable ownership and role/token scope, acquires its site mutation lock, and
  calls the shared Node tooling service directly. Regression tests verify the
  worker operation succeeds without relying on the HTTP handler and reject
  unknown fields and inadequate scopes. Other site-operation routes still
  replay HTTP handlers; this architectural migration remains open.
- New security and typed-operation tests passed normally and under `-race`;
  `git diff --check` passed. Final `make check` passed on this source: API
  artifact check, `go vet ./...`, and all packages, with the root package at
  67.125 seconds. No Apache runtime allow/deny test was available, so the
  security posture remains explicitly unverified.

- Continued the typed operation extraction with Python deployment. Both the
  direct HTTP adapter and durable worker now call a shared lifecycle service;
  the worker validates a strict command, rechecks current site ownership and
  `deploy:write` policy, and no longer replays the Python HTTP handler. The
  service owns the site mutation lock, audit intent, pending/running manifest
  transitions, and helper invocation. Caller-supplied root/state fields are
  ignored. A regression test checks the helper invocation and persisted
  manifest through the durable worker path.
- Updated `DEVELOPMENT_PLAN.md` and `CHANGELOG.md` to track this bounded
  architecture increment. Other durable site operations still use handler
  replay; job persistence/orchestration and the broader cPanel stage
  decomposition remain open work, not completed milestones.
- Final-source verification passed: `make check` (API artifact check, `go vet
  ./...`, and all Go packages; root package 70.983 seconds), focused Python
  authorization/deployment tests, focused `go test -race`, and `git diff
  --check`. The earlier exact-source AlmaLinux 9 Caddy/MariaDB installation
  smoke, run 40992833027 for base commit 6ca9cbf, also completed successfully;
  it does not close repeated host recovery certification.

- Implemented the P1 restore-timeout and API-token-limiter corrections in the
  working tree. Site-operation routes now carry timeout classes; local restore
  has two 120-minute helper windows plus a 15-minute compensation reserve,
  staging creation has a 165-minute budget, and offsite restore adds the
  configured total-transfer deadline. The offsite staging download now uses
  the operation request context, so worker cancellation reaches the transfer.
- Reworked API-token throttling into bounded LRU caches for token, authenticated
  account, and trusted client source. Initial bursts are 60/token, 600/account,
  and 1,200/source, separate from sustained rates of 600, 6,000, and 12,000 per
  minute. A full cache evicts least-recently-used state instead of rejecting a
  new valid token; raw credentials, usernames, and client addresses are not
  retained as keys.
- New focused tests pass for timeout classes, lease renewal during a long
  restore, token burst/refill, per-account and per-source aggregation, LRU
  admission under 100 concurrent new identities, and bounded cache behavior.
  The pre-existing canceled staging database restore test verifies cleanup and
  recovery-required reporting when compensation itself fails.
- `make check` passed after the implementation: API artifact check, `go vet
  ./...`, and all Go packages; the root package completed in 67.654 seconds on the final source.
  Targeted `go test -race` passed for timeout, lease-renewal, and limiter
  concurrency tests; a final `go vet ./...` and `git diff --check` also passed.
  These tests do not substitute for installed-host power-loss/ENOSPC
  certification.

- `tests/e2e/critical-navigation.spec.js`: expect the actual upper-bound quota
  copy (`up to … estimated bytes remain`).
- `CHANGELOG.md`: record the corrected browser regression assertion.
- `DEVELOPMENT_PLAN.md`: prioritized milestones and objective acceptance
  criteria for all open production gates.
- `docs/lab-results/2026-10-30-repository-production-gate-24f8bee.md`: exact
  source and measurements for the repository production gate.
- `docs/API_COMPATIBILITY.md`: published the beta versus post-1.0 API
  compatibility contract and linked it from API, upgrade, and release guides.
- `PROGRESS.md`: this evidence and next-step record.

API contract validation passed: `make api-check`, `make release-check`, the
targeted OpenAPI contract tests, documentation reference/link checks, and
`git diff --check`. The M5 API-policy publication item is done;
release-candidate SDK compatibility testing and the independent security
review remain open.

Ran the pinned local security tools on `b434e3b`: govulncheck found zero
reachable vulnerabilities and one uncalled `golang.org/x/crypto/openpgp`
module advisory (no fixed version); staticcheck reported no diagnostics. The
advisory is documented and not suppressed in
[`docs/lab-results/2026-10-30-local-security-scan-b434e3b.md`](docs/lab-results/2026-10-30-local-security-scan-b434e3b.md).

The E2E fix is committed locally as `2d2e2cd`; the plan/progress documents are
also committed on the local branch. This file records the latest audit
evidence. Nothing has been pushed or dispatched remotely. The E2E run used a
binary rebuilt from this worktree.

## Current work — cPanel migration compatibility evidence

Implemented an expanded migration preflight and export flow:

- Bounded cPanel userdata inspection now proposes main/addon/subdomain/parked
  domain mappings and source document roots, with provisional status and
  collision/activation caveats.
- SQL dump headers contribute source database version/family evidence and are
  compared with destination configuration. Missing values and cross-family or
  major-line differences remain unknown/warnings rather than guarantees.
- Maildir inspection reports address validity, `cur/new/tmp` structure,
  approximate message-file counts, and data bytes. It explicitly does not
  claim mailbox credentials or mail delivery are validated.
- The optional existing SSH Migration Doctor flow now displays source PHP
  extension checks and compares against the destination PHP CLI inventory.
  Source and destination database versions identify server/client/configured
  evidence. CLI data does not claim per-site PHP-FPM parity.
- Preview and post-import reports show a DNS/mail/TLS cutover checklist and
  distinct post-migration checks for files, databases, domains, mail, and
  application rehearsal. Evidence downloads as JSON and Markdown; SSH keys are
  never included in reports.
- Added Go regression coverage for archive inspection and post-import statuses,
  plus a Playwright upload/preview/download journey. The E2E runner accepts an
  optional grep for focused runs.

Validation on the current worktree: `make check` passed (API artifact check,
`go vet ./...`, all Go packages); focused migration and scanner tests passed;
JavaScript syntax checks and `npm run test:unit` passed (17 tests); the focused
Playwright migration report and customer-panel journeys passed (2 tests).
The complete Playwright suite passed the new migration journey but timed out
once in the pre-existing customer-panel test while closing a browser context;
the isolated rerun passed. This does not change the documented host recovery,
mail delivery, DNS propagation, or production certification gaps.

Committed locally as `6c12cd1` (`Stephan Loesevitz <stephan.loesevitz@gmail.com>`).
No remote push or merge was performed for this task.

## Release blockers and evidence gaps

The authoritative P0 table still marks installed-host power loss and broad
ENOSPC testing, 20–50 repeated recovery runs, current-source application
restore/runtime certification, live notification delivery, capacity
certification, upgrade/security lifecycle evidence, and release-evidence
reconciliation as partial or open. Existing passing code tests and historical
QEMU runs do not close those gates.

An earlier environment snapshot said KVM was unavailable; that is no longer
the current state. The Rocky Linux 9 KVM job below is running as `stephanl`
with `/dev/kvm` accessible. Its source is still older than `HEAD`, its virtual
disks use writeback cache, and the repeated matrix has not completed, so it
does not close a current-source or power-loss gate.

## Next steps

1. Review the active local Rocky matrix artifacts when its process exits; run
   a current-source cohort only after deciding which matrix cases it can
   validly establish.
2. Continue with repeated host recovery, application restore, operational
   notification, capacity, upgrade, and independent security gates in
   `DEVELOPMENT_PLAN.md`.


## More specific site incident evidence — 2026-10-30

- Filesystem-pressure findings now state whether free bytes, free inodes, or
  both fell below the 10% headroom threshold, while retaining actual capacity
  counts and sample time. This gives operators a concrete resource to address.
- Database engine probe failures now distinguish timeout, connection refusal,
  authentication rejection, missing socket/helper, and other probe failures.
  Diagnostic details are bounded and do not echo raw helper output or secrets.
- Added Go regression coverage for the classification and redaction rules and
  extended the browser incident journey to assert byte/inode and refused-
  connection evidence. Focused `go test ./... -run ...`, `node --check`, and
  `git diff --check` passed. Full `make check` passed, and the focused
  disposable Chromium journey passed (1/1). Hosted exact-source CI and
  production-host certification gates remain open.

## Hosted verification for site incident diagnostics — 2026-10-30

- Exact source `c155752c64979ec1e4fb960a9c04e318047efd73` passed hosted CI
  [41033987875](https://github.com/cyberducttape/StePanel/actions/runs/41033987875),
  including formatting, release checks, vet, full Go coverage suite, race
  tests, recovery drills, tmpfs ENOSPC, MySQL/PostgreSQL restore integration,
  static analysis, container validation, and browser E2E. CodeQL
  [41033987807](https://github.com/cyberducttape/StePanel/actions/runs/41033987807)
  and documentation [41033988021](https://github.com/cyberducttape/StePanel/actions/runs/41033988021)
  also passed.
- The exact-source AlmaLinux 9/Caddy/MariaDB installed-host smoke
  [41033987854](https://github.com/cyberducttape/StePanel/actions/runs/41033987854)
  is still running without a reported failure. It is not counted as passed yet.
  Repeated recovery, physical power loss, production capacity, and other P0
  certification gates remain open.

## Descriptor-rooted file-manager operations — 2026-10-31

- Replaced pathname preflight checks followed by pathname-based file-manager
  operations with a single embedded Python helper that opens the site's
  document root and traverses each component using directory descriptors and
  `O_NOFOLLOW`. Reads, listing, atomic upload publication, directory creation,
  no-replace rename, and recursive deletion stay bound to opened descriptors.
- Extended the installed-host smoke with a `runuser` interposer that swaps a
  checked directory for a symlink immediately before the site-user operation.
  It exercises list/read/write/mkdir/rename/delete and verifies sibling files
  remain unchanged. The smoke cannot run on this development host because it
  requires the installed root broker, account-management helper, and managed
  system account.
- Local validation passed: Bash syntax, ShellCheck, embedded Python compile,
  `git diff --check`, and a temporary-directory runtime check covering normal
  operations, symlink confinement, and setgid group inheritance. The
  installed-host smoke exposed a setgid regression in new directories. An
  initial chmod-based correction still failed for users outside the web
  group, so directory creation now relies on kernel setgid inheritance under
  a bounded temporary umask. The rerun for this final correction is pending;
  no host certification is claimed from either failed run.

## Current continuation checkpoint — 2026-11-04

- Exact checked-out source: `633da3d6` (`main`, equal to `origin/main` at
  inspection); worktree was clean before this documentation update.
- `make check` passed on this source: generated API artifacts, shell syntax
  and cgroup/Node runtime contracts, `go vet ./...`, and the full serialized
  Go test suite (`GOMAXPROCS=2`, `-p 1`, 10-minute package timeout).
- Exact-source evidence generated from commit
  `d462aae7450ae8cfc92de33d45def715109325ef` found that the code content is
  equivalent to passing CodeQL and CI integration runs on `633da3d`, plus a
  7/7 installation-smoke run and ext4 quota smoke. Documentation has no
  equivalent run because this checkpoint changed `PROGRESS.md`. The report
  counted 4 executable checks passed and 5 incomplete, with 17 of 21 P0 gates
  incomplete. It is recorded in the command output, not checked in as a
  release artifact.
- The latest repeated recovery cohort is not equivalent to this source. Its
  run `41191938794` had one failed host job in repeat 2, AlmaLinux 9/Apache/
  MariaDB; GitHub returned 403 for unauthenticated job logs and 401 for its
  diagnostics artifact, so the failure cause remains unknown and must not be
  guessed or marked resolved.
- The remaining local typed-operation milestone is M0s in
  `DEVELOPMENT_PLAN.md`: six durable site-operation routes still replay HTTP
  handlers. No route was changed in this checkpoint; the staging and restore
  handlers each own multi-resource rollback logic, so their extraction needs
  dedicated service-boundary work and regression tests rather than a dispatch
  shim.
- Installed-host recovery certification was not run. The local KVM harness
  requires a 4 GiB guest plus 2 GiB host reserve; available host memory was
  below that preflight. No KVM certification process was active at inspection.
  A local `gh auth status` also reported an invalid GitHub token, so current
  hosted-run status could not be queried through `gh`; the unauthenticated
  exact-source evidence generator did retrieve the public workflow summary.
  Neither limitation affects the passing local `make check` result.
- Production remains **NO-GO**. This software check does not close repeated
  installed-host recovery, physical power-loss/ENOSPC, current-source
  application recovery, live alert delivery, capacity, upgrade, or
  independent security-review gates.

### Next actions

1. Continue M0s by extracting one operation into a typed service with explicit
   principal, lock, audit, and recovery contracts; add direct worker and HTTP
   adapter regression coverage before converting another route.
2. Run the corrected descriptor-rooted file-manager smoke on an installed
   host and reconcile its outstanding setgid regression evidence.
3. Run current-source installed-host recovery and repeated failure matrices
   on a runner that satisfies the KVM resource preflight; retain the exact
   source SHA and artifacts.

## Race-gate timeout alignment — 2026-11-04

- The first local `make test-race` run hit the Makefile's inherited 10-minute
  package timeout in the root package. The test process was still CPU-active;
  the timeout stack was in the site-operation test fixture opening and
  migrating SQLite databases, not in a reported race.
- `Makefile` now has an independent `RACE_TIMEOUT` default of 15 minutes,
  matching `.github/workflows/ci-integration.yml` and
  `scripts/production-gate.sh`. The ordinary unit-test timeout remains 10
  minutes.
- `make test-race` then passed on this checkout across all packages. The root
  package completed in 664.618 seconds; internal packages passed afterward.
  This is local evidence and does not replace hosted CI or installed-host
  certification.
- After the Makefile change, `make check` also passed on the updated tree:
  generated API artifacts, shell contracts, vet, and all Go packages (root
  package 92.370 seconds). `git diff --check` passed before commit.
- Exact-source evidence for `63e84358c2fa08843053859c185429baa91be628`
  reports 0 of 9 hosted checks as equivalent because this source changed the
  Makefile; their latest results are context only. Hosted CI must run against
  this code before its CI status is considered current. The P0 table remains
  at 17 incomplete gates and production remains **NO-GO**.

## Continuation — broker restart recovery and customer portal context — 2026-11-15

- Worktree: `/home/stephanl/StePanel-next`, branch `next-work`, based on
  `99876a2d8dd8cb1cfcaf1c50f762881a4c92d703`; no changes were pushed or
  merged.
- Addressed the installed-host broker restart failure: the unprivileged broker
  client retries only `ENOENT`/`ECONNREFUSED` connection attempts before any
  request bytes are sent. It never retries an ambiguous mutation after
  connecting. Creation recovery journals distinguish retryable broker
  unavailability from operator intervention and retry rollback after restart.
- The updated Rocky Linux 9.8 installed host passed the focused broker
  interruption smoke at 0.2, 1, and 3 second kill points. Each creation
  completed after broker restart, each site terminated cleanly, and the smoke
  reported `root broker interruption smoke passed`. This is targeted evidence;
  the enclosing installed-host run was interrupted and its overall matrix is
  not a pass. The prior round-2 failure remains a reproduced scenario now
  covered by this focused rerun, not a completed repeated-host certification.
- Customer UI changes guard optional WordPress creation controls and add the
  controls to the customer form; bind file editor reads/saves, folder actions,
  and uploads to their originating site/path; clear rows and disable the
  toolbar while a new directory loads; preserve last-known inventory and show
  retry on overview failure; and keep route navigation separate from the
  operator scroll spy. Updated docs correct WordPress, CLI, file-manager, and
  single-host network descriptions. M0y in `DEVELOPMENT_PLAN.md` tracks the
  objective browser acceptance contract.
- Local verification: `make check` passed (`go vet ./...` and all Go packages;
  root package 99.382s), frontend unit tests passed 17/17, browser test
  discovery listed 23 tests, JavaScript syntax checks passed, and
  `git diff --check` passed. `npm run test:e2e` collected all 23 tests but
  skipped them because `STEPANEL_E2E_BASE_URL` and credentials are
  unavailable; no browser workflow is counted as passed.
- Remaining blockers: hosted exact-source CI, browser execution of M0y, full
  installed-host failure matrix, physical power-loss/ENOSPC/database-outage
  repeats, repeated WordPress application recovery, upgrade certification,
  capacity measurements, live notification delivery evidence, and independent
  security review remain open. Production remains **NO-GO**.

## Merge-source verification — 2026-11-15

- Merged `next-work` into the latest `origin/main` (which advanced to
  `7da02b21` after the feature branch was created) with no conflicts. Merge
  source is `e6602f25af31d1e6ee43386b747b68f547832135`.
- `make check` passed on the merged source after downloading the updated
  dependencies: generated API artifact validation, shell/cgroup/runtime
  contracts, `go vet ./...`, and all Go tests. Root package completed in
  99.575s; rootbroker package passed in 6.014s.
- The customer Playwright flow remains unverified at runtime: the suite
  collected 23 tests and skipped all 23 because no disposable seeded instance
  credentials were configured. Browser test discovery and JS syntax checks
  alone are not acceptance evidence for the UI behavior.

## Customer browser regression correction — 2026-11-15

- The first exact-source UI run on `e1ccfdec` failed because the test's first
  `/api/sites/overview` request belonged to the operator site grid, not the
  customer panel. The failed job's Playwright trace confirmed the panel itself
  had loaded normally; the failure was in test fault targeting.
- Changed the fixture to let the site grid request succeed and inject a 503
  into the following customer overview request. The retry then returns the
  real mocked inventory. This specifically exercises “unavailable” versus
  “empty” behavior.
- Source `cdbb2519` passed the local disposable UI run: 22 browser tests passed,
  one customer-credential isolation test was expectedly skipped. The targeted
  customer workflow passed, including the 503/retry case, WordPress form
  initialization, delayed cross-site file read, stale-row clearing, and
  site-bound save.
- The exact-source GitHub `ui-e2e` job passed on `cdbb2519` in run
  [43781918565](https://github.com/cyberducttape/StePanel/actions/runs/43781918565).
  The Go test/coverage job passed formatting, release check, vet, full tests,
  ENOSPC, benchmarks, and coverage floors. The complete integration run then
  passed race tests, recovery drills, real tmpfs ENOSPC recovery, MySQL 8.0
  restore and restore-ENOSPC checks, PostgreSQL restore privilege checks,
  static analysis, and the container/infrastructure checks. CodeQL passed in
  [43781918626](https://github.com/cyberducttape/StePanel/actions/runs/43781918626).
  The earlier UI failure on `e1ccfdec` was cancelled after the fixture fix;
  the `cdbb2519` run is green. The separate install smoke on `e1ccfdec` is
  still running and must be reviewed independently; the `cdbb2519` change
  after it is test-fixture-only.

## Current-source browser verification — 2026-11-20

- Source: `1a62c4201775e19fb305d58911488543ff6e9b3e`.
- Built a fresh binary from this checkout with `go build -o
  /tmp/stepanel-current ./cmd/stepanel`, then ran
  `scripts/e2e-ui-test.sh /tmp/stepanel-current` against its disposable
  control plane. Playwright and axe passed 24 tests; one credential-isolation
  test was skipped because its optional customer credentials were not set.
  The account-owner UI flow passed, including WordPress creation controls,
  page-error detection, inventory failure/retry, delayed file reads across a
  site switch, stale-row clearing, and site-bound writes. Every operator site
  workspace tab passed axe with both unavailable and empty inventory data.
- An initial local attempt used the repository's pre-existing `./stepanel`
  binary (mtime 2026-11-01) and failed several checks. That run is excluded:
  it did not represent current source. Rebuilding from the exact checkout
  removed those failures.
- Hosted CI `44703898628` ran the same source; its `ui-e2e` job passed, while
  the full Go test job was still running at the time of this update. Installed
  recovery cohort `44702646288` is also still running; no host repetitions
  from that cohort are counted until its results and artifacts are reviewed.
- This UI evidence closes no host-level production gates. Production remains
  **NO-GO**.

## Tenant-bound domain claims — 2026-11-21

- Bound customer domain authorization to the tenant ID in the current sealed
  site capability. Route activation, staging, domain verification, and the
  durable WordPress creation worker now reject verified claims owned by a
  different tenant, even when the site name is the same.
- Replaced site-wide reservation mutation with generation-scoped updates.
  Creation jobs carry an opaque SHA-256 claim-generation reference (not the DNS
  TXT token); confirmation and failure re-arming require the original site,
  tenant, domain, and generation to match. Expired or replaced claims belonging
  to another tenant are left untouched.
- Added a regression that expires tenant A's verified claim, lets tenant B
  reserve and create the reused site name, confirms only B's claim, and proves
  A cannot reverify afterward. Added bounded-prune persistence/reopen coverage,
  per-tenant reservation-limit coverage, and state-size rollback coverage.
- Expired reservations are pruned at startup and in bounded batches during
  periodic maintenance. Claim creation, verification, and prune counts are
  recorded through the audit telemetry path. Confirmed claims are not pruned.
  State writes are capped at 4 MiB and tenants can hold at most 100 live
  pending/reserved claims.
- Local evidence: focused domain-claim/site-creation regressions pass;
  exact-source `make check` passes, including generated API/helper contracts,
  `go vet ./...`, and the full Go suite (root package 117.374s); the focused
  regressions pass again after the final owner-check change; and
  `git diff --check` passes. Hosted CI for this source is pending.
- No production recovery or capacity gate is closed by this change. Production
  remains **NO-GO**.

## File-manager rename and upload fairness — 2026-11-21

- The development Local file manager now performs Linux `renameat2` with
  `RENAME_NOREPLACE`, using file descriptors opened from `os.Root`-confined
  parent roots. If the kernel/filesystem lacks the atomic primitive, rename
  fails closed. A racing `EEXIST` is returned as a destination conflict.
- Added a deterministic test hook and regression that creates a destination
  after the initial check but immediately before publication; the new file
  and original source are both preserved.
- Replaced the shared upload semaphore with bounded per-tenant (2) and host
  (8) admission. Saturated upload requests get HTTP 429 plus `Retry-After`,
  while unused host slots remain available to other tenants.
- Focused rename and upload-admission tests pass, as do `go test -race
  ./internal/sitefiles`, focused root-package race tests, and exact-source
  `make check` (root package 115.864s). Hosted CI for this source remains
  pending. Production helper behavior was
  already using no-replace semantics; this change aligns the development
  implementation and API admission policy.

## Installer change preview — 2026-11-21

- The installer dry-run now lists each selected optional integration and its
  actual effects, including Apache ModSecurity mode, restricted database-admin
  routing, mail/FTP service activation choices, malware scanning, Fail2ban,
  Certbot timer activation, and Node.js versions.
- It explicitly distinguishes installing/configuring an optional service from
  activating it after the core commit, and says pre-existing mail/FTP service
  state is preserved when activation is off. For database-admin on Caddy or
  OpenLiteSpeed it reports package-only installation, since this installer
  does not configure a web route for those servers.
- Added a shell contract test covering all optional selections, activation
  variants, unsupported web-route behavior, and placement in the pre-mutation
  preview. `make shell-contract-check` and exact-source `make check` pass;
  `git diff --check` passes. No host installation was performed.
- This improves first-run transparency but does not close the clean-host
  installation, first-site, backup/restore, or production-certification gates.
- The release-artifact verifier now requires this helper in packaged archives,
  so setup cannot silently lose the pre-install feature plan in a release.
- Built a GoReleaser snapshot from exact source
  `52a2f936b1c6838117e170e3380349aaf3b503db` in an isolated worktree. Both
  amd64 and arm64 archives contain the guided CLI, installer, and all required
  preflight/change-plan helpers; SHA256 checks pass. Extracted the amd64
  archive and ran `stepanel setup --help` and `stepanel version`; both
  succeeded and reported the expected source commit. This is a package smoke,
  not a tagged release or installed-host test.
- Release-artifact CI now extracts the native-architecture binary and checks
  that the packaged `setup` command starts and exposes its expected options.
- Running the full verifier against the snapshot with synthetic local evidence
  uncovered a `pipefail` false negative: `tar -tzf | grep -q` caused the
  verifier to report an existing `LICENSE` as missing because grep closed the
  pipe early. The verifier now records each archive listing once and searches
  the file; `check-release.sh` rejects tar-listing/early-grep pipelines. The
  full archive verifier passes on both snapshot architectures, including the
  packaged CLI smoke. The fixture uses synthetic evidence/SBOM only to exercise
  the verifier; it does not constitute signed release evidence.
- Ran `make evaluate` in an isolated worktree. The compiled panel bound to
  `127.0.0.1:8080`, completed startup recovery, returned HTTP 204 from `/livez`
  and HTTP 200 with dashboard HTML from `/`. The disposable process was
  stopped cleanly; no host installation or customer data was involved.

## Correct published archive download commands — 2026-11-21

- Fixed the README, install guide, and v0.6-to-v0.7 upgrade guide: all three
  used a lowercase archive name that did not exist on the GitHub release.
  The actual published artifact is `StePanel_0.7.0_linux_amd64.tar.gz`.
- Executed the corrected download and checksum commands against the actual
  v0.7.0 GitHub release. The archive downloaded, its SHA256 checksum passed,
  and its tar listing was readable.
- `make release-check` now verifies the download filename matches the
  published artifact convention and rejects the old lowercase form.
- This fixes release installation instructions; it does not make current
  `main` features available in v0.7.0 or substitute for a new tagged release.
- Rebuilt the GoReleaser snapshot from exact source
  `27134a9f9d995b133a92f279fd049f57ce18add4` in an isolated worktree. Both
  architecture archives pass the full local artifact verifier, including
  helper/document inventory, archive checksums, and native `setup --help`.
  The packaged binary reports version 0.9.0 and the exact source commit. The
  fixture's evidence and SBOM are synthetic, so this is not signed release
  evidence or publication approval; no clean-host install was run.

## Check backup prerequisites before collecting setup answers — 2026-11-21

- The guided wizard now checks for rclone, at least one configured remote, and
  a readable rclone configuration path before asking for a panel hostname,
  administrator password, or MFA code. It now selects and tests the actual
  backup destination before collecting admin credentials, using a
  write/read/delete probe.
- Regression coverage asserts missing rclone or a missing remote stops before
  the guide consumes any answers, hashes a password, or verifies an MFA code.
- The selected remote is probed before administrator password hashing and MFA
  verification; regression coverage checks that ordering, including retries
  after failed remote probes. CLI setup tests were updated for the new prompt
  order.
- Focused setup tests and exact-source `make check` pass (root package
  118.495s), along with `make release-check`, documentation links, and
  `git diff --check`. Hosted CI remains queued; no host installation was run.

## Separate first-run evaluation from native installation — 2026-11-21

- The guided setup greeting now directs people who only want to explore to
  `make evaluate` before it checks for rclone or asks any installation
  questions. It states that evaluation stays on loopback, changes no host
  services, has no production login, and must not receive customer data.
- README and install instructions now explain that Go 1.21+ can bootstrap the
  exact Go 1.26.11 toolchain pinned by `go.mod` through Go's default automatic
  toolchain selection. This removes a manual toolchain-install step while
  retaining the project's pinned build compiler.
- Verified the bootstrap experimentally with Go 1.21 and Go 1.23 launchers
  against a temporary module declaring `go 1.26.0` and `toolchain go1.26.11`;
  both selected Go 1.26.11. No system Go installation was changed.
- Added a guided-setup transcript assertion for the evaluation instructions.
  `make check`, `make release-check`, documentation links, and `git diff
  --check` pass on this source. This does not provide the unpublished guided
  installer in the v0.7.0 archive or certify a host installation.
- The setup wizard now pauses immediately after stack selection when MySQL,
  PostgreSQL, or OpenLiteSpeed is selected. It names the smoke-matrix gap and
  asks for explicit confirmation before checking backup storage or collecting
  passwords/MFA. A regression test declines and verifies no storage probe or
  credential processing occurs; a second test accepts and continues.
- `install.sh --guided` now identifies the actual OS and prints evidence for
  the recommended Caddy/MariaDB profile before launching setup. The exact
  selected OS/web-server/database combination is still shown during the
  installer preflight before host mutation. The support-tier contract test
  verifies this ordering with a fixture OS identity.
- The release artifact verifier now extracts each packaged `install.sh` and
  support-tier helper and checks that OS support is printed before the setup
  wizard runs. `check-release.sh` requires that contract. A non-publishing
  GoReleaser v2.17.1 snapshot built both amd64 and arm64 archives from source
  `920a1997`; the artifact verifier passed on both archives, including the
  native packaged `stepanel setup --help` smoke. The evidence and SBOM used
  for this local verifier run were synthetic, so this is packaging evidence,
  not official signed release evidence or host-install certification.
- The README quick-start now links local preview users directly to the local
  evaluation section and its `make evaluate` command, instead of the developer
  workflow (`make check` / `go run`). The destination states Git, Go 1.21+,
  automatic toolchain download, and first-build internet requirements. The
  evaluation-entrypoint contract test checks the link and instructions.
- Ran the disposable browser suite against a fresh binary built from exact
  source `656f12d2`: 28 passed, 1 skipped, 0 failed. The skip is the separate
  customer-session test, which requires a second customer credential. The
  passing first-run journey verified health degradation details, the primary
  action switching to WordPress creation, WordPress form initialization, and
  backup/recovery next-step evidence. This exercises the panel UX, not actual
  host-level site provisioning or application restore certification.

## Recheck first-run setup contracts — 2026-11-22

- On current `main` (`e5fae4ad`), `make shell-contract-check`,
  `make release-check`, and `git diff --check` passed. The setup-focused
  contract run covered pinned-toolchain bootstrap (including missing and old
  Go), root-owned installer settings and malformed quoted values, installer
  support and preflight decisions, local evaluation startup/cleanup, and
  first-login guidance. It is local contract evidence, not an installed-host
  or release certification.
- At the time of this entry, the Ubuntu 24.04 + Caddy + MariaDB interruption
  run [45040904045](https://github.com/cyberducttape/StePanel/actions/runs/45040904045)
  was still active. It subsequently passed installation, an HTTPS WordPress
  database restore proof (4.539 s), and one recovery-matrix iteration; see the
  [result report](docs/lab-results/2026-11-22-ubuntu-packaged-first-host-smoke-e5fae4a.md).
- The exact-source follow-up install smoke [45060415981](https://github.com/cyberducttape/StePanel/actions/runs/45060415981)
  passed on `d2695cd0`: packaged install and cleanup completed, the WordPress
  HTTPS/database recovery proof measured 4.512 s, and one recovery-matrix
  iteration passed. Its artifact has no fresh-host `wc -l` warning. This is
  one disposable-host pass, not repeated release certification; see the
  [result report](docs/lab-results/2026-11-22-ubuntu-packaged-first-host-smoke-d2695cd.md).


## Make guided setup reuse saved answers reliably — 2026-11-22

- Fixed the guided-installer path where an existing user-owned
  `stepanel-install.env` was offered for reuse but failed the later root-owner
  check. Saved answers are now promoted to root ownership and mode 0600 whether
  they were reused or just generated. The promotion rejects symlinks, files
  owned by an unrelated user, group/world-accessible files, and hard links.
- Added the regression to `make shell-contract-check`; focused settings tests,
  the full shell contract suite, `make release-check`, shell syntax checks, and
  `git diff --check` all pass locally. Exact-source integration CI passed on
  `d2695cd0`; its installed-host verification is still running in
  [workflow 45060415981](https://github.com/cyberducttape/StePanel/actions/runs/45060415981).

## Explain first-run readiness failures — 2026-11-22

- The operator's first-run checklist now translates storage-capacity failures
  into named storage locations, human-readable free and required space, and a
  safe next step. It no longer presents internal check keys or raw byte counts.
- Added browser regression coverage for capacity messages while retaining
  evidence from other readiness checks.
- Local validation passed: Go build, JavaScript syntax checks, frontend unit
  tests (19/19), focused browser tests (2/2), and the full seeded browser suite
  (32 passed, 1 optional customer-context test skipped).
- Exact-source hosted CI passed for `7a271f18` in
  [run 45054850302](https://github.com/cyberducttape/StePanel/actions/runs/45054850302).
  This included formatting, `make release-check`, installer contracts, vet,
  full Go tests and race tests, disk-exhaustion and recovery drills, database
  restore checks, static analysis, container checks, and UI E2E/accessibility.
  The optional browser skip is recorded separately; all required checks passed.

## Explain offsite-storage setup for first installs — 2026-11-22

- Added a short preparation path to the install guide: configure rclone as
  root, list configured remotes, choose a `remote:path`, and use the official
  headless authorization guide when the server has no browser.
- Clarified that credentials must stay private and that StePanel probes
  write/read/delete access at the selected destination before requesting
  administrator credentials.
- Local documentation link and source-reference checks passed. Exact-source
  documentation CI [45058238503](https://github.com/cyberducttape/StePanel/actions/runs/45058238503)
  and CodeQL [45058238442](https://github.com/cyberducttape/StePanel/actions/runs/45058238442)
  passed. This is setup guidance; it does not certify a provider, remote
  policy, or installed host.

## Preserve site form entries when changing workspace tabs — 2026-11-22

- Site-tab rerenders now preserve ordinary unsaved values in the active
  workspace, then restore them after the tab reloads. The page clearly says
  when values were restored and asks the operator to verify current site state
  before applying them.
- Passwords, tokens, credential-like fields, and selected files are excluded
  from the in-memory draft. Leaving while one is present requires confirmation;
  the operator is told to re-enter it on return.
- Added a browser regression for a PHP/runtime form round trip and database
  password handling. `node --check` and frontend unit tests (19/19) pass.
  The focused browser run could not execute locally because this environment
  has no disposable E2E credentials. Exact-source UI and accessibility CI
  passed on [run 45059366069](https://github.com/cyberducttape/StePanel/actions/runs/45059366069);
  exact-source integration CI on `d2695cd0` also passed its full Go, race,
  recovery, ENOSPC, database, container, and security checks in
  [run 45060416027](https://github.com/cyberducttape/StePanel/actions/runs/45060416027).

## Clarify first-host smoke evidence and remove a fresh-install warning — 2026-11-22

- Exact-source installed-host workflow [45040904045](https://github.com/cyberducttape/StePanel/actions/runs/45040904045)
  passed on Ubuntu 24.04 + Caddy + MariaDB at `e5fae4ad`. The snapshot
  installation completed, the installed WordPress database/HTTPS recovery
  proof passed in 4.539 seconds, and one recovery-matrix iteration passed.
  This is one disposable-container run, not repeated certification; quota
  enforcement, public DNS/TLS, external offsite recovery, and tagged-release
  installation remain unproven. See the
  [run report](docs/lab-results/2026-11-22-ubuntu-packaged-first-host-smoke-e5fae4a.md).
- Traced the fresh-host `find | wc -l` warning to `/var/www/sites` not existing
  before the first site is created. Installer inventory now reports zero for
  an absent directory, with a shell regression. Focused contract, syntax,
  ShellCheck for the new helper/test, the full shell-contract suite, frontend
  unit tests (19/19), and `git diff --check` passed. Exact-source integration,
  documentation, CodeQL, release-evidence, and installed-host workflows
  passed on `d2695cd0`.

## Make first customer-site setup easier — 2026-11-22

- For accounts with no assigned sites, the customer website form now selects
  WordPress and reveals its setup fields by default. Blank PHP remains available
  with short guidance for customers who intend to upload or deploy another app.
  Mandatory domain ownership verification remains in place.
- Added customer-panel browser assertions for the empty-account default.
  `npm run test:unit` passed (19/19), `make check` passed (including `go vet`
  and the complete Go suite), and `git diff --check` passed. Browser E2E and
  exact-source hosted CI have not yet run for this change.
- This removes one first-use decision for the common WordPress path. Overall
  first-install and operational simplicity remain in progress; production
  certification gates are tracked separately above.

## Verify customer website setup and file-list layout — 2026-11-23

- The customer panel's browser E2E/accessibility job passed on `2c1b4693`,
  including the empty-account WordPress default. The exact-source integration
  workflow passed its Go suite and ENOSPC checks and was still in the race
  suite at the latest poll; CodeQL and documentation workflows passed.
- Added a browser assertion that each file-manager row has five cells matching
  the table header. This protects the file listing's layout while continuing
  the usability work. `npm run test:unit` passed (19/19), JavaScript syntax
  checks and `git diff --check` passed. The new assertion awaits hosted E2E.

## Ship the documented CLI and verify guided installation recovery — 2026-11-23

- Added `stepanelctl` to source builds, GoReleaser Linux amd64/arm64 archives,
  Docker, native install/upgrade rollback, and installed-host smoke checks.
  The release archive's CLI `help` command ran successfully from a local
  GoReleaser v2.17.1 snapshot.
- Guided publication uses a durable journal for all three executables.
  Regression coverage injects failure on the last rename and kills the
  publisher after the first and second rename. Restart tests prove the full
  old set is restored before rebuilding and the new set shares one build ID.
- Confirmed INS-03's cancellation message accurately says that system services
  were not changed and identifies the saved settings as secured and reusable;
  its contract test rejects the old “Nothing was changed” wording.
- `scripts/test-install-guided.sh`,
  `scripts/test-install-guided-settings.sh`, `scripts/check-release.sh`,
  `make release-check`, `go test ./cmd/stepanelctl`, shell syntax checks,
  ShellCheck, `git diff --check`, and full `make check` passed locally.
  GoReleaser produced both Linux archives. Exact-source release-evidence
  verification is pending a committed source identity and generated evidence.
- Packaged Ubuntu 24.04 + Caddy + MariaDB smoke
  [45100771925](https://github.com/cyberducttape/StePanel/actions/runs/45100771925)
  passed on exact code source `df838fa9`. The installer verified the installed
  CLI's root ownership and help command; WordPress HTTPS/database recovery
  measured 4,435 ms, and one recovery-matrix iteration passed. The scoped
  evidence is in
  [`2026-11-23-ubuntu-packaged-first-host-smoke-df838fa.md`](docs/lab-results/2026-11-23-ubuntu-packaged-first-host-smoke-df838fa.md).
  This was a disposable systemd-container run, not repeated certification;
  power-loss recovery and quota enforcement remain unproven.

## Exercise exact versioned release packages without publishing — 2026-11-23

- Updated the reusable installed-host smoke: ordinary runs build snapshot
  archives, while tag-triggered runs build the exact versioned archive with
  GoReleaser's current-tag override and `--skip=publish`.
- Added a manually dispatched, read-only release-candidate preflight. It checks
  tag/version/source identity, runs the recommended Ubuntu/Caddy/MariaDB
  install and WordPress recovery smoke, verifies release artifacts and evidence,
  and retains the candidate as a temporary Actions artifact. It has no release
  publication permissions or publish step.
- Added regression contracts for the workflow and updated release checks to
  enforce exact-tag propagation. `make release-check`, action SHA pin checks,
  smoke-workflow bounds, the new preflight contract, and `git diff --check`
  passed locally. YAML parsing and hosted preflight execution are still pending.
- The prior disposable-host smoke used a snapshot archive. Exact versioned
  package installation remains unproven until the manual preflight passes on a
  committed source; this change does not publish a release or certify the
  production gates.
- First hosted preflight [45134395215](https://github.com/cyberducttape/StePanel/actions/runs/45134395215) failed in the archive-build step before
  host setup because an untagged manual-dispatch checkout had no local tag for
  GoReleaser. The smoke and preflight now create the validated candidate tag
  locally at the checked-out commit (or verify an existing tag resolves to the
  same commit); nothing is pushed. YAML parsing, action pin checks,
  `make release-check`, and `git diff --check` passed after this correction.
- Hosted preflight [45134667043](https://github.com/cyberducttape/StePanel/actions/runs/45134667043) then passed end to end: exact versioned archive build and extraction, 34m41s Ubuntu 24.04/Caddy/MariaDB installed-host smoke, WordPress HTTPS/database recovery in 7,359 ms, one recovery-matrix iteration, exact-source evidence, SBOM, artifact verification, and candidate artifact retention. The test host lacked project quotas, so Git deployment failed closed as designed. No Git tag was pushed and no release was published; actual tag-triggered publication remains deliberately unexercised. This is one disposable container run, not production certification.
- The first integration attempt failed only its documentation-reference check
  because the progress note linked to generated release evidence. That link
  has been corrected; documentation, CodeQL, and release-evidence workflows
  pass on `237d1d16`. A fresh full integration run on that code-equivalent
  source passed, including Go tests, race tests, recovery/ENOSPC drills,
  database restore checks, static analysis, container smoke, and browser E2E
  ([run 45103029684](https://github.com/cyberducttape/StePanel/actions/runs/45103029684)).
- A clean source archive of `c4870e6f` was run with `GO` pointed at a missing
  executable. The real guided bootstrap downloaded Go 1.26.11, verified its
  pinned SHA-256, built `stepanel`, `stepanel-root`, and `stepanelctl`, ran the
  actual `stepanelctl help`, and reached the mocked `sudo ./install.sh --guided`
  handoff. The fake sudo prevented all host mutation; the separate packaged
  installed-host result above supplies host-install evidence.

## Remove GNU Make from the local preview path — 2026-11-23

- Changed the README quick start and setup diagnostics to launch the preview
  directly with `bash scripts/evaluate-local.sh`; GNU Make is now explicitly
  optional. The pinned compiler bootstrap and loopback-only evaluation
  protections are unchanged.
- Added a regression that runs the direct path while a fake `make` executable
  would fail if called, while retaining coverage for the `make evaluate`
  convenience target.
- The focused evaluation and installer-preflight contracts, complete
  `make shell-contract-check`, documentation links/references (93 documents),
  `go vet ./...`, full `go test ./...`, and `make check` passed. This is a
  first-run convenience improvement; it does not alter the Operator Beta or
  production-certification status.

## Use saved setup answers through the source installer — 2026-11-23

- `scripts/install-guided.sh` now accepts `--config FILE` and `--dry-run`,
  preserving each argument when forwarding to the standard native installer.
  On a fresh host it still performs the read-only preflight and builds the
  matching binaries as the invoking user. Without `--config`, it retains the
  interactive wizard. The installation guide now documents generating
  settings with `stepanel setup`, previewing them, and installing through the
  same bootstrap command.
- Regression coverage verifies a settings path containing spaces survives
  argument forwarding and conflicting config flags fail before build or
  privilege elevation. `scripts/test-install-guided.sh`, all shell contracts,
  documentation links/references (93 files), and `git diff --check` passed.
  At this point full `make check` and hosted CI for this follow-up were pending.

## Validate saved installer settings before compiling — 2026-11-23

- Relative `--config` paths now remain anchored to the caller's working
  directory when the wrapper changes into the source checkout. Before sudo,
  preflight, compiler download, or build, the wrapper rejects missing files,
  symlinks, unexpected owners, readable-by-others modes, and multiple hard
  links. The native installer still repeats its authoritative secure-file
  validation before reading secrets.
- Added regressions for relative settings paths from outside the checkout,
  missing files, and symlinks; the existing path-with-spaces forwarding test
  remains. The focused installer test, all shell contracts, ShellCheck,
  `make check` (including `go vet ./...` and the full Go suite), documentation
  links/references (93 documents), and `git diff --check` pass locally. The
  exact-source integration run for parent `5b75cb8f` exposed that the new
  shell cases inherited CI's `GOTOOLCHAIN=local` and reached the fake curl
  without `DOWNLOAD_LOG`. Both cases now explicitly select the mock's
  supported `GOTOOLCHAIN=auto`; the installer contract and complete shell
  suite pass locally with `GOTOOLCHAIN=local`. CodeQL, docs, and release
  evidence passed on `5b75cb8f`; the corrected follow-up still needs hosted CI.

## Keep the saved-settings retry command copyable — 2026-11-23

- Installer cancellation now prints the reuse command with Bash `%q` quoting.
  This preserves settings paths containing spaces and shell metacharacters.
- The focused settings contract verifies the rendered path and a shell
  round-trip. `make shell-contract-check`, shell syntax, and `git diff --check`
  passed. ShellCheck reports existing warnings in these scripts; the shared
  CI shell-lint job remains the authoritative check for this change.
- No services are changed by cancellation. This is a copy/paste usability fix,
  not a change to the saved file's ownership or installation state.

## Verify the v0.9.0 packaged first-host flow — 2026-11-23

- The installed-host job in release-candidate preflight
  [45173194319](https://github.com/cyberducttape/StePanel/actions/runs/45173194319)
  passed for the exact versioned archive built from `ab8a5151` on Ubuntu 24.04
  + Caddy + MariaDB. Installation and cleanup completed; installed WordPress
  HTTPS/database recovery measured 4,905 ms; one recovery-matrix iteration
  passed.
- The disposable host had no project quotas. Git deployment refused and the
  live site remained unchanged, which proves fail-closed behavior only. The
  final candidate-artifact verification job was queued, and no release was
  published. The current `993a4079` source still needs its own hosted checks.
- Full scope and limits are recorded in
  [`2026-11-23-v0.9.0-ubuntu-install-45173194319.md`](docs/lab-results/2026-11-23-v0.9.0-ubuntu-install-45173194319.md).

## Reconcile typed durable operation status — 2026-11-23

- Confirmed all ten `site.operation` routes have typed executors and the worker
  dispatches directly to them; no durable worker replays an HTTP handler.
  Node deployment uses typed services, revalidates its queuing token, and
  refuses rollback after lease loss.
- Focused executor, revoked-token, and lease-loss tests passed. Full `make
  check` also passed on `b633dbea`. The hosted integration run for the
  code-equivalent `993a4079` commit is queued; this architectural validation
  remains open until it completes.

## Validate audit-outcome alert rules — 2026-11-23

- Downloaded Prometheus 3.5.0 `promtool`, verified the archive against the
  SHA-256 pinned in CI, and ran it against the current audit-outcome alert
  rules. All 44 rules parsed and `observability/alerts_test.yml` passed.
- Code-equivalent integration run
  [45179420668](https://github.com/cyberducttape/StePanel/actions/runs/45179420668)
  is still running its race and recovery suites; this local alert validation
  does not replace that result.

## Clarify deferred quota readiness during setup — 2026-11-23

- The host preflight can safely defer quota inspection when the required quota
  tools are absent: it installs those tools only after installation is
  confirmed, then blocks before hosted-site provisioning unless quotas are
  enforced. The guided pre-question path still reported this state like a
  passing requirement, so both installer preflight paths now share one
  formatter that labels it “VERIFICATION DEFERRED.”
- Expanded the shell contract to check the active and deferred labels and both
  call sites, while retaining ordering and fail-closed enforcement checks.
- `make shell-contract-check`, `make release-check`, shell syntax, and
  `git diff --check` passed.
- This does not certify quota enforcement on an installed host; that remains a
  release gate.

## Clarify setup cancellation after rclone configuration — 2026-11-23

- The wizard configures rclone before its final settings-save prompt when the
  operator chooses to create a backup remote. Its old introduction promised
  no host changes until install confirmation, and its cancellation error said
  nothing had been written. Both statements hid that retained per-user
  configuration.
- The wizard now explains that rclone writes its user-level config at that
  step and that it remains if setup is canceled. Cancellation says installer
  settings were not saved and calls out the rclone config that remains.
- Added a configure-remote-then-cancel regression. Focused setup tests and
  `make check` passed, including `go vet ./...` and all package tests.
- Exact-source hosted integration, documentation, CodeQL, and candidate
  preflight checks remain pending on current main; earlier runs were canceled
  when later commits advanced the branch.

## Point setup wizard to the Make-free evaluation command — 2026-11-23

- The setup wizard still recommended `make evaluate`, despite the documented
  primary evaluation command being `bash scripts/evaluate-local.sh`. A
  newcomer without GNU Make would hit an unnecessary failure while following
  the wizard's evaluation path.
- Updated the wizard and its exact-text regression. `go test ./internal/setup
  -count=1`, formatting, and full `make check` passed (`go vet ./...` and all
  Go packages).
- Exact-source hosted checks are pending; local `make check` is not a substitute
  for that evidence.

## Make the read-only host doctor easier to rerun — 2026-11-23

- A non-root invocation previously said only to run the preflight through
  sudo, leaving a first-time operator to reconstruct the command. It now
  prints a copyable `sudo bash` invocation and safely quotes paths containing
  spaces.
- Added a doctor contract for the non-root remediation and the root success
  path. `make shell-contract-check`, `make release-check`, shell syntax, and
  `git diff --check` passed.
- Hosted checks remain pending for the current source; no host state was
  changed by this read-only flow.
- On exact pushed source `788882f3`, `make check` passed: generated API
  artifacts, the full shell-contract suite (including interrupted publication
  and installer cancellation contracts), `go vet ./...`, and all Go packages.
  The actual non-root command exited before host inspection and printed the
  correctly shell-quoted sudo command. Hosted CI and the non-publishing
  versioned candidate preflight are queued; GitHub currently reports zero
  self-hosted runners, so they provide no result yet.

## Recheck the versioned first-install candidate — 2026-11-23

- The exact-source `v0.9.0` preflight for `72f891fd` is queued as
  [45196599008](https://github.com/cyberducttape/StePanel/actions/runs/45196599008).
  GitHub currently reports zero self-hosted runners; no install result is
  available.
- A local GoReleaser v2.17.1 build produced Linux amd64 and arm64 versioned
  archives without publishing. The strict artifact verifier stopped at the
  missing exact-source evidence file (the local command had not generated the
  workflow's evidence or SBOM), so this build is not counted as a verified
  candidate. The hosted preflight remains responsible for the complete
  evidence, SBOM, archive verification, and disposable-host installation.
- Exact-source `make check`, documentation links/references, and release
  contract checks passed on `72f891fd`; no release was published.
- The exact-source `v0.9.0` Linux amd64 and arm64 archives passed
  `scripts/verify-release-artifacts.sh` on `927c6571`. The local workflow steps
  generated an exact-source release evidence report and an SPDX JSON SBOM,
  verified SHA-256 checksums and required package contents, and ran the
  packaged setup and CLI
  help commands. The disposable-host install job
  [45197434678](https://github.com/cyberducttape/StePanel/actions/runs/45197434678)
  remains queued; package verification is not install evidence.

## Recheck first-run UI and release candidate — 2026-11-24

- Moved the Websites section directly below the live first-run checklist, ahead
  of detailed operator security and infrastructure panels. This makes the
  first site's create form the next visible task after setup status, while
  preserving technical checks lower on the page. A new browser assertion
  verifies the document order. Fresh desktop and mobile captures were reviewed;
  the first-run journey and screenshot capture passed, frontend unit tests
  passed 20/20, and a fresh `go build` succeeded. The complete seeded browser
  suite passed (34 passed, one optional skip).
- The alert-notification warning now gives concrete SMTP/webhook configuration
  variables, environment file, restart, and retry steps. Distinct messages
  cover failed delivery and pending delivery. Its browser regression cycles
  through all three states and passes (1/1); focused first-run navigation and
  storage-readiness tests pass (3/3), and frontend unit tests remain 20/20.
  Hosted exact-source CI is pending.

- Follow-up visual review found the newly exposed WordPress setup details were
  cramped into one narrow form column. The responsive fieldset now spans the
  form grid; desktop uses multiple field columns while mobile stacks them.
  Seeded browser tests verify the fieldset geometry, and fresh desktop/mobile
  screenshots were reviewed. The complete browser suite passed (34 passed, one
  optional skip); the focused first-run suite passed 4/4; frontend unit tests
  passed 20/20. JavaScript syntax, documentation references/links, and
  `git diff --check` passed. Exact-source documentation and CodeQL passed on
  `4c826ce5`; its integration workflow is running Go race tests.

- On exact source `a52f9b1a9f003117f35d2947eb247c70909877c5`, `make check`
  passed, including API artifact checks, installer/bootstrap contracts,
  `go vet ./...`, and the full Go suite (root package 120.9s). Frontend unit
  tests passed 20/20.
- Rebuilt the panel binary from that source and ran the seeded Chromium UI
  suite with axe checks. Result: 33 passed, one optional test skipped. This
  includes first-run checklist navigation, customer site workflows, stale
  file-editor context protection, migration/change previews, and recovery
  evidence views.
- The nonpublishing `v0.9.0` release-candidate preflight for this exact source
  [45329483748](https://github.com/cyberducttape/StePanel/actions/runs/45329483748)
  passed. Both versioned archives, checksums, package contents, exact-source
  evidence, and SPDX SBOM verified. The Ubuntu 24.04 + Caddy + MariaDB
  installed-host smoke completed cleanup and passed one recovery-matrix
  iteration; WordPress HTTPS/database recovery measured 4,409 ms. See the
  [reviewed result](docs/lab-results/2026-11-24-v0.9.0-ubuntu-install-45329483748.md).
  The disposable host lacked project quotas, so Git deployment refused safely.
  No tag or release was published.
- The six-host, 20-repeat recovery cohort
  [45314551538](https://github.com/cyberducttape/StePanel/actions/runs/45314551538)
  was canceled before its first complete repetition. Its source commit was
  unavailable for comparison with current `main`; no repetitions count.
  Production remains NO-GO pending the documented host recovery and capacity
  gates.
- Dispatched current-main KVM abrupt-loss run
  [45332417894](https://github.com/cyberducttape/StePanel/actions/runs/45332417894)
  on `17b62c6a` (code-equivalent to `a52f9b1a`). It covers six guest-loss
  operation scenarios plus database ENOSPC and alert outage/retry. It is in
  progress; no result is counted. `cache=none` removes guest page-cache
  cushioning but does not constitute physical host power-loss evidence.

## Verify first-install support guidance — 2026-11-24

- Closed M0ac: README and installation guidance distinguish loopback preview,
  current-source Beta, the recommended Ubuntu 24.04 + Caddy + MariaDB profile,
  experimental stacks, and unsupported old fresh-install archives. The
  release contract prevents the known-broken v0.7.0 fresh-install command from
  returning.
- Hosted documentation CI passed on
  [45333744630](https://github.com/cyberducttape/StePanel/actions/runs/45333744630).
  On the updated tree, documentation references, links, and `make
  release-check` passed locally. This does not publish or endorse an archive;
  the nonpublishing candidate and production gates remain separately scoped.

## Verify first-run operator workflow on exact current source — 2026-11-24

- The first-run overview now puts site creation directly after the readiness
  checklist, defaults an empty operator workspace to WordPress, and gives
  concrete SMTP/webhook repair instructions for missing or failed operator
  alerts. The WordPress form remains responsive on desktop and mobile.
- Exact-source CI integration on `8e709070d0f8044640fe0e3d313fccbb6a26df2c`
  passed: Go formatting, vet, full Go tests and coverage floors, race tests,
  recovery drills, real tmpfs ENOSPC recovery, authenticated startup and mixed
  HTTP load, MySQL restore/ENOSPC/database-kill drills, PostgreSQL privilege
  checks, release/script checks, container validation, and seeded browser and
  accessibility tests. The full seeded browser suite passed 34 tests with one
  optional skip.
- Exact-source [documentation](https://github.com/cyberducttape/StePanel/actions/runs/45346563187)
  and [CodeQL](https://github.com/cyberducttape/StePanel/actions/runs/45346563240)
  workflows also passed. No release was published; production remains NO-GO
  under the outstanding certification gates.

## Make README first-run choices copyable — 2026-11-24

- Added a short local-preview command that stays on loopback and does not
  install host services, plus a separate native-install command for a fresh
  disposable Ubuntu 24.04 + Caddy + MariaDB server.
- Put quota, sudo/console, current-source Beta, off-site setup, and production
  certification limits before the native command so a new operator can choose
  the right path before running it.
- `git diff --check`, README link validation, documentation-reference checks
  (93 documents), and `make release-check` passed. The referenced local and
  guided installer scripts exist; the local evaluator is intentionally invoked
  with `bash` because it is not marked executable. No host installation was
  run from this documentation change.
- Then ran that exact local-preview command as the non-root workspace user: it
  built successfully, bound only to `127.0.0.1:8080`, completed startup
  recovery, returned `/readyz` with `ready: true`, and served `/` with HTTP 200.
  The process exited cleanly on Ctrl-C; port 8080 is no longer listening. Its
  generated evaluation state remains in the repository's ignored `data/`
  directory so existing local evaluation data is not removed.

## Explain customer site-plan capacity before submission — 2026-11-24

- A customer owner at their plan's site limit no longer sees an Add Website
  form that would predictably fail at assignment. The panel shows the included
  count and directs them to review usage/contact the hosting operator. The
  onboarding checklist now marks this as attention-needed and makes that the
  primary action. Unknown plan or unavailable assignments fail closed; the
  durable account store remains the authoritative enforcement.
- Added a Go regression for the rendered site-limit state and a seeded customer
  browser regression for the plan-cap message and action. Focused Go tests,
  JavaScript syntax checks, and frontend unit tests (20/20) passed. Full
  `make check` passed, including `go vet ./...`, all Go tests (root package
  121.478 s), installer contracts, and the README local-evaluation contract.
- The first hosted E2E run exposed a stale JavaScript snapshot when onboarding
  eligibility changed during a refresh. The panel now reads the eligibility
  and plan cap from the current document state whenever it renders. The seeded
  customer browser test passes locally against a freshly built panel.
- Commit `bbe33b7c` was pushed to `main` as Stephan Loesevitz. Exact-source
  [CI](https://github.com/cyberducttape/StePanel/actions/runs/45354313178)
  passed on retry, including hosted browser E2E, Go tests, race tests, recovery
  and ENOSPC drills. The first attempt's only failure was a transient network
  timeout downloading Prometheus for alert-rule validation.

## Prioritize first-site setup over optional alert configuration — 2026-11-24

- Reviewing the rendered seeded operator first-run screen showed that an
  unconfigured alert destination could outrank the first-site action even
  though it does not block creating a test site. The checklist now puts site
  creation first only for that exact condition. Critical host-health failures,
  failed/pending alert delivery, and unavailable health evidence still lead
  with health review. The alert repair remains the second visible checklist
  step.
- Added a seeded browser regression for both the nonblocking alert-only case
  and the existing critical-broker case. `node --check`, frontend unit tests
  (20/20), and the focused seeded Chromium journey passed locally.
- `make release-check` passed. Exact-source hosted
  [CI](https://github.com/cyberducttape/StePanel/actions/runs/45362207905)
  passed, including the full seeded browser/accessibility suite, Go tests, race
  tests, coverage, ENOSPC, and recovery checks.

## Verify the versioned first-install archive — 2026-11-24

- Nonpublishing release preflight
  [45365861546](https://github.com/cyberducttape/StePanel/actions/runs/45365861546)
  passed against source `9f041573`. It built amd64/arm64 `v0.9.0` archives,
  verified checksums, exact-source evidence and SPDX SBOM, then installed the
  archive on a disposable Ubuntu 24.04 + Caddy + MariaDB systemd host.
- Installer cleanup completed, the one-iteration recovery matrix passed, and
  application-level WordPress recovery verified HTTPS plus database-backed
  HTTP behavior with measured RTO 7,236 ms. Database outage and root-broker
  outage recovery also passed.
- The disposable host lacked project quotas, so Git deployment remained
  correctly fail-closed; this does not certify quota enforcement. The
  candidate and host diagnostics remain in workflow artifacts. No tag was
  pushed and no release was published; public availability requires explicit
  release authorization.

## Recover cleanly from power loss during upgrade — 2026-11-24

- N-1 run [45385058001](https://github.com/cyberducttape/StePanel/actions/runs/45385058001)
  exposed a real recovery gap after guest power loss during `filesystem_migration`:
  the installer resumed and completed, but left the persisted upgrade drain
  active, so the first backup submission received HTTP 503. The failure was
  traced to the resumed installer starting while the services were inactive;
  it therefore skipped drain cleanup gated only on a drain started in the
  current installer process.
- Successful installation now clears any persisted drain, whether this
  installer process started it or not. The guest-loss smoke asserts the drain
  row is absent before continuing.
- `make check` passed locally, including `go vet ./...`, the full Go suite
  (root package 121.627 s), and installer contracts. `bash -n` and
  `git diff --check` passed. Exact-source hosted CI and installed-host smoke
  passed. N-1 upgrade run
  [45393139799](https://github.com/cyberducttape/StePanel/actions/runs/45393139799)
  passed all eight cases, including both v0.6.0 and v0.7.0 QEMU guest-loss
  recovery at `filesystem_migration`, ordinary upgrades, and rollback checks.
- Release preflight [45389788023](https://github.com/cyberducttape/StePanel/actions/runs/45389788023)
  was still running at the time of this note; it uses an earlier commit and
  is not evidence for this fix. No release was published.

## Verify the versioned first-install candidate on current evidence — 2026-11-24

- Nonpublishing release preflight
  [45389788023](https://github.com/cyberducttape/StePanel/actions/runs/45389788023)
  completed successfully on source `8c6a4a6a6f241e9e1c0cac6bb5d008f63a967b50`.
  The amd64/arm64 archives, checksums, exact-source evidence, SBOM, and
  packaged Ubuntu 24.04 + Caddy + MariaDB installation passed. The installed
  WordPress HTTPS/database recovery measured 7,356 ms RTO; database-outage
  and root-broker-outage recovery passed. One recovery iteration is not
  repeated certification, and the disposable host did not enforce quotas.
  The candidate remains unpublished; the
  [reviewed report](docs/lab-results/2026-11-24-v0.9.0-ubuntu-install-45389788023.md)
  includes artifact checksums and limits.
- Current product-source installation smoke
  [45393107958](https://github.com/cyberducttape/StePanel/actions/runs/45393107958)
  passed on `9594ee7b`: the snapshot archive installed and cleaned up, the
  installed WordPress HTTPS/database recovery measured 7,781 ms RTO, and one
  recovery-matrix iteration passed. This is not a versioned-release test or
  repeated certification.
- On exact source `9594ee7b`, local `make check` passed. Hosted integration,
  CodeQL, documentation, and exact-source recovery checks passed. The N-1
  matrix [45393139799](https://github.com/cyberducttape/StePanel/actions/runs/45393139799)
  passed all eight cases; the installed-host smoke
  [45393107958](https://github.com/cyberducttape/StePanel/actions/runs/45393107958)
  passed with a 7,781 ms WordPress recovery proof. The fix and evidence record
  are pushed to `main` as `9594ee7b`, `16518297`, and `c57b602b`.

## Make database tasks easier to find in the site workspace — 2026-11-24

- Moved the Databases tab into the everyday site-workspace tab row, beside
  Overview, Domains, and Backups. Runtime tuning and other specialist controls
  stay under Advanced administration.
- Updated the customer workspace regression to check Databases is visible
  without expanding Advanced, and that a direct `tab=databases` link selects
  it without opening the advanced group. ArrowRight navigation from Domains
  selects Databases, and the full workspace accessibility scan now expects
  five everyday tabs.
- `node --check web/static/sites.js`, frontend unit tests (20/20), and the
  seeded customer Playwright/accessibility journey passed against a fresh
  panel build. Both workspace axe scans passed with unavailable and empty
  inventories. `git diff --check`, release checks, and documentation references
  passed. Exact-source hosted UI E2E, documentation, CodeQL, release evidence,
  and full integration including Go tests, race tests, ENOSPC, recovery, and
  database restore checks passed on `ef0ca96d`; see
  [CI integration run 45404480491](https://github.com/cyberducttape/StePanel/actions/runs/45404480491).

## Verify the current source across the six first-install host combinations — 2026-11-24

- Exact product source `ef0ca96de723bde69c98ba9d0149f7c2532b2fac` passed hosted CI and the six-host installation smoke [45405968473](https://github.com/cyberducttape/StePanel/actions/runs/45405968473). Ubuntu 24.04, AlmaLinux 9, and Rocky Linux 9 with both Apache and Caddy each passed one recovery iteration, database-outage recovery, root-broker interruption, and installed WordPress HTTPS/database proof. Measured RTOs ranged from 3.574 to 8.800 seconds.
- The reviewed [host report](docs/lab-results/2026-11-24-six-host-install-smoke-ef0ca96.md) records all six measurements and boundaries. Disposable hosts lacked project quotas, and this one-pass container evidence does not certify physical-host recovery, quotas, or production capacity.
- The exact-source nonpublishing `v0.9.0` preflight [45406596940](https://github.com/cyberducttape/StePanel/actions/runs/45406596940) passed on `ef0ca96d`. Both architecture archives, exact-source evidence, checksums, and SBOM verified; the packaged Ubuntu 24.04 + Caddy + MariaDB install passed; WordPress HTTPS/database recovery measured 4,368 ms RTO; database-outage and root-broker interruption recovery passed. The disposable host did not enforce project quotas. The candidate remains unpublished. See the [reviewed report](docs/lab-results/2026-11-24-v0.9.0-ubuntu-install-45406596940.md).

## Keep guided site checks from overstating database health — 2026-11-24

- The site lifecycle checklist previously marked its file/database/application
  step as passing when database inventory succeeded, even if the database
  engine probe or WordPress credential check failed. It also treated missing
  diagnostic fields as a pass.
- The step now reports database or application-probe failures as “Needs
  review,” and missing/unknown observations as “Evidence incomplete.” It only
  reports the sampled checks passing when filesystem metadata, database
  inventory, engine connectivity, and the applicable application database
  probe all succeed.
- The seeded guided-workflow Chromium test covers refused database
  connectivity, failed WordPress credentials, and absent/unknown diagnostics.
  JavaScript syntax checks, frontend unit tests (20/20), a fresh embedded-asset
  build, and the focused browser test passed. Exact-source hosted integration
  and UI E2E passed on `da28c813`; see
  [CI integration run 45416270600](https://github.com/cyberducttape/StePanel/actions/runs/45416270600).

## Make the customer first-login action explicit — 2026-11-24

- Eligible customers with no sites now see “Create your first website” as the
  home heading, with a concise explanation of domain verification, HTTPS, and
  the first recovery point. When hosting status cannot load, the hero switches
  to neutral wording and says that status is unconfirmed.
- Added customer browser assertions for the new-account and unavailable-status
  states. `node --check`, frontend unit tests (20/20), an embedded-asset Go
  build, `git diff --check`, and the focused customer Chromium/accessibility
  journey passed. Exact-source hosted integration and UI E2E, documentation,
  and CodeQL passed on `70210e13`; see
  [CI run 45424095220](https://github.com/cyberducttape/StePanel/actions/runs/45424095220).

## Clarify DNS TXT entry during first WordPress setup — 2026-11-24

- The first-site domain proof now shows the TXT record type, relative host
  label, full DNS name, and value. It explains when to use the short host name
  for providers that append the domain and provides a copy action for both
  name formats.
- Added browser assertions for the instructions, values, and clipboard
  contents. `node --check`, frontend unit tests (20/20), embedded panel build,
  documentation reference check, focused customer Chromium E2E, and full
  `make check` all passed. Hosted CI has not yet run for this change.
