#!/usr/bin/env bash
# The verdict of the required `check` job (release-engineering P1.3, #2369):
# reads the job's `needs` context as JSON and says which needed job should
# have succeeded and did not. Tested by scripts/ci-gate-verdict-test.sh.
#
# Input (environment):
#   NEEDS          toJSON(needs) of the check job, outputs included
#   EVENT          github.event_name (pull_request, push, workflow_dispatch,
#                  schedule)
#   APPROVAL_PATH  "true" when the pull request carries the approval-path
#                  label (default false)
# Output: one "job: result (why)" line per offender on stdout; exit 1 if any,
# 0 if none. `changes` is not judged itself: when it fails, its outputs are
# unset, the code jobs run in full (and are judged here) and the spikes skip,
# which is rejected (class b).
#
# Only `success` passes unless a skip is allowed for the job's class. A
# cancelled, failed or timed-out job never passes. A job missing from the
# table below fails the verdict (a new job must be classified here, so it
# cannot silently escape the gate), and so does a table job missing from
# `needs` (it was dropped from check's needs list).
#
# A run is one of three kinds, by changes' outputs:
#   full       code is not "false".
#   docs-only  code is "false" on a pull request.
#   reused     code is "false" on a push and reused-run names the pull
#              request's run that passed on the same files
#              (scripts/ci-same-tree.sh, #3571). reused-jobs lists the jobs
#              that passed there: only those may be skipped here.
# A push with code "false" and no reused-run, or a changes job that failed, is
# not the third kind: a skipped job is then a mistake.
#
# Classes:
#   a  runs on every full run: skipped only when docs-only, or when reused and
#      the job is in reused-jobs.
#   b  runs only when a path filter output says its area changed
#      (changes.outputs.<area>): skipped only when changes succeeded and that
#      output is not "true" (a failed changes leaves it unset: fail).
#      ci-image-build uses this filter on pull requests only, and requires an
#      explicit "false" to allow skipping on a pull request.
#   c  push (or manual run) only: skipped on a pull request, must succeed on
#      a push.
#   d  push, or a pull request labelled approval-path: skipped on a pull
#      request without the label, must succeed on a push or with the label.
#   e  desktop-deb: runs on a manual run and on a push when desktop inputs
#      changed or are unknown; skipped on a pull request, and on a push when
#      desktop-deb-touched.outputs.build is "false".
#
#   job                  class  reason
#   go, go-test-server, go-test, gameipc-windows, rust, voice-windows, web, desktop,
#   desktop-windows, desktop-smoke, web-e2e, desktop-voice-check,
#   linux-voice-e2e, web-embedded, rust-advisories, web-advisories, nets-check,
#   conch-bot-check, p2-hardening-check, p3-local-check, voice-check,
#   isolation-check, community-check, webauthn-check
#                        a      if: code != 'false'
#   ios-spike            b      if: changes.outputs.ios == 'true'
#   android-spike        b      if: changes.outputs.android == 'true'
#   ci-image-build       b      if: pull_request and image inputs changed or unknown
#   desktop-deb-touched  c      if: event == 'push'
#   dogfood-check        d      if: push || approval-path label
#   desktop-deb          e      see above
# voice-macos and desktop-macos are deliberately not needed (docs/design/
# macos-desktop.md section 13).
set -euo pipefail

: "${NEEDS:?NEEDS is required}"
: "${EVENT:?EVENT is required}"
APPROVAL_PATH=${APPROVAL_PATH:-false}

# shellcheck disable=SC2016 # jq variables
bad=$("${JQ:-jq}" -r --arg event "$EVENT" --arg label "$APPROVAL_PATH" '
  def table: {
    "go":"a","go-test-server":"a","go-test":"a","gameipc-windows":"a","rust":"a","voice-windows":"a",
    "web":"a","desktop":"a","desktop-windows":"a","desktop-smoke":"a",
    "web-e2e":"a","desktop-voice-check":"a","linux-voice-e2e":"a","web-embedded":"a",
    "rust-advisories":"a","web-advisories":"a","nets-check":"a",
    "conch-bot-check":"a","p2-hardening-check":"a","p3-local-check":"a",
    "voice-check":"a","isolation-check":"a","community-check":"a","webauthn-check":"a",
    "ios-spike":"b","android-spike":"b","ci-image-build":"b",
    "desktop-deb-touched":"c","dogfood-check":"d","desktop-deb":"e"
  };
  . as $needs
  | (($needs.changes.outputs.code // "") == "false") as $light
  | ($light and $event == "pull_request") as $docs
  | (($needs.changes.outputs["reused-run"] // "") | tostring) as $run
  | ($light and $event == "push" and $needs.changes.result == "success" and ($run | test("^[1-9][0-9]*$"))) as $reused
  | (($needs.changes.outputs["reused-jobs"] // "") | split(" ")) as $passed
  | ($needs | del(.changes) | to_entries[]
     | .key as $job | .value.result as $r | (table[$job]) as $class
     | if $class == null then "\($job): \($r) (not in the gate table: classify it in scripts/ci-gate-verdict.sh)"
       elif $r == "success" then empty
       elif $r != "skipped" then "\($job): \($r)"
       elif $class == "a" then
         (if $docs then empty
          elif $reused then (if ($passed | index($job)) != null then empty else "\($job): skipped (it did not pass in the reused run \($run))" end)
          else "\($job): skipped (runs on every code change)" end)
       elif $class == "b" then
         (($job | sub("-spike$"; "")) as $area
          | if $job == "ci-image-build" and $event != "pull_request" then empty
            elif ($needs.changes.result // "") != "success" then "\($job): skipped (changes did not succeed, so its area is unknown)"
            elif $job == "ci-image-build" and ($needs.changes.outputs[$area] // "") != "false" then
              "\($job): skipped (image inputs changed or are unknown)"
            elif ($needs.changes.outputs[$area] // "") == "true" then "\($job): skipped (its area changed)" else empty end)
       elif $class == "c" then (if $event == "push" then "\($job): skipped (must run on a push)" else empty end)
       elif $class == "d" then (if $event == "push" or $label == "true" then "\($job): skipped (must run on a push or an approval-path PR)" else empty end)
       else
         (if $event == "workflow_dispatch" then "\($job): skipped (a manual run always builds)"
          elif $event == "push" and (($needs["desktop-deb-touched"].outputs.build // "") != "false") then "\($job): skipped (its inputs changed or are unknown)"
          else empty end)
       end),
    (table | keys[] | select(. as $k | $needs | has($k) | not) | "\(.): missing from needs")
' <<<"$NEEDS")

if [ -n "$bad" ]; then
    echo "not every check passed:"
    echo "$bad"
    exit 1
fi
# shellcheck disable=SC2016 # jq variables
kind=$("${JQ:-jq}" -r '.changes.outputs as $o
    | if ($o.code // "") != "false" then "full run"
      elif ($o["reused-run"] // "") != "" then "reused run \($o["reused-run"])"
      else "docs only" end' <<<"$NEEDS")
echo "every check passed ($kind, event: $EVENT)"
