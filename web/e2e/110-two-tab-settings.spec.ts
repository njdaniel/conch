import type { Page } from '@playwright/test';
import { makeChannel, memberOf, post } from './api';
import { expect, openChannel, showView, signIn, statusLine, test } from './fixtures';
import { call, ok, type World } from './world';
import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';

const stamp = () => Math.random().toString(36).slice(2, 10);
const settings = (page: Page) => page.getByRole('dialog', { name: 'Settings' });
const settingsButton = (page: Page) => page.getByRole('button', { name: /^Settings(?:, signed in as .+)?$/ });
const closeSettings = (page: Page) => settings(page).getByRole('button', { name: 'Close', exact: true }).click();
const actions = (page: Page, channel: string) => page.getByRole('navigation', { name: 'Channels' }).getByRole('button', { name: `Actions for ${channel}` });
const favorites = (page: Page) => page.getByRole('group', { name: 'Favorites' });
const bell = (page: Page) => page.getByRole('button', { name: /^Notifications(?: \(\d+\))?$/ });
const center = (page: Page) => page.getByRole('region', { name: 'Notifications', exact: true });
const channelSettingsPath = (url: URL) => url.pathname === '/v1/notifications/channels';

async function newMember(world: World, secrets: string[]) {
  const name = `before-${stamp()}`;
  const { principal } = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name });
  const { token } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(principal.id)}/credentials`, createCredentialResponseV1, { label: name });
  secrets.push(token);
  return { name, token, id: principal.id };
}

async function makeRoom(world: World, id: number) {
  const name = `two-tab-${stamp()}`;
  await makeChannel(world, name);
  await memberOf(world, name, id, true);
  return name;
}

async function favorite(page: Page, channel: string) {
  await actions(page, channel).click();
  await page.getByRole('menuitem', { name: 'Favorite', exact: true }).click();
  await expect(favorites(page).getByRole('button', { name: channel, exact: true })).toBeVisible();
}

async function channelNotifications(page: Page, channel: string) {
  await showView(page, 'Channels');
  await actions(page, channel).click();
  await page.getByRole('menuitem', { name: 'Notifications…' }).click();
  return page.getByRole('group', { name: `Notifications for ${channel}` });
}

test('an open name field follows a rename and keeps text typed afterward', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const who = await newMember(world, secrets);
  const room = await makeRoom(world, who.id);
  const { page: a, context } = await meet();
  await signIn(a, world, who.token, who.name);
  const b = await context.newPage();
  await b.goto(world.appUrl);
  for (const page of [a, b]) {
    await openChannel(page, room);
    await settingsButton(page).click();
    await settings(page).getByRole('button', { name: 'Change your name' }).click();
  }
  const fieldA = settings(a).getByLabel('New name');
  const fieldB = settings(b).getByLabel('New name');
  await expect(fieldB).toHaveValue(who.name);
  const next = `after-${stamp()}`;
  await fieldA.fill(next);
  await fieldA.press('Enter');
  await expect(settings(a).getByText(`Your name is now ${next}`)).toBeVisible();
  await expect(fieldB).toHaveValue(next);
  await fieldB.press('Enter');
  await expect(settings(b).getByText('That is already your name')).toBeVisible();
  expect((await call(world, who.token, 'GET', '/v1/whoami')).body).toMatchObject({ name: next });

  const draft = `draft-${stamp()}`;
  await fieldB.fill(draft);
  const third = `later-${stamp()}`;
  await fieldA.fill(third);
  await fieldA.press('Enter');
  await expect(settings(b).getByText(/Your name changed while you were typing/)).toBeVisible();
  await expect(fieldB).toHaveValue(draft);
});

test('two tabs keep both favorites and show them without a reload', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const who = await newMember(world, secrets);
  const first = await makeRoom(world, who.id);
  const second = await makeRoom(world, who.id);
  const { page: a, context } = await meet();
  await signIn(a, world, who.token, who.name);
  const b = await context.newPage();
  await b.goto(world.appUrl);
  await expect(statusLine(b)).toContainText('Connected');
  for (const page of [a, b]) await showView(page, 'Channels');
  await expect(actions(b, second)).toBeVisible();
  await favorite(a, first);
  await favorite(b, second);
  for (const page of [a, b]) {
    for (const channel of [first, second]) await expect(favorites(page).getByRole('button', { name: channel, exact: true })).toBeVisible();
  }
  await a.reload();
  await showView(a, 'Channels');
  for (const channel of [first, second]) await expect(favorites(a).getByRole('button', { name: channel, exact: true })).toBeVisible();
});

test('a channel muted in one tab stays quiet in the other open tab', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const who = await newMember(world, secrets);
  const room = await makeRoom(world, who.id);
  const side = await makeRoom(world, who.id);
  const other = await makeRoom(world, who.id);
  const speaker = await newMember(world, secrets);
  for (const channel of [room, other]) await memberOf(world, channel, speaker.id, true);

  const { page: a, context } = await meet();
  await signIn(a, world, who.token, who.name);
  await openChannel(a, side);
  await settingsButton(a).click();
  await settings(a).getByLabel('Message notifications').selectOption('all');
  await closeSettings(a);
  const b = await context.newPage();
  const firstRead = b.waitForResponse((response) => channelSettingsPath(new URL(response.url())) && response.ok());
  await b.goto(world.appUrl);
  await firstRead;
  await openChannel(b, side);
  // The other open tab should update even if it cannot read from the server.
  await b.route(channelSettingsPath, (route) => route.abort());

  // A separate browser keeps its own storage, like a second device.
  const { page: remote } = await meet();
  const remoteRead = remote.waitForResponse((response) => channelSettingsPath(new URL(response.url())) && response.ok());
  await signIn(remote, world, who.token, who.name);
  await remoteRead;
  await openChannel(remote, side);
  const remoteMenu = await channelNotifications(remote, room);
  await expect(remoteMenu.getByRole('radio', { name: 'None' })).not.toBeChecked();

  const menu = await channelNotifications(a, room);
  await menu.getByRole('radio', { name: 'None' }).check();
  await expect(menu.getByRole('radio', { name: 'None' })).toBeChecked();
  await menu.getByRole('button', { name: 'Done' }).click();
  const otherMenu = await channelNotifications(b, room);
  await expect(otherMenu.getByRole('radio', { name: 'None' })).toBeChecked();
  await otherMenu.getByRole('button', { name: 'Done' }).click();

  const quiet = `Muted ${stamp()}`;
  const audible = `Delivery control ${stamp()}`;
  await post(world, speaker.token, room, quiet);
  await post(world, speaker.token, other, audible);
  for (const page of [a, b]) {
    await bell(page).click();
    await expect(center(page)).toContainText(audible);
    await expect(center(page)).not.toContainText(quiet);
  }

  // Move past the focus cooldown without waiting on the wall clock.
  await remote.clock.setFixedTime(new Date(Date.now() + 15_000));
  await remote.bringToFront();
  await remote.evaluate(() => { window.dispatchEvent(new Event('focus')); });
  await expect(remoteMenu.getByRole('radio', { name: 'None' })).toBeChecked();
});
