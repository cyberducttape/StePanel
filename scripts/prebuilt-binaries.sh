#!/usr/bin/env bash

# Download and verify the pre-built binaries for this exact checkout, so the
# guided installer can skip installing Go and compiling StePanel and Caddy.
# Sourced by scripts/install-guided.sh.
#
# stepanel_fetch_prebuilt REPO_ROOT DEST_DIR ARCH
#   On success DEST_DIR holds stepanel, stepanel-root, stepanelctl and caddy
#   (mode 0755) and the function returns 0. Return 1 only when no eligible
#   bundle is published; return 2 for integrity/provenance failures, which
#   callers must never turn into a source-build fallback.
#
# Trust: bundles are published by this repository's "Edge binaries"
# workflow for main commits that passed CI, on the edge-builds pre-release.
# They are fetched over HTTPS from the same GitHub repository the checkout
# was cloned from. Before extracting or executing any bundle member, verify
# its GitHub build-provenance attestation against this exact repository and
# workflow identity. Checksums protect transfer; attestations authenticate
# the archive's publisher and digest.
stepanel_prebuilt_official_origin() {
  case $1 in
    https://github.com/cyberducttape/StePanel|https://github.com/cyberducttape/StePanel.git|\
    git@github.com:cyberducttape/StePanel|git@github.com:cyberducttape/StePanel.git|\
    ssh://git@github.com/cyberducttape/StePanel|ssh://git@github.com/cyberducttape/StePanel.git) return 0 ;;
  esac
  return 1
}

