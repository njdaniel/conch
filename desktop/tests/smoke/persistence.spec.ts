// Staying signed in across a restart, in the packaged app (#2077, #2258),
// against a disposable conchd and a REAL Secret Service: an isolated
// gnome-keyring on a private session bus (./keyring.ts), never the
// developer's own keyring or bus.
//
// What it proves: with an unlocked keyring and "Keep me signed in on this
// computer" on, a member's password sign-in is sealed with the keyring's key
// (v11) and nothing readable is left on disk; the app quits and starts again
// signed in, with no password; sign-out deletes the entry, and the next start
// asks again. With the choice off, or with no Secret Service at all, nothing is
// written and the next start asks again. A sign-in skipped with a locked
// keyring is restored after unlock and relaunch, and a failed save can be
// seen from the tray.
//
// What it does not prove: Nick's desktop (COSMIC, his gnome-keyring, a .deb
// install, a keyring unlocked by PAM at login, a prompt to unlock one that is
// locked), KWallet or the XDG Secret portal. The operator test does revoke
// a kept sign-in between runs. The desktop name is GNOME here,
// which Chromium maps to libsecret as it does COSMIC (the #2077 diagnosis,
// summarised in docs/design/linux-desktop.md §4.1).
//
// On Windows (issue #3784) the same tests run on DPAPI, the protected storage it
// always has: no bus, no keyring, and the tests that need one missing or locked
// are skipped.
//
// It needs dbus-daemon, gnome-keyring-daemon and busctl. Without them it is
// skipped and says so on a developer's machine. With CI set it fails instead:
// CI's desktop-smoke job installs gnome-keyring and dbus, and a job that lost
// one of them must not pass by skipping.
import { spawn, spawnSync } from 'node:child_process';
import { createHmac } from 'node:crypto';
import { once } from 'node:events';
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { createServer, request } from 'node:http';
import { join } from 'node:path';

import { chromium, expect, test, type Browser, type Page } from '@playwright/test';

import { listOwnCredentialsResponseV1, type ListOwnCredentialsResponseV1 } from '../../../web/src/schema/generated.ts';
import { fromServer } from '../../../web/src/schema/validate.ts';
import { startConchd, type Disposable } from './conchd.ts';
import { listFiles, readEveryFile } from './files.ts';
import { sealed as isSealed, secretBusMissing, startSecretBus, type SecretBus } from './keyring.ts';
import { fillSecret, launch, livePage, openOperatorSection, privateDir, removeDir, windows, type Launched } from './launch.ts';

const missing = secretBusMissing();
const keptIn = windows ? 'Your sign-in will be kept on this computer, sealed by Windows for your account.' : 'Your sign-in will be kept in the system keyring.';

const bar = (page: Page) => page.getByRole('banner', { name: 'Server' });
const keep = (page: Page) => page.getByRole('checkbox', { name: 'Keep me signed in on this computer' });
const staying = (page: Page) => page.getByRole('status', { name: 'Staying signed in' });
// The returning member's password form (web/src/SignIn.tsx), not any field
// labelled Password: the signed-in client has its own (password change).
const signInForm = (page: Page) => page.locator('form#password-sign-in');

function authenticator(key: string): () => Promise<string> {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  let bits = '';
  for (const character of key.replace(/[\s=]/g, '').toUpperCase()) {
    const value = alphabet.indexOf(character);
    if (value < 0) throw new Error('the authenticator key is not base32');
    bits += value.toString(2).padStart(5, '0');
  }
  const secret = Buffer.from((bits.match(/.{8}/g) ?? []).map((byte) => Number.parseInt(byte, 2)));
  expect(secret).toHaveLength(20);
  let last = -1;
  return async () => {
    const now = () => Math.floor(Date.now() / 30_000);
    let step = Math.max(now(), last + 1);
    while (step > now() + 1) {
      await new Promise((resolve) => setTimeout(resolve, 1_000));
      step = Math.max(now(), last + 1);
    }
    last = step;
    const counter = Buffer.alloc(8);
    counter.writeBigUInt64BE(BigInt(last));
    const mac = createHmac('sha1', secret).update(counter).digest();
    const offset = mac.readUInt8(mac.length - 1) & 0x0f;
    return String((mac.readUInt32BE(offset) & 0x7fffffff) % 1_000_000).padStart(6, '0');
  };
}

