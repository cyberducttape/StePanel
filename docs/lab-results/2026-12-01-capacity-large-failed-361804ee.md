# 500-site capacity profile failed on `361804ee`

The exact-source 500-site capacity profile [Actions run 46624969995](https://github.com/cyberducttape/StePanel/actions/runs/46624969995)
completed boot and install phases, including 24 install smoke/matrix passes,
then failed its measured capacity phase. The runner was a four-vCPU Rocky Linux
9 KVM guest with 10 GiB RAM. The workload had 500 sites, 2,000 domains, 100
customer accounts, eight HTTPS page clients, five scheduled backups per five
minutes, and two concurrent 512 MiB backups.

During the ten-minute measurement, 67,018 of 67,019 page requests succeeded.
The single failure was `alias3-cap-313.localhost`: TCP and TLS connected, but
the server did not return the first byte before the 15-second client timeout.
There were no page failures during the concurrent heavy-backup window, no static
file probe failures, no API failures outside the restart window, no tenant
isolation findings, no incomplete heavy backups, and no scheduled-job problems.
The panel and worker returned to readiness 1.6 seconds after their restart.
The sampled runtime data showed no saturated FPM pools or listen queues, though
one FPM pool was unavailable in some samples and the failing site's FPM pool was
not sampled at the time of its timeout. The retained logs do not establish the
cause of that isolated first-byte timeout.

This run is a capacity **failure**, not a successful certification: the
zero-failed-page-request gate was not met. It also does not establish whether
the single timeout is reproducible. Preserve the full run artifacts for
follow-up; do not lower the failure threshold based on this result.
