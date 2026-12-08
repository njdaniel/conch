#!/usr/bin/env bash
# Allow only explicit references to the Android release-signing secrets.
# Uses the same yq and jq as release-no-cache-check.sh.
set -euo pipefail

check_workflow() {
    local file=$1 json violations
    if [[ $yq_version == *mikefarah/yq* ]]; then
        json=$(yq eval --output-format=json 'explode(.)' - <"$file") || return 2
    else
        json=$(yq '.' <"$file") || return 2
    fi
    # shellcheck disable=SC2016 # jq variables
    violations=$("${JQ:-jq}" -r '
        def signing_names: [
            "CONCH_ANDROID_KEYSTORE_BASE64",
            "CONCH_ANDROID_KEYSTORE_PASSWORD",
            "CONCH_ANDROID_KEY_PASSWORD"
        ];
        # Look at decoded YAML strings, including folded expressions and
        # implicit expressions in if:. A bare context is also forbidden.
        def secret_refs:
            match("(?<![[:alnum:]_.-])(?i:secrets)(?![[:alnum:]_-])(?:\\s*\\.\\s*([[:alnum:]_-]+))?"; "g")
            | .captures[0].string;

        . as $workflow | paths as $p | getpath($p) as $value |
        (
            if $p[-1] == "environment" and $value != "release" then
                "only environment: release is allowed"
            elif $p[-1] == "secrets" and $value == "inherit" then
                "secrets: inherit is forbidden"
            else empty end,
            ($value | strings | secret_refs as $name |
                if $name == null then
                    "bulk or indexed access to secrets is forbidden"
                elif (signing_names | index($name)) == null then
                    "secret \($name) is outside the signing allowlist"
                elif $p[0] != "jobs" or $workflow.jobs[$p[1]].environment != "release" then
                    "the signing secrets require environment: release"
                else empty end)
        ) | "\($p | map(tostring) | join(".")): \(.)"
    ' <<<"$json") || return 2
    if [ -n "$violations" ]; then
        printf '%s: %s\n' "$file" "$violations" >&2
        return 1
    fi
}

test_guard() (
    local status entry name
    fixture=$(mktemp -d)
    trap 'rm -rf -- "$fixture"' EXIT
    # The shell must leave the GitHub expressions literal.
    # shellcheck disable=SC2016
    local -a forbidden=(
        'if: secrets.DO_ACCESS_TOKEN'
        'if: secrets.CONCH_ANDROID_KEY_PASSWORD_EXTRA'
        'if: secrets["CONCH_ANDROID_KEY_PASSWORD"]'
        'if: toJSON( secrets )'
        'secrets: inherit'
        'environment: production'
        'environment: {name: staging}'
    )
    for entry in "${forbidden[@]}"; do
        printf 'jobs:\n  bad:\n    %s\n' "$entry" >"$fixture/bad.yml"
        status=0
        check_workflow "$fixture/bad.yml" || status=$?
        if [ "$status" -ne 1 ]; then
            printf 'ci-no-droplet-creds: expected rejection of %s (exit %s)\n' "$entry" "$status" >&2
            return 1
        fi
    done
    for name in CONCH_ANDROID_KEYSTORE_BASE64 CONCH_ANDROID_KEYSTORE_PASSWORD CONCH_ANDROID_KEY_PASSWORD; do
        # shellcheck disable=SC2016
        printf 'jobs:\n  signing:\n    environment: release\n    env:\n      VALUE: ${{ secrets.%s }}\n' "$name" >"$fixture/good.yml"
        check_workflow "$fixture/good.yml"
    done
    rm -rf -- "$fixture"
    trap - EXIT
    echo "ci-no-droplet-creds: fixtures passed"
)

yq_version=$(yq --version)
if [ "${1:-}" = --self-test ] && [ "$#" -eq 1 ]; then
    test_guard
    exit
fi
if [ "$#" -gt 1 ]; then
    echo 'usage: ci-no-droplet-creds.sh [workflow-directory | --self-test]' >&2
    exit 2
fi
workflows=${1:-"$(dirname "$0")/../.github/workflows"}
shopt -s nullglob
files=("$workflows"/*.yml "$workflows"/*.yaml)
[ "${#files[@]}" -gt 0 ] || { echo "ci-no-droplet-creds: no workflows in $workflows" >&2; exit 2; }
status=0
for file in "${files[@]}"; do
    check_workflow "$file" || status=$?
done
[ "$status" = 0 ] || exit "$status"
echo "ci-no-droplet-creds: workflow allowlist passed"
