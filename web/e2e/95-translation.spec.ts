// Chat translation in a channel (issue #2837, docs/design/chat-translation.md
// §6, §8): the shared client cases C1-C8 in a real browser against a conchd of
// this spec's own with a fake LibreTranslate provider (translation-world.ts),
// and the bounded chat menu at phone sizes and text sizes (§6.3).
//
// The suite's shared conchd has no provider and keeps none: nothing it serves
// may change (ADR-002). The cases run in file order on one server (one
// worker); each has a reader and a channel of its own, and the last ones
// change the server's provider.
import type { BrowserContextOptions, Locator, Page, WebSocketRoute } from '@playwright/test';
import { translationSettingsV1, type TranslationPreferencesV1 } from '../src/schema/generated';
import { expect, messages, signIn, test } from './fixtures';
import { FakeProvider, TranslationServer } from './translation-world';
import { loadWorld } from './world';

let providerA: FakeProvider;
let providerB: FakeProvider;
let server: TranslationServer;
let author: { readonly id: number; readonly token: string };

test.beforeAll(async () => {
  providerA = await FakeProvider.start();
  providerB = await FakeProvider.start();
  server = await TranslationServer.start(loadWorld(), 'translation', providerA.url);
  author = await server.member('ada');
});

test.afterAll(async () => {
  await server.stop();
  await providerA.stop();
  await providerB.stop();
});

test.afterEach(() => {
  for (const fake of [providerA, providerB]) {
    fake.delayMs = 0;
    fake.status = 0;
    fake.down = false;
    fake.rules = [];
    fake.lang = 'es';
    fake.confidence = 95;
  }
});

let made = 0;
// A reader of a channel of their own, with the author in it too.
async function reader(secrets: string[], prefs?: Omit<TranslationPreferencesV1, 'disclosure_ack_provider_id'>): Promise<{ readonly name: string; readonly channel: string; readonly id: number; readonly token: string }> {
  made += 1;
  const name = `reader-${String(made)}-${String(Date.now() % 100_000)}`;
  const channel = `tr-${String(made)}-${String(Date.now() % 100_000)}`;
  const person = await server.member(name);
  secrets.push(person.token, server.operator, author.token);
  await server.channel(channel, [person.id, author.id]);
  if (prefs !== undefined) {
    const settings = await server.ok(person.token, 'GET', '/v1/translation/settings', translationSettingsV1);
    await server.ok(person.token, 'PUT', '/v1/translation/preferences', null, { ...prefs, disclosure_ack_provider_id: settings.provider_id });
  }
  return { name, channel, ...person };
}

async function open(page: Page, who: { readonly name: string; readonly channel: string; readonly token: string }): Promise<void> {
  await signIn(page, server, who.token, who.name);
  await page.getByRole('navigation', { name: 'Channels' }).getByRole('button', { name: who.channel, exact: true }).click();
}

const row = (page: Page, text: string): Locator => messages(page).locator('li.message').filter({ hasText: text });
const translated = (target: string, text: string) => `[${target}] ${text}`;

