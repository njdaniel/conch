#!/usr/bin/env bash
# Tests of scripts/release-prep.sh and scripts/release-version-check.sh (issues
# #2344, #2376). The CHANGELOG fragment tests come first and need no cargo: a
# stand-in cargo runs in a repository with a one-table voice/Cargo.toml. After
# them, a throwaway repository holds a copy of the real voice/ workspace (its
# tracked files), a small CHANGELOG.md and a desktop/build/compat.json. There
# the prep runs the real `cargo update --workspace --offline`, so it needs the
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

# The shellcheck run is skipped with a line when absent, and a failure when CI is set
# (as in scripts/deploy-scripts-test.sh).
if command -v shellcheck >/dev/null; then
    shellcheck scripts/release-prep.sh scripts/release-version-check.sh scripts/release-version-test.sh ||
        fail "shellcheck"
elif [ -n "${CI:-}" ]; then
    fail "shellcheck is not installed (CI is set, so this is not a skip)"
else
    echo "release-version-test: skip: shellcheck is not installed"
fi

repo=$tmp/frag

# unreleased: notes under [Unreleased] when set, as between releases.
unreleased=
changelog() { # changelog <version>...: a CHANGELOG with these releases, newest first
    {
        echo "# Changelog"
        echo
        echo "## [Unreleased]"
        if [ -n "$unreleased" ]; then
            echo
            echo "### Added"
            echo
            echo "- $unreleased"
            echo "- a note that names ## [9.9.9] inside a line, which is no heading"
        fi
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

# CHANGELOG fragments (#2376): release-prep.sh assembles changelog.d/ into the
# tag's section. These need no cargo: a stand-in that succeeds and changes
# nothing runs instead, in a repository with a one-table voice/Cargo.toml.
mkdir -p "$repo/voice" "$repo/changelog.d" "$repo/desktop/build" "$tmp/okbin" "$tmp/failbin"
printf '#!/bin/sh\nexit 0\n' >"$tmp/okbin/cargo"
printf '#!/bin/sh\necho "error: no matching package (offline)" >&2\nexit 101\n' >"$tmp/failbin/cargo"
chmod +x "$tmp/okbin/cargo" "$tmp/failbin/cargo"
printf '[workspace]\nmembers = []\n\n[workspace.package]\nversion = "0.1.0-alpha.19"\n' >"$repo/voice/Cargo.toml"
printf '# a lock the stand-in cargo leaves alone\n' >"$repo/voice/Cargo.lock"
printf 'The convention.\n' >"$repo/changelog.d/README.md"
# A README naming the current release. docs-check lists files with git
# ls-files and checks only a tracked root README, so the repository is git.
printf '# Conch\n\n### Available in alpha.19\n' >"$repo/README.md"
git -C "$repo" init -q
git -C "$repo" add README.md
compat '["v0.1.0-alpha.18", "v0.1.0-alpha.19"]'
# The migration lock (#2370): every migration shipped, so a prep with nothing to
# stamp changes nothing.
miglock=internal/server/store/migrations.lock
mkdir -p "$repo/internal/server/store"
printf '1 first v0.1.0-alpha.1\n2 second v0.1.0-alpha.19\n' >"$repo/$miglock"
today=$(date -u +%Y-%m-%d)
frag() { # frag <name> <line>...: a fragment, one line per argument
    printf '%s\n' "${@:2}" >"$repo/changelog.d/$1"
}
state() { # every file under the repository, and its checksum
    (cd "$repo" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 cksum)
}
section() { # section <version>: the CHANGELOG section, heading to the next
    awk -v target="## [$1]" '/^## / { if (on) exit; on = (index($0, target) == 1) } on' "$repo/CHANGELOG.md"
}
prep_ok() { PATH="$tmp/okbin:$PATH" passes "$prep" "$@"; }
prep_no() { PATH="$tmp/okbin:$PATH" refuses "$@"; }

# An empty set: no fragments (README.md is none) and no [Unreleased] notes is
# nothing to release, so the prep says so and changes nothing.
changelog 0.1.0-alpha.19 0.1.0-alpha.18
before=$(state)
prep_no "no fragments in changelog.d/ and no [Unreleased] notes" "$prep" v0.1.0-alpha.20
prep_no "no fragments in changelog.d/ and no [Unreleased] notes" "$prep" --dry-run v0.1.0-alpha.20
[ "$(state)" = "$before" ] || fail "a prep with nothing to release changed files"
# With the section already written, no fragments leaves CHANGELOG.md alone.
prep_ok v0.1.0-alpha.19
[ "$(state)" = "$before" ] || fail "a prep with no fragments changed files"
prep_no "usage" "$prep" --dry-run
prep_no "usage" "$prep" --force v0.1.0-alpha.20

# Malformed fragments fail the prep before anything changes.
for bad in "12.add.md|- **Bold** sentence.|not <issue-or-PR number>" \
    "x12.fixed.md|- **Bold** sentence.|not <issue-or-PR number>" \
    "12.fixed.txt|- **Bold** sentence.|not <issue-or-PR number>" \
    "12.fixed.md|**Bold** sentence.|does not start with '- '" \
    "12.fixed.md||empty" \
    "12.fixed.md|- **One** sentence.\n- **Two** sentences.|more than one bullet" \
    "12.fixed.md|- **One** sentence.\n\n  - a sub-bullet after a blank|more than one bullet" \
    "12.fixed.md|- **One** sentence.\r\n  \r\n  - a sub-bullet after a CRLF blank|more than one bullet" \
    "12.fixed.md|- **One** sentence.\n  \t\n  - a sub-bullet after a tab blank|more than one bullet" \
    "12.fixed.md|- |does not start with '- ' and text" \
    "12.fixed.md|-   |does not start with '- ' and text"; do
    IFS='|' read -r name body reason <<<"$bad"
    printf '%b\n' "$body" >"$repo/changelog.d/$name"
    prep_no "$reason" "$prep" v0.1.0-alpha.20
    rm "$repo/changelog.d/$name"
    [ "$(state)" = "$before" ] || fail "a malformed fragment ($name) changed files"
done

# Assembly: Added, Changed, Fixed, Security, each by number (2 before 12),
# below the [Unreleased] notes, which move into the new section.
cat >"$repo/CHANGELOG.md" <<'EOF'
# Changelog

Intro.

## [Unreleased]

A note on upgrading.

### Fixed
- **An unreleased fix** written by hand.

## [0.1.0-alpha.19] - 2026-11-01

- notes for 0.1.0-alpha.19

## [0.1.0-alpha.18] - 2026-11-01

- notes for 0.1.0-alpha.18
EOF
frag 12.fixed.md "- **Twelve** is fixed."
frag 2.fixed.md "" "- **Two** is fixed." "  - **A sub-bullet** under it." ""
frag 7.security.md "- **Seven** is secured."
frag 5.added.md "- **Five** is added."
frag 20.changed.md "- **Twenty** is changed."
frag 3.changed.md "- **Three** is changed."
# Two migrations merged since alpha.19: the prep stamps them with its tag.
printf '1 first v0.1.0-alpha.1\n2 second v0.1.0-alpha.19\n3 third unreleased\n4 fourth unreleased\n' >"$repo/$miglock"
before=$(state)
# A dry run prints the section and changes nothing.
PATH="$tmp/failbin:$PATH" passes "$prep" --dry-run v0.1.0-alpha.20
[ "$(state)" = "$before" ] || fail "a dry run changed files"
case $out in *"$miglock: would stamp 2 unreleased migration(s) with v0.1.0-alpha.20"*) ;; *) fail "the dry run did not name the migrations it would stamp: $out" ;; esac
case $out in *"would add the [0.1.0-alpha.20] section from 6 fragment(s) and the [Unreleased] notes"*"would move 0.1.0-alpha.19 -> 0.1.0-alpha.20"*"would delete changelog.d/2.fixed.md"*"## [0.1.0-alpha.20] - $today"*"- **Seven** is secured."*) ;;
*) fail "the dry run did not print what it would do: $out" ;;
esac
# A failed cargo update puts CHANGELOG.md back and deletes no fragment.
PATH="$tmp/failbin:$PATH" refuses "are as they were and no fragment was deleted" "$prep" v0.1.0-alpha.20
[ "$(state)" = "$before" ] || fail "a failed cargo update left files changed"
# An older tag than the newest release is not given a section.
prep_no "0.1.0-alpha.9 is not newer than 0.1.0-alpha.19" "$prep" v0.1.0-alpha.9
prep_no "0.1.0-alpha.10 is not newer than 0.1.0-alpha.19" "$prep" --dry-run v0.1.0-alpha.10
prep_no "the newest release in CHANGELOG.md is 0.1.0-alpha.19, not 0.1.0-alpha.18" "$prep" v0.1.0-alpha.18
[ "$(state)" = "$before" ] || fail "a prep for an older tag changed files"

