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
fstab_changed=0
remounted=()
quota_enabled=()
created_quota_files=()
restore_fstab() {
  cp -p -- "$backup" "$FSTAB.stepanel-restore" && mv -f -- "$FSTAB.stepanel-restore" "$FSTAB"
}

# Undo the changes made so far, newest first, and report plainly anything that
# could not be undone. The packages installed above stay installed.
rollback_quota_changes() {
  local reason=$1 index target file
  local -a outstanding=()
  trap - ERR
  set +e
  echo "$reason" >&2
  echo 'Undoing the quota changes made so far...' >&2
  [[ -z $staged ]] || rm -f -- "$staged"
  for (( index = ${#quota_enabled[@]} - 1; index >= 0; index-- )); do
    target=${quota_enabled[index]}
    quotaoff -ug "$target" >/dev/null 2>&1 # verified just below
    if stepanel_user_quota_active "$target" >/dev/null 2>&1; then
      outstanding+=("user quotas are still on for $target; turn them off with: quotaoff -ug $target")
    fi
  done
  for file in "${created_quota_files[@]}"; do
    rm -f -- "$file" || outstanding+=("could not remove the quota file $file")
  done
  if (( fstab_changed )); then
    if restore_fstab; then
      echo "Restored $FSTAB from $backup." >&2
    else
      outstanding+=("could not restore $FSTAB; copy $backup over it")
    fi
  fi
  for (( index = ${#remounted[@]} - 1; index >= 0; index-- )); do
    target=${remounted[index]}
    if ! mount -o remount "$target" >/dev/null 2>&1; then
      outstanding+=("could not remount $target; it keeps quota mount options until the next reboot")
    elif [[ $(findmnt -no OPTIONS -T "$target" 2>/dev/null) =~ (^|,)(usrquota|grpquota)(,|$) ]]; then
      outstanding+=("$target keeps its quota mount options until it is unmounted or the server reboots; $FSTAB no longer requests them")
    fi
  done
  echo "The installed packages (${packages[*]}) were left in place." >&2
  if (( ${#outstanding[@]} )); then
    echo 'Not undone; check these by hand:' >&2
    printf '  - %s\n' "${outstanding[@]}" >&2
  else
    echo "$FSTAB and the mounts are back to how they were before this run." >&2
  fi
  echo "See $DOCS. (fstab backup: $backup)" >&2
  exit 1
}
trap 'rollback_quota_changes "A quota setup step failed (line $LINENO)."' ERR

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
  rm -f -- "$staged"
  echo "The edited fstab did not verify; $FSTAB was not changed." >&2
  exit 1
fi
mv -f -- "$staged" "$FSTAB"
staged=
fstab_changed=1
sync -f "$FSTAB" 2>/dev/null || sync

while IFS=$'\t' read -r _ target _ _; do
  if ! mount -o remount "$target"; then
    rollback_quota_changes "Remounting $target with quotas failed."
  fi
  remounted+=("$target")
  for file in "$target/aquota.user" "$target/aquota.group"; do
    [[ -e $file ]] || created_quota_files+=("$file")
  done
  quotacheck -cugm "$target"
  quota_enabled+=("$target")
  quotaon -ug "$target" 2>/dev/null || true # best-effort: already on is fine; verified below
done <<<"$plan"

if quota_ready; then
  trap - ERR
  echo "Disk quotas: ready. User quotas are enforced on /var/www and /home. (fstab backup: $backup)"
  echo 'Git deployments additionally need project quotas, which ext4 can only add offline; the installer explains this and everything else works without them.'
  exit 0
fi
for path in "${paths[@]}"; do
  stepanel_user_quota_active "$path" || true # best-effort: print why for the operator
done
rollback_quota_changes 'Quotas were configured but do not verify.'
