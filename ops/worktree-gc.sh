#!/usr/bin/env bash
# Remove finished linked worktrees safely (issue #2355). A dry run by default:
# it lists every worktree with its verdict and reason and removes nothing.
# A worktree is removable only when its work is finished (PR merged or closed,
# or HEAD already in origin/main), nothing in it would be lost (no modified
# tracked file, nothing unpushed, untracked files scratch-only) and nothing is
# using it (no process has its cwd inside). Anything it cannot establish, such
# as a failed gh call, keeps the worktree.
set -euo pipefail
umask 077

usage() {
    cat <<'USAGE'
Usage:
  bash ops/worktree-gc.sh [--apply] [--save-dir DIR] [--path WORKTREE]
                         [--min-age MINUTES] [--detached-min-age DAYS] [--no-fetch]

Run from the Conch checkout. Without --apply nothing is changed except a
`git fetch origin` (skipped with --no-fetch); each worktree is listed with its
branch, PR state, modified tracked files, commits ahead of its remote, whether
a process is inside it, and a verdict with its reason.

  --apply          remove the removable worktrees, then `git worktree prune`
  --save-dir DIR   before removing, copy untracked *.md and *.patch files here
                   (default: <git-common-dir>/conch-worktree-gc/<timestamp>)
  --path WORKTREE  consider only this worktree (ops/issue-claim.sh uses it)
  --min-age MIN    keep worktrees checked out or committed to in the last MIN
                   minutes (default 60)
  --detached-min-age DAYS
                   keep detached checkouts with any activity (checkout, commit
                   or a file changed outside build dirs) in the last DAYS
                   days (default 7)
  --no-fetch       use the remote-tracking refs as they are

Never touched: the main checkout, locked worktrees, worktrees with a
.worktree-keep file at their root (write the reason in it), worktrees whose
path .claude/settings.json or .claude/settings.local.json names (a deploy
checkout, say), agent-claims/* branches, branches with an open PR, an unknown
PR state or a local claim receipt, and detached checkouts whose HEAD is not in
origin/main. GH names the gh binary (tests stub it).
USAGE
}
die() { printf 'worktree-gc: %s\n' "$*" >&2; exit 1; }

apply=false save_dir='' only='' fetch=true min_age=60 detached_days=7
while [[ $# -gt 0 ]]; do
    case "$1" in
        --apply) apply=true; shift ;;
        --no-fetch) fetch=false; shift ;;
        --save-dir|--path|--min-age|--detached-min-age)
            [[ $# -ge 2 && -n $2 ]] || die "missing value for $1"
            case "$1" in
                --save-dir) save_dir=$2 ;; --path) only=$2 ;;
                --min-age) [[ $2 =~ ^[0-9]+$ ]] || die '--min-age takes whole minutes'; min_age=$2 ;;
                --detached-min-age)
                    [[ $2 =~ ^[0-9]+$ ]] || die '--detached-min-age takes whole days'; detached_days=$2 ;;
            esac
            shift 2 ;;
        -h|--help) usage; exit 0 ;;
        *) usage >&2; exit 2 ;;
    esac
done
GH=${GH:-gh}

# Relative --path and --save-dir are the caller's, so resolve them first.
if [[ -n $only ]]; then
    [[ -d $only ]] || die "no such directory: $only"
    only=$(cd -- "$only" && pwd -P)
fi
if [[ -n $save_dir && $save_dir != /* ]]; then save_dir=$PWD/$save_dir; fi
root=$(git rev-parse --show-toplevel)
cd "$root"
common=$(cd "$(git rev-parse --git-common-dir)" && pwd)
tmpd=$(mktemp -d)
trap 'rm -rf "$tmpd"' EXIT
if [[ $fetch == true ]]; then
    # --no-prune, whatever fetch.prune says: a remote branch deleted after its
    # merge keeps its local remote-tracking ref, which proves it was pushed.
    git fetch --quiet --no-prune origin || printf 'worktree-gc: warning: fetch failed; using local refs\n' >&2
fi
main_ref=refs/remotes/origin/main
git rev-parse --verify --quiet "$main_ref^{commit}" >/dev/null || die "no $main_ref; fetch origin first"

# Branches named by this clone's claim receipts (ops/issue-claim.sh), read
# one receipt at a time. A receipt that does not parse fails closed: its
# issue number (from the file name) keeps every issue-N/* branch, and a
# receipt without one keeps every branch worktree.
load_claims() {
    local f b n
    claimed_branches='' broken_claims=''
    for f in "$common"/conch-claims/*.json; do
        [[ -e $f ]] || continue
        if b=$(jq -er '.branch | strings' -- "$f" 2>/dev/null); then
            claimed_branches+=$b$'\n'
        else
            n=${f##*/issue-}
            n=${n%.json}
            [[ $n =~ ^[0-9]+$ ]] || n='*'
            broken_claims+=$n$'\n'
        fi
    done
}
load_claims
# claim_reason BRANCH: prints why a claim receipt keeps BRANCH, if one does.
claim_reason() {
    local n
    if grep -qxF -- "$1" <<<"$claimed_branches"; then printf 'branch has a local claim receipt'; return; fi
    while IFS= read -r n; do
        [[ -n $n ]] || continue
        if [[ $n == '*' || $1 == issue-"$n"/* ]]; then printf 'unreadable claim receipt'; return; fi
    done <<<"$broken_claims"
}
# Claude Code settings that name a worktree's path (a permission rule for a
# deploy script, say) mean something outside Git depends on it. They are read
# from the main checkout once its record is seen.
settings=''
# named_in_settings PATH...: true when settings name one of the paths, or
# .claude/worktrees/<name> for one under the main checkout, as a whole name.
named_in_settings() {
    local p pat
    [[ -n $settings ]] || return 1
    for p in "$@"; do
        for pat in "$p" ".claude/worktrees/${p##*/}"; do
            [[ $pat == "$p" || $p == */.claude/worktrees/* ]] || continue
            pat=$(sed 's/[][\.*^$+?(){}|/]/\\&/g' <<<"$pat")
            if grep -qE -- "${pat}(\$|[^A-Za-z0-9._-])" <<<"$settings"; then return 0; fi
        done
    done
    return 1
}
# Newest activity in a worktree, in epoch seconds: its checkout or last
# commit, or any file changed outside build and dependency directories.
# Anything it cannot read counts as activity now, which keeps the worktree.
newest_activity() {
    local wt=$1 gitdir newest=0 t f
    gitdir=$(git -C "$wt" rev-parse --absolute-git-dir 2>/dev/null) || { date +%s; return; }
    for f in "$gitdir/HEAD" "$gitdir/logs/HEAD"; do
        t=$(stat -c %Y -- "$f" 2>/dev/null) || continue
        [[ $t -le $newest ]] || newest=$t
    done
    if [[ ${2:-} == files ]]; then
        t=$(find "$wt" \( -name .git -o -name target -o -name node_modules -o -name .gocache \
            -o -name dist -o -name bin \) -prune -o -type f -printf '%T@\n' 2>/dev/null \
            | awk '$1 > m { m = $1 } END { printf "%d", m }') || t=$(date +%s)
        [[ ${t:-0} -le $newest ]] || newest=$t
    fi
    printf '%s' "$newest"
}
# Every process cwd this user can read, resolved, one per line. Read at the
# start and again right before each removal.
snapshot_cwds() {
    busy_cwds=$(for p in /proc/[0-9]*; do readlink "$p/cwd" 2>/dev/null || true; done | sort -u)
}
snapshot_cwds
is_busy() {
    local wt=$1 cwd
    while IFS= read -r cwd; do
        [[ -n $cwd ]] || continue
        if [[ $cwd == "$wt" || $cwd == "$wt"/* ]]; then return 0; fi
    done <<<"$busy_cwds"
    return 1
}
in_main() { git merge-base --is-ancestor "$1" "$main_ref" 2>/dev/null; }
# Untracked, non-ignored files that may be thrown away with the worktree.
is_scratch() {
    local path=$1 base=${1##*/}
    case "/$path" in
        */.tmp/*|*/.gocache/*|*/node_modules/.vite/*) return 0 ;;
    esac
    case "$base" in
        *.log|*REVIEW*|*.patch) return 0 ;;
    esac
    return 1
}
# Aggregate PR state for a head branch: OPEN wins, then MERGED, then CLOSED;
# NONE when there is no PR; UNKNOWN when gh fails or answers nonsense.
pr_state() {
    local out
    if ! out=$("$GH" pr list --state all --head "$1" --limit 100 --json state 2>/dev/null); then
        printf 'UNKNOWN'; return
    fi
    jq -er 'if type != "array" then error("not a list")
        else [.[].state] as $s
        | if any($s[]; . == "OPEN") then "OPEN"
          elif any($s[]; . == "MERGED") then "MERGED"
          elif any($s[]; . == "CLOSED") then "CLOSED"
          elif length == 0 then "NONE"
          else error("unexpected state") end end' <<<"$out" 2>/dev/null || printf 'UNKNOWN'
}

# read_status WT: sets dirty (modified tracked files) and untracked (untracked,
# non-ignored files, one by one with -uall, so the scratch patterns see every
# path). Ignored files (voice/target, node_modules) do not count and go with
# the worktree. -z keeps names with spaces intact; a rename or copy is
# followed by its old path. Fails when git status fails: never "clean".
read_status() {
    local entry skip=false
    local -a entries=()
    dirty=- untracked=()
    git -C "$1" status --porcelain=v1 -z -uall > "$tmpd/status" 2>/dev/null || return 1
    mapfile -d '' -t entries < "$tmpd/status"
    dirty=0
    for entry in "${entries[@]}"; do
        if [[ $skip == true ]]; then skip=false; continue; fi
        if [[ $entry == '?? '* ]]; then untracked+=("${entry#?? }"); continue; fi
        dirty=$((dirty + 1))
        case "${entry:0:2}" in *R*|*C*) skip=true ;; esac
    done
}
# A .worktree-keep at the root, of any kind (a broken link or a directory
# too), keeps the worktree; its first line is the reason.
has_marker() { [[ -e $1/.worktree-keep || -L $1/.worktree-keep ]]; }
marker_text() {
    local t
    t=$(head -c 200 -- "$1/.worktree-keep" 2>/dev/null | head -n 1) || t='(unreadable)'
    printf '%s' "${t:-(no reason given)}"
}

# evaluate WT BRANCH HEAD: sets verdict (remove|keep), reason, kind (the
# reason without its details, for the summary), pr, dirty, ahead, busy, and
# the untracked files in the array untracked.
keep() { verdict=keep kind=$1 reason=$1${2:+: $2}; }
evaluate() {
    local wt=$1 branch=$2 head=$3 listed=${4:-$1} upstream remote merged_ok=false claim
    verdict=keep kind='' reason='' pr=- dirty=- ahead=- busy=no untracked=()
    if has_marker "$wt"; then keep '.worktree-keep marker' "$(marker_text "$wt")"; return; fi
    if named_in_settings "$listed" "$wt"; then keep 'path named in .claude/settings'; return; fi
    if is_busy "$wt"; then busy=yes; fi
    if [[ -n $branch ]]; then pr=$(pr_state "$branch"); fi
    git -C "$wt" rev-parse --git-dir >/dev/null 2>&1 || { keep 'not a readable checkout'; return; }
    # An unborn (orphan) HEAD lists as all zeros: nothing to compare, keep.
    git rev-parse --verify --quiet "$head^{commit}" >/dev/null || { keep 'unborn or invalid HEAD'; return; }
    read_status "$wt" || { keep 'git status failed'; return; }
    # Ahead of the remote: commits in HEAD that neither its remote branch
    # (origin/<branch>, or a remote upstream) nor origin/main has. With no
    # remote branch (say, merged and auto-deleted, its ref pruned), that is
    # HEAD being in origin/main.
    local -a remotes=()
    if [[ -n $branch ]]; then
        if git rev-parse --verify --quiet "refs/remotes/origin/$branch^{commit}" >/dev/null; then
            remotes+=("refs/remotes/origin/$branch")
        fi
        if upstream=$(git -C "$wt" rev-parse --symbolic-full-name '@{upstream}' 2>/dev/null) \
            && [[ $upstream == refs/remotes/* && $upstream != "$main_ref" ]] \
            && git rev-parse --verify --quiet "$upstream^{commit}" >/dev/null; then
            remotes+=("$upstream")
        fi
    fi
    remote=${remotes[0]:-}
    remote=${remote#refs/remotes/}
    ahead=$(git rev-list --count "$head" --not "${remotes[@]}" "$main_ref" 2>/dev/null) \
        || { ahead=- keep 'git rev-list failed'; return; }
    if in_main "$head"; then merged_ok=true; fi

    if [[ $busy == yes ]]; then keep 'a process has its cwd inside'; return; fi
    case "$pr" in
        OPEN) keep 'open PR'; return ;;
        UNKNOWN) keep 'PR state unknown (gh failed)'; return ;;
        MERGED|CLOSED) merged_ok=true ;;
    esac
    # A worker that has not edited anything yet looks finished (HEAD in
    # origin/main, clean) and a Claude worker keeps no process inside, so a
    # live claim receipt or a recent checkout/commit keeps the worktree.
    if [[ -n $branch ]]; then
        claim=$(claim_reason "$branch")
        if [[ -n $claim ]]; then keep "$claim" "$branch"; return; fi
    fi
    local f
    if [[ $(( $(date +%s) - $(newest_activity "$wt") )) -lt $((min_age * 60)) ]]; then
        keep 'recently checked out or committed' "within $min_age min"; return
    fi
    if [[ $merged_ok != true ]]; then
        if [[ -z $branch ]]; then keep 'detached, HEAD not in origin/main';
        else keep 'no merged or closed PR, HEAD not in origin/main'; fi
        return
    fi
    if [[ $dirty != 0 ]]; then keep 'modified tracked files' "$dirty"; return; fi
    if [[ $ahead != 0 ]]; then
        if [[ -n $remote ]]; then keep 'ahead of its remote branch' "$ahead commit(s) not in $remote or origin/main";
        else keep 'no remote branch, HEAD not in origin/main' "$ahead commit(s)"; fi
        return
    fi
    for f in "${untracked[@]}"; do
        if ! is_scratch "$f"; then keep 'untracked non-scratch files' "$f"; return; fi
    done
    # A detached checkout is often a hand-made dev or release setup: it goes
    # only after a week (--detached-min-age) without any activity in it.
    if [[ -z $branch && $(( $(date +%s) - $(newest_activity "$wt" files) )) -lt $((detached_days * 86400)) ]]; then
        keep 'detached, active recently' "within $detached_days day(s)"; return
    fi
    verdict=remove kind=''
    if [[ $pr == MERGED || $pr == CLOSED ]]; then reason="PR $pr, clean, pushed, idle";
    else reason='HEAD in origin/main, clean, idle'; fi
    if [[ ${#untracked[@]} -gt 0 ]]; then reason="$reason, ${#untracked[@]} scratch file(s)"; fi
}

kib_human() { awk -v k="$1" 'BEGIN { split("K M G T", u); i = 1
    while (k >= 1024 && i < 4) { k /= 1024; i++ } printf "%.1f%s", k, u[i] }'; }

stamp=$(date -u +%Y%m%dT%H%M%SZ)
[[ -n $save_dir ]] || save_dir="$common/conch-worktree-gc/$stamp"
# final_check WT HEAD SAVED...: the last look, immediately before removing,
# after the notes SAVED were copied: no process inside, no marker, git status
# readable with no modified file, every untracked file scratch and no note
# newer than the copy, HEAD unchanged. Sets untracked for the --force choice.
# WORKTREE_GC_TEST_HOOK, for tests only, runs first: it stands in for
# whatever starts in the worktree between the checks and the removal.
final_check() {
    local wt=$1 want=$2 f
    shift 2
    local -A saved=()
    for f in "$@"; do saved[$f]=1; done
    if [[ -n ${WORKTREE_GC_TEST_HOOK:-} ]]; then "$WORKTREE_GC_TEST_HOOK" "$wt" || true; fi
    snapshot_cwds
    if is_busy "$wt"; then keep 'a process has its cwd inside'; return 1; fi
    if has_marker "$wt"; then keep '.worktree-keep marker' "$(marker_text "$wt")"; return 1; fi
    read_status "$wt" || { keep 'git status failed'; return 1; }
    if [[ $dirty != 0 ]]; then keep 'modified tracked files' "$dirty"; return 1; fi
    for f in "${untracked[@]}"; do
        if ! is_scratch "$f"; then keep 'untracked non-scratch files' "$f"; return 1; fi
        case "$f" in
            *.md|*.patch) [[ -n ${saved[$f]:-} ]] || { keep 'note appeared after saving' "$f"; return 1; } ;;
        esac
    done
    [[ $(git -C "$wt" rev-parse --verify --quiet HEAD 2>/dev/null) == "$want" ]] \
        || { keep 'HEAD changed'; return 1; }
}
# Copy untracked *.md notes and *.patch files out before the worktree goes.
# A copy that fails keeps the worktree.
# Each worktree gets its own directory, named by its path with / as _.
save_notes() {
    local wt=$1 f dest n=0 name
    name=${wt#"$root"/}
    name=${name//\//_}
    for f in "${untracked[@]}"; do
        case "$f" in *.md|*.patch) ;; *) continue ;; esac
        dest="$save_dir/$name/$f"
        mkdir -p -- "$(dirname -- "$dest")" || return 1
        cp -p -- "$wt/$f" "$dest" || return 1
        n=$((n + 1))
    done
    [[ $n == 0 ]] || printf '       saved %d note(s) to %s\n' "$n" "$save_dir/$name"
}

removed=0 kept=0 failed=0 freed_kib=0
declare -A reasons=()
first=true
fixed() { verdict=keep kind=$1 reason=$1 pr=- dirty=- ahead=- busy=- untracked=(); }
# One worktree record from `git worktree list --porcelain -z`.
flush() {
    [[ -n $wt ]] || return 0
    local this=$wt is_main=$first real
    first=false
    # /proc cwds are resolved paths, so compare against the resolved path.
    real=$(cd "$this" 2>/dev/null && pwd -P) || real=$this
    if [[ $is_main == true ]]; then
        settings=$(cat -- "$this/.claude/settings.json" "$this/.claude/settings.local.json" 2>/dev/null || true)
    fi
    if [[ -n $only && $real != "$only" ]]; then return 0; fi
    if [[ $is_main == true ]]; then fixed 'main checkout'
    elif [[ $bare == true || $prunable == true ]]; then fixed 'prunable or bare (left to git worktree prune)'
    elif [[ $locked == true ]]; then fixed 'locked'
    elif [[ $branch == agent-claims/* ]]; then fixed 'agent-claims branch'
    else evaluate "$real" "$branch" "$head" "$this"
    fi
    printf '%-6s %-32s pr=%-7s dirty=%-3s ahead=%-3s busy=%-3s %s\n' \
        "$verdict" "${branch:-(detached)}" "$pr" "$dirty" "$ahead" "$busy" "$this"
    printf '       %s\n' "$reason"
    if [[ $verdict == keep ]]; then
        kept=$((kept + 1))
        reasons[$kind]=$(( ${reasons[$kind]:-0} + 1 ))
        return 0
    fi
    local kib
    kib=$(du -sk -- "$real" 2>/dev/null | awk '{print $1}') || true
    kib=${kib:-0}
    if [[ $apply != true ]]; then
        removed=$((removed + 1)) freed_kib=$((freed_kib + kib))
        return 0
    fi
    # du can take minutes on a large target: evaluate again from the start.
    load_claims
    snapshot_cwds
    head=$(git -C "$real" rev-parse --verify --quiet HEAD 2>/dev/null) || head=''
    branch=$(git -C "$real" symbolic-ref -q --short HEAD 2>/dev/null) || branch=''
    if [[ -n $head && $branch != agent-claims/* ]]; then evaluate "$real" "$branch" "$head" "$this";
    else keep 'HEAD changed while measuring'; fi
    if [[ $verdict == remove ]]; then
        if ! save_notes "$real"; then
            printf '       FAILED to save notes; kept\n' >&2
            failed=$((failed + 1)); return 0
        fi
        local -a copied=("${untracked[@]}")
        final_check "$real" "$head" "${copied[@]}" || true
    fi
    if [[ $verdict != remove ]]; then
        printf '       changed before removal; kept: %s\n' "$reason"
        kept=$((kept + 1))
        reasons[$kind]=$(( ${reasons[$kind]:-0} + 1 ))
        return 0
    fi
    # --force only when final_check found untracked files, all of them
    # scratch; a clean worktree goes without it.
    local -a force=()
    [[ ${#untracked[@]} -eq 0 ]] || force=(--force)
    if ! git worktree remove "${force[@]}" "$this"; then
        printf '       FAILED to remove; kept\n' >&2
        failed=$((failed + 1)); return 0
    fi
    removed=$((removed + 1)) freed_kib=$((freed_kib + kib))
}
# -z keeps paths with spaces or newlines intact. An empty field ends a
# record; the first record is the main checkout.
wt='' head='' branch='' locked=false prunable=false bare=false
while IFS= read -r -d '' field; do
    case "$field" in
        '') flush; wt='' head='' branch='' locked=false prunable=false bare=false ;;
        'worktree '*) wt=${field#worktree } ;;
        'HEAD '*) head=${field#HEAD } ;;
        'branch '*) branch=${field#branch refs/heads/} ;;
        bare) bare=true ;;
        locked|'locked '*) locked=true ;;
        prunable|'prunable '*) prunable=true ;;
    esac
done < <(git worktree list --porcelain -z)
flush

printf '\n'
if [[ $apply == true ]]; then
    git worktree prune
    printf 'Removed %d worktree(s), freed %s; kept %d' "$removed" "$(kib_human "$freed_kib")" "$kept"
    [[ $failed == 0 ]] || printf '; %d failed' "$failed"
    printf '\n'
else
    printf 'Dry run: would remove %d worktree(s), freeing %s; would keep %d. Re-run with --apply.\n' \
        "$removed" "$(kib_human "$freed_kib")" "$kept"
fi
for kind in "${!reasons[@]}"; do printf '  kept %4d  %s\n' "${reasons[$kind]}" "$kind"; done | sort -k2,2nr
[[ $failed == 0 ]]
