// The talk key's name (issue #2767): one for the computer, on every server,
// and none wherever main is not certain of it. The stand-in for the helper
// replaces voice.toml in a real key directory, as `config set-talk-binding`,
// `set-mute-binding` and `set` do, and reads it as `config get` does.
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { NativeVoiceView, VoiceSaveResult } from '../../../web/src/platform/desktop/bridge.ts';
import { snapshotVoiceKeys } from '../../main/profiles/files.ts';
import type { TalkBindingRead } from '../../main/voice/oneshot.ts';
import { VoiceService, type VoiceIdentity, type VoiceSupervisor } from '../../main/voice/service.ts';
import type { VoiceState } from '../../main/voice/supervisor.ts';
import { fingerprint, labelForBinding, TalkKeyName } from '../../main/voice/talk-key-name.ts';

let root: string;
let logs: string[];
const file = () => join(root, 'voice.toml');
const log = (line: string) => { logs.push(line); };

beforeEach(() => {
  root = mkdtempSync(join(tmpdir(), 'conch-talk-key-'));
  logs = [];
});
afterEach(() => { rmSync(root, { recursive: true, force: true }); });

// outside is another program's save: a new file in the old one's place.
function outside(text: string): void {
  writeFileSync(`${file()}.tmp`, text);
  renameSync(`${file()}.tmp`, file());
}

// binding writes a talk key as a person or another program would.
const binding = (talk: string) => { outside(`[keys]\ntalk = ${talk}\n`); };

class Helper {
  talk = '';
  mute = '';
  answer: VoiceSaveResult = { ok: true };
  // Runs once a save is written, before it is answered.
  after: () => void = () => undefined;
  private write(change: () => void): Promise<VoiceSaveResult> {
    if (this.answer.ok) {
      change();
      outside(`[keys]\ntalk = ${this.talk}\nmute = ${this.mute}\n`);
    }
    this.after();
    return Promise.resolve(this.answer);
  }
  reads = 0;
  // What `config get` says instead of reading the file.
  says: TalkBindingRead | null = null;
  // Runs once the file is read, before it is answered.
  reading: () => void | Promise<void> = () => undefined;
  read = async (dir: string): Promise<TalkBindingRead> => {
    this.reads++;
    expect(dir).toBe(root);
    const talk = this.says === null ? /^talk = (.+)$/mu.exec(readFileSync(file(), 'utf8'))?.[1] : undefined;
    await this.reading();
    return this.says ?? { ok: true, ...(talk === undefined ? {} : { binding: talk }) };
  };
  devices = () => Promise.resolve({ ok: false, error: 'failed' } as const);
  save = (_dir: string, key: string, value: string) => this.write(() => { this[key === 'keys.mute' ? 'mute' : 'talk'] = value; });
  saveTalkBinding = (_dir: string, _device: string, code: string) => this.write(() => { this.talk = code; });
  saveMuteBinding = (_dir: string, _device: string, code: string) => this.write(() => { this.mute = code; });
  cancel = () => Promise.resolve();
}

class FakeSupervisor implements VoiceSupervisor {
  state: VoiceState = { status: 'idle' };
  private generation = 0;
  private readonly listeners = new Set<(s: VoiceState) => void>();
  private set(s: VoiceState): void {
    this.state = s;
    for (const l of this.listeners) l(s);
  }
  subscribe(l: (s: VoiceState) => void): () => void {
    this.listeners.add(l);
    return () => this.listeners.delete(l);
  }
  start(): Promise<VoiceState> {
    this.set({ status: 'running', generation: ++this.generation, helper: { version: 2, helperVersion: '1.2.3', phase: 'connected', capture: 'on', playback: 'on', transmitting: false, muted: false, deafened: false, blocked: [], talkMode: 'push_to_talk', ptt: 'ready' } });
    return Promise.resolve(this.state);
  }
  stop(): Promise<void> {
    this.set({ status: 'idle' });
    return Promise.resolve();
  }
  setMute = () => Promise.resolve({ ok: true } as const);
  setDeafen = () => Promise.resolve({ ok: true } as const);
  setDevices = () => Promise.resolve({ ok: true } as const);
  setTalkMode = () => Promise.resolve({ ok: true } as const);
}

type Platform = 'linux' | 'win32';

