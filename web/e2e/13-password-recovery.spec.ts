import { makeMemberLink } from './api';
import { accountPassword, credentialField, expect, expectFits, fillAccount, signInWithPassword, statusLine, test } from './fixtures';
import { call, inviteUrl } from './world';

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
