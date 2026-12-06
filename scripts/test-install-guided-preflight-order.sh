#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
guided="$ROOT_DIR/scripts/install-guided.sh"
smoke_workflow="$ROOT_DIR/.github/workflows/install-smoke.yml"
preflight_line=$(grep -n 'install-host-preflight.sh' "$guided" | head -n1 | cut -d: -f1)
build_preflight_line=$(grep -n 'install-build-preflight.sh' "$guided" | cut -d: -f1)
toolchain_line=$(grep -n 'stepanel_prepare_go ' "$guided" | cut -d: -f1)
build_line=$(grep -n 'run_go build' "$guided" | head -n1 | cut -d: -f1)
package_preflight_line=$(grep -n -- '--package-preflight-only' "$guided" | head -n1 | cut -d: -f1)
caddy_build_line=$(grep -n 'scripts/build-caddy.sh' "$guided" | cut -d: -f1)

[[ -n $preflight_line && -n $build_preflight_line && -n $toolchain_line && -n $build_line && -n $package_preflight_line && -n $caddy_build_line ]]
(( preflight_line < toolchain_line && preflight_line < build_line ))
(( build_preflight_line < toolchain_line && build_preflight_line < build_line ))
(( package_preflight_line < caddy_build_line ))
grep -Fq 'Selected required and optional packages are available' "$ROOT_DIR/install.sh"
grep -Fq 'install_preflight_user_quotas /var/www /home' "$ROOT_DIR/scripts/install-host-preflight.sh"
grep -Fq 'install_guided_host_support' "$ROOT_DIR/scripts/install-host-preflight.sh"
grep -Fq 'install_preflight_systemd' "$ROOT_DIR/scripts/install-host-preflight.sh"
grep -Fq 'install_preflight_offsite' "$ROOT_DIR/scripts/install-host-preflight.sh"
grep -Fq 'command -v python3' "$ROOT_DIR/scripts/install-host-preflight.sh"
grep -Fq 'command -v ss' "$ROOT_DIR/scripts/install-host-preflight.sh"
grep -Fq 'install-doctor.sh' "$ROOT_DIR/scripts/install-host-preflight.sh"
grep -Fq 'install_doctor_finish' "$ROOT_DIR/scripts/install-host-preflight.sh"
grep -Fq "password_status=\$(passwd -S \"\$username\"" "$ROOT_DIR/scripts/bootstrap-root-user.sh"
grep -Fq "if [[ \$account_created == 1 ]]; then" "$ROOT_DIR/scripts/bootstrap-root-user.sh"
grep -Fq "elif [[ \$password_status != P && \$password_status != PS ]]; then" "$ROOT_DIR/scripts/bootstrap-root-user.sh"
grep -Fq 'This replaces its current login password. [y/N]' "$ROOT_DIR/scripts/bootstrap-root-user.sh"
for setup_path in \
  setup.go \
  'internal/password/**' \
  'internal/setup/**' \
  scripts/bootstrap-root-user.sh \
  scripts/get-stepanel.sh \
  scripts/install-build-preflight.sh \
  scripts/install-guided.sh \
  scripts/install-host-preflight.sh \
  scripts/prebuilt-binaries.sh; do
  grep -Fq "      - '$setup_path'" "$smoke_workflow" || {
    echo "installed-host smoke does not trigger for setup path $setup_path" >&2
    exit 1
  }
done
echo 'guided host preflight ordering contract passed'
