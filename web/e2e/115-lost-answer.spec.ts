// The ways in when the connection breaks after the server did the work and
// before the page has the answer (issue #3932), against a real conchd: the
// request goes through (route.fetch) and its answer is cut (route.abort).
// The page says it cannot tell, and what it says to do next works.
//
// The setup needs a conchd of its own, whose first operator is made with
// `conchd operator bootstrap` (as 23-operator-auth does). It is started here
// and stopped here. The authenticator is computed (RFC 6238).
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { closeSync, mkdirSync, openSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import type { Page } from '@playwright/test';
import { recoveryCodeSetV1 } from '../src/schema/generated';
import { makeMemberLink } from './api';
import { accountPassword, expect, fillAccount, openOperatorSection, signInWithPassword, statusLine, test } from './fixtures';
import { inviteUrl, loadWorld, repoRoot, safePath } from './world';

// loseAnswer lets the next write to path through and cuts its answer. It
// gives the answer the page never had, and how many writes were sent.
async function loseAnswer(page: Page, path: string) {
  const lost = { body: '', status: 0, sent: 0 };
  await page.route(`**${path}`, async (route) => {
    if (route.request().method() === 'GET') return route.continue();
    lost.sent++;
    if (lost.sent > 1) return route.continue();
    const answer = await route.fetch();
    lost.status = answer.status();
    lost.body = await answer.text();
    await route.abort('connectionreset');
  });
  return lost;
}

// keepTokens holds every token of an answer secret: none may be on a page.
function keepTokens(secrets: string[], body: string) {
  for (const [, token] of body.matchAll(/"(conch_[A-Za-z0-9_-]+)"/g)) if (token !== undefined) secrets.push(token);
}

const noDenial = (page: Page) => expect(page.getByText(/Cannot reach the server|Could not generate|unexpected reply/)).toHaveCount(0);

test('#3932 joining by an invite: the account was made, and the page leads to signing in to it', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const name = `lost-join-${Date.now().toString(36)}`;
  secrets.push(accountPassword);
  const invite = await makeMemberLink(world, world.tokens.operator, { kind: 'member', landing_channels: ['general'], max_uses: 5 });
  const { page } = await meet();
  await page.goto(inviteUrl(world, invite.code));
  await page.getByRole('button', { name: 'Create an account', exact: true }).click();
  const lost = await loseAnswer(page, '/v2/invites/redeem');
  await fillAccount(page, name);
  await expect(page.getByText(/cannot tell whether your account was made\. Try signing in with the name and password you just chose\./)).toBeVisible();
  await noDenial(page);
  expect([lost.status, lost.sent]).toEqual([201, 1]);
  keepTokens(secrets, lost.body);

  // Trying again all the same: the name is taken, by the account just made.
  await page.getByRole('button', { name: 'Create account', exact: true }).click();
  await expect(page.getByText('That name is taken. Choose another. It may be the account you just made: then sign in with it.')).toBeVisible();
  await page.getByRole('button', { name: 'Go to sign-in' }).click();
  await signInWithPassword(page, name);
  await expect(statusLine(page)).toContainText(name);
  await expect(page.getByRole('button', { name: /^general/ }).first()).toBeVisible();
});

