# Multi-community P1 spike: report (slices 1 and 2)

- **Issue:** #3205 (epic #3017, ADR-024). Branch `spike/multi-community-p1` only; nothing
  here merges to `main`.
- **Slice 1 covers:** two cells behind a router, both D2b approaches on the slice
  (sessions, push, voice holders, owner protection), root versus `/v1/instance` routing,
  and isolation with colliding ids.
- **Slice 2 covers** (§9): every row of the §4.5 write-order table, with crash injection
  (I-42), both writers of the terminal record, a restore with a real file swap, router
  restart, the lock-order rule and the fan-out bound.
- **Benchmarks** (#3206) are §10. **Not covered:** the D12 wire shapes, MFA and step-up, approvals, and
  hook redemption (hooks are only indexed).
- **Code:** `internal/cells/` (not `internal/server/cells/`; see §5 item 7). Slice 1: about
  1,400 lines of code and 1,200 of tests. Slice 2 adds about 1,900 lines of code
  (`writeorder.go`, `repair.go`, `restore.go`, `inject.go`, `lockorder.go`) and 1,300 of
  tests (`writeorder_test.go`, `slice2_test.go`).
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
go test -v -run TestWriteOrderCrashMatrix ./internal/cells/   # prints each row's points
```

## 9. Slice 2: the write-order table under crash injection

### 9.1 How the crashes are made

- Every write of a row goes through one of three step helpers (`inject.go`). Each names a
  point `p`, during the write (the work is done, the commit is not), and a point `p+`, after
  the commit and before the next step.
  - `instStep` is one `instance.db` transaction, and `cellStep` is one cell transaction.
  - `callStep` wraps one atomic store method, such as `DisablePrincipal`, `SetRole`,
    `RevokeCredential` or `InvalidateRestored`. Its `p` runs just before the call, which
    leaves the file as a kill inside the store's uncommitted transaction would.
- Each row is first run once with a recorder. The recorder lists every point the row
  reaches, so no step can be left out of the matrix.
- For each point except the last (the last is "done"), the row is run in two modes:
  - **fail:** the point returns an error, the process carries on, the clock is moved past
    the runtime repair grace, and the runtime repair pass runs;
  - **kill:** the point panics, and deferred rollbacks run, which is what SQLite's atomic
    commit makes of a dead process's open transaction. The test then **abandons the process
    state**: router memory, cached bearers, cell jobs and every handle. It reopens
    `instance.db` and every cell's `conch.db` from disk, builds a new router, and runs
    `Router.Start` (the start-up repair pass, then the jobs). There are no mocks.
- Each case asserts four things:
  1. **The intermediate state fails closed.** Before repair, a grant row grants nothing.
     A revoke row refuses as soon as any of its writes has committed.
  2. **Repair converges.** A second pass takes zero actions.
  3. **The row's outcome is decided by the point.** From the row's commit point on, repair
     rolls the row forward; before it, the row did not happen. Each row's own checks then
     look for orphan and resurrected rows.
  4. **A row that did not happen can be run again** and then takes effect. For a join, that
     shows the code stayed unspent.
- **Totals: 20 rows (the 13 operations of §4.5, with each variant as its own row), 95
  points, 190 cases, all passing.**
- **The checks catch bugs.** Two mutations were tried:
  - dropping the router's terminal-record check fails `shadow_revocation` as fail-open;
  - dropping the expiry of join tickets fails `join` with orphan tickets.

### 9.2 The table, row by row

| §4.5 row | Spike rows (points) | Result | Changed in the row |
| --- | --- | --- | --- |
| Invite or link redemption (join) | `join` (5) | Pass. Before `join/2+` nothing exists after repair: no principal, the invite unspent, no ticket. From there repair finalizes. The cell transaction reads the ticket from `instance.db`, as the lock order allows, and refuses an expired one | The **link_ref is chosen by the instance at step 1** and kept with the ticket, so finalizing never takes a ref from the cell alone. Tickets carry a TTL (`repairGrace`, 1 min): the runtime pass expires only past it, and the start-up pass expires all. An **orphan sweep** disables a cell principal whose ticket has no pending row and no link. It reads pending before link, so it cannot race step 3 |
| Removal or ban | `remove` (5) | Pass. From `remove/1+` there is no access, and repair finishes. The removed shadow is terminal | **A new link state, `removing`.** The design uses `suspended`, which is also the state of a link that failed the two-way check (DR skew, I-38). Repair re-runs step 2 for "suspended with an enabled principal", and for a skewed link that would **disable whoever now holds the reused principal id**. Step 1 also writes the terminal record for every credential of the account in X, in the same instance transaction |
| Leave | `leave` (5) | Pass. The other community is untouched | As removal |
| Password change, sign out everywhere, recovery reset, account disable | `auth_password`, `auth_signout_everywhere`, `auth_reset`, `auth_disable` (5 each) | Pass. From `auth/1+` every old credential is refused in both cells. Repair revokes every stale shadow and ends its push. A new sign-in works, except after disable | None. The fan-out is per cell, in a fixed order |
| Role change in X | `role_change` (3) | Pass. Today's `SetRole` revokes the push-holding shadow (#2875). The epoch is bumped exactly once, and repair writes no second bump. Step 2 and repair write the terminal record, and the shadow is never re-minted | The **epoch bump is a trigger** on `principals(role, owner)`, so it commits in `SetRole`'s own transaction without changing the store. P3 moves it into `setRoleTx` |
| Shadow revocation in X | `shadow_revocation` (3); `cell_revoke_lazy_terminal` (3); `cell_revoke_repair_terminal` (1); the HTTP sign-out route (`signout/1+`, §9.4) | Pass. **Both writers of the terminal record are crash-injected:** the router's lazy write when it meets a shadow the cell revoked, and the repair pass. Either survives a crash, and the other finishes the job. If the lazy write fails, the answer is still a refusal | None |
| Community suspend, delete | `suspend_community`, `delete_community` (5 each) | Pass. Access is refused from `*/1+`. Jobs are stopped, exactly one audit note is written in the cell, and the state is `suspended` or `deleting` | **A journal row** (`community_ops`) says whether a `suspending` community is heading for `suspended` or `deleting`. The state alone cannot tell repair. Approval deadlines are not modelled: only the audit note is written |
| Community restore | `restore` (16) | Pass at every point, with a **real swap** of the cell's file from a `VACUUM INTO` backup. After it, I-50 holds (§9.3) | **Step 2 read the outgoing file inside the instance transaction,** which breaks the lock order. The spike stops the cell's jobs and reads the revoked shadows first; the community already refuses requests from step 1. Step 4 and the issued-after rule cover a shadow revoked in between. **A journal** with the snapshot path and phase lets repair roll forward; steps 3–5 are idempotent and re-run whole. The swap deletes the old WAL and SHM files before it renames the copy in, so a stale WAL is never applied to the restored file |
| Second community created | `second_community` (3) | Pass. The reset link is refused from `create/1+`, whatever the cell says. Repair closes the cell's link. Invites are untouched | **"Index rows and link rows marked closed" cannot be one instance transaction:** the link rows are in the cell. Step 1 closes the index rows; step 2 and repair close the cell rows |
| Code creation | `code_creation` (3) | Pass. After repair every index row has a code in the cell, and every cell code has an index row | **Dropping an index row with no code** happens at start, or at runtime only past the grace, so it cannot race an in-flight creation. The start-up rebuild adds a cell code missing from the index (a restored file brings its codes). A reset or enrollment code it adds is indexed closed while two or more communities exist |
| Account delete | `account_delete` (7) | Pass. Access is refused from `delete_account/1+`; repair disables the principal in every cell and tombstones the account. Other accounts are unaffected | None |
| Link claim (import) | `link_claim` (5) | Pass. A crash before `claim/1+` leaves the claim material, and no cell ref or link. From there repair links and wipes it | **The ref is chosen at step 1 and kept in the claim.** Repair redoes steps 2 and 3; the design's "finish 3" after a crash between 1 and 2 would make a link live with no cell half. Step 2 never overwrites another ref; a conflict marks the claim refused |
| Break-glass | `break_glass_open` (3), `break_glass_expiry` (3) | Pass. Access needs both the open instance row and the cell principal. Repair closes an open row whose principal never appeared, and **never creates one**. At expiry both sides refuse; repair disables the principal and closes the row | The router treats an open, unexpired row as the link, checked both ways like any other |
| DR with skewed snapshots | `TestRestoreSkewedSnapshot` (no write order) | Pass. After a restore from a divergent file where carol's principal id is now mallory's: carol's link is suspended, she gets 404, nobody holds a live link to the reused id, and repeated repairs never rebind | **The router now suspends a link on a two-way mismatch**, as 04 §4.2 says. Slice 1 only refused it. The repair pass checks every live link both ways too |

### 9.3 Restore, the terminal rule and the issued-after rule (decision 6, I-50)

All of this runs at every crash point of the restore row:
- The bravo file is replaced by a backup taken before credentials K and L existed.
  - K was used in bravo and its shadow revoked by the cell alone.
  - L was used and never revoked.
- After the restore:
  - K, L and Ben's old credential get 401 in bravo.
  - K's terminal record survives: step 2 copied it from the outgoing file.
  - K mints no shadow in the restored file.
  - K and L still work in alpha.
  - Every shadow in the restored file is revoked.
  - The restore generation is 1.
  - A credential issued after the restore enters.

### 9.4 Items 3–8 of the brief

- **"Terminal record written, cell revoke refused."** `TestTerminalWrittenCellRevokeRefused`
  covers the sole owner signing out of alpha.
  - The cell answers `409 last_operator`, but the router has already written the terminal
    record, so access is gone.
  - Repair finishes the cell side through the guard-free revoke, converges, and never brings
    the pair back. A new sign-in enters again.
  - This is tested without a crash, and with fail and kill at `signout/1+`.
  - **The same guard breaks removal:** removing the sole owner leaves the link `removing`.
    That fails closed, but every repair pass retries and fails. Removal's step 2 must use
    an owner guard counted from the instance (`Cell.DisableGuarded`, below), not today's
    `DisablePrincipal`.
- **The router restarts cleanly** (`TestRestartedRouterRekeys`). The new router rekeys each
  pair on first use: one cell write, the same shadow, nothing re-minted. The old process's
  bearer gets 401 from the cell.
- **The lock-order rule** (`lockorder.go`): a cell transaction may read `instance.db`. An
  instance transaction never calls into a cell, and a cell transaction never writes the
  instance.
  - It is enforced at run time through the context, and every violation fails closed with
    `ErrLockOrder` (`TestLockOrderRule`, six cases).
  - `TestLockOrderConcurrent` runs concurrent joins, revokes, generation bumps with their
    fan-out, guarded owner disables, requests and repair passes under `-race`. It completes
    with no deadlock and no `SQLITE_BUSY`; the spike's pools use `_txlock=immediate`.
- **A finding the lock order does not fix: write skew in the owner guard**
  (`TestOwnerGuardWriteSkew`).
  - `Cell.DisableGuarded` counts the other owners who can sign in by reading the instance
    inside the cell transaction. That is the fix slice 1 asked for.
  - If the instance disables that other owner's account between the count and the commit,
    both commits land, and the community has **no owner who can sign in**.
  - Making it atomic would need an instance transaction that reads a cell, which the rule
    forbids. **D4b break-glass** (disabling an account that holds owner authority, then
    transferring ownership) is the recovery, and P3 should say so rather than promise an
    atomic guard.
- **The fan-out bound** (`RepairInterval`, `TestFanOutWindowBound`): how long a cell's
  background jobs can see a revoked shadow as live.
  - **0** after a synchronous fan-out that succeeded. The gap is only between the instance
    commit and the cell commit, inside one request.
  - **At most one `RepairInterval` (30 s) plus one pass** after a fan-out that failed. The
    test drives the loop with a hand-fed tick: one pass closes the window, in under 1 ms on
    the fixture.
  - **None at start.** `Router.Start` repairs before any cell's jobs run, and the test checks
    this after a kill in the middle of the fan-out.
  - The request path is refused at once in every case.

### 9.5 What this changes in slice 1's recommendations

- **D2b = shadow credentials (a) still holds,** and is stronger.
  - Every §4.5 row was built over the unmodified store and server with shadows.
  - Store changes found: a principal-creating join path (the name keys, no cell credential),
    the epoch bump in `setRoleTx`, `DisableGuarded` on the removal path, and the guard-free
    shadow revoke slice 1 already listed. That is still a handful.
  - Under (b), every one of these rows would also need its own cross-database
    check-then-write for each credential path it touches.
- **Routing (Decision 9 as written) holds.** One change is added to slice 1's list: the
  router suspends a link on a two-way mismatch.
- **Design text to amend (04 §4.5)**, all from §9.2:
  - `removing` as distinct from `suspended`;
  - the instance chooses the ref, for joins and claims;
  - claims repair by redoing steps 2 and 3;
  - restore reads the outgoing file before step 2's transaction;
  - a journal for suspend, delete and restore;
  - the second-community row as two steps;
  - TTL-gated runtime repair beside the unbounded start-up pass;
  - the owner-guard write skew handed to break-glass.
- **ADR-024 decision 10 ("every intermediate state fails closed; repair never widens
  access") holds as measured,** with one stated exception: repair finishes a grant whose
  proof is already committed (a join the cell committed, a proved claim). That exception is
  how the design's own rows are written.

### 9.6 Refined estimate for P2–P8 (still pre-benchmark)

Slice 2 cost about 1,900 lines of spike code for all 13 rows, the repair pass and the
restore. In production that is roughly a P3 identity-store package plus the repair job.

| Phase | Plan | Slice 1 read | Slice 2 read | Why |
| --- | --- | --- | --- | --- |
| P2 cells | 6–10 | 6–10 | **6–10** | Unchanged. Jobs, the approvals manager and fan-out are still unmeasured |
| P3 identity plane | 8–14 | 7–11 | **8–12** | The rows were straightforward, but the repair pass (nine phases), the community-operation journal, the TTL rules and the eight design amendments add about a week over the early read |
| P4–P8 | as planned | unchanged | **unchanged** | The spike did not touch them |
| **C overall** | 43–73 | ~40–65 | **~41–66** | The low half holds; nothing found pushes the top end up. The #3206 benchmarks can still move it |

### 9.7 What is left for P1's exit, besides the benchmarks

- **Done, as measured:**
  - every §4.5 row passes crash injection with no orphan or resurrected row (I-42);
  - a revoked shadow stays terminal after a real restore (decision 6, I-50);
  - the routing and D2b recommendations.
- **Still open before D0:**
  - Nick's decision on D2b, and the 04 §4.5 amendments in §9.5, in their own PR;
  - a recorded choice on the owner-guard write skew (break-glass recovery, §9.4);
  - the issue's acceptance item "existing suites pass in single mode on the branch". The
    spike changes nothing outside `internal/cells`, and `go test ./internal/server/...`
    passes on the branch;
  - not modelled: per-cell approval-deadline pausing on suspend, hook redemption through
    `/v1/instance/hooks/{token}`, and break-glass's "expiry revokes anything it created"
    beyond its own principal.

## 10. Benchmarks (#3206): the harness, and how to run it on the VM

**Results: §10.5–10.11, the VM run of 2026-12-22.** Only the approved environment's numbers
count: a local VM on Nick's PC sized like the production droplet (decided 2026-12-22 on
#3206), never the production droplet. The VM shares the host's disk and CPU, so its numbers
are rougher than a dedicated machine's (§10.11).

### 10.1 What the harness is

- `e2e/bench` (the `bench` command): a workload generator. It starts the servers, seeds every
  community through the public API, drives the load open-loop, samples each server process
  once a second from `/proc` and writes one JSON result per run and a markdown summary.
  - **Setup A:** N `conchd serve` processes, each with its own data directory and an operator
    from `bootstrap-operator`.
  - **Setup C:** `e2e/bench/cellsd`, one process with N spike cells behind `cells.Router` on
    one listener. Each cell runs its server's real background jobs (`Cell.Serve`, the one hook
    added to `internal/cells`, with `OpenCellConfig` for the LiveKit and upload settings).
    Communities are served at `/c/<slug>/`.
- **The load mix** is the same for both setups, per community (`e2e/bench/mix.go`; the
  §8.3 figures where the plan gives them):
  - 20 members, each with a session and an open `/v2/ws` socket;
  - 3 posters at one message every 5 s, with post-to-ack latency and post-to-fan-out latency
    on every other member's socket;
  - a history page read per member every 60 s, and a session heartbeat (the client's
    refresh) per member every 30 s;
  - a sign-in every 30 s: sign in, then the new credential's first request (in C, the one that
    mints the shadow), then sign out;
  - an approval every 60 s (a member raises it, the operator decides);
  - a `whoami` every 10 s (B-10's per-request overhead);
  - **mixed** adds voice joins in two communities (5 participants, each asking for a session
    every 60 s; needs `--voice`, which starts the pinned LiveKit from `e2e/internal/lkit`);
  - **noisy** (B-3) adds a flood in `c00`: 100 posts/s and 5 sign-ins/s.
- **Recorded:** p50, p95 and p99 per operation, overall and per community; errors; 429s kept
  apart as "rate limited" (a quota working, not a failure); time to the first failure
  (any error, a socket ending, a server process exiting, or the driver reaching its in-flight
  cap); RSS (max, average) and CPU (average, busiest second) per process and in total;
  fan-out delivery (expected against received).
- **Limits:** the servers run in a systemd user slice with the droplet's box limits
  (`CPUQuota=200%`, `MemoryMax=4G`, no swap), and optionally per-process unit limits on each
  server's own scope (B-11's staging class: `CPUQuota=50%`, `MemoryMax=512M`). The slice is
  removed at the end of each run.

### 10.2 Running it on the VM

1. Create the VM with **2 vCPUs and 4 GB** (the droplet's size, §8.2), the droplet's OS image,
   Go from `go.mod`, and a systemd user session with the cpu and memory controllers delegated
   (`cat /sys/fs/cgroup/user.slice/user-$(id -u).slice/user@$(id -u).service/cgroup.controllers`
   lists `cpu memory`). Docker only if voice is driven.
2. Check out `spike/multi-community-p1` and run the unit tests:
   `go test ./e2e/bench/... ./internal/cells/...`.
3. Prove the harness on the VM: `go run ./e2e/bench smoke --out /tmp/bench-smoke`.
4. Run the matrix: `e2e/bench/run.sh --out bench-results/vm-$(date +%F)`
   (`--voice` to drive voice joins, `--only b1,b3,b10,b11` to choose, `--duration 10m` by
   default). It builds conchd, cellsd and bench, records the environment (commit, kernel,
   CPU, memory, disk, OS, `GOMAXPROCS`, `GOMEMLIMIT`, SQLite pragmas) in every result, and
   runs:
   - **B-1:** idle, N = 1, 2, 6, 10, A and C;
   - **B-10:** chat at N = 1, A (the single-mode baseline) against C, then C at N = 10 under
     mixed;
   - **B-3:** noisy, N = 10, A and C;
   - **B-11:** idle and mixed at N = 10: A production class (no unit limits), A staging class
     (512M, 50% per conchd), C free and C under one `MemoryMax` (`C_MEMMAX`, 3G by default).
5. Compare against the §8.5 margins: C's per-community p95 fan-out within 25 % or 50 ms
   (whichever is larger) of A's (B-3); C's `whoami` p95 at most 2 ms above A's at N = 1
   (B-10). `summary.md` holds the tables; the JSON holds the per-community numbers.

### 10.3 What the harness does not do yet

- **C's sign-in is a stand-in.** The spike has no instance sign-in, so cellsd adds one
  (`/bench/instance/sign-in`). It does what conchd's member sign-in does: a per-name success
  limit, Argon2id at production parameters in one pool of two, and one credential write (to
  `instance.db`). Its password hash is held in memory, not read from a table.
- **C's sign-out is the spike's** `DELETE /v1/instance/me/sessions/current`, which runs the
  repair fan-out over every cell. That fan-out is a real cost of the spike as built. A
  measured gap in sign-out may be the spike's shortcut and not something C has to have.
- **Not driven:** uploads, reactions, read marks, screen share, LiveKit media (only conchd's
  voice session issue is driven), and B-11's "LiveKit in one cgroup with conchd or apart"
  (LiveKit runs in Docker's cgroup).
- **Voice was not run** in the smoke check: no LiveKit on the development machine. The
  `--voice` path is unverified.
- Setup A's servers serve the embedded web client; C's cells serve none.

### 10.4 Smoke check (development machine): not results

This shows the harness works. It is **not a benchmark result**: the machine is shared and
loaded (16 CPUs, load average about 8). The run used both setups, 2 communities, 5 members,
2 posters, the chat rates doubled, 30 s each, under the box limits of 200 % CPU and 4G.

| Run | RSS max (MiB) | CPU avg (%) | Errors | post p95 (ms) | fan-out p95 (ms) | sign-in p50 (ms) | fan-out delivered |
| --- | --- | --- | --- | --- | --- | --- | --- |
| smoke-A | 376.3 | 2.4 | 0 | 3.6 | 2.9 | 123.4 | 192 / 192 |
| smoke-C | 300.4 | 2.3 | 0 | 2.3 | 3.0 | 103.7 | 192 / 192 |

### 10.5 The VM run (2026-12-22): what ran

- **Where:** the libvirt VM `conch-bench` (2 vCPUs, 4 GB, no swap, 20 GB qcow2, Ubuntu
  24.04.5 LTS, kernel 6.8, Go 1.25.0) on Nick's desktop PC (8 cores, 16 threads). Branch
  `spike/multi-community-p1` at 7996b88d, plus the cellsd seeding fix of §10.6 for every run
  from `b1-C-n10` on (each result's `environment` says so). The VM was deleted after the run.
- **What:** the whole `run.sh` matrix (B-1, B-10, B-3, B-11), 10 minutes measured per run
  after a 30 s warm-up, under the box limits (`CPUQuota=200%`, `MemoryMax=4G`), **without
  `--voice`**: there was no LiveKit, so mixed ran without voice joins. B-10 at N = 1 was run
  a second time (§10.8).
- **Results:** 23 JSON files and `summary.md`, kept outside the repository (the raw
  per-community numbers are there). The tables below are from them.

### 10.6 The seed failure at b1-C-n10, its cause and fix

The first pass stopped at `b1-C-n10` while seeding:
`bench: seed: c05: credential for c05-m008: status 500 internal`, and `run.sh` exited.

- **Cause: a harness bug, not the spike.** cellsd's admin seeding route (`link`) hashed each
  seeded member's password through the same bounded pool as the measured sign-in (conchd's
  shape: 2 running, 8 queued, 5 s longest wait, else `errBusy`). The driver seeds all N
  communities at once, so at N = 10 ten seeders shared one pool of two Argon2id slots (in A
  each conchd has its own pool). On a loaded host a wait passed 5 s, or the queue reached
  8, and `link` returned `errBusy` as a 500. N ≤ 6 never crossed it. Reproduced on the VM with
  the box CPU cut to 40 %: the same 500, and cellsd (with a new log line) said
  `cellsd: link community=c-04 name=c04-m011 error="password work is at capacity"`.
- **Fix** (`e2e/bench/cellsd/main.go`): seeding waits for a pool slot for as long as it
  takes (still two at a time) instead of meeting the sign-in's queue cap and 5 s wait, and
  `linkRoute` logs the error before its 500. The measured sign-in is unchanged. With the fix
  the 40 % reproduction seeded cleanly, and so did every N = 10 run in C.

### 10.7 B-1: idle cost per community (figures only)

Total over the server processes. RSS max is the peak, which comes from seeding (Argon2id
uses 64 MiB per hash); RSS average is the steadier figure.

| N | A RSS avg (MiB) | C RSS avg (MiB) | A RSS max (MiB) | C RSS max (MiB) | A CPU avg (%) | C CPU avg (%) |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 65.6 | 67.0 | 161.8 | 163.0 | 0.1 | 0.1 |
| 2 | 132.1 | 104.8 | 324.3 | 293.0 | 0.3 | 0.2 |
| 6 | 394.0 | 149.6 | 970.9 | 383.0 | 1.0 | 0.4 |
| 10 | 659.1 | 134.8 | 1618.7 | 339.3 | 1.3 | 0.7 |

- **A** grows linearly: about 66 MiB average (160 MiB peak) per extra community, one whole
  conchd each.
- **C** is nearly flat: from 67 MiB at N = 1 to 135 MiB at N = 10, about 7.5 MiB per extra
  community, and half A's idle CPU at N = 10. (C at N = 6 above N = 10 is within this VM's
  noise; Go's heap is not returned promptly.) No errors in any B-1 run.

### 10.8 B-10: router and identity overhead (margin: C's p95 at most 2 ms above A's at N = 1)

| Run | whoami p50 / p95 / p99 (ms) | post p95 | fan-out p95 | sign-in p95 | sign-out p95 | Errors |
| --- | --- | --- | --- | --- | --- | --- |
| A, N = 1, chat (first) | 1.1 / 2.1 / 5.5 | 6.7 | 7.0 | 337.9 | 2.2 | 0 |
| C, N = 1, chat (first) | 1.3 / 21710.9 / 22974.6 | 24.8 | 11.1 | 26891.4 | 6.0 | 92 |
| A, N = 1, chat (rerun) | 1.0 / 1.3 / 1.7 | 1.9 | 2.0 | 103.5 | 1.0 | 0 |
| C, N = 1, chat (rerun) | 1.0 / 1.3 / 1.6 | 2.0 | 2.1 | 136.1 | 2.8 | 0 |
| C, N = 10, mixed (no voice) | 1.2 / 2.1 / 5.9 | 3.6 | 3.9 | 195.6 | 28.8 | 0 |

- **The first C run stalled** for about 23 s at 567 s into its 10 minutes: every operation
  (post, read, heartbeat, whoami, approval, sign-in) waited past the driver's 30 s client
  timeout or close to it, 92 errors in all, then it recovered. cellsd's CPU stayed low over
  the run (12.98 s in all), and logs were not kept for that run, so the cause is not known.
  The VM's load average at that run's start was 3.47, against about 0 for every other run,
  which points at the host rather than C, but that is not shown. Both N = 1 runs were then run
  again with logs kept (C first, then A); neither stalled.
- **Verdict: pass, on the rerun.** C's `whoami` p95 is 1.3 ms against A's 1.3 ms at N = 1
  (+0.0 ms, margin 2 ms); under mixed at N = 10 it is 2.1 ms, +0.8 ms over A at N = 1. The
  first C run is a fail if counted; it is recorded and not dropped, and needs a repeat on a
  quiet host to settle (a stall of the whole process is the one thing that would matter).
- **Not measured separately:** `instance.db` write p99. The harness drives the writes
  (sign-in's credential write, shadow minting) but times only whole requests; C's sign-in
  p95 (136 ms at N = 1, 196 ms at N = 10 mixed) is dominated by Argon2id, as A's is.
- **Sign-out** in C is 2.8 ms at N = 1 and 28.8 ms p95 at N = 10, against about 1 ms in A: the
  spike's sign-out runs the repair fan-out over every cell (§10.3). That grows with N and is
  the spike's shortcut, not a cost C must have.

### 10.9 B-3: noisy neighbour (margin: each other community's fan-out p95 at most 25 % or 50 ms above A's, whichever is larger)

`c00` floods (100 posts/s, 5 sign-ins/s) while c01–c09 run chat. Fan-out p95 per quiet
community:

| Community | A p95 (ms) | Limit (ms) | C p95 (ms) | Verdict |
| --- | --- | --- | --- | --- |
| c01 | 5.1 | 55.1 | 70.3 | fail |
| c02 | 4.7 | 54.7 | 68.3 | fail |
| c03 | 6.6 | 56.6 | 83.2 | fail |
| c04 | 4.1 | 54.1 | 69.9 | fail |
| c05 | 4.0 | 54.0 | 107.6 | fail |
| c06 | 4.5 | 54.5 | 68.8 | fail |
| c07 | 4.7 | 54.7 | 91.5 | fail |
| c08 | 4.3 | 54.3 | 58.3 | fail |
| c09 | 5.3 | 55.3 | 56.0 | fail |

- **Verdict: C fails B-3**, in all nine quiet communities, by 0.7 ms to 54 ms over the
  limit. The other operations of the quiet communities show the same: `whoami` p95 20–144 ms
  in C against 1.3–2.7 ms in A, and sign-in p95 537–1072 ms against 186–706 ms.
- **Why:** in A the flooder is one conchd (32 % CPU average, 157 % in its busiest second)
  and the others are separate processes the kernel schedules apart; the flood saturates its
  own process. In C the flood and the quiet communities share one Go runtime, its scheduler,
  its GC and the instance-plane work on every request; cellsd averaged 56 % CPU against A's
  39 % total for the same load, and the quiet communities queue behind the flood. The spike
  has no per-cell CPU or request quota, so nothing limits the flooder to its own share.
- **Sign-in is shared too:** C's instance sign-in has one Argon2id pool for the instance, so
  the flooder's 5 sign-ins/s took it to capacity: 7 sign-ins answered `503 busy` (all
  `c00`, the run's first failure at 117.7 s) and the quiet communities' sign-ins slowed. In A
  each conchd's pool is its own.
- **Both setups** hit the driver's in-flight cap (512) in the flood, A from 6 s, C later:
  422 errors in A, 455 in C, nearly all of them the driver skipping ticks (counted as
  failures by design, §10.1), plus the 7 sign-ins in C, and flooder posts answered
  `500 internal_error`: 7 in C, 1 in A (the same failure in both, not investigated further;
  the server logs were not kept for these runs). Every fan-out
  frame was delivered in both (1 201 123 of 1 201 123 in A, 1 177 468 of 1 177 468 in C).
  The flood was rate-limited by its own per-name sign-in limit in both (about 2 350 429s).
- **What this means:** C at P2 needs per-cell admission (request and CPU share), and the
  instance sign-in pool needs a per-community share, before B-3 can pass. This is a design
  finding for P2's cells issue, not a spike bug to fix here.

### 10.10 B-11: A versus C at N = 10 under the real limits

| Run | Scenario | RSS avg (MiB) | RSS max (MiB) | CPU avg (%) | CPU max (%) | fan-out p95 (ms) | sign-in p95 | sign-out p95 | Errors |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| A production class | idle | 661.9 | 1618.4 | 1.4 | 22 | - | - | - | 0 |
| A staging class (512M, 50 % each) | idle | 659.1 | 1619.9 | 1.5 | 37 | - | - | - | 0 |
| C free | idle | 134.8 | 337.4 | 0.9 | 7 | - | - | - | 0 |
| C one `MemoryMax=3G` | idle | 134.1 | 328.8 | 0.8 | 8 | - | - | - | 0 |
| A production class | mixed | 1767.1 | 1808.0 | 8.2 | 37 | 3.2 | 158.7 | 1.3 | 0 |
| A staging class | mixed | 1769.3 | 1802.8 | 9.0 | 52 | 5.0 | 393.3 | 2.3 | 0 |
| C free | mixed | 264.5 | 405.6 | 8.2 | 68 | 3.0 | 141.8 | 19.7 | 0 |
| C one `MemoryMax=3G` | mixed | 264.5 | 329.1 | 7.7 | 36 | 2.9 | 137.0 | 20.6 | 0 |

(Mixed here is without voice joins.) Figures only, against D0:

- **Memory:** C holds 10 communities in about 15 % of A's RSS under mixed (265 MiB against
  1 767 MiB); A at N = 10 uses 44 % of the droplet's 4 GB before LiveKit, C 7 %.
- **CPU and latency** are the same under mixed: about 8 % CPU average in both, fan-out p95
  about 3 ms in both. The staging class costs A latency (fan-out p95 5.0 ms, sign-in p95
  393 ms) from its 50 % per-unit CPU cap.
- **Failure behaviour:** no errors, no first failure, every fan-out frame delivered, in all
  eight runs. Neither limit was reached (no conchd near 512M; cellsd far from 3G), so this run
  does not show how either fails at its limit.
- **Sign-out** in C is 20 ms p95 against 1–2 ms: the repair fan-out (§10.8).

### 10.11 Caveats on all of the above

- **A shared, loaded host.** The VM ran on Nick's desktop PC, sharing its disk and CPU with
  other builds and tests: host load average about 12 at the start, up to about 33–43 at times
  (6–9 at the end). Numbers are noisy; differences of a few milliseconds are not results.
  The unexplained 23 s stall in the first C N = 1 run (§10.8) is the clearest sign.
- **The droplet's OS** (Ubuntu 24.04.5) is an assumption; it was not read from the droplet.
- **Voice was not run:** no LiveKit, so mixed has no voice joins and B-8 nothing.
- **C's sign-in is a stand-in** (cellsd's, §10.3): conchd's work, but not the instance
  sign-in P2 will build.
- **C's sign-out runs the repair pass** over every cell, which costs it 20–30 ms at N = 10.
- One run per configuration (two for B-10 at N = 1); no repeats to give a spread.
