#!/usr/bin/env bash
# Read the CI run and the exact attempt's jobs before the signing approval.
# Keep jq variables literal.
# shellcheck disable=SC2016
set -euo pipefail

: "${GITHUB_RUN_ATTEMPT:?}" "${GITHUB_OUTPUT:?}" "${TAG_COMMIT:?}"
[[ $GITHUB_RUN_ATTEMPT = 1 ]] || { echo 'release evidence refuses re-runs' >&2; exit 1; }
[[ $TAG_COMMIT =~ ^[0-9a-f]{40}$ ]] || { echo 'invalid tag commit' >&2; exit 1; }

repo_api=repos/njdaniel/conch
main=$(gh api "$repo_api/git/ref/heads/main" | "${JQ:-jq}" -er '.object.sha | strings | select(test("^[0-9a-f]{40}$"))')
behind=$(gh api "$repo_api/compare/$TAG_COMMIT...$main" | "${JQ:-jq}" -er '.behind_by | numbers | select(. >= 0 and . == floor)') || {
    echo 'could not tell whether the candidate tag commit is on main' >&2
    exit 1
}

# Which CI run is the evidence (#3388). A commit on main needs main's push run.
# A hotfix commit is not on main: scripts/release-ancestry-guard.sh, run by
# every job this one needs, has proved it is reached from main only through
# pull requests merged into one protected release/** branch. Its evidence is a
# ci.yml run started by hand (workflow_dispatch) on that branch at exactly this
# commit, with the same required jobs. Anything unexpected fails closed.
if (( behind == 0 )); then
    event=push branch=main what='main CI run'
else
    branch=$(gh api "$repo_api/commits/$TAG_COMMIT/pulls" | "${JQ:-jq}" -er --arg sha "$TAG_COMMIT" '
        if type != "array" then error("invalid pull request list") else . end
        | [.[] | select(.merged_at != null and .merge_commit_sha == $sha and
            .base.repo.full_name == "njdaniel/conch" and
            (.base.ref | type == "string" and
                test("^release/[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*\\z")))]
        | if length == 1 then .[0].base.ref
          else error("expected one pull request merged into a release branch") end') || {
        echo 'the candidate tag commit is not on main, nor the merge commit of one pull request into a release branch' >&2
        exit 1
    }
    if ! gh api "$repo_api/branches/$branch" |
        "${JQ:-jq}" -e --arg branch "$branch" '.name == $branch and .protected == true' >/dev/null; then
        echo "the hotfix release branch $branch is not reported as protected" >&2
        exit 1
    fi
    event=workflow_dispatch what="$branch CI run (workflow_dispatch)"
fi

# Query by workflow file, event, branch and SHA, then check the returned
# identity as well. Use the server's total_count and every page, for runs
# and jobs; a truncated response must never make duplicates invisible.
runs_endpoint="$repo_api/actions/workflows/ci.yml/runs?event=$event&branch=$branch&head_sha=$TAG_COMMIT&per_page=100"
jobs='["check","dogfood-check","p2-hardening-check","p3-local-check","web-e2e (1/5)","web-e2e (2/5)","web-e2e (3/5)","web-e2e (4/5)","web-e2e (5/5)","desktop-smoke"]'

pages() {
    local field=$1 endpoint=$2 response
    shift 2
    # Preserve the distinction between a failed API call and invalid results.
    response=$("$@" gh api --paginate --slurp "$endpoint") || return 2
    "${JQ:-jq}" -ce --arg field "$field" '
            if type != "array" or length == 0 or
                any(.[]; (.[$field] | type != "array") or (.total_count | type != "number"))
            then error("invalid CI API pages") else . end
            | [ .[] | .[$field][] ] as $items
            | if all(.[]; .total_count == ($items | length))
                and ($items | all(.[]; (.id | type == "number" and . > 0 and . == floor)))
                and ($items | map(.id) | unique | length) == ($items | length)
              then $items else error("incomplete or duplicate CI API results") end' <<<"$response" || return 1
}

find_run() {
    local runs
    runs=$(pages workflow_runs "$runs_endpoint" "$@") || return
    "${JQ:-jq}" -ce --arg sha "$TAG_COMMIT" --arg event "$event" --arg branch "$branch" --arg what "$what" '
            map(select(.path == ".github/workflows/ci.yml" and .event == $event and
                .head_branch == $branch and .head_sha == $sha))
            | if length > 1 then error("expected exactly one matching " + $what)
              elif length == 0 then {} else
                .[0] | if (.run_attempt | type == "number" and . > 0 and . == floor)
                    then {id, run_attempt, status, conclusion} else error("invalid CI run attempt") end
              end' <<<"$runs" || return 1
}

# Allow a bounded wait for CI to appear and finish. Once seen, pin its run ID
# and attempt even while waiting. A superseding run or attempt requires a new
# candidate; a cancelled or failed run can never open android-sign.
pinned=
run=
deadline=$((SECONDS + 30 * 60))
backoff=5
for ((poll=1; poll<=90; poll++)); do
    remaining=$((deadline - SECONDS))
    if (( remaining <= 0 )); then break; fi
    if run=$(find_run timeout --signal=KILL "${remaining}s"); then
        delay=20
        backoff=5
    else
        status=$?
        if (( status != 2 )); then exit "$status"; fi
        echo "could not query $what (poll $poll)" >&2
        delay=$backoff
        if (( backoff < 20 )); then backoff=$((backoff * 2)); fi
    fi
    if [[ -n $run && $run != '{}' ]]; then
        identity=$("${JQ:-jq}" -c '{id, run_attempt}' <<<"$run")
        if [[ -n $pinned && $pinned != "$identity" ]]; then
            echo "$what was superseded" >&2
            exit 1
        fi
        pinned=$identity
        if [[ $("${JQ:-jq}" -r .status <<<"$run") = completed ]]; then
            break
        fi
    elif [[ $run = '{}' && -n $pinned ]]; then
        echo "pinned $what disappeared" >&2
        exit 1
    fi
    remaining=$((deadline - SECONDS))
    if (( poll == 90 || remaining <= 0 )); then break; fi
    if (( delay > remaining )); then delay=$remaining; fi
    sleep "$delay"
done
if [[ -z $run ]]; then
    echo "could not query $what within the wait bound" >&2
    exit 1
fi
if ! "${JQ:-jq}" -e '.status == "completed" and .conclusion == "success"' <<<"$run" >/dev/null; then
    echo "$what did not complete successfully within the wait bound" >&2
    exit 1
fi
id=$("${JQ:-jq}" -r .id <<<"$run")
attempt=$("${JQ:-jq}" -r .run_attempt <<<"$run")
gate_evidence=$(pages jobs "$repo_api/actions/runs/$id/attempts/$attempt/jobs?per_page=100" |
    "${JQ:-jq}" -ce --arg sha "$TAG_COMMIT" --argjson id "$id" --argjson attempt "$attempt" --argjson names "$jobs" '
        . as $jobs
        | [$names[] as $name | [$jobs[] | select(.name == $name)]
            | if length == 1 and (.[0] | .head_sha == $sha and .run_id == $id and
                .status == "completed" and .conclusion == "success")
              then .[0] | {key: .name, value: {job_id: .id, conclusion}}
              else error("expected one successful CI job named " + $name) end]
        | {commit: $sha, ci: {run_id: $id, run_attempt: $attempt, results: from_entries}}')
if [[ $(find_run) != "$run" ]]; then
    echo "$what changed while reading its jobs" >&2
    exit 1
fi
printf 'evidence=%s\n' "$gate_evidence" >>"$GITHUB_OUTPUT"
