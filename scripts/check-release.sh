#!/usr/bin/env bash
set -eu

bash scripts/test-release-publication-order.sh
bash scripts/test-release-preflight-workflow.sh
bash scripts/test-release-channel.sh
bash scripts/test-verify-draft-release-assets.sh

version=$(sed -n 's/^const Version = "\([^"]*\)"$/\1/p' version.go)
if [ -z "$version" ]; then
  echo "version.go does not declare Version" >&2
  exit 1
fi

check_equal() {
  expected=$1
  actual=$2
  source_file=$3
  if [ "$actual" != "$expected" ]; then
    echo "$source_file declares version $actual, expected $expected" >&2
    exit 1
  fi
}

if ! grep -Eq '^[[:space:]]+write_env STEPANEL_ROOT_BROKER_SOCKET /run/stepanel-root-broker\.sock$' install.sh; then
  echo "install.sh does not configure the production root broker socket" >&2
  exit 1
fi
if ! grep -Eq '^[[:space:]]+write_env STEPANEL_BACKUP_ENCRYPTION_KEY "\$BACKUP_ENCRYPTION_KEY"$' install.sh; then
  echo "install.sh does not persist the backup encryption key" >&2
  exit 1
fi
if ! grep -Fqx '      - docs/**' .goreleaser.yaml ||
   ! grep -Fqx '      - deploy/**' .goreleaser.yaml ||
   ! grep -Fqx '      - scripts/get-stepanel.sh' .goreleaser.yaml ||
   ! grep -Fqx '      - PROGRESS.md' .goreleaser.yaml ||
   ! grep -Fqx '      - stepanelctl' .goreleaser.yaml ||
   ! grep -Fq 'scripts/get-stepanel.sh' scripts/verify-release-artifacts.sh; then
  echo "release archive does not package the setup/support documentation and installer assets" >&2
  exit 1
fi
if ! grep -Fq 'bash scripts/package-edge-bootstrap.sh "$DIST"' .github/workflows/edge-binaries.yml ||
   ! grep -Fq 'subject-path: dist/*.tar.gz' .github/workflows/edge-binaries.yml ||
   ! grep -Fq 'STEPANEL_GET_PINNED_COMMIT' scripts/get-stepanel.sh ||
   ! grep -Fq 'scripts/get-stepanel.sh' scripts/verify-release-artifacts.sh; then
  echo 'versioned and tested-source bootstrap artifacts are not packaged and attested' >&2
  exit 1
fi
bootstrap_package_line=$(grep -nF 'bash scripts/package-edge-bootstrap.sh "$DIST"' .github/workflows/edge-binaries.yml | cut -d: -f1)
bootstrap_attestation_line=$(grep -nF 'subject-path: dist/*.tar.gz' .github/workflows/edge-binaries.yml | cut -d: -f1)
bootstrap_upload_line=$(grep -nF 'gh release upload edge-builds --clobber dist/*.tar.gz dist/*.sha256' .github/workflows/edge-binaries.yml | cut -d: -f1)
bootstrap_pointer_line=$(grep -nF 'gh release upload edge-builds --clobber dist/edge-latest.txt' .github/workflows/edge-binaries.yml | cut -d: -f1)
if (( bootstrap_package_line >= bootstrap_attestation_line ||
      bootstrap_attestation_line >= bootstrap_upload_line ||
      bootstrap_upload_line >= bootstrap_pointer_line )) ||
   ! grep -Fq 'stepanel-bootstrap-$old.' .github/workflows/edge-binaries.yml; then
  echo 'Edge bootstrap must be packaged, attested, and uploaded before the pointer moves, with old archives pruned' >&2
  exit 1
fi
if ! grep -Fqx '    main: ./cmd/stepanelctl' .goreleaser.yaml ||
   ! grep -Fqx '    binary: stepanelctl' .goreleaser.yaml ||
   ! grep -Fq 'stepanelctl' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'install -m 0755 -o root -g root "$ROOT_DIR/stepanelctl" /usr/local/bin/stepanelctl' install.sh ||
   ! grep -Fqx '  /usr/local/bin/stepanelctl' install.sh ||
   ! grep -Fq 'go build -trimpath -ldflags="-s -w" -o /out/stepanelctl ./cmd/stepanelctl' Dockerfile ||
   ! grep -Fq 'COPY --from=build /out/stepanelctl /usr/local/bin/stepanelctl' Dockerfile ||
   ! grep -Fq 'docker exec stepanel-container-smoke stepanelctl help' .github/workflows/ci-integration.yml; then
  echo "release and native installation do not ship, verify, and transactionally install stepanelctl" >&2
  exit 1
