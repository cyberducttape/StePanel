#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

awk '/^verify_caddy_view_visible\(\) \{/,/^\}/' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >"$work/function.sh"
[[ -s $work/function.sh ]] || {
  echo 'could not extract Caddy view namespace verification' >&2
  exit 1
}
# shellcheck disable=SC1091
. "$work/function.sh"

view="$work/view"
mkdir -m 0755 "$view"
service=caddy
ns_service_options=rw,relatime
remount_count=0
inspect_fails=0
remount_fails=0
remount_ignored=0
identity_mismatch=0
view_unavailable=0

systemctl() {
  [[ $1 == show && $2 == "$service" && $3 == -p &&
     $4 == MainPID && $5 == --value ]] || return 97
  printf '%s\n' "$$"
}

stat() {
  local path=${*: -1}
  [[ $1 == -Lc && $2 == '%d:%i' && $3 == -- ]] || return 97
  if [[ $path == "$view" ]]; then
    printf '10:20\n'
  elif [[ $path == "/proc/$$/root$view" ]]; then
    (( view_unavailable == 0 )) || return 1
    if (( identity_mismatch )); then printf '10:21\n'; else printf '10:20\n'; fi
  else
    return 97
  fi
}

nsenter() {
  [[ $1 == --target && $2 == "$$" && $3 == --mount && $4 == -- ]] || return 97
  shift 4
  case ${1:-} in
    findmnt)
      (( inspect_fails == 0 )) || return 1
      [[ $2 == --mountpoint && $3 == "$view" && $4 == -no && $5 == OPTIONS ]] || return 97
      printf '%s\n' "$ns_service_options"
      ;;
    mount)
      [[ $2 == -o && $3 == remount,bind,nosymfollow && $4 == "$view" ]] || return 97
      remount_count=$((remount_count + 1))
      (( remount_fails == 0 )) || return 1
      if (( remount_ignored == 0 )); then ns_service_options+=,nosymfollow; fi
      ;;
    *) return 97 ;;
  esac
}

pass() { printf 'ok: %s\n' "$1"; }
fail() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }

ns_service_options=rw,relatime,nosymfollow
remount_count=0
verify_caddy_view_visible "$view" || fail 'an already protected service mount was rejected'
[[ $remount_count == 0 ]] || fail 'an already protected mount was needlessly remounted'
pass 'an existing Caddy namespace symlink policy is accepted without mutation'

ns_service_options=rw,relatime
remount_count=0
verify_caddy_view_visible "$view" || fail 'a remountable Caddy namespace mount was rejected'
[[ $remount_count == 1 ]] || fail 'missing Caddy namespace policy was not applied exactly once'
pass 'missing Caddy namespace policy is applied and rechecked'

ns_service_options=rw,relatime
remount_count=0
remount_fails=1
if output=$(verify_caddy_view_visible "$view" 2>&1); then
  fail 'failed Caddy namespace remount was accepted'
fi
[[ $output == *'could not apply nosymfollow'* ]] ||
  fail 'remount failure lacked an actionable diagnostic'
pass 'failed Caddy namespace remount refuses route publication'
remount_fails=0

ns_service_options=rw,relatime
remount_count=0
remount_ignored=1
if output=$(verify_caddy_view_visible "$view" 2>&1); then
  fail 'a remount that did not enforce nosymfollow was accepted'
fi
[[ $output == *'does not enforce nosymfollow'* ]] ||
  fail 'post-remount policy failure lacked an actionable diagnostic'
pass 'Caddy refuses publication when the namespace policy does not take effect'
remount_ignored=0

inspect_fails=1
if output=$(verify_caddy_view_visible "$view" 2>&1); then
  fail 'Caddy namespace inspection failure was accepted'
fi
[[ $output == *'could not inspect Caddy'"'"'s mount options'* ]] ||
  fail 'namespace inspection failure lacked an actionable diagnostic'
pass 'Caddy namespace inspection errors fail closed'
inspect_fails=0

identity_mismatch=1
if output=$(verify_caddy_view_visible "$view" 2>&1); then
  fail 'a different service-visible object was accepted'
fi
[[ $output == *'sees a different object'* ]] || fail 'view identity mismatch was not reported'
pass 'a different object in the service namespace blocks route publication'
identity_mismatch=0

view_unavailable=1
if output=$(verify_caddy_view_visible "$view" 2>&1); then
  fail 'an unavailable service-visible view was accepted'
fi
[[ $output == *'cannot access the isolated site view'* ]] || fail 'missing view diagnostic was not actionable'
pass 'an unavailable Caddy view blocks route publication'
