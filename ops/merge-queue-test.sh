#!/usr/bin/env bash
# Tests for ops/merge-queue.sh (issue #2368) against a stubbed gh on PATH. The
# stub reads its world from files in $GH_STUB (PR list, timelines, required,
# per-SHA check runs and suites, heads), logs every call to $GH_STUB/calls.log
# and never touches the network. Each case builds a fresh world.
# Keep jq variables and fixture strings literal.
# shellcheck disable=SC2016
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
# Stub gh. State files live in $GH_STUB. FAIL_MATCH makes any call whose
# arguments contain it fail. FAIL_TIMES limits how many matching calls fail.
d=$GH_STUB
echo "$*" >>"$d/calls.log"
[[ -e $d/fail-all ]] && { echo "gh: boom" >&2; exit 1; }
if [[ -n ${FAIL_MATCH:-} && " $* " == *"$FAIL_MATCH"* ]]; then
    failures=0; [[ -e $d/fail-match-count ]] && failures=$(cat "$d/fail-match-count")
    failures=$((failures + 1)); echo "$failures" >"$d/fail-match-count"
    if [[ -z ${FAIL_TIMES:-} || $failures -le $FAIL_TIMES ]]; then
        echo "gh: injected failure" >&2; exit 1
    fi
fi
args=" $* "
case "$1 $2" in
    "repo view") echo '{"nameWithOwner":"o/r"}' ;;
    "pr list") [[ -e $d/fail-list ]] && exit 1; cat "$d/prs.json" ;;
    "pr view")
        n=$3
        c=0; [[ -e $d/viewc-$n ]] && c=$(cat "$d/viewc-$n"); c=$((c + 1)); echo $c >"$d/viewc-$n"
        if [[ -e $d/view-$n-$c.json ]]; then cat "$d/view-$n-$c.json"; exit 0; fi
        if [[ -e $d/head-$n ]]; then h=$(cat "$d/head-$n"); else h=$("${JQ:-jq}" -r --argjson n "$n" '.[]|select(.number==$n)|.headRefOid' "$d/prs.json"); fi
        labels=$("${JQ:-jq}" -c --argjson n "$n" '.[]|select(.number==$n)|.labels' "$d/prs.json")
        st=OPEN; [[ -e $d/state-$n ]] && st=$(cat "$d/state-$n")
        # A head that moves on its own after the first look.
        if [[ -e $d/move-$n ]]; then cat "$d/move-$n" >"$d/head-$n"; rm "$d/move-$n"; fi
        echo "{\"state\":\"$st\",\"baseRefName\":\"main\",\"headRefOid\":\"$h\",\"labels\":$labels}" ;;
    "pr merge") [[ -e $d/merge-fails ]] && { echo "head branch was modified" >&2; exit 1; }; exit 0 ;;
    "pr comment" | "pr edit") exit 0 ;;
    "api "*)
        path=""
        for a in "$@"; do [[ $a == repos/* ]] && path=$a; done
        case $path in
            repos/o/r/labels/merge-queue) [[ -e $d/no-label ]] && exit 1; echo '{}' ;;
            */branches/main/protection/required_status_checks) cat "$d/required.json" ;;
            repos/o/r/branches/main) t=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa; [[ -e $d/main-tip ]] && t=$(cat "$d/main-tip"); echo "{\"commit\":{\"sha\":\"$t\"}}" ;;
            */issues/*/timeline)
                f="$d/timeline-$(basename "$(dirname "$path")")"
                if [[ -e $f ]]; then
                    cat "$f" || exit 1
                    if [[ -e $f-next ]]; then mv "$f-next" "$f"; fi
                else echo '[]'; fi ;;
            */compare/main...*)
                sha=${path##*...}; b=0
                if [[ -e $d/behind-$sha ]]; then
                    b=$(head -1 "$d/behind-$sha")
                    [[ $(wc -l <"$d/behind-$sha") -gt 1 ]] && sed -i 1d "$d/behind-$sha"
                fi
                echo "{\"behind_by\":$b}" ;;
            */pulls/*/update-branch)
                [[ $args == *" -X PUT "* ]] || exit 1
                n=$(basename "$(dirname "$path")")
                [[ -e $d/update-fails ]] && { echo "merge conflict" >&2; exit 1; }
                cp "$d/after-update-$n" "$d/head-$n"; echo '{}' ;;
            */commits/*/check-runs|*/commits/*/check-runs\?filter=all)
                sha=$(basename "$(dirname "$path")"); cat "$d/checks-$sha.json" ;;
            */commits/*/check-suites)
                sha=$(basename "$(dirname "$path")")
                if [[ -e $d/suites-$sha.json ]]; then cat "$d/suites-$sha.json"
                else echo '{"check_suites":[{"id":1,"created_at":"2026-12-01T08:00:00Z"}]}'; fi ;;
            */commits/*)
                sha=${path##*/}
                if [[ -e $d/commit-$sha.json ]]; then cat "$d/commit-$sha.json"
                else echo '{"commit":{"committer":{"date":"2026-12-01T09:00:00Z"}},"parents":[]}'; fi ;;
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
    local n=$1 sha=$2 labels=merge-queue${3:+,$3}
    local cur='[]'
    [[ -e $GH_STUB/prs.json ]] && cur=$(cat "$GH_STUB/prs.json")
    "${JQ:-jq}" --argjson n "$n" --arg s "$sha" --arg l "$labels" '. + [{number:$n, headRefOid:$s, labels:([$l|split(",")[]|select(.!="")|{name:.}])}]' <<<"$cur" >"$GH_STUB/prs.json"
}
# checks SHA name:status:conclusion[:started_at]...
checks() {
    local sha=$1 shift_n=1 id=1 arr='[]' spec n st c started_at
    shift $shift_n
    for spec in "$@"; do
        IFS=: read -r n st c started_at <<<"$spec"
        arr=$("${JQ:-jq}" --arg n "$n" --arg s "$st" --arg c "$c" --arg started_at "${started_at:-2026-12-01T08:00:00Z}" --argjson i "$id" '. + [{id:$i,check_suite:{id:$i},name:$n,status:$s,started_at:$started_at,pull_requests:[{number:10}],conclusion:(if $c=="" then null else $c end),app:{id:15368}}]' <<<"$arr")
        id=$((id + 1))
    done
    "${JQ:-jq}" -n --argjson a "$arr" '{check_runs:$a}' >"$GH_STUB/checks-$sha.json"
}
green() { checks "$1" check:completed:success gate:completed:success; }
ap_green() { checks "$1" check:completed:success gate:completed:success dogfood-check:completed:success; }
suites() { "${JQ:-jq}" -n --arg created "$2" '{check_suites:[{id:1,created_at:$created}]}' >"$GH_STUB/suites-$1.json"; }
labeled() { echo "[{\"event\":\"labeled\",\"label\":{\"name\":\"merge-queue\"},\"created_at\":\"$2\"}]" >"$GH_STUB/timeline-$1"; }
removed_label() { # Append a timeline page recording a label's addition and removal.
    cat >>"$1" <<JSON
[{"event":"labeled","label":{"name":"$2"},"created_at":"2026-12-01T10:01:00Z"},
 {"event":"unlabeled","label":{"name":"$2"},"created_at":"2026-12-01T10:02:00Z"}]
JSON
}
run() { rc=0; out=$(PATH="$tmp/bin:$PATH" MQ_POLL=0 MQ_READ_BACKOFF=0 CONCH_REPO=o/r timeout 20 "$mq" "$@" 2>&1) || rc=$?; }
log() { cat "$GH_STUB/calls.log"; }
expect() { # expect DESCRIPTION CONDITION...
    local desc=$1
    shift
    if "$@"; then ok; else fail "$desc"; echo "--- output:"; echo "$out"; echo "--- calls:"; log; fi
}
# Drain the log so pipefail preserves grep's match status.
called() { log | grep -F -- "$1" >/dev/null; }
not_called() { ! log | grep -F -- "$1" >/dev/null; }
no_rerun() { ! log | grep -Ei 'rerun|run rerun|workflow run|actions/runs' >/dev/null; }

