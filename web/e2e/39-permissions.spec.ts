// Issue #1019 (Admin A7, ADR-014): the console's Roles and permissions
// section, against the real server. The owner applies Personal and then Group
// from the preset cards, which choose the Private and Community member
// profiles (Permissions V2 B6, issue #3159); the owner turns Act as members off for operators,
// is shown what operators issued to others, and revokes one; a phone shows
// one list with a switch per row.
//
// The suite shares one server and these specs change its permissions
// document, so every test reads the document first and puts every cell it
// touched back in a `finally`, whatever happened. None of them skips on the
// document's state.
import type { BrowserContextOptions, Page } from '@playwright/test';
import type { CreateChannelRequestV1 } from '../src/schema/channel';
import { createCredentialResponseV1, createPrincipalResponse, type CreateCredentialRequestV1, type CreatePrincipalRequest } from '../src/schema/credential';
import { errorV0 } from '../src/schema/error';
import { permissionsResponseV1, type PermissionChangeV1, type PermissionsResponseV1, type PutPermissionsRequestV1 } from '../src/schema/permission';
import { memberOf } from './api';
import { credentialField, expect, expectFits, statusLine, test } from './fixtures';
import { call, ok, type World } from './world';

const stamp = Date.now().toString(36).slice(-6);

const read = (world: World) => ok(world, world.tokens.operator, 'GET', '/v1/permissions', permissionsResponseV1);

// restore puts back every cell that differs from before, by patch, and the
// lifetime channel cap a profile sets, and checks the server took them.
async function restore(world: World, before: PermissionsResponseV1): Promise<void> {
  const cap = (d: PermissionsResponseV1) => d.limits?.find((l) => l.limit === 'channels_per_member')?.value;
  const was = cap(before);
  let now = await read(world);
  if (cap(now) !== was) {
    const limits: NonNullable<PutPermissionsRequestV1['limits']> = [was === undefined ? { limit: 'channels_per_member', clear: true } : { limit: 'channels_per_member', value: was }];
    const put = await call(world, world.tokens.operator, 'PUT', '/v1/permissions', { revision: now.revision, limits });
    expect(put.status, `restoring the channel cap: ${JSON.stringify(put.body)}`).toBeLessThan(300);
    now = await read(world);
  }
  const changes: PermissionChangeV1[] = [];
  for (const row of now.rows) {
    const was = before.rows.find((r) => r.permission === row.permission);
    if (was === undefined) continue;
    if (!row.member_fixed && row.member !== was.member) changes.push({ permission: row.permission, role: 'member', granted: was.member });
    if (!row.operator_fixed && row.operator !== was.operator) changes.push({ permission: row.permission, role: 'operator', granted: was.operator });
  }
  if (changes.length === 0) return;
  // One patch: the server checks it as a whole, so the order of its cells does not matter.
  const put = await call(world, world.tokens.operator, 'PUT', '/v1/permissions', { revision: now.revision, changes });
  expect(put.status, `restoring the permissions: ${JSON.stringify(put.body)}`).toBeLessThan(300);
  expect(put.status).toBeGreaterThanOrEqual(200);
}

async function operatorIn(page: Page, world: World, token: string): Promise<void> {
  await page.goto(world.appUrl);
  await (await credentialField(page)).fill(token);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText('Connected');
}

async function makeOperator(world: World, name: string): Promise<{ readonly id: number; readonly token: string }> {
  const request: CreatePrincipalRequest = { kind: 'human', name };
  const id = (await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, request)).principal.id;
  const made = await call(world, world.tokens.operator, 'PUT', `/v1/principals/${String(id)}/role`, { role: 'operator' });
  expect(made.status, `making ${name} an operator: ${JSON.stringify(made.body)}`).toBeLessThan(300);
  const credential: CreateCredentialRequestV1 = { label: name };
  const token = (await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, credential)).token;
  return { id, token };
}

const desktop: BrowserContextOptions = { viewport: { width: 1440, height: 900 } };
const phone: BrowserContextOptions = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true };

