#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/apt-update.sh
. "$root/deploy/lib/apt-update.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
bin="$work/bin"
mkdir -p "$bin"
cat > "$bin/apt-get" <<'STUB'
#!/usr/bin/env bash
count=0
[[ ! -f $APT_UPDATE_CALLS ]] || count=$(<"$APT_UPDATE_CALLS")
count=$((count + 1))
printf '%s\n' "$count" > "$APT_UPDATE_CALLS"
printf '%s\n' "$*" >> "$APT_UPDATE_ARGS"
if (( count <= ${APT_UPDATE_FAILS:-0} )); then exit 42; fi
STUB
cat > "$bin/sleep" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$APT_UPDATE_SLEEPS"
STUB
chmod 0755 "$bin/apt-get" "$bin/sleep"
export PATH="$bin:$PATH" APT_UPDATE_CALLS="$work/calls" \
  APT_UPDATE_ARGS="$work/args" APT_UPDATE_SLEEPS="$work/sleeps"

APT_UPDATE_FAILS=2 stepanel_apt_update --
[[ $(<"$APT_UPDATE_CALLS") == 3 ]] || { echo 'APT metadata update did not retry to success' >&2; exit 1; }
grep -Fq -- '-o APT::Update::Error-Mode=any -o Acquire::Retries=3 -q update' "$APT_UPDATE_ARGS" || {
  echo 'APT metadata update omitted strict repository handling or bounded retries' >&2
  exit 1
}
[[ $(wc -l < "$APT_UPDATE_SLEEPS") == 2 ]] || { echo 'APT metadata retry delays were not bounded' >&2; exit 1; }

: > "$APT_UPDATE_CALLS"
: > "$APT_UPDATE_ARGS"
: > "$APT_UPDATE_SLEEPS"
status=0
APT_UPDATE_FAILS=9 stepanel_apt_update -- >"$work/failure.out" 2>&1 || status=$?
[[ $status != 0 && $(<"$APT_UPDATE_CALLS") == 4 ]] || { echo 'persistent APT metadata failure did not stop after four attempts' >&2; exit 1; }
grep -Fq 'after four attempts' "$work/failure.out" || { echo 'persistent APT failure lacked actionable diagnostics' >&2; exit 1; }

grep -Fq 'stepanel_apt_update -- || exit 1' "$root/scripts/bootstrap-root-user.sh" || {
  echo 'root-user bootstrap is not using the strict APT update helper' >&2
  exit 1
}
echo 'APT metadata updates reject partial repository failures and retry four times at most'
