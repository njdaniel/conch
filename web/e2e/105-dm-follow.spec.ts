// Issue #3867: where a reader of a direct message is as a row grows right
// after the wheel, before the log has moved. The channel's log has the same
// rule (99-follow-late-growth.spec.ts).
import type { Locator, Page } from '@playwright/test';
import { openDMResponseV1, postDMMessageResponseV1, redeemInviteResponseV1 } from '../src/schema/generated';
import { makeChannel, makeMemberLink } from './api';
import { accountPassword, expect, signInWithPassword, statusLine, test } from './fixtures';
import { ok, type World } from './world';

const stamp = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;
let next = 0;

// Opens a real conversation with more messages than the window shows.
async function open(page: Page, world: World, secrets: string[]): Promise<Locator> {
  const room = `p3867${stamp}${String(++next)}`;
  await makeChannel(world, room);
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [room] });
  secrets.push(code);
  const redeem = (name: string) => ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
  const me = await redeem(`${room}-me`);
  const peer = await redeem(`${room}-peer`);
  secrets.push(me.token, peer.token);
  const { conversation } = await ok(world, me.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });
  for (let n = 1; n <= 16; n++) {
    await ok(world, (n % 2 === 1 ? me : peer).token, 'POST', `/v1/dms/${String(conversation.id)}/messages`, postDMMessageResponseV1,
      { body: `Message ${String(n)} ${'and more words '.repeat(50)}`, client_nonce: `${room}-${String(n)}` });
  }
  await page.goto(world.appUrl);
  await signInWithPassword(page, me.principal.name);
  await expect(statusLine(page)).toContainText('Connected');
  await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: new RegExp(`^${peer.principal.name}\\b`) }).click();
  const log = page.getByRole('region', { name: `Conversation with ${peer.principal.name}` }).getByRole('log', { name: 'Messages' });
  await expect(log.locator('li[data-message]')).toHaveCount(16);
  await atEnd(page, log);
  const box = await log.boundingBox();
  if (box === null) throw new Error('no log');
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  return log;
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
  const log = await open(page, world, secrets);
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
  const log = await open(page, world, secrets);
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
