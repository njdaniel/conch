// The native voice service (issue #1373) over a fake supervisor, and over the
// real supervisor with the fake helper (tests/fixtures/fake-helper.ts) for what
// reaches a process: argv, environment, teardown, two instances.
import { existsSync, linkSync, mkdtempSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join as pathJoin } from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { VOICE_CONTROL_STOP_KILL_AFTER_MS, type PrivateCallActionRequestV1, type PrivateCallConflictV1, type PrivateCallV1, type VoiceControlTalkMode } from '../../../web/src/schema/generated.ts';
import { Client } from '../../main/api/client.ts';
import { Session } from '../../main/api/session.ts';
import { diagnosticsLogger, LogRing } from '../../main/diagnostics.ts';
import { DocumentGate } from '../../main/document.ts';
import { Lifecycle } from '../../main/lifecycle.ts';
import { snapshotVoiceKeys } from '../../main/profiles/files.ts';
import { trayModel } from '../../main/tray.ts';
import { deliverVoice } from '../../main/voice/events.ts';
import { PrivateCalls } from '../../main/voice/private-calls.ts';
import { Supervisor, type CallQualityResult, type CommandResult, type StartRequest, type VoiceState } from '../../main/voice/supervisor.ts';
import { CEILING_ARGS, DESKTOP_MISSED_RELEASE_SECS, ECHO_ARGS, HELPER_ARGS, MUTE_OWNER_ARGS, SHARE_AUDIO_ARGS, VoiceService, type VoiceIdentity, type VoiceSupervisor } from '../../main/voice/service.ts';
import type { BridgeReply, NativeVoiceDevicesResult, NativeVoiceView, VoiceBindingKey, VoiceDeviceKey, VoiceSaveResult } from '../../../web/src/platform/desktop/bridge.ts';
import { VOICE_EVENTS } from '../../shared/bridge-names.ts';
import { FAKE_TOKEN, fixture, scratch, until, type Scratch } from './voice-support.ts';

vi.mock(import('node:fs'), async (importOriginal) => {
  const fs = await importOriginal();
  return { ...fs, linkSync: vi.fn(fs.linkSync) };
});

const V2 = 'voice-control-v2/transcript-negotiation-v2-owner.json';

// A supervisor that does what it is told and records every call.
class FakeSupervisor implements VoiceSupervisor {
  state: VoiceState = { status: 'idle' };
  readonly starts: StartRequest[] = [];
  readonly calls: string[] = [];
  next: VoiceState = { status: 'running', generation: 1, helper: helper() };
  gate: Promise<void> | null = null;
  // Blocks start before it records anything or publishes starting.
  preGate: Promise<void> | null = null;
  entered = 0;
  hangStop = false;
  private listeners = new Set<(s: VoiceState) => void>();
  ack: CommandResult = { ok: true };

  set(s: VoiceState): void {
    this.state = s;
    for (const l of this.listeners) l(s);
  }
  subscribe(l: (s: VoiceState) => void): () => void {
    this.listeners.add(l);
    return () => this.listeners.delete(l);
  }
  async start(req: StartRequest): Promise<VoiceState> {
    this.entered++;
    if (this.preGate !== null) await this.preGate;
    this.starts.push(req);
    this.set({ status: 'starting', generation: 1 });
    if (this.gate !== null) await this.gate;
    this.set(this.next);
    return this.next;
  }
  stop(): Promise<void> {
    this.calls.push('stop');
    if (this.hangStop) return new Promise(() => undefined);
    this.set({ status: 'idle' });
    return Promise.resolve();
  }
  setMute(m: boolean): Promise<CommandResult> {
    this.calls.push(`mute:${String(m)}`);
    return Promise.resolve(this.ack);
  }
  setDeafen(d: boolean): Promise<CommandResult> {
    this.calls.push(`deafen:${String(d)}`);
    return Promise.resolve(this.ack);
  }
  setDevices(): Promise<CommandResult> {
    return Promise.resolve(this.ack);
  }
  setTalkMode(mode: VoiceControlTalkMode): Promise<CommandResult> {
    this.calls.push(`talk:${mode}`);
    return Promise.resolve(this.ack);
  }
  quality: Promise<CallQualityResult> = Promise.resolve({ ok: true, people: [] });
  callQuality(): Promise<CallQualityResult> {
    this.calls.push('quality');
    return this.quality;
  }
  setVolumes(volumes: ReadonlyMap<number, number>): void {
    this.calls.push(`volumes:${JSON.stringify([...volumes])}`);
  }
}

function helper(over: Partial<Extract<VoiceState, { status: 'running' }>['helper']> = {}): Extract<VoiceState, { status: 'running' }>['helper'] {
  return { version: 2, helperVersion: '1.2.3', phase: 'connected', capture: 'on', playback: 'on', transmitting: false, muted: false, deafened: false, blocked: [], talkMode: 'push_to_talk', ptt: 'ready', ...over };
}

class Identity implements VoiceIdentity {
  readonly profileId = 'p1';
  readonly configDir = '/nonexistent/config/p1';
  readonly keysDir = '/nonexistent/config';
  readonly principalId = 7;
  live = true;
  signedIn = true;
  reads = 0;
  credential(): { origin: string; token: string } | null {
    this.reads++;
    return this.signedIn ? { origin: 'https://conch.example.org', token: FAKE_TOKEN } : null;
  }
  current(): boolean {
    return this.live;
  }
}

// Records the one-shot runs the service asks for (issue #1378).
class FakeOneShot {
  calls: [string, ...unknown[]][] = [];
  cancels = 0;
  devicesAnswer: NativeVoiceDevicesResult = { ok: true, pipewire: 'ok', synced: true, microphones: [], speakers: [] };
  saveAnswer: VoiceSaveResult = { ok: true };
  devices(configDir: string): Promise<NativeVoiceDevicesResult> {
    this.calls.push(['devices', configDir]);
    return Promise.resolve(this.devicesAnswer);
  }
  save(configDir: string, key: VoiceDeviceKey | VoiceBindingKey, value: string): Promise<VoiceSaveResult> {
    this.calls.push(['save', configDir, key, value]);
    return Promise.resolve(this.saveAnswer);
  }
  saveMuteBinding(configDir: string, device: string, code: string): Promise<VoiceSaveResult> {
    this.calls.push(['saveMuteBinding', configDir, device, code]);
    return Promise.resolve(this.saveAnswer);
  }
  saveTalkBinding(configDir: string, device: string, code: string): Promise<VoiceSaveResult> {
    this.calls.push(['saveTalkBinding', configDir, device, code]);
    return Promise.resolve(this.saveAnswer);
  }
  cancel(): Promise<void> {
    this.cancels++;
    return Promise.resolve();
  }
}

let oneShot: FakeOneShot;
let fake: FakeSupervisor;
let id: Identity;
let logs: string[];
let views: NativeVoiceView[];
let svc: VoiceService;
beforeEach(() => {
  oneShot = new FakeOneShot();
  fake = new FakeSupervisor();
  id = new Identity();
  logs = [];
  views = [];
  svc = new VoiceService({ locked: () => false, supervisor: fake, oneShot, identity: () => Promise.resolve(id), log: (l) => logs.push(l), stopBoundMs: 200 });
  svc.subscribe((v) => views.push(v));
});
afterEach(() => {
  vi.useRealTimers();
});

const join = (channel = 'general', muted = false, deafened = false) => svc.join({ channel, muted, deafened });

