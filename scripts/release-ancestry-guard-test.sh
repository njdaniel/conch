#!/usr/bin/env bash
# Tests of scripts/release-ancestry-guard.sh (issue #2371): a throwaway
# repository and a bare origin stand in for the checkout, and a stub `gh`
# answers the branch API. No network. Run by `make desktop-check`.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
guard=$PWD/scripts/release-ancestry-guard.sh

fail() {
    echo "release-ancestry-guard-test: FAIL: $*"
    exit 1
}

# The stub gh: `gh api <path> --jq <filter>` builds the JSON GitHub would
# send and runs the guard's own filter on it with jq, so the filter is tested
# too; every call is logged.
#   repos/<repo>/branches/<branch>, as GH_STUB says: protected, unprotected,
#     error (an HTTP 404, exit 1), null (no protected field) or other
#     (another branch's name).
#   repos/<repo>/commits/<sha>/pulls, as GH_PULLS says: merged (a pull
#     request merged into GH_PULLS_BASE with <sha> as its merge commit),
#     none (no pull request), open (one not merged), otherbase (merged into
#     main), othersha (merged into the branch, with another merge commit:
#     <sha> was one of its commits), list (merged for the shas in
#     GH_PULLS_MERGED, none for any other) or error.
command -v jq >/dev/null || fail "jq is needed (the stub gh runs the guard's --jq filters with it)"
mkdir -p "$tmp/bin"
cat >"$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
echo "$*" >>"$GH_STUB_LOG"
[ "$1" = api ] && [ "$3" = --jq ] && [ $# = 4 ] || { echo "stub gh: unexpected $*" >&2; exit 2; }
repo="repos/$GITHUB_REPOSITORY"
pr() { # pr <merged_at or null> <base> <merge sha>
    jq -n --argjson m "$1" --arg b "$2" --arg c "$3" '{number: 7, merged_at: $m, base: {ref: $b}, merge_commit_sha: $c}'
}
case $2 in
"$repo/branches/"*)
    branch=${2#"$repo/branches/"}
    case $GH_STUB in
    protected) json=$(jq -n --arg b "$branch" '{name: $b, protected: true}') ;;
    unprotected) json=$(jq -n --arg b "$branch" '{name: $b, protected: false}') ;;
    error) echo "gh: Branch not found (HTTP 404)" >&2; exit 1 ;;
    null) json=$(jq -n --arg b "$branch" '{name: $b}') ;;
    other) json='{"name": "release/other", "protected": true}' ;;
    *) echo "stub gh: GH_STUB=$GH_STUB" >&2; exit 2 ;;
    esac
    ;;
"$repo/commits/"*/pulls)
    sha=${2#"$repo/commits/"}
    sha=${sha%/pulls}
    when='"2026-12-01T00:00:00Z"'
    case $GH_PULLS in
    merged) json=$( { pr null main 0000; pr "$when" "$GH_PULLS_BASE" "$sha"; } | jq -s .) ;;
    list)
        case " $GH_PULLS_MERGED " in
        *" $sha "*) json=$(pr "$when" "$GH_PULLS_BASE" "$sha" | jq -s .) ;;
        *) json='[]' ;;
        esac
        ;;
    none) json='[]' ;;
    open) json=$(pr null "$GH_PULLS_BASE" "$sha" | jq -s .) ;;
    otherbase) json=$(pr "$when" main "$sha" | jq -s .) ;;
    othersha) json=$(pr "$when" "$GH_PULLS_BASE" 1111111111111111111111111111111111111111 | jq -s .) ;;
    error) echo "gh: Server Error (HTTP 502)" >&2; exit 1 ;;
    *) echo "stub gh: GH_PULLS=$GH_PULLS" >&2; exit 2 ;;
    esac
    ;;
*) echo "stub gh: unexpected path $2" >&2; exit 2 ;;
esac
printf '%s\n' "$json" | jq -r "$4"
STUB
chmod +x "$tmp/bin/gh"
export GH_STUB_LOG=$tmp/gh.log GITHUB_REPOSITORY=example/conch GH_PULLS_BASE=release/conchd/1.2.3

