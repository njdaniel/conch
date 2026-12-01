#!/usr/bin/env bash
# ops/worktree-gc.sh (issue #2355) over a temporary repo with a bare "origin"
# and a linked worktree in each state the issue names. gh is a local stub that
# prints PR states; this suite never contacts GitHub or touches this checkout.
set -euo pipefail
source_root=$(cd "$(dirname "$0")/.." && pwd)
gc="$source_root/ops/worktree-gc.sh"
tmp=$(mktemp -d)
busy_pid=''
cleanup() {
    [[ -z $busy_pid ]] || kill "$busy_pid" 2>/dev/null || true
    [[ ! -f $tmp/mock/late.pid ]] || kill "$(cat "$tmp/mock/late.pid")" 2>/dev/null || true
    rm -rf "$tmp"
}
trap cleanup EXIT
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

if command -v shellcheck >/dev/null; then
    shellcheck "$gc" "$0" || fail 'shellcheck'
else
    fail 'shellcheck is not installed'
fi

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=Fixture GIT_COMMITTER_EMAIL=fixture@example.invalid
mock="$tmp/mock"
mkdir -p "$mock" "$tmp/bin"
# PR states come from $mock/prs, one "BRANCH STATE" per line; the branch
# gh-fails makes gh exit non-zero, as a network or auth failure would.
cat > "$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$MOCK/calls"
[[ $1 == pr && $2 == list ]] || { echo "unexpected gh call: $*" >&2; exit 90; }
head=''
while [[ $# -gt 0 ]]; do
    if [[ $1 == --head ]]; then head=$2; fi
    shift
done
[[ $head != gh-fails ]] || { echo 'HTTP 502' >&2; exit 1; }
[[ $head != gh-garbage ]] || { echo '<html>rate limited</html>'; exit 0; }
awk -v head="$head" '$1 == head { printf "%s{\"state\":\"%s\"}", n++ ? "," : "[", $2 }
    END { print n ? "]" : "[]" }' "$MOCK/prs"
STUB
chmod +x "$tmp/bin/gh"
export GH="$tmp/bin/gh" MOCK="$mock"
: > "$mock/calls"

git init -q --bare --initial-branch=main "$tmp/origin.git"
git clone -q "$tmp/origin.git" "$tmp/repo" 2>/dev/null
repo="$tmp/repo"
printf 'fixture\n' > "$repo/README"
printf '.gocache/\n/.worktree-keep\n' > "$repo/.gitignore"
git -C "$repo" add README .gitignore
git -C "$repo" commit -qm seed
git -C "$repo" push -q origin main
wts="$repo/.claude/worktrees"
mkdir -p "$wts"

# new_wt NAME BRANCH: a worktree on a new branch from origin/main.
new_wt() { git -C "$repo" worktree add -q -b "$2" "$wts/$1" origin/main 2>/dev/null; }
commit_in() { printf '%s\n' "$2" > "$1/work-$2"; git -C "$1" add "work-$2"; git -C "$1" commit -qm "$2"; }
pr() { printf '%s %s\n' "$1" "$2" >> "$mock/prs"; }
: > "$mock/prs"

# Removable: merged PR, pushed, clean.
new_wt merged issue-1/merged; commit_in "$wts/merged" one
git -C "$wts/merged" push -q -u origin issue-1/merged; pr issue-1/merged MERGED
# Removable: closed PR, pushed without -u (its upstream is origin/main).
new_wt closed issue-2/closed; commit_in "$wts/closed" two
git -C "$wts/closed" push -q origin issue-2/closed; pr issue-2/closed CLOSED
# Removable: merged and auto-deleted, so no remote branch and no PR; a path
# with spaces. Its HEAD is in origin/main.
new_wt 'merged deleted' issue-3/deleted; commit_in "$wts/merged deleted" three
git -C "$wts/merged deleted" push -q origin HEAD:main
# Kept: squash-merged and deleted: the PR is merged but HEAD is in no remote ref.
new_wt squashed issue-4/squashed; commit_in "$wts/squashed" four; pr issue-4/squashed MERGED
# Kept: modified tracked file.
new_wt dirty issue-5/dirty; pr issue-5/dirty MERGED
printf 'changed\n' >> "$wts/dirty/README"
# Kept: committed on top of what was pushed.
new_wt unpushed issue-6/unpushed; commit_in "$wts/unpushed" six
git -C "$wts/unpushed" push -q -u origin issue-6/unpushed; commit_in "$wts/unpushed" six-more
pr issue-6/unpushed CLOSED
# Kept: open PR, even though everything is pushed.
new_wt open issue-7/open; commit_in "$wts/open" seven
git -C "$wts/open" push -q -u origin issue-7/open; pr issue-7/open OPEN
# Kept: a process has its cwd inside.
new_wt busy issue-8/busy; pr issue-8/busy MERGED
mkdir -p "$wts/busy/sub dir"
(cd "$wts/busy/sub dir" && exec sleep 300) &
busy_pid=$!
# Removable with --force: untracked scratch only; the notes are saved.
new_wt scratch issue-9/scratch; pr issue-9/scratch MERGED
mkdir -p "$wts/scratch/.tmp/run" "$wts/scratch/web/.tmp" "$wts/scratch/web/node_modules/.vite/deps" "$wts/scratch/.gocache/x"
printf 'notes\n' > "$wts/scratch/.tmp/run/notes.md"
printf 'x\n' > "$wts/scratch/web/.tmp/trace"
printf 'x\n' > "$wts/scratch/web/node_modules/.vite/deps/chunk.js"
printf 'x\n' > "$wts/scratch/.gocache/x/obj"
printf 'log\n' > "$wts/scratch/build output.log"
printf 'review\n' > "$wts/scratch/CODEX-REVIEW.md"
printf 'diff\n' > "$wts/scratch/fix.patch"
# Kept: a real untracked source file beside scratch.
new_wt source issue-10/source; pr issue-10/source MERGED
printf 'package x\n' > "$wts/source/new.go"
printf 'log\n' > "$wts/source/run.log"
# Kept: gh failed, so the PR state is unknown, though HEAD is in origin/main.
new_wt ghfail gh-fails
# Kept: detached scratch checkout not in main.
git -C "$repo" worktree add -q --detach "$wts/detached-local" origin/main 2>/dev/null
commit_in "$wts/detached-local" local
# Removable: detached checkout of origin/main, untouched for ten days.
git -C "$repo" worktree add -q --detach "$wts/detached-main" origin/main 2>/dev/null
old_gitdir=$(git -C "$wts/detached-main" rev-parse --absolute-git-dir)
find "$wts/detached-main" "$old_gitdir/HEAD" "$old_gitdir/logs/HEAD" -exec touch -h -d '10 days ago' {} +
# Kept: detached checkout of origin/main, active within the week (its
# checkout is old, but a file changed today).
git -C "$repo" worktree add -q --detach "$wts/detached-recent" origin/main 2>/dev/null
recent_gitdir=$(git -C "$wts/detached-recent" rev-parse --absolute-git-dir)
find "$wts/detached-recent" "$recent_gitdir/HEAD" "$recent_gitdir/logs/HEAD" -exec touch -h -d '10 days ago' {} +
touch "$wts/detached-recent/README"
# Kept: a .worktree-keep marker, though its PR is merged and all is pushed.
new_wt marked issue-14/marked; pr issue-14/marked MERGED
printf 'manual desktop run, ask Nick\n' > "$wts/marked/.worktree-keep"
# Kept: Claude Code settings name its path (the production deploy checkout).
git -C "$repo" worktree add -q --detach "$wts/deploy" origin/main 2>/dev/null
deploy_gitdir=$(git -C "$wts/deploy" rev-parse --absolute-git-dir)
find "$wts/deploy" "$deploy_gitdir/HEAD" "$deploy_gitdir/logs/HEAD" -exec touch -h -d '10 days ago' {} +
mkdir -p "$repo/.claude"
printf '{"permissions":{"allow":["Bash(%s/ops/conch-server:*)"]}}\n' "$wts/deploy" > "$repo/.claude/settings.local.json"
# A name that is only the start of a named path does not count: dep is removable.
git -C "$repo" worktree add -q --detach "$wts/dep" origin/main 2>/dev/null
old2_gitdir=$(git -C "$wts/dep" rev-parse --absolute-git-dir)
find "$wts/dep" "$old2_gitdir/HEAD" "$old2_gitdir/logs/HEAD" -exec touch -h -d '10 days ago' {} +
# Kept: a claims branch, though it is in origin/main.
git -C "$repo" worktree add -q -b agent-claims/issue-11 "$wts/claims" origin/main 2>/dev/null
# Kept: a local claim receipt names its branch, though it is in origin/main.
new_wt claimed issue-12/claimed
mkdir -p "$repo/.git/conch-claims"
printf '{"branch":"issue-12/claimed","issue":12}\n' > "$repo/.git/conch-claims/issue-12.json"
# Kept: locked.
new_wt locked issue-13/locked; git -C "$repo" worktree lock "$wts/locked"

# Kept: gh answered with something that is not a PR list.
new_wt ghgarbage gh-garbage
# Kept: one open and one merged PR on the same branch.
new_wt mixed issue-16/mixed; pr issue-16/mixed MERGED; pr issue-16/mixed OPEN
# Kept: git status fails (a corrupt index), though the PR is merged; the
# untracked source file in it must survive.
new_wt corrupt issue-17/corrupt; pr issue-17/corrupt MERGED
printf 'package x\n' > "$wts/corrupt/work.go"
printf 'not an index' > "$(git -C "$wts/corrupt" rev-parse --absolute-git-dir)/index"
# Kept, and the run goes on: an unborn (orphan) HEAD.
git -C "$repo" worktree add -q --detach "$wts/orphan" origin/main 2>/dev/null
git -C "$wts/orphan" checkout -q --orphan issue-18/orphan
# Kept: markers that are a broken link or a directory still count.
new_wt marklink issue-19/marklink; pr issue-19/marklink MERGED
ln -s "$tmp/moved-away" "$wts/marklink/.worktree-keep"
new_wt markdir issue-20/markdir; pr issue-20/markdir MERGED
mkdir "$wts/markdir/.worktree-keep"
# Kept: an unreadable claim receipt keeps its issue's branches.
new_wt badclaim issue-21/badclaim
printf '{"branch":"issue-21/bad' > "$repo/.git/conch-claims/issue-21.json"
# Removable at the dry run, but WORKTREE_GC_TEST_HOOK (below) changes them
# between the checks and the removal: a source file appears in a scratch-only
# worktree, and a process starts in a clean one.
new_wt latefile issue-22/latefile; pr issue-22/latefile MERGED
printf 'log\n' > "$wts/latefile/run.log"
new_wt latebusy issue-23/latebusy; pr issue-23/latebusy MERGED
cat > "$tmp/bin/hook" <<'HOOK'
#!/usr/bin/env bash
case "${1##*/}" in
    latefile) printf 'package late\n' > "$1/late.go" ;;
    latebusy) (cd "$1" && exec sleep 300) </dev/null >/dev/null 2>&1 & printf '%s' "$!" > "$MOCK/late.pid" ;;
