#!/usr/bin/env bash
set -Eeuo pipefail
# Name the failing command for an unexpected exit; set -e otherwise stops the
# preflight silently. The rollback trap replaces this once it is armed.
trap 'printf "install.sh: line %s: command exited with status %s: %s\n" "$LINENO" "$?" "$BASH_COMMAND" >&2' ERR

INSTALL_STARTED_SECONDS=$SECONDS
install_phase() {
  printf 'installer phase [%s +%ss] %s\n' \
    "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$((SECONDS - INSTALL_STARTED_SECONDS))" "$*"
}

# Safety-invariant bypasses are for disposable lab hosts only. They are
# persisted only with an explicit --unsafe-lab argument, never because they
# happen to be in the ambient environment or a previous configuration.
UNSAFE_LAB=0
# --dry-run validates the configuration and prints the host plan without
# changing anything. --take-over-host is required before the installer stops
# or disables a web server that was already running or enabled on this host.
DRY_RUN=0
PACKAGE_PREFLIGHT_ONLY=0
TAKE_OVER_HOST=0
MIGRATE_WEB_SERVER=0
# --guided runs `stepanel setup` to collect and verify every setting, then
# installs after an explicit confirmation. --config FILE reads settings saved
# by `stepanel setup` (or written by hand in the same KEY="value" format).
GUIDED=0
SETUP_ONLY=0
# --confirm-plan shows the host change plan for saved settings (--config) or
# an upgrade and asks before changing anything, as --guided does. Without it
# a --config run stays unattended, for automation.
CONFIRM_PLAN=0
# --print-install-profile --config FILE prints the settings file's install
# profile and exits without changing anything. The guided wrapper uses it
# because a file this installer secured is root-owned 0600 and unreadable to
# the user running the wrapper.
PRINT_INSTALL_PROFILE=0
INSTALL_PROFILE_OPTION=""
CONFIG_FILE=""
INSTALL_USAGE=$'usage: sudo ./install.sh [--guided | --config FILE] [--confirm-plan] [--dry-run] [--take-over-host] [--migrate-web-server] [--staging-only] [--caddy-cache | --no-caddy-cache] [--unsafe-lab]\n       ./install.sh --help'
CADDY_CACHE_OPTION=""
while (( $# > 0 )); do
  case $1 in
    --unsafe-lab) UNSAFE_LAB=1 ;;
    --staging-only) INSTALL_PROFILE_OPTION=staging-only ;;
    --dry-run) DRY_RUN=1 ;;
    --package-preflight-only) PACKAGE_PREFLIGHT_ONLY=1 ;;
    --take-over-host) TAKE_OVER_HOST=1 ;;
    --migrate-web-server) MIGRATE_WEB_SERVER=1 ;;
    --caddy-cache)
      [[ $CADDY_CACHE_OPTION != 0 ]] || { echo "--caddy-cache and --no-caddy-cache cannot be combined ($INSTALL_USAGE)" >&2; exit 64; }
      CADDY_CACHE_OPTION=1; STEPANEL_CADDY_CACHE=1 ;;
    --no-caddy-cache)
      [[ $CADDY_CACHE_OPTION != 1 ]] || { echo "--caddy-cache and --no-caddy-cache cannot be combined ($INSTALL_USAGE)" >&2; exit 64; }
      CADDY_CACHE_OPTION=0; STEPANEL_CADDY_CACHE=0 ;;
    --guided) GUIDED=1 ;;
    --setup-only) SETUP_ONLY=1 ;;
    --confirm-plan) CONFIRM_PLAN=1 ;;
    --print-install-profile) PRINT_INSTALL_PROFILE=1 ;;
    --config)
      [[ $# -ge 2 && -n $2 ]] || { echo "--config requires a file ($INSTALL_USAGE)" >&2; exit 64; }
      CONFIG_FILE=$2; shift ;;
    --config=*) CONFIG_FILE=${1#--config=} ;;
    -h|--help) echo "$INSTALL_USAGE"; exit 0 ;;
    *) echo "unknown install argument: $1 ($INSTALL_USAGE)" >&2; exit 64 ;;
  esac
  shift
done
if [[ $EUID -ne 0 ]]; then echo "Run as root: sudo ./install.sh" >&2; exit 1; fi
if (( CONFIRM_PLAN )) && [[ ! -t 0 || ! -t 1 ]]; then
  echo "--confirm-plan needs an interactive terminal to ask before changing the host; omit it for unattended installs." >&2
  exit 64
