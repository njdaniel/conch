#!/usr/bin/env bash
# Multi-community P1 benchmark runner (issue #3206): B-1, B-3, B-10 and B-11
# from docs/design/multi-community/08-benchmarks-ops.md, setup A (N conchd)
# against setup C (cellsd: N spike cells behind the router), under the
# production droplet's limits.
#
# Run it ONLY on the approved environment: the local VM sized like the
# droplet (Nick, 2026-12-22, #3206). Never on the production droplet.
#
#   e2e/bench/run.sh [--out DIR] [--duration 10m] [--only b1,b3,b10,b11] [--voice]
#
# Environment overrides: BOX_CPU (200%), BOX_MEM (4G), the droplet's two
# vCPUs and 4 GB; STAGING_CPU (50%), STAGING_MEM (512M), B-11's staging
# class per conchd@ unit; C_MEMMAX (3G), B-11's "one MemoryMax" on the C
# process. It writes one JSON per run and summary.md into --out.
set -euo pipefail

out="bench-results/$(date -u +%Y%m%dT%H%M%SZ)"
duration="10m"
only="b1,b3,b10,b11"
voice=""
while [[ $# -gt 0 ]]; do
	case "$1" in
	--out) out="$2"; shift 2 ;;
	--duration) duration="$2"; shift 2 ;;
	--only) only="$2"; shift 2 ;;
	--voice) voice="--voice"; shift ;;
	*) echo "run.sh: unknown argument $1" >&2; exit 2 ;;
	esac
done
BOX_CPU="${BOX_CPU:-200%}"
BOX_MEM="${BOX_MEM:-4G}"
STAGING_CPU="${STAGING_CPU:-50%}"
STAGING_MEM="${STAGING_MEM:-512M}"
C_MEMMAX="${C_MEMMAX:-3G}"

repo="$(git rev-parse --show-toplevel)"
cd "$repo"
mkdir -p "$out"
bin="$(mktemp -d)"
trap 'rm -rf "$bin"' EXIT
go build -o "$bin/conchd" ./cmd/conchd
go build -o "$bin/cellsd" ./e2e/bench/cellsd
go build -o "$bin/bench" ./e2e/bench

# The environment, recorded in every result (§8.2).
envs=(
	--env "commit=$(git rev-parse HEAD)"
	--env "branch=$(git rev-parse --abbrev-ref HEAD)"
	--env "cpu_model=$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//')"
	--env "nproc=$(nproc)"
	--env "disk=$(df -h --output=source,fstype,size . | tail -1 | tr -s ' ')"
	--env "os=$(. /etc/os-release && echo "$PRETTY_NAME")"
	--env "environment=${BENCH_ENVIRONMENT:-local VM sized like the droplet; sharing the host disk and CPU}"
)
box=(--box-cpu "$BOX_CPU" --box-mem "$BOX_MEM")
common=(--conchd "$bin/conchd" --cellsd "$bin/cellsd" --out "$out" --duration "$duration" $voice "${envs[@]}")

run() { "$bin/bench" run "${common[@]}" "$@"; }
want() { [[ ",$only," == *",$1,"* ]]; }

if want b1; then
	# B-1: idle cost per extra community, N = 1, 2, 6, 10.
	for n in 1 2 6 10; do
		run --setup A --communities "$n" --scenario idle "${box[@]}" --label "b1-A-n$n"
		run --setup C --communities "$n" --scenario idle "${box[@]}" --label "b1-C-n$n"
	done
fi
if want b10; then
	# B-10: per-request router and identity overhead against single mode
	# (A at N = 1), then the identity plane under Mixed at N = 10.
	run --setup A --communities 1 --scenario chat "${box[@]}" --label "b10-A-n1"
	run --setup C --communities 1 --scenario chat "${box[@]}" --label "b10-C-n1"
	run --setup C --communities 10 --scenario mixed "${box[@]}" --label "b10-C-n10-mixed"
fi
if want b3; then
	# B-3: noisy neighbour, community c00 floods while the others chat.
	run --setup A --communities 10 --scenario noisy "${box[@]}" --label "b3-A-n10"
	run --setup C --communities 10 --scenario noisy "${box[@]}" --label "b3-C-n10"
fi
if want b11; then
	# B-11: A versus C at N = 10 under the real limits, idle and Mixed.
	for sc in idle mixed; do
		run --setup A --communities 10 --scenario "$sc" "${box[@]}" --label "b11-A-prod-$sc"
		run --setup A --communities 10 --scenario "$sc" "${box[@]}" --unit-cpu "$STAGING_CPU" --unit-mem "$STAGING_MEM" --label "b11-A-staging-$sc"
		run --setup C --communities 10 --scenario "$sc" "${box[@]}" --label "b11-C-free-$sc"
		run --setup C --communities 10 --scenario "$sc" "${box[@]}" --unit-mem "$C_MEMMAX" --label "b11-C-memmax-$sc"
	done
fi

"$bin/bench" summarize --out "$out/summary.md" "$out"/*.json
echo "run.sh: results in $out (summary: $out/summary.md)"
