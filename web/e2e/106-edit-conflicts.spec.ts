// #3873: the newest message's inline editor on a phone and desktop, and
// saving while the page catches up with edits made during a break.
import { join } from 'node:path';
import type { Locator, Page } from '@playwright/test';
import { createChannelResponse, openDMResponseV1, postDMMessageResponseV1, redeemInviteResponseV1 } from '../src/schema/generated';
import { makeMemberLink, post } from './api';
import { accountPassword, expect, expectFits, openChannel, showView, signInWithPassword, statusLine, test } from './fixtures';
import { call, ok, type World } from './world';

const sizes = [
  { width: 320, height: 568 },
  { width: 390, height: 844 },
  { width: 1280, height: 800 },
] as const;
const warning = /This message changed while you were editing/;
const longText = [`Long word: ${'unbroken'.repeat(45)}`, ...Array.from({ length: 20 }, (_, i) => `New line ${String(i + 1)}`)].join('\n');

async function setup(world: World, secrets: string[], kind: 'channel' | 'dm') {
  const room = `edit-${Date.now().toString(36)}`;
  await ok(world, world.tokens.operator, 'POST', '/v0/channels', createChannelResponse, { name: room });
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [room] });
  secrets.push(code);
  const author = `${room}-author`;
  const peer = `${room}-peer`;
  const redeem = (name: string) => ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
  const alice = await redeem(author);
  const bob = kind === 'dm' ? await redeem(peer) : null;
  secrets.push(alice.token);
  if (bob !== null) secrets.push(bob.token);
  const dm = bob === null ? null
    : (await ok(world, alice.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: bob.principal.id })).conversation.id;
  const messagesPath = dm === null ? `/v2/channels/${room}/messages` : `/v1/dms/${String(dm)}/messages`;
  const send = async (body: string) => dm === null
    ? (await post(world, alice.token, room, body)).id
    : (await ok(world, alice.token, 'POST', messagesPath, postDMMessageResponseV1, { body, client_nonce: crypto.randomUUID() })).message.id;
  const editPath = (id: number) => `${messagesPath}/${String(id)}${dm === null ? '/body' : ''}`;
  const method = dm === null ? 'PUT' : 'PATCH';
  const readPath = dm === null ? messagesPath : `/v1/dms/${String(dm)}/changes`;
  const editElsewhere = async (id: number, body: string) => {
    expect((await call(world, alice.token, method, editPath(id), { body })).status).toBe(200);
  };
  const open = async (page: Page) => {
    await page.goto(world.appUrl);
    await signInWithPassword(page, author);
    await expect(statusLine(page)).toContainText('Connected');
    await openChannel(page, room);
    if (dm !== null) {
      await showView(page, 'Channels');
      await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: new RegExp(`^${peer}\\b`) }).click();
    }
    return page.locator(dm === null ? '.log' : '.dm-log');
  };
  return { send, editPath, method, readPath, editElsewhere, open };
}

async function begin(log: Locator, original: string) {
  const row = log.locator('ol > li').last();
  await expect(row.getByText(original, { exact: true })).toBeVisible();
  await row.getByRole('button', { name: /^More actions for/ }).click();
  await row.getByRole('menuitem', { name: 'Edit', exact: true }).click();
  const draft = row.getByRole('textbox', { name: /^Edit / });
  await draft.fill('My unsaved draft\nThe last line of my draft.');
  return {
    row, draft,
    save: row.getByRole('button', { name: 'Save', exact: true }),
    cancel: row.getByRole('button', { name: 'Cancel', exact: true }),
    notice: row.getByRole('status').filter({ hasText: warning }),
  };
}

