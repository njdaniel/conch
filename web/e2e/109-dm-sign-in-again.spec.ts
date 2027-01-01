import { listDMMessagesResponseV1, openDMResponseV1, redeemInviteResponseV1 } from '../src/schema/generated';
import { makeChannel, makeMemberLink } from './api';
import { accountPassword, expect, openChannel, showView, signInWithPassword, statusLine, test } from './fixtures';
import { ok } from './world';

test('#3897 a revoked sign-in gives a direct message draft back to the same person', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const room = `dm-sign-in-again-${Date.now().toString(36)}`;
  await makeChannel(world, room);
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [room] });
  secrets.push(code);
  const redeem = async (suffix: string) => {
    const person = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: `${room}-${suffix}`, password: accountPassword });
    secrets.push(person.token);
    return person;
  };
  const author = await redeem('author');
  const peer = await redeem('peer');
  const { conversation } = await ok(world, author.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });
  const path = `/v1/dms/${String(conversation.id)}`;

  const { page } = await meet();
  await page.goto(world.appUrl);
  const chooseDm = () => page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: new RegExp(`^${peer.principal.name}\\b`) }).click();
  const open = async () => {
    await signInWithPassword(page, author.principal.name);
    await expect(statusLine(page)).toContainText('Connected');
    await showView(page, 'Channels');
    await chooseDm();
  };
  const composer = page.getByRole('textbox', { name: `Message to ${peer.principal.name}` });
  const stored = () => page.evaluate(() => sessionStorage.getItem('conch.web.drafts'));
  const text = 'I was going to ask about';
  await open();
  await composer.fill(text);
  await expect.poll(stored).toContain(text);

  // Revoke the browser's credential just as it asks for the history.
  await openChannel(page, room);
  await page.route((url) => url.pathname === `${path}/messages`, async (route) => {
    const revoked = await route.fetch({ url: `${new URL(route.request().url()).origin}/v1/credentials/current`, method: 'DELETE' });
    expect(revoked.status()).toBe(204);
    await route.fulfill({ response: await route.fetch() });
  }, { times: 1 });
  await chooseDm();
  await expect(page.getByText('Signed out: the credential is no longer valid')).toBeVisible();
  await expect.poll(stored).toBeNull();
  await page.unrouteAll({ behavior: 'wait' });

  await open();
  await expect(composer).toHaveValue(text);
  await expect.poll(stored).toContain(text);
  const { messages } = await ok(world, author.token, 'GET', `${path}/messages`, listDMMessagesResponseV1);
  expect(messages).toEqual([]);
});
