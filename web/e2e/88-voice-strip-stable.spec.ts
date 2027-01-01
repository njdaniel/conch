// A roster chip's size does not depend on its badge (issue #2211): on a phone a
// manager's own chip, which also carries Remove from voice, wrapped onto a
// second line when "sending" or "speaking" showed, and every control below it
// moved 24.8 px, Hold to talk under the finger while it was held. A fourth
// person joining or leaving moved them by the roster's gap.
//
// A manager's list is the one everybody sees (issue #2832): Remove from voice
// is in the person's menu, a sheet a tap on the person opens, so neither the
// people nor the viewer's standing, which can arrive after voice has
// connected, move a control, at 320, 360 or 390 px.
//
// The voice strip's controls must not move after joining (issue #2202): on a
// phone a row appeared above them a moment after Join voice and pushed them
// down by about 44 px. From the first in-voice frame the boxes of Share
// quality, Voice options and Leave voice stay put.
// Watching beside your voice on another device keeps the whole row in place
// while the connection confirms the viewer's listen-only grant (issue #2210).
import type { BrowserContextOptions, Locator, Page } from '@playwright/test';
import { parseEventFrame } from '../src/agents/frames';
import { drawDesktopStrip, expect, expectFits, phones, phoneSizes, showView, test, voiceRosterItem } from './fixtures';
import { enter, joinVoice, leaveVoice, type Someone } from './people';
import { syntheticMicrophone } from './synthetic-mic';
import { dockerAvailable, startVoiceWorld, type Member, type VoiceWorld } from './voice-world';
import { loadWorld } from './world';

// who: a plain member alone in the room; a manager alone, whose chip opens a
// menu with Remove from voice; a member joining a room
// where two people with long names are already in voice, so that their own
// chip wraps to a second row; or a viewer beside their own voice on another page.
const layouts = [
  { name: '1440×900 browser', who: 'member', context: { viewport: { width: 1440, height: 900 } } },
  { name: '1215×900 browser', who: 'member', context: { viewport: { width: 1215, height: 900 } } },
  { name: '390×844 phone', who: 'member', context: phones[0][1] },
  { name: '390×844 phone, a channel manager', who: 'manager', context: phones[0][1] },
  { name: '360×740 phone, a channel manager', who: 'manager', context: phones[1][1] },
  { name: '320×640 phone, a channel manager', who: 'manager', context: phoneSizes[0][1] },
  { name: '1440×900 browser, a channel manager', who: 'manager', context: { viewport: { width: 1440, height: 900 } } },
  // Open microphone: the chip's sending badge shows about 333 ms after the join.
  { name: '390×844 phone, a channel manager in the open microphone', who: 'manager', mode: 'unchosen', context: phones[0][1] },
  { name: '360×740 phone, a channel manager in the open microphone', who: 'manager', mode: 'unchosen', context: phones[1][1] },
  { name: '390×844 phone, a member in the open microphone', who: 'member', mode: 'unchosen', context: phones[0][1] },
  { name: '1440×900 browser, a channel manager in the open microphone', who: 'manager', mode: 'unchosen', context: { viewport: { width: 1440, height: 900 } } },
  { name: '390×844 phone, joining two people already in voice', who: 'crowd', context: phones[0][1] },
  { name: '360×740 phone, joining two people already in voice', who: 'crowd', context: phones[1][1] },
  // The joiner has the lowest id, so the reservation belongs before the two
  // long-name chips, where the real chip will replace it.
  { name: '390×844 phone, joining two people with names of 18 and 21 characters', who: 'crowd', names: ['Abcdefghijklmnop', 'Ghijklmnopqrstuvwxy'], context: phones[0][1] },
  { name: '360×740 phone, joining two people with names of 18 and 21 characters', who: 'crowd', names: ['Abcdefghijklmnop', 'Ghijklmnopqrstuvwxy'], context: phones[1][1] },
  { name: '390×844 phone with Watch only beside your own voice', who: 'viewer', context: phones[0][1] },
] as const satisfies readonly { name: string; who: 'member' | 'manager' | 'crowd' | 'viewer'; mode?: 'unchosen'; names?: readonly string[]; context: BrowserContextOptions }[];

// Counts the people made for the crowd, so that no name repeats.
let crowds = 0;

const controls = ['Share quality', 'Voice options', 'Leave voice'] as const;
const viewerControls = ['Hold to talk', 'Open mic', 'Mute', 'Deafen', 'Voice options', 'Leave voice'] as const;
type JoinSample = { t: number; mark: boolean; boxes: Boxes; above?: string };

