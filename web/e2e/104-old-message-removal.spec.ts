// Issue #3855: removing a message below the loaded window must not hide the
// history between it and the oldest message on the page.
import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';
import { makeChannel, memberOf, post } from './api';
import { expect, messages, openChannel, signIn, test } from './fixtures';
import { call, ok, type World } from './world';

async function person(world: World, secrets: string[], channel: string, label: string) {
  const name = `e3855-${label}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 7)}`;
  const made = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name });
  const issued = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(made.principal.id)}/credentials`, createCredentialResponseV1, { label: name });
  secrets.push(issued.token);
  await memberOf(world, channel, made.principal.id, true);
  return { name, token: issued.token };
}

test('P3855 an old removal stays out of the loaded window until its older page arrives', async ({ meet, secrets, world }) => {
  const channel = `e3855-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 7)}`;
  await makeChannel(world, channel);
  const author = await person(world, secrets, channel, 'author');
  const reader = await person(world, secrets, channel, 'reader');
  const posted = [];
  for (let n = 1; n <= 250; n++) posted.push(await post(world, author.token, channel, `P3855 message ${String(n)}`));
  const target = posted[29];
  const oldestLoaded = posted[150];
  if (target === undefined || oldestLoaded === undefined) throw new Error('missing posted messages');

  const { page } = await meet();
  let removalFrame = false;
  page.on('websocket', (socket) => {
    socket.on('framereceived', (frame) => {
      const payload = String(frame.payload);
      if (payload.includes(`"id":${String(target.id)},`) && payload.includes('"removed":true')) removalFrame = true;
    });
  });
  await signIn(page, world, reader.token, reader.name);
  await openChannel(page, channel);
  const rows = messages(page).locator('.messages > li[data-message-id]');
  const row = (id: number) => messages(page).locator(`[data-message-id="${String(id)}"]`);
  await expect(rows).toHaveCount(100);
  await expect(rows.first()).toHaveAttribute('data-message-id', String(oldestLoaded.id));

  const path = `/v2/channels/${encodeURIComponent(channel)}/messages/${String(target.id)}/own`;
  expect((await call(world, author.token, 'DELETE', path)).status).toBe(204);
  await expect.poll(() => removalFrame).toBe(true);
  await page.evaluate(() => new Promise<void>((resolve) => { requestAnimationFrame(() => { requestAnimationFrame(() => { resolve(); }); }); }));
  await expect(row(target.id)).toHaveCount(0);
  await expect(messages(page).getByText('This message was removed by its author.', { exact: true })).toHaveCount(0);
  await expect(rows).toHaveCount(100);
  await expect(rows.first()).toHaveAttribute('data-message-id', String(oldestLoaded.id));

  const older = page.getByRole('button', { name: 'Load older messages', exact: true });
  await older.click();
  await expect(rows).toHaveCount(200);
  await older.click();
  await expect(rows).toHaveCount(250);
  await expect(older).toHaveCount(0);
  await expect(row(target.id).getByText('This message was removed by its author.', { exact: true })).toBeVisible();
  await expect(row(target.id)).not.toContainText(target.body);
});
