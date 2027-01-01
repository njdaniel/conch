// The microphone's permission changing during a call (issue #3565): the real
// client (connection.ts) on the real adapter (sdk.ts), against a stub of the
// SDK and of the LiveKit behind it. The stub does what livekit-client 2.22.3
// was seen to do on LiveKit 1.14.1:
//   - a withdrawal fires ParticipantPermissionsChanged and, a few ms before or
//     after it, the SDK takes the track down (LocalTrackUnpublished), empties
//     its publication and leaves its capture open;
//   - unmuting an emptied publication resolves and does nothing;
//   - a publish refused by the permission known fails at once with a 403; one
//     under way as the permission goes is counted as made, or never answered;
//   - a full reconnect takes every track down and publishes it again, as a new
//     publication of the same track, and only logs one that fails;
//   - a track's mute is told to LiveKit for the publication it last had: one
//     made while a publication is under way reaches no publication (seen on
//     LiveKit 1.14.1, issue #3830).
// No network, no browser, no microphone, and time is the test's.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import callSession from '../../../pkg/schema/testdata/private-call-session-v1.json';
import type { PrivateCallSessionV1 } from '../schema/generated';
import type { CameraClaimResult, ShareClaimResult, TransmitAnswer, VoiceJoinStanding, VoiceSessionResult } from '../api';
import { reconnectLimit, VoiceClient, type ModeStore, type VoiceState } from './connection';
import { defaultHang, type GateMode } from './gate';
import { FakeClock, settle } from './fakes';

interface Media {
  readonly kind: string;
  readyState: 'live' | 'ended';
  enabled: boolean;
}
interface StubTrack {
  readonly source: string;
  isMuted: boolean;
  mediaStreamTrack: Media;
}
interface StubPub {
  readonly source: string;
  readonly trackSid: string;
  track: StubTrack | undefined;
  // What LiveKit says of its mute.
  readonly trackInfo: { muted: boolean };
}

const camera = 1;
const microphone = 2;
const screen = 3;
const screenAudio = 4;

interface Sfu {
  // LiveKit's word on the permission, given by StubRoom.say.
  sources: number[];
  canPublish: boolean;
  // Every device capture and every clone of one, for what holds the device.
  medias: Media[];
  prompts: number;
  // The device each new track of the microphone was asked for.
  devices: unknown[];
  // When set, the next capture of the microphone waits, or is refused.
  prompt: Promise<void> | null;
  refusal: Error | null;
  publishes: number;
  // What the next publishes of a microphone wait for before LiveKit answers.
  holds: Promise<void>[];
  publishFails: boolean;
  level: number;
  // Run inside the room's connect, before it resolves.
  duringConnect: (() => void) | null;
  room: unknown;
}
const fresh = vi.hoisted(() => (): Sfu => ({
  sources: [2],
  canPublish: true,
  medias: [],
  prompts: 0,
  devices: [],
  prompt: null,
  refusal: null,
  publishes: 0,
  holds: [],
  publishFails: false,
  level: 0,
  duringConnect: null,
  room: null,
}));
const sfu = vi.hoisted((): Partial<Sfu> => ({})) as Sfu;
Object.assign(sfu, fresh());

vi.mock('livekit-client', async (importOriginal) => {
  const real = await importOriginal<typeof import('livekit-client')>();
  class FakeMedia extends EventTarget {
    readonly id = `media-${String(sfu.medias.length)}`;
    readyState: 'live' | 'ended' = 'live';
    enabled = true;
    constructor(readonly kind: string) {
      super();
      sfu.medias.push(this);
    }
    clone = () => new FakeMedia(this.kind);
    stop = () => { this.readyState = 'ended'; };
    getSettings = () => ({ deviceId: 'default' });
    getConstraints = () => ({});
    applyConstraints = () => Promise.resolve();
  }
  class FakeTrack {
    source = 'unknown';
    isMuted = false;
    // The publication it last had.
    pub: FakePub | undefined;
    constructor(public mediaStreamTrack: FakeMedia) {}
    on = () => this;
    off = () => this;
    mute = () => this.set(true);
    unmute = () => this.set(false);
    private set(muted: boolean) {
      if (this.isMuted !== muted && this.pub !== undefined) this.pub.trackInfo.muted = muted;
      this.isMuted = muted;
      return Promise.resolve(this);
    }
    stop = () => { this.mediaStreamTrack.stop(); };
    attach = () => undefined;
    detach = () => [];
    // The old capture stops before the new one is asked for.
    restartTrack = async () => {
      this.mediaStreamTrack.stop();
      this.mediaStreamTrack = await capture('audio');
    };
  }
  const capture = async (kind: string): Promise<FakeMedia> => {
    if (kind === 'audio') {
      sfu.prompts++;
      const { prompt, refusal } = sfu;
      sfu.prompt = null;
      await prompt;
      if (refusal !== null) throw refusal;
    }
    return new FakeMedia(kind);
  };
  class Room {
    static getLocalDevices = () => Promise.resolve([{ kind: 'audioinput', deviceId: 'default', label: 'Default' }]);
    state = 'disconnected';
    name = 'room-name';
    canPlaybackAudio = true;
    remoteParticipants = new Map();
    private sids = 0;
    private handlers = new Map<string, ((...args: unknown[]) => void)[]>();
    localParticipant = {
      identity: 'p7',
      sid: 'PA_1',
      permissions: undefined as { canPublish: boolean; canPublishSources: number[] } | undefined,
      trackPublications: new Map<string, FakePub>(),
      publishTrack: async (track: FakeTrack): Promise<FakePub> => {
        const mic = track.source === 'microphone';
        if (mic) sfu.publishes++;
        if (!this.allows(track.source)) throw new real.PublishTrackError('insufficient permissions', 403);
        // As the SDK: a track that is published is not published twice.
        const already = [...this.localParticipant.trackPublications.values()].find((p) => p.track === track);
        if (already !== undefined) return already;
        const hold = mic ? sfu.holds.shift() : undefined;
        await hold;
        if (mic && sfu.publishFails) throw new Error('publication timed out');
        return this.published(track);
      },
      unpublishTrack: (track: FakeTrack, stop?: boolean): Promise<undefined> => {
        const pub = [...this.localParticipant.trackPublications.values()].find((p) => p.track === track);
        if (pub === undefined) return Promise.resolve(undefined);
        if (stop === true) track.stop();
        this.localParticipant.trackPublications.delete(pub.trackSid);
        this.emit(real.RoomEvent.LocalTrackUnpublished, pub);
        pub.track = undefined;
        return Promise.resolve(undefined);
      },
      // The browser's picker: the screen with its sound.
      createScreenTracks: () => Promise.resolve([['video', 'screen_share'], ['audio', 'screen_share_audio']].map(([kind = '', source = '']) => {
        const track = new FakeTrack(new FakeMedia(kind));
        track.source = source;
        return track;
      })),
    };
    constructor() { sfu.room = this; }
    on(event: string, fn: (...args: unknown[]) => void) {
      this.handlers.set(event, [...(this.handlers.get(event) ?? []), fn]);
      return this;
    }
    emit(event: string, ...args: unknown[]) { for (const fn of this.handlers.get(event) ?? []) fn(...args); }
    allows(source: string) {
      const p = this.localParticipant.permissions;
      return p !== undefined && p.canPublish && p.canPublishSources.includes({ camera: 1, screen_share: 3, screen_share_audio: 4 }[source] ?? 2);
    }
    published(track: FakeTrack, muted = track.isMuted): FakePub {
      const pub = new FakePub(track.source, `TR_${String(++this.sids)}`, track, { muted });
      track.pub = pub;
      this.localParticipant.trackPublications.set(pub.trackSid, pub);
      this.emit(real.RoomEvent.LocalTrackPublished, pub);
      return pub;
    }
    say() {
      const before = this.localParticipant.permissions;
      this.localParticipant.permissions = { canPublish: sfu.canPublish, canPublishSources: sfu.sources };
      this.emit(real.RoomEvent.ParticipantPermissionsChanged, before, this.localParticipant);
    }
    connect() {
      this.state = 'connected';
      this.say();
      sfu.duringConnect?.();
      return Promise.resolve();
    }
    disconnect() {
      // As the SDK: what is published then is stopped.
      for (const p of [...this.localParticipant.trackPublications.values()]) if (p.track !== undefined) void this.localParticipant.unpublishTrack(p.track, true);
      this.state = 'disconnected';
      return Promise.resolve();
    }
  }
  class FakePub {
    constructor(readonly source: string, readonly trackSid: string, public track: FakeTrack | undefined, readonly trackInfo: { muted: boolean }) {}
    get isMuted() { return this.track?.isMuted ?? false; }
    mute = async () => { await this.track?.mute(); };
    unmute = async () => { await this.track?.unmute(); };
  }
  return {
    ...real,
    Room,
    LocalAudioTrack: FakeTrack,
    LocalVideoTrack: FakeTrack,
    createLocalAudioTrack: async (options: { deviceId?: unknown }) => {
      sfu.devices.push(options.deviceId);
      return new FakeTrack(await capture('audio'));
    },
    createLocalVideoTrack: async () => new FakeTrack(await capture('video')),
    supportsAudioOutputSelection: () => false,
  };
});