test('A1019 at 1440×900 the owner applies Personal, then Group, from the preset cards', async ({ meet, world }) => {
  const before = await read(world);
  try {
    const { page } = await meet(desktop);
    await operatorIn(page, world, world.tokens.operator);
    await page.getByRole('button', { name: 'Settings' }).click();
    const region = page.getByRole('region', { name: 'Roles and permissions' });
    await expect(region.getByRole('table')).toBeVisible();
    // The words the design fixes are on the page.
    await expect(region.getByText("can sign in as, and post as, any member who isn't an owner")).toBeVisible();
    await expect(region.locator('tfoot').getByText('Owners hold every permission.')).toBeVisible();
    await expect(region.getByText('In their channels: add and remove members, rename, stop a share, moderate. Set per channel in Channels.')).toBeVisible();

    // A preset is chosen, dry-run (#3254), then saved.
    await region.getByRole('button', { name: 'Use Personal preset' }).click();
    await expect(region.getByRole('region', { name: 'What this changes' })).toBeVisible();
    await region.getByRole('button', { name: 'Save changes' }).click();
    await expect(region.getByText('Applied Personal server.')).toBeVisible();
    const personal = await read(world);
    expect(personal.preset).toBe('personal');
    expect(personal.profile).toBe('private');
    await expect(region.getByRole('region', { name: 'Member profile' })).toContainText('Member profile: Private');
    await expect(region.getByRole('checkbox', { name: 'Create public channels, Members' })).not.toBeChecked();
    await expect(region.getByRole('region', { name: 'Personal preset' })).toContainText('the members’ column matches this');

    await expect(region.getByRole('button', { name: 'Use Personal preset' })).toBeDisabled();

    // Group chooses Community (D-B6-2): members make public channels and
    // links but not private channels. The card says what it changes before,
    // and once applied it says so and offers nothing (#3466).
    const card = region.getByRole('region', { name: 'Group preset' });
    await expect(card).toContainText('Would turn on: Create public channels, Bring new people in, See the member directory.');
    await expect(card).toContainText('Would change: Channels one member creates in all, from none allowed to 10.');
    await region.getByRole('button', { name: 'Use Group preset' }).click();
    await region.getByRole('button', { name: 'Save changes' }).click();
    await expect(region.getByText('Applied Group server.')).toBeVisible();
    const group = await read(world);
    expect(group.preset).toBe('group');
    expect(group.profile).toBe('community');
    expect(group.limits?.find((l) => l.limit === 'channels_per_member')?.value).toBe(10);
    await expect(region.getByRole('region', { name: 'Member profile' })).toContainText('Member profile: Community');
    await expect(card).toContainText('the members’ column matches this');
    await expect(card).not.toContainText('Would');
    await expect(region.getByRole('button', { name: 'Use Group preset' })).toBeDisabled();
    await expect(region.getByRole('checkbox', { name: 'Create public channels, Members' })).toBeChecked();
    await expect(region.getByRole('checkbox', { name: 'Create private channels, Members' })).not.toBeChecked();
    await expect(region.getByRole('checkbox', { name: 'Bring new people in, Members' })).toBeChecked();
    // Private channels turned back on by hand: no preset matches, and the
    // card says it would turn them off again.
    const by = await call(world, world.tokens.operator, 'PUT', '/v1/permissions', { revision: group.revision, changes: [{ permission: 'create_private_channels', role: 'member', granted: true }] });
    expect(by.status).toBe(200);
    expect((await read(world)).preset ?? '').toBe('');
    await expect(card).toContainText('Would turn off: Create private channels.');
    await expect(region.getByRole('button', { name: 'Use Group preset' })).toBeEnabled();
    await expectFits(page, '1440×900: Roles and permissions');
  } finally {
    await restore(world, before);
  }
});

