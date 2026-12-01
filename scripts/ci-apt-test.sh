#!/usr/bin/env bash
# Test for scripts/ci-apt.sh (issue #2342): the retry rules, the cache options
# and the Playwright dependency list, with stub apt-get, sudo, sleep and npx on
# PATH. It needs no root, no network and no apt. Each stub records its calls;
# apt-get and npx answer from a plan: plan/<subcommand>.<n> is the n-th call's
# exit status (first line) and output (the rest), and a call without one
# succeeds. `make check` runs it (invisible-check).
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
script=$PWD/scripts/ci-apt.sh
fails=0
fail() { echo "ci-apt-test: FAIL: $*"; fails=1; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# setup: a fresh stub directory, $s, with the stubs in $s/bin.
setup() {
    s=$tmp/$1
    mkdir -p "$s/bin" "$s/plan" "$s/tmp" "$s/proj"
    : >"$s/calls"
    cat >"$s/bin/apt-get" <<'EOF'
#!/usr/bin/env bash
args="$*"
# The subcommand is the first argument that is neither an option nor an -o value.
sub=
while [ $# -gt 0 ]; do
    case $1 in
    -o) shift 2 ;;
    -*) shift ;;
    *) sub=$1; break ;;
    esac
done
n=$(($(cat "$STUB/n.$sub" 2>/dev/null || echo 0) + 1))
echo "$n" >"$STUB/n.$sub"
echo "apt-get DEBIAN_FRONTEND=${DEBIAN_FRONTEND:-} $sub $n: $args" >>"$STUB/calls"
if [ -f "$STUB/plan/$sub.$n" ]; then
    tail -n +2 "$STUB/plan/$sub.$n"
    exit "$(head -n 1 "$STUB/plan/$sub.$n")"
fi
echo "stub apt-get $sub ok"
EOF
    cat >"$s/bin/npx" <<'EOF'
#!/usr/bin/env bash
n=$(($(cat "$STUB/n.npx" 2>/dev/null || echo 0) + 1))
echo "$n" >"$STUB/n.npx"
echo "npx $n: $* (in $(basename "$PWD"))" >>"$STUB/calls"
if [ -f "$STUB/plan/npx.$n" ]; then
    tail -n +2 "$STUB/plan/npx.$n"
    exit "$(head -n 1 "$STUB/plan/npx.$n")"
fi
echo "All system dependencies are installed."
EOF
    printf '%s\n' '#!/bin/sh' 'exec "$@"' >"$s/bin/sudo"
    # shellcheck disable=SC2016 # expanded by the stub, not here
    printf '%s\n' '#!/bin/sh' 'echo "sleep $*" >>"$STUB/calls"' >"$s/bin/sleep"
    chmod +x "$s/bin/"*
}

# plan <name> <status> [output line]...: the answer of one stub call.
plan() {
    local f=$s/plan/$1 st=$2
    shift 2
    { echo "$st"; printf '%s\n' "$@"; } >"$f"
}

# run <args>...: ci-apt.sh with the stubs, from $s/proj; status in $rc, output
# in $out.
run() {
    rc=0
    out=$(cd "$s/proj" && STUB=$s RUNNER_TEMP=$s/tmp PATH="$s/bin:$PATH" "$script" "$@" 2>&1) || rc=$?
}

# calls: the stubs' calls, one line each, options left out of apt-get's.
calls() { sed -E 's/ -o [^ ]+//g; s/ +$//' "$s/calls"; }

# want_calls <line>...: the calls are exactly these.
want_calls() {
    local want got
    want=$(printf '%s\n' "$@")
    got=$(calls)
    [ "$got" = "$want" ] || fail "$case: calls:
$got
want:
$want"
}

fetch_err='E: Failed to fetch http://archive.ubuntu.com/ubuntu/pool/main/s/sqlite3/sqlite3.deb  Temporary failure resolving '\''archive.ubuntu.com'\'''

case="install, no failure"
setup ok
run install --no-install-recommends sqlite3 shellcheck
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
want_calls \
    "apt-get DEBIAN_FRONTEND=noninteractive update 1: update -q" \
    "apt-get DEBIAN_FRONTEND=noninteractive install 1: install -y -q --no-install-recommends sqlite3 shellcheck"
grep -q 'Acquire::Retries=5' "$s/calls" || fail "$case: no Acquire::Retries"
grep 'update 1:' "$s/calls" | grep -q 'APT::Update::Error-Mode=any' || fail "$case: update without APT::Update::Error-Mode=any"
grep 'install 1:' "$s/calls" | grep -q 'Error-Mode' && fail "$case: install with the update's Error-Mode"
grep -q 'stub apt-get install ok' <<<"$out" || fail "$case: apt's output is not shown: $out"

