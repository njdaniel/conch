import type { Locator, Page } from '@playwright/test';
import { makeChannel, memberOf, post, readState } from './api';
import { expect, openChannel, signIn, statusLine, test } from './fixtures';
import { ok, principalId, type World } from './world';
import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';

const buffer = (globalThis as unknown as { Buffer: { from(base64: string, encoding: 'base64'): Uint8Array<ArrayBuffer> } }).Buffer;
const phone = { viewport: { width: 390, height: 844 }, reducedMotion: 'reduce' } as const;
const settingsButton = (page: Page) => page.getByRole('button', { name: /^Settings/ });
const settings = (page: Page) => page.getByRole('dialog', { name: 'Settings' });
const bell = (page: Page) => page.getByRole('button', { name: /^Notifications(?: \(\d+\))?$/ });
const center = (page: Page) => page.getByRole('region', { name: 'Notifications', exact: true });

async function tabTo(page: Page, target: Locator) {
  await expect(target).toBeVisible();
  for (let i = 0; i < 100; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) return;
    await page.keyboard.press('Tab');
  }
  await expect(target).toBeFocused();
}

async function activate(page: Page, target: Locator) {
  await tabTo(page, target);
  await page.keyboard.press('Enter');
}

async function member(world: World, secrets: string[], name: string) {
  name = `${name}-${Date.now().toString(36)}`;
  const { principal } = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name });
  const { token } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(principal.id)}/credentials`, createCredentialResponseV1, { label: name });
  secrets.push(token);
  return { name, token, id: principal.id };
}

async function room(world: World, name: string, who: number) {
  await makeChannel(world, name);
  await memberOf(world, name, who, true);
  await memberOf(world, name, await principalId(world, world.tokens.browser), true);
}

test('Settings wraps backward and forward Tab', { tag: '@cross' }, async ({ meet, world }) => {
  const { page } = await meet(phone);
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await settingsButton(page).press('Enter');
  const panel = settings(page);
  await expect(panel.getByRole('heading', { name: 'Settings', exact: true })).toBeFocused();
  const first = panel.getByRole('link', { name: 'Get the apps', exact: true });
  await page.keyboard.press('Tab');
  await expect(first).toBeFocused();
  await page.keyboard.press('Shift+Tab');
  await expect(panel.getByRole('button', { name: 'Report a problem', exact: true })).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(first).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(panel).toBeHidden();
  await expect(settingsButton(page)).toBeFocused();
});

for (const size of ['100%', '200%']) {
  test(`Settings leaves controls visible on backward Tab at ${size} text`, { tag: '@cross' }, async ({ meet, world }) => {
    const { page } = await meet(phone);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    await page.evaluate((value) => { document.documentElement.style.fontSize = value; }, size);
    await settingsButton(page).press('Enter');
    const last = settings(page).getByRole('link', { name: 'Get the desktop app', exact: true });
    await tabTo(page, last);
    const header = settings(page).locator('.drawer-head');
    for (let i = 0; i < 20; i++) {
      await page.keyboard.press('Shift+Tab');
      const covered = await header.evaluate(async (head) => {
        // Focus scrolling can finish on the next frame.
        await new Promise<void>((done) => { requestAnimationFrame(() => { requestAnimationFrame(() => { done(); }); }); });
        const at = document.activeElement;
        if (at === null || at === document.body || head.contains(at)) return null;
        const control = at.getBoundingClientRect();
        if (control.width < 2 || control.height < 2) return null;
        return control.bottom <= head.getBoundingClientRect().bottom ? at.textContent.trim() || at.tagName : null;
      });
      expect(covered, `control hidden above the header after ${String(i + 1)} backward tabs`).toBeNull();
    }
  });
}

test('Escape closes the picture question before Settings', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const who = await member(world, secrets, 'focus-picture');
  const { page } = await meet(phone);
  await signIn(page, world, who.token, who.name);
  await settingsButton(page).press('Enter');
  const panel = settings(page);
  // Set up the picture before testing the removal with the keyboard.
  const png = await page.evaluate(() => {
    const canvas = document.createElement('canvas');
    canvas.width = canvas.height = 64;
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('No canvas');
    context.fillStyle = '#1313aa';
    context.fillRect(0, 0, 64, 64);
    return canvas.toDataURL().split(',')[1] ?? '';
  });
  await panel.getByLabel('Choose picture...').setInputFiles({ name: 'blue.png', mimeType: 'image/png', buffer: buffer.from(png, 'base64') });
  await activate(page, panel.getByRole('button', { name: 'Save picture', exact: true }));
  await expect(panel.getByText('Profile picture saved.')).toBeVisible();
  const remove = panel.getByRole('button', { name: 'Remove picture', exact: true });
  await activate(page, remove);
  const prompt = panel.getByRole('group', { name: 'Remove your profile picture?' });
  await expect(prompt.getByRole('button', { name: 'Cancel' })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(prompt).toBeHidden();
  await expect(remove).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(panel).toBeHidden();
  await expect(settingsButton(page)).toBeFocused();
});

test('Escape closes the notification centre from the bell', { tag: '@cross' }, async ({ meet, world }) => {
  const { page } = await meet(phone);
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await bell(page).press('Enter');
  await expect(center(page)).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(center(page)).toBeHidden();
  await expect(bell(page)).toBeFocused();
});

test('Clearing alerts returns the keyboard to the bell', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const who = await member(world, secrets, 'focus-alerts');
  const side = `${who.name}-side`;
  await room(world, who.name, who.id);
  await room(world, side, who.id);
  const { page } = await meet(phone);
  await signIn(page, world, who.token, who.name);
  await openChannel(page, side);
  await settingsButton(page).press('Enter');
  await settings(page).getByLabel('Message notifications').selectOption('all');
  await tabTo(page, settings(page).getByRole('button', { name: 'Close', exact: true }));
  await page.keyboard.press('Escape');
  await expect(settings(page)).toBeHidden();
  await post(world, world.tokens.browser, who.name, 'An alert to clear');
  await bell(page).press('Enter');
  await expect(center(page)).toContainText('An alert to clear');
  await activate(page, center(page).getByRole('button', { name: 'Clear all' }));
  await expect(center(page)).toContainText('No new notifications.');
  await expect(bell(page)).toBeFocused();
});

test('Reading in another tab returns focus from the cleared alert', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const who = await member(world, secrets, 'focus-read');
  const side = `${who.name}-side`;
  await room(world, who.name, who.id);
  await room(world, side, who.id);
  const { page, context } = await meet(phone);
  await signIn(page, world, who.token, who.name);
  await openChannel(page, side);
  await settingsButton(page).press('Enter');
  await settings(page).getByLabel('Message notifications').selectOption('all');
  await settings(page).getByRole('button', { name: 'Close', exact: true }).press('Enter');

  const other = await context.newPage();
  await other.goto(world.appUrl);
  await expect(statusLine(other)).toContainText('Connected');
  await openChannel(other, side);
  const text = 'Read this in the other tab';
  const message = await post(world, world.tokens.browser, who.name, text);
  await bell(other).press('Enter');
  const alert = center(other).getByRole('button', { name: /Read this in the other tab/ });
  await tabTo(other, alert);

  await page.bringToFront();
  await openChannel(page, who.name);
  await expect.poll(async () => (await readState(world, who.token)).find((row) => row.channel_id === message.channel_id)?.unread).toBe(0);
  await expect(alert).toHaveCount(0);
  await expect(bell(other)).toBeFocused();
});

test('Escape closes the block question before the profile card', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const who = await member(world, secrets, 'focus-block');
  await room(world, who.name, who.id);
  await post(world, world.tokens.browser, who.name, 'A message with a profile card');
  const { page } = await meet(phone);
  await signIn(page, world, who.token, who.name);
  await openChannel(page, who.name);
  const author = page.getByRole('log', { name: 'Messages' }).getByRole('button', { name: 'browser-test', exact: true });
  await author.press('Enter');
  const card = page.getByRole('dialog', { name: 'browser-test', exact: true });
  await expect(card.getByRole('button', { name: 'Close', exact: true })).toBeFocused();
  await page.keyboard.press('Shift+Tab');
  const block = card.getByRole('button', { name: 'Block…' });
  await expect(block).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(card.getByRole('button', { name: 'Cancel' })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(block).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(card).toBeHidden();
  await expect(author).toBeFocused();
});

test('The last search page reports what loaded without moving the list', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const who = await member(world, secrets, 'focus-search');
  await room(world, who.name, who.id);
  for (let i = 0; i < 101; i++) await post(world, world.tokens.browser, who.name, `A matching message ${String(i)}`);
  const { page } = await meet(phone);
  await signIn(page, world, who.token, who.name);
  await openChannel(page, who.name);
  await page.getByRole('button', { name: 'Search', exact: true }).press('Enter');
  const box = page.getByRole('searchbox');
  await expect(box).toBeFocused();
  await page.keyboard.type('matching');
  await page.keyboard.press('Enter');
  const search = page.getByRole('region', { name: `Search #${who.name}` });
  const results = search.getByRole('list', { name: 'Search results' });
  await expect(results.getByRole('listitem')).toHaveCount(100);
  const scroller = search.locator('.search-results');
  const older = search.getByRole('button', { name: 'Load older results' });
  await older.focus();
  const before = await scroller.evaluate((el) => {
    el.scrollTop = el.scrollHeight / 2;
    return el.scrollTop;
  });
  await page.keyboard.press('Enter');
  await expect(results.getByRole('listitem')).toHaveCount(101);
  const loaded = search.getByRole('status').filter({ hasText: '1 older result loaded.' });
  await expect(loaded).toBeFocused();
  await expect(loaded).toBeInViewport();
  expect(await scroller.evaluate((el) => el.scrollTop)).toBe(before);
});
