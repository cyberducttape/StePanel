#!/usr/bin/env bash
# Adapt an extracted previous-release tree for the upgrade smoke.
#
#   deploy/lab/upgrade-fixture.sh TREE MODE
#
# v0.6.0 and v0.7.0 cannot complete a fresh install as published on a
# current Ubuntu 24.04 host: they run their local database helper through
# sudo, which their own service sandbox (NoNewPrivileges) refuses. The smoke
# needs an installed previous release to upgrade, so:
#
#   helper     drops only the STEPANEL_DBCTL entry. Everything else, including
#              the systemd LoadCredential database-credential handoff the
#              upgrade must migrate, is as shipped. Used on a real guest.
#   container  also rewrites the credential handoff to the service-readable
#              file the current release uses, because the systemd container
#              cannot expose LoadCredential to the service.
set -Eeuo pipefail

tree=${1:?previous release tree is required}
mode=${2:?fixture mode (helper or container) is required}
[[ $mode == helper || $mode == container ]] || { echo "invalid fixture mode: $mode" >&2; exit 1; }
[[ -f $tree/install.sh && -f $tree/deploy/stepanel.service ]] || { echo "not a release tree: $tree" >&2; exit 1; }

# replace FILE SED_EXPRESSION DESCRIPTION applies one edit and fails if it
# changed nothing, so a fixture that no longer matches is reported instead of
# silently testing an unadapted tree.
replace() {
  local file=$1 expression=$2 description=$3 before
  before=$(sha256sum -- "$file")
  sed -i "$expression" "$file"
  [[ $(sha256sum -- "$file") != "$before" ]] || { echo "fixture adaptation did not apply: $description ($file)" >&2; exit 1; }
}

replace "$tree/install.sh" \
  's|^  if \[\[ "\$DB_LOCAL_HELPER" == "1" \]\]; then write_env STEPANEL_DBCTL|  if false; then write_env STEPANEL_DBCTL|' \
  'local database helper entry is not written'
# The historical application returned a generic 503 for route-helper errors
# and discarded the helper's bounded stderr. Preserve behavior while making
# failed pre-upgrade route setup diagnosable in the N-1 fixture logs.
replace "$tree/sites.go" \
  '/http.Error(w, "site helper rejected the route or webserver reload failed", http.StatusServiceUnavailable)/i\\		log.Printf("upgrade smoke route helper failure: %v", err)' \
  'historical route-helper errors are visible in the smoke log'
# Keep PHP-FPM's validation diagnostics in the job log when a historical pool
# fails. The release helper still rejects the same pool; only stderr redirection
# changes, so this cannot turn a failed setup into a passing fixture.
replace "$tree/deploy/integrations/stepanel-sitectl" \
  's#"$validator" -tt >/dev/null 2>&1 ||#"$validator" -tt >/dev/null ||#' \
  'historical PHP-FPM pool validation diagnostics are visible'
# v0.7 writes numeric values to php_admin_flag. PHP-FPM 8.3 requires the
# textual boolean spellings, so normalize these two default settings in the
# disposable previous-release fixture while preserving their values.
if grep -Fq 'php_admin_flag[opcache.enable] = $opcache_enabled' "$tree/deploy/integrations/stepanel-sitectl"; then
  replace "$tree/deploy/integrations/stepanel-sitectl" \
    's#php_admin_flag\[opcache.enable\] = \$opcache_enabled#php_admin_flag[opcache.enable] = on#; s#php_admin_flag\[display_errors\] = \$display_errors#php_admin_flag[display_errors] = off#' \
    'PHP-FPM 8.3 accepts the historical default boolean settings'
fi
if [[ $mode == container ]]; then
  replace "$tree/deploy/stepanel.service" \
    '/^LoadCredential=db-password:/d; s#Environment=STEPANEL_DB_PASSWORD_FILE=%d/db-password#Environment=STEPANEL_DB_PASSWORD_FILE=/etc/stepanel-db.password#' \
    'service reads the credential file directly'
  # v0.6.0 shipped a single panel service; only v0.7.0 has a separate worker.
  # Adapt every service present in that historical release without inventing
  # a service that the installed host never had.
  if [[ -f $tree/deploy/stepanel-worker.service ]]; then
    replace "$tree/deploy/stepanel-worker.service" \
      '/^LoadCredential=db-password:/d; s#Environment=STEPANEL_DB_PASSWORD_FILE=%d/db-password#Environment=STEPANEL_DB_PASSWORD_FILE=/etc/stepanel-db.password#' \
      'worker reads the credential file directly'
  fi
  replace "$tree/install.sh" \
    's/install -m 0600 -o root -g root "\$INSTALL_TXN\/stepanel-db.password"/install -m 0640 -o root -g "\$APP_USER" "\$INSTALL_TXN\/stepanel-db.password"/' \
    'credential file is readable by the service group'
fi
