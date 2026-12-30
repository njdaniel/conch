#!/usr/bin/env bash
# Test for scripts/ci-same-tree.sh (#3571): made-up Git repositories, and a gh
# stub that answers from files, so nothing here can reach GitHub. Each row of
# the table changes one thing in a push that would reuse its pull request's
# run, and names the reason for the full run that must follow.
# Keep jq variables literal.
# shellcheck disable=SC2016
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
root=$PWD
script=$root/scripts/ci-same-tree.sh
workflow=$root/.github/workflows/ci.yml
jq=${JQ:-jq}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 cases=0
fail() { echo "ci-same-tree-test: FAIL: $*"; fails=1; }

# Git hooks set these; the made-up repositories must not see them.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_PREFIX
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid

# The stub: one answer file per kind of request, compare from the repository's
# own commits. FAIL names the kind that fails every time, FLAKY the kind that
# fails twice. A request the script should not make is an error, and so is
# anything but a read.
mkdir "$tmp/bin"
cat >"$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = api ] || { echo "stub gh: not an api call: $*" >&2; exit 2; }
shift
endpoint=$1; shift
paged=
for a in "$@"; do
    case $a in --paginate | --slurp) paged=1 ;; *) echo "stub gh: option $a" >&2; exit 2 ;; esac
done
r=repos/owner/repo
case $endpoint in
    "$r/compare/$BASE...$HEAD_P") kind=compare ;;
    "$r/commits/$PUSHED/pulls") kind=pulls ;;
    "$r/issues/7/timeline?per_page=100") kind=timeline ;;
    "$r/actions/workflows/ci.yml/runs?event=pull_request&head_sha=$HEAD_P&per_page=100") kind=runs ;;
    "$r/actions/runs/42/attempts/$ATTEMPT/jobs?per_page=100") kind=jobs ;;
    "$r/actions/runs/42") kind=again ;;
    *) echo "stub gh: unexpected endpoint $endpoint" >&2; exit 2 ;;
esac
echo "$kind" >>"$API/calls"
[ "$FAIL" != "$kind" ] || { echo '{"message":"Server Error"}'; exit 1; }
if [ "$FLAKY" = "$kind" ] && [ "$(grep -cx "$kind" "$API/calls")" -lt 3 ]; then exit 1; fi
if [ "$FLAKY" = "empty-$kind" ] && [ "$(grep -cx "$kind" "$API/calls")" -lt 3 ]; then echo '[]'; exit 0; fi
case $kind in timeline | runs | jobs) [ -n "$paged" ] || { echo "stub gh: $kind not paginated" >&2; exit 2; } ;; esac
cat "$API/$kind.json"
STUB
chmod +x "$tmp/bin/gh"

commit() { # commit FILE CONTENT: on the current branch
    mkdir -p "$(dirname "$1")"
    printf '%s\n' "$2" >"$1"
    git add -A && git commit -qm "$1"
}
merge() { git merge -q --no-ff -m merge "$@"; }

# repo SHAPE: a repository checked out at the pushed commit. Sets M, B and P.
repo() {
    local dir=$tmp/repo-$cases file=feature.txt
    git init -q -b main "$dir"
    cd "$dir"
    mkdir -p .github/workflows
    cat >.github/workflows/ci.yml <<'YAML'
name: CI
on: push
jobs:
  # a comment
  changes:
    runs-on: x
  go:
    runs-on: x
  web-e2e:
    runs-on: x
  voice-macos:
    runs-on: x
  desktop-deb:
    runs-on: x
  dogfood-check:
    runs-on: x
  ios-spike:
    runs-on: x
  check:
    runs-on: x
YAML
    commit base.txt 1
    case $1 in changes:*) file=${1#changes:} ;; esac
    git checkout -qb pr
    commit "$file" 1
    git checkout -q main
    commit other.txt 1
    B=$(git rev-parse HEAD)
    case $1 in
        behind) ;;
        behind-same-files) # main's newer commit adds what the pull request has too
            commit "$file" 1
            B=$(git rev-parse HEAD)
            git checkout -q pr && commit other.txt 1 ;;
        *) git checkout -q pr && merge main ;;
    esac
    P=$(git rev-parse pr)
    git checkout -q main
    case $1 in
        direct) commit direct.txt 1 ;;
        squash) git merge -q --squash pr >/dev/null && git commit -qm squash ;;
        fast-forward) git merge -q --ff-only pr ;;
        two-merges)
            merge pr
            git checkout -qb pr2 && commit second.txt 1 && P=$(git rev-parse HEAD)
            git checkout -q main && merge pr2 ;;
        swapped-parents) git reset -q --hard "$(git commit-tree -p "$P" -p "$B" -m merge "$P^{tree}")" ;;
        extra-change) merge pr && echo 2 >sneaked.txt && git add -A && git commit -q --amend -m merge ;;
        octopus)
            git branch -q third "$B~1"
            git reset -q --hard "$(git commit-tree -p "$B" -p "$P" -p "$(git rev-parse third)" -m merge "$P^{tree}")" ;;
        *) merge pr ;;
    esac
    M=$(git rev-parse HEAD)
    if [ "$1" = other-checkout ]; then git checkout -q "$P"; fi
}