test('#3932 recovery codes: the old ones may no longer work, until a new set is shown, which resets the password', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const name = `lost-codes-${Date.now().toString(36)}`;
  const changed = 'a new passphrase for the person who lost the answer';
  secrets.push(accountPassword, changed);
  const invite = await makeMemberLink(world, world.tokens.operator, { kind: 'member', landing_channels: ['general'], max_uses: 1 });
  const { page } = await meet();
  await page.goto(inviteUrl(world, invite.code));
  await page.getByRole('button', { name: 'Create an account', exact: true }).click();
  await fillAccount(page, name);
  await expect(statusLine(page)).toContainText('Connected');
  await page.getByRole('button', { name: 'Settings' }).click();
  const panel = page.getByRole('region', { name: 'Recovery codes' });
  const unfold = () => page.getByRole('button', { name: 'Recovery codes', exact: true }).click();
  await unfold();
  // Making codes asks for a recent proof, which a join is not.
  await panel.getByRole('button', { name: 'Generate recovery codes' }).click();
  const proof = page.getByRole('dialog', { name: 'Confirm it is you' });
  await proof.getByLabel('Your password').fill(accountPassword);
  await proof.getByRole('button', { name: 'Confirm' }).click();
  const shown = panel.getByRole('group', { name: 'New recovery codes' }).getByRole('listitem');
  await expect(shown).toHaveCount(10);
  const old = (await shown.first().textContent()) ?? '';
  secrets.push(...(await shown.allTextContents()));
  await panel.getByRole('button', { name: 'Done' }).click();

  const lost = await loseAnswer(page, '/v1/password/recovery/codes');
  await panel.getByRole('button', { name: 'Generate new recovery codes' }).click();
  await panel.getByRole('button', { name: 'Replace recovery codes' }).click();
  const doubt = panel.getByText(/cannot tell whether your recovery codes were replaced\. Codes you saved before may no longer work\. Make a new set and save it\./);
  await expect(doubt).toBeVisible();
  await expect(panel.getByText(/recovery codes remaining/)).toHaveCount(0);
  await noDenial(page);
  expect(lost.sent).toBe(1);
  const unseen: unknown = JSON.parse(lost.body);
  expect(recoveryCodeSetV1(unseen)).toEqual([]);
  secrets.push(...(unseen as { codes: string[] }).codes);

  // It still says so when the page is loaded again.
  await page.reload();
  await expect(statusLine(page)).toContainText('Connected');
  await page.getByRole('button', { name: 'Settings' }).click();
  await unfold();
  await expect(doubt).toBeVisible();

  // The way it names: a new set, and its codes work where the old ones don't.
  await panel.getByRole('button', { name: 'Generate new recovery codes' }).click();
  await panel.getByRole('button', { name: 'Replace recovery codes' }).click();
  await expect(shown).toHaveCount(10);
  const fresh = (await shown.first().textContent()) ?? '';
  secrets.push(...(await shown.allTextContents()));
  await expect(doubt).toHaveCount(0);
  await panel.getByRole('button', { name: 'Done' }).click();
  await expect(panel.getByText('10 recovery codes remaining.')).toBeVisible();

  const { page: later } = await meet();
  await later.goto(world.appUrl);
  await later.getByLabel('Name', { exact: true }).fill(`${name} `);
  await later.getByRole('link', { name: 'Forgot password?' }).click();
  await later.getByRole('button', { name: 'Use a recovery code' }).click();
  const code = later.getByLabel('Recovery code', { exact: true });
  const reset = async (password: string) => {
    await later.getByLabel('New password', { exact: true }).fill(password);
    await later.getByLabel('Type it again').fill(password);
    await later.getByRole('button', { name: 'Reset password' }).click();
  };
  await code.fill(old);
  await reset(changed);
  await expect(later.getByText('The recovery details are invalid.')).toBeVisible();
  // Only the password refused: the code stays.
  await code.fill(fresh);
  await reset('aaaaaaaa');
  await expect(later.getByText('Choose a less common password that does not contain your name.')).toBeVisible();
  await expect(code).toHaveValue(fresh);
  await reset(changed);
  await expect(later.getByRole('heading', { name: 'Password reset' })).toBeVisible();
  await later.getByRole('button', { name: 'Back to sign in' }).click();
  // A space after the name, as a phone's keyboard adds one.
  await signInWithPassword(later, `${name} `, changed);
  await expect(statusLine(later)).toContainText(name);
});

const operator = 'lost-root';
const passphrase = 'the passphrase of the operator who lost an answer';
let server: { readonly appUrl: string; readonly setupToken: string; readonly process: ChildProcess } | undefined;