fi
if ! grep -Fq 'docs/INSTALLATION.md' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'docs/lab-results/2026-11-20-six-host-install-smoke-059ba72.md' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-support-tier.sh' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-systemd-preflight.sh' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-quota-preflight.sh' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-package-preflight.sh' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-database-version-preflight.sh' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-change-plan.sh' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-env-file.sh' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-doctor.sh' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-first-login.sh' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-rollback.sh' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-optional-stacks.sh' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'deploy/lib/install-php-pool-migration.sh' scripts/verify-release-artifacts.sh; then
  echo "release artifact verification does not require the current installer support materials" >&2
  exit 1
fi
if ! grep -Fq '. "$ROOT_DIR/deploy/lib/install-first-login.sh"' install.sh ||
   ! grep -Fq 'install_print_first_login_steps "$PANEL_HOSTNAME"' install.sh ||
   ! grep -Fq 'scripts/test-install-first-login.sh' Makefile; then
  echo "installer does not provide tested post-install sign-in guidance" >&2
  exit 1
fi
if ! grep -Fq 'deploy/lib/install-doctor.sh' scripts/install-host-preflight.sh ||
   ! grep -Fq 'scripts/test-install-doctor.sh' Makefile; then
  echo "guided host preflight does not include the tested prerequisite doctor" >&2
  exit 1
fi
if ! grep -Fq 'stepanel" setup --help' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'where to write the installer settings' scripts/verify-release-artifacts.sh ||
   ! grep -Fq 'packaged guided installer reports host support before collecting setup answers' scripts/verify-release-artifacts.sh; then
  echo "release artifact verification is missing the packaged setup or guided-install contract" >&2
  exit 1
fi
if grep -Eq 'tar -tzf .*\|.*grep' scripts/verify-release-artifacts.sh; then
  echo "release artifact verification pipes tar listings into early-exit grep" >&2
  exit 1
fi
if grep -Fq 'sudoers_tmp' install.sh; then
  echo "install.sh still provisions a panel sudoers policy" >&2
  exit 1
fi
if ! grep -Fq 'There is no currently published stable release archive supported for a fresh' README.md ||
   ! grep -Fq 'No currently published stable release archive supports a fresh installation' docs/INSTALLATION.md ||
   grep -Eq '^release=v0\.7\.0$' README.md docs/INSTALLATION.md; then
  echo "first-install documentation recommends the known-broken v0.7.0 archive instead of the current-source Beta path" >&2
  exit 1
fi
if ! grep -Fq 'bounded file manager. Billing remains outside the beta customer boundary.' docs/FEATURES.md ||
   ! grep -Fq 'supports browsing, text editing, bounded file transfers' docs/FEATURES.md ||
   grep -Fq 'Customer-facing file manager' docs/FEATURES.md; then
  echo "feature matrix does not match the shipped customer file-manager scope" >&2
  exit 1
fi
if ! grep -Fq 'StePanel_${release#v}_linux_${arch}.tar.gz' docs/UPGRADE_v0.6.0_to_v0.7.0.md ||
   grep -Fq 'stepanel_${release#v}_linux_${arch}.tar.gz' docs/UPGRADE_v0.6.0_to_v0.7.0.md; then
  echo "v0.7.0 upgrade command does not match the published StePanel archive name" >&2
  exit 1
fi
if ! grep -Fqx '        run: make shell-contract-check' .github/workflows/ci-integration.yml; then
  echo "push integration CI does not execute installer and first-run shell contracts" >&2
  exit 1
fi
bash scripts/check-smoke-workflow-bounds.sh
if ! grep -Fq 'install_journal_record post_install planned retained "actions=$POST_INSTALL_PLAN_TEXT"' install.sh ||
   ! grep -Fq 'install_journal_record post_install started partial' deploy/lib/install-postcommit.sh ||
   ! grep -Fq 'install_journal_record post_install pending manual' deploy/lib/install-postcommit.sh ||
   ! grep -Fq 'install_journal_record post_install complete retained' deploy/lib/install-postcommit.sh; then
  echo "optional post-commit actions are not durably planned and individually journaled" >&2
  exit 1
fi
if ! grep -Fq 'if ! rm -f "$temporary"; then POST_COMMIT_CLEANUP_PENDING+=' install.sh ||
   ! grep -Fq 'if ! rm -rf "$INSTALL_TXN"; then POST_COMMIT_CLEANUP_PENDING+=' install.sh ||
   ! grep -Fq "echo 'post_install_cleanup_status=complete'" install.sh; then
  echo "post-commit transaction cleanup can still turn a committed install into a failed exit or hide leftovers" >&2
  exit 1
