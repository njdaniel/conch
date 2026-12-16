# Draft: ADR-012 amendment: step-up on kept sign-ins, and desktop sign-ins that survive a server switch

- **Status:** Draft for Nick. **Not accepted.** It takes effect only when Nick merges the PR that appends the block below to ADR-012.
- **Goes in its own PR,** separate from the design doc, so Nick reviews the ADR text on its own.
- **Design:** [docs/design/sign-in-friction.md](../../design/sign-in-friction.md) §4 and §5. Its §9 lists the questions. Items 1–5 below assume the recommended answers to Q3, Q4, Q5 and Q6; a "no" to any of them removes or changes that item. Revised 2026-12-16 to the security review's findings F1, F2, F4, F5 and F6.
- **One amendment, items approved separately.** Merging accepts the text; each item is implemented in its own issue (design §8: 1a, 2a, 2b).
- **Not in this amendment:** account provisioning across servers (design §6), which needs no ADR change, and security-key sign-in (design Q6), which would need its own ADR.

How to apply: append the block below to ADR-012 after the phone amendment, as the earlier amendments were added. Accepted text above it is not edited.

---

## Amendment: Step-up on kept sign-ins, and desktop sign-ins that survive a server switch

- **Status:** Proposed. Nick signs off on the PR and accepts the amendment by merging it.
- **Date:** 2026-12-15
- **Decider:** Nick (Tier-H)
- **Proposal:** `docs/design/sign-in-friction.md`, from Nick's report of 2026-12-15 that signing in to his six servers is "too aggravating", and that "certain functions need to be protected" instead.
- **Amends:** the desktop amendment's items 2 and 3 and the phone amendment's item 2 (when a kept sign-in needs a proof, and how long a proof stands), and ADR-009 item 6 ("tab-scoped sessions") for the desktop app only.

### Context

The kept operator sign-in (desktop amendment) already gives "sign in once per trusted device, prove yourself again for sensitive actions". A kept sign-in never holds a recent-auth proof by itself. The routes in `recentAuthRoutes`, and every approval decision made from a kept sign-in (phone amendment, decision B), need a fresh proof of the password and a current code, which stands for 10 minutes on the credential that made it.

Two gaps remain, and one source of friction:

- **Limited member links** (at most 10 uses, at most 30 days, no landing channels) need no proof from an operator (issue #2830). Accounts made through them outlive the revocation of a stolen kept sign-in (phone amendment, residual row 3).
- **An owner's audit export** needs no proof (`reauthNonOwners`). It names every member and private channel.
- **A 10-minute proof that does not slide** asks for a new code in the middle of a burst of administration, or of a queue of approval decisions on a kept sign-in.

Separately, an ordinary (not kept) operator sign-in on desktop lasts only for its window. Switching servers on the rail ends it, and the operator signs in again with a code on return.

### Decision

1. **On a kept sign-in, and on an ordinary operator session made by the desktop or Android app, every operator member link needs a proof.** The exemption of limited links (`reauthOperatorsUnlessLimited`, issue #2830) applies only to ordinary operator sessions made by the browser, which live in one tab and proved both factors within their 12-hour life. The server records the client a session was signed in with (the login request's `client`) on the credential, and the gate reads it from there. A false claim of `desktop` only makes that session stricter. Item 4 is why app sessions are included: a suspended app session resumes without a code, so an unattended unlocked computer could otherwise make limited links with it. A member's own links are unchanged.
2. **On a kept sign-in, an owner's audit export needs a proof.** `GET /v1/audit`'s owner exemption (`reauthNonOwners`) applies to ordinary sessions only.
3. **A proof slides while it is used, up to 30 minutes.** The credential records when its proof was made (`recent_auth_since`) beside when it ends (`recent_auth_until`). The rules:
   - **The slide is one guarded, forward-only update:** `UPDATE credentials SET recent_auth_until = MIN(MAX(recent_auth_until, :now + 10 min), recent_auth_since + 30 min) WHERE id = :credential AND recent_auth_until > :now AND recent_auth_since IS NOT NULL`. It never moves an end earlier, never passes the cap, and never re-creates a proof from NULL: a proof that has run out or been cleared stays gone.
   - **Only a success slides.** A request the gate admits slides the proof only when it answers 2xx; a store check slides it only when its transaction commits. Reads and polling never slide it, including `GET /v1/whoami` and the clients' "unlocked" indicator.
   - **A store check slides in its own transaction.** Approval decisions (`checkDeciderAuthorityTx` and `requireKeptRecentAuthTx`), device links (`CreateDeviceLink`) and notice dismissal read the proof and slide it in the transaction that makes the change, so a decision never counts against a proof that a concurrent clear has ended.
   - **Every clearing path ends both values in one statement:** `SET recent_auth_until = NULL, recent_auth_since = NULL`. That covers the authentication-generation bump (password change, reset, sign out everywhere), the operator-policy switch, a restore and a role or owner-mark change. A clear racing a slide therefore always wins: the slide's guard finds `recent_auth_until` NULL and does nothing.
   - **Audit:** each approval decision made from a kept sign-in records, in its audit detail, the start time of the proof it was decided under.
   - A proof stays bound to the one credential that made it. A kept sign-in still never gets a proof by being minted, restored or renewed.
4. **On desktop, an ordinary operator sign-in lasts the app run, not the window.** When the operator switches to another server, desktop main keeps the sign-in in memory only: never on disk, never sealed, never given to the page. While it is suspended, main makes no request with it except two: the `GET /v1/whoami` that resumes it and the revocation that ends it. On return, main checks `GET /v1/whoami` for the same principal and the same non-kept class, and resumes the window only on a definite yes. Main holds a suspended operator sign-in for at most **one hour** from the switch away (the server's idle limit), then drops it and revokes it. Signing out of that server, removing it, quitting the app and an update restart also revoke it at the server, best effort and bounded. The server's 12-hour hard and 1-hour idle limits are unchanged and keep running while the window is away. The browser keeps tab scope.
5. **The step-up rule, stated once.** A browser or app session needs a recent proof for any route that creates a principal, credential, link, permit or hook; grants a right or access; removes or ends someone else; changes server policy; or decides an approval from a kept sign-in. Brakes and reductions never need one: pausing invites, revoking a hook, closing a link, and ending one's own sign-ins. `recentAuthRoutes` and `TestRecentAuthClass` are the rule's application and are kept in step with it. Script credentials and agents stay outside the class, as today. An agent's equivalent is its manifest and, for administration, the approval gate a human decides, and both are unchanged.

### Alternatives

| Choice | Reason |
| --- | --- |
| A remembered device that skips the code at sign-in | It would be a long-lived secret in browser storage, which has no OS protection. Anyone who copies the browser profile and knows or phishes the password could sign in, and it would weaken ADR-009 item 6 for every operator. |
| Code-only step-up on a kept sign-in | A thief with the unlocked laptop often has the security key with it. The password is the factor least likely to be in the bag. |
| A longer fixed proof (30 minutes from the code) | It is exposed for 30 minutes even when unused. A slide reaches 30 minutes only during active use. |
| A cap of 60 minutes | More exposure if a bearer is stolen mid-session, for little gain over 30. |
| Suspend by sealing the ordinary sign-in in the vault | It would make a non-kept sign-in outlive the app without the opt-in and code at mint that keeping requires. |
| Ask at each switch whether to keep the sign-in | It adds a dialog to the path this amendment exists to shorten. |
| Item 1 for every operator session, the browser's included | Simpler and stricter, but it takes back #2830's proof-free limited links from browser sessions, which neither persist nor resume. Nick's call (design Q6); the text above follows the recommendation to limit it to kept and app sessions. |

### Security considerations

| Risk | Effect of this amendment |
| --- | --- |
| A stolen unlocked laptop with a kept sign-in | Narrower: it can no longer make limited member links or export the audit trail without the password and a code. It can still read, post, moderate channels and sign the operator out elsewhere, until expiry or revocation (desktop amendment item 5, phone amendment item 10). |
| A bearer stolen while a proof stands | Wider: the inherited proof lasts up to 30 minutes of continued use instead of 10. Bounded by the cap, by the binding to one credential, and by every existing clearing path. |
| A suspended ordinary sign-in in desktop memory | Unchanged in kind: the bearer was in main's memory while the window was shown, and now also while another server is shown, for at most one hour, after which main revokes it. It never reaches disk or the page, and main uses it for nothing but resuming or revoking. |
| An unattended, unlocked computer with a suspended ordinary operator sign-in | Someone at the keyboard can switch back and resume it without a code. Without item 1's app clause, they could then make limited member links (up to 10 uses, 30 days) with no proof, and the accounts made would outlive the sign-in. Item 1 closes this by treating desktop and Android operator sessions like kept ones for member links. The alternative, Nick's call, is to require a proof for operator member links on **every** operator session, the browser's included, which revisits #2830. Everything else such a session can do without a proof is as for a kept sign-in (row 1), for at most the session's own 12 and 1 hour limits. |
| The desktop app crashes or is killed with sign-ins suspended | Main cannot revoke them. Each stays valid at the server until its 1-hour idle limit (12-hour hard), and is listed in **Your sign-ins**, where it can be revoked from another session. Nothing was written to disk, so a restart finds nothing to use. |
| Agents | Unchanged. The approval gate and the decider rules hold. Decision B still requires a proof for every decision from a kept sign-in. |

### Consequences

- **Schema and migration:** no wire change; `auth.recent_auth_until` already reaches clients. One store migration adds `recent_auth_since` to `credentials`, and records the declared sign-in client on operator sessions if it is not already stored (item 1). Proofs that exist at the migration have no start time, so by the slide's guard they never slide and end at their original 10 minutes.
- **Approval path:** item 3 changes how long a kept sign-in may decide after one proof. Its implementation is **approval-path**: an end-to-end test of request → notify → resolve → audit across a slide and past the cap, labelled `approval-path`, and Nick merges it.
- **Tests:** `TestRecentAuthClass` rows for limited links and the owner's audit export, for ordinary and kept sign-ins. The slide is table-driven: within 10 minutes, extended, at the cap, a refused (non-2xx) request and a read (`whoami`) that do not slide, a NULL start time that never slides, and cleared by a password change, reset, policy switch, restore and role change. A **clear racing a slide**: run the clear and the slide concurrently (and in both orders in one transaction each), and assert both columns end NULL and no later request is admitted. An approval decided from a kept sign-in records the proof's start time in its audit detail. Desktop item 4: no request other than the resume `whoami` and the revocation carries a suspended bearer, and the bearer is revoked after the one-hour hold. Packaged desktop smoke tests cover suspend and resume, resume after idle expiry (to the sign-in form), revocation at quit, and no operator bearer in the vault or the logs.
- **Security review** for each implementation PR.
- **Docs:** `docs/desktop/` says what a switch now does with an operator sign-in. The re-authentication prompt says how long the unlock lasts.
