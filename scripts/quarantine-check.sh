#!/usr/bin/env bash
# The flake quarantine's limits (issue #2367; flake policy in
# docs/design/release-engineering/00-design.md §3.3), in `make check` and in
# the release skill's preconditions. It fails when:
#   - an entry of ci/quarantine.yml is malformed (scripts/quarantine.sh), or
#     names a test that is not there (no such Go test function, no such file);
#   - an entry is older than 14 days and has no waiver naming Nick
#     ("waiver: Nick: <why>");
#   - an entry's issue is closed, or cannot be read: fix the test and drop its
#     entry, or reopen the issue.
#
# The issue check needs gh, signed in. Without it (or with
# QUARANTINE_OFFLINE=1) it is skipped, and the output says so; the rest still
# runs. QUARANTINE_TODAY (YYYY-MM-DD) and QUARANTINE_ROOT (the tree the test
# ids are looked up in) are for the tests.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=${QUARANTINE_ROOT:-$(cd "$here/.." && pwd)}
today=${QUARANTINE_TODAY:-$(date -u +%F)}
max_days=14

fails=0
fail() { echo "quarantine-check: FAIL: $*"; fails=1; }

list=$("$here/quarantine.sh" entries) || { echo "quarantine-check: FAIL: ci/quarantine.yml is malformed (above)"; exit 1; }

today_s=$(date -u -d "$today" +%s)

issues_online=1
offline_why=''
if [[ ${QUARANTINE_OFFLINE:-} == 1 ]]; then
    issues_online=0; offline_why='QUARANTINE_OFFLINE=1'
elif ! command -v gh >/dev/null; then
    issues_online=0; offline_why='gh is not installed'
elif ! gh auth status >/dev/null 2>&1; then
    issues_online=0; offline_why='gh is not signed in or GitHub is unreachable'
fi

# The Go test files, listed once: git knows them, so build output and
# node_modules are never searched.
go_tests=''
go_test_files() {
    [[ -n $go_tests ]] || go_tests=$(git -C "$root" ls-files -co --exclude-standard -- '*_test.go')
    printf '%s\n' "$go_tests"
}

n=0
while IFS=$'\t' read -r suite test issue since waiver; do
    [[ -n $suite ]] || continue
    n=$((n + 1))
    what="$suite \"$test\" (#$issue)"

    # since: a real day, not in the future, at most 14 days back unless waived.
    if ! since_s=$(date -u -d "$since" +%s 2>/dev/null) || [[ $(date -u -d "$since" +%F) != "$since" ]]; then
        fail "$what: since \"$since\" is not a real date"
    elif ((since_s > today_s)); then
        fail "$what: since $since is after today ($today)"
    else
        age=$(((today_s - since_s) / 86400))
        if ((age > max_days)); then
            if [[ $waiver =~ ^Nick: ]]; then
                echo "quarantine-check: $what: quarantined $age days, waived (${waiver})"
            else
                fail "$what: quarantined $age days (since $since), over $max_days, and no waiver naming Nick (\"waiver: Nick: <why>\")${waiver:+; the waiver \"$waiver\" does not name him}"
            fi
        fi
    fi

    # The test is still there, so a renamed or deleted one does not sit on the
    # list unnoticed.
    case $suite in
        go)
            # xargs may run grep in several batches and fails when any batch
            # finds nothing, so the answer is grep's output, not its status.
            files=$(go_test_files)
            found=''
            if [[ -n $files ]]; then
                found=$(cd "$root" && { xargs -d '\n' grep -lE "^func $test\(" -- <<<"$files" || true; })
            fi
            [[ -n $found ]] || fail "$what: no Go test function $test in the tree"
            ;;
        vitest | playwright)
            f=${test%% > *}
            [[ -f $root/$f ]] || fail "$what: no file $f"
            ;;
    esac

    if ((issues_online)); then
        if ! state=$(gh issue view "$issue" --json state --jq .state 2>/dev/null </dev/null); then
            fail "$what: cannot read issue #$issue"
        elif [[ $state != OPEN ]]; then
            fail "$what: issue #$issue is $state; fix the test and drop its entry, or reopen the issue"
        fi
    fi
done <<<"$list"

if ((n > 0 && !issues_online)); then
    echo "quarantine-check: NOTE: issue states not checked ($offline_why); the release precondition needs them checked"
fi
if ((fails)); then
    exit 1
fi
echo "quarantine-check: OK ($n quarantined)"
