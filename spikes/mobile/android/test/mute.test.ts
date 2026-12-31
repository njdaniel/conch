/// <reference types="node" />
// A moderator's mute for everyone on the phone (#3610): the real controller on
// the real logic/microphone.ts, against a fake LiveKit and a fake presence.
import test from 'node:test';
import assert from 'node:assert/strict';
import { VoiceController, type VoiceState } from '../src/app/controller';
import { listenOnlyCamera } from '../src/logic/camera';
import type { TransmitAnswer } from '../src/logic/api';
import type { VoicePresenceV1, VoicePresenceV3 } from '../src/logic/schema/generated';
import { permissionWait } from '../src/logic/microphone';
import { closedLine, liftedFor, liftedLine, markOf, mutedLine, nextSays, personWords, sayLine, type MuteSays, type VoicePerson } from '../src/logic/serverMute';
import { FakeLiveKit, FakePhone } from './fakeLiveKit';
import { FakeClock, settle } from './fakes';

const me = 7;
const joined_at = '2026-12-30T10:00:00Z';

type Told = 'muted' | 'open' | 'absent' | 'v1';

function document(told: Told): VoicePresenceV1 | VoicePresenceV3 {
  const base = { principal_id: me, can_publish: true, transmitting: false, joined_at };
  const rest = { channel_id: 1, configured: true, available: true };
  if (told === 'v1') return { schema: 'conch.voice_presence.v1', ...rest, rooms: [{ participants: [base] }] };
  return { schema: 'conch.voice_presence.v3', ...rest, rooms: [{ participants: told === 'absent' ? [] : [told === 'muted' ? { ...base, server_muted: true } : base] }] };
}

function rig({ canPublish = true, told = 'open' as Told, open = false, answers = [] as TransmitAnswer[] } = {}) {
  const clock = new FakeClock();
  const phone = new FakePhone();
  const reports: string[] = [];
  const seen: VoiceState[] = [];
  const counts = { presence: 0, session: 0, service: 0, claims: 0 };
  // What the server says now; the join's own check always finds nobody.
  const server = { canPublish, told, holdPresence: null as Promise<void> | null, holdReports: null as Promise<void> | null, duringConnect: null as ((r: FakeLiveKit) => void) | null };
  let checked = false;
  const c = new VoiceController({
    api: {
      presence: async () => {
        counts.presence++;
        const value = document(checked ? server.told : server.told === 'v1' ? 'v1' : 'absent');
        const first = !checked;
        checked = true;
        if (first) return { ok: true, value: { ...value, rooms: [] } };
        await server.holdPresence;
        return { ok: true, value };
      },
      voiceSession: () => {
        counts.session++;
        return Promise.resolve({ ok: true, value: { livekit_url: 'wss://lk.example', identity: 'p7', rooms: [{ room: 'room-one', token: 'token-one', can_publish: server.canPublish, expires_at: joined_at }] } } as const);
      },
      reportTransmit: async (_channel, state) => {
        reports.push(state);
        const answer = answers.shift() ?? 'ok';
        if (server.holdReports !== null) await server.holdReports;
        return answer;
      },
      claimCamera: () => {
        counts.claims++;
        return Promise.resolve({ ok: true, value: { principal_id: me, started_at: joined_at } } as const);
      },
      releaseCamera: () => Promise.resolve(null),
    },
    native: {
      ensurePermissions: () => Promise.resolve('granted'),
      ensureCameraPermission: () => Promise.resolve(true),
      startService: () => (counts.service++, Promise.resolve()),
      stopService: () => Promise.resolve(),
      requestFocus: () => Promise.resolve(true),
      abandonFocus: () => Promise.resolve(),
    },
    newRoom: () => {
      const room = new FakeLiveKit(phone, clock);
      room.duringConnect = () => server.duringConnect?.(room);
      return room;
    },
    clock,
    random: () => 0.5,
    me: () => me,
    log: () => undefined,
    now: () => clock.now,
  });
  c.subscribe(() => seen.push(c.state));
  if (open) c.setMode('open');
  const tick = async (ms: number): Promise<void> => {
    clock.advance(ms);
    await settle();
    await settle();
  };
  return { c, clock, phone, reports, seen, counts, server, tick };
}
type Rig = ReturnType<typeof rig>;

