// Issue #2726: a server switch while in voice asks first. Needs the packaged
// build and, as voice-options.spec.ts does, a replaced helper and no LiveKit.
import { chmodSync, constants, cpSync, readdirSync, rmSync, statSync, symlinkSync } from 'node:fs';
import { basename, dirname, join } from 'node:path';
import { chromium, expect, test } from '@playwright/test';
import { fixture, scratch } from '../unit/voice-support.ts';
import { startConchd } from './conchd.ts';
import { APP, fillSecret, launch, livePage, stopThenClose, temporary } from './launch.ts';
import { installStandIn } from './stand-in.ts';

// WAYLAND_DISPLAY is resolved against XDG_RUNTIME_DIR unless it is absolute.
const waylandAt = (env: NodeJS.ProcessEnv): NodeJS.ProcessEnv => {
  const display = env['WAYLAND_DISPLAY'];
  const run = env['XDG_RUNTIME_DIR'];
  if (display === undefined || display === '' || display.startsWith('/') || run === undefined) return {};
  return { WAYLAND_DISPLAY: join(run, display) };
};

// The CI job makes dist/linux-unpacked/chrome-sandbox root-owned and setuid,
// which a copy made by this user cannot be. When the build's is so, the copy
// points at it (Chromium checks the file it opens, so a link is the same
// helper), and the copy runs with the Chromium sandbox on exactly as the main
// app does; a build whose helper is not (a developer's) keeps its own copy,
// where the namespace sandbox is used. No spec turns the Chromium sandbox off.
function shareSandboxHelper(appDir: string): void {
  const built = join(dirname(APP), 'chrome-sandbox');
  let st;
  try {
    st = statSync(built);
  } catch {
    return;
  }
  if (st.uid !== 0 || (st.mode & 0o4000) === 0) return;
  const copy = join(appDir, 'chrome-sandbox');
  rmSync(copy, { force: true });
  symlinkSync(built, copy);
}


// A server switch while in voice asks first (issue #2726). Uses the same fake
// helper transcript as voice-options.spec.ts: it needs neither LiveKit nor
// audio, only the packaged build (dist/linux-unpacked), as the CI job
// desktop-smoke has. Not runnable on a machine without that build.
test('switching servers while in voice asks first: Stay keeps the call, Leave ends it and opens the other server (#2726)', async () => {
  test.setTimeout(240_000);
  const files = scratch(temporary());
  try {
    const appDir = join(files.root, 'app');
    cpSync(dirname(APP), appDir, { recursive: true, mode: constants.COPYFILE_FICLONE });
    files.helper({ transcript: fixture('voice-control-v2/transcript-negotiation-v2-owner.json'), stopAt: 6, devices: fixture('voice-devices/voice-devices-v1.json') });
    installStandIn(files, appDir);
    const close = (dir: string): void => {
      chmodSync(dir, 0o755);
      for (const e of readdirSync(dir, { withFileTypes: true })) if (e.isDirectory()) close(join(dir, e.name));
    };
    close(appDir);
    shareSandboxHelper(appDir);
    const server = await startConchd();
    const other = await startConchd();
    const app = launch({ debugPort: true, executable: join(appDir, basename(APP)), env: { XDG_RUNTIME_DIR: files.run, ...waylandAt(process.env) } });
    try {
      const browser = await chromium.connectOverCDP(await app.cdpUrl());
      try {
        let page = await livePage(browser);
        await page.getByLabel('Server address').fill(server.origin);
        await page.getByRole('button', { name: 'Continue' }).click();
        page = await livePage(browser, page);
        await page.setViewportSize({ width: 1215, height: 900 });
        await page.getByLabel('Name', { exact: true }).fill(server.member.name);
        await fillSecret(page.getByLabel('Password', { exact: true }), server.member.password, 'the password');
        await page.getByRole('button', { name: 'Sign in', exact: true }).click();

        const heading = page.getByRole('heading', { name: 'general', exact: true });
        await heading.evaluate((el) => {
          const joinVoice = window.conchDesktop?.voiceJoin;
          if (joinVoice === undefined) throw new Error('The packaged voice bridge is unavailable.');
          el.addEventListener('click', () => {
            void joinVoice({ channel: 'general', muted: false, deafened: false });
          }, { once: true });
        });
        await heading.click();
        await expect(page.getByRole('button', { name: 'Leave voice' })).toBeVisible();

        // Add the other server (the add does not switch), then ask for it.
        const otherId = await page.evaluate(async (origin) => {
          const added = await window.conchDesktop?.profileAdd(origin);
          if (added === undefined || !added.ok) throw new Error('The second server could not be added.');
          return added.id;
        }, other.origin);
        const host = new URL(other.origin).host;
        const entry = page.getByRole('button', { name: new RegExp(host.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'u') }).first();
        const dialog = page.getByRole('alertdialog', { name: 'Leave your call' });

        // The dialog appears, with Stay here focused; Stay keeps the call.
        await entry.click();
        await expect(dialog).toBeVisible();
        await expect(dialog).toContainText('Switching leaves that call.');
        await expect(dialog.getByRole('button', { name: 'Stay here' })).toBeFocused();
        await page.keyboard.press('Escape');
        await expect(dialog).toBeHidden();
        await expect(page.getByRole('button', { name: 'Leave voice' })).toBeVisible();
        expect(otherId).toMatch(/^[0-9a-f]{32}$/u);

        // Leave voice and switch ends the call and opens the other server.
        await entry.click();
        await dialog.getByRole('button', { name: 'Leave voice and switch' }).click();
        page = await livePage(browser, page);
        await expect(page.getByLabel('Name', { exact: true })).toBeVisible();
        await expect(page.getByRole('button', { name: 'Leave voice' })).toHaveCount(0);
      } finally {
        await stopThenClose(app, browser);
      }
    } finally {
      // Already stopped unless the browser never connected; a second stop is
      // harmless.
      await app.stop();
      await other.stop();
      await server.stop();
    }
  } finally {
    files.cleanup();
  }
});
