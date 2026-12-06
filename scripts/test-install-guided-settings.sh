#!/usr/bin/env bash
set -Eeuo pipefail

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
uid=$(id -u)
helper="$repo/deploy/lib/install-env-file.sh"
# shellcheck source=../deploy/lib/install-env-file.sh
source "$helper"
grep -Fq '. "$ROOT_DIR/deploy/lib/install-setup-user.sh"' "$repo/install.sh"
grep -Fq 'install_run_as_invoking_user "$ROOT_DIR/stepanel" setup' "$repo/install.sh"

# Promotion runs for real against files owned by the test user; the target
# owner is the test user because an unprivileged test cannot chown to root.
secure() { SUDO_UID=$uid INSTALL_SETTINGS_TARGET_UID=$uid secure_install_settings_file "$@"; }
refuses() {
  local reason=$1; shift
  if (secure "$@") 2>/dev/null; then
    echo "settings promotion accepted $reason" >&2
    exit 1
  fi
}

# Both a manually generated and a guided-setup file pass through the same
# promotion step and end up private.
for origin in direct-setup guided-setup; do
  file="$tmp/$origin.env"
  printf 'STEPANEL_PANEL_HOSTNAME="example.test"\n' > "$file"
  chmod 0600 "$file"
  secure "$file"
  [[ $(stat -c '%u %a %h' -- "$file") == "$uid 600 1" ]]
done

# Reading settings for a dry-run preview must not promote ownership or change
# mode. A later install may secure them only if the reviewed snapshot remains
# byte-for-byte identical.
preview_file="$tmp/preview.env"
printf 'STEPANEL_PANEL_HOSTNAME="preview.example.test"\n' > "$preview_file"
chmod 0600 "$preview_file"
preview_before=$(stat -c '%u %a %h' -- "$preview_file")
preview_snapshot=$(SUDO_UID=$uid bash -c 'source "$1"; read_settings_snapshot "$2" "$3"' bash "$helper" "$preview_file" "$uid")
[[ $(stat -c '%u %a %h' -- "$preview_file") == "$preview_before" ]]
preview_value=$(SUDO_UID=$uid bash -c 'source "$1"; load_env_snapshot "$2" "$3"; printf %s "$STEPANEL_PANEL_HOSTNAME"' bash "$helper" "$preview_snapshot" "$preview_file")
[[ $preview_value == preview.example.test ]]
printf 'STEPANEL_PANEL_HOSTNAME="changed.example.test"\n' > "$preview_file"
if (SUDO_UID=$uid INSTALL_SETTINGS_TARGET_UID=$uid secure_install_settings_file "$preview_file" "$preview_snapshot") 2>/dev/null; then
  echo 'settings promotion accepted content changed after the preview snapshot' >&2
  exit 1
fi
[[ $(stat -c '%u %a %h' -- "$preview_file") == "$preview_before" ]]

# A symlink is refused and its target's metadata is never changed.
target="$tmp/symlink-target.env"
printf 'x\n' > "$target"; chmod 0600 "$target"
ln -s "$target" "$tmp/linked.env"
refuses 'a symlink' "$tmp/linked.env"

# Group/world access and extra hard links are refused untouched.
printf 'x\n' > "$tmp/shared.env"; chmod 0640 "$tmp/shared.env"
refuses 'a group-readable file' "$tmp/shared.env"
[[ $(stat -c %a -- "$tmp/shared.env") == 640 ]]
printf 'x\n' > "$tmp/linked-twice.env"; chmod 0600 "$tmp/linked-twice.env"
ln "$tmp/linked-twice.env" "$tmp/second-link.env"
refuses 'a file with two hard links' "$tmp/linked-twice.env"

# A file owned by someone other than root or the sudo user is refused. The
# owner check is exercised by naming a different sudo and target user.
if (SUDO_UID=$((uid + 1)) INSTALL_SETTINGS_TARGET_UID=$((uid + 2)) secure_install_settings_file "$tmp/direct-setup.env") 2>/dev/null; then
  if (( uid != 0 )); then
    echo 'settings promotion accepted a file owned by another user' >&2
    exit 1
  fi
fi

# The promotion must use the no-follow descriptor path, not path-based
# chown/chmod that follow a symlink swapped in after validation.
grep -Fq 'os.O_NOFOLLOW' "$repo/deploy/lib/install-env-file.sh"
grep -Fq 'os.fchown(fd' "$repo/deploy/lib/install-env-file.sh"
! grep -Eq '^[[:space:]]*(chown|chmod) ' "$repo/deploy/lib/install-env-file.sh"

