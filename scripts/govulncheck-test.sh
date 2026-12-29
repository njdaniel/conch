#!/usr/bin/env bash
# A cold cache needs the Go tool/module downloads. The cases use no remote database.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
cp -R "$here/testdata/govulncheck/." "$tmp"
cd "$tmp"
go mod download golang.org/x/text
bash "$here/govulncheck.sh" --install "$tmp/bin"

export GOVULNCHECK_BIN=$tmp/bin/govulncheck
export GOVULNCHECK_ACCEPTED_FILE=$tmp/accepted
export GOVULNCHECK_DB=file://$tmp/db
export GOPROXY=off HTTPS_PROXY=http://127.0.0.1:1 NO_PROXY='' no_proxy=''
id=GO-2022-1059
valid=$(date -u -d '+90 days' +%F)

run_case() {
    local name=$1 expected=$2 message=$3 detail=${4:-} status=0 output
    output=$(bash "$here/govulncheck.sh" 2>&1) || status=$?
    if [[ $status != "$expected" || $output != *"$message"* || $output != *"$detail"* ]]; then
        printf 'FAIL %s (exit %s, expected %s)\n%s\n' "$name" "$status" "$expected" "$output" >&2
        exit 1
    fi
    printf 'PASS %s\n' "$name"
}

: > accepted
run_case 'known vulnerable call' 1 "$id is called (golang.org/x/text/language.ParseAcceptLanguage)"
printf '%s|%s|%s\n' "$id" "$valid" 'fixture reviewer|test acceptance' > accepted
run_case 'accepted call at 90-day limit' 0 "$id accepted through $valid"

printf '%s|%s|%s\n' "$id" "$(date -u -d yesterday +%F)" 'fixture reviewer|test acceptance' > accepted
run_case 'expired acceptance' 1 "$id acceptance expired"

printf '%s|%s|%s\n' "$id" "$(date -u -d '+92 days' +%F)" 'fixture reviewer|test acceptance' > accepted
run_case 'acceptance over 90 days' 1 "$id end date is more than 90 days ahead"

printf '%s|%s|%s\n' "$id" "$valid" 'fixture reviewer|test acceptance' > accepted
cat > main.go <<'EOF'
package main

import _ "golang.org/x/text/language"

func main() {}
EOF
run_case 'unused acceptance for imported package' 1 "$id acceptance is unused"
: > accepted
run_case 'import without a vulnerable call' 0 'no unaccepted advisories with call paths'

# Use the real database URL and refuse its connection through a loopback proxy.
unset GOVULNCHECK_DB
run_case 'database connection refused' 2 'vulnerability database unavailable' 'connection refused'

printf '\n' >> main.go
printf 'this is not Go code\n' >> main.go
run_case 'package load failure stays a failure' 1 'scan failed'
