// Mute for everyone, in the browser (issue #3609): alice speaks with her camera
// on, bob and carol are in the same voice room, and mona, who manages the
// channel, mutes alice and lifts it again, all against the voice world's
// pinned LiveKit. Four people, each on a page of their own.
//
// What it asserts: the button on alice's name in the channel list works before
// mona joined, without a question. Bob and carol stop receiving her tone and
// see the mark on her name and her tile; her camera's frames go on arriving;
// her page says who can't hear her, never that it sends, and not who did it.
// The member list says the same as the call, and lifts it. The key alice held
// throughout sends nothing; a fresh press is heard, with no new join. The same
// from a page that is in the call. Bob is offered no such button.
//
// Alice's microphone is a synthetic tone (synthetic-mic.ts) and the camera is
// Chromium's fake one. Without Docker it fails when CI is set and is skipped
// otherwise, as in 10-voice.
//
// What it does not prove: a real microphone, the desktop app's helper, another
// browser, or a server older than the mute (serverMute.test.tsx has that).
import type { Page } from '@playwright/test';
import { redeemInviteResponseV1 } from '../src/schema/generated';
import { makeMemberLink } from './api';
import { accountPassword, expect, inVoiceList, occupantRow, sendingText, test } from './fixtures';
import { enter, expectClean, inbound, joinVoice, leave, leaveVoice, type EnterOptions, type Someone } from './people';
import { floorOf, recordHeard, syntheticMicrophone, toneLevels, tracksAt } from './synthetic-mic';
import { dockerAvailable, startVoiceWorld, type Member, type VoiceWorld } from './voice-world';
import { loadWorld, ok, type World } from './world';

// The tone, and the levels that say it is heard: 65-who-hears-whom's.
const tones = [450] as const;
const marginDb = 20;
const minFloorDb = -60;
const mutedLine = "Muted by a moderator. Others can't hear you.";

const voice = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });
const members = (page: Page) => page.getByRole('region', { name: 'Members list' });

// Keeps each change of the words of the send state (.voice-tx).
const recordSaid = () => {
  const w = window as unknown as { __said: string[] };
  w.__said = [];
  let last = '';
  new MutationObserver(() => {
    const text = document.querySelector('.voice-tx')?.textContent ?? '';
    if (text === last) return;
    last = text;
    w.__said.push(text);
  }).observe(document, { subtree: true, childList: true, characterData: true });
};
const said = (page: Page) => page.evaluate(() => (window as unknown as { __said: string[] }).__said.splice(0));

