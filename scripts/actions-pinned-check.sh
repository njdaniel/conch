#!/usr/bin/env bash
# actions-pinned-check.sh — every `uses:` in a GitHub Actions workflow names
# its action by full commit SHA, with the release tag in a trailing comment
# (issue #2346, closing #1635):
#
#   - uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4.4.0
#
# A tag or a branch can be moved upstream to point at other code, which would
# then run in our jobs (the release job among them) with our tokens and
# secrets; a commit SHA cannot. The comment says which release the SHA is, so
# a reviewer can check it and an update can be read.
#
# Allowed besides that:
#   - a local action or reusable workflow in this repository (`./...`): it is
#     the code under review, at the commit being run;
#   - a container image by digest: `docker://<image>@sha256:<64 hex>`.
#
# To pin a new action, resolve its tag to the commit it points at:
#   gh api repos/<owner>/<repo>/git/ref/tags/<tag>
# and, if that object's type is "tag" (an annotated tag), follow it with
#   gh api repos/<owner>/<repo>/git/tags/<sha>
# until the type is "commit".
#
# Usage:
#   actions-pinned-check.sh              check .github/workflows/*.yml and *.yaml
#   actions-pinned-check.sh <file>...    check the named files
#
# Each offending line is printed as file:line: text, and the exit status is 1.
# It needs grep and awk and nothing else (no network, no YAML parser), so it
# runs in CI's check job on every pull request.
set -euo pipefail

if [ "$#" -eq 0 ]; then
    cd "$(dirname "$0")/.."
    shopt -s nullglob
    set -- .github/workflows/*.yml .github/workflows/*.yaml
    if [ "$#" -eq 0 ]; then
        echo "actions-pinned-check: no workflow files found" >&2
        exit 2
    fi
fi

# grep finds the candidate lines (it also fails loudly on an unreadable file);
# awk judges each one. A line counts when its first non-space text is `uses:`
# or `- uses:`; a commented-out line does not. grep exits 1 when a file has
# no `uses:` at all, which passes; 2 (a missing or unreadable file) fails.
lines=$(grep -nH -E '^[[:space:]]*(-[[:space:]]+)?uses:' -- "$@") || {
    rc=$?
    [ "$rc" -eq 1 ] || exit 2
}
[ -n "$lines" ] || { echo "actions-pinned-check: no uses: found"; exit 0; }
bad=$(printf '%s\n' "$lines" | awk '
{
    # file:line:text, where text may itself hold colons.
    i = index($0, ":"); file = substr($0, 1, i - 1); rest = substr($0, i + 1)
    j = index(rest, ":"); line = substr(rest, 1, j - 1); text = substr(rest, j + 1)

    v = text
    sub(/^[[:space:]]*(-[[:space:]]+)?uses:[[:space:]]*/, "", v)
    comment = ""
    if (match(v, /[[:space:]]+#/)) { comment = substr(v, RSTART); v = substr(v, 1, RSTART - 1) }
    sub(/[[:space:]]+$/, "", v)
    # A quoted value: strip one pair of matching quotes.
    if (v ~ /^".*"$/ || v ~ /^\047.*\047$/) v = substr(v, 2, length(v) - 2)

    why = ""
    if (v ~ /^\.\//) {
        next
    } else if (v ~ /^docker:\/\//) {
        if (v !~ /@sha256:[0-9a-f]+$/ || length(substr(v, index(v, "@sha256:") + 8)) != 64)
            why = "container image not pinned by sha256 digest"
    } else if (v !~ /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.\/-]+@[0-9a-f]+$/) {
        why = "not owner/repo@<commit SHA>"
    } else if (length(substr(v, index(v, "@") + 1)) != 40) {
        why = "ref is not a full 40-hex commit SHA"
    } else if (comment !~ /^[[:space:]]+#[[:space:]]*[^[:space:]]/) {
        why = "no trailing comment naming the release tag"
    }
    if (why != "") printf "%s:%s: %s: %s\n", file, line, why, text
}')

if [ -n "$bad" ]; then
    echo "$bad"
    echo "actions-pinned-check: pin each action by full commit SHA with its tag in a trailing comment (see scripts/actions-pinned-check.sh)" >&2
    exit 1
fi
echo "actions-pinned-check: every uses: is pinned by commit SHA"
