// Issue #1028 (browser UX audit 3, F3): on a phone in voice, the strip under
// Chat and Channels is one row of four controls (where voice is, a button to
// the Voice view; Hold to talk; Mute; Leave voice), at most 64 px high, and it
// never covers the composer: the log shrinks instead. Everything else of voice
// (who is in it, the status lines, Deafen, Share screen, Watch, Voice options,
// the notes) is in the Voice view.
//
// The world of 12-screen-share: three members in voice in one channel, against
// the conchd and pinned LiveKit of voice-world.ts, on Chromium's fake devices.
// One shares from a desktop window; the other two are phones, 390×844 and
// 320×640. Each phone is measured in three states (in voice, nobody sharing;
// a share on, not watched; watching it), under Chat and under Channels. It is
// the same machine with emulated phones, not a real phone. Without Docker it
// fails when CI is set and is skipped otherwise, as in 10-voice.
import type { Browser, BrowserContextOptions, Locator, Page } from '@playwright/test';
import type { PostMessageRequestV2 } from '../src/schema/generated';
import { closeAll, chooseMicrophone, expect, expectFits, mainNav, messages, openChannel, phoneSizes, showView, signIn, test } from './fixtures';
import { dockerAvailable, startVoiceWorld, type Member, type VoiceWorld } from './voice-world';

const voiceRegion = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });
const shareView = (page: Page) => page.getByRole('region', { name: 'Shared screen' });
// A stream tile's Watch, on the stage (voice-multi-share.md §7.1).
const watchButton = (page: Page) => page.locator('.call-share').getByRole('button', { name: 'Watch stream', exact: true });

// The two sizes of the audit's finding.
const sizes = phoneSizes.filter(([size]) => size === '320×640' || size === '390×844');

type State = 'in voice' | 'share on' | 'watching';

// The message log's least height, by size and state (the issue's bounds). At
// 320×640 a watched share's picture takes the room a log would have; the
// bound there is #641's.
function logBound(size: string, state: State): number {
  if (size === '320×640') return state === 'watching' ? 120 : 240;
  return 200;
}

