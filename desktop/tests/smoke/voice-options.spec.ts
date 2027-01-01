// The packaged renderer with a connected helper transcript. The helper is
// replaced only in a private copy, so this needs neither LiveKit nor audio.
import { chmodSync, constants, cpSync, readdirSync, rmSync, statSync, symlinkSync } from 'node:fs';
import { basename, dirname, join } from 'node:path';
import { chromium, expect, test, type Locator, type Page } from '@playwright/test';
import { fixture, scratch } from '../unit/voice-support.ts';
import { startConchd } from './conchd.ts';
import { APP, fillSecret, launch, livePage, temporary, windows } from './launch.ts';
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

// reachable: after the page scrolls the control into view (the phone strip is
// taller than 480 px), what is under the middle of it is the control.
async function reachable(control: Locator): Promise<boolean> {
  await control.scrollIntoViewIfNeeded();
  return control.evaluate((el) => {
    const r = el.getBoundingClientRect();
    if (r.width === 0 || r.height === 0) return false;
    const x = r.left + r.width / 2;
    const y = r.top + r.height / 2;
    if (x < 0 || y < 0 || x > window.innerWidth || y > window.innerHeight) return false;
    const at = document.elementFromPoint(x, y);
    return at !== null && (at === el || el.contains(at));
  });
}

async function expectInReach(panel: Locator, controls: readonly Locator[]): Promise<void> {
  await expect(panel).toBeInViewport({ ratio: 1 });
  for (const control of controls) expect(await reachable(control)).toBe(true);
}

// Each step has a limit of its own, so a wait that never ends says where. An
// action (a click, a hover) has a shorter one, whose error also says what the
// page did to it. The test's own 240 s names no step (#3203).
const ACTION_MS = 10_000;
const STEP_MS = 30_000;

// pageState says where the page's focus and the voice overlays are, for the
// log of a failed step: CI keeps no trace. It names elements by tag, id and
// label, and copies no field's value.
async function pageState(page: Page): Promise<string> {
  const read = page.evaluate(() => {
    const name = (el: Element | null): string => (el === null ? 'none' : `${el.tagName.toLowerCase()}#${el.id}.${el.getAttribute('class') ?? ''} "${el.getAttribute('aria-label') ?? ''}"`);
    const box = (selector: string): string => {
      const el = document.querySelector(selector);
      if (el === null) return `${selector}: missing`;
      const r = el.getBoundingClientRect();
      const over = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      return `${selector}: x ${String(r.left)}..${String(r.right)}, y ${String(r.top)}..${String(r.bottom)}, at its middle ${name(over)}`;
    };
    return [`window ${String(window.innerWidth)}x${String(window.innerHeight)}`, `focus ${name(document.activeElement)}`, ...['#conversation-heading', '#voice-options', '.voice-controls', '.share-quality', '.share-quality-caution'].map(box)].join('\n  ');
  });
  let timer: NodeJS.Timeout | undefined;
  const late = new Promise<string>((done) => {
    timer = setTimeout(() => { done('the page did not answer in 5 s'); }, 5_000);
  });
  try {
    return await Promise.race([read, late]);
  } catch (err) {
    return `not readable: ${err instanceof Error ? err.message : 'unknown'}`;
  } finally {
    clearTimeout(timer);
  }
}

// step is one named part of the test, with its own limit; one that fails
// prints its name and, given the page, the page's state.
async function step<T>(name: string, body: () => Promise<T>, options: { readonly page?: Page; readonly limit?: number } = {}): Promise<T> {
  try {
    return await test.step(name, body, { timeout: options.limit ?? STEP_MS });
  } catch (err) {
    console.log(`voice-options: step "${name}" failed${options.page === undefined ? '' : `; ${await pageState(options.page)}`}`);
    throw err;
  }
}

