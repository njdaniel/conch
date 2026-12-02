#!/usr/bin/env bash
# ops/merge-queue.sh: merge approved PRs one at a time, each on a tested head
# (issue #2368, release-engineering P1.2; ADR-019 Decisions 2 and 5).
#
# Usage:
#   ops/merge-queue.sh [--dry-run] [--once] [--timeout SECONDS]
#                      [--authorized PR]...
#
# "Approved" means the PR carries the label `merge-queue`. Every PR is authored
# by the owner's account, so GitHub will not take an approving review from
# anyone; the principal adds the label after an independent review. The label
# must already exist in the repository (this script creates no labels and
# fails clearly if it is missing).
#
# Order: open PRs against main that carry the label, oldest label first. The
# time is that of the latest `labeled` event for `merge-queue` in the PR's
# timeline (a PR re-labeled after a failure goes to the back). A PR whose
# timeline shows no such event sorts last, by PR number.
#
# For each PR in turn:
#   1. If the branch is behind main, update it from main with GitHub's
#      update-branch (a merge commit, never a force-push) and take the new head.
#   2. Wait for every REQUIRED check of main's branch protection on that head
#      SHA to pass, and for every OTHER check run on that SHA to finish
#      without failure, cancellation, timeout, action_required or
#      startup_failure (skipped and neutral are fine). Non-required jobs such
#      as web-e2e are outside the gate until P1.3 (#2369). Runs for other SHAs
#      are never looked at.
#   3. If all pass and the head is still that SHA, run
#      `gh pr merge --merge --match-head-commit SHA`.
#   4. On any failure (a red check, a conflict, a moved head, a timeout, a
#      refused merge) the script comments why (naming the failing check),
#      removes the label and moves on to the next PR.
# It never re-runs a job, workflow or check, anywhere.
#
# Approval-path PRs (label `approval-path`) are only reported as ready for
# Nick, nothing else done to them, unless the PR number is given as
# `--authorized N` (repeatable). That flag records Nick's explicit
# authorization of that PR's merge (ADR-019 Decision 5); the merge comment
# names it. Run the script with --authorized only when he has said so.
#
# Options:
#   --dry-run          print the plan; make no change (read-only gh calls only)
#   --once             handle one PR (merged or failed), then exit; reported
#                      approval-path PRs do not count
#   --timeout SECONDS  per-PR wait for checks (default 5400)
#   CONCH_REPO         OWNER/REPO; default from `gh repo view`
#   MQ_POLL            seconds between polls (default 30)
#
# Fails closed: an error from gh or jq stops the run with a message, and never
# merges. Exit 0 when the queue was processed (PRs that failed are reported,
# not an error), 1 on an error, 2 on bad usage.
set -euo pipefail

LABEL=merge-queue
AP_LABEL=approval-path
BASE=main
dry=0
once=0
timeout=5400
poll=${MQ_POLL:-30}
authorized=" "

die() { echo "merge-queue: error: $*" >&2; exit 1; }
usage() { sed -n '2,/^set -euo/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//' >&2; exit 2; }
num() { [[ ${1:-} =~ ^[0-9]+$ ]] || { echo "merge-queue: not a number: ${1:-}" >&2; exit 2; }; }

while (($#)); do
    case $1 in
        --dry-run) dry=1 ;;
        --once) once=1 ;;
        --timeout) num "${2:-}"; timeout=$2; shift ;;
        --authorized) num "${2:-}"; authorized+="$2 "; shift ;;
        -h | --help) usage ;;
        *) echo "merge-queue: unknown argument: $1" >&2; exit 2 ;;
    esac
    shift
done
num "$poll"
command -v gh >/dev/null || die "gh is not installed"
command -v jq >/dev/null || die "jq is not installed"

repo=${CONCH_REPO:-}
if [[ -z $repo ]]; then
    repo=$(gh repo view --json nameWithOwner | jq -er .nameWithOwner) || die "cannot determine the repository (set CONCH_REPO)"
fi
[[ $repo =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]] || die "bad repository name: $repo"