const { callMicrophoneLost, connectPrivateCall, newLiveKitRoom, permissionWait } = await import('./sdk');

interface StubRoom {
  state: string;
  say: () => void;
  emit: (event: string, ...args: unknown[]) => void;
  published: (track: StubTrack, muted?: boolean) => StubPub;
  allows: (source: string) => boolean;
  localParticipant: { sid: string; trackPublications: Map<string, StubPub>; unpublishTrack: (track: StubTrack, stop?: boolean) => Promise<undefined> };
}
const room = () => sfu.room as StubRoom;
const pubs = (source: string) => [...room().localParticipant.trackPublications.values()].filter((p) => p.source === source);

// closeMicrophone is LiveKit closing the track: the SDK takes it down.
const closeMicrophone = () => {
  for (const p of pubs('microphone')) if (p.track !== undefined) void room().localParticipant.unpublishTrack(p.track, false);
};

// permit is LiveKit's word on this connection's permission, by sources. A
// microphone no longer allowed is closed after it, or just before it.
async function permit(sources: readonly number[], closed: 'after' | 'before' = 'after'): Promise<void> {
  const closes = !sources.includes(microphone);
  if (closes && closed === 'before') {
    closeMicrophone();
    vi.advanceTimersByTime(5);
    await settle();
  }
  sfu.sources = [...sources];
  room().say();
  if (closes) closeMicrophone();
  vi.advanceTimersByTime(5);
  await settle();
  await settle();
}

// reconnect is a full reconnect: during runs once the SDK is back in the room
// and before it publishes again, and failing leaves the microphone out. The SDK
// takes every track down before it publishes the first one again, and fails on
// one that somebody else took down meanwhile.
async function reconnect(during?: () => void, failing = false): Promise<void> {
  const r = room();
  r.state = 'reconnecting';
  r.emit('reconnecting');
  during?.();
  const tracks = [...r.localParticipant.trackPublications.values()].filter((p) => p.track !== undefined).map((p) => {
    const { track } = p;
    if (track === undefined) throw new Error('the SDK cannot publish a track again that is gone');
    void r.localParticipant.unpublishTrack(track, false);
    return track;
  });
  for (const track of tracks) if (!(failing && track.source === 'microphone') && r.allows(track.source)) r.published(track);
  await settle();
  vi.advanceTimersByTime(5);
  r.state = 'connected';
  r.emit('reconnected');
  await settle();
  await settle();
}

// late is a full reconnect whose microphone LiveKit has not answered yet: arrive
// is the answer, with the mute the SDK asked for before it.
async function late(): Promise<{ readonly arrive: () => Promise<StubPub>; readonly reconnected: () => Promise<void> }> {
  const r = room();
  r.state = 'reconnecting';
  r.emit('reconnecting');
  await settle();
  const track = pubs('microphone')[0]?.track;
  if (track === undefined) throw new Error('no microphone was published');
  void r.localParticipant.unpublishTrack(track, false);
  await settle();
  const asked = track.isMuted;
  return {
    arrive: async () => {
      const pub = r.published(track, asked);
      await settle();
      await settle();
      return pub;
    },
    reconnected: async () => {
      vi.advanceTimersByTime(5);
      r.state = 'connected';
      r.emit('reconnected');
      await settle();
      await settle();
    },
  };
}

// heard is what LiveKit gets of the microphone: a publication it has, unmuted
// at both ends, of a capture that runs. held is whether anything of the page still has the
// microphone open, which is what the browser's indicator shows.
const heard = () => pubs('microphone').some((p) => p.track !== undefined && !p.track.isMuted && !p.trackInfo.muted && p.track.mediaStreamTrack.readyState === 'live');
const held = (kind = 'audio') => sfu.medias.filter((m) => m.kind === kind && m.readyState === 'live').length > 0;

function deferred(): { readonly promise: Promise<void>; readonly resolve: () => void } {
  let resolve = (): void => undefined;
  const promise = new Promise<void>((r) => { resolve = r; });
  return { promise, resolve };
}

const claimedAt = '2026-12-29T10:00:00.000Z';
const claimed: CameraClaimResult = { ok: true, value: { principal_id: 7, started_at: claimedAt } };
const claimedShare: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: claimedAt, audio: true } };

function make({ mode = 'ptt', canPublish = true, answers = [], standing }: { readonly standing?: () => Promise<VoiceJoinStanding>; readonly mode?: GateMode; readonly canPublish?: boolean; readonly answers?: TransmitAnswer[] } = {}) {
  const clock = new FakeClock();
  const modes: ModeStore = { get: () => mode, set: () => undefined };
  const sessions: string[] = [];
  const reports: string[] = [];
  // The claim each camera request named, and conchd's answers to the next ones.
  const claims: (string | undefined)[] = [];
  const cameraAnswers: Promise<CameraClaimResult>[] = [];
  // The same for a share, and the claims released.
  const shareClaims: (string | undefined)[] = [];
  const shareAnswers: Promise<ShareClaimResult>[] = [];
  const released: string[] = [];
  const client = new VoiceClient({
    clock,
    mode: modes,
    random: () => 0.5,
    ...(standing === undefined ? {} : { joinStanding: standing }),
    createSession: (channel): Promise<VoiceSessionResult> => {
      sessions.push(channel);
      return Promise.resolve({
        ok: true,
        value: { livekit_url: 'wss://lk.example', identity: 'p7', rooms: [{ room: 'room-name', token: 'join-token', can_publish: canPublish, expires_at: '2026-12-29T10:00:15.000Z' }] },
      });
    },
    report: (_channel, state) => {
      reports.push(state);
      return Promise.resolve(answers.shift() ?? 'ok');
    },
    newRoom: newLiveKitRoom,
    claimShare: async (_channel, _quality, startedAt) => {
      shareClaims.push(startedAt);
      const answer = await (shareAnswers.shift() ?? claimedShare);
      if (answer.ok) {
        sfu.sources = [microphone, screen, screenAudio];
        room().say();
      }
      return answer;
    },
    stopShare: (_channel, startedAt) => {
      released.push(startedAt);
      return Promise.resolve();
    },
    claimCamera: async (_channel, startedAt) => {
      claims.push(startedAt);
      const answer = await (cameraAnswers.shift() ?? claimed);
      if (answer.ok) {
        sfu.sources = [microphone, camera];
        room().say();
      }
      return answer;
    },
    stopCamera: () => Promise.resolve(),
  });
  const seen: VoiceState[] = [];
  client.subscribe(() => { seen.push(client.snapshot()); });
  const press = async () => {
    client.press();
    await settle();
  };
  const release = async () => {
    client.release();
    clock.advance(300);
    await settle();
  };
  // speak feeds the open microphone's detector a level for some ms.
  const speak = async (level: number, ms: number) => {
    sfu.level = level;
    clock.advance(ms);
    await settle();
  };
  return { client, clock, sessions, reports, claims, cameraAnswers, shareClaims, shareAnswers, released, seen, press, release, speak };
}

async function join(t: ReturnType<typeof make>, watchOnly = false): Promise<void> {
  t.client.join('general', { watchOnly });
  for (let i = 0; i < 4; i++) await settle();
}

