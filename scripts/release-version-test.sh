#!/usr/bin/env bash
# Tests of scripts/release-prep.sh and scripts/release-version-check.sh (issue
# #2344). A throwaway repository holds a copy of the real voice/ workspace (its
# tracked files), a small CHANGELOG.md and a desktop/build/compat.json. The
# prep runs the real `cargo update --workspace --offline`, so it needs the
# workspace's dependencies in cargo's cache, as `make rust-check` does. Run by
# `make release-check`, part of `make check`.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
prep=$PWD/scripts/release-prep.sh
check=$PWD/scripts/release-version-check.sh

fail() {
    echo "release-version-test: FAIL: $*"
    exit 1
}

shellcheck scripts/release-prep.sh scripts/release-version-check.sh scripts/release-version-test.sh ||
    fail "shellcheck"

repo=$tmp/repo
mkdir -p "$repo/desktop/build"
git ls-files -z voice | tar --null -T - -cf - | tar -xf - -C "$repo"

changelog() { # changelog <version>...: a CHANGELOG with these releases, newest first
    {
        echo "# Changelog"
        echo
        echo "## [Unreleased]"
        local v
        for v in "$@"; do
            echo
            echo "## [$v] - 2026-11-01"
            echo
            echo "- notes for $v"
        done
    } >"$repo/CHANGELOG.md"
}
compat() { # compat <json servers array>
    printf '{\n  "version": 1,\n  "servers": %s\n}\n' "$1" >"$repo/desktop/build/compat.json"
}

run() { # run <script> [args]: sets out and rc
    local script=$1
    shift
    set +e
    out=$(RELEASE_CHECK_ROOT=$repo "$script" "$@" 2>&1)
    rc=$?
    set -e
}
passes() { # passes <script> [args]
    run "$@"
    [ "$rc" = 0 ] || fail "$* failed: $out"
}
refuses() { # refuses <text the message holds> <script> [args]
    local reason=$1
    shift
    run "$@"
    [ "$rc" != 0 ] || fail "$* passed: $out"
    case $out in *"$reason"*) ;; *) fail "$* failed, but not for '$reason': $out" ;; esac
}
voice_version() {
    sed -n '/^\[workspace.package\]/,/^\[/s/^version = "\(.*\)"$/\1/p' "$repo/voice/Cargo.toml"
}

# A baseline at alpha.19: the prep brings the copied workspace to it.
changelog 0.1.0-alpha.19 0.1.0-alpha.18 0.1.0-alpha.9
compat '["v0.1.0-alpha.9", "v0.1.0-alpha.18"]'
passes "$prep" v0.1.0-alpha.19
[ "$(voice_version)" = 0.1.0-alpha.19 ] || fail "the prep left the voice version at $(voice_version)"
git -C "$repo" init -q
git -C "$repo" config user.email t@example.invalid
git -C "$repo" config user.name t
git -C "$repo" add -A
git -C "$repo" commit -q -m baseline
passes "$check"

# A bad tag changes nothing.
refuses "not a release tag" "$prep" 0.1.0-alpha.20
refuses "usage" "$prep"
[ -z "$(git -C "$repo" status --porcelain)" ] || fail "a refused tag changed files: $(git -C "$repo" status --porcelain)"

# No CHANGELOG section for the tag: the prep says what to add, fails and
# changes nothing.
refuses "## [0.1.0-alpha.20] - " "$prep" v0.1.0-alpha.20
[ -z "$(git -C "$repo" status --porcelain)" ] || fail "a prep without a CHANGELOG section changed files: $(git -C "$repo" status --porcelain)"

# With the section, the previous release must be in compat.json.
changelog 0.1.0-alpha.20 0.1.0-alpha.19 0.1.0-alpha.18 0.1.0-alpha.9
refuses "does not list v0.1.0-alpha.19" "$prep" v0.1.0-alpha.20
git -C "$repo" checkout -q -- voice
compat '["v0.1.0-alpha.9", "v0.1.0-alpha.18", "v0.1.0-alpha.19"]'
passes "$prep" v0.1.0-alpha.20
case $out in *"0.1.0-alpha.19 -> 0.1.0-alpha.20"*) ;; *) fail "the summary does not name the bump: $out" ;; esac
passes "$check"

