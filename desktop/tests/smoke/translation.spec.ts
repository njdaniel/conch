// Chat translation in the packaged app (issue #2863, docs/design/
// chat-translation.md §8): the shared cases C1, C3, C4 and C5 of
// web/e2e/95-translation.spec.ts, against a disposable conchd with a fake
// LibreTranslate provider. The page is the browser's own; what is special
// here is that main makes every request and holds the person's feed, so the
// settings, the preferences, the translate calls and the per-person frames
// all cross the bridge.
//
// One app start and one sign-in for all four, in this order: C3 opens the
// server's breaker, and nothing is translated for a while after it.
import { chromium, expect, test, type Locator, type Page } from '@playwright/test';

import { FakeProvider } from '../../../web/e2e/fake-translation-provider.ts';
import { startConchd, type Disposable } from './conchd.ts';
import { fillSecret, launch, livePage } from './launch.ts';

test.describe.configure({ mode: 'serial' });

let provider: FakeProvider;
let server: Disposable;
let page: Page;
// What was started, to stop in the reverse order, whatever failed after it.
const stops: (() => Promise<unknown>)[] = [];
let reader = 0;

const spanish = (n: number) => `Hola amigos número ${String(n)}, ¿cómo están todos hoy?`;
const translated = (text: string) => `[en] ${text}`;
const row = (text: string): Locator => page.getByRole('log', { name: 'Messages' }).locator('li.message').filter({ hasText: text });

async function ok(token: string, method: string, path: string, body?: unknown): Promise<unknown> {
  const reply = await server.api(token, method, path, body);
  if (reply.status < 200 || reply.status > 299) throw new Error(`${method} ${path}: status ${String(reply.status)}`);
  return reply.body;
}

async function post(channel: string, ...bodies: readonly string[]): Promise<void> {
  for (const body of bodies) await ok(server.other.token, 'POST', `/v2/channels/${channel}/messages`, { body });
}

// A channel of its own for one case, with the reader and the author in it.
async function channel(name: string, ...bodies: readonly string[]): Promise<void> {
  await ok(server.operatorToken, 'POST', '/v0/channels', { name });
  for (const token of [server.member.token, server.other.token]) {
    const { id } = (await ok(token, 'GET', '/v1/whoami')) as { id: number };
    if (token === server.member.token) reader = id;
    await ok(server.operatorToken, 'PUT', `/v1/channels/${name}/members/${String(id)}`);
  }
  await post(name, ...bodies);
}

async function open(name: string): Promise<void> {
  await page.getByRole('navigation', { name: 'Channels' }).getByRole('button', { name, exact: true }).click();
  await expect(page.getByRole('heading', { name, exact: true })).toBeVisible();
}

