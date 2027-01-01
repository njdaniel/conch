/// <reference types="node" />
import test from 'node:test';
import assert from 'node:assert/strict';
import type { CameraClaimResult, VoiceSessionResult } from '../src/logic/api';
import type { CameraRoom, KeptCamera } from '../src/logic/camera';
import type { CameraWants } from '../src/app/camera/policy';
import { androidWait, departureBound, giveBackWait, turnedAwayMax, VoiceController, type NativePort, type RoomEvents, type RoomPort, type VoiceApi } from '../src/app/controller';
import { appStateOf, deliver } from '../src/app/bridge';
import { defaultTail, phoneMax } from '../src/logic/gate';
import { reportWait } from '../src/logic/mic';
import type { VoicePresenceV1, VoiceSessionResponseV1, VoiceTransmitState } from '../src/logic/schema/generated';
import { tapAgain } from '../src/app/camera/controls';
import type { DisconnectCause } from '../src/logic/disconnect';
import { FakeClock, settle } from './fakes';

const me = 7;

function presence(ids: number[], options: { available?: boolean } = {}): VoicePresenceV1 {
  return {
    schema: 'conch.voice_presence.v1',
    channel_id: 1,
    configured: true,
    available: options.available ?? true,
    rooms: [{ participants: ids.map((id) => ({ principal_id: id, can_publish: true, transmitting: false, joined_at: '2026-11-05T10:00:00Z' })) }],
  };
}

function session(canPublish = true, url = 'x'): VoiceSessionResponseV1 {
  return { livekit_url: url, identity: `p${me}`, rooms: [{ room: 'voice-room-test', token: 'voice-token-test', can_publish: canPublish, expires_at: '2026-11-05T10:00:15Z' }] };
}

const startedAt = '2026-11-05T10:00:00Z';

class FakeCamera implements CameraRoom {
  captured = false;
  grantError: Error | null = null;
  constructor(private readonly log: string[]) {}
  captureCamera(_choice: string | null, profile?: string): Promise<void> {
    this.log.push(`capture ${profile ?? ''}`);
    this.captured = true;
    return Promise.resolve();
  }
  awaitCameraGrant(): Promise<void> {
    this.log.push('camera grant');
    return this.grantError === null ? Promise.resolve() : Promise.reject(this.grantError);
  }
  publishCamera(): Promise<void> {
    this.log.push('camera publish');
    return Promise.resolve();
  }
  stopCamera(): Promise<void> {
    this.log.push('camera stop');
    this.captured = false;
    return Promise.resolve();
  }
  keepCamera(): KeptCamera | null {
    this.log.push('camera keep');
    return null;
  }
  adoptCamera(): void {
    this.log.push('camera adopt');
  }
  cameraInUse(): string | null {
    return this.captured ? 'front' : null;
  }
  switchCamera(): Promise<void> {
    return Promise.resolve();
  }
}

// How a room's connect goes.
type Connect = (events: RoomEvents) => Promise<void>;

// A connect that fails as livekit-client 2.22.3 does it (Room.ts, connectFn):
// its Disconnected event first, and then the error of the call.
const refused = (cause: DisconnectCause = 'lost'): Connect => (events) => {
  events.onDisconnected(cause);
  return Promise.reject(new Error('ConnectionError'));
};

class FakeRoom implements RoomPort {
  events: RoomEvents | null = null;
  left = false;
  readonly camera: FakeCamera;
  wants: CameraWants[] = [];
  constructor(
    private readonly log: string[],
    private readonly connects: Connect = (events) => {
      events.onConnected();
      return Promise.resolve();
    },
  ) {
    this.camera = new FakeCamera(log);
  }
  watchCameras(wants: CameraWants): void {
    this.wants.push(wants);
  }
  connect(_url: string, _token: string, publish: boolean, events: RoomEvents): Promise<void> {
    this.events = events;
    this.log.push(`room connect publish=${publish}`);
    return this.connects(events);
  }
  setSending(on: boolean): Promise<void> {
    this.log.push(on ? 'unmute' : 'mute');
    return Promise.resolve();
  }
  listen(): void {}
  prepare(): void {}
  setDeafened(on: boolean): void {
    this.log.push(`deafen ${on}`);
  }
  disconnect(): Promise<void> {
    this.log.push('room disconnect');
    this.left = true;
    return Promise.resolve();
  }
}

type Step = 'presence' | 'permissions' | 'service' | 'focus' | 'session' | 'room' | 'stop' | 'abandon';

interface Rig {
  c: VoiceController;
  clock: FakeClock;
  log: string[];
  rooms: FakeRoom[];
  reports: VoiceTransmitState[];
  claims: CameraClaimResult[];
}

