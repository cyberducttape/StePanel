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
  local dns_mode=${7:-direct}

  printf '\nNext steps to open StePanel:\n'
  case "$dns_mode" in
    proxy) printf '1. Configure your CDN or reverse proxy to forward %s to this server on ports 80 and 443. Public DNS may resolve to the proxy rather than this host.\n' "$hostname" ;;
    nat) printf '1. Configure your NAT gateway or load balancer to forward %s on ports 80 and 443 to this server. Public DNS may resolve to the gateway rather than this host.\n' "$hostname" ;;
    *) printf '1. Point the A record for %s to this server. Add an AAAA record only if this host accepts public IPv6 traffic, and allow inbound ports 80 and 443.\n' "$hostname" ;;
  esac
  case "$web_server" in
    caddy)
      if [[ $dns_mode == direct ]]; then
        printf '2. Once public DNS resolves to this server and ports 80/443 are reachable, Caddy obtains HTTPS automatically. Open https://%s.\n' "$hostname"
      else
        printf '2. Once your proxy or gateway forwards public HTTPS traffic to Caddy and ports 80/443 are reachable, Caddy obtains HTTPS automatically. Open https://%s.\n' "$hostname"
      fi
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
  install_print_tunnel_access "$hostname"
  printf '3. Sign in at https://%s with the administrator password and authenticator code you configured.\n' "$hostname"
  printf '4. From another network, open https://%s/login. After it loads, record the check with: sudo stepanelctl install confirm-external-login\n' "$hostname"
  printf '5. Follow the First-run checklist to resolve host health, create or migrate a website, and verify its first recovery point.\n'
  printf 'If a service is unavailable, inspect it with: systemctl --no-pager status stepanel.service stepanel-worker.service stepanel-root-broker.service'
  [[ -z $web_service ]] || printf ' %s' "$web_service"
  [[ -z $database_service ]] || printf ' %s' "$database_service"
  printf '\nKeep /etc/ste-panel.env and your installer settings backed up securely; the backup encryption key is required for recovery.\n'
}

# install_dns_records HOSTNAME TYPE prints the public A or AAAA records for
# HOSTNAME, one per line. It asks public resolvers directly so /etc/hosts
# cannot make an unpublished name look ready. It fails when DNS could not be
# queried at all (no dig, or no answer from any resolver); an empty answer
# is success.
install_dns_records() {
  local hostname=$1 type=$2 resolver output
  command -v dig >/dev/null 2>&1 || return 2
  for resolver in 1.1.1.1 8.8.8.8; do
    if output=$(dig +short +time=2 +tries=1 "@$resolver" "$hostname" "$type" 2>/dev/null); then
      # +short also prints CNAME targets; keep only addresses.
      grep -E '^[0-9a-fA-F:.]+$' <<<"$output" | grep -E '[.:]' || true
      return 0
    fi
  done
  return 1
}

# Read the same routing classification table embedded by the Go setup guide.
# A direct route compares DNS with host addresses; proxy and NAT modes are
# explicitly unconfirmed because an origin cannot infer external forwarding.
install_dns_routing_policy() {
  local mode=${1:-direct}
  local script_root=${ROOT_DIR:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}
  local policy=$script_root/internal/setup/dns-routing-policy.tsv
  if [[ -r $policy ]]; then
    awk -F '\t' -v mode="$mode" '$0 !~ /^#/ && $1 == mode { print $2 "\t" $3; found=1; exit } END { if (!found) exit 1 }' "$policy" && return 0
  fi
  printf 'compare\tDNS should point directly to this server.\n'
}

# install_server_public_addresses TYPE prints this server's public IPv4 (A)
# or IPv6 (AAAA) addresses from its network interfaces, plus the configured
# STEPANEL_PUBLIC_IPV4 for hosts behind one-to-one NAT.
install_server_public_addresses() {
  local type=$1
  if [[ $type == A ]]; then
    [[ -z ${STEPANEL_PUBLIC_IPV4:-} ]] || printf '%s\n' "$STEPANEL_PUBLIC_IPV4"
    ip -o -4 addr show scope global 2>/dev/null | awk '{ sub(/\/.*/, "", $4); print $4 }' |
      grep -Ev '^(10\.|127\.|169\.254\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.|100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.)' || true
  else
    ip -o -6 addr show scope global 2>/dev/null | awk '{ sub(/\/.*/, "", $4); print $4 }' |
      grep -Eiv '^(f[cd]|2001:db8:)' || true
  fi
}

