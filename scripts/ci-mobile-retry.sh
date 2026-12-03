#!/usr/bin/env bash
# Run pod install or Gradle up to three times on download or resolution
# failures (#2455). Keep each attempt's full output in the CI log.
set -euo pipefail

if [ "$#" -eq 0 ]; then
    echo "usage: $0 COMMAND [ARG...]" >&2
    exit 2
fi

log=$(mktemp "${TMPDIR:-/tmp}/ci-mobile-retry.XXXXXX")
trap 'rm -f "$log"' EXIT

network_error='Failed to download|curl: \([0-9]+\)|Could not resolve|was not found in any of the following sources'
network_error+='|(HTTP(/[0-9.]+)?[[:space:]]+((error|response code|status( code)?)[[:space:]:]+)?|Received status code )5[0-9]{2}([^[:alnum:]_]|$)'
# A hard failure takes precedence over an earlier download warning. The
# "Invalid ...podspec" wrapper alone can also enclose an RN download failure.
hard_error='CocoaPods could not find compatible versions|Unable to find a specification|syntax error[[:space:],:]|undefined method|uninitialized constant'
hard_error+='|Compilation (failed|error)|:[0-9]+(:[0-9]+)?:[[:space:]]*error:'
backoff=(5 15)

for attempt in 1 2 3; do
    if "$@" 2>&1 | tee "$log"; then
        exit 0
    else
        status=("${PIPESTATUS[@]}")
    fi
    if [ "${status[1]}" -ne 0 ]; then
        exit "${status[1]}"
    fi
    if [ "$attempt" -eq 3 ] || grep -qiE "$hard_error" "$log" ||
        ! grep -qiE "$network_error" "$log"; then
        exit "${status[0]}"
    fi
    delay=${backoff[attempt - 1]}
    echo "ci-mobile-retry: download or resolution error on attempt $attempt, retrying in $delay s" >&2
    sleep "$delay"
done