function rig(
  options: {
    ids?: number[];
    mic?: 'granted' | 'microphone_denied';
    service?: boolean;
    canPublish?: boolean;
    focus?: boolean[];
    // Who is in each channel's room, and the channels presence was read for.
    idsByChannel?: Record<string, number[]>;
    asked?: string[];
    camera?: boolean;
    cameraPeers?: number[];
    cameraEnded?: { reason: 'operator'; started_at: string; ended_at: string };
    prompt?: (clock: FakeClock, c: () => VoiceController) => Promise<boolean>;
    livekitUrl?: string;
    held?: string[];
    // How each room's connect goes, and conchd's answer to each request for a
    // session, in order; after the last, they succeed.
    connects?: Connect[];
    sessions?: VoiceSessionResult[];
    // What a step of the join waits for before it is done.
    wait?: (step: Step) => Promise<void> | undefined;
    // What the phone holds now: the service and the audio focus.
    holds?: Set<'service' | 'focus'>;
    // How long after the call Android carries out a stop, or an abandoned focus.
    takes?: number;
  } = {},
): Rig {
  const clock = new FakeClock();
  const log: string[] = [];
  const rooms: FakeRoom[] = [];
  const reports: VoiceTransmitState[] = [];
  const claims: CameraClaimResult[] = [];
  let self: VoiceController | null = null;
  const held = options.holds ?? new Set();
  // As VoiceService.kt and ConchVoiceModule.kt do it: Android takes the requests
  // in the order of the calls, and what is given back names its own. (No number
  // would be everything.)
  const last: { service?: number; focus?: number } = {};
  const giveBack = (what: 'service' | 'focus', start: number | undefined): void => {
    const end = (): void => {
      if (start === undefined || start === last[what]) held.delete(what);
    };
    if (options.takes === undefined) end();
    else clock.setTimeout(end, options.takes);
  };
  const done = <T,>(step: Step, value: () => T): Promise<T> => {
    const wait = options.wait?.(step);
    return wait === undefined ? Promise.resolve(value()) : wait.then(value);
  };
  const api: VoiceApi = {
    presence: (channel) => {
      log.push('presence');
      options.asked?.push(channel);
      const value = presence(options.idsByChannel?.[channel] ?? options.ids ?? []);
      const rooms = value.rooms.map((r) => ({ ...r, participants: r.participants.map((p) => ({ ...p, ...(options.cameraPeers?.includes(p.principal_id) === true ? { camera: true } : {}) })) }));
      return done('presence', () => ({ ok: true, value: { ...value, rooms, ...(options.cameraEnded === undefined ? {} : { camera_ended: options.cameraEnded }) } } as const));
    },
    claimCamera: (channel, named) => {
      log.push(`claim ${channel} ${named ?? 'new'}`);
      return Promise.resolve(claims.shift() ?? ({ ok: true, value: { principal_id: me, started_at: startedAt } } as const));
    },
    releaseCamera: (channel, named) => {
      log.push(`release ${channel} ${named}`);
      return Promise.resolve(null);
    },
    voiceSession: () => (log.push('session'), done('session', () => options.sessions?.shift() ?? { ok: true, value: session(options.canPublish ?? true, options.livekitUrl) } as const)),
    reportTransmit: (_c, state) => {
      log.push(`report ${state}`);
      reports.push(state);
      return Promise.resolve('ok');
    },
  };
  const native: NativePort = {
    ensureCameraPermission: () => {
      log.push('camera permission');
      if (options.prompt !== undefined) return options.prompt(clock, () => self as VoiceController);
      return Promise.resolve(options.camera !== false);
    },
    ensurePermissions: () => (log.push('permissions'), done('permissions', () => options.mic ?? 'granted')),
    startService: (start) => (log.push('service start'), last.service = start, options.service === false ? Promise.reject(new Error('ForegroundServiceStartNotAllowedException')) : done('service', () => void (last.service === start && held.add('service')))),
    stopService: (start) => (log.push('service stop'), giveBack('service', start), done('stop', () => undefined)),
    // Each request takes the next answer of options.focus; granted by default.
    requestFocus: (start) => (log.push('focus'), last.focus = start, done('focus', () => {
      const granted = options.focus?.shift() ?? true;
      if (granted && last.focus === start) held.add('focus');
      return granted;
    })),
    abandonFocus: (start) => (log.push('focus abandoned'), giveBack('focus', start), done('abandon', () => undefined)),
  };
  const c = new VoiceController({
    api,
    native,
    newRoom: () => {
      const r = new FakeRoom(log, options.connects?.shift());
      rooms.push(r);
      return r;
    },
    clock,
    random: () => 0.5,
    me: () => me,
    log: (m) => log.push(`log ${m}`),
    now: () => clock.now,
    hold: (...secrets) => options.held?.push(...secrets),
  });
  self = c;
  return { c, clock, log, rooms, reports, claims };
}

const steps = (log: string[]) => log.filter((l) => !l.startsWith('log '));

async function joined(r: Rig): Promise<void> {
  await r.c.join('general');
  await settle();
  assert.equal(r.c.state.phase, 'connected');
}

test('join: presence, permission, service, focus, session, room, in that order; nothing is sent', async () => {
  const r = rig();
  await joined(r);
  // (Then the deafen state is applied and presence is polled.)
  assert.deepEqual(steps(r.log).slice(0, 6), ['presence', 'permissions', 'service start', 'focus', 'session', 'room connect publish=true']);
  assert.equal(r.c.gate.open, false);
  assert.equal(r.c.state.transmitting, false);
  assert.ok(!r.log.includes('unmute'), 'joining unmutes nothing');
  assert.deepEqual(r.reports, [], 'and reports nothing');
});

test('hand-off: the same principal in the room warns first, and joins only on confirm', async () => {
  const r = rig({ ids: [3, me] });
  await r.c.join('general');
  await settle();
  assert.equal(r.c.state.phase, 'confirm');
  assert.match(r.c.state.warning ?? '', /another device/);
  assert.deepEqual(steps(r.log), ['presence'], 'no service, no session before the person agrees');
  await r.c.confirmJoin();
  await settle();
  assert.equal(r.c.state.phase, 'connected');
  assert.ok(r.log.includes('service start'));
});

test('hand-off: cancelling the warning joins nothing', async () => {
  const r = rig({ ids: [me] });
  await r.c.join('general');
  r.c.cancelJoin();
  assert.equal(r.c.state.phase, 'idle');
  assert.ok(!r.log.includes('service start'));
});

test('no warning when only other people are in the room', async () => {
  const r = rig({ ids: [3, 4] });
  await joined(r);
  assert.equal(r.c.state.warning, null);
});

test('microphone permission denied fails closed: no service, no session (M-P1)', async () => {
  const r = rig({ mic: 'microphone_denied' });
  await r.c.join('general');
  await settle();
  assert.equal(r.c.state.phase, 'idle');
  assert.match(r.c.state.why ?? '', /microphone/i);
  assert.deepEqual(steps(r.log), ['presence', 'permissions']);
});

test('a refused service start fails the join by name, with no session (M-P3)', async () => {
  const r = rig({ service: false });
  await r.c.join('general');
  await settle();
  assert.equal(r.c.state.phase, 'idle');
  assert.match(r.c.state.why ?? '', /ForegroundServiceStartNotAllowedException/);
  assert.ok(!r.log.includes('session'));
});

test('hold to talk: started is reported before the unmute; release mutes after the tail, then stopped', async () => {
  const r = rig();
  await joined(r);
  r.c.press();
  await settle();
  assert.equal(r.c.state.gateOpen, true);
  assert.deepEqual(r.reports, ['started']);
  assert.ok(r.log.includes('unmute'));
  assert.ok(r.log.indexOf('report started') < r.log.indexOf('unmute'));
  r.c.release();
  r.clock.advance(defaultTail);
  await settle();
  assert.ok(r.log.indexOf('mute') > r.log.indexOf('unmute'));
  assert.deepEqual(r.reports, ['started', 'stopped']);
  assert.ok(r.log.lastIndexOf('mute') < r.log.indexOf('report stopped'), 'stopped follows the mute');
});

test('a press past the bound shuts the gate and says so (M-F6)', async () => {
  const r = rig();
  await joined(r);
  r.c.press();
  await settle();
  r.clock.advance(phoneMax);
  await settle();
  assert.equal(r.c.state.gateOpen, false);
  assert.match(r.c.state.note ?? '', /30 s/);
  assert.deepEqual(r.reports, ['started', 'stopped']);
});

test('mute, deafen and listen-only keep the gate shut', async () => {
  const r = rig();
  await joined(r);
  r.c.setMuted(true);
  r.c.press();
  assert.equal(r.c.gate.open, false);
  r.c.setMuted(false);
  r.c.setDeafened(true);
  r.c.press();
  assert.equal(r.c.gate.open, false);
  assert.ok(r.log.includes('deafen true'));

  const listen = rig({ canPublish: false });
  await joined(listen);
  assert.equal(listen.c.state.listenOnly, true);
  listen.c.press();
  assert.equal(listen.c.gate.open, false);
  assert.ok(listen.log.includes('room connect publish=false'));
});

