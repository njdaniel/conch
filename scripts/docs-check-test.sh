#!/usr/bin/env bash
# Offline fixtures for the documentation gate. --external is tested with a
# stand-in curl, so make check never needs network access.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
fixtures=$here/testdata/docs-check
# Restricted worktrees can have a read-only TMPDIR.
tmp=$(mktemp -d 2>/dev/null) || tmp=$(mktemp -d "$here/.docs-check-test.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
repo=$tmp/repo
mkdir -p "$repo"
cp -R "$fixtures/base/." "$repo/"
git init -q "$repo"
git -C "$repo" add -- .

fail() {
    echo "docs-check-test: FAIL: $*" >&2
    exit 1
}

run() {
    out=
    rc=0
    out=$(DOCS_CHECK_ROOT="$repo" "$here/docs-check.sh" "$@" 2>&1) || rc=$?
}

contains() {
    [[ $out == *"$1"* ]] || fail "missing '$1' in output: $out"
}

pass() {
    run "$@"
    [ "$rc" -eq 0 ] || fail "expected pass: $out"
}

reject() {
    run
    [ "$rc" -eq 1 ] || fail "expected a check failure for '$1': $out (exit $rc)"
    contains "$1"
}

check_case() {
    cp "$fixtures/cases/$1.md" "$repo/docs/case.md"
    git -C "$repo" add -- docs/case.md
    shift
    reject "$1"
    for expected in "$@"; do
        contains "$expected"
    done
    rm "$repo/docs/case.md"
}

# Stubs also prove plain check never calls curl, despite the base links.
mkdir "$tmp/bin"
export DOCS_TEST_CURL_LOG=$tmp/curl.log
cat > "$tmp/bin/curl" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$DOCS_TEST_CURL_LOG"
echo "fixture: HEAD unavailable" >&2
exit 22
STUB
chmod +x "$tmp/bin/curl"
export PATH="$tmp/bin:$PATH"
pass
[ ! -e "$DOCS_TEST_CURL_LOG" ] || fail "offline check called curl"
pass --external
contains "external (advisory)"
contains "fixture: HEAD unavailable"
grep -q -- '--head .*--max-time 5' "$DOCS_TEST_CURL_LOG" || fail "external check omitted HEAD or timeout"

# Untracked drafts do not participate in the gate.
cp "$fixtures/cases/broken-link.md" "$repo/docs/case.md"
pass
check_case broken-link "broken relative link '../missing.md'"
check_case stale-claim "stale latest/current claim v0.1.0-alpha.15" \
    "stale latest/current claim v0.1.0-alpha.9" "stale latest/current claim v0.1.0-alpha.20" \
    "stale latest/current claim v0.1.0-alpha.25"
check_case broken-anchor "broken anchor #missing-heading" "broken anchor #missing-here" \
    "broken anchor #a-fake-heading" "broken anchor #L3-6" "broken relative link 'missing.md#L3'"
check_case stale-download "stale release link 'https://github.com/njdaniel/conch/releases/download/v0.1.0-alpha.15/conch.tar.gz'" \
    "stale release link '/releases/tag/v0.1.0-alpha.15'"
check_case stable-latest "stable-only /releases/latest link"

cat "$fixtures/cases/short-alpha-claim.md" >> "$repo/README.md"
reject "stale latest/current claim alpha.15"
contains "stale latest/current claim alpha.20"
cp "$fixtures/base/README.md" "$repo/README.md"
sed -e 's/alpha\.15/alpha.30/g' -e 's/alpha\.20/alpha.30/g' \
    "$fixtures/cases/short-alpha-claim.md" >> "$repo/README.md"
pass
cp "$fixtures/base/README.md" "$repo/README.md"

# The root README must name the newest CHANGELOG release, not merely avoid
# naming an older one.
grep -v 'latest release is' "$fixtures/base/README.md" > "$repo/README.md"
reject "README.md:1: no current release claim for v0.1.0-alpha.30"
printf '\n### Available in v0.1.0-alpha.30\n' >> "$repo/README.md"
pass
grep -v 'latest release is' "$fixtures/base/README.md" > "$repo/README.md"
printf '\n### Available in v0.1.0-alpha.15\n' >> "$repo/README.md"
reject "stale latest/current claim v0.1.0-alpha.15"
contains "no current release claim for v0.1.0-alpha.30"
grep -v 'latest release is' "$fixtures/base/README.md" > "$repo/README.md"
printf '\n<!-- docs-check: historical -->\nAvailable in alpha.30.\n<!-- docs-check: end-historical -->\n' >> "$repo/README.md"
reject "no current release claim for v0.1.0-alpha.30"
cp "$fixtures/base/README.md" "$repo/README.md"

cp "$fixtures/cases/historical.md" "$repo/docs/history.md"
git -C "$repo" add -- docs/history.md
pass
printf '\nThe latest tag is v0.1.0-alpha.15.\n' >> "$repo/docs/history.md"
reject "stale latest/current claim v0.1.0-alpha.15"
cp "$fixtures/cases/historical.md" "$repo/docs/history.md"
printf '\n[Still a broken link](missing.md) <!-- docs-check: historical -->\n' >> "$repo/docs/history.md"
reject "broken relative link 'missing.md'"
rm "$repo/docs/history.md"

# Scan component READMEs and skip archival directories as sources.
mkdir -p "$repo/desktop" "$repo/docs/adr" "$repo/docs/design/mockups" "$repo/docs/reviews"
cp "$fixtures/cases/stale-claim.md" "$repo/desktop/README.md"
git -C "$repo" add -- desktop/README.md
reject "desktop/README.md:1: stale latest/current claim"
for dir in docs/adr docs/design/mockups docs/reviews; do
    cp "$repo/desktop/README.md" "$repo/$dir/README.md"
    git -C "$repo" add -- "$dir/README.md"
done
rm "$repo/desktop/README.md"
pass

cp "$fixtures/cases/platform-mismatch.md" "$repo/README.md"
reject "Linux platform status mismatch; expected technical-preview"
cp "$fixtures/base/README.md" "$repo/README.md"
cp "$fixtures/cases/install-mismatch.md" "$repo/docs/guide.md"
reject "docs/guide.md:3: Linux platform status mismatch; expected technical-preview"
printf '# Conch\n' > "$repo/README.md"
reject "docs/guide.md:3: Linux platform status mismatch; expected technical-preview"
contains "README.md:1: no <!-- platforms-matrix --> marker"
contains "no current release claim for v0.1.0-alpha.30"
cp "$fixtures/base/docs/guide.md" "$repo/docs/guide.md"
printf '# Conch\n\nThe latest release is v0.1.0-alpha.30.\n' > "$repo/README.md"
reject "README.md:1: no <!-- platforms-matrix --> marker"

# The dry-run candidate heading can advance independently of the worktree.
cp "$fixtures/base/README.md" "$repo/README.md"
printf '## [Unreleased]\n\n## [0.1.0-alpha.31] - 2026-12-10\n' > "$tmp/candidate.md"
DOCS_CHECK_CHANGELOG="$tmp/candidate.md" reject "expected v0.1.0-alpha.31"
contains "no current release claim for v0.1.0-alpha.31"
pass

# A hotfix release is alpha.N.M, and the short claims read all of it (#3377).
# hotfix_readme <line>...: the base README moved to alpha.33.1, with these
# lines as its only release claims.
hotfix_readme() {
    sed -e '/latest release is/d' -e 's/alpha\.30/alpha.33.1/g' \
        "$fixtures/base/README.md" > "$repo/README.md"
    printf '\n%s\n' "$@" >> "$repo/README.md"
}
printf '## [0.1.0-alpha.33.1] - 2026-12-25\n' > "$tmp/hotfix.md"
export DOCS_CHECK_CHANGELOG="$tmp/hotfix.md"
hotfix_readme '### Available in alpha.33.1'
pass
hotfix_readme 'See the [alpha.33.1 release notes](/releases).'
pass
hotfix_readme '### Available in alpha.33.1' 'See the [alpha.33 release notes](/releases).'
reject "stale latest/current claim alpha.33;"
[[ $out != *"no current release claim"* ]] || fail "alpha.33.1 not read as current: $out"
# A second hotfix makes the first one stale. The release links move to it;
# the claim stays.
sed 's/alpha\.33\.1/alpha.33.2/' "$tmp/hotfix.md" > "$tmp/hotfix2.md"
hotfix_readme '### Available in alpha.33.1'
sed -i 's/alpha\.33\.1\([/`)]\)/alpha.33.2\1/g' "$repo/README.md"
DOCS_CHECK_CHANGELOG="$tmp/hotfix2.md" reject "stale latest/current claim alpha.33.1;"
unset DOCS_CHECK_CHANGELOG
cp "$fixtures/base/README.md" "$repo/README.md"
echo "docs-check-test: OK"