test('A1019 at 1440×900 a fixed cell explains itself on keyboard focus', async ({ meet, world }) => {
  const { page } = await meet(desktop);
  await operatorIn(page, world, world.tokens.operator);
  await page.getByRole('button', { name: 'Settings' }).click();
  const region = page.getByRole('region', { name: 'Roles and permissions' });
  const fixed = region.getByRole('checkbox', { name: 'Manage members, Members' });
  await fixed.focus();
  await expect(fixed).toBeFocused();
  await expect(fixed).toHaveAccessibleDescription('Fixed: members cannot hold this permission.');
  await expect(region.locator('.cell:focus-within .reason')).toBeVisible();
});

test('A3473 an operator’s unsaved member profile is dropped when the owner takes away permission to save', async ({ meet, secrets, world }) => {
  const before = await read(world);
  const writer = await makeOperator(world, `profile-${stamp}`);
  secrets.push(writer.token);
  const setWrite = async (granted: boolean) => {
    const { revision } = await read(world);
    const put = await call(world, world.tokens.operator, 'PUT', '/v1/permissions', {
      revision,
      changes: [{ permission: 'change_server_settings', role: 'operator', granted }],
    });
    expect(put.status).toBe(200);
  };
  try {
    await setWrite(true);
    await memberOf(world, 'general', writer.id, true);
    const { page } = await meet(desktop);
    let roster = false;
    page.on('websocket', (socket) => {
      socket.on('framereceived', (frame) => {
        if (String(frame.payload).includes('conch.session_roster.v1')) roster = true;
      });
    });
    await operatorIn(page, world, writer.token);
    await expect.poll(() => roster).toBe(true);
    await page.getByRole('button', { name: 'Settings' }).click();
    const region = page.getByRole('region', { name: 'Roles and permissions' });
    const save = region.getByRole('button', { name: 'Save changes' });
    const discard = region.getByRole('button', { name: 'Discard changes' });
    const profile = before.profile === 'private' ? 'Community' : 'Private';
    await region.getByRole('button', { name: `Use ${profile} profile` }).click();
    await expect(save).toBeEnabled();

    await setWrite(false);
    await expect(region.getByRole('status').filter({ hasText: `your choice of the ${profile} profile was dropped` })).toBeVisible();
    await expect(region.getByText(/save again/i)).toHaveCount(0);
    await expect(region.getByRole('region', { name: 'What this changes' })).toHaveCount(0);
    await expect(save).toBeDisabled();
    await expect(discard).toBeDisabled();
    expect((await read(world)).profile).toBe(before.profile);
  } finally {
    await restore(world, before);
    const off = await call(world, world.tokens.operator, 'POST', `/v1/principals/${String(writer.id)}/disable`);
    expect(off.status).toBeLessThan(300);
  }
});

