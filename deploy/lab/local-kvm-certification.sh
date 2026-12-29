#!/usr/bin/env bash
set -Eeuo pipefail

# Keep one random test identity across install and later capacity phases. A
# resumed guest must receive the same credentials explicitly; do not fall
# back to a repository-known password or TOTP seed.
# shellcheck source=test-credentials.sh
. "$(dirname -- "${BASH_SOURCE[0]}")/test-credentials.sh"
if [[ ${RESUME:-0} == 1 && ( -z ${STEPANEL_ADMIN_PASSWORD:-} || -z ${STEPANEL_ADMIN_TOTP_SECRET:-} ) ]]; then
  echo 'RESUME=1 requires STEPANEL_ADMIN_PASSWORD and STEPANEL_ADMIN_TOTP_SECRET from the original disposable run' >&2
  exit 64
fi
lab_ensure_admin_test_credentials

# Runs StePanel's install, recovery, and failure drills inside a disposable
# Rocky Linux 9 KVM guest on a developer workstation, and records a
# per-phase result table. It mirrors .github/workflows/quota-install-smoke.yml
# but uses hardware virtualization and a RHEL-family guest.
#
# Usage: deploy/lab/local-kvm-certification.sh IMAGE.qcow2 [RUN_DIR]
#
# IMAGE is a Rocky Linux 9 GenericCloud qcow2. Its SHA-256 is recorded in
# the results; verify it against the Rocky CHECKSUM file before use. RUN_DIR
# (default /var/tmp/stepanel-kvm-cert) must be on a disk-backed filesystem:
# the guest disks are several GiB.
#
# Environment: VM_MEMORY_MB (4096), VM_HOST_RESERVE_MB (2048), VM_CPUS (4), SSH_PORT (2232),
# RECOVERY_MATRIX_REPEATS (1; use 20–50 for the release soak),
# PHASES (space-separated subset of: boot install runner abrupt-loss
# abrupt-loss-under-load abrupt-loss-operations enospc db-enospc operator-alerts tenant-egress capacity), KEEP_VM=1 to leave the guest running,
# CERT_INSTALL_RECOVERY_MATRIX (1; 0 installs and runs the smokes without the
# hours-long lease-recovery matrix, for phases that need only an installed host),
# CAPACITY_PROFILE (small, node, or large), CAPACITY_DURATION (600 seconds), and
# CAPACITY_SITES for the capacity phase (deploy/lab/capacity-profile.py),
# RESUME=1 to run PHASES against the guest a previous KEEP_VM=1 run left in
# RUN_DIR (no rebuild or reboot; results are appended; pass the same
# STEPANEL_ADMIN_PASSWORD and STEPANEL_ADMIN_TOTP_SECRET),
# ABRUPT_LOSS_SCENARIOS (file-restore database-restore git-deploy app-deploy app-stop app-start
# app-restart app-rollback retention control-plane backup-interrupted) for abrupt-loss-operations,
# DRILL_APP_POINT (runtime-applied, manifest-written, proxy-applied or committed) for app-rollback, and VM_DISK_CACHE (writeback) for
# the guest disks. With writeback, writes the virtual disk acknowledged survive
# a guest kill in the host page cache; none or directsync drops that cushion.
#
# Every phase runs only inside the guest. Nothing is installed on the host.

image=${1:?usage: local-kvm-certification.sh IMAGE.qcow2 [RUN_DIR]}
run_dir=${2:-/var/tmp/stepanel-kvm-cert}
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
memory=${VM_MEMORY_MB:-4096}
cpus=${VM_CPUS:-4}
port=${SSH_PORT:-2232}
host_reserve=${VM_HOST_RESERVE_MB:-2048}
phases=${PHASES:-boot install runner abrupt-loss abrupt-loss-under-load abrupt-loss-operations enospc db-enospc operator-alerts}

# Reject an undersized capacity window before QEMU boots or the install matrix
# runs. The profile always includes a PHP-FPM idle-boundary probe, so the
# measurement must reach one full timeout plus its configured safety margin.
validate_capacity_duration_preflight() {
  local duration=${CAPACITY_DURATION:-600}
  local idle_timeout=${CAPACITY_FPM_IDLE_TIMEOUT_S:-60}
  local idle_margin=${CAPACITY_FPM_IDLE_MARGIN_S:-2}
  local minimum
  [[ $duration =~ ^[0-9]{2,5}$ ]] || {
    echo 'CAPACITY_DURATION must be an integer from 10 through 99999 seconds' >&2
    return 64
  }
  [[ $idle_timeout =~ ^[1-9][0-9]{0,3}$ && $idle_margin =~ ^[1-9][0-9]{0,3}$ ]] || {
    echo 'capacity PHP-FPM idle timeout and margin must be positive integer seconds' >&2
    return 64
  }
  minimum=$((10#$idle_timeout + 10#$idle_margin))
  if (( 10#$duration < minimum )); then
    echo "CAPACITY_DURATION must be at least ${minimum}s to include one PHP-FPM idle-boundary probe (got ${duration}s)" >&2
    return 64
  fi
}
if [[ " $phases " == *" capacity "* ]]; then
  validate_capacity_duration_preflight || exit $?
fi

disk_cache=${VM_DISK_CACHE:-writeback}
case $disk_cache in writeback|none|directsync|writethrough) ;; *) echo 'VM_DISK_CACHE must be writeback, none, directsync, or writethrough' >&2; exit 1 ;; esac
matrix_repeats=${RECOVERY_MATRIX_REPEATS:-1}
drill_suffix=${DRILL_RUN_SUFFIX:-$(date -u +%y%m%d%H%M)}
[[ $drill_suffix =~ ^[a-zA-Z0-9_-]{1,16}$ ]] || { echo 'DRILL_RUN_SUFFIX must contain 1–16 letters, digits, underscores, or hyphens' >&2; exit 1; }
drill_app_point=${DRILL_APP_POINT:-runtime-applied}
case $drill_app_point in runtime-applied|manifest-written|proxy-applied|committed) ;; *) echo 'DRILL_APP_POINT must be runtime-applied, manifest-written, proxy-applied or committed' >&2; exit 1 ;; esac

