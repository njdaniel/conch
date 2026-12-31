/// <reference types="node" />
// The open microphone over its pauses (#3653): the real controller on the real
// logic/microphone.ts, against a fake LiveKit and a fake device that gives
// samples only while something records.
import test from 'node:test';
import assert from 'node:assert/strict';
import { VoiceController, type VoiceState } from '../src/app/controller';
import type { VoicePresenceV3 } from '../src/logic/schema/generated';
import { noSamplesLine, OpenMicrophone, sampleWait } from '../src/logic/openMicrophone';
import { FakeLiveKit, FakePhone } from './fakeLiveKit';
import { FakeClock, settle } from './fakes';

const me = 7;
const joined_at = '2026-12-30T10:00:00Z';
const heldTooLong = 'The microphone shut after 30 s of one press. Release and press again.';

function rig() {
  const clock = new FakeClock();
  const phone = new FakePhone();
  const server = { muted: false, holdReports: null as Promise<void> | null };
  const seen: VoiceState[] = [];
  const c = new VoiceController({
    api: {
      presence: () => {
        const person = { principal_id: me, can_publish: true, transmitting: false, joined_at, ...(server.muted ? { server_muted: true as const } : {}) };
        const value: VoicePresenceV3 = { schema: 'conch.voice_presence.v3', channel_id: 1, configured: true, available: true, rooms: phone.rooms.length > 0 ? [{ participants: [person] }] : [] };
        return Promise.resolve({ ok: true, value } as const);
      },
      voiceSession: () => Promise.resolve({ ok: true, value: { livekit_url: 'wss://lk.example', identity: 'p7', rooms: [{ room: 'room-one', token: 'token-one', can_publish: true, expires_at: joined_at }] } } as const),
      reportTransmit: async () => {
        if (server.holdReports !== null) await server.holdReports;
        return 'ok';
      },
      claimCamera: () => Promise.resolve({ ok: true, value: { principal_id: me, started_at: joined_at } } as const),
      releaseCamera: () => Promise.resolve(null),
    },
    native: {
      ensurePermissions: () => Promise.resolve('granted'),
      ensureCameraPermission: () => Promise.resolve(true),
      startService: () => Promise.resolve(),
      stopService: () => Promise.resolve(),
      requestFocus: () => Promise.resolve(true),
      abandonFocus: () => Promise.resolve(),
    },
    newRoom: () => new FakeLiveKit(phone, clock),
    clock,
    random: () => 0.5,
    me: () => me,
    log: () => undefined,
    now: () => clock.now,
  });
  c.subscribe(() => seen.push(c.state));
  // The level probe: a sample every 100 ms, but only from a device that records.
  const sound = async (level: number, ms: number): Promise<void> => {
    for (let at = 0; at < ms; at += 100) {
      if (phone.recording && !phone.deviceDead && c.state.mode === 'open') c.level(level);
      clock.advance(100);
      await settle();
      await settle();
    }
  };
  return { c, clock, phone, server, seen, sound };
}
type Rig = ReturnType<typeof rig>;

async function joined(mode: 'open' | 'ptt' = 'open'): Promise<Rig> {
  const r = rig();
  r.c.setMode(mode);
  r.c.watch('general');
  await r.c.join('general');
  await r.sound(0, 1000);
  assert.equal(r.c.state.phase, 'connected');
  return r;
}

// A first stretch of speech and the pause after it: WebRTC has stopped, and the
// app holds the recording.
async function paused(): Promise<Rig> {
  const r = await joined();
  await r.sound(0.9, 1000);
  assert.equal(r.phone.heard, true);
  await r.sound(0, 1500);
  assert.equal(r.phone.heard, false);
  assert.equal(r.phone.webrtc, null, 'WebRTC records nothing');
  return r;
}

test('every stretch of speech is heard, and nothing goes to WebRTC in the pauses', async () => {
  const r = await joined();
  for (const pause of [2000, 10_000, 60_000, 2000, 0]) {
    await r.sound(0.9, 2000);
    assert.equal(r.phone.heard, true, `heard before the pause of ${pause} ms`);
    assert.equal(r.phone.kept, false, 'WebRTC records on its own');
    await r.sound(0, 1000);
    for (let at = 1000; at < pause; at += 1000) {
      assert.equal(r.phone.heard, false);
      assert.equal(r.phone.webrtc, null);
      assert.equal(r.phone.recording, true);
      await r.sound(0, 1000);
    }
  }
  assert.equal(r.phone.crashed, false);
  assert.ok(r.seen.every((s) => !s.openDead));
  assert.equal(r.phone.captures.length, 1, 'one capture');
});

