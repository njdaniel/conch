import type { Page } from '@playwright/test';
import { createChannelResponse } from '../src/schema/channel';
import { makeMemberLink } from './api';
import { accountPassword, channelButton, expect, fillAccount, openChannel, statusLine, test } from './fixtures';
import { inviteUrl, ok, type World } from './world';

async function join(page: Page, world: World, name: string, channels: string[]) {
  const invite = await makeMemberLink(world, world.tokens.operator, { kind: 'member', landing_channels: channels, max_uses: 1 });
  await page.goto(inviteUrl(world, invite.code));
  await page.getByRole('button', { name: 'Create an account', exact: true }).click();
  await fillAccount(page, name);
  await expect(statusLine(page)).toContainText('Connected');
}

test('a device link is listed when the server made it and its answer was lost', async ({ meet, world, secrets }) => {
  secrets.push(accountPassword);
  const { page } = await meet({ viewport: { width: 1440, height: 900 } });
  await join(page, world, `device118-${Date.now().toString(36)}`, ['general']);
  await page.getByRole('button', { name: 'Settings', exact: true }).click();
  await page.getByRole('button', { name: 'Your sign-ins' }).click();
  const add = page.getByRole('region', { name: 'Add a device' });
  await expect(add.getByText('None open.')).toBeVisible();

  let made = 0;
  let reads = 0;
  await page.route('**/v1/sign-in-links/mine', async (route) => {
    if (route.request().method() === 'GET') {
      reads++;
      return route.continue();
    }
    const answer = await route.fetch();
    // The password question must reach the page. Cut only the answer that made the link.
    if (!answer.ok()) return route.fulfill({ response: answer });
    made++;
    await route.abort();
  });

  const label = add.getByLabel('Name for the device (optional)');
  await label.fill('Spare laptop');
  await add.getByRole('button', { name: 'Make a device link' }).click();
  const password = page.getByRole('dialog', { name: 'Confirm it is you' });
  await password.getByLabel('Your password').fill(accountPassword);
  await password.getByRole('button', { name: 'Confirm' }).click();
  await expect(add.getByRole('alert')).toHaveText('No answer from the server. This page cannot tell whether the link was made. It may exist now: look for it below before you make another.');
  await expect(label).toHaveValue('Spare laptop');
  const list = add.getByRole('list', { name: 'Open device links' });
  await expect(list.getByRole('listitem')).toHaveCount(1);
  await expect(list).toContainText('Spare laptop');
  expect([made, reads]).toEqual([1, 1]);
  await list.getByRole('button', { name: 'Close link' }).click();
  await expect(add.getByText('None open.')).toBeVisible();
});

test('leaving reads the channel list when the server did the work and its answer was lost', async ({ meet, world }) => {
  const suffix = Date.now().toString(36);
  const channel = `leave118-${suffix}`;
  await ok(world, world.tokens.operator, 'POST', '/v0/channels', createChannelResponse, { name: channel });
  const { page } = await meet({ viewport: { width: 1440, height: 900 } });
  // Hold back live membership notices so only the fresh read can remove the row.
  await page.routeWebSocket(/\/v1\/events\/(?:person\/)?ws/, () => undefined);
  await join(page, world, `member118-${suffix}`, ['general', channel]);
  await openChannel(page, 'general');

  let writes = 0;
  let reads = 0;
  let cut = false;
  await page.route((url) => url.pathname === `/v1/channels/${channel}/leave`, async (route) => {
    writes++;
    const answer = await route.fetch();
    expect(answer.status()).toBe(204);
    cut = true;
    await route.abort();
  });
  await page.route('**/v1/channels', async (route) => {
    if (cut && route.request().method() === 'GET') reads++;
    await route.continue();
  });
  const nav = page.getByRole('navigation', { name: 'Channels' });
  await nav.getByRole('button', { name: `Actions for ${channel}` }).click();
  await nav.getByRole('menuitem', { name: 'Leave channel' }).click();
  await nav.getByRole('button', { name: 'Yes, leave' }).click();
  await expect(nav.getByText(`No answer from the server. This page cannot tell whether you left #${channel}.`)).toBeVisible();
  await expect(channelButton(page, channel)).toHaveCount(0);
  expect([writes, reads]).toEqual([1, 1]);
});
