// Chat translation in direct messages (issue #2838, docs/design/
// chat-translation.md §6.3, §8): the client cases C1, C3, C5 and C6 of
// 95-translation.spec.ts in a conversation of two, and whose menu has what.
// The same world: a conchd of this spec's own with a fake LibreTranslate
// provider (translation-world.ts). Each case has a reader of its own; ada
// writes to them.
import type { Locator, Page } from '@playwright/test';
import { openDMResponseV1, postDMMessageResponseV1, translationSettingsV1, type TranslationPreferencesV1 } from '../src/schema/generated';
import { expect, signIn, test } from './fixtures';
import { FakeProvider, TranslationServer } from './translation-world';
import { loadWorld } from './world';

let provider: FakeProvider;
let server: TranslationServer;
let ada: { readonly id: number; readonly token: string };

test.beforeAll(async () => {
  provider = await FakeProvider.start();
  server = await TranslationServer.start(loadWorld(), 'dm-translation', provider.url);
  ada = await server.member('ada');
});

test.afterAll(async () => {
  await server.stop();
  await provider.stop();
});

test.afterEach(() => {
  provider.delayMs = 0;
  provider.status = 0;
  provider.rules = [];
});

interface Reader {
  readonly name: string;
  readonly id: number;
  readonly token: string;
  // ada writes to them.
  readonly say: (body: string) => Promise<void>;
}

let made = 0;
async function reader(secrets: string[], prefs?: Omit<TranslationPreferencesV1, 'disclosure_ack_provider_id'>): Promise<Reader> {
  made += 1;
  const name = `friend-${String(made)}-${String(Date.now() % 100_000)}`;
  const person = await server.member(name);
  secrets.push(person.token, server.operator, ada.token);
  // The two share a channel, so that one may message the other.
  await server.channel(`dmtr-${String(made)}-${String(Date.now() % 100_000)}`, [person.id, ada.id]);
  if (prefs !== undefined) {
    const settings = await server.ok(person.token, 'GET', '/v1/translation/settings', translationSettingsV1);
    await server.ok(person.token, 'PUT', '/v1/translation/preferences', null, { ...prefs, disclosure_ack_provider_id: settings.provider_id });
  }
  const { conversation } = await server.ok(ada.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: person.id });
  let sent = 0;
  const say = async (body: string): Promise<void> => {
    sent += 1;
    await server.ok(ada.token, 'POST', `/v1/dms/${String(conversation.id)}/messages`, postDMMessageResponseV1, { body, client_nonce: `dmtr-${String(sent)}` });
  };
  return { name, ...person, say };
}

const transcript = (page: Page): Locator => page.getByRole('region', { name: 'Conversation with ada' });
const log = (page: Page): Locator => transcript(page).getByRole('log', { name: 'Messages' });
const row = (page: Page, text: string): Locator => log(page).locator('li.message').filter({ hasText: text });
const translated = (text: string) => `[en] ${text}`;
const spanish = (n: number) => `Hola amiga número ${String(n)}, ¿cómo están todos hoy?`;

async function open(page: Page, who: Reader): Promise<void> {
  await signIn(page, server, who.token, who.name);
  await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: /^ada\b/ }).click();
  await expect(log(page)).toBeVisible();
}

async function menuOf(page: Page, text: string): Promise<Locator> {
  const message = row(page, text);
  await message.hover();
  await message.getByRole('button', { name: /^More actions for / }).click();
  return page.getByRole('menu');
}

async function choose(page: Page, text: string, item: string): Promise<void> {
  await (await menuOf(page, text)).getByRole('menuitem', { name: item, exact: true }).click();
}

