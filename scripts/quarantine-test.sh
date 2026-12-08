#!/usr/bin/env bash
# Tests for the flake quarantine's scripts (issue #2367): quarantine.sh (the
# list's reader, and the skip and run patterns built from it),
# quarantine-check.sh (expired, waived, bad entry, closed issue, and failing
# closed under CI), quarantine-run.sh and flake-report.sh. The lists and the
# tree their tests are looked up in are fixtures in a temporary directory; gh,
# go, Vitest and npx are local stubs, so this never contacts GitHub or runs a test.
set -euo pipefail
source_root=$(cd "$(dirname "$0")/.." && pwd)
q="$source_root/scripts/quarantine.sh"
check="$source_root/scripts/quarantine-check.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0
fail() { echo "quarantine-test: FAIL: $*"; fails=1; }

if command -v shellcheck >/dev/null; then
    shellcheck "$q" "$check" "$source_root/scripts/quarantine-run.sh" "$source_root/scripts/flake-report.sh" "$0" || fail shellcheck
else
    fail 'shellcheck is not installed'
fi

# The fixture tree: one Go test, one web vitest file, one desktop vitest file,
# one desktop e2e file and one Playwright spec.
tree="$tmp/tree"
mkdir -p "$tree/pkg" "$tree/web/src" "$tree/web/e2e" "$tree/desktop/tests/unit" "$tree/desktop/tests/e2e"
printf 'package pkg\n\nimport "testing"\n\nfunc TestStable(t *testing.T) {}\n\nfunc TestOther(t *testing.T) {}\n' >"$tree/pkg/a_test.go"
: >"$tree/web/src/list.test.ts"
: >"$tree/desktop/tests/unit/list.test.ts"
: >"$tree/desktop/tests/e2e/voice-live.test.ts"
: >"$tree/web/e2e/chat.spec.ts"
git -C "$tree" init -q

mkdir -p "$tree/desktop/node_modules/.bin"
cat >"$tree/desktop/tests/listQuarantineTests.ts" <<'STUB'
import { realpathSync } from 'node:fs';

if (process.env.CONCH_QUARANTINE_DESKTOP_VITEST || process.argv[2] !== 'tests/unit/list.test.ts') {
  throw new Error('unexpected unit collection');
}
const file = realpathSync(process.argv[2]);
console.log(JSON.stringify([
  { file, name: 'list > scrolls' },
  { file, name: 'list > scrolls on Windows' },
  { file: `${file}.other`, name: 'list > scrolls slowly' },
]));
STUB
cat >"$tree/desktop/node_modules/.bin/vitest" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ -z ${CONCH_QUARANTINE_DESKTOP_VITEST:-} && $1 == list && $3 == --config && $6 == --silent && $7 == --json && $# == 7 ]]
case "$4 $5 $2" in
    'vitest.e2e.config.ts --static-parse tests/e2e/voice-live.test.ts')
        name='voice > nested > hangs up both helpers' ;;
    *) echo "vitest stub: unexpected: $*" >&2; exit 1 ;;
esac
jq -n --arg file "$(pwd -P)/$2" --arg name "$name" \
    '[{file: $file, name: $name}, {file: ($file + ".other"), name: "list > scrolls slowly"}]'
STUB
chmod +x "$tree/desktop/node_modules/.bin/vitest"

# gh: issue states from $tmp/issues ("NUMBER STATE" per line); an issue not
# listed fails as a missing one would; $tmp/signed-out makes auth status fail.
mkdir -p "$tmp/bin"
cat >"$tmp/bin/gh" <<'EOF'
#!/usr/bin/env bash
case "$1 $2" in
    "auth status") [[ ! -e $GH_STUB/signed-out ]] ;;
    "issue view")
        state=$(awk -v n="$3" '$1 == n { print $2 }' "$GH_STUB/issues")
        [[ -n $state ]] || { echo "could not resolve to an issue" >&2; exit 1; }
        echo "$state" ;;
    *) echo "gh stub: unexpected: $*" >&2; exit 1 ;;
