// The desktop notice about a server not in force (issue #3037), in the
// packaged app, against two disposable conchd with a member signed in on
// each: once main's poll has answered for B (the baseline), a message posted
// on B while A is in force brings exactly one OS notification saying only
// "New messages", and clicking it switches to B. Its title is B's name when
// the app can observe the screen lock, and the fixed "Conch" when it cannot
// (the lifecycle rules redact then: CI's Xvfb session has no logind seat);
// which one applies is read from the app's own "What works" list, the lock
// row, so both paths are checked wherever the spec runs.
//
// The app runs on a private session bus (./keyring.ts, with no keyring) whose
// only notification server is ./notify-daemon.py: it records each Notify and
// clicks one on request. The developer's own notification server is never
// reached, so nothing shows on their screen. Storage is session-only
// (--password-store=basic), so both sign-ins are members' and held in main's
// memory for this run, which the poll may use.
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { once } from 'node:events';
import { join } from 'node:path';
import { createInterface } from 'node:readline';

import { chromium, expect, test, type Browser, type Page } from '@playwright/test';

import { startConchd, type Disposable } from './conchd.ts';
import { startSecretBus, type SecretBus } from './keyring.ts';
import { credentialField, fillSecret, launch, livePage, privateDir, removeDir, stopThenClose, windows, type Launched } from './launch.ts';

interface Notice {
  readonly id: number;
  readonly summary: string;
  readonly body: string;
}

function onPath(command: string): boolean {
  return spawnSync('sh', ['-c', `command -v ${command}`], { stdio: 'ignore' }).status === 0;
}

// Why the notification server cannot be run here, or null when it can.
function missing(): string | null {
  const absent = ['dbus-daemon', 'busctl', 'python3'].filter((c) => !onPath(c));
  return absent.length === 0 ? null : `the smoke notification server needs ${absent.join(', ')} on PATH`;
}

const why = missing();
const bar = (page: Page) => page.getByRole('banner', { name: 'Server' });

function swap(browser: Browser, from: Page, click: () => Promise<unknown>): Promise<Page> {
  void click().catch(() => undefined);
  return livePage(browser, from);
}

async function startNotifyDaemon(bus: SecretBus) {
  const daemon: ChildProcess = spawn('python3', ['-I', join(import.meta.dirname, 'notify-daemon.py')], { env: bus.env, stdio: ['ignore', 'pipe', 'inherit'] });
  const notices: Notice[] = [];
  if (daemon.stdout !== null) {
    createInterface({ input: daemon.stdout }).on('line', (line) => {
      notices.push(JSON.parse(line) as Notice);
    });
  }
  const call = (args: readonly string[]): string => {
    const result = spawnSync('busctl', ['--user', 'call', 'org.freedesktop.Notifications', '/org/freedesktop/Notifications', 'org.freedesktop.Notifications', ...args], { env: bus.env, encoding: 'utf8', timeout: 3_000 });
    return result.status === 0 ? result.stdout : '';
  };
  try {
    await once(daemon, 'spawn');
    await expect.poll(() => call(['GetCapabilities']).trim()).toContain('actions');
  } catch (error) {
    daemon.kill();
    throw error;
  }
  return {
    notices,
    click: (id: number): void => {
      call(['SmokeClick', 'u', String(id)]);
    },
    stop: (): void => {
      daemon.kill();
    },
  };
}