test('lifecycle: background, inactive, lock, interruption and stopped each shut a held press at once, and resume opens nothing', async () => {
  const cases: { name: string; start: (c: VoiceController) => void; end: (c: VoiceController) => void }[] = [
    { name: 'background', start: (c) => c.appState('background'), end: (c) => c.appState('active') },
    { name: 'inactive', start: (c) => c.appState('inactive'), end: (c) => c.appState('active') },
    { name: 'lock', start: (c) => c.screenLocked(true), end: (c) => c.screenLocked(false) },
    { name: 'interruption', start: (c) => c.interrupted(true), end: (c) => c.interrupted(false) },
    { name: 'stopped', start: (c) => c.activityStopped(true), end: (c) => c.activityStopped(false) },
  ];
  for (const t of cases) {
    const r = rig();
    await joined(r);
    r.c.press();
    await settle();
    assert.equal(r.c.gate.open, true, t.name);
    t.start(r.c);
    assert.equal(r.c.gate.open, false, `${t.name}: shut at once, with no tail`);
    await settle();
    assert.deepEqual(r.reports, ['started', 'stopped'], t.name);
    r.c.press();
    assert.equal(r.c.gate.open, false, `${t.name}: a press while blocked is ignored`);
    t.end(r.c);
    assert.equal(r.c.gate.open, false, `${t.name}: resume opens nothing`);
    assert.deepEqual(r.c.state.blocked, [], t.name);
    r.c.press();
    assert.equal(r.c.gate.open, true, `${t.name}: a new press opens it`);
  }
});

test('open mode: a sustained sound across a resume opens nothing until quiet and a fresh onset', async () => {
  const r = rig();
  await joined(r);
  r.c.setMode('open');
  r.c.level(0.9); // sound while latched
  r.clock.advance(1000);
  assert.equal(r.c.gate.open, false);
  r.c.appState('background');
  r.c.appState('active');
  for (let i = 0; i < 10; i++) {
    r.c.level(0.9);
    r.clock.advance(100);
  }
  assert.equal(r.c.gate.open, false, 'sound continues: still shut');
  r.c.level(0);
  r.clock.advance(500);
  r.c.level(0);
  assert.equal(r.c.gate.open, false, 'the quiet only released the latch');
  r.c.level(0.9);
  assert.equal(r.c.gate.open, true, 'a fresh onset opens it');
});

test('touch cancel shuts at once with no tail', async () => {
  const r = rig();
  await joined(r);
  r.c.press();
  await settle();
  r.c.cancel();
  assert.equal(r.c.gate.open, false);
});

test('a route change shuts an open gate (M-B2)', async () => {
  const r = rig();
  await joined(r);
  r.c.press();
  r.c.routeChanged('bluetooth');
  assert.equal(r.c.gate.open, false);
});

test('Leave: the gate shuts, stopped is reported, then the room goes, focus is abandoned and the service stops', async () => {
  const r = rig();
  await joined(r);
  r.c.press();
  await settle();
  const left = r.c.leave();
  await settle();
  r.clock.advance(reportWait * 2);
  await left;
  assert.equal(r.c.state.phase, 'idle');
  const order = steps(r.log);
  assert.ok(order.indexOf('report stopped') < order.indexOf('room disconnect'));
  assert.ok(order.indexOf('room disconnect') < order.indexOf('service stop'));
  assert.ok(order.includes('focus abandoned'));
});

test('duplicate_identity stops, says so and does not rejoin (M-S2)', async () => {
  const r = rig();
  await joined(r);
  r.rooms[0]?.events?.onDisconnected('duplicate_identity');
  await settle();
  r.clock.advance(60_000);
  await settle();
  assert.equal(r.c.state.phase, 'idle');
  assert.match(r.c.state.why ?? '', /Another device/);
  assert.equal(r.log.filter((l) => l === 'session').length, 1, 'no new session');
  assert.ok(r.log.includes('service stop'));
});

test('a connection lost in the foreground is retried through conchd with the gate shut; the app away leaves and says so (M-L7)', async () => {
  const fg = rig();
  await joined(fg);
  fg.rooms[0]?.events?.onDisconnected('lost');
  await settle();
  assert.equal(fg.c.state.phase, 'reconnecting');
  fg.clock.advance(1000);
  await settle();
  assert.equal(fg.c.state.phase, 'connected');
  assert.equal(fg.log.filter((l) => l === 'session').length, 2);
  assert.equal(fg.c.gate.open, false, 'the gate is shut after a reconnect');
  assert.ok(!fg.log.includes('unmute'));

  const bg = rig();
  await joined(bg);
  bg.c.appState('background');
  bg.rooms[0]?.events?.onDisconnected('lost');
  await settle();
  assert.equal(bg.c.state.phase, 'idle');
  assert.match(bg.c.state.why ?? '', /app was away/);
  assert.equal(bg.log.filter((l) => l === 'session').length, 1, 'no rejoin from the background');
});

// ---- a first connection that fails (#3748, M-R4)

const unreachable = 'Could not connect to voice. Voice may be unavailable on this server.';
const sessions = (r: Rig) => r.log.filter((l) => l === 'session').length;

const firstFailures: readonly { name: string; why?: string; options: Parameters<typeof rig>[0] }[] = [
  { name: 'the SDK reports the connection lost, then the error', options: { connects: [refused()] } },
  { name: 'the SDK reports a shutdown, then the error', options: { connects: [refused('server_shutdown')] } },
  { name: 'only the error', options: { connects: [() => Promise.reject(new Error('ConnectionError'))] } },
  { name: 'conchd cannot be reached for the session', why: 'Could not reach the server.', options: { sessions: [{ ok: false, failure: 'network' }] } },
  { name: 'conchd finds voice unavailable', options: { sessions: [{ ok: false, failure: 'invalid', status: 503, code: 'voice_unavailable' }] } },
];

for (const f of firstFailures) {
  test(`a first connection that fails ends with the sentence, out of voice, and can be joined again: ${f.name}`, async () => {
    const r = rig(f.options);
    const phases: string[] = [];
    r.c.subscribe(() => phases.push(r.c.state.phase));
    await r.c.join('general');
    await settle();
    assert.equal(r.c.state.phase, 'idle');
    assert.equal(r.c.state.why, f.why ?? unreachable);
    assert.ok(!phases.includes('reconnecting'), 'it never says Reconnecting');
    assert.equal(r.log.filter((l) => l === 'room disconnect').length, r.rooms.length, 'the room is let go of, and the call audio with it');
    assert.ok(r.log.includes('focus abandoned'));
    assert.ok(r.log.includes('service stop'));
    r.clock.advance(120_000);
    await settle();
    assert.equal(sessions(r), 1, 'nothing is tried again on its own');

    await joined(r);
    assert.equal(r.c.state.why, null);
    assert.equal(sessions(r), 2);
  });
}

const worked: readonly { name: string; cause: DisconnectCause }[] = [
  { name: 'lost', cause: 'lost' },
  { name: 'LiveKit shutting down', cause: 'server_shutdown' },
  // The channel's room was replaced: conchd names another one.
  { name: 'a move to another room', cause: 'room_deleted' },
  { name: 'a removal conchd answers with a session', cause: 'participant_removed' },
];

