#!/usr/bin/env bash
# Run the upgrade smoke on a disposable Ubuntu 24.04 QEMU guest.
#
#   deploy/lab/upgrade-vm.sh VM_ROOT PREVIOUS_TREE CANDIDATE_TREE BROKEN_TREE PREVIOUS_VERSION
#
# The systemd container cannot expose the LoadCredential database-credential
# handoff of v0.6.0 and v0.7.0 to their service, so the upgrade of that real
# handoff is tested on a guest kernel and systemd instead (with the helper
# fixture from deploy/lab/upgrade-fixture.sh applied by the caller).
# Runs on a disposable CI runner: it installs QEMU and boots a guest with
# passwordless sudo. Uses KVM when the runner exposes it, otherwise TCG.
#
# The web server defaults to Apache (STEPANEL_WEBSERVER overrides it). On a
# real Ubuntu 24.04 host the PHP packages v0.6.0 and v0.7.0 install pull in
# and start apache2, which holds port 80, so those releases cannot complete a
# fresh Caddy install there; existing hosts of those releases run Apache.
set -Eeuo pipefail

# The two invocations around a whole-guest loss must use the same disposable
# administrator identity. Keep generated values URL/shell-safe when embedding
# them in the SSH command sent to the guest.
# shellcheck source=test-credentials.sh
. "$(dirname -- "${BASH_SOURCE[0]}")/test-credentials.sh"
lab_ensure_admin_test_credentials