test('C1 explicit in a DM: the disclosure first, then the translation with Show original; Edit and Remove stay on one’s own', async ({ meet, secrets }) => {
  const who = await reader(secrets);
  const body = spanish(1);
  await who.say(body);
  const { page } = await meet();
  await open(page, who);
  await expect(row(page, body)).toBeVisible();

  const menu = await menuOf(page, body);
  await expect(menu).toHaveAccessibleName(/^More actions for ada's message from /);
  await expect(menu.getByRole('menuitem')).toHaveText(['Translate', 'Translate to…', 'Copy text']);
  const before = provider.count('translate');
  await menu.getByRole('menuitem', { name: 'Translate', exact: true }).click();
  const sheet = page.getByRole('dialog', { name: 'Before you translate' });
  await expect(sheet).toContainText(provider.url.replace(/\/$/, ''));
  expect(provider.count('translate')).toBe(before);
  await sheet.getByRole('button', { name: 'Accept and translate' }).click();

  const shown = row(page, translated(body));
  await expect(shown).toBeVisible({ timeout: 15_000 });
  await expect(shown.locator('.translation-what')).toHaveText('Translated from Spanish');
  await expect(shown.locator('.translated-body')).toHaveAttribute('lang', 'en');
  await expect(shown.getByRole('status')).toHaveText('Translation ready');
  // The sheet hands focus back to the message's own button.
  await expect(shown.getByRole('button', { name: /^More actions for ada's message/ })).toBeFocused();
  await shown.getByRole('button', { name: /^Show original of ada's message/ }).click();
  await expect(row(page, body).getByText(body, { exact: true })).toBeVisible();
  await expect(row(page, body).getByRole('button', { name: /^Show translation of ada's message/ })).toBeVisible();

  const mine = 'Todo bien, gracias por preguntar';
  await transcript(page).getByLabel('Message to ada').fill(mine);
  await transcript(page).getByRole('button', { name: 'Send', exact: true }).click();
  await expect(row(page, mine).getByRole('button', { name: /^More actions for your message/ })).toBeVisible();
  await expect((await menuOf(page, mine)).getByRole('menuitem')).toHaveText(['Edit', 'Remove']);
});

test('C1 auto in a DM: ada’s messages are translated as they arrive, the reader’s own never, and the end stays in view', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: true, never_translate: ['en'] });
  for (let i = 0; i < 12; i++) await who.say(spanish(100 + i));
  // On a phone, where a long conversation scrolls in its log. In a wide
  // window it makes the page taller instead.
  const { page } = await meet({ viewport: { width: 390, height: 844 } });
  await signIn(page, server, who.token, who.name);
  await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Channels' }).click();
  await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: /^ada\b/ }).click();
  await expect(row(page, translated(spanish(111)))).toBeVisible({ timeout: 15_000 });
  const mine = 'Mis propias palabras quedan como están';
  await transcript(page).getByLabel('Message to ada').fill(mine);
  await transcript(page).getByRole('button', { name: 'Send', exact: true }).click();
  await expect(row(page, mine)).toBeVisible();
  const later = spanish(3);
  await who.say(later);
  await expect(row(page, translated(later))).toBeVisible({ timeout: 15_000 });
  await expect(row(page, mine).locator('.translation-line')).toHaveCount(0);
  expect(provider.calls.some((c) => c.q.some((q) => q.includes(mine))), 'the reader’s own words reach no provider').toBe(false);
  // The last row grew by its translation line, which is in view.
  const at = await log(page).evaluate((el) => ({ scrolled: el.scrollTop, below: el.scrollHeight - el.clientHeight - el.scrollTop }));
  expect(at.scrolled, 'the log is long enough to scroll').toBeGreaterThan(0);
  expect(at.below).toBeLessThanOrEqual(1);
});

// Access to a conversation of one's own ends with the account's.
test('C5 access lost while pending in a DM: the view clears and nothing is shown later', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: false });
  const body = spanish(5);
  await who.say(body);
  const { page } = await meet();
  await open(page, who);
  provider.delayMs = 5_000;
  await choose(page, body, 'Translate');
  await expect(row(page, body).getByText('Translating…')).toBeVisible();
  await server.ok(server.operator, 'POST', `/v1/principals/${String(who.id)}/disable`, null);
  await expect(row(page, body)).toHaveCount(0, { timeout: 15_000 });
  await page.waitForTimeout(7_000);
  await expect(page.getByText(translated(body))).toHaveCount(0);
});

// An open page is not told of the switch: it learns of it with its next
// snapshot. What it asked for before must not come all the same.
test('C5 direct messages switched off while pending: the original stays, nothing is shown later, and the menu goes', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: false });
  const body = spanish(6);
  await who.say(body);
  const { page } = await meet();
  await open(page, who);
  provider.delayMs = 3_000;
  await choose(page, body, 'Translate');
  await expect(row(page, body).getByText('Translating…')).toBeVisible();
  const allow = (on: boolean) => server.ok(server.operator, 'PUT', `/v1/principals/${String(who.id)}/dm-permission`, null, { dm_allowed: on });
  await allow(false);
  await page.waitForTimeout(6_000);
  await expect(row(page, body).getByText(body, { exact: true })).toBeVisible();
  await expect(page.getByText(translated(body))).toHaveCount(0);
  const reopen = async () => {
    await page.reload();
    await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: /^ada\b/ }).click();
    await expect(row(page, body).getByText(body, { exact: true })).toBeVisible({ timeout: 15_000 });
  };
  await reopen();
  await expect(transcript(page).getByText('Direct messages are off.')).toBeVisible();
  await expect(row(page, body).getByRole('button')).toHaveCount(0);
  provider.delayMs = 0;
  await allow(true);
  await reopen();
  await choose(page, body, 'Translate');
  await expect(row(page, translated(body))).toBeVisible({ timeout: 15_000 });
});