esac
HOOK
chmod +x "$tmp/bin/hook"

run() { (cd "$repo" && bash "$gc" "$@"); }
# verdict OUTPUT PATH: the verdict on the line ending in that path.
verdict() {
    local line
    while IFS= read -r line; do
        if [[ $line == *" $2" ]]; then printf '%s\n' "${line%% *}"; return; fi
    done < "$1"
    printf 'missing\n'
}
expect() {
    local out=$1 want=$2 name=$3 got
    got=$(verdict "$out" "$wts/$name")
    [[ $got == "$want" ]] || { cat "$out" >&2; fail "$name: want $want, got $got"; }
}
removable=(merged closed 'merged deleted' scratch detached-main dep)
late=(latefile latebusy)
kept=(squashed dirty unpushed open busy source ghfail detached-local claims claimed locked
    detached-recent marked deploy ghgarbage mixed corrupt orphan marklink markdir badclaim)

# The recent-activity guard: the branch worktrees were just checked out.
run > "$tmp/recent.out"
for name in merged closed 'merged deleted' scratch; do expect "$tmp/recent.out" keep "$name"; done
grep -q 'recently checked out or committed' "$tmp/recent.out" || fail 'no recent-activity reason'
printf 'ok: recently checked-out worktrees are kept\n'

run --min-age 0 > "$tmp/dry.out"
for name in "${removable[@]}" "${late[@]}"; do expect "$tmp/dry.out" remove "$name"; done
for name in "${kept[@]}"; do expect "$tmp/dry.out" keep "$name"; done
[[ $(verdict "$tmp/dry.out" "$repo") == keep ]] || fail 'main checkout not kept'
for want in 'open PR' 'PR state unknown' 'modified tracked files: 1' 'ahead of its remote branch' \
    'untracked non-scratch files: new.go' 'a process has its cwd inside' 'detached, HEAD not in origin/main' \
    'agent-claims branch' 'branch has a local claim receipt' 'locked' 'no remote branch, HEAD not in origin/main' \
    'main checkout' '.worktree-keep marker: manual desktop run, ask Nick' 'path named in .claude/settings' \
    'detached, active recently: within 7 day(s)' 'git status failed' 'unborn or invalid HEAD' \
    '.worktree-keep marker: (unreadable)' 'unreadable claim receipt: issue-21/badclaim' \
    'Dry run: would remove 8 worktree(s)'; do
    grep -qF -- "$want" "$tmp/dry.out" || { cat "$tmp/dry.out" >&2; fail "dry run lacks: $want"; }
