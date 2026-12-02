#!/usr/bin/env bash
# Guard release.yml against Actions cache restores (#2356). Requires jq and
# yq (the hosted runner's Go version or the jq-based version on Debian).
set -euo pipefail

if [ "$#" -gt 1 ]; then
    echo 'usage: release-no-cache-check.sh [workflow.yml]' >&2
    exit 2
fi
workflow=${1:-"$(dirname "$0")/../.github/workflows/release.yml"}

yq_version=$(yq --version)
if [[ $yq_version == *mikefarah/yq* ]]; then
    workflow_json=$(yq -o=json 'explode(.)' <"$workflow")
else
    # The jq-based yq/PyYAML conversion already expands YAML merge keys.
    workflow_json=$(yq '.' <"$workflow")
fi

violations=$(jq -r '
    def action_error($name; $ref; $inputs):
        if $name == "actions/cache" or $name == "actions/cache/restore" or
           $name == "swatinem/rust-cache" then
            "cache restore action is forbidden"
        elif $name == "actions/setup-go" then
            if ($inputs.cache | tostring) != "false" then "set cache: false" else empty end
        elif $name == "actions/setup-node" then
            if $inputs | has("cache") then
                "remove the cache input"
            # The v4.4.0 pin predates automatic npm caching. Newer versions
            # with that feature need an explicit opt-out as well.
            elif $ref != "49933ea5288caeca8642d1e84afbd3f7d6820020" and
                 ($inputs["package-manager-cache"] | tostring) != "false" then
                "set package-manager-cache: false"
            else empty end
        elif $name == "golangci/golangci-lint-action" then
            if ($inputs["skip-cache"] | tostring) != "true" then "set skip-cache: true" else empty end
        elif $name == "actions/checkout" or $name == "actions/upload-artifact" or
             $name == "actions/attest-build-provenance" or $name == "actions/cache/save" then
            empty
        else
            "cache behavior is unreviewed; check this action and update the guard"
        end;

    .jobs | to_entries[] | .key as $job | .value |
    # Include job-level uses (reusable workflows) as well as step-level uses.
    (., .steps[]?) | select(has("uses")) | .uses as $uses |
    ($uses | split("@")) as [$name, $ref] |
    ((.with // {}) | with_entries(.key |= ascii_downcase)) as $inputs |
    action_error(($name | ascii_downcase); $ref; $inputs) |
    "\($job): \($uses): \(.)"
' <<<"$workflow_json")

if [ -n "$violations" ]; then
    printf '%s\n' "$violations" >&2
    exit 1
fi
echo 'release-no-cache-check: no Actions cache restores'
