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
// for a password fails instead. Everything the test adds under /etc is taken
// back by restore(): its own rule file, and only the rule lines it added.
import { spawn, spawnSync, type ChildProcessWithoutNullStreams } from 'node:child_process';
import { accessSync, constants, existsSync, readFileSync, readlinkSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { createInterface } from 'node:readline';

export const RIGHT_CTRL = 97;
// KEY_PAUSE: the mute key. Playwright can press Pause in the window (it has
// no F13), and evdev.ts maps it to 119 with the label "Pause".
export const PAUSE = 119;

export const BY_ID = '/dev/input/by-id';
const TEST_RULES = '/etc/udev/rules.d/65-conch-ptt-e2e.rules';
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

// Whether this machine can run the test: write access to /dev/uinput, and
// sudo without a password (for the udev rules and the by-hand grant). The
// reason is null when it can.
export function cannotRun(): string | null {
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

// The app's rule lines the test found already there, so restore() keeps them.
const appRulesBefore = new Set<string>();

export function installTestRules(specs: readonly KeyboardSpec[]): void {
  for (const spec of specs) {
    if (existsSync(join(BY_ID, spec.byId))) throw new Error(`${join(BY_ID, spec.byId)} already exists: a virtual keyboard of an earlier run is still there`);
  }
  if (existsSync(APP_RULES)) for (const line of readFileSync(APP_RULES, 'utf8').split('\n')) appRulesBefore.add(line);
  sudo(['tee', TEST_RULES], `# Written and removed by desktop/tests/voice-e2e (issue #2638).\n${specs.map(udevLine).join('\n')}\n`);
  sudo(['udevadm', 'control', '--reload']);
}

// Removes the test's rule file and the app's rule lines that name a test
// keyboard and were not there before, then reloads udev.
export function restore(specs: readonly KeyboardSpec[]): void {
  const errors: unknown[] = [];
  const attempt = (run: () => void): void => {
    try { run(); } catch (error) { errors.push(error); }
  };
  attempt(() => { sudo(['rm', '-f', TEST_RULES]); });
  attempt(() => {
    if (!existsSync(APP_RULES)) return;
    const ours = readFileSync(APP_RULES, 'utf8').split('\n')
      .filter((line) => !appRulesBefore.has(line) && specs.some((spec) => line.includes(`SYMLINK=="input/by-id/${spec.byId}"`)));
    if (ours.length === 0) return;
    // Exact lines, passed as arguments; the file is removed only if the test
    // created it and nothing else is in it now.
    sudo(['python3', '-I', '-c', [
      'import os, sys',
      'path, created, drop = sys.argv[1], sys.argv[2] == "1", set(sys.argv[3:])',
      'kept = [l for l in open(path).read().split("\\n") if l not in drop]',
      'text = "\\n".join(kept)',
      'os.remove(path) if created and not text.strip() else open(path, "w").write(text)',
    ].join('\n'), APP_RULES, appRulesBefore.size === 0 ? '1' : '0', ...ours]);
  });
  attempt(() => { sudo(['udevadm', 'control', '--reload']); });
  if (errors.length > 0) throw new AggregateError(errors, 'could not take back the test udev rules');
}

// grantByHand is what a person runs by hand: read access for this user to the
// event node, until the device is unplugged (the setup's perBootWarning).
export function grantByHand(node: string): void {
  sudo(['setfacl', '-m', `u:${String(process.getuid?.() ?? -1)}:r`, node]);
}

// runShownCommands runs the commands the key setup shows, as a person pastes
// them into a terminal. They call sudo themselves; in a new session, with no
// terminal to ask on, a sudo that needs a password fails rather than asking.
export function runShownCommands(commands: string): void {
  const run = spawnSync('setsid', ['--wait', 'bash', '-euo', 'pipefail', '-c', commands], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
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