done
for name in "${removable[@]}" "${late[@]}" "${kept[@]}"; do [[ -d "$wts/$name" ]] || fail "dry run removed $name"; done
[[ $(grep -A1 "$wts/ghgarbage\$" "$tmp/dry.out" | tail -1) == *'PR state unknown'* ]] || fail 'garbage gh output not unknown'
[[ $(grep -A1 "$wts/mixed\$" "$tmp/dry.out" | tail -1) == *'open PR'* ]] || fail 'mixed PRs not open'
[[ $(grep -A1 "$wts/marklink\$" "$tmp/dry.out" | tail -1) == *'.worktree-keep marker'* ]] || fail 'broken-link marker ignored'
grep -q -- '--head issue-1/merged' "$mock/calls" || fail 'gh not asked by head branch'
if grep -q -- 'agent-claims' "$mock/calls"; then fail 'gh asked about a claims branch'; fi
printf 'ok: dry run lists verdicts and reasons and removes nothing\n'

# --path narrows to one worktree.
run --min-age 0 --no-fetch --path "$wts/merged deleted" > "$tmp/path.out"
[[ $(grep -c '^\(keep\|remove\) ' "$tmp/path.out") == 1 ]] || fail '--path listed more than one'
expect "$tmp/path.out" remove 'merged deleted'
# --detached-min-age 0 lets the recently active detached checkout go.
run --no-fetch --detached-min-age 0 --path "$wts/detached-recent" > "$tmp/path.out"
expect "$tmp/path.out" remove detached-recent

