// Choosing the microphone (issue #658). Chromium's fake devices list three
// microphones ("Fake Default Audio Input", whose id is "default", then "Fake
// Audio Input 1" and "Fake Audio Input 2"), each playing the suite's tone. A
// member chooses one, is heard on it by another page, keeps the choice across
// a reload, and switches while transmitting, which ends the press and is
// audited as a reported pair. Then the device goes, twice: once dropped from
// the list with a devicechange event (as the sound server can leave a stream
// running on another device), once by its capture ending. Each time the page
// says the microphone was disconnected, captures nothing more, and sends
// nothing while the talk key is held.
//
// Voice processing (issue #659): a member turns it off, the browser is asked
// for a capture with echo cancellation, noise suppression and auto gain off,
// the page says the capture reports them off, and another page still hears a
// press.
//
// Choosing the speakers (issue #660): Chromium's fake devices list three
// outputs ("Fake Default Audio Output", whose id is "default", then "Fake
// Audio Output 1" and "Fake Audio Output 2"). A member chooses one, and every
// element on the page that plays a voice plays on it, before and after a
// reload.
//
// The volume of each person (issue #661): a member turns another down to 0%
// on their own page. The element that plays them there is at 0, and stays
// at 0 through a change of speakers and both of them leaving and joining
// again; the other page plays everyone as before.
//
// An init script, installed before the page's own scripts as
// 17-voice-microphone.spec.ts installs its own, counts and keeps every
// capture the page asks the browser for, and what it asked, hides devices
// from the list on request, and keeps the captures so a test can end one. Against a conchd with LiveKit of its own
// (voice-world.ts): without Docker it fails when CI is set and is skipped
// otherwise.
import type { Locator, Page } from '@playwright/test';
import { notSendingText, sendingText, closeAll, channelButton, chooseMicrophone, expect, inVoiceList, occupantRow, rememberPushToTalk, signIn, test } from './fixtures';
import { dockerAvailable, startVoiceWorld, watchPage, type VoiceWorld } from './voice-world';

const voiceRegion = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });

const missingNote = 'Your microphone was disconnected. Choose a microphone in Voice options.';

// devices wraps the page's device calls: every capture is counted and kept,
// and a device whose id is in __hidden is left out of the list.
const devices = () => {
  const w = window as unknown as { __captures: number; __asked: unknown[]; __hidden: string[]; __tracks: MediaStreamTrack[] };
  w.__captures = 0;
  w.__asked = [];
  w.__hidden = [];
  w.__tracks = [];
  const media = navigator.mediaDevices as MediaDevices | undefined;
  if (media === undefined) return;
  const capture = media.getUserMedia.bind(media);
  const list = media.enumerateDevices.bind(media);
  media.getUserMedia = async (constraints?: MediaStreamConstraints) => {
    w.__captures++;
    w.__asked.push(JSON.parse(JSON.stringify(constraints ?? null)) as unknown);
    const stream = await capture(constraints);
    w.__tracks.push(...stream.getAudioTracks());
    return stream;
  };
  media.enumerateDevices = async () => (await list()).filter((d) => !w.__hidden.includes(d.deviceId));
};

// The output each element playing a voice plays on: every audio element with
// a stream, read from the element itself.
const sinks = (page: Page): Promise<string[]> =>
  page.evaluate(() =>
    Array.from(document.querySelectorAll('audio'))
      .filter((el) => el.srcObject !== null)
      .map((el) => (el as HTMLAudioElement & { readonly sinkId: string }).sinkId),
  );

// The volume of each element playing a voice (issue #661), read from the
// element itself: the volume acts after the network, so bytes received do
// not show it.
const volumes = (page: Page): Promise<number[]> =>
  page.evaluate(() =>
    Array.from(document.querySelectorAll('audio'))
      .filter((el) => el.srcObject !== null)
      .map((el) => el.volume),
  );

const captures = (page: Page): Promise<number> => page.evaluate(() => (window as unknown as { __captures: number }).__captures);

// What every capture asked the browser for, in order.
const asked = (page: Page): Promise<unknown[]> => page.evaluate(() => (window as unknown as { __asked: unknown[] }).__asked);

