#!/usr/bin/env bash
# Exercise the jq scoping regression fixtures with JQ, or both versions in CI.
set -euo pipefail

cd "$(dirname "$0")/.."

run_fixtures() {
    "$1" --version
    JQ="$1" ./scripts/ci-image-workflow-check.sh --self-test
}

case "${1:-}" in
    '') run_fixtures "${JQ:-jq}" ;;
    --ci)
        run_fixtures jq
        work=$(mktemp -d)
        trap 'rm -rf -- "$work"' EXIT
        pinned_jq="$work/jq"
        curl --fail --silent --show-error --location --retry 3 \
            --output "$pinned_jq" https://github.com/jqlang/jq/releases/download/jq-1.7.1/jq-linux-amd64
        printf '%s  %s\n' 5942c9b0934e510ee61eb3e30273f1b3fe2590df93933a93d7c58b81d19c8ff5 "$pinned_jq" |
            sha256sum --check --strict
        chmod +x "$pinned_jq"
        run_fixtures "$pinned_jq"
        ;;
    *) echo 'usage: jq-compat-test.sh [--ci]' >&2; exit 2 ;;
esac
