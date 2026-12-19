#!/usr/bin/env bash

# stepanel_apt_update -- [COMMAND PREFIX...]
# Refresh every configured APT index. Partial repository failures are fatal;
# retry a bounded number of times because mirrors and newly booted hosts can
# be temporarily unavailable.
stepanel_apt_update() {
  local attempt
  local -a runner=()
  while (($#)) && [[ $1 != -- ]]; do
    runner+=("$1")
    shift
  done
  (($#)) && shift

  for attempt in 1 2 3 4; do
    if "${runner[@]}" env DEBIAN_FRONTEND=noninteractive apt-get \
      -o APT::Update::Error-Mode=any -o Acquire::Retries=3 -q update </dev/null; then
      return 0
    fi
    (( attempt < 4 )) || break
    echo "APT repository metadata was incomplete; retrying update (attempt $((attempt + 1)) of 4)" >&2
    sleep $((attempt * 5))
  done
  echo 'APT could not refresh every configured repository index after four attempts. Check repository URLs, proxy settings and system time, then rerun the installer.' >&2
  return 1
}
