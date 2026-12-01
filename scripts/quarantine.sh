#!/usr/bin/env bash
# Reads the flake quarantine list, ci/quarantine.yml (issue #2367), and turns
# it into the patterns the test runners take. One reader, so the gating jobs,
# the nightly run and scripts/quarantine-check.sh agree on what an entry is.
#
#   quarantine.sh entries            the entries, one per line, tab-separated:
#                                    suite, test, issue, since, waiver.
#                                    Fails, naming the line, on a bad entry.
#   quarantine.sh skip-regex SUITE   the pattern a gating job skips with, or
#                                    nothing when no entry is of that suite:
#                                      go          go test -skip PATTERN
#                                      vitest      CONCH_QUARANTINE_VITEST, read
#                                                  by web/vite.config.ts as the
#                                                  test name pattern
#                                      playwright  CONCH_QUARANTINE_PLAYWRIGHT, read
#                                                  by web/playwright.config.ts as
#                                                  grepInvert
#   quarantine.sh run-regex SUITE TEST
#                                    the pattern that selects that one entry's
#                                    test (go test -run, vitest -t, playwright
#                                    --grep), for the nightly quarantined run.
#
# QUARANTINE_FILE names another list (the tests use it). The file is a small
# subset of YAML, described at the top of ci/quarantine.yml; this reads that
# subset only and fails on anything else, rather than guess.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
file=${QUARANTINE_FILE:-$root/ci/quarantine.yml}

usage() {
    echo "usage: quarantine.sh entries | skip-regex go|vitest|playwright | run-regex SUITE TEST" >&2
    exit 2
}