describe('saved Linux voice keys', () => {
  const snapshot = vi.fn(() => ({ dir: '/snapshot', release: () => undefined }));
  const save = (binding: 'talk' | 'mute' = 'talk', code = 29) =>
    svc.saveTalkBinding({ deviceId: 'keyboard', code, ...(binding === 'mute' ? { binding } : {}) });

  beforeEach(async () => {
    snapshot.mockClear();
    svc.close();
    svc = new VoiceService({
      platform: 'linux',
      locked: () => false,
      supervisor: fake,
      oneShot,
      identity: () => Promise.resolve(id),
      log: (line) => { logs.push(line); },
      muteKey: { blocked: () => false, snapshot, watch: () => () => undefined },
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
    svc.subscribe((view) => { views.push(view); });
    await svc.keyDevices();
  });
  afterEach(() => { svc.close(); });

  it('publishes both successful saves once per binding, including a re-save of the same key', async () => {
    expect(await save()).toEqual({ ok: true });
    expect((await join()).keyBindings).toEqual({ pending: [] });
    expect(await save()).toEqual({ ok: true });
    expect(views.at(-1)?.keyBindings).toEqual({ pending: ['talk'] });
    expect(await save('mute', 58)).toEqual({ ok: true });
    expect(views.at(-1)?.keyBindings).toEqual({ pending: ['talk', 'mute'] });
    expect(await save('mute', 58)).toEqual({ ok: true });
    expect(svc.state().keyBindings).toEqual({ pending: ['talk', 'mute'] });
    expect(fake.starts).toHaveLength(1);
    await svc.leave();
    expect(svc.state().keyBindings).toBeUndefined();
    fake.next = { status: 'running', generation: 2, helper: helper() };
    expect((await join()).keyBindings).toEqual({ pending: [] });
  });

  it('ignores failed saves and saves during a private call', async () => {
    await join();
    oneShot.saveAnswer = { ok: false, error: 'failed' };
    expect(await save()).toEqual({ ok: false, error: 'failed', failed: 'talk' });
    expect(svc.state().keyBindings).toEqual({ pending: [] });
    await svc.leave();
    await svc.joinCall('call_id', { confirm: () => Promise.resolve(true) });
    expect(svc.state().call).toBe('call_id');
    oneShot.saveAnswer = { ok: true };
    expect(await save()).toEqual({ ok: true });
    expect(svc.state().keyBindings).toBeUndefined();
  });

  it('counts a save begun before the snapshot that finishes during startup', async () => {
    let finishSave: (result: VoiceSaveResult) => void = () => undefined;
    const saving = new Promise<VoiceSaveResult>((resolve) => { finishSave = resolve; });
    const writing = vi.spyOn(oneShot, 'saveTalkBinding').mockReturnValueOnce(saving);
    const saved = save();
    await until(() => writing.mock.calls.length === 1);
    expect(snapshot).not.toHaveBeenCalled();

    let finishStart: () => void = () => undefined;
    fake.gate = new Promise<void>((resolve) => { finishStart = resolve; });
    const joining = join();
    await until(() => fake.state.status === 'starting');
    expect(snapshot).toHaveBeenCalledOnce();
    finishSave({ ok: true });
    expect(await saved).toEqual({ ok: true });
    finishStart();
    expect((await joining).keyBindings).toEqual({ pending: ['talk'] });
  });

  it('keeps pending bindings across reconnect and clears them when the session ends', async () => {
    await join('ops');
    await save('mute');
    fake.set({ status: 'running', generation: 1, helper: helper({ phase: 'reconnecting' }) });
    expect(svc.state().keyBindings).toEqual({ pending: ['mute'] });
    fake.set({ status: 'lost', generation: 1, reason: 'events-ended' });
    expect(svc.state().keyBindings).toBeUndefined();
    fake.next = { status: 'running', generation: 2, helper: helper() };
    expect((await svc.retry()).keyBindings).toEqual({ pending: [] });
    expect(fake.starts[1]?.channel).toBe('ops');
  });

  it.each([true, false])('rejoins the active channel and returns its ordinary join result (success: %s)', async (ok) => {
    await join('ops');
    const endCompanion = vi.fn().mockResolvedValue(undefined);
    await svc.rejoin(1, () => true, endCompanion);
    await save();
    await svc.rejoin(2, () => true, endCompanion);
    await svc.rejoin(1, () => false, endCompanion);
    expect(endCompanion).not.toHaveBeenCalled();

    fake.set({ status: 'running', generation: 1, helper: helper({ muted: true, deafened: true }) });
    fake.next = ok
      ? { status: 'running', generation: 2, helper: helper() }
      : { status: 'ended', generation: 2, helper: helper({ phase: 'failed', reason: 'connect_failed' }) };
    const result = await svc.rejoin(1, () => true, endCompanion);
    expect(endCompanion).toHaveBeenCalledOnce();
    expect(fake.starts[1]).toMatchObject({ channel: 'ops', muted: true, deafened: true });
    if (ok) expect(result.keyBindings).toEqual({ pending: [] });
    else expect(result).toMatchObject({ status: 'ended', channel: 'ops', problem: 'connect_failed' });
  });
});

describe('global mute key', () => {
  function withMuteKey(locked?: () => boolean) {
    svc.close();
    const state = { locked: false, blocked: false };
    let press: () => void = () => undefined;
    const stop = vi.fn();
    svc = new VoiceService({
      locked: locked ?? (() => state.locked),
      supervisor: fake,
      oneShot,
      identity: () => Promise.resolve(id),
      log: (line) => { logs.push(line); },
      stopBoundMs: 15,
      muteKey: {
        blocked: () => state.blocked,
        snapshot: (dir) => ({ dir, release: () => undefined }),
        watch: (configDir, onPress) => {
          // The computer's keys, not the profile's (issue #2632).
          expect(configDir).toBe(id.keysDir);
          press = onPress;
          return stop;
        },
      },
    });
    svc.subscribe((view) => { views.push(view); });
    return { state, stop, press: () => { press(); } };
  }

  it.each([true, false])('reads the same keys when a save lands between helper starts (existing file: %s)', async (existing) => {
    const root = mkdtempSync(pathJoin(tmpdir(), 'conch-session-keys-'));
    const file = pathJoin(root, 'voice.toml');
    const initial = '[keys]\ndevice = "/dev/input/event1"\ntalk = 97\nmute = 30\n';
    const saved = '[keys]\ndevice = "/dev/input/event2"\ntalk = 58\nmute = 31\n';
    if (existing) writeFileSync(file, initial, { mode: 0o600 });
    const readKeys = (dir: string) => {
      const path = pathJoin(dir, 'voice.toml');
      return existsSync(path) ? readFileSync(path, 'utf8') : undefined;
    };
    const readByManaged: (string | undefined)[] = [];
    const readByWatcher: (string | undefined)[] = [];
    const sessionDirs: string[] = [];
    const start = fake.start.bind(fake);
    vi.spyOn(fake, 'start').mockImplementation(async (request) => {
      const args = request.extraArgs ?? [];
      const dir = args[args.indexOf('--keys-dir') + 1];
      if (dir === undefined) throw new Error('managed started without a keys directory');
      sessionDirs.push(dir);
      readByManaged.push(readKeys(dir));
      if (readByManaged.length === 1) {
        // A helper save replaces the shared file after managed has read it.
        const next = pathJoin(root, 'voice.toml.tmp');
        writeFileSync(next, saved, { mode: 0o600 });
        renameSync(next, file);
      }
      return start(request);
    });
    svc.close();
    svc = new VoiceService({
      platform: 'linux',
      locked: () => false,
      supervisor: fake,
      oneShot,
      identity: () => Promise.resolve(Object.assign(id, { keysDir: root })),
      log: (line) => { logs.push(line); },
      muteKey: {
        blocked: () => false,
        snapshot: snapshotVoiceKeys,
        watch: (dir) => {
          readByWatcher.push(readKeys(dir));
          return () => undefined;
        },
      },
    });
    try {
      expect((await join()).keyBindings).toEqual({ pending: [] });
      expect(readByManaged).toEqual([existing ? initial : undefined]);
      expect(readByWatcher).toEqual(readByManaged);
      await svc.leave();
      expect(sessionDirs.every((dir) => !existsSync(dir))).toBe(true);
      await join();
      expect(readByManaged[1]).toBe(saved);
      expect(readByWatcher).toEqual(readByManaged);
    } finally {
      await svc.leave();
      svc.close();
      rmSync(root, { recursive: true, force: true });
    }
  });

  it('starts voice with shared keys when creating the hard link fails', async () => {
    const root = mkdtempSync(pathJoin(tmpdir(), 'conch-session-keys-'));
    const watch = vi.fn(() => () => undefined);
    svc.close();
    svc = new VoiceService({
      locked: () => false,
      supervisor: fake,
      oneShot,
      identity: () => Promise.resolve(Object.assign(id, { keysDir: root })),
      log: (line) => { logs.push(line); },
      muteKey: { blocked: () => false, snapshot: snapshotVoiceKeys, watch },
    });
    try {
      writeFileSync(pathJoin(root, 'voice.toml'), '[keys]\ntalk = 97\n', { mode: 0o600 });
      vi.mocked(linkSync).mockImplementationOnce((source) => {
        throw Object.assign(new Error(`Cannot link ${String(source)}`), { code: 'EPERM' });
      });

      expect((await join()).status).toBe('running');
      expect(fake.starts[0]?.extraArgs).toEqual(['--keys-dir', root, ...HELPER_ARGS]);
      expect(watch).toHaveBeenCalledExactlyOnceWith(root, expect.any(Function));
      expect(logs).toEqual(['voice: the session keys snapshot could not be created, using shared keys directly']);
      expect(existsSync(pathJoin(root, '.voice-session-keys'))).toBe(false);
    } finally {
      await svc.leave();
      svc.close();
      rmSync(root, { recursive: true, force: true });
    }
  });

  function showMute(muted: boolean): void {
    fake.set({ status: 'running', generation: 1, helper: helper({ muted }) });
  }

  it('toggles through main using the state reported to the dock and tray', async () => {
    const key = withMuteKey();
    await join();
    key.press();
    expect(svc.state().helper?.muted).toBe(false);
    showMute(true);
    expect(views.at(-1)?.helper?.muted).toBe(true);
    key.press();
    expect(fake.calls).toEqual(['mute:true', 'mute:false']);
    showMute(false);
    expect(views.at(-1)?.helper?.muted).toBe(false);
    await svc.leave();
  });

  it('toggles twice when two presses arrive before any helper state or ack', async () => {
    const key = withMuteKey();
    await join();
    key.press();
    key.press();
    expect(fake.calls).toEqual(['mute:true', 'mute:false']);
    await svc.leave();
  });

  it('queues a lock mute before an in-flight unmute ack, leaving the helper, dock and tray muted', async () => {
    const key = withMuteKey(() => lifecycle.locked);
    const lifecycle = new Lifecycle({
      voice: svc,
      companion: { end: () => Promise.resolve() },
      notifications: { setLocked: () => undefined },
      log: (line) => { logs.push(line); },
    });
    lifecycle.observe('available');
    const gate = new DocumentGate();
    gate.commit({ frameToken: 'dock' });
    const send = vi.fn<(channel: string, view: NativeVoiceView) => void>();
    svc.subscribe((view) => {
      deliverVoice({ contents: () => ({ send }), gate: () => gate }, view);
    });

    const commands: { muted: boolean; apply: () => void }[] = [];
    vi.spyOn(fake, 'setMute').mockImplementation((muted) => new Promise((ack) => {
      commands.push({
        muted,
        apply: () => {
          showMute(muted);
          ack({ ok: true });
        },
      });
    }));
    fake.next = { status: 'running', generation: 1, helper: helper({ muted: true }) };
    await join('general', true);
    key.press();
    expect(commands.map((command) => command.muted)).toEqual([false]);

    const locked = lifecycle.lockSignal('logind', true);
    key.press();
    expect(commands.map((command) => command.muted)).toEqual([false, true]);
    for (const command of commands) command.apply();
    await locked;

    expect(fake.state).toMatchObject({ status: 'running', helper: { muted: true } });
    const [channel, view] = send.mock.lastCall ?? [];
    expect(channel).toBe(VOICE_EVENTS);
    expect(view?.helper?.muted).toBe(true);
    expect(view?.mutedByLock).toBe(true);
    expect(trayModel({ profile: 'Home', voice: svc.state(), sharing: false, pending: false }).stateLine).toBe('Muted');
    await svc.leave();
  });

  it.each(['locked', 'blocked'] as const)('only mutes while %s', async (block) => {
    const key = withMuteKey();
    await join();
    key.state[block] = true;
    key.press();
    showMute(true);
    key.press();
    expect(fake.calls).toEqual(['mute:true']);
    key.state[block] = false;
    key.press();
    expect(fake.calls).toEqual(['mute:true', 'mute:false']);
    await svc.leave();
  });

  it('ignores presses outside voice, including a late press during leave', async () => {
    const key = withMuteKey();
    key.press();
    expect(fake.calls).toEqual([]);
    await join();
    fake.hangStop = true;
    const leaving = svc.leave();
    expect(key.stop).toHaveBeenCalledOnce();
    key.press();
    fake.set({ status: 'idle' });
    await leaving;
    key.press();
    expect(fake.calls).toEqual(['stop']);
  });
});

describe('join', () => {
  it('starts one helper with main-owned values, the token read now, and the 30 s ceiling', async () => {
    const v = await join('general', true, false);
    expect(v.status).toBe('running');
    expect(fake.starts).toEqual([
      {
        profileId: 'p1',
        configDir: '/nonexistent/config/p1',
        token: FAKE_TOKEN,
        server: 'https://conch.example.org',
        channel: 'general',
        principalId: 7,
        muted: true,
        deafened: false,
        extraArgs: ['--keys-dir', '/nonexistent/config', '--share-audio-owner', 'companion', '--no-mute-key', '--echo-cancellation-default', '--transmit-ceiling-secs', '30'],
      },
    ]);
    expect(DESKTOP_MISSED_RELEASE_SECS).toBe(30);
    expect(CEILING_ARGS).toEqual(['--transmit-ceiling-secs', '30']);
    expect(id.reads).toBe(1);
  });

  it('every start carries --share-audio-owner companion beside the ceiling, and a retry too (#1581)', async () => {
    expect(SHARE_AUDIO_ARGS).toEqual(['--share-audio-owner', 'companion']);
    expect(HELPER_ARGS).toEqual(['--share-audio-owner', 'companion', '--no-mute-key', '--echo-cancellation-default', '--transmit-ceiling-secs', '30']);
    await join('general');
    await svc.leave();
    await join('ops');
    // The computer's key directory first (issue #2632), then the options.
    const args = ['--keys-dir', id.keysDir, ...HELPER_ARGS];
    expect(fake.starts.map((s) => s.extraArgs)).toEqual([args, args]);
    expect(fake.starts.every((s) => s.extraArgs?.includes('companion') === true)).toBe(true);
  });

  it('every start tells the helper not to read keys.mute, so main alone mutes, and a retry too (#1631)', async () => {
    expect(MUTE_OWNER_ARGS).toEqual(['--no-mute-key']);
    await join('general');
    await svc.leave();
    await join('ops');
    expect(fake.starts.every((s) => s.extraArgs?.includes('--no-mute-key') === true)).toBe(true);
  });

  it('every start turns echo cancellation on unless voice.toml turns it off, and a retry too (#186)', async () => {
    expect(ECHO_ARGS).toEqual(['--echo-cancellation-default']);
    await join('general');
    await svc.leave();
    await join('ops');
    expect(fake.starts.every((s) => s.extraArgs?.includes('--echo-cancellation-default') === true)).toBe(true);
  });

  it('a second join while one runs is refused busy and starts nothing', async () => {
    await join();
    const again = await join('other');
    expect(again.problem).toBe('busy');
    expect(again.channel).toBe('general');
    expect(fake.starts.length).toBe(1);
  });

  it('two joins at once start one', async () => {
    let release: () => void = () => undefined;
    fake.gate = new Promise((r) => {
      release = r;
    });
    const a = join();
    const b = await join('other');
    expect(b.problem).toBe('busy');
    release();
    await a;
    expect(fake.starts.length).toBe(1);
  });

  it('signed out: nothing starts, and the view says why', async () => {
    id.signedIn = false;
    const v = await join();
    expect(v).toMatchObject({ status: 'unavailable', problem: 'not-signed-in', channel: null, retryable: false });
    expect(fake.starts).toEqual([]);
  });

  it('no identity at all: nothing starts', async () => {
    svc = new VoiceService({ locked: () => false, supervisor: fake, oneShot, identity: () => Promise.resolve(null), log: () => undefined });
    expect((await svc.join({ channel: 'x', muted: false, deafened: false })).problem).toBe('not-signed-in');
    expect(fake.starts).toEqual([]);
  });

  it('a missing helper is unavailable, not-installed; the channel is not kept', async () => {
    fake.next = { status: 'unavailable', reason: 'not-installed' };
    const v = await join();
    expect(v).toMatchObject({ status: 'unavailable', problem: 'not-installed', channel: null, retryable: false });
  });
});

describe('nothing starts by itself', () => {
  it('launch, sign-in, restore, switch and reconnect events never call start', async () => {
    const other = new Identity();
    // Everything the app does around voice: construct, ask for state, tear down
    // on a switch, look at identities.
    expect(svc.state().status).toBe('idle');
    await svc.teardown();
    id.live = false;
    other.signedIn = false;
    await svc.teardown();
    expect(fake.starts).toEqual([]);
    expect(fake.calls.filter((c) => c !== 'stop')).toEqual([]);
  });

  it('retry is the only other way in, and a fake clock sees no self-retry', async () => {
    vi.useFakeTimers();
    fake.next = { status: 'lost', generation: 1, reason: 'exited' };
    await join();
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(fake.starts.length).toBe(1);
  });
});

describe('while the screen is locked (issue #1588, S1)', () => {
  let locked = false;
  beforeEach(() => {
    locked = false;
    svc = new VoiceService({ supervisor: fake, oneShot, identity: () => Promise.resolve(id), log: (l) => logs.push(l), stopBoundMs: 200, locked: () => locked });
  });

  it('refuses setMute(false) as locked, and sends nothing to the helper', async () => {
    await join();
    locked = true;
    expect(await svc.setMute(false)).toEqual({ ok: false, error: 'locked' });
    expect(fake.calls).not.toContain('mute:false');
    expect(logs.some((l) => l.includes('unmute refused'))).toBe(true);
  });

  it('still accepts setMute(true), which is what the lock itself sends', async () => {
    await join();
    locked = true;
    expect(await svc.setMute(true)).toEqual({ ok: true });
    expect(fake.calls).toContain('mute:true');
  });

  it('accepts setMute(false) again after unlock: unmuting is the person’s act', async () => {
    await join();
    locked = true;
    locked = false;
    expect(await svc.setMute(false)).toEqual({ ok: true });
  });

  it('starts a join muted, however it was asked for', async () => {
    locked = true;
    await join('general', false, false);
    expect(fake.starts.map((r) => r.muted)).toEqual([true]);
  });

  it('starts a join muted when the lock came during its identity wait', async () => {
    let release: (i: Identity) => void = () => undefined;
    let asked = false;
    const waiting = new VoiceService({ supervisor: fake, oneShot, identity: () => new Promise<Identity>((r) => ((asked = true), (release = r))), log: () => undefined, stopBoundMs: 200, locked: () => locked });
    const joined = waiting.join({ channel: 'general', muted: false, deafened: false });
    // The join first re-reads the install stamp (issue #1600), so it reaches
    // its identity wait a few turns later.
    await vi.waitFor(() => {
      expect(asked).toBe(true);
    });
    locked = true;
    release(id);
    await joined;
    expect(fake.starts.map((r) => r.muted)).toEqual([true]);
  });

  it('starts a retry muted, and a join with the screen open is as asked', async () => {
    fake.next = { status: 'lost', generation: 1, reason: 'exited' };
    await join('general', false, false);
    fake.next = { status: 'running', generation: 2, helper: helper() };
    locked = true;
    await svc.retry();
    expect(fake.starts.map((r) => r.muted)).toEqual([false, true]);
  });

  it('a leave overtakes a join still waiting for its identity', async () => {
    let release: (i: Identity) => void = () => undefined;
    let asked = false;
    const waiting = new VoiceService({ supervisor: fake, oneShot, identity: () => new Promise<Identity>((r) => ((asked = true), (release = r))), log: () => undefined, stopBoundMs: 200, locked: () => locked });
    const joined = waiting.join({ channel: 'general', muted: false, deafened: false });
    // The join first re-reads the install stamp (issue #1600), so it reaches
    // its identity wait a few turns later.
    await vi.waitFor(() => {
      expect(asked).toBe(true);
    });
    locked = true;
    const left = waiting.leave();
    release(id);
    await Promise.all([joined, left]);
    expect(fake.starts).toEqual([]);
    expect(waiting.state().status).toBe('idle');
  });
});

describe('the destination', () => {
  it('changes only on join and when the session ends', async () => {
    expect(svc.state().channel).toBeNull();
    await join('general');
    for (let i = 0; i < 20; i++) {
      // Browsing: state is asked for, helper states arrive; no input names a channel.
      fake.set({ status: 'running', generation: 1, helper: helper({ transmitting: i % 2 === 0 }) });
      expect(svc.state().channel).toBe('general');
    }
    expect(views.every((v) => v.channel === 'general')).toBe(true);
    await svc.leave();
    expect(svc.state().channel).toBeNull();
  });
});

describe('the lock note (issue #1588)', () => {
  it('marks a mute main made at a lock until the person unmutes or leaves', async () => {
    await join();
    fake.set({ status: 'running', generation: 1, helper: helper({ muted: true }) });
    svc.setLockMuted(true);
    expect(svc.state().mutedByLock).toBe(true);
    expect(views[views.length - 1]?.mutedByLock).toBe(true);
    // The helper's later reports of the same mute keep the note.
    fake.set({ status: 'running', generation: 1, helper: helper({ muted: true, transmitting: false }) });
    expect(svc.state().mutedByLock).toBe(true);
    // Unmuted: gone, and not back when it is muted again by the person.
    fake.set({ status: 'running', generation: 1, helper: helper({ muted: false }) });
    expect(svc.state()).not.toHaveProperty('mutedByLock');
    fake.set({ status: 'running', generation: 1, helper: helper({ muted: true }) });
    expect(svc.state()).not.toHaveProperty('mutedByLock');
  });

  it('is gone after a leave, and never marks a view that is not muted or not running', async () => {
    await join();
    svc.setLockMuted(true);
    expect(svc.state()).not.toHaveProperty('mutedByLock');
    fake.set({ status: 'running', generation: 1, helper: helper({ muted: true }) });
    svc.setLockMuted(true);
    expect(svc.state().mutedByLock).toBe(true);
    await svc.leave();
    expect(svc.state()).not.toHaveProperty('mutedByLock');
    await join();
    fake.set({ status: 'running', generation: 1, helper: helper({ muted: true }) });
    expect(svc.state()).not.toHaveProperty('mutedByLock');
  });
});

describe('state', () => {
  it('maps each supervisor state to one view, with only confirmed helper state', async () => {
    await join();
    const cases: [VoiceState, Partial<NativeVoiceView>][] = [
      [{ status: 'stopping', generation: 1 }, { status: 'stopping', retryable: false }],
      [{ status: 'failed', generation: 1, reason: 'hello-timeout' }, { status: 'failed', problem: 'hello-timeout', retryable: true }],
      [{ status: 'failed', generation: 1, reason: 'version-mismatch' }, { status: 'failed', problem: 'version-mismatch', retryable: false }],
      [{ status: 'failed', generation: 1, reason: 'invalid-start' }, { status: 'failed', retryable: false }],
      [{ status: 'lost', generation: 1, reason: 'write-failed' }, { status: 'lost', retryable: true }],
      [{ status: 'unavailable', reason: 'untrusted' }, { status: 'unavailable', problem: 'untrusted', retryable: false }],
      [{ status: 'unavailable', reason: 'runtime-dir-unset' }, { status: 'unavailable', retryable: false }],
      [{ status: 'ended', generation: 1, helper: helper({ phase: 'failed', reason: 'server_unreachable' }) }, { status: 'ended', problem: 'server_unreachable', retryable: true }],
      [{ status: 'ended', generation: 1, helper: helper({ phase: 'failed', reason: 'identity_mismatch' }) }, { status: 'ended', retryable: false }],
      // Issue #1457: a voice kick is named, and is Join's to undo, not Retry's.
      [{ status: 'ended', generation: 1, helper: helper({ phase: 'failed', reason: 'voice_removed' }) }, { status: 'ended', problem: 'voice_removed', retryable: false }],
    ];
    for (const [s, want] of cases) {
      fake.set(s);
      expect(svc.state(), JSON.stringify(s)).toMatchObject(want);
    }
    fake.set({ status: 'running', generation: 1, helper: helper({ phase: 'reconnecting', reason: 'connection_lost', retryInMs: 4000, muted: true }) });
    expect(svc.state().helper).toMatchObject({ phase: 'reconnecting', retryInMs: 4000, muted: true });
    expect(svc.state().helper).not.toHaveProperty('helperVersion');
  });

  it('commands resolve with the helper ack and change nothing optimistically', async () => {
    await join();
    fake.ack = { ok: false, error: 'invalid' };
    expect(await svc.setMute(true)).toEqual({ ok: false, error: 'invalid' });
    expect(svc.state().helper?.muted).toBe(false);
    fake.ack = { ok: true };
    expect(await svc.setMute(true)).toEqual({ ok: true });
    // Still what the helper last said, until it says otherwise.
    expect(svc.state().helper?.muted).toBe(false);
  });
});

describe('retry', () => {
  it('reuses the last destination, mute and deafen the person set; refused when not retryable', async () => {
    fake.next = { status: 'failed', generation: 1, reason: 'hello-timeout' };
    await join('ops', false, false);
    // The person muted and deafened meanwhile (acked), so retry carries it.
    fake.next = { status: 'running', generation: 2, helper: helper() };
    fake.state = { status: 'failed', generation: 1, reason: 'hello-timeout' };
    await svc.setMute(true);
    await svc.setDeafen(true);
    const v = await svc.retry();
    expect(v.status).toBe('running');
    expect(fake.starts.length).toBe(2);
    expect(fake.starts[1]).toMatchObject({ channel: 'ops', muted: true, deafened: true, extraArgs: ['--keys-dir', '/nonexistent/config', '--share-audio-owner', 'companion', '--no-mute-key', '--echo-cancellation-default', '--transmit-ceiling-secs', '30'] });
  });

  it('is refused for a failure a retry cannot fix', async () => {
    fake.next = { status: 'failed', generation: 1, reason: 'version-mismatch' };
    await join();
    const v = await svc.retry();
    expect(v.retryable).toBe(false);
    expect(fake.starts.length).toBe(1);
  });

  it('is refused with nothing to retry, and while running', async () => {
    await svc.retry();
    await join();
    await svc.retry();
    expect(fake.starts.length).toBe(1);
  });
});

describe('the call quality (issue #2826)', () => {
  const answer: CallQualityResult = { ok: true, people: [{ principal: 2, lossPercent: 1.2, jitterMs: 3, rttMs: 20 }] };

  it('is asked once for each time the page asks, and by nothing else', async () => {
    vi.useFakeTimers();
    await join();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fake.calls).not.toContain('quality');
    fake.quality = Promise.resolve(answer);
    expect(await svc.callQuality()).toEqual(answer);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fake.calls.filter((c) => c === 'quality')).toHaveLength(1);
    expect(logs.join('\n')).not.toMatch(/quality/);
  });

  it.each([
    ['the person left', () => svc.leave()],
    ['the server was switched or signed out of', () => svc.teardown()],
  ] as const)('is nobody\'s once %s', async (_what, go) => {
    await join();
    let release: (r: CallQualityResult) => void = () => undefined;
    fake.quality = new Promise((resolve) => { release = resolve; });
    const asked = svc.callQuality();
    await go();
    release(answer);
    expect(await asked).toEqual({ ok: false, error: 'not-running' });
  });
});