case="update fails to fetch twice"
setup update-fetch
plan update.1 100 "$fetch_err"
plan update.2 100 "W: Some index files failed to download. They have been ignored, or old ones used instead."
run install pulseaudio
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
want_calls \
    "apt-get DEBIAN_FRONTEND=noninteractive update 1: update -q" "sleep 5" \
    "apt-get DEBIAN_FRONTEND=noninteractive update 2: update -q" "sleep 15" \
    "apt-get DEBIAN_FRONTEND=noninteractive update 3: update -q" \
    "apt-get DEBIAN_FRONTEND=noninteractive install 1: install -y -q pulseaudio"

case="update exits 0 but an index failed"
setup update-zero
plan update.1 0 "W: Some index files failed to download. They have been ignored, or old ones used instead."
run install pulseaudio
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
[ "$(grep -c 'update ' "$s/calls")" -eq 2 ] || fail "$case: want 2 updates: $(calls)"

case="update keeps failing: reported, the install goes on"
setup update-dead
for n in 1 2 3; do plan "update.$n" 100 "E: Failed to fetch https://packages.example.test/dists/x/InRelease  Could not connect"; done
run install pulseaudio
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
grep -q 'warning: apt-get update failed (attempt 3 of 3)' <<<"$out" || fail "$case: no warning: $out"
[ "$(grep -c 'install 1:' "$s/calls")" -eq 1 ] || fail "$case: the install did not run: $(calls)"

case="install fails to fetch once: retried, after an update"
setup install-fetch
plan install.1 100 "$fetch_err"
run install sqlite3
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
want_calls \
    "apt-get DEBIAN_FRONTEND=noninteractive update 1: update -q" \
    "apt-get DEBIAN_FRONTEND=noninteractive install 1: install -y -q sqlite3" "sleep 5" \
    "apt-get DEBIAN_FRONTEND=noninteractive update 2: update -q" \
    "apt-get DEBIAN_FRONTEND=noninteractive install 2: install -y -q sqlite3"
grep -q 'apt: fetch error on attempt 1, retrying in 5 s: E: Failed to fetch' <<<"$out" || fail "$case: no retry line: $out"

case="install fails to fetch three times"
setup install-dead
for n in 1 2 3; do plan "install.$n" 100 "$fetch_err" "E: Unable to fetch some archives"; done
run install sqlite3
[ "$rc" -eq 1 ] || fail "$case: exit $rc, want 1: $out"
[ "$(grep -c 'install ' "$s/calls")" -eq 3 ] || fail "$case: want 3 installs: $(calls)"
grep -q 'ci-apt: FAIL: apt-get install sqlite3 failed' <<<"$out" || fail "$case: no FAIL line: $out"
grep -q "the last lines of apt's output" <<<"$out" || fail "$case: no log tail: $out"

case="dpkg error, with a fetch error on the way: fails at once"
setup install-dpkg
plan install.1 100 "$fetch_err" "dpkg: error processing package foo (--configure):" "E: Sub-process /usr/bin/dpkg returned an error code (1)"
run install foo
[ "$rc" -eq 1 ] || fail "$case: exit $rc, want 1: $out"
[ "$(grep -c 'install ' "$s/calls")" -eq 1 ] || fail "$case: retried: $(calls)"
grep -q sleep "$s/calls" && fail "$case: slept: $(calls)"

case="a missing package: fails at once"
setup install-missing
plan install.1 100 "E: Unable to locate package nosuchpackage"
run install nosuchpackage
[ "$rc" -eq 1 ] || fail "$case: exit $rc, want 1: $out"
[ "$(grep -c 'install ' "$s/calls")" -eq 1 ] || fail "$case: retried: $(calls)"
grep -q 'Unable to locate package nosuchpackage' <<<"$out" || fail "$case: apt's error not shown: $out"

case="--cache"
setup cache
mkdir -p "$s/cache"
touch "$s/cache/old_1.0_amd64.deb"
run --cache "$s/cache" install dpkg-dev
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
for c in update install autoclean; do
    grep "DEBIAN_FRONTEND=noninteractive $c 1:" "$s/calls" | grep -qF -- "-o Dir::Cache::Archives=$s/cache -o APT::Keep-Downloaded-Packages=true -o APT::Sandbox::User=root" ||
        fail "$case: $c without the cache options: $(cat "$s/calls")"
done
[ ! -e "$s/cache/partial" ] || fail "$case: partial/ left in the cache"
grep -q "ci-apt: 1 cached .debs in $s/cache" <<<"$out" || fail "$case: no cache count: $out"
grep -q 'ci-apt: 1 .debs to cache' <<<"$out" || fail "$case: no final count: $out"