async function menuOf(page: Page, text: string): Promise<Locator> {
  const message = row(page, text);
  await message.hover();
  await message.getByRole('button', { name: /^More actions for ada's message/ }).click();
  return page.getByRole('menu', { name: /^More actions for ada's message/ });
}

async function choose(page: Page, text: string, item: string): Promise<void> {
  const menu = await menuOf(page, text);
  await menu.getByRole('menuitem', { name: item, exact: true }).click();
}

const spanish = (n: number) => `Hola amigos número ${String(n)}, ¿cómo están todos hoy?`;

test('C1 explicit: the disclosure first, then the translation, told apart by text, with Show original', async ({ meet, secrets }) => {
  const who = await reader(secrets);
  const body = spanish(1);
  await server.post(author.token, who.channel, body);
  const { page } = await meet();
  await open(page, who);
  await expect(row(page, body)).toBeVisible();

  // No provider work before anyone asks.
  const before = providerA.count('translate');
  await choose(page, body, 'Translate');
  const sheet = page.getByRole('dialog', { name: 'Before you translate' });
  await expect(sheet).toContainText(providerA.url.replace(/\/$/, ''));
  await expect(sheet).toContainText("run by this server's operator");
  await expect(sheet).toContainText('The test provider keeps nothing.');
  expect(providerA.count('translate')).toBe(before);
  await sheet.getByRole('button', { name: 'Accept and translate' }).click();

  const shown = row(page, translated('en', body));
  await expect(shown).toBeVisible({ timeout: 15_000 });
  await expect(shown.locator('.translation-what')).toHaveText('Translated from Spanish');
  await expect(shown.locator('.translated-body')).toHaveAttribute('lang', 'en');
  // Said once in the row's own polite status line (§6.4).
  await expect(shown.getByRole('status')).toHaveText('Translation ready');
  await shown.getByRole('button', { name: /^Show original of ada's message/ }).click();
  await expect(row(page, body).getByText(body)).toBeVisible();
  await expect(row(page, body).getByRole('button', { name: /^Show translation of ada's message/ })).toBeVisible();
});

// Save in Settings by the keyboard, then Escape (#3777): the focus stays on
// Save while it runs and after, so Escape still closes Settings. It runs in the
// test below because one more reader would pass the file's invite rate limit.
async function saveThenEscape(page: Page): Promise<void> {
  // The save is held, to see the button while it is busy.
  let release = (): void => undefined;
  const held = new Promise<void>((resolve) => {
    release = resolve;
  });
  let puts = 0;
  await page.route('**/v1/translation/preferences', async (route) => {
    if (route.request().method() === 'PUT') {
      puts += 1;
      await held;
    }
    await route.continue();
  });
  await page.getByRole('button', { name: 'Settings', exact: true }).click();
  const panel = page.getByRole('dialog', { name: 'Settings' });
  const section = panel.getByRole('region', { name: 'Language and translation' });
  await section.getByLabel('Preferred reading language').selectOption('fr');
  // The button reads "Saving…" while it runs.
  const save = section.getByRole('button', { name: /^Sav(e|ing…)$/ });
  const look = () => save.evaluate((el) => {
    const style = getComputedStyle(el);
    return { opacity: style.opacity, cursor: style.cursor, color: style.color, background: style.backgroundColor };
  });
  await save.focus();
  // How the button looks when it is `disabled`, which a busy one must match.
  await save.evaluate((el) => { el.setAttribute('disabled', ''); });
  const off = await look();
  await save.evaluate((el) => { el.removeAttribute('disabled'); });
  await save.focus();
  await page.keyboard.press('Enter');
  await expect(save).toHaveAttribute('aria-disabled', 'true');
  await expect(save).toBeFocused();
  await page.mouse.move(0, 0);
  await expect.poll(look).toEqual(off);
  await page.keyboard.press('Enter');
  release();
  await expect(section.getByText('Saved.')).toBeVisible();
  await expect(save).toBeFocused();
  expect(puts).toBe(1);
  await page.keyboard.press('Escape');
  await expect(panel).toBeHidden();
}

test('About translation opens the explanation in Settings and gives focus back, its line fits a phone (#2863), and Save keeps the focus (#3777)', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: false });
  const body = spanish(6);
  await server.post(author.token, who.channel, body);
  const { page } = await meet({ viewport: { width: 1440, height: 900 } });
  await open(page, who);
  await choose(page, body, 'Translate');
  const line = row(page, translated('en', body)).locator('.translation-line');
  const about = line.getByRole('button', { name: 'About translation' });
  // The least target, and how far a phone's reaches past the sign.
  for (const [width, height, target, past] of [[1440, 900, 24, 0], [360, 780, 44, 4]] as const) {
    await page.setViewportSize({ width, height });
    await expect(about).toBeVisible({ timeout: 15_000 });
    const drawn = await line.evaluate((el, [size, beyond]) => {
      const words = el.querySelector('.translation-what');
      const sign = el.querySelector('.translation-about');
      if (words === null || sign === null) throw new Error('no words or no sign');
      const s = sign.getBoundingClientRect();
      // The middle of each edge: a button's corners are round.
      const right = s.right + beyond;
      const middle = s.top + s.height / 2;
      const edges = [[right - size + 1, middle], [right - 1, middle], [right - size / 2, middle - size / 2 + 1], [right - size / 2, middle + size / 2 - 1]] as const;
      return { row: el.getBoundingClientRect().height, over: el.scrollWidth - el.clientWidth, cut: words.scrollWidth > words.clientWidth || words.scrollHeight > words.clientHeight + 1, missed: edges.filter(([x, y]) => !sign.contains(document.elementFromPoint(x, y))) };
    }, [target, past] as const);
    expect(drawn, `at ${String(width)} px`).toMatchObject({ over: 0, cut: false, missed: [] });
    expect(drawn.row, `one row at ${String(width)} px`).toBeLessThanOrEqual(45);
    await about.click();
    const heading = page.getByRole('heading', { name: 'Language and translation' });
    await expect(heading).toBeFocused();
    const section = page.getByRole('region', { name: 'Language and translation' });
    await expect(section).toContainText(providerA.url.replace(/\/$/, ''));
    await expect(section).toContainText("run by this server's operator");
    const head = await page.locator('#settings-panel .drawer-head').boundingBox();
    const at = await heading.boundingBox();
    if (head === null || at === null) throw new Error('no heading');
    expect(at.y, 'the heading is not under the drawer’s own').toBeGreaterThanOrEqual(head.y + head.height);
    expect(at.y, 'and near the top, with the explanation below it').toBeLessThan(height / 3);
    await page.keyboard.press('Escape');
    await expect(about).toBeFocused();
  }
  await page.setViewportSize({ width: 1440, height: 900 });
  await saveThenEscape(page);
});

test('C1 auto: messages in view are translated as they arrive; the reader’s own language is left as written', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: true, never_translate: ['en'] });
  providerA.rules = [{ match: 'Good morning', lang: 'en', confidence: 98 }];
  const first = spanish(2);
  await server.post(author.token, who.channel, first);
  await server.post(author.token, who.channel, 'Good morning everyone, the build is green.');
  const { page } = await meet();
  await open(page, who);
  await expect(row(page, translated('en', first))).toBeVisible({ timeout: 15_000 });
  const later = spanish(3);
  await server.post(author.token, who.channel, later);
  await expect(row(page, translated('en', later))).toBeVisible({ timeout: 15_000 });
  const english = row(page, 'Good morning everyone, the build is green.');
  await expect(english).toBeVisible();
  await expect(english.locator('.translation-line')).toHaveCount(0);
  // Auto translations are not announced.
  await expect(messages(page).locator('li.message [role="status"]')).toHaveCount(0);
});

test('C2 fallbacks: uncertain, unsupported, already in the target, and Translate to… a language not to translate', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: true, never_translate: ['en', 'es'] });
  providerA.rules = [
    { match: 'jajaja', lang: 'es', confidence: 40 },
    { match: 'こんにちは', lang: 'ja', confidence: 99 },
    { match: 'Plain English', lang: 'en', confidence: 99 },
  ];
  const unsure = 'jajaja que bueno lo de ayer amigos';
  const japanese = 'こんにちは皆さん、今日はいい天気ですね';
  const english = 'Plain English words for the meeting notes';
  const mine = spanish(4);
  for (const body of [unsure, japanese, english, mine]) await server.post(author.token, who.channel, body);
  const { page } = await meet();
  await open(page, who);
  await expect(row(page, mine)).toBeVisible();
  // Auto leaves uncertain and "don't translate" messages as written, with no line.
  await page.waitForTimeout(2_000);
  for (const body of [unsure, mine]) await expect(row(page, body).locator('.translation-line')).toHaveCount(0);
  // An explicit request ignores the threshold.
  await choose(page, unsure, 'Translate');
  await expect(row(page, translated('en', unsure))).toBeVisible({ timeout: 15_000 });
  await choose(page, japanese, 'Translate');
  await expect(row(page, japanese).locator('.translation-line')).toHaveText("Can't translate from Japanese", { timeout: 15_000 });
  await choose(page, english, 'Translate');
  await expect(row(page, english).locator('.translation-line')).toContainText("Looks like it's already in English", { timeout: 15_000 });
  // Translate to… French, on a Spanish message the reader keeps as written.
  await choose(page, mine, 'Translate to…');
  const sheet = page.getByRole('dialog', { name: 'Translate to…' });
  await sheet.getByLabel('Find a language').fill('Fre');
  await sheet.getByRole('button', { name: 'French', exact: true }).click();
  await expect(row(page, translated('fr', mine))).toBeVisible({ timeout: 15_000 });
});

