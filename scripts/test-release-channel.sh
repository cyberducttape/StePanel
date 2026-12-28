#!/usr/bin/env bash
set -euo pipefail

beta_output=$(bash scripts/check-release-channel.sh v0.9.0-beta.1)
grep -Fq 'Release channel: beta' <<< "$beta_output"
if bash scripts/check-release-channel.sh v0.9.0 >/dev/null 2>&1; then
  if ! grep -Eq '^Production is \*\*GO\*\*\.' docs/V1_PRODUCTION_GATES.md; then
    echo 'stable channel was allowed while the production record is NO-GO' >&2
    exit 1
  fi
else
  if grep -Eq '^Production is \*\*GO\*\*\.' docs/V1_PRODUCTION_GATES.md; then
    echo 'stable channel was blocked after the production record changed to GO' >&2
    exit 1
  fi
fi
if bash scripts/check-release-channel.sh v0.9.0-rc.1 >/dev/null 2>&1; then
  echo 'unsupported release channel suffix was accepted' >&2
  exit 1
fi
echo 'release channel gate contract passed'
