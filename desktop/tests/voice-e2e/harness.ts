// Real packaged Electron, with the regular sign-in, permissions and helper.
// Playwright's separate headless browser supplies independent watcher/churn
// accounts, leaving only the sharer and moving pattern on the captured output.
import { chromium, expect, type Browser, type Page } from '@playwright/test';
import { pathToFileURL } from 'node:url';
import { join } from 'node:path';

import { startConchd, type Disposable } from '../smoke/conchd.ts';
import { fillSecret, launch, livePage } from '../smoke/launch.ts';
import { livekitTLS } from './livekit-tls.ts';

export const voice = (page: Page) => page.getByRole('region', { name: 'Voice' });
export const sharedScreen = (page: Page) => page.getByRole('region', { name: 'Shared screen' });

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
    const server = await startConchd({
      web: true,
      livekit: { url: tls.url, apiUrl: api.href, key: needed('LINUX_VOICE_E2E_LIVEKIT_KEY'), secret: needed('LINUX_VOICE_E2E_LIVEKIT_SECRET') },
    });
    return { server, stop: async () => { try { await server.stop(); } finally { await tls.close(); } } };
  } catch (error) {
    await tls.close();
    throw error;
  }
}

export async function openPattern(frequency: number): Promise<Browser> {
  const browser = await chromium.launch({
    headless: false,
    args: ['--ozone-platform=wayland', '--disable-backgrounding-occluded-windows', '--autoplay-policy=no-user-gesture-required'],
  });
  try {
    const page = await browser.newPage({ viewport: null });
    await page.goto(pathToFileURL(join(import.meta.dirname, 'pattern.html')).href);
    await expect(page.locator('.pattern')).toBeVisible();
    await page.evaluate(async (hz) => {
      const context = new AudioContext();
      const tone = context.createOscillator();
      const gain = context.createGain();
      tone.frequency.value = hz;
      gain.gain.value = 0.4;
      tone.connect(gain).connect(context.destination);
      tone.start();
      await context.resume();
    }, frequency);
    return browser;
  } catch (error) {
    await browser.close();
    throw error;
  }
}

export function launchSharer(userData?: string): ReturnType<typeof launch> {
  return launch({
    debugPort: true,
    args: ['--ozone-platform=wayland', '--disable-features=WebRtcHideLocalIpsWithMdns'],
    ...(userData === undefined ? {} : { userData }),
    env: { CONCH_LINUX_SHARE_AUDIO: '1', CONCH_SMOKE_HEADLESS: '0' },
  });
}

export async function desktopSignIn(cdp: Browser, server: Disposable): Promise<Page> {
  const picker = await livePage(cdp);
  await picker.getByLabel('Server address').fill(server.origin);
  await picker.getByRole('button', { name: 'Continue' }).click();
  const page = await livePage(cdp, picker);
  await signIn(page, server.member);
  return page;
}

export async function signIn(page: Page, member: Pick<Disposable['member'], 'name' | 'password'>): Promise<void> {
  await page.getByLabel('Name', { exact: true }).fill(member.name);
  await fillSecret(page.getByLabel('Password', { exact: true }), member.password, 'the voice test password');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'general', exact: true })).toBeVisible();
}

export async function showVoice(page: Page): Promise<void> {
  if (await voice(page).isVisible()) return;
  await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Voice', exact: true }).click();
}

export async function joinBrowserVoice(page: Page, mode: 'Watch only' | 'Join voice'): Promise<void> {
  const join = voice(page).getByRole('button', { name: mode });
  await expect(join).toBeEnabled({ timeout: 30_000 });
  await join.click();
  await expect(voice(page)).toContainText('Connected in #general', { timeout: 30_000 });
}

