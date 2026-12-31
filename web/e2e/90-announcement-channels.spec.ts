import { errorV0 } from '../src/schema/generated';
import { announcementLine, channelAnnouncementOnly } from '../src/announcement';
import { channelSettingsResponseV1, createChannelResponseV1, type ChannelPosting, type ChannelSettingsRequestV1, type CreateChannelRequestV1 } from '../src/schema/channel';
import { post } from './api';
import { expect, expectFits, openChannel, signIn, test } from './fixtures';
import { call, ok, principalId } from './world';

test('a live announcement switch preserves reading and reactions, and only managers can post', async ({ meet, world }) => {
  const channel = `progress-${Date.now().toString(36)}`;
  const managerToken = world.tokens.browser;
  const ordinaryToken = world.tokens.nick;
  const create: CreateChannelRequestV1 = { name: channel, visibility: 'private' };
  const made = await ok(world, managerToken, 'POST', '/v1/channels', createChannelResponseV1, create);
  const memberId = await principalId(world, ordinaryToken);
  const added = await call(world, world.tokens.operator, 'PUT', `/v1/channels/${channel}/members/${String(memberId)}`);
  expect(added.status).toBeLessThan(300);
  const change = async (posting: ChannelPosting) => {
    const req: ChannelSettingsRequestV1 = { posting };
    const result = await ok(world, world.tokens.operator, 'PUT', `/v1/channels/${String(made.channel.id)}/settings`, channelSettingsResponseV1, req);
    expect(result.channel.posting).toBe(posting);
  };

  const root = await post(world, managerToken, channel, 'Progress so far');
  const { page: member } = await meet();
  const { page: manager } = await meet();
  await signIn(member, world, ordinaryToken, 'nick-test');
  await signIn(manager, world, managerToken, 'browser-test');
  await openChannel(member, channel);
  await openChannel(manager, channel);
  const compose = member.getByLabel(`Message #${channel}`);
  const managerCompose = manager.getByLabel(`Message #${channel}`);
  await expect(compose).toBeEnabled();

  // Delay one send until the server has changed modes, while the browser
  // still starts the request as a normal send.
  let entered = () => {};
  let release = () => {};
  const sending = new Promise<void>((resolve) => { entered = resolve; });
  const switched = new Promise<void>((resolve) => { release = resolve; });
  const path = `/v2/channels/${channel}/messages`;
  await member.route(`**${path}*`, async (route) => {
    if (route.request().method() === 'POST') {
      entered();
      await switched;
    }
    await route.continue();
  });

  const log = member.getByRole('log', { name: 'Messages' });
  const message = log.locator(`[data-message-id="${String(root.id)}"]`).first();
  const more = message.getByRole('button', { name: /^More actions for / });
  try {
    await compose.fill('Draft kept after refusal');
    await compose.press('Enter');
    await sending;
    await more.click();
    await message.getByRole('menuitem', { name: 'Reply', exact: true }).click();
    const thread = member.getByRole('region', { name: /^Thread around / });
    const reply = thread.getByRole('button', { name: 'Send reply' });
    await expect(reply).toBeVisible();
    await change('managers');
    release();

    await expect(compose).toHaveCount(0);
    await expect(reply).toHaveCount(0);
    await expect(thread.getByText(announcementLine, { exact: true })).toBeVisible();
    await expect(log.getByText('Draft kept after refusal', { exact: true })).toBeVisible();
    await expect(log.getByText('Failed', { exact: true })).toBeVisible();
    await expect(log.getByRole('button', { name: 'Retry', exact: true })).toHaveCount(0);
    await expect(message.locator('.body').first()).toHaveText('Progress so far');
    await expectFits(member, 'announcement conversation with a read-only thread');

    const refused = await call(world, ordinaryToken, 'POST', path, { body: 'Direct write' });
    expect(refused.status).toBe(403);
    expect(errorV0(refused.body)).toHaveLength(0);
    expect(refused.body).toMatchObject({ code: channelAnnouncementOnly });
    const reacted = await call(world, ordinaryToken, 'PUT', `${path}/${String(root.id)}/reactions/${encodeURIComponent('👍')}`);
    expect(reacted.status).toBe(200);

    await expect(managerCompose).toBeEnabled();
    await managerCompose.fill('Manager update');
    await managerCompose.press('Enter');
    await expect(log.getByText('Manager update', { exact: true })).toBeVisible();

    await change('everyone');
    await expect(compose).toBeEnabled();
    await expect(reply).toBeVisible();
    await log.getByRole('button', { name: 'Retry', exact: true }).click();
    await expect(manager.getByRole('log', { name: 'Messages' }).getByText('Draft kept after refusal', { exact: true })).toBeVisible();
  } finally {
    release();
    await change('everyone');
  }
});
