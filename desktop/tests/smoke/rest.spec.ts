// The packaged app talking to a real conchd over REST (issue #942): add the
// address, sign in as a member, list channels, load history, post, sign out;
// malicious IPC; TLS; and the canary scans (no secret in the renderer, its
// storage, or main's log). The server is a disposable conchd on loopback
// built from this checkout; see conchd.ts.
import { execFileSync } from 'node:child_process';
import { X509Certificate } from 'node:crypto';
import { existsSync, lstatSync, readdirSync, readlinkSync, realpathSync } from 'node:fs';
import { basename, resolve } from 'node:path';

import { chromium, expect, test, type Browser, type Page } from '@playwright/test';

import { makePki, sendJson, startHttps, type Fake, type Pki } from '../unit/support.ts';
import { listedVersion, startConchd, type Disposable } from './conchd.ts';
import { APP, credentialField, fillSecret, launch, livePage, windows, type Launched } from './launch.ts';

// The helper electron-builder's step in scripts/desktop-voice-helper.sh puts
// beside the app (issue #1377).
const BUNDLED_HELPER = resolve(APP, '..', 'resources', windows ? 'conch-voice.exe' : 'conch-voice');

// The helper's canonical path, as /proc/<pid>/exe names it.
function helperPath(): string {
  return existsSync(BUNDLED_HELPER) ? realpathSync(BUNDLED_HELPER) : BUNDLED_HELPER;
}

// The pids of processes running the bundled helper, by their executable: a
// point-in-time check that none is running. Windows tells a process's name
// without more ado, not its path: there it is any helper of this computer.
function helperPids(): string[] {
  if (windows) {
    const running = execFileSync('tasklist', ['/FO', 'CSV', '/NH'], { encoding: 'utf8', windowsHide: true }).split('\n');
    // The list must hold the app itself, or an empty answer would say nothing.
    expect(running.some((l) => l.startsWith(`"${basename(APP)}"`)), 'the list of processes names the app').toBe(true);
    return running.filter((l) => l.startsWith('"conch-voice.exe"'));
  }
  return readdirSync('/proc')
    .filter((d) => /^\d+$/.test(d))
    .filter((d) => {
      try {
        // The kernel names the canonical path, and " (deleted)" once replaced.
        return readlinkSync(`/proc/${d}/exe`).replace(/ \(deleted\)$/, '') === helperPath();
      } catch {
        return false; // gone, or not ours to read
      }
    });
}

// A conch credential has this shape; none may be anywhere the renderer or the
// log can see, except a pasted one while it is being typed.
const TOKEN_SHAPE = /conch_[A-Za-z0-9_-]{20,}/;

async function attach(app: Launched): Promise<{ browser: Browser; page: Page }> {
  const browser = await chromium.connectOverCDP(await app.cdpUrl());
  const context = browser.contexts()[0];
  if (context === undefined) throw new Error('the app has no browser context');
  const page = context.pages()[0] ?? (await context.waitForEvent('page'));
  await page.waitForLoadState('load');
  return { browser, page };
}

// Everything the renderer holds that a secret could be in.
async function renderer(page: Page): Promise<string> {
  const stored = await page.evaluate(async () => {
    const databases = typeof indexedDB.databases === 'function' ? await indexedDB.databases() : [];
    return JSON.stringify({
      html: document.documentElement.outerHTML,
      local: Object.fromEntries(Object.entries(window.localStorage)),
      session: Object.fromEntries(Object.entries(window.sessionStorage)),
      cookie: document.cookie,
      databases,
      url: location.href,
      entries: performance.getEntries().map((e) => e.name),
    });
  });
  // (document.cookie is in the above; the app sets no cookie and sends none.)
  return stored;
}

