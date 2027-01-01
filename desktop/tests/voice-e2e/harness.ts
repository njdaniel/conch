// Real packaged Electron, with the regular sign-in, permissions and helper.
// Playwright's separate headless browser supplies independent watcher/churn
// accounts, leaving only the sharer and moving pattern on the captured output.
import { chromium, expect, test, type Browser, type Locator, type Page, type TestInfo } from '@playwright/test';
import { appendFileSync } from 'node:fs';
import { writeFile } from 'node:fs/promises';
import { pathToFileURL } from 'node:url';
import { join } from 'node:path';

import { startConchd, type Disposable } from '../smoke/conchd.ts';
import { fillSecret, launch, livePage } from '../smoke/launch.ts';
import { livekitTLS } from './livekit-tls.ts';
import { scrub, type RoomLabels } from './scrub.ts';

export const voice = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });
export const sharedScreen = (page: Page) => page.getByRole('region', { name: 'Shared screen' });

export async function voiceStep<T>(title: string, run: () => Promise<T>, options?: { timeout: number }): Promise<T> {
  try {
    return await test.step(title, run, options);
  } catch (cause) {
    // Playwright's step timeout error gives the duration without the step title.
    throw new Error(title, { cause });
  }
}

export function needed(name: string): string {
  const value = process.env[name];
  if (value === undefined || value === '') throw new Error(`Set ${name} for the Linux voice harness`);
  return value;
}

export async function readyLiveKit(): Promise<URL> {
  const api = new URL(needed('LINUX_VOICE_E2E_LIVEKIT'));
  await expect.poll(async () => {
    try {
      return (await fetch(api, { signal: AbortSignal.timeout(2_000) })).ok;
    } catch {
      return false;
    }
  }, { message: 'LiveKit answers on the harness HTTP origin', timeout: 30_000 }).toBe(true);
  return api;
}

export async function startServer(): Promise<{ readonly server: Disposable; readonly stop: () => Promise<void> }> {
  const api = await readyLiveKit();
  const tls = await livekitTLS(api, needed('LINUX_VOICE_E2E_TLS_CERT'), needed('LINUX_VOICE_E2E_TLS_KEY'));
  try {
    // Beside the session's other logs, which a failed run keeps (#3915).
    const logs = process.env['CI_WAYLAND_LOG_DIR'];
    const rooms: RoomLabels = new Map();
    const server = await startConchd({
      web: true,
      ...(logs === undefined ? {} : { log: (line: string) => { appendFileSync(join(logs, 'conchd.log'), `${scrub(line, rooms)}\n`); } }),
      livekit: { url: tls.url, apiUrl: api.href, key: needed('LINUX_VOICE_E2E_LIVEKIT_KEY'), secret: needed('LINUX_VOICE_E2E_LIVEKIT_SECRET') },
    });
    return { server, stop: async () => { try { await server.stop(); } finally { await tls.close(); } } };
  } catch (error) {
    await tls.close();
    throw error;
  }
}

export async function openPattern(): Promise<Browser> {
  const browser = await voiceStep('Launch the Wayland pattern browser', () => chromium.launch({
    headless: false,
    args: ['--ozone-platform=wayland', '--disable-backgrounding-occluded-windows'],
    timeout: 15_000,
  }));
  try {
    await voiceStep('Open the moving pattern on the Wayland output', async () => {
      const page = await browser.newPage({ viewport: null });
      await page.goto(pathToFileURL(join(import.meta.dirname, 'pattern.html')).href);
      await expect(page.locator('.pattern')).toBeVisible();
      // xdg-desktop-portal-wlr (0.8.1, and its main branch) can hang when a
      // share starts: if a Wayland event is pending when Start arrives, Start
      // consumes it, and the event loop then waits for another one before it
      // does anything else (wl_display_dispatch on a stale poll result). The
      // share is live and never has a picture (#3442). Any Wayland event frees
      // it; an idle headless Sway sends none, so this window's title does.
      // portal.spec.ts holds this in place.
      await page.evaluate(() => {
        let beat = 0;
        setInterval(() => { document.title = `Conch voice E2E test pattern ${String(++beat % 2)}`; }, 250);
      });
    }, { timeout: 10_000 });
    return browser;
  } catch (error) {
    await browser.close();
    throw error;
  }
}

export function launchSharer(userData?: string, executable?: string): ReturnType<typeof launch> {
  return launch({
    debugPort: true,
    args: ['--ozone-platform=wayland', '--disable-features=WebRtcHideLocalIpsWithMdns'],
    ...(userData === undefined ? {} : { userData }),
    ...(executable === undefined ? {} : { executable }),
    env: { CONCH_LINUX_SHARE_AUDIO: '1', CONCH_SMOKE_HEADLESS: '0' },
  });
}

export async function stopSharer(app: ReturnType<typeof launch>, info: TestInfo, cdp?: Browser): Promise<void> {
  const { pid, exitCode, signalCode } = app.child;
  const pages = cdp?.contexts().flatMap((context) => context.pages()).filter((page) => !page.isClosed());
  const before = { pid, exitCode, signalCode, cdpConnected: cdp?.isConnected(), openPages: pages?.length };
  try {
    await cdp?.close();
  } finally {
    await app.stop();
    const after = await app.exited;
    // stop drains both streams before the log is written to the artifact directory.
    await writeFile(info.outputPath('desktop-output.log'),
      `Before teardown: ${JSON.stringify(before)}\nAfter teardown: ${JSON.stringify(after)}\n\n${app.output()}`);
  }
}

const clickControl = (control: Locator): Promise<void> => control.click();

// Playwright pointer clicks wait for animation frames to prove stability.
// Headless Wayland can stall that check even when the control is ready. A
// keyboard press still gives the app real user activation for screen capture.
export async function activateDesktopControl(control: Locator, key: 'Enter' | 'Space' = 'Enter'): Promise<void> {
  await expect(control).toBeVisible();
  await expect(control).toBeEnabled();
  await control.press(key, { timeout: 5_000 });
}

export async function desktopSignIn(cdp: Browser, server: Disposable): Promise<Page> {
  const picker = await livePage(cdp);
  await picker.getByLabel('Server address').fill(server.origin, { timeout: 5_000 });
  try {
    await activateDesktopControl(picker.getByRole('button', { name: 'Continue' }));
  } catch (error) {
    // Continue switches profiles and can destroy the picker during the press.
    if (!picker.isClosed() || !cdp.isConnected()) throw error;
  }
  const page = await livePage(cdp, picker);
  await signIn(page, server.member, activateDesktopControl);
  return page;
}

export async function signIn(page: Page, member: Pick<Disposable['member'], 'name' | 'password'>, submit = clickControl): Promise<void> {
  await page.getByLabel('Name', { exact: true }).fill(member.name);
  await fillSecret(page.getByLabel('Password', { exact: true }), member.password, 'the voice test password');
  await submit(page.getByRole('button', { name: 'Sign in', exact: true }));
  await expect(page.getByRole('heading', { name: 'general', exact: true })).toBeVisible();
}

export async function showVoice(page: Page, activate = clickControl): Promise<void> {
  if (await voice(page).isVisible()) return;
  await activate(page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Voice', exact: true }));
}

export async function joinBrowserVoice(page: Page, mode: 'Watch only' | 'Join voice'): Promise<void> {
  const join = voice(page).getByRole('button', { name: mode });
  await expect(join).toBeEnabled({ timeout: 30_000 });
  await join.click();
  await expect(voice(page)).toContainText('Connected · #general', { timeout: 30_000 });
}

