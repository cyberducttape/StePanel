#!/usr/bin/env bash
set -euo pipefail

tag=${1:?usage: check-release-channel.sh TAG}
if [[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+-beta\.[0-9]+$ ]]; then
  printf 'Release channel: beta (%s)\n' "$tag"
  exit 0
fi
[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || {
  echo 'release tags must be vMAJOR.MINOR.PATCH or vMAJOR.MINOR.PATCH-beta.N' >&2
  exit 1
}

if ! grep -Eq '^Production is \*\*GO\*\*\.' docs/V1_PRODUCTION_GATES.md; then
  echo 'stable release is blocked: docs/V1_PRODUCTION_GATES.md does not declare production GO' >&2
  echo 'publish a versioned -beta.N tag until all required production gates close' >&2
  exit 1
fi
printf 'Release channel: stable (%s); authoritative production gates report GO\n' "$tag"
