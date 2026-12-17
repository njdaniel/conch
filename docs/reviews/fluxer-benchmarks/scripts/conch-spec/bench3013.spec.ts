// Benchmarks B9 (ten servers) and B10 (keyring outage) for issue #3013, Conch side.
// Runs only inside the disposable bench3013-conch VM, under Xvfb, with the packaged
// desktop app, a private session bus and its own gnome-keyring (./bench-keyring.ts,
// a copy of ./keyring.ts with stop/start added), and a fake notification server on
// that bus (notifyd.py). Ten conchd instances, each with its own data directory on
// 127.0.0.1:8101-8110, one synthetic desktop user and one synthetic poster each.
// Passwords and tokens are random per run and never written out.
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { existsSync, mkdtempSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

import { chromium, expect, test, type Browser, type Page } from '@playwright/test';

import { startSecretBus, type SecretBus } from './bench-keyring.ts';
import { fillSecret, launch, livePage, type Launched } from './launch.ts';

test.use({ actionTimeout: 30_000 });

const N = 10;
const CONCHD = process.env['BENCH_CONCHD'] ?? '/opt/conch/instances/alpha/current/conchd';
const OUT = process.env['BENCH_OUT'] ?? '/home/bench/out';
const NOTIFYD = process.env['BENCH_NOTIFYD'] ?? '/home/bench/notifyd.py';
const result: Record<string, unknown> = { product: 'conch', started_utc: new Date().toISOString() };
const save = (): void => { writeFileSync(join(OUT, process.env['BENCH_RESULT'] ?? 'conch-b9b10.json'), JSON.stringify(result, null, 2)); };

interface Server {
  readonly i: number;
  readonly origin: string;
  readonly host: string;
  readonly user: { name: string; password: string };
  readonly posterToken: string;
  readonly child: ChildProcess;
}

async function api(origin: string, token: string | null, method: string, path: string, body?: unknown) {
  const response = await fetch(`${origin}${path}`, {
    method,
    headers: { ...(token === null ? {} : { Authorization: `Bearer ${token}` }), ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  });
  const text = await response.text();
  return { status: response.status, body: text === '' ? null : (JSON.parse(text) as Record<string, unknown>) };
}

async function startServer(i: number): Promise<Server> {
  const dir = mkdtempSync(`/tmp/bench3013-conchd-${String(i)}-`);
  const data = join(dir, 'data');
  const boot = spawnSync(CONCHD, ['bootstrap-operator', '--data', data, '--name', `operator${String(i)}`, '--server-name', `bench${String(i)}`], { encoding: 'utf8' });
  const operator = boot.stdout.split('\n')[0]?.trim() ?? '';
  const port = 8101 + i;
  const origin = `http://127.0.0.1:${String(port)}`;
  const child = spawn(CONCHD, ['serve', '--data', data, '--listen', `127.0.0.1:${String(port)}`, '--auth', 'required', '--no-web', '--test-relax-invite-limits'], { stdio: 'ignore', env: { PATH: process.env['PATH'] ?? '' } });
  for (let n = 0; ; n++) {
    try { if ((await fetch(`${origin}/healthz`)).ok) break; } catch { /* starting */ }
    if (n > 300) throw new Error(`conchd ${String(i)} did not start`);
    await new Promise((r) => setTimeout(r, 100));
  }
  for (const name of ['general', 'other']) {
    const made = await api(origin, operator, 'POST', '/v0/channels', { name });
    if (made.status >= 300) throw new Error(`channel ${name}: ${String(made.status)}`);
  }
  const invite = await api(origin, operator, 'POST', '/v2/invites', { kind: 'member', landing_channels: ['general', 'other'], max_uses: 5 });
  const code = invite.body?.['code'] as string;
  const enrol = async (name: string, password: string) => {
    const r = await api(origin, null, 'POST', '/v2/invites/redeem', { code, name, password });
    if (r.status >= 300) throw new Error(`enrol ${name}: ${String(r.status)}`);
    return r.body?.['token'] as string;
  };
  const user = { name: `bench${String(i)}`, password: randomBytes(18).toString('base64url') };
  await enrol(user.name, user.password);
  const posterToken = await enrol(`poster${String(i)}`, randomBytes(18).toString('base64url'));
  return { i, origin, host: `127.0.0.1:${String(port)}`, user, posterToken, child };
}

const bar = (page: Page) => page.getByRole('banner', { name: 'Server' });
const signInForm = (page: Page) => page.locator('form#password-sign-in');

function vaultCount(userData: string): number {
  const vault = join(userData, 'vault');
  if (!existsSync(vault)) return 0;
  return readdirSync(vault, { recursive: true, withFileTypes: true }).filter((e) => e.isFile() && e.name !== 'profiles').length;
}

function median(xs: number[]): number { const s = [...xs].sort((a, b) => a - b); return s[Math.floor((s.length - 1) / 2)] ?? NaN; }
function p95(xs: number[]): number { const s = [...xs].sort((a, b) => a - b); return s[Math.min(s.length - 1, Math.ceil(0.95 * s.length) - 1)] ?? NaN; }

test('B9 and B10: ten servers and keyring outage (Conch desktop)', async () => {
  test.setTimeout(3_600_000);
  const servers: Server[] = [];
  for (let i = 0; i < N; i++) servers.push(await startServer(i));
  const bus: SecretBus = await startSecretBus({ keyring: 'unlocked' });
  const notifyLog = join(OUT, 'conch-notify.jsonl');
  writeFileSync(notifyLog, '');
  const notifyd = spawn('python3', ['-I', NOTIFYD, notifyLog], { env: { ...bus.env }, stdio: 'ignore' });
  const userData = mkdtempSync('/tmp/bench3013-conch-desktop-');
  const env = { ...bus.env, DISPLAY: process.env['DISPLAY'] ?? ':99' };
  const retries: number[] = [];
  result['switch_retries'] = retries;
  let app: Launched | null = null;
  let browser: Browser | null = null;
  const start = async (): Promise<{ page: Page; t0: number }> => {
    const t0 = performance.now();
    app = launch({ debugPort: true, userData, env });
    browser = await chromium.connectOverCDP(await app.cdpUrl());
    return { page: await livePage(browser), t0 };
  };
  const quit = async (): Promise<void> => {
    await browser?.close().catch(() => undefined);
    await app?.stop();
    app = null; browser = null;
  };
  const swap = async (from: Page, click: () => Promise<unknown>): Promise<Page> => {
    void click().catch(() => undefined);
    if (browser === null) throw new Error('no browser');
    try {
      return await livePage(browser, from);
    } catch (error) {
      await from.screenshot({ path: join(OUT, `conch-swap-failure-${String(Date.now())}.png`) }).catch(() => undefined);
      throw error;
    }
  };
  // Switch to server s; returns the page and the ms from click to its channel heading and Connected.
  const switchTo = async (page: Page, s: Server): Promise<{ page: Page; ms: number; signedIn: boolean }> => {
    const t = performance.now();
    let p = page;
    if ((await bar(page).innerText().catch(() => '')).includes(s.host)) {
      const already = await page.getByRole('heading', { name: 'general' }).isVisible().catch(() => false);
      return { page, ms: performance.now() - t, signedIn: already };
    }
    const button = page.getByRole('button', { name: 'Switch to ' + s.host }).first();
    if (!(await button.isVisible().catch(() => false))) await page.getByRole('button', { name: 'Manage servers' }).click();
    try {
      p = await swap(page, () => page.getByRole('button', { name: 'Switch to ' + s.host }).first().click());
    } catch {
      // One retry (recorded): the click did not replace the window within 30 s.
      retries.push(s.i);
      if (browser === null) throw new Error('no browser');
      const cur = await livePage(browser);
      if (!(await page.getByRole('button', { name: 'Switch to ' + s.host }).first().isVisible().catch(() => false))) await cur.getByRole('button', { name: 'Manage servers' }).click();
      p = await swap(cur, () => cur.getByRole('button', { name: 'Switch to ' + s.host }).first().click());
    }
    await expect(bar(p)).toContainText(s.host);
    const signedIn = await Promise.race([
      p.getByRole('heading', { name: 'general' }).waitFor({ timeout: 30_000 }).then(() => true),
      signInForm(p).waitFor({ timeout: 30_000 }).then(() => false),
    ]).catch(() => false);
    if (signedIn) await expect(p.getByRole('status', { name: 'Status' })).toContainText('Connected', { timeout: 30_000 });
    return { page: p, ms: performance.now() - t, signedIn };
  };
  // Visit every server and count those restored without a password.
  const restoredAll = async (page: Page, t0: number) => {
    let p = page;
    const per: { server: number; signedIn: boolean; switchMs: number }[] = [];
    for (const s of servers) {
      const r = await switchTo(p, s);
      p = r.page;
      per.push({ server: s.i, signedIn: r.signedIn, switchMs: Math.round(r.ms) });
    }
    return { page: p, restored: per.filter((x) => x.signedIn).length, allMs: Math.round(performance.now() - t0), per };
  };

  try {
    // Setup: add and sign in to all ten, keep sign-in (default with a keyring), notifications on.
    let { page } = await start();
    const tSetup = performance.now();
    for (const s of servers) {
      if (s.i > 0) await page.getByRole('button', { name: 'Manage servers' }).click();
      await page.getByLabel('Server address').fill(s.origin);
      page = await swap(page, () => page.getByRole('button', { name: 'Continue' }).click());
      await expect(page.getByRole('checkbox', { name: 'Keep me signed in on this computer' })).toBeChecked();
      await page.getByLabel('Name', { exact: true }).fill(s.user.name);
      await fillSecret(page.getByLabel('Password', { exact: true }), s.user.password, 'the password');
      await page.getByRole('button', { name: 'Sign in', exact: true }).click();
      await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
      // Mentions only, and desktop notifications on, the same for every server.
      await page.getByRole('button', { name: 'Settings' }).click();
      await page.getByLabel('Message notifications').selectOption('mentions');
      const enable = page.getByRole('button', { name: 'Enable desktop notifications' });
      if (await enable.isVisible().catch(() => false)) await enable.click();
      await page.getByRole('button', { name: 'Close', exact: true }).last().click();
    }
    result['setup_ms'] = Math.round(performance.now() - tSetup);
    result['vault_after_setup'] = vaultCount(userData);

    // BENCH_ONLY_B10=1: setup then B10 only (B10 repetitions 2-5).
    if (process.env['BENCH_ONLY_B10'] !== '1') {
    // B9 restore: restart the app, then visit all ten.
    const restores: unknown[] = [];
    for (let rep = 0; rep < 5; rep++) {
      await quit();
      const s0 = await start();
      const first = performance.now();
      await Promise.race([
        s0.page.getByRole('heading', { name: 'general' }).waitFor({ timeout: 60_000 }),
        signInForm(s0.page).waitFor({ timeout: 60_000 }),
      ]).catch(() => undefined);
      const firstMs = Math.round(first - s0.t0 + (performance.now() - first));
      const r = await restoredAll(s0.page, s0.t0);
      page = r.page;
      restores.push({ rep, first_window_ms: firstMs, restored: r.restored, all_visited_ms: r.allMs, per: r.per });
      result['b9_restore'] = restores;
      save();
    }

    // B9 switch latency: two rounds over the ten.
    const switches: number[] = [];
    for (let round = 0; round < 2; round++) {
      for (const s of servers) {
        const r = await switchTo(page, s);
        page = r.page;
        switches.push(Math.round(r.ms));
      }
    }
    result['b9_switch_ms'] = { samples: switches, median: median(switches), p95: p95(switches) };
    save();

    // B9 notifications: server 0 active with its window hidden (unmapped under Xvfb),
    // then one mention on the active server (control) and one on each inactive server.
    const r0 = await switchTo(page, servers[0] as Server);
    page = r0.page;
    const pid = (app as Launched | null)?.child.pid ?? 0;
    const unmap = spawnSync('sh', ['-c', `for w in $(xdotool search --pid ${String(pid)} 2>/dev/null); do xdotool windowunmap $w; done; echo ok`], { env: { ...process.env, DISPLAY: env.DISPLAY }, encoding: 'utf8' });
    result['b9_unmap'] = unmap.stdout.trim();
    await new Promise((r) => setTimeout(r, 2_000));
    result['b9_visibility_after_unmap'] = await page.evaluate(() => document.visibilityState);
    const nonce = randomBytes(4).toString('hex');
    const tag = (i: number) => `m${String(i)}x${nonce}`;
    const posted: Record<number, number> = {};
    for (const s of servers) {
      const r = await api(s.origin, s.posterToken, 'POST', '/v2/channels/other/messages', { body: `@${s.user.name} ${tag(s.i)}` });
      posted[s.i] = r.status;
    }
    await new Promise((r) => setTimeout(r, 30_000));
    const notes = readFileSync(notifyLog, 'utf8').split('\n').filter((l) => l !== '').map((l) => JSON.parse(l) as { summary: string; body: string });
    const perServer = servers.map((s) => ({
      server: s.i, active: s.i === 0, post_status: posted[s.i],
      notifications: notes.filter((n) => n.body.includes(tag(s.i)) || n.summary.includes(tag(s.i))).length,
    }));
    const connections = spawnSync('sh', ['-c', `ss -tnp 2>/dev/null | grep -E '127.0.0.1:81(0[1-9]|10) ' | grep -c conch-desktop || true`], { encoding: 'utf8' }).stdout.trim();
    result['b9_notifications'] = { per_server: perServer, total_notify_calls: notes.length, open_tcp_to_bench_ports: connections };
    save();

    // B9 leak check: each server's other channel shows only its own tag.
    spawnSync('sh', ['-c', `for w in $(xdotool search --pid ${String(pid)} 2>/dev/null); do xdotool windowmap $w; done`], { env: { ...process.env, DISPLAY: env.DISPLAY } });
    const leaks: unknown[] = [];
    for (const s of servers) {
      const r = await switchTo(page, s);
      page = r.page;
      await page.getByRole('link', { name: 'other' }).first().click().catch(async () => page.getByRole('button', { name: /other/ }).first().click());
      await expect(page.getByRole('heading', { name: 'other' })).toBeVisible();
      const text = await page.evaluate(() => document.body.innerText);
      const foreign = servers.filter((o) => o.i !== s.i && text.includes(tag(o.i))).map((o) => o.i);
      leaks.push({ server: s.i, own_tag_shown: text.includes(tag(s.i)), foreign_tags: foreign });
    }
    result['b9_leak'] = leaks;
    save();

    }
    // B10: keyring outage. Each scenario ends with a relaunch on a healthy keyring; pass if
    // no saved sign-in is deleted (vault count stays) and all ten restore.
    const b10: unknown[] = [];
    const scenario = async (name: string, before: () => Promise<void>, during: (p: Page) => Promise<Page>, after: () => Promise<void>) => {
      const vault0 = vaultCount(userData);
      await before();
      const s1 = await start();
      let p = s1.page;
      await new Promise((r) => setTimeout(r, 5_000));
      p = await during(p);
      const banner = await bar(p).innerText().catch(() => '');
      const vault1 = vaultCount(userData);
      await quit();
      await after();
      const vault2 = vaultCount(userData);
      const s2 = await start();
      const r = await restoredAll(s2.page, s2.t0);
      page = r.page;
      b10.push({ scenario: name, vault_before: vault0, vault_during: vault1, vault_after_quit: vault2, vault_after_relaunch: vaultCount(userData), restored_after_relaunch: r.restored, banner_during: banner.slice(0, 300), pass: vaultCount(userData) === vault0 && r.restored === N });
      result['b10'] = b10;
      save();
      await quit();
    };
    await quit();
    // 1. Locked at start: the keyring is restarted locked before launch.
    await scenario('locked-at-start', () => bus.lock(), async (p) => p, () => bus.unlock());
    // 2. Secret Service absent at start: stopped before launch, started again after.
    await scenario('absent-at-start', () => bus.down(), async (p) => p, () => bus.up());
    // 3. Locked mid-session: launched healthy, keyring restarted locked, then three switches.
    await scenario('locked-mid-session', async () => undefined, async (p) => {
      await bus.lock();
      let q = p;
      for (const s of servers.slice(1, 4)) q = (await switchTo(q, s)).page;
      return q;
    }, () => bus.unlock());
    // 4. Secret Service restarted mid-session: stopped, three switches, started again unlocked.
    await scenario('restarted-mid-session', async () => undefined, async (p) => {
      await bus.down();
      let q = p;
      for (const s of servers.slice(4, 7)) q = (await switchTo(q, s)).page;
      await bus.up();
      for (const s of servers.slice(7, 9)) q = (await switchTo(q, s)).page;
      return q;
    }, async () => undefined);
    result['finished_utc'] = new Date().toISOString();
    save();
  } finally {
    save();
    await quit().catch(() => undefined);
    notifyd.kill();
    await bus.stop();
    for (const s of servers) s.child.kill('SIGTERM');
  }
});