test.describe('the voice strip', { tag: '@voice' }, () => {
  let vw: VoiceWorld | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the voice strip suite needs Docker for the pinned LiveKit image');
      info.skip(true, 'Docker is not available; the voice strip suite needs it');
      return;
    }
    vw = await startVoiceWorld(loadWorld());
  });

  test.afterAll(() => { vw?.stop(); });

  // Issue #2692 (UI-talk-4, UI-talk-6): listeners see speech, mute and deafen
  // as words. Both speakers share a screen: Jo, whose short name puts LIVE
  // nearest the word, and a long name. The phone's Voice view shows all
  // four listeners and speakers by name (issue #929).
  // The desktop listener manages the channel and is 1000 px wide, where the
  // sidebar is 13rem (and tall enough that the strip, under two shares, is
  // on screen); its strip has no roster, the sidebar's rows being who is in
  // voice, with a ring around the avatar for speech (#3365). No word covers
  // anything, and nothing moves as words come and go.
  test('P2692 listeners can see speech and mute without covering the avatar or moving the controls', async ({ browser }) => {
    test.setTimeout(150_000);
    if (vw === undefined) throw new Error('no voice world');
    const people: Someone[] = [];
    const voice = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });
    const sidebar = (page: Page) => page.getByRole('navigation', { name: 'Channels' })
      .getByRole('list', { name: `In voice in #${vw?.channel ?? ''}` });
    // The ring around a channel list row's avatar (#3365): its outline.
    const ring = (row: Locator) => row.locator('.voice-person-face .avatar').evaluate((el) => {
      const style = getComputedStyle(el);
      return { style: style.outlineStyle, width: style.outlineWidth, offset: style.outlineOffset, color: style.outlineColor };
    });
    const chip = (page: Page, name: string) => voice(page).getByRole('list', { name: / in voice$/ }).getByRole('listitem')
      .filter({ has: page.locator('.who').and(page.getByText(name, { exact: true })) });
    type Box = { x: number; y: number; width: number; height: number };
    const boxOf = async (element: Locator): Promise<Box> => {
      await expect(element).toBeVisible({ timeout: 15_000 });
      const box = await element.boundingBox();
      if (box === null) throw new Error('expected a visible box');
      return box;
    };
    const inside = (box: Box, outer: Box, description: string) => {
      expect(box.x, `${description}: left`).toBeGreaterThanOrEqual(outer.x - 0.5);
      expect(box.x + box.width, `${description}: right`).toBeLessThanOrEqual(outer.x + outer.width + 0.5);
      expect(box.y, `${description}: top`).toBeGreaterThanOrEqual(outer.y - 0.5);
      expect(box.y + box.height, `${description}: bottom`).toBeLessThanOrEqual(outer.y + outer.height + 0.5);
    };
    const expectSameBox = async (element: Locator, before: Box, description: string) => {
      const current = await boxOf(element);
      for (const edge of ['x', 'y', 'width', 'height'] as const) {
        expect(Math.abs(current[edge] - before[edge]), `${description} ${edge}`).toBeLessThanOrEqual(0.5);
      }
    };
    // The middle of an element is its own: nothing is drawn over it.
    const uncovered = async (element: Locator, description: string) => {
      expect(await element.evaluate((el) => {
        const rect = el.getBoundingClientRect();
        return el.contains(document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2));
      }), description).toBe(true);
    };
    // The whole word is inside its chip, which clips on a phone, and its box
    // meets no other visible box in the chip: avatar, name, LIVE, the
    // moderation button and any other pill.
    const clear = async (rosterChip: Locator, flag: Locator, description: string) => {
      const box = await boxOf(flag);
      const outer = await boxOf(rosterChip);
      expect(box.width, `${description}: the word has room`).toBeGreaterThan(20);
      inside(box, outer, description);
      const met = await rosterChip.evaluate((li) => {
        const word = li.querySelector('.flag');
        if (word === null) return ['no word'];
        const a = word.getBoundingClientRect();
        return Array.from(li.querySelectorAll('.avatar, .who, .live-badge, button, .tag'))
          .filter((el) => !el.contains(word) && !word.contains(el))
          .filter((el) => { const b = el.getBoundingClientRect(); return b.width > 1 && b.height > 1 && b.left < a.right - 0.5 && a.left < b.right - 0.5 && b.top < a.bottom - 0.5 && a.top < b.bottom - 0.5; })
          .map((el) => `${el.tagName}.${el.className}`);
      });
      expect(met, `${description}: what the word meets`).toEqual([]);
      await uncovered(flag, `${description}: the word is uncovered`);
    };

    try {
      // Wide enough to wrap in the sidebar.
      const long = await vw.addMember('W'.repeat(32));
      const [manager] = await vw.members(1);
      if (manager === undefined) throw new Error('no member');
      expect((await vw.api(vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(manager.id)}`, { manages: true })).status).toBe(204);
      const short = await vw.addMember('Jo');
      // This listener sorts last, so their chip follows the other three.
      const [viewer] = await vw.members(1);
      if (viewer === undefined) throw new Error('no phone listener');
      const phone = await enter(browser, vw, viewer, { context: phones[0][1] });
      people.push(phone);
      const desktop = await enter(browser, vw, manager, { context: { viewport: { width: 1000, height: 1000 } } });
      people.push(desktop);
      await drawDesktopStrip(desktop.page);
      const talking = { mode: 'unchosen', before: async (page: Page) => { await page.addInitScript(syntheticMicrophone); } } as const;
      const sharer = await enter(browser, vw, long, talking);
      people.push(sharer);
      const jo = await enter(browser, vw, short, talking);
      people.push(jo);
      for (const person of [phone, desktop, sharer]) await joinVoice(person, 'Join voice');
      await test.step('P2775 a quiet long name keeps its original sidebar width', async () => {
        const quiet = sidebar(desktop.page).getByRole('button', { name: long.name, exact: true });
        const name = quiet.locator('.voice-person-name');
        await expect(name).toBeVisible({ timeout: 15_000 });
        const width = await quiet.evaluate((button) => {
          const style = getComputedStyle(button);
          const rem = parseFloat(getComputedStyle(document.documentElement).fontSize);
          // The avatar occupies 1.25rem, and 0.25rem after it is the room its
          // ring needs not to touch the name (#3365). Preserve the same line
          // width for wrapping a non-sharing name, even in a channel with
          // speech: nothing else in the row takes any of it.
          return button.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight) - parseFloat(style.columnGap) - (1.25 + 0.25) * rem;
        });
        const nameBox = await boxOf(name);
        expect(Math.abs(nameBox.width - width), 'the name keeps all its wrapping width').toBeLessThanOrEqual(1);
      });

      await voice(sharer.page).getByRole('button', { name: 'Share screen' }).click();
      await test.step('P2775 a long sharer name yields to LIVE on a phone', async () => {
        await phone.page.setViewportSize(phoneSizes[0][1].viewport);
        await showView(phone.page, 'Voice');
        const roster = voice(phone.page).getByRole('list', { name: '3 in voice' });
        const longChip = chip(phone.page, long.name);
        const live = longChip.getByText('LIVE', { exact: true });
        await expect(live).toBeVisible({ timeout: 15_000 });
        await live.scrollIntoViewIfNeeded();
        // The named column must shrink within .live-name before its
        // neighbour LIVE can fit, even when the chip's own box fits.
        inside(await boxOf(live), await boxOf(longChip), 'LIVE fits inside the long sharer’s chip');
        expect(await longChip.locator('.who').evaluate((name) => name.scrollWidth > name.clientWidth)).toBe(true);
        // Separately pin the chip's border-box sizing against its roster.
        inside(await boxOf(longChip), await boxOf(roster), 'the long sharer’s chip fits inside the roster');
        await uncovered(live, 'LIVE is uncovered in the long sharer’s chip');
        await expectFits(phone.page, 'a long sharer name at 320 px');
        await phone.page.setViewportSize(phones[0][1].viewport);
      });

      await joinVoice(jo, 'Join voice');
      await voice(jo.page).getByRole('button', { name: 'Share screen' }).click();
      const phoneVoice = voice(phone.page);
      const listeners = [phone, desktop];
      const speakers = [long.name, short.name];
      // Both shares have reached every surface measured before the baseline.
      // The desktop listener's strip has no roster: the channel list's rows
      // are who is in voice beside it (#3365).
      await expect(phoneVoice.getByRole('list', { name: '4 in voice' })).toBeVisible({ timeout: 15_000 });
      for (const name of speakers) await expect(chip(phone.page, name).locator('.live-badge')).toBeVisible({ timeout: 15_000 });
      await expect(voice(desktop.page).getByRole('list', { name: / in voice$/ })).toHaveCount(0);
      const row = (page: Page, name: string, speaking: boolean) => sidebar(page).getByRole('button', { name: `${name}, sharing their screen${speaking ? ', speaking' : ''}`, exact: true });
      for (const name of speakers) await expect(row(desktop.page, name, false)).toBeVisible({ timeout: 15_000 });

      // The sidebar's rows within their list, and the list's size: the
      // sidebar above the list (other channels' rows) is not this test's.
      const inList = async (element: Locator): Promise<Box> => {
        const box = await boxOf(element);
        const list = await boxOf(sidebar(desktop.page));
        return { x: box.x - list.x, y: box.y - list.y, width: box.width, height: box.height };
      };
      const listSize = async (): Promise<Box> => ({ ...(await boxOf(sidebar(desktop.page))), x: 0, y: 0 });
      const nameText = (row: Locator) => row.locator('.live-name > :first-child');
      const quietRows = new Map<string, { row: Box; name: Box }>();
      for (const name of speakers) {
        const quiet = row(desktop.page, name, false);
        quietRows.set(name, { row: await inList(quiet), name: await inList(nameText(quiet)) });
        expect(await ring(quiet), `${name}'s quiet row has no ring`).toMatchObject({ style: 'none' });
      }
      const quietListBox = await listSize();
      const sameIn = (current: Box, before: Box, description: string) => {
        for (const edge of ['x', 'y', 'width', 'height'] as const) {
          expect(Math.abs(current[edge] - before[edge]), `${description} ${edge}`).toBeLessThanOrEqual(0.5);
        }
      };
      const quiet: { listener: Someone; name: string; box: Box }[] = [];
      for (const listener of [phone]) {
        for (const name of speakers) quiet.push({ listener, name, box: await boxOf(chip(listener.page, name)) });
      }
      const talk = voice(phone.page).getByRole('button', { name: 'Hold to talk' });
      const beforeSpeech = await boxOf(talk);
      const setSignal = (on: boolean) => Promise.all([sharer, jo].map((speaker) => speaker.page.evaluate((enabled) => {
        const signal = (window as unknown as { __signal?: (on: boolean) => number }).__signal;
        if (signal === undefined) throw new Error('no synthetic microphone');
        signal(enabled);
      }, on)));
      await setSignal(true);

      for (const { listener, name, box } of quiet) {
        const rosterChip = chip(listener.page, name);
        const where = `${listener.member.name} sees ${name} speak`;
        await clear(rosterChip, rosterChip.locator('.flag', { hasText: 'speaking' }), where);
        await expectSameBox(rosterChip, box, `${where}: the roster chip`);
        await expectFits(listener.page, where);
      }
      await expectSameBox(talk, beforeSpeech, 'Hold to talk during speech');

      // The 13rem sidebar says it in the row's name and rings the avatar with
      // a gap (#3365), keeping the name and LIVE in place even with forced
      // colors.
      await test.step('P2775 the sidebar shows speech at a fixed size with forced colors', async () => {
        await showView(phone.page, 'Channels');
        for (const forcedColors of ['none', 'active'] as const) {
          for (const listener of listeners) {
            await listener.page.emulateMedia({ forcedColors, reducedMotion: 'reduce' });
            for (const name of speakers) {
              const where = `${listener.member.name}'s sidebar row for ${name} speaking (${forcedColors})`;
              const speaking = row(listener.page, name, true);
              const avatar = speaking.locator('.voice-person-face .avatar');
              inside(await boxOf(avatar), await boxOf(speaking), `${where}: the avatar fits`);
              await uncovered(avatar, `${where}: the avatar is uncovered`);
              const drawn = await ring(speaking);
              expect(drawn, where).toMatchObject({ style: 'solid', width: '2px', offset: '2px' });
              expect(drawn.color, where).not.toMatch(/^(transparent|rgba\(0, 0, 0, 0\))$/);
              await uncovered(speaking.locator('.live-badge'), `${where}: LIVE`);
              await uncovered(nameText(speaking), `${where}: the name`);
              expect((await boxOf(nameText(speaking))).width, `${where}: the name has room`).toBeGreaterThan(10);
              if (listener === desktop) {
                const before = quietRows.get(name);
                if (before === undefined) throw new Error(`no baseline for ${name}`);
                sameIn(await inList(speaking), before.row, where);
                sameIn(await inList(nameText(speaking)), before.name, `${where}: the name`);
              }
            }
          }
          sameIn(await listSize(), quietListBox, 'sidebar list during speech');
        }
      });
      await showView(phone.page, 'Voice');
      await setSignal(false);
      for (const name of speakers) await expect(chip(phone.page, name).locator('.flag', { hasText: 'speaking' })).toHaveCount(0, { timeout: 15_000 });
      for (const name of speakers) {
        const quiet = row(desktop.page, name, false);
        await expect(quiet).toBeVisible({ timeout: 15_000 });
        expect(await ring(quiet), `${name}'s row after speech has no ring`).toMatchObject({ style: 'none' });
        const before = quietRows.get(name);
        if (before === undefined) throw new Error(`no baseline for ${name}`);
        sameIn(await inList(quiet), before.row, `${name}'s sidebar row after speech`);
        sameIn(await inList(nameText(quiet)), before.name, `${name}'s sidebar name after speech`);
      }
      sameIn(await listSize(), quietListBox, 'sidebar list after speech');
      for (const listener of listeners) await listener.page.emulateMedia({ forcedColors: 'none' });

      const phoneChip = chip(phone.page, short.name);
      const beforeMute = await boxOf(talk);
      const beforeMuteChip = await boxOf(phoneChip);
      for (const [press, word, image] of [['Deafen', 'deafened', 'Deafened'], ['Mute', 'muted', 'Muted']] as const) {
        await voice(jo.page).getByRole('button', { name: press, exact: true }).click();
        {
          const rosterChip = chip(phone.page, short.name);
          const where = `${phone.member.name} sees Jo ${word}`;
          const flag = rosterChip.getByRole('img', { name: image });
          await expect(flag).toHaveText(word, { timeout: 15_000 });
          await clear(rosterChip, flag, where);
          await uncovered(rosterChip.locator('.avatar'), `${where}: the initial is clear`);
        }
        // Beside the channel list, Jo's row says it, with the badge after the name.
        const silenced = sidebar(desktop.page).getByRole('button', { name: `${short.name}, sharing their screen, ${word}`, exact: true });
        await expect(silenced.locator('.voice-silence')).toBeVisible({ timeout: 15_000 });
        await uncovered(silenced.locator('.avatar'), `the desktop sees Jo ${word}: the initial is clear`);
        await expectSameBox(talk, beforeMute, `Hold to talk while Jo is ${word}`);
        await expectSameBox(phoneChip, beforeMuteChip, `Jo's chip while ${word}`);
        await voice(jo.page).getByRole('button', { name: press === 'Mute' ? 'Unmute' : 'Undeafen', exact: true }).click();
        await expect(phoneChip.locator('.flag', { hasText: word })).toHaveCount(0, { timeout: 15_000 });
      }
      await expectSameBox(talk, beforeMute, 'Hold to talk after unmute');
      await expectSameBox(phoneChip, beforeMuteChip, 'roster chip after unmute');

      // Chat and Channels leave the roster to Voice, where all four names
      // have room. The native dock under Chat and Channels uses the capped
      // layout, so also exercise its styles on the same live roster.
      for (const [size, { viewport }] of [phoneSizes[0], phoneSizes[2]]) await test.step(`P2775 roster icons stay clear at ${size}`, async () => {
        const page = phone.page;
        const list = phoneVoice.getByRole('list', { name: '4 in voice' });
        const items = list.getByRole('listitem');
        const longChip = chip(page, long.name);
        const lobby = page.locator('.lobby.phone');
        const capped = viewport.width === 390;
        await page.setViewportSize(viewport);
        for (const view of ['Chat', 'Channels'] as const) {
          await showView(page, view);
          await expect(phoneVoice.getByRole('list')).toHaveCount(0);
        }
        await showView(page, 'Voice');
        await expect(items).toHaveCount(4);
        await expect(phoneVoice.locator('.voice-more')).toBeHidden();
        for (const name of [long.name, manager.name, short.name, viewer.name]) {
          expect((await boxOf(chip(page, name).locator('.who'))).width, `${name}'s name has room`).toBeGreaterThan(1);
        }

        const avatar = longChip.locator('.avatar');
        await expect(avatar).toHaveAttribute('data-initial', 'W');
        await longChip.scrollIntoViewIfNeeded();

        const clearIcon = async (selector: string, state: string) => {
          const where = `the roster at ${size} shows the ${state} icon`;
          const iconBox = await boxOf(longChip.locator(selector));
          const avatarBox = await boxOf(avatar);
          const right = avatarBox.x + avatarBox.width;
          expect(iconBox.x, `${where}: clear of the initial`).toBeGreaterThanOrEqual(avatarBox.x + avatarBox.width * 0.75);
          expect(iconBox.x, `${where}: at the avatar edge`).toBeLessThan(right);
          expect(iconBox.x + iconBox.width, `${where}: extends past the avatar edge`).toBeGreaterThan(right);
          inside(iconBox, await boxOf(longChip), where);
          inside(iconBox, await boxOf(list), where);
          await uncovered(avatar, `${where}: the initial is uncovered`);
          await expectFits(page, where);
        };

        try {
          if (capped) {
            await lobby.evaluate((el) => { el.classList.remove('view-voice'); });
            await expect(list).toHaveClass(/\bcapped\b/);
            await expect(items).toHaveCount(3);
            await expect(phoneVoice.getByRole('button', { name: '+1 more', exact: true })).toBeVisible();
            await expect(longChip.locator('.who')).toHaveCSS('clip-path', 'inset(50%)');
            await longChip.scrollIntoViewIfNeeded();
          }
          const speaking = longChip.locator('.face .state.speaking svg');
          await expect(speaking).toBeHidden();
          const before = await boxOf(longChip);
          await setSignal(true);
          await clearIcon('.face .state.speaking svg', 'speaking');
          await expectSameBox(longChip, before, `the ${size} chip during speech`);
          await setSignal(false);
          await expect(speaking).toBeHidden({ timeout: 15_000 });
          await expectSameBox(longChip, before, `the ${size} chip after speech`);
          for (const [press, undo, word] of [['Mute', 'Unmute', 'muted'], ['Deafen', 'Undeafen', 'deafened']] as const) {
            await voice(sharer.page).getByRole('button', { name: press, exact: true }).click();
            await clearIcon(`.face .voice-silence.${word} svg`, word);
            await expectSameBox(longChip, before, `the ${size} chip while ${word}`);
            await expect(longChip.getByRole('img', { name: word === 'muted' ? 'Muted' : 'Deafened' })).toHaveCount(1);
            await expect(longChip).toHaveAccessibleName(`${long.name}, ${word}, sharing their screen`);
            await voice(sharer.page).getByRole('button', { name: undo, exact: true }).click();
            await expect(longChip.locator(`.face .voice-silence.${word}`)).toHaveCount(0, { timeout: 15_000 });
          }
        } finally {
          if (capped) await lobby.evaluate((el) => { el.classList.add('view-voice'); });
        }
      });
    } finally {
      for (const person of people.reverse()) await person.close();
    }
  });

  test('P2202 a late member name moves no control after joining at 360×740 phone', async ({ browser }) => {
    if (vw === undefined) throw new Error('no voice world');
    // With content-sized chips (before #2512), the fallback fitted beside
    // Alice but this name pushed the chip onto a second row, 40.375 px.
    const member = await vw.addMember('W'.repeat(14));
    const held = holdMemberList(vw);
    const people: Someone[] = [];
    try {
      const other = await enter(browser, vw, member);
      people.push(other);
      await joinVoice(other, 'Join voice');
      const phone = await enter(browser, vw, vw.alice, {
        context: phones[1][1],
        before: held.before,
      });
      people.push(phone);
      await joinVoice(phone, 'Join voice');

      const { page } = phone;
      const roster = page.getByRole('region', { name: 'Voice', exact: true }).getByRole('list', { name: '2 in voice' });
      const names = roster.getByRole('listitem').locator('.who');
      await expect(names).toHaveText([vw.alice.name, `Member ${String(member.id)}`], { timeout: 30_000 });
      const labels = ['Hold to talk', ...controls];
      const before = await boxesOf(page, labels);

      held.release();
      await expect(names).toHaveText([vw.alice.name, member.name], { timeout: 30_000 });
      const after = await boxesOf(page, labels);
      for (const label of labels) {
        const initial = before[label];
        const resolved = after[label];
        if (initial == null || resolved == null) throw new Error(`${label} has no box before or after the name arrives`);
        for (const [i, value] of initial.entries()) {
          expect(Math.abs(value - (resolved[i] ?? Number.NaN)), `${label} box[${String(i)}] after the name arrives`).toBeLessThanOrEqual(0.5);
        }
      }

      await test.step('the clipped name is available to a screen reader and opens on focus or tap', async () => {
        const label = { name: member.name, exact: true };
        const chip = roster.getByRole('listitem').filter({ has: page.getByRole('button', label) });
        const name = chip.getByRole('button', label);
        const fullName = chip.locator('.voice-full-name');
        await expect(name).toHaveAccessibleName(member.name);
        expect(await name.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true);
        await expect(fullName).toBeHidden();
        await name.focus();
        await expect(fullName).toBeVisible();
        // Drawn from data-name, so the name is in the chip's text once.
        await expect(fullName).toHaveAttribute('data-name', member.name);
        await page.keyboard.press('Escape');
        await expect(fullName).toBeHidden();
        await chip.locator('.avatar').tap();
        await expect(fullName).toBeVisible();
      });
    } finally {
      held.release();
      for (const person of people.reverse()) await person.close();
    }
  });

  for (const { name, who, context, ...rest } of layouts) {
    test(`${who === 'viewer' ? 'P2210' : 'P2202'} the controls do not move after joining at ${name}`, async ({ browser }) => {
      if (vw === undefined) throw new Error('no voice world');
      // A new joiner each time, so lingering presence cannot list them as
      // already in voice on another device.
      const [me] = await vw.members(1);
      if (me === undefined) throw new Error('no member');
      if (who === 'manager') expect((await vw.api(vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(me.id)}`, { manages: true })).status).toBe(204);
      // Create the crowd before the joiner loads the channel's member list.
      // The joiner's lower id still puts their chip first.
      const crowd: Member[] = [];
      if (who === 'crowd') {
        for (const n of 'names' in rest ? rest.names : ['Abcdef', 'Ghijkl']) {
          // Eight characters each unless the case says otherwise, and not a name of an earlier case.
          crowd.push(await vw.addMember(`${n}${String(++crowds).padStart(2, '0')}`));
        }
      }
      const crowdNames = crowd.map(({ name }) => name);
      const others: Someone[] = [];
      const person = await enter(browser, vw, me, { context, ...('mode' in rest ? { mode: rest.mode } : {}) });
      try {
        const { page } = person;
        await showView(page, 'Voice');
        const voice = page.getByRole('region', { name: 'Voice', exact: true });
        const rosterNames = voice.getByRole('list', { name: / in voice$/ }).getByRole('listitem').locator('.who');
        const join = voice.getByRole('button', { name: who === 'viewer' ? 'Watch only' : 'Join voice' });
        await expect(join).toBeEnabled({ timeout: 30_000 });
        if (who !== 'crowd') {
          // The room is empty: the roster is not drawn before this page joins.
          await expect(voice.getByRole('heading', { name: / in voice$/ })).toHaveCount(0, { timeout: 40_000 });
        }
        if (who === 'viewer') {
          const other = await enter(browser, vw, me, { context: { viewport: { width: 1440, height: 900 } } });
          others.push(other);
          await joinVoice(other, 'Join voice');
          await expect(voice).toContainText('You are in voice on another device.', { timeout: 30_000 });
        } else if (who === 'crowd') {
          for (const m of crowd) {
            const other = await enter(browser, vw, m, { context: { viewport: { width: 1440, height: 900 } } });
            others.push(other);
            await joinVoice(other, 'Join voice');
          }
          // Presence and member names arrive separately. Two chips can still
          // show fallback names or include someone from a previous case.
          await expect(rosterNames).toHaveText(crowdNames, { timeout: 30_000 });
        }
        // Watch from inside the page, so the first frame with the controls is
        // read in the same task that added them.
        const labels = who === 'viewer' ? viewerControls : controls;
        await page.evaluate((labels) => {
          const w = window as unknown as { __strip: JoinSample[] };
          w.__strip = [];
          const read = () => {
            const row = document.querySelector('section[aria-label="Voice"] .voice-controls');
            const buttons = Array.from(row?.querySelectorAll('button') ?? []);
            const boxes: Boxes = {};
            for (const l of labels) {
              const el = buttons.find((b) => b.getAttribute('aria-label') === l || b.textContent.trim() === l);
              const r = el === undefined || getComputedStyle(el).visibility !== 'visible' ? undefined : el.getBoundingClientRect();
              boxes[l] = r === undefined ? null : [r.left, r.top, r.width, r.height];
            }
            return boxes;
          };
          let started: number | undefined;
          const note = () => {
            const boxes = read();
            if (started === undefined && boxes['Leave voice'] == null) return;
            const now = performance.now();
            started ??= now;
            const first = w.__strip[0];
            const changed = first !== undefined && labels.some((label) => {
              const want = first.boxes[label];
              const got = boxes[label];
              return want == null || got == null || got.some((v, i) => Math.abs(v - (want[i] ?? Number.NaN)) > 0.5);
            });
            const above = changed && !w.__strip.some((s) => s.above !== undefined) ? document.querySelector('.voice-bar')?.outerHTML ?? 'no voice bar' : undefined;
            w.__strip.push({ t: now - started, mark: document.querySelector('.voice-roster .state, .in-voice-people li.sending, .in-voice-people li.speaking') !== null, boxes, ...(above === undefined ? {} : { above }) });
          };
          new MutationObserver(note).observe(document.body, { subtree: true, childList: true, attributes: true, characterData: true });
          setInterval(note, 50);
        }, [...labels]);
        await join.click();
        await expect(voice.getByRole('button', { name: 'Leave voice' })).toBeVisible({ timeout: 30_000 });
        if (who === 'crowd') {
          // Keep sampling through the presence frame that replaces the hidden
          // reservation with the joiner's real roster chip, even under load.
          await expect(rosterNames).toHaveText([me.name, ...crowdNames], { timeout: 30_000 });
        }
        if (who === 'viewer') {
          await expect(voice.locator('.voice-phase')).toHaveText(`Connected · #${vw.channel}`, { timeout: 30_000 });
          await expect(voice.locator('.voice-sub')).toContainText('Watching beside your voice on another device.');
        }
        await page.waitForFunction(() => ((window as unknown as { __strip: JoinSample[] }).__strip.at(-1)?.t ?? 0) >= 3_000);
        const samples = await page.evaluate(() => (window as unknown as { __strip: JoinSample[] }).__strip);
        const first = samples[0];
        if (first === undefined) throw new Error('the controls never appeared');
        // In the open microphone the viewer's own sending mark must have shown,
        // or the case proves nothing about it.
        if ('mode' in rest) expect(samples.some((s) => s.mark), 'the viewer\'s sending or speaking mark never showed').toBe(true);
        for (const label of labels) {
          const want = first.boxes[label];
          if (want === null || want === undefined) throw new Error(`${label} was not there in the first frame`);
          for (const s of samples) {
            const got = s.boxes[label];
            const above = s.above === undefined ? '' : `\n${s.above}`;
            if (got === null || got === undefined) throw new Error(`${label} vanished at ${String(Math.round(s.t))} ms${above}`);
            for (const [i, v] of got.entries()) {
              expect(Math.abs(v - (want[i] ?? Number.NaN)), `${label} box[${String(i)}] at ${String(Math.round(s.t))} ms (${JSON.stringify(first.boxes[label])} to ${JSON.stringify(got)})${above}`).toBeLessThanOrEqual(0.5);
            }
          }
        }
      } finally {
        await person.close();
        for (const o of others) await o.close();
      }
    });
  }
});