is_authorized() { [[ $authorized == *" $1 "* ]]; }
say() { echo "merge-queue: $*"; }

# The label must exist: a missing label would make an empty queue look healthy.
gh api "repos/$repo/labels/$LABEL" >/dev/null 2>&1 || die "label '$LABEL' does not exist in $repo (create it; this script never does)"

# The required checks of main's protection. An empty set would let anything pass.
protection=$(gh api "repos/$repo/branches/$BASE/protection/required_status_checks") || die "cannot read the required checks of $BASE"
required=$(jq -c '[(.contexts // [])[], ((.checks // [])[] | .context)] | unique' <<<"$protection") || die "cannot parse the required checks"
[[ $(jq length <<<"$required") -gt 0 ]] || die "$BASE has no required checks; refusing to merge anything"

prs=$(gh pr list --repo "$repo" --base "$BASE" --label "$LABEL" --state open --limit 200 --json number,headRefOid,labels) || die "cannot list the queue"
jq -e 'type == "array"' <<<"$prs" >/dev/null || die "unexpected pr list output"

# Queue order: oldest merge-queue label event first; no event sorts last.
order=""
for n in $(jq -r '.[].number' <<<"$prs"); do
    tl=$(gh api --paginate "repos/$repo/issues/$n/timeline") || die "cannot read the timeline of #$n"
    t=$(jq -rs --arg l "$LABEL" '[.[][]? | select(.event == "labeled" and .label.name == $l) | .created_at] | max // "9999-12-31T00:00:00Z"' <<<"$tl") || die "cannot parse the timeline of #$n"
    order+="$t $n"$'\n'
done
queue=$(printf '%s' "$order" | sort -k1,1 -k2,2n | awk '{print $2}')

if [[ -z $queue ]]; then
    say "no open PRs labeled $LABEL"
    exit 0
fi

pr_field() { jq -r --argjson n "$1" --arg f "$2" '.[] | select(.number == $n) | .[$f]' <<<"$prs"; }
has_label() { jq -e --argjson n "$1" --arg l "$2" '.[] | select(.number == $n) | .labels | map(.name) | index($l) != null' <<<"$prs" >/dev/null; }
live_head() { gh pr view "$1" --repo "$repo" --json headRefOid | jq -er .headRefOid; }

# Prints one line per required check on SHA: ok|pending|fail <TAB> detail.
check_states() {
    local runs
    runs=$(gh api --paginate "repos/$repo/commits/$1/check-runs") || return 1
    jq -rs --argjson req "$required" '
        [.[].check_runs[]?] as $runs
        | ($req + [$runs[].name] | unique)[] as $n
        | ([$runs[] | select(.name == $n)] | max_by(.id)) as $r
        | if $r == null then "pending\t\($n) (not reported yet)"
          elif $r.status != "completed" then "pending\t\($n)"
          elif ($r.conclusion | IN("success", "neutral", "skipped")) then "ok\t\($n)"
          else "fail\t\($n) (\($r.conclusion))" end' <<<"$runs"
}

reason=""
# fail_pr N: comment why, drop the label, carry on. Errors here stop the run.
fail_pr() {
    local n=$1
    say "#$n not merged: $reason"
    gh pr comment "$n" --repo "$repo" --body "merge-queue: not merged. $reason Label \`$LABEL\` removed; re-add it after the fix. No job was re-run." >/dev/null || die "cannot comment on #$n"
    gh pr edit "$n" --repo "$repo" --remove-label "$LABEL" >/dev/null || die "cannot remove the label from #$n"
}

