#!/usr/bin/env bash
set -euo pipefail

workflow=.github/workflows/release.yml
line_of() {
  local line
  line=$(grep -nF "$1" "$workflow" | head -n 1 | cut -d: -f1 || true)
  [[ -n $line ]] || { echo "release workflow is missing: $1" >&2; return 1; }
  printf '%s\n' "$line"
}
step_line() {
  local line
  line=$(grep -nFx "      - name: $1" "$workflow" | cut -d: -f1 || true)
  [[ -n $line ]] || { echo "release workflow is missing step: $1" >&2; return 1; }
  printf '%s\n' "$line"
}

download=$(step_line 'Download the exact artifact set install-tested by the prerequisite job')
evidence=$(step_line 'Generate exact-source release evidence')
sbom=$(step_line 'Generate SBOM')
verify=$(step_line 'Verify the exact artifacts to be uploaded')
attest=$(step_line 'Attest exact release artifacts')
draft=$(step_line 'Upload verified artifacts to a draft release')
remote_verify=$(step_line 'Verify the draft release contains byte-identical verified assets')
container=$(step_line 'Build and publish the versioned multi-architecture container')
promote=$(step_line 'Promote the verified draft release')

if ! (( download < evidence && evidence < sbom && sbom < verify &&
        verify < attest && attest < draft && draft < remote_verify &&
        remote_verify < container && container < promote )); then
  echo 'release build, verification, draft upload, remote verification, and promotion are out of order' >&2
  exit 1
fi
if grep -Fq 'goreleaser/goreleaser-action' "$workflow"; then
  echo 'release publication must consume the exact artifact set already install-tested' >&2
  exit 1
fi
smoke_upload=$(grep -nFx '      - name: Retain the exact install-tested release artifacts' .github/workflows/install-smoke.yml | cut -d: -f1)
smoke_upload_action=$(grep -nF 'name: stepanel-release-input-${{ github.sha }}' .github/workflows/install-smoke.yml | cut -d: -f1)
if [[ -z $smoke_upload || -z $smoke_upload_action || $smoke_upload_action -le $smoke_upload ]] ||
   ! grep -Fq 'name: stepanel-release-input-${{ github.sha }}' "$workflow" ||
   ! grep -Fq 'release --skip=publish --clean' .github/workflows/install-smoke.yml; then
  echo 'release must promote the exact archive and checksum that passed install smoke' >&2
  exit 1
fi
grep -Fq 'draft: true' "$workflow"
grep -Fq 'overwrite_files: true' "$workflow"
# Drafts are not reachable through releases/tags/{tag}: verification and
# promotion must address the exact draft the upload step created, by id.
grep -Fq '        id: draft' "$workflow"
[[ $(grep -cF 'RELEASE_ID: ${{ steps.draft.outputs.id }}' "$workflow") == 2 ]] || {
  echo 'draft verification and promotion must both use the uploaded release id' >&2
  exit 1
}
grep -Fq 'scripts/verify-draft-release-assets.sh dist/ "$RELEASE_TAG" "$RELEASE_ID"' "$workflow"
grep -Fq 'gh api -X PATCH "repos/$GITHUB_REPOSITORY/releases/$RELEASE_ID" -F draft=false' "$workflow"
if grep -Fq 'gh release edit "$RELEASE_TAG"' "$workflow"; then
  echo 'release promotion must not resolve the draft by tag' >&2
  exit 1
fi
grep -Fq 'scripts/check-release-channel.sh' "$workflow"

echo 'install-tested single-build draft release publication contract passed'