async function joined(options: Parameters<typeof rig>[0] = {}): Promise<Rig> {
  const r = rig(options);
  await r.c.join('general');
  await r.tick(0);
  assert.equal(r.c.state.phase, 'connected');
  return r;
}

const line = (r: Rig): string | null => sayLine(r.c.state.server, r.c.state);

async function press(r: Rig): Promise<void> {
  r.c.press();
  await r.tick(0);
}

// mute and lift are the server's: presence is updated with LiveKit's
// permission, and each comes by its own way.
async function mute(r: Rig, down: 'after' | 'before' = 'after'): Promise<void> {
  r.server.told = 'muted';
  r.server.canPublish = false;
  r.phone.room.permit(false, down);
  await r.tick(5);
}
async function lift(r: Rig): Promise<void> {
  r.server.told = 'open';
  r.server.canPublish = true;
  r.phone.room.permit(true);
  await r.tick(5);
}

// ---- taken away

for (const down of ['after', 'before'] as const) {
  test(`muted while talking (the track is taken down ${down} the permission): nothing is sent, the microphone is let go of, and the person reads why`, async () => {
    const r = await joined();
    await press(r);
    assert.equal(r.phone.heard, true);
    assert.equal(r.c.state.transmitting, true);
    r.server.told = 'muted';
    r.phone.room.permit(false, down);
    // Before anything else runs.
    assert.equal(r.phone.heard, false);
    assert.equal(r.phone.held, false, 'nothing holds the microphone');
    assert.equal(r.c.state.transmitting, false);
    assert.equal(r.c.state.gateOpen, false);
    await r.tick(5);
    assert.equal(line(r), mutedLine);
    assert.equal(r.c.state.note, null, 'and not that the press was too long');
    assert.equal(r.c.state.phase, 'connected');
    assert.deepEqual(r.reports, ['started', 'stopped']);
    // A press does nothing but leave the line there.
    await press(r);
    assert.equal(r.c.state.gateOpen, false);
    assert.equal(line(r), mutedLine);
    assert.equal(r.reports.length, 2);
  });
}

test('no state between the mute and the lift ever shows the person sending', async () => {
  const r = await joined();
  await press(r);
  r.seen.length = 0;
  await mute(r);
  await press(r);
  await r.tick(10_000);
  const bad = r.seen.filter((s) => (s.listenOnly || s.server === 'muted' || s.server === 'closed') && (s.transmitting || s.gateOpen));
  assert.deepEqual(bad, []);
});

test('the camera goes on, and one can be turned on, while a moderator mutes the microphone', async () => {
  const r = await joined();
  await r.c.cameraTap();
  await r.tick(0);
  assert.equal(r.phone.camera, true);
  await mute(r);
  assert.equal(r.phone.camera, true);
  assert.equal(r.c.state.cameraOn, true);
  await r.c.cameraTap();
  await r.tick(0);
  assert.equal(r.phone.camera, false);
  await r.c.cameraTap();
  await r.tick(0);
  assert.equal(r.phone.camera, true, 'turned on while muted');
  // Somebody who may only listen still can't.
  const l = await joined({ canPublish: false });
  await l.c.cameraTap();
  assert.equal(l.counts.claims, 0);
  assert.equal(l.c.state.cameraExtra, listenOnlyCamera);
});

test('a report about the press that the mute ended may be refused: the call goes on. The next press counts again', async () => {
  const r = await joined({ answers: ['ok', 'no_session', 'no_session'] });
  await press(r);
  await mute(r);
  assert.deepEqual(r.reports, ['started', 'stopped']);
  assert.equal(r.counts.session, 1);
  assert.equal(r.c.state.phase, 'connected');
  await lift(r);
  r.c.press();
  await r.tick(0);
  assert.equal(r.counts.session, 1);
  await r.tick(1000);
  assert.equal(r.counts.session, 2, 'the next press refused: conchd is asked again');
});

