#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=deploy/lab/task-apply-retry.sh
. "$root/deploy/lab/task-apply-retry.sh"

tmp=$(mktemp -d)
trap 'rm -rf -- "${tmp:?}"' EXIT
fake="$tmp/appctl"
calls="$tmp/calls"
cat > "$fake" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
count=0
[[ ! -f $STEPANEL_TEST_CALLS ]] || read -r count < "$STEPANEL_TEST_CALLS"
count=$((count + 1))
printf '%s\n' "$count" > "$STEPANEL_TEST_CALLS"
case ${STEPANEL_TEST_MODE:-transient}:$count in
  transient:1|persistent:*)
    echo 'Reload daemon failed: Message recipient disconnected from message bus without replying' >&2
    exit 1
    ;;
  ordinary:1)
    echo 'unit publication failed for a permanent reason' >&2
    exit 73
    ;;
esac
echo applied
MOCK
chmod 0700 "$fake"

export STEPANEL_TEST_CALLS=$calls
if ! output=$(stepanel_retry_task_apply "$fake" task-apply demo nightly 2>&1); then
  printf '%s\n' "$output" >&2
  echo 'transient systemd disconnect did not recover on retry' >&2
  exit 1
fi
[[ $(<"$calls") == 2 && $output == *'retrying scheduled-task publication after transient systemd D-Bus disconnect (1/3)'* && $output == *applied* ]] || {
  echo "transient retry result was incorrect: calls=$(<"$calls") output=$output" >&2
  exit 1
}

printf '0\n' > "$calls"
export STEPANEL_TEST_MODE=ordinary
if output=$(stepanel_retry_task_apply "$fake" task-apply demo nightly 2>&1); then
  echo 'ordinary task failure was incorrectly retried as a D-Bus disconnect' >&2
  exit 1
fi
[[ $(<"$calls") == 1 && $output == *'unit publication failed for a permanent reason'* ]] || {
  echo "ordinary failure handling was incorrect: calls=$(<"$calls") output=$output" >&2
  exit 1
}

printf '0\n' > "$calls"
export STEPANEL_TEST_MODE=persistent
if output=$(stepanel_retry_task_apply "$fake" task-apply demo nightly 2>&1); then
  echo 'persistent D-Bus failure was incorrectly reported as success' >&2
  exit 1
fi
[[ $(<"$calls") == 3 && $output == *'(1/3)'* && $output == *'(2/3)'* ]] || {
  echo "retry exhaustion was incorrect: calls=$(<"$calls") output=$output" >&2
  exit 1
}

echo 'scheduled-task retry is limited to the confirmed transient systemd D-Bus disconnect'
