# 500-site capacity setup failed on `5aa37c14`

The exact-source 500-site Rocky Linux 9 KVM run [Actions run 46654930098](https://github.com/cyberducttape/StePanel/actions/runs/46654930098)
passed boot and install (24 install/matrix cases), then failed while creating
site `cap-464`, before the measured traffic phase. The runner had four vCPUs
and 10 GiB RAM. At 14:22:54 UTC, the vhost apply returned HTTP 503 because the
active isolated PHP-FPM socket for the newly sealed site was not present. The
panel request log correlated this with request ID
`ut9KrjXcCnHWfLDB-b3J`; site prepare and seal had just completed.

The failure shows that systemd's PHP-FPM reload returned before the newly
configured pool had opened its socket, allowing the site-create job to finish
before the route could be safely applied. This is a product readiness race.
Commit `52910b1e` makes `stepanel-sitectl` wait up to 15 seconds for all
configured per-site PHP-FPM sockets before it reports a seal or pool update as
complete. If a socket never appears, the helper fails and retains the existing
fail-closed route behavior.

This run did not reach the measured workload and does not certify capacity.
Exact-source verification of the readiness fix is running in [Actions run
46667988580](https://github.com/cyberducttape/StePanel/actions/runs/46667988580).
