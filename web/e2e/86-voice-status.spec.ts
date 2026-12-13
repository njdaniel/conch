// The voice strip's status copy (issue #2198, UI-talk-3 to talk-7, UI-stream-5
// and UI-stream-6): one phrase for what others hear, on one line at the three
// sizes the design is held to; no amber microphone chip; the stopped-sharing
// notice where the stage was, and gone after a few seconds; and a phone's
// watch stage that shows the channel and names the watched stream once (#2710).
// Explicit mute and deafen mark the local roster chip (issue #2607) and
// observers' chips and call tiles (issue #2614).
// Against the pinned LiveKit of voice-world.ts: without Docker it fails when
// CI is set and is skipped otherwise.
import type { Locator, Page } from '@playwright/test';
import { chooseMicrophone, drawDesktopStrip, expect, showView, test } from './fixtures';
import { enter, joinVoice, leaveVoice, type Someone } from './people';
import { syntheticMicrophone } from './synthetic-mic';
import { dockerAvailable, startVoiceWorld, type VoiceWorld } from './voice-world';

const voice = (page: Page) => page.getByRole('region', { name: 'Voice' });
const sizes = [
  ['desktop 1440×900', 1440, 900, true],
  ['desktop 1215×900', 1215, 900, true],
  ['phone 390×844', 390, 844, false],
] as const;

// oneLine is whether the element's text is drawn on one line: its box is not
// taller than a line of its own text.
async function oneLine(locator: Locator): Promise<{ readonly height: number; readonly line: number }> {
  return locator.evaluate((el) => {
    const style = getComputedStyle(el);
    const line = style.lineHeight.endsWith('px') ? parseFloat(style.lineHeight) : parseFloat(style.fontSize) * 1.4;
    return { height: el.getBoundingClientRect().height, line };
  });
}

