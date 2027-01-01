#!/usr/bin/env bash
# Test the upload location check of the CI image publisher (issue #2626).
# Needs no network, registry or credentials.
set -euo pipefail

cd "$(dirname "$0")"
# shellcheck source=scripts/ci-image-upload-location.sh
. ./ci-image-upload-location.sh

failed=0
cases=0
uuid=0a1b2c3d-4e5f-6071-8293-a4b5c6d7e8f9
area=/v2/njdaniel/conch-ci-linux/blobs
errors=$(mktemp)
trap 'rm -f -- "$errors"' EXIT

fail() {
    printf 'FAIL %s\n' "$*" >&2
    failed=1
}

# accept NAME LOCATION URL [HEADER-NAME]: the location is taken, as URL.
accept() {
    local got='' status=0
    cases=$((cases + 1))
    got=$(ghcr_upload_url "$(printf 'HTTP/2 202 \r\n%s: %s\r\nrange: 0-0\r\n\r\n' "${4:-location}" "$2")" 2>"$errors") || status=$?
    if [ "$status" -ne 0 ] || [ "$got" != "$3" ] || [ -s "$errors" ]; then
        fail "accept $1: status $status, got '$got', stderr '$(<"$errors")'"
    fi
}

# refuse NAME LOCATION SHAPE: the location is refused, nothing is printed for
# the caller to use, and the message holds SHAPE but no part of a session id
# or of any text marked "secret".
refuse() {
    local got='' status=0 message
    cases=$((cases + 1))
    got=$(ghcr_upload_url "$(printf 'HTTP/2 202 \r\nlocation: %s\r\nrange: 0-0\r\n\r\n' "$2")" 2>"$errors") || status=$?
    message=$(<"$errors")
    if [ "$status" -ne 1 ] || [ -n "$got" ]; then fail "refuse $1: status $status, got '$got'"; fi
    if [[ $message != 'Unexpected GHCR upload location: '*"$3"* ]]; then
        fail "refuse $1: message '$message' lacks '$3'"
    fi
    if [[ $message == *0a1b2c3d* || $message == *a4b5c6d7e8f9* || $message == *[sS]ecret* || $message == *'::'* ]]; then
        fail "refuse $1: message '$message' shows more than the shape"
    fi
}

accept "GHCR's form since 2026" "$area/upload/8.$uuid" "https://ghcr.io$area/upload/8.$uuid"
accept 'two digits' "$area/upload/19.$uuid" "https://ghcr.io$area/upload/19.$uuid"
accept "GHCR's older form" "$area/upload/$uuid" "https://ghcr.io$area/upload/$uuid"
accept 'absolute' "https://ghcr.io$area/upload/8.$uuid" "https://ghcr.io$area/upload/8.$uuid"
accept "the spec's uploads" "$area/uploads/8.$uuid" "https://ghcr.io$area/uploads/8.$uuid"
accept 'HTTP/1.1 header name' "$area/upload/8.$uuid" "https://ghcr.io$area/upload/8.$uuid" Location

refuse 'empty' '' 'empty'
refuse 'another host' "https://example.com$area/upload/8.$uuid" \
    "scheme https, host example.com, path $area/upload/<38 characters: 0-9 a-f . ->, query keys none"
