#!/usr/bin/env bash
# Check the release evidence trust boundaries and the desktop manifest's place
# in the checksummed and attested release.
set -euo pipefail

cd "$(dirname "$0")/.."
workflow=.github/workflows/release.yml
yq_version=$(yq --version)

# Lint the shell subset used by attest and publish. Check literal command names
# (including inside $() and compound commands) and options that load programs.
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
        pos += RLENGTH
    } else if (substr(tail, 1, 2) == "$\"" || substr(tail, 1, 2) == "$'") {
        refuse("unsupported shell quoting")
    } else {
        pos++
    }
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
function advance(    start, ch, tail) {
    while (pos <= length(source)) {
        tail = substr(source, pos)
        if (match(tail, /^[ \t]+|^\\\n|^#[^\n]*/)) pos += RLENGTH
        else break
    }
    value = ""
    if (pos > length(source)) {
        token = "eof"
        return
    }
    if (tail ~ /^\((\\\n)*\(/) refuse("unsupported arithmetic command")
    if (match(tail, /^\|\||^&&|^;;|^>&2|^[\n;&|()<>]/)) {
        token = substr(tail, 1, RLENGTH)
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
        else pos++
    }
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

function simple_command(    name, count, args, assigned, array) {
    while ((token == "word" && value ~ /^[a-z_][a-z_0-9]*=/) || is_word("files+=")) {
        array = value == "files=" || value == "files+="
        assigned = 1
        advance()
        if (array && token == "(") {
            advance()
            if (is_word("\"$name\"")) advance()
            if (token != ")") refuse("unsupported array assignment")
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
        if (token == "word") args[++count] = value
        if (token == "<" || token == ">") {
            advance()
            if (token != "word") refuse("unsupported redirection")
        }
        advance()
    }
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
function commands(end) {
    advance()
    while (token != end) {
        if (token == "(") {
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
            while (token == "word") advance()
            if (token != ";" && token != "\n") refuse("unsupported for list")
        } else if (is_word("[[")) {
            advance()
            while (!is_word("]]")) {
                if (token !~ /^(word|\|\||&&)$/) refuse("unsupported conditional")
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
    local file=$1 json errors job runs encoded run
    if [[ $yq_version == *mikefarah/yq* ]]; then
        json=$(yq -o=json 'explode(.)' <"$file") || return
    else
        json=$(yq '.' <"$file") || return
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
        | require(($gate | safe_runner and .permissions == {actions:"read",contents:"read"}
                  and .if == "github.event_name == \u0027push\u0027" and .["timeout-minutes"] == 35);
                  "evidence-gates requires a bounded hosted runner with contents and actions read only") ,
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
}

self_test() (
    local work mutation message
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
/^  evidence-gates:/,/^  android-sign:/s/actions: read/actions: write/|contents and actions read only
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
/^  publish:/,$s/^    if: .*/    if: always()/|publish must run only inline steps
/^  publish:/,$s/attestations: read/attestations: write/|publish must run only inline steps
/^  publish:/,$s/^      - name: Create release/&\n        continue-on-error: true/|publish must run only inline steps
s/if length == .+ then \./if true then ./|attest must include every checksums.txt line
s/.tag == \$tag and .candidate_sha256 == \$digest/true/|publish must verify the evidence
s@--source-ref "refs/tags/\$GITHUB_REF_NAME"@--source-ref "refs/heads/main"@|publish must verify the evidence
FIXTURES
    printf 'release evidence workflow fixtures passed\n'
)

case "${1:-}" in
    --self-test) self_test ;;
    *) check "${1:-$workflow}"; printf 'release evidence workflow contract passed\n' ;;
esac
