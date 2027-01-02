// A channel's own notification level and a mute that ends (issue #1831),
// set from the channel's ⋯ menu against a real conchd: the setting is the
// server's, so it survives a reload, and the browser alerts by it. The spec
// makes its own people and channels, so no other spec's changes reach it.
import type { Page } from '@playwright/test';
import { post } from './api';
import { createChannelResponseV1, type CreateChannelRequestV1 } from '../src/schema/channel';
import { createCredentialResponseV1, createPrincipalResponse, type CreateCredentialRequestV1, type CreatePrincipalRequest } from '../src/schema/credential';
import { expect, signIn, test } from './fixtures';
import { call, ok, type World } from './world';

const nav = (page: Page) => page.getByRole('navigation', { name: 'Channels' });
const centerButton = (page: Page) => page.getByRole('button', { name: /^Notifications(?: \(\d+\))?$/ });
const alertItems = (page: Page) => page.getByRole('list', { name: 'Recent notifications' }).getByRole('listitem');

async function openCenter(page: Page): Promise<void> {
  if (await page.getByRole('region', { name: 'Notifications' }).isHidden()) await centerButton(page).click();
}

interface Member {
  readonly id: number;
  readonly name: string;
  readonly token: string;
}

async function member(world: World, secrets: string[], name: string): Promise<Member> {
  const principal: CreatePrincipalRequest = { kind: 'human', name };
  const id = (await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, principal)).principal.id;
  const credential: CreateCredentialRequestV1 = { label: name };
  const { token } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, credential);
  secrets.push(token);
  return { id, name, token };
}

async function channelWith(world: World, name: string, people: readonly Member[]): Promise<void> {
  const request: CreateChannelRequestV1 = { name, visibility: 'private' };
  await ok(world, world.tokens.operator, 'POST', '/v1/channels', createChannelResponseV1, request);
  for (const person of people) {
    const reply = await call(world, world.tokens.operator, 'PUT', `/v1/channels/${encodeURIComponent(name)}/members/${String(person.id)}`);
    expect(reply.status).toBeGreaterThanOrEqual(200);
    expect(reply.status).toBeLessThan(300);
  }
}

// channelPanel opens a channel's Notifications panel from its ⋯ menu.
async function channelPanel(page: Page, channel: string) {
  await nav(page).getByRole('button', { name: `Actions for ${channel}` }).click();
  await page.getByRole('menuitem', { name: 'Notifications…' }).click();
  return page.getByRole('group', { name: `Notifications for ${channel}` });
}

