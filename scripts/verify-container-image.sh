#!/usr/bin/env bash
# Verify a pushed multi-architecture StePanel image by digest:
#   verify-container-image.sh REPOSITORY@sha256:DIGEST VERSION COMMIT
# Both platforms must exist, carry this source commit, and start. Needs docker
# with Buildx and, for the foreign architecture, QEMU. It publishes nothing.
set -Eeuo pipefail

(( $# == 3 )) || { echo 'usage: verify-container-image.sh REPOSITORY@sha256:DIGEST VERSION COMMIT' >&2; exit 64; }
image=$1 version=$2 commit=$3
[[ $image =~ ^[^@]+@sha256:[0-9a-f]{64}$ ]] || { echo "not an image digest reference: $image" >&2; exit 64; }
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "not a full commit: $commit" >&2; exit 64; }
source_version=$(sed -n 's/^const Version = "\(.*\)"$/\1/p' version.go)

index=$(docker buildx imagetools inspect --raw "$image")
# Attestation manifests are listed as unknown/unknown.
platforms=$(jq -r '[.manifests[].platform | "\(.os)/\(.architecture)" | select(. != "unknown/unknown")] | sort | join(" ")' <<< "$index")
[[ $platforms == 'linux/amd64 linux/arm64' ]] || { echo "image platforms are '$platforms', expected linux/amd64 and linux/arm64" >&2; exit 1; }

container=stepanel-image-verify-$$
trap 'docker rm -f "$container" >/dev/null 2>&1 || true' EXIT
for architecture in amd64 arm64; do
  # Address each platform's own manifest: one tag or index digest cannot hold
  # two platforms in the classic local image store.
  digest=$(jq -er --arg architecture "$architecture" '.manifests[] | select(.platform.os == "linux" and .platform.architecture == $architecture) | .digest' <<< "$index")
  reference=${image%@*}@$digest
  docker pull --quiet --platform "linux/$architecture" "$reference" >/dev/null
  labels=$(docker image inspect --format '{{.Architecture}} {{index .Config.Labels "org.opencontainers.image.revision"}} {{index .Config.Labels "org.opencontainers.image.version"}}' "$reference")
  [[ $labels == "$architecture $commit $version" ]] || { echo "$architecture image is labelled '$labels', expected '$architecture $commit $version'" >&2; exit 1; }
  reported=$(docker run --rm --platform "linux/$architecture" "$reference" version)
  [[ $reported == *"$source_version"* && $reported == *"$commit"* ]] || { echo "$architecture panel reports '$reported', expected $source_version at $commit" >&2; exit 1; }
  docker run --rm --platform "linux/$architecture" --entrypoint stepanelctl "$reference" help >/dev/null 2>&1 || { echo "stepanelctl does not run on $architecture" >&2; exit 1; }
  # The panel must serve, not only print its version.
  docker run -d --name "$container" --platform "linux/$architecture" \
    -e STEPANEL_ENV=development -e STEPANEL_TLS_TERMINATED=1 -e STEPANEL_UNSAFE_LAB=1 \
    -e STEPANEL_SKIP_QUOTA_CHECK=1 -e STEPANEL_SKIP_STARTUP_HOST_RECONCILE=1 \
    -e STEPANEL_ADMIN_PASSWORD="$STEPANEL_ADMIN_PASSWORD" -e STEPANEL_ADMIN_TOTP_SECRET="$STEPANEL_ADMIN_TOTP_SECRET" \
    -e STEPANEL_ACCOUNT_KEY=ci-account-key-012345678901234567890123456789 \
    -e STEPANEL_SESSION_SECRET=ci-session-secret-012345678901234567890123 \
    -e STEPANEL_AUDIT_KEY=ci-audit-key-012345678901234567890123456789 \
    -e STEPANEL_ENVIRONMENT_KEY=ci-environment-key-012345678901234567890123456789 \
    -e STEPANEL_BACKUP_SIGNING_KEY=ci-backup-signing-key-012345678901234567890123456789 \
    -e STEPANEL_BACKUP_ENCRYPTION_KEY=ci-backup-encryption-key-012345678901234567890123456789 \
    "$reference" >/dev/null
  ready=0
  for _ in {1..60}; do
    if docker exec "$container" curl --fail --silent --max-time 5 http://127.0.0.1:8080/livez >/dev/null 2>&1; then ready=1; break; fi
    sleep 1
  done
  (( ready )) || { docker logs "$container" >&2; echo "the $architecture panel did not become live" >&2; exit 1; }
  docker rm -f "$container" >/dev/null
  echo "ok: linux/$architecture $digest runs $source_version at $commit"
done