save="$tmp/saved notes"
WORKTREE_GC_TEST_HOOK="$tmp/bin/hook" run --min-age 0 --apply --save-dir "$save" > "$tmp/apply.out"
for name in "${removable[@]}"; do [[ ! -e "$wts/$name" ]] || fail "apply kept $name"; done
for name in "${kept[@]}" "${late[@]}"; do [[ -d "$wts/$name" ]] || fail "apply removed $name"; done
[[ -f "$wts/dirty/README" && -f "$wts/source/new.go" && -f "$wts/corrupt/work.go" ]]
[[ -f "$wts/latefile/late.go" && -f "$wts/latefile/run.log" ]] || fail 'late source file lost'
grep -q 'changed before removal; kept: untracked non-scratch files: late.go' "$tmp/apply.out" \
    || { cat "$tmp/apply.out" >&2; fail 'late source file not caught'; }
grep -q 'changed before removal; kept: a process has its cwd inside' "$tmp/apply.out" \
    || { cat "$tmp/apply.out" >&2; fail 'late process not caught'; }
notes="$save/.claude_worktrees_scratch"
[[ $(cat "$notes/CODEX-REVIEW.md") == review ]] || fail 'review note not saved'
[[ -f "$notes/fix.patch" && -f "$notes/.tmp/run/notes.md" ]] || fail 'notes not saved'
[[ ! -e "$notes/build output.log" ]] || fail 'saved a log'
grep -q '^Removed 6 worktree(s), freed [0-9.]*[KMGT]; kept 24$' "$tmp/apply.out" \
    || { cat "$tmp/apply.out" >&2; fail 'no freed-space report'; }
listed=$(git -C "$repo" worktree list --porcelain)
for name in "${removable[@]}"; do
    if grep -qxF "worktree $wts/$name" <<<"$listed"; then fail "$name still registered"; fi
done
# Branches are left alone; only the checkouts go.
git -C "$repo" rev-parse --verify -q refs/heads/issue-1/merged >/dev/null || fail 'branch deleted'
printf 'ok: apply removes only the removable, saves notes and reports space\n'

kill "$busy_pid"; wait "$busy_pid" 2>/dev/null || true; busy_pid=''
run --min-age 0 --no-fetch > "$tmp/idle.out"
expect "$tmp/idle.out" remove busy
printf 'ok: a worktree becomes removable once its process leaves\n'
printf 'PASS: worktree gc\n'