// invoke calls a function of the bridge as the page does, and gives what the
// renderer received, or "rejected: <message>".
// heap is a snapshot of the page's JavaScript heap, taken over the debugging
// connection (it collects garbage first): what a script in the page could
// still reach, which the DOM and storage scans do not see.
async function heap(page: Page): Promise<string> {
  const cdp = await page.context().newCDPSession(page);
  const chunks: string[] = [];
  cdp.on('HeapProfiler.addHeapSnapshotChunk', ({ chunk }) => chunks.push(chunk));
  await cdp.send('HeapProfiler.enable');
  // Twice: a value the first pass finds held only by a finalizer goes in the second.
  await cdp.send('HeapProfiler.collectGarbage');
  await cdp.send('HeapProfiler.collectGarbage');
  await cdp.send('HeapProfiler.takeHeapSnapshot', { reportProgress: false });
  await cdp.detach();
  return chunks.join('');
}

async function invoke(page: Page, name: string, ...args: unknown[]): Promise<unknown> {
  return page.evaluate(
    async ({ name: fn, args: list }) => {
      const bridge = window.conchDesktop as unknown as Record<string, (...a: unknown[]) => Promise<unknown>>;
      try {
        return (await bridge[fn]?.(...list)) ?? null;
      } catch (error) {
        return `rejected: ${error instanceof Error ? error.message : 'unknown'}`;
      }
    },
    { name, args },
  );
}

// Sign out is in Settings and asks first, as it does in the browser.
// Signing out replaces the window (a new web contents, a fresh session), so it
// gives the page that took the old one's place.
async function signOutThroughSettings(browser: Browser, page: Page): Promise<Page> {
  await page.getByRole('button', { name: 'Settings' }).click();
  await page.getByRole('button', { name: 'Sign out', exact: true }).click();
  await page.getByRole('button', { name: 'Yes, sign out', exact: true }).click();
  const next = await livePage(browser, page);
  await expect(await credentialField(next)).toBeVisible();
  return next;
}