// unplug drops a device from the list and tells the page its devices changed.
const unplug = (page: Page, id: string): Promise<void> =>
  page.evaluate((deviceId) => {
    (window as unknown as { __hidden: string[] }).__hidden.push(deviceId);
    navigator.mediaDevices.dispatchEvent(new Event('devicechange'));
  }, id);

// endCapture ends the capture the page asked for last, as a browser does when
// its device goes.
const endCapture = (page: Page): Promise<void> =>
  page.evaluate(() => {
    const track = (window as unknown as { __tracks: MediaStreamTrack[] }).__tracks.at(-1);
    if (track === undefined) throw new Error('nothing was captured');
    track.dispatchEvent(new Event('ended'));
  });

// Counts the audio bytes a page has received, as 10-voice.spec.ts does.
const countBytes = () => {
  const w = window as unknown as { __pcs: RTCPeerConnection[] };
  w.__pcs = [];
  const Original = window.RTCPeerConnection;
  const Wrapped = function (this: unknown, ...args: ConstructorParameters<typeof RTCPeerConnection>) {
    const pc = new Original(...args);
    w.__pcs.push(pc);
    return pc;
  } as unknown as typeof RTCPeerConnection;
  Wrapped.prototype = Original.prototype;
  Object.setPrototypeOf(Wrapped, Original);
  window.RTCPeerConnection = Wrapped;
};

async function inboundAudioBytes(page: Page): Promise<number> {
  return page.evaluate(async () => {
    const w = window as unknown as { __pcs: RTCPeerConnection[] };
    let total = 0;
    for (const pc of w.__pcs) {
      const stats = await pc.getStats();
      stats.forEach((r: { type: string; kind?: string; bytesReceived?: number }) => {
        if (r.type === 'inbound-rtp' && r.kind === 'audio') total += r.bytesReceived ?? 0;
      });
    }
    return total;
  });
}

async function delta(page: Page, ms: number): Promise<number> {
  const before = await inboundAudioBytes(page);
  await new Promise((r) => setTimeout(r, ms));
  return (await inboundAudioBytes(page)) - before;
}