async function choose(text: string, item: string): Promise<void> {
  const more = { name: /^More actions for grace's message/ };
  await row(text).hover();
  await row(text).getByRole('button', more).click();
  await page.getByRole('menu', more).getByRole('menuitem', { name: item, exact: true }).click();
}

test.beforeAll(async () => {
  test.setTimeout(240_000);
  provider = await FakeProvider.start();
  stops.unshift(() => provider.stop());
  server = await startConchd({ translateUrl: provider.url });
  stops.unshift(() => server.stop());
  const app = launch({ debugPort: true });
  stops.unshift(() => app.stop());
  const browser = await chromium.connectOverCDP(await app.cdpUrl());
  stops.unshift(() => browser.close());
  const first = await livePage(browser);
  await first.getByLabel('Server address').fill(server.origin);
  // Continue replaces the window, and can close the page under the click.
  void first.getByRole('button', { name: 'Continue' }).click().catch(() => undefined);
  page = await livePage(browser, first);
  await page.setViewportSize({ width: 1280, height: 700 });
  await page.getByLabel('Name', { exact: true }).fill(server.member.name);
  await fillSecret(page.getByLabel('Password', { exact: true }), server.member.password, 'the password');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
});

test.afterAll(async () => {
  for (const stop of stops) await stop();
});

test('C1 explicit: the disclosure first, then the translation, Show original and About translation', async () => {
  const body = spanish(1);
  await channel('case-one', body);
  await open('case-one');
  await choose(body, 'Translate');
  const sheet = page.getByRole('dialog', { name: 'Before you translate' });
  await expect(sheet).toContainText(provider.url.replace(/\/$/, ''));
  await expect(sheet).toContainText('The test provider keeps nothing.');
  expect(provider.count('translate'), 'nothing is sent before the disclosure is accepted').toBe(0);
  await sheet.getByRole('button', { name: 'Accept and translate' }).click();

  const shown = row(translated(body));
  await expect(shown.locator('.translation-what')).toHaveText('Translated from Spanish');
  await expect(shown.locator('.translated-body')).toHaveAttribute('lang', 'en');
  await shown.getByRole('button', { name: /^Show original of grace's message/ }).click();
  await expect(row(body).getByRole('button', { name: /^Show translation of grace's message/ })).toBeVisible();

  const about = row(body).getByRole('button', { name: 'About translation' });
  await about.click();
  await expect(page.getByRole('heading', { name: 'Language and translation' })).toBeFocused();
  await expect(page.getByRole('region', { name: 'Language and translation' })).toContainText(provider.url.replace(/\/$/, ''));
  await page.keyboard.press('Escape');
  await expect(about).toBeFocused();
});

test('C4 a delayed completion: the original readable, "Translating…" shown, and no scroll jump', async () => {
  // Enough rows that the one being read is well short of the end.
  const bodies = Array.from({ length: 60 }, (_, i) => spanish(100 + i));
  await channel('case-four', ...bodies);
  await open('case-four');
  await expect(row(bodies.at(-1) ?? '')).toBeVisible();
  provider.delayMs = 4_000;
  const target = bodies[10] ?? '';
  const reading = row(bodies[14] ?? '');
  await row(target).scrollIntoViewIfNeeded();
  await choose(target, 'Translate');
  await expect(row(target).getByText('Translating…')).toBeVisible();
  await expect(row(target).getByText(target)).toBeVisible();
  await reading.evaluate((el) => { el.scrollIntoView({ block: 'start' }); });
  const offset = async () => (await reading.boundingBox())?.y ?? Number.NaN;
  const before = await offset();
  await expect(row(target).getByText('Translating…'), 'still pending while the reader moves on').toHaveCount(1);
  await expect(row(translated(target))).toHaveCount(1);
  expect(Math.abs((await offset()) - before), 'the message being read stays where it was').toBeLessThanOrEqual(2);
  provider.delayMs = 0;
});

test('C5 access lost while pending: the view clears and nothing is shown later', async () => {
  const body = spanish(5);
  await channel('case-five', body);
  await open('case-five');
  provider.delayMs = 3_000;
  const calls = provider.calls.length;
  await choose(body, 'Translate');
  await expect(row(body).getByText('Translating…')).toBeVisible();
  await expect.poll(() => provider.calls.length).toBeGreaterThan(calls);
  await ok(server.operatorToken, 'DELETE', `/v1/channels/case-five/members/${String(reader)}`);
  await expect(row(body)).toHaveCount(0);
  await page.waitForTimeout(4_000);
  await expect(page.getByText(translated(body))).toHaveCount(0);
  provider.delayMs = 0;
});

test('C1 auto: messages are translated as they arrive, once it is turned on in Settings', async () => {
  const first = spanish(2);
  await channel('case-auto', first);
  await open('case-auto');
  await expect(row(first)).toBeVisible();
  await page.getByRole('button', { name: /^Settings/ }).click();
  const settings = page.getByRole('region', { name: 'Language and translation' });
  await settings.getByLabel('Translate messages automatically').check();
  await settings.getByRole('button', { name: 'Save' }).click();
  await expect(settings.getByRole('status')).toHaveText('Saved.');
  await page.getByRole('dialog', { name: 'Settings' }).getByRole('button', { name: 'Close' }).click();
  await expect(row(translated(first))).toBeVisible();
  const later = spanish(3);
  await post('case-auto', later);
  await expect(row(translated(later))).toBeVisible();
});

test('C3 provider down and the breaker open: one banner, originals readable, no calls while open', async () => {
  provider.status = 500;
  // The client waits about 40 s in all between its attempts. The page's clock
  // is moved instead: only its own timers, not main's or the server's.
  await page.clock.install();
  const bodies = Array.from({ length: 7 }, (_, i) => spanish(30 + i));
  await channel('case-three', ...bodies);
  const untouched = provider.calls.length;
  await open('case-three');
  for (const body of bodies) await expect(row(body).getByText(body)).toBeVisible();
  // Three attempts at each before the one banner.
  const banner = page.getByText('Translation is unavailable right now. Messages are shown as written.');
  await expect(async () => {
    await page.clock.runFor(5_000);
    await expect(banner).toHaveCount(1, { timeout: 500 });
  }).toPass({ timeout: 45_000 });
  for (const body of bodies) await expect(row(body).locator('.translation-line')).toHaveCount(0);
  const calls = provider.calls.length;
  expect(calls, 'the provider was tried').toBeGreaterThan(untouched);
  await page.waitForTimeout(3_000);
  expect(provider.calls.length, 'no provider calls while the breaker is open').toBe(calls);
});