repo=$tmp/repo
git init -q "$repo"
git -C "$repo" config user.email t@example.invalid
git -C "$repo" config user.name t
commit() { echo "$1" >"$repo/$1" && git -C "$repo" add -A && git -C "$repo" commit -q -m "$1"; }
commit one
git -C "$repo" branch -M main
git init -q --bare "$tmp/origin.git"
git -C "$repo" remote add origin "$tmp/origin.git"
git -C "$repo" push -q origin main

run() { # run <GH_STUB>: sets out and rc, for HEAD of $repo (GH_PULLS: none unless set; GH_PULLS_MERGED)
    : >"$GH_STUB_LOG"
    set +e
    out=$(cd "$repo" && GH_STUB=$1 GH_PULLS=${GH_PULLS:-none} GH_PULLS_MERGED=${GH_PULLS_MERGED:-} PATH="$tmp/bin:$PATH" "$guard" 2>&1)
    rc=$?
    set -e
}
accepts() { # accepts <GH_STUB> <what the message holds> <case>
    run "$1"
    [ "$rc" = 0 ] || fail "$3 was refused: $out"
    case $out in *"$2"*) ;; *) fail "$3 was accepted, but not for '$2': $out" ;; esac
}
refuses() { # refuses <GH_STUB> <what the message holds> <case>
    run "$1"
    [ "$rc" != 0 ] || fail "$3 was accepted: $out"
    case $out in *"$2"*) ;; *) fail "$3 was refused, but not for '$2': $out" ;; esac
}

# On main: accepted, and the API is not asked.
accepts error "is on origin/main" "a commit on main"
[ ! -s "$GH_STUB_LOG" ] || fail "a commit on main asked the API: $(cat "$GH_STUB_LOG")"

# A hotfix commit with one parent, as a squash merge makes it, on a branch cut
# at main, pushed only to release/conchd/1.2.3 (a nested name).
git -C "$repo" checkout -q -b hotfix
commit two
git -C "$repo" push -q origin HEAD:refs/heads/release/conchd/1.2.3
sha=$(git -C "$repo" rev-parse HEAD)
# The squash commit of a pull request merged into the protected branch: OK.
GH_PULLS=merged accepts protected "every commit under it down to origin/main (1 in all) are pull requests merged into release/conchd/1.2.3, which is protected" \
    "the squash commit of a pull request into a protected release branch"
grep -qxF "api repos/example/conch/branches/release/conchd/1.2.3 --jq .name + \" \" + (.protected | tostring)" "$GH_STUB_LOG" ||
    fail "the branch API call was not for the release branch: $(cat "$GH_STUB_LOG")"
grep -qF "api repos/example/conch/commits/$sha/pulls --jq " "$GH_STUB_LOG" ||
    fail "the pull request API call was not for the commit: $(cat "$GH_STUB_LOG")"
# On a protected branch, but not the merge commit of a pull request merged
# into it (pushed directly, say): refused, whichever way it falls short.
for pulls in none open otherbase othersha; do
    GH_PULLS=$pulls refuses protected "refused: release/conchd/1.2.3(${sha:0:7}" \
        "a commit on a protected release branch with pull requests '$pulls'"
done
GH_PULLS=error refuses protected "could not read the pull requests of" "a pull request API error"
GH_PULLS=merged refuses unprotected "refused: release/conchd/1.2.3(unprotected)" "a commit on an unprotected release branch"
grep -q /pulls "$GH_STUB_LOG" && fail "an unprotected branch's pull requests were asked for"
GH_PULLS=merged refuses error "could not read release/conchd/1.2.3 from the GitHub API" "a branch API error"
GH_PULLS=merged refuses null "is not \"release/conchd/1.2.3 true\"" "an answer without the protected field"
GH_PULLS=merged refuses other "is not \"release/conchd/1.2.3 true\"" "an answer for another branch"
(unset GITHUB_REPOSITORY && GH_PULLS=merged run protected && [ "$rc" != 0 ]) ||
    fail "a release branch was checked without GITHUB_REPOSITORY"

