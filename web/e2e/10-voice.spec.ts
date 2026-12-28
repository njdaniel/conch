// Browser voice (issue #442). Two people in two browser contexts, each on
// Chromium's fake microphone (a steady tone; see playwright.config.ts), against
// a conchd of its own configured for a LiveKit server from the pinned image
// (voice-world.ts). Without Docker the voice tests fail when CI is set and are
// skipped otherwise.
//
// The first test needs no LiveKit: on the shared server, which has none, the
// page says voice is not set up and asks for no device.
import type { Browser, BrowserContextOptions, Locator, Page } from '@playwright/test';
import type { PostMessageRequestV2 } from '../src/schema/generated';
import { liveKitJoinFallbackLog, withoutJoinTokenInSocketRefusals } from './console-lines';
import { inVoiceList, occupantRow, rosterChip, notSendingText, sendingText, closeAll, channelButton, chooseMicrophone, conversation, credentialField, drawDesktopStrip, expect, expectFits, mainNav, messages, openChannel, phones, rememberPushToTalk, showView, signIn, statusLine, test } from './fixtures';
import { enter, expectClean as expectCleanPage, inbound, joinVoice, keepConnections, leaveVoice, type Someone } from './people';
import { dockerAvailable, startVoiceWorld, watchLiveKitJoin, watchPage, type Member, type VoiceWorld } from './voice-world';

// The longest the roster may take to stop saying "transmitting" after the
// first press since a join is released: see the test that uses it.
const firstPressBound = 200 + 1500 + 1000;

// The longest a viewer not in voice may wait to see someone arrive in, or
// leave, the roster (issue #633). It learns of either from conchd's presence
// poller (internal/server/voice_presence.go), and the worst case is a pass
// that began just before the change and so cannot see it, lasting as long as
// the LiveKit client allows a call (defaultTimeout in
// internal/server/livekit/client.go, 2 s); then the longest gap between
// passes (voicePassGapMax, 1.5 s); then the pass that sees the change, as
// long again. That is 5.5 s before the presence frame is sent. Doubled, it
// is 11 s, for a loaded machine, where the client's own disconnect, the
// frame and the render all queue behind the load: the 3 s this replaced
// failed at a load average of 15 to 20. The room sweep (every 30 s, one more
// 2 s call) can run just before the pass that sees the change, so the worst
// case unloaded is 7.5 s, and 11 s still leaves 3.5 s for load. Store reads
// inside a pass have no deadline of their own: the margin covers them too.
const rosterBound = 2 * (2000 + 1500 + 2000);

const voiceRegion = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });

test('P3-F9c voice is not set up on a server without LiveKit, and the page asks for no microphone', async ({ meet, world }) => {
  const { page } = await meet();
  await page.addInitScript(() => {
    const w = window as unknown as { deviceRequested: boolean };
    w.deviceRequested = false;
    const refuse = () => {
      w.deviceRequested = true;
      return Promise.reject(new Error('device requested'));
    };
    Object.defineProperty(navigator, 'mediaDevices', {
      value: { getUserMedia: refuse, enumerateDevices: refuse, getDisplayMedia: refuse },
      configurable: true,
    });
  });
  await signIn(page, world, world.tokens.browser, 'browser-test');
  const voice = voiceRegion(page);
  await expect(voice).toContainText('Voice is not set up on this server');
  await expect(voice.getByRole('button')).toHaveCount(0);
  expect(await page.evaluate(() => (window as unknown as { deviceRequested: boolean }).deviceRequested)).toBe(false);
});

// The audio bytes this page has received, from the peer connections the SDK
// made (people.ts keeps them from before the page's own scripts run).
const inboundAudioBytes = async (page: Page): Promise<number> => (await inbound(page)).audioBytes;

async function delta(page: Page, ms: number): Promise<number> {
  const before = await inboundAudioBytes(page);
  await new Promise((r) => setTimeout(r, ms));
  return (await inboundAudioBytes(page)) - before;
}