test('A1019 at 1440×900 the owner turns Act as members off for operators, sees what operators issued, and revokes one', async ({ meet, secrets, world }) => {
  const before = await read(world);
  const name = `operator-${stamp}`;
  // The people made here are left disabled, whatever happens.
  const people: number[] = [];
  try {
    const issuerMade = await makeOperator(world, name);
    people.push(issuerMade.id);
    const issuer = issuerMade.token;
    secrets.push(issuer);
    // The operator issues a credential to someone else, as operators may while
    // they hold Act as members.
    const target: CreatePrincipalRequest = { kind: 'human', name: `member-${stamp}` };
    const targetId = (await ok(world, issuer, 'POST', '/v0/principals', createPrincipalResponse, target)).principal.id;
    people.push(targetId);
    const label: CreateCredentialRequestV1 = { label: `issued-${stamp}` };
    const made = await ok(world, issuer, 'POST', `/v1/principals/${String(targetId)}/credentials`, createCredentialResponseV1, label);
    secrets.push(made.token);
    const id = made.credential.id;
    const { page } = await meet(desktop);
    await operatorIn(page, world, world.tokens.operator);
    await page.getByRole('button', { name: 'Settings' }).click();
    const region = page.getByRole('region', { name: 'Roles and permissions' });
    await region.getByRole('checkbox', { name: 'Act as members, Operators' }).click();
    await region.getByRole('button', { name: 'Save changes' }).click();
    await expect(region.getByText('Saved.')).toBeVisible();
    const list = region.getByRole('region', { name: 'Issued to others by operators' });
    await expect(list).toContainText(`Credential #${String(id)} for`);
    await expect(list.getByRole('button', { name: `Revoke credential #${String(id)}` })).toBeEnabled();
    await expect(list.getByRole('button', { name: /^Sign out everywhere/ }).first()).toBeEnabled();
    expect((await call(world, made.token, 'GET', '/v1/whoami')).status).toBe(200);

    await list.getByRole('button', { name: `Revoke credential #${String(id)}` }).click();
    await expect(list.getByText(`Revoked credential #${String(id)}.`)).toBeVisible();
    await expect(list.getByRole('button', { name: `Revoke credential #${String(id)}` })).toHaveCount(0);
    expect((await call(world, made.token, 'GET', '/v1/whoami')).status).toBe(401);

    // Turning it back on asks first, with the sentence.
    await region.getByRole('checkbox', { name: 'Act as members, Operators' }).click();
    await region.getByRole('button', { name: 'Save changes' }).click();
    const ask = region.getByRole('group', { name: 'Confirm Act as members' });
    await expect(ask).toContainText("Operators can sign in as, and post as, any member who isn't an owner.");
    expect((await read(world)).rows.find((r) => r.permission === 'act_as_members')?.operator).toBe(false);
    await ask.getByRole('button', { name: 'Turn it on for operators' }).click();
    await expect(region.getByText('Saved.')).toBeVisible();
    expect((await read(world)).rows.find((r) => r.permission === 'act_as_members')?.operator).toBe(true);
  } finally {
    await restore(world, before);
    for (const person of people) {
      const off = await call(world, world.tokens.operator, 'POST', `/v1/principals/${String(person)}/disable`);
      expect(off.status, `disabling person ${String(person)}: ${JSON.stringify(off.body)}`).toBeLessThan(300);
    }
  }
});

test('A1019 at 390×844 the phone shows one list with a switch per row, and a segmented control', async ({ meet, world }) => {
  const before = await read(world);
  try {
    const { page } = await meet(phone);
    await operatorIn(page, world, world.tokens.operator);
    await page.getByRole('button', { name: 'Settings' }).tap();
    const dialog = page.getByRole('dialog', { name: 'Settings' });
    await dialog.getByRole('button', { name: 'Roles and permissions', exact: true }).tap();
    const region = dialog.getByRole('region', { name: 'Roles and permissions' });
    await expect(region.getByRole('table')).toHaveCount(0);
    // One switch per permission in the catalog: thirteen since create_temporary_rooms (#3230).
    await expect(region.getByRole('switch')).toHaveCount(13);
    await expect(region.getByText('Owners hold every permission.')).toBeVisible();
    const share = region.getByRole('switch', { name: 'Share a screen, Members' });
    await expect(share).toBeChecked();
    await share.tap();
    await region.getByRole('button', { name: 'Save changes' }).tap();
    await expect(region.getByText('Saved.')).toBeVisible();
    await expect(share).not.toBeChecked();
    await region.getByRole('button', { name: 'Operators', exact: true }).tap();
    await expect(region.getByRole('switch', { name: 'Manage members, Operators' })).toBeChecked();
    await expectFits(page, '390×844: Roles and permissions');
  } finally {
    await restore(world, before);
  }
});

// The member cells a test reads and restores, by permission.
async function memberCells(world: World, permissions: readonly string[]): Promise<Record<string, boolean>> {
  const now = await read(world);
  const cells: Record<string, boolean> = {};
  for (const permission of permissions) {
    const row = now.rows.find((r) => r.permission === permission);
    if (row === undefined) throw new Error(`the permissions document has no ${permission}`);
    cells[permission] = row.member;
  }
  return cells;
}