for (const w of worked) {
  test(`a connection that had worked is tried until it is back: ${w.name}`, async () => {
    const unavailable: VoiceSessionResult = { ok: false, failure: 'invalid', status: 503, code: 'voice_unavailable' };
    const connects: Connect[] = [];
    const answers: VoiceSessionResult[] = [];
    const r = rig({ connects, sessions: answers });
    await joined(r);
    connects.push(refused(), refused());
    answers.push({ ok: true, value: session() }, unavailable);
    r.rooms[0]?.events?.onDisconnected(w.cause);
    for (const tried of [2, 3, 4]) {
      await settle();
      assert.equal(r.c.state.phase, 'reconnecting');
      assert.equal(r.c.state.why, null);
      for (let waited = 0; waited < 4000 && sessions(r) < tried; waited += 250) {
        r.clock.advance(250);
        await settle();
      }
      assert.equal(sessions(r), tried);
    }
    // (The wait doubles each time.)
    r.clock.advance(10_000);
    await settle();
    assert.equal(r.c.state.phase, 'connected');
    assert.ok(!r.log.includes('service stop'), 'voice was never left');
  });
}

test('LiveKit let the phone in, and the connection is lost while the microphone is published: tried again', async () => {
  const r = rig({
    connects: [(events) => {
      events.onConnected();
      events.onDisconnected('lost');
      return Promise.reject(new Error('ConnectionError'));
    }, refused()],
  });
  await r.c.join('general');
  await settle();
  for (const tried of [2, 3]) {
    assert.equal(r.c.state.phase, 'reconnecting');
    assert.equal(r.c.state.why, null);
    r.clock.advance(2000);
    await settle();
    assert.equal(sessions(r), tried);
  }
  assert.equal(r.c.state.phase, 'connected');
});

test('LiveKit let the phone in, and the microphone cannot be had: the sentence, with no retry', async () => {
  const r = rig({
    connects: [(events) => {
      events.onConnected();
      return Promise.reject(new Error('NotReadableError'));
    }],
  });
  await r.c.join('general');
  await settle();
  r.clock.advance(120_000);
  await settle();
  assert.equal(r.c.state.phase, 'idle');
  assert.equal(r.c.state.why, unreachable);
  assert.equal(sessions(r), 1);
});

// Turned away while connecting, or once let in but before the microphone is there.
const aways: readonly { name: string; connect: Connect }[] = (['room_deleted', 'participant_removed'] as const).flatMap((cause) => [
  { name: cause, connect: refused(cause) },
  { name: `${cause}, once let in`, connect: (events: RoomEvents) => (events.onConnected(), refused(cause)(events)) },
]);

for (const a of aways) {
  test(`a first join that is only turned away asks at once, then with waits, and ends with the sentence: ${a.name}`, async () => {
    const r = rig({ connects: Array.from({ length: 20 }, () => a.connect) });
    await r.c.join('general');
    await settle();
    // random() is 0.5, so each wait is three quarters of 1 s, 2 s.
    for (const wait of [0, 750, 1500]) {
      const before = sessions(r);
      if (wait > 0) {
        r.clock.advance(wait - 1);
        await settle();
        assert.equal(sessions(r), before, 'not before its wait');
      }
      assert.equal(r.c.state.phase, 'reconnecting');
      r.clock.advance(wait > 0 ? 1 : 0);
      await settle();
      assert.equal(sessions(r), before + 1);
    }
    assert.equal(r.c.state.phase, 'idle');
    assert.equal(r.c.state.why, unreachable);
    assert.ok(r.log.includes('service stop'));
    r.clock.advance(120_000);
    await settle();
    assert.equal(sessions(r), turnedAwayMax);

    // The next Join counts from the start.
    void r.c.join('general');
    await settle();
    assert.equal(r.c.state.phase, 'reconnecting');
  });
}

test('a room replaced just at the join: the next session works', async () => {
  const r = rig({ connects: [refused('room_deleted')] });
  await r.c.join('general');
  await settle();
  r.clock.advance(0);
  await settle();
  assert.equal(r.c.state.phase, 'connected');
});

test('a room replaced while in voice is followed at once, however often', async () => {
  const r = rig();
  await joined(r);
  for (let i = 0; i < 3 * turnedAwayMax; i++) {
    r.rooms.at(-1)?.events?.onDisconnected('room_deleted');
    await settle();
    r.clock.advance(0);
    await settle();
    assert.equal(r.c.state.phase, 'connected');
  }
});

const goings: readonly { name: string; go: (r: Rig) => void }[] = [
  { name: 'Leave', go: (r) => void r.c.leave() },
  { name: 'signing out', go: (r) => void r.c.tearDown() },
  { name: 'the app swiped away', go: (r) => { deliver(r.c, { type: 'service', state: 'task_removed', detail: '' }); } },
];

for (const g of goings) {
  // The SDK ends an attempt it is told to give up with the same event and error.
  for (const when of ['before the connection fails', 'in the same moment', 'after it, while voice is being left'] as const) {
    test(`${g.name} ${when}: no sentence afterwards`, async () => {
      let fail = (): void => undefined;
      const r = rig({
        connects: [(events) => new Promise((_resolve, reject) => {
          fail = () => {
            events.onDisconnected('lost');
            reject(new Error('ConnectionError'));
          };
        })],
      });
      void r.c.join('general');
      await settle();
      assert.equal(r.c.state.phase, 'joining');
      const said: string[] = [];
      r.c.subscribe(() => {
        if (r.c.state.phase === 'idle' && r.c.state.why !== null) said.push(r.c.state.why);
      });
      if (when === 'after it, while voice is being left') {
        fail();
        // Up to the focus being given back, which is where the leaving waits.
        for (let i = 0; i < 20 && !r.log.includes('focus abandoned'); i++) await Promise.resolve();
        assert.ok(r.log.includes('focus abandoned') && !r.log.includes('service stop'));
        g.go(r);
      } else {
        g.go(r);
        if (when === 'before the connection fails') await settle();
        fail();
      }
      // (Leave waits at most this long for a last report.)
      await settle();
      r.clock.advance(5000);
      await settle();
      assert.equal(r.c.state.phase, 'idle');
      assert.deepEqual(said, []);
      assert.equal(r.c.state.why, null);
      assert.ok(r.log.includes('service stop'));
      assert.equal(sessions(r), 1);
    });
  }
}

// ---- leaving while joining (#3712)

// Each step of a join waits, and the person leaves during it.
const joinSteps: readonly { step: Step; phase: string }[] = [
  { step: 'presence', phase: 'checking' },
  { step: 'permissions', phase: 'joining' },
  { step: 'service', phase: 'joining' },
  { step: 'focus', phase: 'joining' },
  { step: 'session', phase: 'joining' },
  { step: 'room', phase: 'joining' },
];

// waitAt holds the first go at one step until let() is called.
function waitAt(step: Step): { let: () => void; options: NonNullable<Parameters<typeof rig>[0]>; holds: Set<'service' | 'focus'> } {
  let go = (): void => undefined;
  const late = new Promise<void>((resolve) => (go = resolve));
  let waited = false;
  const wait = (at: Step): Promise<void> | undefined => {
    if (at !== step || waited) return undefined;
    waited = true;
    return late;
  };
  const holds = new Set<'service' | 'focus'>();
  const connects: Connect[] = step === 'room' ? [(events) => late.then(() => { events.onConnected(); })] : [];
  return { let: () => { go(); }, options: { wait, holds, connects }, holds };
}

