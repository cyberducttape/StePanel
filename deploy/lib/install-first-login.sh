#!/usr/bin/env bash

# Print concrete, stack-specific instructions after the native install has
# committed. Keep TLS setup explicit: only Caddy obtains the panel certificate
# automatically; Apache and OpenLiteSpeed require operator action first.
install_print_first_login_steps() {
  local hostname=${1:?panel hostname is required}
  local web_server=${2:?web server is required}
  local certbot_available=${3:-0}
  local web_service=${4:-}
  local database_service=${5:-}
  local contact_email=${6:-}

  printf '\nNext steps to open StePanel:\n'
  printf '1. Point the A record for %s to this server. Add an AAAA record only if this host accepts public IPv6 traffic, and allow inbound ports 80 and 443.\n' "$hostname"
  case "$web_server" in
    caddy)
      printf '2. Once public DNS resolves to this server, Caddy obtains HTTPS automatically. Open https://%s.\n' "$hostname"
      ;;
    apache)
      if [[ $certbot_available == 1 ]]; then
        if [[ -n $contact_email ]]; then
          printf '2. Issue the panel certificate before login: sudo stepanel-certbot %q %q\n' "$hostname" "$contact_email"
        else
          printf '2. Issue the panel certificate before login, giving the address that should receive certificate expiry notices:\n   sudo stepanel-certbot %q CERTIFICATE_CONTACT_EMAIL\n' "$hostname"
        fi
      else
        printf '2. Configure trusted TLS termination for %s before login; then open https://%s.\n' "$hostname" "$hostname"
      fi
      ;;
    *)
      printf '2. Configure and verify HTTPS for %s in %s before login; then open https://%s.\n' "$hostname" "$web_server" "$hostname"
      ;;
  esac
  printf '3. Sign in at https://%s with the administrator password and authenticator code you configured.\n' "$hostname"
  printf '4. From another network, open https://%s/login. After it loads, record the check with: sudo stepanelctl install confirm-external-login\n' "$hostname"
  printf '5. Follow the First-run checklist to resolve host health, create or migrate a website, and verify its first recovery point.\n'
  printf 'If a service is unavailable, inspect it with: systemctl --no-pager status stepanel.service stepanel-worker.service stepanel-root-broker.service'
  [[ -z $web_service ]] || printf ' %s' "$web_service"
  [[ -z $database_service ]] || printf ' %s' "$database_service"
  printf '\nKeep /etc/ste-panel.env and your installer settings backed up securely; the backup encryption key is required for recovery.\n'
}

# Confirm that a local virtual host serves StePanel's login page, not merely a
# successful response from a default or unrelated site. The body is bounded
# because this runs as root during installation and the proxy target is host
# configuration that may not yet be correct.
install_local_panel_login_probe() {
  local hostname=${1:?panel hostname is required}
  local port=${2:?panel port is required}
  local insecure=${3:-0}
  local scheme response_file response_code response_size
  local -a curl_args
  case $port in
    80) scheme=http ;;
    443) scheme=https ;;
    *) return 1 ;;
  esac
  response_file=$(mktemp "${TMPDIR:-/tmp}/stepanel-login-probe.XXXXXX") || return 1
  curl_args=(--silent --show-error --max-time 5 --max-filesize 1048576
    --noproxy '*' --resolve "$hostname:$port:127.0.0.1"
    --output "$response_file" --write-out '%{http_code}')
  [[ $insecure != 1 ]] || curl_args+=(--insecure)
  if response_code=$(curl "${curl_args[@]}" "$scheme://$hostname/login" 2>/dev/null) &&
    [[ $response_code =~ ^2[0-9][0-9]$ ]]; then
    response_size=$(wc -c <"$response_file") || response_size=1048577
    response_size=${response_size//[[:space:]]/}
    if [[ $response_size =~ ^[0-9]+$ ]] && (( response_size <= 1048576 )) &&
      grep -Fq '<title>Sign in · StePanel</title>' "$response_file" &&
      grep -Fq 'id="username"' "$response_file"; then
      rm -f -- "$response_file"
      return 0
    fi
  fi
  rm -f -- "$response_file"
  return 1
}

install_print_verification_report() {
  local hostname=${1:?panel hostname is required}
  local web_server=${2:?web server is required}
  local certbot_available=${3:-0}
  local route_url route_ok=0 trusted_ok=0

  if [[ $web_server == caddy || ( $web_server == apache && $certbot_available == 1 ) ]]; then
    route_url="https://$hostname/login"
    # Do not follow redirects: a redirect can point at another host or
    # downgrade to HTTP. The probe also checks the response is StePanel's own
    # login page, rather than a default virtual host returning an unrelated
    # successful page.
    if install_local_panel_login_probe "$hostname" 443; then
      route_ok=1
      trusted_ok=1
    elif install_local_panel_login_probe "$hostname" 443 1; then
      route_ok=1
    fi
  else
    route_url="http://$hostname/login"
    if install_local_panel_login_probe "$hostname" 80; then
      route_ok=1
    fi
  fi

  printf '\nInstallation verification\n'
  printf '  Panel readiness endpoint: PASS (/readyz)\n'
  if systemctl is-active --quiet stepanel-root-broker.service; then printf '  Root broker: PASS\n'; else printf '  Root broker: CHECK (systemctl status stepanel-root-broker.service)\n'; fi
  if systemctl is-active --quiet stepanel-worker.service; then printf '  Backup worker service: PASS\n'; else printf '  Backup worker service: CHECK (systemctl status stepanel-worker.service)\n'; fi
  if (( route_ok )); then printf '  Local reverse-proxy route: PASS (%s)\n' "$route_url"; else printf '  Local reverse-proxy route: PENDING (test %s on this host)\n' "$route_url"; fi
  if (( trusted_ok )); then printf '  Locally trusted HTTPS: PASS (local request; external access is not tested)\n'; else printf '  Trusted HTTPS: PENDING (Caddy needs public DNS; Apache/OpenLiteSpeed needs TLS configured)\n'; fi
  printf '  Public DNS: PENDING (verify %s resolves to this server)\n' "$hostname"
  printf '  External login accessibility: PENDING (test https://%s from another network)\n' "$hostname"
  printf 'Core installed — public access has not been verified.\n'
}
