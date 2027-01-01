// Saved server profiles in the packaged app (issue #945), against two
// disposable conchd with two accounts (same machine, separate principals):
// add both, switch, fence a delayed response and a delayed frame of the server
// that was left, remove (with the removed server's answers held, so that the
// removal ends after the server list has read the profiles: issue #2467),
// a removal of the active server that fails and says so in the list it
// opened (issue #3444), restart with session-only storage and look for the
// token on disk, and one instance per data root.
//
// Storage is forced session-only with --password-store=basic (Chromium's
// hardcoded-key backend, which the app classifies as not protected), so the run
// does not depend on a keyring. The protected restart is the unit tests' (a
// fake vault); a real keyring is not something a CI machine has.
// Windows has no such backend: its storage (DPAPI) is protected, and the tests
// of session-only storage are skipped there. persistence.spec.ts has the kept
// sign-in.
import { chmodSync, existsSync, mkdirSync, readdirSync, readFileSync, rmSync, statSync } from 'node:fs';
import { join } from 'node:path';

import { chromium, expect, test, type Browser, type Page } from '@playwright/test';

import { startConchd, type Disposable } from './conchd.ts';
import { readEveryFile } from './files.ts';
import { credentialField, fillSecret, launch, livePage, privateDir, removeDir, windows, type Launched } from './launch.ts';
import { delayProxy, type DelayProxy } from './proxy.ts';

const SESSION_ONLY = ['--password-store=basic'] as const;

const bar = (page: Page) => page.getByRole('banner', { name: 'Server' });
const messages = (page: Page) => page.getByRole('log', { name: 'Messages' });

async function signIn(page: Page, name: string, password: string): Promise<void> {
  await page.getByLabel('Name', { exact: true }).fill(name);
  await fillSecret(page.getByLabel('Password', { exact: true }), password, 'the password');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
}

// A click that makes main replace the window: the page it was made on closes
// under the click, which Playwright reports as an error, so the click is not
// awaited and the page that takes the old one's place is.
function swap(browser: Browser, from: Page, click: () => Promise<unknown>): Promise<Page> {
  void click().catch(() => undefined);
  return livePage(browser, from);
}

async function attach(app: Launched): Promise<{ browser: Browser; page: Page }> {
  const browser = await chromium.connectOverCDP(await app.cdpUrl());
  const page = await livePage(browser);
  return { browser, page };
}

