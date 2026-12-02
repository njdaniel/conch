#!/usr/bin/env bash
# The release job's guard (issue #1598, D6-04 of #774; the review of #1617).
# A release build is stamped with a tag (CONCH_RELEASE_VERSION), and nothing
# else ties that tag to the files being packed: v9.9.9 would build a "release"
# of any commit or of a dirty tree. This refuses unless all of these hold:
#
#   - the tag is a release tag (scripts/desktop-version.sh's rules);
#   - HEAD is exactly that tag (`git describe --tags --exact-match`), so the
#     tag names the commit being built, not an older or newer one;
#   - the working tree is clean: no modified, staged or untracked file, so
#     nothing was added to the checkout after it was made;
#   - HEAD is on origin/main, or is reached from it only through pull
#     requests merged into a protected release/** branch (the hotfix flow:
#     every commit on its first-parent chain down to main is one), checked by
#     scripts/release-ancestry-guard.sh (#2371), so a tag on a side branch or
#     an unreviewed commit is refused. This is accident protection only: a
#     tagged commit carries its own copy of this script and could delete the
#     check. It is not access control: who may create a `v*` tag is a
#     repository rule of its own (P1.8, #2373; the `v*` tag ruleset today
#     blocks only updating and deleting a tag), not something this script
#     can enforce;
#   - the voice helper's version, [workspace.package] `version` in
#     voice/Cargo.toml, is the tag's app version. This is the early form of
#     the check scripts/desktop-version.sh helper makes on the built binary:
#     it fails in seconds, before a twenty-minute Rust build, with the fix.
#
# The Windows dry run checks the tag format and workspace version without
# requiring a tagged, clean checkout on main.
# usage: desktop-release-guard.sh [--dry-run] <tag>
# DESKTOP_GUARD_ROOT moves the repository root, for the script's test.
set -euo pipefail

fail() {
    echo "desktop-release-guard: FAIL: $*" >&2
    exit 1
}

dry_run=false
if [ "${1:-}" = --dry-run ]; then
    dry_run=true
    shift
fi
[ $# -eq 1 ] || fail "usage: desktop-release-guard.sh [--dry-run] <tag>"
tag=$1

here=$(cd "$(dirname "$0")" && pwd)
root=${DESKTOP_GUARD_ROOT:-$(cd "$here/.." && pwd)}

app=$("$here/desktop-version.sh" app "$tag") || exit 1

cd "$root"

if [ "$dry_run" = false ]; then
    # --tags: describe looks at annotated tags only without it, and a lightweight
    # one must still name the commit. The tag it finds must be this tag: another
    # tag on the same commit is not the one being released.
    described=$(git describe --tags --exact-match HEAD 2>/dev/null) ||
        fail "HEAD is not at a tag: $tag must point at the commit being built"
    [ "$described" = "$tag" ] || {
        # More than one tag may point at HEAD; accept this one among them.
        git tag --points-at HEAD | grep -qxF -- "$tag" ||
            fail "HEAD is tagged $described, not $tag"
    }

    dirty=$(git status --porcelain --untracked-files=all)
    [ -z "$dirty" ] || fail "the working tree is not clean:
$dirty"

    # Read-only: it fetches main and the release/** branches, no tags, and asks
    # the GitHub API (GH_TOKEN) whether a release branch is protected. The
    # release job checks out with full history (fetch-depth: 0), so the ancestry
    # test sees every commit between HEAD and those branches.
    "$here/release-ancestry-guard.sh" HEAD ||
        fail "$tag is not on origin/main, nor reached from it only through pull requests merged into a protected release/** branch (above)"
fi

cargo=voice/Cargo.toml
[ -f "$cargo" ] || fail "$cargo is missing"
# The version line of the [workspace.package] table, and no other.
got=$(awk '
    /^\[/ { in_pkg = ($0 == "[workspace.package]"); next }
    in_pkg && /^version[ \t]*=/ {
        v = $0
        sub(/^version[ \t]*=[ \t]*"/, "", v)
        sub(/".*$/, "", v)
        print v
        exit
    }
' "$cargo")
[ -n "$got" ] || fail "no version in the [workspace.package] table of $cargo"
if [ "$dry_run" = true ]; then
    [ "$got" = "$app" ] || fail "$cargo says version $got; use v$got as windows_preview_tag"
    echo "desktop-release-guard: OK: dry-run tag $tag matches the helper version $app"
    exit 0
fi
[ "$got" = "$app" ] ||
    fail "$cargo says version $got, but the tag $tag is $app; set [workspace.package] version to $app on main before tagging (.claude/skills/release/SKILL.md)"

echo "desktop-release-guard: OK: $tag is HEAD ($(git rev-parse --short HEAD)), the tree is clean, it is on main or merged by pull request into a protected release branch, and the helper version is $app"
