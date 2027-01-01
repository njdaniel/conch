#!/usr/bin/env bash
# Exercise the CI gate reader against paginated GitHub API stand-ins.
set -euo pipefail

cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export PATH="$work:$PATH" TEST_DIR="$work"
export TAG_COMMIT=0123456789abcdef0123456789abcdef01234567
export GITHUB_OUTPUT="$work/out" GITHUB_RUN_ATTEMPT=1
export TEST_MODE=pass

cat >"$work/gh" <<'STANDIN'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 = api ]] || exit 9
repo=repos/njdaniel/conch
rb=release/conchd/0.1.0-alpha.33
# HOTFIX=1: the tagged commit is a release branch's merge commit, not on main
# (#3388). PR_MODE and BRANCH_MODE shape the pull request and branch answers.
if [[ ${HOTFIX:-} ]]; then
    query="event=workflow_dispatch&branch=$rb" event=workflow_dispatch branch=$rb
else
    query="event=push&branch=main" event=push branch=main
fi
case "$*" in
    "api $repo/git/ref/heads/main")
        "${JQ:-jq}" -n --arg sha "$TAG_COMMIT" '{object:{sha:$sha}}'
        ;;
    "api $repo/compare/$TAG_COMMIT...$TAG_COMMIT")
        if [[ $TEST_MODE = compare-error ]]; then echo 'HTTP 502: Bad Gateway' >&2; exit 1; fi
        if [[ $TEST_MODE = hotfix || ${HOTFIX:-} ]]; then printf '{"behind_by":1}\n'; else printf '{"behind_by":0}\n'; fi
        ;;
    "api $repo/commits/$TAG_COMMIT/pulls")
        if [[ ${PR_MODE:-none} = api-error ]]; then echo 'HTTP 502: Bad Gateway' >&2; exit 1; fi
        "${JQ:-jq}" -n --arg sha "$TAG_COMMIT" --arg rb "$rb" --arg mode "${PR_MODE:-none}" '
            {merged_at: "2026-12-25T20:00:00Z", merge_commit_sha: $sha,
             base: {ref: $rb, repo: {full_name: "njdaniel/conch"}}} as $pr
            | if $mode == "one" then [$pr]
              elif $mode == "two" then [$pr, ($pr | .base.ref = "release/conchd/0.1.0-alpha.32")]
              elif $mode == "unmerged" then [$pr | .merged_at = null]
              elif $mode == "other-commit" then [$pr | .merge_commit_sha = "f" * 40]
              elif $mode == "other-base" then [$pr | .base.ref = "main"]
              elif $mode == "odd-base" then [$pr | .base.ref = "release/x&branch=main"]
              elif $mode == "fork" then [$pr | .base.repo.full_name = "some/fork"]
              elif $mode == "not-array" then {message: "Not Found"}
              else [] end'
        ;;
    "api $repo/branches/$rb")
        case ${BRANCH_MODE:-protected} in
            protected) "${JQ:-jq}" -n --arg rb "$rb" '{name: $rb, protected: true}' ;;
            unprotected) "${JQ:-jq}" -n --arg rb "$rb" '{name: $rb, protected: false}' ;;
            other-name) "${JQ:-jq}" -n '{name: "main", protected: true}' ;;
            *) echo 'HTTP 404: Branch not found' >&2; exit 1 ;;
        esac
        ;;
    "api --paginate --slurp $repo/actions/workflows/ci.yml/runs?$query&head_sha=$TAG_COMMIT&per_page=100")
        ticks=$(wc -l <"$TEST_DIR/ticks")
        if [[ $TEST_MODE = api-unavailable ||
            ( $TEST_MODE = transient || $TEST_MODE = superseded ) && ( $ticks = 1 || $ticks = 2 ) ]]; then
            echo 'HTTP 502: Bad Gateway' >&2
            exit 1
        fi
        "${JQ:-jq}" -n --arg sha "$TAG_COMMIT" --arg mode "$TEST_MODE" --argjson ticks "$ticks" \
            --arg event "$event" --arg branch "$branch" '
            {id: 44, run_attempt: 2, path: ".github/workflows/ci.yml", event: $event, head_branch: $branch,
             head_sha: $sha, status: "completed", conclusion: "success"} as $run
            | if $mode == "wrong-event" then [{total_count: 1, workflow_runs: [($run | .event = "push")]}]
              elif $mode == "wrong-branch" then [{total_count: 1, workflow_runs: [($run | .head_branch = "main")]}]
              elif $mode == "wrong-sha" then [{total_count: 1, workflow_runs: [($run | .head_sha = ("f" * 40))]}]
              elif $mode == "no-match" then [{total_count: 1, workflow_runs: [($run | .path = ".github/workflows/other.yml")]}]
              elif $mode == "cancelled" then [{total_count: 1, workflow_runs: [($run | .conclusion = "cancelled")]}]
              elif $mode == "duplicates" then
                  [{total_count: 2, workflow_runs: [$run]},
                   {total_count: 2, workflow_runs: [($run | .id = 55)]}]
              elif ($mode == "wait" or $mode == "superseded" or $mode == "transient") and $ticks == 0 then
                  [{total_count: 1, workflow_runs: [($run | .status = "in_progress" | .conclusion = null)]}]
              elif $mode == "superseded" then [{total_count: 1, workflow_runs: [($run | .run_attempt = 3)]}]
              else [{total_count: 1, workflow_runs: [$run]}] end'
        ;;
    "api --paginate --slurp $repo/actions/runs/44/attempts/2/jobs?per_page=100")
        "${JQ:-jq}" -n --arg sha "$TAG_COMMIT" --arg mode "$TEST_MODE" '
            ["check","dogfood-check","p2-hardening-check","p3-local-check","desktop-smoke",
              "web-e2e (1/5)","web-e2e (2/5)","web-e2e (3/5)","web-e2e (4/5)","web-e2e (5/5)"]
            | to_entries | map({id: (.key + 100), name: .value, run_id: 44, head_sha: $sha,
              status: "completed", conclusion: "success"})
            | if $mode == "skipped" then .[0].conclusion = "skipped"
              elif $mode == "prefix-shard" then .[9].name = "web-e2e (5/5) other"
              elif $mode == "duplicate-job" then .[9].name = "check"
              elif $mode == "missing-shard" then del(.[9])
              elif $mode == "failed-shard" then .[9].conclusion = "failure"
              elif $mode == "skipped-shard" then .[9].conclusion = "skipped"
              elif $mode == "cancelled-shard" then .[9].conclusion = "cancelled"
              elif $mode == "running-shard" then .[9] |= (.status = "in_progress" | .conclusion = null)
              elif $mode == "three-shards" then del(.[8, 9]) | .[5:] |= map(.name |= sub("/5"; "/3"))
              elif $mode == "job-from-other-run" then .[0].run_id = 55
              else . end
            | length as $n
            | [{total_count: $n, jobs: .[:4]},
               {total_count: $n, jobs: (if $mode == "truncated" then .[4:-1] else .[4:] end)}]'
        ;;
    *) printf 'unexpected GitHub API call: %s\n' "$*" >&2; exit 9 ;;
