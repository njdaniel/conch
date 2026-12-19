# Kept browser sign-in for operators, with step-up for sensitive actions

- **Issue:** [#2888](https://github.com/njdaniel/conch/issues/2888), part of epic [#2257](https://github.com/njdaniel/conch/issues/2257)
- **Owner request:** Nick's clarification of 2026-12-14 ([#2257 comment](https://github.com/njdaniel/conch/issues/2257#issuecomment-7705070126))
- **Status:** Design. Nothing here is approved. No implementation starts until Nick accepts the ADR-012 browser amendment (draft: [`docs/adr/drafts/ADR-012-amendment-browser-kept-sign-in.md`](../adr/drafts/ADR-012-amendment-browser-kept-sign-in.md)), after a `security-reviewer` pass on this design.
- **Builds on:** ADR-009 item 6, ADR-012 and its desktop and phone amendments, the kept-sign-in machinery of open PR [#2879](https://github.com/njdaniel/conch/pull/2879) (`store.KeepSignIn{Client, Device}`, `schema.KeptSignInLifetimes`), and #2855 (a kept sign-in needs proof to decide any approval).

## 0. Summary

Nick signs in as the operator. His second factor is a YubiKey he does not carry. He wants Chrome on his Android phone, and the installed PWA, to stay signed in as that same account for everyday use, and to ask for a fresh proof only before sensitive actions.

This design proposes:

1. **A fourth kept class, `browser`,** using #2879's `KeepSignIn{Client, Device}` path rather than a second system. It is opt-in, operators only, and minted only after both factors. It lasts **7 days idle and 14 days hard**, the Android app's bounds.
2. **The kept secret lives only in an `HttpOnly; Secure; SameSite=Strict` host-only cookie (`__Host-` prefix).** The cookie is set only by `POST /v1/login/totp` and the hand-off redeem, and read and cleared only by `POST /v1/sign-ins/resume`; after sign-out, that resume clears it. Those routes check the request's Origin, `Sec-Fetch-Site` and a custom header. Resume rotates the cookie's secret on every use, detects replay by family (§3.6), and returns a **short-lived access bearer (1 hour) that the page holds in memory only.** Every long-lived connection closes when its token expires (§3.9). Every other route stays bearer-only. "Cookies are never consulted" (`internal/server/auth.go:294-305`) still holds everywhere except those routes.
3. **Two ways to mint one:**
   - **(a)** password + TOTP on the phone itself;
   - **(a2)** a **hand-off from a session that holds a fresh proof.** On his desktop, Nick proves password + YubiKey and gets a one-use 5-minute QR link. He opens it on the phone and enters his password, then confirms the phone's name on the desktop by tapping the number the phone shows. The redeem either mints the kept sign-in or refuses; it never falls back to an ordinary session.

   Either way the second factor is proven at mint, so operator MFA is unchanged.
4. **A server-enforced risk/action matrix** (§5). Today's re-authentication class (`recentAuthRoutes`) stays. A new rule, `reauthKept`, adds the actions Nick named that a kept credential can reach today without proof: owner audit export, archiving or restoring channels and nets, changing channel visibility, renaming other people or setting their avatar, preview-as-member reads, and revoking hooks. A kept sign-in never satisfies recent-auth by itself.
5. **Option (b),** a password-only "member-strength" session on an operator account, is specified exactly (§4.3) but **not recommended.** It removes MFA from access to the operator's identity and private conversations. Narrowing capability per credential also touches role checks spread over 66 files, where a single miss fails open.
6. **Option (c),** passkey step-up on the phone, is the follow-up that lets Nick do sensitive actions from the phone. It needs its own ADR and its own dependency decision.

The choice between (a)/(a2), (b) and (c) is **Nick's** (§8, Q1).

## 1. Audit: browser authentication today

### 1.1 Where the web client keeps its bearer

| What | Where | Lifetime |
| --- | --- | --- |
| A member's password sign-in | `localStorage` key `conch.web.token`, shared by every tab of the origin (`web/src/platform/browser/credentials.ts:1-21`; the place is chosen at `web/src/api.ts:822`) | Renewable, 90 days by default (`schema.DefaultInviteCredentialLifetimeSeconds`, `pkg/schema/invite.go:90`; issued by `IssueLoginCredential`, `internal/server/store/passwords.go:201-235`). It renews on use (`renewCredential`, `internal/server/store/resolve.go`). |
| An operator's sign-in | `sessionStorage`, this tab only (`continueAsOperator`, `web/src/api.ts:836-845`; storage comment at `credentials.ts:1-8`) | 12 h hard, 1 h idle, never renewed (`schema.OperatorSessionAbsoluteSeconds`/`IdleSeconds`, `pkg/schema/auth.go:72-76`; `insertOperatorSessionTx`, `internal/server/store/operator_auth.go:313-329`) |
| A guest's visit | `sessionStorage` (tab) | 2 h idle, 24 h hard (`pkg/schema/guest.go:50-57`) |
| Desktop app | OS vault through desktop main (`web/src/platform/desktop/credentials.ts`); an operator's only when the server marks it `kept` (ADR-012 desktop amendment) | Kept: 14 d idle / 30 d hard |
| Android app (planned, #2857) | Keystore-sealed; biometric on open | Kept: 7 d idle / 14 d hard (#2879) |

**Every fetch sends `credentials: 'omit'`** (`web/src/platform/browser/http.ts:26, 42, 55`). The page never sends or receives a cookie today. The CSP has no third-party script (`script-src 'self'`). That is what the file's comment gives as the reason `localStorage` is acceptable for members (`credentials.ts:6-7`).

> **Existing conflict, noted rather than fixed here.** A member's 90-day renewable bearer already sits in script-readable `localStorage` (#439, decision O1). The issue's rule "no persistent bearer in script-readable storage" is met for the new operator class. Moving members onto the same cookie mechanism is a follow-up (§7, P7 and Q4), not part of #2888.

### 1.2 Credential classes, renewal and bounds

`RequestCredential` (`internal/server/store/resolve.go:66-90`) is what the middleware learns of a credential:

- **Script credential:** no `renew_ms`, no `idle_ms`. `Session = false`, so it is **outside the re-authentication class** (the S15 boundary, `operator_auth.go:517-561`). The CLI's issued credentials, agents and hooks are here.
- **Session:** `Session = renewMs.Valid || idle.idleMs.Valid` (`resolve.go:175-177`). This covers member renewable sign-ins, operator browser sessions, guests and kept sign-ins.
- **Idle-bounded:** guests and operator sessions. A REST request moves the idle clock; a socket does not (`NoteGuestUse`, `internal/server/auth.go:366-371`, review F5).
- **Kept** (`credentials.kept = 1`): a self-made operator credential with `expires_at` as the hard bound and `idle_ms` stored at mint. `renewKeptOperatorSignIn` moves `last_used_at` within the hard bound and audits a renewal once a day (`internal/server/store/kept_sign_in.go:58-110`). #2879 stores each client's bounds on the row (`KeptSignInLifetimes`). Kept credentials cannot be rotated by the operator route (`store.ErrKeptCredentialRotation`, `internal/server/store/credentials.go:28-29, 509`).

A **kept credential is minted only by `CompleteTOTPLogin`** (`internal/server/store/operator_auth.go:212-310`) through `completeOperatorSessionTx` (`kept_sign_in.go:14-36`), and only when:

- the client opted in;
- the startup policy permits it (`CONCHD_OPERATOR_KEEP_SIGNIN`, the `server_mode.keep_operator_signin` column);
- the client is one `KeptSignInLifetimes` accepts.

On main the last check is `keepSignInDevice`, desktop only (`internal/server/login.go:555-564`). #2879 adds android and says outright that **"the browser's declaration … cannot keep a sign-in."** Turning keeping off, or changing the TOTP policy, revokes every `kept = 1` row (`endKeptSignInsTx`, `internal/server/store/mode.go:276-281`).

### 1.3 Reauth proof

- **Route:** `POST /v1/reauth` (`internal/server/routes.go:440`; `handleReauth`, `internal/server/password_recovery.go:560-640`). It takes the password, plus a current TOTP code for an enrolled operator. It refuses setup scope and refuses a script credential with `not_a_session`. It records `recent_auth_until` on **the credential the request came with** for `schema.RecentAuthLifetimeSeconds` = 10 minutes (`pkg/schema/auth.go:82-86`).
- **At sign-in:** an ordinary password+TOTP sign-in is given that proof at once (`kept_sign_in.go:30-34`). A kept sign-in never is.
- **How routes require it:**
  - **The route table:** `recentAuthRoutes` (`internal/server/routes.go:533-602`) is wrapped by `recentAuthGate` inside `guard` (`internal/server/auth.go:387-399`, `internal/server/operator_auth.go:452-561`). The rules are `reauthAlways`, `reauthOnOthers`, `reauthOperators`, `reauthNonOwners` and `reauthOperatorsUnlessLimited`, the last for #2830's limited member links through `proofDeferringRoutes` (`operator_auth.go:477-482`).
  - **The gate passes** for a script credential, an agent, or a standing proof (`operator_auth.go:543-551`).
  - **Store-side checks inside the write transaction:**
    - recovery codes (`internal/server/store/recovery_codes.go:50-56`);
    - device links (`internal/server/store/sign_in_links.go:655-690`);
    - recovery requests (`internal/server/store/recovery_requests.go:250-262`);
    - account-notice dismissal (`internal/server/account_notices.go:108`);
    - approval decisions by a kept credential (`requireKeptRecentAuthTx`, `internal/server/store/passwords.go:1349-1361`, called from `checkDeciderAuthorityTx`, `internal/server/store/approvals.go:617-679`; #2855).
  - **Password change** requires the current password and, for an enrolled operator, a code (`handleChangePassword`, `internal/server/password_recovery.go:363-390`).
- **The admin door** (`POST /v1/admin/actions`) serves the dispatched route through `s.mux` (`internal/server/admin_dispatch.go:127-160`). The mux holds the guarded handlers, so the dispatched route's own `recentAuthGate` applies to the human's credential carried in the context. That gives one enforcement point for REST and the door.

### 1.4 CSRF, CSP and WebSocket authentication

- **CSRF:** bearer header only. `bearerToken` reads `Authorization: Bearer` and "query parameters and cookies are never consulted" (`internal/server/auth.go:294-305`). No cookie means no ambient authority, so cross-site request forgery is structurally impossible today. `/mcp` likewise "honours no cookie or session" (`internal/server/mcp_auth.go:62`). **This design adds the first cookie, so its CSRF defence is new work (§3.3).**
- **CSP:** `webCSP` (`internal/server/static.go:24-31`) is `default-src 'self'; connect-src 'self'; img-src 'self' data: blob:; style-src 'self'; script-src 'self'; object-src 'none'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'`, with LiveKit added to `connect-src` when configured. There is no inline script and no `dangerouslySetInnerHTML` (CLAUDE.md rule 6). Fetch Metadata and Origin are not checked anywhere today.
- **WebSockets:** a browser cannot set a header on a WebSocket. It asks `POST /v1/ws-tickets` (`routes.go:38`) for a one-use 30-second ticket bound to the credential (`internal/server/tickets.go:18-35, 146-178`) and opens `GET /v2/ws`, `GET /v1/events/ws` or `GET /v1/events/person/ws` with `?ticket=`. Those routes take tickets (`routes.go:25-37`; `acceptsTicket` in `auth.go:321-333`).
  - **On redemption** the ticket checks `CredentialLive` and re-reads the principal (`tickets.go:183-230`). A ticket socket carries no `RequestCredential` (`operator_auth.go:503-505`).
  - **While open**, sockets re-check the credential every 30 s (`internal/server/events_ws.go:990`).
  - **Origin:** the upgrade checks it through the library's same-origin rule, plus exact `--allowed-origins` (`internal/server/origins.go:50-58`).
  - **Direction:** sockets carry events from the server only. Every write is REST.

### 1.5 Operator TOTP at sign-in

- **`POST /v1/login`** (`login.go:410-552`): a correct operator password earns only a pending-login challenge, which is bound to the account, the auth generation and an HMAC of the address (`login.go:501-519`). An operator with no confirmed TOTP earns nothing unless password-only is allowed (`login.go:489-494`; ADR-012 `CONCHD_OPERATOR_TOTP=optional`).
- **`POST /v1/login/totp`** (`handleLoginTOTP`, `internal/server/operator_auth.go:99-170`): spends the challenge with the code in one transaction, at most five attempts. A wrong code counts in the name's failure window.
- **Enrolment** happens only on a setup-scoped credential made on the host (`setupScopeRoutes`, `routes.go:509-518`). No full credential, kept or not, can change MFA.
- **Transport:** every password route requires HTTPS or loopback (`passwordRoute`, `login.go:382-395`).

## 2. Conflicts and related work

### 2.1 Rules this amends

| Rule | Where | Change |
| --- | --- | --- |
| "Operator browser sessions remain tab-scoped" | ADR-009 header and item 6 | A kept browser class may outlive the tab, opt-in, operators only |
| "Desktop only" (item 1), and the phone amendment's item 9 "The phone browser stays excluded", plus its Alternatives row "Keep in the phone browser too" | ADR-012 desktop and phone amendments | Superseded for the cookie-held browser class. Item 9's reasoning ("a kept bearer there could be read by any script") holds for a *bearer in storage*, which this design never creates |
| "Cookies are never consulted" | `internal/server/auth.go:294-305` | Stays true for every route but three: `POST /v1/sign-ins/resume` (reads, rotates and clears), and the success branches of `POST /v1/login/totp` and the hand-off redeem (set). `POST /v1/login` never sets it. |
| `KeptSignInLifetimes` "the browser's declaration cannot keep" | #2879 `pkg/schema/auth.go` | Gains `browser`, with a transport of `cookie` (§3.1). The desktop and android classes are refused when the request comes from conchd's own page (§3.3). |
| `credentials: 'omit'` on every fetch | `web/src/platform/browser/http.ts` | Only resume, the keep code step and the hand-off redeem send `credentials: 'same-origin'`; every other call keeps `'omit'` |
| One liveness check per connection | `store.CredentialLive(credID)` at 13 sites (§3.9) | One function taking the credential and the access token, plus a hard close at token expiry |
| Sign-in links cannot target an operator | `signInLinkTargetTx` | Unchanged. The hand-off has its own store path (§4.2) |
| One credential, one bearer | `credentials.token_hash` | A kept browser row is never a bearer. Short access tokens map to it (§3.1) |
| Recent-auth class | `recentAuthRoutes`, `routes.go:533-602` | Adds the `reauthKept` rule (§5) |
| Device links: members only | `handleCreateDeviceLink`, `routes.go:484-489` | Under (a2) an operator may make a one-use *keep hand-off* link, behind a fresh proof |

### 2.2 Related issues

| Issue | Relation | Reuse or overlap |
| --- | --- | --- |
| **#2879 / #2856** (kept Android, server) | **Reuse.** `KeepSignIn{Client, Device}` in `pending_logins.keep_client`, per-row bounds, mint audit naming client and device, `CONCHD_OPERATOR_KEEP_SIGNIN`, the notice, "Kept on \<device\>", revocation on policy change. The browser class is a third client value on the same path. | **Depends on #2879 merging first.** |
| **#2857** (Android app keystore) | **No overlap.** The app remains the better surface on a phone (biometric gate, hardware key). The browser is for when the app is not installed. | None |
| **#2855** (kept sign-ins need proof for any decision) | **Reuse, unchanged.** `requireKeptRecentAuthTx` reads `kept` on the deciding credential row. Access tokens resolve to the kept browser row (§3.1), so the decision check sees `kept = 1` with no approval-code change. An e2e test proves it (§6). | Approval path: test only |
| **#2297** (should deciding a gated admin action need recent auth) | **Overlap, separate decision.** For kept credentials #2855 already answers yes, for every approval. #2297 remains Nick's call for *ordinary* sessions. This design neither needs nor pre-empts it. | None |
| **#2830** (limited operator member links skip reauth) | **Reuse.** A limited link is "limited invites" in Nick's everyday list. `reauthOperatorsUnlessLimited` applies to the kept browser unchanged. | None |
| **#2265** (Permissions V2) | **Overlap of matrix work.** §5 classifies by *credential strength*, not by role or permission. It is the "credential tier" axis V2's action × actor × scope matrix lacks. V2 should adopt §5's tier column rather than redo it. | Coordinate with #2272 (P3) |
| **#2387** (PKCE handoff, in-memory browser session) | **Reuse.** #2387 introduces an in-memory `Place`, `'memory'`. This design needs the same Place for access tokens. Whichever lands first adds it. | Shared web change |
| **#2257 / ADR-018** (recovery) | Reset, recovery codes and `conchd operator recover` bump the auth generation and revoke every credential. Kept browser rows go with them, with no new code. | None |
| **mobile-notifications.md** N5/N6 | Push registrations and channel notification settings are **bound to a credential id** (`internal/server/store/store.go:1256, 1282, 1469`; `notification_channels.go:73-177`). Access tokens must therefore *not* be separate credential rows, or a PWA's push registration would die hourly. §3.1 keeps one stable credential id per kept browser sign-in. | Design constraint |

## 3. Mechanism

### 3.1 Recommended: a kept browser sign-in held in a cookie, exchanged for in-memory access tokens

**The record.** A kept browser sign-in is one row in `credentials`, through #2879's path:

- `kept = 1`, `kept_client = 'browser'` (a new column; the pending login already records the client), `device_name`, `idle_ms` = 7 days, `expires_at` = mint + 14 days;
- self-made (`madeBySelf`), as every kept sign-in is.

**Its `token_hash` is never a bearer.** The middleware's `resolveCredential` refuses a `kept_client = 'browser'` row presented as `Authorization: Bearer`. Instead the row carries:

- a **resume secret** (hash only), held by the browser in the cookie;
- a table `credential_access_tokens (id, credential_id, token_hash, expires_at, revoked_at)`.

**Access tokens.** Each resume mints an access token, a normal-looking `conch_…` bearer valid for **1 hour, non-renewable**. A kept sign-in holds at most 8 live tokens.

- **Tabs share one token.** The page's tabs talk over a `BroadcastChannel` (same origin, memory only, nothing written to storage). A tab that needs a token first asks the others; one holding a token with more than 10 minutes left hands it over. Only when none answers within 200 ms does the tab resume. One browser therefore normally holds one or two live tokens however many tabs are open, and tabs never take tokens from each other.
- **Eviction at the cap.** When a ninth token is minted, the server revokes, in order: a token bound to no live connection or voice participation, oldest first; only if every token is bound, the oldest bound one. The second case needs more than 8 tabs that failed to share, and costs one tab a reconnect. It cannot cycle, because the tab that lost its token asks the channel before it resumes.

Sharing over the channel gives script nothing it lacked: script in any tab of the origin can already call resume (§3.4).

`resolveCredential` gains a second lookup. A token found in `credential_access_tokens` resolves to its **parent** credential, with all of the parent's checks:

- revoked, disabled, auth generation, hard and idle bounds;
- the access token's own `expires_at` and `revoked_at`.

The `RequestCredential` the middleware sees is therefore the parent's: same id, `Kept = true`, `Session = true`. As a result, with no change to their code:

- the recent-auth gate, #2855's decision check, push registrations, notification settings and the sign-ins list all key on one stable credential id;
- the parent's idle clock moves on use exactly as a kept desktop's does.

**The cookie.**

```
Set-Cookie: __Host-conch-keep-<instance>=conch_keep_<family>.<secret>; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=<seconds to hard expiry>
```

- **`__Host-`** forces `Secure`, `Path=/` and no `Domain`, so the cookie is host-only.
- **`<instance>`** is 8 hex characters of a random per-store id. It stops two honest instances that share a host name from overwriting each other's cookie (§3.8).
- **`<family>`** is a random 16-byte handle, base64url, fixed for the life of the kept sign-in. It names the row (unique index) and lets replay detection work exactly (§3.6).
- **`<secret>`** is 32 random bytes, base64url, rotated on every resume. The `conch_keep_` prefix means it can never be mistaken for a bearer.

**Who touches the cookie.** Exactly three routes:

- **set:** the success branch of `POST /v1/login/totp` (option a), and of the hand-off redeem (option a2, §4.2);
- **read, rotate and clear:** `POST /v1/sign-ins/resume`. It is also the **only** route that clears the cookie (§3.10).

`POST /v1/login` never sets it. That route issues credentials only to members and to password-only operators (`login.go:523-551`), and neither may keep a browser sign-in.

**The exchange: `POST /v1/sign-ins/resume`** (an exempt route, with its own authentication):

1. **Rate limit** before reading the body or touching the store. Resume has **its own limiter**, not the login limiter, so a page reload storm cannot lock anyone out of signing in, and sign-in failures cannot block resume. It has two buckets:
   - **per client address:** 60 a minute, burst 20;
   - **per family:** 10 a minute, burst 5. This is read from the cookie's handle in memory, before any store access.

   A refusal is 429 with `Retry-After`.
2. **Request checks** (§3.3). Any failure gets 403 `resume_refused` and leaves the cookie alone.
3. **Read** the one cookie named for this instance and parse `family.secret`. If it is absent or malformed, answer 401 `unauthenticated`, **with no `Set-Cookie`**.
4. **Look the family up with a plain read first.** An unknown family, or a malformed value, is answered from the read alone (401, no `Set-Cookie`) and costs no write lock. **A known family always goes on to the write,** whatever secret it presents. A known live family with a secret that is neither current, an outstanding successor nor just retired is the **replay**, and the replay's revocation, audit and notice are writes (§3.6).
5. **In one IMMEDIATE transaction:**
   - re-read the row and re-apply §3.6's rule to the secret;
   - check the row as a bearer would be checked: kept browser, not revoked, principal enabled, generation current, inside the hard and idle bounds, both host settings still on, and §3.8's Host rule;
   - issue a successor secret;
   - mint an access token;
   - move the idle clock (the renewal audit runs once a day, as `renewKeptOperatorSignIn` does).
6. **Answer** `200` with `ResumeResponseV1 {principal, credential, token, token_expires_at}`, `Cache-Control: no-store`, and `Set-Cookie` holding the successor.
7. **No recent-auth proof** is minted, carried or extended by a resume. Ever.

**The page.**

- **On load** (and on any 401) the browser platform calls resume, under `navigator.locks.request('conch-resume')`, so that tabs take turns. The lock is a convenience, not a guarantee. It is released when a page dies mid-request, so the server's rule (§3.6) must make any order of duplicate requests safe on its own. The page keeps the access token in a `'memory'` Place (#2387).
- **On `409 resume_retry`** it waits for the lock and resumes again. The browser then sends whatever the jar holds now.
- **About 5 minutes before `token_expires_at`** it resumes again.
- **Before the old token expires** it re-tickets every socket with the new token and rebinds its voice participation (§3.9). At the old token's expiry, the server closes whatever is still bound to it.
- **The access token never touches** `sessionStorage`, `localStorage`, IndexedDB, the Cache API or a URL.

**Why this shape:**

- **No persistent secret is reachable from script.** The resume secret is `HttpOnly`. The only script-visible secret lasts an hour.
- **The cookie is ambient on three routes.** CSRF defence is their job, not every route's (§3.3).
- **The access token is a bearer.** Every existing route, the ticket path, the admin door, CLI parity and the API's contract keep working unchanged. The cookie is a *way to obtain* a bearer, not a new kind of authentication on 200 routes.
- **Stable credential id.** Push, notification settings, the sign-ins list, revocation and approvals reuse what exists.

### 3.2 Alternatives considered

| Option | For | Against | Verdict |
| --- | --- | --- | --- |
| **A. Persistent bearer in `localStorage` or IndexedDB** (as members today) | No server change | Any XSS, or any extension with access to the page, reads it and replays it for days. Forbidden by the issue. ADR-012's phone amendment item 9 rejected it. | Rejected |
| **B. Classic session cookie on every request** | Familiar; no exchange step | **Every state-changing route becomes CSRF-exposed and needs an Origin check plus a custom header.** The bearer-only invariant goes. Cookie-authenticated WebSocket upgrades bring cross-site WebSocket hijacking back. Old clients and the admin door's dispatch need a second auth path. A missed check on one route fails open. | Rejected |
| **C. Cookie-held kept secret, exchanged for in-memory access tokens** (§3.1) | Three cookie routes; no persistent script-readable secret; reuses #2879 and every existing route | Adds an exchange route, an access-token table, a family record and a liveness change on every long-lived connection; page loads cost one extra request | **Recommended** |
| **D. Non-extractable WebCrypto key in IndexedDB, signing a resume challenge (DPoP-like)** | Script can *use* the key but not export it, so a copied cookie is useless without the key | It strengthens C against cookie theft (profile copy, root), not against XSS. It adds a signature check to the server (ECDSA P-256 in Go's standard library). | **Follow-up hardening of C** (P8), not v1 |
| **E. Chrome Device Bound Session Credentials (DBSC)** | Browser-native key binding | Chrome-only, and not available on Android Chrome as far as we know **[unverified; check at P8]** | Watch |
| **F. Passkey as the session** (WebAuthn every open) | Phishing-resistant | It is option (c) of §4. It needs a WebAuthn implementation, deferred in ADR-009 item 5. | Follow-up (§4.4) |

### 3.3 CSRF defence

The cookie is set only by `POST /v1/login/totp` and the hand-off redeem, and read only by `POST /v1/sign-ins/resume` (§3.1). Each of these requires **all** of the following before anything about keeping happens (fail closed):

1. **Method POST** with a JSON body (`{}` for resume).
2. **`Sec-Fetch-Site: same-origin`.** A request without the header is refused, and so is `same-site` (a sibling host name) or `cross-site`. Chrome (76+), Firefox (90+) and Safari (16.4+) send it, so Chrome on Android always does. A browser that does not send it simply cannot keep.
3. **`Origin` equal to conchd's own origin as the browser names it,** checked against `Host` alone:
   - `https://<Host>` exactly;
   - or `http://<Host>` only when the host is a loopback name or address (the e2e server).

   The scheme is **not** taken from `secureTransport` (`internal/server/clientaddr.go:185-198`). That function also counts a plain-HTTP loopback peer as secure, and a loopback peer is how every proxied instance reaches conchd. Caddy preserves Host (`ops/deploy/Caddyfile:3`). `--allowed-origins` (the Vite dev server) is **not** honoured here.
4. **A custom header, `Conch-Keep: 1`.** It makes the request non-simple, so a cross-origin page would need a CORS preflight, which conchd never answers (there is no `Access-Control-*` anywhere).
5. **`SameSite=Strict`** on the cookie, so a cross-site context never sends it at all.

**When a check fails:**

- **On `POST /v1/login/totp`** the sign-in is **not** refused. It answers the ordinary 12 h / 1 h session with `kept: false`, as #2879 does for an unknown client. This also blocks **login CSRF**: an attacker cannot plant their own kept cookie in someone else's browser.
- **On the hand-off redeem** it is a refusal (§4.2).
- **On resume** it is 403 `resume_refused`, audited like other refusals, never with the secret.

**The reverse check: the other kept classes stay out of the browser.** Suppose a login step carries `client: "desktop"` or `client: "android"` with `keep`, and *also* carries Fetch Metadata and an `Origin` equal to conchd's own. That request comes from a page on conchd's origin, not from desktop main or the app. It gets no keep: the ordinary session, `kept: false`. Otherwise a page could obtain a 30-day kept bearer in JSON, where script can read it.

Every other route keeps reading only `Authorization`. A route-table test sends the cookie alone to every non-exempt route and expects 401.

**Siblings.** A sibling host name (`other.gankbears.com`) cannot set or read a `__Host-` cookie for ours. It can still **evict** it by filling the parent domain's jar until the browser drops old cookies. That is denial of service only, and a fresh sign-in fixes it.

**WebSockets are not affected.** Authentication stays ticket or bearer, so a cross-site page cannot ride the cookie into a socket. The library's Origin check stays.

### 3.4 XSS exposure, under `script-src 'self'`

**This is a real widening, not parity with today.** Today an operator's token belongs to one tab. Script injected into another tab, or after that tab has closed, cannot use it. With a kept browser sign-in, **any same-origin script in any tab, at any time in the 14 days, can call resume and mint access tokens** for as long as it runs.

**Proofs are shared, too.** A recent-auth proof is recorded on the parent credential, so a proof Nick makes in one tab covers every live access token of that sign-in for its 10 minutes. That includes a token held by script in another tab. Q14 proposes binding the proof to the access token instead.

**What XSS still cannot do:**

- read the resume secret (`HttpOnly`);
- keep access once the script stops, beyond the 1-hour token, or beyond §3.9's hard close for anything long-lived;
- satisfy recent-auth itself. It cannot reach any action needing fresh proof (§5) without the password and code, except inside a proof window Nick has just opened (Q14);
- decide approvals without a proof (#2855).

**Defences stay as they are:**

- the CSP (no inline script, no third-party origin, `base-uri 'none'`, `frame-ancestors 'none'`);
- no `dangerouslySetInnerHTML`;
- `eslint` rules.

P4 adds a `Trusted-Types` report-only header as cheap defence in depth. Report-only blocks nothing, so nothing breaks.

**Browser extensions.** On a desktop browser, an extension with the `cookies` permission and host access can read `HttpOnly` cookies. That residual is accepted and documented: on a desktop, use the desktop app. **Chrome on Android has no extensions**, so this vector does not apply to Nick's case.

### 3.5 Shared devices

**Opt-in, unticked by default.** The box is shown **on the TOTP code step only**, which only an operator with an authenticator reaches; members never see it. It is shown only when the page's origin passes §3.8's Host rule. The text:

> **Keep me signed in on this browser**
> Only on a phone or computer that you alone use. Anyone who can open this browser can read your conversations and act as you for up to 14 days, or until you sign out. Changing permissions, issuing sign-ins and other sensitive actions will still ask for your password and code.

**After signing in:**

- the header's account menu shows "Kept on this browser · Sign out of this browser";
- **Your sign-ins** lists it as "Kept in browser on \<device name\>";
- the in-app notice on mint (#2879's `operator_sign_in_kept`) tells the operator's other sessions.

**Device name.** The client supplies it from a short editable field, defaulting to "Browser". The server validates it with `ValidateDisplayName` and never parses the User-Agent.

### 3.6 Theft, replay and rotation

**Why the earlier rule was replaced.** It kept a current secret, a previous secret and a 4-entry ring of retired secrets, and review found it defeatable two ways:

- **Ring flush:** a thief who resumes six times pushes the owner's copy out of the ring, so its next use looks "unknown" and nothing is revoked.
- **Grace fork:** while the owner's successor is still unpresented, a thief presenting the old secret is accepted.

The rule below replaces it. It needs no ring, because the cookie names its family.

**State per family** (one kept browser sign-in; only hashes are stored):

- **`current`:** the last secret that was **presented** and accepted. "Seen" means presented, never merely issued.
- **`successors`:** secrets issued since `current` was presented that have not been presented yet, **at most 4**. Issuing a fifth retires the oldest unpresented one into `recently_retired`: `resume_retry` for 60 seconds, a replay after that.
- **`recently_retired`:** secrets retired in the last 60 seconds, with the time of retirement. Swept after that.

**Presenting `family.secret`:**

| Secret presented | Result |
| --- | --- |
| **an outstanding successor** | Accept. It becomes `current`. Every other successor, and the old `current`, is retired into `recently_retired`. A new successor is issued and a token minted. |
| **`current`**, with or without successors outstanding | Accept as a **retry**: a response that was lost, or a tab that sent before another tab's answer landed. As for every accepted resume, a new successor is issued and set in the cookie, and a token minted. `current` stays as it is. If the 4 outstanding successors are already full, the **oldest unpresented successor is retired**: for 60 seconds it gets `resume_retry`, and after that it counts as a replay. |
| **a secret in `recently_retired`** | **409 `resume_retry`**: no token, no revocation, no `Set-Cookie`. Two requests from one browser can carry different secrets when the jar changed between them, and the loser of that race must not sign Nick out. The page retries with whatever the jar holds now. |
| **any other secret under a known, live family** | **Replay.** In the same transaction, revoke the kept browser sign-in and its access tokens. Audit `kept_sign_in_replay` (no secret). Post the account notice "A kept browser sign-in was ended because its key was used twice". Answer 401 and clear the cookie. |
| **a known family that has ended** (revoked or expired) | 401 and clear the cookie. |
| **an unknown family, or a malformed value** | 401 with **no** `Set-Cookie`. It may be another instance's cookie, or a stale one from before a reset. |

**Why a thief is detected, in either order.** Say the thief copied secret C.

- **The owner resumes first.** C yields successor S1 for the owner. The thief then presents C and gets successor S2: a retry, because S1 has not been presented yet. Whoever presents their successor next wins. The other's successor is retired, and once it is more than 60 seconds old, presenting it is a replay: the sign-in ends.
- **The thief resumes first.** The same, with the roles swapped.

**How long a fork lasts.** Both copies carry on until either side presents a successor the other did not hold. From then on, the other side's next resume is a `resume_retry` for 60 seconds and a replay after that, and the sign-in ends. While the owner is active that is at most about an hour, because the owner's page resumes at least once per access token. A thief who keeps presenting only the copied secret is a retry each time, so the thief is caught at the owner's next resume. If the owner never comes back, the thief holds the sign-in to its 7 / 14-day bounds, as with any stolen cookie (Theft paths, below). ADR item 4's security row says the same.

**Two false revocations remain,** and both are accepted:

- **A request delayed more than 60 seconds** in the network, carrying a secret that has since been retired. Its arrival is a replay.
- **A cookie jar restored after the browser was killed,** holding a secret older than the one the server last accepted. Mobile browsers can do this after an out-of-memory kill.

Each ends the sign-in with an account notice, and Nick signs in again. Neither leaks anything.

**Why a flaky network does not sign Nick out:**

- **A lost response.** The page's next resume still carries C, which is `current`, so it is a retry and is accepted.
- **Duplicate requests with the same secret,** in either order: a retry after an abort, a reload, or a page killed mid-resume. Each request finds its secret either `current` or an outstanding successor at the moment it is read, so each is accepted.
- **A race between different secrets from the same jar.** The loser gets `resume_retry`, never a revocation.
- **What the page does with a 409.** It retries with backoff (0.5, 1, 2, 4, 8, 16, 30 seconds, about 70 seconds in all) until it gets an answer other than 409. It **never falls through to the sign-in form** on a 409, because the jar will hold the winning secret within a moment. Only a 401 shows the form.

**A new sign-in replaces the old one on the same browser.** When the `/v1/login/totp` success branch or the hand-off redeem mints a kept browser sign-in, and the request carries a cookie naming a live family **of the same principal**, that family is revoked in the minting transaction. A browser therefore holds one kept sign-in per instance, and signing in again never leaves an orphan running to its 14 days. A cookie naming another principal's family is left alone; it is overwritten by `Set-Cookie`, and that family ends at its idle bound.

**Theft paths:**

- **Network:** `Secure`, HSTS (added per instance by `ops/deploy/add-instance.sh:845`) and HTTPS-only password routes.
- **Script:** `HttpOnly`, with §3.4's widening.
- **Cross-site:** §3.3.
- **A copy of the browser profile, or root on the phone:** not defended in v1. This matches the phone amendment's rooted-phone row. The risk is bounded by 7 / 14 days, by the fork detection above once both copies are used, and by revocation. P8's key binding (option D) would close it.

### 3.7 Idle and hard bounds

| Class | Idle | Hard | Storage | Gate on open |
| --- | --- | --- | --- | --- |
| Ordinary operator session (today) | 1 h | 12 h | `sessionStorage` (tab) | none |
| Kept desktop (ADR-012) | 14 d | 30 d | OS vault | none |
| Kept Android app (phone amendment) | 7 d | 14 d | Keystore, TEE or StrongBox | biometric or device credential |
| **Kept browser (proposed)** | **7 d** | **14 d** | `HttpOnly` cookie in the browser profile | none (the phone's screen lock only) |
| Access token (proposed) | n/a | **1 h** | page memory | n/a |
| Member password sign-in (today) | n/a | 90 d, renewing | `localStorage` | none |

**Why 7 / 14 days:**

- **The phone's risk:** a phone is lost as easily in a browser as in the app, so the window should be the phone amendment's.
- **The weaker storage:** the browser lacks the app's biometric gate, which argues for *shorter*.
- **The smaller reach:** the kept browser class reaches *less* than the app's kept sign-in, because §5 adds `reauthKept`.
- **The cheap hand-off:** re-minting through the hand-off (a2) is a 30-second task at the desk.

3 / 7 is the conservative alternative (Q2). The hard bound is never extended: at day 14, Nick mints again.

### 3.8 Per-instance isolation

- **Different host names** (`conch.gankbears.com`, `staging.gankbears.com`, each instance's own domain from `ops/deploy/add-instance.sh`): fully isolated. `__Host-` cookies are host-only and never sent to a sibling or parent domain.
- **Same host name, different ports:** **cookies ignore ports.** The browser sends instance A's cookie to anything else on that host name. The `<instance>` suffix stops an *honest* neighbour from overwriting A's cookie by name, but a *hostile* one still receives it. Today's `localStorage` *is* isolated by port, so this would be a regression for that layout.
- **Same origin, different paths:** one security origin. Scripts, `localStorage` and service workers are already shared, so no cookie attribute can separate them. Unsupported; `Path=/` is required by `__Host-` anyway.

**The rule is decided from the request at mint, at hand-off redeem and at every resume.** A startup warning cannot see the port: instances sit behind Caddy, and conchd listens on loopback. conchd refuses to keep when:

- `Host` carries an explicit port other than 443, unless the host is a loopback name or address (the e2e server); or
- the configured LiveKit URL's host name equals the request's host name. Another service then shares the host name and would receive the cookie.

A refusal at mint gives the ordinary session; at resume, 403 `resume_refused`.

**The stated requirement** (`docs/deploy.md`, ADR item 8): *the host name serves nothing but this conchd.* Neither rule can see a second service on the same host name, on any port: behind another path of a proxy, or on a port the rules do not look at (a `__Host-` cookie is sent to every port of the host). The project's deploy tooling never makes that layout. A self-hoster who does is told it is unsupported.

### 3.9 Long-lived connections: tickets, sockets and voice

**One liveness function.** Every long-lived connection re-checks `store.CredentialLive(ctx, credID)` today. It becomes `store.CredentialLive(ctx, store.CredentialRef{ID, AccessTokenID})`. It checks the parent as now. When `AccessTokenID` is set, it also checks that the access token is unrevoked and unexpired.

**Where it applies.** Every site moves to the new function, with the ref recorded when the connection opened, from the bearer or from the ticket:

- `internal/server/tickets.go:199` (ticket redemption);
- `internal/server/ws.go:222, 555, 580`;
- `internal/server/events_ws.go:724, 960-965, 990`;
- `internal/server/person_stream.go:527`;
- `internal/server/voice_ws.go:55, 194`;
- `internal/server/voice_occupancy.go:399, 529`;
- `internal/server/voice.go:315`;
- `internal/server/translation_jobs.go:351` (a waiting translation job's callers);
- `internal/server/mcp_auth.go:658` (`mcpStillAuthenticated`, the long-poll recheck of `await_decision`);
- `internal/server/store/private_call.go:175-183` (DM-call endpoints, below), through the same `CredentialRef`.

**Tickets** name both ids.

**A hard close at token expiry.** Every connection opened through an access token gets a timer for that token's `expires_at`, besides the 30-second recheck, so it ends on time rather than up to 30 seconds late. A connection opened with an ordinary bearer has `AccessTokenID = 0` and behaves exactly as today.

**The page** re-tickets each socket with its new token before the old one expires ("make before break"). Event replay already covers the gap.

**Voice and DM calls are bound to the access token, not the parent** (recommended, Q15). Otherwise a token stolen by script could join a call and keep listening until the sign-in ends, up to 14 days.

- **Today:** a voice participant is bound to the credential that joined (`voice.go:315` and the occupancy rechecks). A DM call's endpoints are bound the same way: `privateCallCredentialLive` (`store/private_call.go:175-183`) checks each endpoint's credential, and `privateCallStillAllowed` (`store/private_call_lifecycle.go:48-58`) ends the call when one is no longer live. For a kept browser sign-in, both would be the parent.
- **The change:** joining a room, and placing or answering a DM call, records the access token beside the credential. `privateCallCredentialLive` takes the same `CredentialRef` and also checks the token.
- **Rebind proves possession of the old token.** A new route, `POST /v1/voice/rebind`, is authenticated with the **newer** access token and carries the **old** access token in its body, with the room or DM call it names. It succeeds only when:
  - both tokens belong to the same parent;
  - the old token is unrevoked and unexpired;
  - a live holder **bound to that old token** is in the named room or call.

  Only that one holder moves to the newer token, without leaving. Another tab's holder, bound to another token, is untouched. Without the old token, a token taken by script cannot pull the owner's live call onto itself. The old token is a secret in a body: never logged, and compared by hash.
- **Expiry without a rebind removes one holder, never the room.** Today, any room holding a holder that is no longer valid is renamed, and every member reconnects (`voicePoller.rotateInvalid`, `voice_presence.go:2466-2477`). Token expiry must not do that. At the hard close, the expired token's holder is handled as a **leave**: its occupancy row ends and LiveKit is asked to remove that one participant identity. The validity check treats a holder whose access token expired as departed, not as invalid, so expiry never rotates the room. Revocation of the parent still takes today's path. A DM call whose endpoint's token expires without a rebind ends as a hang-up by that endpoint.
- **Push registrations stay bound to the parent** (`push_registrations.go:103`, through `notificationCaller`). They carry notifications, including call ringing, which every tier may receive, and they end with the parent. They grant no media.
- **The test (§6):** a call and a DM call each survive the hourly refresh with the rebind; each ends for that holder alone at expiry without it, and the room is not renamed; a rebind with a wrong, expired or other-parent old token is refused and moves nothing.
- **If Nick prefers parent-bound voice,** the ADR must say so: a taken token then keeps a call until the sign-in is revoked or expires.


The cookie is never read on an upgrade.

### 3.10 Revocation and the sign-ins list

Each of these revokes the kept browser row, its family and every access token, in the same transaction:

- `DELETE /v1/credentials/mine/{id}` (revoke from another session);
- **Sign out everywhere** (`POST /v1/principals/{id}/credentials/revoke-all`);
- an owner's revoke (`DELETE /v1/credentials/{id}`, `reauthAlways`);
- disable;
- **a password change** (`PUT /v1/password/mine`), a password reset, a recovery code, or `conchd operator recover` (each bumps the auth generation);
- `CONCHD_OPERATOR_KEEP_SIGNIN=off`;
- the browser setting turned off (Q3);
- a TOTP policy change (`endKeptSignInsTx`);
- a replay (§3.6).

Sockets and voice end through the existing `credentialRevoked` path.

**Clearing the cookie.** Only resume clears it: `Set-Cookie: __Host-conch-keep-<instance>=; Max-Age=0` on a resume that names a known family that has ended, including a replay. It is never sent for an unknown family (§3.6).

Sign-out and a password change are ordinary bearer calls, sent with `credentials: 'omit'`, so a `Set-Cookie` on their answers would be ignored. They end the sign-in on the server instead:

- **sign-out in this browser:** `DELETE /v1/credentials/current` with an access token revokes the **parent**, not just the token;
- **a password change made with a kept browser access token** ends the sign-in (it bumps the auth generation).

The page then sends one `POST /v1/sign-ins/resume`, which answers 401 and clears the cookie. If that request is lost, the cookie that stays behind names an ended family: it opens nothing, and the next resume clears it. This keeps every cookie route same-origin-checked and leaves the bearer routes cookie-blind.

**The replay notice.** Dismissing it from a kept credential needs a recent-auth proof, through the store-side check `account_notices.go:108` already uses. A thief cannot hide the warning.

**Listing.** `GET /v1/credentials/mine` lists the parent once, with `kept: true`, `device_name` and the client. Q11 decides whether `kept_client` goes on the wire or the label carries it. Access tokens are never listed.

### 3.11 Compatibility

- **Old clients** (desktop, CLI, `conch-voice`, the spike apps, scripts) never send `client: "browser"` and never send the cookie. Nothing changes for them.
- **An old server** sees `client: "browser"` as unknown, as #2879 specifies. It answers an ordinary session with `kept: false`. The new web client then falls back to the tab session and says "This server cannot keep you signed in."
- **The desktop app** runs the same web bundle with the desktop platform (`web/src/platform/desktop/credentials.ts`). Only the *browser* platform implements resume, so desktop never asks for a cookie.
- **Members:** unchanged (`localStorage`) until the follow-up (P7).
- **The PWA:** the installed PWA on Android shares Chrome's cookie jar, so a sign-in kept in Chrome carries into the PWA and back. The start URL `/app/` loads, and the page resumes.
- **The service worker** holds no credential and has no `fetch` handler (`web/public/sw.js:1-16`). It is unaffected; it must keep making no requests.
- **Navigation:** a notification click opens the client from our own worker, and a link from another app is a top-level navigation. Either way, the resume `fetch` runs *after* the page has committed on our origin, so it is same-site and the `Strict` cookie is sent. Playwright covers arriving from a cross-site link (§6).
- **Incognito** and "clear on exit" lose the cookie at close, as expected.

## 4. The big question: the second factor on the phone

Today an operator's browser sign-in needs password + TOTP (`login.go:489-519`). Nick's codes are on a YubiKey he does not carry. The options:

### 4.1 Option (a): kept browser sign-in, minted after password + TOTP on that browser

- **How:** exactly §3. Nick signs in on the phone once with password + code; the cookie lasts up to 14 days.
- **Cost:** the YubiKey once per 14 days, **on the phone.** That needs a YubiKey with NFC and the Yubico Authenticator app, or the codes on another device. Nick has said he does not carry it.
- **Security:** MFA at mint, unchanged.

### 4.2 Option (a2): the same class, minted by a hand-off from a proven session (recommended with (a))

**How it works:**

1. **Start on the desktop.** In a session that holds a fresh proof, Nick chooses **Sign in your phone**. The session is either his desktop app's kept sign-in after `POST /v1/reauth` with password + YubiKey, or an ordinary password+TOTP browser session on the desktop. The server records the **creating credential** with the link.
2. **The server makes a keep hand-off link.**
   - It is one use, lives 5 minutes, and is hashed at rest.
   - It is bound to the operator, its purpose, the auth generation and the creating credential.
   - It is a new purpose, `keep_handoff`, in the sign-in-links table, but with **its own store path**: `CreateKeepHandoff` / `RedeemKeepHandoff`. The general redeem's `signInLinkTargetTx` keeps refusing operator targets, unchanged.
   - It is shown as a QR code and a link. **The code travels in the URL fragment** (`/app/#/keep/<code>`), so it never reaches a server log, a proxy or a `Referer`. The page takes it out of the address at once, as `takeLinkFromAddress` does for sign-in links.
3. **Redeem on the phone.** Chrome opens the link. The page asks for **the operator's password** and a device name, then calls `POST /v1/sign-in-links/keep/redeem` with `{code, password, keep: true, client: "browser", device_name}`.
4. **Confirm on the desktop, by number matching.** When the redeem passes the code and password checks, the server draws a **two-digit match number** and the phone shows it while it waits. The desktop shows "Keep a sign-in on **\<device name\>**?" with **three numbers**, one of them the phone's. Nick taps the number his phone shows; a wrong tap cancels and spends the link. The phone's request waits on this answer, with a 2-minute limit. Nothing is minted until the desktop confirms, so a stolen QR code redeemed somewhere else shows up as an unexpected device name **and** a number Nick's phone is not showing. Confirming is a request from the creating credential, which must still hold its proof. The match number is not a secret factor; it ties the confirmation to the phone in Nick's hand.

**The redeem has exactly two outcomes:** a kept browser row with the cookie and **no** recent-auth proof, or a refusal (`404 sign_in_link_invalid`, the uniform answer). It never falls back to an ordinary operator session. A fallback would hand the phone a proof and a bearer script can read, both of which this design exists to avoid.

**It refuses, in this order, before minting:**

1. **`passwordRoute`:** authentication is on, and the request came over HTTPS or loopback.
2. **The per-address budget** (the sign-in-link redeem budgets).
3. **§3.3's checks** (Fetch Metadata, Origin, `Conch-Keep`) and **§3.8's Host rule.**
4. **`keep` and `client: "browser"`.** Either missing is a refusal.
5. **The code**, looked up by hash: it must exist, be unspent and unexpired, have the `keep_handoff` purpose, and still be **live on its creating credential** (not revoked or expired). This comes **before any password hashing**, so a wrong or spent code costs no Argon2id work.
6. **The password**, through the usual verification. A wrong password **spends the link** and counts in the name's failure window.
7. **In the minting transaction, re-read:**
   - the operator is enabled, not hidden, still an operator;
   - the auth generation equals the link's;
   - **TOTP is enrolled and confirmed** (re-read here, not taken from the link);
   - `CONCHD_OPERATOR_KEEP_SIGNIN` and `CONCHD_BROWSER_KEEP_SIGNIN` are both on;
   - the creating credential is still live;
   - the desktop has confirmed, with the matching number.

**Factors at mint:**

- the password, entered on the phone;
- possession of the YubiKey, proven on the desktop within the last 10 minutes;
- the desktop session itself, which must also confirm.

So a QR code seen over Nick's shoulder is useless without the password and the desktop's confirmation. A phished password is useless without a fresh desktop proof.

**Cost:** a visit to the desk with the YubiKey once every 14 days. The YubiKey is never needed on the phone.

**Other rules:**

- **Making the link** is in the re-authentication class (`reauthAlways`). An operator without TOTP enrolled is refused at **both** ends: the make and the redeem.
- **At most one open hand-off link per operator.** Making a new one closes the old.
- **Audit** records make, confirm, redeem and each refusal, never the code.

**A new web dependency.** The desktop has to *draw* the QR code. No QR encoder is in `web/package.json` today, so one needs Nick's sign-off and a line in `web/deps-allowlist.txt`. The alternative is a small in-repo encoder. **Either way the QR code is rendered locally,** in the page, from the link it already holds. It is never sent to a remote QR service, an image URL or anything outside conchd: the link is a sign-in secret. Until an encoder is chosen, the link alone works: copy it, or send it to yourself (Q16).

### 4.3 Option (b): a member-strength, password-only session on an operator account

**What it is.** The password alone signs the operator in as a credential whose authority is capped at member level until he steps up. To be safe the server must enforce **all** of the following:

1. **A new credential scope, `everyday`** (`schema.CredentialScope`; the `scope` column exists).
   - **Minted by** `POST /v1/login` for an operator with TOTP enrolled, only when the request asks `strength: "everyday"` and the host allows it (a new setting, off by default).
   - **Lifetime:** at most the kept browser bounds; cookie-held as §3.
   - **Never minted on a server that requires TOTP**, unless Nick explicitly says so (it is MFA removal for this class).
2. **Route allowlist, default deny.** Like `setupScopeRoutes` (`routes.go:509-518`), the middleware lets an `everyday` credential reach only an `everydayScopeRoutes` set: the routes a member can use. A route added later is closed to it unless listed. No `accessOperator`, `accessOwner` or `accessPermission` route is listed.
3. **Capability ceiling inside allowed routes.** Allowed routes still branch on role. Three places must apply the ceiling:
   - **`isOperator(caller)`** has 16 call sites. The middleware must put a narrowed `Principal` (role member, no owner mark) into the context.
   - **`can()` / `store.Permitted`** must read a ceiling from the context (`store.WithCeiling(ctx, RoleMember)`). So must **`permittedTx`, `requireActorPermissionTx` and `forbidOwnerTx`**, which re-check in the write transaction by principal id.
   - **Visibility predicates** must see the ceiling: `channelSightFor` (`auth.go:228-249`) answers "all channels" to a holder of `manage_channels`; the audience functions in `store/audience.go`; the directory's `scope=all`; and socket admission for channels the operator is not in.

   Role or owner checks span 66 files today. Each needs a differential test: an `everyday` operator must behave exactly like a member with the same memberships.
4. **Step-up:** `POST /v1/reauth` with password **and TOTP** on an `everyday` credential sets `recent_auth_until` and `elevated_until` (10 minutes, the same lifetime). Until then the ceiling is lifted and the recent-auth gate is satisfied. The ceiling comes back when the window ends, mid-session, with no new sign-in. A password-only step-up must not lift it, or (b) becomes password-only operator access.
5. **Approvals:** an `everyday` credential decides nothing that needs operator permission (the ceiling). #2855's rule applies as for any kept credential.
6. **Admin door:** the dispatched route sees the ceiling through the context.
7. **Audit:** every row made by an `everyday` credential carries `strength=everyday`, so an investigation can tell.
8. **Wire:** whoami's `AuthStateV1` gains `ceiling: "member"` and `elevated_until`, so the client hides admin UI. The client is never the enforcement.

**Why it is not recommended:**

- **It is MFA removal for everyday access.** The password alone reaches the operator's DMs, every private channel he is a member of (as operator he is often in many), and the right to post as the operator. A phished or reused password lets someone impersonate the server's administrator to every member, who cannot tell from the UI. ADR-012 accepted that trade only for servers set to `optional`, by Nick, on the host, for all operators. This would make it per-account and silent.
- **It fails open on a single miss.** The ceiling must hold across 66 files and in store transactions. One missed `isOperator` or visibility branch is a privilege leak to a password-only credential, and new code keeps adding role checks. Option (a)/(a2) needs **no** narrowing: its weakest credential still carries the full second factor at mint.
- **Step-up still needs TOTP**, which Nick does not carry. So on the phone (b) gives exactly what (a2) gives: everyday use and no sensitive actions. It just gets there without the YubiKey ever being involved.

### 4.4 Option (c): passkeys on the phone as the second factor (Nick: a follow-up)

A WebAuthn credential (platform authenticator: the phone's screen lock or fingerprint) registered to the operator account can serve:

1. **as a step-up:** `POST /v1/reauth` accepts a passkey assertion in place of password + TOTP, giving a 10-minute proof;
2. later, as a minting factor for the kept browser sign-in.

This is the only option that lets Nick do **sensitive actions from the phone** without the YubiKey. It needs:

- **its own ADR,** amending ADR-009 item 5 ("Passkeys/OIDC are deferred");
- **WebAuthn verification:** either a dependency (for example `github.com/go-webauthn/webauthn`, needing Nick's sign-off and a `deps-allowlist.txt` line) or a careful in-repo implementation of the narrow subset (ES256, `none` attestation);
- **an enrolment flow** behind a fresh password+TOTP proof;
- **a security review.**

It is independent of §3 and can follow it.

### 4.5 Recommendation (Nick's decision)

**Adopt (a) and (a2) together as one class** (P1–P4). Reject (b). Schedule (c) as the follow-up for step-up on the phone (P9).

With (a2), Nick never needs the YubiKey on the phone:

- **He pairs at his desk** once per 14 days, in about 30 seconds.
- **On the phone** he chats, talks, shares his screen, reads, manages routine channel matters and sends limited invites, with no prompt.
- **Anything in the fresh-proof column** says "Needs your password and code: do this from a computer with your key", until passkeys land.

This is **Q1**.

## 5. Risk/action matrix

**Tiers:**

- **E (everyday):** allowed with a kept sign-in and no proof.
- **F (fresh proof):** needs a recent-auth proof (10 minutes) from any session class, as today.
- **K (kept step-up, new):** needs a proof when the credential is **kept** (any kept class, Q5). An ordinary session is unchanged.

Script and agent credentials stay outside F and K (S15). Their compensating controls are issuance under F and, for AI administrators, the approval gate.

**Enforcement points (all on the server):**

- **F:** `recentAuthRoutes` → `recentAuthGate` in `guard` (`auth.go:392-394`; `operator_auth.go:517-561`), or the store's transaction checks named below.
- **K:** a new `reauthRule`, `reauthKept`, in the same map and gate. For body-dependent routes, `reauthKeptUnlessRoutine` reuses the `proofDeferringRoutes` pattern of #2830 (`operator_auth.go:477-498`): the handler decides on the decoded body and fails closed.
- **Role, owner and permission:** `guard`'s classes (`auth.go:400-560`) and in-transaction `permittedTx`, unchanged.
- **The admin door:** dispatches through the same `mux`, so the same gate applies (`admin_dispatch.go:127-160`).
- **`TestRecentAuthClass`** (`internal/server/operator_auth_test.go`) is extended to hold every route's tier, with its reason, so that a new route must be classified.

### 5.1 REST

| Route(s) | Today | Proposed tier | Enforced by |
| --- | --- | --- | --- |
| Messages, reactions, edits, own removals, files, search, read state, DMs, calls, blocks, preferences, translation preferences, notifications, push registrations (`routes.go:87-291`) | none | **E** | authn only; per-handler membership |
| Voice session, transmit, presence, share, camera, companion (`routes.go:128-174`) | none | **E** | authn; voice permission brake |
| `POST /v1/ws-tickets`, `GET /v1/whoami`, account notices (list) | none | **E** | authn |
| `POST /v1/channels`, `POST /v0/channels` (create) | `manage_channels` or member rule | **E** | `guard` class |
| `PUT /v1/channels/{id}/name`, `/topic` | channel manager | **E** | `accessChannelManager` |
| `PUT /v1/channels/{id}/settings`, a body that sets **nothing but** `default` and/or `posting` | `manage_channels` | **E** | `guard`, plus the handler's allowlist |
| `PUT /v1/channels/{id}/settings`, **any other body**: `archived: true`, `archived: false` (restore, which re-exposes history), `visibility`, or any field not on the allowlist | `manage_channels` | **K** | `reauthKeptUnlessRoutine`. The rule is an **allowlist**: the handler calls a body E only if every field it sets is `default` or `posting`, and refuses anything else with `reauth_required`. A field added later is therefore K until it is classified. |
| `POST /v1/channels/{channel}/nets`, net member remove | `manage_channels` | **E** | `guard` |
| `DELETE /v1/channels/{channel}/nets/{net}` (archive a net) | `manage_channels` | **K** | `reauthKept` |
| `PUT …/nets/{net}/members/{principal_id}` | `reauthAlways` | **F** | gate |
| `POST`/`PUT /v1/channels/{channel}/members…` (grant access) | `reauthOperators` | **F** for operators (unchanged) | gate |
| `DELETE /v1/channels/{channel}/members/{principal_id}`, bans, voice participant removal, reaction moderation, `DELETE /v2/channels/{channel}/messages/{id}` (moderation) | channel manager | **E** (routine moderation; audited) | `accessChannelManager` |
| `POST /v1/invites`, `DELETE /v1/invites/{id}`, `GET /v2/invites` | none | **E** | authn |
| `POST /v2/invites`, limited (#2830) | `reauthOperatorsUnlessLimited` | **E** | handler, `proofDeferred` |
| `POST /v2/invites`, unlimited, never-expiring or with landing channels | same | **F** | handler refuses |
| Reports (`GET`/`PUT /v1/reports…`), `GET /v1/guests`, `GET /v1/principals`, `GET /v1/principals/{id}/credentials`, `GET /v1/hooks`, `GET /v1/password/recovery/requests`, settings reads | operator or permission | **E** (administrative reads; no message content, but recovery requests carry each requester's address) | `guard` |
| `GET /v1/audit` | `reauthNonOwners` | **F** for non-owners (unchanged); **K** for owners | gate (owner branch adds a kept check) |
| `PUT /v1/principals/{id}/name`, on **someone else** | `accessOperatorOrSelf` | **K** (renaming others enables impersonation) | `reauthKept` with an on-others test, as `reauthOnOthers` |
| `PUT /v1/principals/{id}/name`, own; `PUT`/`DELETE …/avatar`, own | none | **E** | |
| `PUT /v1/principals/{id}/avatar`, on **someone else** | `accessOperatorOrSelf` | **K** (a picture can impersonate, as a name can) | `reauthKept`, on-others |
| `DELETE /v1/principals/{id}/avatar`, on **someone else** | `accessOperatorOrSelf` | **E** (removal only; routine moderation of an offensive picture; audited) | `guard` |
| Reads made with `Conch-Preview-As` (the `asPreviewable` routes, `auth.go:117-120`; `previewStep`) | operator holding the permission | **K** (they show what a member sees, their private channels included) | `previewStep` refuses a kept credential without a proof |
| `POST /v1/approvals` (a human asks for an approval) | members only | **E** (asking grants nothing) | authn, `membersOnly` |
| `POST /v1/runs/{id}/interventions` (a human intervenes in an agent's run) | members only | **E** (the agent's own gates still apply to whatever follows) | authn, `membersOnly` |
| `POST /v1/sign-ins/resume` | new | the exchange itself (§3.1) | its own checks, §3.3 |
| Keep hand-off (§4.2): make and desktop confirm (new routes), and the phone's `POST /v1/sign-in-links/keep/redeem` | new | make and confirm **F**; redeem is its own two-outcome path | gate; `CreateKeepHandoff`, `RedeemKeepHandoff` |
| `PUT /v1/password/mine` from a kept browser token | handler: password and code | **F**, then the sign-in ends; the page's next resume clears the cookie (§3.10) | handler |
| Dismissing the replay notice (`DELETE /v1/notices/mine/{id}`) from a kept credential | store proof for some notices | **F** | `account_notices.go:108` |
| `DELETE /v1/hooks/{id}` | `manage_members` | **K** | `reauthKept` |
| `DELETE /v1/sign-in-links/{id}`, `DELETE /v1/password/recovery/requests/{id}` (close or dismiss) | permission | **E** (they reduce access) | `guard` |
| `POST /v1/principals/{id}/credentials/revoke-all`, self; `DELETE /v1/credentials/mine/{id}`; `DELETE /v1/credentials/current` | none | **E** (the lost-device recovery path must stay easy; a thief using it only signs themself out or causes visible denial of service) | authn |
| `POST /v0/principals`, `PUT …/role` (incl. **ownership transfer**: the `owner` field, `pkg/schema/role.go:13-16`), `PUT …/manifest`, `POST …/credentials`, `POST /v1/credentials/{id}/rotate`, `…/renew`, `DELETE /v1/credentials/{id}`, `…/disable`, `…/enable`, `…/hide`, `POST /v1/hooks`, `…/disable-joiners`, `…/disable-invitees`, `…/invite-permission`, `…/voice-permission`, `…/dm-permission`, `PUT /v1/invites/settings`, `PUT /v1/dms/settings`, `PUT /v1/translation/settings`, `PUT /v1/join/settings`, guests end, conversion permit, `…/issued/revoke-all`, `POST /v1/principals/{id}/sign-in-links`, recovery reset-link issue, recovery instructions, `PUT /v1/permissions`, `PUT /v1/permissions/setup` | `reauthAlways` and similar | **F** (unchanged) | gate, `routes.go:542-602` |
| `POST /v1/principals/{id}/credentials/revoke-all`, on others | `reauthOnOthers` | **F** | gate |
| `PUT /v1/password/mine` (change password) | the handler needs the current password and code | **F** (equivalent) | `password_recovery.go:363-390` |
| `POST /v1/password/recovery/codes` | store proof | **F** | `store/recovery_codes.go:50-56` |
| `POST /v1/sign-in-links/mine` (device link; (a2)'s keep hand-off) | store proof | **F** | `store/sign_in_links.go:655-690` |
| `POST /v1/totp/enroll`, `/confirm` (**MFA changes**) | setup scope only | **unreachable** from any full credential | `setupScopeRoutes`, `auth.go:350-357` |
| `POST /v1/approvals/{id}/decisions` | kept → proof for any decision (#2855) | **F** for kept | store, `approvals.go:675-679` |
| `POST /v1/admin/actions` (human submit) | the dispatched route's tier | **dispatched route's tier** | `admin_dispatch.go` through `mux` |
| `POST /v1/reauth` | n/a | the step-up itself. It always needs the password and the TOTP code. Holding the cookie, an access token or a fresh resume proves nothing here: no "resume-only proof" exists or satisfies it. | `handleReauth` |
| **Server deletion** | no API route; host only (`ops/deploy/remove-instance.sh`, the `conchd` CLI) | **unreachable** | n/a |

### 5.2 WebSocket

`/v0/ws`, `/v1/ws`, `/v2/ws`, `/v1/events/ws`, `/v1/events/person/ws` and the voice socket carry server-to-client events only (§1.4), so they are **E**. Admission is the ticket's credential (parent plus access token, §3.9) and the existing per-channel membership checks. No write happens over a socket, so no tier above E applies.

### 5.3 MCP and the admin catalog

`/mcp` accepts **agent** credentials only (`mcp_auth.go:604-606`) and never reads a cookie (`mcp_auth.go:62`). A kept browser credential cannot reach it. The admin catalog (`describe_admin_actions`, `internal/server/admin_actions.go:204-260`) is the agent's surface:

- **Direct-gate actions** (for example list members, create channel, rename, limited member link, pause invites) run as the agent under its manifest and grant.
- **Approval-gate actions** (disable, enable or hide a member, revoke a credential or all, revoke a hook, channel visibility or archive, remove or set channel member rights, ban or unban, remove a message, resume invites, join settings, permissions, recovery requests and reset links, channel posting) need a human decision.

**Where a kept browser touches this surface:** a human *deciding* those approvals. That is **F** for kept credentials through #2855, so an approval cannot launder a K or F action past a kept browser. An agent's own authority is unchanged.

### 5.4 CLI

The CLI uses either:

- **an issued script credential:** outside F and K (S15), and issuing it is F;
- **its own password+TOTP session:** `internal/cli/auth.go:67`, an ordinary session with today's F gates, and `conch reauth` (`internal/cli/auth.go:547`).

It never sees the cookie and never mints a kept browser sign-in. **Unchanged.**

### 5.5 Delegated approvals (#2297)

- **Kept credentials (desktop, Android, browser):** every decision needs a proof (#2855). Done.
- **Ordinary sessions:** #2297 remains open for Nick. If he picks option 1, deciding a gated approval needs the proof its direct route would need. That is orthogonal to this design.
- **Agents:** request only; the approval is the compensating control.

## 6. Tests

**Server, table-driven (`internal/server`, `internal/server/store`):**

- **Mint** (`POST /v1/login/totp` with `client: "browser"` and `keep`):
  - With all of §3.3's checks: a kept row, a cookie, a 1-hour access token, and `kept: true` in whoami.
  - Each check missing gives an ordinary session with `kept: false` and **no** `Set-Cookie`. The checks are: `Sec-Fetch-Site`; `Sec-Fetch-Site: same-site` with a sibling's `Origin`; a foreign `Origin`; `http://` on a non-loopback host; `Conch-Keep`; a mismatched Host.
  - No keep for: the operator policy off; the browser setting off; an operator without TOTP; a member; a guest.
  - **§3.8's Host rule:** an explicit port other than 443 on a non-loopback host gives no keep; so does a LiveKit host name equal to the request's. Loopback with a port is allowed.
  - **`POST /v1/login` never sets the cookie,** for a member or for a password-only operator, with any `client` and `keep`.
  - **The reverse check:** `client: "desktop"` or `"android"` with `keep`, plus Fetch Metadata and conchd's own `Origin`, gives `kept: false`. Without those headers it gives #2879's behaviour, unchanged.
- **Bearer refusal:** the kept browser row's own secret presented as `Authorization: Bearer` is 401 on every route.
- **Resume, §3.6's rule, one row per case:**
  - an outstanding successor is accepted, becomes current, and retires the others;
  - `current` with successors outstanding is a retry, accepted, and sets a new successor in the cookie;
  - **every accepted resume issues and sets a new successor,** asserted on each accepting row;
  - **the cap with discarded successors:** `current` is presented five times and each answer is thrown away, so the 4 outstanding successors are full of unused ones. The owner, holding `current`, still resumes and rotates; the oldest unpresented successor is retired, gets 409 `resume_retry` within 60 s, and is a replay (revocation, audit, notice) when presented after that;
  - a secret retired under 60 s ago gets 409 `resume_retry`, with no revocation and no `Set-Cookie`;
  - a secret retired over 60 s ago is a replay: the row and its tokens are revoked, `kept_sign_in_replay` is audited, the notice is posted and the cookie is cleared;
  - **ring flush cannot hide a fork:** a thief resumes ten times; the owner's old copy is then a replay, not "unknown";
  - **grace fork:** owner and thief each hold C. Each order of presenting C, the successors and then the other's successor ends in a revocation;
  - an unknown family, or a malformed value: 401, no `Set-Cookie`, no revocation, **no write transaction**;
  - **a known live family with a never-issued secret** (random bytes under a real family handle) is a replay: it opens the write, revokes, audits and posts the notice;
  - an ended family: 401 with a clearing `Set-Cookie`;
  - each request check missing: 403 `resume_refused`;
  - **rate limit:** resume's own limiter, separate from the login limiter. The per-address bucket and the per-family bucket each refuse with 429 before any store access (asserted with a store spy). Exhausting resume's buckets leaves `POST /v1/login` usable, and exhausting the login limiter leaves resume usable;
  - **mint replaces the browser's own family:** a mint whose request carries a cookie naming a live family of the same principal revokes that family in the minting transaction; a cookie naming another principal's family is left alone.
- **Duplicates and races** (run under `-race`, with two goroutines and a barrier):
  - two resumes with the same secret, released in both orders: both 200, no revocation;
  - two resumes with two successors of one family, released in both orders: one 200 and one 409 `resume_retry`, no revocation;
  - a resume whose response is dropped (the test discards it), then a resume with the old secret: 200.
- **Bounds:**
  - the idle clock moves on resume and REST;
  - idle expiry at 7 d;
  - hard expiry at 14 d, with no extension;
  - an access token expires at 1 h;
  - at most 8 tokens; at the cap, an unbound token is revoked before any token bound to a live connection or voice holder, oldest first.
- **Long-lived connections (§3.9):** a loop over **every caller of `CredentialLive`** (every `/ws` route, the voice session, a waiting translation job, the MCP `await_decision` long poll) **and the DM-call endpoint check**, each opened two ways where both exist: by access-token bearer, and by ticket from an access token. In each case it ends at token expiry (hard close, on time, not 30 s late), at parent revocation and at access-token revocation. One opened with an ordinary bearer is unchanged. A source-scan test fails if a new `CredentialLive` caller is added without a row in the loop.
- **Rebind (§3.9):**
  - a voice call and a DM call each survive the hourly refresh with `POST /v1/voice/rebind`;
  - rebind with a wrong, expired, revoked or other-parent old token, or naming a room or call where no holder is bound to that token, is refused and moves nothing;
  - with two tabs in one room on two tokens, rebinding one moves only its holder;
  - **expiry without a rebind** removes that one holder (its occupancy row ends and LiveKit is asked to remove it), the room keeps its name and the other members stay connected; a DM call ends as that endpoint's hang-up.
- **Revocation:** for each of these, the access tokens die, connections close, and voice ends:
  - sign-out (the parent revoked; the follow-up resume answers 401 with the clearing cookie);
  - a revoke from another session;
  - revoke-all;
  - an owner's revoke;
  - disable;
  - a password change (the follow-up resume clears the cookie);
  - a reset;
  - `operator recover`;
  - the policy turned off;
  - a TOTP policy change.
- **Theft:**
  - a stolen access token is refused after its expiry, after parent revocation and after a replay revocation;
  - a stolen cookie used on another device ends the sign-in at the owner's next resume after either side presents a successor, plus 60 s (the fork rows above);
  - **the two accepted false revocations** (§3.6): a request delayed past 60 s, and a restored older cookie, each end the sign-in with the notice and nothing else.
- **CSRF:**
  - a cross-site POST to resume is refused: no `Sec-Fetch-Site`, a foreign `Origin`, or `same-site` with a sibling's `Origin`;
  - a cookie-only request to **every** non-exempt route gets 401 (a route-table loop).
- **Cross-instance:** two servers in one test process, with different instance ids.
  - B ignores A's cookie name.
  - A's family presented to B (under A's name) is unknown: 401, no `Set-Cookie`, no revocation on A.
- **Matrix:**
  - **The loop:** over `TestRecentAuthClass`'s extended table, for each of {ordinary session, kept desktop, kept android, kept browser (access token), script, agent} × {no proof, proof}. Every F and K route is refused with 403 `reauth_required` without a proof, and allowed with one, per the tier rules. Every E route is allowed without one.
  - **The body-dependent K cases:** channel settings, including `archived: false`, a mixed body and an unknown field; name and avatar on self versus on others; preview reads.
- **Resume never proves:** `recent_auth_until` is never set or extended by mint, resume, token refresh or hand-off redeem.
- **Existing clients unchanged:**
  - #2879's desktop and android keep tests run as they are;
  - a member login is unchanged;
  - a login without `client` is unchanged;
  - old fixtures parse.
- **Hand-off (a2):**
  - **Making one:**
    - needs a proof;
    - an operator without TOTP is refused at make;
    - one open link per operator.
  - **Redeem, each refusal row of §4.2 in order:**
    - `passwordRoute`;
    - the budget;
    - the CSRF and Host checks;
    - missing `keep` or `client`;
    - the code: absent, spent, expired, the wrong purpose, or its creating credential revoked;
    - the code is checked **before** the password is hashed (asserted with a hashing spy);
    - a wrong password spends the link and counts in the name's window;
    - TOTP removed after the make;
    - the generation moved;
    - either setting off;
    - no desktop confirmation within 2 minutes;
    - **a wrong match number tapped on the desktop** cancels and spends the link;
    - the match number is shown only after the code and password pass, and a fresh one is drawn per redeem.
  - **Every refusal** mints nothing, sets no cookie and gives no proof. There is never an ordinary-session fallback.
  - **`signInLinkTargetTx`** still refuses operator targets for every other purpose.
  - **Audit** rows carry no secret.
- **Approval path:** an end-to-end request → notify → resolve → audit, decided by a kept browser access token. It is refused without a proof and accepted with one (the `approval-path` label; Nick merges).
- **Logs:** a test greps conchd's output for the resume secret, the family handle, access tokens and hand-off codes.

**Playwright:**

- **A new project, `android-chrome`,** using `devices['Pixel 7']` (mobile Chromium, touch, the Android UA). It runs on the opt-in browsers lane beside `firefox` and `webkit` (`web/playwright.config.ts:53-87`), for specs tagged `@keep`.
- **The specs:**
  - **Keep across a restart:** the operator signs in with keep at the code step, then the browser context is closed and reopened with the **same storage state** (cookies persist; memory does not). Still signed in, with no `conch.web.token` in `localStorage` or `sessionStorage`.
  - **Members:** a member never sees the box.
  - **Arriving from another site:** following a cross-site link, still signed in.
  - **Two tabs resuming at once:** both signed in, no replay.
  - **A reload in the middle of a resume** (the test aborts the request): still signed in.
  - **A privileged action** (changing permissions) shows the re-authentication prompt.
  - **Sign-out** clears the cookie, and a reopened context is signed out.
  - **A revoke from a second context** signs the first out within one recheck.
  - **Bounds:** an injected clock (the existing fake-clock hooks) passes the idle and hard bounds.
  - **Voice:** a call survives a forced access-token refresh.
  - **The hand-off (a2) flow** between a desktop-sized context and the Pixel context, including the confirmation showing the device name.
- **Secure cookies on loopback:** the e2e server runs on loopback, where Chrome accepts `Secure` cookies from `http://localhost` **[verify at P4]**.

**By hand, on Nick's phone** (recorded on #2888):

1. Chrome on Android, against staging and then alpha.
2. Pair with (a2) from the desktop. Check that the desktop's confirmation shows the phone's name. Or sign in with (a) if a code is at hand.
3. Close Chrome, swipe it away and reboot the phone: still signed in.
4. Install the PWA: still signed in there. **With a Chrome tab and the PWA both open, reload both at once a few times:** neither is signed out. This checks that they share the Web Lock, or that the server's duplicate rule covers it when they do not.
5. Turn on airplane mode during a load, then turn it off: still signed in.
6. Send a message, join voice for more than an hour (across a refresh), share the screen, make a limited invite: no prompt.
7. Try to change permissions: the prompt appears and says to use a computer with the key.
8. Revoke "Kept in browser on Pixel" from the desktop: the phone is signed out within 30 s, and its voice ends.
9. Note the Chrome version and the Android version.

## 7. Phased implementation

| # | Piece | Depends on | Schema change | Approval path | ADR text | Security review |
| --- | --- | --- | --- | --- | --- | --- |
| **P0** | ADR-012 browser amendment (docs PR; draft in this branch) | security-reviewer pass on this design | no | no | **yes** (Nick merges) | yes (the design) |
| **P1** | Server and store: `kept_client` on credentials; `credential_access_tokens`; the family record (handle, current, successors, recently retired); resolution of access tokens to the parent; the kept browser row is never a bearer; §3.6's rule; `CredentialLive(CredentialRef)`; migration | P0, #2879 merged | **yes**, through the `schema-change` skill: `SignInClientBrowser`; `KeptSignInLifetimes` gains a transport; `ResumeResponseV1`; the errors `resume_refused` and `resume_retry`; the client on `OwnCredentialV1` (Q11). Additive; Nick decides on any version bump. | no | no | **yes** |
| **P2** | Server, HTTP: the cookie on the `/v1/login/totp` success branch **only**; `POST /v1/sign-ins/resume` (rate limit, read before write); §3.3's checks and the reverse check; §3.8's Host rule; clearing on resume of an ended family (after sign-out, a password change or any revocation); `CONCHD_BROWSER_KEEP_SIGNIN`, with revocation on change (`mode.go`); tickets carry the access-token id; every liveness site of §3.9 moved, with the hard close; `POST /v1/voice/rebind` | P1 | uses P1's types; `rebind` request | no | no | **yes** |
| **P3** | Server, the matrix: `reauthKept` and `reauthKeptUnlessRoutine` (the allowlist) on the K routes (§5.1); the owner audit-export branch; `previewStep`; the extended `TestRecentAuthClass`; the proof on dismissing the replay notice. Plus the **approval e2e** with a kept browser token | P1 (P2 for the e2e) | no | **yes** (the e2e and the decision test; `approval-path`, Nick merges) | covered by P0 | **yes** |
| **P4** | Web: the opt-in on the code step only, with §3.5's text; the `'memory'` Place (shared with #2387); resume on load under a Web Lock; `resume_retry` handling; refresh, re-ticket and voice rebind; the 401 → resume → sign-in path; sign-out; the "Kept on this browser" indicator; the "Your sign-ins" label; the reauth prompt's "use a computer with your key" text when no code is possible; `Trusted-Types` report-only; the `android-chrome` Playwright project and `@keep` specs | P2, P3 | no (generated TS only) | no | no | yes (session handling) |
| **P5** | Hand-off (a2): `CreateKeepHandoff` / `RedeemKeepHandoff`, a store path of their own; make behind a proof; desktop confirmation; redeem with the password, with the code in the fragment; desktop and web "Sign in your phone"; the phone redeem page; the QR encoder (Q16) | P2, P4; Q16 for the QR code | **yes** (purpose value, redeem and confirm shapes) | no | covered by P0 | **yes** |
| **P6** | Docs: `docs/manual.md` (keeping in the browser, the hand-off, a lost phone); `docs/deploy.md` (the host name serves nothing but this conchd; the setting); the by-hand check on Nick's phone | P4 (P5) | no | no | no | no |
| **P7** (follow-up issue) | Move members onto the same cookie and memory mechanism; retire `localStorage` bearers (#439 O1) | P4 | yes | no | an ADR-009 note | yes |
| **P8** (follow-up issue) | Key binding (option D): a non-extractable WebCrypto key signs the resume challenge | P2 | yes | no | amendment note | yes |
| **P9** (follow-up, own ADR) | Passkey step-up (option c) | Nick's decision; dependency sign-off | yes | if passkeys can decide approvals, yes | **new ADR** | yes |

**Parallelism:**

- P1 → P2 → P4 → P6 is the spine.
- P3 can run beside P2.
- P5 starts after P4's Place and resume exist.

The earliest useful slice for Nick's phone is **P1 + P2 + P3 + P4 with option (a)**, if he can produce a code on the phone once. **P5** removes even that need.

## 8. Open questions for Nick

1. **Which answer to "no YubiKey on the phone"?** **Recommend (a) and (a2) together** (§4.5): MFA at mint (on the phone, or at the desk through the hand-off), everyday use with no prompts, and sensitive actions from a computer until passkeys. Reject (b). Passkeys (c) are the follow-up.
2. **Bounds of the kept browser sign-in?** **Recommend 7 days idle and 14 days hard** (the Android app's). The conservative alternative is 3 / 7. Desktop's 14 / 30 is too long for a browser with no biometric gate.
3. **The host setting?** **Recommend a separate `CONCHD_BROWSER_KEEP_SIGNIN=off|on`, default `off` for one release**, then reconsider. Nick turns it on for alpha and staging. `CONCHD_OPERATOR_KEEP_SIGNIN=off` still ends all kept classes. Turning the browser setting off revokes kept browser rows only.
4. **Members too?** **Recommend operators only in #2888.** The box appears on the operator's code step only, and members keep today's lasting sign-in. File P7 to move members' 90-day `localStorage` bearer onto the same cookie mechanism.
5. **Does the new K tier apply to every kept class (desktop, Android, browser) or to the browser only?** **Recommend every kept class.** It is one rule, and the desktop and phone are just as "everyday". It amends the earlier amendments' "residual, accepted" list in one place.
6. **Should an owner's audit export need a proof from a kept credential?** **Recommend yes.** It names every member and private channel (K).
7. **Archiving a channel or net, restoring one, or changing a channel's visibility from a kept sign-in?** **Recommend K** (proof). Message removal, bans, kicks, removing a channel member, channel posting, rename and topic stay everyday moderation for a kept *human*.

   Note the difference from AI administrators. The agent catalog **approval-gates** several of the same actions: remove channel member (`admin_actions.go:229`), ban and unban (`:260-261`), remove message, the recovery-request actions and channel posting (`:269-274`). The difference is deliberate. For an agent, the approval is the only human in the loop. For a kept human session, the human is present, and the actions are audited and reversible except message removal. If Nick wants parity, those rows move to K.
8. **Access-token lifetime?** **Recommend 1 hour**, refreshed silently. The alternative is the operator session's 12 h / 1 h: fewer refreshes, but a longer replay window for a token stolen by script.
9. **Should the hand-off (a2) also need the password on the phone and a number-matched confirmation on the desktop?** **Recommend yes to both.** A QR code alone is a bearer. The password makes it two factors at mint, and matching the phone's number shows Nick which device he is about to trust.
10. **Same host name, other port or path:** **Recommend refusing to keep** (§3.8): on an explicit non-default port (loopback excepted) and when the LiveKit host name equals the request's. Also document "the host name serves nothing but this conchd". This replaces the earlier start-warning idea, which cannot see the port behind Caddy.
11. **Put `kept_client` on `OwnCredentialV1` on the wire,** so the list can say "Kept in browser on …" rather than "Kept on …"? **Recommend yes** (additive, through `schema-change`).
12. **Should renaming another person, or setting their avatar, from a kept sign-in need a proof?** **Recommend yes** (K): both can impersonate. Removing someone's avatar stays everyday.
13. **#2297 (ordinary sessions deciding gated approvals):** this design does not depend on it. **Recommend deciding it separately**; option 1 is consistent with this matrix.
14. **(New) Bind the recent-auth proof to the access token rather than the kept sign-in?** **Recommend yes.** Today's binding to the parent lets script in another tab use a proof Nick just made (§3.4). Binding to the token closes that. **The parent's `recent_auth_until` is never written for a browser row:** `setRecentAuthTx` (`store/passwords.go:1302`) writes the proof onto the access token, and a browser parent's column stays NULL. Every reader must then take the token's proof:
    - `recentAuthGate`, through `RequestCredential.RecentAuthUntil` (`operator_auth.go:548`, filled in `store/resolve.go:77-166`);
    - `recentAuthTx` and `requireKeptRecentAuthTx` (`store/passwords.go:1333`, `1349-1361`), and through them `approvals.go` (#2855's decision check), `recovery_codes.go`, `sign_in_links.go`, `recovery_requests.go` and `account_notices.go`;
    - whoami's `recent_auth_until` (`password_recovery.go:697`, from `PasswordSubject`, `store/passwords.go:599`);
    - the clearing writes, which must clear token proofs too: `bumpAuthGenerationTx` (`passwords.go:424`), `setRoleTx` (`roles.go:459`), `endPasswordOnlyTx` (`mode.go:300`) and restore (`restore.go:183`).

    A store test asserts a browser parent's column is NULL after every reauth. The cost: #2855's store check reads the deciding token's proof, which makes P3 an approval-path code change, not only a test.
15. **(New) Voice and DM-call media bound to the access token,** with `POST /v1/voice/rebind` (carrying the old token as proof) on each refresh, or to the parent sign-in? **Recommend the access token** (§3.9), so a token taken by script cannot keep listening for 14 days, and expiry removes only that holder, never renaming the room. Parent-bound is simpler but needs that residual stated in the ADR.
16. **(New) The QR code for the hand-off needs an encoder.** That is either a new web dependency (your sign-off and a line in `web/deps-allowlist.txt`) or a small in-repo encoder. **Either way it renders locally, in the page; never through a remote QR service or image URL,** because the link is a sign-in secret. **Recommend the in-repo encoder** if it stays under about 300 lines with tests against known vectors, and otherwise a pinned, licence-checked library. Until then the hand-off works by link alone.

## 9. Security review checklist (for the `security-reviewer` pass)

- Can the cookie reach any route other than resume, the `/v1/login/totp` success branch and the hand-off redeem? (§3.1, §3.3; the route-table test)
- Can a resume, a refresh or a hand-off redeem ever set, carry or extend `recent_auth_until`? (§3.1, §4.2)
- Does access-token resolution apply **every** parent check (revoked, disabled, generation, bounds, policy)? (§3.1)
- Is §3.6's rule free of a false revoke under duplicates in any order, and does it always detect a fork? (§3.6; the race tests)
- Does every long-lived connection close at token expiry, and is voice bound as Q15 decides? (§3.9)
- Is login CSRF closed, and does the reverse check keep desktop and android classes away from conchd's own page? (§3.3)
- Does the hand-off redeem have exactly two outcomes, and is `signInLinkTargetTx` untouched? (§4.2)
- Does §3.8's Host rule run at mint, at redeem and at every resume? (§3.8)
- Is the K tier fail-closed for body-dependent routes (the allowlist)? (§5)
- Is every "unreachable" claim true (TOTP enrolment, server deletion, MCP)? (§5)
- Do any logs carry the resume secret, the family handle, access tokens or hand-off codes? (§6)