describe('teardown and the generation fence', () => {
  it('drops the volumes of the person who goes only once nothing plays (issue #3576)', async () => {
    const volumes = new Map([[7, 0]]);
    svc.setVolumes(volumes);
    await join();
    await svc.leave();
    // A leave is not a change of person: the next join has them.
    expect(fake.calls).toEqual(['volumes:[[7,0]]', 'stop']);
    await svc.teardown();
    expect(fake.calls).toEqual(['volumes:[[7,0]]', 'stop', 'stop', 'volumes:[]']);
    expect(logs.join('\n')).not.toMatch(/volume/);
  });

  it('leaves and stops, and resolves within the kill bound with a hung supervisor', async () => {
    vi.useFakeTimers();
    await join();
    fake.hangStop = true;
    let done = false;
    const p = svc.teardown().then(() => {
      done = true;
    });
    await vi.advanceTimersByTimeAsync(199);
    expect(done).toBe(false);
    await vi.advanceTimersByTimeAsync(2);
    await p;
    expect(done).toBe(true);
    expect(logs.some((l) => l.includes('did not stop'))).toBe(true);
    // The default bound is the contract's.
    const dflt = new VoiceService({ locked: () => false, supervisor: fake, oneShot, identity: () => Promise.resolve(id), log: () => undefined });
    let d2 = false;
    void dflt.teardown().then(() => {
      d2 = true;
    });
    await vi.advanceTimersByTimeAsync(VOICE_CONTROL_STOP_KILL_AFTER_MS + 1);
    expect(d2).toBe(true);
  });

  it('a join overtaken by sign-out is stopped and reports nothing for it', async () => {
    let release: () => void = () => undefined;
    fake.gate = new Promise((r) => {
      release = r;
    });
    const p = join();
    await until(() => fake.starts.length === 1, 1000, 'the start');
    id.live = false;
    release();
    const v = await p;
    expect(v).toMatchObject({ status: 'idle', channel: null });
    expect(fake.calls).toContain('stop');
    expect(views.filter((x) => x.status === 'running')).toEqual([]);
    expect(svc.state().channel).toBeNull();
  });

  it('a join overtaken by a teardown is stopped too', async () => {
    let release: () => void = () => undefined;
    fake.gate = new Promise((r) => {
      release = r;
    });
    const p = join();
    await until(() => fake.starts.length === 1, 1000, 'the start');
    await svc.teardown();
    release();
    expect((await p).status).toBe('idle');
    expect(fake.calls.filter((c) => c === 'stop').length).toBe(2);
  });
});

