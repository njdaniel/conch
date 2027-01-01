# Design: profile badges

- **Status:** Accepted by Nick, 2026-12-31, with a yes to all seven points of §13. Issue [#2600](https://github.com/njdaniel/conch/issues/2600).
- **Baseline:** `main` at `92409609`. Every "today" below was read in that code.
- **Builds on:** [avatars.md](avatars.md), [community-model.md](community-model.md) §13, [admin-roles.md](admin-roles.md), [moderation.md](moderation.md) §3, [ADR-001](../adr/ADR-001-mcp-native-architecture.md), [ADR-014](../adr/ADR-014-fixed-roles-configurable-permissions.md).

Nick asked for this: "kind of like Discord also has a little thing where each person has a little emblem."

## 1. The design in five lines

1. An operator makes a badge: a short name, one of 20 built-in icons, one of six colours. Example: a green dice called "Game night".
2. An operator gives it to a person by hand. It shows at once.
3. One badge shows beside the name: a small icon with no box. All of them show, with their names, on the profile card.
4. A badge gives no rights. It never replaces or hides Agent, Owner, Operator, Manager or Approver.
5. No uploads, automatic badges, banner or accent colour for now.

## 2. What exists today

| Thing | Today |
| --- | --- |
| Identity marks (#1499) | Words in an outlined box: You, Agent, Owner, Operator, Manager, Approver, in that order (`web/src/identityMarks.ts`). Drawn only from what the server sent to this viewer. |
| Profile card (#1544) | Opens from a name in messages and people lists. Picture, name, Agent or Person, marks, presence, Message, Block (`web/src/ProfileCard.tsx`). It fetches nothing about the person. |
| Pictures (#974) | Uploaded, re-encoded to a PNG of at most 256 by 256, stored in the database, and named by `avatar_sha256` on the rows that name a person. People only, not agents. |
| Roles | Three fixed roles, and a manager mark per channel. |
| Groups and custom roles | **There are none.** ADR-014 rejects custom roles, and [Permissions V2](permissions-v2/03-design.md) §1 keeps that. Its "member profiles" (Private, Community, Workplace) are permission presets for the whole server, not something a person has. |
| Bio (#1837) | Not built. Nothing here waits for it. |

One fact matters for safety. An ordinary member sees Operator in the community list, but **not** beside messages or in a channel's people list: the server sends the role there only to operators and channel managers. So a badge called "Admin" would stand beside a name with nothing to contradict it, while a real operator shows no mark. §5 deals with this.

## 3. A thing of its own, or part of roles and groups?

| Option | For | Against |
| --- | --- | --- |
| **A. Badges on their own** (recommended) | Small: two tables and five routes. Cannot touch permissions. Fits "game night" and "early supporter". | If groups come later, there are two lists of people to look after. |
| B. A badge on each existing role | Almost no work. | Only three roles, and they already have marks. It would draw authority a second time, and give nobody a fun badge. |
| C. Groups first: a named set of people with a badge | More useful in the long run: `@raid-team` mentions, filters, one place to manage people. | Much bigger. Needs its own rules for mentions, notifications and who may see a group. People expect groups to carry permissions, which ADR-014 rejects. |

**Recommendation: A.** There is no group to hang a badge on, and the roles are the wrong thing to hang it on. A does not block C. "These people hold this badge" is already a named set of people, so a later group could point at a badge and use its icon, with no data to convert.

## 4. The issue's questions, answered

| Question | Recommendation | Why, and what else was possible |
| --- | --- | --- |
| Kinds of badge | Made by an operator, given by hand. | Simplest thing that is fun. Automatic badges wait (§11). |
| What a badge has | Name, icon, colour. No description. | "Tester" explains itself. A description can be added later as an optional field. |
| Can a person hide one? | From the start, a person can **take off** any badge they wear. Choosing which one shows comes in the second release. | Nobody should be stuck with a badge given as a joke. |
| Who may create, give, remove | Whoever holds `manage_members`: owners, and operators by default. | Alternative: a new permission. That changes ADR-014's closed list for something with no power. |
| Audited? | Yes, every change (§6). | Same rule as moderation. |
| Icons | 20 icons drawn for Conch, in the page's own line style. | Emoji would be quicker and wider. But a name may contain emoji today, so "bob 🔥" would look like a badge. Emoji also cannot follow the theme's contrast. Uploads wait (§11). |
| Where they show | One beside the name in messages and people lists. All on the card. None in the voice roster. | Voice rows already hold up to four live signs (sharing, muted, camera, volume). A fixed icon would hide them. |
| Which one is beside the name | The newest given. | You get a badge and see it. Later the person chooses. |
| Next to the identity marks | Marks first, always. Then the badge, in a different shape. | §5. |
| Who sees them | Whoever sees the person's row in a list. Not on old messages of someone who left. | A badge follows the marks, not the picture (§7). |
| Agents | May wear badges, after the Agent mark. They can't make or give them yet. | Agents are treated like people, and always marked. |
| Banner and accent colour | Neither. | §11. |
| Wire shape, CLI, MCP | Additive fields and new routes (§8). The CLI and terminal app are slice 5. No MCP tool. | Agents that may read a member list see the field there. |

## 5. A badge must never look like authority

- **Shape.** Marks are words in an outlined box. A badge beside a name is a bare icon, never a box and never a word. On the card, badges sit under their own "Badges" heading, below the marks.
- **Order.** Marks come first. When space is short, the badge goes, never a mark.
- **Icons that are left out:** crown, shield, key, gavel, tick, lock, robot, bell, warning sign, eye, and anything that means a live state (microphone, camera, headphones, screen).
- **The 20 icons:** star, heart, flame, bolt, sun, moon, leaf, flower, paw, coffee, cake, music, dice, gamepad, sword, book, brush, rocket, trophy, bug.
- **Reserved words.** A badge name may not contain one of these as a whole word: owner, admin, administrator, operator, manager, moderator, mod, approver, agent, bot, staff, official, verified, guest, system, conch. The server compares look-alike forms with the same keys that protect people's names (`internal/server/names`), so "Admin" spelled with a Cyrillic letter is refused too. "Admin", "administrator" and "moderator" are also refused as the start or the end of a longer word ("Superadmin"), but not inside one ("Badminton"). The cost: "Mod maker" is refused as well. The list is English only. It stops mistakes, not a determined operator. The shape is the main protection.
- **Not where decisions are made.** No badge appears on approval cards, in Permissions, in "Who can, and why" or in the audit view.
- **No code may use it.** A test fails if anything outside the badge store and the two member-list reads names the badge tables. So no permission check can ever depend on one.

This means "Moderator" and "Staff" cannot be badges, although the issue gives "Moderator" as an example. Conch should show real standing with a mark, not a badge.

## 6. Who may do what, and what is audited

| Action | Who | Audit row (subject, detail) |
| --- | --- | --- |
| Create a badge | `manage_members` | `badge_created` (`badge:<id>`, name, icon, colour) |
| Change its name, icon or colour | `manage_members` | `badge_changed` (`badge:<id>`, what changed) |
| Delete it, which takes it off everyone | `manage_members` | `badge_deleted` (`badge:<id>`, name, number of holders) |
| Give it to a person or agent | `manage_members` | `badge_given` (`principal:<id>`, `badge=<id>`) |
| Take it off someone | `manage_members` | `badge_removed` (`principal:<id>`, `badge=<id>`) |
| Take off one's own | The person | `badge_removed` (`principal:<id>`, `badge=<id> self=true`) |

- Only an owner gives a badge to an owner or takes one off. Removing a picture already works this way. The rule covers giving and taking off, not the badge itself: an operator can rename or delete a badge that an owner wears.
- An operator may give themself a badge. It is in the audit log like any other.
- Doing something twice changes nothing and writes no row.
- No password or code is asked for again. A badge grants nothing and ends nothing.
- Deleting asks first: "Delete Game night? 12 people will lose it."
- The page says: "Everyone who can see a person can see their badges." An operator must not use one as a private note.

## 7. Hidden people, people who left, private servers

A badge is part of the person's row. A viewer who does not get the row does not get the badge.

| Case | What shows |
| --- | --- |
| The viewer may not know the person (member directory off, no shared channel) | Nothing: no row, no badge. |
| The person left a channel | Old messages keep the name and picture, as today, with no badge. Their Manager mark goes the same way. If the viewer sees them in another list, the badge shows there. |
| The account is disabled | No badge is sent to anyone. The badges are kept, and come back if the account is enabled again. |
| The account is hidden (Conch's "delete") | The badges are deleted in the same step. Enabling the account later does not restore them. The audit rows stay. |
| Preview as a member | Exactly that member's view, because it uses the same reads. |

Badge names can be private too ("Belgium trip"). So only holders of `manage_members` may list all badges. Everyone else learns of a badge only by seeing someone who wears it. This is why rows carry the badge itself and not just a number to look up.

A badge always shows as it is now, not as it was when a message was posted.

## 8. Wire shapes (a sketch, for sign-off)

All additive. No version bump, and no published fixture changes. In code the thing is a **profile badge**, because "badge" already means the marks' CSS, the unread count and LIVE.

```go
// On ServerMemberV1 and ChannelMemberV1. Newest first. Absent when there are none.
Badges []ProfileBadgeV1 `json:"badges,omitempty"`

type ProfileBadgeV1 struct {
    ID     int64              `json:"id"`
    Name   string             `json:"name"`
    Icon   ProfileBadgeIcon   `json:"icon"`   // "dice", "star", ...
    Colour ProfileBadgeColour `json:"colour"` // green, blue, violet, pink, orange, cyan
    // Beside is true on at most one: the badge drawn beside the name.
    Beside bool `json:"beside,omitempty"`
}
```

The server decides `beside`, so clients need no rule of their own. The later "choose one, or none" changes only the server's answer.

| Route | Who | Body and answer |
| --- | --- | --- |
| `GET /v1/badges` | `manage_members` | All badges, each with its number of holders |
| `POST /v1/badges` | `manage_members` | `{name, icon, colour}`; 201 with the badge |
| `PUT /v1/badges/{id}` | `manage_members` | The same body; 200 with the badge |
| `DELETE /v1/badges/{id}` | `manage_members` | 204 |
| `PUT` and `DELETE /v1/principals/{id}/badges/{badge_id}` | `manage_members`; `DELETE` also for oneself | 204 |

- **New error codes:** `badge_not_found` (404), `badge_name_taken` (409), `badge_name_reserved` (400), `too_many_badges` (409).
- **Icons and colours are closed lists** that only grow. A client that doesn't know an icon draws a round dot. If it doesn't know a colour, it uses the text colour. It never refuses the row.
- **Live update:** the two signals a picture change already sends. Nothing new goes on the socket.
- **Agents:** all the write routes refuse them in the first release. An AI administrator needs new entries in the admin action list. That list sits on the approval path, so it is a slice of its own (§11).

**Storage:** one migration, two tables. `profile_badges` holds id, name, its two look-alike keys (unique), icon, colour and time made. `principal_badges` holds person, badge, who gave it and when.

**Limits:** 50 badges on a server. 10 on a person. A name is 1 to 24 characters: letters, digits, spaces and `- ' & . ! +`. No brackets, because the terminal draws marks in brackets. No emoji. Names are unique, and look-alikes count as the same.

## 9. What a person sees

**Browser and desktop app** (the same client):

- Message: `Mira [Agent] ♣ 21:38`. Name, marks, badge, time. Only on the first message of a run, where the name is. Hover shows the badge's name. A click on the name opens the card, as today.
- Channel people list: on the second line, after the marks. Community list: after the marks.
- Card: a "Badges" heading, then each icon with its name. On your own card each badge has "Take off".
- Settings, Server administration: a new "Badges" section to make, change and delete. Giving is in the person's ⋯ menu: "Badges…", a list with tick boxes.

**Phone, 320 px and 200% text:**

- The icon is one text line high, so it grows with the text.
- It is never cut in half. In a message header and on a list's second line it wraps to the next line with the marks. A long name is shortened as today.
- On the card, each badge is a row that wraps. Nothing scrolls sideways.
- The icon is not a button, so it needs no touch size. "Take off" is a normal 44 px button.

**Terminal app:** words, because an icon would be a guess in a terminal font.

- Community list: `mira [operator] ◆ Game night`. When the line is too long, the badge goes first.
- Messages: none. The line has little room, and the name already gives way to `[agent]`.
- The CLI lists every badge.

**Android app:** nothing in the first release. It is a preview with voice and direct messages. It has no channel chat, no profile card and no icon drawing library. Later: the badge's name as small text in the voice list (slice 7). Its voice list doesn't mark agents today. That must come first.

**Colour contrast:**

- The six colours are the six accent colours people can already choose for the page. A test already holds each of them to 4.5:1 on every surface, and 7:1 in high contrast (`web/src/appearance-contrast.test.ts`). An icon needs only 3:1.
- They become fixed values of their own, so a green badge stays green when the viewer picks a blue accent.
- Red and yellow are left out: they mean danger and warning.
- Colour is never the only sign. The icon has a shape, and the name is one click away. In forced-colours mode the icon uses the system text colour.

**Screen readers:**

- In lists: "badge: Game night" after the marks.
- On the card: a list named "Badges", read by name. The icon is silent.
- In messages: a description on the name's button, read when the button has focus. It is not read out with each message, which would be tiring.

## 10. Backup, export, several communities, old clients

- **Backup and restore:** nothing to do. The two tables are in the database. There are no files.
- **Export:** when a community export exists, it carries both tables. They hold no secrets. The audit export carries the new rows.
- **Several communities on one server:** each community has its own database, so its own badges. They don't follow a person from one community to another, and the instance level knows nothing about them.
- **Old client, new server:** it ignores the field and shows no badges.
- **New client, old server:** the field is missing, so no badges. If `GET /v1/badges` answers 404, the admin section is not shown.
- **Going back to an older server:** as for every release with a migration, the pre-upgrade backup is restored.

## 11. What waits, and why

| Later | Why not now |
| --- | --- |
| The person chooses which badge shows, or none | Useful, and small. Slice 6, right after the first release. |
| Give to many at once ("everyone who joined before 1 January") | This covers "early member" with no rules engine: an operator runs it once, and it stores normal badges. Wait until somebody has many people to add. |
| Automatic badges that keep themselves up to date | Each kind needs its own rule for when it goes away. No one has asked for a certain one. |
| An AI administrator gives badges | Needs new admin actions, and so an approval-path PR that Nick merges. |
| Uploaded icons | The picture pipeline could do it. But it adds a fetch route, a cache, a desktop bridge call and moderation. And anyone could upload a crown or a "verified" tick. |
| Groups with `@mentions` | Option C in §3. A design of its own. |
| Accent colour on the card | Easy to add from the same six colours, but it says nothing about a person. Do it with the bio, if at all. |
| Banner | Needs a second, larger picture size, upload limits and moderation. The card is small, and on a phone a banner would push the useful part off the screen. |

## 12. Slices

Slices 1 to 4 are the first release. Slice 5 may ship with it. Each PR also runs `make check`. None is on the approval path.

### Slice 1. Schema: profile badge shapes (S)

- **Context:** §8. Use the `schema-change` skill. Additive only.
- **Files:** `pkg/schema/profile_badge.go` and its test; `directory.go`, `channel_member.go`, `ts.go`, `vocabularies.go`; new fixtures in `pkg/schema/testdata/`; the generated files in `web/src/schema/`.
- **Acceptance:**
  - [ ] The types, the two closed lists, the limits, the error codes and the request and answer shapes of §8 exist in Go and TypeScript.
  - [ ] A row with more than one `beside`, a badge twice, or over 10 badges fails `Validate`. An unknown icon or colour in a received row does not.
  - [ ] A create or change request with an unknown icon or colour, or a bad name, is refused.
  - [ ] Every existing fixture is byte-identical.
- **Tests:** golden fixtures; a table test for each rule; `scripts/schema-compat.sh`; `scripts/schema-ts-check.sh`.
- **Blocked by:** nothing.

### Slice 2. Server: store, routes, audit, signals (M, security review)

- **Context:** §§5 to 8.
- **Files:** `internal/server/store/store.go` (the migration) and `migrations.lock`; `store/profile_badges.go` (new); `store/directory.go`, `store/members.go`, `store/hide.go`; `internal/server/profile_badges.go` (new); `routes.go`, `members.go`, `audit_permissions.go`; `docs/design/admin-roles.md` §4.1 (one line under `manage_members`); `docs/manual.md`.
- **Acceptance:**
  - [ ] Each route answers as in §8. A member, a guest, an agent, and an operator without `manage_members` are refused, and the store checks again in its write.
  - [ ] A person can take off their own badge and nobody else's. Only an owner acts on an owner.
  - [ ] Every row of §6 is written once, and none when nothing changed.
  - [ ] Every reserved word is refused, also with look-alike letters and in the middle of a name.
  - [ ] Both lists carry the badges of an enabled person or agent, with `beside` on the newest. The authors answer carries none.
  - [ ] Disabling, enabling and hiding behave as in §7. A viewer who may not know a wearer learns nothing, not even through a signal.
  - [ ] Giving, removing, changing and deleting update open clients.
  - [ ] The 51st badge, and the 11th on a person, answer 409, also when two requests race.
- **Tests:** table tests for all of these; rows in `TestRouteTable` and `TestRecentAuthClass`; the "no other code reads these tables" test of §5; isolation rows with the member directory on and off; a migration test.
- **Blocked by:** slice 1.

### Slice 3. Web: show badges, take off your own (M)

- **Context:** §5, §7 and §9.
- **Files:** `web/src/ProfileBadge.tsx` (new: the 20 icons and the component); `Conversation.tsx`, `Members.tsx`, `agents/MembersPanel.tsx`, `ProfileCard.tsx`, `useLiveChannel.ts`, `preview/PreviewParts.tsx`, `platform/operations.ts`, `app.css`; `appearance-contrast.test.ts`; `web/e2e/16-layout.spec.ts`; one new e2e spec.
- **Acceptance:**
  - [ ] The badge shows in the places of §9, after the marks, and nowhere else. It is not on approval cards or in the voice roster.
  - [ ] The card lists all badges. "Take off" is on one's own card only, and works in the desktop app too.
  - [ ] An unknown icon draws a dot. A server without badges looks as it does today.
  - [ ] At 320×568 and 360×640, at 100% and 200% text, with a long name and every mark, nothing is cut off or scrolls sideways.
  - [ ] Screen reader text is as in §9. All six colours pass the contrast test in every theme.
- **Tests:** component tests for each place; the contrast test; layout rows; an e2e where a badge is given and another open browser shows it without a reload.
- **Blocked by:** slice 2.

### Slice 4. Web: make and give badges (M)

- **Context:** §6 and §9.
- **Files:** `web/src/admin/BadgesSection.tsx` (new); `AdminConsole.tsx`, `admin/PersonActions.tsx`, `memberActions.ts`, `admin/auditWords.ts`, `platform/operations.ts`, `app.css`; one new e2e spec.
- **Acceptance:**
  - [ ] The section shows only to holders of `manage_members`, and not when the server has no badge routes.
  - [ ] Create and change have a live preview: the icon beside a sample name, light and dark.
  - [ ] Delete names how many people lose the badge, and asks first.
  - [ ] "Badges…" on a person gives and removes, by keyboard and by touch, and says why when the server refuses.
  - [ ] The audit words read as plain sentences.
- **Tests:** component tests with every error code; an e2e at desktop size and at 320 px: create, give, see, remove, delete.
- **Blocked by:** slice 3 (it uses the icon component).

### Slice 5. CLI and terminal app (S)

- **Context:** §9. Parity (ADR-001).
- **Files:** `internal/cli/command.go`, `profile_badge.go` (new), `client_profile_badge.go` (new), `tui/community.go`; `docs/manual.md`.
- **Acceptance:**
  - [ ] `conch admin badge list|create|edit|delete|give|take` and `conch badge list|take-off` work, with `--json`. `delete` needs `--yes` when not interactive.
  - [ ] The community list shows the badge as in §9. No name or badge can pass for a `[mark]`. The badge is what goes first at 40 columns.
  - [ ] Against an older server, the commands say that it has no badges.
- **Tests:** command tests against a real test server; terminal width tests at 40, 80 and 120 columns.
- **Blocked by:** slice 2. Can run beside slice 3.

### Slice 6. Choose the badge beside your name, or none (S)

- **Context:** §4 and §8.
- **Files:** `pkg/schema/profile_badge.go` (one request); the server files of slice 2 and one column; `web/src/ProfileCard.tsx`; `internal/cli/profile_badge.go`.
- **Acceptance:**
  - [ ] A person picks one of their badges, or "None". Operators cannot pick for them.
  - [ ] Someone who never picked still shows the newest. If the picked badge is taken away, the newest shows again. "None" stays none.
- **Tests:** table tests for those rules; an e2e where another browser sees the change.
- **Blocked by:** slices 3 and 5.

### Slice 7. Android: the badge's name in the voice list (S)

- **Context:** §9.
- **Files:** `spikes/mobile/android/src/app/ui/Voice.tsx`; a test in `spikes/mobile/android/test/`; the app's generated schema.
- **Acceptance:**
  - [ ] An agent in the voice list is marked "(agent)". The badge's name follows as small text and is read out by TalkBack.
  - [ ] At the largest font size the row wraps and nothing is cut off.
- **Tests:** the row's text for a person, an agent, one with a badge and one without.
- **Blocked by:** slice 2.

## 13. Decided by Nick

He said yes to each of these on 2026-12-31.

1. **Badges are a small thing of their own**, not part of roles or groups, because Conch has no groups.
2. **Whoever holds `manage_members`** (owners, and operators by default) makes, gives and removes them, with no new permission.
3. **Words that sound like authority are refused**, including "Moderator" and "Staff".
4. **20 drawn icons in six colours**, with no emoji and no uploads for now.
5. **The newest badge shows beside the name** and anyone can take off their own. Choosing which one comes next.
6. **No banner and no accent colour** for now.
7. **The wire shapes of §8**: additive, no version bump.
