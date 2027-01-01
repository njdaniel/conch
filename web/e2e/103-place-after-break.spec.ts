// Issue #3815: somebody reads messages from long ago when the connection
// breaks. When it is back they see the same message at the same height, all
// that was said, edited and removed meanwhile is there, and nothing between is
// missing. Writing waits for the newest messages only.
import type { Locator, Page } from '@playwright/test';
import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';
import { listMessagesResponseV2 } from '../src/schema/message';
import { makeChannel, memberOf, post } from './api';
import { expect, messages, openChannel, phones, signIn, test } from './fixtures';
import { call, ok, type World } from './world';

const stamp = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;

async function person(world: World, secrets: string[], channel: string, label: string) {
  const name = `p3815${label}${stamp}`;
  const made = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name });
  const issued = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(made.principal.id)}/credentials`, createCredentialResponseV1, { label: name });
  secrets.push(issued.token);
  await memberOf(world, channel, made.principal.id, true);
  return { name, token: issued.token };
}

// The log on the page, also while a phone's thread view covers it.
const feed = (page: Page) => page.locator('.log');
const rowOf = (page: Page, id: number) => feed(page).locator(`:scope > .messages > [data-message-id="${String(id)}"]`);
const held = (page: Page) => feed(page).evaluate((log) =>
  [...log.querySelectorAll<HTMLElement>(':scope > .messages > li[data-message-id]')].map((row) => Number(row.dataset.messageId)));
const height = (page: Page, id: number) => rowOf(page, id).evaluate((row) =>
  row.getBoundingClientRect().top - (row.closest('.log')?.getBoundingClientRect().top ?? NaN));
const stale = (page: Page) => page.getByText('This conversation may be out of date');

// Scrolls up as far as this message, and waits until the page is at rest.
async function readAt(page: Page, id: number): Promise<number> {
  await expect(async () => {
    await feed(page).evaluate((log) => { log.scrollTop = 0; });
    await expect(rowOf(page, id)).toBeAttached({ timeout: 300 });
  }).toPass();
  await rowOf(page, id).evaluate((row) => { row.scrollIntoView({ block: 'center', behavior: 'instant' }); });
  let at = NaN;
  await expect.poll(async () => { const was = at; at = await height(page, id); return at === was; }).toBe(true);
  return at;
}

// Takes the network away and closes what is open.
async function cut(page: Page): Promise<void> {
  await page.context().setOffline(true);
  await page.evaluate(() => {
    for (const socket of (window as unknown as { sockets: WebSocket[] }).sockets.splice(0)) socket.close();
  });
  await expect(stale(page)).toBeAttached();
}

async function back(page: Page): Promise<void> {
  await page.context().setOffline(false);
  await expect(stale(page)).toHaveCount(0, { timeout: 30_000 });
}

test('P3815 a reader 300 messages up keeps their place through a break', async ({ meet, secrets, world }) => {
  test.setTimeout(90_000);
  const channel = `p3815room${stamp}`;
  await makeChannel(world, channel);
  const author = await person(world, secrets, channel, 'author');
  const ids: number[] = [];
  const say = async (body: string) => { ids.push((await post(world, author.token, channel, body)).id); };
  for (let i = 1; i <= 410; i++) await say(`Line ${String(i)}`);
  const up = (n: number): number => ids[409 - n] ?? NaN;
  const reading = up(300);
  const path = (id: number, rest: string) => `/v2/channels/${encodeURIComponent(channel)}/messages/${String(id)}/${rest}`;

  const open = async (label: string, options?: Parameters<typeof meet>[0]) => {
    const reader = await person(world, secrets, channel, label);
    const { page } = await meet(options);
    await page.addInitScript(() => {
      const sockets: WebSocket[] = [];
      Object.assign(window, {
        sockets,
        WebSocket: class extends WebSocket {
          constructor(url: string | URL, protocols?: string | string[]) {
            super(url, protocols);
            sockets.push(this);
          }
        },
      });
    });
    await signIn(page, world, reader.token, reader.name);
    await openChannel(page, channel);
    await expect(rowOf(page, up(0))).toBeInViewport();
    return page;
  };
  const desk = await open('desk');
  const phone = await open('phone', phones[0][1]);
  const pages = [desk, phone];
  const places = [await readAt(desk, reading), await readAt(phone, reading)];
  const keptPlace = async (what: string) => {
    for (const [i, page] of pages.entries()) {
      await expect.poll(async () => Math.abs(await height(page, reading) - (places[i] ?? NaN)), `${what}, page ${String(i)}`).toBeLessThanOrEqual(1);
      const now = await held(page);
      expect(now, 'no message is missing').toEqual(ids.filter((id) => id >= (now[0] ?? 0)));
    }
    await expect(rowOf(desk, reading)).toBeInViewport({ ratio: 1 });
  };

  // A short one. The phone has a thread open over the feed.
  await rowOf(phone, reading).locator('.body').click({ button: 'right' });
  await rowOf(phone, reading).getByRole('menuitem', { name: 'Reply', exact: true }).click();
  const reply = phone.locator('.thread-view textarea');
  await reply.fill('Half a reply');
  let reads = 0;
  desk.on('request', (request) => {
    const url = new URL(request.url());
    if (request.method() === 'GET' && url.pathname.endsWith('/messages') && url.searchParams.get('order') === 'desc') reads++;
  });
  for (const page of pages) await cut(page);
  for (const page of pages) await back(page);
  await keptPlace('after a short break');
  // The page around the reader, and three from the newest down to it.
  expect(reads).toBe(4);
  await expect(reply).toHaveValue('Half a reply');
  await phone.getByRole('button', { name: 'Close thread' }).click();
  await expect(phone.locator('.thread-view')).toHaveCount(0);
  await keptPlace('with the thread closed');

  // A long one: more than a page of new messages, an edit that makes a message
  // above the reader taller, and removals. The desktop has the search open.
  for (const page of pages) await cut(page);
  await desk.locator('#channel-search-open').click();
  await expect(feed(desk)).toBeHidden();
  for (let i = 1; i <= 110; i++) await say(`New line ${String(i)}`);
  const longer = Array.from({ length: 12 }, (_, i) => `Edited line ${String(i + 1)}`).join('\n');
  for (const id of [up(325), up(150)]) expect((await call(world, author.token, 'PUT', path(id, 'body'), { body: longer })).status).toBe(200);
  for (const id of [up(330), up(160), up(20)]) expect((await call(world, author.token, 'DELETE', path(id, 'own'))).status).toBeLessThan(300);
  for (const page of pages) await back(page);
  await desk.getByRole('button', { name: 'Close search' }).click();
  await keptPlace('after a long break');
  for (const page of pages) {
    for (const id of [up(325), up(150)]) await expect(rowOf(page, id)).toContainText('Edited line 12');
    for (const id of [up(330), up(160), up(20)]) await expect(rowOf(page, id)).toContainText('This message was removed by its author.');
  }

  // Jump to latest goes to the newest, and somebody there stays there.
  const newest = (page: Page): Locator => rowOf(page, ids[ids.length - 1] ?? NaN);
  for (const page of pages) {
    await messages(page).locator('..').getByRole('button', { name: /^Jump to latest/ }).click();
    await expect(newest(page)).toBeInViewport({ ratio: 1 });
    await cut(page);
  }
  await say('Said while they were away');
  reads = 0;
  for (const page of pages) await back(page);
  for (const page of pages) await expect(newest(page)).toBeInViewport({ ratio: 1 });
  expect(reads, 'the newest page is enough').toBe(1);
  await expect(desk.getByRole('button', { name: /^Jump to latest/ })).toHaveCount(0);

  // Writing doesn't wait for the old messages: the newest page is enough.
  await readAt(desk, reading);
  let release = () => {};
  const released = new Promise<void>((resolve) => { release = resolve; });
  await desk.route((url) => url.pathname.endsWith('/messages') && url.searchParams.has('before'), async (route) => {
    await released;
    await route.continue();
  });
  await cut(desk);
  await desk.locator('#composer-text').fill('Said from far up');
  await desk.context().setOffline(false);
  await expect(desk.locator('#composer-paused')).toHaveCount(0, { timeout: 15_000 });
  await expect(stale(desk)).toBeVisible();
  await desk.locator('#composer-text').press('Enter');
  const mine = feed(desk).locator(':scope > .messages > li', { hasText: 'Said from far up' });
  await expect(mine).toBeInViewport();
  await say('Said after it');
  release();
  await expect(stale(desk)).toHaveCount(0);
  await expect(feed(desk).locator(':scope > .messages > li .body')).toContainText(['Said while they were away', 'Said from far up', 'Said after it']);
  await expect(mine).toHaveCount(1);
  const stored = await ok(world, author.token, 'GET', `/v2/channels/${encodeURIComponent(channel)}/messages?limit=5&order=desc`, listMessagesResponseV2);
  expect(stored.messages.filter((m) => m.body === 'Said from far up')).toHaveLength(1);
});
