// Linux push-to-talk on the real input path (issue #2638): a uinput virtual
// keyboard (a real kernel event device, keyboard.ts), the packaged desktop app
// and its native voice helper, a real LiveKit, and a second participant in a
// headless browser who measures what arrives (listener.ts). The microphone is
// the session's PipeWire pipe source, fed a steady 440 Hz tone for the whole
// run, so only the transmit gate decides what the listener hears.
//
// Each test is one acceptance criterion, in order, on one app and data root;
// the three causes #2632 found are each one test's failure:
//   - a silent app: no line when push-to-talk is not set up, or cannot read
//     the keyboard (the first two tests);
//   - no read permission: the documented fix, the commands the key setup
//     shows, run as shown (their last line, which tells every input device
//     again, for the virtual keyboard's node only), must make the key work
//     (the third);
//   - the talk key stored per server profile: the key set on server A must
//     work on server B (the fifth).
//
// Which key source this covers: evdev only. The Sway session has no XWayland
// and no DISPLAY, so the helper's XWayland source (#2657) is never chosen; its
// keys come from a real X server in the rust job's tests/x11_keys.rs instead.
// docs/design/linux-desktop.md "Running the Linux voice regression tests" says
// why a uinput key cannot reach XWayland here.
//
// It changes the machine it runs on, so it runs only on a GitHub Actions
// runner (GITHUB_ACTIONS=true), or on a throwaway VM with
// CONCH_PTT_E2E_THROWAWAY_MACHINE=1 (keyboard.ts OPT_IN). It needs
// write access to /dev/uinput and `sudo -n` (for the udev rules and the
// by-hand grant): the runner has both. Elsewhere it is skipped and says why;
// on the runner it fails.
import { execFile } from 'node:child_process';
import { constants, existsSync, mkdirSync, mkdtempSync, readdirSync, renameSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs';
import { cp, readFile, writeFile } from 'node:fs/promises';
import { basename, dirname, join } from 'node:path';
import { monitorEventLoopDelay } from 'node:perf_hooks';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';
import { chromium, expect, test, type Browser, type BrowserContext, type Locator, type Page, type TestInfo } from '@playwright/test';

import type { Disposable } from '../smoke/conchd.ts';
import { APP, livePage } from '../smoke/launch.ts';
import { startMicrophoneInput } from './echo.ts';
import { activateDesktopControl, desktopSignIn, joinBrowserVoice, launchSharer, showVoice, signIn, startServer, stopSharer, voice, voiceStep } from './harness.ts';
import { RIGHT_CTRL, cannotRun, grantByHand, installTestRules, keyboardA, keyboardB, readable, restore, runShownCommands, startKeyboard, type VirtualKeyboard } from './keyboard.ts';
import { analysePress, listenerTrace, pressVerdict, startListening, takeMeasuredPress, stopListening, quietCheckMs, type PressResult, type PressVerdict, type ToneSample } from './listener.ts';
import { startMicrophoneWitness } from './mic-recording.ts';
import { helperTrace, pipeWireTrace } from './press-trace.ts';
import { keepConnections } from './watcher.ts';

// The dock's words (web/src/voice/native/words.ts, issue #2632), as a person reads them.
const notSetUp = "Push-to-talk isn't set up: pressing a key won't send your voice.";
const unreadable = "Push-to-talk can't read your keyboard or mouse: pressing the talk key won't send your voice.";
const ready = /^mic on · hold .+ to talk$/u;
const prompt = 'Press the key you want to bind, or press Mouse 4. Escape closes setup.';

const why = cannotRun();
// On a GitHub Actions runner a machine that cannot run it fails; anywhere
// else it is skipped, and says why.
test.skip(why !== null && process.env['GITHUB_ACTIONS'] !== 'true', `cannot run here: ${why ?? ''}`);
test.describe.configure({ mode: 'serial' });

type World = Awaited<ReturnType<typeof startServer>>;
interface Listener {
  readonly context: BrowserContext;
  readonly page: Page;
  readonly label: string;
  readonly witness: ReturnType<typeof startMicrophoneWitness>;
}
interface CaptureStatus {
  readonly running_capture_streams: number;
  readonly active_audio_source_links: number;
}

let worldA: World | undefined;
let worldB: World | undefined;
let keyboards: VirtualKeyboard[] = [];
let microphone: ReturnType<typeof startMicrophoneInput> | undefined;
let app: ReturnType<typeof launchSharer> | undefined;
let cdp: Browser | undefined;
let userData: string | undefined;
let appCopy: string | undefined;
let desktop: Page;
let listener: Listener | undefined;
const presses: (PressResult & { readonly where: string; readonly measured: boolean; readonly runnerMaxDelayMs: number; readonly samples: ToneSample[]; readonly verdict: PressVerdict })[] = [];

const kbA = (): VirtualKeyboard => keyboards[0] ?? (() => { throw new Error('keyboard A is not running'); })();
const kbB = (): VirtualKeyboard => keyboards[1] ?? (() => { throw new Error('keyboard B is not running'); })();
const setup = (): Locator => desktop.locator('section.talk-setup');
// The bar's warning line (#2632). Its words, then a link to the talk key's
// section of Voice options, where the setup starts (#3185).
const line = (): Locator => voice(desktop).locator('.voice-bar > .voice-warning');
const lineWords = (): Locator => line().locator('.voice-warning-text');
const talkKeyOptions = (): Locator => desktop.locator('#voice-options').getByRole('region', { name: 'Talk key', exact: true });
const run = promisify(execFile);

async function tracedDesktop(copy: string): Promise<string> {
  await cp(dirname(APP), copy, { recursive: true, mode: constants.COPYFILE_FICLONE });
  // Copying a setuid sandbox loses its root owner. Use the original sandbox
  // helper, as the packaged voice smoke tests do.
  const builtSandbox = join(dirname(APP), 'chrome-sandbox');
  const sandbox = statSync(builtSandbox);
  if (sandbox.uid === 0 && (sandbox.mode & 0o4000) !== 0) {
    rmSync(join(copy, 'chrome-sandbox'));
    symlinkSync(builtSandbox, join(copy, 'chrome-sandbox'));
  }

  const resources = join(copy, 'resources');
  const helper = join(resources, 'conch-voice');
  mkdirSync(join(resources, 'real'));
  renameSync(helper, join(resources, 'real', 'conch-voice'));
  // Keep the helper's PID, arguments and pipes. Save just the timing lines
  // since the desktop normally keeps only a bounded stderr tail.
  writeFileSync(helper, `#!/bin/bash
dir=\${0%/*}
if [[ $1 == managed ]]; then
  exec "$dir/real/conch-voice" "$@" --log-level debug 2> >(awk -v file="$dir/audio-timing.log" '
    /^conch-voice: debug: audio timing / { sub(/^conch-voice: debug: audio timing /, ""); print >> file; fflush(file); next }
    { print > "/dev/stderr"; fflush("/dev/stderr") }
  ')
fi
exec "$dir/real/conch-voice" "$@"
`, { mode: 0o755 });
  return join(copy, basename(APP));
}

// The fed tone goes through the helper's audio processing unless it is off;
// as in share.spec.ts, keep it from treating a steady tone as noise. Written
// into every profile that has no voice.toml yet, before that profile joins.
function plainMicrophone(): void {
  if (userData === undefined) return;
  const profiles = join(userData, 'profiles');
  for (const entry of readdirSync(profiles, { withFileTypes: true })) {
    const file = join(profiles, entry.name, 'voice.toml');
    if (entry.isDirectory() && !existsSync(file)) writeFileSync(file, '[audio]\necho_cancellation = false\n', { mode: 0o600 });
  }
}

async function joinVoice(): Promise<void> {
  await showVoice(desktop, activateDesktopControl);
  const button = voice(desktop).getByRole('button', { name: 'Join voice' });
  await expect(button, 'the packaged desktop can join voice').toBeEnabled({ timeout: 20_000 });
  await activateDesktopControl(button);
  await expect(voice(desktop).getByRole('button', { name: 'Leave voice' })).toBeVisible({ timeout: 20_000 });
}

async function leave(): Promise<void> {
  const panel = voice(desktop);
  // The viewer's own chip in the strip's roster, or beside the channel list
  // their own row there, the strip having no roster (#3365).
  const self = desktop.locator('.voice-roster > li.me, .in-voice-people > li.me');
  // Join can finish locally before the presence feed lists us. If that first
  // roster update lands after Leave, the next Join can see it as another device.
  await expect(self.filter({ visible: true }), 'voice presence has seen this session join').toBeVisible({ timeout: 15_000 });
  await activateDesktopControl(panel.getByRole('button', { name: 'Leave voice' }));
  // Join needs a presence snapshot to be enabled. During a reconnect without
  // a snapshot the roster disappears and Join is disabled.
  await expect(self, 'voice presence has cleared the previous session').toHaveCount(0, { timeout: 15_000 });
  const join = panel.getByRole('button', { name: 'Join voice' });
  await expect(join, 'voice presence has cleared the previous session').toBeEnabled({ timeout: 15_000 });
}

// The talk key's fix from the bar: its link opens Voice options at the talk
// key, whose button (named for the problem) starts the setup.
async function fixFromBar(name: 'Set a push-to-talk key' | 'Fix push-to-talk key access'): Promise<void> {
  await activateDesktopControl(line().getByRole('button', { name: 'Talk key options', exact: true }));
  await activateDesktopControl(talkKeyOptions().getByRole('button', { name }));
}

// Choose the key in the setup by pressing it in the window, as a person does.
async function chooseKey(code: 'ControlRight' | 'Pause', label: string): Promise<void> {
  const ask = setup().getByText(prompt, { exact: true });
  await expect(ask).toBeVisible({ timeout: 15_000 });
  await ask.press(code);
  await expect(setup().locator('.talk-binding strong')).toHaveText(label);
}

// The setup's own rule and commands for one device, as it shows them.
async function shownGrant(name: string): Promise<{ readonly line: string; readonly commands: string }> {
  await setup().locator('details').evaluateAll((all) => { for (const d of all) (d as HTMLDetailsElement).open = true; });
  const rule = setup().locator('.talk-rule').filter({ hasText: `To let Conch read ${name},` });
  await expect(rule).toHaveCount(1);
  return {
    line: (await rule.locator('pre.talk-rule-line').textContent()) ?? '',
    commands: (await rule.locator('pre.talk-rule-commands').textContent()) ?? '',
  };
}

const talkRejoin = 'Rejoin voice to use your new talk key';
const muteRejoin = 'Rejoin voice to use your new mute key';
const saveRefused = /^(The key was not saved|The device was not saved|Nothing was saved)/u;
const rejoinButton = (): Locator => voice(desktop).getByRole('button', { name: 'Rejoin', exact: true });

// Saving in voice closes setup and offers Rejoin. A refusal stays in setup.
async function save(saved: string | null): Promise<string> {
  await activateDesktopControl(setup().getByRole('button', { name: 'Save', exact: true }));
  const refused = setup().getByRole('status').filter({ hasText: saveRefused });
  await expect.poll(async () => await setup().count() === 0 || await refused.isVisible(), { timeout: 20_000, message: 'the save finished' }).toBe(true);
  let text: string;
  if (await setup().count() === 0) {
    const notice = voice(desktop).getByText(saved ?? muteRejoin, { exact: true });
    await expect(notice).toBeVisible();
    await expect(notice).toHaveAttribute('role', 'status');
    await expect(rejoinButton()).toBeEnabled();
    text = (await notice.textContent()) ?? '';
  } else {
    text = (await refused.textContent()) ?? '';
    await activateDesktopControl(setup().getByRole('button', { name: 'Close', exact: true }));
    await expect(setup()).toHaveCount(0);
  }
  if (saved !== null) expect(text).toBe(saved);
  return text;
}

async function waitReadable(keyboard: VirtualKeyboard): Promise<void> {
  await expect.poll(() => readable(keyboard.node()), { timeout: 15_000, message: `udev granted read access to ${keyboard.spec.byId}` }).toBe(true);
}

async function openListener(browser: Browser, server: Disposable, label: string): Promise<Listener> {
  // startListening needs bypassCSP. This is the listener's browser, not the app.
  const context = await browser.newContext({ bypassCSP: true });
  const witness = startMicrophoneWitness();
  try {
    const page = await context.newPage();
    await page.addInitScript(keepConnections);
    await page.goto(`${server.origin}/app/`);
    await signIn(page, server.other);
    await showVoice(page);
    await joinBrowserVoice(page, 'Join voice');
    await startListening(page);
    return { context, page, label, witness };
  } catch (error) {
    await Promise.all([witness.stop(), context.close()]);
    throw error;
  }
}

async function closeListener(info: TestInfo): Promise<void> {
  const current = listener;
  listener = undefined;
  if (current === undefined) return;
  try {
    await stopListening(current.page, info, current.label, info.status !== info.expectedStatus);
  } finally {
    await Promise.all([current.witness.stop(), current.context.close()]);
  }
}

async function helperCapture(): Promise<{ pid: string | null; capture: CaptureStatus | null }> {
  const appPid = app?.child.pid;
  if (appPid === undefined) return { pid: null, capture: null };
  const helper = await run('pgrep', ['-P', String(appPid), '-x', 'conch-voice'], { timeout: 1_000 }).catch(() => null);
  const pid = helper?.stdout.trim();
  if (pid === undefined || !/^\d+$/u.test(pid)) return { pid: null, capture: null };

  const status = join(import.meta.dirname, '../../../scripts/linux-mic-capture-status.py');
  try {
    const { stdout } = await run('python3', [status, pid], { timeout: 4_000, maxBuffer: 4_096 });
    return { pid, capture: JSON.parse(stdout) as CaptureStatus };
  } catch {
    return { pid, capture: null };
  }
}

async function attachMissedPress(keyboard: VirtualKeyboard, where: string): Promise<void> {
  const helperLog = (app?.output() ?? '').split('\n')
    .filter((line) => /\bvoice: helper \d+ /u.test(line))
    .slice(-12)
    .map((line) => line.slice(0, 400));
  const state = await helperCapture();
  await test.info().attach('missed-talk-press', {
    body: JSON.stringify({ where, keyboard: keyboard.spec.byId, ...state, helperLog }, null, 2),
    contentType: 'application/json',
  });
}

// One press of the talk key on a keyboard: held for a second and a half,
// then the listener's samples from a second before key-down to a second
// after key-up.
async function press(keyboard: VirtualKeyboard, where: string, measured: boolean): Promise<PressResult> {
  const ear = listener;
  if (ear === undefined) throw new Error('no listener');
  const down = await keyboard.down(RIGHT_CTRL);
  const runner = monitorEventLoopDelay({ resolution: 10 });
  runner.enable();
  let up: number;
  let missed: { readonly cause: unknown } | undefined;
  try {
    await expect(voice(desktop).getByText('TALKING', { exact: true }), `${where}: the packaged app transmits while the key is held`).toBeVisible({ timeout: 5_000 });
    await delay(Math.max(0, down + 1_500 - Date.now()));
  } catch (error) {
    // Sample while the key is still down and keep the original assertion if diagnostics fail.
    await attachMissedPress(keyboard, where).catch(() => undefined);
    missed = { cause: error };
  } finally {
    try { up = await keyboard.up(RIGHT_CTRL); } finally { runner.disable(); }
  }
  // Past the quiet check, and far enough that the next press's look-back
  // starts after this release's budget.
  await delay(quietCheckMs + 500);
  const span = { from: down - quietCheckMs, to: up + quietCheckMs };
  const fifo = process.env['CONCH_CI_MIC_FIFO'];
  const logs = process.env['CI_WAYLAND_LOG_DIR'] ?? (fifo === undefined ? undefined : dirname(fifo));
  const [{ samples, receive }, helper, pipeWire] = await Promise.all([
    listenerTrace(ear.page, span),
    appCopy === undefined ? '' : readFile(join(appCopy, 'resources', 'audio-timing.log'), 'utf8').catch(() => ''),
    logs === undefined ? null : readFile(join(logs, 'pipewire-pulse.log'), 'utf8').catch(() => null),
  ]);
  const result: PressResult = {
    ...analysePress(samples, down, up),
    trace: {
      ...helperTrace(helper, span),
      feed: microphone?.feedTiming(span.from, span.to) ?? [],
      pipeWire: pipeWire === null ? null : pipeWireTrace(pipeWire, span),
      witness: ear.witness.samples(span.from, span.to),
      witnessTicks: ear.witness.ticks(span.from, span.to),
      receive,
    },
  };
  const verdict = pressVerdict(result);
  presses.push({ ...result, where, measured, runnerMaxDelayMs: runner.max / 1e6, samples, verdict });
  if (missed !== undefined) {
    const detail = verdict.kind === 'ok' ? 'the tone reached the listener' : verdict.problem;
    throw new Error(`${where}: the desktop did not show TALKING while the key was held; ${detail}`, missed);
  }
  return result;
}

// Retake an invalid measurement under the same limit as a listener sampling gap.
async function timedPress(keyboard: VirtualKeyboard, where: string): Promise<void> {
  let take = 0;
  const { verdict, takes } = await takeMeasuredPress(
    () => press(keyboard, `${where}${take++ === 0 ? '' : `, retake ${String(take - 1)}`}`, true),
    (message) => { console.log(`${where}: ${message}`); },
  );
  const problem = verdict.kind === 'ok' ? null : verdict.problem;
  expect(problem, `${where}${takes > 1 ? ` (take ${String(takes)})` : ''}: ${problem ?? ''}`).toBeNull();
}

// The first press after a join may wait for the subscription; it is not
// timed, but the tone must arrive while it is held.
async function warmUp(keyboard: VirtualKeyboard, where: string): Promise<void> {
  const ear = listener;
  if (ear === undefined) throw new Error('no listener');
  // The helper can report "mic on" as soon as it opens a capture stream.
  // PipeWire connects it asynchronously. Check the current helper's live audio route,
  // then its reported readiness, before sending the first key-down.
  await expect.poll(async () => {
    const { capture } = await helperCapture();
    return capture !== null && capture.running_capture_streams > 0 && capture.active_audio_source_links > 0;
  }, { message: `${where}: the current helper is capturing from a PipeWire source`, timeout: 15_000 }).toBe(true);
  await expect(voice(desktop).getByText(ready).first(), `${where}: the helper is ready for the talk key`).toBeVisible({ timeout: 20_000 });

  await ear.witness.waitForTone();
  const result = await press(keyboard, where, false);
  expect(result.onsetMs, `${where}: the first press reaches the listener at all`).not.toBeNull();
}

test.beforeAll(async () => {
  test.setTimeout(300_000);
  if (why !== null) throw new Error(`This machine cannot run the push-to-talk test: ${why}`);
  installTestRules([keyboardA, keyboardB]);
  for (const spec of [keyboardA, keyboardB]) keyboards.push(await startKeyboard(spec));
  // The documented failure needs a user that cannot read a new keyboard.
  expect(readable(kbA().node()), 'a fresh keyboard is not readable by this user (not in the input group)').toBe(false);
  worldA = await startServer();
  worldB = await startServer();
  microphone = startMicrophoneInput(true);
  await microphone.playTone();
  userData = mkdtempSync('/tmp/conch-ptt-e2e-');
  appCopy = mkdtempSync('/tmp/conch-ptt-app-');
  app = launchSharer(userData, await tracedDesktop(appCopy));
  const launched = app;
  const cdpUrl = await voiceStep('Wait for the packaged desktop to open DevTools', launched.cdpUrl);
  const connected = await chromium.connectOverCDP(cdpUrl, { timeout: 10_000 });
  cdp = connected;
  const server = worldA.server;
  desktop = await voiceStep('Sign in to server A in the packaged desktop', () => desktopSignIn(connected, server), { timeout: 30_000 });
  plainMicrophone();
});

test.afterEach(async ({}, info) => {
  if (info.status !== info.expectedStatus) await closeListener(info);
});

test.afterAll(async ({}, info) => {
  const errors: unknown[] = [];
  const attempt = async (run: () => Promise<void> | void): Promise<void> => {
    try { await run(); } catch (error) { errors.push(error); }
  };
  await attempt(() => closeListener(info));
  await attempt(async () => { if (presses.length > 0) await writeFile(info.outputPath('presses.json'), JSON.stringify(presses, null, 2)); });
  await attempt(async () => { if (app !== undefined) await stopSharer(app, info, cdp); });
  await attempt(() => { if (appCopy !== undefined) rmSync(appCopy, { recursive: true, force: true }); });
  await attempt(() => { microphone?.stop(); });
  await attempt(async () => { for (const keyboard of keyboards) await keyboard.stop(); keyboards = []; });
  await attempt(() => { if (why === null) restore(); });
  await attempt(async () => { await worldA?.stop(); });
  await attempt(async () => { await worldB?.stop(); });
  await attempt(() => { if (userData !== undefined) rmSync(userData, { recursive: true, force: true }); });
  if (errors.length > 0) throw new AggregateError(errors, 'the push-to-talk test did not clean up');
});

test('with no talk key, joining says push-to-talk is not set up', async () => {
  await joinVoice();
  await expect(lineWords(), 'a join with no key is not silent (#2632)').toHaveText(notSetUp, { timeout: 20_000 });
  await expect(line()).toHaveText(`${notSetUp} Talk key options`);
  await expect(voice(desktop).locator('.voice-bar').getByRole('button', { name: 'Set a push-to-talk key' })).toHaveCount(0);
  await activateDesktopControl(line().getByRole('button', { name: 'Talk key options', exact: true }));
  await expect(talkKeyOptions().getByRole('button', { name: 'Set a push-to-talk key' })).toHaveText('Set talk key');
  await desktop.keyboard.press('Escape');
  await expect(desktop.locator('#voice-options')).toBeHidden();
});

test('a key granted by hand works until the keyboard is replugged; then the Fix line says it cannot be read', async () => {
  test.setTimeout(120_000);
  await fixFromBar('Set a push-to-talk key');
  await chooseKey('Pause', 'Pause');
  await expect(setup()).toContainText('Conch needs access to a keyboard');
  // As a person does from a terminal: it lasts until the device is unplugged.
  grantByHand(kbA().node());
  await activateDesktopControl(setup().getByRole('button', { name: 'Check again' }));
  await expect(setup()).toContainText(`Using ${keyboardA.byId}.`, { timeout: 15_000 });
  await save(talkRejoin);
  await leave();
  await kbA().replug();
  expect(readable(kbA().node()), 'the replugged keyboard lost the by-hand grant').toBe(false);
  await joinVoice();
  await expect(lineWords(), 'a key that cannot be read is not silent (#2632)').toHaveText(unreadable, { timeout: 20_000 });
  await expect(line()).toHaveText(`${unreadable} Talk key options`);
  await activateDesktopControl(line().getByRole('button', { name: 'Talk key options', exact: true }));
  await expect(talkKeyOptions().getByRole('button', { name: 'Fix push-to-talk key access' })).toHaveText('Fix');
  await expect(talkKeyOptions().getByText('Talk key: Pause.', { exact: true })).toBeVisible();
  await desktop.keyboard.press('Escape');
  await expect(desktop.locator('#voice-options')).toBeHidden();
  await expect.poll(() => app?.output() ?? '', { message: 'the helper says why it has no key source' }).toMatch(/keys: source: neither \(the key device: /u);
});

test('Fix shows the documented udev rule; its commands, run as shown, make the key work', async () => {
  test.setTimeout(120_000);
  await fixFromBar('Fix push-to-talk key access');
  await chooseKey('ControlRight', 'Right Ctrl');
  const grant = await shownGrant(keyboardA.byId);
  // keydevices.ts udevRule: one device, one user, read only.
  expect(grant.line).toBe(`ACTION!="remove", SUBSYSTEM=="input", KERNEL=="event*", SYMLINK=="input/by-id/${keyboardA.byId}", RUN+="/usr/bin/setfacl -m u:${String(process.getuid?.())}:r $devnode"`);
  expect(grant.commands).toContain('sudo udevadm trigger --subsystem-match=input --action=change');
  runShownCommands(grant.commands, [kbA().node()]);
  await waitReadable(kbA());
  await activateDesktopControl(setup().getByRole('button', { name: 'Check again' }));
  await expect(setup()).toContainText(`Using ${keyboardA.byId}.`, { timeout: 15_000 });
  await save(talkRejoin);
  await activateDesktopControl(rejoinButton());
  await expect(voice(desktop).getByText('Connected · #general', { exact: true })).toBeVisible({ timeout: 20_000 });
  await expect(voice(desktop).getByText('mic on · hold Right Ctrl to talk', { exact: true }).first()).toBeVisible({ timeout: 20_000 });
  await expect(rejoinButton()).toHaveCount(0);
  await expect(voice(desktop).getByText(talkRejoin, { exact: true })).toHaveCount(0);
  await expect(line()).toHaveText('');
  await expect.poll(() => app?.output() ?? '').toContain('keys: source: evdev (the key device opened)');
});

test('holding the key sends the tone to a listener within 300 ms, and releasing it stops it within 300 ms', async ({ browser }) => {
  test.setTimeout(120_000);
  if (worldA === undefined) throw new Error('no server A');
  listener = await openListener(browser, worldA.server, 'server-a');
  await warmUp(kbA(), 'server A, warm-up');
  for (let i = 1; i <= 3; i++) await timedPress(kbA(), `server A, press ${String(i)}`);
});

test('the key set on server A works on server B', async ({ browser }, info) => {
  test.setTimeout(150_000);
  if (worldB === undefined || cdp === undefined) throw new Error('no server B');
  await closeListener(info);
  await leave();
  const connected = cdp;
  const b = worldB.server;
  await voiceStep('Add server B and switch to it', async () => {
    const before = desktop;
    await activateDesktopControl(before.getByRole('button', { name: 'Manage servers' }));
    await before.getByLabel('Server address').fill(b.origin);
    try {
      await activateDesktopControl(before.getByRole('button', { name: 'Continue' }));
    } catch (error) {
      // Continue replaces the window and can close the page during the press.
      if (!before.isClosed() || !connected.isConnected()) throw error;
    }
    desktop = await livePage(connected, before);
    await signIn(desktop, b.member, activateDesktopControl);
  }, { timeout: 45_000 });
  plainMicrophone();
  await joinVoice();
  await expect(voice(desktop).getByText('mic on · hold Right Ctrl to talk', { exact: true }).first(), 'the computer’s talk key is there, by name, on a server added later (#2632, #2767)').toBeVisible({ timeout: 20_000 });
  await expect(line()).toHaveText('');
  listener = await openListener(browser, b, 'server-b');
  await warmUp(kbA(), 'server B, warm-up');
  await timedPress(kbA(), 'server B, press');
});

test('saving a mute key on another keyboard leaves push-to-talk working', async ({}, info) => {
  test.setTimeout(120_000);
  await activateDesktopControl(voice(desktop).getByRole('button', { name: 'Voice options' }));
  await activateDesktopControl(desktop.getByRole('button', { name: 'Set up mute key' }));
  await expect(setup().getByRole('heading', { name: 'Mute key' })).toBeVisible();
  await chooseKey('Pause', 'Pause');
  // Keyboard B cannot be read yet: grant it with its own shown commands.
  const grant = await shownGrant(keyboardB.byId);
  runShownCommands(grant.commands, [kbB().node()]);
  await waitReadable(kbB());
  await activateDesktopControl(setup().getByRole('button', { name: 'Check again' }));
  const other = setup().getByRole('radio', { name: keyboardB.byId });
  await expect(other).toBeVisible({ timeout: 15_000 });
  await activateDesktopControl(other, 'Space');
  await expect(other).toBeChecked();
  // The helper refuses a mute key that would move the talk key's device; a
  // design that allowed it must still leave the talk key where it is.
  const outcome = await save(null);
  if (outcome !== muteRejoin) {
    expect(outcome).toMatch(saveRefused);
    await expect(rejoinButton()).toHaveCount(0);
  }
  await writeFile(info.outputPath('mute-save.txt'), `${outcome}\n`);
  await leave();
  await joinVoice();
  await expect(voice(desktop).getByText('mic on · hold Right Ctrl to talk', { exact: true }).first(), 'the mute key save leaves the talk key its name (#2767)').toBeVisible({ timeout: 20_000 });
  await expect(line()).toHaveText('');
  // The ready label can show before the listener has the rejoined desktop's
  // new audio track: wait for it there, with an untimed press, then time one.
  await warmUp(kbA(), 'server B, after the mute key save, warm-up');
  await timedPress(kbA(), 'server B, after the mute key save');
});

test('the helper log names its key source and no key', () => {
  const output = app?.output() ?? '';
  expect(output).toContain('keys: source: evdev (the key device opened)');
  expect(output, 'no evdev key name in the log').not.toMatch(/KEY_[A-Z0-9]+/u);
  expect(output, 'no key label in the log').not.toMatch(/Right Ctrl|RIGHTCTRL|\bPause\b/u);
});
