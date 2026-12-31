// Profile pictures where the page knows a person by their id alone (issue
// #3763): the people under a voice channel, the voice panel's list, and the
// direct messages. One person is in voice in a real LiveKit, the other looks
// on, from that channel and from one the first is not in. Without Docker the
// test fails when CI is set and is skipped otherwise, as in 10-voice.
import type { Locator, Page } from '@playwright/test';
import { createChannelResponseV1, type CreateChannelRequestV1 } from '../src/schema/channel';
import { openDMResponseV1, postDMMessageResponseV1, redeemInviteResponseV1, type RedeemInviteRequestV2 } from '../src/schema/generated';
import { makeMemberLink, memberOf } from './api';
import { accountPassword, expect, openChannel, showView, signInWithPassword, statusLine, test } from './fixtures';
import { enter, expectClean, joinVoice } from './people';
import { dockerAvailable, startVoiceWorld, watchPage, type Member, type VoiceWorld } from './voice-world';
import { loadWorld, ok, type World } from './world';

// A square of one colour, as a PNG.
async function square(page: Page, colour: string): Promise<string> {
  return page.evaluate((fill) => {
    const canvas = document.createElement('canvas');
    canvas.width = canvas.height = 64;
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('No canvas');
    context.fillStyle = fill;
    context.fillRect(0, 0, 64, 64);
    return canvas.toDataURL('image/png').split(',')[1] ?? '';
  }, colour);
}

