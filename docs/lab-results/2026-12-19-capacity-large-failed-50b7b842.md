# Large KVM capacity profile stopped during fixture setup — `50b7b842`

**Date:** 2026-12-19  
**Source:** `50b7b842e794c3f30a99f9164eec9256369e1f38`  
**Run:** [50505167055](https://github.com/cyberducttape/StePanel/actions/runs/50505167055)  
**Result:** Boot and install passed; no capacity measurements were taken

## Observed result

The disposable Rocky Linux 9 KVM guest booted in 54 seconds and completed the
StePanel install and 25 install/recovery checks in 1,388 seconds. The large
profile then created 500 PHP sites and 1,500 alias domains. All 2,000 domains
returned HTTP 200. Before the measured workload began, the least-privilege
database-backed PHP fixture request returned the blank-site `Site ready` page
instead of the expected JSON response. The run stopped after 9,249 seconds in
the capacity phase.

The guest filesystem was mounted with `seclabel`; the database probe file was
created by the profile after site sealing. Site sealing restores SELinux
labels, but the profile did not relabel this additional file. This is a
plausible explanation for PHP-FPM serving the placeholder via its missing-file
fallback. The captured logs do not independently establish an SELinux denial.

## Correction and follow-up

The capacity profile now calls `restorecon -F` for the generated PHP file when
SELinux is mounted and fails with an explicit diagnostic if relabeling fails.
Unit tests cover non-SELinux hosts, successful relabeling, command failure, and
missing `restorecon`. They pass locally and are part of `make
shell-contract-check`.

The exact-source 500-site KVM rerun
[50537628115](https://github.com/cyberducttape/StePanel/actions/runs/50537628115)
is queued on `a6db97b1`. The diagnosis is not verified until that run reaches
and completes the measured workload. This failed run is not capacity evidence.

The [run artifacts](https://github.com/cyberducttape/StePanel/actions/runs/50505167055)
include `capacity.log`, the guest journal, and Caddy diagnostics. The guest
was disposable; no customer data was involved.