fi
core_activation_line=$(grep -nFx 'install_service_activation_start "$APP_USER" "$APP_DIR" "$APP_DIR/stepanel"' install.sh | cut -d: -f1 || true)
readiness_gate_line=$(grep -nFx 'if (( health_ready != 1 )); then' install.sh | cut -d: -f1 || true)
commit_line=$(grep -nFx 'INSTALL_COMMITTED=1' install.sh | cut -d: -f1 || true)
post_commit_plan_line=$(grep -nFx 'install_journal_record post_install planned retained "actions=$POST_INSTALL_PLAN_TEXT"' install.sh | cut -d: -f1 || true)
post_commit_action_line=$(grep -nF 'install_optional_postcommit_action stepanel-malware-guard' install.sh | cut -d: -f1 || true)
if [[ -z $core_activation_line || -z $readiness_gate_line || -z $post_commit_plan_line || -z $commit_line || -z $post_commit_action_line ]] ||
   (( core_activation_line >= readiness_gate_line || readiness_gate_line >= post_commit_plan_line || post_commit_plan_line >= commit_line || commit_line >= post_commit_action_line )); then
  echo "installer must activate core services and pass readiness before commit; optional actions must be planned before and attempted after commit" >&2
  exit 1
fi
if ! grep -Fq 'systemctl start --no-block stepanel.service stepanel-worker.service' deploy/lib/install-service-activation.sh ||
   ! grep -Fq 'systemctl is-active --quiet stepanel.service &&' deploy/lib/install-service-activation.sh ||
   ! grep -Fq 'systemctl is-active --quiet stepanel-worker.service &&' deploy/lib/install-service-activation.sh ||
   ! grep -Fq 'curl --noproxy ' deploy/lib/install-service-activation.sh; then
  echo "installer service activation must avoid an unbounded systemd start wait and require both units plus the panel readiness endpoint" >&2
  exit 1
fi
if ! grep -Fq 'install -d -m 0755 "$APP_DIR"' install.sh ||
   ! grep -Fq 'install_preflight_appctl_task_inventory \' install.sh ||
   ! grep -Fq '  "$ROOT_DIR/deploy/integrations/stepanel-appctl"' install.sh ||
   ! grep -Fq 'does not match the installer candidate' deploy/lib/install-appctl-preflight.sh; then
  echo "installer rollback must preserve panel WorkingDirectory access, and the app helper preflight must verify the exact published helper" >&2
  exit 1
fi
if ! grep -Fqx 'install -m 0644 "$ROOT_DIR/deploy/stepanel-root-broker.service" /etc/systemd/system/stepanel-root-broker.service' install.sh; then
  echo "install.sh does not install the root broker service" >&2
  exit 1
fi
if grep -Fq 'sudo NOPASSWD' docs/ROOT_BROKER_INTEGRATION.md; then
  echo "active root broker documentation still describes sudo as the native transport" >&2
  exit 1
fi
if ! grep -Fq 'Long-lived root daemon over a peer-authorized Unix socket' docs/ROOT_BROKER_INTEGRATION.md; then
  echo "root broker documentation does not describe the native socket boundary" >&2
  exit 1
fi
if grep -En 'helperCommandContext\([^)]*,[[:space:]]*[^)]*,[[:space:]]*[^)]*,[[:space:]]*"restore(-dump|-wordpress)?"' cpmove.go cpmove_host_steps.go cpmove_report.go wpress.go importer.go backup_restore.go staging.go >/dev/null; then
  echo "large database restore callsite bypasses the typed root broker" >&2
  exit 1
fi
if ! grep -Fqx 'install -d -m 0700 -o root -g root /var/lib/stepanel/recovery' install.sh; then
  echo "install.sh does not create root broker durable recovery storage" >&2
  exit 1
fi
if ! grep -Fqx 'chmod 0700 /var/lib/stepanel/recovery' install.sh; then
  echo "install.sh does not tighten root broker recovery storage permissions" >&2
  exit 1
fi
if ! grep -Fqx 'chown root:root /var/lib/stepanel/recovery' install.sh; then
  echo "install.sh does not restore root broker recovery storage ownership" >&2
  exit 1
fi
if ! grep -Fq -- '-recovery-root /var/lib/stepanel/recovery' deploy/stepanel-root-broker.service || grep -Eq '(^|[[:space:]])-recovery-root /var/www/sites/\.stepanel-recovery' deploy/stepanel-root-broker.service; then
  echo "root broker service does not use the separate root-owned recovery root" >&2
  exit 1
