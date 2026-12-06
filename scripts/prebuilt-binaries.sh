#!/usr/bin/env bash

# Download and verify the pre-built binaries for this exact checkout, so the
# guided installer can skip installing Go and compiling StePanel and Caddy.
# Sourced by scripts/install-guided.sh.
#
# stepanel_fetch_prebuilt REPO_ROOT DEST_DIR ARCH
#   On success DEST_DIR holds stepanel, stepanel-root, stepanelctl and caddy
#   (mode 0755) and the function returns 0. On any doubt it explains why and
#   returns 1, and the caller builds from source instead. It never changes
#   the checkout.
#
# Trust: bundles are published by this repository's "Edge binaries"
# workflow for main commits that passed CI, on the edge-builds pre-release.
# They are fetched over HTTPS from the same GitHub repository the checkout
# was cloned from, so they rest on the same trust as the source itself. The
# checks below make sure the file is complete, contains only the expected
# programs, and that StePanel's binaries were built from exactly this commit
# with no local changes. Each bundle also has a build-provenance
# attestation: `gh attestation verify FILE --repo cyberducttape/StePanel`.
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
  local commit origin base name download listing line binary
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
    echo "No pre-built binaries are available for commit ${commit:0:12} yet (they are published shortly after CI passes on main); building from source."
    return 1
  fi
  line=$(<"$download/$name.sha256")
  if [[ ! $line =~ ^[0-9a-f]{64}\ \ $name$ ]] || ! (cd "$download" && sha256sum --quiet -c -- "$name.sha256" >/dev/null 2>&1); then
    echo 'The downloaded binaries failed their checksum; building from source instead.' >&2
    return 1
  fi
  # Exactly four regular files at the top level: no directories, links,
  # devices or paths.
  listing=$(tar -tvzf "$download/$name" 2>/dev/null) || { echo 'The downloaded bundle is not a readable archive; building from source.' >&2; return 1; }
  if [[ $(awk '$1 ~ /^-/ && NF == 6 { print $6 }' <<<"$listing" | LC_ALL=C sort | tr '\n' ' ') != 'caddy stepanel stepanel-root stepanelctl ' ||
        $(wc -l <<<"$listing") -ne 4 ]]; then
    echo 'The downloaded bundle does not contain exactly the expected programs; building from source.' >&2
    return 1
  fi
  tar -xzf "$download/$name" -C "$dest" --no-same-owner --no-same-permissions caddy stepanel stepanel-root stepanelctl || return 1
  for binary in stepanel stepanel-root stepanelctl; do
    # Go records the source commit and whether the tree was modified.
    if ! grep -aFq "vcs.revision=$commit" "$dest/$binary" || ! grep -aFq 'vcs.modified=false' "$dest/$binary"; then
      echo "The pre-built $binary was not built from commit ${commit:0:12}; building from source." >&2
      return 1
    fi
  done
  chmod 0755 -- "$dest/caddy" "$dest/stepanel" "$dest/stepanel-root" "$dest/stepanelctl" || return 1
  rm -rf -- "$download"
  echo 'Pre-built binaries verified (checksum, contents and source commit); skipping the Go download and compile.'
  return 0
}
