// Talk-key devices (issue #1381, D3-10 of #771): the listing opens nothing,
// the rule is the helper's, the save is two checked `config set` runs, and no
// privileged command is spawned anywhere in main.
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { Session } from '../../main/api/session.ts';
import { createVoiceIdentity } from '../../main/voice/identity.ts';

import type { VoiceSaveResult } from '../../../web/src/platform/desktop/bridge.ts';
import {
  BY_ID_DIR,
  KEY_DEVICE_DISCLOSURE,
  KEY_DEVICE_RELOAD,
  PACKAGED_RULES_FILE,
  RULES_FILE,
  fitForARule,
  installCommands,
  listKeyDevices,
  realKeyDeviceFs,
  udevRule,
  type KeyDeviceFs,
} from '../../main/voice/keydevices.ts';
import { PAGE_SAVE_KEYS, SAVE_KEYS, isPageSaveKey, saveValueFits } from '../../main/voice/oneshot.ts';
import { VoiceService, type VoiceIdentity } from '../../main/voice/service.ts';

// The test vector of voice/conch-voice/src/devices.rs.
const HELPER_RULE =
  'ACTION!="remove", SUBSYSTEM=="input", KERNEL=="event*", SYMLINK=="input/by-id/usb-Example_Keyboard-event-kbd", RUN+="/usr/bin/setfacl -m u:1000:r $devnode"';

// A fake /dev/input: by-id links to nodes, each a character device or not, and
// a record of every call, so that an open can be seen to be absent.
function fakeFs(links: Record<string, string>, nodes: Record<string, { char: boolean; readable: boolean }>): KeyDeviceFs & { calls: string[] } {
  const calls: string[] = [];
  return {
    calls,
    readdir: (dir) => {
      calls.push(`readdir ${dir}`);
      return Promise.resolve(Object.keys(links));
    },
    readlink: (path) => {
      calls.push(`readlink ${path}`);
      const name = path.slice(BY_ID_DIR.length + 1);
      const target = links[name];
      return target === undefined ? Promise.reject(new Error('EINVAL')) : Promise.resolve(target);
    },
    lstat: (path) => {
      calls.push(`lstat ${path}`);
      const node = nodes[path];
      return node === undefined ? Promise.reject(new Error('ENOENT')) : Promise.resolve({ isCharacterDevice: () => node.char });
    },
    canRead: (path) => {
      calls.push(`access ${path}`);
      return Promise.resolve(nodes[path]?.readable === true);
    },
  };
}

const counter = (): (() => string) => {
  let n = 0;
  return () => `id-${String(++n)}`;
};

