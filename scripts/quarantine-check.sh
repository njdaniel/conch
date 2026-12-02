#!/usr/bin/env bash
# The flake quarantine's limits (issue #2367; flake policy in
# docs/design/release-engineering/00-design.md §3.3), in `make check` and in
# the release skill's preconditions. It fails when:
#   - an entry of ci/quarantine.yml is malformed (scripts/quarantine.sh), or
#     names a test that is not there (no such Go test function, no such file,
#     or no matching full test name in the desktop Vitest list);
#   - an entry is older than 14 days and has no waiver naming Nick
#     ("waiver: Nick: <why>");
#   - an entry's issue is closed, or cannot be read: fix the test and drop its
#     entry, or reopen the issue.
#
# The issue check needs gh, with GH_TOKEN (or GITHUB_TOKEN) set or signed in.
# Under CI (CI set, as GitHub Actions sets it) it fails closed: with entries
# on the list and no usable gh, the check fails, and QUARANTINE_OFFLINE is not
# honoured. Elsewhere, without gh (or with QUARANTINE_OFFLINE=1) the issue
# check is skipped with a warning on stderr and the rest still runs; the
# release precondition needs it run. QUARANTINE_TODAY (YYYY-MM-DD) and
# QUARANTINE_ROOT (the tree the test ids are looked up in) are for the tests.
# Desktop Vitest entries need jq and the dependencies from npm ci in desktop/.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=${QUARANTINE_ROOT:-$(cd "$here/.." && pwd)}
today=${QUARANTINE_TODAY:-$(date -u +%F)}
max_days=14

fails=0
fail() { echo "quarantine-check: FAIL: $*"; fails=1; }

list=$("$here/quarantine.sh" entries) || { echo "quarantine-check: FAIL: ci/quarantine.yml is malformed (above)"; exit 1; }

today_s=$(date -u -d "$today" +%s)

# A token in the environment is used as it is (gh auth status can refuse a
# workflow's token); any failure to read an issue is then a FAIL, not a skip.
issues_online=1
offline_why=''
if [[ -z ${CI:-} && ${QUARANTINE_OFFLINE:-} == 1 ]]; then
    issues_online=0; offline_why='QUARANTINE_OFFLINE=1'
elif ! command -v gh >/dev/null; then
    issues_online=0; offline_why='gh is not installed'
elif [[ -z ${GH_TOKEN:-}${GITHUB_TOKEN:-} ]] && ! gh auth status >/dev/null 2>&1 </dev/null; then
    issues_online=0; offline_why='gh is not signed in, or GitHub is unreachable'
fi

# The Go test files, listed once: git knows them, so build output and
# node_modules are never searched.
go_tests=''
go_listed=0
list_go_tests() {
    ((go_listed)) || { go_tests=$(git -C "$root" ls-files -co --exclude-standard -- '*_test.go'); go_listed=1; }
}

check_desktop_test() {
    local file=${1%% > *} name=${1#* > } what=$2 desktop tests
    local -a collect
    if [[ ! -f $root/$file ]]; then
        fail "$what: no file $file"
        return
    fi
    desktop=$(cd "$root/desktop" && pwd -P)
    if [[ ! -x $desktop/node_modules/.bin/vitest ]]; then
        fail "$what: run npm ci in desktop/ before checking desktop Vitest entries"
        return
    fi
    # Collect unit tests to resolve parameterized and skipped titles. Live tests use
    # Vitest's static parser because their imports require the voice harness.
    if [[ $file == desktop/tests/e2e/* ]]; then
        collect=(node_modules/.bin/vitest list "${file#desktop/}" --config vitest.e2e.config.ts --static-parse --silent --json)
    else
        collect=(node tests/listQuarantineTests.ts "${file#desktop/}")
    fi
    if ! tests=$(cd "$desktop" && unset CONCH_QUARANTINE_DESKTOP_VITEST && "${collect[@]}") || [[ -z $tests ]]; then
        fail "$what: could not list tests in $file"
    elif ! jq -e --arg file "$desktop/${file#desktop/}" --arg name "$name" \
        'any(.[]; .file == $file and .name == $name)' <<<"$tests" >/dev/null; then
        fail "$what: no matching Vitest test in $file"
    fi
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
            list_go_tests
            found=''
            if [[ -n $go_tests ]]; then
                found=$(cd "$root" && { xargs -d '\n' grep -lE "^func $test\(" -- <<<"$go_tests" || true; })
            fi
            [[ -n $found ]] || fail "$what: no Go test function $test in the tree"
            ;;
        desktop-vitest) check_desktop_test "$test" "$what" ;;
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
    if [[ -n ${CI:-} ]]; then
        fail "issue states not checked ($offline_why); under CI this check needs gh and GH_TOKEN"
    else
        {
            echo "quarantine-check: WARNING: ======================================================"
            echo "quarantine-check: WARNING: issue states NOT checked ($offline_why)."
            echo "quarantine-check: WARNING: a closed issue would pass here; CI and the release"
            echo "quarantine-check: WARNING: precondition check them. Sign in to gh to check them now."
            echo "quarantine-check: WARNING: ======================================================"
        } >&2
    fi
fi
if ((fails)); then
    exit 1
fi
echo "quarantine-check: OK ($n quarantined)"