child() { # child SHA PARENT1 PARENT2
    echo "{\"commit\":{\"committer\":{\"date\":\"2026-12-01T12:00:00Z\"},\"verification\":{\"verified\":true}},\"committer\":{\"login\":\"web-flow\"},\"parents\":[{\"sha\":\"$2\"},{\"sha\":\"$3\"}]}" >"$GH_STUB/commit-$1.json"
}
MT=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa

# 1. Green: merge with the head pinned, no re-run.
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
run --once
expect "green: exit 0" test "$rc" = 0
expect "green: merged with --match-head-commit $S1" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
expect "green: no re-run" no_rerun
expect "green: not commented or unlabeled" not_called "pr edit"
expect "never approval-path: no authorization comment" not_called "pr comment"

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
new_world; pr 20 $S1 "approval-path"; ap_green $S1; labeled 20 2026-12-01T10:00:00Z
run --authorized "20@$S1"
expect "ap authorized: merged pinned" called "pr merge 20 --repo o/r --merge --match-head-commit $S1"
expect "ap authorized: comment names it" called "--authorized 20@$S1"
# Removing approval-path leaves a stale green label check and its timeline events.
new_world; pr 20 $S1 ""; labeled 20 2026-12-01T10:00:00Z
checks $S1 check:completed:success gate:completed:success approval-path-label:completed:success dogfood-check:completed:success
removed_label "$GH_STUB/timeline-20" approval-path
run
expect "ap removed: exit 0" test "$rc" = 0
expect "ap removed: reported ready" grep -q "#20 approval-path, READY FOR NICK" <<<"$out"
expect "ap removed: not merged" not_called "pr merge"
: >"$GH_STUB/calls.log"
run --authorized "20@$S1"
expect "ap removed and authorized: merged pinned" called "pr merge 20 --repo o/r --merge --match-head-commit $S1"
expect "ap removed and authorized: comment names it" called "explicit authorization of that head (\`--authorized 20@$S1\`"
# 5b. --authorized for another PR does not authorize this one.
new_world; pr 20 $S1 "approval-path"; green $S1; labeled 20 2026-12-01T10:00:00Z
run --authorized "21@$S1"
expect "ap other authorized: not merged" not_called "pr merge"
# 5c. dogfood-check must be a successful GitHub Actions run on the exact authorized head.
new_world; pr 20 $S1 "approval-path"; checks $S1 check:completed:success gate:completed:success dogfood-check:completed:skipped; labeled 20 2026-12-01T10:00:00Z
run --authorized "20@$S1"
expect "ap dogfood skipped: not merged" not_called "pr merge 20"
expect "ap dogfood skipped: tells Nick how to run it" called "Nick: push a commit or re-run CI so dogfood-check runs with the approval-path label present."
expect "ap dogfood skipped: unlabeled" called "pr edit 20 --repo o/r --remove-label merge-queue"
new_world; pr 20 $S1 "approval-path"; green $S1; labeled 20 2026-12-01T10:00:00Z
run --authorized "20@$S1"
expect "ap dogfood missing: not merged" not_called "pr merge 20"
expect "ap dogfood missing: tells Nick how to run it" called "Nick: push a commit or re-run CI so dogfood-check runs with the approval-path label present."
expect "ap dogfood missing: unlabeled" called "pr edit 20 --repo o/r --remove-label merge-queue"
new_world; pr 20 $S1 "approval-path"; checks $S1 check:completed:success gate:completed:success dogfood-check:completed:failure; labeled 20 2026-12-01T10:00:00Z
run --authorized "20@$S1"
expect "ap dogfood failed: not merged" not_called "pr merge 20"
expect "ap dogfood failed: tells Nick how to run it" called "Nick: push a commit or re-run CI so dogfood-check runs with the approval-path label present."
expect "ap dogfood failed: unlabeled" called "pr edit 20 --repo o/r --remove-label merge-queue"
new_world; pr 20 $S1 "approval-path"; ap_green $S1; labeled 20 2026-12-01T10:00:00Z
"${JQ:-jq}" '(.check_runs[] | select(.name == "dogfood-check") | .app.id) = 999' "$GH_STUB/checks-$S1.json" >"$GH_STUB/dogfood.json"
mv "$GH_STUB/dogfood.json" "$GH_STUB/checks-$S1.json"
run --authorized "20@$S1"
expect "ap dogfood from another app: not merged" not_called "pr merge 20"
expect "ap dogfood from another app: unlabeled" called "pr edit 20 --repo o/r --remove-label merge-queue"
new_world; pr 20 $S1 "approval-path"; checks $S1 check:completed:success gate:completed:success dogfood-check:in_progress:; labeled 20 2026-12-01T10:00:00Z
run --authorized "20@$S1" --timeout 0
expect "ap dogfood in progress: not merged" not_called "pr merge 20"
expect "ap dogfood in progress: unlabeled" called "pr edit 20 --repo o/r --remove-label merge-queue"
new_world; pr 20 $S1 "approval-path"; echo 2 >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-20"
ap_green $S1; green $S2; child $S2 $S1 $MT; labeled 20 2026-12-01T10:00:00Z
run --authorized "20@$S1"
expect "ap dogfood on old head only: final head checked" called "api --paginate repos/o/r/commits/$S2/check-runs"
expect "ap dogfood on old head only: not merged" not_called "pr merge 20"
expect "ap dogfood on old head only: unlabeled" called "pr edit 20 --repo o/r --remove-label merge-queue"

