# Installed identity repair smoke on `840051a2`

The push-triggered Ubuntu 24.04 + Caddy + MariaDB installed-host smoke
[Actions run 46648974641](https://github.com/cyberducttape/StePanel/actions/runs/46648974641)
passed on `840051a204863887691c5c42e56c832a6e85c137`. The smoke completed its
one-iteration installed recovery matrix and database-backed WordPress HTTPS
recovery proof (RTO 7.674 s). Its final identity-repair collision and
interruption smoke also passed. That final step runs on push events and fails
the job on any nonzero exit; the workflow completed successfully.

This run verifies the fixture's explicit UID allocation against the retained
recovery artifacts left by the preceding matrix. The fixture now chooses an
unused numeric UID after checking both account databases and managed-site file
ownership, so it does not accidentally make retained files appear to belong to
the legacy account. The product's fail-closed ownership check remains intact.

This is one disposable Ubuntu installed-host pass. It is code-equivalent to
`5aa37c14` (the later change only updates Markdown documentation). Other
supported OS/web-server combinations, repeat runs, and broader interruption
points remain open.