const lettingGo: [string, (r: Rig) => unknown, ((r: Rig) => unknown)?][] = [
  ['hold to talk', (r) => r.c.setMode('ptt'), (r) => r.c.setMode('open')],
  ['muted', (r) => r.c.setMuted(true), (r) => r.c.setMuted(false)],
  ['deafened', (r) => r.c.setDeafened(true), (r) => r.c.setDeafened(false)],
  ['an interruption', (r) => r.c.interrupted(true), (r) => r.c.interrupted(false)],
  ['the lock screen', (r) => r.c.screenLocked(true), (r) => r.c.screenLocked(false)],
  ['the app away', (r) => r.c.appState('background'), (r) => r.c.appState('active')],
  ['the Voice view closed', (r) => r.c.watch(null), (r) => r.c.watch('general')],
  ['muted by a moderator', (r) => ((r.server.muted = true), r.phone.room.permit(false))],
  ['Leave', (r) => void r.c.leave()],
  ['the session over', (r) => void r.c.tearDown()],
  ['the microphone gone', (r) => r.phone.room.endCapture()],
];
for (const [name, away, back] of lettingGo) {
  test(`in a pause the device stops recording: ${name}`, async () => {
    const r = await paused();
    assert.equal(r.phone.kept, true);
    away(r);
    assert.equal(r.phone.recording, false, 'at once');
    await r.sound(0.9, sampleWait + 1000);
    assert.equal(r.phone.recording, false);
    assert.equal(r.phone.heard, false);
    assert.ok(r.seen.every((s) => !s.openDead), 'and no word of a fault');
    if (back === undefined) return;
    back(r);
    await r.sound(0, 1000);
    await r.sound(0.9, 1000);
    assert.equal(r.phone.crashed, false);
    assert.equal(r.phone.heard, r.c.state.mode === 'open', 'and it works again');
  });
}

test('hold to talk: nothing records between two presses', async () => {
  const r = await joined('ptt');
  for (let i = 0; i < 3; i++) {
    r.c.press();
    await r.sound(0, 500);
    assert.equal(r.phone.heard, true);
    r.c.release();
    await r.sound(0, 500);
    assert.equal(r.phone.recording, false);
  }
});

test('after a full reconnect in a pause the open microphone goes on', async () => {
  const r = await paused();
  r.phone.room.reconnect({ during: () => assert.equal(r.phone.recording, false) });
  await r.sound(0, 1000);
  // Published again, WebRTC records it although it is muted. The app doesn't hold
  // it too: the server may end the connection now.
  assert.ok(r.phone.webrtc !== null);
  assert.equal(r.phone.kept, false);
  for (let i = 0; i < 2; i++) {
    await r.sound(0.9, 1000);
    assert.equal(r.phone.heard, true);
    await r.sound(0, 2000);
    assert.equal(r.phone.heard, false);
  }
  assert.equal(r.phone.crashed, false);
});

test('unmuted by somebody else in a pause: WebRTC takes the recording over, and it is muted again', async () => {
  const r = await paused();
  const track = r.phone.captures[0];
  assert.ok(track !== undefined);
  void track.unmute();
  assert.equal(r.phone.kept, false);
  void track.mute();
  assert.equal(r.phone.kept, true);
  assert.equal(r.phone.crashed, false);
});