describe('the listing', () => {
  it('lists keyboards and mice that resolve to a character device event<N> in /dev/input, and says which can be read', async () => {
    const fs = fakeFs(
      {
        'usb-Example_Keyboard-event-kbd': '../event3',
        'usb-Example_Mouse-event-mouse': '../event5',
        'usb-Example_Pad-event-kbd': '../event7',
        'usb-Example_Pad-if01-event-mouse': '../event8',
        'usb-Example_Mouse-mouse': '../mouse0',
        'usb-Other_Thing-event-joystick': '../event9',
      },
      {
        '/dev/input/event3': { char: true, readable: false },
        '/dev/input/event5': { char: true, readable: true },
        '/dev/input/event7': { char: true, readable: false },
        '/dev/input/event8': { char: true, readable: true },
        '/dev/input/event9': { char: true, readable: true },
      },
    );
    const { devices } = await listKeyDevices({ fs, uid: 1000, newId: counter() });
    expect(devices.map(({ name, kind, readable }) => ({ name, kind, readable }))).toEqual([
      { name: 'usb-Example_Keyboard-event-kbd', kind: 'keyboard', readable: false },
      { name: 'usb-Example_Mouse-event-mouse', kind: 'mouse', readable: true },
      { name: 'usb-Example_Pad-event-kbd', kind: 'keyboard', readable: false },
      { name: 'usb-Example_Pad-if01-event-mouse', kind: 'mouse', readable: true },
    ]);
    expect(new Set(devices.map((d) => d.id)).size).toBe(4);
  });

  it('gives a rule only to a device this user cannot read, and it is the helper’s rule for the same inputs', async () => {
    const fs = fakeFs(
      { 'usb-Example_Keyboard-event-kbd': '../event3', 'usb-Example_Mouse-event-mouse': '../event5' },
      { '/dev/input/event3': { char: true, readable: false }, '/dev/input/event5': { char: true, readable: true } },
    );
    const { devices } = await listKeyDevices({ fs, uid: 1000 });
    const kbd = devices.find((d) => d.kind === 'keyboard');
    expect(kbd?.rule).toEqual({ file: '/etc/udev/rules.d/70-conch-voice.rules', line: HELPER_RULE, reload: KEY_DEVICE_RELOAD, commands: installCommands(HELPER_RULE) });
    expect(devices.find((d) => d.kind === 'mouse')?.rule).toBeUndefined();
    expect(RULES_FILE).toBe('/etc/udev/rules.d/70-conch-voice.rules');
    expect(udevRule('usb-Example_Keyboard-event-kbd', 1000)).toBe(HELPER_RULE);
  });

  it('gives the exact commands that install the rule and apply it now, for the person to run (issue #2632)', () => {
    const file = '/etc/udev/rules.d/70-conch-voice.rules';
    expect(installCommands(HELPER_RULE)).toEqual([
      `{ sudo grep -qsxF -- '${HELPER_RULE}' ${file} || printf '\\n%s\\n' '${HELPER_RULE}' | sudo tee -a ${file} >/dev/null; } && \\`,
      'sudo udevadm control --reload && \\',
      'sudo udevadm trigger --subsystem-match=input --action=change',
    ]);
    // One command: appended only when absent, and reloaded only after it worked.
    const lines = installCommands(HELPER_RULE) ?? [];
    for (const l of lines.slice(0, -1)) expect(l.endsWith(' && \\')).toBe(true);
    // The line goes in single quotes: $devnode stays for udev, and a line that
    // could break out of the quotes gets no commands at all.
    expect(lines[0]).toContain("'ACTION!=");
    expect(installCommands("a'; rm -rf ~; echo '")).toBeNull();
    for (const command of lines) expect(command).not.toMatch(/usermod|pkexec|gpasswd|chmod|chown|GROUP|MODE|uaccess/u);
  });

  // Run for real, against a file of this test's own and with sudo left out:
  // a file whose last line has no newline keeps that line whole, and a second
  // run adds nothing.
  it.skipIf(process.platform === 'win32')('the append starts on a line of its own and happens once', () => {
    const dir = mkdtempSync(join(tmpdir(), 'conch-rule-'));
    try {
      const target = join(dir, 'rules');
      const append = (installCommands(HELPER_RULE)?.[0] ?? '').replaceAll('sudo ', '').replaceAll('/etc/udev/rules.d/70-conch-voice.rules', target).replace(/ && \\$/u, '');
      for (const before of ['', '# mine\n', '# mine, with no newline']) {
        writeFileSync(target, before);
        execFileSync('/bin/sh', ['-c', append]);
        execFileSync('/bin/sh', ['-c', append]);
        const lines = readFileSync(target, 'utf8').split('\n').filter((l) => l !== '');
        expect(lines, before).toEqual([...(before === '' ? [] : [before.trim()]), HELPER_RULE]);
      }
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it.each([
    ['root', 0],
    ['an unknown user', undefined],
  ])('gives no rule for %s', async (_who, uid) => {
    const fs = fakeFs({ 'usb-K-event-kbd': '../event3' }, { '/dev/input/event3': { char: true, readable: false } });
    const { devices } = await listKeyDevices({ fs, uid });
    expect(devices).toHaveLength(1);
    expect(devices[0]?.rule).toBeUndefined();
  });

  it('refuses a name the helper would refuse: it is not listed and has no rule', async () => {
    const bad = ['usb-Evil", RUN+="/bin/sh-event-kbd', 'usb-Evil $devnode-event-kbd', 'usb-Evil\nKERNEL=="*"-event-kbd', 'usb-Evil/../x-event-kbd', 'usb-Evil\\x-event-kbd', 'usb-Evil*-event-kbd', 'usb-Évil-event-kbd', 'usb-Evil\u202e-event-kbd', ' -event-kbd'];
    for (const name of bad) {
      expect(udevRule(name, 1000), name).toBeNull();
      expect(fitForARule(name), name).toBe(false);
    }
    expect(udevRule('usb-0c45:7403_USB#Kbd+a=b@c.d-event-kbd', 1000)).not.toBeNull();
    const links = Object.fromEntries(bad.map((n) => [n, '../event3']));
    const fs = fakeFs({ ...links, 'usb-Good-event-kbd': '../event3' }, { '/dev/input/event3': { char: true, readable: false } });
    expect((await listKeyDevices({ fs, uid: 1000 })).devices.map((d) => d.name)).toEqual(['usb-Good-event-kbd']);
  });

  it('never puts GROUP, MODE, uaccess, the input group or a command in a rule or its words', async () => {
    const fs = fakeFs({ 'usb-K-event-kbd': '../event3' }, { '/dev/input/event3': { char: true, readable: false } });
    const { devices } = await listKeyDevices({ fs, uid: 1000 });
    const line = devices[0]?.rule?.line ?? '';
    for (const word of ['GROUP', 'MODE', 'uaccess', 'OWNER', 'TAG', 'chmod', 'chown']) expect(line, word).not.toContain(word);
    expect(line).toContain('/usr/bin/setfacl -m u:1000:r $devnode');
    const words = [...KEY_DEVICE_DISCLOSURE, ...KEY_DEVICE_RELOAD].join('\n');
    expect(words).not.toMatch(/usermod|pkexec|gpasswd|adduser|input group|\bgroup input\b|-aG/u);
    // The reload words are for the person; the disclosure runs nothing.
    expect(KEY_DEVICE_DISCLOSURE.join('\n')).not.toContain('sudo');
  });

  it('omits a link that resolves outside /dev/input, to a non-character device, or to anything not named event<N>', async () => {
    const fs = fakeFs(
      {
        'a-event-kbd': '../event1',
        'b-outside-event-kbd': '../../etc/event2',
        'c-absolute-event-kbd': '/etc/event3',
        'd-subdir-event-kbd': '../sub/event4',
        'e-notchar-event-kbd': '../event5',
        'f-name-event-kbd': '../mouse0',
        'g-name-event-kbd': '../event6x',
        'h-loop-event-kbd': 'i-loop-event-kbd',
        'i-loop-event-kbd': 'h-loop-event-kbd',
        'j-self-event-kbd': 'j-self-event-kbd',
        'k-missing-event-kbd': '../event99',
        'l-dir-event-kbd': '.',
        'm-prefix-event-kbd': '../xevent1',
      },
      {
        '/dev/input/event1': { char: true, readable: true },
        '/dev/input/event2': { char: true, readable: true },
        '/etc/event3': { char: true, readable: true },
        '/dev/input/sub/event4': { char: true, readable: true },
        '/dev/input/event5': { char: false, readable: true },
        '/dev/input/mouse0': { char: true, readable: true },
        '/dev/input/event6x': { char: true, readable: true },
      },
    );
    expect((await listKeyDevices({ fs })).devices.map((d) => d.name)).toEqual(['a-event-kbd']);
  });

  it('opens nothing: only readdir, readlink, lstat and access reach the file system', async () => {
    const fs = fakeFs({ 'usb-K-event-kbd': '../event3' }, { '/dev/input/event3': { char: true, readable: true } });
    await listKeyDevices({ fs });
    expect(fs.calls).toEqual([`access ${PACKAGED_RULES_FILE}`, 'readdir /dev/input/by-id', 'readlink /dev/input/by-id/usb-K-event-kbd', 'lstat /dev/input/event3', 'access /dev/input/event3']);
    // The seam has no open, read or write to call.
    expect(Object.keys(realKeyDeviceFs).sort()).toEqual(['canRead', 'lstat', 'readdir', 'readlink']);
    for (const f of fs.calls) expect(f).toMatch(/^(readdir|readlink|lstat|access) /u);
  });

  it('opens nothing in main/voice/keydevices.ts: it imports no open, read or process API', () => {
    const src = readFileSync(join(import.meta.dirname, '../../main/voice/keydevices.ts'), 'utf8')
      .split('\n')
      .filter((line) => !line.trimStart().startsWith('//'))
      .join('\n');
    expect(src).not.toMatch(/\b(open|openSync|readFile|readFileSync|createReadStream|createWriteStream|writeFile|spawn|exec|execFile|fork)\b\s*[(,}]/u);
    expect(src).not.toContain('child_process');
  });

  describe('against real directories of links', () => {
    let root: string;
    beforeEach(() => {
      root = mkdtempSync(join(tmpdir(), 'conch-keydev-'));
    });
    afterEach(() => {
      rmSync(root, { recursive: true, force: true });
    });

    it('omits a regular file, a loop and a link out of the directory (a real node is not a character device here)', async () => {
      const input = join(root, 'input');
      const byId = join(input, 'by-id');
      mkdirSync(byId, { recursive: true });
      writeFileSync(join(input, 'event1'), 'x');
      symlinkSync('../event1', join(byId, 'usb-File-event-kbd'));
      symlinkSync('b-event-kbd', join(byId, 'a-event-kbd'));
      symlinkSync('a-event-kbd', join(byId, 'b-event-kbd'));
      symlinkSync('/etc/passwd', join(byId, 'usb-Out-event-kbd'));
      symlinkSync('usb-File-event-kbd', join(byId, 'usb-Chain-event-kbd'));
      expect((await listKeyDevices({ byIdDir: byId, inputDir: input })).devices).toEqual([]);
      // Nothing was changed.
      expect(readdirSync(byId).sort()).toEqual(['a-event-kbd', 'b-event-kbd', 'usb-Chain-event-kbd', 'usb-File-event-kbd', 'usb-Out-event-kbd']);
      expect(statSync(join(input, 'event1')).size).toBe(1);
    });

    it('lists a link whose node is a character device (the lstat of a real one is faked: mknod needs root)', async () => {
      const input = join(root, 'input');
      const byId = join(input, 'by-id');
      mkdirSync(byId, { recursive: true });
      writeFileSync(join(input, 'event1'), 'x');
      symlinkSync('../event1', join(byId, 'usb-File-event-kbd'));
      const fs: KeyDeviceFs = { ...realKeyDeviceFs, lstat: () => Promise.resolve({ isCharacterDevice: () => true }) };
      const { devices } = await listKeyDevices({ fs, byIdDir: byId, inputDir: input, uid: 1000 });
      expect(devices.map((d) => [d.name, d.readable])).toEqual([['usb-File-event-kbd', true]]);
    });

    it('an absent by-id directory is an empty list; another failure is thrown', async () => {
      expect(await listKeyDevices({ byIdDir: join(root, 'nope'), inputDir: root, packagedRulesFile: join(root, 'no-rule') })).toEqual({ devices: [], packagedRule: false });
      writeFileSync(join(root, 'rule'), '# rule\n');
      expect(await listKeyDevices({ byIdDir: join(root, 'nope'), inputDir: root, packagedRulesFile: join(root, 'rule') })).toEqual({ devices: [], packagedRule: true });
      writeFileSync(join(root, 'file'), 'x');
      await expect(listKeyDevices({ byIdDir: join(root, 'file'), inputDir: root })).rejects.toThrow();
    });
  });

  // Issue #2656: the .deb's rule tags keyboards and mice uaccess. Where it is
  // installed, a device still unreadable needs a new login or a replug, so
  // no rule, command or sudo is handed out; where it is not, the per-device
  // rule stays as the fallback.
  it('with the packaged rule installed, says so and gives no device a rule', async () => {
    const links = { 'usb-Example_Keyboard-event-kbd': '../event3', 'usb-Example_Mouse-event-mouse': '../event5' };
    const nodes = { '/dev/input/event3': { char: true, readable: false }, '/dev/input/event5': { char: true, readable: true } };
    const installed = await listKeyDevices({ fs: fakeFs(links, { ...nodes, [PACKAGED_RULES_FILE]: { char: false, readable: true } }), uid: 1000 });
    expect(installed.packagedRule).toBe(true);
    expect(installed.devices.map((d) => [d.name, d.readable, d.rule])).toEqual([
      ['usb-Example_Keyboard-event-kbd', false, undefined],
      ['usb-Example_Mouse-event-mouse', true, undefined],
    ]);
    const absent = await listKeyDevices({ fs: fakeFs(links, nodes), uid: 1000 });
    expect(absent.packagedRule).toBe(false);
    expect(absent.devices[0]?.rule?.line).toBe(HELPER_RULE);
    // A failing access is "not installed", never a throw.
    const failing = { ...fakeFs(links, nodes), canRead: (path: string) => (path === PACKAGED_RULES_FILE ? Promise.reject(new Error('EIO')) : Promise.resolve(false)) };
    expect((await listKeyDevices({ fs: failing, uid: 1000 })).packagedRule).toBe(false);
  });

  // The packaged path is the one scripts/desktop-deb.sh installs, and the file
  // is the one in desktop/build/deb/: input event nodes only, keyboards and
  // mice only, TAG+="uaccess" and nothing else (scripts/desktop-deb-test.sh
  // pins the same in the built package).
  it('the packaged rule file is the one the .deb installs, and grants only uaccess on keyboard and mouse event nodes', () => {
    const repo = join(import.meta.dirname, '../../..');
    expect(PACKAGED_RULES_FILE).toBe('/usr/lib/udev/rules.d/70-conch-push-to-talk.rules');
    expect(readFileSync(join(repo, 'scripts/desktop-deb.sh'), 'utf8')).toContain(
      'install -m 00644 desktop/build/deb/70-conch-push-to-talk.rules "$stage/usr/lib/udev/rules.d/70-conch-push-to-talk.rules"',
    );
    const text = readFileSync(join(repo, 'desktop/build/deb/70-conch-push-to-talk.rules'), 'utf8');
    const rules = text.split('\n').map((l) => l.trim()).filter((l) => l !== '' && !l.startsWith('#'));
    expect(rules).toEqual([
      'SUBSYSTEM=="input", KERNEL=="event*", ENV{ID_INPUT_KEYBOARD}=="1", TAG+="uaccess"',
      'SUBSYSTEM=="input", KERNEL=="event*", ENV{ID_INPUT_MOUSE}=="1", TAG+="uaccess"',
    ]);
    for (const word of ['MODE', 'GROUP', 'OWNER', 'RUN', 'PROGRAM', 'IMPORT', 'input group']) expect(rules.join('\n'), word).not.toContain(word);
    // It must sort after 60-input-id.rules (which sets ID_INPUT_KEYBOARD and
    // ID_INPUT_MOUSE) and before 73-seat-late.rules (which applies uaccess).
    const name = PACKAGED_RULES_FILE.slice(PACKAGED_RULES_FILE.lastIndexOf('/') + 1);
    expect([name, '60-input-id.rules', '73-seat-late.rules'].sort()).toEqual(['60-input-id.rules', name, '73-seat-late.rules']);
  });

  it('lists at most 64 devices', async () => {
    const links: Record<string, string> = {};
    const nodes: Record<string, { char: boolean; readable: boolean }> = {};
    for (let i = 0; i < 100; i++) {
      links[`usb-${String(i).padStart(3, '0')}-event-kbd`] = `../event${String(i)}`;
      nodes[`/dev/input/event${String(i)}`] = { char: true, readable: true };
    }
    expect((await listKeyDevices({ fs: fakeFs(links, nodes) })).devices).toHaveLength(64);
  });
});

describe('what the save takes', () => {
  it('keys.device is a by-id path of a name fit for a rule; bindings take codes 1..767 and stay out of the device-save route', () => {
    expect([...SAVE_KEYS]).toEqual([...PAGE_SAVE_KEYS, 'keys.device', 'keys.talk', 'keys.mute']);
    for (const k of ['keys.device', 'keys.talk', 'keys.mute']) expect(isPageSaveKey(k), k).toBe(false);
    for (const v of ['/dev/input/by-id/usb-K-event-kbd', '/dev/input/by-id/usb-0c45:7403_USB#Kbd+a=b@c.d-event-mouse']) expect(saveValueFits('keys.device', v), v).toBe(true);
    for (const v of ['', '/dev/input/event3', '/dev/input/by-id/', '/dev/input/by-id/../event3', '/dev/input/by-id/a/b', '/dev/input/by-id/a"b', '/dev/input/by-id/a\\b', '/dev/input/by-id/a\nb', ' /dev/input/by-id/a', '/dev/input/by-id/a ', '/etc/passwd', 'usb-K-event-kbd', '--help', '/dev/input/by-id/é', `/dev/input/by-id/${'x'.repeat(201)}`]) {
      expect(saveValueFits('keys.device', v), v).toBe(false);
    }
    for (const v of ['1', '30', '275', '767']) expect(saveValueFits('keys.talk', v), v).toBe(true);
    for (const v of ['0', '768', '-1', '01', '1.5', '1e2', ' 5', '5 ', 'KEY_F13', '', '0x10', '+5', '99999']) expect(saveValueFits('keys.talk', v), v).toBe(false);
    expect(saveValueFits('keys.mute', '30')).toBe(true);
    expect(saveValueFits('keys.mute', 'mouse:5')).toBe(true);
    expect(saveValueFits('keys.mute', '768')).toBe(false);
    expect(saveValueFits('keys.deafen', '30')).toBe(false);
  });
});

// ---------------------------------------------------------- the service

class Identity implements VoiceIdentity {
  readonly profileId = 'p1';
  readonly configDir = '/nonexistent/config/p1';
  readonly keysDir = '/nonexistent/config';
  readonly principalId = 7;
  signedIn = true;
  credential(): null {
    return null;
  }
  current(): boolean {
    return this.signedIn;
  }
}

class FakeOneShot {
  calls: [string, string, string][] = [];
  answers: VoiceSaveResult[] = [];
  gate: Promise<void> | null = null;
  devices(): Promise<never> {
    return Promise.reject(new Error('unused'));
  }
  async save(configDir: string, key: string, value: string): Promise<VoiceSaveResult> {
    this.calls.push([configDir, key, value]);
    if (this.gate !== null) await this.gate;
    return this.answers.shift() ?? { ok: true };
  }
  // Which of the two one-replacement saves each call was.
  together: ('mute' | 'talk')[] = [];
  saveMuteBinding(configDir: string, device: string, code: string): Promise<VoiceSaveResult> {
    this.together.push('mute');
    return this.save(configDir, device, code);
  }
  saveTalkBinding(configDir: string, device: string, code: string): Promise<VoiceSaveResult> {
    this.together.push('talk');
    return this.save(configDir, device, code);
  }
  cancel(): Promise<void> {
    return Promise.resolve();
  }
}

const noSupervisor = {
  state: { status: 'idle' as const },
  subscribe: () => () => undefined,
  start: () => Promise.reject(new Error('unused')),
  stop: () => Promise.resolve(),
  setMute: () => Promise.reject(new Error('unused')),
  setDeafen: () => Promise.reject(new Error('unused')),
  setDevices: () => Promise.reject(new Error('unused')),
  setTalkMode: () => Promise.reject(new Error('unused')),
};

describe('saving the binding', () => {
  let one: FakeOneShot;
  let logs: string[];
  let id: Identity;
  let svc: VoiceService;
  const fs = (): KeyDeviceFs =>
    fakeFs({ 'usb-Example_Keyboard-event-kbd': '../event3', 'usb-Mouse-event-mouse': '../event5' }, { '/dev/input/event3': { char: true, readable: false }, '/dev/input/event5': { char: true, readable: true } });
  beforeEach(() => {
    one = new FakeOneShot();
    logs = [];
    id = new Identity();
    svc = new VoiceService({ locked: () => false, supervisor: noSupervisor, oneShot: one, identity: () => Promise.resolve(id), log: (l) => logs.push(l), keyDevices: { fs: fs(), uid: 1000, newId: counter() } });
  });

  const listed = async (): Promise<string> => {
    const r = await svc.keyDevices();
    if (!r.ok) throw new Error('no list');
    return r.devices[0]?.id ?? '';
  };

  it('lists with the disclosure, and the ids belong to the current listing', async () => {
    const r = await svc.keyDevices();
    expect(r.ok && r.disclosure).toEqual(KEY_DEVICE_DISCLOSURE);
    expect(r.ok && r.packagedRule).toBe(false);
    expect(r.ok && r.devices.map((d) => d.id)).toEqual(['id-1', 'id-2']);
  });

  it('is refused with update-pending, and runs nothing, after the install was replaced (issue #1600)', async () => {
    const replaced = new VoiceService({ locked: () => false,
      supervisor: noSupervisor,
      oneShot: one,
      identity: () => Promise.resolve(id),
      log: (l) => logs.push(l),
      keyDevices: { fs: fs(), uid: 1000, newId: counter() },
      updated: () => true,
    });
    const r = await replaced.keyDevices();
    if (!r.ok) throw new Error('no list');
    expect(await replaced.saveTalkBinding({ deviceId: r.devices[0]?.id ?? '', code: 275 })).toEqual({ ok: false, error: 'update-pending' });
    expect(one.calls).toEqual([]);
  });

  // Issue #2632: the keys are the computer's. The device and the talk key go
  // in one run, to the key directory and never to the profile's own.
  it('saves the talk device and key together in the computer\'s key directory', async () => {
    const deviceId = await listed();
    expect(await svc.saveTalkBinding({ deviceId, code: 275 })).toEqual({ ok: true });
    expect(one.calls).toEqual([
      ['/nonexistent/config', '/dev/input/by-id/usb-Example_Keyboard-event-kbd', '275'],
    ]);
    expect(one.together).toEqual(['talk']);
  });

  it('saves a Linux mute device and binding together in the same directory, by the guarded mute save', async () => {
    const deviceId = await listed();
    expect(await svc.saveTalkBinding({ deviceId, code: 30, binding: 'mute' })).toEqual({ ok: true });
    expect(one.calls).toEqual([
      ['/nonexistent/config', '/dev/input/by-id/usb-Example_Keyboard-event-kbd', '30'],
    ]);
    expect(one.together).toEqual(['mute']);
  });

  it('a refused talk save is reported, and nothing else is run', async () => {
    const deviceId = await listed();
    one.answers = [{ ok: false, error: 'timed-out' }];
    expect(await svc.saveTalkBinding({ deviceId, code: 275 })).toEqual({ ok: false, error: 'timed-out', failed: 'talk' });
    expect(one.calls).toHaveLength(1);
  });

  it.each([
    ['an id never listed', 'nope', 275],
    ['an id from a path', '/dev/input/by-id/usb-Example_Keyboard-event-kbd', 275],
    ['the empty id', '', 275],
    ['code 0', 'id-1', 0],
    ['code 768', 'id-1', 768],
    ['a fraction', 'id-1', 1.5],
    ['NaN', 'id-1', Number.NaN],
    ['a string code', 'id-1', '275' as unknown as number],
  ])('refuses %s and runs nothing', async (_why, deviceId, code) => {
    await listed();
    expect(await svc.saveTalkBinding({ deviceId, code })).toEqual({ ok: false, error: 'invalid' });
    expect(one.calls).toEqual([]);
  });

  it('an id is good only for its own listing', async () => {
    const old = await listed();
    expect(old).toBe('id-1');
    await svc.keyDevices();
    expect(await svc.saveTalkBinding({ deviceId: old, code: 30 })).toEqual({ ok: false, error: 'invalid' });
    expect(await svc.saveTalkBinding({ deviceId: 'id-3', code: 30 })).toEqual({ ok: true });
  });

  it('an id does not survive a teardown', async () => {
    const deviceId = await listed();
    await svc.teardown();
    expect(await svc.saveTalkBinding({ deviceId, code: 30 })).toEqual({ ok: false, error: 'invalid' });
  });

  it.each(['talk', 'mute'] as const)('cancels a %s save overtaken by teardown', async (binding) => {
    const deviceId = await listed();
    let open: () => void = () => undefined;
    one.gate = new Promise<void>((resolve) => { open = resolve; });
    const save = svc.saveTalkBinding({ deviceId, code: 30, ...(binding === 'mute' ? { binding } : {}) });
    await vi.waitFor(() => { expect(one.calls).toHaveLength(1); });
    await svc.teardown();
    open();
    expect(await save).toEqual({ ok: false, error: 'cancelled' });
  });

  it('is not-signed-in without an identity, and one save at a time', async () => {
    const deviceId = await listed();
    const none = new VoiceService({ locked: () => false, supervisor: noSupervisor, oneShot: one, identity: () => Promise.resolve(null), log: () => undefined, keyDevices: { fs: fs(), newId: counter() } });
    await none.keyDevices();
    expect(await none.saveTalkBinding({ deviceId: 'id-1', code: 30 })).toEqual({ ok: false, error: 'not-signed-in' });
    let open: () => void = () => undefined;
    one.gate = new Promise<void>((resolve) => {
      open = resolve;
    });
    const first = svc.saveTalkBinding({ deviceId, code: 30 });
    expect(await svc.saveTalkBinding({ deviceId, code: 31 })).toEqual({ ok: false, error: 'busy' });
    open();
    expect(await first).toEqual({ ok: true });
  });

  it('the page cannot reach keys.* through saveDevice', async () => {
    for (const key of ['keys.device', 'keys.talk'] as const) {
      expect(await svc.saveDevice({ key: key as never, value: key === 'keys.talk' ? '30' : '/dev/input/by-id/usb-K-event-kbd' })).toEqual({ ok: false, error: 'invalid' });
    }
    expect(one.calls).toEqual([]);
  });

  it('writes no device name or path to a log line (canary)', async () => {
    const throwing: KeyDeviceFs = { ...fs(), readdir: () => Promise.reject(new Error('EACCES /dev/input/by-id/usb-Canary_Name-event-kbd')) };
    const bad = new VoiceService({ locked: () => false, supervisor: noSupervisor, oneShot: one, identity: () => Promise.resolve(id), log: (l) => logs.push(l), keyDevices: { fs: throwing } });
    expect(await bad.keyDevices()).toEqual({ ok: false, error: 'failed' });
    const deviceId = await listed();
    one.answers = [{ ok: false, error: 'failed' }];
    await svc.saveTalkBinding({ deviceId, code: 275 });
    expect(logs.join('\n')).not.toMatch(/Canary|Example_Keyboard|\/dev\/input/u);
  });
});

// ---------------------------------------------------------- nothing privileged

describe('nothing privileged is run', () => {
  const walk = (dir: string): string[] =>
    readdirSync(dir, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(join(dir, e.name)) : e.name.endsWith('.ts') ? [join(dir, e.name)] : []));
  const files = walk(join(import.meta.dirname, '../../main'));

  it('only spawn.ts and the supervisor import child_process, and no shell is used', () => {
    const importers = files.filter((f) => /from 'node:child_process'|from 'child_process'|require\('child_process'\)/u.test(readFileSync(f, 'utf8'))).map((f) => f.slice(f.lastIndexOf('/main/') + 6));
    expect(importers.sort()).toEqual(['voice/spawn.ts', 'voice/supervisor.ts']);
    for (const f of files) {
      const src = readFileSync(f, 'utf8');
      expect(src, f).not.toMatch(/\bshell\s*:\s*(true|'|")/u);
      expect(src, f).not.toMatch(/\bexecSync\b|\bexecFileSync\b|\bspawnSync\b/u);
    }
  });

  it('no spawn call names sudo, pkexec, setfacl, usermod, udevadm or a shell', () => {
    for (const f of files) {
      const src = readFileSync(f, 'utf8');
      for (const m of src.matchAll(/\b(?:spawn|nodeSpawn|execFile|exec|fork)\s*\(([^)]*)\)/gu)) {
        expect(m[1], `${f}: ${m[0]}`).not.toMatch(/sudo|pkexec|setfacl|usermod|udevadm|gpasswd|\/bin\/(?:ba)?sh|'sh'|"sh"/u);
      }
    }
  });

  it('the privileged words appear in main only as the text of the rule and its reload instructions', () => {
    for (const f of files) {
      const src = readFileSync(f, 'utf8');
      if (!/sudo|pkexec|usermod|udevadm|setfacl/u.test(src)) continue;
      expect(f.endsWith('/voice/keydevices.ts'), f).toBe(true);
    }
  });
});

// W3-B: Windows has no device path or background input on this bridge.
describe('Windows talk binding configuration', () => {
  const make = (identity: () => Promise<VoiceIdentity | null> = () => Promise.resolve(new Identity())) => {
    const one = new FakeOneShot();
    const svc = new VoiceService({ platform: 'win32', locked: () => false, supervisor: noSupervisor, oneShot: one, identity, log: () => undefined });
    return { one, svc };
  };
  it('saves Mouse 5 with the production identity fence without reading a bearer, and fences session loss', async () => {
    const session = new Session();
    session.setOrigin('https://conch.example.org');
    session.adopt('conch_test_token');
    const credential = vi.spyOn(session, 'voiceCredential');
    // The same token-free initialization and current check as activationFactory.
    const activation = {
      voiceGeneration: () => session.signedIn && session.origin !== null ? session.generation : null,
      voiceCredential: () => session.voiceCredential(),
      voiceCurrent: (generation: number) => session.generation === generation,
    };
    const { one, svc } = make(() => Promise.resolve(createVoiceIdentity(activation, () => true, {
      profileId: 'p1', configDir: '/nonexistent/config/p1', keysDir: '/nonexistent/config', principalId: 7,
    })));
    expect(await svc.saveTalkBinding({ windowsCode: 'Mouse5', generation: 0 })).toEqual({ ok: true });
    expect(one.calls).toEqual([['/nonexistent/config', 'keys.talk', 'mouse:5']]);
    let release: () => void = () => undefined;
    one.gate = new Promise<void>((resolve) => { release = resolve; });
    const pending = svc.saveTalkBinding({ windowsCode: 'Mouse5', generation: 0 });
    await vi.waitFor(() => { expect(one.calls).toHaveLength(2); });
    session.forget();
    release();
    expect(await pending).toEqual({ ok: false, error: 'cancelled' });
    expect(await svc.saveTalkBinding({ windowsCode: 'Mouse5', generation: 0 })).toEqual({ ok: false, error: 'cancelled' });
    expect(one.calls).toHaveLength(2);
    expect(credential).not.toHaveBeenCalled();
  });
  it.each([undefined, 'mute'] as const)('saves the translated Windows binding (%s) without a Linux device', async (binding) => {
    const { one, svc } = make();
    expect(await svc.keyDevices()).toEqual({ ok: true, platform: 'win32', devices: [], disclosure: [] });
    expect(await svc.saveTalkBinding({ windowsCode: 'ControlRight', generation: 0, ...(binding === undefined ? {} : { binding }) })).toEqual({ ok: true });
    expect(one.calls).toEqual([['/nonexistent/config', `keys.${binding ?? 'talk'}`, 'sc:0xE0,0x1D']]);
  });
  it('refuses stale generations, raw text, Linux forms and concurrent saves', async () => {
    const { one, svc } = make();
    for (const request of [{ windowsCode: 'Mouse5', generation: 1 }, { windowsCode: 'private text', generation: 0 }, { deviceId: 'abc', code: 30 }]) {
      expect(await svc.saveTalkBinding(request)).toEqual({ ok: false, error: 'invalid' });
    }
    expect(one.calls).toEqual([]);
    let release: () => void = () => undefined;
    one.gate = new Promise<void>((resolve) => { release = resolve; });
    const pending = svc.saveTalkBinding({ windowsCode: 'Mouse5', generation: 0 });
    expect(await svc.saveTalkBinding({ windowsCode: 'KeyA', generation: 0 })).toEqual({ ok: false, error: 'busy' });
    release();
    expect(await pending).toEqual({ ok: true });
  });
  it('a leave or profile teardown while waiting for identity prevents the write', async () => {
    for (const teardown of [false, true]) {
      let identify: (id: VoiceIdentity) => void = () => undefined;
      const identity = new Promise<VoiceIdentity>((resolve) => { identify = resolve; });
      const { one, svc } = make(() => identity);
      const pending = svc.saveTalkBinding({ windowsCode: 'KeyA', generation: 0 });
      if (teardown) await svc.teardown(); else await svc.leave();
      identify(new Identity());
      expect(await pending).toEqual({ ok: false, error: 'cancelled' });
      expect(one.calls).toEqual([]);
    }
  });
  it('identity loss during the write never reports success', async () => {
    const id = new Identity();
    const { one, svc } = make(() => Promise.resolve(id));
    let release: () => void = () => undefined;
    one.gate = new Promise<void>((resolve) => { release = resolve; });
    const pending = svc.saveTalkBinding({ windowsCode: 'Mouse4', generation: 0 });
    await vi.waitFor(() => { expect(one.calls).toHaveLength(1); });
    id.signedIn = false;
    release();
    expect(await pending).toEqual({ ok: false, error: 'cancelled' });
  });
});
