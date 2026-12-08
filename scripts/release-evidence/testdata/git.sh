#!/usr/bin/env bash
set -euo pipefail

if [[ ${1:-} = init ]]; then
    exec "$REAL_GIT" -c init.defaultBranch=main "$@"
fi
if [[ " $* " = *" fetch "* ]]; then
    [[ $GIT_CONFIG_GLOBAL = /dev/null && $GIT_CONFIG_NOSYSTEM = 1 && -z ${GIT_CONFIG_COUNT:-} ]]
    [[ $# = 12 && $* = '-c protocol.allow=never -c protocol.https.allow=always -c http.followRedirects=false fetch --quiet --no-tags -- https://github.com/njdaniel/conch.git '* ]]
    printf '%s\n' "${12}" >>"$FIXTURE_DIR/fetches"
    exec "$REAL_GIT" fetch --quiet --no-tags -- "$FIXTURE_REPO" "${12}"
fi
exec "$REAL_GIT" "$@"