fi
# Ask before the takeover and before any host change: always for --guided,
# and for saved settings or upgrades when --confirm-plan asks for it.
CONFIRM_HOST_CHANGES=0
if (( GUIDED || CONFIRM_PLAN )); then CONFIRM_HOST_CHANGES=1; fi
if (( PRINT_INSTALL_PROFILE )); then
  [[ -n $CONFIG_FILE ]] || { echo "--print-install-profile requires --config FILE ($INSTALL_USAGE)" >&2; exit 64; }
  command -v python3 >/dev/null 2>&1 || { echo 'python3 is required to read the settings file.' >&2; exit 1; }
  [[ $CONFIG_FILE == /* ]] || CONFIG_FILE="$PWD/$CONFIG_FILE"
  # shellcheck source=deploy/lib/install-env-file.sh
  . "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/deploy/lib/install-env-file.sh"
  profile_snapshot=$(read_settings_snapshot "$CONFIG_FILE" "${SUDO_UID:-0}") || exit $?
  unset STEPANEL_INSTALL_PROFILE
  load_env_snapshot "$profile_snapshot" "$CONFIG_FILE"
  printf '%s\n' "${STEPANEL_INSTALL_PROFILE:-production}"
  exit 0
fi
early_host_requirements=()
command -v python3 >/dev/null 2>&1 || early_host_requirements+=(python3)
command -v ss >/dev/null 2>&1 || early_host_requirements+=(ss)
if ((${#early_host_requirements[@]})); then
  printf 'Missing host inspection/setup requirements: %s\n' "${early_host_requirements[*]}" >&2
  if command -v apt-get >/dev/null 2>&1; then
    echo 'Install them with: apt-get update && apt-get install -y python3 iproute2' >&2
  elif command -v dnf >/dev/null 2>&1; then
    echo 'Install them with: dnf install -y python3 iproute' >&2
  else
    echo 'Install Python 3 and iproute2 (including ss) using this distribution package manager.' >&2
  fi
  exit 1
fi
SAFETY_BYPASS_VARS=(STEPANEL_SKIP_QUOTA_CHECK STEPANEL_SKIP_STARTUP_DB_RECONCILE STEPANEL_SKIP_STARTUP_HOST_RECONCILE STEPANEL_LAB_HTTP_COOKIES STEPANEL_LAB_DIRECT_ROOT_BROKER)
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [[ -n $CONFIG_FILE && $CONFIG_FILE != /* ]]; then CONFIG_FILE="$PWD/$CONFIG_FILE"; fi
APP_USER="stepanel"; APP_DIR="/opt/stepanel"; DATA_DIR="/var/lib/ste-panel"; ENV_FILE="/etc/ste-panel.env"
for required_binary in stepanel stepanel-root stepanelctl; do
  if [[ ! -f "$ROOT_DIR/$required_binary" || ! -x "$ROOT_DIR/$required_binary" ]]; then
    echo "Build the executable $required_binary binary before installing." >&2
    exit 1
  fi
done

. "$ROOT_DIR/deploy/lib/install-env-file.sh"
# shellcheck source=deploy/lib/install-apt.sh
. "$ROOT_DIR/deploy/lib/install-apt.sh"
. "$ROOT_DIR/deploy/lib/install-setup-user.sh"
. "$ROOT_DIR/deploy/lib/install-first-login.sh"
# shellcheck source=deploy/lib/install-host-inventory.sh
. "$ROOT_DIR/deploy/lib/install-host-inventory.sh"
# shellcheck source=deploy/lib/install-change-plan.sh
. "$ROOT_DIR/deploy/lib/install-change-plan.sh"
. "$ROOT_DIR/deploy/lib/install-systemd-preflight.sh"
. "$ROOT_DIR/deploy/integrations/stepanel-quota-state.sh"
. "$ROOT_DIR/deploy/lib/install-quota-preflight.sh"
# shellcheck source=deploy/lib/install-tenant-egress.sh
. "$ROOT_DIR/deploy/lib/install-tenant-egress.sh"
. "$ROOT_DIR/deploy/lib/install-lock.sh"
# shellcheck source=deploy/lib/install-php-pool-migration.sh
. "$ROOT_DIR/deploy/lib/install-php-pool-migration.sh"
# shellcheck source=deploy/lib/install-ssh-access-migration.sh
. "$ROOT_DIR/deploy/lib/install-ssh-access-migration.sh"

# Serialize authoritative state discovery and guided secret generation across
# separate source checkouts. Plain host-plan previews stay read-only; guided
# previews still lock while their wizard prepares settings.
if (( DRY_RUN == 0 || GUIDED == 1 )); then
  command -v flock >/dev/null 2>&1 || { echo 'flock is required for installation locking.' >&2; exit 1; }
  install_acquire_host_lock /run/stepanel-installer 0 0 || exit $?
fi
if (( DRY_RUN == 1 && GUIDED == 1 )); then
  echo 'Guided dry-run previews host installation changes; setup may save its settings and rclone may save provider credentials.'
fi

# shellcheck source=deploy/lib/install-leftovers.sh
. "$ROOT_DIR/deploy/lib/install-leftovers.sh"
case "$(STEPANEL_INSTALL_ENV_FILE=$ENV_FILE stepanel_install_leftovers)" in
  read-only)
    echo 'An earlier installation attempt stopped while only inspecting this host (its journal has no changes); continuing with a fresh installation.'
    ;;
  recovered)
    echo 'An operator reviewed and acknowledged the previous recovery journal; continuing with a fresh host preflight.'
    ;;
  ambiguous)
    if [[ -f "$ENV_FILE" ]]; then
      echo 'Installation state is ambiguous: the newest journal moved beyond read-only preflight but did not record a completed commit.' >&2
    else
      echo 'Installation state is ambiguous: host journals or StePanel files exist without /etc/ste-panel.env.' >&2
    fi
    echo 'Review the newest installer journal and docs/INSTALLER_RECOVERY.md before starting a fresh install or upgrade.' >&2
    exit 1
    ;;
esac

if (( GUIDED == 1 )); then
  [[ -z $CONFIG_FILE ]] || { echo "--guided and --config cannot be combined; --guided writes its own settings file." >&2; exit 64; }
  [[ -t 0 && -t 1 ]] || { echo "--guided needs an interactive terminal; use --config FILE for unattended installs." >&2; exit 64; }
  # shellcheck source=deploy/lib/install-support-tier.sh
  . "$ROOT_DIR/deploy/lib/install-support-tier.sh"
  install_guided_host_support
  if [[ -f "$ENV_FILE" ]]; then
    echo "StePanel is already installed on this server. Run 'sudo ./install.sh' to upgrade; your settings and keys are kept." >&2
    exit 1
  fi
  echo "Checking native host requirements before asking setup questions."
  if systemd_preflight=$(install_preflight_systemd); then
    echo "HOST REQUIREMENT: $systemd_preflight"
  else
    echo "BLOCKER: $systemd_preflight" >&2
    exit 1
  fi
  if (( UNSAFE_LAB == 0 )); then
    if quota_preflight=$(install_preflight_user_quotas /var/www /home); then
      install_print_quota_preflight "$quota_preflight"
    else
      echo "BLOCKER: $quota_preflight" >&2
      exit 1
    fi
  else
    echo "LAB OVERRIDE: user quota preflight skipped; hosted-site quota guarantees are disabled."
  fi
  CONFIG_FILE="$ROOT_DIR/stepanel-install.env"
  reuse_answers=n
  if [[ -f $CONFIG_FILE ]]; then
    read -r -p "Found saved setup answers in $CONFIG_FILE. Use them? [Y/n]: " reuse_answers
    [[ ${reuse_answers,,} == n* ]] && reuse_answers=n || reuse_answers=y
  fi
  if [[ $reuse_answers != y ]]; then
    force_setup=()
    [[ -f $CONFIG_FILE ]] && force_setup=(--force)
    if [[ $INSTALL_PROFILE_OPTION == staging-only ]]; then
      install_run_as_invoking_user "$ROOT_DIR/stepanel" setup --output "$CONFIG_FILE" --from-installer --staging-only "${force_setup[@]}" || exit $?
    else
      install_run_as_invoking_user "$ROOT_DIR/stepanel" setup --output "$CONFIG_FILE" --from-installer "${force_setup[@]}" || exit $?
    fi
  fi
  echo
fi
# On upgrades, retain the generated runtime configuration unless the operator
# explicitly supplied a replacement STEPANEL_* environment variable. Load it
# first so a saved first-install config cannot replace keys after another
# checkout completes the installation while this invocation waits for the lock.
if [[ -f "$ENV_FILE" ]]; then
  load_env_file "$ENV_FILE"
fi
CONFIG_SNAPSHOT=
if [[ -n $CONFIG_FILE ]]; then
  validate_settings_file "$CONFIG_FILE" || exit $?
  CONFIG_SNAPSHOT=$(read_settings_snapshot "$CONFIG_FILE" "${SUDO_UID:-0}") || exit $?
  load_env_snapshot "$CONFIG_SNAPSHOT" "$CONFIG_FILE"
fi
if (( SETUP_ONLY )); then
  (( GUIDED == 1 )) || { echo '--setup-only can only be used with an interactive --guided run.' >&2; exit 64; }
  if (( DRY_RUN )); then
    echo "Setup settings saved to $CONFIG_FILE. No host configuration was changed; the guided wrapper will now preview the host plan."
  else
    echo "Setup settings saved to $CONFIG_FILE. No host configuration was changed."
  fi
  exit 0
fi

requested_bypasses=()
for bypass_var in "${SAFETY_BYPASS_VARS[@]}"; do
  if [[ ${!bypass_var:-} == 1 ]]; then requested_bypasses+=("$bypass_var"); fi
done
if (( ${#requested_bypasses[@]} > 0 && UNSAFE_LAB == 0 )); then
  echo "Refusing to install with safety bypasses: ${requested_bypasses[*]}" >&2
  echo "They come from the environment or $ENV_FILE. Unset them for a production host," >&2
  echo "or rerun with --unsafe-lab on a disposable lab host." >&2
  exit 1
fi
if [[ ! -v STEPANEL_DB_PASSWORD ]]; then
  database_password_source=${STEPANEL_DB_PASSWORD_FILE:-/etc/stepanel-db.password}
  if [[ -e $database_password_source || -L $database_password_source ]]; then
    [[ -f $database_password_source && ! -L $database_password_source ]] || { echo 'Database password credential must be a regular file.' >&2; exit 1; }
    database_password_metadata=$(stat -c '%u:%G:%a' "$database_password_source")
    case "$database_password_metadata" in
      0:root:600|0:root:0600|0:"$APP_USER":640|0:"$APP_USER":0640) ;;
      *) echo "Database password credential must be root:root mode 0600 or root:$APP_USER mode 0640." >&2; exit 1 ;;
    esac
    [[ $(stat -c %s "$database_password_source") -le 4096 ]] || { echo 'Database password credential exceeds 4 KiB.' >&2; exit 1; }
    STEPANEL_DB_PASSWORD=$(<"$database_password_source")
  fi
fi

ADMIN_USERNAME="${STEPANEL_ADMIN_USERNAME:-admin}"; ADMIN_PASSWORD="${STEPANEL_ADMIN_PASSWORD:-}"; SESSION_SECRET="${STEPANEL_SESSION_SECRET:-}"
EXISTING_ADMIN_PASSWORD_HASH="${STEPANEL_ADMIN_PASSWORD_HASH:-}"
AUDIT_KEY="${STEPANEL_AUDIT_KEY:-}"
ENVIRONMENT_KEY="${STEPANEL_ENVIRONMENT_KEY:-}"
BACKUP_SIGNING_KEY="${STEPANEL_BACKUP_SIGNING_KEY:-}"
BACKUP_ENCRYPTION_KEY="${STEPANEL_BACKUP_ENCRYPTION_KEY:-}"
ADMIN_TOTP_SECRET="${STEPANEL_ADMIN_TOTP_SECRET:-}"
ACCOUNT_KEY="${STEPANEL_ACCOUNT_KEY:-}"
DB_ENGINE="${STEPANEL_DB_ENGINE:-}"; DB_VERSION="${STEPANEL_DB_VERSION:-default}"
INSTALL_DB_ADMIN="${STEPANEL_INSTALL_DB_ADMIN:-0}"
DB_ADMIN_URL="${STEPANEL_DB_ADMIN_URL:-}"
DB_ADMIN_ALLOW="${STEPANEL_DB_ADMIN_ALLOW:-127.0.0.1 ::1}"
DB_HOST="${STEPANEL_DB_HOST:-localhost}"; DB_USER="${STEPANEL_DB_USER:-}"; DB_PASSWORD="${STEPANEL_DB_PASSWORD:-}"
INSTALL_FAIL2BAN="${STEPANEL_INSTALL_FAIL2BAN:-0}"; FAIL2BAN_JAILS="${STEPANEL_FAIL2BAN_JAILS:-auto}"; FAIL2BAN_IGNORE_IP="${STEPANEL_FAIL2BAN_IGNORE_IP:-}"
FPM_LENS_BINARY="${STEPANEL_FPM_LENS_BINARY:-}"
INSTALL_MODSEC="${STEPANEL_INSTALL_MODSEC:-0}"; MODSEC_MODE="${STEPANEL_MODSEC_MODE:-DetectionOnly}"
INSTALL_MAIL="${STEPANEL_INSTALL_MAIL:-0}"
ACTIVATE_MAIL="${STEPANEL_ACTIVATE_MAIL:-0}"
INSTALL_FTP="${STEPANEL_INSTALL_FTP:-0}"; ACTIVATE_FTP="${STEPANEL_ACTIVATE_FTP:-0}"
FTP_PASSIVE_MIN="${STEPANEL_FTP_PASSIVE_MIN:-40100}"
FTP_PASSIVE_MAX="${STEPANEL_FTP_PASSIVE_MAX:-40200}"
FTP_CERT_FILE="${STEPANEL_FTP_CERT_FILE:-}"; FTP_KEY_FILE="${STEPANEL_FTP_KEY_FILE:-}"
INSTALL_NODE="${STEPANEL_INSTALL_NODE:-0}"; NODE_VERSIONS="${STEPANEL_NODE_VERSIONS:-20.18.0}"
# WordPress site creation needs WP-CLI; install the tested release by default.
INSTALL_WPCLI="${STEPANEL_INSTALL_WPCLI:-1}"
INSTALL_SECURITY="${STEPANEL_INSTALL_SECURITY:-0}"
INSTALL_TLS="${STEPANEL_INSTALL_TLS:-0}"
WEB_SERVER="${STEPANEL_WEBSERVER:-}"
WPRESS_EXTRACT="${STEPANEL_WPRESS_EXTRACT:-/usr/local/bin/wpress-extract}"
WPCLI="${STEPANEL_WPCLI:-/usr/local/bin/wp}"
PANEL_HOSTNAME="${STEPANEL_PANEL_HOSTNAME:-}"
DNS_MODE="${STEPANEL_DNS_MODE:-direct}"
STAGE_RETENTION_HOURS="${STEPANEL_STAGE_RETENTION_HOURS:-168}"
MIN_FREE_BYTES="${STEPANEL_MIN_FREE_BYTES:-1073741824}"
REQUIRE_OFFSITE_BACKUP="${STEPANEL_REQUIRE_OFFSITE_BACKUP:-0}"
INSTALL_PROFILE="${STEPANEL_INSTALL_PROFILE:-production}"
OFFSITE_OBJECT_LOCK="${STEPANEL_OFFSITE_OBJECT_LOCK:-0}"
AUDIT_CHECKPOINT_TARGET="${STEPANEL_AUDIT_CHECKPOINT_TARGET:-}"
AUDIT_CHECKPOINT_KEY_ID="${STEPANEL_AUDIT_CHECKPOINT_KEY_ID:-primary}"
AUDIT_CHECKPOINT_KEYRING_DIR="${STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR:-}"
AUDIT_CHECKPOINT_SIGNING_KEY="${STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY:-}"
MAX_UPLOAD_BYTES="${STEPANEL_MAX_UPLOAD_BYTES:-21474836480}"
MAX_ARCHIVE_ENTRIES="${STEPANEL_MAX_ARCHIVE_ENTRIES:-1000000}"
MAX_CONCURRENT_JOBS="${STEPANEL_MAX_CONCURRENT_JOBS:-2}"
unset STEPANEL_ADMIN_PASSWORD STEPANEL_SESSION_SECRET STEPANEL_DB_PASSWORD STEPANEL_DB_PASSWORD_FILE STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY
if [[ -z "$ADMIN_PASSWORD" && -z "$EXISTING_ADMIN_PASSWORD_HASH" && -t 0 ]]; then read -r -s -p "StePanel admin password: " ADMIN_PASSWORD; echo; fi
if [[ -z "$ADMIN_PASSWORD" && -z "$EXISTING_ADMIN_PASSWORD_HASH" ]]; then echo "Set STEPANEL_ADMIN_PASSWORD or run the installer interactively." >&2; exit 1; fi
if [[ -z "$SESSION_SECRET" ]]; then SESSION_SECRET="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"; fi
if [[ -n "$AUDIT_CHECKPOINT_KEYRING_DIR" && ( "$AUDIT_CHECKPOINT_KEYRING_DIR" != /* || "$AUDIT_CHECKPOINT_KEYRING_DIR" == *$'\n'* || "$AUDIT_CHECKPOINT_KEYRING_DIR" == *$'\r'* ) ]]; then
  echo 'STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR must be an absolute path without newlines.' >&2
  exit 1
fi
if [[ -e /etc/stepanel-audit.key || -L /etc/stepanel-audit.key ]]; then
  [[ -f /etc/stepanel-audit.key && ! -L /etc/stepanel-audit.key ]] || { echo '/etc/stepanel-audit.key must be a regular file.' >&2; exit 1; }
  audit_key_owner=$(stat -c %u /etc/stepanel-audit.key)
  audit_key_mode=$(stat -c %a /etc/stepanel-audit.key)
  [[ $audit_key_owner == 0 && $audit_key_mode =~ ^[0-7]{3,4}$ && $(( 8#$audit_key_mode & 077 )) == 0 ]] || { echo '/etc/stepanel-audit.key must be root-owned and mode 0600 or stricter.' >&2; exit 1; }
  existing_audit_key=$(< /etc/stepanel-audit.key)
  if [[ -z $AUDIT_KEY ]]; then AUDIT_KEY=$existing_audit_key; fi
  [[ $existing_audit_key == "$AUDIT_KEY" ]] || { echo 'Refusing to replace the audit key while an existing audit chain may depend on it.' >&2; exit 1; }
fi
if [[ -z "$AUDIT_KEY" ]]; then AUDIT_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"; fi
if [[ -z "$ENVIRONMENT_KEY" ]]; then ENVIRONMENT_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"; fi
if [[ -z "$BACKUP_SIGNING_KEY" ]]; then BACKUP_SIGNING_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"; fi
if [[ -z "$BACKUP_ENCRYPTION_KEY" ]]; then BACKUP_ENCRYPTION_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"; fi
if [[ -n "$ADMIN_PASSWORD" ]] && (( ${#ADMIN_PASSWORD} < 12 )); then echo "STEPANEL_ADMIN_PASSWORD must be at least 12 characters." >&2; exit 1; fi
if (( ${#SESSION_SECRET} < 32 )); then echo "STEPANEL_SESSION_SECRET must be at least 32 characters." >&2; exit 1; fi
if (( ${#AUDIT_KEY} < 32 )) || [[ $AUDIT_KEY == *$'\n'* || $AUDIT_KEY == *$'\r'* ]]; then echo 'STEPANEL_AUDIT_KEY must be at least 32 characters and contain no newlines.' >&2; exit 1; fi
if [[ -n "$AUDIT_CHECKPOINT_SIGNING_KEY" ]] && { (( ${#AUDIT_CHECKPOINT_SIGNING_KEY} < 32 )) || [[ $AUDIT_CHECKPOINT_SIGNING_KEY == *$'\n'* || $AUDIT_CHECKPOINT_SIGNING_KEY == *$'\r'* || $AUDIT_CHECKPOINT_SIGNING_KEY == "$AUDIT_KEY" || $AUDIT_CHECKPOINT_SIGNING_KEY == "$SESSION_SECRET" ]]; }; then echo 'STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY must be independent and contain at least 32 characters without newlines.' >&2; exit 1; fi
if (( ${#ENVIRONMENT_KEY} < 32 )) || [[ $ENVIRONMENT_KEY == *$'\n'* || $ENVIRONMENT_KEY == *$'\r'* ]]; then echo 'STEPANEL_ENVIRONMENT_KEY must be at least 32 characters and contain no newlines.' >&2; exit 1; fi
if (( ${#BACKUP_SIGNING_KEY} < 32 )) || [[ $BACKUP_SIGNING_KEY == *$'\n'* || $BACKUP_SIGNING_KEY == *$'\r'* ]]; then echo 'STEPANEL_BACKUP_SIGNING_KEY must be at least 32 characters and contain no newlines.' >&2; exit 1; fi
if (( ${#BACKUP_ENCRYPTION_KEY} < 32 )) || [[ $BACKUP_ENCRYPTION_KEY == *$'\n'* || $BACKUP_ENCRYPTION_KEY == *$'\r'* ]]; then echo 'STEPANEL_BACKUP_ENCRYPTION_KEY must be at least 32 characters and contain no newlines.' >&2; exit 1; fi
if [[ $AUDIT_KEY == "$SESSION_SECRET" ]]; then echo 'STEPANEL_AUDIT_KEY must differ from STEPANEL_SESSION_SECRET.' >&2; exit 1; fi
ADMIN_TOTP_SECRET=${ADMIN_TOTP_SECRET// /}
ADMIN_TOTP_SECRET=${ADMIN_TOTP_SECRET^^}
totp_remainder=$(( ${#ADMIN_TOTP_SECRET} % 8 ))
if [[ -n $ADMIN_TOTP_SECRET && ( ! $ADMIN_TOTP_SECRET =~ ^[A-Z2-7]{32,}$ || ! $totp_remainder =~ ^(0|2|4|5|7)$ ) ]]; then echo 'STEPANEL_ADMIN_TOTP_SECRET must be an unpadded base32 secret of at least 160 bits.' >&2; exit 1; fi
if [[ -z $ADMIN_TOTP_SECRET ]]; then echo 'Production installations require STEPANEL_ADMIN_TOTP_SECRET for administrator MFA.' >&2; exit 1; fi
if [[ ${#ACCOUNT_KEY} -lt 32 || "$ACCOUNT_KEY" == *$'\n'* || "$ACCOUNT_KEY" == *$'\r'* ]]; then echo 'Production installations require STEPANEL_ACCOUNT_KEY of at least 32 characters and no newlines.' >&2; exit 1; fi
if [[ ! "$ADMIN_USERNAME" =~ ^[a-zA-Z0-9._-]{1,64}$ || "$ADMIN_USERNAME" == *$'\n'* || "$ADMIN_USERNAME" == *$'\r'* ]]; then echo "Invalid admin username." >&2; exit 1; fi
# Tenant code may reach loopback, the host's nameservers and the public
# internet, but not private networks except STEPANEL_TENANT_EGRESS_ALLOW.
TENANT_EGRESS_ALLOW="${STEPANEL_TENANT_EGRESS_ALLOW:-}"
TENANT_EGRESS_LINES=$(install_tenant_egress_lines /etc/resolv.conf "$TENANT_EGRESS_ALLOW") || exit 1
if [[ -z "$PANEL_HOSTNAME" ]]; then
  for panel_config in /etc/apache2/sites-available/stepanel.conf /etc/httpd/conf.d/stepanel.conf /etc/caddy/stepanel.d/panel.caddy; do
    [[ -f $panel_config ]] || continue
    PANEL_HOSTNAME=$(awk 'tolower($1) == "servername" { print tolower($2); exit } NR == 1 && $1 ~ /^[A-Za-z0-9.-]+$/ && $2 == "{" { print tolower($1); exit }' "$panel_config")
    [[ -n $PANEL_HOSTNAME ]] && break
  done
fi
if [[ -z "$WEB_SERVER" && -t 0 ]]; then
  read -r -p "Web server [caddy/apache/openlitespeed] (caddy): " WEB_SERVER
fi
WEB_SERVER="${WEB_SERVER:-caddy}"
WEB_SERVER="${WEB_SERVER,,}"
if [[ "$WEB_SERVER" != "apache" && "$WEB_SERVER" != "openlitespeed" && "$WEB_SERVER" != "caddy" ]]; then echo "STEPANEL_WEBSERVER must be apache, openlitespeed, or caddy." >&2; exit 1; fi
if [[ "$WEB_SERVER" == "caddy" ]]; then
  if [[ -e /etc/caddy/stepanel-cache-disabled && ! -f /etc/caddy/stepanel-cache-disabled ]]; then
    echo 'The Caddy cache opt-out marker exists but is not a regular file; remove it or replace it with a regular file before upgrading.' >&2
    exit 1
  fi
  if [[ -n "${STEPANEL_CADDY_CACHE+x}" ]]; then
    [[ "$STEPANEL_CADDY_CACHE" == "0" || "$STEPANEL_CADDY_CACHE" == "1" ]] || { echo 'STEPANEL_CADDY_CACHE must be 0 or 1.' >&2; exit 1; }
    CADDY_CACHE_ENABLED=$STEPANEL_CADDY_CACHE
  elif [[ -f /etc/caddy/stepanel-cache-disabled ]]; then
    CADDY_CACHE_ENABLED=0
  else
    CADDY_CACHE_ENABLED=1
  fi
fi
if [[ "$WEB_SERVER" == "openlitespeed" && "$INSTALL_TLS" == "1" ]]; then echo 'STEPANEL_INSTALL_TLS is not integrated with OpenLiteSpeed; configure TLS separately for this webserver.' >&2; exit 1; fi
if [[ "$WEB_SERVER" == "openlitespeed" && "$INSTALL_MODSEC" == "1" ]]; then echo 'STEPANEL_INSTALL_MODSEC is currently supported only with Apache.' >&2; exit 1; fi
if [[ "$WEB_SERVER" == "caddy" && "$INSTALL_MODSEC" == "1" ]]; then echo 'STEPANEL_INSTALL_MODSEC is currently supported only with Apache.' >&2; exit 1; fi
if ! "$ROOT_DIR/stepanel" validate-domain "$PANEL_HOSTNAME"; then echo "Set STEPANEL_PANEL_HOSTNAME to a valid fully qualified domain name (for example panel.example.org). The setup guide and installer use the same validator." >&2; exit 1; fi
case "$DNS_MODE" in direct|proxy|nat) ;; *) echo "STEPANEL_DNS_MODE must be direct, proxy, or nat." >&2; exit 1 ;; esac
if [[ "$ADMIN_PASSWORD" == *$'\n'* || "$ADMIN_PASSWORD" == *$'\r'* || "$SESSION_SECRET" == *$'\n'* || "$SESSION_SECRET" == *$'\r'* || "$DB_PASSWORD" == *$'\n'* || "$DB_PASSWORD" == *$'\r'* ]]; then echo "Credentials may not contain newlines." >&2; exit 1; fi
if [[ "$DB_HOST" == *$'\n'* || "$DB_HOST" == *$'\r'* ]]; then echo "STEPANEL_DB_HOST may not contain newlines." >&2; exit 1; fi
if [[ -n "$DB_USER" && ! "$DB_USER" =~ ^[A-Za-z0-9_]{1,32}$ ]]; then echo "STEPANEL_DB_USER must contain only letters, numbers, and underscores." >&2; exit 1; fi
if [[ -n "$DB_USER" && -z "$DB_PASSWORD" ]]; then echo "STEPANEL_DB_PASSWORD is required when STEPANEL_DB_USER is set." >&2; exit 1; fi
if [[ "$WPRESS_EXTRACT" == *$'\n'* || "$WPRESS_EXTRACT" == *$'\r'* || "$WPCLI" == *$'\n'* || "$WPCLI" == *$'\r'* ]]; then echo "WordPress executable paths may not contain newlines." >&2; exit 1; fi
if [[ "$WPRESS_EXTRACT" != /* || "$WPCLI" != /* ]]; then echo "STEPANEL_WPRESS_EXTRACT and STEPANEL_WPCLI must be absolute executable paths in production." >&2; exit 1; fi
if [[ "$WPCLI" != /usr/local/bin/wp ]]; then echo "STEPANEL_WPCLI must be /usr/local/bin/wp: stepanel-appctl runs that fixed path as each site's user." >&2; exit 1; fi

if [[ "$INSTALL_FAIL2BAN" != "0" && "$INSTALL_FAIL2BAN" != "1" ]]; then echo "STEPANEL_INSTALL_FAIL2BAN must be 0 or 1." >&2; exit 1; fi
if [[ "$INSTALL_FAIL2BAN" == "1" && -z "$FAIL2BAN_IGNORE_IP" && -t 0 ]]; then read -r -p "Trusted management IPs/CIDRs for Fail2ban (required): " FAIL2BAN_IGNORE_IP; fi
if [[ "$INSTALL_FAIL2BAN" == "1" && -z "$FAIL2BAN_IGNORE_IP" ]]; then echo "Set STEPANEL_FAIL2BAN_IGNORE_IP before enabling Fail2ban; refusing an unattended lockout risk." >&2; exit 1; fi
if [[ "$FAIL2BAN_IGNORE_IP" == *$'\n'* || "$FAIL2BAN_IGNORE_IP" == *$'\r'* ]]; then echo "STEPANEL_FAIL2BAN_IGNORE_IP may not contain newlines." >&2; exit 1; fi
if [[ -n "$FPM_LENS_BINARY" && ! -x "$FPM_LENS_BINARY" ]]; then echo "STEPANEL_FPM_LENS_BINARY must point to an executable fpm-lens binary." >&2; exit 1; fi
if [[ "$REQUIRE_OFFSITE_BACKUP" == "1" ]] && ! command -v rclone >/dev/null 2>&1; then
  echo 'rclone is required before installing production StePanel with offsite backups enabled; install and configure it first.' >&2
  exit 1
fi
RCLONE_CONFIG=${RCLONE_CONFIG:-}
if [[ "$INSTALL_PROFILE" == "staging-only" ]]; then
  RCLONE_CONFIG=""
else
  if [[ -n "$RCLONE_CONFIG" && "$RCLONE_CONFIG" != /* ]]; then echo 'RCLONE_CONFIG must be an absolute path.' >&2; exit 1; fi
  if [[ -z "$RCLONE_CONFIG" ]] && command -v rclone >/dev/null 2>&1; then
    RCLONE_CONFIG=$(rclone config file 2>/dev/null | awk 'NF { path=$0 } END { sub(/^[[:space:]]+/, "", path); sub(/[[:space:]]+$/, "", path); print path }') || RCLONE_CONFIG=
  fi
fi
if [[ "$REQUIRE_OFFSITE_BACKUP" == "1" ]]; then
  [[ -n "$RCLONE_CONFIG" && "$RCLONE_CONFIG" == /* ]] || { echo 'Could not locate an absolute rclone configuration path. Run `sudo rclone config`, then retry.' >&2; exit 1; }
  [[ -f "$RCLONE_CONFIG" && ! -L "$RCLONE_CONFIG" ]] || { echo "RCLONE_CONFIG must be an existing regular, non-symlink file: $RCLONE_CONFIG" >&2; exit 1; }
  [[ $(stat -c %s "$RCLONE_CONFIG") -le 1048576 ]] || { echo 'RCLONE_CONFIG exceeds the 1 MiB installer limit.' >&2; exit 1; }
fi
if [[ "$INSTALL_MODSEC" != "0" && "$INSTALL_MODSEC" != "1" ]]; then echo "STEPANEL_INSTALL_MODSEC must be 0 or 1." >&2; exit 1; fi
if [[ "$MODSEC_MODE" != "Off" && "$MODSEC_MODE" != "DetectionOnly" && "$MODSEC_MODE" != "On" ]]; then echo "STEPANEL_MODSEC_MODE must be Off, DetectionOnly, or On." >&2; exit 1; fi
if [[ "$INSTALL_MAIL" != "0" && "$INSTALL_MAIL" != "1" ]]; then echo "STEPANEL_INSTALL_MAIL must be 0 or 1." >&2; exit 1; fi
if [[ "$ACTIVATE_MAIL" != "0" && "$ACTIVATE_MAIL" != "1" ]]; then echo "STEPANEL_ACTIVATE_MAIL must be 0 or 1." >&2; exit 1; fi
if [[ "$INSTALL_FTP" != "0" && "$INSTALL_FTP" != "1" ]]; then echo "STEPANEL_INSTALL_FTP must be 0 or 1." >&2; exit 1; fi
if [[ "$ACTIVATE_FTP" != "0" && "$ACTIVATE_FTP" != "1" ]]; then echo "STEPANEL_ACTIVATE_FTP must be 0 or 1." >&2; exit 1; fi
if [[ "$ACTIVATE_MAIL" == "1" && "$INSTALL_MAIL" != "1" ]]; then echo "STEPANEL_ACTIVATE_MAIL requires STEPANEL_INSTALL_MAIL=1." >&2; exit 1; fi
if [[ "$ACTIVATE_FTP" == "1" && "$INSTALL_FTP" != "1" ]]; then echo "STEPANEL_ACTIVATE_FTP requires STEPANEL_INSTALL_FTP=1." >&2; exit 1; fi
if [[ "$ACTIVATE_FTP" == "1" && ( ! -f "$FTP_CERT_FILE" || ! -r "$FTP_CERT_FILE" || ! -f "$FTP_KEY_FILE" || ! -r "$FTP_KEY_FILE" ) ]]; then echo "Activating FTP requires readable STEPANEL_FTP_CERT_FILE and STEPANEL_FTP_KEY_FILE for FTPS." >&2; exit 1; fi
if [[ "$ACTIVATE_FTP" == "1" && ( "$FTP_CERT_FILE" != /* || "$FTP_KEY_FILE" != /* || "$FTP_CERT_FILE" =~ [[:space:]] || "$FTP_KEY_FILE" =~ [[:space:]] ) ]]; then echo "FTPS certificate and key paths must be absolute and contain no whitespace." >&2; exit 1; fi
if [[ ! "$FTP_PASSIVE_MIN" =~ ^[0-9]+$ || ! "$FTP_PASSIVE_MAX" =~ ^[0-9]+$ || "$FTP_PASSIVE_MIN" -lt 1024 || "$FTP_PASSIVE_MAX" -gt 65535 || "$FTP_PASSIVE_MIN" -ge "$FTP_PASSIVE_MAX" ]]; then echo "STEPANEL_FTP_PASSIVE_MIN/MAX must define a valid increasing port range." >&2; exit 1; fi
if [[ "$INSTALL_NODE" != "0" && "$INSTALL_NODE" != "1" ]]; then echo "STEPANEL_INSTALL_NODE must be 0 or 1." >&2; exit 1; fi
if [[ "$INSTALL_WPCLI" != "0" && "$INSTALL_WPCLI" != "1" ]]; then echo "STEPANEL_INSTALL_WPCLI must be 0 or 1." >&2; exit 1; fi
if [[ "$INSTALL_SECURITY" != "0" && "$INSTALL_SECURITY" != "1" ]]; then echo "STEPANEL_INSTALL_SECURITY must be 0 or 1." >&2; exit 1; fi
if [[ "$INSTALL_TLS" != "0" && "$INSTALL_TLS" != "1" ]]; then echo "STEPANEL_INSTALL_TLS must be 0 or 1." >&2; exit 1; fi
if [[ ! "$STAGE_RETENTION_HOURS" =~ ^[1-9][0-9]*$ ]]; then echo "STEPANEL_STAGE_RETENTION_HOURS must be a positive integer." >&2; exit 1; fi
if [[ ! "$MIN_FREE_BYTES" =~ ^[1-9][0-9]*$ ]]; then echo "STEPANEL_MIN_FREE_BYTES must be a positive integer." >&2; exit 1; fi
if [[ ! $MAX_UPLOAD_BYTES =~ ^[1-9][0-9]*$ ]] || (( MAX_UPLOAD_BYTES > 21474836480 )); then echo 'STEPANEL_MAX_UPLOAD_BYTES must be between 1 and 21474836480.' >&2; exit 1; fi
if [[ ! $MAX_ARCHIVE_ENTRIES =~ ^[1-9][0-9]*$ ]] || (( MAX_ARCHIVE_ENTRIES > 1000000 )); then echo 'STEPANEL_MAX_ARCHIVE_ENTRIES must be between 1 and 1000000.' >&2; exit 1; fi
if [[ ! $MAX_CONCURRENT_JOBS =~ ^[1-9][0-9]*$ ]] || (( MAX_CONCURRENT_JOBS > 32 )); then echo 'STEPANEL_MAX_CONCURRENT_JOBS must be between 1 and 32.' >&2; exit 1; fi
if [[ "$INSTALL_PROFILE" != "production" && "$INSTALL_PROFILE" != "staging-only" ]]; then echo 'STEPANEL_INSTALL_PROFILE must be production or staging-only.' >&2; exit 1; fi
if [[ "$INSTALL_PROFILE_OPTION" == "staging-only" && "$INSTALL_PROFILE" != "staging-only" ]]; then echo '--staging-only requires setup settings saved with the staging-only profile.' >&2; exit 1; fi
if [[ "$INSTALL_PROFILE" == "staging-only" && $UNSAFE_LAB == 1 ]]; then echo 'The staging-only profile retains enforced quotas and cannot be combined with --unsafe-lab.' >&2; exit 1; fi
if [[ "$REQUIRE_OFFSITE_BACKUP" != "0" && "$REQUIRE_OFFSITE_BACKUP" != "1" ]]; then echo 'STEPANEL_REQUIRE_OFFSITE_BACKUP must be 0 or 1.' >&2; exit 1; fi
if [[ "$INSTALL_PROFILE" == "production" && "$REQUIRE_OFFSITE_BACKUP" != "1" ]]; then echo 'Production installations require STEPANEL_REQUIRE_OFFSITE_BACKUP=1.' >&2; exit 1; fi
if [[ "$INSTALL_PROFILE" == "staging-only" && ( "$REQUIRE_OFFSITE_BACKUP" != "0" || -n "${STEPANEL_OFFSITE_TARGET:-}" ) ]]; then echo 'Staging-only installs cannot claim offsite backup readiness; use STEPANEL_REQUIRE_OFFSITE_BACKUP=0 and leave STEPANEL_OFFSITE_TARGET unset.' >&2; exit 1; fi
if [[ "$REQUIRE_OFFSITE_BACKUP" == "1" && -z "${STEPANEL_OFFSITE_TARGET:-}" ]]; then echo 'STEPANEL_REQUIRE_OFFSITE_BACKUP=1 requires STEPANEL_OFFSITE_TARGET.' >&2; exit 1; fi
if [[ "$OFFSITE_OBJECT_LOCK" != "0" && "$OFFSITE_OBJECT_LOCK" != "1" ]]; then echo 'STEPANEL_OFFSITE_OBJECT_LOCK must be 0 or 1.' >&2; exit 1; fi
if [[ "$INSTALL_DB_ADMIN" != "0" && "$INSTALL_DB_ADMIN" != "1" ]]; then echo 'STEPANEL_INSTALL_DB_ADMIN must be 0 or 1.' >&2; exit 1; fi
[[ "$NODE_VERSIONS" =~ ^v?[0-9]+\.[0-9]+\.[0-9]+(,v?[0-9]+\.[0-9]+\.[0-9]+)*$ ]] || { echo "Invalid STEPANEL_NODE_VERSIONS." >&2; exit 1; }

# shellcheck source=/etc/os-release
source /etc/os-release
if command -v apt-get >/dev/null; then PKG="apt"; APACHE_SERVICE="apache2"; elif command -v dnf >/dev/null; then PKG="dnf"; APACHE_SERVICE="httpd"; else echo "Unsupported operating system: $ID" >&2; exit 1; fi
PROCPS_PACKAGE="$([[ "$PKG" == "dnf" ]] && printf procps-ng || printf procps)"

if [[ -z "${STEPANEL_DB_ENGINE:-}" && -t 0 ]]; then
  read -r -p "Database engine [mariadb/mysql/postgresql] (mariadb): " DB_ENGINE
fi
DB_ENGINE="${DB_ENGINE:-mariadb}"
DB_ENGINE="${DB_ENGINE,,}"
if [[ "$DB_ENGINE" != "mysql" && "$DB_ENGINE" != "mariadb" && "$DB_ENGINE" != "postgresql" ]]; then echo "STEPANEL_DB_ENGINE must be mysql, mariadb, or postgresql." >&2; exit 1; fi
if [[ -z "$DB_ADMIN_URL" ]]; then DB_ADMIN_URL="$([[ "$DB_ENGINE" == "postgresql" ]] && echo /phppgadmin || echo /phpmyadmin)"; fi
if [[ ! "$DB_ADMIN_URL" =~ ^/[A-Za-z0-9][A-Za-z0-9._~/-]*$ || "$DB_ADMIN_URL" == //* || "$DB_ADMIN_URL" == *//* || "$DB_ADMIN_URL" == *"/../"* || "$DB_ADMIN_URL" == *"/./"* || "$DB_ADMIN_URL" == *"/.." || "$DB_ADMIN_URL" == *"/." ]]; then echo 'STEPANEL_DB_ADMIN_URL must be a normalized local URL path beginning with /.' >&2; exit 1; fi
DB_ADMIN_ALLOW="${DB_ADMIN_ALLOW//,/ }"
for db_admin_network in $DB_ADMIN_ALLOW; do
  [[ "$db_admin_network" =~ ^[0-9A-Fa-f:.]+(/[0-9]{1,3})?$ ]] || { echo 'STEPANEL_DB_ADMIN_ALLOW must contain only IP addresses or CIDR networks.' >&2; exit 1; }
done
[[ -n "${DB_ADMIN_ALLOW// /}" ]] || { echo 'STEPANEL_DB_ADMIN_ALLOW must contain at least one trusted IP address or network.' >&2; exit 1; }
if [[ -z "${STEPANEL_DB_VERSION:-}" && -t 0 ]]; then
  read -r -p "${DB_ENGINE} version (default distro version): " DB_VERSION
fi
DB_VERSION="${DB_VERSION:-default}"
if [[ ! "$DB_VERSION" =~ ^(default|[0-9][0-9A-Za-z.+:~-]*)$ ]]; then echo "Invalid database version: $DB_VERSION" >&2; exit 1; fi
if [[ -n "$ADMIN_PASSWORD" ]]; then ADMIN_PASSWORD_HASH="$(printf '%s' "$ADMIN_PASSWORD" | "$ROOT_DIR/stepanel" hash-password)"; else ADMIN_PASSWORD_HASH="$EXISTING_ADMIN_PASSWORD_HASH"; fi
unset ADMIN_PASSWORD

if [[ "$DB_ENGINE" == "mysql" ]]; then DB_PACKAGE="mysql-server"; DB_PHP_PACKAGE="$([[ "$PKG" == "dnf" ]] && printf php-mysqlnd || printf php-mysql)"; DB_SERVICE="mysql"; elif [[ "$DB_ENGINE" == "mariadb" ]]; then DB_PACKAGE="mariadb-server"; DB_PHP_PACKAGE="$([[ "$PKG" == "dnf" ]] && printf php-mysqlnd || printf php-mysql)"; DB_SERVICE="mariadb"; else DB_PACKAGE="postgresql-server"; DB_PHP_PACKAGE="php-pgsql"; DB_SERVICE="postgresql"; fi
# --- Host preflight -------------------------------------------------------
# Everything above only reads and validates. Before the first host change,
# show what exists and what this run will change, and refuse to take over web
# servers the operator already runs unless --take-over-host was given.
case $WEB_SERVER in
  apache) SELECTED_WEB_SERVICE=$([[ "$PKG" == "apt" ]] && printf apache2 || printf httpd); WEB_PACKAGE=$SELECTED_WEB_SERVICE ;;
  openlitespeed) SELECTED_WEB_SERVICE=lsws; WEB_PACKAGE=openlitespeed ;;
  *) SELECTED_WEB_SERVICE=caddy; WEB_PACKAGE=caddy ;;
esac
web_service_state() {
  local active enabled
  active=$(systemctl is-active "$1" 2>/dev/null || true)
  enabled=$(systemctl is-enabled "$1" 2>/dev/null || true)
  [[ $active == active || $enabled == enabled ]] || return 1
  printf '%s (active: %s, enabled: %s)' "$1" "${active:-unknown}" "${enabled:-unknown}"
}
web_package_available() {
  if [[ "$PKG" == "apt" ]]; then
    dpkg-query -W -f='${Status}' "$1" 2>/dev/null | grep -q 'install ok installed' && return 0
    apt-cache policy "$1" 2>/dev/null | awk '$1 == "Candidate:" && $2 != "(none)" {found=1} END {exit(found ? 0 : 1)}'
  else
    rpm -q "$1" >/dev/null 2>&1 || dnf --quiet list --available "$1" >/dev/null 2>&1
  fi
}
PREEXISTING_WEB_SERVICES=()
MIGRATING_WEB_SERVICES=()
PRESERVED_INACTIVE_WEB_SERVICES=()
preflight_blockers=()
. "$ROOT_DIR/deploy/lib/install-service-state.sh"
. "$ROOT_DIR/deploy/lib/install-support-tier.sh"
. "$ROOT_DIR/deploy/lib/install-systemd-preflight.sh"
. "$ROOT_DIR/deploy/lib/install-package-preflight.sh"
. "$ROOT_DIR/deploy/lib/install-database-version-preflight.sh"
# When no repository provides the extension, keep the canonical name so the
# package preflight reports it with every other blocker instead of exiting.
if ! PHP_CURL_PACKAGE=$(install_php_curl_package "$PKG" web_package_available 2>/dev/null); then
  PHP_CURL_PACKAGE=php-curl
fi
MAIL_EXIM_SERVICE=$([[ "$PKG" == apt ]] && printf exim4 || printf exim)
MAIL_SPAM_SERVICE=spamd
INSTALL_HOST_SERVICES=(apache2 httpd caddy lsws "$MAIL_EXIM_SERVICE" dovecot "$MAIL_SPAM_SERVICE")
echo "StePanel host preflight"
install_support_tier "$ID" "$VERSION_ID" "$WEB_SERVER" "$DB_ENGINE"
if systemd_preflight=$(install_preflight_systemd); then
  echo "HOST REQUIREMENT: $systemd_preflight"
else
  preflight_blockers+=("$systemd_preflight")
fi
if namespace_preflight=$(install_preflight_mount_namespace); then
  echo "HOST REQUIREMENT: $namespace_preflight"
else
  preflight_blockers+=("$namespace_preflight")
fi
if (( UNSAFE_LAB == 0 )); then
  if quota_preflight=$(install_preflight_user_quotas /var/www /home); then
    install_print_quota_preflight "$quota_preflight"
  else
    preflight_blockers+=("$quota_preflight")
  fi
  PROJECT_QUOTAS_ACTIVE=0
  if stepanel_project_quota_active /var/www >/dev/null 2>&1; then
    PROJECT_QUOTAS_ACTIVE=1
    echo 'OPTIONAL HOST CAPABILITY: project quotas are active; Git deployment quotas can be enforced.'
  else
    echo 'OPTIONAL HOST CAPABILITY: project quotas are not active; Git deployments and release pipelines will be unavailable.'
    echo '  To enable them, mount /var/www with prjquota; ext4 also needs the project and quota filesystem features.'
    if [[ ${STEPANEL_GIT_DEPLOYMENTS_INTENDED:-0} == 1 ]]; then
      echo '  YOUR SELECTED FEATURES: Git deployments requested, but they will remain disabled until project quotas are active and verified. The installer will not weaken the required user quotas.'
    fi
  fi
fi
preflight_db_package=$DB_PACKAGE
preflight_packages=(php php-cli php-fpm "$DB_PHP_PACKAGE" "$PHP_CURL_PACKAGE" php-mbstring php-xml acl quota e2fsprogs xfsprogs tar gzip ca-certificates openssl git util-linux sudo logrotate nftables "$PROCPS_PACKAGE")
if [[ "$PKG" == apt ]]; then
  preflight_packages+=(curl)
  if [[ "$DB_ENGINE" == postgresql ]]; then
    preflight_db_package=postgresql
    preflight_packages+=(postgresql-contrib)
  fi
else
  if ! rpm -q curl >/dev/null 2>&1 && ! rpm -q curl-minimal >/dev/null 2>&1; then
    preflight_packages+=(curl-minimal)
  fi
  if command -v selinuxenabled >/dev/null 2>&1 && selinuxenabled; then
    preflight_packages+=(policycoreutils-python-utils)
  fi
fi
mapfile -d '' -t preflight_optional_packages < <(
  install_preflight_optional_packages "$PKG" "$DB_ENGINE" "$WEB_SERVER" \
    "$INSTALL_FAIL2BAN" "$INSTALL_MODSEC" "$INSTALL_MAIL" "$INSTALL_FTP" \
    "$INSTALL_DB_ADMIN" "$INSTALL_SECURITY" "$INSTALL_TLS"
)
preflight_packages+=("${preflight_optional_packages[@]}")
preflight_packages+=("$preflight_db_package" "$WEB_PACKAGE")
if package_preflight=$(install_preflight_packages web_package_available "${preflight_packages[@]}"); then
  echo "HOST REQUIREMENT: $package_preflight"
else
  preflight_blockers+=("$package_preflight")
fi
if database_version_preflight=$(install_preflight_database_version "$PKG" "$DB_ENGINE" "$DB_PACKAGE" "$DB_VERSION"); then
  echo "HOST REQUIREMENT: $database_version_preflight"
else
  preflight_blockers+=("$database_version_preflight")
fi
if (( PACKAGE_PREFLIGHT_ONLY == 1 )); then
  if (( ${#preflight_blockers[@]} > 0 )); then
    printf 'Package preflight cannot continue until these host requirements are resolved:\n' >&2
    printf '  %s\n' "${preflight_blockers[@]}" >&2
    exit 1
  fi
  echo 'Selected required and optional packages are available; the installer will repeat all host and package checks before making changes.'
  exit 0
fi
echo "DETECTED:"
if [[ "$INSTALL_PROFILE" == "staging-only" ]]; then
  echo '  STAGING ONLY: customer production data is prohibited; offsite backup readiness is disabled.'
else
  echo '  Production profile: verified offsite backups are required.'
fi
[[ -f "$ENV_FILE" ]] && echo "  existing StePanel installation ($ENV_FILE); this run is an upgrade"
selected_service_managed=0
stepanel_web_service_managed=0
if install_web_service_managed "$SELECTED_WEB_SERVICE" "$ENV_FILE" "$APP_DIR" "$DATA_DIR"; then
  selected_service_managed=1
  stepanel_web_service_managed=1
fi
for web_service in apache2 httpd caddy lsws; do
  install_capture_service_state "$web_service"
  if state=$(web_service_state "$web_service"); then
    echo "  web server $state"
    managed_web_service=0
    if install_web_service_managed "$web_service" "$ENV_FILE" "$APP_DIR" "$DATA_DIR"; then
      managed_web_service=1
      stepanel_web_service_managed=1
    fi
    if (( managed_web_service == 0 )); then
      if (( selected_service_managed == 1 )) && [[ $web_service != "$SELECTED_WEB_SERVICE" ]] && ! systemctl is-active --quiet "$web_service"; then
        PRESERVED_INACTIVE_WEB_SERVICES+=("$web_service")
        echo "  preserve unrelated inactive service $web_service (activation unchanged)"
      else
        PREEXISTING_WEB_SERVICES+=("$web_service")
      fi
    elif [[ "$web_service" != "$SELECTED_WEB_SERVICE" ]]; then
      MIGRATING_WEB_SERVICES+=("$web_service")
      if (( MIGRATE_WEB_SERVER == 0 )); then
        preflight_blockers+=("changing the managed web server from $web_service to $SELECTED_WEB_SERVICE requires --migrate-web-server")
      fi
    fi
  fi
done
for host_service in "$MAIL_EXIM_SERVICE" dovecot "$MAIL_SPAM_SERVICE"; do
  install_capture_service_state "$host_service"
done
if command -v ss >/dev/null 2>&1; then
  while IFS= read -r listener; do
    [[ -n $listener ]] || continue
    echo "  listener $listener"
    listener_process=${listener##*$'\t'}
    case $listener_process in
      *lshttpd*|*openlitespeed*) listener_service=lsws ;;
      *apache2*|*httpd*) listener_service=$([[ $PKG == apt ]] && printf apache2 || printf httpd) ;;
      *caddy*) listener_service=caddy ;;
      *) preflight_blockers+=("unknown process is listening on a required web port: $listener; stop it and rerun the installer"); continue ;;
    esac
    if [[ " ${PREEXISTING_WEB_SERVICES[*]} " != *" $listener_service "* && " ${MIGRATING_WEB_SERVICES[*]} " != *" $listener_service "* ]] && [[ $listener_service != "$SELECTED_WEB_SERVICE" || ! -f $ENV_FILE ]]; then
      preflight_blockers+=("port listener $listener is not verified as a StePanel-managed web server; inspect it and rerun with --take-over-host if it is safe to adopt")
    fi
  done < <(ss -H -ltnp '( sport = :80 or sport = :443 )' 2>/dev/null | awk '{print $4 "\t" $6}')
fi
if [[ -d /var/www ]]; then
  www_entries=$(install_count_directory_entries /var/www)
  site_entries=$(install_count_directory_entries /var/www/sites)
  echo "  /var/www: $www_entries entries; /var/www/sites: $site_entries sites"
fi
for vhost_dir in /etc/apache2/sites-enabled /etc/httpd/conf.d /etc/caddy /usr/local/lsws/conf/vhosts; do
  [[ -d $vhost_dir ]] && echo "  $vhost_dir: $(find "$vhost_dir" -mindepth 1 -maxdepth 1 2>/dev/null | wc -l) entries"
done
for db_service in mysql mariadb postgresql; do
  if state=$(web_service_state "$db_service"); then echo "  database $state"; fi
done
echo "  unix login accounts (uid >= 1000): $(awk -F: '$3 >= 1000 && $3 < 65534' /etc/passwd | wc -l)"
echo "PROPOSED CHANGES:"
echo "  INSTALL packages: php php-cli php-fpm $DB_PHP_PACKAGE $PHP_CURL_PACKAGE php-mbstring php-xml acl quota e2fsprogs xfsprogs tar gzip ca-certificates openssl git util-linux sudo logrotate nftables $PROCPS_PACKAGE $WEB_PACKAGE $DB_PACKAGE ${preflight_optional_packages[*]}"
db_installed_version=not-installed
db_candidate_version=unknown
db_plan_package=$DB_PACKAGE
if [[ "$DB_ENGINE" == postgresql && "$PKG" == apt ]]; then db_plan_package=postgresql; fi
if [[ "$PKG" == apt ]]; then
  db_installed_version=$(dpkg-query -W -f='${Version}' "$db_plan_package" 2>/dev/null || true)
  db_installed_version=${db_installed_version:-not-installed}
  # Informational only: a failed lookup (or apt-cache SIGPIPE when awk exits
  # early) must not abort the install, matching the dnf branch below.
  db_candidate_version=$(apt-cache policy "$db_plan_package" 2>/dev/null | awk '$1 == "Candidate:" {print $2; exit}' || true)
else
  db_installed_version=$(rpm -q --qf '%{VERSION}-%{RELEASE}.%{ARCH}' "$db_plan_package" 2>/dev/null || true)
  db_installed_version=${db_installed_version:-not-installed}
  if command -v dnf >/dev/null 2>&1; then
    db_candidate_version=$(dnf repoquery --latest-limit=1 --qf '%{version}-%{release}.%{arch}' "$db_plan_package" 2>/dev/null | head -n 1 || true)
  fi
fi
db_candidate_version=${db_candidate_version:-unknown}
if [[ "$DB_VERSION" == default ]]; then db_requested_version="package-manager default ($db_candidate_version)"; else db_requested_version=$DB_VERSION; fi
echo "  DATABASE CHANGE PLAN: engine=$DB_ENGINE package=$db_plan_package installed=$db_installed_version requested=$db_requested_version"
echo "  DATABASE RECOVERY PLAN: take and verify an engine-native backup before any server package or major-version change; installer rollback restores StePanel control-plane state, not customer database files or engine data directories"
if [[ -f "$ENV_FILE" ]]; then
  echo "  CONTROL-PLANE RECOVERY: installer snapshots the SQLite control-plane database before schema migration; see docs/STATE.md for restore and rollback steps"
fi
if [[ "$PKG" == "dnf" ]] && command -v selinuxenabled >/dev/null 2>&1 && selinuxenabled; then
  echo '  INSTALL SELinux policy tools: policycoreutils-python-utils'
fi
for web_service in "${PREEXISTING_WEB_SERVICES[@]}"; do
  echo "  STOP and DISABLE $web_service"
done
echo "  ENABLE and START $SELECTED_WEB_SERVICE, $DB_SERVICE, php-fpm, stepanel, stepanel-root-broker"
echo "  CREATE or UPDATE $APP_DIR, $DATA_DIR, /var/www/sites, $ENV_FILE, /usr/local/bin/stepanelctl, /usr/local/sbin/stepanel-*, systemd units"
install_print_optional_change_plan \
  "$WEB_SERVER" "$INSTALL_DB_ADMIN" "$INSTALL_MODSEC" "$MODSEC_MODE" \
  "$INSTALL_MAIL" "$ACTIVATE_MAIL" "$INSTALL_FTP" "$ACTIVATE_FTP" \
  "$INSTALL_SECURITY" "$INSTALL_FAIL2BAN" "$INSTALL_TLS" \
  "$INSTALL_NODE" "$NODE_VERSIONS"
# Upgrading a host StePanel already manages with the same web server: the
# operator consented to the takeover when StePanel was first installed, and
# any other web server present (for example Apache pulled in as a PHP package
# dependency on Debian/Ubuntu) cannot be serving, since StePanel's web server
# owns ports 80 and 443. Do not ask again.
if (( ${#PREEXISTING_WEB_SERVICES[@]} > 0 && TAKE_OVER_HOST == 0 && CONFIRM_HOST_CHANGES == 1 && DRY_RUN == 0 )); then
  echo "This server already runs: ${PREEXISTING_WEB_SERVICES[*]}."
  echo "StePanel needs ports 80 and 443, so the installer would stop and disable it."
  read -r -p "Stop and disable ${PREEXISTING_WEB_SERVICES[*]}? Only do this on a server dedicated to StePanel. [y/N]: " take_over_answer
  [[ ${take_over_answer,,} == y || ${take_over_answer,,} == yes ]] && TAKE_OVER_HOST=1
fi
if (( ${#PREEXISTING_WEB_SERVICES[@]} > 0 && TAKE_OVER_HOST == 0 )); then
  preflight_blockers+=("rerun with --take-over-host to stop and disable: ${PREEXISTING_WEB_SERVICES[*]}")
fi
if (( ${#preflight_blockers[@]} > 0 )); then
  echo "REFUSING TO CONTINUE:" >&2
  for blocker in "${preflight_blockers[@]}"; do echo "  $blocker" >&2; done
  exit 1
fi
if (( DRY_RUN == 1 )); then
  if (( GUIDED )); then
    echo "Host-plan preview complete. Guided setup settings are saved at $CONFIG_FILE; no host installation changes were made."
  else
    echo 'Host-plan preview complete; no host changes were made.'
  fi
  exit 0
fi
if (( CONFIRM_HOST_CHANGES == 1 )); then
  install_answer=
  read -r -p "Install StePanel with the changes above? [y/N]: " install_answer || install_answer=
  if [[ ${install_answer,,} != y && ${install_answer,,} != yes ]]; then
    if [[ -n $CONFIG_FILE ]]; then
      echo "Installation cancelled: no packages, services or configuration were changed. Your saved settings at $CONFIG_FILE can be reused;"
      print_install_settings_reuse_command "$CONFIG_FILE" "$ROOT_DIR/install.sh"
    else
      echo "Installation cancelled: no packages, services or configuration were changed."
    fi
    exit 0
  fi
fi

# Git deployment is an explicit feature choice. Do not let an operator who
# selected it discover only after installation that the host cannot enforce
# its staging quota. Project-quota setup may require offline filesystem work,
# so offer a safe pause instead of changing mount or filesystem features here.
if [[ ${STEPANEL_GIT_DEPLOYMENTS_INTENDED:-0} == 1 && ${PROJECT_QUOTAS_ACTIVE:-0} == 0 && $UNSAFE_LAB == 0 && $DRY_RUN == 0 ]]; then
  if [[ ! -t 0 ]]; then
    echo 'Git deployments were selected, but enforced project quotas are unavailable. Rerun interactively to configure project quotas first, continue without Git deployments, or stop.' >&2
    exit 1
  fi
  echo 'Git deployments were selected, but /var/www does not have verified project quotas.'
  echo 'Project quota setup depends on filesystem type and may require offline filesystem preparation.'
  git_quota_choice=
  read -r -p 'Choose: [c] pause and configure project quotas, [n] continue without Git deployments, [s] stop installation: ' git_quota_choice || git_quota_choice=s
  case ${git_quota_choice,,} in
    c|configure)
      echo 'Installation paused without host changes. Review the project-quota preparation instructions in docs/INSTALLATION.md, configure and verify project quotas, then rerun setup.'
      exit 2
      ;;
    n|no)
      STEPANEL_GIT_DEPLOYMENTS_INTENDED=0
      echo 'Continuing without Git deployments; the feature will remain unavailable until project quotas are configured and verified.'
      ;;
    s|stop|'' )
      echo 'Installation stopped before host changes.'
      exit 0
      ;;
    *)
      echo 'Choose c, n, or s. Installation stopped before host changes.' >&2
      exit 1
      ;;
  esac
fi

# Promote the already-reviewed config only after preview/confirmation and
# while holding the host lock. The descriptor check verifies it still matches
# the snapshot used to build this plan.
if [[ -n $CONFIG_FILE ]]; then
  secure_install_settings_file "$CONFIG_FILE" "$CONFIG_SNAPSHOT" || exit $?
fi

# Serialize the entire mutating install, including package installation and
# optional integrations. Apache helper operations use their own separate lock.
# shellcheck source=deploy/lib/vsftpd-config-validation.sh
. "$ROOT_DIR/deploy/lib/vsftpd-config-validation.sh"

# Keep an append-only record outside the rollback directory. Package-manager
# and host-service changes are not safely reversible, so a failed run must
# leave operators a durable account of its phase and recovery boundary.
upgrade_cli() {
  local tool_dir status=0 stale
  # Copies left by an installer that was killed.
  for stale in "$APP_DIR".upgrade-cli.*; do
    if [[ -d $stale && ! -L $stale ]]; then rm -rf -- "$stale"; fi
  done
  tool_dir=$(mktemp -d "$APP_DIR.upgrade-cli.XXXXXX")
  chmod 0755 "$tool_dir"
  install -m 0755 "$ROOT_DIR/stepanel" "$tool_dir/stepanel"
  runuser -u "$APP_USER" -- "$tool_dir/stepanel" "$@" || status=$?
  rm -rf -- "$tool_dir"
  return "$status"
}
# Refuse a busy upgrade before package scripts or service changes can run.
# Always clear the temporary drain; the transactional phase drains again
# immediately before stopping the services to close the admission race.
if [[ -f "$DATA_DIR/stepanel-control.db" ]] && systemctl is-active --quiet stepanel.service stepanel-worker.service; then
  upgrade_cli upgrade-preflight "$DATA_DIR/stepanel-control.db" || exit 1
  admission_status=0
  upgrade_cli upgrade-drain begin "$DATA_DIR/stepanel-control.db" "${STEPANEL_UPGRADE_DRAIN_SECONDS:-900}" || admission_status=$?
  upgrade_cli upgrade-drain end "$DATA_DIR/stepanel-control.db" || exit 1
  (( admission_status == 0 )) || exit "$admission_status"
fi
INSTALL_JOURNAL_DIR=/var/lib/stepanel/install-journal
if [[ -L /var/lib/stepanel || -L "$INSTALL_JOURNAL_DIR" ]]; then
  echo 'Refusing a symlinked installer journal path.' >&2
  exit 1
fi
# shellcheck source=deploy/lib/install-journal.sh
. "$ROOT_DIR/deploy/lib/install-journal.sh"
INSTALL_STATE_UPDATER="$ROOT_DIR/deploy/lib/update-install-state.py"
INSTALL_RESUME_INSTALLER="$ROOT_DIR/install.sh"
INSTALL_RESUME_SETTINGS="$CONFIG_FILE"
install_journal_validate_directory /var 0
install_journal_validate_directory /var/lib 0
if [[ -e /var/lib/stepanel ]]; then install_journal_validate_directory /var/lib/stepanel 0; fi
install -d -o root -g root -m 0700 "$INSTALL_JOURNAL_DIR"
INSTALL_JOURNAL="$INSTALL_JOURNAL_DIR/$(date -u +%Y%m%dT%H%M%SZ)-$$.tsv"
(umask 077; : > "$INSTALL_JOURNAL")
chmod 0600 "$INSTALL_JOURNAL"
# Consumed by the functions in the sourced journal library.
# shellcheck disable=SC2034
JOURNAL_FILE=$INSTALL_JOURNAL
install_journal_init
INSTALL_JOURNAL_TERMINAL=0
SELINUX_CONFIGURATION_STARTED=0
install_journal_record inventory started retained "os=$ID:$VERSION_ID package_manager=$PKG web_server=$WEB_SERVER database=$DB_ENGINE:$DB_VERSION"
install_journal_package() {
  local package=$1 state
  if [[ "$PKG" == apt ]]; then
    state=$(dpkg-query -W -f='${Version}' "$package" 2>/dev/null || true)
  else
    state=$(rpm -q --qf '%{VERSION}-%{RELEASE}.%{ARCH}' "$package" 2>/dev/null || true)
  fi
  [[ -n $state ]] || state=not_installed
  install_journal_record inventory package retained "$package=$state"
}
for web_service in apache2 httpd caddy lsws; do
  if state=$(web_service_state "$web_service"); then
    install_journal_record inventory observed retained "$web_service:$state"
  fi
done
for package in "$WEB_PACKAGE" "$DB_PACKAGE" php-fpm; do install_journal_package "$package"; done
install_journal_record preflight complete retained "take_over_host=$TAKE_OVER_HOST modsecurity=$INSTALL_MODSEC mail=$INSTALL_MAIL ftp=$INSTALL_FTP install_profile=$INSTALL_PROFILE panel_hostname=$PANEL_HOSTNAME offsite_target=${STEPANEL_OFFSITE_TARGET:-}"
install_journal_record dependency_installation started manual "package and repository changes are retained if this run fails"
install_journal_record configuration started partial "package scripts and subsequent host configuration may change services before the file transaction"
declare -A EARLY_PHP_POOL_BACKUPS=()
install_journal_on_exit() {
  local status=$? service recovery_detail
  local -a service_restore_failures=()
  trap - EXIT
  if (( status != 0 && INSTALL_JOURNAL_TERMINAL == 0 )); then
    if ((${#EARLY_PHP_POOL_BACKUPS[@]})) && ! restore_early_php_pool_snapshots; then
      service_restore_failures+=(php-fpm-pool-rollback)
      echo "Historical PHP-FPM pool rollback failed; snapshots remain in $EARLY_PHP_POOL_BACKUP_DIR" >&2
    elif ((${#EARLY_PHP_POOL_BACKUPS[@]})); then
      rm -rf -- "$EARLY_PHP_POOL_BACKUP_DIR" || echo "Could not remove PHP-FPM rollback snapshots: $EARLY_PHP_POOL_BACKUP_DIR" >&2
    fi
    for service in "${INSTALL_HOST_SERVICES[@]}"; do
      if ! install_restore_service_state "$service"; then
        service_restore_failures+=("$service")
        echo "Could not restore pre-install active/enabled state for $service; inspect it manually." >&2
      fi
    done
    recovery_detail="installer exited status=$status; inspect host services, packages and configuration; see docs/INSTALLER_RECOVERY.md"
    if (( ${#service_restore_failures[@]} )); then
      recovery_detail="installer exited status=$status; service state restoration failed for ${service_restore_failures[*]}; inspect packages and configuration; see docs/INSTALLER_RECOVERY.md"
    fi
    install_journal_record recovery required manual "$recovery_detail" || true
    echo "Installer stopped before commit; recovery journal: $INSTALL_JOURNAL" >&2
    echo 'Next steps: keep provider-console access; inspect the final journal records and `systemctl --failed`; follow docs/INSTALLER_RECOVERY.md before retrying.' >&2
    echo "  tail -n 40 '$INSTALL_JOURNAL'" >&2
    echo '  sudo systemctl --failed' >&2
    echo 'Packages, repository changes, database data directories, and some host configuration may remain even when StePanel files were rolled back.' >&2
  fi
  return "$status"
}
trap install_journal_on_exit EXIT

# Convert the historical PHP-FPM boolean spelling before package scripts can
# restart an upgraded PHP-FPM service. This conversion is semantic-preserving
# and remains in place if a later installer phase fails.
PHP_POOL_MIGRATION_CHANGED=0
LEGACY_PHP_POOL_CHANGED_COUNT=0
declare -A EARLY_PHP_POOL_VALIDATORS=()
EARLY_PHP_POOL_BACKUP_ROOT=/var/lib/stepanel/install-rollback
EARLY_PHP_POOL_BACKUP_DIR=
normalize_legacy_php_pool_file() {
  local pool_path=$1 mode version validator
  [[ -f $pool_path && ! -L $pool_path ]] || { echo "Refusing an unsafe StePanel PHP-FPM pool path: $pool_path" >&2; return 1; }
  grep -Fxq '; Managed by StePanel. Manual changes will be replaced.' "$pool_path" || return 0
  mode=$(stat -c '%a' -- "$pool_path") || return 1
  [[ $(stat -c '%u' -- "$pool_path") == 0 && $(( 8#$mode & 022 )) == 0 ]] || {
    echo "Refusing to migrate an unsafe StePanel PHP-FPM pool: $pool_path" >&2
    return 1
  }
  snapshot_early_php_pool "$pool_path" || return 1
  install_php_pool_normalize_legacy_flags "$pool_path" || return 1
  (( INSTALL_PHP_POOL_FLAGS_CHANGED )) || return 0
  case "$pool_path" in
    /etc/php/*/fpm/pool.d/stepanel-*.conf)
      version=${pool_path#/etc/php/}
      version=${version%%/*}
      validator=$(command -v "php-fpm$version") || {
        echo "php-fpm$version is required to validate the migrated pool before package scripts can restart PHP-FPM" >&2
        return 1
      }
      EARLY_PHP_POOL_VALIDATORS[$version]=$validator
      ;;
    /etc/php-fpm.d/stepanel-*.conf)
      validator=$(command -v php-fpm) || {
        echo 'php-fpm is required to validate the migrated pool before package scripts can restart PHP-FPM' >&2
        return 1
      }
      EARLY_PHP_POOL_VALIDATORS[default]=$validator
      ;;
    *)
      echo "Unexpected StePanel PHP-FPM pool path during pre-package migration: $pool_path" >&2
      return 1
      ;;
  esac
  PHP_POOL_MIGRATION_CHANGED=1
  LEGACY_PHP_POOL_CHANGED_COUNT=$((LEGACY_PHP_POOL_CHANGED_COUNT + 1))
}
for pool_path in /etc/php/*/fpm/pool.d/stepanel-*.conf /etc/php-fpm.d/stepanel-*.conf; do
  [[ -e $pool_path || -L $pool_path ]] || continue
  normalize_legacy_php_pool_file "$pool_path" || exit 1
done
if (( LEGACY_PHP_POOL_CHANGED_COUNT )); then
  for php_pool_version in "${!EARLY_PHP_POOL_VALIDATORS[@]}"; do
    php_pool_validator=${EARLY_PHP_POOL_VALIDATORS[$php_pool_version]}
    php_pool_validation_log="$INSTALL_JOURNAL_DIR/php-fpm-pre-package-$php_pool_version.log"
    install_php_pool_validate_config "$php_pool_validator" "$php_pool_validation_log" \
      'before package scripts can restart the service' || exit 1
  done
  install_journal_record configuration legacy_php_pool_flags_migrated retained \
    "normalized and validated historical PHP-FPM booleans in $LEGACY_PHP_POOL_CHANGED_COUNT pool(s) before package scripts can restart the service; boolean values are unchanged"
fi

install_phase "installing base PHP and host utility packages"
# apt_update retries apt-get update. An Ubuntu mirror in the middle of a sync
# briefly serves index files whose size does not match its Release file
# ("Mirror sync in progress?"), which would otherwise abort the install.
apt_update() {
  local attempt
  for attempt in 1 2 3 4; do
    # APT can return success when one mirror index failed and then retain an
    # incomplete package index set. Treat any failed source as an update
    # failure so a subsequent install cannot report misleading dependency
    # conflicts from stale metadata.
    apt-get -o APT::Update::Error-Mode=any -o Acquire::Retries=3 update && return 0
    (( attempt < 4 )) || break
    echo "apt-get update failed (attempt $attempt of 4); retrying in $((attempt * 30)) seconds" >&2
    sleep $((attempt * 30))
  done
  return 1
}
if [[ "$PKG" == "apt" ]]; then export DEBIAN_FRONTEND=noninteractive; apt_update; install_apt_packages php php-cli php-fpm "$DB_PHP_PACKAGE" "$PHP_CURL_PACKAGE" php-mbstring php-xml acl quota e2fsprogs xfsprogs tar gzip ca-certificates openssl curl git util-linux sudo logrotate nftables "$PROCPS_PACKAGE"
else
  # Rocky/Alma cloud images may ship the full curl package while minimal
  # images ship curl-minimal. They provide conflicting binaries, so do not
  # ask DNF to install curl-minimal when either provider is already present.
  RHEL_CURL_PACKAGES=(curl-minimal)
  if rpm -q curl >/dev/null 2>&1 || rpm -q curl-minimal >/dev/null 2>&1; then RHEL_CURL_PACKAGES=(); fi
  RHEL_SELINUX_PACKAGES=()
  if command -v selinuxenabled >/dev/null 2>&1 && selinuxenabled; then RHEL_SELINUX_PACKAGES+=(policycoreutils-python-utils); fi
  dnf install -y php php-cli php-fpm "$DB_PHP_PACKAGE" "$PHP_CURL_PACKAGE" php-mbstring php-xml acl quota e2fsprogs xfsprogs tar gzip ca-certificates openssl "${RHEL_CURL_PACKAGES[@]}" "${RHEL_SELINUX_PACKAGES[@]}" git util-linux sudo logrotate nftables "$PROCPS_PACKAGE"
fi
if ! php -r 'exit(extension_loaded("curl") ? 0 : 1);'; then
  echo 'The installed PHP runtime does not have the curl extension enabled; inspect the PHP package selection and module configuration before retrying.' >&2
  exit 1
fi
install_phase "base PHP and host utility packages installed"
if (( UNSAFE_LAB == 0 )); then
  # Use filesystem-native status reporting: ext4 uses quotaon state output,
  # while XFS reports accounting and enforcement through xfs_quota.
  # shellcheck source=deploy/integrations/stepanel-quota-state.sh
  . "$ROOT_DIR/deploy/integrations/stepanel-quota-state.sh"
  if ! stepanel_user_quota_active /var/www; then
    echo 'production requires active, enforced user quotas on /var/www.' >&2
    exit 1
  fi
  # Hosting-account homes hold placed sites (ADR-0007); account quotas are
  # applied to the filesystem holding /home.
  home_mount=$(findmnt -no TARGET -T /home 2>/dev/null || true)
  if [[ -z $home_mount ]] || ! stepanel_user_quota_active "$home_mount"; then
    echo "production requires active, enforced user quotas on the filesystem holding /home (${home_mount:-unknown})." >&2
    exit 1
  fi
  # Git deployments and release pipelines need project quotas on the staging
  # filesystem and refuse to run without them; say so before installing.
  if ! stepanel_project_quota_active /var/www; then
    echo 'warning: enforced project quotas are not active on /var/www, so Git deployments and release pipelines will be refused.' >&2
    echo '  Mount /var/www with prjquota; ext4 also needs the project and quota features.' >&2
  fi
fi
install_phase "installing selected web server: $WEB_SERVER"
if [[ "$WEB_SERVER" == "apache" ]]; then
  if [[ "$PKG" == "apt" ]]; then install_apt_packages apache2; APACHE_SERVICE=apache2; else dnf install -y httpd; APACHE_SERVICE=httpd; fi
elif [[ "$WEB_SERVER" == "openlitespeed" ]]; then
  LSWSCTRL="$(command -v lswsctrl 2>/dev/null || printf /usr/local/lsws/bin/lswsctrl)"
  if [[ ! -x "$LSWSCTRL" ]]; then
    web_package_available openlitespeed || { echo 'OpenLiteSpeed was selected but no configured repository provides it; configure the OpenLiteSpeed repository first.' >&2; exit 1; }
    if [[ "$PKG" == "apt" ]]; then openlitespeed_install=(install_apt_packages openlitespeed); else openlitespeed_install=(dnf install -y openlitespeed); fi
    "${openlitespeed_install[@]}" || { echo 'Installing OpenLiteSpeed failed; check the OpenLiteSpeed repository configuration and the package manager output above.' >&2; exit 1; }
  fi
  [[ -x "$LSWSCTRL" ]] || { echo 'OpenLiteSpeed was selected but lswsctrl is unavailable; configure the OpenLiteSpeed repository first.' >&2; exit 1; }
  APACHE_SERVICE=lsws
else
  web_package_available caddy || { echo 'Caddy was selected but no configured repository provides it; configure the Caddy repository first.' >&2; exit 1; }
  if [[ "$PKG" == "apt" ]]; then caddy_install=(install_apt_packages caddy); else caddy_install=(dnf install -y caddy); fi
  "${caddy_install[@]}" || { echo 'Installing Caddy failed; check the Caddy repository configuration and the package manager output above.' >&2; exit 1; }
  command -v caddy >/dev/null 2>&1 || { echo 'Caddy was selected but the caddy executable is unavailable; configure the Caddy repository first.' >&2; exit 1; }
  [[ -x "$ROOT_DIR/caddy" ]] || { echo 'This StePanel release is missing its Caddy cache build.' >&2; exit 1; }
  install -m 0755 -o root -g root "$ROOT_DIR/caddy" "$(command -v caddy)"
  # Replacing the RPM executable drops its SELinux label. On enforcing EL
  # hosts that label selects Caddy's httpd_t domain; without it the service
  # cannot create its private admin socket and the install rolls back.
  if command -v selinuxenabled >/dev/null 2>&1 && selinuxenabled; then
    command -v restorecon >/dev/null 2>&1 || { echo 'restorecon is required to label the custom Caddy binary on SELinux hosts.' >&2; exit 1; }
    restorecon -F "$(command -v caddy)"
  fi
  caddy list-modules | grep -Fxq http.handlers.cache || { echo 'The packaged Caddy binary does not contain the StePanel response-cache module.' >&2; exit 1; }
  APACHE_SERVICE=caddy
fi
install_phase "selected web server package installed: $WEB_SERVER"

# Package installation can start another web server (for example a PHP
# package pulling in Apache) that would hold the public ports and make the
# selected server fail with a bind error. Servers this run brought up are
# stopped and disabled here. Servers that were already active or enabled
# before the run were reported by the preflight and are only touched because
# the operator passed --take-over-host.
install_journal_record activation started manual "normalizing web service activation after package install; package post-install service state may be changed"
for web_service in apache2 httpd caddy lsws; do
  [[ "$web_service" == "$APACHE_SERVICE" ]] && continue
  [[ " ${PRESERVED_INACTIVE_WEB_SERVICES[*]} " != *" $web_service "* ]] || continue
  if [[ " ${MIGRATING_WEB_SERVICES[*]} " == *" $web_service "* ]]; then
    (( MIGRATE_WEB_SERVER == 1 )) || { echo 'Web server migration was not authorized.' >&2; exit 1; }
    install_journal_record activation started manual "migrating managed web service $web_service to $APACHE_SERVICE"
  fi
  if [[ " ${PREEXISTING_WEB_SERVICES[*]} " == *" $web_service "* ]]; then
    (( TAKE_OVER_HOST == 1 )) || { echo "Refusing to stop pre-existing $web_service without --take-over-host." >&2; exit 1; }
    install_journal_record activation started manual "taking over pre-existing web service $web_service; its prior configuration is not transactionally restored"
    echo "Taking over host: stopping and disabling $web_service"
  fi
  systemctl disable --now "$web_service" >/dev/null 2>&1 || true
done

if [[ "$DB_ENGINE" == "postgresql" && "$PKG" == "dnf" && "$DB_VERSION" != "default" ]]; then
  install_journal_record dependency_installation started manual "enabling PostgreSQL AppStream module $DB_VERSION; module state is not reversed"
  dnf module enable -y "postgresql:$DB_VERSION"
fi
if [[ "$DB_VERSION" == "default" ]]; then
  if [[ "$PKG" == "apt" ]]; then
    if [[ "$DB_ENGINE" == "postgresql" ]]; then install_apt_packages postgresql postgresql-contrib; else install_apt_packages "$DB_PACKAGE"; fi
  else
    dnf install -y "$DB_PACKAGE"
  fi
elif [[ "$PKG" == "apt" ]]; then
  install_apt_packages "$DB_PACKAGE=$DB_VERSION"
elif [[ "$DB_ENGINE" == "postgresql" ]]; then
  # The selected AppStream module controls the PostgreSQL server package
  # version; the RPM itself remains named postgresql-server.
  dnf install -y "$DB_PACKAGE"
else
  dnf install -y "$DB_PACKAGE-$DB_VERSION"
fi
if [[ "$INSTALL_DB_ADMIN" == "1" ]]; then
  if [[ "$DB_ENGINE" == "postgresql" ]]; then DB_ADMIN_PACKAGE=phppgadmin; DB_ADMIN_PATH=/usr/share/phppgadmin; else DB_ADMIN_PACKAGE=phpmyadmin; DB_ADMIN_PATH=/usr/share/phpmyadmin; fi
  if [[ "$PKG" == "apt" ]]; then
    dpkg-query -W "$DB_ADMIN_PACKAGE" >/dev/null 2>&1 || apt-cache show "$DB_ADMIN_PACKAGE" >/dev/null 2>&1 || { echo "$DB_ADMIN_PACKAGE is unavailable; enable the distribution repository that provides it." >&2; exit 1; }
    install_apt_packages "$DB_ADMIN_PACKAGE"
  else
    if [[ "$DB_ADMIN_PACKAGE" == "phpmyadmin" ]]; then DB_ADMIN_PACKAGE=phpMyAdmin; DB_ADMIN_PATH=/usr/share/phpMyAdmin; else DB_ADMIN_PATH=/usr/share/phpPgAdmin; fi
    rpm -q "$DB_ADMIN_PACKAGE" >/dev/null 2>&1 || dnf --quiet list --available "$DB_ADMIN_PACKAGE" >/dev/null 2>&1 || { echo "$DB_ADMIN_PACKAGE is unavailable; enable a trusted repository such as EPEL that provides it." >&2; exit 1; }
    dnf install -y "$DB_ADMIN_PACKAGE"
  fi
  [[ -d "$DB_ADMIN_PATH" ]] || { echo "$DB_ADMIN_PACKAGE installed but its expected application directory $DB_ADMIN_PATH is missing." >&2; exit 1; }
fi

WEB_GROUP="$([[ "$PKG" == "apt" ]] && printf www-data || printf apache)"
if [[ "$WEB_SERVER" == "openlitespeed" ]]; then WEB_GROUP="$(id -gn nobody 2>/dev/null || printf nogroup)"; fi
if [[ "$WEB_SERVER" == "caddy" ]]; then WEB_GROUP="$(id -gn caddy 2>/dev/null || printf caddy)"; fi
getent group "$WEB_GROUP" >/dev/null || { echo "Web server group $WEB_GROUP was not created by the package installation." >&2; exit 1; }
PHP_SOCKET_ROOT="$([[ "$PKG" == "apt" ]] && printf /run/php || printf /run/php-fpm)"
if [[ "$WEB_SERVER" == "openlitespeed" ]]; then PROXY_ROOT=/usr/local/lsws/conf/vhosts/stepanel/proxy; VHOST_ROOT=/usr/local/lsws/conf/vhosts/stepanel/sites; elif [[ "$WEB_SERVER" == "caddy" ]]; then PROXY_ROOT=/etc/caddy/stepanel.d; VHOST_ROOT=/etc/caddy/stepanel.d; elif [[ "$PKG" == "apt" ]]; then PROXY_ROOT=/etc/apache2/stepanel-proxy; VHOST_ROOT=/etc/apache2/stepanel-sites; else PROXY_ROOT=/etc/httpd/conf.d/stepanel-proxy; VHOST_ROOT=/etc/httpd/conf.d/stepanel-sites; fi

if [[ "$DB_ENGINE" == "postgresql" && "$PKG" == "dnf" && ! -f /var/lib/pgsql/data/PG_VERSION ]]; then
  command -v postgresql-setup >/dev/null 2>&1 || { echo 'postgresql-setup is unavailable after PostgreSQL installation.' >&2; exit 1; }
  install_journal_record configuration started manual "initializing PostgreSQL data directory; database initialization is not removed by installer rollback"
  postgresql-setup --initdb
fi
install_journal_record activation started partial "enabling database and discovered PHP-FPM services before the installer file transaction"
systemctl enable --now "$DB_SERVICE"
mapfile -t FPM_UNITS < <(systemctl list-unit-files --type=service --no-legend 'php*-fpm.service' 'php-fpm.service' 2>/dev/null | awk '{print $1}')
(( ${#FPM_UNITS[@]} > 0 )) || { echo 'No PHP-FPM systemd service was found after installation.' >&2; exit 1; }
if (( PHP_POOL_MIGRATION_CHANGED )); then
  declare -A validated_php_fpm_bins=()
  for fpm_unit in "${FPM_UNITS[@]}"; do
    if [[ $fpm_unit =~ ^php([0-9]+\.[0-9]+)-fpm\.service$ ]]; then
      fpm_validator=$(command -v "php-fpm${BASH_REMATCH[1]}") || { echo "PHP-FPM validator for $fpm_unit was not found" >&2; exit 1; }
    elif [[ $fpm_unit == php-fpm.service ]]; then
      fpm_validator=$(command -v php-fpm) || { echo 'PHP-FPM validator for php-fpm.service was not found' >&2; exit 1; }
    else
      continue
    fi
    validated_php_fpm_bins[$fpm_validator]=1
  done
  for fpm_validator in "${!validated_php_fpm_bins[@]}"; do
    if ! "$fpm_validator" -tt >/dev/null 2>"$INSTALL_JOURNAL_DIR/php-fpm-validation-$$.log"; then
      cat "$INSTALL_JOURNAL_DIR/php-fpm-validation-$$.log" >&2
      echo "$fpm_validator rejected the normalized historical PHP-FPM configuration" >&2
      exit 1
    fi
    rm -f -- "$INSTALL_JOURNAL_DIR/php-fpm-validation-$$.log"
  done
fi
if [[ "$INSTALL_DB_ADMIN" == "1" && "$WEB_SERVER" == "caddy" ]]; then
  DB_ADMIN_FPM_UNIT=${FPM_UNITS[0]}
  if [[ "$PKG" == "apt" && "$DB_ADMIN_FPM_UNIT" =~ ^php([0-9]+\.[0-9]+)-fpm\.service$ ]]; then
    DB_ADMIN_POOL_DIR="/etc/php/${BASH_REMATCH[1]}/fpm/pool.d"
    DB_ADMIN_FPM_USER=www-data
  elif [[ "$PKG" == "dnf" && "$DB_ADMIN_FPM_UNIT" == "php-fpm.service" ]]; then
    DB_ADMIN_POOL_DIR=/etc/php-fpm.d
    DB_ADMIN_FPM_USER=apache
  else
    echo "Cannot identify the PHP-FPM pool directory for $DB_ADMIN_FPM_UNIT; refusing to expose database administration through Caddy." >&2
    exit 1
  fi
  DB_ADMIN_POOL="$DB_ADMIN_POOL_DIR/stepanel-db-admin.conf"
  DB_ADMIN_SOCKET="$PHP_SOCKET_ROOT/stepanel-db-admin.sock"
fi
systemctl enable --now "${FPM_UNITS[@]}"
DB_LOCAL_HELPER=0
if [[ -z "$DB_USER" ]]; then
  [[ "$DB_HOST" == "localhost" ]] || { echo "Set STEPANEL_DB_USER and STEPANEL_DB_PASSWORD for a non-local database host." >&2; exit 1; }
  DB_LOCAL_HELPER=1
  if [[ "$DB_ENGINE" == "postgresql" ]]; then
    runuser -u postgres -- psql --tuples-only --no-align --command 'SELECT 1' | grep -Fxq 1 || { echo "Local PostgreSQL socket administration is unavailable." >&2; exit 1; }
  else
    DB_CLIENT=mysql
    command -v mariadb >/dev/null 2>&1 && DB_CLIENT=mariadb
    "$DB_CLIENT" --protocol=socket --batch --skip-column-names --execute 'SELECT 1' | grep -Fxq 1 || { echo "Local database socket administration is unavailable." >&2; exit 1; }
  fi
else
  if [[ "$DB_ENGINE" == "postgresql" ]]; then
    DB_CLIENT=psql
    database_check=(env PGPASSWORD="$DB_PASSWORD" psql --no-password --host "$DB_HOST" --username "$DB_USER" --dbname postgres --tuples-only --no-align --set ON_ERROR_STOP=1 --command 'SELECT 1')
  else
    DB_CLIENT=mysql
    command -v mariadb >/dev/null 2>&1 && DB_CLIENT=mariadb
    database_check=(env MYSQL_PWD="$DB_PASSWORD" "$DB_CLIENT" --host "$DB_HOST" --user "$DB_USER" --batch --skip-column-names --execute 'SELECT 1')
  fi
  if ! "${database_check[@]}" | grep -Fxq 1; then
    echo "StePanel database credentials could not connect to $DB_HOST." >&2
    exit 1
  fi
fi

install_mail_stack() {
  local service
  if [[ "$PKG" == "apt" ]]; then
    export DEBIAN_FRONTEND=noninteractive
    install_apt_packages exim4 dovecot-core dovecot-imapd spamd
  else
    dnf install -y exim dovecot spamassassin
  fi
  install -d -m 0750 "$DATA_DIR/mail"
  # Package scripts can start partially installed services even when the
  # operator asked to install mail without activating new services. Restore
  # the pre-install state; explicit activation runs only after core commit.
  for service in "$MAIL_EXIM_SERVICE" dovecot "$MAIL_SPAM_SERVICE"; do
    install_restore_service_state "$service" || return
  done
  if [[ "$ACTIVATE_MAIL" == "0" ]]; then
    [[ "$MAIL_EXIM_PREEXISTING" == "1" ]] || systemctl disable --now "$([[ "$PKG" == "apt" ]] && echo exim4 || echo exim)" 2>/dev/null || true
    [[ "$MAIL_DOVECOT_PREEXISTING" == "1" ]] || systemctl disable --now dovecot 2>/dev/null || true
    [[ "$MAIL_SPAM_PREEXISTING" == "1" ]] || systemctl disable --now "$MAIL_SPAM_SERVICE" 2>/dev/null || true
  fi
}

install_ftp_stack() {
  local config backup pam_config pam_staged
  if [[ "$FTP_PREEXISTING" == "1" && "$ACTIVATE_FTP" == "0" ]]; then
    echo "Existing vsftpd installation detected; preserving its configuration and service state."
    return
  fi
  pam_config=/etc/pam.d/stepanel-vsftpd
  if [[ -L $pam_config || ( -e $pam_config && ! -f $pam_config ) ]]; then
    echo "Refusing unsafe StePanel vsftpd PAM service path: $pam_config" >&2
    return 1
  fi
  if [[ -e $pam_config ]] && ! grep -Fq '# Managed by StePanel.' "$pam_config"; then
    echo "Refusing to replace an unmanaged PAM service: $pam_config" >&2
    return 1
  fi
  if [[ "$PKG" == "apt" ]]; then
    export DEBIAN_FRONTEND=noninteractive
    install_apt_packages vsftpd
    config="/etc/vsftpd.conf"
  else
    dnf install -y vsftpd
    config="/etc/vsftpd/vsftpd.conf"
  fi
  backup="${config}.bak.$(date -u +%Y%m%d%H%M%S)"
  [[ -e "$config" ]] && cp -p "$config" "$backup"
  install -d -m 0750 /etc/vsftpd
  cat > "$config" <<EOF
# Managed by StePanel. Review and enable FTPS before internet exposure.
listen=YES
listen_ipv6=NO
anonymous_enable=NO
local_enable=YES
write_enable=YES
local_umask=022
chroot_local_user=YES
allow_writeable_chroot=YES
check_shell=NO
userlist_enable=YES
userlist_deny=NO
userlist_file=/etc/vsftpd/stepanel.users
pam_service_name=stepanel-vsftpd
secure_chroot_dir=/var/run/vsftpd/empty
pasv_min_port=$FTP_PASSIVE_MIN
pasv_max_port=$FTP_PASSIVE_MAX
use_localtime=YES
xferlog_enable=YES
log_ftp_protocol=YES
EOF
  install -d -m 0755 -o root -g root /var/run/vsftpd /var/run/vsftpd/empty
  if [[ ! -e /etc/vsftpd/stepanel.users ]]; then
    install -m 0600 -o root -g root /dev/null /etc/vsftpd/stepanel.users
  else
    chown root:root /etc/vsftpd/stepanel.users
    chmod 0600 /etc/vsftpd/stepanel.users
  fi
  if [[ "$ACTIVATE_FTP" == "1" ]]; then
    printf 'ssl_enable=YES\nallow_anon_ssl=NO\nforce_local_data_ssl=YES\nforce_local_logins_ssl=YES\nssl_tlsv1=YES\nssl_sslv2=NO\nssl_sslv3=NO\nrsa_cert_file=%s\nrsa_private_key_file=%s\n' "$FTP_CERT_FILE" "$FTP_KEY_FILE" >> "$config"
  else
    printf 'ssl_enable=NO\n' >> "$config"
  fi
  if ! stepanel_validate_vsftpd_config "$(command -v vsftpd)" "$config"; then
    if [[ -e "$backup" ]]; then
      mv -f "$backup" "$config"
    else
      rm -f "$config"
    fi
    echo "vsftpd rejected its configuration; changes were rolled back." >&2
    return 1
  fi
  if [[ "$ACTIVATE_FTP" == "0" && "$FTP_PREEXISTING" == "0" ]]; then
    systemctl disable --now vsftpd 2>/dev/null || true
  fi
  pam_staged=$(mktemp /etc/pam.d/.stepanel-vsftpd.XXXXXX)
  if [[ "$PKG" == "apt" ]]; then
    cat > "$pam_staged" <<'EOF'
# Managed by StePanel. Local site accounts intentionally use nologin shells.
auth required pam_listfile.so item=user sense=allow file=/etc/vsftpd/stepanel.users onerr=fail
@include common-auth
@include common-account
@include common-session
EOF
  else
    cat > "$pam_staged" <<'EOF'
# Managed by StePanel. Local site accounts intentionally use nologin shells.
auth required pam_listfile.so item=user sense=allow file=/etc/vsftpd/stepanel.users onerr=fail
auth include password-auth
account include password-auth
session include password-auth
EOF
  fi
  chown root:root "$pam_staged"
  chmod 0644 "$pam_staged"
  mv -f "$pam_staged" "$pam_config"
}

MAIL_EXIM_PREEXISTING=0
MAIL_DOVECOT_PREEXISTING=0
MAIL_SPAM_PREEXISTING=0
FTP_PREEXISTING=0
if command -v exim >/dev/null 2>&1 || command -v exim4 >/dev/null 2>&1; then MAIL_EXIM_PREEXISTING=1; fi
command -v dovecot >/dev/null 2>&1 && MAIL_DOVECOT_PREEXISTING=1
if command -v spamd >/dev/null 2>&1 || command -v spamassassin >/dev/null 2>&1; then MAIL_SPAM_PREEXISTING=1; fi
command -v vsftpd >/dev/null 2>&1 && FTP_PREEXISTING=1
if [[ "$INSTALL_MAIL" == "1" ]]; then
  install_journal_record configuration started manual "installing/configuring optional mail stack; package and service changes may remain on failure"
  install_phase 'installing optional mail packages'
  install_mail_stack
  install_phase 'optional mail packages configured'
fi
if [[ "$INSTALL_FTP" == "1" ]]; then
  install_journal_record configuration started manual "installing/configuring optional FTP stack; package and service changes may remain on failure"
  install_phase 'installing optional FTP packages and configuration'
  install_ftp_stack
  install_phase 'optional FTP packages and configuration complete'
fi

configure_modsecurity() {
  local apache_conf modsec_conf audit_log crs_load backup apache_backup
  if [[ "$PKG" == "apt" ]]; then
    install_apt_packages libapache2-mod-security2 modsecurity-crs
    a2enmod security2 >/dev/null
    apache_conf="/etc/apache2/conf-available/stepanel-modsecurity.conf"
    modsec_conf="/etc/modsecurity/stepanel.conf"
    audit_log="/var/log/apache2/modsec_audit.log"
  else
    dnf install -y mod_security mod_security_crs
    apache_conf="/etc/httpd/conf.d/stepanel-modsecurity.conf"
    modsec_conf="/etc/modsecurity.d/stepanel.conf"
    audit_log="/var/log/httpd/modsec_audit.log"
  fi
  install -d -m 0750 "$(dirname "$modsec_conf")"
  backup="${modsec_conf}.bak.$(date -u +%Y%m%d%H%M%S)"
  apache_backup="${apache_conf}.bak.$(date -u +%Y%m%d%H%M%S)"
  if [[ -e "$apache_conf" ]]; then cp -p "$apache_conf" "$apache_backup"; fi
  if [[ -e "$modsec_conf" ]]; then cp -p "$modsec_conf" "$backup"; fi
  printf 'SecRuleEngine %s\nSecAuditEngine RelevantOnly\nSecAuditLogType Serial\nSecAuditLog %s\nSecRequestBodyAccess On\nSecResponseBodyAccess Off\n' "$MODSEC_MODE" "$audit_log" > "$modsec_conf"
  crs_load=""
  for candidate in /usr/share/modsecurity-crs/owasp-crs.load /etc/modsecurity/owasp-crs.load /etc/modsecurity.d/owasp-crs.load; do
    if [[ -f "$candidate" ]]; then crs_load="$candidate"; break; fi
  done
  if [[ -n "$crs_load" ]]; then printf 'IncludeOptional %s\n' "$crs_load" >> "$modsec_conf"; fi
  printf 'IncludeOptional %s\n' "$modsec_conf" > "$apache_conf"
  if [[ "$PKG" == "apt" ]]; then a2enconf stepanel-modsecurity >/dev/null 2>&1 || true; fi
  if ! apachectl -t >/dev/null 2>&1 && ! httpd -t >/dev/null 2>&1; then
    if [[ -e "$backup" ]]; then mv -f "$backup" "$modsec_conf"; else rm -f "$modsec_conf"; fi
    if [[ -e "$apache_backup" ]]; then mv -f "$apache_backup" "$apache_conf"; else rm -f "$apache_conf"; fi
    if [[ "$PKG" == "apt" ]]; then a2disconf stepanel-modsecurity >/dev/null 2>&1 || true; fi
    echo "Apache rejected the ModSecurity configuration; changes were rolled back." >&2
    return 1
  fi
  echo "ModSecurity configured in $MODSEC_MODE mode${crs_load:+ with OWASP CRS}."
}

install_journal_record dependency_installation complete manual "base, selected web/database, and optional packages installed; package changes are not rolled back"
for package in "$WEB_PACKAGE" "$DB_PACKAGE" php-fpm; do install_journal_package "$package"; done
install_journal_record configuration checkpoint partial "pre-transaction service and integration setup has completed; review prior records for exact actions"
if [[ "$INSTALL_MODSEC" == "1" ]]; then
  install_journal_record configuration started manual "ModSecurity package, module and Apache configuration"
  configure_modsecurity
  install_journal_record configuration complete manual "ModSecurity configuration validated; package/module effects are outside file rollback"
fi

# Keep the environment file of the release this run replaces before anything
# rewrites it, so a committed upgrade can be undone with an older installer
# that refuses the new file (docs/COMPATIBILITY.md). A downgrade depends on
# this copy, so failing to make it stops the upgrade here.
# shellcheck source=deploy/lib/install-upgrade-retention.sh
. "$ROOT_DIR/deploy/lib/install-upgrade-retention.sh"
upgrade_release=$("$ROOT_DIR/stepanel" version 2>/dev/null | awk 'NR == 1 { print $2 }') || upgrade_release=
if ! retained_configuration=$(install_retain_replaced_configuration /var/lib/stepanel/upgrade-rollback "$ENV_FILE" "$APP_DIR/stepanel" "$ROOT_DIR/stepanel" "${upgrade_release:-unknown}" 5 /etc/caddy/stepanel.d); then
  echo "Could not keep a copy of $ENV_FILE for a later downgrade; nothing has been changed by the StePanel file transaction." >&2
  exit 1
fi
if [[ -n $retained_configuration ]]; then
  echo "Kept the replaced release's configuration in $retained_configuration for a later downgrade."
  install_journal_record configuration complete retained "replaced configuration kept in $retained_configuration" || true
fi
INSTALL_TXN=$(mktemp -d /var/tmp/stepanel-install.XXXXXX)
chmod 0700 "$INSTALL_TXN"
# shellcheck source=deploy/lib/control-plane-txn.sh
. "$ROOT_DIR/deploy/lib/control-plane-txn.sh"
declare -a TXN_TARGETS=() TXN_BACKUPS=() TXN_EXISTED=() TXN_TEMPS=()
declare -a APACHE_CADDY_MIGRATION_SITES=() APACHE_CADDY_MIGRATION_DOMAINS=()
INSTALL_COMMITTED=0
STEPANEL_WAS_ACTIVE=0
STEPANEL_WAS_ENABLED=0
STEPANEL_WORKER_WAS_ACTIVE=0
STEPANEL_WORKER_WAS_ENABLED=0
STEPANEL_BROKER_WAS_ACTIVE=0
STEPANEL_BROKER_WAS_ENABLED=0
systemctl is-active --quiet stepanel.service 2>/dev/null && STEPANEL_WAS_ACTIVE=1
systemctl is-enabled --quiet stepanel.service 2>/dev/null && STEPANEL_WAS_ENABLED=1
systemctl is-active --quiet stepanel-worker.service 2>/dev/null && STEPANEL_WORKER_WAS_ACTIVE=1
systemctl is-enabled --quiet stepanel-worker.service 2>/dev/null && STEPANEL_WORKER_WAS_ENABLED=1
systemctl is-active --quiet stepanel-root-broker.service 2>/dev/null && STEPANEL_BROKER_WAS_ACTIVE=1
systemctl is-enabled --quiet stepanel-root-broker.service 2>/dev/null && STEPANEL_BROKER_WAS_ENABLED=1
UPGRADE_DRAIN_ACTIVE=0
# Set when this upgrade introduces per-site backup directories.
BACKUP_LAYOUT_INTRODUCED=0
BACKUP_ROOT_DIR=/var/backups/stepanel
# Set once this run stops StePanel's services. A run that fails before then
# (a failed preflight, or a drain refused because jobs still run) leaves them
# running as they were; restarting them would interrupt those jobs.
STEPANEL_SERVICES_STOPPED=0
INSTALL_TXN_PRESERVE=0

# upgrade_cli runs the candidate release's binary as the service user, so the
# upgrade commands open the live control-plane database with the service's
# own identity (never leaving root-owned SQLite side files) and the source
# tree need not be readable by that user. The copy sits beside the installed
# release, whose filesystem must allow execution; /run and /tmp are often
# mounted noexec.


backup_managed_target() {
  local target=$1 index backup existing=0
  for index in "${!TXN_TARGETS[@]}"; do [[ ${TXN_TARGETS[$index]} != "$target" ]] || return 0; done
  [[ ! -d $target || -L $target ]] || { echo "Refusing unexpected directory at managed file path $target." >&2; return 1; }
  backup="$INSTALL_TXN/${#TXN_TARGETS[@]}"
  if [[ -n ${EARLY_PHP_POOL_BACKUPS[$target]:-} ]]; then
    cp -a -- "${EARLY_PHP_POOL_BACKUPS[$target]}" "$backup"
    existing=1
  elif [[ -e $target || -L $target ]]; then
    cp -a "$target" "$backup"
    existing=1
  fi
  TXN_TARGETS+=("$target")
  TXN_BACKUPS+=("$backup")
  TXN_EXISTED+=("$existing")
}

rollback_install() {
  local status=$? index temporary web_service host_service unit load_state active_state database_users_stopped
  local -a HOST_SERVICE_RESTORE_FAILURES=()
  trap - ERR EXIT INT TERM
  if (( INSTALL_COMMITTED )); then exit "$status"; fi
  install_journal_record recovery started partial "restoring registered StePanel files, control-plane database and core service state" || echo 'Could not append installer recovery-start journal record.' >&2
  echo 'Installation failed; restoring the previous StePanel-owned files.' >&2
  # The candidate may already have migrated the control-plane database. Stop
  # every process that can open it before restoring the database the previous
  # release left. The root broker has its own SQLite connections and must not
  # keep using the file set while it is replaced underneath it.
  if (( CONTROL_PLANE_TXN_ACTIVE )); then
    database_users_stopped=1
    for unit in stepanel.service stepanel-worker.service stepanel-root-broker.service; do
      if ! load_state=$(systemctl show --property=LoadState --value "$unit" 2>/dev/null); then
        echo "Could not verify whether $unit is loaded; refusing to replace the control-plane database." >&2
        database_users_stopped=0
        break
      fi
      # A masked unit can still be active if it was masked after starting.
      # Only a genuinely absent unit has nothing for systemd to stop.
      [[ $load_state == not-found ]] && continue
      if ! systemctl stop "$unit" 2>/dev/null; then
        echo "Could not stop $unit; refusing to replace the control-plane database." >&2
        database_users_stopped=0
        break
      fi
      active_state=$(systemctl is-active "$unit" 2>/dev/null || true)
      if [[ $active_state != inactive && $active_state != failed ]]; then
        echo "Could not verify that $unit stopped (state: ${active_state:-unknown}); refusing to replace the control-plane database." >&2
        database_users_stopped=0
        break
      fi
    done
    if (( database_users_stopped )); then
      if ! control_plane_txn_rollback; then
        echo 'Restoring the control-plane database failed; the install transaction snapshot is being retained for operator recovery.' >&2
        INSTALL_TXN_PRESERVE=1
        HOST_SERVICE_RESTORE_FAILURES+=(control-plane-database-rollback)
      fi
    else
      echo "The control-plane database snapshot is being retained at $INSTALL_TXN for operator recovery." >&2
      INSTALL_TXN_PRESERVE=1
      HOST_SERVICE_RESTORE_FAILURES+=(control-plane-database-users-stop)
    fi
    # The restored release reads backups only from the backup root.
    if (( database_users_stopped && ! INSTALL_TXN_PRESERVE && BACKUP_LAYOUT_INTRODUCED )) && [[ -d $BACKUP_ROOT_DIR/sites ]]; then
      upgrade_cli backup-layout flatten "$BACKUP_ROOT_DIR" || echo "Could not move backups back into $BACKUP_ROOT_DIR; run 'stepanel backup-layout flatten $BACKUP_ROOT_DIR' from this source tree as the service user." >&2
    fi
  fi
  # The snapshot was taken while the upgrade drain was set; the restored
  # release must accept changes again (the flag would otherwise expire).
  if (( UPGRADE_DRAIN_ACTIVE )); then
    upgrade_cli upgrade-drain end "$DATA_DIR/stepanel-control.db" || echo 'Could not clear the upgrade drain; it expires on its own.' >&2
  fi
  # Caddy routes added during an authorized Apache migration also create
  # isolated view mount units. Remove those through the managed helper before
  # restoring the route-file snapshots, so rollback removes the mount units
  # and returns the original Apache service with no orphaned Caddy views.
  for index in "${!APACHE_CADDY_MIGRATION_SITES[@]}"; do
    migration_site=${APACHE_CADDY_MIGRATION_SITES[$index]}
    migration_domain=${APACHE_CADDY_MIGRATION_DOMAINS[$index]}
    migration_route="/etc/caddy/stepanel.d/site-${migration_site}-${migration_domain//./_}.caddy"
    [[ -e $migration_route || -L $migration_route ]] || continue
    if [[ -x /usr/local/sbin/stepanel-vhostctl ]] && ! /usr/local/sbin/stepanel-vhostctl delete "site-${migration_site}-${migration_domain//./_}.caddy" "$migration_domain"; then
      HOST_SERVICE_RESTORE_FAILURES+=(apache-caddy-route-cleanup)
      echo "Could not remove migrated Caddy route $migration_domain during rollback; inspect its route and view mount." >&2
    fi
  done
  for (( index=${#TXN_TARGETS[@]}-1; index>=0; index-- )); do
    rm -f "${TXN_TARGETS[$index]}"
    if [[ ${TXN_EXISTED[$index]} == 1 ]]; then cp -a "${TXN_BACKUPS[$index]}" "${TXN_TARGETS[$index]}"; fi
  done
  for temporary in "${TXN_TEMPS[@]}"; do rm -f "$temporary"; done
  systemctl daemon-reload 2>/dev/null || true
  # Filesystem migration is intentionally not rolled back. If this candidate
  # installed the isolated Caddy views and the prior route snapshot points at
  # a historical /var/www/sites root, migrate that restored route before
  # returning Caddy to service. The document root may no longer be traversable
  # by Caddy after the candidate applied tenant-only permissions.
  if [[ ${WEB_SERVER:-} == caddy && ${INSTALL_HOST_SERVICE_WAS_ACTIVE[caddy]:-0} == 1 ]]; then
    if ! bash "$ROOT_DIR/deploy/integrations/stepanel-caddy-vhostctl" migrate-legacy; then
      HOST_SERVICE_RESTORE_FAILURES+=(caddy-route-rollback)
      echo 'Could not migrate restored historical Caddy routes to the isolated view; inspect Caddy routing before serving sites.' >&2
    fi
  fi
  for host_service in "${INSTALL_HOST_SERVICES[@]}"; do
    if ! install_restore_service_state "$host_service"; then
      HOST_SERVICE_RESTORE_FAILURES+=("$host_service")
      echo "Could not restore pre-install active/enabled state for $host_service; inspect it manually." >&2
    fi
  done
  if (( STEPANEL_SERVICES_STOPPED && ! INSTALL_TXN_PRESERVE )); then
    # Restore the broker, then the panel, then the worker. Starting the panel
    # also pulls in its Wants= worker dependency. A second `restart` of the
    # worker here can cancel its still-pending ExecStartPre on slower hosts,
    # leaving a successful file rollback with an unavailable installation.
    if (( STEPANEL_BROKER_WAS_ENABLED )); then
      systemctl enable stepanel-root-broker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-root-broker-enable)
    else
      systemctl disable stepanel-root-broker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-root-broker-disable)
    fi
    if (( STEPANEL_BROKER_WAS_ACTIVE )); then
      systemctl start stepanel-root-broker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-root-broker-start)
    else
      systemctl stop stepanel-root-broker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-root-broker-stop)
    fi
    if (( STEPANEL_WAS_ENABLED )); then
      systemctl enable stepanel.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-enable)
    else
      systemctl disable stepanel.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-disable)
    fi
    if (( STEPANEL_WAS_ACTIVE )); then
      systemctl start stepanel.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-start)
    else
      systemctl stop stepanel.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-stop)
    fi
    if (( STEPANEL_WORKER_WAS_ENABLED )); then
      systemctl enable stepanel-worker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-worker-enable)
    else
      systemctl disable stepanel-worker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-worker-disable)
    fi
    if (( STEPANEL_WORKER_WAS_ACTIVE )); then
      # This joins an in-flight start requested by stepanel.service instead of
      # replacing it, while still starting the worker when the panel was down.
      systemctl start stepanel-worker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-worker-start)
    else
      systemctl stop stepanel-worker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-worker-stop)
    fi
    if (( STEPANEL_WAS_ACTIVE )); then
      local rollback_ready=0
      for _ in {1..30}; do
        if curl --noproxy '*' --fail --silent --max-time 2 http://127.0.0.1:8090/readyz >/dev/null; then
          rollback_ready=1
          break
        fi
        sleep 1
      done
      if (( rollback_ready != 1 )); then
        HOST_SERVICE_RESTORE_FAILURES+=(stepanel-readiness)
        echo 'The restored StePanel services did not become ready; inspect the restored panel, worker and broker before accepting traffic.' >&2
        curl --noproxy '*' --silent --max-time 2 http://127.0.0.1:8090/readyz >&2 || true
        echo >&2
        systemctl --no-pager --full status stepanel.service stepanel-worker.service stepanel-root-broker.service >&2 || true
      fi
    fi
  fi
  if (( STEPANEL_SERVICES_STOPPED && INSTALL_TXN_PRESERVE )); then
    HOST_SERVICE_RESTORE_FAILURES+=(stepanel-services-not-started)
    echo 'StePanel services were not deliberately restarted because the database restore is incomplete; verify their state and recover from the retained install transaction before accepting traffic.' >&2
  fi
  if [[ ${INSTALL_HOST_SERVICE_WAS_ACTIVE[$APACHE_SERVICE]:-0} == 1 ]]; then
    if command -v apachectl >/dev/null 2>&1 && apachectl -t >/dev/null 2>&1; then systemctl reload "$APACHE_SERVICE" 2>/dev/null || true
    elif command -v httpd >/dev/null 2>&1 && httpd -t >/dev/null 2>&1; then systemctl reload "$APACHE_SERVICE" 2>/dev/null || true
    fi
  fi
  if ((${#EARLY_PHP_POOL_BACKUPS[@]})) && ! restore_early_php_pool_snapshots; then
    HOST_SERVICE_RESTORE_FAILURES+=(php-fpm-pool-rollback)
    echo "Historical PHP-FPM pool rollback failed; snapshots remain in $EARLY_PHP_POOL_BACKUP_DIR" >&2
  fi
  if (( INSTALL_TXN_PRESERVE )); then
    echo "Preserved installer transaction data for recovery: $INSTALL_TXN" >&2
  else
    rm -rf "$INSTALL_TXN"
  fi
  if (( ${#EARLY_PHP_POOL_BACKUPS[@]} )) && ((${#HOST_SERVICE_RESTORE_FAILURES[@]} == 0)); then
    rm -rf -- "$EARLY_PHP_POOL_BACKUP_DIR" || echo "Could not remove PHP-FPM rollback snapshots: $EARLY_PHP_POOL_BACKUP_DIR" >&2
  fi
  if (( ${#HOST_SERVICE_RESTORE_FAILURES[@]} )); then
    install_journal_record recovery required manual "registered files restored where possible; host service state restoration failed for ${HOST_SERVICE_RESTORE_FAILURES[*]}; packages and unregistered host configuration may remain" || echo 'Could not append installer recovery result; operator inspection is required.' >&2
  else
    install_journal_record recovery required manual "registered files and pre-install web/mail/core service active-enabled state restored where possible; packages, repository/module changes and unregistered host configuration may remain" || echo 'Could not append installer recovery result; operator inspection is required.' >&2
  fi
  echo "Installation rollback ended; host-level recovery is not complete. Journal: $INSTALL_JOURNAL" >&2
  exit "$status"
}
trap rollback_install ERR EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

managed_targets=(
  /etc/sysctl.d/60-stepanel-links.conf
  "$APP_DIR/stepanel"
  /usr/local/sbin/stepanel-root
  /usr/local/bin/stepanelctl
  /etc/stepanel/cli-endpoint
  "$APP_DIR/integrations/install-fail2ban.sh"
  /usr/local/sbin/stepanel-appctl
  "$WPCLI"
  /usr/local/sbin/stepanel-env-exec
  /usr/local/share/stepanel/python/gunicorn-23.0.0.requirements.txt
  /usr/local/sbin/stepanel-gitctl
  /usr/local/sbin/stepanel-proxyctl
  /usr/local/sbin/stepanel-sitectl
  /usr/local/sbin/stepanel-ensure-php-socket-root
  /usr/local/sbin/stepanel-userctl
  /usr/local/sbin/stepanel-filectl
  /usr/local/lib/stepanel/site-location.sh
  /usr/local/lib/stepanel/caddy-legacy-permissions.sh
  /usr/local/lib/stepanel/quota-state.sh
  /etc/stepanel/tenant-egress.units
  /usr/local/sbin/stepanel-quotaon-boot
  /etc/systemd/system/quotaon.service.d/stepanel-kernel-quota.conf
  /usr/local/sbin/stepanel-vhostctl
  /usr/local/sbin/stepanel-dbctl
  /usr/local/sbin/stepanel-runnerctl
  /usr/local/sbin/stepanel-nosymfollow
  /etc/stepanel-dbctl.conf
  /etc/stepanel-db.password
  /etc/stepanel/rclone.conf
  "$DATA_DIR/credentials/rclone/rclone.conf"
  "$ENV_FILE"
  /etc/systemd/system/stepanel.service
  /etc/systemd/system/stepanel-worker.service
  /etc/systemd/system/stepanel-root-broker.service
  /etc/systemd/system/stepanel-nosymfollow.service
  /etc/logrotate.d/stepanel
  /etc/sudoers.d/stepanel
  /etc/stepanel-audit.key
  /usr/local/sbin/stepanel-driftctl
  /etc/systemd/system/stepanel-app-ports.service
  /etc/systemd/system/stepanel-config-drift.service
  /etc/systemd/system/stepanel-config-drift.timer
  /etc/stepanel/managed-files.manifest
)
for pool_path in "${!EARLY_PHP_POOL_BACKUPS[@]}"; do
  managed_targets+=("$pool_path")
done
declare -a legacy_php_pool_targets=()
for pool_path in /etc/php/*/fpm/pool.d/stepanel-*.conf /etc/php-fpm.d/stepanel-*.conf; do
  [[ -e $pool_path || -L $pool_path ]] || continue
  [[ -f $pool_path && ! -L $pool_path ]] || { echo "Refusing an unsafe StePanel PHP-FPM pool path: $pool_path" >&2; exit 1; }
  grep -Fxq '; Managed by StePanel. Manual changes will be replaced.' "$pool_path" || continue
  pool_mode=$(stat -c '%a' -- "$pool_path") || exit 1
  [[ $(stat -c '%u' -- "$pool_path") == 0 && $(( 8#$pool_mode & 022 )) == 0 ]] || {
    echo "Refusing to migrate an unsafe StePanel PHP-FPM pool: $pool_path" >&2
    exit 1
  }
  if grep -Eq '^([[:space:]]*)php_admin_flag\[(display_errors|opcache\.enable)\][[:space:]]*=[[:space:]]*[01][[:space:]]*$' "$pool_path"; then
    legacy_php_pool_targets+=("$pool_path")
    managed_targets+=("$pool_path")
  fi
done
for fpm_unit in "${FPM_UNITS[@]}"; do
  [[ $fpm_unit =~ ^[A-Za-z0-9_.@:-]+\.service$ ]] || { echo "unexpected PHP-FPM unit name: $fpm_unit" >&2; exit 1; }
  managed_targets+=("/etc/systemd/system/$fpm_unit.d/stepanel-socket-root.conf")
done
install_journal_record configuration transaction_preparing partial "registered file and control-plane database snapshots are being prepared under $INSTALL_TXN"
if [[ "$INSTALL_DB_ADMIN" == "1" && "$WEB_SERVER" == "apache" && "$PKG" == "apt" ]]; then
  managed_targets+=(/etc/apache2/stepanel-panel/db-admin.conf /etc/apache2/conf-enabled/phpmyadmin.conf /etc/apache2/conf-enabled/phppgadmin.conf)
elif [[ "$INSTALL_DB_ADMIN" == "1" && "$WEB_SERVER" == "apache" ]]; then
  managed_targets+=(/etc/httpd/stepanel-panel/db-admin.conf)
elif [[ "$INSTALL_DB_ADMIN" == "1" && "$WEB_SERVER" == "caddy" ]]; then
  managed_targets+=("$DB_ADMIN_POOL")
fi
if [[ "$WEB_SERVER" == "apache" && "$PKG" == "apt" ]]; then
  managed_targets+=(/etc/apache2/sites-available/stepanel.conf /etc/apache2/sites-enabled/stepanel.conf /etc/apache2/conf-enabled/stepanel-proxy.conf)
elif [[ "$WEB_SERVER" == "apache" ]]; then
  managed_targets+=(/etc/httpd/conf.d/stepanel.conf /etc/httpd/conf.d/stepanel-proxy.conf)
elif [[ "$WEB_SERVER" == "caddy" ]]; then
  managed_targets+=(/etc/caddy/Caddyfile /etc/caddy/stepanel.d/panel.caddy /etc/caddy/stepanel-global.caddy /etc/caddy/stepanel-cache-disabled /etc/systemd/system/caddy.service.d/stepanel-admin.conf)
  for caddy_route in /etc/caddy/stepanel.d/site-*.caddy; do
    [[ -e $caddy_route || -L $caddy_route ]] || continue
    managed_targets+=("$caddy_route")
  done
  if [[ " ${MIGRATING_WEB_SERVICES[*]} " == *' apache2 '* || " ${MIGRATING_WEB_SERVICES[*]} " == *' httpd '* ]]; then
    apache_route_plan="$INSTALL_TXN/apache-route-plan.tsv"
    bash "$ROOT_DIR/deploy/integrations/stepanel-caddy-vhostctl" plan-apache > "$apache_route_plan" || {
      echo 'Could not validate existing StePanel Apache routes for the authorized Caddy migration.' >&2
      exit 1
    }
    while IFS='|' read -r migration_site migration_domain migration_auth_user migration_auth_hash; do
      [[ -n $migration_site && -n $migration_domain ]] || continue
      [[ $migration_site =~ ^[a-z0-9_-]{1,32}$ && $migration_domain =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]] || {
        echo 'Apache route migration plan contained an invalid site or domain.' >&2
        exit 1
      }
      migration_target="$VHOST_ROOT/site-${migration_site}-${migration_domain//./_}.caddy"
      [[ ! -e $migration_target && ! -L $migration_target ]] || {
        echo "Caddy route $migration_target already exists; refusing to replace it during Apache migration." >&2
        exit 1
      }
      APACHE_CADDY_MIGRATION_SITES+=("$migration_site")
      APACHE_CADDY_MIGRATION_DOMAINS+=("$migration_domain")
      managed_targets+=("$migration_target")
    done < "$apache_route_plan"
  fi
fi
if [[ "$INSTALL_TLS" == "1" && "$WEB_SERVER" == "apache" ]]; then managed_targets+=(/usr/local/sbin/stepanel-certbot); fi
if [[ -n "$FPM_LENS_BINARY" ]]; then managed_targets+=(/usr/local/bin/fpm-lens); fi
if [[ "$INSTALL_SECURITY" == "1" ]]; then managed_targets+=(/usr/local/sbin/stepanel-malware-guard /etc/systemd/system/stepanel-malware-guard.service); fi
for managed_target in "${managed_targets[@]}"; do
  install_journal_record configuration snapshot_started reversible "target=$managed_target"
  backup_managed_target "$managed_target"
  install_journal_record configuration snapshot_ready reversible "target=$managed_target"
done
# Upgrading a running installation: check that the control-plane database is
# healthy and has room for its snapshot, then drain. The running panel and
# workers stop taking new jobs and changes, and the upgrade waits for running
# jobs to finish rather than killing them mid-operation.
if [[ -f "$DATA_DIR/stepanel-control.db" ]] && (( STEPANEL_WAS_ACTIVE || STEPANEL_WORKER_WAS_ACTIVE )); then
  install_journal_record configuration upgrade_preflight_started reversible "control-plane integrity and capacity"
  upgrade_cli upgrade-preflight "$DATA_DIR/stepanel-control.db"
  UPGRADE_DRAIN_ACTIVE=1
  install_journal_record configuration upgrade_drain_started reversible "waiting up to ${STEPANEL_UPGRADE_DRAIN_SECONDS:-900}s for running jobs"
  upgrade_cli upgrade-drain begin "$DATA_DIR/stepanel-control.db" "${STEPANEL_UPGRADE_DRAIN_SECONDS:-900}"
  install_journal_record configuration upgrade_drain_complete reversible "no jobs running; claims and changes paused"
fi
STEPANEL_SERVICES_STOPPED=1
if (( STEPANEL_WAS_ACTIVE )); then systemctl stop stepanel.service; fi
if (( STEPANEL_WORKER_WAS_ACTIVE )); then systemctl stop stepanel-worker.service; fi
if (( STEPANEL_BROKER_WAS_ACTIVE )); then systemctl stop stepanel-root-broker.service; fi
# With every StePanel process stopped, snapshot the control-plane database so
# a failed upgrade restores binary and database together.
control_plane_txn_begin "$DATA_DIR/stepanel-control.db" "$INSTALL_TXN"
# Releases before per-site backup directories read backups only from the
# backup root. The candidate moves them into per-site directories when it
# starts, so a revert of this upgrade moves them back (rollback_install).
if [[ -d $BACKUP_ROOT_DIR && ! -L $BACKUP_ROOT_DIR && ! -e $BACKUP_ROOT_DIR/sites ]]; then BACKUP_LAYOUT_INTRODUCED=1; fi
install_journal_record configuration transaction_ready reversible "registered file targets and control-plane database are snapshotted under $INSTALL_TXN"

# v0.6.0 predates several runtime keys required by current production startup.
# Persist missing generated keys after the environment file has been snapshotted
# and before the candidate executable replaces the running release, so a guest
# restart during migration can start the candidate with its required keys. The
# ordinary transaction rollback restores the old environment file if this
# installation exits normally before commit.
if [[ -f $ENV_FILE ]]; then
  install_journal_record configuration runtime_key_migration_started reversible \
    'persisting generated runtime keys required by the candidate release before replacing the installed binary'
  install_env_ensure_runtime_key "$ENV_FILE" STEPANEL_ACCOUNT_KEY "$ACCOUNT_KEY" || exit 1
  install_env_ensure_runtime_key "$ENV_FILE" STEPANEL_ENVIRONMENT_KEY "$ENVIRONMENT_KEY" || exit 1
  install_env_ensure_runtime_key "$ENV_FILE" STEPANEL_BACKUP_SIGNING_KEY "$BACKUP_SIGNING_KEY" || exit 1
  install_env_ensure_runtime_key "$ENV_FILE" STEPANEL_BACKUP_ENCRYPTION_KEY "$BACKUP_ENCRYPTION_KEY" || exit 1
  install_journal_record configuration runtime_key_migration_complete reversible \
    'candidate runtime keys are durable in the snapshotted environment file'
fi

# Historical v0.7 PHP-FPM pools wrote 0/1 to php_admin_flag. PHP-FPM 8.3
# rejects those spellings, so normalize only root-owned, StePanel-marked pool
# files. These targets were snapshotted above and are restored on rollback.
migrate_legacy_php_pool_flags() {
  local pool_path validator version
  local -A validators_by_version=()
  ((${#legacy_php_pool_targets[@]})) || return 0
  install_journal_record configuration php_pool_migration_started reversible \
    "normalizing legacy StePanel PHP-FPM boolean flags in ${#legacy_php_pool_targets[@]} pool(s)"
  for pool_path in "${legacy_php_pool_targets[@]}"; do
    install_php_pool_normalize_legacy_flags "$pool_path" || return 1
    (( INSTALL_PHP_POOL_FLAGS_CHANGED )) || continue
    case "$pool_path" in
      /etc/php/*/fpm/pool.d/stepanel-*.conf)
        version=${pool_path#/etc/php/}
        version=${version%%/*}
        validator=$(command -v "php-fpm$version") || { echo "php-fpm$version is required to validate the migrated pool" >&2; return 1; }
        ;;
      /etc/php-fpm.d/stepanel-*.conf)
        validator=$(command -v php-fpm) || { echo 'php-fpm is required to validate the migrated pool' >&2; return 1; }
        version=default
        ;;
      *) echo "Unexpected StePanel PHP-FPM pool path: $pool_path" >&2; return 1 ;;
    esac
    validators_by_version[$version]=$validator
  done
  if (( ${#validators_by_version[@]} )); then
    PHP_POOL_MIGRATION_CHANGED=1
    for version in "${!validators_by_version[@]}"; do
      validator=${validators_by_version[$version]}
      install_php_pool_validate_config "$validator" "$INSTALL_TXN/php-fpm-validation.log" \
        'after package installation' || return 1
    done
  fi
  install_journal_record configuration php_pool_migration_complete reversible \
    'legacy StePanel PHP-FPM boolean settings were normalized and validated'
}
migrate_legacy_php_pool_flags

# Historical v0.7 releases made the managed AuthorizedKeysFile directory
# root-only (0700), which prevents sshd from reading customer keys after
# upgrade. Validate ownership and every entry before making this public-key
# directory traversable. Keep the migration only when independent evidence
# established that this installer owns an existing StePanel web service.
if (( stepanel_web_service_managed )); then
  install_journal_record configuration ssh_authorized_keys_directory_migration started retained \
    'validating and correcting legacy StePanel SSH authorized-keys directory permissions'
  install_migrate_ssh_authorized_keys_directory || exit 1
  install_journal_record configuration ssh_authorized_keys_directory_migration complete retained \
    'StePanel SSH authorized-keys directory is safe for sshd traversal'
fi

# Root-run recursive ownership and permission changes on tenant trees (site
# sealing) rely on the kernel refusing hard links and symlink follows the
# linking user is not entitled to. Pin both protections.
install -d -m 0755 /etc/sysctl.d
links_conf_tmp=$(mktemp /etc/sysctl.d/.60-stepanel-links.XXXXXX)
printf '%s\n' '# Managed by StePanel: tenant-tree ownership changes rely on these.' 'fs.protected_hardlinks = 1' 'fs.protected_symlinks = 1' > "$links_conf_tmp"
chmod 0644 "$links_conf_tmp"
mv -f "$links_conf_tmp" /etc/sysctl.d/60-stepanel-links.conf
for link_protection in fs.protected_hardlinks fs.protected_symlinks; do
  [[ $(sysctl -n "$link_protection" 2>/dev/null) == 1 ]] || sysctl -q -w "$link_protection=1" >/dev/null 2>&1 || true
  [[ $(sysctl -n "$link_protection" 2>/dev/null) == 1 ]] || { echo "$link_protection must be 1: site sealing depends on it, and it could not be enabled on this host." >&2; exit 1; }
done

install -d -m 0750 "$APP_DIR" "$DATA_DIR/imports" "$DATA_DIR/mail" "$DATA_DIR/apps" /var/www/sites
install -d -m 0755 -o root -g root /usr/local/bin
install -d -m 0755 -o root -g root "$PROXY_ROOT" "$VHOST_ROOT"
install -d -m 0700 -o root -g root /var/lib/stepanel-privileged
# The root broker refuses to run without durable journals. Keep this separate
# from helper-owned state so privileged recovery records cannot be modified by
# the unprivileged panel process.
install -d -m 0700 -o root -g root /var/lib/stepanel/recovery
chown root:root /var/lib/stepanel/recovery
chmod 0700 /var/lib/stepanel/recovery
install -d -m 0755 "$APP_DIR/integrations"
install_journal_record identity_setup started manual "creating or changing the stepanel system account and web-group membership; account database changes are outside file rollback"
id "$APP_USER" >/dev/null 2>&1 || useradd --system --home-dir "$APP_DIR" --shell /usr/sbin/nologin "$APP_USER"
# stepanel-gitctl runs private Git clones as this dedicated identity instead
# of root. It owns nothing persistent and belongs to no other group.
id stepanel-git >/dev/null 2>&1 || useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin stepanel-git
install -d -m 0750 -o "$APP_USER" -g "$APP_USER" /var/backups/stepanel
usermod -a -G "$WEB_GROUP" "$APP_USER"
install_journal_record identity_setup complete manual "stepanel account and web-group membership established; these host account changes are not automatically removed"
if [[ "$INSTALL_NODE" == "1" ]]; then bash "$ROOT_DIR/deploy/integrations/install-node-nvm.sh" "$APP_USER" "$APP_DIR/.nvm" "$NODE_VERSIONS"; fi
# A failed WP-CLI download must not roll back an otherwise working panel:
# blank PHP sites still work, and the summary says how to retry.
WPCLI_STATUS=skipped
if [[ "$INSTALL_WPCLI" == "1" ]]; then
  if bash "$ROOT_DIR/deploy/integrations/install-wp-cli.sh" "$WPCLI"; then
    WPCLI_STATUS=installed
  else
    WPCLI_STATUS=failed
    echo "WP-CLI could not be installed; WordPress site creation stays unavailable until it is (blank PHP sites work)." >&2
  fi
fi
if [[ "$INSTALL_SECURITY" == "1" ]]; then
  if [[ "$PKG" == "apt" ]]; then install_apt_packages clamav clamav-daemon inotify-tools; else dnf install -y clamav clamav-update inotify-tools; fi
  install -d -m 0700 "$DATA_DIR/quarantine"
fi
if [[ "$INSTALL_TLS" == "1" && "$WEB_SERVER" == "apache" ]]; then
  if [[ "$PKG" == "apt" ]]; then install_apt_packages certbot python3-certbot-apache; else dnf install -y certbot python3-certbot-apache; fi
fi
install -m 0755 "$ROOT_DIR/stepanel" "$APP_DIR/stepanel"
install -m 0755 -o root -g root "$ROOT_DIR/stepanel-root" /usr/local/sbin/stepanel-root
install -m 0755 -o root -g root "$ROOT_DIR/stepanelctl" /usr/local/bin/stepanelctl
printf '%s\n' 'http://127.0.0.1:8090' > "$INSTALL_TXN/cli-endpoint"
printf '%s\n' "$AUDIT_KEY" > "$INSTALL_TXN/audit.key"
install -m 0600 -o root -g root "$INSTALL_TXN/audit.key" /etc/stepanel-audit.key
install -m 0755 "$ROOT_DIR/deploy/integrations/install-fail2ban.sh" "$APP_DIR/integrations/install-fail2ban.sh"
install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-appctl" /usr/local/sbin/stepanel-appctl
install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-env-exec" /usr/local/sbin/stepanel-env-exec
install -d -m 0755 -o root -g root /usr/local/share/stepanel/python
install -m 0644 -o root -g root "$ROOT_DIR/deploy/python/gunicorn-23.0.0.requirements.txt" /usr/local/share/stepanel/python/gunicorn-23.0.0.requirements.txt
install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-gitctl" /usr/local/sbin/stepanel-gitctl
install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-runnerctl" /usr/local/sbin/stepanel-runnerctl
if [[ "$WEB_SERVER" == "caddy" ]]; then
  install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-caddy-proxyctl" /usr/local/sbin/stepanel-proxyctl
elif [[ "$WEB_SERVER" == "openlitespeed" ]]; then
  install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-ols-proxyctl" /usr/local/sbin/stepanel-proxyctl
else
  install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-proxyctl" /usr/local/sbin/stepanel-proxyctl
fi
install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-sitectl" /usr/local/sbin/stepanel-sitectl
install -m 0755 -o root -g root "$ROOT_DIR/deploy/integrations/stepanel-ensure-php-socket-root" /usr/local/sbin/stepanel-ensure-php-socket-root
"/usr/local/sbin/stepanel-ensure-php-socket-root" "$PHP_SOCKET_ROOT"
# One PHP-FPM master serves every site's pool. It holds a listening socket
# per pool and log pipes per child, so the default soft limit of 1024 open
# files lets a few hundred sites exhaust it; forks then fail and ondemand
# requests hang. The limit takes effect only when the master restarts.
FPM_DROPIN_CHANGED=0
for fpm_unit in "${FPM_UNITS[@]}"; do
  dropin="/etc/systemd/system/$fpm_unit.d/stepanel-socket-root.conf"
  install -d -o root -g root -m 0755 "$(dirname "$dropin")"
  # Site PHP (every pool runs under this service) gets the tenant egress
  # policy: no private networks or cloud instance metadata, which a
  # compromised plugin or an SSRF bug could otherwise reach.
  printf '[Service]\nExecStartPre=/usr/local/sbin/stepanel-ensure-php-socket-root %s\nLimitNOFILE=65536\n%s\n' "$PHP_SOCKET_ROOT" "$TENANT_EGRESS_LINES" > "$INSTALL_TXN/fpm-socket-root.conf"
  if ! { [[ -f $dropin ]] && [[ "$(cat "$dropin")" == "$(cat "$INSTALL_TXN/fpm-socket-root.conf")" ]]; }; then FPM_DROPIN_CHANGED=1; fi
  dropin_tmp=$(mktemp "${dropin}.XXXXXX")
  TXN_TEMPS+=("$dropin_tmp")
  install -m 0644 -o root -g root "$INSTALL_TXN/fpm-socket-root.conf" "$dropin_tmp"
  mv -f "$dropin_tmp" "$dropin"
done
# ext4 filesystems created with the quota feature, and XFS, enable quotas
# while mounting. The distribution quotaon.service then fails with "File
# exists" although enforcement is active. Replace its command with a wrapper
# that runs the same quotaon and fails only if a requested quota is not on.
install -m 0755 -o root -g root "$ROOT_DIR/deploy/integrations/stepanel-quotaon-boot" /usr/local/sbin/stepanel-quotaon-boot
QUOTAON_DROPIN=/etc/systemd/system/quotaon.service.d/stepanel-kernel-quota.conf
QUOTAON_DROPIN_INSTALLED=0
quotaon_fragment=$(systemctl show -p FragmentPath --value quotaon.service 2>/dev/null || true)
if [[ -n $quotaon_fragment && $quotaon_fragment != /dev/null ]]; then
  install -d -o root -g root -m 0755 "$(dirname "$QUOTAON_DROPIN")"
  printf '[Service]\nExecStart=\nExecStart=/usr/local/sbin/stepanel-quotaon-boot\n' > "$INSTALL_TXN/quotaon-kernel-quota.conf"
  quotaon_dropin_tmp=$(mktemp "${QUOTAON_DROPIN}.XXXXXX")
  TXN_TEMPS+=("$quotaon_dropin_tmp")
  install -m 0644 -o root -g root "$INSTALL_TXN/quotaon-kernel-quota.conf" "$quotaon_dropin_tmp"
  mv -f "$quotaon_dropin_tmp" "$QUOTAON_DROPIN"
  QUOTAON_DROPIN_INSTALLED=1
fi
install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-userctl" /usr/local/sbin/stepanel-userctl
install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-filectl" /usr/local/sbin/stepanel-filectl
# Root-owned and not writable: every privileged helper sources it.
install -d -m 0755 -o root -g root /usr/local/lib/stepanel
install -m 0644 -o root -g root "$ROOT_DIR/deploy/integrations/stepanel-site-location.sh" /usr/local/lib/stepanel/site-location.sh
install -m 0644 -o root -g root "$ROOT_DIR/deploy/lib/caddy-legacy-permissions.sh" /usr/local/lib/stepanel/caddy-legacy-permissions.sh
install -m 0644 -o root -g root "$ROOT_DIR/deploy/integrations/stepanel-quota-state.sh" /usr/local/lib/stepanel/quota-state.sh
# The tenant egress policy that app and task units include (stepanel-appctl).
install -d -m 0755 -o root -g root /etc/stepanel
install -m 0644 -o root -g root "$INSTALL_TXN/cli-endpoint" /etc/stepanel/cli-endpoint
printf '%s\n' "$TENANT_EGRESS_LINES" > "$INSTALL_TXN/tenant-egress.units"
tenant_egress_tmp=$(mktemp /etc/stepanel/.tenant-egress.XXXXXX)
TXN_TEMPS+=("$tenant_egress_tmp")
install -m 0644 -o root -g root "$INSTALL_TXN/tenant-egress.units" "$tenant_egress_tmp"
mv -f "$tenant_egress_tmp" /etc/stepanel/tenant-egress.units
if [[ "$WEB_SERVER" == "caddy" ]]; then
  install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-caddy-vhostctl" /usr/local/sbin/stepanel-vhostctl
elif [[ "$WEB_SERVER" == "openlitespeed" ]]; then
  install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-ols-vhostctl" /usr/local/sbin/stepanel-vhostctl
else
  install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-vhostctl" /usr/local/sbin/stepanel-vhostctl
fi
install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-dbctl" /usr/local/sbin/stepanel-dbctl
printf 'engine=%s\n' "$DB_ENGINE" > "$INSTALL_TXN/stepanel-dbctl.conf"
install -m 0600 -o root -g root "$INSTALL_TXN/stepanel-dbctl.conf" /etc/stepanel-dbctl.conf
printf '%s' "$DB_PASSWORD" > "$INSTALL_TXN/stepanel-db.password"
install -m 0640 -o root -g "$APP_USER" "$INSTALL_TXN/stepanel-db.password" /etc/stepanel-db.password
if [[ "$INSTALL_TLS" == "1" && "$WEB_SERVER" == "apache" ]]; then install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-certbot" /usr/local/sbin/stepanel-certbot; fi
if [[ -n "$FPM_LENS_BINARY" ]]; then install -m 0755 "$FPM_LENS_BINARY" /usr/local/bin/fpm-lens; fi
if [[ "$WEB_SERVER" == "apache" && "$PKG" == "apt" ]]; then
  install -m 0644 "$ROOT_DIR/deploy/apache/stepanel.conf" /etc/apache2/sites-available/stepanel.conf
  sed -i "s/panel\.example\.com/$PANEL_HOSTNAME/g" /etc/apache2/sites-available/stepanel.conf
  a2enmod proxy proxy_http proxy_fcgi setenvif rewrite headers >/dev/null
  if [[ -e /etc/apache2/conf-enabled/stepanel-proxy.conf ]]; then a2disconf stepanel-proxy >/dev/null; fi
  a2ensite stepanel >/dev/null
elif [[ "$WEB_SERVER" == "apache" ]]; then
  install -m 0644 "$ROOT_DIR/deploy/apache/stepanel-rhel.conf" /etc/httpd/conf.d/stepanel.conf
  sed -i "s/panel\.example\.com/$PANEL_HOSTNAME/g" /etc/httpd/conf.d/stepanel.conf
  if [[ -f /etc/httpd/conf.d/stepanel-proxy.conf ]]; then printf '%s\n' '# Superseded by the root-owned stepanel-proxy directory.' > /etc/httpd/conf.d/stepanel-proxy.conf; fi
fi
if [[ "$INSTALL_DB_ADMIN" == "1" && "$WEB_SERVER" == "apache" ]]; then
  db_admin_conf="$([[ "$PKG" == "apt" ]] && echo /etc/apache2/stepanel-panel/db-admin.conf || echo /etc/httpd/stepanel-panel/db-admin.conf)"
  db_admin_candidate="$INSTALL_TXN/stepanel-db-admin.conf"
  install -d -m 0755 -o root -g root "$(dirname "$db_admin_conf")"
  {
    printf 'Alias "%s" "%s"\n' "$DB_ADMIN_URL" "$DB_ADMIN_PATH"
    printf '<Directory "%s">\n' "$DB_ADMIN_PATH"
    printf '    DirectoryIndex index.php\n    Options SymLinksIfOwnerMatch\n    AllowOverride None\n    Require ip %s\n</Directory>\n' "$DB_ADMIN_ALLOW"
  } > "$db_admin_candidate"
  rm -f "$db_admin_conf"
  install -m 0644 -o root -g root "$db_admin_candidate" "$db_admin_conf"
  if [[ "$PKG" == "apt" ]]; then
    a2disconf phpmyadmin >/dev/null 2>&1 || true
    a2disconf phppgadmin >/dev/null 2>&1 || true
  fi
fi
if [[ "$INSTALL_DB_ADMIN" == "1" && "$WEB_SERVER" == "caddy" ]]; then
  install -d -m 0755 -o root -g root "$DB_ADMIN_POOL_DIR"
  cat > "$INSTALL_TXN/stepanel-db-admin-pool.conf" <<EOF
; Managed by StePanel. Dedicated, bounded PHP-FPM pool for database administration.
[stepanel-db-admin]
user = $DB_ADMIN_FPM_USER
group = $DB_ADMIN_FPM_USER
listen = $DB_ADMIN_SOCKET
listen.owner = caddy
listen.group = caddy
listen.mode = 0660
pm = ondemand
pm.max_children = 4
pm.process_idle_timeout = 10s
pm.max_requests = 200
request_terminate_timeout = 120s
clear_env = yes
security.limit_extensions = .php
php_admin_value[open_basedir] = $DB_ADMIN_PATH:/usr/share/php:/usr/share/javascript:/etc/phpmyadmin:/etc/phpMyAdmin:/etc/phppgadmin:/var/lib/php:/tmp
EOF
  install -m 0644 -o root -g root "$INSTALL_TXN/stepanel-db-admin-pool.conf" "$DB_ADMIN_POOL"
  # Every site's pool runs in this master: reload it gracefully instead of
  # cutting off in-flight requests, then wait for the new pool's socket.
  systemctl reload-or-restart "$DB_ADMIN_FPM_UNIT"
  for _ in {1..50}; do [[ -S "$DB_ADMIN_SOCKET" ]] && break; sleep 0.1; done
  [[ -S "$DB_ADMIN_SOCKET" ]] || { echo "The dedicated database-admin PHP-FPM pool did not create $DB_ADMIN_SOCKET." >&2; exit 1; }
fi
if [[ "$WEB_SERVER" == "caddy" ]]; then
  install -d -m 0755 /etc/caddy/stepanel.d
  getent passwd caddy >/dev/null 2>&1 || { echo 'The Caddy service account is unavailable.' >&2; exit 1; }
  caddy_uid=$(id -u caddy)
  caddy_gid=$(id -g caddy)
  [[ ! -L /var/lib/caddy ]] || { echo '/var/lib/caddy must not be a symbolic link.' >&2; exit 1; }
  if [[ ! -d /var/lib/caddy ]]; then
    install -d -m 0700 -o "$caddy_uid" -g "$caddy_gid" /var/lib/caddy
  fi
  [[ $(stat -c %u /var/lib/caddy) == "$caddy_uid" ]] || { echo '/var/lib/caddy must be owned by the Caddy service account.' >&2; exit 1; }
  install -d -m 0755 -o root -g root /etc/systemd/system/caddy.service.d
  {
    printf '%s\n' '[Service]' \
      'Environment=CADDY_ADMIN=unix//run/caddy/stepanel-admin.sock' \
      'RuntimeDirectory=caddy' \
      'RuntimeDirectoryMode=0750'
    if command -v selinuxenabled >/dev/null 2>&1 && selinuxenabled; then
      command -v semanage >/dev/null 2>&1 || { echo 'semanage is required to label the private Caddy admin socket on SELinux hosts.' >&2; exit 1; }
      command -v restorecon >/dev/null 2>&1 || { echo 'restorecon is required to label the private Caddy admin socket on SELinux hosts.' >&2; exit 1; }
      if (( SELINUX_CONFIGURATION_STARTED == 0 )); then
        install_journal_record selinux_configuration started manual 'persistent SELinux labels and booleans may remain after rollback'
        SELINUX_CONFIGURATION_STARTED=1
      fi
      if ! semanage fcontext -a -t httpd_var_run_t '/var/run/caddy(/.*)?' 2>/dev/null; then
        semanage fcontext -m -t httpd_var_run_t '/var/run/caddy(/.*)?'
      fi
      printf 'ExecStartPre=+%s -RF /run/caddy\n' "$(command -v restorecon)"
    fi
  } > /etc/systemd/system/caddy.service.d/stepanel-admin.conf
  chmod 0644 /etc/systemd/system/caddy.service.d/stepanel-admin.conf
  chown root:root /etc/systemd/system/caddy.service.d/stepanel-admin.conf
  cat > /etc/caddy/stepanel-global.caddy <<'EOF'
{
  admin unix//run/caddy/stepanel-admin.sock|0600
  order cache before rewrite
  cache {
    otter {
      configuration {
        size 1024
      }
    }
    max_cacheable_body_bytes 131072
    api {
      basepath /stepanel-cache-admin
      souin {
        basepath /souin
      }
    }
  }
}
EOF
  chmod 0644 /etc/caddy/stepanel-global.caddy
  chown root:root /etc/caddy/stepanel-global.caddy
  if [[ $CADDY_CACHE_ENABLED == 1 ]]; then
    rm -f /etc/caddy/stepanel-cache-disabled
  else
    install -o root -g root -m 0644 /dev/null /etc/caddy/stepanel-cache-disabled
  fi
  if ! grep -Fqx 'import /etc/caddy/stepanel-global.caddy' /etc/caddy/Caddyfile 2>/dev/null; then
    temp_caddyfile=$(mktemp /etc/caddy/.stepanel-caddyfile.XXXXXX)
    { printf 'import /etc/caddy/stepanel-global.caddy\n'; [[ ! -f /etc/caddy/Caddyfile ]] || cat /etc/caddy/Caddyfile; } > "$temp_caddyfile"
    chmod 0644 "$temp_caddyfile"
    chown root:root "$temp_caddyfile"
    mv -f "$temp_caddyfile" /etc/caddy/Caddyfile
  fi
  if [[ "$INSTALL_DB_ADMIN" == "1" ]]; then
    {
      # Match the URL itself and paths below it only (not /phpmyadminX), and
      # serve the package directory under any configured URL, as Apache's
      # Alias does. forward_auth runs before PHP: Caddy orders it first.
      printf '%s {\n\troute {\n' "$PANEL_HOSTNAME"
      printf '\t\t@dbadmin_allowed {\n\t\t\tpath %s %s/*\n\t\t\tremote_ip %s\n\t\t}\n' "$DB_ADMIN_URL" "$DB_ADMIN_URL" "$DB_ADMIN_ALLOW"
      printf '\t\thandle @dbadmin_allowed {\n'
      printf '\t\t\tforward_auth 127.0.0.1:8090 {\n\t\t\t\turi /database-admin-authorize\n\t\t\t}\n'
      printf '\t\t\tredir %s %s/ 308\n\t\t\turi strip_prefix %s\n' "$DB_ADMIN_URL" "$DB_ADMIN_URL" "$DB_ADMIN_URL"
      printf '\t\t\troot * %s\n\t\t\tphp_fastcgi unix/%s\n\t\t\tfile_server\n\t\t}\n' "$DB_ADMIN_PATH" "$DB_ADMIN_SOCKET"
      printf '\t\t@dbadmin_path path %s %s/*\n' "$DB_ADMIN_URL" "$DB_ADMIN_URL"
      printf '\t\thandle @dbadmin_path {\n\t\t\trespond "Forbidden" 403\n\t\t}\n'
      printf '\t}\n\treverse_proxy 127.0.0.1:8090\n}\n'
    } > /etc/caddy/stepanel.d/panel.caddy
  else
    printf '%s\n' "$PANEL_HOSTNAME {" $'\treverse_proxy 127.0.0.1:8090' '}' > /etc/caddy/stepanel.d/panel.caddy
  fi
  if [[ ! -f /etc/caddy/Caddyfile ]]; then
    printf 'import /etc/caddy/stepanel.d/*.caddy\n' > /etc/caddy/Caddyfile
  elif ! grep -Fqx 'import /etc/caddy/stepanel.d/*.caddy' /etc/caddy/Caddyfile; then
    printf '\nimport /etc/caddy/stepanel.d/*.caddy\n' >> /etc/caddy/Caddyfile
  fi
  echo 'Migrating historical StePanel Caddy site routes before service restart.'
  bash "$ROOT_DIR/deploy/integrations/stepanel-caddy-vhostctl" migrate-legacy
  caddy validate --config /etc/caddy/Caddyfile
  systemctl daemon-reload
  systemctl restart caddy
  if [[ " ${MIGRATING_WEB_SERVICES[*]} " == *' apache2 '* || " ${MIGRATING_WEB_SERVICES[*]} " == *' httpd '* ]]; then
    /usr/local/sbin/stepanel-vhostctl migrate-apache
  fi
  /usr/local/sbin/stepanel-vhostctl cache-sync
fi
install_journal_record filesystem_migration started manual "recursive app/data ownership and later site ACL updates are not reversed by file/database rollback"
chown -R root:root "$APP_DIR"
chmod 0755 "$APP_DIR"
if [[ -d "$APP_DIR/.nvm" ]]; then
  chown -R "$APP_USER:$APP_USER" "$APP_DIR/.nvm"
  # Isolated per-site identities (sp-*) are not members of the $APP_USER
  # group, so they need read/traverse access to run the managed Node
  # runtime without being able to write to it. o+rX adds read to every
  # file and execute/traverse only where owner or group already has it,
  # so plain data files do not become spuriously executable.
  chmod -R o+rX "$APP_DIR/.nvm"
fi
chown -R "$APP_USER:$APP_USER" "$DATA_DIR"
chown "$APP_USER:$WEB_GROUP" /var/www/sites
# Site users need to traverse the shared parent to reach their own directory,
# but must not be able to enumerate sibling tenant names. Each site directory
# enforces its own read/write boundary below this execute-only parent.
chmod 2711 /var/www/sites
install -d -m 0700 -o "$APP_USER" -g "$APP_USER" /var/www/sites/.stepanel-recovery
# Hosting accounts (ADR-0007): each account user joins stepanel-users, the
# group every helper requires before acting on a home. Site location records
# are root-owned, and placed sites stage on the /home filesystem so their
# activation stays one rename.
getent group stepanel-users >/dev/null || groupadd --system stepanel-users
install -d -m 0755 -o root -g root /etc/stepanel /etc/stepanel/sites
if [[ -n "$RCLONE_CONFIG" ]]; then
  rclone_config_dir="$DATA_DIR/credentials/rclone"
  install -d -m 0700 -o "$APP_USER" -g "$APP_USER" "$rclone_config_dir"
  rclone_config_stage=$(mktemp "$rclone_config_dir/.rclone.conf.XXXXXX")
  TXN_TEMPS+=("$rclone_config_stage")
  install -o "$APP_USER" -g "$APP_USER" -m 0600 -- "$RCLONE_CONFIG" "$rclone_config_stage"
  if ! runuser -u "$APP_USER" -- env RCLONE_CONFIG="$rclone_config_stage" rclone listremotes >/dev/null; then
    echo 'The staged rclone configuration is not usable by the StePanel service account; check its remote credentials and configuration.' >&2
    exit 1
  fi
  mv -f -- "$rclone_config_stage" "$rclone_config_dir/rclone.conf"
  chown "$APP_USER:$APP_USER" "$rclone_config_dir/rclone.conf"
  chmod 0600 "$rclone_config_dir/rclone.conf"
  # Upgrade from the former immutable location after its content is safely
  # copied into the private, service-writable credential directory.
  if [[ "$RCLONE_CONFIG" == /etc/stepanel/rclone.conf ]]; then rm -f -- /etc/stepanel/rclone.conf; fi
  RCLONE_CONFIG="$rclone_config_dir/rclone.conf"
  install_journal_record configuration complete retained 'rclone configuration staged as a private, service-writable credential file'
fi
install -d -m 0755 -o root -g root /home
if (( UNSAFE_LAB == 0 )); then
  # The initial preflight inspects the nearest existing ancestor so minimal
  # images without /var/www can still proceed. Once hosting paths exist,
  # repeat the mandatory check on the actual filesystems they will use.
  stepanel_user_quota_active /var/www || {
    echo 'production requires active, enforced user quotas on the created /var/www hosting filesystem.' >&2
    exit 1
  }
  stepanel_user_quota_active /home || {
    echo 'production requires active, enforced user quotas on the /home hosting filesystem.' >&2
    exit 1
  }
fi
install -d -m 0711 -o "$APP_USER" -g "$APP_USER" /home/.stepanel-manager-staging
install -d -m 0711 -o "$APP_USER" -g "$APP_USER" /home/.stepanel-recovery
write_env() {
  local key=$1 value=$2
  [[ "$value" != *$'\n'* && "$value" != *$'\r'* ]] || { echo "Invalid newline in $key." >&2; exit 1; }
  value=${value//\\/\\\\}
  value=${value//\"/\\\"}
  printf '%s="%s"\n' "$key" "$value"
}
# Preserve supported operator-managed runtime configuration when an upgrade
# regenerates the root-owned environment file. Installer-owned settings below
# are always rewritten from the validated installation plan. Only explicitly
# supported runtime settings are retained; test/failure-injection variables
# and installer-generated credentials are excluded here.
PRESERVED_RUNTIME_SETTINGS=(
  STEPANEL_ACCOUNT_STATE
  STEPANEL_ALERT_EMAIL_FROM
  STEPANEL_ALERT_EMAIL_TO
  STEPANEL_ALERT_SMTP_HOST
  STEPANEL_ALERT_SMTP_PASSWORD
  STEPANEL_ALERT_SMTP_PORT
  STEPANEL_ALERT_SMTP_USER
  STEPANEL_ALERT_WEBHOOK_SECRET
  STEPANEL_ALERT_WEBHOOK_URL
  STEPANEL_CLOUD_PROVIDER
  STEPANEL_DB_DATA_DIR
  STEPANEL_ENVIRONMENT_STATE
  STEPANEL_GIT_ALLOWED_HOSTS
  STEPANEL_GIT_RELEASE_MAX_AGE_HOURS
  STEPANEL_GIT_RELEASE_MAX_BYTES
  STEPANEL_GIT_RELEASE_MAX_TREE_BYTES
  STEPANEL_GIT_RELEASE_RETENTION
  STEPANEL_GIT_WEBHOOK_SECRET
  STEPANEL_HSTS_INCLUDE_SUBDOMAINS
  STEPANEL_HSTS_PRELOAD
  STEPANEL_LINODE_TOKEN
  STEPANEL_METRICS_PUBLIC
  STEPANEL_OFFSITE_TRANSFER_TIMEOUT
  STEPANEL_RECOVERY_PROOF_COMMAND
  STEPANEL_REDIS_STATE
  STEPANEL_REHEARSAL_INTERVAL_HOURS
  STEPANEL_RUNNER_ALLOWED_IMAGES
  STEPANEL_RUNNER_ALLOWED_REGISTRIES
  STEPANEL_RUNNER_MAX_IMAGE_BYTES
  STEPANEL_RUNNER_NETWORK_MODE
  STEPANEL_RUNNERCTL
  STEPANEL_SNAPSHOT_RECOVERY_ROOT
  STEPANEL_SSH_SERVERS
  STEPANEL_TASKCTL
  STEPANEL_TLS_CERT_FILE
  STEPANEL_TLS_KEY_FILE
  STEPANEL_TLS_TERMINATED
  STEPANEL_TRUSTED_PROXY_CIDRS
  STEPANEL_WORDPRESS_RECOVERY_PROOF
)
write_preserved_runtime_settings() {
  local key
  for key in "${PRESERVED_RUNTIME_SETTINGS[@]}"; do
    if [[ -v $key && -n ${!key} ]]; then write_env "$key" "${!key}"; fi
  done
}
env_tmp=$(mktemp /etc/ste-panel.env.XXXXXX)
TXN_TEMPS+=("$env_tmp")
{
  write_env STEPANEL_ENV production
  write_env STEPANEL_INSTALL_PROFILE "$INSTALL_PROFILE"
  write_env STEPANEL_WEBSERVER "$WEB_SERVER"
  write_env STEPANEL_WEB_SERVER_MANAGED "$SELECTED_WEB_SERVICE"
  write_env STEPANEL_WEB_GROUP "$WEB_GROUP"
  write_env STEPANEL_PHP_SOCKET_ROOT "$PHP_SOCKET_ROOT"
  write_env STEPANEL_LISTEN 127.0.0.1:8090
  write_env STEPANEL_ADMIN_USERNAME "$ADMIN_USERNAME"
  write_env STEPANEL_ADMIN_PASSWORD_HASH "$ADMIN_PASSWORD_HASH"
  if [[ -n $ADMIN_TOTP_SECRET ]]; then write_env STEPANEL_ADMIN_TOTP_SECRET "$ADMIN_TOTP_SECRET"; fi
  write_env STEPANEL_SESSION_SECRET "$SESSION_SECRET"
  write_env STEPANEL_ACCOUNT_KEY "$ACCOUNT_KEY"
  write_env STEPANEL_ENVIRONMENT_KEY "$ENVIRONMENT_KEY"
  # Retired master keys kept during a rotation; dropping them on upgrade
  # before startup has re-sealed every secret would make those secrets
  # unreadable.
  if [[ -n "${STEPANEL_ACCOUNT_PREVIOUS_KEYS:-}" ]]; then write_env STEPANEL_ACCOUNT_PREVIOUS_KEYS "$STEPANEL_ACCOUNT_PREVIOUS_KEYS"; fi
  if [[ -n "${STEPANEL_ENVIRONMENT_PREVIOUS_KEYS:-}" ]]; then write_env STEPANEL_ENVIRONMENT_PREVIOUS_KEYS "$STEPANEL_ENVIRONMENT_PREVIOUS_KEYS"; fi
  # Private addresses tenant code may reach (for example a remote database).
  if [[ -n "$TENANT_EGRESS_ALLOW" ]]; then write_env STEPANEL_TENANT_EGRESS_ALLOW "$TENANT_EGRESS_ALLOW"; fi
  # Retired audit-chain keys verify history signed before a rotation and
  # must stay while that history is retained.
  if [[ -n "${STEPANEL_AUDIT_PREVIOUS_KEYS:-}" ]]; then write_env STEPANEL_AUDIT_PREVIOUS_KEYS "$STEPANEL_AUDIT_PREVIOUS_KEYS"; fi
  write_env STEPANEL_PANEL_HOSTNAME "$PANEL_HOSTNAME"
  write_env STEPANEL_DNS_MODE "$DNS_MODE"
  write_env STEPANEL_DB_ENGINE "$DB_ENGINE"
  write_env STEPANEL_DB_VERSION "$DB_VERSION"
  write_env STEPANEL_DB_ADMIN_URL "$DB_ADMIN_URL"
  write_env STEPANEL_DB_ADMIN_ALLOW "$DB_ADMIN_ALLOW"
  write_env STEPANEL_DB_HOST "$DB_HOST"
  write_env STEPANEL_DB_USER "$DB_USER"
  write_env STEPANEL_IMPORT_ROOT "$DATA_DIR/imports"
  write_env STEPANEL_WEB_ROOT /var/www
  write_env STEPANEL_HOME_ROOT /home
  if (( UNSAFE_LAB == 1 )); then
    write_env STEPANEL_UNSAFE_LAB 1
    for bypass_var in "${requested_bypasses[@]}"; do write_env "$bypass_var" 1; done
  fi
  write_env STEPANEL_MAIL_ROOT "$DATA_DIR/mail"
  write_env STEPANEL_NVM_DIR "$APP_DIR/.nvm"
  write_env STEPANEL_PROXY_ROOT "$PROXY_ROOT"
  write_env STEPANEL_APP_ROOT "$DATA_DIR/apps"
  write_env STEPANEL_MALWARE_ROOT "$DATA_DIR/quarantine"
  write_env STEPANEL_APPCTL /usr/local/sbin/stepanel-appctl
  write_env STEPANEL_GITCTL /usr/local/sbin/stepanel-gitctl
  write_env STEPANEL_PROXYCTL /usr/local/sbin/stepanel-proxyctl
  write_env STEPANEL_SITECTL /usr/local/sbin/stepanel-sitectl
  write_env STEPANEL_VHOSTCTL /usr/local/sbin/stepanel-vhostctl
  write_env STEPANEL_VHOST_ROOT "$VHOST_ROOT"
  if [[ "$DB_LOCAL_HELPER" == "1" ]]; then write_env STEPANEL_DBCTL /usr/local/sbin/stepanel-dbctl; fi
  write_env STEPANEL_AUDIT_LOG "$DATA_DIR/audit.jsonl"
  write_env STEPANEL_AUDIT_KEY "$AUDIT_KEY"
  write_env STEPANEL_BACKUP_SIGNING_KEY "$BACKUP_SIGNING_KEY"
  write_env STEPANEL_BACKUP_ENCRYPTION_KEY "$BACKUP_ENCRYPTION_KEY"
  # Retired backup keys still decrypt older backups; dropping them on upgrade
  # would make those backups unrestorable.
  if [[ -n "${STEPANEL_BACKUP_ENCRYPTION_PREVIOUS_KEYS:-}" ]]; then write_env STEPANEL_BACKUP_ENCRYPTION_PREVIOUS_KEYS "$STEPANEL_BACKUP_ENCRYPTION_PREVIOUS_KEYS"; fi
  write_env STEPANEL_BACKUP_ROOT /var/backups/stepanel
  if [[ -n "${STEPANEL_OFFSITE_TARGET:-}" ]]; then write_env STEPANEL_OFFSITE_TARGET "$STEPANEL_OFFSITE_TARGET"; fi
  if [[ -n "$AUDIT_CHECKPOINT_TARGET" ]]; then
    write_env STEPANEL_AUDIT_CHECKPOINT_TARGET "$AUDIT_CHECKPOINT_TARGET"
    write_env STEPANEL_AUDIT_CHECKPOINT_KEY_ID "$AUDIT_CHECKPOINT_KEY_ID"
  fi
  if [[ -n "$AUDIT_CHECKPOINT_KEYRING_DIR" ]]; then write_env STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR "$AUDIT_CHECKPOINT_KEYRING_DIR"; fi
  if [[ -n "$AUDIT_CHECKPOINT_SIGNING_KEY" ]]; then write_env STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY "$AUDIT_CHECKPOINT_SIGNING_KEY"; fi
  write_env STEPANEL_REQUIRE_OFFSITE_BACKUP "$REQUIRE_OFFSITE_BACKUP"
  # The offsite target is an S3 bucket with Object Lock (docs/OFFSITE_OBJECT_LOCK.md).
  if [[ "$OFFSITE_OBJECT_LOCK" == "1" ]]; then write_env STEPANEL_OFFSITE_OBJECT_LOCK 1; fi
  if [[ -n "$RCLONE_CONFIG" ]]; then write_env RCLONE_CONFIG "$RCLONE_CONFIG"; fi
  write_env STEPANEL_JOB_STATE "$DATA_DIR/jobs.json"
  write_env STEPANEL_CONTROL_PLANE_DB "$DATA_DIR/stepanel-control.db"
  write_env STEPANEL_SESSION_STATE "$DATA_DIR/sessions.json"
  write_env STEPANEL_RECOVERY_ROOT /var/www/sites/.stepanel-recovery
  write_env STEPANEL_WPRESS_EXTRACT "$WPRESS_EXTRACT"
  write_env STEPANEL_WPCLI "$WPCLI"
  write_env STEPANEL_SUDO /usr/bin/sudo
  write_env STEPANEL_ROOT_BROKER_SOCKET /run/stepanel-root-broker.sock
  write_env STEPANEL_STAGE_RETENTION_HOURS "$STAGE_RETENTION_HOURS"
  write_env STEPANEL_MIN_FREE_BYTES "$MIN_FREE_BYTES"
  write_env STEPANEL_MAX_UPLOAD_BYTES "$MAX_UPLOAD_BYTES"
  write_env STEPANEL_MAX_ARCHIVE_ENTRIES "$MAX_ARCHIVE_ENTRIES"
  write_env STEPANEL_MAX_CONCURRENT_JOBS "$MAX_CONCURRENT_JOBS"
  write_env STEPANEL_WORKER_MODE external
  write_env STEPANEL_FTP_PASSIVE_MIN "$FTP_PASSIVE_MIN"
  write_env STEPANEL_FTP_PASSIVE_MAX "$FTP_PASSIVE_MAX"
  if [[ "$WEB_SERVER" == "apache" && ( "$INSTALL_TLS" == "1" || -x /usr/local/sbin/stepanel-certbot ) ]]; then write_env STEPANEL_CERTBOT /usr/local/sbin/stepanel-certbot; fi
  write_preserved_runtime_settings
} > "$env_tmp"
chmod 0600 "$env_tmp"
mv -f "$env_tmp" "$ENV_FILE"
unset AUDIT_KEY
# Initialize SQLite as the panel account before starting the root broker. The
# broker shares this database for fencing and must not create a root-owned
# file that the panel and worker cannot write on a fresh installation.
install_journal_record control_plane_database initialization_started reversible "initializing the shared SQLite database as $APP_USER before root broker activation"
runuser -u "$APP_USER" -- "$APP_DIR/stepanel" initialize-control-plane-db "$DATA_DIR/stepanel-control.db"
[[ $(stat -c '%U:%a' "$DATA_DIR/stepanel-control.db") == "$APP_USER:600" ]] || { echo 'Control-plane database initialization did not preserve service ownership and private mode.' >&2; exit 1; }
install_journal_record control_plane_database initialization_complete reversible "shared SQLite database initialized by $APP_USER with private file mode before broker activation"
install -m 0644 "$ROOT_DIR/deploy/stepanel.service" /etc/systemd/system/stepanel.service
install -m 0644 "$ROOT_DIR/deploy/stepanel-worker.service" /etc/systemd/system/stepanel-worker.service
install -m 0644 "$ROOT_DIR/deploy/stepanel-root-broker.service" /etc/systemd/system/stepanel-root-broker.service
install -m 0644 -o root -g root "$ROOT_DIR/deploy/stepanel-app-ports.service" /etc/systemd/system/stepanel-app-ports.service
# Hourly comparison of the managed files with the manifest recorded after commit.
install -m 0755 -o root -g root "$ROOT_DIR/deploy/integrations/stepanel-driftctl" /usr/local/sbin/stepanel-driftctl
install -m 0644 -o root -g root "$ROOT_DIR/deploy/stepanel-config-drift.service" /etc/systemd/system/stepanel-config-drift.service
install -m 0644 -o root -g root "$ROOT_DIR/deploy/stepanel-config-drift.timer" /etc/systemd/system/stepanel-config-drift.timer
# useradd/usermod take the account database lock files under /etc. Keep the
# broker's ProtectSystem=full policy narrow while making those namespace paths
# present; touch never truncates an existing lock held by another process.
for account_lock in /etc/.pwd.lock /etc/.grp.lock /etc/.shadow.lock /etc/.gshadow.lock; do
  touch "$account_lock"
  chmod 0600 "$account_lock"
done
install -m 0644 "$ROOT_DIR/deploy/stepanel.logrotate" /etc/logrotate.d/stepanel
# Native installs use the root-owned broker service and its peer-authorized
# Unix socket. Remove the pre-socket sudo policy during upgrades so the panel
# service has no sudo capability at all.
rm -f /etc/sudoers.d/stepanel
if [[ "$INSTALL_SECURITY" == "1" ]]; then install -m 0755 "$ROOT_DIR/deploy/integrations/stepanel-malware-guard" /usr/local/sbin/stepanel-malware-guard; install -m 0644 "$ROOT_DIR/deploy/stepanel-malware-guard.service" /etc/systemd/system/stepanel-malware-guard.service; fi
if command -v selinuxenabled >/dev/null 2>&1 && selinuxenabled; then
  if (( SELINUX_CONFIGURATION_STARTED == 0 )); then
    install_journal_record selinux_configuration started manual 'restorecon and persistent SELinux boolean changes may remain after rollback'
    SELINUX_CONFIGURATION_STARTED=1
  fi
  command -v semanage >/dev/null 2>&1 || { echo 'semanage is required to configure SELinux labels for placed-site document roots' >&2; exit 1; }
  if command -v restorecon >/dev/null 2>&1; then
    restorecon_paths=(/opt/stepanel /var/lib/ste-panel /var/lib/stepanel /var/lib/stepanel/recovery /var/lib/stepanel-privileged /var/backups/stepanel /var/www/sites "$PROXY_ROOT" "$VHOST_ROOT")
    [[ "$WEB_SERVER" == "apache" ]] && restorecon_paths+=(/etc/httpd/conf.d/stepanel.conf)
    restorecon -RF "${restorecon_paths[@]}"
  fi
  if command -v setsebool >/dev/null 2>&1; then setsebool -P httpd_can_network_connect 1; fi
  # Placed sites are served from /home (ADR-0007). The targeted policy
  # already labels ~/public_html; label addon and subdomain roots and the
  # per-site PHP state the same way, and let the web server use home dirs.
  if command -v setsebool >/dev/null 2>&1; then setsebool -P httpd_enable_homedirs 1; fi
  if command -v semanage >/dev/null 2>&1; then
    semanage fcontext -a -t httpd_user_content_t '/home/[^/]+/([a-z0-9-]+\.)+[a-z][a-z0-9-]*(/.*)?' 2>/dev/null || semanage fcontext -m -t httpd_user_content_t '/home/[^/]+/([a-z0-9-]+\.)+[a-z][a-z0-9-]*(/.*)?'
    semanage fcontext -a -t httpd_user_rw_content_t '/home/[^/]+/\.stepanel/sites/[^/]+/php(/.*)?' 2>/dev/null || semanage fcontext -m -t httpd_user_rw_content_t '/home/[^/]+/\.stepanel/sites/[^/]+/php(/.*)?'
  fi
  if command -v restorecon >/dev/null 2>&1 && [[ -d /etc/stepanel/sites ]]; then
    # Existing account-placed sites need the corrected labels after install or
    # upgrade too. Resolve roots through the root-owned placement registry so
    # only StePanel-managed document trees are traversed.
    # shellcheck source=deploy/integrations/stepanel-site-location.sh
    . /usr/local/lib/stepanel/site-location.sh
    for location_record in /etc/stepanel/sites/*/location; do
      [[ -f $location_record && ! -L $location_record ]] || continue
      site_name=$(basename "$(dirname "$location_record")")
      stepanel_site_location "$site_name" || { echo "cannot resolve SELinux document root for managed site $site_name" >&2; exit 1; }
      [[ -d $public_root && ! -L $public_root ]] || continue
      restorecon -RF "$public_root"
    done
  fi
  install_journal_record selinux_configuration complete manual "SELinux labels and persistent booleans are outside installer rollback"
fi
systemctl daemon-reload
# Clear a boot-time quotaon failure that the wrapper now classifies. A
# remaining failure means a requested quota is really off; report it, since
# the installer has already verified the quotas StePanel itself depends on.
if (( QUOTAON_DROPIN_INSTALLED )) && systemctl is-failed --quiet quotaon.service; then
  systemctl restart quotaon.service || echo 'warning: quotaon.service still fails; a filesystem requests quotas that are not on. Inspect: journalctl -b -u quotaon.service' >&2
fi
# Rewrite units generated by earlier builds:
# - task units loaded the notification webhook file into the tenant task's
#   environment and passed the URL on the command line; the privileged
#   task-notify step keeps it out of tenant-readable environments and argv;
# - task units executed their script, and Python units executed gunicorn,
#   from paths SELinux labels non-executable for services (var_lib_t, web
#   content); both now run through an interpreter that may read them.
units_migrated=0
for app_unit in /etc/systemd/system/stepanel-task-*.service /etc/systemd/system/stepanel-app-*-python.service; do
  [[ -f $app_unit && ! -L $app_unit ]] || continue
  grep -Eq '^EnvironmentFile=-/var/lib/stepanel/tasks/|task-webhook "\$\{STEPANEL_TASK_WEBHOOK_URL\}"|^ExecStart=/var/lib/stepanel/tasks/|^ExecStart=[^ ]*/bin/gunicorn ' "$app_unit" || continue
  unit_staged=$(mktemp /etc/systemd/system/.stepanel-unit-migrate.XXXXXX)
  sed -e '/^EnvironmentFile=-\/var\/lib\/stepanel\/tasks\//d' \
      -e 's#^ExecStopPost=-/usr/bin/env -i /opt/stepanel/stepanel task-webhook "\${STEPANEL_TASK_WEBHOOK_URL}" \([a-z0-9_-]*\) \([A-Za-z0-9_-]*\) .*#ExecStopPost=-+/usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin /usr/local/sbin/stepanel-appctl task-notify \1 \2 ${SERVICE_RESULT} ${EXIT_CODE} ${EXIT_STATUS}#' \
      -e 's#^ExecStart=/var/lib/stepanel/tasks/#ExecStart=/bin/bash /var/lib/stepanel/tasks/#' \
      -e 's#^ExecStart=\([^ ]*\)/bin/gunicorn #ExecStart=\1/bin/python -m gunicorn #' \
      "$app_unit" > "$unit_staged"
  chmod 0644 "$unit_staged"; chown root:root "$unit_staged"
  mv -f "$unit_staged" "$app_unit"
  units_migrated=1
done
# App and task units carry the current tenant egress policy; replace whatever
# IPAddressAllow/IPAddressDeny lines an earlier build or policy wrote. Each
# unit applies it at its next start.
for app_unit in /etc/systemd/system/stepanel-app-*.service /etc/systemd/system/stepanel-task-*.service; do
  [[ -f $app_unit && ! -L $app_unit ]] || continue
  grep -qx 'NoNewPrivileges=true' "$app_unit" || continue
  current_policy=$(grep -E '^IPAddress(Allow|Deny)=' "$app_unit" || true)
  [[ $current_policy != "$TENANT_EGRESS_LINES" ]] || continue
  unit_staged=$(mktemp /etc/systemd/system/.stepanel-unit-migrate.XXXXXX)
  awk -v policy="$TENANT_EGRESS_LINES" '
    /^IPAddress(Allow|Deny)=/ { next }
    { print }
    $0 == "NoNewPrivileges=true" && !done { print policy; done = 1 }
  ' "$app_unit" > "$unit_staged"
  chmod 0644 "$unit_staged"; chown root:root "$unit_staged"
  mv -f "$unit_staged" "$app_unit"
  units_migrated=1
done
if (( units_migrated )); then systemctl daemon-reload; fi
# A build applied the panel ACL before `chmod 2750` when sealing a site; the
# chmod reset the ACL mask to r-x and removed the panel's write access, which
# breaks release staging. Re-apply the ACL (recalculating the mask) on sites
# whose root still has that mask.
if command -v getfacl >/dev/null 2>&1 && command -v setfacl >/dev/null 2>&1; then
  for site_root in /var/www/sites/*/; do
    site_root=${site_root%/}
    [[ -d $site_root && ! -L $site_root && ${site_root##*/} =~ ^[a-z0-9_-]{1,32}$ ]] || continue
    getfacl -p "$site_root" 2>/dev/null | grep -qx 'mask::r-x' || continue
    setfacl -R -m u:stepanel:rwX "$site_root"
    find "$site_root" -type d -exec setfacl -m d:u:stepanel:rwx {} +
  done
fi
# Site accounts run PHP-FPM under their own Unix identities. Keep the shared
# parent execute-only for them so they can traverse to their own private site
# directory without being able to list sibling tenant names. Legacy helpers
# may have left this directory at 2750, which makes every site's PHP files
# unreachable to its isolated FPM identity.
chmod 2711 /var/www/sites || { echo 'Could not enable private site traversal on /var/www/sites' >&2; exit 1; }
[[ $(stat -c '%a' -- /var/www/sites) == 2711 ]] || {
  echo 'Shared site root must be mode 2711 before PHP-FPM services can serve isolated sites' >&2
  exit 1
}
install_journal_record filesystem_migration complete manual "existing app/data ownership and site ACL changes may remain after a failed install"
# An earlier build bind-mounted /var/www with nosymfollow. That also blocks the
# symlinks Python virtualenvs and node_modules rely on, so retire it. Symlink
# isolation for served content is enforced by the vhost helpers instead.
if [[ -e /etc/systemd/system/stepanel-nosymfollow.service ]]; then
  install_journal_record legacy_mount_retirement started manual "removing the obsolete nosymfollow unit/helper and possibly unmounting /var/www; rollback does not reinstate the mount"
  systemctl disable --now stepanel-nosymfollow.service
  rm -f /etc/systemd/system/stepanel-nosymfollow.service /usr/local/sbin/stepanel-nosymfollow
  systemctl daemon-reload
  if [[ $(findmnt -no TARGET -T /var/www) == /var/www ]] && findmnt -no OPTIONS -T /var/www | tr ',' '\n' | grep -Fxq nosymfollow; then
    umount /var/www
  fi
  install_journal_record legacy_mount_retirement complete manual "legacy nosymfollow service retired; inspect mount state after failure"
fi
if [[ "$WEB_SERVER" == "apache" ]]; then
  if command -v apachectl >/dev/null 2>&1; then apachectl -t; else httpd -t; fi
fi
systemctl enable --now "$APACHE_SERVICE" "$DB_SERVICE" "${FPM_UNITS[@]}"
if (( FPM_DROPIN_CHANGED || PHP_POOL_MIGRATION_CHANGED )); then
  systemctl daemon-reload
  systemctl restart "${FPM_UNITS[@]}"
fi
if [[ "$WEB_SERVER" == "apache" ]]; then
  systemctl reload "$APACHE_SERVICE"
elif [[ "$WEB_SERVER" == "openlitespeed" ]]; then
  "$LSWSCTRL" restart
else
  systemctl reload "$APACHE_SERVICE"
fi
if [[ "$WEB_SERVER" == "caddy" ]]; then
  # Caddy runs as an unprivileged service account and cannot install its
  # internal CA into the host trust store itself. Recovery proofs use normal
  # TLS verification for Caddy's private *.localhost routes, so establish the
  # documented trust before enabling those proofs. Prefer Caddy's own helper;
  # on minimal RHEL hosts it can fail while attempting optional NSS/Java store
  # integration even though the system trust store can be updated directly.
  install_journal_record trust_store started manual "Caddy local CA trust may add a host certificate outside the installer file transaction"
  if ! caddy trust --config /etc/caddy/Caddyfile; then
    CADDY_LOCAL_CA=/var/lib/caddy/.local/share/caddy/pki/authorities/local/root.crt
    if [[ ! -f "$CADDY_LOCAL_CA" || -L "$CADDY_LOCAL_CA" ]] || \
      ! openssl x509 -in "$CADDY_LOCAL_CA" -noout -checkend 0 >/dev/null 2>&1 || \
      ! openssl x509 -in "$CADDY_LOCAL_CA" -noout -ext basicConstraints 2>/dev/null | grep -q 'CA:TRUE'; then
      echo 'Caddy internal CA is unavailable or invalid; HTTPS WordPress recovery proofs would fail closed.' >&2
      exit 1
    fi
    if [[ "$PKG" == "apt" ]]; then
      install -o root -g root -m 0644 "$CADDY_LOCAL_CA" /usr/local/share/ca-certificates/stepanel-caddy-local-root.crt
      update-ca-certificates
    else
      install -D -o root -g root -m 0644 "$CADDY_LOCAL_CA" /etc/pki/ca-trust/source/anchors/stepanel-caddy-local-root.crt
      update-ca-trust extract
    fi
  fi
  install_journal_record trust_store complete manual "Caddy local CA trust may remain after failed installation"
fi
if ! systemctl enable --now stepanel-root-broker.service; then
  echo 'The StePanel root broker did not start on its first attempt; waiting briefly for systemd recovery before starting panel services.' >&2
fi
root_broker_ready=0
for _ in {1..30}; do
  if runuser -u "$APP_USER" -- env \
      STEPANEL_ENV=production \
      STEPANEL_ROOT_BROKER_SOCKET=/run/stepanel-root-broker.sock \
      /usr/local/sbin/stepanel-root health >/dev/null 2>&1; then
    root_broker_ready=1
    break
  fi
  sleep 1
done
if (( root_broker_ready != 1 )); then
  echo 'The StePanel root broker did not become ready; the panel and worker were not started. Inspect stepanel-root-broker.service and its journal, then retry after fixing the reported host restriction.' >&2
  systemctl --no-pager --full status stepanel-root-broker.service >&2 || true
  journalctl -u stepanel-root-broker.service --no-pager -n 40 >&2 || true
  exit 1
fi
systemctl enable --now stepanel.service stepanel-worker.service
# Application port routing (stepanel-appctl ports-sync) at every boot.
systemctl enable --now stepanel-app-ports.service
install_journal_record activation complete partial "core web, database, PHP-FPM, broker, panel and worker activation attempted; prior service state is restored on handled failure"
install_journal_record verification started partial "waiting for the installed panel readiness endpoint"
health_ready=0
for _ in {1..120}; do
  if curl --noproxy '*' --fail --silent --max-time 2 http://127.0.0.1:8090/readyz >/dev/null; then health_ready=1; break; fi
  sleep 1
done
if (( health_ready != 1 )); then
  echo 'StePanel failed its post-install health check.' >&2
  # /readyz hides failure details from the network, so name each failing
  # check and its likely fix here before the raw diagnostics.
  readyz_body=$(curl --noproxy '*' --silent --max-time 2 http://127.0.0.1:8090/readyz 2>/dev/null || true)
  failing_checks=$(python3 -c 'import json,sys
try:
    checks = json.load(sys.stdin).get("checks", {})
except ValueError:
    sys.exit(0)
print(" ".join(sorted(name for name, check in checks.items() if not check.get("ready"))))' <<<"$readyz_body" 2>/dev/null || true)
  for failing_check in $failing_checks; do
    case $failing_check in
      offsite_backup)
        echo "What failed: the off-site backup location ${STEPANEL_OFFSITE_TARGET:-(not set)} is not usable by the panel's service account ($APP_USER)." >&2
        if [[ -n "${STEPANEL_OFFSITE_TARGET:-}" ]] && command -v rclone >/dev/null 2>&1; then
          offsite_probe=$(runuser -u "$APP_USER" -- env RCLONE_CONFIG="${RCLONE_CONFIG:-}" timeout 60 rclone lsf --max-depth 1 "$STEPANEL_OFFSITE_TARGET" 2>&1 >/dev/null | tail -n 3) || true
          if [[ -n $offsite_probe ]]; then
            printf '  rclone, run as %s, reported: %s\n' "$APP_USER" "$offsite_probe" >&2
          else
            printf '  rclone works as %s outside the service, so the service sandbox blocks it: the panel may write only to %s. Use a network remote (S3, B2, SFTP), not a folder on this server.\n' "$APP_USER" "$(systemctl show stepanel.service -p ReadWritePaths --value 2>/dev/null)" >&2
          fi
        fi
        echo '  The setup wizard tested this location as root. Check that the saved credentials still work and, for a local or SFTP path, that the stepanel account may write there.' >&2
        print_install_failed_attempt_recovery "${CONFIG_FILE:-}" "$ROOT_DIR/install.sh"
        ;;
      *) echo "What failed: readiness check $failing_check (details in the log lines below)." >&2 ;;
    esac
  done
  echo 'Last /readyz response:' >&2
  curl --noproxy '*' --silent --show-error --max-time 2 http://127.0.0.1:8090/readyz >&2 || true
  echo >&2
  systemctl show stepanel.service -p MainPID -p NoNewPrivileges -p RestrictSUIDSGID -p ProtectSystem -p ProtectHome -p PrivateTmp -p PrivateDevices -p RestrictNamespaces -p ReadWritePaths 2>/dev/null || true
  # The panel's own last words name the cause (a refused database path, a
  # failed migration, invalid configuration); show them before rolling back.
  echo 'Last panel and worker log lines:' >&2
  # Keep the first startup failure when systemd is retrying rapidly. A short
  # tail can contain only the latest ExecStartPre checks and hide the original
  # panel or worker error behind the restart loop.
  journalctl -u stepanel.service -u stepanel-worker.service --since "-10 min" --no-pager -o short-iso 2>/dev/null | grep -v ' systemd\[1\]: ' | tail -250 >&2 || true
  false
fi
# Persist the optional work list before the core commit. If the process or host
# stops afterward, the journal identifies actions not yet started.
declare -a POST_INSTALL_PENDING=() POST_INSTALL_PLAN=()
if [[ "$INSTALL_SECURITY" == "1" ]]; then POST_INSTALL_PLAN+=(enable:stepanel-malware-guard); fi
if [[ "$INSTALL_MAIL" == "1" && "$ACTIVATE_MAIL" == "1" ]]; then
  POST_INSTALL_PLAN+=("enable:$([[ "$PKG" == "apt" ]] && echo exim4 || echo exim)" enable:dovecot "enable:$MAIL_SPAM_SERVICE")
elif [[ "$INSTALL_MAIL" == "1" ]]; then
  [[ "$MAIL_EXIM_PREEXISTING" == "1" ]] || POST_INSTALL_PLAN+=("disable:$([[ "$PKG" == "apt" ]] && echo exim4 || echo exim)")
  [[ "$MAIL_DOVECOT_PREEXISTING" == "1" ]] || POST_INSTALL_PLAN+=(disable:dovecot)
  [[ "$MAIL_SPAM_PREEXISTING" == "1" ]] || POST_INSTALL_PLAN+=("disable:$MAIL_SPAM_SERVICE")
fi
if [[ "$INSTALL_FTP" == "1" && "$ACTIVATE_FTP" == "1" ]]; then
  POST_INSTALL_PLAN+=(enable:vsftpd)
elif [[ "$INSTALL_FTP" == "1" && "$FTP_PREEXISTING" == "0" ]]; then
  POST_INSTALL_PLAN+=(disable:vsftpd)
fi
if [[ "$INSTALL_TLS" == "1" && "$WEB_SERVER" == "apache" ]]; then POST_INSTALL_PLAN+=(enable:certbot.timer); fi
if [[ "$INSTALL_FAIL2BAN" == "1" ]]; then POST_INSTALL_PLAN+=(configure:fail2ban); fi
POST_INSTALL_PLAN+=(record:managed-files enable:stepanel-config-drift.timer)
POST_INSTALL_PLAN_TEXT=none
if (( ${#POST_INSTALL_PLAN[@]} )); then
  POST_INSTALL_PLAN_TEXT=$(IFS=,; printf '%s' "${POST_INSTALL_PLAN[*]}")
fi
install_journal_record post_install planned retained "actions=$POST_INSTALL_PLAN_TEXT"
INSTALL_COMMITTED=1
control_plane_txn_commit
# Also clear a drain left by an installer interrupted before this run started.
# After power loss the services may be inactive during installer startup, so
# UPGRADE_DRAIN_ACTIVE is not sufficient to identify a persisted stale drain.
if [[ -f "$DATA_DIR/stepanel-control.db" ]]; then
  upgrade_cli upgrade-drain end "$DATA_DIR/stepanel-control.db" \
    || echo "Warning: could not clear the upgrade drain; changes resume when it expires. Run: runuser -u $APP_USER -- $APP_DIR/stepanel upgrade-drain end $DATA_DIR/stepanel-control.db" >&2
fi
INSTALL_JOURNAL_TERMINAL=1
trap - ERR EXIT INT TERM
install_journal_record commit complete manual "core installation committed; optional integrations are reported separately and package changes remain" || echo 'Could not append installer commit record; preserve installer output as evidence.' >&2
declare -a POST_COMMIT_CLEANUP_PENDING=()
for temporary in "${TXN_TEMPS[@]}"; do
  if ! rm -f "$temporary"; then POST_COMMIT_CLEANUP_PENDING+=("$temporary"); fi
done
if ! rm -rf "$INSTALL_TXN"; then POST_COMMIT_CLEANUP_PENDING+=("$INSTALL_TXN"); fi
if (( ${#EARLY_PHP_POOL_BACKUPS[@]} )) && ! rm -rf -- "$EARLY_PHP_POOL_BACKUP_DIR"; then
  POST_COMMIT_CLEANUP_PENDING+=("$EARLY_PHP_POOL_BACKUP_DIR")
fi
if (( ${#POST_COMMIT_CLEANUP_PENDING[@]} )); then
  echo 'Core installation is committed, but private installer transaction files could not all be removed:' >&2
  printf '  %s\n' "${POST_COMMIT_CLEANUP_PENDING[@]}" >&2
fi
. "$ROOT_DIR/deploy/lib/install-postcommit.sh"
if [[ "$INSTALL_SECURITY" == "1" ]]; then
  install_optional_postcommit_action stepanel-malware-guard 'systemctl enable --now stepanel-malware-guard' systemctl enable --now stepanel-malware-guard
fi
if [[ "$INSTALL_MAIL" == "1" && "$ACTIVATE_MAIL" == "1" ]]; then
  mail_service="$([[ "$PKG" == "apt" ]] && echo exim4 || echo exim)"
  install_optional_postcommit_action "$mail_service" "systemctl enable --now $mail_service" systemctl enable --now "$mail_service"
  install_optional_postcommit_action dovecot 'systemctl enable --now dovecot' systemctl enable --now dovecot
  install_optional_postcommit_action "$MAIL_SPAM_SERVICE" "systemctl enable --now $MAIL_SPAM_SERVICE" systemctl enable --now "$MAIL_SPAM_SERVICE"
elif [[ "$INSTALL_MAIL" == "1" ]]; then
  if [[ "$MAIL_EXIM_PREEXISTING" == "0" ]]; then
    mail_service="$([[ "$PKG" == "apt" ]] && echo exim4 || echo exim)"
    install_optional_postcommit_action "disable:$mail_service" "systemctl disable --now $mail_service" systemctl disable --now "$mail_service"
  fi
  if [[ "$MAIL_DOVECOT_PREEXISTING" == "0" ]]; then
    install_optional_postcommit_action disable:dovecot 'systemctl disable --now dovecot' systemctl disable --now dovecot
  fi
  if [[ "$MAIL_SPAM_PREEXISTING" == "0" ]]; then
    install_optional_postcommit_action "disable:$MAIL_SPAM_SERVICE" "systemctl disable --now $MAIL_SPAM_SERVICE" systemctl disable --now "$MAIL_SPAM_SERVICE"
  fi
fi
if [[ "$INSTALL_FTP" == "1" && "$ACTIVATE_FTP" == "1" ]]; then
  install_optional_postcommit_action vsftpd 'systemctl enable --now vsftpd' systemctl enable --now vsftpd
elif [[ "$INSTALL_FTP" == "1" && "$FTP_PREEXISTING" == "0" ]]; then
  install_optional_postcommit_action disable:vsftpd 'systemctl disable --now vsftpd' systemctl disable --now vsftpd
fi
if [[ "$INSTALL_TLS" == "1" && "$WEB_SERVER" == "apache" ]]; then
  install_optional_postcommit_action certbot.timer 'systemctl enable --now certbot.timer' systemctl enable --now certbot.timer
fi
if [[ "$INSTALL_FAIL2BAN" == "1" ]]; then
  install_optional_postcommit_action fail2ban 'rerun the integration installer after resolving the error' bash "$APP_DIR/integrations/install-fail2ban.sh" --yes --jails "$FAIL2BAN_JAILS" --ignore-ip "$FAIL2BAN_IGNORE_IP"
fi
# Record the managed files as this installation left them, after every
# optional integration, then start the hourly drift check. Excluded: the
# manifest itself, which changes on every install, and the rclone
# configuration, which rclone rewrites when it refreshes OAuth tokens.
drift_targets=()
for managed_target in "${managed_targets[@]}"; do
  case $managed_target in
    /etc/stepanel/managed-files.manifest|/etc/stepanel/rclone.conf|"$DATA_DIR/credentials/rclone/rclone.conf") ;;
    *) drift_targets+=("$managed_target") ;;
  esac
done
install_optional_postcommit_action record:managed-files 'rerun the installer' \
  /usr/local/sbin/stepanel-driftctl record /etc/stepanel/managed-files.manifest "${drift_targets[@]}"
install_optional_postcommit_action stepanel-config-drift.timer 'systemctl enable --now stepanel-config-drift.timer' \
  systemctl enable --now stepanel-config-drift.timer
systemctl start stepanel-config-drift.service 2>/dev/null || echo 'Configuration drift check reported drift or failed; see: systemctl status stepanel-config-drift.service' >&2
if (( ${#POST_INSTALL_PENDING[@]} )); then
  printf 'post_install_status=pending actions='
  printf '%s ' "${POST_INSTALL_PENDING[@]}"
  printf '\n'
  install_journal_record post_install pending manual "actions=${POST_INSTALL_PENDING[*]}" || echo 'Could not persist optional-action status; preserve installer output and inspect the actions listed above.' >&2
else
  echo 'post_install_status=complete'
  install_journal_record post_install complete retained "optional integrations activated or not requested" || echo 'Could not persist optional-service completion; core installation remains committed.' >&2
fi
if (( ${#POST_COMMIT_CLEANUP_PENDING[@]} )); then
  printf 'post_install_cleanup_status=pending paths='
  printf '%s ' "${POST_COMMIT_CLEANUP_PENDING[@]}"
  printf '\n'
else
  echo 'post_install_cleanup_status=complete'
fi
install_journal_record verification complete partial "core readiness passed; inspect post_install_status for optional integrations" || echo 'Could not append installer verification record.' >&2
install_journal_record recovery contract manual "automatic rollback covers registered files, control-plane database and core service activation; see docs/INSTALLER_RECOVERY.md" || echo 'Could not append installer recovery-contract record.' >&2
echo "StePanel installed with $WEB_SERVER and $DB_ENGINE ($DB_VERSION). Verify services with: systemctl status $APACHE_SERVICE $DB_SERVICE"
if [[ "$INSTALL_PROFILE" == "staging-only" ]]; then
  echo 'STAGING ONLY: this host has no offsite backup readiness and must not host customer production data. Install a separate production host with verified offsite storage.'
fi
install_print_verification_report "$PANEL_HOSTNAME" "$WEB_SERVER" "$([[ -x /usr/local/sbin/stepanel-certbot ]] && echo 1 || echo 0)" "$DNS_MODE"
install_print_first_login_steps "$PANEL_HOSTNAME" "$WEB_SERVER" "$([[ -x /usr/local/sbin/stepanel-certbot ]] && echo 1 || echo 0)" "$APACHE_SERVICE" "$DB_SERVICE" "${STEPANEL_ALERT_EMAIL_TO:-}" "$DNS_MODE"
echo 'Optional integration status (independent of core panel readiness):'
case $WPCLI_STATUS in
  installed) echo "  INSTALLED: WP-CLI for WordPress site creation ($WPCLI)" ;;
  failed) echo "  FAILED: WP-CLI for WordPress site creation; retry with: sudo bash $ROOT_DIR/deploy/integrations/install-wp-cli.sh" ;;
  *) echo "  NOT SELECTED: WP-CLI for WordPress site creation (STEPANEL_INSTALL_WPCLI=0)" ;;
esac
for integration in NODE SECURITY DB_ADMIN MODSEC MAIL FTP; do
  case $integration in
    NODE) selected=$INSTALL_NODE; label='Node.js runtime' ;;
    SECURITY) selected=$INSTALL_SECURITY; label='malware scanning' ;;
    DB_ADMIN) selected=$INSTALL_DB_ADMIN; label='database administration UI' ;;
    MODSEC) selected=$INSTALL_MODSEC; label='ModSecurity' ;;
    MAIL) selected=$INSTALL_MAIL; label='mail stack' ;;
    FTP) selected=$INSTALL_FTP; label='FTP service' ;;
  esac
  if [[ $selected == 1 ]]; then
    printf '  SELECTED: %s (review its service/configuration status before enabling customer use)\n' "$label"
  else
    printf '  NOT SELECTED: %s\n' "$label"
  fi
done
if [[ "$INSTALL_MAIL" == "1" ]]; then echo "Mail stack installed. Mailbox data is staged under $DATA_DIR/mail; services are active only when STEPANEL_ACTIVATE_MAIL=1."; fi
if [[ "$INSTALL_FTP" == "1" ]]; then echo "vsftpd installed with local-user chroot and passive ports $FTP_PASSIVE_MIN-$FTP_PASSIVE_MAX; it is active only when STEPANEL_ACTIVATE_FTP=1 with FTPS certificates."; fi
