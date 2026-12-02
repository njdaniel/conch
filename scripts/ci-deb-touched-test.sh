#!/usr/bin/env bash
# Test for scripts/ci-deb-touched.sh (#2392), with gh stubbed so no test can
# call GitHub. Covers ancestor selection, desktop inputs and fail-open errors.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
script=./scripts/ci-deb-touched.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
fails=0
fail() { echo "ci-deb-touched-test: FAIL: $*"; fails=1; }

cat >"$tmp/bin/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = api ] || exit 2
endpoint=$2
shift 2
printf '%s\n' "$endpoint" >>"$GH_CALLS"
runs_endpoint="repos/$GITHUB_REPOSITORY/actions/workflows/ci.yml/runs?branch=main&event=push&status=success&per_page=20"
compare_prefix="repos/$GITHUB_REPOSITORY/compare/"
case $endpoint in
    "$runs_endpoint")
        [ "$GH_ERROR" != runs ] || { echo "stub gh: runs error" >&2; exit 1; }
        response=$GH_RUNS_JSON
        ;;
    "$compare_prefix"*)
        pair=${endpoint#"$compare_prefix"}
        base=${pair%%...*}
        [ "$GH_ERROR" != "$base" ] || { echo "stub gh: compare error" >&2; exit 1; }
        response=$(jq -c --arg base "$base" '.[$base] // empty' <<<"$GH_COMPARES_JSON")
        [ -n "$response" ] || { echo "stub gh: no comparison for $base" >&2; exit 1; }
        ;;
    *)
        echo "stub gh: unexpected endpoint $endpoint" >&2
        exit 1
        ;;
esac
if [ "${1:-}" = --jq ]; then
    jq -r "$2" <<<"$response"
else
    printf '%s\n' "$response"
fi
EOF
chmod +x "$tmp/bin/gh"

AFTER=after
check() {
    local name=$1 want=$2 runs=$3 compares=$4 error=${5:-}
    local output="$tmp/$name.output" log="$tmp/$name.log" rc=0 got
    : >"$output"
    : >"$tmp/$name.calls"
    PATH="$tmp/bin:$PATH" GITHUB_REPOSITORY=owner/repo GITHUB_OUTPUT="$output" \
        GH_CALLS="$tmp/$name.calls" GH_RUNS_JSON="$runs" GH_COMPARES_JSON="$compares" GH_ERROR="$error" \
        "$script" "$AFTER" >"$log" 2>&1 || rc=$?
    [ "$rc" -eq 0 ] || fail "$name: exit $rc: $(cat "$log")"
    got=$(sed -n 's/^build=//p' "$output")
    [ "$got" = "$want" ] || fail "$name: build=$got, want $want: $(cat "$log")"
}

expect_log() {
    local name=$1 text=$2
    grep -qF "$text" "$tmp/$name.log" || fail "$name: log does not contain [$text]: $(cat "$tmp/$name.log")"
}

check docs false \
    '{"workflow_runs":[{"head_sha":"after"},{"head_sha":"base"}]}' \
    '{"base":{"status":"ahead","files":[{"filename":"CHANGELOG.md"},{"filename":"README.md"}]}}'
expect_log docs 'using base base: newest successful CI push run on main'

check desktop true \
    '{"workflow_runs":[{"head_sha":"base"}]}' \
    '{"base":{"status":"ahead","files":[{"filename":"desktop/main/main.ts"}]}}'
expect_log desktop 'comparison includes a desktop .deb input'

check nonancestor false \
    '{"workflow_runs":[{"head_sha":"newest"},{"head_sha":"older"}]}' \
    '{"newest":{"status":"behind","files":[]},"older":{"status":"ahead","files":[{"filename":"README.md"}]}}'
expect_log nonancestor 'skipping newest: compare status behind'
expect_log nonancestor 'using base older:'

check no-runs true '{"workflow_runs":[]}' '{}'
expect_log no-runs 'no safe comparison base, so building'

check gh-error true '{"workflow_runs":[]}' '{}' runs
expect_log gh-error 'could not list successful CI runs on main'

files=$(jq -cn '[range(300) | {filename:("file-\(.).md")}]')
compares=$(jq -cn --argjson files "$files" '{base:{status:"ahead",files:$files}}')
check 300-files true '{"workflow_runs":[{"head_sha":"base"}]}' "$compares"
expect_log 300-files 'comparison lists 300 files, reaching the compare API limit'

check no-ancestor true \
    '{"workflow_runs":[{"head_sha":"newest"},{"head_sha":"older"}]}' \
    '{"newest":{"status":"behind","files":[]},"older":{"status":"diverged","files":[]}}'
expect_log no-ancestor 'no successful CI run on main has a head that is an ancestor'

check compare-error true \
    '{"workflow_runs":[{"head_sha":"base"}]}' '{}' base
expect_log compare-error 'could not compare candidate base base'

check bad-json true 'not JSON' '{}'
expect_log bad-json 'could not list successful CI runs on main'

check bad-run-json true '{"workflow_runs":[{}]}' '{}'
expect_log bad-run-json 'could not list successful CI runs on main'

check bad-files-json true \
    '{"workflow_runs":[{"head_sha":"base"}]}' \
    '{"base":{"status":"ahead","files":[{}]}}'
expect_log bad-files-json 'could not list files changed since base base'

grep -qx 'repos/owner/repo/actions/workflows/ci.yml/runs?branch=main&event=push&status=success&per_page=20' \
    "$tmp/docs.calls" || fail 'the run query does not request successful main push runs'

if [ "$fails" -ne 0 ]; then exit 1; fi
echo "ci-deb-touched-test: OK"
