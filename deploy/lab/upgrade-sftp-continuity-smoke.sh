#!/usr/bin/env bash
set -Eeuo pipefail

site_user=${1:?site user is required}
client_key=${2:?SFTP client key is required}
expected_key_fingerprint=${3:?expected SFTP key fingerprint is required}
[[ $EUID -eq 0 ]] || { echo 'upgrade SFTP smoke must run as root' >&2; exit 1; }
[[ $site_user =~ ^sp-[a-z0-9-]+$ ]] || { echo 'invalid upgrade SFTP site user' >&2; exit 1; }
[[ -f $client_key && ! -L $client_key && -f $client_key.pub && ! -L $client_key.pub ]] || {
  echo 'upgrade SFTP client key is missing or unsafe' >&2
  exit 1
}
command -v sshd >/dev/null || { echo 'sshd is required for upgrade SFTP continuity smoke' >&2; exit 77; }
command -v sftp >/dev/null || { echo 'sftp client is required for upgrade SFTP continuity smoke' >&2; exit 77; }
command -v ssh-keygen >/dev/null || { echo 'ssh-keygen is required for upgrade SFTP continuity smoke' >&2; exit 77; }

authorized_keys="/etc/stepanel/ssh/authorized_keys/$site_user"
[[ -f $authorized_keys && ! -L $authorized_keys ]] || {
  echo 'the persisted SFTP authorized-key file is missing or unsafe' >&2
  exit 1
}
authorized_key_fingerprints=$(ssh-keygen -lf "$authorized_keys" | awk '{print $2}') || {
  echo 'could not inspect the persisted SFTP authorized-key file' >&2
  exit 1
}
[[ $(ssh-keygen -lf "$client_key.pub" | awk '{print $2}') == "$expected_key_fingerprint" ]] || {
  echo 'the SFTP client key fingerprint changed during the upgrade' >&2
  exit 1
}
if ! grep -Fxq -- "$expected_key_fingerprint" <<< "$authorized_key_fingerprints"; then
  echo 'the preserved customer SFTP key is no longer authorized after the upgrade' >&2
  exit 1
fi

tmp=$(mktemp -d /tmp/stepanel-upgrade-sftp.XXXXXX)
sshd_pid=
cleanup() {
  local status=$?
  trap - EXIT
  set +e
  [[ -z ${sshd_pid:-} ]] || kill "$sshd_pid" 2>/dev/null
  [[ -z ${sshd_pid:-} ]] || wait "$sshd_pid" 2>/dev/null
  rm -f -- "$tmp/host" "$tmp/host.pub" "$tmp/sshd_config" "$tmp/sshd.log" "$tmp/sshd.pid"
  rmdir -- "$tmp" 2>/dev/null || true
  exit "$status"
}
trap cleanup EXIT

ssh-keygen -q -t ed25519 -N '' -f "$tmp/host"
port=$((22000 + ($$ % 1000)))
install -d -m 0755 /run/sshd
cat > "$tmp/sshd_config" <<EOF
Port $port
ListenAddress 127.0.0.1
HostKey $tmp/host
PidFile $tmp/sshd.pid
UsePAM no
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
AuthorizedKeysFile none
StrictModes no
AllowUsers $site_user
Subsystem sftp internal-sftp
Include /etc/ssh/sshd_config.d/stepanel-$site_user.conf
EOF
sshd_bin=$(readlink -f "$(command -v sshd)")
"$sshd_bin" -t -f "$tmp/sshd_config"
"$sshd_bin" -D -e -f "$tmp/sshd_config" >"$tmp/sshd.log" 2>&1 &
sshd_pid=$!
for _ in {1..20}; do
  if ssh-keyscan -T 1 -p "$port" 127.0.0.1 >/dev/null 2>&1; then break; fi
  sleep 0.1
done
kill -0 "$sshd_pid" 2>/dev/null || { sed -n '1,120p' "$tmp/sshd.log" >&2; exit 1; }

if ! printf 'pwd\nquit\n' | sftp -q -P "$port" -i "$client_key" \
  -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
  -b - "$site_user@127.0.0.1" >/dev/null; then
  echo 'the preserved customer SFTP key could not open a restricted SFTP session; sshd log:' >&2
  sed -n '1,160p' "$tmp/sshd.log" >&2
  exit 1
fi
set +e
ssh -q -p "$port" -i "$client_key" -o BatchMode=yes -o StrictHostKeyChecking=no \
  -o UserKnownHostsFile=/dev/null "$site_user@127.0.0.1" true >/dev/null 2>&1
shell_status=$?
set -e
(( shell_status != 0 )) || { echo 'the preserved SFTP-only account accepted a shell command' >&2; exit 1; }
echo 'upgrade SFTP credential continuity passed'
