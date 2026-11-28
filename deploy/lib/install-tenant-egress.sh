#!/usr/bin/env bash
# Tenant egress policy for units that run tenant code (site PHP-FPM, Node and
# Python apps, scheduled tasks). Tenant code may reach the public internet and
# loopback (local databases and caches), but not private or link-local
# networks: cloud instance metadata, other hosts on the LAN or VPC, or internal
# services. systemd applies IPAddressAllow before IPAddressDeny, so the allow
# list carries the exceptions:
#   - localhost (127.0.0.0/8, ::1);
#   - the host's nameservers from resolv.conf, which are often private (a VPC
#     resolver or LAN router) and without which every site loses DNS;
#   - STEPANEL_TENANT_EGRESS_ALLOW: comma- or space-separated private
#     addresses or CIDR ranges an operator permits, such as a remote database.

# Private, shared and link-local ranges denied to tenant code. 169.254.0.0/16
# covers every cloud metadata endpoint except Alibaba's, listed explicitly.
TENANT_EGRESS_DENY="10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 169.254.0.0/16 100.100.100.200/32 fc00::/7 fe80::/10"

# install_tenant_egress_ipv4_valid ADDRESS: four decimal octets, each 0-255.
install_tenant_egress_ipv4_valid() {
  local octet
  [[ $1 =~ ^([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})$ ]] || return 1
  for octet in "${BASH_REMATCH[@]:1}"; do (( 10#$octet <= 255 )) || return 1; done
}

# install_tenant_egress_ipv6_valid ADDRESS parses an IPv6 address as RFC 4291
# writes it: eight groups of one to four hex digits, at most one "::" standing
# for one or more zero groups, and optionally a dotted IPv4 address in place of
# the last two groups. A policy boundary must not accept what systemd would
# reject or misread (such as "::::" or "1:::2").
install_tenant_egress_ipv6_valid() {
  local address=$1 head tail group count=0 compressed=0 ipv4_groups=0
  local -a groups=()
  [[ $address == *:* && $address =~ ^[0-9A-Fa-f:.]+$ ]] || return 1
  if [[ $address == *::* ]]; then
    head=${address%%::*}; tail=${address#*::}
    [[ $tail != *::* ]] || return 1
    compressed=1
  else
    head=$address; tail=
  fi
  # A dotted IPv4 suffix may only end the address.
  if [[ $address == *.* ]]; then
    local last=${address##*:}
    install_tenant_egress_ipv4_valid "$last" || return 1
    ipv4_groups=2
    if (( compressed )) && [[ $tail == "$last" || -z $tail ]]; then
      [[ $tail == "$last" ]] || return 1
      tail=
    elif (( compressed )); then
      tail=${tail%:"$last"}
    else
      head=${head%:"$last"}
      [[ $head != "$address" ]] || return 1
    fi
  fi
  for part in "$head" "$tail"; do
    [[ -n $part ]] || continue
    [[ $part != :* && $part != *: ]] || return 1
    IFS=: read -ra groups <<< "$part"
    for group in "${groups[@]}"; do
      [[ $group =~ ^[0-9A-Fa-f]{1,4}$ ]] || return 1
      count=$((count + 1))
    done
  done
  count=$((count + ipv4_groups))
  if (( compressed )); then (( count <= 7 )); else (( count == 8 )); fi
}

# install_tenant_egress_address_valid ADDRESS succeeds for an IPv4 or IPv6
# address with an optional prefix length.
install_tenant_egress_address_valid() {
  local value=$1 address prefix
  address=${value%/*}
  prefix=
  [[ $value == */* ]] && prefix=${value#*/}
  [[ $value != */*/* ]] || return 1
  if install_tenant_egress_ipv4_valid "$address"; then
    [[ -z $prefix ]] || { [[ $prefix =~ ^[0-9]{1,2}$ ]] && (( 10#$prefix <= 32 )); } || return 1
    return 0
  fi
  if install_tenant_egress_ipv6_valid "$address"; then
    [[ -z $prefix ]] || { [[ $prefix =~ ^[0-9]{1,3}$ ]] && (( 10#$prefix <= 128 )); } || return 1
    return 0
  fi
  return 1
}

# install_tenant_egress_lines RESOLV_CONF ALLOW_LIST prints the IPAddressAllow
# and IPAddressDeny lines, or fails naming an invalid allow-list entry.
install_tenant_egress_lines() {
  local resolv=$1 allowlist=$2 allow="localhost" server entry
  if [[ -f $resolv ]]; then
    while read -r keyword server _; do
      [[ $keyword == nameserver ]] || continue
      server=${server%%%*}
      # Loopback resolvers (systemd-resolved, dnsmasq) are already allowed.
      [[ $server == 127.* || $server == ::1 ]] && continue
      install_tenant_egress_address_valid "$server" || continue
      [[ " $allow " == *" $server "* ]] || allow+=" $server"
    done < "$resolv"
  fi
  for entry in ${allowlist//,/ }; do
    install_tenant_egress_address_valid "$entry" || {
      echo "STEPANEL_TENANT_EGRESS_ALLOW contains an invalid address or range: $entry" >&2
      return 1
    }
    [[ " $allow " == *" $entry "* ]] || allow+=" $entry"
  done
  printf 'IPAddressAllow=%s\nIPAddressDeny=%s\n' "$allow" "$TENANT_EGRESS_DENY"
}