# answers: what GitHub says about a good pull request #7 and its run 42.
answers() {
    API=$tmp/api-$cases
    mkdir "$API"
    : >"$API/calls"
    local base ahead behind
    base=$(git merge-base "$B" "$P")
    behind=$(git rev-list --count "$P..$B")
    ahead=$(git rev-list --count "$B..$P")
    "$jq" -n --arg mb "$base" --argjson b "$behind" --argjson a "$ahead" \
        '{status: "?", ahead_by: $a, behind_by: $b, merge_base_commit: {sha: $mb}}' >"$API/compare.json"
    "$jq" -n --arg m "$M" --arg p "$P" '[{number: 7, title: "t", merged_at: "2026-01-02T00:00:00Z", merge_commit_sha: $m,
        base: {ref: "main", repo: {full_name: "owner/repo"}},
        head: {ref: "pr", sha: $p, repo: {full_name: "owner/repo"}}}]' >"$API/pulls.json"
    "$jq" -n --arg p "$P" '[[{event: "committed", sha: "0"}, {event: "labeled", label: {name: "base_ref_changed"}}],
        [{event: "committed", sha: $p}, {event: "merged"}]]' >"$API/timeline.json"
    "$jq" -n --arg p "$P" '{id: 42, path: ".github/workflows/ci.yml", event: "pull_request", head_sha: $p, head_branch: "pr",
        status: "completed", conclusion: "success", run_attempt: 1, display_title: "t",
        repository: {full_name: "owner/repo"}, head_repository: {full_name: "owner/repo"}}' >"$API/again.json"
    "$jq" '[{total_count: 1, workflow_runs: [.]}]' "$API/again.json" >"$API/runs.json"
    "$jq" -n --arg p "$P" '
        [["changes", "success"], ["go", "success"], ["web-e2e (1/2)", "success"], ["web-e2e (2/2)", "success"],
         ["voice-macos", "success"], ["desktop-deb", "skipped"], ["dogfood-check", "skipped"], ["ios-spike", "skipped"], ["check", "success"]]
        | to_entries | map({id: (.key + 1), run_id: 42, run_attempt: 1, head_sha: $p, name: .value[0], status: "completed", conclusion: .value[1]})
        | [{total_count: length, jobs: .[:5]}, {total_count: length, jobs: .[5:]}]' >"$API/jobs.json"
}

