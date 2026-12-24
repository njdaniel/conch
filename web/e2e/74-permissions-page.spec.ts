// Issue #3254 (Permissions V2 B7a-5): the permissions page against the real
// server. Every change is first sent as a dry run (PUT
// /v1/permissions?dry_run=1, #3250) and its consequences shown, and Save
// sends that very change: a cell changed, its consequences seen, saved, and
// the document updated; a limit lowered; and a stale revision, which the
// server refuses and the page reads again.
//
// The suite shares one server, so every test reads the document first and
// puts back every cell and limit it touched in a `finally`.
import type { BrowserContextOptions, Page } from '@playwright/test';
import { permissionsResponseV1, type PermissionChangeV1, type PermissionLimitChangeV1, type PermissionsResponseV1 } from '../src/schema/permission';
import { credentialField, expect, expectFits, statusLine, test } from './fixtures';
import { call, ok, type World } from './world';

const read = (world: World) => ok(world, world.tokens.operator, 'GET', '/v1/permissions', permissionsResponseV1);

async function put(world: World, body: unknown, what: string): Promise<void> {
  const answer = await call(world, world.tokens.operator, 'PUT', '/v1/permissions', body);
  expect(answer.status, `${what}: ${JSON.stringify(answer.body)}`).toBeLessThan(300);
}

// restore puts back every limit and every cell that differs from before.
async function restore(world: World, before: PermissionsResponseV1): Promise<void> {
  let now = await read(world);
  const limits: PermissionLimitChangeV1[] = [];
  for (const l of before.limits ?? []) {
    const is = now.limits?.find((x) => x.limit === l.limit);
    if (is === undefined || is.value === l.value) continue;
    limits.push(l.value === undefined ? { limit: l.limit, clear: true } : { limit: l.limit, value: l.value });
  }
  if (limits.length > 0) {
    await put(world, { revision: now.revision, limits }, 'restoring the limits');
    now = await read(world);
  }
  const changes: PermissionChangeV1[] = [];
  for (const row of now.rows) {
    const was = before.rows.find((r) => r.permission === row.permission);
    if (was === undefined) continue;
    if (!row.member_fixed && row.member !== was.member) changes.push({ permission: row.permission, role: 'member', granted: was.member });
    if (!row.operator_fixed && row.operator !== was.operator) changes.push({ permission: row.permission, role: 'operator', granted: was.operator });
  }
  if (changes.length > 0) await put(world, { revision: now.revision, changes }, 'restoring the cells');
}

async function openPage(page: Page, world: World) {
  await page.goto(world.appUrl);
  await (await credentialField(page)).fill(world.tokens.operator);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText('Connected');
  await page.getByRole('button', { name: 'Settings' }).click();
  const region = page.getByRole('region', { name: 'Roles and permissions' });
  await expect(region.getByRole('table')).toBeVisible();
  return region;
}

const member = (doc: PermissionsResponseV1, permission: string) => doc.rows.find((r) => r.permission === permission)?.member;
const desktop: BrowserContextOptions = { viewport: { width: 1440, height: 900 } };

test('B7a at 1440×900 a changed cell shows its consequences before Save, and Save updates the document', async ({ meet, world }) => {
  const before = await read(world);
  try {
    const { page } = await meet(desktop);
    const region = await openPage(page, world);
    await expect(region.getByRole('heading', { name: /^Permissions (in|on) / })).toBeVisible();
    await expect(region.getByRole('columnheader', { name: 'Agents' })).toBeVisible();
    const was = member(before, 'make_member_links') === true;
    const box = region.getByRole('checkbox', { name: 'Bring new people in, Members' });
    const save = region.getByRole('button', { name: 'Save changes' });
    await box.click();
    // The dry run's answer is on the page before Save is offered.
    const preview = region.getByRole('region', { name: 'What this changes' });
    await expect(preview).toContainText(`Bring new people in for members would be ${was ? 'off' : 'on'}.`);
    await expect(save).toBeEnabled();
    // Nothing was written by the dry run.
    expect(member(await read(world), 'make_member_links')).toBe(was);
    await save.click();
    await expect(region.getByText('Saved.')).toBeVisible();
    expect(member(await read(world), 'make_member_links')).toBe(!was);
    await expect(box).toBeChecked({ checked: !was });
    await expectFits(page, '1440×900: the permissions page');
  } finally {
    await restore(world, before);
  }
});

test('B7a at 1440×900 a limit is lowered through the dry run', async ({ meet, world }) => {
  const before = await read(world);
  try {
    const limit = before.limits?.find((l) => l.limit === 'member_link_allowance');
    expect(limit, 'the server sends the limits block').toBeDefined();
    const from = limit?.effective ?? 1;
    const to = Math.max(0, from - 1);
    const { page } = await meet(desktop);
    const region = await openPage(page, world);
    const form = region.getByRole('form', { name: 'Change Open member links per person' });
    await form.getByLabel('New value').fill(String(to === from ? from + 1 : to));
    await form.getByRole('button', { name: 'Set Open member links per person' }).click();
    const want = to === from ? from + 1 : to;
    await expect(region.getByRole('region', { name: 'What this changes' })).toContainText(`Open member links per person: from ${from === 0 ? 'none allowed' : String(from)} to ${want === 0 ? 'none allowed' : String(want)}.`);
    await region.getByRole('button', { name: 'Save changes' }).click();
    await expect(region.getByText('Saved.')).toBeVisible();
    expect((await read(world)).limits?.find((l) => l.limit === 'member_link_allowance')?.value).toBe(want);
  } finally {
    await restore(world, before);
  }
});

test('B7a at 1440×900 a stale revision is refused, read again, and the change can then be saved', async ({ meet, world }) => {
  const before = await read(world);
  try {
    const { page } = await meet(desktop);
    // The live signal is held back, as when it is missed: the page keeps
    // the revision it read, and the server's answer is what tells it.
    await page.routeWebSocket('**/v1/events/ws**', () => undefined);
    const region = await openPage(page, world);
    const now = await read(world);
    // Someone else changes the document meanwhile.
    await put(world, { revision: now.revision, changes: [{ permission: 'see_member_directory', role: 'member', granted: member(now, 'see_member_directory') !== true }] }, 'changing a cell elsewhere');
    const was = member(now, 'make_member_links') === true;
    await region.getByRole('checkbox', { name: 'Bring new people in, Members' }).click();
    await expect(region.getByText('The permissions changed since this page read them. Nothing was saved. They have been read again; check your changes and save again.')).toBeVisible();
    await expect(region.getByText(/^Since you read them: See the member directory for members is now/)).toBeVisible();
    // The edit is kept, dry-run again against the new revision, and saved.
    await region.getByRole('button', { name: 'Save changes' }).click();
    await expect(region.getByText('Saved.')).toBeVisible();
    expect(member(await read(world), 'make_member_links')).toBe(!was);
  } finally {
    await restore(world, before);
  }
});