esac
EOF
chmod +x "$tmp/bin/gh"
printf '10 OPEN\n11 OPEN\n12 CLOSED\n' >"$tmp/issues"
export GH_STUB=$tmp PATH="$tmp/bin:$PATH" QUARANTINE_ROOT=$tree QUARANTINE_TODAY=2026-12-01
# The check behaves differently under CI and with a token in the environment;
# each case below sets what it needs. (CI runs this with both set.)
unset QUARANTINE_OFFLINE CI GH_TOKEN GITHUB_TOKEN

list="$tmp/quarantine.yml"
export QUARANTINE_FILE=$list

# entry SUITE TEST ISSUE SINCE [WAIVER]: one entry in the file's format.
entry() {
    printf '  - test: "%s"\n    suite: %s\n    issue: %s\n    since: %s\n' "$2" "$1" "$3" "$4"
    [[ -z ${5:-} ]] || printf '    waiver: "%s"\n' "$5"
}
write() { { echo "# fixture"; echo "quarantine:"; "$@"; } >"$list"; }

# expect_check WANT_RC WANT_TEXT NAME: run the check and match its output.
expect_check() {
    local want=$1 text=$2 name=$3 out rc=0
    out=$("$check" 2>&1) || rc=$?
    if [[ $rc != "$want" ]]; then
        fail "$name: exit $rc, want $want; output:"$'\n'"$out"
    elif [[ $out != *"$text"* ]]; then
        fail "$name: output lacks \"$text\":"$'\n'"$out"
    fi
}

# --- the check ---------------------------------------------------------------

echo 'quarantine: []' >"$list"
expect_check 0 'OK (0 quarantined)' 'empty list'

write entry go TestStable 10 2026-11-30
expect_check 0 'OK (1 quarantined)' 'fresh go entry'

write entry desktop-vitest 'desktop/tests/unit/list.test.ts > list > scrolls' 10 2026-11-30
CONCH_QUARANTINE_DESKTOP_VITEST=x expect_check 0 'OK (1 quarantined)' 'fresh desktop-vitest entry'

write entry desktop-vitest 'desktop/tests/unit/list.test.ts > list > scrolls on Windows' 10 2026-11-30
expect_check 0 'OK (1 quarantined)' 'desktop Windows-only title exists in collected tests'

write entry desktop-vitest 'desktop/tests/unit/list.test.ts > list > scrolls on Windows again' 10 2026-11-30
expect_check 1 'no matching Vitest test' 'desktop Windows-only title does not exist'

write entry desktop-vitest 'desktop/tests/unit/list.test.ts > list > scrolls slowly' 10 2026-11-30
expect_check 1 'no matching Vitest test' 'desktop unit title exists in a different file'

write entry desktop-vitest 'desktop/tests/e2e/voice-live.test.ts > voice > nested > hangs up both helpers' 10 2026-11-30
expect_check 0 'OK (1 quarantined)' 'desktop e2e full title exists'

write entry desktop-vitest 'desktop/tests/e2e/voice-live.test.ts > voice > nested > hangs up both callers' 10 2026-11-30
expect_check 1 'no matching Vitest test' 'desktop e2e test title was misspelled'

write entry desktop-vitest 'desktop/tests/e2e/voice-live.test.ts > voice > hangs up both helpers' 10 2026-11-30
expect_check 1 'no matching Vitest test' 'desktop e2e title omits a describe'

write entry go TestStable 10 2026-11-17
expect_check 0 'OK (1 quarantined)' 'exactly 14 days'

write entry go TestStable 10 2026-11-16
expect_check 1 'quarantined 15 days (since 2026-11-16), over 14, and no waiver naming Nick' 'expired, no waiver'

write entry vitest 'web/src/list.test.ts > list > scrolls' 10 2026-10-01 'Nick: upstream jsdom bug, review 2026-12-15'
expect_check 0 'waived (Nick: upstream jsdom bug' 'expired, waived by Nick'

write entry playwright 'web/e2e/chat.spec.ts > chat > sends' 10 2026-10-01 'Fable: will fix soon'
expect_check 1 'does not name him' 'expired, waiver names someone else'

write entry go TestStable 12 2026-11-30
expect_check 1 'issue #12 is CLOSED' 'closed issue'

