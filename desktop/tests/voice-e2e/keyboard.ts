// The virtual keyboards and the device grants of the Linux push-to-talk test
// (issue #2638). A keyboard is a real kernel event device made through uinput
// (virtual-keyboard.py): the helper reads it exactly as it reads a USB
// keyboard. A udev rule of the test's own gives each a stable by-id name, as
// udev does for a USB keyboard, and tells libinput to leave it alone, so that
// a compositor on the machine (none on CI) never receives its keys.
//
// Read access is granted the two ways a person grants it: a by-hand setfacl,
// which lasts until the device is unplugged, and the app's own documented
// udev rule, by running the commands the key setup shows, verbatim. The app
// never runs as root. Every privileged step is `sudo -n`: one that would ask
// for a password fails instead.
//
// It changes the machine it runs on, so it runs only on a GitHub Actions
// runner (GITHUB_ACTIONS=true) or where OPT_IN is 1, which is for a throwaway
// VM; anything else, CI=false or CI=true included, is not enough. Even there
// it overwrites nothing and takes back only what it wrote, and only while it
// is still byte for byte what it wrote: its own rule file, under a name of
// this run's that did not exist before, and the app's rules file as the shown
// commands left it. The only udev trigger it runs is for the virtual
// keyboards' own nodes.
import { spawn, spawnSync, type ChildProcessWithoutNullStreams } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';
import { accessSync, constants, existsSync, readFileSync, readlinkSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { createInterface } from 'node:readline';

export const RIGHT_CTRL = 97;
// KEY_PAUSE: the mute key. Playwright can press Pause in the window (it has
// no F13), and evdev.ts maps it to 119 with the label "Pause".
export const PAUSE = 119;

export const BY_ID = '/dev/input/by-id';
// The opt-in that lets the test run outside CI: only on a machine that can be thrown away.
export const OPT_IN = 'CONCH_PTT_E2E_THROWAWAY_MACHINE';
// This run's own rule file: a name no other run or file has.
const TEST_RULES = `/etc/udev/rules.d/65-conch-ptt-e2e-${String(process.pid)}-${randomBytes(6).toString('hex')}.rules`;
// keydevices.ts RULES_FILE: where the app's commands put its rule.
const APP_RULES = '/etc/udev/rules.d/70-conch-voice.rules';

export interface KeyboardSpec {
  // The kernel device name, matched by the test's udev rule.
  readonly name: string;
  // Its by-id link: what the app lists and saves.
  readonly byId: string;
  readonly codes: readonly number[];
}

export const keyboardA: KeyboardSpec = { name: 'Conch PTT e2e keyboard A', byId: 'conch-ptt-e2e-a-event-kbd', codes: [RIGHT_CTRL, PAUSE] };
export const keyboardB: KeyboardSpec = { name: 'Conch PTT e2e keyboard B', byId: 'conch-ptt-e2e-b-event-kbd', codes: [RIGHT_CTRL, PAUSE] };

function sudo(args: readonly string[], input?: string): void {
  const run = spawnSync('sudo', ['-n', ...args], { input, encoding: 'utf8', stdio: ['pipe', 'pipe', 'pipe'] });
  if (run.status !== 0) throw new Error(`sudo -n ${args[0] ?? ''} failed (${String(run.status ?? run.signal)}): ${run.stderr.trim()}`);
}

// allowedHere: whether the environment says this machine may be changed: a
// GitHub Actions runner, or the throwaway-VM opt-in. Exact values only.
export function allowedHere(env: Readonly<Record<string, string | undefined>>): boolean {
  return env['GITHUB_ACTIONS'] === 'true' || env[OPT_IN] === '1';
}

// Whether this machine can run the test: a GitHub Actions runner or the
// opt-in, write access to /dev/uinput, and sudo without a password (for the
// udev rules and the by-hand grant). The reason is null when it can.
export function cannotRun(): string | null {
  if (!allowedHere(process.env)) {
    return `it adds udev rules and input devices to this machine, so it runs only on GitHub Actions or, with ${OPT_IN}=1, on a throwaway VM`;
  }
  try {
    accessSync('/dev/uinput', constants.W_OK);
  } catch {
    return 'no write access to /dev/uinput (CI: sudo modprobe uinput; sudo setfacl -m u:$(id -u):rw /dev/uinput)';
  }
  if (spawnSync('sudo', ['-n', 'true'], { stdio: 'ignore' }).status !== 0) return 'sudo -n does not work here (the test installs and removes udev rules)';
  if (spawnSync('sudo', ['-n', 'test', '-x', '/usr/bin/setfacl'], { stdio: 'ignore' }).status !== 0) return '/usr/bin/setfacl is missing (the acl package)';
  return null;
}

function udevLine(spec: KeyboardSpec): string {
  return `ACTION!="remove", SUBSYSTEM=="input", KERNEL=="event*", ATTRS{name}=="${spec.name}", ENV{LIBINPUT_IGNORE_DEVICE}="1", SYMLINK+="input/by-id/${spec.byId}"`;
}

// ---- What this run wrote, and taking back exactly that.

export function sha256(text: string): string {
  return createHash('sha256').update(text, 'utf8').digest('hex');
}

// A file's contents, or null when there is none.
function contents(path: string): string | null {
  return existsSync(path) ? readFileSync(path, 'utf8') : null;
}

// AppRulesChange: what the shown commands did to the app's rules file in this
// run. before is the file before the first run of them (null: there was none),
// after the file as the last run left it. foreign is set once the file was
// found other than as this run left it: someone else wrote to it, and from
// then on nothing of it is taken back.
export interface AppRulesChange {
  readonly before: string | null;
  readonly after: string | null;
  readonly foreign: boolean;
}

// trackAppRules records one run of the shown commands: the file just before
// and just after it.
export function trackAppRules(change: AppRulesChange | null, before: string | null, after: string | null): AppRulesChange {
  if (change === null) return { before, after, foreign: false };
  if (change.foreign || before !== change.after) return { ...change, foreign: true };
  return { ...change, after };
}

// The step that takes one file back: delete it, or write its old contents,
// each only if it is now exactly expected (by sha256); or nothing.
export type Undo =
  | { readonly kind: 'none' }
  | { readonly kind: 'foreign'; readonly why: string }
  | { readonly kind: 'delete'; readonly expected: string }
  | { readonly kind: 'write'; readonly expected: string; readonly content: string };

// appRulesUndo: how to take back what this run did to the app's rules file,
// given what it holds now. Only a file that is still exactly as this run left
// it is touched, and it goes back to exactly what it was: deleted if this run
// created it, rewritten otherwise.
export function appRulesUndo(change: AppRulesChange | null, now: string | null): Undo {
  if (change === null || change.after === change.before) return { kind: 'none' };
  if (change.foreign) return { kind: 'foreign', why: 'another writer changed it between the shown commands' };
  if (now !== change.after) return { kind: 'foreign', why: 'it changed after the shown commands ran' };
  if (change.after === null) return { kind: 'none' };
  if (change.before === null) return { kind: 'delete', expected: sha256(change.after) };
  return { kind: 'write', expected: sha256(change.after), content: change.before };
}

// UNDO_SCRIPT, run as root: argv path, expected sha256, delete|write; for a
// write, the new contents on standard input. It changes the file only if its
// bytes still hash to expected, and exits 3 without touching it otherwise.
export const UNDO_SCRIPT = [
  'import hashlib, os, sys',
  'path, expected, action = sys.argv[1:4]',
  'with open(path, "rb") as f: now = f.read()',
  'if hashlib.sha256(now).hexdigest() != expected: sys.exit(3)',
  'if action == "delete": os.remove(path)',
  'else:',
  '    with open(path, "wb") as f: f.write(sys.stdin.buffer.read())',
].join('\n');

function undo(path: string, step: Undo): void {
  if (step.kind === 'none') return;
  if (step.kind === 'foreign') throw new Error(`left ${path} as it is: ${step.why}`);
  if (step.kind === 'delete') sudo(['python3', '-I', '-c', UNDO_SCRIPT, path, step.expected, 'delete']);
  else sudo(['python3', '-I', '-c', UNDO_SCRIPT, path, step.expected, 'write'], step.content);
}

// This run's own rule file, once written, with the sha256 of what it wrote;
// and what the shown commands did to the app's file.
let testRules: { readonly expected: string } | null = null;
let appRules: AppRulesChange | null = null;

export function installTestRules(specs: readonly KeyboardSpec[]): void {
  if (cannotRun() !== null) throw new Error(`installTestRules: ${cannotRun() ?? ''}`);
  for (const spec of specs) {
    if (existsSync(join(BY_ID, spec.byId))) throw new Error(`${join(BY_ID, spec.byId)} already exists: a virtual keyboard of an earlier run is still there`);
  }
  const text = `# Written and removed by desktop/tests/voice-e2e (issue #2638).\n${specs.map(udevLine).join('\n')}\n`;
  // Created, never overwritten: O_EXCL fails if the name is taken.
  sudo(['python3', '-I', '-c', [
    'import os, sys',
    'fd = os.open(sys.argv[1], os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o644)',
    'os.write(fd, sys.stdin.buffer.read())',
    'os.close(fd)',
  ].join('\n'), TEST_RULES], text);
  testRules = { expected: sha256(text) };
  sudo(['udevadm', 'control', '--reload']);
}

// Takes back what this run wrote, each file only if it is still exactly what
// this run left: the test's rule file (deleted), and the app's rules file
// (back to what it was before the shown commands, or deleted if they created
// it); then reloads udev. A file someone else changed is left as it is, and
// restore says so.
export function restore(): void {
  const errors: unknown[] = [];
  const attempt = (run: () => void): void => {
    try { run(); } catch (error) { errors.push(error); }
  };
  if (testRules === null && appRules === null) return;
  const ours = testRules;
  attempt(() => {
    if (ours === null) return;
    undo(TEST_RULES, contents(TEST_RULES) === null ? { kind: 'none' } : { kind: 'delete', expected: ours.expected });
    testRules = null;
  });
  const change = appRules;
  attempt(() => {
    undo(APP_RULES, appRulesUndo(change, contents(APP_RULES)));
    appRules = null;
  });
  attempt(() => { sudo(['udevadm', 'control', '--reload']); });
  if (errors.length > 0) throw new AggregateError(errors, 'could not take back the test udev rules');
}

// grantByHand is what a person runs by hand: read access for this user to the
// event node, until the device is unplugged (the setup's perBootWarning).
export function grantByHand(node: string): void {
  sudo(['setfacl', '-m', `u:${String(process.getuid?.() ?? -1)}:r`, node]);
}

// The shown commands' last line, which tells every input device of the machine again.
export const SHOWN_TRIGGER = 'sudo udevadm trigger --subsystem-match=input --action=change';

// runShownCommands runs the commands the key setup shows, as a person pastes
// them into a terminal, with one change: their last line, SHOWN_TRIGGER, is
// run for the given virtual keyboard nodes only, so no other device of the
// machine is told again. The rule line, the append and the reload run as
// shown. They call sudo themselves; in a new session, with no terminal to ask
// on, a sudo that needs a password fails rather than asking.
export function runShownCommands(commands: string, nodes: readonly string[]): void {
  const lines = commands.trimEnd().split('\n');
  if (lines.at(-1)?.trim() !== SHOWN_TRIGGER) throw new Error(`the shown commands do not end with "${SHOWN_TRIGGER}"`);
  if (nodes.length === 0 || nodes.some((node) => !/^\/dev\/input\/event[0-9]+$/u.test(node))) throw new Error('runShownCommands needs the virtual keyboards\' event nodes');
  lines[lines.length - 1] = `sudo udevadm trigger --action=change -- ${nodes.join(' ')}`;
  const before = contents(APP_RULES);
  const run = spawnSync('setsid', ['--wait', 'bash', '-euo', 'pipefail', '-c', lines.join('\n')], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
  // Recorded even when they failed: the append may have happened.
  appRules = trackAppRules(appRules, before, contents(APP_RULES));
  if (run.status !== 0) throw new Error(`the commands the setup shows failed (${String(run.status ?? run.signal)}): ${run.stderr.trim()}`);
}

export function readable(node: string): boolean {
  try {
    accessSync(node, constants.R_OK);
    return true;
  } catch {
    return false;
  }
}

export interface VirtualKeyboard {
  readonly spec: KeyboardSpec;
  // The event node now behind the by-id link.
  node(): string;
  down(code: number): Promise<number>;
  up(code: number): Promise<number>;
  // Unplug and plug back in: a new node, without any by-hand grant.
  replug(): Promise<void>;
  stop(): Promise<void>;
}

async function linked(spec: KeyboardSpec, node: string): Promise<void> {
  const deadline = Date.now() + 10_000;
  for (;;) {
    try {
      if (resolve(BY_ID, readlinkSync(join(BY_ID, spec.byId))) === node) return;
    } catch {
      // Not there yet.
    }
    if (Date.now() > deadline) throw new Error(`udev did not link ${spec.byId} to the virtual keyboard`);
    await new Promise((done) => setTimeout(done, 50));
  }
}

export async function startKeyboard(spec: KeyboardSpec): Promise<VirtualKeyboard> {
  const child: ChildProcessWithoutNullStreams = spawn('python3', ['-I', join(import.meta.dirname, 'virtual-keyboard.py'), spec.name, ...spec.codes.map(String)]);
  let stderr = '';
  child.stderr.setEncoding('utf8').on('data', (chunk: string) => { stderr += chunk; });
  const exited = new Promise<void>((done) => { child.once('close', () => { done(); }); });
  const replies: string[] = [];
  const waiting: ((line: string) => void)[] = [];
  createInterface({ input: child.stdout }).on('line', (line) => {
    const next = waiting.shift();
    if (next === undefined) replies.push(line);
    else next(line);
  });
  const reply = async (): Promise<Record<string, unknown>> => {
    const line = replies.shift() ?? await Promise.race([
      new Promise<string>((done) => { waiting.push(done); }),
      exited.then(() => { throw new Error(`the virtual keyboard stopped: ${stderr.trim()}`); }),
    ]);
    return JSON.parse(line) as Record<string, unknown>;
  };
  let node = '';
  const ready = async (): Promise<void> => {
    const answer = await reply();
    if (answer['ready'] !== true || typeof answer['node'] !== 'string') throw new Error('the virtual keyboard did not start');
    node = answer['node'];
    await linked(spec, node);
  };
  const send = async (command: string, key: 'down' | 'up', code: number): Promise<number> => {
    child.stdin.write(`${command} ${String(code)}\n`);
    const answer = await reply();
    if (answer[key] !== code || typeof answer['at'] !== 'number') throw new Error(`the virtual keyboard did not ${key} the key`);
    return answer['at'];
  };
  try {
    await ready();
  } catch (error) {
    child.kill('SIGTERM');
    await exited;
    throw error;
  }
  return {
    spec,
    node: () => node,
    down: (code) => send('down', 'down', code),
    up: (code) => send('up', 'up', code),
    replug: async () => {
      child.stdin.write('replug\n');
      await ready();
    },
    stop: async () => {
      child.stdin.end();
      const timer = setTimeout(() => { child.kill('SIGTERM'); }, 5_000);
      await exited;
      clearTimeout(timer);
    },
  };
}
