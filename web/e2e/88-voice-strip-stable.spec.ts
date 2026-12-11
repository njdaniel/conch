// A roster chip's size does not depend on its badge (issue #2211): on a phone a
// manager's own chip, which also carries Remove from voice, wrapped onto a
// second line when "sending" or "speaking" showed, and every control below it
// moved 24.8 px, Hold to talk under the finger while it was held. A fourth
// person joining or leaving moved them by the roster's gap.
//
// The voice strip's controls must not move after joining (issue #2202): on a
// phone a row appeared above them a moment after Join voice and pushed them
// down by about 44 px. From the first in-voice frame the boxes of Share
// quality, Voice options and Leave voice stay put.
// Watching beside your voice on another device keeps the whole row in place
// while the connection confirms the viewer's listen-only grant (issue #2210).
import type { BrowserContextOptions, Locator, Page } from '@playwright/test';
import { drawDesktopStrip, expect, expectFits, phones, showView, test } from './fixtures';
import { enter, joinVoice, leaveVoice, type Someone } from './people';
import { syntheticMicrophone } from './synthetic-mic';
import { dockerAvailable, startVoiceWorld, type VoiceWorld } from './voice-world';
import { loadWorld } from './world';

// who: a plain member alone in the room; a manager alone, whose chip also
// carries Remove from voice (44 px tall on a phone); a member joining a room
// where two people with long names are already in voice, so that their own
// chip wraps to a second row; or a viewer beside their own voice on another page.
const layouts = [
  { name: '1440×900 browser', who: 'member', context: { viewport: { width: 1440, height: 900 } } },
  { name: '1215×900 browser', who: 'member', context: { viewport: { width: 1215, height: 900 } } },
  { name: '390×844 phone', who: 'member', context: phones[0][1] },
  { name: '390×844 phone, a channel manager', who: 'manager', context: phones[0][1] },
  { name: '360×740 phone, a channel manager', who: 'manager', context: phones[1][1] },
  { name: '1440×900 browser, a channel manager', who: 'manager', context: { viewport: { width: 1440, height: 900 } } },
  // Open microphone: the chip's sending badge shows about 333 ms after the join.
  { name: '390×844 phone, a channel manager in the open microphone', who: 'manager', mode: 'unchosen', context: phones[0][1] },
  { name: '360×740 phone, a channel manager in the open microphone', who: 'manager', mode: 'unchosen', context: phones[1][1] },
  { name: '390×844 phone, a member in the open microphone', who: 'member', mode: 'unchosen', context: phones[0][1] },
  { name: '1440×900 browser, a channel manager in the open microphone', who: 'manager', mode: 'unchosen', context: { viewport: { width: 1440, height: 900 } } },
  { name: '390×844 phone, joining two people already in voice', who: 'crowd', context: phones[0][1] },
  { name: '360×740 phone, joining two people already in voice', who: 'crowd', context: phones[1][1] },
  // The joiner has the lowest id, so the real chip sorts first; the names
  // differ in width, so a held chip in another slot wraps the row differently.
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
  // as words. Four in voice, so a phone's roster is capped; in its Voice view
  // every chip shows, and under Chat (as in a narrow desktop window) three
  // show as avatars with the badge on the avatar. Both speakers share a
  // screen: Jo, whose short name puts LIVE nearest the word, and a long name.
  // The desktop listener manages the channel, so every chip carries Remove
  // from voice, and is 1000 px wide, where the sidebar is 13rem (and tall
  // enough that the strip, under two shares, is on screen). No word
  // covers anything, and nothing moves as words come and go.
  test('P2692 listeners can see speech and mute without covering the avatar or moving the controls', async ({ browser }) => {
    test.setTimeout(150_000);
    if (vw === undefined) throw new Error('no voice world');
    const people: Someone[] = [];
    const voice = (page: Page) => page.getByRole('region', { name: 'Voice' });
    const sidebar = (page: Page) => page.getByRole('navigation', { name: 'Channels' })
      .getByRole('list', { name: `In voice in #${vw?.channel ?? ''}` });
    const chip = (page: Page, name: string) => voice(page).getByRole('list', { name: / in voice$/ }).getByRole('listitem')
      .filter({ has: page.locator('.who').and(page.getByText(name, { exact: true })) });
    type Box = { x: number; y: number; width: number; height: number };
    const boxOf = async (element: Locator): Promise<Box> => {
      await expect(element).toBeVisible({ timeout: 15_000 });
      const box = await element.boundingBox();
      if (box === null) throw new Error('expected a visible box');
      return box;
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
      expect(box.x, `${description}: left`).toBeGreaterThanOrEqual(outer.x - 0.5);
      expect(box.x + box.width, `${description}: right`).toBeLessThanOrEqual(outer.x + outer.width + 0.5);
      expect(box.y, `${description}: top`).toBeGreaterThanOrEqual(outer.y - 0.5);
      expect(box.y + box.height, `${description}: bottom`).toBeLessThanOrEqual(outer.y + outer.height + 0.5);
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
      const phone = await enter(browser, vw, vw.bob, { context: phones[0][1] });
      people.push(phone);
      const [manager] = await vw.members(1);
      if (manager === undefined) throw new Error('no member');
      expect((await vw.api(vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(manager.id)}`, { manages: true })).status).toBe(204);
      const desktop = await enter(browser, vw, manager, { context: { viewport: { width: 1000, height: 1000 } } });
      people.push(desktop);
      await drawDesktopStrip(desktop.page);
      // Wide enough to wrap in the sidebar.
      const long = await vw.addMember('W'.repeat(32));
      const short = await vw.addMember('Jo');
      const talking = { mode: 'unchosen', before: async (page: Page) => { await page.addInitScript(syntheticMicrophone); } } as const;
      const sharer = await enter(browser, vw, long, talking);
      people.push(sharer);
      const jo = await enter(browser, vw, short, talking);
      people.push(jo);
      for (const person of people) await joinVoice(person, 'Join voice');
      for (const speaker of [sharer, jo]) await voice(speaker.page).getByRole('button', { name: 'Share screen' }).click();
      await showView(phone.page, 'Voice');
      const listeners = [phone, desktop];
      const speakers = [long.name, short.name];
      // Both shares have reached every surface measured before the baseline.
      for (const listener of listeners) {
        await expect(voice(listener.page).getByRole('list', { name: '4 in voice' })).toBeVisible({ timeout: 15_000 });
        for (const name of speakers) await expect(chip(listener.page, name).locator('.live-badge')).toBeVisible({ timeout: 15_000 });
      }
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
      const quietRows = new Map<string, Box>();
      for (const name of speakers) quietRows.set(name, await inList(row(desktop.page, name, false)));
      const quietListBox = await listSize();
      const sameIn = (current: Box, before: Box, description: string) => {
        for (const edge of ['x', 'y', 'width', 'height'] as const) {
          expect(Math.abs(current[edge] - before[edge]), `${description} ${edge}`).toBeLessThanOrEqual(0.5);
        }
      };
      const quiet: { listener: Someone; name: string; box: Box }[] = [];
      for (const listener of listeners) {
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

      // The 13rem sidebar says it in the row's name and rings the dot, and
      // moves nothing: the name keeps its room, LIVE is uncovered.
      await showView(phone.page, 'Channels');
      for (const listener of listeners) {
        for (const name of speakers) {
          const where = `${listener.member.name}'s sidebar row for ${name} speaking`;
          const speaking = row(listener.page, name, true);
          await expect(speaking).toBeVisible({ timeout: 15_000 });
          await uncovered(speaking.locator('.live-badge'), `${where}: LIVE`);
          await uncovered(speaking.locator('.live-name > :first-child'), `${where}: the name`);
          expect((await boxOf(speaking.locator('.live-name > :first-child'))).width, `${where}: the name has room`).toBeGreaterThan(10);
          if (listener === desktop) sameIn(await inList(speaking), quietRows.get(name) ?? { x: 0, y: 0, width: 0, height: 0 }, where);
        }
      }
      sameIn(await listSize(), quietListBox, 'sidebar list during speech');
      await showView(phone.page, 'Voice');
      await setSignal(false);
      for (const name of speakers) await expect(chip(phone.page, name).locator('.flag', { hasText: 'speaking' })).toHaveCount(0, { timeout: 15_000 });
      for (const name of speakers) await expect(row(desktop.page, name, false)).toBeVisible({ timeout: 15_000 });
      sameIn(await listSize(), quietListBox, 'sidebar list after speech');

      const phoneChip = chip(phone.page, short.name);
      const beforeMute = await boxOf(talk);
      const beforeMuteChip = await boxOf(phoneChip);
      for (const [press, word, image] of [['Deafen', 'deafened', 'Deafened'], ['Mute', 'muted', 'Muted']] as const) {
        await voice(jo.page).getByRole('button', { name: press, exact: true }).click();
        for (const listener of listeners) {
          const rosterChip = chip(listener.page, short.name);
          const where = `${listener.member.name} sees Jo ${word}`;
          const flag = rosterChip.getByRole('img', { name: image });
          await expect(flag).toHaveText(word, { timeout: 15_000 });
          await clear(rosterChip, flag, where);
          await uncovered(rosterChip.locator('.avatar'), `${where}: the initial is clear`);
          await expect(rosterChip.locator('.face .voice-silence')).toBeHidden();
        }
        await expectSameBox(talk, beforeMute, `Hold to talk while Jo is ${word}`);
        await expectSameBox(phoneChip, beforeMuteChip, `Jo's chip while ${word}`);
        await voice(jo.page).getByRole('button', { name: press === 'Mute' ? 'Unmute' : 'Undeafen', exact: true }).click();
        await expect(phoneChip.locator('.flag', { hasText: word })).toHaveCount(0, { timeout: 15_000 });
      }
      await expectSameBox(talk, beforeMute, 'Hold to talk after unmute');
      await expectSameBox(phoneChip, beforeMuteChip, 'roster chip after unmute');

      // A capped roster is avatars, as the desktop app's narrow window draws
      // it under Chat (its native panel has no strip; the browser's phone
      // shows the roster only in the Voice view, which gives the chips their
      // names back). Drawn here by taking the Voice view's class off the
      // phone's lobby: three chips, the long-named sharer's among them, and a
      // mute is its badge on the avatar, whole inside the chip; the word is
      // still read out.
      await voice(sharer.page).getByRole('button', { name: 'Mute', exact: true }).click();
      const list = voice(phone.page).getByRole('list', { name: '4 in voice' });
      await expect(list).toHaveClass(/capped/);
      await phone.page.evaluate(() => { document.querySelector('.lobby.phone')?.classList.remove('view-voice'); });
      const capped = chip(phone.page, long.name);
      const badge = capped.locator('.face .voice-silence');
      await expect(badge).toBeVisible({ timeout: 15_000 });
      const badgeBox = await boxOf(badge);
      const cappedBox = await boxOf(capped);
      expect(badgeBox.x + badgeBox.width, 'the capped badge is whole').toBeLessThanOrEqual(cappedBox.x + cappedBox.width + 0.5);
      expect(badgeBox.y + badgeBox.height, 'the capped badge is whole').toBeLessThanOrEqual(cappedBox.y + cappedBox.height + 0.5);
      await expect(capped.getByRole('img', { name: 'Muted' })).toHaveCount(1);
      await expect(capped).toHaveAccessibleName(`${long.name}, muted, sharing their screen`);
      await expect(capped.locator('.who')).toHaveCSS('clip-path', 'inset(50%)');
    } finally {
      for (const person of people.reverse()) await person.close();
    }
  });

  for (const { name, who, context, ...rest } of layouts) {
    test(`${who === 'viewer' ? 'P2210' : 'P2202'} the controls do not move after joining at ${name}`, async ({ browser }) => {
      if (vw === undefined) throw new Error('no voice world');
      // Someone of their own each time, so nobody from an earlier case is
      // still listed in voice when they join.
      const [me] = await vw.members(1);
      if (me === undefined) throw new Error('no member');
      if (who === 'manager') expect((await vw.api(vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(me.id)}`, { manages: true })).status).toBe(204);
      const others: Someone[] = [];
      const person = await enter(browser, vw, me, { context, ...('mode' in rest ? { mode: rest.mode } : {}) });
      try {
        const { page } = person;
        await showView(page, 'Voice');
        const voice = page.getByRole('region', { name: 'Voice' });
        const join = voice.getByRole('button', { name: who === 'viewer' ? 'Watch only' : 'Join voice' });
        await expect(join).toBeEnabled({ timeout: 30_000 });
        if (who === 'viewer') {
          const other = await enter(browser, vw, me, { context: { viewport: { width: 1440, height: 900 } } });
          others.push(other);
          await joinVoice(other, 'Join voice');
          await expect(voice).toContainText('You are in voice on another device.', { timeout: 30_000 });
        } else if (who === 'crowd') {
          for (const n of 'names' in rest ? rest.names : ['Abcdef', 'Ghijkl']) {
            // Eight characters each unless the case says otherwise, and not a name of an earlier case.
            const m = await vw.addMember(`${n}${String(++crowds).padStart(2, '0')}`);
            const other = await enter(browser, vw, m, { context: { viewport: { width: 1440, height: 900 } } });
            others.push(other);
            await joinVoice(other, 'Join voice');
          }
          await expect(voice.getByRole('list', { name: / in voice$/ }).getByRole('listitem')).toHaveCount(2, { timeout: 30_000 });
        } else {
          // The room is empty: the roster is not drawn before this page joins.
          await expect(voice.getByRole('heading', { name: / in voice$/ })).toHaveCount(0, { timeout: 40_000 });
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
            w.__strip.push({ t: now - started, mark: document.querySelector('.voice-roster .state') !== null, boxes, ...(above === undefined ? {} : { above }) });
          };
          new MutationObserver(note).observe(document.body, { subtree: true, childList: true, attributes: true, characterData: true });
          setInterval(note, 50);
        }, [...labels]);
        await join.click();
        await expect(voice.getByRole('button', { name: 'Leave voice' })).toBeVisible({ timeout: 30_000 });
        if (who === 'viewer') {
          await expect(voice.locator('.voice-phase')).toHaveText(`Connected in #${vw.channel}`, { timeout: 30_000 });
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

async function boxesOf(page: Page, labels: readonly string[]): Promise<Boxes> {
  const out: Boxes = {};
  for (const label of labels) {
    const box = await page.getByRole('region', { name: 'Voice' }).getByRole('button', { name: label, exact: true }).boundingBox();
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
        const voice = page.getByRole('region', { name: 'Voice' });
        const talk = voice.getByRole('button', { name: 'Hold to talk' });
        await expect(talk).toBeVisible({ timeout: 30_000 });
        const roster = voice.getByRole('list', { name: / in voice$/ });
        await expect(roster).toContainText(me.name);
        await page.waitForTimeout(1_000);
        const sampler = sampleEvery(page, ['Hold to talk', 'Share quality', 'Voice options', 'Leave voice']);
        await page.waitForTimeout(300);
        const at = await talk.boundingBox();
        if (at === null) throw new Error('Hold to talk has no box');
        await page.mouse.move(at.x + at.width / 2, at.y + at.height / 2);
        await page.mouse.down();
        // Its own chip says it is sending, and that is the change under test.
        await expect(roster).toContainText(/\((sending|speaking)\)/, { timeout: 10_000 });
        await page.waitForTimeout(1_500);
        await page.mouse.up();
        await expect(roster).not.toContainText(/\((sending|speaking)\)/, { timeout: 10_000 });
        await page.waitForTimeout(500);
        expect(await sampler.stop()).toEqual([]);
      } finally {
        await person.close();
      }
    });
  }

  // The sending mark sits on its own avatar's corner however the chip wraps, and
  // never over Remove from voice (it was anchored to the chip's bottom).
  test('P2211 the sending mark stays on the avatar of a wrapped chip and covers no button at 390×844', async ({ browser }) => {
    if (vw === undefined) throw new Error('no voice world');
    const me = await vw.addMember(`Alexandria Wellington ${String(++crowds)}`);
    expect((await vw.api(vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(me.id)}`, { manages: true })).status).toBe(204);
    const person = await enter(browser, vw, me, { context: phones[0][1], mode: 'unchosen' });
    try {
      const { page } = person;
      await joinVoice(person, 'Join voice');
      const voice = page.getByRole('region', { name: 'Voice' });
      const chip = voice.getByRole('list', { name: / in voice$/ }).getByRole('listitem').first();
      const remove = chip.getByRole('button', { name: /^Remove .* from voice$/ });
      await expect(chip.locator('.state')).toHaveCount(1, { timeout: 15_000 });
      const read = () => page.evaluate(() => {
        const chipEl = document.querySelector('.voice-roster li');
        const dot = chipEl?.querySelector('.state')?.getBoundingClientRect();
        const face = chipEl?.querySelector('.avatar')?.getBoundingClientRect();
        const button = chipEl?.querySelector('button')?.getBoundingClientRect();
        if (dot === undefined || face === undefined || button === undefined) return null;
        const at = document.elementFromPoint(button.x + button.width / 2, button.y + button.height / 2);
        return { dot: [dot.left, dot.top, dot.right, dot.bottom], face: [face.left, face.top, face.right, face.bottom], onButton: at?.tagName === 'BUTTON', chipHeight: chipEl?.getBoundingClientRect().height ?? 0, radius: dot.width / 2 };
      });
      const got = await read();
      if (got === null) throw new Error('no mark, avatar or button');
      // The chip is the wrapped one: taller than a single line.
      expect(got.chipHeight, 'the name should wrap the chip').toBeGreaterThan(40);
      const [dl, dt, dr, db] = got.dot;
      const [fl, ft, fr, fb] = got.face;
      for (const [d, f, side] of [[dl, fl, 'left'], [dt, ft, 'top']] as const) expect(d, side).toBeGreaterThanOrEqual((f ?? 0) - got.radius - 0.5);
      for (const [d, f, side] of [[dr, fr, 'right'], [db, fb, 'bottom']] as const) expect(d, side).toBeLessThanOrEqual((f ?? 0) + got.radius + 0.5);
      expect(got.onButton, 'the mark must not take a press meant for Remove from voice').toBe(true);
      await expect(remove).toBeVisible();
    } finally {
      await person.close();
    }
  });

  for (const { name, context } of hold) {
    test(`P2211 a fourth person joining and leaving moves no control at ${name}`, async ({ browser }) => {
      if (vw === undefined) throw new Error('no voice world');
      const [me] = await vw.members(1);
      if (me === undefined) throw new Error('no member');
      const person = await enter(browser, vw, me, { context });
      const others: Someone[] = [];
      try {
        const { page } = person;
        // Names of seven characters, so that three chips already fill two rows
        // and a fourth takes a place in the second: only the roster's gap
        // could move anything.
        for (const n of ['Aaaaa', 'Bbbbb']) {
          const m = await vw.addMember(`${n}${String(++crowds).padStart(2, '0')}`);
          const other = await enter(browser, vw, m, { context: { viewport: { width: 1440, height: 900 } } });
          others.push(other);
          await joinVoice(other, 'Join voice');
        }
        await joinVoice(person, 'Join voice');
        const voice = page.getByRole('region', { name: 'Voice' });
        const roster = voice.getByRole('list', { name: / in voice$/ });
        await expect(roster.getByRole('listitem')).toHaveCount(3, { timeout: 30_000 });
        await page.waitForTimeout(1_000);
        const sampler = sampleEvery(page, ['Share quality', 'Voice options', 'Leave voice']);
        const m = await vw.addMember(`Ccccc${String(++crowds).padStart(2, '0')}`);
        const fourth = await enter(browser, vw, m, { context: { viewport: { width: 1440, height: 900 } } });
        others.push(fourth);
        await joinVoice(fourth, 'Join voice');
        await expect(roster.getByRole('listitem')).toHaveCount(4, { timeout: 30_000 });
        await page.waitForTimeout(1_000);
        await leaveVoice(fourth);
        await expect(roster.getByRole('listitem')).toHaveCount(3, { timeout: 30_000 });
        await page.waitForTimeout(1_000);
        expect(await sampler.stop()).toEqual([]);
      } finally {
        await person.close();
        for (const o of others) await o.close();
      }
    });
  }
});