// One run of the app: its voice service, on whichever server is switched to.
async function app(platform: Platform = 'linux', setUp: (helper: Helper) => void = () => undefined) {
  const helper = new Helper();
  const talkKey = new TalkKeyName(root, helper.read, log);
  let server = 'a';
  const identity = (): Promise<VoiceIdentity> => {
    const mine = server;
    return Promise.resolve({
      profileId: mine, configDir: join(root, mine), keysDir: root, principalId: 7,
      credential: () => ({ origin: `https://${mine}.example.org`, token: 'conch_test' }), current: () => server === mine,
    });
  };
  const service = new VoiceService({
    platform, locked: () => false, supervisor: new FakeSupervisor(), oneShot: helper, identity, log, talkKey,
    muteKey: { blocked: () => false, snapshot: snapshotVoiceKeys, watch: () => () => undefined },
    keyDevices: {
      newId: () => 'keyboard',
      fs: {
        readdir: () => Promise.resolve(['test-event-kbd']),
        readlink: () => Promise.resolve('/dev/input/event1'),
        lstat: () => Promise.resolve({ isCharacterDevice: () => true }),
        canRead: () => Promise.resolve(true),
      },
    },
  });
  const views: NativeVoiceView[] = [];
  service.subscribe((v) => { views.push(v); });
  setUp(helper);
  // As app.ts does once at the start.
  await talkKey.refresh();
  // named waits until the view says what the helper answered.
  const named = () => vi.waitFor(() => { expect(service.state().talkKey?.state).not.toBe('unknown'); });
  return {
    helper, service, views, talkKey, named,
    leaveFor: (to: string) => { server = to; },
    switchTo: async (to: string) => {
      server = to;
      await service.teardown();
    },
    join: () => service.join({ channel: 'general', muted: false, deafened: false }),
    save: async (key: number | string, binding: 'talk' | 'mute' = 'talk') => {
      if (platform === 'linux') await service.keyDevices();
      const which = binding === 'mute' ? { binding } : {};
      const saved = await service.saveTalkBinding(typeof key === 'number' ? { deviceId: 'keyboard', code: key, ...which } : { windowsCode: key, generation: service.state().generation, ...which });
      // The save does not wait for the read, which the service itself starts.
      await named();
      return saved;
    },
  };
}

describe('a key set on server A', () => {
  it.each<[Platform, number | string, string]>([
    ['linux', 97, 'Right Ctrl'],
    ['linux', 275, 'Mouse 4'],
    ['linux', 276, 'Mouse 5'],
    ['win32', 'ControlRight', 'Right Ctrl'],
    ['win32', 'Mouse5', 'Mouse 5'],
  ])('is named on server B and after a restart (%s, %s)', async (platform, key, label) => {
    const first = await app(platform);
    expect(first.service.state().talkKey).toBeUndefined();
    expect(await first.save(key)).toEqual({ ok: true });
    // The open page is told without asking.
    expect(first.views.at(-1)?.talkKey).toEqual({ saved: label });
    await first.switchTo('b');
    expect(first.service.state().talkKey).toEqual({ saved: label });
    expect((await first.join()).talkKey).toEqual({ saved: label, session: label });
    expect(first.views.at(-1)?.talkKey).toEqual({ saved: label, session: label });

    const second = await app(platform);
    expect(second.service.state().talkKey).toEqual({ saved: label });
    expect((await second.join()).talkKey).toEqual({ saved: label, session: label });
    expect(logs.join('\n')).not.toContain(label);
  });

  it('is named also when the switch overtakes the save', async () => {
    const a = await app();
    a.helper.after = () => { a.leaveFor('b'); };
    expect(await a.save(97)).toEqual({ ok: false, error: 'cancelled' });
    expect(a.service.state().talkKey).toEqual({ saved: 'Right Ctrl' });
  });
});

describe('the running session', () => {
  it('keeps its own key’s name after a save, and has the new one after the next join', async () => {
    const a = await app();
    await a.save(97);
    await a.join();
    await a.save(276);
    expect(a.service.state().talkKey).toEqual({ saved: 'Mouse 5', session: 'Right Ctrl' });
    await a.service.leave();
    expect(a.service.state().talkKey).toEqual({ saved: 'Mouse 5' });
    expect((await a.join()).talkKey).toEqual({ saved: 'Mouse 5', session: 'Mouse 5' });
  });

  it('keeps its name when the file changes outside the app, and the next one has its own', async () => {
    const a = await app();
    await a.save(97);
    await a.join();
    outside('[keys]\ntalk = 30\n');
    expect(a.service.state().talkKey).toEqual({ session: 'Right Ctrl', state: 'unknown' });
    await a.service.leave();
    await a.join();
    await a.named();
    expect(a.service.state().talkKey).toEqual({ saved: 'A', session: 'A' });
  });
});