test.describe('with LiveKit', () => {
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('browser voice needs Docker for the pinned LiveKit image, and there is none');
      info.skip(true, 'Docker is not available; the browser voice suite needs it (it fails, rather than skips, when CI is set)');
      return;
    }
    const { loadWorld } = await import('./world');
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
  });
  test.afterAll(() => {
    stopWorld?.();
  });

  // before runs on the new page before it signs in, to watch it from the start.
  //
  // Most of these are of push to talk, so the browser has chosen it before it
  // joins (issue #1244: one that never chose joins in the open microphone,
  // which transmits on the fake microphone's tone, and the tests that count
  // what a held key reports start from silence). 'unchosen' is a fresh browser.
  function person(browser: Browser, who: 'alice' | 'bob' | 'carol' | Member, options?: BrowserContextOptions, before?: (page: Page) => void | Promise<void>, mode: 'push to talk' | 'unchosen' = 'push to talk') {
    return enter(browser, vw, typeof who === 'string' ? vw[who] : who, { mode, ...(options === undefined ? {} : { context: options }), ...(before === undefined ? {} : { before }) });
  }

  // No secret of the world, and no join token or room name the page was given,
  // in anything the page said or kept, and nothing the browser reports as wrong
  // that the person never sees: people.ts expectClean says what is checked.
  const expectClean = (p: Parameters<typeof expectCleanPage>[1]): Promise<void> => expectCleanPage(vw, p);

  // The join token conchd last gave a page, read by watchPage from conchd's
  // answers to that page and never from the world's secrets, which hold the
  // tokens LiveKit gave the page too (issue #1948). Read after settled().
  const conchdJoinToken = (p: { readonly watch: { readonly conchdTokens: readonly string[] } }): string | undefined => p.watch.conchdTokens.at(-1);
  // The tokens LiveKit gave a page, without the signed parts that come with a
  // token only the scan found (signal-tokens.ts), which end in a dot.
  const livekitTokens = (p: { readonly watch: { readonly livekitTokens: readonly string[] } }): string[] => p.watch.livekitTokens.filter((t) => !t.endsWith('.'));

  for (const { width, desktopStrip } of [{ width: 1440, desktopStrip: false }, { width: 1215, desktopStrip: true }]) {
    test(`P2691 the talk control stays in place while sending at ${String(width)}×900`, async ({ browser }) => {
      // A member of its own: a transmission by alice would be counted by the
      // audit test below.
      const a = await person(browser, await vw.addMember(`p2691-desktop-${String(width)}`), { viewport: { width, height: 900 } });
      try {
        const { page } = a;
        if (desktopStrip) await drawDesktopStrip(page);
        await joinVoice(a, 'Join voice');
        const voice = voiceRegion(page);
        const talk = voice.getByRole('button', { name: 'Hold to talk', exact: true });
        const key = talk.locator('kbd');
        const warning = voice.getByText('Focus this tab to use the talk key.', { exact: true });
        const dismiss = voice.getByRole('button', { name: 'Dismiss talk key warning' });
        await expect(talk).toBeInViewport({ ratio: 1 });
        await expect(key).toHaveText('`');
        await expect(key).toBeVisible();
        await expect(voice.locator('.voice-phase')).toHaveText(`Connected · #${vw.channel}`);
        await expect(warning).toBeInViewport({ ratio: 1 });
        await expect(dismiss).toBeInViewport({ ratio: 1 });
        const warningRow = await voice.locator('.talk-focus-warning').boundingBox();
        const dismissBox = await dismiss.boundingBox();
        if (warningRow === null || dismissBox === null) throw new Error('The warning and its dismiss button need boxes');
        expect(warningRow.height, 'the warning and dismiss button fit on one line').toBeLessThanOrEqual(dismissBox.height + 1);

        await talk.focus();
        const accent = await talk.evaluate((button) => getComputedStyle(button).borderTopColor);
        const idle = await talk.boundingBox();
        if (idle === null) throw new Error('The talk button has no box');
        await page.keyboard.down('Backquote');
        try {
          await expect(voice.locator('.voice-tx')).toHaveText('Sending', { timeout: 10_000 });
          await expect(talk.getByText('Talking', { exact: true })).toBeVisible();
          // Beside the channel list the one light is the ring in its rows
          // (#3365): Talking is the neutral pressed look, not the accent.
          await expect(talk).not.toHaveCSS('background-color', accent);
          await expect(key).toBeHidden();
          await expect(talk).toBeInViewport({ ratio: 1 });
          await expectFits(page, 'while sending');
          const sending = await talk.boundingBox();
          if (sending === null) throw new Error('The talk button has no box while sending');
          for (const edge of ['x', 'y', 'width', 'height'] as const) {
            expect(Math.abs(sending[edge] - idle[edge]), `talk button ${edge} while sending`).toBeLessThanOrEqual(0.5);
          }
        } finally {
          await page.keyboard.up('Backquote');
        }
        await expect(talk.getByText('Talking', { exact: true })).toBeHidden();
        await expect(key).toBeVisible();
        await dismiss.click();
        await expect(warning).toHaveCount(0);
        await expect(talk).toBeFocused();
      } finally {
        await a.close();
      }
    });
  }

  // At the default text size the warning is one line beside Dismiss; with a
  // larger text size (20 px, a browser setting) it wraps beside it, whole,
  // and is never cut off.
  for (const rootFont of [undefined, '20px'] as const) {
  test(`P2691 the talk key warning is whole in every narrow mouse view${rootFont === undefined ? ', on one line' : ` at ${rootFont} text`}`, async ({ browser }) => {
    const before = rootFont === undefined ? undefined : async (page: Page) => {
      await page.addInitScript((size) => {
        const sheet = new CSSStyleSheet();
        sheet.replaceSync(`html:root { font-size: ${size}; }`);
        document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
      }, rootFont);
    };
    const who = rootFont === undefined ? 'alice' : await vw.addMember('p2691-warning-large-text');
    const a = await person(browser, who, { viewport: { width: 320, height: 844 }, hasTouch: false }, before);
    try {
      const { page } = a;
      await joinVoice(a, 'Join voice');
      expect(await page.evaluate(() => matchMedia('(pointer: fine)').matches)).toBe(true);
      const voice = voiceRegion(page);
      const talk = voice.getByRole('button', { name: 'Hold to talk', exact: true });
      const row = voice.locator('.talk-focus-warning');
      const warning = row.locator('span');
      const dismiss = row.getByRole('button', { name: 'Dismiss talk key warning' });
      const composer = page.getByLabel(`Message #${vw.channel}`);

      for (const view of ['Voice', 'Channels', 'Chat'] as const) {
        await showView(page, view);
        await expect(talk, view).toBeInViewport({ ratio: 1 });
        await expect(warning, view).toBeInViewport({ ratio: 1 });
        await expect(dismiss, view).toBeInViewport({ ratio: 1 });
        const rowBox = await row.boundingBox();
        const dismissBox = await dismiss.boundingBox();
        if (rowBox === null || dismissBox === null) throw new Error(`${view}: the warning and Dismiss need boxes`);
        if (rootFont === undefined) expect(rowBox.height, `${view}: the warning fits beside Dismiss`).toBeLessThanOrEqual(dismissBox.height + 1);
        const text = await warning.evaluate((el) => {
          const box = el.getBoundingClientRect();
          const row = el.parentElement?.getBoundingClientRect();
          if (row === undefined) throw new Error('the warning needs its row');
          return { wide: el.scrollWidth - el.clientWidth, tall: el.scrollHeight - el.clientHeight, right: box.right, inRow: box.top >= row.top - 0.5 && box.bottom <= row.bottom + 0.5 && box.left >= row.left - 0.5 };
        });
        expect(text.wide, `${view}: the whole warning fits across`).toBeLessThanOrEqual(1);
        expect(text.tall, `${view}: every line of the warning shows`).toBeLessThanOrEqual(1);
        expect(text.inRow, `${view}: the warning is inside its row`).toBe(true);
        expect(text.right, `${view}: the warning ends before Dismiss`).toBeLessThanOrEqual(dismissBox.x + 0.5);
        await expectFits(page, view);
      }

      await expect(composer).toBeInViewport({ ratio: 1 });
      const before = await composer.boundingBox();
      const warningHeight = await row.evaluate((el) => {
        if (el.parentElement === null) throw new Error('the warning needs a parent');
        return el.getBoundingClientRect().height + parseFloat(getComputedStyle(el.parentElement).rowGap);
      });
      await dismiss.click();
      await expect(row).toHaveCount(0);
      await expect(talk).toBeFocused();
      await expect(composer).toBeInViewport({ ratio: 1 });
      const after = await composer.boundingBox();
      if (before === null || after === null) throw new Error('the composer needs boxes before and after dismissal');
      expect(after.y - before.y, 'the composer recovers one warning row').toBeCloseTo(warningHeight, 0);

      for (const view of ['Channels', 'Voice', 'Chat'] as const) {
        await showView(page, view);
        await expect(row, view).toHaveCount(0);
      }
    } finally {
      await a.close();
    }
  });
  }

  // At 320 px a long channel name in the strip's state button once left Hold
  // to talk room for its glyph only: "Talking" was cut off and "Sending" was
  // read out only, so the fill's colour was the one sign of sending. Now the
  // talk button's words are whole or not drawn, never cut, and while it sends
  // the state button says "Sending" above the channel, which stays in view
  // (who hears you). Every control of the strip stays inside the dock, at the
  // default text size and at a larger one (20 px, where they wrap onto a row
  // of their own). The words are measured, not the boxes, idle and while
  // sending, with a touch screen, a mouse, and the camera on (whose "Camera
  // on" takes more of the row). Each is a member of its own: a transmission
  // by alice would be counted by the audit test below.
  const phone320 = { viewport: { width: 320, height: 640 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true } as const;
  for (const { variant, options, camera, rootFont } of [
    { variant: 'touch', options: phone320, camera: false, rootFont: undefined },
    { variant: 'mouse', options: { viewport: { width: 320, height: 640 }, hasTouch: false }, camera: false, rootFont: undefined },
    { variant: 'camera', options: phone320, camera: true, rootFont: undefined },
    { variant: 'touch, 20 px text', options: phone320, camera: false, rootFont: '20px' },
    { variant: 'camera, 20 px text', options: phone320, camera: true, rootFont: '20px' },
  ] as const) {
    test(`P2691 the strip says Talking or Sending in words beside a long channel name at 320 px (${variant})`, async ({ browser }) => {
      const slug = variant.replace(/[^a-z0-9]+/g, '-');
      const channel = `a-channel-whose-name-is-far-too-long-for-a-phone-${slug}`;
      const made = await vw.api(vw.operator, 'POST', '/v0/channels', { name: channel });
      expect(made.status).toBe(201);
      const me = await vw.addMember(`p2691-strip-${slug}`);
      const added = await vw.api(vw.operator, 'PUT', `/v1/channels/${channel}/members/${String(me.id)}`);
      expect(added.status).toBe(204);
      // A larger default text size, as a browser's setting gives it: the
      // root's font size, which every rem of the page follows.
      const before = rootFont === undefined ? undefined : async (page: Page) => {
        await page.addInitScript((size) => {
          const sheet = new CSSStyleSheet();
          sheet.replaceSync(`html:root { font-size: ${size}; }`);
          document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
        }, rootFont);
      };
      const a = await person(browser, me, options, before);
      try {
        const { page } = a;
        if (rootFont !== undefined) expect(await page.evaluate(() => getComputedStyle(document.documentElement).fontSize)).toBe(rootFont);
        await openChannel(page, channel);
        await joinVoice({ ...a, channel }, 'Join voice');
        const voice = voiceRegion(page);
        if (camera) {
          await voice.getByRole('button', { name: 'Camera', exact: true }).click();
          await expect(voice).toContainText('Sending video', { timeout: 30_000 });
        }
        await showView(page, 'Chat');
        const talk = voice.getByRole('button', { name: 'Hold to talk', exact: true });
        // The state button's name stays the same while sending.
        const state = voice.getByRole('button', { name: `${camera ? 'Camera on' : 'In voice'} in #${channel}`, exact: true });
        const controls = [state, talk, voice.getByRole('button', { name: 'Open mic', exact: true }), voice.getByRole('button', { name: 'Mute', exact: true }), voice.getByRole('button', { name: 'Leave voice', exact: true })];
        const said = voice.getByRole('status').filter({ hasText: /^(Push to talk: not sending|Waiting for the server|Sending)$/ });

        // Where an element is drawn against a box: whole and inside it, or
        // wholly outside it (not drawn there), and whether its text is cut.
        const placed = (el: Locator, within: string) => el.evaluate((node, sel) => {
          const own = node.getBoundingClientRect();
          const outer = node.closest(sel);
          if (outer === null) throw new Error(`no ${sel} around the element`);
          const box = outer.getBoundingClientRect();
          const inside = own.width > 0 && own.left >= box.left - 0.5 && own.right <= box.right + 0.5 && own.top >= box.top - 0.5 && own.bottom <= box.bottom + 0.5;
          const outside = own.width === 0 || own.right <= box.left + 0.5 || own.left >= box.right - 0.5 || own.bottom <= box.top + 0.5 || own.top >= box.bottom - 0.5;
          return { inside, outside, cut: node.scrollWidth - node.clientWidth, shown: getComputedStyle(node).visibility === 'visible' && getComputedStyle(node).opacity !== '0' };
        }, within);

        const expectRow = async (sending: boolean, when: string) => {
          // Every control, Leave voice too, whole in the window and the dock.
          for (const control of controls) {
            await expect(control, when).toBeInViewport({ ratio: 1 });
            const at = await placed(control, '.dock');
            expect(at.inside, `${when}: ${await control.getAttribute('aria-label') ?? await control.innerText()} is inside the dock`).toBe(true);
          }
          // Hold to talk's words, "Talk" and "Talking" (#3124): drawn whole inside the button.
          const label = talk.locator('.talk-label > span:not([hidden])');
          await expect(label, when).toHaveText(sending ? 'Talking' : 'Talk');
          const words = await placed(label, 'button');
          expect(words.inside, `${when}: Hold to talk's words are drawn whole inside the button`).toBe(true);
          if (words.inside) expect(words.cut, `${when}: Hold to talk's words end in no ellipsis`).toBeLessThanOrEqual(0);
          // The state button: "Sending" only while sending, whole. In voice it
          // takes the place of "In voice"; with the camera on, "Camera on"
          // stays beside it, whole, so both are words at once.
          const sendingWord = await placed(state.locator('.voice-open-sending'), 'button');
          expect(sendingWord.shown, `${when}: "Sending" on the state button`).toBe(sending);
          const phaseLine = await placed(state.locator('.voice-open-phase'), 'button');
          expect(phaseLine.shown, `${when}: the state line ("${camera ? 'Camera on' : 'In voice'}") on the state button`).toBe(camera || !sending);
          if (camera) await expect(state.locator('.voice-open-phase'), when).toHaveText('Camera on');
          for (const [line, what] of [[sendingWord, '"Sending"'], [phaseLine, 'the state line']] as const) {
            if (!line.shown) continue;
            expect(line.inside, `${when}: ${what} is inside the state button`).toBe(true);
            expect(line.cut, `${when}: ${what} is not cut`).toBeLessThanOrEqual(0);
          }
          // The channel stays in view, idle and while sending.
          const where = await placed(state.locator('.voice-open-where'), 'button');
          expect(where.shown && where.inside, `${when}: the channel on the state button`).toBe(true);
          await expect(state.locator('.voice-open-where'), when).toBeVisible();
          await expectFits(page, when);
        };

        await expect(said).toHaveText('Push to talk: not sending');
        await expectRow(false, 'idle');
        const idle = await talk.boundingBox();
        const idleState = await state.boundingBox();
        await talk.focus();
        await page.keyboard.down('Space');
        try {
          await expect(said).toHaveText('Sending', { timeout: 10_000 });
          await expect(talk).toHaveClass(/\btransmitting\b/);
          await expectRow(true, 'while sending');
          const held = await talk.boundingBox();
          const heldState = await state.boundingBox();
          if (idle === null || held === null || idleState === null || heldState === null) throw new Error('Hold to talk and the state button need boxes idle and held');
          for (const edge of ['x', 'y', 'width', 'height'] as const) {
            expect(Math.abs(held[edge] - idle[edge]), `Hold to talk's ${edge} while sending`).toBeLessThanOrEqual(0.5);
            expect(Math.abs(heldState[edge] - idleState[edge]), `the state button's ${edge} while sending`).toBeLessThanOrEqual(0.5);
          }
        } finally {
          await page.keyboard.up('Space');
        }
        await expect(said).toHaveText('Push to talk: not sending');
        await expectRow(false, 'after sending');
      } finally {
        await a.close();
      }
    });
  }

  for (const { pointer, options, warningShown } of [
    { pointer: 'touch', options: phone320, warningShown: false },
    { pointer: 'mouse', options: { viewport: phone320.viewport, hasTouch: false }, warningShown: true },
  ] as const) {
    test(`P2774 the camera and open mic share one row at 320 px (${pointer}, ${warningShown ? 'with' : 'without'} the focus warning)`, async ({ browser }) => {
      const channel = `p2774-a-channel-too-long-for-the-phone-strip-${pointer}`;
      const made = await vw.api(vw.operator, 'POST', '/v0/channels', { name: channel });
      expect(made.status).toBe(201);
      const me = await vw.addMember(`p2774-camera-open-mic-${pointer}`);
      const added = await vw.api(vw.operator, 'PUT', `/v1/channels/${channel}/members/${String(me.id)}`);
      expect(added.status).toBe(204);
      const a = await person(browser, me, options, async (page) => {
        // Use the wider CI font so the same channel wraps on local machines.
        await page.addInitScript(() => {
          const sheet = new CSSStyleSheet();
          sheet.replaceSync(':root { --font: "DejaVu Sans", sans-serif; }');
          document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
        });
      });
      try {
        const { page } = a;
        await openChannel(page, channel);
        await joinVoice({ ...a, channel }, 'Join voice');
        const voice = voiceRegion(page);
        await voice.getByRole('button', { name: 'Camera', exact: true }).click();
        await expect(voice).toContainText('Sending video', { timeout: 30_000 });
        await showView(page, 'Chat');

        const state = voice.getByRole('button', { name: `Camera on in #${channel}`, exact: true });
        const mode = voice.getByRole('button', { name: 'Open mic', exact: true });
        const composer = conversation(page).locator('form.composer');
        const warning = voice.locator('.talk-focus-warning');
        const expectOneRow = async (talkControl: Locator) => {
          await expect(state).toBeInViewport({ ratio: 1 });
          const camera = await state.boundingBox();
          const row = await voice.locator('.voice-row').boundingBox();
          if (camera === null || row === null) throw new Error('The camera state and strip row need boxes');
          const controls = [
            talkControl,
            mode,
            voice.getByRole('button', { name: 'Mute', exact: true }),
            voice.getByRole('button', { name: 'Leave voice', exact: true }),
          ];
          for (const control of controls) {
            await expect(control).toBeInViewport({ ratio: 1 });
            const box = await control.boundingBox();
            if (box === null) throw new Error('Each strip control needs a box');
            expect(box.x, 'the control is beside the camera state').toBeGreaterThanOrEqual(camera.x + camera.width - 0.5);
            expect(box.x + box.width, 'the control fits across the strip row').toBeLessThanOrEqual(row.x + row.width + 0.5);
            expect(Math.abs(box.y + box.height / 2 - (camera.y + camera.height / 2)), 'the control shares the camera state row').toBeLessThanOrEqual(0.5);
          }
        };

        const pointerQuery = pointer === 'mouse' ? '(pointer: fine)' : '(pointer: coarse)';
        expect(await page.evaluate((query) => matchMedia(query).matches, pointerQuery)).toBe(true);
        await expect(mode).toHaveAttribute('aria-pressed', 'false');
        await expectOneRow(voice.getByRole('button', { name: 'Hold to talk', exact: true }));
        // The focus warning applies to push to talk. Open mic removes it, so
        // the composer gains exactly the warning row's height and its gap.
        let warningSpace = 0;
        if (warningShown) {
          await expect(warning).toBeInViewport({ ratio: 1 });
          warningSpace = await warning.evaluate((el) => {
            if (el.parentElement === null) throw new Error('The warning needs a parent');
            return el.getBoundingClientRect().height + parseFloat(getComputedStyle(el.parentElement).rowGap);
          });
        } else {
          await expect(warning).toHaveCount(0);
        }
        await expect(composer).toBeInViewport({ ratio: 1 });
        const before = await composer.boundingBox();

        if (pointer === 'touch') await mode.tap();
        else await mode.click();
        await expect(mode).toHaveAttribute('aria-pressed', 'true');
        await expect(warning).toHaveCount(0);
        await expectOneRow(voice.getByRole('meter', { name: 'Microphone level' }));
        await expectFits(page, 'the phone strip with camera and open mic');
        await expect(composer).toBeInViewport({ ratio: 1 });
        const after = await composer.boundingBox();
        if (before === null || after === null) throw new Error('The composer needs boxes in both microphone modes');
        expect(after.x, 'the composer keeps its horizontal position').toBe(before.x);
        expect(after.y - before.y, warningShown ? 'the composer recovers only the warning space' : 'the composer does not move').toBeCloseTo(warningSpace, 0);
      } finally {
        await a.close();
      }
    });
  }

  test('P2774 the narrow mouse layout gives Dismiss a 44 px target with a simulated touch count', async ({ browser }) => {
    const a = await person(browser, await vw.addMember('p2774-focus-warning'), { viewport: phone320.viewport, hasTouch: false }, async (page) => {
      // Chromium touch emulation makes the primary pointer coarse. Simulate
      // only navigator.maxTouchPoints, leaving pointer media queries as they are.
      await page.addInitScript(() => Object.defineProperty(navigator, 'maxTouchPoints', { get: () => 1 }));
    });
    try {
      const { page } = a;
      expect(await page.evaluate(() => ({ fine: matchMedia('(pointer: fine)').matches, touchPoints: navigator.maxTouchPoints }))).toEqual({ fine: true, touchPoints: 1 });
      await joinVoice(a, 'Join voice');
      const dismiss = voiceRegion(page).getByRole('button', { name: 'Dismiss talk key warning', exact: true });
      for (const view of ['Voice', 'Channels', 'Chat'] as const) {
        await showView(page, view);
        await expect(dismiss, view).toBeInViewport({ ratio: 1 });
        const box = await dismiss.boundingBox();
        if (box === null) throw new Error(`${view}: Dismiss needs a box`);
        expect(box.height, `${view}: Dismiss target height`).toBeGreaterThanOrEqual(44);
        expect(box.width, `${view}: Dismiss target width`).toBeGreaterThanOrEqual(44);
      }
    } finally {
      await a.close();
    }
  });

  test('a channel double-click joins once and leaves an active room in place', async ({ browser }) => {
    const other = 'double-click-room';
    const made = await vw.api(vw.operator, 'POST', '/v0/channels', { name: other });
    expect(made.status).toBe(201);
    const added = await vw.api(vw.operator, 'PUT', `/v1/channels/${other}/members/${String(vw.alice.id)}`);
    expect(added.status).toBe(204);
    const a = await person(browser, 'alice', { viewport: { width: 1440, height: 900 } });
    try {
      const voice = voiceRegion(a.page);
      const first = channelButton(a.page, vw.channel);
      const second = channelButton(a.page, other);
      const sessions: string[] = [];
      a.page.on('request', (request) => {
        const path = new URL(request.url()).pathname;
        if (request.method() === 'POST' && path.endsWith('/voice/session')) sessions.push(path);
      });

      await first.click();
      await expect(voice.getByRole('button', { name: 'Join voice in #voice-room' })).toBeEnabled();
      expect(sessions).toHaveLength(0);
      await a.page.getByRole('button', { name: `Actions for ${other}` }).dblclick();
      expect(sessions).toHaveLength(0);
      await second.dblclick();
      await expect(conversation(a.page).getByRole('heading', { name: other, exact: true })).toBeVisible();
      await expect(voice).toContainText(`Connected · #${other}`, { timeout: 30_000 });
      expect(sessions).toEqual([`/v1/channels/${other}/voice/session`]);

      await second.dblclick();
      await first.dblclick();
      await expect(conversation(a.page).getByRole('heading', { name: vw.channel, exact: true })).toBeVisible();
      await expect(voice).toContainText(`Connected · #${other}`);
      expect(sessions).toHaveLength(1);
      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice.getByRole('button', { name: 'Join voice in #voice-room' })).toBeEnabled();
    } finally {
      await closeAll(a.context);
    }
  });

  test('a member joins, is heard only while transmitting, shows as talking, and is audited as a reported pair', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      // Both join buttons name the room they join (issue #584).
      await expect(voiceRegion(a.page).getByRole('button', { name: 'Join voice in #voice-room', exact: true })).toBeEnabled();
      await expect(voiceRegion(a.page).getByRole('button', { name: 'Watch only in #voice-room', exact: true })).toBeEnabled();
      await voiceRegion(a.page).getByRole('button', { name: 'Join voice' }).click();
      await voiceRegion(b.page).getByRole('button', { name: 'Join voice' }).click();
      for (const p of [a, b]) await expect(voiceRegion(p.page)).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
      // This test is of push to talk; a browser that never chose joins in the
      // open microphone (issue #1244), so it chooses.
      for (const p of [a, b]) await chooseMicrophone(voiceRegion(p.page), 'push to talk');
      // The roster of each page names both.
      await expect(inVoiceList(b.page)).toContainText('alice');
      await expect(inVoiceList(a.page)).toContainText('bob');

      // Silent while the gate is shut.
      await a.page.getByRole('heading', { name: 'Conch' }).click();
      const quiet = await delta(b.page, 2000);

      // A holds the talk key; B's audio bytes rise, and the roster shows A talking.
      await a.page.keyboard.down('Backquote');
      await expect(rosterChip(inVoiceList(b.page), 'alice')).toHaveCount(1, { timeout: 15_000 });
      await expect(voiceRegion(a.page).locator('.voice-tx')).toHaveText(sendingText);
      const loud = await delta(b.page, 2000);
      await a.page.keyboard.up('Backquote');
      expect(loud, `bytes while A talks (${String(loud)}) versus quiet (${String(quiet)})`).toBeGreaterThan(quiet * 4 + 2000);
      await expect(rosterChip(inVoiceList(b.page), 'alice')).toHaveCount(0, { timeout: 15_000 });
      const after = await delta(b.page, 2000);
      expect(after).toBeLessThan(loud / 4);

      // The audit has the reported pair for A and nothing unreported.
      await expect
        .poll(async () => (await vw.audit()).filter((e) => e.actor === `principal:${String(vw.alice.id)}` && e.action.startsWith('voice_transmit')).map((e) => e.action), { timeout: 15_000 })
        .toEqual(['voice_transmit_started', 'voice_transmit_stopped']);
      // Every join token and room name the pages were given is a secret from here.
      for (const p of [a, b]) await p.watch.settled();
      expect(vw.sessionSecrets(), 'join tokens and room names captured from the session answers').toBeGreaterThanOrEqual(3);
      const trail = await vw.audit();
      expect(trail.filter((e) => e.action === 'voice_transmit_unreported')).toEqual([]);
      for (const e of trail) for (const s of vw.secrets) expect(`${e.actor} ${e.subject} ${e.detail}`).not.toContain(s);

      // No policy violation, and nothing secret on the page, in its console,
      // its addresses, its storage or its cookies; each page's join token and
      // room name included.
      for (const p of [a, b]) await expectClean(p);
    } finally {
      await closeAll(a.context);
      await closeAll(b.context);
    }
  });

  // Issue #3365: beside the channel list (desktop and tablet) who is in voice
  // is the list's rows under the channel, each with the person's avatar: the
  // strip has no roster chips, only how many. The one light is a ring around
  // the avatar: a ring with a gap while someone's voice comes through, one
  // flush with it while the viewer's own push to talk sends, and the row's
  // name says which. A phone's Voice view keeps its roster.
  test('P3365 beside the channel list its rows are who is in voice, ringed while speaking or sending; a phone keeps the roster', async ({ browser }) => {
    const a = await person(browser, 'alice', { viewport: { width: 1440, height: 900 } });
    const b = await person(browser, 'bob', { viewport: { width: 1440, height: 900 } });
    try {
      for (const p of [a, b]) await joinVoice(p, 'Join voice');
      const rows = (p: { readonly page: Page }) => p.page.getByRole('navigation', { name: 'Channels' }).getByRole('list', { name: `In voice in #${vw.channel}`, exact: true });
      const ring = (row: Locator) => row.locator('.voice-person-face .avatar').evaluate((el) => {
        const style = getComputedStyle(el);
        return { style: style.outlineStyle, offset: style.outlineOffset };
      });
      for (const p of [a, b]) {
        const strip = voiceRegion(p.page);
        await expect(rows(p).getByRole('listitem')).toHaveCount(2, { timeout: 15_000 });
        await expect(strip.getByRole('list')).toHaveCount(0);
        await expect(strip.getByRole('heading', { name: / in voice$/ })).toHaveCount(0);
        await expect(strip.getByText('2 in voice', { exact: true })).toBeVisible();
        for (const name of ['alice', 'bob']) {
          const avatar = occupantRow(rows(p), name).locator('.voice-person-face > .avatar');
          await expect(avatar).toBeVisible();
          await expect(avatar).toHaveAttribute('data-initial', name.slice(0, 1).toUpperCase());
        }
      }
      // Quiet: no ring anywhere.
      await a.page.getByRole('heading', { name: 'Conch' }).click();
      expect(await ring(occupantRow(rows(b), 'alice'))).toMatchObject({ style: 'none' });

      // alice holds the talk key: bob's row for her says it and is ringed; so
      // is her own, sending, and her strip draws no light of its own.
      await a.page.keyboard.down('Backquote');
      const heard = rows(b).getByRole('button', { name: /^alice, (speaking|sending)$/ });
      await expect(heard).toBeVisible({ timeout: 15_000 });
      await expect(rows(b).getByRole('button', { name: 'alice, speaking', exact: true })).toBeVisible({ timeout: 15_000 });
      expect(await ring(rows(b).getByRole('button', { name: 'alice, speaking', exact: true }))).toMatchObject({ style: 'solid' });
      const own = rows(a).getByRole('button', { name: /^alice, (speaking|sending)$/ });
      await expect(own).toBeVisible({ timeout: 15_000 });
      const drawn = await ring(own);
      expect(drawn.style).toBe('solid');
      expect(drawn.offset).toBe(await own.getAttribute('aria-label') === 'alice, speaking' ? '2px' : '0px');
      await expect(voiceRegion(a.page).locator('.voice-tx')).toHaveText(sendingText);
      const talk = voiceRegion(a.page).locator('button.talk.transmitting');
      const fill = await talk.evaluate((el) => getComputedStyle(el).backgroundColor);
      const accent = await a.page.evaluate(() => {
        const probe = document.createElement('div');
        probe.style.backgroundColor = 'var(--accent)';
        document.body.append(probe);
        const colour = getComputedStyle(probe).backgroundColor;
        probe.remove();
        return colour;
      });
      expect(fill, 'Hold to talk is not lit in the accent').not.toBe(accent);
      expect(await voiceRegion(a.page).locator('.voice-tx').evaluate((el) => getComputedStyle(el).color), 'Sending is not lit in the accent').not.toBe(accent);
      await a.page.keyboard.up('Backquote');
      await expect(rows(b).getByRole('button', { name: 'alice', exact: true })).toBeVisible({ timeout: 15_000 });
      expect(await ring(rows(b).getByRole('button', { name: 'alice', exact: true }))).toMatchObject({ style: 'none' });

      // A phone keeps the Voice view's roster.
      await b.page.setViewportSize({ width: 390, height: 844 });
      await showView(b.page, 'Voice');
      const roster = voiceRegion(b.page).getByRole('list', { name: '2 in voice' });
      await expect(roster).toBeVisible();
      await expect(roster.locator('.who')).toHaveText(['alice', 'bob']);
      await expect(voiceRegion(b.page).locator('.voice-count-line')).toHaveCount(0);
    } finally {
      await closeAll(a.context);
      await closeAll(b.context);
    }
  });

  // Issue #1480: the side buttons talk when chosen, and only then. Real
  // history first (two entries made in the page, so there is a Back and a
  // Forward to take); then an unbound side-button press goes where it should,
  // a bound one talks and goes nowhere, and leaving voice gives it back.
  test('Mouse 4 and Mouse 5 talk when chosen and navigate otherwise', async ({ browser }) => {
    const a = await person(browser, 'alice');
    try {
      const voice = voiceRegion(a.page);
      const cdp = await a.context.newCDPSession(a.page);
      type Side = 'back' | 'forward';
      const send = async (button: Side, type: 'mousePressed' | 'mouseReleased') => {
        await cdp.send('Input.dispatchMouseEvent', { type, button, buttons: type === 'mousePressed' ? (button === 'back' ? 8 : 16) : 0, x: 10, y: 10, clickCount: 1 });
      };
      const tap = async (button: Side) => {
        await send(button, 'mousePressed');
        await send(button, 'mouseReleased');
      };
      // Three entries in this document: u0 (where it loaded), u1, u2; now at u2.
      const u0 = a.page.url();
      const u1 = u0.replace('/app/', '/app/?nav=1');
      const u2 = u0.replace('/app/', '/app/?nav=2');
      expect(u1).not.toBe(u0);
      // Chromium's Back skips entries made without a user gesture, so these
      // are pushed as one, after a click.
      await a.page.getByRole('heading', { name: 'Conch' }).click();
      for (const u of [u1, u2]) await cdp.send('Runtime.evaluate', { expression: `history.pushState(null, '', ${JSON.stringify(u)})`, userGesture: true });
      expect(a.page.url()).toBe(u2);
      const bind = async (button: Side) => {
        if (!(await voice.getByRole('button', { name: 'Change talk key' }).isVisible())) await voice.getByRole('button', { name: 'Voice options' }).click();
        await voice.getByRole('button', { name: 'Change talk key' }).click();
        await expect(voice.getByRole('button', { name: 'Press a key or Mouse 4/5 (Escape cancels)' })).toBeVisible();
        await tap(button);
        await expect(voice).toContainText(`Talk key: ${button === 'back' ? 'Mouse 4' : 'Mouse 5'}.`);
        await a.page.getByRole('heading', { name: 'Conch' }).click();
      };
      // A bound press talks and leaves the address alone.
      const holds = async (button: Side, at: string) => {
        await send(button, 'mousePressed');
        await expect(voice.locator('.voice-tx')).toHaveText(sendingText);
        await send(button, 'mouseReleased');
        await expect(voice.locator('.voice-tx')).not.toHaveText(sendingText);
        await a.page.waitForTimeout(500);
        expect(a.page.url()).toBe(at);
      };
      const goes = async (button: Side, to: string) => {
        await tap(button);
        await expect.poll(() => a.page.url()).toBe(to);
      };

      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
      await chooseMicrophone(voice, 'push to talk');

      // The talk key is a keyboard key: both side buttons navigate.
      await goes('back', u1);
      await goes('forward', u2);
      await goes('back', u1);

      // Mouse 5 chosen: Forward talks and stays at u1; Back still goes.
      await bind('forward');
      await holds('forward', u1);
      await goes('back', u0);

      // Mouse 4 chosen: Forward goes; Back talks and stays.
      await bind('back');
      await goes('forward', u1);
      await holds('back', u1);

      // Out of voice the chosen button is the browser's again.
      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
      await goes('back', u0);
      await expectClean(a);
    } finally {
      await closeAll(a.context);
    }
  });

  // Issue #595 (F25): Chromium logged every answered transmit report as a
  // failed request (net::ERR_ABORTED), its 204's body left unread. Three
  // presses of Hold to talk and a leave: each report is answered and audited,
  // and the browser counts no request to conchd as failed. A member of this
  // test alone, so the audit holds its reports and no other test's; the press
  // waits for conchd to have seen the join, as the slow-report test's does.
  test('three presses and a leave: every report is answered and audited, and no request fails', async ({ browser }) => {
    const eli = await vw.addMember('eli');
    const p = await person(browser, eli);
    try {
      const answers: number[] = [];
      p.page.on('response', (res) => {
        const url = new URL(res.url());
        if (url.pathname.endsWith('/voice/transmit') && !url.searchParams.has('presence')) answers.push(res.status());
      });
      const voice = voiceRegion(p.page);
      const actor = `principal:${String(eli.id)}`;
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
      await chooseMicrophone(voice, 'push to talk');
      await expect.poll(async () => (await vw.audit()).some((e) => e.actor === actor && e.action === 'voice_joined'), { timeout: 15_000 }).toBe(true);
      const transmits = async () => (await vw.audit()).filter((e) => e.actor === actor && e.action.startsWith('voice_transmit')).map((e) => e.action);
      const pair = ['voice_transmit_started', 'voice_transmit_stopped'];
      const talk = voice.getByRole('button', { name: 'Hold to talk' });
      for (let i = 1; i <= 3; i++) {
        const box = await talk.boundingBox();
        if (box === null) throw new Error('no talk button');
        await p.page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
        await p.page.mouse.down();
        await expect(voice.locator('.voice-tx')).toHaveText(sendingText);
        await p.page.mouse.up();
        await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
        await expect.poll(transmits, { timeout: 15_000 }).toEqual(Array<string[]>(i).fill(pair).flat());
      }
      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
      expect(answers, 'every report answered').toEqual(Array<number>(6).fill(204));
      expect((await vw.audit()).filter((e) => e.actor === actor && e.action === 'voice_transmit_unreported')).toEqual([]);
      expect(p.watch.failed.filter((l) => l.includes('/voice/transmit')), 'transmit reports the browser counted as failed').toEqual([]);
      await expectClean(p);
    } finally {
      await closeAll(p.context);
    }
  });

  // Issue #970 (before it, #495): a press opens its track at once and reports
  // in parallel, so with each report held back 500 ms on its way to conchd the
  // poller may see the microphone before the report. A press is then audited
  // as its reported pair, and at most one `voice_transmit_unreported` row,
  // closed `reason=reported` once the report lands (or `reason=muted`, when
  // no pass fell between the report and the release): truthful, and nothing
  // else. (conch-voice.md section 6, "Client side".)
  //
  // Carol is in no other test of this world, and the press waits until conchd
  // has seen her join: a press made before the poller has noticed a new
  // connection is a different case (the next test's), and is not what this
  // test is about.