describe('a join still inside Supervisor.start', () => {
  it('teardown waits for it to be stopped, and state() shows nothing of it meanwhile', async () => {
    let release: () => void = () => undefined;
    fake.preGate = new Promise((r) => {
      release = r;
    });
    const p = join('secret-room');
    await until(() => fake.entered === 1, 1000, 'the start');
    expect(fake.starts).toEqual([]);
    let done = false;
    const t = svc.teardown().then(() => {
      done = true;
    });
    // The switch goes on: the identity is overtaken while the start is blocked.
    id.live = false;
    await new Promise((r) => setTimeout(r, 50));
    expect(done).toBe(false);
    expect(svc.state()).toMatchObject({ status: 'idle', channel: null });
    release();
    await t;
    await p;
    // The start went through, was seen to be overtaken, and was stopped before teardown resolved.
    expect(fake.starts.length).toBe(1);
    expect(fake.calls.filter((c) => c === 'stop').length).toBe(2);
    expect(svc.state().status).toBe('idle');
  });

  it('with a start that never returns, teardown still resolves within the bound', async () => {
    vi.useFakeTimers();
    fake.preGate = new Promise(() => undefined);
    void join();
    await vi.advanceTimersByTimeAsync(10);
    let done = false;
    void svc.teardown().then(() => {
      done = true;
    });
    await vi.advanceTimersByTimeAsync(150);
    expect(done).toBe(false);
    await vi.advanceTimersByTimeAsync(100);
    expect(done).toBe(true);
  });
});