# 5d. merge/nick needs authorization for the reviewed head and only the usual checks.
new_world; pr 20 $S1 "merge/nick"; green $S1; labeled 20 2026-12-01T10:00:00Z
run
expect "merge/nick: reported ready" grep -q "#20 merge/nick, READY FOR NICK" <<<"$out"
expect "merge/nick: not merged" not_called "pr merge"
expect "merge/nick: no label change" not_called "pr edit"
expect "merge/nick: no comment" not_called "pr comment"
expect "merge/nick: exit 0" test "$rc" = 0
run --authorized "20@$S3"
expect "merge/nick authorized at another head: not merged" not_called "pr merge"
run --authorized "20@$S1"
expect "merge/nick authorized: merged pinned without dogfood-check" called "pr merge 20 --repo o/r --merge --match-head-commit $S1"
expect "merge/nick authorized: comment names it" called "This merge/nick PR was merged on Nick's explicit authorization of that head (\`--authorized 20@$S1\`"

# The label still counts after removal, and authorization covers the queue's update.
new_world; pr 20 $S1 ""; green $S1; green $S2; labeled 20 2026-12-01T10:00:00Z
removed_label "$GH_STUB/timeline-20" merge/nick
echo 2 >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-20"
child $S2 $S1 $MT
run
expect "merge/nick removed: reported ready" grep -q "#20 merge/nick, READY FOR NICK" <<<"$out"
expect "merge/nick removed: no update or merge" not_called "update-branch"
expect "merge/nick removed: not merged" not_called "pr merge"
run --authorized "20@$S1"
expect "merge/nick authorized head updated: child merged without dogfood-check" called "pr merge 20 --repo o/r --merge --match-head-commit $S2"

# 6. Behind branch: updated from main first, then merged on the new head.
new_world; pr 10 $S1 ""; green $S1; echo 3 >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-10"
green $S2; labeled 10 2026-12-01T10:00:00Z; child $S2 $S1 $MT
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

