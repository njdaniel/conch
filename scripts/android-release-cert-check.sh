#!/usr/bin/env bash
# android-release-cert-check.sh — is this APK signed with Conch's Android
# release key (#2348)? The key's certificate SHA-256 is pinned in
# mobile/android-release-cert.sha256; release.yml runs this on the signed APK
# before it is uploaded, and first with --pin-only, so a release whose pin is
# still the placeholder fails before the build.
#
# usage: android-release-cert-check.sh --pin-only <pin-file>
#        android-release-cert-check.sh <apk> <pin-file>
#
# The pin file holds one SHA-256 fingerprint: 64 hex digits, colons and case
# ignored, as keytool -list -v and apksigner print it. Lines starting with #
# and blank lines are ignored. APKSIGNER names apksigner (default: the one on
# PATH). The APK must pass `apksigner verify` and have exactly one signer,
# whose certificate is the pinned one.
set -euo pipefail

fail() { echo "android-release-cert-check: FAIL: $*" >&2; exit 1; }

# pinned <pin-file>: the normalised fingerprint, or a failure naming why not.
pinned() {
    local file=$1 lines line
    [ -f "$file" ] || fail "$file does not exist"
    lines=$(grep -vE '^[[:space:]]*(#|$)' "$file" || true)
    [ -n "$lines" ] || fail "$file holds no fingerprint"
    [ "$(printf '%s\n' "$lines" | wc -l)" -eq 1 ] || fail "$file holds more than one line besides comments"
    case "$lines" in
        PLACEHOLDER*)
            fail "$file is still the placeholder: the Android release key has not been generated and its fingerprint not committed (issue #2348, key custody). No APK is released until it is." ;;
    esac
    line=$(printf '%s' "$lines" | tr -d ':[:space:]' | tr 'A-F' 'a-f')
    [[ $line =~ ^[0-9a-f]{64}$ ]] || fail "$file does not hold a SHA-256 fingerprint (64 hex digits)"
    printf '%s\n' "$line"
}

if [ "${1:-}" = --pin-only ]; then
    [ $# -eq 2 ] || fail "usage: $0 --pin-only <pin-file>"
    want=$(pinned "$2")
    echo "android-release-cert-check: pinned release certificate SHA-256 $want"
    exit 0
fi

[ $# -eq 2 ] || fail "usage: $0 <apk> <pin-file> | --pin-only <pin-file>"
apk=$1
want=$(pinned "$2")
[ -f "$apk" ] || fail "$apk does not exist"

apksigner=${APKSIGNER:-apksigner}
if ! out=$("$apksigner" verify --print-certs "$apk" 2>&1); then
    printf '%s\n' "$out" >&2
    fail "apksigner verify refused $apk"
fi

# "Signer #1 certificate SHA-256 digest: <hex>": one per signer.
digests=$(printf '%s\n' "$out" | sed -n 's/^Signer #[0-9]* certificate SHA-256 digest: *//p')
signers=$(printf '%s\n' "$digests" | grep -c . || true)
[ "$signers" -eq 1 ] || fail "$apk has $signers signers, want exactly one"
have=$(printf '%s' "$digests" | tr -d ':[:space:]' | tr 'A-F' 'a-f')
if [ "$have" != "$want" ]; then
    fail "$apk is signed by certificate SHA-256 $have, not the pinned release certificate $want"
fi
echo "android-release-cert-check: OK: $apk is signed by the pinned release certificate $want"
