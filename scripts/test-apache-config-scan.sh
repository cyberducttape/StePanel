#!/usr/bin/env bash
# The Apache route and proxy helpers must find a domain in every config
# directory with one awk process, however many files there are.
set -Eeuo pipefail
repo=$(cd -- "$(dirname -- "$0")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/stepanel-apache-scan.XXXXXX")
trap 'rm -rf -- "${work:?}"' EXIT
mkdir -p "$work"/{bin,sites,proxies,external}
real_awk=$(command -v awk)
cat > "$work/bin/awk" <<EOF
#!/usr/bin/env bash
echo run >> "$work/awk-runs"
exec "$real_awk" "\$@"
EOF
chmod 0755 "$work/bin/awk"
vhost() { printf '<VirtualHost *:80>\n    %s %s\n    DocumentRoot %s\n</VirtualHost>\n' "$1" "$2" "$3" > "$4"; }
for (( i=0; i<300; i++ )); do vhost ServerName "d$i.example.com" /srv/other "$work/sites/site-s-d$i.conf"; done
vhost servername Upper.Example.COM /srv/other "$work/sites/site-upper.conf"
vhost ServerName proxied.example.com /srv/other "$work/proxies/p.conf"
vhost ServerName external.example.com /srv/other "$work/external/a b.conf"
vhost ServerAlias alias.example.com /srv/other "$work/sites/alias.conf"

fail() { echo "FAIL: $*" >&2; exit 1; }
for helper in stepanel-vhostctl stepanel-proxyctl; do
  function=$(sed -n '/^domain_in_use() {$/,/^}$/p' "$repo/deploy/integrations/$helper" |
    sed "s#/etc/apache2/sites-enabled/#$work/external/#; s#/etc/httpd/conf.d/#$work/missing/#")
  [[ -n $function ]] || fail "$helper has no domain_in_use"
  check() {
    (
      PATH="$work/bin:$PATH"
      shopt -s nullglob
      # shellcheck disable=SC2034 # read by the extracted function
      action=apply config_root=$work/sites proxy_root=$work/proxies CONFIG_ROOT=$work/proxies SITE_ROOT=$work/sites
      # shellcheck disable=SC2034
      apache_external_config_roots=("$work/external")
      eval "$function"
      domain_in_use "$1" "$2"
    )
  }
  for domain in d0.example.com d299.example.com upper.example.com proxied.example.com external.example.com; do
    check "$domain" "$work/sites/none.conf" || fail "$helper did not find $domain"
  done
  for domain in free.example.com d0.example.co alias.example.com; do
    ! check "$domain" "$work/sites/none.conf" || fail "$helper reported $domain as used"
  done
  ! check d7.example.com "$work/sites/site-s-d7.conf" || fail "$helper counted the route's own file"
  : > "$work/awk-runs"
  ! check free.example.com "$work/sites/none.conf" || fail "$helper reported a free domain as used"
  (( $(wc -l < "$work/awk-runs") == 1 )) || fail "$helper ran awk $(wc -l < "$work/awk-runs") times for 303 files"
  mv "$work/bin/awk" "$work/bin/awk.ok"
  printf '#!/bin/sh\nexit 2\n' > "$work/bin/awk"; chmod 0755 "$work/bin/awk"
  check free.example.com "$work/sites/none.conf" 2>/dev/null || fail "$helper treated a failed inspection as a free domain"
  mv "$work/bin/awk.ok" "$work/bin/awk"
done
echo 'Apache config scan: ok'
