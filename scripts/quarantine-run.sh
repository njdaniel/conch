#!/usr/bin/env bash
# The nightly quarantined run (issue #2367): runs each supported test on the
# flake quarantine list, ci/quarantine.yml, on its own, and prints a markdown
# table of results. .github/workflows/quarantine.yml runs it; it gates nothing.
# Exit status 1 when any listed test failed, was not found or did not run.
#
#   quarantine-run.sh [SUITE...]   only these suites (go, vitest, desktop-vitest,
#                                  playwright); all of them by default
#
# Run from the repository root with the toolchains in place: Go for go;
# web/node_modules for vitest and playwright; desktop/node_modules for
# desktop-vitest; and for playwright the pinned Chromium and what `make web-e2e`
# needs. Only desktop/tests/unit entries run here: desktop e2e needs the live
# desktop-voice-check harness. Those entries are reported as not run and fail
# this job. The regular desktop-voice-check job reports its quarantine skips.
# The gating jobs' skip variables (CONCH_QUARANTINE_VITEST,
# CONCH_QUARANTINE_DESKTOP_VITEST, CONCH_QUARANTINE_PLAYWRIGHT) must not be set
# here: they would skip the very tests this runs, so this unsets them.
# Each test's output goes to $QUARANTINE_LOGS (default quarantine-logs/ in
# the repository; a relative path is taken from the current directory), and a
# Playwright entry's traces to its own N-playwright-results/ there, since each
# Playwright run empties its output directory. QUARANTINE_ROOT (the tree to run
# in) is for the tests.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=${QUARANTINE_ROOT:-$(cd "$here/.." && pwd)}
logs=${QUARANTINE_LOGS:-$root/quarantine-logs}
mkdir -p "$logs"
logs=$(cd "$logs" && pwd)
cd "$root"
unset CONCH_QUARANTINE_VITEST CONCH_QUARANTINE_DESKTOP_VITEST CONCH_QUARANTINE_PLAYWRIGHT

suites=("$@")
[[ ${#suites[@]} -gt 0 ]] || suites=(go vitest desktop-vitest playwright)
for s in "${suites[@]}"; do
    case $s in go | vitest | desktop-vitest | playwright) ;; *) echo "quarantine-run: unknown suite $s" >&2; exit 2 ;; esac
done
wanted() { local s; for s in "${suites[@]}"; do [[ $s == "$1" ]] && return 0; done; return 1; }

list=$("$here/quarantine.sh" entries)

rows=''
failed=0
n=0
while IFS=$'\t' read -r suite test issue since _; do
    if [[ -z $suite ]] || ! wanted "$suite"; then continue; fi
    n=$((n + 1))
    pattern=$("$here/quarantine.sh" run-regex "$suite" "$test")
    log="$logs/$n-$suite.log"
    result=fail
    case $suite in
        go)
            # Only the packages that declare the test: compiling every package
            # for one test would be most of the run.
            pkgs=$(git ls-files -co --exclude-standard -- '*_test.go' | xargs -d '\n' grep -lE "^func $test\(" -- 2>/dev/null | xargs -r -n1 dirname | sort -u | sed 's|^|./|' || true)
            if [[ -z $pkgs ]]; then
                result='not found'
                echo "no Go package declares $test" >"$log"
            else
                # shellcheck disable=SC2086 # one package per word
                if go test -race -count=1 -v -run "$pattern" $pkgs >"$log" 2>&1; then
                    result='not found'
                    if grep -q "^--- PASS: $test " "$log"; then result=pass; fi
                fi
            fi
            ;;
        vitest)
            file=${test%% > *}
            json="$logs/$n-vitest.json"
            if (cd web && npx vitest run "${file#web/}" -t "$pattern" --reporter=default --reporter=json --outputFile.json="$json") >"$log" 2>&1; then
                passed=$(jq -r '.numPassedTests' "$json" 2>/dev/null || echo 0)
                result='not found'
                if [[ $passed -gt 0 ]]; then result=pass; fi
            fi
            ;;
        desktop-vitest)
            file=${test%% > *}
            json="$logs/$n-desktop-vitest.json"
            if [[ $file == desktop/tests/e2e/* ]]; then
                result='not run'
                echo 'not run here: desktop e2e needs the live desktop-voice-check harness, which reports the quarantine skip' >"$log"
            elif (cd desktop && npx vitest run "${file#desktop/}" -t "$pattern" --reporter=default --reporter=json --outputFile.json="$json") >"$log" 2>&1; then
                passed=$(jq -r '.numPassedTests' "$json" 2>/dev/null || echo 0)
                result='not found'
                if [[ $passed -gt 0 ]]; then result=pass; fi
            fi
            ;;
        playwright)
            # Without --pass-with-no-tests, a title that matches nothing fails.
            if (cd web && npx playwright test --grep "$pattern" --output "$logs/$n-playwright-results") >"$log" 2>&1; then
                result=pass
            elif grep -q 'No tests found' "$log"; then
                result='not found'
            fi
            ;;
    esac
    [[ $result == pass ]] || failed=1
    echo "quarantine-run: $suite $test: $result (log $log)" >&2
    rows+="| $suite | \`${test//|/\\|}\` | #$issue | $since | $result |"$'\n'
done <<<"$list"

echo "## Quarantined tests, $(date -u +%F)"
echo
if ((n == 0)); then
    echo "Nothing is quarantined (ci/quarantine.yml)."
    exit 0
fi
echo 'Each test on ci/quarantine.yml runs on its own. Desktop e2e entries need the live desktop-voice-check harness and make this run fail with a “not run” result. The regular desktop-voice-check job reports its quarantine skips. A test that passes here night after night is a candidate to leave the list. A test that fails is still flaky or broken (see its issue).'
echo
echo "| Suite | Test | Issue | Since | Result |"
echo "|---|---|---|---|---|"
printf '%s' "$rows"
exit "$failed"
