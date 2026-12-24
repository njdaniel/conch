#!/usr/bin/env bash
# Multi-community benchmark runner (issues #3206 and #3282): B-1, B-3, B-10
# and B-11 from docs/design/multi-community/08-benchmarks-ops.md, setup A
# (N conchd) against setup C (cellhostd: N cells of the production cell host,
# internal/cellhost), under the production droplet's limits.
#
# Run it ONLY on the approved environment: the local VM sized like the
# droplet (Nick, 2026-12-22, #3206). Never on the production droplet.
#
#   e2e/bench/run.sh [--out DIR] [--duration 10m] [--only b1,b3,b10,b11] [--voice]
#                    [--runs 3] [--no-quiet-host]
#
# The quiet-host protocol (10-p2-cells.md part E; decision Q3). The rule is
# about the load of the machine HOSTING this VM, which cannot be read from
# inside it, so the host's load is read by a command you give in
# HOST_LOAD_CMD, run outside the VM (for example over ssh) and printing the
# host's 1-minute load average (a number or a /proc/loadavg line). Each run:
#   - does not start until host load is below 1.0 (run.sh waits, up to
#     QUIET_WAIT seconds, 1800 by default);
#   - samples host load, and the VM's own beside it, every 15 s for the whole
#     run, into its result JSON ("quiet.samples");
#   - is VOID if host load goes over 2.0 at any sample, and is then repeated;
#     a void run is kept in --out, marked, and never counted.
# Every setup runs --runs times (3), and summary.md takes the median of the
# valid runs. With no HOST_LOAD_CMD the script refuses to run, unless
# --no-quiet-host is given, which marks every result as not counted.
#
# Exit status: 0 on success, 1 on a failure, 5 when the host never became
# quiet or runs kept going void.
#
# Environment overrides: BOX_CPU (200%), BOX_MEM (4G), the droplet's two
# vCPUs and 4 GB; STAGING_CPU (50%), STAGING_MEM (512M), B-11's staging
# class per conchd@ unit; C_MEMMAX (3G), B-11's "one MemoryMax" on the C
# process. It writes one JSON per run and summary.md into --out.
set -euo pipefail

out="bench-results/$(date -u +%Y%m%dT%H%M%SZ)"
duration="10m"
only="b1,b3,b10,b11"
voice=()
runs=3
quiet=1
while [[ $# -gt 0 ]]; do
	case "$1" in
	--out) out="$2"; shift 2 ;;
	--duration) duration="$2"; shift 2 ;;
	--only) only="$2"; shift 2 ;;
	--voice) voice=(--voice); shift ;;
	--runs) runs="$2"; shift 2 ;;
	--no-quiet-host) quiet=0; shift ;;
	*) echo "run.sh: unknown argument $1" >&2; exit 2 ;;
	esac
done
BOX_CPU="${BOX_CPU:-200%}"
BOX_MEM="${BOX_MEM:-4G}"
STAGING_CPU="${STAGING_CPU:-50%}"
STAGING_MEM="${STAGING_MEM:-512M}"
C_MEMMAX="${C_MEMMAX:-3G}"
QUIET_WAIT="${QUIET_WAIT:-1800}"
MAX_VOID="${MAX_VOID:-5}"
HOST_LOAD_CMD="${HOST_LOAD_CMD:-}"

if [[ "$quiet" == 1 && -z "$HOST_LOAD_CMD" ]]; then
	echo "run.sh: HOST_LOAD_CMD is not set. The quiet-host rule needs the HOST's load, read outside the VM; see the header of this script. Use --no-quiet-host for results that will not be counted." >&2
	exit 2
fi

repo="$(git rev-parse --show-toplevel)"
cd "$repo"
mkdir -p "$out"
bin="$(mktemp -d)"
trap 'rm -rf "$bin"' EXIT
go build -o "$bin/conchd" ./cmd/conchd
go build -o "$bin/cellhostd" ./e2e/internal/cellhostd
go build -o "$bin/bench" ./e2e/bench

