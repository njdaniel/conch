# Multi-community benchmark harness

Issues #3206 (the P1 spike) and #3282 (this port). Design:
`docs/design/multi-community/08-benchmarks-ops.md` (the benchmarks) and
`10-p2-cells.md` part E (the quiet-host protocol).

It compares two setups under the same load and the same cgroup limits:

- **A**: N standalone `conchd serve` processes.
- **C**: one `e2e/internal/cellhostd` with N cells, the production cell host
  (`internal/cellhost`) over a single loopback listener, cells at
  `/c/<slug>/`. `cellhostd` is test-only (decision Q1): `conchd` has no flag
  for it and does not import it.

Setup C signs in through each cell's own `POST /c/<slug>/v1/login`. `cellhostd --admission on|off` (default `off`) sets per-cell admission
(#3285); `off` hands requests straight to the cells, for the B-3 comparison.
The hash-pool share flags (#3284) are wired in `cellhostd` and `target.go`
when that merges (see the TODOs).

## Files

| File | What it is |
| --- | --- |
| `main.go` | `bench run`, `bench smoke`, `bench summarize` |
| `mix.go` | the scenarios: idle, chat, mixed, noisy |
| `workload.go` | the driver, seeding, fan-out counting |
| `target.go` | setups A and C (process start, seeding, sign-in) |
| `limits.go` | the cgroup limits (systemd user slice) |
| `quiet.go` | the quiet-host protocol |
| `stats.go` | recorder, result JSON, `summary.md` |
| `run.sh` | the B-1, B-3, B-10, B-11 matrix |
| `benchwire/` | the one admin route `cellhostd` serves the driver |

## Smoke check (any machine)

```
go run ./e2e/bench smoke --out /tmp/bench-smoke --duration 15s
```

It builds `conchd` and `cellhostd`, runs both setups at N = 2 and writes the
JSON and `summary.md` (fan-out delivery counted). **Smoke numbers are not
results**: the machine is shared and loaded. `--no-limits` skips the droplet's
cgroup limits where `systemd-run` is not available.

## The real run, in the VM

Only in the approved environment: a local VM sized like the droplet
(2 vCPU, 4 GB), never the production droplet (#3206).

1. In the VM: Go (the version in `go.mod`), `systemd-run` with user slices,
   this repository at the commit under test.
2. Give the harness a way to read the **host's** load. The quiet-host rule is
   about the machine that hosts the VM, which the VM cannot see, so the
   sampler runs outside the VM. Set `HOST_LOAD_CMD` to a command that, run
   from inside the VM, prints the host's 1-minute load average (a number or a
   `/proc/loadavg` line), for example a command that reads the host's
   `/proc/loadavg` over ssh. Its text is never written to a result.
3. Run:

```
HOST_LOAD_CMD='...' e2e/bench/run.sh --out bench-results/b3 --only b1,b3
```

`run.sh` builds the binaries, records the environment (commit, kernel, CPU,
memory, `GOMAXPROCS`, `GOMEMLIMIT`, the SQLite pragmas, host and VM load) in
each result, and runs the matrix: B-1 at N = 1, 2, 6, 10 and B-3 at N = 10.
Durations and limits are set by `--duration`, `BOX_CPU`, `BOX_MEM`, and so on
(see the header of `run.sh`).

## The quiet-host protocol

As decided (Q3), and enforced by `quiet.go` and `run.sh`:

1. Before each run the host's 1-minute load is **below 1.0**, or the run does
   not start (`run.sh` waits and asks again, up to `QUIET_WAIT` seconds).
2. During the whole run, from the gate to the end of the load, host load is
   sampled **every 15 s**, with the VM's own load beside it. Every sample is in
   the result (`quiet.samples`).
3. A run is **void** if host load goes **over 2.0** at any sample, or a sample
   cannot be read (the rule fails closed). A void run is cut short, written
   with `quiet.void: true`, never counted, and repeated.
4. **3 runs per setup** (`--runs`), and `summary.md` reports each community's
   fan-out p95 as the median of the valid runs. A group with fewer than three
   valid runs says so.

`bench` exits 3 for a void run and 4 for a host that was not quiet; `run.sh`
repeats both. `--no-quiet-host` runs once and marks the results as not
enforced, which cannot be counted for #3290.

## Not covered

`--voice` (LiveKit in Docker) is unchanged from the spike and stays
unverified. B-10's router overhead is P3's. Uploads, reactions, read marks and
screen share are not driven.