write entry go TestStable 99 2026-11-30
expect_check 1 'cannot read issue #99' 'missing issue'

# Locally, no usable gh skips the issue check, loudly; under CI it fails.
touch "$tmp/signed-out"
write entry go TestStable 12 2026-11-30
expect_check 0 'issue states NOT checked (gh is not signed in' 'locally, signed out skips the issue check'
CI=true expect_check 1 'under CI this check needs gh and GH_TOKEN' 'under CI, signed out fails'
# A token in the environment is used without asking auth status.
CI=true GH_TOKEN=fixture expect_check 1 'issue #12 is CLOSED' 'under CI, with a token, the issue is read'
rm "$tmp/signed-out"
QUARANTINE_OFFLINE=1 expect_check 0 'issue states NOT checked (QUARANTINE_OFFLINE=1)' 'QUARANTINE_OFFLINE'
CI=true QUARANTINE_OFFLINE=1 expect_check 1 'issue #12 is CLOSED' 'under CI, QUARANTINE_OFFLINE is not honoured'
# An empty list needs no gh, under CI too.
echo 'quarantine: []' >"$list"
touch "$tmp/signed-out"
CI=true expect_check 0 'OK (0 quarantined)' 'under CI, an empty list needs no gh'
rm "$tmp/signed-out"

write entry go TestGone 10 2026-11-30
expect_check 1 'no Go test function TestGone' 'go test not in the tree'

write entry desktop-vitest 'desktop/tests/unit/gone.test.ts > list > scrolls' 10 2026-11-30
expect_check 1 'no file desktop/tests/unit/gone.test.ts' 'desktop vitest file not in the tree'

write entry playwright 'web/e2e/gone.spec.ts > x' 10 2026-11-30
expect_check 1 'no file web/e2e/gone.spec.ts' 'spec file not in the tree'

write entry go TestStable 10 2026-02-30
expect_check 1 'since "2026-02-30" is not a real date' 'impossible date'

write entry go TestStable 10 2026-12-02
expect_check 1 'is after today' 'future date'

# Several entries: each is judged on its own, and all failures are named.
write eval 'entry go TestStable 10 2026-11-30; entry go TestOther 12 2026-01-01'
expect_check 1 'issue #12 is CLOSED' 'two entries, one bad'

# --- bad entries: the reader refuses them, naming the line -------------------

