#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

sed -n \
  -e '/^host_namespace_path() {/,/^}/p' \
  -e '/^caddy_process_start_time() {/,/^}/p' \
  -e '/^attach_caddy_view() {/,/^}/p' \
  -e '/^verify_caddy_view_visible() {/,/^}/p' \
  -e '/^detach_caddy_view() {/,/^}/p' \
  "$root/deploy/integrations/stepanel-caddy-vhostctl" >"$work/function.sh"
[[ -s $work/function.sh ]] || {
  echo 'could not extract Caddy view namespace verification' >&2
  exit 1
}
# shellcheck disable=SC1091
. "$work/function.sh"

view="$work/view"
source="$work/source"
mkdir -m 0755 "$view"
mkdir -m 0755 "$source"
service=caddy
ns_service_options=rw,relatime
remount_count=0
inspect_fails=0
remount_fails=0
remount_ignored=0
identity_mismatch=0
host_mismatch=0
attach_calls=0
view_unavailable=0
namespace_mount_present=0
attach_fails=0
change_start_time_after_attach=0
observed_start_time=100

systemctl() {
  [[ $1 == show && $2 == "$service" && $3 == -p &&
     $4 == MainPID && $5 == --value ]] || return 97
  printf '%s\n' "$$"
}

stat() {
  local path=${*: -1}
  [[ $1 == -Lc && $2 == '%d:%i' && $3 == -- ]] || return 97
  if [[ $path == "/proc/1/root$view" || $path == "/proc/1/root$source" ]]; then
    if [[ $path == "/proc/1/root$view" ]] && (( host_mismatch )); then
      printf '10:21\n'
    else
      printf '10:20\n'
    fi
  elif [[ $path == "$source" ]]; then
    # The broker-local source can also be behind a different mount view.
    printf '10:23\n'
  elif [[ $path == "$view" ]]; then
    # The broker's private namespace keeps seeing the underlying directory.
    printf '10:22\n'
  elif [[ $path == "/proc/$$/root$view" ]]; then
    (( view_unavailable == 0 )) || return 1
    if (( identity_mismatch )); then printf '10:21\n'; else printf '10:20\n'; fi
  else
    return 97
  fi
}

attach_caddy_view() {
  [[ $1 == "$$" && $2 == "$observed_start_time" && $3 == "$source" && $4 == "$view" ]] || return 97
  attach_calls=$((attach_calls + 1))
  (( attach_fails == 0 )) || return 1
  identity_mismatch=0
  namespace_mount_present=1
  (( change_start_time_after_attach == 0 )) || observed_start_time=101
}

observed_start_time=$(caddy_process_start_time "$$")
[[ $observed_start_time =~ ^[1-9][0-9]*$ ]] || {
  echo 'Caddy process start time could not be parsed' >&2
  exit 1
}
caddy_process_start_time() {
  [[ $1 == "$$" ]] || return 1
  printf '%s\n' "$observed_start_time"
}

nsenter() {
  [[ $1 == --target && $2 == "$$" && $3 == --mount ]] || return 97
  if [[ $4 == -- ]]; then
    shift 4
  else
    return 97
  fi
  case ${1:-} in
    true) return 0 ;;
    findmnt)
      (( inspect_fails == 0 )) || return 1
      [[ $2 == --mountpoint && $3 == "$view" && $4 == -no ]] || return 97
      if [[ $5 == TARGET && -z ${6:-} ]]; then
        if (( namespace_mount_present )); then printf '%s\n' "$view"; else return 1; fi
      elif [[ $5 == OPTIONS && -z ${6:-} ]]; then
        printf '%s\n' "$ns_service_options"
      else
        return 97
      fi
      ;;
    mount)
      if [[ $2 == -o && $3 == remount,bind,nosymfollow && $4 == "$view" ]]; then
        remount_count=$((remount_count + 1))
        (( remount_fails == 0 )) || return 1
        if (( remount_ignored == 0 )); then ns_service_options+=,nosymfollow; fi
      else
        return 97
      fi
      ;;
    umount)
      [[ $2 == -- && $3 == "$view" ]] || return 97
      namespace_mount_present=0
      ;;
    *) return 97 ;;
  esac
}

pass() { printf 'ok: %s\n' "$1"; }
fail() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }

ns_service_options=rw,relatime,nosymfollow
remount_count=0
verify_caddy_view_visible "$view" "$source" || fail 'an already protected service mount was rejected'
[[ $remount_count == 0 ]] || fail 'an already protected mount was needlessly remounted'
pass 'an existing Caddy namespace symlink policy is accepted without mutation'

