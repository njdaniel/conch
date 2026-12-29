#!/usr/bin/env bash
# Test for scripts/livekit-pins-check.sh (issue #3412), on a throwaway
# repository: it passes when every pin agrees, and names file:line for a pin
# with another version, another digest or no digest.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
script=$PWD/scripts/livekit-pins-check.sh
fails=0
fail() { echo "livekit-pins-check-test: FAIL: $*"; fails=1; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

a=$(printf 'a%.0s' $(seq 64))
b=$(printf 'b%.0s' $(seq 64))
image=livekit/livekit-server
pin="$image:v2.0.1@sha256:$a"
kit=e2e/internal/lkit/kit.go
probe=e2e/sdkprobe/server.go
results=e2e/sdkprobe/README.md
old="$image:v1.13.7"
# shellcheck disable=SC2016 # Markdown's backticks
baseline=$(printf 'The baseline ran on `%s`.' "$old")

# fresh makes $tmp/repo a repository whose pins agree, with old pins where
# they are allowed.
fresh() {
    rm -rf "$tmp/repo"
    mkdir -p "$tmp"/repo/{e2e/internal/lkit,e2e/sdkprobe,ops/deploy,docs/design,docs/reviews,web/e2e}
    cd "$tmp/repo"
    git init -q
    printf 'const (\n\t// The pinned %s image.\n\tImage = "%s"\n)\n' "$image" "$pin" >"$kit"
    printf 'ExecStart=docker run \\\n  %s \\\n  --config x\n' "$pin" >ops/deploy/livekit.service
    printf 'Run it:\n\n  %s \\\n' "$pin" >docs/manual.md
    # shellcheck disable=SC2016 # Markdown's backticks
    printf 'The image (`%s:v2.0.1@sha256:...`), that is %s:v2.0.1.\n' "$image" "$image" >docs/deploy.md
    for f in docs/design/old.md docs/reviews/old.md CHANGELOG.md; do
        printf '%s:v1.0.0@sha256:%s\n' "$image" "$b" >"$f"
    done
    printf 'const image = "%s"\n' "$pin" >"$probe"
    printf '%s\n' "$baseline" >"$results"
    git add -A
}

# expect <exit status> <text the output must hold, or nothing> <what>
expect() {
    local want=$1 text=$2 what=$3 out rc=0
    git add -A
    out=$("$script" -C "$tmp/repo" 2>&1) || rc=$?
    [ "$rc" -eq "$want" ] || fail "$what: exit $rc, want $want: $out"
    case $out in *"$text"*) ;; *) fail "$what: output [$out] does not hold [$text]" ;; esac
}

fresh
expect 0 "every pin is $pin" "pins that agree"

fresh
printf 'const image = "%s@sha256:%s"\n' "$old" "$b" >"$probe"
expect 1 "$probe:1: $old@sha256:$b" "the baseline image pinned in probe code"

fresh
printf 'Run the probe with %s.\n' "$old" >>"$results"
expect 1 "$results:2: $old" "the baseline image used as a current instruction"

fresh
printf '%s Use %s:v2.0.0.\n' "$baseline" "$image" >"$results"
expect 1 "$results:1: $image:v2.0.0" "a stale image on the same line as the baseline"

fresh
printf '// %s\n' "$baseline" >"$probe"
expect 1 "$probe:1: $old" "the baseline sentence outside the results"

fresh
printf "const image = '%s:v2.0.0@sha256:%s';\n" "$image" "$a" >web/e2e/world.ts
expect 1 "web/e2e/world.ts:1: $image:v2.0.0" "another version"

fresh
printf "// x\nconst image = '%s:v2.0.1@sha256:%s';\n" "$image" "$b" >web/e2e/world.ts
expect 1 "web/e2e/world.ts:2: $image:v2.0.1@sha256:$b" "another digest"

fresh
printf "const image = '%s:latest';\n" "$image" >web/e2e/world.ts
expect 1 "web/e2e/world.ts:1: $image:latest" "a tag alone"

fresh
printf "const image = '%s@sha256:%s';\n" "$image" "$b" >web/e2e/world.ts
expect 1 "web/e2e/world.ts:1: $image@sha256:$b" "a digest alone"

fresh
# shellcheck disable=SC2016 # Markdown's backticks
printf 'The image (`%s:v2.0.0@sha256:...`).\n' "$image" >docs/deploy.md
expect 1 "docs/deploy.md:1: $image:v2.0.0" "another version in prose"

fresh
printf 'ExecStart=docker run livekit\n' >ops/deploy/livekit.service
expect 1 "ops/deploy/livekit.service: does not name" "the unit without a pin"

fresh
printf 'const Image = "%s:v2.0.1"\n' "$image" >"$kit"
expect 1 "no single Image" "no pin to compare with"

[ "$fails" -eq 0 ] || exit 1
echo "livekit-pins-check-test: ok"
