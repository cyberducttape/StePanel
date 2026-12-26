#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
repo="$tmp/repo"
mkdir -p "$repo"
git -C "$repo" init -q
git -C "$repo" config user.name 'StePanel test'
git -C "$repo" config user.email 'stepanel-test@example.invalid'
printf 'original\n' > "$repo/tracked.txt"
printf 'remove me\n' > "$repo/deleted.txt"
git -C "$repo" add tracked.txt deleted.txt
git -C "$repo" commit -qm 'fixture base'

# A clean checkout is the normal CI case. Packaging must succeed without
# piping an empty diff to git apply.
clean_archive="$tmp/clean-source.tar.gz"
bash "$root/scripts/package-kvm-source.sh" "$repo" "$clean_archive"
mkdir "$tmp/clean-unpacked"
tar -xzf "$clean_archive" -C "$tmp/clean-unpacked"
[[ $(cat "$tmp/clean-unpacked/tracked.txt") == 'original' ]] || { echo 'clean KVM source archive did not preserve the committed file' >&2; exit 1; }
[[ -f $tmp/clean-unpacked/deleted.txt ]] || { echo 'clean KVM source archive omitted a committed file' >&2; exit 1; }

# The package must preserve tracked local edits, including deletion, while
# excluding arbitrary workspace state that is not in Git.
printf 'tracked edit\n' > "$repo/tracked.txt"
rm "$repo/deleted.txt"
mkdir -p "$repo/.cache" "$repo/.config"
printf 'host cache payload\n' > "$repo/.cache/private-cache"
printf 'host config payload\n' > "$repo/.config/private-config"
printf 'built executable\n' > "$tmp/stepanel"
chmod 0755 "$tmp/stepanel"

archive="$tmp/source.tar.gz"
bash "$root/scripts/package-kvm-source.sh" "$repo" "$archive" "$tmp/stepanel"
mkdir "$tmp/unpacked"
tar -xzf "$archive" -C "$tmp/unpacked"
[[ $(cat "$tmp/unpacked/tracked.txt") == 'tracked edit' ]] || { echo 'tracked edit was omitted from KVM source archive' >&2; exit 1; }
[[ ! -e $tmp/unpacked/deleted.txt ]] || { echo 'tracked deletion was omitted from KVM source archive' >&2; exit 1; }
[[ ! -e $tmp/unpacked/.cache/private-cache && ! -e $tmp/unpacked/.config/private-config ]] || { echo 'untracked host state leaked into KVM source archive' >&2; exit 1; }
[[ $(cat "$tmp/unpacked/stepanel") == 'built executable' && -x $tmp/unpacked/stepanel ]] || { echo 'generated executable was not preserved in KVM source archive' >&2; exit 1; }

echo 'KVM source archive includes tracked edits and generated binaries, excludes untracked host state'