function vaultFiles(userData: string): string[] {
  const vault = join(userData, 'vault');
  return existsSync(vault) ? listFiles(vault) : [];
}

// No file under the data root holds the password. The test checks the
// seal on the credential file without inspecting the bearer.
function nothingReadable(userData: string, secrets: readonly string[]): void {
  readEveryFile(userData, (file, bytes) => {
    for (const secret of secrets) expect(bytes.includes(secret), file).toBe(false);
  });
}

interface Run {
  readonly app: Launched;
  readonly browser: Browser;
  readonly page: Page;
}

async function start(userData: string, bus: SecretBus): Promise<Run> {
  const app = launch({ debugPort: true, userData, env: bus.env });
  const browser = await chromium.connectOverCDP(await app.cdpUrl());
  return { app, browser, page: await livePage(browser) };
}

async function quit(run: Run): Promise<void> {
  try {
    await run.browser.close();
  } finally {
    await run.app.stop();
  }
}

// The quit before a relaunch, with nothing readable left by it. It looks before
// the quit too, except on Windows, where Chromium lets nobody else read the
// files it has open.
async function quitLeavingNothing(run: Run, userData: string, secrets: readonly string[]): Promise<void> {
  if (!windows) nothingReadable(userData, secrets);
  await quit(run);
  nothingReadable(userData, secrets);
}

async function addServer(run: Run, origin: string): Promise<Page> {
  await run.page.getByLabel('Server address').fill(origin);
  void run.page
    .getByRole('button', { name: 'Continue' })
    .click()
    .catch(() => undefined);
  return livePage(run.browser, run.page);
}

async function signIn(page: Page, name: string, password: string): Promise<void> {
  await page.getByLabel('Name', { exact: true }).fill(name);
  await fillSecret(page.getByLabel('Password', { exact: true }), password, 'the password');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
}

async function signOut(run: Run, page: Page): Promise<Page> {
  await page.getByRole('button', { name: 'Settings' }).click();
  await page.getByRole('button', { name: 'Sign out', exact: true }).click();
  void page
    .getByRole('button', { name: 'Yes, sign out', exact: true })
    .click()
    .catch(() => undefined);
  return livePage(run.browser, page);
}

// Hold the login request until the packaged app has hidden its window. The
// proxy forwards the request and response as streams and never logs either.
async function holdLogin(origin: string) {
  let release: () => void = () => undefined;
  let seen: () => void = () => undefined;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  const login = new Promise<void>((resolve) => { seen = resolve; });
  const target = new URL(origin);
  const proxy = createServer((incoming, outgoing) => {
    const forward = (): void => {
      const upstream = request({ hostname: target.hostname, port: target.port, method: incoming.method, path: incoming.url, headers: incoming.headers }, (answer) => {
        outgoing.writeHead(answer.statusCode ?? 502, answer.headers);
        answer.pipe(outgoing);
      });
      upstream.on('error', () => { outgoing.writeHead(502).end(); });
      incoming.pipe(upstream);
    };
    if (incoming.method === 'POST' && incoming.url === '/v1/login') {
      seen();
      void gate.then(forward);
    } else forward();
  });
  await new Promise<void>((resolve, reject) => {
    proxy.once('error', reject);
    proxy.listen(0, '127.0.0.1', resolve);
  });
  const addr = proxy.address();
  if (addr === null || typeof addr === 'string') throw new Error('no address for the login gate');
  return {
    origin: `http://127.0.0.1:${String(addr.port)}`,
    login,
    release,
    stop: (): void => {
      release();
      proxy.close();
      proxy.closeAllConnections();
    },
  };
}

// The watcher has no window or panel, but Electron exports the same tray menu
// on this private bus that it would hand to a panel.
// Asks the app's window to close the way a window manager does (WM_DELETE_WINDOW
// over X11, ./close-window.py); returns how many windows were asked. Needs an X
// display: CI's xvfb-run, or a local xvfb-run -a, not CONCH_SMOKE_HEADLESS.
function closeWindow(pid: number | undefined): number {
  return windowTool(pid);
}

