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
if ! gh api "$repo_api/compare/$TAG_COMMIT...$main" | "${JQ:-jq}" -e '.behind_by == 0' >/dev/null; then
    echo 'the candidate tag commit must be on main' >&2
    exit 1
fi

# Query by workflow file, event, branch and SHA, then check the returned
# identity as well. Use the server's total_count and every page, for runs
# and jobs; a truncated response must never make duplicates invisible.
runs_endpoint="$repo_api/actions/workflows/ci.yml/runs?event=push&branch=main&head_sha=$TAG_COMMIT&per_page=100"
jobs='["check","dogfood-check","p2-hardening-check","p3-local-check","web-e2e (1/3)","web-e2e (2/3)","web-e2e (3/3)","desktop-smoke"]'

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
    "${JQ:-jq}" -ce --arg sha "$TAG_COMMIT" '
            map(select(.path == ".github/workflows/ci.yml" and .event == "push" and
                .head_branch == "main" and .head_sha == $sha))
            | if length > 1 then error("expected exactly one matching main CI run")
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
        echo "could not query main CI run (poll $poll)" >&2
        delay=$backoff
        if (( backoff < 20 )); then backoff=$((backoff * 2)); fi
    fi
    if [[ -n $run && $run != '{}' ]]; then
        identity=$("${JQ:-jq}" -c '{id, run_attempt}' <<<"$run")
        if [[ -n $pinned && $pinned != "$identity" ]]; then
            echo 'main CI run was superseded' >&2
            exit 1
        fi
        pinned=$identity
        if [[ $("${JQ:-jq}" -r .status <<<"$run") = completed ]]; then
            break
        fi
    elif [[ $run = '{}' && -n $pinned ]]; then
        echo 'pinned main CI run disappeared' >&2
        exit 1
    fi
    remaining=$((deadline - SECONDS))
    if (( poll == 90 || remaining <= 0 )); then break; fi
    if (( delay > remaining )); then delay=$remaining; fi
    sleep "$delay"
done
if [[ -z $run ]]; then
    echo 'could not query main CI run within the wait bound' >&2
    exit 1
fi
if ! "${JQ:-jq}" -e '.status == "completed" and .conclusion == "success"' <<<"$run" >/dev/null; then
    echo 'main CI run did not complete successfully within the wait bound' >&2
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
    echo 'main CI run changed while reading its jobs' >&2
    exit 1
fi
printf 'evidence=%s\n' "$gate_evidence" >>"$GITHUB_OUTPUT"
