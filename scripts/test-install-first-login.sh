#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-first-login.sh
. "$ROOT_DIR/deploy/lib/install-first-login.sh"
curl() {
  local expect_noproxy=0 output_file='' arg
  while (($#)); do
    case $1 in
      --noproxy)
        [[ ${2:-} == '*' ]] || { echo 'local verification used an unexpected proxy bypass value' >&2; return 90; }
        expect_noproxy=1
        shift 2
        ;;
      --output)
        output_file=${2:-}
        shift 2
        ;;
      --write-out)
        shift 2
        ;;
      *) shift ;;
    esac
  done
  (( expect_noproxy )) || { echo 'local verification did not bypass environment proxies' >&2; return 90; }
  [[ ${CURL_FAIL:-0} != 1 ]] || return 7
  [[ -n $output_file ]] || { echo 'local verification did not capture the login response body' >&2; return 90; }
  printf '%s' "${CURL_BODY:-<title>Sign in · StePanel</title><input id=\"username\">}" >"$output_file"
  printf '%s' "${CURL_STATUS:-200}"
}
systemctl() { return 3; }
# DNS and interface addresses are stubbed so the contract never depends on
# the network or this machine's addresses.
DNS_A='' DNS_AAAA='' DNS_FAIL=0 SERVER_A='198.51.100.7' SERVER_AAAA=''
install_dns_records() {
  [[ $DNS_FAIL != 1 ]] || return 1
  if [[ $2 == A ]]; then [[ -z $DNS_A ]] || printf '%s\n' "$DNS_A"; else [[ -z $DNS_AAAA ]] || printf '%s\n' "$DNS_AAAA"; fi
}
install_server_public_addresses() {
  if [[ $1 == A ]]; then [[ -z $SERVER_A ]] || printf '%s\n' "$SERVER_A"; else [[ -z $SERVER_AAAA ]] || printf '%s\n' "$SERVER_AAAA"; fi
}

caddy=$(install_print_first_login_steps panel.example.com caddy 0 caddy mariadb)
grep -Fq 'https://panel.example.com' <<<"$caddy"
grep -Fq 'Caddy obtains HTTPS automatically' <<<"$caddy"
grep -Fq 'allow inbound ports 80 and 443' <<<"$caddy"
grep -Fq 'From another network, open https://panel.example.com/login' <<<"$caddy"
grep -Fq 'sudo stepanelctl install confirm-external-login' <<<"$caddy"
grep -Fq '5. Follow the First-run checklist' <<<"$caddy"
grep -Fq 'ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:8090:127.0.0.1:8090 EXISTING_SSH_USER@198.51.100.7' <<<"$caddy"
grep -Fq 'open http://localhost:8090' <<<"$caddy"
tunnel_user=$(SUDO_USER=alice install_print_tunnel_access panel.example.com)
grep -Fq 'alice@198.51.100.7' <<<"$tunnel_user"
grep -Fq 'Confirm the SSH account and address match your normal working connection' <<<"$tunnel_user"
grep -Fq 'ExitOnForwardFailure=yes' <<<"$tunnel_user"
custom_port=$(STEPANEL_ORIGINAL_SSH_USER=alice STEPANEL_ORIGINAL_SSH_CONNECTION='203.0.113.8 55000 198.51.100.7 2222' install_print_tunnel_access panel.example.com)
grep -Fq ' -p 2222 alice@198.51.100.7' <<<"$custom_port"
ipv6_tunnel=$(STEPANEL_ORIGINAL_SSH_USER=alice STEPANEL_ORIGINAL_SSH_CONNECTION='2001:db8::2 55000 2001:db8::1 22' install_print_tunnel_access panel.example.com)
grep -Fq 'alice@\[2001:db8::1\]' <<<"$ipv6_tunnel"
unknown_tunnel=$(STEPANEL_ORIGINAL_SSH_USER=EXISTING_SSH_USER SERVER_A='' SERVER_AAAA='' install_print_tunnel_access panel.example.com)
grep -Fq 'EXISTING_SSH_USER@YOUR_SERVER_ADDRESS' <<<"$unknown_tunnel"
grep -Fq 'stepanel-root-broker.service caddy mariadb' <<<"$caddy"
CURL_FAIL=1
verification=$(install_print_verification_report panel.example.com caddy 0)
unset CURL_FAIL
grep -Fq 'Trusted HTTPS: PENDING' <<<"$verification"
grep -Fq 'Public DNS: ACTION NEEDED' <<<"$verification"
grep -Fq 'External login accessibility: PENDING' <<<"$verification"
grep -Fq 'public access has not been verified' <<<"$verification"
! grep -Fq 'external access is verified' <<<"$verification"

