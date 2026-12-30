#!/usr/bin/env bash
# go-test-timeout-check.sh — in every workflow job, go's own `go test -timeout`
# runs out before GitHub stops the job (issue #3636). Then a hanging test ends
# with go's report, which names it, and not with a bare "cancelled".
#
# The rule: -timeout plus 10 minutes is at most timeout-minutes. The 10 minutes
# are for checkout, setup and the build, which go's clock does not count. A job
# with no timeout-minutes has GitHub's 360. A step's own timeout-minutes counts
# too.
#
# It reads the `run:` scripts of the workflows: `go test` and the flag on one
# line (backslash continuations are joined). A job with no -timeout there
# passes. A -timeout it cannot read fails: on a line without a literal
# `go test`, in an env value, as a variable, or beside a timeout-minutes that
# is not a number. A go test run by a script or a make target is not seen.
#
# Usage:
#   go-test-timeout-check.sh              check this repository's workflows
#   go-test-timeout-check.sh -C <dir>     the same, in the repository at <dir>
#   go-test-timeout-check.sh <file>...    check the named files
#
# It needs yq and jq, as the other workflow checks do.
set -euo pipefail

SETUP_MINUTES=10

root=
if [ "${1-}" = -C ]; then
    [ "$#" -eq 2 ] || { echo "usage: go-test-timeout-check.sh [-C <dir> | <file>...]" >&2; exit 2; }
    root=$2
    shift 2
elif [ "$#" -eq 0 ]; then
    root="$(dirname "$0")/.."
fi
if [ -n "$root" ]; then
    cd "$root"
    shopt -s nullglob
    set -- .github/workflows/*.yml .github/workflows/*.yaml
    [ "$#" -gt 0 ] || { echo "go-test-timeout-check: no workflow files found" >&2; exit 2; }
fi

yq_version=$(yq --version)
workflow_json() {
    if [[ $yq_version == *mikefarah/yq* ]]; then
        yq -o=json 'explode(.)' <"$1"
    else
        yq '.' <"$1"
    fi
}

# One line a finding: "ok<TAB>text" for a job that fits, "bad<TAB>text" else.
# shellcheck disable=SC2016
program='
def flag($dashes): "(^|[\\s\"\u0027=])" + $dashes + "(test\\.)?timeout(?![A-Za-z0-9_-])";
def minutes:
  if test("^([0-9]+([.][0-9]+)?[hms])+$") then
    [match("([0-9]+([.][0-9]+)?)([hms])"; "g")
     | (.captures[0].string | tonumber) * ({h: 60, m: 1, s: (1 / 60)}[.captures[2].string])] | add
  else null end;
def env_timeout: (. // {}) | tostring | test("-(test[.])?timeout(?![A-Za-z0-9_-])");
def commands:
  split("\n") | map(select(test("^\\s*#") | not)) | join("\n")
  | gsub("\\\\\r?\n"; " ") | split("\n");

def job($name; $wfenv):
  "\($file): job \($name)" as $where
  | if type != "object" then "bad\t\($where): not a mapping"
    elif has("uses") and (has("steps") | not) then empty
    elif (.steps | type) != "array" then "bad\t\($where): cannot read its steps"
    else
      . as $job
      | (if ($wfenv | env_timeout) or (.env | env_timeout) or any(.steps[]; .env | env_timeout)
         then "bad\t\($where): cannot read a -timeout set in env; write it on the go test line"
         else empty end),
        (.steps[] | . as $step
         | select(has("run"))
         | if (.run | type) != "string" then "bad\t\($where): cannot read a run script"
           else
             .run | commands[] | . as $line
             | if test("(^|[\\s;&|()\"\u0027=])go\\s+test(\\s|$)") then
                 ([match(flag("--?"); "g")] | length) as $flags
                 | [match(flag("--?") + "(=|\\s+)[\"\u0027]?(?<v>[^\\s\"\u0027;&|)]+)"; "g")
                    | .captures[] | select(.name == "v") | .string] as $values
                 | if $flags == 0 then empty
                   elif ($values | length) != $flags or any($values[]; minutes == null and . != "0") then
                     "bad\t\($where): cannot read the -timeout value: \($line)"
                   elif any($values[]; (minutes // 0) == 0) then
                     "bad\t\($where): -timeout 0 turns go\u0027s timeout off: \($line)"
                   else
                     ($values | map(minutes) | max) as $go
                     | [($job["timeout-minutes"] // 360), ($step["timeout-minutes"] // 360)] as $limits
                     | if any($limits[]; type != "number") then
                         "bad\t\($where): cannot read timeout-minutes"
                       else
                         ($limits | min) as $limit
                         | "go test -timeout \($go)m, timeout-minutes \($limit)" as $what
                         | if $go + $setup <= $limit then "ok\t\($where): \($what)"
                           else "bad\t\($where): \($what): needs at least \($go + $setup)" end
                       end
                   end
               elif test(flag("-")) then
                 "bad\t\($where): cannot read a -timeout on a line without go test: \($line)"
               else empty end
           end)
    end;

if type != "object" or (.jobs | type) != "object" or (.jobs | length) == 0 then
  "bad\t\($file): cannot read its jobs"
else
  .env as $wfenv | .jobs | to_entries[] | .key as $name | .value | job($name; $wfenv)
end
'

findings=
for file; do
    json=$(workflow_json "$file") || { echo "go-test-timeout-check: cannot parse $file" >&2; exit 2; }
    out=$("${JQ:-jq}" -r --arg file "$file" --argjson setup "$SETUP_MINUTES" "$program" <<<"$json") ||
        { echo "go-test-timeout-check: cannot read $file" >&2; exit 2; }
    findings+=${out:+$out$'\n'}
done

# A job with two such lines is named once.
findings=$(awk '!seen[$0]++' <<<"$findings")
bad=$(awk -F'\t' '$1 == "bad"' <<<"$findings" | cut -f2-)
if [ -n "$bad" ]; then
    echo "$bad"
    echo "go-test-timeout-check: give each job timeout-minutes of at least go's -timeout plus $SETUP_MINUTES (see scripts/go-test-timeout-check.sh)" >&2
    exit 1
fi
ok=$(awk -F'\t' '$1 == "ok"' <<<"$findings" | cut -f2-)
# The repository has such jobs; none found means the reading broke.
if [ -n "$root" ] && [ -z "$ok" ]; then
    echo "go-test-timeout-check: found no go test -timeout in any workflow" >&2
    exit 1
fi
[ -z "$ok" ] || echo "$ok"
echo "go-test-timeout-check: every go test -timeout fits its job"