class FakeAudio extends EventTarget {
  state = 'running';
  createAnalyser = () => ({
    fftSize: 0,
    disconnect: () => undefined,
    getByteTimeDomainData: (b: Uint8Array) => { b.fill(128 + Math.round((sfu.level / 4) * 128)); },
  });
  createMediaStreamSource = () => ({ connect: () => undefined, disconnect: () => undefined });
  resume = () => Promise.resolve();
  close = () => { this.state = 'closed'; return Promise.resolve(); };
}

beforeEach(() => {
  Object.assign(sfu, fresh());
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
  vi.stubGlobal('AudioContext', FakeAudio);
  vi.stubGlobal('MediaStream', vi.fn());
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const listening = { phase: 'connected', listenOnly: true, talking: false, transmitting: false, missing: false, inUse: null };
const ready = { phase: 'connected', listenOnly: false, talking: false, transmitting: false, missing: false, inUse: 'default' };

describe('the permission taken away', () => {
  it.each(['after', 'before'] as const)('stops sending and lets the microphone go, closed by LiveKit %s it says why', async (closed) => {
    const t = make();
    await join(t);
    await t.press();
    expect(heard()).toBe(true);
    expect(t.client.snapshot()).toMatchObject({ transmitting: true });
    t.seen.length = 0;
    await permit([camera], closed);
    expect(t.client.snapshot()).toMatchObject(listening);
    expect(heard()).toBe(false);
    expect(held()).toBe(false);
    // Not for one frame does the page say listen only and sending at once.
    expect(t.seen.some((s) => s.listenOnly && (s.transmitting || s.talking))).toBe(false);
    expect(t.reports).toEqual(['started', 'stopped']);
    // Neither the held key nor a new press sends or says so.
    t.seen.length = 0;
    await t.release();
    await t.press();
    expect(t.seen.some((s) => s.transmitting || s.talking)).toBe(false);
    expect(t.reports).toEqual(['started', 'stopped']);
    // The wait for a permission that came is over, and says nothing more.
    vi.advanceTimersByTime(permissionWait * 2);
    expect(t.client.snapshot()).toMatchObject(listening);
    expect(t.sessions).toEqual(['general']);
  });

  it('leaves the camera on', async () => {
    const t = make();
    await join(t);
    await t.client.startCamera();
    await settle();
    expect(t.client.snapshot()).toMatchObject({ cameraTrack: 'published', camera: { kind: 'sending' } });
    await t.press();
    await permit([camera]);
    await permit([camera, microphone]);
    expect(t.client.snapshot()).toMatchObject({ cameraTrack: 'published', camera: { kind: 'sending' } });
    expect(pubs('camera')).toHaveLength(1);
    expect(held('video')).toBe(true);
    expect(t.seen.filter((s) => s.cameraTrack === 'published').length).toBeGreaterThan(0);
    expect(t.seen.slice(t.seen.findIndex((s) => s.cameraTrack === 'published')).every((s) => s.cameraTrack === 'published')).toBe(true);
  });

  it.each<[string, TransmitAnswer[]]>([
    ['refuses', ['no_session']],
    ['fails at every try', ['failed', 'failed', 'failed']],
  ])('does not drop the call over a report that conchd %s', async (_what, answers) => {
    const t = make({ answers: ['ok', ...answers] });
    await join(t);
    await t.press();
    await permit([camera]);
    for (let i = 0; i < 5; i++) {
      t.clock.advance(1000);
      await settle();
    }
    expect(t.client.snapshot()).toMatchObject({ ...listening, reportNote: null });
    expect(t.sessions).toEqual(['general']);
    expect(t.reports).toEqual(['started', ...answers.map(() => 'stopped')]);
    // The next press is reported as ever.
    await permit([camera, microphone]);
    await t.release();
    await t.press();
    expect(heard()).toBe(true);
    expect(t.reports.at(-1)).toBe('started');
  });

  it('is not a switch of microphone that failed', async () => {
    const t = make();
    await join(t);
    const prompt = deferred();
    sfu.prompt = prompt.promise;
    const switched = t.client.chooseMicrophone({ id: 'default', label: 'Default' });
    await settle();
    await permit([camera]);
    prompt.resolve();
    await switched;
    await settle();
    expect(t.client.snapshot()).toMatchObject({ ...listening, why: null, microphone: { id: 'default' } });
    expect(held()).toBe(false);
    await permit([microphone]);
    await t.press();
    expect(heard()).toBe(true);
  });
});

describe('the permission given back', () => {
  it('publishes the microphone muted, and a key held through both sends nothing until a fresh press', async () => {
    const t = make();
    await join(t);
    await t.press();
    await permit([camera]);
    await permit([camera, microphone]);
    expect(t.client.snapshot()).toMatchObject(ready);
    expect(pubs('microphone')).toHaveLength(1);
    expect(heard()).toBe(false);
    t.clock.advance(5000);
    await settle();
    expect(heard()).toBe(false);
    await t.release();
    await t.press();
    expect(heard()).toBe(true);
    expect(t.client.snapshot()).toMatchObject({ transmitting: true });
    expect(t.sessions).toEqual(['general']);
  });

  // Issue #3609: presence says a moderator's mute a moment after LiveKit does,
  // or before it, and its end likewise.
  it('opens nothing while presence still says a moderator muted them, and after it only on a fresh press', async () => {
    const t = make();
    await join(t);
    t.client.setServerMuted(true);
    await t.press();
    expect(t.client.snapshot()).toMatchObject({ talking: false, transmitting: false });
    expect(heard()).toBe(false);
    await permit([camera]);
    await permit([camera, microphone]);
    expect(t.client.snapshot()).toMatchObject(ready);
    await t.release();
    await t.press();
    expect(t.reports).toEqual([]);
    t.client.setServerMuted(false);
    await settle();
    expect(heard()).toBe(false);
    await t.release();
    await t.press();
    expect(heard()).toBe(true);
  });

  it('waits, with the open microphone, for a pause once presence says the mute is over', async () => {
    const t = make({ mode: 'open' });
    await join(t);
    await t.speak(0.8, 100);
    expect(heard()).toBe(true);
    t.client.setServerMuted(true);
    await settle();
    expect(heard()).toBe(false);
    await t.speak(0.8, 1000);
    t.client.setServerMuted(false);
    await t.speak(0.8, 1000);
    expect(heard()).toBe(false);
    await t.speak(0, defaultHang + 50);
    await t.speak(0.8, 50);
    expect(heard()).toBe(true);
  });

  it('lets somebody a moderator muted turn a camera on, which listen only does not', async () => {
    const t = make();
    await join(t);
    await permit([]);
    await t.client.startCamera();
    expect(t.client.snapshot().camera.kind).toBe('off');
    t.client.setServerMuted(true);
    await t.client.startCamera();
    await settle();
    expect(t.client.snapshot().camera.kind).not.toBe('off');
  });

  it('waits, with the open microphone, for a pause and new speech', async () => {
    const t = make({ mode: 'open' });
    await join(t);
    await t.speak(0.8, 100);
    expect(heard()).toBe(true);
    await permit([camera]);
    await t.speak(0.8, 100);
    await permit([camera, microphone]);
    expect(t.client.snapshot()).toMatchObject(ready);
    // Speech that goes on, and a gap between two words, open nothing.
    await t.speak(0.8, 3000);
    await t.speak(0, defaultHang - 50);
    await t.speak(0.8, 1000);
    expect(heard()).toBe(false);
    await t.speak(0, defaultHang + 50);
    expect(heard()).toBe(false);
    await t.speak(0.8, 50);
    expect(heard()).toBe(true);
  });

  it('lets somebody who joined listen only speak, with one prompt and without rejoining', async () => {
    sfu.canPublish = false;
    const t = make({ canPublish: false });
    await join(t);
    expect(t.client.snapshot()).toMatchObject(listening);
    expect(sfu.prompts).toBe(0);
    sfu.canPublish = true;
    await permit([microphone]);
    expect(t.client.snapshot()).toMatchObject(ready);
    expect(sfu.prompts).toBe(1);
    await t.press();
    expect(heard()).toBe(true);
    expect(t.sessions).toEqual(['general']);
  });

  it('captures nothing for somebody who is watching only', async () => {
    const t = make();
    await join(t, true);
    await permit([camera]);
    expect(t.client.snapshot()).toMatchObject({ watchOnly: true, listenOnly: true });
    await permit([microphone]);
    expect(t.client.snapshot()).toMatchObject({ watchOnly: true, listenOnly: false });
    expect(sfu.prompts).toBe(0);
    await t.client.useMicrophone();
    await t.press();
    expect(heard()).toBe(true);
  });

  it('keeps the open microphone muted if the page is hidden on a phone', async () => {
    const t = make({ mode: 'open' });
    await join(t);
    await permit([camera]);
    t.client.muteHidden();
    await permit([microphone]);
    expect(t.client.snapshot()).toMatchObject({ listenOnly: false, muted: true, mutedOnHide: true });
    await t.speak(0, 1000);
    await t.speak(0.8, 1000);
    expect(heard()).toBe(false);
  });

  it.each([
    ['the browser refuses the microphone', () => { sfu.refusal = new DOMException('no', 'NotAllowedError'); }, /Your browser blocked the microphone/, 1, 0],
    ['the publish fails', () => { sfu.publishFails = true; }, /The microphone could not be used/, 1, 1],
  ])('is not tried again by itself when %s: the page says why, and a choice of microphone tries again', async (_what, fail, why, prompts, publishes) => {
    const t = make();
    await join(t);
    await permit([camera]);
    sfu.prompts = 0;
    sfu.publishes = 0;
    fail();
    await permit([microphone]);
    for (let i = 0; i < 10; i++) {
      vi.advanceTimersByTime(10_000);
      t.clock.advance(10_000);
      await settle();
    }
    expect([sfu.prompts, sfu.publishes]).toEqual([prompts, publishes]);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', listenOnly: false, missing: true, inUse: null });
    expect(t.client.snapshot().why).toMatch(why);
    expect(held()).toBe(false);
    await t.press();
    expect(t.client.snapshot().talking).toBe(false);
    await t.release();
    sfu.refusal = null;
    sfu.publishFails = false;
    await t.client.chooseMicrophone(null);
    await t.press();
    expect(heard()).toBe(true);
    expect(t.sessions).toEqual(['general']);
  });
});

describe('a change that leaves the microphone allowed', () => {
  // conchd writes the whole permission at every camera and share claim.
  it.each<[string, readonly (readonly number[])[]]>([
    ['the camera granted and withdrawn', [[camera, microphone], [microphone]]],
    ['a share granted and withdrawn', [[microphone, screen, screenAudio], [microphone]]],
    ['the same sources in another order', [[microphone, camera], [camera, microphone]]],
    ['every source', [[microphone, camera, screen, screenAudio]]],
  ])('does nothing at all: %s', async (_what, writes) => {
    const t = make();
    await join(t);
    await t.press();
    const [before] = pubs('microphone');
    const track = before?.track;
    const state = t.client.snapshot();
    t.seen.length = 0;
    const mutes: boolean[] = [];
    if (track !== undefined) {
      let muted = track.isMuted;
      Object.defineProperty(track, 'isMuted', { get: () => muted, set: (v: boolean) => { mutes.push(v); muted = v; } });
    }
    const asked = [sfu.prompts, sfu.publishes, sfu.medias.length];
    for (const sources of writes) {
      await permit(sources);
      expect(heard()).toBe(true);
    }
    expect(t.client.snapshot()).toBe(state);
    expect(t.seen).toEqual([]);
    expect(mutes).toEqual([]);
    expect(pubs('microphone')).toEqual([before]);
    expect([sfu.prompts, sfu.publishes, sfu.medias.length]).toEqual(asked);
    expect(t.reports).toEqual(['started']);
  });
});

describe('a change during a join, a publish or a reconnect', () => {
  // Each ends listen only, with nothing held, and can speak once allowed.
  it.each<[string, (t: ReturnType<typeof make>) => Promise<void>]>([
    ['a token that does not name it', async (t) => {
      sfu.sources = [camera];
      await join(t);
    }],
    ['taken away before the capture', async (t) => {
      sfu.duringConnect = () => {
        sfu.sources = [camera];
        room().say();
      };
      await join(t);
    }],
    ['taken away while the browser asks', async (t) => {
      const prompt = deferred();
      sfu.prompt = prompt.promise;
      await join(t);
      expect(t.client.snapshot().phase).toBe('connecting');
      await permit([camera]);
      // Connected without waiting for the answer, which is let go of.
      expect(t.client.snapshot()).toMatchObject(listening);
      prompt.resolve();
      await settle();
    }],
    ['taken away during the publish, which the SDK then counts as made', async (t) => {
      const publish = deferred();
      sfu.holds = [publish.promise];
      await join(t);
      await permit([camera]);
      expect(t.client.snapshot()).toMatchObject(listening);
      publish.resolve();
      await settle();
    }],
    ['taken away during a publish that is never answered', async (t) => {
      sfu.holds = [new Promise(() => undefined)];
      await join(t);
      await permit([camera]);
    }],
  ])('at a join: %s', async (_what, change) => {
    const t = make();
    await change(t);
    expect(t.client.snapshot()).toMatchObject({ ...listening, why: null });
    expect(held()).toBe(false);
    expect(pubs('microphone')).toEqual([]);
    await permit([microphone]);
    expect(t.client.snapshot()).toMatchObject(ready);
    expect(pubs('microphone')).toHaveLength(1);
    await t.press();
    expect(heard()).toBe(true);
    expect(t.sessions).toEqual(['general']);
  });

  it('taken away and given back during a join ends able to speak', async () => {
    const t = make();
    const publish = deferred();
    sfu.holds = [publish.promise];
    await join(t);
    await permit([camera]);
    await permit([microphone]);
    publish.resolve();
    await settle();
    expect(t.client.snapshot()).toMatchObject(ready);
    expect(pubs('microphone')).toHaveLength(1);
    await t.press();
    expect(heard()).toBe(true);
  });

  it('taken away and given back over and over during its own publishes ends as LiveKit last said', async () => {
    const t = make();
    await join(t);
    for (const last of [microphone, camera]) {
      await permit([last === camera ? microphone : camera]);
      for (let i = 0; i < 4; i++) {
        // One publish LiveKit never answers, and one answered too late.
        const late = deferred();
        sfu.holds = [i % 2 === 0 ? new Promise(() => undefined) : late.promise];
        await permit([microphone]);
        await permit([camera]);
        late.resolve();
        await settle();
      }
      sfu.holds = [];
      await permit([last]);
      expect(t.client.snapshot()).toMatchObject(last === microphone ? ready : listening);
      expect(pubs('microphone')).toHaveLength(last === microphone ? 1 : 0);
      expect(held()).toBe(last === microphone);
    }
  });

  it('taken away while Use microphone is publishing is listen only, not a failure', async () => {
    const t = make();
    await join(t, true);
    const publish = deferred();
    sfu.holds = [publish.promise];
    const used = t.client.useMicrophone();
    await settle();
    await permit([camera]);
    publish.resolve();
    await used;
    expect(t.client.snapshot()).toMatchObject({ ...listening, watchOnly: false, why: null });
    // What was asked for then is done once it may be.
    await permit([microphone]);
    await t.press();
    expect(heard()).toBe(true);
  });

  it('a full reconnect alone leaves a microphone that is heard at the next press', async () => {
    const t = make();
    await join(t);
    await t.press();
    await reconnect();
    expect(t.client.snapshot()).toMatchObject(ready);
    expect(heard()).toBe(false);
    await t.release();
    await t.press();
    expect(heard()).toBe(true);
    expect(sfu.prompts).toBe(1);
  });

  it('a microphone the full reconnect could not publish again is published once more', async () => {
    const t = make();
    await join(t);
    await t.press();
    await reconnect(undefined, true);
    expect(t.client.snapshot()).toMatchObject(ready);
    expect(pubs('microphone')).toHaveLength(1);
    expect(heard()).toBe(false);
    await t.release();
    await t.press();
    expect(heard()).toBe(true);
    expect(sfu.publishes).toBe(2);
  });

  it.each([
    ['taken away', [camera], listening],
    ['taken away and given back', [camera, microphone], ready],
  ])('%s while the SDK reconnects', async (_what, words, ends) => {
    const t = make();
    await join(t);
    await t.press();
    await reconnect(() => {
      for (const source of words) {
        sfu.sources = [source];
        room().say();
      }
      // Not published into the interruption.
      expect(sfu.publishes).toBe(1);
    });
    expect(t.client.snapshot()).toMatchObject(ends);
    expect(heard()).toBe(false);
    if (ends === listening) await permit([microphone]);
    await t.release();
    await t.press();
    expect(heard()).toBe(true);
  });

  it('a publish that failed across a reconnect is made again after it', async () => {
    const t = make();
    await join(t);
    await permit([camera]);
    let fail = (): void => undefined;
    sfu.holds = [new Promise((_resolve, reject) => { fail = () => { reject(new Error('signal lost')); }; })];
    await permit([microphone]);
    await reconnect(() => { fail(); });
    expect(t.client.snapshot()).toMatchObject(ready);
    await t.press();
    expect(heard()).toBe(true);
  });
});

// Issue #3830: the SDK says it is back once one track's publication fails (the
// camera's), and the microphone's own comes after.
// Issue #3874: in a full reconnect the SDK publishes the camera again at once,
// before conchd has been asked about the claim.
describe('a camera across a full reconnect', () => {
  // seen is what LiveKit gets of the camera; blank a camera published that sends
  // black frames alone.
  const picture = () => pubs('camera').map((p) => (p.track?.mediaStreamTrack.readyState !== 'live' ? 'dead' : p.track.mediaStreamTrack.enabled ? 'seen' : 'blank'));
  const captures = () => sfu.medias.filter((m) => m.kind === 'video').length;
  const stale: CameraClaimResult = { ok: false, failure: 'invalid', status: 409, code: 'voice_camera_stale' };
  async function on() {
    const t = make();
    await join(t);
    await t.client.startCamera();
    await settle();
    expect(picture()).toEqual(['seen']);
    await t.press();
    return t;
  }
  // conchd is its next answer, given when the test says.
  const conchd = (t: ReturnType<typeof make>, answer: CameraClaimResult) => {
    const wait = deferred();
    t.cameraAnswers.push(wait.promise.then(() => answer));
    return async () => {
      wait.resolve();
      for (let i = 0; i < 4; i++) await settle();
      vi.advanceTimersByTime(5);
      await settle();
    };
  };

  it.each([
    ['LiveKit still allows it', [microphone, camera], ['blank']],
    ['LiveKit no longer allows it', [microphone], []],
  ])('goes on with the same capture once conchd has answered, where %s', async (_what, sources, meanwhile) => {
    const t = await on();
    const answer = conchd(t, claimed);
    const before = pubs('camera')[0]?.track;
    await reconnect(() => {
      sfu.sources = sources;
      room().say();
    });
    // The microphone is back already: the camera holds nothing up.
    expect(t.client.snapshot()).toMatchObject(ready);
    expect(pubs('microphone')).toHaveLength(1);
    expect(picture()).toEqual(meanwhile);
    await t.release();
    await t.press();
    expect(heard()).toBe(true);
    await answer();
    expect(picture()).toEqual(['seen']);
    expect(pubs('camera')[0]?.track).toBe(before);
    expect(t.client.snapshot()).toMatchObject({ cameraTrack: 'published', camera: { kind: 'sending' } });
    expect(t.claims).toEqual([undefined, claimedAt]);
    expect(captures()).toBe(1);
    // And again.
    await reconnect();
    expect(picture()).toEqual(['seen']);
    expect(t.claims).toEqual([undefined, claimedAt, claimedAt]);
  });

  it('refused by conchd stops, lets the camera go and says so', async () => {
    const t = await on();
    const answer = conchd(t, stale);
    await reconnect();
    await answer();
    expect(picture()).toEqual([]);
    expect(held('video')).toBe(false);
    expect(t.client.snapshot().camera).toEqual({ kind: 'failed', reason: 'stale' });
    expect(t.claims).toEqual([undefined, claimedAt]);
  });

  it.each(['before the reconnect', 'before LiveKit is back', 'while conchd is asked'] as const)('turned off %s, it stays off', async (when) => {
    const t = await on();
    const answer = conchd(t, claimed);
    const off = () => { void t.client.stopCamera(); };
    if (when === 'before the reconnect') off();
    await reconnect(when === 'before LiveKit is back' ? off : undefined);
    if (when === 'while conchd is asked') {
      expect(picture()).toEqual(['blank']);
      off();
    }
    await answer();
    expect(picture()).toEqual([]);
    expect(held('video')).toBe(false);
    expect(t.client.snapshot().camera).toEqual({ kind: 'off', ended: 'self' });
    expect(captures()).toBe(1);
  });

  // The SDK takes each track down and publishes it some moments later.
  it('turned off just before the SDK publishes it again, it is taken down', async () => {
    const t = await on();
    const r = room();
    const track = pubs('camera')[0]?.track;
    if (track === undefined) throw new Error('no camera');
    r.state = 'reconnecting';
    r.emit('reconnecting');
    void r.localParticipant.unpublishTrack(track, false);
    void t.client.stopCamera();
    await settle();
    r.published(track);
    await settle();
    expect(picture()).toEqual([]);
    expect(held('video')).toBe(false);
  });

  it('goes to the next connection, still capturing, when the SDK does not get back', async () => {
    const t = await on();
    const r = room();
    const track = pubs('camera')[0]?.track;
    if (track === undefined) throw new Error('no camera');
    r.state = 'reconnecting';
    r.emit('reconnecting');
    void r.localParticipant.unpublishTrack(track, false);
    r.published(track);
    await settle();
    t.clock.advance(reconnectLimit);
    for (let i = 0; i < 4; i++) await settle();
    t.clock.advance(1_000);
    for (let i = 0; i < 8; i++) await settle();
    expect(room()).not.toBe(r);
    expect(picture()).toEqual(['seen']);
    expect(pubs('camera')[0]?.track).toBe(track);
    expect(t.claims).toEqual([undefined, claimedAt]);
  });
});

// Issue #3876: and so it does a share, its picture and its sound.
describe('a share across a full reconnect', () => {
  // sent is what LiveKit gets of each of the share's tracks.
  const sent = () =>
    ['screen_share', 'screen_share_audio'].flatMap((source) =>
      pubs(source).map((p) => (p.track?.mediaStreamTrack.readyState !== 'live' ? 'dead' : p.track.mediaStreamTrack.enabled ? 'sent' : 'blank')),
    );
  const both = [microphone, screen, screenAudio];
  const captures = () => sfu.medias.filter((m) => m.kind === 'video').length;
  const capturing = () => sfu.medias.filter((m) => m.kind === 'video' && m.readyState === 'live').length;
  const refusal = (status: number, code?: string): ShareClaimResult => ({ ok: false, failure: 'invalid', status, ...(code === undefined ? {} : { code }) });
  async function on() {
    const t = make();
    await join(t);
    t.client.startShare();
    for (let i = 0; i < 4; i++) await settle();
    expect(sent()).toEqual(['sent', 'sent']);
    expect(t.client.snapshot().share).toEqual({ kind: 'sharing', audio: true });
    await t.press();
    return t;
  }
  // conchd is its next answer, given when the test says.
  const conchd = (t: ReturnType<typeof make>, answer: ShareClaimResult) => {
    const wait = deferred();
    t.shareAnswers.push(wait.promise.then(() => answer));
    return async () => {
      wait.resolve();
      for (let i = 0; i < 4; i++) await settle();
      vi.advanceTimersByTime(5);
      await settle();
    };
  };

  it.each([
    ['LiveKit still allows it', both, ['blank', 'blank']],
    ['LiveKit no longer allows it', [microphone], []],
  ])('goes on with the same capture once conchd has answered, where %s', async (_what, sources, meanwhile) => {
    const t = await on();
    const answer = conchd(t, claimedShare);
    const before = pubs('screen_share')[0]?.track;
    t.seen.length = 0;
    await reconnect(() => {
      sfu.sources = sources;
      room().say();
    });
    // The microphone is back already: the share holds nothing up.
    expect(t.client.snapshot()).toMatchObject({ ...ready, share: { kind: 'resuming', reconnecting: true } });
    expect(sent()).toEqual(meanwhile);
    await t.release();
    await t.press();
    expect(heard()).toBe(true);
    await answer();
    expect(sent()).toEqual(['sent', 'sent']);
    expect(pubs('screen_share')[0]?.track).toBe(before);
    expect(t.client.snapshot().share).toEqual({ kind: 'sharing', audio: true });
    expect(new Set(t.seen.map((s) => s.share.kind))).toEqual(new Set(['sharing', 'resuming', 'publishing']));
    // Claimed before the picker and after it, and then by name.
    expect(t.shareClaims).toEqual([undefined, undefined, claimedAt]);
    expect(captures()).toBe(1);
    // And again.
    await reconnect();
    expect(sent()).toEqual(['sent', 'sent']);
    expect(t.shareClaims).toEqual([undefined, undefined, claimedAt, claimedAt]);
    expect(t.released).toEqual([]);
  });

  it.each([
    ['its claim has ended', refusal(409, 'voice_share_stale'), 'server', []],
    ['conchd is an older one', refusal(400, 'invalid_request'), 'server', [claimedAt]],
    ['the person may no longer share', refusal(403, 'voice_not_allowed'), 'server', [claimedAt]],
    ['the page has no session there', refusal(409, 'voice_no_session'), 'server', [claimedAt]],
    ['conchd cannot reach LiveKit', refusal(503, 'voice_unavailable'), 'unavailable', [claimedAt]],
  ] as const)('ends, lets the screen go and asks for no new share where %s', async (_what, refused, ended, released) => {
    const t = await on();
    const answer = conchd(t, refused);
    await reconnect();
    expect(sent()).toEqual(['blank', 'blank']);
    await answer();
    expect(sent()).toEqual([]);
    expect(capturing()).toBe(0);
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended });
    expect(t.shareClaims).toEqual([undefined, undefined, claimedAt]);
    expect(t.released).toEqual(released);
  });

  it.each(['before the reconnect', 'before LiveKit is back', 'while conchd is asked'] as const)('stopped %s, it stays off', async (when) => {
    const t = await on();
    const answer = conchd(t, claimedShare);
    const off = () => { t.client.stopShare(); };
    if (when === 'before the reconnect') off();
    await reconnect(when === 'before LiveKit is back' ? off : undefined);
    if (when === 'while conchd is asked') {
      expect(sent()).toEqual(['blank', 'blank']);
      off();
    }
    await answer();
    expect(sent()).toEqual([]);
    expect(capturing()).toBe(0);
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'self' });
    expect(t.released).toEqual([claimedAt]);
    expect(captures()).toBe(1);
  });

  // startReconnect is the SDK taking the share down, before it publishes it.
  const startReconnect = () => {
    const r = room();
    const tracks = ['screen_share_audio', 'screen_share'].flatMap((source) => pubs(source).flatMap((p) => p.track ?? []));
    r.state = 'reconnecting';
    r.emit('reconnecting');
    for (const track of tracks) void r.localParticipant.unpublishTrack(track, false);
    return tracks;
  };

  it('stopped just before the SDK publishes it again, it is taken down', async () => {
    const t = await on();
    const tracks = startReconnect();
    t.client.stopShare();
    await settle();
    for (const track of tracks) room().published(track);
    await settle();
    expect(sent()).toEqual([]);
    expect(capturing()).toBe(0);
  });

  it('published once more after it was stopped, it is taken down', async () => {
    const t = await on();
    await reconnect();
    const tracks = [...pubs('screen_share'), ...pubs('screen_share_audio')].flatMap((p) => p.track ?? []);
    t.client.stopShare();
    await settle();
    for (const track of tracks) room().published(track);
    await settle();
    expect(sent()).toEqual([]);
  });

  it('ends where the SDK does not get back, as a lost connection ends a share', async () => {
    const t = await on();
    const r = room();
    for (const track of startReconnect()) r.published(track);
    await settle();
    t.clock.advance(reconnectLimit);
    for (let i = 0; i < 4; i++) await settle();
    t.clock.advance(1_000);
    for (let i = 0; i < 8; i++) await settle();
    expect(room()).not.toBe(r);
    expect(sent()).toEqual([]);
    expect(capturing()).toBe(0);
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'lost' });
    expect(t.shareClaims).toEqual([undefined, undefined]);
  });

  it('goes to the next connection, still capturing, where the room was renewed meanwhile', async () => {
    const t = await on();
    const r = room();
    for (const track of startReconnect()) r.published(track);
    const track = pubs('screen_share')[0]?.track;
    t.client.presence({
      schema: 'conch.voice_presence.v2',
      channel_id: 1,
      configured: true,
      available: true,
      rooms: [],
      share_ended: { reason: 'rotated', started_at: claimedAt, ended_at: '2026-12-29T10:01:00.000Z' },
    }, null);
    await settle();
    expect(sent()).toEqual(['blank', 'blank']);
    t.clock.advance(reconnectLimit);
    for (let i = 0; i < 4; i++) await settle();
    t.clock.advance(1_000);
    for (let i = 0; i < 8; i++) await settle();
    expect(room()).not.toBe(r);
    expect(sent()).toEqual(['sent', 'sent']);
    expect(pubs('screen_share')[0]?.track).toBe(track);
    expect(t.client.snapshot().share).toEqual({ kind: 'sharing', audio: true, resumed: true });
    expect(t.shareClaims).toEqual([undefined, undefined, claimedAt]);
  });

  // The browser's own Stop sharing ends the capture; the SDK takes it down too.
  it('ended by the browser as the connection goes, it says so', async () => {
    const t = await on();
    const capture = pubs('screen_share')[0]?.track?.mediaStreamTrack as unknown as EventTarget & Media;
    const r = room();
    r.state = 'reconnecting';
    r.emit('reconnecting');
    capture.readyState = 'ended';
    for (const p of [...pubs('screen_share'), ...pubs('screen_share_audio')]) if (p.track !== undefined) void r.localParticipant.unpublishTrack(p.track, false);
    capture.dispatchEvent(new Event('ended'));
    await settle();
    vi.advanceTimersByTime(5);
    await settle();
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'browser' });
    expect(capturing()).toBe(0);
  });
});