// The strip's four controls, by name, in order.
// Issue #1244 added the mode switch, so push to talk has five and the open
// microphone, whose level is a meter and not a button, has four.
const fourControls = [/^In voice in #voice-room/, /^Open mic$/, /^Mute$/, /^Leave voice$/] as const;
const pushControls = [/^In voice in #voice-room/, /^Hold to talk$/, /^Open mic$/, /^Mute$/, /^Leave voice$/] as const;
const stateButton = fourControls[0];

interface Box {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

async function boxOf(el: Locator, what: string): Promise<Box> {
  const found = await el.boundingBox();
  if (found === null) throw new Error(`${what} has no box`);
  return found;
}

// tapUntil taps an element until its state is the one wanted, and never taps
// once it is. Under a loaded machine a tap can land just before the page
// re-lays itself out (a roster row going, a share's stage drawn) and so miss
// the button it was aimed at; a person taps again, and so does this. A toggle
// is safe to retry only because the state is read first.
async function tapUntil(target: Locator, done: () => Promise<boolean>): Promise<void> {
  await expect(async () => {
    if (!(await done())) await target.tap({ timeout: 5_000 });
    await expect.poll(done, { timeout: 3_000 }).toBe(true);
  }).toPass({ timeout: 30_000 });
}

// openVoiceView taps the strip's state button, which opens the Voice view.
// The button's name is the connection's state ("In voice in #room", but
// "Reconnecting to #room" while the connection is coming back), so on a
// loaded machine that dips for a moment the name this looks for is not there
// to tap. A bare tap would then wait for the whole test's time (issue #1441,
// the third flake of this spec: the trace ended in this tap, with no error to
// show for it): this waits for the state a person would, a button saying the
// phone is in voice, and taps until the Voice view is the one shown.
async function openVoiceView(page: Page): Promise<void> {
  const state = voiceRegion(page).getByRole('button', { name: stateButton });
  await expect(state, 'the strip says the phone is in voice').toBeVisible({ timeout: 45_000 });
  await tapUntil(state, async () => (await mainNav(page).getByRole('button', { name: 'Voice', exact: true }).getAttribute('aria-current')) === 'page');
}

// Whether two boxes share any area.
function overlap(a: Box, b: Box): boolean {
  return a.x < b.x + b.width && b.x < a.x + a.width && a.y < b.y + b.height && b.y < a.y + a.height;
}

// hit says whether a tap at the centre of an element reaches it: what
// document.elementFromPoint finds there is the element or inside it.
function hit(el: Locator): Promise<boolean> {
  return el.evaluate((node) => {
    const r = node.getBoundingClientRect();
    const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return at !== null && (at === node || node.contains(at));
  });
}

// hitEverywhere says whether a tap anywhere on an element reaches it: its
// centre and a point 3 px in from each corner.
function hitEverywhere(el: Locator): Promise<boolean> {
  return el.evaluate((node) => {
    const r = node.getBoundingClientRect();
    const points = [
      [r.left + r.width / 2, r.top + r.height / 2],
      [r.left + 3, r.top + 3],
      [r.right - 3, r.top + 3],
      [r.left + 3, r.bottom - 3],
      [r.right - 3, r.bottom - 3],
    ] as const;
    return points.every(([x, y]) => {
      const at = document.elementFromPoint(x, y);
      return at !== null && (at === node || node.contains(at));
    });
  });
}

test.describe('the phone voice strip with LiveKit', () => {
  // An action that cannot be done fails in 20 s naming itself, and not at the
  // end of the test's 300 s with only "Test ended" (issue #1441).
  test.use({ actionTimeout: 20_000 });
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the phone voice strip needs Docker for the pinned LiveKit image, and there is none');
      info.skip(true, 'Docker is not available; the phone voice strip suite needs it (it fails, rather than skips, when CI is set)');
      return;
    }
    const { loadWorld } = await import('./world');
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
  });
  test.afterAll(() => {
    stopWorld?.();
  });

  interface Someone {
    readonly page: Page;
    readonly size: string;
    readonly name: string;
    readonly close: () => Promise<void>;
  }

  async function person(browser: Browser, member: Member, size: string, options: BrowserContextOptions, defaultTextSize?: number): Promise<Someone> {
    const context = await browser.newContext(options);
    const page = await context.newPage();
    if (defaultTextSize !== undefined) {
      // Serve the font and root size with the app stylesheet to keep CSP in force.
      await page.route(new URL('assets/*.css', vw.appUrl).href, async (route) => {
        const response = await route.fetch();
        const css = await response.text();
        await route.fulfill({ response, body: `${css}\n:root { font-size: ${String(defaultTextSize)}px; --font: 'DejaVu Sans', sans-serif; }` });
      });
    }
    await signIn(page, vw, member.token, member.name);
    await openChannel(page, vw.channel);
    const close = () => closeAll(context);
    return { page, size, name: member.name, close };
  }

  // join joins voice, which is in the open microphone for a browser that never
  // chose (issue #1244), and then chooses push to talk unless the test is of
  // the open microphone.
  async function join(p: Someone, mode: 'push to talk' | 'open' = 'push to talk'): Promise<void> {
    await showView(p.page, 'Voice');
    await voiceRegion(p.page).getByRole('button', { name: 'Join voice' }).click();
    await expect(voiceRegion(p.page)).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
    await chooseMicrophone(voiceRegion(p.page), mode, p.size === '1440×900' ? 'click' : 'tap');
  }

  async function post(body: string): Promise<void> {
    const request: PostMessageRequestV2 = { body };
    const r = await vw.api(vw.alice.token, 'POST', `/v2/channels/${vw.channel}/messages`, request);
    expect(r.status, `post ${body}`).toBe(201);
  }

  // expectStrip checks the strip under the view now shown: one row of the
  // four controls, each 44 px each way at least, at most 64 px high, and
  // nothing else drawn in it.
  async function expectStrip(p: Someone, where: string, controls: readonly RegExp[] = pushControls): Promise<Box> {
    const voice = voiceRegion(p.page);
    const dock = await boxOf(p.page.locator('.dock'), `${where}: the strip`);
    expect.soft(dock.height, `${where}: the strip is ${String(dock.height)} px high`).toBeLessThanOrEqual(64);
    const shown = voice.getByRole('button').filter({ visible: true });
    expect.soft(await shown.count(), `${where}: the buttons the strip shows`).toBe(controls.length);
    const middles: number[] = [];
    for (const name of controls) {
      const control = voice.getByRole('button', { name });
      if (!(await control.isVisible())) {
        expect.soft(false, `${where}: ${String(name)} is in the strip`).toBe(true);
        continue;
      }
      const box = await boxOf(control, `${where}: ${String(name)}`);
      const screen = p.page.viewportSize()?.width ?? 0;
      expect.soft(box.x, `${where}: ${String(name)} starts at ${String(box.x)} px`).toBeGreaterThanOrEqual(0);
      expect.soft(box.x + box.width, `${where}: ${String(name)} ends at ${String(box.x + box.width)} px of ${String(screen)}`).toBeLessThanOrEqual(screen);
      // Room to spare: CI's fonts are wider than a developer's, and the state
      // button's name is what grows (issue #1244), so the row keeps 8 px.
      expect.soft(box.x + box.width, `${where}: ${String(name)} ends at ${String(box.x + box.width)} px, less than 8 px short of ${String(screen)}`).toBeLessThanOrEqual(screen - 8);
      expect.soft(await hit(control), `${where}: a tap at the centre of ${String(name)} reaches it`).toBe(true);
      expect.soft(box.width, `${where}: ${String(name)} is ${String(box.width)} px wide`).toBeGreaterThanOrEqual(44);
      expect.soft(box.height, `${where}: ${String(name)} is ${String(box.height)} px high`).toBeGreaterThanOrEqual(44);
      middles.push(box.y + box.height / 2);
    }
    if (middles.length > 0) {
      expect.soft(Math.max(...middles) - Math.min(...middles), `${where}: the controls are one row`).toBeLessThanOrEqual(4);
    }
    // Nothing in the strip is wider than the window, or scrolls inside it.
    const sideways = await p.page.locator('.dock').evaluate((el) => el.scrollWidth - el.clientWidth);
    expect.soft(sideways, `${where}: the strip is ${String(sideways)} px wider than itself`).toBeLessThanOrEqual(0);
    await expectFits(p.page, where);
    // No roster, status line, hint or share note.
    // (The strip is drawn by now: these do not wait.)
    await expect.soft(voice.getByRole('list'), `${where}: no roster in the strip`).toBeHidden({ timeout: 1000 });
    await expect.soft(voice.locator('p').filter({ visible: true }), `${where}: no line of text in the strip`).toHaveCount(0, { timeout: 1000 });
    return dock;
  }

  // expectOpenMicrophone checks the strip under Chat with the open
  // microphone: the level meter lies wholly inside its slot, which lies inside
  // the window, so nothing of it is clipped; the strip is still one row of at
  // most 64 px, and the slot still reads "Open microphone".
  async function expectOpenMicrophone(p: Someone): Promise<void> {
    const where = `${p.size}, open microphone`;
    const voice = voiceRegion(p.page);
    const meter = voice.getByRole('meter', { name: 'Microphone level' });
    await expect(meter).toBeAttached();
    const slot = await boxOf(p.page.locator('.voice.strip .open-mic'), `${where}: the slot`);
    const level = await boxOf(meter, `${where}: the meter`);
    const screen = p.page.viewportSize()?.width ?? 0;
    console.log(`phone voice strip, ${where}: ${JSON.stringify({ slot, meter: level })}`);
    expect.soft(slot.x, `${where}: the slot starts at ${String(slot.x)} px`).toBeGreaterThanOrEqual(0);
    expect.soft(slot.x + slot.width, `${where}: the slot ends at ${String(slot.x + slot.width)} px of ${String(screen)}`).toBeLessThanOrEqual(screen);
    expect.soft(level.width, `${where}: the meter is ${String(level.width)} px wide`).toBeGreaterThanOrEqual(24);
    expect.soft(level.x, `${where}: the meter starts at ${String(level.x)}, its slot at ${String(slot.x)}`).toBeGreaterThanOrEqual(slot.x);
    expect
      .soft(level.x + level.width, `${where}: the meter ends at ${String(level.x + level.width)}, its slot at ${String(slot.x + slot.width)}`)
      .toBeLessThanOrEqual(slot.x + slot.width + 0.5);
    expect.soft(level.y, `${where}: the meter's top`).toBeGreaterThanOrEqual(slot.y);
    expect.soft(level.y + level.height, `${where}: the meter's bottom`).toBeLessThanOrEqual(slot.y + slot.height + 0.5);
    await expect.soft(p.page.locator('.voice.strip .open-mic'), `${where}: the slot is named`).toContainText('Open microphone');
    const dock = await boxOf(p.page.locator('.dock'), `${where}: the strip`);
    expect.soft(dock.height, `${where}: the strip is ${String(dock.height)} px high`).toBeLessThanOrEqual(64);
    await expectFits(p.page, where);
  }

  // settled waits until the strip, the stage and the log keep their sizes for
  // two reads in a row: a watched share's first frames resize the stage, and
  // the log with it.
  async function settled(page: Page): Promise<void> {
    let last = '';
    await expect
      .poll(
        async () => {
          const now = await page.evaluate(() =>
            JSON.stringify(['.dock', '.stage', '[role="log"]'].map((s) => document.querySelector(s)?.getBoundingClientRect().toJSON() as unknown)),
          );
          const same = now === last;
          last = now;
          return same;
        },
        { timeout: 15_000, intervals: [250] },
      )
      .toBe(true);
  }

  // framesArrive waits, as 12-screen-share does, until the watched share's
  // frames arrive and keep arriving: the video has its size and more than ten
  // frames, then more.
  async function framesArrive(page: Page): Promise<void> {
    const video = shareView(page).locator('video');
    const frames = () =>
      video.evaluate((el) => {
        const v = el as HTMLVideoElement;
        return v.videoWidth > 0 ? v.getVideoPlaybackQuality().totalVideoFrames : 0;
      });
    await expect.poll(frames, { timeout: 30_000 }).toBeGreaterThan(10);
    const before = await frames();
    await expect.poll(frames, { timeout: 15_000 }).toBeGreaterThan(before);
  }

  // measure checks one phone in one state, under Chat and then Channels.
  async function measure(p: Someone, state: State): Promise<void> {
    const where = `${p.size}, ${state}`;
    const { page } = p;
    await showView(page, 'Chat');
    const stats = shareView(page).getByRole('status', { name: 'Share quality' });
    if (state === 'watching') {
      await framesArrive(page);
      // The received row adds height once LiveKit reports its first sample.
      await expect(stats, `${where}: the received measurements arrive`).toHaveText(/^Receiving /, { timeout: 15_000 });
    }
    await settled(page);
    const dock = await expectStrip(p, `${where}, Chat`);
    const log = messages(page);
    const composer = page.locator('form.composer');
    const send = page.getByRole('button', { name: 'Send' });
    const logBox = await boxOf(log, `${where}: the log`);
    const composerBox = await boxOf(composer, `${where}: the composer`);
    const sendHit = await hit(send);
    const sendWhole = await hitEverywhere(send);
    const boxHit = await hit(page.getByLabel(`Message #${vw.channel}`));
    const sendBox = await boxOf(send, `${where}: Send`);
    const report = {
      strip: dock.height,
      stripTop: dock.y,
      log: logBox.height,
      composerBottom: composerBox.y + composerBox.height,
      sendBottom: sendBox.y + sendBox.height,
      sendHit,
      sendWhole,
      boxHit,
    };
    console.log(`phone voice strip, ${where}: ${JSON.stringify(report)}`);
    expect.soft(sendHit, `${where}: a tap at the centre of Send reaches Send`).toBe(true);
    expect.soft(sendWhole, `${where}: a tap anywhere on Send reaches Send`).toBe(true);
    expect.soft(boxHit, `${where}: a tap at the centre of the message box reaches it`).toBe(true);
    expect.soft(overlap(dock, composerBox), `${where}: the strip and the composer overlap`).toBe(false);
    expect.soft(overlap(dock, logBox), `${where}: the strip and the log overlap`).toBe(false);
    expect.soft(logBox.height, `${where}: the log is ${String(logBox.height)} px high`).toBeGreaterThanOrEqual(logBound(p.size, state));
    // A tap on Send sends (only tried where it can be reached: a covered Send
    // would hold the tap until the test's time ran out).
    if (sendHit) {
      const body = `p1028 ${where} sent`;
      await page.getByLabel(`Message #${vw.channel}`).fill(body);
      await send.tap();
      await expect(log.getByRole('listitem').filter({ hasText: body })).toBeVisible();
    }
    // Jump to latest, offered to a reader who has scrolled up, is not under
    // the strip.
    // The scroll is said to the page as well: it may come before the next
    // frame of a page that is not in front.
    await log.evaluate((el) => {
      el.scrollTop = 0;
      el.dispatchEvent(new Event('scroll'));
    });
    await expect.poll(() => log.evaluate((el) => el.scrollTop)).toBe(0);
    await post(`p1028 ${where} while scrolled up`);
    const jump = page.getByRole('button', { name: /^Jump to latest/ });
    await expect(jump).toBeVisible();
    if (state === 'watching') {
      await expect.poll(async () => (await boxOf(log, `${where}: the log with Jump to latest`)).height,
        { message: `${where}: the cue leaves room for the log` }).toBeGreaterThanOrEqual(logBound(p.size, state));
      await expect(stats, `${where}: the cue leaves the measurements in view`).toBeInViewport({ ratio: 1 });
    }
    const jumpBox = await boxOf(jump, `${where}: Jump to latest`);
    expect.soft(overlap(dock, jumpBox), `${where}: the strip covers Jump to latest`).toBe(false);
    const jumpHit = await hit(jump);
    expect.soft(jumpHit, `${where}: a tap at the centre of Jump to latest reaches it`).toBe(true);
    if (jumpHit) await jump.tap();
    else {
      await log.evaluate((el) => {
        el.scrollTop = el.scrollHeight;
        el.dispatchEvent(new Event('scroll'));
      });
    }
    await expect(jump).toBeHidden();

    await showView(page, 'Channels');
    await expectStrip(p, `${where}, Channels`);
    await showView(page, 'Chat');
  }

  async function expectButtonLabel(label: Locator, text: string, where: string, singleLine = false): Promise<void> {
    await expect.soft(label, `${where}: ${text} label`).toHaveText(text);
    await expect.soft(label, `${where}: ${text} is visible`).toBeVisible();
    const { fits, lines } = await label.evaluate((el) => {
      const button = el.closest('button');
      if (button === null) throw new Error('the label has no button');
      const target = button.getBoundingClientRect();
      const range = document.createRange();
      range.selectNodeContents(el);
      const words = range.getBoundingClientRect();
      return {
        fits: getComputedStyle(el).clipPath === 'none' && words.width > 0 && words.height > 0
          && words.left >= target.left && words.right <= target.right
          && words.top >= target.top && words.bottom <= target.bottom,
        lines: range.getClientRects().length,
      };
    });
    expect.soft(fits, `${where}: ${text} is drawn whole inside its button`).toBe(true);
    if (singleLine) expect.soft(lines, `${where}: ${text} fits on one line`).toBe(1);
  }

  // expectNotAccentFilled: the button's fill is not the accent green, which
  // means on or sending elsewhere (compared with a Hold to talk held down).
  async function expectNotAccentFilled(button: Locator, where: string): Promise<void> {
    const [fill, accent] = await button.evaluate((el) => {
      const probe = document.createElement('span');
      probe.style.backgroundColor = 'var(--accent)';
      document.body.append(probe);
      const accentColour = getComputedStyle(probe).backgroundColor;
      probe.remove();
      return [getComputedStyle(el).backgroundColor, accentColour];
    });
    expect.soft(fill, `${where}: its fill is not the accent`).not.toBe(accent);
  }

  // Issue #3124 (UI-talk-2): in the strip Hold to talk was a bare glyph at 390 px,
  // its words wrapped out of sight. "Talk" is drawn whole, in the button, as
  // Open mic's and Mute's words are, and at 390×844 the strip still fits.
  for (const [size, options] of sizes) {
    test(`P3124 the phone strip's talk button says Talk, idle and sending, at ${size}`, async ({ browser }) => {
      test.setTimeout(120_000);
      const p = await person(browser, vw.bob, size, options);
      try {
        const { page } = p;
        await join(p, 'push to talk');
        await showView(page, 'Chat');
        const voice = voiceRegion(page);
        const talk = voice.getByRole('button', { name: 'Hold to talk', exact: true });
        const where = `${size}, Chat, push to talk`;
        await expectStrip(p, where, pushControls);
        await expectFits(page, where);
        await expectButtonLabel(talk.locator('.talk-label > span:not([hidden])'), 'Talk', where, true);
        await expectNotAccentFilled(talk, `${where}: idle Talk`);
        const idle = await boxOf(talk, `${where}: Talk`);
        await talk.focus();
        await page.keyboard.down('Space');
        await expectButtonLabel(talk.locator('.talk-label > span:not([hidden])'), 'Talking', where, true);
        expect.soft(await boxOf(talk, `${where}: Talking`), `${where}: the button does not move while held`).toEqual(idle);
        await page.keyboard.up('Space');
      } finally {
        await p.close();
      }
    });
  }

  for (const defaultTextSize of [16, 26]) {
    test(`P2697 labels the phone strip controls at 360×640 with ${String(defaultTextSize)} px default text`, async ({ browser }) => {
      const [, [, options]] = phoneSizes;
      const size = `360×640, ${String(defaultTextSize)} px, DejaVu Sans`;
      const p = await person(browser, vw.bob, size, { ...options, viewport: { width: 360, height: 640 } }, defaultTextSize);
      try {
        const { page } = p;
        await join(p, 'open');
        const voice = voiceRegion(page);
        const status = voice.getByRole('button', { name: stateButton });
        const mode = voice.getByRole('button', { name: 'Open mic', exact: true });
        const mute = voice.getByRole('button', { name: 'Mute', exact: true });
        const unmute = voice.getByRole('button', { name: 'Unmute', exact: true });
        const leave = voice.getByRole('button', { name: 'Leave voice', exact: true });
        const dock = page.locator('.dock');

        for (const view of ['Chat', 'Channels'] as const) {
          await showView(page, view);
          const where = `${size}, ${view}`;
          await expect(mode).toHaveAttribute('aria-pressed', 'true');
          if (defaultTextSize === 16) await expectStrip(p, where, fourControls);
          const row = await boxOf(voice.locator('.voice-row'), `${where}: the dock's content`);
          for (const control of [status, mode, mute, leave]) {
            await expect.soft(control, `${where}: the control is in the viewport`).toBeInViewport({ ratio: 1 });
            const box = await boxOf(control, `${where}: a strip control`);
            expect.soft(box.width, `${where}: touch target width`).toBeGreaterThanOrEqual(44);
            expect.soft(box.height, `${where}: touch target height`).toBeGreaterThanOrEqual(44);
            expect.soft(box.x, `${where}: the control starts inside the dock`).toBeGreaterThanOrEqual(row.x);
            expect.soft(box.x + box.width, `${where}: the control ends inside the dock`).toBeLessThanOrEqual(row.x + row.width);
          }
          expect.soft(await dock.evaluate((el) => el.scrollWidth - el.clientWidth), `${where}: the dock has no horizontal overflow`).toBeLessThanOrEqual(0);
          await expectFits(page, where);

          for (const [control, text] of [[mode, 'Open mic'], [mute, 'Mute'], [leave, 'Leave']] as const) {
            await expectButtonLabel(control.locator('.label'), text, where);
          }
          const openBox = await boxOf(mode, `${where}: Open mic`);
          const muteBox = await boxOf(mute, `${where}: Mute`);
          const leaveBox = await boxOf(leave, `${where}: Leave`);
          const muteGap = muteBox.x - (openBox.x + openBox.width);
          const leaveGap = leaveBox.x - (muteBox.x + muteBox.width);
          expect.soft(muteGap, `${where}: Open mic and Mute do not overlap`).toBeGreaterThanOrEqual(0);
          expect.soft(leaveGap, `${where}: Leave has more space before it than Mute`).toBeGreaterThan(muteGap);

          await tapUntil(mute, () => unmute.isVisible());
          await expectButtonLabel(unmute.locator('.label'), 'Unmute', where, true);
          // Unmute is pressed, not the accent fill that means on or sending (#3124).
          await expectNotAccentFilled(unmute, `${where}: Unmute`);
          expect.soft(await boxOf(leave, `${where}: Leave while muted`), `${where}: muting keeps Leave in place`).toEqual(leaveBox);
          await tapUntil(unmute, () => mute.isVisible());
        }

        await showView(page, 'Chat');
        const composer = page.locator('form.composer');
        const connectedComposer = await boxOf(composer, `${size}: the Chat composer while connected`);
        const connectedDock = await boxOf(dock, `${size}: the dock while connected`);
        await leave.tap();
        await expect(leave).toBeHidden();

        if (defaultTextSize === 16) {
          // Refuse voice sessions for this page so the real retry state is shown.
          await page.route(new URL(`/v1/channels/${vw.channel}/voice/session`, vw.appUrl).href, (route) => route.fulfill({ status: 503 }));
          await showView(page, 'Voice');
          await voice.getByRole('button', { name: 'Join voice' }).tap();
          await showView(page, 'Chat');
          const retryName = /^Voice unavailable in #voice-room/;
          const retry = voice.getByRole('button', { name: retryName });
          const where = `${size}, Chat, retrying voice`;
          await expect(retry).toBeVisible();
          await expect(mode).toHaveAttribute('aria-pressed', 'true');
          const retryDock = await expectStrip(p, where, [retryName, ...fourControls.slice(1)]);
          await expectButtonLabel(retry.locator('.voice-open-phase'), 'Voice unavailable', where, true);
          expect.soft(retryDock.height, `${where}: retrying keeps the same dock height`).toBe(connectedDock.height);
          expect.soft(await boxOf(composer, where), `${where}: retrying keeps the Chat composer in place`).toEqual(connectedComposer);
        }
      } finally {
        await p.close();
      }
    });
  }

  test('on a phone in voice the strip under Chat and Channels is one row of four, and never covers the composer', async ({ browser }) => {
    test.setTimeout(300_000);
    // Enough messages that the log scrolls, at either size.
    for (let i = 1; i <= 30; i++) await post(`p1028 line ${String(i)}`);
    const a = await person(browser, vw.alice, '1440×900', { viewport: { width: 1440, height: 900 } });
    const phones: Someone[] = [];
    try {
      for (const [size, options] of sizes) phones.push(await person(browser, size === '390×844' ? vw.bob : vw.carol, size, options));
      await join(a);
      for (const p of phones) await join(p);
      for (const p of phones) await expect(voiceRegion(p.page).getByRole('list', { name: '3 in voice' })).toBeVisible({ timeout: 15_000 });

      // In voice, nobody sharing.
      for (const p of phones) await measure(p, 'in voice');

      // A share on, not watched. Watch shows in the Voice view once the
      // share is known: on the stream's tile, on the stage
      // (voice-multi-share.md §7.1).
      const desk = voiceRegion(a.page);
      await desk.getByRole('button', { name: 'Share screen' }).click();
      await expect(desk).toContainText('You are sharing your screen', { timeout: 30_000 });
      for (const p of phones) {
        await showView(p.page, 'Voice');
        await expect(watchButton(p.page)).toBeVisible({ timeout: 15_000 });
        await measure(p, 'share on');
      }

      // Watching the share: the stage is above the conversation under Chat.
      for (const p of phones) {
        await showView(p.page, 'Voice');
        await watchButton(p.page).tap();
        await expect(shareView(p.page)).toContainText('alice · LIVE', { timeout: 30_000 });
        await measure(p, 'watching');
      }

      // The state button opens the Voice view, where everything the strip
      // left out is, and works.
      for (const [turn, p] of phones.entries()) {
        const { page } = p;
        await showView(page, 'Chat');
        const voice = voiceRegion(page);
        await openVoiceView(page);
        await expect(mainNav(page).getByRole('button', { name: 'Voice', exact: true })).toHaveAttribute('aria-current', 'page');
        // Each phone before this one has left, and presence says so a few
        // seconds later: the roster is above the controls, so a person waits
        // for it to settle before reaching for one, as this does (the CI
        // flake of issue #1163: a row went while Voice options was tapped).
        await expect(voice.getByRole('list', { name: `${String(3 - turn)} in voice` })).toContainText(p.name, { timeout: 30_000 });
        await expect(voice).toContainText('Connected · #voice-room');
        // No amber chip says the microphone is in use (issue #2198); the
        // status phrase says what others hear.
        await expect(voice.getByText('Microphone in use')).toHaveCount(0);
        await expect(voice.locator('.voice-tx')).toHaveText('Push to talk: not sending');
        await voice.getByRole('button', { name: 'Deafen' }).tap();
        await expect(voice).toContainText('Deafened');
        await voice.getByRole('button', { name: 'Undeafen' }).tap();
        await expect(voice).not.toContainText('Deafened');
        // Someone else shares, and Share screen is there and on: several may
        // stream at once (voice-multi-share.md §7.1; was off under the
        // one-share rule, O5).
        await expect(voice.getByRole('button', { name: 'Share screen' })).toBeEnabled();
        // The picture controls fade (#2187). The header's Stop watching
        // button works on the first tap without waking those controls (#2694).
        await shareView(page).locator('header').getByRole('button', { name: 'Stop watching' }).tap();
        await expect(shareView(page)).toHaveCount(0);
        await watchButton(page).tap();
        await expect(shareView(page)).toContainText('alice · LIVE', { timeout: 30_000 });
        const options = voice.getByRole('button', { name: 'Voice options' });
        const expanded = (want: 'true' | 'false') => async () => (await options.getAttribute('aria-expanded')) === want;
        await tapUntil(options, expanded('true'));
        await expect(voice.getByLabel('Push to talk')).toBeVisible();
        // With the open microphone, the strip shows its level where Hold to
        // talk was: the meter is drawn whole inside its slot, in one row.
        await tapUntil(voice.getByLabel('Open microphone'), () => voice.getByLabel('Open microphone').isChecked());
        await expect(voice.getByLabel('Open microphone')).toBeChecked();
        await showView(page, 'Chat');
        await expectOpenMicrophone(p);
        await openVoiceView(page);
        // The tap on Chat was a press outside Voice options, which closed it
        // (issue #2189): open it again for the choice back.
        await tapUntil(options, expanded('true'));
        await tapUntil(voice.getByLabel('Push to talk'), () => voice.getByLabel('Push to talk').isChecked());
        await expect(voice.getByLabel('Push to talk')).toBeChecked();
        // The panel over the Voice view is a sheet that covers the button,
        // which then has its own Close (issue #2189).
        const close = voice.getByRole('button', { name: 'Close' });
        await tapUntil((await close.isVisible()) ? close : options, expanded('false'));
        await expect(voice.getByLabel('Push to talk')).toBeHidden();
        // The strip's Leave voice leaves.
        await showView(page, 'Chat');
        await voice.getByRole('button', { name: 'Leave voice' }).tap();
        await showView(page, 'Voice');
        await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
      }
      await desk.getByRole('button', { name: 'Stop sharing' }).click();
    } finally {
      for (const p of [a, ...phones]) await p.close();
    }
  });

  // Issue #1244: a browser that never chose joins in the open microphone, and
  // the strip has the one-tap switch, 44 px, in its one row at both widths:
  // one tap to push to talk (Hold to talk appears), and the choice is still
  // there after a reload, one tap back to the open microphone.
  test('on a phone the strip starts in the open microphone and its switch goes both ways, and is kept', async ({ browser }) => {
    test.setTimeout(240_000);
    const phones: Someone[] = [];
    try {
      for (const [size, options] of sizes) phones.push(await person(browser, size === '390×844' ? vw.bob : vw.carol, size, options));
      for (const p of phones) {
        const voice = voiceRegion(p.page);
        await join(p, 'open');
        await showView(p.page, 'Chat');
        const toggle = voice.getByRole('button', { name: 'Open mic', exact: true });
        await expect(toggle, `${p.size}: the switch in the strip`).toHaveAttribute('aria-pressed', 'true');
        await expect(voice.getByRole('meter', { name: 'Microphone level' })).toBeAttached();
        await settled(p.page);
        await expectStrip(p, `${p.size}, open by default`, fourControls);
        await expectOpenMicrophone(p);
        await toggle.tap();
        await expect(toggle).toHaveAttribute('aria-pressed', 'false');
        await expect(voice.getByRole('button', { name: 'Hold to talk' })).toBeVisible();
        await expectStrip(p, `${p.size}, push to talk by the switch`, pushControls);

        // The choice is the browser's: a reload and a rejoin find push to talk.
        await p.page.reload();
        await openChannel(p.page, vw.channel);
        await join(p, 'push to talk');
        await showView(p.page, 'Chat');
        await expect(voice.getByRole('button', { name: 'Hold to talk' })).toBeVisible();
        await toggle.tap();
        await expect(toggle).toHaveAttribute('aria-pressed', 'true');
        await expect(voice.getByRole('button', { name: 'Hold to talk' })).toHaveCount(0);
        await voice.getByRole('button', { name: 'Leave voice' }).tap();
        await showView(p.page, 'Voice');
        await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
      }
    } finally {
      for (const p of phones) await p.close();
    }
  });
});