describe('secrets', () => {
  it('the token is in no log line, no view and no error (canary)', async () => {
    await join();
    fake.set({ status: 'failed', generation: 1, reason: 'spawn-failed' });
    fake.set({ status: 'lost', generation: 1, reason: 'exited' });
    await svc.retry();
    await svc.setMute(true);
    await svc.teardown();
    const seen = JSON.stringify([logs, views, svc.state()]);
    expect(seen).not.toContain(FAKE_TOKEN);
    expect(seen).not.toMatch(/token|nonce|pid|stderr/i);
  });
});

// The real supervisor and the fake helper process.
describe('with the real supervisor', () => {
  let a: Scratch;
  let b: Scratch;
  let sups: Supervisor[];
  let logs2: string[];
  beforeEach(() => {
    a = scratch();
    b = scratch();
    sups = [];
    logs2 = [];
  });
  afterEach(async () => {
    await Promise.all(sups.map((x) => x.stop()));
    a.cleanup();
    b.cleanup();
  });

  function make(s: Scratch, profile: string, timings = {}): { svc: VoiceService; views: NativeVoiceView[] } {
    const sup = new Supervisor({
      resources: s.resources,
      env: { HOME: s.root, XDG_RUNTIME_DIR: s.run },
      log: (l) => logs2.push(l),
      timings: { helloTimeoutMs: 5000, ackTimeoutMs: 5000, termAfterMs: 300, killAfterMs: 700, ...timings },
    });
    sups.push(sup);
    const identity: VoiceIdentity = { profileId: profile, configDir: s.config, keysDir: s.config, principalId: 7, credential: () => ({ origin: 'https://conch.example.org', token: FAKE_TOKEN }), current: () => true };
    const service = new VoiceService({ locked: () => false, supervisor: sup, oneShot, identity: () => Promise.resolve(identity), log: (l) => logs2.push(l) });
    const seen: NativeVoiceView[] = [];
    service.subscribe((v) => seen.push(v));
    return { svc: service, views: seen };
  }

  const argvOf = (s: Scratch): string[] => (s.reported().find((r) => r['t'] === 'argv')?.['argv'] ?? []) as string[];

  it('the ceiling flag is in argv; the token and nonce are not; they are in no view or log', async () => {
    a.helper({ transcript: fixture(V2), stopAt: 6, leakToStderr: true });
    const m = make(a, 'p1');
    expect((await m.svc.join({ channel: 'general', muted: false, deafened: false })).status).toBe('running');
    const argv = argvOf(a);
    expect(argv.slice(-2)).toEqual(['--transmit-ceiling-secs', '30']);
    expect(argv.join(' ')).not.toContain(FAKE_TOKEN);
    const nonce = ((a.reported().find((r) => r['t'] === 'env')?.['env'] ?? {}) as Record<string, string>)['CONCH_VOICE_ATTACH'] ?? '';
    await m.svc.leave();
    const seen = JSON.stringify([m.views, logs2, m.svc.state()]);
    expect(seen).not.toContain(FAKE_TOKEN);
    expect(nonce.length).toBe(43);
    expect(seen).not.toContain(nonce);
  });

  it('a helper offering no version this app speaks: failed, version-mismatch, not retryable', async () => {
    a.helper({ transcript: fixture(V2), helloVersions: ['conch.voice_control.v3'] });
    const m = make(a, 'p1');
    expect(await m.svc.join({ channel: 'general', muted: false, deafened: false })).toMatchObject({ status: 'failed', problem: 'version-mismatch', retryable: false });
  });

  it('a helper that never says hello: hello-timeout, retryable', async () => {
    a.helper({ transcript: fixture(V2), attach: 'none' });
    const m = make(a, 'p1', { helloTimeoutMs: 300 });
    const v = await m.svc.join({ channel: 'general', muted: false, deafened: false });
    expect(v.status).toBe('failed');
    expect(v.retryable).toBe(true);
  });

  it('no helper installed: unavailable, not-installed', async () => {
    const m = make(a, 'p1');
    // scratch() installs no helper until helper() is called.
    expect(await m.svc.join({ channel: 'general', muted: false, deafened: false })).toMatchObject({ status: 'unavailable', problem: 'not-installed' });
  });

  it('a hung helper is killed within the bound by teardown', async () => {
    a.helper({ transcript: fixture('voice-control-pipe/transcript-attach-then-hello.json'), stopAt: 5, then: 'hang' });
    const m = make(a, 'p1');
    const joining = m.svc.join({ channel: 'general', muted: false, deafened: false });
    await joining.catch(() => undefined);
    const t0 = Date.now();
    await m.svc.teardown();
    expect(Date.now() - t0).toBeLessThanOrEqual(VOICE_CONTROL_STOP_KILL_AFTER_MS);
    expect(m.svc.state().status).toBe('idle');
  });

  it('two instances side by side: stopping one leaves the other running', async () => {
    a.helper({ transcript: fixture(V2), stopAt: 6 });
    b.helper({ transcript: fixture(V2), stopAt: 6 });
    const one = make(a, 'p1');
    const two = make(b, 'p2');
    const req = { channel: 'general', muted: false, deafened: false };
    expect((await one.svc.join(req)).status).toBe('running');
    expect((await two.svc.join(req)).status).toBe('running');
    await one.svc.leave();
    expect(one.svc.state().status).toBe('idle');
    expect(two.svc.state().status).toBe('running');
    expect(b.reported().some((r) => r['t'] === 'stdin-end')).toBe(false);
    await two.svc.leave();
  });
});