# wait_checks N SHA: 0 when every required check passed on SHA, 1 with $reason set.
wait_checks() {
    local n=$1 sha=$2 deadline=$((SECONDS + timeout)) head states bad pend
    while :; do
        head=$(live_head "$n") || die "cannot read the head of #$n"
        if [[ $head != "$sha" ]]; then
            reason="The head moved from ${sha:0:12} to ${head:0:12} while waiting; the tested commit is no longer the head."
            return 1
        fi
        states=$(check_states "$sha") || die "cannot read the checks of #$n at ${sha:0:12}"
        bad=$(awk -F'\t' '$1 == "fail" { print $2 }' <<<"$states" | paste -sd, -)
        if [[ -n $bad ]]; then
            reason="Check failed on ${sha:0:12}: $bad."
            return 1
        fi
        pend=$(awk -F'\t' '$1 == "pending" { print $2 }' <<<"$states" | paste -sd, -)
        [[ -z $pend ]] && return 0
        if ((SECONDS >= deadline)); then
            reason="Timed out after ${timeout}s waiting for required checks on ${sha:0:12}: $pend."
            return 1
        fi
        sleep "$poll"
    done
}

# update_branch N SHA: sets new_sha; 1 with $reason on a conflict or timeout.
new_sha=""
update_branch() {
    local n=$1 sha=$2 deadline=$((SECONDS + 300)) out head
    if ! out=$(gh api -X PUT "repos/$repo/pulls/$n/update-branch" -f "expected_head_sha=$sha" 2>&1); then
        reason="Updating the branch from $BASE failed (a conflict, or the head moved): ${out//$'\n'/ }"
        return 1
    fi
    while :; do
        head=$(live_head "$n") || die "cannot read the head of #$n"
        if [[ $head != "$sha" ]]; then
            new_sha=$head
            return 0
        fi
        if ((SECONDS >= deadline)); then
            reason="The branch update did not produce a new head within 300s."
            return 1
        fi
        sleep "$poll"
    done
}

# process N: 0 merged, 1 failed (handled), 2 reported only.
process() {
    local n=$1 sha behind ap=0 auth=0 states out
    sha=$(pr_field "$n" headRefOid)
    [[ $sha =~ ^[0-9a-f]{7,64}$ ]] || die "no usable head SHA for #$n"
    has_label "$n" "$AP_LABEL" && ap=1
    is_authorized "$n" && auth=1
    behind=$(gh api "repos/$repo/compare/$BASE...$sha" | jq -er .behind_by) || die "cannot compare #$n with $BASE"

    if ((ap && !auth)); then
        if ((dry)); then
            say "#$n [dry-run] approval-path: would report only (needs Nick)"
            return 2
        fi
        states=$(check_states "$sha") || die "cannot read the checks of #$n"
        if grep -qv '^ok' <<<"$states"; then
            say "#$n approval-path, NOT ready for Nick: $(awk -F'\t' '$1 != "ok" { print $2 }' <<<"$states" | paste -sd, -)"
        else
            say "#$n approval-path, READY FOR NICK: head ${sha:0:12}, all required checks green, behind $BASE by $behind. Not merged."
        fi
        return 2
    fi

    if ((dry)); then
        say "#$n [dry-run] head ${sha:0:12}: $( ((behind > 0)) && echo "update from $BASE (behind $behind), then ")wait for required checks, then merge --match-head-commit$( ((ap)) && echo " (approval-path, authorized by Nick)")"
        return 0
    fi

    if ((behind > 0)); then
        say "#$n is behind $BASE by $behind; updating from $BASE"
        update_branch "$n" "$sha" || { fail_pr "$n"; return 1; }
        sha=$new_sha
    fi
    say "#$n waiting for required checks on ${sha:0:12}"
    wait_checks "$n" "$sha" || { fail_pr "$n"; return 1; }
    if ! out=$(gh pr merge "$n" --repo "$repo" --merge --match-head-commit "$sha" 2>&1); then
        reason="gh pr merge refused ${sha:0:12}: ${out//$'\n'/ }"
        fail_pr "$n"
        return 1
    fi
    say "#$n merged at ${sha:0:12}"
    if ((ap)); then
        gh pr comment "$n" --repo "$repo" --body "merge-queue: merged ${sha:0:12} on green required checks. This approval-path PR was merged on Nick's explicit authorization (\`--authorized $n\`, ADR-019 Decision 5)." >/dev/null || die "merged #$n but cannot comment on it"
    fi
    return 0
}

for n in $queue; do
    rc=0
    process "$n" || rc=$?
    if ((once && rc != 2)); then
        say "--once: stopping after #$n"
        break
    fi
done
