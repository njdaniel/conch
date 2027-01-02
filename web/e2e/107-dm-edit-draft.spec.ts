import { join } from 'node:path';
import { openDMResponseV1, postDMMessageResponseV1, redeemInviteResponseV1 } from '../src/schema/generated';
import { makeChannel, makeMemberLink } from './api';
import { accountPassword, expect, expectFits, openChannel, showView, signInWithPassword, statusLine, test } from './fixtures';
import { call, ok } from './world';

test('#3882 a direct message edit keeps its draft and failed save and warns before replacing newer text', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  for (const viewport of [{ width: 1280, height: 800 }, { width: 390, height: 844 }]) {
    await test.step(`At ${String(viewport.width)} px`, async () => {
      const room = `edit-draft-${String(viewport.width)}-${Date.now().toString(36)}`;
      await makeChannel(world, room);
      const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 3, landing_channels: [room] });
      secrets.push(code);
      const redeem = async (name: string) => {
        const person = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
        secrets.push(person.token);
        return person;
      };
      const author = await redeem(`${room}-writer`);
      const peer = await redeem(`${room}-first-peer`);
      const other = await redeem(`${room}-second-peer`);
      const open = async (peerId: number) => (await ok(world, author.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peerId })).conversation.id;
      const id = await open(peer.principal.id);
      await open(other.principal.id);

      const messages = `/v1/dms/${String(id)}/messages`;
      const post = async (body: string) => (await ok(world, author.token, 'POST', messages, postDMMessageResponseV1, { body, client_nonce: crypto.randomUUID() })).message.id;
      await post(Array.from({ length: 45 }, (_, n) => `Earlier line ${String(n + 1)}`).join('\n'));
      const original = 'I can send the notes on Tuesday.';
      const draftText = 'I can send the notes on Thursday.\nDoes that work for you?';
      const newer = 'I can send the notes on Wednesday.';
      const editedId = await post(original);
      const path = `${messages}/${String(editedId)}`;
      await post(Array.from({ length: 45 }, (_, n) => `Later line ${String(n + 1)}`).join('\n'));

      const phone = viewport.width === 390;
      const { page } = await meet({ viewport, isMobile: phone, hasTouch: phone });
      await page.goto(world.appUrl);
      await signInWithPassword(page, author.principal.name);
      await expect(statusLine(page)).toContainText('Connected');
      await openChannel(page, room);
      await showView(page, 'Channels');
      const inbox = page.getByRole('navigation', { name: 'Direct messages' });
      const choose = (name: string) => inbox.getByRole('button', { name: new RegExp(`^${name}\\b`) }).click();
      const conversation = (name: string) => page.getByRole('region', { name: `Conversation with ${name}` });
      const first = conversation(peer.principal.name);
      const second = conversation(other.principal.name);
      const log = first.getByRole('log', { name: 'Messages' });
      const row = log.locator(`li[data-message$=":${String(editedId)}"]`);
      const editor = row.getByRole('textbox', { name: 'Edit message' });
      const back = async () => {
        if (phone) await page.getByRole('main').getByRole('button', { name: 'Back', exact: true }).click();
      };

      await choose(peer.principal.name);
      await expect(log.getByText(/Later line 45/)).toBeInViewport();
      await row.scrollIntoViewIfNeeded();
      await expect(row.getByText(original, { exact: true })).toBeInViewport();
      await row.getByRole('button', { name: /^More actions for/ }).click();
      await page.getByRole('menuitem', { name: 'Edit', exact: true }).click();
      await editor.fill(draftText);

      const shots = process.env['CONCH_DM_EDIT_DRAFT_SHOTS'];
      let release = () => {};
      const released = new Promise<void>((resolve) => { release = resolve; });
      const patch = (url: URL) => url.pathname === path;
      await page.route(patch, async (route) => {
        await released;
        await route.fulfill({ status: 429 });
      }, { times: 1 });
      const requested = page.waitForRequest((request) => request.method() === 'PATCH' && patch(new URL(request.url())));
      try {
        await row.getByRole('button', { name: 'Save', exact: true }).click();
        await requested;
        await back();
        await choose(other.principal.name);
        await expect(second.getByText(/No messages yet/)).toBeVisible();
        await expect(editor).toHaveCount(0);
      } finally {
        release();
      }
      expect((await (await requested).response())?.status()).toBe(429);

      await back();
      await choose(peer.principal.name);
      await expect(editor).toHaveValue(draftText);
      const failure = row.getByRole('alert').filter({ hasText: 'You are sending too fast. Wait a moment.' });
      await expect(failure).toBeVisible();
      if (shots !== undefined) {
        await failure.scrollIntoViewIfNeeded();
        await page.screenshot({
          path: join(shots, `dm-edit-refused-${String(viewport.width)}.png`),
          mask: [page.locator('.status-server, .user-server')],
          maskColor: '#111418',
        });
      }

      await back();
      await choose(other.principal.name);
      await expect(second.getByText(/No messages yet/)).toBeVisible();
      await expect(editor).toHaveCount(0);
      expect((await call(world, author.token, 'PATCH', path, { body: newer })).status).toBe(200);

      await back();
      await choose(peer.principal.name);
      await expect(editor).toHaveValue(draftText);
      await expect(editor).not.toBeFocused();
      await expect.poll(() => log.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThanOrEqual(1);
      await expect(row).not.toBeInViewport();

      let writes = 0;
      page.on('request', (request) => {
        if (request.method() === 'PATCH' && new URL(request.url()).pathname === path) writes++;
      });
      await row.getByRole('button', { name: 'Save', exact: true }).click();
      await expect(row.getByRole('status').filter({ hasText: 'This message changed while you were editing. Save again to replace it.' })).toBeInViewport();
      await expect(row.getByRole('region', { name: 'Newer message text' })).toHaveText(newer);
      await expect(editor).toHaveValue(draftText);
      expect(writes).toBe(0);
      await expectFits(page, 'direct message edit');
      if (shots !== undefined) await page.screenshot({
        path: join(shots, `dm-edit-${String(viewport.width)}.png`),
        mask: [page.locator('.status-server, .user-server')],
        maskColor: '#111418',
      });
    });
  }
});

