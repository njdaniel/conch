// A new display name without a reload (issue #3816): in the other person's
// list of direct messages and open conversation, and on the person's own other
// pages.
import type { Page } from '@playwright/test';
import { createCredentialResponseV1, createPrincipalResponse, loginResponseV1, openDMResponseV1, postDMMessageResponseV1, renamePrincipalResponseV1 } from '../src/schema/generated';
import { makeChannel, memberOf } from './api';
import { accountPassword, expect, showView, signInWithPassword, statusLine, test } from './fixtures';
import { enrollPassword } from './ui-pass/client';
import { ok } from './world';

const list = (page: Page) => page.getByRole('navigation', { name: 'Direct messages' });
const row = (page: Page, name: string) => list(page).getByRole('button', { name: new RegExp(`^${name}\\b`) });

test('#3816 a new name reaches the direct messages and the person\'s own other page without a reload', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const room = `names-${Date.now().toString(36)}`;
  await makeChannel(world, room);
  // Without an invite: a server takes ten joins from one address in ten
  // minutes, and the other files of this run need them.
  const keep = (secret: string) => { secrets.push(secret); };
  const join = async (suffix: string) => {
    const name = `${room}-${suffix}`;
    const { operator } = world.tokens;
    const { principal } = await ok(world, operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name });
    const { token } = await ok(world, operator, 'POST', `/v1/principals/${String(principal.id)}/credentials`, createCredentialResponseV1, { label: name });
    keep(token);
    await memberOf(world, room, principal.id, true);
    await enrollPassword(world, { id: principal.id, name, token }, keep);
    const login = await ok(world, '', 'POST', '/v1/login', loginResponseV1, { name, password: accountPassword });
    if (login.next !== 'signed_in') throw new Error(`${name} has no sign-in of their own`);
    keep(login.token);
    return { principal, token: login.token };
  };
  const ann = await join('ann');
  const ben = await join('ben');
  const { conversation } = await ok(world, ann.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: ben.principal.id });
  await ok(world, ann.token, 'POST', `/v1/dms/${String(conversation.id)}/messages`, postDMMessageResponseV1, { body: 'Written under the old name', client_nonce: crypto.randomUUID() });

  // Ann on two pages and Ben on one, each in the conversation.
  const enter = async (who: string, peer: string) => {
    const { page } = await meet();
    await page.goto(world.appUrl);
    await signInWithPassword(page, who);
    await expect(statusLine(page)).toContainText('Connected');
    await showView(page, 'Channels');
    await row(page, peer).click();
    await expect(page.getByRole('region', { name: `Conversation with ${peer}` }).getByText('Written under the old name')).toBeVisible();
    // A reload would lose this.
    await page.evaluate(() => { Object.assign(window, { sameDocument: true }); });
    return page;
  };
  const pages = [await enter(ann.principal.name, ben.principal.name), await enter(ann.principal.name, ben.principal.name)];
  const peer = await enter(ben.principal.name, ann.principal.name);

  for (const suffix of ['anna', 'annabel']) {
    const name = `${room}-${suffix}`;
    await ok(world, ann.token, 'PUT', `/v1/principals/${String(ann.principal.id)}/name`, renamePrincipalResponseV1, { name });
    await expect(row(peer, name)).toBeVisible();
    const open = peer.getByRole('region', { name: `Conversation with ${name}`, exact: true });
    await expect(open.getByRole('heading', { name, exact: true })).toBeVisible();
    await expect(open.getByRole('listitem').filter({ hasText: 'Written under the old name' })).toContainText(name);
    for (const page of pages) {
      await expect(statusLine(page)).toContainText(name);
      await expect(page.getByRole('log', { name: 'Messages' }).getByRole('listitem').filter({ hasText: 'Written under the old name' })).toContainText(name);
    }
  }
  for (const page of [...pages, peer]) expect(await page.evaluate(() => 'sameDocument' in window)).toBe(true);
});
