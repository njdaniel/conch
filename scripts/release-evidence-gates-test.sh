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
case "$*" in
    "api $repo/git/ref/heads/main")
        "${JQ:-jq}" -n --arg sha "$TAG_COMMIT" '{object:{sha:$sha}}'
        ;;
    "api $repo/compare/$TAG_COMMIT...$TAG_COMMIT")
        if [[ $TEST_MODE = hotfix ]]; then printf '{"behind_by":1}\n'; else printf '{"behind_by":0}\n'; fi
        ;;
    "api --paginate --slurp $repo/actions/workflows/ci.yml/runs?event=push&branch=main&head_sha=$TAG_COMMIT&per_page=100")
        ticks=$(wc -l <"$TEST_DIR/ticks")
        if [[ $TEST_MODE = api-unavailable ||
            ( $TEST_MODE = transient || $TEST_MODE = superseded ) && ( $ticks = 1 || $ticks = 2 ) ]]; then
            echo 'HTTP 502: Bad Gateway' >&2
            exit 1
        fi
        "${JQ:-jq}" -n --arg sha "$TAG_COMMIT" --arg mode "$TEST_MODE" --argjson ticks "$ticks" '
            {id: 44, run_attempt: 2, path: ".github/workflows/ci.yml", event: "push", head_branch: "main",
             head_sha: $sha, status: "completed", conclusion: "success"} as $run
            | if $mode == "no-match" then [{total_count: 1, workflow_runs: [($run | .path = ".github/workflows/other.yml")]}]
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
              "web-e2e (1/3)","web-e2e (2/3)","web-e2e (3/3)"]
            | to_entries | map({id: (.key + 100), name: .value, run_id: 44, head_sha: $sha,
              status: "completed", conclusion: "success"})
            | if $mode == "skipped" then .[0].conclusion = "skipped"
              elif $mode == "prefix-shard" then .[7].name = "web-e2e (3/3) other"
              elif $mode == "duplicate-job" then .[7].name = "check"
              elif $mode == "job-from-other-run" then .[0].run_id = 55
              else . end
            | [{total_count: 8, jobs: .[:4]},
               {total_count: 8, jobs: (if $mode == "truncated" then .[4:7] else .[4:] end)}]'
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
            (.ci.results | length == 8 and all(.[]; .conclusion == "success")) and
            .ci.results["web-e2e (3/3)"].job_id == 107' >/dev/null
    case "$mode" in
        pass) [[ ! -s $work/ticks ]] ;;
        wait) [[ $(cat "$work/ticks") = 20 ]] ;;
        transient) [[ $(cat "$work/ticks") = $'20\n5\n10' ]] ;;
    esac
done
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
hotfix|must be on main
cancelled|did not complete successfully
superseded|main CI run was superseded
duplicates|expected exactly one matching main CI run
truncated|incomplete or duplicate CI API results
skipped|expected one successful CI job named check
duplicate-job|expected one successful CI job named check
prefix-shard|expected one successful CI job named web-e2e (3/3)
job-from-other-run|expected one successful CI job named check
api-unavailable|could not query main CI run within the wait bound
no-match|within the wait bound
FIXTURES
if GITHUB_RUN_ATTEMPT=2 run_gate || ! grep -Fq 'refuses re-runs' "$work/log"; then
    cat "$work/log" >&2
    exit 1
fi
printf 'release evidence CI gate fixtures passed\n'