test.describe('a notice about a server not in force', () => {
  test.skip(windows, 'D-Bus: the notice is read and clicked on a notification server of the test\'s own; Windows gives no other program a toast to read or click');
  test.skip(why !== null && process.env['CI'] === undefined, why ?? '');

  let a: Disposable;
  let b: Disposable;
  let bus: SecretBus;
  let daemon: Awaited<ReturnType<typeof startNotifyDaemon>>;
  let userData: string;
  let app: Launched;
  let browser: Browser;
  let page: Page;

  test.beforeAll(async () => {
    test.setTimeout(300_000);
    if (why !== null) throw new Error(`CI must run this spec: ${why}`);
    a = await startConchd();
    b = await startConchd();
    bus = await startSecretBus({ keyring: 'none' });
    daemon = await startNotifyDaemon(bus);
    userData = privateDir('conch-desktop-notices-');
    app = launch({ debugPort: true, userData, env: bus.env, args: ['--password-store=basic'] });
    browser = await chromium.connectOverCDP(await app.cdpUrl());
    page = await livePage(browser);
  });

  test.afterAll(async () => {
    await stopThenClose(app, browser);
    daemon.stop();
    await bus.stop();
    await a.stop();
    await b.stop();
    removeDir(userData);
  });

  test('a message posted on B while A is in force brings one notice; its click switches to B', async () => {
    test.setTimeout(400_000);
    const hostA = new URL(a.origin).host;
    const hostB = new URL(b.origin).host;
    // A: the member, by credential.
    await page.getByLabel('Server address').fill(a.origin);
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Continue' }).click());
    await expect(bar(page)).toContainText(hostA);
    await fillSecret(await credentialField(page), a.member.token, 'the credential');
    await page.getByRole('button', { name: 'Use credential' }).click();
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    // B: the member, by password.
    await page.getByRole('button', { name: 'Manage servers' }).click();
    await page.getByLabel('Server address').fill(b.origin);
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Continue' }).click());
    await expect(bar(page)).toContainText(hostB);
    await page.getByLabel('Name', { exact: true }).fill(b.member.name);
    await fillSecret(page.getByLabel('Password', { exact: true }), b.member.password, 'the password');
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    // Back to A: B is now a server not in force.
    await page.getByRole('button', { name: 'Manage servers' }).click();
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Switch to ' + hostA }).click());
    await expect(bar(page)).toContainText(hostA);
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();

    // The first answer for B is the baseline: wait for it (one cadence,
    // 72 s at most with jitter), so the post below is an edge.
    const badgesOfB = async (): Promise<string> =>
      page.evaluate(async (host) => {
        const desktop = (window as unknown as { conchDesktop?: { profiles(): Promise<{ profiles: { host: string; badges?: unknown }[] }> } }).conchDesktop;
        const view = await desktop?.profiles();
        return JSON.stringify(view?.profiles.find((p) => p.host === host)?.badges ?? null);
      }, hostB);
    await expect.poll(badgesOfB, { timeout: 120_000, intervals: [2_000] }).toBe(JSON.stringify({ unread: false, decisions: 0 }));
    expect(daemon.notices).toEqual([]);

    // Someone else posts on B.
    const posted = await b.api(b.other.token, 'POST', '/v2/channels/general/messages', { body: 'B-only-notice-text' });
    expect(posted.status).toBeLessThan(300);

    // Within one more cadence: exactly one notice, the fixed words, titled
    // with B's name only where the app can observe the screen lock.
    await expect.poll(() => daemon.notices.length, { timeout: 120_000, intervals: [1_000] }).toBe(1);
    const [notice] = daemon.notices;
    const lock = await page.evaluate(async () => {
      const desktop = (window as unknown as { conchDesktop?: { integrations?(): Promise<{ rows: { id: string; state: string }[] }> } }).conchDesktop;
      const view = await desktop?.integrations?.();
      return view?.rows.find((row) => row.id === 'lock')?.state ?? 'missing';
    });
    expect(['working', 'unavailable', 'unknown']).toContain(lock);
    test.info().annotations.push({ type: 'lock observation', description: lock });
    expect(notice?.summary).toBe(lock === 'working' ? hostB : 'Conch');
    expect(notice?.body).toBe('New messages');
    expect(JSON.stringify(daemon.notices)).not.toContain('B-only-notice-text');
    expect(JSON.stringify(daemon.notices)).not.toContain('general');
    expect(JSON.stringify(daemon.notices)).not.toContain(b.member.token);

    // The click switches to B.
    page = await swap(browser, page, () => {
      daemon.click(notice?.id ?? 0);
      return Promise.resolve();
    });
    await expect(bar(page)).toContainText(hostB);
    await expect(bar(page)).toContainText(b.member.name);
    expect(daemon.notices).toHaveLength(1);
  });
});
