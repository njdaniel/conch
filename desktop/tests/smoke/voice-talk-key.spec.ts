// Push-to-talk with no key is never silent (issue #2632), in the packaged
// app: a join under a profile with no talk key reports ptt not_configured
// (the helper's own transcript-push-to-talk-no-key.json), the strip says
// push-to-talk isn't set up, and its button opens the key setup through the
// real bridge. The app is also seen to have asked the helper to adopt a
// profile's keys before the join, and to have started it with the data root
// as its key directory. The helper is replaced only in a private copy, so
// this needs neither LiveKit nor audio. The save step needs a listed key
// device, but the stand-in helper never opens it.
import { chmodSync, constants, cpSync, existsSync, mkdtempSync, readdirSync, readFileSync, renameSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs';
import { basename, dirname, join } from 'node:path';
import { chromium, expect, test, type Page } from '@playwright/test';
import { fixture, scratch, type Scratch } from '../unit/voice-support.ts';
import { startConchd, type Disposable } from './conchd.ts';
import { APP, fillSecret, launch, livePage, stopThenClose, windows } from './launch.ts';

test.skip(windows, 'Linux paths: the talk key here is a key device of /dev/input and its evdev code; the talk key on Windows stays with #903');

// As voice-options.spec.ts: a relative Wayland display is passed absolute.
const waylandAt = (env: NodeJS.ProcessEnv): NodeJS.ProcessEnv => {
  const display = env['WAYLAND_DISPLAY'];
  const run = env['XDG_RUNTIME_DIR'];
  if (display === undefined || display === '' || display.startsWith('/') || run === undefined) return {};
  return { WAYLAND_DISPLAY: join(run, display) };
};

// As voice-options.spec.ts: the copy uses the build's setuid sandbox helper
// when there is one. No spec turns the Chromium sandbox off.
function shareSandboxHelper(appDir: string): void {
  const built = join(dirname(APP), 'chrome-sandbox');
  let st;
  try {
    st = statSync(built);
  } catch {
    return;
  }
  if (st.uid !== 0 || (st.mode & 0o4000) === 0) return;
  const copy = join(appDir, 'chrome-sandbox');
  rmSync(copy, { force: true });
  symlinkSync(built, copy);
}

// appWithHelper is a private copy of the built app whose helper replays the
// transcript up to stopAt. It returns the copy's executable.
// With realRead the bundled conch-voice itself answers `config get`.
function appWithHelper(files: Scratch, transcript: string, realRead = false): string {
  const appDir = join(files.root, 'app');
  cpSync(dirname(APP), appDir, { recursive: true, mode: constants.COPYFILE_FICLONE });
  // Held after the connected state (step 6 is the owner's next command).
  files.helper({ transcript: fixture(transcript), stopAt: 6, devices: fixture('voice-devices/voice-devices-v1.json'), saveTalkBinding: true });
  const standIn = readFileSync(join(files.resources, 'conch-voice'), 'utf8');
  const helper = join(appDir, 'resources', 'conch-voice');
  if (realRead) renameSync(helper, `${helper}-real`);
  writeFileSync(helper, realRead ? standIn.replace('\nexec ', '\n[ "$1" = config ] && [ "$2" = get ] && exec "$0-real" "$@"\nexec ') : standIn);
  chmodSync(helper, 0o755);
  const close = (dir: string): void => {
    chmodSync(dir, 0o755);
    for (const e of readdirSync(dir, { withFileTypes: true })) if (e.isDirectory()) close(join(dir, e.name));
  };
  close(appDir);
  shareSandboxHelper(appDir);
  return join(appDir, basename(APP));
}

// joinGeneral starts the fake session through the packaged bridge, by a real
// click.
async function joinGeneral(page: Page): Promise<void> {
  const heading = page.getByRole('heading', { name: 'general', exact: true });
  await heading.evaluate((el) => {
    const joinVoice = window.conchDesktop?.voiceJoin;
    if (joinVoice === undefined) throw new Error('The packaged voice bridge is unavailable.');
    el.addEventListener('click', () => {
      void joinVoice({ channel: 'general', muted: false, deafened: false });
    }, { once: true });
  });
  await heading.click();
}

async function leaveVoice(page: Page): Promise<void> {
  const leave = page.getByRole('region', { name: 'Voice', exact: true }).getByRole('button', { name: 'Leave voice' });
  await leave.click();
  await expect(leave).toHaveCount(0);
}

test('a join with no talk key says so, and Set talk key opens the setup (#2632)', async () => {
  test.setTimeout(240_000);
  const files = scratch('/tmp');
  try {
    const executable = appWithHelper(files, 'voice-control-v2/transcript-push-to-talk-no-key.json');
    const server = await startConchd();
    // The data root is this test's own, so that it can be named below.
    const userData = mkdtempSync('/tmp/conch-desktop-smoke-');
    const app = launch({
      debugPort: true,
      executable,
      userData,
      env: { XDG_RUNTIME_DIR: files.run, ...waylandAt(process.env) },
    });
    try {
      const browser = await chromium.connectOverCDP(await app.cdpUrl());
      try {
        let page = await livePage(browser);
        await page.getByLabel('Server address').fill(server.origin);
        await page.getByRole('button', { name: 'Continue' }).click();
        page = await livePage(browser, page);
        await page.setViewportSize({ width: 1215, height: 900 });
        await page.getByLabel('Name', { exact: true }).fill(server.member.name);
        await fillSecret(page.getByLabel('Password', { exact: true }), server.member.password, 'the password');
        await page.getByRole('button', { name: 'Sign in', exact: true }).click();

        await joinGeneral(page);

        const voice = page.getByRole('region', { name: 'Voice', exact: true });
        await expect(voice.getByRole('button', { name: 'Mute', exact: true })).toBeVisible();
        // The bar's line says so and links to the talk key in Voice options,
        // where the setup starts (#3185).
        const line = voice.locator('.voice-bar > .voice-warning');
        const notSetUp = "Push-to-talk isn't set up: pressing a key won't send your voice.";
        await expect(line).toHaveText(`${notSetUp} Talk key options`);
        await expect(line.locator('.voice-warning-text')).toHaveText(notSetUp);
        await expect(line).toHaveAttribute('role', 'status');
        await expect(voice.locator('.voice-bar').getByRole('button', { name: 'Set a push-to-talk key' })).toHaveCount(0);
        await line.getByRole('button', { name: 'Talk key options', exact: true }).click();
        const talkKey = page.locator('#voice-options').getByRole('region', { name: 'Talk key', exact: true });
        await expect(talkKey.locator('.talk-key-status')).toHaveText(notSetUp);
        const fix = talkKey.getByRole('button', { name: 'Set a push-to-talk key' });
        await expect(fix).toHaveText('Set talk key');
        await fix.click();
        // The setup, and the line steps aside. The key prompt is rendered only
        // once voiceKeyDevices has answered with a listing.
        await expect(voice.getByRole('heading', { name: 'Talk key' })).toBeVisible();
        await expect(voice.getByText('Press the key you want to bind, or press Mouse 4. Escape closes setup.')).toBeVisible();
        await expect(line).toHaveText('');

        // The keys are the computer's: the adoption ran first, with the key
        // directory as its configuration directory, and the session's helper
        // was told that directory's per-session snapshot, which the mute
        // watcher reads too (one set of keys for the whole session).
        const runs = files.reported();
        const argvs = runs.filter((r) => r['t'] === 'argv').map((r) => r['argv'] as string[]);
        const adoption = argvs.findIndex((a) => a[0] === 'config' && a[1] === 'adopt-keys');
        const managed = argvs.findIndex((a) => a[0] === 'managed');
        expect(adoption).toBeGreaterThanOrEqual(0);
        expect(managed).toBeGreaterThan(adoption);
        expect(argvs[adoption]?.slice(2, 3)).toEqual(['--from']);
        expect(argvs[adoption]?.[3]?.startsWith(`${userData}/`)).toBe(true);
        const at = argvs[managed]?.indexOf('--keys-dir') ?? -1;
        expect(at).toBeGreaterThan(0);
        expect(argvs[managed]?.[at + 1]).toBe(join(userData, '.voice-session-keys'));

        await test.step('save a talk key in the app and rejoin', async (step) => {
          await voice.getByRole('combobox', { name: 'Or pick one' }).selectOption('Left Ctrl');
          const keyboards = voice.getByRole('radio');
          if (await keyboards.count() > 0) await keyboards.first().check();
          const save = voice.getByRole('button', { name: 'Save', exact: true });
          const noKeyboard = voice.getByText(/No keyboard was found|Conch needs access to a keyboard/);
          await expect(save.and(page.locator(':enabled')).or(noKeyboard)).toBeVisible();
          step.skip(await noKeyboard.isVisible(), 'The runner has no keyboard the app can select');

          const snapshot = join(userData, '.voice-session-keys', 'voice.toml');
          expect(existsSync(snapshot)).toBe(false);
          await save.click();

          const rejoin = voice.getByRole('button', { name: 'Rejoin', exact: true });
          const sizes = [[1440, 900], [390, 844]] as const;
          await expect(voice.getByText('Rejoin voice to use your new talk key', { exact: true })).toBeVisible();
          await expect(voice.getByText('no talk key in this session', { exact: true })).toBeVisible();
          expect(existsSync(snapshot)).toBe(false);
          const saved = readFileSync(join(userData, 'voice.toml'), 'utf8');
          expect(saved).toContain('talk = 29');
          const shots = process.env['CONCH_TALK_KEY_SHOTS'];
          if (shots !== undefined) await page.mouse.move(0, 0);
          for (const [width, height] of sizes) {
            await page.setViewportSize({ width, height });
            await expect(rejoin).toBeInViewport({ ratio: 1 });
            if (width === 390) expect((await rejoin.boundingBox())?.height).toBeGreaterThanOrEqual(44);
            if (shots !== undefined) await page.screenshot({ path: join(shots, `${String(width)}x${String(height)}.png`) });
          }
          await rejoin.click();
          await expect(voice.getByRole('button', { name: 'Mute', exact: true })).toBeVisible();
          await expect(rejoin).toHaveCount(0);
          expect(readFileSync(snapshot, 'utf8')).toBe(saved);
          // The helper named it (#2767). The page the setup was in stays open.
          await line.getByRole('button', { name: 'Talk key options', exact: true }).click();
          await expect(talkKey.getByText('Talk key: Left Ctrl.', { exact: true })).toBeVisible();
        });
      } finally {
        await stopThenClose(app, browser);
      }
    } finally {
      // Already stopped unless the browser never connected; a second stop is
      // harmless.
      await app.stop();
      await server.stop();
      rmSync(userData, { recursive: true, force: true });
    }
  } finally {
    files.cleanup();
  }
});

// A key set before the app ever started is named on every server (#2767), once
// with the stand-in's `config get` and once with the bundled helper's own. The
// job that has no Rust build has no such helper.
for (const realRead of [false, true]) test(`the talk key is named on every server, and again after a change outside the app (#2767, ${realRead ? 'the real helper reads it' : 'the stand-in reads it'})`, async () => {
  test.setTimeout(240_000);
  test.skip(realRead && !existsSync(join(dirname(APP), 'resources', 'conch-voice')), 'this build has no conch-voice');
  const files = scratch('/tmp');
  const servers: Disposable[] = [];
  const userData = mkdtempSync('/tmp/conch-desktop-smoke-');
  try {
    const executable = appWithHelper(files, 'voice-control-v2/transcript-negotiation-v2-owner.json', realRead);
    const keys = '[keys]\ndevice = "/dev/input/by-id/usb-Example_Keyboard-event-kbd"\ntalk = 29\n';
    writeFileSync(join(userData, 'voice.toml'), keys, { mode: 0o600 });
    const app = launch({ debugPort: true, executable, userData, env: { XDG_RUNTIME_DIR: files.run, ...waylandAt(process.env) } });
    try {
      const browser = await chromium.connectOverCDP(await app.cdpUrl());
      try {
        let page = await livePage(browser);
        // Asked as the app starts, before any server or session.
        await expect.poll(() => app.output()).toContain('voice: config get: read');
        for (const name of ['the first server', 'a server added later']) {
          await test.step(name, async () => {
            const server = await startConchd();
            servers.push(server);
            if (servers.length > 1) {
              await leaveVoice(page);
              await page.getByRole('button', { name: 'Manage servers' }).click();
            }
            await page.getByLabel('Server address').fill(server.origin);
            const from = page;
            // Continue replaces the window, and can close the page under the click.
            void from.getByRole('button', { name: 'Continue' }).click().catch(() => undefined);
            page = await livePage(browser, from);
            await page.setViewportSize({ width: 1215, height: 900 });
            await page.getByLabel('Name', { exact: true }).fill(server.member.name);
            await fillSecret(page.getByLabel('Password', { exact: true }), server.member.password, 'the password');
            await page.getByRole('button', { name: 'Sign in', exact: true }).click();
            await joinGeneral(page);
            await expect(page.getByRole('region', { name: 'Voice', exact: true }).getByText('mic on · hold Left Ctrl to talk', { exact: true })).toBeVisible();
          });
        }

        const voice = page.getByRole('region', { name: 'Voice', exact: true });
        const options = voice.getByRole('button', { name: 'Voice options' });
        const talkKey = page.locator('#voice-options').getByRole('region', { name: 'Talk key', exact: true });
        await options.click();
        await expect(talkKey.getByText('Talk key: Left Ctrl.', { exact: true })).toBeVisible();
        await options.click();

        // As `conch-voice config set` in a terminal: this session still has the
        // old key; the next one's is read as Voice options open.
        rmSync(join(userData, 'voice.toml'));
        writeFileSync(join(userData, 'voice.toml'), keys.replace('29', '276'), { mode: 0o600 });
        await options.click();
        await expect(talkKey.getByText('Talk key: Mouse 5.', { exact: true })).toBeVisible();
        await expect(voice.getByText('mic on · hold Left Ctrl to talk', { exact: true })).toBeVisible();
        await options.click();
        await leaveVoice(page);
        await joinGeneral(page);
        await expect(voice.getByText('mic on · hold Mouse 5 to talk', { exact: true })).toBeVisible();
        await options.click();
        await expect(talkKey.getByText('Talk key: Mouse 5.', { exact: true })).toBeVisible();
        expect(app.output()).toContain('voice: config get: read');
        expect(app.output()).not.toMatch(/Mouse 5|Left Ctrl|\b276\b/u);
      } finally {
        await stopThenClose(app, browser);
      }
    } finally {
      // Already stopped unless the browser never connected; a second stop is
      // harmless.
      await app.stop();
    }
  } finally {
    for (const server of servers) await server.stop();
    rmSync(userData, { recursive: true, force: true });
    files.cleanup();
  }
});