test('a push-to-talk whose reports are slow is audited as the reported pair and at most one unreported row closed as reported', async ({ browser }) => {
    const c = await person(browser, 'carol');
    try {
      await c.page.route('**/voice/transmit', async (route) => {
        await new Promise((r) => setTimeout(r, 500));
        await route.continue();
      });
      const voice = voiceRegion(c.page);
      const actor = `principal:${String(vw.carol.id)}`;
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
      await chooseMicrophone(voice, 'push to talk');
      await expect.poll(async () => (await vw.audit()).some((e) => e.actor === actor && e.action === 'voice_joined'), { timeout: 15_000 }).toBe(true);
      const rows = async () => (await vw.audit()).filter((e) => e.actor === actor && e.action.startsWith('voice_transmit'));
      const reportedOf = async (action: string) => (await rows()).filter((e) => e.action === action && e.detail.includes('source=reported')).length;
      const unreported = async () => (await rows()).filter((e) => e.action === 'voice_transmit_unreported').length;
      // Five presses, each followed by its two reports. Two passes inside one
      // held-back report are likely but far from certain, so with fewer
      // presses a wrong order passed too often.
      await c.page.getByRole('heading', { name: 'Conch' }).click();
      let seen = 0;
      for (let i = 1; i <= 5; i++) {
        await c.page.keyboard.down('Backquote');
        await expect(voice.locator('.voice-tx')).toHaveText(sendingText);
        await new Promise((r) => setTimeout(r, 1200));
        await c.page.keyboard.up('Backquote');
        await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
        await expect.poll(async () => (await reportedOf('voice_transmit_started')) + (await reportedOf('voice_transmit_stopped')), { timeout: 15_000 }).toBe(2 * i);
        // Let anything the poller writes for this press land, then count.
        await new Promise((r) => setTimeout(r, 3000));
        const now = await unreported();
        expect(now - seen, `unreported rows written for press ${String(i)}`).toBeLessThanOrEqual(1);
        seen = now;
      }
      const all = await rows();
      // Only the reported pairs, the unreported rows and their closing rows.
      for (const e of all) {
        const reported = e.detail.includes('source=reported');
        // Closed `reported` when a pass falls between the report and the
        // release, else `muted` at the first pass after it (the first that
        // applies, in that order: voice-control-plane.md section 7).
        const closedLate = e.action === 'voice_transmit_stopped' && e.detail.includes('source=observed') && /reason=(reported|muted)/.test(e.detail);
        expect(reported || e.action === 'voice_transmit_unreported' || closedLate, `unexpected row ${e.action} ${e.detail}`).toBe(true);
      }
      expect(all.filter((e) => e.action === 'voice_transmit_started')).toHaveLength(5);
      // Every unreported row is closed, none left open.
      await expect
        .poll(async () => (await rows()).filter((e) => e.action === 'voice_transmit_stopped' && e.detail.includes('source=observed')).length, { timeout: 10_000 })
        .toBe(seen);
      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
    } finally {
      await closeAll(c.context);
    }
  });

  // Issue #501: a page reloaded and joined again replaces its old connection
  // in LiveKit (one participant per identity), and a press made at once is
  // often reported before the poller has seen the new connection. conchd took
  // the replacement for a leaving and closed that press as left, then
  // recorded the open microphone as unreported. Measured against that server:
  // 2 of 10 such presses. Bob transmits in no test before this one.
  test('a press made at once after a reload is still audited as only the reported pair', async ({ browser }) => {
    const b = await person(browser, 'bob');
    try {
      const voice = voiceRegion(b.page);
      const actor = `principal:${String(vw.bob.id)}`;
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
      // Chosen once, here: the choice is the browser's, so each rejoin after a
      // reload below is in push to talk without choosing again (issue #1244).
      await chooseMicrophone(voice, 'push to talk');
      await expect.poll(async () => (await vw.audit()).some((e) => e.actor === actor && e.action === 'voice_joined'), { timeout: 15_000 }).toBe(true);
      const transmits = async () => (await vw.audit()).filter((e) => e.actor === actor && e.action.startsWith('voice_transmit')).map((e) => `${e.action} ${e.detail.replace(/^channel=\d+ audience=channel /, '')}`);
      const pair = ['voice_transmit_started source=reported', 'voice_transmit_stopped source=reported'];
      for (let i = 1; i <= 5; i++) {
        await b.page.reload();
        await channelButton(b.page, vw.channel).click();
        await voice.getByRole('button', { name: 'Join voice' }).click();
        await expect(voice).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
        await b.page.getByRole('heading', { name: 'Conch' }).click();
        await b.page.keyboard.down('Backquote');
        await expect(voice.locator('.voice-tx')).toHaveText(sendingText);
        await new Promise((r) => setTimeout(r, 1200));
        await b.page.keyboard.up('Backquote');
        await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
        await expect.poll(transmits, { timeout: 15_000 }).toEqual(Array<string[]>(i).fill(pair).flat());
      }
      // Nothing the poller writes later, either.
      await new Promise((r) => setTimeout(r, 3000));
      expect(await transmits()).toEqual(Array<string[]>(5).fill(pair).flat());
      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
    } finally {
      await closeAll(b.context);
    }
  });

  test('push-to-talk by button, mute and deafen', async ({ browser }) => {
    const a = await person(browser, 'alice');
    try {
      const voice = voiceRegion(a.page);
      // A disabled primary button loses its fill as far as any other disabled
      // button differs from its enabled self (issue #643), measured on the
      // page's own stylesheet.
      const fills = await a.page.evaluate(() => {
        const fill = (primary: boolean, disabled: boolean) => {
          const b = document.createElement('button');
          if (primary) b.className = 'primary';
          b.disabled = disabled;
          document.body.append(b);
          const c = getComputedStyle(b).backgroundColor;
          b.remove();
          return c;
        };
        return { plain: [fill(false, false), fill(false, true)], primary: [fill(true, false), fill(true, true)] };
      });
      expect(fills.primary[1]).not.toBe(fills.primary[0]);
      expect(fills.primary[1]).toBe(fills.plain[1]);
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText('Connected', { timeout: 30_000 });
      await chooseMicrophone(voice, 'push to talk');
      const talk = voice.getByRole('button', { name: 'Hold to talk' });
      // The mouse is moved onto the button before each press: the page lays
      // out the same buttons again after a mute, and a press elsewhere is not a talk.
      const pressTalk = async () => {
        const box = await talk.boundingBox();
        if (box === null) throw new Error('no talk button');
        await a.page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
        await a.page.mouse.down();
      };
      await pressTalk();
      await expect(voice.locator('.voice-tx')).toHaveText(sendingText);
      // Losing focus is a release.
      await a.page.evaluate(() => {
        window.dispatchEvent(new Event('blur'));
      });
      await expect(voice.locator('.voice-tx')).toHaveText(notSendingText, { timeout: 5000 });
      await a.page.mouse.up();

      await voice.getByRole('button', { name: 'Mute' }).click();
      await expect(voice).toContainText('Muted: not sending');
      await expect(talk).toHaveAttribute('aria-disabled', 'true');
      await expect(talk).toHaveAccessibleDescription(/sends nothing while you are muted/);
      await pressTalk();
      await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
      await a.page.mouse.up();
      await voice.getByRole('button', { name: 'Unmute' }).click();

      // Deafened is muted too (issue #591, F13): Mute shows pressed and is
      // off, and Undeafen gives back the mute chosen before, in both orders.
      const muteButton = (name: string) => voice.getByRole('button', { name, exact: true });
      const deafenedMute = muteButton('Muted by deafen');
      for (const muted of [false, true]) {
        if (muted) await muteButton('Mute').click();
        await voice.getByRole('button', { name: 'Deafen', exact: true }).click();
        await expect(voice).toContainText('Deafened');
        await expect(deafenedMute).toHaveAttribute('aria-pressed', 'true');
        await expect(deafenedMute).toBeDisabled();
        await voice.getByRole('button', { name: 'Undeafen', exact: true }).click();
        await expect(deafenedMute).toHaveCount(0);
        const after = muteButton(muted ? 'Unmute' : 'Mute');
        await expect(after).toHaveAttribute('aria-pressed', String(muted));
        await expect(after).toBeEnabled();
      }
      await muteButton('Unmute').click();
      await expect(voice).not.toContainText('Muted: not sending');

      // Open microphone, under Voice options (issue #536): the steady tone
      // opens it, and it is reported.
      await voice.getByRole('button', { name: 'Voice options' }).click();
      // F22: the release delay moves 50 ms an arrow key and 250 ms a page key.
      const delay = voice.getByRole('slider', { name: /Release delay/ });
      await delay.focus();
      await expect(delay).toHaveAttribute('aria-valuetext', '200 ms');
      await a.page.keyboard.press('ArrowRight');
      await expect(delay).toHaveAttribute('aria-valuetext', '250 ms');
      await a.page.keyboard.press('PageUp');
      await expect(delay).toHaveAttribute('aria-valuetext', '500 ms');
      await a.page.keyboard.press('PageDown');
      await a.page.keyboard.press('ArrowLeft');
      await expect(delay).toHaveAttribute('aria-valuetext', '200 ms');
      await voice.getByLabel('Open microphone').check();
      await expect(voice.getByRole('meter', { name: 'Microphone level' })).toHaveAttribute('value', /[1-9]|0\.[1-9]/, { timeout: 10_000 });
      await expect(voice.locator('.voice-tx')).toHaveText(sendingText, { timeout: 10_000 });
      await voice.getByLabel('Push to talk').check();
      await expect(voice.locator('.voice-tx')).toHaveText(notSendingText, { timeout: 5000 });
      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
      await expectClean(a);
    } finally {
      await closeAll(a.context);
    }
  });

  // Issue #590 (F09, F20): voice from the keyboard alone. Signing in leaves
  // focus on the channel's heading; Hold to talk is held with Space or Enter
  // while it has focus, and Tab away lets go; Escape does not leave voice;
  // and Leave voice hands focus to Join voice. Bob only listens.
  test('voice is worked from the keyboard alone, and focus is never dropped', async ({ browser }) => {
    const b = await person(browser, 'bob');
    const context = await browser.newContext();
    await rememberPushToTalk(context);
    const page = await context.newPage();
    const watch = await watchPage(page, vw);
    try {
      const voice = voiceRegion(page);
      const focused = (l: Locator) => l.evaluate((el) => el === document.activeElement);
      // Presses Tab until the control has focus, as a person would.
      // Hold to talk comes before Open mic, so reaching it from there goes
      // once round the page: the bound is above its tab stops (each other
      // person's row in the Members list has a ⋯ since issue #1832).
      const tabTo = async (l: Locator) => {
        for (let i = 0; i < 80 && !(await focused(l)); i++) await page.keyboard.press('Tab');
        await expect(l).toBeFocused();
      };

      await page.goto(vw.appUrl);
      await (await credentialField(page)).focus();
      await page.keyboard.type(vw.alice.token);
      await page.keyboard.press('Enter');
      await expect(statusLine(page)).toContainText(vw.alice.name);
      await expect(conversation(page).getByRole('heading', { level: 2, name: vw.channel })).toBeFocused();

      const join = voice.getByRole('button', { name: 'Join voice in #voice-room', exact: true });
      await expect(join).toBeEnabled();
      await tabTo(join);
      await page.keyboard.press('Enter');
      await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
      // This browser chose push to talk before it joined (issue #1244). The
      // switch is worked from the keyboard too: Space goes to the open
      // microphone, and Space again back to push to talk.
      const mode = voice.getByRole('button', { name: 'Open mic', exact: true });
      await expect(mode).toHaveAttribute('aria-pressed', 'false');
      await tabTo(mode);
      await page.keyboard.press('Space');
      await expect(mode).toHaveAttribute('aria-pressed', 'true');
      await page.keyboard.press('Space');
      await expect(mode).toHaveAttribute('aria-pressed', 'false');
      await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
      const actor = `principal:${String(vw.alice.id)}`;
      await expect.poll(async () => (await vw.audit()).some((e) => e.actor === actor && e.action === 'voice_joined'), { timeout: 15_000 }).toBe(true);
      const transmits = async () => (await vw.audit()).filter((e) => e.actor === actor && e.action.startsWith('voice_transmit')).map((e) => e.action);
      // The open microphone may have reported a transmission of the tone in
      // the moment it was on. Count from once every start has its stop and
      // the count holds still, not after a fixed wait.
      const settled = async () => {
        const first = (await transmits()).length;
        await new Promise((r) => setTimeout(r, 500));
        const again = (await transmits()).length;
        return first === again && first % 2 === 0;
      };
      await expect.poll(settled, { timeout: 15_000 }).toBe(true);
      const before = (await transmits()).length;
      const pair = ['voice_transmit_started', 'voice_transmit_stopped'];
      const heard = inVoiceList(b.page);

      const talk = voice.getByRole('button', { name: 'Hold to talk' });
      await tabTo(talk);
      // Space, then Enter, each held: pressed again while down, as a held key
      // repeats, and it is still one press.
      for (const [i, key] of (['Space', 'Enter'] as const).entries()) {
        await page.keyboard.down(key);
        await page.keyboard.down(key);
        await page.keyboard.down(key);
        await expect(voice.locator('.voice-tx')).toHaveText(sendingText, { timeout: 2000 });
        await expect(rosterChip(heard, 'alice')).toHaveCount(1, { timeout: 15_000 });
        await new Promise((r) => setTimeout(r, 1200));
        await page.keyboard.up(key);
        await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
        await expect(rosterChip(heard, 'alice')).toHaveCount(0, { timeout: 15_000 });
        await expect.poll(async () => (await transmits()).slice(before), { timeout: 15_000 }).toEqual(Array<string[]>(i + 1).fill(pair).flat());
        await expect(talk).toBeFocused();
      }

      // Tab while holding lets go. Enter is held, not Space: a Space let go
      // on the next button would press it.
      await page.keyboard.down('Enter');
      await expect(voice.locator('.voice-tx')).toHaveText(sendingText, { timeout: 2000 });
      await new Promise((r) => setTimeout(r, 1200));
      await page.keyboard.press('Tab');
      await expect(talk).not.toBeFocused();
      await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
      await page.keyboard.up('Enter');
      await expect(rosterChip(heard, 'alice')).toHaveCount(0, { timeout: 15_000 });
      await expect.poll(async () => (await transmits()).slice(before), { timeout: 15_000 }).toEqual(Array<string[]>(3).fill(pair).flat());
      expect((await vw.audit()).filter((e) => e.actor === actor && e.action === 'voice_transmit_unreported')).toEqual([]);

      // Escape is not a way out of voice (UX-21).
      await page.keyboard.press('Escape');
      await new Promise((r) => setTimeout(r, 500));
      await expect(voice).toContainText('Connected · #voice-room');

      const leave = voice.getByRole('button', { name: 'Leave voice' });
      await tabTo(leave);
      await page.keyboard.press('Enter');
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
      await expect(join).toBeFocused();
      await expectClean({ page, watch, member: vw.alice });
    } finally {
      await closeAll(context);
      await closeAll(b.context);
    }
  });

  // Issue #600 (F08, F12): bob and carol join voice, so that with the page's
  // own person three are in voice, by push to talk, and nobody shares.
  async function twoInVoice(browser: import('@playwright/test').Browser) {
    const others = [await person(browser, 'bob'), await person(browser, 'carol')];
    for (const o of others) {
      await voiceRegion(o.page).getByRole('button', { name: 'Join voice' }).click();
      await expect(voiceRegion(o.page)).toContainText('Connected · #voice-room', { timeout: 30_000 });
      await chooseMicrophone(voiceRegion(o.page), 'push to talk');
    }
    return others;
  }

  // Issue #600: in a test of its own, About talking's notes before a share are
  // measured in Voice options; More about sharing moves to the full notes.
  test('on a desktop the About talking notes fit Voice options, and the full notes are one press away', async ({ browser }) => {
    const others = await twoInVoice(browser);
    try {
      for (const viewport of [{ width: 1440, height: 900 }, { width: 1280, height: 720 }]) {
        const size = `${String(viewport.width)}×${String(viewport.height)}`;
        const a = await person(browser, 'alice', { viewport });
        try {
          const voice = voiceRegion(a.page);
          await voice.getByRole('button', { name: 'Join voice' }).click();
          await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
          await chooseMicrophone(voice, 'push to talk');
          await expect(inVoiceList(voice).getByRole('listitem')).toHaveCount(3, { timeout: 15_000 });
          const more = voice.getByRole('button', { name: 'More about sharing' });
          // The talk key and sharing notes are behind About talking in Voice
          // options, closed to begin with (issue #3185).
          await expect(more, `${size}: Voice options is closed to begin with`).toBeHidden();
          await expect(voice.getByRole('button', { name: 'Hold to talk' })).toHaveAccessibleDescription(/^Talk key: .* It works only while this tab has focus/);
          await voice.getByRole('button', { name: 'Voice options' }).click();
          await expect(more, `${size}: the line about sharing shows once About talking is open`).toBeVisible();
          await expect(voice.locator('#voice-about-talking .talk-key-note')).toContainText(/^Talk key: .* It works only while this tab has focus/);
          // The line about sharing is one line (the issue's criterion). The
          // talk-key note beside it may wrap to a line of its own where fonts
          // are wider (CI), so the whole block is held to two lines.
          const { height, share, line } = await notesHeight(voice);
          expect(share, `${size}: the line about sharing is ${String(share)} px high, one line is ${String(line)} px`).toBeLessThanOrEqual(line + 1);
          expect(height, `${size}: the notes are ${String(height)} px high, two lines are ${String(2 * line)} px`).toBeLessThanOrEqual(2 * line + 8);

          await more.click();
          await expect(voice.getByRole('button', { name: 'Voice options', expanded: true })).toBeVisible();
          const about = voice.getByRole('region', { name: 'Sharing your screen' });
          await expect(about).toBeFocused();
          await expect(about).toContainText(/Sound: .*tab shares its (own )?sound/);
          await expect(about).toContainText('shows this page too, chat included');
          await voice.getByRole('button', { name: 'Leave voice' }).click();
          await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
        } finally {
          await closeAll(a.context);
        }
      }
    } finally {
      for (const o of others) await closeAll(o.context);
    }
  });

  // Issue #467: on a phone the voice panel, joined, fits the screen in both
  // microphone modes, and is worked by tapping. Issue #600 (F08): with three
  // in voice by push to talk and nobody sharing, the strip is at most 200 px
  // high and nothing in it needs scrolling to reach, and a conversation read
  // to its newest message still shows it after Join voice.
  test('on a phone the joined voice panel fits the screen and is worked by tapping', async ({ browser }) => {
    const others = await twoInVoice(browser);
    try {
      for (const [size, options] of phones) {
        const bodies = Array.from({ length: 30 }, (_, i) => `p600 ${size} line ${String(i + 1)}`);
        for (const body of bodies) {
          const request: PostMessageRequestV2 = { body };
          const r = await vw.api(vw.bob.token, 'POST', `/v2/channels/${vw.channel}/messages`, request);
          expect(r.status, `post ${body}`).toBe(201);
        }
        await phone(browser, size, options, bodies[bodies.length - 1] ?? '');
      }
      // The next test holds a presence frame that must list only Alice.
      await Promise.all(others.map((o) => leaveVoice(o)));
      for (const o of others) {
        await expect(inVoiceList(o.page, vw.channel).getByRole('listitem')).toHaveCount(0, { timeout: rosterBound });
      }
    } finally {
      for (const o of others) await closeAll(o.context);
    }
  });

  async function phone(browser: import('@playwright/test').Browser, size: string, options: BrowserContextOptions, last: string): Promise<void> {
    const a = await person(browser, 'alice', options);
    try {
      const voice = voiceRegion(a.page);
      const log = messages(a.page);
      const newest = log.getByRole('listitem').filter({ hasText: last });
      await expect(newest).toBeVisible();
      expect(await log.evaluate((el) => el.scrollHeight > el.clientHeight), `${size}: the conversation is longer than the log`).toBe(true);
      await expectInside(newest, log, `${size}: the newest message before joining voice`);
      await expectFits(a.page, `${size}: the lobby before joining voice`);
      // Not in voice there is no strip under Chat: Join voice is in the Voice
      // view (issue #929), and joining there changes neither the chat nor the
      // log's place.
      await expect(voice, `${size}: no strip under Chat before joining`).toBeHidden();
      await showView(a.page, 'Voice');
      await expectFits(a.page, `${size}: the Voice view before joining`);
      await voice.getByRole('button', { name: 'Join voice' }).tap();
      await expect(voice).toContainText('Connected · #', { timeout: 30_000 });
      // The open microphone is the default (issue #1244); this phone is of
      // push to talk first, so it taps the switch.
      await chooseMicrophone(voice, 'push to talk', 'tap');
      await expect(voice.getByRole('button', { name: 'Hold to talk' })).toBeVisible();
      // F18: no talk-key line shows on a touch screen.
      expect(await voice.locator('.talk-key-note:visible').count(), `${size}: no talk-key line on a phone`).toBe(0);
      await expect(inVoiceList(voice).getByRole('listitem')).toHaveCount(3, { timeout: 15_000 });
      await expectFits(a.page, `${size}: the Voice view, joined`);
      // Back under Chat the strip stays, one row of four controls (issue
      // #1028): where voice is, Hold to talk, Mute and Leave voice. The line
      // about sharing and the rest are the Voice view's.
      await showView(a.page, 'Chat');
      await expect(voice.getByRole('button', { name: 'Hold to talk' })).toBeVisible();
      await expect(voice.getByRole('button', { name: 'Leave voice' })).toBeVisible();
      await expect(voice.getByRole('button', { name: 'More about sharing' }), `${size}: the line about sharing is the Voice view's`).toBeHidden();
      await expectFits(a.page, `${size}: the voice panel, push to talk`);
      await expectInside(newest, log, `${size}: the newest message after joining voice`);
      const dock = await voice.evaluate((el) => {
        const d = el.parentElement;
        return d === null ? null : { height: d.getBoundingClientRect().height, scroll: d.scrollHeight, client: d.clientHeight };
      });
      if (dock === null) throw new Error('the voice panel is in no dock');
      // 64 px at every phone size (issue #1028; #600's bound was 200 px at
      // 390×844), and nothing in it needs scrolling.
      expect(dock.height, `${size}: the strip is ${String(dock.height)} px high`).toBeLessThanOrEqual(64);
      expect(dock.scroll, `${size}: the strip holds ${String(dock.scroll)} px in ${String(dock.client)}`).toBeLessThanOrEqual(dock.client);
      await voice.getByRole('button', { name: 'Mute' }).tap();
      await expect(voice.getByRole('button', { name: 'Unmute' })).toHaveAttribute('aria-pressed', 'true');
      // The state button opens the Voice view, which says so in words.
      await voice.getByRole('button', { name: 'In voice in #voice-room' }).tap();
      await expect(mainNav(a.page).getByRole('button', { name: 'Voice', exact: true })).toHaveAttribute('aria-current', 'page');
      await expect(voice).toContainText('Muted: not sending');
      await voice.getByRole('button', { name: 'Unmute' }).tap();
      await voice.getByRole('button', { name: 'Voice options' }).tap();
      await expectFits(a.page, `${size}: the voice panel with its options open`);
      await voice.getByLabel('Open microphone').tap();
      await expect(voice.getByRole('meter', { name: 'Microphone level' })).toBeVisible();
      await expectFits(a.page, `${size}: the voice panel, open microphone`);
      // With the open microphone the strip shows its level where Hold to talk
      // was, still one row.
      await showView(a.page, 'Chat');
      await expect(voice.getByRole('meter', { name: 'Microphone level' })).toBeVisible();
      const open = await a.page.locator('.dock').boundingBox();
      expect(open?.height ?? Infinity, `${size}: the strip, open microphone`).toBeLessThanOrEqual(64);
      await expectFits(a.page, `${size}: the strip, open microphone`);
      await showView(a.page, 'Voice');
      // The tap on Chat was a press outside Voice options, which closed it
      // (issue #2189): open it again for the choice back.
      const reopen = voice.getByRole('button', { name: 'Voice options' });
      if ((await reopen.getAttribute('aria-expanded')) !== 'true') await reopen.tap();
      await voice.getByLabel('Push to talk').tap();
      // As a sheet the panel covers the controls under it, Leave voice among
      // them: it is closed by its own Close first.
      const close = voice.getByRole('button', { name: 'Close' });
      if (await close.isVisible()) await close.tap();
      await voice.getByRole('button', { name: 'Leave voice' }).tap();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
    } finally {
      await closeAll(a.context);
    }
  }

  // Issue #584: Join voice and Watch only name the room they join, in full on
  // a desktop and read out in full on a phone; while another channel is on
  // screen, the channel voice is in is a button back to it, which on a phone
  // also brings it into the sideways row. Opening it joins nothing again.
  test('the strip names the room it joins, and the channel voice is in is a way back to it', async ({ browser }) => {
    // Channels of alice's after the voice world's, enough to push it off a
    // phone's row.
    const others = ['f04-book-club', 'f04-game-night', 'f04-after-hours', 'f04-film-club'];
    const done = async (what: string, call: Promise<{ status: number }>) => {
      const { status } = await call;
      expect(status >= 200 && status < 300, `${what}: status ${String(status)}`).toBe(true);
    };
    for (const name of others) {
      await done(`create ${name}`, vw.api(vw.operator, 'POST', '/v0/channels', { name }));
      await done(`add alice to ${name}`, vw.api(vw.operator, 'PUT', `/v1/channels/${name}/members/${String(vw.alice.id)}`));
    }
    const last = others[others.length - 1] ?? '';
    const sizes = [
      ['1440×900', { viewport: { width: 1440, height: 900 } }],
      ['1215×900 desktop layout', { viewport: { width: 1215, height: 900 } }],
      phones[0],
    ] as const satisfies readonly (readonly [string, BrowserContextOptions])[];
    for (const [size, options] of sizes) {
      const phone = options.viewport.width < 700;
      // Issue #2681: the order the leave depends on is made, not hoped for.
      // getUserMedia waits on a gate while it is set, so the page stays
      // connecting after LiveKit has answered. Once armed, the first frame
      // that lists a connection of alice's not seen before (the last size's
      // may still be listed for a pass) reaches the page, and every frame
      // after it is held until released, then delivered in order.
      let armed = false;
      let holding = false;
      const held: (() => void)[] = [];
      const stale = new Set<string>();
      const listings = (message: string): string[] => {
        try {
          const frame: unknown = JSON.parse(message);
          const rooms = typeof frame === 'object' && frame !== null && 'rooms' in frame && Array.isArray(frame.rooms) ? (frame.rooms as unknown[]) : [];
          return rooms.flatMap((room) => {
            const people = typeof room === 'object' && room !== null && 'participants' in room && Array.isArray(room.participants) ? (room.participants as unknown[]) : [];
            return people.flatMap((o) => (typeof o === 'object' && o !== null && 'principal_id' in o && o.principal_id === vw.alice.id && 'joined_at' in o && typeof o.joined_at === 'string' ? [o.joined_at] : []));
          });
        } catch {
          return [];
        }
      };
      const a = await person(browser, 'alice', options, async (page) => {
        await page.addInitScript(() => {
          const w = window as unknown as { conchMicGate?: Promise<void> };
          const devices = navigator.mediaDevices;
          const capture = devices.getUserMedia.bind(devices);
          devices.getUserMedia = async (constraints) => {
            if (w.conchMicGate !== undefined) await w.conchMicGate;
            return capture(constraints);
          };
        });
        await page.routeWebSocket(/\/v1\/voice\/(?:occupancy\/)?ws(?:\?|$)/, (ws) => {
          const server = ws.connectToServer();
          server.onMessage((message) => {
            if (holding) {
              held.push(() => { ws.send(message); });
              return;
            }
            const seen = typeof message === 'string' ? listings(message) : [];
            if (armed && seen.some((at) => !stale.has(at))) holding = true;
            else for (const at of seen) stale.add(at);
            ws.send(message);
          });
        });
      });
      const release = () => {
        holding = false;
        for (const send of held.splice(0)) send();
      };
      try {
        if (size === '1215×900 desktop layout') await drawDesktopStrip(a.page);
        const voice = voiceRegion(a.page);
        const press = (l: Locator) => (phone ? l.tap() : l.click());
        let sessions = 0;
        a.page.on('request', (r) => {
          if (r.method() === 'POST' && r.url().endsWith('/voice/session')) sessions++;
        });

        // On a phone Join voice is in the Voice view.
        await showView(a.page, 'Voice');
        const join = voice.getByRole('button', { name: 'Join voice in #voice-room', exact: true });
        const watch = voice.getByRole('button', { name: 'Watch only in #voice-room', exact: true });
        // Issue #2682: the hint follows Watch only across line wraps and
        // describes that action both in the lobby and after leaving voice.
        const expectWatchHint = async (when: string) => {
          const view = `${size} ${when}`;
          const description = 'Watch only: hear the room and see shares with your microphone off.';
          const hint = voice.locator('.voice-controls').getByText(description, { exact: true });
          await expect(voice.locator('.voice-state'), view).toHaveText('Not in voice');
          await expect(voice, view).not.toContainText('You hear the room');
          await expect(watch, view).toHaveAccessibleDescription(description);
          // Issue #3366: beside a desktop strip the words are the button's
          // tooltip and description, so the strip is one row. A phone has no
          // hover, and keeps them under the button.
          if (!phone) {
            await expect(watch, view).toHaveAttribute('title', description);
            await expectFits(a.page, view);
            return;
          }
          await expect(hint, view).toBeVisible();
          await expect(hint, view).toBeInViewport({ ratio: 1 });
          const buttonBox = await watch.boundingBox();
          const hintBox = await hint.boundingBox();
          if (buttonBox === null || hintBox === null) throw new Error(`${view}: Watch only and its hint must have boxes`);
          expect(Math.abs(hintBox.x - buttonBox.x), `${view}: the hint starts at Watch only's left edge`).toBeLessThanOrEqual(1);
          expect(hintBox.x + hintBox.width, `${view}: the hint fits in Watch only's column`).toBeLessThanOrEqual(buttonBox.x + buttonBox.width + 1);
          const gap = hintBox.y - (buttonBox.y + buttonBox.height);
          expect(gap, `${view}: the hint is below Watch only`).toBeGreaterThanOrEqual(0);
          expect(gap, `${view}: the hint is close to Watch only`).toBeLessThanOrEqual(16);
          await expectFits(a.page, view);
        };
        await expect(join, size).toBeEnabled();
        await expect(inVoiceList(a.page, vw.channel).getByRole('listitem'), `${size}: the room is empty before joining`).toHaveCount(0, { timeout: rosterBound });
        await expectWatchHint('in the lobby');
        // The verbs are always on screen, and so is the room's name: on a
        // phone, in the Voice view, which has the room for it (issue #929).
        for (const [button, verb] of [[join, 'Join voice'], [watch, 'Watch only']] as const) {
          await expect(button, size).toBeVisible();
          await expect(button, size).toContainText(verb);
          const box = await button.getByText('in #voice-room', { exact: true }).boundingBox();
          expect(box?.width ?? 0, `${size}: the room's name is shown`).toBeGreaterThan(40);
        }
        // N08: one space between the verb and the room, not a space and a
        // margin: the gap is the width of a single space character.
        for (const button of [join, watch]) {
          const gap = await button.evaluate((el) => {
            const text = el.querySelector('.btn-text');
            const dest = el.querySelector('.dest');
            const first = text?.firstChild;
            if (text === null || dest === null || first === null || first === undefined || first.textContent === null) return null;
            const words = first.textContent;
            const range = document.createRange();
            range.setStart(first, 0);
            range.setEnd(first, words.trimEnd().length);
            const end = range.getBoundingClientRect();
            range.setStart(first, words.length - 1);
            range.setEnd(first, words.length);
            const space = range.getBoundingClientRect().width;
            const room = dest.getBoundingClientRect();
            return { text: words, space, gap: room.left - end.right, sameLine: Math.abs(room.top - end.top) < end.height };
          });
          expect(gap, `${size}: the button's text and room are measurable`).not.toBeNull();
          if (gap === null) continue;
          expect(gap.text.endsWith(' ') && !gap.text.endsWith('  '), `${size}: one space in the text`).toBe(true);
          // On a phone the room may wrap to a line of its own; wide, it follows the verb.
          if (!phone) {
            expect(gap.sameLine, `${size}: the room follows the verb on its line`).toBe(true);
            expect(gap.gap, `${size}: one space between the verb and the room`).toBeLessThanOrEqual(gap.space + 1);
          }
        }
        // F17: the verb and the room read as one run of text, never as two
        // columns side by side: the verb stays on one line, and the verb and
        // the room are one item of the button.
        if (phone) {
          for (const button of [join, watch]) {
            const parts = await button.evaluate((el) => {
              const text = el.querySelector('.btn-text');
              const dest = el.querySelector('.dest');
              const first = text?.firstChild;
              if (text === null || dest === null || first === null || first === undefined) return null;
              const range = document.createRange();
              range.selectNodeContents(first);
              const verb = range.getBoundingClientRect();
              const room = dest.getBoundingClientRect();
              return { verbHeight: verb.height, roomHeight: room.height, items: [...el.children].filter((c) => c.tagName !== 'svg').length, line: parseFloat(getComputedStyle(text).lineHeight) || verb.height };
            });
            expect(parts, `${size}: the button's text and room are one item`).not.toBeNull();
            if (parts === null) continue;
            expect(parts.verbHeight, `${size}: the verb is one line, not a column of its own`).toBeLessThan(parts.line * 1.5);
            expect(parts.items, `${size}: the words are one item of the button`).toBe(1);
          }
        }

        // Presence lists alice once, while the page is still connecting (its
        // microphone held): the frame the leave below depends on. Nothing
        // after it reaches the page until the leave has been looked at.
        await a.page.evaluate(() => {
          const w = window as unknown as { conchMicGate?: Promise<void>; conchMicOpen?: () => void };
          w.conchMicGate = new Promise((resolve) => {
            w.conchMicOpen = resolve;
          });
        });
        armed = true;
        await press(join);
        await expect.poll(() => holding, { message: `${size}: presence lists this connection of alice's while it connects`, timeout: 30_000 }).toBe(true);
        await expect(voice).not.toContainText('Connected · #voice-room');
        await a.page.evaluate(() => {
          const w = window as unknown as { conchMicGate?: Promise<void>; conchMicOpen?: () => void };
          w.conchMicGate = undefined;
          w.conchMicOpen?.();
        });
        await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
        // On the voice channel, its name is text: there is nowhere to go.
        await expect(voice.getByRole('button', { name: '#voice-room', exact: true })).toHaveCount(0);
        expect(sessions, `${size}: one voice session for the join`).toBe(1);

        // Browsing never moves voice; the strip offers the way back. On a
        // phone the channel is chosen in Channels, which returns to Chat; the
        // strip under Chat names the voice channel on its state button, which
        // opens the Voice view, where the way back is (issue #1028).
        if (phone) await showView(a.page, 'Channels');
        await press(channelButton(a.page, last));
        if (phone) await showView(a.page, 'Chat');
        await expect(conversation(a.page).getByRole('heading', { name: last })).toBeVisible();
        if (phone) await press(voice.getByRole('button', { name: 'In voice in #voice-room', exact: true }));
        const back = voice.getByRole('button', { name: '#voice-room', exact: true });
        await expect(back).toBeVisible();
        await expect(voice).toContainText('Connected · #voice-room');

        await press(back);
        if (phone) await showView(a.page, 'Channels');
        await expect(channelButton(a.page, vw.channel)).toHaveAttribute('aria-current', 'true');
        if (phone) {
          // N08: the open channel's button is wholly on screen, with nothing
          // drawn over its right edge (the row and its fade are gone, #929).
          const open = channelButton(a.page, vw.channel);
          await expect(open).toBeInViewport({ ratio: 1 });
          const box = await open.boundingBox();
          const width = a.page.viewportSize()?.width ?? 0;
          expect(box !== null && box.x >= 0 && box.x + box.width <= width, `${size}: the open channel's button lies inside the screen`).toBe(true);
          const covered = await open.evaluate((el) => {
            const r = el.getBoundingClientRect();
            const top = document.elementFromPoint(r.right - 2, r.top + r.height / 2);
            return top !== null && !el.contains(top) && top !== el;
          });
          expect(covered, `${size}: nothing sits over the open channel's right edge`).toBe(false);
        }
        if (phone) await showView(a.page, 'Chat');
        await expect(conversation(a.page).getByRole('heading', { name: vw.channel })).toBeVisible();
        // Still the same connection: connected all along, and no new session.
        if (phone) await showView(a.page, 'Voice');
        await expect(voice).toContainText('Connected · #voice-room');
        await expect(voice).not.toContainText('Reconnecting');
        await expect(back).toHaveCount(0);
        // Presence lists alice: the phone's roster names her; beside the
        // channel list the strip says how many (#3365), the list's rows
        // following the occupancy feed, which this test holds.
        if (phone) await expect(inVoiceList(voice)).toContainText(a.member.name);
        else await expect(voice.locator('.voice-count-line')).toHaveText('1 in voice');
        expect(sessions, `${size}: no new voice session`).toBe(1);
        await expectFits(a.page, `${size}: the strip after going back`);

        // Issue #2681: presence listed alice once, while the page was still
        // connecting, and has said nothing since. The strip drops her the
        // moment it says Not in voice, and the controls do not move up under
        // the hint's measurement when the server catches up.
        const leaving = voice.evaluate((region) => new Promise<boolean>((resolve) => {
          const look = () => {
            if (region.textContent.includes('Not in voice')) resolve(region.querySelector('#voice-roster') !== null);
            else requestAnimationFrame(look);
          };
          look();
        }));
        await press(voice.getByRole('button', { name: 'Leave voice' }));
        expect(await leaving, `${size}: the roster still lists alice as the strip says Not in voice`).toBe(false);
        release();
        await expect(voice.getByRole('list', { name: /in voice/ })).toHaveCount(0, { timeout: 10_000 });
        await showView(a.page, 'Voice');
        await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
        await expectWatchHint('after leaving voice');
      } finally {
        await closeAll(a.context);
      }
    }
  });

  test('the Watch only hint fits the dock for a long channel name on a narrow tablet', async ({ browser }) => {
    const name = `voice-${'w'.repeat(94)}`;
    const made = await vw.api(vw.operator, 'POST', '/v0/channels', { name });
    expect(made.status).toBe(201);
    const added = await vw.api(vw.operator, 'PUT', `/v1/channels/${name}/members/${String(vw.alice.id)}`);
    expect(added.status).toBe(204);

    const a = await person(browser, 'alice', { viewport: { width: 700, height: 900 } });
    try {
      await channelButton(a.page, name).click();
      const voice = voiceRegion(a.page);
      const watch = voice.getByRole('button', { name: `Watch only in #${name}`, exact: true });
      await expect(watch).toBeEnabled();
      await expect(watch).toBeInViewport({ ratio: 1 });
      // One row (issue #3366): the hint is the button's description.
      await expect(watch).toHaveAccessibleDescription('Watch only: hear the room and see shares with your microphone off.');
      const overflow = await a.page.locator('.dock').evaluate((dock) => dock.scrollWidth - dock.clientWidth);
      expect(overflow, 'the voice dock has no horizontal overflow').toBe(0);
    } finally {
      await closeAll(a.context);
    }
  });

  // Issue #585 (F02): the roster of a channel not joined is live. Bob watches
  // the strip without joining; alice joining and leaving shows within the
  // poller's worst case (rosterBound), with no channel opened again. Bob's
  // page holds one presence socket all along, and asks for no session, no
  // device and no LiveKit connection.
  test('the roster of a channel not joined shows people arriving and leaving', async ({ browser }) => {
    // Each presence socket bob's page opens: its channel, and whether it is
    // still open.
    const sockets: { channel: string | null; open: boolean }[] = [];
    let sessions = 0;
    const b = await person(browser, 'bob', undefined, (page) => {
      page.on('websocket', (ws) => {
        const url = new URL(ws.url());
        if (url.pathname !== '/v1/voice/ws') return;
        const s = { channel: url.searchParams.get('channel'), open: true };
        sockets.push(s);
        ws.on('close', () => {
          s.open = false;
        });
      });
      page.on('request', (r) => {
        if (r.url().endsWith('/voice/session')) sessions++;
      });
    });
    const a = await person(browser, 'alice');
    try {
      const bob = voiceRegion(b.page);
      const alice = voiceRegion(a.page);
      const listed = inVoiceList(bob).getByText('alice', { exact: true });
      // Live before anyone joins, and alice from another test is gone.
      await expect(bob.getByRole('button', { name: 'Join voice in #voice-room', exact: true })).toBeEnabled();
      await expect(listed).toHaveCount(0, { timeout: 60_000 });
      const opened = sockets.length;

      await alice.getByRole('button', { name: 'Join voice' }).click();
      await expect(alice).toContainText('Connected · #voice-room', { timeout: 30_000 });
      await expect(listed).toHaveCount(1, { timeout: rosterBound });
      await expect(bob).toContainText('Not in voice');

      await alice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(alice).toContainText('Not in voice', { timeout: 10_000 });
      await expect(listed).toHaveCount(0, { timeout: rosterBound });

      // One presence socket, for the channel on screen, all along: none
      // opened again for alice's coming and going.
      expect(sockets.length, 'presence sockets opened while alice came and went').toBe(opened);
      expect(sockets.filter((s) => s.open).map((s) => s.channel), 'presence sockets open').toEqual([vw.channel]);
      expect(sessions, 'voice sessions bob asked for').toBe(0);
      expect(await b.page.evaluate(() => (window as unknown as { __pcs: RTCPeerConnection[] }).__pcs.length), 'peer connections on bob\'s page').toBe(0);
      await expectClean(b);
    } finally {
      await closeAll(a.context);
      await closeAll(b.context);
    }
  });

  test('P2681 leaving voice updates the local roster immediately and clears the watcher’s notice on departure', async ({ browser }) => {
    test.setTimeout(120_000);
    let holdFeeds = false;
    const people: Someone[] = [];
    const desktop = { viewport: { width: 1440, height: 900 } };
    try {
      const a = await person(browser, 'alice', desktop, async (page) => {
        // Let the real feeds reach three people, then keep their last frames
        // on alice's page so the local assertions cannot pass on a server push.
        await page.routeWebSocket(/\/v1\/voice\/(?:occupancy\/)?ws(?:\?|$)/, (ws) => {
          const server = ws.connectToServer();
          server.onMessage((message) => { if (!holdFeeds) ws.send(message); });
        });
      });
      people.push(a);
      const b = await person(browser, 'bob', desktop, async (page) => {
        await page.clock.install();
      });
      people.push(b);
      const c = await person(browser, 'carol', desktop);
      people.push(c);
      for (const who of people) await joinVoice(who, 'Join voice');

      const alice = voiceRegion(a.page);
      const sidebar = (page: Page) => page.getByRole('navigation', { name: 'Channels' });
      const sidebarRoster = (page: Page) => sidebar(page).getByRole('list', { name: `In voice in #${vw.channel}` });
      // Beside the channel list its rows are who is in voice (#3365).
      await expect(sidebarRoster(a.page)).toContainText('alice', { timeout: rosterBound });
      await expect(alice.getByRole('list', { name: / in voice$/ })).toHaveCount(0);
      await expect(sidebar(a.page).getByRole('img', { name: '3 in voice' })).toBeVisible({ timeout: rosterBound });
      await expect(sidebarRoster(a.page).getByRole('button', { name: 'alice', exact: true })).toBeVisible();
      await expect(sidebarRoster(b.page)).toContainText('alice', { timeout: rosterBound });

      await alice.getByRole('button', { name: 'Share screen' }).click();
      await b.page.locator('.call-share').filter({ hasText: 'alice · LIVE' }).getByRole('button', { name: 'Watch stream' }).click();
      await expect(b.page.getByRole('region', { name: 'Shared screen' })).toBeVisible();
      // Keep the notice's timer from expiring while we wait for the server to
      // publish the departure. The WebSocket still delivers frames.
      await b.page.clock.pauseAt(new Date((await b.page.evaluate(() => Date.now())) + 3_000));
      await alice.getByRole('button', { name: 'Stop sharing' }).click();
      const notice = b.page.getByText('alice stopped sharing.', { exact: true });
      await expect(notice).toBeVisible({ timeout: rosterBound });

      holdFeeds = true;
      const leftAt = Date.now();
      await alice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(alice.getByText('Not in voice', { exact: true })).toBeVisible({ timeout: 10_000 });
      await expect(sidebar(a.page).getByRole('img', { name: '2 in voice' })).toBeVisible();
      await expect(sidebarRoster(a.page).getByRole('button')).toHaveText(['bob', 'carol']);

      // Bob learns of the leave only from the server: LiveKit drops alice's
      // connection, and the poller's next pass (at most 1.5 s on) pushes the
      // new presence. The lag is recorded, for the issue (#2681).
      await expect(sidebarRoster(b.page)).not.toContainText('alice', { timeout: rosterBound });
      test.info().annotations.push({ type: 'bob-presence-lag-ms', description: String(Date.now() - leftAt) });
      await expect(sidebar(b.page).getByRole('img', { name: '2 in voice' })).toBeVisible({ timeout: rosterBound });
      await expect(sidebarRoster(b.page).getByRole('button', { name: 'alice', exact: true })).toHaveCount(0);
      await expect(notice).toHaveCount(0);
    } finally {
      for (const who of people) await closeAll(who.context);
    }
  });

  // Issue #588 (F05): in voice in one channel and reading another, the
  // roster's names come from the channel voice is in. The channel alice reads
  // has her and the operator only; bob, the screen he shares, and someone who
  // joins while she reads it are still named.
  test('the roster names the people of the channel voice is in, read from another channel', async ({ browser }) => {
    const other = 'f05-alone';
    const done = async (what: string, call: Promise<{ status: number }>) => {
      const { status } = await call;
      expect(status >= 200 && status < 300, `${what}: status ${String(status)}`).toBe(true);
    };
    await done(`create ${other}`, vw.api(vw.operator, 'POST', '/v0/channels', { name: other }));
    await done(`add alice to ${other}`, vw.api(vw.operator, 'PUT', `/v1/channels/${other}/members/${String(vw.alice.id)}`));
    const dana = await vw.addMember('dana');
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    const d = await browser.newContext();
    try {
      const alice = voiceRegion(a.page);
      const bob = voiceRegion(b.page);
      await alice.getByRole('button', { name: 'Join voice' }).click();
      await bob.getByRole('button', { name: 'Join voice' }).click();
      for (const v of [alice, bob]) await expect(v).toContainText('Connected · #voice-room', { timeout: 30_000 });

      await channelButton(a.page, other).click();
      await expect(conversation(a.page).getByRole('heading', { name: other })).toBeVisible();
      const roster = inVoiceList(alice);
      await expect(roster).toContainText(a.member.name);
      await expect(roster).toContainText('bob');
      await expect(roster).not.toContainText(/Member \d+/);

      // bob's share is announced by his name: his stream's tile on alice's
      // stage (voice-multi-share.md §7.1: every live stream is a tile, and
      // the in-voice "is sharing a screen" line went with the one-share rule).
      await bob.getByRole('button', { name: 'Share screen' }).click();
      const tile = a.page.locator('.call-share').filter({ hasText: 'bob · LIVE' });
      await expect(tile).toBeVisible({ timeout: 15_000 });
      await expect(tile).not.toContainText(/Member \d+/);
      await expect(alice).not.toContainText(/Member \d+/);
      await bob.getByRole('button', { name: 'Stop sharing' }).click();

      // Someone who joins while alice reads the other channel is named within
      // 3 s of appearing.
      const page = await d.newPage();
      await signIn(page, vw, dana.token, dana.name);
      await channelButton(page, vw.channel).click();
      await voiceRegion(page).getByRole('button', { name: 'Join voice' }).click();
      await expect(roster.getByRole('listitem')).toHaveCount(3, { timeout: 30_000 });
      await expect(roster).toContainText('dana', { timeout: 3000 });
      await expect(roster).not.toContainText(/Member \d+/);
    } finally {
      await closeAll(d);
      await closeAll(a.context);
      await closeAll(b.context);
    }
  });

  // Issue #596 (F01): where people are talking is seen from any channel.
  // kim is in voice in #f01-game-night; lee reads #f01-books and max
  // #f01-chess. Each list counts the people in #f01-game-night's voice, and
  // each strip says where they are, within 3 s of kim joining and of her
  // leaving. max's Open button opens the channel and joins nothing. Three
  // people and three channels of this test's own, made through the API, so
  // no other test's voice moves these counts.
  //
  // Issue #1103: each list also names kim under #f01-game-night, from
  // another channel, within the same 3 s; lee's click on her name opens the
  // channel and joins nothing.
  test('people in voice in one channel are seen from the others, by name, and opening that channel joins nothing', async ({ browser }) => {
    const must = async (what: string, call: Promise<{ status: number; text: string }>): Promise<unknown> => {
      const r = await call;
      expect(r.status >= 200 && r.status < 300, `${what}: status ${String(r.status)}`).toBe(true);
      return r.text === '' ? null : (JSON.parse(r.text) as unknown);
    };
    const room = 'f01-game-night';
    const reading = { lee: 'f01-books', max: 'f01-chess' } as const;
    for (const name of [room, reading.lee, reading.max]) await must(`create ${name}`, vw.api(vw.operator, 'POST', '/v0/channels', { name }));
    const human = async (name: string, channels: readonly string[]) => {
      const made = (await must(`create ${name}`, vw.api(vw.operator, 'POST', '/v0/principals', { kind: 'human', name }))) as { principal: { id: number } };
      const cred = (await must(`credential for ${name}`, vw.api(vw.operator, 'POST', `/v1/principals/${String(made.principal.id)}/credentials`, { label: name }))) as { token: string };
      for (const c of channels) await must(`add ${name} to ${c}`, vw.api(vw.operator, 'PUT', `/v1/channels/${c}/members/${String(made.principal.id)}`));
      vw.addSecret(cred.token);
      return { id: made.principal.id, name, token: cred.token };
    };
    const kim = await human('f01-kim', [room]);
    const leeMember = await human('f01-lee', [room, reading.lee]);
    const maxMember = await human('f01-max', [room, reading.max]);

    // What a reader's page asked for: each occupancy socket, each voice
    // session, and each device.
    const open = async (m: { name: string; token: string }, channel: string) => {
      const context = await browser.newContext();
      const page = await context.newPage();
      const seen = { occupancy: 0, sessions: 0 };
      page.on('websocket', (ws) => {
        if (new URL(ws.url()).pathname === '/v1/voice/occupancy/ws') seen.occupancy++;
      });
      page.on('request', (r) => {
        if (r.url().endsWith('/voice/session')) seen.sessions++;
      });
      const watch = await watchPage(page, vw);
      await page.addInitScript(keepConnections);
      await page.addInitScript(() => {
        const w = window as unknown as { __devices: number };
        w.__devices = 0;
        const devices = navigator.mediaDevices as MediaDevices | undefined;
        if (devices === undefined) return;
        const original = devices.getUserMedia.bind(devices);
        devices.getUserMedia = (c?: MediaStreamConstraints) => {
          w.__devices++;
          return original(c);
        };
      });
      await signIn(page, vw, m.token, m.name);
      await channelButton(page, channel).click();
      await expect(conversation(page).getByRole('heading', { name: channel })).toBeVisible();
      return { context, page, watch, member: m, seen };
    };
    const k = await open(kim, room);
    const lee = await open(leeMember, reading.lee);
    const max = await open(maxMember, reading.max);
    const nav = (page: Page) => page.getByRole('navigation', { name: 'Channels' });
    const mark = (page: Page) => nav(page).getByRole('img', { name: / in voice$/ });
    // The names under a channel (issue #1103).
    const named = (page: Page) => nav(page).getByRole('list', { name: `In voice in #${room}` });
    // The strip's line "N in voice in #x", with its Open button.
    const elsewhere = (page: Page) => voiceRegion(page).locator('.voice-elsewhere');
    try {
      for (const r of [lee, max]) {
        await expect(mark(r.page)).toHaveCount(0);
        await expect(nav(r.page).getByRole('list', { name: /^In voice in/ })).toHaveCount(0);
        await expect(elsewhere(r.page)).toHaveCount(0);
      }

      await voiceRegion(k.page).getByRole('button', { name: 'Join voice' }).click();
      await expect(voiceRegion(k.page)).toContainText(`Connected · #${room}`, { timeout: 30_000 });
      for (const r of [lee, max]) {
        // The count is beside the channel's button, which keeps its name.
        await expect(mark(r.page)).toHaveAccessibleName('1 in voice', { timeout: 3000 });
        await expect(nav(r.page).getByRole('listitem').filter({ has: r.page.getByRole('img', { name: / in voice$/ }) })).toContainText(room);
        await expect(channelButton(r.page, room)).toHaveAccessibleName(room);
        await expect(elsewhere(r.page)).toHaveText(`1 in voice in #${room} Open #${room}`, { timeout: 3000 });
        // N08: the Open button looks like a button: a visible border and a fill.
        const look = await elsewhere(r.page).getByRole('button').evaluate((el) => {
          const c = getComputedStyle(el);
          return { border: c.borderTopColor, width: c.borderTopWidth, fill: c.backgroundColor };
        });
        expect(look.width, 'the Open button has a border').not.toBe('0px');
        expect(look.border, 'the Open button border is drawn').not.toBe('rgba(0, 0, 0, 0)');
        expect(look.fill, 'the Open button has a fill').not.toBe('rgba(0, 0, 0, 0)');
        // kim, by name, nested under the channel, from a channel she is not
        // in; nobody under the others.
        await expect(named(r.page).getByRole('listitem')).toHaveText([kim.name], { timeout: 3000 });
        await expect(nav(r.page).getByRole('list', { name: /^In voice in/ })).toHaveCount(1);
      }
      // kim sees herself by her own name.
      await expect(named(k.page).getByRole('listitem')).toHaveText([kim.name], { timeout: 3000 });

      // max opens it from the strip: the channel opens, and voice does not.
      await voiceRegion(max.page).getByRole('button', { name: `Open #${room}`, exact: true }).click();
      await expect(conversation(max.page).getByRole('heading', { name: room })).toBeVisible();
      await expect(voiceRegion(max.page)).toContainText('Not in voice');
      await expect(inVoiceList(max.page)).toContainText(kim.name);
      await expect(voiceRegion(max.page).getByRole('button', { name: `Join voice in #${room}`, exact: true })).toBeEnabled();
      // Its people are the roster now, not the line.
      await expect(elsewhere(max.page)).toHaveCount(0);

      // lee opens it from kim's name in the list: the same, and no join.
      await named(lee.page).getByRole('button', { name: kim.name, exact: true }).click();
      await expect(conversation(lee.page).getByRole('heading', { name: room })).toBeVisible();
      await expect(voiceRegion(lee.page)).toContainText('Not in voice');
      await expect(voiceRegion(lee.page).getByRole('button', { name: `Join voice in #${room}`, exact: true })).toBeEnabled();
      await expect(named(lee.page).getByRole('listitem')).toHaveText([kim.name]);
      await channelButton(lee.page, reading.lee).click();
      await expect(conversation(lee.page).getByRole('heading', { name: reading.lee })).toBeVisible();

      // kim leaves; lee's list and strip say so within 3 s.
      await voiceRegion(k.page).getByRole('button', { name: 'Leave voice' }).click();
      await expect(voiceRegion(k.page)).toContainText('Not in voice', { timeout: 10_000 });
      await expect(mark(lee.page)).toHaveCount(0, { timeout: 3000 });
      await expect(named(lee.page)).toHaveCount(0, { timeout: 3000 });
      await expect(elsewhere(lee.page)).toHaveCount(0, { timeout: 3000 });

      // Seeing it asked for nothing of voice: no session, no device, no
      // LiveKit connection; and one occupancy socket a page all along.
      for (const r of [lee, max]) {
        expect(r.seen.sessions, `voice sessions ${r.member.name} asked for`).toBe(0);
        expect(r.seen.occupancy, `occupancy sockets ${r.member.name}'s page opened`).toBe(1);
        expect(await r.page.evaluate(() => (window as unknown as { __devices: number }).__devices), `devices ${r.member.name}'s page asked for`).toBe(0);
        expect(await r.page.evaluate(() => (window as unknown as { __pcs: RTCPeerConnection[] }).__pcs.length), `peer connections on ${r.member.name}'s page`).toBe(0);
        await expectClean(r);
      }
    } finally {
      await closeAll(k.context);
      await closeAll(lee.context);
      await closeAll(max.context);
    }
  });

  // Issue #599 (F21): the other person sees a push-to-talk talker as
  // "speaking", as they do one on the open microphone. "speaking" is
  // LiveKit's own speaker detection, which needs the sound at -35 dBov or
  // louder for 40% of each 400 ms; this suite's steady tone is, and so the
  // talker shows within 3 s of the press (the track opens at most a second
  // after it), and stays while the key is held. The audit saw no "speaking"
  // because it ran on Chromium's default fake microphone, a short beep every
  // half second, loud enough for about a sixth of the time: "speaking" then
  // shows only now and then, in either mode. Two people of their own,
  // so no other test's audit trail sees their presses.
  //
  // expectHeld checks that what shows is still there at every look, four a
  // second, for ms.
  // Speaking, as the channel list's row says it beside the list (#3365) and
  // the roster's chip on a phone: the class that draws the ring.
  const speakingClass = /(^|\s)speaking(\s|$)/;
  async function expectHeld(what: Locator, ms: number): Promise<void> {
    const until = Date.now() + ms;
    while (Date.now() < until) {
      expect(await what.getAttribute('class'), `speaking held for ${String(ms)} ms`).toMatch(speakingClass);
      await new Promise((r) => setTimeout(r, 250));
    }
  }

  test('a push-to-talk talker shows as speaking to the other person, as on the open microphone', async ({ browser }) => {
    const people = [await vw.addMember('ivy'), await vw.addMember('jon')];
    const contexts = [await browser.newContext(), await browser.newContext()];
    try {
      const [talker, listener] = await Promise.all(
        people.map(async (m, i) => {
          const context = contexts[i];
          if (context === undefined) throw new Error('no context');
          await rememberPushToTalk(context);
          const page = await context.newPage();
          await signIn(page, vw, m.token, m.name);
          await channelButton(page, vw.channel).click();
          const voice = voiceRegion(page);
          await voice.getByRole('button', { name: 'Join voice' }).click();
          await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
          await chooseMicrophone(voice, 'push to talk');
          return { page, voice };
        }),
      );
      if (talker === undefined || listener === undefined) throw new Error('no people');
      const heard = inVoiceList(listener.page).getByRole('listitem').filter({ hasText: 'ivy' });
      await expect(heard).toBeVisible({ timeout: 15_000 });
      await expect(heard).not.toHaveClass(speakingClass);

      await talker.page.getByRole('heading', { name: 'Conch' }).click();
      await talker.page.keyboard.down('Backquote');
      await expect(heard).toHaveClass(speakingClass, { timeout: 3000 });
      // And held while the key is: on the beep it comes and goes.
      await expectHeld(heard, 2000);
      await talker.page.keyboard.up('Backquote');
      await expect(heard).not.toHaveClass(speakingClass, { timeout: 5000 });

      await talker.voice.getByRole('button', { name: 'Voice options' }).click();
      await talker.voice.getByLabel('Open microphone').check();
      await expect(heard).toHaveClass(speakingClass, { timeout: 10_000 });
      await expectHeld(heard, 2000);
      await talker.voice.getByLabel('Push to talk').check();
      await expect(heard).not.toHaveClass(speakingClass, { timeout: 5000 });
      for (const p of [talker, listener]) {
        await p.voice.getByRole('button', { name: 'Leave voice' }).click();
        await expect(p.voice).toContainText('Not in voice', { timeout: 10_000 });
      }
    } finally {
      for (const c of contexts) await closeAll(c);
    }
  });

  // Issue #1244: a browser that never chose joins in the open microphone,
  // which transmits when it hears speech with no key held (Chromium's fake
  // microphone plays a steady tone); the switch in the voice bar goes to push
  // to talk, and that choice, and then the choice back, are the browser's: a
  // reload and a rejoin find each.
  test('a fresh browser joins in the open microphone, and the choice of mode is kept across a reload', async ({ browser }) => {
    const listener = await vw.addMember('ned');
    const talker = await vw.addMember('opal');
    const b = await person(browser, listener);
    const heard = inVoiceList(b.page);
    const a = await person(browser, talker, undefined, undefined, 'unchosen');
    try {
      await voiceRegion(b.page).getByRole('button', { name: 'Join voice' }).click();
      await expect(voiceRegion(b.page)).toContainText('Connected · #voice-room', { timeout: 30_000 });
      await chooseMicrophone(voiceRegion(b.page), 'push to talk');

      const voice = voiceRegion(a.page);
      const toggle = voice.getByRole('button', { name: 'Open mic', exact: true });
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
      await expect(toggle).toHaveAttribute('aria-pressed', 'true');
      await expect(voice.getByRole('meter', { name: 'Microphone level' })).toBeVisible();
      await expect(voice.getByRole('button', { name: 'Hold to talk' })).toHaveCount(0);
      // No key is held: the tone opens the gate, and the other page says so.
      await expect(rosterChip(heard, 'opal')).toHaveCount(1, { timeout: 20_000 });

      // One tap to push to talk: silent, and Hold to talk is there.
      await toggle.click();
      await expect(toggle).toHaveAttribute('aria-pressed', 'false');
      await expect(voice.getByRole('button', { name: 'Hold to talk' })).toBeVisible();
      await expect(rosterChip(heard, 'opal')).toHaveCount(0, { timeout: 15_000 });

      // A reload and a rejoin keep it.
      await a.page.reload();
      await channelButton(a.page, vw.channel).click();
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
      await expect(toggle).toHaveAttribute('aria-pressed', 'false');
      await expect(voice.getByRole('button', { name: 'Hold to talk' })).toBeVisible();
      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
      await expect(toggle).toHaveAttribute('aria-pressed', 'false');

      // And so does the choice back, in Voice options too.
      await toggle.click();
      await expect(toggle).toHaveAttribute('aria-pressed', 'true');
      await a.page.reload();
      await channelButton(a.page, vw.channel).click();
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
      await expect(toggle).toHaveAttribute('aria-pressed', 'true');
      await voice.getByRole('button', { name: 'Voice options' }).click();
      await expect(voice.getByLabel('Open microphone')).toBeChecked();
      for (const p of [a, b]) {
        await voiceRegion(p.page).getByRole('button', { name: 'Leave voice' }).click();
        await expect(voiceRegion(p.page)).toContainText('Not in voice', { timeout: 10_000 });
      }
    } finally {
      await closeAll(a.context);
      await closeAll(b.context);
    }
  });

  // Issue #1792: on an iPhone in Safari voice joined for a second and dropped,
  // for ever, because the level meter's audio context was refused and that
  // ended the connect. Only the meter's context is made to fail here (it is
  // the one that makes an analyser; LiveKit's own do not): the join must stay,
  // the page must say why the open microphone is shut, and push to talk still
  // works. Tagged @voice because WebKit, the browser of the report, has no
  // fake microphone to join with; the same defect is reproduced on Chromium.
  test('@voice a level meter the browser will not start leaves voice connected, and the open microphone says it needs one', async ({ browser }) => {
    const member = await vw.addMember('pia');
    const refuseMeter = async (page: Page): Promise<void> => {
      await page.addInitScript(() => {
        const w = window as unknown as { meterRefused: number };
        w.meterRefused = 0;
        AudioContext.prototype.createAnalyser = function createAnalyser(): AnalyserNode {
          w.meterRefused++;
          throw new DOMException('refused for the test', 'NotSupportedError');
        };
      });
    };
    const a = await person(browser, member, undefined, refuseMeter, 'unchosen');
    try {
      const voice = voiceRegion(a.page);
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
      // The open microphone is the default, and says what it lacks.
      await expect(voice.getByRole('button', { name: 'Open mic', exact: true })).toHaveAttribute('aria-pressed', 'true');
      await expect(voice).toContainText('Open microphone needs the level meter');
      expect(await a.page.evaluate(() => (window as unknown as { meterRefused: number }).meterRefused)).toBeGreaterThan(0);
      // The old behaviour dropped within about a second and retried after 1 s.
      // A few seconds on, it is still the one connection.
      await a.page.waitForTimeout(5000);
      await expect(voice).toContainText('Connected · #voice-room');
      await expect(voice).not.toContainText('trying again');
      await expect(voice).not.toContainText('Reconnecting');
      // Push to talk is unaffected.
      await voice.getByRole('button', { name: 'Open mic', exact: true }).click();
      await expect(voice.getByRole('button', { name: 'Hold to talk' })).toBeVisible();
      await expect(voice).not.toContainText('needs the level meter');
      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
    } finally {
      await closeAll(a.context);
    }
  });

  // Issue #1794: on an iPhone in Safari, as the issue reads it, an
  // AudioContext made outside a tap starts suspended and cannot be resumed
  // there, so a meter made after the join reads silence: the open microphone
  // never hears anyone. Chromium lets any page run one, so the init script
  // makes it behave as the issue assumes Safari does: a
  // context made outside a click is suspended, and a resume outside a click
  // never settles. Every context is recorded with whether it was made in a
  // click. The page must make the meter's inside the Join click, and the
  // meter must then read the fake microphone's tone.
  test('@voice the level meter\'s audio context is made in the Join click, so a browser that suspends the rest still hears the open microphone', async ({ browser }) => {
    const member = await vw.addMember('quinn');
    const likeSafari = async (page: Page): Promise<void> => {
      await page.addInitScript(() => {
        interface Seen {
          gesture: boolean;
          // Whether it made an analyser: the meter's context is the one that does
          // (LiveKit makes contexts of its own, outside any click).
          analyser: boolean;
        }
        const w = window as unknown as { seen: Seen[] };
        w.seen = [];
        let inClick = false;
        // Capture runs before the page's handler, bubble after it.
        // A handler that stops propagation never reaches the bubble listener,
        // so the flag is also cleared on a timer.
        window.addEventListener('click', () => { inClick = true; setTimeout(() => { inClick = false; }, 0); }, true);
        window.addEventListener('click', () => { inClick = false; }, false);
        const Real = window.AudioContext;
        const made = new WeakMap<object, boolean>();
        class Strict extends Real {
          private readonly entry: Seen;
          constructor(options?: AudioContextOptions) {
            super(options);
            made.set(this, inClick);
            this.entry = { gesture: inClick, analyser: false };
            w.seen.push(this.entry);
            if (!inClick) void super.suspend();
          }
          override createAnalyser(): AnalyserNode {
            this.entry.analyser = true;
            return super.createAnalyser();
          }
          override resume(): Promise<void> {
            if (made.get(this) === true || inClick) return super.resume();
            return new Promise<void>(() => undefined);
          }
        }
        window.AudioContext = Strict;
      });
    };
    const a = await person(browser, member, undefined, likeSafari, 'unchosen');
    try {
      const voice = voiceRegion(a.page);
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
      // The open microphone is the default, and it has its meter.
      await expect(voice.getByRole('button', { name: 'Open mic', exact: true })).toHaveAttribute('aria-pressed', 'true');
      // The meter works: it reads the fake microphone's tone, and the page
      // does not say the open microphone has no meter.
      await expect.poll(async () => Number(await voice.getByRole('meter', { name: 'Microphone level' }).getAttribute('value')), { timeout: 15_000 }).toBeGreaterThan(0);
      await expect(voice).not.toContainText('needs the level meter');
      // The first context the page made, before the join's own awaits, was
      // made in the click and is the one the meter reads from. (Later ones are
      // other code's, LiveKit's among them, and may be made outside a click.)
      const seen = await a.page.evaluate(() => (window as unknown as { seen: { gesture: boolean; analyser: boolean }[] }).seen);
      expect(seen[0], `contexts made: ${JSON.stringify(seen)}`).toEqual({ gesture: true, analyser: true });
      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
    } finally {
      await closeAll(a.context);
    }
  });

  // Issue #1793: on an iPhone in Safari the page may not play audio until it
  // is tapped. A browser that refuses playback is made here by an init script
  // on bob's page: an audio element's play() rejects, as Safari's does, until
  // the page says it may (the test lets it only after it has seen the button).
  // The real SDK then emits its playback event, the page shows "Tap to hear
  // the channel", and the tap reaches room.startAudio: a tap that is refused
  // leaves the button, one that is allowed clears it.
  test('@voice a browser that holds playback back shows Tap to hear the channel, and the tap starts it', async ({ browser }) => {
    const holdPlayback = async (page: Page): Promise<void> => {
      await page.addInitScript(() => {
        const w = window as unknown as { playAllowed: boolean; playRefused: number };
        w.playAllowed = false;
        w.playRefused = 0;
        const real: unknown = Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'play')?.value;
        HTMLMediaElement.prototype.play = function held(this: HTMLMediaElement): Promise<void> {
          if (this instanceof HTMLAudioElement && !w.playAllowed) {
            w.playRefused++;
            return Promise.reject(new DOMException('play() needs a tap', 'NotAllowedError'));
          }
          return typeof real === 'function' ? (Reflect.apply(real, this, []) as Promise<void>) : Promise.resolve();
        };
      });
    };
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob', undefined, holdPlayback);
    try {
      const voice = voiceRegion(b.page);
      await voiceRegion(a.page).getByRole('button', { name: 'Join voice' }).click();
      await expect(voiceRegion(a.page)).toContainText('Connected · #voice-room', { timeout: 30_000 });
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
      // Alice's voice reaches bob's page, whose browser will not play it.
      const hear = voice.getByRole('button', { name: 'Tap to hear the channel' });
      await expect(hear).toBeVisible({ timeout: 15_000 });
      // Alice has no such button: her browser plays.
      await expect(voiceRegion(a.page).getByRole('button', { name: 'Tap to hear the channel' })).toHaveCount(0);
      // A tap the browser still refuses leaves it.
      const refused = () => b.page.evaluate(() => (window as unknown as { playRefused: number }).playRefused);
      const before = await refused();
      await hear.click();
      await expect.poll(refused).toBeGreaterThan(before);
      await expect(hear).toBeVisible();
      // Allowed, the tap starts playback and the button goes.
      await b.page.evaluate(() => {
        (window as unknown as { playAllowed: boolean }).playAllowed = true;
      });
      await hear.click();
      await expect(hear).toHaveCount(0, { timeout: 10_000 });
      // Playing: every audio element of the page is.
      await expect
        .poll(() => b.page.evaluate(() => {
          const audios = [...document.querySelectorAll('audio')];
          return audios.length > 0 && audios.every((el) => !el.paused);
        }))
        .toBe(true);
      await expect(voice).toContainText('Connected · #voice-room');
      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
    } finally {
      await closeAll(a.context);
      await closeAll(b.context);
    }
  });

  // Issue #591 (F24): one person's credential open on two pages, one of them
  // in voice. The other names them "cy (on another device)" and says that
  // joining there moves their voice; the one in voice names them "cy", and
  // never says "another device" of its own place, while it is in voice or
  // after it leaves. A member of their own, made through the API: the
  // others are in other tests' rooms.
  test('a second page of someone in voice says they are in voice on another device', async ({ browser }) => {
    const cy = await vw.addMember('cy');
    const contexts = [await browser.newContext(), await browser.newContext()];
    try {
      const pages: Page[] = [];
      for (const context of contexts) {
        const page = await context.newPage();
        await signIn(page, vw, cy.token, cy.name);
        await channelButton(page, vw.channel).click();
        pages.push(page);
      }
      const [first, second] = pages;
      if (first === undefined || second === undefined) throw new Error('two pages');
      // Whether the first page ever says "another device", from here on.
      await first.evaluate(() => {
        const w = window as unknown as { __elsewhere: boolean };
        w.__elsewhere = false;
        new MutationObserver(() => {
          if (document.querySelector('[aria-label="Voice"]')?.textContent.includes('another device') === true) w.__elsewhere = true;
        }).observe(document.body, { subtree: true, childList: true, characterData: true });
      });
      const here = voiceRegion(first);
      const there = voiceRegion(second);
      const said = 'You are in voice on another device. Joining here moves your voice to this device.';

      await here.getByRole('button', { name: 'Join voice' }).click();
      await expect(here).toContainText('Connected · #voice-room', { timeout: 30_000 });
      await expect(inVoiceList(here).getByText(cy.name, { exact: true })).toBeVisible();
      await expect(inVoiceList(there).getByText(`${cy.name} (on another device)`, { exact: true })).toBeVisible();
      await expect(there).toContainText(said);
      await expect(there).toContainText('Not in voice');
      // Nothing stops the join there.
      await expect(there.getByRole('button', { name: 'Join voice in #voice-room', exact: true })).toBeEnabled();

      await here.getByRole('button', { name: 'Leave voice' }).click();
      await expect(here).toContainText('Not in voice', { timeout: 10_000 });
      await expect(inVoiceList(there).getByText(/^You/)).toHaveCount(0);
      await expect(there).not.toContainText(said);
      await expect(inVoiceList(here).getByText(/^You/)).toHaveCount(0);
      expect(await first.evaluate(() => (window as unknown as { __elsewhere: boolean }).__elsewhere), 'the page in voice said "another device" of itself').toBe(false);
    } finally {
      for (const context of contexts) await closeAll(context);
    }
  });

  test('removing the member disconnects the browser and the page says why', async ({ browser }) => {
    const b = await person(browser, 'bob');
    try {
      const voice = voiceRegion(b.page);
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText('Connected', { timeout: 30_000 });
      await vw.removeFromChannel(vw.bob);
      await expect(voice).toContainText('Voice stopped', { timeout: 60_000 });
      await expect(voice).toContainText('not a member');
      await expectClean(b);
    } finally {
      await closeAll(b.context);
    }
  });

  // A first LiveKit connection that fails and is retried (as one does on a
  // loaded machine) leaves the join token in the resource timing of its
  // /rtc/v1/validate request; that is the one place expectClean lets it be.
  //
  // Playwright's page.route does not see a WebSocket, and routeWebSocket
  // cannot make one fail to open; and a socket made to fail by the test (a
  // path LiveKit answers with a 404) is logged by Chromium, with its address
  // and so the token, in the console, which expectClean rightly refuses. So the
  // page connects, and then makes the request the SDK makes after a failed
  // connect, with the join token it was given.
  test('a first LiveKit connection that fails and is retried still leaves the page clean', async ({ browser }) => {
    const a = await person(browser, 'alice');
    try {
      const voice = voiceRegion(a.page);
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText('Connected · #', { timeout: 60_000 });
      await a.watch.settled();
      const join = conchdJoinToken(a);
      if (join === undefined) throw new Error('no join token was captured from the session answers');
      const origin = vw.livekitOrigin.replace(/^ws/, 'http');
      await a.page.evaluate(async ([o, t]) => {
        const r = await fetch(`${o ?? ''}/rtc/v1/validate?access_token=${t ?? ''}`).catch(() => undefined);
        await r?.text();
      }, [origin, join]);
      const seen = await a.page.evaluate(() => performance.getEntries().map((e) => e.name).filter((n) => n.includes('/rtc/v1/validate')));
      expect(seen.some((n) => n.includes(`access_token=${join}`)), 'the join token is in a validate URL in the page\'s timing').toBe(true);
      await expectClean(a);
    } finally {
      await closeAll(a.context);
    }
  });

  // The exception is narrow: a secret (the member's own token stands in for a join token) anywhere else, or in a validate URL but not its access_token, fails expectClean.
  const leaks: [string, (page: Page, token: string) => Promise<void>][] = [
    [
      'the DOM',
      (page, t) =>
        page.evaluate((x) => {
          document.body.appendChild(document.createTextNode(x));
        }, t),
    ],
    [
      'session storage',
      (page, t) =>
        page.evaluate((x) => {
          sessionStorage.setItem('other', x);
        }, t),
    ],
    [
      'local storage',
      (page, t) =>
        page.evaluate((x) => {
          localStorage.setItem('other', x);
        }, t),
    ],
    [
      'a cookie',
      (page, t) =>
        page.evaluate((x) => {
          document.cookie = `other=${x}`;
        }, t),
    ],
    [
      'the console',
      (page, t) =>
        page.evaluate((x) => {
          console.log(x);
        }, t),
    ],
    [
      'another URL in the timing',
      (page, t) =>
        page.evaluate(async (x) => {
          await (await fetch(`/app/leak?access_token=${x}`)).text();
        }, t),
    ],
    [
      'a validate URL of another path',
      (page, t) =>
        page.evaluate(async (x) => {
          await (await fetch(`/app/rtc/v1/validate/x?access_token=${x}`)).text();
        }, t),
    ],
    [
      'a validate URL on conchd\'s origin',
      (page, t) =>
        page.evaluate(async (x) => {
          await (await fetch(`/rtc/v1/validate?access_token=${x}`)).text();
        }, t),
    ],
    [
      'a validate URL, in another parameter',
      (page, t) =>
        page.evaluate(async (x) => {
          await (await fetch(`/rtc/v1/validate?other=${x}`)).text();
        }, t),
    ],
  ];
  for (const [where, leak] of leaks) {
    test(`a secret in ${where} still fails expectClean`, async ({ browser }) => {
      const a = await person(browser, 'alice');
      try {
        await expectClean(a);
        await leak(a.page, a.member.token);
        await expect(expectClean(a), `a secret in ${where}`).rejects.toThrow();
      } finally {
        await closeAll(a.context);
      }
    });
  }

  // Issue #1041 (browser UX audit 3, F16): after a person's first press since
  // joining, the other page's roster kept saying "transmitting" for seconds.
  // Twenty fresh joins, each with one 1.5 s first press, and how long the
  // other page took to stop saying it.
  //
  // The bound is not 1 s. The page mutes 200 ms after the release (the tail),
  // and conchd shows the mute when its next pass sees it: a pass comes every
  // 100 ms to 1.5 s at random, on purpose (voicePassGap), so the roster clears
  // between about 0.3 s and 1.8 s after the release, and in 40 fresh joins
  // measured while this was investigated about one in eight took over a
  // second. What this guards is the F16 symptom, seconds past that: the bound
  // is the longest the design allows (tail 0.2 s plus the longest gap 1.5 s)
  // and a second of slack for a loaded machine.
  test('the first press after a fresh join stops showing as transmitting within the poller\'s longest gap of the release', async ({ browser }) => {
    test.setTimeout(300_000);
    // Members of their own: earlier tests remove the fixture's from the channel.
    const listener = await vw.addMember('zed');
    const talker = await vw.addMember('yan');
    const b = await person(browser, listener);
    const heard = inVoiceList(b.page);
    try {
      await voiceRegion(b.page).getByRole('button', { name: 'Join voice' }).click();
      await expect(voiceRegion(b.page)).toContainText('Connected · #voice-room', { timeout: 30_000 });
      const clears: number[] = [];
      for (let i = 0; i < 20; i++) {
        // The page's own trace of the press (voice/connection.ts) is in
        // window.conchVoiceTrace, shown if the bound fails.
        const a = await person(browser, talker, undefined, (page) => {
          void page.addInitScript(() => {
            sessionStorage.setItem('conch.web.voice.trace', '1');
          });
        });
        try {
          const voice = voiceRegion(a.page);
          await voice.getByRole('button', { name: 'Join voice' }).click();
          await expect(voice).toContainText('Connected · #voice-room', { timeout: 30_000 });
          // Hold the talk key to transmit: push to talk, chosen (issue #1244).
          await chooseMicrophone(voice, 'push to talk');
          await expect(heard).toContainText('yan', { timeout: 15_000 });
          await a.page.getByRole('heading', { name: 'Conch' }).click();
          await a.page.keyboard.down('Backquote');
          await expect(rosterChip(heard, 'yan')).toHaveCount(1, { timeout: 15_000 });
          await new Promise((r) => setTimeout(r, 1500));
          const released = Date.now();
          await a.page.keyboard.up('Backquote');
          let cleared = -1;
          while (Date.now() - released < 12_000) {
            if (!/yan\s*\(\s*transmitting/.test(await heard.innerText())) {
              cleared = Date.now() - released;
              break;
            }
            await new Promise((r) => setTimeout(r, 20));
          }
          clears.push(cleared);
          if (cleared < 0 || cleared > firstPressBound) console.log(`run ${String(i)} cleared after ${String(cleared)} ms; the page's trace:\n${(await a.page.evaluate(() => (window as unknown as { conchVoiceTrace?: string[] }).conchVoiceTrace ?? [])).join('\n')}`);
          await voice.getByRole('button', { name: 'Leave voice' }).click();
          await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
          await expect(heard).not.toContainText('yan', { timeout: 15_000 });
        } finally {
          await closeAll(a.context);
        }
      }
      console.log(`first-press clear times (ms): ${clears.join(' ')}`);
      expect(clears.filter((c) => c < 0 || c > firstPressBound), `clear times after release, ms: ${clears.join(' ')}`).toEqual([]);
    } finally {
      await closeAll(b.context);
    }
  });

  test('restarting LiveKit brings the page back by itself', async ({ browser }) => {
    const a = await person(browser, 'alice');
    try {
      const voice = voiceRegion(a.page);
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText('Connected', { timeout: 30_000 });
      vw.stopLiveKit();
      await expect(voice).not.toContainText('Connected · #', { timeout: 60_000 });
      // Presence reports voice down while this page is joined (issue #644).
      await expect(voice).toContainText('Voice server unreachable. You may be cut off.', { timeout: 60_000 });
      await vw.startLiveKit();
      await expect(voice).toContainText('Connected · #', { timeout: 120_000 });
      await expect(voice).not.toContainText('Voice server unreachable');
      // While LiveKit was down the SDK's retries made Chromium log "WebSocket
      // connection to 'ws://<livekit>/rtc/v1?access_token=<join token>...'
      // failed: ... net::ERR_CONNECTION_REFUSED" (not an app log; issue
      // #1760), and the first try after it came back, to a room it no longer
      // had, "... failed: Error during WebSocket handshake: Unexpected
      // response code: 404" (issue #1915). Whether a try fell in either
      // window, and whether it carried the join token conchd issued or the
      // one LiveKit refreshed after the join, is timing, so lines of exactly
      // those shapes are allowed for this restart check.
      await expectClean({ ...a, allowLiveKitRefusals: true });
    } finally {
      await closeAll(a.context);
    }
  });

  // The allowance on a real failed socket, made on purpose, in each of the two
  // shapes it covers: the page opens a WebSocket to LiveKit's address with its
  // own join token, as the SDK does, either with LiveKit stopped (refused,
  // issue #1760) or with LiveKit up and a join request it cannot read, which
  // it answers with 400 instead of the upgrade (the shape of the 404 after a
  // restart, issue #1915). Chromium logs it as an error entry whose text holds
  // the address and so the token; expectClean refuses that, and refuses it no
  // less with the allowance for any other line: the page's own console.error
  // of that very line, token and all, among them (the security review of
  // #1915: the allowance goes by where a line came from, not only by what it
  // says).
  for (const { how, stopped, logged } of [
    { how: 'a refused LiveKit socket', stopped: true, logged: 'Error in connection establishment: net::ERR_' },
    { how: 'a rejected LiveKit handshake', stopped: false, logged: 'Error during WebSocket handshake: Unexpected response code: ' },
  ]) {
    test(`${how} fails expectClean unless refusals are allowed`, async ({ browser }) => {
      const a = await person(browser, 'alice');
      try {
        const voice = voiceRegion(a.page);
        await voice.getByRole('button', { name: 'Join voice' }).click();
        await expect(voice).toContainText('Connected · #', { timeout: 60_000 });
        await a.watch.settled();
        const join = conchdJoinToken(a);
        if (join === undefined) throw new Error('no join token was captured from the session answers');
        if (stopped) vw.stopLiveKit();
        try {
          await a.page.evaluate(
            ([o, t]) =>
              new Promise<void>((done) => {
                const ws = new WebSocket(`${o ?? ''}/rtc/v1?access_token=${t ?? ''}&join_request=x`);
                ws.onerror = () => {
                  done();
                };
                ws.onopen = () => {
                  ws.close();
                  done();
                };
              }),
            [vw.livekitOrigin, join],
          );
          // The line of this socket, not of the SDK's own retries (with
          // LiveKit stopped they come too, the same address over and over).
          const isLine = (l: string) => l.includes('WebSocket connection to') && l.includes("&join_request=x' failed: ") && l.includes(logged);
          await expect.poll(() => a.watch.console.filter(isLine).length, { timeout: 10_000 }).toBeGreaterThan(0);
          await expect(expectClean(a), `${how}, without the allowance`).rejects.toThrow();
          await expectClean({ ...a, allowLiveKitRefusals: true });
          // Chromium's line, as the page would log it itself with console.error.
          // It is this socket's: the browser logged it once, and so allows one,
          // whatever the views below leave out. (Copied from an SDK retry, a
          // retry left out of a view would leave its Log entry to allow it.)
          const line = a.watch.console.find(isLine)?.replace(/^error: /, '');
          if (line === undefined) throw new Error(`no line of ${how} in the console`);
          // Each leak is checked on its own: the console as it was clean, and
          // the lines from that leak on (one leak must not pass for another).
          const clean = [...a.watch.console];
          const leaks: [string, () => Promise<void>][] = [
            [
              'a logged token, with the allowance',
              () =>
                a.page.evaluate((x) => {
                  console.log(x);
                }, join),
            ],
            [
              'the same line logged by the page, with the allowance',
              () =>
                a.page.evaluate((x) => {
                  console.error(x);
                }, line),
            ],
          ];
          for (const [what, leak] of leaks) {
            const from = a.watch.console.length;
            await leak();
            await expect.poll(() => a.watch.console.length, { timeout: 10_000 }).toBeGreaterThan(from);
            const watch = { ...a.watch, console: [...clean, ...a.watch.console.slice(from)] };
            await expect(expectClean({ ...a, watch, allowLiveKitRefusals: true }), what).rejects.toThrow();
          }
        } finally {
          if (stopped) await vw.startLiveKit();
        }
      } finally {
        await closeAll(a.context);
      }
    });
  }

  // The allowance above is for Chromium's refusal and rejection lines only: a
  // secret that the page itself logs still fails expectClean in the test that
  // has it, bare or in the exact shape of either of Chromium's lines (the
  // member's own credential stands in for a join token: the page logs it, so
  // the browser's network source never did).
  const selfLogged = [
    ['bare', 'log', (_o: string, t: string) => t],
    ['as a refused socket', 'error', (o: string, t: string) => `WebSocket connection to '${o}/rtc/v1?access_token=${t}&join_request=x' failed: Error in connection establishment: net::ERR_CONNECTION_REFUSED`],
    ['as a rejected handshake', 'error', (o: string, t: string) => `WebSocket connection to '${o}/rtc/v1?access_token=${t}&join_request=x' failed: Error during WebSocket handshake: Unexpected response code: 404`],
  ] as const;
  const logFromPage = (page: Page, level: 'log' | 'error', line: string) =>
    page.evaluate(
      ([l, x]) => {
        if (l === 'log') console.log(x);
        else console.error(x);
      },
      [level, line] as const,
    );
  const livekitWs = () => vw.livekitOrigin.replace(/^http/, 'ws').replace(/\/+$/, '');
  for (const [what, level, shape] of selfLogged) {
    test(`a secret the page logs ${what} still fails expectClean where refusals are allowed`, async ({ browser }) => {
      const a = await person(browser, 'alice');
      try {
        await expectClean({ ...a, allowLiveKitRefusals: true });
        const from = a.watch.console.length;
        await logFromPage(a.page, level, shape(livekitWs(), a.member.token));
        await expect.poll(() => a.watch.console.length, { timeout: 10_000 }).toBeGreaterThan(from);
        await expect(expectClean({ ...a, allowLiveKitRefusals: true })).rejects.toThrow();
      } finally {
        await closeAll(a.context);
      }
    });
  }

  // LiveKit's own token (issue #1948): after a join LiveKit sends the page a
  // token of its own, refreshed from the one conchd issued, which the SDK
  // reconnects with (it joins the room as well as conchd's does) and conchd
  // never sees. watchPage reads it from the signalling frames the browser
  // received, as each arrives, and never from anything the page logs; from
  // then on it is a secret like any join token. It is told from the join token
  // by comparing it with the token conchd's session answer gave the page, read
  // from that answer itself, so a LiveKit that handed the join token back
  // unchanged fails here. The page logging it fails expectClean, bare and in
  // the exact shape of each of Chromium's lines, with the join fallback
  // allowance in effect.
  test('a token LiveKit refreshes after the join is watched for, and the page logging it fails expectClean', async ({ browser }) => {
    // CreateRoom reuses an existing LiveKit room without resetting its
    // departure timeout. Give this join a fresh channel so an earlier test's
    // empty room cannot expire between the session answer and the handshake.
    const channel = 'voice-token-refresh';
    const made = await vw.api(vw.operator, 'POST', '/v0/channels', { name: channel });
    expect(made.status).toBe(201);
    const added = await vw.api(vw.operator, 'PUT', `/v1/channels/${channel}/members/${String(vw.alice.id)}`);
    expect(added.status).toBe(204);
    const a = await enter(browser, { ...vw, channel }, vw.alice);
    try {
      await a.watch.settled();
      const readJoin = await watchLiveKitJoin(a.page, vw);
      const voice = voiceRegion(a.page);
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await expect(voice).toContainText(`Connected · #${channel}`, { timeout: 60_000 });
      await expect.poll(() => livekitTokens(a).length, { timeout: 30_000, message: 'a token LiveKit gave the page after the join' }).toBeGreaterThan(0);
      await a.watch.settled();
      // Only a successful /rtc fallback in this join can excuse the network
      // log of a /rtc/v1 handshake 404. Fail on a 5xx or a retry in the window.
      const fallbackLog = liveKitJoinFallbackLog(await readJoin(), vw.livekitOrigin);
      const join = conchdJoinToken(a);
      if (join === undefined) throw new Error('no join token was captured from the session answer');
      const refreshed = livekitTokens(a).at(-1) ?? '';
      // Compared as booleans, never printed: a failure must not put a token in the report.
      expect(join.startsWith('eyJ'), 'the join token conchd issued is a JWT').toBe(true);
      expect(refreshed.startsWith('eyJ'), 'the refreshed token is a JWT').toBe(true);
      expect(refreshed === join, 'the refreshed token is not the join token conchd issued').toBe(false);
      expect(a.watch.conchdTokens.includes(refreshed), 'the refreshed token is none conchd issued').toBe(false);
      expect(vw.secrets.includes(refreshed), "the refreshed token is in the world's secrets").toBe(true);
      const allowFallback = (lines: readonly string[]) =>
        withoutJoinTokenInSocketRefusals(lines, fallbackLog, vw.livekitOrigin);
      await expectClean({
        ...a,
        watch: { ...a.watch, get console() { return allowFallback(a.watch.console); } },
      });
      const baseline = [...a.watch.console];
      const clean = allowFallback(baseline);
      // The browser also logs transport failures for requests and handshakes
      // that never received an HTTP response.
      const networkFailures = a.watch.browserLog
        .filter(({ source, level, text }) => source === 'network' && level === 'error' &&
          /^(?:WebSocket connection to |Failed to load resource: net::ERR_)/.test(text))
        .map(({ text }) => `error: ${text}`);
      expect(allowFallback(networkFailures).some((line, i) => line === networkFailures[i]), 'unexpected browser network failure').toBe(false);
      expect(clean.some((line, i) => line === baseline[i] && line.startsWith('error: WebSocket connection to ')), 'unexpected WebSocket console error').toBe(false);

      // Include the original browser lines each time so they still use up
      // their matching Log entries if the page logs an identical copy.
      for (const [what, level, shape] of selfLogged) {
        const from = a.watch.console.length;
        await logFromPage(a.page, level, shape(livekitWs(), refreshed));
        await expect.poll(() => a.watch.console.length, { timeout: 10_000 }).toBeGreaterThan(from);
        const watch = { ...a.watch, console: allowFallback([...baseline, ...a.watch.console.slice(from)]) };
        await expect(expectClean({ ...a, watch }), `the refreshed token logged ${what}`).rejects.toThrow(/in the console/);
      }
    } finally {
      await closeAll(a.context);
    }
  });
});

