#!/usr/bin/env bash
# Tests for scripts/quarantine.sh and scripts/quarantine-check.sh (issue
# #2367): the list's reader, the skip and run patterns built from it, and the
# check's limits (expired, waived, bad entry, closed issue). The lists and the
# tree their tests are looked up in are fixtures in a temporary directory; gh
# is a local stub, so this never contacts GitHub.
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

# The fixture tree: one Go test, one vitest file, one Playwright spec.
tree="$tmp/tree"
mkdir -p "$tree/pkg" "$tree/web/src" "$tree/web/e2e"
printf 'package pkg\n\nimport "testing"\n\nfunc TestStable(t *testing.T) {}\n\nfunc TestOther(t *testing.T) {}\n' >"$tree/pkg/a_test.go"
: >"$tree/web/src/list.test.ts"
: >"$tree/web/e2e/chat.spec.ts"
git -C "$tree" init -q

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
unset QUARANTINE_OFFLINE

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

touch "$tmp/signed-out"
write entry go TestStable 12 2026-11-30
expect_check 0 'issue states not checked (gh is not signed in' 'offline skips the issue check'
rm "$tmp/signed-out"
QUARANTINE_OFFLINE=1 expect_check 0 'issue states not checked (QUARANTINE_OFFLINE=1)' 'QUARANTINE_OFFLINE'

write entry go TestGone 10 2026-11-30
expect_check 1 'no Go test function TestGone' 'go test not in the tree'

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
bad 'unknown suite' 'suite "jest" is not go, vitest or playwright' "$(printf 'quarantine:\n'; entry jest TestStable 10 2026-11-30)"
bad 'no issue' 'entry has no issue' "$(printf 'quarantine:\n  - test: TestStable\n    suite: go\n    since: 2026-11-30\n')"
bad 'issue not a number' 'issue "#10" is not an issue number' "$(printf 'quarantine:\n'; entry go TestStable '"#10"' 2026-11-30)"
bad 'date format' 'since "1 Dec" is not a YYYY-MM-DD date' "$(printf 'quarantine:\n'; entry go TestStable 10 '1 Dec')"
bad 'go subtest' 'is not a top-level test name' "$(printf 'quarantine:\n'; entry go TestStable/sub 10 2026-11-30)"
bad 'vitest without a name' 'is not "web/<file>.test.ts > <name>"' "$(printf 'quarantine:\n'; entry vitest web/src/list.test.ts 10 2026-11-30)"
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

# --- skip and run patterns ---------------------------------------------------

# expect_eq NAME GOT WANT
expect_eq() { [[ $2 == "$3" ]] || fail "$1: got [$2], want [$3]"; }

echo 'quarantine: []' >"$list"
for s in go vitest playwright; do
    expect_eq "empty list, $s skip pattern" "$("$q" skip-regex "$s")" ''
done

# shellcheck disable=SC2016 # $end is a literal dollar in a test name
write eval '
    entry go TestStable 10 2026-11-30
    entry go TestOther 10 2026-11-30
    entry vitest "web/src/list.test.ts > list (wide) > scrolls to \$end" 10 2026-11-30
    entry vitest "web/src/list.test.ts > a.b+c?" 10 2026-11-30
    entry playwright "web/e2e/chat.spec.ts > chat > sends [1/2]" 10 2026-11-30
    entry playwright "web/e2e/sub/voice.spec.ts > joins" 10 2026-11-30'
go_skip=$("$q" skip-regex go)
vitest_skip=$("$q" skip-regex vitest)
pw_skip=$("$q" skip-regex playwright)
expect_eq 'go skip pattern' "$go_skip" '^(TestStable|TestOther)$'
# shellcheck disable=SC2016 # a regular expression, not an expansion
expect_eq 'vitest skip pattern' "$vitest_skip" '^(?!(?:list \(wide\) > scrolls to \$end|a\.b\+c\?)$)'
expect_eq 'playwright skip pattern' "$pw_skip" '(^| )(?:chat\.spec\.ts chat sends \[1\/2\]|sub\/voice\.spec\.ts joins)( @|$)'
expect_eq 'go run pattern' "$("$q" run-regex go TestStable)" '^TestStable$'
expect_eq 'vitest run pattern' "$("$q" run-regex vitest 'web/src/list.test.ts > a.b+c?')" '^a\.b\+c\?$'
expect_eq 'playwright run pattern' "$("$q" run-regex playwright 'web/e2e/chat.spec.ts > chat > sends [1/2]')" '(^| )chat\.spec\.ts chat sends \[1\/2\]( @|$)'

# Go's -skip is RE2; for this pattern (an anchored alternation of names)
# grep -E means the same.
for name in TestStable TestOther; do
    grep -qE "$go_skip" <<<"$name" || fail "go skip pattern misses $name"
done
for name in TestStableX TestOtherStable XTestStable; do
    ! grep -qE "$go_skip" <<<"$name" || fail "go skip pattern matches $name"
done

# The JavaScript patterns, as vitest and Playwright use them: vitest runs a
# test whose full name matches its pattern; Playwright drops a test whose grep
# title (project, file, titles, tags) matches grepInvert.
if command -v node >/dev/null; then
    # shellcheck disable=SC2016 # JavaScript, not shell
    js=$(node -e '
        const [vitest, pw, run] = process.argv.slice(1).map((s) => new RegExp(s));
        const cases = [
            [vitest, "list (wide) > scrolls to $end", false],
            [vitest, "a.b+c?", false],
            [vitest, "list (wide) > scrolls", true],
            [vitest, "abbbc", true],
            [vitest, "x a.b+c?", true],
            [pw, " chromium chat.spec.ts chat sends [1/2]", true],
            [pw, " chromium chat.spec.ts chat sends [1/2] @heavy @voice", true],
            [pw, " firefox sub/voice.spec.ts joins @cross", true],
            [pw, " chromium chat.spec.ts chat sends [1/2] twice", false],
            [pw, " chromium other-chat.spec.ts chat sends [1/2]", false],
            [pw, " chromium voice.spec.ts joins", false],
            [run, " chromium chat.spec.ts chat sends [1/2]", true],
            [run, " chromium chat.spec.ts chat sends [1/2] more", false],
        ];
        const bad = cases.filter(([re, s, want]) => re.test(s) !== want).map(([re, s, want]) => `${re} on "${s}": want ${want}`);
        console.log(bad.join("\n"));
    ' "$vitest_skip" "$pw_skip" "$("$q" run-regex playwright 'web/e2e/chat.spec.ts > chat > sends [1/2]')")
    [[ -z $js ]] || fail "JavaScript patterns:"$'\n'"$js"
else
    fail 'node is not installed (make check needs it for web-check anyway)'
fi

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
