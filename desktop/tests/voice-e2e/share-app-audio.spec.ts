// Application share-sound regression tests (#3178, late streams #3179, all apps
// by default #3184). The existing portal seam captures the whole headless
// output; these tests exercise Conch's own share sound (all apps but the call by
// default, one app once chosen) with named PipeWire applications and a real
// watcher. They need PipeWire, a real session and a LiveKit: the voice-e2e job.
import { execFile } from 'node:child_process';
import { mkdtempSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';
import { chromium, expect, test as base, type Browser, type Page, type TestInfo } from '@playwright/test';

import { activateDesktopControl, desktopSignIn, joinBrowserVoice, launchSharer, openPattern, sharedScreen, showVoice, signIn, startServer, stopSharer, voice, voiceStep } from './harness.ts';
import { keepConnections, patternMoved, patternPixels, recordScreen, saveMedia, screenStats, type Samples } from './watcher.ts';
import { applicationHz, monitorSpeakers, otherApplicationHz, pairSpeakerSamples, readShareTones, returnTheMicrophone, startApplicationTone, startMicrophoneInput } from './echo.ts';

const applicationName = 'Conch E2E application A';
const otherApplicationName = 'Conch E2E application B';
const run = promisify(execFile);

interface Shared {
  readonly desktop: Page;
  readonly watcher: Page;
  readonly samples: Samples;
  // The virtual microphone, fed (silence until a tone is asked for) from before
  // the helper joins until after it has gone.
  readonly microphone: ReturnType<typeof startMicrophoneInput>;
}

const test = base.extend<{ shared: Shared }, { world: Awaited<ReturnType<typeof startServer>> }>({
  world: [async ({}, use) => {
    const world = await startServer();
    try { await use(world); } finally { await world.stop(); }
  }, { scope: 'worker', timeout: 180_000 }],
  shared: [async ({ page, world }, use, info) => {
    const samples: Samples = [];
    let pattern: Browser | undefined;
    let app: ReturnType<typeof launchSharer> | undefined;
    let cdp: Browser | undefined;
    let microphone: ReturnType<typeof startMicrophoneInput> | undefined;
    const userData = mkdtempSync('/tmp/conch-voice-app-audio-');
    let setupFailed = false;
    try {
      app = launchSharer(userData);
      const cdpUrl = await voiceStep('Wait for the packaged desktop to open DevTools', app.cdpUrl);
      const desktopBrowser = await voiceStep('Connect to the packaged desktop over CDP', () =>
        chromium.connectOverCDP(cdpUrl, { timeout: 10_000 }));
      cdp = desktopBrowser;
      const desktop = await voiceStep('Sign in to the packaged desktop', () =>
        desktopSignIn(desktopBrowser, world.server), { timeout: 20_000 });
      const profiles = join(userData, 'profiles');
      const [profile, ...others] = readdirSync(profiles, { withFileTypes: true }).filter((entry) => entry.isDirectory());
      if (profile === undefined || others.length > 0) throw new Error('Expected one disposable desktop voice profile');
      // The returned call tone must survive acoustic processing so that its
      // exclusion from the application capture is measured, not assumed (#1999).
      writeFileSync(join(profiles, profile.name, 'voice.toml'), '[audio]\necho_cancellation = false\n', { mode: 0o600 });
      await voiceStep('Sign in to the browser watcher and open Voice', async () => {
        await page.addInitScript(keepConnections);
        await page.goto(`${world.server.origin}/app/`);
        await signIn(page, world.server.other);
        await showVoice(page);
      }, { timeout: 15_000 });
      // A real microphone always delivers samples. The CI one is a PipeWire
      // pipe-source on a FIFO that delivers none while nothing writes to it, and
      // the helper linking its capture to it then, at join, has wedged the graph
      // for that source: no frame until the helper left, so the Voice panel said
      // "no microphone" for the whole test (#3193). push-to-talk.spec.ts feeds it
      // from before any join and has never shown this; so does this file now.
      microphone = startMicrophoneInput();
      await voiceStep('Join voice in the packaged desktop and wait for Share screen', async () => {
        await desktop.evaluate(keepConnections, true);
        await showVoice(desktop, activateDesktopControl);
        const joinButton = voice(desktop).getByRole('button', { name: 'Join voice' });
        await expect(joinButton, 'the packaged desktop can join voice').toBeEnabled({ timeout: 10_000 });
        await activateDesktopControl(joinButton);
        await expect(voice(desktop).getByRole('button', { name: 'Share screen' }), 'the native voice join enables the Share screen button').toBeEnabled({ timeout: 20_000 });
      }, { timeout: 30_000 });
      pattern = await openPattern();
      await use({ desktop, watcher: page, samples, microphone });
      if (info.status === 'passed') {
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
        if (setupFailed || info.status !== info.expectedStatus) await saveMedia(info, page, samples);
      } finally {
        try {
          if (app !== undefined) await stopSharer(app, info, cdp);
        } finally {
          try {
            microphone?.stop();
            await pattern?.close();
          } finally {
            rmSync(userData, { recursive: true, force: true });
          }
        }
      }
    }
  }, { timeout: 140_000 }],
});

// The strip names the default scope, all apps but the call (#3184).
async function expectAllApps(page: Page): Promise<void> {
  await expect(voice(page).getByText('Sound: all apps except the call', { exact: true }).or(voice(page).getByText(/^Sound: none yet\./))).toBeVisible({ timeout: 20_000 });
}

// Pick an app through the production share-sound chooser, opening Change first
// when it is not open already; this narrows the share to that app.
async function selectApplication(page: Page, name: string): Promise<void> {
  const controls = voice(page);
  const choice = controls.getByRole('button', { name, exact: true });
  const change = controls.getByRole('button', { name: 'Change', exact: true });
  await expect(choice.or(change)).toBeVisible({ timeout: 20_000 });
  if (!(await choice.isVisible())) await activateDesktopControl(change);
  await activateDesktopControl(choice);
  await expect(controls.getByText(`Sound: ${name}`, { exact: true })).toBeVisible({ timeout: 20_000 });
}

// Start the existing whole-output portal capture with sound and attach the
// browser watcher to its decoded LiveKit tracks.
async function startWatching({ desktop, watcher }: Shared): Promise<void> {
  const share = voice(desktop);
  const withSound = share.getByRole('checkbox', { name: 'Share with sound' });
  if (!(await withSound.isChecked())) await activateDesktopControl(withSound, 'Space');
  await expect(withSound).toBeChecked();
  await voiceStep('Activate Share screen and wait for the portal capture to publish', async () => {
    await activateDesktopControl(share.getByRole('button', { name: 'Share screen' }));
    await expect(share.locator('.sharing-note'), 'Electron completes the real portal capture and publishes the screen').toContainText('Sharing your screen', { timeout: 35_000 });
  });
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

// The packaged helper's microphone never became ready after the join in five
// CI runs (#3193, #3197, #3352), with the FIFO fed from before the join and
// nothing in pipewire-pulse.log to say why. The helper's capture is the
// PipeWire stream dmn.capture: keep the helper's view and the graph (its
// state, its format, its links to conch_mic) so the next failure names the
// cause. PipeWire's graph holds no token and no room name. Evidence only:
// it never changes what the test asserts.
async function saveMicrophoneEvidence(desktop: Page, info: TestInfo): Promise<void> {
  const view = await desktop.evaluate(async () => {
    const w = window as Window & { conchDesktop?: { voiceState?: () => Promise<{ readonly helper?: Record<string, unknown> }> } };
    const now = await w.conchDesktop?.voiceState?.().catch(() => undefined);
    const h = now?.helper;
    return h === undefined ? null : { phase: h.phase, capture: h.capture, blocked: h.blocked, talkMode: h.talkMode, muted: h.muted };
  }).catch((error: unknown) => ({ unread: String(error) }));
  await writeFile(info.outputPath('microphone-view.json'), JSON.stringify(view, null, 2));
  for (const [file, command, args] of [
    ['pipewire-graph.json', 'pw-dump', []],
    ['pulse-sources.txt', 'pactl', ['list', 'sources']],
    ['pulse-source-outputs.txt', 'pactl', ['list', 'source-outputs']],
  ] as const) {
    const out = await run(command, [...args], { timeout: 5_000, maxBuffer: 16 * 1024 * 1024 })
      .then(({ stdout }) => stdout, (error: unknown) => `${command} failed: ${String(error)}`);
    await writeFile(info.outputPath(file), out);
  }
}

// Both tests play two applications and send the call's tone back through the
// sharer's speakers; `narrow` chooses application A first.
async function twoApplications({ shared, info, narrow }: { shared: Shared; info: TestInfo; narrow: boolean }): Promise<void> {
  const { desktop, watcher, microphone } = shared;
  const application = startApplicationTone(applicationName, applicationHz);
  const otherApplication = startApplicationTone(otherApplicationName, otherApplicationHz);
  const speakers = monitorSpeakers();
  const micReady = voice(desktop).getByText('mic on · open mic', { exact: true });
  try {
    application.check();
    otherApplication.check();
    const options = voice(desktop).getByRole('button', { name: 'Voice options' });
    await activateDesktopControl(options);
    await activateDesktopControl(desktop.getByRole('radio', { name: 'Open microphone' }), 'Space');
    await activateDesktopControl(desktop.getByRole('button', { name: 'Use open microphone', exact: true }));
    await expect(desktop.getByRole('radio', { name: 'Open microphone' })).toBeChecked();
    await desktop.keyboard.press('Escape');
    try {
      await expect(micReady, 'the packaged sharer’s open microphone captures before the share starts').toBeVisible({ timeout: 20_000 });
    } catch (error) {
      // Evidence must never hide or delay the real failure: it gets 15 s,
      // and any error of its own is dropped.
      let bounded: ReturnType<typeof setTimeout> | undefined;
      await Promise.race([
        saveMicrophoneEvidence(desktop, info),
        new Promise<void>((resolve) => { bounded = setTimeout(resolve, 15_000); }),
      ]).catch(() => undefined);
      clearTimeout(bounded);
      throw error;
    }

    await joinBrowserVoice(watcher, 'Join voice');
    await startWatching(shared);
    if (narrow) await selectApplication(desktop, applicationName);
    else await expectAllApps(desktop);
    const mode = voice(watcher).getByRole('button', { name: 'Open mic', exact: true });
    // Keep the browser mic publication active while returning the received
    // desktop microphone track through the browser's RTP sender.
    if (await mode.getAttribute('aria-pressed') !== 'false') await mode.click();
    const talk = voice(watcher).getByRole('button', { name: 'Hold to talk' });
    await expect(talk).toBeEnabled();
    await talk.focus();
    await expect(talk).toBeFocused();
    await watcher.keyboard.down('Space');
    await expect(voice(watcher).getByText('Sending', { exact: true }), 'the browser watcher opens its microphone publication').toBeVisible({ timeout: 10_000 });
    await expect(micReady, 'the packaged sharer has an open microphone ready for the tone').toBeVisible({ timeout: 20_000 });
    await microphone.playTone();
    await expect(voice(desktop).getByText('TALKING', { exact: true }), 'the packaged sharer starts sending the microphone tone').toBeVisible({ timeout: 10_000 });
    await returnTheMicrophone(watcher);
    await expect.poll(() => speakers.tones().mic, { timeout: 20_000, message: 'the returned call tone plays on the sharer’s PipeWire output' }).toBeGreaterThan(0.002);
    await expect(sharedScreen(watcher).locator('audio')).toHaveJSProperty('muted', false);
    await pairSpeakerSamples(watcher, speakers.tones);
    await expect.poll(async () => {
      application.check();
      otherApplication.check();
      return Math.max(...(await readShareTones(watcher, 600)).map(({ share }) => share.application));
    }, { timeout: 20_000, message: `the share carries ${applicationName}'s ${String(applicationHz)} Hz tone; zero means no share sound` }).toBeGreaterThan(0.02);

    const windows = await readShareTones(watcher, 6_000);
    await writeFile(info.outputPath('application-tone-measurement.json'), JSON.stringify({ windows }, null, 2));
    application.check();
    otherApplication.check();
    expect(Math.min(...windows.map(({ speakers }) => speakers.application)), 'application A remained audible on the speakers').toBeGreaterThan(0.02);
    expect(Math.min(...windows.map(({ speakers }) => speakers.otherApplication)), 'application B remained audible on the speakers').toBeGreaterThan(0.02);
    expect(Math.min(...windows.map(({ speakers }) => speakers.mic)), 'the returned call tone remained audible on the speakers').toBeGreaterThan(0.002);
    expect(Math.min(...windows.map(({ share }) => share.application)), 'application A remains audible in the share; a zero measurement means no share sound').toBeGreaterThan(0.01);
    if (narrow) expect(Math.max(...windows.map(({ share }) => share.otherApplication)), 'the unselected application is absent from the narrowed share').toBeLessThan(0.01);
    else expect(Math.min(...windows.map(({ share }) => share.otherApplication)), 'application B is in the default share (all apps but the call)').toBeGreaterThan(0.01);
    expect(Math.max(...windows.map(({ share }) => share.mic)), 'the returned call tone is absent from the application share (#1999)').toBeLessThan(0.01);
  } finally {
    speakers.stop();
    await Promise.all([application.stop(), otherApplication.stop()]);
    await watcher.keyboard.up('Space');
  }
}

test('the default share carries two applications but not the returned call tone', async ({ shared }, info) => {
  test.setTimeout(210_000);
  await twoApplications({ shared, info, narrow: false });
});

test('a narrowed share carries the chosen application only, and not the call tone', async ({ shared }, info) => {
  test.setTimeout(210_000);
  await twoApplications({ shared, info, narrow: true });
});

test('the chosen application follows a replacement PipeWire stream', async ({ shared }) => {
  test.setTimeout(180_000);
  const { watcher } = shared;
  let application = startApplicationTone(applicationName, applicationHz);
  const speakers = monitorSpeakers();
  try {
    await joinBrowserVoice(watcher, 'Watch only');
    await startWatching(shared);
    await selectApplication(shared.desktop, applicationName);
    await pairSpeakerSamples(watcher, speakers.tones);
    await expect.poll(async () =>
      Math.max(...(await readShareTones(watcher, 600)).map(({ share }) => share.application)),
    { timeout: 20_000, message: 'the initial application stream is audible before it is replaced' }).toBeGreaterThan(0.02);

    await application.stop();
    // Let PipeWire remove the old node so the restart is a genuinely new stream.
    await delay(1_000);
    application = startApplicationTone(applicationName, applicationHz);
    await expect.poll(() => speakers.tones().application, { timeout: 10_000, message: 'the replacement application stream plays on the speakers' }).toBeGreaterThan(0.02);
    await expect.poll(async () =>
      Math.max(...(await readShareTones(watcher, 600)).map(({ share }) => share.application)),
    { timeout: 8_000, message: 'the existing application capture follows the replacement stream within a few seconds (#3179)' }).toBeGreaterThan(0.02);
  } finally {
    speakers.stop();
    await application.stop();
  }
});

test('an application that starts after the default share began joins it', async ({ shared }) => {
  test.setTimeout(180_000);
  const { desktop, watcher } = shared;
  const application = startApplicationTone(applicationName, applicationHz);
  const speakers = monitorSpeakers();
  let late: ReturnType<typeof startApplicationTone> | undefined;
  try {
    await joinBrowserVoice(watcher, 'Watch only');
    await startWatching(shared);
    await expectAllApps(desktop);
    await pairSpeakerSamples(watcher, speakers.tones);
    await expect.poll(async () =>
      Math.max(...(await readShareTones(watcher, 600)).map(({ share }) => share.application)),
    { timeout: 20_000, message: 'the first application is in the default share' }).toBeGreaterThan(0.02);
    expect(Math.max(...(await readShareTones(watcher, 600)).map(({ share }) => share.otherApplication)), 'the second application has not started').toBeLessThan(0.01);

    late = startApplicationTone(otherApplicationName, otherApplicationHz);
    await expect.poll(() => speakers.tones().otherApplication, { timeout: 10_000, message: 'the late application plays on the speakers' }).toBeGreaterThan(0.02);
    await expect.poll(async () =>
      Math.max(...(await readShareTones(watcher, 600)).map(({ share }) => share.otherApplication)),
    { timeout: 8_000, message: 'the late application joins the default share within a few seconds (#3184)' }).toBeGreaterThan(0.02);
  } finally {
    speakers.stop();
    await Promise.all([application.stop(), late?.stop()]);
  }
});
