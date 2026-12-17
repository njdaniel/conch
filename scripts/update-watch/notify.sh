#!/usr/bin/env bash
# Post the watch report to the configured tracking issue with the Actions token.
set -euo pipefail

issue=${UPDATE_EXPIRY_WATCH_ISSUE:-}
if [[ ! $issue =~ ^[1-9][0-9]*$ ]]; then
    echo 'Set UPDATE_EXPIRY_WATCH_ISSUE to the tracking issue number.' >&2
    exit 1
fi

{
    printf 'The desktop update expiry watch reported an alert. [Workflow run](%s/%s/actions/runs/%s)\n\n' \
        "$GITHUB_SERVER_URL" "$GITHUB_REPOSITORY" "$GITHUB_RUN_ID"
    sed 's/^/    /' "$1"
} | gh issue comment "$issue" --repo "$GITHUB_REPOSITORY" --body-file -