// The boxes of the controls named, as [left, top, width, height], or null where
// one is not there.
type Boxes = Record<string, readonly number[] | null>;

// holdMemberList keeps the channel's member list from a page (enter's before)
// until release: the names in it, and who manages the channel. Voice presence
// and LiveKit stay live.
function holdMemberList(vw: VoiceWorld): { readonly before: (page: Page) => Promise<void>; readonly release: () => void } {
  let resolve: () => void = () => undefined;
  const ready = new Promise<void>((done) => { resolve = done; });
  let released = false;
  return {
    before: async (page) => {
      // The HTTP list, and its duplicate on the channel events socket.
      await page.route(`${vw.origin}/v1/channels/${vw.channel}/members*`, async (route) => {
        await ready;
        await route.continue();
      });
      await page.routeWebSocket(/\/v1\/events\/ws(?:\?|$)/, (socket) => {
        socket.connectToServer().onMessage((message) => {
          if (released || parseEventFrame(message)?.kind !== 'members') socket.send(message);
        });
      });
    },
    release: () => { released = true; resolve(); },
  };
}

async function boxesOf(page: Page, labels: readonly string[]): Promise<Boxes> {
  const out: Boxes = {};
  for (const label of labels) {
    const box = await page.getByRole('region', { name: 'Voice', exact: true }).getByRole('button', { name: label, exact: true }).boundingBox();
    out[label] = box === null ? null : [box.x, box.y, box.width, box.height];
  }
  return out;
}

