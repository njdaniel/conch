#!/usr/bin/env bash
# Check the release evidence trust boundaries and the desktop manifest's place
# in the checksummed and attested release.
set -euo pipefail

cd "$(dirname "$0")/.."
workflow=.github/workflows/release.yml
yq_version=$(yq --version)

check() {
    local file=$1 json errors
    if [[ $yq_version == *mikefarah/yq* ]]; then
        json=$(yq -o=json 'explode(.)' <"$file") || return
    else
        json=$(yq '.' <"$file") || return
    fi
    # Shell and GitHub expressions are intentional jq string literals.
    # shellcheck disable=SC2016
    errors=$("${JQ:-jq}" -r '
        def require($condition; $message): if $condition then empty else $message end;
        def safe_runner:
            .["runs-on"] == "ubuntu-latest" and
            ([keys[]] | all(. != "environment" and . != "container" and . != "services" and
                . != "uses" and . != "continue-on-error" and . != "defaults"));
        def first_attempt:
            .steps[0].run | split("\n") | map(select(test("^\\[\\[ \\$GITHUB_RUN_ATTEMPT = 1 \\]\\] \\|\\| \\{ .*exit 1; \\}$")))
            | length == 1;
        def no_repository_code:
            [.steps[] | .run | strings] | all(
                test("(^|[^.])\\./|(^|[\\s;&|(])(make|npm|go|git|source|eval|exec|bash|sh|python[0-9.]*|node)[[:space:]]") | not);
        .jobs as $jobs
        | $jobs["evidence-gates"] as $gate
        | $jobs["android-sign"] as $sign
        | $jobs.attest as $attest
        | $jobs.publish as $publish
        | require(($gate | safe_runner and .permissions == {actions:"read",contents:"read"}
                  and .if == "github.event_name == \u0027push\u0027" and .["timeout-minutes"] == 35);
                  "evidence-gates requires a bounded hosted runner with contents and actions read only") ,
          require($gate.needs == ["release","desktop-deb","desktop-windows","android"] and
                  $sign.needs == ["android","android-release-guard","evidence-gates"] and
                  $sign.if == "github.event_name == \u0027push\u0027 && startsWith(github.ref, \u0027refs/tags/v\u0027) && github.run_attempt == 1" and
                  $attest.needs == ["release","desktop-deb","desktop-windows","android-sign","evidence-gates"] and
                  $publish.needs == "attest" and $sign.environment == "release" and
                  ([$jobs | to_entries[] | select(.value | has("environment")) | .key] == ["android-sign"]);
                  "only android-sign can request approval, after evidence-gates") ,
          require(([$gate, $attest, $publish] | all(.[]; first_attempt)) and
                  ($gate.steps[0].run | startswith("[[ $GITHUB_RUN_ATTEMPT = 1 ]]")) and
                  ([$attest, $publish] | all(.[]; .steps[0].run | startswith("set -euo pipefail\n[[ $GITHUB_RUN_ATTEMPT = 1 ]]")));
                  "the gate, attestation and publication must refuse re-runs before work") ,
          require(($gate.steps | map(keys)) == [["name","run"],["uses","with"],["env","id","name","run"]] and
                  $gate.steps[1].uses == "actions/checkout@34e114876b0b11c390a56381ad16ebd13914f8d5" and
                  $gate.steps[1].with == {"persist-credentials":false} and
                  $gate.steps[2].env == {GH_TOKEN:"${{ github.token }}"} and
                  $gate.steps[2].id == "gates" and
                  $gate.steps[2].run == "set -euo pipefail\nTAG_COMMIT=$(git rev-parse HEAD) ./scripts/release-evidence-gates.sh\n" and
                  $gate.outputs == {evidence:"${{ steps.gates.outputs.evidence }}"};
                  "evidence-gates must check the tag commit and pass only job output") ,
          require(($attest | safe_runner and no_repository_code and .if == "github.event_name == \u0027push\u0027"
                    and .permissions == {contents:"read",actions:"read","id-token":"write",attestations:"write"}) and
                  ($attest.steps | map(keys)) == [["env","name","run"],["name","uses","with"],["name","uses","with"]] and
                  $attest.steps[0].env == {GH_TOKEN:"${{ github.token }}", EVIDENCE_GATES:"${{ needs.evidence-gates.outputs.evidence }}"} and
                  ($attest.steps[0].run | contains("sha256sum < dist/checksums.txt") and contains("dist/release-evidence.json")) and
                  $attest.steps[1].uses == "actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8" and
                  $attest.steps[1].with == {"subject-path":"dist/*"} and
                  $attest.steps[2].uses == "actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02" and
                  $attest.steps[2].with.path == "dist";
                  "attest must sign the evidence without running repository code or gaining permissions") ,
          require(($attest.steps[0].run | index("> dist/update-manifest.json\n") as $manifest
                   | index("sha256sum -- * > ../checksums.txt") as $checksums
                   | $manifest != null and $checksums != null and $manifest < $checksums);
                  "attest must write update-manifest.json before checksumming dist") ,
          require(($attest.steps[0].run | contains("[inputs] as $lines") and contains("| from_entries)") and
                   contains("if length == ($lines | length) then .") and
                   contains("else error(\"checksums.txt contains an invalid or duplicate asset entry\") end") and
                   contains("\u0027 < dist/checksums.txt)"));
                  "attest must include every checksums.txt line in the asset map") ,
          require(($publish | safe_runner and no_repository_code and .if == "github.event_name == \u0027push\u0027"
                   and .permissions == {contents:"write",actions:"read",attestations:"read"})
                  and ($publish.steps | map(keys)) == [["env","name","run"],["env","name","run"],["env","name","run"]];
                  "publish must run only inline steps with its release permissions") ,
          require(($publish.steps[0].run | contains("test -f dist/update-manifest.json")
                   and contains("checksums.txt|release-evidence.json) continue")
                   and contains("sha256sum -- \"${files[@]}\" | cmp -s - checksums.txt"));
                  "publish must require update-manifest.json in the exact checksums.txt listing") ,
          require(($publish.steps[0].run | contains(".tag == $tag and .candidate_sha256 == $digest") and contains("sha256sum < dist/checksums.txt"))
                  and ($publish.steps[1].run | contains("for f in dist/*") and
                   contains("--signer-workflow \"$GITHUB_REPOSITORY/.github/workflows/release.yml\"") and
                   contains("--source-ref \"refs/tags/$GITHUB_REF_NAME\""));
                  "publish must verify the evidence digest, tag and pinned attestation") ,
          require([$gate,$attest,$publish] | all(.[]; [.steps[] | .run | strings] | all(contains("${{") | not));
                  "pass GitHub expressions to shell steps through environment variables")
    ' <<<"$json") || return
    if [[ -n $errors ]]; then
        printf '%s\n' "$errors" >&2
        return 1
    fi
}

self_test() (
    local work mutation message
    work=$(mktemp -d)
    trap 'rm -rf -- "$work"' EXIT
    while IFS='|' read -r mutation message; do
        sed -E "$mutation" "$workflow" >"$work/release.yml"
        if check "$work/release.yml" >"$work/result" 2>&1 || ! grep -Fq "$message" "$work/result"; then
            printf 'expected workflow fixture to fail: %s\n' "$mutation" >&2
            cat "$work/result" >&2
            exit 1
        fi
    done <<'FIXTURES'
/^  evidence-gates:/,/^  android-sign:/s/actions: read/actions: write/|contents and actions read only
s/, android-release-guard, evidence-gates/, android-release-guard/|only android-sign can request approval
s/ && github.run_attempt == 1//|only android-sign can request approval
s/GITHUB_RUN_ATTEMPT = 1/GITHUB_RUN_ATTEMPT = 2/g|must refuse re-runs before work
s@steps.gates.outputs.evidence@steps.gates.outputs.other@|pass only job output
s@dist/release-evidence.json@dist/wrong.json@g|attest must sign the evidence
s@> dist/update-manifest.json@> dist/other-manifest.json@|attest must write update-manifest.json before checksumming dist
/^  attest:/,/^  publish:/s@mkdir -p dist@mkdir -p dist # sha256sum -- * > ../checksums.txt@|attest must write update-manifest.json before checksumming dist
s@test -f dist/update-manifest.json@test -f dist/other-manifest.json@|publish must require update-manifest.json
s@checksums[.]txt.release-evidence[.]json\) continue@checksums.txt\x7crelease-evidence.json\x7cupdate-manifest.json) continue@|publish must require update-manifest.json
/^  publish:/,$s@mkdir -p dist@bash ./scripts/publish.sh@|publish must run only inline steps
s/if length == .+ then \./if true then ./|attest must include every checksums.txt line
s/.tag == \$tag and .candidate_sha256 == \$digest/true/|publish must verify the evidence
s@--source-ref "refs/tags/\$GITHUB_REF_NAME"@--source-ref "refs/heads/main"@|publish must verify the evidence
FIXTURES
    printf 'release evidence workflow fixtures passed\n'
)

case "${1:-}" in
    --self-test) self_test ;;
    *) check "${1:-$workflow}"; printf 'release evidence workflow contract passed\n' ;;
esac