describe('the one-shot runs (issue #1378)', () => {
  it('lists devices for the profile in force, with its configuration directory and nothing else', async () => {
    expect(await svc.devices()).toEqual({ ok: true, pipewire: 'ok', synced: true, microphones: [], speakers: [] });
    expect(oneShot.calls).toEqual([['devices', '/nonexistent/config/p1']]);
    expect(fake.starts).toEqual([]);
  });

  it('saves a device or the talk mode for the profile in force', async () => {
    expect(await svc.saveDevice({ key: 'audio.input', value: 'Mic' })).toEqual({ ok: true });
    expect(await svc.saveDevice({ key: 'audio.talk_mode', value: 'open' })).toEqual({ ok: true });
    expect(oneShot.calls).toEqual([
      ['save', '/nonexistent/config/p1', 'audio.input', 'Mic'],
      ['save', '/nonexistent/config/p1', 'audio.talk_mode', 'open'],
    ]);
  });

  it.each([
    ['push_to_talk', 'open'],
    ['open', 'push_to_talk'],
  ] as const)('switches from %s to %s and saves after the helper accepts it', async (before, mode) => {
    fake.next = { status: 'running', generation: 1, helper: helper({ talkMode: before }) };
    expect(await join()).toMatchObject({ status: 'running', helper: { talkMode: before } });
    let acknowledge: (result: CommandResult) => void = () => undefined;
    const apply = vi.spyOn(fake, 'setTalkMode').mockReturnValue(new Promise((resolve) => { acknowledge = resolve; }));
    const choice = svc.setAndSaveTalkMode(mode);
    expect(apply).toHaveBeenCalledWith(mode);
    expect(oneShot.calls).toEqual([]);
    expect(await svc.setAndSaveTalkMode(before)).toEqual({ ok: false, error: 'busy' });
    acknowledge({ ok: true });
    expect(await choice).toEqual({ ok: true, saved: { ok: true } });
    expect(oneShot.calls).toEqual([['save', id.configDir, 'audio.talk_mode', mode]]);
  });

  it('does not save a mode the live helper refused', async () => {
    await join();
    fake.ack = { ok: false, error: 'unsupported' };
    expect(await svc.setAndSaveTalkMode('open')).toEqual(fake.ack);
    expect(oneShot.calls).toEqual([]);
  });

  it('cancels the save when teardown overtakes the live switch', async () => {
    await join();
    let acknowledge: (result: CommandResult) => void = () => undefined;
    vi.spyOn(fake, 'setTalkMode').mockReturnValue(new Promise((resolve) => { acknowledge = resolve; }));
    const choice = svc.setAndSaveTalkMode('open');
    await svc.teardown();
    acknowledge({ ok: true });
    expect(await choice).toEqual({ ok: true, saved: { ok: false, error: 'cancelled' } });
    expect(oneShot.calls).toEqual([]);
  });

  it('refuses a key or a value that does not fit, without running anything', async () => {
    for (const [key, value] of [
      ['audio.input', 'a"b'],
      ['audio.output', ''],
      ['audio.talk_mode', 'hold'],
      ['keys.talk', 'KEY_F13'],
      ['audio.input', 'a\u2028b'],
    ] as const) {
      expect(await svc.saveDevice({ key: key as VoiceDeviceKey, value }), `${key} ${value}`).toEqual({ ok: false, error: 'invalid' });
    }
    expect(oneShot.calls).toEqual([]);
  });

  it('says not-signed-in with no identity, and runs nothing', async () => {
    const none = new VoiceService({ locked: () => false, supervisor: fake, oneShot, identity: () => Promise.resolve(null), log: () => undefined });
    expect(await none.devices()).toEqual({ ok: false, error: 'not-signed-in' });
    expect(await none.saveDevice({ key: 'audio.input', value: 'Mic' })).toEqual({ ok: false, error: 'not-signed-in' });
    expect(oneShot.calls).toEqual([]);
  });

  it('a teardown cancels the run in progress, and overtakes one still waiting for its identity', async () => {
    await svc.teardown();
    expect(oneShot.cancels).toBe(1);
    let release: (v: Identity) => void = () => undefined;
    const slow = new VoiceService({
      locked: () => false,
      supervisor: fake,
      oneShot,
      identity: () => new Promise<Identity>((resolve) => (release = resolve)),
      log: () => undefined,
    });
    const pending = slow.devices();
    const torn = slow.teardown();
    // The run reaches identity() after the stamp read (issue #1600).
    await new Promise<void>((resolve) => setImmediate(resolve));
    release(id);
    expect(await pending).toEqual({ ok: false, error: 'not-signed-in' });
    await torn;
    expect(oneShot.calls).toEqual([]);
  });

  it('a leave does not cancel a one-shot run', async () => {
    await svc.leave();
    expect(oneShot.cancels).toBe(0);
  });
});

describe('the installed files were replaced (issue #1600)', () => {
  let replaced: { value: boolean };
  beforeEach(() => {
    replaced = { value: false };
    svc = new VoiceService({ locked: () => false, supervisor: fake, oneShot, identity: () => Promise.resolve(id), log: (l) => logs.push(l), stopBoundMs: 200, updated: () => replaced.value });
    views = [];
    svc.subscribe((v) => views.push(v));
  });

  it('before the replacement a join starts as usual', async () => {
    expect((await join()).status).toBe('running');
    expect(fake.starts.length).toBe(1);
  });

  it('refuses a join with the update reason, starts nothing and reads no credential', async () => {
    replaced.value = true;
    const v = await join();
    expect(v).toMatchObject({ status: 'unavailable', problem: 'update-pending', channel: null, retryable: false });
    expect(fake.entered).toBe(0);
    expect(fake.starts).toEqual([]);
    expect(id.reads).toBe(0);
    expect(views.at(-1)).toMatchObject({ problem: 'update-pending' });
    expect(svc.state()).toMatchObject({ problem: 'update-pending' });
    expect(logs.some((l) => l.includes('replaced'))).toBe(true);
  });

  it('refuses a retry the same way and starts nothing', async () => {
    fake.next = { status: 'failed', generation: 1, reason: 'hello-timeout' };
    await join('ops');
    fake.state = { status: 'failed', generation: 1, reason: 'hello-timeout' };
    replaced.value = true;
    const v = await svc.retry();
    expect(v).toMatchObject({ status: 'unavailable', problem: 'update-pending' });
    expect(fake.starts.length).toBe(1);
  });

  it('leaves a running helper alone: no stop, no change of view, and the call can go on', async () => {
    await join();
    replaced.value = true;
    expect(svc.state().status).toBe('running');
    expect(fake.calls).toEqual([]);
    // A second join is busy, as before; the running helper is still running.
    expect((await join('other')).problem).toBe('busy');
    expect(fake.calls).toEqual([]);
    expect(svc.state().status).toBe('running');
    // Mute still works on it.
    expect((await svc.setMute(true)).ok).toBe(true);
  });

  it('leave still works, and a join after it is refused', async () => {
    await join();
    replaced.value = true;
    const left = await svc.leave();
    expect(left.status).toBe('idle');
    expect(fake.calls).toContain('stop');
    expect((await join()).problem).toBe('update-pending');
    expect(fake.starts.length).toBe(1);
  });
});

describe('the stamp changes between focus and Join (issue #1600)', () => {
  it('a Join is refused when the re-read finds the update, with no focus or tick', async () => {
    const stamp = { value: 'old' };
    const running = 'old';
    let known = false;
    svc = new VoiceService({ locked: () => false,
      supervisor: fake,
      oneShot,
      identity: () => Promise.resolve(id),
      log: (l) => logs.push(l),
      stopBoundMs: 200,
      updated: () => known,
      recheck: () => {
        known = stamp.value !== running;
        return Promise.resolve();
      },
    });
    expect((await svc.join({ channel: 'general', muted: false, deafened: false })).status).toBe('running');
    await svc.leave();
    stamp.value = 'new';
    const v = await svc.join({ channel: 'general', muted: false, deafened: false });
    expect(v).toMatchObject({ status: 'unavailable', problem: 'update-pending' });
    expect(fake.starts.length).toBe(1);
  });

  it('a failed re-read keeps the last answer', async () => {
    svc = new VoiceService({ locked: () => false, supervisor: fake, oneShot, identity: () => Promise.resolve(id), log: (l) => logs.push(l), updated: () => false, recheck: () => Promise.reject(new Error('x')) });
    expect((await svc.join({ channel: 'general', muted: false, deafened: false })).status).toBe('running');
  });
});

describe('one-shot helper runs after an update (issue #1600)', () => {
  let ring: LogRing;
  beforeEach(() => {
    ring = new LogRing();
    svc = new VoiceService({
      locked: () => false, supervisor: fake, oneShot, identity: () => Promise.resolve(id),
      log: diagnosticsLogger(ring, (line) => logs.push(line)), updated: () => true,
    });
  });

  it.each([
    { calls: 1, samples: 1 },
    { calls: 7, samples: 3 },
    { calls: 8, samples: 4 },
  ])('refuses the device list during an update and samples $samples of $calls calls', async ({ calls, samples }) => {
    for (let n = 0; n < calls; n++) {
      expect(await svc.devices()).toEqual({ ok: false, error: 'update-pending' });
    }
    expect(oneShot.calls).toEqual([]);
    expect(logs).toHaveLength(calls);
    expect(ring.lines()).toEqual(logs.slice(0, samples));
  });

  it('refuses a device save with update-pending and runs nothing', async () => {
    expect(await svc.saveDevice({ key: 'audio.input', value: 'mic' })).toEqual({ ok: false, error: 'update-pending' });
    expect(oneShot.calls).toEqual([]);
  });

  it('still says invalid for a bad save, before anything else', async () => {
    expect(await svc.saveDevice({ key: 'keys.talk' as never, value: 'x' })).toEqual({ ok: false, error: 'invalid' });
  });
});

