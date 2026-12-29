#!/usr/bin/env bash
# Contract for the unit ownership checks in stepanel-appctl. Site names may
# contain '-', so unit names do not identify their site: the helper must
# decide by each unit's Description line, never by the name pattern.
set -Eeuo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "appctl unit ownership contract: $*" >&2; exit 1; }
helper=deploy/integrations/stepanel-appctl

awk '/^unit_owned\(\) \{/,/^\}/; /^claim_unit\(\) \{/,/^\}/; /^owned_site_units\(\) \{/,/^\}/' "$helper" > "$work/ownership.sh"
grep -q '^owned_site_units()' "$work/ownership.sh" || fail 'owned_site_units was not found in stepanel-appctl'
# shellcheck source=/dev/null
. "$work/ownership.sh"

awk '/^python_venv_matches_version\(\)/,/^\}/' "$helper" > "$work/python-venv.sh"
grep -q '^python_venv_matches_version()' "$work/python-venv.sh" || fail 'Python virtualenv version check was not found'
as_site_user() { "$@"; }
# shellcheck source=/dev/null
. "$work/python-venv.sh"
venv=$work/python-venv
mkdir -p "$venv/bin"
touch "$venv/bin/gunicorn"
chmod +x "$venv/bin/gunicorn"
printf 'home = /usr/bin\nversion = 3.12.11\n' > "$venv/pyvenv.cfg"
python_venv_matches_version "$venv" 3.12 || fail 'a Python 3.12 virtualenv was not reusable for Python 3.12'
! python_venv_matches_version "$venv" 3.13 || fail 'a Python 3.12 virtualenv was reused for Python 3.13'
printf 'home = /usr/bin\nversion = 3.13.2\n' > "$venv/pyvenv.cfg"
python_venv_matches_version "$venv" 3.13 || fail 'a Python 3.13 virtualenv was not reusable for Python 3.13'
mv "$venv/pyvenv.cfg" "$work/python-venv.cfg"
ln -s "$work/python-venv.cfg" "$venv/pyvenv.cfg"
! python_venv_matches_version "$venv" 3.13 || fail 'a symlinked Python virtualenv config was accepted'
grep -qF 'if ! python_venv_matches_version "$venv" "$version"; then' "$helper" || fail 'Python deploy does not rebuild a mismatched virtualenv'
grep -q 'python_venv_matches_version "$venv_stage" "$version"' "$helper" || fail 'Python deploy does not verify the staged virtualenv version'

dir=$work/system
mkdir -p "$dir"
unit() { printf '[Unit]\nDescription=%s\n[Service]\nExecStart=/bin/true\n' "$2" > "$dir/$1"; }
unit stepanel-app-shop.service 'StePanel Node app shop'
unit stepanel-app-shop-python.service 'StePanel Node app shop-python'
unit stepanel-worker-shop-queue.service 'StePanel worker shop/queue'
unit stepanel-worker-shop-blog-x.service 'StePanel worker shop-blog/x'
unit stepanel-task-shop-nightly.timer 'StePanel scheduled task timer shop/nightly'
unit stepanel-task-shop-blog-cron.timer 'StePanel scheduled task timer shop-blog/cron'
unit stepanel-app-foo-python.service 'StePanel Python app foo'
ln -s "$dir/stepanel-worker-shop-queue.service" "$dir/stepanel-worker-shop-link.service"

got=$(owned_site_units "$dir" shop | sort | tr '\n' ' ')
want='stepanel-app-shop.service stepanel-task-shop-nightly.timer stepanel-worker-shop-queue.service '
[[ $got == "$want" ]] || fail "units of shop = '$got', want '$want'"
got=$(owned_site_units "$dir" shop-blog | sort | tr '\n' ' ')
want='stepanel-task-shop-blog-cron.timer stepanel-worker-shop-blog-x.service '
[[ $got == "$want" ]] || fail "units of shop-blog = '$got', want '$want'"
got=$(owned_site_units "$dir" shop-python | tr '\n' ' ')
[[ $got == 'stepanel-app-shop-python.service ' ]] || fail "units of shop-python = '$got'"
got=$(owned_site_units "$dir" foo | tr '\n' ' ')
[[ $got == 'stepanel-app-foo-python.service ' ]] || fail "units of foo = '$got'"
[[ -z $(owned_site_units "$dir" nosuchsite) ]] || fail 'a site with no units owns some'

