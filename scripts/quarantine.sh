#!/usr/bin/env bash
# Reads the flake quarantine list, ci/quarantine.yml (issue #2367), and turns
# it into the patterns the test runners take. One reader, so the gating jobs,
# the nightly run and scripts/quarantine-check.sh agree on what an entry is.
#
#   quarantine.sh entries            the entries, one per line, tab-separated:
#                                    suite, test, issue, since, waiver.
#                                    Fails, naming the line, on a bad entry.
#   quarantine.sh skip SUITE         what a gating job skips, or nothing when
#                                    no entry is of that suite:
#                                      go          go test -skip PATTERN
#                                      vitest      CONCH_QUARANTINE_VITEST, the
#                                                  ids, read by web/vite.config.ts
#                                      desktop-vitest
#                                                  CONCH_QUARANTINE_DESKTOP_VITEST,
#                                                  ids read by desktop/vitest configs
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
    echo "usage: quarantine.sh entries | skip go|vitest|desktop-vitest|playwright | run-regex SUITE TEST" >&2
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
        function finish(   t, s, k, path) {
            if (!open) return
            open = 0
            for (k in req) if (!(k in f)) err(start, "entry has no " k)
            t = f["test"]; s = f["suite"]
            if ("suite" in f && s !~ /^(go|vitest|desktop-vitest|playwright)$/) err(start, "suite \"" s "\" is not go, vitest, desktop-vitest or playwright")
            if ("issue" in f && f["issue"] !~ /^[1-9][0-9]*$/) err(start, "issue \"" f["issue"] "\" is not an issue number")
            if ("since" in f && f["since"] !~ /^[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]$/) err(start, "since \"" f["since"] "\" is not a YYYY-MM-DD date")
            if ("waiver" in f && f["waiver"] !~ /^[^:]+: *[^ ]/) err(start, "waiver \"" f["waiver"] "\" is not \"who: why\"")
            if (s == "go" && t !~ /^(Test|Fuzz)[A-Za-z0-9_]*$/) err(start, "go test \"" t "\" is not a top-level test name (TestName)")
            if (s == "vitest" && t !~ /^web\/[^ ]+\.test\.tsx? > ./) err(start, "vitest test \"" t "\" is not \"web/<file>.test.ts > <name>\"")
            if (s == "desktop-vitest") {
                path = t; sub(/ > .*/, "", path)
                if (t !~ /^desktop\/tests\/(unit|e2e)\/([^ /]+\/)*[^ /]+\.test\.ts > ./ || path ~ /\/\.\.?\//)
                    err(start, "desktop-vitest test \"" t "\" must use \"desktop/tests/unit/<file>.test.ts > <name>\" or \"desktop/tests/e2e/<file>.test.ts > <name>\"")
            }
            if (s == "playwright" && t !~ /^web\/e2e\/[^ ]+\.spec\.ts > ./) err(start, "playwright test \"" t "\" is not \"web/e2e/<file>.spec.ts > <title>\"")
            if ((s, t) in seen) err(start, "test \"" t "\" is listed twice (also line " seen[s, t] ")")
            seen[s, t] = start
            out[++n] = s OFS t OFS f["issue"] OFS f["since"] OFS f["waiver"]
            delete f
        }
        BEGIN { req["test"]; req["suite"]; req["issue"]; req["since"]; known["waiver"]; for (k in req) known[k] }
        { sub(/\r$/, "") }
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

# Playwright's grep title (TestCase._grepTitleWithTags in Playwright 1.61) is
# the title path joined by single spaces: the root's empty title (so a leading
# space, once the project is attached to the root), the project, the file
# relative to web/e2e, each describe title, the test title, each element
# followed by the tags given in its options ({ tag: '@x' }). A tag written
# into a title is just part of that title. The pattern for one entry is that
# path with each element matched whole and room for option tags after each,
# anchored at both ends: "sends" is not "sends twice", nor
# "sends @alice in #general". (A title that differs from a listed one only by
# trailing @words written into it cannot be told from option tags.)
pw_tags='(?: @[^ ]+)*'
pw_one() {
    local test=$1 f rest seg out
    f=$(file_of "$test")
    out="$(esc "${f#web/e2e/}")$pw_tags"
    rest=$(name_of "$test")
    while :; do
        seg=${rest%% > *}
        out+=" $(esc "$seg")$pw_tags"
        [[ $rest == *' > '* ]] || break
        rest=${rest#* > }
    done
    printf '%s' "$out"
}
pw_wrap() { printf '^ ?[^ ]+%s (?:%s)$\n' "$pw_tags" "$1"; }

# skip SUITE: what a gating job skips.
#   go          a -skip pattern: the names, whole, ^(A|B)$
#   playwright  a grepInvert pattern, the entries' grep titles (above)
#   vitest      the ids, one per line, with the file relative to web/: vitest's
#               test name pattern cannot name a file, so the setup file
#               web/src/testQuarantine.ts compares the file and the full test
#               name ("describe > test") of each test with these
#   desktop-vitest
#               the same, relative to desktop/, read by tests/testQuarantine.ts
skip() {
    local suite=$1 list s t alt='' ids=''
    case $suite in go | vitest | desktop-vitest | playwright) ;; *) usage ;; esac
    list=$(entries)
    while IFS=$'\t' read -r s t _; do
        [[ $s == "$suite" ]] || continue
        case $suite in
            go) alt+=${alt:+|}$(esc "$t") ;;
            playwright) alt+=${alt:+|}$(pw_one "$t") ;;
            vitest) ids+="${t#web/}"$'\n' ;;
            desktop-vitest) ids+="${t#desktop/}"$'\n' ;;
        esac
    done <<<"$list"
    case $suite in
        go) [[ -z $alt ]] || printf '^(%s)$\n' "$alt" ;;
        playwright) [[ -z $alt ]] || pw_wrap "$alt" ;;
        vitest | desktop-vitest) printf '%s' "$ids" ;;
    esac
}

# run-regex SUITE TEST: the pattern that selects that one test, for the
# nightly run (go test -run, vitest -t with the file as the filter,
# playwright --grep).
run_regex() {
    local suite=$1 test=$2
    case $suite in
        go) printf '^%s$\n' "$(esc "$test")" ;;
        vitest | desktop-vitest) printf '^%s$\n' "$(esc "$(name_of "$test")")" ;;
        playwright) pw_wrap "$(pw_one "$test")" ;;
        *) usage ;;
    esac
}

case ${1:-} in
    entries) [[ $# -eq 1 ]] || usage; entries ;;
    skip) [[ $# -eq 2 ]] || usage; skip "$2" ;;
    run-regex) [[ $# -eq 3 ]] || usage; run_regex "$2" "$3" ;;
    *) usage ;;
esac