if [[ ! $matrix_repeats =~ ^[1-9][0-9]*$ ]] || (( matrix_repeats > 50 )); then
  echo 'RECOVERY_MATRIX_REPEATS must be an integer from 1 through 50' >&2
  exit 1
fi
if [[ " $phases " == *" install "* ]] && (( memory < 4096 )); then
  echo 'the install phase requires at least 4096 MiB guest memory for the enforced Git-clone admission headroom' >&2
  exit 1
fi
# The full installed-host matrix performs many independent worker kills. Each
# one waits for its durable lease to expire before recovery can be verified, so
# budget five hours per matrix iteration plus one hour for installation and
# setup rather than timing out a healthy long-running certification job.
install_timeout_minutes=$((60 + matrix_repeats * 300))

[[ -f $image ]] || { echo "guest image $image not found" >&2; exit 1; }
[[ -r /dev/kvm && -w /dev/kvm ]] || { echo '/dev/kvm is not usable by this user' >&2; exit 1; }
for tool in qemu-system-x86_64 qemu-img genisoimage ssh scp ssh-keygen go; do
  command -v "$tool" >/dev/null || { echo "$tool is required" >&2; exit 1; }
done
if [[ ${RESUME:-0} != 1 ]]; then
  [[ $memory =~ ^[1-9][0-9]*$ && $host_reserve =~ ^[0-9]+$ ]] || {
    echo 'VM_MEMORY_MB and VM_HOST_RESERVE_MB must be nonnegative integer MiB values; VM_MEMORY_MB must be positive' >&2
    exit 1
  }
  if [[ " $phases " == *" install "* ]] && (( host_reserve < 2048 )); then
    echo 'the install phase requires at least 2048 MiB of host reserve; lower reserves have previously allowed the host OOM killer to terminate QEMU' >&2
    exit 1
  fi
  available_memory_mb=$(awk '/^MemAvailable:/ { print int($2 / 1024) }' /proc/meminfo)
  required_memory_mb=$((memory + host_reserve))
  if (( available_memory_mb < required_memory_mb )); then
    echo "insufficient host memory for KVM guest: ${available_memory_mb} MiB available, ${required_memory_mb} MiB required (${memory} MiB guest + ${host_reserve} MiB host reserve)" >&2
    exit 1
  fi
fi
[[ $(findmnt -no FSTYPE --target "$(dirname "$run_dir")") != tmpfs ]] || { echo "$run_dir must not be on tmpfs" >&2; exit 1; }
results="$run_dir/results.tsv"
if [[ ${RESUME:-0} == 1 ]]; then
  [[ -s $run_dir/qemu.pid ]] && kill -0 "$(<"$run_dir/qemu.pid")" 2>/dev/null || { echo "RESUME=1 needs the running guest from a KEEP_VM=1 run in $run_dir" >&2; exit 1; }
else
  if [[ -e $run_dir ]]; then echo "refusing to reuse $run_dir; remove it first" >&2; exit 1; fi
  mkdir -p "$run_dir"
  printf 'phase\tresult\tseconds\tdetail\n' > "$results"
fi

