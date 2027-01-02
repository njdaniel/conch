// Issue #3867: where a reader of a direct message is as a row grows right
// after the wheel, before the log has moved. The channel's log has the same
// rule (99-follow-late-growth.spec.ts). Issue #3878: what one further up is
// told of a new message, and when it counts as read.
import type { Locator, Page } from '@playwright/test';
import { openDMResponseV1, postDMMessageResponseV1, redeemInviteResponseV1 } from '../src/schema/generated';
import { makeChannel, makeMemberLink } from './api';
import { accountPassword, expect, showView, signInWithPassword, statusLine, test } from './fixtures';
import { ok, type World } from './world';

const stamp = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;
let next = 0;

// Opens a real conversation with more messages than the window shows.
async function open(page: Page, world: World, secrets: string[]): Promise<{ readonly log: Locator; readonly receive: (body: string) => Promise<void> }> {
  const room = `p3867${stamp}${String(++next)}`;
  await makeChannel(world, room);
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [room] });
  secrets.push(code);
  const redeem = (name: string) => ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
  const me = await redeem(`${room}-me`);
  const peer = await redeem(`${room}-peer`);
  secrets.push(me.token, peer.token);
  const { conversation } = await ok(world, me.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });
  let nonce = 0;
  const post = async (who: { readonly token: string }, body: string) => {
    await ok(world, who.token, 'POST', `/v1/dms/${String(conversation.id)}/messages`, postDMMessageResponseV1, { body, client_nonce: `${room}-${String(++nonce)}` });
  };
  for (let n = 1; n <= 16; n++) await post(n % 2 === 1 ? me : peer, `Message ${String(n)} ${'and more words '.repeat(50)}`);
  await page.goto(world.appUrl);
  await signInWithPassword(page, me.principal.name);
  await expect(statusLine(page)).toContainText('Connected');
  await showView(page, 'Channels');
  await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: new RegExp(`^${peer.principal.name}\\b`) }).click();
  const log = page.getByRole('region', { name: `Conversation with ${peer.principal.name}` }).getByRole('log', { name: 'Messages' });
  await expect(log.locator('li[data-message]')).toHaveCount(16);
  await atEnd(page, log);
  const box = await log.boundingBox();
  if (box === null) throw new Error('no log');
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  return { log, receive: (body) => post(peer, body) };
}

const gap = (log: Locator) => log.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop);
const top = (log: Locator) => log.evaluate((el) => el.scrollTop);
// Longer than the page waits for the log to move after the wheel.
const frames = (page: Page) => page.evaluate(async () => {
  for (let n = 0; n < 16; n++) await new Promise((done) => { requestAnimationFrame(done); });
});

async function atEnd(page: Page, log: Locator): Promise<void> {
  await expect.poll(() => gap(log)).toBeLessThanOrEqual(1);
  await frames(page);
  expect(await gap(log)).toBeLessThanOrEqual(1);
}

test('P3888 Enter on Jump to latest keeps Tab in the direct message', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { page } = await meet({ viewport: { width: 1280, height: 800 }, hasTouch: true });
  const { log, receive } = await open(page, world, secrets);
  const newest = log.locator('li[data-message]').last();
  const jump = page.getByRole('button', { name: /^Jump to latest/ });
  await log.evaluate((el) => { el.scrollTop -= 450; });
  await expect(jump).toBeVisible();
  await jump.focus();
  await page.keyboard.press('Tab');
  await page.keyboard.press('Shift+Tab');
  await expect(jump).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(jump).toHaveCount(0);
  expect.soft(await newest.evaluate((row) => row === document.activeElement ? 'newest row' : document.activeElement?.tagName), 'focus after Enter').toBe('newest row');
  expect.soft(await newest.evaluate((row) => row.matches(':focus-visible')), 'keyboard focus ring').toBe(true);
  await page.keyboard.press('Tab');
  expect.soft(await log.evaluate((el) => el.contains(document.activeElement)
    || document.activeElement === document.querySelector('.dm-composer textarea') ? 'conversation' : document.activeElement?.className), 'focus after Tab').toBe('conversation');
  await atEnd(page, log);
  await receive('After jumping');
  await expect(log.getByText('After jumping', { exact: true })).toBeInViewport({ ratio: 1 });
  await atEnd(page, log);

  for (const press of ['click', 'tap'] as const) {
    if (press === 'tap') await page.setViewportSize({ width: 390, height: 844 });
    await log.evaluate((el) => { el.scrollTop -= 450; });
    await expect(jump).toBeVisible();
    await jump[press]();
    await expect(jump).toHaveCount(0);
    await expect(newest).toBeFocused();
    expect(await newest.evaluate((row) => row.matches(':focus-visible')), `focus ring after ${press}`).toBe(false);
    await atEnd(page, log);
  }
});