# Keep the promotion outside the branch that generates new answers, so reuse
# and freshly generated settings both receive the same treatment.
reuse_line=$(grep -n 'if \[\[ \$reuse_answers != y \]\]' "$repo/install.sh" | head -1 | cut -d: -f1)
snapshot_line=$(grep -n 'CONFIG_SNAPSHOT=$(read_settings_snapshot' "$repo/install.sh" | head -1 | cut -d: -f1)
load_snapshot_line=$(grep -n 'load_env_snapshot "\$CONFIG_SNAPSHOT"' "$repo/install.sh" | head -1 | cut -d: -f1)
dry_run_line=$(grep -n 'if (( DRY_RUN == 1 )); then' "$repo/install.sh" | head -1 | cut -d: -f1)
secure_line=$(grep -n 'secure_install_settings_file "\$CONFIG_FILE" "\$CONFIG_SNAPSHOT"' "$repo/install.sh" | head -1 | cut -d: -f1)
[[ -n $reuse_line && -n $snapshot_line && -n $load_snapshot_line && -n $dry_run_line && -n $secure_line && \
  $reuse_line -lt $snapshot_line && $snapshot_line -lt $load_snapshot_line &&
  $load_snapshot_line -lt $dry_run_line && $dry_run_line -lt $secure_line ]] || {
  echo 'settings must be read-only through preview and secured only after confirmation' >&2
  exit 1
}

grep -Fq 'Installation cancelled: no packages, services or configuration were changed. Your saved settings at $CONFIG_FILE can be reused;' "$repo/install.sh" || {
  echo 'installer cancellation must distinguish saved setup settings from system-service changes' >&2
  exit 1
}
grep -Fq 'print_install_settings_reuse_command "$CONFIG_FILE" "$ROOT_DIR/install.sh"' "$repo/install.sh" || {
  echo 'installer cancellation must print a shell-safe saved-settings command' >&2
  exit 1
}
reuse_config="$tmp/StePanel settings with 'quotes.env"
reuse_installer="$tmp/StePanel installer's checkout/install.sh"
reuse_command=$(print_install_settings_reuse_command "$reuse_config" "$reuse_installer")
expected_command=$(printf 'install later with: sudo %q --config %q' "$reuse_installer" "$reuse_config")
[[ $reuse_command == "$expected_command" ]] || {
  echo 'saved-settings reuse command did not quote both paths containing spaces and quotes' >&2
  exit 1
}
quoted_config=${reuse_command#*--config }
round_trip_config=$(bash -c "printf '%s' $quoted_config")
[[ $round_trip_config == "$reuse_config" ]] || {
  echo 'saved-settings reuse command does not preserve the original path when copied' >&2
  exit 1
}
quoted_installer=${reuse_command#install later with: sudo }
quoted_installer=${quoted_installer% --config *}
round_trip_installer=$(bash -c "printf '%s' $quoted_installer")
[[ $round_trip_installer == "$reuse_installer" ]] || {
  echo 'saved-settings reuse command does not preserve the installer path when copied' >&2
  exit 1
}
recovery_config="$tmp/StePanel failed setup answers.env"
recovery_output=$(print_install_failed_attempt_recovery "$recovery_config" "$reuse_installer" 2>&1)
recovery_ack_line=$(grep -n -F 'sudo stepanelctl install acknowledge-recovery' <<<"$recovery_output" | cut -d: -f1)
recovery_retry_line=$(grep -n -F -- "sudo $(printf %q "$reuse_installer") --config $(printf %q "$recovery_config")" <<<"$recovery_output" | cut -d: -f1)
[[ -n $recovery_ack_line && -n $recovery_retry_line && $recovery_ack_line -lt $recovery_retry_line ]] || {
  echo 'failed-install recovery must acknowledge the journal before retrying with safely quoted saved settings' >&2
  exit 1
}
[[ $recovery_output == *'without repeating the setup questions'* ]] || {
  echo 'failed-install recovery must explain that saved answers avoid repeating the setup questions' >&2
  exit 1
}
fresh_recovery_output=$(print_install_failed_attempt_recovery '' 2>&1)
[[ $fresh_recovery_output == *'sudo stepanelctl install acknowledge-recovery'* &&
   $fresh_recovery_output == *'sudo ./install.sh'* ]] || {
  echo 'failed-install recovery must explain how to resume when no settings file was supplied' >&2
  exit 1
}
grep -Fq 'print_install_failed_attempt_recovery "${CONFIG_FILE:-}"' "$repo/install.sh" || {
  echo 'offsite readiness failures must print the guided recovery sequence' >&2
  exit 1
}
if grep -Fq 'Nothing was changed.' "$repo/install.sh"; then
  echo 'installer cancellation must not claim that no changes were made' >&2
  exit 1
fi

echo 'guided installer saved-settings ownership contract passed'
