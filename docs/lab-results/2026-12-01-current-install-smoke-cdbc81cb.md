# Exact-source Ubuntu installation smoke — `cdbc81cb`

**Workflow:** [Installation smoke, run 46614299360](https://github.com/cyberducttape/StePanel/actions/runs/46614299360)  
**Exact source:** `cdbc81cb94af08c119ec90424acf236094b96b2d`  
**Host:** disposable Ubuntu 24.04 systemd container, Caddy, MariaDB  
**Result:** PASS for the exercised smoke; host-policy and quota checks unavailable as listed below.

The install and control-plane database outage recovery passed. The smoke passed
SFTP/file control, tenant isolation, suspension/resume, restore-helper
interruption, FTPS/SSH isolation, site package cgroups, PHP-FPM 8.3, scheduled
task safeguards, cPanel imports, database command safety and locking, backup,
restore, database-restore, termination, vhost deletion replay, account
suspension recovery, deployment refusal without quotas, root-broker interruption,
and app lifecycle checks. The installed WordPress HTTPS/database outage and
recovery proof passed with an RTO of **4,221 ms**. One recovery-matrix iteration
passed, including cPanel import, backup, restore, termination, suspension, and
deployment recovery.

This container had no project quota enforcement, so Git deployment was refused
and the live site remained unchanged. Its systemd lacked `+BPF_FRAMEWORK`, so
listening-limit enforcement was unavailable; nftables was unavailable, so
application port routing was not checked. This is one Ubuntu/Caddy/MariaDB
container smoke, not a six-host cohort, physical-host certification, production
mount test, repeated recovery cohort, or capacity certification.
