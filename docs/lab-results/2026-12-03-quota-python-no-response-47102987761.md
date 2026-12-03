# Quota-enabled Ubuntu ext4 smoke: Python app no response

Quota-enabled Ubuntu 24.04/ext4 install smoke
[47102987761](https://github.com/cyberducttape/StePanel/actions/runs/47102987761)
failed on source `51e28348`. Quota setup completed, and the installed smoke
confirmed the project quota rejected a write with `Disk quota exceeded`.
The run then failed in `app-lifecycle-smoke.sh` while checking its managed
Python application; later installed-host and recovery checks did not run.

The Python service was active, Gunicorn reported listening on
`127.0.0.1:38126`, and the owner-routing table contained an accept rule for
that unit's cgroup followed by the protected-port reject rule. The
`ports-check` command returned successfully, but the local HTTP probe returned
status `000` with an empty body and the service journal contained no request
for that port. The uploaded journal and process snapshot contain no reported
out-of-memory kill. These observations narrow the failure to the connection
or request path but do not establish its cause.

The smoke now records curl's connection error, unit/cgroup state, cgroup
memory events, process wait state, and nftables rule handles on the next
failure. Exact-source quota-enabled rerun evidence is required. This run does
not close the quota gate.