// The newest message grows as the page is told of the next turn of the wheel,
// as by a translation or an edit that comes just then. With still, something
// keeps that turn from moving the log.
const growsWithTheWheel = (log: Locator, still = false) => log.evaluate((el, keep) => {
  el.addEventListener('wheel', (event) => {
    if (keep) event.preventDefault();
    const row = [...el.querySelectorAll<HTMLElement>('li[data-message]')].at(-1);
    if (row !== undefined) row.style.minHeight = `${String(row.offsetHeight + 200)}px`;
  }, { once: true, passive: !keep });
}, still);

test('P3867 a row that grows right after the wheel leaves a direct message where the wheel takes it', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { page } = await meet({ viewport: { width: 1280, height: 800 } });
  const { log } = await open(page, world, secrets);
  const start = await top(log);
  await growsWithTheWheel(log);
  await page.mouse.wheel(0, -120);
  await expect.poll(() => top(log)).toBeLessThan(start);
  await frames(page);
  expect(Math.abs(await top(log) - (start - 120))).toBeLessThanOrEqual(1);

  // One who sends is taken to what they sent, also from further up.
  const write = page.locator('.dm-composer').getByRole('textbox');
  await write.fill('Sent while reading back');
  await write.press('Enter');
  await expect(log.getByText('Sent while reading back', { exact: true })).toBeInViewport({ ratio: 1 });
  await atEnd(page, log);
});

test('P3867 a nudge, or a turn that moves nothing, keeps a direct message at its end', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { page } = await meet({ viewport: { width: 1280, height: 800 } });
  const { log } = await open(page, world, secrets);
  await growsWithTheWheel(log);
  await page.mouse.wheel(0, -3);
  await atEnd(page, log);

  await growsWithTheWheel(log, true);
  await page.mouse.wheel(0, -120);
  await atEnd(page, log);

  // The log gets taller before the page has given up on the turn.
  await log.evaluate((el) => { el.addEventListener('wheel', (event) => { event.preventDefault(); }, { once: true, passive: false }); });
  await page.mouse.wheel(0, -120);
  await page.setViewportSize({ width: 1280, height: 900 });
  await atEnd(page, log);
  await growsWithTheWheel(log, true);
  await page.mouse.wheel(0, 1);
  await atEnd(page, log);
});

test('P3867 a message received, or sent and confirmed, leaves a reader further up in place', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { page } = await meet({ viewport: { width: 1280, height: 800 } });
  const { log, receive } = await open(page, world, secrets);
  const up = async () => {
    const start = await top(log);
    // Firefox takes one turn no further than the log is high.
    await page.mouse.wheel(0, -700);
    await expect.poll(() => top(log)).toBeLessThan(start - 300);
    await frames(page);
    return top(log);
  };
  let at = await up();
  await receive('Received meanwhile');
  await expect(log.getByText('Received meanwhile', { exact: true })).toBeAttached();
  await frames(page);
  expect(Math.abs(await top(log) - at), 'after a received message').toBeLessThanOrEqual(1);

  // Their own message goes out, they scroll up, and only then is it confirmed.
  let release = () => {};
  const held = new Promise<void>((resolve) => { release = resolve; });
  await page.route(/\/v1\/dms\/\d+\/messages$/, async (route) => {
    if (route.request().method() === 'POST') await held;
    await route.continue();
  });
  const write = page.locator('.dm-composer').getByRole('textbox');
  await write.fill('Sent slowly');
  await write.press('Enter');
  await expect(log.getByText('Sent slowly', { exact: true })).toBeInViewport({ ratio: 1 });
  await atEnd(page, log);
  at = await up();
  release();
  await expect(log.locator('li[data-message]').getByText('Sent slowly', { exact: true })).toBeAttached();
  await expect(log.locator('.pending')).toHaveCount(0);
  await frames(page);
  expect(Math.abs(await top(log) - at), 'after their own is confirmed').toBeLessThanOrEqual(1);

  // One who is at the end is taken along.
  await log.evaluate((el) => { el.scrollTop = el.scrollHeight; });
  await atEnd(page, log);
  await receive('Received at the end');
  await expect(log.getByText('Received at the end', { exact: true })).toBeInViewport({ ratio: 1 });
  await atEnd(page, log);
});