// ---- the words, in either order

test('presence first: the talk control is shut at once, and stays so when the permission follows', async () => {
  const r = await joined();
  await press(r);
  r.server.told = 'muted';
  await r.tick(3000);
  assert.equal(line(r), mutedLine);
  assert.equal(r.c.state.gateOpen, false);
  assert.equal(r.phone.heard, false);
  assert.equal(r.c.state.note, null);
  r.phone.room.permit(false);
  await r.tick(0);
  assert.equal(line(r), mutedLine);
  assert.equal(r.phone.held, false);
});

test('LiveKit first: closed is said without naming a moderator, until presence does', async () => {
  const r = await joined();
  r.phone.room.permit(false);
  await r.tick(0);
  assert.equal(line(r), closedLine);
  assert.doesNotMatch(closedLine, /moderator/i);
  r.server.told = 'muted';
  await r.tick(3000);
  assert.equal(line(r), mutedLine);
});

test('a permission withheld that presence does not call a mute never names a moderator', async () => {
  for (const told of ['open', 'v1', 'absent'] as const) {
    const r = await joined({ told });
    r.seen.length = 0;
    r.phone.room.permit(false);
    await r.tick(10_000);
    assert.equal(line(r), closedLine, told);
    assert.ok(r.seen.every((s) => s.server !== 'muted'), told);
    r.phone.room.permit(true);
    await r.tick(0);
    assert.equal(line(r), liftedLine, told);
    await press(r);
    assert.equal(r.phone.heard, true, told);
  }
});

test('a lift before presence knows of it: the microphone opens, and a presence that is behind does not shut it', async () => {
  const r = await joined();
  await mute(r);
  r.phone.room.permit(true);
  await r.tick(0);
  assert.equal(line(r), liftedLine);
  await press(r);
  await r.tick(3000);
  await r.tick(3000); // presence still says muted
  assert.equal(r.phone.heard, true);
  assert.equal(r.c.state.server, null);
  // Muted again before presence ever said otherwise.
  r.phone.room.permit(false);
  await r.tick(0);
  assert.equal(line(r), mutedLine);
  assert.equal(r.phone.held, false);
});

test('a presence read that began before the lift does not shut the microphone', async () => {
  const r = await joined();
  r.phone.room.permit(false);
  await r.tick(0);
  let answer = (): void => undefined;
  r.server.told = 'muted';
  r.server.holdPresence = new Promise((resolve) => { answer = resolve; });
  await r.tick(3000);
  r.server.told = 'open';
  r.server.holdPresence = null;
  r.phone.room.permit(true);
  await r.tick(0);
  answer();
  await r.tick(0);
  assert.equal(line(r), liftedLine);
  await press(r);
  assert.equal(r.phone.heard, true);
});

test('a lift that presence tells first: the moderator is no longer named, and talking waits for the permission', async () => {
  const r = await joined();
  await mute(r);
  r.server.told = 'open';
  await r.tick(3000);
  assert.equal(line(r), closedLine);
  await press(r);
  assert.equal(r.c.state.gateOpen, false);
  await lift(r);
  assert.equal(line(r), liftedLine);
});

test('a mute that never reached LiveKit ends with presence', async () => {
  const r = await joined();
  r.server.told = 'muted';
  await r.tick(3000);
  assert.equal(line(r), mutedLine);
  r.server.told = 'open';
  await r.tick(3000);
  assert.equal(line(r), liftedLine);
  await press(r);
  assert.equal(r.phone.heard, true);
});

// ---- given back