esac
STANDIN
cat >"$work/sleep" <<'STANDIN'
#!/usr/bin/env bash
printf '%s\n' "$1" >>"$TEST_DIR/ticks"
STANDIN
chmod +x "$work/gh" "$work/sleep"

run_gate() {
    : >"$GITHUB_OUTPUT"
    : >"$work/ticks"
    ./scripts/release-evidence-gates.sh >"$work/log" 2>&1
}

for mode in pass wait transient; do
    TEST_MODE=$mode run_gate || { cat "$work/log" >&2; exit 1; }
    # shellcheck disable=SC2016 # jq variables
    sed -n 's/^evidence=//p' "$GITHUB_OUTPUT" |
        "${JQ:-jq}" -e --arg sha "$TAG_COMMIT" '.commit == $sha and .ci.run_id == 44 and .ci.run_attempt == 2 and
            (.ci.results | length == 10 and all(.[]; .conclusion == "success")) and
            .ci.results["web-e2e (5/5)"].job_id == 109' >/dev/null
    case "$mode" in
        pass) [[ ! -s $work/ticks ]] ;;
        wait) [[ $(cat "$work/ticks") = 20 ]] ;;
        transient) [[ $(cat "$work/ticks") = $'20\n5\n10' ]] ;;
    esac
done
# A hotfix commit with one merged release-branch pull request, a protected
# branch and a successful dispatched run on it gives the same evidence (#3388).
HOTFIX=1 PR_MODE=one TEST_MODE=pass run_gate || { cat "$work/log" >&2; exit 1; }
# shellcheck disable=SC2016 # jq variables
sed -n 's/^evidence=//p' "$GITHUB_OUTPUT" |
    "${JQ:-jq}" -e --arg sha "$TAG_COMMIT" '.commit == $sha and .ci.run_id == 44 and .ci.run_attempt == 2 and
        (.ci.results | length == 10 and all(.[]; .conclusion == "success"))' >/dev/null