# install_print_public_dns_check HOSTNAME prints one "Public DNS" line, then
# a plain fix for each problem: no record, an A record pointing elsewhere,
# or an AAAA record when IPv6 visitors would reach another machine.
install_print_public_dns_check() {
  local hostname=${1:?panel hostname is required}
  local dns_mode=${2:-direct}
  local records_a records_aaaa server_a server_aaaa record
  local web_server=${3:-} certbot_available=${4:-0}
  local classification policy_summary
  local -a problems=()
  IFS=$'\t' read -r classification policy_summary < <(install_dns_routing_policy "$dns_mode")
  if ! records_a=$(install_dns_records "$hostname" A) || ! records_aaaa=$(install_dns_records "$hostname" AAAA); then
    if [[ $classification == compare ]]; then
      printf '  Public DNS: PENDING (could not query public DNS from this host; verify %s resolves to this server)\n' "$hostname"
    else
      printf '  Public DNS: PENDING (could not query public DNS from this host; verify the %s routing and forwarding configuration)\n' "$dns_mode"
    fi
    return 0
  fi
  if [[ $classification == unconfirmed ]]; then
    if [[ -z $records_a && -z $records_aaaa ]]; then
      printf '  Public DNS: ACTION NEEDED (%s has no public A or AAAA record; %s)\n' "$hostname" "$policy_summary"
    else
      printf '  Public DNS: UNCONFIRMED (DNS resolves; %s)\n' "$policy_summary"
    fi
    return 0
  fi
  server_a=$(install_server_public_addresses A | sort -u)
  server_aaaa=$(install_server_public_addresses AAAA | sort -u)
  if [[ -z $records_a && -z $records_aaaa ]]; then
    local target='this server'\''s public IPv4 address'
    [[ -z $server_a ]] || target=${server_a//$'\n'/ or }
    problems+=("$hostname has no A record yet. At your DNS provider, create an A record for $hostname pointing to $target.")
  elif [[ -n $records_a ]]; then
    if [[ -z $server_a ]]; then
      problems+=("$hostname points to ${records_a//$'\n'/, }, but this server's public IPv4 address is unknown (it may be behind NAT). Confirm that is its public address, or set STEPANEL_PUBLIC_IPV4.")
    else
      while IFS= read -r record; do
        grep -Fxq -- "$record" <<<"$server_a" ||
          problems+=("$hostname points to $record, which is not this server (${server_a//$'\n'/, }). Change the A record and remove any others.")
      done <<<"$records_a"
    fi
  fi
  if [[ -n $records_aaaa ]]; then
    while IFS= read -r record; do
      if [[ -z $server_aaaa ]]; then
        problems+=("$hostname has an AAAA (IPv6) record, $record, but this server has no public IPv6 address. Remove it: IPv6 visitors and certificate checks would reach another machine.")
      elif ! grep -Fixq -- "$record" <<<"$server_aaaa"; then
        problems+=("$hostname has a stale AAAA (IPv6) record, $record; this server's IPv6 address is ${server_aaaa//$'\n'/, }. Update or remove it.")
      fi
    done <<<"$records_aaaa"
  fi
  if (( ${#problems[@]} == 0 )); then
    printf '  Public DNS: PASS (%s resolves to this server)\n' "$hostname"
    return 0
  fi
  printf '  Public DNS: ACTION NEEDED\n'
  printf '    - %s\n' "${problems[@]}"
  case "$web_server" in
    caddy) printf '    Caddy can obtain HTTPS after public routing reaches this server and ports 80 and 443 are forwarded. DNS caching and provider updates may take longer than expected.\n' ;;
    apache)
      if [[ $certbot_available == 1 ]]; then printf '    After public routing reaches this server and ports 80 and 443 are open, issue the Apache certificate with sudo stepanel-certbot. DNS caching and provider updates may take longer than expected.\n'
      else printf '    Configure trusted TLS for Apache after DNS and port forwarding are ready. DNS caching and provider updates may take longer than expected.\n'; fi
      ;;
    openlitespeed) printf '    Configure a trusted certificate in OpenLiteSpeed after DNS and port forwarding are ready. DNS caching and provider updates may take longer than expected.\n' ;;
    *) printf '    DNS is only one prerequisite. HTTPS setup depends on the selected web server; DNS caching and provider updates may take longer than expected.\n' ;;
  esac
}

