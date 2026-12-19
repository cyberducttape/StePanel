#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-apt.sh
. "$root/deploy/lib/install-apt.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
bin="$work/bin"
mkdir -p "$bin"
cat > "$bin/apt-get" <<'EOF'
#!/usr/bin/env bash
count=0
[[ ! -f $APT_CALLS ]] || count=$(<"$APT_CALLS")
count=$((count + 1))
printf '%s\n' "$count" > "$APT_CALLS"
printf '%s\n' "$*" >> "$APT_ARGUMENTS"
case ${APT_MODE:-success} in
  transient-lock)
    if (( count < 3 )); then
      echo "E: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 123 (unattended-upgr)"
      echo 'E: Unable to acquire the dpkg frontend lock'
      exit 100
    fi
    ;;
  permanent-lock)
    echo 'E: Unable to acquire the dpkg frontend lock'
    exit 100
    ;;
  failure)
    echo 'E: Unable to locate package injected-missing-package'
    exit 42
    ;;
esac
echo 'APT package installation completed'
EOF
cat > "$bin/sleep" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
chmod 0755 "$bin/apt-get" "$bin/sleep"
fail() { echo "APT install retry contract: $*" >&2; exit 1; }

export PATH="$bin:$PATH" TMPDIR="$work"
export APT_CALLS="$work/calls" APT_ARGUMENTS="$work/arguments"
APT_MODE=transient-lock install_apt_packages php-fpm apache2 >"$work/success.log" 2>&1 || fail 'transient lock was not retried to success'
[[ $(<"$APT_CALLS") == 3 ]] || fail 'expected exactly two retries after lock contention'
grep -q 'DPkg::Lock::Timeout=5 install -y php-fpm apache2' "$APT_ARGUMENTS" || fail 'package arguments or lock timeout were lost'
grep -q 'retrying in 10 seconds (attempt 2 of 20)' "$work/success.log" || fail 'lock retry was not reported'
grep -q 'APT package installation completed' "$work/success.log" || fail 'successful package output was omitted'
[[ -z $(find "$work" -maxdepth 1 -name 'stepanel-apt-install.*' -print -quit) ]] || fail 'successful attempt left its diagnostic file behind'

printf '0\n' > "$APT_CALLS"
: > "$APT_ARGUMENTS"
status=0
APT_MODE=failure install_apt_packages injected-missing-package >"$work/failure.log" 2>&1 || status=$?
[[ $status == 42 && $(<"$APT_CALLS") == 1 ]] || fail 'non-lock package failure was retried or returned the wrong status'
grep -q 'injected-missing-package' "$work/failure.log" || fail 'package manager diagnostic was lost'

printf '0\n' > "$APT_CALLS"
status=0
APT_MODE=permanent-lock install_apt_packages injected-package >"$work/exhausted.log" 2>&1 || status=$?
[[ $status == 100 && $(<"$APT_CALLS") == 20 ]] || fail 'permanent lock did not stop after the bounded retry count'
grep -q 'wait for it to finish, then rerun the installer' "$work/exhausted.log" || fail 'exhausted lock retries omitted actionable guidance'
[[ -z $(find "$work" -maxdepth 1 -name 'stepanel-apt-install.*' -print -quit) ]] || fail 'failed attempts left a diagnostic file behind'

echo 'APT installs retry transient dpkg locks, fail immediately on package errors, and stop after a bounded wait'