// How many of the app's top-level windows are on screen (mapped).
function shownWindows(pid: number | undefined): number {
  return windowTool(pid, 'viewable');
}

function windowTool(pid: number | undefined, ...mode: string[]): number {
  if (pid === undefined) throw new Error('the app has no pid');
  const result = spawnSync('python3', ['-I', join(import.meta.dirname, 'close-window.py'), String(pid), ...mode], { encoding: 'utf8', timeout: 10_000 });
  return result.status === 0 ? Number(result.stdout.trim()) : -1;
}

async function startTrayWatcher(bus: SecretBus) {
  const watcher = spawn('python3', [join(import.meta.dirname, 'tray-watcher.py')], { env: bus.env, stdio: ['ignore', 'ignore', 'inherit'] });
  const call = (args: readonly string[]): string => {
    const result = spawnSync('busctl', ['--user', ...args], { env: bus.env, encoding: 'utf8', timeout: 3_000 });
    return result.status === 0 ? result.stdout : '';
  };
  try {
    await once(watcher, 'spawn');
    await expect.poll(() => call(['get-property', 'org.kde.StatusNotifierWatcher', '/StatusNotifierWatcher', 'org.kde.StatusNotifierWatcher', 'IsStatusNotifierHostRegistered']).trim()).toBe('b true');
  } catch (error) {
    watcher.kill();
    throw error;
  }
  return {
    menu: (): string => {
      // Chromium's item is the one name on the bus of this shape; the watcher's
      // own record of registrations is not relied on.
      const name = /^(org\.freedesktop\.StatusNotifierItem-\S+)/mu.exec(call(['list', '--no-legend']))?.[1];
      if (name === undefined) return '';
      const path = '/StatusNotifierItem';
      const menu = /^o "([^"]+)"$/u.exec(call(['get-property', name, path, 'org.kde.StatusNotifierItem', 'Menu']).trim())?.[1];
      return menu === undefined ? '' : call(['call', name, menu, 'com.canonical.dbusmenu', 'GetLayout', 'iias', '0', '100', '0']);
    },
    stop: (): void => { watcher.kill(); },
  };
}