test('C6 by the server switch in a DM: pending and shown translations are dropped, and the menu goes', async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: false });
  const shownBody = spanish(7);
  const pendingBody = spanish(8);
  await who.say(shownBody);
  await who.say(pendingBody);
  const { page } = await meet();
  await open(page, who);
  await choose(page, shownBody, 'Translate');
  await expect(row(page, translated(shownBody))).toBeVisible({ timeout: 15_000 });
  provider.delayMs = 5_000;
  await choose(page, pendingBody, 'Translate');
  await expect(row(page, pendingBody).getByText('Translating…')).toBeVisible();
  await server.switch(false);
  try {
    await expect(row(page, shownBody).getByText(shownBody, { exact: true })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByText(translated(shownBody))).toHaveCount(0);
    await expect(row(page, pendingBody).getByText('Translating…')).toHaveCount(0);
    await expect(log(page).getByRole('button', { name: /^More actions/ })).toHaveCount(0);
    await page.waitForTimeout(6_000);
    await expect(page.getByText(translated(pendingBody))).toHaveCount(0);
  } finally {
    await server.switch(true);
  }
});

// @heavy (docs/testing.md): auto mode's attempts fail into the banner, as in
// 95-translation.spec.ts. It is the last test, as the breaker it opens lasts.
test('C3 provider down in a DM: one banner, originals readable, no calls while the breaker is open', { tag: '@heavy' }, async ({ meet, secrets }) => {
  const who = await reader(secrets, { target: 'en', auto: true, never_translate: ['en'] });
  provider.status = 500;
  const bodies = Array.from({ length: 7 }, (_, i) => spanish(30 + i));
  for (const body of bodies) await who.say(body);
  const { page } = await meet();
  await open(page, who);
  for (const body of bodies) await expect(row(page, body).getByText(body, { exact: true })).toBeVisible();
  await expect(page.getByText('Translation is unavailable right now. Messages are shown as written.')).toHaveCount(1, { timeout: 45_000 });
  for (const body of bodies) await expect(row(page, body).locator('.translation-line')).toHaveCount(0);
  const calls = provider.calls.length;
  await page.waitForTimeout(5_000);
  expect(provider.calls.length, 'no provider calls while the breaker is open').toBe(calls);
  const banner = await page.locator('.translation-unavailable').boundingBox();
  const composer = await transcript(page).locator('form.composer').boundingBox();
  if (banner === null || composer === null) throw new Error('no banner or composer');
  expect(banner.y + banner.height).toBeLessThanOrEqual(composer.y);
});
