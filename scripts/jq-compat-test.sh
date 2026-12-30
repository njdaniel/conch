#!/usr/bin/env bash
# Exercise the jq guard fixtures with JQ, or both versions in CI.
set -euo pipefail

cd "$(dirname "$0")/.."

run_fixtures() {
    local -x JQ="$1"
    "$JQ" --version
    ./scripts/ci-image-workflow-check.sh --self-test
    ./scripts/go-test-timeout-check-test.sh
    ./scripts/ci-gate-verdict-test.sh
    ./scripts/ci-no-droplet-creds.sh --self-test
    ./scripts/release-no-cache-check-test.sh
    ./scripts/release-evidence-workflow-check.sh --self-test
    ./scripts/release-evidence-gates-test.sh
    ./scripts/dev-artifacts-check.sh --self-test
    ./ops/merge-queue-test.sh
    bash ./scripts/issue-claim-test.sh
}

# jq_at_least_1_8 VERSION: true when "jq-MAJOR.MINOR[...]" is 1.8 or newer.
jq_at_least_1_8() {
    local major minor
    [[ $1 =~ ^jq-([0-9]+)\.([0-9]+) ]] || return 1
    major=${BASH_REMATCH[1]} minor=${BASH_REMATCH[2]}
    (( major > 1 || (major == 1 && minor >= 8) ))
}

case "${1:-}" in
    '') run_fixtures "${JQ:-jq}" ;;
    --ci)
        runner_version=$(jq --version)
        work=$(mktemp -d)
        trap 'rm -rf -- "$work"' EXIT
        pinned_jq="$work/jq"
        curl --fail --silent --show-error --location --retry 3 \
            --output "$pinned_jq" https://github.com/jqlang/jq/releases/download/jq-1.7.1/jq-linux-amd64
        printf '%s  %s\n' 5942c9b0934e510ee61eb3e30273f1b3fe2590df93933a93d7c58b81d19c8ff5 "$pinned_jq" |
            sha256sum --check --strict
        chmod +x "$pinned_jq"
        pinned_version=$("$pinned_jq" --version)
        # The two legs must straddle jq 1.8's grammar change (jqlang/jq#3326).
        # Compare parsed versions, not strings: Ubuntu's 1.7.1 says "jq-1.7".
        if ! jq_at_least_1_8 "$runner_version"; then
            printf 'jq-compat-test: the runner jq (%s) is older than 1.8\n' "$runner_version" >&2
            exit 1
        fi
        if [[ $pinned_version != jq-1.7.1 ]]; then
            printf 'jq-compat-test: the pinned jq reports %s, not jq-1.7.1\n' "$pinned_version" >&2
            exit 1
        fi
        run_fixtures jq
        # The extracted workflow steps and helper subprocesses also call jq via PATH.
        PATH="$work:$PATH" run_fixtures "$pinned_jq"
        ;;
    *) echo 'usage: jq-compat-test.sh [--ci]' >&2; exit 2 ;;
esac
