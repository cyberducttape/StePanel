#!/usr/bin/env bash

# Source this file and call stepanel_prepare_go REPO_ROOT WORK_DIR before
# invoking stepanel_go. StePanel is built only with the exact compiler go.mod
# pins: an installed Go is used when it is that version, otherwise the pinned,
# SHA-256-verified release is downloaded into WORK_DIR. Every build runs with
# GOTOOLCHAIN=local, so neither go.mod, GOTOOLCHAIN nor the environment can
# switch to another compiler.
stepanel_prepare_go() {
  local repo_root=$1 work_dir=$2
  local go_bin=${GO:-go} go_version
  local toolchain_version go_arch go_sha256 go_archive go_url

  STEPANEL_GO_BIN=$go_bin
  toolchain_version=$(sed -n 's/^toolchain \(go[0-9][0-9.]*\)$/\1/p' "$repo_root/go.mod")
  [[ $toolchain_version =~ ^go[0-9]+\.[0-9]+\.[0-9]+$ ]] || {
    echo 'Could not read a supported Go toolchain pin from go.mod.' >&2
    return 1
  }

  if command -v -- "$go_bin" >/dev/null 2>&1; then
    # GOTOOLCHAIN=local makes the installed binary report its own version
    # rather than one it would switch to.
    go_version=$(GOTOOLCHAIN=local "$go_bin" version 2>/dev/null || true)
    if [[ $go_version == "go version $toolchain_version "* ]]; then
      STEPANEL_GO_BIN=$(command -v -- "$go_bin")
      echo "Using the installed $toolchain_version, which matches the repository pin."
      return 0
    fi
    if [[ $go_version =~ go[0-9]+\.[0-9]+(\.[0-9]+)? ]]; then
      echo "Found ${BASH_REMATCH[0]}; StePanel builds only with the pinned $toolchain_version, so it is downloaded and verified locally..."
    else
      echo "Could not identify the installed Go version; bootstrapping $toolchain_version locally..."
    fi
  else
    echo "Go is not installed; bootstrapping the repository-pinned $toolchain_version locally..."
  fi

  [[ $(uname -s) == Linux ]] || {
    echo 'Automatic Go bootstrap is currently supported on Linux only.' >&2
    return 1
  }
  case "$(uname -m)" in
    x86_64|amd64) go_arch=amd64 ;;
    aarch64|arm64) go_arch=arm64 ;;
    *)
      echo "Automatic Go bootstrap supports Linux amd64 and arm64; found $(uname -m)." >&2
      echo "Install Go $toolchain_version, then retry." >&2
      return 1
      ;;
  esac
  case "$toolchain_version:$go_arch" in
    go1.26.11:amd64) go_sha256=9849f4e04ee35303714e34fbc3ac8ab44ea3e448a95aa182f91e3b9b79c710ec ;;
    go1.26.11:arm64) go_sha256=6c2f29b458b5add0835f18b776f69c8881a6d88428f1484a6da55755e620757e ;;
    *)
      echo "No verified Go archive checksum is configured for $toolchain_version linux/$go_arch." >&2
      echo 'Update the bootstrap checksum map before changing the repository toolchain pin.' >&2
      return 1
      ;;
  esac
  if ! command -v sha256sum >/dev/null 2>&1 || ! command -v tar >/dev/null 2>&1; then
    echo 'The Go bootstrap requires sha256sum and tar. Install coreutils and tar, then retry.' >&2
    return 1
  fi

  go_archive="$work_dir/$toolchain_version.linux-$go_arch.tar.gz"
  go_url="https://go.dev/dl/$toolchain_version.linux-$go_arch.tar.gz"
  echo "Downloading $toolchain_version for Linux $go_arch (temporary, SHA-256 verified)..."
  if command -v curl >/dev/null 2>&1; then
    curl --fail --location --show-error --progress-bar --retry 3 --connect-timeout 20 --max-time 600 --output "$go_archive" "$go_url"
  elif command -v wget >/dev/null 2>&1; then
    wget --tries=3 --timeout=600 --output-document="$go_archive" "$go_url"
  else
    echo 'The Go bootstrap needs curl or wget to download the pinned compiler.' >&2
    echo 'On Ubuntu 24.04, install curl with: sudo apt-get install -y curl' >&2
    return 1
  fi
  if ! printf '%s  %s\n' "$go_sha256" "$go_archive" | sha256sum --check --status; then
    echo "The downloaded $toolchain_version archive failed its SHA-256 check; it was not extracted." >&2
    return 1
  fi
  tar -xzf "$go_archive" -C "$work_dir"
  STEPANEL_GO_BIN="$work_dir/go/bin/go"
  [[ -x $STEPANEL_GO_BIN ]] || {
    echo 'The verified Go archive did not contain the expected compiler.' >&2
    return 1
  }
  go_version=$("$STEPANEL_GO_BIN" version 2>/dev/null || true)
  [[ $go_version == *"$toolchain_version"* ]] || {
    echo "The bootstrapped compiler did not report $toolchain_version: ${go_version:-<no output>}" >&2
    return 1
  }
  echo "Verified $toolchain_version ($go_arch) in the temporary build directory."
}

stepanel_go() {
  GOTOOLCHAIN=local "$STEPANEL_GO_BIN" "$@"
}
