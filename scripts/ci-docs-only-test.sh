#!/usr/bin/env bash
# Test for scripts/ci-docs-only.sh (issue #1300): the classification table,
# and that every test reading a docs file has that file listed, so a docs
# change it depends on still runs the whole CI workflow. Also checks the
# required check's dependency list against the macOS MF1 design.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
script=./scripts/ci-docs-only.sh
fails=0
fail() { echo "ci-docs-only-test: FAIL: $*"; fails=1; }

# case: expected answer, then the changes as "status:path" ("M:" when no
# status is given), turned into the tab-separated lines git prints.
check() {
    local want=$1; shift
    local got line c
    got=$(for c in "$@"; do
        if [[ $c =~ ^[A-Z][0-9]*: ]]; then line="${c%%:*}"$'\t'"${c#*:}"; else line="M"$'\t'"$c"; fi
        printf '%s\n' "$line"
    done | "$script")
    [ "$got" = "$want" ] || fail "changes [$*] = $got, want $want"
}

check true  docs/design/admin-roles.md
check true  docs/design/admin-roles.md docs/design/delegated-administration.md
check true  README.md CHANGELOG.md
check true  .claude/skills/dogfood-check/SKILL.md
check true  docs/design/browser-ui-polish/after-error-phone.png
check true  .github/ISSUE_TEMPLATE/task.md
check true  web/README.md
check false docs/design/admin-roles.md internal/server/invites.go
check false internal/server/invites.go
check false .github/workflows/ci.yml
check false e2e/reviewpost/testdata/hostile.md
check false testdata/notes.md
check false docs/p3-walkthrough.md
check false docs/design/conch-voice.md
check false docs/design/tui-voice.md
check false docs/deploy.md
check false docs/reports/2026-07-21-principal-review.md
check false docs/design/admin-roles.md docs/p3-walkthrough.md
# Additions are documentation like edits; deletions never are (a test may
# link to the file), and a rename arrives as a deletion plus an addition.
check true  A:docs/design/new-note.md
check false D:docs/design/windows-desktop.md
check false D:docs/design/old.md A:docs/design/new.md
check false D:scripts/foo.sh A:docs/foo.md
check false R100:docs/a.md
check false C:docs/a.md
got=$(printf '' | "$script"); [ "$got" = false ] || fail "no paths = $got, want false"
got=$(printf '\n\n' | "$script"); [ "$got" = false ] || fail "blank lines only = $got, want false"

# Readers: every tracked Go file that names a docs path in a string, and
# every shell test that reads one outside a comment, must be one we know,
# and each known reader's docs must be listed in READ_BY_TESTS. A new
# reader fails here until its docs are added to the script.
# scripts/docs-check-test.sh writes its docs/ paths into a temporary repo
# from its fixtures and reads none of ours, so it adds nothing to READ_BY_TESTS.
# scripts/livekit-pins-check-test.sh does the same (#3412); the check itself
# reads our docs, and CI runs it on docs-only pull requests too.
known_readers="e2e/p3-local/main_test.go
e2e/reviewpost/post_linux_test.go
e2e/reviewpost/run_linux_test.go
internal/server/agent_voice_audit_test.go
internal/server/download.go
pkg/schema/voice_control_test.go
pkg/schema/voice_devices_test.go
scripts/deploy-scripts-test.sh
scripts/docs-check-test.sh
scripts/livekit-pins-check-test.sh"
# shellcheck disable=SC2016 # the backticks are a regex, not an expansion
readers=$( { git grep -lE '["`](\.\./)*docs("|`|/)' -- '*.go' ':!*node_modules*' || true
             git grep -lE '^[^#]*[^A-Za-z0-9_/.-]docs/[A-Za-z0-9_.-]' -- 'scripts/*-test.sh' ':!scripts/ci-docs-only-test.sh' || true; } | sort -u)
if [ "$readers" != "$known_readers" ]; then
    fail "the files that read docs changed. Add the docs a new reader reads to READ_BY_TESTS in $script, then update known_readers here:
$(diff <(echo "$known_readers") <(echo "$readers") || true)"
fi
listed=$("$script" --read-by-tests)
for doc in docs/alpha-tester-guide.md docs/manual.md docs/desktop/linux.md docs/desktop/macos.md docs/desktop/windows.md docs/mobile/android-install.md docs/deploy.md docs/design/conch-voice.md docs/design/tui-voice.md docs/p3-walkthrough.md docs/reports/; do
    grep -qxF "$doc" <<<"$listed" || fail "$doc is read by a test but not in READ_BY_TESTS"
done
while IFS= read -r doc; do
    case $doc in */) [ -d "$doc" ] ;; *) [ -f "$doc" ] ;; esac || fail "READ_BY_TESTS lists $doc, which does not exist"
done <<<"$listed"

# macOS must report independently of the required check on Linux work.
workflow=.github/workflows/ci.yml
grep -qx '  voice-macos:' "$workflow" || fail "the macOS voice job is missing"
check_needs=$(sed -n '/^  check:$/,/^    if:/s/^    needs: //p' "$workflow")
case "$check_needs" in
    *voice-macos*) fail "the required check depends on voice-macos" ;;
    *rust*) ;;
    *) fail "could not find the required check's Rust dependency" ;;
esac

if [ "$fails" -ne 0 ]; then exit 1; fi
echo "ci-docs-only-test: OK"
