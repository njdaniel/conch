// Issue #3258 (Permissions V2 B7b): the console's views of temporary voice
// rooms, against the real server.
//
// The real server says that it has them. One from before them says nothing of
// it, and the first test tells the page that (withoutRooms, below): there is no
// settings screen, and a permission row that says why. This server has no
// LiveKit and so starts no room, so the page is told how many are open
// (withRooms): the settings, the lobby mark and the limits are still the real
// server's, read and written there.
import type { BrowserContextOptions, Page } from '@playwright/test';
import { createChannelResponse } from '../src/schema/channel';
import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';
import { permissionAuditPageV1, permissionsResponseV1, temporaryRoomSettingsV1 } from '../src/schema/permission';
import { temporaryRoomsDisclosure, temporaryRoomsNotYet } from '../src/admin/temporaryRooms';
import { credentialField, expect, expectFits, phoneSizes, statusLine, test } from './fixtures';
import { call, ok, type World } from './world';

const wide: BrowserContextOptions = { viewport: { width: 1440, height: 900 } };
const row = 'Start temporary voice rooms';
const settingsPath = '/v1/temporary-rooms/settings';

const settingsOf = (world: World) => ok(world, world.tokens.operator, 'GET', settingsPath, temporaryRoomSettingsV1);
const permissionsOf = (world: World) => ok(world, world.tokens.operator, 'GET', '/v1/permissions', permissionsResponseV1);

async function put(world: World, path: string, body: unknown): Promise<void> {
  const reply = await call(world, world.tokens.operator, 'PUT', path, body);
  expect(reply.status, `PUT ${path}: ${JSON.stringify(reply.body)}`).toBeLessThan(300);
}

async function operatorIn(page: Page, world: World, token: string): Promise<void> {
  await page.goto(world.appUrl);
  await (await credentialField(page)).fill(token);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText('Connected');
}

// withoutRooms has the page told what a server from before temporary rooms
// says: the settings without `available` and the number.
async function withoutRooms(page: Page): Promise<void> {
  await page.route(`**${settingsPath}`, async (route) => {
    const response = await route.fetch();
    if (!response.ok()) {
      await route.fulfill({ response });
      return;
    }
    const { enabled, grace_seconds } = (await response.json()) as { readonly enabled: boolean; readonly grace_seconds: number };
    await route.fulfill({ response, json: { enabled, grace_seconds } });
  });
}

// withRooms has the page told how many temporary rooms are open. Everything
// else in the answers is the server's own.
async function withRooms(page: Page, open: () => number): Promise<void> {
  await page.route(`**${settingsPath}`, async (route) => {
    const response = await route.fetch();
    if (!response.ok()) {
      await route.fulfill({ response });
      return;
    }
    const json = { ...((await response.json()) as object), rooms_open: open() };
    expect(temporaryRoomSettingsV1(json), 'the faked settings').toEqual([]);
    await route.fulfill({ response, json });
  });
  await page.route('**/v1/audit/permissions?*', async (route) => {
    const response = await route.fetch();
    if (!response.ok()) {
      await route.fulfill({ response });
      return;
    }
    const page = (await response.json()) as { readonly activity: object };
    const json = { ...page, activity: { ...page.activity, temporary_rooms_open: open() } };
    expect(permissionAuditPageV1(json), 'the faked audit page').toEqual([]);
    await route.fulfill({ response, json });
  });
}

for (const [size, options, phone] of [['1440×900', wide, false], [phoneSizes[2][0], phoneSizes[2][1], true]] as const) {
  test(`P3258 at ${size} a server from before temporary rooms says so, and offers no switch for them`, async ({ meet, world }) => {
    const before = await permissionsOf(world);
    const { page } = await meet(options);
    await withoutRooms(page);
    await operatorIn(page, world, world.tokens.operator);
    await page.getByRole('button', { name: 'Settings' }).click();
    if (phone) await page.getByRole('button', { name: 'Roles and permissions', exact: true }).tap();
    const roles = page.getByRole('region', { name: 'Roles and permissions' });
    await expect(roles.getByText(temporaryRoomsNotYet, { exact: true }).first()).toBeVisible();
    const members = roles.getByRole(phone ? 'switch' : 'checkbox', { name: `${row}, Members`, exact: true });
    await expect(members).toHaveAttribute('aria-disabled', 'true');
    await expect(members).toHaveAccessibleDescription(temporaryRoomsNotYet);
    await expect(members).not.toBeChecked();
    await members.focus();
    await page.keyboard.press('Space');
    await expect(members).not.toBeChecked();
    await expect(roles.getByText(temporaryRoomsDisclosure)).toHaveCount(0);
    await expect(roles.getByRole('button', { name: 'Save changes' })).toBeDisabled();
    await expectFits(page, `the temporary rooms row at ${size}`);
    if (phone) {
      await page.getByRole('button', { name: 'Back to administration' }).tap();
      await expect(page.locator('.admin-console').getByRole('button', { name: 'Channels', exact: true })).toBeVisible();
      await expect(page.getByRole('button', { name: 'Temporary voice rooms', exact: true })).toHaveCount(0);
    } else await expect(page.getByRole('region', { name: 'Temporary voice rooms', exact: true })).toHaveCount(0);
    expect((await permissionsOf(world)).revision, 'nothing was changed').toBe(before.revision);
  });
}