test('C4 a delayed completion: the original readable, "Translating…" shown, and no scroll jump', async ({ meet, secrets }) => {
  const who = await reader(secrets);
  // Rows enough that the reading row, scrolled to the top, leaves the log well short
  // of its end: the "Jump to latest" pill takes a row (#2684), so a reading row near
  // the end would shift when the pill goes.
  const bodies = Array.from({ length: 60 }, (_, i) => spanish(100 + i));
  const last = bodies[bodies.length - 1] ?? '';
  for (const body of bodies) await server.post(author.token, who.channel, body);
  const { page } = await meet({ viewport: { width: 1280, height: 700 } });
  await open(page, who);
  await expect(row(page, last)).toBeVisible();
  // Accept the disclosure once, on a message that is not under test.
  await choose(page, last, 'Translate');
  await page.getByRole('dialog', { name: 'Before you translate' }).getByRole('button', { name: 'Accept and translate' }).click();
  await expect(row(page, translated('en', last))).toBeVisible({ timeout: 15_000 });

  providerA.delayMs = 5_000;
  const target = bodies[10] ?? '';
  const reading = bodies[14] ?? '';
  await row(page, target).scrollIntoViewIfNeeded();
  await choose(page, target, 'Translate');
  await expect(row(page, target).getByText('Translating…')).toBeVisible();
  await expect(row(page, target).getByText(target)).toBeVisible();
  // The reader moves on: the translated message ends up above the view.
  await row(page, reading).evaluate((el) => { el.scrollIntoView({ block: 'start' }); });
  const log = messages(page);
  const offset = async () => (await row(page, reading).boundingBox())?.y ?? Number.NaN;
  expect(await log.evaluate((el) => el.scrollHeight - el.scrollTop - el.clientHeight), 'the reading row is well short of the log end').toBeGreaterThan(100);
  const before = await offset();
  expect(await log.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
  await expect(row(page, translated('en', target))).toHaveCount(1, { timeout: 15_000 });
  expect(Math.abs((await offset()) - before), 'the message being read stays where it was').toBeLessThanOrEqual(2);
});

test('C5 access lost while pending: the view clears and nothing is shown later', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: false });
  const body = spanish(5);
  await server.post(author.token, who.channel, body);
  const { page } = await meet();
  await open(page, who);
  providerA.delayMs = 5_000;
  await choose(page, body, 'Translate');
  await expect(row(page, body).getByText('Translating…')).toBeVisible();
  await server.ok(server.operator, 'DELETE', `/v1/channels/${encodeURIComponent(who.channel)}/members/${String(who.id)}`, null);
  await expect(row(page, body)).toHaveCount(0, { timeout: 15_000 });
  await page.waitForTimeout(7_000);
  await expect(page.getByText(translated('en', body))).toHaveCount(0);
});

