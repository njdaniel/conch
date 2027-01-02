// A screen share starts when the picked source gives no picture at first
// (#3915). On Linux the portal's pick runs in a stream of its own, which the
// app's main process opens before the one that is shared. On 2027-01-01
// PipeWire refused that stream's buffers ("invalid memory type 4"), it never
// gave a picture, and the share stood at "Starting your screen share…" for good.
// Needs what share.spec.ts needs. Here WirePlumber, which links every stream,
// is stopped from the pick's first portal call until the shared stream is asked
// for, so that the pick's stream has no picture to give. No earlier: a page that
// is opening a sound output then, as it does after a join, stands still as well.
// The stop comes within a millisecond of that call, and the stream is started and
// linked after two more calls. Were the stop ever late, the pick would have its
// picture and this test would only prove less; display-capture.test.ts has the
// same case without a portal.
import { spawn } from 'node:child_process';
import { readdirSync, readFileSync } from 'node:fs';
import { createInterface } from 'node:readline';
import { chromium, expect, test, type Browser, type Page } from '@playwright/test';

import { activateDesktopControl, desktopSignIn, launchSharer, openPattern, showVoice, startServer, stopSharer, voice, voiceStep } from './harness.ts';
import { recordStates, saveStates } from './page-states.ts';

// This session's own WirePlumber, by its private runtime directory: never one
// of another session on the same machine.
function sessionManager(): number {
  const runtime = process.env['XDG_RUNTIME_DIR'] ?? '';
  const mine = readdirSync('/proc').filter((pid) => /^\d+$/u.test(pid)).filter((pid) => {
    try {
      return readFileSync(`/proc/${pid}/comm`, 'utf8').trim() === 'wireplumber' &&
        readFileSync(`/proc/${pid}/environ`, 'utf8').split('\0').includes(`XDG_RUNTIME_DIR=${runtime}`);
    } catch {
      return false; // Gone, or another user's.
    }
  });
  if (process.env['CONCH_CI_MIC_FIFO'] === undefined || runtime === '' || mine.length !== 1) throw new Error('run this in scripts/ci-wayland-session.sh');
  return Number(mine[0]);
}

// Watches what the portal's backend is asked for: `first` runs at the first
// session, and starts() counts the streams to start.
function watchPortal(first: () => void): { readonly starts: () => number; readonly stop: () => void } {
  let sessions = 0;
  let starts = 0;
  const calls = "type='method_call',interface='org.freedesktop.impl.portal.ScreenCast'";
  const monitor = spawn('dbus-monitor', ['--session', `${calls},member='CreateSession'`, `${calls},member='Start'`], { stdio: ['ignore', 'pipe', 'ignore'] });
  createInterface({ input: monitor.stdout }).on('line', (line) => {
    if (!line.startsWith('method call')) return;
    if (line.includes('member=CreateSession') && ++sessions === 1) first();
    if (line.includes('member=Start')) starts++;
  });
  return { starts: () => starts, stop: () => { monitor.kill(); } };
}

test('a share starts though the stream of its pick never gave a picture', async ({}, info) => {
  test.setTimeout(180_000);
  const world = await startServer();
  const manager = sessionManager();
  const portal = watchPortal(() => { process.kill(manager, 'SIGSTOP'); });
  const app = launchSharer();
  let cdp: Browser | undefined;
  let desktop: Page | undefined;
  let pattern: Browser | undefined;
  try {
    const browser = cdp = await chromium.connectOverCDP(await app.cdpUrl(), { timeout: 10_000 });
    const page = desktop = await voiceStep('Sign in to the packaged desktop', () => desktopSignIn(browser, world.server), { timeout: 20_000 });
    await page.evaluate(recordStates);
    await showVoice(page, activateDesktopControl);
    await activateDesktopControl(voice(page).getByRole('button', { name: 'Join voice' }));
    const share = voice(page).getByRole('button', { name: 'Share screen' });
    await expect(share, 'the native voice join enables the Share screen button').toBeEnabled({ timeout: 20_000 });
    pattern = await openPattern();
    try {
      await activateDesktopControl(share);
      await expect.poll(portal.starts, { message: 'the pick is asked for', timeout: 20_000 }).toBeGreaterThan(0);
      await expect.poll(portal.starts, { message: 'the pick is answered without a picture, and the shared stream is asked for', timeout: 10_000 }).toBe(2);
    } finally {
      process.kill(manager, 'SIGCONT');
    }
    await expect(voice(page).locator('.sharing-note')).toContainText('Sharing your screen', { timeout: 20_000 });
  } catch (error) {
    await saveStates(info, { desktop });
    throw error;
  } finally {
    portal.stop();
    try {
      await stopSharer(app, info, cdp);
    } finally {
      await pattern?.close();
      await world.stop();
    }
  }
});
