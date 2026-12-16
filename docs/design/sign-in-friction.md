# Less sign-in friction for one person across their own servers

- **Status:** Proposal for Nick (Tier-H). Nothing here is decided until he answers the questions in §9.
- **Date:** 2026-12-15
- **Author:** protocol designer (Claude), from Nick's report of 2026-12-15.
- **ADR text:** [docs/adr/drafts/ADR-012-amendment-step-up.md](../adr/drafts/ADR-012-amendment-step-up.md), in its own commit and PR, which Nick merges.
- **Builds on:** [ADR-009](../adr/ADR-009-guests-and-open-joining.md) item 6, [ADR-010](../adr/ADR-010-delegated-administration.md) and its AI-administrator amendment, [ADR-012](../adr/ADR-012-optional-operator-totp.md) and its desktop and phone amendments, [ADR-018](../adr/ADR-018-account-recovery.md), the [permissions v2 design](permissions-v2/03-design.md) §3.8 and §5, and the [desktop design](linux-desktop.md) §4.

## 1. The problem, in Nick's words

> "This is too aggravating to sign in all this stuff… second authentication stuff… either I need to make a new account so it's easier, or like the certain functions need to be protected but allows me more less annoyance."

What he hit, on 2026-12-15:

1. **A code at every operator sign-in.** His operator account `nick` is enrolled, and `CONCHD_OPERATOR_TOTP` is `required`, so every sign-in asks for a code. On desktop an ordinary operator sign-in lasts only for its window: switching servers on the rail ends it ([`switchTo`](../../desktop/main/profiles/service.ts), refusal `operator-window-only`). The kept operator sign-in of ADR-012's desktop amendment (#2259, #2856, shipped in alpha.32) avoids that, but only with protected OS storage.
2. **Six servers, one everyday account.** He runs alpha, opctl, conch (progress), bunker, den and harbor, and wants a member account `loki` on each, in every channel except admin. Today that is, per server: a member link, a sign-up, and a desktop **Add a server**. A forgotten `loki` password means a recovery request and then a gated AI-admin approval.
3. **One account per saved server.** The desktop binds each saved server entry to the first account that signs in to it, and refuses any other with `other-account` ([`bind`](../../desktop/main/profiles/store.ts)). A second account on the same server needs a second entry, which nothing in the UI suggests.

## 2. What already exists

Most of goal A is built. Read this before the options, because the cheapest fix may be making what exists reach Nick.

### 2.1 Sign-in classes today

| Class | Who | Factors at mint | Lifetime | Storage | Step-up? |
| --- | --- | --- | --- | --- | --- |
| Ordinary operator session | operator, browser or desktop | password + code (password alone where `optional`) | 12 h hard, 1 h idle (`OperatorSessionAbsoluteSeconds`, `OperatorSessionIdleSeconds`) | tab (browser), window (desktop main memory) | Gets a 10-minute proof at mint ([`completeOperatorSessionTx`](../../internal/server/store/kept_sign_in.go)) |
| Kept operator sign-in (desktop) | operator, opted in | password + enrolled code | 14 d idle, 30 d hard | OS vault (`v11` on Linux, DPAPI, Keychain) | Never gets or satisfies a proof by itself |
| Kept operator sign-in (Android) | operator, opted in | password + enrolled code | 7 d idle, 14 d hard | hardware Keystore, biometric per open | As desktop |
| Member sign-in | member | password | lasting | desktop vault by default where protected; browser per tab | Proof = password again |
| Script credential / agent | agent or script | issued | per credential | wherever its holder keeps it | Outside the class; agents are bounded by manifests and approval gates instead |

### 2.2 What needs a recent-auth proof today

A proof is `POST /v1/reauth` with the password and, for an enrolled operator, a current code ([`handleReauth`](../../internal/server/password_recovery.go)). It stands for 10 minutes (`RecentAuthLifetimeSeconds`) on the one credential that made it. The browser asks with [`web/src/Reauth.tsx`](../../web/src/Reauth.tsx) and repeats the refused request once.

The route-level class is [`recentAuthRoutes`](../../internal/server/routes.go), enforced by [`recentAuthGate`](../../internal/server/operator_auth.go) for browser sessions (kept or not). Script credentials and agents pass, per the S15 boundary. Grouped:

