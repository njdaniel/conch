#!/usr/bin/env bash
# Prepares the release PR's version files for a tag (issue #2344). The release
# skill (.claude/skills/release/SKILL.md, procedure step 2) runs it after the
# CHANGELOG section is written; running it again changes nothing.
#
#   1. checks the tag (scripts/desktop-version.sh's grammar), and that
#      CHANGELOG.md's newest release section is `## [<version>]`; if there is
#      no such section, it prints the heading to add and fails, having changed
#      nothing;
#   2. sets [workspace.package] `version` in voice/Cargo.toml to the tag's
#      version, the version the desktop release guard and the packaged helper
#      are checked against (scripts/desktop-release-guard.sh);
#   3. runs `cargo update --workspace --offline` in voice/, which moves the
#      workspace members' entries in voice/Cargo.lock (four today) and nothing
#      else. Steps 2 and 3 happen together or not at all: if cargo fails, both
#      files are put back as they were;
#   4. runs scripts/release-version-check.sh, the check `make check` makes, and
#      prints a summary.
#
# It edits only voice/Cargo.toml and voice/Cargo.lock; it does not commit.
# usage: release-prep.sh <tag>          for example v0.1.0-alpha.25
# RELEASE_CHECK_ROOT moves the repository root, for the script's test.
set -euo pipefail

fail() {
    echo "release-prep: FAIL: $*" >&2
    exit 1
}

[ $# -eq 1 ] || fail "usage: release-prep.sh <tag> (for example v0.1.0-alpha.25)"
tag=$1

here=$(cd "$(dirname "$0")" && pwd)
root=${RELEASE_CHECK_ROOT:-$here/..}
# Absolute, so a relative RELEASE_CHECK_ROOT means the same after the cd.
root=$(cd "$root" && pwd) || fail "no directory $root"

app=$("$here/desktop-version.sh" app "$tag") || exit 1

cd "$root"
cargo=voice/Cargo.toml
lock=voice/Cargo.lock
changelog=CHANGELOG.md
for f in "$cargo" "$lock" "$changelog"; do
    [ -f "$f" ] || fail "$f is missing"
done

if ! grep -q "^## \[${app//./\\.}\]" "$changelog"; then
    echo "release-prep: $changelog has no section for $app. Move the [Unreleased] notes under a new heading below it, dated (Keep a Changelog):" >&2
    echo >&2
    echo "## [Unreleased]" >&2
    echo >&2
    echo "## [$app] - $(date -u +%Y-%m-%d)" >&2
    echo >&2
    fail "add the $app section to $changelog, then run release-prep.sh $tag again"
fi
# The section must be the newest release: an older tag would move voice/ back.
newest=$(sed -n 's/^## \[\([^]]*\)\].*/\1/p' "$changelog" | grep -vx Unreleased | head -n 1 || true)
[ "$newest" = "$app" ] ||
    fail "the newest release in $changelog is $newest, not $app: prepare the newest release (release-prep.sh v$newest), or add the $app section above it"

# The version line of the [workspace.package] table, and no other (the same
# reading as scripts/desktop-release-guard.sh).
read_voice() {
    awk '
        /^\[/ { in_pkg = ($0 == "[workspace.package]"); next }
        in_pkg && /^version[ \t]*=/ {
            v = $0
            sub(/^version[ \t]*=[ \t]*"/, "", v)
            sub(/".*$/, "", v)
            print v
            exit
        }
    ' "$cargo"
}
was=$(read_voice)
[ -n "$was" ] || fail "no version in the [workspace.package] table of $cargo"

# All or nothing: both files are copied first, and put back unless the version
# and the lock were both moved (a failed or interrupted cargo update).
backup=$(mktemp -d)
cp -p "$cargo" "$lock" "$backup/"
applied=false
tmp=
finish() {
    if [ "$applied" = false ]; then
        cp -p "$backup/Cargo.toml" "$cargo"
        cp -p "$backup/Cargo.lock" "$lock"
    fi
    rm -rf "$backup"
    [ -z "$tmp" ] || rm -f "$tmp"
}
trap finish EXIT
trap 'exit 130' INT TERM

if [ "$was" = "$app" ]; then
    voice_line="$cargo: already $app"
else
    tmp=$(mktemp "$root/voice/.Cargo.toml.XXXXXX")
    awk -v want="$app" '
        /^\[/ { in_pkg = ($0 == "[workspace.package]") }
        in_pkg && !done && /^version[ \t]*=/ { print "version = \"" want "\""; done = 1; next }
        { print }
    ' "$cargo" >"$tmp"
    # Keep the file's mode; mktemp's is 0600.
    chmod --reference="$cargo" "$tmp" 2>/dev/null || chmod 0644 "$tmp"
    mv "$tmp" "$cargo"
    tmp=
    [ "$(read_voice)" = "$app" ] || fail "could not set the version in $cargo"
    voice_line="$cargo: $was -> $app"
fi

lock_before=$(cksum <"$lock")
(cd voice && cargo update --workspace --offline --quiet) ||
    fail "cargo update --workspace --offline failed in voice/; $cargo and $lock are as they were (fetch the dependencies once with: cd voice && cargo fetch --locked, then run release-prep.sh $tag again)"
applied=true
if [ "$(cksum <"$lock")" = "$lock_before" ]; then
    lock_line="$lock: unchanged"
else
    lock_line="$lock: workspace members moved to $app"
fi

echo "release-prep: $tag"
echo "  $voice_line"
echo "  $lock_line"
echo "  $changelog: has a [$app] section"
RELEASE_CHECK_ROOT=$root "$here/release-version-check.sh" || fail "the version check failed; fix what it names, then run release-prep.sh $tag again"
echo "release-prep: OK: commit $cargo, $lock and $changelog in the release PR"