# 11c. Only the gate's macOS exclusions are ignored, and never when required.
new_world; pr 10 $S1 ""; checks $S1 check:completed:success gate:completed:success voice-macos:completed:cancelled; labeled 10 2026-12-01T10:00:00Z
run
expect "excluded cancelled voice-macos: merged" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
new_world; pr 10 $S1 ""; checks $S1 check:completed:success gate:completed:success desktop-macos:completed:failure; labeled 10 2026-12-01T10:00:00Z
run
expect "excluded failed desktop-macos: merged" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
expect "excluded failed desktop-macos: logged" grep -q "ignoring excluded non-required check runs: desktop-macos (failure)" <<<"$out"
new_world; pr 10 $S1 ""; checks $S1 check:completed:success gate:completed:success voice-macos:in_progress:; labeled 10 2026-12-01T10:00:00Z
run
expect "excluded running voice-macos: merged without waiting" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
expect "excluded running voice-macos: logged" grep -q "not waiting for voice-macos (excluded from the gate)" <<<"$out"
new_world; pr 10 $S1 ""; checks $S1 check:completed:success gate:completed:success web-e2e:completed:cancelled; labeled 10 2026-12-01T10:00:00Z
run
expect "cancelled web-e2e: not merged" not_called "pr merge"
expect "cancelled web-e2e: named" called "web-e2e (cancelled)"
new_world; pr 10 $S1 ""; echo '{"contexts":["check","voice-macos"],"checks":[{"context":"gate"}]}' >"$GH_STUB/required.json"
checks $S1 check:completed:success gate:completed:success voice-macos:completed:failure; labeled 10 2026-12-01T10:00:00Z
run
expect "required failed voice-macos: not merged" not_called "pr merge"
expect "required failed voice-macos: named" called "voice-macos (failure)"
new_world; pr 10 $S1 ""; echo '{"contexts":["check","voice-macos"],"checks":[{"context":"gate"}]}' >"$GH_STUB/required.json"
checks $S1 check:completed:success gate:completed:success voice-macos:in_progress:; labeled 10 2026-12-01T10:00:00Z
run --timeout 0
expect "required running voice-macos: waited for" called "Timed out after 0s"
expect "required running voice-macos: not merged" not_called "pr merge"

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

# 15. Stale labels: re-read right before waiting and right before merging.
# pr view call numbers per PR: 1 start, 2 first poll, 3 pre-merge recheck.
view() { # view N CALL STATE HEAD LABELS-JSON
    printf '{"state":"%s","baseRefName":"main","headRefOid":"%s","labels":%s}' "$3" "$4" "$5" >"$GH_STUB/view-$1-$2.json"
}
new_world; pr 10 $S1 "merge-queue"; green $S1; labeled 10 2026-12-01T10:00:00Z
view 10 3 OPEN $S1 '[{"name":"merge-queue"},{"name":"approval-path"}]'
run
expect "approval-path added before merge: not merged" not_called "pr merge"
expect "approval-path added before merge: not unlabeled" not_called "pr edit"
new_world; pr 10 $S1 "merge-queue"; green $S1; labeled 10 2026-12-01T10:00:00Z
view 10 3 OPEN $S1 '[]'
run
expect "label removed before merge: not merged" not_called "pr merge"
new_world; pr 10 $S1 "merge-queue"; checks $S1 check:in_progress: gate:completed:success; labeled 10 2026-12-01T10:00:00Z
view 10 2 OPEN $S1 '[{"name":"approval-path"},{"name":"merge-queue"}]'
run
expect "approval-path added while waiting: not merged" not_called "pr merge"
new_world; pr 10 $S1 "merge-queue"; green $S1; labeled 10 2026-12-01T10:00:00Z
view 10 3 CLOSED $S1 '[{"name":"merge-queue"}]'
run
expect "closed before merge: not merged" not_called "pr merge"
new_world; pr 10 $S1 "merge-queue"; green $S1; labeled 10 2026-12-01T10:00:00Z
echo '{"state":"OPEN","baseRefName":"develop","headRefOid":"'$S1'","labels":[{"name":"merge-queue"}]}' >"$GH_STUB/view-10-3.json"
run
expect "base changed before merge: not merged" not_called "pr merge"
new_world; pr 10 $S1 "merge-queue"; green $S1; labeled 10 2026-12-01T10:00:00Z
view 10 3 OPEN $S3 '[{"name":"merge-queue"}]'
run
expect "head moved right before merge: not merged" not_called "pr merge"
expect "head moved right before merge: unlabeled" called "pr edit 10 --repo o/r --remove-label merge-queue"

