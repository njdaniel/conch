#!/usr/bin/env bash
# android-release-sign.sh — sign the unsigned release APK with Conch's Android
# release key (#2348), outside Gradle: release.yml's android-sign job runs
# this in the one step that receives the signing secrets, on its own runner,
# with apksigner and zipalign from scripts/android-sign-tools.sh. The android
# job built app-release-unsigned.apk, with no secrets, on another runner.
#
# usage: android-release-sign.sh <unsigned.apk> <signed.apk>
#
# Environment (the `release` environment's secrets; never on a command line):
#   CONCH_ANDROID_KEYSTORE_BASE64    the keystore, base64 (one key in it)
#   CONCH_ANDROID_KEYSTORE_PASSWORD  its password
#   CONCH_ANDROID_KEY_PASSWORD       the key's password (a PKCS12 keystore's
#                                    is the store password)
#   ANDROID_BUILD_TOOLS              the build-tools directory (zipalign,
#                                    apksigner)
#
# The keystore is decoded into a private temporary directory (umask 077)
# under RUNNER_TEMP (or TMPDIR) and shredded on exit, whatever the result.
# apksigner reads both passwords from the environment (env:NAME), so they are
# on no command line, and nothing derived from them is printed. The keystore
# must hold exactly one key: apksigner refuses a keystore with more without an
# alias, which this script never passes. Then zipalign (16 KB pages for the
# native libraries), sign, and apksigner verify. The caller checks the
# certificate against the pin (android-release-cert-check.sh).
set -euo pipefail
set +x

fail() { echo "android-release-sign: FAIL: $*" >&2; exit 1; }

[ $# -eq 2 ] || fail "usage: $0 <unsigned.apk> <signed.apk>"
unsigned=$1 signed=$2
[ -f "$unsigned" ] || fail "$unsigned does not exist"
tools=${ANDROID_BUILD_TOOLS:?ANDROID_BUILD_TOOLS must name the build-tools directory}

missing=()
for name in CONCH_ANDROID_KEYSTORE_BASE64 CONCH_ANDROID_KEYSTORE_PASSWORD CONCH_ANDROID_KEY_PASSWORD; do
    [ -n "${!name:-}" ] || missing+=("$name")
done
if [ ${#missing[@]} -gt 0 ]; then
    fail "the release environment has no secret ${missing[*]} (key custody: docs/mobile/android-install.md)"
fi

umask 077
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/android-signing.XXXXXX")
cleanup() {
    find "$work" -type f -exec shred -u {} + 2>/dev/null || true
    rm -rf "$work"
}
trap cleanup EXIT

# printf is a builtin: the secret is on no process's command line.
printf '%s' "$CONCH_ANDROID_KEYSTORE_BASE64" | base64 -d >"$work/release.keystore" ||
    fail "CONCH_ANDROID_KEYSTORE_BASE64 is not base64"
unset CONCH_ANDROID_KEYSTORE_BASE64

"$tools/zipalign" -f -P 16 4 "$unsigned" "$work/aligned.apk"
"$tools/apksigner" sign --ks "$work/release.keystore" \
    --ks-pass env:CONCH_ANDROID_KEYSTORE_PASSWORD \
    --key-pass env:CONCH_ANDROID_KEY_PASSWORD \
    --out "$work/signed.apk" "$work/aligned.apk" ||
    fail "apksigner could not sign with the release keystore (wrong password, or more than one key in it)"
"$tools/apksigner" verify "$work/signed.apk" || fail "the signed APK does not verify"
"$tools/zipalign" -c -P 16 4 "$work/signed.apk" >/dev/null || fail "the signed APK is not aligned"
mv "$work/signed.apk" "$signed"
chmod 644 "$signed"
echo "android-release-sign: signed $signed"