test('after a lift a fresh press is heard, without joining again', async () => {
  const r = await joined();
  await mute(r);
  await lift(r);
  assert.equal(r.phone.captures.length, 2, 'captured anew');
  assert.equal(r.phone.heard, false, 'published muted');
  assert.equal(line(r), liftedLine);
  assert.equal(r.c.state.listenOnly, false);
  await press(r);
  assert.equal(r.phone.heard, true);
  assert.equal(r.c.state.transmitting, true);
  assert.equal(r.c.state.server, null, 'talking ends the line');
  assert.equal(r.counts.session, 1, 'the same call');
  assert.equal(r.phone.rooms.length, 1);
});

test('a press held through the mute and the lift sends nothing; the next one does', async () => {
  const r = await joined();
  await press(r);
  await mute(r);
  await lift(r);
  await r.tick(20_000);
  assert.equal(r.phone.heard, false);
  assert.equal(r.c.state.gateOpen, false);
  r.c.release();
  await r.tick(300);
  assert.equal(r.phone.heard, false);
  await press(r);
  assert.equal(r.phone.heard, true);
});

test('open microphone: speech that goes on across the mute is not sent; after a pause, new speech is', async () => {
  const r = await joined({ open: true });
  const speak = async (level: number, ms: number): Promise<void> => {
    for (let at = 0; at < ms; at += 100) {
      r.c.level(level);
      await r.tick(100);
    }
  };
  await speak(0, 500);
  await speak(0.9, 200);
  assert.equal(r.phone.heard, true);
  await mute(r);
  await speak(0.9, 500);
  assert.equal(r.phone.heard, false);
  await lift(r);
  await speak(0.9, 1000);
  assert.equal(r.phone.heard, false, 'the same speech');
  await speak(0, 500);
  await speak(0.9, 200);
  assert.equal(r.phone.heard, true);
});

test('"You can talk again." goes after a while, and says that the person still mutes themself', async () => {
  const r = await joined();
  r.c.setMuted(true);
  await mute(r);
  assert.equal(line(r), mutedLine);
  await lift(r);
  assert.equal(line(r), `${liftedLine} You are still muted.`);
  await press(r);
  assert.equal(r.phone.heard, false);
  await r.tick(liftedFor);
  assert.equal(line(r), null);
});

// ---- joining, reconnecting and leaving

test('joined while muted: the person reads why, and talks after the lift without joining again', async () => {
  const r = await joined({ canPublish: false, told: 'muted' });
  assert.equal(r.phone.captures.length, 0);
  assert.equal(line(r), mutedLine);
  await lift(r);
  assert.equal(line(r), liftedLine);
  await press(r);
  assert.equal(r.phone.heard, true);
});

test('muted during the join: connected, with nothing captured', async () => {
  const r = rig({ told: 'muted' });
  r.server.duringConnect = (room) => room.permit(false);
  await r.c.join('general');
  await r.tick(0);
  assert.equal(r.c.state.phase, 'connected');
  assert.equal(r.phone.held, false);
  assert.equal(line(r), mutedLine);
});

test('muted while the microphone is being published at the join, which LiveKit never answers', async () => {
  const r = rig({ told: 'muted' });
  r.phone.publishHold = new Promise(() => undefined);
  void r.c.join('general');
  await r.tick(0);
  assert.equal(r.c.state.phase, 'joining');
  r.phone.room.permit(false);
  await r.tick(0);
  assert.equal(r.c.state.phase, 'connected');
  assert.equal(r.phone.held, false);
  r.phone.publishHold = null;
  await lift(r);
  await press(r);
  assert.equal(r.phone.heard, true);
});

test('taken away again while the microphone is coming back: the late capture and the late publish are not kept', async () => {
  for (const step of ['captureHold', 'publishHold'] as const) {
    const r = await joined();
    await mute(r);
    let go = (): void => undefined;
    r.phone[step] = new Promise((resolve) => { go = resolve; });
    r.phone.room.permit(true);
    await r.tick(0);
    r.phone.room.permit(false);
    r.phone[step] = null;
    go();
    await r.tick(5);
    assert.equal(r.phone.held, false, step);
    assert.deepEqual(r.phone.room.published, [], step);
    assert.equal(line(r), mutedLine, step);
    await lift(r);
    await press(r);
    assert.equal(r.phone.heard, true, step);
  }
});