# entries: parse and validate the list. Structural errors and bad fields are
# printed as FILE:LINE: message on stderr, and the exit status is 1.
entries() {
    [[ -f $file ]] || { echo "quarantine: $file: no such file" >&2; return 1; }
    awk -v OFS='\t' '
        function err(line, msg) { printf "quarantine: %s:%d: %s\n", FILENAME, line, msg > "/dev/stderr"; bad = 1 }
        function unquote(v, line) {
            sub(/[ ]+$/, "", v)
            if (v ~ /^"/) {
                if (v !~ /^"[^"]*"$/) { err(line, "a quoted value must end with its quote and hold no other quote"); return "" }
                return substr(v, 2, length(v) - 2)
            }
            if (v ~ /"/) err(line, "a value with a double quote must be wrapped in double quotes, and hold no other")
            return v
        }
        function finish(   t, s, k) {
            if (!open) return
            open = 0
            for (k in req) if (!(k in f)) err(start, "entry has no " k)
            t = f["test"]; s = f["suite"]
            if ("suite" in f && s !~ /^(go|vitest|playwright)$/) err(start, "suite \"" s "\" is not go, vitest or playwright")
            if ("issue" in f && f["issue"] !~ /^[1-9][0-9]*$/) err(start, "issue \"" f["issue"] "\" is not an issue number")
            if ("since" in f && f["since"] !~ /^[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]$/) err(start, "since \"" f["since"] "\" is not a YYYY-MM-DD date")
            if ("waiver" in f && f["waiver"] !~ /^[^:]+: *[^ ]/) err(start, "waiver \"" f["waiver"] "\" is not \"who: why\"")
            if (s == "go" && t !~ /^(Test|Fuzz)[A-Za-z0-9_]*$/) err(start, "go test \"" t "\" is not a top-level test name (TestName)")
            if (s == "vitest" && t !~ /^web\/[^ ]+\.test\.tsx? > ./) err(start, "vitest test \"" t "\" is not \"web/<file>.test.ts > <name>\"")
            if (s == "playwright" && t !~ /^web\/e2e\/[^ ]+\.spec\.ts > ./) err(start, "playwright test \"" t "\" is not \"web/e2e/<file>.spec.ts > <title>\"")
            if ((s, t) in seen) err(start, "test \"" t "\" is listed twice (also line " seen[s, t] ")")
            seen[s, t] = start
            out[++n] = s OFS t OFS f["issue"] OFS f["since"] OFS f["waiver"]
            delete f
        }
        BEGIN { req["test"]; req["suite"]; req["issue"]; req["since"]; known["waiver"]; for (k in req) known[k] }
        /\t/ { err(FNR, "tab character"); next }
        /^[ ]*(#.*)?$/ { next }
        !header {
            if ($0 ~ /^quarantine:[ ]*\[\][ ]*$/) { header = 1; empty = 1; next }
            if ($0 ~ /^quarantine:[ ]*$/) { header = 1; next }
            err(FNR, "expected \"quarantine:\" or \"quarantine: []\""); exit 1
        }
        empty { err(FNR, "nothing may follow \"quarantine: []\" but comments"); next }
        {
            line = $0
            match(line, /^[ ]*/); indent = RLENGTH
            if (substr(line, indent + 1, 2) == "- ") {
                if (dash == "") dash = indent
                if (indent != dash) { err(FNR, "entries must all start at the same indentation"); next }
                finish()
                open = 1; start = FNR
                line = substr(line, indent + 3)
            } else {
                if (!open) { err(FNR, "expected an entry, \"- test: ...\""); next }
                if (indent != dash + 2) { err(FNR, "a field must be indented two spaces past the dash of its entry"); next }
                line = substr(line, indent + 1)
            }
            if (line !~ /^[a-z]+:( |$)/) { err(FNR, "expected \"key: value\""); next }
            key = line; sub(/:.*/, "", key)
            val = line; sub(/^[a-z]+:[ ]*/, "", val)
            if (!(key in known)) { err(FNR, "unknown field \"" key "\" (test, suite, issue, since, waiver)"); next }
            if (key in f) { err(FNR, "field \"" key "\" given twice"); next }
            f[key] = unquote(val, FNR)
            if (f[key] == "") err(FNR, "field \"" key "\" is empty")
        }
        END {
            if (!header && !bad) err(FNR, "expected \"quarantine:\" or \"quarantine: []\"")
            if (header && !empty && !open && n == 0 && !bad) err(FNR, "\"quarantine:\" has no entries; write \"quarantine: []\"")
            finish()
            if (bad) exit 1
            for (i = 1; i <= n; i++) print out[i]
        }
    ' "$file"
}

# esc: a literal string as a regular expression that means the same in Go's
# RE2 and in JavaScript.
esc() { sed 's/[][\.*+?^${}()|/]/\\&/g' <<<"$1"; }

# name: the part of a vitest or playwright id after the file.
name_of() { printf '%s' "${1#* > }"; }
file_of() { printf '%s' "${1%% > *}"; }

# The pattern that matches one entry, before anchoring.
#   go          the test name, whole: ^(A|B)$ once joined
#   vitest      vitest's full test name, "describe > test", whole
#   playwright  Playwright's grep title is "project file describe title
#               @tags", space-separated, with the file relative to web/e2e;
#               anchored on the title's end or a tag, so "sends" is not
#               "sends twice"
one() {
    local suite=$1 test=$2 f
    case $suite in
        go) esc "$test" ;;
        vitest) esc "$(name_of "$test")" ;;
        playwright)
            f=$(file_of "$test")
            f=${f#web/e2e/}
            local title
            title=$(name_of "$test")
            esc "$f ${title// > / }"
            ;;
    esac
}

wrap() {
    local suite=$1 alt=$2
    case $suite in
        go) printf '^(%s)$\n' "$alt" ;;
        vitest) printf '^(?!(?:%s)$)\n' "$alt" ;;
        playwright) printf '(^| )(?:%s)( @|$)\n' "$alt" ;;
    esac
}

skip_regex() {
    local suite=$1 list s t alt=''
    case $suite in go | vitest | playwright) ;; *) usage ;; esac
    list=$(entries)
    while IFS=$'\t' read -r s t _; do
        [[ $s == "$suite" ]] || continue
        alt+=${alt:+|}$(one "$s" "$t")
    done <<<"$list"
    [[ -z $alt ]] || wrap "$suite" "$alt"
}

run_regex() {
    local suite=$1 test=$2
    case $suite in
        go) printf '^%s$\n' "$(one go "$test")" ;;
        vitest) printf '^%s$\n' "$(one vitest "$test")" ;;
        playwright) printf '(^| )%s( @|$)\n' "$(one playwright "$test")" ;;
        *) usage ;;
    esac
}

case ${1:-} in
    entries) [[ $# -eq 1 ]] || usage; entries ;;
    skip-regex) [[ $# -eq 2 ]] || usage; skip_regex "$2" ;;
    run-regex) [[ $# -eq 3 ]] || usage; run_regex "$2" "$3" ;;
    *) usage ;;
esac
