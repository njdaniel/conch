// Server compatibility in the packaged app (issue #946), against two
// disposable conchd built from this checkout, one stamped with the release
// desktop/build/compat.json lists and one stamped with another: a server on the
// list gets the client and its sign-in; the other explains the pause on its
// server row, with no sign-in form and a refusal from the bridge itself. The
// app is started with --allow-unlisted-server, which a packaged build must
// ignore. A separate run keeps a real sign-in in a private test keyring, then
// sees the same server address report an upgraded version.
import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { chromium, expect, test, type Browser, type Page } from '@playwright/test';

import { listedVersion, startConchd, UNLISTED_VERSION, type Disposable } from './conchd.ts';
import { startSecretBus } from './keyring.ts';
import { fillSecret, launch, livePage, type Launched } from './launch.ts';

// The version a development build stamps: 0.0.0-dev+ and a short commit, or
// "nogit" outside a checkout (scripts/desktop-build.sh).
const DEV_VERSION = String.raw`0\.0\.0-dev\+(?:[0-9a-f]{7,}|nogit)`;
const DEV_APP = new RegExp(`App ${DEV_VERSION}`, 'u');
const escape = (s: string): string => s.replace(/[.*+?^${}()|[\]\\]/gu, '\\$&');

// A click that makes main replace the window: the page it was made on closes
// under the click, so the click is not awaited and the page that takes the old
// one's place is.
function swap(browser: Browser, from: Page, click: () => Promise<unknown>): Promise<Page> {
  void click().catch(() => undefined);
  return livePage(browser, from);
}

test.describe('server compatibility', () => {
  let listed: Disposable;
  let unlisted: Disposable;
  let userData: string;
  let app: Launched;
  let browser: Browser;
  let page: Page;
  const cleanup: (() => Promise<void> | void)[] = [];

  test.beforeAll(async () => {
    test.setTimeout(300_000);
    listed = await startConchd({ version: listedVersion() });
    cleanup.push(() => listed.stop());
    unlisted = await startConchd({ version: UNLISTED_VERSION });
    cleanup.push(() => unlisted.stop());
    userData = mkdtempSync(join(existsSync('/tmp') ? '/tmp' : tmpdir(), 'conch-desktop-compat-'));
    cleanup.push(() => {
      rmSync(userData, { recursive: true, force: true });
    });
    app = launch({ debugPort: true, userData, args: ['--password-store=basic', '--allow-unlisted-server'] });
    cleanup.push(() => app.stop());
    browser = await chromium.connectOverCDP(await app.cdpUrl());
    cleanup.push(() => browser.close());
    page = await livePage(browser);
  });

  test.afterAll(async () => {
    for (const stop of cleanup.reverse()) await stop();
  });

  test('a server whose release is listed gets the client and its sign-in', async () => {
    await page.getByLabel('Server address').fill(listed.origin);
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Continue' }).click());
    await expect(page.getByLabel('Name', { exact: true })).toBeVisible();
    await expect(page.getByText(`Version ${listedVersion()}`)).toBeVisible();
    // A development build is stamped 0.0.0-dev+<commit> (scripts/desktop-build.sh).
    await expect(page.getByText(DEV_APP)).toBeVisible();
    await expect(page.getByRole('note', { name: 'Development build' })).toHaveCount(0);
  });

  test('a server whose release is not listed gets the unsupported state and no sign-in, flag or not', async () => {
    await page.getByRole('button', { name: 'Manage servers' }).click();
    await page.getByLabel('Server address').fill(unlisted.origin);
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Continue' }).click());
    // At the minimum desktop window size, the row and next step are visible
    // before scrolling, even though this server was added after the listed one.
    await page.setViewportSize({ width: 360, height: 480 });
    const host = new URL(unlisted.origin).host;
    const row = page.getByRole('listitem').filter({ has: page.getByRole('button', { name: `Rename ${host}` }) });
    await expect(row.getByRole('alert')).toHaveText(
      new RegExp(`^This app \\(${DEV_VERSION}\\) hasn’t been tested with this server version \\(${escape(UNLISTED_VERSION)}\\)\\.$`, 'u'),
    );
    await expect(row.getByRole('alert')).toBeInViewport({ ratio: 1 });
    await expect(row.getByText(/This is a test build.*build\/compat\.json is missing/)).toBeInViewport({ ratio: 1 });
    await expect(row.getByRole('button', { name: 'Check again' })).toBeInViewport({ ratio: 1 });
    await expect(page.getByLabel('Server address')).toBeHidden();
    await expect(page.getByLabel('Invite link', { exact: true })).toBeHidden();
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
    await page.getByText('Add a server or open an invite', { exact: true }).click();
    await expect(page.getByLabel('Server address')).toBeVisible();
    await expect(page.getByLabel('Invite link', { exact: true })).toBeVisible();
    await page.getByText('Add a server or open an invite', { exact: true }).click();
    await expect(page.getByLabel('Name', { exact: true })).toHaveCount(0);
    await expect(page.getByLabel('Password', { exact: true })).toHaveCount(0);
    // The packaged build ignored --allow-unlisted-server: no warning, no way in.
    await expect(page.getByRole('note', { name: 'Development build' })).toHaveCount(0);
    const refused = await page.evaluate(
      async (password) => window.conchDesktop?.signInWithPassword({ name: 'ada', password }),
      unlisted.member.password,
    );
    expect(refused).toEqual({ ok: false, kind: 'network', reason: 'incompatible' });
  });

  test('the person can go back to the listed server from there', async () => {
    const host = new URL(listed.origin).host;
    page = await swap(browser, page, () => page.getByRole('button', { name: `Switch to ${host}` }).click());
    await expect(page.getByLabel('Name', { exact: true })).toBeVisible();
  });
});

