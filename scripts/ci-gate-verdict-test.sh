#!/usr/bin/env bash
# Test for scripts/ci-gate-verdict.sh (#2369): feeds sample `needs` JSON.
# Keep jq variables literal.
# shellcheck disable=SC2016
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
script=./scripts/ci-gate-verdict.sh
workflow=.github/workflows/ci.yml
fails=0
fail() { echo "ci-gate-verdict-test: FAIL: $*"; fails=1; }

a_jobs="go go-test-server go-test gameipc-windows rust voice-windows web desktop desktop-windows desktop-smoke web-e2e desktop-voice-check web-embedded rust-advisories web-advisories nets-check conch-bot-check p2-hardening-check p3-local-check voice-check isolation-check community-check webauthn-check"
# What a pull request without mobile changes, a label or a push looks like.
pr_skips="ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped"
all_a_skipped=$(for j in $a_jobs; do printf '%s=skipped ' "$j"; done)

# needs_json CODE IOS ANDROID BUILD [job=result ...]: every job "success"
# except the overrides. A skipped job has no outputs, as on GitHub, so a
# skipped desktop-deb-touched has no build output.
needs_json() {
    local code=$1 ios=$2 android=$3 build=$4; shift 4
    local j json
    json=$("${JQ:-jq}" -n --arg c "$code" --arg i "$ios" --arg a "$android" --arg b "$build" \
        '{changes:{result:"success",outputs:{code:$c,ios:$i,android:$a,"ci-image-build":"false"}},
          "ci-image-build":{result:"skipped",outputs:{}},
          "desktop-deb-touched":{result:"success",outputs:{build:$b}}}')
    for j in $a_jobs ios-spike android-spike desktop-deb dogfood-check; do
        json=$("${JQ:-jq}" --arg j "$j" '.[$j]={result:"success",outputs:{}}' <<<"$json")
    done
    for j in "$@"; do
        json=$("${JQ:-jq}" --arg j "${j%%=*}" --arg r "${j#*=}" \
            '.[$j].result=$r | if $r == "skipped" then .[$j].outputs={} else . end' <<<"$json")
    done
    printf '%s' "$json"
}

