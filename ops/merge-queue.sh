#!/usr/bin/env bash
# ops/merge-queue.sh: merge approved PRs one at a time, each on a tested head
# (issue #2368, release-engineering P1.2; ADR-019 Decisions 2 and 5).
#
# Usage:
#   ops/merge-queue.sh [--dry-run] [--once] [--timeout SECONDS]
#                      [--authorized PR@SHA]...
#
# "Approved" means the PR carries the label `merge-queue`. Every PR is authored
# by the owner's account, so GitHub will not take an approving review from
# anyone; the principal adds the label after an independent review. The label
# must already exist in the repository (this script creates no labels and
# fails clearly if it is missing).
#
# An approval is bound to a head: the label must be newer than every push to
# the PR (a commit or force-push after the label means the review saw an older
# head, so the PR is refused, unlabeled and must be re-reviewed).
#
# Order: open PRs against main that carry the label, oldest label first. The
# time is that of the latest `labeled` event for `merge-queue` in the PR's
# timeline (a PR re-labeled after a failure goes to the back). A PR whose
# timeline shows no such event sorts last, by PR number.
#
# For each PR in turn:
#   1. If the branch is behind main, update it from main with GitHub's
#      update-branch (a merge commit, never a force-push). The new head is
#      accepted only if it is a merge commit whose parents are exactly the old
#      head and main's tip; anything else is refused.
#   2. Wait for every REQUIRED check of main's branch protection on that head
#      SHA to pass, and for every OTHER check run on that SHA to finish
#      without failure, cancellation, timeout, action_required or
#      startup_failure (skipped and neutral are fine). Only the latest run
#      of each PR metadata check counts. Non-required voice-macos
#      and desktop-macos runs are not waited on; their bad conclusions are
#      logged and ignored, matching the P1.3 gate exclusions. Either name is
#      still judged and waited on normally if required. Non-required jobs such
#      as web-e2e are outside the gate until
#      P1.3 (#2369). Runs for other SHAs are never looked at.
#   3. Right before merging, re-read the PR (open, base main, still labeled,
#      Nick's authorization if needed, head unchanged) and main's tip
#      (the head must still contain it; if main moved, update and wait again,
#      at most 3 rounds). Only then run `gh pr merge --merge --match-head-commit SHA`.
#      A PR merges only on an explicit "ok" verdict; an exhausted gh read
#      or jq error stops the run.
#   4. On any failure (a red check, a conflict, a moved head, a timeout, a
#      refused merge) the script comments why (naming the failing check),
#      removes the label and moves on to the next PR.
# It never re-runs a job, workflow or check, anywhere.
#
# A PR that has ever carried `approval-path` is an approval-path PR.
# PRs that have ever carried `approval-path` or `merge/nick` are only reported
# as ready for Nick, nothing else done to them, unless the PR number is given as
# `--authorized N@SHA` (repeatable), N the PR and SHA the full 40-hex head
# commit Nick reviewed. That records his explicit authorization of that head
# (ADR-019 Decision 5): it holds for that head and for the update-branch merge
# commit built on it, and for no other; the merge comment names it. Run the
# script with --authorized only when he has said so. Immediately before an
# approval-path merge, the exact head must have a successful GitHub Actions
# dogfood-check. A missing, skipped, or otherwise unsuccessful run, or a run
# from another app, refuses and unlabels the PR, with a comment asking Nick to
# push a commit or re-run CI with the approval-path label present. PRs marked
# only merge/nick use the regular queue checks.
#
# Options:
#   --dry-run          print the plan; make no change (read-only gh calls only)
#   --once             handle one PR (merged or failed), then exit; reported
#                      PRs awaiting Nick's authorization do not count
#   --authorized N@SHA see above
#   --timeout SECONDS  per-PR wait for checks (default 5400)
#   CONCH_REPO         OWNER/REPO; default from `gh repo view`
#   MQ_POLL            seconds between polls (default 30)
#   MQ_READ_BACKOFF    delays between the 3 read attempts (default "2 5")
#
# Fails closed: a gh read that fails all three attempts or a jq error stops the
# run with a message, and never merges. Exit 0 when the queue was processed (PRs
# that failed are reported, not an error), 1 on an error, 2 on bad usage.
# Keep jq variables literal.
# shellcheck disable=SC2016
set -euo pipefail