record() { printf '%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$4" >> "$results"; printf '== %s: %s (%ss) %s\n' "$1" "$2" "$3" "$4"; }

ssh_args=(-i "$run_dir/id_ed25519" -p "$port" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=3 -o LogLevel=ERROR)
guest() { ssh "${ssh_args[@]}" vmtest@127.0.0.1 "$@"; }

start_guest() {
  local attempt output
  for ((attempt = 1; attempt <= 30; attempt++)); do
    if output=$(qemu-system-x86_64 \
      -machine accel=kvm -cpu host -smp "$cpus" -m "$memory" \
      -drive "file=$run_dir/root.qcow2,if=virtio,format=qcow2,cache=$disk_cache" \
      -drive "file=$run_dir/www.ext4,if=virtio,format=raw,cache=$disk_cache" \
      -drive "file=$run_dir/enospc.ext4,if=virtio,format=raw,cache=$disk_cache" \
      -drive "file=$run_dir/home.ext4,if=virtio,format=raw,cache=$disk_cache" \
      -drive "file=$run_dir/seed.iso,if=virtio,media=cdrom,readonly=on" \
      -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:$port-:22" \
      -device virtio-net-pci,netdev=net0 \
      -display none -serial "file:$run_dir/console.log" -monitor none \
      -daemonize -pidfile "$run_dir/qemu.pid" 2>&1); then
      return 0
    fi
    if [[ $output != *'Failed to get "write" lock'* ]]; then
      printf '%s\n' "$output" >&2
      return 1
    fi
    sleep 1
  done
  printf 'QEMU disk write lock did not clear after 30 retries:\n%s\n' "$output" >&2
  return 1
}

qemu_guest_running() {
  [[ -s $run_dir/qemu.pid ]] || return 1
  local pid command_line
  pid=$(<"$run_dir/qemu.pid")
  [[ $pid =~ ^[1-9][0-9]*$ && -r /proc/$pid/cmdline ]] || return 1
  command_line=$(tr '\0' ' ' < "/proc/$pid/cmdline") || return 1
  [[ $command_line == *qemu-system-x86_64* && $command_line == *"-pidfile $run_dir/qemu.pid"* ]]
}

kill_guest() {
  [[ -s $run_dir/qemu.pid ]] || return 0
  local pid; pid=$(<"$run_dir/qemu.pid")
  if ! qemu_guest_running; then
    rm -f "$run_dir/qemu.pid"
    return 0
  fi
  kill -KILL "$pid" 2>/dev/null || true
  for _ in $(seq 1 30); do qemu_guest_running || break; sleep 1; done
  ! qemu_guest_running || { echo 'QEMU did not stop' >&2; return 1; }
  rm -f "$run_dir/qemu.pid"
}

cleanup() {
  if [[ ${KEEP_VM:-0} != 1 ]]; then kill_guest || true; fi
}
trap cleanup EXIT

wait_ready() {
  local deadline=$((SECONDS + $1))
  while (( SECONDS < deadline )); do
    if timeout --foreground 20s ssh "${ssh_args[@]}" vmtest@127.0.0.1 \
      'sudo systemctl is-active --quiet stepanel.service stepanel-worker.service stepanel-root-broker.service && curl --fail --silent http://127.0.0.1:8090/readyz >/dev/null' 2>/dev/null; then
      return 0
    fi
    sleep 2
  done
  return 1
}

wait_ssh() {
  local deadline=$((SECONDS + $1))
  while (( SECONDS < deadline )); do
    if timeout --foreground 20s ssh "${ssh_args[@]}" vmtest@127.0.0.1 'true' 2>/dev/null; then
      return 0
    fi
    sleep 2
  done
  return 1
}

has_phase() { [[ " $phases " == *" $1 "* ]]; }

# guest_job NAME MINUTES COMMAND runs COMMAND as root inside the guest,
# detached from the SSH session (a dropped connection must not stall or kill
# a multi-hour drill), then polls for its exit status and copies its log to
# $run_dir/NAME.log. It returns the command's exit status.
guest_job() {
  local name=$1 minutes=$2 command=$3 deadline status
  # Clear a previous run's status first, or the poll below would read it.
  printf '%s\n' "$command" | guest "sudo install -d -m 0700 /var/log/stepanel-cert && sudo rm -f /var/log/stepanel-cert/$name.status /var/log/stepanel-cert/$name.log && sudo tee /var/log/stepanel-cert/$name.cmd >/dev/null"
  guest "sudo setsid nohup bash -c 'bash /var/log/stepanel-cert/$name.cmd > /var/log/stepanel-cert/$name.log 2>&1; echo \$? > /var/log/stepanel-cert/$name.status' < /dev/null > /dev/null 2>&1 &"
  deadline=$((SECONDS + minutes * 60))
  status=''
  while (( SECONDS < deadline )); do
    if ! qemu_guest_running; then
      echo "QEMU guest exited during job $name; inspect $run_dir/console.log" | tee "$run_dir/$name.log" >&2
      return 125
    fi
    status=$(timeout --foreground 20s ssh "${ssh_args[@]}" vmtest@127.0.0.1 "sudo cat /var/log/stepanel-cert/$name.status 2>/dev/null" 2>/dev/null || true)
    [[ -n $status ]] && break
    sleep 30
  done
  timeout --foreground 60s ssh "${ssh_args[@]}" vmtest@127.0.0.1 "sudo cat /var/log/stepanel-cert/$name.log" > "$run_dir/$name.log" 2>/dev/null || true
  [[ -n $status ]] || { echo "guest job $name exceeded ${minutes} minutes" >> "$run_dir/$name.log"; return 124; }
  return "$status"
}

if [[ ${RESUME:-0} != 1 ]]; then
{
  printf 'image: %s\nimage_sha256: %s\n' "$image" "$(sha256sum "$image" | cut -d' ' -f1)"
  printf 'commit: %s\n' "$(git -C "$repo" rev-parse HEAD)"
  printf 'dirty: %s\n' "$(git -C "$repo" status --porcelain | wc -l)"
  printf 'host_qemu: %s\nhost_kernel: %s\nguest_memory_mb: %s\nguest_cpus: %s\nrecovery_matrix_repeats: %s\ninstall_timeout_minutes: %s\n' "$(qemu-system-x86_64 --version | head -1)" "$(uname -r)" "$memory" "$cpus" "$matrix_repeats" "$install_timeout_minutes"
  printf 'guest_disk_cache: %s\n' "$disk_cache"
  printf 'started_utc: %s\n' "$(date -u +%FT%TZ)"
} > "$run_dir/environment.txt"

# --- Build the release-shaped tree on the host -----------------------------
(cd "$repo" && go build -trimpath -ldflags='-s -w' -o "$run_dir/stepanel" ./cmd/stepanel \
  && go build -trimpath -ldflags='-s -w' -o "$run_dir/stepanel-root" ./cmd/stepanel-root \
  && go build -trimpath -ldflags='-s -w' -o "$run_dir/stepanelctl" ./cmd/stepanelctl \
  && go test -c -trimpath -o "$run_dir/stepanel-enospc.test" .)
STEPANEL_CADDY_BUILD_DIR="$run_dir/caddy-build" bash "$repo/scripts/build-caddy.sh"
install -m 0755 "$run_dir/caddy-build/caddy_linux_amd64" "$run_dir/caddy"
"$run_dir/caddy" list-modules | grep -Fxq http.handlers.cache
bash "$repo/scripts/package-kvm-source.sh" "$repo" "$run_dir/source.tar.gz" \
  "$run_dir/stepanel" "$run_dir/stepanel-root" "$run_dir/stepanelctl" \
  "$run_dir/stepanel-enospc.test" "$run_dir/caddy"

# --- Boot ------------------------------------------------------------------
qemu-img create -q -f qcow2 -F qcow2 -b "$(realpath "$image")" "$run_dir/root.qcow2" 20G
# The install phase must admit the 15 GiB aggregate clone quota (3x the
# 5 GiB final-tree limit) while retaining the installer's 5 GiB free-space floor.
qemu-img create -q -f raw "$run_dir/www.ext4" 24G
qemu-img create -q -f raw "$run_dir/enospc.ext4" 96M
# Hosting-account homes (ADR-0007) need user quotas too.
# SiteManager's bounded Git release clone needs 15 GiB of aggregate staging
# headroom on the document-root filesystem before admitting the operation.
qemu-img create -q -f raw "$run_dir/home.ext4" 24G
ssh-keygen -q -t ed25519 -N '' -f "$run_dir/id_ed25519"
cat > "$run_dir/user-data" <<EOF
#cloud-config
users:
  - default
  - name: vmtest
    shell: /bin/bash
    sudo: ALL=(ALL) NOPASSWD:ALL
    ssh_authorized_keys:
      - $(<"$run_dir/id_ed25519.pub")
packages:
  - e2fsprogs
  - quota
  - podman
  - fuse-overlayfs
  - slirp4netns
  - shadow-utils
  - sysstat
  - tar
runcmd:
  - |
    set -eux
    mkfs.ext4 -F -O project,quota -E quotatype=usrquota:prjquota /dev/vdb
    install -d -m 0755 /var/www
    printf '%s\n' '/dev/vdb /var/www ext4 usrquota,prjquota 0 2' >> /etc/fstab
    # The ext4 quota feature keeps quota files in hidden inodes and turns
    # enforcement on at mount, so only verify the state here.
    mount /var/www
    quotaon -p -u /var/www | grep -E '^user quota on /var/www \(.*\) is on'
    quotaon -p -P /var/www | grep -E '^project quota on /var/www \(.*\) is on'
    mkfs.ext4 -F /dev/vdc
    install -d -m 0700 /mnt/stepanel-enospc
    printf '%s\n' '/dev/vdc /mnt/stepanel-enospc ext4 defaults 0 2' >> /etc/fstab
    mount /mnt/stepanel-enospc
    # Move existing homes onto a quota-enabled filesystem mounted at /home.
    mkfs.ext4 -F -O project,quota -E quotatype=usrquota:prjquota /dev/vdd
    install -d -m 0700 /mnt/stepanel-home
    mount /dev/vdd /mnt/stepanel-home
    cp -a /home/. /mnt/stepanel-home/
    umount /mnt/stepanel-home
    printf '%s\n' '/dev/vdd /home ext4 usrquota,prjquota 0 2' >> /etc/fstab
    mount /home
    # The usrquota,prjquota mount options activate the ext4 quota types. Verify
    # the mounted state; calling quotaon again can fail with EEXIST on Rocky 9.
    quotaon -p -u /home | grep -E '^user quota on /home \(.*\) is on'
    quotaon -p -P /home | grep -E '^project quota on /home \(.*\) is on'
    touch /var/lib/stepanel-cert-ready
EOF
printf 'instance-id: stepanel-cert\nlocal-hostname: stepanel-cert\n' > "$run_dir/meta-data"
genisoimage -quiet -output "$run_dir/seed.iso" -volid cidata -joliet -rock "$run_dir/user-data" "$run_dir/meta-data"

start=$SECONDS
start_guest
booted=0
for _ in $(seq 1 120); do
  if timeout --foreground 20s ssh "${ssh_args[@]}" vmtest@127.0.0.1 'sudo cloud-init status --wait >/dev/null; test -e /var/lib/stepanel-cert-ready' 2>/dev/null; then booted=1; break; fi
  sleep 5
done
if (( ! booted )); then
  record boot FAIL $((SECONDS - start)) 'cloud-init did not finish; see console.log'
  exit 1
fi
record boot PASS $((SECONDS - start)) "$(guest 'uname -r; findmnt -no OPTIONS /var/www' | tr '\n' ' ')"
scp -q -P "$port" -i "$run_dir/id_ed25519" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "$run_dir/source.tar.gz" vmtest@127.0.0.1:/tmp/source.tar.gz
guest 'sudo mkdir -p /work && sudo tar -xzf /tmp/source.tar.gz -C /work'
fi

# --- Install, smoke workflows, and the full recovery matrix ------------------
if has_phase install; then
  start=$SECONDS
  capacity_webserver=${CAPACITY_WEBSERVER:-caddy}
  [[ $capacity_webserver == caddy || $capacity_webserver == apache ]] || { echo 'CAPACITY_WEBSERVER must be caddy or apache' >&2; exit 64; }
  # The timeout above includes installation/setup and the lease-recovery matrix.
  matrix=${CERT_INSTALL_RECOVERY_MATRIX:-1}
  [[ $matrix == 0 || $matrix == 1 ]] || { echo 'CERT_INSTALL_RECOVERY_MATRIX must be 0 or 1' >&2; exit 64; }
  if guest_job install "$install_timeout_minutes" "env RECOVERY_MATRIX_REPEATS=$matrix_repeats STEPANEL_ADMIN_PASSWORD=$STEPANEL_ADMIN_PASSWORD STEPANEL_ADMIN_TOTP_SECRET=$STEPANEL_ADMIN_TOTP_SECRET STEPANEL_UNSAFE_LAB=1 STEPANEL_QUOTA_SMOKE=1 STEPANEL_DB_ENGINE=mariadb STEPANEL_WEBSERVER=$capacity_webserver STEPANEL_RUN_RECOVERY_MATRIX=$matrix STEPANEL_RUN_RECOVERY_MATRIX_FULL=$matrix bash /work/deploy/lab/install-smoke.sh"; then
    record install PASS $((SECONDS - start)) "$(grep -c 'smoke passed\|matrix passed' "$run_dir/install.log") smoke/matrix passes"
  else
    if [[ $capacity_webserver == caddy ]]; then
      guest 'sudo systemctl status caddy --no-pager || true; sudo systemctl cat caddy || true; sudo ls -ldZ /var/lib/caddy /etc/caddy /usr/bin/caddy 2>&1 || true; sudo journalctl -u caddy -b --no-pager -n 160 || true' > "$run_dir/install-caddy-diagnostics.log" 2>&1 || true
    else
      guest 'sudo systemctl status httpd --no-pager || true; sudo systemctl cat httpd || true; sudo journalctl -u httpd -b --no-pager -n 160 || true' > "$run_dir/install-apache-diagnostics.log" 2>&1 || true
    fi
    guest 'sudo getenforce 2>&1 || true; sudo ausearch -m AVC -ts recent 2>&1 || true' > "$run_dir/install-selinux-diagnostics.log" 2>&1 || true
    record install FAIL $((SECONDS - start)) "$(grep -E 'smoke failed|exited with status|unbound|error' "$run_dir/install.log" | tail -1)"
    exit 1
  fi
fi

if has_phase runner; then
  start=$SECONDS
  if guest_job runner 30 'env STEPANEL_UNSAFE_LAB=1 RUNNER_TEST_IMAGE=ghcr.io/containerd/busybox:1.36@sha256:907ca53d7e2947e849b839b1cd258c98fd3916c60f2e6e70c30edbf741ab6754 bash /work/deploy/lab/runner-perm-smoke.sh && env STEPANEL_UNSAFE_LAB=1 bash /work/deploy/lab/release-pipeline-smoke.sh'; then
    record runner PASS $((SECONDS - start)) 'rootless runner, failed-build retention, and release pipeline build-to-activation'
  else
    record runner FAIL $((SECONDS - start)) "$(tail -1 "$run_dir/runner.log")"
  fi
fi

# --- Capacity profile on the installed host -----------------------------------
# Live PHP sites, site traffic, administrative probes, and two concurrent heavy
# backups, with resource sampling (deploy/lab/capacity-profile.py).
if has_phase capacity; then
  start=$SECONDS
  capacity_profile=${CAPACITY_PROFILE:-small}
  capacity_duration=${CAPACITY_DURATION:-600}
  capacity_webserver=${CAPACITY_WEBSERVER:-caddy}
  capacity_idle_timeout=${CAPACITY_FPM_IDLE_TIMEOUT_S:-60}
  capacity_idle_margin=${CAPACITY_FPM_IDLE_MARGIN_S:-2}
  capacity_sites=${CAPACITY_SITES:-}
  [[ $capacity_sites != 0 ]] || capacity_sites=''
  [[ $capacity_profile =~ ^(small|node|large)$ ]] || { echo 'CAPACITY_PROFILE must be small, node, or large' >&2; exit 64; }
  [[ $capacity_webserver == caddy || $capacity_webserver == apache ]] || { echo 'CAPACITY_WEBSERVER must be caddy or apache' >&2; exit 64; }
  [[ $capacity_duration =~ ^[0-9]{2,5}$ ]] || { echo 'CAPACITY_DURATION must be seconds' >&2; exit 64; }
  [[ -z $capacity_sites || $capacity_sites =~ ^[1-9][0-9]{0,3}$ ]] || { echo 'CAPACITY_SITES must be a positive site count up to 9999' >&2; exit 64; }
  capacity_env="CAPACITY_PROFILE=$capacity_profile CAPACITY_WEBSERVER=$capacity_webserver CAPACITY_DURATION=$capacity_duration CAPACITY_FPM_IDLE_TIMEOUT_S=$capacity_idle_timeout CAPACITY_FPM_IDLE_MARGIN_S=$capacity_idle_margin STEPANEL_ADMIN_PASSWORD=$STEPANEL_ADMIN_PASSWORD STEPANEL_ADMIN_TOTP_SECRET=$STEPANEL_ADMIN_TOTP_SECRET${capacity_sites:+ CAPACITY_SITES=$capacity_sites}"
  if guest_job capacity 300 "bash /work/deploy/lab/capacity-observe.sh -- env $capacity_env python3 -I /work/deploy/lab/capacity-profile.py"; then
    record capacity PASS $((SECONDS - start)) "profile $capacity_profile on $capacity_webserver; see capacity-report.md"
  else
    record capacity FAIL $((SECONDS - start)) "$(tail -1 "$run_dir/capacity.log")"
    guest 'sudo bash /work/deploy/lab/capacity-php-diagnose.sh' \
      > "$run_dir/capacity-php-diagnostics.log" 2>&1 || true
    # The client sees only a sanitized 503; the cause is in the panel and
    # broker journals. Also record how large systemd has grown and what one
    # daemon-reload costs at this size.
    guest 'sudo journalctl -u stepanel.service -u stepanel-worker.service -u stepanel-root-broker.service --since "-30 min" --no-pager' > "$run_dir/capacity-journal.log" 2>&1 || true
    if [[ $capacity_webserver == caddy ]]; then
      guest 'sudo systemctl status caddy --no-pager || true; sudo systemctl show caddy --property=ActiveState,SubState,MainPID,Result,NRestarts,MemoryCurrent,MemoryPeak,TasksCurrent,LimitNOFILE,LimitNOFILESoft --no-pager || true; sudo journalctl -u caddy -b --since "-30 min" --no-pager -n 300 || true; sudo ss -lntp | grep -E ":(80|443|2019)( |$)" || true; curl --fail --silent --show-error --max-time 10 http://127.0.0.1:2019/config/apps/http/servers | python3 -c "import json,sys; data=json.load(sys.stdin); print({name:len(server.get(\"routes\", [])) for name,server in data.items()})" || true; sudo journalctl -k -b --since "-30 min" --no-pager | grep -Ei "oom|killed process|out of memory" || true' > "$run_dir/capacity-caddy-diagnostics.log" 2>&1 || true
    else
      guest 'sudo systemctl status httpd --no-pager || true; sudo systemctl show httpd --property=ActiveState,SubState,MainPID,Result,NRestarts,MemoryCurrent,MemoryPeak,TasksCurrent,LimitNOFILE,LimitNOFILESoft --no-pager || true; sudo journalctl -u httpd -b --since "-30 min" --no-pager -n 300 || true; sudo httpd -S 2>&1 || true; sudo find /etc/httpd/conf.d/stepanel-sites -maxdepth 1 -type f -name "*.conf" -printf "%f\n" 2>/dev/null | sort || true; sudo ss -lntp | grep -E ":(80|443)( |$)" || true; sudo journalctl -k -b --since "-30 min" --no-pager | grep -Ei "oom|killed process|out of memory" || true' > "$run_dir/capacity-apache-diagnostics.log" 2>&1 || true
    fi
    guest 'echo "units: $(systemctl list-units --all --no-legend | wc -l)"; echo "unit files: $(ls /etc/systemd/system | wc -l)"; start=$(date +%s%N); sudo systemctl daemon-reload; echo "daemon-reload ms: $(( ($(date +%s%N) - start) / 1000000 ))"' > "$run_dir/capacity-systemd.log" 2>&1 || true
  fi
  mkdir -p "$run_dir/capacity-diagnostics"
  guest 'sudo tar -C /var/log/stepanel-cert -cf - capacity-diagnostics 2>/dev/null' \
    | tar -xf - -C "$run_dir/capacity-diagnostics" 2>/dev/null || true
  guest 'sudo cat /var/log/stepanel-cert/capacity-report.md' > "$run_dir/capacity-report.md" 2>/dev/null || true
  guest 'sudo cat /var/log/stepanel-cert/capacity-report.json' > "$run_dir/capacity-report.json" 2>/dev/null || true
  if [[ ! -s $run_dir/capacity-report.md && -s $run_dir/capacity.log ]]; then
    cp -- "$run_dir/capacity.log" "$run_dir/capacity-report.md"
  fi
fi

# --- Abrupt guest loss while idle -------------------------------------------
if has_phase abrupt-loss; then
  start=$SECONDS
  kill_guest
  start_guest
  if wait_ready 600; then
    record abrupt-loss PASS $((SECONDS - start)) 'services and readiness recovered after QEMU SIGKILL (recovery time includes guest boot)'
  else
    record abrupt-loss FAIL $((SECONDS - start)) 'readiness did not recover'
    guest 'sudo journalctl -b --no-pager -n 200' > "$run_dir/abrupt-loss-journal.log" 2>&1 || true
  fi
fi

# --- Abrupt guest loss during a privileged backup ----------------------------
# Starts a backup of a site with enough content to take several seconds, kills
# the whole guest mid-operation, then requires readiness, a consistent backup
# index (no partial backup published), and a successful follow-up backup.
if has_phase abrupt-loss-under-load; then
  start=$SECONDS
  backup_drill_site="abrupt-loss-$drill_suffix"
  if guest "sudo env DRILL_SITE=$backup_drill_site bash /work/deploy/lab/abrupt-loss-backup-drill.sh prepare" > "$run_dir/abrupt-load-prepare.log" 2>&1; then
    guest "sudo env DRILL_SITE=$backup_drill_site bash /work/deploy/lab/abrupt-loss-backup-drill.sh start" > "$run_dir/abrupt-load-start.log" 2>&1 || true
    sleep "${ABRUPT_LOSS_DELAY:-3}"
    kill_guest
    start_guest
    if wait_ready 600 && guest "sudo env DRILL_SITE=$backup_drill_site bash /work/deploy/lab/abrupt-loss-backup-drill.sh verify" > "$run_dir/abrupt-load-verify.log" 2>&1; then
      record abrupt-loss-under-load PASS $((SECONDS - start)) "$(tail -1 "$run_dir/abrupt-load-verify.log")"
    else
      record abrupt-loss-under-load FAIL $((SECONDS - start)) "$(tail -1 "$run_dir/abrupt-load-verify.log" 2>/dev/null)"
      guest 'sudo journalctl -b --no-pager -n 300' > "$run_dir/abrupt-load-journal.log" 2>&1 || true
    fi
  else
    record abrupt-loss-under-load FAIL $((SECONDS - start)) "prepare: $(tail -1 "$run_dir/abrupt-load-prepare.log")"
  fi
fi

# --- Abrupt guest loss in the middle of mutating operations -------------------
# Each scenario holds or catches an operation at a commit boundary, kills the
# whole guest there, boots it, and checks customer data and the site over
# HTTP, not only readiness. See deploy/lab/abrupt-loss-operation-drill.sh.
if has_phase abrupt-loss-operations; then
  for scenario in ${ABRUPT_LOSS_SCENARIOS:-file-restore database-restore git-deploy app-deploy app-stop app-start app-restart app-rollback retention control-plane backup-interrupted}; do
    # The name reaches a root command in the guest; accept only known ones.
    case $scenario in
      file-restore|database-restore|git-deploy|app-deploy|app-stop|app-start|app-restart|app-rollback|retention|control-plane|backup-interrupted) ;;
      *) echo "unknown abrupt-loss scenario: $scenario" >&2; exit 64 ;;
    esac
    start=$SECONDS
    drill="sudo env DRILL_RUN_SUFFIX=$drill_suffix DRILL_APP_POINT=$drill_app_point bash /work/deploy/lab/abrupt-loss-operation-drill.sh $scenario"
    log_prefix="$run_dir/abrupt-loss-$scenario"
    if ! wait_ssh 600; then
      record "abrupt-loss-$scenario" FAIL $((SECONDS - start)) 'SSH did not return before operation preparation'
      continue
    fi
    if ! wait_ready 600; then
      record "abrupt-loss-$scenario" FAIL $((SECONDS - start)) 'panel readiness did not recover before operation preparation'
      continue
    fi
    if ! guest "$drill prepare" > "$log_prefix-prepare.log" 2>&1; then
      record "abrupt-loss-$scenario" FAIL $((SECONDS - start)) "prepare: $(tail -1 "$log_prefix-prepare.log")"
      continue
    fi
    if ! guest "$drill start" > "$log_prefix-start.log" 2>&1; then
      record "abrupt-loss-$scenario" FAIL $((SECONDS - start)) "start: $(tail -1 "$log_prefix-start.log")"
      continue
    fi
    # Paused scenarios are already at their boundary; the schedule writer
    # needs a moment of sustained writes before the kill.
    [[ $scenario != control-plane ]] || sleep "${ABRUPT_LOSS_WRITE_SECONDS:-5}"
    kill_guest
    start_guest
    # These scenarios deliberately leave a persistent pause marker at the
    # crash boundary. Clear it after SSH is available but before waiting for
    # /readyz; startup recovery cannot finish while the pause marker remains.
    if [[ $scenario == file-restore || $scenario == git-deploy || $scenario == retention ]]; then
      if ! wait_ssh 600 || ! guest 'sudo rm -rf -- /var/lib/ste-panel/pause-markers'; then
        record "abrupt-loss-$scenario" FAIL $((SECONDS - start)) 'could not clear post-crash pause marker'
        continue
      fi
    fi
    detail=
    if ! wait_ready 600; then
      detail='panel readiness did not recover after the guest loss (see the units log)'
    elif ! guest "$drill verify" > "$log_prefix-verify.log" 2>&1; then
      detail=$(tail -1 "$log_prefix-verify.log" 2>/dev/null)
      [[ -n $detail ]] || detail='verify failed without output'
    fi
    if [[ -z $detail ]]; then
      record "abrupt-loss-$scenario" PASS $((SECONDS - start)) "$(tail -1 "$log_prefix-verify.log")"
    else
      record "abrupt-loss-$scenario" FAIL $((SECONDS - start)) "$detail"
      guest 'sudo journalctl -b --no-pager -n 300' > "$log_prefix-journal.log" 2>&1 || true
      # Readiness polling fills the tail above; keep every StePanel unit line
      # of this boot except the request log, which is where startup recovery
      # reports why the panel stays unready.
      guest 'sudo journalctl -b --no-pager -u stepanel.service -u stepanel-worker.service -u stepanel-root-broker.service | grep -v "\"path\":\"/readyz\"" | tail -n 2000' > "$log_prefix-units.log" 2>&1 || true
    fi
  done