# bad NAME WANT_TEXT FILE_CONTENT
bad() {
    local name=$1 text=$2 out rc=0
    printf '%s\n' "$3" >"$list"
    out=$("$check" 2>&1) || rc=$?
    if [[ $rc != 1 ]]; then
        fail "bad entry, $name: exit $rc, want 1; output:"$'\n'"$out"
    elif [[ $out != *"$text"* || $out != *'malformed'* ]]; then
        fail "bad entry, $name: output lacks \"$text\":"$'\n'"$out"
    fi
}
bad 'unknown suite' 'suite "jest" is not go, vitest, desktop-vitest or playwright' "$(printf 'quarantine:\n'; entry jest TestStable 10 2026-11-30)"
bad 'no issue' 'entry has no issue' "$(printf 'quarantine:\n  - test: TestStable\n    suite: go\n    since: 2026-11-30\n')"
bad 'issue not a number' 'issue "#10" is not an issue number' "$(printf 'quarantine:\n'; entry go TestStable '"#10"' 2026-11-30)"
bad 'date format' 'since "1 Dec" is not a YYYY-MM-DD date' "$(printf 'quarantine:\n'; entry go TestStable 10 '1 Dec')"
bad 'go subtest' 'is not a top-level test name' "$(printf 'quarantine:\n'; entry go TestStable/sub 10 2026-11-30)"
bad 'vitest without a name' 'is not "web/<file>.test.ts > <name>"' "$(printf 'quarantine:\n'; entry vitest web/src/list.test.ts 10 2026-11-30)"
desktop_id_error='must use "desktop/tests/unit/<file>.test.ts > <name>" or "desktop/tests/e2e/<file>.test.ts > <name>"'
bad 'desktop vitest without a name' "$desktop_id_error" "$(printf 'quarantine:\n'; entry desktop-vitest desktop/tests/unit/list.test.ts 10 2026-11-30)"
bad 'desktop vitest integration test' "$desktop_id_error" "$(printf 'quarantine:\n'; entry desktop-vitest 'desktop/tests/integration/voice.test.ts > joins' 10 2026-11-30)"
bad 'desktop vitest path escapes unit' "$desktop_id_error" "$(printf 'quarantine:\n'; entry desktop-vitest 'desktop/tests/unit/../integration/voice.test.ts > joins' 10 2026-11-30)"
bad 'playwright outside e2e' 'is not "web/e2e/<file>.spec.ts > <title>"' "$(printf 'quarantine:\n'; entry playwright 'web/src/a.spec.ts > x' 10 2026-11-30)"
bad 'unknown field' 'unknown field "owner"' "$(printf 'quarantine:\n'; entry go TestStable 10 2026-11-30; printf '    owner: me\n')"
bad 'field twice' 'field "issue" given twice' "$(printf 'quarantine:\n'; entry go TestStable 10 2026-11-30; printf '    issue: 11\n')"
bad 'listed twice' 'is listed twice' "$(printf 'quarantine:\n'; entry go TestStable 10 2026-11-30; entry go TestStable 11 2026-11-30)"
bad 'waiver without a reason' 'is not "who: why"' "$(printf 'quarantine:\n'; entry go TestStable 10 2026-11-30 Nick)"
bad 'tab' 'tab character' "$(printf 'quarantine:\n'; entry go TestStable 10 2026-11-30; printf '    waiver:\t"Nick: x"\n')"
bad 'stray quote' 'must end with its quote' "$(printf 'quarantine:\n  - test: "TestStable\n    suite: go\n    issue: 10\n    since: 2026-11-30\n')"
bad 'misindented field' 'indented two spaces past the dash' "$(printf 'quarantine:\n  - test: TestStable\n      suite: go\n')"
bad 'no header' 'expected "quarantine:"' "$(entry go TestStable 10 2026-11-30)"
bad 'header, no entries' 'write "quarantine: []"' 'quarantine:'
bad 'entries after []' 'nothing may follow' "$(printf 'quarantine: []\n'; entry go TestStable 10 2026-11-30)"

# The checked-in list parses (it starts empty, with a commented example).
QUARANTINE_FILE="$source_root/ci/quarantine.yml" "$q" entries >/dev/null || fail 'ci/quarantine.yml does not parse'

# A malformed list fails the gating jobs' step too: skip exits non-zero and
# prints nothing, for every suite.
printf 'quarantine:\n  - test: TestStable\n    suite: jest\n' >"$list"
for s in go vitest desktop-vitest playwright; do
    rc=0
    out=$("$q" skip "$s" 2>/dev/null) || rc=$?
    [[ $rc != 0 && -z $out ]] || fail "malformed list, skip $s: exit $rc, output [$out]"
done

# --- skip and run patterns ---------------------------------------------------

# expect_eq NAME GOT WANT
expect_eq() { [[ $2 == "$3" ]] || fail "$1: got [$2], want [$3]"; }

echo 'quarantine: []' >"$list"
for s in go vitest desktop-vitest playwright; do
    expect_eq "empty list, skip $s" "$("$q" skip "$s")" ''
done

# shellcheck disable=SC2016 # $end is a literal dollar in a test name
write eval '
    entry go TestStable 10 2026-11-30
    entry go TestOther 10 2026-11-30
    entry vitest "web/src/list.test.ts > list (wide) > scrolls to \$end" 10 2026-11-30
    entry vitest "web/src/list.test.ts > a.b+c?" 10 2026-11-30
    entry desktop-vitest "desktop/tests/unit/list.test.ts > list > scrolls" 10 2026-11-30
    entry playwright "web/e2e/chat.spec.ts > chat > sends [1/2]" 10 2026-11-30
    entry playwright "web/e2e/sub/voice.spec.ts > joins" 10 2026-11-30'