// Two frames, so that a change of size has been laid out and drawn.
async function frames(page: Page): Promise<void> {
  await page.evaluate(
    () =>
      new Promise<void>((done) => {
        requestAnimationFrame(() => {
          requestAnimationFrame(() => {
            done();
          });
        });
      }),
  );
}

// expectInside waits until element is wholly inside the log's box: in view.
// Joining voice changes the panel and then the log's height, and the resize
// observer follows that by scrolling; two frames alone do not guarantee that
// sequence has finished on a loaded machine.
async function expectInside(element: Locator, log: Locator, what: string): Promise<void> {
  await expect
    .poll(async () => {
      await frames(element.page());
      const box = await element.boundingBox();
      const frame = await log.boundingBox();
      if (box === null || frame === null) throw new Error(`${what} has no box on the screen`);
      const where = `${what} is at y ${String(box.y)}, ${String(box.height)} high, in a log from y ${String(frame.y)}, ${String(frame.height)} high`;
      expect(box.y, where).toBeGreaterThanOrEqual(frame.y - 1);
      expect(box.y + box.height, where).toBeLessThanOrEqual(frame.y + frame.height + 1);
      return true;
    })
    .toBe(true);
}

// notesHeight is the combined height of About talking's two note paragraphs,
// apart from the new section heading and gaps, and one line of text (issue #3185).
async function notesHeight(voice: Locator): Promise<{ readonly height: number; readonly share: number; readonly line: number }> {
  return voice.evaluate((el) => {
    const notes = el.querySelector('#voice-about-talking');
    const hint = notes?.querySelector('.hint');
    // The line about sharing: the hint that holds More about sharing.
    const share = notes?.querySelector('button.more')?.closest('.hint');
    if (!(notes instanceof HTMLElement) || !(hint instanceof HTMLElement) || !(share instanceof HTMLElement)) throw new Error('no About talking notes in Voice options');
    const text = getComputedStyle(hint);
    const line = text.lineHeight.endsWith('px') ? parseFloat(text.lineHeight) : parseFloat(text.fontSize) * parseFloat(text.lineHeight);
    return {
      height: Array.from(notes.querySelectorAll('.hint')).reduce((height, note) => height + note.getBoundingClientRect().height, 0),
      share: share.getBoundingClientRect().height,
      line,
    };
  });
}
