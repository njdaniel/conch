// Regression tests for the packaged Linux share (#2639). The sharer uses the
// real portal, native PipeWire helper and normal Conch UI. Browser watchers
// decode the tracks LiveKit delivered to them.
import { mkdtempSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { chromium, expect, test as base, type Browser, type Page, type TestInfo } from '@playwright/test';

import type { Disposable } from '../smoke/conchd.ts';
import { activateDesktopControl, desktopSignIn, joinBrowserVoice, launchSharer, openPattern, sharedScreen, showVoice, signIn, startServer, stopSharer, voice, voiceStep } from './harness.ts';
import { recordStates, saveStates } from './page-states.ts';
import { keepConnections, patternMoved, patternPixels, publisherLayers, recordScreen, saveMedia, screenPublisher, screenStats, watchForProgress, type PublisherLayer, type Samples } from './watcher.ts';
import { maxReturnedToneFraction, microphoneReady, monitorSpeakers, pairSpeakerSamples, readShareTones, returnTheMicrophone, returnedToneFraction, startMicrophoneInput, startPatternTone } from './echo.ts';

interface Shared {
  readonly desktop: Page;
  readonly watcher: Page;
  readonly samples: Samples;
  readonly server: Disposable;
  // The virtual microphone, fed (silence until a tone is asked for) from before
  // the helper joins until after it has gone. Only the share-audio test, which
  // is the one with `injectedEcho`, uses it.
  readonly microphone: ReturnType<typeof startMicrophoneInput> | undefined;
}

const test = base.extend<{ shared: Shared; injectedEcho: boolean }, { world: Awaited<ReturnType<typeof startServer>> }>({
  world: [async ({}, use) => {
    const world = await startServer();
    try { await use(world); } finally { await world.stop(); }
  }, { scope: 'worker', timeout: 180_000 }],
  injectedEcho: [false, { option: true }],
  shared: [async ({ page, world, injectedEcho }, use, info) => {
    const samples: Samples = [];
    let pattern: Browser | undefined;
    let app: ReturnType<typeof launchSharer> | undefined;
    let cdp: Browser | undefined;
    let sharer: Page | undefined;
    let userData: string | undefined;
    let microphone: ReturnType<typeof startMicrophoneInput> | undefined;
    let setupFailed = false;
    try {
      if (injectedEcho) userData = mkdtempSync('/tmp/conch-voice-echo-');
      app = launchSharer(userData);
      const cdpUrl = await voiceStep('Wait for the packaged desktop to open DevTools', app.cdpUrl);
      const desktopBrowser = await voiceStep('Connect to the packaged desktop over CDP', () =>
        chromium.connectOverCDP(cdpUrl, { timeout: 10_000 }));
      cdp = desktopBrowser;
      const desktop = await voiceStep('Sign in to the packaged desktop', () =>
        desktopSignIn(desktopBrowser, world.server), { timeout: 20_000 });
      sharer = desktop;
      if (userData !== undefined) {
        const profiles = join(userData, 'profiles');
        const [profile, ...others] = readdirSync(profiles, { withFileTypes: true }).filter((entry) => entry.isDirectory());
        if (profile === undefined || others.length > 0) throw new Error('Expected one disposable desktop voice profile');
        // The browser deliberately returns the sharer's mic to its speakers.
        // Keep acoustic processing from canceling this stimulus. The screen
        // share still uses the production PipeWire call-exclusion graph.
        writeFileSync(join(profiles, profile.name, 'voice.toml'), '[audio]\necho_cancellation = false\n', { mode: 0o600 });
      }
      await voiceStep('Sign in to the browser watcher and open Voice', async () => {
        await page.addInitScript(keepConnections);
        await page.addInitScript(recordStates);
        await page.goto(`${world.server.origin}/app/`);
        await signIn(page, world.server.other);
        await showVoice(page);
      }, { timeout: 15_000 });
      // The CI microphone is a PipeWire pipe-source on a FIFO that delivers
      // nothing while nothing writes to it, and the helper linking its capture
      // to it at join then wedges the graph for that source: the Voice panel says
      // "no microphone" for the whole test (#3193, #3197). So it is fed before the
      // join, as share-app-audio.spec.ts and push-to-talk.spec.ts do.
      if (injectedEcho) {
        microphone = startMicrophoneInput();
        await microphone.ready;
      }
      await voiceStep('Join voice in the packaged desktop and wait for Share screen', async () => {
        await desktop.evaluate(keepConnections, true);
        await desktop.evaluate(recordStates);
        await showVoice(desktop, activateDesktopControl);
        const joinButton = voice(desktop).getByRole('button', { name: 'Join voice' });
        await expect(joinButton, 'the packaged desktop can join voice').toBeEnabled({ timeout: 10_000 });
        await activateDesktopControl(joinButton);
        await expect(voice(desktop).getByRole('button', { name: 'Share screen' }), 'the native voice join enables the Share screen button').toBeEnabled({ timeout: 20_000 });
      }, { timeout: 30_000 });
      // Give the packaged desktop the output during sign-in and voice join.
      // The moving pattern only needs to be present once capture begins.
      pattern = await openPattern();
      await use({ desktop, watcher: page, samples, server: world.server, microphone });
      if (info.status === 'passed') {
        // Give conchd both leaves before the next test signs in the same
        // accounts. On failure Playwright starts a fresh worker and world.
        const stop = voice(desktop).getByRole('button', { name: 'Stop sharing' });
        if (await stop.isVisible()) {
          await activateDesktopControl(stop);
          await expect(voice(desktop).getByRole('button', { name: 'Share screen' })).toBeVisible({ timeout: 10_000 });
        }
        await activateDesktopControl(voice(desktop).getByRole('button', { name: 'Leave voice' }));
        await expect(voice(desktop).getByRole('button', { name: 'Join voice' })).toBeVisible({ timeout: 10_000 });
        await voice(page).getByRole('button', { name: 'Leave voice' }).click({ timeout: 10_000 });
        await expect(voice(page).getByRole('button', { name: 'Join voice' })).toBeVisible({ timeout: 10_000 });
      }
    } catch (error) {
      setupFailed = true;
      throw error;
    } finally {
      try {
        if (setupFailed || info.status !== info.expectedStatus) {
          await saveStates(info, { desktop: sharer, watcher: page });
          await saveMedia(info, page, samples);
        }
      } finally {
        try {
          if (app !== undefined) await stopSharer(app, info, cdp);
        } finally {
          try {
            microphone?.stop();
            await pattern?.close();
          } finally {
            if (userData !== undefined) rmSync(userData, { recursive: true, force: true });
          }
        }
      }
    }
  }, { timeout: 140_000 }],
});

async function selectWholeComputer(page: Page): Promise<void> {
  const controls = voice(page);
  const whole = controls.getByRole('button', { name: 'All apps (except the call)', exact: true });
  const change = controls.getByRole('button', { name: 'Change', exact: true });
  await expect(whole.or(change)).toBeVisible({ timeout: 20_000 });
  if (!(await whole.isVisible())) await activateDesktopControl(change);
  await activateDesktopControl(whole);
  await expect(controls.getByText('Sound: all apps except the call', { exact: true })).toBeVisible();
}

async function startWatching({ desktop, watcher }: Shared, sound = false): Promise<void> {
  const share = voice(desktop);
  const withSound = share.getByRole('checkbox', { name: 'Share with sound' });
  if (await withSound.isChecked() !== sound) await activateDesktopControl(withSound, 'Space');
  await expect(withSound).toBeChecked({ checked: sound });
  await voiceStep('Activate Share screen and wait for the portal capture to publish', async () => {
    await activateDesktopControl(share.getByRole('button', { name: 'Share screen' }));
    await expect(share.locator('.sharing-note'), 'Electron completes the real portal capture and publishes the screen').toContainText('Sharing your screen', { timeout: 35_000 });
  });
  if (sound) await selectWholeComputer(desktop);
  await watcher.getByRole('button', { name: 'Watch stream', exact: true }).click({ timeout: 30_000 });
  const view = sharedScreen(watcher);
  await expect(view.locator('video')).toBeVisible();
  await recordScreen(watcher);
  await expect.poll(async () => (await screenStats(watcher)).inbound?.framesDecoded ?? 0, { timeout: 30_000 }).toBeGreaterThan(10);
  let first = '';
  await expect.poll(async () => {
    first = await patternPixels(watcher);
    return first;
  }, { timeout: 10_000, message: 'the video contains the synthetic Wayland window' }).not.toBe('');
  await expect.poll(async () => patternMoved(first, await patternPixels(watcher)),
    { timeout: 10_000, message: 'the captured pattern moves' }).toBe(true);
}

// Diagnostics for #2752, written beside watcher-getStats.json and asserted on
// nowhere. A watcher stall in the timed run followed a simulcast layer switch
// (640×360 to 1280×720) half a second after the repeated 60 fps choice; the
// sharer's own encodings say whether the sender changed layers or the server
// did. Wall-clock times line up with the watcher's samples through its
// performance.timeOrigin, which the file also carries. Run 48733199885 settled
// it: there the watcher kept 640×360, and after the 30 fps and 60 fps choices
// every layer the sharer sent stopped encoding while the portal log showed a
// new portal session for each applyConstraints (the sender, not the server).
interface PublisherRecord {
  readonly wall: number;
  readonly mark?: string;
  readonly layers?: readonly PublisherLayer[];
}

function recordPublisher(desktop: Page): { readonly mark: (what: string) => void; readonly stop: (info: TestInfo, watcher: Page) => Promise<void> } {
  const records: PublisherRecord[] = [];
  const controller = new AbortController();
  const sampling = (async () => {
    while (!controller.signal.aborted) {
      try {
        records.push({ wall: Date.now(), layers: await publisherLayers(desktop) });
      } catch {
        return; // The page went away; what was recorded is kept.
      }
      await delay(1_000, undefined, { signal: controller.signal }).catch(() => undefined);
    }
  })();
  return {
    mark: (what) => { records.push({ wall: Date.now(), mark: what }); },
    stop: async (info, watcher) => {
      controller.abort();
      await sampling;
      const watcherTimeOrigin = watcher.isClosed() ? null : await watcher.evaluate(() => performance.timeOrigin).catch(() => null);
      await writeFile(info.outputPath('publisher-layers.json'), JSON.stringify({ watcherTimeOrigin, records }, null, 2));
    },
  };
}

// The packaged sharer's helper state as main reports it to the page: only
// the fixed vocabularies (phase, capture, blocks, talk mode, share sound), no
// channel, detail or free text. A change is recorded with the milliseconds
// since recording began. Diagnostics for #2752, asserted on nowhere.
async function recordVoiceStates(desktop: Page): Promise<(info: TestInfo) => Promise<void>> {
  await desktop.evaluate(async () => {
    interface View {
      readonly status?: string;
      readonly helper?: {
        readonly phase?: string;
        readonly capture?: string;
        readonly blocked?: readonly string[];
        readonly talkMode?: string;
        readonly transmitting?: boolean;
        readonly shareAudio?: { readonly state?: string; readonly problem?: string; readonly sources?: number };
      };
    }
    const w = window as Window & {
      conchDesktop?: { voiceState?: () => Promise<View>; onVoiceState?: (listener: (view: View) => void) => unknown };
      voiceTestStates?: () => string;
    };
    const maxEntries = 256;
    const maxBytes = 64 * 1024;
    const encoder = new TextEncoder();
    const states: { readonly json: string; readonly bytes: number }[] = [];
    w.voiceTestStates = () => states.length === 0 ? '[]' : `[\n${states.map(({ json }) => json).join(',\n')}\n]`;
    const start = performance.now();
    let bytes = 2; // The array brackets.
    let last = '';
    const keep = (view: View) => {
      const h = view.helper;
      const shareAudio = h?.shareAudio;
      const state = {
        status: view.status, phase: h?.phase, capture: h?.capture, blocked: h?.blocked, talkMode: h?.talkMode, transmitting: h?.transmitting,
        shareAudio: shareAudio === undefined ? undefined : { state: shareAudio.state, problem: shareAudio.problem, sources: shareAudio.sources },
      };
      const text = JSON.stringify(state);
      if (text === last) return;
      const json = `  ${JSON.stringify({ ms: Math.round(performance.now() - start), ...state })}`;
      // The separators and surrounding newlines add two bytes per entry.
      const entryBytes = encoder.encode(json).byteLength + 2;
      if (entryBytes + 2 > maxBytes) return;
      while (states.length >= maxEntries || bytes + entryBytes > maxBytes) {
        bytes -= states.shift()?.bytes ?? 0;
      }
      last = text;
      states.push({ json, bytes: entryBytes });
      bytes += entryBytes;
    };
    w.conchDesktop?.onVoiceState?.(keep);
    // A refused read leaves the pushed changes; diagnostics never fail the test.
    const now = await w.conchDesktop?.voiceState?.().catch(() => undefined);
    if (now !== undefined) keep(now);
  });
  return async (info) => {
    const states = desktop.isClosed() ? null : await desktop.evaluate(() => (window as Window & { voiceTestStates?: () => string }).voiceTestStates?.() ?? null).catch(() => null);
    await writeFile(info.outputPath('sharer-voice-states.json'), states ?? 'null');
  };
}

// The sender is capped at fps. The capture is capped at captureCap, which is
// fps unless a lower rate was chosen on the live share: that is the sender's
// alone, and the capture keeps the higher cap it held (#2752).
async function expectPublisherQuality(desktop: Page, width: number, height: number, fps: number, captureCap = fps) {
  const observed: { publisher: Awaited<ReturnType<typeof screenPublisher>> } = { publisher: null };
  await expect.poll(async () => {
    observed.publisher = await screenPublisher(desktop);
    return observed.publisher;
  }, { timeout: 10_000, message: `the screen capture (${String(width)}×${String(height)} at a ${String(captureCap)} fps cap) and RTP sender (${String(fps)} fps cap) apply the choice` })
    .toMatchObject({ width, height, captureCap, senderCap: fps });
  if (observed.publisher === null) throw new Error('the desktop has no screen sender');
  await expect(voice(desktop).getByText('The share quality could not be changed on this capture.')).toHaveCount(0);
  return observed.publisher;
}

for (const preset of [
  { resolution: '720p', width: 1280, height: 720, fps: 30 },
  { resolution: 'source', width: 1920, height: 1080, fps: 60 },
] as const) {
  test(`decodes the moving portal capture for three minutes at ${preset.resolution} and ${String(preset.fps)} fps`, async ({ shared }, info) => {
    test.setTimeout(330_000);
    const { desktop, watcher, samples } = shared;
    await joinBrowserVoice(watcher, 'Watch only');
    const resolution = voice(desktop).getByRole('combobox', { name: 'Resolution' });
    const rate = voice(desktop).getByRole('combobox', { name: 'Frame rate' });
    // The shipped default is Source at 60 fps. Exercise the lower preset in
    // the other timed run.
    if (preset.resolution === '720p') {
      await resolution.selectOption(preset.resolution);
      await rate.selectOption(String(preset.fps));
    }
    await expect(resolution).toHaveValue(preset.resolution);
    await expect(rate).toHaveValue(String(preset.fps));
    await startWatching(shared);
    const publisher = recordPublisher(desktop);
    try {
      const { width, height, fps } = preset;
      const started = await expectPublisherQuality(desktop, width, height, fps);
      await watchForProgress(watcher, samples, (elapsed) => elapsed >= 180_000);
      const before = await expectPublisherQuality(desktop, width, height, fps);
      expect(before.trackId, 'the timed run kept the same screen capture').toBe(started.trackId);
      if (preset.resolution === 'source') {
        // #1904 avoided unnecessary live constraints on the capture. Reapply
        // the top preset while the viewer is decoding and watch the transition.
        const controller = new AbortController();
        const decoding = watchForProgress(watcher, samples, () => false, controller.signal);
        try {
          await Promise.race([decoding, (async () => {
            publisher.mark('reselect 60 fps');
            await rate.selectOption('60');
            // The sender update shows that the repeated choice finished; the
            // unchanged capture caps should have skipped applyConstraints.
            let repeated = before;
            await expect.poll(async () => {
              repeated = await screenPublisher(desktop) ?? before;
              return repeated.senderUpdates;
            }, { timeout: 10_000, message: 'reselecting 60 fps reached the live sender' }).toBeGreaterThan(before.senderUpdates);
            expect(repeated.trackId).toBe(before.trackId);
            expect(repeated.constraintCalls, 'reselecting the same caps does not constrain the portal capture again').toBe(before.constraintCalls);
            // Going down to 30 fps and back is the sender's alone: Chromium
            // meets a live applyConstraints on a portal capture with a new
            // portal session and stream, and two in a row stalled the
            // watcher for 2.1 s (#2752).
            publisher.mark('select 30 fps');
            await rate.selectOption('30');
            await expect(voice(desktop).getByText(/Asked source size · 30 fps/)).toBeVisible();
            const lower = await expectPublisherQuality(desktop, width, height, 30, fps);
            expect(lower.trackId).toBe(before.trackId);
            expect(lower.constraintCalls, 'a lower frame rate does not constrain the portal capture').toBe(before.constraintCalls);
            publisher.mark('select 60 fps');
            await rate.selectOption('60');
            await expect(voice(desktop).getByText(/Asked source size · 60 fps/)).toBeVisible();
            const back = await expectPublisherQuality(desktop, width, height, 60);
            expect(back.trackId).toBe(before.trackId);
            expect(back.constraintCalls, 'returning to the held 60 fps cap does not constrain the portal capture').toBe(before.constraintCalls);
            await new Promise((resolve) => setTimeout(resolve, 5_000));
          })()]);
        } finally {
          controller.abort();
          await decoding;
        }
      }
    } finally {
      await publisher.stop(info, watcher).catch(() => undefined);
    }
  });
}

test('decoding survives two member joins and leaves and the sharer’s mute toggles', async ({ browser, shared }) => {
  test.setTimeout(200_000);
  const { desktop, watcher, samples, server } = shared;
  await joinBrowserVoice(watcher, 'Watch only');
  await startWatching(shared);
  const member = await server.addMember('linus', 'smoke-password-canary-1382');
  const context = await browser.newContext();
  const controller = new AbortController();
  let finalLeave = false;
  let recovery: { readonly at: number; readonly framesDecoded: number } | undefined;
  const decoding = watchForProgress(watcher, samples, (_, sample) => {
    if (!finalLeave || sample.inbound === null) return false;
    recovery ??= { at: sample.at, framesDecoded: sample.inbound.framesDecoded };
    return sample.at - recovery.at >= 5_000 && sample.inbound.framesDecoded > recovery.framesDecoded;
  }, controller.signal);
  try {
    await Promise.race([decoding, (async () => {
      const third = await context.newPage();
      await third.goto(`${server.origin}/app/`);
      await signIn(third, member);
      await showVoice(third);
      // The strip's roster, or beside the channel list its rows (#3365).
      const chip = watcher.locator('#voice-roster, .in-voice-people').getByText(member.name, { exact: true });
      const mic = voice(desktop).getByRole('button', { name: /^(Mute|Unmute)$/ });
      for (let turn = 0; turn < 2; turn++) {
        await joinBrowserVoice(third, 'Join voice');
        await expect(chip).toBeVisible();
        await expect(mic).toBeEnabled();
        const initiallyMuted = await mic.getAttribute('aria-pressed') === 'true';
        await activateDesktopControl(mic);
        await expect(mic, 'the first microphone toggle takes effect').toHaveAttribute('aria-pressed', String(!initiallyMuted));
        await activateDesktopControl(mic);
        await expect(mic, 'the second microphone toggle restores the starting state').toHaveAttribute('aria-pressed', String(initiallyMuted));
        await voice(third).getByRole('button', { name: 'Leave voice' }).click();
        await expect(chip).toHaveCount(0);
      }
      // Keep the sampler that started before the churn. Its first post-leave
      // sample must be live, and five more seconds must decode on that track.
      finalLeave = true;
      await decoding;
    })()]);
  } finally {
    controller.abort();
    await context.close();
    await decoding;
  }
});

test.describe('share audio', () => {
  test.use({ injectedEcho: true });
  test('whole-computer share carries its tone and excludes the returned microphone tone', async ({ shared }, info) => {
    test.setTimeout(210_000);
    const { desktop, watcher, microphone } = shared;
    if (microphone === undefined) throw new Error('the share-audio test needs the virtual microphone from its fixture');
    const writeStates = await recordVoiceStates(desktop);
    const speakers = monitorSpeakers();
    const patternTone = startPatternTone();
    // The helper opens its PipeWire microphone at the join, seconds before
    // this test starts, and says "no microphone" until the capture stream
    // delivers. Both #2752 failures checked about eight seconds after the
    // join, on a runner loaded enough that the share's sound also missed its
    // one-second start ("not carried (no-pipewire)"), and gave up after an
    // assertion's default five seconds. Each readiness wait now has the
    // bound of this test's other PipeWire waits; the tone checks are as before.
    const micReady = voice(desktop).getByText('mic on · open mic', { exact: true });
    try {
      const options = voice(desktop).getByRole('button', { name: 'Voice options' });
      await activateDesktopControl(options);
      await activateDesktopControl(desktop.getByRole('radio', { name: 'Open microphone' }), 'Space');
      await activateDesktopControl(desktop.getByRole('button', { name: 'Use open microphone', exact: true }));
      await expect(desktop.getByRole('radio', { name: 'Open microphone' })).toBeChecked();
      await desktop.keyboard.press('Escape');
      // Before the share starts, so that a failure here is the microphone's
      // own start, and one at the check before the tone is the share's effect.
      await microphoneReady({ desktop, info, microphone, ready: micReady, message: 'the packaged sharer’s open microphone captures before the share starts' });

      await joinBrowserVoice(watcher, 'Join voice');
      await startWatching(shared, true);
      const mode = voice(watcher).getByRole('button', { name: 'Open mic', exact: true });
      // Keep the browser mic publication active while we temporarily send the
      // received mic track through its RTP sender instead of its local input.
      if (await mode.getAttribute('aria-pressed') !== 'false') await mode.click();
      const talk = voice(watcher).getByRole('button', { name: 'Hold to talk' });
      await expect(talk).toBeEnabled();
      await talk.focus();
      await expect(talk).toBeFocused();
      await watcher.keyboard.down('Space');
      await expect(voice(watcher).getByText('Sending', { exact: true }), 'the browser watcher opens its microphone publication').toBeVisible({ timeout: 10_000 });
      await microphoneReady({ desktop, info, microphone, ready: micReady, message: 'the packaged sharer has an open microphone ready for the tone' });
      await microphone.playTone();
      await expect(voice(desktop).getByText('TALKING', { exact: true }), 'the packaged sharer starts sending the microphone tone').toBeVisible({ timeout: 10_000 });
      await returnTheMicrophone(watcher);
      await expect.poll(() => speakers.tones().mic, { timeout: 20_000, message: 'the returned microphone tone plays on the sharer’s PipeWire output' }).toBeGreaterThan(0.002);
      await expect(sharedScreen(watcher).locator('audio')).toHaveJSProperty('muted', false);
      await pairSpeakerSamples(watcher, speakers.tones);
      await expect.poll(async () => {
        patternTone.check();
        return Math.max(...(await readShareTones(watcher, 600)).map(({ share }) => share.pattern));
      }, { timeout: 20_000, message: 'the share audio contains the playback tone' }).toBeGreaterThan(0.01);
      // Each window carries its time and the watcher's inbound audio counters
      // (#2752): run 48704181674 lost the share's sound and the returned
      // microphone together for about a second, and they say which side.
      const windows = await readShareTones(watcher, 6_000);
      const peakLeakage = Math.max(...windows.map(returnedToneFraction));
      await writeFile(info.outputPath('tone-measurement.json'), JSON.stringify({ windows, peakLeakage }, null, 2));
      patternTone.check();
      expect(Math.min(...windows.map(({ speakers }) => speakers.mic)), 'the microphone stimulus remained present').toBeGreaterThan(0.002);
      expect(Math.min(...windows.map(({ speakers }) => speakers.pattern)), 'the reference tone remained audible on the speakers').toBeGreaterThan(0.01);
      expect(Math.min(...windows.map(({ share }) => share.pattern)), 'the share remains audible during the measurement').toBeGreaterThan(0.01);
      expect(peakLeakage, 'peak returned microphone amplitude as a fraction of a calibrated full leak').toBeLessThan(maxReturnedToneFraction);
    } finally {
      speakers.stop();
      await patternTone.stop();
      await watcher.keyboard.up('Space');
      await writeStates(info).catch(() => undefined);
    }
  });
});
