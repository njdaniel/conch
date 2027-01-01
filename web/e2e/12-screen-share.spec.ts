// Screen share in the browser (issue #444). Three people in three browser
// contexts against the conchd and pinned LiveKit of voice-world.ts, each on
// Chromium's fake devices: the screen picker is answered with a fake screen
// with a sound track (playwright.config.ts). The fake screen captures at the
// size and rate it is asked for, by default up to 3840x2160 at 60 fps, with
// preview and 720p layers below it. Without Docker the tests fail
// when CI is set and are skipped otherwise, as in 10-voice.
//
// A share carries on when the room is renewed under it (issue #516): another
// member disabled renews the room, and the sharer's page claims the share
// again and publishes the same capture in the new one, with no picker. It
// does so with LiveKit's signal reaching the sharer late (issue #525), the
// order a slow CI runner gave: conchd's answer to the claim is read before
// LiveKit tells the page of the grant. A room renewed again while the share
// waits for that grant in the new room is resumed once more (issue #535).
//
// What this cannot try: a real system's sound, macOS, Windows, Firefox,
// Safari, iOS and Android. Those cells of the plan's section 2 are for a
// person with the devices (#474).
import type { Browser, BrowserContextOptions, Locator, Page, WebSocket, WebSocketRoute } from '@playwright/test';
import type { VoicePresenceV2 } from '../src/schema/voice';
import { sourceSixtyNote } from '../src/voice/ShareQualityMenu';
import { resumeLimit } from '../src/voice/share';
import { drawDesktopStrip, expect, expectFits, inVoiceList, openChannel, phones, showView, test } from './fixtures';
import { enter, expectClean as expectCleanPage, inbound, joinVoice, nextPicture, type Someone } from './people';
import { dockerAvailable, startVoiceWorld, type Member, type VoiceWorld } from './voice-world';

const voiceRegion = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });
const shareView = (page: Page) => page.getByRole('region', { name: 'Shared screen' });

// Record a short-lived share message in the browser, starting before the
// action that produces it. A Playwright assertion started after the action
// returns can miss a message the page already showed and removed.
async function observeShareText(page: Page, region: 'Voice' | 'Shared screen', text: string, minimumDuration = 0): Promise<() => Promise<boolean>> {
  const observed = await page.evaluateHandle(({ region, text, minimumDuration }) => {
    const result = { seen: false };
    let timer: number | undefined;
    const record = () => {
      result.seen = true;
      observer.disconnect();
    };
    const observer = new MutationObserver(() => {
      const sections = document.querySelectorAll(`section[aria-label="${region}"]`);
      if (![...sections].some((section) => section.textContent.includes(text))) {
        window.clearTimeout(timer);
        timer = undefined;
        return;
      }
      if (minimumDuration === 0) record();
      else timer ??= window.setTimeout(record, minimumDuration);
    });
    observer.observe(document.body, { subtree: true, childList: true, characterData: true });
    return result;
  }, { region, text, minimumDuration });
  return () => observed.evaluate((result) => result.seen);
}

// A narrow window, a phone's width, for the layer test: what decides the
// layer is the size of the view, not the device.
const narrow: BrowserContextOptions = { viewport: { width: 360, height: 740 } };
// A full-HD desktop window for the same test. The smallest layer is 720p
// (issue #565), so a 1280x720 window, Playwright's desktop default, needs no
// larger one than a phone does.
const fullHD: BrowserContextOptions = { viewport: { width: 1920, height: 1080 } };

// Installed before the page's own scripts: keeps the screen the picker gave (so
// a test can end it as the browser's stop control does), and counts microphone
// requests and picker openings. (The peer connections are kept by enter, for
// inbound.)
const instrument = () => {
  const w = window as unknown as { __screen: MediaStream | null; __micAsks: number; __picks: number };
  w.__screen = null;
  w.__micAsks = 0;
  w.__picks = 0;
  const devices = navigator.mediaDevices;
  const display = devices.getDisplayMedia.bind(devices);
  devices.getDisplayMedia = async (options?: DisplayMediaStreamOptions) => {
    w.__picks++;
    const stream = await display(options);
    w.__screen = stream;
    return stream;
  };
  const user = devices.getUserMedia.bind(devices);
  devices.getUserMedia = (constraints?: MediaStreamConstraints) => {
    if (constraints?.audio !== undefined && constraints.audio !== false) w.__micAsks++;
    return user(constraints);
  };
};

// What the page asks its encoder for on the shared screen's largest layer: the
// size, and the most frames a second. It is what the choice became, and does
// not depend on how fast the computer is, as the measured rate does.
const askedOfEncoder = (page: Page) =>
  page.evaluate(() => {
    const w = window as unknown as { __screen: MediaStream | null; __pcs?: RTCPeerConnection[] };
    const captured = w.__screen?.getVideoTracks()[0];
    const sender = (w.__pcs ?? []).flatMap((pc) => pc.getSenders()).find((s) => captured !== undefined && s.track?.id === captured.id);
    // Smallest first, so the last is the largest.
    const top = sender?.getParameters().encodings.at(-1);
    const { width, height } = captured?.getSettings() ?? {};
    if (top === undefined || width === undefined || height === undefined) return null;
    const scale = top.scaleResolutionDownBy ?? 1;
    return { width: Math.round(width / scale), height: Math.round(height / scale), maxFramerate: top.maxFramerate };
  });

// Waits until a measured readout matches five times in a row, a second apart. A
// new picture size starts the measured rate again from nothing, so one reading
// would match on the way up to a rate that is too high.
async function settlesAt(line: Locator, readout: RegExp): Promise<void> {
  await expect(async () => {
    for (let i = 0; i < 5; i++) {
      if (i > 0) await line.page().waitForTimeout(1000);
      expect(await line.textContent()).toMatch(readout);
    }
  }).toPass({ timeout: 30_000 });
}

// A switch for LiveKit's signal to a page: once on, every socket the page
// opens to LiveKit from then gets its frames from the server 500 ms late, in
// order. Installed before the page loads: a route reaches only the sockets
// made after it.
//
// The server's close is as late as its frames, and comes after them, as on a
// slow network (issue #781). LiveKit closes the socket straight after the
// leave that says the room was deleted: a close passed on at once overtook
// that leave, which never reached the page, and the page took the deleted
// room for a lost connection.
interface LateSignal {
  on: boolean;
}

async function routeSignal(page: Page, late: LateSignal): Promise<void> {
  await page.routeWebSocket(/\/rtc/, (ws) => {
    const server = ws.connectToServer();
    const slow = late.on;
    const after = (send: () => void) => {
      if (slow) setTimeout(send, 500);
      else send();
    };
    ws.onMessage((m) => {
      server.send(m);
    });
    server.onMessage((m) => {
      after(() => {
        ws.send(m);
      });
    });
    // Handled here, closes are no longer passed on by Playwright: each side's
    // is passed on to the other, the server's in its turn.
    ws.onClose((code, reason) => {
      void server.close({ code, reason });
    });
    server.onClose((code, reason) => {
      after(() => {
        void ws.close({ code, reason });
      });
    });
  });
}

