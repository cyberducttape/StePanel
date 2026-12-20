# Rocky 9 enforcing SELinux and quota installed-host run — partial result

**Date:** 2026-12-20  
**Source:** `a6c80eec` (`a6c80eec2876832327de22f93284db50fd65ec`)  
**Host:** disposable Rocky Linux 9 KVM guest on Fedora 45  
**Result:** Targeted recovery checks passed; full quota-enabled install smoke failed

## Environment

The guest booted with SELinux enforcing. Its `/var/www` filesystem reported
`seclabel,quota,usrquota,prjquota`; the test configured quota-enabled storage
for hosting-account homes as well. The cloud image checksum was verified
against Rocky's published checksum before boot.

## Checks that passed

- The Caddy cache-isolation checks passed after a bounded retry was added to
  the initial request following local vhost publication.
- WordPress recovery served the expected database-backed HTTPS response and
  completed in 23,613 ms.
- Root-broker interruption recovery passed.
- Account interruption smoke passed with 21 confirmed SIGKILL interruptions
  and 3 completed runs in 24 attempts. The next ensure and delete operations
  completed successfully.
- Git deployment was interrupted at activation, recovered the previous live
  release, and then a follow-up deployment successfully replaced that release.
  The deployed regular file passed `matchpathcon` while SELinux was enforcing.

## Failure and limits

After those checks, the broader install smoke failed in the customer-site
quota test. Site creation completed, but the quota lookup for
`/home/cismokecust/public_html` returned no current account quota record. The
full quota-enabled installed-host matrix therefore did not pass. This run does
not establish why the `/home` quota record was missing, and it does not count
as complete quota compatibility evidence.

The local run directory was
`/var/tmp/stepanel-selinux-git-a6c80eec` on the test runner. The guest was
disposable and no customer data was involved. Exact-source hosted installation,
CI integration, and quota workflow results remain separate pending evidence.
