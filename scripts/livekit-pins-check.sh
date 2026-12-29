#!/usr/bin/env bash
# livekit-pins-check.sh: every place that names the LiveKit server image names
# the same one (issue #3412). The version operators run (ops/deploy/, the
# manual, the runbook) is then the version the tests ran on.
#
# The pin is Image in e2e/internal/lkit/kit.go. In every tracked file:
#   - livekit/livekit-server:<tag>@sha256:<64 hex> must equal it;
#   - livekit/livekit-server:<tag> with no digest, or with a digest written as
#     "...", as prose does, must name its version.
#
# Left out, because they say what was run or measured at the time:
#   - docs/adr/, docs/design/, docs/reports/, docs/reviews/, CHANGELOG.md and
#     changelog.d/;
#   - the single baseline image sentence in e2e/sdkprobe/README.md (#3402).
# This script and its test are left out too.
#
# Usage:
#   livekit-pins-check.sh            check this repository
#   livekit-pins-check.sh -C <dir>   check the repository at <dir>
#
# Each pin that differs is printed as file:line, and the exit status is 1. It
# needs git, grep, sed and awk (no network, no Docker), so CI's check job runs
# it on every pull request, those that change only documentation included.
set -euo pipefail

root="$(dirname "$0")/.."
if [ "${1-}" = -C ] && [ "$#" -eq 2 ]; then
    root=$2
elif [ "$#" -ne 0 ]; then
    echo "usage: livekit-pins-check.sh [-C <dir>]" >&2
    exit 2
fi
cd "$root"

source=e2e/internal/lkit/kit.go
# Files that must hold the full pin: losing one here would go unnoticed.
must_pin=(ops/deploy/livekit.service docs/manual.md)

pin=$(sed -n 's/^[[:space:]]*Image = "\(livekit\/livekit-server:v[0-9][^"@]*@sha256:[0-9a-f]\{64\}\)"$/\1/p' "$source")
if [ -z "$pin" ] || [ "$(wc -l <<<"$pin")" -ne 1 ]; then
    echo "livekit-pins-check: FAIL: $source has no single Image pinned by tag and digest" >&2
    exit 1
fi

# file:line:text for each tracked line that names the image.
image_ref='livekit/livekit-server(:[A-Za-z0-9_][A-Za-z0-9_.-]*)?@?(sha256:[0-9a-fA-F.]+)?'
found=$(git grep -nIE "$image_ref" -- . \
    ':!docs/adr/' ':!docs/design/' ':!docs/reports/' ':!docs/reviews/' \
    ':!CHANGELOG.md' ':!changelog.d/' \
    ':!scripts/livekit-pins-check.sh' ':!scripts/livekit-pins-check-test.sh') || {
    rc=$?
    [ "$rc" -eq 1 ] || exit "$rc"
}

bad=$(awk -v pin="$pin" -v image_ref="$image_ref" '
/^e2e\/sdkprobe\/README[.]md:[0-9]+:The baseline ran on `livekit\/livekit-server:v1[.]13[.]7`[.]$/ { next }
{
    i = index($0, ":"); rest = substr($0, i + 1); j = index(rest, ":")
    where = substr($0, 1, i + j - 1); rest = substr(rest, j + 1)
    while (match(rest, image_ref)) {
        image = substr(rest, RSTART, RLENGTH)
        rest = substr(rest, RSTART + RLENGTH)
        # The name alone names no version.
        if (image == "livekit/livekit-server") continue
        want = pin
        if (image !~ /@sha256:[0-9a-fA-F]/) {
            sub(/@.*$/, "", want)
            sub(/@.*$/, "", image)
            sub(/[.]$/, "", image)    # the end of a sentence
        }
        if (image != want) printf "%s: %s\n", where, image
    }
}' <<<"$found")
for f in "${must_pin[@]}"; do
    grep -qF -- "$pin" "$f" 2>/dev/null || bad+="${bad:+$'\n'}$f: does not name $pin"
done

if [ -n "$bad" ]; then
    echo "$bad"
    echo "livekit-pins-check: FAIL: these differ from Image in $source, $pin" >&2
    exit 1
fi
echo "livekit-pins-check: every pin is $pin"
