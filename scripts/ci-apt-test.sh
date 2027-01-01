#!/usr/bin/env bash
# Test for scripts/ci-apt.sh (issue #2342): the retry rules, the cache options,
# the check of a restored cache against the signed index and the Playwright
# dependency list, with stub apt-get, apt-cache, sudo, sleep and npx on PATH.
# It needs no root, no network and no apt. Each stub records its calls;
# apt-get and npx answer from a plan: plan/<subcommand>.<n> is the n-th call's
# exit status (first line) and output (the rest), and a call without one
# succeeds. apt-cache show <spec> prints index/<spec>, the index record, or
# fails as apt-cache does for a package it does not know. `make check` runs it
# (invisible-check).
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
# What the install would take from the cache.
if [ "$sub" = install ] && [ -d "$STUB/cache" ]; then
    ls "$STUB/cache" >"$STUB/at-install"
fi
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
    cat >"$s/bin/apt-cache" <<'EOF'
#!/usr/bin/env bash
echo "apt-cache $*" >>"$STUB/calls"
for spec; do :; done
if [ -f "$STUB/index/$spec" ]; then cat "$STUB/index/$spec"; exit 0; fi
echo "E: No packages found" >&2
exit 100
EOF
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
mkdir -p "$s/index"
printf 'Package: old\nArchitecture: amd64\nVersion: 1.0\nSHA256: %s\n' "$(sha256sum <"$s/cache/old_1.0_amd64.deb" | cut -d' ' -f1)" >"$s/index/old:amd64=1.0"
run --cache "$s/cache" install dpkg-dev
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
for c in update install autoclean; do
    grep "DEBIAN_FRONTEND=noninteractive $c 1:" "$s/calls" | grep -qF -- "-o Dir::Cache::Archives=$s/cache -o APT::Keep-Downloaded-Packages=true -o APT::Sandbox::User=root" ||
        fail "$case: $c without the cache options: $(cat "$s/calls")"
done
[ ! -e "$s/cache/partial" ] || fail "$case: partial/ left in the cache"
grep -q "ci-apt: 1 cached .debs in $s/cache" <<<"$out" || fail "$case: no cache count: $out"
grep -q 'ci-apt: 1 .debs to cache' <<<"$out" || fail "$case: no final count: $out"

# A restored cache (#2342 review): apt checks only the size of a .deb already
# in its cache, so ci-apt.sh checks each against the signed index's SHA-256,
# after the update and before the install. index_record <file> <name> <version>
# <arch> [sha256]: the index's record of that package, with the file's own
# SHA-256 unless one is given.
index_record() {
    local spec=$2:$4 sum=${5:-$(sha256sum <"$1" | cut -d' ' -f1)}
    [ "$4" != all ] || spec=$2
    mkdir -p "$s/index"
    {
        # Another architecture's record of the same version comes first: it
        # must not count.
        printf 'Package: %s\nArchitecture: i386\nVersion: %s\nSHA256: %s\n\n' "$2" "$3" "$(printf x | sha256sum | cut -d' ' -f1)"
        printf 'Package: %s\nArchitecture: %s\nVersion: %s\nFilename: pool/x.deb\nSHA256: %s\n' "$2" "$4" "$3" "$sum"
    } >"$s/index/$spec=$3"
}