stepanel_fetch_prebuilt() {
  local repo_root=$1 dest=$2 arch=$3
  local commit origin base name download listing line binary attestation_status caddy_version caddy_packages
  local expected_caddy_version cache_module otter_module
  if [[ ${STEPANEL_BUILD_FROM_SOURCE:-0} == 1 ]]; then
    echo 'Building from source because STEPANEL_BUILD_FROM_SOURCE=1.'
    return 1
  fi
  case $arch in amd64|arm64) ;; *) return 1 ;; esac
  command -v git >/dev/null 2>&1 && command -v curl >/dev/null 2>&1 &&
    command -v sha256sum >/dev/null 2>&1 && command -v tar >/dev/null 2>&1 || return 1
  commit=$(git -C "$repo_root" rev-parse --verify 'HEAD^{commit}' 2>/dev/null) || return 1
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || return 1
  if [[ -n $(git -C "$repo_root" status --porcelain --untracked-files=no 2>/dev/null) ]]; then
    echo 'This checkout has local changes, so pre-built binaries do not match it; building from source.'
    return 1
  fi
  base=${STEPANEL_PREBUILT_BASE_URL:-}
  if [[ -z $base ]]; then
    origin=$(git -C "$repo_root" remote get-url origin 2>/dev/null) || origin=
    if ! stepanel_prebuilt_official_origin "$origin"; then
      echo 'This checkout is not from the official StePanel repository; building from source.'
      return 1
    fi
    base=https://github.com/cyberducttape/StePanel/releases/download/edge-builds
  fi
  name="stepanel-edge-$commit-linux-$arch.tar.gz"
  download="$dest/.download"
  mkdir -p -- "$download" || return 1
  echo "Downloading pre-built binaries for commit ${commit:0:12} (linux/$arch)..."
  if ! curl --fail --silent --show-error --location --proto '=https' --tlsv1.2 --retry 2 \
      --max-time 600 --max-filesize 314572800 -o "$download/$name" "$base/$name" ||
     ! curl --fail --silent --show-error --location --proto '=https' --tlsv1.2 --retry 2 \
      --max-time 60 --max-filesize 4096 -o "$download/$name.sha256" "$base/$name.sha256"; then
    echo "No pre-built binaries are available for commit ${commit:0:12} yet (they are published after CI passes on main)."
    return 1
  fi
  line=$(<"$download/$name.sha256")
  if [[ ! $line =~ ^[0-9a-f]{64}\ \ $name$ ]] || ! (cd "$download" && sha256sum --quiet -c -- "$name.sha256" >/dev/null 2>&1); then
    echo 'The downloaded bundle failed its checksum; refusing to run or replace it with an unverified fallback.' >&2
    return 2
  fi
  command -v gh >/dev/null 2>&1 || {
    echo 'GitHub CLI is not installed, so the pre-built bundle will not be used; compiling this explicitly selected source checkout instead.' >&2
    return 1
  }
  echo 'Verifying GitHub build provenance for the downloaded bundle...'
  if gh attestation verify "$download/$name" --repo cyberducttape/StePanel \
      --cert-identity 'https://github.com/cyberducttape/StePanel/.github/workflows/edge-binaries.yml@refs/heads/main' \
      --source-ref refs/heads/main; then
    :
  else
    attestation_status=$?
    echo "The downloaded bundle has no valid attestation from the StePanel Edge binary workflow (gh status $attestation_status); refusing this artifact." >&2
    return 2
  fi
  # Exactly four regular files at the top level: no directories, links,
  # devices or paths.
  listing=$(tar -tvzf "$download/$name" 2>/dev/null) || { echo 'The attested bundle is not a readable archive; refusing this artifact.' >&2; return 2; }
  if [[ $(awk '$1 ~ /^-/ && NF == 6 { print $6 }' <<<"$listing" | LC_ALL=C sort | tr '\n' ' ') != 'caddy stepanel stepanel-root stepanelctl ' ||
        $(wc -l <<<"$listing") -ne 4 ]]; then
    echo 'The attested bundle does not contain exactly the expected programs; refusing this artifact.' >&2
    return 2
  fi
  tar -xzf "$download/$name" -C "$dest" --no-same-owner --no-same-permissions caddy stepanel stepanel-root stepanelctl || return 2
  for binary in stepanel stepanel-root stepanelctl; do
    # Go records the source commit and whether the tree was modified.
    if ! grep -aFq "vcs.revision=$commit" "$dest/$binary" || ! grep -aFq 'vcs.modified=false' "$dest/$binary"; then
      echo "The attested $binary does not report commit ${commit:0:12}; refusing this artifact." >&2
      return 2
    fi
  done
  caddy_version=$("$dest/caddy" version 2>&1) || {
    echo 'The attested Caddy binary cannot report its version; refusing this artifact.' >&2
    return 2
  }
  expected_caddy_version=$(sed -n 's/^caddy_version=//p' "$repo_root/scripts/build-caddy.sh" | head -n 1)
  cache_module=$(sed -n 's/^cache_module=//p' "$repo_root/scripts/build-caddy.sh" | head -n 1)
  otter_module=$(sed -n 's/^otter_module=//p' "$repo_root/scripts/build-caddy.sh" | head -n 1)
  [[ $expected_caddy_version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $cache_module == *@* && $otter_module == *@* ]] || {
    echo 'Could not read the pinned Caddy and cache module versions from this checkout; refusing the bundle.' >&2
    return 2
  }
  [[ $caddy_version == "$expected_caddy_version"* ]] || {
    echo "The attested Caddy binary has unexpected version '$caddy_version' (expected $expected_caddy_version); refusing this artifact." >&2
    return 2
  }
  caddy_packages=$("$dest/caddy" list-modules --packages 2>&1) || {
    echo 'The attested Caddy binary cannot list its build modules; refusing this artifact.' >&2
    return 2
  }
  for binary in "${cache_module%@*}" "${otter_module%@*}"; do
    grep -Fq -- "$binary" <<<"$caddy_packages" || {
      echo "The attested Caddy binary is missing expected module $binary; refusing this artifact." >&2
      return 2
    }
  done
  for module_version in "${cache_module%@*} ${cache_module##*@}" "${otter_module%@*} ${otter_module##*@}"; do
    grep -aFq -- "$module_version" "$dest/caddy" || {
      echo "The attested Caddy binary does not contain expected module pin '$module_version'; refusing this artifact." >&2
      return 2
    }
  done
  chmod 0755 -- "$dest/caddy" "$dest/stepanel" "$dest/stepanel-root" "$dest/stepanelctl" || return 2
  rm -rf -- "$download"
  echo 'Pre-built binaries verified (checksum, contents and source commit); skipping the Go download and compile.'
  return 0
}