vm_root=${1:?VM working directory is required}
previous_tree=${2:?previous release tree is required}
candidate_tree=${3:?candidate release tree is required}
broken_tree=${4:?broken release tree is required}
previous_version=${5:?previous version is required}
[[ $previous_version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "invalid previous version: $previous_version" >&2; exit 1; }
for tree in "$previous_tree" "$candidate_tree" "$broken_tree"; do
  [[ -x $tree/install.sh ]] || { echo "not a release tree: $tree" >&2; exit 1; }
done
mkdir -p "$vm_root"

for attempt in 1 2 3 4; do sudo apt-get -o Acquire::Retries=3 update && break; (( attempt < 4 )) || exit 1; sleep $((attempt * 30)); done
sudo apt-get install -y cloud-image-utils openssh-client qemu-system-x86 qemu-utils
accel=tcg
if [[ -e /dev/kvm ]]; then
  # Hosted runners expose /dev/kvm to root only.
  echo 'KERNEL=="kvm", GROUP="kvm", MODE="0666", OPTIONS+="static_node=kvm"' | sudo tee /etc/udev/rules.d/99-stepanel-kvm.rules >/dev/null
  sudo udevadm control --reload-rules
  sudo udevadm trigger --name-match=kvm
  [[ -w /dev/kvm ]] && accel=kvm
fi
echo "guest acceleration: $accel"

# The same pinned Ubuntu release image as quota-install-smoke.yml; update
# both together (see the comment there).
image_release=release-20261213
image_sha256=ce8aacfc51dca2628edf87901336f21d0443bb9961d8523e727f33d76c2c77e2
image="$vm_root/noble-server-cloudimg-amd64.img"
curl --fail --silent --show-error --location "https://cloud-images.ubuntu.com/releases/noble/$image_release/ubuntu-24.04-server-cloudimg-amd64.img" -o "$image"
printf '%s  %s\n' "$image_sha256" "$image" | sha256sum --check --status ||
  { echo "guest image $image_release does not match its pinned SHA-256" >&2; exit 1; }
echo "guest image: Ubuntu 24.04 $image_release sha256=$image_sha256"
qemu-img resize "$image" 16G

ssh-keygen -q -t ed25519 -N '' -f "$vm_root/id_ed25519"
cat > "$vm_root/user-data" <<EOF
#cloud-config
users:
  - default
  - name: vmtest
    shell: /bin/bash
    sudo: ALL=(ALL) NOPASSWD:ALL
    ssh_authorized_keys:
      - $(<"$vm_root/id_ed25519.pub")
package_update: true
packages:
  - acl
  - curl
runcmd:
  - touch /run/stepanel-upgrade-guest-ready
EOF
cloud-localds "$vm_root/seed.iso" "$vm_root/user-data"

start_guest() {
  # Make the guest's successful filesystem flushes reach the backing image
  # before the harness SIGKILLs QEMU; the default writeback cache can retain
  # acknowledged writes in the host page cache and make this power-loss
  # test nondeterministic.
  qemu-system-x86_64 \
    -machine "accel=$accel" -cpu max -smp 2 -m 4096 \
    -drive "file=$image,if=virtio,format=qcow2,cache=directsync" \
    -drive "file=$vm_root/seed.iso,if=virtio,media=cdrom,readonly=on" \
    -netdev user,id=net0,hostfwd=tcp:127.0.0.1:2222-:22 \
    -device virtio-net-pci,netdev=net0 \
    -display none -serial "file:$vm_root/console.log" -monitor none \
    -daemonize -pidfile "$vm_root/qemu.pid"
}
start_guest

ssh_options=(-i "$vm_root/id_ed25519" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=3 -o LogLevel=ERROR)
ssh_args=("${ssh_options[@]}" -p 2222)
guest() { timeout --foreground --kill-after=5s "$1" ssh "${ssh_args[@]}" vmtest@127.0.0.1 "${@:2}"; }
cleanup() {
  local status=$?
  if (( status != 0 )); then
    tail -n 80 "$vm_root/console.log" >&2 2>/dev/null || true
    guest 30s 'sudo systemctl status stepanel.service stepanel-worker.service stepanel-root-broker.service caddy.service apache2.service "php*-fpm.service" php-fpm.service --no-pager; sudo journalctl -u stepanel.service -u stepanel-worker.service -u stepanel-root-broker.service -u caddy.service -u apache2.service -u "php*-fpm.service" -u php-fpm.service --no-pager -n 300; sudo apachectl -S 2>&1 || true; sudo find /etc/apache2/sites-enabled /etc/apache2/sites-available /etc/apache2/conf-enabled /etc/apache2/stepanel-sites /etc/apache2/stepanel-proxy /etc/httpd/conf.d -maxdepth 2 -type f -print -exec sed -n "1,240p" {} \; 2>/dev/null; sudo tail -n 120 /var/log/apache2/error.log /var/log/apache2/access.log /var/log/apache2/stepanel-*-error.log /var/log/apache2/stepanel-*-access.log /var/log/httpd/error_log /var/log/httpd/access_log /var/log/httpd/stepanel-*-error.log /var/log/httpd/stepanel-*-access.log 2>/dev/null || true; curl --noproxy "*" -sS -v --resolve upgrade.example.localhost:80:127.0.0.1 http://upgrade.example.localhost/ 2>&1 || true; sudo journalctl -k --no-pager -n 150 | grep -Ei "apparmor|denied|namespace|mount" || true; sudo ss -ltnp' >&2 || true
  fi
  if [[ -s $vm_root/qemu.pid ]]; then kill "$(<"$vm_root/qemu.pid")" 2>/dev/null || true; fi
}
trap cleanup EXIT

# Poll without `cloud-init status --wait`, which can hold the connection for
# its whole timeout on every attempt.
ready=0
for _ in $(seq 1 240); do
  status=$(guest 20s 'sudo cloud-init status --format json' 2>/dev/null || true)
  if grep -Eq '"(status|extended_status)"[[:space:]]*:[[:space:]]*"(error|degraded)"' <<<"$status"; then
    echo 'guest cloud-init failed' >&2
    guest 20s 'sudo cloud-init status --long; sudo tail -n 120 /var/log/cloud-init-output.log' >&2 || true
    exit 1
  fi
  if grep -Eq '"status"[[:space:]]*:[[:space:]]*"done"' <<<"$status" && guest 20s 'test -e /run/stepanel-upgrade-guest-ready'; then
    ready=1
    break
  fi
  sleep 5
done
(( ready )) || { echo 'guest did not finish cloud-init' >&2; exit 1; }

# Ubuntu's randomized apt-daily timers can start a repository refresh after
# cloud-init has finished. The historical v0.6/v0.7 installers do not retry
# package-manager locks, so a timer firing during the rollback half of this
# test can make an otherwise successful rollback fail before it changes
# anything. Keep the disposable guest's package manager quiescent for the
# entire scenario; cloud-init's requested package update above has completed.
guest 30s 'sudo systemctl disable --now apt-daily.timer apt-daily-upgrade.timer'
apt_idle=0
for _ in $(seq 1 120); do
  if guest 20s '! sudo systemctl is-active --quiet apt-daily.service && ! sudo systemctl is-active --quiet apt-daily-upgrade.service && ! pgrep -x apt-get >/dev/null && ! pgrep -x dpkg >/dev/null'; then
    apt_idle=1
    break
  fi
  sleep 5
done
if (( ! apt_idle )); then
  echo 'guest package manager did not become idle after cloud-init; refusing to begin historical upgrade testing' >&2
  guest 20s 'pgrep -a -x apt-get || true; pgrep -a -x dpkg || true; pgrep -af "^/usr/bin/python3 /usr/bin/unattended-upgrade($| )" || true; sudo systemctl --no-pager status apt-daily.service apt-daily-upgrade.service || true' >&2 || true
  exit 1
fi

tar -czf "$vm_root/trees.tar.gz" \
  --transform "s|^${previous_tree#/}|previous|;s|^${candidate_tree#/}|candidate|;s|^${broken_tree#/}|broken|" \
  "$previous_tree" "$candidate_tree" "$broken_tree"
timeout --foreground --kill-after=5s 120s scp "${ssh_options[@]}" -P 2222 "$vm_root/trees.tar.gz" vmtest@127.0.0.1:/tmp/trees.tar.gz
guest 120s 'sudo install -d -m 0755 /work && sudo tar -xzf /tmp/trees.tar.gz -C /work && ls /work'

web_server=${STEPANEL_WEBSERVER:-apache}
[[ $web_server =~ ^(apache|caddy|openlitespeed)$ ]] || { echo "invalid web server: $web_server" >&2; exit 1; }
smoke_env="STEPANEL_PREVIOUS_VERSION=$previous_version STEPANEL_WEBSERVER=$web_server STEPANEL_UPGRADE_ROLLBACK=1 STEPANEL_ADMIN_PASSWORD=$STEPANEL_ADMIN_PASSWORD STEPANEL_ADMIN_TOTP_SECRET=$STEPANEL_ADMIN_TOTP_SECRET"
smoke="bash /work/candidate/deploy/lab/upgrade-smoke.sh /work/previous /work/candidate /work/broken"
guest_loss_at=${STEPANEL_UPGRADE_GUEST_LOSS_AT:-}
if [[ -z $guest_loss_at ]]; then
  guest 80m "sudo env $smoke_env $smoke"
  exit 0
fi
[[ $guest_loss_at =~ ^[a-z_]+$ ]] || { echo "invalid installer phase: $guest_loss_at" >&2; exit 1; }
# Whole-guest loss in the middle of the candidate upgrade: the smoke returns
# once the detached installer reaches the phase, the guest is SIGKILLed with
# no shutdown, and the same disk boots again.
guest 60m "sudo env $smoke_env STEPANEL_UPGRADE_GUEST_LOSS_AT=$guest_loss_at $smoke"
guest 20s 'test -e /run/stepanel-upgrade-guest-loss-ready' || { echo 'the guest-loss boundary was not reached' >&2; exit 1; }
kill -KILL "$(<"$vm_root/qemu.pid")"
for _ in $(seq 1 50); do kill -0 "$(<"$vm_root/qemu.pid")" 2>/dev/null || break; sleep 0.2; done
echo "guest killed during the candidate installer phase $guest_loss_at; booting it again"
start_guest
booted=0
for _ in $(seq 1 120); do
  # A whole-guest interruption can leave StePanel's service units degraded
  # until the installer resumes and finishes its filesystem migration. The
  # recovery smoke must run in that state, so require systemd and SSH to be up
  # while accepting both running and degraded boot states.
  if guest 20s 'state=$(sudo systemctl is-system-running --wait 2>/dev/null || true); { [ "$state" = running ] || [ "$state" = degraded ]; } && test ! -e /run/stepanel-upgrade-guest-loss-ready'; then booted=1; break; fi
  sleep 5
done
(( booted )) || { echo 'guest did not boot again after the loss' >&2; exit 1; }
guest 80m "sudo env $smoke_env STEPANEL_UPGRADE_RESUME=1 $smoke"
