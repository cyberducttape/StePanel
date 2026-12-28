#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=deploy/lib/install-apache-selinux.sh
source "$root/deploy/lib/install-apache-selinux.sh"
tmp=$(mktemp -d)
trap 'rm -rf -- "${tmp:?}"' EXIT
log="$tmp/calls"
add_rc=0 modify_rc=0 restorecon_rc=0 matchpathcon_rc=0
semanage() {
  printf 'semanage %s\n' "$*" >> "$log"
  case "$2" in
    -a) return "$add_rc" ;;
    -m) return "$modify_rc" ;;
    *) return 99 ;;
  esac
}
restorecon() { printf 'restorecon %s\n' "$*" >> "$log"; return "$restorecon_rc"; }
matchpathcon() { printf 'matchpathcon %s\n' "$*" >> "$log"; return "$matchpathcon_rc"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok: $*"; }

install_apache_config_selinux_labels || fail 'new persistent Apache labels were rejected'
grep -Fxq 'semanage fcontext -a -t httpd_config_t /etc/httpd/conf.d/stepanel-sites(/.*)?' "$log" || fail 'site-config policy mapping was not registered'
grep -Fxq 'semanage fcontext -a -t httpd_config_t /etc/httpd/conf.d/stepanel-proxy(/.*)?' "$log" || fail 'proxy-config policy mapping was not registered'
grep -Fxq 'restorecon -RF -- /etc/httpd/conf.d/stepanel-sites' "$log" || fail 'site configurations were not relabeled'
grep -Fxq 'restorecon -RF -- /etc/httpd/conf.d/stepanel-proxy' "$log" || fail 'proxy configurations were not relabeled'
grep -Fxq 'matchpathcon -V /etc/httpd/conf.d/stepanel-sites' "$log" || fail 'site-config policy labels were not verified'
grep -Fxq 'matchpathcon -V /etc/httpd/conf.d/stepanel-proxy' "$log" || fail 'proxy-config policy labels were not verified'
pass 'persistent policy mappings precede relabeling for Apache site and proxy configurations'

: > "$log"
add_rc=1 modify_rc=0
install_apache_config_selinux_labels || fail 'existing Apache policy mappings were rejected'
grep -Fxq 'semanage fcontext -m -t httpd_config_t /etc/httpd/conf.d/stepanel-sites(/.*)?' "$log" || fail 'existing site-config policy mapping was not updated'
pass 'existing Apache policy mappings are updated before relabeling'

: > "$log"
modify_rc=1
if install_apache_config_selinux_labels; then fail 'unavailable Apache policy mapping was accepted'; fi
if grep -q '^restorecon ' "$log"; then fail 'restorecon ran after policy mapping failed'; fi
pass 'relabeling fails closed when the persistent policy mapping cannot be installed'

: > "$log"
add_rc=0 modify_rc=0 restorecon_rc=1
if install_apache_config_selinux_labels; then fail 'restorecon failure was accepted'; fi
pass 'restorecon failures stop Apache SELinux setup'

: > "$log"
add_rc=0 modify_rc=0 restorecon_rc=0 matchpathcon_rc=1
if install_apache_config_selinux_labels; then fail 'SELinux label mismatch was accepted'; fi
pass 'SELinux label mismatches stop Apache configuration publication'
