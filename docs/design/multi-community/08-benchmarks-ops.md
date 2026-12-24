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
| B-3 | **Noisy neighbour.** One community floods (100 msgs/s, uploads at quota, join storm) while the others run Chat | the others' p95 within the B-2 margin; the flooder is limited by its own quota. **Revision 5:** P1's run failed it in all nine quiet communities, on a shared desktop host (below) |
| B-4 | **Failure isolation.** Corrupt one cell's DB; fail one migration; panic in one handler; fill one community's disk quota | the other cells keep serving; the failed one is `quarantined` with a clear log; a handler panic is recovered per request as today |
| B-5 | Process crash, with all cells | restart time for N = 10; repair pass clean |
| B-6 | Per-community backup and restore during Mixed | other communities' p95 within margin; restore time recorded |
| B-7 | Reconnect storm: restart conchd with N × 20 clients | time until all are reconnected; no cross-community frames (I-6 markers) |
| B-8 | Voice in all 10 communities at once (one room each) | LiveKit CPU and egress recorded; conchd share separated |
| B-9 | 24 h soak, Mixed | RSS stable; no growth per cell |
| B-10 | **Identity plane on the auth hot path** (T-S3): all communities under Mixed, with credential renewal and session writes landing on `instance.db`; plus per-request router and identity overhead against a single-mode baseline | `instance.db` write p99 and the added per-request latency recorded against the provisional margin |
| B-11 | **A versus C at N = 10, under the real limits** (T-S7): 10 × `conchd@` with today's unit settings, both production class (no cgroup limits) and staging class (`MemoryMax=512M`, `CPUQuota=50%`), against one C process with and without one `MemoryMax`. LiveKit and conchd in one cgroup versus separate ones | idle and Mixed CPU, RSS, p95 and failure behaviour side by side. **This is the measurement that can change D0** |
| B-12 | **Upgrade downtime** (T-S7): per-cell startup and migration time at N = 10 with one 1M-message cell, and with one cell failing its migration | total time to ready; peers serve while the failed cell is quarantined |

**Provisional margins are set before any run** (revision 2; T-S7 noted that revision 1
contradicted itself on this). They are:
- **B-2, B-3, B-6:** a community's p95 post-to-fan-out latency under C may exceed its
  single-instance p95 by at most 25 % or 50 ms, whichever is larger;
- **B-10:** the identity plane adds at most 2 ms p95 per request;
- **B-12:** with 10 small cells and one 1M-message cell, the instance is ready within
  5 minutes.

The margins are revised only by a recorded decision, never quietly after the fact.

**Revision 5: B-3 in P1, and what P2 must add** (spike report §10.9, §10.11; decided by
Nick on #3017, 2026-12-23).
- **Result.** C failed B-3: every quiet community's fan-out p95 was above the margin, and
  `whoami` and sign-in slowed too. Every fan-out frame was still delivered. The margin is
  unchanged.
- **Cause.** In C the flood and the quiet communities share one Go runtime, its scheduler
  and GC, and the instance-plane work on every request; nothing limited the flooder to its
  own share. The instance sign-in has one Argon2id pool, which the flooder's sign-ins filled
  (`503 busy`).
- **Caveat.** The run was on a shared desktop host under heavy unrelated load, one run per
  configuration. Differences of a few milliseconds are not results.
- **P2 requirements:** **per-cell admission** (a request share and a CPU share per cell) and
  a **per-community share of the instance sign-in pool**.
- **P2's exit check:** B-3 rerun on a quiet host, against the margin above. The
  mechanisms and the quiet-host protocol (load below 1.0 before each run, sampled every
  15 s, void above 2.0 at any sample, 3 runs, median) are in
  [part 10](10-p2-cells.md), §10.3–§10.7. P2's B-3 excludes the identity plane's
  per-request work; a B-3 and B-10 rerun with the router is added to P3's gate
  (decision Q2, 10 §10.8).

Quotas, unlike margins, are derived from the results. Cloud economics (packing, hibernation,
pricing) is Cloud's question (Cloud #16, #78), and Cloud can reuse B-1, B-5, B-7 and B-11.

**SQLite resources per cell (T-S3).** Revision 1 left these unbounded. The P2 cells issue
sets:
- a per-cell connection-pool cap (`SetMaxOpenConns`, none today, `store.go:1664-1670`);
- an explicit `cache_size`;
- a reviewed `secure_delete` and WAL checkpoint policy, so N checkpoints do not compete
  unboundedly on one disk.

The benchmarks record the values used.

Provisional values (`store.DefaultCellOpenOptions`, the one place they live): `MaxOpenConns` 32,
`CacheSizeKiB` 8192, `WALAutocheckpointPages` 1000; `secure_delete(1)` stays on in every mode.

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
  *As built in P2 (#3287):* the host has one registry and one metrics endpoint
  (`cellhost.Host.MetricsHandler`, bound on loopback by the host's caller); the Go and process
  collectors are registered once. Each cell's series carry `community=<CellID>`. The host adds
  `conch_cell_state{community,state}` (one-hot over the lifecycle states `loading`, `active`,
  `quarantined`, `stopping`, `stopped`), `conch_cell_db_size_bytes` and
  `conch_cell_wal_size_bytes`, read at scrape time. A stopped cell's own series are dropped;
  its state and sizes stay. `restoring` arrives with restore (P4). Single mode is unchanged:
  no label, its own registry and listener. No cell serves `/metrics`.
- **Health:** `/healthz` stays process-level. An instance-admin route reports per-cell
  health.
- **Retention:** there is no retention job today (§1.9). Any future retention policy is per
  community.
- **Dedicated isolation:** any community can be exported to its own instance (§7.3), or given
  its own LiveKit (§5.1). That is the escape hatch for a community that needs more than
  app-level isolation.