# The environment, recorded in every result (§8.2).
envs=(
	--env "commit=$(git rev-parse HEAD)"
	--env "branch=$(git rev-parse --abbrev-ref HEAD)"
	--env "cpu_model=$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//')"
	--env "nproc=$(nproc)"
	--env "disk=$(df -h --output=source,fstype,size . | tail -1 | tr -s ' ')"
	--env "os=$(. /etc/os-release && echo "$PRETTY_NAME")"
	--env "gomaxprocs=${GOMAXPROCS:-unset}"
	--env "gomemlimit=${GOMEMLIMIT:-unset}"
	--env "environment=${BENCH_ENVIRONMENT:-local VM sized like the droplet; sharing the host disk and CPU}"
)
box=(--box-cpu "$BOX_CPU" --box-mem "$BOX_MEM")
common=(--conchd "$bin/conchd" --cellhostd "$bin/cellhostd" --out "$out" --duration "$duration" "${voice[@]}" "${envs[@]}")

# run LABEL ARGS...: one measured run, repeated $runs times; a void run (exit
# 3) or a host that is not quiet (exit 4) is waited out and repeated, and
# never counts toward the runs. Without the quiet-host rule a run is run once.
run() {
	local label="$1"
	shift
	if [[ "$quiet" == 0 ]]; then
		"$bin/bench" run "${common[@]}" "$@" --label "$label" || return $?
		return 0
	fi
	local n attempt rc waited
	for ((n = 1; n <= runs; n++)); do
		attempt=0
		waited=0
		while :; do
			rc=0
			"$bin/bench" run "${common[@]}" "$@" --quiet-host --group "$label" --run "$n" \
				--label "$label-r$n-a$attempt" || rc=$?
			case "$rc" in
			0) break ;;
			3) # void: kept in --out, marked, repeated
				attempt=$((attempt + 1))
				if ((attempt > MAX_VOID)); then echo "run.sh: $label run $n void $attempt times; giving up" >&2; exit 5; fi
				;;
			4) # the host is not quiet: nothing ran; wait and ask again
				if ((waited >= QUIET_WAIT)); then echo "run.sh: host not quiet after ${QUIET_WAIT}s; giving up" >&2; exit 5; fi
				sleep 60
				waited=$((waited + 60))
				;;
			*) return "$rc" ;;
			esac
		done
	done
}
want() { [[ ",$only," == *",$1,"* ]]; }

if want b1; then
	# B-1: idle cost per extra community, N = 1, 2, 6, 10.
	for n in 1 2 6 10; do
		run "b1-A-n$n" --setup A --communities "$n" --scenario idle "${box[@]}"
		run "b1-C-n$n" --setup C --communities "$n" --scenario idle "${box[@]}"
	done
fi
if want b10; then
	# B-10: per-request router and identity overhead against single mode
	# (A at N = 1), then the identity plane under Mixed at N = 10.
	run "b10-A-n1" --setup A --communities 1 --scenario chat "${box[@]}"
	run "b10-C-n1" --setup C --communities 1 --scenario chat "${box[@]}"
	run "b10-C-n10-mixed" --setup C --communities 10 --scenario mixed "${box[@]}"
fi
if want b3; then
	# B-3: noisy neighbour, community c00 floods while the others chat.
	run "b3-A-n10" --setup A --communities 10 --scenario noisy "${box[@]}"
	run "b3-C-n10" --setup C --communities 10 --scenario noisy "${box[@]}"
fi
if want b11; then
	# B-11: A versus C at N = 10 under the real limits, idle and Mixed.
	for sc in idle mixed; do
		run "b11-A-prod-$sc" --setup A --communities 10 --scenario "$sc" "${box[@]}"
		run "b11-A-staging-$sc" --setup A --communities 10 --scenario "$sc" "${box[@]}" --unit-cpu "$STAGING_CPU" --unit-mem "$STAGING_MEM"
		run "b11-C-free-$sc" --setup C --communities 10 --scenario "$sc" "${box[@]}"
		run "b11-C-memmax-$sc" --setup C --communities 10 --scenario "$sc" "${box[@]}" --unit-mem "$C_MEMMAX"
	done
fi

"$bin/bench" summarize --out "$out/summary.md" "$out"/*.json
echo "run.sh: results in $out (summary: $out/summary.md)"