for (const { step, phase } of joinSteps) {
  test(`Leave while the join waits for ${step}: out at once, and what comes late is given back`, async () => {
    const w = waitAt(step);
    const r = rig(w.options);
    void r.c.join('general');
    await settle();
    assert.equal(r.c.state.phase, phase);
    void r.c.leave();
    await settle();
    // No time has passed: nothing is waited for.
    assert.equal(r.c.state.phase, 'idle');
    assert.equal(r.c.state.why, null);
    const asked = sessions(r);
    w.let();
    await settle();
    r.clock.advance(60_000);
    await settle();
    assert.equal(r.c.state.phase, 'idle');
    assert.equal(r.c.state.why, null);
    assert.deepEqual([...w.holds], [], 'neither the service nor the focus is kept');
    assert.equal(sessions(r), asked, 'and nothing more is asked for');
    assert.ok(r.rooms.every((room) => room.left), 'no room is left open');
  });

  for (const when of ['before the new join', 'during it'] as const) {
    test(`a join after that, with the late ${step} coming ${when}, has all it needs`, async () => {
      const w = waitAt(step);
      const r = rig(w.options);
      void r.c.join('general');
      await settle();
      void r.c.leave();
      await settle();
      if (when === 'before the new join') w.let();
      void r.c.join('general');
      await settle();
      w.let();
      await settle();
      assert.equal(r.c.state.phase, 'connected');
      assert.deepEqual([...w.holds].sort(), ['focus', 'service']);
      assert.deepEqual(r.rooms.filter((room) => !room.left), r.rooms.slice(-1), 'one room, the new one');
    });
  }
}

for (const step of ['service', 'focus'] as const) {
  test(`what ends an old ${step} ends it alone, however late Android does it`, async () => {
    const w = waitAt(step);
    const r = rig({ ...w.options, takes: 700 });
    void r.c.join('general');
    await settle();
    void r.c.leave();
    await settle();
    void r.c.join('general');
    await settle();
    w.let();
    await settle();
    r.clock.advance(700);
    await settle();
    assert.equal(r.c.state.phase, 'connected');
    assert.deepEqual([...w.holds].sort(), ['focus', 'service']);
  });

  test(`Android never answers about the ${step}: the join ends and says so, and the next one works`, async () => {
    const w = waitAt(step);
    const r = rig(w.options);
    void r.c.join('general');
    await settle();
    r.clock.advance(androidWait - 1);
    await settle();
    assert.equal(r.c.state.phase, 'joining');
    r.clock.advance(1);
    await settle();
    assert.equal(r.c.state.phase, 'idle');
    assert.match(r.c.state.why ?? '', /Android took too long/);
    assert.equal(sessions(r), 0);
    await joined(r);
    w.let();
    await settle();
    assert.deepEqual([...w.holds].sort(), ['focus', 'service'], 'the late answer takes nothing from the new join');
    await r.c.leave();
    assert.deepEqual([...w.holds], []);
  });

  test(`an answer about the ${step} after the wait, with no new join, is given back`, async () => {
    const w = waitAt(step);
    const r = rig(w.options);
    void r.c.join('general');
    await settle();
    r.clock.advance(androidWait);
    await settle();
    w.let();
    await settle();
    assert.equal(r.c.state.phase, 'idle');
    assert.deepEqual([...w.holds], []);
  });

  test(`a cancelled join whose ${step} is never answered does not hold up the next`, async () => {
    const r = rig(waitAt(step).options);
    void r.c.join('general');
    await settle();
    void r.c.leave();
    await settle();
    await joined(r);
  });
}

test('Leave ends although Android never says that the focus and the service are back', async () => {
  const r = rig({ wait: (step) => (step === 'stop' || step === 'abandon' ? new Promise(() => undefined) : undefined) });
  await joined(r);
  void r.c.leave();
  for (let i = 0; i < 2; i++) {
    await settle();
    r.clock.advance(giveBackWait);
  }
  await settle();
  assert.equal(r.c.state.phase, 'idle');
});

for (const how of ['leave', 'tearDown'] as const) {
  test(`the app coming back during ${how} does not ask for a lost focus again`, async () => {
    const w = waitAt('abandon');
    const r = rig(w.options);
    await joined(r);
    deliver(r.c, { type: 'focus', state: 'lost', detail: '' });
    void r.c[how]();
    await settle();
    assert.ok(r.log.includes('focus abandoned'));
    assert.equal(r.c.state.phase, 'connected', 'still on its way out');
    r.c.appState('active');
    await settle();
    w.let();
    await settle();
    assert.equal(r.c.state.phase, 'idle');
    assert.deepEqual([...w.holds], [], 'nobody would give it back');
  });
}

test('the app coming back twice asks for a lost focus once, and again after no answer', async () => {
  let asked = 0;
  const r = rig({ wait: (step) => (step === 'focus' && ++asked === 2 ? new Promise(() => undefined) : undefined) });
  await joined(r);
  deliver(r.c, { type: 'focus', state: 'lost', detail: '' });
  r.c.appState('active');
  r.c.appState('active');
  await settle();
  assert.equal(asked, 2);
  assert.deepEqual(r.c.state.blocked, ['interruption']);
  r.clock.advance(androidWait);
  await settle();
  r.c.appState('active');
  await settle();
  assert.equal(asked, 3);
  assert.deepEqual(r.c.state.blocked, []);
});

test('a join begun while the last credential is still being taken down is kept', async () => {
  const w = waitAt('abandon');
  const r = rig(w.options);
  void r.c.tearDown();
  await settle();
  await joined(r);
  w.let();
  await settle();
  assert.equal(r.c.state.phase, 'connected');
  assert.deepEqual([...w.holds].sort(), ['focus', 'service']);
});

test('the focus asked for again in voice, and granted after Leave, is given back', async () => {
  let go = (): void => undefined;
  const holds = new Set<'service' | 'focus'>();
  let asked = 0;
  const r = rig({ holds, wait: (step) => (step === 'focus' && ++asked === 2 ? new Promise((resolve) => (go = resolve)) : undefined) });
  await joined(r);
  deliver(r.c, { type: 'focus', state: 'lost', detail: '' });
  r.c.appState('active');
  await settle();
  assert.equal(asked, 2);
  void r.c.leave();
  await settle();
  go();
  await settle();
  assert.deepEqual([...holds], []);
});

const listed: readonly { name: string; connect?: Connect; goneAfter: number; phase: string; warned: boolean }[] = [
  // LiveKit may have let the phone in although the SDK has not said so yet.
  { name: 'left while connecting, and gone with the next pass', connect: () => new Promise(() => undefined), goneAfter: 1400, phase: 'connected', warned: false },
  { name: 'this phone, and gone with the next pass', goneAfter: 1400, phase: 'connected', warned: false },
  { name: 'still there after the bound, so another device', goneAfter: Infinity, phase: 'confirm', warned: true },
];

