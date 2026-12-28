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

build=$(step_line 'Build the release artifacts once')
evidence=$(step_line 'Generate exact-source release evidence')
sbom=$(step_line 'Generate SBOM')
verify=$(step_line 'Verify the exact artifacts to be uploaded')
attest=$(step_line 'Attest exact release artifacts')
draft=$(step_line 'Upload verified artifacts to a draft release')
remote_verify=$(step_line 'Verify the draft release contains byte-identical verified assets')
container=$(step_line 'Build and publish the versioned multi-architecture container')
promote=$(step_line 'Promote the verified draft release')

if ! (( build < evidence && evidence < sbom && sbom < verify &&
        verify < attest && attest < draft && draft < remote_verify &&
        remote_verify < container && container < promote )); then
  echo 'release build, verification, draft upload, remote verification, and promotion are out of order' >&2
  exit 1
fi
[[ $(grep -Fc 'args: release --skip=publish --clean' "$workflow") == 1 ]] || {
  echo 'release artifacts must be built exactly once before publication' >&2
  exit 1
}
if grep -Eq 'args: release --clean' "$workflow"; then
  echo 'release workflow must not rebuild artifacts while publishing' >&2
  exit 1
fi
grep -Fq 'draft: true' "$workflow"
grep -Fq 'overwrite_files: true' "$workflow"
grep -Fq 'gh release edit "$RELEASE_TAG" --draft=false' "$workflow"
grep -Fq 'scripts/check-release-channel.sh' "$workflow"

echo 'single-build draft release publication contract passed'