prep_ok v0.1.0-alpha.20
case $out in *"added the [0.1.0-alpha.20] section from 6 fragment(s) and the [Unreleased] notes"*"deleted the 6 assembled fragment(s)"*"release-version-check: OK"*) ;;
*) fail "the summary does not name the section and the fragments: $out" ;;
esac
# The documentation step (#2758) follows, and its advisory docs check names
# the README heading the new release leaves stale without failing the prep.
case $out in *"documentation checklist for v0.1.0-alpha.20"*"\"Available in\" heading and release-notes link to name v0.1.0-alpha.20"*"no current release claim for v0.1.0-alpha.20"*"advisory docs-check failed"*) ;;
*) fail "the prep did not end with the documentation checklist and docs check: $out" ;;
esac
# The migration lock: the unreleased lines carry the tag; the others are as they were.
[ "$(cat "$repo/$miglock")" = "$(printf '1 first v0.1.0-alpha.1\n2 second v0.1.0-alpha.19\n3 third v0.1.0-alpha.20\n4 fourth v0.1.0-alpha.20')" ] ||
    fail "the migration lock was not stamped: $(cat "$repo/$miglock")"
case $out in *"$miglock: stamped 2 migration(s) with v0.1.0-alpha.20"*) ;; *) fail "the summary does not name the stamped migrations: $out" ;; esac
# A second prep for the tag finds nothing left to stamp.
before_lock=$(cat "$repo/$miglock")
prep_ok v0.1.0-alpha.20
[ "$(cat "$repo/$miglock")" = "$before_lock" ] || fail "a second prep changed the migration lock"
case $out in *"stamped"*) fail "a second prep stamped migrations again: $out" ;; esac
want=$(
    cat <<EOF
# Changelog

Intro.

## [Unreleased]

## [0.1.0-alpha.20] - $today

A note on upgrading.

### Added
- **Five** is added.

### Changed
- **Three** is changed.
- **Twenty** is changed.

### Fixed
- **An unreleased fix** written by hand.
- **Two** is fixed.
  - **A sub-bullet** under it.
- **Twelve** is fixed.

### Security
- **Seven** is secured.

## [0.1.0-alpha.19] - 2026-11-01

- notes for 0.1.0-alpha.19

## [0.1.0-alpha.18] - 2026-11-01

- notes for 0.1.0-alpha.18
EOF
)
[ "$(cat "$repo/CHANGELOG.md")" = "$want" ] || fail "the assembled CHANGELOG.md is not as expected:
$(diff <(printf '%s\n' "$want") "$repo/CHANGELOG.md" || true)"
[ "$(cd "$repo/changelog.d" && ls -A)" = README.md ] || fail "the prep left fragments, or deleted README.md: $(ls -A "$repo/changelog.d")"
[ "$(voice_version)" = 0.1.0-alpha.20 ] || fail "the prep left the voice version at $(voice_version)"
passes "$check"