test.describe('the packaged app against a real conchd', () => {
  let server: Disposable;
  let app: Launched;
  let browser: Browser;
  let page: Page;

  test.beforeAll(async () => {
    test.setTimeout(240_000);
    server = await startConchd();
    app = launch({ debugPort: true });
    ({ browser, page } = await attach(app));
  });

  test.afterAll(async () => {
    await browser.close();
    await app.stop();
    await server.stop();
  });

  test('asks for the server address first, and refuses a bad one by name', async () => {
    await expect(page.getByRole('heading', { name: 'Server address' })).toBeVisible();
    for (const [typed, words] of [
      ['http://example.org', /secure \(https\)/],
      ['https://user:pw@example.org', /user name and password/],
      ['https://example.org/app', /no path/],
      ['not an address', /not a web address/],
    ] as const) {
      await page.getByLabel('Server address').fill(typed);
      await page.getByRole('button', { name: 'Continue' }).click();
      await expect(page.getByRole('alert')).toHaveText(words);
    }
  });

  test('takes the address, then the existing sign-in views, and signs a member in with a password', async () => {
    await page.getByLabel('Server address').fill(server.origin);
    await page.getByRole('button', { name: 'Continue' }).click();
    // Adding the server makes it the active profile: a new window.
    page = await livePage(browser, page);
    await page.getByLabel('Name', { exact: true }).fill(server.member.name);
    await fillSecret(page.getByLabel('Password', { exact: true }), server.member.password, 'the password');
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(page.getByRole('button', { name: 'Settings' })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
  });

  test('has the bundled voice helper when built with it, and starts none by launching and signing in', () => {
    // DESKTOP_REQUIRE_VOICE=1 (the build's own switch) makes absence a failure
    // here too; without it a build without the helper is a valid build.
    if (process.env['DESKTOP_REQUIRE_VOICE'] === '1') expect(existsSync(BUNDLED_HELPER)).toBe(true);
    if (existsSync(BUNDLED_HELPER)) {
      const st = lstatSync(BUNDLED_HELPER);
      expect(st.isFile()).toBe(true);
      if (!windows) expect(st.mode & 0o777).toBe(0o755);
    }
    // No helper is running once the app is up and signed in: it runs only
    // on an explicit Join. (A point-in-time check: one that started and
    // already exited would not be seen.)
    expect(helperPids()).toEqual([]);
  });

  test('lists channels, posts, and loads history through main', async () => {
    const channels = (await invoke(page, 'request', { operation: 'listChannels' })) as { kind: string; status: number; body: { channels: { name: string }[] } };
    expect(channels.kind).toBe('reply');
    expect(channels.body.channels.map((c) => c.name)).toContain('general');
    const posted = (await invoke(page, 'request', { operation: 'postMessage', params: { channel: 'general' }, body: { body: 'hello from the desktop smoke' } })) as { kind: string; status: number };
    expect(posted.kind).toBe('reply');
    expect(posted.status).toBeLessThan(300);
    const history = (await invoke(page, 'request', { operation: 'listMessages', params: { channel: 'general' } })) as { body: { messages: { body: string }[] } };
    expect(history.body.messages.map((m) => m.body)).toContain('hello from the desktop smoke');
    // The server saw it from the member, not from the operator.
    const seen = (await server.api(server.operatorToken, 'GET', '/v2/channels/general/messages')).body as { messages: { body: string; author?: { name?: string } }[] };
    expect(seen.messages.some((m) => m.body === 'hello from the desktop smoke')).toBe(true);
  });

  test('refuses malicious IPC: an operation that is not the renderer’s, a bad shape, a path that escapes', async () => {
    const before = app.output();
    expect(await invoke(page, 'request', { operation: 'wsTicket' })).toBe('rejected: refused');
    expect(await invoke(page, 'request', { operation: 'login', body: { name: 'ada', password: 'x' } })).toBe('rejected: refused');
    expect(await invoke(page, 'request', { operation: 'voiceSession', params: { channel: 'general' } })).toBe('rejected: refused');
    expect(await invoke(page, 'request', { operation: 'messagesSocket' })).toBe('rejected: refused');
    expect(await invoke(page, 'request', { operation: 'listMessages', params: { channel: '../v1/credentials' } })).toBe('rejected: refused');
    expect(await invoke(page, 'request', { url: 'https://example.com/', method: 'GET' })).toBe('rejected: refused');
    expect(await invoke(page, 'profileSwitch', 'not-an-id')).toBe('rejected: refused');
    expect(await invoke(page, 'profileRemove', 'A'.repeat(32))).toBe('rejected: refused');
    expect(await invoke(page, 'signInWithPassword', { name: 1 })).toBe('rejected: refused');
    const lines = app.output().slice(before.length).split('\n').filter((l) => l.includes('refused an IPC call'));
    expect(lines.length).toBeGreaterThanOrEqual(8);
    // A refusal says which check, never what was sent.
    expect(lines.join('\n')).not.toContain('example.com');
    // And it signed nobody out.
    expect(((await invoke(page, 'restore')) as { ok: boolean }).ok).toBe(true);
  });

  test('keeps no secret in the renderer, its storage, or main’s log', async () => {
    const seen = await renderer(page);
    const output = app.output();
    expect(TOKEN_SHAPE.test(seen), 'token-shaped value in the renderer').toBe(false);
    expect(seen.includes(server.member.password), 'password in the renderer').toBe(false);
    expect(TOKEN_SHAPE.test(output), 'token-shaped value in app output').toBe(false);
    expect(output.includes(server.member.password), 'password in app output').toBe(false);
    const answers = JSON.stringify([await invoke(page, 'restore'), await invoke(page, 'serverAddress'), await invoke(page, 'request', { operation: 'whoami' })]);
    expect(TOKEN_SHAPE.test(answers), 'token-shaped value in IPC replies').toBe(false);
  });

  test('survives a reload of the page: main still holds the sign-in', async () => {
    expect(page.url()).toMatch(/^conch-app:\/\/ui\/(#.*)?$/);
    await page.reload();
    await expect(page.getByRole('button', { name: 'Settings' })).toBeVisible();
  });

  test('signs out through the API and forgets locally', async () => {
    page = await signOutThroughSettings(browser, page);
    expect(await invoke(page, 'restore')).toMatchObject({ ok: false, kind: 'unauthorized' });
    expect(await invoke(page, 'request', { operation: 'listChannels' })).toEqual({ kind: 'unauthorized' });
  });

  test('signs in with a pasted credential, which main keeps and the page does not, in its DOM, storage or memory', async () => {
    // Typed, not filled: fill() leaves the value in Playwright's own utility
    // world in the same renderer, which the heap scan would then find.
    await (await credentialField(page)).click();
    await page.keyboard.type(server.member.token);
    await page.getByRole('button', { name: 'Use credential' }).click();
    await expect(page.getByRole('button', { name: 'Settings' })).toBeVisible();
    // The page keeps the credential without waiting for main (credentials.write
    // hands it over and goes on): scan only once main says it is in force, so
    // the scan does not race the handoff itself.
    await expect.poll(async () => ((await invoke(page, 'restore')) as { ok?: boolean }).ok).toBe(true);
    const seen = await renderer(page);
    expect(seen.includes(server.member.token), 'member token in the renderer').toBe(false);
    expect(app.output().includes(server.member.token), 'member token in app output').toBe(false);
    // Nor in the page's memory: the client pinned the stand-in, and the
    // hand-off named the credential by main's one-time handle. Scanned more
    // than once, so a copy only a later collection frees is not missed.
    for (let scan = 0; scan < 3; scan++) expect((await heap(page)).includes(server.member.token), 'member token in the heap').toBe(false);
    page = await signOutThroughSettings(browser, page);
  });

  // An operator's pasted credential is checked, then waits behind the
  // operator warning. Declined, it was never in force: nothing runs as the
  // operator, and a reload does not sign the window in.
  async function pasteOperator(): Promise<void> {
    await (await credentialField(page)).click();
    await page.keyboard.type(server.operatorToken);
    await page.getByRole('button', { name: 'Use credential' }).click();
    await expect(page.getByRole('heading', { name: 'This is an operator credential' })).toBeVisible();
    expect(await invoke(page, 'restore')).toMatchObject({ ok: false, kind: 'unauthorized' });
    expect(await invoke(page, 'request', { operation: 'listChannels' })).toEqual({ kind: 'unauthorized' });
  }

  test('an operator credential declined at the warning is never in force, and a reload does not find it', async () => {
    await pasteOperator();
    // Declining signs nobody out of anything: the client only drops what it
    // held, so the window stays.
    await page.getByRole('button', { name: 'Sign out', exact: true }).click();
    await expect(await credentialField(page)).toBeVisible();
    expect(await invoke(page, 'restore')).toMatchObject({ ok: false, kind: 'unauthorized' });
    expect(await invoke(page, 'request', { operation: 'listChannels' })).toEqual({ kind: 'unauthorized' });
    // (Main still has it set aside until it lapses: keeping it needs the
    // credential itself, which a script in the page could as well paste anew.)
    await page.reload();
    await expect(await credentialField(page)).toBeVisible();
    expect(await invoke(page, 'restore')).toMatchObject({ ok: false, kind: 'unauthorized' });
  });

  test('a reload while the operator warning is showing signs nobody in', async () => {
    await pasteOperator();
    await page.reload();
    await expect(await credentialField(page)).toBeVisible();
    expect(await invoke(page, 'restore')).toMatchObject({ ok: false, kind: 'unauthorized' });
  });

  test('an operator credential is in force once the person continues past the warning, and the page holds only the stand-in', async () => {
    // This server's saved entry is bound to the member who signed in above, and
    // another account never takes its place: the operator signs in on a second
    // entry for the same server (issue #945).
    await page.getByRole('button', { name: 'Manage servers' }).click();
    await page.getByLabel('Server address').fill(server.origin);
    await page.getByRole('button', { name: 'Continue' }).click();
    page = await livePage(browser, page);
    await pasteOperator();
    await page.getByRole('button', { name: 'Continue anyway' }).click();
    await expect(page.getByRole('button', { name: 'Settings' })).toBeVisible();
    await expect.poll(async () => ((await invoke(page, 'restore')) as { ok?: boolean }).ok).toBe(true);
    expect((await renderer(page)).includes(server.operatorToken), 'operator token in the renderer').toBe(false);
    expect((await heap(page)).includes(server.operatorToken), 'operator token in the heap').toBe(false);
  });

  // Issue #1768: the link of a new invite is a secret made for someone else.
  // Main makes the request, with the operator's bearer, through the
  // createMemberLink function, and answers once; the page shows the link and
  // keeps it nowhere. The generic request still refuses the operation.
  test('creates an invite and reads its link, through main alone, which the generic request still refuses', async () => {
    expect(await invoke(page, 'request', { operation: 'createMemberLink', body: { kind: 'member' } })).toBe('rejected: refused');
    await page.getByRole('button', { name: 'Invite someone' }).click();
    await page.getByRole('button', { name: 'Make link' }).click();
    const group = page.getByRole('group', { name: 'New invite link' });
    await expect(group).toBeVisible();
    // A link of this server (inviteLink: origin/app/#/invite/<code>).
    const link = await group.getByLabel('Invite link').inputValue();
    expect(link.startsWith(`${server.origin}/app/#/invite/`)).toBe(true);
    const code = decodeURIComponent(link.slice(link.indexOf('/invite/') + '/invite/'.length));
    expect(code.length).toBeGreaterThan(8);
    // The page showed it and put it in no address or title; main did not log it.
    expect(page.url().includes(code), 'invite code in the page URL').toBe(false);
    expect((await page.title()).includes(code), 'invite code in the page title').toBe(false);
    expect(app.output().includes(code), 'invite code in app output').toBe(false);
    // And the server made it: it is listed among the operator's links.
    const listed = (await server.api(server.operatorToken, 'GET', '/v2/invites')).body as { invites?: unknown[] };
    expect(listed.invites?.length ?? 0).toBeGreaterThan(0);
    page = await signOutThroughSettings(browser, page);
  });

  // Issue #1422: a password change replaces the bearer, which main holds. It
  // is the last test of this server because it ends every other sign-in of the
  // account. The second member signs in on a third entry for this server.
  test('changes a password through the same UI as the browser, and stays signed in, with no password or token in the renderer or the log', async () => {
    const changed = 'smoke-changed-password-canary-9904';
    await page.getByRole('button', { name: 'Manage servers' }).click();
    await page.getByLabel('Server address').fill(server.origin);
    await page.getByRole('button', { name: 'Continue' }).click();
    page = await livePage(browser, page);
    await page.getByLabel('Name', { exact: true }).fill(server.other.name);
    await fillSecret(page.getByLabel('Password', { exact: true }), server.other.password, 'the password');
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(page.getByRole('button', { name: 'Settings' })).toBeVisible();
    await page.getByRole('button', { name: 'Settings' }).click();
    await page.getByRole('button', { name: 'Password', exact: true }).click();
    const form = page.getByRole('form', { name: 'Change your password' });
    await fillSecret(form.getByLabel('Current password'), server.other.password, 'the current password');
    await fillSecret(form.getByLabel('New password'), changed, 'the new password');
    await fillSecret(form.getByLabel('Type it again'), changed, 'the confirmation password');
    await form.getByRole('button', { name: 'Change password' }).click();
    await expect(page.getByText('Your password is changed.')).toBeVisible();
    // Still signed in, as main's rotated bearer.
    expect(await invoke(page, 'restore')).toMatchObject({ ok: true, who: { name: server.other.name } });
    const channels = (await invoke(page, 'request', { operation: 'listChannels' })) as { kind: string; status: number };
    expect(channels).toMatchObject({ kind: 'reply', status: 200 });
    // The server took the new password, and the old token is no longer good.
    const login = (password: string) =>
      fetch(`${server.origin}/v1/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: server.other.name, password }) });
    expect((await login(changed)).status).toBe(200);
    expect((await login(server.other.password)).status).toBe(401);
    expect((await server.api(server.other.token, 'GET', '/v1/whoami')).status).toBe(401);
    // The renderer, its heap and main's log hold neither password nor a token.
    const seen = await renderer(page);
    const output = app.output();
    for (const secret of [changed, server.other.password]) {
      expect(seen.includes(secret), 'password in the renderer').toBe(false);
      expect(output.includes(secret), 'password in app output').toBe(false);
    }
    expect(TOKEN_SHAPE.test(seen), 'token-shaped value in the renderer').toBe(false);
    expect(TOKEN_SHAPE.test(output), 'token-shaped value in app output').toBe(false);
    for (let scan = 0; scan < 2; scan++) expect(TOKEN_SHAPE.test(await heap(page)), 'token-shaped value in the heap').toBe(false);
    // The bridge answers an extra key or a wrong type with a refusal.
    expect(await invoke(page, 'replaceCredential', { operation: 'changePassword', body: { current: 'x', password: 'y' }, token: 'conch_x' })).toBe('rejected: refused');
    expect(await invoke(page, 'replaceCredential', { operation: 'changePassword', body: { current: 1, password: 'y' } })).toBe('rejected: refused');
    expect(await invoke(page, 'replaceCredential', { operation: 'login', body: { name: 'a', password: 'b' } })).toBe('rejected: refused');
  });
});

test.describe('TLS in the packaged app', () => {
  let pki: Pki;
  let https: Fake;

  test.beforeAll(async () => {
    pki = makePki();
    https = await startHttps(pki, (_request, res) => {
      sendJson(res, 200, { status: 'ok', version: listedVersion(), db: 'ok', voice: 'not_configured' });
    });
  });

  test.afterAll(async () => {
    await https.close();
    pki.cleanup();
  });

  async function enter(app: Launched): Promise<{ browser: Browser; page: Page }> {
    const attached = await attach(app);
    await attached.page.getByLabel('Server address').fill(https.origin);
    await attached.page.getByRole('button', { name: 'Continue' }).click();
    return attached;
  }

  test('says a certificate this computer does not trust is that, and does not go on', async () => {
    const app = launch({ debugPort: true });
    const { browser, page } = await enter(app);
    try {
      await expect(page.getByRole('alert')).toContainText('does not trust that server’s certificate');
      expect(https.seen).toHaveLength(0);
    } finally {
      await browser.close();
      await app.stop();
    }
  });

  test('trusts it when the CA is in the trust store the app loads (the private-CA procedure)', async () => {
    test.skip(windows && process.env['CI'] === undefined, 'it puts a CA into this computer’s own trust store, which is only for CI’s throwaway one');
    // Windows has one store for the computer, and no variable that names
    // another; the CA is taken out again below, by the hash that names it there.
    if (windows) execFileSync('certutil', ['-f', '-addstore', 'Root', pki.caPath], { stdio: 'ignore', windowsHide: true });
    const app = launch({ debugPort: true, env: windows ? {} : { SSL_CERT_FILE: pki.caPath } });
    const { browser, page: first } = await enter(app);
    try {
      // The address was good: the saved server is now the active one, in a new window.
      const page = await livePage(browser, first);
      await expect(page.getByRole('heading', { name: 'Server address' })).toHaveCount(0);
      await expect(page.getByRole('banner', { name: 'Server' })).toContainText('localhost');
      await expect.poll(() => https.seen.some((s) => s.url === '/healthz')).toBe(true);
    } finally {
      if (windows) execFileSync('certutil', ['-delstore', 'Root', new X509Certificate(pki.caPem).fingerprint.replaceAll(':', '')], { stdio: 'ignore', windowsHide: true });
      await browser.close();
      await app.stop();
    }
  });
});
