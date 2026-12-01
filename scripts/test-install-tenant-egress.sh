#!/usr/bin/env bash
# Contract for deploy/lib/install-tenant-egress.sh and the policy reader in
# stepanel-appctl: tenant code is denied private networks and metadata, keeps
# loopback and the host's nameservers, and gets only valid operator exceptions.
set -Eeuo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=../deploy/lib/install-tenant-egress.sh
. deploy/lib/install-tenant-egress.sh
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "tenant egress contract: $*" >&2; exit 1; }

cat > "$work/resolv.conf" <<'EOF'
# managed by NetworkManager
search example.internal
nameserver 10.0.0.2
nameserver 127.0.0.53
nameserver fe80::1%eth0
nameserver 10.0.0.2
options edns0
EOF
lines=$(install_tenant_egress_lines "$work/resolv.conf" "10.20.0.5, 192.168.50.0/24")
allow=$(sed -n 's/^IPAddressAllow=//p' <<<"$lines")
deny=$(sed -n 's/^IPAddressDeny=//p' <<<"$lines")
[[ $allow == "localhost 10.0.0.2 fe80::1 10.20.0.5 192.168.50.0/24" ]] || fail "allow list = '$allow'"
for range in 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 169.254.0.0/16 100.100.100.200/32 fc00::/7 fe80::/10; do
  [[ " $deny " == *" $range "* ]] || fail "deny list is missing $range: '$deny'"
done
[[ $(wc -l <<<"$lines") == 2 ]] || fail "expected exactly two policy lines: $lines"

# A loopback-only resolver adds nothing beyond localhost.
printf 'nameserver 127.0.0.53\n' > "$work/stub.conf"
[[ $(install_tenant_egress_lines "$work/stub.conf" "" | head -1) == "IPAddressAllow=localhost" ]] || fail 'loopback resolver was listed'
# A missing resolv.conf still yields a policy.
install_tenant_egress_lines "$work/missing.conf" "" | grep -qx 'IPAddressAllow=localhost' || fail 'missing resolv.conf broke the policy'

for bad in "10.0.0.300" "10.0.0.0/33" "db.internal" "fd00::/129" "10.0.0.1;IPAddressAllow=any" "any"; do
  if install_tenant_egress_lines "$work/stub.conf" "$bad" >/dev/null 2>&1; then
    fail "invalid allow-list entry '$bad' was accepted"
  fi
done

# Every policy line the installer writes must pass the appctl reader's check.
reader_pattern='^IPAddress(Allow|Deny)=[0-9A-Fa-f:./\ a-z]+$'
while IFS= read -r line; do
  [[ $line =~ $reader_pattern ]] || fail "appctl would reject the installer's line: $line"
done <<<"$lines"
grep -Fq "[[ \$line =~ ^IPAddress(Allow|Deny)=[0-9A-Fa-f:./\\ a-z]+\$ ]]" deploy/integrations/stepanel-appctl || fail 'appctl policy check changed; update this contract'
# The installed app lifecycle probe must isolate loopback IP egress from
# nftables owner routing by targeting a separate unmanaged listener.
grep -Fq 'loopback_port=$((port + 2))' deploy/lab/app-lifecycle-smoke.sh || fail 'app lifecycle probe does not choose a separate loopback port'
grep -Fq 'socket.create_connection(("127.0.0.1", int(sys.argv[1])), timeout=5).close()' deploy/lab/app-lifecycle-smoke.sh || fail 'app lifecycle probe no longer tests loopback connectivity'
grep -Fq '"$loopback_port" ) || {' deploy/lab/app-lifecycle-smoke.sh || fail 'app lifecycle probe targets the wrong listener'
# The allow list is a security boundary: addresses are parsed, not matched
# against a character class.
for good in ::1 :: fe80::1 2001:db8::1 2001:0db8:0000:0000:0000:0000:0000:0001 ::ffff:192.0.2.1 64:ff9b::192.0.2.33 1:2:3:4:5:6:7:8 1:2:3:4:5:6:192.0.2.1 fd00::/8 10.0.0.0/8 192.0.2.7; do
  install_tenant_egress_address_valid "$good" || fail "valid address '$good' was rejected"
done
for bad in :::: 1:::2 1::2::3 :1::2 1::2: 12345::1 1:2:3:4:5:6:7 1:2:3:4:5:6:7:8:9 1:2:3:4:5:6:7::8 g::1 ::1/129 1.2.3.4:: ::1.2.3 ::1.2.3.256 1:2:3:4:5:6:7:1.2.3.4 1::/64/1 256.1.1.1 10.0.0.0/33; do
  if install_tenant_egress_address_valid "$bad"; then fail "malformed address '$bad' was accepted"; fi
done
echo 'tenant egress contract passed'
