# 500-site capacity profile failure on `6c4bcd7`

Workflow run [47072856153](https://github.com/cyberducttape/StePanel/actions/runs/47072856153)
booted and installed successfully on Rocky Linux 9. The install phase passed
all 24 smoke/matrix checks. The capacity phase created 500 sites, added 1,500
aliases (2,000 domains total), and confirmed all domains answered.

The first customer account, `capacct000`, failed creation with HTTP 503 after
the server's 30-second request deadline. The correlated host journal reported
`resource enforcement is pending and account suspension could not be
persisted`. Four of that account's five site resource profiles had been
applied when the request timed out. No workload measurements were collected;
this run is diagnostic and does not certify the 500-site capacity profile.

The cause was the ordinary 30-second API deadline on synchronous account
creation, combined with suspension being attempted through the already-canceled
request context. Account resource setup also repeated the account-wide cgroup
operation for every assigned site. The follow-up changes give account
mutations the bounded service-operation deadline, persist fail-closed
suspension with a short cleanup context after cancellation, and apply the
account envelope once per batch. An exact-source capacity rerun is required.
