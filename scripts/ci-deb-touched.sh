#!/usr/bin/env bash
# Decide whether a push to main must build the desktop .deb (issues #1598 and
# #2392). Takes the push's head SHA as AFTER. The newest successful CI push run
# on main whose head is an ancestor of AFTER is the comparison base: unlike the
# previous push, a successful run cannot have been cancelled before its desktop
# check. Every API or parsing failure builds, as does a comparison of 300 files
# (the compare API's limit) or one that touches a desktop input.
set -euo pipefail

AFTER=${1:-}

finish() {
    local build=$1
    printf 'build the desktop .deb: %s\n' "$build"
    if [ -n "${GITHUB_OUTPUT:-}" ]; then
        printf 'build=%s\n' "$build" >>"$GITHUB_OUTPUT"
    fi
    exit 0
}

fail_open() {
    printf 'ci-deb-touched: %s; no safe comparison base, so building\n' "$1"
    finish true
}

[ -n "$AFTER" ] || fail_open "AFTER is missing"

runs_endpoint="repos/$GITHUB_REPOSITORY/actions/workflows/ci.yml/runs?branch=main&event=push&status=success&per_page=20"
runs_filter='.workflow_runs | if type == "array" then .[] | .head_sha | if type == "string" and length > 0 then . else error("invalid head_sha") end else error("invalid workflow_runs") end'
if ! runs=$(gh api "$runs_endpoint" --jq "$runs_filter"); then
    fail_open "could not list successful CI runs on main"
fi

base=
while IFS= read -r candidate; do
    [ -n "$candidate" ] || continue
    [ "$candidate" != "$AFTER" ] || continue
    status_filter='.status | if type == "string" and length > 0 then . else error("invalid compare status") end'
    if ! status=$(gh api "repos/$GITHUB_REPOSITORY/compare/$candidate...$AFTER" --jq "$status_filter"); then
        fail_open "could not compare candidate base $candidate with $AFTER"
    fi
    case $status in
        ahead | identical)
            base=$candidate
            break
            ;;
        *)
            printf 'ci-deb-touched: skipping %s: compare status %s does not show it is an ancestor of %s\n' \
                "$candidate" "$status" "$AFTER"
            ;;
    esac
done <<<"$runs"

[ -n "$base" ] || fail_open "no successful CI run on main has a head that is an ancestor of $AFTER"
printf 'ci-deb-touched: using base %s: newest successful CI push run on main that is an ancestor of %s\n' \
    "$base" "$AFTER"

# Count API file entries before emitting both names of a renamed file.
files_filter='
    def checked_name: if type == "string" and length > 0 then . else error("invalid filename") end;
    .files | if type == "array" then
        length, (.[] | (.filename, (select(has("previous_filename")) | .previous_filename)) | checked_name)
    else error("invalid files") end'
if ! comparison=$(gh api "repos/$GITHUB_REPOSITORY/compare/$base...$AFTER" --jq "$files_filter"); then
    fail_open "could not list files changed since base $base"
fi
{
    IFS= read -r n
    if [ "$n" -ge 300 ]; then
        printf 'ci-deb-touched: base %s comparison lists %s files, reaching the compare API limit\n' "$base" "$n"
        finish true
    fi
    if grep -Eq '^(desktop/|voice/|web/|scripts/desktop-|scripts/voice-pins\.sh|scripts/ci-voice-apt\.sh|scripts/ci-apt\.sh|Makefile$)'; then
        printf 'ci-deb-touched: base %s comparison includes a desktop .deb input\n' "$base"
        finish true
    fi
} <<<"$comparison"
printf 'ci-deb-touched: base %s comparison has %s files and no desktop .deb inputs\n' "$base" "$n"
finish false