// The person socket of one page, with a switch that drops translation_ready
// frames and a cut that closes it: a frame missed, then a reconnect.
async function routePerson(page: Page): Promise<{ drop: boolean; readonly dropped: string[]; cut: () => void }> {
  const state: { drop: boolean; readonly dropped: string[]; cut: () => void } = { drop: false, dropped: [], cut: () => undefined };
  let current: WebSocketRoute | null = null;
  await page.routeWebSocket(/\/v1\/events\/person\/ws(?:\?|$)/, (socket) => {
    current = socket;
    const upstream = socket.connectToServer();
    upstream.onMessage((message) => {
      if (state.drop && typeof message === 'string' && message.includes('conch.translation_ready.v1')) {
        state.dropped.push(message);
        return;
      }
      socket.send(message);
    });
  });
  state.cut = () => { void current?.close({ code: 1006 }).catch(() => undefined); };
  return state;
}

test('C8 a missed frame after reconnect: the retained outcome is asked again, free, and a cached failure keeps its reason', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: false });
  const body = spanish(8);
  const failing = 'Este mensaje fallará en el proveedor de traducción';
  await server.post(author.token, who.channel, body);
  await server.post(author.token, who.channel, failing);
  const { page } = await meet();
  const person = await routePerson(page);
  await open(page, who);
  person.drop = true;
  providerA.delayMs = 1_000;
  await choose(page, body, 'Translate');
  await expect.poll(() => person.dropped.length, { timeout: 15_000 }).toBe(1);
  await expect(row(page, body).getByText('Translating…')).toBeVisible();
  const calls = providerA.count('translate');

  // The failing one: a 500 from the provider, its frame missed too.
  providerA.delayMs = 0;
  providerA.status = 500;
  await choose(page, failing, 'Translate');
  await expect.poll(() => person.dropped.length, { timeout: 15_000 }).toBe(2);
  const firstReason = (JSON.parse(person.dropped[1] ?? '{}') as { translation?: { reason?: string } }).translation?.reason;
  expect(firstReason).toBeDefined();
  providerA.status = 0;
  const detects = providerA.count('detect');

  person.drop = false;
  const again = page.waitForResponse((r) => r.url().includes('/translations') && r.request().method() === 'POST', { timeout: 30_000 });
  person.cut();
  await again;
  await expect(row(page, translated('en', body))).toBeVisible({ timeout: 30_000 });
  await expect(row(page, failing).locator('.translation-line')).toContainText("Couldn't translate", { timeout: 30_000 });
  // Inside the recovery window both were answered from their records: no new provider work.
  expect(providerA.count('translate')).toBe(calls);
  expect(providerA.count('detect')).toBe(detects);
  const replies = await page.evaluate(() => performance.getEntriesByType('resource').filter((e) => e.name.includes('/translations')).length);
  expect(replies).toBeGreaterThanOrEqual(3);
});