claim_unit "$dir/stepanel-app-shop.service" 'StePanel Node app shop' || fail 'shop may not rewrite its own Node unit'
claim_unit "$dir/stepanel-app-new.service" 'StePanel Node app new' || fail 'a new unit was refused'
! claim_unit "$dir/stepanel-app-shop-python.service" 'StePanel Python app shop' 2>/dev/null || fail "shop's Python deploy may overwrite shop-python's Node unit"
! claim_unit "$dir/stepanel-worker-shop-blog-x.service" 'StePanel worker shop/blog-x' 2>/dev/null || fail "shop's worker blog-x may overwrite shop-blog's worker x"
! claim_unit "$dir/stepanel-worker-shop-link.service" 'StePanel worker shop/link' 2>/dev/null || fail 'a symlinked unit was accepted'
! unit_owned "$dir/stepanel-app-shop.service" 'StePanel Node app sho' || fail 'a Description prefix was accepted'

# Every path that stops, disables, removes or restarts several units must
# select them by ownership, not by a name glob.
! grep -nE 'list-unit-files .*stepanel-(worker|task)-\$site' "$helper" || fail 'a unit glob selects units by name'
! grep -nE 'rm -f "/etc/systemd/system/stepanel-app-\$\{site\}' "$helper" || fail 'app units are removed by name'
# Slice names: '-' separates levels of the slice tree, so names are escaped
# and a site in an account is named below the account's slice.
awk '/^slice_component\(\)/; /^account_slice_for\(\)/; /^site_slice_for\(\) \{/,/^\}/' "$helper" > "$work/slices.sh"
# shellcheck source=/dev/null
. "$work/slices.sh"
[[ $(site_slice_for shop) == 'stepanel-site-shop.slice' ]] || fail 'a plain site slice name changed'
[[ $(site_slice_for shop-blog) == 'stepanel-site-shop\x2dblog.slice' ]] || fail "site shop-blog's slice nests in shop's: $(site_slice_for shop-blog)"
[[ $(site_slice_for shop alice) == 'stepanel-account-alice-site-shop.slice' ]] || fail "a site in an account is not under the account slice: $(site_slice_for shop alice)"
[[ $(site_slice_for a-b smoke-acct) == 'stepanel-account-smoke\x2dacct-site-a\x2db.slice' ]] || fail "escaped account site slice: $(site_slice_for a-b smoke-acct)"
[[ $(account_slice_for smoke-acct) == 'stepanel-account-smoke\x2dacct.slice' ]] || fail "account slice: $(account_slice_for smoke-acct)"
if command -v systemd-escape >/dev/null; then
  [[ $(slice_component shop-blog) == "$(systemd-escape -- shop-blog)" ]] || fail 'slice components are not escaped as systemd-escape does'
fi
! grep -nE 'Slice=stepanel-(site|account)-\$' "$helper" || fail 'a unit names its slice without the escaped helpers'
! grep -nE '^ *\$parent_slice' "$helper" || fail 'a slice unit still sets Slice=, which systemd ignores'
# stepanel-sitectl names the slice of a site's dedicated PHP-FPM master; it
# must be the slice stepanel-appctl gives the site's other units.
sitectl=deploy/integrations/stepanel-sitectl
awk '/^slice_component\(\)/' "$sitectl" > "$work/sitectl-slices.sh"
grep -q '^slice_component()' "$work/sitectl-slices.sh" || fail 'slice_component was not found in stepanel-sitectl'
for name in shop shop-blog a_b-c; do
  [[ $(bash -c ". '$work/sitectl-slices.sh'; slice_component '$name'") == "$(slice_component "$name")" ]] || fail "the two helpers escape $name differently"