LABEL=merge-queue
AP_LABEL=approval-path
NICK_LABEL=merge/nick
# Keep GATE_EXCLUDED in sync with the constant in scripts/ci-gate-verdict-test.sh.
# linux-voice-e2e reports without gating until it has run green ten
# consecutive times on main (#2639); a follow-up PR moves it into the gate.
GATE_EXCLUDED="voice-macos desktop-macos linux-voice-e2e"
# PR_METADATA_CHECKS are the process checks in .github/workflows/process-checks.yml
# whose newest run alone counts (#2473). The gate checks there,
# approval-path-label and gate-review-label, stay fail-closed: after a label
# is removed, their last visible run is a stale pass until GitHub runs them
# again, and that must not let a PR merge.
PR_METADATA_CHECKS="issue-reference changelog-fragment"
BASE=main
dry=0
once=0
timeout=5400
poll=${MQ_POLL:-30}
read_backoff=${MQ_READ_BACKOFF:-"2 5"}
declare -A auth_sha=()

die() { echo "merge-queue: error: $*" >&2; exit 1; }
usage() { sed -n '2,/^set -euo/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//' >&2; exit 2; }
num() { [[ ${1:-} =~ ^[0-9]+$ ]] || { echo "merge-queue: not a number: ${1:-}" >&2; exit 2; }; }
# Every value taken from the API is validated before it is used in arithmetic,
# a comparison or a URL.
is_num() { [[ ${1:-} =~ ^[0-9]+$ ]]; }
is_sha() { [[ ${1:-} =~ ^[0-9a-f]{40}$ ]]; }
is_time() { [[ ${1:-} =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]]; }
say() { echo "merge-queue: $*"; }

while (($#)); do
    case $1 in
        --dry-run) dry=1 ;;
        --once) once=1 ;;
        --timeout) num "${2:-}"; timeout=$2; shift ;;
        --authorized)
            [[ ${2:-} =~ ^([0-9]+)@([0-9a-f]{40})$ ]] || { echo "merge-queue: --authorized wants PR@SHA (40 hex): ${2:-}" >&2; exit 2; }
            auth_sha[${BASH_REMATCH[1]}]=${BASH_REMATCH[2]}
            shift ;;
        -h | --help) usage ;;
        *) echo "merge-queue: unknown argument: $1" >&2; exit 2 ;;
    esac
    shift
