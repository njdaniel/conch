// Starts the packaged, fused app for the smoke tests (Q4 of #770).
//
// Why not Playwright's _electron.launch: it waits for the Node inspector
// ("Debugger listening on"), which the EnableNodeCliInspectArguments fuse
// turns off in the shipped build, and the shipped build is what is under test.
// So the app is started as a user would start it, with Chromium's own
// --remote-debugging-port=0 (an OS-chosen port on 127.0.0.1) added by the test
// that needs it, and driven with chromium.connectOverCDP. The app itself never
// turns that port on; a test that does not ask for it gets none.
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import type { Browser, Locator, Page } from '@playwright/test';
import { existsSync, mkdtempSync, realpathSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { assertNoAppSecrets } from '../fixtures/app-output';

// The app under test: the unpacked Linux build, or the one CONCH_SMOKE_APP
// names (the installed app, in the desktop-windows job; issue #2863).
export const APP = process.env['CONCH_SMOKE_APP'] ?? resolve(import.meta.dirname, '../../dist/linux-unpacked/conch-desktop');

// Whether these tests run on Windows (the desktop-windows job; issue #3784). A
// test that cannot run there says why where it is skipped.
export const windows = process.platform === 'win32';

// Where a data directory of the app may lie. Under /tmp where it exists: the
// data root must have ancestors that others cannot write to
// (main/instance.ts), and a developer's $TMPDIR may not.
// On Windows the app starts only with a data root under the user's profile,
// in the path as it is given too (main/data-root.ts): not '/tmp', which is a
// directory of the current drive, and not the short name tmpdir() can hold
// (C:\Users\RUNNER~1 on a GitHub runner), but its real path.
export function temporary(): string {
  return windows ? realpathSync.native(tmpdir()) : existsSync('/tmp') ? '/tmp' : tmpdir();
}

// A new directory there, for a test that starts the app twice or looks into it.
export function privateDir(prefix: string): string {
  return mkdtempSync(join(temporary(), prefix));
}

// Windows holds a file for a moment after the process that had it is gone.
export function removeDir(dir: string): void {
  rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
}

// askToQuit ends the app as the system does when it wants it gone: SIGTERM,
// after which the app still does what it does as it quits. Windows has none:
// there Node's kill() ends the process at once, and what Chromium writes late
// (the key of the protected storage, in Local State) could be missing at the
// next start. taskkill without /F asks the app's windows to close instead, as
// the person does. A window that is not shown yet does not hear it, so stop()
// asks again. false: nothing could be asked, for want of a window.
export function askToQuit(child: ChildProcess): boolean {
  if (!windows) return child.kill('SIGTERM');
  return spawnSync('taskkill', ['/PID', String(child.pid)], { stdio: 'ignore', windowsHide: true, timeout: 10_000 }).status === 0;
}

export interface Launched {
  readonly child: ChildProcess;
  readonly output: () => string;
  // The browser-level DevTools WebSocket URL; only with debugPort.
  readonly cdpUrl: () => Promise<string>;
  readonly exited: Promise<{ code: number | null; signal: NodeJS.Signals | null }>;
  readonly stop: () => Promise<void>;
}

export interface LaunchOptions {
  // A private copy of the packaged app, when a test supplies its own helper.
  readonly executable?: string;
  // Use this user data directory (it is not removed on stop), as a restart does.
  readonly userData?: string;
  readonly args?: readonly string[];
  readonly env?: Readonly<Record<string, string>>;
  readonly debugPort?: boolean;
}

export function launch(options: LaunchOptions = {}): Launched {
  const executable = options.executable ?? APP;
  if (!existsSync(executable)) {
    throw new Error(`${executable} does not exist; run make desktop-build first`);
  }
  const userData = options.userData ?? privateDir('conch-desktop-smoke-');
  // CI runs under xvfb-run. CONCH_SMOKE_HEADLESS=1 is for a machine with no
  // X server to hand: Chromium's headless Ozone platform, no GPU, and no
  // display variable to find a real one by. The sandbox is the same.
  const headless = process.env['CONCH_SMOKE_HEADLESS'] === '1';
  const args = [
    `--user-data-dir=${userData}`,
    ...(headless ? ['--ozone-platform=headless', '--disable-gpu'] : []),
    ...(options.debugPort === true ? ['--remote-debugging-port=0'] : []),
    ...(options.args ?? []),
  ];
  // The developer's own keyring is never reached (#2077 review): unless the
  // spec brings its own bus (./keyring.ts) or names a store itself, Chromium
  // is told to use its built-in one. Measured with Electron 44.10.0: without
  // this, merely starting the app on a session bus with a Secret Service adds
  // an item to that keyring; with it, nothing is added. The app then classes
  // storage session-only, as on CI before it had a keyring; no spec but
  // persistence.spec.ts, which has its own bus, checks protected storage.
  const ownBus = options.env?.['DBUS_SESSION_BUS_ADDRESS'] !== undefined;
  const ownStore = (options.args ?? []).some((a) => a.startsWith('--password-store'));
  if (!ownBus && !ownStore) args.splice(1, 0, '--password-store=basic');
  // A packaged app refuses remote debugging unless told it is meant
  // (main/debugging.ts); a test that asks for the port is telling it.
  const env: NodeJS.ProcessEnv = { ...process.env, ...(options.debugPort === true ? { CONCH_DESKTOP_ALLOW_CDP: '1' } : {}), ...options.env };
  if (headless) {
    delete env['DISPLAY'];
    delete env['WAYLAND_DISPLAY'];
  }
  const child = spawn(executable, args, { env, stdio: ['ignore', 'pipe', 'pipe'] });

  let text = '';
  let stdout = '';
  let stderr = '';
  child.stdout.setEncoding('utf8').on('data', (chunk: string) => {
    stdout += chunk;
    text += chunk;
  });
  child.stderr.setEncoding('utf8').on('data', (chunk: string) => {
    stderr += chunk;
    text += chunk;
  });
  const checkOutput = (): void => {
    assertNoAppSecrets(stdout, stderr, text);
  };
  const output = (): string => {
    checkOutput();
    return text;
  };

  const exited = new Promise<{ code: number | null; signal: NodeJS.Signals | null }>((done) => {
    child.on('exit', (code, signal) => {
      done({ code, signal });
    });
  });
  const closed = new Promise<void>((done) => {
    child.once('close', () => { done(); });
  });

  const cdpUrl = async (): Promise<string> => {
    const deadline = Date.now() + 30_000;
    while (Date.now() < deadline) {
      const m = /DevTools listening on (ws:\/\/127\.0\.0\.1:\d+\/devtools\/browser\/[0-9a-f-]+)/.exec(text);
      if (m?.[1] !== undefined) return m[1];
      await new Promise((r) => setTimeout(r, 100));
    }
    throw new Error(`no "DevTools listening on" line within 30 s, with ${userData}; output:\n${output()}`);
  };

  const stop = async (): Promise<void> => {
    let timer: NodeJS.Timeout | undefined;
    let again: NodeJS.Timeout | undefined;
    if (child.exitCode === null && child.signalCode === null) {
      if (askToQuit(child)) {
        timer = setTimeout(() => {
          if (windows) console.log('the app did not end within 5 s of being asked to; it is killed');
          child.kill('SIGKILL');
        }, 5_000);
        if (windows) again = setInterval(() => askToQuit(child), 500);
      } else child.kill('SIGKILL');
    }
    await closed;
    clearTimeout(timer);
    clearInterval(again);
    if (options.userData === undefined) removeDir(userData);
    checkOutput();
  };

  return { child, output, cdpUrl, exited, stop };
}

// stopThenClose ends a test's app and then its debugging connection, in that
// order. A child of the app (conch-voice, gdbus) can inherit the connection,
// which Chromium accepts without close-on-exec, so while such a child runs,
// closing the browser first waits 30 s for an end of connection that cannot
// come (#3203). The browser is closed even if the stop fails.
export async function stopThenClose(app: Launched, browser: Browser | undefined): Promise<void> {
  try {
    await app.stop();
  } finally {
    await browser?.close();
  }
}

// livePage is the page of the app's current window. A switch, a sign-out and an
// add each replace the window (a new web contents in a new in-memory session),
// so a test that did one waits here for the page that took the old one's place.
export async function livePage(browser: Browser, not?: Page): Promise<Page> {
  const deadline = Date.now() + 30_000;
  while (Date.now() < deadline) {
    for (const page of browser.contexts().flatMap((c) => c.pages())) {
      if (page !== not && !page.isClosed() && page.url().startsWith('conch-app://ui/')) {
        await page.waitForLoadState('load');
        return page;
      }
    }
    await new Promise((r) => setTimeout(r, 100));
  }
  throw new Error('no app window within 30 s');
}

// credentialField opens the sign-in page's "Operator or script?" disclosure,
// where the credential field lives (#1042, F24), and returns the field. As
// web/e2e/fixtures.ts does for the browser specs.
export async function credentialField(page: Page): Promise<Locator> {
  await openOperatorSection(page);
  return page.getByLabel('Credential');
}

// fillSecret types a secret into a field. Playwright puts a failed action's
// value in its call log, which the reporter prints, so a failure here is
// rethrown with the label alone (#2465). Playwright's own debug log
// (DEBUG=pw:api) still prints the value as it types; CI never sets it.
export async function fillSecret(field: Locator, secret: string, label: string): Promise<void> {
  try {
    await field.fill(secret);
  } catch {
    throw new Error(`could not fill ${label}`);
  }
}

export async function openOperatorSection(page: Page): Promise<void> {
  const disclosure = page.locator('details.operator-signin');
  await disclosure.waitFor({ state: 'attached' });
  if (!(await disclosure.evaluate((d) => (d as HTMLDetailsElement).open))) await disclosure.locator('summary').click();
}
