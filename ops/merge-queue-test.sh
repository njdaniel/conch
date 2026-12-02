#!/usr/bin/env bash
# Tests for ops/merge-queue.sh (issue #2368) against a stubbed gh on PATH. The
# stub reads its world from files in $GH_STUB (PR list, timelines, required and
# per-SHA check runs, heads), logs every call to $GH_STUB/calls.log and never
# touches the network. Each case builds a fresh world.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
mq="$root/ops/merge-queue.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 count=0
fail() { echo "merge-queue-test: FAIL: $*"; fails=1; }
ok() { count=$((count + 1)); }

if command -v shellcheck >/dev/null; then
    shellcheck "$mq" "$0" || fail shellcheck
else
    fail 'shellcheck is not installed'
fi

mkdir -p "$tmp/bin"
cat >"$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
# Stub gh. State files live in $GH_STUB.
d=$GH_STUB
echo "$*" >>"$d/calls.log"
[[ -e $d/fail-all ]] && { echo "gh: boom" >&2; exit 1; }
args=" $* "
case "$1 $2" in
    "repo view") echo '{"nameWithOwner":"o/r"}' ;;
    "pr list") [[ -e $d/fail-list ]] && exit 1; cat "$d/prs.json" ;;
    "pr view")
        if [[ -e $d/head-$3 ]]; then h=$(cat "$d/head-$3"); else h=$(jq -r --argjson n "$3" '.[]|select(.number==$n)|.headRefOid' "$d/prs.json"); fi
        # A head that moves on its own after the first look.
        if [[ -e $d/move-$3 ]]; then cat "$d/move-$3" >"$d/head-$3"; rm "$d/move-$3"; fi
        echo "{\"headRefOid\":\"$h\"}" ;;
    "pr merge") [[ -e $d/merge-fails ]] && { echo "head branch was modified" >&2; exit 1; }; exit 0 ;;
    "pr comment" | "pr edit") exit 0 ;;
    "api "*)
        path=""
        for a in "$@"; do [[ $a == repos/* ]] && path=$a; done
        case $path in
            repos/o/r/labels/merge-queue) [[ -e $d/no-label ]] && exit 1; echo '{}' ;;
            */branches/main/protection/required_status_checks) cat "$d/required.json" ;;
            */issues/*/timeline) f="$d/timeline-$(basename "$(dirname "$path")")"; [[ -e $f ]] && cat "$f" || echo '[]' ;;
            */compare/main...*) sha=${path##*...}; b=0; [[ -e $d/behind-$sha ]] && b=$(cat "$d/behind-$sha"); echo "{\"behind_by\":$b}" ;;
            */pulls/*/update-branch)
                [[ $args == *" -X PUT "* ]] || exit 1
                n=$(basename "$(dirname "$path")")
                [[ -e $d/update-fails ]] && { echo "merge conflict" >&2; exit 1; }
                cp "$d/after-update-$n" "$d/head-$n"; echo '{}' ;;
            */commits/*/check-runs) sha=$(basename "$(dirname "$path")"); cat "$d/checks-$sha.json" ;;
            *) echo "stub gh: unhandled api $path" >&2; exit 1 ;;
        esac ;;
    *) echo "stub gh: unhandled: $*" >&2; exit 1 ;;
esac
STUB
chmod +x "$tmp/bin/gh"

S1=1111111111111111111111111111111111111111
S2=2222222222222222222222222222222222222222
S3=3333333333333333333333333333333333333333
S4=4444444444444444444444444444444444444444

# new_world: fresh $GH_STUB with required checks "check" and "gate".
new_world() {
    export GH_STUB="$tmp/w$count$RANDOM"
    mkdir -p "$GH_STUB"
    : >"$GH_STUB/calls.log"
    echo '{"contexts":["check"],"checks":[{"context":"gate"}]}' >"$GH_STUB/required.json"
}
# pr N SHA [labels...]: add a PR to the queue.
pr() {
    local n=$1 sha=$2 labels=$3
    local cur='[]'
    [[ -e $GH_STUB/prs.json ]] && cur=$(cat "$GH_STUB/prs.json")
    jq --argjson n "$n" --arg s "$sha" --arg l "$labels" '. + [{number:$n, headRefOid:$s, labels:([$l|split(",")[]|select(.!="")|{name:.}])}]' <<<"$cur" >"$GH_STUB/prs.json"
}
# checks SHA name:status:conclusion...
checks() {
    local sha=$1 shift_n=1 id=1 arr='[]' spec n st c
    shift $shift_n
    for spec in "$@"; do
        IFS=: read -r n st c <<<"$spec"
        arr=$(jq --arg n "$n" --arg s "$st" --arg c "$c" --argjson i "$id" '. + [{id:$i,name:$n,status:$s,conclusion:(if $c=="" then null else $c end)}]' <<<"$arr")
        id=$((id + 1))
    done
    jq -n --argjson a "$arr" '{check_runs:$a}' >"$GH_STUB/checks-$sha.json"
}
green() { checks "$1" check:completed:success gate:completed:success; }
labeled() { echo "[{\"event\":\"labeled\",\"label\":{\"name\":\"merge-queue\"},\"created_at\":\"$2\"}]" >"$GH_STUB/timeline-$1"; }
run() { rc=0; out=$(PATH="$tmp/bin:$PATH" MQ_POLL=0 CONCH_REPO=o/r "$mq" "$@" 2>&1) || rc=$?; }
log() { cat "$GH_STUB/calls.log"; }
expect() { # expect DESCRIPTION CONDITION...
    local desc=$1
    shift
    if "$@"; then ok; else fail "$desc"; echo "--- output:"; echo "$out"; echo "--- calls:"; log; fi
}
called() { log | grep -qF -- "$1"; }
not_called() { ! log | grep -qF -- "$1"; }
no_rerun() { ! log | grep -Eqi 'rerun|run rerun|workflow run|actions/runs|check-suites'; }

# 1. Green: merge with the head pinned, no re-run.
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
run --once
expect "green: exit 0" test "$rc" = 0
expect "green: merged with --match-head-commit $S1" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
expect "green: no re-run" no_rerun
expect "green: not commented or unlabeled" not_called "pr edit"

# 2. Red check: comment names it, label removed, never merged or re-run; next PR still handled.
new_world; pr 10 $S1 ""; pr 11 $S2 ""
checks $S1 check:completed:failure gate:completed:success; green $S2
labeled 10 2026-12-01T10:00:00Z; labeled 11 2026-12-01T11:00:00Z
run
expect "red: exit 0" test "$rc" = 0
expect "red: #10 not merged" not_called "pr merge 10"
expect "red: comment names the failing check" called "pr comment 10 --repo o/r --body merge-queue: not merged. Check failed on 111111111111: check (failure)."
expect "red: label removed" called "pr edit 10 --repo o/r --remove-label merge-queue"
expect "red: next PR merged" called "pr merge 11 --repo o/r --merge --match-head-commit $S2"
expect "red: no re-run" no_rerun

# 3. Head moves mid-wait: not merged.
new_world; pr 10 $S1 ""
checks $S1 check:in_progress: gate:completed:success
labeled 10 2026-12-01T10:00:00Z
echo $S3 >"$GH_STUB/move-10"
run
expect "moved head: not merged" not_called "pr merge"
expect "moved head: commented" called "The head moved from 111111111111 to 333333333333"
expect "moved head: unlabeled" called "pr edit 10 --repo o/r --remove-label merge-queue"

# 4. Approval-path without --authorized: reported, not merged, not touched.
new_world; pr 20 $S1 "approval-path"; green $S1; labeled 20 2026-12-01T10:00:00Z
run
expect "ap: reported ready" grep -q "#20 approval-path, READY FOR NICK" <<<"$out"
expect "ap: not merged" not_called "pr merge"
expect "ap: no comment or label change" not_called "pr edit"
expect "ap: exit 0" test "$rc" = 0

# 5. Approval-path with --authorized: merged, comment names the authorization.
new_world; pr 20 $S1 "approval-path"; green $S1; labeled 20 2026-12-01T10:00:00Z
run --authorized 20
expect "ap authorized: merged pinned" called "pr merge 20 --repo o/r --merge --match-head-commit $S1"
expect "ap authorized: comment names it" called "--authorized 20"
# 5b. --authorized for another PR does not authorize this one.
new_world; pr 20 $S1 "approval-path"; green $S1; labeled 20 2026-12-01T10:00:00Z
run --authorized 21
expect "ap other authorized: not merged" not_called "pr merge"

# 6. Behind branch: updated from main first, then merged on the new head.
new_world; pr 10 $S1 ""; echo 3 >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-10"
green $S2; labeled 10 2026-12-01T10:00:00Z
run
expect "behind: update-branch called" called "api -X PUT repos/o/r/pulls/10/update-branch -f expected_head_sha=$S1"
expect "behind: merged on the new head" called "pr merge 10 --repo o/r --merge --match-head-commit $S2"
expect "behind: never merged the old head" not_called "--match-head-commit $S1"
expect "behind: no force-push" no_rerun
# 6b. Update conflict: failed and unlabeled.
new_world; pr 10 $S1 ""; echo 3 >"$GH_STUB/behind-$S1"; : >"$GH_STUB/update-fails"; green $S1; labeled 10 2026-12-01T10:00:00Z
run
expect "conflict: not merged" not_called "pr merge"
expect "conflict: unlabeled" called "pr edit 10 --repo o/r --remove-label merge-queue"

# 7. Dry run: nothing changes.
new_world; pr 10 $S1 ""; pr 20 $S2 "approval-path"; echo 2 >"$GH_STUB/behind-$S1"; green $S1; green $S2
labeled 10 2026-12-01T10:00:00Z; labeled 20 2026-12-01T11:00:00Z
run --dry-run
expect "dry-run: exit 0" test "$rc" = 0
expect "dry-run: prints the plan" grep -q "#10 \[dry-run\]" <<<"$out"
expect "dry-run: no write calls" bash -c "! grep -E '^(pr (merge|comment|edit)|api -X)' '$GH_STUB/calls.log'"

# 8. gh error: stops, merges nothing.
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z; : >"$GH_STUB/fail-list"
run
expect "gh error (list): exit 1" test "$rc" = 1
expect "gh error (list): nothing merged" not_called "pr merge"
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z; : >"$GH_STUB/fail-all"
run
expect "gh error (all): exit 1" test "$rc" = 1
expect "gh error (all): nothing merged" not_called "pr merge"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z   # no check-runs file: the stub's cat fails
run
expect "gh error (checks): exit 1" test "$rc" = 1
expect "gh error (checks): nothing merged" not_called "pr merge"

# 9. Order: oldest label first, whatever the PR number.
new_world; pr 30 $S1 ""; pr 31 $S2 ""; green $S1; green $S2
labeled 30 2026-12-01T12:00:00Z; labeled 31 2026-12-01T09:00:00Z
run
expect "order: #31 merged before #30" bash -c "[ \$(grep -n 'pr merge' '$GH_STUB/calls.log' | head -1 | grep -c 'merge 31') = 1 ]"

# 10. Timeout: pending checks past the limit fail the PR.
new_world; pr 10 $S1 ""; checks $S1 check:in_progress: gate:completed:success; labeled 10 2026-12-01T10:00:00Z
run --timeout 0
expect "timeout: not merged" not_called "pr merge"
expect "timeout: comment says so" called "Timed out after 0s"

# 11. Checks of another SHA are ignored; a required check that never ran is pending (timeout).
new_world; pr 10 $S1 ""; checks $S1 check:completed:success; checks $S4 check:completed:success gate:completed:success
labeled 10 2026-12-01T10:00:00Z
run --timeout 0
expect "missing required check: not merged" not_called "pr merge"
expect "missing required check: named" called "gate (not reported yet)"

# 11b. Non-required checks count: red, cancelled, still running.
new_world; pr 10 $S1 ""; checks $S1 check:completed:success gate:completed:success web-e2e:completed:failure; labeled 10 2026-12-01T10:00:00Z
run
expect "red non-required: not merged" not_called "pr merge"
expect "red non-required: named" called "web-e2e (failure)"
new_world; pr 10 $S1 ""; checks $S1 check:completed:success gate:completed:success desktop-smoke:completed:cancelled; labeled 10 2026-12-01T10:00:00Z
run
expect "cancelled non-required: not merged" not_called "pr merge"
expect "cancelled non-required: named" called "desktop-smoke (cancelled)"
new_world; pr 10 $S1 ""; checks $S1 check:completed:success gate:completed:success web-e2e:in_progress:; labeled 10 2026-12-01T10:00:00Z
run --timeout 0
expect "running non-required: waited for" called "Timed out after 0s"
expect "running non-required: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; checks $S1 check:completed:success gate:completed:success web-e2e:completed:skipped lint:completed:neutral; labeled 10 2026-12-01T10:00:00Z
run
expect "skipped and neutral non-required: merged" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
expect "no re-run" no_rerun

# 12. Merge refused (a head that moved after the last look): failed, not fatal.
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z; : >"$GH_STUB/merge-fails"
run
expect "merge refused: unlabeled" called "pr edit 10 --repo o/r --remove-label merge-queue"
expect "merge refused: exit 0" test "$rc" = 0

# 13. The label must exist; no required checks refuses.
new_world; pr 10 $S1 ""; green $S1; : >"$GH_STUB/no-label"
run
expect "no label: exit 1 and says so" bash -c "[ $rc = 1 ] && grep -q \"label 'merge-queue' does not exist\" <<<\"\$1\"" _ "$out"
echo '{"contexts":[]}' >"$GH_STUB/required.json"; rm "$GH_STUB/no-label"
run
expect "no required checks: refuses" test "$rc" = 1
expect "no required checks: nothing merged" not_called "pr merge"

# 14. Bad usage.
new_world
run --authorized x
expect "bad --authorized: exit 2" test "$rc" = 2

if ((fails)); then
    echo "merge-queue-test: FAILED"
    exit 1
fi
echo "merge-queue-test: $count checks passed"
