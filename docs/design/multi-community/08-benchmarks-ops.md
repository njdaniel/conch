# 8. Benchmark and operational validation plan

Part of [multi-community-instances.md](../multi-community-instances.md).

**This is a plan only.** Nothing was run, and this document makes no density, cost or
capacity claim. Every figure in the result tables stays blank until a run on an approved,
isolated environment fills it.

## 8.1 Questions to answer

1. What does each extra community cost when idle and when active, as an independent instance
   (A) versus a cell (C)?
2. Does one process with N cells keep each community's latency inside the single-instance
   bound under a noisy neighbour?
3. What does a cell failure (corrupt DB, failed migration, panic in a handler) do to the
   others?
4. How long do per-community backup and restore take, and do they disturb peers?
5. How does LiveKit's cost split from conchd's?

## 8.2 Environment

The baseline matches #3016's common protocol:
- a disposable **2-vCPU / 4-GB** server, the same size as the current production droplet,
  on a separate approved account;
- the same OS image;
- one pinned LiveKit;
- clients on a separate machine.

Record:
- conchd commit and build flags;
- the LiveKit version;
- the kernel;
- SQLite settings (`cache_size`, `mmap_size`, WAL autocheckpoint);
- Go `GOMAXPROCS` and `GOMEMLIMIT`.

Each run starts from a seeded snapshot, so runs are repeatable.

## 8.3 Matrix

| Axis | Values |
| --- | --- |
| Communities | 1, 2, 6, 10 |
| Topology | **Ind.**: N standalone `conchd` (+ 1 shared LiveKit with per-instance keys, and a variant with N LiveKits at N = 2 and 6 only) · **Cons.**: one `conchd`, N cells, one LiveKit |
| Workload | **Idle** (members signed in, sockets open, no traffic) · **Chat** (per community: 20 members, 3 active posters at 1 msg/5 s, 1 upload/min, reactions, read marks) · **Voice** (per community: 1 room, 5 participants, 1 speaker at a time, PTT) · **Stream** (1 screen share at 1080p/30 + 4 viewers in one community) · **Mixed** (all communities chat, two in voice, one streaming) |
| Data size | small (10k messages per community) and large (1M messages in one community, the others small) |

The workload generator reuses `e2e/internal` clients and the `e2e/voice` LiveKit harness.
It writes no new tool dependency, and it is scripted so that it can be rerun.

## 8.4 Measurements

| Metric | How | Split |
| --- | --- | --- |
| CPU (idle, active) | `pidstat` per process, 1 s, 10 min steady state | conchd vs LiveKit |
| RSS and Go heap | `/proc/<pid>/status`, `runtime/metrics` via `--metrics-listen` | conchd vs LiveKit |
| Open files and goroutines | `/proc/<pid>/fd`, metrics | per cell if C |
| Storage | `du` of each data dir, WAL size, after 24 h mixed | per community |
| DB performance | p50/p95/p99 of post-to-ack, search, history page; WAL checkpoint pauses | per community |
| Connections | sockets per community, per process | — |
| Throughput and latency | messages/s accepted; post → fan-out to other clients p95 | per community |
| Voice and stream | LiveKit CPU, egress Mbit/s, packet loss and jitter reported by clients | LiveKit only |
| Upgrade time | binary swap → ready, N cells migrating | per cell |
| Backup and restore | wall time, peer p95 latency during it | per community |

## 8.5 Experiments

| ID | Experiment | Pass signal (set before running) |
| --- | --- | --- |
| B-1 | Idle cost per extra community, Ind. vs Cons., N = 1, 2, 6, 10 | the curve recorded; no pass/fail |
| B-2 | Mixed load, Ind. vs Cons. | Cons. p95 per community ≤ Ind. p95 + an agreed margin |
| B-3 | **Noisy neighbour.** One community floods (100 msgs/s, uploads at quota, join storm) while the others run Chat | the others' p95 within the B-2 margin; the flooder is limited by its own quota |
| B-4 | **Failure isolation.** Corrupt one cell's DB; fail one migration; panic in one handler; fill one community's disk quota | the other cells keep serving; the failed one is `quarantined` with a clear log; a handler panic is recovered per request as today |
| B-5 | Process crash, with all cells | restart time for N = 10; repair pass clean |
| B-6 | Per-community backup and restore during Mixed | other communities' p95 within margin; restore time recorded |
| B-7 | Reconnect storm: restart conchd with N × 20 clients | time until all are reconnected; no cross-community frames (I-6 markers) |
| B-8 | Voice in all 10 communities at once (one room each) | LiveKit CPU and egress recorded; conchd share separated |
| B-9 | 24 h soak, Mixed | RSS stable; no growth per cell |

Margins and quotas are proposed after the first runs, never before. Cloud economics
(packing many idle cells, hibernation, pricing) is a separate question for Cloud #16 and
#78. They can reuse B-1, B-5 and B-7 at their scales.

## 8.6 Operational validation (before any real migration)

1. **In-place enable and disable rehearsal** (§7.1) on a copy of a real backup, in the
   approved environment: enable, use, disable, verify.
2. **Import rehearsal** of two real backups (copies) into a populated instance: claims by
   test accounts, colliding names, agents re-admitted. Run the I-21 checks.
3. **Restore rehearsal** of one community while others are active (I-20, B-6).
4. **Old-client check:** the current desktop, browser, CLI and conch-voice against a multi
   instance (I-25, §6.4).
5. A **runbook** in `ops/` before the first production use, written as part of the
   migration issue.

## 8.7 Operations: quotas, monitoring, retention

- **Quotas** per community: members, storage, uploads per hour, voice rooms, publishers. All
  are unset (unlimited) by default in self-host and set by the instance admin. Their values
  come from §8 results.
- **Metrics:** every existing series gains a `community` label holding the opaque id, never
  the name (T19). A per-cell health gauge (`active`, `quarantined`, `restoring`). Per-cell
  DB size and WAL size.
- **Health:** `/healthz` stays process-level. An instance-admin route reports per-cell
  health.
- **Retention:** there is no retention job today (§1.9). Any future retention policy is per
  community.
- **Dedicated isolation:** any community can be exported to its own instance (§7.3), or given
  its own LiveKit (§5.1). That is the escape hatch for a community that needs more than
  app-level isolation.
