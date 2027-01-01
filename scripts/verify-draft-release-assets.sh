#!/usr/bin/env bash
# Verify that the draft release created by this workflow run holds exactly the
# verified artifacts, byte for byte. The draft is addressed by the release id
# the upload step returned: GitHub's releases/tags/{tag} endpoint never returns
# a draft (a draft is not attached to its tag until published), and an id also
# cannot match a stale draft left behind by an earlier failed run.
set -euo pipefail

artifact_dir=${1:?usage: verify-draft-release-assets.sh DIST_DIR TAG RELEASE_ID}
tag=${2:?usage: verify-draft-release-assets.sh DIST_DIR TAG RELEASE_ID}
release_id=${3:?usage: verify-draft-release-assets.sh DIST_DIR TAG RELEASE_ID}
repo=${GITHUB_REPOSITORY:-cyberducttape/StePanel}
[[ $release_id =~ ^[1-9][0-9]*$ ]] || { echo "invalid draft release id: $release_id" >&2; exit 64; }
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

release=$(gh api "repos/$repo/releases/$release_id") || {
  echo "could not read draft release $release_id ($tag) after upload" >&2
  exit 1
}
jq -e --arg tag "$tag" '.tag_name == $tag and .draft == true' <<< "$release" >/dev/null || {
  echo "release $release_id is not the draft for $tag" >&2
  exit 1
}

# The draft must hold exactly the verified set: nothing missing, nothing extra.
expected=$(for local_file in "${artifacts[@]}"; do printf '%s\n' "${local_file##*/}"; done | sort)
uploaded=$(jq -r '.assets[].name' <<< "$release" | sort)
if [[ $uploaded != "$expected" ]]; then
  echo "draft release $tag assets do not match the verified artifact set" >&2
  diff <(printf '%s\n' "$expected") <(printf '%s\n' "$uploaded") >&2 || true
  exit 1
fi

download_dir=$(mktemp -d)
trap 'rm -rf -- "${download_dir:?}"' EXIT
for local_file in "${artifacts[@]}"; do
  name=${local_file##*/}
  asset_id=$(jq -r --arg name "$name" '.assets[] | select(.name == $name) | .id' <<< "$release")
  [[ $asset_id =~ ^[1-9][0-9]*$ ]] || { echo "draft asset $name has no unique id" >&2; exit 1; }
  gh api -H 'Accept: application/octet-stream' "repos/$repo/releases/assets/$asset_id" > "$download_dir/$name" || {
    echo "could not download draft asset $name" >&2
    exit 1
  }
  if ! cmp -s -- "$local_file" "$download_dir/$name"; then
    echo "uploaded draft asset differs from the verified artifact: $name" >&2
    exit 1
  fi
done
echo "draft release $tag contains byte-identical verified archives, checksum, SBOM, and source evidence"
