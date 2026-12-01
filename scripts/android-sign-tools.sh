#!/usr/bin/env bash
# android-sign-tools.sh — fetch only what signing the Android release APK
# needs (#2348), cold and hash-checked, for release.yml's android-sign job:
# Android Build-Tools 36.0.0 (apksigner, zipalign, aapt2) and the JDK that
# runs apksigner. That job never uses the build job's toolchain or files:
# code the build ran could have changed them.
#
# usage: android-sign-tools.sh <dir>
# Afterwards <dir>/build-tools holds apksigner, zipalign and aapt2, and
# <dir>/jdk/bin holds java (put it first on PATH for apksigner).
#
# The Build-Tools archive is pinned by SHA-256 (computed when it was pinned)
# and by the SHA-1 Google publishes for it in
# https://dl.google.com/android/repository/repository2-3.xml; both must match.
# The JDK is the one spikes/mobile/android/toolchain.sh pins, with its SHA-256.
set -euo pipefail

BUILD_TOOLS_VERSION="36.0.0"
BUILD_TOOLS_URL="https://dl.google.com/android/repository/build-tools_r36_linux.zip"
BUILD_TOOLS_SHA256="5d9ac77fb6ff43d9da518a337b4fcf8f9097113df531d99ccefe80ef7ce8250b"
BUILD_TOOLS_SHA1="b0b6376977657e8ad9b969bacf4093601da2c6fb" # Google's, from repository2-3.xml

fail() { echo "android-sign-tools: FAIL: $*" >&2; exit 1; }

[ $# -eq 1 ] || fail "usage: $0 <dir>"
dest=$1
[ ! -e "$dest" ] || fail "$dest exists; give a new directory"
toolchain="$(cd "$(dirname "${BASH_SOURCE[0]}")/../spikes/mobile/android" && pwd)/toolchain.sh"
JDK_URL=$(sed -n 's/^JDK_URL="\(.*\)"$/\1/p' "$toolchain")
JDK_SHA256=$(sed -n 's/^JDK_SHA256="\(.*\)"$/\1/p' "$toolchain")
if ! [[ $JDK_SHA256 =~ ^[0-9a-f]{64}$ ]] || [ -z "$JDK_URL" ]; then
    fail "no JDK_URL or JDK_SHA256 in $toolchain"
fi

mkdir -p "$dest"
tmp=$(mktemp -d "$dest/dl.XXXXXX")
trap 'rm -rf "$tmp"' EXIT

fetch() { curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' -o "$2" "$1"; }

fetch "$BUILD_TOOLS_URL" "$tmp/build-tools.zip"
echo "$BUILD_TOOLS_SHA256  $tmp/build-tools.zip" | sha256sum -c - >&2 || fail "Build-Tools archive SHA-256 mismatch"
echo "$BUILD_TOOLS_SHA1  $tmp/build-tools.zip" | sha1sum -c - >&2 || fail "Build-Tools archive SHA-1 mismatch"
mkdir "$tmp/bt"
unzip -q "$tmp/build-tools.zip" -d "$tmp/bt"
# The archive holds one top-level directory (android-16 for 36.0.0).
grep -qxF "Pkg.Revision=$BUILD_TOOLS_VERSION" "$tmp"/bt/*/source.properties || fail "the archive is not Build-Tools $BUILD_TOOLS_VERSION"
mv "$tmp"/bt/* "$dest/build-tools"

fetch "$JDK_URL" "$tmp/jdk.tgz"
echo "$JDK_SHA256  $tmp/jdk.tgz" | sha256sum -c - >&2 || fail "JDK archive SHA-256 mismatch"
mkdir "$dest/jdk"
tar -xzf "$tmp/jdk.tgz" -C "$dest/jdk" --strip-components=1

for tool in build-tools/apksigner build-tools/zipalign build-tools/aapt2 jdk/bin/java; do
    [ -x "$dest/$tool" ] || fail "$dest/$tool is missing"
done
echo "android-sign-tools: Build-Tools $BUILD_TOOLS_VERSION and the pinned JDK in $dest"