# Merging: later fragments join the existing section's subsections, and a
# missing subsection goes in Keep a Changelog order (Changed after Added,
# before Deprecated). The heading is not repeated.
cat >"$repo/CHANGELOG.md" <<EOF
# Changelog

## [Unreleased]

## [0.1.0-alpha.20] - 2026-11-30

Written by hand.

### Added
- **Five** is added.

### Deprecated
- **An old flag** goes away in alpha.22.

### Fixed
- **Two** is fixed.

## [0.1.0-alpha.19] - 2026-11-01

- notes for 0.1.0-alpha.19

## [0.1.0-alpha.18] - 2026-11-01

- notes for 0.1.0-alpha.18
EOF
frag 31.fixed.md "- **Thirty-one** is fixed."
frag 4.changed.md "- **Four** is changed."
frag 30.added.md "- **Thirty** is added."
frag 9.security.md "- **Nine** is secured."
before=$(state)
prep_ok --dry-run v0.1.0-alpha.20
[ "$(state)" = "$before" ] || fail "a dry run of a merge changed files"
prep_ok v0.1.0-alpha.20
want=$(
    cat <<EOF
## [0.1.0-alpha.20] - 2026-11-30

Written by hand.

### Added
- **Five** is added.
- **Thirty** is added.

### Changed
- **Four** is changed.

### Deprecated
- **An old flag** goes away in alpha.22.

### Fixed
- **Two** is fixed.
- **Thirty-one** is fixed.

### Security
- **Nine** is secured.

EOF
)
[ "$(section 0.1.0-alpha.20)" = "$want" ] || fail "the merged section is not as expected:
$(diff <(printf '%s\n' "$want") <(section 0.1.0-alpha.20) || true)"
[ "$(grep -c '^## \[0.1.0-alpha.20\]' "$repo/CHANGELOG.md")" = 1 ] || fail "the merge repeated the section heading"
[ "$(sed -n '/^## \[0.1.0-alpha.19\]/,$p' "$repo/CHANGELOG.md" | wc -l)" = 7 ] || fail "the merge changed the older releases"
[ "$(cd "$repo/changelog.d" && ls -A)" = README.md ] || fail "the merge left fragments: $(ls -A "$repo/changelog.d")"
# Running it again changes nothing.
before=$(state)
prep_ok v0.1.0-alpha.20
[ "$(state)" = "$before" ] || fail "a second prep changed files"