# curl treats 3xx responses as successful unless the caller inspects the HTTP
# status. The local login and TLS checks must not bless an external-host or
# HTTP downgrade redirect as a working panel route.
CURL_STATUS=302
redirect_verification=$(install_print_verification_report panel.example.com caddy 0)
grep -Fq 'Local reverse-proxy route: PENDING' <<<"$redirect_verification"
grep -Fq 'Trusted HTTPS: PENDING' <<<"$redirect_verification"

CURL_STATUS=200
successful_verification=$(install_print_verification_report panel.example.com caddy 0)
grep -Fq 'Local reverse-proxy route: PASS' <<<"$successful_verification"
grep -Fq 'Locally trusted HTTPS: PASS' <<<"$successful_verification"

CURL_BODY='an unrelated site returned 200'
wrong_site_verification=$(install_print_verification_report panel.example.com caddy 0)
grep -Fq 'Local reverse-proxy route: PENDING' <<<"$wrong_site_verification"
grep -Fq 'Trusted HTTPS: PENDING' <<<"$wrong_site_verification"
unset CURL_BODY

CURL_STATUS=302
plain_http_redirect=$(install_print_verification_report panel.example.com apache 0)
grep -Fq 'Local reverse-proxy route: PENDING' <<<"$plain_http_redirect"

apache_tls=$(install_print_first_login_steps panel.example.com apache 1 apache2 mariadb)
grep -Fq 'sudo stepanel-certbot panel.example.com CERTIFICATE_CONTACT_EMAIL' <<<"$apache_tls"
! grep -Fq 'example.com"' <<<"$apache_tls"

apache_contact=$(install_print_first_login_steps panel.example.com apache 1 apache2 mariadb ops@panel.example.com)
grep -Fq 'sudo stepanel-certbot panel.example.com ops@panel.example.com' <<<"$apache_contact"

apache_manual=$(install_print_first_login_steps panel.example.com apache 0 httpd mariadb)
grep -Fq 'Configure trusted TLS termination' <<<"$apache_manual"
! grep -Fq 'sudo stepanel-certbot' <<<"$apache_manual"

ols=$(install_print_first_login_steps panel.example.com openlitespeed 0 lsws mariadb)
grep -Fq 'Configure and verify HTTPS for panel.example.com in openlitespeed' <<<"$ols"

echo 'installer first-login guidance contract passed'

# Public DNS diagnosis: each problem gets a plain fix, and DNS that cannot be
# queried stays PENDING rather than claiming a result.
dns_check() { install_print_public_dns_check panel.example.com; }
DNS_FAIL=1
grep -Fq 'Public DNS: PENDING (could not query public DNS' <<<"$(dns_check)"
DNS_FAIL=0
missing=$(dns_check)
grep -Fq 'Public DNS: ACTION NEEDED' <<<"$missing"
grep -Fq 'has no A record yet' <<<"$missing"
grep -Fq 'pointing to 198.51.100.7.' <<<"$missing"
grep -Fq 'DNS is only one prerequisite. HTTPS setup depends on the selected web server' <<<"$missing"
grep -Fq 'DNS caching and provider updates may take longer than expected' <<<"$missing"
grep -Fq 'Caddy can obtain HTTPS after public routing reaches this server' <<<"$(install_print_public_dns_check panel.example.com direct caddy)"
grep -Fq 'issue the Apache certificate with sudo stepanel-certbot' <<<"$(install_print_public_dns_check panel.example.com direct apache 1)"
grep -Fq 'Configure a trusted certificate in OpenLiteSpeed' <<<"$(install_print_public_dns_check panel.example.com direct openlitespeed)"
DNS_A=192.0.2.9
grep -Fq 'points to 192.0.2.9, which is not this server (198.51.100.7)' <<<"$(dns_check)"
DNS_A=198.51.100.7 DNS_AAAA=2001:db8::1
grep -Fq 'has an AAAA (IPv6) record, 2001:db8::1, but this server has no public IPv6 address' <<<"$(dns_check)"
SERVER_AAAA=2001:db8::2
grep -Fq 'stale AAAA (IPv6) record, 2001:db8::1' <<<"$(dns_check)"
DNS_AAAA=2001:db8::2
ready=$(dns_check)
grep -Fq 'Public DNS: PASS (panel.example.com resolves to this server)' <<<"$ready"
! grep -Fq 'ACTION NEEDED' <<<"$ready"
SERVER_A='' DNS_AAAA='' SERVER_AAAA=''
grep -Fq 'may be behind NAT' <<<"$(dns_check)"
echo "install first-login DNS diagnosis contract passed"

