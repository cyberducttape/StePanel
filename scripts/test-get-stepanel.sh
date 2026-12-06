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
if [[ $1 == -C && $3 == remote && $4 == get-url ]]; then
  [[ ${WRONG_REMOTE:-0} == 1 ]] && echo https://github.com/other/StePanel.git || echo https://github.com/cyberducttape/StePanel.git
  exit 0
fi
if [[ $1 == -C && $3 == symbolic-ref ]]; then
  [[ ${WRONG_BRANCH:-0} == 1 ]] && echo other || echo main
  exit 0
fi
if [[ $1 == -C && $3 == rev-parse ]]; then
  echo origin/main
  exit 0
fi
if [[ $1 == -C && $3 == rev-list ]]; then
  [[ ${AHEAD_COMMITS:-0} == 1 ]] && echo '1 0' || echo '0 0'
  exit 0
fi
if [[ $1 == -C && $3 == status ]]; then
  [[ -f $2/DIRTY || ${DIRTY:-0} == 1 ]] && echo '?? unexpected-file'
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

# Pin the facts the read-only compatibility check inspects to a supported
# server, so the test does not depend on the machine running it.
mkdir -p "$tmp/systemd" "$tmp/root"
printf 'MemTotal:        2015000 kB\nSwapTotal:        1048576 kB\n' > "$tmp/meminfo"
export STEPANEL_GET_ARCH=x86_64 STEPANEL_GET_SYSTEMD_DIR="$tmp/systemd" STEPANEL_GET_VIRT=none \
  STEPANEL_GET_ROOT="$tmp/root" STEPANEL_GET_MEMINFO="$tmp/meminfo" STEPANEL_GET_FREE_KIB=20000000 \
  STEPANEL_GET_FSTYPE__var_www=ext4 STEPANEL_GET_FSTYPE__home=ext4

run_get() {
  local log=$1 os=$2
  shift 2
  : > "$log"
  HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" \
    STEPANEL_GET_OS_RELEASE="$os" STEPANEL_GET_TTY="$tmp/answers" \
    bash "$get" --edge "$@"
}
mkdir -p "$tmp/home"
printf 'yes\n' > "$tmp/answers"
log="$tmp/install.log"

# Stable is the default and must refuse before package, account, or checkout changes.
: > "$log"
if out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" bash "$get" 2>&1); then
  echo 'unsupported stable channel accepted' >&2; exit 1
fi
grep -Fq 'No supported stable release is published' <<<"$out"
[[ ! -s $log ]]
if out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" bash "$get" --stable 2>&1); then
  echo 'explicit unsupported stable channel accepted' >&2; exit 1
fi
[[ ! -s $log ]]

# Declining the bootstrap plan makes no package, account, or checkout changes.
printf 'no\n' > "$tmp/decline"
if out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/decline" bash "$get" --edge 2>&1); then
  echo 'declined bootstrap plan continued' >&2; exit 1
fi
! grep -Eq '^(sudo|apt-get|dnf|git clone)' "$log"
grep -Fq 'Bootstrap cancelled before package, account, quota, or checkout changes' <<<"$out"
printf 'yes\n' > "$tmp/answers"

# Dry-run uses an existing user-level checkout path without installing host
# packages, then runs the guided host-plan preview.
out=$(run_get "$log" "$ubuntu" --dry-run 2>&1)
if grep -Eq 'apt-get -q (update|install)|dnf -q install' "$log"; then
  echo '--dry-run invoked a package manager' >&2
  exit 1
fi
grep -Fq "git clone --quiet --depth 1 --single-branch --branch main https://github.com/cyberducttape/StePanel.git $tmp/home/StePanel" "$log"
grep -Fxq 'install-guided --dry-run' "$log"
# --dry-run only checks quotas; it never offers to change the host.
grep -Fxq 'enable-quotas --check' "$log"
! grep -Fxq 'enable-quotas ' "$log"
grep -Fq 'Starting the guided installer' <<<"$out"
grep -Fq -- 'System packages and bootstrap sudo account: no changes (--dry-run)' <<<"$out"
grep -Fq 'Ubuntu 24.04' <<<"$out" && { echo 'recommended host was warned about' >&2; exit 1; }
grep -Fq '(( dry_run == 0 )) || fail "--dry-run needs an existing sudo account.' "$get"

# Rerun: a clean checkout is fast-forwarded, not recloned.
out=$(run_get "$log" "$ubuntu" 2>&1)
grep -Fq 'sudo env DEBIAN_FRONTEND=noninteractive apt-get -q install -y git curl tar coreutils python3 util-linux iproute2 sudo rclone' "$log"
grep -Fq "git -C $tmp/home/StePanel pull --ff-only --quiet origin main" "$log"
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

# Dirty, wrong-origin, and wrong-branch checkouts are refused before pull.
touch "$tmp/home/StePanel/DIRTY"
if out=$(run_get "$log" "$ubuntu" 2>&1); then echo 'dirty checkout accepted' >&2; exit 1; fi
! grep -Fq 'pull' "$log"
grep -Fq 'tracked or untracked changes' <<<"$out"
rm -f "$tmp/home/StePanel/DIRTY"
if out=$(WRONG_REMOTE=1 run_get "$log" "$ubuntu" 2>&1); then echo 'wrong-origin checkout accepted' >&2; exit 1; fi
! grep -Fq 'pull' "$log"
grep -Fq 'different Git repository' <<<"$out"
if out=$(WRONG_BRANCH=1 run_get "$log" "$ubuntu" 2>&1); then echo 'wrong-branch checkout accepted' >&2; exit 1; fi
! grep -Fq 'pull' "$log"
grep -Fq 'but this install selected main' <<<"$out"
if out=$(AHEAD_COMMITS=1 run_get "$log" "$ubuntu" 2>&1); then echo 'ahead checkout accepted' >&2; exit 1; fi
! grep -Fq 'pull' "$log"
grep -Fq 'local commit(s) not in origin/main' <<<"$out"

