#!/usr/bin/env bash
# Drive scripts/enable-quotas.sh with stubbed system commands on two
# filesystems: success, a quotacheck failure on the second filesystem, and a
# final verification failure. A failure must undo every fstab, mount, quota
# file and quota change made so far.
set -Eeuo pipefail
ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
fail() { echo "enable-quotas test: $*" >&2; exit 1; }

mkdir -p "$tmp/bin"
cat >"$tmp/bin/findmnt" <<'STUB'
#!/usr/bin/env bash
[[ $1 == --verify ]] && exit 0
field=$2 path=$4
case $path in
  "$Q_WWW"*|/var*) name=www target=$Q_WWW ;;
  *) name=home target=$Q_HOME ;;
esac
case $field in
  TARGET) echo "$target" ;;
  FSTYPE) echo ext4 ;;
  SOURCE) echo "/dev/$name" ;;
  OPTIONS) cat "$Q_STATE/opts.$name" ;;
esac
STUB
cat >"$tmp/bin/mount" <<'STUB'
#!/usr/bin/env bash
target=$3; name=$(basename "$target")
if [[ ${Q_FAIL_REMOUNT:-} == "$name" && ! -e $Q_STATE/failed.remount.$name ]]; then
  : >"$Q_STATE/failed.remount.$name"
  exit 32
fi
awk -v t="$target" '$2 == t { print $4 }' "$STEPANEL_QUOTA_FSTAB" >"$Q_STATE/opts.$name"
STUB
cat >"$tmp/bin/quotacheck" <<'STUB'
#!/usr/bin/env bash
target=$2; name=$(basename "$target")
[[ ${Q_FAIL_QUOTACHECK:-} != "$name" ]] || exit 1
touch "$target/aquota.user" "$target/aquota.group"
STUB
cat >"$tmp/bin/quotaon" <<'STUB'
#!/usr/bin/env bash
if [[ $1 == -p ]]; then
  type=${2#-}; name=$(basename "$3")
  state=off; [[ -e $Q_STATE/on.$type.$name ]] && state=on
  [[ $type != u ]] || type=user; [[ $type != g ]] || type=group
  echo "$type quota on /x ($3) is $state"
  exit 0
fi
type=${1#-}; name=$(basename "$2")
[[ ${Q_VERIFY_FAIL:-} == 1 ]] || touch "$Q_STATE/on.$type.$name"
exit 0
STUB
cat >"$tmp/bin/quotaoff" <<'STUB'
#!/usr/bin/env bash
rm -f "$Q_STATE/on.${1#-}.$(basename "$2")"
STUB
printf '#!/usr/bin/env bash\necho "$*" >>"$Q_STATE/packages"\n' >"$tmp/bin/apt-get"
printf '#!/usr/bin/env bash\nexit 0\n' >"$tmp/bin/modprobe"
chmod +x "$tmp/bin"/*

run_case() {
  local label=$1; shift
  local dir="$tmp/$label"
  mkdir -p "$dir/state" "$dir/www" "$dir/home"
  printf '# test fstab\n/dev/www %s ext4 defaults 0 1\n/dev/home %s ext4 rw,noatime 0 2\n' "$dir/www" "$dir/home" >"$dir/fstab"
  cp "$dir/fstab" "$dir/fstab.orig"
  echo 'rw,relatime' >"$dir/state/opts.www"
  echo 'rw,noatime' >"$dir/state/opts.home"
  [[ " $* " != *'Q_INITIAL_GROUP_ON=www'* ]] || touch "$dir/state/on.g.www"
  set +e
  env PATH="$tmp/bin:$PATH" STEPANEL_QUOTA_TEST_ROOT=1 STEPANEL_QUOTA_FSTAB="$dir/fstab" STEPANEL_QUOTA_STATE_DIR="$dir/transactions" STEPANEL_QUOTA_LOCK_FILE="$dir/quota.lock" \
    Q_STATE="$dir/state" Q_WWW="$dir/www" Q_HOME="$dir/home" "$@" \
    bash "$ROOT_DIR/scripts/enable-quotas.sh" --yes >"$dir/out" 2>&1
  echo $? >"$dir/rc"
  set -e
}

assert_rolled_back() {
  local dir="$tmp/$1"
  [[ $(cat "$dir/rc") == 1 ]] || fail "$1: expected exit 1, got $(cat "$dir/rc"): $(cat "$dir/out")"
  cmp -s "$dir/fstab" "$dir/fstab.orig" || fail "$1: fstab was not restored"
  [[ ! -e $dir/state/on.u.www && ! -e $dir/state/on.u.home && ! -e $dir/state/on.g.www && ! -e $dir/state/on.g.home ]] || fail "$1: quotas left on"
  [[ -z $(find "$dir/www" "$dir/home" -name 'aquota.*') ]] || fail "$1: quota files left behind"
  grep -q usrquota "$dir/state/opts.www" "$dir/state/opts.home" && fail "$1: a filesystem kept quota mount options"
  grep -Fq 'were left in place' "$dir/out" || fail "$1: did not say the packages stay installed"
  grep -Fq 'restored to its recorded pre-transaction state' "$dir/out" || fail "$1: did not confirm a full rollback: $(cat "$dir/out")"
  [[ -z $(find "$dir" -maxdepth 1 -name 'fstab.stepanel-quota.*' ! -name 'fstab.stepanel-quota-*') ]] || fail "$1: staged fstab left behind"
}

run_case success
[[ $(cat "$tmp/success/rc") == 0 ]] || fail "success: $(cat "$tmp/success/out")"
grep -q 'usrquota,grpquota' "$tmp/success/fstab" || fail 'success: fstab not updated'
[[ -e $tmp/success/state/on.u.www && -e $tmp/success/state/on.u.home ]] || fail 'success: user quotas not on'

run_case second-quotacheck Q_FAIL_QUOTACHECK=home
assert_rolled_back second-quotacheck

run_case second-remount Q_FAIL_REMOUNT=home
assert_rolled_back second-remount

run_case verify Q_VERIFY_FAIL=1
assert_rolled_back verify
grep -Fq 'Could not enable u quotas' "$tmp/verify/out" || fail "verify: reason missing: $(cat "$tmp/verify/out")"

# A rollback must restore each quota type independently. Existing group quota
# enforcement is not ours to disable while user quota setup fails.
run_case existing-group Q_INITIAL_GROUP_ON=www Q_FAIL_QUOTACHECK=home
[[ $(cat "$tmp/existing-group/rc") == 1 ]] || fail 'existing-group: expected setup failure'
[[ -e $tmp/existing-group/state/on.g.www ]] || fail 'existing-group: rollback disabled pre-existing group quotas'
[[ ! -e $tmp/existing-group/state/on.u.www && ! -e $tmp/existing-group/state/on.u.home ]] || fail 'existing-group: rollback left new user quotas active'

echo 'quota setup rollback tests passed'