test('C6 by the server switch: pending and shown translations are dropped, and the items go', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: false });
  const shownBody = spanish(6);
  const pendingBody = spanish(7);
  await server.post(author.token, who.channel, shownBody);
  await server.post(author.token, who.channel, pendingBody);
  const { page } = await meet();
  await open(page, who);
  await choose(page, shownBody, 'Translate');
  await expect(row(page, translated('en', shownBody))).toBeVisible({ timeout: 15_000 });
  providerA.delayMs = 5_000;
  await choose(page, pendingBody, 'Translate');
  await expect(row(page, pendingBody).getByText('Translating…')).toBeVisible();
  await server.switch(false);
  try {
    await expect(row(page, shownBody).getByText(shownBody)).toBeVisible({ timeout: 15_000 });
    await expect(page.getByText(translated('en', shownBody))).toHaveCount(0);
    await expect(row(page, pendingBody).getByText('Translating…')).toHaveCount(0);
    const menu = await menuOf(page, shownBody);
    await expect(menu.getByRole('menuitem', { name: 'Translate', exact: true })).toHaveCount(0);
    await expect(menu.getByRole('menuitem', { name: 'Translate to…' })).toHaveCount(0);
    await page.keyboard.press('Escape');
    await page.waitForTimeout(6_000);
    await expect(page.getByText(translated('en', pendingBody))).toHaveCount(0);
  } finally {
    await server.switch(true);
  }
});