it('asks before replacing channel voice and starts a call without a channel', async () => {
  await join();
  const confirm = vi.fn(() => Promise.resolve(false));
  const call = 'k3Jx9dQ0mT7vB2nYw5LcRg';
  const prepare = vi.fn(() => {
    expect(fake.calls).toEqual(['stop']);
    return Promise.resolve(true);
  });
  await svc.joinCall(call, { confirm, prepare });
  expect(prepare).not.toHaveBeenCalled();
  expect(confirm).toHaveBeenCalledOnce();
  expect(fake.calls).toEqual([]);
  confirm.mockResolvedValue(true);
  await svc.joinCall(call, { confirm, prepare });
  expect(prepare).toHaveBeenCalledOnce();
  expect(fake.calls).toEqual(['stop']);
  expect(fake.starts[1]).toMatchObject({ call, muted: false, deafened: false });
  expect(fake.starts[1]).not.toHaveProperty('channel');
  expect(svc.state()).toMatchObject({ channel: null, call });
  expect((await join()).problem).toBe('busy');
});

describe.each(['muted', 'deafened'] as const)('channel to call switch for %s', (flag) => {
  it.each([
    { pending: undefined, reported: false, expected: false },
    { pending: undefined, reported: true, expected: true },
    { pending: true, reported: false, expected: true },
    { pending: true, reported: true, expected: true },
    { pending: false, reported: false, expected: false },
    { pending: false, reported: true, expected: false },
  ])('starts with $expected when the pending request is $pending and the helper reports $reported', async ({ pending, reported, expected }) => {
    const saved = { muted: false, deafened: false, [flag]: !reported };
    fake.next = { status: 'running', generation: 1, helper: helper(saved) };
    await join('general', saved.muted, saved.deafened);
    // The channel helper's latest state differs from its saved start flags.
    fake.set({ status: 'running', generation: 1, helper: helper({ [flag]: reported }) });
    let confirm: (yes: boolean) => void = () => undefined;
    const prompt = new Promise<boolean>((resolve) => { confirm = resolve; });
    const call = 'k3Jx9dQ0mT7vB2nYw5LcRg';
    const joining = svc.joinCall(call, { confirm: () => prompt });
    let ack: (result: CommandResult) => void = () => undefined;
    const commandName = flag === 'muted' ? 'setMute' : 'setDeafen';
    vi.spyOn(fake, commandName).mockReturnValue(new Promise((resolve) => { ack = resolve; }));
    // Keep the old helper's report visible until the switch starts the call.
    const command = pending === undefined ? undefined : svc[commandName](pending);
    confirm(true);
    expect(await joining).toBe(true);
    expect(fake.starts[1]).toMatchObject({ call, muted: false, deafened: false, [flag]: expected });
    ack({ ok: true });
    await command;
  });
});

it('carries mute and deafen set during the channel switch prompt into the call helper', async () => {
  await join();
  let confirm: (yes: boolean) => void = () => undefined;
  const prompt = new Promise<boolean>((resolve) => { confirm = resolve; });
  let ackMute: (ack: CommandResult) => void = () => undefined;
  vi.spyOn(fake, 'setMute').mockReturnValue(new Promise((resolve) => { ackMute = resolve; }));
  vi.spyOn(fake, 'setDeafen').mockImplementation((deafened) => {
    // The helper reports a command's effect before acknowledging it.
    fake.set({ status: 'running', generation: 1, helper: helper({ deafened }) });
    return Promise.resolve({ ok: true });
  });
  const joining = svc.joinCall('k3Jx9dQ0mT7vB2nYw5LcRg', { confirm: () => prompt });
  const muting = svc.setMute(true);
  expect(await svc.setDeafen(true)).toEqual({ ok: true });
  expect(svc.state().helper).toMatchObject({ muted: false, deafened: true });
  confirm(true);
  expect(await joining).toBe(true);
  expect(fake.starts[1]).toMatchObject({ muted: true, deafened: true });
  ackMute({ ok: true });
  await muting;
});

it.each([true, false])('carries mute and deafen set to %s between the channel helper stopping and the call helper starting', async (requested) => {
  fake.next = { status: 'running', generation: 1, helper: helper({ muted: !requested, deafened: !requested }) };
  await join('general', !requested, !requested);
  let accept: (yes: boolean) => void = () => undefined;
  const prepare = vi.fn(() => new Promise<boolean>((resolve) => { accept = resolve; }));
  const joining = svc.joinCall('k3Jx9dQ0mT7vB2nYw5LcRg', { confirm: () => Promise.resolve(true), prepare });
  await vi.waitFor(() => { expect(prepare).toHaveBeenCalledOnce(); });
  expect(svc.state().status).toBe('idle');
  fake.ack = { ok: false, error: 'not-running' };
  await svc.setMute(requested);
  await svc.setDeafen(requested);
  accept(true);
  expect(await joining).toBe(true);
  expect(fake.starts[1]).toMatchObject({ muted: requested, deafened: requested });
});