// sampleEvery reads the boxes every 50 ms until stop is called, and says each
// box that moved from the first reading by more than half a pixel. The first
// moved sample also keeps the DOM above the controls: a later reading can miss
// the row that appeared and went again (issue #2512).
function sampleEvery(page: Page, labels: readonly string[]) {
  const samples: { t: number; boxes: Boxes; above?: string }[] = [];
  const state = { running: true };
  const t0 = Date.now();
  const loop = (async () => {
    while (state.running) {
      // A page closed under it ends the watching, not the test's own verdict.
      try {
        const boxes = await boxesOf(page, labels);
        const first = samples[0];
        const changed = first !== undefined && labels.some((label) => {
          const want = first.boxes[label];
          const got = boxes[label];
          return want == null || got == null || got.some((v, i) => Math.abs(v - (want[i] ?? Number.NaN)) > 0.5);
        });
        const above = changed && !samples.some((s) => s.above !== undefined)
          ? await page.evaluate(() => document.querySelector('.voice-bar')?.outerHTML ?? 'no voice bar')
          : undefined;
        samples.push({ t: Date.now() - t0, boxes, ...(above === undefined ? {} : { above }) });
        await page.waitForTimeout(50);
      } catch { break; }
    }
  })();
  return {
    stop: async (): Promise<string[]> => {
      state.running = false;
      await loop;
      const first = samples[0];
      if (first === undefined) throw new Error('no sample was taken');
      const moved: string[] = [];
      for (const label of labels) {
        const want = first.boxes[label];
        if (want === null || want === undefined) throw new Error(`${label} was not there at the start`);
        for (const s of samples) {
          const got = s.boxes[label];
          const above = s.above === undefined ? '' : `\n${s.above}`;
          if (got === null || got === undefined) { moved.push(`${label} vanished at ${String(s.t)} ms${above}`); break; }
          if (got.some((v, i) => Math.abs(v - (want[i] ?? Number.NaN)) > 0.5)) { moved.push(`${label} at ${String(s.t)} ms: ${JSON.stringify(want)} to ${JSON.stringify(got)}${above}`); break; }
        }
      }
      return moved;
    },
  };
}