# Custom subsections: a new Keep a Changelog subsection goes after the last
# one ranked below it, so a trailing "### Known issues" stays last; with none
# below, before the first ranked above; with none of the six, before the first
# custom heading. A fragment with CRLF line ends joins with LF ones.
cat >"$repo/CHANGELOG.md" <<EOF
# Changelog

## [Unreleased]

## [0.1.0-alpha.20] - 2026-11-30

### Upgrade notice
- **Back up** first.

### Fixed
- **Two** is fixed.

### Known issues
- **A known issue.**

## [0.1.0-alpha.19] - 2026-11-01

- notes for 0.1.0-alpha.19

## [0.1.0-alpha.18] - 2026-11-01

- notes for 0.1.0-alpha.18
EOF
frag 40.security.md "- **Forty** is secured."
frag 41.added.md "- **Forty-one** is added."
printf -- '- **Forty-two** is changed.\r\n  - **A sub-bullet** under it.\r\n' >"$repo/changelog.d/42.changed.md"
prep_ok v0.1.0-alpha.20
want=$(
    cat <<EOF
## [0.1.0-alpha.20] - 2026-11-30

### Upgrade notice
- **Back up** first.

### Added
- **Forty-one** is added.

### Changed
- **Forty-two** is changed.
  - **A sub-bullet** under it.

### Fixed
- **Two** is fixed.

### Security
- **Forty** is secured.

### Known issues
- **A known issue.**

EOF
)
[ "$(section 0.1.0-alpha.20)" = "$want" ] || fail "the section with custom subsections is not as expected:
$(diff <(printf '%s\n' "$want") <(section 0.1.0-alpha.20) || true)"
! grep -q $'\r' "$repo/CHANGELOG.md" || fail "a CRLF fragment left a carriage return in CHANGELOG.md"
sed -i.bak '/^### Fixed$/,/^$/d; /^### Added$/,/^$/d; /^### Changed$/,/^$/d; /^### Security$/,/^$/d' "$repo/CHANGELOG.md"
rm -f "$repo/CHANGELOG.md.bak"
frag 43.fixed.md "- **Forty-three** is fixed."
prep_ok v0.1.0-alpha.20
[ "$(section 0.1.0-alpha.20 | grep '^###' | tr '\n' '|')" = "### Fixed|### Upgrade notice|### Known issues|" ] ||
    fail "with no Keep a Changelog subsection, ### Fixed did not go before the first custom heading: $(section 0.1.0-alpha.20)"

# [Unreleased] notes alone, with no fragment, make the section; a release is
# newer than its pre-releases, and a pre-release is not newer than its release.
printf '# Changelog\n\n## [Unreleased]\n\n- **A hand-written note.**\n\n## [0.1.0-alpha.20] - 2026-11-30\n\n- old\n' >"$repo/CHANGELOG.md"
prep_ok --dry-run v0.1.0
case $out in *"would add the [0.1.0] section from 0 fragment(s) and the [Unreleased] notes"*"## [0.1.0] - $today"*"- **A hand-written note.**"*) ;;
*) fail "[Unreleased] notes alone did not make the section: $out" ;;
esac
printf '# Changelog\n\n## [Unreleased]\n\n- **A note.**\n\n## [0.1.0] - 2026-11-30\n\n- old\n' >"$repo/CHANGELOG.md"
prep_no "0.1.0-beta.1 is not newer than 0.1.0" "$prep" --dry-run v0.1.0-beta.1
prep_ok --dry-run v0.1.1-alpha.1

# A first release, with no [Unreleased] heading, goes above the first one.
printf '# Changelog\n\nIntro.\n\n## [0.1.0-alpha.18] - 2026-11-01\n\n- old\n' >"$repo/CHANGELOG.md"
frag 1.added.md "- **One** is added."
prep_ok --dry-run v0.1.0-alpha.19
[ "$(sed -n 6,9p <<<"$out" | tr '\n' '|')" = "## [0.1.0-alpha.19] - $today||### Added|- **One** is added.|" ] ||
    fail "the dry run of a section with no [Unreleased] heading printed: $out"
