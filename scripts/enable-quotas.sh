#!/usr/bin/env bash
# Turn on the user disk quotas StePanel requires, on a typical fresh VPS.
#
# usage: sudo bash scripts/enable-quotas.sh [--check | --yes]
#
#   --check  report whether /var/www and /home already have enforced user
#            quotas; change nothing (exit 0 ready, 1 not ready)
#   --yes    apply without the confirmation question
#
# Supported automatically: ext4 filesystems listed in /etc/fstab, including
# the root filesystem, using journaled quota files. The change it makes:
#   1. installs the quota tools (and, on Ubuntu, the kernel's quota module
#      package when the running kernel lacks it);
#   2. adds usrquota,grpquota to the matching /etc/fstab entries, after
#      saving a timestamped backup next to it;
#   3. remounts each filesystem in place, builds its quota files with
#      quotacheck, and turns quotas on.
# If any step after the package install fails, including the final check,
# the fstab and mount changes made so far are undone newest first, and any
# that cannot be undone are listed. Installed packages are left in place.
# XFS and other filesystems are reported
# with the manual steps instead, because they cannot enable quotas without
# an unmount or reboot.
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
FSTAB=${STEPANEL_QUOTA_FSTAB:-/etc/fstab}
DOCS='docs/INSTALLATION.md#prepare-filesystem-quotas'

mode=apply
case ${1:-} in
  '') ;;
  --check) mode=check ;;
  --yes) mode=yes ;;
  -h|--help) sed -n '2,21p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
  *) echo 'usage: enable-quotas.sh [--check | --yes]' >&2; exit 64 ;;