test.describe('an operator’s setup', () => {
  test.beforeAll(async () => {
    const world = loadWorld();
    const dir = join(world.root, `lost-${String(Date.now())}`);
    const home = join(world.root, 'home');
    mkdirSync(dir, { recursive: true });
    const env = {
      PATH: safePath(),
      HOME: home,
      TMPDIR: join(world.root, 'tmp'),
      XDG_CONFIG_HOME: join(home, 'config'),
      XDG_DATA_HOME: join(home, 'data'),
      XDG_STATE_HOME: join(home, 'state'),
      XDG_CACHE_HOME: join(home, 'cache'),
      CONCHD_TOTP_KEY: btoa(String.fromCharCode(...crypto.getRandomValues(new Uint8Array(32)))),
    };
    const conchd = join(world.root, 'bin', 'conchd');
    const data = join(dir, 'data');
    const made = spawnSync(conchd, ['operator', 'bootstrap', '--data', data, operator], { cwd: dir, env, encoding: 'utf8', timeout: 30_000 });
    if (made.status !== 0) throw new Error(`conchd operator bootstrap failed: ${made.stderr}`);
    const logPath = join(dir, 'conchd.log');
    const log = openSync(logPath, 'a');
    const child = spawn(conchd, ['serve', '--listen', '127.0.0.1:0', '--web-dir', join(repoRoot, 'web', 'dist'), '--data', data], { cwd: dir, env, stdio: ['ignore', log, log] });
    closeSync(log);
    const deadline = Date.now() + 20_000;
    while (Date.now() < deadline && child.exitCode === null) {
      const address = /conchd \S+ listening on (\S+:\d+) /.exec(readFileSync(logPath, 'utf8'))?.[1];
      if (address !== undefined && (await fetch(`http://${address}/healthz`).then((r) => r.ok, () => false))) {
        server = { appUrl: `http://${address}/app/`, setupToken: made.stdout.trim(), process: child };
        return;
      }
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
    child.kill('SIGTERM');
    throw new Error(`this spec’s conchd did not become healthy:\n${readFileSync(logPath, 'utf8')}`);
  });
  // The process this spec started, and no other.
  test.afterAll(() => { server?.process.kill('SIGTERM'); });

  // codeAt is RFC 6238 as the server has it: HMAC-SHA-1, six digits, steps of
  // thirty seconds.
  async function codeAt(key: Uint8Array<ArrayBuffer>, step: number): Promise<string> {
    const counter = new DataView(new ArrayBuffer(8));
    counter.setBigUint64(0, BigInt(step));
    const hmac = await crypto.subtle.importKey('raw', key, { name: 'HMAC', hash: 'SHA-1' }, false, ['sign']);
    const mac = new DataView(await crypto.subtle.sign('HMAC', hmac, counter.buffer));
    return String((mac.getUint32(mac.getUint8(19) & 0x0f) & 0x7fffffff) % 1_000_000).padStart(6, '0');
  }
  function base32(text: string): Uint8Array<ArrayBuffer> {
    const bits = Array.from(text.replace(/[\s=]/g, ''), (c) => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0')).join('');
    return Uint8Array.from(bits.match(/.{8}/g) ?? [], (byte) => parseInt(byte, 2));
  }
  const stepNow = () => Math.floor(Date.now() / 30_000);

  test('#3932 the password and the last step: the page goes on, then leads to signing in, which works', async ({ meet, secrets }) => {
    if (server === undefined) throw new Error('this spec’s conchd did not start');
    secrets.push(server.setupToken, passphrase);
    const { page } = await meet();
    await page.goto(server.appUrl);
    await openOperatorSection(page);
    await page.getByRole('button', { name: 'Set up an operator account' }).click();
    await page.getByLabel('Setup token').fill(server.setupToken);
    await page.getByRole('button', { name: 'Continue' }).click();

    const password = await loseAnswer(page, '/v1/password/mine');
    await page.getByLabel('Choose a password').fill(passphrase);
    await page.getByLabel('Type it again').fill(passphrase);
    await page.getByRole('button', { name: 'Set password' }).click();
    await expect(page.getByText('Your password is set: the one you typed when the server did not answer.')).toBeVisible();
    expect([password.status, password.sent]).toEqual([200, 1]);

    await page.getByRole('button', { name: 'Show the key' }).click();
    const shown = (await page.getByLabel('Authenticator key').locator('dd code').textContent()) ?? '';
    secrets.push(shown);
    const key = base32(shown);
    const last = await loseAnswer(page, '/v1/totp/confirm');
    const used = stepNow();
    await page.getByLabel('Code the app shows now').fill(await codeAt(key, used));
    await page.getByRole('button', { name: 'Finish setup' }).click();
    await expect(page.getByText(/cannot tell whether setup is complete\. Type the next code the app shows to find out\./)).toBeVisible();
    await noDenial(page);
    expect([last.status, last.sent]).toEqual([204, 1]);

    await page.getByLabel('Code the app shows now').fill(await codeAt(key, used + 1));
    await page.getByRole('button', { name: 'Finish setup' }).click();
    await expect(page.getByText(/it may be complete:.* Go to sign-in and try your name and password/)).toBeVisible();
    await page.getByRole('button', { name: 'Go to sign-in' }).click();
    await signInWithPassword(page, operator, passphrase);
    // The code of the lost answer is spent: the next one signs in.
    await page.getByLabel('Code from your authenticator app').fill(await codeAt(key, Math.max(stepNow(), used + 1)));
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(statusLine(page)).toContainText(operator);
  });
});
