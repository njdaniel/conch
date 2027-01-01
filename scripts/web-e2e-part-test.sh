#!/usr/bin/env bash
# Test for scripts/web-e2e-part.sh: no spec file is left out or run twice, the
# parts go by time, ci.yml runs all of them, and web/e2e/seconds.txt names only files that exist.
set -euo pipefail
export LC_ALL=C

cd "$(git rev-parse --show-toplevel)"
script=$PWD/scripts/web-e2e-part.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0
fail() { echo "web-e2e-part-test: FAIL: $*"; fails=1; }

# parts N: the files of all N parts, one a line, sorted, repeats kept.
parts() {
    local i
    for ((i = 1; i <= $1; i++)); do "$script" "$i" "$1" | tr ' ' '\n'; done | sort
}

# The repository's own files, in the number of jobs that ci.yml has and others.
(cd web && printf '%s\n' e2e/*.spec.ts | sort) >"$tmp/all"
for n in 1 2 3 5; do
    parts "$n" >"$tmp/parts"
    diff "$tmp/all" "$tmp/parts" >"$tmp/diff" || fail "$n parts don't hold every file once: $(cat "$tmp/diff")"
done
# Each of the jobs that ci.yml starts asks for its own part of as many.
job=$(sed -n '/^  web-e2e:$/,/^  [a-z]/p' .github/workflows/ci.yml)
# shellcheck disable=SC2016 # an expression of the workflow, not of the shell
of=$(grep -o 'web-e2e-part.sh ${{ matrix.shard }} [0-9]*' <<<"$job" | awk '{ print $NF }')
shards=$(sed -n 's/^ *shard: \[\(.*\)\]$/\1/p' <<<"$job" | tr -d ' ')
[[ $of =~ ^[0-9]+$ ]] || fail "ci.yml doesn't run web-e2e-part.sh as this test expects"
[ "$shards" = "$(seq -s, 1 "${of:-0}")" ] || fail "ci.yml divides the files in \"$of\" and runs the parts \"$shards\""
# A release needs every one of them: its CI gate and the record's checker name the same parts.
want=$(for ((i = 1; i <= ${of:-0}; i++)); do echo "web-e2e ($i/$of)"; done)
gate=$(grep '^jobs=' scripts/release-evidence-gates.sh | grep -o 'web-e2e ([0-9]*/[0-9]*)' || true)
[ "$gate" = "$want" ] || fail "scripts/release-evidence-gates.sh doesn't name the parts that ci.yml runs: $gate"
record=$(sed -n '/^func ReleaseEvidenceGateNames/,/^}/p' pkg/updateschema/release_evidence.go | grep -o 'web-e2e ([0-9]*/[0-9]*)' || true)
[ "$record" = "$want" ] || fail "pkg/updateschema's ReleaseEvidenceGateNames doesn't name the parts that ci.yml runs: $record"

while read -r seconds name rest; do
    [[ $seconds == \#* || -z $seconds ]] && continue
    [[ $seconds =~ ^[0-9]+$ && -n $name && -z $rest ]] || fail "seconds.txt: not \"SECONDS NAME\": $seconds $name $rest"
    [ -e "web/e2e/$name.spec.ts" ] || fail "seconds.txt names $name, which isn't a spec file"
done <web/e2e/seconds.txt
dup=$(awk '!/^#/ { print $2 }' web/e2e/seconds.txt | sort | uniq -d)
[ -z "$dup" ] || fail "seconds.txt names twice: $dup"

# Made-up files: by time, not by number or name, and a new one has a place.
mkdir "$tmp/e2e"
touch "$tmp"/e2e/{a,b,c,d,new}.spec.ts
printf '# times\n100 a\n60 b\n50 c\n5 d\n' >"$tmp/e2e/seconds.txt"
got1=$(WEB_E2E_DIR=$tmp/e2e "$script" 1 2) got2=$(WEB_E2E_DIR=$tmp/e2e "$script" 2 2)
[ "$got1" = "e2e/a.spec.ts e2e/new.spec.ts e2e/d.spec.ts" ] || fail "part 1 of 2: $got1"
[ "$got2" = "e2e/b.spec.ts e2e/c.spec.ts" ] || fail "part 2 of 2: $got2"

for args in "" "0 3" "4 3" "1" "a 3"; do
    # shellcheck disable=SC2086 # the words are the arguments
    if "$script" $args >/dev/null 2>&1; then fail "accepted \"$args\""; fi
done
if WEB_E2E_DIR=$tmp "$script" 1 1 >/dev/null 2>&1; then fail "accepted a folder with no spec files"; fi
if WEB_E2E_DIR=$tmp/e2e "$script" 6 6 >/dev/null 2>&1; then fail "accepted an empty part"; fi

mkdir "$tmp/e2e/sub"
for odd in "c+d" "e f" "a.b" ".x" "sub/g"; do
    touch "$tmp/e2e/$odd.spec.ts"
    if WEB_E2E_DIR=$tmp/e2e "$script" 1 2 >/dev/null 2>&1; then fail "accepted a file named \"$odd\""; fi
    rm "$tmp/e2e/$odd.spec.ts"
done
rm "$tmp/e2e/seconds.txt"
if WEB_E2E_DIR=$tmp/e2e "$script" 1 2 >/dev/null 2>&1; then fail "accepted a folder with no seconds.txt"; fi

[ "$fails" = 0 ] || exit 1
echo "web-e2e-part-test: PASS"
