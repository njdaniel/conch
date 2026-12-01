#!/usr/bin/env bash
# android-release-env-check.sh — is everything in place for release.yml's
# android-sign job to sign the APK (#2348)? release.yml's
# android-release-guard job runs it, without secrets, before android-sign may
# start: so that job
# never runs in an unprotected environment, and GitHub never creates the
# `release` environment unprotected on first use.
#
# usage: android-release-env-check.sh <environment.json> <branch-policies.json> <pin-file>
#
# The JSON files are GitHub's answers to GET
# repos/{repo}/environments/release and .../deployment-branch-policies; a
# file that does not exist means the API said 404. It checks, and lists every
# one that is missing at once:
#   - the `release` environment exists;
#   - its deployment branches and tags are "Selected branches and tags";
#   - its only rule is the tag rule v*;
#   - it has a required reviewer;
#   - mobile/android-release-cert.sha256 holds the real fingerprint, not the
#     placeholder.
# The secrets cannot be read from here; android-sign's signing step names
# any that is missing. The steps are in docs/mobile/android-install.md.
set -euo pipefail

[ $# -eq 3 ] || { echo "usage: $0 <environment.json> <branch-policies.json> <pin-file>" >&2; exit 2; }
env_json=$1 policies_json=$2 pin=$3
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

problems=()
if [ ! -f "$env_json" ]; then
    problems+=("the 'release' environment does not exist: create it (Settings > Environments)")
else
    policy=$(jq -c '.deployment_branch_policy' "$env_json")
    if [ "$(jq -r '.deployment_branch_policy.custom_branch_policies == true and .deployment_branch_policy.protected_branches == false' "$env_json")" != true ]; then
        problems+=("the 'release' environment's deployment branches and tags are not 'Selected branches and tags' (deployment_branch_policy is $policy)")
    elif [ ! -f "$policies_json" ]; then
        problems+=("the 'release' environment has no deployment branch or tag rules: add the tag rule v*")
    else
        rules=$(jq -c '[.branch_policies[]? | {name, type}]' "$policies_json")
        if [ "$rules" != '[{"name":"v*","type":"tag"}]' ]; then
            problems+=("the 'release' environment's deployment rules must be exactly one tag rule v*, but are $rules")
        fi
    fi
    reviewers=$(jq '[.protection_rules[]? | select(.type == "required_reviewers") | .reviewers[]?] | length' "$env_json")
    if [ "$reviewers" -lt 1 ]; then
        problems+=("the 'release' environment has no required reviewer: add one (with 'Prevent self-review' off)")
    fi
fi
if ! pin_out=$("$here/android-release-cert-check.sh" --pin-only "$pin" 2>&1); then
    problems+=("${pin_out#android-release-cert-check: FAIL: }")
fi

if [ ${#problems[@]} -gt 0 ]; then
    echo "android-release-env-check: the Android release cannot be signed; key custody is not finished (docs/mobile/android-install.md, 'For maintainers'). Missing:" >&2
    for p in "${problems[@]}"; do
        # An annotation on the run's summary page as well as the log line.
        echo "::error title=Android release not set up::$p"
        echo "  - $p" >&2
    done
    exit 1
fi
echo "android-release-env-check: OK: the 'release' environment admits only v* tags, has a required reviewer, and the certificate is pinned"