fi
if ! grep -Fq -- '-snapshot-recovery-root /var/www/sites/.stepanel-recovery' deploy/stepanel-root-broker.service; then
  echo "root broker service does not declare the panel snapshot recovery root" >&2
  exit 1
fi
for broker_unit in deploy/stepanel-root-broker.service deploy/lab/stepanel-root-broker.service; do
  if ! grep -Fxq 'AmbientCapabilities=CAP_SETUID CAP_SETGID' "$broker_unit"; then
    echo "$broker_unit does not retain the account-switching capabilities required by customer file operations" >&2
    exit 1
  fi
done
# The clone keeps its 2 GiB address-space and per-file limits and runs git as
# the unprivileged stepanel-git identity, never as root.
if ! grep -Fq "prlimit --as=2147483648 --fsize=\"\$max_file_bytes\" -- \\" deploy/integrations/stepanel-gitctl ||
   ! grep -Fq 'setpriv --reuid="$clone_uid" --regid="$clone_gid" --clear-groups --no-new-privs --inh-caps=-all --bounding-set=-all --' deploy/integrations/stepanel-gitctl ||
   grep -Fq 'fsize="$max_file_bytes" -- git ' deploy/integrations/stepanel-gitctl; then
  echo "private Git clone must preserve its 2 GiB address-space and per-file limits and run git as stepanel-git, not root" >&2
  exit 1
fi
if ! grep -Fq "'/dev/vdc /mnt/stepanel-enospc ext4 defaults 0 2' >> /etc/fstab" .github/workflows/quota-install-smoke.yml; then
  echo "quota smoke does not persist its ENOSPC volume across guest reboot" >&2
  exit 1
fi

# A tagged archive must pass the same packaged fresh-host install and WordPress
# recovery smoke as the recommended first-install profile before publication.
if ! grep -Fqx '  installer-smoke:' .github/workflows/release.yml ||
   ! grep -Fqx '    uses: ./.github/workflows/install-smoke.yml' .github/workflows/release.yml ||
   ! grep -Fqx '      host: ubuntu-24.04-caddy-mariadb' .github/workflows/release.yml ||
   ! grep -Fqx '      release_tag: ${{ github.ref_name }}' .github/workflows/release.yml ||
   ! grep -Fqx '    needs: installer-smoke' .github/workflows/release.yml; then
  echo "release publication is not gated on the exact tagged Ubuntu/Caddy/MariaDB installation and recovery smoke" >&2
  exit 1
fi

# Every build pins the same patched Go toolchain: go.mod's toolchain line
# (source builds), the Docker build image, and each workflow's setup-go.
toolchain=$(sed -n 's/^toolchain go\([0-9.]*\)$/\1/p' go.mod)
if [ -z "$toolchain" ]; then
  echo "go.mod does not pin a toolchain" >&2
  exit 1
fi
if ! grep -Fq "go${toolchain}:amd64)" scripts/go-toolchain.sh ||
   ! grep -Fq "go${toolchain}:arm64)" scripts/go-toolchain.sh; then
  echo "Go bootstrap does not follow go.mod toolchain $toolchain with verified Linux amd64/arm64 checksums" >&2
  exit 1
fi
if ! grep -Eq "^FROM (--platform=[^ ]+ )?golang:$toolchain-" Dockerfile; then
  echo "Dockerfile build image does not use Go $toolchain from go.mod" >&2
  exit 1
fi
if grep -En "go-version: *'[0-9.]+'|go_version: *\['[0-9.]+'\]" .github/workflows/*.yml | grep -Fv "'$toolchain'" >&2; then
  echo "workflow Go version pins above differ from go.mod toolchain $toolchain" >&2
  exit 1
fi

chart_version=$(sed -n 's/^version: \([^[:space:]]*\)$/\1/p' deploy/helm/stepanel/Chart.yaml)
chart_app_version=$(sed -n 's/^appVersion: "\([^"]*\)"$/\1/p' deploy/helm/stepanel/Chart.yaml)
openapi_version=$(sed -n 's/^  version: \([^[:space:]]*\)$/\1/p' docs/openapi.yaml)

check_equal "$version" "$chart_version" deploy/helm/stepanel/Chart.yaml
check_equal "$version" "$chart_app_version" deploy/helm/stepanel/Chart.yaml
check_equal "$version" "$openapi_version" docs/openapi.yaml

if ! grep -Eq "^## \[$version\]( |$)" CHANGELOG.md; then
  echo "CHANGELOG.md has no release heading for $version" >&2
  exit 1
fi

echo "release metadata is synchronized for v$version"
