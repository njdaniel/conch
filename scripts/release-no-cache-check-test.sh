#!/usr/bin/env bash
# Exercise the cache and artifact download rules against workflow fixtures.
set -euo pipefail

cd "$(dirname "$0")/.."
check=./scripts/release-no-cache-check.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fixture="$tmp/workflow.yml"
write_fixture() {
    cat >"$fixture" <<EOF
name: Cache fixture
on: push
jobs:
  first:
    runs-on: ubuntu-latest
    steps:
      - run: echo hello
  second:
    runs-on: ubuntu-latest
    steps:
      - name: cache check
        uses: $1
EOF
    cat >>"$fixture"
}

expect_failure() {
    local action=$1 reason=$2 output status=0
    write_fixture "$action"
    output=$("$check" "$fixture" 2>&1) || status=$?
    if [[ $status != 1 || $output != *"second: $action: $reason"* ]]; then
        printf 'release-no-cache-check-test: %s returned %s: %s\n' "$action" "$status" "$output" >&2
        exit 1
    fi
}

cache_sha=0057852bfaa89a56745cba8c7296529d2fc39830
node_sha=49933ea5288caeca8642d1e84afbd3f7d6820020
expect_failure "actions/cache@$cache_sha" 'cache restore action is forbidden' </dev/null
expect_failure "actions/cache/restore@$cache_sha" 'cache restore action is forbidden' </dev/null
expect_failure actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff 'set cache: false' <<'EOF'
        with:
          go-version-file: go.mod
EOF
expect_failure actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff 'set cache: false' <<'EOF'
        with:
          go-version-file: go.mod
          cache: true
EOF
expect_failure "actions/setup-node@$node_sha" 'remove the cache input' <<'EOF'
        with: {node-version-file: web/.nvmrc, cache: npm}
EOF
expect_failure Swatinem/rust-cache@v2 'cache restore action is forbidden' </dev/null
expect_failure actions/setup-node@v5 'set package-manager-cache: false' </dev/null
expect_failure golangci/golangci-lint-action@4afd733a84b1f43292c63897423277bb7f4313a9 'set skip-cache: true' </dev/null

download=actions/download-artifact@d3f86a106a0bac45b974a628896c90dbdf5c8093
for input in 'run-id: 123' 'repository: other/repo' 'github-token: ""'; do
    expect_failure "$download" 'download artifacts from this run only' <<<"        with: {name: ci-image-oci, $input}"
done
write_fixture "$download" <<'EOF'
        with:
          name: ci-image-oci
          path: ${{ runner.temp }}/ci-image-oci
EOF
"$check" "$fixture"
write_fixture "$download" </dev/null
"$check" "$fixture"

cat >"$tmp/merge-cache.yml" <<'EOF'
name: Merge-key cache fixture
on: push
x-defaults: &node
  node-version: '22'
  cache: npm
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/setup-node@49933ea5288caeca8642d1e84afbd3f7d6820020
        with: {<<: *node}
EOF
status=0
output=$("$check" "$tmp/merge-cache.yml" 2>&1) || status=$?
if [[ $status != 1 || $output != *"test: actions/setup-node@$node_sha: remove the cache input"* ]]; then
    printf 'release-no-cache-check-test: merge-key cache returned %s: %s\n' "$status" "$output" >&2
    exit 1
fi

cat >"$tmp/merge-no-cache.yml" <<'EOF'
name: Merge-key cache-free fixture
on: push
x-defaults: &node
  node-version: '22'
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/setup-node@49933ea5288caeca8642d1e84afbd3f7d6820020
        with: {<<: *node}
EOF
"$check" "$tmp/merge-no-cache.yml"

"$check"
echo 'release-no-cache-check-test: all fixtures passed'
