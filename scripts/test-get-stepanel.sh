#!/usr/bin/env bash
set -Eeuo pipefail

# Exercises the one-command bootstrap (scripts/get-stepanel.sh) with stub
# git, sudo, and package managers. It never touches the real host.
ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
get="$ROOT_DIR/scripts/get-stepanel.sh"

# A failed root-only account bootstrap must not leave its downloaded temporary
# checkout consuming space on the host.
grep -Fq "trap 'rm -rf -- \"\$bootstrap_dir\"' EXIT" "$get"
grep -Fq 'trap - EXIT' "$get"

if (( EUID == 0 )); then
  echo 'skipping get-stepanel test as root: the non-root paths are the ones under test'
  exit 0
fi

# A PATH holding only the tools the script itself needs, so the package
# check sees rclone and friends as missing.
base="$tmp/base"
mkdir -p "$base"
for tool in bash env grep cut tr mktemp rm cat dirname uname id getent printf sed mkdir chmod; do
  resolved=$(command -v "$tool") || continue
  [[ $resolved == /* ]] || continue
  ln -s "$resolved" "$base/$tool"
done

stubs="$tmp/stubs"
mkdir -p "$stubs"
cat > "$stubs/git" <<'GIT'
#!/usr/bin/env bash
printf 'git %s\n' "$*" >> "$GET_TEST_LOG"
if [[ $1 == clone ]]; then
  dir=${!#}
  mkdir -p "$dir/.git" "$dir/scripts"
  printf 'module github.com/cyberducttape/StePanel\n' > "$dir/go.mod"
  printf '#!/usr/bin/env bash\nprintf "install-guided %%s\\n" "$*" >> "$GET_TEST_LOG"\n' > "$dir/scripts/install-guided.sh"
  printf '#!/usr/bin/env bash\nprintf "evaluate-local\\n" >> "$GET_TEST_LOG"\n' > "$dir/scripts/evaluate-local.sh"
  printf '#!/usr/bin/env bash\nprintf "enable-quotas %%s\\n" "$*" >> "$GET_TEST_LOG"\n[[ ${1:-} != --check || ${QUOTAS_READY:-0} == 1 ]]\n' > "$dir/scripts/enable-quotas.sh"
  chmod 0755 "$dir/scripts/install-guided.sh" "$dir/scripts/evaluate-local.sh" "$dir/scripts/enable-quotas.sh"
  exit 0
fi
if [[ $1 == -C && $3 == status ]]; then
  [[ -f $2/DIRTY ]] && echo ' M go.mod'
  exit 0
fi
exit 0
GIT
cat > "$stubs/sudo" <<'SUDO'
#!/usr/bin/env bash
printf 'sudo %s\n' "$*" >> "$GET_TEST_LOG"
exec "$@"
SUDO
for manager in apt-get dnf; do
  cat > "$stubs/$manager" <<MANAGER
#!/usr/bin/env bash
printf '$manager %s\n' "\$*" >> "\$GET_TEST_LOG"
MANAGER
done
chmod 0755 "$stubs"/*

ubuntu="$tmp/os-ubuntu"
printf 'ID=ubuntu\nID_LIKE=debian\nVERSION_ID="24.04"\n' > "$ubuntu"
rocky="$tmp/os-rocky"
printf 'ID="rocky"\nID_LIKE="rhel centos fedora"\nVERSION_ID="9.4"\n' > "$rocky"
arch="$tmp/os-arch"
printf 'ID=arch\n' > "$arch"

run_get() {
  local log=$1 os=$2
  shift 2
  : > "$log"
  HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" \
    STEPANEL_GET_OS_RELEASE="$os" STEPANEL_GET_TTY=/dev/null \
    bash "$get" "$@"
}
mkdir -p "$tmp/home"

# Dry-run uses an existing user-level checkout path without installing host
# packages, then runs the guided host-plan preview.
log="$tmp/install.log"
out=$(run_get "$log" "$ubuntu" --dry-run 2>&1)
if grep -Eq 'apt-get -q (update|install)|dnf -q install' "$log"; then
  echo '--dry-run invoked a package manager' >&2
  exit 1
fi
grep -Fq "git clone --quiet --depth 1 --branch main https://github.com/cyberducttape/StePanel.git $tmp/home/StePanel" "$log"
grep -Fxq 'install-guided --dry-run' "$log"
# --dry-run only checks quotas; it never offers to change the host.
grep -Fxq 'enable-quotas --check' "$log"
! grep -Fxq 'enable-quotas ' "$log"
grep -Fq 'Starting the guided installer' <<<"$out"
grep -Fq -- '--dry-run skips package installation' <<<"$out"
grep -Fq 'Ubuntu 24.04' <<<"$out" && { echo 'recommended host was warned about' >&2; exit 1; }
grep -Fq '(( dry_run == 0 )) || fail "--dry-run needs an existing sudo account.' "$get"

# Rerun: a clean checkout is fast-forwarded, not recloned.
out=$(run_get "$log" "$ubuntu" 2>&1)
grep -Fq 'sudo env DEBIAN_FRONTEND=noninteractive apt-get -q install -y git curl tar coreutils python3 util-linux iproute2 sudo rclone' "$log"
grep -Fq "git -C $tmp/home/StePanel pull --ff-only --quiet" "$log"
! grep -Fq 'git clone' "$log"
grep -Fxq 'install-guided ' "$log"
# Missing quotas are offered before the installer starts.
grep -Fxq 'enable-quotas ' "$log"
[[ $(grep -n 'enable-quotas \|install-guided' "$log" | head -1) == *enable-quotas* ]]
# A staging-only bootstrap must not install rclone just to get through setup.
out=$(run_get "$log" "$ubuntu" --staging-only 2>&1)
! grep -Eq 'apt-get -q install.*rclone|dnf -q install.*rclone' "$log"
grep -Fxq 'install-guided --staging-only' "$log"
grep -Fq 'STAGING ONLY' <<<"$out"
# Ready quotas are left alone.
out=$(QUOTAS_READY=1 run_get "$log" "$ubuntu" 2>&1)
grep -Fxq 'enable-quotas --check' "$log"
! grep -Fxq 'enable-quotas ' "$log"

# A checkout with local changes is used untouched.
touch "$tmp/home/StePanel/DIRTY"
out=$(run_get "$log" "$ubuntu" 2>&1)
! grep -Fq 'pull' "$log"
grep -Fq 'it has local changes, so it was not updated' <<<"$out"
rm -f "$tmp/home/StePanel/DIRTY"

# RHEL family uses dnf and is told about the recommended host.
out=$(run_get "$log" "$rocky" --dir "$tmp/rocky-checkout" 2>&1)
grep -Fq 'sudo dnf -q install -y git curl tar coreutils python3 util-linux iproute sudo rclone' "$log"
grep -Fq "$tmp/rocky-checkout" "$log"
grep -Fq 'recommended, best-tested choice is Ubuntu 24.04' <<<"$out"

# Preview: no package installation and the loopback preview launcher.
out=$(run_get "$log" "$ubuntu" --preview --dir "$tmp/preview" 2>&1)
grep -Fxq 'evaluate-local' "$log"
! grep -Eq '^(sudo|apt-get|dnf) ' "$log"

# Refusals: unknown distribution, a foreign directory, mixed options, no tty.
if out=$(run_get "$log" "$arch" 2>&1); then echo 'unsupported distribution accepted' >&2; exit 1; fi
grep -Fq 'Unsupported distribution: arch' <<<"$out"
mkdir -p "$tmp/foreign"
if out=$(run_get "$log" "$ubuntu" --dir "$tmp/foreign" 2>&1); then echo 'foreign directory accepted' >&2; exit 1; fi
grep -Fq 'is not a StePanel checkout' <<<"$out"
if out=$(run_get "$log" "$ubuntu" --preview --dry-run 2>&1); then echo 'mixed options accepted' >&2; exit 1; fi
grep -Fq 'cannot be combined' <<<"$out"
if out=$(run_get "$log" "$ubuntu" --bogus 2>&1); then echo 'unknown option accepted' >&2; exit 1; fi
grep -Fq 'usage: get-stepanel.sh' <<<"$out"
if out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" \
  STEPANEL_GET_TTY="$tmp/no-such-tty" bash "$get" 2>&1); then
  echo 'install without a terminal accepted' >&2
  exit 1
fi
grep -Fq 'needs a terminal' <<<"$out"

# The README and installation guide advertise the same command.
command_line='curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash'
grep -Fq "$command_line" "$ROOT_DIR/README.md"
grep -Fq "$command_line" "$ROOT_DIR/docs/INSTALLATION.md"
grep -Fq "$command_line" "$get"

echo 'one-command bootstrap contract passed'