test.describe('saved server profiles', () => {
  let a: Disposable;
  let b: Disposable;
  let proxyA: DelayProxy;
  let proxyB: DelayProxy;
  let userData: string;
  let app: Launched;
  let browser: Browser;
  let page: Page;
  let hostA: string;
  let hostB: string;

  test.beforeAll(async () => {
    test.setTimeout(300_000);
    a = await startConchd();
    b = await startConchd();
    proxyA = await delayProxy(Number(new URL(a.origin).port));
    hostA = new URL(proxyA.origin).host;
    proxyB = await delayProxy(Number(new URL(b.origin).port));
    hostB = new URL(proxyB.origin).host;
    userData = privateDir('conch-desktop-profiles-');
    app = launch({ debugPort: true, userData, args: SESSION_ONLY });
    ({ browser, page } = await attach(app));
  });

  test.afterAll(async () => {
    await browser.close();
    await app.stop();
    await proxyA.stop();
    await proxyB.stop();
    await a.stop();
    await b.stop();
    removeDir(userData);
  });

  test('the data root is 0700, and says why sign-ins will not last when storage is session-only', async () => {
    test.skip(windows, 'Linux paths: a file mode, and a session-only storage; on Windows the profile folder’s own access list keeps the root private');
    await expect(page.getByRole('status', { name: 'Sign-in storage' })).toContainText('protects nothing');
    expect(statSync(userData).mode & 0o777).toBe(0o700);
  });

  test('adds the first server, and signs in with a credential the canary scan knows', async () => {
    await page.getByLabel('Server address').fill(proxyA.origin);
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Continue' }).click());
    await expect(bar(page)).toContainText(hostA);
    await fillSecret(await credentialField(page), a.member.token, 'the credential');
    await page.getByRole('button', { name: 'Use credential' }).click();
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    // The strip shows the account once the sign-in has bound the profile.
    await expect(bar(page)).toContainText(a.member.name);
    if (!windows) await expect(bar(page)).toContainText('until the app closes');
  });

  test('adds the second server, as another account, and the list shows both with their accounts', async () => {
    await page.getByRole('button', { name: 'Manage servers' }).click();
    await page.getByLabel('Server address').fill(proxyB.origin);
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Continue' }).click());
    await expect(bar(page)).toContainText(hostB);
    await expect(bar(page)).toContainText('not signed in yet');
    await signIn(page, b.other.name, b.other.password);
    await expect(bar(page)).toContainText(b.other.name);
    await page.getByRole('button', { name: 'Manage servers' }).click();
    const list = page.getByRole('region', { name: 'Servers' });
    await expect(list).toContainText(hostA);
    await expect(list).toContainText(a.member.name);
    await expect(list).toContainText(hostB);
    await expect(list).toContainText(b.other.name);
  });

  test('profiles.json holds no secret, and is 0600', () => {
    const file = join(userData, 'profiles.json');
    // Windows has no such modes: the profile folder's own access list counts.
    if (!windows) expect((statSync(file).mode & 0o777) === 0o600, 'profiles.json mode is 0600').toBe(true);
    const text = readFileSync(file, 'utf8');
    expect(text.includes(a.member.token), 'member token present in profiles.json').toBe(false);
    expect(text.includes(b.other.password), 'other account password present in profiles.json').toBe(false);
    let profiles: unknown;
    try {
      profiles = (JSON.parse(text) as { profiles?: unknown } | null)?.profiles;
    } catch {
      throw new Error('profiles.json contains invalid JSON');
    }
    expect(Array.isArray(profiles) && profiles.length === 2, 'profiles.json contains two profiles').toBe(true);
  });

  test('switching replaces the window; the first server’s sign-in is still there, from main’s memory', async () => {
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Switch to ' + hostA }).click());
    await expect(bar(page)).toContainText(hostA);
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    await expect(bar(page)).toContainText(a.member.name);
  });

  test('another account on a bound server is refused, not swapped in', async () => {
    // Sign out of A, then try to sign in as the other account of A's server.
    await page.getByRole('button', { name: 'Settings' }).click();
    await page.getByRole('button', { name: 'Sign out', exact: true }).click();
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Yes, sign out', exact: true }).click());
    await expect(bar(page)).toContainText(hostA);
    await expect(bar(page)).toContainText(a.member.name);
    await signInRefused(page);
    // Back to the first account. (Signing out revoked the credential pasted
    // earlier, so it signs in with its password.)
    await signIn(page, a.member.name, a.member.password);
  });

  async function signInRefused(p: Page): Promise<void> {
    await p.getByLabel('Name', { exact: true }).fill(a.other.name);
    await fillSecret(p.getByLabel('Password', { exact: true }), a.other.password, 'the password');
    await p.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(bar(p)).toContainText('different account');
  }

  test('a delayed response and a delayed frame from the first server never reach the second', async () => {
    await expect(page.getByRole('status', { name: 'Status' })).toContainText('Connected');
    await page.evaluate(() => {
      window.localStorage.setItem('draft:general', 'A-secret-draft');
    });
    // A credential that works: the one pasted at the start was revoked by the
    // sign-out above, so the member signs in again over the API.
    const login = await fetch(`${a.origin}/v1/login`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: a.member.name, password: a.member.password }),
    });
    const fresh = ((await login.json()) as { token?: string }).token ?? '';
    expect(login.status).toBe(200);
    expect(fresh).not.toBe('');
    proxyA.hold();
    const before = proxyA.heldBytes();
    // Things only A knows, posted straight to A: the frame is held on its way
    // to the app, and so is the answer to the request the page makes now.
    const made = await a.api(a.operatorToken, 'POST', '/v0/channels', { name: 'a-only-channel' });
    expect(made.status).toBeLessThan(300);
    const posted = await a.api(fresh, 'POST', '/v2/channels/general/messages', { body: 'A-late-frame' });
    expect(posted.status).toBeLessThan(300);
    void page.evaluate(() => void window.conchDesktop?.request({ operation: 'listChannels' }));
    // The proxy has the frame (and the answer) in hand before the switch.
    await expect.poll(() => proxyA.heldBytes()).toBeGreaterThan(before);
    await expect.poll(() => proxyA.heldText()).toContain('A-late-frame');
    await page.getByRole('button', { name: 'Manage servers' }).click();
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Switch to ' + hostB }).click());
    await expect(bar(page)).toContainText(hostB);
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    // What A had been holding back now arrives, on connections main has closed.
    proxyA.release();
    await new Promise((r) => setTimeout(r, 2_000));
    const body = await page.evaluate(() => document.body.innerText);
    expect(body).not.toContain('A-late-frame');
    expect(body).not.toContain('a-only-channel');
    await expect(messages(page).getByText('A-late-frame')).toHaveCount(0);
    // A's drafts and preferences are not in B's page.
    expect(await page.evaluate(() => [window.localStorage.length, window.localStorage.getItem('draft:general')])).toEqual([0, null]);
    expect(app.output().includes('A-late-frame'), 'app output names the late frame').toBe(false);
  });

  test('removing a server asks first, then deletes it and its directory; the other is untouched', async () => {
    let ids: { id: string; origin: string }[];
    try {
      ids = (JSON.parse(readFileSync(join(userData, 'profiles.json'), 'utf8')) as { profiles: { id: string; origin: string }[] }).profiles;
    } catch {
      throw new Error('profiles.json contains invalid JSON');
    }
    const bId = ids.find((p) => p.origin === proxyB.origin)?.id ?? '';
    const aId = ids.find((p) => p.origin === proxyA.origin)?.id ?? '';
    expect(/^[0-9a-f]{32}$/.test(bId), 'second profile has a 32-hex ID').toBe(true);
    expect(existsSync(join(userData, 'profiles', bId))).toBe(true);
    await page.getByRole('button', { name: 'Manage servers' }).click();
    await page.getByRole('button', { name: `Remove ${hostB}…` }).click();
    await expect(page.getByRole('alertdialog')).toContainText('deletes its saved sign-in');
    expect(existsSync(join(userData, 'profiles', bId))).toBe(true);
    // B was the active server: removing it ends it, and the list is shown.
    // B's answers are held, so the removal waits out its revocation bound
    // (6 s) before it deletes the profile: the list is up, and has read the
    // profiles with B still in them, well before that (issue #2467).
    proxyB.hold();
    page = await swap(browser, page, () => page.getByRole('button', { name: `Remove ${hostB}`, exact: true }).click());
    const list = page.getByRole('region', { name: 'Servers' });
    await expect(list).toContainText(hostB);
    expect(readFileSync(join(userData, 'profiles.json'), 'utf8').includes(bId), 'the removal ended before the list was shown').toBe(true);
    // The list follows the removal once it ends, without a reload: the bound,
    // the vault delete, and one refresh of the list.
    await expect(list).not.toContainText(hostB, { timeout: 30_000 });
    await expect(list).toContainText(hostA);
    proxyB.release();
    expect(existsSync(join(userData, 'profiles', bId))).toBe(false);
    expect(existsSync(join(userData, 'profiles', aId))).toBe(true);
    expect(readFileSync(join(userData, 'profiles.json'), 'utf8').includes(bId), 'removed profile ID present in profiles.json').toBe(false);
  });

  // Issue #3444: removing the active server opens the list before the removal
  // ends, so when the removal then fails, the list it opened says so. The
  // vault delete is made to fail by giving the profile's vault directory a
  // mode others can write: the vault refuses to delete under it. Whether
  // the list lands before the failure (main's word then makes it ask again)
  // or after (its first read has it), it says so.
  test('a removal of the active server that fails says so in the list it opened, and a retry removes it', async () => {
    test.skip(windows, 'Linux paths: the failure is made with a mode that others can write, which Windows does not have');
    // The removal above left the window on the server list.
    await page.getByLabel('Server address').fill(proxyB.origin);
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Continue' }).click());
    await expect(bar(page)).toContainText(hostB);
    await signIn(page, b.other.name, b.other.password);
    await expect(bar(page)).toContainText(b.other.name);
    let ids: { id: string; origin: string }[];
    try {
      ids = (JSON.parse(readFileSync(join(userData, 'profiles.json'), 'utf8')) as { profiles: { id: string; origin: string }[] }).profiles;
    } catch {
      throw new Error('profiles.json contains invalid JSON');
    }
    const bId = ids.find((p) => p.origin === proxyB.origin)?.id ?? '';
    expect(/^[0-9a-f]{32}$/.test(bId), 'second profile has a 32-hex ID').toBe(true);
    // Session-only storage wrote no vault: one is made for the failure only.
    const vault = join(userData, 'vault');
    expect(existsSync(vault)).toBe(false);
    const entry = join(vault, 'profiles', bId);
    mkdirSync(entry, { recursive: true, mode: 0o700 });
    chmodSync(entry, 0o777);
    try {
      await page.getByRole('button', { name: 'Manage servers' }).click();
      await page.getByRole('button', { name: `Remove ${hostB}…` }).click();
      page = await swap(browser, page, () => page.getByRole('button', { name: `Remove ${hostB}`, exact: true }).click());
      const list = page.getByRole('region', { name: 'Servers' });
      await expect(list.getByRole('alert')).toHaveText(`${hostB} could not be removed. Its saved sign-in could not be deleted; try again.`, { timeout: 30_000 });
      await expect(list).toContainText(hostB);
      await expect(list).toContainText(hostA);
      expect(readFileSync(join(userData, 'profiles.json'), 'utf8').includes(bId), 'the kept profile is still in profiles.json').toBe(true);
    } finally {
      rmSync(vault, { recursive: true, force: true });
    }
    // Tried again, it goes, and so does the line.
    const list = page.getByRole('region', { name: 'Servers' });
    await list.getByRole('button', { name: `Remove ${hostB}…` }).click();
    await list.getByRole('button', { name: `Remove ${hostB}`, exact: true }).click();
    await expect(list).not.toContainText(hostB, { timeout: 30_000 });
    await expect(list.getByRole('alert')).toHaveCount(0);
    await expect(list).toContainText(hostA);
    expect(existsSync(join(userData, 'profiles', bId))).toBe(false);
    expect(readFileSync(join(userData, 'profiles.json'), 'utf8').includes(bId), 'removed profile ID present in profiles.json').toBe(false);
  });

  test('a restart on session-only storage asks to sign in again, says why, and leaves no token bytes under the data root', async () => {
    test.skip(windows, 'a Linux keyring: Windows always has its protected storage, so there is no session-only one');
    await browser.close();
    await app.stop();
    const files = readEveryFile(userData, (file, bytes) => {
      expect(bytes.includes(a.member.token), file).toBe(false);
      expect(bytes.includes(b.other.password), file).toBe(false);
    });
    expect(files.length).toBeGreaterThan(0);
    // Nothing of the vault was written either.
    expect(existsSync(join(userData, 'vault')) ? readdirSync(join(userData, 'vault')) : []).toEqual([]);

    app = launch({ debugPort: true, userData, args: SESSION_ONLY });
    ({ browser, page } = await attach(app));
    await expect(page.getByRole('status', { name: 'Sign-in storage' })).toContainText('You will sign in again next time');
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Switch to ' + hostA }).click());
    await expect(bar(page)).toContainText(hostA);
    await expect(await credentialField(page)).toBeVisible();
    // The reason and the Retry are in the server list.
    await page.getByRole('button', { name: 'Manage servers' }).click();
    await expect(page.getByRole('status', { name: 'Sign-in storage' })).toContainText('You will sign in again next time');
    await page.getByRole('button', { name: 'Retry' }).click();
    await expect(page.getByRole('status', { name: 'Sign-in storage' })).toContainText('protects nothing');
  });
});