describe('a key set before the app ever started, or in a terminal', () => {
  it.each<[Platform, string, string]>([
    ['linux', '97', 'Right Ctrl'],
    ['linux', '276', 'Mouse 5'],
    ['win32', 'sc:0xE0,0x1D', 'Right Ctrl'],
    ['win32', 'sc:0x3B', 'F1'],
    ['win32', 'mouse:4', 'Mouse 4'],
  ])('is named from the start (%s, %s)', async (platform, talk, label) => {
    binding(talk);
    const a = await app(platform);
    expect(a.views.at(-1)?.talkKey).toEqual({ saved: label });
    await a.switchTo('b');
    expect((await a.join()).talkKey).toEqual({ saved: label, session: label });
    expect(a.helper.reads).toBe(1);
    expect(logs.filter((l) => l.includes('config get'))).toEqual(['voice: config get: read']);
    expect(logs.join('\n')).not.toContain(label);
    expect(logs.join('\n')).not.toContain(talk);
  });

  it('is asked again for the next session once it changed, and not otherwise', async () => {
    binding('97');
    const a = await app();
    await a.join();
    await a.service.leave();
    expect(a.helper.reads).toBe(1);
    binding('276');
    expect(a.service.state().talkKey).toEqual({ state: 'unknown' });
    await a.join();
    await a.named();
    expect(a.helper.reads).toBe(2);
    expect(a.views.at(-1)?.talkKey).toEqual({ saved: 'Mouse 5', session: 'Mouse 5' });
  });

  it('is named when the helper answers after the join', async () => {
    let answer: () => void = () => undefined;
    const a = await app();
    binding('97');
    a.helper.reading = () => new Promise<void>((resolve) => { answer = resolve; });
    expect((await a.join()).talkKey).toEqual({ state: 'unknown' });
    answer();
    await a.named();
    expect(a.views.at(-1)?.talkKey).toEqual({ saved: 'Right Ctrl', session: 'Right Ctrl' });
    expect(a.helper.reads).toBe(1);
  });
});

describe('a key main is not sure of has no name', () => {
  const refused: TalkBindingRead = { ok: false, error: 'refused' };
  it.each<[string, () => void, TalkBindingRead | null, object | undefined]>([
    ['changed', () => { binding('30'); }, null, { saved: 'A' }],
    ['removed', () => { rmSync(file()); }, null, undefined],
    ['open to others', () => { chmodSync(file(), 0o666); }, refused, { state: 'refused' }],
    ['a link', () => {
      renameSync(file(), join(root, 'real.toml'));
      symlinkSync('real.toml', file());
    }, refused, { state: 'refused' }],
    ['a directory', () => {
      rmSync(file());
      mkdirSync(file());
    }, refused, { state: 'refused' }],
    ['oversized', () => { outside(readFileSync(file(), 'utf8') + '#'.repeat(70_000)); }, null, { saved: 'Right Ctrl' }],
  ])('until it is asked for again, when voice.toml is %s outside the app', async (_name, change, says, then) => {
    const a = await app();
    await a.save(97);
    change();
    a.helper.says = says;
    const now = then === undefined ? undefined : { state: 'unknown' };
    expect(a.service.state().talkKey).toEqual(now);
    // The page asks for the devices as Voice options open: it is told then,
    // and again when the helper has answered.
    a.views.length = 0;
    const { reads } = a.helper;
    await a.service.devices();
    expect(a.views[0]?.talkKey).toEqual(now);
    await a.named();
    expect(a.views.map((v) => v.talkKey)).toEqual(then === undefined ? [undefined] : [now, then]);
    expect(a.helper.reads).toBe(reads + (then === undefined ? 0 : 1));
    // Opened again: only a refused file is asked for again.
    await a.service.devices();
    await a.talkKey.refresh();
    expect(a.views.at(-1)?.talkKey).toEqual(then);
    if (says === null) expect(a.helper.reads).toBe(reads + (then === undefined ? 0 : 1));
  });

  it('until its directory is put right, when that was why the helper refused', async () => {
    binding('97');
    const a = await app('linux', (helper) => { helper.says = refused; });
    expect(a.service.state().talkKey).toEqual({ state: 'refused' });
    // The file itself is the same one all along.
    a.helper.says = null;
    await a.service.devices();
    await vi.waitFor(() => { expect(a.views.at(-1)?.talkKey).toEqual({ saved: 'Right Ctrl' }); });
    expect(a.helper.reads).toBe(2);
  });

  it.each<[string, TalkBindingRead | null, string, object | undefined]>([
    ['the file is refused', { ok: false, error: 'refused' }, '97', { state: 'refused' }],
    ['the key has no row', null, '700', { state: 'unnamed' }],
    ['no key is set', { ok: true }, '97', undefined],
    ['the helper is too slow', { ok: false, error: 'timed-out' }, '97', { state: 'unknown' }],
    ['there is no helper', { ok: false, error: 'not-installed' }, '97', { state: 'unknown' }],
  ])('when %s', async (_name, says, talk, want) => {
    binding(talk);
    const a = await app('linux', (helper) => { helper.says = says; });
    expect(a.service.state().talkKey).toEqual(want);
    expect(a.views.map((v) => v.talkKey)).toEqual([want]);
    // Only a refused file or a run that failed is tried again, at the next cause.
    await a.talkKey.refresh();
    expect(a.helper.reads).toBe(says?.ok === false ? 2 : 1);
  });

  it('when the file is replaced while the helper reads it', async () => {
    binding('97');
    const a = await app('linux', (helper) => { helper.reading = () => { binding('276'); }; });
    expect(a.service.state().talkKey).toEqual({ state: 'unknown' });
    expect(a.helper.reads).toBe(1);
    a.helper.reading = () => undefined;
    await a.talkKey.refresh();
    expect(a.service.state().talkKey).toEqual({ saved: 'Mouse 5' });
  });
});

