# ADR-020: A person's own assistant: a scoped assistant credential and a desktop-local MCP endpoint

> **DRAFT. Not accepted.** This ADR is a proposal for Nick's sign-off. Nothing in it is decided until Nick accepts it by merging the PR that adds it. It should be reviewed in its own PR, separate from the design note.

- **Status:** Proposed (draft, revision 4; the third security review passed)
- **Date:** 2026-12-06
- **Decider:** Nick (Tier-H)
- **Proposal:** [#2578](https://github.com/njdaniel/conch/issues/2578)
- **Design:** [docs/design/desktop-local-mcp.md](../design/desktop-local-mcp.md); section numbers below are that note's.
- **Amends, if accepted:** [ADR-000](ADR-000-charter.md) D10 (clarified, not reversed) and [ADR-001](ADR-001-mcp-native-architecture.md) (a client may serve MCP for its own device's acts). It leaves unchanged ADR-000 D1 (the bridge is a subcommand of `conch`, not a third Go binary), [ADR-012](ADR-012-optional-operator-totp.md), [ADR-017](ADR-017-local-direct-messages-and-calls.md) decisions 2 and 14, and the desktop's refusal of remote debugging (`desktop/main/debugging.ts`).

## Context

Nick asked on 2026-12-06 for an agent on the same machine, such as Claude Code, to act in the Conch desktop app as the signed-in person: read and send messages, and run voice and share actions (the "everyday assistant" scope; test-driver-only and settings-only were declined).

Today nothing allows this safely:

- conchd's `/mcp` accepts only an agent principal's full-scope credential (`internal/server/mcp_auth.go:601-607`), and an agent principal acts as itself, through a manifest (ADR-000 D10), never as a person.
- Handing the agent the person's own bearer would give it everything the person holds:
  - the approval decision route admits any human credential (`internal/server/routes.go:442-445`, `approvals_handlers.go:275-276`);
  - a human holds their permissions whatever the credential (`store/permissions.go:227-240`);
  - announcement-channel posting reads the role and the manager mark directly (`store/channel_posting.go:78-81`);
  - the re-authentication gate lets every non-session credential through (`operator_auth.go:518`);
  - a WebSocket ticket sets the caller without passing the scope gate (`auth.go:318-331`).
- The desktop refuses remote control (CDP) at launch (`debugging.ts:1-29`) and keeps the bearer in main's memory, never in the page (`desktop/main/api/session.ts:13-15`). A local control surface is new.

## Decision

1. **An assistant credential.** A person may make an *assistant grant* per device, with a recent-authentication proof. It is a server record holding:
   - a label and the device;
   - server scopes (`messages.read`, `messages.send`);
   - an optional channel list;
   - an expiry;
   - the credential that made it (the parent).

   Under the grant, the server issues a credential of the person's with the new closed scope `assistant`.
   - **Only the parent may mint.** A credential under a grant is minted only on a request made with the grant's parent credential; any other credential of the person's is refused, so a stolen session cannot mint an assistant token that outlives it.
   - **Renewal** is the person's act, never automatic, and is accepted only from the parent, or from another credential of the class creation needs (self-made, not act-as) carrying a recent-authentication proof. Renewal extends the grant and never changes its parent.
   - **Lifetime.** The grant and its credentials end when the parent ends. Requests made with an assistant credential never extend the parent; a mint, being a request on the parent, moves the parent's idle clock like any other request.
   - **Revocation** of the grant, or of its live credential alone, is open to the person from any client.
2. **What an assistant holds and reaches.**
   - **Only an allowlist** of everyday channel-message routes. The middleware's single scope gate enforces it (`internal/server/auth.go:350-357`), before any route's access class, provenance guard, preview or recent-auth gate runs.
   - **No permission and no role standing.** Every permission check of the caller in an assistant-scoped request answers false. The check is keyed on the request's scope and the caller's id, so checks about other principals are unaffected. Its posting origin is not the person's, on every posting path, thread replies included, so the assistant of an operator or a channel manager cannot post or reply in an announcement channel. It is told of no permission (`whoami` lists none). There is no exception list of permissions; adding one needs an amendment.
   - **Channel-wide plain text only.** It cannot post to an audience or with a payload or attachment (the server refuses both), and it sees no whisper or net message.
   - **Never**, whatever later versions add:
     - administration: every permission, operator, owner, channel-manager and operator-or-self route;
     - approvals, deciding or requesting;
     - credentials, sign-in links, passwords, TOTP, recovery and re-authentication;
     - WebSocket tickets and every socket;
     - preview-as;
     - direct messages, private calls and the person stream;
     - invites, channel creation and joining;
     - moving the person's read marks;
     - editing or removing messages, moderation, files and voice routes;
     - the grant routes themselves.
   - **Deciding is refused in three places:** the allowlist, the decision handler, and the deciding transaction of every approval. That transaction fails closed when no credential is named.
3. **Marked, limited, visible and revocable.**
   - **Marked.** Every message an assistant credential posts carries `via: {kind: "assistant"}` in every message shape that can carry it. Readers see a fixed "via assistant", not the person's label.
   - **Audited.** Every audit row it causes keeps the person as actor and records the grant, without the label. Reads are counted.
   - **Limited.** Assistant credentials are rate limited; humans otherwise are not.
   - **Visible and revocable.** Grants are listed with the person's sign-ins on every client, and any client can revoke them. Revoke-all, sign-out-everywhere, a password change and a disable end them.
4. **D10, clarified.** D10 governs agent principals: an AI that acts as itself does so as an agent with a manifest. An AI may also act *for a person, as that person*, but only through an assistant credential under decisions 1 to 3. No Conch client may give an AI any other credential of a person's.
5. **A client may serve MCP for its own device's acts (ADR-001).** conchd remains the only server MCP, with no sidecar. A Conch client may serve a local MCP endpoint on two conditions:
   - every server act behind it is an existing REST/WS route, reached with an assistant credential through a fixed route template; the agent names no URL, header or query;
   - its other tools only press the person's own controls on that device.

   No capability may exist only in such an endpoint.
6. **The desktop endpoint and its hardening.** The desktop app may serve that endpoint under these rules:
   - **Off by default.** The person turns it on per profile, by their own act.
   - **No TCP listener.** On Linux and macOS the endpoint is a Unix socket in a verified 0700 directory owned by the user.
   - **Not on Windows yet.** Another account can plant a named pipe's name, and libuv's pipes accept remote clients. Windows waits until the bridge can verify that the pipe server's owner is the bridge's own user and connect with anonymous impersonation level.
   - **A credential-free bridge.** Agents connect through a stdio bridge, `conch desktop-mcp`, that holds no credential.
   - **Each connection is approved.** A native dialog asks for each connection, defaults to Deny, shows one ask at a time, and covers that connection only. Repeated denials turn the switch off.
   - **An indicator.** It shows for as long as any connection is live. With no way to show it, no connection is allowed.
   - **The credential stays in main.** Main holds the assistant credential in memory only: never in the page, the bridge, a file, a log or a tool result. Conch-shaped secrets are redacted from any text passed to the agent.
   - **The person starts transmissions.** Any act that starts or redirects a transmission waits for the person's click in the app, or is not offered: joining voice, unmuting, open mic, changing devices, sharing a screen. A share still ends in the OS picker. Acts that only take away run at once. There is no push-to-talk tool.
   - **Everything ends together.** Switching profile, signing out, turning the endpoint off or quitting closes every connection and revokes the credential.

   Remote debugging stays refused. This endpoint gives no access to pages, scripts or the DOM.

## Alternatives

| Choice | Reason not chosen |
| --- | --- |
| Proxy the person's own session from the desktop | All enforcement is client-side. It can decide approvals, carries operator standing and reads DMs. The server cannot mark, limit or revoke it (design §2, A). |
| A person-owned agent principal | It would not act as the person. Creating one needs `manage_members`, it must be added to each channel, and agents have no voice (design §2, B1). Left to #2265. |
| An assistant credential pasted into the agent's MCP configuration, used against conchd's `/mcp` | The bearer sits where a prompt-injected agent can read and exfiltrate it, and `/mcp` would have to accept a human principal (design §2, B2). |
| A loopback HTTP endpoint | Every local user and every browser page can reach a TCP port. #775 rejected one for the voice helper on the same grounds (design §3.4). |
| A named pipe at a fixed name on Windows in v1 | Another account can plant the name and answer the agent, and the pipe is reachable over SMB (design §3.4). |

## Consequences

- `pkg/schema` gains:
  - the `assistant` credential scope;
  - `conch.assistant_grant.v1` and its requests;
  - an optional `via` on `conch.message.v2`, and on v1 where the compatibility check allows;
  - four error codes;
  - three local shapes for the desktop endpoint.

  Each goes through the schema-change process, with Nick's sign-off where a version bumps.
- The decision refusals (in the handler and in the deciding transaction) and the recent-auth gate change are approval-path work. Their PR is labelled `approval-path`, carries the end-to-end approval test, and Nick merges it.
- The server, desktop-endpoint, bridge and media slices get a security-reviewer pass before merge.
- The desktop package ships the `conch` CLI for the bridge subcommand. Windows support later needs `golang.org/x/sys/windows` as a direct dependency, which needs Nick's sign-off and a depgate entry.
- Permissions V2 (#2265) treats "a person's assistant" as an actor with no permission and no standing, reaching the allowlist and channel-wide messages only, within its grant's channels. V2 may widen the allowlist route by route, but never past decision 2 without a new ADR.
