#!/usr/bin/env bash
# Test go-test-timeout-check.sh with small workflows that must pass and fail.
# The case lines are single-quoted workflow text: nothing in them may expand.
# shellcheck disable=SC2016,SC1003
set -euo pipefail

check="$(cd "$(dirname "$0")" && pwd)/go-test-timeout-check.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
failed=0

# workflow <job lines> <run line>...: one job, "t", with one run step.
workflow() {
    local job=$1
    shift
    printf 'name: f\non: push\njobs:\n  t:\n    runs-on: ubuntu-latest\n'
    [ -z "$job" ] || printf '    %s\n' "$job"
    printf '    steps:\n      - run: |\n'
    printf '          %s\n' "$@"
}

# expect <status> <text in the output> <name> <job lines> <run line>...
expect() {
    local status=$1 text=$2 name=$3 got=0 out
    shift 3
    workflow "$@" >"$work/w.yml"
    out=$("$check" "$work/w.yml" 2>&1) || got=$?
    if [ "$got" -ne "$status" ] || ! grep -qF -- "$text" <<<"$out"; then
        printf 'FAIL %s: status %s, want %s with "%s"\n%s\n' "$name" "$got" "$status" "$text" "$out"
        failed=1
    fi
}

t30='timeout-minutes: 30'
expect 1 'needs at least 35' 'the job limit of #3636' "$t30" 'go test -race -timeout 25m ./...'
expect 0 'timeout-minutes 40' 'room for the build' 'timeout-minutes: 40' 'go test -race -timeout 25m ./...'
expect 0 'timeout-minutes 35' 'exactly enough' 'timeout-minutes: 35' 'go test -timeout=25m ./...'
expect 0 'timeout-minutes 360' "GitHub's default limit" '' 'go test -race -timeout 60m ./...'
expect 1 'needs at least 370' 'over the default limit' '' 'go test -timeout 6h ./...'
expect 1 'needs at least 35' 'continued line' "$t30" 'go test -race \' '  -timeout 25m ./...'
expect 1 'needs at least 100' 'hours and minutes' "$t30" 'go test --timeout "1h30m" ./...'
expect 1 'needs at least 35' 'the second go test' "$t30" 'go test -timeout 5m ./a' 'go test -timeout 25m ./b'
expect 1 'needs at least 35' 'test.timeout' "$t30" 'go test ./... -args -test.timeout=25m'
expect 0 'every go test' 'no -timeout' "$t30" 'go test ./...'
expect 0 'every go test' 'other timeouts' "$t30" 'curl --connect-timeout 5 --timeout 9 x' '# go test -timeout 99m'
expect 1 'cannot read the -timeout value' 'variable value' "$t30" 'go test -timeout "$LIMIT" ./...'
expect 1 'cannot read the -timeout value' 'no value' "$t30" 'go test ./... -timeout'
expect 1 'turns go' 'timeout off' "$t30" 'go test -timeout 0 ./...'
expect 1 'without go test' 'go by variable' "$t30" '$GO test -timeout 25m ./...'
expect 1 'without go test' 'flags in a variable' "$t30" 'FLAGS="-timeout 25m"' 'go test $FLAGS ./...'
expect 1 'set in env' 'GOFLAGS' $'timeout-minutes: 30\n    env: {GOFLAGS: -timeout=25m}' 'go test ./...'
expect 1 'cannot read timeout-minutes' 'limit expression' 'timeout-minutes: ${{ matrix.limit }}' 'go test -timeout 5m ./...'
expect 2 'cannot parse' 'broken YAML' 'timeout-minutes: [' 'go test -timeout 5m ./...'

# A step's own limit cuts the job's.
printf 'jobs:\n  t:\n    timeout-minutes: 60\n    steps:\n      - timeout-minutes: 20\n        run: go test -timeout 25m ./...\n' >"$work/step.yml"
if out=$("$check" "$work/step.yml" 2>&1) || ! grep -qF 'timeout-minutes 20' <<<"$out"; then
    printf 'FAIL step limit\n%s\n' "$out"
    failed=1
fi

# In a repository, finding no go test -timeout at all is a failure.
mkdir -p "$work/repo/.github/workflows"
workflow "$t30" 'true' >"$work/repo/.github/workflows/w.yml"
if out=$("$check" -C "$work/repo" 2>&1) || ! grep -qF 'found no go test' <<<"$out"; then
    printf 'FAIL empty repository\n%s\n' "$out"
    failed=1
fi

[ "$failed" -eq 0 ] || exit 1
echo "go-test-timeout-check-test: all cases passed"