# run WANT EVENT LABEL NEEDS NAME: WANT is "pass" or "fail:job[,job]": the
# verdict must fail and name exactly those jobs as offenders.
run() {
    local want=$1 event=$2 label=$3 needs=$4 name=$5 out rc=0 offenders
    out=$(NEEDS=$needs EVENT=$event APPROVAL_PATH=$label "$script" 2>&1) || rc=$?
    if [ "$want" = pass ]; then
        [ "$rc" = 0 ] || fail "$name: want pass, rc=$rc: $out"
        return
    fi
    [ "$rc" = 1 ] || { fail "$name: want fail, rc=$rc: $out"; return; }
    offenders=$(sed -n 's/^\([a-z0-9-]*\): .*/\1/p' <<<"$out" | sort | paste -sd, -)
    [ "$offenders" = "$(tr ',' '\n' <<<"${want#fail:}" | sort | paste -sd, -)" ] ||
        fail "$name: offenders [$offenders], want [${want#fail:}]: $out"
}

# shellcheck disable=SC2086 # the lists are word lists
{
run pass pull_request false "$(needs_json true false false false $pr_skips)" "all green PR"
run pass push false "$(needs_json true false false true ios-spike=skipped android-spike=skipped)" "all green push"
run pass push false "$(needs_json true true true true)" "all green, spikes ran"
run fail:voice-check pull_request false "$(needs_json true false false false $pr_skips voice-check=failure)" "failure"
run fail:web pull_request false "$(needs_json true false false false $pr_skips web=cancelled)" "cancelled"
run fail:web pull_request false "$(needs_json true false false false $pr_skips web=timed_out)" "any other result"

# class a
run fail:p2-hardening-check pull_request false "$(needs_json true false false false $pr_skips p2-hardening-check=skipped)" "class a skip on code change"
run fail:go push false "$(needs_json true false false true ios-spike=skipped android-spike=skipped go=skipped)" "class a skip on push"
run pass pull_request false "$(needs_json false false false false $all_a_skipped $pr_skips)" "docs only"
run fail:go pull_request false "$(needs_json false false false false $all_a_skipped $pr_skips go=failure)" "docs only with a failure"
run fail:dogfood-check pull_request true "$(needs_json false false false false $all_a_skipped $pr_skips)" "docs only approval-path PR without dogfood"

# class b
run fail:ios-spike pull_request false "$(needs_json true true false false $pr_skips)" "ios skipped, ios changed"
run fail:android-spike pull_request false "$(needs_json true false true false $pr_skips)" "android skipped, android changed"
run pass pull_request false "$(needs_json true true false false android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped)" "ios ran, ios changed"
run pass pull_request false "$(needs_json true false true false ios-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped)" "android ran, android changed"
run fail:ios-spike,android-spike,ci-image-build pull_request false "$(needs_json true false false false $pr_skips changes=failure | "${JQ:-jq}" '.changes.outputs={}')" "changes failed, path-filtered jobs skipped"
run fail:ios-spike,android-spike,ci-image-build pull_request false "$(needs_json true false false false $pr_skips changes=cancelled | "${JQ:-jq}" '.changes.outputs={}')" "changes cancelled, path-filtered jobs skipped"
run fail:ci-image-build pull_request false "$(needs_json true false false false $pr_skips | "${JQ:-jq}" '.changes.outputs["ci-image-build"]="true"')" "image inputs changed, build skipped"
run fail:ci-image-build pull_request false "$(needs_json true false false false $pr_skips | "${JQ:-jq}" 'del(.changes.outputs["ci-image-build"])')" "image path result missing, build skipped"
run fail:ci-image-build pull_request false "$(needs_json true false false false $pr_skips ci-image-build=failure)" "image build failed"
run pass pull_request false "$(needs_json true false false false $pr_skips ci-image-build=success | "${JQ:-jq}" '.changes.outputs["ci-image-build"]="true"')" "image inputs changed, build passed"

# class c, d, e
run fail:desktop-deb-touched push false "$(needs_json true false false true ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped)" "class c skip on push"
run fail:dogfood-check push false "$(needs_json true false false true ios-spike=skipped android-spike=skipped dogfood-check=skipped)" "class d skip on push"
run fail:dogfood-check pull_request true "$(needs_json true false false false $pr_skips)" "approval-path PR without dogfood-check"
run pass pull_request true "$(needs_json true false false false ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped)" "approval-path PR with dogfood-check"
run fail:desktop-deb push false "$(needs_json true false false true ios-spike=skipped android-spike=skipped desktop-deb=skipped)" "desktop-deb skipped though build=true"
run pass push false "$(needs_json true false false false ios-spike=skipped android-spike=skipped desktop-deb=skipped)" "desktop-deb skipped, build=false"
run fail:desktop-deb,desktop-deb-touched push false "$(needs_json true false false true ios-spike=skipped android-spike=skipped desktop-deb=skipped desktop-deb-touched=skipped)" "desktop-deb skipped, touched skipped (no output)"
run pass workflow_dispatch false "$(needs_json true false true false ios-spike=skipped dogfood-check=skipped desktop-deb-touched=skipped)" "manual run: desktop-deb ran"
run fail:desktop-deb workflow_dispatch false "$(needs_json true false true false ios-spike=skipped dogfood-check=skipped desktop-deb-touched=skipped desktop-deb=skipped)" "manual run skipped desktop-deb"

# the daily run: every code job, without the jobs of a push
daily_skips="ios-spike=skipped android-spike=skipped desktop-deb-touched=skipped desktop-deb=skipped dogfood-check=skipped"
run pass schedule false "$(needs_json true false false false $daily_skips)" "daily run"
run fail:go-test schedule false "$(needs_json true false false false $daily_skips go-test=skipped)" "daily run, class a skip"

# A push that reuses its pull request's run (#3571). reused RUN JOBS NEEDS sets
# what the changes job says about it.
reused() { "${JQ:-jq}" --arg r "$1" --arg j "$2" '.changes.outputs["reused-run"]=$r | .changes.outputs["reused-jobs"]=$j' <<<"$3"; }
light=$(needs_json false false false false $all_a_skipped ios-spike=skipped android-spike=skipped desktop-deb=skipped)
run pass push false "$(reused 42 "$a_jobs" "$light")" "reused run"
run pass push false "$(reused 42 "$a_jobs voice-macos" "$light")" "reused run, with a job check doesn't need"
run fail:web-e2e push false "$(reused 42 "${a_jobs/web-e2e /}" "$light")" "reused run without a job that is skipped here"
run fail:go push false "$(reused 42 "${a_jobs/#go /}" "$light")" "reused run without go, with go-test and go-test-server"
run fail:web push false "$(reused 42 "$a_jobs" "$light" | "${JQ:-jq}" '.web.result="failure"')" "reused run, a job failed here"
run fail:web push false "$(reused 42 "$a_jobs" "$light" | "${JQ:-jq}" '.web.result="cancelled"')" "reused run, a job was cancelled here"
run fail:dogfood-check push false "$(reused 42 "$a_jobs dogfood-check" "$light" | "${JQ:-jq}" '.["dogfood-check"].result="skipped"')" "reused run without dogfood-check"
run fail:desktop-deb-touched,desktop-deb push false "$(reused 42 "$a_jobs desktop-deb desktop-deb-touched" "$light" | "${JQ:-jq}" '.["desktop-deb-touched"]={result:"skipped",outputs:{}}')" "reused run without the .deb jobs"
run fail:desktop-deb push false "$(reused 42 "$a_jobs desktop-deb" "$light" | "${JQ:-jq}" '.["desktop-deb-touched"].outputs.build="true"')" "reused run, the .deb should build"
run fail:ios-spike push false "$(reused 42 "$a_jobs ios-spike" "$light" | "${JQ:-jq}" '.changes.outputs.ios="true"')" "reused run, ios changed"
run fail:new-job push false "$(reused 42 "$a_jobs new-job" "$light" | "${JQ:-jq}" '.["new-job"]={result:"skipped",outputs:{}}')" "reused run, unknown job"
run fail:voice-check push false "$(reused 42 "$a_jobs" "$light" | "${JQ:-jq}" 'del(.["voice-check"])')" "reused run, gated job missing from needs"
every_a=$(tr ' ' ',' <<<"$a_jobs")
run "fail:$every_a" push false "$light" "a push with the code jobs skipped and no reused run"
run "fail:$every_a" push false "$(reused "" "$a_jobs" "$light")" "jobs, but no reused run"
run "fail:$every_a" push false "$(reused x "$a_jobs" "$light")" "a reused run that isn't a number"
run "fail:$every_a" push false "$(reused 42 "" "$light")" "a reused run without jobs"
run fail:go push false "$(reused 42 "$a_jobs" "$(needs_json true false false true ios-spike=skipped android-spike=skipped go=skipped)")" "a full run with a job skipped by mistake"
run "fail:$every_a" schedule false "$(reused 42 "$a_jobs" "$light")" "the daily run never reuses"
run "fail:$every_a,ios-spike,android-spike" push false "$(reused 42 "$a_jobs" "$light" | "${JQ:-jq}" '.changes.result="failure"')" "a changes job that failed"

# the table
run fail:new-job pull_request false "$(needs_json true false false false $pr_skips | "${JQ:-jq}" '.["new-job"]={result:"success",outputs:{}}')" "unknown job"
run fail:voice-check pull_request false "$(needs_json true false false false $pr_skips | "${JQ:-jq}" 'del(.["voice-check"])')" "gated job missing from needs"
}

list_jobs() {
    awk '/^jobs:/{in_jobs=1; next}
        in_jobs && /^  ([A-Za-z0-9_-]+|"[A-Za-z0-9_-]+"|\047[A-Za-z0-9_-]+\047):[[:space:]]*(#.*)?$/ {
            line=$0
            sub(/^  /, "", line)
            sub(/:[[:space:]]*(#.*)?$/, "", line)
            if (line ~ /^["\047]/) line=substr(line, 2, length(line)-2)
            print line
        }' "$1"
}

# Every job of ci.yml is in check's needs, except check itself and the two
# macOS jobs that report separately (docs/design/macos-desktop.md section 13).
# Keep GATE_EXCLUDED in sync with the constant in ops/merge-queue.sh.
# linux-voice-e2e reports without gating until it has run green ten
# consecutive times on main (#2639); a follow-up PR moves it into the gate.
GATE_EXCLUDED="voice-macos desktop-macos linux-voice-e2e"
excluded="check $GATE_EXCLUDED"
needs=$(sed -n '/^  check:$/,/^    if:/p' "$workflow" | sed '1d;$d' | sed 's/^ *needs: *//' | tr -d '[],' | tr -s ' \n' '\n')
jobs=$(list_jobs "$workflow")
[ -n "$jobs" ] || fail "found no jobs in $workflow"
for j in $jobs; do
    case " $excluded " in *" $j "*) continue ;; esac
    grep -qx "$j" <<<"$needs" || fail "job $j of ci.yml is not in check's needs (add it, or to the exclusions here with a reason)"
done
for j in $excluded; do
    if [ "$j" = check ]; then continue; fi
    grep -qx "$j" <<<"$needs" && fail "check needs $j, which reports separately"
done
# And every needed job is in the verdict table (an unknown one would fail).
for j in $needs; do
    [ "$j" = changes ] && continue
    grep -qx "$j" <<<"$jobs" || fail "check needs $j, which is not a job of ci.yml"
done

fixture=$(mktemp)
trap 'rm -f "$fixture"' EXIT
cat >"$fixture" <<'YAML'
jobs:
  new_job:
  NewJob:
  "quoted-job":
  'single-q':
  plain-job:  # comment
    nested-job:
YAML
fixture_jobs=$(list_jobs "$fixture")
fixture_want=$(printf '%s\n' new_job NewJob quoted-job single-q plain-job)
[ "$fixture_jobs" = "$fixture_want" ] || fail "job-key fixture listed [${fixture_jobs//$'\n'/,}], want [${fixture_want//$'\n'/,}] without nested-job"

[ "$fails" = 0 ] || exit 1
echo "ci-gate-verdict-test: OK"