describe('private call teardown', () => {
  const accepted: PrivateCallV1 = {
    schema: 'conch.private_call.v1', id: 'c4Kq9ZxT2mWb7LpR1vNs3A', conversation_id: 12,
    caller_id: 3, callee_id: 5, role: 'callee', state: 'accepted', revision: 2,
    created_at: '2026-11-19T10:00:00.000Z', join_deadline: '2026-11-19T10:00:42.000Z', selected_here: true,
  };
  const ringing: PrivateCallV1 = {
    schema: accepted.schema, id: accepted.id, conversation_id: accepted.conversation_id,
    caller_id: accepted.caller_id, callee_id: accepted.callee_id, role: 'callee', state: 'ringing', revision: 1,
    created_at: accepted.created_at, ring_deadline: '2026-11-19T10:00:40.000Z', selected_here: false,
  };
  const ended: PrivateCallV1 = {
    schema: accepted.schema, id: accepted.id, conversation_id: accepted.conversation_id,
    caller_id: accepted.caller_id, callee_id: accepted.callee_id, role: 'callee', state: 'ended', revision: 3,
    created_at: accepted.created_at, reason: 'hangup', ended_at: '2026-11-19T10:00:30.000Z', selected_here: false,
  };
  const snapshot = (calls: PrivateCalls, call: PrivateCallV1) => {
    calls.observe({ kind: 'call', frame: { schema: 'conch.private_call_snapshot.v1', taken_at: call.created_at, call } });
  };
  const state = (calls: PrivateCalls, call: PrivateCallV1) => {
    calls.observe({ kind: 'call', frame: { schema: 'conch.private_call_state.v1', call } });
  };
  const coordinator = (client: Pick<Client, 'send'>): PrivateCalls => new PrivateCalls({
    voice: svc, client: () => client, confirmSwitch: () => Promise.resolve(true), endCompanion: () => Promise.resolve(),
  });
  const permit = '0'.repeat(32);
  const current = () => true;
  const arm = { action: 'arm-answer', permit, call: ringing.id, leaveChannel: true } as const;
  const start = { action: 'start', permit, call: ringing.id } as const;
  function clientWithFetch(fetch: typeof globalThis.fetch): Client {
    const session = new Session();
    session.setOrigin('https://conch.example.org');
    session.adopt(FAKE_TOKEN);
    return new Client({ fetch, session });
  }

  it('hangs up on reset with a deadline and stops media while the server is unresponsive', async () => {
    let resetSignal: AbortSignal | undefined;
    const fetch = vi.fn<typeof globalThis.fetch>((_, init) => {
      const signal = init?.signal;
      if (signal == null) throw new Error('missing request signal');
      resetSignal = signal;
      return new Promise<Response>((_, reject) => {
        signal.addEventListener('abort', () => { reject(new Error('request timed out')); }, { once: true });
      });
    });
    const calls = coordinator(clientWithFetch(fetch));
    snapshot(calls, accepted);
    expect(await svc.joinCall(accepted.id, { confirm: () => Promise.resolve(true) })).toBe(true);
    const reset = calls.reset();
    expect(svc.state().call).toBeUndefined();
    const [url, init] = fetch.mock.calls[0] ?? [];
    expect(url).toBe(`https://conch.example.org/v1/calls/${accepted.id}/hangup`);
    expect(init?.body).toContain('"revision":2');
    expect(resetSignal?.aborted).toBe(false);
    await reset;
    expect(resetSignal?.reason).toMatchObject({ name: 'TimeoutError' });
  });

  it('finishes call cleanup when the server returns a generic state conflict without a call', async () => {
    const fetch = vi.fn<typeof globalThis.fetch>().mockImplementation(() =>
      Promise.resolve(Response.json({ code: 'call_state_changed', message: 'call state changed' }, { status: 409 })));
    const calls = coordinator(clientWithFetch(fetch));
    snapshot(calls, accepted);
    expect(await svc.joinCall(accepted.id, { confirm: () => Promise.resolve(true) })).toBe(true);

    await expect(calls.reset()).resolves.toBeUndefined();
    expect(fetch).toHaveBeenCalledExactlyOnceWith(`https://conch.example.org/v1/calls/${accepted.id}/hangup`, expect.any(Object));
    expect(svc.state().call).toBeUndefined();
  });

  it('invalidates the answer join before the call helper has a destination', async () => {
    let releaseIdentity: (identity: VoiceIdentity) => void = () => undefined;
    const identity = vi.fn(() => new Promise<VoiceIdentity>((resolve) => { releaseIdentity = resolve; }));
    svc.close();
    svc = new VoiceService({ locked: () => false, supervisor: fake, oneShot, identity, log: (l) => logs.push(l) });
    const send = vi.fn<Pick<Client, 'send'>['send']>().mockResolvedValue({ kind: 'none' });
    const calls = coordinator({ send });
    snapshot(calls, ringing);
    expect(await calls.act(arm, current)).toEqual({ ok: true });
    state(calls, accepted);
    const answer = calls.act(start, current);
    await vi.waitFor(() => { expect(identity).toHaveBeenCalledOnce(); });
    expect(svc.state().call).toBeUndefined();

    const end = calls.act({ action: 'stop', permit }, current);
    releaseIdentity(id);
    expect(await answer).toEqual({ ok: false });
    expect(fake.starts).toEqual([]);
    expect(await end).toEqual({ ok: true });
    expect(send).not.toHaveBeenCalled();
  });

  it('releases the Answer reservation after the renderer stops its permit while the call still rings', async () => {
    const send = vi.fn<Pick<Client, 'send'>['send']>().mockResolvedValue({ kind: 'none' });
    const calls = coordinator({ send });
    await join('general');
    snapshot(calls, ringing);
    expect(await calls.act(arm, current)).toEqual({ ok: true });
    expect((await join('other')).problem).toBe('busy');
    expect(fake.calls).toEqual(['stop']);

    const released = calls.act({ action: 'stop', permit }, current);
    expect(await join('other')).toMatchObject({ status: 'running', channel: 'other' });
    expect(await released).toEqual({ ok: true });
    state(calls, accepted);
    expect(await calls.act(start, current)).toEqual({ ok: false });
    expect(fake.starts.map(({ channel }) => channel)).toEqual(['general', 'other']);
    expect(send).not.toHaveBeenCalled();
  });

  it('starts only the armed call after main sees a selected-device frame and stops on terminal state', async () => {
    const send = vi.fn<Pick<Client, 'send'>['send']>().mockResolvedValue({ kind: 'none' });
    const calls = coordinator({ send });
    snapshot(calls, ringing);
    expect(await calls.act(start, current)).toEqual({ ok: false });
    expect(await calls.act(arm, current)).toEqual({ ok: true });
    expect(await calls.act({ ...start, call: 'k3Jx9dQ0mT7vB2nYw5LcRg' }, current)).toEqual({ ok: false });
    const joining = calls.act(start, current);
    expect(fake.starts).toEqual([]);
    state(calls, accepted);
    expect(await joining).toEqual({ ok: true });
    expect(fake.starts).toHaveLength(1);
    state(calls, ended);
    expect(svc.state().call).toBeUndefined();
    expect(send).not.toHaveBeenCalled();
  });

  it('refuses a call accepted by another device', async () => {
    const calls = coordinator({ send: () => Promise.resolve({ kind: 'none' }) });
    snapshot(calls, ringing);
    expect(await calls.act(arm, current)).toEqual({ ok: true });
    const joining = calls.act(start, current);
    state(calls, { ...accepted, selected_here: false });
    expect(await joining).toEqual({ ok: false });
    expect(fake.starts).toEqual([]);
  });

  it('waits for a replacement snapshot before starting audio after a disconnect', async () => {
    const calls = coordinator({ send: () => Promise.resolve({ kind: 'none' }) });
    snapshot(calls, accepted);
    calls.disconnect();
    const join = { action: 'arm-join', permit, call: accepted.id, leaveChannel: false } as const;
    expect(await calls.act(join, current)).toEqual({ ok: true });
    const joining = calls.act(start, current);
    state(calls, { ...accepted, revision: 3 });
    expect(fake.starts).toEqual([]);
    snapshot(calls, accepted);
    expect(await joining).toEqual({ ok: true });
    expect(fake.starts).toHaveLength(1);
  });

  it('retries Cancel once with the same action ID when Accept wins the race', async () => {
    const actions: (PrivateCallActionRequestV1 & { path: string })[] = [];
    const callerAccepted: PrivateCallV1 = { ...accepted, role: 'caller' };
    const conflict: PrivateCallConflictV1 = { code: 'call_state_changed', message: 'call state changed', call: callerAccepted };
    const fetch: typeof globalThis.fetch = (target, init) => {
      if (typeof target !== 'string' || typeof init?.body !== 'string') throw new Error('expected a JSON call request');
      const path = new URL(target).pathname;
      const action = JSON.parse(init.body) as PrivateCallActionRequestV1;
      actions.push({ path, ...action });
      return Promise.resolve(path.endsWith('/cancel')
        ? Response.json(conflict, { status: 409 })
        : Response.json({ ...conflict, call: { ...callerAccepted, revision: 3 } }, { status: 409 }));
    };
    const calls = coordinator(clientWithFetch(fetch));
    snapshot(calls, { ...ringing, role: 'caller', selected_here: true });
    await calls.leaveVoice();
    expect(actions.map(({ path, revision }) => ({ path, revision }))).toEqual([
      { path: `/v1/calls/${ringing.id}/cancel`, revision: 1 },
      { path: `/v1/calls/${ringing.id}/hangup`, revision: 2 },
    ]);
    expect(actions[0]?.action_id).toBe(actions[1]?.action_id);
    expect(fake.starts).toEqual([]);
  });

  describe('a reset that outruns a call request (issue #2254)', () => {
    const callerRinging: PrivateCallV1 = { ...ringing, role: 'caller', selected_here: true };
    const callerAccepted: PrivateCallV1 = { ...accepted, role: 'caller' };
    const pathOf = (target: Parameters<typeof globalThis.fetch>[0]): string =>
      new URL(typeof target === 'string' ? target : target instanceof URL ? target.href : target.url).pathname;
    const paths = (fetch: { readonly mock: { readonly calls: readonly (readonly [Parameters<typeof globalThis.fetch>[0], ...unknown[]])[] } }) =>
      fetch.mock.calls.map(([target]) => pathOf(target));

    it('hangs up when Accept wins the race, though a second reset ran while the Cancel was in flight', async () => {
      let answer: (response: Response) => void = () => undefined;
      const fetch = vi.fn<typeof globalThis.fetch>((target) => {
        if (pathOf(target).endsWith('/cancel')) return new Promise<Response>((resolve) => { answer = resolve; });
        return Promise.resolve(Response.json({ code: 'x', message: 'x' }, { status: 200 }));
      });
      const calls = coordinator(clientWithFetch(fetch));
      snapshot(calls, callerRinging);
      const first = calls.reset();
      let secondDone = false;
      const second = calls.reset().then(() => { secondDone = true; });
      await Promise.resolve();
      expect(paths(fetch)).toEqual([`/v1/calls/${ringing.id}/cancel`]);
      expect(secondDone).toBe(false);
      const conflict: PrivateCallConflictV1 = { code: 'call_state_changed', message: 'call state changed', call: callerAccepted };
      answer(Response.json(conflict, { status: 409 }));
      await Promise.all([first, second]);
      expect(paths(fetch)).toEqual([`/v1/calls/${ringing.id}/cancel`, `/v1/calls/${ringing.id}/hangup`]);
      expect(secondDone).toBe(true);
    });

    it('cancels the call a late invite reply opened, across two resets', async () => {
      const paths2: string[] = [];
      const fetch = vi.fn<typeof globalThis.fetch>((target) => {
        paths2.push(pathOf(target));
        return Promise.resolve(Response.json({ call: { ...callerRinging, state: 'ended', revision: 3 } }, { status: 200 }));
      });
      const calls = coordinator(clientWithFetch(fetch));
      let reply: (value: BridgeReply) => void = () => undefined;
      const pending = calls.trackInvite(new Promise<BridgeReply>((resolve) => { reply = resolve; }));
      void pending;
      const first = calls.reset();
      const second = calls.reset();
      reply({ kind: 'reply', status: 201, body: { call: callerRinging } });
      await Promise.all([first, second]);
      expect(paths2).toEqual([`/v1/calls/${ringing.id}/cancel`]);
    });

    it('hangs up an invite reply that is already accepted, and ignores a reply once no reset ran', async () => {
      const fetch = vi.fn<typeof globalThis.fetch>(() => Promise.resolve(new Response(null, { status: 204 })));
      const calls = coordinator(clientWithFetch(fetch));
      await calls.trackInvite(Promise.resolve({ kind: 'reply', status: 201, body: { call: callerRinging } }));
      await Promise.resolve();
      expect(fetch).not.toHaveBeenCalled();

      let reply: (value: BridgeReply) => void = () => undefined;
      void calls.trackInvite(new Promise<BridgeReply>((resolve) => { reply = resolve; }));
      const reset = calls.reset();
      reply({ kind: 'reply', status: 201, body: { call: callerAccepted } });
      await reset;
      expect(paths(fetch)).toEqual([`/v1/calls/${ringing.id}/hangup`]);
    });

    it('stops waiting for an invite reply at the reset deadline', async () => {
      vi.useFakeTimers();
      try {
        const fetch = vi.fn<typeof globalThis.fetch>();
        const calls = coordinator(clientWithFetch(fetch));
        let reply: (value: BridgeReply) => void = () => undefined;
        void calls.trackInvite(new Promise<BridgeReply>((resolve) => { reply = resolve; }));
        const reset = calls.reset();
        await vi.advanceTimersByTimeAsync(2_001);
        await reset;
        reply({ kind: 'reply', status: 201, body: { call: callerRinging } });
        await vi.advanceTimersByTimeAsync(0);
        expect(fetch).not.toHaveBeenCalled();
      } finally {
        vi.useRealTimers();
      }
    });
  });
});
