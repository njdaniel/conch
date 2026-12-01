#!/usr/bin/env bash
# The release ancestry guard (issue #2371; the release-engineering design,
# docs/design/release-engineering/00-design.md §3.3). A tag is releasable only
# if its commit is reviewed code: reachable from origin/main, or from a branch
# matching release/** that GitHub reports as protected (the hotfix flow,
# .claude/skills/release/SKILL.md). Every release.yml job that builds release
# artifacts runs it, directly or through scripts/desktop-release-guard.sh.
#
# It fetches main and every release/** branch from origin (read-only, no
# tags), then:
#   - the commit is an ancestor of origin/main: OK, without asking the API;
#   - else, for each release/** branch whose fetched head contains the commit,
#     it asks `gh api repos/$GITHUB_REPOSITORY/branches/<branch>` for the
#     branch's name and `protected`. The answer "<branch> true" is OK;
#     "<branch> false" rules that branch out. Anything else (an API or network
#     error, a 404, a missing field, another name) fails at once: fail-closed.
#   - no branch qualifies: refused.
#
# This is accident protection, as the desktop guard says: a tagged commit
# carries its own copy of this script. The real controls are the `v*` tag
# ruleset and the protection on release/** (Nick's repository settings).
#
# gh reads its token from GH_TOKEN: in release.yml the job's GITHUB_TOKEN,
# which only needs contents: read.
# usage: release-ancestry-guard.sh [<commit>]   (default HEAD; run in the checkout)
set -euo pipefail

fail() {
    echo "release-ancestry-guard: FAIL: $*" >&2
    exit 1
}

[ $# -le 1 ] || fail "usage: release-ancestry-guard.sh [<commit>]"
rev=${1:-HEAD}
commit=$(git rev-parse --verify --quiet "$rev^{commit}") || fail "$rev is not a commit"
short=$(git rev-parse --short "$commit")

# --prune drops a remote-tracking release branch that origin no longer has,
# so a deleted branch is never counted. A refspec's * spans slashes, so
# release/conchd/<version> is fetched too.
git fetch --quiet --no-tags --prune origin \
    '+refs/heads/main:refs/remotes/origin/main' \
    '+refs/heads/release/*:refs/remotes/origin/release/*' ||
    fail "cannot fetch main and the release/** branches from origin"

# 0: an ancestor; 1: not one; anything else is an error, not an answer.
rc=0
git merge-base --is-ancestor "$commit" refs/remotes/origin/main || rc=$?
case $rc in
0)
    echo "release-ancestry-guard: OK: $short is on origin/main"
    exit 0
    ;;
1) ;;
*) fail "cannot tell whether $short is on origin/main (git merge-base exit $rc)" ;;
esac

branches=$(git for-each-ref --contains "$commit" --format='%(refname:strip=3)' refs/remotes/origin/release) ||
    fail "cannot list the release/** branches that contain $short"

refused=""
while IFS= read -r branch; do
    [ -n "$branch" ] || continue
    # Branch names are used in an API path: anything outside this set is not
    # a release branch this guard will vouch for.
    if ! [[ $branch =~ ^release/[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$ ]]; then
        refused="$refused $branch(name)"
        continue
    fi
    [ -n "${GITHUB_REPOSITORY:-}" ] ||
        fail "GITHUB_REPOSITORY is not set: cannot ask whether $branch is protected"
    answer=$(gh api "repos/$GITHUB_REPOSITORY/branches/$branch" --jq '.name + " " + (.protected | tostring)') ||
        fail "could not read $branch from the GitHub API, so cannot tell whether it is protected"
    answer=${answer%$'\r'}
    case $answer in
    "$branch true")
        echo "release-ancestry-guard: OK: $short is on $branch, which is protected"
        exit 0
        ;;
    "$branch false") refused="$refused $branch(unprotected)" ;;
    *) fail "the GitHub API's answer for $branch is not \"$branch true\" or \"$branch false\": $answer" ;;
    esac
done <<<"$branches"

fail "$short is not on origin/main or a protected release/** branch${refused:+ (refused:$refused)}: tag the reviewed main commit, or a commit on a protected release branch (.claude/skills/release/SKILL.md)"
