#!/usr/bin/env bash
# The release ancestry guard (issue #2371; the release-engineering design,
# docs/design/release-engineering/00-design.md §3.3). A tag is releasable only
# if its commit is reviewed code: reachable from origin/main, or reached from
# main only through pull requests merged into one branch matching release/**
# that GitHub reports as protected (the hotfix flow,
# .claude/skills/release/SKILL.md). Every release.yml job that builds release
# artifacts runs it, directly or through scripts/desktop-release-guard.sh.
#
# It fetches main and every release/** branch from origin (read-only, no
# tags), then:
#   - the commit is an ancestor of origin/main: OK, without asking the API;
#   - else, for each release/** branch whose fetched head contains the commit,
#     it asks `gh api repos/$GITHUB_REPOSITORY/branches/<branch>` for the
#     branch's name and `protected`. "<branch> false" rules that branch out.
#     On "<branch> true" it walks the first-parent chain from the commit down
#     to the first commit on origin/main, and asks, for every commit on the
#     way (`gh api .../commits/<sha>/pulls`), for a merged pull request whose
#     base is that branch and whose merge commit (or squash commit) is that
#     commit. Every one must have one; then it is OK. A commit without one,
#     a chain that never reaches main (no parent left) or one longer than
#     $max_walk refuses that branch. Protection says how the branch is guarded
#     now, not how its commits got there: it may have been created by a
#     direct push at an unreviewed commit, with a reviewed pull request merged
#     on top, so every commit between main and the tag must be a merged pull
#     request's. (A merge commit's other parents are what its pull request
#     reviewed.) Anything else (an API or network error, a 404, a missing
#     field, another name, a count that is not a number) fails at once:
#     fail-closed.
#   - no branch qualifies: refused.
#
# This is accident protection, as the desktop guard says: a tagged commit
# carries its own copy of this script and could delete the check. It is not
# access control: who may create a `v*` tag is a repository rule of its own
# (P1.8, #2373); the `v*` tag ruleset today blocks only updating and deleting
# a tag.
#
# gh reads its token from GH_TOKEN: in release.yml the job's GITHUB_TOKEN,
# which needs contents: read and pull-requests: read, nothing more.
# usage: release-ancestry-guard.sh [<commit>]   (default HEAD; run in the checkout)
set -euo pipefail

fail() {
    echo "release-ancestry-guard: FAIL: $*" >&2
    exit 1
}

# The most commits a hotfix chain may hold between main and the tag.
max_walk=50

# on_main <commit>: 0 if it is an ancestor of origin/main, 1 if not; any other
# answer from git is an error, not an answer.
on_main() {
    local rc=0
    git merge-base --is-ancestor "$1" refs/remotes/origin/main || rc=$?
    case $rc in
    0 | 1) return "$rc" ;;
    *) fail "cannot tell whether $(git rev-parse --short "$1") is on origin/main (git merge-base exit $rc)" ;;
    esac
}

# merged_pr <branch> <commit>: 0 if a pull request merged into <branch> has
# <commit> as its merge (or squash) commit, 1 if none has; fails on any API
# error. The branch name has passed the release-branch pattern and the commit
# is hex (git rev-parse), so both are safe inside the jq program.
merged_pr() {
    local branch=$1 sha=$2 n
    n=$(gh api "repos/$GITHUB_REPOSITORY/commits/$sha/pulls" \
        --jq "[.[] | select(.merged_at != null and .base.ref == \"$branch\" and .merge_commit_sha == \"$sha\")] | length") ||
        fail "could not read the pull requests of $(git rev-parse --short "$sha") from the GitHub API, so cannot tell whether it was merged into $branch"
    n=${n%$'\r'}
    [[ $n =~ ^[0-9]+$ ]] ||
        fail "the GitHub API's count of pull requests merged into $branch as $(git rev-parse --short "$sha") is not a number: $n"
    [ "$n" -ge 1 ]
}

# walk <branch>: 0 if every commit on the first-parent chain from $commit down
# to the first commit on origin/main is a pull request merged into <branch>;
# 1, with the reason in $why, if not.
walk() {
    local branch=$1 c=$commit steps=0
    while ! on_main "$c"; do
        steps=$((steps + 1))
        if [ "$steps" -gt "$max_walk" ]; then
            why="more than $max_walk commits between origin/main and $short"
            return 1
        fi
        if ! merged_pr "$branch" "$c"; then
            why="$(git rev-parse --short "$c") is not the merge commit of a pull request merged into it"
            return 1
        fi
        c=$(git rev-parse --verify --quiet "$c^1^{commit}") || {
            why="its first-parent chain from $short never reaches origin/main"
            return 1
        }
    done
    walked=$steps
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

if on_main "$commit"; then
    echo "release-ancestry-guard: OK: $short is on origin/main"
    exit 0
fi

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
    "$branch true") ;;
    "$branch false")
        refused="$refused $branch(unprotected)"
        continue
        ;;
    *) fail "the GitHub API's answer for $branch is not \"$branch true\" or \"$branch false\": $answer" ;;
    esac
    if walk "$branch"; then
        echo "release-ancestry-guard: OK: $short and every commit under it down to origin/main ($walked in all) are pull requests merged into $branch, which is protected"
        exit 0
    fi
    refused="$refused $branch($why)"
done <<<"$branches"

fail "$short is not on origin/main, nor reached from it only through pull requests merged into a protected release/** branch${refused:+ (refused:$refused)}: tag the reviewed main commit, or the merge commit of the hotfix pull request on a release branch cut at the deployed tag (.claude/skills/release/SKILL.md)"
