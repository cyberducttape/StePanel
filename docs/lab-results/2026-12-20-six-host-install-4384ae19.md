# Six-host installation and recovery smoke — `4384ae19`

**Date:** 2026-12-20  
**Source:** `4384ae198b5503c2d4a1341c2ba93f994c1f9ef3`  
**Run:** [50583601845](https://github.com/cyberducttape/StePanel/actions/runs/50583601845)  
**Result:** Passed all six OS/web-server combinations

Each disposable systemd host completed installation, one recovery-matrix
iteration, a database-backed WordPress recovery proof, SFTP and FTPS tests,
and the account interruption smoke. The randomized account test made 24
attempts per host; each reported 21–24 confirmed interruptions, and the next
ensure/delete operations completed cleanup. Every host also verified that
missing site inventory and incomplete passwd/group NSS inventories fail
closed without changing the account identity, home, or data.

| Host | Web server | WordPress recovery RTO | Confirmed account-operation interruptions |
|---|---|---:|---:|
| Ubuntu 24.04 | Caddy | 9.338 s | 23 / 24 |
| Ubuntu 24.04 | Apache | 7.153 s | 21 / 24 |
| AlmaLinux 9 | Caddy | 8.729 s | 24 / 24 |
| AlmaLinux 9 | Apache | 7.898 s | 22 / 24 |
| Rocky Linux 9 | Caddy | 5.548 s | 24 / 24 |
| Rocky Linux 9 | Apache | 4.563 s | 23 / 24 |

All six SFTP-only and FTPS upload/download, password-isolation, and revocation
smokes passed. Git deployment was safely refused because project quotas were
unavailable on these disposable hosts. Public DNS and trusted HTTPS remained
pending; the local recovery proof does not establish external connectivity.
Python runtime-change checks passed on Ubuntu 24.04; they were skipped on EL 9
because Python 3.12 and 3.13 were not installed. These are one-time disposable
host passes, not repeated production certification, quota evidence, physical
host validation, or a capacity envelope.