// @heavy (docs/testing.md): about 46 s, most of it waiting for auto mode's
// attempts to fail into the banner and the breaker to stay shut; the rest of
// the file fits the pull request budget without it.
test('C3 provider down and the breaker open: one banner, originals readable, no calls while open', { tag: '@heavy' }, async ({ meet, secrets }) => {
  try {
    const who = await reader(secrets, { target: 'en', auto: true, never_translate: ['en'] });
    providerA.status = 500;
    const bodies = Array.from({ length: 7 }, (_, i) => spanish(30 + i));
    for (const body of bodies) await server.post(author.token, who.channel, body);
    const { page } = await meet();
    await open(page, who);
    for (const body of bodies) await expect(row(page, body).getByText(body)).toBeVisible();
    await expect(page.getByText('Translation is unavailable right now. Messages are shown as written.')).toHaveCount(1, { timeout: 45_000 });
    for (const body of bodies) await expect(row(page, body).locator('.translation-line')).toHaveCount(0);
    // The breaker is open: nothing reaches the provider while it is.
    const calls = providerA.calls.length;
    await page.waitForTimeout(5_000);
    expect(providerA.calls.length, 'no provider calls while the breaker is open').toBe(calls);
    // The banner sits under the header and leaves the composer uncovered.
    const banner = await page.locator('.translation-unavailable').boundingBox();
    const composer = await page.locator('form.composer').boundingBox();
    if (banner === null || composer === null) throw new Error('no banner or composer');
    expect(banner.y + banner.height).toBeLessThanOrEqual(composer.y);
  } finally {
    // The breaker this opened outlasts the tests after it; it is in memory,
    // as every conchd limit is, so a fresh process closes it.
    providerA.status = 0;
    await server.restart(providerA.url);
  }
});

test('C6 by a provider change, A to B and back to A while away: everything is dropped; C7 the disclosure again before anything is translated', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: false });
  const body = spanish(9);
  const pendingBody = spanish(10);
  await server.post(author.token, who.channel, body);
  await server.post(author.token, who.channel, pendingBody);
  const { page } = await meet();
  await open(page, who);
  await choose(page, body, 'Translate');
  await expect(row(page, translated('en', body))).toBeVisible({ timeout: 15_000 });
  providerA.delayMs = 8_000;
  await choose(page, pendingBody, 'Translate');
  await expect(row(page, pendingBody).getByText('Translating…')).toBeVisible();

  // A to B and back to A while the page cannot reach the server.
  await page.context().setOffline(true);
  await server.restart(providerB.url);
  await server.restart(providerA.url);
  await page.context().setOffline(false);
  await expect(page.getByText(translated('en', body))).toHaveCount(0, { timeout: 30_000 });
  await expect(row(page, body).getByText(body)).toBeVisible();
  await expect(row(page, pendingBody).getByText('Translating…')).toHaveCount(0);

  // Now to B with the page connected: C7, the new endpoint is disclosed and
  // nothing is translated until it is accepted.
  await server.restart(providerB.url);
  await expect(page.getByRole('status', { name: 'Status' })).toContainText('Connected', { timeout: 30_000 });
  const bCalls = providerB.count('detect') + providerB.count('translate');
  await choose(page, body, 'Translate');
  const sheet = page.getByRole('dialog', { name: 'Before you translate' });
  await expect(sheet).toContainText(providerB.url.replace(/\/$/, ''), { timeout: 15_000 });
  expect(providerB.count('detect') + providerB.count('translate')).toBe(bCalls);
  await sheet.getByRole('button', { name: 'Accept and translate' }).click();
  await expect(row(page, translated('en', body))).toBeVisible({ timeout: 15_000 });
  expect(providerB.count('translate')).toBeGreaterThan(0);  // The tests after this one drive provider A.
  await server.restart(providerA.url);
});