test('a full reconnect: muted, lifted, or without the microphone, the person ends where the permission says', async () => {
  const muted = await joined();
  muted.server.told = 'muted';
  muted.phone.room.reconnect({ during: () => muted.phone.room.permit(false) });
  await muted.tick(0);
  assert.equal(muted.phone.held, false);
  await muted.tick(3000);
  assert.equal(line(muted), mutedLine);

  const lifted = await joined();
  await mute(lifted);
  lifted.server.told = 'open';
  lifted.phone.room.reconnect({ during: () => lifted.phone.room.permit(true) });
  await lifted.tick(0);
  await press(lifted);
  assert.equal(lifted.phone.heard, true);

  const lost = await joined();
  lost.phone.room.reconnect({ failing: true });
  await lost.tick(0);
  await press(lost);
  assert.equal(lost.phone.heard, true, 'published anew');

  const kept = await joined();
  kept.phone.room.reconnect();
  await kept.tick(0);
  assert.equal(kept.phone.captures.length, 1, 'one that came back by itself is kept');
  await press(kept);
  assert.equal(kept.phone.heard, true);
});

test('a new session after a lost connection: still muted, or lifted meanwhile', async () => {
  // behind: the session has the microphone, and presence doesn't know yet.
  for (const now of ['muted', 'lifted', 'behind'] as const) {
    const still = now === 'muted';
    const r = await joined();
    await mute(r);
    if (!still) r.server.canPublish = true;
    if (now === 'lifted') r.server.told = 'open';
    r.c['act']({ kind: 'retry' }, r.c['attempt']);
    await r.tick(1000);
    assert.equal(r.c.state.phase, 'connected');
    assert.equal(line(r), still ? mutedLine : liftedLine);
    await press(r);
    assert.equal(r.phone.heard, !still);
  }
});

test('leaving while muted ends it: the next channel says nothing of it', async () => {
  const r = await joined();
  await mute(r);
  const left = r.c.leave();
  await r.tick(3000);
  await left;
  assert.equal(r.c.state.server, null);
  assert.equal(r.c.state.phase, 'idle');
  r.server.told = 'absent';
  r.server.canPublish = true;
  await r.c.join('other');
  await r.tick(0);
  assert.equal(r.c.state.phase, 'connected');
  assert.equal(line(r), null);
  await press(r);
  assert.equal(r.phone.heard, true);
  // Nor does one in which the person may only listen.
  await mute(r);
  const again = r.c.leave();
  await r.tick(3000);
  await again;
  r.server.told = 'absent';
  await r.c.join('listening');
  await r.tick(0);
  assert.equal(r.c.state.listenOnly, true);
  assert.equal(line(r), null);
});

test('a presence answer while leaving opens nothing', async () => {
  const r = await joined();
  await press(r);
  // Leaving waits for the last report; a read of presence answers meanwhile.
  r.server.holdReports = new Promise(() => undefined);
  const reads = r.counts.presence;
  void r.c.leave();
  await r.tick(0);
  r.clock.advance(1000);
  r.c['readPresenceNow']();
  await r.tick(0);
  assert.equal(r.counts.presence, reads + 1);
  assert.equal(r.c.state.phase, 'connected', 'still leaving');
  r.c.press();
  assert.equal(r.c.gate.open, false);
});

// ---- what must not change

test('a permission written again that keeps the microphone does nothing', async () => {
  const r = await joined();
  await press(r);
  r.phone.room.permit(true);
  await r.tick(0);
  assert.equal(r.phone.heard, true);
  assert.equal(r.phone.captures.length, 1);
  assert.equal(line(r), null);
});

test('an older server: listening only, or talking, as before, and no request more', async () => {
  const listen = await joined({ canPublish: false, told: 'v1' });
  assert.equal(listen.c.state.listenOnly, true);
  assert.equal(line(listen), null);
  for (let i = 0; i < 3; i++) await listen.tick(3000);
  const talk = await joined({ told: 'v1' });
  await press(talk);
  assert.equal(talk.phone.heard, true);
  for (let i = 0; i < 3; i++) await talk.tick(3000);
  // The join's check, the first read and one every 3 s.
  assert.equal(listen.counts.presence, 5);
  assert.equal(talk.counts.presence, 5);
});