# row WANT NAME [SHAPE] [FILE FILTER]... [VAR=VALUE]...
# WANT is "reuse", "reuse: JOBS" for other jobs than the usual, or a part of the reason for the full run. FILE FILTER
# changes one of the API's answers with jq ($p is the pull request's head).
# FAIL=, FLAKY=, EVENT=, REF=, RUN_ATTEMPT=, BEFORE= set what the stub and the
# script see; RAW=FILE leaves an answer that isn't JSON.
row() {
    local want=$1 name=$2 shape=${3:-ok}; shift 2; if [ $# -gt 0 ]; then shift; fi
    local fail_kind='' flaky='' event=push ref=refs/heads/main attempt=1 before='' newest=1 dir out rc=0
    cases=$((cases + 1))
    M='' B='' P='' API=''
    repo "$shape"
    answers
    dir=$API
    while [ $# -gt 0 ]; do
        case $1 in
            FAIL=*) fail_kind=${1#*=} ;;
            FLAKY=*) flaky=${1#*=} ;;
            EVENT=*) event=${1#*=} ;;
            REF=*) ref=${1#*=} ;;
            RUN_ATTEMPT=*) attempt=${1#*=} ;;
            BEFORE=*) before=${1#*=} ;;
            NEWEST=*) newest=${1#*=} ;;
            RAW=*) echo '<html>' >"$API/${1#*=}.json" ;;
            *)
                "$jq" --arg p "$P" "$2" "$API/$1.json" >"$API/new" || fail "$name: bad filter $2"
                mv "$API/new" "$API/$1.json"
                shift ;;
        esac
        shift
    done
    : >"$API/output"
    : >"$API/summary"
    out=$(PATH="$tmp/bin:$PATH" API=$dir PUSHED=$M BASE=$B HEAD_P=$P ATTEMPT=$newest FAIL=$fail_kind FLAKY=$flaky \
        CI_SAME_TREE_RETRY_DELAY=0 GITHUB_REPOSITORY=owner/repo GITHUB_EVENT_NAME=$event GITHUB_REF=$ref \
        GITHUB_RUN_ATTEMPT=$attempt GITHUB_SERVER_URL=https://github.example GITHUB_OUTPUT=$dir/output \
        GITHUB_STEP_SUMMARY=$dir/summary "$script" "$M" "${before:-$B}" 2>&1) || rc=$?
    cd "$root"
    [ "$rc" = 0 ] || { fail "$name: exit $rc: $out"; return; }
    if grep -q 'stub gh: \(unexpected\|not\|option\)' <<<"$out"; then fail "$name: $out"; fi
    if [[ $want == reuse* ]]; then
        [[ $want == *:* ]] || want+=': go voice-macos web-e2e'
        [ "$(cat "$API/output")" = $'run=42\njobs='"${want#reuse: }" ] || fail "$name: want a reuse, output [$(cat "$API/output")]: $out"
        grep -qF "https://github.example/owner/repo/actions/runs/42/attempts/$newest" "$API/summary" ||
            fail "$name: the summary has no link to the run: $(cat "$API/summary")"
        return
    fi
    [ ! -s "$API/output" ] || fail "$name: want a full run, output [$(cat "$API/output")]"
    grep -qF -- "full run: $want" <<<"$out" || fail "$name: want the reason [$want], got: $out"
    grep -qF "Full run: $want" "$API/summary" || fail "$name: the summary doesn't give the reason: $(cat "$API/summary")"
}

row reuse "an up-to-date pull request, merged"
row reuse "the newest attempt passed after a failed one" ok runs '.[0].workflow_runs[0].run_attempt = 3' again '.run_attempt = 3' \
    jobs '.[].jobs[].run_attempt = 3' NEWEST=3
row reuse "an API that fails twice" ok FLAKY=runs
row reuse "a merge that isn't tied to its pull request at first" ok FLAKY=empty-pulls
row "reuse: dogfood-check go voice-macos web-e2e" "a run with dogfood-check" ok jobs '.[1].jobs[] |= (if .name == "dogfood-check" then .conclusion = "success" else . end)'

# The commits.
row "the pushed commit isn't a merge" "a direct push" direct
row "the pushed commit isn't a merge" "a squash" squash
row "the push is more than one merge" "a fast-forward to the pull request's head" fast-forward
row "the push is more than one merge" "two merges at once" two-merges
row "the push is more than one merge" "the parents the wrong way round" swapped-parents
row "the pushed commit isn't a merge of two" "three parents" octopus
row "the merge's files differ" "a merge that adds a change" extra-change
row "the merge's files differ" "a pull request behind main" behind
row "the pull request was not up to date" "behind main, with the same files after the merge" behind-same-files
row "the checkout isn't at the pushed commit" "another checkout" other-checkout
row "the push is more than one merge" "another previous tip" ok BEFORE=1111111111111111111111111111111111111111
row "the push is more than one merge" "a new branch" ok BEFORE=0000000000000000000000000000000000000000
row "the pushed commit or the one before it is unknown" "an unreadable previous tip" ok BEFORE=main
row "the merge changes .github/workflows/ci.yml" "a change of the workflow" changes:.github/workflows/ci.yml
row "the merge changes scripts/ci-same-tree.sh" "a change of this script" changes:scripts/ci-same-tree.sh
row "the merge changes scripts/ci-gate-verdict.sh" "a change of the gate" changes:scripts/ci-gate-verdict.sh
row "the merge changes CHANGELOG.md" "a release's merge" changes:CHANGELOG.md

# This run.
row "this isn't a push to main" "a manual run" ok EVENT=workflow_dispatch
row "this isn't a push to main" "the daily run" ok EVENT=schedule
row "this isn't a push to main" "a pull request" ok EVENT=pull_request
row "this isn't a push to main" "a push to another branch" ok REF=refs/heads/release/x
row "a re-run runs everything" "a re-run" ok RUN_ATTEMPT=2

