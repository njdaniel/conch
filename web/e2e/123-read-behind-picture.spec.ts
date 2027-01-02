// Issue #3941: a message that arrives behind an enlarged picture is not read.
// The viewer is a small box over a backdrop too dark to read through; on a
// phone its box left strips of the log uncovered, and the mark moved. The
// stored mark is read before and after the viewer closes.
//
// A direct message shows its files as chips and has no viewer. There the
// viewer's own markup is put on the page, to be drawn with its own rules.
import type { Page } from '@playwright/test';
import { dmConversationV1, openDMResponseV1, postDMMessageResponseV1, redeemInviteResponseV1 } from '../src/schema/generated';
import { fileAttachmentPayloadSchema } from '../src/schema/file';
import { postMessageResponseV2 } from '../src/schema/message';
import { attach, makeChannel, makeMemberLink, post, readState, reply, upload } from './api';
import { accountPassword, expect, showView, signInWithPassword, statusLine, test } from './fixtures';
import { ok, type World } from './world';

const stamp = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;
let next = 0;

// A tall picture of one colour, which the browser draws: on a phone its
// viewer leaves only strips of the log uncovered.
async function picture(page: Page): Promise<{ readonly filename: string; readonly mediaType: string; readonly bytes: Uint8Array<ArrayBuffer> }> {
  const bytes = await page.evaluate(async () => {
    const canvas = Object.assign(document.createElement('canvas'), { width: 340, height: 650 });
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('no canvas');
    context.fillStyle = '#a0cdf5';
    context.fillRect(0, 0, canvas.width, canvas.height);
    const blob = await new Promise<Blob | null>((done) => { canvas.toBlob(done, 'image/png'); });
    if (blob === null) throw new Error('no picture');
    return [...new Uint8Array(await blob.arrayBuffer())];
  });
  return { filename: 'photo.png', mediaType: 'image/png', bytes: new Uint8Array(bytes) };
}

// Two new accounts and a channel they land in.
async function people(world: World, secrets: string[]) {
  const room = `p3941${stamp}${String(++next)}`;
  await makeChannel(world, room);
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [room] });
  secrets.push(code);
  const redeem = (name: string) => ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
  const me = await redeem(`${room}-me`);
  const peer = await redeem(`${room}-peer`);
  secrets.push(me.token, peer.token);
  return { room, me, peer };
}

async function signedIn(page: Page, world: World, name: string) {
  await page.goto(world.appUrl);
  await signInWithPassword(page, name);
  await expect(statusLine(page)).toContainText('Connected');
}

// Longer than the client waits between two marks (2 s).
const pastAMark = (page: Page) => page.waitForTimeout(3000);

const sizes = [{ width: 390, height: 844 }, { width: 1280, height: 800 }];

