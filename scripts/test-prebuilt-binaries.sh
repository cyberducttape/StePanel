#!/usr/bin/env bash
set -Eeuo pipefail

# Contract for scripts/prebuilt-binaries.sh: pre-built binaries are used only
# for a clean checkout of the official repository, only when the download is
# complete, contains exactly the expected programs and was built from this
# exact commit; anything else falls back to a source build.
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
# shellcheck source=prebuilt-binaries.sh
. "$repo/scripts/prebuilt-binaries.sh"

checkout="$tmp/checkout"
git init -q "$checkout"
git -C "$checkout" -c user.name=t -c user.email=t@t commit -q --allow-empty -m init
printf 'tracked\n' > "$checkout/tracked"
git -C "$checkout" add tracked
git -C "$checkout" -c user.name=t -c user.email=t@t commit -q -m tracked
mkdir -p "$checkout/scripts"
cp "$repo/scripts/build-caddy.sh" "$checkout/scripts/build-caddy.sh"
git -C "$checkout" add scripts/build-caddy.sh
git -C "$checkout" -c user.name=t -c user.email=t@t commit -q -m 'pin Caddy build inputs'
git -C "$checkout" remote add origin https://github.com/cyberducttape/StePanel.git
commit=$(git -C "$checkout" rev-parse HEAD)
name="stepanel-edge-$commit-linux-amd64.tar.gz"

serve="$tmp/serve"
fake_bin="$tmp/bin"
mkdir -p "$serve" "$fake_bin"
cat > "$fake_bin/curl" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
printf '%s\n' "$*" >> "$CURL_LOG"
[[ " $* " == *" --proto =https "* ]] || { echo 'download did not restrict curl to HTTPS' >&2; exit 90; }
output= url=
while (($#)); do
  case $1 in -o) output=$2; shift 2 ;; *) url=$1; shift ;; esac
done
source_file="$SERVE_DIR/${url##*/}"
[[ -f $source_file ]] || exit 22
cp -- "$source_file" "$output"
SH
chmod 0755 "$fake_bin/curl"
cat > "$fake_bin/gh" <<'SH'
#!/usr/bin/env bash
[[ ${1:-} == attestation && ${2:-} == verify && -n ${3:-} && ${4:-} == --repo && ${5:-} == cyberducttape/StePanel && ${6:-} == --cert-identity && ${8:-} == --source-ref && ${9:-} == refs/heads/main ]] || exit 2
[[ ${GH_ATTESTATION_FAIL:-0} != 1 ]]
SH
chmod 0755 "$fake_bin/gh"
export SERVE_DIR="$serve" CURL_LOG="$tmp/curl.log" PATH="$fake_bin:$PATH"

# make_bundle REVISION MODIFIED [EXTRA]: stand-in programs carrying Go's
# build-information lines, packed like package-edge-binaries.sh.
make_bundle() {
  local revision=$1 modified=$2 extra=${3:-} stage="$tmp/stage" program
  rm -rf -- "$stage" "${serve:?}"/*
  mkdir -p "$stage"
  for program in stepanel stepanel-root stepanelctl caddy; do
    if [[ $program == caddy ]]; then
      local caddy_version cache_module otter_module
      caddy_version=$(sed -n 's/^caddy_version=//p' "$checkout/scripts/build-caddy.sh" | head -n 1)
      cache_module=$(sed -n 's/^cache_module=//p' "$checkout/scripts/build-caddy.sh" | head -n 1)
      otter_module=$(sed -n 's/^otter_module=//p' "$checkout/scripts/build-caddy.sh" | head -n 1)
      cat > "$stage/$program" <<CADDY
#!/bin/sh
# ${cache_module//@/ } ${otter_module//@/ }
case \${1:-} in
  version) echo '$caddy_version test-build' ;;
  'list-modules') echo '${cache_module%@*} ${otter_module%@*}' ;;
  *) exit 1 ;;
esac
CADDY
    else
      printf '#!/bin/sh\n# build\tvcs.revision=%s\n# build\tvcs.modified=%s\necho %s\n' "$revision" "$modified" "$program" > "$stage/$program"
    fi
    chmod 0700 "$stage/$program"
  done
  local -a members=(stepanel stepanel-root stepanelctl caddy)
  case $extra in
    link) ln -s /etc/passwd "$stage/extra"; members+=(extra) ;;
    file) printf 'x\n' > "$stage/extra"; members+=(extra) ;;
  esac
  tar --owner=0 --group=0 -C "$stage" -czf "$serve/$name" "${members[@]}"
  (cd "$serve" && sha256sum -- "$name" > "$name.sha256")
}

fetch() {
  rm -rf -- "$tmp/dest"
  mkdir -p "$tmp/dest"
  : > "$CURL_LOG"
  stepanel_fetch_prebuilt "$checkout" "$tmp/dest" amd64 > "$tmp/out" 2>&1
}
expect_fallback() {
  local label=$1 message=$2
  if fetch; then
    echo "$label: pre-built binaries were accepted" >&2
    cat "$tmp/out" >&2
    exit 1
  fi
  grep -Fq -- "$message" "$tmp/out" || { echo "$label: missing '$message' in:" >&2; cat "$tmp/out" >&2; exit 1; }
}

make_bundle "$commit" false
fetch || { cat "$tmp/out" >&2; echo 'a valid bundle was refused' >&2; exit 1; }
for program in stepanel stepanel-root stepanelctl caddy; do
  [[ -f $tmp/dest/$program && $(stat -c %a "$tmp/dest/$program") == 755 ]] || { echo "$program missing or not 0755" >&2; exit 1; }
done
[[ ! -e $tmp/dest/.download ]] || { echo 'download directory was left behind' >&2; exit 1; }
grep -Fq 'Pre-built binaries verified' "$tmp/out"
grep -Fq "https://github.com/cyberducttape/StePanel/releases/download/edge-builds/$name" "$CURL_LOG"

STEPANEL_BUILD_FROM_SOURCE=1 expect_fallback 'explicit source build' 'STEPANEL_BUILD_FROM_SOURCE=1'
[[ ! -s $CURL_LOG ]] || { echo 'an explicit source build still downloaded' >&2; exit 1; }

printf 'changed\n' > "$checkout/tracked"
expect_fallback 'local changes' 'has local changes'
git -C "$checkout" checkout -q -- tracked

git -C "$checkout" remote set-url origin https://github.com/someone/fork.git
expect_fallback 'fork' 'not from the official StePanel repository'
[[ ! -s $CURL_LOG ]] || { echo 'a fork checkout downloaded official binaries' >&2; exit 1; }
git -C "$checkout" remote set-url origin git@github.com:cyberducttape/StePanel.git

rm -f -- "$serve/$name"
expect_fallback 'not published' 'No pre-built binaries are available'

make_bundle "$commit" false
printf 'tampered' >> "$serve/$name"
expect_fallback 'checksum' 'failed its checksum'

make_bundle "$commit" false file
expect_fallback 'extra file' 'exactly the expected programs'
make_bundle "$commit" false link
expect_fallback 'symlink' 'exactly the expected programs'

make_bundle 0123456789abcdef0123456789abcdef01234567 false
expect_fallback 'other commit' 'does not report commit'
make_bundle "$commit" true
expect_fallback 'modified tree' 'does not report commit'

expect_unsupported() {
  rm -rf -- "$tmp/dest"; mkdir -p "$tmp/dest"
  ! stepanel_fetch_prebuilt "$checkout" "$tmp/dest" riscv64 >/dev/null 2>&1
}
expect_unsupported || { echo 'an unsupported architecture was accepted' >&2; exit 1; }
echo 'pre-built binary download contract passed'
