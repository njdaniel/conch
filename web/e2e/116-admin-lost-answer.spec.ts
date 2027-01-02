// Issue #3934, against the real server. A reply cut after the server did the
// work (route.fetch, then route.abort) is never reported as nothing done; two
// operators saving Joining keep each other's open channels; Joining and
// Reports read again when Settings opens; and Your servers refuses words that
// Chromium would read as a host name.
//
// The suite shares one server, so the joining settings are put back in a
// `finally`, and the person made here has a name no other spec uses and is
// removed again.
import type { Page, Route } from '@playwright/test';
import { createPrincipalResponse, type CreatePrincipalRequest } from '../src/schema/credential';
import { joinSettingsResponseV1 } from '../src/schema/guest';
import { serverMembersResponseV1 } from '../src/schema/principal';
import { credentialField, expect, statusLine, test } from './fixtures';
import { call, ok, type World } from './world';

const stamp = Date.now().toString(36).slice(-6);
const desktop = { viewport: { width: 1440, height: 900 } };

async function operatorIn(page: Page, world: World): Promise<void> {
  await page.goto(world.appUrl);
  await (await credentialField(page)).fill(world.tokens.operator);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText('Connected');
}

const drawer = (page: Page) => page.getByRole('dialog', { name: 'Settings' });
const openSettings = (page: Page) => page.getByRole('button', { name: 'Settings', exact: true }).click();

// cut lets the server have the request and breaks the connection before the
// page has the answer. It returns how many times the request was made.
async function cut(page: Page, path: string, method: string): Promise<() => number> {
  let made = 0;
  await page.route(path, async (route: Route) => {
    if (route.request().method() !== method) return route.continue();
    made++;
    const answer = await route.fetch();
    expect(answer.status(), `the server did the ${method}`).toBeLessThan(300);
    await route.abort();
  });
  return () => made;
}

test('a credential and a role whose reply was cut are not reported as unmade', async ({ meet, world }) => {
  const name = `member-${stamp}-cut`;
  const request: CreatePrincipalRequest = { kind: 'human', name };
  const id = (await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, request)).principal.id;
  try {
    const { page } = await meet(desktop);
    await operatorIn(page, world);
    await openSettings(page);
    const row = drawer(page).getByRole('region', { name: 'Members', exact: true }).locator('li.community-member').filter({ has: page.locator('.community-name', { hasText: new RegExp(`^${name}$`) }) });

    const credentials = await cut(page, `**/v1/principals/${String(id)}/credentials`, 'POST');
    await row.getByRole('button', { name: `Actions for ${name}` }).click();
    await row.getByRole('menuitem', { name: 'Make a credential that acts as this person…' }).click();
    await row.getByRole('textbox').fill('laptop');
    await row.getByRole('button', { name: 'Make credential' }).click();
    await expect(row.getByText(`No answer from the server. This page cannot tell whether a credential was made. A credential that acts as ${name} may exist now, and its secret cannot be shown again. To revoke it, use “Sign out everywhere…” in their ⋯ menu.`)).toBeVisible();
    await expect(row.getByRole('textbox')).toHaveValue('laptop');
    await row.getByRole('button', { name: 'Cancel' }).click();

    const roles = await cut(page, `**/v1/principals/${String(id)}/role`, 'PUT');
    await row.getByRole('button', { name: `Actions for ${name}` }).click();
    await row.getByRole('menuitem', { name: 'Change role…' }).click();
    await row.getByRole('radio', { name: 'Operator' }).check();
    await row.getByRole('button', { name: 'Make an operator' }).click();
    await expect(row.getByText('No answer from the server. This page cannot tell whether the role was changed.')).toBeVisible();
    // The list was read again: the row says what the server holds.
    await expect(row.locator('.identity-label', { hasText: 'Operator' })).toBeVisible();
    await expect(drawer(page)).not.toContainText('The role was not changed.');
    // Nothing was sent again by itself.
    expect([credentials(), roles()]).toEqual([1, 1]);
    const members = await ok(world, world.tokens.operator, 'GET', '/v1/directory/members?limit=100', serverMembersResponseV1);
    const now = members.members.find((m) => m.id === id);
    if (now !== undefined) expect(now.role).toBe('operator');
  } finally {
    const done = await call(world, world.tokens.operator, 'POST', `/v1/principals/${String(id)}/hide`);
    expect(done.status, JSON.stringify(done.body)).toBeLessThan(300);
  }
});

const read = (world: World) => ok(world, world.tokens.operator, 'GET', '/v1/join/settings', joinSettingsResponseV1);

test('two operators keep each other’s open channels, and an open section is read again with Settings', async ({ meet, world }) => {
  const before = (await read(world)).settings;
  const [first, second] = [`open-${stamp}-a`, `open-${stamp}-b`];
  for (const name of [first, second]) {
    const made = await call(world, world.tokens.operator, 'POST', '/v1/channels', { name, visibility: 'public' });
    expect(made.status, JSON.stringify(made.body)).toBeLessThan(300);
  }
  try {
    const pages: Page[] = [];
    for (let i = 0; i < 2; i++) {
      const { page } = await meet(desktop);
      await operatorIn(page, world);
      await openSettings(page);
      await drawer(page).getByRole('button', { name: 'Joining' }).click();
      await expect(drawer(page).getByRole('form', { name: 'Joining' }).getByRole('checkbox', { name: `#${second}` })).toBeVisible();
      pages.push(page);
    }
    const [older, newer] = pages as [Page, Page];
    const box = (page: Page, name: string) => drawer(page).getByRole('form', { name: 'Joining' }).getByRole('checkbox', { name: `#${name}` });
    const save = async (page: Page) => {
      await drawer(page).getByRole('button', { name: 'Save joining' }).click();
      await expect(drawer(page).getByRole('form', { name: 'Joining' }).getByRole('status')).toHaveText('Saved.');
    };
    await box(newer, first).check();
    await save(newer);
    await expect(box(older, first)).not.toBeChecked();
    await box(older, second).check();
    await save(older);
    const open = (await read(world)).settings.open_channels;
    expect(open).toEqual(expect.arrayContaining([first, second]));
    await expect(box(older, first)).toBeChecked();

    // Settings shut with Joining left open, a change made elsewhere, and
    // Settings opened again.
    await shut(older);
    const untick = await call(world, world.tokens.operator, 'PUT', '/v1/join/settings', { open_channels: open.filter((n) => n !== first) });
    expect(untick.status, JSON.stringify(untick.body)).toBeLessThan(300);
    await openSettings(older);
    await expect(box(older, first)).not.toBeChecked();
    await expect(box(older, second)).toBeChecked();
  } finally {
    const put = await call(world, world.tokens.operator, 'PUT', '/v1/join/settings', { open_channels: before.open_channels });
    expect(put.status, JSON.stringify(put.body)).toBeLessThan(300);
  }
});

async function shut(page: Page): Promise<void> {
  await page.keyboard.press('Escape');
  await expect(drawer(page)).toBeHidden();
}

test('Your servers refuses words with a space, beside the field', async ({ meet, world }) => {
  const { page } = await meet(desktop);
  await operatorIn(page, world);
  await openSettings(page);
  const section = drawer(page).getByRole('region', { name: 'Your servers' });
  await section.getByLabel('Add a server').fill('not a server');
  await section.getByRole('button', { name: 'Add', exact: true }).click();
  await expect(section.getByRole('alert')).toHaveText('Not a server address: not a server. Use an address such as chat.example.org.');
  await expect(section.getByRole('list', { name: 'Your servers' }).getByRole('listitem')).toHaveCount(1);
});
