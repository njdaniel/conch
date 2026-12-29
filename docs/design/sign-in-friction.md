# Less sign-in friction for one person across their own servers

- **Status:** Accepted design, **revision 3, 2026-12-24.** Nick adopted the operator sign-in model of §0 on 2026-12-24 ("Adopt it (Recommended)", the decision comment on this PR, repeated on #2893 and #2894), and this revision rewrites the design to it and to that day's security review. Where it says **Accepted** below, Nick decided. Nick approved the amendment and decided its questions Q1–Q8 on 2026-12-24: Q1–Q7 as recommended, and Q8 as "swap silently" (§5.7). Nothing here takes effect in the code until that amendment is in ADR-012 (#3324).
- **History:** revision 1 (2026-12-15) and Nick's answers to its Q1–Q12 (2026-12-16) were built in part (#3100: the sliding proof and the kept sign-in's member-link and audit-export proofs). On 2026-12-18 "Operators sign in like members" (#3121, built in #3137) removed every proof before administration on servers that are not `required`. Revision 3 brings the proofs back for a named list of sensitive actions, on every server, and keeps operators signed in.
- **ADR text:** [ADR-012](../adr/ADR-012-optional-operator-totp.md)'s amendment "Step-up for sensitive actions on every server, and operator sign-ins that last while used" (#3324, which Nick merges; its draft was #3305). Its questions Q1–Q8, and Nick's answers, are listed in §10.
- **Supersedes:** the kept-browser design of PR #2893 (`docs/design/browser-kept-sign-in.md`, never merged) and its ADR draft on PR #2894. §5 carries over the parts of #2893's mechanism that the adopted model keeps and says what is dropped (§5.8). Both PRs can be closed as superseded once this one merges.
- **Builds on:** [ADR-009](../adr/ADR-009-guests-and-open-joining.md) item 6, [ADR-010](../adr/ADR-010-delegated-administration.md), [ADR-012](../adr/ADR-012-optional-operator-totp.md) and its amendments, [ADR-018](../adr/ADR-018-account-recovery.md), [ADR-025](../adr/ADR-025-passkeys.md) and the [passkeys design](passkeys.md), the [permissions v2 design](permissions-v2/03-design.md), and the [desktop design](linux-desktop.md) §4.

## 0. The adopted model (Accepted, 2026-12-24)

What Nick was asked, and adopted, for operators on his optional servers:

> You're never signed out while you use a server (a sign-in lapses only after 30 days unused in a browser, 90 on desktop/Android). A code or passkey is asked only for sensitive admin actions: roles and permissions, approval decisions, member links, password, two-factor and passkey changes, admin-door writes, with one code covering 10 minutes (up to 30 while you keep working). Every new operator sign-in shows you a notice.

As a rule set:

1. **Step-up for sensitive actions, for human sessions, on every server** (§4.1). It is keyed on the caller's role and session, never on `CONCHD_OPERATOR_TOTP`.
2. **The proof** is the password plus the second factor where enrolled, or a user-verifying passkey. It stands 10 minutes, slides to a 30-minute cap and is bound to one credential (§4.2).
3. **Lapse only when unused:** 30 days in a browser, 90 days on desktop, Android and the CLI. There is no hard limit (§4.3).
4. **A notice for every new operator sign-in** (§4.4).
5. **The browser holds an operator's sign-in in a `__Host-` HttpOnly cookie,** exchanged for one-hour bearers in page memory (§5).
6. **One desktop flow sets up the owner's everyday account on all their servers,** with the refusals of §6.4.
7. **Q6 is now answer (b):** every operator member link, limited ones included, needs a proof from every human session. **Q11's owner notice is mandatory.**

The interim (#3170, Nick's "Ship #3170 now"): until §5 lands, an operator with an authenticator stays signed in in the browser's `localStorage`, as a password-only operator already does. §5 replaces it.

## 1. The problem, in Nick's words

> "This is too aggravating to sign in all this stuff… second authentication stuff… either I need to make a new account so it's easier, or like the certain functions need to be protected but allows me more less annoyance." (2026-12-15)

> "No as an operator I don't want to be kicked off. The extra security should only be for certain admin actions." (2026-12-23, on #2893)

> "I want the servers to be set to requiring 2nd auth as off by default. I'll create a new server that has it on for testing." (2026-12-23)

He runs six servers (alpha, opctl, conch, bunker, den and harbor), signs in daily as the operator `nick`, and wants a member account `loki` on each, in every channel except admin.

## 2. What exists (main, 2026-12-24)

### 2.1 Sign-in classes

| Class | Where it applies | Factors at mint | Lifetime | Storage | Proof |
| --- | --- | --- | --- | --- | --- |
| Operator sign-in, member class | servers not `required` (#3121) | password, plus the factor if enrolled | the invite lifetime, 90 days by default, renewing on use (`issueSignInCredentialTx`) | browser `localStorage` ([`keepPlaceOf`](../../web/src/api.ts)); desktop vault | **none asked** (§2.2) |
| Ordinary operator session | `required` | password + factor | 12 h hard, 1 h idle | tab (browser), window (desktop) | 10 minutes at mint |
| Kept operator sign-in | `required`, desktop and Android, opted in | password + factor | 14 d idle / 30 d hard (desktop), 7 d / 14 d (Android) | OS vault, Keystore | needs one for the step-up list |
| Member sign-in | every server | password | invite lifetime, renewing | browser `localStorage`, desktop vault | `reauthAlways` routes and decisions from a kept sign-in |
| Script credential, agent | every server | issued | per credential | its holder's | outside the class: manifests and the approval gate |

### 2.2 The security review's findings (2026-12-24)

- **The design was stale against #3121.** On a server that is not `required`:
  - [`recentAuthGate`](../../internal/server/operator_auth.go) returns before any rule when `operatorsAsMembers` is true (line 587), so no route of `recentAuthRoutes` asks anyone;
  - `requireKeptRecentAuthTx` ([`passwords.go`](../../internal/server/store/passwords.go), lines 1473–1491) returns nil for a credential that isn't kept, and for a kept one where operators sign in as members, so **no approval decision asks for a proof**.
- **Operator browser bearers live in `localStorage`** (`keepPlaceOf`, [`web/src/api.ts`](../../web/src/api.ts) line 885): any script on the origin can copy them for the sign-in's life.
- **No new-sign-in notice off the kept path.** Only `insertKeptOperatorSignInTx` ([`kept_sign_in.go`](../../internal/server/store/kept_sign_in.go), line 81) writes one.
- **Two exemptions written for 12-hour sessions reach long-lived ones.** `reauthNonOwners` (the owner's audit export) and `reauthOperatorsUnlessLimited` (#2830's limited links) both test `!cred.Kept`, and a member-class operator credential is not kept.

### 2.3 What already works and is kept

- **The slide** (#3100): `credentials.recent_auth_since`, one guarded forward-only update, a slide only on a 2xx write or a committed store check, every clearing path ending both columns in one statement.
- **The in-request checks of #3121 item 3:** changing the password, and enrolling and removing two-factor, carry the password (and the factor where enrolled) in the request.
- **Sign-in links, device links and resets exclude operators** (#3121 item 1).
- **The recorded sign-in client** on operator credentials (the step-up amendment's item 1).

## 3. Constraints

- **ADR-002:** no external process. Nothing here adds a service, mail or a dependency. Passkeys use ADR-025's in-repo verifier.
- **ADR-001 parity:** every capability is a REST route first. The cookie exchange is a REST route; the cross-server setup of §6 is a client composing public routes, so the CLI and MCP can do the same.
- **Approval gates stay.** Nothing here ungates an admin-door action or relaxes the decider rules.
- **Agents are first-class.** Step-up is a property of human sessions, because agents never sign in with a password; their equivalent is the manifest and the approval gate a proven human decides, unchanged.
- **One server, one trust domain.** Anything "across servers" is one client talking to each server with that server's own credential.

## 4. Step-up, lapse and notice (Accepted)

### 4.1 The step-up list

For **human sessions** (`RequestCredential.Session`: a credential made by signing in) **on every server**, a standing proof is needed for:

| # | Actions | Where it is enforced |
| --- | --- | --- |
| 1 | Every route of [`recentAuthRoutes`](../../internal/server/routes.go) (lines 607–682), each under its rule | `recentAuthGate`, with the `operatorsAsMembers` early return removed |
| 1a | The owner's audit export, `GET /v1/audit` and `GET /v1/audit/permissions`, on a **long-lived** sign-in (kept, or renewable) | `reauthNonOwners` tests "short-lived" (a `required` server's 12-hour session) instead of `!cred.Kept` |
| 2 | `POST /v1/approvals/{id}/decisions` | `checkDeciderAuthorityTx`, through a `requireRecentAuthTx` that replaces `requireKeptRecentAuthTx` for every human session. **Approval-path.** |
| 3 | Operator member links, **limited ones included**, and claiming a link request | `POST /v2/invites` becomes `reauthOperators`; `reauthOperatorsUnlessLimited` and `proofDeferringRoutes` go; `POST /v2/invites/requests/{id}/claim` stays `reauthOperators` |
| 4 | Password change; TOTP enrol, confirm and remove; recovery codes; recovery email; device links | the handlers and store checks that read the proof today, with their `operatorsAsMembersTx` short-circuits removed |
| 5 | Passkey register and remove | ADR-025's routes (PK slices), under the same check |
| 6 | Admin-door writes: `POST /v1/admin/actions` and `POST /v1/admin/actions/{approval_id}/run` from a human session | the door dispatches through the guarded mux, so the dispatched route's rule applies; **pinned by a test** over every catalog action whose REST route is in the class |

**Brakes are exempt:** revoking a hook (`DELETE /v1/hooks/{id}`), closing a link (`DELETE /v1/invites/{id}`, `DELETE /v1/sign-in-links/mine/{id}`), pausing invites, and ending one's own sign-ins (`DELETE /v1/credentials/mine/{id}`, `DELETE /v1/credentials/current`, one's own sign-out everywhere). These are the routes of the ADR's item 1.

**Requests that carry their own proof.** Row 4's password change and two-factor enrol and remove already carry the password (and the factor where enrolled) in the request (#3121 item 3). Such a request is its own proof: it needs no standing one and writes one, as `POST /v1/reauth` would, so the person types once. Recovery codes, recovery email and device links take a standing proof, as today.

**The rule stays a rule.** A human session needs a proof for any route that creates a principal, credential, link, permit, passkey or hook; grants a right or access; removes or ends someone else; changes server policy; changes the account's own factors or recovery; or decides an approval. `TestRecentAuthClass` holds every authenticated write either way, with its reason, under both `optional` and `required`.

**What is not on the list,** and so needs no proof: reading, posting, calls, the member list, reports, channel and net moderation other than membership, renaming a channel, and changing a channel's visibility. #2893's wider `reauthKept` list (archiving, visibility, renaming others, preview-as-member) is not adopted; visibility stays a permissions follow-up (§11).

### 4.2 The proof

- **Factors:** the password and, where the person is enrolled, a current TOTP code or a passkey; or a user-verifying passkey alone (ADR-025 decision 1). A person with no second factor proves with the password alone.
- **Lifetime:** 10 minutes, sliding on each admitted 2xx write or committed store check, capped at 30 minutes after it was made (#3100's mechanism, unchanged).
- **Binding:** one credential. In the browser that is the parent of the access tokens (§5.2), not each token (Q4).
- **At sign-in:** a sign-in that proved the proof's factors at that moment comes with a 10-minute proof (Q2). A resume, a renewal, a restore or a desktop resume never makes, carries or extends one.
- **Audit:** each decision records the proof's start time, factor and passkey row id.

### 4.3 Lapse

On a server that is not `required`, an operator sign-in lapses only after going unused for **30 days in a browser** or **90 days on desktop, Android and the CLI**. Each use moves the window forward (the existing renewal: `expires_at = now + renew_ms`); nothing sets a hard limit (Q6). The window comes from the client the sign-in request declared, recorded on the credential at mint. Members keep their invite's lifetime. `required` keeps its classes (Q3).

### 4.4 The new-sign-in notice

Every credential minted for an operator by signing in, on every path and client, writes an account notice in its minting transaction, naming the client and device, never the token or the address. It replaces `operator_sign_in_kept` with one additive kind. Dismissing it from a long-lived sign-in needs a proof, as the kept notice's does today.

### 4.5 Security analysis

**A stolen unlocked device, or a copied bearer, with no proof standing.** It can read, post, call and moderate as the person until revoked or 30/90 days unused. It cannot, without the password and factor: make or re-role anyone, change permissions or manifests, make links or credentials, change server settings, change the account's password, factors or recovery, decide any approval, or run an admin-door write.

**A bearer stolen while a proof stands.** Up to 30 minutes of continued use, bound to that credential, ended by every clearing path.

**Phishing.** A TOTP code can be phished; a passkey cannot. ADR-025 makes the passkey a touch.

**The lapse window.** 30 or 90 days unused is far longer than the 12 hours of `required`. Nick accepted it for staying signed in; the proof is what guards the sensitive actions, and `required` is the way back, server by server.

**Agents.** Unchanged.

## 5. The browser: the cookie class (Accepted; folded from #2893)

### 5.1 What it is

An operator's browser sign-in, on a server that is not `required`, is one row in `credentials` (`kept_client = 'browser'`) whose own token is **never** accepted as a bearer. The browser holds its secret in a cookie that script cannot read, and exchanges it for short bearers held in page memory.

```
Set-Cookie: __Host-conch-keep-<instance>=conch_keep_<family>.<secret>; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=2592000
```

- `__Host-` forces `Secure`, `Path=/` and no `Domain`: host-only.
- `<instance>`: 8 hex characters of a random per-store id, so two honest instances on one host name don't overwrite each other.
- `<family>`: a random 16-byte handle, fixed for the sign-in's life, naming the row.
- `<secret>`: 32 random bytes, rotated on every resume, stored only as a hash.
- **`Max-Age` is 30 days and moves forward on each rotation,** so the cookie and the server's lapse (§4.3) end together.

**Minting** needs the proof's factors (§4.2): the password, plus the factor where enrolled, or a UV passkey. There is no Keep me signed in box (#3121 item 1); the notice (§4.4) and Your sign-ins show every sign-in.

### 5.2 The exchange

**Exactly three routes touch the cookie:** the success branch of the sign-in step that completes the factors (`POST /v1/login` for an operator who is not enrolled; `POST /v1/login/totp` or ADR-025's passkey step for one who is) sets it; `POST /v1/sign-ins/resume` reads, rotates and clears it. In its swap branch (the upgrade, §5.7), resume also sets it, once, in exchange for a stored bearer. No other route sets it. Every other route reads only `Authorization`; a route-table test sends the cookie alone to each and expects 401.

`POST /v1/sign-ins/resume`:

1. Its own rate limiter (per address 60/min burst 20; per family 10/min burst 5), before the store.
2. The CSRF checks of §5.4; a failure is `403 resume_refused` and leaves the cookie alone.
3. An absent or malformed cookie, or an unknown family: `401` with no `Set-Cookie`.
4. In one IMMEDIATE transaction: apply §5.3's rule; check the row as a bearer would be checked (not revoked, principal enabled, generation current, inside the lapse, §5.5's Host rule); issue a successor secret; mint an **access token**; move the lapse.
5. Answer `200` with `ResumeResponseV1 {principal, credential, token, token_expires_at}`, `Cache-Control: no-store`, and the successor in `Set-Cookie` with the new `Max-Age`.

**Access tokens** are ordinary `conch_…` bearers, **one hour, non-renewable,** at most 8 live per sign-in (the oldest unbound one is evicted first). Each resolves to its parent credential with all of the parent's checks plus its own expiry, so the recent-auth gate, decisions, push registrations and Your sign-ins see one stable credential id. The page keeps the token in a `'memory'` place only, never in `localStorage`, `sessionStorage`, IndexedDB, the Cache API or a URL. Tabs share one token over a `BroadcastChannel` and take turns resuming under `navigator.locks`; the page resumes about five minutes before expiry and on a 401.

### 5.3 Rotation and replay detection

Per family the server keeps hashes of `current` (the last secret presented and accepted), up to 4 `successors` (issued, not yet presented) and `recently_retired` (the last 60 seconds).

| Secret presented | Result |
| --- | --- |
| an outstanding successor | accept; it becomes `current`; the rest are retired |
| `current` | accept as a retry (a lost response, a racing tab); a new successor is issued |
| one in `recently_retired` | `409 resume_retry`, no token, no revocation; the page retries with backoff and never falls to the sign-in form on a 409 |
| any other secret under a live family | **replay:** revoke the sign-in and its access tokens in the same transaction, audit `kept_sign_in_replay`, post the account notice, answer 401 and clear the cookie |
| a family that has ended | 401 and clear the cookie |

A copied cookie forks: whichever side presents a successor the other lacks wins, and the other's next resume is a replay. With the owner active that is within about an hour. A new sign-in on the same browser revokes the same principal's earlier family in its minting transaction.

Accepted false revocations: a request delayed more than 60 seconds, and a cookie jar restored from before the last accepted rotation. Each ends the sign-in with a notice; neither leaks anything.

### 5.4 CSRF checks

On each of the three routes, all required, failing closed:

1. `POST` with a JSON body;
2. `Sec-Fetch-Site: same-origin` (absent, `same-site` and `cross-site` are refused);
3. `Origin` exactly `https://<Host>`, or `http://<Host>` only for a loopback host; never from `--allowed-origins`, never from `secureTransport`;
4. the custom header `Conch-Keep: 1`, which forces a CORS preflight that conchd never answers;
5. `SameSite=Strict` on the cookie.

A failed check at a mint gives no cookie: the sign-in answers as an ordinary tab session, which also blocks login CSRF. A login step that declares `desktop` or `android` but carries Fetch Metadata and conchd's own `Origin` came from a page, and gets the browser rules, never a bearer in JSON. WebSockets stay ticket- or bearer-authenticated; the cookie is never read on an upgrade.

### 5.5 One host name, one conchd

Cookies ignore ports. Keeping is refused, at mint and every resume, when `Host` carries a port other than 443 (loopback excepted) or the configured LiveKit host equals the request's host. `docs/deploy.md` states the requirement: the host name serves nothing but this conchd. The project's deploy tooling never makes another layout.

### 5.6 Long-lived connections and voice

- **One liveness check,** `store.CredentialLive(ctx, CredentialRef{ID, AccessTokenID})`, at every site that re-checks a credential today (tickets, the WebSocket hubs, the person stream, voice, voice occupancy, translation jobs, `mcpStillAuthenticated`, DM-call endpoints). Tickets name both ids.
- **A hard close at the access token's expiry** for every connection opened with it; the page re-tickets before then ("make before break").
- **Voice and DM calls are bound to the access token** and move to the next one through `POST /v1/voice/rebind`, which carries the old token in its body and moves only the holder bound to it. Expiry without a rebind is a leave for that holder, never a room rotation. Push registrations stay bound to the parent.

### 5.7 Revocation and compatibility

- Every existing revocation path ends the row, its family and its access tokens in one transaction: revoke from Your sign-ins, sign out everywhere, an owner's revoke, disable, a password change or reset, a recovery code, `conchd operator recover`, a switch to `required`, a replay. Sign-out in this browser (`DELETE /v1/credentials/current` with an access token) revokes the parent; the page then sends one resume, which answers 401 and clears the cookie.
- **Old clients** never send the cookie. **An old server** ignores the browser declaration and answers a member-class credential; the new page keeps it as it does today.
- **The desktop app** runs the same bundle on the desktop platform and never asks for a cookie. **The installed PWA** shares Chrome's cookie jar. The service worker holds no credential.
- **The upgrade** (Q8, decided by Nick 2026-12-24: swap silently): no operator signs in again because of the upgrade. When the class ships, the web client trades an operator's stored `localStorage` bearer for a cookie sign-in in the background, with no prompt. The trade is a branch of `POST /v1/sign-ins/resume`: with no cookie present, resume accepts the page's stored bearer in `Authorization` when it is a live, browser-declared operator sign-in that is not of the cookie class, on a server that is not `required`, under the CSRF checks of §5.4 and the Host rule of §5.5. In one transaction it sets the cookie, revokes the bearer and returns an access token, as any resume does. The page then deletes the bearer from `localStorage`. The swap is audited; it carries no proof (§4.2) and writes no new-sign-in notice (§4.4), because it is not a new sign-in. A revoked bearer cannot swap again. When a swap is refused or fails, the page keeps its stored bearer, goes on using it and tries again on a later load.
- **The old bearers.** A client that has swapped holds no bearer. From the release that ships the class, a browser-declared operator sign-in that is not of the cookie class lapses after **30 days unused**, like a cookie sign-in (§4.3), instead of at the invite lifetime. It is never cut off while in use, so an operator whose swap keeps failing is never signed out by it; one in a browser that never loads the new client lapses after 30 days unused. Nothing is revoked at the upgrade itself: each stored bearer is revoked only by its own swap, by the lapse or by the ordinary revocation paths.
- **Members** stay in `localStorage` until the follow-up (Q7).

### 5.8 What #2893 proposed that is dropped

| #2893 | Now |
| --- | --- |
| Opt-in box, operators with TOTP only | No box; every operator on a server that is not `required`, with the factors they have |
| 7 days idle, 14 days hard | 30 days unused, no hard limit; `Max-Age` moves with each rotation |
| The desktop-to-phone hand-off (option a2) | Not built; the phone signs in with the password and code or a passkey and stays signed in |
| `reauthKept`, a wider list for kept browser sign-ins | Replaced by §4.1, the same for every human session |
| Option (b), a password-only member-strength session on the operator account | Not built |
| Non-extractable key binding (option D), DBSC | Follow-up hardening (§11) |

## 6. One account onto many of one owner's servers (Accepted, with the review's rules)

### 6.1 What it costs today, per server

A member link, a sign-up in the desktop's **Add a server**, channel adds beyond the link's landing channels, and a second saved entry when the address is already saved for `nick` (`other-account`). Six times, with the same password typed six times.

### 6.2 The answer: C3, built on C2

**C2:** the owner, signed in, creates the member, adds it to channels and issues a one-use reset link that sets its first password (a `reset` link already sets a first password on a member with none: `signInLinkTargetTx` and `setPasswordTx` in [`sign_in_links.go`](../../internal/server/store/sign_in_links.go) and [`passwords.go`](../../internal/server/store/passwords.go)). **C3:** the desktop runs C2 on each chosen server, from one form, under the owner's proof on that server (every step is in §4.1), redeems the link in main and saves the result as a second account on that server. The link never leaves desktop main and is never shown or logged.

### 6.3 Two accounts on one server

Keep the store's one-principal-per-entry rule ([`store.ts`](../../desktop/main/profiles/store.ts)). Around it: on `other-account`, offer **Save as another account on this server**; group the rail by origin with an account switcher; let **Add a server** accept a saved address and ask "Another account on *server*?".

### 6.4 The rules (security review, 2026-12-24)

- **Refuse when the name exists** on a server, unless that principal id is already bound to a saved profile for that server on this desktop. C3 never adopts or resets an account it did not make or does not already sign in as.
- **A generated password per server** by default, strong and random, never stored or shown; the result is kept only as the vault sign-in. **A shared password** is an option behind a warning that says what it trades: one of the servers has open public sign-up, and whoever controls any one server's process could capture it at a sign-in and replay it to the others.
- **A result per server:** made, refused (and why), or failed (at which step). The form ends with the list; a rerun skips servers already done.
- **Members disabled when no password was set:** if a later step fails after the member was created, main disables that member in the same run and records it, so no passwordless account is left enabled.
- **Plain `http` refused** except on loopback.
- **The owner notice is mandatory (Q11):** a reset or first-password link issued for an account notifies the server's owners (Q5's recommendation: every owner other than the issuer, besides the target's own notice).
- **Recovery for the owner's own secondary account:** **Reset password** on the account row, offered only on a profile bound to that principal id on that origin, runs the same reset link from the owner's sign-in under a proof. The server checks only what it checks for any operator-issued reset link.
- **Recovery codes:** provisioning offers to generate them for the new account and save them where the owner chooses.

### 6.5 Residual

Every holder of `act_as_members` can reset `loki` and read its channels. The mandatory owner notice makes that visible; keeping `act_as_members` to Nick on his servers keeps it rare.

## 7. Desktop app-run scope (unchanged; `required` servers only)

The step-up amendment's item 4 (an ordinary desktop operator sign-in lasts the app run, suspended in main's memory for at most one hour on a server switch) is unchanged. Outside `required` an operator's desktop sign-in is long-lived already (§4.3), so this matters only on a `required` server, such as Nick's test server. It is not yet built and drops in priority (slice S12).

## 8. Schema, migration and client work

### 8.1 Schema (`pkg/schema`, through the `schema-change` skill)

Additive, new names, no version bump unless the review finds one:

- an account-notice kind for a new operator sign-in;
- `ResumeRequestV1` and `ResumeResponseV1`;
- the error codes `resume_refused` and `resume_retry`;
- whatever the browser needs on whoami or the credential list to label a cookie sign-in;
- the rebind request for voice and DM calls.

Golden fixtures in `pkg/schema/testdata/`; TypeScript regenerated with `go generate ./pkg/schema`. **MCP tools:** the ADR-001 minimum set is unchanged; agents never hold human sessions.

### 8.2 Migration

- `credential_access_tokens (id, credential_id, token_hash, expires_at, revoked_at)`;
- the family handle and the current, successor and retired secret hashes for cookie sign-ins;
- the declared client on every operator sign-in, where not stored already;
- the operator lapse windows on new operator sign-ins (existing credentials keep their stored `renew_ms`).

### 8.3 Clients

| Client | Work |
| --- | --- |
| Web | The step-up prompt (`Reauth.tsx`) on every server again, saying what is unlocked and for how long; the "admin unlocked" chip from `recent_auth_until`; the cookie platform (resume, memory place, tab sharing, re-ticketing, rebind); the notice |
| Desktop | The prompt and chip (shared bundle); C3 and the two-accounts-per-server UI; Reset password for the owner's own account |
| Android | The prompt on every server; the 90-day window needs no client change |
| CLI | `conch reauth` on every server; parity for C3, `conch admin provision-member --name … --password-stdin --channels-except …` against one server |

## 9. Phased build plan

One issue, one branch, one PR each (CLAUDE.md rule 5). **AP** = approval-path (end-to-end test of request → notify → resolve → audit, labelled `approval-path`, Nick merges). **SEC** = security-sensitive (`security-reviewer` pass).

| Slice | Issue | Area | Blocked by | Flags |
| --- | --- | --- | --- | --- |
| S0 | Amendment appended to ADR-012 (#3324), Q1–Q8 decided (Nick, 12-24) | docs | Nick | — |
| S1 | **Step-up on every server:** remove the `operatorsAsMembers` return from `recentAuthGate`; `reauthNonOwners` exempts owners only on short-lived sessions; `POST /v2/invites` becomes `reauthOperators` (drop `reauthOperatorsUnlessLimited` and `proofDeferringRoutes`); `TestRecentAuthClass` under `optional` and `required`, with short- and long-lived rows; brakes admitted; **a sign-in comes with a 10-minute proof** when it proved the proof's factors at that moment (password and factor, or a UV passkey), never on a resume, renewal, restore or desktop resume (ADR item 3, Q2) | server, store | S0 | SEC |
| S2 | **Approval decisions need a proof from every human session:** `requireRecentAuthTx` in `checkDeciderAuthorityTx`, slid in the deciding transaction; audit of start time, factor and passkey | server, store | S0 | **AP**, SEC |
| S3 | **The account's own security on every server:** proofs for recovery codes, recovery email and device links without the `operatorsAsMembersTx` short-circuits; password change and two-factor enrol and remove accept their in-request factors as the proof and write one | server, store | S0 | SEC |
| S4 | **Admin-door pin:** a test that every catalog action whose REST route is in the class is refused to a human session without a proof through `POST /v1/admin/actions` and `/run`, and admitted with one | server (tests) | S1 | SEC, **AP** (exercises the door's resolve and run) |
| S5 | **Web, desktop, Android and CLI prompt again:** `Reauth.tsx` and its desktop, Android and `conch reauth` counterparts on every server; the "admin unlocked" chip | web, desktop, android, cli | S1–S3 | — |
| S6 | **The new-sign-in notice on every operator sign-in path,** with the new notice kind; **dismissing it from a long-lived sign-in needs a proof** (ADR item 5), with a test that a dismissal without one is refused and one within a proof is admitted | schema, server, web | S0 | SEC |
| S7 | **Lapse windows:** 30 days for browser-declared and 90 days for app and CLI operator sign-ins, renewing, no hard limit; **`docs/deploy.md`:** the one-host-name rule (§5.5), the lapse windows, and `required` as the way back | server, store, docs | S0 | SEC |
| S8a | **Cookie class, server:** the cookie, the three routes, resume, access tokens, rotation and replay (the replay's account notice uses S6's kind), CSRF checks, the Host rule, `Max-Age` on each rotation, the route-table test; resume's swap branch (§5.7), admitted once for a live non-cookie browser operator bearer with no cookie present, revoking it in the same transaction with no proof and no notice, refused for any other credential and on `required` | schema, server, store | S0, S6, S7 | **AP** (the mint and the swap make deciding sign-ins), SEC |
| S8b | **Cookie class, connections:** `CredentialRef` liveness at every site, hard close at token expiry, `POST /v1/voice/rebind`, DM-call endpoints | server | S8a | SEC |
| S8c | **Cookie class, web client:** the platform, memory place, tab sharing, locks, re-ticketing, rebind; on first load, **swap the `localStorage` operator bearer for a cookie sign-in silently**, with no prompt, and delete it (§5.7; retires #3170's interim); Playwright tests, one of which upgrades a page holding a stored operator bearer and asserts it is signed in with no prompt | web | S8a, S8b | SEC |
| S8d | **Old bearers lapse after 30 days unused:** from the release that ships the cookie class, a browser-declared operator sign-in that is not of the cookie class lapses after 30 days unused instead of at the invite lifetime, and is never cut off while in use; a test pins the lapse moving on use and ending at 30 days unused | server, store | S7 | SEC |
| S9 | **Mandatory owner notice** on reset and first-password links | server | S0 | SEC |
| S10a | **Server tests:** a reset link sets a first password on a passwordless member; isolation rows for guest, agent, operator, disabled | server (tests) | — | — |
| S10b | **Desktop: two accounts on one server** (§6.3), with the `linux-desktop.md` §4 change | desktop | — | — |
| S10c | **Desktop: provision my account on my servers** (C3), with §6.4's rules | desktop | S1, S9, S10a, S10b | SEC |
| S10d | **CLI: `conch admin provision-member`** | cli | S10a | — |
| S10e | **Desktop: Reset password for the owner's own account** | desktop | S9, S10a | SEC |
| S11 | Passkey register and remove under the class: folded into ADR-025's PK slices, not a slice of its own | server | ADR-025 PK2+ | (PK4, PK5 are AP) |
| S12 | *(lower priority)* Desktop app-run scope on `required` servers (§7) | desktop | — | SEC |

Order: S1, S2 and S3 first (they close the review's main finding on Nick's servers today), with S5 right behind so clients prompt instead of failing; then S6 and S7; then S8a–S8d; C3 (S10) can run in parallel after S1.

## 10. Decisions

### 10.1 Decided by Nick

- **2026-12-16:** Q1–Q12 of revision 1 accepted (Q6: answer (a)). Still standing: Q1 (`loki` everyday, `nick` for admin), Q4 (the 30-minute slide, built), Q7 (passkeys as a track, now ADR-025), Q8 (loop over channel adds first), Q9 (AI-admin provisioning later), Q10 (generated passwords by default), Q12 (no remembered device). Superseded: Q3 and Q6 (now §4.1 rows 1a and 3, answer (b)), Q5 (§7: only on `required`), Q11 (the notice is now mandatory), Q2 (Phase 0's per-server kept-sign-in check is moot outside `required`).
- **2026-12-18:** two-factor optional and off by default on every server (#3121). Stands.
- **2026-12-23:** no being kicked off; extra security only for certain admin actions (#2893). Stands.
- **2026-12-24:** the model of §0 adopted; the #3170 interim shipped.

### 10.2 The ADR draft's questions, decided by Nick (2026-12-24)

Q1–Q7 as recommended; Q8 changed from the recommendation ("asks for one sign-in") to a silent swap.

- **Q1.** Every human session needs a proof to decide an approval (S2).
- **Q2.** A sign-in comes with a 10-minute proof when it proved the proof's factors at that moment (S1).
- **Q3.** `required` keeps its classes; the step-up list and notice apply there too; the cookie class and lapse windows do not.
- **Q4.** A browser proof is bound to the parent credential, not the access token.
- **Q5.** The mandatory owner notice goes to every owner other than the issuer, for every reset or first-password link (S9).
- **Q6.** No hard limit on operator sign-ins (S7).
- **Q7.** Members move to the cookie class in a follow-up under the same ADR item.
- **Q8.** Swap silently: when the cookie class ships, the web client trades an operator's stored `localStorage` bearer for a cookie sign-in through resume's swap branch, with no prompt, and no operator signs in again because of the upgrade. Old bearers lapse after 30 days unused and are never cut off while in use (§5.7, S8a, S8c, S8d).

## 11. Out of scope, and follow-ups

- Members onto the cookie class (Q7).
- Key-bound cookies (a non-extractable WebCrypto key signing resume) and Chrome DBSC, as hardening of §5.
- A proof to make a private channel public: with moderation and the permissions work.
- Following channels created after provisioning: a membership policy, not sign-in.
- AI-admin provisioning (`issue_first_password_link`, revision 1's C4): later, approval-path.
- iOS: as in ADR-012.