for (const viewport of sizes) {
  const size = `${String(viewport.width)}x${String(viewport.height)}`;

  test(`${size}: a channel message behind an enlarged picture is read once the viewer closes`, async ({ meet, world }) => {
    const { page, context } = await meet({ viewport });
    const secrets: string[] = [];
    try {
      const { room, me, peer } = await people(world, secrets);
      const first = await attach(world, peer.token, room, 'The photo.', [await picture(page)]);
      const mark = async () => (await readState(world, me.token)).find((state) => state.channel_id === first.channel_id)?.last_read_id;
      await signedIn(page, world, me.principal.name);
      await showView(page, 'Channels');
      await page.getByRole('navigation', { name: 'Channels', exact: true }).getByRole('button', { name: new RegExp(`^${room}\\b`) }).click();
      await showView(page, 'Chat');
      await expect.poll(mark).toBe(first.id);
      await page.getByRole('button', { name: 'Enlarge photo.png' }).click();
      const viewer = page.getByRole('dialog', { name: 'photo.png' });
      await expect(viewer).toBeVisible();
      const second = await post(world, peer.token, room, 'Behind the picture.');
      await expect(page.locator(`[data-message-id="${String(second.id)}"]`)).toBeAttached();
      await pastAMark(page);
      expect(await mark()).toBe(first.id);
      await viewer.getByRole('button', { name: 'Close' }).click();
      await expect.poll(mark).toBe(second.id);
    } finally {
      await context.close();
    }
  });

  test(`${size}: a thread reply behind an enlarged picture is read once the viewer closes and the thread is left`, async ({ meet, world }) => {
    const { page, context } = await meet({ viewport });
    const secrets: string[] = [];
    try {
      const { room, me, peer } = await people(world, secrets);
      const root = await post(world, peer.token, room, 'The root.');
      const photo = await picture(page);
      const file = await upload(world, peer.token, room, photo.filename, photo.mediaType, photo.bytes);
      const first = await ok(world, peer.token, 'POST', `/v2/channels/${room}/messages`, postMessageResponseV2, {
        body: 'The photo.', thread_root_id: root.id, payload: { schema: fileAttachmentPayloadSchema, data: { file_ids: [file.id] } },
      });
      const mark = async () => (await readState(world, me.token)).find((state) => state.channel_id === root.channel_id)?.last_read_id;
      await signedIn(page, world, me.principal.name);
      await showView(page, 'Channels');
      await page.getByRole('navigation', { name: 'Channels', exact: true }).getByRole('button', { name: new RegExp(`^${room}\\b`) }).click();
      await showView(page, 'Chat');
      await expect.poll(mark).toBe(first.message.id);
      await page.getByRole('button', { name: '1 reply' }).click();
      const phone = viewport.width < 700;
      const log = page.getByRole('log', { name: 'Messages' });
      const toEnd = () => log.evaluate((el) => { el.scrollTop = el.scrollHeight; });
      // A desktop's thread is in the log: be at its end, where the reply comes
      // into view. A phone's is a page over the log.
      if (!phone) await toEnd();
      await page.getByRole('button', { name: 'Enlarge photo.png' }).last().click();
      const viewer = page.getByRole('dialog', { name: 'photo.png' });
      await expect(viewer).toBeVisible();
      const second = await reply(world, peer.token, room, root.id, 'Behind the picture.');
      await expect(page.locator(`[data-message-id="${String(second.id)}"]`).first()).toBeAttached();
      if (!phone) await expect(log.locator(`:scope > ol > [data-message-id="${String(second.id)}"]`)).toBeInViewport();
      await pastAMark(page);
      expect(await mark()).toBe(first.message.id);
      await viewer.getByRole('button', { name: 'Close' }).click();
      // A phone's thread page hides the channel, as before: the reply counts
      // as new until the channel's end is in view again.
      if (phone) {
        await pastAMark(page);
        expect(await mark()).toBe(first.message.id);
        await page.getByRole('button', { name: 'Close thread' }).click();
        await expect(log).toBeVisible();
        await toEnd();
      }
      await expect.poll(mark).toBe(second.id);
    } finally {
      await context.close();
    }
  });

  test(`${size}: a direct message under the viewer's layer is read once it goes`, async ({ meet, world }) => {
    const { page, context } = await meet({ viewport });
    const secrets: string[] = [];
    try {
      const { me, peer } = await people(world, secrets);
      const { conversation } = await ok(world, me.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });
      const path = `/v1/dms/${String(conversation.id)}`;
      const send = async (body: string, from = peer) => (await ok(world, from.token, 'POST', `${path}/messages`, postDMMessageResponseV1, { body, client_nonce: `${stamp}-${String(++next)}` })).message;
      const mark = async () => (await ok(world, me.token, 'GET', path, dmConversationV1)).last_read_id;
      // The one who opened the conversation speaks first.
      await send('Hello.', me);
      const first = await send('The first message.');
      await signedIn(page, world, me.principal.name);
      await showView(page, 'Channels');
      await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: new RegExp(`^${peer.principal.name}\\b`) }).click();
      await expect.poll(mark).toBe(first.id);
      await page.evaluate(() => {
        const part = (parent: Element, name: string) => parent.appendChild(Object.assign(document.createElement('div'), { className: name }));
        const layer = part(document.body, 'attachment-dialog-layer');
        part(layer, 'attachment-dialog-backdrop');
        const box = part(layer, 'attachment-dialog');
        box.setAttribute('role', 'dialog');
        box.setAttribute('aria-modal', 'true');
        box.textContent = 'A picture';
      });
      const second = await send('Behind the picture.');
      await expect(page.locator('li[data-message]').filter({ hasText: 'Behind the picture.' })).toBeAttached();
      await pastAMark(page);
      expect(await mark()).toBe(first.id);
      await page.evaluate(() => { document.querySelector('.attachment-dialog-layer')?.remove(); });
      await expect.poll(mark).toBe(second.id);
    } finally {
      await context.close();
    }
  });
}