test.describe('the voice strip status', () => {
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the voice status suite needs Docker for the pinned LiveKit image');
      info.skip(true, 'Docker is not available; the voice status suite needs it');
      return;
    }
    const { loadWorld } = await import('./world');
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
  });

  test.afterAll(() => {
    stopWorld?.();
  });

  test('@voice Bob and Carol see Alice mute, unmute, deafen and undeafen', async ({ browser }) => {
    test.setTimeout(120_000);
    const joined: Someone[] = [];
    try {
      for (const member of [vw.alice, vw.bob, vw.carol]) {
        const person = await enter(browser, vw, member, { context: { viewport: { width: 1440, height: 900 } } });
        joined.push(person);
        await joinVoice(person, 'Join voice');
      }
      const [alice, bob, carol] = joined;
      if (alice === undefined || bob === undefined || carol === undefined) throw new Error('all three members must join voice');
      const strip = voice(alice.page);
      const chips = [bob, carol].map((observer) => voice(observer.page).getByRole('list', { name: '3 in voice' }).getByRole('listitem').filter({ has: observer.page.getByText('alice', { exact: true }) }));
      await Promise.all(chips.map((chip) => expect(chip).toBeVisible()));
      await voice(bob.page).getByRole('button', { name: 'Camera', exact: true }).click();
      await voice(carol.page).getByRole('button', { name: 'Show video (1)', exact: true }).click();
      const tiles = [bob, carol].map((observer) => observer.page.getByRole('region', { name: 'Video call' })
        .locator('.call-tile').filter({ has: observer.page.locator('.call-person-name').filter({ hasText: /^alice$/ }) }));
      await Promise.all(tiles.map((tile) => expect(tile).toBeVisible()));
      await chooseMicrophone(strip, 'open', 'click');
      await Promise.all(chips.map((chip) => expect(chip.locator('.state')).toBeVisible({ timeout: 15_000 })));

      const badges = [...chips, ...tiles];
      const see = (label: string) => Promise.all(badges.map((place) => expect(place.getByRole('img', { name: label })).toBeVisible({ timeout: 1000 })));
      for (const [on, off, label] of [['Mute', 'Unmute', 'Muted'], ['Deafen', 'Undeafen', 'Deafened']] as const) {
        await strip.getByRole('button', { name: on, exact: true }).click();
        await see(label);
        await Promise.all(chips.map(async (chip) => {
          await expect(chip.locator('.state')).toHaveCount(0);
          await expect(chip).not.toHaveClass(/\bspeaking\b/);
        }));
        await Promise.all(tiles.map((tile) => expect(tile).not.toHaveClass(/\bspeaking\b/)));
        await strip.getByRole('button', { name: off, exact: true }).click();
        await Promise.all(badges.map((place) => expect(place.getByRole('img', { name: label })).toHaveCount(0, { timeout: 1000 })));
      }

      await strip.getByRole('button', { name: 'Mute', exact: true }).click();
      await see('Muted');
      await leaveVoice(alice);
      await Promise.all(tiles.map((tile) => expect(tile).toHaveCount(0)));
      // A new SID can take a poll to appear. Wait for Alice's republication,
      // then hold both observers to the same deadline for rendering it.
      await Promise.all([
        alice.page.waitForResponse((res) => res.request().method() === 'PUT' &&
          new URL(res.url()).pathname.endsWith('/voice/presence-state') && res.status() === 204, { timeout: 30_000 }),
        joinVoice(alice, 'Join voice'),
      ]);
      await expect(strip.getByRole('button', { name: 'Unmute', exact: true })).toBeVisible();
      await see('Muted');
    } finally {
      await Promise.all(joined.map((person) => person.close()));
    }
  });

  for (const [name, width, height, desktop] of sizes) {
    test(`P2198 ${name}: the status is one phrase on one line, with no microphone chip`, async ({ browser }) => {
      let p: Someone | undefined;
      try {
        // A silent microphone of its own: Chromium's fake tone is above the open
        // microphone's level and would race the gate (Open mic: sending).
        p = await enter(browser, vw, vw.alice, { context: { viewport: { width, height }, hasTouch: !desktop }, before: async (page) => { await page.addInitScript(syntheticMicrophone, { on: false }); } });
        const page = p.page;
        if (desktop) await drawDesktopStrip(page);
        await joinVoice(p, 'Join voice');
        const strip = voice(page);
        await showView(page, 'Voice');
        await chooseMicrophone(strip, 'push to talk', desktop ? 'click' : 'tap');
        const phrase = strip.locator('.voice-tx');
        await expect(phrase).toHaveText('Push to talk: not sending');
        await expect(strip.getByText('Microphone in use')).toHaveCount(0);
        const chip = strip.getByRole('list', { name: '1 in voice' }).getByRole('listitem');
        await expect(chip).toBeVisible();
        const chipBox = await chip.boundingBox();
        if (chipBox === null) throw new Error('the roster chip has no box');
        const idle = await oneLine(phrase);
        expect(idle.height, `${name}: the idle phrase is ${String(idle.height)} px high, one line is ${String(idle.line)} px`).toBeLessThanOrEqual(idle.line + 1);
        // Muted, the longest of the phrases, is one line too.
        // Its name is Unmute once pressed, so it is found by the pair.
        const mute = strip.getByRole('button', { name: /^(Mute|Unmute)$/ });
        if (desktop) await mute.click();
        else await mute.tap();
        await expect(phrase).toHaveText('Muted: not sending');
        await expect(chip).toHaveAccessibleName('alice, muted');
        await expect(chip.getByRole('img', { name: 'Muted' })).toBeVisible();
        await expect(chip.locator('.state')).toHaveCount(0);
        expect(await chip.boundingBox()).toMatchObject({ width: chipBox.width, height: chipBox.height });
        const muted = await oneLine(phrase);
        expect(muted.height, `${name}: the muted phrase is ${String(muted.height)} px high, one line is ${String(muted.line)} px`).toBeLessThanOrEqual(muted.line + 1);
        if (desktop) await mute.click();
        else await mute.tap();
        const deafen = strip.getByRole('button', { name: /^(Deafen|Undeafen)$/ });
        if (desktop) await deafen.click();
        else await deafen.tap();
        await expect(chip).toHaveAccessibleName('alice, deafened');
        await expect(chip.getByRole('img', { name: 'Deafened' })).toBeVisible();
        await expect(chip.locator('.state')).toHaveCount(0);
        expect(await chip.boundingBox()).toMatchObject({ width: chipBox.width, height: chipBox.height });
        if (desktop) await deafen.click();
        else await deafen.tap();
        await expect(chip.getByRole('img')).toHaveCount(0);
        // The open microphone says its own mode.
        await chooseMicrophone(strip, 'open', desktop ? 'click' : 'tap');
        await expect(phrase).toHaveText('Open mic: not sending');
        // The talk key and sharing notes are behind the info button, which
        // opens and closes them; the page's hold on the microphone is said in
        // Voice options.
        await chooseMicrophone(strip, 'push to talk', desktop ? 'click' : 'tap');
        const about = strip.getByRole('button', { name: 'About talking and sharing' });
        const helpLabel = about.getByText('About talking', { exact: true });
        if (desktop) {
          await expect(helpLabel).toBeVisible();
          const buttonBox = await about.boundingBox();
          const labelBox = await helpLabel.boundingBox();
          if (buttonBox === null || labelBox === null) throw new Error('the help button and its label must have boxes');
          expect(labelBox.x).toBeGreaterThanOrEqual(buttonBox.x);
          expect(labelBox.x + labelBox.width).toBeLessThanOrEqual(buttonBox.x + buttonBox.width);
        } else {
          await expect(helpLabel).toBeHidden();
          await expect(about.locator('.voice-help-icon')).toBeVisible();
        }
        await expect(about).toHaveAttribute('aria-expanded', 'false');
        await expect(strip.locator('.share-line')).toHaveCount(0);
        if (desktop) await about.click();
        else await about.tap();
        await expect(about).toHaveAttribute('aria-expanded', 'true');
        await expect(strip.locator('.share-line')).toBeVisible();
        // The talk key is named on a keyboard's screen, and not on a touch one (F18).
        if (desktop) await expect(strip.getByRole('button', { name: 'Hold to talk' })).toHaveAttribute('title', /^Talk key: /);
        else await expect(strip.getByRole('button', { name: 'Hold to talk' })).not.toHaveAttribute('title', /Talk key/);
        // Said with Voice options open, where it is visible.
        const options = strip.getByRole('button', { name: 'Voice options' });
        if (desktop) await options.click();
        else await options.tap();
        await expect(page.locator('#voice-options')).toBeVisible();
        await expect(page.locator('#voice-options').getByText('This page is using your microphone.')).toBeVisible();
      } finally {
        await p?.close();
      }
    });
  }

  // alice shares and bob watches; alice stops, and bob sees the notice in the
  // stage's place, which goes by itself.
  test('P2198 the share-ended notice is where the stage was, and goes away', async ({ browser }) => {
    test.setTimeout(120_000);
    let a: Someone | undefined;
    let b: Someone | undefined;
    try {
      a = await enter(browser, vw, vw.alice, { context: { viewport: { width: 1440, height: 900 } } });
      b = await enter(browser, vw, vw.bob, { context: { viewport: { width: 1440, height: 900 } } });
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Join voice');
      await voice(a.page).getByRole('button', { name: 'Share screen' }).click();
      await expect(voice(a.page)).toContainText('You are sharing your screen with sound.', { timeout: 30_000 });
      await b.page.locator('.call-share').filter({ hasText: 'alice · LIVE' }).getByRole('button', { name: 'Watch stream' }).click({ timeout: 30_000 });
      await expect(b.page.getByRole('region', { name: 'Shared screen' })).toContainText('alice · LIVE');
      await voice(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      const notice = b.page.locator('.stage').getByRole('status').filter({ hasText: 'alice stopped sharing.' });
      await expect(notice).toBeVisible({ timeout: 20_000 });
      // Not in the strip, and not small grey text after the help line.
      await expect(voice(b.page)).not.toContainText('alice stopped sharing.');
      await expect(b.page.locator('.stage')).toContainText('alice stopped sharing.');
      // The sharer never reads "You stopped sharing." as this notice.
      await expect(b.page.locator('.stage')).not.toContainText('You stopped sharing.');
      await expect(notice).toHaveCount(0, { timeout: 15_000 });
    } finally {
      await a?.close();
      await b?.close();
    }
  });

  // On a phone with one share the player says who is being watched. The
  // title row shows the channel's name whole and the player starts below it.
  test('P2198 P2710 one watched share on a phone starts directly below the call header', async ({ browser }) => {
    test.setTimeout(120_000);
    let a: Someone | undefined;
    let b: Someone | undefined;
    try {
      a = await enter(browser, vw, vw.alice, { context: { viewport: { width: 1440, height: 900 } } });
      b = await enter(browser, vw, vw.bob, { context: { viewport: { width: 390, height: 844 }, hasTouch: true } });
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Join voice');
      await voice(a.page).getByRole('button', { name: 'Share screen' }).click();
      await expect(voice(a.page)).toContainText('You are sharing your screen with sound.', { timeout: 30_000 });
      await showView(b.page, 'Voice');
      await b.page.locator('.call-share').filter({ hasText: 'alice · LIVE' }).getByRole('button', { name: 'Watch stream' }).tap({ timeout: 30_000 });
      const call = b.page.getByRole('region', { name: 'Video call' });
      const player = call.getByRole('region', { name: 'Shared screen' });
      await expect(player.getByText('Watching', { exact: true })).toBeVisible();
      await expect(call.getByRole('combobox')).toHaveCount(0);
      await expect(call.getByText("Watching alice's screen", { exact: true })).toHaveCount(0);
      const { space, gap } = await call.evaluate((el) => {
        el.scrollTop = 0;
        const head = el.querySelector('.call-head');
        const grid = el.querySelector('.call-grid');
        if (head === null || grid === null) throw new Error('missing call header or grid');
        return {
          space: grid.getBoundingClientRect().top - head.getBoundingClientRect().bottom,
          gap: parseFloat(getComputedStyle(el).rowGap),
        };
      });
      expect(Math.abs(space - gap), 'only the layout gap separates the player and the call header').toBeLessThanOrEqual(1);
      // The channel is in the title row, whole.
      const channel = call.locator('.call-channel');
      await expect(channel).toContainText(`#${b.channel}`);
      const clipped = await call.locator('.call-context').evaluate((el) => el.scrollWidth > el.clientWidth + 1);
      expect(clipped, 'the channel name is cut short').toBe(false);

      await call.getByRole('button', { name: 'Compact' }).tap();
      await expect(player.getByText('alice', { exact: true })).toBeInViewport({ ratio: 1 });
    } finally {
      await a?.close();
      await b?.close();
    }
  });

  test('P2710 a long publisher name leaves the stream switcher in view at 360 px', async ({ browser }) => {
    test.setTimeout(120_000);
    const joined: Someone[] = [];
    try {
      const publisher = await vw.addMember('Alexandria Montgomery-Wellington from the accessibility testing team');
      const a = await enter(browser, vw, publisher);
      joined.push(a);
      const b = await enter(browser, vw, vw.carol);
      joined.push(b);
      const viewer = await enter(browser, vw, vw.bob, { context: { viewport: { width: 360, height: 844 }, hasTouch: true } });
      joined.push(viewer);
      for (const person of joined) await joinVoice(person, 'Join voice');
      for (const sharer of [a, b]) {
        await voice(sharer.page).getByRole('button', { name: 'Share screen' }).click();
        await expect(voice(sharer.page)).toContainText('You are sharing your screen with sound.', { timeout: 30_000 });
      }

      const call = viewer.page.getByRole('region', { name: 'Video call' });
      const tile = call.getByRole('region', { name: `${publisher.name}'s stream` });
      await tile.getByRole('button', { name: 'Watch stream' }).tap({ timeout: 30_000 });
      const watching = `Watching ${publisher.name}'s screen`;
      const switcher = call.getByRole('combobox', { name: watching });
      await expect(switcher.getByRole('option')).toHaveCount(2);
      await call.evaluate((el) => { el.scrollTop = 0; });
      await expect(switcher).toBeInViewport({ ratio: 1 });
      const label = call.getByText(watching, { exact: true });
      expect(await label.evaluate((el) => el.scrollWidth > el.clientWidth), 'the label truncates on the phone').toBe(true);
      const labelBox = await label.boundingBox();
      const selectBox = await switcher.boundingBox();
      if (labelBox === null || selectBox === null) throw new Error('the stream label and select must have boxes');
      expect(selectBox.x).toBeGreaterThanOrEqual(labelBox.x + labelBox.width);
      expect(selectBox.x + selectBox.width).toBeLessThanOrEqual(360);
    } finally {
      await Promise.all(joined.map((person) => person.close()));
    }
  });

  // Round 2 (codex review of #2201): on a 390 px phone the deafened sentence
  // and the send phrase together are wider than the strip. The sentence wraps;
  // the short phrase stays whole, inside the strip.
  test('P2198 deafened on a phone: the send phrase is fully visible and nothing overflows', async ({ browser }) => {
    let p: Someone | undefined;
    try {
      p = await enter(browser, vw, vw.alice, { context: { viewport: { width: 390, height: 844 }, hasTouch: true } });
      const page = p.page;
      await joinVoice(p, 'Join voice');
      const strip = voice(page);
      await showView(page, 'Voice');
      await strip.getByRole('button', { name: 'Deafen', exact: true }).tap();
      const phrase = strip.locator('.voice-tx-phrase');
      await expect(phrase).toHaveText('Muted: not sending');
      await expect(strip.locator('.voice-tx-note')).toContainText('Deafened (you hear no one, and you are muted).');
      const inside = async () => {
        const b = await phrase.boundingBox();
        const s = await strip.locator('.voice-state').boundingBox();
        if (b === null || s === null) throw new Error('no box');
        return { b, s };
      };
      await expect(async () => {
        const { b, s } = await inside();
        expect(b.x, 'the phrase starts inside the strip').toBeGreaterThanOrEqual(s.x - 0.5);
        expect(b.x + b.width, `the phrase ends at ${String(b.x + b.width)}, the strip's text column at ${String(s.x + s.width)}`).toBeLessThanOrEqual(s.x + s.width + 0.5);
        expect(b.x + b.width, 'the phrase is inside the window').toBeLessThanOrEqual(390);
      }).toPass({ timeout: 5000 });
      // The phrase itself is one line: its own nowrap, whatever the sentence before it does.
      const lines = await phrase.evaluate((el) => {
        const style = getComputedStyle(el);
        const line = style.lineHeight.endsWith('px') ? parseFloat(style.lineHeight) : parseFloat(style.fontSize) * 1.4;
        return { height: el.getBoundingClientRect().height, line, rects: el.getClientRects().length };
      });
      expect(lines.rects, 'the phrase is drawn in one box').toBe(1);
      expect(lines.height, `the phrase is ${String(lines.height)} px high, one line is ${String(lines.line)} px`).toBeLessThanOrEqual(lines.line * 1.2);
      const overflow = await page.evaluate(() => ({ page: document.documentElement.scrollWidth - window.innerWidth, state: (() => { const el = document.querySelector('.voice-state'); return el === null ? 0 : el.scrollWidth - el.clientWidth; })() }));
      expect(overflow.page, 'the page scrolls sideways').toBeLessThanOrEqual(0);
      expect(overflow.state, 'the status column is clipped').toBeLessThanOrEqual(1);
    } finally {
      await p?.close();
    }
  });

  // In a compact call the notes behind About talking and sharing show when it
  // is open (aria-expanded true must mean they are there).
  test('P2198 in a compact call, About talking and sharing shows its notes', async ({ browser }) => {
    test.setTimeout(120_000);
    let a: Someone | undefined;
    let b: Someone | undefined;
    try {
      a = await enter(browser, vw, vw.alice, { context: { viewport: { width: 1440, height: 900 } } });
      b = await enter(browser, vw, vw.bob, { context: { viewport: { width: 1440, height: 900 } } });
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Join voice');
      await voice(a.page).getByRole('button', { name: 'Share screen' }).click();
      await expect(voice(a.page)).toContainText('You are sharing your screen with sound.', { timeout: 30_000 });
      await b.page.locator('.call-share').filter({ hasText: 'alice · LIVE' }).getByRole('button', { name: 'Watch stream' }).click({ timeout: 30_000 });
      await expect(b.page.getByRole('region', { name: 'Shared screen' })).toContainText('alice · LIVE');
      await b.page.getByRole('region', { name: 'Video call' }).getByRole('button', { name: 'Compact', exact: true }).click();
      await expect(b.page.getByRole('region', { name: 'Video call' })).toHaveClass(/compact/);
      const about = voice(b.page).getByRole('button', { name: 'About talking and sharing' });
      await expect(voice(b.page).locator('.voice-notes .talk-key-note')).toHaveCount(0);
      await about.click();
      await expect(about).toHaveAttribute('aria-expanded', 'true');
      await expect(voice(b.page).locator('.voice-notes .talk-key-note')).toBeVisible();
      await expect(voice(b.page).locator('.voice-notes .share-line')).toBeVisible();
    } finally {
      await a?.close();
      await b?.close();
    }
  });

  // On a phone under Chat, once the last watched share ends, the notice alone
  // must not put the share layout over the conversation: its header (and its
  // Search) stays whole for the five seconds.
  test('P2198 a phone in Chat keeps the conversation header whole while the share-ended notice shows', async ({ browser }) => {
    test.setTimeout(120_000);
    let a: Someone | undefined;
    let b: Someone | undefined;
    try {
      a = await enter(browser, vw, vw.alice, { context: { viewport: { width: 1440, height: 900 } } });
      b = await enter(browser, vw, vw.bob, { context: { viewport: { width: 390, height: 844 }, hasTouch: true } });
      const phone = b.page;
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Join voice');
      await voice(a.page).getByRole('button', { name: 'Share screen' }).click();
      await expect(voice(a.page)).toContainText('You are sharing your screen with sound.', { timeout: 30_000 });
      await showView(b.page, 'Voice');
      await b.page.locator('.call-share').filter({ hasText: 'alice · LIVE' }).getByRole('button', { name: 'Watch stream' }).tap({ timeout: 30_000 });
      await expect(b.page.getByRole('region', { name: 'Shared screen' })).toContainText('alice · LIVE');
      await showView(b.page, 'Chat');
      await voice(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      const notice = voice(b.page).getByRole('status').filter({ hasText: 'alice stopped sharing.' });
      await expect(notice).toBeVisible({ timeout: 20_000 });
      const head = b.page.locator('.conversation-body > .conv-head');
      await expect(async () => {
        const box = await head.boundingBox();
        expect(box?.height ?? 0, 'the conversation header is clipped to a pixel').toBeGreaterThan(20);
        const search = phone.locator('#channel-search-open');
        const sb = await search.boundingBox();
        expect(sb?.height ?? 0, 'the header\'s button is clipped').toBeGreaterThan(20);
      }).toPass({ timeout: 4000 });
      await expect(notice).toHaveCount(0, { timeout: 15_000 });
    } finally {
      await a?.close();
      await b?.close();
    }
  });

  // Round 3: a phone's browser cannot share a screen, and has no talk key, so
  // there is nothing for About talking and sharing to open: no button.
  test('P2198 a touch phone that cannot share has no About talking and sharing, and names no key', async ({ browser }) => {
    let p: Someone | undefined;
    try {
      p = await enter(browser, vw, vw.alice, {
        context: { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true },
        before: async (page) => {
          await page.addInitScript(() => {
            Reflect.deleteProperty(navigator.mediaDevices, 'getDisplayMedia');
            Reflect.deleteProperty(MediaDevices.prototype, 'getDisplayMedia');
          });
        },
      });
      const page = p.page;
      await joinVoice(p, 'Join voice');
      await showView(page, 'Voice');
      const strip = voice(page);
      await chooseMicrophone(strip, 'push to talk', 'tap');
      await expect(strip.getByRole('button', { name: 'Hold to talk' })).toBeVisible();
      await expect(strip.getByRole('button', { name: 'Share screen' })).toHaveCount(0);
      await expect(strip.getByRole('button', { name: 'About talking and sharing' })).toHaveCount(0);
      await expect(strip.getByRole('button', { name: 'Hold to talk' })).not.toHaveAttribute('title', /Talk key/);
    } finally {
      await p?.close();
    }
  });
});
