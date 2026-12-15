// Issue #1018 (Admin A6, ADR-014): the administration console and its Server
// section, against the real server. The owner reads the Server section, which
// offers no preset card on a server that reports its setup choice (Permissions
// V2 B1, #2676); an operator who was not given change_server_settings sees
// the Server writes disabled, with the reason; a member sees one line of what
// they may do and no console. The operator and the member are made here, with
// names of their own.
import type { BrowserContextOptions, Page } from '@playwright/test';
import { createCredentialResponseV1, createPrincipalResponse, type CreateCredentialRequestV1, type CreatePrincipalRequest } from '../src/schema/credential';
import { permissionsResponseV1 } from '../src/schema/permission';
import { credentialField, expect, expectFits, statusLine, test } from './fixtures';
import { call, ok, type World } from './world';

const stamp = Date.now().toString(36).slice(-6);

async function person(world: World, name: string, role: 'member' | 'operator'): Promise<string> {
  const request: CreatePrincipalRequest = { kind: 'human', name };
  const id = (await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, request)).principal.id;
  if (role === 'operator') {
    const made = await call(world, world.tokens.operator, 'PUT', `/v1/principals/${String(id)}/role`, { role: 'operator' });
    expect(made.status, `making ${name} an operator: ${JSON.stringify(made.body)}`).toBeLessThan(300);
  }
  const credential: CreateCredentialRequestV1 = { label: name };
  return (await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, credential)).token;
}

// operatorIn signs an operator in with a script credential, which the page
// warns about, and waits for the lobby.
async function operatorIn(page: Page, world: World, token: string, name: string): Promise<void> {
  await page.goto(world.appUrl);
  await (await credentialField(page)).fill(token);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText(name);
  await expect(statusLine(page)).toContainText('Connected');
}

const sizes: readonly (readonly [string, BrowserContextOptions, boolean])[] = [
  ['1440×900', { viewport: { width: 1440, height: 900 } }, false],
  ['390×844', { viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true }, true],
];

// The preset card ("How will this server be used?") is for a server that
// predates the setup choice. This one reports its choice (open, answered by
// global-setup.ts), so the owner is never offered it: the first-owner card of
// Permissions V2 B1 replaces it (96-setup-choice.spec.ts). The card's apply
// path is unit-tested against such an older server (adminconsole.test.tsx).
test('A1018 at 1440×900 the owner reads the Server section, which offers no preset card on a server that reports its setup choice', async ({ meet, world }) => {
  const before = await ok(world, world.tokens.operator, 'GET', '/v1/permissions', permissionsResponseV1);
  expect(before.setup_choice).toBe('open');
  const { page } = await meet({ viewport: { width: 1440, height: 900 } });
  await operatorIn(page, world, world.tokens.operator, 'operator');
  await page.getByRole('button', { name: 'Settings' }).click();
  const group = page.getByRole('group', { name: 'Server settings' });
  await expect(group.getByText('Set on the server’s host')).toBeVisible();
  // The name is text, not a field.
  await expect(group.getByLabel(/server name/i)).toHaveCount(0);
  await expect(group.getByText(/Members see:/)).toBeVisible();
  await expect(group.getByText(/Voice: on for members/)).toBeVisible();
  await expect(group.getByRole('region', { name: 'Set up this server' })).toHaveCount(0);
  await expect(page.getByRole('region', { name: 'What can members do?' })).toHaveCount(0);
  // Reading changed nothing.
  expect((await ok(world, world.tokens.operator, 'GET', '/v1/permissions', permissionsResponseV1)).revision).toBe(before.revision);
});

for (const [size, options, phone] of sizes) {
  test(`A1018 at ${size} an operator without change_server_settings sees the Server writes disabled, with the reason`, async ({ meet, secrets, world }) => {
    const name = `operator-${stamp}${phone ? 'p' : 'w'}`;
    const token = await person(world, name, 'operator');
    secrets.push(token);
    const { page } = await meet(options);
    await operatorIn(page, world, token, name);
    await page.getByRole('button', { name: 'Settings' }).click();
    if (phone) await page.getByRole('button', { name: 'Server', exact: true }).tap();
    await page.getByRole('button', { name: 'Joining' }).click();
    const region = page.getByRole('region', { name: 'Joining' });
    await expect(region.getByText('Needs the permission to change server settings.')).toBeVisible();
    await expect(region.getByLabel(/Open sign-up/)).toBeDisabled();
    await expect(region.getByLabel('Pause joining from the address')).toBeDisabled();
    await expect(region.getByRole('button', { name: 'Save joining' })).toBeDisabled();
    // Pausing every invite is manage_members's, which an operator holds.
    await expect(region.getByLabel('Pause all invites')).toBeEnabled();
    await expectFits(page, `${size}: the Server section as an operator`);
  });

  test(`A1018 at ${size} a member sees one line of what they may do and no console`, async ({ meet, secrets, world }) => {
    const name = `member-${stamp}${phone ? 'p' : 'w'}`;
    const token = await person(world, name, 'member');
    secrets.push(token);
    const { page } = await meet(options);
    await page.goto(world.appUrl);
    await (await credentialField(page)).fill(token);
    await page.getByRole('button', { name: 'Use credential' }).click();
    await expect(statusLine(page)).toContainText('Connected');
    await page.getByRole('button', { name: 'Settings' }).click();
    const settings = page.getByRole('dialog', { name: 'Settings' });
    await expect(settings.getByText(/^You can .*Voice is (on|off)\.$/)).toBeVisible();
    await expect(settings.getByRole('heading', { name: 'Server administration' })).toHaveCount(0);
    await expect(settings.getByRole('button', { name: 'Joining' })).toHaveCount(0);
    await expect(settings.getByRole('button', { name: 'Server', exact: true })).toHaveCount(0);
    await expectFits(page, `${size}: a member's Settings`);
  });
}
