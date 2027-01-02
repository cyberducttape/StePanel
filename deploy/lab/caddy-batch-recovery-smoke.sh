#!/usr/bin/env bash
# Run TestCaddyBatchRecoversOnRealHost in a disposable systemd container with
# the release Caddy build, the real privileged helper and more than 100 other
# hostnames beside a port-80 catch-all. Nothing on this host is changed.
#
# usage: caddy-batch-recovery-smoke.sh CADDY STEPANEL_ROOT TEST_BINARY
#   CADDY          built by scripts/build-caddy.sh
#   STEPANEL_ROOT  go build ./cmd/stepanel-root
#   TEST_BINARY    go test -c .
# CONTAINER_ENGINE selects docker or podman.
set -Eeuo pipefail

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
(( $# == 3 )) || { echo 'usage: caddy-batch-recovery-smoke.sh CADDY STEPANEL_ROOT TEST_BINARY' >&2; exit 64; }
for binary in "$@"; do [[ -x $binary ]] || { echo "not an executable: $binary" >&2; exit 64; }; done
engine=${CONTAINER_ENGINE:-$(command -v podman || command -v docker)} || { echo 'docker or podman is required' >&2; exit 1; }
base=${STEPANEL_LAB_BASE_IMAGE:-ubuntu:24.04}
name="stepanel-caddy-batch-$$"
image="localhost/stepanel-caddy-batch-lab:${base//[^a-zA-Z0-9]/-}"
work=$(mktemp -d "${TMPDIR:-/tmp}/stepanel-caddy-batch.XXXXXX")
cleanup() {
  "$engine" rm -f "$name" >/dev/null 2>&1 || true
  rm -rf -- "${work:?}"
}
trap cleanup EXIT

"$engine" build -q -t "$image" - >/dev/null <<EOF
FROM docker.io/library/$base
RUN apt-get -o Acquire::Retries=3 update && apt-get -o Acquire::Retries=3 install -y systemd systemd-sysv curl ca-certificates && rm -rf /var/lib/apt/lists/*
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
EOF

systemd_args=(--cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw)
engine_version=$("$engine" --version)
if [[ ${engine_version,,} == *podman* ]]; then systemd_args=(--systemd=always); fi
"$engine" run -d --name "$name" --privileged --network none --tmpfs /run --tmpfs /tmp:exec \
  "${systemd_args[@]}" "$image" /sbin/init >/dev/null
for (( i=0; i<60; i++ )); do
  state=$("$engine" exec "$name" systemctl is-system-running 2>/dev/null || true)
  [[ $state != running && $state != degraded ]] || break
  sleep 0.5
done
[[ $state == running || $state == degraded ]] || { echo "systemd did not start in the lab container (state: ${state:-none})" >&2; exit 1; }

mkdir -p "$work/lab"
cp -- "$1" "$work/lab/caddy"
cp -- "$2" "$work/lab/stepanel-root"
cp -- "$3" "$work/lab/host.test"
cp -- "$repo/deploy/integrations/stepanel-caddy-vhostctl" "$repo/deploy/integrations/stepanel-site-location.sh" \
  "$repo/deploy/lib/route-batch-journal.sh" "$repo/deploy/lib/caddy-legacy-permissions.sh" "$work/lab/"
"$engine" cp "$work/lab" "$name:/root/lab"

"$engine" exec -i "$name" bash -s <<'SETUP'
set -Eeuo pipefail
cd /root/lab
install -o root -g root -m 0755 caddy /usr/bin/caddy
install -o root -g root -m 0755 stepanel-root /usr/local/sbin/stepanel-root
install -o root -g root -m 0755 stepanel-caddy-vhostctl /usr/local/sbin/stepanel-vhostctl
install -d -o root -g root -m 0755 /usr/local/lib/stepanel /etc/caddy/stepanel.d /var/www/sites/demo/public /run/php
install -o root -g root -m 0644 stepanel-site-location.sh /usr/local/lib/stepanel/site-location.sh
install -o root -g root -m 0644 route-batch-journal.sh caddy-legacy-permissions.sh /usr/local/lib/stepanel/
printf 'demo site\n' > /var/www/sites/demo/public/index.html
printf 'STEPANEL_PHP_SOCKET_ROOT="/run/php"\n' > /etc/ste-panel.env
chmod 0600 /etc/ste-panel.env
useradd --system --home-dir /var/lib/caddy --create-home --shell /usr/sbin/nologin caddy

# The helper requires the site's PHP-FPM socket to exist; no PHP is served.
cat > /etc/systemd/system/lab-php.socket <<'EOF'
[Socket]
ListenStream=/run/php/stepanel-demo.sock
Service=lab-php.service
EOF
printf '[Service]\nExecStart=/bin/true\n' > /etc/systemd/system/lab-php.service

# The packaged unit's relevant settings plus the installer's drop-in.
cat > /etc/systemd/system/caddy.service <<'EOF'
[Unit]
After=network.target
[Service]
Type=notify
User=caddy
Group=caddy
Environment=CADDY_ADMIN=unix//run/caddy/stepanel-admin.sock
ExecStartPre=+/usr/local/sbin/stepanel-vhostctl recover-batch
ExecStart=/usr/bin/caddy run --environ --config /etc/caddy/Caddyfile
ExecReload=/usr/bin/caddy reload --config /etc/caddy/Caddyfile
LimitNOFILE=1048576
PrivateTmp=true
ProtectSystem=full
ProtectHome=true
RuntimeDirectory=caddy
RuntimeDirectoryMode=0750
AmbientCapabilities=CAP_NET_ADMIN CAP_NET_BIND_SERVICE
[Install]
WantedBy=multi-user.target
EOF
{
  printf '{\n\tadmin unix//run/caddy/stepanel-admin.sock|0600\n\torder cache before rewrite\n\tcache\n\tskip_install_trust\n\tacme_ca https://127.0.0.1:1/directory\n}\n'
  printf ':80 {\n\trespond "distribution default page"\n}\n'
  for (( i=1; i<=120; i++ )); do printf 'other%s.localhost {\n\trespond "other"\n}\n' "$i"; done
  printf 'import /etc/caddy/stepanel.d/*.caddy\n'
} > /etc/caddy/Caddyfile
systemctl daemon-reload
systemctl start lab-php.socket
systemctl start caddy || { journalctl -u caddy --no-pager -n 40 >&2; exit 1; }
SETUP

if ! "$engine" exec -w /root/lab -e STEPANEL_TEST_CADDY_HOST_HELPER=/usr/local/sbin/stepanel-vhostctl "$name" \
    ./host.test -test.run '^TestCaddyBatch.*OnRealHost$' -test.v -test.timeout 5m | tee "$work/out"; then
  "$engine" exec "$name" journalctl -o cat --no-pager -n 400 | grep -vE '"level":"(info|warn)"|^Reloading' | tail -n 40 >&2 || true
  exit 1
fi
# A skipped test also exits 0; require that it really ran.
for test in TestCaddyBatchRecoversOnRealHost TestCaddyBatchKeepsRoutesAwaitingCertificatesOnRealHost \
  TestCaddyBatchReloadsSystemdOnlyForChangedViewsOnRealHost; do
  grep -q "^--- PASS: $test" "$work/out" || { echo "$test did not run" >&2; exit 1; }
done