test('voice overlays keep the dock in reach in the packaged desktop strip (#2195, #2604)', async () => {
  test.setTimeout(240_000);
  const files = scratch(temporary());
  try {
    const appDir = join(files.root, 'app');
    cpSync(dirname(APP), appDir, { recursive: true, mode: constants.COPYFILE_FICLONE });
    files.helper({ transcript: fixture('voice-control-v2/transcript-negotiation-v2-owner.json'), stopAt: 6, devices: fixture('voice-devices/voice-devices-v1.json') });
    installStandIn(files, appDir);
    // A build made under a group-writable umask is untrusted as a helper's
    // ancestor; close the copy's directories to group and others.
    const close = (dir: string): void => {
      chmodSync(dir, 0o755);
      for (const e of readdirSync(dir, { withFileTypes: true })) if (e.isDirectory()) close(join(dir, e.name));
    };
    close(appDir);
    shareSandboxHelper(appDir);
    const server = await step('start conchd', () => startConchd(), { limit: 120_000 });
    const app = launch({
      debugPort: true,
      executable: join(appDir, basename(APP)),
      // The helper's socket lives in a private runtime directory. A Wayland
      // display named relative to the real one (conch-headless) is passed by
      // its absolute path, so the app still finds it; CI runs under X11.
      env: { XDG_RUNTIME_DIR: files.run, ...waylandAt(process.env) },
    });
    try {
      const browser = await step('connect to the app', async () => chromium.connectOverCDP(await app.cdpUrl()), { limit: 60_000 });
      try {
        const page = await step('open the server', async () => {
          const first = await livePage(browser);
          first.setDefaultTimeout(ACTION_MS);
          await first.getByLabel('Server address').fill(server.origin);
          await first.getByRole('button', { name: 'Continue' }).click();
          const next = await livePage(browser, first);
          next.setDefaultTimeout(ACTION_MS);
          await next.setViewportSize({ width: 1215, height: 900 });
          return next;
        }, { limit: 60_000 });
        await step('sign in', async () => {
          await page.getByLabel('Name', { exact: true }).fill(server.member.name);
          await fillSecret(page.getByLabel('Password', { exact: true }), server.member.password, 'the password');
          await page.getByRole('button', { name: 'Sign in', exact: true }).click();
        }, { page });

        const heading = page.getByRole('heading', { name: 'general', exact: true });
        const toggle = page.getByRole('button', { name: 'Voice options' });
        const leave = page.getByRole('button', { name: 'Leave voice' });
        const mute = page.getByRole('button', { name: 'Mute', exact: true });
        const dock = [mute, toggle, leave];
        const panel = page.locator('#voice-options');
        const talkKey = panel.getByRole('region', { name: 'Talk key', exact: true }).getByRole('button', { name: /^(?:Set|Change) talk key$/ });
        const voice = page.getByRole('region', { name: 'Voice', exact: true });
        const share = voice.getByRole('button', { name: 'Share screen' });
        const resolution = voice.getByRole('combobox', { name: 'Resolution' });
        const rate = voice.getByRole('combobox', { name: 'Frame rate' });
        const caution = voice.getByRole('tooltip', { includeHidden: true });
        const cautionText = /Source at 60 fps is 4K/;

        await step('join voice', async () => {
          // Give the bridge a real click to start the fake session. The
          // disposable server supports chat without advertising LiveKit.
          await heading.evaluate((el) => {
            const joinVoice = window.conchDesktop?.voiceJoin;
            if (joinVoice === undefined) throw new Error('The packaged voice bridge is unavailable.');
            el.addEventListener('click', () => {
              void joinVoice({ channel: 'general', muted: false, deafened: false });
            }, { once: true });
          });
          await heading.click();
          await expect(mute).toBeVisible();
        }, { page });

        // The Windows app cannot share a screen yet: the button is off before a
        // press, says why, and has no quality controls (#3807), so there is no
        // caution to look at.
        if (windows) {
          await step('Share screen says why it is off', async () => {
            await expect(share).toBeDisabled();
            await expect(share).toHaveAccessibleDescription('Screen sharing is not available in this desktop app yet.');
            await expect(resolution).toHaveCount(0);
            await expect(rate).toHaveCount(0);
          }, { page });
        } else await step('the caution on focus and on hover', async () => {
          // The Source 60 caution appears at either quality control without
          // taking room in the dock or covering Share screen (#2604).
          await expect(share).toBeEnabled();
          await expect(resolution).toHaveValue('source');
          await expect(rate).toHaveValue('60');
          await expect(share).toHaveAccessibleDescription(cautionText);
          await expect(caution).toBeHidden();
          const height = await voice.evaluate((el) => el.getBoundingClientRect().height);
          await rate.press('Shift+Tab');
          await expect(resolution).toBeFocused();
          await expect(caution).toBeVisible();
          await expect(caution).toBeInViewport({ ratio: 1 });
          await expect(caution).toHaveCSS('position', 'fixed');
          const tipBox = await caution.boundingBox();
          const shareBox = await share.boundingBox();
          if (tipBox === null || shareBox === null) throw new Error('The caution or Share screen has no box.');
          expect(tipBox.y + tipBox.height).toBeLessThanOrEqual(shareBox.y);
          expect(await voice.evaluate((el) => el.getBoundingClientRect().height)).toBe(height);
          await page.keyboard.press('Tab');
          await expect(rate).toBeFocused();
          await expect(caution).toBeVisible();
          await rate.selectOption('30');
          await expect(caution).toHaveCount(0);
          await expect(share).toHaveAccessibleDescription('');
          expect(await voice.evaluate((el) => el.getBoundingClientRect().height)).toBe(height);
          await rate.selectOption('60');
          await expect(caution).toBeVisible();
          await leave.focus();
          await expect(caution).toBeHidden();
          await resolution.hover();
          await expect(caution).toBeVisible();
          await resolution.selectOption('720p');
          await expect(caution).toHaveCount(0);
          await expect(share).toHaveAccessibleDescription('');
          expect(await voice.evaluate((el) => el.getBoundingClientRect().height)).toBe(height);
          await resolution.selectOption('source');
        }, { page });

        await step('open Voice options', async () => {
          await toggle.click();
          await expect(panel).toBeVisible();
          await expect(panel).toHaveCSS('position', 'fixed');
          // The helper's device list loads, so the panel is at its full height.
          await expect(panel.getByLabel('Microphone', { exact: true })).toBeVisible();
          await expect(panel.getByLabel('Speakers', { exact: true })).toBeVisible();
          await expect(panel.getByText('Listing devices…')).toBeHidden();
          // The talk key is a section of Voice options now, not a bar control
          // (#3185); its button is in reach inside the open panel.
          await expect(voice.locator('.voice-bar').getByRole('button', { name: /talk key/i })).toHaveCount(0);
          await expect(talkKey).toBeVisible();
          await expectInReach(panel, [...dock, talkKey]);
          await mute.click({ trial: true });
          await toggle.click({ trial: true });
          await leave.click({ trial: true });
          await page.keyboard.press('Escape');
          await expect(panel).toBeHidden();
          await expect(toggle).toBeFocused();
        }, { page });

        await step('close with Close', async () => {
          await toggle.click();
          await panel.getByRole('button', { name: 'Close' }).click();
          await expect(panel).toBeHidden();
          await expect(toggle).toBeFocused();
        }, { page });

        await step('press outside on the heading', async () => {
          // A press outside on something that takes focus (the conversation
          // heading is focusable) closes the panel and leaves focus where the
          // press put it; a press on blank, unfocusable space (the dock's
          // "Connected · #general" line) closes it and returns focus to the
          // toggle (#2195 round 3).
          //
          // Opening lists the devices again, and with them the panel fills the
          // 900 px window from the top bar to the dock, over the heading. The
          // press comes after the list, in a window tall enough for both: a
          // press made while the devices were still being listed raced the
          // panel's growth, and one that lost waited for good (#3203).
          await page.setViewportSize({ width: 1215, height: 1200 });
          await toggle.click();
          await expect(panel.getByLabel('Microphone', { exact: true })).toBeVisible();
          await expect(panel.getByLabel('Speakers', { exact: true })).toBeVisible();
          await heading.click();
          await expect(panel).toBeHidden();
          await expect(heading).toBeFocused();
          await page.setViewportSize({ width: 1215, height: 900 });
        }, { page });

        await step('press outside on blank space', async () => {
          await toggle.click();
          await voice.locator('.voice-phase').getByText('Connected · #general', { exact: true }).click({ timeout: 10_000 });
          await expect(panel).toBeHidden();
          await expect(toggle).toBeFocused();
        }, { page });

        await step('the narrow dock', async () => {
          // Keep the caution available while exercising the short, narrow dock.
          await page.setViewportSize({ width: 360, height: 480 });
          await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Voice', exact: true }).click();
          if (!windows) {
            await expect(resolution).toHaveValue('source');
            await expect(rate).toHaveValue('60');
          }
          await toggle.click();
          await expect(panel.getByLabel('Microphone', { exact: true })).toBeVisible();
          const box = await panel.boundingBox();
          const row = await page.locator('.voice-controls').boundingBox();
          if (box === null || row === null) throw new Error('Voice options or the dock controls are missing.');
          expect(box.y + box.height <= row.y || box.y >= row.y + row.height).toBe(true);
          // The row as it stands is clear of the panel; now scroll to each control.
          await expectInReach(panel, [...dock, talkKey]);
        }, { page });

        await step('Voice diagnostics in the narrow panel', async () => {
          // Voice diagnostics is a section of Voice options too (#3185): it opens
          // there, and the bar has no such control.
          await expect(voice.locator('.voice-bar').getByRole('button', { name: 'Voice diagnostics' })).toHaveCount(0);
          await panel.getByRole('button', { name: 'Voice diagnostics' }).click();
          await expect(panel.locator('#voice-diagnostics-options').getByRole('region', { name: 'Voice diagnostics', exact: true })).toBeVisible();
          await page.keyboard.press('Escape');
          await expect(panel).toBeHidden();
          await expect(toggle).toBeFocused();
        }, { page });

        if (!windows) await step('the caution on hover in the narrow dock', async () => {
          await resolution.hover();
          await expect(caution).toBeInViewport({ ratio: 1 });
        }, { page });
      } finally {
        // The app goes first. The helper inherits the app's debugging
        // connection (Chromium accepts it without close-on-exec), so while the
        // helper runs, closing the browser waits for 30 s for an end of
        // connection that cannot come (#3203).
        try {
          await step('stop the app', () => app.stop());
        } finally {
          await step('close the browser', () => browser.close());
        }
      }
    } finally {
      // Already stopped unless the browser never connected; a second stop is
      // harmless.
      try {
        await step('stop the app, if it still runs', () => app.stop());
      } finally {
        await step('stop conchd', () => server.stop());
      }
    }
  } finally {
    files.cleanup();
  }
});