# restored_cache: $s/cache as a restored cache: a good .deb (an epoch, %-quoted
# in the name, as apt names it), a good "all" one, a tampered one (the size
# the index gives, other bytes), one the index does not name, a stray file, a
# symlink to a good file and a leftover partial download.
restored_cache() {
    local c=$s/cache
    mkdir -p "$c/partial"
    printf 'good deb\n' >"$c/libgood1_1%3a2.0-1ubuntu1_amd64.deb"
    index_record "$c/libgood1_1%3a2.0-1ubuntu1_amd64.deb" libgood1 1:2.0-1ubuntu1 amd64
    printf 'fonts\n' >"$c/fonts-good_1.0_all.deb"
    index_record "$c/fonts-good_1.0_all.deb" fonts-good 1.0 all
    printf 'real one\n' >"$s/real.deb"
    printf 'evil one\n' >"$c/libbad0_3.1_amd64.deb"
    index_record "$c/libbad0_3.1_amd64.deb" libbad0 3.1 amd64 "$(sha256sum <"$s/real.deb" | cut -d' ' -f1)"
    printf 'stale\n' >"$c/libgone2_0.9_amd64.deb"
    printf 'what\n' >"$c/notes.txt"
    ln -s "libgood1_1%3a2.0-1ubuntu1_amd64.deb" "$c/liblink1_1.0_amd64.deb"
    index_record "$c/libgood1_1%3a2.0-1ubuntu1_amd64.deb" liblink1 1.0 amd64
    printf 'half\n' >"$c/partial/libbad0_3.1_amd64.deb"
}

case="restored cache: a tampered .deb is deleted before the install"
setup verify
restored_cache
run --cache "$s/cache" install libbad0 libgood1
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
want_at_install=$(printf '%s\n' fonts-good_1.0_all.deb 'libgood1_1%3a2.0-1ubuntu1_amd64.deb' partial)
[ "$(cat "$s/at-install" 2>/dev/null)" = "$want_at_install" ] || fail "$case: the cache at the install:
$(cat "$s/at-install" 2>/dev/null)
want:
$want_at_install"
[ -e "$s/cache/libgood1_1%3a2.0-1ubuntu1_amd64.deb" ] || fail "$case: the good .deb was deleted"
[ -e "$s/cache/fonts-good_1.0_all.deb" ] || fail "$case: the good all .deb was deleted"
[ ! -e "$s/cache/libbad0_3.1_amd64.deb" ] || fail "$case: the tampered .deb was kept"
[ ! -e "$s/cache/libgone2_0.9_amd64.deb" ] || fail "$case: the .deb the index does not name was kept"
[ ! -e "$s/cache/notes.txt" ] || fail "$case: the stray file was kept"
[ ! -L "$s/cache/liblink1_1.0_amd64.deb" ] || fail "$case: the symlink was kept"
grep -q 'libbad0_3.1_amd64.deb does not match the SHA-256 in the signed index' <<<"$out" || fail "$case: no warning: $out"
grep -q '2 .debs match the signed index, 4 other entries deleted (1 mismatched)' <<<"$out" || fail "$case: no summary: $out"
# The check runs after the update (current, verified indexes), before the install.
order=$(grep -nE '^apt-get .* (update|install) 1:|^apt-cache ' "$s/calls" | sed -E 's/^([0-9]+):(apt-get|apt-cache).*(update|install) 1:.*/\2 \3/; s/^([0-9]+):apt-cache.*/apt-cache/' | uniq | tr '\n' ' ')
[ "$order" = "apt-get update apt-cache apt-get install " ] || fail "$case: order: $order"
grep -qF 'apt-cache show -- libgood1:amd64=1:2.0-1ubuntu1' "$s/calls" || fail "$case: the epoch was not unquoted: $(calls)"
grep -qF 'apt-cache show -- fonts-good=1.0' "$s/calls" || fail "$case: an all package looked up with an arch: $(calls)"

case="restored cache, CI_APT_STRICT=1: a mismatch fails before the install"
setup verify-strict
restored_cache
rc=0
out=$(cd "$s/proj" && CI_APT_STRICT=1 STUB=$s RUNNER_TEMP=$s/tmp PATH="$s/bin:$PATH" "$script" --cache "$s/cache" install libbad0 2>&1) || rc=$?
[ "$rc" -eq 1 ] || fail "$case: exit $rc, want 1: $out"
grep -q 'install 1:' "$s/calls" && fail "$case: installed: $(calls)"
[ ! -e "$s/cache/libbad0_3.1_amd64.deb" ] || fail "$case: the tampered .deb was kept"
grep -q 'CI_APT_STRICT=1: nothing is installed' <<<"$out" || fail "$case: no FAIL line: $out"

