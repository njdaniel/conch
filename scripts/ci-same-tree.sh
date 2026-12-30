#!/usr/bin/env bash
# Was the commit just pushed to main tested already, by its pull request's own
# CI run (issue #3571)? CI's changes job asks on a push to main. If the answer
# is yes, the code jobs are skipped and the run names the run it reuses.
#
# Usage: ci-same-tree.sh PUSHED BEFORE
#   PUSHED, BEFORE  github.sha and github.event.before. The checkout is at
#                   PUSHED and holds its two parents (fetch-depth 2).
#   Reads GITHUB_REPOSITORY, GITHUB_EVENT_NAME, GITHUB_REF, GITHUB_RUN_ATTEMPT
#   and, through gh, the API with read rights (contents, actions, pull
#   requests).
# Output, in GITHUB_OUTPUT and only when everything below is proven:
#   run=ID          the pull request's run that is reused
#   jobs=NAME ...   the jobs that passed in it (a matrix job by its key).
#                   scripts/ci-gate-verdict.sh accepts no other skip.
# In every other case, an error included, it writes no output and CI runs in
# full. It always says why, on stdout and in the run's summary, and exits 0.
#
# What is proven. M is the pushed commit, B the tip of main before it, P the
# pull request's head.
#   1. M is one merge commit with the parents B and P, and M and P have the
#      same tree.
#   2. B is an ancestor of P, and the pull request was never against another
#      base, nor was its base force-pushed. A pull_request run tests a merge
#      of P with main's tip at that time. That tip is B or older, so it is an
#      ancestor of P too, and such a merge has exactly P's tree. So the run
#      tested P's files, which are M's. (That main's protection asks for an
#      up-to-date branch is a setting, not a proof, and isn't used.)
#   3. P has exactly one pull_request run of ci.yml in this repository. Two
#      could belong to two pull requests, with different bases.
#   4. In its newest attempt that run succeeded, check succeeded, and so did
#      every other job of the workflow but those in OWN_CONDITION. A job that
#      was skipped (a docs-only pull request's light run), failed or is still
#      going means a full run. This covers the jobs check doesn't wait for.
#
# Why there is no gap when main's runs are cancelled or skipped: the proof is
# about all the files of M, not about what M changed. The run did every code
# job on the whole tree, whatever happened to the runs of B and of the commits
# before it, so nothing here leans on them. A burst of merges stays as it was:
# a commit whose pending run is cancelled has no result of its own on main,
# and the newest tip is decided by itself. The jobs that do compare with an
# earlier commit are not skipped here (desktop-deb-touched takes main's newest
# successful run as its base, the spikes github.event.before) or compared with
# B or an older tip in the pull request's run (schema-compat).
#
# These always run in full:
#   - a re-run of all jobs (a run attempt above 1): how to ask for a full run
#     of a commit on main and keep it as that commit's push run;
#   - a merge that changes ALWAYS_FULL: the files that make this decision, and
#     CHANGELOG.md, which only a release's pull request changes. A release's
#     evidence is main's push run with the jobs in it
#     (scripts/release-evidence-gates.sh), so its commit gets one.
#
# It decides on commits, events and results that git and GitHub report, never
# on text a pull request controls (title, branch name, labels). CI runs the
# copy of this script on main before the push, as with ci-docs-only.sh.
# Tested by scripts/ci-same-tree-test.sh.
# Keep jq variables literal.
# shellcheck disable=SC2016
set -euo pipefail

WORKFLOW=.github/workflows/ci.yml
ALWAYS_FULL=("$WORKFLOW" scripts/ci-same-tree.sh scripts/ci-gate-verdict.sh CHANGELOG.md)
# Jobs with a condition of their own, which main decides for itself: a
# pull request may skip them. A job that isn't here must have passed.
OWN_CONDITION='["ci-image-build","ios-spike","android-spike","desktop-deb-touched","desktop-deb","dogfood-check"]'

jq=${JQ:-jq}
retry_delay=${CI_SAME_TREE_RETRY_DELAY:-5}

summary() {
    if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then printf '%s\n' "$1" >>"$GITHUB_STEP_SUMMARY" || true; fi
}
full() {
    printf 'ci-same-tree: full run: %s\n' "$1"
    summary "Full run: $1."
    exit 0
}