for (const [width, height] of [[390, 844], [1280, 800]] as const) {
  test(`P3878 at ${String(width)}×${String(height)} one further up is told of a new message, which is read once they reach it`, { tag: '@cross' }, async ({ meet, secrets, world }) => {
    const { page } = await meet({ viewport: { width, height } });
    const { log, receive } = await open(page, world, secrets);
    const cue = page.getByRole('button', { name: /^Jump to latest/ });
    await expect(cue).toHaveCount(0);
    await page.mouse.wheel(0, -900);
    await expect(cue).toBeVisible();
    await frames(page);
    const count = async () => Number(/\((\d+) newer/.exec(await cue.innerText())?.[1]);
    const before = await count();
    // The message at the top of the view, and how far below the log's top.
    const place = () => log.evaluate((el) => {
      const from = el.getBoundingClientRect().top;
      const row = [...el.querySelectorAll<HTMLElement>('li[data-message]')].find((r) => r.getBoundingClientRect().bottom > from);
      return { id: row?.dataset.message, y: Math.round((row?.getBoundingClientRect().top ?? 0) - from) };
    });
    const at = await place();
    const marks: number[] = [];
    page.on('request', (request) => {
      if (/\/v1\/dms\/\d+\/read-state$/.test(request.url())) marks.push((request.postDataJSON() as { last_read_id: number }).last_read_id);
    });

    await receive('Received meanwhile');
    const received = log.locator('li[data-message]').filter({ hasText: 'Received meanwhile' });
    await expect(received).toBeAttached();
    await expect.poll(count).toBe(before + 1);
    await frames(page);
    expect(await place(), 'the message at the top of the view').toEqual(at);
    expect(marks, 'marked as read before it was seen').toEqual([]);

    const id = Number((await received.getAttribute('data-message'))?.split(':').at(-1));
    await cue.click();
    await expect(received).toBeInViewport({ ratio: 0.9 });
    await expect(cue).toHaveCount(0);
    await atEnd(page, log);
    await expect.poll(() => marks).toEqual([id]);
  });
}

test('P3878 a click that makes the newest direct message taller than the view keeps its start in view', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { page } = await meet({ viewport: { width: 1280, height: 800 } });
  const { log, receive } = await open(page, world, secrets);
  await receive('Short, and then long');
  const newest = log.locator('li[data-message]').last();
  await expect(newest).toContainText('Short, and then long');
  await atEnd(page, log);
  // As a translation does that is shown or taken away.
  await newest.evaluate((row) => {
    row.addEventListener('click', () => { row.style.minHeight = '1500px'; }, { once: true });
  });
  const y = (await newest.boundingBox())?.y ?? 0;
  await newest.getByText('Short, and then long').click();
  await expect(page.getByRole('button', { name: 'Jump to latest (1 newer message)' })).toBeVisible();
  await frames(page);
  expect(Math.abs(((await newest.boundingBox())?.y ?? 0) - y)).toBeLessThanOrEqual(1);
});

test('P3878 a message seen above a send that failed is read, and the end is followed once it is reached', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { page } = await meet({ viewport: { width: 1280, height: 800 } });
  const { log, receive } = await open(page, world, secrets);
  const marks: number[] = [];
  page.on('request', (request) => {
    if (/\/v1\/dms\/\d+\/read-state$/.test(request.url())) marks.push((request.postDataJSON() as { last_read_id: number }).last_read_id);
  });

  // Down to the very end in the frame in which the newest message grows.
  for (let n = 0; n < 3; n++) {
    await log.evaluate((el) => { el.scrollTop -= 900; });
    await frames(page);
    await log.evaluate((el) => {
      const row = [...el.querySelectorAll<HTMLElement>('li[data-message]')].at(-1);
      if (row !== undefined) row.style.minHeight = `${String(row.offsetHeight + 60)}px`;
      el.scrollTop = el.scrollHeight;
    });
    await frames(page);
    await atEnd(page, log);
  }

  const sends = /\/v1\/dms\/\d+\/messages$/;
  await page.route(sends, (route) => route.request().method() === 'POST' ? route.fulfill({ status: 500, contentType: 'application/json', body: '{}' }) : route.continue());
  const write = page.locator('.dm-composer').getByRole('textbox');
  await write.fill('This one fails\n'.repeat(8));
  await write.press('Enter');
  await expect(log.locator('.pending').getByRole('alert')).toBeVisible();
  await page.unroute(sends);
  await atEnd(page, log);
  await log.evaluate((el) => { el.scrollTop -= 60; });
  await frames(page);
  await receive('Received above it');
  const received = log.locator('li[data-message]').filter({ hasText: 'Received above it' });
  await expect(received).toBeInViewport({ ratio: 0.9 });
  const id = Number((await received.getAttribute('data-message'))?.split(':').at(-1));
  await expect.poll(() => marks.at(-1)).toBe(id);
  await expect(page.getByRole('button', { name: /^Jump to latest/ })).toHaveCount(0);
});
