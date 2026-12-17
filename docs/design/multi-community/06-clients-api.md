# 6. Clients, API and compatibility

Part of [multi-community-instances.md](../multi-community-instances.md). The client baseline
is §1.12. The UI lives in the shared frontend (#3003).

## 6.1 API shape

| Choice | For | Against | Verdict |
| --- | --- | --- | --- |
| **Path prefix `/c/<slug>/v1/…`** | Visible in links and logs. Works with same-origin CSP. The CLI already keys credentials by path (`internal/cli/credentials.go:47-50`). The Rust client handles base paths. Old clients cannot reach a non-default community by accident | Desktop refuses paths (`desktop/main/api/origin.ts:43`). Needs a router | **Recommended** |
| Header `Conch-Community` | No URL change | Invisible in links. Easy to omit, which leaves the default ambiguous. Proxies and caches ignore it | Rejected |
| Subdomain per community | Browser storage separated per origin | Wildcard DNS and TLS. Breaks the "one session per instance" goal, since each origin needs its own sign-in | Optional later mode (D12) |

Rules:
- **Root paths serve the default community only** (§6.4). An instance with no default
  answers `409 community_required` on community routes at the root.
- **Instance routes** live at the root and never take a community:
  - `/v1/login`, `/v1/logout`, `/v1/reauth`, recovery;
  - `/v1/me/communities`;
  - `/v1/instance` (capabilities);
  - `/v1/instance/admin/*`;
  - `/v1/push/*`;
  - an aggregated `/v1/notifications/pending`, which returns items tagged with the
    community id, for the account's own communities only.
- **Schema.** Additive fields:
  - `community` (id, slug, name) in `whoami` and in the instance document;
  - new `Community*` shapes.

  Per CLAUDE.md rule 2 this goes through the `schema-change` skill. A version bump is needed
  only where a v1 shape cannot express the change (for example `JoinInfoV1.server_name`
  doubling as a community name is acceptable as-is). Nick signs off any bump.
- **Capability discovery:**
  - `GET /v1/instance` (public, minimal): `multi_community: bool`, `version`, `default_slug`
    only if the host chooses to publish it.
  - `whoami.capabilities.communities` (authenticated).

  Clients use these, never server version strings (consistent with #2147).
- **MCP:** `/c/<slug>/mcp`. Root `/mcp` serves the default community. Agent credentials are
  community-bound (§3.5), so an MCP client cannot name the wrong community.

## 6.2 Client UX

**Concepts:** a *server* is a place you sign in (one session per instance). A *community*
is a place you belong. The desktop's server rail exists (`ServerRail.tsx`) and stays the
server concept.

- **The switcher.** The rail lists **communities**, grouped under their server:
  - A server with one community shows one entry, exactly as today. Single-community installs
    look unchanged.
  - A server with several shows a group header (server name and account; sign-out and
    sessions live there) and one entry per community.
  - Switching between communities of the same server is instant and keeps the session,
    sockets to the instance and voice.
  - Switching servers keeps today's teardown.
- **Unread and notifications:**
  - Per-community badges (the slot already reserved at `ServerRail.tsx:281`) and a server
    roll-up.
  - Notification preferences gain a community dimension (`conch.web.notifications.v2.<origin>.<account>.<community>`).
  - Push: one registration per device per instance. The wake is content-free. The client
    fetches the aggregated pending feed and routes each item to its community.
  - A notification click opens `/app/#/k/<slug>/c/<channel>`. The old `#/c/<channel>`
    route means the default community.
- **Stale UI on switch** (§1.12 lists the module-level caches):
  - Every cache key, store and draft key gains the community id.
  - A switch inside one server remounts the community scope (a React key on the community
    id), so no module singleton survives.
  - A lint or unit test fails if a module-level `Map` in `web/src` is not keyed through the
    scope helper.
  - I-22 tests the behaviour end to end.
- **Administration:**
  - Community settings sit where server settings are today, retitled "Community settings".
  - Instance administration is a separate page, visible only to instance admins:
    communities, quotas, accounts, break-glass and instance audit.
  - The page never shows community content.
- **Invites and onboarding:**
  - A link opens the invite preview: community name, server name and inviter.
  - A signed-in user joins with one tap. Nothing re-signs in, and they get a new community
    principal with the default name.
  - A new user signs up at the instance and joins in one flow.
  - The desktop must not offer "Add a server" for an invite to a server it already holds a
    profile for. It offers "Join community" instead.
- **Platforms:**
  - Web/PWA: one origin, one service worker and one manifest, all unchanged (scope and
    `start_url` stay `/app/`). The community is chosen inside the app and appears in the
    hash route (`#/k/<slug>/c/<channel>`). API calls go to `/c/<slug>/v1/…` on the same
    origin.
  - Desktop: `parseServerAddress` accepts a `/c/<slug>` suffix by turning it into
    (origin, community), so profiles stay keyed by origin.
  - Android/iOS: the same shared UI (#3003). Push wake per instance. There is no production
    app yet, so nothing needs migrating.
- **CLI and TUI:**
  - New `--community` flag, plus `CONCH_COMMUNITY` and a `community` key per stored server.
  - With several communities and none given, a command **fails** and lists them (no
    ambiguous default). The default community is used only when the instance is in single
    mode or the user set it.
  - The TUI gains a community picker.
  - Credentials are stored per origin. A legacy `/c/<slug>` server URL entry still works.
- **Explicit scope in MCP:** each MCP config entry names one community (`conch-<server>-<slug>`).

## 6.3 Client-side identity rules

- Every object reference a client holds is (instance, community, id). Generated TypeScript
  gets a branded `CommunityId`, and a `Scoped<T>` wrapper for ids.
- A response whose echoed `community` differs from the request's is discarded and logged.
- Drafts, the last channel, voice preferences and the avatar cache are keyed by community.

## 6.4 Compatibility

| Client | Against a single-mode server | Against a multi-mode server |
| --- | --- | --- |
| Old (pre-multi) | unchanged | sees only the default community via root paths. Its existing credentials keep working (§7.1). It cannot name another community. If the instance has no default, a clear `409 community_required` message ("update your client") |
| New | identical to old. No community UI when `multi_community` is false | full |
| Old CLI with a `/c/<slug>` URL as its server | — | works as a server-per-community: separate sign-in per URL (its key includes the path). Acceptable fallback |
| Desktop exact-version compat list (`desktop/main/compat.ts`) | unchanged | multi needs a desktop that knows `multi_community`. Older desktops see only the default community |

There is no version header today (§1.12). The capability fields are additive. Whether every
existing client and SDK ignores unknown response fields, rather than decoding strictly, is
**not verified here**. The compatibility issue checks it for each client before any field
ships (with #2147).

## 6.5 Invite and deep links

- **Formats are unchanged:** `<origin>/app/#/invite/<code>` and
  `conch://invite?server=<origin>&code=<code>`. The scheme link is a public contract that is
  Nick's to change (`docs/design/linux-desktop.md:326`), so the community is **not** added
  to it.
- **The code alone picks the community.**
  - Codes are `conch_inv_` plus 32 random bytes, stored hashed (`store/invites.go:166-178`).
  - The instance keeps `INVITE_INDEX(code_hash → community)` (§4.1), written in the same
    request as the invite row: index first, invite second. A dangling index row is harmless
    and is repaired at startup.
  - Redemption resolves the community from the index, then runs the cell's existing
    redemption.
- **Old clients:**
  - An old client redeeming a code for a non-default community gets an "update your client"
    answer.
  - The old client cannot represent the community, so it is never silently joined to one it
    cannot show.
- **Preview** (`InvitePreviewV2.server_name`, `pkg/schema/invite_v2.go:254`) shows the
  community name. Whether that needs an additive `community_name` field or reuses
  `server_name` is a schema-change question for the issue.
