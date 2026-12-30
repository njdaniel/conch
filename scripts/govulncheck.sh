#!/usr/bin/env bash
# Run from the Go module to scan. Exit 2 means the advisory database was unavailable.
set -euo pipefail

install_scanner() {
    GOBIN=$1 go install golang.org/x/vuln/cmd/govulncheck@v1.11.0
}

if [[ ${1:-} == --install ]]; then
    install_scanner "$2"
    exit
fi

root=$(cd "$(dirname "$0")/.." && pwd)
accepted_file=${GOVULNCHECK_ACCEPTED_FILE:-$root/ci/govulncheck-accepted.txt}
db=${GOVULNCHECK_DB:-https://vuln.go.dev}
today=$(date -u +%F)
latest=$(date -u -d '+90 days' +%F)
declare -A accepted=() found=()

fail() { echo "govulncheck: $*" >&2; exit 1; }

line_number=0
while IFS= read -r line || [[ -n $line ]]; do
    ((line_number += 1))
    [[ $line =~ ^[[:space:]]*(#|$) ]] && continue
    IFS='|' read -r id until by reason <<<"$line"
    [[ $id =~ ^GO-[0-9]{4}-[0-9]+$ && $by == *[![:space:]]* &&
        $reason == *[![:space:]]* && $reason != *'|'* ]] ||
        fail "invalid accepted advisory entry on line $line_number. Use ID|end date|accepted by|reason"
    [[ $until =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ &&
        $(date -u -d "$until" +%F 2>/dev/null) == "$until" ]] || fail "$id has an invalid end date"
    [[ $until < $today ]] && fail "$id acceptance expired on $until"
    [[ $until > $latest ]] && fail "$id end date is more than 90 days ahead"
    [[ -v accepted[$id] ]] && fail "$id has duplicate acceptances"
    accepted[$id]=$until
done <"$accepted_file"

tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
# Keep the CI tool separate from the module. JSON includes imported and called findings.
scanner=${GOVULNCHECK_BIN:-$tmp/govulncheck}
if [[ -z ${GOVULNCHECK_BIN:-} ]]; then
    install_scanner "$tmp" || fail 'could not install the scanner'
fi
if ! "$scanner" -format=json -db "$db" ./... >"$tmp/scan" 2>"$tmp/errors"; then
    # The pinned scanner wraps HTTP failures from the advisory index or an advisory fetch.
    if grep -Eq '^govulncheck: fetching vulnerabilities: (Get "https?://|HTTP GET https?://)' "$tmp/errors"; then
        echo 'govulncheck: vulnerability database unavailable. The scan did not complete.'
        cat "$tmp/errors" >&2
        exit 2
    fi
    cat "$tmp/errors" >&2
    fail 'scan failed'
fi

# Only a finding whose first frame names a function has a call path in a source scan.
findings=$(jq -rs '
    if .[0].config.scan_level != "symbol" then error("expected a symbol scan") else
        map(.finding | select(.trace[0].function != null)) | unique_by(.osv)[] |
        [.osv, .trace[0].package, .trace[0].function] | @tsv
    end
' "$tmp/scan") || fail 'could not read scanner output'

status=0
while IFS=$'\t' read -r id package function; do
    [[ -n $id ]] || continue
    found[$id]=1
    if [[ -v accepted[$id] ]]; then
        echo "govulncheck: $id accepted through ${accepted[$id]}"
    else
        echo "govulncheck: $id is called ($package.$function)"
        status=1
    fi
done <<<"$findings"

for id in "${!accepted[@]}"; do
    if [[ ! -v found[$id] ]]; then
        echo "govulncheck: $id acceptance is unused. Remove it."
        status=1
    fi
done
if ((status == 0)); then
    echo 'govulncheck: no unaccepted advisories with call paths'
fi
exit "$status"
