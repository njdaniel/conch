#!/usr/bin/env bash
# Test for scripts/ci-gate-verdict.sh (#2369): feeds sample `needs` JSON.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
script=./scripts/ci-gate-verdict.sh
fails=0
fail() { echo "ci-gate-verdict-test: FAIL: $*"; fails=1; }

a_jobs="go go-test-server go-test rust voice-windows web desktop desktop-windows desktop-smoke web-e2e desktop-voice-check web-embedded rust-advisories web-advisories nets-check conch-bot-check p2-hardening-check p3-local-check voice-check isolation-check community-check"

all_a=$(for j in $a_jobs; do printf '%s=skipped ' "$j"; done)

# needs_json CODE IOS ANDROID BUILD [job=result ...]: every gated job
# "success" (desktop-deb and desktop-deb-touched, dogfood-check, and the spikes
# too) except the overrides.
needs_json() {
    local code=$1 ios=$2 android=$3 build=$4; shift 4
    local j json
    json=$(jq -n --arg c "$code" --arg i "$ios" --arg a "$android" --arg b "$build" \
        '{changes:{result:"success",outputs:{code:$c,ios:$i,android:$a}},
          "desktop-deb-touched":{result:"success",outputs:{build:$b}}}')
    for j in $a_jobs ios-spike android-spike desktop-deb dogfood-check; do
        json=$(jq --arg j "$j" '.[$j]={result:"success",outputs:{}}' <<<"$json")
    done
    for j in "$@"; do
        json=$(jq --arg j "${j%%=*}" --arg r "${j#*=}" '.[$j].result=$r' <<<"$json")
    done
    printf '%s' "$json"
}

# run WANT EVENT LABEL NEEDS NAME: WANT is pass or fail.
run() {
    local want=$1 event=$2 label=$3 needs=$4 name=$5 out rc=0
    out=$(NEEDS=$needs EVENT=$event APPROVAL_PATH=$label "$script" 2>&1) || rc=$?
    case $want:$rc in
        pass:0|fail:1) ;;
        *) fail "$name: want $want, rc=$rc: $out" ;;
    esac
}

run pass pull_request false "$(needs_json true false false false ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped)" "all green PR"
run pass push false "$(needs_json true false false true)" "all green push"
run fail pull_request false "$(needs_json true false false false ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped p2-hardening-check=skipped)" "class a skip on code change"
run fail pull_request false "$(needs_json true false false false ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped voice-check=failure)" "failure"
run fail pull_request false "$(needs_json true false false false ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped web=cancelled)" "cancelled"
run fail pull_request false "$(needs_json true true false false ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped)" "class b skip, area changed"
run pass pull_request false "$(needs_json true true false false android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped)" "class b ran, area changed"
run pass pull_request false "$(needs_json true false true false ios-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped)" "class b skip, area unchanged"
run fail push false "$(needs_json true false false true ios-spike=skipped android-spike=skipped dogfood-check=skipped)" "class c/d skip on push"
run fail push false "$(needs_json true false false true ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped)" "class c skip on push"
run fail push false "$(needs_json true false false true ios-spike=skipped android-spike=skipped desktop-deb=skipped)" "desktop-deb skipped though build=true"
run pass push false "$(needs_json true false false false ios-spike=skipped android-spike=skipped desktop-deb=skipped)" "desktop-deb skipped, build=false"
run fail pull_request true "$(needs_json true false false false ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped)" "approval-path PR without dogfood-check"
run pass pull_request true "$(needs_json true false false false ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped)" "approval-path PR with dogfood-check"
run fail workflow_dispatch false "$(needs_json true false true false ios-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped)" "manual run skipped desktop-deb"
# shellcheck disable=SC2086 # all_a is a word list
run pass pull_request false "$(needs_json false false false false $all_a ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped)" "docs only"
# shellcheck disable=SC2086
run fail pull_request false "$(needs_json false false false false $all_a ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped go=failure)" "docs only with a failure"
run fail pull_request false "$(needs_json true false false false ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped | jq '.["new-job"]={result:"success",outputs:{}}')" "unknown job"
run fail pull_request false "$(needs_json true false false false ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped | jq 'del(.["voice-check"])')" "gated job missing from needs"

# check's needs list names every job in the table, and no macOS job.
workflow=.github/workflows/ci.yml
needs=$(sed -n '/^  check:$/,/^    if:/p' "$workflow")
for j in $a_jobs ios-spike android-spike desktop-deb-touched desktop-deb dogfood-check; do
    grep -Eq "[[ ,]${j}[],]" <<<"$needs" || fail "check does not need $j"
done

[ "$fails" = 0 ] || exit 1
echo "ci-gate-verdict-test: OK"