# The diff shape of a release prep (9e3486a7, alpha.23): the workspace version
# line in Cargo.toml and the four workspace members' lines in Cargo.lock, and
# nothing else under voice/.
numstat=$(git -C "$repo" diff --numstat -- voice)
want=$(printf '4\t4\tvoice/Cargo.lock\n1\t1\tvoice/Cargo.toml')
[ "$numstat" = "$want" ] || fail "the prep diff under voice/ is not Cargo.toml 1/1 and Cargo.lock 4/4:
$numstat"
changed=$(git -C "$repo" diff -U0 -- voice | grep '^[-+]' | grep -v '^\(---\|+++\) ' | LC_ALL=C sort | uniq -c | sed 's/^ *//')
want=$(printf '5 +version = "0.1.0-alpha.20"\n5 -version = "0.1.0-alpha.19"')
[ "$changed" = "$want" ] || fail "the prep changed lines other than the version lines:
$changed"
members=$(git -C "$repo" diff -U3 -- voice/Cargo.lock | sed -n 's/^ name = "\(.*\)"$/\1/p' | LC_ALL=C sort | tr '\n' ' ')
[ "$members" = "conch-voice conch-voice-api conch-voice-audio conch-voice-control " ] ||
    fail "the Cargo.lock entries moved are not the four workspace members: $members"

# Idempotent: a second run changes nothing and says so.
before=$(git -C "$repo" diff; cat "$repo/CHANGELOG.md" "$repo/desktop/build/compat.json")
passes "$prep" v0.1.0-alpha.20
after=$(git -C "$repo" diff; cat "$repo/CHANGELOG.md" "$repo/desktop/build/compat.json")
[ "$before" = "$after" ] || fail "a second prep changed files"
case $out in *"already 0.1.0-alpha.20"*"Cargo.lock: unchanged"*) ;; *) fail "a second prep did not say it changed nothing: $out" ;; esac
[ -z "$(find "$repo/voice" -maxdepth 1 -name '.Cargo.toml.*')" ] || fail "the prep left a temporary file in voice/"

# The check: the voice version and the CHANGELOG head must agree, both ways.
git -C "$repo" checkout -q -- voice
refuses "says version 0.1.0-alpha.19, but the newest release in CHANGELOG.md is 0.1.0-alpha.20" "$check"
passes "$prep" v0.1.0-alpha.20
changelog 0.1.0-alpha.19 0.1.0-alpha.18 0.1.0-alpha.9
refuses "says version 0.1.0-alpha.20, but the newest release in CHANGELOG.md is 0.1.0-alpha.19" "$check"
changelog 0.1.0-alpha.20 0.1.0-alpha.19 0.1.0-alpha.18 0.1.0-alpha.9
passes "$check"

# compat.json: the newest release may be listed or not; others must be valid.
compat '["v0.1.0-alpha.9", "v0.1.0-alpha.18", "v0.1.0-alpha.19", "v0.1.0-alpha.20"]'
passes "$check"
compat '["v0.1.0-alpha.9", "v0.1.0-alpha.19"]'
refuses "does not list v0.1.0-alpha.18" "$check"
compat '["v0.1.0-alpha.18", "v0.1.0-alpha.19", "v0.1.0-alpha.21"]'
refuses "lists v0.1.0-alpha.21, which has no release heading" "$check"
compat '["v0.1.0-alpha.18", "v0.1.0-alpha.19", "0.1.0-alpha.20"]'
refuses "'0.1.0-alpha.20', which is not a release tag" "$check"
compat '["v0.1.0-alpha.18", "v0.1.0-alpha.19", "v0.1.0-alpha.18"]'
refuses "lists v0.1.0-alpha.18 twice" "$check"
printf '{"version": 1, "servers": ["v0.1.0-alpha.18", "v0.1.0-alpha.19"], "extra": true}\n' >"$repo/desktop/build/compat.json"
refuses "is not {" "$check"
printf '{"version": 2, "servers": ["v0.1.0-alpha.18", "v0.1.0-alpha.19"]}\n' >"$repo/desktop/build/compat.json"
refuses "is not {" "$check"
compat '["v0.1.0-alpha.18", "v0.1.0-alpha.19"]'
passes "$check"

# Releases before the floor need not be listed; the floor itself must exist.
compat '["v0.1.0-alpha.19"]'
changelog 0.1.0-alpha.20 0.1.0-alpha.19 0.1.0-alpha.17
refuses "has no release 0.1.0-alpha.18" "$check"
changelog
refuses "has no released version" "$check"

echo "release-version-test: OK"