// The bounded chat menu (§6.3) at phone sizes, at 100 % and 200 % text.
const menuSizes: readonly (readonly [string, BrowserContextOptions, string | undefined])[] = [
  ['360×640 at 100%', { viewport: { width: 360, height: 640 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true }, undefined],
  ['360×640 at 200%', { viewport: { width: 360, height: 640 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true }, '32px'],
  ['320×568 at 100%', { viewport: { width: 320, height: 568 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true }, undefined],
  ['320×568 at 200%', { viewport: { width: 320, height: 568 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true }, '32px'],
];

async function expectBounded(page: Page, menu: Locator, where: string): Promise<void> {
  const box = await menu.boundingBox();
  const composer = await page.locator('form.composer').boundingBox();
  if (box === null || composer === null) throw new Error(`${where}: no menu or composer`);
  expect(box.y + box.height, `${where}: the sheet's bottom edge is at or above the composer's top edge`).toBeLessThanOrEqual(composer.y + 0.5);
  expect(box.y, `${where}: the sheet starts on the screen`).toBeGreaterThanOrEqual(-0.5);
  // The composer is whole above the phone's view tabs, at 200 % text too
  // (issue #2861), and a tap at its centre reaches it.
  const tabs = await page.getByRole('navigation', { name: 'Main navigation' }).boundingBox();
  if (tabs === null) throw new Error(`${where}: no view tabs`);
  expect(composer.y + composer.height, `${where}: the composer ends at or above the view tabs`).toBeLessThanOrEqual(tabs.y + 0.5);
  const hit = await page.evaluate(({ x, y }) => document.elementFromPoint(x, y)?.closest('form.composer') != null, { x: composer.x + composer.width / 2, y: composer.y + composer.height / 2 });
  expect(hit, `${where}: elementFromPoint at the composer's centre is the composer`).toBe(true);
}

// Every item can be brought into the menu's box by a touch scroll, and by the keyboard.
async function expectReachable(page: Page, menu: Locator, where: string): Promise<void> {
  const items = menu.getByRole('menuitem');
  const count = await items.count();
  const cdp = await page.context().newCDPSession(page);
  try {
    const box = await menu.boundingBox();
    if (box === null) throw new Error(`${where}: no menu`);
    await menu.evaluate((el) => { el.scrollTop = 0; });
    for (let i = 0; i < count; i++) {
      const item = items.nth(i);
      for (let tries = 0; tries < 12; tries++) {
        const visible = await item.evaluate((el) => {
          const r = el.getBoundingClientRect();
          const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
          return hit !== null && el.contains(hit);
        });
        if (visible) break;
        // A finger drag up the menu, a third of its height.
        const x = Math.round(box.x + box.width / 2);
        const from = Math.round(box.y + box.height * 0.75);
        const to = Math.round(box.y + box.height * 0.42);
        await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x, y: from }] });
        for (let step = 1; step <= 8; step++) await cdp.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: [{ x, y: Math.round(from + ((to - from) * step) / 8) }] });
        await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
        await page.waitForTimeout(150);
      }
      expect(await item.evaluate((el) => {
        const r = el.getBoundingClientRect();
        const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
        return hit !== null && el.contains(hit);
      }), `${where}: item ${String(i + 1)} of ${String(count)} reachable by touch scroll`).toBe(true);
    }
  } finally {
    await cdp.detach();
  }
  await items.first().focus();
  await page.keyboard.press('End');
  const last = items.nth(count - 1);
  await expect(last, `${where}: End reaches the last item`).toBeFocused();
  expect(await last.evaluate((el) => {
    const r = el.getBoundingClientRect();
    const m = el.closest('[role="menu"]')?.getBoundingClientRect();
    return m !== undefined && r.top >= m.top - 0.5 && r.bottom <= m.bottom + 0.5;
  }), `${where}: the last item is scrolled into view`).toBe(true);
  await page.keyboard.press('Home');
  await expect(items.first()).toBeFocused();
}