host_mismatch=1
attach_calls=0
if verify_caddy_view_visible "$view" "$source" >"$work/output" 2>&1; then
  fail 'a host mount that differs from the authoritative source was accepted'
fi
output=$(cat "$work/output")
[[ $output == *'host Caddy view'* && $attach_calls == 0 ]] ||
  fail 'a mismatched host mount was not rejected before namespace attachment'
host_mismatch=0
pass 'a mismatched authoritative host mount fails closed before namespace attachment'

ns_service_options=rw,relatime
remount_count=0
verify_caddy_view_visible "$view" "$source" || fail 'a remountable Caddy namespace mount was rejected'
[[ $remount_count == 1 ]] || fail 'missing Caddy namespace policy was not applied exactly once'
pass 'missing Caddy namespace policy is applied and rechecked'

ns_service_options=rw,relatime
remount_count=0
remount_fails=1
if output=$(verify_caddy_view_visible "$view" "$source" 2>&1); then
  fail 'failed Caddy namespace remount was accepted'
fi
[[ $output == *'could not apply nosymfollow'* ]] ||
  fail 'remount failure lacked an actionable diagnostic'
pass 'failed Caddy namespace remount refuses route publication'
remount_fails=0

ns_service_options=rw,relatime
remount_count=0
remount_ignored=1
if output=$(verify_caddy_view_visible "$view" "$source" 2>&1); then
  fail 'a remount that did not enforce nosymfollow was accepted'
fi
[[ $output == *'does not enforce nosymfollow'* ]] ||
  fail 'post-remount policy failure lacked an actionable diagnostic'
pass 'Caddy refuses publication when the namespace policy does not take effect'
remount_ignored=0

inspect_fails=1
if output=$(verify_caddy_view_visible "$view" "$source" 2>&1); then
  fail 'Caddy namespace inspection failure was accepted'
fi
[[ $output == *'could not inspect Caddy'"'"'s mount options'* ]] ||
  fail 'namespace inspection failure lacked an actionable diagnostic'
pass 'Caddy namespace inspection errors fail closed'
inspect_fails=0

identity_mismatch=1
namespace_mount_present=0
verify_caddy_view_visible "$view" "$source" || fail 'an unmounted service view was not synchronized'
[[ $identity_mismatch == 0 && $namespace_mount_present == 1 ]] || fail 'the verified source was not attached in Caddy namespace'
pass 'a missing propagated mount is attached and verified in Caddy namespace'

identity_mismatch=1
namespace_mount_present=0
attach_fails=1
if output=$(verify_caddy_view_visible "$view" "$source" 2>&1); then
  fail 'a failed service namespace bind was accepted'
fi
[[ $output == *'could not attach authoritative Caddy view'* ]] || fail 'bind failure lacked an actionable diagnostic'
pass 'failed Caddy namespace synchronization refuses publication'
attach_fails=0

identity_mismatch=1
namespace_mount_present=0
verify_caddy_view_visible "$view" "$source" || fail 'verified source was not attached after namespace inspection'
[[ $identity_mismatch == 0 && $namespace_mount_present == 1 ]] || fail 'attached view identity did not match the verified source'
pass 'the root mount API attaches the verified source into Caddy namespace'

identity_mismatch=1
namespace_mount_present=0
change_start_time_after_attach=1
if output=$(verify_caddy_view_visible "$view" "$source" 2>&1); then
  fail 'Caddy process identity change during view attachment was accepted'
fi
[[ $output == *'process identity changed'* ]] || fail 'Caddy process identity change lacked a retry diagnostic'
pass 'a Caddy restart or PID reuse during view attachment blocks route publication'
change_start_time_after_attach=0
observed_start_time=100

identity_mismatch=1
namespace_mount_present=1
if output=$(verify_caddy_view_visible "$view" "$source" 2>&1); then
  fail 'an unexpected existing service mount was replaced'
fi
[[ $output == *'unexpected mount'* ]] || fail 'unexpected namespace mount was not reported'
pass 'unexpected service namespace mounts fail closed'
identity_mismatch=0
namespace_mount_present=1
detach_caddy_view "$view" "$source" || fail 'verified Caddy namespace view could not be detached'
[[ $namespace_mount_present == 0 ]] || fail 'Caddy namespace view remained mounted after detach'
pass 'verified Caddy namespace views are detached before site cleanup'
namespace_mount_present=0

view_unavailable=1
if output=$(verify_caddy_view_visible "$view" "$source" 2>&1); then
  fail 'an unavailable service-visible view was accepted'
fi
[[ $output == *'cannot access the isolated site view'* ]] || fail 'missing view diagnostic was not actionable'
pass 'an unavailable Caddy view blocks route publication'