| Group | Routes (rule) |
| --- | --- |
| Making and ending people | `POST /v0/principals`, `PUT /v1/principals/{id}/role`, disable, enable, hide (one and bulk), `PUT /v1/principals/{id}/manifest` (always) |
| Credentials | mint for a principal, rotate, renew, revoke one, revoke-all on someone else (`reauthOnOthers`), revoke everything someone issued (always) |
| Links and permits | `POST /v1/principals/{id}/sign-in-links` (sign-in, reset, enrolment), issue from a recovery request, conversion permit (always); `POST /v2/invites` for operators **unless limited** (≤10 uses, ≤30 days, no landing channels); claiming a link request (operators) |
| Rights and membership | add a channel member and change member rights (operators); net members, invite, voice and DM permissions (always) |
| Server policy | invite, DM, translation and join settings; recovery instructions; `PUT /v1/permissions` and `/setup` (always) |
| Hooks and guests | `POST /v1/hooks`; ending guest visits (always) |
| Audit | `GET /v1/audit` for a holder of `read_audit_log` who is **not an owner** |

Checked in the handler or the store instead of the gate:

- `POST /v1/sign-in-links/mine` (a member's own device link) and `POST /v1/password/recovery/codes` (generating recovery codes): a proof on the caller's own session.
- **Every approval decision made from a kept sign-in** (ADR-012 phone amendment, decision B; [`requireKeptRecentAuthTx`](../../internal/server/store/approvals.go)).
- Dismissing an account notice from a kept sign-in.
- `PUT /v1/password/mine` asks for the current password (and code) inline rather than a proof.

**What a proof does not cover today** (the phone amendment's residual row): reading and posting, the member list, reports, channel and net administration other than membership, ending one's own other sign-ins, an owner's audit export, and **limited member links**. Accounts made through a limited link outlive the revocation of the sign-in that made it.

### 2.3 So why does Nick still type a code at every sign-in?

On desktop, a kept sign-in on each of the six servers would mean one code per server per 30 days, plus codes for sensitive actions. That Nick is still asked at every sign-in means at least one of these holds on some servers. Phase 0 (§8) checks each, server by server:

- the server runs a release before alpha.32, so it offers no kept operator sign-in;
- the instance's env file sets `CONCHD_OPERATOR_KEEP_SIGNIN=off`;
- desktop storage is not protected at sign-in (no unlocked keyring, so the ciphertext comes back `v10`), so the box is disabled;
- the box was left unticked (it is off by default for operators);
- he signs in from the browser, where an operator session is always per tab.

## 3. Constraints

- **ADR-002:** no external process. Nothing here adds a service, a mail requirement or a dependency. WebAuthn (§4.2, A5) would need a dependency and is deferred to Nick's sign-off.
- **ADR-001 parity:** every capability is a REST route first. The cross-server helper in §6 is a client composing existing public routes, so the CLI and MCP can do the same.
- **Approval gates stay.** Nothing here ungates an admin-door action, relaxes the decider rule, or lets a kept sign-in decide without a proof.
- **Agents are first-class.** Nothing narrows what an agent may do. Step-up is a property of human browser sessions, because agents never sign in with a password; their equivalent is the manifest and the approval gate, unchanged.
- **One server, one trust domain.** Servers never trust each other. Anything "across servers" is one client talking to each server separately, with that server's own credential.

## 4. Goal A: step-up instead of a code at every sign-in

### 4.1 Options

| | Option | Friction | Security |
| --- | --- | --- | --- |
| A1 | **Use what exists.** Kept operator sign-in on every server (desktop), Phase 0 fixes. | One code per server per 30 days, plus step-up. | Unchanged from ADR-012's accepted analysis. |
| A2 | **A1 plus a defined, slightly wider step-up list for kept sign-ins** (§4.3), and a proof that slides while in use. | As A1; a burst of admin work asks once, not every 10 minutes. | Closes the "accounts outlive revocation" residual; a slide widens a stolen proof's window to at most 30 minutes. |
| A3 | **Remembered device for sign-in.** After a password + code sign-in, the server mints a device token; later sign-ins on that device need the password alone. The code is asked only for step-up. | Removes codes at sign-in in the browser too. | A new long-lived secret in browser storage, which has no OS protection (the reason the phone browser was excluded). Equivalent to password-only sign-in for anyone who copies the browser profile and knows or phishes the password. Amends ADR-009 item 6 for every operator. |
| A4 | **Code-only step-up on a kept sign-in** (no password). | One field instead of two at each step-up. | A thief with the unlocked laptop and the YubiKey beside it (often on the same keyring, or plugged in) gets full control. The password is the only factor not in the bag. |
| A5 | **Security-key (WebAuthn) step-up and sign-in.** A YubiKey touch instead of a typed code. | Least friction of all. | Strong, phishing-resistant. Needs a CBOR/COSE verifier: a new Go dependency (Nick's sign-off, `deps-allowlist.txt`) or a hand-written verifier on a security-critical path. Electron supports USB security keys on Linux. |
| A6 | `CONCHD_OPERATOR_TOTP=optional` on Nick's servers | No codes at sign-in. | Already rejected by Nick for the phone (2026-12-13): it weakens every operator sign-in on the server. Listed for completeness. |

### 4.2 Recommendation

**A2, after Phase 0. A5 as a later, separately signed-off phase. Not A3, A4 or A6.**

- A1 removes the code from everyday sign-in on desktop already. Most of Nick's pain is that it doesn't reach him on every server yet.
- A2's additions are small and aimed at the threat that matters, a stolen unlocked laptop (§4.4).
- A5 is the real cure for "second authentication stuff": a touch instead of six digits. It is the only option that lowers friction *and* raises assurance. It costs a dependency decision, so it is a question (§9 Q6), not a plan.
- A3 trades a factor for convenience on the least protected surface. A4 removes the factor a thief is least likely to have.

### 4.3 The step-up list (proposed, normative in the ADR draft)

The class stays **a rule, not a list** (routes.go): every operator route that creates a principal, credential, link, permit or hook; grants a right or access; removes or ends a person; or changes server policy. Brakes and reductions never prompt: pausing invites, revoking a hook, closing a link, ending one's own sign-ins. §2.2 is today's application of the rule. The proposal changes it in three places, all for **kept** sign-ins only:

1. **Limited member links need a proof on a kept sign-in.** `reauthOperatorsUnlessLimited` defers the proof only for an ordinary session, which has just shown both factors within 12 hours. On a kept sign-in, any operator member link needs a proof. Reason: a limited link is the one way a stolen kept sign-in makes accounts that survive its revocation (phone amendment, residual row 3).
2. **An owner's audit export needs a proof on a kept sign-in.** `reauthNonOwners` keeps its owner exemption for ordinary sessions only. Reason: the export names every member and every private channel. That is the largest single read a thief could take away.
3. **The proof slides while it is used, up to a cap.** Every request that a standing proof admits extends it to now + 10 minutes, but never past **30 minutes after the code was typed**. A burst of admin work, or deciding a queue of approvals on a kept sign-in (decision B), then needs one code, not one every 10 minutes. This needs the proof's start time on the credential row: one migration, `credentials.recent_auth_since`.

Two candidates were considered and left out:

- **Ending one's own other sign-ins** (`DELETE /v1/credentials/mine/{id}`, self revoke-all) stays out. It is the owner's own lost-device response, and a thief who uses it only signs Nick out, which a password and code undo.
- **Changing a channel's visibility to public** stays out of this amendment. It exposes a private channel's history to members, but it is administration, not identity. It belongs with the moderation and permissions work (§10 follow-up).

New routes from goal C (§6.4) join the class under the existing rule; nothing special is needed.

### 4.4 Security analysis: what step-up bounds and what it doesn't

**Threat 1: a stolen laptop, unlocked or with the login password known.** The keyring is open, so the vault releases the kept bearer.

| The thief can (bounded by expiry or revocation) | The thief cannot, without the password **and** a current code |
| --- | --- |
| read every channel and DM `nick` can, post and call as him | create, disable, hide or re-role anyone; change permissions or manifests |
| see the member list, reports, and run channel moderation | mint, rotate or renew credentials; make sign-in, reset or enrolment links |
| sign Nick out of his other sessions | decide **any** approval (decision B), so no gated admin-door action runs |
| make limited member links — **today; not after §4.3 item 1** | change server settings, joining, invites, DMs, translation |
| export the audit trail — **today; not after §4.3 item 2** | add people to channels or grant `can_decide` / `manages` |

How it ends: 14 days idle or 30 days hard; **Your sign-ins** from another session; another owner; `CONCHD_OPERATOR_KEEP_SIGNIN=off` on the host; `conchd operator recover` (ADR-012 phone amendment item 10). Full-disk encryption and a screen lock are what keep a powered-off or locked laptop from becoming this case. They are outside Conch, and the Phase 0 runbook says so.

**Threat 2: a stolen bearer token** (malware, a log leak, a copied vault on a compromised account). The bearer works from anywhere, as above. A proof is bound to the credential that made it, so a proof standing at the moment of theft is inherited. That is the cost of §4.3 item 3: up to 30 minutes instead of 10. Malware that can read the vault can usually also capture the password at the next step-up. Step-up bounds an *opportunistic* thief, not one who controls the device.

**Threat 3: phishing the code.** Unchanged. TOTP is phishable; only A5 fixes that.

**What step-up never bounds:** anything an agent does. Agents act through their manifest and, for administration, through the approval-gated door. That is their step-up, decided by a human who must prove themselves to decide.

## 5. Goal B: a window-only operator sign-in is no longer lost on a rail switch

### 5.1 Options

| | Option | Notes |
| --- | --- | --- |
| B1 | **Suspend and resume.** On a switch away, main keeps the window-only operator bearer in memory, as it already keeps an unkept member's (`#held`). On return it checks `GET /v1/whoami`. Confirmed: the window resumes with no prompt. 401 (idle-expired, revoked): the sign-in form. At quit, main revokes every held operator bearer, best effort and bounded. | The server's 12 h and 1 h idle limits are unchanged. While suspended, nothing uses the bearer, so the 1-hour idle limit ends a sign-in left alone. |
| B2 | Ask at switch time, "Keep this sign-in while you're away?" | One more dialog; friction is what we are removing. |
| B3 | Upgrade the window-only sign-in to a kept one on the switch | Not possible: keeping needs the opt-in **at mint**, with a code, and protected storage. |
| B4 | Leave as is | The refusal `operator-window-only` and its confirm dialog stay. |

### 5.2 Recommendation: B1

The bearer already sits in main's memory for as long as the window is shown. B1 only keeps it there while another server is shown, for at most the server's own idle limit. An attacker who can read main's memory can read it in either case. The real change is that the scope of an ordinary desktop operator sign-in becomes **the app run**, not **the window**. ADR-012 (desktop amendment item 2) and ADR-009 item 6 call it "tab or window scope", so this needs the ADR text in the draft (item 4 there). The browser is unchanged: a tab is still the scope.

Details:

- Held operator bearers are never written to disk, never sealed, and never handed to the page. The page sees only "signed in" for the profile, as today.
- A held operator sign-in counts toward the rail's "signed in" marker but is never labelled "kept".
- A switch no longer asks for confirmation. `ProfileSwitchRefusal` `operator-window-only` is retired in the desktop bridge, which is not `pkg/schema`.
- **Sign out** on the profile, **Remove server**, quit and an update restart each revoke the held bearer, as a switch does today.
- A proof is bound to the credential, so one standing when Nick switched away still stands when he returns, until its own expiry.
- With A1 working everywhere this path is rare. It remains the fallback for a server without keeping, a locked keyring, or an operator without TOTP where password-only is allowed.

## 6. Goal C: one account onto many of one owner's servers

### 6.1 What it costs today, per server

1. As owner, make a member link (with landing channels, at most 32, to skip channel adds).
2. Open it in the desktop with **Add a server**, choose the name `loki` and a password, and sign up.
3. Add `loki` to each private channel beyond the 32 landing channels, one at a time.
4. On a server already saved for `nick`, the sign-up is refused `other-account`, so first add a second entry for the same address.

That is six times, and the same password typed six times.

### 6.2 Options

| | Option | Server change | Notes |
| --- | --- | --- | --- |
| C1 | **Personal account link.** A member link that names its account. The owner sets `name: "loki"` and the channels. The redeemer sets only a password, and the name is reserved until the link closes. | Additive `name` field on `CreateInviteRequestV2`, a reserved-name rule in the store, and a migration. Amends ADR-013 decision 5's link model. | Still one link and one redeem per server. Name reservation is new store logic with its own enumeration and squatting questions. |
| C2 | **Owner provisioning from an existing session.** The owner, already signed in (kept) on the server, creates the member, adds it to channels, and issues a one-use link that sets its first password. | **None**, if an existing link purpose sets a first password on an account with none (Phase 3 verifies; see §6.5). Optional: a bulk membership route. | Every step is a route already in the step-up class, so one proof covers it. |
| C3 | **C2, run by the desktop across all the owner's servers.** One form: account name, a password typed once, a choice of servers, and "every channel except …". For each chosen server where the owner holds a kept sign-in, desktop main runs C2, redeems the link with the password, and saves the result as a second account on that server (§6.3). | As C2. | One form, one code per server (the proof for that server's batch), done. |
| C4 | **The AI admin provisions** (`create_member` and `add_channel_member` are direct door actions today). | A door action to issue the first-password link, approval-gated, decided only by a holder of `act_as_members`, the link handed to the requesting operator as `issue_recovery_reset_link` does. | Each server still needs an approval decision, and on a kept sign-in each decision needs a proof. Not less work for Nick than C3. Worth having for a person who uses only MCP. |
| C5 | Cross-server accounts (federation, a shared identity) | A trust relationship between servers | Breaks the one-server trust domain (§3). Rejected. |

### 6.3 The desktop's one-account-per-entry rule

Keep the store's rule. It is what makes a saved sign-in unambiguous: one origin, one principal id. Two entries for the same origin with different principals are already allowed ([`store.ts`](../../desktop/main/profiles/store.ts)). Change the UI around it:

- **On `other-account`**, the sign-in form offers **Save as another account on this server**. That makes a new entry for the same origin and binds it to the account that just signed in, instead of signing it out.
- **The rail groups entries by origin.** One server icon with an account switcher (`nick` / `loki`), each account with its own vault entry, keep state and window. Switching accounts is a profile switch, so goal B's suspend applies to it too.
- **Add a server** accepts an address that is already saved and asks "Another account on *server*?" rather than refusing.

### 6.4 Recommendation: C3, built on C2; C4 later; not C1 or C5

- C3 turns six links, six sign-ups and many channel adds into one form, with no server trust and, ideally, no server change.
- **The password is typed once and sent to each server.** Each server stores only its own Argon2id hash. The cost is password reuse across the owner's own servers: whoever controls one server's process can capture the password at a sign-in and replay it to the others. All six are the owner's, run on hosts he controls, so this is the same trust he already places in each. The form offers **Use a different password on each server** (generated, kept only in the vault as the sign-in, never stored) for anyone who disagrees. Since the desktop keeps member sign-ins by default, the password is rarely typed again either way.
- **"Every channel except admin"** is resolved per server at provisioning time: the form lists each server's channels with the ones whose name matches the exclusions unticked. It does not follow channels created later. Following new channels is a membership policy, not a sign-in problem, and is left out (§10).
- **Recovery for the owner's own secondary account:** the same desktop action, **Reset password** on the account row, run from the owner's kept operator sign-in: issue a reset link for `loki` (`act_as_members`, a proof) and redeem it in place. No recovery request, no AI-admin approval, no out-of-band check, because the owner is verifying himself. The account notice and audit still record it. Provisioning also offers to generate `loki`'s recovery codes (ADR-018 B-2) and save them where the owner chooses.

Bulk membership: C3 can loop over `POST /v1/channels/{channel}/members`, one request per channel, inside one proof. A bulk route, `POST /v1/principals/{id}/channel-memberships` with up to `MaxInviteChannels` names, atomic, in the step-up class, with `can_decide` and `manages` forced off, is a Phase 3 option (§9 Q8), not a prerequisite.

### 6.5 Security analysis for C

- **Every step stays behind the owner's step-up and the existing permissions:** `manage_members` to create, `manage_channels` to add, `act_as_members` to issue the link. Nothing new is ungated. C3 is a client composing public routes; it holds no power the owner's session doesn't already have.
- **The first-password link** is single use, bound to the principal, its purpose and its authentication generation, 10 minutes by default and one hour at most, with the secret in the URL fragment (the existing reset-link rules, [`sign_in_links.go`](../../internal/server/store/sign_in_links.go)). In C3 it never leaves desktop main: issued, redeemed and spent in one run, never shown, never logged.
- **Open check, Phase 3:** whether a `reset` link (or the `enrollment` proof) redeems on an account that has never had a password. If neither does, the smallest change is to let a `reset` link set a first password on a passwordless human account. That stays inside the existing purpose vocabulary, so no schema version bump. A new purpose value would be an addition to a closed vocabulary and goes through `schema-change`.
- **A stolen kept operator sign-in cannot use C3** without the password and a code, because all three steps are in the class.
- **Agents:** C4 keeps agents first-class. An AI administrator can provision a member exactly as the owner can, through the door, with the link step approval-gated as `issue_recovery_reset_link` is today.

## 7. ADR changes, schema, migration and client work

### 7.1 ADR changes

| Change | Where |
| --- | --- |
| §4.3 items 1–3: kept sign-ins widen the class for limited links and owner audit export; the proof slides up to 30 minutes | ADR-012 amendment draft, items 1–3 |
| §5: an ordinary desktop operator sign-in lasts the app run, not the window | ADR-012 amendment draft, item 4 (amends the desktop amendment item 2 and ADR-009 item 6's "tab-scoped") |
| The step-up rule stated once, with brakes and reductions excluded, and agents' equivalent named | ADR-012 amendment draft, item 5 |
| C2 and C3 | No ADR change: existing routes and rules. A first-password `reset` on a passwordless account is a one-line note on ADR-018 item 4 if Phase 3 needs it; it can ride in the Phase 3 PR's ADR note, and Nick decides (§9 Q7). |
| C1, if chosen instead | An ADR-013 amendment (a link that names its account) |
| A5, if chosen | Its own ADR (a new factor, a dependency) |

### 7.2 Schema impact (`pkg/schema`)

- **Phases 1–2: no wire change.** `auth.recent_auth_until` already reaches clients in whoami ([`auth.go`](../../pkg/schema/auth.go)). With the slide it simply moves. The `ProfileSwitchRefusal` change is in `web/src/platform/desktop/bridge.ts`, not `pkg/schema`.
- **Phase 3:** none if the existing purposes suffice. Otherwise one of the two options in §6.5. An optional bulk membership route adds `CreateChannelMembershipsRequestV1` and `CreateChannelMembershipsResponseV1`, new names, additive. Each goes through the `schema-change` skill, with golden fixtures in `pkg/schema/testdata/` and the TypeScript tables regenerated (`go generate ./pkg/schema`).
- **MCP tools:** the ADR-001 minimum set is unchanged. C4 adds one admin-door catalog entry (`issue_first_password_link`), served by the existing admin tools, so no new tool.

### 7.3 Migration

- One column, `credentials.recent_auth_since` (nullable, Unix ms), for the slide cap. It is set wherever `recent_auth_until` is set, and cleared with it by every existing path (password change, reset, policy switch, restore, role change).
- No data migration. Existing proofs without a start time are treated as started at `recent_auth_until − 10 min`, so they never slide past the cap.
- Desktop: none for profiles. Existing duplicate-origin entries already pass the store's validation and simply group on the rail.

### 7.4 Client work

| Client | Work |
| --- | --- |
| Desktop | B1 suspend and resume; the grouped rail and **Save as another account**; C3 provisioning form and runner; **Reset password** for the owner's own account; an "admin unlocked for N min" chip from `recent_auth_until` |
| Web | The chip; `Reauth.tsx` copy that says what is being unlocked and for how long; nothing else (the browser keeps tab scope) |
| CLI | Parity for C: `conch admin provision-member --name loki --password-stdin --channels-except admin` against the current server. Running it over several servers is a shell loop over the user's saved servers, which keeps the CLI one-server-per-call. `conch reauth` prints the new expiry. |
| Android | Nothing new: decision B and its proofs benefit from the slide. |

## 8. Phased issues

Each is one issue, one branch, one PR (CLAUDE.md rule 5). Security-sensitive ones get a `security-reviewer` pass.

| Phase | Issue | Area | Blocked by | Notes |
| --- | --- | --- | --- | --- |
| 0 | **Get kept operator sign-ins working on all six servers.** Per server: release ≥ alpha.32, `CONCHD_OPERATOR_KEEP_SIGNIN` not `off`, desktop storage status protected (`v11`), box ticked. A checklist and a `docs/desktop/` note. | ops, docs | — | No code. Does not change Nick's live setup uninvited; it gives him the list. |
| 1a | **Desktop: suspend and resume window-only operator sign-ins** (§5) | desktop | ADR amendment item 4 merged | security review |
| 1b | **Desktop: two accounts on one server** — Save as another account, grouped rail, Add a server for a saved address (§6.3) | desktop | — | design-doc change to `linux-desktop.md` §4 in the same PR |
| 2a | **Server: kept sign-ins need a proof for operator member links and owner audit export** (§4.3 items 1–2) | server | ADR amendment items 1–2 merged | security review; `TestRecentAuthClass` rows for kept vs ordinary |
| 2b | **Server: sliding proof with a 30-minute cap** (§4.3 item 3) | server, store | ADR amendment item 3 merged | migration; **approval-path** (it changes when a kept sign-in may decide): end-to-end request → notify → resolve → audit test, labelled `approval-path`, Nick merges |
| 2c | **Web and desktop: "admin unlocked" chip and clearer re-auth copy** | web, desktop | 2b | |
| 3a | **Server: verify, and if needed allow, a first password from a reset link on a passwordless member** (§6.5) | server | Q7 | security review; isolation rows for guest, agent, operator, disabled |
| 3b | **Desktop: provision my account on my servers** (C3) with per-server or shared password, channel picker, recovery-code offer | desktop | 1b, 3a | security review; never logs the link or the password |
| 3c | **CLI: `conch admin provision-member`** | cli | 3a | parity |
| 3d | *(optional)* **Server: bulk channel memberships route** | schema, server | Q8 | `schema-change`; in the step-up class |
| 4a | **Desktop: Reset password for the owner's own secondary account** | desktop | 3a | |
| 4b | *(optional)* **Admin door: `issue_first_password_link`** (C4) | server, schema | 3a, Q9 | approval-gated; decider needs `act_as_members` |
| 5 | *(deferred)* **Security-key step-up (WebAuthn)** | ADR, server, web, desktop | Q6, a new ADR, dependency sign-off | |

## 9. Decisions for Nick

1. **Is the everyday account `loki` the main answer, with `nick` kept on desktop for administration?** Recommended: yes. `loki` (member, kept by default, no code) for chat and voice on all six servers; `nick` kept on desktop for admin and approvals, one code per server per 30 days plus step-up.
2. **Run Phase 0 first and decide the rest after seeing what it fixes?** Recommended: yes. Kept sign-ins may already remove most of the codes.
3. **Widen step-up on kept sign-ins to operator member links (including limited ones) and owner audit export (§4.3 items 1–2)?** Recommended: yes. It adds a prompt only to rare actions and closes the residual where a stolen laptop makes lasting accounts.
4. **Let a proof slide while in use, capped at 30 minutes after the code (§4.3 item 3)?** Recommended: yes, 30 minutes. Alternatives: keep 10 fixed (more codes), or a 60-minute cap (more exposure if the bearer is stolen mid-session).
5. **Change ordinary desktop operator sign-ins from window scope to app-run scope, suspended on a switch (§5, B1)?** Recommended: yes.
6. **Open a separate track for security-key (WebAuthn) sign-in and step-up, which needs a new dependency or a hand-written verifier?** Recommended: yes as a track, after Phases 0–3, with its own ADR and your dependency sign-off. It is the only option that reduces friction and raises assurance at once.
7. **If no existing link sets a first password, let a `reset` link set one on a never-passworded member (no new purpose value), noted on ADR-018?** Recommended: yes, rather than a new purpose.
8. **Add a bulk channel-membership route, or let clients loop?** Recommended: loop first. Add the route only if per-channel calls prove slow or hit rate limits.
9. **Should the AI admin be able to provision accounts end to end (C4)?** Recommended: yes but later (Phase 4), approval-gated with an `act_as_members` decider, so an agent can do what the owner can.
10. **One password for `loki` on all servers, or a generated one per server?** Recommended: offer both, default to one shared password, because all six servers are yours.
11. **Remembered-device sign-in without a code (A3)?** Recommended: no. Use the desktop kept sign-in, and the member account in browsers.

## 10. Out of scope, and follow-ups

- Channels created after provisioning are not joined automatically ("follow new channels"): a membership-policy question for the permissions work.
- Requiring a proof to make a private channel public: belongs with moderation and permissions.
- Kept sign-ins in the browser: stays excluded (ADR-012 phone amendment item 9).
- iOS: as in ADR-012.
