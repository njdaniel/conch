#!/usr/bin/env bash
# android-release-env-check-test.sh — the test of
# scripts/android-release-env-check.sh (#2348) on fixtures shaped like
# GitHub's environment API answers: a protected environment with a pinned
# certificate passes; each missing piece fails and is named, and all of them
# are named at once. No network. Works on throwaway files only.
set -euo pipefail

CHECK="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/android-release-env-check.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

fail() { echo "android-release-env-check-test: FAIL: $*" >&2; exit 1; }

printf '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n' >"$WORK/pin"
printf 'PLACEHOLDER: no key\n' >"$WORK/pin-placeholder"

env_json() { # <deployment_branch_policy JSON> <reviewer count>
    local reviewers=
    [ "$2" -gt 0 ] && reviewers=$(printf ',{"type":"required_reviewers","prevent_self_review":false,"reviewers":[%s]}' \
        "$(for _ in $(seq "$2"); do printf '{"type":"User","reviewer":{"login":"r"}},'; done | sed 's/,$//')")
    printf '{"name":"release","protection_rules":[{"type":"branch_policy"}%s],"deployment_branch_policy":%s}\n' "$reviewers" "$1"
}
selected='{"protected_branches":false,"custom_branch_policies":true}'
tag_rule='{"total_count":1,"branch_policies":[{"id":1,"name":"v*","type":"tag"}]}'

# expect <pass|fail> <substring or ""> <env file> <policies file> <pin>
expect() {
    local want=$1 needle=$2 out rc=0
    shift 2
    out=$("$CHECK" "$@" 2>&1) || rc=$?
    if [ "$want" = pass ] && [ "$rc" -ne 0 ]; then fail "expected pass: $out"; fi
    if [ "$want" = fail ] && [ "$rc" -eq 0 ]; then fail "expected failure: $out"; fi
    if [ -n "$needle" ] && ! grep -qF -- "$needle" <<<"$out"; then fail "output lacks '$needle': $out"; fi
}

env_json "$selected" 1 >"$WORK/env-good"
printf '%s\n' "$tag_rule" >"$WORK/rules-good"
expect pass 'OK' "$WORK/env-good" "$WORK/rules-good" "$WORK/pin"

# Nothing set up: every missing piece is named in one run.
expect fail 'does not exist' "$WORK/none" "$WORK/none" "$WORK/pin-placeholder"
expect fail 'still the placeholder' "$WORK/none" "$WORK/none" "$WORK/pin-placeholder"
expect fail '::error title=Android release not set up::' "$WORK/none" "$WORK/none" "$WORK/pin"

expect fail 'still the placeholder' "$WORK/env-good" "$WORK/rules-good" "$WORK/pin-placeholder"

env_json null 1 >"$WORK/env-open"
expect fail "not 'Selected branches and tags'" "$WORK/env-open" "$WORK/rules-good" "$WORK/pin"
env_json '{"protected_branches":true,"custom_branch_policies":false}' 1 >"$WORK/env-protected"
expect fail "not 'Selected branches and tags'" "$WORK/env-protected" "$WORK/rules-good" "$WORK/pin"

expect fail 'no deployment branch or tag rules' "$WORK/env-good" "$WORK/none" "$WORK/pin"
printf '{"total_count":0,"branch_policies":[]}\n' >"$WORK/rules-empty"
expect fail 'exactly one tag rule v*' "$WORK/env-good" "$WORK/rules-empty" "$WORK/pin"
printf '{"total_count":1,"branch_policies":[{"name":"v*","type":"branch"}]}\n' >"$WORK/rules-branch"
expect fail 'exactly one tag rule v*' "$WORK/env-good" "$WORK/rules-branch" "$WORK/pin"
printf '{"total_count":1,"branch_policies":[{"name":"*","type":"tag"}]}\n' >"$WORK/rules-star"
expect fail 'exactly one tag rule v*' "$WORK/env-good" "$WORK/rules-star" "$WORK/pin"
printf '{"total_count":2,"branch_policies":[{"name":"v*","type":"tag"},{"name":"main","type":"branch"}]}\n' >"$WORK/rules-two"
expect fail 'exactly one tag rule v*' "$WORK/env-good" "$WORK/rules-two" "$WORK/pin"

env_json "$selected" 0 >"$WORK/env-noreview"
expect fail 'no required reviewer' "$WORK/env-noreview" "$WORK/rules-good" "$WORK/pin"
env_json "$selected" 2 >"$WORK/env-tworeview"
expect pass 'OK' "$WORK/env-tworeview" "$WORK/rules-good" "$WORK/pin"

echo "android-release-env-check-test: OK"