describe('a microphone published again only after the reconnect', () => {
  it.each<{ readonly what: string; readonly act: (t: ReturnType<typeof make>) => Promise<void> | void; readonly live: boolean }>([
    { what: 'a key pressed since is heard', act: (t) => t.press(), live: true },
    { what: 'a key pressed and let go is not', act: async (t) => { await t.press(); await t.release(); }, live: false },
    { what: 'a key held since before is not', act: () => undefined, live: false },
    { what: 'somebody muted is not', act: async (t) => { t.client.setMuted(true); await t.press(); }, live: false },
    { what: 'somebody a moderator muted is not', act: async (t) => { t.client.setServerMuted(true); await t.press(); }, live: false },
    { what: 'a phone page that was hidden is not', act: async (t) => { await t.press(); t.client.lost(); t.client.muteHidden(); await settle(); }, live: false },
    { what: 'somebody who left is not', act: async (t) => { await t.client.leave(); await t.press(); }, live: false },
  ])('$what, and the page says so', async ({ act, live }) => {
    const t = make();
    await join(t);
    await t.press();
    const { arrive, reconnected } = await late();
    await reconnected();
    if (live) await t.release();
    await act(t);
    const says = () => [heard(), t.client.snapshot().transmitting];
    expect(says()).toEqual([live, live]);
    // The late one is taken down again: the page has published its own by then.
    await arrive();
    expect(says()).toEqual([live, live]);
    expect(pubs('microphone').length).toBeLessThan(2);
  });

  it.each([true, false])('the adapter makes one that arrives what the gate says: open %s', async (open) => {
    const events = new Proxy({}, { get: () => () => undefined }) as Parameters<ReturnType<typeof newLiveKitRoom>['connect']>[4];
    const adapter = newLiveKitRoom();
    await adapter.connect('wss://lk.example', 'join-token', 'room-name', true, events);
    await adapter.setSending(!open);
    const { arrive } = await late();
    await adapter.setSending(open);
    await arrive();
    expect(heard()).toBe(open);
    await adapter.setSending(!open);
    expect(heard()).toBe(!open);
    await adapter.close();
  });
});