for (const kind of ['channel', 'dm'] as const) {
  test(`#3873 ${kind} keeps the newest edit warning and buttons in view`, async ({ meet, secrets, world }) => {
    const fx = await setup(world, secrets, kind);
    await fx.send(Array.from({ length: 44 }, (_, i) => `Earlier line ${String(i + 1)}`).join('\n'));
    await fx.send('Earlier message');
    const phone = await meet({ viewport: sizes[0], isMobile: true, hasTouch: true });
    const desk = await meet({ viewport: sizes[2] });
    const edits = new Set<string>();
    for (const { page } of [phone, desk]) {
      page.on('websocket', (socket) => socket.on('framereceived', ({ payload }) => {
        if (typeof payload === 'string' && payload.includes('edited_at')) edits.add(payload);
      }));
    }
    const phoneLog = await fx.open(phone.page);
    for (const viewport of sizes) {
      const wide = viewport.width === sizes[2].width;
      const page = wide ? desk.page : phone.page;
      if (!wide) await page.setViewportSize(viewport);
      const log = wide ? await fx.open(page) : phoneLog;
      for (const length of ['short', 'long'] as const) {
        const original = `Edit me on ${String(viewport.width)} (${length})`;
        const id = await fx.send(original);
        const { row, draft, save, cancel, notice } = await begin(log, original);
        const newer = length === 'short' ? 'A short newer version.' : longText;
        await fx.editElsewhere(id, newer);
        await expect.poll(() => [...edits].some((frame) =>
          frame.includes(`"id":${String(id)}`) && frame.includes(JSON.stringify(newer)))).toBe(true);

        const doubleClick = viewport.width === 1280 && length === 'short';
        if (doubleClick) await save.dblclick();
        else await save.click();
        const shots = process.env['CONCH_EDIT_CONFLICT_SHOTS'];
        if (shots) await page.screenshot({ path: join(shots, `${kind}-${String(viewport.width)}-${length}-after.png`) });

        await expect(notice).toBeInViewport({ ratio: 1 });
        await expect(save).toBeInViewport({ ratio: 1 });
        await expect(cancel).toBeInViewport({ ratio: 1 });
        await expect(draft).toBeInViewport({ ratio: 1 });
        if (!doubleClick) await expect(draft).toBeFocused();
        await expectFits(page, kind);

        const quote = row.getByRole('region', { name: 'Newer message text' });
        expect(await quote.textContent()).toBe(newer);
        if (length === 'long') {
          await draft.press('Tab');
          await expect(quote).toBeFocused();
          await quote.press('End');
          await expect.poll(() => quote.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
          expect(await quote.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
        }
        if (doubleClick) {
          // The app deliberately requires a fresh click after this interval.
          await page.waitForTimeout(600);
          await save.click();
          await expect(row.getByText('The last line of my draft.', { exact: false })).toBeVisible();
        } else await cancel.click();
        await expect(draft).toHaveCount(0);
      }
    }
  });

  test(`#3873 ${kind} holds Save until it reads edits from a break`, async ({ meet, secrets, world }) => {
    const fx = await setup(world, secrets, kind);
    const id = await fx.send('Before the break');
    const { page, context } = await meet();
    await page.addInitScript(() => {
      const sockets: WebSocket[] = [];
      Object.assign(window, {
        editTestSockets: sockets,
        WebSocket: class extends WebSocket {
          constructor(url: string | URL, protocols?: string | string[]) {
            super(url, protocols);
            sockets.push(this);
          }
        },
      });
    });
    const log = await fx.open(page);
    const { draft, save, notice, row } = await begin(log, 'Before the break');
    await expect(save).toBeEnabled();
    let writes = 0;
    page.on('request', (request) => {
      if (request.method() === fx.method && new URL(request.url()).pathname === fx.editPath(id)) writes++;
    });
    const trySave = async () => {
      if (kind === 'channel') await draft.press('Enter');
      else await save.evaluate((button: HTMLButtonElement) => { button.click(); });
      expect(writes).toBe(0);
      await expect(draft).toHaveValue('My unsaved draft\nThe last line of my draft.');
      await expect(notice).toHaveCount(0);
    };

    await context.setOffline(true);
    await page.evaluate(() => {
      for (const socket of (window as unknown as { editTestSockets: WebSocket[] }).editTestSockets.splice(0)) socket.close();
    });
    await expect(save).toHaveAttribute('aria-disabled', 'true');
    await trySave();
    await fx.editElsewhere(id, 'Edited during the break');

    let release = () => {};
    const released = new Promise<void>((resolve) => { release = resolve; });
    const reading = (url: URL) => url.pathname === fx.readPath;
    try {
      await page.route(reading, async (route) => {
        await released;
        await route.continue();
      });
      const reread = page.waitForRequest((request) => request.method() === 'GET' && reading(new URL(request.url())));
      await context.setOffline(false);
      await reread;
      await expect(save).toHaveAttribute('aria-disabled', 'true');
      await trySave();
    } finally {
      release();
    }
    await expect(save).toBeEnabled();
    await save.click();
    await expect(notice).toBeInViewport({ ratio: 1 });
    await expect(row.getByRole('region', { name: 'Newer message text' })).toHaveText('Edited during the break');
    expect(writes).toBe(0);
  });
}

test('#3873 a direct message can be edited without the person stream', async ({ meet, secrets, world }) => {
  const fx = await setup(world, secrets, 'dm');
  const id = await fx.send('Before the edit');
  const { page } = await meet();
  await page.routeWebSocket('**/v1/events/person/ws**', (ws) => ws.close());
  await page.clock.install();
  const log = await fx.open(page);
  const row = log.locator(`li[data-message$=":${String(id)}"]`);
  await row.hover();
  await row.getByRole('button', { name: /^More actions/ }).click();
  await page.getByRole('menuitem', { name: 'Edit' }).click();
  await row.getByRole('textbox', { name: 'Edit message' }).fill('My draft');
  const save = row.getByRole('button', { name: 'Save' });
  // The changes are polled for every 15 s, and that lets Save through.
  await page.clock.fastForward(16_000);
  await expect(save).not.toHaveAttribute('aria-disabled');
  await save.click();
  await expect(row.locator('.dm-body')).toHaveText('My draft');
});

async function holdSave(page: Page, fx: Awaited<ReturnType<typeof setup>>, id: number) {
  let release = () => {};
  const held = new Promise<void>((resolve) => { release = resolve; });
  const matches = (url: URL) => url.pathname === fx.editPath(id);
  await page.route(matches, async (route) => {
    await held;
    await route.continue();
  }, { times: 1 });
  return {
    sent: page.waitForRequest((request) => request.method() === fx.method && matches(new URL(request.url()))),
    release,
  };
}

test('#3917 a channel edit waits for a save already sent', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const fx = await setup(world, secrets, 'channel');
  await fx.send('The next message to edit');
  const id = await fx.send('First edit');
  const { page } = await meet();
  const log = await fx.open(page);
  const { draft, row } = await begin(log, 'First edit');
  const next = log.locator('ol > li').filter({ hasText: 'The next message to edit' });
  const held = await holdSave(page, fx, id);
  try {
    await draft.press('Enter');
    await held.sent;
    await next.getByRole('button', { name: /^More actions for/ }).press('Enter');
    await page.getByRole('menuitem', { name: 'Edit', exact: true }).press('Enter');
    await expect(page.getByRole('alertdialog', { name: 'Discard your edit?' })).toHaveCount(0);
    await expect(next.getByRole('status')).toHaveText('Saving your other edit. This one opens after it.');
    await expect(draft).toBeVisible();
    held.release();
    await expect(next.getByRole('textbox', { name: /^Edit / })).toBeFocused();
    await expect(row.getByText('The last line of my draft.')).toBeAttached();
  } finally {
    held.release();
  }
});

for (const kind of ['channel', 'dm'] as const) {
  test(`#3917 ${kind} keeps the reader's place when an edit finishes saving`, { tag: '@cross' }, async ({ meet, secrets, world }) => {
    const fx = await setup(world, secrets, kind);
    for (let n = 1; n <= 12; n++) {
      await fx.send(`Earlier message ${String(n)}${'\nand another line'.repeat(5)}`);
    }
    const id = await fx.send('Edit at the end');
    const { page } = await meet({ viewport: { width: 1000, height: 600 } });
    const log = await fx.open(page);
    const { draft, save, row } = await begin(log, 'Edit at the end');
    const held = await holdSave(page, fx, id);
    try {
      if (kind === 'channel') await draft.press('Enter');
      else {
        await draft.press('Tab');
        await expect(save).toBeFocused();
        await page.keyboard.press('Enter');
        // Put focus inside the editor as it would be while reading its text.
        await draft.focus();
      }
      await held.sent;
      await log.hover();
      await page.mouse.wheel(0, -650);
      await expect(row).not.toBeInViewport();
      const top = await log.evaluate((el) => el.scrollTop);
      held.release();
      await expect(row.getByText('The last line of my draft.')).toBeAttached();
      await expect(draft).toHaveCount(0);
      await page.evaluate(() => new Promise<void>((done) => {
        requestAnimationFrame(() => requestAnimationFrame(() => { done(); }));
      }));
      expect(await log.evaluate((el) => el.scrollTop)).toBe(top);
      await expect(row).not.toBeInViewport();
    } finally {
      held.release();
    }
  });
}