test('P3258 the owner turns temporary rooms on, finds the lobby, changes a limit, and is told what turning them off closes', async ({ meet, world }) => {
  const before = await settingsOf(world);
  expect(before, 'the real server has temporary rooms').toMatchObject({ available: true, rooms_open: 0 });
  const lobby = `p3258-lobby-${Date.now().toString(36)}`;
  const channel = (await ok(world, world.tokens.operator, 'POST', '/v0/channels', createChannelResponse, { name: lobby })).channel;
  let open = 2;
  try {
    await put(world, `/v1/channels/${String(channel.id)}/settings`, { visibility: 'public', temporary_room_lobby: true });
    await put(world, settingsPath, { enabled: false, grace_seconds: 60 });
    const { page } = await meet(wide);
    await withRooms(page, () => open);
    await operatorIn(page, world, world.tokens.operator);
    await page.getByRole('button', { name: 'Settings' }).click();
    const rooms = page.getByRole('region', { name: 'Temporary voice rooms', exact: true });
    await expect(rooms.getByText(temporaryRoomsDisclosure)).toBeVisible();
    await expect(rooms.getByRole('list', { name: 'Warnings about temporary voice rooms' })).toHaveText('2 temporary rooms are open.');
    await expect(page.getByRole('list', { name: 'Warnings about these permissions' })).toContainText('2 temporary rooms are open.');

    // On, by keyboard, with a longer grace period.
    const box = rooms.getByRole('checkbox', { name: 'Temporary voice rooms are on in this community' });
    await box.focus();
    await page.keyboard.press('Space');
    await rooms.getByLabel('Seconds an empty room stays open').fill('120');
    await page.keyboard.press('Enter');
    await expect(rooms.getByText('Saved.', { exact: true })).toBeVisible();
    expect(await settingsOf(world)).toMatchObject({ enabled: true, grace_seconds: 120 });

    // A limit: the server's dry run first, then the save.
    const name = 'Temporary rooms in this community at once';
    const form = rooms.getByRole('form', { name: `Change ${name}`, exact: true });
    await form.getByLabel('New value').fill('3');
    await form.getByRole('button', { name: `Set ${name}`, exact: true }).click();
    await expect(rooms.getByRole('region', { name: 'What these limits change' })).toContainText(`${name}: from`);
    await rooms.getByRole('button', { name: 'Save limits' }).click();
    await expect(rooms.locator('[data-limit="temporary_rooms_at_once"]')).toContainText('set on this server, 3');
    expect((await permissionsOf(world)).limits?.find((l) => l.limit === 'temporary_rooms_at_once')?.value).toBe(3);

    // The lobby, and the way to its settings.
    await rooms.getByRole('button', { name: `Channel settings for ${lobby}`, exact: true }).click();
    await expect(page.getByRole('list', { name: 'Every channel' }).getByRole('button', { name: `Actions for ${lobby}`, exact: true })).toBeFocused();

    // Off: asked first, with the number of that moment. Cancel changes nothing.
    open = 3;
    await box.uncheck();
    const save = rooms.getByRole('button', { name: 'Save settings' });
    await save.click();
    const question = rooms.getByRole('group', { name: 'Confirm turning temporary voice rooms off' });
    await expect(question).toBeFocused();
    await expect(question).toContainText('closes every open room at once and takes everyone in them out of voice. 3 temporary rooms are open.');
    await question.getByRole('button', { name: 'Cancel' }).click();
    await expect(save).toBeFocused();
    expect((await settingsOf(world)).enabled).toBe(true);
    await save.click();
    open = 0;
    await question.getByRole('button', { name: 'Turn off and close every room' }).click();
    await expect(rooms.getByText('Temporary voice rooms are off, and every room is closed.')).toBeVisible();
    await expect(rooms.getByRole('list', { name: 'Warnings about temporary voice rooms' })).toHaveCount(0);
    expect((await settingsOf(world)).enabled).toBe(false);

    // The history names these changes in words, under its own filter.
    const history = page.getByRole('button', { name: /^Permission history/ });
    await history.click();
    const list = page.getByRole('region', { name: 'Permission history' });
    await list.getByRole('combobox').selectOption({ label: 'Temporary rooms' });
    await expect(list.getByText(/Changed the temporary room settings/).first()).toBeVisible();
  } finally {
    await put(world, settingsPath, { enabled: before.enabled, grace_seconds: before.grace_seconds });
    await put(world, `/v1/channels/${String(channel.id)}/settings`, { temporary_room_lobby: false, visibility: 'private' });
    const now = await permissionsOf(world);
    if (now.limits?.find((l) => l.limit === 'temporary_rooms_at_once')?.value !== undefined) {
      await put(world, '/v1/permissions', { revision: now.revision, limits: [{ limit: 'temporary_rooms_at_once', clear: true }] });
    }
  }
});

test('P3258 an operator without the right gets neither the screen nor the number of open rooms', async ({ meet, secrets, world }) => {
  const name = `p3258-operator-${Date.now().toString(36)}`;
  const { principal } = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name });
  await put(world, `/v1/principals/${String(principal.id)}/role`, { role: 'operator' });
  const { token } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(principal.id)}/credentials`, createCredentialResponseV1, { label: name });
  secrets.push(token);
  // The answer itself holds no number for them.
  expect((await ok(world, token, 'GET', settingsPath, temporaryRoomSettingsV1)).rooms_open).toBeUndefined();
  const { page } = await meet(wide);
  // Even were the page told a number, it would not show it.
  await withRooms(page, () => 4);
  await operatorIn(page, world, token);
  await page.getByRole('button', { name: 'Settings' }).click();
  await expect(page.getByRole('region', { name: 'Roles and permissions' }).getByText(row, { exact: true })).toBeVisible();
  await expect(page.getByRole('region', { name: 'Temporary voice rooms', exact: true })).toHaveCount(0);
  await expect(page.getByText(/temporary rooms are open/)).toHaveCount(0);
});