# The pull request.
not_one="the merge isn't that of one pull request"
row "$not_one" "no pull request" ok pulls '[]'
row "$not_one" "two pull requests" ok pulls '. + .'
row "$not_one" "a fork's pull request" ok pulls '.[0].head.repo.full_name = "fork/repo"'
row "$not_one" "a fork that is gone" ok pulls '.[0].head.repo = null'
row "$not_one" "a pull request into another branch" ok pulls '.[0].base.ref = "release/x"'
row "$not_one" "another merge commit" ok pulls '.[0].merge_commit_sha = $p'
row "$not_one" "another head" ok pulls '.[0].head.sha = "0"'
row "$not_one" "not merged" ok pulls '.[0].merged_at = null'
row "#7 changed its base" "a new base" ok timeline '.[0] += [{event: "base_ref_changed"}]'
row "#7 changed its base" "a base changed by GitHub" ok timeline '.[1] += [{event: "automatic_base_change_succeeded"}]'
row "#7 changed its base" "a base that was force-pushed" ok timeline '.[0] += [{event: "base_ref_force_pushed"}]'
row "#7 changed its base" "a history without the head" ok timeline '.[:1]'
row "#7 changed its base" "a history without events" ok timeline '.[0][0].event = null'

# Its run.
row "the pull request's head has 0 runs" "no run" ok runs '.[0] = {total_count: 0, workflow_runs: []}'
row "the pull request's head has 2 runs" "two runs" ok runs '.[0].workflow_runs += [.[0].workflow_runs[0] | .id = 43] | .[0].total_count = 2'
row "the API did not list the pull request's runs" "a run missing from the answer" ok runs '.[0].total_count = 2'
no_success="the pull request's run did not finish with success"
row "$no_success" "a run still going" ok runs '.[0].workflow_runs[0] |= (.status = "in_progress" | .conclusion = null)'
row "$no_success" "a run waiting" ok runs '.[0].workflow_runs[0] |= (.status = "queued" | .conclusion = null)'
row "$no_success" "a cancelled run" ok runs '.[0].workflow_runs[0].conclusion = "cancelled"'
row "$no_success" "a failed run" ok runs '.[0].workflow_runs[0].conclusion = "failure"'
row "$no_success" "a skipped run" ok runs '.[0].workflow_runs[0].conclusion = "skipped"'
row "$no_success" "a run without an attempt" ok runs 'del(.[0].workflow_runs[0].run_attempt)'
for event in push workflow_dispatch pull_request_target schedule; do
    row "$no_success" "a $event run" ok runs ".[0].workflow_runs[0].event = \"$event\""
done
row "$no_success" "another workflow" ok runs '.[0].workflow_runs[0].path = ".github/workflows/other.yml"'
row "$no_success" "a run of another head" ok runs '.[0].workflow_runs[0].head_sha = "0"'
row "$no_success" "a fork's run" ok runs '.[0].workflow_runs[0].head_repository.full_name = "fork/repo"'
row "$no_success" "another repository's run" ok runs '.[0].workflow_runs[0].repository.full_name = "other/repo"'

# The run's jobs.
result() { printf '.[].jobs[] |= (if .name == "%s" then %s else . end)' "$1" "$2"; }
row "run 42 did not pass these jobs: go (skipped), voice-macos (skipped), web-e2e (skipped)" "a docs-only pull request's light run" ok \
    jobs '.[].jobs[] |= (if (.name | test("^(go|web|voice)")) then .conclusion = "skipped" else . end)'