test.describe('staying signed in across a restart (issue #2077)', () => {
  test.skip(missing !== null && process.env['CI'] === undefined, missing ?? '');

  let server: Disposable;
  let userData: string;
  let bus: SecretBus | null = null;
  let run: Run | null = null;

  test.beforeAll(async () => {
    test.setTimeout(240_000);
    if (missing !== null) throw new Error(`CI must run this spec: ${missing}`);
    // The kept operator sign-in below is a rule of a server that requires
    // an operator's authenticator (ADR-012; issue #3128 keeps it there).
    server = await startConchd({ totp: true, operatorTotp: 'required' });
  });

  test.afterAll(async () => {
    await server.stop();
  });

  test.beforeEach(() => {
    userData = privateDir('conch-desktop-persist-');
  });

  test.afterEach(async () => {
    try {
      if (run !== null) await quit(run);
    } finally {
      run = null;
      await bus?.stop();
      bus = null;
      removeDir(userData);
    }
  });

  test('with an unlocked keyring and the choice on: kept, the relaunch is signed in without a password, sign-out ends it', async () => {
    test.setTimeout(180_000);
    bus = await startSecretBus({ keyring: 'unlocked' });
    run = await start(userData, bus);
    let page = await addServer(run, server.origin);
    await expect(keep(page)).toBeChecked();
    await expect(keep(page)).toBeEnabled();
    await expect(staying(page)).toContainText(keptIn);
    await signIn(page, server.member.name, server.member.password);
    await expect(bar(page)).toContainText(server.member.name);
    await expect(bar(page)).not.toContainText('until the app closes');

    // One credential, sealed with the keyring's key; the password nowhere.
    const sealed = vaultFiles(userData);
    expect(sealed).toHaveLength(1);
    expect(isSealed(readFileSync(sealed[0] ?? '')), 'the saved sign-in is sealed').toBe(true);
    await quitLeavingNothing(run, userData, [server.member.password]);
    if (windows) {
      // The key of that seal is itself sealed, by DPAPI for this Windows account.
      const state = JSON.parse(readFileSync(join(userData, 'Local State'), 'utf8')) as { os_crypt?: { encrypted_key?: string } };
      expect(Buffer.from(state.os_crypt?.encrypted_key ?? '', 'base64').subarray(0, 5).toString('latin1')).toBe('DPAPI');
    }
    run = await start(userData, bus);
    page = run.page;
    // Straight into the client: no sign-in form, no password.
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    await expect(bar(page)).toContainText(server.member.name);
    await expect(signInForm(page)).toHaveCount(0);

    page = await signOut(run, page);
    await expect(signInForm(page)).toBeVisible();
    await expect.poll(() => vaultFiles(userData)).toEqual([]);

    await quit(run);
    run = await start(userData, bus);
    await expect(signInForm(run.page)).toBeVisible();
    await expect(run.page.getByRole('heading', { name: 'general' })).toHaveCount(0);
  });

  // TRIAL (#3784): remove before the merge, to the line END TRIAL. Does a kept
  // sign-in outlive an app that is killed right after it, when Chromium may not
  // have written the key of the seal yet? It reports and does not judge.
  for (const wait of [0, 12_000]) {
    test(`TRIAL killed ${String(wait)} ms after the sign-in was kept`, async () => {
      test.skip(process.env['CONCH_SMOKE_TRIAL'] !== '1', 'trial only');
      test.setTimeout(120_000);
      bus = await startSecretBus({ keyring: 'unlocked' });
      const began = Date.now();
      run = await start(userData, bus);
      const page = await addServer(run, server.origin);
      await signIn(page, server.member.name, server.member.password);
      await expect(bar(page)).toContainText(server.member.name);
      await expect.poll(() => vaultFiles(userData).length).toBe(1);
      await new Promise((r) => setTimeout(r, wait));
      const age = Date.now() - began;
      run.app.child.kill('SIGKILL');
      await run.app.exited;
      await run.browser.close();
      const state = join(userData, 'Local State');
      const key = existsSync(state) && readFileSync(state, 'utf8').includes('"encrypted_key"');
      run = await start(userData, bus);
      const inside = run.page.getByRole('heading', { name: 'general' });
      await expect(inside.or(signInForm(run.page))).toBeVisible();
      const words = await bar(run.page).textContent();
      console.log(`TRIAL kill: ${String(age)} ms after the start; Local State ${existsSync(state) ? 'exists' : 'missing'}, key ${key ? 'written' : 'not written'}; the relaunch is ${(await inside.count()) > 0 ? 'signed in' : 'signed out'}; the bar says: ${words ?? ''}`);
      console.log(run.app.output().split('\n').filter((l) => /sign-in|keyring|storage/u.test(l)).join('\n'));
    });
  }
  // END TRIAL

  test('with the choice off: nothing is written, and the relaunch asks again', async () => {
    test.setTimeout(180_000);
    bus = await startSecretBus({ keyring: 'unlocked' });
    run = await start(userData, bus);
    const page = await addServer(run, server.origin);
    await keep(page).uncheck();
    await expect(keep(page)).not.toBeChecked();
    await signIn(page, server.member.name, server.member.password);
    expect(vaultFiles(userData)).toEqual([]);
    await quitLeavingNothing(run, userData, [server.member.password]);
    run = await start(userData, bus);
    await expect(signInForm(run.page)).toBeVisible();
    // A new window: the choice is on again by default.
    await expect(keep(run.page)).toBeChecked();
  });

  test('an operator opts in at the code step, relaunches signed in and loses the saved sign-in after revocation', async () => {
    test.setTimeout(180_000);
    const password = 'the operator passphrase of the desktop suite';
    bus = await startSecretBus({ keyring: 'unlocked' });
    run = await start(userData, bus);
    let page = await addServer(run, server.origin);

    await openOperatorSection(page);
    await page.getByRole('button', { name: 'Set up an operator account' }).click();
    await fillSecret(page.getByLabel('Setup token'), await server.operatorSetupToken(), 'the setup token');
    await page.getByRole('button', { name: 'Continue', exact: true }).click();
    await fillSecret(page.getByLabel('Choose a password'), password, 'the new password');
    await fillSecret(page.getByLabel('Type it again'), password, 'the confirmation password');
    await page.getByRole('button', { name: 'Set password' }).click();
    await expect(page.getByRole('heading', { name: 'Your authenticator app' })).toBeVisible();
    await expect(page.getByLabel('Authenticator key')).toHaveCount(0);
    await page.getByRole('button', { name: 'Show the key' }).click();
    const key = page.getByLabel('Authenticator key');
    await expect(key).toBeVisible();
    const code = authenticator((await key.locator('dd code').textContent()) ?? '');
    await expect(key).toContainText('6 digits, every 30 seconds');
    await fillSecret(page.getByLabel('Code the app shows now'), await code(), 'the authenticator code');
    await page.getByRole('button', { name: 'Finish setup' }).click();
    await expect(page.getByRole('heading', { name: 'Setup is complete' })).toBeVisible();
    await page.getByRole('button', { name: 'Go to sign-in' }).click();
    await expect(page.getByText('Setup is complete. Sign in with your name, your password and a code')).toBeVisible();

    await page.getByLabel('Name', { exact: true }).fill('smoke-operator');
    await fillSecret(page.getByLabel('Password', { exact: true }), password, 'the password');
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'Sign in: your code' })).toBeVisible();
    await expect(keep(page)).not.toBeChecked();
    await keep(page).check();
    await fillSecret(page.getByLabel('Code from your authenticator app'), await code(), 'the authenticator code');
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    const sealed = vaultFiles(userData);
    expect(sealed).toHaveLength(1);
    expect(isSealed(readFileSync(sealed[0] ?? '')), 'the saved sign-in is sealed').toBe(true);
    await quitLeavingNothing(run, userData, [password]);
    run = await start(userData, bus);
    page = run.page;
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    await expect(signInForm(page)).toHaveCount(0);
    await page.getByRole('button', { name: 'Settings' }).click();
    await page.getByRole('button', { name: 'Your sign-ins' }).click();
    const signIns = page.getByRole('region', { name: 'Your sign-ins' });
    await expect(signIns.getByRole('listitem').filter({ hasText: 'This device' })).toContainText('Kept on ');
    await quit(run);
    run = null;

    const listed = await server.api(server.operatorToken, 'GET', '/v1/credentials/mine');
    expect(listed.status).toBe(200);
    expect(fromServer(listOwnCredentialsResponseV1)(listed.body)).toEqual([]);
    const kept = (listed.body as ListOwnCredentialsResponseV1).credentials.find((credential) => credential.kept === true);
    if (kept === undefined) throw new Error('the server has no kept operator sign-in');
    expect((await server.api(server.operatorToken, 'DELETE', `/v1/credentials/mine/${String(kept.id)}`)).status).toBe(204);

    run = await start(userData, bus);
    await expect(signInForm(run.page)).toBeVisible();
    await expect(bar(run.page)).toContainText('Your saved sign-in for this server has ended');
    await expect.poll(() => vaultFiles(userData)).toEqual([]);
  });

  test('with no Secret Service: the reason appears after opt-in, nothing is written, and the relaunch asks again', async () => {
    test.skip(windows, 'a Linux keyring: the protected storage of Windows is never missing');
    test.setTimeout(180_000);
    bus = await startSecretBus({ keyring: 'none' });
    run = await start(userData, bus);
    const page = await addServer(run, server.origin);
    await expect(keep(page)).not.toBeChecked();
    await expect(staying(page)).not.toContainText('No system keyring is unlocked');
    await keep(page).check();
    await expect(staying(page)).toContainText('No system keyring is unlocked, so you’ll be asked to sign in each time Conch starts.');
    await signIn(page, server.member.name, server.member.password);
    await expect(bar(page)).toContainText('until the app closes');
    // Not even a ciphertext sealed with Chromium's built-in key (v10), which
    // the build before #2077 wrote here.
    expect(vaultFiles(userData)).toEqual([]);
    await quitLeavingNothing(run, userData, [server.member.password]);
    run = await start(userData, bus);
    await expect(signInForm(run.page)).toBeVisible();
    await expect(run.page.getByRole('heading', { name: 'general' })).toHaveCount(0);
  });

  test('a keyring locked at launch can be unlocked and opening Conch again restores the saved sign-in', async () => {
    test.skip(windows, 'a Linux keyring: the protected storage of Windows is open while the person is signed in to Windows');
    test.setTimeout(180_000);
    bus = await startSecretBus({ keyring: 'unlocked' });
    run = await start(userData, bus);
    const first = await addServer(run, server.origin);
    await signIn(first, server.member.name, server.member.password);
    const sealed = vaultFiles(userData);
    expect(sealed).toHaveLength(1);
    await quit(run);
    run = null;

    await bus.lock();
    run = await start(userData, bus);
    const page = run.page;
    await expect(signInForm(page)).toBeVisible();
    await expect(keep(page)).not.toBeChecked();
    await expect(bar(page)).toContainText('Conch couldn’t restore your saved sign-in. Quit Conch, unlock your keyring, and reopen Conch.');
    const quitButton = page.getByRole('button', { name: 'Quit Conch', exact: true });
    await expect(quitButton).toBeVisible();
    await expect(page.getByText('Quit Conch, unlock your keyring, and reopen Conch.', { exact: true })).toBeVisible();
    expect(vaultFiles(userData)).toEqual(sealed);
    const previous = run.app;
    // For debugging a quit that does not finish: what is left of the profile.
    const evidence = (): string => {
      const ps = spawnSync('ps', ['-eo', 'pid,ppid,etimes,stat,args'], { encoding: 'utf8' }).stdout.split('\n').filter((l) => l.includes(userData)).map((l) => l.slice(0, 200));
      const lock = spawnSync('ls', ['-la', userData], { encoding: 'utf8' }).stdout;
      return `quit evidence\nprocesses:\n${ps.join('\n')}\nlisting:\n${lock}\noutput:\n${previous.output().slice(-3000)}`;
    };
    // Conch does not relaunch itself (app.relaunch() starts nothing under a
    // setuid chrome-sandbox): it quits, the person unlocks the keyring and
    // opens Conch again, as this test does.
    void quitButton.click().catch(() => undefined); // The clicked window closes.
    await expect.poll(() => previous.child.exitCode, { timeout: 30_000, message: 'Quit Conch did not end the app' }).toBe(0).catch((error: unknown) => {
      throw new Error(`${String(error)}\n${evidence()}`);
    });
    await run.browser.close().catch(() => undefined);
    run = null;

    await bus.unlock();
    run = await start(userData, bus);
    const restored = run.page;
    await expect(restored.getByRole('heading', { name: 'general' })).toBeVisible();
    await expect(bar(restored)).toContainText(server.member.name);
    await expect(signInForm(restored)).toHaveCount(0);
    await expect(bar(restored)).not.toContainText(/couldn’t restore your saved sign-in|saved sign-in for this server could not be read/);
  });

  test('a save that fails while closed to the tray appears in the menu and on the next show', async () => {
    test.skip(windows, 'D-Bus: the tray’s menu is read there, and the window is closed over X11');
    // The window is closed with an X11 close request (./close-window.py), which
    // Chromium's headless platform has no equivalent of.
    test.skip(process.env['CONCH_SMOKE_HEADLESS'] === '1' || process.env['DISPLAY'] === undefined, 'needs an X display: run under xvfb-run, not CONCH_SMOKE_HEADLESS');
    test.setTimeout(180_000);
    bus = await startSecretBus({ keyring: 'unlocked' });
    const proxy = await holdLogin(server.origin);
    let watcher: Awaited<ReturnType<typeof startTrayWatcher>> | undefined;
    try {
      watcher = await startTrayWatcher(bus);
      run = await start(userData, bus);
      const page = await addServer(run, proxy.origin);
      await expect(keep(page)).toBeChecked();
      await page.getByRole('button', { name: 'Desktop app', exact: true }).click();
      const keepInTray = page.getByRole('radio', { name: 'Keep running in the tray' });
      await keepInTray.click();
      await page.getByRole('button', { name: 'Yes, I can see it' }).click();
      await expect(keepInTray).toBeChecked();
      await expect(page.getByRole('button', { name: 'Yes, I can see it' })).toHaveCount(0);

      // Keep the keyring available and fail only the impending vault write.
      mkdirSync(join(userData, 'vault'), { recursive: true, mode: 0o700 });
      writeFileSync(join(userData, 'vault', 'profiles'), '', { flag: 'wx', mode: 0o600 });
      await page.getByLabel('Name', { exact: true }).fill(server.member.name);
      await fillSecret(page.getByLabel('Password', { exact: true }), server.member.password, 'the password');
      await page.getByRole('button', { name: 'Sign in', exact: true }).click();
      await proxy.login;
      // Close the window as the window manager's close button does, so main's
      // BrowserWindow 'close' handler (and close-to-tray) runs. Page.close or
      // window.close() would destroy the page instead of hiding the window.
      await expect.poll(watcher.menu, { timeout: 30_000 }).toContain('Show Conch');
      expect(closeWindow(run.app.child.pid)).toBeGreaterThan(0);
      await expect.poll(() => shownWindows(run?.app.child.pid)).toBe(0);
      expect(run.app.child.exitCode).toBeNull();

      proxy.release();
      await expect.poll(watcher.menu).toContain('Sign-in could not be saved');
      const second = launch({ userData, env: bus.env });
      try {
        await expect.poll(() => shownWindows(run?.app.child.pid)).toBeGreaterThan(0);
        await expect(bar(page)).toContainText('Conch couldn’t save this sign-in to protected storage');
      } finally {
        await second.stop();
      }
      await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    } finally {
      proxy.stop();
      watcher?.stop();
    }
  });
});