test('a kept sign-in stays sealed and its row says it is waiting for a compatible version', async () => {
  test.setTimeout(180_000);
  const bus = await startSecretBus({ keyring: 'unlocked' });
  const userData = mkdtempSync(join(existsSync('/tmp') ? '/tmp' : tmpdir(), 'conch-desktop-compat-kept-'));
  let listed: Disposable | undefined;
  let app: Launched | undefined;
  let browser: Browser | undefined;
  // The upgraded server only needs to answer /healthz. Retain the original
  // origin so the app picks up the same saved profile when it restarts.
  const upgraded = createServer((request, response) => {
    if (request.url !== '/healthz') {
      response.writeHead(404).end();
      return;
    }
    response.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({
      status: 'ok', version: UNLISTED_VERSION, db: 'ok', voice: 'not_configured',
    }));
  });
  try {
    listed = await startConchd({ version: listedVersion() });
    const { origin, member } = listed;
    app = launch({ debugPort: true, userData, env: bus.env });
    browser = await chromium.connectOverCDP(await app.cdpUrl());
    let page = await livePage(browser);
    await page.getByLabel('Server address').fill(origin);
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Continue' }).click());
    await expect(page.getByRole('checkbox', { name: 'Keep me signed in on this computer' })).toBeChecked();
    await page.getByLabel('Name', { exact: true }).fill(member.name);
    await fillSecret(page.getByLabel('Password', { exact: true }), member.password, 'the password');
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    const profile = await page.evaluate(async () => (await window.conchDesktop?.profiles())?.active);
    if (!profile) throw new Error('the app has no active profile');
    const file = join(userData, 'vault', 'profiles', profile, 'credential.bin');
    await expect.poll(() => existsSync(file)).toBe(true);
    const sealed = readFileSync(file);
    expect(sealed.subarray(0, 3).toString()).toBe('v11');
    await browser.close();
    await app.stop();
    await listed.stop();
    listed = undefined;
    await new Promise<void>((resolve, reject) => {
      upgraded.once('error', reject).listen(Number(new URL(origin).port), '127.0.0.1', resolve);
    });

    app = launch({ debugPort: true, userData, env: bus.env });
    browser = await chromium.connectOverCDP(await app.cdpUrl());
    page = await livePage(browser);
    const row = page.getByRole('listitem').filter({ hasText: new URL(origin).host });
    const waiting = row.getByText(/signed in, waiting for a compatible version/);
    await expect(waiting).toBeVisible();
    await expect(row.getByText('not signed in yet')).toHaveCount(0);
    await expect(page.getByLabel('Password', { exact: true })).toHaveCount(0);
    const checkAgain = row.getByRole('button', { name: 'Check again' });
    await checkAgain.click();
    await expect(checkAgain).toBeEnabled();
    await expect(waiting).toBeVisible();
    expect(readFileSync(file)).toEqual(sealed);
  } finally {
    await browser?.close();
    await app?.stop();
    await listed?.stop();
    if (upgraded.listening) {
      await new Promise<void>((resolve) => {
        upgraded.close(() => {
          resolve();
        });
      });
    }
    await bus.stop();
    rmSync(userData, { recursive: true, force: true });
  }
});
