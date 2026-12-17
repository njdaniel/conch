#!/usr/bin/env bash
# Serve only this run's local artifact fixtures. Never call GitHub.
set -euo pipefail
[[ $# = 9 && $1 = run && $2 = download && $3 = 42 &&
    $4 = --repo && $5 = njdaniel/conch && $6 = --name && $8 = --dir ]]
case "$7" in
    go-dist|desktop-deb|desktop-windows|android-apk|release-files) ;;
    *) printf 'unexpected fixture artifact: %s\n' "$7" >&2; exit 1 ;;
esac
mkdir -p -- "$9"
cp -a -- "$FIXTURE_ARTIFACTS/$7/." "$9/"