case="playwright-deps: some missing"
setup pw-missing
plan npx.1 1 "npm warn exec something" "Missing system dependencies (2):" "  libavif16" "  libwoff1"
run playwright-deps chromium firefox
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
want_calls \
    "apt-get DEBIAN_FRONTEND=noninteractive update 1: update -q" \
    "npx 1: playwright install-deps --dry-run chromium firefox (in proj)" \
    "apt-get DEBIAN_FRONTEND=noninteractive install 1: install -y -q --no-install-recommends libavif16 libwoff1" \
    "npx 2: playwright install-deps --dry-run chromium firefox (in proj)"

case="playwright-deps: none missing"
setup pw-none
run playwright-deps chromium
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
want_calls \
    "apt-get DEBIAN_FRONTEND=noninteractive update 1: update -q" \
    "npx 1: playwright install-deps --dry-run chromium (in proj)"

case="playwright-deps: output it cannot read"
setup pw-unknown
plan npx.1 0 "sudo -- sh -c \"apt-get update && apt-get install -y --no-install-recommends libfoo\""
run playwright-deps chromium
[ "$rc" -eq 1 ] || fail "$case: exit $rc, want 1: $out"
grep -q 'cannot read the missing packages' <<<"$out" || fail "$case: no FAIL line: $out"
grep -q 'install 1:' "$s/calls" && fail "$case: installed something: $(calls)"

case="playwright-deps: the dry run fails"
setup pw-error
plan npx.1 1 "Failed to install browser dependencies" "Error: 'apt-get install -s' exited with code 100:"
run playwright-deps chromium
[ "$rc" -eq 1 ] || fail "$case: exit $rc, want 1: $out"

case="playwright-deps: still missing after the install"
setup pw-still
plan npx.1 1 "Missing system dependencies (1):" "  libwoff1"
plan npx.2 1 "Missing system dependencies (1):" "  libwoff1"
run playwright-deps webkit
[ "$rc" -eq 1 ] || fail "$case: exit $rc, want 1: $out"
grep -q 'still lacks system dependencies' <<<"$out" || fail "$case: no FAIL line: $out"

case="usage"
setup usage
for args in "" "install" "--cache" "--cache $s/c install" "remove foo"; do
    # shellcheck disable=SC2086 # the words are the arguments
    run $args
    [ "$rc" -eq 2 ] || fail "$case: '$args': exit $rc, want 2: $out"
done
[ ! -s "$s/calls" ] || fail "$case: ran something: $(calls)"

# Sourced, as by desktop-deb-lifecycle.sh: nothing runs, apt's output stays
# in the log, and a failing update stays a failure (apt_update_fatal=1).
case="sourced"
setup sourced
for n in 1 2 3; do plan "update.$n" 100 "$fetch_err"; done
rc=0
out=$(STUB=$s PATH="$s/bin:$PATH" bash -c 'set -euo pipefail; . "$1"; apt_retry "$2/apt.log" apt_update' _ "$script" "$s" 2>&1) || rc=$?
[ "$rc" -eq 100 ] || fail "$case: exit $rc, want 100: $out"
[ "$(grep -c 'update ' "$s/calls")" -eq 3 ] || fail "$case: want 3 updates: $(calls)"
grep -q 'Temporary failure resolving' "$s/apt.log" || fail "$case: the log lacks apt's output"
grep -q '^E: Failed' <<<"$out" && fail "$case: apt's output shown: $out"
# The install's retries cannot update (attempts 2 and 3): it never installs
# again on stale lists.
plan install.1 100 "$fetch_err"
plan update.4 100 "$fetch_err"
plan update.5 100 "$fetch_err"
rc=0
out=$(STUB=$s PATH="$s/bin:$PATH" bash -c 'set -euo pipefail; . "$1"; apt_retry "$2/apt.log" apt_get_install ./x.deb' _ "$script" "$s" 2>&1) || rc=$?
[ "$rc" -ne 0 ] || fail "$case: an install whose retry cannot update succeeded"
[ "$(grep -c 'install ' "$s/calls")" -eq 1 ] || fail "$case: installed again without the lists: $(calls)"

# An apt that ignores Error-Mode: an update that exits 0 but lost an index on
# every attempt still fails.
case="sourced, update exits 0"
setup sourced-zero
for n in 1 2 3; do plan "update.$n" 0 "W: Some index files failed to download. They have been ignored, or old ones used instead."; done
rc=0
out=$(STUB=$s PATH="$s/bin:$PATH" bash -c 'set -euo pipefail; . "$1"; apt_retry "$2/apt.log" apt_update' _ "$script" "$s" 2>&1) || rc=$?
[ "$rc" -eq 100 ] || fail "$case: exit $rc, want 100: $out"
[ "$(grep -c 'update ' "$s/calls")" -eq 3 ] || fail "$case: want 3 updates: $(calls)"

[ "$fails" -eq 0 ] || exit 1
echo "ci-apt-test: OK"