go_skip=$("$q" skip go)
pw_skip=$("$q" skip playwright)
pw_run=$("$q" run-regex playwright 'web/e2e/chat.spec.ts > chat > sends [1/2]')
expect_eq 'go skip pattern' "$go_skip" '^(TestStable|TestOther)$'
# shellcheck disable=SC2016 # a literal dollar in a test name
expect_eq 'vitest skip ids' "$("$q" skip vitest)" 'src/list.test.ts > list (wide) > scrolls to $end
src/list.test.ts > a.b+c?'
expect_eq 'desktop-vitest skip ids' "$("$q" skip desktop-vitest)" 'tests/unit/list.test.ts > list > scrolls'
sed 's/$/\r/' "$list" >"$tmp/quarantine-crlf.yml"
expect_eq 'desktop-vitest skip ids from CRLF' "$(QUARANTINE_FILE="$tmp/quarantine-crlf.yml" bash "$q" skip desktop-vitest)" 'tests/unit/list.test.ts > list > scrolls'
T='(?: @[^ ]+)*'
expect_eq 'playwright skip pattern' "$pw_skip" "^ ?[^ ]+$T (?:chat\\.spec\\.ts$T chat$T sends \\[1\\/2\\]$T|sub\\/voice\\.spec\\.ts$T joins$T)\$"
expect_eq 'go run pattern' "$("$q" run-regex go TestStable)" '^TestStable$'
expect_eq 'vitest run pattern' "$("$q" run-regex vitest 'web/src/list.test.ts > a.b+c?')" '^a\.b\+c\?$'
expect_eq 'desktop-vitest run pattern' "$("$q" run-regex desktop-vitest 'desktop/tests/unit/list.test.ts > list > scrolls')" '^list > scrolls$'
expect_eq 'playwright run pattern' "$pw_run" "^ ?[^ ]+$T (?:chat\\.spec\\.ts$T chat$T sends \\[1\\/2\\]$T)\$"

# Go's -skip is RE2; for this pattern (an anchored alternation of names)
# grep -E means the same.
for name in TestStable TestOther; do
    grep -qE "$go_skip" <<<"$name" || fail "go skip pattern misses $name"
done
for name in TestStableX TestOtherStable XTestStable; do
    ! grep -qE "$go_skip" <<<"$name" || fail "go skip pattern matches $name"
done