# Each hotfix fixture: PR_MODE|BRANCH_MODE|TEST_MODE|the expected refusal.
while IFS='|' read -r pr branch mode expected; do
    if HOTFIX=1 PR_MODE=$pr BRANCH_MODE=$branch TEST_MODE=$mode run_gate || [[ -s $GITHUB_OUTPUT ]] ||
        ! grep -Fq "$expected" "$work/log"; then
        printf 'unexpected result for hotfix %s/%s/%s\n' "$pr" "$branch" "$mode" >&2
        cat "$work/log" >&2
        exit 1
    fi
done <<'FIXTURES'
none|protected|pass|nor the merge commit of one pull request into a release branch
two|protected|pass|nor the merge commit of one pull request into a release branch
unmerged|protected|pass|nor the merge commit of one pull request into a release branch
other-commit|protected|pass|nor the merge commit of one pull request into a release branch
other-base|protected|pass|nor the merge commit of one pull request into a release branch
odd-base|protected|pass|nor the merge commit of one pull request into a release branch
fork|protected|pass|nor the merge commit of one pull request into a release branch
not-array|protected|pass|nor the merge commit of one pull request into a release branch
api-error|protected|pass|nor the merge commit of one pull request into a release branch
one|unprotected|pass|is not reported as protected
one|other-name|pass|is not reported as protected
one|missing|pass|is not reported as protected
one|protected|wrong-event|(workflow_dispatch) did not complete successfully within the wait bound
one|protected|wrong-branch|(workflow_dispatch) did not complete successfully within the wait bound
one|protected|wrong-sha|(workflow_dispatch) did not complete successfully within the wait bound
one|protected|cancelled|did not complete successfully
one|protected|skipped|expected one successful CI job named check
one|protected|duplicates|expected exactly one matching release/conchd/0.1.0-alpha.33 CI run (workflow_dispatch)
FIXTURES
# shellcheck disable=SC2034 # exported fixture variables read by the stand-ins
while IFS='|' read -r mode expected; do
    if TEST_MODE=$mode run_gate || [[ -s $GITHUB_OUTPUT ]] || ! grep -Fq "$expected" "$work/log"; then
        printf 'unexpected result for %s\n' "$mode" >&2
        cat "$work/log" >&2
        exit 1
    fi
    case "$mode" in
        superseded) [[ $(cat "$work/ticks") = $'20\n5\n10' ]] ;;
        api-unavailable) [[ $(wc -l <"$work/ticks") = 89 && $(tail -n 1 "$work/ticks") = 20 ]] ;;
        no-match) [[ $(wc -l <"$work/ticks") = 89 ]] ;;
    esac
done <<'FIXTURES'
hotfix|nor the merge commit of one pull request into a release branch
compare-error|could not tell whether the candidate tag commit is on main
cancelled|did not complete successfully
superseded|main CI run was superseded
duplicates|expected exactly one matching main CI run
truncated|incomplete or duplicate CI API results
skipped|expected one successful CI job named check
duplicate-job|expected one successful CI job named check
prefix-shard|expected one successful CI job named web-e2e (5/5)
missing-shard|expected one successful CI job named web-e2e (5/5)
failed-shard|expected one successful CI job named web-e2e (5/5)
skipped-shard|expected one successful CI job named web-e2e (5/5)
cancelled-shard|expected one successful CI job named web-e2e (5/5)
running-shard|expected one successful CI job named web-e2e (5/5)
three-shards|expected one successful CI job named web-e2e (1/5)
job-from-other-run|expected one successful CI job named check
api-unavailable|could not query main CI run within the wait bound
no-match|within the wait bound
FIXTURES
if GITHUB_RUN_ATTEMPT=2 run_gate || ! grep -Fq 'refuses re-runs' "$work/log"; then
    cat "$work/log" >&2
    exit 1
fi
printf 'release evidence CI gate fixtures passed\n'
