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

# The stub gh: `gh api repos/<repo>/branches/<branch> --jq ...` prints what
# GH_STUB says, and logs every call. GH_STUB: protected, unprotected,
# error (an HTTP 404, exit 1), null (no protected field) or other (another
# branch's name).
mkdir -p "$tmp/bin"
cat >"$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
echo "$*" >>"$GH_STUB_LOG"
[ "$1" = api ] || { echo "stub gh: unexpected $*" >&2; exit 2; }
want="repos/$GITHUB_REPOSITORY/branches/"
case $2 in "$want"*) branch=${2#"$want"} ;; *) echo "stub gh: unexpected path $2" >&2; exit 2 ;; esac
case $GH_STUB in
protected) echo "$branch true" ;;
unprotected) echo "$branch false" ;;
error) echo "gh: Branch not found (HTTP 404)" >&2; exit 1 ;;
null) echo " null" ;;
other) echo "release/other true" ;;
*) echo "stub gh: GH_STUB=$GH_STUB" >&2; exit 2 ;;
esac
STUB
chmod +x "$tmp/bin/gh"
export GH_STUB_LOG=$tmp/gh.log GITHUB_REPOSITORY=example/conch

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

run() { # run <GH_STUB>: sets out and rc, for HEAD of $repo
    : >"$GH_STUB_LOG"
    set +e
    out=$(cd "$repo" && GH_STUB=$1 PATH="$tmp/bin:$PATH" "$guard" 2>&1)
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

# A hotfix commit, pushed only to release/conchd/1.2.3 (a nested name).
git -C "$repo" checkout -q -b hotfix
commit two
git -C "$repo" push -q origin HEAD:refs/heads/release/conchd/1.2.3
accepts protected "is on release/conchd/1.2.3, which is protected" "a commit on a protected release branch"
grep -qxF "api repos/example/conch/branches/release/conchd/1.2.3 --jq .name + \" \" + (.protected | tostring)" "$GH_STUB_LOG" ||
    fail "the API call was not for the release branch: $(cat "$GH_STUB_LOG")"
refuses unprotected "refused: release/conchd/1.2.3(unprotected)" "a commit on an unprotected release branch"
refuses error "could not read release/conchd/1.2.3 from the GitHub API" "an API error"
refuses null "is not \"release/conchd/1.2.3 true\"" "an answer without the protected field"
refuses other "is not \"release/conchd/1.2.3 true\"" "an answer for another branch"
(unset GITHUB_REPOSITORY && run protected && [ "$rc" != 0 ]) ||
    fail "a release branch was checked without GITHUB_REPOSITORY"

# Once origin deletes the branch, the stale remote-tracking ref is pruned.
git -C "$tmp/origin.git" branch -q -D release/conchd/1.2.3
refuses protected "is not on origin/main or a protected release/** branch" "a commit on a deleted release branch"

# An arbitrary branch, even one the API would call protected, is never asked.
git -C "$repo" push -q origin HEAD:refs/heads/feature/x HEAD:refs/heads/releasex/y
refuses protected "is not on origin/main or a protected release/** branch" "a commit on an arbitrary branch"
[ ! -s "$GH_STUB_LOG" ] || fail "an arbitrary branch asked the API: $(cat "$GH_STUB_LOG")"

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
