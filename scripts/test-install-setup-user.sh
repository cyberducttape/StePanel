#!/usr/bin/env bash
set -Eeuo pipefail

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
fake_bin="$tmp/bin"
mkdir -p "$fake_bin"
cat > "$fake_bin/runuser" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
[[ ${1:-} == -u && -n ${2:-} && ${3:-} == -- && ${4:-} == env ]] || exit 64
printf '%s\n' "$2" >> "$STEPANEL_RUNUSER_LOG"
shift 3
exec "$@"
SH
chmod 0755 "$fake_bin/runuser"

# shellcheck disable=SC1091
source "$repo/deploy/lib/install-setup-user.sh"
uid=$(id -u)
if [[ $uid == 0 ]]; then
	entry=$(getent passwd | awk -F: '$3 >= 1000 && $3 < 60000 && $6 ~ /^\// {print; exit}')
	[[ -n $entry ]] || { echo 'no regular account is available to test setup identity selection' >&2; exit 1; }
	IFS=: read -r username _ target_uid _ _ home _ <<< "$entry"
	[[ -d $home ]] || { echo "test account home is unavailable: $home" >&2; exit 1; }
else
	entry=$(getent passwd "$uid")
	IFS=: read -r username _ target_uid _ _ home _ <<< "$entry"
fi

# shellcheck disable=SC2016
output=$(PATH="$fake_bin:$PATH" STEPANEL_RUNUSER_LOG="$tmp/runuser.log" SUDO_UID="$target_uid" \
	install_run_as_invoking_user sh -c 'printf "%s|%s|%s" "$HOME" "$USER" "$LOGNAME"')
[[ $output == "$home|$username|$username" ]] || {
	echo "setup environment = $output, want $home|$username|$username" >&2
	exit 1
}
[[ $(<"$tmp/runuser.log") == "$username" ]] || {
	echo 'guided setup did not select the invoking sudo account' >&2
	exit 1
}

if (SUDO_UID=invalid install_run_as_invoking_user true) 2>/dev/null; then
	echo 'setup accepted a malformed SUDO_UID' >&2
	exit 1
fi

echo 'guided setup invoking-user contract passed'
