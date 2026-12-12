import type { Locator } from '@playwright/test';
import { makeMemberLink } from './api';
import { accountPassword, credentialField, expect, expectFits, fillAccount, signInWithPassword, statusLine, test } from './fixtures';
import { call, inviteUrl } from './world';

async function chevronRotation(toggle: Locator): Promise<string> {
  const cue = await toggle.evaluate((element) => {
    const { content, borderRightWidth, borderBottomWidth, transform } = getComputedStyle(element, '::after');
    return { content, borderRightWidth, borderBottomWidth, transform };
  });
  expect(cue.content).toBe('""');
  expect(parseFloat(cue.borderRightWidth)).toBeGreaterThan(0);
  expect(parseFloat(cue.borderBottomWidth)).toBeGreaterThan(0);
  expect(cue.transform).not.toBe('none');
  return cue.transform;
}

test('a recovery request reaches the operator, who issues a link that replaces the member’s password', async ({ meet, secrets, world }) => {
  const name = `recovery-${Date.now().toString(36)}`;
  const newPassword = 'a new passphrase following an operator-assisted recovery';
  secrets.push(accountPassword, newPassword);

  const invite = await makeMemberLink(world, world.tokens.operator, { kind: 'member', landing_channels: ['general'], max_uses: 1 });
  const existing = await meet({ viewport: { width: 1440, height: 900 } });
  await existing.page.goto(inviteUrl(world, invite.code));
  await existing.page.getByRole('button', { name: 'Create an account', exact: true }).click();
  await fillAccount(existing.page, name);
  await expect(statusLine(existing.page)).toContainText('Connected');
  const oldToken = await existing.page.evaluate(() => window.localStorage.getItem('conch.web.token'));
  if (oldToken === null) throw new Error('the original member credential was not kept');
  secrets.push(oldToken);

  const { page: member } = await meet({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  await member.goto(world.appUrl);
  await member.getByRole('link', { name: 'Forgot password?' }).click();
  await expect(member.getByRole('heading', { name: 'Forgot password?' })).toBeFocused();
  await expect(member.getByText(/conchd operator recover/)).toBeVisible();
  await member.getByLabel('Name', { exact: true }).fill(name);
  await expectFits(member, 'phone recovery form');
  await member.getByRole('button', { name: 'Request password help' }).click();
  await expect(member.getByRole('status')).toHaveText('If the account exists, the operator has been asked.');

  const { page: operator } = await meet({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  await operator.goto(world.appUrl);
  await (await credentialField(operator)).fill(world.tokens.operator);
  await operator.getByRole('button', { name: 'Use credential' }).click();
  await operator.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(operator)).toContainText('Connected');
  await operator.getByRole('button', { name: /^Settings(?:,|$)/ }).click();
  await operator.getByRole('button', { name: /^Recovery requests \d+ pending$/ }).click();
  const queue = operator.getByRole('group', { name: 'Pending recovery requests' });
  const request = queue.getByRole('listitem').filter({ hasText: name });
  await expect(request).toBeVisible();
  await expectFits(operator, 'phone recovery queue');
  await request.getByRole('button', { name: `Issue reset link for ${name}` }).click();
  await request.getByRole('button', { name: 'Make link' }).click();
  const handoff = queue.getByRole('group', { name: `Reset link for ${name}` });
  await handoff.getByRole('button', { name: 'Reveal' }).click();
  const url = await handoff.getByLabel(`Reset link for ${name}`).inputValue();
  secrets.push(decodeURIComponent(new URL(url).hash.split('/').at(-1) ?? ''));
  await handoff.getByRole('button', { name: 'Done' }).click();
  await expect(request).toHaveCount(0);

  await member.goto(url);
  await expect(member.getByRole('heading', { name: 'Choose a new password' })).toBeVisible();
  await member.getByLabel('New password', { exact: true }).fill(newPassword);
  await member.getByLabel('Type it again').fill(newPassword);
  await member.getByRole('button', { name: 'Set the new password' }).click();
  await expect(member.getByRole('heading', { name: 'Your password is changed' })).toBeVisible();
  expect((await call(world, oldToken, 'GET', '/v1/whoami')).status).toBe(401);
  await member.getByRole('button', { name: 'Go to sign-in' }).click();
  await signInWithPassword(member, name, accountPassword);
  await expect(member.getByText('The name or password is not right.')).toBeVisible();
  await signInWithPassword(member, name, newPassword);
  await expect(statusLine(member)).toContainText(name);
  await expect(statusLine(member)).toContainText('Connected');
});

test('a member generates recovery codes, resets a forgotten password and signs in again', async ({ meet, secrets, world }) => {
  const name = `code-recovery-${Date.now().toString(36)}`;
  const newPassword = 'a different passphrase chosen after losing access';
  secrets.push(accountPassword, newPassword);

  const invite = await makeMemberLink(world, world.tokens.operator, { kind: 'member', landing_channels: ['general'], max_uses: 1 });
  const { page: member } = await meet({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  await member.goto(inviteUrl(world, invite.code));
  await member.getByRole('button', { name: 'Create an account', exact: true }).click();
  await fillAccount(member, name);
  await expect(statusLine(member)).toContainText('Connected');
  const oldToken = await member.evaluate(() => window.localStorage.getItem('conch.web.token'));
  if (oldToken === null) throw new Error('the original member credential was not kept');
  secrets.push(oldToken);

  await member.getByRole('button', { name: /^Settings(?:,|$)/ }).click();
  const drawer = member.getByRole('dialog', { name: 'Settings' });
  const header = drawer.locator('.drawer-head');
  const account = drawer.getByRole('region', { name: 'Account and security', exact: true });
  const heading = account.getByRole('heading', { name: 'Account and security', exact: true });
  const changeName = account.getByRole('button', { name: 'Change your name' });
  const password = account.getByRole('button', { name: 'Password', exact: true });
  const recoveryToggle = account.getByRole('button', { name: 'Recovery codes', exact: true });
  const signIns = account.getByRole('button', { name: 'Your sign-ins', exact: true });

  // P2709: the phone drawer shows the account entries in order, and the
  // recovery entry fits and opens while Password stays closed.
  await heading.evaluate((element) => {
    const panel = element.closest('.drawer');
    const stickyHeader = panel?.querySelector('.drawer-head');
    if (panel == null || stickyHeader == null) throw new Error('Settings drawer header is missing');
    panel.scrollTop += element.getBoundingClientRect().top - stickyHeader.getBoundingClientRect().bottom - 8;
  });
  const rows = [
    heading,
    changeName,
    account.getByRole('heading', { name: 'Profile picture' }),
    password,
    recoveryToggle,
    signIns,
  ];
  const bounds = await drawer.boundingBox();
  const headerBox = await header.boundingBox();
  if (bounds === null || headerBox === null) throw new Error('Settings drawer or its header is hidden');
  let previousBottom = headerBox.y + headerBox.height;
  for (const row of rows) {
    const box = await row.boundingBox();
    if (box === null) throw new Error('Account entry is hidden');
    expect(box.y).toBeGreaterThanOrEqual(previousBottom - 1);
    expect(box.y + box.height).toBeLessThanOrEqual(bounds.y + bounds.height + 1);
    expect(box.x).toBeGreaterThanOrEqual(bounds.x - 1);
    expect(box.x + box.width).toBeLessThanOrEqual(bounds.x + bounds.width + 1);
    previousBottom = box.y + box.height;
  }
  expect(await drawer.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
  for (const toggle of [changeName, password, signIns, recoveryToggle]) {
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    const closed = await chevronRotation(toggle);
    await toggle.click();
    await expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(await chevronRotation(toggle)).not.toBe(closed);
    if (toggle !== recoveryToggle) {
      await toggle.click();
      await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    }
  }
  await expect(recoveryToggle).toBeInViewport({ ratio: 1 });
  const openRecoveryBox = await recoveryToggle.boundingBox();
  const openHeaderBox = await header.boundingBox();
  if (openRecoveryBox === null || openHeaderBox === null) throw new Error('Recovery codes entry or drawer header is hidden');
  expect(openRecoveryBox.y).toBeGreaterThanOrEqual(openHeaderBox.y + openHeaderBox.height - 1);
  await expect(password).toHaveAttribute('aria-expanded', 'false');
  const recoveryCodes = account.getByRole('region', { name: 'Recovery codes', exact: true });
  await expect(recoveryCodes.getByText('0 recovery codes remaining.')).toBeVisible();
  await recoveryCodes.getByRole('button', { name: 'Generate recovery codes' }).click();
  const confirm = member.getByRole('dialog', { name: 'Confirm it is you' });
  await confirm.getByLabel('Your password').fill(accountPassword);
  await confirm.getByRole('button', { name: 'Confirm' }).click();
  const generated = recoveryCodes.getByRole('group', { name: 'New recovery codes' });
  const items = generated.getByRole('listitem');
  await expect(items).toHaveCount(10);
  const codes = await items.allTextContents();
  secrets.push(...codes);
  const code = codes[0];
  if (code === undefined || code === '') throw new Error('the set did not contain a recovery code');
  await expectFits(member, 'phone recovery codes');
  expect(await drawer.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
  await generated.getByRole('button', { name: 'Done' }).click();
  await expect(generated).toHaveCount(0);
  await expect(recoveryCodes.getByText('10 recovery codes remaining.')).toBeVisible();

  const { page: recovery } = await meet({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  await recovery.goto(world.appUrl);
  await recovery.getByRole('link', { name: 'Forgot password?' }).click();
  await recovery.getByRole('button', { name: 'Use a recovery code' }).click();
  const reset = recovery.getByRole('form', { name: 'Reset with a recovery code' });
  await reset.getByLabel('Name', { exact: true }).fill(name);
  await reset.getByLabel('Recovery code', { exact: true }).fill(code);
  await reset.getByLabel('New password', { exact: true }).fill(newPassword);
  await reset.getByLabel('Type it again').fill(newPassword);
  await expectFits(recovery, 'phone reset with a recovery code');
  await reset.getByRole('button', { name: 'Reset password' }).click();
  await expect(recovery.getByRole('heading', { name: 'Password reset' })).toBeFocused();
  expect(await recovery.evaluate(() => window.localStorage.getItem('conch.web.token'))).toBeNull();
  expect((await call(world, oldToken, 'GET', '/v1/whoami')).status).toBe(401);
  await recovery.getByRole('button', { name: 'Back to sign in' }).click();
  await signInWithPassword(recovery, name, newPassword);
  await expect(statusLine(recovery)).toContainText('Connected');
  const summary = recovery.getByText('Password reset', { exact: true });
  const notice = recovery.getByLabel('Conversation').locator('.account-notice').filter({ has: summary });
  await expect(notice.getByText('Password reset', { exact: true })).toBeVisible();
  await notice.getByRole('button', { name: 'Details' }).tap();
  await expect(notice.getByText(/Your password was reset with a recovery code/)).toBeVisible();
});