test.describe('Mute for everyone', () => {
  let world: World;
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({}, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('browser voice needs Docker for the pinned LiveKit image, and there is none');
      info.skip(true, 'Docker is not available; the browser voice suite needs it (it fails, rather than skips, when CI is set)');
      return;
    }
    world = loadWorld();
    vw = await startVoiceWorld(world);
    stopWorld = vw.stop;
    // Members may turn a camera on, as in 44-camera.
    const read = await vw.api(vw.operator, 'GET', '/v1/permissions');
    expect(read.status).toBe(200);
    const { revision } = JSON.parse(read.text) as { revision: number };
    const put = await vw.api(vw.operator, 'PUT', '/v1/permissions', { revision, changes: [{ permission: 'use_camera', role: 'member', granted: true }] });
    expect(put.status, put.text).toBe(200);
  });
  test.afterAll(() => {
    stopWorld?.();
  });

  // A member with a sign-in of their own who manages the channel.
  async function manager(name: string): Promise<Member> {
    const here = { ...world, origin: vw.origin };
    const { code } = await makeMemberLink(here, vw.operator, { kind: 'member', max_uses: 1, landing_channels: [vw.channel] });
    vw.addSecret(code);
    const { principal, token } = await ok(here, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
    vw.addSecret(token);
    const put = await vw.api(vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(principal.id)}`, { manages: true, can_decide: false });
    expect(put.status, put.text).toBe(204);
    return { id: principal.id, name, token };
  }

  test('a manager mutes alice as she speaks, from a list, and lifts it; the others stop hearing her and see why', async ({ browser }) => {
    test.setTimeout(240_000);
    const open: Someone[] = [];
    const come = async (m: Member, options: EnterOptions = {}) => {
      const p = await enter(browser, vw, m, options);
      open.push(p);
      return p;
    };
    const listens: EnterOptions = { before: async (page) => { await page.addInitScript(recordHeard); } };
    try {
      const alice = await come(vw.alice, {
        before: async (page) => {
          await page.addInitScript(syntheticMicrophone, { frequency: tones[0], on: true });
          await page.addInitScript(recordSaid);
        },
      });
      const bob = await come(vw.bob, listens);
      const carol = await come(vw.carol, listens);
      let joins = 0;
      alice.page.on('request', (r) => {
        if (r.method() === 'POST' && r.url().endsWith('/voice/session')) joins++;
      });
      for (const p of [alice, bob, carol]) await joinVoice(p, 'Join voice');
      const mona = await come(await manager('mona'));
      const line = voice(alice.page).locator('.voice-tx');

      await voice(alice.page).getByRole('button', { name: 'Camera', exact: true }).click();
      await expect(voice(alice.page)).toContainText('Sending video', { timeout: 30_000 });
      const others = [bob, carol] as const;
      for (const p of others) await voice(p.page).getByRole('button', { name: 'Show video (1)' }).click({ timeout: 15_000 });
      const frames = async (p: Someone) => (await inbound(p.page)).frames;
      const framesGoOn = async () => {
        for (const p of others) {
          const before = await frames(p);
          await expect.poll(() => frames(p), { message: `${p.member.name} gets new frames of alice's camera`, timeout: 30_000 }).toBeGreaterThan(before + 10);
        }
      };
      await framesGoOn();

      const floors = new Map<Someone, number>();
      for (const p of others) floors.set(p, floorOf(await toneLevels(p.page, tones, 1500), minFloorDb));
      const hears = async (p: Someone, ms = 300) => tracksAt(await toneLevels(p.page, tones, ms), floors.get(p) ?? minFloorDb, marginDb, 0) > 0;
      const expectHeard = async (want: boolean) => {
        for (const p of others) await expect.poll(() => hears(p), { message: `${p.member.name} hears alice: ${String(want)}`, timeout: 15_000 }).toBe(want);
      };
      const press = async () => {
        await alice.page.getByRole('heading', { name: 'Conch' }).click();
        await alice.page.keyboard.down('Backquote');
      };
      const row = (p: Someone) => occupantRow(inVoiceList(p.page, vw.channel), vw.alice.name);
      const tile = (p: Someone) => p.page.locator('figure').filter({ has: p.page.locator('.call-person-name', { hasText: vw.alice.name }) });
      const menu = mona.page.getByRole('group', { name: `${vw.alice.name} in voice` });

      await press();
      await expect(line).toHaveText(sendingText);
      await expectHeard(true);

      // Bob, a member, finds no such button on her name.
      await row(bob).click();
      await expect(bob.page.getByRole('group', { name: `${vw.alice.name} in voice` })).toBeVisible();
      await expect(bob.page.getByRole('button', { name: /for everyone$/ })).toHaveCount(0);
      await bob.page.keyboard.press('Escape');

      // Mona is not in voice. One press, as alice speaks.
      await said(alice.page);
      await row(mona).click();
      await expect(menu.getByRole('button', { name: 'Remove from voice' })).toBeVisible();
      await menu.getByRole('button', { name: 'Mute for everyone' }).click();
      await expect(menu.getByRole('button', { name: 'Unmute for everyone' })).toBeVisible();
      await expect(line).toHaveText(mutedLine);
      await expectHeard(false);
      for (const p of others) {
        expect(await hears(p, 1500), `${p.member.name}: her tone after it ended`).toBe(false);
        await expect(row(p)).toHaveAccessibleName(/muted by a moderator/);
        await expect(tile(p).locator('.call-server-muted')).toBeVisible();
      }
      await expect(row(mona)).toHaveAccessibleName(/muted by a moderator/);
      await framesGoOn();
      await expect(voice(alice.page).getByRole('button', { name: 'Camera', exact: true })).toHaveAttribute('aria-pressed', 'true');

      // A new press neither sends nor says so, and nothing says who did it.
      await alice.page.keyboard.up('Backquote');
      await alice.page.keyboard.down('Backquote');
      await expect(line).toHaveText(mutedLine);
      for (const p of others) expect(await hears(p, 1500), `${p.member.name}: her tone on a press while muted`).toBe(false);
      const words = await said(alice.page);
      expect(words.filter((t) => sendingText.test(t)), 'said to be sending while muted').toEqual([]);
      await expect(voice(alice.page)).not.toContainText('mona');

      // The member list says the same, and lifts it.
      await mona.page.keyboard.press('Escape');
      const inList = members(mona.page).locator('li').filter({ has: mona.page.locator('.ag-name').getByText(vw.alice.name, { exact: true }) });
      await expect(inList.getByRole('img', { name: 'Muted by a moderator' })).toBeVisible();
      await inList.getByRole('button', { name: `Actions for ${vw.alice.name}` }).click();
      await inList.getByRole('menuitem', { name: 'Unmute for everyone' }).click();
      await expect(line).toHaveText('You can talk again.', { timeout: 15_000 });
      await expect(inList.getByRole('img', { name: 'Muted by a moderator' })).toHaveCount(0);
      for (const p of others) {
        await expect(row(p)).not.toHaveAccessibleName(/muted by a moderator/);
        await expect(tile(p).locator('.call-server-muted')).toHaveCount(0);
        expect(await hears(p, 1500), `${p.member.name}: her tone on the key held through both`).toBe(false);
      }

      await alice.page.keyboard.up('Backquote');
      await press();
      await expect(line).toHaveText(sendingText);
      await expectHeard(true);
      expect(joins, 'sessions alice asked for').toBe(1);

      // The same from inside the call. Alice leaves while muted, and the
      // member list still offers to lift it.
      await joinVoice(mona, 'Join voice');
      await row(mona).click();
      await menu.getByRole('button', { name: 'Mute for everyone' }).click();
      await expect(line).toHaveText(mutedLine);
      await expectHeard(false);
      await alice.page.keyboard.up('Backquote');
      await leaveVoice(alice);
      await expect(row(mona)).toHaveCount(0, { timeout: 15_000 });
      await expect(inList.getByRole('img', { name: 'Muted by a moderator' })).toBeVisible();
      await inList.getByRole('button', { name: `Actions for ${vw.alice.name}` }).click();
      await inList.getByRole('menuitem', { name: 'Unmute for everyone' }).click();
      await expect(inList.getByRole('img', { name: 'Muted by a moderator' })).toHaveCount(0);
      await joinVoice(alice, 'Join voice');
      await press();
      await expectHeard(true);
      await alice.page.keyboard.up('Backquote');

      for (const p of open) await expectClean(vw, p);
    } finally {
      for (const p of open) await leave(p);
    }
  });
});