// Issue #3128 (ADR-012 amendment "Operators sign in like members"): on a
// server whose /healthz says operators_as_members, an operator with no
// authenticator signs in with a password and is kept as a member is: the
// member's choice on the password form, sealed in the keyring, and a
// relaunch is signed in with no password and no code asked.
test.describe('operators sign in like members (issue #3128)', () => {
  test.skip(missing !== null && process.env['CI'] === undefined, missing ?? '');

  let server: Disposable;
  let userData: string;
  let bus: SecretBus | null = null;
  let run: Run | null = null;

  test.beforeAll(async () => {
    test.setTimeout(240_000);
    if (missing !== null) throw new Error(`CI must run this spec: ${missing}`);
    server = await startConchd({ totp: true, operatorTotp: 'optional' });
  });

  test.afterAll(async () => {
    await server.stop();
  });

  test.beforeEach(() => {
    userData = privateDir('conch-desktop-persist-');
  });

  test.afterEach(async () => {
    try {
      if (run !== null) await quit(run);
    } finally {
      run = null;
      await bus?.stop();
      bus = null;
      removeDir(userData);
    }
  });

  test('an operator on an optional server signs in with a password, and the relaunch is signed in with no code asked', async () => {
    test.setTimeout(180_000);
    const password = 'the operator passphrase of the members rule';
    bus = await startSecretBus({ keyring: 'unlocked' });
    run = await start(userData, bus);
    let page = await addServer(run, server.origin);

    await openOperatorSection(page);
    await page.getByRole('button', { name: 'Set up an operator account' }).click();
    await fillSecret(page.getByLabel('Setup token'), await server.operatorSetupToken(), 'the setup token');
    await page.getByRole('button', { name: 'Continue', exact: true }).click();
    await fillSecret(page.getByLabel('Choose a password'), password, 'the new password');
    await fillSecret(page.getByLabel('Type it again'), password, 'the confirmation password');
    await page.getByRole('button', { name: 'Set password' }).click();
    await expect(page.getByRole('heading', { name: 'Your authenticator app' })).toBeVisible();
    // Skip ends the setup credential, and with it the window's identity:
    // main opens the window afresh, at the sign-in form.
    void page.getByRole('button', { name: 'Skip' }).click().catch(() => undefined);
    page = await livePage(run.browser, page);
    await expect(signInForm(page)).toBeVisible();

    // The member's choice, on by default, with no operator rule beside it.
    await expect(keep(page)).toBeChecked();
    await expect(staying(page)).toContainText(keptIn);
    await expect(staying(page)).not.toContainText('authenticator');
    await signIn(page, 'smoke-operator', password);
    await expect(page.getByLabel('Code from your authenticator app')).toHaveCount(0);
    await expect(bar(page)).toContainText('smoke-operator');
    await expect(bar(page)).not.toContainText('this window only');
    const sealed = vaultFiles(userData);
    expect(sealed).toHaveLength(1);
    expect(isSealed(readFileSync(sealed[0] ?? '')), 'the saved sign-in is sealed').toBe(true);
    await quitLeavingNothing(run, userData, [password]);
    run = await start(userData, bus);
    page = run.page;
    // Straight into the client: no sign-in form, no password, no code.
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    await expect(bar(page)).toContainText('smoke-operator');
    await expect(signInForm(page)).toHaveCount(0);
    await expect(page.getByLabel('Code from your authenticator app')).toHaveCount(0);
  });
});

