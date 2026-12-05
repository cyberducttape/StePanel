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

caddy=$(install_print_first_login_steps panel.example.com caddy 0 caddy mariadb)
grep -Fq 'https://panel.example.com' <<<"$caddy"
grep -Fq 'Caddy obtains HTTPS automatically' <<<"$caddy"
grep -Fq 'allow inbound ports 80 and 443' <<<"$caddy"
grep -Fq 'From another network, open https://panel.example.com/login' <<<"$caddy"
grep -Fq 'sudo stepanelctl install confirm-external-login' <<<"$caddy"
grep -Fq '5. Follow the First-run checklist' <<<"$caddy"
grep -Fq 'stepanel-root-broker.service caddy mariadb' <<<"$caddy"
CURL_FAIL=1
verification=$(install_print_verification_report panel.example.com caddy 0)
unset CURL_FAIL
grep -Fq 'Trusted HTTPS: PENDING' <<<"$verification"
grep -Fq 'Public DNS: PENDING' <<<"$verification"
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