test.describe('choosing the microphone', () => {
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

  async function person(browser: import('@playwright/test').Browser, who: 'alice' | 'bob') {
    const context = await browser.newContext();
    await rememberPushToTalk(context);
    const page = await context.newPage();
    const watch = await watchPage(page, vw);
    await page.addInitScript(countBytes);
    await page.addInitScript(devices);
    await signIn(page, vw, vw[who].token, vw[who].name);
    await channelButton(page, vw.channel).click();
    return { context, page, watch };
  }

  // join joins voice and opens Voice options; the microphone list, once read.
  async function join(page: Page): Promise<Locator> {
    const voice = voiceRegion(page);
    await voice.getByRole('button', { name: 'Join voice' }).click();
    await expect(voice).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
    // These tests hold the talk key; the open microphone is the default (issue #1244).
    await chooseMicrophone(voice, 'push to talk');
    await voice.getByRole('button', { name: 'Voice options' }).click();
    const list = voice.getByRole('combobox', { name: 'Microphone' });
    await expect(list).toBeVisible();
    return list;
  }

  // joinAgain joins voice again on a page that was in voice: Voice options
  // stays open across a Leave, so it is opened only if it is not.
  async function joinAgain(page: Page): Promise<void> {
    const voice = voiceRegion(page);
    await voice.getByRole('button', { name: 'Join voice' }).click();
    await expect(voice).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
    await chooseMicrophone(voice, 'push to talk');
    const options = voice.getByRole('button', { name: 'Voice options' });
    if ((await options.getAttribute('aria-expanded')) !== 'true') await options.click();
    await expect(voice.getByRole('combobox', { name: 'Microphone' })).toBeVisible();
  }

  // The id of a listed microphone, from the list's own entry.
  async function idOf(list: Locator, label: string): Promise<string> {
    const value = await list.locator('option', { hasText: label }).getAttribute('value');
    if (value === null) throw new Error(`no entry for ${label}`);
    return value.replace(/^device:/, '');
  }

  // holdTalk holds the talk key on a page, with focus away from any field.
  // The click on the heading is a press outside Voice options, which closes
  // it (issue #2189); a panel that was open is opened again for the test.
  async function holdTalk(page: Page): Promise<void> {
    const options = voiceRegion(page).getByRole('button', { name: 'Voice options' });
    const wasOpen = (await options.getAttribute('aria-expanded')) === 'true';
    // The open panel can cover the heading, so it is closed to click there.
    if (wasOpen) await options.click();
    await page.getByRole('heading', { name: 'Conch' }).click();
    if (wasOpen) await options.click();
    await page.keyboard.down('Backquote');
  }

  test('a chosen microphone is heard, kept across a reload, switched while talking, and never replaced when it goes', async ({ browser }) => {
    test.setTimeout(180_000);
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      const voice = voiceRegion(a.page);
      const actor = `principal:${String(vw.alice.id)}`;
      const list = await join(a.page);
      await join(b.page);

      // Every microphone, after System default; System default is the
      // browser's default entry.
      await expect(list.locator('option')).toHaveText(['System default', 'Fake Default Audio Input', 'Fake Audio Input 1', 'Fake Audio Input 2']);
      await expect(list).toHaveValue('system');
      await expect(voice).toContainText('In use: Fake Default Audio Input');
      await expect(voice).toContainText("System default follows your computer's sound settings.");

      // Choose Fake Audio Input 1: in use within 2 s, still in voice, and heard.
      await list.selectOption({ label: 'Fake Audio Input 1' });
      await expect(voice).toContainText('In use: Fake Audio Input 1', { timeout: 2_000 });
      await expect(voice).toContainText(/Connected · #voice-room/);
      await expect(voice.getByText('This page is using your microphone.')).toBeVisible();
      await expect.poll(async () => (await vw.audit()).some((e) => e.actor === actor && e.action === 'voice_joined'), { timeout: 15_000 }).toBe(true);
      const quiet = await delta(b.page, 2000);
      await holdTalk(a.page);
      await expect(voice.locator('.voice-tx')).toHaveText(sendingText);
      const loud = await delta(b.page, 2000);
      await a.page.keyboard.up('Backquote');
      await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
      expect(loud, `bytes while A talks on Fake Audio Input 1 (${String(loud)}) versus quiet (${String(quiet)})`).toBeGreaterThan(quiet * 4 + 2000);

      // A reload keeps the choice for the tab. Chromium gives every device a
      // new id on a reload (the fake permission is not kept), so the choice
      // is found again by its name.
      await a.page.reload();
      await channelButton(a.page, vw.channel).click();
      const again = await join(a.page);
      await expect(again.locator('option:checked')).toHaveText('Fake Audio Input 1');
      await expect(voice).toContainText('In use: Fake Audio Input 1', { timeout: 2_000 });

      // A switch while transmitting ends the press: reported as a pair, and
      // nothing sent again until a new press.
      await holdTalk(a.page);
      await expect(voice.locator('.voice-tx')).toHaveText(sendingText);
      await again.selectOption({ label: 'Fake Audio Input 2' });
      await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
      await expect(voice).toContainText('In use: Fake Audio Input 2', { timeout: 2_000 });
      await new Promise((r) => setTimeout(r, 1000));
      await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
      await a.page.keyboard.up('Backquote');
      const transmits = async () => (await vw.audit()).filter((e) => e.actor === actor && e.action.startsWith('voice_transmit')).map((e) => e.action);
      const pair = ['voice_transmit_started', 'voice_transmit_stopped'];
      await expect.poll(transmits, { timeout: 15_000 }).toEqual([...pair, ...pair]);

      // The device chosen leaves the list: the microphone is missing, and
      // nothing else is captured, or sent while the key is held.
      const two = await idOf(again, 'Fake Audio Input 2');
      const before = await captures(a.page);
      await unplug(a.page, two);
      await expect(voice.getByRole('status').filter({ hasText: missingNote })).toBeVisible();
      await expect(voice.getByText('This page is using your microphone.')).toHaveCount(0);
      await expect(again.locator('option', { hasText: 'Fake Audio Input 2' })).toHaveCount(0);
      await holdTalk(a.page);
      const unplugged = await delta(b.page, 3000);
      await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
      await a.page.keyboard.up('Backquote');
      expect(unplugged, `bytes while A holds the key with the microphone gone (${String(unplugged)}) versus talking (${String(loud)})`).toBeLessThan(loud / 4);
      expect(await captures(a.page), 'captures after the device went').toBe(before);

      // System default is a choice: captured again, and the note goes.
      await again.selectOption({ label: 'System default' });
      await expect(voice.getByText(missingNote)).toHaveCount(0);
      await expect(voice.getByText('This page is using your microphone.')).toBeVisible();
      await expect(voice).toContainText('In use: Fake Default Audio Input', { timeout: 2_000 });

      // Its capture ends: missing again, and nothing is captured after.
      const chosen = await captures(a.page);
      await endCapture(a.page);
      await expect(voice.getByRole('status').filter({ hasText: missingNote })).toBeVisible();
      await expect(voice.getByText('This page is using your microphone.')).toHaveCount(0);
      await holdTalk(a.page);
      const ended = await delta(b.page, 3000);
      await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
      await a.page.keyboard.up('Backquote');
      expect(ended, `bytes while A holds the key with the capture ended (${String(ended)}) versus talking (${String(loud)})`).toBeLessThan(loud / 4);
      expect(await captures(a.page), 'captures after the capture ended').toBe(chosen);

      // Nothing was audited as unreported; the reported pairs are all there are.
      await new Promise((r) => setTimeout(r, 3000));
      expect(await transmits()).toEqual([...pair, ...pair]);
      expect((await vw.audit()).filter((e) => e.action === 'voice_transmit_unreported')).toEqual([]);
      expect(a.watch.console.filter((l) => /Content Security Policy|Refused to/.test(l))).toEqual([]);

      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
    } finally {
      await closeAll(a.context);
      await closeAll(b.context);
    }
  });

  test('voice processing turned off captures the microphone without it, says so, and is still heard', async ({ browser }) => {
    test.setTimeout(120_000);
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      const voice = voiceRegion(a.page);
      const actor = `principal:${String(vw.alice.id)}`;
      const transmits = async () => (await vw.audit()).filter((e) => e.actor === actor && e.action.startsWith('voice_transmit')).map((e) => e.action);
      const before = await transmits();
      await join(a.page);
      await join(b.page);
      const box = voice.getByRole('checkbox', { name: 'Voice processing (echo cancellation, noise suppression, automatic gain)' });
      await expect(box).toBeChecked();
      const first = (await asked(a.page)).length;

      // Off: one new capture, all three filters off, in voice with the
      // microphone still in use, and the capture says them off.
      await box.uncheck();
      await expect(voice).toContainText('Off: your microphone is sent as it is.', { timeout: 5_000 });
      await expect(voice).toContainText(/Connected · #voice-room/);
      await expect(voice.getByText('This page is using your microphone.')).toBeVisible();
      const requests = await asked(a.page);
      expect(requests).toHaveLength(first + 1);
      expect(requests.at(-1)).toMatchObject({ audio: { echoCancellation: false, noiseSuppression: false, autoGainControl: false } });

      // Another page hears a press.
      await expect.poll(async () => (await vw.audit()).some((e) => e.actor === actor && e.action === 'voice_joined'), { timeout: 15_000 }).toBe(true);
      const quiet = await delta(b.page, 2000);
      await holdTalk(a.page);
      await expect(voice.locator('.voice-tx')).toHaveText(sendingText);
      const loud = await delta(b.page, 2000);
      await a.page.keyboard.up('Backquote');
      await expect(voice.locator('.voice-tx')).toHaveText(notSendingText);
      expect(loud, `bytes while A talks with processing off (${String(loud)}) versus quiet (${String(quiet)})`).toBeGreaterThan(quiet * 4 + 2000);

      // One reported pair, and nothing audited as unreported.
      await expect.poll(transmits, { timeout: 15_000 }).toEqual([...before, 'voice_transmit_started', 'voice_transmit_stopped']);
      expect((await vw.audit()).filter((e) => e.action === 'voice_transmit_unreported')).toEqual([]);
      expect(a.watch.console.filter((l) => /Content Security Policy|Refused to/.test(l))).toEqual([]);

      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
    } finally {
      await closeAll(a.context);
      await closeAll(b.context);
    }
  });

  test('the speakers chosen play every voice, and are kept across a reload', async ({ browser }) => {
    test.setTimeout(120_000);
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      const voice = voiceRegion(a.page);
      await join(a.page);
      await join(b.page);
      const speakers = voice.getByRole('combobox', { name: 'Speakers' });
      await expect(speakers.locator('option')).toHaveText(['System default', 'Fake Default Audio Output', 'Fake Audio Output 1', 'Fake Audio Output 2']);
      await expect(speakers).toHaveValue('system');
      // Bob's voice plays on the page, on the system default.
      await expect.poll(() => sinks(a.page), { timeout: 15_000 }).toEqual(['']);

      await speakers.selectOption({ label: 'Fake Audio Output 1' });
      const one = await idOf(speakers, 'Fake Audio Output 1');
      await expect.poll(() => sinks(a.page), { timeout: 5_000 }).toEqual([one]);
      await expect(speakers.locator('option:checked')).toHaveText('Fake Audio Output 1');

      // A reload keeps the choice for the tab: the voice plays there again,
      // under the id the output has now.
      await a.page.reload();
      await channelButton(a.page, vw.channel).click();
      await join(a.page);
      const again = voice.getByRole('combobox', { name: 'Speakers' });
      await expect(again.locator('option:checked')).toHaveText('Fake Audio Output 1');
      const reloaded = await idOf(again, 'Fake Audio Output 1');
      await expect.poll(() => sinks(a.page), { timeout: 15_000 }).toEqual([reloaded]);
      expect(a.watch.console.filter((l) => /Content Security Policy|Refused to/.test(l))).toEqual([]);

      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
    } finally {
      await closeAll(a.context);
      await closeAll(b.context);
    }
  });

  test('one person turned down plays at that volume on this page alone, through a change of speakers and both leaving and joining again', async ({ browser }) => {
    test.setTimeout(150_000);
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      const voice = voiceRegion(a.page);
      await join(a.page);
      await join(b.page);
      const slider = voice.getByRole('slider', { name: `Volume of ${vw.bob.name}` });
      await expect(slider).toHaveValue('100');
      await expect.poll(() => volumes(a.page), { timeout: 15_000 }).toEqual([1]);

      // Bob turned right down on Alice's page: the element that plays him
      // there, at once; nothing on Bob's page; and his row says so, in its
      // name and its mark, where the channel list is who is in voice (#3365).
      await slider.fill('0');
      await expect.poll(() => volumes(a.page), { timeout: 2_000 }).toEqual([0]);
      const bobRow = occupantRow(inVoiceList(a.page, vw.channel), vw.bob.name);
      await expect(bobRow).toHaveAccessibleName(/, volume 0%$/);
      await expect(bobRow.locator('.voice-person-volume')).toHaveText('0%');
      await expect.poll(() => volumes(b.page), { timeout: 15_000 }).toEqual([1]);

      // A change of speakers keeps it.
      await voice.getByRole('combobox', { name: 'Speakers' }).selectOption({ label: 'Fake Audio Output 1' });
      await expect.poll(() => sinks(a.page), { timeout: 5_000 }).not.toEqual(['']);
      expect(await volumes(a.page)).toEqual([0]);

      // Bob leaves and joins again: his new element plays at 0 from the first.
      const bobVoice = voiceRegion(b.page);
      await bobVoice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(bobVoice).toContainText('Not in voice', { timeout: 10_000 });
      await expect.poll(() => volumes(a.page), { timeout: 15_000 }).toEqual([]);
      await joinAgain(b.page);
      await expect.poll(() => volumes(a.page), { timeout: 15_000 }).toEqual([0]);

      // Alice leaves and joins again: still 0, and the slider says so.
      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
      await joinAgain(a.page);
      await expect.poll(() => volumes(a.page), { timeout: 15_000 }).toEqual([0]);
      await expect(slider).toHaveValue('0');
      expect(a.watch.console.filter((l) => /Content Security Policy|Refused to/.test(l))).toEqual([]);

      await voice.getByRole('button', { name: 'Leave voice' }).click();
      await expect(voice).toContainText('Not in voice', { timeout: 10_000 });
    } finally {
      await closeAll(a.context);
      await closeAll(b.context);
    }
  });
});
