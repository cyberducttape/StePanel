# Apache route reload descriptor exhaustion

## Finding

The 500-site Apache capacity run on source `18513581` failed while provisioning
`cap-heavy-1.localhost`. Apache had acknowledged a graceful configuration load,
then stopped serving while systemd reported the service as `activating` with
`MainPID=0`. The lifecycle helper rejected the route mutation, restored the
prior configuration, and recovered Apache. The route was not reported as
successful until the recovered service answered the route probe.

The captured Apache error log gives a confirmed cause:

```text
(24)Too many open files: AH03103: apr_pollset_create with Thread Safety failed.
AH00050: Child ... returned a Fatal error... Apache is exiting!
```

Three event-MPM children hit `EMFILE` at 12:28:07 UTC. The Apache master then
exited with status 0, so systemd's `Restart=on-success` recovery policy started
a new process. The host had 8.7 GiB of available memory and 16 GiB of available
disk at the time; those snapshots do not point to memory or disk exhaustion.
The captured service status did not include the old process's `RLIMIT_NOFILE`,
so the exact old soft/hard values remain unobserved. The unit had no StePanel
`LimitNOFILE` drop-in. This is sufficient evidence of descriptor exhaustion,
but not enough to assign the descriptor growth to one specific Apache subsystem.

## Change

StePanel's Apache unit drop-in now sets `LimitNOFILE=65536`, alongside the
existing clean-exit restart policy. During installation, StePanel verifies
that systemd loaded both `LimitNOFILE` and `Restart=on-success`. If a previous
attempt published the drop-in but failed during `daemon-reload`, a retry
detects the stale loaded policy and completes the reload. StePanel then raises
the active Apache master and its current direct workers in place, after
verifying their executable identities. This avoids a service restart solely
to apply the limit. Workers forked later inherit the raised master limit. The
installer fails with a specific diagnostic if it cannot inspect or safely
raise the live processes.

The installed-host Apache smoke checks both the loaded unit policy and the
active master process's soft and hard limits. This fixes the descriptor
capacity mismatch; it does not establish the root cause of why the 2,000-route
reload drove children over the old descriptor ceiling. The 500-site Apache
profile must be repeated against this exact change before the capacity finding
can be considered resolved.

## Validation

The Apache preflight and lifecycle regression tests and the full shell
contract suite pass locally on the combined PR #206 and #207 source. Pinned Go
tests, formatting, vet, and race tests passed before the latest shell-only
retry change; no Go files changed afterward. Hosted CI, ShellCheck, installed
host matrix, N-1 upgrade, quota checks, and 500-site Apache/Caddy runs remain
pending on the exact current PR source.
