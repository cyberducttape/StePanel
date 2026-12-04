#!/usr/bin/env bash
set -Eeuo pipefail

# Install the pinned WP-CLI release that StePanel's WordPress provisioning is
# tested with (the same release as deploy/lab/fetch-wordpress-smoke-fixtures.sh).
# stepanel-appctl runs this fixed path as each site's own user.
#   install-wp-cli.sh [TARGET]     default /usr/local/bin/wp
if [[ $EUID -ne 0 ]]; then echo 'Run as root.' >&2; exit 1; fi
TARGET=${1:-/usr/local/bin/wp}
WP_CLI_VERSION='2.12.0'
# SHA-256 of wp-cli-$WP_CLI_VERSION.phar; update both together.
WP_CLI_SHA256='ce34ddd838f7351d6759068d09793f26755463b4a4610a5a5c0a97b68220d85c'
WP_CLI_URL="https://github.com/wp-cli/wp-cli/releases/download/v$WP_CLI_VERSION/wp-cli-$WP_CLI_VERSION.phar"

[[ $TARGET == /* && $TARGET != *..* ]] || { echo "WP-CLI target must be an absolute path: $TARGET" >&2; exit 1; }
if [[ -L $TARGET ]]; then echo "$TARGET is a symlink; refusing to replace it." >&2; exit 1; fi
if [[ -e $TARGET ]]; then
  [[ -f $TARGET ]] || { echo "$TARGET exists and is not a regular file." >&2; exit 1; }
  if printf '%s  %s\n' "$WP_CLI_SHA256" "$TARGET" | sha256sum --check --status; then
    echo "WP-CLI $WP_CLI_VERSION is already installed at $TARGET."
    exit 0
  fi
  # An operator-installed WP-CLI is theirs to manage; say which release
  # StePanel is tested with instead of replacing it.
  echo "Keeping the existing WP-CLI at $TARGET; StePanel's WordPress setup is tested with WP-CLI $WP_CLI_VERSION."
  exit 0
fi

target_dir=$(dirname -- "$TARGET")
install -d -m 0755 -o root -g root -- "$target_dir"
staged=$(mktemp "$target_dir/.wp-cli.XXXXXX")
trap 'rm -f -- "$staged"' EXIT
curl --proto '=https' --tlsv1.2 -fsSL --retry 3 --max-time 300 "$WP_CLI_URL" -o "$staged"
if ! printf '%s  %s\n' "$WP_CLI_SHA256" "$staged" | sha256sum --check --status; then
  echo "The downloaded WP-CLI $WP_CLI_VERSION failed its SHA-256 check; it was not installed." >&2
  exit 1
fi
chown root:root -- "$staged"
chmod 0755 -- "$staged"
mv -f -- "$staged" "$TARGET"
trap - EXIT
echo "Installed WP-CLI $WP_CLI_VERSION at $TARGET."