test.describe('faces', () => {
  let vw: VoiceWorld;
  let local: World;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the faces suite needs Docker for the pinned LiveKit image');
      info.skip(true, 'Docker is not available; the faces suite needs it');
      return;
    }
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
    const world = loadWorld();
    local = { ...world, origin: vw.origin, appUrl: vw.appUrl, tokens: { ...world.tokens, operator: vw.operator } };
  });
  test.afterAll(() => { stopWorld?.(); });

  test('P3763 a profile picture shows in the voice lists and the direct messages, is fetched once, and follows a change and a removal', async ({ browser }) => {
    test.setTimeout(120_000);
    // Direct messages need a sign-in of the person's own, so both redeem a link.
    const { code } = await makeMemberLink(local, vw.operator, { kind: 'member', max_uses: 2, landing_channels: [vw.channel] });
    const redeem = async (name: string): Promise<Member> => {
      const request: RedeemInviteRequestV2 = { code, name, password: accountPassword };
      const made = await ok(local, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, request);
      vw.addSecret(made.token);
      return { id: made.principal.id, name, token: made.token };
    };
    const tag = Date.now().toString(36);
    const [ada, bea] = [await redeem(`ada-${tag}`), await redeem(`bea-${tag}`)];
    // A channel of Bea's that Ada is not in.
    const elsewhere: CreateChannelRequestV1 = { name: `quiet-${tag}`, visibility: 'private' };
    await ok(local, vw.operator, 'POST', '/v1/channels', createChannelResponseV1, elsewhere);
    await memberOf(local, elsewhere.name, bea.id, true);
    const { conversation } = await ok(local, ada.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: bea.id });
    await ok(local, ada.token, 'POST', `/v1/dms/${String(conversation.id)}/messages`, postDMMessageResponseV1, { body: 'Are you joining?', client_nonce: `faces-${tag}` });

    const a = await enter(browser, vw, ada);
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
    try {
      const page = await context.newPage();
      const watch = await watchPage(page, vw);
      const fetched: string[] = [];
      page.on('request', (request) => {
        const url = new URL(request.url());
        if (/^\/v1\/principals\/\d+\/avatar$/.test(url.pathname)) fetched.push(`${url.pathname.split('/')[3] ?? ''}:${url.searchParams.get('v') ?? ''}`);
      });
      await page.goto(vw.appUrl);
      await signInWithPassword(page, bea.name);
      await expect(statusLine(page)).toContainText('Connected');
      // The password sign-in made a credential of its own.
      const credential = await page.evaluate(() => window.localStorage.getItem('conch.web.token') ?? '');
      expect(credential, 'the signed-in page stores a credential').not.toBe('');
      vw.addSecret(credential);
      await openChannel(page, vw.channel);
      await joinVoice(a, 'Watch only');

      const sidebar = page.getByRole('list', { name: `In voice in #${vw.channel}` }).getByRole('listitem').filter({ hasText: ada.name }).locator('.avatar');
      const panel = page.locator('.voice-roster li').filter({ hasText: ada.name }).locator('.avatar');
      const inbox = page.getByRole('navigation', { name: 'Direct messages' }).getByRole('listitem').filter({ hasText: ada.name });
      const dm = page.getByRole('region', { name: `Conversation with ${ada.name}` });
      const picture = async (avatar: Locator, where: string) => {
        await expect(avatar.locator('img'), `${where}: the picture`).toHaveAttribute('src', /^blob:/, { timeout: 15_000 });
        await expect(avatar).not.toHaveAttribute('data-initial');
      };
      const letter = (avatar: Locator, where: string) => expect(avatar, `${where}: the letter`).toHaveAttribute('data-initial', 'A', { timeout: 15_000 });
      const box = async (avatar: Locator) => {
        const { width, height } = await avatar.boundingBox() ?? { width: 0, height: 0 };
        return { width, height };
      };
      const set = async (colour: string | null) => {
        const body = colour === null ? undefined : (globalThis as unknown as { Buffer: { from(s: string, e: string): Uint8Array<ArrayBuffer> } }).Buffer.from(await square(page, colour), 'base64');
        const answer = await fetch(`${vw.origin}/v1/principals/${String(ada.id)}/avatar`, { method: body === undefined ? 'DELETE' : 'PUT', headers: { Authorization: `Bearer ${ada.token}`, 'Content-Type': 'image/png' }, body });
        expect(answer.ok, 'Ada sets the picture').toBe(true);
      };

      // The voice panel has its own list on a phone, before joining too; a
      // wider window has the sidebar's.
      const onPhone = async <T,>(look: () => Promise<T>): Promise<T> => {
        await page.setViewportSize({ width: 360, height: 740 });
        await showView(page, 'Voice');
        const seen = await look();
        await showView(page, 'Chat');
        await page.setViewportSize({ width: 1440, height: 900 });
        return seen;
      };

      // No picture: the letter, as before.
      const panelBefore = await onPhone(async () => {
        await letter(panel, 'the voice panel');
        return box(panel);
      });
      await letter(sidebar, 'the voice channel');
      await letter(inbox.locator('.avatar'), 'the direct messages');
      expect(fetched).toEqual([]);
      const before = [await box(sidebar), await box(inbox.locator('.avatar'))];

      // A picture set while the page is open comes by itself, once.
      await set('#111111');
      await picture(sidebar, 'the voice channel');
      await picture(inbox.locator('.avatar'), 'the direct messages');
      expect([await box(sidebar), await box(inbox.locator('.avatar'))], 'the sizes do not change').toEqual(before);
      expect(await onPhone(async () => {
        await picture(panel, 'the voice panel');
        return box(panel);
      }), 'nor does the voice panel’s').toEqual(panelBefore);

      // From a channel Ada is not in, she keeps it.
      await openChannel(page, elsewhere.name);
      await picture(sidebar, 'the voice channel, from another channel');
      await inbox.getByRole('button', { name: new RegExp(`^${ada.name}`) }).click();
      await picture(dm.locator('.dm-header .avatar'), 'the conversation’s header');
      await picture(dm.getByRole('listitem').filter({ hasText: 'Are you joining?' }).locator('.avatar'), 'her message');
      expect(fetched, 'one request for one picture').toHaveLength(1);
      expect(fetched[0]).toMatch(new RegExp(`^${String(ada.id)}:[0-9a-f]{64}$`));

      // Changed and removed, with her in no channel on the screen.
      const shown = await sidebar.locator('img').getAttribute('src');
      await set('#eeeeee');
      await expect(sidebar.locator('img')).not.toHaveAttribute('src', shown ?? '', { timeout: 15_000 });
      await picture(dm.locator('.dm-header .avatar'), 'the changed picture');
      expect(new Set(fetched).size, 'the new picture').toBe(2);
      expect(fetched, 'no picture twice').toHaveLength(2);
      await set(null);
      await letter(sidebar, 'removed, the voice channel');
      await letter(inbox.locator('.avatar'), 'removed, the direct messages');
      await letter(dm.locator('.dm-header .avatar'), 'removed, the conversation');
      expect(fetched).toHaveLength(2);
      await expectClean(vw, { page, watch, member: { token: credential } });
    } finally {
      await context.close();
      await a.close();
    }
  });
});
