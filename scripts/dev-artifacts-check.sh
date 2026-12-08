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
    violations=$("${JQ:-jq}" -r --arg ci "$ci_name" --arg guard "$guard" '
        def require($condition; $detail): if $condition then empty else $detail end;
        def actions: [.steps[]?.uses | strings | split("@")[0]];
        .jobs.build as $build
        | .jobs.attest as $attest
        | ($build.steps[0].run // "") as $gate
        | ($attest.steps[0].run // "") as $verify
        | {HEAD_SHA:"${{ github.event.workflow_run.head_sha }}",
            DEV_VERSION:"dev-${{ github.event.workflow_run.head_sha }}"} as $version_env
        | {GH_TOKEN:"${{ github.token }}", CI_RUN_ID:"${{ github.event.workflow_run.id }}",
            CI_RUN_ATTEMPT:"${{ github.event.workflow_run.run_attempt }}"} as $ci_env
        | require((.on // .true) == {workflow_run:{workflows:[$ci],types:["completed"]}};
              "trigger must be completion of the CI workflow") ,
          require((.jobs | keys) == ["attest", "build"] and $build.if == $guard;
              "build must require a successful push to main in njdaniel/conch") ,
          require($attest.needs == "build" and ($attest | has("if") | not);
              "attest must depend on a successful build") ,
          require(.permissions == {} and $build.permissions == {contents:"read", actions:"read"}
              and $attest.permissions == {actions:"read", "id-token":"write", attestations:"write"};
              "unexpected workflow or job permissions") ,
          require(.jobs | all(.[]; .["runs-on"] == "ubuntu-latest" and .defaults == {run:{shell:"bash"}});
              "use a hosted runner and bash with pipefail") ,
          require(.jobs | all(.[]; (has("container") or has("services") or has("uses")) | not);
              "jobs cannot use containers, services or reusable workflows") ,
          require(([.. | objects | keys[]] | any(. == "environment" or . == "secrets" or . == "continue-on-error") | not)
              and ([.. | strings] | any(test("(?i)\\bsecrets\\b")) | not)
              and ([.jobs[].steps[]?] | all(has("if") | not));
              "the workflow cannot use secrets, environments or bypass a failed step") ,
          require(($build | actions) == ["actions/checkout", "actions/setup-go", "actions/setup-node", "actions/upload-artifact"]
              and ($attest | actions) == ["actions/attest-build-provenance", "actions/upload-artifact"];
              "unexpected build, attestation or upload actions") ,
          require(($build.steps[0] | keys) == ["env", "name", "run"]
              and $build.steps[0].name == "Verify the CI gate" and ($gate | length) > 0
              and $build.steps[0].env == $ci_env;
              "check the CI job before checkout and build") ,
          require($gate | contains("\"$repo_api/git/ref/heads/main\"")
              and contains("\"$repo_api/compare/$HEAD_SHA...$main_sha\"") and contains(".behind_by == 0");
              "gate must resolve main and require the event SHA to be its ancestor") ,
          require($gate | contains("if length == 1 and (.[0] | .head_sha == $sha and .run_id == $run");
              "gate must require length == 1 and .head_sha == $sha and .run_id == $run") ,
          require(($build.steps[1].uses // "" | startswith("actions/checkout@"))
              and $build.steps[1].with == {ref:$version_env.HEAD_SHA, "persist-credentials":false}
              and (has("env") | not) and $build.env == $version_env and $attest.env == $version_env;
              "checkout and artifact version must use the upstream SHA without persisting credentials") ,
          require($build.steps[-1].with == {name:"build-${{ env.DEV_VERSION }}", path:"dist",
              "if-no-files-found":"error", "retention-days":1, overwrite:true};
              "build must upload the intermediate artifact") ,
          require(($attest.steps | map(keys)) == [["env", "name", "run"], ["name", "uses", "with"], ["name", "uses", "with"]]
              and $attest.steps[0].env == $ci_env
              and ($verify | test("\\./|\\b(make|npm|go|git|source|eval|exec|bash|sh|python[0-9.]*|node)\\b") | not);
              "attest must not run repository code") ,
          require($verify | contains("gh run download \"$GITHUB_RUN_ID\" --repo \"$GITHUB_REPOSITORY\" --name \"build-$DEV_VERSION\" --dir dist")
              and contains("sha256sum -c --strict checksums.txt") and contains("--arg sha \"$HEAD_SHA\"")
              and contains(".head_sha == $sha and .run_id == $run") and contains("$provenance == [{sha: $sha,");
              "attest must download the build, verify its checksums and match provenance to the event SHA") ,
          require($attest.steps[1].with == {"subject-path":"dist/*"} and $attest.steps[2].with == {
              name:"${{ env.DEV_VERSION }}", path:"dist", "if-no-files-found":"error", "retention-days":14};
              "attest the dev files and upload one dev artifact with 14-day retention") ,
          require([.jobs[].steps[]?.run | strings] | all(contains("${{") | not);
              "pass GitHub expressions to shell steps through environment variables") ,
          require([.jobs[].steps[]?.run | strings] | any(test("\\bgit\\s+(tag|push)\\b|\\bgh\\s+release\\b|refs/tags/|\\bgh\\s+workflow\\s+run\\b|repos/[^[:space:]]*/(releases|deployments)\\b")) | not;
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
    if [[ $count != 6 ]]; then
        printf '%s: expected six pinned action lines, found %s\n' "$file" "$count" >&2
        return 1
    fi

    ./scripts/release-no-cache-check.sh "$file" || return
    echo 'dev-artifacts-check: workflow contract passed'
}

# shellcheck disable=SC2016 # jq variables and fixture strings
test_check() (
    local workflow=$1 fixture mutation diagnostic job key command conclusion green
    fixture=$(mktemp -d)
    trap 'rm -rf -- "$fixture"' EXIT

    expect_rejection() {
        local label=$1 diagnostic=$2
        shift 2
        if "$@" > "$fixture/check.log" 2>&1 || ! grep -Fq -- "$diagnostic" "$fixture/check.log"; then
            printf 'dev-artifacts-check: expected rejection of %s\n' "$label" >&2
            cat "$fixture/check.log" >&2
            return 1
        fi
    }

    # Reject guards that admit PRs, non-main refs or forks, or join the tests with OR.
    while IFS= read -r mutation; do
        sed -E "$mutation" "$workflow" > "$fixture/weak-guard.yml"
        expect_rejection "$mutation" 'build must require a successful push to main' \
            check_workflow "$fixture/weak-guard.yml"
    done <<'MUTATIONS'
s/&&$/||/
s/\.event == 'push'/.event == 'pull_request'/
s/\.head_branch == 'main'/.head_branch == 'topic'/
s@\.head_repository\.full_name == 'njdaniel/conch'@.head_repository.full_name == 'fork/conch'@
s@github\.repository == 'njdaniel/conch'@github.repository == 'fork/conch'@
MUTATIONS

    # Reject weakened gate expressions even if the fixtures still look green.
    while IFS='|' read -r diagnostic mutation; do
        sed -E "$mutation" "$workflow" > "$fixture/weak-gate.yml"
        expect_rejection "$mutation" "$diagnostic" check_workflow "$fixture/weak-gate.yml"
    done <<'MUTATIONS'
gate must require length == 1|s/\.head_sha == \$sha and \.run_id == \$run/true/
gate must require length == 1|s/length == 1/length >= 1/
gate must resolve main|s/\.behind_by == 0/true/
MUTATIONS

    for job in build attest; do
        for key in container services; do
            sed "/^  $job:/a\\    $key: {}" "$workflow" > "$fixture/job-runtime.yml"
            expect_rejection "$job.$key" 'jobs cannot use containers, services or reusable workflows' \
                check_workflow "$fixture/job-runtime.yml"
        done
    done
    for command in 'make build' 'npm ci' 'go version' './scripts/build.sh'; do
        sed "/^  attest:/,\$ s|^          cd dist\$|          cd dist\n          $command|" "$workflow" > "$fixture/signer-code.yml"
        expect_rejection "attest running $command" 'attest must not run repository code' \
            check_workflow "$fixture/signer-code.yml"
    done
    sed '/^  attest:/,$ s|uses: actions/attest-build-provenance@|uses: actions/checkout@|' \
        "$workflow" > "$fixture/signer-checkout.yml"
    expect_rejection 'checkout in attest' 'unexpected build, attestation or upload actions' \
        check_workflow "$fixture/signer-checkout.yml"

    # Exercise the actual gate step against CI job API responses. No network.
    read_workflow "$workflow" | "${JQ:-jq}" -er '.jobs.build.steps[0].run' > "$fixture/gate.sh"
    export RUNNER_TEMP="$fixture" HEAD_SHA=0123456789012345678901234567890123456789
    export MAIN_SHA=9876543210987654321098765432109876543210
    export CI_RUN_ID=42 CI_RUN_ATTEMPT=2 GH_TOKEN=fixture
    export GITHUB_API_URL=https://api.github.com GITHUB_REPOSITORY=njdaniel/conch
    # Invoked indirectly by the gate's Bash process.
    # shellcheck disable=SC2317
    curl() {
        local repo_api="$GITHUB_API_URL/repos/$GITHUB_REPOSITORY"
        case ${*: -1} in
            "$repo_api/git/ref/heads/main") printf '{"object":{"sha":"%s"}}\n' "$MAIN_SHA" ;;
            "$repo_api/compare/$HEAD_SHA...$MAIN_SHA") printf '%s\n' "$COMPARE" ;;
            "$repo_api/actions/runs/42/attempts/2/jobs?per_page=100") printf '%s\n' "$CI_JOBS" ;;
            *) return 1 ;;
        esac
    }
    export -f curl
    export CI_JOBS COMPARE='{"behind_by":0,"ahead_by":1}'
    green=$("${JQ:-jq}" -n --arg sha "$HEAD_SHA" '{total_count:1,jobs:[
        {name:"check",head_sha:$sha,run_id:42,id:123,status:"completed",conclusion:"success",
         html_url:"https://github.com/njdaniel/conch/actions/runs/42/job/123"}]}')
    CI_JOBS=$green bash -e -o pipefail "$fixture/gate.sh"
    "${JQ:-jq}" -e --arg sha "$HEAD_SHA" '.sha == $sha and .ci_run_id == 42 and .ci_run_attempt == 2
        and .check_job_id == 123' "$fixture/dev-provenance.json" > /dev/null
    cp "$fixture/dev-provenance.json" "$fixture/green-provenance.json"

    # A tag named main passes the event guard and can have a green check job.
    # Its head must still be rejected if it is outside main history.
    rm -- "$fixture/dev-provenance.json"
    CI_JOBS=$green COMPARE='{"behind_by":1,"ahead_by":2}' \
        expect_rejection 'a tag named main on a commit outside main' 'Could not verify that the CI commit is on main' \
        bash -e -o pipefail "$fixture/gate.sh"
    CI_JOBS=$green COMPARE='{}' \
        expect_rejection 'a comparison missing behind_by' 'Could not verify that the CI commit is on main' \
        bash -e -o pipefail "$fixture/gate.sh"
    [[ ! -e "$fixture/dev-provenance.json" ]]

    for conclusion in failure cancelled skipped; do
        CI_JOBS=$("${JQ:-jq}" --arg result "$conclusion" '.jobs[0].conclusion = $result' <<<"$green")
        expect_rejection "a $conclusion check job" 'expected one successful check job' \
            bash -e -o pipefail "$fixture/gate.sh"
    done
    while IFS= read -r mutation; do
        CI_JOBS=$("${JQ:-jq}" --arg sha "$MAIN_SHA" "$mutation" <<<"$green")
        expect_rejection "$mutation" 'expected one successful check job' bash -e -o pipefail "$fixture/gate.sh"
    done <<'MUTATIONS'
.jobs[0].head_sha = $sha
.jobs[0].run_id = 41
.total_count = 2 | .jobs += .jobs
MUTATIONS

    # Exercise the signing job without executing or signing any build output.
    read_workflow "$workflow" | "${JQ:-jq}" -er '.jobs.attest.steps[0].run' > "$fixture/verify.sh"
    export DEV_VERSION="dev-$HEAD_SHA" GITHUB_RUN_ID=43 ARTIFACT_DIR="$fixture/artifact"
    mkdir "$ARTIFACT_DIR" "$fixture/sign"
    cp "$fixture/green-provenance.json" "$ARTIFACT_DIR/provenance.json"
    (
        cd "$ARTIFACT_DIR"
        for file in conch{,d}_"${DEV_VERSION}"_linux_{amd64,arm64}; do
            printf 'fixture for %s\n' "$file" > "$file"
        done
        sha256sum -- conch{,d}_"${DEV_VERSION}"_linux_{amd64,arm64} provenance.json > checksums.txt
    )
    # Invoked indirectly by the signing step's Bash process.
    # shellcheck disable=SC2317
    gh() {
        case "$*" in
            "run download 43 --repo njdaniel/conch --name build-$DEV_VERSION --dir dist")
                mkdir -p dist && cp -- "$ARTIFACT_DIR"/* dist/ ;;
            'api repos/njdaniel/conch/actions/runs/42/attempts/2/jobs?per_page=100')
                printf '%s\n' "$CI_JOBS" ;;
            *) return 1 ;;
        esac
    }
    export -f gh
    cd "$fixture/sign"
    CI_JOBS=$green bash -e -o pipefail "$fixture/verify.sh" > /dev/null
    printf 'tampered\n' >> "$ARTIFACT_DIR/conch_${DEV_VERSION}_linux_amd64"
    CI_JOBS=$green expect_rejection 'a tampered binary' 'Build files do not match checksums.txt' \
        bash -e -o pipefail "$fixture/verify.sh"
    (
        cd "$ARTIFACT_DIR"
        "${JQ:-jq}" --arg sha "$MAIN_SHA" '.sha = $sha' "$fixture/green-provenance.json" > provenance.json
        sha256sum -- conch{,d}_"${DEV_VERSION}"_linux_{amd64,arm64} provenance.json > checksums.txt
    )
    CI_JOBS=$green expect_rejection 'checksummed provenance for a different SHA' 'Build provenance does not match' \
        bash -e -o pipefail "$fixture/verify.sh"
    echo 'dev-artifacts-check: fixtures passed'
)

case $#:$* in
    0:) check_workflow "$workflows/dev-artifacts.yml" ;;
    1:--self-test) test_check "$workflows/dev-artifacts.yml" ;;
    1:*) check_workflow "$1" ;;
    *) echo 'usage: dev-artifacts-check.sh [workflow.yml | --self-test]' >&2; exit 2 ;;
esac