fi

# --- Real ENOSPC on a small dedicated filesystem ------------------------------
if has_phase enospc; then
  start=$SECONDS
  if guest_job enospc 15 'env STEPANEL_ENOSPC_BACKUP_ROOT=/mnt/stepanel-enospc STEPANEL_ENOSPC_RESTORE_ROOT=/mnt/stepanel-enospc /work/stepanel-enospc.test -test.run "^Test(Backup|RestoreFiles)RecoversFromRealENOSPC$" -test.v'; then
    record enospc PASS $((SECONDS - start)) 'backup and file restore recovered from real ENOSPC'
  else
    record enospc FAIL $((SECONDS - start)) "$(tail -1 "$run_dir/enospc.log")"
  fi
fi

# --- Real database-filesystem exhaustion during a managed restore -----------
# Runs the CI MySQL smoke against the installed MariaDB and stepanel-dbctl:
# admission refusal, the free-space watchdog during the shadow load, an
# unchanged live database, no leftover shadow or record, and a later restore.
if has_phase db-enospc; then
  start=$SECONDS
  if guest_job db-enospc 40 'command -v rsync >/dev/null || dnf -y -q install rsync; bash /work/deploy/lab/dbctl-restore-enospc-smoke.sh && bash /work/deploy/lab/dbctl-swap-enospc-smoke.sh && STEPANEL_DB_ENOSPC_FILL_PHASE=done bash /work/deploy/lab/dbctl-swap-enospc-smoke.sh'; then
    record db-enospc PASS $((SECONDS - start)) "$(tail -1 "$run_dir/db-enospc.log")"
  else
    record db-enospc FAIL $((SECONDS - start)) "$(tail -1 "$run_dir/db-enospc.log")"
  fi
fi

# --- Operator alert delivery, outage, and retry over STARTTLS ----------------
if has_phase operator-alerts; then
  start=$SECONDS
  if guest_job operator-alerts 30 'bash /work/deploy/lab/operator-alert-smoke.sh'; then
    record operator-alerts PASS $((SECONDS - start)) "$(tail -1 "$run_dir/operator-alerts.log")"
  else
    record operator-alerts FAIL $((SECONDS - start)) "$(tail -1 "$run_dir/operator-alerts.log")"
  fi
fi

if has_phase tenant-egress; then
  start=$SECONDS
  if guest_job tenant-egress 10 'bash /work/deploy/lab/tenant-egress-smoke.sh'; then
    record tenant-egress PASS $((SECONDS - start)) "$(tail -1 "$run_dir/tenant-egress.log")"
  else
    record tenant-egress FAIL $((SECONDS - start)) "$(tail -1 "$run_dir/tenant-egress.log")"
  fi
fi

printf 'finished_utc: %s\n' "$(date -u +%FT%TZ)" >> "$run_dir/environment.txt"
column -t -s $'\t' "$results"
! grep -q $'\tFAIL\t' "$results"