# 16. Approval bound to a head: a push after the label refuses the PR.
new_world; pr 10 $S1 ""; green $S1
echo '[{"event":"labeled","label":{"name":"merge-queue"},"created_at":"2026-12-01T10:00:00Z"},{"event":"committed","committer":{"date":"2026-12-01T10:30:00Z"}}]' >"$GH_STUB/timeline-10"
run
expect "commit after label: not merged" not_called "pr merge"
expect "commit after label: says why and unlabels" called "the review approved an older head"
expect "commit after label: unlabeled" called "pr edit 10 --repo o/r --remove-label merge-queue"
new_world; pr 10 $S1 ""; green $S1
echo '[{"event":"labeled","label":{"name":"merge-queue"},"created_at":"2026-12-01T10:00:00Z"},{"event":"head_ref_force_pushed","created_at":"2026-12-01T10:30:00Z"}]' >"$GH_STUB/timeline-10"
run
expect "force-push after label: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
echo '{"commit":{"committer":{"date":"2026-12-01T11:00:00Z"}},"parents":[]}' >"$GH_STUB/commit-$S1.json"
run
expect "head commit dated after label: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; green $S1; echo '[]' >"$GH_STUB/timeline-10"
run
expect "no label event: not merged" not_called "pr merge"
# A label re-added after a later push is fresh again.
new_world; pr 10 $S1 ""; green $S1
echo '[{"event":"committed","committer":{"date":"2026-12-01T10:30:00Z"}},{"event":"labeled","label":{"name":"merge-queue"},"created_at":"2026-12-01T09:00:00Z"},{"event":"labeled","label":{"name":"merge-queue"},"created_at":"2026-12-01T11:00:00Z"}]' >"$GH_STUB/timeline-10"
run
expect "label re-added after the push: merged" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"

# 17. Authorization names a head.
new_world; pr 20 $S1 "approval-path"; green $S1; labeled 20 2026-12-01T10:00:00Z
run --authorized "20@$S3"
expect "authorized other head: not merged" not_called "pr merge"
expect "authorized other head: reported" grep -q "needs Nick" <<<"$out"
# An authorized head that is behind main is updated; the child is covered.
new_world; pr 20 $S1 "approval-path"; echo 2 >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-20"; ap_green $S2
child $S2 $S1 aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
labeled 20 2026-12-01T10:00:00Z
run --authorized "20@$S1"
expect "authorized head updated: child merged" called "pr merge 20 --repo o/r --merge --match-head-commit $S2"

# 18. update-branch result must be a merge of the old head and main's tip.
new_world; pr 10 $S1 ""; green $S1; echo 2 >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-10"; green $S2; labeled 10 2026-12-01T10:00:00Z
child $S2 $S1 $MT
run
expect "good merge commit: merged" called "pr merge 10 --repo o/r --merge --match-head-commit $S2"
new_world; pr 10 $S1 ""; green $S1; echo 2 >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-10"; green $S2; labeled 10 2026-12-01T10:00:00Z
child $S2 $S1 $S4
run
expect "second parent is not main's tip: not merged" not_called "pr merge"
expect "second parent is not main's tip: unlabeled" called "pr edit 10 --repo o/r --remove-label merge-queue"
new_world; pr 10 $S1 ""; green $S1; echo 2 >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-10"; green $S2; labeled 10 2026-12-01T10:00:00Z
child $S2 $S4 $MT
run
expect "first parent is not the old head: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; green $S1; echo 2 >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-10"; green $S2; labeled 10 2026-12-01T10:00:00Z
echo '{"commit":{"committer":{"date":"2026-12-01T12:00:00Z"}},"parents":[{"sha":"'$S1'"}]}' >"$GH_STUB/commit-$S2.json"
run
expect "single-parent head after update: not merged" not_called "pr merge"

# 19. Fail closed: an error at any stage merges nothing.
inject() { # inject MATCH DESCRIPTION
    new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
    FAIL_MATCH=$1 run
    expect "gh error at $2: nothing merged" not_called "pr merge"
    expect "gh error at $2: exit 1" test "$rc" = 1
}
inject "pr view" "pr view"
inject "/compare/" "compare"
inject "/check-runs" "check-runs"
inject "/check-suites" "check-suites"
inject "/timeline" "timeline"
inject "required_status_checks" "protection"
inject "/commits/$S1" "head commit"
inject "labels/merge-queue" "label lookup"
# Malformed output at each stage.
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z; echo 'not json' >"$GH_STUB/view-10-1.json"
run
expect "garbage pr view: nothing merged, exit 1" bash -c "[ $rc = 1 ]"
expect "garbage pr view: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z; echo '{"check_runs":"x"}' >"$GH_STUB/checks-$S1.json"
run
expect "garbage check-runs: exit 1" test "$rc" = 1
expect "garbage check-runs: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z; echo '{"message":"odd"}' >"$GH_STUB/checks-$S1.json"
run
expect "check-runs without check_runs: exit 1" test "$rc" = 1
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z; echo 'not json' >"$GH_STUB/suites-$S1.json"
run
expect "garbage check-suites: exit 1" test "$rc" = 1
expect "garbage check-suites: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
echo '{"check_suites":[{"id":1,"created_at":"not-a-time"}]}' >"$GH_STUB/suites-$S1.json"
run
expect "bad check suite time: exit 1" test "$rc" = 1
expect "bad check suite time: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; green $S1; echo '{"labels":[]}' >"$GH_STUB/timeline-10"
run
expect "garbage timeline: exit 1 and not merged" bash -c "[ $rc = 1 ] && ! grep -q 'pr merge' '$GH_STUB/calls.log'"
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
: >"$GH_STUB/timeline-10-next"
run
expect "empty response at final timeline read: exit 1" test "$rc" = 1
expect "empty response at final timeline read: not merged" not_called "pr merge"
# An error in a helper that the old code ran with errexit off: a broken awk, cut, sort or paste.
new_world; pr 10 $S1 ""; checks $S1 check:completed:failure gate:in_progress:; labeled 10 2026-12-01T10:00:00Z
mkdir -p "$tmp/bad"
for t in awk paste cut sort; do printf '#!/bin/sh\nexit 1\n' >"$tmp/bad/$t"; chmod +x "$tmp/bad/$t"; done
rc=0; out=$(PATH="$tmp/bad:$tmp/bin:$PATH" MQ_POLL=0 MQ_READ_BACKOFF=0 CONCH_REPO=o/r timeout 20 "$mq" 2>&1) || rc=$?
expect "broken helper tools: nothing merged" not_called "pr merge"
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
printf '#!/bin/sh\nexit 1\n' >"$tmp/bad/jq"; chmod +x "$tmp/bad/jq"
JQ="$tmp/bad/jq" run
expect "broken jq: exit 1, nothing merged" bash -c "[ $rc != 0 ] && ! grep -q 'pr merge' '$GH_STUB/calls.log'"
rm -f "$tmp/bad/jq"