// A private call does not shut its microphone for a reconnect, so a change can
// be made while LiveKit has still to answer.
describe('a private call whose microphone is published again late', () => {
  type Call = Awaited<ReturnType<typeof connectPrivateCall>>;
  const visibility = (value: 'visible' | 'hidden') => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => value });
    document.dispatchEvent(new Event('visibilitychange'));
  };
  afterEach(() => { Reflect.deleteProperty(document, 'visibilityState'); });

  it.each<{ readonly what: string; readonly transmit: boolean; readonly before?: (c: Call) => void; readonly during: (c: Call, end: AbortController) => void; readonly live: boolean }>([
    { what: 'nothing changed in open mic', transmit: true, during: () => undefined, live: true },
    { what: 'unmuted', transmit: true, before: (c) => { c.setMuted(true); }, during: (c) => { c.setMuted(false); }, live: true },
    { what: 'muted', transmit: true, during: (c) => { c.setMuted(true); }, live: false },
    { what: 'muted and unmuted', transmit: true, during: (c) => { c.setMuted(true); c.setMuted(false); }, live: true },
    { what: 'the key not pressed', transmit: false, during: () => undefined, live: false },
    { what: 'the key pressed', transmit: false, during: (c) => { c.setTalking(true); }, live: true },
    { what: 'the key pressed and let go', transmit: false, during: (c) => { c.setTalking(true); c.setTalking(false); }, live: false },
    { what: 'the key pressed by somebody muted', transmit: false, before: (c) => { c.setMuted(true); }, during: (c) => { c.setTalking(true); }, live: false },
    { what: 'the page hidden on a phone', transmit: true, during: () => { visibility('hidden'); }, live: false },
    { what: 'hung up', transmit: true, before: (c) => { c.setMuted(true); }, during: (c, end) => { c.setMuted(false); end.abort(); }, live: false },
  ])('$what: heard $live', async ({ transmit, before, during, live }) => {
    vi.stubGlobal('matchMedia', (query: string) => ({ matches: query === '(pointer: coarse) and (hover: none)', addEventListener: () => undefined, removeEventListener: () => undefined }));
    const end = new AbortController();
    const grant = { ...callSession, identity: 'p7', expires_at: new Date(Date.now() + 15_000).toISOString() } as PrivateCallSessionV1;
    const handle = await connectPrivateCall(grant, end.signal, () => undefined, { microphone: null, transmit });
    before?.(handle);
    await settle();
    const first = pubs('microphone')[0];
    const { arrive } = await late();
    during(handle, end);
    await settle();
    const second = await arrive();
    expect(heard()).toBe(live);
    expect(second.track?.isMuted === false && held()).toBe(live);
    // The old one's end, told only now, changes nothing.
    room().emit('localTrackUnpublished', first);
    await settle();
    expect(heard()).toBe(live);
    end.abort();
    expect(held()).toBe(false);
  });

  it('a change made just as it arrives is the one that counts', async () => {
    const end = new AbortController();
    const grant = { ...callSession, identity: 'p7', expires_at: new Date(Date.now() + 15_000).toISOString() } as PrivateCallSessionV1;
    const handle = await connectPrivateCall(grant, end.signal, () => undefined, { microphone: null, transmit: false });
    const { arrive } = await late();
    handle.setTalking(true);
    await settle();
    const arrived = arrive();
    handle.setTalking(false);
    await arrived;
    expect(heard()).toBe(false);
    end.abort();
  });
});

