#!/usr/bin/env bash
# The release versions that are kept by hand must agree (issue #2344, H1 of
# docs/design/release-engineering/02-versioning.md). Run by `make check`.
#
# 1. The voice helper's version, [workspace.package] `version` in
#    voice/Cargo.toml, is the newest released version in CHANGELOG.md: the
#    first `## [x]` heading that is not `## [Unreleased]`. A release PR moves
#    both together (scripts/release-prep.sh); the desktop release guard
#    (scripts/desktop-release-guard.sh) refuses a tag whose version the helper
#    does not carry, so a release PR that missed the bump (alpha.24, #2338)
#    used to fail only after the tag was pushed.
#
# 2. desktop/build/compat.json, the server releases a development (untagged)
#    desktop build may sign in to. A release build ignores it: it lists its own
#    tag plus desktop/build/compat-extra.json (desktop/build/manifest.ts). The
#    rule (.claude/skills/release/SKILL.md, procedure step 2) is that a release
#    tag is added once the desktop app has been run against it, which in
#    practice is after the servers are upgraded to it. Whether the app was run
#    against a release is not something a script can see, so what is checked
#    is the part that is:
#      - the file is {"version": 1, "servers": [...]} and nothing else, with at
#        most 64 entries, each a release tag (scripts/desktop-version.sh's
#        grammar), none twice: what desktop/main/compat.ts accepts;
#      - every entry is a released version, one with a CHANGELOG heading: a
#        tag that has not shipped is never listed (02-versioning.md, decision
#        5: allowlisting future tags trusts builds that do not exist yet);
#      - every release from COMPAT_FLOOR (the first listed under the rule) to
#        the one before the newest is listed. The newest may be missing: it is
#        added after the upgrade, and by the next release PR it must be there.
#
# usage: release-version-check.sh
# RELEASE_CHECK_ROOT moves the repository root, for the script's test.
set -euo pipefail

fail() {
    echo "release-version-check: FAIL: $*" >&2
    exit 1
}

# The first release listed under the rule (commit 29254426): releases before it
# were never all listed, and v0.1.0-alpha.9 is listed alone before it.
COMPAT_FLOOR=0.1.0-alpha.18

here=$(cd "$(dirname "$0")" && pwd)
root=${RELEASE_CHECK_ROOT:-$here/..}
cd "$root" || fail "no directory $root"

cargo=voice/Cargo.toml
changelog=CHANGELOG.md
compat=desktop/build/compat.json
for f in "$cargo" "$changelog" "$compat"; do
    [ -f "$f" ] || fail "$f is missing"
done

# The version line of the [workspace.package] table, and no other (the same
# reading as scripts/desktop-release-guard.sh).
voice=$(awk '
    /^\[/ { in_pkg = ($0 == "[workspace.package]"); next }
    in_pkg && /^version[ \t]*=/ {
        v = $0
        sub(/^version[ \t]*=[ \t]*"/, "", v)
        sub(/".*$/, "", v)
        print v
        exit
    }
' "$cargo")
[ -n "$voice" ] || fail "no version in the [workspace.package] table of $cargo"

# Every released version in CHANGELOG.md, newest first.
releases=$(sed -n 's/^## \[\([^]]*\)\].*/\1/p' "$changelog" | grep -vx Unreleased || true)
[ -n "$releases" ] || fail "$changelog has no released version (a '## [x.y.z] - date' heading)"
newest=$(head -n 1 <<<"$releases")

[ "$voice" = "$newest" ] ||
    fail "$cargo says version $voice, but the newest release in $changelog is $newest; run scripts/release-prep.sh v$newest (.claude/skills/release/SKILL.md)"

# compat.json: shape first, then each entry.
# The app's own parser (parseCompat, desktop/main/compat.ts) refuses any other
# key and more than 64 entries, and then trusts no server at all.
# Each entry a non-empty string on one line, so the line-by-line checks below
# see every entry as it is; duplicates are named after.
jq -e '(type == "object") and ((keys - ["servers", "version"]) == []) and (.version == 1)
    and (.servers | type == "array") and (.servers | length <= 64)
    and (.servers | all(type == "string" and length > 0 and (test("[\\n\\r]") | not)))' "$compat" >/dev/null 2>&1 ||
    fail "$compat is not {\"version\": 1, \"servers\": [\"v...\", ...]} with at most 64 non-empty, one-line entries"
listed=$(jq -r '.servers[]' "$compat")
dup=$(sort <<<"$listed" | uniq -d)
[ -z "$dup" ] || fail "$compat lists $(head -n 1 <<<"$dup") twice"
while IFS= read -r tag; do
    [ -n "$tag" ] || continue # an empty list; jq refused empty entries above
    app=$("$here/desktop-version.sh" app "$tag" 2>/dev/null) ||
        fail "$compat lists '$tag', which is not a release tag (v<major>.<minor>.<patch>[-<prerelease>])"
    grep -qxF -- "$app" <<<"$releases" ||
        fail "$compat lists $tag, which has no release heading in $changelog: list a release only once it has shipped and the desktop app has been run against it"
done <<<"$listed"

grep -qxF -- "$COMPAT_FLOOR" <<<"$releases" || fail "$changelog has no release $COMPAT_FLOOR (COMPAT_FLOOR)"
# From the second-newest release down to the floor, newest first.
want=$(awk -v floor="$COMPAT_FLOOR" 'NR > 1 { print } $0 == floor { exit }' <<<"$releases")
while IFS= read -r app; do
    [ -n "$app" ] || continue
    grep -qxF -- "v$app" <<<"$listed" ||
        fail "$compat does not list v$app, released before $newest: add it once the desktop app has been run against it (the release skill's post-upgrade step)"
done <<<"$want"

echo "release-version-check: OK: voice is $voice, the newest release in $changelog, and $compat lists every release from v$COMPAT_FLOOR to the one before it"
