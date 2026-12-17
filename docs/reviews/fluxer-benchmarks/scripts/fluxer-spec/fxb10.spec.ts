// B10 (keyring outage) for issue #3013, Fluxer side, inside bench3013-fluxer only.
// One Fluxer instance (http://127.0.0.1:8101, voice and search off) whose first account
// (admin0) was made in the setup wizard. The official desktop build signs in once with
// its own UI, on a private bus with its own gnome-keyring (./bench-keyring.ts). Then the
// same four scenarios as the Conch run: keyring locked at start, Secret Service absent at
// start, locked mid-session, Secret Service restarted mid-session; each ends with a
// relaunch on a healthy keyring. Pass if the saved sign-in survives (the relaunch opens
// signed in, with no sign-in form, and the account row is still in the app's store).
import { spawnSync } from 'node:child_process';
import { readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';
import { startSecretBus } from './bench-keyring.ts';
import { launchFluxer, mainPage, type App } from './fxlib.ts';

test.use({ actionTimeout: 30_000 });
const OUT = '/home/bench/out';
const ORIGIN = 'http://127.0.0.1:8101';
const result: Record<string, unknown> = { product: 'fluxer', started_utc: new Date().toISOString() };
const save = (): void => { writeFileSync(join(OUT, 'fluxer-b10.json'), JSON.stringify(result, null, 2)); };

// Signed in when the app lands on a channels route; signed out on the login route.
async function state(app: App, ms = 60_000): Promise<{ signedIn: boolean; url: string; ms: number }> {
  const t = performance.now();
  const deadline = Date.now() + ms;
  let url = '';
  while (Date.now() < deadline) {
    const page = await mainPage(app.browser, 30_000).catch(() => null);
    url = page?.url() ?? '';
    if (url.includes('/channels/')) {
      const shown = await page?.getByText('Direct messages').first().isVisible().catch(() => false);
      if (shown === true) return { signedIn: true, url: url.replace(/\?.*$/u, ''), ms: Math.round(performance.now() - t) };
    }
    if (url.includes('/login') && Date.now() > deadline - ms + 20_000) break;
    await new Promise((r) => setTimeout(r, 500));
  }
  return { signedIn: false, url: url.replace(/\?.*$/u, ''), ms: Math.round(performance.now() - t) };
}

// Counts of rows in the desktop account store's tables (names only, never values).
function store(configHome: string): Record<string, number> | string {
  const db = join(configHome, 'fluxer', 'desktop-app-store.sqlite3');
  const tables = spawnSync('sqlite3', ['-readonly', db, "select name from sqlite_master where type='table'"], { encoding: 'utf8' });
  if (tables.status !== 0) return `unreadable: ${tables.stderr.trim().slice(0, 200)}`;
  const counts: Record<string, number> = {};
  for (const t of tables.stdout.split('\n').filter((x) => x !== '')) {
    const c = spawnSync('sqlite3', ['-readonly', db, `select count(*) from "${t}"`], { encoding: 'utf8' });
    counts[t] = Number(c.stdout.trim());
  }
  return counts;
}

async function signIn(page: Page, password: string): Promise<void> {
  await page.getByRole('button', { name: 'Continue' }).click();
  await page.getByRole('button', { name: 'Continue', exact: true }).click();
  await page.getByText('Add another instance').click();
  await page.getByRole('textbox').first().fill(ORIGIN);
  await page.keyboard.press('Enter');
  await page.getByText('Sign in with username').click();
  await page.locator('input[name=login]').fill('admin0');
  await page.locator('input[name=password]').fill(password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page.getByText('Direct messages').first()).toBeVisible({ timeout: 60_000 });
}

test('B10: keyring outage (Fluxer desktop)', async () => {
  test.setTimeout(1_800_000);
  const password = readFileSync('/home/bench/fx-pass0', 'utf8').trim();
  const bus = await startSecretBus({ keyring: 'unlocked' });
  const configHome = bus.env['XDG_CONFIG_HOME'] ?? '';
  let app: App | null = null;
  const start = async () => { app = await launchFluxer(bus.env); return app; };
  const quit = async () => { await app?.stop(); app = null; };
  try {
    const a = await start();
    const t0 = performance.now();
    await signIn(await mainPage(a.browser), password);
    result['sign_in_ms'] = Math.round(performance.now() - t0);
    await new Promise((r) => setTimeout(r, 5_000));
    await quit();
    result['store_after_sign_in'] = store(configHome);
    const healthy = await start();
    result['baseline_relaunch'] = await state(healthy);
    await quit();
    save();

    const b10: unknown[] = [];
    const scenario = async (name: string, before: () => Promise<void>, during: () => Promise<void>, after: () => Promise<void>) => {
      const store0 = store(configHome);
      await before();
      const s1 = await start();
      await new Promise((r) => setTimeout(r, 5_000));
      await during();
      const st1 = await state(s1, 30_000);
      const p = await mainPage(s1.browser).catch(() => null);
      const text = (await p?.evaluate(() => document.body.innerText).catch(() => '')) ?? '';
      await quit();
      const store1 = store(configHome);
      await after();
      const s2 = await start();
      const st2 = await state(s2);
      await quit();
      const store2 = store(configHome);
      b10.push({ scenario: name, store_before: store0, during: st1, text_during: text.slice(0, 300), store_after_quit: store1,
        relaunch: st2, store_after_relaunch: store2, pass: st2.signedIn && JSON.stringify(store2) === JSON.stringify(store0) });
      result['b10'] = b10;
      save();
    };
    await scenario('locked-at-start', () => bus.lock(), async () => undefined, () => bus.unlock());
    await scenario('absent-at-start', () => bus.down(), async () => undefined, () => bus.up());
    await scenario('locked-mid-session', async () => undefined, async () => { await bus.lock(); await new Promise((r) => setTimeout(r, 10_000)); }, () => bus.unlock());
    await scenario('restarted-mid-session', async () => undefined, async () => {
      await bus.down(); await new Promise((r) => setTimeout(r, 10_000)); await bus.up();
    }, async () => undefined);
    result['finished_utc'] = new Date().toISOString();
  } finally {
    save();
    await quit().catch(() => undefined);
    await bus.stop();
  }
});