# api ENDPOINT [OPTION...]: the answer as one JSON document, in three tries.
api() {
    local try out
    for try in 1 2 3; do
        if out=$(timeout --signal=KILL 60s gh api "$@"); then
            printf '%s\n' "$out"
            return 0
        fi
        if [ "$try" -lt 3 ]; then sleep "$retry_delay"; fi
    done
    return 1
}
# listed FIELD ENDPOINT: every item of a paginated answer with a total_count,
# as one array. An answer that is cut short is an error.
listed() {
    local pages
    pages=$(api "$2" --paginate --slurp) || return 1
    "$jq" -ce --arg f "$1" '
        if type == "array" and length > 0 then . else error("no pages") end
        | [.[] | .[$f] | if type == "array" then .[] else error("bad page") end] as $items
        | if all(.[]; .total_count == ($items | length)) and
              ($items | map(.id) | all(type == "number") and (unique | length) == ($items | length))
          then $items else error("incomplete answer") end' <<<"$pages"
}

M=${1:-}
B=${2:-}
repo=${GITHUB_REPOSITORY:-}
sha='^[0-9a-f]{40}$'
[[ $M =~ $sha && $B =~ $sha ]] || full "the pushed commit or the one before it is unknown"
[[ $repo =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]] || full "the repository is unknown"
[[ ${GITHUB_EVENT_NAME:-} == push && ${GITHUB_REF:-} == refs/heads/main ]] || full "this isn't a push to main"
[[ ${GITHUB_RUN_ATTEMPT:-} == 1 ]] || full "a re-run runs everything"

# 1. The commits, from git.
line=$(git rev-list --parents -n 1 HEAD) || full "git could not read the pushed commit"
read -r -a ids <<<"$line"
[ "${ids[0]:-}" = "$M" ] || full "the checkout isn't at the pushed commit"
[ "${#ids[@]}" = 3 ] || full "the pushed commit isn't a merge of two parents"
[ "${ids[1]}" = "$B" ] || full "the push is more than one merge onto the previous tip of main"
P=${ids[2]}
tree_m=$(git rev-parse --verify -q "$M^{tree}") || full "git could not read the pushed files"
tree_p=$(git rev-parse --verify -q "$P^{tree}") || full "git could not read the pull request's files"
[ "$tree_m" = "$tree_p" ] || full "the merge's files differ from the pull request's"
changed=$(git diff --name-only --no-renames "$B" "$M" -- "${ALWAYS_FULL[@]}") || full "git could not compare with the previous tip"
[ -z "$changed" ] || full "the merge changes ${changed//$'\n'/, }"

# 2. P was up to date with main, and its pull request was only ever against it.
answer=$(api "repos/$repo/compare/$B...$P") || full "the API did not compare the pull request with main"
"$jq" -e --arg b "$B" '.behind_by == 0 and .merge_base_commit.sha == $b' <<<"$answer" >/dev/null ||
    full "the pull request was not up to date with main"

# Right after a merge the commit may not be tied to its pull request yet.
for try in 1 2 3; do
    prs=$(api "repos/$repo/commits/$M/pulls") || full "the API did not name the merge's pull request"
    [ "$("$jq" -r 'if type == "array" then length else "bad" end' <<<"$prs")" = 0 ] || break
    if [ "$try" -lt 3 ]; then sleep "$retry_delay"; fi
done
number=$("$jq" -er --arg m "$M" --arg p "$P" --arg repo "$repo" '
    if type == "array" and length == 1 then .[0] else error("not one pull request") end
    | select(.merged_at != null and .merge_commit_sha == $m and .head.sha == $p and
        .base.ref == "main" and .base.repo.full_name == $repo and .head.repo.full_name == $repo)
    | .number | select(type == "number" and . > 0 and . == floor)' <<<"$prs") ||
    full "the merge isn't that of one pull request from a branch of this repository into main"

timeline=$(api "repos/$repo/issues/$number/timeline?per_page=100" --paginate --slurp) ||
    full "the API did not give the history of #$number"
"$jq" -e --arg p "$P" '
    [.[] | if type == "array" then .[] else error("bad page") end
         | if (.event | type) == "string" then . else error("bad event") end] as $events
    | any($events[]; .event == "committed" and .sha == $p) and
      (any($events[]; .event | test("^(automatic_)?base_")) | not)' <<<"$timeline" >/dev/null ||
    full "#$number changed its base, or its history is incomplete"

# 3. The one run of P.
of_p='(.path == $w and .event == "pull_request" and .head_sha == $p and
    .repository.full_name == $repo and .head_repository.full_name == $repo)'