// ---- a microphone that can't come back

test('LiveKit closes the microphone and says nothing more: after a while the phone says it stopped', async () => {
  const r = await joined();
  r.phone.room.closeOnly();
  await r.tick(5);
  assert.equal(r.phone.held, false);
  assert.equal(line(r), closedLine);
  assert.equal(r.c.state.note, null);
  await r.tick(permissionWait);
  assert.match(r.c.state.note ?? '', /microphone stopped/);
});

test('a microphone that cannot be opened again after the lift: said so, and nothing shows it sending', async () => {
  const r = await joined();
  await mute(r);
  r.phone.refuseCapture = true;
  await lift(r);
  await r.tick(3000);
  assert.match(r.c.state.note ?? '', /microphone stopped/);
  assert.equal(line(r), closedLine);
  r.c.setMuted(false);
  await press(r);
  assert.equal(r.c.state.gateOpen, false);
});

test('a capture that ends by itself is let go of and not opened again by a reconnect', async () => {
  const r = await joined();
  r.phone.room.endCapture();
  await r.tick(0);
  assert.match(r.c.state.note ?? '', /microphone stopped/);
  assert.equal(r.phone.tracks.at(-1), null);
  r.phone.room.reconnect();
  await r.tick(0);
  assert.equal(r.phone.captures.length, 1);
});

// ---- the words and the marks

test('nextSays: a moderator is named only on presence\'s word', () => {
  const cases: readonly [MuteSays, { muted: boolean; away: boolean; had: boolean }, MuteSays][] = [
    [null, { muted: false, away: false, had: true }, null],
    [null, { muted: true, away: false, had: true }, 'muted'],
    [null, { muted: true, away: true, had: false }, 'muted'],
    [null, { muted: false, away: true, had: true }, 'closed'],
    [null, { muted: false, away: true, had: false }, null],
    ['closed', { muted: true, away: true, had: true }, 'muted'],
    ['muted', { muted: false, away: true, had: false }, 'closed'],
    ['muted', { muted: false, away: false, had: false }, 'lifted'],
    ['closed', { muted: false, away: false, had: true }, 'lifted'],
    ['lifted', { muted: false, away: false, had: true }, 'lifted'],
    ['lifted', { muted: true, away: false, had: true }, 'muted'],
  ];
  for (const [before, facts, want] of cases) assert.equal(nextSays(before, facts), want, `${String(before)} ${JSON.stringify(facts)}`);
});

test('the words are the design\'s', () => {
  assert.equal(mutedLine, "Muted by a moderator. Others can't hear you.");
  assert.equal(liftedLine, 'You can talk again.');
  assert.equal(sayLine('lifted', { muted: true, deafened: true }), 'You can talk again. You are still deafened.');
});

test('other people: a moderator\'s mute has its own mark and its own words, and nobody muted is said to transmit', () => {
  const base = { principal_id: 3, can_publish: true, transmitting: false, joined_at };
  const cases: readonly [VoicePerson, ReturnType<typeof markOf>, string][] = [
    [base, null, ''],
    [{ ...base, transmitting: true }, null, 'transmitting'],
    [{ ...base, can_publish: false }, null, 'listening'],
    [{ ...base, muted: true }, 'own', 'muted'],
    [{ ...base, deafened: true }, 'own', 'muted'],
    [{ ...base, server_muted: true }, 'moderator', 'muted by a moderator'],
    [{ ...base, server_muted: true, muted: true, transmitting: true }, 'moderator', 'muted by a moderator'],
  ];
  for (const [person, mark, words] of cases) {
    assert.equal(markOf(person), mark, JSON.stringify(person));
    assert.equal(personWords(person), words, JSON.stringify(person));
  }
});
