#!/usr/bin/env bash
# Check the post-gate workflow contract with the same yq and jq as the release checks.
set -euo pipefail

cd "$(dirname "$0")/.."
workflows=.github/workflows
yq_version=$(yq --version)

read_workflow() {
    if [[ $yq_version == *mikefarah/yq* ]]; then
        yq -o=json 'explode(.)' <"$1"
    else
        yq '.' <"$1"
    fi
}

action_lines() {
    sed -nE 's/^[[:space:]]*(- )?(uses: .*)$/\2/p' "$@"
}

check_workflow() {
    local file=$1 json ci_name guard violations pins line count=0
    json=$(read_workflow "$file") || return
    ci_name=$(sed -n 's/^name: //p' "$workflows/ci.yml")
    # Check the whole conjunction so each of the five restrictions is required.
    guard=$(cat <<'GUARD'
github.event.workflow_run.conclusion == 'success' && github.event.workflow_run.event == 'push' && github.event.workflow_run.head_branch == 'main' && github.event.workflow_run.head_repository.full_name == 'njdaniel/conch' && github.repository == 'njdaniel/conch'
GUARD
    )
    # Keep the GitHub expressions literal for jq.
    # shellcheck disable=SC2016
    violations=$(jq -r --arg ci "$ci_name" --arg guard "$guard" '
        def require($condition; $detail): if $condition then empty else $detail end;
        .jobs["dev-build"] as $job
        | [$job.steps[].uses | strings | split("@")[0]] as $actions
        | require((.on // .true) == {workflow_run:{workflows:[$ci],types:["completed"]}};
              "trigger must be completion of the CI workflow") ,
          require((.jobs | keys) == ["dev-build"] and $job.if == $guard;
              "dev-build must require a successful push to main in njdaniel/conch") ,
          require(.permissions == {} and $job.permissions == {
              contents:"read", actions:"read", "id-token":"write", attestations:"write"};
              "unexpected workflow or job permissions") ,
          require($job["runs-on"] == "ubuntu-latest" and $job.defaults.run.shell == "bash";
              "use a hosted runner and bash with pipefail") ,
          require(([.. | objects | keys[]] | any(. == "environment" or . == "secrets" or . == "continue-on-error") | not)
              and ([.. | strings] | any(test("(?i)\\bsecrets\\b")) | not)
              and ($job.steps | all(has("if") | not));
              "the workflow cannot use secrets, environments or bypass a failed step") ,
          require($actions == ["actions/checkout", "actions/setup-go", "actions/setup-node",
              "actions/attest-build-provenance", "actions/upload-artifact"] and ($job | has("uses") | not);
              "unexpected build, attestation or upload actions") ,
          require($job.steps[0].name == "Verify the CI gate" and ($job.steps[0].run | type) == "string"
              and $job.steps[0].env == {GH_TOKEN:"${{ github.token }}",
                  CI_RUN_ID:"${{ github.event.workflow_run.id }}",
                  CI_RUN_ATTEMPT:"${{ github.event.workflow_run.run_attempt }}"};
              "check the CI job before checkout and build") ,
          require($job.steps[1].with == {ref:"${{ github.event.workflow_run.head_sha }}", "persist-credentials":false}
              and $job.env == {HEAD_SHA:"${{ github.event.workflow_run.head_sha }}",
                  DEV_VERSION:"dev-${{ github.event.workflow_run.head_sha }}"};
              "checkout and artifact version must use the upstream SHA without persisting credentials") ,
          require($job.steps[-2].with == {"subject-path":"dist/*"} and $job.steps[-1].with == {
              name:"${{ env.DEV_VERSION }}", path:"dist", "if-no-files-found":"error", "retention-days":14};
              "attest the dev files and upload one dev artifact with 14-day retention") ,
          require([$job.steps[].run | strings] | any(test("\\bgit\\s+(tag|push)\\b|\\bgh\\s+release\\b|refs/tags/|\\bgh\\s+workflow\\s+run\\b|repos/[^[:space:]]*/(releases|deployments)\\b")) | not;
              "the development build cannot tag, push, release or deploy")
    ' <<<"$json") || return
    if [[ -n $violations ]]; then
        printf '%s: %s\n' "$file" "$violations" >&2
        return 1
    fi

    pins=$(action_lines "$workflows/ci.yml" "$workflows/release.yml")
    while IFS= read -r line; do
        if [[ ! $line =~ @[0-9a-f]{40}\ #\  ]] || ! grep -Fxq -- "$line" <<<"$pins"; then
            printf '%s: action pin did not match ci.yml or release.yml: %s\n' "$file" "$line" >&2
            return 1
        fi
        count=$((count + 1))
    done < <(action_lines "$file")
    if [[ $count != 5 ]]; then
        printf '%s: expected five pinned action lines, found %s\n' "$file" "$count" >&2
        return 1
    fi

    ./scripts/release-no-cache-check.sh "$file" || return
    echo 'dev-artifacts-check: workflow contract passed'
}

test_check() (
    local workflow=$1 fixture mutation conclusion green
    fixture=$(mktemp -d)
    trap 'rm -rf -- "$fixture"' EXIT

    # Reject guards that admit PRs, non-main refs or forks, or join the tests with OR.
    while IFS= read -r mutation; do
        sed -E "$mutation" "$workflow" > "$fixture/weak-guard.yml"
        if check_workflow "$fixture/weak-guard.yml" > "$fixture/check.log" 2>&1 ||
           ! grep -Fq 'dev-build must require a successful push to main' "$fixture/check.log"; then
            printf 'dev-artifacts-check: expected rejection of the trigger change %s\n' "$mutation" >&2
            cat "$fixture/check.log" >&2
            return 1
        fi
    done <<'MUTATIONS'
s/&&$/||/
s/\.event == 'push'/.event == 'pull_request'/
s/\.head_branch == 'main'/.head_branch == 'topic'/
s@\.head_repository\.full_name == 'njdaniel/conch'@.head_repository.full_name == 'fork/conch'@
s@github\.repository == 'njdaniel/conch'@github.repository == 'fork/conch'@
MUTATIONS

    # Exercise the actual gate step against CI job API responses. No network.
    read_workflow "$workflow" | jq -er '.jobs["dev-build"].steps[0].run' > "$fixture/gate.sh"
    export RUNNER_TEMP="$fixture" HEAD_SHA=0123456789012345678901234567890123456789
    export CI_RUN_ID=42 CI_RUN_ATTEMPT=2 GH_TOKEN=fixture
    export GITHUB_API_URL=https://api.github.com GITHUB_REPOSITORY=njdaniel/conch
    # Invoked indirectly by the gate's Bash process.
    # shellcheck disable=SC2317
    curl() {
        [[ ${*: -1} == "$GITHUB_API_URL/repos/$GITHUB_REPOSITORY/actions/runs/42/attempts/2/jobs?per_page=100" ]] || return 1
        printf '%s\n' "$CI_JOBS"
    }
    export -f curl
    export CI_JOBS
    green=$(jq -n --arg sha "$HEAD_SHA" '{total_count:1,jobs:[
        {name:"check",head_sha:$sha,run_id:42,id:123,status:"completed",conclusion:"success",
         html_url:"https://github.com/njdaniel/conch/actions/runs/42/job/123"}]}')
    CI_JOBS=$green bash -e -o pipefail "$fixture/gate.sh"
    jq -e --arg sha "$HEAD_SHA" '.sha == $sha and .ci_run_id == 42 and .ci_run_attempt == 2
        and .check_job_id == 123' "$fixture/dev-provenance.json" > /dev/null

    for conclusion in failure cancelled skipped; do
        CI_JOBS=$(jq --arg result "$conclusion" '.jobs[0].conclusion = $result' <<<"$green")
        if bash -e -o pipefail "$fixture/gate.sh" > "$fixture/gate.log" 2>&1 ||
           ! grep -Fq 'expected one successful check job' "$fixture/gate.log"; then
            printf 'dev-artifacts-check: expected rejection of a %s check job\n' "$conclusion" >&2
            cat "$fixture/gate.log" >&2
            return 1
        fi
    done
    echo 'dev-artifacts-check: fixtures passed'
)

case $#:$* in
    0:) check_workflow "$workflows/dev-artifacts.yml" ;;
    1:--self-test) test_check "$workflows/dev-artifacts.yml" ;;
    1:*) check_workflow "$1" ;;
    *) echo 'usage: dev-artifacts-check.sh [workflow.yml | --self-test]' >&2; exit 2 ;;
esac