refuse 'a host that starts like ghcr.io' "https://ghcr.io.example.com$area/upload/8.$uuid" 'host ghcr.io.example.com,'
refuse 'a host where the dot is another character' "https://ghcrxio$area/upload/8.$uuid" 'host ghcrxio,'
refuse 'a host without a scheme' "//example.com$area/upload/8.$uuid" 'scheme none, host example.com,'
refuse 'ghcr.io without a scheme' "//ghcr.io$area/upload/8.$uuid" 'scheme none, host ghcr.io,'
refuse 'http' "http://ghcr.io$area/upload/8.$uuid" 'scheme http, host ghcr.io,'
refuse 'another scheme' "secret://ghcr.io$area/upload/8.$uuid" 'scheme other, host ghcr.io,'
refuse 'another port' "https://ghcr.io:8443$area/upload/8.$uuid" 'host ghcr.io:8443,'
refuse 'the default port spelled out' "https://ghcr.io:443$area/upload/8.$uuid" 'host ghcr.io:443,'
refuse 'user info' "https://name:secret@ghcr.io$area/upload/8.$uuid" 'host ghcr.io, path '"$area"'/upload/<38 characters: 0-9 a-f . ->, query keys none, with user info'
refuse 'ghcr.io as user info' "https://ghcr.io@example.com$area/upload/8.$uuid" 'host example.com,'
refuse 'an odd host' "https://secret_host$area/upload/8.$uuid" 'host <11 characters: a-f g-z _>,'
refuse 'another repository' "/v2/njdaniel/other/blobs/upload/8.$uuid" 'path /v2/njdaniel/<5 characters: a-f g-z>/blobs/upload/<38 characters'
refuse 'another owner' "/v2/other/conch-ci-linux/blobs/upload/8.$uuid" 'path /v2/<5 characters: a-f g-z>/conch-ci-linux/'
refuse 'a longer repository name' "/v2/njdaniel/conch-ci-linux-2/blobs/upload/8.$uuid" '<16 characters: 0-9 a-f g-z ->/blobs/'
refuse 'traversal' "$area/upload/../../../other/blobs/upload/8.$uuid" "path $area/upload/../../../<5 characters"
refuse 'traversal after the id' "$area/upload/8.$uuid/../../x" 'upload/<38 characters: 0-9 a-f . ->/../../<1 characters: g-z>,'
refuse 'encoded traversal' "$area/upload/%2e%2e/8.$uuid" 'upload/<6 characters: 0-9 a-f %>/<38'
refuse 'dots as the id' "$area/upload/.." "path $area/upload/..,"
refuse 'no id' "$area/upload/" "path $area/upload/,"
refuse 'a finished blob' "$area/sha256:${uuid//-/}" "path $area/<39 characters: 0-9 a-f g-z :>"
refuse 'a manifest' "/v2/njdaniel/conch-ci-linux/manifests/8.$uuid" 'conch-ci-linux/manifests/<38'
refuse 'an id with another character' "$area/upload/8_$uuid" '<38 characters: 0-9 a-f _ ->'
refuse 'a second number' "$area/upload/8.9.$uuid" '<40 characters: 0-9 a-f . ->'
refuse 'capitals in the id' "$area/upload/8.${uuid^^}" '<38 characters: 0-9 A-Z . ->'
refuse 'text after the id' "$area/upload/8.$uuid;secret" '<45 characters: 0-9 a-f g-z . - other>'
refuse 'a space and more text' "$area/upload/8.$uuid secret" 'other>'
refuse 'a query' "$area/upload/8.$uuid?_state=secret&digest=sha256:secret&secret" \
    'query keys _state digest <6 characters: a-f g-z>'
refuse 'an odd query key' "$area/upload/8.$uuid?secret%20key=secret" 'query keys <19 characters: 0-9 a-f g-z = %>'
refuse 'a fragment' "$area/upload/8.$uuid#secret" 'query keys none, with a fragment'
refuse 'not a URL' 'secret' 'scheme none, host none, path <6 characters: a-f g-z>'
refuse 'a log command' "::error::secret" 'path <15 characters: a-f g-z :>'
refuse 'two headers' "$area/upload/8.$uuid"$'\r\nLocation: '"https://example.com/secret" 'more than one Location header'

# No Location header at all, and a header that only mentions the word.
cases=$((cases + 1))
if ghcr_upload_url $'HTTP/2 202 \r\nx-location: '"$area/upload/8.$uuid"$'\r\n\r\n' >"$errors" 2>&1 ||
    [ "$(<"$errors")" != 'Unexpected GHCR upload location: empty' ]; then
    fail "no Location header: $(<"$errors")"
fi

# A very long answer is cut.
cases=$((cases + 1))
long=$(printf 'secret/%.0s' {1..500})
if ghcr_upload_url "location: /$long" 2>"$errors" || [ "$(wc -c <"$errors")" -gt 700 ]; then
    fail "long location: $(wc -c <"$errors") bytes"
fi

if [ "$failed" -ne 0 ]; then exit 1; fi
printf 'CI image upload location: %d cases passed\n' "$cases"
