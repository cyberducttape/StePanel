#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin"
cat > "$work/bin/caddy" <<'EOF'
#!/usr/bin/env bash
set -Eeuo pipefail
[[ ${1:-} == adapt && ${2:-} == --config && ${4:-} == --adapter && ${5:-} == caddyfile ]] || exit 64
printf '%s\n' "${MOCK_CADDY_OUTPUT}"
if [[ -n ${MOCK_CADDY_STDERR:-} ]]; then printf '%s\n' "$MOCK_CADDY_STDERR" >&2; fi
exit "${MOCK_CADDY_STATUS:-0}"
EOF
chmod 0755 "$work/bin/caddy"
cat > "$work/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
set -Eeuo pipefail
cat <<PROPERTIES
Environment=
User=
Group=
WorkingDirectory=
RootDirectory=
RootImage=
PassEnvironment=
UnsetEnvironment=
SetLoginEnvironment=
NeedDaemonReload=no
ExecStart={ path=$MOCK_CADDY_PATH ; argv[]=$MOCK_CADDY_PATH run ; ignore_errors=no ; }
PROPERTIES
EOF
cat > "$work/bin/systemd-run" <<'EOF'
#!/usr/bin/env bash
set -Eeuo pipefail
while [[ $# -gt 0 && $1 != -- ]]; do shift; done
[[ $# -gt 0 ]] || exit 64
shift
exec "$@"
EOF
chmod 0755 "$work/bin/systemctl" "$work/bin/systemd-run"
export PATH="$work/bin:$PATH"
MOCK_CADDY_PATH=$(realpath "$work/bin/caddy")
export MOCK_CADDY_PATH
# shellcheck source=../deploy/lib/install-caddy-home-isolation.sh
. "$root/deploy/lib/install-caddy-home-isolation.sh"
config="$work/Caddyfile"
: > "$config"
checker="$root/deploy/lib/caddy-home-isolation-check.py"
service_runner="$root/deploy/lib/caddy-service-run.py"

export MOCK_CADDY_OUTPUT='{"apps":{"http":{"servers":{}}}}'
export MOCK_CADDY_STDERR='non-fatal caddy adaptation warning'
stepanel_caddy_home_isolation_preflight "$config" "$checker" "$service_runner" >"$work/out" 2>"$work/err"
grep -Fq 'non-fatal caddy adaptation warning' "$work/err"
unset MOCK_CADDY_STDERR

export MOCK_CADDY_OUTPUT='{"handler":"file_server","root":"/home/customer/public_html"}'
if stepanel_caddy_home_isolation_preflight "$config" "$checker" "$service_runner" >"$work/out" 2>&1; then
  echo 'Caddy home route was not rejected before ProtectHome migration' >&2
  exit 1
fi
grep -Fq '/home/customer/public_html' "$work/out"

export MOCK_CADDY_OUTPUT='{"handler":"file_server","root":"/homepage/site"}'
stepanel_caddy_home_isolation_preflight "$config" "$checker" "$service_runner"

export MOCK_CADDY_OUTPUT='{"handler":"reverse_proxy","transport":{"protocol":"fastcgi","root":"/var/www/views/site/public_html","env":{"SCRIPT_FILENAME":"/home/customer/public_html/{http.matchers.file.relative}","DOCUMENT_ROOT":"/home/customer/public_html"}}}'
stepanel_caddy_home_isolation_preflight "$config" "$checker" "$service_runner"

export MOCK_CADDY_OUTPUT='{"handler":"reverse_proxy","upstreams":[{"dial":"unix//home/customer/.stepanel/app.sock"}]}'
if stepanel_caddy_home_isolation_preflight "$config" "$checker" "$service_runner" >"$work/out" 2>&1; then
  echo 'Caddy Unix socket under /home was not rejected before ProtectHome migration' >&2
  exit 1
fi
grep -Fq 'unix//home/customer/.stepanel/app.sock' "$work/out"

export MOCK_CADDY_OUTPUT='{"apps":{"tls":{"certificates":{"load_folders":["/home/customer/certificates"]}}}}'
if stepanel_caddy_home_isolation_preflight "$config" "$checker" "$service_runner" >"$work/out" 2>&1; then
  echo 'Caddy certificate loader under /home was not rejected before ProtectHome migration' >&2
  exit 1
fi
grep -Fq '/home/customer/certificates' "$work/out"

reject_adapted_config() {
  local description=$1 output=$2 expected=$3
  export MOCK_CADDY_OUTPUT=$output
  if stepanel_caddy_home_isolation_preflight "$config" "$checker" "$service_runner" >"$work/out" 2>&1; then
    echo "$description was not rejected before ProtectHome migration" >&2
    exit 1
  fi
  grep -Fq -- "$expected" "$work/out"
}

reject_adapted_config 'normalized home path' \
  '{"root":"//home//customer/../customer/site"}' \
  '//home//customer/../customer/site'
reject_adapted_config 'home traversal in a certificate path' \
  '{"certificate":"/home/../srv/cert.pem"}' \
  '/home/../srv/cert.pem'

ln -s /home "$work/home-alias"
reject_adapted_config 'symlink alias to home' \
  "{\"root\":\"$work/home-alias/customer/site\"}" \
  "$work/home-alias/customer/site"

for field in client_certificate_file client_certificate_key_file root_ca_pem_files pem_files; do
  reject_adapted_config "TLS path field $field" \
    "{\"tls\":{\"$field\":[\"/home/customer/tls.pem\"]}}" \
    '/home/customer/tls.pem'
done

# Caddy has several less common file-reading fields. ProtectHome must cover
# each of them because they are all consumed by the service after restart.
for field in trusted_roots_pem_files template_file file_root insecure_secrets_log; do
  for protected in /home/customer /root/customer /run/user/1000; do
    reject_adapted_config "protected path field $field under $protected" \
      "{\"$field\":\"$protected/secret.pem\"}" \
      "$protected/secret.pem"
  done
done

# ACME issuer ca values are URLs, not filesystem paths. Caddy resolves this
# environment placeholder while provisioning the issuer; it must not be
# rejected by the filesystem path guard.
export MOCK_CADDY_OUTPUT='{"apps":{"tls":{"automation":{"policies":[{"issuers":[{"module":"acme","ca":"{env.ACME_DIRECTORY}"}]}]}}}}'
stepanel_caddy_home_isolation_preflight "$config" "$checker" "$service_runner"

reject_adapted_config 'unresolved leading Caddy environment path' \
  '{"root":"{env.HOME}/customer/site"}' \
  '{env.HOME}/customer/site'

reject_adapted_config 'unresolved leading request-time path placeholder' \
  '{"root":"{http.vars.site_root}"}' \
  '{http.vars.site_root}'

export MOCK_CADDY_OUTPUT='{"root":"/srv/{host}/site"}'
stepanel_caddy_home_isolation_preflight "$config" "$checker" "$service_runner"

export MOCK_CADDY_OUTPUT='not-json'
export MOCK_CADDY_STATUS=0
if stepanel_caddy_home_isolation_preflight "$config" "$checker" "$service_runner" >"$work/out" 2>&1; then
  echo 'Malformed adapted Caddy configuration was accepted' >&2
  exit 1
fi
grep -Fq 'adapted configuration could not be inspected' "$work/out"

export MOCK_CADDY_OUTPUT='parse failed'
export MOCK_CADDY_STATUS=1
if stepanel_caddy_home_isolation_preflight "$config" "$checker" "$service_runner" >"$work/out" 2>&1; then
  echo 'Caddy adaptation failure was not rejected before ProtectHome migration' >&2
  exit 1
fi
grep -Fq 'configuration could not be inspected' "$work/out"

echo 'Caddy home isolation preflight tests passed'
