// Two tabs of one browser on the sign-in page, and two people (issue #3931):
// the second tab never opens the chat as the person of the first without
// saying so.
import type { Page } from '@playwright/test';
import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';
import { accountPassword, expect, signInWithPassword, statusLine, test } from './fixtures';
import { enrollPassword } from './ui-pass/client';
import { ok, type World } from './world';

async function member(world: World, secrets: string[], label: string) {
  const name = `${label}-${Date.now().toString(36)}`;
  const { operator } = world.tokens;
  const keep = (secret: string) => { secrets.push(secret); };
  const { principal } = await ok(world, operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name });
  const { token } = await ok(world, operator, 'POST', `/v1/principals/${String(principal.id)}/credentials`, createCredentialResponseV1, { label: name });
  keep(token);
  return enrollPassword(world, { id: principal.id, name, token }, keep);
}

const nameField = (page: Page) => page.getByLabel('Name', { exact: true });

test('#3931 a second tab says who the browser is signed in as, and never opens the chat as them unasked', { tag: '@cross' }, async ({ meet, world, secrets }) => {
  const ann = await member(world, secrets, 'ann');
  const bo = await member(world, secrets, 'bo');
  const { page: first, context } = await meet();
  const pages = [first, await context.newPage(), await context.newPage(), await context.newPage()] as const;
  for (const page of pages) {
    await page.goto(world.appUrl);
    await expect(nameField(page)).toBeVisible();
  }
  const [, second, same, pasted] = pages;
  const logins: string[] = [];
  for (const page of [second, same, pasted]) page.on('request', (request) => { if (new URL(request.url()).pathname === '/v1/login') logins.push(request.url()); });
  await signInWithPassword(first, ann.name);
  await expect(statusLine(first)).toContainText(ann.name);

  const asked = (page: Page) => page.getByRole('heading', { name: `This browser is signed in as ${ann.name}` });
  await signInWithPassword(second, bo.name);
  await expect(asked(second)).toBeFocused();
  // Enter pressed twice doesn't answer the question.
  await second.keyboard.press('Enter');
  await expect(asked(second)).toBeVisible();
  await expect(statusLine(second)).toHaveCount(0);
  await second.getByRole('button', { name: 'Go back' }).click();
  await expect(second.getByLabel('Password', { exact: true })).toHaveValue('');

  // The person who is signed in goes straight on with their name as it is
  // spelled. Another spelling could be another account's on an old server, so
  // the page asks.
  await signInWithPassword(same, ann.name.toUpperCase());
  await expect(asked(same)).toBeVisible();
  await same.getByRole('button', { name: 'Go back' }).click();
  await signInWithPassword(same, ` ${ann.name} `);
  await expect(statusLine(same)).toContainText(ann.name);

  // A pasted credential is not looked into: the page asks, even for ann's own.
  await pasted.getByText('Operator or script?').click();
  await pasted.getByLabel('Credential', { exact: true }).fill(ann.token);
  await pasted.getByRole('button', { name: 'Use credential' }).click();
  await expect(asked(pasted)).toBeVisible();
  await pasted.getByRole('button', { name: `Continue as ${ann.name}` }).click();
  await expect(statusLine(pasted)).toContainText(ann.name);
  expect(logins, 'nothing typed was sent').toEqual([]);

  // A reload signs in with what the browser keeps, as ever.
  await second.reload();
  await expect(statusLine(second)).toContainText(ann.name);

  // The way the page names: sign ann out, then sign in as bo.
  await first.getByRole('button', { name: /^Settings/ }).click();
  await first.getByRole('button', { name: 'Sign out', exact: true }).click();
  await first.getByRole('button', { name: 'Yes, sign out' }).click();
  // Its notice depends on what the tab hears first, the browser's word or the
  // server's refusal; that it is signed out does not.
  await expect(nameField(second)).toBeVisible();
  await signInWithPassword(second, bo.name, accountPassword);
  await expect(statusLine(second)).toContainText(bo.name);
});