// addToRoom makes the page's voice presence, on its socket and on the read it
// makes after one closes, list some people more in the channel's room than
// the server does: the world has three accounts and a phone's strip is only
// tested with many in voice. The people exist in this test alone; they have no
// connection to LiveKit, and the real ones are left as they are.
async function addToRoom(page: Page, extra: number): Promise<void> {
  const crowded = (text: string): string => {
    const doc = JSON.parse(text) as VoicePresenceV2;
    const rooms = doc.rooms.map((room) =>
      room.audience !== undefined
        ? room
        : {
            ...room,
            participants: [
              ...room.participants,
              ...Array.from({ length: extra }, (_, i) => ({ principal_id: 900_001 + i, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z' })),
            ],
          },
    );
    return JSON.stringify({ ...doc, rooms });
  };
  await page.routeWebSocket(/\/v1\/voice\/ws/, (ws) => {
    const server = ws.connectToServer();
    ws.onMessage((m) => { server.send(m); });
    server.onMessage((m) => { ws.send(typeof m === 'string' ? crowded(m) : m); });
    ws.onClose((code, reason) => { void server.close({ code, reason }); });
    server.onClose((code, reason) => { void ws.close({ code, reason }); });
  });
  await page.route(/\/v1\/channels\/[^/]+\/voice$/, async (route) => {
    if (route.request().method() !== 'GET') return route.fallback();
    const reply = await route.fetch();
    return route.fulfill({ response: reply, body: crowded(await reply.text()) });
  });
}

// expectComposerShown checks, as the page is (nothing is scrolled to it), that
// the composer's box and Send lie wholly inside the window and that a tap on
// each reaches it: nothing is drawn over them.
async function expectComposerShown(page: Page, what: string): Promise<void> {
  const window = page.viewportSize();
  if (window === null) throw new Error('no window size');
  for (const element of [page.getByLabel('Message #voice-room'), page.getByRole('button', { name: 'Send' })]) {
    const box = await element.boundingBox();
    if (box === null) throw new Error(`${what}: the composer has no box`);
    const where = `${what}: at y ${String(box.y)}, ${String(box.height)} high, in a ${String(window.height)} px window`;
    expect(box.y, where).toBeGreaterThanOrEqual(0);
    expect(box.y + box.height, where).toBeLessThanOrEqual(window.height);
    const reached = await element.evaluate((el) => {
      const r = el.getBoundingClientRect();
      const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      return at !== null && (at === el || el.contains(at));
    });
    expect(reached, `${what}: something is drawn over the composer`).toBe(true);
  }
}

const micAsks = (page: Page) => page.evaluate(() => (window as unknown as { __micAsks: number }).__micAsks);

test.describe('screen share with LiveKit', () => {
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('screen share needs Docker for the pinned LiveKit image, and there is none');
      info.skip(true, 'Docker is not available; the screen share suite needs it (it fails, rather than skips, when CI is set)');
      return;
    }
    const { loadWorld } = await import('./world');
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
  });
  test.afterAll(() => {
    stopWorld?.();
  });

  // A person of this spec: enter (people.ts) with the instrument script, and
  // optionally the late signal, the crowded room, and more to do before the
  // page loads.
  function person(browser: Browser, who: 'alice' | 'bob' | 'carol' | Member, options?: BrowserContextOptions, late?: LateSignal, crowd = 0, also?: (page: Page) => Promise<void>): Promise<Someone> {
    return enter(browser, vw, typeof who === 'string' ? vw[who] : who, {
      ...(options === undefined ? {} : { context: options }),
      before: async (page) => {
        await page.addInitScript(instrument);
        if (late !== undefined) await routeSignal(page, late);
        if (crowd > 0) await addToRoom(page, crowd);
        await also?.(page);
      },
    });
  }

  async function share(p: Someone): Promise<void> {
    const voice = voiceRegion(p.page);
    // Said before the picker opens. Which sound depends on the platform the
    // browser reports (Playwright's desktop Chrome says Windows).
    await expect(voice).toContainText(/Sound: .*tab shares its (own )?sound/);
    await voice.getByRole('button', { name: 'Share screen' }).click();
    await expect(voice).toContainText('You are sharing your screen with sound.', { timeout: 30_000 });
  }

  // How many times the picker was opened on this page.
  const picks = (page: Page) => page.evaluate(() => (window as unknown as { __picks: number }).__picks);

  async function watching(p: Someone, who = 'alice'): Promise<void> {
    // Exactly Watch: a name match is otherwise a substring, and "Stop
    // watching" on a view already open would be pressed instead (issue #1930).
    await p.page.getByRole('button', { name: 'Watch stream', exact: true }).click({ timeout: 30_000 });
    const view = shareView(p.page);
    await expect(view).toContainText(`${who} · LIVE`);
    await expect(view.locator('audio')).toHaveJSProperty('muted', false);
    await expect(view.getByRole('button', { name: 'Mute share' })).toBeVisible();
    await expectPlaying(p.page);
    // Frames arrive and keep arriving.
    await expect.poll(async () => (await inbound(p.page)).frames, { timeout: 30_000 }).toBeGreaterThan(10);
    const before = (await inbound(p.page)).frames;
    await expect.poll(async () => (await inbound(p.page)).frames, { timeout: 15_000 }).toBeGreaterThan(before);
  }

  // The share's sound is really playing with no further click: not paused
  // (autoplay policy may have refused it) and its clock moving. Unmuted alone
  // proves nothing. Only the viewer's earlier Watch click is a gesture; the
  // config sets no autoplay flag.
  async function expectPlaying(page: Page): Promise<void> {
    const audio = shareView(page).locator('audio');
    await expect.poll(() => audio.evaluate((a: HTMLAudioElement) => !a.paused && a.readyState >= 2), { timeout: 15_000, message: 'the share audio element plays' }).toBe(true);
    const t0 = await audio.evaluate((a: HTMLAudioElement) => a.currentTime);
    await expect.poll(() => audio.evaluate((a: HTMLAudioElement) => a.currentTime), { timeout: 10_000, message: 'the share audio clock advances' }).toBeGreaterThan(t0);
    expect(await audio.evaluate((a: HTMLAudioElement) => a.paused)).toBe(false);
  }

  // Nothing secret anywhere on the page, and no policy refused anything: the
  // page's Permissions-Policy lets it capture a screen.
  //
  // Until the camera was the page's own (ADR-015, #1242), Chromium reported
  // camera=() once per share, from the picker call itself (a bare
  // getDisplayMedia() made it). With camera=(self) it reports nothing, and
  // any report fails. A stopped share's 204 is read to its end, as a transmit
  // report's is, so no request to conchd counts as failed.
  const expectClean = (p: Someone) => expectCleanPage(vw, p);

  async function shareRows(): Promise<{ action: string; detail: string }[]> {
    return (await vw.audit()).filter((e) => e.action.startsWith('voice_share_')).map(({ action, detail }) => ({ action, detail }));
  }

  test('a watched fake screen pops out and Stop watching closes picture-in-picture', async ({ browser, browserName }) => {
    test.skip(browserName !== 'chromium', 'The browser video PiP API is exercised in Chromium.');
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      await joinVoice(a, 'Join voice');
      await share(a);
      await joinVoice(b, 'Watch only');
      await test.step('Receive live screen video and audio', () => watching(b));
      const before = { microphone: await micAsks(b.page), picker: await picks(b.page) };
      const view = shareView(b.page);
      const video = view.locator('video');
      await view.getByLabel('Share volume', { exact: true }).fill('0.3');
      // Playback can take long enough for the controls to fade. Keyboard
      // activation works even when the row no longer receives pointer events.
      await view.getByRole('button', { name: 'Mute share', exact: true }).press('Enter');
      // RTP counters include the preview. PiP needs metadata on this video.
      await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.videoWidth), { message: 'the watched video has loaded its picture' }).toBeGreaterThan(0);
      await view.getByRole('button', { name: 'Pop out', exact: true }).click();
      await expect.poll(() => video.evaluate((v) => document.pictureInPictureElement === v), { message: 'Pop out opens PiP for the watched video' }).toBe(true);
      await expect(view.getByRole('button', { name: 'Return to stage', pressed: true })).toBeVisible();
      await expect(view.locator('audio')).toHaveJSProperty('volume', 0.3);
      await expect(view.locator('audio')).toHaveJSProperty('muted', true);
      const frames = (await inbound(b.page)).frames;
      await expect.poll(async () => (await inbound(b.page)).frames).toBeGreaterThan(frames);
      expect({ microphone: await micAsks(b.page), picker: await picks(b.page) }).toEqual(before);
      // Closing the PiP window puts the picture back on the stage, still
      // playing, in the same video element.
      await view.getByRole('button', { name: 'Return to stage', exact: true }).click();
      await expect.poll(() => b.page.evaluate(() => document.pictureInPictureElement === null), { message: 'Return to stage closes PiP' }).toBe(true);
      await expect(view.getByRole('button', { name: 'Pop out', pressed: false })).toBeVisible();
      await expect(video).toHaveCount(1);
      const back = (await inbound(b.page)).frames;
      await expect.poll(async () => (await inbound(b.page)).frames).toBeGreaterThan(back);
      // Popped out again, Stop watching closes it.
      await view.getByRole('button', { name: 'Pop out', exact: true }).click();
      await expect.poll(() => video.evaluate((v) => document.pictureInPictureElement === v), { message: 'Pop out reopens PiP for the watched video' }).toBe(true);
      expect({ microphone: await micAsks(b.page), picker: await picks(b.page) }).toEqual(before);
      await view.getByRole('button', { name: 'Stop watching', exact: true }).click();
      await expect.poll(() => b.page.evaluate(() => document.pictureInPictureElement === null), { message: 'Stop watching closes PiP' }).toBe(true);
      await expect(view).toHaveCount(0);
      await expectClean(b);
    } finally {
      await a.close();
      await b.close();
    }
  });

  // Issue #1084 (browser UX audit 4, F7): starting a share leaves no console
  // error. Until #1242 it left one, the camera report that Chromium made by
  // itself when getDisplayMedia opened the picker under camera=(); with the
  // camera the page's own there is none. The share asks for no request that
  // is known to fail.
  test('F7 starting a share at 1440×900 logs no console error', async ({ browser }) => {
    const a = await person(browser, 'alice', { viewport: { width: 1440, height: 900 } });
    try {
      await joinVoice(a, 'Join voice');
      await share(a);
      await a.watch.settled();
      const errors = a.watch.console.filter((l) => l.startsWith('error: '));
      expect(errors).toEqual([]);
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(voiceRegion(a.page)).toContainText('You stopped sharing.');
      await expectClean(a);
    } finally {
      await a.close();
    }
  });

  test('a live quality change appears in the sent and received readouts, and the choice survives a reload', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await share(a);
      await watching(b);
      // Focused, so bob takes the top layer: an unfocused watched tile is held
      // to the lowest (voice-multi-share.md §8).
      await shareView(b.page).getByRole('button', { name: "Focus alice's screen" }).click();
      await expect(shareView(b.page)).toContainText(/\d+×\d+ · \d+ fps · \d+\.\d Mbps/, { timeout: 30_000 });

      // The default is 1080p at 30 fps (#3127).
      await expect.poll(() => askedOfEncoder(a.page)).toEqual({ width: 1920, height: 1080, maxFramerate: 30 });

      const voice = voiceRegion(a.page);
      await voice.getByRole('button', { name: 'Voice options' }).click();
      await voice.getByLabel('Share resolution').selectOption('720p');
      await voice.getByLabel('Share frame rate').selectOption('15');
      // The choice reaches the encoder whole. The readouts then show the size
      // and a rate that stays at 15 or less (16 now and then, as it is counted
      // over a second): a busy computer sends fewer than the 15 asked for, so
      // the number itself is not expected (#3727).
      await expect.poll(() => askedOfEncoder(a.page), { message: 'the encoder is asked for the choice' }).toEqual({ width: 1280, height: 720, maxFramerate: 15 });
      await settlesAt(voice, /Sending: 1280×720 · ([1-9]|1[0-6]) fps/);
      await settlesAt(shareView(b.page), /1280×720 · ([1-9]|1[0-6]) fps · \d+\.\d Mbps/);
      expect(await picks(a.page), 'a quality change opens no new picker').toBe(1);
      await expect(voice).toContainText('You are sharing your screen with sound.');

      // End the share before the reload, and wait for its row: a share that
      // ends with the page logs its stop late, in the next test's window.
      await voice.getByRole('button', { name: 'Stop sharing' }).click();
      await expect.poll(async () => (await shareRows()).at(-1)?.action, { timeout: 15_000 }).toBe('voice_share_stopped');
      await a.page.reload();
      await openChannel(a.page, vw.channel);
      await joinVoice(a, 'Join voice');
      await voiceRegion(a.page).getByRole('button', { name: 'Voice options' }).click();
      await expect(voiceRegion(a.page).getByLabel('Share resolution')).toHaveValue('720p');
      await expect(voiceRegion(a.page).getByLabel('Share frame rate')).toHaveValue('15');
      await expectClean(a);
      await expectClean(b);
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  // Issue #1660: the sharer's line says what was asked beside what is sent.
  // The fake screen on a runner may or may not reach 60 fps; either outcome is
  // accepted and recorded. A reason must never show while on target.
  test('the sharer\'s readout shows what was asked beside what is sent', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await share(a);
      // The top layer sends only while a viewer takes it: bob watches it
      // focused, as in the live quality change test.
      await watching(b);
      await shareView(b.page).getByRole('button', { name: "Focus alice's screen" }).click();
      const voice = voiceRegion(a.page);
      await voice.getByRole('button', { name: 'Voice options' }).click();
      await voice.getByLabel('Share resolution').selectOption('1080p');
      await voice.getByLabel('Share frame rate').selectOption('60');
      const line = voice.getByRole('status', { name: 'Share quality' });
      await expect(line).toContainText('Asked 1080p · 60 fps', { timeout: 30_000 });
      await expect(line).toContainText(/Sending: \d+×\d+ · \d+ fps/, { timeout: 30_000 });
      // Sample for a while: past the 5 s hold, a reason may appear if the
      // runner falls short, and only then.
      let outcome = 'on target';
      // Samples in a row on target (the rate at 80% of 60 or more, at full
      // size; the component compares the unrounded rate, so 49 shown is
      // safely above 47.99): the reason clears 5 s after recovery and the
      // sampling is about a second apart, so a run of 9 on target must show
      // none.
      let steady = 0;
      for (let i = 0; i < 16; i++) {
        await a.page.waitForTimeout(1000);
        const text = (await line.textContent()) ?? '';
        const sent = /Sending: (\d+)×(\d+) · (\d+) fps/.exec(text);
        const reason = /Limited by (CPU|bandwidth)|smaller than|doesn't say why/.exec(text)?.[0];
        if (reason !== undefined) outcome = `reason: ${reason}`;
        const onTarget = sent !== null && Number(sent[3]) >= 49 && Number(sent[1]) === 1920 && Number(sent[2]) === 1080;
        steady = onTarget ? steady + 1 : 0;
        if (steady >= 9) expect(reason, 'a reason never shows while on target').toBeUndefined();
      }
      test.info().annotations.push({ type: 'readout', description: `${outcome}: ${(await line.textContent()) ?? ''}` });
      await voice.getByRole('button', { name: 'Stop sharing' }).click();
      await expect.poll(async () => (await shareRows()).at(-1)?.action, { timeout: 15_000 }).toBe('voice_share_stopped');
      await expectClean(a);
      await expectClean(b);
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  // Issue #1660, review: an unfocused viewer holds the top layer to the lowest,
  // dynacast stops it, and the sent picture is a lower layer. That is the
  // sender doing what viewers asked, not a shortfall: no reason shows.
  test('a share every viewer holds unfocused shows no reason for the smaller layer', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await share(a);
      await watching(b);
      const line = voiceRegion(a.page).getByRole('status', { name: 'Share quality' });
      await expect(line).toContainText('Asked 1080p · 30 fps', { timeout: 30_000 });
      await expect(line).toContainText(/Sending: \d+×\d+ · \d+ fps/, { timeout: 30_000 });
      // Past the 5 s hold and well beyond.
      for (let i = 0; i < 12; i++) {
        await a.page.waitForTimeout(1000);
        const text = (await line.textContent()) ?? '';
        expect(text, 'no reason for a layer nobody takes').not.toMatch(/Limited by|smaller than|doesn't say why/);
      }
      test.info().annotations.push({ type: 'readout', description: (await line.textContent()) ?? '' });
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect.poll(async () => (await shareRows()).at(-1)?.action, { timeout: 15_000 }).toBe('voice_share_stopped');
      await expectClean(a);
      await expectClean(b);
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  // A raise reaches a viewer whose view needs the larger picture (issue #3656).
  // The larger picture is the top layer, and it is sent only while a viewer
  // asks for it: a watched stream that is not focused is held to 720p
  // (voice-multi-share.md §8), and LiveKit has the sharer stop a layer nobody
  // asks for after 5 s (dynacast_pause_delay). So bob watches it focused, full
  // screen in a 1080p window. This test once left him unfocused and read the
  // sharer's line alone: it passed only when the raise came within those 5 s,
  // before the layer was stopped, and proved nothing of what bob saw.
  test('raising the quality during a share reaches the viewer', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob', fullHD);
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      const voice = voiceRegion(a.page);
      await share(a);
      await watching(b);
      await shareView(b.page).getByRole('button', { name: "Focus alice's screen" }).click();
      // From the keyboard: the controls fade 3 s after the pointer last moved,
      // and a click on a faded one waits for ever; a key press shows them.
      await shareView(b.page).getByRole('button', { name: 'Full screen', exact: true }).press('Enter');
      await expect.poll(() => b.page.evaluate(() => document.fullscreenElement !== null)).toBe(true);
      // The default is 1080p (#3127). Bob has the top layer from here on, so
      // 720p below is that layer made smaller and not the held layer under it.
      await expect(shareView(b.page)).toContainText(/1920×1080 · \d+ fps/, { timeout: 30_000 });
      await voice.getByRole('button', { name: 'Voice options' }).click();
      await voice.getByLabel('Share resolution').selectOption('720p');
      await expect(voice).toContainText('Sending: 1280×720', { timeout: 30_000 });
      await expect(shareView(b.page)).toContainText(/1280×720 · \d+ fps/, { timeout: 30_000 });
      await voice.getByLabel('Share resolution').selectOption('1080p');
      await expect(voice).toContainText('Sending: 1920×1080', { timeout: 30_000 });
      await expect(shareView(b.page)).toContainText(/1920×1080 · \d+ fps · \d+\.\d Mbps/, { timeout: 30_000 });
      expect(await picks(a.page), 'a quality change opens no new picker').toBe(1);
      await expectClean(a);
      await expectClean(b);
      // End the share and wait for its row, so its stop is not logged late
      // in the next test's window.
      await voice.getByRole('button', { name: 'Stop sharing' }).click();
      await expect.poll(async () => (await shareRows()).at(-1)?.action, { timeout: 15_000 }).toBe('voice_share_stopped');
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  // Issue #3658: Full screen on a stream that was never focused shows the
  // larger picture for as long as it is full screen, and gives it up after.
  test('a watched stream opened full screen without focusing it gets the larger picture, and gives it up afterwards', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob', fullHD);
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      const voice = voiceRegion(a.page);
      const view = shareView(b.page);
      await share(a);
      await watching(b);
      // Bob holds the 720p layer, and LiveKit has alice stop the one above it
      // once nobody has asked for it for 5 s. From here the larger picture
      // comes only because it is asked for.
      await expect(view).toContainText(/1280×720 · \d+ fps/, { timeout: 30_000 });
      await expect(voice).toContainText('Sending: 1280×720', { timeout: 30_000 });
      // From the keyboard, as the controls fade 3 s after the pointer moved.
      await view.getByRole('button', { name: 'Full screen', exact: true }).press('Enter');
      await expect.poll(() => b.page.evaluate(() => document.fullscreenElement !== null)).toBe(true);
      await expect(view).toContainText(/1920×1080 · \d+ fps/, { timeout: 30_000 });
      await expect(voice).toContainText('Sending: 1920×1080', { timeout: 30_000 });
      // Out of full screen, never focused: held again, and alice stops
      // sending the larger one.
      await b.page.evaluate(() => document.exitFullscreen());
      await expect.poll(() => b.page.evaluate(() => document.fullscreenElement === null)).toBe(true);
      // The browser drops the focus; it is back where it was (#3724).
      await expect(view.getByRole('button', { name: 'Full screen', exact: true })).toBeFocused();
      await expect(view.getByRole('button', { name: "Focus alice's screen" })).toHaveCount(1);
      await expect(view).toContainText(/1280×720 · \d+ fps/, { timeout: 30_000 });
      await expect(voice).toContainText('Sending: 1280×720', { timeout: 30_000 });
      await expectClean(a);
      await expectClean(b);
      // End the share and wait for its row, so its stop is not logged late
      // in the next test's window.
      await voice.getByRole('button', { name: 'Stop sharing' }).click();
      await expect.poll(async () => (await shareRows()).at(-1)?.action, { timeout: 15_000 }).toBe('voice_share_stopped');
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  // Issue #1340: presence lingers a few seconds after a page closes without
  // leaving, and reads as the person's voice in another client. Watch only on
  // a new page at once is not refused as a viewer of a voice that is gone.
  test('Watch only at once on a new page, after the old one closed in voice, is connected', async ({ browser }) => {
    const first = await person(browser, 'alice');
    await joinVoice(first, 'Join voice');
    await first.close();
    const second = await person(browser, 'alice');
    try {
      await showView(second.page, 'Voice');
      await voiceRegion(second.page).getByRole('button', { name: 'Watch only' }).click();
      await expect(voiceRegion(second.page)).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
      await expect(voiceRegion(second.page)).not.toContainText('Your voice is not connected');
    } finally {
      await second.close();
    }
  });

  test('a member shares a screen with sound; another watches it without a microphone; a third is told who is sharing; stopping closes the view', async ({ browser }) => {
    const before = (await shareRows()).length;
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    const c = await person(browser, 'carol');
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await joinVoice(c, 'Join voice');
      await share(a);

      // B watches, having asked for no microphone, and the share's sound
      // plays at once while A's microphone is shut.
      await expect(b.page.locator('.call-share').filter({ hasText: 'alice · LIVE' })).toBeVisible();
      await watching(b);
      expect(await micAsks(b.page), 'a watch-only page asks for no microphone').toBe(0);
      await expect(shareView(b.page)).toContainText('with sound', { timeout: 15_000 });
      const sound = (await inbound(b.page)).audioBytes;
      await expect.poll(async () => (await inbound(b.page)).audioBytes, { timeout: 15_000 }).toBeGreaterThan(sound + 2000);
      // The channel list says so, from the occupancy document (#2555, part
      // 2): alice's row under the channel carries the LIVE pill. Beside the
      // list the strip has no roster of its own (#3365).
      const listed = (page: Page) => page.getByRole('navigation', { name: 'Channels' }).getByRole('list', { name: 'In voice in #voice-room' });
      const listedLive = (page: Page) => listed(page).getByRole('button', { name: 'alice, sharing their screen' });
      await expect(listedLive(b.page).getByText('LIVE', { exact: true })).toBeVisible({ timeout: 15_000 });
      await expect(listed(b.page).locator('.live-badge')).toHaveCount(1);

      // C may share beside A; the button is enabled and has no
      // description (the default has no caution).
      const cShare = voiceRegion(c.page).getByRole('button', { name: 'Share screen' });
      await expect(cShare).toBeEnabled();
      await expect(cShare).toHaveAccessibleDescription('');

      // A stops; B's view closes, and B is told. A's own note is gone within
      // a few seconds (issue #642, N03).
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(voiceRegion(a.page)).toContainText('You stopped sharing.');
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });
      await expect(b.page.locator('.stage').getByRole('status').filter({ hasText: 'alice stopped sharing.' })).toBeVisible();
      await expect(voiceRegion(b.page).getByRole('button', { name: 'Watch stream' })).toHaveCount(0);
      // The list's pill goes with the share; alice is still listed in voice.
      await expect(listed(b.page).locator('.live-badge')).toHaveCount(0, { timeout: 15_000 });
      await expect(listed(b.page).getByRole('button', { name: 'alice', exact: true })).toBeVisible();
      await expect(voiceRegion(a.page)).not.toContainText('You stopped sharing.', { timeout: 8000 });
      await expect.poll(async () => (await shareRows()).slice(before).map((r) => r.action), { timeout: 15_000 }).toEqual(['voice_share_started', 'voice_share_stopped']);
      expect((await shareRows()).at(-1)?.detail).toContain('reason=self');

      // B chooses to talk: only now is the microphone asked for.
      await voiceRegion(b.page).getByRole('button', { name: 'Use microphone' }).click();
      await expect(voiceRegion(b.page)).not.toContainText('Watch only');
      await expect.poll(() => micAsks(b.page)).toBe(1);
      await expectClean(a);
      for (const p of [b, c]) await expectClean(p);
    } finally {
      for (const p of [a, b, c]) await p.close();
    }
  });

  // Issue #2864: the sharer sees a small live preview of their own screen,
  // played from the capture itself, muted: one video track is sent, the one
  // shown, and nothing is received. A viewer's view is as it was: no tile of
  // theirs is the sharer's own. Stopping takes the preview away.
  test('the sharer sees a muted preview of the capture they send, the viewer sees none, and Stop takes it away', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    const own = (page: Page) => page.getByRole('region', { name: 'Your stream' });
    const preview = (page: Page) => page.locator('video[aria-label="Preview of your screen"]');
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await share(a);

      await expect(own(a.page)).toBeVisible({ timeout: 30_000 });
      await expect(own(a.page).getByText('LIVE', { exact: true })).toBeVisible();
      await expect.poll(() => preview(a.page).evaluate((video: HTMLVideoElement) => {
        const w = window as unknown as { __screen: MediaStream | null; __pcs?: RTCPeerConnection[] };
        const captured = w.__screen?.getVideoTracks()[0];
        const shown = video.srcObject instanceof MediaStream ? video.srcObject.getVideoTracks()[0] : undefined;
        const sent = (w.__pcs ?? []).flatMap((pc) => pc.getSenders()).map((sender) => sender.track).filter((track) => track?.kind === 'video' && track.readyState === 'live');
        const received = (w.__pcs ?? []).flatMap((pc) => pc.getReceivers()).filter((r) => r.track.kind === 'video' && !r.track.muted);
        return {
          shownIsCapture: captured !== undefined && shown?.id === captured.id,
          sentVideo: sent.length,
          sentIsCapture: sent.every((track) => track?.id === captured?.id),
          receivedVideo: received.length,
          playing: video.readyState >= 2 && video.videoWidth > 0,
          muted: video.muted,
          sound: video.srcObject instanceof MediaStream ? video.srcObject.getAudioTracks().length : -1,
        };
      }), { message: 'the preview plays the capture that is sent, and nothing more is sent or received', timeout: 30_000 }).toEqual({
        shownIsCapture: true, sentVideo: 1, sentIsCapture: true, receivedVideo: 0, playing: true, muted: true, sound: 0,
      });
      expect(await nextPicture(preview(a.page)), 'the preview\'s pictures keep coming').toBe(true);
      // A small thumbnail, not a stage.
      const box = await preview(a.page).boundingBox();
      expect(box?.width ?? 0, 'the preview is a thumbnail').toBeLessThanOrEqual(200);
      expect(box?.width ?? 0, 'the preview is drawn').toBeGreaterThan(0);
      await expect(a.page.locator('audio[aria-label$="stream audio"]')).toHaveCount(0);

      // The viewer sees alice's stream as before, and no preview of their own.
      await expect(b.page.locator('.call-share').filter({ hasText: 'alice · LIVE' })).toBeVisible();
      await expect(own(b.page)).toHaveCount(0);
      await expect(preview(b.page)).toHaveCount(0);
      await watching(b);
      await expect(own(b.page)).toHaveCount(0);

      // Stop: the preview goes, with no frozen last frame left behind.
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(own(a.page)).toHaveCount(0, { timeout: 30_000 });
      await expect(preview(a.page)).toHaveCount(0);
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });
      await expectClean(a);
      await expectClean(b);
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  // Issue #2878: the preview shows about one picture a second, not each of the
  // capture's, and what is sent is the same with it and without it.
  test('P2878 the sharer\'s preview is drawn about once a second, and changes nothing that is sent', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const own = a.page.getByRole('region', { name: 'Your stream' });
    const preview = a.page.getByLabel('Preview of your screen', { exact: true });
    // What six seconds bring: the preview's pictures, how often it was played
    // for one (at most once a second, however slow the machine is; a slow one
    // may show a frame or two more before it is paused), and what is sent.
    const sixSeconds = () => a.page.evaluate(async () => {
      const w = window as unknown as { __screen: MediaStream | null; __pcs?: RTCPeerConnection[] };
      const read = async () => {
        let source = 0, sent = 0, streams = 0, size = '';
        for (const pc of w.__pcs ?? []) {
          if (pc.signalingState === 'closed') continue;
          (await pc.getStats()).forEach((r: { type: string; kind?: string; frames?: number; framesSent?: number; width?: number; height?: number }) => {
            if (r.kind !== 'video') return;
            if (r.type === 'media-source') {
              source += r.frames ?? 0;
              size = `${String(r.width)}x${String(r.height)}`;
            }
            if (r.type === 'outbound-rtp') {
              streams++;
              sent += r.framesSent ?? 0;
            }
          });
        }
        const video = document.querySelector<HTMLVideoElement>('video[aria-label="Preview of your screen"]');
        return { source, sent, streams, size, pictures: video?.getVideoPlaybackQuality().totalVideoFrames ?? 0 };
      };
      const before = await read();
      let plays = 0;
      const played = () => { plays++; };
      document.addEventListener('play', played, true);
      const from = performance.now();
      await new Promise((done) => { window.setTimeout(done, 6000); });
      const seconds = Math.ceil((performance.now() - from) / 1000);
      document.removeEventListener('play', played, true);
      const after = await read();
      const track = w.__screen?.getVideoTracks()[0];
      return {
        seconds, plays, pictures: after.pictures - before.pictures, source: after.source - before.source, sent: after.sent - before.sent,
        same: { streams: after.streams, size: after.size, track: track?.id, state: track?.readyState, asked: JSON.stringify(track?.getConstraints()), settings: JSON.stringify(track?.getSettings()) },
      };
    });
    try {
      await joinVoice(a, 'Join voice');
      await share(a);
      await expect(preview).toBeVisible({ timeout: 30_000 });
      expect(await nextPicture(preview)).toBe(true);
      const shown = await sixSeconds();
      await own.getByRole('button', { name: 'Hide preview of your screen' }).click();
      const hidden = await sixSeconds();
      const told = JSON.stringify({ shown, hidden });
      expect(shown.pictures, `the preview is not frozen: ${told}`).toBeGreaterThanOrEqual(2);
      expect(shown.plays, `it is played again and again: ${told}`).toBeGreaterThanOrEqual(2);
      expect(shown.plays, `and at most once a second: ${told}`).toBeLessThanOrEqual(shown.seconds);
      expect(hidden, `hidden, it is not drawn: ${told}`).toMatchObject({ plays: 0, pictures: 0 });
      expect(Math.min(shown.sent, hidden.sent), `frames are sent all along: ${told}`).toBeGreaterThan(0);
      expect(shown.same, 'the capture and what is sent of it').toEqual(hidden.same);
      expect(shown.same.state).toBe('live');
      await own.getByRole('button', { name: 'Show preview of your screen' }).click();
      expect(await nextPicture(preview), 'shown again, it lives').toBe(true);
      test.info().annotations.push({ type: 'preview', description: told });
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(own).toHaveCount(0, { timeout: 30_000 });
      await expectClean(a);
    } finally {
      await a.close();
    }
  });

  // Issue #1485: the viewer's share volume is kept across shares, and the
  // next share's sound plays (not just unmuted) at that volume.
  test('a second share plays at the volume the viewer set on the first', async ({ browser }) => {
    const before = (await shareRows()).length;
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await share(a);
      await watching(b);
      await shareView(b.page).getByLabel('Share volume').fill('0.25');
      await expect(shareView(b.page).locator('audio')).toHaveJSProperty('volume', 0.25);
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });

      await share(a);
      await watching(b);
      await expect(shareView(b.page).locator('audio')).toHaveJSProperty('volume', 0.25);
      await expect(shareView(b.page).getByLabel('Share volume')).toHaveValue('0.25');
      await expectPlaying(b.page);
      // End it cleanly: a share left running closes later as an idle stop,
      // into the next test's audit window.
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });
      await expect.poll(async () => (await shareRows()).length, { timeout: 15_000 }).toBeGreaterThanOrEqual(before + 4);
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  test("the browser's own stop control, leaving voice and an operator each end the share for the viewer, and the sharer is told why", async ({ browser }) => {
    const before = (await shareRows()).length;
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');

      // The browser's stop control: the capture ends.
      await share(a);
      await watching(b);
      await a.page.evaluate(() => {
        const screen = (window as unknown as { __screen: MediaStream | null }).__screen;
        // What the browser does when its own stop control is pressed.
        screen?.getVideoTracks()[0]?.dispatchEvent(new Event('ended'));
      });
      await expect(voiceRegion(a.page)).toContainText('Sharing stopped from the browser.');
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });

      // An operator stops it. The sharer is told it was an operator (issue
      // #487), from the reason in their own presence; the viewer is told
      // nothing of why.
      await share(a);
      await watching(b);
      expect(await vw.stopShareAsOperator(vw.alice)).toBe(204);
      await expect(voiceRegion(a.page)).toContainText('An operator stopped your share.', { timeout: 15_000 });
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });
      await expect(voiceRegion(b.page)).not.toContainText(/operator|ended your share/);

      // Leaving voice.
      await share(a);
      await watching(b);
      await voiceRegion(a.page).getByRole('button', { name: 'Leave voice' }).click();
      await expect(voiceRegion(a.page)).toContainText('Not in voice', { timeout: 10_000 });
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });

      await expect
        .poll(async () => (await shareRows()).slice(before).map((r) => `${r.action} ${/reason=(\w+)/.exec(r.detail)?.[1] ?? ''}`.trim()), { timeout: 15_000 })
        .toEqual([
          'voice_share_started',
          'voice_share_stopped self',
          'voice_share_started',
          'voice_share_stopped operator',
          'voice_share_started',
          'voice_share_stopped self',
        ]);
      await expectClean(a);
      await expectClean(b);
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  // Issue #3825: a restarted conchd has forgotten the share and why it ended.
  // Nobody stopped it, and the page says what it knows: its own connection to
  // the server was interrupted.
  test('a share ended by a restart of conchd is said to have ended with the connection, not to be an operator\'s stop', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await share(a);
      await watching(b);
      await vw.restartConchd();
      const alice = voiceRegion(a.page);
      await expect(alice).toContainText('Your share ended because the connection to the server was interrupted.', { timeout: 15_000 });
      await expect(alice).not.toContainText(/operator|You left voice/);
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });
      await expect(voiceRegion(b.page)).not.toContainText('Waiting for the picture');
      // Voice went on, and sharing works again.
      await share(a);
      await alice.getByRole('button', { name: 'Stop sharing' }).click();
      await expect(alice).toContainText('You stopped sharing.');
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  // The state of the one screen this page captured, and how often it picked.
  const capture = (page: Page) =>
    page.evaluate(() => {
      const w = window as unknown as { __screen: MediaStream | null; __picks: number };
      return { picks: w.__picks, state: w.__screen?.getVideoTracks()[0]?.readyState ?? null };
    });

  // Issue #3857: for a few seconds conchd cannot reach LiveKit, and shows
  // nobody in voice. The picture goes on by itself afterwards, so the share
  // does. While it cannot tell, Stop sharing and Leave voice work at once.
  test('a LiveKit that freezes for 5 s does not end a share, and a stop or a leave meanwhile is at once', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    const alice = voiceRegion(a.page);
    // frozen runs while LiveKit is frozen and conchd has told both pages.
    const frozen = async (then: () => Promise<void>) => {
      vw.pauseLiveKit();
      try {
        for (const p of [a, b]) await expect(voiceRegion(p.page)).toContainText('Voice server unreachable.', { timeout: 10_000 });
        await then();
      } finally {
        vw.unpauseLiveKit();
      }
    };
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await share(a);
      await watching(b);
      const rows = (await shareRows()).length;
      const began = Date.now();
      await frozen(async () => {
        await expect(alice.getByRole('button', { name: 'Stop sharing' })).toBeVisible();
        await a.page.waitForTimeout(Math.max(0, began + 5_000 - Date.now()));
      });
      const thawed = (await inbound(b.page)).frames;
      await expect.poll(async () => (await inbound(b.page)).frames, { timeout: 15_000, message: 'new pictures reach the viewer' }).toBeGreaterThan(thawed + 20);
      await expect(alice).not.toContainText('Voice server unreachable.', { timeout: 15_000 });
      await expect(alice).toContainText('You are sharing your screen');
      await expect(shareView(b.page)).toContainText('alice · LIVE');
      expect(await capture(a.page)).toEqual({ picks: 1, state: 'live' });
      expect((await shareRows()).length, 'the same claim').toBe(rows);

      // Stopped while LiveKit is away.
      await frozen(async () => {
        const at = Date.now();
        await alice.getByRole('button', { name: 'Stop sharing' }).click();
        await expect.poll(async () => (await capture(a.page)).state, { intervals: [50] }).toBe('ended');
        await expect(alice).toContainText('You stopped sharing.');
        expect(Date.now() - at, 'how long the stop took').toBeLessThan(4_000);
      });
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });
      await expect(alice).not.toContainText('Voice server unreachable.', { timeout: 15_000 });

      // Left while LiveKit is away.
      await share(a);
      await frozen(async () => {
        const at = Date.now();
        await alice.getByRole('button', { name: 'Leave voice' }).click();
        await expect.poll(async () => (await capture(a.page)).state, { intervals: [50] }).toBe('ended');
        await expect(alice.getByRole('button', { name: 'Leave voice' })).toHaveCount(0);
        expect(Date.now() - at, 'how long the leave took').toBeLessThan(6_000);
      });
      expect((await capture(a.page)).picks).toBe(2);
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  // Issue #3858: the page gives up a room whose reconnect takes more than 20 s
  // and joins again. The old room's own reconnect was still waiting, and came
  // back with LiveKit: it put the new connection out, and the page said that
  // another device had taken over. A device that really does still says so.
  test('somebody who shared is back in voice after LiveKit froze for 40 s, and only a real second device takes over', async ({ browser }) => {
    test.setTimeout(180_000);
    const a = await person(browser, 'alice');
    const alice = voiceRegion(a.page);
    let second: Someone | undefined;
    try {
      // The page's LiveKit sockets that LiveKit has answered.
      const answered = new Set<WebSocket>();
      a.page.on('websocket', (ws) => {
        if (new URL(ws.url()).pathname.startsWith('/rtc')) ws.on('framereceived', () => answered.add(ws));
      });
      await joinVoice(a, 'Join voice');
      await share(a);
      vw.pauseLiveKit();
      await a.page.waitForTimeout(1_000);
      answered.clear();
      try {
        // The stop makes the SDK reconnect from scratch, and the page's new
        // connection is then the one put out.
        await a.page.waitForTimeout(4_000);
        await alice.getByRole('button', { name: 'Stop sharing' }).click();
        await a.page.waitForTimeout(35_000);
      } finally {
        vw.unpauseLiveKit();
      }
      const tookOver = await observeShareText(a.page, 'Voice', 'You joined voice on another device');
      await expect(alice).toContainText('Connected · #', { timeout: 20_000 });
      // The old room came back 1 to 2 s after the new one was up.
      await a.page.waitForTimeout(5_000);
      expect(await tookOver()).toBe(false);
      expect(answered.size, 'connections to LiveKit since the freeze').toBe(1);
      await expect(alice).toContainText('Connected · #');
      expect((await capture(a.page)).state).toBe('ended');
      await expect(alice.getByRole('button', { name: 'Share screen' })).toBeEnabled();

      second = await person(browser, 'alice');
      await joinVoice(second, 'Join voice');
      await expect(alice).toContainText('You joined voice on another device', { timeout: 15_000 });
      await a.page.waitForTimeout(3_000);
      await expect(alice).toContainText('You joined voice on another device');
      await expect(voiceRegion(second.page)).toContainText('Connected · #');
    } finally {
      await second?.close();
      await a.close();
    }
  });

  // Stop watching says nothing; bob stopping a share alice watches is said
  // for a few seconds. Sharing stays available beside bob's stream, with
  // only the default quality caution in the button's description.
  test('a watched share that ends is said to have stopped, and Share screen stays available throughout', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Join voice');
      await share(b);
      const alice = voiceRegion(a.page);
      const button = alice.getByRole('button', { name: 'Share screen' });
      await expect(button).toBeEnabled();
      await expect(button).toHaveAccessibleDescription('');
      await expect(a.page.locator('.call-share').filter({ hasText: 'bob · LIVE' })).toBeVisible();

      // Alice stops watching herself: nothing is said of bob's share.
      await watching(a, 'bob');
      await shareView(a.page).getByRole('button', { name: 'Stop watching' }).click();
      await expect(shareView(a.page)).toHaveCount(0);
      await a.page.waitForTimeout(1000);
      await expect(alice).not.toContainText('stopped sharing');
      await expect(button).toBeEnabled();

      await watching(a, 'bob');
      const note = a.page.locator('.stage').getByRole('status').filter({ hasText: 'bob stopped sharing.' });
      const stoppedAt = Date.now();
      await voiceRegion(b.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(note).toBeVisible({ timeout: 3000 });
      await expect(shareView(a.page)).toHaveCount(0);
      await expect(button).toBeEnabled({ timeout: Math.max(1, stoppedAt + 3000 - Date.now()) });
      await expect(button).toHaveAccessibleDescription('');
      await expect(alice).not.toContainText('One person shares at a time.');
      await expect(note).toHaveCount(0, { timeout: Math.max(1, stoppedAt + 8000 - Date.now()) });
      // Said for a while, not a flash: it went no sooner than it should.
      expect(Date.now() - stoppedAt, 'how long the note was up').toBeGreaterThan(4000);
      await expectClean(b);
      await expectClean(a);

      // The sharer's own note goes at once when another's share starts
      // (issue #642, N03), not after its few seconds.
      await share(b);
      await voiceRegion(b.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(voiceRegion(b.page)).toContainText('You stopped sharing.');
      await share(a);
      await expect(voiceRegion(b.page)).not.toContainText('You stopped sharing.');
      await expect(b.page.locator('.call-share').filter({ hasText: 'alice · LIVE' })).toBeVisible();
      // Ended here, and its audit row waited for, so a test after this one
      // counts only its own rows.
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect.poll(async () => (await shareRows()).at(-1)?.action, { timeout: 15_000 }).toBe('voice_share_stopped');
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  // Issue #3876, as the camera's (44-camera): LiveKit tells the page to begin
  // again, and conchd's answer is held back to see and hear what is sent before
  // it. Chromium's fake screen is grey and beeps.
  test('a full reconnect to LiveKit sends the same share again, only once conchd has continued the claim; stopped by an operator meanwhile, it stays off', async ({ browser }) => {
    test.setTimeout(120_000);
    const before = (await shareRows()).length;
    let signal: WebSocketRoute | undefined;
    const startOver = () => { signal?.send(JSON.stringify({ leave: { action: 'RECONNECT' } })); };
    const asked: (() => Promise<void>)[] = [];
    const a = await person(browser, 'alice', undefined, undefined, 0, (page) => page.routeWebSocket(/\/rtc/, (ws) => {
      ws.connectToServer();
      signal = ws;
    }));
    const b = await person(browser, 'bob');
    try {
      await a.page.route(/\/voice\/share(\?|$)/, (route) => {
        if (route.request().method() === 'POST' && (route.request().postData() ?? '').includes('"started_at"')) asked.push(() => route.continue());
        else void route.continue();
      });
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await share(a);
      await watching(b);
      // What bob gets: how bright the picture is, 0 to 255 (-1 for none), and how
      // loud the sound was at its loudest since the last reading.
      await b.page.evaluate(() => {
        const w = window as unknown as { __loudest: number };
        w.__loudest = 0;
        const context = new AudioContext();
        let heard: MediaStream | null = null;
        let analyser: AnalyserNode | null = null;
        window.setInterval(() => {
          const stream = document.querySelector<HTMLAudioElement>('section[aria-label="Shared screen"] audio')?.srcObject;
          if (stream instanceof MediaStream && stream !== heard && stream.getAudioTracks().length > 0) {
            heard = stream;
            analyser = context.createAnalyser();
            context.createMediaStreamSource(stream).connect(analyser);
          }
          const samples = new Float32Array(2048);
          analyser?.getFloatTimeDomainData(samples);
          w.__loudest = Math.max(w.__loudest, ...samples);
        }, 30);
      });
      const loudest = () => b.page.evaluate(() => {
        const w = window as unknown as { __loudest: number };
        const was = w.__loudest;
        w.__loudest = 0;
        return was;
      });
      const brightness = () => shareView(b.page).locator('video').evaluate((v) => {
        const video = v as HTMLVideoElement;
        if (video.videoWidth === 0) return -1;
        const canvas = document.createElement('canvas');
        canvas.width = 16;
        canvas.height = 9;
        const ctx = canvas.getContext('2d');
        if (ctx === null) return -1;
        ctx.drawImage(video, 0, 0, 16, 9);
        const { data } = ctx.getImageData(0, 0, 16, 9);
        return data.reduce((sum, n, i) => (i % 4 === 3 ? sum : sum + n), 0) / (data.length / 4 * 3);
      });
      const seenAndHeard = async (what: string) => {
        await expect.poll(brightness, { message: `bob sees alice's screen ${what}`, timeout: 30_000 }).toBeGreaterThan(20);
        await expect.poll(loudest, { message: `bob hears it ${what}`, timeout: 15_000 }).toBeGreaterThan(0.01);
      };
      await seenAndHeard('at first');
      // Everything bob's page says of a share that ended or can be watched.
      await b.page.evaluate(() => {
        const w = window as unknown as { __said: string[] };
        w.__said = [];
        new MutationObserver(() => {
          const text = document.body.textContent;
          for (const words of ['stopped sharing', 'Watch stream', 'is sharing a screen']) if (text.includes(words) && !w.__said.includes(words)) w.__said.push(words);
          if (document.querySelector('section[aria-label="Shared screen"]') === null && !w.__said.includes('no view')) w.__said.push('no view');
        }).observe(document.body, { subtree: true, childList: true, characterData: true });
      });
      const said = () => b.page.evaluate(() => (window as unknown as { __said: string[] }).__said);
      const voice = voiceRegion(a.page);

      startOver();
      await expect.poll(() => asked.length, { message: 'conchd is asked', timeout: 20_000 }).toBe(1);
      await expect(voice).toContainText('Voice is reconnecting. Your share goes on once it is back.');
      // LiveKit has the share again already, and bob gets nothing of it.
      await expect.poll(() => vw.sources(vw.alice), { timeout: 15_000 }).toEqual(['MICROPHONE', 'SCREEN_SHARE', 'SCREEN_SHARE_AUDIO']);
      await expect.poll(brightness, { message: 'bob gets a black picture', timeout: 15_000 }).toBe(0);
      await loudest();
      for (let i = 0; i < 10; i++) {
        await b.page.waitForTimeout(200);
        expect(await brightness()).toBeLessThan(5);
      }
      expect(await loudest(), 'bob hears nothing').toBeLessThan(0.001);
      await asked.shift()?.();
      await expect(voice).toContainText('You are sharing your screen with sound.');
      await expect(voice).not.toContainText('voice room was renewed');
      await seenAndHeard('again');
      expect(await said()).toEqual([]);
      expect(await capture(a.page)).toEqual({ picks: 1, state: 'live' });

      startOver();
      await expect.poll(() => asked.length, { message: 'conchd is asked again', timeout: 20_000 }).toBe(1);
      expect(await vw.stopShareAsOperator(vw.alice)).toBe(204);
      await asked.shift()?.();
      await expect(voice).toContainText('An operator stopped your share.', { timeout: 15_000 });
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });
      expect(await capture(a.page)).toEqual({ picks: 1, state: 'ended' });
      await expect.poll(() => vw.sources(vw.alice), { timeout: 10_000 }).toEqual(['MICROPHONE']);
      const rows = (await shareRows()).slice(before).map((r) => `${r.action} ${/reason=(\w+)/.exec(r.detail)?.[1] ?? ''}`.trim());
      expect(rows).toEqual(['voice_share_started', 'voice_share_stopped operator']);
      for (const p of [a, b]) await expectClean(p);
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  // Issue #516. Disabling a member renews every voice room they are in, which
  // ends the share in progress (reason=rotated). The sharer's page claims it
  // again in the new room and publishes the same capture: the audit shows the
  // share stopped by the renewal and started again. A sharer who is the one
  // disabled gets no session, and the share does not come back.
  test('a share carries on when another member is disabled, and ends for good when the sharer is', async ({ browser, browserName }) => {
    // The viewer waits out the resume of the share that does not come back.
    test.setTimeout(150_000);
    const before = (await shareRows()).length;
    const dave = await vw.addMember('dave');
    const erin = await vw.addMember('erin');
    const late: LateSignal = { on: false };
    const a = await person(browser, 'alice', undefined, late);
    const b = await person(browser, 'bob');
    const d = await person(browser, dave);
    const e = await person(browser, erin);
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await joinVoice(d, 'Join voice');
      await share(a);
      await watching(b);
      // Receiving the stream does not mean conchd has listed Bob yet. A watch
      // lost before that first listing only gets endingLimit to learn whether
      // the room was deleted. Start the renewal with Bob listed in this room.
      const bobListed = inVoiceList(b.page).getByText('bob', { exact: true });
      await expect(bobListed).toBeVisible();
      // Where the browser has video PiP (#1839), the viewer pops the picture
      // out first: it stays out through the renewal, in the same element,
      // which the old room's track leaves and the new room's plays into.
      const pip = browserName === 'chromium';
      const video = shareView(b.page).locator('video');
      if (pip) {
        // RTP counters can include the preview. PiP needs metadata on this video.
        await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.videoWidth), { message: 'Bob’s watched video has loaded its picture' }).toBeGreaterThan(0);
        await shareView(b.page).getByRole('button', { name: 'Pop out', exact: true }).click();
        await expect.poll(() => video.evaluate((v) => document.pictureInPictureElement === v)).toBe(true);
        await video.evaluate((v) => { v.dataset.before = 'renewal'; });
      }

      // Another member is disabled: the room is renewed, every page
      // reconnects, and the share is back without anyone doing anything.
      // The sharer hears from the new room's LiveKit late, so the claim's
      // grant reaches the page after conchd's answer (issue #525).
      late.on = true;
      await vw.disable(dave);
      await expect(voiceRegion(a.page), 'Alice resumes sharing after Dave is disabled').toContainText('The voice room was renewed, and your share carried on in the new one.', { timeout: 30_000 });
      await expect(voiceRegion(a.page)).toContainText('You are sharing your screen with sound.');
      expect(await picks(a.page), 'the picker is not opened again').toBe(1);
      await expect(shareView(b.page), 'Bob still watches Alice after the room is renewed').toContainText('alice · LIVE', { timeout: 30_000 });
      await expect.poll(async () => (await inbound(b.page)).frames, { timeout: 30_000 }).toBeGreaterThan(10);
      const frames = (await inbound(b.page)).frames;
      await expect.poll(async () => (await inbound(b.page)).frames, { timeout: 15_000 }).toBeGreaterThan(frames);
      if (pip) {
        expect(await b.page.evaluate(() => (document.pictureInPictureElement as HTMLElement | null)?.dataset.before ?? null), 'the same element is still in PiP').toBe('renewal');
        await expect(shareView(b.page).getByRole('button', { name: 'Return to stage', pressed: true })).toBeVisible();
        await shareView(b.page).getByRole('button', { name: 'Return to stage', exact: true }).click();
        await expect.poll(() => b.page.evaluate(() => document.pictureInPictureElement === null)).toBe(true);
      }
      await expect
        .poll(async () => (await shareRows()).slice(before).map((r) => `${r.action} ${/reason=(\w+)/.exec(r.detail)?.[1] ?? ''}`.trim()), { timeout: 15_000 })
        .toEqual(['voice_share_started', 'voice_share_stopped rotated', 'voice_share_started']);

      // The sharer is the one disabled: the share ends, and does not come
      // back; the capture is stopped. The viewer's page cannot tell that from
      // a renewal it waits out, so the view stays, reconnecting, until the
      // wait for the share runs out (resumeLimit; #1839), and then goes.
      // Wait for Bob to be listed in the renewed room before Alice stops.
      // That lets his page recognize an ordinary stop and end the old watch.
      await expect(bobListed).toBeVisible();
      const aliceSawStop = await observeShareText(a.page, 'Voice', 'You stopped sharing.');
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect.poll(aliceSawStop, { message: 'Alice sees the stop-sharing notice' }).toBe(true);
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });
      await joinVoice(e, 'Join voice');
      await share(e);
      await watching(b, 'erin');
      const middle = (await shareRows()).length;
      // Outlast endingLimit while leaving ample slack before resumeLimit.
      const reconnectHold = 10_000;
      const bobKeptReconnecting = await observeShareText(b.page, 'Shared screen', 'erin · Reconnecting', reconnectHold);
      await vw.disable(erin);
      await expect.poll(bobKeptReconnecting, { message: 'Bob’s player keeps showing Erin reconnecting for 10 seconds', timeout: 30_000 + reconnectHold }).toBe(true);
      await expect
        .poll(() => e.page.evaluate(() => (window as unknown as { __screen: MediaStream | null }).__screen?.getVideoTracks()[0]?.readyState ?? 'gone'), { timeout: 30_000 })
        .toBe('ended');
      // The wait is long enough for a resume to have been claimed (it takes a
      // reconnect).
      await expect(shareView(b.page)).toHaveCount(0, { timeout: resumeLimit + 15_000 });
      expect((await shareRows()).slice(middle).map((r) => `${r.action} ${/reason=(\w+)/.exec(r.detail)?.[1] ?? ''}`.trim())).toEqual(['voice_share_stopped rotated']);
      await expect(voiceRegion(b.page).getByRole('button', { name: 'Watch stream' })).toHaveCount(0);
      await expectClean(a);
      for (const p of [b, d]) await expectClean(p);
    } finally {
      for (const p of [a, b, d, e]) await p.close();
    }
  });

  // Issue #535. Two members disabled one after the other: the second renews
  // the room while the sharer's page is publishing the share again in the
  // first new room, waiting for LiveKit's grant (its signal is late, as in
  // the test above). The share is not ended: it is resumed once more, in the
  // room after, and the viewer still follows it.
  test('a share carries on when a second member is disabled while it is being resumed', async ({ browser }) => {
    const before = (await shareRows()).length;
    const gina = await vw.addMember('gina');
    const hugo = await vw.addMember('hugo');
    const late: LateSignal = { on: false };
    const a = await person(browser, 'alice', undefined, late);
    const b = await person(browser, 'bob');
    const g = await person(browser, gina);
    const h = await person(browser, hugo);
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await joinVoice(g, 'Join voice');
      await joinVoice(h, 'Join voice');
      await share(a);
      await watching(b);

      // The resume's claim answered: the page now waits for LiveKit's grant,
      // which comes late, and the second member is disabled meanwhile.
      late.on = true;
      const claimed = a.page.waitForResponse((r) => r.request().method() === 'POST' && new URL(r.url()).pathname.endsWith('/voice/share') && r.status() === 200, { timeout: 30_000 });
      await vw.disable(gina);
      await claimed;
      await vw.disable(hugo);

      await expect(voiceRegion(a.page)).toContainText('The voice room was renewed, and your share carried on in the new one.', { timeout: 45_000 });
      await expect(voiceRegion(a.page)).toContainText('You are sharing your screen with sound.');
      expect(await picks(a.page), 'the picker is not opened again').toBe(1);
      // Both renewals ended a share, the second the one being resumed when
      // it came, and the share started again after each.
      await expect
        .poll(async () => (await shareRows()).slice(before).map((r) => `${r.action} ${/reason=(\w+)/.exec(r.detail)?.[1] ?? ''}`.trim()), { timeout: 15_000 })
        .toEqual(['voice_share_started', 'voice_share_stopped rotated', 'voice_share_started', 'voice_share_stopped rotated', 'voice_share_started']);
      await expect(shareView(b.page)).toContainText('alice · LIVE', { timeout: 30_000 });
      await expect.poll(async () => (await inbound(b.page)).frames, { timeout: 30_000 }).toBeGreaterThan(10);
      const frames = (await inbound(b.page)).frames;
      await expect.poll(async () => (await inbound(b.page)).frames, { timeout: 15_000 }).toBeGreaterThan(frames);

      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(voiceRegion(a.page)).toContainText('You stopped sharing.');
      await expectClean(a);
      await expectClean(b);
    } finally {
      for (const p of [a, b, g, h]) await p.close();
    }
  });

  // Issue #536: the watch view is drawn on the stage, apart from the voice
  // strip. Folding the members column, opening Settings and the members
  // panel, and narrowing and widening the window restart nothing: the same
  // video element keeps receiving frames, on the same connections.
  test('watching and voice carry on while panels open and close and the window narrows and widens', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob', { viewport: { width: 1440, height: 900 } });
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Join voice');
      await share(a);
      await watching(b);
      // The LIVE pill stays in the stream title above the picture (#2555).
      const expectLivePillPosition = async () => {
        const stream = shareView(b.page);
        const badge = stream.getByRole('img', { name: 'sharing their screen' });
        await expect(badge).toBeVisible();
        const pill = await badge.boundingBox();
        const title = await stream.locator('.share-title').boundingBox();
        const publisher = await stream.locator('.live-name > :first-child').boundingBox();
        const picture = await stream.locator('.share-frame').boundingBox();
        if (pill === null || title === null || publisher === null || picture === null) throw new Error('missing geometry for the stream publisher, LIVE pill or picture');
        expect(pill.x).toBeGreaterThanOrEqual(publisher.x + publisher.width);
        expect(pill.x + pill.width).toBeLessThanOrEqual(title.x + title.width);
        expect(pill.y).toBeGreaterThanOrEqual(title.y);
        expect(pill.y + pill.height).toBeLessThanOrEqual(picture.y);
      };
      await expectLivePillPosition();
      const kept = () =>
        b.page.evaluate(() => {
          const w = window as unknown as { __kept?: Element | null; __pcs: RTCPeerConnection[] };
          const video = document.querySelector('[aria-label="Shared screen"] video');
          w.__kept ??= video;
          return { same: video !== null && w.__kept === video, connections: w.__pcs.length };
        });
      const before = await kept();
      expect(before.same).toBe(true);

      await b.page.getByRole('button', { name: 'Members', exact: true }).click();
      await b.page.getByRole('button', { name: 'Settings' }).click();
      await b.page.keyboard.press('Escape');
      await voiceRegion(b.page).getByRole('button', { name: 'Voice options' }).click();
      await b.page.setViewportSize({ width: 390, height: 844 });
      await b.page.getByRole('button', { name: 'Members', exact: true }).click();
      await expect(b.page.getByRole('region', { name: 'Members list' })).toBeFocused();
      await b.page.keyboard.press('Escape');
      await expectFits(b.page, 'watching at phone width');
      await expectLivePillPosition();
      // The resize to the phone's Chat view hides Voice options first (the
      // strip is one row there, issue #1028); the Members click after it then
      // clears the open state as an outside press (issue #2189). Either way the
      // options button is the Voice view's, and the composer is on the screen
      // while watching, without scrolling to it.
      await expect(voiceRegion(b.page).getByRole('button', { name: 'Voice options' })).toBeHidden();
      await expectComposerShown(b.page, 'watching at 390×844');
      await b.page.setViewportSize({ width: 360, height: 740 });
      await expectFits(b.page, 'watching at 360×740');
      await expectComposerShown(b.page, 'watching at 360×740');
      await b.page.setViewportSize({ width: 768, height: 1024 });
      await b.page.setViewportSize({ width: 1440, height: 900 });

      expect(await kept()).toEqual(before);
      const frames = (await inbound(b.page)).frames;
      await expect.poll(async () => (await inbound(b.page)).frames, { timeout: 15_000 }).toBeGreaterThan(frames);
      await expect(voiceRegion(b.page)).toContainText('Connected · #voice-room');
      await expect(voiceRegion(a.page)).toContainText('You are sharing your screen with sound.');
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 15_000 });
      await expectClean(a);
      await expectClean(b);
    } finally {
      for (const p of [a, b]) await p.close();
    }
  });

  test('a phone-wide viewer receives a smaller layer than a full-screen desktop viewer, and the panel fits it', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob', fullHD);
    const c = await person(browser, 'carol', narrow);
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Watch only');
      await joinVoice(c, 'Watch only');
      await share(a);
      await watching(b);
      await watching(c);
      // Both are focused, the phone by its Watch: each may take the top
      // layer, and adaptive stream sizes it to the element.
      await shareView(b.page).getByRole('button', { name: "Focus alice's screen" }).click();
      await shareView(b.page).getByRole('button', { name: 'Full screen', exact: true }).click();
      await expect.poll(() => b.page.evaluate(() => document.fullscreenElement !== null)).toBe(true);
      // LiveKit moves each viewer to the layer its view needs as bandwidth
      // allows: the full-screen desktop to a larger one than the phone.
      await expect
        .poll(
          async () => {
            const [wide, narrow] = [(await inbound(b.page)).width, (await inbound(c.page)).width];
            return wide > narrow && narrow > 0 && narrow < 1920 ? 'smaller' : `desktop ${String(wide)}, phone ${String(narrow)}`;
          },
          { timeout: 60_000, intervals: [1000] },
        )
        .toBe('smaller');
      await expectFits(c.page, 'the phone watching a share');
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(shareView(c.page)).toHaveCount(0, { timeout: 15_000 });
      await expectClean(a);
      for (const p of [b, c]) await expectClean(p);
    } finally {
      for (const p of [a, b, c]) await p.close();
    }
  });

  // Issue #641, revised by #1028: eight in voice on a phone. The Voice view
  // shows all of them; the strip under Chat is one row of four controls, at
  // most 64 px, with no roster. While a share is watched, who shares is the
  // stage's title and not drawn again under Chat, the message log has at
  // least 200 px at 390×844 (120 px at 360×740) and the composer is on the
  // screen.
  test('on a phone with eight in voice the strip stays compact, joined and while watching', async ({ browser }) => {
    const a = await person(browser, 'alice');
    try {
      await joinVoice(a, 'Join voice');
      for (const [size, options] of phones) {
        const b = await person(browser, 'bob', options, undefined, 6);
        try {
          await joinAndMeasure(size, a, b);
        } finally {
          await b.close();
        }
      }
    } finally {
      await a.close();
    }
  });

  async function joinAndMeasure(size: string, a: Someone, b: Someone): Promise<void> {
    await joinVoice(b, 'Join voice');
    const voice = voiceRegion(b.page);
    // Eight, or a ninth if an earlier page of bob's has not yet left the room on the server.
    const count = voice.getByRole('heading', { name: /^[89] in voice$/ });
    await expect(count).toBeVisible();
    // Nobody shares (the earlier size's share has ended on the server too).
    await expect(voice.getByRole('listitem').filter({ hasText: 'sharing' })).toHaveCount(0, { timeout: 15_000 });
    // The Voice view, where Join voice was, shows everyone (issue #929).
    const chips = voice.getByRole('list', { name: /^[89] in voice$/ }).locator('li:visible');
    await expect.poll(() => chips.count()).toBeGreaterThanOrEqual(8);
    await expect(chips.filter({ hasText: b.member.name })).toHaveCount(1);
    // The strip is under Chat: one row of four, with no roster, however many
    // are in voice (issue #1028).
    await showView(b.page, 'Chat');
    const box = async (el: Locator, what: string) => {
      const found = await el.boundingBox();
      if (found === null) throw new Error(`${size}: ${what} has no box`);
      return found;
    };
    const dock = await box(b.page.locator('.dock'), 'the dock');
    expect(dock.height, `${size}: the dock joined with eight in voice`).toBeLessThanOrEqual(64);
    await expect(voice.getByRole('list')).toBeHidden();
    await expect(count).toBeHidden();
    await expectFits(b.page, `${size}: eight in voice`);

    await share(a);
    await showView(b.page, 'Voice');
    await watching(b);
    await showView(b.page, 'Chat');
    // The focused stream stays on the stage under Chat.
    await expect(shareView(b.page)).toBeVisible();
    const log = await box(b.page.getByRole('log', { name: 'Messages' }), 'the message log');
    // 200 px at 390×844 (issue #1028); #641's 120 px at the smaller phone,
    // where the picture of a share takes the room.
    expect(log.height, `${size}: the message log while watching with eight in voice`).toBeGreaterThanOrEqual(size === '390×844' ? 200 : 120);
    await expectComposerShown(b.page, `${size}: watching with eight in voice`);
    await expectFits(b.page, `${size}: watching with eight in voice`);
    await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
    await expect(voiceRegion(a.page)).toContainText('You stopped sharing.');
  }

  // A phone's Watch focuses the stream (voice-multi-share.md §7.1 phone
  // layout), and the Watch pressed goes with the still card: focus moves onto
  // the stream's stage, so a keyboard's next Escape is the view's and returns
  // to the grid (webcam §7.4 "Escape, or Back to grid, returns").
  test('on a phone, Watch from the keyboard puts focus on the stream, and Escape then returns to the grid', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const c = await person(browser, 'carol', narrow);
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(c, 'Watch only');
      await share(a);
      const card = c.page.locator('.call-share').filter({ hasText: 'alice · LIVE' });
      const watch = card.getByRole('button', { name: 'Watch stream' });
      await expect(watch).toBeVisible({ timeout: 30_000 });
      await watch.focus();
      await c.page.keyboard.press('Enter');
      await expect(shareView(c.page)).toBeVisible({ timeout: 30_000 });
      await expect(card).toHaveClass(/main/);
      await expect(card).toBeFocused();
      await expect(c.page.getByRole('button', { name: 'Back to grid' })).toBeVisible();
      await c.page.keyboard.press('Escape');
      await expect(card).not.toHaveClass(/main/);
      await expect(c.page.getByRole('button', { name: 'Back to grid' })).toHaveCount(0);
      // Still watched, unfocused, and focus back on the tile's Focus.
      await expect(shareView(c.page)).toBeVisible();
      await expect(shareView(c.page).getByRole('button', { name: "Focus alice's screen" })).toBeFocused();
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(shareView(c.page)).toHaveCount(0, { timeout: 15_000 });
    } finally {
      await a.close();
      await c.close();
    }
  });

  test('on a phone the share and watch controls fit the screen', async ({ browser }) => {
    for (const [size, options] of phones) {
      const c = await person(browser, 'carol', options);
      try {
        await expectFits(c.page, `${size}: before joining`);
        await joinVoice(c, 'Watch only');
        await expect(voiceRegion(c.page).getByRole('button', { name: 'Share screen' })).toBeVisible();
        await expectFits(c.page, `${size}: watching only, with the share controls`);
      } finally {
        await c.close();
      }
    }
  });

  // Issue #1813: in a short desktop window the page scrolls as a document and
  // the composer sits on the voice dock, joined (the dock is 200 px or more),
  // watching a share (the picture keeps its room: the stage is not squeezed to
  // its padding) and with Voice options open, at every short height; and, since
  // issue #1815, at 561, 600 and 640 px, where a tall dock used to squeeze the
  // stage to a strip and clip the composer under the dock. What is checked is
  // what is drawn: the picture as much of the video as its frame and the stage
  // show, and the conversation as its own section and its message log. In a
  // 900 px window, where all of it fits, the page does not scroll at all.
  test('in a short window, joined and watching a share, the composer is on the dock and the picture keeps its room', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob', { viewport: { width: 1215, height: 560 } });
    try {
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Join voice');
      const composer = b.page.locator('.composer');
      const dock = b.page.locator('.dock');
      const bob = voiceRegion(b.page);
      const shareButton = bob.getByRole('button', { name: 'Share screen' });
      const visibleCaution = bob.getByText(sourceSixtyNote, { exact: true }).filter({ visible: true });
      // How much of the picture is drawn: the video's box, cut by its frame
      // and by the stage, which both clip it. A picture squeezed to nothing
      // inside a tall stage, or scrolled out of it, is near zero.
      const picture = (): Promise<number> => b.page.evaluate(() => {
        const boxes = ['.stage video', '.stage .share-frame', '.stage'].map((sel) => document.querySelector(sel)?.getBoundingClientRect());
        if (boxes.some((r) => r === undefined)) return 0;
        const rects = boxes as DOMRect[];
        return Math.max(0, Math.min(...rects.map((r) => r.bottom)) - Math.max(...rects.map((r) => r.top)));
      });
      // The conversation keeps its header, the log's minimum (6rem; 12rem at
      // 560 px and under) and the composer: its own section and its log,
      // measured directly (the areas around it include the stage).
      const conversation = async (where: string): Promise<void> => {
        const section = await b.page.getByRole('region', { name: 'Conversation' }).boundingBox();
        const log = await b.page.getByRole('log', { name: 'Messages' }).boundingBox();
        expect(section?.height ?? 0, `${where}: the conversation`).toBeGreaterThanOrEqual(200);
        expect(log?.height ?? 0, `${where}: the message log`).toBeGreaterThanOrEqual(95);
      };
      const check = async (what: string, stage: boolean): Promise<void> => {
        const size = b.page.viewportSize();
        if (size === null) throw new Error('no window size');
        const where = `${String(size.width)}×${String(size.height)}, ${what}`;
        // The default (1080p at 30 fps) has no caution, so Share screen has no description, and nothing takes space
        // from the picture or the conversation.
        await expect(shareButton, where).toHaveAccessibleDescription('');
        await expect(visibleCaution, where).toHaveCount(0);
        await expect(async () => {
          const c = await composer.boundingBox();
          const d = await dock.boundingBox();
          if (c === null || d === null) throw new Error(`${where}: no composer or dock`);
          expect(Math.abs(c.y + c.height - d.y), `${where}: the composer is ${String(d.y - c.y - c.height)} px above the dock`).toBeLessThanOrEqual(1);
        }).toPass({ timeout: 5000 });
        // Scrolled to its end, the page shows the composer whole above the dock.
        await expect(async () => {
          await b.page.evaluate(() => {
            window.scrollTo(0, document.documentElement.scrollHeight);
          });
          const c = await composer.boundingBox();
          const d = await dock.boundingBox();
          if (c === null || d === null) throw new Error(`${where}: no composer or dock`);
          expect(c.y, `${where}: the composer's top at the end of the page`).toBeGreaterThanOrEqual(-0.5);
          expect(c.y + c.height, `${where}: the composer's bottom at the end of the page`).toBeLessThanOrEqual(d.y + 1);
          expect(d.y + d.height, `${where}: the dock's bottom at the end of the page`).toBeLessThanOrEqual(size.height + 0.5);
        }).toPass({ timeout: 5000 });
        await conversation(where);
        if (stage) {
          // At 560 px and under the whole picture shows (160 to 224 px, its
          // 40vh); over 560 px the stage keeps 300 px and shows about 190 to
          // 210 px of it, more where there is room.
          expect(await picture(), `${where}: the picture drawn while watching`).toBeGreaterThanOrEqual(150);
        }
        await b.page.evaluate(() => {
          window.scrollTo(0, 0);
        });
      };
      // Over 560 px the page fills the window, unless the dock leaves the
      // conversation less than its composer whole and the stage 300 px: then
      // it scrolls as a document too (issue #1815). Those heights are checked
      // the same way, the stage keeping 300 px with Voice options open as well.
      const short: readonly (readonly [number, number])[] = [[1215, 560], [1215, 470], [1215, 400], [720, 450]];
      const taller: readonly (readonly [number, number])[] = [[1215, 561], [1215, 600], [1215, 640]];
      const heights = [...short, ...taller];
      await b.page.setViewportSize({ width: 1440, height: 900 });
      await expect(visibleCaution).toHaveCount(0);
      for (const [width, height] of heights) {
        await b.page.setViewportSize({ width, height });
        await check('joined', false);
      }
      await b.page.setViewportSize({ width: 1215, height: 560 });
      await share(a);
      await watching(b);
      for (const [width, height] of heights) {
        await b.page.setViewportSize({ width, height });
        await check('watching', true);
      }
      await voiceRegion(b.page).getByRole('button', { name: 'Voice options' }).click();
      for (const [width, height] of heights) {
        await b.page.setViewportSize({ width, height });
        await check('watching, Voice options open', true);
      }
      // A window of normal height, Voice options closed: the stage, the
      // conversation and the dock all fit, so the page does not scroll (the
      // document model must not add height nothing needs), the composer is on
      // the dock, and the picture is drawn large: 360 px at 40vh, of which the
      // stage shows about 245-265 px at 1215 wide (CI's fonts give the
      // lower figure) and 335 px at 1440. 200 px still rejects a collapsed
      // picture and the squeeze this issue fixed.
      await voiceRegion(b.page).getByRole('button', { name: 'Voice options' }).click();
      for (const [width, height] of [[1215, 900], [1440, 900]] as const) {
        await b.page.setViewportSize({ width, height });
        const where = `${String(width)}×${String(height)}, watching`;
        await check('watching', true);
        await expect(async () => {
          const scroll = await b.page.evaluate(() => ({ page: document.documentElement.scrollHeight, window: window.innerHeight }));
          expect(scroll.page, `${where}: the page is ${String(scroll.page)} px tall in a ${String(scroll.window)} px window`).toBeLessThanOrEqual(scroll.window + 1);
        }).toPass({ timeout: 5000 });
        expect(await picture(), `${where}: the picture drawn`).toBeGreaterThanOrEqual(200);
      }
      // In the desktop app the client is under the app's strip, in #root
      // beside the lobby, which takes what the strip leaves of the window
      // (issue #1980). Watching there, the same holds at every height: the
      // composer on the dock, whole at the end of the page, the conversation
      // its minimum, and over 560 px the stage its 300 px (a 600 px window is
      // the strip's height shorter for the lobby, and must not squeeze the
      // share to its controls). Where all of it fits, the page does not scroll
      // and the dock is on the window's bottom edge.
      await drawDesktopStrip(b.page);
      const stage = b.page.locator('.centre > .stage');
      for (const [width, height] of heights) {
        await b.page.setViewportSize({ width, height });
        await check("watching, under the desktop app's strip", true);
        if (height > 560) {
          const s = await stage.boundingBox();
          expect(s?.height ?? 0, `${String(width)}×${String(height)}, watching under the desktop app's strip: the stage`).toBeGreaterThanOrEqual(299.5);
        }
      }
      for (const [width, height] of [[1215, 900], [1440, 900]] as const) {
        await b.page.setViewportSize({ width, height });
        const where = `${String(width)}×${String(height)}, watching under the desktop app's strip`;
        await check("watching, under the desktop app's strip", true);
        // The icon controls, with no old help label, fit on one row (#3185).
        const controls = bob.locator('.voice-controls');
        await expect(controls.getByText('About talking', { exact: true })).toHaveCount(0);
        await expect(controls.getByRole('button', { name: 'Voice options' })).toBeVisible();
        await expect(async () => {
          const extraControlHeight = await controls.evaluate((row) => {
            const buttons = row.querySelectorAll('.talk, .voice-icon, .share-split');
            const tallest = Math.max(...Array.from(buttons, (button) => button.getBoundingClientRect().height));
            return row.getBoundingClientRect().height - tallest;
          });
          expect(extraControlHeight, `${where}: the voice controls fit on one row`).toBeLessThanOrEqual(1);
          const scroll = await b.page.evaluate(() => ({ page: document.documentElement.scrollHeight, window: window.innerHeight }));
          expect(scroll.page, `${where}: the page is ${String(scroll.page)} px tall in a ${String(scroll.window)} px window`).toBeLessThanOrEqual(scroll.window + 1);
          const d = await dock.boundingBox();
          if (d === null) throw new Error(`${where}: no dock`);
          expect(Math.abs(d.y + d.height - height), `${where}: the dock's bottom is at ${String(d.y + d.height)}`).toBeLessThanOrEqual(1);
        }).toPass({ timeout: 5000 });
        // The strip takes about 53 px of the window, so the picture is smaller than in
        // the browser case above (CI drew 192 px at 1215x900). 160 px still rejects a
        // collapsed picture (#1980).
        expect(await picture(), `${where}: the picture drawn`).toBeGreaterThanOrEqual(160);
      }
      await voiceRegion(a.page).getByRole('button', { name: 'Stop sharing' }).click();
    } finally {
      await a.close();
      await b.close();
    }
  });
});
