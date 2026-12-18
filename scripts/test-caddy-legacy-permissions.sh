#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'chmod -R u+rwX "$work" 2>/dev/null || true; rm -rf -- "${work:?}"' EXIT
chmod 0755 "$work"
# shellcheck source=../deploy/lib/caddy-legacy-permissions.sh
. "$root/deploy/lib/caddy-legacy-permissions.sh"

fail() { echo "legacy Caddy permissions: $*" >&2; exit 1; }
command -v setfacl >/dev/null 2>&1 || { echo 'SKIP: setfacl is unavailable'; exit 0; }
command -v getfacl >/dev/null 2>&1 || { echo 'SKIP: getfacl is unavailable'; exit 0; }
getent passwd nobody >/dev/null || { echo 'SKIP: nobody account is unavailable'; exit 0; }

mockbin="$work/bin"
mkdir -m 0755 "$mockbin"
cat > "$mockbin/systemctl" <<'EOF'
#!/usr/bin/env bash
[[ $* == 'show caddy --property=User --value' ]] || exit 2
printf 'nobody\n'
EOF
chmod 0755 "$mockbin/systemctl"

site_home="$work/legacy-site"
public_root="$site_home/public"
mkdir -m 0700 "$site_home" "$public_root" "$site_home/.php"
printf 'legacy customer page\n' > "$public_root/index.html"
printf 'private session\n' > "$site_home/.php/session"
chmod 0600 "$public_root/index.html" "$site_home/.php/session"
chmod 0700 "$site_home/.php"

PATH="$mockbin:$PATH" ensure_legacy_caddy_read_access caddy "$site_home" "$public_root"
grep -Fxq 'user:nobody:--x' <(getfacl -cp "$site_home") || fail 'site home lacks Caddy traversal ACL'
grep -Fxq 'user:nobody:r-x' <(getfacl -cp "$public_root") || fail 'public root lacks Caddy read/search ACL'
grep -Fxq 'user:nobody:r--' <(getfacl -cp "$public_root/index.html") || fail 'public file lacks Caddy read ACL'
grep -Fxq 'default:user:nobody:r-x' <(getfacl -cp "$public_root") || fail 'public root lacks a default Caddy ACL'
if grep -Fq 'user:nobody:' <(getfacl -cp "$site_home/.php/session"); then
  fail 'private PHP state received a Caddy ACL'
fi

# Default ACLs must retain public readability for new files created with the
# normal restrictive file mode, without granting Caddy access to private data.
printf 'later public content\n' > "$public_root/new.html"
chmod 0640 "$public_root/new.html"
grep -Eq '^user:nobody:r-x([[:space:]]|$)' <(getfacl -cp "$public_root/new.html") || fail 'default ACL did not preserve Caddy access to new public content'

# The helper must not follow public symlinks into private state.
ln -s "$site_home/.php/session" "$public_root/private-link"
[[ -L $public_root/private-link ]] || fail 'private symlink fixture was not created'
if grep -Fq 'user:nobody:' <(getfacl -cp "$site_home/.php/session"); then
  fail 'private symlink target received a Caddy ACL'
fi

echo 'legacy Caddy permissions preserve public readability and private-state isolation'
