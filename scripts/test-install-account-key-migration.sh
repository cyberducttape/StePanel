#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-env-file.sh
. "$root/deploy/lib/install-env-file.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "installer account-key migration: $*" >&2; exit 1; }
test_uid=$(id -u)
key='upgrade-account-key-012345678901234567890123456789'

legacy="$work/legacy.env"
printf 'STEPANEL_WEBSERVER="apache"\nSTEPANEL_SESSION_SECRET="old-session-secret-012345678901234567890123"\n' > "$legacy"
chmod 0600 "$legacy"
install_env_ensure_account_key "$legacy" "$key" "$test_uid"
grep -Fxq "STEPANEL_ACCOUNT_KEY=\"$key\"" "$legacy" || fail 'legacy configuration did not gain the account key'
[[ $(stat -c '%a' "$legacy") == 600 ]] || fail 'migration changed environment file permissions'

# Existing v0.7+ keys remain unchanged, and ambiguous duplicate keys fail
# without modifying the configuration.
install_env_ensure_account_key "$legacy" "$key" "$test_uid"
[[ $(grep -c '^STEPANEL_ACCOUNT_KEY=' "$legacy") == 1 ]] || fail 'recovery duplicated the account key'
duplicate="$work/duplicate.env"
printf 'STEPANEL_ACCOUNT_KEY="%s"\nSTEPANEL_ACCOUNT_KEY="%s"\n' "$key" "$key" > "$duplicate"
chmod 0600 "$duplicate"
before=$(sha256sum "$duplicate")
if install_env_ensure_account_key "$duplicate" "$key" "$test_uid" 2>/dev/null; then
  fail 'duplicate account key settings were accepted'
fi
[[ $(sha256sum "$duplicate") == "$before" ]] || fail 'duplicate-key refusal modified the environment file'

# Failures before replacement must preserve the original file.
failbin="$work/failbin"
mkdir -p "$failbin"
for command in mktemp cp sync mv; do
  cat > "$failbin/$command" <<'EOF'
#!/usr/bin/env bash
[[ ${FAIL_COMMAND:-} != "${0##*/}" ]] || exit 97
exec "/usr/bin/${0##*/}" "$@"
EOF
  chmod 0700 "$failbin/$command"
done
for command in mktemp cp sync mv; do
  candidate="$work/fail-$command.env"
  printf 'STEPANEL_WEBSERVER="apache"\n' > "$candidate"
  chmod 0600 "$candidate"
  before=$(sha256sum "$candidate")
  if PATH="$failbin:$PATH" FAIL_COMMAND="$command" \
      bash -c '. "$1"; install_env_ensure_account_key "$2" "$3" "$4"' _ \
      "$root/deploy/lib/install-env-file.sh" "$candidate" "$key" "$test_uid"; then
    fail "injected $command failure was ignored"
  fi
  [[ $(sha256sum "$candidate") == "$before" ]] || fail "$command failure changed the environment file"
  if compgen -G "$candidate.upgrade-key.*" >/dev/null; then fail "$command failure left a staged file"; fi
done

transaction_line=$(grep -n 'install_journal_record configuration transaction_ready' "$root/install.sh" | head -n1 | cut -d: -f1)
migration_line=$(grep -n 'install_env_ensure_account_key "\$ENV_FILE"' "$root/install.sh" | head -n1 | cut -d: -f1)
binary_line=$(grep -n 'install -m 0755 "\$ROOT_DIR/stepanel" "\$APP_DIR/stepanel"' "$root/install.sh" | head -n1 | cut -d: -f1)
[[ -n $transaction_line && -n $migration_line && -n $binary_line &&
   $transaction_line -lt $migration_line && $migration_line -lt $binary_line ]] ||
  fail 'key persistence is not inside the transaction and before candidate binary replacement'

echo 'legacy account-key migration is atomic, idempotent, transaction-snapshotted, and precedes candidate binary replacement'
