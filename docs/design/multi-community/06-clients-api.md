# 6. Clients, API and compatibility

Part of [multi-community-instances.md](../multi-community-instances.md). The client baseline
is §1.12. The UI lives in the shared frontend (#3003).

Revision 2 changes:
- instance routes move under `/v1/instance/` (T-M5, S-M8);
- the auth wire family is listed for decision D12 (T-M4);
- community-qualified approvals (S-M1);
- the live-update design for background communities (T-S2);
- the echo header (T-F3);
- the desktop compat correction (T-S5);
- invites and exempt routes (S-M7).

## 6.1 API shape

| Choice | Verdict |
| --- | --- |
| **Path prefix `/c/<slug>/v1/…`** for community routes | **Recommended.** Visible in links and logs; same-origin CSP; the CLI already keys credentials by path; the Rust client handles base paths. Desktop must accept the suffix (§6.2). |
| Header `Conch-Community` as the *request* scope | Rejected: invisible and easy to omit. It is used as a **response** echo (below). |
| Subdomain per community | Deferred (D3): needs wildcard DNS and TLS, and a sign-in per origin. |

**Route families:**

| Family | Paths | Scope |
| --- | --- | --- |
| Root (existing) | every route in today's table, unchanged | **default community only.** Every existing route, `/v1/notifications/pending`, `/v1/push/*`, `/v1/login*` and `/v1/reauth` included, keeps its meaning (T-M5, S-M8) |
| Community | `/c/<slug>/v1/…`, `/c/<slug>/v2/…`, `/c/<slug>/mcp` | that community. Exempt routes off unless opted in (§3.4) |
| Instance (new) | `/v1/instance/login`, `/login/totp`, `/reauth`, `/logout`, `/me`, `/me/communities`, `/me/sessions`, `/me/password`, `/me/recovery-codes`, `/push/*`, `/notifications/pending`, `/ws` (summary stream), `/codes/{code}` (preview and redeem for invites, sign-in links and setup through `CODE_INDEX`), `POST /hooks/{token}` (webhook ingest for non-default communities through `CODE_INDEX`; root `/v1/hooks/{token}` stays default-only, revision 3), `/admin/*`, and `GET /v1/instance` (capabilities) | instance. Refuses every community-audience credential (§3.5), except on the two token-routed exceptions below |

- **Bearer-less exceptions in the instance family** (revision 4). `/v1/instance/codes/{code}`
  and `POST /v1/instance/hooks/{token}` are routed by the code or token through
  `CODE_INDEX` and take no bearer, like their root counterparts (`routes.go:479` is
  `accessExempt`). Every other instance route needs an instance-audience credential.
  - They carry the same rate limits as the root routes. For hooks that is today the bound
    agent's #80 budget, spent in the target cell (`internal/server/ratelimit.go:28`), so a
    hook cannot get round the limit by using the instance path. A limit added to the root
    routes later applies to both.
  - `POST /v1/instance/hooks/{token}` gives **one identical answer** (status, body and
    timing class) for an unknown token, a revoked hook and a suspended or deleting
    community, as T10 requires. The cell's own hook row stays authoritative. An imported
    hook is revoked and never indexed. The code route keeps the root code
    answers, and it answers a code of a suspended or deleting community exactly as it answers
    an unknown code.

- **Aggregated pending feed:** `/v1/instance/notifications/pending`. Items are tagged with
  the community. A wake read does not renew the credential, like
  `ResolveRequestCredentialWithoutRenewal` (S-M8).
- **Echo header (T-F3):** every response under `/c/` and the root that reached a community
  (revision 5; it said "every response") carries `Conch-Community: <id>`, files and avatars included. JSON community
  documents also carry the id.
  - **Revision 5 (P1 spike, report §3).** A refusal given before a community was reached
    carries no header: the uniform 401 without a credential, and the uniform 404 for an
    unknown, suspended or non-member community (§3.4 of part 3, T10). A refusal that names
    a community is an existence oracle. The spike puts the header only on answers the
    router forwarded to a cell, and that is the rule.
  - A client that gets no header treats the answer as not from the community it asked, as
    it does for a mismatch.

### 6.1.1 Wire shapes that embed a principal at instance level (T-M4, decision D12)

The v1 auth family cannot describe an account without exposing an id or inventing a
principal. Revision 1's "additive" claim was wrong for this family.

| Shape today | Problem | Proposal |
| --- | --- | --- |
| `LoginResponseV1.principal` required for `signed_in` (`pkg/schema/auth.go:371-384`) | an account has no single principal | root `/v1/login` answers v1 only for accounts linked to the default community, as that principal; others get `409 community_required`. New `InstanceLoginResponseV1` with an `AccountV1` (no numeric account id; an opaque handle) under `/v1/instance/login` |
| `CredentialV1.principal_id` required (`credential.go:69`) | instance credentials belong to an account | new `InstanceCredentialV1` (account handle, audience, session class). Community credential lists keep `CredentialV1` (with shadow and community-bound ids) |
| Session lists (`/v1/sessions` family) | the same | `InstanceSessionV1` under `/v1/instance/me/sessions` |
| Recovery responses (ADR-018) | name a principal | the instance family returns `AccountV1` |
| Push registration responses | carry the credential | the instance family returns `InstanceCredentialV1` refs |
| `WhoAmIV1` at root | one role, one owner mark | unchanged at root (default-community principal). New `InstanceMeV1` lists communities and roles for the account only |

These are **new shapes in a new route family**, not mutations of v1 shapes. Under rule 2
they still go through the `schema-change` skill, and Nick signs off the family as a whole
**before acceptance** (D12), not afterwards. The decision-request and door-run `community`
fields (S-M1) are additive optional fields on existing requests. The server requires them
under `/c/` and for any client that advertises multi support. **Once a second community
exists, a root decision or door run without `community` gets `409 community_required`**,
the same answer root login gives. An old client therefore never falls through to the
default community's colliding id (revision 3, sec R1; I-26).

- **Capabilities:**
  - `GET /v1/instance` is public and minimal: `multi_community`, `version`.
  - Authenticated: `InstanceMeV1.capabilities`.
- **MCP:** `/c/<slug>/mcp`, plus root `/mcp` for the default community. Static
  `--mcp-token` maps are honoured only in the default community (S-F3).

## 6.2 Client UX

**Concepts:** a *server* is where you sign in (one session per instance per device). A
*community* is where you belong.

- **The switcher.** The rail lists communities grouped under their server. A one-community
  server looks exactly as today. A community switch within a server keeps the session, the
  instance stream and voice. A server switch keeps today's teardown.
- **Live updates for background communities (T-S2).** One **instance summary stream**,
  `/v1/instance/ws`, carries for the account's own communities only:
  - unread and mention counters per community;
  - community-list changes;
  - session events;
  - content-free wake hints.

  Full message, events and person sockets are opened **only for the active community**,
  plus the voice community if different. Connection count per device: about 1 + 3 (+3 for
  voice). It is not 3 × N. The benchmark measures it (B-7).
- **Unread and notifications:**
  - per-community badges and a server roll-up;
  - preferences keyed by (origin, account, community);
  - push: one registration per device per instance, a content-free wake, then a fetch of the
    aggregated feed;
  - wake budget per (registration, community) (S-F5);
  - a click opens `/app/#/k/<slug>/c/<channel>`. The old `#/c/<channel>` route means the
    default community.
- **Approvals (S-M1):**
  - Approval UIs, ntfy bodies and pending items show the community name and slug.
  - Decide buttons send the community in the request.
  - The CLI and TUI `approve`, `reject` and `admin run` **require** `--community` (or a
    community-qualified id `<slug>:<id>`). They never use an environment or configured
    default, even in single mode once a second community exists.
- **Stale UI on switch:**
  - Every cache, store and draft key gains the community id.
  - A switch remounts the community scope.
  - A lint fails on unkeyed module-level maps in `web/src`.
  - Responses whose `Conch-Community` differs from the request are discarded and logged.
    This is defence in depth; writes are refused server-side.
- **Administration:**
  - Community settings stay where server settings are.
  - A separate instance-admin page, step-up for every action, never shows community content.
- **Invites and onboarding:**
  - A link opens the preview: community name, **slug**, server and inviter. Confusable
    community names are refused at creation (S-F8).
  - Signed-in users join with one tap and are **asked for a member name** (F6).
  - New users sign up at the instance (under `account_creation`, D18) and join in one flow.
- **Platforms:**
  - Web/PWA: service worker, scope and manifest unchanged; the community lives in the hash
    route.
  - Desktop: `parseServerAddress` turns `/c/<slug>` into (origin, community).
  - Android/iOS: the shared UI (#3003); no production app yet.
- **CLI and TUI:**
  - `--community`, `CONCH_COMMUNITY`, and a `community` per stored server for read and post
    commands.
  - Ambiguous scope is refused.
  - Decisions always need an explicit community (above).
  - The TUI gets a picker.
  - Credentials are stored per origin.
- **MCP:** each MCP config entry names one community (`conch-<server>-<slug>`).

## 6.3 Client-side identity rules

- Every object reference a client holds is (instance, community, id). TypeScript gets a
  branded `CommunityId` and a `Scoped<T>`.
- A mismatched `Conch-Community` echo means the response is discarded.

## 6.4 Compatibility (revision 2)

| Client | Single-mode server | Multi-mode server |
| --- | --- | --- |
| Clients on the current compatibility list | unchanged | default community only, through root routes. Existing credentials keep working (moved to the single resolver as shadows, §3.5). Root `/v1/login` works for default-linked accounts. Others get `409 community_required` with "update your client" |
| **Desktop** | as today | `desktop/main/compat.ts` is an **exact allowlist of server releases**. A desktop refuses any server release not on its list, whatever the mode (T-S5). "Old desktop sees the default community" holds only for desktops whose list includes the multi-capable release. Others refuse the server outright, which is the existing, safe behaviour |
| New clients | identical; no community UI when `multi_community` is false | full |
| Old CLI with a `/c/<slug>` URL as its server | — | a server per community: a separate sign-in per URL. Acceptable fallback |

Not verified here: whether every client and SDK ignores unknown response fields. The
compatibility issue checks each client with #2147 before any field ships.

## 6.5 Invite and deep links

- **Formats unchanged:** `<origin>/app/#/invite/<code>` and
  `conch://invite?server=<origin>&code=<code>`. The scheme link is Nick's public contract
  (`docs/design/linux-desktop.md:326`).
- **The code alone picks the community** through `CODE_INDEX` (§4.1), at
  `/v1/instance/codes/{code}`. Root `/v1/invites/…` routes keep serving default-community
  codes only.
- **Index first, then the code row.** The index is rebuilt from the cells at start (§4.5).
- **Old clients redeeming a non-default code** get "update your client". That reveals the
  code's validity only to its holder, which is accepted.
- **Preview:** the community name and slug. Field shape as decided under D12.