# A second pull request, merged with a merge commit (two parents) on top.
git -C "$repo" checkout -q -b side main
commit side
git -C "$repo" checkout -q hotfix
git -C "$repo" merge -q --no-ff -m "Merge pull request #8" side
merge=$(git -C "$repo" rev-parse HEAD)
git -C "$repo" push -q origin HEAD:refs/heads/release/conchd/1.2.3
# A chain of two merged pull requests: OK, and both were asked about.
GH_PULLS=list GH_PULLS_MERGED="$sha $merge" accepts protected "(2 in all) are pull requests merged into release/conchd/1.2.3" \
    "a chain of two pull requests merged into a protected release branch"
grep -qF "commits/$sha/pulls" "$GH_STUB_LOG" || fail "the commit under the merge commit was not asked about"
# The review's case: the branch was created by a direct push at an unreviewed
# commit (two) and a reviewed pull request merged on top. The tag is that
# pull request's merge commit, but the commit under it is nobody's: refused.
GH_PULLS=list GH_PULLS_MERGED="$merge" refuses protected "${sha:0:7} is not the merge commit of a pull request merged into it" \
    "a merged pull request on top of an unreviewed commit"

# Once origin deletes the branch, the stale remote-tracking ref is pruned.
git -C "$tmp/origin.git" branch -q -D release/conchd/1.2.3
GH_PULLS=merged refuses protected "is not on origin/main, nor reached from it only through pull requests merged into a protected release/** branch" "a commit on a deleted release branch"

# An arbitrary branch, even one the API would call protected, is never asked.
git -C "$repo" push -q origin HEAD:refs/heads/feature/x HEAD:refs/heads/releasex/y
GH_PULLS=merged refuses protected "is not on origin/main, nor reached from it only through pull requests merged into a protected release/** branch" "a commit on an arbitrary branch"
[ ! -s "$GH_STUB_LOG" ] || fail "an arbitrary branch asked the API: $(cat "$GH_STUB_LOG")"

# A chain longer than the bound is refused, though every commit in it is a
# merged pull request's.
git -C "$repo" checkout -q -b long main
for i in $(seq 1 51); do commit "long$i"; done
git -C "$repo" push -q origin HEAD:refs/heads/release/conchd/1.2.3
GH_PULLS=merged refuses protected "more than 50 commits between origin/main" "a chain of 51 commits"

# A chain that never reaches main (a branch with no history in common).
git -C "$repo" checkout -q --orphan orphan
commit orphan
git -C "$repo" push -q -f origin HEAD:refs/heads/release/conchd/1.2.3
GH_PULLS=merged refuses protected "never reaches origin/main" "a chain with no main commit under it"
git -C "$repo" push -q origin :refs/heads/release/conchd/1.2.3

# An unreachable origin fails closed, even for a commit on main.
git -C "$repo" checkout -q main
git -C "$repo" remote set-url origin "$tmp/missing.git"
refuses protected "cannot fetch" "an unreachable origin"
git -C "$repo" remote set-url origin "$tmp/origin.git"

# Merged to main later: accepted from main.
git -C "$repo" checkout -q hotfix
git -C "$repo" push -q origin HEAD:refs/heads/main
accepts error "is on origin/main" "a hotfix commit later on main"

if command -v shellcheck >/dev/null; then
    shellcheck scripts/release-ancestry-guard.sh scripts/release-ancestry-guard-test.sh ||
        fail "shellcheck"
elif [ -n "${CI:-}" ]; then
    fail "shellcheck is not installed (CI is set, so this is not a skip)"
else
    echo "release-ancestry-guard-test: shellcheck is not installed; skipped"
fi

echo "release-ancestry-guard-test: OK"
