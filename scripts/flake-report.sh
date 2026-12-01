#!/usr/bin/env bash
# The weekly flake report (issue #2367; flake policy in
# docs/design/release-engineering/00-design.md §3.3): the first-attempt
# failure rate of each CI job over the last days, from `gh run list` and each
# run's first attempt, printed as markdown. A job that fails on its first
# attempt and passes when the run is re-run is a flake: it needs a `Flake:`
# issue, and on a second sighting an entry in ci/quarantine.yml.
#
#   flake-report.sh [--days N] [--workflow FILE] [--branch NAME] [--repo OWNER/NAME]
#
# Defaults: 7 days, ci.yml, branch main (a failure on a pull request branch is
# as often the change as a flake; --branch '' takes every branch), this
# checkout's repository. A job counts once per completed run, by its first
# attempt's conclusion: success passes, failure or timed_out fails, anything
# else (cancelled, skipped) is left out. Needs gh, signed in, and jq.
# .github/workflows/quarantine.yml runs it weekly into the run's summary.
set -euo pipefail

usage() { echo "usage: flake-report.sh [--days N] [--workflow FILE] [--branch NAME] [--repo OWNER/NAME]" >&2; exit 2; }
days=7
workflow=ci.yml
branch=main
while [[ $# -gt 0 ]]; do
    case $1 in
        --days) [[ $# -ge 2 ]] || usage; days=$2; shift 2 ;;
        --workflow) [[ $# -ge 2 ]] || usage; workflow=$2; shift 2 ;;
        --branch) [[ $# -ge 2 ]] || usage; branch=$2; shift 2 ;;
        --repo) [[ $# -ge 2 ]] || usage; export GH_REPO=$2; shift 2 ;;
        *) usage ;;
    esac
done
[[ $days =~ ^[1-9][0-9]*$ ]] || { echo "flake-report: --days must be a positive number" >&2; exit 2; }
command -v gh >/dev/null || { echo "flake-report: gh is not installed" >&2; exit 1; }
command -v jq >/dev/null || { echo "flake-report: jq is not installed" >&2; exit 1; }

since=$(date -u -d "-$days days" +%F)
today=$(date -u +%F)

args=(run list --workflow "$workflow" --created ">=$since" --limit 1000 --json 'databaseId,attempt,status,conclusion')
[[ -z $branch ]] || args+=(--branch "$branch")
runs=$(gh "${args[@]}" | jq -r '.[] | select(.status == "completed") | "\(.databaseId) \(.attempt)"')

# One line per job and run: name, first attempt's outcome, and whether a
# re-run of the run passed it (attempt > 1 and the job's last attempt passed).
# The jobs API is paginated; --paginate prints one JSON document per page.
jobs() { gh api --paginate "repos/{owner}/{repo}/actions/runs/$1/attempts/$2/jobs?per_page=100" | jq -r '.jobs[] | [.name, (.conclusion // "none")] | @tsv'; }

nruns=0
nrerun=0
lines=''
while read -r id attempt; do
    [[ -n $id ]] || continue
    nruns=$((nruns + 1))
    first=$(jobs "$id" 1)
    last=''
    if ((attempt > 1)); then
        nrerun=$((nrerun + 1))
        last=$(jobs "$id" "$attempt")
    fi
    lines+=$(awk -F'\t' -v OFS='\t' '
        NR == FNR { if ($2 == "success") passed[$1] = 1; next }
        $2 == "success" { print $1, "pass", 0; next }
        $2 == "failure" || $2 == "timed_out" { print $1, "fail", ($1 in passed) ? 1 : 0 }
    ' <(printf '%s\n' "$last") <(printf '%s\n' "$first"))$'\n'
done <<<"$runs"

where="$workflow${branch:+ on $branch}"
echo "## First-attempt failure rate, $where, $since to $today"
echo
if ((nruns == 0)); then
    echo "No completed runs of $where in the last $days days."
    exit 0
fi
echo "$nruns completed runs, $nrerun of them re-run. Each job counts once per run, by its first attempt; cancelled and skipped jobs are left out. \"Passed on re-run\" is a first-attempt failure that a later attempt of the same run passed: a flake, which needs a \`Flake:\` issue (a second sighting goes on ci/quarantine.yml)."
echo
echo "| Job | First attempts | Failed | Rate | Passed on re-run |"
echo "|---|---:|---:|---:|---:|"
printf '%s' "$lines" | awk -F'\t' '
    NF < 3 { next }
    { n[$1]++; if ($2 == "fail") f[$1]++; r[$1] += $3 }
    END {
        for (j in n) printf "%d\t%s\t%d\t%d\t%d\n", (f[j] * 100000) / n[j], j, n[j], f[j] + 0, r[j] + 0
    }
' | sort -t$'\t' -k1,1nr -k2,2 | awk -F'\t' '
    { tn += $3; tf += $4; tr += $5
      printf "| %s | %d | %d | %.1f%% | %d |\n", $2, $3, $4, ($4 * 100) / $3, $5 }
    END { if (tn) printf "| **all jobs** | %d | %d | %.1f%% | %d |\n", tn, tf, (tf * 100) / tn, tr }
'
