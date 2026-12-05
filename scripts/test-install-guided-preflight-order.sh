#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
guided="$ROOT_DIR/scripts/install-guided.sh"
preflight_line=$(grep -n 'install-host-preflight.sh' "$guided" | cut -d: -f1)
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
echo 'guided host preflight ordering contract passed'