// moreOf opens a message's menu from the keyboard: at 200 % text on a phone
// the log is a few lines tall and "Jump to first unread" covers most of it,
// so a tap on the message's button would land on that instead.
async function moreOf(page: Page, text: string): Promise<Locator> {
  const button = row(page, text).getByRole('button', { name: /^More actions for ada's message/ });
  await button.focus();
  await page.keyboard.press('Enter');
  const menu = page.getByRole('menu');
  await expect(menu).toBeVisible();
  return menu;
}

for (const [size, options, rootFont] of menuSizes) {
  test(`the bounded chat menu sits above the composer at ${size}, and every item is reachable, also after its items change while open`, async ({ meet, secrets }) => {
    const who = await reader(secrets, { target: 'en', auto: false });
    const body = spanish(50);
    const other = spanish(51);
    test.setTimeout(180_000);
    await server.post(author.token, who.channel, body);
    await server.post(author.token, who.channel, other);
    for (let i = 0; i < 4; i++) await server.post(author.token, who.channel, `Filler line ${String(i)}, so the messages under test sit mid-log.`);
    const { page } = await meet(options);
    if (rootFont !== undefined) {
      await page.addInitScript((font) => {
        const sheet = new CSSStyleSheet();
        sheet.replaceSync(`html:root { font-size: ${font}; }`);
        document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
      }, rootFont);
    }
    await signIn(page, server, who.token, who.name);
    await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Channels' }).click();
    await page.getByRole('navigation', { name: 'Channels' }).getByRole('button', { name: who.channel, exact: true }).click();
    await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Chat' }).click();
    await expect(row(page, 'Filler line 3')).toBeVisible();

    // A translated message: the menu with every translation item.
    await (await moreOf(page, body)).getByRole('menuitem', { name: 'Translate', exact: true }).click();
    await expect(row(page, translated('en', body))).toBeVisible({ timeout: 15_000 });
    const menu = await moreOf(page, translated('en', body));
    await expect(menu.getByRole('menuitem', { name: 'Copy original' })).toHaveCount(1);
    await expectBounded(page, menu, size);
    await expectReachable(page, menu, size);
    await page.keyboard.press('Escape');

    // Items change while open: Translate becomes Show original under the reader's finger.
    providerA.delayMs = 6_000;
    await (await moreOf(page, other)).getByRole('menuitem', { name: 'Translate', exact: true }).click();
    await expect(row(page, other).getByText('Translating…')).toBeVisible();
    const changing = await moreOf(page, other);
    await expect(changing.getByRole('menuitem', { name: 'Show original' })).toHaveCount(0);
    await expect(changing.getByRole('menuitem', { name: 'Show original' })).toHaveCount(1, { timeout: 15_000 });
    await expectBounded(page, changing, `${size}, after the items changed`);
    await expectReachable(page, changing, `${size}, after the items changed`);
  });
}

// A message's menu in search results on a phone (the review of #2837): the
// conversation and its composer are hidden while search is open, and the
// menu keeps its plain placement, usable, not bounded to nothing.
test('a message menu in search results at 390×844 is on screen and usable', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: false });
  const tag = `searchable${String(Date.now() % 100_000)}`;
  await server.post(author.token, who.channel, `${spanish(60)} ${tag}`);
  const { page } = await meet({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true });
  await signIn(page, server, who.token, who.name);
  await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Channels' }).click();
  await page.getByRole('navigation', { name: 'Channels' }).getByRole('button', { name: who.channel, exact: true }).click();
  await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Chat' }).click();
  await page.getByRole('button', { name: 'Search', exact: true }).click();
  await page.getByRole('searchbox', { name: `Messages in #${who.channel}` }).fill(tag);
  await page.getByRole('button', { name: 'Search', exact: true }).click();
  const result = page.getByRole('list', { name: 'Search results' }).getByRole('listitem').first();
  await expect(result).toContainText(tag);
  await result.getByRole('button', { name: /^More actions for ada's message/ }).click();
  const menu = page.getByRole('menu');
  await expect(menu).toBeVisible();
  expect(await menu.evaluate((el) => el.classList.contains('chat-sheet'))).toBe(false);
  const box = await menu.boundingBox();
  if (box === null) throw new Error('no menu box');
  expect(box.height, 'the menu has room').toBeGreaterThan(40);
  const items = menu.getByRole('menuitem');
  const count = await items.count();
  expect(count).toBeGreaterThan(1);
  for (let i = 0; i < count; i++) {
    const item = items.nth(i);
    await item.scrollIntoViewIfNeeded();
    expect(await item.evaluate((el) => {
      const r = el.getBoundingClientRect();
      const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      return hit !== null && el.contains(hit);
    }), `item ${String(i + 1)} of ${String(count)} can be tapped`).toBe(true);
  }
  await items.filter({ hasText: 'Translate' }).first().click();
  await expect(page.getByRole('list', { name: 'Search results' }).getByText(`[en] ${spanish(60)} ${tag}`)).toBeVisible({ timeout: 15_000 });
});
