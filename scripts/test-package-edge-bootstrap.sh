#!/usr/bin/env bash
set -Eeuo pipefail

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
fixture="$tmp/repository"
mkdir -p "$fixture/scripts" "$tmp/dist"
cp -- "$repo/scripts/package-edge-bootstrap.sh" "$fixture/scripts/"
cp -- "$repo/scripts/get-stepanel.sh" "$fixture/scripts/"
git -C "$fixture" init -q
git -C "$fixture" -c user.name=test -c user.email=test@example.invalid add scripts
git -C "$fixture" -c user.name=test -c user.email=test@example.invalid commit -q -m 'bootstrap fixture'
commit=$(git -C "$fixture" rev-parse HEAD)

bash "$fixture/scripts/package-edge-bootstrap.sh" "$tmp/dist"
archive="$tmp/dist/stepanel-bootstrap-$commit.tar.gz"
[[ -f $archive && -f $archive.sha256 ]] || { echo 'bootstrap package or checksum missing' >&2; exit 1; }
(cd "$tmp/dist" && sha256sum --status -c "$archive.sha256")
first_digest=$(sha256sum "$archive" | cut -d' ' -f1)
mapfile -t members < <(tar -tzf "$archive")
[[ ${#members[@]} == 2 && ${members[0]} == commit.txt && ${members[1]} == scripts/get-stepanel.sh ]] || {
  echo "unexpected bootstrap archive contents: ${members[*]}" >&2
  exit 1
}
[[ $(tar -xOf "$archive" commit.txt) == "commit=$commit" ]] || { echo 'bootstrap archive commit does not match its filename' >&2; exit 1; }
tar -xOf "$archive" scripts/get-stepanel.sh | bash -n
bash "$fixture/scripts/package-edge-bootstrap.sh" "$tmp/dist"
[[ $(sha256sum "$archive" | cut -d' ' -f1) == "$first_digest" ]] || {
  echo 'identical bootstrap sources produced different archives' >&2
  exit 1
}

printf 'uncommitted\n' >> "$fixture/scripts/get-stepanel.sh"
if bash "$fixture/scripts/package-edge-bootstrap.sh" "$tmp/dist" >/dev/null 2>&1; then
  echo 'dirty source tree was packaged as a verified bootstrap' >&2
  exit 1
fi

echo 'versioned Edge bootstrap archive is deterministic in contents, source-bound, checksummed, and refuses dirty trees'