test('a channel set to Mentions, then None, from its menu: the server keeps it and the browser alerts by it', async ({ meet, secrets, world }) => {
  const tag = Date.now().toString(36).slice(-5);
  const reader = await member(world, secrets, `r1831-${tag}`);
  const poster = await member(world, secrets, `p1831-${tag}`);
  // quiet is the channel under test; loud stays at the defaults; side is
  // opened, so that neither of the others is read on screen.
  const [quiet, loud, side] = [`quiet-${tag}`, `loud-${tag}`, `side-${tag}`];
  for (const name of [quiet, loud, side]) await channelWith(world, name, [reader, poster]);

  const { page } = await meet();
  await signIn(page, world, reader.token, reader.name);
  await page.getByRole('button', { name: 'Settings' }).click();
  await page.getByLabel('Message notifications').selectOption('all');
  await page.getByRole('button', { name: 'Close', exact: true }).click();
  await nav(page).getByRole('button', { name: side, exact: true }).click();
  await expect(page.getByRole('heading', { name: side })).toBeVisible();

  let panel = await channelPanel(page, quiet);
  await expect(panel.getByRole('radio', { name: 'Default (all messages)' })).toBeChecked();
  await panel.getByRole('radio', { name: 'Mentions only' }).check();
  await expect(panel.getByRole('status')).toBeHidden();
  await panel.getByRole('button', { name: 'Done' }).click();

  // A plain message does not alert; a mention does. The mention comes after
  // the plain one on the same socket, so when it is here the plain one has
  // been decided.
  await post(world, poster.token, quiet, `${tag} plain`);
  await post(world, poster.token, quiet, `${tag} hello @${reader.name}`);
  await openCenter(page);
  await expect(alertItems(page)).toHaveCount(1);
  await expect(alertItems(page).first()).toContainText(`hello @${reader.name}`);

  // The level is the server's: a reload reads it back.
  await page.reload();
  await nav(page).getByRole('button', { name: side, exact: true }).click();
  panel = await channelPanel(page, quiet);
  await expect(panel.getByRole('radio', { name: 'Mentions only' })).toBeChecked();

  // None: not even a mention. A mention in loud, at the global All, comes
  // after it and is the only alert.
  await panel.getByRole('radio', { name: 'None' }).check();
  await expect(panel.getByRole('status')).toBeHidden();
  await panel.getByRole('button', { name: 'Done' }).click();
  await post(world, poster.token, quiet, `${tag} again @${reader.name}`);
  await post(world, poster.token, loud, `${tag} over here @${reader.name}`);
  await openCenter(page);
  await expect(alertItems(page)).toHaveCount(1);
  await expect(alertItems(page).first()).toContainText('over here');

  // A timed mute marks the row with when it ends, and Settings lists the
  // channel with Clear.
  panel = await channelPanel(page, quiet);
  await panel.getByRole('button', { name: 'For 15 minutes' }).click();
  await expect(panel.getByText(/^Muted until /)).toBeVisible();
  await panel.getByRole('button', { name: 'Done' }).click();
  await expect(nav(page).getByRole('img', { name: /^Muted until / })).toBeVisible();
  await page.getByRole('button', { name: 'Settings' }).click();
  await page.getByText('Channel notification settings', { exact: true }).click();
  const listed = page.getByRole('list', { name: 'Channels with their own notification setting' });
  await expect(listed.getByRole('listitem')).toHaveCount(1);
  await expect(listed).toContainText(`#${quiet}: None, Muted until`);
  await listed.getByRole('button', { name: `Clear the notification setting of #${quiet}` }).click();
  await expect(page.getByText(/No channel has its own setting/)).toBeVisible();
  await page.getByRole('button', { name: 'Close', exact: true }).click();
  await expect(nav(page).getByRole('img', { name: /^Muted/ })).toHaveCount(0);
});

test('a background tab lists a mention after its first channel settings read is refused', async ({ meet, secrets, world }, testInfo) => {
  const tag = Date.now().toString(36).slice(-5);
  const reader = await member(world, secrets, `r3923-${tag}`);
  const poster = await member(world, secrets, `p3923-${tag}`);
  const channel = `mention-${tag}`;
  const side = `side-${tag}`;
  await channelWith(world, channel, [reader, poster]);
  await channelWith(world, side, [reader]);

  const { page, context } = await meet();
  let release = () => {};
  const held = new Promise<void>((resolve) => { release = resolve; });
  let reads = 0;
  await page.route('**/v1/notifications/channels', async (route) => {
    if (++reads === 1) {
      await held;
      await route.fulfill({ status: 429, headers: { 'Retry-After': '1' }, body: 'Try again later' });
    } else {
      await route.continue();
    }
  });
  try {
    await signIn(page, world, reader.token, reader.name);
    await page.getByRole('button', { name: 'Settings' }).click();
    await page.getByLabel('Message notifications').selectOption('mentions');
    await page.getByRole('button', { name: 'Close', exact: true }).click();
    await nav(page).getByRole('button', { name: side, exact: true }).click();
    await expect(page.getByRole('heading', { name: side })).toBeVisible();
    await openCenter(page);
    const cdp = await context.newCDPSession(page);
    await cdp.send('Emulation.setFocusEmulationEnabled', { enabled: false });
    const other = await context.newPage();
    await other.bringToFront();
    if (testInfo.project.use.headless === false) {
      await expect.poll(() => page.evaluate(() => document.hasFocus())).toBe(false);
    }
    // Playwright's Chromium can keep both tabs marked visible.
    await page.evaluate(() => {
      Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' });
      document.dispatchEvent(new Event('visibilitychange'));
    });
    const refused = page.waitForResponse((response) => response.url().endsWith('/v1/notifications/channels') && response.status() === 429);
    release();
    await refused;
    await post(world, poster.token, channel, `hello @${reader.name}`);
    await expect(alertItems(page)).toHaveCount(1);
    await expect(alertItems(page).first()).toContainText(`hello @${reader.name}`);
    await expect.poll(() => reads).toBe(2);
  } finally {
    release();
  }
});
