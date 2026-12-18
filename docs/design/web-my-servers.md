# Design: "Your servers" in the browser

- **Status:** Proposed by the web-engineer, 2026-12-17, for review on issue [#3038](https://github.com/njdaniel/conch/issues/3038) (A-agg item 2 of [multi-community/09-roadmap.md](multi-community/09-roadmap.md)). Implemented on the same branch. No server, schema, CSP or dependency change.
- **Touches:** [multi-community-instances.md](multi-community-instances.md) (the A-agg track), [client-experience.md](client-experience.md), [ADR-007](../adr/ADR-007-client-interfaces.md) (the browser is a client of its own conchd only), `internal/server/static.go` (the `/app/` CSP and `Referrer-Policy: no-referrer`).

A person with accounts on several Conch servers uses each in the browser at its own origin. The desktop app has a server rail and cross-server badges (#2723, #2727); the browser has nothing that names the other servers. This note decides what the browser can offer without ever making a request from one origin to another.

## 1. The constraint

conchd serves `/app/` with `default-src 'self'; connect-src 'self'; frame-ancestors 'none'` (plus the LiveKit origin in `connect-src` when voice is configured). A page on origin A:

- cannot `fetch` or open a socket to origin B (`connect-src`);
- cannot frame B (`frame-src` falls back to `default-src 'self'`, and B refuses to be framed with `frame-ancestors 'none'`);
- cannot read B's storage, cookies, `BroadcastChannel` or service worker: all are per origin.

The brief forbids loosening the CSP, and that is right: a `connect-src` that names other servers would let a script on A talk to them with whatever it can get its hands on. So A can know about B only what the person tells A, and A can show B's state only if A learns it without asking B. It can't.

## 2. Decisions

| Question | Decision |
| --- | --- |
| Where the list lives | In this origin's `localStorage` (`conch.web.servers`), through the platform's preference store. One origin per line. The person adds servers by address or by pasting a list exported from another server. Nothing is recorded by itself: no origin can see where else the browser has signed in (§3). |
| Unread state | Shown for **this server only**, from the read state the page already holds. Other servers are links with no counts. Cross-server alerts come from each server's own notifications, which the browser's notification centre already gathers (§4). |
| Privacy | The list never leaves the browser through Conch: no request carries it, and it is never in an address. It is readable by code this origin serves, so the page says to add only servers this server may know about. "Forget the list" removes it (§5). |
| Where it is shown | A "Your servers" section of Settings, in the browser only. The desktop app has its rail and does not show it. |
| Links | `<origin>/app/`, opened in a new tab with `rel="noopener noreferrer"`. A navigation is the person's click; the page itself requests nothing from the other origin. |

## 3. Where the list lives

Options considered:

1. **A list the person keeps in each origin's storage, with export and import (chosen).** It is the only place a page can keep anything. The person adds a server by its address; "Copy list" puts this server and the others on the clipboard as plain text, and pasting that list on another server adds them there. The format is one origin per line, so it is also something a person can keep in a note.
2. **A static launcher page that conchd serves and that only links out.** It needs a new server route (a server change the brief rules out) and gives nothing more: its list would still live in the same origin's storage, filled the same way.
3. **Carry the list in the address fragment when following a link,** so B learns A's list on arrival. Rejected: it hands the whole list to every server the person visits, without asking, and a fragment is easy to leak by copying an address.
4. **A cookie on a shared parent domain.** Works only for servers under one registrable domain, and the cookie goes to every one of them on every request. Rejected.
5. **Record origins automatically.** Impossible across origins; an origin can only record itself, which it does not need to.

## 4. Unread state

There is no way to show another server's unread count on this page without a request to it, a frame of it, or a script loaded from it. All three are blocked, by design. Options that look like they get around it:

- **`window.open` and `postMessage`.** B, opened by A, could post its count back. It needs a window kept open per server, is caught by pop-up blockers, and gives A a handle to B's window (the reason links use `noopener`). Rejected.
- **The browser's notification centre.** Each server already sends its own notifications and Web Push to the browser (ADR-007, `usePush`). The browser gathers them across origins. That is the cross-server inbox the browser already has. The section says so.

So: this server's row shows its unread count from the page's own read state; every other row is a link. That is the honest answer the issue allowed ("links out with no counts").

## 5. Privacy of the list

- **Where it goes.** Only into this origin's `localStorage`. No API call carries it, it is never put in an address, and it is never synced between servers by Conch. The Playwright test records every request the page makes while the list is used and fails on any request to another origin, or one that carries an added server's address.
- **Who can read it.** Anyone using this browser profile, and code served by this origin. The stock client does nothing with it but draw it, but a server operator who changes the build they serve could read it. The section says: "Add only servers you are happy for this one to know about."
- **Leaving.** "Remove" takes one server out; "Forget the list" removes it all. The list is the browser's, not the account's, so signing out does not clear it; on a shared computer, don't keep one.
- **What is kept.** Only the origin (scheme, host and port). A pasted address with a path, query, fragment or user name is cut to its origin; anything else on the line is not kept. `https:` is required except for this machine (`localhost`, `127.0.0.1`, `[::1]`), as for every Conch password form. At most 50 servers.
- **DNS prefetch.** Browsers do not prefetch the names of links on an HTTPS page by default; Conch is served over HTTPS beyond this machine. No change needed.

## 6. Why the others lose

A launcher page costs a server change for nothing more; fragment or cookie sharing leaks the list to every server; any live count for another server needs the CSP loosened. A local list with links, this server's count, and export/import is everything the browser can do safely. Its value over a bookmark folder is modest: the list sits where the person already is, it moves between servers by copy and paste, and it points to notifications for the rest. If that turns out not to be worth the space in Settings, removing the section is one component.

## 7. Implementation

- `web/src/servers.ts`: parsing, normalising, storing (through `platform.credentials` preferences) and exporting the list. Unit tests in `servers.test.ts`.
- `web/src/YourServers.tsx`: the Settings section. Unit tests in `yourservers.test.tsx`.
- `web/e2e/97-your-servers.spec.ts`: adds servers, imports a list, follows nothing, and asserts every request the page made went to its own origin.