test('#3882 the editor of a message far away stays in view, and waits for a save under way', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  test.setTimeout(90_000);
  const room = `edit-far-${Date.now().toString(36)}`;
  await makeChannel(world, room);
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [room] });
  secrets.push(code);
  const redeem = async (name: string) => {
    const person = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
    secrets.push(person.token);
    return person;
  };
  const author = await redeem(`${room}-writer`);
  const peer = await redeem(`${room}-peer`);
  const { conversation } = await ok(world, author.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });
  const messages = `/v1/dms/${String(conversation.id)}/messages`;
  for (let n = 1; n <= 16; n++) {
    await ok(world, author.token, 'POST', messages, postDMMessageResponseV1, { body: `Message ${String(n)}${'\nand another line'.repeat(4)}`, client_nonce: crypto.randomUUID() });
  }
  for (const viewport of [{ width: 1280, height: 800 }, { width: 390, height: 844 }]) {
    const saved = `Saved at ${String(viewport.width)} px`;
    const { page } = await meet({ viewport });
    await page.goto(world.appUrl);
    await signInWithPassword(page, author.principal.name);
    await expect(statusLine(page)).toContainText('Connected');
    await showView(page, 'Channels');
    await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: new RegExp(`^${peer.principal.name}\\b`) }).click();
    const log = page.getByRole('log', { name: 'Messages' });
    const rows = log.locator('li[data-message]');
    await expect(rows).toHaveCount(16);
    const edit = async (n: number) => {
      await rows.nth(n).scrollIntoViewIfNeeded();
      await rows.nth(n).hover();
      await rows.nth(n).getByRole('button', { name: /^More actions/ }).click();
      await page.getByRole('menuitem', { name: 'Edit', exact: true }).click();
    };
    const box = (n: number) => rows.nth(n).getByRole('textbox', { name: 'Edit message' });
    const stays = async (n: number) => {
      await expect(box(n)).toBeFocused();
      // Longer than the page takes to put a row back where it was.
      await page.evaluate(async () => {
        for (let i = 0; i < 16; i++) await new Promise((done) => { requestAnimationFrame(done); });
      });
      await expect(box(n)).toBeInViewport({ ratio: 0.9 });
    };
    // Downwards to the last message, where the log ends, and up again. Each
    // question comes up at the message that is being edited.
    for (const [from, to] of [[1, 15], [15, 1], [1, 8]] as const) {
      await edit(from);
      await box(from).fill('Something else');
      await edit(to);
      const discard = page.getByRole('alertdialog', { name: 'Discard your edit?' }).getByRole('button', { name: 'Discard', exact: true });
      await expect(discard).toBeInViewport();
      await discard.click();
      await stays(to);
      await page.keyboard.press('Escape');
      await expect(page.locator('.message-editor')).toHaveCount(0);
    }

    // During a save nothing is asked: the next edit waits for it.
    let release = () => {};
    const released = new Promise<void>((resolve) => { release = resolve; });
    await page.route((url) => url.pathname.startsWith(`${messages}/`), async (route) => {
      await released;
      await route.continue();
    }, { times: 1 });
    await edit(1);
    await box(1).fill(saved);
    await rows.nth(1).getByRole('button', { name: 'Save', exact: true }).click();
    await edit(15);
    await expect(rows.nth(15).getByText('Saving your other edit. This one opens after it.')).toBeInViewport();
    await expect(page.getByRole('alertdialog')).toHaveCount(0);
    release();
    await stays(15);
    await expect(rows.nth(1).getByText(saved, { exact: true })).toBeAttached();
  }
});