const hold = [
  { name: '320×640 phone', context: phoneSizes[0][1] },
  { name: '390×844 phone', context: phones[0][1] },
  { name: '360×740 phone', context: phones[1][1] },
] as const;

test.describe('the roster chips', { tag: '@voice' }, () => {
  let vw: VoiceWorld | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the roster suite needs Docker for the pinned LiveKit image');
      info.skip(true, 'Docker is not available; the roster suite needs it');
      return;
    }
    vw = await startVoiceWorld(loadWorld());
  });

  test.afterAll(() => { vw?.stop(); });

  for (const { name, context } of hold) {
    test(`P2211 Hold to talk does not move while held by a channel manager at ${name}`, async ({ browser }) => {
      if (vw === undefined) throw new Error('no voice world');
      const [me] = await vw.members(1);
      if (me === undefined) throw new Error('no member');
      expect((await vw.api(vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(me.id)}`, { manages: true })).status).toBe(204);
      const person = await enter(browser, vw, me, { context });
      try {
        const { page } = person;
        await joinVoice(person, 'Join voice');
        const voice = page.getByRole('region', { name: 'Voice', exact: true });
        const talk = voice.getByRole('button', { name: 'Hold to talk' });
        await expect(talk).toBeVisible({ timeout: 30_000 });
        const chip = voiceRosterItem(voice.getByRole('list', { name: / in voice$/ }), me.name);
        await expect(chip).toBeVisible();
        await page.waitForTimeout(1_000);
        const sampler = sampleEvery(page, ['Hold to talk', 'Share quality', 'Voice options', 'Leave voice']);
        await page.waitForTimeout(300);
        const at = await talk.boundingBox();
        if (at === null) throw new Error('Hold to talk has no box');
        await page.mouse.move(at.x + at.width / 2, at.y + at.height / 2);
        await page.mouse.down();
        // Its own chip says it is sending, and that is the change under test.
        await expect(chip).toContainText(/\((sending|speaking)\)/, { timeout: 10_000 });
        await page.waitForTimeout(1_500);
        await page.mouse.up();
        await expect(chip).not.toContainText(/\((sending|speaking)\)/, { timeout: 10_000 });
        await page.waitForTimeout(500);
        expect(await sampler.stop()).toEqual([]);
      } finally {
        await person.close();
      }
    });
  }

  // The sending icon stays beside its avatar in a chip with a long name (the
  // mark was once anchored to the chip's bottom), and a tap on it is a tap on
  // the chip: it opens the person's menu (#2832).
  test('P2211 the sending icon stays beside the avatar of a long name and takes no tap from the chip at 390×844', async ({ browser }) => {
    if (vw === undefined) throw new Error('no voice world');
    const me = await vw.addMember(`Alexandria Wellington ${String(++crowds)}`);
    expect((await vw.api(vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(me.id)}`, { manages: true })).status).toBe(204);
    const person = await enter(browser, vw, me, { context: phones[0][1], mode: 'unchosen' });
    try {
      const { page } = person;
      await joinVoice(person, 'Join voice');
      const voice = page.getByRole('region', { name: 'Voice', exact: true });
      const chip = voiceRosterItem(voice.getByRole('list', { name: / in voice$/ }), me.name);
      await expect(chip.locator('.state svg')).toBeVisible({ timeout: 15_000 });
      const got = await chip.evaluate((chipEl) => {
        const icon = chipEl.querySelector('.state svg')?.getBoundingClientRect();
        const face = chipEl.querySelector('.avatar')?.getBoundingClientRect();
        const name = chipEl.querySelector('.who');
        if (icon === undefined || face === undefined || name === null) return null;
        return {
          icon: { left: icon.left, top: icon.top, bottom: icon.bottom, x: icon.x + icon.width / 2, y: icon.y + icon.height / 2 },
          face: { right: face.right, width: face.width, top: face.top, bottom: face.bottom },
          clipped: name.scrollWidth > name.clientWidth,
        };
      });
      if (got === null) throw new Error('no mark, avatar or name');
      expect(got.clipped, 'the name should be longer than its chip').toBe(true);
      expect(got.icon.left, 'the icon clears the initial').toBeGreaterThanOrEqual(got.face.right - got.face.width / 4);
      expect(got.icon.left, 'the icon starts at the avatar edge').toBeLessThan(got.face.right);
      expect(got.icon.top, 'the icon starts within the avatar’s row').toBeGreaterThanOrEqual(got.face.top - 0.5);
      expect(got.icon.bottom, 'the icon ends within the avatar’s row').toBeLessThanOrEqual(got.face.bottom + 0.5);
      await page.touchscreen.tap(got.icon.x, got.icon.y);
      await expect(voice.getByRole('group', { name: `${me.name} in voice`, exact: true }).getByRole('button', { name: `Remove ${me.name} from voice`, exact: true })).toBeVisible();
    } finally {
      await person.close();
    }
  });

  for (const [size, context] of [phoneSizes[2], phoneSizes[1], phoneSizes[0]]) {
    test(`P2211 a fourth person joining and leaving moves no control at ${size} phone`, async ({ browser }) => {
      if (vw === undefined) throw new Error('no voice world');
      const [me] = await vw.members(1);
      if (me === undefined) throw new Error('no member');
      const person = await enter(browser, vw, me, { context });
      const others: Someone[] = [];
      try {
        const { page } = person;
        // Names that each fill a row of content-sized chips, even at 430 px:
        // before #2512 a fourth person added a row and moved every control.
        // The Voice view's two columns of fixed rows hold four people in two.
        for (const n of ['Aaaaaaaaaa Wellington', 'Bbbbbbbbbb Wellington']) {
          const m = await vw.addMember(`${n}${String(++crowds).padStart(2, '0')}`);
          const other = await enter(browser, vw, m, { context: { viewport: { width: 1440, height: 900 } } });
          others.push(other);
          await joinVoice(other, 'Join voice');
        }
        await joinVoice(person, 'Join voice');
        const voice = page.getByRole('region', { name: 'Voice', exact: true });
        const roster = voice.getByRole('list', { name: / in voice$/ });
        const names = [me.name, ...others.map((o) => o.member.name)];
        const rosterNames = roster.getByRole('listitem').locator('.who');
        await expect(rosterNames).toHaveText(names, { timeout: 30_000 });
        await page.waitForTimeout(1_000);
        const sampler = sampleEvery(page, ['Hold to talk', ...controls]);
        const m = await vw.addMember(`Cccccccccc Wellington${String(++crowds).padStart(2, '0')}`);
        const fourth = await enter(browser, vw, m, { context: { viewport: { width: 1440, height: 900 } } });
        others.push(fourth);
        await joinVoice(fourth, 'Join voice');
        await expect(rosterNames).toHaveText([...names, m.name], { timeout: 30_000 });
        await page.waitForTimeout(1_000);
        await leaveVoice(fourth);
        await expect(rosterNames).toHaveText(names, { timeout: 30_000 });
        await page.waitForTimeout(1_000);
        expect(await sampler.stop()).toEqual([]);
      } finally {
        await person.close();
        for (const o of others) await o.close();
      }
    });
  }

  // Issue #2832: a channel manager's phone, whose member list, and with it
  // their standing and the others' names, arrives after voice has connected.
  // Then people join up to four and one leaves. No control moves. Everybody
  // in the room can be removed from their own menu, opened by a 44 px target,
  // where Remove from voice is apart from the person's own controls and a
  // second tap in its place is Cancel; the menu moves nothing either.
  for (const [size, context] of phoneSizes.slice(0, 3)) {
    test(`P2832 a channel manager's late standing, joins and leaves move no control, and everybody can be removed at ${size} phone`, async ({ browser }) => {
      test.setTimeout(120_000);
      if (vw === undefined) throw new Error('no voice world');
      const [me] = await vw.members(1);
      if (me === undefined) throw new Error('no member');
      expect((await vw.api(vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(me.id)}`, { manages: true })).status).toBe(204);
      const held = holdMemberList(vw);
      const others: Someone[] = [];
      const arrive = async (name: string) => {
        if (vw === undefined) throw new Error('no voice world');
        const other = await enter(browser, vw, await vw.addMember(`${name} ${String(++crowds).padStart(2, '0')}`), { context: { viewport: { width: 1440, height: 900 } } });
        others.push(other);
        await joinVoice(other, 'Join voice');
        return other;
      };
      let person: Someone | undefined;
      try {
        const first = await arrive('Bartholomew Wellington');
        person = await enter(browser, vw, me, { context, before: held.before });
        const { page } = person;
        await joinVoice(person, 'Join voice');
        const voice = page.getByRole('region', { name: 'Voice', exact: true });
        const roster = voice.getByRole('list', { name: / in voice$/ });
        const names = roster.getByRole('listitem').locator('.who');
        await expect(names).toHaveText([me.name, `Member ${String(first.member.id)}`], { timeout: 30_000 });
        await page.waitForTimeout(1_000);
        const labels = ['Hold to talk', 'Open mic', 'Mute', 'Deafen', ...controls];
        const late = sampleEvery(page, labels);
        await page.waitForTimeout(200);
        held.release();
        await expect(names).toHaveText([me.name, first.member.name], { timeout: 30_000 });
        await page.waitForTimeout(500);
        expect(await late.stop(), 'the late standing and name').toEqual([]);
        // The standing is in: what it offers is there.
        await expect(voice.getByText('Tap a person for options', { exact: true })).toBeVisible();

        const joins = sampleEvery(page, labels);
        await arrive('Jo');
        const third = await arrive('Christopher Montgomery');
        await expect(names).toHaveText([me.name, ...others.map((o) => o.member.name)], { timeout: 30_000 });
        await page.waitForTimeout(500);
        await leaveVoice(third);
        await expect(names).toHaveCount(3, { timeout: 30_000 });
        await joinVoice(third, 'Join voice');
        await expect(names).toHaveCount(4, { timeout: 30_000 });
        expect(await joins.stop(), 'people joining and leaving').toEqual([]);

        const before = await boxesOf(page, labels);
        for (const { name } of [me, ...others.map((o) => o.member)]) {
          const chip = voiceRosterItem(roster, name);
          // A finger's size, and a tap near each edge of it is the chip's.
          // (A box starts between two pixels, so 1 px inside the edge.)
          expect((await chip.boundingBox())?.height, `${name}'s chip is a finger's size`).toBeGreaterThanOrEqual(43.5);
          expect(await chip.evaluate((li) => {
            const box = li.getBoundingClientRect();
            const x = box.x + box.width / 2;
            const y = box.y + box.height / 2;
            return [[0, -21], [0, 21], [-21, 0], [21, 0]].map(([dx = 0, dy = 0]) => li.contains(document.elementFromPoint(x + dx, y + dy)));
          }), `${name}'s chip takes a tap near its edges`).toEqual([true, true, true, true]);
          await chip.tap();
          const menu = voice.getByRole('group', { name: `${name} in voice`, exact: true });
          const remove = menu.getByRole('button', { name: `Remove ${name} from voice`, exact: true });
          await expect(menu).toContainText(name);
          const box = await remove.boundingBox();
          const sheet = await menu.boundingBox();
          const nav = await page.getByRole('navigation', { name: 'Main navigation' }).boundingBox();
          if (box === null || sheet === null || nav === null) throw new Error('no box for the menu, its button or the navigation');
          expect(Math.min(box.width, box.height), `Remove ${name} from voice is a finger's size`).toBeGreaterThanOrEqual(43.5);
          expect(sheet.y + sheet.height, 'the menu is above the navigation').toBeLessThanOrEqual(nav.y + 0.5);
          const mute = menu.getByRole('button', { name: `Mute ${name} for you`, exact: true });
          if (name === me.name) await expect(mute).toHaveCount(0);
          else {
            const own = await mute.boundingBox();
            if (own === null) throw new Error('no box for Mute for me');
            expect(own.height, 'Mute for me is a finger\'s size').toBeGreaterThanOrEqual(43.5);
            expect(box.y - own.y - own.height, 'Remove from voice is apart from Mute for me').toBeGreaterThanOrEqual(16);
          }
          await expectFits(page, `${name}'s menu`);
          // The question, and a second tap where the first was: Cancel.
          await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2);
          await expect(voice.getByRole('group', { name: 'Confirm moderation' })).toContainText(`Remove ${name} from voice in #${vw.channel} now.`);
          expect(await boxesOf(page, labels), `the controls under ${name}'s menu`).toEqual(before);
          await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2);
          await expect(menu).toHaveCount(0);
          await expect(chip.locator('.who')).toBeFocused();
          await expect(names).toHaveCount(4);
        }

        // By keyboard: the person goes, the rest stay, and the answer is said.
        const target = voiceRosterItem(roster, first.member.name).locator('.who');
        await target.focus();
        await page.keyboard.press('Enter');
        await expect(target).toHaveAttribute('aria-expanded', 'true');
        await page.keyboard.press('Escape');
        await expect(target).toBeFocused();
        await expect(target).toHaveAttribute('aria-expanded', 'false');
        await page.keyboard.press('Enter');
        await voice.getByRole('button', { name: `Remove ${first.member.name} from voice`, exact: true }).press('Enter');
        const question = voice.getByRole('group', { name: 'Confirm moderation' });
        await expect(question.getByRole('button', { name: 'Cancel' })).toBeFocused();
        await question.getByRole('button', { name: 'Remove from voice', exact: true }).press('Enter');
        await expect(first.page.getByRole('region', { name: 'Voice', exact: true })).toContainText('You were removed from voice', { timeout: 30_000 });
        await expect(question.getByRole('status')).toHaveText('Removed or already absent/removed.');
        await expect(names).toHaveCount(3, { timeout: 30_000 });
        await question.getByRole('button', { name: 'Close' }).click();
        await expect(names.first()).toBeFocused();
        expect(await boxesOf(page, labels), 'the controls after a removal').toEqual(before);
      } finally {
        held.release();
        if (person !== undefined) await person.close();
        for (const o of others) await o.close();
      }
    });
  }

  // Issue #2512: four people on a 360 px phone, and the fourth, in the second
  // row, starts and stops sharing. LIVE coming and going changes no row (it
  // pushed the chip beside it onto a third), and the sharer's clipped name
  // keeps its keyboard focus and its open popover throughout. The share's
  // stage opens above the dock and moves the whole dock, so the controls are
  // measured from the roster's top, and the roster's height with them.
  // For a channel manager (issue #2832) the same at every width; their names
  // open a menu, so there is no popover to keep.
  for (const { who, size, context } of [
    { who: 'member', size: phoneSizes[1][0], context: phoneSizes[1][1] },
    ...phoneSizes.slice(0, 3).map(([size, context]) => ({ who: 'manager', size, context }) as const),
  ] as const) test(`${who === 'member' ? 'P2512' : 'P2832 for a channel manager'} LIVE coming and going moves no control and keeps the name's focus at ${size} phone`, async ({ browser }) => {
    if (vw === undefined) throw new Error('no voice world');
    const [me] = await vw.members(1);
    if (me === undefined) throw new Error('no member');
    const manages = who === 'manager';
    if (manages) expect((await vw.api(vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(me.id)}`, { manages: true })).status).toBe(204);
    const person = await enter(browser, vw, me, { context });
    const others: Someone[] = [];
    try {
      const { page } = person;
      const names: string[] = [];
      // The last one shares. Before #2832 a manager's chip with a name of this
      // length and Remove from voice filled a row at 360 and 390 px, and LIVE
      // wrapped it; at 320 px every such chip had two rows already.
      for (const n of manages ? ['Bartholomew Wellington', 'Christopher Wellington', 'Abby'] : ['Abigail', 'Bartholomew Wellington', 'Christopher Wellington']) {
        const m = await vw.addMember(`${n} ${String(++crowds).padStart(2, '0')}`);
        names.push(m.name);
        const other = await enter(browser, vw, m, { context: { viewport: { width: 1440, height: 900 } } });
        others.push(other);
        await joinVoice(other, 'Join voice');
      }
      const sharer = others[2];
      const sharerName = names[2];
      if (sharer === undefined || sharerName === undefined) throw new Error('no sharer');
      await joinVoice(person, 'Join voice');
      const voice = page.getByRole('region', { name: 'Voice', exact: true });
      const roster = voice.getByRole('list', { name: '4 in voice' });
      await expect(roster.getByRole('listitem').locator('.who')).toHaveText([me.name, ...names], { timeout: 30_000 });
      const chip = voiceRosterItem(roster, sharerName);
      const name = chip.locator('.who');
      const fullName = chip.locator('.voice-full-name');
      const live = chip.getByText('LIVE', { exact: true });
      await expect(name).toBeVisible({ timeout: 15_000 });
      await page.waitForTimeout(1_000);

      await name.focus();
      if (!manages) await expect(fullName).toBeVisible();
      // Every frame, in the page: the roster's height and each control's
      // place below the roster's top, against the first frame. A jump that
      // lasts one frame fails as one that stays does.
      const handles = [
        await roster.elementHandle(),
        await voice.getByRole('button', { name: 'Hold to talk', exact: true }).elementHandle(),
        await voice.getByRole('button', { name: 'Leave voice', exact: true }).elementHandle(),
      ];
      await page.evaluate(([ul, ...controls]) => {
        const watch: FrameWatch = {};
        (window as unknown as { conchFrameWatch?: FrameWatch }).conchFrameWatch = watch;
        const read = (): number[] => {
          if (ul?.isConnected !== true) return [Number.NaN];
          const top = ul.getBoundingClientRect();
          return [top.height, ...controls.map((el) => (el?.isConnected === true ? el.getBoundingClientRect().top - top.top : Number.NaN))];
        };
        const first = read();
        watch.moved = [];
        watch.running = true;
        const frame = (t: number) => {
          if (watch.running !== true) return;
          const now = read();
          if (now.length !== first.length || now.some((v, i) => !(Math.abs(v - (first[i] ?? Number.NaN)) <= 0.5))) {
            if ((watch.moved?.length ?? 0) < 5) watch.moved?.push(`at ${String(Math.round(t))} ms: ${JSON.stringify(first)} to ${JSON.stringify(now)}`);
          }
          requestAnimationFrame(frame);
        };
        requestAnimationFrame(frame);
      }, handles);
      const moved = () => page.evaluate(() => (window as unknown as { conchFrameWatch?: FrameWatch }).conchFrameWatch?.moved ?? ['no watch']);
      const stillOpen = async (when: string) => {
        if (manages) return;
        await expect(name, `${when}: the name keeps focus`).toBeFocused();
        await expect(fullName, `${when}: the popover stays open`).toBeVisible();
        expect(await name.evaluate((el) => el.isConnected && el.nextElementSibling?.matches(':popover-open') === true), `${when}: the same name and popover`).toBe(true);
      };
      await name.evaluate((el) => { el.dataset['before'] = 'share'; });
      const sharerVoice = sharer.page.getByRole('region', { name: 'Voice', exact: true });
      await sharerVoice.getByRole('button', { name: 'Share screen' }).click();
      await expect(live).toBeVisible({ timeout: 15_000 });
      await page.waitForTimeout(1_000);
      await stillOpen('with LIVE');
      await sharerVoice.getByRole('button', { name: 'Stop sharing' }).click();
      await expect(live).toHaveCount(0, { timeout: 15_000 });
      await page.waitForTimeout(1_000);
      await stillOpen('after LIVE');
      // The element is the one focused before the share began, not a new one.
      await expect(name).toHaveAttribute('data-before', 'share');
      expect(await moved(), 'the roster height and the controls below it, every frame').toEqual([]);
      if (manages) {
        await expect(name, 'the name keeps focus').toBeFocused();
        await expect(name).toHaveAccessibleName(sharerName);
      }
      await page.evaluate(() => { const watch = (window as unknown as { conchFrameWatch?: FrameWatch }).conchFrameWatch; if (watch !== undefined) watch.running = false; });
    } finally {
      await person.close();
      for (const o of others) await o.close();
    }
  });
});

// FrameWatch is the page's own record of a watch run in
// requestAnimationFrame (issue #2512): whether it runs and what moved.
interface FrameWatch { moved?: string[]; running?: boolean }
