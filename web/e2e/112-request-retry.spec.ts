import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';
import { translationPreferencesV1, translationSettingsV1 } from '../src/schema/generated';
import { makeChannel, memberOf, post } from './api';
import { expect, openChannel, signIn, test } from './fixtures';
import { FakeProvider, TranslationServer } from './translation-world';
import { ok, principalId, type World } from './world';

test.use({ viewport: { width: 390, height: 844 } });

function held() {
  let release!: () => void;
  const answer = new Promise<void>((resolve) => { release = resolve; });
  return { answer, release };
}

const stamp = () => `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;

async function sharedRoom(world: World, secrets: string[], room: string) {
  const name = `retry-${stamp()}`;
  const { principal } = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name });
  const { token } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(principal.id)}/credentials`, createCredentialResponseV1, { label: name });
  secrets.push(token);
  const other = await principalId(world, world.tokens.browser);
  await makeChannel(world, room);
  await memberOf(world, room, principal.id, true);
  await memberOf(world, room, other, true);
  return { name, token, other };
}

test('a translation save confirms the sent language and leaves a later edit unsaved', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const provider = await FakeProvider.start();
  try {
    const server = await TranslationServer.start(world, 'translation-retry', provider.url);
    try {
      const name = `retry-${stamp()}`;
      const person = await server.member(name);
      secrets.push(person.token, server.operator);
      await server.channel('retry', [person.id]);
      const path = '/v1/translation/preferences';
      const config = await server.ok(person.token, 'GET', '/v1/translation/settings', translationSettingsV1);
      await server.ok(person.token, 'PUT', path, null, { target: 'en', auto: false, never_translate: ['en'], disclosure_ack_provider_id: config.provider_id });
      const { page } = await meet();
      await signIn(page, server, person.token, name);
      await page.getByRole('button', { name: /^Settings(?:, signed in as .+)?$/ }).click();
      const section = page.getByRole('region', { name: 'Language and translation' });
      const language = section.getByLabel('Preferred reading language');
      await expect(language).toHaveValue('en');
      const save = section.getByRole('button', { name: 'Save', exact: true });
      const writing = (url: URL) => url.pathname === path;
      const hold = held();
      await page.route(writing, async (route) => {
        if (route.request().method() === 'PUT') await hold.answer;
        await route.continue();
      });
      const sent = page.waitForRequest((request) => request.method() === 'PUT' && writing(new URL(request.url())));
      try {
        await language.selectOption('fr');
        await save.click();
        await sent;
        await language.selectOption('es');
      } finally {
        hold.release();
      }
      await expect(save).toBeEnabled();
      await expect(language).toHaveValue('es');
      await expect(section.getByText('Saved.', { exact: true })).toHaveCount(0);
      const stored = async () => (await server.ok(person.token, 'GET', path, translationPreferencesV1)).target;
      expect(await stored()).toBe('fr');
      await save.click();
      await expect(section.getByText('Saved.', { exact: true })).toBeVisible();
      expect(await stored()).toBe('es');
    } finally {
      await server.stop();
    }
  } finally {
    await provider.stop();
  }
});

test('Unblock reports a failed request in the profile card and Enter retries it', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const room = `unblock-${stamp()}`;
  const who = await sharedRoom(world, secrets, room);
  const { page } = await meet();
  await signIn(page, world, who.token, who.name);
  await openChannel(page, room);
  const members = page.getByRole('button', { name: 'Members', exact: true });
  if (await members.getAttribute('aria-expanded') !== 'true') await members.click();
  await page.getByRole('region', { name: 'Members list' }).getByRole('button', { name: 'browser-test', exact: true }).click();
  const card = page.getByRole('dialog', { name: 'browser-test', exact: true });
  await card.getByRole('button', { name: 'Block…' }).click();
  await card.getByRole('button', { name: 'Yes, block' }).click();
  const unblock = card.getByRole('button', { name: 'Unblock', exact: true });
  const match = (url: URL) => url.pathname === `/v1/blocks/${String(who.other)}`;
  const hold = held();
  let deletes = 0;
  await page.route(match, async (route) => {
    if (route.request().method() !== 'DELETE') return route.continue();
    deletes++;
    await hold.answer;
    await route.abort('internetdisconnected');
  });
  try {
    await unblock.press('Enter');
    await unblock.press('Enter');
  } finally {
    hold.release();
  }
  await expect(card.getByRole('alert')).toHaveText('Could not unblock browser-test. Try again.');
  expect(deletes).toBe(1);
  const retry = held();
  await page.unroute(match);
  await page.route(match, async (route) => {
    if (route.request().method() === 'DELETE') await retry.answer;
    await route.continue();
  });
  const confirmed = page.waitForResponse((response) => response.request().method() === 'DELETE' && match(new URL(response.url())));
  await unblock.press('Enter');
  try {
    await card.getByRole('button', { name: 'Close', exact: true }).click();
    await expect(card).toHaveCount(0);
  } finally {
    retry.release();
  }
  expect((await confirmed).status()).toBe(204);
  await page.getByRole('region', { name: 'Members list' }).getByRole('button', { name: 'browser-test', exact: true }).click();
  await expect(card.getByRole('button', { name: 'Block…' })).toBeVisible();
  await expect(card.getByRole('alert')).toHaveCount(0);
});

test('retrying an older search page keeps the result list and its scroll position', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const room = `search-${stamp()}`;
  const who = await sharedRoom(world, secrets, room);
  for (let i = 0; i < 201; i++) await post(world, world.tokens.browser, room, `retryterm ${String(i)}`);
  const { page } = await meet();
  await signIn(page, world, who.token, who.name);
  await openChannel(page, room);
  await page.getByRole('button', { name: 'Search', exact: true }).click();
  const box = page.getByRole('searchbox');
  await box.fill('retryterm');
  await box.press('Enter');
  const list = page.getByRole('list', { name: 'Search results' });
  const results = list.getByRole('listitem');
  await expect(results).toHaveCount(100);
  const older = page.getByRole('button', { name: 'Load older results' });
  await older.click();
  await expect(results).toHaveCount(200);
  await results.nth(150).scrollIntoViewIfNeeded();
  const scroll = () => list.locator('..').evaluate((element) => element.scrollTop);
  const place = await scroll();
  expect(place).toBeGreaterThan(0);
  const search = (url: URL) => url.pathname.endsWith('/messages/search');
  let failed: string | null = null;
  await page.route(search, (route) => {
    if (failed !== null) return route.continue();
    failed = new URL(route.request().url()).searchParams.get('before');
    return route.abort('internetdisconnected');
  });
  await older.click();
  await expect(page.getByRole('alert')).toHaveText(/Cannot search this channel/);
  await expect(results).toHaveCount(200);
  expect(failed).not.toBeNull();
  const retry = page.waitForRequest((request) => search(new URL(request.url())));
  await page.getByRole('button', { name: 'Try again' }).click();
  expect(new URL((await retry).url()).searchParams.get('before')).toBe(failed);
  await expect(results).toHaveCount(201);
  expect(await scroll()).toBe(place);
});