for (const l of listed) {
  test(`joining again while the server still lists the person: ${l.name}`, async () => {
    const ids: number[] = [];
    const r = rig({ ids, connects: l.connect === undefined ? [] : [l.connect] });
    void r.c.join('general');
    await settle();
    assert.equal(r.rooms.length, 1);
    ids.push(me);
    await r.c.leave();
    const left = r.clock.now;
    const warnings: string[] = [];
    r.c.subscribe(() => {
      if (r.c.state.warning !== null) warnings.push(r.c.state.warning);
    });
    void r.c.join('general');
    await settle();
    assert.equal(r.c.state.phase, 'checking');
    while (r.clock.now < left + departureBound) {
      r.clock.advance(100);
      if (r.clock.now - left >= l.goneAfter) ids.length = 0;
      await settle();
    }
    assert.equal(r.c.state.phase, l.phase);
    assert.equal(warnings.length > 0, l.warned);
  });
}

test('joining again elsewhere, or later, warns at once about another device', async () => {
  for (const [channel, wait] of [['random', 0], ['general', departureBound]] as const) {
    const ids: number[] = [];
    const r = rig({ ids });
    await joined(r);
    ids.push(me);
    await r.c.leave();
    r.clock.advance(wait);
    await r.c.join(channel);
    assert.equal(r.c.state.phase, 'confirm', channel);
  }
});

test('opening the app never joins voice', () => {
  const r = rig();
  r.c.appState('active');
  assert.equal(r.c.state.phase, 'idle');
  assert.deepEqual(steps(r.log), []);
});

test('tearDown (a dead credential) stops media without a report', async () => {
  const r = rig();
  await joined(r);
  r.c.press();
  await settle();
  await r.c.tearDown();
  assert.equal(r.c.state.phase, 'idle');
  assert.ok(r.log.includes('room disconnect'));
  assert.ok(r.log.includes('service stop'));
});

test('the bridge maps the OS signals; a focus gain only lifts the block', () => {
  assert.equal(appStateOf('active'), 'active');
  assert.equal(appStateOf('inactive'), 'inactive');
  assert.equal(appStateOf('background'), 'background');
  assert.equal(appStateOf('something new'), 'background');
  const calls: string[] = [];
  const sink = {
    appState: (s: string) => calls.push(`app ${s}`),
    screenLocked: (b: boolean) => calls.push(`lock ${b}`),
    interrupted: (b: boolean) => calls.push(`interrupted ${b}`),
    routeChanged: (r: string) => calls.push(`route ${r}`),
    taskRemoved: () => calls.push('task removed'),
    activityStopped: (b: boolean) => calls.push(`stopped ${b}`),
  };
  deliver(sink, { type: 'focus', state: 'lost', detail: '' });
  deliver(sink, { type: 'focus', state: 'duck', detail: '' });
  deliver(sink, { type: 'focus', state: 'lost_transient', detail: '' });
  deliver(sink, { type: 'focus', state: 'gained', detail: '' });
  deliver(sink, { type: 'lock', state: 'locked', detail: '' });
  deliver(sink, { type: 'lock', state: 'unlocked', detail: '' });
  deliver(sink, { type: 'route', state: 'changed', detail: 'bluetooth' });
  deliver(sink, { type: 'service', state: 'task_removed', detail: '' });
  deliver(sink, { type: 'service', state: 'started', detail: '' });
  deliver(sink, { type: 'activity', state: 'stopped', detail: '' });
  deliver(sink, { type: 'activity', state: 'started', detail: '' });
  deliver(sink, { type: 'activity', state: 'paused', detail: '' });
  deliver(sink, { type: 'unknown', state: 'x', detail: '' });
  assert.deepEqual(calls, ['interrupted true', 'interrupted true', 'interrupted false', 'lock true', 'lock false', 'route bluetooth', 'task removed', 'stopped true', 'stopped false']);
});

test('a permanent focus loss does not outlive Leave: lost, leave, join, and a press opens', async () => {
  const r = rig();
  await joined(r);
  deliver(r.c, { type: 'focus', state: 'lost', detail: '' });
  assert.deepEqual(r.c.state.blocked, ['interruption']);
  r.c.press();
  assert.equal(r.c.gate.open, false, 'blocked by the loss');
  await r.c.leave();
  assert.deepEqual(r.c.state.blocked, [], 'abandoning the focus clears the reason: no gain will ever come');
  await joined(r);
  assert.deepEqual(r.c.state.blocked, []);
  r.c.press();
  assert.equal(r.c.gate.open, true, 'a fresh press opens');
});

test('the same holds for tear-down (a dead credential)', async () => {
  const r = rig();
  await joined(r);
  deliver(r.c, { type: 'focus', state: 'lost', detail: '' });
  await r.c.tearDown();
  assert.deepEqual(r.c.state.blocked, []);
  await joined(r);
  r.c.press();
  assert.equal(r.c.gate.open, true);
});

test('a denied focus request holds the block and says so; a later grant lifts it only, and talking needs a fresh press', async () => {
  const r = rig({ focus: [false, true] });
  await joined(r);
  assert.deepEqual(r.c.state.blocked, ['interruption']);
  assert.match(r.c.state.note ?? '', /Another app has the audio/);
  r.c.press();
  assert.equal(r.c.gate.open, false);
  r.c.appState('background');
  r.c.appState('active');
  await settle();
  assert.equal(r.log.filter((l) => l === 'focus').length, 2, 'the focus was asked for again on return');
  assert.deepEqual(r.c.state.blocked, []);
  assert.equal(r.c.gate.open, false, 'the grant opened nothing');
  r.c.press();
  assert.equal(r.c.gate.open, true);
});

test('after a permanent loss the focus is asked for again when the app is next active, and not for a transient one', async () => {
  const r = rig();
  await joined(r);
  deliver(r.c, { type: 'focus', state: 'lost_transient', detail: '' });
  r.c.appState('active');
  await settle();
  assert.equal(r.log.filter((l) => l === 'focus').length, 1, 'a transient loss waits for its gain');
  deliver(r.c, { type: 'focus', state: 'gained', detail: '' });
  deliver(r.c, { type: 'focus', state: 'lost', detail: '' });
  r.c.appState('active');
  await settle();
  assert.equal(r.log.filter((l) => l === 'focus').length, 2);
  assert.deepEqual(r.c.state.blocked, []);
});

test('open mode: a route change under an open gate arms the resume latch', async () => {
  const r = rig();
  await joined(r);
  r.c.setMode('open');
  r.c.level(0.9);
  r.clock.advance(1000);
  r.c.level(0);
  r.clock.advance(500);
  r.c.level(0);
  r.c.level(0.9);
  assert.equal(r.c.gate.open, true);
  r.c.routeChanged('bluetooth');
  assert.equal(r.c.gate.open, false);
  for (let i = 0; i < 5; i++) {
    r.c.level(0.9);
    r.clock.advance(100);
  }
  assert.equal(r.c.gate.open, false, 'the same sound does not reopen it');
  r.c.level(0);
  r.clock.advance(500);
  r.c.level(0);
  r.c.level(0.9);
  assert.equal(r.c.gate.open, true, 'quiet, then a fresh onset');
});