case="restored cache, CI_APT_STRICT=1: no mismatch, the install runs"
setup verify-strict-ok
mkdir -p "$s/cache"
printf 'good deb\n' >"$s/cache/libgood1_2.0_amd64.deb"
index_record "$s/cache/libgood1_2.0_amd64.deb" libgood1 2.0 amd64
printf 'stale\n' >"$s/cache/libgone2_0.9_amd64.deb"
rc=0
out=$(cd "$s/proj" && CI_APT_STRICT=1 STUB=$s RUNNER_TEMP=$s/tmp PATH="$s/bin:$PATH" "$script" --cache "$s/cache" install libgood1 2>&1) || rc=$?
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
[ "$(cat "$s/at-install" 2>/dev/null)" = "$(printf '%s\n' libgood1_2.0_amd64.deb partial)" ] || fail "$case: the cache at the install: $(cat "$s/at-install" 2>/dev/null)"

# Ubuntu 26.04 (#3705): apt names a cached .deb of the amd64v3 variant
# ..._amd64v3.deb, and its index record says Architecture: amd64. Each row:
# file, the version, the SHA-256 the index gives for name:amd64 ("own" is the
# file's, "other" is not, "both" is two records with the file's second, "none"
# is no record) and whether the file is kept.
case="restored cache: architecture variants"
setup verify-variant
mkdir -p "$s/cache" "$s/index"
variants='libgood1_1%3a2.0-1_amd64v3.deb 1:2.0-1 own keep
libplain1_1.0_amd64.deb 1.0 own keep
libtwo1_1.0_amd64v3.deb 1.0 both keep
libbad0_3.1_amd64v3.deb 3.1 other delete
libgone2_0.9_amd64v3.deb 0.9 none delete
libnext1_1.0_amd64v4.deb 1.0 own delete
libodd1_1.0_amd64v33.deb 1.0 own delete
libarm1_1.0_arm64v3.deb 1.0 own delete'
other=$(printf 'other bytes\n' | sha256sum | cut -d' ' -f1)
while read -r file version sum _; do
    f=$s/cache/$file name=${file%%_*}
    printf '%s\n' "$file" >"$f"
    case $sum in
    own) index_record "$f" "$name" "$version" amd64 ;;
    other) index_record "$f" "$name" "$version" amd64 "$other" ;;
    both)
        index_record "$f" "$name" "$version" amd64 "$other"
        printf '\nPackage: %s\nArchitecture: amd64\nVersion: %s\nSHA256: %s\nArchitecture-Variant: amd64v3\n' \
            "$name" "$version" "$(sha256sum <"$f" | cut -d' ' -f1)" >>"$s/index/$name:amd64=$version"
        ;;
    esac
done <<<"$variants"
run --cache "$s/cache" install libgood1
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
while read -r file _ _ want; do
    got=delete
    if grep -qxF -- "$file" "$s/at-install"; then got=keep; fi
    [ "$got" = "$want" ] || fail "$case: $file at the install: $got, want $want"
done <<<"$variants"
grep -q '3 .debs match the signed index, 5 other entries deleted (1 mismatched)' <<<"$out" || fail "$case: no summary: $out"
grep -q 'libbad0_3.1_amd64v3.deb does not match the SHA-256 in the signed index' <<<"$out" || fail "$case: no warning: $out"

case="playwright-deps: some missing"
setup pw-missing
plan npx.1 1 "npm warn exec something" "Missing system dependencies (2):" "  libavif16" "  libwoff1"
run playwright-deps chromium firefox
[ "$rc" -eq 0 ] || fail "$case: exit $rc: $out"
want_calls \
    "apt-get DEBIAN_FRONTEND=noninteractive update 1: update -q" \
    "npx 1: playwright install-deps --dry-run chromium firefox (in proj)" \
    "apt-get DEBIAN_FRONTEND=noninteractive install 1: install -y -q --no-install-recommends -- libavif16 libwoff1" \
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