esac
(( $# <= 1 )) || { echo 'usage: enable-quotas.sh [--check | --yes]' >&2; exit 64; }
# STEPANEL_QUOTA_TEST_ROOT lets scripts/test-enable-quotas.sh drive this with
# stubbed system commands; it grants nothing a non-root user lacks.
(( EUID == 0 )) || [[ ${STEPANEL_QUOTA_TEST_ROOT:-} == 1 ]] || { echo 'Run this with sudo: it inspects and may change mounted filesystems.' >&2; exit 1; }

# shellcheck source=../deploy/integrations/stepanel-quota-state.sh
. "$ROOT_DIR/deploy/integrations/stepanel-quota-state.sh"
command -v flock >/dev/null 2>&1 || { echo 'flock (util-linux) is required for quota transaction safety.' >&2; exit 1; }
quota_lock_file=${STEPANEL_QUOTA_LOCK_FILE:-/run/lock/stepanel-quota-setup.lock}
[[ ! -L $quota_lock_file && ( ! -e $quota_lock_file || -f $quota_lock_file ) ]] || {
  echo "Refusing unsafe quota transaction lock: $quota_lock_file" >&2
  exit 1
}
if [[ ${STEPANEL_QUOTA_TEST_ROOT:-0} != 1 && -e $quota_lock_file ]]; then
  [[ $(stat -c %u -- "$quota_lock_file") == 0 && $(( 8#$(stat -c %a -- "$quota_lock_file") & 022 )) == 0 ]] || {
    echo "Quota transaction lock is not root-owned and private: $quota_lock_file" >&2
    exit 1
  }
fi
exec 8>"$quota_lock_file"
flock -x 8

quota_tx_root=${STEPANEL_QUOTA_STATE_DIR:-/var/lib/stepanel-quota-setup}
quota_tx_dir="$quota_tx_root/current"
quota_tx_stage=''
[[ ! -L $quota_tx_root && ( ! -e $quota_tx_root || -d $quota_tx_root ) ]] || {
  echo "Refusing unsafe quota transaction state directory: $quota_tx_root" >&2
  exit 1
}
if [[ ${STEPANEL_QUOTA_TEST_ROOT:-0} != 1 && -d $quota_tx_root ]]; then
  [[ $(stat -c %u -- "$quota_tx_root") == 0 && $(( 8#$(stat -c %a -- "$quota_tx_root") & 077 )) == 0 ]] || {
    echo "Quota transaction state directory is not root-owned and private: $quota_tx_root" >&2
    exit 1
  }
fi

quota_tx_mkdir() {
  if [[ ${STEPANEL_QUOTA_TEST_ROOT:-0} == 1 ]]; then
    install -d -m 0700 -- "$@"
  else
    install -d -o 0 -g 0 -m 0700 -- "$@"
  fi
}

quota_tx_write() {
  local file=$1 value=$2 staged="$1.tmp.$$"
  printf '%s\n' "$value" > "$staged"
  chmod 0600 "$staged"
  sync -f "$staged" 2>/dev/null || sync
  mv -f -- "$staged" "$file"
  sync -f "$(dirname -- "$file")" 2>/dev/null || sync
}

quota_type_active() {
  local type=$1 source=$2 output
  output=$(quotaon -p "-$type" "$source" 2>&1 || true)
  [[ $output == *' is on'* ]]
}

quota_tx_restore() {
  local tx=$1 count index target source type path original_options current_options failed=0
  local -A blocked_mounts=()
  [[ -d $tx && ! -L $tx && -f $tx/count && -f $tx/fstab.path && -f $tx/fstab.original && -f $tx/fstab.before.sha256 ]] || {
    echo "Quota recovery journal is incomplete or unsafe: $tx" >&2
    return 1
  }
  count=$(<"$tx/count")
  [[ $count =~ ^[0-9]+$ ]] || { echo "Quota recovery journal has an invalid mount count: $tx" >&2; return 1; }
  [[ $(sha256sum -- "$tx/fstab.original" | awk '{print $1}') == "$(<"$tx/fstab.before.sha256")" ]] || {
    echo "Quota recovery journal's original fstab snapshot failed its checksum: $tx" >&2
    return 1
  }
  echo 'Recovering an interrupted filesystem quota setup from its persistent journal.' >&2

  # Stop active types before restoring quota databases. Their original states
  # are replayed after the files and mount options have been restored.
  for (( index = count - 1; index >= 0; index-- )); do
    source=$(<"$tx/$index/source")
    target=$(<"$tx/$index/target")
    for type in u g; do
      if quota_type_active "$type" "$source"; then
        quotaoff "-$type" "$target" >/dev/null 2>&1 || {
          echo "Could not pause $type quota on $source to restore its original database." >&2
          blocked_mounts[$index]=1
          failed=1
        }
      fi
    done
  done

  # Restore the exact pre-transaction quota databases, preserving existing
  # hard/soft limits. Databases that did not exist before are removed.
  for (( index = count - 1; index >= 0; index-- )); do
    [[ -z ${blocked_mounts[$index]:-} ]] || continue
    target=$(<"$tx/$index/target")
    for path in aquota.user aquota.group; do
      if [[ -f $tx/$index/$path.existed ]]; then
        cp -a -- "$tx/$index/files/$path" "$target/$path" || {
          echo "Could not restore the original quota database $target/$path." >&2
          failed=1
        }
      elif [[ -e $target/$path ]]; then
        rm -f -- "$target/$path" || { echo "Could not remove new quota database $target/$path." >&2; failed=1; }
      fi
    done
  done

  local fstab_path="$tx/fstab.path" fstab_expected="$tx/fstab.sha256" fstab_original="$tx/fstab.original"
  local fstab current_hash expected_hash
  fstab=$(<"$fstab_path")
  if [[ -f $tx/fstab.change-intent ]]; then
    [[ -f $fstab_expected ]] || { echo "Quota recovery journal has no planned fstab digest: $tx" >&2; return 1; }
    expected_hash=$(<"$fstab_expected")
    current_hash=$(sha256sum -- "$fstab" | awk '{print $1}') || current_hash=
    if [[ $current_hash != "$(<"$tx/fstab.before.sha256")" ]]; then
      if [[ $current_hash == "$expected_hash" ]]; then
        cp -p -- "$fstab_original" "$fstab.stepanel-recover"
        mv -f -- "$fstab.stepanel-recover" "$fstab" || { echo "Could not restore $fstab." >&2; failed=1; }
      elif [[ -n $current_hash ]]; then
        echo "$fstab changed after the interrupted quota transaction; preserving it for manual recovery." >&2
        failed=1
      fi
    fi
  fi

  for (( index = count - 1; index >= 0; index-- )); do
    [[ -f $tx/$index/remount-intent ]] || continue
    target=$(<"$tx/$index/target")
    original_options=$(<"$tx/$index/options.before")
    current_options=$(findmnt -no OPTIONS -T "$target" 2>/dev/null) || current_options=
    if [[ $current_options != "$original_options" ]]; then
      if ! mount -o "remount,$original_options" "$target" >/dev/null 2>&1; then
        echo "Could not remount $target with its restored mount settings." >&2
        failed=1
      fi
    fi
  done

  # Restore the exact original quota-on/off state, type by type.
  for (( index = 0; index < count; index++ )); do
    source=$(<"$tx/$index/source")
    for type in u g; do
      if [[ $(<"$tx/$index/$type.before") == on ]]; then
        if ! quota_type_active "$type" "$source"; then
          quotaon "-$type" "$(<"$tx/$index/target")" >/dev/null 2>&1 || { echo "Could not restore the original $type quota state on $source." >&2; failed=1; }
        fi
      elif quota_type_active "$type" "$source"; then
        quotaoff "-$type" "$(<"$tx/$index/target")" >/dev/null 2>&1 || { echo "Could not restore the original $type quota-off state on $source." >&2; failed=1; }
      fi
    done
  done

  if (( failed )); then
    echo "Quota recovery is incomplete; journal retained at $tx. Resolve the listed problem, then rerun this command." >&2
    return 1
  fi
  rm -rf -- "$tx"
  echo 'Quota setup was restored to its recorded pre-transaction state.' >&2
}

if [[ -e $quota_tx_dir || -L $quota_tx_dir ]]; then
  if [[ $mode == check ]]; then
    echo "Disk quotas: an interrupted setup needs recovery ($quota_tx_dir). Run the helper without --check." >&2
    exit 1
  fi
  quota_tx_restore "$quota_tx_dir" || exit 1
fi
if [[ $mode != check && -d $quota_tx_root && ! -L $quota_tx_root ]]; then
  # Staged snapshots are created before any host mutation and promoted
  # atomically to current, so abandoned staging directories are safe to reap.
  find "$quota_tx_root" -mindepth 1 -maxdepth 1 -type d -name '.pending.*' -exec rm -rf -- {} +
fi

paths=(/var/www /home)
declare -A fstype_of=()
mounts=()
for path in "${paths[@]}"; do
  existing=$(stepanel_existing_path "$path")
  target=$(findmnt -no TARGET -T "$existing")
  if [[ -z ${fstype_of[$target]+set} ]]; then
    fstype_of[$target]=$(findmnt -no FSTYPE -T "$existing")
    mounts+=("$target")
  fi
done

quota_ready() {
  local path
  for path in "${paths[@]}"; do
    stepanel_user_quota_active "$path" >/dev/null 2>&1 || return 1
  done
}

if command -v quotaon >/dev/null 2>&1 && quota_ready; then
  echo 'Disk quotas: ready. User quotas are enforced on /var/www and /home.'
  exit 0
fi
[[ $mode != check ]] || {
  echo 'Disk quotas: not ready. Run `sudo bash scripts/enable-quotas.sh` to set them up.'
  exit 1
}

pending=()
for target in "${mounts[@]}"; do
  if command -v quotaon >/dev/null 2>&1 && stepanel_user_quota_active "$target" >/dev/null 2>&1; then
    continue
  fi
  case ${fstype_of[$target]} in
    ext4) pending+=("$target") ;;
    xfs)
      cat >&2 <<EOF
$target is XFS. XFS turns quotas on only while mounting, so this cannot be
done in place. Add "uquota" to its /etc/fstab options$([[ $target == / ]] && printf ' and "rootflags=uquota" to\nGRUB_CMDLINE_LINUX in /etc/default/grub, run update-grub (or grub2-mkconfig),'),
then reboot during a maintenance window. See $DOCS.
EOF
      exit 1
      ;;
    *)
      echo "$target uses ${fstype_of[$target]}, which StePanel cannot set up automatically. See $DOCS." >&2
      exit 1
      ;;
  esac
done

# Find each fstab entry and compute its new options with a real parser.
plan=$(python3 - "$FSTAB" "${pending[@]}" <<'PY'
import sys
fstab, targets = sys.argv[1], sys.argv[2:]
lines = open(fstab).read().splitlines()
seen = {}
for number, line in enumerate(lines):
    fields = line.split()
    if not fields or fields[0].startswith('#') or len(fields) < 4:
        continue
    if fields[1] in targets:
        if fields[1] in seen:
            print(f'error\t{fields[1]} is listed more than once in {fstab}')
            sys.exit(0)
        seen[fields[1]] = number
for target in targets:
    if target not in seen:
        print(f'error\t{target} has no entry in {fstab}; add one, then rerun')
        sys.exit(0)
for target in targets:
    fields = lines[seen[target]].split()
    options = [o for o in fields[3].split(',') if o and o != 'defaults'] or ['defaults']
    for wanted in ('usrquota', 'grpquota'):
        if wanted not in options:
            options.append(wanted)
    print(f'change\t{target}\t{fields[3]}\t{",".join(options)}')
PY
)
if [[ $plan == error* ]]; then
  printf '%s See %s.\n' "${plan#error$'\t'}" "$DOCS" >&2
  exit 1
fi

packages=(quota)
kernel_package=
if ! modprobe -n -q quota_v2 2>/dev/null && ! grep -qs '/quota_v2\.ko' "/lib/modules/$(uname -r)/modules.builtin"; then
  if command -v apt-get >/dev/null 2>&1; then
    kernel_package="linux-modules-extra-$(uname -r)"
    packages+=("$kernel_package")
  else
    echo "The running kernel $(uname -r) has no quota_v2 module. Install your distribution's extra kernel modules, then rerun." >&2
    exit 1
  fi
fi

echo 'StePanel needs per-site disk limits, which use Linux user quotas.'
echo 'This will:'
echo "  - install: ${packages[*]}"
while IFS=$'\t' read -r _ target before after; do
  echo "  - change the $target options in $FSTAB: $before -> $after"
  echo "    then remount $target in place and turn quotas on"
done <<<"$plan"
echo "  - keep a backup of $FSTAB; if a later step fails, undo the fstab and mount"
echo "    changes made so far (the installed packages stay installed)"
echo 'Running sites keep running; no reboot is needed.'
if [[ $mode == apply ]]; then
  read -r -p 'Enable disk quotas now? [y/N]: ' answer
  [[ $answer =~ ^[Yy]([Ee][Ss])?$ ]] || { echo 'No changes made.'; exit 1; }
fi

if command -v apt-get >/dev/null 2>&1; then
  DEBIAN_FRONTEND=noninteractive apt-get -q install -y "${packages[@]}" </dev/null
else
  dnf -q install -y "${packages[@]}" </dev/null
fi
modprobe quota_v2 2>/dev/null || true # best-effort: built-in modules need no load

backup="$FSTAB.stepanel-quota-$(date -u +%Y%m%d%H%M%S)"
cp -p -- "$FSTAB" "$backup"
staged=
[[ $FSTAB == /* ]] || { echo 'The quota fstab path must be absolute.' >&2; exit 1; }
[[ ! -L $quota_tx_root && ( ! -e $quota_tx_root || -d $quota_tx_root ) ]] || {
  echo "Refusing unsafe quota transaction state directory: $quota_tx_root" >&2
  exit 1
}
quota_tx_mkdir "$quota_tx_root"
[[ ! -L $quota_tx_dir && ! -e $quota_tx_dir ]] || {
  echo "A quota transaction appeared while preparing this run: $quota_tx_dir" >&2
  exit 1
}
quota_tx_stage=$(mktemp -d "$quota_tx_root/.pending.XXXXXX")
chmod 0700 "$quota_tx_stage"
quota_tx_write "$quota_tx_stage/count" "${#pending[@]}"
quota_tx_write "$quota_tx_stage/fstab.path" "$FSTAB"
cp -p -- "$FSTAB" "$quota_tx_stage/fstab.original"
quota_tx_write "$quota_tx_stage/fstab.before.sha256" "$(sha256sum -- "$FSTAB" | awk '{print $1}')"
sync -f "$quota_tx_stage/fstab.original" 2>/dev/null || sync

for index in "${!pending[@]}"; do
  target=${pending[index]}
  source=$(findmnt -no SOURCE -T "$target")
  fs_tx="$quota_tx_stage/$index"
quota_tx_mkdir "$fs_tx" "$fs_tx/files"
  quota_tx_write "$fs_tx/target" "$target"
  quota_tx_write "$fs_tx/source" "$source"
  quota_tx_write "$fs_tx/options.before" "$(findmnt -no OPTIONS -T "$target")"
  for type in u g; do
    state=off
    quota_type_active "$type" "$source" && state=on
    quota_tx_write "$fs_tx/$type.before" "$state"
  done
  for quota_file in aquota.user aquota.group; do
    if [[ -f $target/$quota_file ]]; then
      cp -a -- "$target/$quota_file" "$fs_tx/files/$quota_file"
      : > "$fs_tx/$quota_file.existed"
      chmod 0600 "$fs_tx/$quota_file.existed"
      sync -f "$fs_tx/files/$quota_file" 2>/dev/null || sync
    fi
  done
done
sync -f "$quota_tx_stage" 2>/dev/null || sync
mv -- "$quota_tx_stage" "$quota_tx_dir"
quota_tx_stage=''
sync -f "$quota_tx_root" 2>/dev/null || sync

# Undo the changes made so far, newest first, and report plainly anything that
# could not be undone. The packages installed above stay installed.
rollback_quota_changes() {
  local reason=$1
  trap - ERR INT TERM HUP
  set +e
  echo "$reason" >&2
  [[ -z $staged ]] || rm -f -- "$staged"
  echo "The installed packages (${packages[*]}) were left in place." >&2
  quota_tx_restore "$quota_tx_dir" || true
  echo "See $DOCS. (fstab backup: $backup)" >&2
  exit 1
}
trap 'rollback_quota_changes "A quota setup step failed (line $LINENO)."' ERR
trap 'rollback_quota_changes "Quota setup was interrupted; restoring the recorded pre-transaction state."' INT TERM HUP

staged=$(mktemp "$FSTAB.stepanel-quota.XXXXXX")
python3 - "$FSTAB" "$staged" "$plan" <<'PY'
import sys
fstab, staged, plan = sys.argv[1], sys.argv[2], sys.argv[3]
changes = {}
for row in plan.splitlines():
    _, target, _, after = row.split('\t')
    changes[target] = after
out = []
for line in open(fstab).read().splitlines():
    fields = line.split()
    if fields and not fields[0].startswith('#') and len(fields) >= 4 and fields[1] in changes:
        fields[3] = changes[fields[1]]
        line = '\t'.join(fields)
    out.append(line)
with open(staged, 'w') as handle:
    handle.write('\n'.join(out) + '\n')
PY
chmod --reference="$FSTAB" -- "$staged"
chown --reference="$FSTAB" -- "$staged"
if ! findmnt --verify --tab-file "$staged" >/dev/null 2>&1; then
  rollback_quota_changes "The edited fstab did not verify; $FSTAB was not changed."
fi
quota_tx_write "$quota_tx_dir/fstab.sha256" "$(sha256sum -- "$staged" | awk '{print $1}')"
quota_tx_write "$quota_tx_dir/fstab.change-intent" yes
mv -f -- "$staged" "$FSTAB"
staged=
sync -f "$FSTAB" 2>/dev/null || sync

index=0
while IFS=$'\t' read -r _ target _ _; do
  fs_tx="$quota_tx_dir/$index"
  quota_tx_write "$fs_tx/remount-intent" yes
  if ! mount -o remount "$target"; then
    rollback_quota_changes "Remounting $target with quotas failed."
  fi
  quota_tx_write "$fs_tx/remounted" yes
  for type in u g; do
    if quota_type_active "$type" "$(<"$fs_tx/source")"; then
      quota_tx_write "$fs_tx/$type.pause-intent" yes
      quotaoff "-$type" "$target"
    fi
  done
  if [[ ! -e $target/aquota.user && ! -e $target/aquota.group ]]; then
    quotacheck -cugm "$target"
  else
    # Existing quota files may contain operator-defined limits. Refresh their
    # usage records without -c, and retain a durable copy for interruption
    # recovery if the check or later activation fails.
    quotacheck -ugm "$target"
  fi
  quota_tx_write "$fs_tx/quotachecked" yes
  for type in u g; do
    quota_tx_write "$fs_tx/$type.enable-intent" yes
    quotaon "-$type" "$target" 2>/dev/null || true # verify the actual state below
    if quota_type_active "$type" "$(<"$fs_tx/source")"; then
      quota_tx_write "$fs_tx/$type.enabled" yes
    else
      rollback_quota_changes "Could not enable $type quotas on $target."
    fi
  done
  index=$((index + 1))
done <<<"$plan"

if quota_ready; then
  trap - ERR
  trap - INT TERM HUP
  rm -rf -- "$quota_tx_dir"
  sync -f "$quota_tx_root" 2>/dev/null || sync
  echo "Disk quotas: ready. User quotas are enforced on /var/www and /home. (fstab backup: $backup)"
  echo 'Git deployments additionally need project quotas, which ext4 can only add offline; the installer explains this and everything else works without them.'
  exit 0
fi
for path in "${paths[@]}"; do
  stepanel_user_quota_active "$path" || true # best-effort: print why for the operator
done
rollback_quota_changes 'Quotas were configured but do not verify.'