# RHEL family uses dnf and is told about the recommended host.
out=$(run_get "$log" "$rocky" --dir "$tmp/rocky-checkout" 2>&1)
grep -Fq 'sudo dnf -q install -y git curl tar coreutils python3 util-linux iproute sudo rclone' "$log"
grep -Fq "$tmp/rocky-checkout" "$log"
grep -Fq 'recommended, best-tested choice is Ubuntu 24.04' <<<"$out"

# Preview: no package installation and the loopback preview launcher.
out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" bash "$get" --preview --dir "$tmp/preview" 2>&1)
grep -Fxq 'evaluate-local' "$log"
! grep -Eq '^(sudo|apt-get|dnf) ' "$log"

# Refusals: unknown distribution, a foreign directory, mixed options, no tty.
if out=$(run_get "$log" "$arch" 2>&1); then echo 'unsupported distribution accepted' >&2; exit 1; fi
grep -Fq 'Unsupported distribution: arch' <<<"$out"
mkdir -p "$tmp/foreign"
if out=$(run_get "$log" "$ubuntu" --dir "$tmp/foreign" 2>&1); then echo 'foreign directory accepted' >&2; exit 1; fi
grep -Fq 'not a supported StePanel Git checkout' <<<"$out"
if out=$(run_get "$log" "$ubuntu" --preview --dry-run 2>&1); then echo 'mixed options accepted' >&2; exit 1; fi
grep -Fq 'cannot be combined' <<<"$out"
if out=$(run_get "$log" "$ubuntu" --bogus 2>&1); then echo 'unknown option accepted' >&2; exit 1; fi
grep -Fq 'usage: get-stepanel.sh' <<<"$out"
if out=$(HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" \
  STEPANEL_GET_TTY="$tmp/no-such-tty" bash "$get" --edge 2>&1); then
  echo 'install without a terminal accepted' >&2
  exit 1
fi
grep -Fq 'needs a terminal' <<<"$out"

# The README and installation guide advertise the same command.
command_line='curl -fsSL https://raw.githubusercontent.com/cyberducttape/StePanel/main/scripts/get-stepanel.sh | bash'
grep -Fq "$command_line -s -- --edge --staging-only" "$ROOT_DIR/README.md"
grep -Fq "$command_line -s -- --edge --staging-only" "$ROOT_DIR/docs/INSTALLATION.md"
grep -Fq "$command_line -s -- --edge --staging-only" "$get"

# The compatibility check runs before the first change and refuses servers
# StePanel cannot run on, or that need preparing, without changing anything.
expect_refused() {
  local label=$1 message=$2; shift 2
  local out
  if out=$(env "$@" HOME="$tmp/home" PATH="$stubs:$base" GET_TEST_LOG="$log" STEPANEL_GET_OS_RELEASE="$ubuntu" STEPANEL_GET_TTY="$tmp/answers" bash "$get" --edge 2>&1 </dev/null); then
    echo "$label: incompatible server accepted" >&2; exit 1
  fi
  grep -Fq -- "$message" <<<"$out" || { echo "$label: missing '$message' in: $out" >&2; exit 1; }
  grep -Fq 'Nothing was changed' <<<"$out" || { echo "$label: did not say nothing changed" >&2; exit 1; }
  if grep -Eq '^(sudo|apt-get|dnf|git clone|enable-quotas|install-guided)' "$log"; then
    echo "$label: changed the host before refusing: $(cat "$log")" >&2; exit 1
  fi
  grep -Fq 'Continue with these bootstrap steps' <<<"$out" && { echo "$label: asked for the bootstrap plan before refusing" >&2; exit 1; }
  : > "$log"
}
: > "$log"
expect_refused container 'This is a lxc container' STEPANEL_GET_VIRT=lxc
expect_refused arch 'CPU architecture riscv64 is not supported' STEPANEL_GET_ARCH=riscv64
expect_refused systemd 'systemd is not running' STEPANEL_GET_SYSTEMD_DIR="$tmp/no-systemd"
mkdir -p "$tmp/root/usr/local/cpanel"
expect_refused panel 'Another hosting control panel is installed (/usr/local/cpanel)'
rm -rf "$tmp/root/usr/local/cpanel"
expect_refused filesystem '/home is on a btrfs filesystem' STEPANEL_GET_FSTYPE__home=btrfs
printf 'MemTotal:        1000000 kB\nSwapTotal:              0 kB\n' > "$tmp/lowmem"
expect_refused memory 'needs at least 2 GiB of RAM plus swap' STEPANEL_GET_MEMINFO="$tmp/lowmem"
expect_refused disk 'needs about 3 GiB free' STEPANEL_GET_FREE_KIB=1000000

# The bootstrap refuses a checkout with untracked files, so everything the
# guided installer builds into the checkout must be ignored, or rerunning the
# advertised command after a failed install would be refused.
guided="$ROOT_DIR/scripts/install-guided.sh"
read -r -a built <<<"$(sed -n 's/^publish_binaries=(\(.*\))$/\1/p' "$guided")"
(( ${#built[@]} >= 3 )) || { echo 'could not read the guided installer binaries' >&2; exit 1; }
built+=(caddy .caddy.ABC123 .stepanel.ABC123 .stepanel-guided.lock .stepanel-guided-publish stepanel-install.env)
for name in "${built[@]}"; do
  git -C "$ROOT_DIR" check-ignore -q --no-index -- "$name" || { echo "guided installer output $name is not ignored by .gitignore" >&2; exit 1; }
done

echo 'one-command bootstrap contract passed'
