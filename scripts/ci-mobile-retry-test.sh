#!/usr/bin/env bash
# Exercise the mobile retry policy with canned command output and a stub sleep.
set -euo pipefail

script=$(cd "$(dirname "$0")" && pwd)/ci-mobile-retry.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"

cat >"$tmp/bin/build" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[ "$#" -eq 1 ] && [ "$1" = 'argument with spaces' ] || exit 99
attempt=$(($(wc -l <"$STUB/attempts") + 1))
echo "$attempt" >>"$STUB/attempts"
plan="$STUB/$attempt"
tail -n +2 "$plan" >&2
exit "$(head -n 1 "$plan")"
EOF
cat >"$tmp/bin/sleep" <<'EOF'
#!/usr/bin/env bash
echo "$1" >>"$STUB/delays"
EOF
chmod +x "$tmp/bin/build" "$tmp/bin/sleep"

run_case() {
    local name=$1 want_status=$2 want_delays=$3
    shift 3
    local dir=$tmp/$name attempt=1 status=0 output expected n
    mkdir "$dir"
    : >"$dir/attempts"
    : >"$dir/delays"
    while [ "$#" -gt 0 ]; do
        printf '%s\n' "$1" "$2" >"$dir/$attempt"
        attempt=$((attempt + 1))
        shift 2
    done

    output=$(STUB="$dir" TMPDIR="$dir" PATH="$tmp/bin:$PATH" \
        "$script" build 'argument with spaces' 2>&1) || status=$?
    if [ "$status" -ne "$want_status" ] ||
        [ "$(wc -l <"$dir/attempts")" -ne "$((attempt - 1))" ] ||
        [ "$(cat "$dir/delays")" != "$want_delays" ]; then
        echo "ci-mobile-retry-test: $name failed with status $status" >&2
        cat "$dir/attempts" "$dir/delays" >&2
        printf '%s\n' "$output" >&2
        exit 1
    fi
    # The command writes to stderr. Its original messages reach the CI log
    # even when a later attempt succeeds or erases the temporary log.
    expected=$(for ((n=1; n<attempt; n++)); do tail -n +2 "$dir/$n"; done)
    if [ "$(sed '/^ci-mobile-retry: download or resolution error/d' <<<"$output")" != "$expected" ]; then
        echo "ci-mobile-retry-test: $name changed the command output" >&2
        printf '%s\n' "$output" >&2
        exit 1
    fi
}

run_case success 0 '' 0 'BUILD SUCCESSFUL'
run_case warning_only 0 '' 0 'Could not resolve optional metadata'
run_case rn_download 0 5 \
    1 $'curl: (92) HTTP/2 stream 1 was not closed cleanly: INTERNAL_ERROR (err 2)\n[ReactNativeDependencies] Failed to download reactnative-dependencies-0.88.1-release.tar.gz\n[!] Invalid `React-Core-prebuilt.podspec` file.' \
    0 'Pod installation complete!'
run_case download 0 5 1 'Failed to download the release tarball' 0 OK
run_case curl 0 5 1 'curl: (28) Operation timed out' 0 OK
run_case foojay 0 5 \
    1 "Plugin [id: 'org.gradle.toolchains.foojay-resolver-convention', version: '1.0.0'] was not found in any of the following sources:" \
    0 'BUILD SUCCESSFUL'
run_case exhausted 33 $'5\n15' \
    11 'Could not resolve all files for configuration' \
    22 'HTTP/2 502 Bad Gateway' \
    33 'Received status code 503 from server: Service Unavailable'
run_case status_code 0 5 1 'HTTP status code: 500' 0 OK
run_case wrapper_download 0 5 1 'Server returned HTTP response code: 503 for URL: https://services.gradle.org/' 0 OK
run_case client_error 1 '' 1 'HTTP 404 Not Found'
run_case not_status_code 1 '' 1 'HTTP 5000'
run_case pod_conflict 1 '' \
    1 '[!] CocoaPods could not find compatible versions for pod "SomePod"'
run_case podspec_error 1 '' \
    1 $'curl: (28) Operation timed out\n[!] Invalid `Local.podspec` file: syntax error, unexpected end-of-input.'
run_case compile_error 1 '' \
    1 $'Could not resolve optional metadata\n> Compilation failed; see the compiler error output for details.'
run_case hard_error_after_retry 24 5 \
    1 'Could not resolve the Gradle plugin' \
    24 'App.kt:10:20: error: unresolved reference'

echo 'ci-mobile-retry-test: OK'
