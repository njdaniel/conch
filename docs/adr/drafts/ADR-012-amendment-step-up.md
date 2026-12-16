# Draft: ADR-012 amendment: step-up on kept sign-ins, and desktop sign-ins that survive a server switch

- **Status:** Draft for Nick. **Not accepted.** It takes effect only when Nick merges the PR that appends the block below to ADR-012.
- **Goes in its own PR,** separate from the design doc, so Nick reviews the ADR text on its own.
- **Design:** [docs/design/sign-in-friction.md](../../design/sign-in-friction.md) §4 and §5. Its §9 lists the questions. Items 1–5 below assume the recommended answers to Q3, Q4 and Q5; a "no" to any of them removes that item.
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

1. **On a kept sign-in, every operator member link needs a proof.** The exemption of limited links (`reauthOperatorsUnlessLimited`) applies to ordinary operator sessions only, which proved both factors within their 12-hour life. A member's own links are unchanged.
2. **On a kept sign-in, an owner's audit export needs a proof.** `GET /v1/audit`'s owner exemption (`reauthNonOwners`) applies to ordinary sessions only.
3. **A proof slides while it is used, up to 30 minutes.** Each request that a standing proof admits, at the route gate or in a store check, extends the proof to 10 minutes after that request. It never extends past 30 minutes after the proof was made. The credential records when its proof was made. Every path that clears a proof today clears both values. A proof stays bound to the one credential that made it. A kept sign-in still never gets a proof by being minted, restored or renewed.
4. **On desktop, an ordinary operator sign-in lasts the app run, not the window.** When the operator switches to another server, desktop main keeps the sign-in in memory only: never on disk, never sealed, never given to the page. On return, main checks `GET /v1/whoami` for the same principal and the same non-kept class, and resumes the window only on a definite yes. Signing out of that server, removing it, quitting the app and an update restart each revoke it at the server, best effort and bounded. The server's 12-hour hard and 1-hour idle limits are unchanged and keep running while the window is away. The browser keeps tab scope.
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

### Security considerations

| Risk | Effect of this amendment |
| --- | --- |
| A stolen unlocked laptop with a kept sign-in | Narrower: it can no longer make limited member links or export the audit trail without the password and a code. It can still read, post, moderate channels and sign the operator out elsewhere, until expiry or revocation (desktop amendment item 5, phone amendment item 10). |
| A bearer stolen while a proof stands | Wider: the inherited proof lasts up to 30 minutes of continued use instead of 10. Bounded by the cap, by the binding to one credential, and by every existing clearing path. |
| A suspended ordinary sign-in in desktop memory | Unchanged in kind: the bearer was in main's memory while the window was shown, and now also while another server is shown, for at most the server's idle limit. It never reaches disk or the page. |
| Agents | Unchanged. The approval gate and the decider rules hold. Decision B still requires a proof for every decision from a kept sign-in. |

### Consequences

- **Schema and migration:** no wire change; `auth.recent_auth_until` already reaches clients. One store migration adds the proof's start time to `credentials`. Existing proofs are treated as having started 10 minutes before their expiry, so none slides past the cap.
- **Approval path:** item 3 changes how long a kept sign-in may decide after one proof. Its implementation is **approval-path**: an end-to-end test of request → notify → resolve → audit across a slide and past the cap, labelled `approval-path`, and Nick merges it.
- **Tests:** `TestRecentAuthClass` rows for limited links and the owner's audit export, for ordinary and kept sign-ins. The slide is table-driven: within 10 minutes, extended, at the cap, and cleared by a password change, reset, policy switch, restore and role change. Packaged desktop smoke tests cover suspend and resume, resume after idle expiry (to the sign-in form), revocation at quit, and no operator bearer in the vault or the logs.
- **Security review** for each implementation PR.
- **Docs:** `docs/desktop/` says what a switch now does with an operator sign-in. The re-authentication prompt says how long the unlock lasts.