# 20. Same-named runs and skipped required checks.
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed:failure check:completed:success:2026-12-01T09:00:00Z gate:completed:success
run
expect "same-named runs: every attempt requested" called "api --paginate repos/o/r/commits/$S1/check-runs?filter=all"
expect "older red same-named required run: not merged" not_called "pr merge"
expect "older red same-named required run: named" called "Check failed on ${S1:0:12}: check (failure)."
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed:success gate:completed:success web-e2e:completed:failure web-e2e:completed:success
run
expect "older red same-named other run: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed:skipped gate:completed:success
run
expect "skipped required check: not merged" not_called "pr merge"
expect "skipped required check: named" called "check (skipped)"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed: gate:completed:success
run
expect "completed run with no conclusion: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
{ echo '{"check_runs":[{"id":1,"name":"check","status":"completed","started_at":"2026-12-01T08:00:00Z","conclusion":"success"},{"id":2,"name":"gate","status":"completed","conclusion":"success"}]}'; echo '{"check_runs":[{"id":3,"name":"web-e2e","status":"completed","conclusion":"failure"}]}'; } >"$GH_STUB/checks-$S1.json"
run
expect "failure on page 2: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
"${JQ:-jq}" -n '{check_runs:[{id:1,name:"check",status:"completed",conclusion:"success"},{id:2,name:"gate",status:"completed",conclusion:"success"},{id:3,name:"x\nok\t@njdaniel `y`",status:"completed",conclusion:"failure"}]}' >"$GH_STUB/checks-$S1.json"
run
expect "odd check name: not merged" not_called "pr merge"
expect "odd check name: no mention or backtick in the comment" bash -c "! grep 'pr comment' '$GH_STUB/calls.log' | grep -q '@njdaniel'"

# 20b. PR metadata can change without a push. Use the newest run (highest id)
# of each metadata check, unless another PR shares the head.
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed:success gate:completed:success \
    issue-reference:completed:failure issue-reference:completed:success
run
expect "newer green metadata run: merged" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed:success gate:completed:success \
    changelog-fragment:completed:success changelog-fragment:completed:failure
run
expect "newer red metadata run: not merged" not_called "pr merge"
expect "newer red metadata run: named" called "Check failed on ${S1:0:12}: changelog-fragment (failure)."
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
# The newer run has the earlier start time; the id decides.
checks $S1 check:completed:success gate:completed:success \
    issue-reference:completed:failure:2026-12-01T09:00:00Z issue-reference:completed:success:2026-12-01T08:00:00Z
"${JQ:-jq}" '.check_runs |= reverse' "$GH_STUB/checks-$S1.json" >"$GH_STUB/reversed-checks.json"
mv "$GH_STUB/reversed-checks.json" "$GH_STUB/checks-$S1.json"
run
expect "metadata runs: higher id wins over start time and order" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed:success gate:completed:success \
    changelog-fragment:completed:success changelog-fragment:queued:
"${JQ:-jq}" '.check_runs[-1].started_at = null' "$GH_STUB/checks-$S1.json" >"$GH_STUB/q.json" && mv "$GH_STUB/q.json" "$GH_STUB/checks-$S1.json"
run --timeout 0
expect "newest metadata run queued, no start time: not merged" not_called "pr merge"
expect "newest metadata run queued: waited for" called "Timed out after 0s waiting for checks on ${S1:0:12}: changelog-fragment."
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed:success gate:completed:success \
    issue-reference:completed:failure issue-reference:completed:success
"${JQ:-jq}" '.check_runs |= map(.pull_requests = [{number: 10}]) | .check_runs[-1].pull_requests = [{number: 10}, {number: 11}]' \
    "$GH_STUB/checks-$S1.json" >"$GH_STUB/s.json" && mv "$GH_STUB/s.json" "$GH_STUB/checks-$S1.json"
run
expect "another PR shares the head: every metadata run counts" not_called "pr merge"
expect "another PR shares the head: named" called "Check failed on ${S1:0:12}: issue-reference (failure)."
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed:success gate:completed:success \
    issue-reference:completed:failure issue-reference:completed:success
"${JQ:-jq}" '.check_runs |= map(.pull_requests = [{number: 10}])' "$GH_STUB/checks-$S1.json" >"$GH_STUB/s.json" && mv "$GH_STUB/s.json" "$GH_STUB/checks-$S1.json"
run
expect "only this PR on the head: newest metadata run counts" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed:success gate:completed:success \
    issue-reference:completed:failure issue-reference:completed:success
