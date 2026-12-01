#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
image="$tmp/missing.qcow2"

expect_point() {
  local point=$1 output status
  if output=$(DRILL_APP_POINT="$point" bash "$root/deploy/lab/local-kvm-certification.sh" "$image" "$tmp/run-$point" 2>&1); then
    echo "KVM certification unexpectedly accepted missing image for app point $point" >&2
    return 1
  else
    status=$?
  fi
  if (( status != 1 )) || [[ $output != *"guest image $image not found"* ]]; then
    echo "KVM certification rejected app point $point before image validation: $output" >&2
    return 1
  fi
}

for point in runtime-applied manifest-written proxy-applied committed; do
  expect_point "$point"
done

if output=$(DRILL_APP_POINT=unknown bash "$root/deploy/lab/local-kvm-certification.sh" "$image" "$tmp/invalid" 2>&1); then
  echo 'KVM certification accepted an unknown app rollback point' >&2
  exit 1
fi
if [[ $output != *'DRILL_APP_POINT must be'* ]]; then
  echo "KVM certification did not reject an unknown app rollback point clearly: $output" >&2
  exit 1
fi

echo 'App rollback KVM drill-point contract passed.'