async function setMemberCells(world: World, cells: Readonly<Record<string, boolean>>): Promise<void> {
  const now = await read(world);
  const changes: PermissionChangeV1[] = Object.entries(cells).map(([permission, granted]) => ({ permission, role: 'member', granted }));
  const put = await call(world, world.tokens.operator, 'PUT', '/v1/permissions', { revision: now.revision, changes });
  expect(put.status, `setting the member cells: ${JSON.stringify(put.body)}`).toBeLessThan(300);
}

// Issue #1668: a member whose channel creation is off is not offered New
// channel, and the server refuses a direct call. The member's name is digits
// of a fixed width, so the page's layout never depends on it (issue #1647).
// Lives here, not in 20-create-channel, for this file's read and restore.
test('A1668 a member with channel creation off is offered no way to make that channel, and the server refuses a direct call', async ({ meet, secrets, world }) => {
  const cells = ['create_public_channels', 'create_private_channels'];
  const before = await memberCells(world, cells);
  const name = `m${Date.now().toString().slice(-9)}`;
  const people: number[] = [];
  const nav = (page: Page) => page.getByRole('navigation', { name: 'Channels' });
  try {
    const principal: CreatePrincipalRequest = { kind: 'human', name };
    const id = (await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, principal)).principal.id;
    people.push(id);
    const credential: CreateCredentialRequestV1 = { label: name };
    const { token } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, credential);
    secrets.push(token);

    // Public off, private on: the form is offered with no choice of
    // visibility, so no way to ask for a public channel.
    await setMemberCells(world, { create_public_channels: false, create_private_channels: true });
    const { page } = await meet(desktop);
    await page.goto(world.appUrl);
    await (await credentialField(page)).fill(token);
    await page.getByRole('button', { name: 'Use credential' }).click();
    await expect(statusLine(page)).toContainText('Connected');
    await nav(page).getByRole('button', { name: 'New channel' }).click();
    const form = page.getByRole('form', { name: 'New channel' });
    await expect(form.getByRole('radio', { name: /^Public/ })).toHaveCount(0);
    await expect(form.getByRole('radio')).toHaveCount(0);
    await expect(form.getByText(/^Public/)).toHaveCount(0);
    await expect(form.getByRole('button', { name: 'Create channel' })).toBeVisible();

    // Both off: New channel is offered nowhere on the page.
    await setMemberCells(world, { create_public_channels: false, create_private_channels: false });
    await page.reload();
    await expect(statusLine(page)).toContainText('Connected');
    await expect(nav(page)).toBeVisible();
    await expect(page.getByRole('button', { name: 'New channel' })).toHaveCount(0);
    await expect(page.getByRole('form', { name: 'New channel' })).toHaveCount(0);
    await expect(page.getByLabel('Channel name')).toHaveCount(0);

    // The server refuses a direct call from the page, whatever the page offers.
    const attempt: CreateChannelRequestV1 = { name: `c${name}`, visibility: 'public' };
    const refused = await page.evaluate(
      async ({ url, bearer, body }) => {
        const res = await fetch(url, { method: 'POST', headers: { Authorization: `Bearer ${bearer}`, 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
        return { status: res.status, body: (await res.json()) as unknown };
      },
      { url: `${world.origin}/v1/channels`, bearer: token, body: attempt },
    );
    expect(refused.status).toBe(403);
    expect(errorV0(refused.body)).toEqual([]);
    expect((refused.body as { code: string }).code).toBe('permission_denied');
    const listed = await call(world, token, 'GET', '/v1/channels');
    expect(JSON.stringify(listed.body)).not.toContain(attempt.name);
  } finally {
    await setMemberCells(world, before);
    for (const person of people) {
      const off = await call(world, world.tokens.operator, 'POST', `/v1/principals/${String(person)}/disable`);
      expect(off.status, `disabling person ${String(person)}: ${JSON.stringify(off.body)}`).toBeLessThan(300);
    }
  }
  // Checked outside the finally, so a failure in the body is not masked.
  expect(await memberCells(world, cells)).toEqual(before);
});