# The Playwright patterns against grep titles as Playwright 1.61 builds them
# (TestCase._grepTitleWithTags): the root's empty title, the project, the file
# relative to web/e2e, the describe titles and the test title, each followed by
# its option tags, joined by spaces. grepInvert drops a test whose title
# matches. A tag written into a title is part of the title.
if command -v node >/dev/null; then
    # shellcheck disable=SC2016 # JavaScript, not shell
    js=$(node -e '
        const [pw, run] = process.argv.slice(1).map((s) => new RegExp(s));
        const cases = [
            [pw, " chromium chat.spec.ts chat sends [1/2]", true],
            [pw, "chromium chat.spec.ts chat sends [1/2]", true],
            [pw, " chromium chat.spec.ts chat sends [1/2] @heavy @voice", true],
            [pw, " chromium chat.spec.ts chat @voice sends [1/2]", true],
            [pw, " chromium chat.spec.ts @suite chat sends [1/2] @heavy", true],
            [pw, " webkit @proj chat.spec.ts chat sends [1/2]", true],
            [pw, " firefox sub/voice.spec.ts joins @cross", true],
            [pw, " chromium chat.spec.ts chat sends [1/2] @alice in #general", false],
            [pw, " chromium chat.spec.ts chat sends [1/2] twice", false],
            [pw, " chromium chat.spec.ts chat sends [1/2] twice @heavy", false],
            [pw, " chromium chat.spec.ts sends [1/2]", false],
            [pw, " chromium chat.spec.ts outer chat sends [1/2]", false],
            [pw, " chromium other-chat.spec.ts chat sends [1/2]", false],
            [pw, " chromium x/chat.spec.ts chat sends [1/2]", false],
            [pw, " chromium voice.spec.ts joins", false],
            [pw, " chromium sub/voice.spec.ts joins late", false],
            [run, " chromium chat.spec.ts chat sends [1/2] @heavy", true],
            [run, " chromium chat.spec.ts chat sends [1/2] @alice in #general", false],
            [run, " firefox sub/voice.spec.ts joins", false],
        ];
        const bad = cases.filter(([re, s, want]) => re.test(s) !== want).map(([re, s, want]) => `${re} on "${s}": want ${want}`);
        console.log(bad.join("\n"));
    ' "$pw_skip" "$pw_run")
    [[ -z $js ]] || fail "Playwright patterns:"$'\n'"$js"
else
    fail 'node is not installed (make check needs it for web-check anyway)'
fi

# --- the nightly run, over stubbed go and npx --------------------------------

# Seven entries: a Go test that passes, one that fails, one no package
# declares, web and desktop unit tests that pass, a desktop e2e entry the
# nightly does not run, and a Playwright test that fails. The stubs refuse to
# run with the gating jobs' skip variables set, and record where Playwright was
# told to write. QUARANTINE_LOGS is relative, from $tmp.
rb="$tmp/runbin"
mkdir -p "$rb"
cat >"$rb/go" <<'STUB'
#!/usr/bin/env bash
[[ -z ${CONCH_QUARANTINE_VITEST:-}${CONCH_QUARANTINE_DESKTOP_VITEST:-}${CONCH_QUARANTINE_PLAYWRIGHT:-} ]] || exit 3
while [[ $# -gt 0 && $1 != -run ]]; do shift; done
case $2 in
    '^TestStable$') echo '--- PASS: TestStable (0.00s)' ;;
    *) echo "--- FAIL: ${2:1:-1} (0.00s)"; exit 1 ;;
esac
STUB
cat >"$rb/npx" <<'STUB'
#!/usr/bin/env bash
[[ -z ${CONCH_QUARANTINE_VITEST:-}${CONCH_QUARANTINE_DESKTOP_VITEST:-}${CONCH_QUARANTINE_PLAYWRIGHT:-} ]] || exit 3
case $1 in
    vitest)
        for a in "$@"; do [[ $a != --outputFile.json=* ]] || echo '{"numPassedTests":1,"numFailedTests":0}' >"${a#*=}"; done ;;
    playwright)
        while [[ $# -gt 0 && $1 != --output ]]; do shift; done
        echo "$2" >>"$RUN_STUB/pw-output"
        echo '1 failed'; exit 1 ;;
esac
STUB
chmod +x "$rb/go" "$rb/npx"
write eval '
    entry go TestStable 10 2026-11-30
    entry go TestOther 10 2026-11-30
    entry go TestGone 10 2026-11-30
    entry vitest "web/src/list.test.ts > list > scrolls" 10 2026-11-30
    entry desktop-vitest "desktop/tests/unit/list.test.ts > list > scrolls" 10 2026-11-30
    entry desktop-vitest "desktop/tests/e2e/voice-live.test.ts > voice > joins" 10 2026-11-30
    entry playwright "web/e2e/chat.spec.ts > chat > sends" 11 2026-11-29'
rc=0
run_out=$(cd "$tmp" && RUN_STUB=$tmp PATH="$rb:$PATH" CONCH_QUARANTINE_VITEST=x CONCH_QUARANTINE_DESKTOP_VITEST=x CONCH_QUARANTINE_PLAYWRIGHT=y \
    QUARANTINE_LOGS=logs "$source_root/scripts/quarantine-run.sh" 2>/dev/null) || rc=$?
[[ $rc == 1 ]] || fail "quarantine-run: exit $rc, want 1"
# shellcheck disable=SC2016 # markdown backquotes, not command substitution
for row in '| go | `TestStable` | #10 | 2026-11-30 | pass |' \
    '| go | `TestOther` | #10 | 2026-11-30 | fail |' \
    '| go | `TestGone` | #10 | 2026-11-30 | not found |' \
    '| vitest | `web/src/list.test.ts > list > scrolls` | #10 | 2026-11-30 | pass |' \
    '| desktop-vitest | `desktop/tests/unit/list.test.ts > list > scrolls` | #10 | 2026-11-30 | pass |' \
    '| desktop-vitest | `desktop/tests/e2e/voice-live.test.ts > voice > joins` | #10 | 2026-11-30 | not run |' \
    '| playwright | `web/e2e/chat.spec.ts > chat > sends` | #11 | 2026-11-29 | fail |'; do
    [[ $run_out == *"$row"* ]] || fail "quarantine-run: no row [$row] in:"$'\n'"$run_out"
done
[[ -f $tmp/logs/4-vitest.json ]] || fail 'quarantine-run: the vitest report is not under the absolute QUARANTINE_LOGS'
[[ -f $tmp/logs/5-desktop-vitest.json ]] || fail 'quarantine-run: the desktop vitest report is not under the absolute QUARANTINE_LOGS'
expect_eq 'quarantine-run: playwright output directory' "$(cat "$tmp/pw-output" 2>/dev/null)" "$tmp/logs/7-playwright-results"

# Run the same pipefail pipeline as the nightly workflow with only an unrun entry.
write entry desktop-vitest 'desktop/tests/e2e/voice-live.test.ts > voice > joins' 10 2026-11-30
rc=0
QUARANTINE_LOGS="$tmp/e2e-logs" "$source_root/scripts/quarantine-run.sh" 2>"$tmp/e2e-stderr" | tee "$tmp/summary" >/dev/null || rc=$?
expect_eq 'quarantine-run: nightly status with only an unrun desktop e2e entry' "$rc" 1
grep -Fq 'voice > joins` | #10 | 2026-11-30 | not run |' "$tmp/summary" || fail 'quarantine-run: summary lacks the unrun desktop e2e entry'
grep -Fq 'needs the live desktop-voice-check harness' "$tmp/e2e-logs/1-desktop-vitest.log" || fail 'quarantine-run: missing the reason the desktop e2e entry did not run'

# --- the flake report, over a stubbed gh -------------------------------------

# Three runs: 101 passed one job and failed another; 102 failed both on its
# first attempt and was re-run, which passed one of them (a flake); 103 is
# still running and is left out. The stub answers run list and the jobs API.
fr="$tmp/fr"
mkdir -p "$fr/bin"
echo '[{"databaseId":101,"attempt":1,"status":"completed","conclusion":"failure"},
      {"databaseId":102,"attempt":2,"status":"completed","conclusion":"failure"},
      {"databaseId":103,"attempt":1,"status":"in_progress","conclusion":""}]' >"$fr/runs.json"
jobs_json() { printf '{"jobs":[%s]}\n' "$1"; }
jobs_json '{"name":"build","conclusion":"success"},{"name":"web-e2e (1/3)","conclusion":"failure"},{"name":"lint","conclusion":"skipped"}' >"$fr/101-1"
jobs_json '{"name":"build","conclusion":"failure"},{"name":"web-e2e (1/3)","conclusion":"timed_out"}' >"$fr/102-1"
jobs_json '{"name":"build","conclusion":"success"},{"name":"web-e2e (1/3)","conclusion":"failure"}' >"$fr/102-2"
cat >"$fr/bin/gh" <<'STUB'
#!/usr/bin/env bash
case "$1 $2" in
    "run list")
        [[ " $* " == *" --workflow ci.yml "* && " $* " == *" --branch main "* ]] || { echo "gh stub: run list args: $*" >&2; exit 1; }
        cat "$FR/runs.json" ;;
    "api --paginate")
        [[ $3 =~ /runs/([0-9]+)/attempts/([0-9]+)/jobs ]] || exit 1
        cat "$FR/${BASH_REMATCH[1]}-${BASH_REMATCH[2]}" ;;
    *) echo "gh stub: unexpected: $*" >&2; exit 1 ;;
esac
STUB
chmod +x "$fr/bin/gh"
report=$(FR=$fr PATH="$fr/bin:$PATH" "$source_root/scripts/flake-report.sh") || fail "flake-report failed: $report"
want='| web-e2e (1/3) | 2 | 2 | 100.0% | 0 |
| build | 2 | 1 | 50.0% | 1 |
| **all jobs** | 4 | 3 | 75.0% | 1 |'
[[ $report == *"$want" ]] || fail "flake-report table:"$'\n'"$report"
[[ $report == *'2 completed runs, 1 of them re-run.'* ]] || fail "flake-report summary line:"$'\n'"$report"

if ((fails)); then
    exit 1
fi
echo "quarantine-test: OK"