done
grep -qF "printf 'stepanel-account-%s-site-%s.slice'" "$sitectl" || fail 'stepanel-sitectl does not name account site slices like stepanel-appctl'
grep -qF "printf 'stepanel-site-%s.slice'" "$sitectl" || fail 'stepanel-sitectl does not name site slices like stepanel-appctl'
# PHP profiles live outside every site tree; an old copy in the site's own
# .php directory is read only while it is a root-owned, unlinked file.
grep -qx 'php_profile_root=/etc/stepanel/php-state/$site' "$sitectl" || fail 'PHP profiles are not kept in the root-only profile directory'
grep -qF "\$(stat -c '%u %h' -- \"\$name\") == '0 1'" "$sitectl" || fail 'stepanel-sitectl reads old PHP state files without checking they are root-owned'
# Minimal RHEL-family images have no diffutils, so the helpers compare files
# with same_content (coreutils) rather than cmp.
! grep -nE '(^|[^_[:alnum:]])cmp ' deploy/integrations/stepanel-* || fail 'a helper uses cmp, which minimal RHEL images lack'
# Application ports are routed to their own unit, and each start or stop of
# an application unit refreshes the routes (its cgroup changes on restart).
grep -Eq '^if \[\[ \$action == ports-sync( \|\| \$action == ports-check)? \]\]; then' "$helper" || fail 'stepanel-appctl has no ports-sync action'
grep -qF 'socket cgroupv2 level' "$helper" || fail 'ports-sync does not match the listening socket cgroup'
grep -qF 'systemctl is-active --quiet stepanel-app-ports.service' "$helper" || fail 'ports-check does not verify the routing service'
grep -qF 'nft list chain inet stepanel_app_ports input' "$helper" || fail 'ports-check does not verify the loaded nftables chain'
grep -qF 'iifname \"lo\" tcp dport $port reject with tcp reset' "$helper" || fail 'ports-check does not require the protected loopback-port rule'
grep -qF 'iifname \"lo\" $rule' "$helper" || fail 'ports-check does not require loopback owner routes'
grep -qF "ports-check || { echo 'application owner-port readiness check failed on a native host'" deploy/lab/app-lifecycle-smoke.sh || fail 'native installed-host smoke does not exercise ports-check'
for description in 'StePanel Node app $site' 'StePanel Python app $site'; do
  unit=$(awk -v d="Description=$description" 'index($0, d) == 1 { p = 1 } p && /^EOF/ { exit } p' "$helper")
  grep -qF 'ExecStartPost=+/usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin /usr/local/sbin/stepanel-appctl ports-sync $site' <<< "$unit" || fail "$description does not refresh port routes when it starts"
  grep -qF 'ExecStopPost=+/usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin /usr/local/sbin/stepanel-appctl ports-sync $site' <<< "$unit" || fail "$description does not refresh port routes when it stops"
done
# A site's environment never reaches a unit: units with root-run ("+") hooks
# must not load EnvironmentFile=, and the tenant command starts through
# stepanel-env-exec, which loads the variables as the site user.
for description in 'StePanel Node app $site' 'StePanel worker $site/$name' 'StePanel Python app $site' 'StePanel scheduled task $site/$name'; do
  unit=$(awk -v d="Description=$description" 'index($0, d) == 1 { p = 1 } p && /^EOF/ { exit } p' "$helper")
  ! grep -q '^EnvironmentFile=' <<< "$unit" || fail "$description loads the site environment with EnvironmentFile="
  grep -q '^ExecStart=\$env_exec \$site_env_file ' <<< "$unit" || fail "$description does not start through stepanel-env-exec"
done
grep -qF 'LD_.*|GLIBC_TUNABLES|GCONV_PATH' "$helper" || fail 'env-apply does not refuse loader variables'
grep -qF 'deploy/integrations/stepanel-env-exec" /usr/local/sbin/stepanel-env-exec' install.sh || fail 'the installer does not install stepanel-env-exec'
# Routes cover every port an application manifest names, are rebuilt at boot,
# and a missing nftables on a real host is an error.
grep -qF '"$app_root"/*.json.bak' "$helper" || fail 'ports-sync does not protect ports named by rollback manifests'
grep -qF "echo 'nftables is required to route application ports by owner' >&2; exit 1;" "$helper" || fail 'ports-sync treats a missing nftables as success'
grep -qx 'ExecStart=/usr/local/sbin/stepanel-appctl ports-sync boot' deploy/stepanel-app-ports.service || fail 'no boot-time port routing service'
grep -qF 'systemctl enable --now stepanel-app-ports.service' install.sh || fail 'the installer does not enable the boot-time port routing service'
# Python start/stop persist across reboots like Node, and restarts that move a
# service into a new slice or environment are checked, not discarded.
python_actions=$(awk '/^  python-start\|python-stop\|python-restart\)/,/;;$/' "$helper")
grep -q 'disable_units "$python_unit"' <<< "$python_actions" || fail 'python-stop does not disable the unit'
grep -q 'enable_units "$python_unit"' <<< "$python_actions" || fail 'python-start does not enable the unit'
grep -q 'reset_failed_python_unit "$python_unit" 1' <<< "$python_actions" || fail 'python-start does not clear a retained systemd start limit'
! grep -nE 'try-restart .*\|\| true' "$helper" || fail 'a restart failure is discarded'
# The installed-host concurrency smoke must supply the account identity
# required by python-restart's tenant ownership check. Otherwise its overlap
# assertion only covers the expected access-denied path.
grep -Fq '"$appctl" python-restart "$site" "$site_user"' deploy/lab/app-lifecycle-smoke.sh || \
  fail 'Python deployment/restart overlap omits the site account identity'
echo 'appctl unit ownership contract passed'


