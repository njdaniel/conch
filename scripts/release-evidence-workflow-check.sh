#!/usr/bin/env bash
# Check the release evidence trust boundaries and the desktop manifest's place
# in the checksummed and attested release.
set -euo pipefail

cd "$(dirname "$0")/.."
workflow=.github/workflows/release.yml
yq_version=$(yq --version)

# The primary control: a hash over the parts of release.yml that guard the
# release evidence. They are the workflow-level env and defaults, the
# workflow-level and every job's permissions, and the whole attest and publish
# jobs. Any change to them needs a security review, and this hash is updated in
# the same PR. The contract and the allowlist lexer below are a second layer
# that says why an edit is unsafe; they are best effort, and the pin is the
# control.
release_evidence_pin=b2e477474a0fe1cb4b91f84223b1998a0f24c4c1e9b6902965ae309ce676c77e

# Lint the shell subset used by attest and publish. Check literal command names
# (including inside $() and compound commands) and options that load programs.
# Refuse arithmetic on anything but a file size, upper-case parameters other
# than the six the jobs read, writes outside dist and checksums.txt, and literal
# paths that leave the workspace (#3039, #3044). The path rule is best effort:
# it reads words, not values made at run time, so the pin above is the control.
# Review runtime values, command and path resolution, and how allowed commands
# handle untrusted arguments and files when changing either job.
no_repository_code() {
    local run=$1
    BASH_ENV='' bash -n <<<"$run" || return
    LC_ALL=C awk -f /dev/fd/3 <<<"$run" 3<<'AWK' >&2
function refuse(reason,    consumed) {
    consumed = substr(source, 1, pos - 1)
    print "line " (gsub(/\n/, "\n", consumed) + 1) ": " reason
    exit 1
}

function expansion(    tail) {
    tail = substr(source, pos)
    if (substr(tail, 1, 2) == "$(") {
        if (tail ~ /^\$\((\\\n)*\(/) refuse("unsupported arithmetic expansion")
        pos += 2
        commands(")")
    } else if (substr(tail, 1, 2) == "${") {
        # Only simple parameters, the release name substitutions and array reads.
        if (!match(tail, /^\$\{[a-zA-Z_][a-zA-Z_0-9]*(\[@\]|#[a-zA-Z0-9_\/]+|%% \*|\/-\/\\~|\/\/\\~\/\.)?\}/))
            refuse("unsupported parameter expansion")
        tail = substr(tail, 1, RLENGTH)
        pos += RLENGTH
        match(tail, /^\$\{[a-zA-Z_][a-zA-Z_0-9]*/)
        parameter(substr(tail, 3, RLENGTH - 2))
    } else if (substr(tail, 1, 2) == "$\"" || substr(tail, 1, 2) == "$'") {
        refuse("unsupported shell quoting")
    } else if (substr(tail, 1, 2) == "$[") {
        refuse("unsupported arithmetic expansion")
    } else {
        if (match(tail, /^\$[a-zA-Z_][a-zA-Z_0-9]*/)) parameter(substr(tail, 2, RLENGTH - 1))
        pos++
    }
}

function parameter(name) {
    if (name ~ /[A-Z]/ && name !~ /^(GITHUB_RUN_ATTEMPT|GITHUB_RUN_ID|GITHUB_REPOSITORY|GITHUB_REF_NAME|GITHUB_SERVER_URL|EVIDENCE_GATES)$/)
        refuse("parameter outside the allowlist: " name)
}

function escaped() {
    if (substr(source, pos + 1, 1) == "\n") refuse("line continuation inside a shell word")
    pos += 2
}

function quoted(quote,    ch) {
    pos++
    while (pos <= length(source)) {
        ch = substr(source, pos, 1)
        if (ch == quote) {
            pos++
            return
        }
        if (quote == "\"" && ch == "\\") escaped()
        else if (quote == "\"" && ch == "$") expansion()
        else if (quote == "\"" && ch == "`") refuse("backtick substitution")
        else pos++
    }
    refuse("unclosed shell quote")
}

# Keep quotes in the raw word so a command or option cannot be assembled
# by expansion, escaping, or concatenation and still match a literal.
# Refuse an unquoted { or } in any word but a lone { or }, so brace expansion
# cannot build a path such as --dir={/,/}home or .{,.}/ (#3044).
function advance(    start, ch, tail, braces) {
    while (pos <= length(source)) {
        tail = substr(source, pos)
        if (match(tail, /^[ \t]+|^\\\n/)) pos += RLENGTH
        else if (substr(tail, 1, 1) == "#") {
            if (pos > 1 && substr(source, pos - 1, 1) !~ /[ \t\n]/) refuse("comment inside a shell word")
            if (pos > 2 && substr(source, pos - 2, 2) == "\\\n") refuse("comment after a line continuation")
            match(tail, /^#[^\n]*/)
            pos += RLENGTH
        } else break
    }
    value = ""
    if (pos > length(source)) {
        token = "eof"
        return
    }
    if (tail ~ /^\((\\\n)*\(/) refuse("unsupported arithmetic command")
    if (match(tail, /^\|\||^&&|^;;|^>&2|^[\n;&|()<>]/)) {
        token = substr(tail, 1, RLENGTH)
        if (token == ">&2" && substr(tail, 4, 1) !~ /^[ \t\n;|&)]?$/) refuse("unsupported redirection")
        pos += RLENGTH
        return
    }
    start = pos
    while (pos <= length(source)) {
        ch = substr(source, pos, 1)
        if (ch ~ /[ \t\n;&|()<>]/) break
        if (ch == "\"" || ch == "'") quoted(ch)
        else if (ch == "\\") escaped()
        else if (ch == "$") expansion()
        else if (ch == "`") refuse("backtick substitution")
        else if (ch == "~") refuse("tilde expansion")
        else {
            if (ch == "{" || ch == "}") braces = 1
            pos++
        }
    }
    if (braces && pos - start > 1) refuse("brace expansion")
    value = substr(source, start, pos - start)
    token = "word"
}

function is_word(word) {
    return token == "word" && value == word
}

function need_word() {
    if (token != "word") refuse("expected a shell word")
    advance()
}

function literal_path(word) {
    return word ~ /^[a-zA-Z0-9_][a-zA-Z0-9_.\/-]*$/
}

# A script must not reach outside the workspace, where the runner keeps its
# environment and path files (../../_temp/_runner_file_commands) and HOME.
# Test the word with its quotes and backslashes removed, so .\./, .'.'/ and
# \/home are read as bash reads them (#3044). Best effort: a value made at run
# time, such as "$(printf '\057home')", still passes; the pin is the control.
function path_word(word,    bare) {
    if (word == "../checksums.txt") return
    bare = word
    gsub(/["'\\]/, "", bare)
    if (index(bare, "..")) refuse("parent directory in a shell word")
    if (bare ~ /^\/|=\//) refuse("absolute path in a shell word")
}

function jq_args(args, count,    i, option) {
    for (i = 1; i <= count; i++) {
        option = args[i]
        if (option ~ /^-[cResn]+$/) continue
        if ((option == "--arg" || option == "--argjson" || option == "--slurpfile") &&
                args[i + 1] ~ /^[a-z_][a-z_0-9]*$/) {
            if (option == "--slurpfile" ? literal_path(args[i + 2]) : args[i + 2] ~ /^"[^"]*"$/) {
                i += 2
                continue
            }
        }
        break
    }
    if (args[i] !~ /^'[^'-][^']*'$/ ||
            args[i] ~ /(^|[^a-zA-Z_0-9])(include|import)([^a-zA-Z_0-9]|$)/ ||
            !(i == count || (i + 1 == count && literal_path(args[i + 1]))))
        refuse("jq requires an inline filter and allowlisted options")
}

function find_args(args, count) {
    if (args[1] != "dist" && args[1] != "\"$artifact\"") refuse("unsupported find path")
    if (count == 1) return
    if (args[2] == "-mindepth" && args[3] == "1" &&
            ((count == 5 && args[4] == "-printf" && args[5] ~ /^'[^']*'$/) ||
             (count == 6 && args[4] == "!" && args[5] == "-type" && args[6] == "f"))) return
    refuse("unsupported find arguments")
}

function simple_command(    name, count, args, assigned, array, output) {
    while ((token == "word" && value ~ /^[a-z_][a-z_0-9]*=/) || is_word("files+=")) {
        array = value == "files=" || value == "files+="
        assigned = 1
        path_word(value)
        advance()
        if (array && token == "(") {
            advance()
            if (is_word("\"$name\"")) advance()
            if (token != ")" || substr(source, pos, 1) !~ /^[ \t\n;]?$/) refuse("unsupported array assignment")
            advance()
        }
    }
    if (assigned && token != "word") return
    if (is_word("LC_ALL=C")) advance()
    if (token != "word") refuse("expected a literal command")
    name = value
    advance()
    if (name == "collect_desktop" && token == "(") {
        advance()
        if (token != ")") refuse("unsupported function declaration")
        advance()
        if (!is_word("{")) refuse("unsupported function declaration")
        return
    }
    if (name !~ /^(gh|jq|sha256sum|find|mkdir|mv|cat|printf|echo|test|\[|stat|sort|cmp|cd|set|local|exit|continue|collect_desktop)$/)
        refuse("command outside the allowlist: " name)
    while (token ~ /^(word|<|>|>&2)$/) {
        if (token == "word") {
            args[++count] = value
            path_word(value)
        }
        if (token == "<" || token == ">") {
            output = token == ">"
            advance()
            if (token != "word") refuse("unsupported redirection")
            if (output && value !~ /^(\/dev\/null|\.\.\/checksums\.txt|dist\/[a-z-]+\.json)$/) refuse("unsupported output redirection")
            if (!output) path_word(value)
        }
        advance()
    }
    if (name == "sort" && count) refuse("sort takes no arguments here")
    if (name == "test" || name == "[") {
        if (name == "[" && args[count] == "]") count--
        if (!((count == 2 && args[1] ~ /^-[nf]$/) || (count == 3 && args[2] ~ /^!?=$/)))
            refuse("test requires a literal operator")
    }
    if (name == "cd" && !(count == 1 && literal_path(args[1]))) refuse("cd requires one literal path")
    if (name == "jq") jq_args(args, count)
    if (name == "find") find_args(args, count)
    if (name == "gh" && (args[1] " " args[2]) !~ /^(run download|attestation verify|release create)$/)
        refuse("unsupported gh subcommand")
    if (name == "printf" && args[1] !~ /^'([^'-][^']*)?'$/) refuse("printf requires a literal format")
    if (name == "set" && !(count == 2 && args[1] == "-euo" && args[2] == "pipefail"))
        refuse("unsupported set arguments")
    if (name == "local")
        for (count in args)
            if (args[count] !~ /^[a-z_][a-z_0-9]*(=|$)/) refuse("unsupported local declaration")
}

function case_command() {
    advance()
    need_word()
    if (!is_word("in")) refuse("unsupported case statement")
    advance()
    while (token == "\n") advance()
    while (!is_word("esac")) {
        need_word()
        while (token == "|") {
            advance()
            need_word()
        }
        if (token != ")") refuse("unsupported case pattern")
        commands(";;")
        advance()
        while (token == "\n") advance()
    }
    advance()
}

# Bash has already checked the syntax. Walk the supported compound forms
# and check each simple command, including those in nested substitutions.
function commands(end,    previous) {
    advance()
    while (token != end) {
        if (token == "(") {
            if (pos > 2 && substr(source, pos - 2, 1) == "=") refuse("unsupported array assignment")
            commands(")")
            advance()
        } else if (is_word("case")) {
            case_command()
        } else if (is_word("for")) {
            advance()
            if (token != "word" || value !~ /^[a-z_][a-z_0-9]*$/) refuse("unsupported loop variable")
            advance()
            if (!is_word("in")) refuse("unsupported for loop")
            advance()
            while (token == "word") {
                path_word(value)
                advance()
            }
            if (token != ";" && token != "\n") refuse("unsupported for list")
        } else if (is_word("[[")) {
            advance()
            previous = ""
            while (!is_word("]]")) {
                if (token !~ /^(word|\|\||&&)$/) refuse("unsupported conditional")
                if (value ~ /^-(v|R)$/) refuse("unsupported conditional operator")
                if (value ~ /^-(eq|ne|lt|le|gt|ge)$/) {
                    if (previous !~ /^\$\(stat -c '%s' -- [a-zA-Z0-9_][a-zA-Z0-9_.\/-]*\)$/) refuse("arithmetic comparison of a value that is not a file size")
                    advance()
                    if (token != "word" || value !~ /^[0-9]+$/) refuse("arithmetic comparison with a non-literal")
                }
                previous = value
                advance()
            }
            advance()
        } else if (token == "word" && value !~ /^(if|then|elif|else|fi|do|done|!|\{|\})$/) {
            simple_command()
        } else if (token ~ /^(word|\n|;|\|\||&&|\|)$/) {
            advance()
        } else {
            refuse("unsupported shell syntax: " token)
        }
    }
}

{ source = source $0 "\n" }
END { pos = 1; commands("eof") }
AWK
}

check() {
    local file=$1 json pin pinned=0 errors job runs encoded run
    if [[ $yq_version == *mikefarah/yq* ]]; then
        json=$(yq -o=json 'explode(.)' <"$file") || return
    else
        json=$(yq '.' <"$file") || return
    fi
    pin=$("${JQ:-jq}" -cS '{env, defaults, permissions: [.permissions, (.jobs | map_values(.permissions))],
        attest: .jobs.attest, publish: .jobs.publish}' <<<"$json" | sha256sum) || return
    pin=${pin%% *}
    if [[ $pin != "$release_evidence_pin" ]]; then
        # Report the mismatch, then run the other checks so they can say why.
        printf 'the release evidence pin does not match: expected %s, have %s\n' "$release_evidence_pin" "$pin" >&2
        printf 'release.yml env, defaults, permissions, attest or publish changed: get a security review, then update release_evidence_pin in %s in the same PR\n' "$0" >&2
        pinned=1
    fi
    # Shell and GitHub expressions are intentional jq string literals.
    # shellcheck disable=SC2016
    errors=$("${JQ:-jq}" -r '
        def require($condition; $message): if $condition then empty else $message end;
        def safe_runner:
            .["runs-on"] == "ubuntu-latest" and
            ([keys[]] | all(. != "environment" and . != "container" and . != "services" and
                . != "uses" and . != "continue-on-error" and . != "defaults"));
        def first_attempt:
            .steps[0].run | split("\n") | map(select(test("^\\[\\[ \\$GITHUB_RUN_ATTEMPT = 1 \\]\\] \\|\\| \\{ .*exit 1; \\}$")))
            | length == 1;
        .jobs as $jobs
        | $jobs["evidence-gates"] as $gate
        | $jobs["android-sign"] as $sign
        | $jobs.attest as $attest
        | $jobs.publish as $publish
        | require(($gate | safe_runner and .permissions == {actions:"read",contents:"read","pull-requests":"read"}
                  and .if == "github.event_name == \u0027push\u0027" and .["timeout-minutes"] == 35);
                  "evidence-gates requires a bounded hosted runner with contents, actions and pull-requests read only") ,
          require($gate.needs == ["release","desktop-deb","desktop-windows","android"] and
                  $sign.needs == ["android","android-release-guard","evidence-gates"] and
                  $sign.if == "github.event_name == \u0027push\u0027 && startsWith(github.ref, \u0027refs/tags/v\u0027) && github.run_attempt == 1" and
                  $attest.needs == ["release","desktop-deb","desktop-windows","android-sign","evidence-gates"] and
                  $publish.needs == "attest" and $sign.environment == "release" and
                  ([$jobs | to_entries[] | select(.value | has("environment")) | .key] == ["android-sign"]);
                  "only android-sign can request approval, after evidence-gates") ,
          require(([$gate, $attest, $publish] | all(.[]; first_attempt)) and
                  ($gate.steps[0].run | startswith("[[ $GITHUB_RUN_ATTEMPT = 1 ]]")) and
                  ([$attest, $publish] | all(.[]; .steps[0].run | startswith("set -euo pipefail\n[[ $GITHUB_RUN_ATTEMPT = 1 ]]")));
                  "the gate, attestation and publication must refuse re-runs before work") ,
          require(($gate.steps | map(keys)) == [["name","run"],["uses","with"],["env","id","name","run"]] and
                  $gate.steps[1].uses == "actions/checkout@34e114876b0b11c390a56381ad16ebd13914f8d5" and
                  $gate.steps[1].with == {"persist-credentials":false} and
                  $gate.steps[2].env == {GH_TOKEN:"${{ github.token }}"} and
                  $gate.steps[2].id == "gates" and
                  $gate.steps[2].run == "set -euo pipefail\nTAG_COMMIT=$(git rev-parse HEAD) ./scripts/release-evidence-gates.sh\n" and
                  $gate.outputs == {evidence:"${{ steps.gates.outputs.evidence }}"};
                  "evidence-gates must check the tag commit and pass only job output") ,
          require(($attest | safe_runner and .if == "github.event_name == \u0027push\u0027"
                    and .permissions == {contents:"read",actions:"read","id-token":"write",attestations:"write"}) and
                  ($attest.steps | map(keys)) == [["env","name","run"],["name","uses","with"],["name","uses","with"]] and
                  $attest.steps[0].env == {GH_TOKEN:"${{ github.token }}", EVIDENCE_GATES:"${{ needs.evidence-gates.outputs.evidence }}"} and
                  ($attest.steps[0].run | contains("sha256sum < dist/checksums.txt") and contains("dist/release-evidence.json")) and
                  $attest.steps[1].uses == "actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8" and
                  $attest.steps[1].with == {"subject-path":"dist/*"} and
                  $attest.steps[2].uses == "actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02" and
                  $attest.steps[2].with.path == "dist";
                  "attest must sign the evidence without running repository code or gaining permissions") ,
          require(($attest.steps[0].run | index("> dist/update-manifest.json\n") as $manifest
                   | index("sha256sum -- * > ../checksums.txt") as $checksums
                   | $manifest != null and $checksums != null and $manifest < $checksums);
                  "attest must write update-manifest.json before checksumming dist") ,
          require(($attest.steps[0].run | contains("[inputs] as $lines") and contains("| from_entries)") and
                   contains("if length == ($lines | length) then .") and
                   contains("else error(\"checksums.txt contains an invalid or duplicate asset entry\") end") and
                   contains("\u0027 < dist/checksums.txt)"));
                  "attest must include every checksums.txt line in the asset map") ,
          require(($publish | safe_runner and .if == "github.event_name == \u0027push\u0027"
                   and .permissions == {contents:"write",actions:"read",attestations:"read"})
                  and ($publish.steps | map(keys)) == [["env","name","run"],["env","name","run"],["env","name","run"]];
                  "publish must run only inline steps with its release permissions") ,
          require(($publish.steps[0].run | contains("test -f dist/update-manifest.json")
                   and contains("checksums.txt|release-evidence.json) continue")
                   and contains("sha256sum -- \"${files[@]}\" | cmp -s - checksums.txt"));
                  "publish must require update-manifest.json in the exact checksums.txt listing") ,
          require(($publish.steps[0].run | contains(".tag == $tag and .candidate_sha256 == $digest") and contains("sha256sum < dist/checksums.txt"))
                  and ($publish.steps[1].run | contains("for f in dist/*") and
                   contains("--signer-workflow \"$GITHUB_REPOSITORY/.github/workflows/release.yml\"") and
                   contains("--source-ref \"refs/tags/$GITHUB_REF_NAME\""));
                  "publish must verify the evidence digest, tag and pinned attestation") ,
          require([$gate,$attest,$publish] | all(.[]; [.steps[] | .run | strings] | all(contains("${{") | not));
                  "pass GitHub expressions to shell steps through environment variables")
    ' <<<"$json") || return
    if [[ -n $errors ]]; then
        printf '%s\n' "$errors" >&2
        return 1
    fi
    for job in attest publish; do
        # shellcheck disable=SC2016
        runs=$("${JQ:-jq}" -c --arg job "$job" '.jobs[$job].steps[] | .run | strings' <<<"$json") || return
        while IFS= read -r encoded; do
            run=$("${JQ:-jq}" -er 'if contains("\u0000") then error("NUL in run script") else . end' <<<"$encoded") || return
            if ! no_repository_code "$run"; then
                printf '%s uses shell code outside the allowlist\n' "$job" >&2
                return 1
            fi
        done <<<"$runs"
    done
    return "$pinned"
}

# insert_after_mkdir JOB TEXT: print the workflow with TEXT added to JOB's
# first step, on the lines after its `mkdir -p dist`.
insert_after_mkdir() {
    local job=$1 text=$2 line in_job=0 done=0 added
    while IFS= read -r line; do
        printf '%s\n' "$line"
        [[ $line =~ ^\ \ [a-z-]+:$ ]] && { [[ $line == "  $job:" ]] && in_job=1 || in_job=0; }
        if ((in_job && !done)) && [[ $line == '          mkdir -p dist' ]]; then
            while IFS= read -r added; do
                printf '          %s\n' "$added"
            done <<<"$text"
            done=1
        fi
    done <"$workflow"
}

self_test() (
    local work mutation message job text line
    check "$workflow" || exit
    work=$(mktemp -d)
    trap 'rm -rf -- "$work"' EXIT
    while IFS='|' read -r mutation message; do
        sed -E "$mutation" "$workflow" >"$work/release.yml"
        if check "$work/release.yml" >"$work/result" 2>&1 || ! grep -Fq "$message" "$work/result"; then
            printf 'expected workflow fixture to fail: %s\n' "$mutation" >&2
            cat "$work/result" >&2
            exit 1
        fi
    done <<'FIXTURES'
/^  evidence-gates:/,/^  android-sign:/s/actions: read/actions: write/|contents, actions and pull-requests read only
s/, android-release-guard, evidence-gates/, android-release-guard/|only android-sign can request approval
s/ && github.run_attempt == 1//|only android-sign can request approval
s/GITHUB_RUN_ATTEMPT = 1/GITHUB_RUN_ATTEMPT = 2/g|must refuse re-runs before work
s@steps.gates.outputs.evidence@steps.gates.outputs.other@|pass only job output
s@dist/release-evidence.json@dist/wrong.json@g|attest must sign the evidence
s@> dist/update-manifest.json@> dist/other-manifest.json@|attest must write update-manifest.json before checksumming dist
/^  attest:/,/^  publish:/s@mkdir -p dist@mkdir -p dist # sha256sum -- * > ../checksums.txt@|attest must write update-manifest.json before checksumming dist
s@test -f dist/update-manifest.json@test -f dist/other-manifest.json@|publish must require update-manifest.json
s@checksums[.]txt.release-evidence[.]json\) continue@checksums.txt\x7crelease-evidence.json\x7cupdate-manifest.json) continue@|publish must require update-manifest.json
/^  attest:/,/^  publish:/s@mkdir -p dist@mkdir -p dist; bash ./scripts/attest.sh@|attest uses shell code outside the allowlist
/^  attest:/,/^  publish:/s@mkdir -p dist@mkdir -p dist; . dist/x@|attest uses shell code outside the allowlist
/^  attest:/,/^  publish:/s@mkdir -p dist@mkdir -p dist; jq -f dist/x@|attest uses shell code outside the allowlist
/^  attest:/,/^  publish:/s@mkdir -p dist@mkdir -p dist; jq --from-file=dist/x@|attest uses shell code outside the allowlist
/^  attest:/,/^  publish:/s@mkdir -p dist@mkdir -p dist; find dist -exec dist/x {} +@|attest uses shell code outside the allowlist
/^  publish:/,$s@mkdir -p dist@mkdir -p dist; perl dist/x@|publish uses shell code outside the allowlist
/^  publish:/,$s@mkdir -p dist@mkdir -p dist; dist/x@|publish uses shell code outside the allowlist
s@name=[$][{]f#dist/}@&; "$f"@|publish uses shell code outside the allowlist
/^  publish:/,$s@mkdir -p dist@mkdir -p dist; echo "$(dist/x)"@|publish uses shell code outside the allowlist
/^  publish:/,$s@mkdir -p dist@bash ./scripts/publish.sh@|publish uses shell code outside the allowlist
/^  attest:/,/^  publish:/s/^    if: .*/    if: always()/|attest must sign the evidence
s/^jobs:$/env:\n  BASH_ENV: dist\/update-manifest.json\njobs:/|release evidence pin does not match
/^  publish:/,$s/^    timeout-minutes: 10$/&\n    env:\n      BASH_ENV: dist\/update-manifest.json/|release evidence pin does not match
/^  publish:/,$s/^          GH_TOKEN: .*/&\n          BASH_ENV: dist\/update-manifest.json/|release evidence pin does not match
s/^jobs:$/defaults:\n  run:\n    shell: env BASH_ENV=dist\/update-manifest.json bash -e {0}\njobs:/|release evidence pin does not match
/^  android:/,/^  evidence-gates:/s/^    permissions:$/&\n      id-token: write\n      attestations: write/|release evidence pin does not match
s/^  pull-requests: read$/&\n  id-token: write\n  attestations: write/|release evidence pin does not match
/^  publish:/,$s/^    if: .*/    if: always()/|publish must run only inline steps
/^  publish:/,$s/attestations: read/attestations: write/|publish must run only inline steps
/^  publish:/,$s/^      - name: Create release/&\n        continue-on-error: true/|publish must run only inline steps
s/if length == .+ then \./if true then ./|attest must include every checksums.txt line
s/.tag == \$tag and .candidate_sha256 == \$digest/true/|publish must verify the evidence
s@--source-ref "refs/tags/\$GITHUB_REF_NAME"@--source-ref "refs/heads/main"@|publish must verify the evidence
FIXTURES
    # Scripts that bash runs differently from the lexer's reading (#3039). Each
    # is added to attest's or publish's first step and must be refused.
    while IFS= read -r job; do
        text=
        while IFS= read -r line && [[ $line != ---- ]]; do
            text+=$line$'\n'
        done
        insert_after_mkdir "$job" "${text%$'\n'}" >"$work/release.yml"
        if check "$work/release.yml" >"$work/result" 2>&1 ||
                ! grep -Fq "$job uses shell code outside the allowlist" "$work/result"; then
            printf 'expected the lexer to refuse in %s:\n%s\n' "$job" "$text" >&2
            cat "$work/result" >&2
            exit 1
        fi
    done <<'BYPASSES'
attest
echo hi >&2# ; bash dist/x
----
attest
sort -S 1 --compress-program=bash < dist/big > sorted || echo 'sort failed'
----
attest
sort -S 1 --compress-program=sh < desktop-deb/compat.json
----
attest
x='BASH_VERSINFO[$(bash dist/x)]'
echo $[x]
----
attest
x='BASH_VERSINFO[$(bash dist/x)]'
echo "v=$[x]"
----
attest
echo $[ 1 # ] || bash dist/x
----
attest
[[ $(cat dist/n) -le 65536 ]] || { echo 'too big'; exit 1; }
----
attest
[[ $(cat dist/update-manifest.size) -le 65536 ]] || { echo 'too big'; exit 1; }
----
attest
x='BASH_VERSINFO[$(bash dist/x)]'
[[ $x -eq 0 ]] || echo nonzero
----
attest
test -v 'a[$(bash dist/x)]' || echo unset
----
attest
test -v "$(cat desktop-deb/compat.json)" || echo unset
----
attest
[[ -v 'a[$(bash dist/x)]' ]] || echo unset
----
publish
echo "BASH_ENV=dist/x" > "$GITHUB_ENV"
----
publish
mv -- dist/x "$GITHUB_ENV"
----
publish
mkdir -p "$HOME/bin"
echo "$HOME/bin" > "$GITHUB_PATH"
----
publish
cat dist/x > "$HOME/.jq"
----
publish
echo "BASH_ENV=dist/x" > /home/runner/work/_temp/_runner_file_commands/set_env_*
----
publish
mv -- dist/x ../../_temp/_runner_file_commands/set_env_*
----
publish
mv -- dist/x ~/work/_temp/_runner_file_commands/set_env_*
----
publish
mv -- dist/x .\./.\./_temp/_runner_file_commands/set_env_*
----
publish
mv -- dist/x .'.'/.'.'/_temp/_runner_file_commands/set_env_*
----
publish
mv -- dist/x ".""."/"."./_temp/_runner_file_commands/set_env_*
----
publish
mv -- dist/x \/home/runner/work/_temp/_runner_file_commands/set_env_*
----
publish
p=\/home/runner/work/_temp/_runner_file_commands
mv -- dist/x "$p"/set_env_*
----
publish
cat < \/etc/hostname
----
attest
gh run download "$GITHUB_RUN_ID" --repo "$GITHUB_REPOSITORY" --name go-dist --dir={/,/}home/runner/.local/bin
----
attest
mkdir -p .{,.}/.{,.}/outside
----
publish
cd
----
attest
files=()# bash dist/x
----
attest
name=a
files=()
files+=("$name")# ; bash dist/x
----
attest
collect_desktop() {
  local have=()# ; bash dist/x
}
----
attest
have=(echo)# ; bash dist/x
----
attest
echo hi >&2\
# ; bash dist/x
----
publish
files=()echo bash ./scripts/publish.sh
----
attest
have=()echo bash dist/x
----
attest
name=a
files=()
files+=("$name")echo bash dist/x
----
BYPASSES
    printf 'release evidence workflow fixtures passed\n'
)

case "${1:-}" in
    --self-test) self_test ;;
    *) check "${1:-$workflow}"; printf 'release evidence workflow contract passed\n' ;;
esac
