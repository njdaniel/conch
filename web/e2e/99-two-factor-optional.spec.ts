// Two-factor is each operator's choice where the host does not require it
// (issue #3139, ADR-012 amendment, server side #3093): in a real browser,
// against a conchd of its own with CONCHD_OPERATOR_TOTP unset, which is
// optional. An operator is made with `conchd operator bootstrap`, sets a
// password and skips the authenticator, signs in with the password alone,
// turns two-factor on in Settings (the key the page shows, the password and
// a code), signs in again with a code, turns it off (the password and a
// current code), and signs in with the password alone. The authenticator is
// computed here (RFC 6238, with Web Crypto), from the key the page shows.
// On a conchd that predates #3093, or on main, the Settings section does
// not exist and the test fails at it.
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { closeSync, mkdirSync, openSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import type { Page } from '@playwright/test';
import { expect, openOperatorSection, statusLine, test } from './fixtures';
import { loadWorld, repoRoot, safePath, type World } from './world';

const operator = 'tf-root';
const password = 'the optional operator passphrase of the browser suite';

interface Server {
  readonly origin: string;
  readonly appUrl: string;
  readonly setupToken: string;
  readonly process: ChildProcess;
}
let server: Server | undefined;

function theServer(): Server {
  if (server === undefined) throw new Error('the two-factor spec’s conchd did not start');
  return server;
}

function base32(text: string): Uint8Array<ArrayBuffer> {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  let bits = '';
  for (const ch of text.replace(/[\s=]/g, '').toUpperCase()) {
    const v = alphabet.indexOf(ch);
    if (v < 0) throw new Error('the key is not base32');
    bits += v.toString(2).padStart(5, '0');
  }
  const bytes: number[] = [];
  for (let i = 0; i + 8 <= bits.length; i += 8) bytes.push(parseInt(bits.slice(i, i + 8), 2));
  return Uint8Array.from(bytes);
}

// codeAt is RFC 6238 with the server's parameters: HMAC-SHA-1, six digits,
// thirty-second steps.
async function codeAt(key: Uint8Array<ArrayBuffer>, step: number): Promise<string> {
  const counter = new DataView(new ArrayBuffer(8));
  counter.setBigUint64(0, BigInt(step));
  const hmac = await crypto.subtle.importKey('raw', key, { name: 'HMAC', hash: 'SHA-1' }, false, ['sign']);
  const mac = new DataView(await crypto.subtle.sign('HMAC', hmac, counter.buffer));
  const offset = mac.getUint8(mac.byteLength - 1) & 0x0f;
  const value = (mac.getUint32(offset) & 0x7fffffff) % 1_000_000;
  return String(value).padStart(6, '0');
}

const stepNow = () => Math.floor(Date.now() / 30_000);

let secret: Uint8Array<ArrayBuffer> | undefined;
let lastStep = -1;

// freshCode is a code the server will take: of a step after the last one it
// accepted, and within a step of now. When the next one is two steps ahead,
// it waits for the clock.
async function freshCode(): Promise<string> {
  if (secret === undefined) throw new Error('no authenticator yet');
  let step = Math.max(stepNow(), lastStep + 1);
  while (step > stepNow() + 1) {
    await new Promise((resolve) => setTimeout(resolve, 1_000));
    step = Math.max(stepNow(), lastStep + 1);
  }
  lastStep = step;
  return codeAt(secret, step);
}

function serverEnv(world: World): Record<string, string | undefined> {
  const home = join(world.root, 'home');
  return {
    PATH: safePath(),
    HOME: home,
    TMPDIR: join(world.root, 'tmp'),
    XDG_CONFIG_HOME: join(home, 'config'),
    XDG_DATA_HOME: join(home, 'data'),
    XDG_STATE_HOME: join(home, 'state'),
    XDG_CACHE_HOME: join(home, 'cache'),
    CONCHD_TOTP_KEY: btoa(String.fromCharCode(...crypto.getRandomValues(new Uint8Array(32)))),
    // CONCHD_OPERATOR_TOTP is left unset: optional, conchd's own default
    // since issue #3093.
  };
}

async function healthy(origin: string): Promise<boolean> {
  try {
    return (await fetch(`${origin}/healthz`, { signal: AbortSignal.timeout(2_000) })).ok;
  } catch {
    return false;
  }
}

test.beforeAll(async () => {
  const world = loadWorld();
  const dir = join(world.root, `tf-${String(Date.now())}`);
  const data = join(dir, 'data');
  mkdirSync(dir, { recursive: true });
  const env = serverEnv(world);
  const conchd = join(world.root, 'bin', 'conchd');
  const made = spawnSync(conchd, ['operator', 'bootstrap', '--data', data, operator], { cwd: dir, env, encoding: 'utf8', timeout: 30_000 });
  if (made.status !== 0) throw new Error(`conchd operator bootstrap failed: ${made.stderr}`);
  const setupToken = made.stdout.trim();
  if (!setupToken.startsWith('conch_setup_')) throw new Error('conchd operator bootstrap printed no setup token');

  const logPath = join(dir, 'conchd.log');
  const log = openSync(logPath, 'a');
  const child = spawn(conchd, ['serve', '--listen', '127.0.0.1:0', '--web-dir', join(repoRoot, 'web', 'dist'), '--data', data], {
    cwd: dir,
    env,
    stdio: ['ignore', log, log],
  });
  closeSync(log);
  const deadline = Date.now() + 20_000;
  while (Date.now() < deadline) {
    const address = /conchd \S+ listening on (\S+:\d+) /.exec(readFileSync(logPath, 'utf8'))?.[1];
    if (address !== undefined && (await healthy(`http://${address}`))) {
      server = { origin: `http://${address}`, appUrl: `http://${address}/app/`, setupToken, process: child };
      return;
    }
    if (child.exitCode !== null) break;
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  child.kill('SIGTERM');
  throw new Error(`the two-factor spec’s conchd did not become healthy:\n${readFileSync(logPath, 'utf8')}`);
});

test.afterAll(() => {
  // The process this spec started, and no other.
  server?.process.kill('SIGTERM');
});

async function passwordSignIn(page: Page): Promise<void> {
  await page.getByLabel('Name', { exact: true }).fill(operator);
  await page.getByLabel('Password', { exact: true }).fill(password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
}

// passwordOnly signs in with the password alone, through the API, and gives
// the page the session it made (as the operator spec does with a rotated
// one). The server gives such an operator a member's credential (issue
// #3093), which the sign-in form here does not yet take for an operator's
// own: it stops at the warning for a script's credential. Teaching the form
// is the sign-in's issue, not Settings'.
async function passwordOnly(page: Page): Promise<string> {
  const { origin, appUrl } = theServer();
  const reply = await fetch(`${origin}/v1/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ name: operator, password }),
  });
  expect(reply.status).toBe(200);
  const body = (await reply.json()) as { next: string; token?: string };
  expect(body.next).toBe('signed_in');
  const token = body.token ?? '';
  await page.goto(appUrl);
  await page.evaluate((t) => {
    window.sessionStorage.setItem('conch.web.token', t);
  }, token);
  await page.reload();
  await expect(statusLine(page)).toContainText(operator);
  return token;
}

// signOut ends this browser's sign-in, in Settings, past its question.
async function signOut(page: Page): Promise<void> {
  const out = page.getByRole('button', { name: 'Sign out', exact: true });
  if (!(await out.isVisible())) await page.getByRole('button', { name: 'Settings' }).click();
  await out.click();
  await page.getByRole('group', { name: /^Sign out of this browser\?/ }).getByRole('button', { name: 'Yes, sign out', exact: true }).click();
  await expect(page.getByLabel('Name', { exact: true })).toBeVisible();
}

// settingsSection opens Settings and Two-factor, and returns the section.
async function settingsSection(page: Page) {
  await page.getByRole('button', { name: 'Settings' }).click();
  await page.getByRole('button', { name: 'Two-factor' }).click();
  return page.getByRole('region', { name: 'Two-factor' });
}

test('an operator turns two-factor on, signs in with a code, turns it off, and signs in with the password alone', async ({ meet, secrets }) => {
  test.setTimeout(240_000);
  const { appUrl, setupToken } = theServer();
  secrets.push(setupToken, password);
  const { page } = await meet();
  await page.goto(appUrl);

  // Setup: a password, and the authenticator skipped (the server allows it).
  await openOperatorSection(page);
  await page.getByRole('button', { name: 'Set up an operator account' }).click();
  await page.getByLabel('Setup token').fill(setupToken);
  await page.getByRole('button', { name: 'Continue' }).click();
  await page.getByLabel('Choose a password').fill(password);
  await page.getByLabel('Type it again').fill(password);
  await page.getByRole('button', { name: 'Set password' }).click();
  await expect(page.getByRole('heading', { name: 'Your authenticator app' })).toBeVisible();
  await page.getByRole('button', { name: 'Skip' }).click();
  await page.getByRole('button', { name: 'Go to sign-in' }).click();

  // Setup is done; the password alone signs in, with no code step.
  secrets.push(await passwordOnly(page));

  // Turn it on: the key, a warning before anything is sent, the password and
  // a code. A wrong password is an inline error that leaves the form filled.
  let section = await settingsSection(page);
  await expect(section.getByRole('button', { name: 'Remove authenticator' })).toHaveCount(0);
  await section.getByRole('button', { name: 'Set up authenticator' }).click();
  const key = section.getByLabel('Authenticator key');
  await expect(key).toHaveCount(0);
  await section.getByRole('button', { name: 'Reveal the key' }).click();
  await expect(key).toBeVisible();
  secret = base32((await key.locator('dd code').textContent()) ?? '');
  expect(secret.length).toBe(20);
  await expect(section.getByText(/signs you out everywhere else/)).toBeVisible();
  await section.getByLabel('Current password').fill('not the password of this operator');
  const code = await freshCode();
  await section.getByLabel('Code the app shows now').fill(code);
  await section.getByRole('button', { name: 'Confirm authenticator' }).click();
  await expect(section.getByText(/The password or the code is not right/)).toBeVisible();
  await expect(section.getByLabel('Current password')).toHaveValue('not the password of this operator');
  await expect(section.getByLabel('Code the app shows now')).toHaveValue(code);
  await section.getByLabel('Current password').fill(password);
  await section.getByLabel('Code the app shows now').fill(await freshCode());
  await section.getByRole('button', { name: 'Confirm authenticator' }).click();
  await expect(section.getByText(/Two-factor is on/)).toBeVisible();
  // This sign-in goes on, and now offers Remove.
  await expect(section.getByRole('button', { name: 'Remove authenticator' })).toBeVisible();
  await expect(statusLine(page)).toContainText(operator);

  // Sign in again: the password alone signs nobody in, a code does.
  await signOut(page);
  await passwordSignIn(page);
  await expect(page.getByLabel('Code from your authenticator app')).toBeVisible();
  await expect(statusLine(page)).toHaveCount(0);
  await page.getByLabel('Code from your authenticator app').fill(await freshCode());
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(statusLine(page)).toContainText(operator);

  // Turn it off: the password and a current code.
  section = await settingsSection(page);
  await expect(section.getByText(/signs you out everywhere else/)).toBeVisible();
  await section.getByLabel('Current password').fill(password);
  await section.getByLabel('Code from your authenticator app').fill(await freshCode());
  await section.getByRole('button', { name: 'Remove authenticator' }).click();
  await expect(section.getByText(/Two-factor is off/)).toBeVisible();
  await expect(section.getByRole('button', { name: 'Set up authenticator' })).toBeVisible();

  // The password alone signs in again.
  await signOut(page);
  secrets.push(await passwordOnly(page));
});
