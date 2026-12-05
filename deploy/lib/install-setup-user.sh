#!/usr/bin/env bash

# Run interactive setup with the identity that invoked sudo. The setup wizard
# creates OAuth credentials through rclone, so its HOME and configuration must
# match the operator who will continue maintaining that remote.
install_run_as_invoking_user() {
	local uid=${SUDO_UID:-0} entry username home
	[[ $uid =~ ^(0|[1-9][0-9]{0,9})$ ]] || {
		echo 'SUDO_UID is invalid; cannot select the setup account.' >&2
		return 1
	}
	if [[ $uid == 0 ]]; then
		"$@"
		return $?
	fi
	entry=$(getent passwd "$uid") || {
		echo "Could not find the invoking setup account for uid $uid." >&2
		return 1
	}
	IFS=: read -r username _ _ _ _ home _ <<< "$entry"
	[[ -n $username && $home == /* && -d $home ]] || {
		echo "The invoking setup account for uid $uid has no usable home directory." >&2
		return 1
	}
	command -v runuser >/dev/null 2>&1 || {
		echo 'runuser (util-linux) is required to run guided setup as the invoking account.' >&2
		return 1
	}
	runuser -u "$username" -- env HOME="$home" USER="$username" LOGNAME="$username" "$@"
}