// Issue #3875: LiveKit's answer for the microphone came too late for the SDK, or
// never: the SDK is back in the room with no microphone published.
describe('a private call whose microphone the reconnect did not publish', () => {
  type Call = Awaited<ReturnType<typeof connectPrivateCall>>;
  const visibility = (value: 'visible' | 'hidden') => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => value });
  };
  beforeEach(() => {
    vi.stubGlobal('matchMedia', (query: string) => ({ matches: query === '(pointer: coarse) and (hover: none)', addEventListener: () => undefined, removeEventListener: () => undefined }));
  });
  afterEach(() => {
    vi.restoreAllMocks();
    Reflect.deleteProperty(document, 'visibilityState');
  });
  async function join(transmit = true, microphone: { readonly id: string; readonly label: string } | null = null) {
    const end = new AbortController();
    const grant = { ...callSession, identity: 'p7', expires_at: new Date(Date.now() + 15_000).toISOString() } as PrivateCallSessionV1;
    const call = await connectPrivateCall(grant, end.signal, () => undefined, { microphone, transmit });
    return { call, end };
  }
  const settled = async () => { for (let i = 0; i < 4; i++) await settle(); };
  const lost = { problem: callMicrophoneLost };
  const fine = { problem: null };

  it.each<{ readonly what: string; readonly transmit: boolean; readonly before?: (c: Call) => void; readonly during?: (c: Call, end: AbortController) => void; readonly live: boolean }>([
    { what: 'the open microphone', transmit: true, live: true },
    { what: 'somebody muted', transmit: true, before: (c) => { c.setMuted(true); }, live: false },
    { what: 'somebody who mutes meanwhile', transmit: true, during: (c) => { c.setMuted(true); }, live: false },
    { what: 'somebody who unmutes meanwhile', transmit: true, before: (c) => { c.setMuted(true); }, during: (c) => { c.setMuted(false); }, live: true },
    { what: 'the key not pressed', transmit: false, live: false },
    { what: 'the key held all along', transmit: false, before: (c) => { c.setTalking(true); }, live: true },
    { what: 'the key pressed meanwhile', transmit: false, during: (c) => { c.setTalking(true); }, live: true },
    { what: 'the key let go meanwhile', transmit: false, before: (c) => { c.setTalking(true); }, during: (c) => { c.setTalking(false); }, live: false },
    { what: 'a phone page hidden, its event missed', transmit: true, before: () => { visibility('hidden'); }, live: false },
    { what: 'somebody who hangs up meanwhile', transmit: true, during: (_c, end) => { end.abort(); }, live: false },
  ])('$what: heard $live, and the late answer changes nothing', async ({ transmit, before, during, live }) => {
    const { call, end } = await join(transmit);
    before?.(call);
    await settle();
    const { arrive, reconnected } = await late();
    const answer = deferred();
    sfu.holds = [answer.promise];
    await reconnected();
    await settled();
    expect(sfu.publishes).toBe(2);
    during?.(call, end);
    answer.resolve();
    await settled();
    expect(heard()).toBe(live);
    expect(call.microphone()).toMatchObject(fine);
    const over = end.signal.aborted;
    if (!over) expect(pubs('microphone')).toHaveLength(1);
    // The old capture is let go of: no more than one is open.
    expect(sfu.medias.filter((m) => m.readyState === 'live')).toHaveLength(over ? 0 : 1);
    const now = pubs('microphone');
    await arrive();
    await settled();
    expect(pubs('microphone')).toEqual(now);
    expect(heard()).toBe(live);
    end.abort();
    expect(held()).toBe(false);
  });

  it.each([
    ['LiveKit answers that one neither', () => { sfu.publishFails = true; }, 2],
    ['the browser refuses the microphone', () => { sfu.refusal = new DOMException('no', 'NotAllowedError'); }, 1],
  ])('when %s, the page says so after one attempt, and the person can ask for one', async (_what, fail, publishes) => {
    const { call, end } = await join();
    const { reconnected } = await late();
    fail();
    await reconnected();
    await settled();
    expect(call.microphone()).toMatchObject(lost);
    expect(held()).toBe(false);
    for (let i = 0; i < 10; i++) {
      vi.advanceTimersByTime(10_000);
      await settled();
    }
    expect([sfu.prompts, sfu.publishes]).toEqual([2, publishes]);
    // Another reconnect captures nothing by itself.
    room().emit('reconnecting');
    room().emit('reconnected');
    await settled();
    expect(sfu.prompts).toBe(2);

    await call.openMicrophone(null);
    expect(call.microphone().problem).toMatch(/try again/i);
    expect(held()).toBe(false);
    sfu.publishFails = false;
    sfu.refusal = null;
    call.setMuted(true);
    await call.openMicrophone(null);
    await settled();
    expect(call.microphone()).toMatchObject(fine);
    expect(pubs('microphone')).toHaveLength(1);
    expect(heard()).toBe(false);
    call.setMuted(false);
    await settled();
    expect(heard()).toBe(true);
    end.abort();
    expect(held()).toBe(false);
  });

  it('a connection gone again during the attempt is one attempt more, once it is back', async () => {
    const { call, end } = await join();
    const first = await late();
    let fail = (): void => undefined;
    sfu.holds = [new Promise((_resolve, reject) => { fail = () => { reject(new Error('signal lost')); }; })];
    await first.reconnected();
    await settled();
    const r = room();
    r.state = 'reconnecting';
    r.emit('reconnecting');
    fail();
    await settled();
    expect(call.microphone()).toMatchObject(fine);
    expect(sfu.publishes).toBe(2);
    r.state = 'connected';
    r.emit('reconnected');
    await settled();
    expect(sfu.publishes).toBe(3);
    expect(heard()).toBe(true);
    end.abort();
  });

  it('a reconnect over before the attempt fails is one attempt more too', async () => {
    const { end } = await join();
    const first = await late();
    let fail = (): void => undefined;
    sfu.holds = [new Promise((_resolve, reject) => { fail = () => { reject(new Error('timed out')); }; })];
    await first.reconnected();
    await settled();
    room().emit('reconnecting');
    room().emit('reconnected');
    await settled();
    expect(sfu.publishes).toBe(2);
    fail();
    await settled();
    expect(sfu.publishes).toBe(3);
    expect(heard()).toBe(true);
    end.abort();
  });

  // The microphone chosen is unplugged while it is being published once more, so
  // the page says it is lost and has the button, and LiveKit hasn't answered.
  it.each([
    { what: 'the open microphone', transmit: true, live: true },
    { what: 'somebody muted', transmit: true, act: (c: Call) => { c.setMuted(true); }, live: false },
    { what: 'the key not pressed', transmit: false, live: false },
    { what: 'the key pressed meanwhile', transmit: false, act: (c: Call) => { c.setTalking(true); }, live: true },
  ])('the button pressed during the attempt waits for it, and opens one microphone: $what, heard $live', async ({ transmit, act, live }) => {
    const { call, end } = await join(transmit, { id: 'usb', label: 'USB' });
    const { reconnected } = await late();
    const answer = deferred();
    sfu.holds = [answer.promise];
    await reconnected();
    await settled();
    room().emit('mediaDevicesChanged');
    await settled();
    expect(call.microphone()).toMatchObject(lost);

    const opened = call.openMicrophone(null);
    act?.(call);
    await settled();
    answer.resolve();
    await opened;
    await settled();
    expect(call.microphone()).toMatchObject(fine);
    // The join, the attempt and the button: one capture each, one left.
    expect([sfu.prompts, sfu.publishes]).toEqual([3, 2]);
    expect(pubs('microphone')).toHaveLength(1);
    expect(sfu.medias.filter((m) => m.readyState === 'live')).toHaveLength(1);
    expect(heard()).toBe(live);
    end.abort();
    expect(held()).toBe(false);
  });

  it('says the line is interrupted until the microphone is published, and captures the one chosen last', async () => {
    const now = vi.spyOn(Date, 'now');
    const t0 = 1_800_000_000_000;
    now.mockReturnValue(t0);
    const { call, end } = await join();
    const first = await late();
    sfu.publishFails = true;
    await first.reconnected();
    await settled();
    expect(call.microphone()).toMatchObject(lost);
    expect(call.line()).toBe('up');
    sfu.publishFails = false;
    await call.openMicrophone({ id: 'usb', label: 'USB' });
    const again = await late();
    now.mockReturnValue(t0 + 4_000);
    room().emit('reconnecting');
    expect(call.line()).toBe('own');
    const answer = deferred();
    sfu.holds = [answer.promise];
    await again.reconnected();
    await settled();
    expect(call.line()).toBe('own');
    expect(sfu.devices.at(-1)).toEqual({ exact: 'usb' });
    answer.resolve();
    await settled();
    expect(call.line()).toBe('up');
    expect(heard()).toBe(true);
    end.abort();
  });

  it('an ordinary reconnect captures nothing, and tells nothing', async () => {
    const { call, end } = await join();
    const told = vi.fn();
    call.subscribe(told);
    const track = pubs('microphone')[0]?.track;
    await reconnect();
    await settled();
    expect(pubs('microphone').map((p) => p.track)).toEqual([track]);
    expect([sfu.prompts, sfu.publishes]).toEqual([1, 1]);
    expect(told).not.toHaveBeenCalled();
    expect(heard()).toBe(true);
    end.abort();
  });
});