test('swiping the app away ends voice', async () => {
  const r = rig();
  await joined(r);
  deliver(r.c, { type: 'service', state: 'task_removed', detail: '' });
  await settle();
  assert.equal(r.c.state.phase, 'idle');
  assert.ok(r.log.includes('room disconnect'));
});

test('presence follows the joined channel, not the one on screen', async () => {
  const asked: string[] = [];
  const r = rig({ idsByChannel: { a: [3], b: [9] }, asked });
  r.c.watch('a');
  await r.c.join('a');
  await settle();
  assert.deepEqual(r.c.state.participants.map((p) => p.principal_id), [3]);
  asked.length = 0;
  r.c.watch('b'); // the Voice view of another channel opens
  await settle();
  assert.deepEqual(r.c.state.participants.map((p) => p.principal_id), [3], 'A is still the room shown');
  r.clock.advance(3000);
  await settle();
  assert.ok(asked.length > 0 && asked.every((ch) => ch === 'a'), 'only A is polled');
  r.c.watch(null); // B's view closes: A keeps polling
  asked.length = 0;
  r.clock.advance(3000);
  await settle();
  assert.ok(asked.includes('a'));
});

// The permission prompt takes the activity out of the foreground (Android shows
// it in front), so the app reports 'background' before it answers.
const promptAway = (answer: boolean) => (_clock: FakeClock, self: () => VoiceController): Promise<boolean> => {
  self().appState('background');
  return Promise.resolve(answer);
};

const captures = (log: string[]) => log.filter((l) => l.startsWith('capture')).length;

test('camera tap: a grant just before the app goes away starts nothing when timers were frozen across a long gap', async () => {
  const r = rig({ prompt: promptAway(true) });
  await joined(r);
  const tap = r.c.cameraTap();
  await settle();
  // Backgrounded: React Native's timers are paused. A minute passes on the
  // wall clock and no tick runs; then the app returns.
  r.clock.now += 60_000;
  r.c.appState('active');
  r.clock.advance(100);
  await tap;
  await settle();
  assert.equal(captures(r.log), 0, 'no capture on resume, with no new tap');
  assert.equal(r.c.state.cameraExtra, tapAgain);
  assert.equal(r.c.state.cameraOn, false);
});

test('camera tap: the foreground back within the wait starts the camera', async () => {
  const r = rig({ prompt: promptAway(true) });
  await joined(r);
  const tap = r.c.cameraTap();
  await settle();
  r.clock.advance(300);
  r.c.appState('active');
  r.clock.advance(100);
  await tap;
  await settle();
  assert.equal(captures(r.log), 1);
});

test('camera tap: a block that begins after the permission answer abandons the tap', async () => {
  const r = rig({ prompt: promptAway(true) });
  await joined(r);
  const tap = r.c.cameraTap();
  await settle();
  r.c.screenLocked(true); // a new reason, after the answer
  r.c.appState('active');
  r.c.screenLocked(false); // every block has lifted again
  r.clock.advance(100);
  await tap;
  await settle();
  assert.equal(captures(r.log), 0);
  assert.equal(r.c.state.cameraExtra, tapAgain);
});

test('camera tap: the activity stopping after the answer abandons the tap', async () => {
  const r = rig({ prompt: promptAway(true) });
  await joined(r);
  const tap = r.c.cameraTap();
  await settle();
  r.c.activityStopped(true);
  r.c.appState('active');
  r.c.activityStopped(false);
  r.clock.advance(100);
  await tap;
  await settle();
  assert.equal(captures(r.log), 0);
  assert.equal(r.c.state.cameraExtra, tapAgain);
});

test('camera tap: dialog background, stopped, started, then Allow and active: no capture, and the person is told to tap again', async () => {
  const { r, d, tap } = await pendingTap();
  r.c.activityStopped(true); // Home over the dialog
  r.c.activityStopped(false); // back
  d.answer(true);
  r.c.appState('active');
  r.clock.advance(3000);
  await tap;
  await settle();
  assert.equal(captures(r.log), 0);
  assert.ok(!r.log.some((l) => l.startsWith('claim ')));
  assert.equal(r.c.state.cameraOn, false);
  assert.equal(r.c.state.cameraExtra, tapAgain, 'N1: a granted answer after an abandoned tap says tap again');
});

test('Home is background and stopped together: active alone lifts both, opens nothing, and a press is needed', async () => {
  const r = rig();
  await joined(r);
  r.c.appState('background');
  r.c.activityStopped(true);
  assert.deepEqual([...r.c.state.blocked].sort(), ['background', 'stopped']);
  r.c.appState('active');
  r.c.activityStopped(false); // the services.ts resync on 'active'
  assert.deepEqual(r.c.state.blocked, []);
  assert.equal(r.c.gate.open, false, 'nothing opens by itself');
  assert.equal(r.c.state.cameraOn, false);
  assert.equal(captures(r.log), 0);
  r.c.press();
  assert.equal(r.c.gate.open, true, 'a press opens it');
});

test('a stopped the native side left on (a missed start) is lifted by the resync on active', async () => {
  const r = rig();
  await joined(r);
  r.c.activityStopped(true); // an activity opened and closed; the start was missed
  r.c.press();
  assert.equal(r.c.gate.open, false, 'stuck: the gate is shut while the app is in front');
  r.c.appState('active'); // AppState alone does not lift it
  assert.deepEqual(r.c.state.blocked, ['stopped']);
  r.c.activityStopped(false); // services.ts calls this on every active
  assert.deepEqual(r.c.state.blocked, []);
  r.c.press();
  assert.equal(r.c.gate.open, true);
});

test('camera tap: a tap in flight does not survive Leave', async () => {
  const r = rig({ prompt: promptAway(true) });
  await joined(r);
  const tap = r.c.cameraTap();
  await settle();
  const leaving = r.c.leave();
  r.clock.advance(2000);
  await leaving;
  r.c.appState('active');
  r.clock.advance(300);
  await tap;
  await settle();
  assert.equal(captures(r.log), 0);
  assert.equal(r.c.state.cameraOn, false);
  assert.equal(r.c.state.phase, 'idle');
});

// ---- a tap waiting on the permission answer is abandoned (the Android port of
// the iOS review fixes, d67e9336). The answer is held back by the test, so the
// tap is still inside permission() when each of these happens; the dialog's own
// first 'background' has already come.
function deferred(): { promise: Promise<boolean>; answer: (allowed: boolean) => void } {
  let answer: (allowed: boolean) => void = () => undefined;
  const promise = new Promise<boolean>((resolve) => {
    answer = resolve;
  });
  return { promise, answer };
}

async function pendingTap() {
  const d = deferred();
  const r = rig({ prompt: () => d.promise });
  await joined(r);
  const tap = r.c.cameraTap();
  await settle();
  r.c.appState('background'); // the permission dialog
  return { r, d, tap };
}