# install_print_tunnel_access HOSTNAME explains how to sign in before public
# DNS and HTTPS are ready, without opening the panel to the internet: an SSH
# tunnel to the loopback-only panel listener. Browsers treat
# http://localhost as a secure context, so the panel's Secure session
# cookies still work, and the traffic is encrypted by SSH.
install_print_tunnel_access() {
  local hostname=${1:?panel hostname is required}
  local user=${STEPANEL_ORIGINAL_SSH_USER:-${SUDO_USER:-EXISTING_SSH_USER}}
  local address=${STEPANEL_SSH_HOST:-} ssh_port=${STEPANEL_SSH_PORT:-22}
  local connection=${STEPANEL_ORIGINAL_SSH_CONNECTION:-${SSH_CONNECTION:-}}
  local server_address server_port
  local -a ssh_args=(ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:8090:127.0.0.1:8090)
  if [[ $connection =~ ^([^[:space:]]+)[[:space:]]+([0-9]+)[[:space:]]+([^[:space:]]+)[[:space:]]+([0-9]+)$ ]]; then
    server_address=${BASH_REMATCH[3]}
    server_port=${BASH_REMATCH[4]}
    [[ $user != root && $user != EXISTING_SSH_USER ]] || user=${STEPANEL_ORIGINAL_SSH_USER:-EXISTING_SSH_USER}
    [[ -n $address ]] || address=$server_address
    [[ ${STEPANEL_SSH_PORT:-} != '' ]] || ssh_port=$server_port
  fi
  [[ $user != root ]] || user=EXISTING_SSH_USER
  if [[ -z $address ]]; then
    address=$(install_server_public_addresses A | head -n 1)
  fi
  if [[ -z $address ]]; then
    address=$(install_server_public_addresses AAAA | head -n 1)
  fi
  [[ -n $address ]] || address=YOUR_SERVER_ADDRESS
  [[ $ssh_port =~ ^[0-9]+$ ]] && (( ssh_port >= 1 && ssh_port <= 65535 )) || ssh_port=22
  [[ $ssh_port == 22 ]] || ssh_args+=(-p "$ssh_port")
  [[ $address != *:* || $address == \[*\] ]] || address="[$address]"
  ssh_args+=("$user@$address")
  printf '   Need to sign in before DNS or HTTPS is ready? From your own computer, open an SSH tunnel:\n'
  printf '     %q' "${ssh_args[0]}"
  local arg
  for arg in "${ssh_args[@]:1}"; do printf ' %q' "$arg"; done
  printf '\n'
  if [[ $address == YOUR_SERVER_ADDRESS || $user == EXISTING_SSH_USER ]]; then
    printf '   The server could not confirm your remote SSH login details. Replace the placeholders with the same SSH alias, account, key and port you already use to connect; do not use the new StePanel account unless it already works for SSH. If your provider uses a browser console, keep that available as a fallback.\n'
  else
    printf '   This uses the address and SSH port observed for the current session when available. Confirm the SSH account and address match your normal working connection; the installer cannot verify client-side key or password access.\n'
  fi
  printf '   Then open http://localhost:8090 and sign in with your StePanel password and authenticator code. Close the tunnel with Ctrl-C when you are done.\n'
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
  local dns_mode=${4:-direct}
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
  if (( trusted_ok )); then
    printf '  Locally trusted HTTPS: PASS (local request; external access is not tested)\n'
  else
    case "$web_server" in
      caddy) printf '  Trusted HTTPS: PENDING (Caddy needs public DNS and ports 80/443 forwarded to this server)\n' ;;
      apache)
        if [[ $certbot_available == 1 ]]; then printf '  Trusted HTTPS: PENDING (issue the Apache certificate with sudo stepanel-certbot after DNS and port 80 are reachable)\n'
        else printf '  Trusted HTTPS: PENDING (configure trusted TLS for Apache after DNS and port forwarding are ready)\n'; fi
        ;;
      openlitespeed) printf '  Trusted HTTPS: PENDING (configure and verify a trusted certificate in OpenLiteSpeed)\n' ;;
      *) printf '  Trusted HTTPS: PENDING (configure trusted TLS for the selected web server)\n' ;;
    esac
  fi
  install_print_public_dns_check "$hostname" "$dns_mode" "$web_server" "$certbot_available"
  printf '  External login accessibility: PENDING (test https://%s from another network)\n' "$hostname"
  printf 'Core installed — public access has not been verified.\n'
}
