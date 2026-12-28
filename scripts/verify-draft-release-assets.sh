#!/usr/bin/env bash
set -euo pipefail

artifact_dir=${1:?usage: verify-draft-release-assets.sh DIST_DIR TAG}
tag=${2:?usage: verify-draft-release-assets.sh DIST_DIR TAG}
repo=${GITHUB_REPOSITORY:-cyberducttape/StePanel}
command -v gh >/dev/null || { echo 'GitHub CLI is required to verify uploaded draft assets' >&2; exit 1; }
command -v jq >/dev/null || { echo 'jq is required to verify uploaded draft release metadata' >&2; exit 1; }

shopt -s nullglob
artifacts=("$artifact_dir"/*.tar.gz "$artifact_dir"/SHA256SUMS "$artifact_dir"/SBOM.spdx.json "$artifact_dir"/RELEASE_EVIDENCE.md)
archives=("$artifact_dir"/*.tar.gz)
(( ${#archives[@]} > 0 )) || { echo 'no release archives were built' >&2; exit 1; }
[[ -f $artifact_dir/SHA256SUMS && -f $artifact_dir/SBOM.spdx.json && -f $artifact_dir/RELEASE_EVIDENCE.md ]] || {
  echo 'draft release is missing a required verified artifact' >&2
  exit 1
}

release=$(gh api "repos/$repo/releases/tags/$tag") || {
  echo "could not read draft release $tag after upload" >&2
  exit 1
}
jq -e --arg tag "$tag" '.tag_name == $tag and .draft == true' <<< "$release" >/dev/null || {
  echo "release $tag is missing or was not retained as a draft during verification" >&2
  exit 1
}

download_dir=$(mktemp -d)
trap 'rm -rf -- "${download_dir:?}"' EXIT
gh release download "$tag" --dir "$download_dir" \
  --pattern '*.tar.gz' --pattern SHA256SUMS \
  --pattern SBOM.spdx.json --pattern RELEASE_EVIDENCE.md
for local_file in "${artifacts[@]}"; do
  name=${local_file##*/}
  if [[ ! -f $download_dir/$name ]] || ! cmp -s -- "$local_file" "$download_dir/$name"; then
    echo "uploaded draft asset differs from the verified artifact: $name" >&2
    exit 1
  fi
done
echo "draft release $tag contains byte-identical verified archives, checksum, SBOM, and source evidence"
