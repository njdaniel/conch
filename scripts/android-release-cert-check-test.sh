#!/usr/bin/env bash
# android-release-cert-check-test.sh — the test of
# scripts/android-release-cert-check.sh (#2348) with a stub apksigner: the
# pinned certificate passes; the placeholder, a malformed pin, a different
# certificate, two signers and a failed verification each fail. No Android
# toolchain needed. Works on throwaway files only.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECK="$here/android-release-cert-check.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

fail() { echo "android-release-cert-check-test: FAIL: $*" >&2; exit 1; }

good=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
other=fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210

# The stub prints $STUB_OUT and exits $STUB_RC.
cat >"$WORK/apksigner" <<'SH'
#!/usr/bin/env bash
[ "$1" = verify ] && [ "$2" = --print-certs ] || exit 64
printf '%b' "$STUB_OUT"
exit "${STUB_RC:-0}"
SH
chmod +x "$WORK/apksigner"
export APKSIGNER="$WORK/apksigner"
touch "$WORK/app.apk"

signer() { printf 'Signer #%s certificate DN: CN=Conch\\nSigner #%s certificate SHA-256 digest: %s\\n' "$1" "$1" "$2"; }

# expect <pass|fail> <message substring or ""> <args...>
expect() {
    local want=$1 needle=$2 out rc=0
    shift 2
    out=$("$CHECK" "$@" 2>&1) || rc=$?
    if [ "$want" = pass ] && [ "$rc" -ne 0 ]; then fail "expected pass for $*: $out"; fi
    if [ "$want" = fail ] && [ "$rc" -eq 0 ]; then fail "expected failure for $*: $out"; fi
    if [ -n "$needle" ] && ! grep -qF -- "$needle" <<<"$out"; then fail "output for $* lacks '$needle': $out"; fi
}

# The committed pin file must at least parse: a fingerprint, or the placeholder.
repo_pin="$here/../mobile/android-release-cert.sha256"
if grep -q '^PLACEHOLDER' "$repo_pin"; then
    expect fail 'still the placeholder' --pin-only "$repo_pin"
else
    expect pass 'pinned release certificate' --pin-only "$repo_pin"
fi

pin="$WORK/pin"
printf '# comment\n\n%s\n' "$good" >"$pin"
expect pass "$good" --pin-only "$pin"

# Colons and upper case, as keytool prints it, are the same fingerprint.
printf '%s\n' "$(printf '%s' "$good" | tr 'a-f' 'A-F' | sed 's/../&:/g; s/:$//')" >"$WORK/pin-colons"
expect pass "$good" --pin-only "$WORK/pin-colons"

printf '# comment\nPLACEHOLDER: no key\n' >"$WORK/pin-placeholder"
expect fail 'still the placeholder' --pin-only "$WORK/pin-placeholder"
STUB_OUT=$(signer 1 "$good") expect fail 'still the placeholder' "$WORK/app.apk" "$WORK/pin-placeholder"

printf '# only a comment\n' >"$WORK/pin-empty"
expect fail 'holds no fingerprint' --pin-only "$WORK/pin-empty"
printf '%s\n%s\n' "$good" "$other" >"$WORK/pin-two"
expect fail 'more than one line' --pin-only "$WORK/pin-two"
printf 'abc123\n' >"$WORK/pin-short"
expect fail 'does not hold a SHA-256' --pin-only "$WORK/pin-short"
expect fail 'does not exist' --pin-only "$WORK/missing"

export STUB_OUT
STUB_OUT=$(signer 1 "$good")
expect pass 'OK' "$WORK/app.apk" "$pin"
STUB_OUT=$(signer 1 "$other")
expect fail "not the pinned release certificate $good" "$WORK/app.apk" "$pin"
STUB_OUT="$(signer 1 "$good")$(signer 2 "$other")"
expect fail 'has 2 signers' "$WORK/app.apk" "$pin"
STUB_OUT='DOES NOT VERIFY\n'
expect fail 'has 0 signers' "$WORK/app.apk" "$pin"
STUB_OUT=$(signer 1 "$good") STUB_RC=1 expect fail 'apksigner verify refused' "$WORK/app.apk" "$pin"
expect fail 'does not exist' "$WORK/missing.apk" "$pin"

echo "android-release-cert-check-test: OK"