passed='(.status == "completed" and .conclusion == "success" and
    (.run_attempt | type == "number" and . > 0 and . == floor))'
run_args=(--arg w "$WORKFLOW" --arg p "$P" --arg repo "$repo")
runs=$(listed workflow_runs "repos/$repo/actions/workflows/ci.yml/runs?event=pull_request&head_sha=$P&per_page=100") ||
    full "the API did not list the pull request's runs"
[ "$("$jq" length <<<"$runs")" = 1 ] || full "the pull request's head has $("$jq" length <<<"$runs") runs, not one"
run=$("$jq" -ce "${run_args[@]}" ".[0] | select($of_p and $passed) | {id, run_attempt}" <<<"$runs") ||
    full "the pull request's run did not finish with success"
id=$("$jq" -r .id <<<"$run")
attempt=$("$jq" -r .run_attempt <<<"$run")

# 4. Its jobs, in the newest attempt. Every job of the workflow must be in the
# answer; P has the same workflow file as M.
jobs=$(listed jobs "repos/$repo/actions/runs/$id/attempts/$attempt/jobs?per_page=100") ||
    full "the API did not list the jobs of run $id"
keys=$(git show "$M:$WORKFLOW" | awk '/^jobs:/ { on = 1; next } on && /^  [A-Za-z0-9_-]+:/ { sub(/:.*/, ""); print $1 }' |
    "$jq" -Rsc 'split("\n") | map(select(. != ""))') || full "the workflow's jobs could not be read"
bad=$("$jq" -r --argjson run "$run" --arg p "$P" --argjson own "$OWN_CONDITION" --argjson keys "$keys" '
    def key: .name | sub(" \\(.*$"; "");
    . as $jobs
    | [($keys - [$jobs[] | key])[] | "\(.) (missing)"] +
      [$jobs[]
        | if .run_id == $run.id and .run_attempt == $run.run_attempt and .head_sha == $p then . else error("a job of another run") end
        | if .status == "completed" and .conclusion == "success" then empty
          elif .status == "completed" and .conclusion == "skipped" and (key as $k | $own | index($k) != null) then empty
          else "\(key) (\(.conclusion // .status))" end]
    | if ($keys | index("check") == null) then . + ["check (not in the workflow)"] else . end
    | unique | join(", ")' <<<"$jobs") || full "the jobs of run $id could not be read"
[ -z "$bad" ] || full "run $id did not pass these jobs: $bad"
names=$("$jq" -er '
    def key: .name | sub(" \\(.*$"; "");
    ([.[] | select(.conclusion != "success") | key]) as $not
    | [.[] | key] | unique - $not - ["changes", "check"]
    | if length > 0 and all(test("^[A-Za-z0-9_-]+$")) then join(" ") else error("bad job names") end' <<<"$jobs") ||
    full "the jobs of run $id could not be read"

# Someone may have started it again while its jobs were read.
again=$(api "repos/$repo/actions/runs/$id") || full "the API did not give run $id again"
again=$("$jq" -ce "${run_args[@]}" "select($of_p and $passed) | {id, run_attempt}" <<<"$again") || again=
[ "$again" = "$run" ] || full "run $id was started again"

url="${GITHUB_SERVER_URL:-https://github.com}/$repo/actions/runs/$id/attempts/$attempt"
printf 'ci-same-tree: reusing run %s (attempt %s) of #%s, which tested the same files (tree %s)\n%s\n' \
    "$id" "$attempt" "$number" "$tree_m" "$url"
summary "Reused run: [run $id]($url) of #$number tested exactly these files (tree \`$tree_m\`), so the code jobs it passed are skipped here. For a full run, choose **Re-run all jobs**."
if [ -n "${GITHUB_OUTPUT:-}" ]; then printf 'run=%s\njobs=%s\n' "$id" "$names" >>"$GITHUB_OUTPUT"; fi
