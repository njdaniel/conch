# Multi-community P1 spike: report (slice 1 of 2)

- **Issue:** #3205 (epic #3017, ADR-024). Branch `spike/multi-community-p1` only; nothing
  here merges to `main`.
- **Slice 1 covers:** two cells behind a router, both D2b approaches on the slice
  (sessions, push, voice holders, owner protection), root versus `/v1/instance` routing,
  and isolation with colliding ids.
- **Slice 2 will cover:** the §4.5 write-order table with crash injection (I-42), and the
  terminal-shadow rule across a real restore.
- **Not covered:** benchmarks (#3206), the D12 wire shapes, MFA and step-up, codes and hooks,
  approvals.
- **Code:** `internal/cells/` (not `internal/server/cells/`; see §5 item 7), about 1,400 lines of code and 1,200 lines of tests.
  There are **no changes** to `internal/server`, `internal/server/store` or `pkg/schema`.
- **Facts as of:** `main` at `e7881fbc`.

## 1. What was built

| Part | Where | What it does |
| --- | --- | --- |
| Instance database | `instance.go` | `instance.db`: `accounts`, `credentials` (the only resolver, with an audience), `communities` (with `restore_generation` and `restore_generation_started_at`), `membership_links` (pairwise `link_ref`), `shadow_revocations` (terminal and authoritative). |
| Cell | `cell.go` | One community: today's `store.Open` on its own `conch.db`, the side tables `instance_link`, `instance_credential_ref` and `authority_epochs` in the same file, its own `files/` directory, and an **unmodified `internal/server.Server`** over them. |
| Approach (a): shadows | `cell.go`, `router.go` | Shadows are minted on first use, as one cell transaction (shadow row + ref). Each is rekeyed with a bearer that exists only in the router's memory. The router keeps the terminal record, applies the issued-after-restore rule and runs the repair pass. |
| Approach (b): rewrite | `rewrite.go` | The slice paths rewritten to store instance credential ids in the cell and ask `instance.db` about liveness: session create and sweep, push create and liveness, voice holder record and check, and the owner count. |
| Router | `router.go` | Authenticates against `instance.db`, then resolves the community. Root goes to the default community, `/c/<slug>/` to that community, and `/v1/instance/*` is the instance family. Refusals are uniform. Every forwarded answer carries `Conch-Community`. |
| Census | `census_test.go` | The T-M1 measurement: an AST pass over `internal/server/store` and `internal/server` that classifies every function by how it uses credentials. It is reproducible with `go test -v -run TestCredentialPathCensus ./internal/cells/`. |

The two cells' ids collide on purpose:
- principal 1 is Ann in alpha and Ben in bravo;
- principal 2 is Dora in alpha and Ann in bravo;
- channel 1 is `general` in both cells;
- message 1, file 1 and shadow credential 1 exist in both cells;
- push registration ids are random, so the test forces them equal;
- instance credential 1 (Ann's) has the same number as Ben's shadow in bravo.

## 2. D2b: shadow credentials or the rewrite (T-M1)

### 2.1 The census

A function has **state** if its own SQL reads or writes the `credentials` table, directly or
through a fragment such as `currentAuthSQL` or `liveCredentialWhere`. A function is
**key-only** if its SQL names `credential_id` and never the table. Migrations are excluded.

| Measure | Whole store | Slice |
| --- | --- | --- |
| Functions with state (b rewrites each) | **72**, in **26 files** | **10** |
| Key-only functions (b keeps the SQL, but their tables need rebuilding without the FK) | 28 | 14 |
| Exported store methods that reach state (b changes their signatures: callers must pass a credential context) | ≤ 139 (an upper bound: the call graph is by name) | 12 |
| `REFERENCES credentials(id)` in DDL (b rebuilds each table) | **10** | 3 tables: `sessions`, `push_registrations`, `voice_room_holders` |
| `internal/server` functions that call those methods (b changes each) | **115** | 18 |
| Store functions that revoke credentials (both approaches must propagate these to the instance) | 11 | 1 (`revokeCredentialsWhereTx`) |

The ten slice functions with state are:
- `CreateSession` and `SweepSessions`;
- `CreatePushRegistration`, `PushRegistrationLive`, `ReplacePushTarget`,
  `endGenerationDeadPushTx` and `sweepPushRegistrationsTx`;
- `invalidVoiceRooms`;
- `liveOperatorCredentialsTx` and `revokeCredentialsWhereTx`.

The technical review counted 21 store files that query credentials. The census finds
**26 files**, because it also counts the files that reach the table through the shared
fragments.

### 2.2 What each approach touched in practice

**(a) Shadows.** Every slice path ran through the unmodified store and server, behind the
router, on real routes:
- `whoami`;
- channel messages (read and post);
- file upload and download;
- push list and delete;
- `POST /v1/sessions`;
- `GET /v1/credentials/mine`;
- `DELETE /v1/credentials/current`.

Of the existing code, it changed **0** of the 72 state functions, **0** of the 10 FK tables
and **0** of the 115 server callers. It still cannot avoid these store changes, and each was
found by a test:

1. **The owner count, `liveOperatorCredentialsTx`.** It undercounts. An owner with a live
   link and a live instance credential, who has not entered the community since enable, has
   no shadow and is not counted. The cell also never sees passwords or TOTP, which now live
   in the instance, so the guard's second branch never counts anyone. The result fails
   closed, but it is wrong (`TestOwnerProtection`).
   - The count must come from the instance: owners with a live link and an account able to
     sign in.
   - This change is needed under **both** approaches.
2. **A shadow revoke the last-owner guard does not stop.** Today's
   `RevokeCredential` refuses the last owner's last live credential (`ErrLastOperator`),
   which blocks the instance fan-out. `RevokeShadow` falls back to a direct `UPDATE`, which
   skips the session, push and call endings. P3 needs a proper store path for this.
   - A sole owner who signs out of one community gets `409 last_operator` from the cell,
     but is already signed out there: the router wrote the terminal record first. The
     answer and the state disagree until the repair pass runs
     (`TestSoleOwnerSignsOutOfCommunity`).
3. **Minting a shadow, and keeping its attributes in step.**
   - The cell's queries read `expires_at`, `idle_ms`/`last_used_at`, `auth_generation`,
     `self_made` (DMs and calls, #2042), `kept` and `recent_auth_until` off the shadow row.
   - The spike mirrors `expires_at`, the generation and `self_made` at mint.
   - Renewal (`renewCredential`, `renewKeptOperatorSignIn`) and idle bounds then move in two
     places. P3 needs one rule: either the instance is the only clock and shadows carry no
     expiry, or the router renews the shadow with the instance.
   - **Bonus:** `recent_auth_until` on the shadow *is* the per-(credential, community)
     step-up proof of D14. A restore revokes every shadow, so it voids every proof, which
     matches `restore_generation`.

**(b) Rewrite.** Seven of the ten slice paths were rewritten (`rewrite.go`, 273 lines,
against a pool with foreign keys off that stands in for the table rebuilds). The tests showed
three costs that (a) does not have:

1. **Check, then write, across two databases** (`TestRewriteCheckThenWriteGap`).
   - Today the liveness check and the insert share one cell transaction
     (`liveCredentialWhere` "repeated inside the transaction").
   - Under (b) the check is an `instance.db` read before the cell write. A revoke landing
     between them leaves a session for a dead credential until a sweep finds it.
   - Every one of the 72 state paths gets this window.
2. **Ids from two domains** (`TestRewriteIDDomainHazard`).
   - While some paths are rewritten and some are not, a cell table holds both instance
     credential ids and cell credential ids.
   - An unrewritten `CreatePushRegistration`, handed Ann's instance credential id (1), found
     cell credential 1. That is Ben's. It **registered push for the wrong person, with no
     error**.
   - Under (a), instance ids never enter a cell.
3. **Unrewritten liveness checks fail closed, and lose availability.**
   - Today's `invalidVoiceRooms` `LEFT JOIN`s credentials, so it calls every (b) holder
     revoked, and the poller would rotate live people's rooms.
   - Today's `PushRegistrationLive` refuses every (b) registration.
   - So a missed rewrite is not silent everywhere: in some paths it is an outage.

**Where (b) is better:** a revocation needs no fan-out. The next liveness question is
answered by the instance (`TestRewriteSlice`).
- Under (a), a cell's **background** paths keep seeing a live shadow until the fan-out or
  repair runs: the push sender's `PushRegistrationLive`, and the voice poller's holder check
  (`TestShadowSlice`). The router refuses the request path at once.
- The window is bounded by the fan-out. Sign out everywhere runs it synchronously; the
  repair pass covers failures.
- That window must be stated as a P3 bound, for example "background wakes and voice renewals
  stop within one repair interval of a revoke".

### 2.3 Recommendation: D2b = shadow credentials (a)

| | (a) shadows | (b) rewrite |
| --- | --- | --- |
| Existing store functions changed | ~4–6 (the owner count, a guard-free shadow revoke, mint, attribute sync; plus blocking the cell's account routes, §3) | 72 state functions + ≤ 139 exported signatures |
| Table rebuilds | 0 | 10 |
| `internal/server` functions changed | 0 measured on the slice (the server ran unmodified) | 115 |
| Atomicity of check and write | kept: one cell transaction | lost on every state path |
| Revocation latency, request path | immediate (router) | immediate |
| Revocation latency, cell background jobs | until fan-out or repair | immediate |
| Failure if a path is missed | n/a: nothing is half-migrated | wrong person (id collision) or outage |

**Recommend (a), shadow credentials,** as ADR-024 Decision 6 proposed, with the four store
changes above folded into P3. The rewrite is roughly an order of magnitude more code to
change. It also loses atomicity on every state path and creates a mixed-id-domain migration
hazard. Its one advantage, no fan-out window, can be bounded under (a).

## 3. Routing

**Recommend ADR-024 Decision 9 as written:** the root is the default community,
`/c/<slug>/…` is a community and `/v1/instance/…` is the instance. The spike built all three
over unmodified cells.
- Stripping the prefix and forwarding to the cell handler was enough: the cell never knows
  its path prefix.
  - A grep of `internal/server` finds no absolute API path built into an answer, so nothing
    leaks the unprefixed form to clients.
  - The admin door replays `/v2/invites` and `/v1/join/settings` on the cell's own mux,
    which stays inside the cell.
- The audience rule lives in one place, the instance family's guard.
  `TestCommunityAudienceRefusedOnEveryInstanceRoute` walks the route table.
  - A community-audience credential, and a legacy one with default-community audience, gets
    the same 401 bytes as no credential on every bearer route.
  - On the bearer-less code and hook routes it gets exactly the no-credential answer.
  - An instance credential is accepted.
- The refusals are uniform, and the tests compare bytes:
  - under `/c/` without a bearer, the same 401 for a known community, an unknown one, an
    exempt route (`healthz`, `join`) and a bad bearer;
  - with a bearer, the same 404 for an unknown community, a suspended community, a
    non-member, the root for an account not linked to the default community, a
    community-audience credential under another community, and a link the cell does not
    confirm.
- A client cannot choose the community by header: an inbound `Conch-Community` is stripped.

**Changes the spike shows the design needs:**
1. **Apply the issued-after-restore rule on every request, not only at mint.** A restored
   file can hold a live shadow from the backup, and the restore row revokes all shadows only
   at step 4, after the swap (step 3). The spike checks the rule on every request, at no
   cost because the registry row is already read.
2. **Block the cell's account routes under `/c/` and at the root** once multi mode is on:
   login, password, TOTP, kept sign-in, recovery, and credential rotate and renew.
   - Forwarded, they mint cell-local bearers or rotate shadows: `rotateSessionTx`,
     `RotateCredential` and `renewKeptOperatorSignIn` are in the census's revoke list.
   - The router never accepts a cell-local bearer, but such a bearer is still a credential
     row the owner guard counts.
3. **Bearer-less routes under `/c/`.** Turning exempt routes off under `/c/` also turns off
   the WebSocket upgrade with `?ticket=`, because a browser cannot set headers on an upgrade.
   - The design needs an explicit allowlist (ticket-authenticated WebSocket, and later the
     opt-in join page).
   - For an unknown community, the allowlisted routes must give the same answer as the
     ticket-invalid case.
4. **`Conch-Community` on refusals.** The spike puts it only on forwarded answers, because a
   refusal that names a community is an oracle. Decision 9 says "every response"; amend it to
   "every response that reached a community".
5. **The shadow bearer cache.**
   - A restarted router rekeys each (credential, community) pair on first use: one cell write.
   - If anything inside the cell changes the shadow's hash, the cached bearer goes stale and
     the person gets 401 until they sign in again. P3 should rekey once on a cell 401.
   - The spike serializes first-use rekeys under one router lock. That is fine for a spike,
     but not for P2.
6. **Per-request cost.** The router does six lookups before the cell's own resolve: resolve,
   community, link, the cell's link ref, the terminal check and the shadow. This is a
   candidate for a short-lived cache. The benchmarks measure it (#3206).

## 4. Isolation (with colliding ids)

`TestIsolationCollidingIDs` is table-driven, through the router and the real cells.

| Object | Checked |
| --- | --- |
| Credential | Ben's instance credential under `/c/alpha` gets 404. Ann's shadow bearer, presented at the router, gets 401: shadows are never credentials outside their cell. `credentials/mine` in bravo lists only Ben's own shadow. No instance token hash is ever written into a cell. |
| Principal | `whoami`: alpha's 1 is Ann, bravo's 1 is Ben, and Ann in bravo is 2. |
| Channel | Each `general` holds only its own cell's message. Ben's post in bravo does not appear in alpha. Ann, a member of bravo but not of bravo's `general`, gets 404. |
| File | File 1 returns each cell's own bytes. Ben gets 404 for alpha's file 1, and Ann in bravo gets 404 for bravo's file 1. |
| Push | With the registration id forced equal, Ben sees and deletes bravo's registration only. Alpha's registration with the same id stays live. |

All of these pass. With the identity plane in front, isolation held without any change to
community code.

## 5. Surprises and risks

1. **The unmodified server ran as a cell.** `server.New` twice in one process, each with its
   own data directory, gave a per-cell file store for free. Process-global state was not
   audited here; that is P2's lint (metrics registry, limiters, hubs, the approvals manager,
   background jobs). The spike calls only handlers and never starts a cell's jobs.
2. **The side tables live inside the cell's `conch.db`**, and `store.Open` accepts them.
   Backups and exports then carry them, as intended. The approval-gate coverage check would
   refuse a side table that referenced approvals; none does.
3. **Owner protection is identity, not community data.** Under both approaches it must be
   recomputed from the instance. The cell's current guard counts credentials and passwords
   that, in multi mode, live elsewhere.
4. **Push placement conflict in the design.**
   - 04 §4.1 puts `PUSH_REGISTRATION` in `instance.db` (under `ACCOUNT`).
   - 01 §1.15, S-F5 ("per (registration, community)") and the slice keep push registrations
     in the cell, bound to shadows.
   - Under (a) the cell placement works unchanged (tested). Moving push to the instance would
     be a (b)-style rewrite of `push_registrations.go` alone.
   - **Recommend: keep push per cell under shadows, and amend 04 §4.1.**
5. **`credentials/mine` in a cell lists shadows** labelled `shadow`. Nothing crosses cells,
   but the sessions UI should read the instance family (D12).
6. **The terminal record was correctly placed in the instance.** A cell that forgets a shadow
   (as a restore from an older file would) cannot get a pair back:
   `TestShadowTerminal/sign_out_of_one_community` deletes the cell's ref and the router
   still refuses, without re-minting.
7. **The package cannot live under `internal/server/`.**
   - `TestMessageReadsStayInTheVisibilityFunction` (issue #116, ADR-005) refuses any non-store
     file under `internal/server` that imports `database/sql` or the SQLite driver.
   - The instance database and the cell side tables both need raw SQL, so the spike moved to
     `internal/cells/` rather than weaken the guard. None of its SQL names the messages
     tables.
   - **For P3:** `instance.db` and the side tables belong in a store package of their own,
     such as `internal/server/instancestore`, with its own message guard. They should not be
     an exemption to the server's guard.

## 6. Notes for slice 2 (§4.5 write order)

- **Shadow revocation in X.** The router writes `SHADOW_REVOCATION` before forwarding
  `DELETE …/credentials/current`. The cell's own revoke can then fail (the last-owner guard,
  §2.2) after the terminal record is written. That is fail-closed, but the crash tests must
  cover "terminal row written, cell write refused", not only "crashed".
- **A second writer of `SHADOW_REVOCATION`.** Besides repair, the router writes it lazily
  when it meets a shadow revoked inside the cell. That is the role-change row's step 2, done
  on read. Crash-inject both writers.
- **Mint** is one cell transaction (shadow + ref) and no instance write. A crash after it
  leaves a shadow that the next request finds. No row is needed in §4.5.
- **Rekey** is a cell write on first use per process. It is fail-closed: a stale cache gives
  401. It does not belong in the table, but a crash test should show that a restarted router
  recovers.
- **Restore.** With the issued-after rule on every request, the window between steps 3 and
  4 is closed. Slice 2 should test a real file swap, not only the spike's ref deletion.
- **Lock order.** Owner protection under (a) wants an instance read inside a cell write
  transaction. Fix the rule before slice 2: a cell transaction may read `instance.db`; an
  instance transaction never calls into a cell. Then test for deadlock under `-race` with
  concurrent revokes.
- **The fan-out window** (§2.2) is the one place where (a) leaves cell state live after the
  instance revoked it. Slice 2's repair tests should assert a bound.

## 7. Early read on the estimate

- **Not a re-baseline yet.** That needs slice 2's crash results and the #3206 numbers.
- **P2 (cells), 6–10.** Running the server unmodified per cell lowers the risk for
  handlers. The parts still unmeasured are the background jobs, the approvals manager and
  fan-out. **No change.**
- **P3 (identity plane), 8–14.**
  - With (a), the store work is a handful of paths, not the 72 the review feared.
  - The router, the account-route blocklist, attribute sync, the repair pass and the
    bearer-less allowlist are new.
  - Early read: **7–11**, if D2b = (a).
  - Choosing (b) would add roughly **+6–10** (72 paths, 115 server callers, 10 table
    rebuilds and the mixed-id migration).
- **C overall (43–73):** an early lean towards **the lower half, about 40–65**, contingent on
  slice 2. The spike has found nothing that pushes the estimate up.

## 8. How to reproduce

```
go test -race ./internal/cells/...
go test -v -run TestCredentialPathCensus ./internal/cells/
```