"${JQ:-jq}" '.check_runs |= map(.pull_requests = [])' "$GH_STUB/checks-$S1.json" >"$GH_STUB/s.json" && mv "$GH_STUB/s.json" "$GH_STUB/checks-$S1.json"
run
expect "runs name no PR (a fork): every metadata run counts" not_called "pr merge"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
# A re-run of an older workflow run: a higher run id in an older suite.
checks $S1 check:completed:success gate:completed:success \
    issue-reference:completed:success issue-reference:completed:failure issue-reference:completed:success
"${JQ:-jq}" '.check_runs[4].check_suite.id = 3' "$GH_STUB/checks-$S1.json" >"$GH_STUB/s.json" && mv "$GH_STUB/s.json" "$GH_STUB/checks-$S1.json"
run
expect "re-run of an older workflow run: newest suite decides" not_called "pr merge"
expect "re-run of an older workflow run: named" called "Check failed on ${S1:0:12}: issue-reference (failure)."
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
# A re-run attempt within the newest suite: its latest attempt decides.
checks $S1 check:completed:success gate:completed:success \
    issue-reference:completed:failure issue-reference:completed:success
"${JQ:-jq}" '.check_runs[3].check_suite.id = 3' "$GH_STUB/checks-$S1.json" >"$GH_STUB/s.json" && mv "$GH_STUB/s.json" "$GH_STUB/checks-$S1.json"
run
expect "re-run attempt in the newest suite: latest attempt decides" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"

new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
# Gate checks stay fail-closed: a stale pass after a label change must not hide a failure.
checks $S1 check:completed:success gate:completed:success \
    approval-path-label:completed:failure approval-path-label:completed:success
run
expect "gate metadata check: older failure still refuses" not_called "pr merge"
expect "gate metadata check: named" called "Check failed on ${S1:0:12}: approval-path-label (failure)."
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed:success gate:completed:success \
    gate-review-label:completed:failure gate-review-label:completed:success
run
expect "gate-review-label: older failure still refuses" not_called "pr merge"

# 21. Main moves mid-wait: update again and re-wait, or skip.
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z; green $S1; green $S2
printf '0\n2\n2\n' >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-10"; child $S2 $S1 $MT
run
expect "main moved mid-wait: updated again" called "update-branch -f expected_head_sha=$S1"
expect "main moved mid-wait: merged the new head" called "pr merge 10 --repo o/r --merge --match-head-commit $S2"
expect "main moved mid-wait: never merged the old head" not_called "--match-head-commit $S1"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z; green $S1
printf '0\n2\n2\n' >"$GH_STUB/behind-$S1"; : >"$GH_STUB/update-fails"
run
expect "main moved mid-wait, conflict: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z; green $S1
printf '0\n2\n2\n' >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-10"; child $S2 $S1 $MT; green $S2
printf '3\n3\n3\n3\n' >"$GH_STUB/behind-$S2"
run
expect "main never settles: not merged" not_called "pr merge"

# 22. behind_by is validated before arithmetic.
# shellcheck disable=SC2016  # the literal $( is the point
for bad in '"a[$(touch '"$tmp"'/pwned)]"' -1 1.5 '"x"' null; do
    new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
    printf '%s' "$bad" >"$GH_STUB/behind-$S1"
    run --dry-run
    expect "bad behind_by $bad (dry-run): exit 1" test "$rc" = 1
    run
    expect "bad behind_by $bad: not merged" not_called "pr merge"
    expect "bad behind_by $bad: nothing executed" test ! -e "$tmp/pwned"
done