rm "$repo/changelog.d/1.added.md"

# Without cargo the prep cannot run at all: skipped with a line, and a failure
# when CI is set. The check needs no cargo and runs anyway (make release-check).
if ! command -v cargo >/dev/null; then
    [ -z "${CI:-}" ] || fail "cargo is not installed (CI is set, so this is not a skip)"
    echo "release-version-test: skip: cargo is not installed, so release-prep.sh is not tested (scripts/release-version-check.sh still runs)"
    exit 0
fi

repo=$tmp/repo
mkdir -p "$repo/desktop/build" "$repo/internal/server/store"
printf '1 first v0.1.0-alpha.1\n2 second unreleased\n' >"$repo/internal/server/store/migrations.lock"
git ls-files -z voice | tar --null -T - -cf - | tar -xf - -C "$repo"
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

# No CHANGELOG section for the tag, and no notes to make one from: the prep
# says what to add, fails and changes nothing.
refuses "## [0.1.0-alpha.20] - " "$prep" v0.1.0-alpha.20
[ -z "$(git -C "$repo" status --porcelain)" ] || fail "a prep without a CHANGELOG section changed files: $(git -C "$repo" status --porcelain)"

# From here the CHANGELOG has notes under [Unreleased], as between releases.
unreleased="a change not yet released"
changelog 0.1.0-alpha.19 0.1.0-alpha.18 0.1.0-alpha.9
passes "$check"
git -C "$repo" commit -q -am "unreleased notes"

# With the section, a failed cargo update leaves voice/ as it was: the
# version is not moved without the lock.
changelog 0.1.0-alpha.20 0.1.0-alpha.19 0.1.0-alpha.18 0.1.0-alpha.9
mkdir -p "$tmp/fakebin"
printf '#!/bin/sh\necho "error: no matching package (offline)" >&2\nexit 101\n' >"$tmp/fakebin/cargo"
chmod +x "$tmp/fakebin/cargo"
PATH="$tmp/fakebin:$PATH" refuses "are as they were" "$prep" v0.1.0-alpha.20
[ -z "$(git -C "$repo" status --porcelain -- voice)" ] || fail "a failed cargo update left voice/ changed: $(git -C "$repo" status --porcelain -- voice)"
[ -z "$(find "$repo/voice" -maxdepth 1 -name '.Cargo.toml.*')" ] || fail "a failed prep left a temporary file in voice/"

# The previous release must be in compat.json.
refuses "does not list v0.1.0-alpha.19" "$prep" v0.1.0-alpha.20
git -C "$repo" checkout -q -- voice
compat '["v0.1.0-alpha.9", "v0.1.0-alpha.18", "v0.1.0-alpha.19"]'
passes "$prep" v0.1.0-alpha.20
case $out in *"0.1.0-alpha.19 -> 0.1.0-alpha.20"*) ;; *) fail "the summary does not name the bump: $out" ;; esac
[ "$(cat "$repo/internal/server/store/migrations.lock")" = "$(printf '1 first v0.1.0-alpha.1\n2 second v0.1.0-alpha.19')" ] ||
    fail "the real-workspace prep did not stamp the migration lock with the baseline's tag, or restamped it for the next one"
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

# An older release than the CHANGELOG's newest is refused before voice/ moves.
refuses "the newest release in CHANGELOG.md is 0.1.0-alpha.20, not 0.1.0-alpha.19" "$prep" v0.1.0-alpha.19
after=$(git -C "$repo" diff; cat "$repo/CHANGELOG.md" "$repo/desktop/build/compat.json")
[ "$before" = "$after" ] || fail "a prep for an older release changed files"

# A relative RELEASE_CHECK_ROOT is the same root.
(cd "$tmp" && RELEASE_CHECK_ROOT=repo "$prep" v0.1.0-alpha.20 >/dev/null 2>&1) ||
    fail "a relative RELEASE_CHECK_ROOT failed the prep"
(cd "$tmp" && RELEASE_CHECK_ROOT=repo "$check" >/dev/null 2>&1) ||
    fail "a relative RELEASE_CHECK_ROOT failed the check"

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
# An empty entry, or two tags in one entry, is what the app's parser refuses.
compat '["v0.1.0-alpha.18", "v0.1.0-alpha.19", ""]'
refuses "is not {" "$check"
compat '["v0.1.0-alpha.18\nv0.1.0-alpha.19"]'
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
