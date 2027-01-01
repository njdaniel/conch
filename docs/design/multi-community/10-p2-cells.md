# 10. P2 cells: the cell-host contract, per-cell admission and the fair-share rule

Part of [multi-community-instances.md](../multi-community-instances.md). Added
2026-12-23 by issue #3277 (epic #3017, phase P2), after the ADR-024 amendment of
2026-12-23 (PR #3262). **Facts as of:** `main` at `824d1231`.

**Status: design, being built.** Part B (admission) is built by #3285; §10.3.7 records how. Part C's primitive and the hash pools are built by #3284; §10.4.5 records how. #3301 folds admission onto that primitive. Every package, type and flag marked
*(proposed)* is a contract for the P2 issues that build it: #3279 (`Server.Run`,
`Config.Host`), #3281 (the cell host), #3283 (approvals per cell), #3284 (the
fair-share primitive and the hash pools), #3285 (admission), #3286 (the other
instance budgets), #3287 (metrics) and #3290 (the B-3 rerun). An issue that has to
depart from this document records the change here, with its reason, in the same PR.

**Why this part exists.** The P1 spike's C failed the noisy-neighbour benchmark B-3
(spike report §10.9; [08 §8.5](08-benchmarks-ops.md)). Nick decided on 2026-12-23
that P2 must include **per-cell admission** (a request share and a CPU share per
cell) and a **per-community share of the instance sign-in pool**, and that P2's exit
is B-3 rerun on a quiet host. The design named those requirements without a
mechanism. This part gives the mechanism, before any of the issues that use it.

**Out of scope:** code; ADR text (an ADR-024 change would go in its own ADR PR for
Nick); P3's router and identity plane; quotas set by instance admins (P4).

## 10.1 Single mode is unchanged

In single mode, `conchd` behaves exactly as it does today: every response, log line
and metric is byte-identical. `conchd` never builds a cell host in P2 (decision Q1),
so:

| Mechanism | In single mode |
| --- | --- |
| Cell host, dispatch, states (§10.2) | Absent. `conchd` calls `Server.Serve` as today. `cmd/conchd` imports nothing from `internal/cellhost`. |
| Admission (§10.3) | Absent. Admission lives in the host's dispatch and nowhere else. A host with **one** cell is a pass-through: no queuing and no refusal (#3285 pins this). |
| Fan-out bound (§10.3.6) | Inert. `Config.Host` is nil, so socket writers take no token. |
| Park on long waits (§10.3.3) | Inert. With no admission in the request context, `Park` runs the wait directly. |
| Fair share (§10.4) | Inert. With `Config.Host` nil each `Server` builds its own budgets as today. With one key the primitive gives exactly today's numbers: for the hash pools 2 running, 8 queued, 5 s, the same `errHashPoolBusy`, 429 and `Retry-After`. |
| `ShareKey` (§10.5) | Unused. No key is built. |
| Metrics label | Omitted, so `/metrics` output is unchanged (decision Q8, #3287). |

The `conchd` binary does gain code (the nil paths of `Config.Host`). "Byte-identical"
means what it serves and logs, which the existing suites pin unedited (#3279, #3284,
#3286 acceptance criteria).

## 10.2 A. The cell-host contract

### 10.2.1 What the host is, and is not

- `internal/cellhost` *(proposed)* runs N cells in one process. A cell is one
  `server.Server` over one community's store.
- It lives outside `internal/server` so it never needs `database/sql`, and the
  visibility guard of issue #116 (`TestMessageReadsStayInTheVisibilityFunction`)
  stays untouched (spike report §5 item 7).
- **It is test-only in P2** (decision Q1). Its only binary is
  `e2e/internal/cellhostd` (#3282). No production instance can enter multi mode early.
- **It is not a router.** It has no identity plane, reads no credential, header or
  body, and has no root default community. It maps `/c/<slug>/` to a cell's handler,
  and each cell authenticates its own credentials as today. The P3 router is a new
  component in front of it, not a growth of this dispatch. The rules of §10.2.4 are
  the whole of the dispatch.

### 10.2.2 Go API

```go
package cellhost // internal/cellhost (proposed)

// CellID is a community's opaque, stable id. It is never the slug, so a rename
// does not move a cell's share or its metrics series.
type CellID string

// CellSpec is one cell the host runs. Test-only configuration in P2.
type CellSpec struct {
	ID     CellID
	Slug   string        // the /c/<slug>/ segment; compared byte for byte
	Dir    string        // the cell's data directory (conch.db, files/); named by ID, never by Slug (07 §7.1)
	Config server.Config // per-cell settings; the host sets Config.Host
	// LegacyRooms (#3288) marks the default community's cell, the one fed
	// legacy-shaped rooms ("conch-" and the random part). It only selects
	// which room shapes the cell is fed and cannot bring a cell up: the cell
	// still passes the whole open.
	LegacyRooms bool
}

type Options struct {
	OpenConcurrency int              // cells opened at once; default 2
	StopTimeout     time.Duration    // drain limit for a stopping cell; default 10 s
	Admission       AdmissionOptions // §10.3; the zero value is the defaults
	FairShareDisabled bool           // #3284: every cell under one key (§10.4.5)
	Now             func() time.Time // nil = time.Now; tests use a fake clock
}

type AdmissionOptions struct {
	Disabled bool          // cellhostd --admission off: dispatch with no admission
	InFlight int           // B; 0 = 8 × GOMAXPROCS, at least 8 (§10.3.1)
	Queued   int           // host queue total; 0 = 2 × B
	MaxWait  time.Duration // 0 = 2 s
}

type State string

const (
	StateLoading     State = "loading"
	StateActive      State = "active"
	StateQuarantined State = "quarantined"
	StateStopping    State = "stopping"
	StateStopped     State = "stopped"
)

// Reason says why a cell is quarantined. It is logged and reported by Status,
// never sent to a client.
type Reason string

const (
	ReasonStoreOpen Reason = "store_open_failed" // store.Open: open, migrate or gate check (the wrapped error names which)
	ReasonStart     Reason = "start_failed"      // Server.Run failed before ready (config, private calls, translation)
	ReasonRehydrate Reason = "rehydrate_failed"  // Server.Run's approvals rehydrate (#3283; server.ErrRehydrate)
	ReasonRun       Reason = "run_failed"        // Server.Run returned an error after ready
)

type Status struct {
	ID     CellID
	Slug   string
	State  State
	Reason Reason // set only in StateQuarantined
	Since  time.Time
}

// New checks the specs (unique ids, unique slugs, non-empty dirs) and builds the
// host's shared services: the fair-share budgets of §10.4 and §10.6, the gzip
// workers, admission. It opens nothing.
func New(specs []CellSpec, opts Options) (*Host, error)

// Run opens every cell (at most OpenConcurrency at once), serves them until ctx
// ends, then stops every cell and returns once all are stopped. A cell that fails
// to open is quarantined; Run itself fails only on a host-level error.
func (h *Host) Run(ctx context.Context) error

// Handler is the dispatch of §10.2.4. cellhostd serves it on its loopback listener.
func (h *Host) Handler() http.Handler

// Start opens a stopped or quarantined cell again, through the whole sequence
// of §10.2.3. It is the only way out of quarantine. Its error is the open's.
func (h *Host) Start(ctx context.Context, id CellID) error

// Stop drains and stops one cell, leaving its peers serving.
func (h *Host) Stop(ctx context.Context, id CellID) error

// Status reports every cell, in spec order.
func (h *Host) Status() []Status
```

The host has `Run` and no `Serve`: it never binds a port. `cellhostd` binds a loopback
listener and serves `Handler()`, plus its own loopback-only `GET /cellhost/health`
over `Status()` (#3281, #3282).

**`server.Server`, as the host uses it** (#3279 builds `Run` and `Config.Host`):

```go
package server

// Serve is today's entry point, unchanged in order and behaviour: validate,
// reconcile private calls, Listen, rehydrate approvals, start every job, serve
// HTTP on its own listener, shut down on ctx. conchd calls only Serve.
func (s *Server) Serve(ctx context.Context) error

// Run is Serve without either listener: validate, start every background job,
// call ready once they are all running, then block until ctx ends and return
// after every job it started has stopped and every hijacked socket is closed.
// An error before ready means nothing is left running. The caller serves
// Handler() itself. Run also rehydrates approvals (after the jobs are prepared
// and before they start, so before ready) and closes the manager among the
// jobs' teardown, in Serve's own order (#3283). A rehydrate failure wraps
// server.ErrRehydrate. Serve keeps its own sequence; the two share the job
// helpers (prepareJobs, startJobs), not one another.
func (s *Server) Run(ctx context.Context, ready func()) error

// Handler is the cell's handler, with every middleware it has today.
func (s *Server) Handler() http.Handler

// Config.Host (proposed, internal/server/host.go): nil-able host services.
// Nil means today's per-server construction of every budget.
type HostServices struct {
	Key       fairshare.ShareKey       // this cell's key for cell-local work (§10.5)
	Passwords *HostPasswordPools       // #3284: the two shared hash pools
	Budgets   *HostBudgets             // #3286: MCP and avatar slots, redeem, recovery,
	                                   // setup, push wake, sockets, lockout, connlog
	GzWorkers chan struct{}            // #3279: one host semaphore of 2 (§10.6)
	FanOut    *FanOut                  // §10.3.6: this cell's fan-out tokens
	Metrics   *prometheus.Registry     // #3287: shared registry, community label
}
```

The `ready` callback is the one addition to #3279's `Run(ctx)`: the host needs to know
when a cell may be marked `active`, and a second method would split one lifecycle
into two. #3279 adopts this signature.

### 10.2.3 The open sequence and the state machine

A cell opens in this order, and only this order:

1. **open**, `store.Open(ctx, path)`, which also
2. **migrates** and
3. runs the **gate check** `CheckApprovalGateCoverage` (`store.Open` calls it).
   Since #3420 these are the first part of `server.PrepareStore`, the one function
   `conchd serve` and a cell's open share. It refuses a directory whose restore has not
   finished before anything is opened; then, once the store is open, it records the push
   key, runs `StartRestored`, sets the voice room prefix, and runs
   `StartModeWithKeepSignIn` and `StartPasskeys`. A failure is reason
   `store_open_failed`;
4. `server.New(cfg, st)` with `cfg.Host` set;
5. **rehydrate** approvals, inside `Run` (#3283): the cell's own manager, over its own
   store, notifying through its own `Config.Ntfy`; a failure is reason
   `rehydrate_failed`, with nothing armed. A deadline that is already overdue fires
   at once (its timer is clamped to zero), and catch-up posts the notifications a
   stopped server left undone, so an escalation and its ntfy posts can happen here,
   while the cell is still `loading`. Single mode is the same: `Serve` fires them
   before its listener accepts. No request can see the cell before step 7;
6. **jobs:** `Run(ctx, ready)` starts every job, then calls `ready`;
7. on `ready` the state becomes `active` and dispatch starts sending it requests.

No request reaches a cell before step 7, so approval timers are armed before the first
request, as `Serve` arms them before it accepts traffic today.

**Approval timers across stop and start (#3283, decision Q9).** A cell's approvals
manager belongs to its `Server` and runs once. `Stop(id)` cancels `Run`, which closes
that manager: the cell's timers stop and its peers' are untouched. `Start(id)` builds a
new `Server`, so a new manager, which rehydrates from the store exactly as a process
restart does today: a deadline that passed while the cell was stopped or quarantined
fires once, on that start, and a notification a dead process left undone is made by
the audit-based catch-up (approval-object.md §5.1). A quarantined cell has no manager,
so it arms no timer and sends no notification. Paused deadlines are P4's suspend.

```mermaid
stateDiagram-v2
  [*] --> loading: Run (initial open) / Start(id)
  loading --> active: ready called
  loading --> quarantined: store.Open fails (open, migrate, gate) / Run fails before ready
  active --> stopping: Stop(id) / host ctx ends / Run returns an error
  stopping --> stopped: Stop(id) or host shutdown, drained
  stopping --> quarantined: Run had returned an error (reason run_failed)
  quarantined --> loading: Start(id)
  stopped --> loading: Start(id)
  quarantined --> stopped: host shutdown
  stopped --> [*]
```

| From | To | When | What happens |
| --- | --- | --- | --- |
| (none) | `loading` | `Host.Run` opens the cell, or `Start(id)` | the sequence above begins |
| `loading` | `active` | `ready` is called | dispatch starts sending requests |
| `loading` | `quarantined` | any step 1–6 fails | whatever had opened is closed (store included); one log line with the cell id, the reason and the wrapped error |
| `active` | `stopping` | `Stop(id)`, the host's ctx ends, or `Run` returns an error | new requests get the refusal of §10.2.5 |
| `stopping` | `stopped` | new requests are refused; after `StopTimeout`, `Run`'s ctx is cancelled and `Run` returns (its sockets closed); the connections of the requests still in flight are cut off (#3420), so a slow client cannot hold the stop open; the cell reaches `stopped` **only when admission's in-flight count for it is 0** and the store is closed (decision Q17) | `Start(id)` is refused until then, so there are never two store handles on one cell and no old request's resolve can race the next start's rehydrated timers |
| `stopping` | `quarantined` | the stop began because `Run` returned an error | reason `run_failed`, logged as above |
| `quarantined` | `loading` | `Start(id)` | the full sequence again; **there is no other way out**, no override, flag or API that skips a step |
| `stopped` | `loading` | `Start(id)` | as above |
| `quarantined` | `stopped` | host shutdown | nothing is open, so nothing to drain |

`Stop(id)` on a `quarantined` or `stopped` cell does nothing. `Start(id)` on a `loading`,
`active` or `stopping` cell is an error and changes nothing. Transitions of one cell are
serialized; peers are never touched. A handler panic is recovered per request by
`net/http`, as today, and changes no state.

### 10.2.4 Dispatch

- A request whose escaped path starts with `/c/<slug>/`, where `<slug>` equals an
  `active` cell's slug byte for byte, goes to that cell. The host strips `/c/<slug>`
  from `URL.Path` and `URL.RawPath` (so the cell sees `/v1/...`, as in the spike) and
  calls the cell's `Handler()` through admission (§10.3).
- **Every other request** gets the refusal of §10.2.5: an unknown slug, a cell in any
  state but `active`, `/c/<slug>` with no trailing slash, `/c/`, a percent-encoded
  byte in the slug segment, and every path outside `/c/` (the P2 host has no root
  community).
- The host neither reads, sets nor strips `Conch-Community`. P2 has no router to set
  it, and under the amended Decision 9 a refusal given before a community was reached
  carries none. P3's router owns the header.

### 10.2.5 What a cell that is not active answers

The answers for an unknown slug and for a cell that is `loading`, `quarantined`,
`stopping` or `stopped` are **byte-identical**, so the host is no existence or health
oracle:

```
HTTP/1.1 404 Not Found
Content-Type: application/json
Permissions-Policy: <the deny-all value the cells send outside /app/>

{"code":"not_found","message":"not found"}
```

The body is `schema.Error{Code: "not_found", Message: "not found"}` encoded by
`json.Encoder` (with its trailing newline), the spike router's answer. There is no
`Retry-After` and no `Conch-Community`. Health is the operator's view only: `Status()`
and `cellhostd`'s loopback route.

An active cell can still be told apart from an unknown slug by an anonymous probe (the
cell answers 401). That is accepted for a test-only host. P3's router authenticates
before it resolves the slug (I-34), which closes it.

**Note for P3 (decision Q17).** A 503 `server_busy` and a CORS preflight also tell an
active cell from an unknown slug. P3's router must give its uniform 401/404 **before**
admission, and its 404 must byte-match a cell's own 404 in its headers too (request id,
security headers), not only in its body.

## 10.3 B. Per-cell admission

Admission is part of the host's dispatch. It has three parts: a **request share** over
a host in-flight budget, a **CPU share** by busy-time accounting, and a per-cell
**fan-out bound**. The request share is an instance of the fair-share pool of §10.4,
with the busy-time rank of §10.3.4 as its order.

**Stated plainly:** the Go scheduler and the GC stay shared, and admission cannot
isolate them. Go cannot account CPU per goroutine, so the CPU share is a proxy. If B-3
still fails on a quiet host with this in place, that is a finding for Nick before P3,
not a margin to move (ADR-024 amendment, Consequences; #3285).

### 10.3.1 Sizes and their source

| Parameter | Value | Source |
| --- | --- | --- |
| **B**, host in-flight budget | `8 × GOMAXPROCS`, at least 8. **16 on the droplet's 2 vCPU**; 32 on a 4-vCPU host | read once at `cellhost.New`; `cellhostd --inflight` overrides it for tests |
| Host queue total | `2 × B` | derived |
| **Per-cell queue bound** | `ceil(2B / A)`, at least 1 (A = active cells, §10.4.1) | derived; at N = 1 it is `2B` |
| Longest wait in the queue | 2 s, then refused | constant |
| Refusal `Retry-After` | 1 s | constant |
| Activity window W | 10 s | constant (§10.4.1) |

B is sized to keep both cores busy with requests that mostly wait on SQLite, while
bounding how many goroutines a flood can make runnable at once. The values are fixed
before #3290's runs. A change is recorded here with its reason, before a run, never
between runs to fit a result.

### 10.3.2 What counts as in flight

A request is **in flight** from the moment admission grants it a slot until its
handler returns, whatever it waits on meanwhile (SQLite, a hash-pool slot, an avatar
slot). The host acquires admission before the cell runs any code, and inner budgets
are always acquired after it, never before, so the lock order is admission → inner
budget and nothing can deadlock.

| Kind | Holds a slot |
| --- | --- |
| Ordinary REST and `/mcp` requests, including the admin door | for the whole request, response write included |
| **Upgraded sockets** (`/v0/ws`, `/v1/ws`, `/v2/ws`, `/v1/events/ws`, the person, voice and bot sockets) | **only during the handshake.** The host's `ResponseWriter` wrapper implements `http.Hijacker` (and `Unwrap` for `http.ResponseController`); the slot is released on the first successful `Hijack`. An open socket never counts against B. Its work is bounded by the fan-out bound (§10.3.6) and the per-credential socket cap. |
| **Uploads** (channel, DM, avatar, large `/mcp` bodies) | for the whole request, the body read included, under the deadlines below. An upload never borrows (§10.4.2), so a slow uploader holds at most its cell's share s, for at most its deadlines. |
| **Long reads** (history pages, search, audit exports, file downloads) | for the whole request, under the deadlines below; never borrows. |
| **The web client** (`GET /app/`, #3420) | until its response begins; then only a place of the web client's own limit (§10.3.8). Never borrows. |
| **Long waits**: MCP `await_decision` (up to 60 s) | **only while it reads state.** Between polls it parks (§10.3.3) and holds no slot. |
| Time waiting in the admission queue | never counted |

A route-table test in #3285 classifies every route as one of `request`, `upgrade` or
`long_wait`, and fails on a route that is not classified. The same table gives each
route a **time class**: *bounded* (ordinary requests) or *unbounded* (uploads, long
reads, and any route whose time depends on the client).

**Deadlines on a slot (decision Q15a).** Today `conchd`'s `http.Server` sets only
`ReadHeaderTimeout` (10 s, `server.go:575`), and only a large `/mcp` body gets a read
deadline (`mcpLargeRequestReadTimeout`, 2 minutes, `mcp_auth.go:251`). Nothing else
bounds how long a slow body or a slow reader can hold a slot. So when the host grants a
slot to a request that is not hijacked, it sets, through `http.ResponseController`:
- a **body read deadline** of 10 s, or the route's own if #3285's table gives a longer
  one (the large `/mcp` body keeps its 2 minutes);
- a **response write deadline** per route class, from #3285's table.

A request past either deadline fails on its connection, and its slot is released when
its handler returns. `cellhostd`'s `http.Server` keeps today's `ReadHeaderTimeout`.
Single mode is unchanged: `conchd` has no host and sets no new deadline.

**Uncharged work.** Admission charges only admitted requests and socket fan-out. It does
not charge unknown-slug 404s, instant refusals, TLS and HTTP parsing, background jobs or
the GC, and the host has no connection cap. That is acceptable for P2's loopback,
test-only host. **For P3:** the real listener needs a connection cap, and its design
states that the GC is shared and uncharged.

### 10.3.3 Park: long waits give their slot back

```go
// internal/server/host.go (proposed)
// Admission is what the host puts in a request's context. Nil in single mode.
type Admission interface {
	// Park releases the request's slot, runs wait, then queues for a slot
	// again under the same cell. It returns wait's error, ErrParkBusy when the
	// cell's queue is full or the 2 s wait passes on the way back, or ctx's error.
	Park(ctx context.Context, wait func(context.Context) error) error
}
```

- `pollDecision` (`internal/server/mcp.go`) wraps its `select` on the ticker in
  `Park`. With no `Admission` in the context it waits directly, as today.
- On `ErrParkBusy` it returns what it returns today when the wait times out: **the last
  state it actually read**, with `EffectiveTimeoutMS`. It never makes up a terminal or
  expired state. The agent polls again, as it would anyway. No new wire shape.
- **This is the one admission change inside the approval path.** The PR that adds it
  is labelled `approval-path` and carries the request → notify → resolve → audit E2E
  (CLAUDE.md rule 3), or the change is split into its own issue. That E2E's acceptance
  includes: an `await_decision` refused on its way back from `Park` answers the last
  state it read (pending), and a decision made meanwhile is seen by the next call.

### 10.3.4 The CPU share: busy-time accounting

Each cell *c* keeps, in the host:
- `holding_c`, the slots it holds now, and `t_c`, the time of its last update;
- `acc_c`, slot-nanoseconds since the last tick;
- `busy_c`, an EWMA of slots held on average.

**Integration.** On every acquire, release and tick:
`acc_c += holding_c × (now − t_c); t_c = now`. This is the exact integral of slots
held over time, with no per-request timers. Time a socket writer holds its cell's
fan-out token (§10.3.6) is added to `acc_c` the same way, so fan-out counts toward the
cell's CPU share.

**Tick.** Every 250 ms: `busy_c = α × busy_c + (1 − α) × acc_c / 250 ms`, then
`acc_c = 0`, with `α = 0.5^(250 ms / 2 s)` (a half-life of 2 s).

**Share.** `share_c = busy_c / Σ busy` over the active cells (0 when the sum is 0).
A cell is **over its CPU share** when `share_c > 1/A`.

**Rank.** The request pool's order (§10.4.2) ranks waiting cells by
`max(0, share_c − 1/A)`: every cell at or under 1/A ranks 0 and they go in round-robin
order; cells over it go after them, in ascending order of share, so **the cell with
the largest busy-time share over 1/N is admitted last**.

**The share binds the cap, not only the order (decision Q16).** A cell with
`share_c > 1/A` may **not borrow** above its share s while any other cell has been
active within W: its cap is s, whether or not anyone is waiting. Only when it is the
sole active cell may it borrow. This is what meets ADR-024 amendment item 3 (a CPU
share per cell): a flooder is held to s slots, not merely served last. #3285's
acceptance gets the test: a cell over its share holds at most s slots while another cell
is active.

Busy time is wall time with a slot, not CPU time: a request waiting on its cell's SQLite
writer or on a hash slot counts as busy. That overstates a cell whose requests wait on
its own work, which is the cell causing the load. It is the approximation, stated as
one.

### 10.3.5 Admission order and the refusal

The request share is the fair-share pool of §10.4 with T = B, the per-cell queue
bound above, a 2 s wait and the rank of §10.3.4. So:
- a request is admitted at once when a slot is free and its cell is under its cap
  (§10.4.2);
- otherwise it waits in its cell's FIFO queue;
- when a slot frees, it goes to the next waiting cell under its share, by rank and
  then round robin, and only after those to a cell borrowing above its share;
- the request is **refused** when its cell's queue is full, or after 2 s in it.

The refusal is the existing `server_busy` error (`schema.ErrorCodeServerBusy`), with
no new wire shape:

```
HTTP/1.1 503 Service Unavailable
Content-Type: application/json
Retry-After: 1

{"code":"server_busy","message":"the server is busy; retry shortly","retry_after_seconds":1}
```

The bytes are the same whichever cell is refused and whichever cell is flooding. The
refusal never names a community and carries no `Conch-Community`.

### 10.3.6 The fan-out bound

- A post's hub broadcast (the hub's non-blocking sends under its lock) runs inside
  the posting request, so it is already admitted and counted.
- The work outside any request is in each socket's own goroutine: taking a frame off
  the subscription channel, filtering it, encoding it and any store read to build it
  (events-socket roster rebuilds included).
- **Each cell has `max(1, GOMAXPROCS / 2)` fan-out tokens** (1 on the droplet), held
  in `HostServices.FanOut`. A socket goroutine holds one token for that work, from
  the frame leaving the channel until the connection's `Write` is called, and **not
  during the network write**, so a dead peer (bounded by `wsWriteTimeout`, 5 s)
  cannot pin a token.
- A flood's fan-out therefore queues inside its own cell. A writer that falls behind
  fills its subscription buffer, and the hub drops it as a slow consumer, as today;
  the client resumes with replay. That can now happen to the flooding cell's own
  members. The quiet cells' delivery must stay complete (#3290 counts it per cell).
- With `Config.Host` nil there are no tokens, and the writers are unchanged.

### 10.3.7 As built (#3285)

Admission is `internal/cellhost/admission.go` (the scheduler), `routeclass.go` (the
route-class table) and `dispatch.go` (the slot, its deadlines and the `Hijack`
release). It follows §10.3 and §10.4.2 with Q15 to Q17. Where the build departs from
the text above, or settles what it left open:

| Item | As built | Why |
| --- | --- | --- |
| Fan-out tokens | reached through the request's `server.Admission` (its `FanOut` method), not a `HostServices.FanOut` field | `HostServices` is one pointer every cell shares (#3279), and the tokens are per cell; the socket's context already names its cell's slot. With no admission in the context (single mode, a one-cell host, `--admission off`) no token is taken. |
| Sockets that take a token | `/v0/ws`, `/v1/ws`, `/v2/ws` (with its replay and the bot stream), `/v1/events/ws`, `/v1/events/person/ws` | the voice sockets (`/v1/voice/ws`, `/v1/voice/occupancy/ws`) take none: their frames are few, and the voice freeze (#2641) holds their code. Their handshakes are admitted like every socket's. |
| Token span | from the frame leaving the subscription (or the wake) to just before the connection's `Write`; under a host the v0–v2 frames are encoded into a buffer first, the same bytes `wsjson.Write` sends | so encoding counts and the network write does not |
| Route classes | `request/bounded`; `request/unbounded`, as upload, long read or, since #3420, the web client; `upgrade`; `long_wait` (`/mcp` only). `TestRouteClassTable` fails on any route without a row and any row without a route | |
| Slot deadlines (Q15a) | bounded: body 10 s, write 30 s; upload: body 2 min, write 3 min; long read: body 10 s, write 5 min; web client: body 10 s, write 60 s (§10.3.8); upgrade: body 10 s, write 10 s, both cleared at `Hijack`; `/mcp`: body 10 s (a large body keeps its own 2 min), write 4 min | each write deadline covers the class's own work: an upload's body, a long read's response, `await_decision`'s 60 s cap |
| Body deadline | set only on a request that has a body, and cleared when the body is read to its end, not when the handler returns | after the body, net/http's background read would meet the deadline and cancel the request's context, however long its legitimate work; a body left unread keeps it, so net/http's discard of the rest cannot hang on a trickling client |
| `/mcp` | unbounded: never borrows | a large body is read for up to 2 minutes |
| A host with one cell | builds no admission at all | the pass-through of §10.1, pinned by `TestAdmissionOneCellIdentical` |
| Arrival | the request joins its cell's FIFO and the grant of §10.4.2 runs at once | the arrival rule and the release rule are then one rule; a tier-2 borrower may borrow while another cell waits at its own cap, as tier 2 says |
| Refusal headers | the 503 also carries the deny-all `Permissions-Policy`, as the host's 404 does | |
| Activity | A counts slots held, waiters, and releases and refusals within W (refusals since #3301); fan-out tokens count toward busy time only | |
| Close handshake | `closeWS` gives the socket's fan-out token back before `conn.Close` | the close waits on the peer (up to about 25 s for a dead one); holding the token there would stall the cell's whole fan-out (security review of #3285) |
| The rule's copy | since #3301, one `fairshare.Pool` keyed by `fairshare.Community(<cell id>)`: admission adds a `fairshare.Policy` (the busy-time rank; `MayBorrow`, decision Q16; `Changed`, which follows each cell's held slots for its busy time) and asks unbounded routes with `fairshare.Request{NoBorrow: true}` (Q15b) | one copy of §10.4 for every budget, so admission and the hash pools cannot drift; `TestFairShareWorkedExamplesBothCallers` runs §10.4.3 and §10.4.4 against both. `Park` and the refusal are unchanged |
| Round robin | the pool's: the cell granted least recently, then the oldest head waiter (§10.4.5), in place of #3285's index ring | the same turns while cells keep waiting; one order for every pool |
| Activity | a refused request counts as activity for W, as in every pool (#3286 review) | a cell refused at its queue bound stays in A, so a flooder that keeps the host full is held to its share and the refused cell gets the next freed slot |
| Lock order | the pool's lock, then admission's (busy time, release functions); admission never holds its own while calling the pool | the policy runs under the pool's lock and reads busy time |

**Known gap, closed by #3420.** At A = 1 the share is s = B, so one cell alone could fill
all B slots with unbounded work (uploads, long reads), and a cell that then arrived was
refused 503 until those holders ended, up to 5 minutes. Now unbounded work holds at most
B − 1 slots across the host, whatever A is (§10.4.2). What is still open is in §10.3.8.

The refusal is `schema.ErrorCodeServerBusy`: no new wire shape. `Park`'s change to
`pollDecision` is the approval-path change of §10.3.3, with its E2E
`TestMCPAwaitDecisionParkFullChain`.

### 10.3.8 What the audit added (#3420)

An audit of the cell host found four weaknesses to close before P3 makes it reachable.
Two are below. The third, the start, is in §10.2.3; the fourth, operator setup and
recovery, is in §10.4.6.

**Slow readers with no account.** `GET /app/` was a long read, so 16 connections that
never read filled a 2-vCPU host for 5 minutes, with no account. Now:

| Item | As built | Why |
| --- | --- | --- |
| Class | the web client has a class of its own, unbounded | anyone may ask for it, and its time is the client's |
| Slot | given back at the response's first byte, as `Hijack` gives a socket's back | the work before it (route, file, compression) is charged; a network write is not work, as §10.3.6 says of fan-out |
| Its own limit | one `fairshare.Pool` of 2B places (32 on the droplet), 2B queued, a share per cell; a request takes a place before it asks for a slot and keeps it to its end | a flood of page loads refuses page loads, never the API |
| Write deadline | **60 s** for each file, from the grant of its slot | below |

The deadline is set by the slowest phone it must serve. Measured on the build of
2026-12-28, the first load is about 0.6 MB compressed (one script is 570 kB of it, the
styles 28 kB) and 2.3 MB plain, which is served when both gzip workers are busy. In 60 s
that needs **10 kB/s (80 kbit/s)** compressed and **38 kB/s (310 kbit/s)** plain. A
browser's "slow 3G" profile, 400 kbit/s, passes both. A file that does fail is asked for
again on a reload; one that arrived is cached for good, its name being its hash. The
other files fit a socket buffer, so a slow phone holds one place, for the script. If the
script grows past 1 MB compressed, look at the number again. A host with one cell has no
admission (above), so there `/app/` is served as `conchd` serves it.

**A trickled body and `Stop`.** With one cell, or with admission off, no deadline ends a
slow request, and with admission an upload's is minutes. So `Stop` cuts off the requests
still in flight after `StopTimeout`, once `Run` has returned: past read and write
deadlines on each connection, which the handler cannot move again. Q17 holds: the cell
is `stopped` only when those handlers have returned. A socket is closed by its own
server, as before. A request that was cut off ends in an abort, so its connection is
closed (HTTP/2: its stream alone is reset) and never carries another request, which could
be another community's.

**Known gaps, for P3's listener:**

- **`/app/`'s own limit can still be filled** by enough slow connections. Pages then
  answer 503 `server_busy`, for up to 60 s at a time; the API, sockets and apps are not
  affected. The remedy is the connection cap of §10.3.2, with a cap per address.
- **Bounded requests with a trickled body.** `POST /v1/login` and the other routes with
  no account hold a slot while the body is read, for up to 10 s, and bounded work may
  borrow. So B such connections hold every slot: under one slug while no other cell is
  active, or spread over several at any A. The same cap per address is the remedy, or
  reading a small body before the slot is asked for.
- **The write deadline ends with the handler**, before `net/http` flushes its last
  buffer, so a client that never reads can hold its connection, though no slot or place.

## 10.4 C. The fair-share rule

One primitive, `internal/fairshare` *(proposed, #3284)*, serves every instance budget
that has slots: the hash pools, the MCP and avatar slots, and admission. Rate budgets
(redeem, recovery, setup, push wake) use the same share rule on a host token bucket
(§10.6).

### 10.4.1 Share

- A key (§10.5) is **active** while it holds a slot, has a waiter, or released a slot
  in the last W = 10 s. The key asking always counts. A is the number of active keys,
  per pool.
- **The share** of key *k* is its instance quota if one is set (none in P2; P4),
  otherwise `s = ceil(T / A)`, where T is the pool's running slots.
- **The per-key queue bound** is `max(1, ceil(Q / A))`, where Q is the pool's host
  queue total. At A = 1 it is Q, today's figure. The host total never grows with the
  number of communities, the aggregate-limit rule of permissions-v2 04 §3.6: adding a
  community never adds quota.
- **When A rises,** waiters already queued above the new, smaller per-key bound are
  **not trimmed**: they stay until served or until their wait ends. Only new arrivals
  meet the new bound. So the total queued can briefly exceed Q, by at most the old
  bounds' difference, for at most one longest wait (decision Q17).

### 10.4.2 Grants

- **Cap.** While another key is waiting, key *k* may hold up to `s`. While nobody else
  is waiting, it may **borrow** up to `max(s, T − (A − 1))`, keeping one slot free for
  each other active key. So while two or more keys are active, no key holds every
  running slot (for T ≥ 2).
- **Who may borrow** (a slot above s). In the admission pool, only a request whose
  route is *bounded* (§10.3.2): uploads, long reads and other unbounded classes never
  borrow (decision Q15b). And a cell over its CPU share never borrows while another
  cell has been active within W (decision Q16, §10.3.4). The other pools (hash, MCP,
  avatar) hold slots for bounded work only, so this changes nothing there.
- **The last slot** (#3420). Requests that may not borrow because their route is
  unbounded hold at most T − 1 slots between them, whatever their keys (for T ≥ 2). A
  bounded request may pass an unbounded one of its own key that only this holds back, and
  takes the slot if it is free even when its key's queue is full. If the slot is taken, a
  full queue refuses it like any other.
- **Arrival.** Granted at once if a slot is free and the key holds less than its cap.
  Otherwise it queues in its key's FIFO if that queue is under its bound, and is
  refused at once if not.
- **Release.** The freed slot goes to the first eligible waiter, in two tiers:
  1. keys holding fewer than `s`;
  2. only if tier 1 is empty, keys holding fewer than their borrowing cap.
  Within a tier, keys are taken by the pool's rank (admission's busy-time rank; 0 for
  every other pool), then in round-robin order. This is deficit round robin with equal
  weights, quantum 1 and a cost of 1 per grant.
- **No preemption.** A borrowed slot is returned when its work ends (Argon2 cannot be
  stopped part way). The work is never cancelled.
- **No starvation.** A waiting key under its share is granted within A − 1 grants. A
  grant needs a slot to be released. Under Q15 every slot above s is held by bounded
  work, and every slot at all is held at most for its route's deadlines, so a waiting
  key under its share waits at most for A − 1 grants plus the shortest time any
  current holder can keep its slot: bounded work, or a borrower's deadline. No cell
  can pin slots beyond its own s with slow bodies.
- **Wait.** A waiter is refused after the pool's longest wait, or ends with its ctx.
  Either way its work has not run.
- **T = 1** (the avatar decoder). A single slot cannot be shared, so the "never every
  slot" rule cannot hold. Fairness is then turn order alone: each release goes to the
  next waiting key in round robin, and the per-key queue bound limits each key.

### 10.4.3 Worked example: the hash pool (2 running, 8 queued, 5 s)

One hash takes about 0.25 s at the production parameters (8 queued drain in about a
second, `password.go`).

| N (all active) | Share s | Cap while others wait / borrowing | Queue per community | A flooder gets | Another community's sign-in during the flood |
| --- | --- | --- | --- | --- | --- |
| **1** | 2 | 2 / 2 | 8 | 2 running, 8 queued, the rest 429 with `Retry-After`: **exactly today** | — |
| **2** | 1 | 1 / 1 | 4 | 1 running, 4 queued, the rest 429 | runs at once: the flooder can hold only one slot |
| **10** | 1 | 1 / 1 (`max(1, 2 − 9)`) | 1 | 1 running, 1 queued, the rest 429 | runs at once if a slot is free; otherwise it takes its own one queue place and gets a slot within at most 5 hash durations (all 10 waiting, 2 slots, round robin), about 1.25 s, inside the 5 s wait. **Never refused because of the flooder** |

At N = 10 at most two communities hash at once, so the memory bound of today (two
Argon2id hashes per pool) holds for the whole host.

### 10.4.4 Worked example: a budget of 32 at N = 10

The admission budget on a 4-vCPU host: T = 32, host queue 64, 2 s.

- Share `s = ceil(32 / 10) = 4`. The shares sum to 40, above 32, because they are
  rounded up. So the share is the line between tier 1 and tier 2, not a reservation:
  what every cell can hold at once is `floor(32 / 10) = 3`.
- Borrowing cap `max(4, 32 − 9) = 23`, for bounded requests of a cell within its CPU
  share. A flooding cell is over its CPU share (its busy share exceeds 1/10) while the
  others are active, so under Q16 it holds **at most 4**; a cell that merely had a
  burst, within its share, with nobody else waiting, may borrow up to 23 for bounded
  requests, and the 9 left free mean each quiet cell's next request runs at once.
- Queue per cell `ceil(64 / 10) = 7`. The flooder's 8th waiting request is refused at
  once with `503 server_busy`, `Retry-After: 1`; a waiter past 2 s is refused the
  same way.
- When the quiet cells do wait, every freed slot goes to a cell under 4 first, and of
  those the flooder, whose busy-time share is above 1/10, goes last.

On the droplet (B = 16) the same rule gives s = 2, a borrowing cap of 7 and a queue
of 4 per cell.

### 10.4.5 As built (#3284)

The primitive is `internal/fairshare` (`fairshare.go`), and the hash pools draw on it
through `HostServices` (`internal/server/host.go`, `password.go`). The worked examples
of §10.4.3 and §10.4.4 are pinned by `TestParams`; the N = 2 row end to end by
`internal/cellhost`'s `TestHashShareFloodCannotStarve` (alpha floods `/c/alpha/v1/login`;
bravo's sign-ins all succeed, alpha never holds both slots, bravo never waits for one).
Where the build departs from §10.4 and §10.5, or settles what they left open:

| Item | As built | Why |
| --- | --- | --- |
| The cell's key | `server.Config.ShareKey`, not a `HostServices.Key` field; the host sets `fairshare.Community(<cell id>)` | `HostServices` is one pointer every cell shares (#3279), as §10.3.7 found for the fan-out tokens. `Serve` and `Run` refuse a `Config.Host` with no key, and every pool refuses the zero key: fail closed, never run unshared |
| `HostServices` | one unexported field, `passwords`, holding the anonymous and authenticated host pools (2 running, 8 queued, 5 s each), built by `NewHostServices` | the fields stay unexported so only `internal/server` sets a budget's size (#3279); #3286 adds its budgets the same way |
| Single mode | `Config.Host` nil keeps today's `hashPool` code path itself (a channel of 2, a counter of 8), not the primitive at one key | "byte-identical" by construction: `password_test.go` runs unedited. A host with one cell uses the primitive, which at one key gives the same figures |
| Round robin | "the key granted least recently", then the oldest head waiter | the same order as an index ring when keys are fixed, and it needs no index upkeep when keys come and go |
| Keys | made on first use, forgotten once inactive (no slot, no waiter, no release within W) | a pool's memory follows its active keys; P3's keys need not be known in advance |
| `Options` | `Clock` (`Now` and `AfterFunc`) in place of `Now`; no `Quota` | the fake clock must fire the longest wait; quotas are P4's, and an `Options` field is added without changing any caller |
| Admission | draws on `fairshare.Pool` since #3301 (§10.3.7): the per-waiter borrow flag is `Request.NoBorrow`, and the busy-time rank, Q16's limit and the change hook are a `Policy` (`Rank` and `MayBorrow`, each given a `View` of A and of which keys are active, and `Changed`). `Options.Rank` stays for a pool with no policy. `fairshare.Params` gives the figures to both | #3285 kept its own copy while it was in review; two copies of one rule could drift |
| Cross-cell visibility | accepted | one community's members can infer another's sign-in load from added latency or a 429: any shared budget shows its pressure. The refusal itself is the same bytes whichever cell caused it, and never depends on whether an account exists (security review of #3284) |
| B-3 comparison | `cellhost.Options.FairShareDisabled` charges every cell to one key: one host pool with no share, as the spike ran | for #3290's with and without runs (`cellhostd`, #3282); the host totals, so the memory bound, hold either way |

### 10.4.6 As built (#3286)

The other instance budgets of §10.6 draw on the host through one more `HostServices`
field, `budgets` (`internal/server/host.go`), each under the cell's `Config.ShareKey`.
With `Config.Host` nil none of it is reached: each `Server` keeps today's code path
and figures, pinned by each budget's own tests, unedited, and by
`TestHostBudgetsNilInSingleMode`.

| Budget | Under a host | Keyed by |
| --- | --- | --- |
| Avatar decoder | one `fairshare.Pool`, T = 1, 8 queued, 5 s wait: turns in round robin by community | community |
| Large `/mcp` places | one `fairshare.Pool`, T = 2, no queue (`TryAcquire`), as today's refusal at once | community; the one-per-principal map stays the cell's, so (community, principal) |
| gzip workers | the host channel of 2 (#3279), unkeyed (decision Q11) | none |
| Server-wide redeem | one `fairshare.Rate` of 20 a minute; each community's share `ceil(20 / A)` | community |
| Push wakes | each cell's own limiter as today, plus one host `fairshare.Rate` of 600 a minute | (community, registration); the host rate by community |
| Recovery per-server cap (#3312) | one `fairshare.Rate` of 20 a minute in place of each cell's bucket; the per-name buckets stay the cell's; the per-address ones are the host's (#3420) | community; address; (community, name) |
| Setup attempts (#3312, #3420) | one `fairshare.Rate` of 200 a minute, spent by every setup try past the host's per-address limit; single mode has none | community; address |
| Login lockout, socket cap, connection log | each cell's own, as built per `Server` | (community, name, address); (community, cell credential) |

Where the build settles what §10.4 and §10.6 left open:

| Item | As built | Why |
| --- | --- | --- |
| Rate budgets | `fairshare.Rate`: a host bucket of B per window and a bucket per key of `s = ceil(B / A)`, refilled at s per window; a take needs a token in both. A key is active while it asks or asked within the window | one key gives exactly one bucket of B (`TestRateOneKeyIsOneBucket`, grant for grant and `Retry-After` for `Retry-After`); the host total never grows with the cells |
| Rate clock | the caller passes the time | the invite routes and the push sender each have their own test clock |
| Avatar queue | 8 across the host, divided per community | single mode bounds waiters only by the 5 s wait; under a host each waiter holds its read body, and at about a second a decode more than a few would outwait 5 s anyway |
| Push host rate | beside the cell's own `MaxPerMinute`, not in place of it | the cell's setting still bounds the cell; the host's bounds all cells together (S-F5) |
| Fail closed | every refusal of a host budget, the zero key's included, is the budget's ordinary refusal (503 `avatar_busy`, 503 `server_busy`, 429, `over_budget`) | never work run without a slot or token |
| Recovery and setup | built by #3312, below | #3286's issue listed neither |

Recovery and setup, as built by #3312 (`recovery_requests.go`, `operator_auth.go`,
`HostServices.budgets.recovery` and `.setup`):

| Item | As built | Why |
| --- | --- | --- |
| Recovery cap | the host rate replaces the cell's 20-a-minute bucket; a refusal there gives the name's try back, as the bucket's did | one community alone answers as single mode, grant for grant and `Retry-After` for `Retry-After` (`TestRecoverySetupLimitsOneCellIsSingleMode`) |
| Setup total (changed by #3420, below) | §10.6's "inside one host total" is a host rate of its own at the redeem limit's figures (20 a minute), taken after the cell's per-address bucket on every try, success or not; a host refusal gives the address's try back and answers 429 `setup_redeem_per_server`. Decided under Nick's overnight delegation (2026-12-24), on this section's recommendation | the redeem rate counts only redemptions that succeed (a failed one is refunded), so without a total of its own a flood of bad setup tokens across communities had no host bound; the setup route's policy is the redeem limiter's, so its figure is too |
| Single mode | `Config.Host` nil reaches neither rate; no setup total; today's figures and answers pinned by `TestRecoverySetupLimitsSingleMode` and the existing route tests, unedited | §10.1 |
| Refusals | the zero key is refused (fail closed); a refusal is today's 429 body and `Retry-After`, byte for byte, the same for a name that exists and one that does not (`TestRecoverySetupLimitsRefusalRevealsNothing`) | no account oracle |
| Memory | the host rates hold a bucket per active community and prune the rest; the cell's buckets keep today's key bounds | §10.4 |

**Two addresses (#3420).** The audit found that two addresses could use up a community's
setup and recovery. Each had ten tries in *every* community, failed tries spent the
host's 20 a minute, and that total is split by the active communities, so a share is a
few tries. Now, under a host:

| Item | As built | Why |
| --- | --- | --- |
| Limit per address | one bucket per address for the whole host, for setup and for recovery: 10 in 10 minutes, as in single mode. The address is the one behind `TrustedProxies`; an IPv6 /64 is one address; each table has the same bound as a single server's (65,536 addresses and 4,096 overflow buckets), once for the host instead of per cell | trying more communities buys no more tries |
| Recovery, at once | also 3 a minute per address | ten at once from two addresses is the host's whole 20 |
| Setup, a refused token | gives back the community's share of the redemptions (20 a minute, §10.6), as a refused invite does | a failed try costs nobody a redemption |
| Setup, the attempts | 200 a minute across the host, never given back | the bound on guesses stays: per address, per community and per host. A second total of 20 beside the redemptions' would only repeat it |
| Floor | `fairshare.RateOptions.Floor`: while at least half of the host's tokens are left, a community may have 30 setup attempts or 9 recovery requests a minute, even if its share is smaller. A busier host goes back to the shares | with many communities active a share is one or two, which one address can spend. The floors are what three addresses can spend, so two always leave some: 10 setup attempts, or 3 recovery requests a minute |
| Recovery, an unknown name | still spends the share | giving it back would tell which names exist |

`TestTwoAddressesCannotUseUpSetupOrRecovery` runs it for 1 to 50 communities over ten
minutes.

**What stays open, for P3:**

- **Many addresses** can still use up a community's setup or recovery for as long as they
  keep trying, and one IPv6 customer has many: the limit is per /64, and a customer often
  gets a /60, /56 or /48. The security review measured it with 50 communities: a /60 (16
  /64s) gets about two thirds of honest recovery requests refused, and 64 /64s get every
  setup try refused. That is worse than a single server, where other people's failed tries
  never block a setup. **P3 adds a second, wider IPv6 limit** (per /56 or /48) on these
  routes.
- **`TrustedProxies` must be right, and the same for every cell;** P3 sets it once, for
  the host. Missing, all visitors count as the proxy and share one address's tries. Too
  wide, a client inside the range chooses its own address in `X-Forwarded-For`, so the
  limits per address stop nothing. What remains is the host's totals (200 setup attempts
  and 20 recovery requests a minute), the communities' shares of them, and recovery's
  limit per name.
- **People behind one address** share its tries across every community of the host, so an
  operator who sets up many communities in one go can meet the limit.

## 10.5 D. The share key

```go
package fairshare // internal/fairshare (proposed)

// ShareKey is what a fair share is counted by. It is opaque: callers build it
// only with the constructors below, so P3 can add a kind without changing any
// pool.
type ShareKey struct{ kind byte; id string }

// Community is the key of one community, by its opaque id (never its slug).
// The P2 key of every cell-local budget.
func Community(id string) ShareKey

// Unattributed is reserved for P3 (Q10). Nothing in P2 builds it.
func Unattributed() ShareKey

type Options struct {
	Running      int                                  // T
	Queued       int                                  // Q, the host total
	MaxWait      time.Duration                        // 0 = no waiting: TryAcquire only
	ActiveWindow time.Duration                        // W; 0 = 10 s
	Rank         func(ShareKey) float64               // nil = 0 for every key
	Quota        func(ShareKey) (slots int, ok bool)  // nil in P2 (quotas are P4)
	Now          func() time.Time
}

func New(name string, opts Options) *Pool

// Acquire waits for a slot under key, per §10.4. It returns ErrBusy when the
// key's queue is full or MaxWait passes, and ctx's error when ctx ends.
func (p *Pool) Acquire(ctx context.Context, key ShareKey) (release func(), err error)

// TryAcquire takes a slot only if one can be granted at once.
func (p *Pool) TryAcquire(key ShareKey) (release func(), ok bool)

var ErrBusy = errors.New("fairshare: at capacity")
```

- **The key is an argument of every call, not a property of the cell.** A cell passes
  `HostServices.Key` for its own work, but nothing in the API ties a pool to the
  cell, and #3284's test builds two keys in one cell.
- **What the key means for an attacker in P2** (decision Q17). The key is the
  community, so spreading sign-ins over many accounts gains nothing. An anonymous
  flood is charged to the community it names: it can starve that community's own
  sign-ins (at N = 10, 1 running and 1 queued), not another's. Flooding every slug
  takes the whole pool, as one flood takes it today. Cheap community creation (P3/P4)
  would multiply shares, so creating communities needs a quota.
- **A share is not the only limit an anonymous route needs** (#3420). The more
  communities are active, the smaller a share, and the fewer tries use it up. So an
  anonymous budget that failed tries can spend also needs a limit per address **counted
  across the host**, small beside the least a community may have (§10.4.6). P3's
  instance routes need the same. The invite and sign-in limits per address are still
  per community.
- **P3 decides the instance sign-in's key** (decision Q10). `/v1/instance/login` is
  P3's. Its recommendation is recorded in the log; P2 builds nothing for it beyond
  reserving `Unattributed`.

## 10.6 F. Classification of process state

The live classification is `internal/server/testdata/stateclass.txt`, checked by the
lint of #3278 (`stateclass_test.go`). This table is its design half: every limiter,
slot pool and keyed map, with its class and P2's key. It matches #3278's table; where
#3278's draft marked an item unclear, the decision is recorded in §10.8 (Q11–Q14), and
whichever of the two PRs merges second reconciles them.

**Instance budgets with a per-community fair share** (one host structure, built by the
host, keyed by community):

| `Server` field | What | P2 | Issue |
| --- | --- | --- | --- |
| `passwords` | the anonymous and authenticated Argon2id hash pools (2 running, 8 queued, 5 s each) | two host fair-share pools, `Community(id)` key (§10.4.3) | #3284 |
| `mcpLargeSlots` | the 2 places for `/mcp` requests above `MaxPostRequestBytes` | host pool, `TryAcquire`. The MCP `active` map is not a field or a package var: it is `mcpLargePrincipals.active`, which goes with this row, keyed by (community, principal) | #3286 |
| `avatarSlots` | the 1 avatar decoder, 5 s wait | host pool, T = 1 rule (§10.4.2) | #3286 |
| `inviteLimits` | the server-wide redeem limit (20/min) and the per-address invite limits | the server-wide limit becomes one host total with a fair share; the per-address limits are keyed (community, address) | #3286 |
| `recoveryLimits` | password-recovery requests, by address and by name, with a per-server cap that guards the dummy Argon2 work | the per-server cap becomes one host total with a fair share; name keyed (community, name); address counted across the host (#3420) | #3312 |
| `setupLimits` | operator setup, per address, under the redeem limiter's policy | address counted across the host (#3420), inside one host total of attempts | #3312 |
| `logins` | login lockout and probes, by name, address and principal | keyed (community, …), so a lockout in one community never locks a name in another; P3 adds account keys | #3286 |
| `sockets` | 32 sockets per credential | keyed (community, cell credential); P3 rekeys it to the instance credential (I-45) | #3286 |
| `pushSender` | owns the push wake limiter (`push/limiter.go`) | keyed (registration, community), plus the host bucket (S-F5) | #3286 |
| `connLogs` | connection-log thinning per credential | one host map keyed (community, credential), today's bounds; no new write budget (decision Q14) | #3286 |
| *(admission)* | the in-flight budget, §10.3 | in `internal/cellhost`; per (host, cell), nothing package-level | #3285 |

**Shared, stateless or community-argument:**

| Item | Why |
| --- | --- |
| `server.gzWorkers` (package var; a `HostServices` field from #3279) | one host semaphore of 2 on static gzip work. Unkeyed, holds no community data, and when it is full the asset is served plain rather than refused or queued, so a flood can cost others compression, never availability (decision Q11) |
| `lk` | the LiveKit client; rooms are prefixed per community (#3288) |
| `metrics` | one registry, community label in multi mode only (Q8, #3287) |
| `commonPasswordsOnce` | guards the load of a constant list |

**Per cell** (constructed per community, never reachable from another; the full list
is the table file): the hubs (`hub`, `events`, `person`), `approvals` and its timers,
`tickets`, the per-principal limiters (`limits`, `channelWriteLimits`, `reactionLimits`,
`reportLimits`, `messageEditLimits`, `notificationLimits`, `voicePreferenceLimits`,
`agentUploadLimits`, the `dm*Limits`), `denials`, `whySelfAudits`, `converting`,
`permissionAuditViews`, `translation`, the sweepers' settings, `store`, `cfg`, `mux`
and the route tables. Also, decided in §10.8: `addressMAC`, `pendingCursorKey`,
`diag`, `guestAddrs`, `recoveryNtfy` (Q12) and `voice` (Q13).

## 10.7 E. The quiet-host protocol for #3290

As decided (Q3):

1. **Environment** as #3206: a local VM sized like the droplet (2 vCPU, 4 GB), never
   the production droplet.
2. **Before each run**, the host's 1-minute load average is **below 1.0**. "The host"
   is the machine the VM runs on; its load is sampled there, and the VM's own load is
   recorded beside it.
3. **During the whole run**, host load is **sampled every 15 s** (per-minute sampling
   missed bursts in the early rerun of 2026-12-23 on #3206).
4. A run is **void** if load goes **over 2.0 at any sample**. A void run is repeated
   and never counted.
5. **3 runs per setup.**
6. **Pass on the median of 3**: each quiet community's fan-out p95, as the median of
   its three valid runs, against the margin.
7. **The 08 §8.5 margins are unchanged**: at most 25 % or 50 ms above A's p95,
   whichever is larger.

What P2's B-3 measures is set by Q2: the shared runtime with per-cell admission and
the per-community share of the hash pools, without the identity plane's per-request
work.

## 10.8 Decision log

**Fable, principal, under Nick's delegation, 2026-12-23** (recorded from #3277):

- **Q1, where the multi-cell host runs:** test-only in P2, in `e2e/internal/cellhostd`.
  No `conchd` flag until P3's `communities enable`, so `conchd` is byte-identical in P2
  and no production instance can enter multi mode early.
- **Q2, what P2's B-3 measures:** the shared runtime with per-cell admission and the
  per-community share of the hash pools. It **excludes** the identity plane's
  per-request work (the spike's router lookups, spike report §3 item 6), which P3
  builds. **Note for P3: a B-3 and B-10 rerun with the router is added to P3's gate.**
- **Q3, the quiet host:** the host's 1-minute load average is below 1.0 before each
  run; host load is **sampled every 15 s** for the whole run (the early rerun of
  2026-12-23 on #3206 showed that per-minute sampling missed bursts); a run is void if
  load goes over 2.0 at any sample; 3 runs per setup; pass on the median of 3; the
  08 §8.5 margins are unchanged. Environment as #3206: a local VM sized like the
  droplet (2 vCPU, 4 GB), never the production droplet.
- **Q4, room prefixes:** #3288 waits for the voice freeze #2641 and stays off the
  critical path.
- **Q5, milestone:** "Multi-community P2: cells".
- **Q6, the CPU-share mechanism:** weighted fair admission over a host in-flight budget,
  with a per-cell busy-time account as the CPU proxy, and a per-cell fan-out bound
  (§10.3).
- **Q7, fair share for small pools:** while two or more communities are active, no
  community holds every running slot, and queues are bounded per community (§10.4).
- **Q8, the metrics label in single mode:** omitted, so single-mode `/metrics` output
  is unchanged (#3287).
- **Q9, approval deadlines while a cell is stopped or quarantined:** today's restart
  semantics; overdue timers fire on the next start. "Paused deadlines with an audit
  note" belongs with community suspend in P4 (04 §4.5, suspend row).
- **Q10, for P3:** which community's share an instance sign-in (`/v1/instance/login`)
  draws on is P3's decision. Recommendation for P3: charge the attempt to the linked
  community with the most free share, and send unknown or unlinked names to a small
  unattributed share (the hash lookup already happens for every attempt, so this adds
  no oracle).
- **The sign-in pool share in P2:** "a per-community share of the instance sign-in pool"
  (ADR-024 amendment item 3) means, in P2, each community's share of the host's
  password-hash pools that the cell-local sign-ins draw on (#3284). The key for
  instance sign-ins is reserved for P3 and decided there (Q10).
- **Open P3 design question, push registrations:** out of P2's scope, because
  `instance.db` arrives in P3. Where registrations live is open: per cell, as the spike
  recommended (spike report §5 item 4), or in `instance.db`, as 04 §4.1 draws it
  (`ACCOUNT ||--o{ PUSH_REGISTRATION`). P2 changes no design text on this; #3286 only
  keys the push wake limiter per (registration, community).

**The principal's calls on #3278's findings, 2026-12-23** (recorded at the
dispatcher's request; also reflected in 02 §2.8):

- **Q11, `server.gzWorkers`:** shared, not an instance budget. It is unkeyed and holds
  no community data, and when it is full the asset is served plain rather than refused.
  #3279 makes it a `HostServices` field (one semaphore of 2 for the host).
- **Q12, instance budgets missing from 02 §2.8:** `passwords` (the hash pools),
  `recoveryLimits` (keyed by address and name, with a per-server cap guarding the dummy
  Argon2 work) and `setupLimits` (per address, the redeem limiter's policy) are instance
  budgets. Per cell, N cells would multiply each limit (the reasoning of S-F9). The MCP
  `active` map is `mcpLargePrincipals.active`, so `mcpLargeSlots` is its row; the push
  wake limiter's row is `pushSender`, which owns it. The other items #3278 marked
  unclear are per cell: `addressMAC` (binds a pending login to its address, in that
  cell), `pendingCursorKey` (a cursor signed by one cell must not verify in another),
  `diag` (keyed by principal id, which collides across cells), `guestAddrs` (each
  community's visit cap; the server-wide cap is in the cell's database) and
  `recoveryNtfy` (the community's own ntfy settings).
- **Q13, `voice`:** per cell in P2. #3288, which waits on the voice freeze (Q4),
  replaces the per-cell LiveKit polling with one shared poller that feeds each cell.
  The host itself deletes no room (security review of #3288, 2026-12-25): a room
  whose prefix is no cell's may be a single-mode server's or another host's on the
  same LiveKit, so a removed community's rooms are deleted by its removal flow
  (P3/P6), which knows its exact prefix.
- **Q14, `connLogs`:** an instance budget in form (one host map keyed by community and
  credential, today's bounds) with no new host write budget. Socket opens already hold
  an admission slot during the handshake.
- **Note for P3:** the recovery ntfy prompt carries no community. P3 should add one
  (or a P2 issue, if one fits).

**The principal's calls on the security review of this part, 2026-12-23:**

- **Q15, slots pinned by slow bodies (must-fix):** (a) on granting a slot to a request
  that is not hijacked, the host sets a body read deadline of about 10 s and a response
  write deadline per route class, both from #3285's route table; `cellhostd` keeps
  today's `ReadHeaderTimeout`. (b) A borrowed slot, above the cell's share s, goes only
  to requests with a bounded time; uploads, long reads and other unbounded classes never
  borrow (§10.3.2, §10.4.2).
- **Q16, the CPU share binds the cap (must-fix):** a cell whose `share_c > 1/A` may not
  borrow above s while any other cell has been active within W, with a test in #3285.
  This is what meets ADR-024 amendment item 3 (§10.3.4).
- **Q17, should-fix items, all accepted:** `stopped` only at zero in-flight, and
  `Start(id)` refused until then (§10.2.3); `Park` returns the last state read, pinned in
  #3285's approval-path E2E (§10.3.3); the P3 notes on oracles and identical 404 headers
  (§10.2.5) and on uncharged work and a connection cap (§10.3.2); what the community key
  means for an attacker, and a quota on community creation (§10.5); waiters are not
  trimmed when A rises (§10.4.1).
- The rest of the proposals below were **accepted as written** by the review.

**Decisions this document makes, proposed for the design review** (§10.3–§10.5; the
reviewer of #3277 may change any of them, and a change after merge is recorded here):

- B = 8 × GOMAXPROCS (at least 8), host queue 2B, 2 s wait, `Retry-After: 1`,
  W = 10 s, a 250 ms tick and a 2 s half-life.
- The per-key queue bound `max(1, ceil(Q / A))` and the borrowing cap
  `max(s, T − (A − 1))`.
- `Park` for `await_decision`, labelled approval-path (§10.3.3).
- The fan-out token excludes the network write (§10.3.6).
- `Server.Run(ctx, ready)`, adding `ready` to #3279's signature (§10.2.2).
- One refusal for every non-active cell and unknown slug: 404 `not_found` (§10.2.5).
