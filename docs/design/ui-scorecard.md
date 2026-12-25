# UI scorecard: Conch against Fluxer

Conch's clients are rated here, aspect by aspect, against Fluxer, a Discord-style chat app that testers compared Conch with. Each round re-rates both after a batch of UI fixes, so progress is measured rather than remembered. Nick asked for the scorecard on 2026-12-25 ("lets record these ratings. and lets improve"; issue #3367).

**How a round is scored:**
- Take the ui-pass capture (`.claude/skills/ui-pass/SKILL.md`) of Conch's main and the same screens in Fluxer, at 1440×900, the 1215 desktop-app layout and 390×844.
- Rate each aspect from 1 to 10 by looking at the screenshots side by side.
- Add a column for the round, and keep earlier rounds' columns.

Fluxer is studied for layout conventions only. Its code, icons, images, colours and text are AGPL or its own, and none of them come into Conch.

## Ratings

| Aspect | Fluxer (12-25) | Conch, round 1 (12-25, main e514507c) | What decides it |
|---|---|---|---|
| First impression, overall look | 8 | 5 | Fluxer reads as a finished app. Conch looks like a form, with about 20 boxed buttons per screen |
| Layout skeleton | 8 | 7 | Both put channels left, chat centre and members right. Fluxer adds a server-name header and text and voice categories |
| Visual hierarchy, clutter | 8 | 4 | Every Conch control has the same weight. Fluxer has a few quiet icons and one accent |
| Use of space | 8 | 4 | Conch spends about 125 px on the not-in-voice strip, 100 px on the composer and 110 px on banners |
| Typography | 8 | 6 | Conch mixes heading sizes ("Community members" is bigger than the channel title) |
| Message log | 8 | 7 | Both group messages and show day dividers. Fluxer's continued lines are tighter |
| Composer | 9 | 4 | Conch: three rows with the toolbar always on. Fluxer: one rounded bar |
| Channel list | 8 | 6 | Conch counts who's in voice, but has bordered buttons in the list. Fluxer: `#` and speaker icons, avatars under voice channels |
| Member list | 8 | 4 | Conch: 58 px rows, a boxed Message button on each, people listed twice |
| Voice controls, look | 8 | 5 | Conch: nine same-size buttons in a full-width strip, and who's in voice shown twice. Fluxer: a bottom-left panel |
| Voice state clarity | 4 | 9 | Conch always says "Push to talk: not sending" and "Connected · #room". Fluxer never shows whether you're transmitting |
| Joining voice safely | 4 | 9 | Conch joins only on Join. A single click on a Fluxer voice channel joins and opens the mic |
| Settings | 8 | 4 | Conch: one long side sheet. Fluxer: a near-full-window view with categories and search |
| Phone | 7 | 5 | Conch's header is 135 px, with the "In voice" pill clipped. Fluxer is slimmer, with icon-only voice controls |
| Labels and accessibility | 5 | 8 | Every Conch control has words. Fluxer's header and voice controls are icon-only |
| Agents and approvals | — | 9 | Conch's own (marked agents, approval cards). Fluxer has nothing comparable |
| **Average** (Fluxer over the 15 it has) | **7.3** | **6.0** | |

## What is being done about it

The fixes come from the UI review's findings (CMP-1 to CMP-12), in the order Nick ranked them:

| Fix | Issue | Aspects it should lift |
|---|---|---|
| Quiet buttons and one heading style (CMP-1, CMP-12) | #3363 | Overall look, hierarchy, typography, channel list, member list |
| One-row composer (CMP-4) | #3364 | Composer, use of space |
| Who's in voice in the channel list only (Nick, 12-25) | #3365 | Voice controls, use of space |
| One-row not-in-voice strip (CMP-2) | #3366 | Use of space, voice controls |
| Then | | Member rows (CMP-3), settings categories (CMP-6), the phone header (CMP-7), threads in a side panel (CMP-5), the bottom-left voice and user panel (layout R3) |

**Target:** Conch at or above Fluxer on every look aspect, with no drop in the aspects Conch already wins: voice state clarity, joining voice safely, labels, and agents and approvals. Those come from UX-01, UX-02, UX-04 and K1–K7 in `client-experience.md`, and they stay.
