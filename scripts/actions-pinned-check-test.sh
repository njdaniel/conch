#!/usr/bin/env bash
# Test for scripts/actions-pinned-check.sh (issue #2346): it passes a workflow
# whose every `uses:` is a full commit SHA with a tag comment, and fails, with
# file:line, on each kind of unpinned line. The fixtures are written to a
# temporary directory; nothing unpinned is committed.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
script=./scripts/actions-pinned-check.sh
fails=0
fail() { echo "actions-pinned-check-test: FAIL: $*"; fails=1; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

sha=11d5960a326750d5838078e36cf38b85af677262
digest=$(printf 'a%.0s' $(seq 64))

# A workflow that passes: every allowed form, plus lines that only look like
# a `uses:` (a comment, a run script's text).
cat >"$tmp/good.yml" <<EOF
on: push
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@$sha # v4.4.0
      - name: cache
        uses: actions/cache/restore@$sha # v4.3.0
      - uses: "actions/setup-go@$sha" # v5.6.0
      - uses: ./.github/actions/local
      - uses: docker://alpine@sha256:$digest
      # - uses: actions/checkout@v4
      - run: echo "this step uses: actions/checkout@v4"
  call:
    uses: actions/repo/.github/workflows/w.yml@$sha # v1.0.0
EOF

out=$("$script" "$tmp/good.yml") || fail "good.yml failed: $out"

# expect_bad <line> <reason> <uses: text>: a workflow holding that one line,
# at that line number, fails and names file:line and the reason.
expect_bad() {
    local want_line=$1 reason=$2 text=$3 f="$tmp/bad.yml" out rc=0
    { printf 'on: push\njobs:\n  b:\n    steps:\n'; printf '      %s\n' "$text"; } >"$f"
    out=$("$script" "$f" 2>/dev/null) || rc=$?
    [ "$rc" -eq 1 ] || { fail "[$text]: exit $rc, want 1"; return; }
    case $out in
        "$f:$want_line: $reason:"*) ;;
        *) fail "[$text]: output [$out], want $f:$want_line: $reason" ;;
    esac
}

expect_bad 5 "not owner/repo@<commit SHA>" "- uses: actions/checkout@v4"
expect_bad 5 "not owner/repo@<commit SHA>" "- uses: actions/checkout@v4 # v4.4.0"
expect_bad 5 "not owner/repo@<commit SHA>" "- uses: actions/checkout@main"
expect_bad 5 "not owner/repo@<commit SHA>" "- uses: actions/checkout"
expect_bad 5 "not owner/repo@<commit SHA>" "- uses: actions/checkout@${sha^^} # v4.4.0"
expect_bad 5 "ref is not a full 40-hex commit SHA" "- uses: actions/checkout@11d5960 # v4.4.0"
expect_bad 5 "ref is not a full 40-hex commit SHA" "- uses: actions/checkout@${sha}0 # v4.4.0"
expect_bad 5 "no trailing comment naming the release tag" "- uses: actions/checkout@$sha"
expect_bad 5 "no trailing comment naming the release tag" "- uses: actions/checkout@$sha #"
expect_bad 5 "container image not pinned by sha256 digest" "- uses: docker://alpine:3.20"
expect_bad 5 "container image not pinned by sha256 digest" "- uses: docker://alpine@sha256:abc"

# An owner outside ALLOWED_OWNERS fails even with a well-formed pin.
expect_bad 5 "owner actons is not in ALLOWED_OWNERS" "- uses: actons/checkout@$sha # v4.4.0"
expect_bad 5 "owner Actions is not in ALLOWED_OWNERS" "- uses: Actions/checkout@$sha # v4.4.0"

# Every other spelling of a `uses` key fails, pinned or not: the checker
# reads lines, so it accepts only the block form it can verify.
odd="unsupported uses: form, write it block-style"
expect_bad 5 "$odd" "- { uses: x/y@v4 }"
expect_bad 5 "$odd" "- {name: a, uses: x/y@v4}"
expect_bad 5 "$odd" "steps: [{uses: x/y@v4}]"
expect_bad 5 "$odd" "- \"uses\": x/y@v4"
expect_bad 5 "$odd" "- 'uses': x/y@v4"
expect_bad 5 "$odd" "- uses : x/y@v4"
expect_bad 5 "$odd" "- &a uses: x/y@v4"
expect_bad 5 "$odd" "- !!map uses: x/y@v4"
expect_bad 5 "$odd" "? uses"
expect_bad 5 "$odd" "call: {uses: o/r/.github/workflows/w.yml@v1}"
expect_bad 5 "$odd" "- {uses: actions/checkout@$sha} # v4.4.0"
# A flow mapping spread over lines: the line holding the key fails too.
expect_bad 5 "not owner/repo@<commit SHA>" "  uses: x/y@v4 }"

# Several files: every bad line is reported, each with its own file:line, and
# a good file alongside does not hide them.
cp "$tmp/good.yml" "$tmp/a.yml"
printf 'steps:\n  - uses: actions/checkout@%s # v4\n  - uses: actions/setup-node@v4\n' "$sha" >"$tmp/b.yml"
printf 'steps:\n  - uses: actions/upload-artifact@v4\n' >"$tmp/c.yml"
rc=0; out=$("$script" "$tmp/a.yml" "$tmp/b.yml" "$tmp/c.yml" 2>/dev/null) || rc=$?
[ "$rc" -eq 1 ] || fail "three files: exit $rc, want 1"
want="$tmp/b.yml:3
$tmp/c.yml:2"
got=$(printf '%s\n' "$out" | cut -d: -f1-2)
[ "$got" = "$want" ] || fail "three files reported [$got], want [$want]"

# A file with no uses: at all passes; a missing file is an error, not a pass.
printf 'on: push\n' >"$tmp/none.yml"
"$script" "$tmp/none.yml" >/dev/null || fail "a file with no uses: failed"
rc=0; "$script" "$tmp/missing.yml" >/dev/null 2>&1 || rc=$?
[ "$rc" -eq 2 ] || fail "missing file: exit $rc, want 2"

# A repository: its workflows and its local composite actions are checked,
# so a local action cannot hold an unpinned `uses:`.
repo="$tmp/repo"
mkdir -p "$repo/.github/workflows" "$repo/.github/actions/setup/inner"
cp "$tmp/good.yml" "$repo/.github/workflows/ci.yml"
printf 'runs:\n  using: composite\n  steps:\n    - uses: actions/checkout@%s # v4.4.0\n' "$sha" \
    >"$repo/.github/actions/setup/action.yml"
"$script" -C "$repo" >/dev/null || fail "repo with pinned local action failed"
printf 'runs:\n  using: composite\n  steps:\n    - uses: actions/cache@v4\n' \
    >"$repo/.github/actions/setup/inner/action.yaml"
rc=0; out=$("$script" -C "$repo" 2>/dev/null) || rc=$?
[ "$rc" -eq 1 ] || fail "repo with unpinned nested local action: exit $rc, want 1"
case $out in
    ".github/actions/setup/inner/action.yaml:4: not owner/repo@<commit SHA>:"*) ;;
    *) fail "repo with unpinned nested local action: output [$out]" ;;
esac

# The repository's own workflows pass.
"$script" >/dev/null || fail "the repository's workflows are not all pinned"

if [ "$fails" -ne 0 ]; then exit 1; fi
echo "actions-pinned-check-test: ok"
