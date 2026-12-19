# Draft: ADR-012 amendment — a kept operator sign-in in the browser

> **Draft for its own PR.** On acceptance this section is appended to
> [ADR-012](../ADR-012-optional-operator-totp.md) after the phone amendment,
> and this file is deleted. The choices marked **(Q*n*)** follow the
> recommendations in [the design](../../design/browser-kept-sign-in.md) §8 and
> change with Nick's answers.

## Amendment: A kept operator sign-in in the browser (Chrome on Android and the installed web app)

- **Status:** Proposed. Nick signs off on the PR and accepts the amendment by merging it.
- **Date:** 2026-12-14
- **Decider:** Nick (Tier-H)
- **Proposal:** [#2888](https://github.com/njdaniel/conch/issues/2888); Nick's clarification of 2026-12-14 on [#2257](https://github.com/njdaniel/conch/issues/2257#issuecomment-7705070126). Design: [browser-kept-sign-in.md](../../design/browser-kept-sign-in.md).
- **Amends:**
  - **The desktop amendment, item 1 ("Desktop only"):** gains the browser, under the rules below.
  - **The phone amendment:** item 9 ("The phone browser stays excluded") and its Alternatives row "Keep in the phone browser too" are superseded for the cookie-held class below. Their reason, a bearer readable by script, does not apply to it.
  - **[ADR-009](../ADR-009-guests-and-open-joining.md) item 6:** an operator's browser session may outlive the tab when the operator opts in.
  - **Not amended:** the rule that the server reads credentials only from `Authorization` holds for every route except the three named in item 3.

### Context

Nick uses the operator account daily. Its second factor is a YubiKey he does not carry. His everyday device is Chrome on an Android phone, sometimes as the installed web app. Today:

- an operator's browser sign-in is kept in `sessionStorage` for one tab, lasts 12 hours (1 hour idle) and is never renewed;
- kept operator sign-ins exist only in the desktop app (this ADR's first amendment) and the Android app (the second);
- a member's browser sign-in is a 90-day renewable bearer in `localStorage`.

Nick asked for:

- a sign-in that stays, with bounded idle and hard expiry, rotation, server-side revocation and per-instance isolation;
- no persistent bearer in storage that script can read;
- a fresh proof only for sensitive actions;
- operator identity and authority left intact;
- no removal of MFA.

The browser has no OS-protected storage, but it has one place script cannot read: an `HttpOnly` cookie.

### Decision

1. **Opt-in, operators only, both factors at mint.**
   - **The box:** **Keep me signed in on this browser**, unticked by default. It is shown on the operator's code step only, so members never see it, and only where item 8 allows.
   - **How a kept browser sign-in is minted.** Only through one of:
     - **(a)** password and an enrolled TOTP code in that browser: `POST /v1/login`, then `POST /v1/login/totp` with `client: "browser"` and `keep`. **Only the code step mints.** `POST /v1/login` never keeps or sets a cookie.
     - **(b)** a **keep hand-off**:
       - An operator holding a current recent-authentication proof makes a link in another session. It is one use, lasts 5 minutes, is bound to the operator, its purpose, the auth generation and the creating credential, and is hashed at rest. It carries its code in the URL fragment. Each operator has at most one open at a time.
       - The browser redeems it with the operator's password.
       - The creating session then confirms the shown device name **by number matching**: the phone shows a short number, and the operator taps the same one among three on the creating session. A wrong tap spends the link.
   - **The redeem has exactly two outcomes:** a kept browser sign-in with no recent-authentication proof, or a refusal. It never falls back to an ordinary operator session. *(Q9)*
     - **It refuses** when keep or the client is missing, either setting is off, TOTP is not enrolled (re-read in the minting transaction), the generation has moved, the creating credential has ended, or the desktop has not confirmed.
     - **It runs** on a store path of its own. Ordinary sign-in links still cannot target an operator.
   - **TOTP is required.** An operator without TOTP enrolled cannot keep a browser sign-in, even where password-only sign-in is allowed. Such an operator is refused at both ends of the hand-off.
   - **A distinct class** through the same server path as the desktop and phone: `client: "browser"`, recorded on the pending login and on the credential.

2. **Bounds.** **7 days idle, 14 days from minting** *(Q2)*. Use moves the idle deadline within the hard deadline, which is never extended. After 14 days the operator mints again.

3. **The kept secret lives only in a cookie, and is exchanged for short in-memory bearers.**

   - **The cookie:** `__Host-conch-keep-<instance>`, with `Secure; HttpOnly; SameSite=Strict; Path=/` and `Max-Age` running to the hard deadline. `<instance>` is a random per-server id. Its value is a random family handle, fixed for the sign-in's life, and a secret.
   - **Not a bearer:** the kept credential's secret is never accepted as `Authorization: Bearer`.
   - **Where conchd reads or writes the cookie,** and nowhere else:
     - the success branch of `POST /v1/login/totp`, which sets it;
     - the success branch of the keep hand-off redeem, which sets it;
     - `POST /v1/sign-ins/resume`, which reads and rotates it, and is the only route that clears it: a resume for a sign-in that has ended answers 401 and clears the cookie. Sign-out and a password change end the sign-in on the server; the page's next resume clears the cookie.
   - **What resume answers:** an **access bearer valid for one hour**, held in page memory only (never `localStorage`, `sessionStorage`, IndexedDB, a cache or a URL). It resolves to the kept credential and all its checks.
   - **No recent-authentication proof** is granted, carried or extended by minting, resuming, refreshing or redeeming a hand-off.
   - **Every cookie route refuses** unless all of these hold:
     - a POST;
     - `Sec-Fetch-Site: same-origin`;
     - an `Origin` of exactly `https://<Host>` (or `http://<Host>` on loopback), not derived from the transport;
     - the custom header `Conch-Keep: 1`.

     On the code step, a failed check yields the ordinary tab session, not a refusal. A browser that does not send Fetch Metadata cannot keep.
   - **Resume** has its own rate limiter, separate from sign-in's: per address and per family, before any store access.
   - **Tabs share one bearer** over a same-origin `BroadcastChannel` held in memory. A kept sign-in holds at most eight bearers; at the cap, bearers bound to no live connection are revoked first.
   - **The reverse rule:** a desktop or Android keep request that carries Fetch Metadata and conchd's own `Origin` comes from conchd's page. It is not kept.
   - **Long-lived connections:** every socket, voice participation, DM call and long poll opened through an access bearer is checked against that bearer as well as the kept credential, and is closed when the bearer expires. The page re-tickets and rebinds voice and DM calls before then. **Rebind proves possession of the old bearer** (it is sent in the body) and moves only the holder bound to it. A bearer expiring without a rebind removes that one holder; it never renames the room *(Q15)*.
   - **One-hour access bearer** *(Q8)*.

4. **Rotation and replay.** **Every accepted resume issues a new successor secret and sets it in the cookie.**
   - **The current secret** is the last one presented. Up to four issued-but-unpresented successors stay valid; issuing a fifth retires the oldest of them.
   - **Presenting a successor** makes it current and retires the rest. **Presenting the current secret again** is a retry, accepted.
   - **A secret retired within the last 60 seconds** is answered "retry", never revoked, so lost responses, duplicate requests and racing tabs do not sign the operator out. The page retries a "retry" with backoff for up to about 70 seconds and never falls back to the sign-in form on it.
   - **An unknown family** is refused from a plain read, with no write and no cookie change. **A known live family with any other secret** always takes the write, because it is the replay. It ends the kept sign-in and its bearers in the same transaction, is audited without the secret, and the operator gets an in-app notice. Dismissing that notice from a kept sign-in needs a fresh proof.
   - **Two false revocations remain, accepted:** a request delayed in the network past 60 seconds, and a cookie jar restored after the browser was killed. Each ends the sign-in with the notice; nothing leaks.
   - **Minting replaces the browser's own sign-in:** a mint whose request carries a cookie for a live family of the same operator revokes that family in the same transaction.

5. **Sensitive actions still need fresh proof, and a kept sign-in needs it more often.** The re-authentication class is unchanged. A new rule adds a proof requirement for **kept** credentials (desktop, Android app and browser) *(Q5)* on:
   - an owner's audit export *(Q6)*;
   - archiving or restoring a channel or net, or changing a channel's visibility *(Q7)*;
   - renaming another person or setting their avatar *(Q12)*;
   - reads made as another member (permission preview);
   - revoking a hook.

   Where the route's body decides, the handler applies an allowlist and fails closed, as for #2830's limited links. Every approval decision on a kept sign-in already needs a proof (the phone amendment's decision B). Enforcement is the server's alone: the recent-authentication gate in front of the routes, and the store's checks inside the write transactions. The proof is the existing 10-minute `POST /v1/reauth` with password and TOTP. Possessing the cookie or a bearer never satisfies it. Whether the proof binds to the access bearer or to the kept sign-in is *(Q14)*.

6. **A host-controlled setting.**
   - **The setting:** `CONCHD_BROWSER_KEEP_SIGNIN=off|on`, default **`off`** *(Q3)*, read at start like `CONCHD_OPERATOR_KEEP_SIGNIN`.
   - **When it is off:** the browser class is not offered.
   - **Switching it off** revokes every kept browser sign-in.
   - **The existing triggers still apply:** `CONCHD_OPERATOR_KEEP_SIGNIN=off`, or a change to the operator TOTP policy, revokes every kept class, the browser's included.

7. **Visible and revocable,** as the desktop's are:
   - listed in **Your sign-ins** as "Kept in browser on \<device name\>" (default "Browser") *(Q11)*;
   - revocable on its own, and ended by **Sign out everywhere**, revoke-all, disable, a password change or reset, and host recovery;
   - a new one sends the in-app notice.

   Mint, the daily renewal, replay and revocation are audited without secrets; the mint row names the client and the device. Signing out in the browser revokes the kept sign-in, not only the page's bearer; the page's follow-up resume clears the cookie.

8. **The host name serves nothing but this conchd.**
   - **Why:** cookies are scoped by host name, not by port or path, so a kept browser sign-in is supported only on a host name that serves this conchd and nothing else. The project's deploy tooling ensures that.
   - **The check:** at mint, at hand-off redeem and at every resume, conchd refuses to keep when the request's `Host` carries an explicit port other than 443 (loopback excepted), or when the configured LiveKit host name equals the request's *(Q10)*.
   - **Two servers on one origin under different paths** share everything a browser can share, and are unsupported.

9. **Unchanged:**
   - members' sign-ins (a follow-up may move them to the same mechanism) *(Q4)*;
   - the desktop app, the Android app, the CLI, agents and MCP (which reads no cookie);
   - WebSocket authentication (tickets from the bearer);
   - TOTP enrolment (setup tokens only);
   - operator identity and authority.

10. **Passkeys are not part of this amendment.** Using a phone passkey as the step-up (and later as a minting factor) is a separately reviewed follow-up with its own ADR. It amends ADR-009 item 5 and needs a decision on a WebAuthn dependency.

### Alternatives

| Choice | Reason |
| --- | --- |
| A persistent bearer in `localStorage` or IndexedDB | Script and extensions on the origin can read it and replay it for days. Forbidden by the request. |
| A session cookie on every request | Every state-changing route would need CSRF defence, and WebSocket upgrades would carry ambient authority. One missed check fails open. The exchange keeps the cookie on three routes. |
| A password-only "member-strength" session for the operator account, with step-up to restore operator capabilities | It removes the second factor from everyday access to the operator's identity, direct messages and private channels, and lets a password alone post as the server's administrator. It needs a per-credential capability ceiling in every role check and visibility predicate, where one miss leaks authority. Step-up would still need TOTP, so on the phone it gives nothing the hand-off does not. |
| Bind the cookie to a non-extractable WebCrypto key | It would make a copied profile's cookie useless elsewhere. **A possible follow-up;** it does not change the XSS position and is not needed for v1. |
| Desktop's 14 / 30 days | A browser has no biometric gate. It takes the phone's bounds. |
| Chrome's device-bound session credentials | Not available on Android Chrome, as far as we know. Watch. |

### Security considerations

The desktop and phone amendments' threat tables apply. The browser-specific rows:

| Risk | Mitigation |
| --- | --- |
| Script injected into the page (XSS) | **This widens today's exposure.** An operator's token today belongs to one tab. With a kept sign-in, any same-origin script in any tab, at any time in the 14 days, can resume and mint bearers while it runs. A proof made in one tab is shared by every live bearer of the sign-in, unless *(Q14)* binds it to the bearer. **Mitigations:** the CSP allows only same-origin script, with no inline script, no `<base>` and no framing. The cookie is `HttpOnly`, so script cannot take the kept secret away. A taken bearer, and anything opened with it, ends within an hour. Recent-auth actions and approval decisions still need the password and code. |
| Cross-site request forgery, including login CSRF | The cookie is read by one route and set by two success branches (the code step and the hand-off redeem). Each requires `Sec-Fetch-Site: same-origin`, an exact `Origin` and a custom header. The cookie is `SameSite=Strict`. Every other route reads only `Authorization`, and a test proves a cookie alone is refused everywhere. A sibling host name can evict the cookie, which is denial of service only. |
| A secret copied and used beside the owner's | Both copies carry on until either side presents a successor the other did not hold; the other side's next resume is then a retry for 60 seconds and a replay after that, which ends the sign-in. While the owner is active that is at most about an hour. If the owner never returns, the thief holds the sign-in to its 7 / 14-day bounds, as with any stolen cookie. Duplicates and lost responses are retries, never revocations. |
| A browser extension on a desktop browser reads the cookie | **Residual, accepted.** Use the desktop app on a computer. Chrome on Android has no extensions. |
| A copied browser profile, or root on the phone | **Residual, accepted for v1.** The bounds are 7 / 14 days. Replay detection ends the sign-in once both copies are used. Revocation from any other session, by another owner, or on the host. Key binding is the follow-up. |
| A shared or borrowed device | Opt-in, unticked, with text that says who can use it and for how long. An indicator and a one-tap sign-out in the account menu. Listed in **Your sign-ins**. |
| A stolen, unlocked phone | Everyday access until revocation or expiry. Nothing in the re-authentication class or the kept step-up rule, and no approval decision, without the password and code. Revoke as in the phone amendment's item 10. |
| Another service on the same host name (another port, or LiveKit) | Cookies ignore ports. conchd refuses to keep on an explicit non-default port (loopback excepted) and when LiveKit shares the host name (item 8). The per-instance cookie name stops honest overwrites. |
| A hand-off link seen or intercepted | 5 minutes, one use, one open per operator, code in the URL fragment only. Made only behind a fresh password and TOTP proof. Redeemed only with the operator's password, the code checked before any password hashing, and the creating session must still be live and must confirm the device name. Two outcomes only: a kept sign-in with no proof, or a refusal. |

### Consequences

- **Order:** #2879 (the server's kept-client path) merges first. Then the server work (credential class, access bearers, resume, CSRF checks, the setting), the kept step-up rule, the web client, the hand-off, and docs.
- **Schema:** each wire change goes through `schema-change`, with Nick's sign-off on any version bump. The changes are:
  - the `browser` client value;
  - the resume response;
  - the `resume_refused` and `resume_retry` errors;
  - the hand-off purpose, and its redeem and confirm shapes;
  - the voice rebind request;
  - the client on the sign-ins list.
- **Dependencies:** drawing the hand-off's QR code needs either a new web dependency (Nick's sign-off and an allowlist line) or an in-repo encoder. Either way it is rendered locally in the page, never by a remote service *(Q16)*.
- **Connections:** every long-lived connection's liveness check moves to one function that takes the credential and the access bearer.
- **Security review:** every implementation PR gets a `security-reviewer` pass.
- **Approval path:** the PR that adds the end-to-end test of a kept browser bearer deciding an approval (refused without a proof, accepted with one) is labelled `approval-path`, and Nick merges it.
- **Tests:** server tests cover mint, each CSRF check, bearer refusal of the kept secret, resume, rotation and replay, bounds, every revocation path, cross-instance isolation and the full action matrix for every credential class with and without a proof. Playwright adds an Android Chrome (Pixel) project: keep across a browser restart, arrival from another site, two tabs, a step-up prompt, sign-out, revocation from elsewhere, expiry, voice across a token refresh, and the hand-off. Nick checks it by hand on his phone and records the result on #2888.
- **Docs:** `docs/manual.md` (keeping in the browser, the hand-off, a lost phone) and `docs/deploy.md` (the setting; the host name serves nothing but this conchd).