it('an answer about another file is not kept for the one before it', async () => {
  binding('97');
  // Replaced before the helper opens it, and put back once it has answered.
  const name = new TalkKeyName(root, () => {
    binding('276');
    return Promise.resolve({ ok: true, binding: '276' });
  }, log);
  await name.refresh();
  binding('97');
  expect(name.saved()).toEqual({ state: 'unknown' });
});

it('a save during a read is answered by one more read after it', async () => {
  let answer: () => void = () => undefined;
  binding('97');
  const helper = new Helper();
  helper.reading = () => new Promise<void>((resolve) => { answer = resolve; });
  const name = new TalkKeyName(root, helper.read, log);
  void name.refresh();
  binding('276');
  const done = Promise.all([name.refresh(), name.refresh()]);
  helper.reading = () => undefined;
  answer();
  await done;
  expect(helper.reads).toBe(2);
  expect(name.saved()).toEqual({ saved: 'Mouse 5' });
});

it.each([['97', 'Right Ctrl'], ['sc:0xE0,0x1D', 'Right Ctrl'], ['mouse:5', 'Mouse 5'], ['275', 'Mouse 4'], ['700', undefined], ['sc:0x7F', undefined], ['press here', undefined]])('names %s from the tables alone', (value, label) => {
  expect(labelForBinding(value)).toBe(label);
});

it('a session’s snapshot has the fingerprint of the file it links', () => {
  binding('97');
  const snapshot = snapshotVoiceKeys(root);
  expect(fingerprint(snapshot.dir)).toBe(fingerprint(root));
  snapshot.release();
});

describe('a mute key saved in the app', () => {
  it.each<[Platform, number | string, number | string]>([['linux', 97, 119], ['win32', 'ControlRight', 'Pause']])('leaves the talk key its name (%s)', async (platform, talk, mute) => {
    const a = await app(platform);
    await a.save(talk);
    expect((await a.save(mute, 'mute')).ok).toBe(true);
    expect(a.service.state().talkKey).toEqual({ saved: 'Right Ctrl' });
    expect((await app(platform)).service.state().talkKey).toEqual({ saved: 'Right Ctrl' });
  });

  it('names the talk key that was changed outside the app before it', async () => {
    const a = await app();
    await a.save(97);
    a.helper.talk = '30';
    outside('[keys]\ntalk = 30\n');
    await a.save(119, 'mute');
    expect(a.service.state().talkKey).toEqual({ saved: 'A' });
  });
});

it('a refused save changes no name', async () => {
  const a = await app();
  await a.save(97);
  a.helper.answer = { ok: false, error: 'failed' };
  expect((await a.save(276)).ok).toBe(false);
  expect(a.service.state().talkKey).toEqual({ saved: 'Right Ctrl' });
});