done
num "$poll"
read -r -a read_delays <<<"$read_backoff"
((${#read_delays[@]} > 0)) || die "MQ_READ_BACKOFF has no delays"
for delay in "${read_delays[@]}"; do num "$delay"; done
command -v gh >/dev/null || die "gh is not installed"
command -v "${JQ:-jq}" >/dev/null || die "jq is not installed"

# Read-only gh calls get three attempts; writes deliberately never use this.
gh_read() {
    local attempt out
    for attempt in 1 2 3; do
        if out=$(gh "$@"); then
            printf '%s\n' "$out"
            return 0
        fi
        if ((attempt == 3)); then return 1; fi
        sleep "${read_delays[$((attempt - 1))]:-${read_delays[0]}}"
    done
}

repo=${CONCH_REPO:-}
if [[ -z $repo ]]; then
    repo=$(gh_read repo view --json nameWithOwner | "${JQ:-jq}" -er .nameWithOwner) || die "cannot determine the repository (set CONCH_REPO)"
fi
[[ $repo =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]] || die "bad repository name: $repo"

# Nick authorized this PR at exactly this head.
is_authorized() { [[ ${auth_sha[$1]:-} == "$2" ]]; }

# The label must exist: a missing label would make an empty queue look healthy.
gh_read api "repos/$repo/labels/$LABEL" >/dev/null 2>&1 || die "label '$LABEL' does not exist in $repo (create it; this script never does)"

# The required checks of main's protection. An empty set would let anything pass.
protection=$(gh_read api "repos/$repo/branches/$BASE/protection/required_status_checks") || die "cannot read the required checks of $BASE"
required=$("${JQ:-jq}" -ce '[(.contexts // [])[], ((.checks // [])[] | .context)] | unique | if all(type == "string") then . else error("bad context") end' <<<"$protection") || die "cannot parse the required checks"
[[ $("${JQ:-jq}" length <<<"$required") -gt 0 ]] || die "$BASE has no required checks; refusing to merge anything"

prs=$(gh_read pr list --repo "$repo" --base "$BASE" --label "$LABEL" --state open --limit 200 --json number,headRefOid) || die "cannot list the queue"
"${JQ:-jq}" -e 'type == "array" and all(.[]; (.number | type == "number") and (.headRefOid | type == "string"))' <<<"$prs" >/dev/null || die "unexpected pr list output"

# read_timeline N: sets the queue label time, latest push time, and whether
# the PR ever carried approval-path or merge/nick from the same paginated read.
timeline_label_time="" timeline_push_time="" timeline_ap="" timeline_nick=""
read_timeline() {
    local n=$1 tl line
    tl=$(gh_read api --paginate "repos/$repo/issues/$n/timeline") || die "cannot read the timeline of #$n"
    line=$("${JQ:-jq}" -ers --arg l "$LABEL" --arg ap "$AP_LABEL" --arg nick "$NICK_LABEL" '
        if length == 0 then error("no timeline pages") else . end
        | [.[] | if type == "array" then .[] else error("bad timeline page") end
           | if (.event | type) != "string" then error("bad timeline event")
             elif (.event | IN("labeled", "unlabeled")) and (.label.name | type) != "string" then error("bad timeline label")
             else . end] as $ev
        | ([$ev[] | select(.event == "labeled" and .label.name == $l) | .created_at] | max // "") as $lt
        | ([$ev[] | if .event == "committed" then (.committer.date // .author.date // error("no date"))
                     elif .event == "head_ref_force_pushed" then .created_at
                     else empty end] | max // "") as $pt
        | any($ev[]; .event == "labeled" and .label.name == $ap) as $ap_seen
        | any($ev[]; (.event | IN("labeled", "unlabeled")) and .label.name == $nick) as $nick_seen
        | "\($lt)|\($pt)|\($ap_seen)|\($nick_seen)"' <<<"$tl") || die "cannot parse the timeline of #$n"
    IFS='|' read -r timeline_label_time timeline_push_time timeline_ap timeline_nick <<<"$line"
    [[ -z $timeline_label_time ]] || is_time "$timeline_label_time" || die "unexpected label time for #$n: $timeline_label_time"
    [[ -z $timeline_push_time ]] || is_time "$timeline_push_time" || die "unexpected push time for #$n: $timeline_push_time"
    [[ $timeline_ap == true || $timeline_ap == false ]] || die "bad timeline approval-path flag for #$n"
    [[ $timeline_nick == true || $timeline_nick == false ]] || die "bad timeline merge/nick flag for #$n"
}

# Per PR: when the label was last added and when the newest push happened (the
# latest commit or force-push event). Queue order: oldest label first.
declare -A label_time=() push_time=() list_head=() ap_seen=() nick_seen=()
order=""
for n in $("${JQ:-jq}" -r '.[].number' <<<"$prs"); do
    is_num "$n" || die "bad PR number in the list: $n"
    h=$("${JQ:-jq}" -er --argjson n "$n" '.[] | select(.number == $n) | .headRefOid' <<<"$prs") || die "cannot read the head of #$n"
    is_sha "$h" || die "no usable head SHA for #$n"
    list_head[$n]=$h
    read_timeline "$n"
    label_time[$n]=$timeline_label_time
    push_time[$n]=$timeline_push_time
    ap_seen[$n]=$timeline_ap
    nick_seen[$n]=$timeline_nick
    order+="${timeline_label_time:-9999-12-31T00:00:00Z} $n"$'\n'
done
queue=$(printf '%s' "$order" | sort -k1,1 -k2,2n | cut -d' ' -f2) || die "cannot order the queue"

if [[ -z $queue ]]; then
    say "no open PRs labeled $LABEL"
    exit 0
fi

# view_pr N: sets v_state v_base v_head v_mq from the live PR and v_ap and
# v_nick from both the live labels and the PR's history.
v_state="" v_base="" v_head="" v_mq="" v_ap="" v_nick=""
view_pr() {
    local raw line
    raw=$(gh_read pr view "$1" --repo "$repo" --json state,baseRefName,headRefOid,labels) || die "cannot read #$1"
    line=$("${JQ:-jq}" -er --arg m "$LABEL" --arg a "$AP_LABEL" --arg nick "$NICK_LABEL" '
        (.labels | if type == "array" then map(.name) else error("labels") end) as $l
        | [.state, .baseRefName, .headRefOid,
           ($l | index($m) != null), ($l | index($a) != null), ($l | index($nick) != null)]
        | map(tostring) | join(" ")' <<<"$raw") || die "unexpected pr view output for #$1"
    read -r v_state v_base v_head v_mq v_ap v_nick <<<"$line"
    [[ $v_state =~ ^[A-Z]+$ ]] || die "bad state for #$1: $v_state"
    [[ $v_base =~ ^[A-Za-z0-9._/-]+$ ]] || die "bad base for #$1: $v_base"
    is_sha "$v_head" || die "bad head for #$1: $v_head"
    [[ $v_mq == true || $v_mq == false ]] || die "bad label flag for #$1"
    [[ $v_ap == true || $v_ap == false ]] || die "bad label flag for #$1"
    [[ $v_nick == true || $v_nick == false ]] || die "bad label flag for #$1"
    if [[ $v_ap == true || ${ap_seen[$1]} == true ]]; then
        v_ap=true
        ap_seen[$1]=true
    fi
    if [[ $v_nick == true || ${nick_seen[$1]} == true ]]; then
        v_nick=true
        nick_seen[$1]=true
    fi
}

# behind_by N SHA: how far SHA is behind main, validated as a number.
behind=""
get_behind() {
    behind=$(gh_read api "repos/$repo/compare/$BASE...$2" | "${JQ:-jq}" -er '.behind_by | if type == "number" then tostring else error("behind_by") end') || die "cannot compare #$1 with $BASE"
    is_num "$behind" || die "bad behind_by for #$1: $behind"
}

main_tip=""
get_main_tip() {
    main_tip=$(gh_read api "repos/$repo/branches/$BASE" | "${JQ:-jq}" -er .commit.sha) || die "cannot read the tip of $BASE"
    is_sha "$main_tip" || die "bad tip of $BASE: $main_tip"
}

# check_verdict SHA [PR]: sets cv ("ok", "pending" or "fail") and cv_detail.
# For each PR_METADATA_CHECKS name, only the newest
# run counts: the newest workflow run (highest check suite id; GitHub numbers
# them as it creates them, and a queued run has no started_at yet), then its
# latest attempt (highest run id). Re-running an older workflow run replays
# its old PR event, so a new attempt in an older suite never wins. That holds
# only when PR is given and SHA's runs name PR and no other PR. If that run is unfinished, the check is pending. For
# all other names, every run on SHA counts, including failures before a
# successful re-run.
# Required runs must succeed. Other runs must finish with success, skipped or
# neutral. Non-required GATE_EXCLUDED runs are never waited on; completed bad
# conclusions are logged and ignored.
# A required name with no run is pending.
cv="" cv_detail="" cv_ignored="" cv_waiting=""
check_verdict() {
    local runs line rest waiting
    # The API defaults to the latest attempt of each job; filter=all lists the
    # earlier attempts too, so a re-run's pass does not hide a failure.
    runs=$(gh_read api --paginate "repos/$repo/commits/$1/check-runs?filter=all") || die "cannot read the checks at ${1:0:12}"
    line=$("${JQ:-jq}" -rs --argjson req "$required" --arg excluded "$GATE_EXCLUDED" --arg metadata "$PR_METADATA_CHECKS" --arg pr "${2:-}" '
        def clean: gsub("[`@\n\r\t|]"; " ") | .[0:120];
        ($excluded | split(" ")) as $excluded_names
        | ($metadata | split(" ")) as $metadata_names
        | [.[] | (.check_runs | if type == "array" then .[] else error("check_runs") end)
             | if (.name | type) == "string" and (.status | type) == "string" then . else error("run") end] as $runs
        | ($req + [$runs[].name] | unique) as $names
        # Runs are listed by commit, so another PR with the same head could
        # pass a metadata check this PR fails. Only when the runs name this PR
        # and no other (a fork PR names none) does the newest run alone count.
        | ([$runs[] | .pull_requests // [] | .[] | .number | tostring] | unique) as $prs
        | ($pr != "" and $prs == [$pr]) as $latest_ok
        | [$names[] as $n
            | ([$runs[] | select(.name == $n)]
               | if $latest_ok and ($metadata_names | index($n) != null) then [max_by([.check_suite.id, .id]) // empty] else . end) as $rs
            | ($req | index($n) != null) as $isreq
            | if ($rs | length) == 0 then {s: "pending", d: "\($n | clean) (not reported yet)", i: "", w: ""}
              elif ([$rs[] | select(.status != "completed")] | length) > 0 then
                if $isreq or ($excluded_names | index($n) == null) then {s: "pending", d: ($n | clean), i: "", w: ""}
                else {s: "ok", d: "", i: "", w: ($n | clean)} end
              else
                ([$rs[] | .conclusion // "none" | select(if $isreq then . != "success" else (. | IN("success", "neutral", "skipped") | not) end)] | first) as $bad
                | if $bad != null and ($isreq or ($excluded_names | index($n) == null)) then {s: "fail", d: "\($n | clean) (\($bad | clean))", i: "", w: ""}
                  else {s: "ok", d: "", i: (if $bad != null then "\($n | clean) (\($bad | clean))" else "" end), w: ""} end
              end] as $r
        | (if ([$r[] | select(.s == "fail")] | length) > 0 then "fail|" + ([$r[] | select(.s == "fail") | .d] | join(", "))
           elif ([$r[] | select(.s == "pending")] | length) > 0 then "pending|" + ([$r[] | select(.s == "pending") | .d] | join(", "))
           else "ok|" end) as $verdict
        | $verdict + "|" + ([$r[].i | select(. != "")] | join(", ")) + "|" + ([$r[].w | select(. != "")] | join("\n"))' <<<"$runs") || die "cannot evaluate the checks at ${1:0:12}"
    cv=${line%%|*}
    rest=${line#*|}
    cv_detail=${rest%%|*}
    rest=${rest#*|}
    cv_ignored=${rest%%|*}
    cv_waiting=${rest#*|}
    [[ $cv == ok || $cv == pending || $cv == fail ]] || die "bad check verdict: $line"
    if [[ -n $cv_ignored ]]; then
        say "ignoring excluded non-required check runs: $cv_ignored"
    fi
    if [[ -n $cv_waiting ]]; then
        while IFS= read -r waiting; do
            say "not waiting for $waiting (excluded from the gate)"
        done <<<"$cv_waiting"
    fi
}

# The verdict of a step: ok (go on), skip (leave the PR alone, quietly), fail
# (comment, drop the label), report (PR needing Nick's authorization). Functions
# below only ever set it; none returns a status the caller must remember to
# test, so errexit stays on everywhere and a PR merges only when it is "ok".
verdict="skip" reason=""

dogfood_reason() { # dogfood_reason SHA
    local sha=$1
    reason="Approval-path head ${sha:0:12} has no GitHub Actions dogfood-check run with conclusion success (missing, from another app, skipped, or otherwise unsuccessful). Nick: push a commit or re-run CI so dogfood-check runs with the $AP_LABEL label present."
}

# dogfood_verdict SHA: an authorized approval-path merge needs positive proof
# that GitHub Actions dogfood-check succeeded on the exact head being merged.
dogfood_verdict() {
    local sha=$1 runs result
    runs=$(gh_read api --paginate "repos/$repo/commits/$sha/check-runs") || die "cannot read dogfood-check at ${sha:0:12}"
    result=$("${JQ:-jq}" -er -rs '
        [.[] | (.check_runs | if type == "array" then .[] else error("check_runs") end)
             | if (.name | type) == "string" and (.status | type) == "string" then . else error("run") end] as $runs
        | if any($runs[]; .name == "dogfood-check" and .status == "completed" and .conclusion == "success" and .app.id == 15368)
          then "ok" else "fail" end' <<<"$runs") || die "cannot evaluate dogfood-check at ${sha:0:12}"
    [[ $result == ok || $result == fail ]] || die "bad dogfood-check verdict: $result"
    if [[ $result == ok ]]; then
        verdict=ok
        reason=""
    else
        verdict=fail
        dogfood_reason "$sha"
    fi
}

fail_pr() {
    say "#$1 not merged: $reason"
    gh pr comment "$1" --repo "$repo" --body "merge-queue: not merged. $reason Label \`$LABEL\` removed; re-add it after the fix. No job was re-run." >/dev/null || die "cannot comment on #$1"
    gh pr edit "$1" --repo "$repo" --remove-label "$LABEL" >/dev/null || die "cannot remove the label from #$1"
}
conclude() { # conclude N: act on a non-ok verdict
    case $verdict in
        fail) fail_pr "$1" ;;
        skip) say "#$1 left alone: $reason" ;;
        report) say "#$1 left alone: $reason" ;;
        *) die "internal: verdict $verdict" ;;
    esac
}

# recheck N SHA ORIGIN [final]: the live PR is still the one that was approved.
# auth_label names the label requiring Nick's authorization, if any.
auth_label=""
recheck() {
    local n=$1 sha=$2 origin=$3
    verdict=skip
    view_pr "$n"
    # Look for either label added and removed since the initial timeline read.
    # Once approval-path is known, its authorization and dogfood rules apply.
    if [[ ${4:-} == final && $v_ap == false ]]; then
        read_timeline "$n"
        v_ap=$timeline_ap
        ap_seen[$n]=$v_ap
        if [[ $timeline_nick == true ]]; then
            v_nick=true
            nick_seen[$n]=true
        fi
    fi
    auth_label=""
    if [[ $v_ap == true ]]; then
        auth_label=$AP_LABEL
    elif [[ $v_nick == true ]]; then
        auth_label=$NICK_LABEL
    fi
    if [[ $v_state != OPEN || $v_base != "$BASE" ]]; then
        reason="the PR is $v_state against $v_base, not open against $BASE."
    elif [[ $v_mq != true ]]; then
        reason="the $LABEL label is gone."
    elif [[ -n $auth_label ]] && ! is_authorized "$n" "$origin"; then
        verdict=report
        reason="the PR carries $auth_label or has carried it before and needs Nick's authorization at the reviewed head."
    elif [[ $v_head != "$sha" ]]; then
        verdict=fail
        reason="The head moved from ${sha:0:12} to ${v_head:0:12}; the tested commit is no longer the head."
    else
        verdict=ok
        reason=""
    fi
}

# wait_checks N SHA ORIGIN: verdict ok once every check on SHA is green.
wait_checks() {
    local n=$1 sha=$2 origin=$3 deadline=$((SECONDS + timeout))
    while :; do
        recheck "$n" "$sha" "$origin"
        [[ $verdict == ok ]] || return 0
        check_verdict "$sha" "$n"
        if [[ $cv == fail ]]; then
            verdict=fail
            reason="Check failed on ${sha:0:12}: $cv_detail."
            if [[ $v_ap == true && ( $cv_detail == dogfood-check || $cv_detail == dogfood-check\ \(* || $cv_detail == *", dogfood-check"* ) ]]; then
                dogfood_reason "$sha"
            fi
            return 0
        fi
        if [[ $cv == ok ]]; then
            verdict=ok
            return 0
        fi
        if ((SECONDS >= deadline)); then
            verdict=fail
            reason="Timed out after ${timeout}s waiting for checks on ${sha:0:12}: $cv_detail."
            if [[ $v_ap == true && ( $cv_detail == dogfood-check || $cv_detail == dogfood-check\ \(* || $cv_detail == *", dogfood-check"* ) ]]; then
                dogfood_reason "$sha"
            fi
            return 0
        fi
        sleep "$poll"
    done
}

# update_branch N SHA: sets new_sha; verdict ok only for a verified merge commit.
new_sha=""
update_branch() {
    local n=$1 sha=$2 deadline=$((SECONDS + 300)) out tip1 tip2 commit
    verdict=fail
    get_main_tip
    tip1=$main_tip
    if ! out=$(gh api -X PUT "repos/$repo/pulls/$n/update-branch" -f "expected_head_sha=$sha" 2>&1); then
        reason="Updating the branch from $BASE failed (a conflict, or the head moved): ${out//$'\n'/ }"
        return 0
    fi
    while :; do
        view_pr "$n"
        if [[ $v_head != "$sha" ]]; then
            break
        fi
        if ((SECONDS >= deadline)); then
            reason="The branch update did not produce a new head within 300s."
            return 0
        fi
        sleep "$poll"
    done
    new_sha=$v_head
    get_main_tip
    tip2=$main_tip
    commit=$(gh_read api "repos/$repo/commits/$new_sha") || die "cannot read the new head ${new_sha:0:12} of #$n"
    if "${JQ:-jq}" -e --arg old "$sha" --arg t1 "$tip1" --arg t2 "$tip2" '
        (.parents | map(.sha)) as $p
        | .committer.login == "web-flow" and .commit.verification.verified == true
        and ($p | length) == 2 and ($p | index($old) != null) and (($p | index($t1) != null) or ($p | index($t2) != null))' <<<"$commit" >/dev/null; then
        verdict=ok
    else
        reason="After the update the head ${new_sha:0:12} is not a verified web-flow merge of ${sha:0:12} and the tip of $BASE; refusing a head someone else pushed."
    fi
}

# fresh N SHA: the label is newer than every push, so the review saw this head.
fresh() {
    local n=$1 sha=$2 commit cd newest suites created
    verdict=ok
    if [[ -z ${label_time[$n]} ]]; then
        verdict=fail
        reason="No $LABEL label event found in the timeline, so the approval cannot be tied to a head."
        return 0
    fi
    commit=$(gh_read api "repos/$repo/commits/$sha") || die "cannot read the head commit of #$n"
    cd=$("${JQ:-jq}" -er '.commit.committer.date' <<<"$commit") || die "cannot read the head commit date of #$n"
    is_time "$cd" || die "unexpected commit date for #$n: $cd"
    newest=${push_time[$n]}
    [[ $cd > $newest ]] && newest=$cd
    # A commit made before the label but pushed after it: the earliest check
    # suite on the head was created when GitHub saw the push, which the pusher
    # cannot set. Runner start times are not push times.
    suites=$(gh_read api --paginate "repos/$repo/commits/$sha/check-suites") || die "cannot read the check suites at ${sha:0:12}"
    created=$("${JQ:-jq}" -rs '[.[] | (.check_suites | if type == "array" then .[] else error("check_suites") end) | .created_at | select(. != null)] | min // ""' <<<"$suites") || die "cannot read check suite creation times of #$n"
    if [[ -z $created ]]; then
        verdict=fail
        reason="No check suite exists on ${sha:0:12}, so the time it was pushed cannot be shown to precede the label. Re-add the label once CI has created a check suite."
        return 0
    fi
    is_time "$created" || die "unexpected check suite creation time for #$n: $created"
    if [[ $created > ${label_time[$n]} ]]; then
        verdict=fail
        reason="The head's first check suite was created (${created}) after the label was added (${label_time[$n]}), so it was pushed after the review. Re-review, then re-add the label."
        return 0
    fi
    if [[ $newest > ${label_time[$n]} ]]; then
        verdict=fail
        reason="The head was pushed (${newest}) after the label was added (${label_time[$n]}); the review approved an older head. Re-review, then re-add the label."
    fi
}

report_for_nick() { # report_for_nick N SHA
    local n=$1 sha=$2
    if ((dry)); then
        say "#$n [dry-run] $auth_label: would report only (needs Nick): $reason"
        return 0
    fi
    check_verdict "$sha" "$n"
    if [[ $cv == ok ]]; then
        get_behind "$n" "$sha"
        say "#$n $auth_label, READY FOR NICK: head ${sha:0:12}, all checks green, behind $BASE by $behind. Not merged. $reason"
    else
        say "#$n $auth_label, NOT ready for Nick ($cv: $cv_detail). $reason"
    fi
}

# process N: sets outcome to merged, failed, skipped or reported.
outcome=""
process() {
    local n=$1 sha origin round
    outcome=skipped
    sha=${list_head[$n]}
    origin=$sha
    recheck "$n" "$sha" "$origin"
    if [[ $verdict == report ]]; then
        report_for_nick "$n" "$v_head"
        outcome=reported
        return 0
    fi
    if [[ $verdict != ok ]]; then conclude "$n"; outcome=failed; return 0; fi
    if [[ -z $auth_label ]]; then
        fresh "$n" "$sha"
        if [[ $verdict != ok ]]; then conclude "$n"; outcome=failed; return 0; fi
    fi

    if ((dry)); then
        get_behind "$n" "$sha"
        say "#$n [dry-run] head ${sha:0:12}: $( ((behind > 0)) && echo "update from $BASE (behind $behind), then ")wait for all checks, then merge --match-head-commit$( [[ -n $auth_label ]] && echo " ($auth_label, authorized by Nick at this head)")"
        outcome=merged
        return 0
    fi

    verdict=fail
    reason="Main kept moving: $BASE advanced through 3 update rounds."
    for round in 1 2 3; do
        get_behind "$n" "$sha"
        if ((behind > 0)); then
            say "#$n is behind $BASE by $behind; updating from $BASE (round $round)"
            update_branch "$n" "$sha"
            if [[ $verdict != ok ]]; then conclude "$n"; outcome=failed; return 0; fi
            sha=$new_sha
        fi
        say "#$n waiting for checks on ${sha:0:12}"
        wait_checks "$n" "$sha" "$origin"
        if [[ $verdict != ok ]]; then conclude "$n"; outcome=failed; return 0; fi
        # Right before merging: the PR is as approved, and main has not moved.
        recheck "$n" "$sha" "$origin" final
        if [[ $verdict != ok ]]; then conclude "$n"; outcome=failed; return 0; fi
        get_behind "$n" "$sha"
        if ((behind == 0)); then
            break
        fi
        verdict=fail
        reason="Main kept moving: $BASE advanced through 3 update rounds."
    done
    if [[ $verdict != ok ]]; then conclude "$n"; outcome=failed; return 0; fi
    if [[ $v_ap == true ]]; then
        dogfood_verdict "$sha"
        if [[ $verdict != ok ]]; then conclude "$n"; outcome=failed; return 0; fi
    fi
    [[ $verdict == ok ]] || die "internal: merging without an ok verdict"

    local out
    if ! out=$(gh pr merge "$n" --repo "$repo" --merge --match-head-commit "$sha" 2>&1); then
        verdict=fail
        reason="gh pr merge refused ${sha:0:12}: ${out//$'\n'/ }"
        conclude "$n"
        outcome=failed
        return 0
    fi
    say "#$n merged at ${sha:0:12}"
    outcome=merged
    if [[ -n $auth_label ]]; then
        gh pr comment "$n" --repo "$repo" --body "merge-queue: merged ${sha:0:12} on green checks. This $auth_label PR was merged on Nick's explicit authorization of that head (\`--authorized $n@$origin\`, ADR-019 Decision 5)." >/dev/null || die "merged #$n but cannot comment on it"
    fi
}

for n in $queue; do
    process "$n"
    if ((once)) && [[ $outcome != reported && $outcome != skipped ]]; then
        say "--once: stopping after #$n"
        break
    fi
done