test.describe('one instance per data root', () => {
  test('a second launch on the same root exits at once; another root runs on its own; the first keeps its root', async () => {
    test.setTimeout(120_000);
    const root = privateDir('conch-desktop-single-');
    mkdirSync(root, { recursive: true });
    const first = launch({ userData: root, args: SESSION_ONLY });
    let second: Launched | undefined;
    let other: Launched | undefined;
    try {
      await expect.poll(() => first.output(), { timeout: 30_000 }).toContain('conch-desktop: versions');
      second = launch({ userData: root, args: SESSION_ONLY });
      const gone = await second.exited;
      expect(gone.code).toBe(0);
      // The first is still running, and the second wrote nothing under the root.
      expect(first.child.exitCode).toBeNull();
      expect(second.output()).not.toContain('conch-desktop: versions');
      other = launch({ args: SESSION_ONLY });
      await expect.poll(() => other?.output() ?? '', { timeout: 30_000 }).toContain('conch-desktop: versions');
      await new Promise((r) => setTimeout(r, 2_000));
      expect(other.child.exitCode).toBeNull();
      expect(first.child.exitCode).toBeNull();
    } finally {
      await other?.stop();
      await first.stop();
      removeDir(root);
    }
  });

  // A conch:// link (issue #1592) reaches the running app in a second
  // launch's argv, and a cold start in its own. Neither logs it: the output of
  // every process is scanned for the canary code, the origin and the scheme.
  test('takes a conch:// link from a second launch and from a cold start, and logs neither the link nor its code', async () => {
    test.setTimeout(120_000);
    const root = privateDir('conch-desktop-scheme-');
    mkdirSync(root, { recursive: true });
    const link = (code: string): string => `conch://invite?server=${encodeURIComponent('https://chat.canary-host.example')}&code=${code}`;
    const first = launch({ userData: root, args: [...SESSION_ONLY, link('CANARYcold1')] });
    let second: Launched | undefined;
    const hostiles: Launched[] = [];
    try {
      await expect.poll(() => first.output(), { timeout: 30_000 }).toContain('conch-desktop: a conch: invite link arrived');
      second = launch({ userData: root, args: [...SESSION_ONLY, link('CANARYsecond2')] });
      expect((await second.exited).code).toBe(0);
      await expect.poll(() => (first.output().match(/a conch: invite link arrived/g) ?? []).length, { timeout: 30_000 }).toBe(2);
      // A hostile link is refused with its reason alone, and a switch is never read as a link.
      // On Windows Electron itself ends a start that has anything after a URL, so
      // there each link has a start of its own.
      const malformed = 'conch://--inspect';
      const badHost = `conch://invite?server=${encodeURIComponent('http://2130706433')}&code=CANARYhost4`;
      const starts = windows ? [{ links: [malformed], why: 'malformed' }, { links: [badHost], why: 'host' }] : [{ links: [malformed, badHost], why: 'malformed' }];
      for (const { links, why } of starts) {
        const hostile = launch({ args: [...SESSION_ONLY, '--url=' + link('CANARYswitch3'), ...links] });
        hostiles.push(hostile);
        await expect.poll(() => hostile.output(), { timeout: 30_000 }).toContain(`conch-desktop: refused a conch: link (${why})`);
        expect(hostile.output()).not.toContain('a conch: invite link arrived');
      }
      for (const app of [first, second, ...hostiles]) {
        for (const secret of ['CANARY', 'canary-host', 'conch://invite', '2130706433']) expect(app.output().includes(secret), `app output contains ${secret}`).toBe(false);
      }
      expect(first.child.exitCode).toBeNull();
    } finally {
      for (const hostile of hostiles) await hostile.stop();
      await first.stop();
      removeDir(root);
    }
  });
});
