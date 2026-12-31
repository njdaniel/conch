#!/usr/bin/env bash
# web-e2e-part.sh: names the browser spec files of one CI job (ci.yml, web-e2e).
# usage: web-e2e-part.sh PART PARTS   (1 <= PART <= PARTS), run anywhere
#
# Prints web/e2e/*.spec.ts, relative to web/, on one line: every file is in
# exactly one part. The longest file goes first, each to the part that has the
# least work so far, by the seconds in web/e2e/seconds.txt (10 for a file that
# isn't there). So the same files always give the same parts, and a new file
# can't be left out. Playwright takes the names as patterns, so a name that
# could match nothing or another file is refused, and so is a spec file in a
# folder of its own. Tested by scripts/web-e2e-part-test.sh.
set -euo pipefail
export LC_ALL=C

part=${1:-} parts=${2:-}
if ! [[ $part =~ ^[1-9][0-9]*$ && $parts =~ ^[1-9][0-9]*$ ]] || [ "$part" -gt "$parts" ]; then
    echo "usage: web-e2e-part.sh PART PARTS" >&2
    exit 2
fi
cd "${WEB_E2E_DIR:-$(dirname "$0")/../web/e2e}"

[ -r seconds.txt ] || { echo "web-e2e-part: no seconds.txt in $PWD" >&2; exit 1; }
odd=$(find . -name '*.spec.ts' | sed 's|^\./||' | grep -vE '^[a-z0-9][a-z0-9-]*\.spec\.ts$' || true)
[ -z "$odd" ] || { echo "web-e2e-part: name these with a-z, 0-9 and - only, in web/e2e itself: $odd" >&2; exit 1; }

for f in *.spec.ts; do
    [ -e "$f" ] || { echo "web-e2e-part: no spec files in $PWD" >&2; exit 1; }
    seconds=$(awk -v n="${f%.spec.ts}" '$2 == n { s = $1; found = 1 } END { print found ? s : 10 }' seconds.txt)
    echo "$seconds $f"
done | sort -k1,1nr -k2,2 | awk -v part="$part" -v parts="$parts" '
    {
        least = 1
        for (i = 2; i <= parts; i++) if (work[i] + 0 < work[least] + 0) least = i
        work[least] += $1
        if (least == part) files[++n] = $2
    }
    END {
        if (n == 0) { print "web-e2e-part: part " part " has no files" > "/dev/stderr"; exit 1 }
        for (i = 1; i <= n; i++) printf "%se2e/%s", (i > 1 ? " " : ""), files[i]
        print ""
    }'