// Issue #3128 with #3161's keep rule: on a server that requires an
// operator's authenticator, /healthz does not say operators_as_members, so
// an operator's password is not enough (the code is asked) and the sign-in
// is not kept: the member's choice on the password form, on by default,
// writes nothing for an operator, and a relaunch asks again.
test.describe('operators on a server that requires the authenticator (issue #3128)', () => {
  test.skip(missing !== null && process.env['CI'] === undefined, missing ?? '');

  let server: Disposable;
  let userData: string;
  let bus: SecretBus | null = null;
  let run: Run | null = null;

  test.beforeAll(async () => {
    test.setTimeout(240_000);
    if (missing !== null) throw new Error(`CI must run this spec: ${missing}`);
    server = await startConchd({ totp: true, operatorTotp: 'required' });
  });

  test.afterAll(async () => {
    await server.stop();
  });

  test.beforeEach(() => {
    userData = privateDir('conch-desktop-persist-');
  });

  test.afterEach(async () => {
    try {
      if (run !== null) await quit(run);
    } finally {
      run = null;
      await bus?.stop();
      bus = null;
      removeDir(userData);
    }
  });

  test('an operator needs the code, is signed in for the window only, and the relaunch asks again', async () => {
    test.setTimeout(180_000);
    const password = 'the operator passphrase of the required rule';
    bus = await startSecretBus({ keyring: 'unlocked' });
    run = await start(userData, bus);
    const page = await addServer(run, server.origin);

    await openOperatorSection(page);
    await page.getByRole('button', { name: 'Set up an operator account' }).click();
    await fillSecret(page.getByLabel('Setup token'), await server.operatorSetupToken(), 'the setup token');
    await page.getByRole('button', { name: 'Continue', exact: true }).click();
    await fillSecret(page.getByLabel('Choose a password'), password, 'the new password');
    await fillSecret(page.getByLabel('Type it again'), password, 'the confirmation password');
    await page.getByRole('button', { name: 'Set password' }).click();
    await expect(page.getByRole('heading', { name: 'Your authenticator app' })).toBeVisible();
    await page.getByRole('button', { name: 'Show the key' }).click();
    const key = page.getByLabel('Authenticator key');
    await expect(key).toBeVisible();
    const code = authenticator((await key.locator('dd code').textContent()) ?? '');
    await fillSecret(page.getByLabel('Code the app shows now'), await code(), 'the authenticator code');
    await page.getByRole('button', { name: 'Finish setup' }).click();
    await expect(page.getByRole('heading', { name: 'Setup is complete' })).toBeVisible();
    await page.getByRole('button', { name: 'Go to sign-in' }).click();

    // The member's choice is on by default; for an operator here it keeps
    // nothing.
    await expect(keep(page)).toBeChecked();
    await page.getByLabel('Name', { exact: true }).fill('smoke-operator');
    await fillSecret(page.getByLabel('Password', { exact: true }), password, 'the password');
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    // The password alone is not enough.
    await expect(page.getByRole('heading', { name: 'Sign in: your code' })).toBeVisible();
    await expect(keep(page)).not.toBeChecked();
    await fillSecret(page.getByLabel('Code from your authenticator app'), await code(), 'the authenticator code');
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    await expect(bar(page)).toContainText('This operator sign-in lasts only in this window.');
    expect(vaultFiles(userData)).toEqual([]);
    await quitLeavingNothing(run, userData, [password]);
    run = await start(userData, bus);
    await expect(signInForm(run.page)).toBeVisible();
    await expect(run.page.getByRole('heading', { name: 'general' })).toHaveCount(0);
    expect(vaultFiles(userData)).toEqual([]);
  });
});