row "run 42 did not pass these jobs: check (skipped)" "check skipped" ok jobs "$(result check '.conclusion = "skipped"')"
row "run 42 did not pass these jobs: check (failure)" "check failed" ok jobs "$(result check '.conclusion = "failure"')"
row "run 42 did not pass these jobs: check (in_progress)" "check still going" ok jobs "$(result check '.status = "in_progress" | .conclusion = null')"
row "run 42 did not pass these jobs: check (missing)" "check missing" ok jobs '.[1].jobs |= map(select(.name != "check")) | .[].total_count = 8'
row "run 42 did not pass these jobs: go (missing)" "a code job missing" ok jobs '.[0].jobs |= map(select(.name != "go")) | .[].total_count = 8'
row "run 42 did not pass these jobs: web-e2e (cancelled)" "one part of a matrix job" ok jobs "$(result 'web-e2e (2/2)' '.conclusion = "cancelled"')"
row "run 42 did not pass these jobs: voice-macos (failure)" "a job check doesn't wait for" ok jobs "$(result voice-macos '.conclusion = "failure"')"
row "run 42 did not pass these jobs: dogfood-check (failure)" "a job with its own condition failed" ok jobs "$(result dogfood-check '.conclusion = "failure"')"
row "run 42 did not pass these jobs: new-job (skipped)" "an unknown job was skipped" ok jobs "$(result voice-macos '.name = "new-job" | .conclusion = "skipped"') | .[1].jobs += [.[0].jobs[0] | .id = 99 | .name = \"voice-macos\"] | .[].total_count = 10"
row "the jobs of run 42 could not be read" "jobs of another attempt" ok jobs '.[0].jobs[0].run_attempt = 2'
row "the jobs of run 42 could not be read" "jobs of another commit" ok jobs '.[0].jobs[0].head_sha = "0"'
row "the API did not list the jobs of run 42" "a page of jobs missing" ok jobs '.[:1]'
row "run 42 was started again" "a new attempt meanwhile" ok again '.run_attempt = 2 | .status = "in_progress" | .conclusion = null'
row "run 42 was started again" "a new attempt that passed meanwhile" ok again '.run_attempt = 2'

# The API: down, or an answer that can't be read.
row "the API did not compare" "compare fails" ok FAIL=compare
row "the API did not name" "the pull request fails" ok FAIL=pulls
row "the API did not give the history" "the history fails" ok FAIL=timeline
row "the API did not list the pull request's runs" "the runs fail" ok FAIL=runs
row "the API did not list the jobs" "the jobs fail" ok FAIL=jobs
row "the API did not give run 42 again" "the second look fails" ok FAIL=again
row "the pull request was not up to date" "compare isn't JSON" ok RAW=compare
row "$not_one" "the pull request isn't JSON" ok RAW=pulls
row "#7 changed its base" "the history isn't JSON" ok RAW=timeline
row "the API did not list the pull request's runs" "the runs aren't JSON" ok RAW=runs
row "the API did not list the jobs" "the jobs aren't JSON" ok RAW=jobs
row "run 42 was started again" "the second look isn't JSON" ok RAW=again

# The workflow. A pull request may skip only the jobs named in OWN_CONDITION
# without costing main a full run: every other job of ci.yml, but changes and
# check, has the one condition on changes' code, and none of those named has.
own=$(sed -n "s/^OWN_CONDITION='\(.*\)'$/\1/p" "$script" | "$jq" -r '.[]' | sort)
other=$(awk '
    /^jobs:/ { on = 1; next }
    on && /^  [A-Za-z0-9_-]+:/ { job = $1; sub(/:.*/, "", job); print job > "/dev/stderr" }
    on && $0 == "    if: ${{ !cancelled() && needs.changes.outputs.code != \047false\047 }}" { print job }
' "$workflow" 2>"$tmp/all" | sort)
want=$(printf '%s\n' "$own" "$other" changes check | sort)
[ "$want" = "$(sort "$tmp/all")" ] ||
    fail "ci.yml's jobs, but changes and check, should be either in OWN_CONDITION or have the condition on code: $(diff <(echo "$want") <(sort "$tmp/all"))"

# The changes job runs main's copy of the script, as its last step, with
# nothing but read rights, and only on a push to main.
changes=$(sed -n '/^  changes:$/,/^  [a-z-]*:$/p' "$workflow" | sed '$d')
grep -qF 'git show HEAD^1:scripts/ci-same-tree.sh' <<<"$changes" || fail "the changes job doesn't run main's copy of the script"
grep -q '^ *bash "$RUNNER_TEMP/ci-same-tree.sh" "$GITHUB_SHA" "$BEFORE" ||' <<<"$changes" || fail "the changes job doesn't outlive the script's failure"
[ "$(grep '^        id: ' <<<"$changes" | tail -n 1)" = '        id: same-tree' ] || fail "same-tree isn't the last step of changes"
[ "$(sed -n '/^    permissions:/,/^    outputs:/p' <<<"$changes" | grep -c ': read')" = 3 ] || fail "the changes job's rights changed"
if grep -q ': write' <<<"$changes"; then fail "the changes job has a write right"; fi
grep -qF "if: github.event_name == 'push' && github.ref == 'refs/heads/main'" <<<"$changes" || fail "same-tree isn't only for a push to main"

[ "$fails" = 0 ] || exit 1
echo "ci-same-tree-test: OK ($cases cases)"