test('camera tap: before the answer, each of these abandons it: no capture, no claim, even if Allow comes later', async (t) => {
  const cases: { name: string; happen: (r: Rig) => Promise<void> | void }[] = [
    { name: 'a screen lock', happen: (r) => r.c.screenLocked(true) },
    { name: 'a second background', happen: (r) => (r.c.appState('active'), r.c.appState('background')) },
    { name: 'an interruption', happen: (r) => r.c.interrupted(true) },
    // Home or Recents over the dialog: AppState says nothing, the native stop does.
    { name: 'the activity stopping (Home over the dialog)', happen: (r) => r.c.activityStopped(true) },
    { name: 'tear-down', happen: (r) => r.c.tearDown() },
    { name: 'Leave', happen: async (r) => { const leaving = r.c.leave(); r.clock.advance(2000); await leaving; } },
    { name: 'a lost connection', happen: (r) => r.rooms[0]?.events?.onDisconnected('lost') },
    { name: 'reconnecting', happen: (r) => r.rooms[0]?.events?.onReconnecting() },
    { name: 'a tap on the button, which reads Turn camera off', happen: (r) => r.c.cameraTap() },
  ];
  // One subtest per case, so each row passes or fails on its own.
  for (const c of cases) await t.test(c.name, async () => {
    const { r, d, tap } = await pendingTap();
    await c.happen(r);
    await settle();
    r.clock.now += 120_000; // the Allow comes minutes later
    d.answer(true);
    r.c.appState('active');
    r.c.screenLocked(false);
    r.c.interrupted(false);
    r.c.activityStopped(false);
    r.clock.advance(3000);
    await tap;
    await settle();
    assert.equal(captures(r.log), 0, `${c.name}: no capture`);
    assert.ok(!r.log.some((l) => l.startsWith('claim ')), `${c.name}: no claim`);
    assert.equal(r.c.state.cameraOn, false, c.name);
  });
});

test('camera tap: the dialog alone (one background, then the answer) still starts the camera, measured from the answer', async () => {
  const { r, d, tap } = await pendingTap();
  r.clock.now += 120_000; // the dialog stayed up a long while
  d.answer(true);
  r.c.appState('active');
  r.clock.advance(100);
  await tap;
  await settle();
  assert.equal(captures(r.log), 1);
});

test('camera tap: the dialog reaching JavaScript only after the answer fails shut: whatever started is stopped at once and the camera is off', async () => {
  const d = deferred();
  const r = rig({ prompt: () => d.promise });
  await joined(r);
  const tap = r.c.cameraTap();
  await settle();
  d.answer(true);
  await settle(); // nothing blocks yet: the capture may begin
  r.c.appState('background'); // the late dialog event: the lifecycle stops it
  await settle();
  r.c.appState('active');
  r.clock.advance(3000);
  await tap;
  await settle();
  // Fails shut means: whatever began was stopped by the lifecycle, and every
  // claim taken was released. Not "nothing started": the capture may begin
  // before the late dialog event arrives.
  assert.equal(r.c.state.cameraOn, false);
  assert.ok(captures(r.log) === 0 || r.log.includes('camera stop'), 'any capture that began was stopped');
  const claims = r.log.filter((l) => l.startsWith('claim ')).length;
  const releases = r.log.filter((l) => l.startsWith('release ')).length;
  assert.equal(releases, claims, 'every claim is released');
  assert.deepEqual(r.c.state.camera, { kind: 'off', ended: 'lifecycle' });
});

test('camera tap: Leave then join clears a stale note (reset tells the screen)', async () => {
  const r = rig({ canPublish: false });
  await joined(r);
  await r.c.cameraTap();
  assert.notEqual(r.c.state.cameraExtra, null, 'Listen only says why');
  await r.c.leave();
  await r.c.join('general');
  assert.equal(r.c.state.cameraExtra, null, 'the old note does not carry into the next join');
});

test('tear-down stops the capture first, then drops the room, then waits for the release', async () => {
  const r = rig();
  await joined(r);
  await r.c.cameraTap();
  await settle();
  assert.equal(r.c.state.camera.kind, 'sending');
  await r.c.tearDown();
  const stop = r.log.indexOf('camera stop');
  const drop = r.log.indexOf('room disconnect');
  assert.ok(stop >= 0 && drop > stop, 'capture stopped before the room went');
});

test('a reconnect tells the room what to receive again', async () => {
  const r = rig();
  await joined(r);
  const room = r.rooms[0];
  assert.ok(room !== undefined);
  const before = room.wants.length;
  room.events?.onReconnecting();
  room.events?.onReconnected();
  assert.ok(room.wants.length >= before + 2);
});

test('open mode: leaving the joined Voice view shuts the open gate, and it needs quiet and a fresh onset to reopen', async () => {
  const r = rig();
  await joined(r);
  r.c.watch('general');
  r.c.setMode('open');
  r.c.level(0);
  r.clock.advance(500);
  r.c.level(0.9);
  assert.equal(r.c.gate.open, true);
  r.c.watch(null); // Back to Channels: the probe is gone, no more samples
  assert.equal(r.c.gate.open, false, 'shut at once');
  // The view comes back, with the same sound still there.
  r.c.watch('general');
  for (let i = 0; i < 5; i++) {
    r.c.level(0.9);
    r.clock.advance(100);
  }
  assert.equal(r.c.gate.open, false, 'no reopen on the same sound');
  r.c.level(0);
  r.clock.advance(500);
  r.c.level(0);
  r.c.level(0.9);
  assert.equal(r.c.gate.open, true, 'quiet, then a fresh onset');
});

test('open mode: with no view and no samples at all the watchdog shuts the gate', async () => {
  const r = rig();
  await joined(r);
  r.c.setMode('open');
  r.c.level(0);
  r.clock.advance(500);
  r.c.level(0.9);
  assert.equal(r.c.gate.open, true);
  r.clock.advance(1600);
  assert.equal(r.c.gate.open, false);
});

test('a press held while the joined Voice view unmounts shuts at once', async () => {
  const r = rig();
  await joined(r);
  r.c.watch('general');
  r.c.press();
  assert.equal(r.c.gate.open, true);
  r.c.watch(null);
  assert.equal(r.c.gate.open, false);
  await settle();
  assert.deepEqual(r.reports, ['started', 'stopped']);
});

test('another channel\'s view closing does not shut the joined channel\'s gate', async () => {
  const r = rig();
  await joined(r);
  r.c.press();
  r.c.watch('elsewhere');
  r.c.watch(null);
  assert.equal(r.c.gate.open, true);
});

test('the LiveKit grant fields are registered with the diagnostics', async () => {
  const held: string[] = [];
  const r = rig({ livekitUrl: 'wss://livekit.example.me:7880', held });
  await joined(r);
  assert.deepEqual(held, ['voice-room-test', 'voice-token-test', 'wss://livekit.example.me:7880', 'livekit.example.me:7880', 'livekit.example.me']);
});