test('samples that stop are told, and the word goes once they are back', async () => {
  const r = await paused();
  r.phone.deviceDead = true;
  await r.sound(0, 2 * sampleWait);
  assert.equal(r.c.state.openDead, true);
  assert.equal(r.phone.heard, false);
  r.phone.deviceDead = false;
  await r.sound(0, 100);
  assert.equal(r.c.state.openDead, false);
  await r.sound(0.9, 500);
  assert.equal(r.phone.heard, true);
  // Under an open gate the watchdog shuts it first (gate.ts).
  r.phone.deviceDead = true;
  await r.sound(0.9, 2 * sampleWait);
  assert.equal(r.phone.heard, false);
  assert.equal(r.c.state.openDead, true);
  assert.match(noSamplesLine, /isn't working/);
});

test('the watch on the samples: only while they are wanted', () => {
  const clock = new FakeClock();
  const told: string[] = [];
  const m = new OpenMicrophone({ clock, listen: (on) => told.push(`listen ${on}`), onDead: (dead) => told.push(`dead ${dead}`) });
  clock.advance(sampleWait * 2);
  m.want(true);
  m.want(true);
  clock.advance(sampleWait - 1);
  assert.deepEqual(told, ['listen true']);
  clock.advance(1);
  m.want(false);
  clock.advance(sampleWait * 2);
  assert.deepEqual(told, ['listen true', 'dead true', 'listen false', 'dead false']);
});

// ---- a microphone that nobody waits for (#3654)

const step = async (r: Rig, ms: number): Promise<void> => {
  for (let at = 0; at < ms; at += 10) {
    r.clock.advance(10);
    await settle();
  }
};

for (const after of [0, 10, 400, 6000]) {
  test(`hold to talk: nothing records before the first press (WebRTC begins after ${after} ms)`, async () => {
    const r = rig();
    r.phone.recordsAfter = after;
    r.c.watch('general');
    await r.c.join('general');
    await step(r, after + 300);
    assert.equal(r.c.state.phase, 'connected');
    assert.equal(r.phone.recording, false);
    assert.equal(r.phone.restates, 1);
    assert.equal(r.phone.captures[0]?.unmutes, 0, 'never unmuted for it');
    for (let i = 0; i < 2; i++) {
      r.c.press();
      await step(r, 300);
      assert.equal(r.phone.heard, true);
      r.c.release();
      await step(r, 500);
      assert.equal(r.phone.recording, false);
    }
    // The open microphone finds a level to listen to.
    r.c.setMode('open');
    await r.sound(0, 1000);
    await r.sound(0.9, 500);
    assert.equal(r.phone.heard, true);
    assert.equal(r.phone.crashed, false);
  });
}

const again: [string, (r: Rig) => Promise<void>][] = [
  ['a full reconnect', async (r) => r.phone.room.reconnect()],
  [
    'a lifted mute',
    async (r) => {
      r.server.muted = true;
      r.phone.room.permit(false);
      await step(r, 500);
      r.server.muted = false;
      r.phone.room.permit(true);
    },
  ],
];
for (const [name, happens] of again) {
  test(`hold to talk: nothing records after ${name}`, async () => {
    const r = await joined('ptt');
    assert.equal(r.phone.recording, false);
    r.phone.recordsAfter = 50;
    const { restates } = r.phone;
    await happens(r);
    await step(r, 400);
    assert.equal(r.phone.restates, restates + 1, 'WebRTC began again, and was stopped');
    assert.equal(r.phone.recording, false);
    assert.equal(r.phone.heard, false);
  });
}

const beforeSpeech: [string, (r: Rig) => void, (r: Rig) => void][] = [
  ['push to talk', (r) => r.c.setMode('ptt'), (r) => r.c.setMode('open')],
  ['muted', (r) => r.c.setMuted(true), (r) => r.c.setMuted(false)],
  ['the lock screen', (r) => r.c.screenLocked(true), (r) => r.c.screenLocked(false)],
];
for (const [name, away, back] of beforeSpeech) {
  test(`the open microphone before the first word: ${name} ends the recording, and it goes on after`, async () => {
    const r = await joined('open');
    assert.ok(r.phone.webrtc !== null, 'left alone while it listens');
    assert.equal(r.phone.restates, 0);
    away(r);
    await step(r, 300);
    assert.equal(r.phone.recording, false);
    back(r);
    await r.sound(0, 1000);
    await r.sound(0.9, 500);
    assert.equal(r.phone.heard, true);
    assert.equal(r.phone.crashed, false);
  });
}

test('the open microphone taken up at any moment of the ending gets a level', async () => {
  for (let at = 0; at <= 260; at += 10) {
    const r = rig();
    r.c.watch('general');
    await r.c.join('general');
    await step(r, at);
    r.c.setMode('open');
    await r.sound(0, 1000);
    await r.sound(0.9, 500);
    assert.equal(r.phone.heard, true, `after ${at} ms`);
    assert.equal(r.phone.crashed, false, `after ${at} ms`);
  }
});

test('a press at any moment of the ending is heard, and the recording ends with it', async () => {
  for (let at = 0; at <= 260; at += 10) {
    const r = rig();
    r.c.watch('general');
    await r.c.join('general');
    await step(r, at);
    r.c.press();
    await step(r, 300);
    assert.equal(r.phone.heard, true, `after ${at} ms`);
    r.c.release();
    await step(r, 500);
    assert.equal(r.phone.recording, false, `after ${at} ms`);
    assert.equal(r.phone.crashed, false, `after ${at} ms`);
  }
});

test('a full reconnect at any moment of the ending: the new recording is ended too', async () => {
  for (let at = 0; at <= 260; at += 10) {
    const r = rig();
    r.c.watch('general');
    await r.c.join('general');
    await step(r, at);
    r.phone.recordsAfter = 400;
    r.phone.room.reconnect();
    await step(r, 1000);
    assert.equal(r.phone.recording, false, `after ${at} ms`);
  }
});

test('a press while WebRTC still records leaves it alone, waiting for the answer and sending', async () => {
  const r = rig();
  r.c.watch('general');
  await r.c.join('general');
  let answer = (): void => undefined;
  r.server.holdReports = new Promise((resolve) => (answer = resolve));
  r.c.press();
  for (let i = 0; i < 5; i++) {
    await step(r, 100);
    assert.ok(r.phone.webrtc !== null);
  }
  answer();
  await step(r, 5000);
  assert.equal(r.phone.heard, true);
  assert.equal(r.phone.restates, 0);
  assert.equal(r.phone.kept, false);
});

test('a press records at once, before the server has answered; given up, it ends', async () => {
  const r = await joined('ptt');
  r.server.holdReports = new Promise(() => undefined);
  r.c.press();
  assert.equal(r.phone.kept, true);
  await step(r, 100);
  assert.equal(r.phone.heard, false);
  r.c.cancel();
  assert.equal(r.phone.recording, false);
  await step(r, 3000);
  assert.equal(r.phone.recording, false);
  assert.ok(r.seen.every((s) => !s.transmitting));
});

test('a recording that does not stop is never held by the app too, and is tried again', async () => {
  const r = rig();
  r.phone.refuseRestate = true;
  r.c.watch('general');
  await r.c.join('general');
  await step(r, 2500);
  assert.ok(r.phone.webrtc !== null);
  assert.ok(r.phone.restates > 1 && r.phone.restates < 5, 'not without a pause');
  r.c.press();
  assert.equal(r.phone.kept, false);
  r.c.cancel();
  r.phone.refuseRestate = false;
  await step(r, 1500);
  assert.equal(r.phone.recording, false);
  // Left while it waits for the next recording to begin.
  r.phone.recordsAfter = 5000;
  r.phone.room.reconnect();
  await step(r, 100);
  void r.c.leave();
  r.c.watch(null);
  await step(r, 10_000);
  assert.equal(r.clock.pending, 0, 'nothing goes on after Leave');
  assert.equal(r.phone.crashed, false);
});

// ---- found on the way

for (const mode of ['ptt', 'open'] as const) {
  test(`unmuting during Leave opens nothing (${mode})`, async () => {
    const r = await joined(mode);
    r.c.setMuted(true);
    // The last report hangs, so Leave waits with the room still there.
    r.server.holdReports = new Promise(() => undefined);
    r.c.setMuted(false);
    if (mode === 'ptt') r.c.press();
    await r.sound(0, 1000);
    await r.sound(0.9, 300);
    assert.equal(r.c.gate.open, true);
    void r.c.leave();
    await r.sound(0, 0);
    r.c.setMuted(true);
    r.c.setMuted(false);
    r.c.press();
    assert.equal(r.c.gate.open, false);
    for (let i = 0; i < 10; i++) {
      r.c.level(i < 6 ? 0 : 0.9);
      r.clock.advance(100);
      await settle();
      assert.equal(r.c.gate.open, false);
      assert.equal(r.phone.heard, false);
    }
  });
}

test('muting oneself during a press says nothing of 30 s', async () => {
  const r = await joined('ptt');
  r.c.press();
  await r.sound(0, 300);
  r.c.setMuted(true);
  await r.sound(0, 300);
  assert.equal(r.phone.heard, false);
  assert.ok(r.seen.every((s) => s.note !== heldTooLong));
});

test('with the microphone gone, unmuting says so again and shows no sending', async () => {
  const r = await joined('ptt');
  r.phone.room.endCapture();
  const { note } = r.c.state;
  assert.match(note ?? '', /The microphone stopped/);
  r.c.setMuted(false);
  assert.equal(r.c.state.muted, true);
  assert.equal(r.c.state.note, note);
  r.c.press();
  await r.sound(0, 500);
  assert.ok(r.seen.every((s) => !s.transmitting && !s.gateOpen));
});