it('a microphone LiveKit closed with the permission standing is one to choose again, and is not tried in a loop', async () => {
  const t = make();
  await join(t);
  await t.press();
  closeMicrophone();
  vi.advanceTimersByTime(0);
  await settle();
  expect(t.client.snapshot()).toMatchObject(listening);
  expect(held()).toBe(false);
  vi.advanceTimersByTime(permissionWait * 5);
  await settle();
  expect(t.client.snapshot()).toMatchObject({ phase: 'connected', listenOnly: false, missing: true, transmitting: false });
  expect(sfu.publishes).toBe(1);
  await t.release();
  await t.client.chooseMicrophone(null);
  await t.press();
  expect(heard()).toBe(true);
  expect(t.sessions).toEqual(['general']);
});

// Issue #3879: a full reconnect puts the person's other device out, so conchd
// is asked whose place in voice it is before anything of this one is sent.
describe('a connection LiveKit has taken anew', () => {
  const settled = async () => { for (let i = 0; i < 4; i++) await settle(); };
  // anew is the SDK in the room again, as a new participant.
  const anew = () => { room().localParticipant.sid = `${room().localParticipant.sid}x`; };
  // sent is whether the microphone or a picture was ever on its way.
  const watch = () => {
    const seen = { sent: false };
    const look = () => { seen.sent ||= heard() || shown(); };
    const shown = () => pubs('camera').some((p) => p.track !== undefined && !p.trackInfo.muted && p.track.mediaStreamTrack.enabled);
    const r = room();
    const published = r.published.bind(r);
    r.published = (track, muted) => {
      const pub = published(track, muted);
      look();
      return pub;
    };
    return { seen, look };
  };

  it.each(['replaced', 'current'] as const)('sends nothing before the answer, and after %s as it says', async (answer) => {
    const asked = deferred();
    const standing = vi.fn(async () => {
      await asked.promise;
      return answer;
    });
    const t = make({ standing });
    await join(t);
    void t.client.startCamera();
    await settled();
    await t.press();
    expect(heard()).toBe(true);
    const { seen, look } = watch();
    await reconnect(anew);
    await t.press();
    look();
    expect(seen.sent).toBe(false);
    expect(standing).toHaveBeenCalledTimes(1);
    expect(t.client.snapshot().phase).toBe('reconnecting');
    asked.resolve();
    await settled();
    await t.press();
    look();
    expect(seen.sent).toBe(answer === 'current');
    expect(t.client.snapshot()).toMatchObject(answer === 'current' ? { phase: 'connected', camera: { kind: 'sending' } } : { phase: 'stopped', why: 'You joined voice on another device.' });
    expect(held()).toBe(answer === 'current');
    expect(held('video')).toBe(answer === 'current');
  });

  it('is asked about before the reconnect is over, at the first track taken down', async () => {
    const standing = vi.fn(() => Promise.resolve('current' as const));
    await join(make({ standing }));
    const r = room();
    r.state = 'reconnecting';
    r.emit('reconnecting');
    expect(standing).not.toHaveBeenCalled();
    anew();
    closeMicrophone();
    expect(standing).toHaveBeenCalledTimes(1);
  });

  it('is asked about for a person who sends nothing, when the reconnect is over', async () => {
    const standing = vi.fn(() => Promise.resolve('current' as const));
    const t = make({ standing });
    await join(t, true);
    await reconnect(anew);
    expect(standing).toHaveBeenCalledTimes(1);
    expect(t.client.snapshot().phase).toBe('connected');
  });

  it('is asked about again when the SDK had to make another', async () => {
    const standing = vi.fn(() => Promise.resolve('current' as const));
    await join(make({ standing }));
    await reconnect(() => {
      anew();
      closeMicrophone();
      anew();
    });
    expect(standing).toHaveBeenCalledTimes(2);
  });

  it('the old connection resumed is not asked about', async () => {
    const standing = vi.fn(() => Promise.resolve('replaced' as const));
    const t = make({ standing });
    await join(t);
    for (const event of ['signalReconnecting', 'reconnecting']) {
      room().emit(event);
      room().emit('reconnected');
      await settled();
    }
    expect(standing).not.toHaveBeenCalled();
    expect(t.client.snapshot().phase).toBe('connected');
  });
});
