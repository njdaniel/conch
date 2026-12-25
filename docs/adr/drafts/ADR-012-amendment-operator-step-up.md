# Draft: ADR-012 amendment, step-up for sensitive actions on every server, and operator sign-ins that last while used

- **Status:** Draft for Nick. **Not accepted.** It takes effect only when Nick merges the PR that appends the block below to ADR-012. The model is his decision of 2026-12-24 ("Adopt it (Recommended)", the decision comment on PR #2986, repeated on #2893 and #2894); the details below follow the security review of that day, and the open questions at the end are his to answer.
- **Goes in its own PR,** separate from the design, so Nick reviews the ADR text on its own.
- **Design:** `docs/design/sign-in-friction.md` §0 and §4–§7 (PR #2986, branch `design/sign-in-friction`), which folds in and supersedes the kept-browser design of PR #2893 and the browser amendment draft of PR #2894.
- **Approval path:** item 2 (approval decisions need a proof) and item 6 (the browser class mints deciding sign-ins) are approval-path. Their implementation carries end-to-end tests of request → notify → resolve → audit, is labelled `approval-path`, and Nick merges it (CLAUDE.md rule 3).
- **Not in this amendment:** members moving off `localStorage` (a follow-up, open question Q7); the desktop app-run scope of the step-up amendment's item 4, which is unchanged and matters only on `required` servers; the passkey routes themselves (ADR-025).

How to apply: append the block below to ADR-012 after the amendment "Operators sign in like members", as earlier amendments were added. Accepted text above it isn't edited.

---

## Amendment: Step-up for sensitive actions on every server, and operator sign-ins that last while used

- **Status:** Proposed. Nick signs off on the PR and accepts the amendment by merging it.
- **Date:** 2026-12-24
- **Decider:** Nick (Tier-H)
- **Proposal:** Nick, 2026-12-24, on PR #2986: operators are never signed out while they use a server, and a code or passkey is asked only for sensitive admin actions, with one proof covering 10 minutes and up to 30 while they keep working, and a notice for every new operator sign-in. Asked whether to adopt this for operators on his optional servers, he answered "Adopt it (Recommended)". Earlier, on #2893 (2026-12-23): "as an operator I don't want to be kicked off. The extra security should only be for certain admin actions."
- **Amends:**
  - **The amendment "Operators sign in like members", item 2** ("No password prompts before administration, for anyone", and "Approval decisions need no proof: decision B goes"): **reversed** for the actions in item 1 below, on every server. Its "Amends" entries that confine the step-up amendment and the re-authentication class to `required` servers are reversed with it.
  - **The same amendment, item 1** ("each client stores it as it stores a member's"): an operator's browser sign-in moves to the cookie class of item 6, and operator sign-ins get the lapse windows of item 4 instead of the invite lifetime.
  - **The same amendment, item 3:** unchanged in its rules (the current password, and the factor where enrolled, in the request itself). Item 3 here only adds that such a request is its own proof.
  - **The step-up amendment, items 1, 2 and 5:** item 1's limited form (kept and app sessions only; design Q6 answer (a)) becomes answer (b): every operator member link needs a proof, from every human session. Item 2's owner exemption ends for every long-lived sign-in. Item 5's rule is restated in item 1 below and applies on every server. Its item 3 (the slide) applies on every server, unchanged. Its item 4 (desktop app-run scope) is unchanged.
  - **The phone amendment, decision B** (a proof for every approval decision from a kept sign-in): widened to every human session (item 2).
  - **The phone amendment, item 9** ("The phone browser stays excluded") and its Alternatives row "Keep in the phone browser too": superseded for the cookie class of item 6. Their reason, a bearer readable by script, does not apply to it.
  - **[ADR-009](../ADR-009-guests-and-open-joining.md) item 6** ("tab-scoped sessions"): an operator's browser sign-in outlives the tab, on servers that are not `required`.
  - **`internal/server/auth.go`'s rule that cookies are never consulted:** it holds for every route except the three named in item 6.
  - **Not amended:** `required` keeps today's classes (12-hour sessions, kept sign-ins, codes at sign-in), except that items 1–3 apply there too (Q3). Sign-in links, device links and resets still exclude operators ("Operators sign in like members", item 1). Script credentials and agents stay outside the step-up class.

### Context

After "Operators sign in like members" (#3121, built in #3137), a server that is not `required` asks nobody for anything before administration. Two checks let everything through: `recentAuthGate` returns early when `operatorsAsMembers` is true (`internal/server/operator_auth.go:587`), and `requireKeptRecentAuthTx` (`internal/server/store/passwords.go:1473-1491`) returns nil for any credential that isn't kept, and for a kept one too where operators sign in as members. So on Nick's servers an unlocked, unattended device holding an operator sign-in can make links, change roles and permissions and decide every approval, including gated admin-door actions.

Three further gaps:

- **Operator browser bearers sit in `localStorage`** wherever operators sign in as members (`keepPlaceOf`, `web/src/api.ts:885`), readable by any script on the origin for the life of the sign-in.
- **No notice of a new operator sign-in** except on the kept path (`insertKeptOperatorSignInTx`, `internal/server/store/kept_sign_in.go:81`). A password-only or member-class operator sign-in tells nobody.
- **Long-lived sign-ins slip through two exemptions** written for 12-hour sessions: the owner's audit export (`reauthNonOwners`) and #2830's limited links (`reauthOperatorsUnlessLimited`) both test `!cred.Kept`, and a member-class operator credential is not kept.

Nick wants to stay signed in and be asked only before sensitive actions.

### Decision

1. **The step-up class, on every server, for human sessions.** Whether a request needs a proof depends on the caller's role and session, never on `CONCHD_OPERATOR_TOTP`. A *human session* is a credential made by signing in (`RequestCredential.Session`); script credentials and agents stay outside, as today, bounded by their manifests and the approval gate. The class is:
   1. **Every route in `recentAuthRoutes`** (`internal/server/routes.go:607-682`), each under its rule (`reauthAlways`, `reauthOnOthers`, `reauthOperators`, `reauthNonOwners`). `reauthNonOwners` exempts an owner only on a short-lived session (a `required` server's 12-hour operator session); on a **long-lived** sign-in (kept, or renewable) the owner needs a proof for `GET /v1/audit` and `GET /v1/audit/permissions`.
   2. **`POST /v1/approvals/{id}/decisions`** (item 2).
   3. **Operator member links, limited ones included,** and claiming a link request: `POST /v2/invites` from an operator and `POST /v2/invites/requests/{id}/claim`. `reauthOperatorsUnlessLimited` and its deferral (`proofDeferringRoutes`) go; the route becomes `reauthOperators`. A member's own links are unchanged.
   4. **The account's own security:** changing the password; enrolling, confirming and removing TOTP; generating recovery codes; setting or changing a recovery email; making a device link.
   5. **Registering and removing a passkey** (ADR-025).
   6. **Admin-door writes:** `POST /v1/admin/actions` and `POST /v1/admin/actions/{approval_id}/run` from a human session. The door dispatches through the guarded mux, so the dispatched route's own rule applies to the human's credential; a test pins that every catalog action whose REST route is in the class is refused to a human session without a proof, through the door as through REST.

   **Brakes never need a proof:** revoking a hook (`DELETE /v1/hooks/{id}`), closing a link (`DELETE /v1/invites/{id}`, `DELETE /v1/sign-in-links/mine/{id}`), pausing invites, and ending one's own sign-ins (`DELETE /v1/credentials/mine/{id}`, `DELETE /v1/credentials/current`, one's own sign-out everywhere).

   **The rule stays a rule:** a human session needs a proof for any route that creates a principal, credential, link, permit, passkey or hook; grants a right or access; removes or ends someone else; changes server policy; changes the account's own factors or recovery; or decides an approval. `recentAuthRoutes` and `TestRecentAuthClass` are its application and are kept in step with it; a new route joins the class by the rule, and the test fails the build when a route is in neither list.

2. **Approval decisions need a proof, from every human session.** `checkDeciderAuthorityTx` requires a standing proof on the deciding credential for every human session, kept or not, on every server, and slides it in the deciding transaction, as decision B does for kept sign-ins today. Authorization is unchanged: the decider rules and the gates of ADR-014's A2 still decide who may decide. Each decision's audit detail records the start time of the proof it was decided under, its factor and, for a passkey, the passkey's row id (ADR-025 decision 3). **This item is approval-path.**

3. **The proof.** A proof is one of:
   - the password and, where the person is enrolled, a current second factor (TOTP code or passkey);
   - a user-verifying passkey of the bearer's principal, alone (ADR-025 decision 1).

   An operator or member with no second factor proves with the password alone. A proof stands for **10 minutes**, slides on each admitted 2xx write or committed store check to now + 10 minutes, never past **30 minutes after it was made**, and is **bound to the one credential that made it** (the step-up amendment's item 3, unchanged, now on every server). Every existing clearing path clears it. A request that itself carries the password and the factor, as item 1.4's routes already require ("Operators sign in like members", item 3), is its own proof: it needs no standing one, and it writes one on its credential as `POST /v1/reauth` would. A sign-in that proved the proof's factors at that moment gets a proof at mint (Q2). A resume, a renewal, a restore or a desktop resume never makes, carries or extends one.

4. **Lapse: never signed out while in use.** On a server that is not `required`, an operator's sign-in lapses only after it goes unused:
   - **30 days** in a browser (the cookie class, item 6);
   - **90 days** on desktop and Android, and in the CLI.

   Each use moves the lapse forward. There is no hard limit (Q6). The client is the one the sign-in request declared, recorded on the credential at mint (the step-up amendment's item 1 already records it); a false claim only shortens or lengthens the window within these two values, and changes no right. Members keep the lifetime of the invite they joined through (unchanged). Revocation is unchanged: Your sign-ins, sign out everywhere, disable, a password change or reset, `conchd operator recover`, a switch to `required`.

5. **Every new operator sign-in leaves a notice.** Every credential minted for an operator by signing in, on every client and every path (password, password and factor, passkey, the browser class's mint, the desktop and Android hand-offs), writes an account notice in its minting transaction, naming the client and device name, never the token or the address. It is shown to the operator's other sessions; dismissing it from a long-lived sign-in needs a proof, as dismissing a kept-sign-in notice does today. The kept path's `operator_sign_in_kept` notice is folded into it. The notice kind is an additive schema value (through the `schema-change` skill).

6. **The browser: a `__Host-` cookie class for operators.** On a server that is not `required`, an operator's browser sign-in is held in a cookie that script cannot read, and exchanged for short bearers held in page memory:
   - **The cookie:** `__Host-conch-keep-<instance>=conch_keep_<family>.<secret>; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=<30 days>`. `<instance>` is a random per-store id; `<family>` is a random handle fixed for the sign-in's life; `<secret>` is 32 random bytes, stored only as a hash. **`Max-Age` moves forward on each rotation,** so the cookie and the server's 30-day lapse end together.
   - **Not a bearer.** The kept browser credential's own token is never accepted as `Authorization: Bearer`.
   - **Exactly three routes touch the cookie:** the success branches of the sign-in steps that mint it (`POST /v1/login` for an operator who is not enrolled, `POST /v1/login/totp` and the passkey sign-in step for one who is) set it; `POST /v1/sign-ins/resume` reads, rotates and clears it. Every other route reads only `Authorization`, and a route-table test sends the cookie alone to every other route and expects 401.
   - **Minting** needs the password and, where enrolled, the second factor, or a user-verifying passkey: the same factors as a proof (item 3).
   - **Resume** answers a **one-hour access bearer**, non-renewable, which the page holds in memory only and never writes to `localStorage`, `sessionStorage`, IndexedDB, the Cache API or a URL. The access token resolves to its parent credential, with all of the parent's checks; long-lived connections opened with it close at its expiry.
   - **Rotation with replay detection.** Every resume issues a successor secret. A secret that is current, or an outstanding successor, is accepted; one retired in the last 60 seconds gets `409 resume_retry`; **any other secret under a live family is a replay**: the sign-in and its access tokens are revoked in the same transaction, the replay is audited and the operator gets an account notice.
   - **CSRF checks**, on each of the three routes, all required, failing closed: method POST with a JSON body; `Sec-Fetch-Site: same-origin`; `Origin` equal to `https://<Host>` (or `http://<Host>` on loopback only), never taken from `--allowed-origins`; a custom header `Conch-Keep: 1`; and `SameSite=Strict` on the cookie. A failed check on a mint gives no cookie: the sign-in answers as an ordinary 12-hour session in the tab, which also blocks login CSRF. On resume it is `403 resume_refused`.
   - **One host name, one conchd.** Keeping is refused when `Host` carries a port other than 443 (loopback excepted), or the configured LiveKit host equals the request's host. `docs/deploy.md` states that the host name serves nothing but this conchd.
   - **No box.** As for members ("Operators sign in like members", item 1), there is no Keep me signed in choice; item 5's notice and Your sign-ins are how a sign-in on a shared device is seen and ended.
   - **The mint is approval-path,** because the sign-in it makes may decide approvals.

7. **One-flow account setup across one's own servers (design C3).** The desktop composes public routes, server by server, under the owner's proof on each; no server trusts another. It:
   - **refuses** on a server where the name already exists, unless that principal id is already bound to a saved profile on this desktop for that server;
   - uses **a generated password per server** by default, never stored or shown, and warns before a password shared across servers is used;
   - records **a result per server** (made, refused and why, or failed at which step), shown at the end;
   - **disables a member it made when no password was set** on it (a later step failed), in the same run;
   - refuses a server reached over **plain `http`** except on loopback.

   The owner notice of design Q11 is **mandatory**: issuing a reset or first-password link for an account notifies the server's owners (Q5).

### Alternatives

| Choice | Reason |
| --- | --- |
| Keep #3121 item 2 (no prompts anywhere) | An unattended unlocked device, or a stolen bearer, is full control with no further check, approvals included. Nick asked for protection of "certain admin actions". |
| Step-up only on `required` servers | Nick's servers are the optional ones; the protection is wanted there. |
| A hard limit on browser sign-ins (14 or 30 days) | Nick: never signed out while in use. Rotation with replay detection, the notice and revocation bound a stolen cookie instead. |
| Keep operator browser bearers in `localStorage` (the interim of #3170) | Any script on the origin can copy a long-lived operator bearer and replay it for weeks. The cookie keeps the long-lived secret out of script's reach; only a one-hour bearer is readable. |
| A session cookie on every route | Every state-changing route becomes CSRF-exposed and cookie-authenticated sockets bring back cross-site WebSocket hijacking. The exchange keeps the cookie on three routes. |
| The hand-off from desktop to phone (#2893's option a2) | Not needed: the phone signs in with the password and the code or a passkey, and stays signed in. It can be added later on its own. |
| Code-only step-up | The device is often stolen with its security key; the password is the factor least likely to be with it (the step-up amendment's row). A user-verifying passkey is allowed because it checks a PIN or biometric. |
| Limited links stay proof-free from browser tabs (Q6 answer (a)) | Browser sign-ins are no longer tab-scoped; a long-lived one would make accounts that outlive its revocation. Answer (b) now. |

### Security considerations

| Risk | Effect of this amendment |
| --- | --- |
| An unattended unlocked device, or a stolen bearer, with no proof standing | **Narrower than #3121:** it can read, post, call and moderate as the person, but cannot make people, links or credentials, grant rights, change policy, change the account's factors, decide approvals or run admin-door actions without the password and factor. |
| A bearer stolen while a proof stands | Up to 30 minutes of continued use, bound to the one credential, cleared by every clearing path (as the step-up amendment). |
| A stolen browser cookie (profile copy, rooted phone) | Works until either copy rotates past the other; the next resume by the other side is a replay and ends the sign-in, with a notice. If the owner never returns, it lasts to the 30-day lapse. Not defended in v1 by key binding (a follow-up). |
| Script injected into the page | Can call resume and get one-hour bearers while it runs, and act within a proof the person has just made. Cannot read the cookie's secret, keep access after it stops beyond the hour, or make a proof itself. Under `script-src 'self'` and no `dangerouslySetInnerHTML`. |
| A sign-in nobody notices | Item 5's notice on every operator sign-in, and Your sign-ins. |
| A lasting window of 30 or 90 days unused | Longer than today's 12 hours. Accepted by Nick for staying signed in; the proof guards the sensitive actions. `required` is the way back, server by server. |
| An approval decided by whoever holds the device | Closed: every human decision needs a proof (item 2). |
| Agents | Unchanged. Their equivalent of step-up is the manifest and, for administration, the approval gate a proven human decides. |

### Consequences

- **Schema** (through `schema-change`; additive, so no version bump unless review says otherwise): the new account-notice kind; the resume request and response (`ResumeRequestV1`, `ResumeResponseV1`); the `resume_refused` and `resume_retry` error codes; any whoami or credential-list fields the browser class needs. Golden fixtures in `pkg/schema/testdata/`, TypeScript regenerated.
- **Migration:** the access-token table; the family, current, successor and retired secret hashes on the kept browser row; the declared client on every operator sign-in (where not already stored).
- **Approval path:** items 2 and 6, each with its end-to-end test, labelled `approval-path`, merged by Nick.
- **Tests:** `TestRecentAuthClass` under `optional` and `required`, with rows for short-lived and long-lived sign-ins (the owner audit export and limited links); the admin-door pin of item 1.6; the brakes admitted without a proof; a decision refused without a proof and admitted within one, with the proof's start time, factor and passkey in the audit; the notice on every sign-in path; the lapse moving on use and ending at 30 and 90 days; the cookie class's route-table, CSRF, rotation, replay and Host tests; C3's refusals.
- **Security review** for each implementation PR.
- **Docs:** `docs/deploy.md` (the one-host-name rule, the lapse windows, `required` as the way back); the release notes.

### Open questions for Nick

Each has a recommendation; the text above follows it.

- **Q1. Who needs a proof to decide an approval?** (a) every human session, members who decide included; (b) operators, and anyone deciding a gated approval. **Recommended: (a).** A decision is the approval loop's authority; the slide makes a queue of decisions one prompt, and a passkey makes it a touch.
- **Q2. Does a sign-in come with a proof?** **Recommended: yes,** for 10 minutes, when the sign-in proved the proof's own factors at that moment (password and factor, or a UV passkey), so signing in to do one admin task asks once. Never on a resume, renewal, restore or desktop resume.
- **Q3. What does `required` keep?** **Recommended:** its 12-hour sessions, kept sign-ins and codes at sign-in, unchanged, so Nick's test server keeps today's strict rules; items 1–3 and 5 apply there too (they are as strict or stricter); the cookie class (item 6) and lapse windows (item 4) do not, so its browser sign-ins stay tab-scoped.
- **Q4. Is a browser proof bound to the parent credential or to the one-hour access token?** **Recommended: the parent.** Tabs share one access token, so binding to the token would add little against script in the page and would make every tab prompt separately.
- **Q5. Which owner notice is mandatory?** **Recommended:** every reset or first-password link issued for an account notifies each owner other than the issuer, besides the target's own notice. It needs no record of whose secondary account is whose.
- **Q6. A hard limit on any operator sign-in?** **Recommended: none,** per "never signed out while you use a server". Alternative: one year.
- **Q7. Members onto the cookie class:** **Recommended:** a follow-up issue after the operator class ships, under this same item 6, with no further ADR text: the class does not depend on role.
- **Q8. The operator bearers already in `localStorage` at the upgrade.** **Recommended:** the web client drops and revokes its stored operator bearer once a cookie sign-in succeeds, and asks for one sign-in; the server stops renewing a browser-declared operator sign-in that is not of the cookie class one release later, so the rest lapse within 30 days. Nothing is revoked at the upgrade itself.