# 23. Follow-ups from the security re-review.
# A suite created before the label proves the push even if runners start later.
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
echo '{"check_runs":[{"id":1,"name":"check","status":"completed","started_at":"2026-12-01T10:30:00Z","conclusion":"success"},{"id":2,"name":"gate","status":"completed","started_at":"2026-12-01T10:30:00Z","conclusion":"success"}]}' >"$GH_STUB/checks-$S1.json"
suites $S1 2026-12-01T09:30:00Z
run
expect "early suite, late runner: merged" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
suites $S1 2026-12-01T10:30:00Z
run
expect "suite created after label: not merged" not_called "pr merge"
expect "suite created after label: says why" called "first check suite was created"
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
echo '{"check_suites":[]}' >"$GH_STUB/suites-$S1.json"
run
expect "no check suites: not merged" not_called "pr merge"
expect "no check suites: says why" called "No check suite exists"
# An update-branch merge must come from web-flow and be verified.
new_world; pr 10 $S1 ""; green $S1; echo 2 >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-10"; green $S2; labeled 10 2026-12-01T10:00:00Z
echo "{\"commit\":{\"committer\":{\"date\":\"2026-12-01T12:00:00Z\"},\"verification\":{\"verified\":true}},\"committer\":{\"login\":\"njdaniel\"},\"parents\":[{\"sha\":\"$S1\"},{\"sha\":\"$MT\"}]}" >"$GH_STUB/commit-$S2.json"
run
expect "hand-pushed merge with the right parents: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; green $S1; echo 2 >"$GH_STUB/behind-$S1"; echo $S2 >"$GH_STUB/after-update-10"; green $S2; labeled 10 2026-12-01T10:00:00Z
echo "{\"commit\":{\"committer\":{\"date\":\"2026-12-01T12:00:00Z\"},\"verification\":{\"verified\":false}},\"committer\":{\"login\":\"web-flow\"},\"parents\":[{\"sha\":\"$S1\"},{\"sha\":\"$MT\"}]}" >"$GH_STUB/commit-$S2.json"
run
expect "unverified merge from web-flow: not merged" not_called "pr merge"
# READY FOR NICK names the live head, not the one listed.
new_world; pr 20 $S1 "approval-path"; green $S3; labeled 20 2026-12-01T10:00:00Z
view 20 1 OPEN $S3 '[{"name":"merge-queue"},{"name":"approval-path"}]'
run
expect "ap report names the live head" grep -q "READY FOR NICK: head 333333333333" <<<"$out"
# approval-path appearing mid-wait is logged, not dropped silently.
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
view 10 3 OPEN $S1 '[{"name":"merge-queue"},{"name":"approval-path"}]'
run
expect "approval-path mid-wait: a clear line" grep -q "#10 left alone: the PR carries approval-path" <<<"$out"
expect "approval-path mid-wait: not merged" not_called "pr merge"
# A label added and removed during the wait may never appear in a PR view.
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
cp "$GH_STUB/timeline-10" "$GH_STUB/timeline-10-next"
removed_label "$GH_STUB/timeline-10-next" approval-path
run
expect "approval-path added and removed mid-wait: reported" grep -q "#10 left alone: the PR carries approval-path" <<<"$out"
expect "approval-path added and removed mid-wait: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
cp "$GH_STUB/timeline-10" "$GH_STUB/timeline-10-next"
removed_label "$GH_STUB/timeline-10-next" approval-path
run --authorized "10@$S1"
expect "approval-path found at final read: still requires dogfood-check" called "has no GitHub Actions dogfood-check run with conclusion success"
expect "approval-path found at final read without dogfood-check: not merged" not_called "pr merge"
new_world; pr 10 $S1 ""; labeled 10 2026-12-01T10:00:00Z
checks $S1 check:completed:success gate:completed:success dogfood-check:completed:success
cp "$GH_STUB/timeline-10" "$GH_STUB/timeline-10-next"
removed_label "$GH_STUB/timeline-10-next" approval-path
run --authorized "10@$S1"
expect "approval-path found at final read, authorized: merged pinned" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
expect "approval-path found at final read, authorized: comment names it" called "explicit authorization of that head (\`--authorized 10@$S1\`"

# merge/nick can also appear only in the final timeline re-read.
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
cp "$GH_STUB/timeline-10" "$GH_STUB/timeline-10-next"
removed_label "$GH_STUB/timeline-10-next" merge/nick
run
expect "merge/nick added and removed mid-wait: reported" grep -q "#10 left alone: the PR carries merge/nick" <<<"$out"
expect "merge/nick added and removed mid-wait: not merged" not_called "pr merge"

# A known merge/nick label does not mask a late approval-path label.
new_world; pr 10 $S1 "merge/nick"; green $S1; labeled 10 2026-12-01T10:00:00Z
cp "$GH_STUB/timeline-10" "$GH_STUB/timeline-10-next"
removed_label "$GH_STUB/timeline-10-next" approval-path
run --authorized "10@$S1"
expect "merge/nick with approval-path: requires dogfood-check" called "has no GitHub Actions dogfood-check run with conclusion success"
expect "merge/nick with approval-path without dogfood-check: not merged" not_called "pr merge"

# 24. Reads retry three times; writes never retry.
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
FAIL_MATCH="pr view" FAIL_TIMES=1 run
expect "transient read: exit 0" test "$rc" = 0
expect "transient read: retried and merged" called "pr merge 10 --repo o/r --merge --match-head-commit $S1"
expect "transient read: one extra pr view" bash -c "[ \$(grep -c '^pr view 10 ' '$GH_STUB/calls.log') = 4 ]"
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
FAIL_MATCH="pr view" FAIL_TIMES=3 run
expect "read fails three times: exit 1" test "$rc" = 1
expect "read fails three times: nothing merged" not_called "pr merge"
expect "read fails three times: exactly three attempts" bash -c "[ \$(grep -c '^pr view 10 ' '$GH_STUB/calls.log') = 3 ]"
new_world; pr 10 $S1 ""; green $S1; labeled 10 2026-12-01T10:00:00Z
FAIL_MATCH="pr merge" FAIL_TIMES=1 run
expect "merge write fails: exit 0" test "$rc" = 0
expect "merge write fails: PR failed and unlabeled" called "pr edit 10 --repo o/r --remove-label merge-queue"
expect "merge write fails: not retried" bash -c "[ \$(grep -c '^pr merge 10 ' '$GH_STUB/calls.log') = 1 ]"

# 14. Bad usage.
new_world
run --authorized 20
expect "bad --authorized (no SHA): exit 2" test "$rc" = 2
run --authorized x
expect "bad --authorized: exit 2" test "$rc" = 2

if ((fails)); then
    echo "merge-queue-test: FAILED"
    exit 1
fi
echo "merge-queue-test: $count checks passed"
