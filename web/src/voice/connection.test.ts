import { describe, expect, it, vi } from 'vitest';
import type { CompanionEndReason, CompanionGrantResult, CompanionPageEnd } from '../platform/desktop/bridge';
import type { ShareClaimResult, TransmitAnswer, VoiceJoinStanding, VoiceSessionResult, VoiceViewerResult } from '../api';
import { voicePresenceV2Schema, voicePresenceV3Schema, type VoicePresenceV2, type VoiceSessionRequestV1 } from '../schema/voice';
import type { CameraClaimResult } from '../api';
import type { Camera, CameraProfile, KeptCamera } from './camera';
import { VoiceClient, openAudio, chosenGone, companionDefaultQuality, companionInsecure, companionQualities, companionEnds, companionQuality, companionLeftWatching, companionLost, companionRefusals, shareQualityRefusedNote, type CompanionEnv, earlierGone, levelEvery, lineEvery, meterEvery, outputMoved, outputRefused, endingLimit, handoffLimit, reconnectLimit, reportWait, standingAgain, standingWait, type CameraTrack, type Microphone, type ModeStore, type Output, type Phase, type Processing, type ProcessingStore, type Room, type RoomEvents, type ShareSink } from './connection';
import { shareNote } from './native/words';
import { qualityLaterNote, resumeLimit, settleQuality, type Captured, type KeptScreen, type SettledQuality, type ShareQuality } from './share';
import { defaultTail } from './gate';
import { forget, recent } from '../diagnostics';
import { FakeClock, settle } from './fakes';

const token = 'join-token-secret-value';
const roomName = 'conch-room-secret-name';
// What a page names its join by (issue #3879).
const joinIds = /^[0-9a-f]{32}$/;

class StubRoom implements Room {
  events: RoomEvents | null = null;
  sending: boolean[] = [];
  deafened: boolean[] = [];
  closed = false;
  connectError = false;
  // When set, connect or publishMicrophone rejects with this, as a browser
  // refusing the microphone does (issue #586).
  connectFailure: Error | null = null;
  microphoneFailure: Error | null = null;
  connectArgs: { url: string; token: string; roomName: string; publish: boolean } | null = null;
  // LiveKit's joined_at for the local participant, in seconds (issue #2681).
  joinedSecond: number | undefined = 1_792_000_000;
  joinedAt = (): number | undefined => this.joinedSecond;
  // Its joined_at_ms, which a LiveKit from before that field leaves out.
  joinedMs: number | undefined = undefined;
  joinedAtMs = (): number | undefined => this.joinedMs;
  // Other connections' LiveKit identities in the room.
  remotes = new Set<string>();
  hasRemoteParticipant = (identity: string): boolean => this.remotes.has(identity);
  levelNow = 0;
  // The browser's word on the way to LiveKit (issue #3825).
  pathNow: 'up' | 'down' | null = null;
  path = (): 'up' | 'down' | null => this.pathNow;
  // What happened, in order, across the room and the reports (issue #495).
  log: string[] | null = null;
  // When set, a mute waits for the test to let it finish; and so, apart, an
  // unmute (issue #965).
  holdMute = false;
  heldMute: (() => void) | null = null;
  holdUnmute = false;
  heldUnmute: (() => void) | null = null;
  // The audio context the client handed the last connect (issue #1794).
  audioArg: AudioContext | null | undefined = undefined;
  connect = (url: string, tok: string, name: string, publish: boolean, events: RoomEvents, audio?: AudioContext | null): Promise<void> => {
    this.connectArgs = { url, token: tok, roomName: name, publish };
    this.audioArg = audio;
    this.events = events;
    if (this.connectFailure !== null) return Promise.reject(this.connectFailure);
    return this.connectError ? Promise.reject(new Error('unreachable')) : Promise.resolve();
  };
  setSending = (on: boolean): Promise<void> => {
    this.sending.push(on);
    this.log?.push(on ? 'unmute' : 'mute');
    if (on && this.holdUnmute) {
      return new Promise((resolve) => {
        this.heldUnmute = resolve;
      });
    }
    if (!on && this.holdMute) {
      return new Promise((resolve) => {
        this.heldMute = () => {
          this.log?.push('muted');
          resolve();
        };
      });
    }
    return Promise.resolve();
  };
  setDeafened = (on: boolean): void => {
    this.deafened.push(on);
    this.deafenedWhen.push(this.connectArgs !== null);
  };
  // Issue #683: for each deafen handed to the room, whether it was connected
  // by then.
  deafenedWhen: boolean[] = [];
  // Issue #661: each volume handed to the room, and whether the room was
  // connected by then.
  volumes: { readonly principal: number; readonly volume: number; readonly connected: boolean }[] = [];
  setVolume = (principal: number, volume: number): void => {
    this.volumes.push({ principal, volume, connected: this.connectArgs !== null });
  };
  level = (): number => this.levelNow;
  // Each tap's call, and what the room answers: nothing waited for before it.
  startAudioCalls = 0;
  startAudioFailure: Error | null = null;
  startAudio = (): Promise<void> => {
    this.startAudioCalls++;
    return this.startAudioFailure === null ? Promise.resolve() : Promise.reject(this.startAudioFailure);
  };
  // When set, closing the room reports it disconnected, as the SDK does for
  // a room that had joined.
  disconnectOnClose = false;
  // When set, closing waits for the test to finish it (issue #1581: a
  // companion's leave in flight).
  holdClose = false;
  heldClose: (() => void) | null = null;
  close = (): Promise<void> => {
    this.closed = true;
    this.order?.push('close');
    this.camLog.push('close');
    if (this.disconnectOnClose) this.events?.onDisconnected('lost');
    if (this.holdClose) {
      return new Promise((resolve) => {
        this.heldClose = resolve;
      });
    }
    return Promise.resolve();
  };
  // The share and watch half of a room (issue #444), recorded.
  calls: string[] = [];
  watching: boolean[] = [];
  sinks: (ShareSink | null)[] = [];
  pickAudio = true;
  pickFails = false;
  pickError: Error | null = null;
  // Issue #1581: made the desktop's screen companion before connecting, and
  // the order of what the room, conchd and main were asked (when set).
  companion = false;
  order: string[] | null = null;
  setCompanion = (on: boolean): void => {
    this.companion = on;
  };
  // The audio context the client handed publishMicrophone (issue #1794).
  microphoneAudio: AudioContext | null | undefined = undefined;
  publishMicrophone = (audio?: AudioContext | null): Promise<void> => {
    this.microphoneAudio = audio;
    this.calls.push('microphone');
    return this.microphoneFailure === null ? Promise.resolve() : Promise.reject(this.microphoneFailure);
  };
  // What setWatches asked for, in full, and whether it watched anything.
  streamWatches: { readonly watched: number[]; readonly focused: number | null }[] = [];
  setWatches = (watched: ReadonlySet<number>, focused: number | null): void => {
    this.streamWatches.push({ watched: [...watched], focused });
    this.watching.push(watched.size > 0);
  };
  attachStream = (_principal: number, sink: ShareSink | null): void => {
    this.sinks.push(sink);
  };
  pickScreen = (): Promise<Captured> => {
    this.calls.push('pick');
    this.order?.push('pick');
    return this.pickFails ? Promise.reject(this.pickError ?? new Error('picker closed')) : Promise.resolve({ audio: this.pickAudio });
  };
  qualities: ShareQuality[] = [];
  // The size of the screen captured, for Auto to settle against.
  capture: { width: number; height: number } = { width: 1920, height: 1080 };
  settled = (quality: ShareQuality): SettledQuality => settleQuality(quality, this.capture);
  setShareQuality = (quality: ShareQuality): Promise<void> => {
    this.qualities.push(quality);
    return Promise.resolve();
  };
  readShareStats = (): Promise<null> => Promise.resolve(null);
  publishScreen = (): Promise<void> => {
    this.calls.push('publish');
    this.order?.push('publish');
    return Promise.resolve();
  };
  stopScreen = (): Promise<void> => {
    this.calls.push('stop');
    this.order?.push('unpublish');
    return Promise.resolve();
  };
  // Issue #516: a capture handed from one connection to the next.
  keptLive = true;
  keepScreen = (): KeptScreen | null => {
    this.calls.push('keep');
    const calls = this.calls;
    return {
      audio: this.pickAudio,
      live: () => this.keptLive,
      onEnded: null,
      stop: () => {
        calls.push('stop kept');
      },
    };
  };
  adoptScreen = (): void => {
    this.calls.push('adopt');
  };
  // Issue #658: the microphone chosen before connecting, each switch, the
  // list the browser gives and the device in use. A switch can be held for
  // the test to let finish, or fail.
  choices: (string | null)[] = [];
  switches: (string | null)[] = [];
  switchFailure: Error | null = null;
  holdSwitch = false;
  heldSwitch: (() => void) | null = null;
  list: readonly Microphone[] | null = [
    { id: 'default', label: 'Default - Headset' },
    { id: 'mic-1', label: 'Headset' },
    { id: 'mic-2', label: 'Webcam' },
  ];
  listed = 0;
  inUseNow: string | null = 'default';
  setMicrophone = (choice: string | null): void => {
    this.choices.push(choice);
  };
  switchMicrophone = (choice: string | null): Promise<void> => {
    this.switches.push(choice);
    const finish = (): Promise<void> => {
      if (this.switchFailure !== null) {
        this.inUseNow = null;
        return Promise.reject(this.switchFailure);
      }
      this.inUseNow = choice ?? 'default';
      return Promise.resolve();
    };
    if (!this.holdSwitch) return finish();
    return new Promise<void>((resolve) => {
      this.heldSwitch = resolve;
    }).then(finish);
  };
  microphones = (): Promise<readonly Microphone[] | null> => {
    this.listed++;
    return Promise.resolve(this.list);
  };
  microphoneInUse = (): string | null => this.inUseNow;
  // Issue #659: the voice processing handed to the room, and what each
  // capture says of it (all three as asked, unless a test keeps one on).
  processing: boolean[] = [];
  asked = true;
  kept: Partial<Processing> = {};
  setProcessing = (on: boolean): void => {
    this.processing.push(on);
    this.asked = on;
  };
  microphoneProcessing = (): Processing | null =>
    this.inUseNow === null ? null : { echoCancellation: this.asked, noiseSuppression: this.asked, autoGainControl: this.asked, ...this.kept };
  // Issue #660: each output handed to the room, and whether the room was
  // connected by then; the outputs the browser lists; and, when set, a
  // refusal of every output but the system default.
  outputCalls: { readonly id: string; readonly connected: boolean }[] = [];
  outputList: readonly Output[] = [
    { id: 'default', label: 'Default - Headset' },
    { id: 'out-1', label: 'Desk speakers' },
    { id: 'out-2', label: 'Headset' },
  ];
  outputsRead = 0;
  outputFailure: Error | null = null;
  switchOutput = (id: string): Promise<void> => {
    this.outputCalls.push({ id, connected: this.connectArgs !== null });
    return this.outputFailure !== null && id !== '' ? Promise.reject(this.outputFailure) : Promise.resolve();
  };
  outputs = (): Promise<readonly Output[]> => {
    this.outputsRead++;
    return Promise.resolve(this.outputList);
  };
  // The camera (ADR-015): each step recorded in camLog, which the test shares
  // with conchd's camera calls, so that their order is seen; the local
  // track's state; a capture that fails with a browser's error; and the
  // cameras listed.
  camLog: string[] = [];
  camState: CameraTrack = 'none';
  captureError: Error | null = null;
  grantError: Error | null = null;
  cameraList: readonly Camera[] | null = [
    { id: 'cam-1', label: 'Desk camera' },
    { id: 'cam-2', label: 'Laptop camera' },
  ];
  keptLiveCamera = true;
  viewings: boolean[] = [];
  claimedSets: number[][] = [];
  // The profile each capture asked for, and the step a test holds: the next
  // capture, grant wait or publish waits until the test lets it go. As in
  // sdk.ts, a stop ends a grant wait or a publish under way; a capture asked
  // of the browser still comes, and its owner lets it go.
  profiles: (CameraProfile | undefined)[] = [];
  hold: 'capture' | 'grant' | 'publish' | null = null;
  letGo: () => void = () => undefined;
  private held: { readonly step: string; readonly fail: () => void } | null = null;
  private waitHeld(step: 'capture' | 'grant' | 'publish'): Promise<void> {
    return new Promise<void>((resolve, reject) => {
      this.letGo = resolve;
      this.held = { step, fail: () => { reject(new Error('stopped')); } };
    });
  }
  // Resolves at once but for the step held, so that an unheld test takes the
  // same turns it always did.
  private holdThen(step: 'capture' | 'grant' | 'publish', then: () => void): Promise<void> {
    if (this.hold !== step) {
      then();
      return Promise.resolve();
    }
    this.hold = null;
    return this.waitHeld(step).then(then);
  }
  captureCamera = (choice: string | null, profile?: CameraProfile): Promise<void> => {
    this.profiles.push(profile);
    this.camLog.push(`capture ${choice ?? 'browser'}`);
    if (this.captureError !== null) return Promise.reject(this.captureError);
    return this.holdThen('capture', () => {
      this.camState = 'captured';
    });
  };
  awaitCameraGrant = (): Promise<void> => {
    this.camLog.push('grant');
    if (this.grantError !== null) return Promise.reject(this.grantError);
    return this.holdThen('grant', () => undefined);
  };
  publishCamera = (): Promise<void> => {
    this.camLog.push('publish camera');
    return this.holdThen('publish', () => {
      this.camState = 'published';
      this.events?.onCameraChanged();
    });
  };
  stopCamera = (): Promise<void> => {
    if (this.camState !== 'none') this.camLog.push('stop camera');
    this.camState = 'none';
    const held = this.held;
    if (held !== null && held.step !== 'capture') {
      this.held = null;
      held.fail();
    }
    this.events?.onCameraChanged();
    return Promise.resolve();
  };
  keepCamera = (): KeptCamera | null => {
    if (this.camState === 'none') return null;
    this.camLog.push('keep camera');
    this.camState = 'none';
    // As sdk.ts: the room says its own camera changed, at once.
    this.events?.onCameraChanged();
    const log = this.camLog;
    return {
      live: () => this.keptLiveCamera,
      onEnded: null,
      stop: () => {
        log.push('stop kept camera');
      },
    };
  };
  adoptCamera = (): void => {
    this.camLog.push('adopt camera');
    this.camState = 'captured';
  };
  cameraTrack = (): CameraTrack => this.camState;
  camDevice = 'cam-1';
  cameraInUse = (): string | null => (this.camState === 'none' ? null : this.camDevice);
  cameras = (): Promise<readonly Camera[] | null> => Promise.resolve(this.cameraList);
  switchError: Error | null = null;
  // When set, the next switch waits, and the test fails it.
  holdSwitchCamera = false;
  failHeldSwitch: ((err: Error) => void) | null = null;
  switchCamera = (choice: string): Promise<void> => {
    this.camLog.push(`switch ${choice}`);
    if (this.holdSwitchCamera) {
      this.holdSwitchCamera = false;
      return new Promise((_resolve, reject) => {
        this.failHeldSwitch = reject;
      });
    }
    if (this.switchError === null) {
      this.camDevice = choice;
      return Promise.resolve();
    }
    this.camState = 'none';
    return Promise.reject(this.switchError);
  };
  attachSelf = (): void => undefined;
  shareSurface = (): null => null;
  shareSelves: (HTMLVideoElement | null)[] = [];
  attachShareSelf = (el: HTMLVideoElement | null): void => {
    this.shareSelves.push(el);
  };
  setViewing = (on: boolean): void => {
    this.viewings.push(on);
  };
  shownSets: boolean[] = [];
  setShown = (on: boolean): void => {
    this.shownSets.push(on);
  };
  setCameras = (claimed: ReadonlySet<number>): void => {
    this.claimedSets.push([...claimed]);
  };
  attachCamera = (): void => undefined;
}

// The mode the harness starts in: push to talk, which most of these tests are of (issue #1244 made the open microphone the default).
const pushToTalk: ModeStore = { get: () => 'ptt', set: () => undefined };

const okSession = (canPublish = true): VoiceSessionResult => ({
  ok: true,
  value: {
    livekit_url: 'wss://lk.example',
    identity: 'p7',
    rooms: [{ room: roomName, token, can_publish: canPublish, expires_at: '2026-10-16T00:00:15.000Z' }],
  },
});

const okViewer = (): VoiceViewerResult => ({
  ok: true,
  value: {
    livekit_url: 'wss://lk.example',
    identity: 'p7.view',
    room: roomName,
    token: viewerToken,
    publish: 'none',
    subscribe: true,
    expires_at: '2026-10-16T00:00:15.000Z',
  },
});
const viewerToken = 'viewer-token-secret-value';

const claim: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:00:00.000Z', audio: true } };

// held: each report waits for the test to answer it (answer below), as a
// slow conchd would.
// prepare sets up each room as it is made, before it is connected.
// microphone is the choice remembered from earlier in the tab, and
// processing the voice processing kept for each microphone.
function setup(
  sessions: VoiceSessionResult[] = [okSession()],
  reportAnswers: TransmitAnswer[] = [],
  failFirst = 0,
  held = false,
  prepare?: (room: StubRoom, index: number) => void,
  microphone?: Microphone | null,
  processing?: ProcessingStore,
  // Issue #660: whether the speakers may be chosen (they may not unless a
  // test says), and the output remembered from earlier in the tab.
  speakers?: { readonly selection: boolean; readonly output?: Output | null },
  // ADR-015: conchd's answers to camera claims, in order (a granted claim by
  // default), and the camera remembered from earlier in the tab.
  camera?: { readonly answers?: CameraClaimResult[]; readonly choice?: Camera | null; readonly holdClaims?: boolean },
  // Issue #936: conchd's answers to the viewer grant, in order.
  viewers: VoiceViewerResult[] = [],
  // Issue #1581: the desktop's screen companion, made with the order log.
  companion?: (order: string[]) => CompanionEnv,
  // Issue #3575: when the saved volumes are known; absent, nothing is waited for.
  volumesReady?: () => Promise<void>,
  // Issue #3879: conchd's word on the page's join; absent, it is not asked.
  standing?: () => Promise<VoiceJoinStanding>,
) {
  const clock = new FakeClock();
  const order: string[] = [];
  const rooms: StubRoom[] = [];
  const asked: string[] = [];
  // The join each session, question and claim named.
  const joins: VoiceSessionRequestV1[] = [];
  const questions: string[] = [];
  const claimedFrom: (string | undefined)[] = [];
  const reports: string[] = [];
  // The channel each report named (issue #728).
  const reportedIn: string[] = [];
  const log: string[] = [];
  const waiting: ((a: TransmitAnswer) => void)[] = [];
  // answer answers the oldest report still waiting.
  const answer = async (a: TransmitAnswer = 'ok') => {
    const next = waiting.shift();
    if (next === undefined) throw new Error('no report is waiting');
    log.push(`answered ${a}`);
    next(a);
    await settle();
  };
  // What the share asked conchd, in order, and the quality each claim named;
  // shareAnswers answers the claims in turn, then every claim is granted.
  const shares: string[] = [];
  const shareQualities: (ShareQuality | undefined)[] = [];
  const shareAnswers: ShareClaimResult[] = [];
  const trace: string[] = [];
  // What the camera asked of the rooms and of conchd, in order.
  const camLog: string[] = [];
  const cameraAnswers = camera?.answers ?? [];
  // With holdClaims, each claim waits for the test to answer it.
  const claimsWaiting: (() => void)[] = [];
  // What the page asked of the viewer route, in order, and the body it sent.
  const viewerLog: string[] = [];
  const online = new Set<() => void>();
  const client = new VoiceClient(
    {
      clock,
      mode: pushToTalk,
      whenOnline: (tryNow) => {
        online.add(tryNow);
        return () => {
          online.delete(tryNow);
        };
      },
      ...(volumesReady === undefined ? {} : { volumesReady }),
      createViewer: (channel) => {
        viewerLog.push(`POST ${channel} publish=none`);
        return Promise.resolve(viewers.shift() ?? okViewer());
      },
      removeViewer: (channel) => {
        viewerLog.push(`DELETE ${channel} publish=none`);
        return Promise.resolve();
      },
      trace: (line) => trace.push(line),
      random: () => 0.999999,
      ...(standing === undefined ? {} : {
        joinStanding: (_channel: string, join: string) => {
          questions.push(join);
          return standing();
        },
      }),
      createSession: (channel, join) => {
        asked.push(channel);
        joins.push(join);
        camLog.push(`session ${channel}`);
        return Promise.resolve(sessions.shift() ?? okSession());
      },
      report: (channel, state) => {
        reports.push(state);
        reportedIn.push(channel);
        log.push(`report ${state}`);
        if (held) {
          return new Promise((resolve) => {
            waiting.push(resolve);
          });
        }
        return Promise.resolve(reportAnswers.shift() ?? 'ok');
      },
      newRoom: () => {
        const room = new StubRoom();
        room.log = log;
        room.camLog = camLog;
        room.order = order;
        room.connectError = rooms.length < failFirst;
        prepare?.(room, rooms.length);
        rooms.push(room);
        return room;
      },
      claimShare: (channel, quality, _startedAt, join) => {
        claimedFrom.push(join);
        order.push(`claim ${channel}`);
        shares.push(`claim ${channel}`);
        shareQualities.push(quality);
        return Promise.resolve(shareAnswers.shift() ?? claim);
      },
      stopShare: (channel, startedAt) => {
        order.push(`release ${channel} ${startedAt}`);
        shares.push(`stop ${channel}`);
        return Promise.resolve();
      },
      claimCamera: (channel, startedAt, join) => {
        claimedFrom.push(join);
        camLog.push(startedAt === undefined ? `POST ${channel}` : `POST ${channel} ?started_at=${startedAt}`);
        const answer = cameraAnswers.shift() ?? cameraGranted;
        if (camera?.holdClaims !== true) return Promise.resolve(answer);
        return new Promise((resolve) => {
          claimsWaiting.push(() => { resolve(answer); });
        });
      },
      stopCamera: (channel, startedAt) => {
        camLog.push(`DELETE ${channel} ?started_at=${startedAt}`);
        return Promise.resolve();
      },
      ...(companion === undefined ? {} : { companion: companion(order) }),
      ...(camera?.choice === undefined ? {} : { camera: camera.choice }),
      ...(microphone === undefined ? {} : { microphone }),
      ...(processing === undefined ? {} : { processing }),
      ...(speakers === undefined ? {} : { outputSelection: speakers.selection, output: speakers.output ?? null }),
    },
    () => clock.now,
  );
  const emitOnline = () => {
    for (const listener of [...online]) listener();
  };
  return { client, clock, rooms, asked, joins, questions, claimedFrom, reports, reportedIn, shares, shareQualities, shareAnswers, log, answer, trace, camLog, claimsWaiting, viewerLog, order, emitOnline, onlineCount: () => online.size };
}

const cameraGranted: CameraClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:00:01.000Z' } };

async function joined(t = setup()) {
  t.client.join('general');
  await settle();
  return t;
}

describe('joining', () => {
  it('asks conchd for a session, connects with the grant that has no audience, and is connected only then', async () => {
    const t = setup();
    t.client.join('general');
    expect(t.client.snapshot().phase).toBe('connecting');
    await settle();
    expect(t.asked).toEqual(['general']);
    expect(t.rooms[0]?.connectArgs).toEqual({ url: 'wss://lk.example', token, roomName, publish: true });
    expect(t.client.snapshot().phase).toBe('connected');
  });

  it('never keeps the token or the room name in its state', async () => {
    const t = await joined();
    expect(JSON.stringify({ ...t.client.snapshot(), speaking: [...t.client.snapshot().speaking] })).not.toMatch(/secret/);
  });

  it('a listen-only grant takes no press', async () => {
    const t = await joined(setup([okSession(false)]));
    t.client.press();
    await settle();
    expect(t.client.snapshot().listenOnly).toBe(true);
    expect(t.rooms[0]?.sending).toEqual([]);
    expect(t.reports).toEqual([]);
  });

  it('a press before the connection is up does nothing', () => {
    const t = setup();
    t.client.join('general');
    t.client.press();
    expect(t.reports).toEqual([]);
  });
});

describe('talking', () => {
  // Issue #1041: the trace names each step of a press, in order, with the time
  // in ms, and carries nothing of the room.
  it('traces a press and its release, in order, without the room or the token', async () => {
    const t = await joined();
    t.client.press();
    await settle();
    t.client.release();
    t.clock.advance(defaultTail);
    await settle();
    expect(t.trace.map((l) => l.replace(/^\d+ /, ''))).toEqual([
      'gate open',
      'started reported',
      'track unmuted',
      'gate shut',
      'track muted',
      'stopped reported',
    ]);
    for (const line of t.trace) {
      expect(line).toMatch(/^\d+ [a-z ]+$/);
      expect(line).not.toContain(roomName);
      expect(line).not.toContain(token);
    }
  });

  // A trace that throws (here, the array it writes to is frozen) changes
  // nothing: the release still mutes the track and reports stopped.
  it('a trace that throws does not stop a release from muting and reporting', async () => {
    const t = await joined();
    Object.freeze(t.trace);
    t.client.press();
    await settle();
    t.client.release();
    t.clock.advance(defaultTail);
    await settle();
    expect(t.rooms[0]?.sending).toEqual([true, false]);
    expect(t.reports).toEqual(['started', 'stopped']);
  });

  it('a press opens the track and reports started; a release closes it after the tail and reports stopped', async () => {
    const t = await joined();
    t.client.press();
    await settle();
    expect(t.rooms[0]?.sending).toEqual([true]);
    expect(t.reports).toEqual(['started']);
    expect(t.client.snapshot().transmitting).toBe(true);
    t.client.release();
    t.clock.advance(defaultTail);
    await settle();
    expect(t.rooms[0]?.sending).toEqual([true, false]);
    expect(t.reports).toEqual(['started', 'stopped']);
  });

  // Issue #965: losing focus shuts at once, with no release delay, which can
  // be 2 s; and a press waiting for its answer never opens the track after.
  it('losing focus mutes at once, without the release delay, and reports stopped', async () => {
    const t = await joined();
    t.client.setReleaseDelay(2000);
    t.client.press();
    await settle();
    expect(t.rooms[0]?.sending).toEqual([true]);
    t.client.lost();
    expect(t.rooms[0]?.sending).toEqual([true, false]);
    expect(t.client.snapshot()).toMatchObject({ talking: false, transmitting: false });
    await settle();
    expect(t.reports).toEqual(['started', 'stopped']);
    t.clock.advance(2000);
    await settle();
    expect(t.rooms[0]?.sending).toEqual([true, false]);
  });

  it('losing focus while a press waits for its answer: the track is muted at once, and stays so', async () => {
    const t = await joined(setup([okSession()], [], 0, true));
    t.client.setReleaseDelay(2000);
    t.client.press();
    await settle();
    t.client.lost();
    t.clock.advance(100);
    await t.answer('ok');
    await settle();
    t.clock.advance(reportWait + 2000);
    await settle();
    expect(t.rooms[0]?.sending).toEqual([true, false]);
    expect(t.client.snapshot().transmitting).toBe(false);
    await t.answer('ok');
    expect(t.reports).toEqual(['started', 'stopped']);
  });

  it('losing focus leaves the open microphone open', async () => {
    const t = await joined();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    t.client.setMode('open');
    room.levelNow = 0.5;
    t.clock.advance(levelEvery);
    await settle();
    t.client.lost();
    t.clock.advance(levelEvery);
    await settle();
    expect(room.sending).toEqual([true]);
    expect(t.client.snapshot().transmitting).toBe(true);
  });

  it('muting shuts the gate and refuses a press; so does deafening, which also mutes what is heard', async () => {
    const t = await joined();
    t.client.press();
    t.client.setMuted(true);
    expect(t.client.snapshot().transmitting).toBe(false);
    t.client.press();
    expect(t.client.snapshot().transmitting).toBe(false);
    t.client.setMuted(false);
    t.client.setDeafened(true);
    t.client.press();
    expect(t.client.snapshot().transmitting).toBe(false);
    expect(t.rooms[0]?.deafened.at(-1)).toBe(true);
    t.client.setDeafened(false);
    t.client.press();
    expect(t.client.snapshot().talking).toBe(true);
  });

  it('the open microphone opens on speech and closes after the hang time', async () => {
    const t = await joined();
    t.client.setMode('open');
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.levelNow = 0.5;
    t.clock.advance(50);
    expect(t.client.snapshot().talking).toBe(true);
    room.levelNow = 0;
    t.clock.advance(50);
    t.clock.advance(400);
    expect(t.client.snapshot().transmitting).toBe(false);
    await settle();
    expect(t.reports).toEqual(['started', 'stopped']);
  });

  // The tap that reads the level could not be made (a browser refused the
  // audio context): the connection stays, the open microphone cannot hear, and
  // its gate stays shut however loud the room is; push to talk still sends.
  it('with no level meter the open microphone stays shut, and the state says so', async () => {
    const t = await joined();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.events?.onMeter(false);
    t.client.setMode('open');
    room.levelNow = 1;
    t.clock.advance(100);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', meter: false, talking: false, transmitting: false });
    await settle();
    expect(t.reports).toEqual([]);
    // The meter comes back (a later capture made a tap): the open microphone hears again.
    room.events?.onMeter(true);
    t.clock.advance(50);
    expect(t.client.snapshot()).toMatchObject({ meter: true, talking: true });
  });

  // The gate is fed its level by the meter alone: once the meter goes, an
  // open microphone that was talking would stay open with nothing to close it.
  it('an open microphone that is talking shuts when the meter goes', async () => {
    const t = await joined();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    t.client.setMode('open');
    room.levelNow = 1;
    t.clock.advance(100);
    await settle();
    expect(t.client.snapshot().talking).toBe(true);
    expect(t.reports).toEqual(['started']);
    room.events?.onMeter(false);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ meter: false, talking: false });
    expect(t.reports).toEqual(['started', 'stopped']);
  });

  it('the browser\'s error name, when it gave one, is kept in the diagnostics ring', async () => {
    forget();
    const t = await joined();
    t.rooms[0]?.events?.onMeter(false, 'NotSupportedError');
    expect(recent().filter((e) => e.kind === 'device_error').map((e) => e.name)).toEqual(['NotSupportedError']);
    forget();
  });

  it('the meter is back after a leave, and after a rejoin', async () => {
    const t = await joined();
    t.rooms[0]?.events?.onMeter(false);
    expect(t.client.snapshot().meter).toBe(false);
    await t.client.leave();
    expect(t.client.snapshot().meter).toBe(true);
    t.client.join('general');
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', meter: true });
  });

  // A drop and its retry: the note about the room that went is not shown
  // while the next one connects.
  it('a drop clears the meter note for the retry, and the new room says its own', async () => {
    const t = await joined();
    t.rooms[0]?.events?.onMeter(false);
    t.rooms[0]?.events?.onDisconnected('lost');
    expect(t.client.snapshot()).toMatchObject({ phase: 'unavailable', meter: true });
    t.clock.advance(1000);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', meter: true });
    t.rooms[1]?.events?.onMeter(false);
    expect(t.client.snapshot().meter).toBe(false);
  });

  // iOS Safari plays nothing until a tap: the room says so, and the tap is the
  // client's startAudio, which calls the room at once.
  describe('playback held back until a tap', () => {
    it('is false when the room says so, and true again when it starts', async () => {
      const t = await joined();
      expect(t.client.snapshot().playback).toBe(true);
      t.rooms[0]?.events?.onPlayback(false);
      expect(t.client.snapshot().playback).toBe(false);
      t.rooms[0]?.events?.onPlayback(true);
      expect(t.client.snapshot().playback).toBe(true);
    });

    it('the tap calls the room\'s startAudio in the same call, before anything settles', async () => {
      const t = await joined();
      t.rooms[0]?.events?.onPlayback(false);
      t.client.startAudio();
      expect(t.rooms[0]?.startAudioCalls).toBe(1);
      await settle();
      // Success is the room's event, not the call's: nothing cleared it yet.
      expect(t.client.snapshot().playback).toBe(false);
      t.rooms[0]?.events?.onPlayback(true);
      expect(t.client.snapshot().playback).toBe(true);
    });

    it('a refusal keeps it, and records the error\'s name', async () => {
      forget();
      const t = await joined();
      t.rooms[0]?.events?.onPlayback(false);
      const refusal = new Error('not allowed');
      refusal.name = 'NotAllowedError';
      if (t.rooms[0] !== undefined) t.rooms[0].startAudioFailure = refusal;
      t.client.startAudio();
      await settle();
      expect(t.client.snapshot().playback).toBe(false);
      expect(recent().filter((e) => e.kind === 'device_error').map((e) => e.name)).toEqual(['NotAllowedError']);
      forget();
    });

    it('does nothing with no room', () => {
      const t = setup();
      expect(() => { t.client.startAudio(); }).not.toThrow();
    });

    it('is back to true after a leave, and after a rejoin', async () => {
      const t = await joined();
      t.rooms[0]?.events?.onPlayback(false);
      await t.client.leave();
      expect(t.client.snapshot().playback).toBe(true);
      t.client.join('general');
      await settle();
      expect(t.client.snapshot()).toMatchObject({ phase: 'connected', playback: true });
    });

    it('a drop clears it for the retry, and the new room says its own', async () => {
      const t = await joined();
      t.rooms[0]?.events?.onPlayback(false);
      t.rooms[0]?.events?.onDisconnected('lost');
      expect(t.client.snapshot()).toMatchObject({ phase: 'unavailable', playback: true });
      t.clock.advance(1000);
      await settle();
      t.rooms[1]?.events?.onPlayback(false);
      expect(t.client.snapshot().playback).toBe(false);
    });

    it('an event from a room that was let go is ignored', async () => {
      const t = await joined();
      t.rooms[0]?.events?.onDisconnected('lost');
      t.rooms[0]?.events?.onPlayback(false);
      expect(t.client.snapshot().playback).toBe(true);
    });
  });

  it('with no level meter push to talk still transmits', async () => {
    const t = await joined();
    t.rooms[0]?.events?.onMeter(false);
    t.client.press();
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', meter: false, talking: true });
    expect(t.rooms[0]?.sending).toEqual([true]);
    expect(t.reports).toEqual(['started']);
  });

  it('shows who is speaking', async () => {
    const t = await joined();
    t.rooms[0]?.events?.onSpeakers([3, 9], false);
    expect([...t.client.snapshot().speaking]).toEqual([3, 9]);
  });

  it('restores the SDK speaker when presence confirms a live microphone beside a mute report', async () => {
    const t = await joined();
    const frame = (transmitting: boolean): VoicePresenceV2 => ({
      ...presenceWith(null),
      rooms: [{ participants: [{ principal_id: 3, can_publish: true, transmitting, muted: true, joined_at: '2026-10-18T00:00:00Z' }] }],
    });
    t.rooms[0]?.events?.onSpeakers([3, 9], false);
    t.client.presence(frame(false), voicePresenceV2Schema);
    expect([...t.client.snapshot().speaking]).toEqual([9]);
    t.client.presence(frame(true), voicePresenceV2Schema);
    expect([...t.client.snapshot().speaking]).toEqual([3, 9]);
  });

  it('never lists you as speaking unless you are sending (UI-talk-1)', async () => {
    const t = await joined();
    // Not transmitting: LiveKit's local level says you speak; others stay.
    t.rooms[0]?.events?.onSpeakers([3], true);
    expect([...t.client.snapshot().speaking]).toEqual([3]);
    t.client.press();
    await settle();
    expect(t.client.snapshot().transmitting).toBe(true);
    t.rooms[0]?.events?.onSpeakers([3], true);
    expect([...t.client.snapshot().speaking]).toEqual([3, 7]);
    // Mute while still in the set: gone at once, and a late update stays clean.
    t.client.setMuted(true);
    expect([...t.client.snapshot().speaking]).toEqual([3]);
    t.rooms[0]?.events?.onSpeakers([3], true);
    expect([...t.client.snapshot().speaking]).toEqual([3]);
    t.client.setMuted(false);
    expect([...t.client.snapshot().speaking]).toEqual([3]);
    // Deafen and release clear it too.
    t.client.press();
    await settle();
    t.rooms[0]?.events?.onSpeakers([3], true);
    expect([...t.client.snapshot().speaking]).toEqual([3, 7]);
    t.client.setDeafened(true);
    expect([...t.client.snapshot().speaking]).toEqual([3]);
    t.client.setDeafened(false);
    t.client.release();
    t.clock.advance(5000);
    await settle();
    t.client.press();
    await settle();
    t.rooms[0]?.events?.onSpeakers([], true);
    t.client.release();
    t.clock.advance(5000);
    await settle();
    expect([...t.client.snapshot().speaking]).toEqual([]);
  });

  it('counts another client of the same person as speaking (a remote p7.view or companion)', async () => {
    const t = await joined();
    // Remote participants mapping to p7 arrive as 7 with the local one silent.
    t.rooms[0]?.events?.onSpeakers([7], false);
    expect([...t.client.snapshot().speaking]).toEqual([7]);
    // Not transmitting and the local participant also reported: still the remote 7.
    t.rooms[0]?.events?.onSpeakers([3, 7], true);
    expect([...t.client.snapshot().speaking]).toEqual([3, 7]);
    // Muting clears only the local participant: the remote 7 stays.
    t.client.setMuted(true);
    expect([...t.client.snapshot().speaking]).toEqual([3, 7]);
    t.client.setDeafened(true);
    expect([...t.client.snapshot().speaking]).toEqual([3, 7]);
  });

  it('keeps a speaker update that came just before the unmute landed', async () => {
    const t = await joined();
    t.rooms[0]?.events?.onSpeakers([], true);
    expect([...t.client.snapshot().speaking]).toEqual([]);
    t.client.press();
    await settle();
    // No further update: transmitting began and the earlier flag is applied.
    expect(t.client.snapshot().transmitting).toBe(true);
    expect([...t.client.snapshot().speaking]).toEqual([7]);
  });

  it('a reconnect forgets the speakers the room reported before it', async () => {
    const t = await joined();
    // Your own level while the gate is shut, and someone else, before the drop.
    t.rooms[0]?.events?.onSpeakers([3], true);
    expect([...t.client.snapshot().speaking]).toEqual([3]);
    t.rooms[0]?.events?.onReconnecting();
    expect([...t.client.snapshot().speaking]).toEqual([]);
    t.rooms[0]?.events?.onReconnected();
    await settle();
    t.client.press();
    await settle();
    expect(t.client.snapshot().transmitting).toBe(true);
    // No fresh update yet: nobody is shown speaking from the old room.
    expect([...t.client.snapshot().speaking]).toEqual([]);
  });

  it('a room that failed to connect does not lend its speakers to the retry', async () => {
    const t = setup([okSession(), okSession()], [], 0, false, (room, index) => {
      if (index !== 0) return;
      room.connect = (_u, _t, _n, _p, events) => {
        room.events = events;
        events.onSpeakers([3], true);
        return Promise.reject(new Error('unreachable'));
      };
    });
    t.client.join('general');
    await settle();
    // Cleared as soon as the join fails, through the backoff,
    expect([...t.client.snapshot().speaking]).toEqual([]);
    t.clock.advance(5000);
    await settle();
    expect(t.client.snapshot().phase).toBe('connected');
    // after the retry connects,
    expect([...t.client.snapshot().speaking]).toEqual([]);
    // and on the first press.
    t.client.press();
    await settle();
    expect(t.client.snapshot().transmitting).toBe(true);
    expect([...t.client.snapshot().speaking]).toEqual([]);
  });

  it('audio does not depend on a report that never answers: the track is open throughout', async () => {
    const t = await joined(setup([okSession()], [], 0, true));
    t.client.press();
    await settle();
    expect(t.rooms[0]?.sending).toEqual([true]);
    t.clock.advance(reportWait * 3);
    await settle();
    expect(t.rooms[0]?.sending).toEqual([true]);
    expect(t.client.snapshot().transmitting).toBe(true);
  });
});

// Issue #970 (before it, #495): a press opens the track at once and reports
// `started` in parallel; a release still mutes the track before it is reported.
describe('the order of the track and the reports', () => {
  it('a press opens the track at once and reports in parallel: before conchd has answered, however slow', async () => {
    const t = await joined(setup([okSession()], [], 0, true));
    t.client.press();
    await settle();
    expect(t.client.snapshot().talking).toBe(true);
    // Open with the report unanswered, and nothing is waited for.
    expect(t.rooms[0]?.sending).toEqual([true]);
    expect(t.client.snapshot().transmitting).toBe(true);
    expect(t.log).toEqual(['report started', 'unmute']);
    t.clock.advance(reportWait - 100);
    await settle();
    await t.answer('ok');
    expect(t.rooms[0]?.sending).toEqual([true]);
    expect(t.log).toEqual(['report started', 'unmute', 'answered ok']);
  });

  it('a release mutes the track, and reports stopped only once it is muted', async () => {
    const t = await joined(setup([okSession()], [], 0, true));
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    t.client.press();
    await settle();
    await t.answer('ok');
    room.holdMute = true;
    t.client.release();
    t.clock.advance(defaultTail);
    await settle();
    expect(t.reports).toEqual(['started']);
    room.heldMute?.();
    await settle();
    expect(t.reports).toEqual(['started', 'stopped']);
    await t.answer('ok');
    expect(t.log).toEqual(['report started', 'unmute', 'answered ok', 'mute', 'muted', 'report stopped', 'answered ok']);
  });

  it('a press released while its report waits: the track opens and mutes, and both reports go in order', async () => {
    const t = await joined(setup([okSession()], [], 0, true));
    t.client.press();
    await settle();
    t.client.release();
    t.clock.advance(defaultTail);
    t.client.press();
    t.clock.advance(50);
    t.client.release();
    t.clock.advance(defaultTail);
    await settle();
    await t.answer('ok');
    await t.answer('ok');
    await t.answer('ok');
    await t.answer('ok');
    expect(t.rooms[0]?.sending).toEqual([true, false, false]);
    expect(t.reports).toEqual(['started', 'stopped', 'started', 'stopped']);
  });

  it('a rate-limited report still opens the track: the limit is shown, and audio does not depend on it', async () => {
    const t = await joined(setup([okSession()], [], 0, true));
    t.client.press();
    await settle();
    await t.answer('rate_limited');
    expect(t.rooms[0]?.sending).toEqual([true]);
    expect(t.client.snapshot().reportNote).toBe('rate_limited');
  });

  it('a report answered voice_no_session drops the connection, which mutes the track', async () => {
    const t = await joined(setup([okSession(), okSession()], [], 0, true));
    t.client.press();
    await settle();
    await t.answer('no_session');
    await settle();
    expect(t.asked).toHaveLength(2);
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.rooms[0]?.sending).toEqual([true, false]);
    expect(t.rooms[1]?.sending).toEqual([]);
  });

  it('a Leave while a press waits mutes, sends both reports in order, and does not come back', async () => {
    const t = await joined(setup([okSession(), okSession()], [], 0, true));
    t.client.press();
    await settle();
    const leaving = t.client.leave();
    await settle();
    await t.answer('ok');
    await t.answer('ok');
    await leaving;
    expect(t.rooms[0]?.sending).toEqual([true, false]);
    expect(t.reports).toEqual(['started', 'stopped']);
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.client.snapshot().phase).toBe('idle');
    t.clock.advance(60_000);
    await settle();
    expect(t.asked).toHaveLength(1);
  });

  it('a drop while a press waits abandons it: nothing opens or is reported on the next connection', async () => {
    const t = await joined(setup([okSession(), okSession()], [], 0, true));
    t.client.press();
    await settle();
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    expect(t.client.snapshot().phase).toBe('connected');
    t.clock.advance(reportWait);
    await settle();
    expect(t.rooms[0]?.sending).toEqual([true, false]);
    expect(t.rooms[1]?.sending).toEqual([]);
    expect(t.reports).toEqual(['started']);
  });
});

// Issue #965: what the page says is what is sent, the release delay is the
// person's, and the open microphone hears an onset sooner.
describe('what is sent, and when', () => {
  it('says transmitting only once the track is unmuted: not while the unmute is under way', async () => {
    const t = await joined(setup([okSession()], [], 0, true));
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.holdUnmute = true;
    t.client.press();
    await settle();
    t.clock.advance(300);
    await settle();
    // The key is down and the gate open, but nothing is sent yet.
    expect(t.client.snapshot()).toMatchObject({ talking: true, transmitting: false });
    room.heldUnmute?.();
    await settle();
    expect(t.rooms[0]?.sending).toEqual([true]);
    expect(t.client.snapshot()).toMatchObject({ talking: true, transmitting: true });
    // The gate shuts and the mute goes at once: so does the indicator.
    t.client.release();
    t.clock.advance(defaultTail);
    expect(t.rooms[0]?.sending).toEqual([true, false]);
    expect(t.client.snapshot()).toMatchObject({ talking: false, transmitting: false });
  });

  it('a press released while its unmute is under way is never said to transmit', async () => {
    const t = await joined(setup([okSession()], [], 0, true));
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.holdUnmute = true;
    const said: boolean[] = [];
    t.client.subscribe(() => {
      said.push(t.client.snapshot().transmitting);
    });
    t.client.press();
    await settle();
    t.client.release();
    t.clock.advance(defaultTail);
    await settle();
    room.heldUnmute?.();
    await settle();
    await t.answer('ok');
    await t.answer('ok');
    expect(said).not.toContain(true);
  });

  it('a report that never answers: transmitting at once, the track having opened without it', async () => {
    const t = await joined(setup([okSession()], [], 0, true));
    t.client.press();
    await settle();
    expect(t.rooms[0]?.sending).toEqual([true]);
    expect(t.client.snapshot().transmitting).toBe(true);
  });

  it('an unmute that lands after reportWait is still said, once it lands', async () => {
    const t = await joined();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.holdUnmute = true;
    t.client.press();
    await settle();
    t.clock.advance(reportWait + 500);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ talking: true, transmitting: false });
    room.heldUnmute?.();
    await settle();
    expect(t.client.snapshot()).toMatchObject({ talking: true, transmitting: true });
  });

  it.each([
    ['a release', (t: Awaited<ReturnType<typeof joined>>) => {
      t.client.release();
      t.clock.advance(defaultTail);
    }],
    ['a mute', (t: Awaited<ReturnType<typeof joined>>) => {
      t.client.setMuted(true);
    }],
    ['a loss of focus', (t: Awaited<ReturnType<typeof joined>>) => {
      t.client.lost();
    }],
    ['a drop', (t: Awaited<ReturnType<typeof joined>>) => {
      t.rooms[0]?.events?.onDisconnected('room_deleted');
    }],
  ])('a late unmute after %s is never said to transmit', async (_what, end) => {
    const t = await joined(setup([okSession(), okSession()]));
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.holdUnmute = true;
    const said: boolean[] = [];
    t.client.subscribe(() => {
      said.push(t.client.snapshot().transmitting);
    });
    t.client.press();
    await settle();
    t.clock.advance(reportWait + 500);
    await settle();
    end(t);
    await settle();
    room.heldUnmute?.();
    await settle();
    expect(said).not.toContain(true);
    expect(t.client.snapshot().transmitting).toBe(false);
  });

  it('a drop after the unmute ends transmitting with the connection', async () => {
    const t = await joined(setup([okSession(), okSession()]));
    t.client.press();
    await settle();
    expect(t.client.snapshot().transmitting).toBe(true);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    expect(t.client.snapshot()).toMatchObject({ talking: false, transmitting: false });
  });

  it('the release delay is the default until set; set, it holds from the next release, between 0 and 2 s', async () => {
    const t = await joined();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    expect(t.client.snapshot().releaseDelay).toBe(defaultTail);
    t.client.setReleaseDelay(600);
    expect(t.client.snapshot().releaseDelay).toBe(600);
    t.client.press();
    await settle();
    t.client.release();
    t.clock.advance(599);
    expect(room.sending).toEqual([true]);
    t.clock.advance(1);
    expect(room.sending).toEqual([true, false]);
    await settle();
    expect(t.reports).toEqual(['started', 'stopped']);
    for (const [asked, kept] of [[-5, 0], [5000, 2000], [Number.NaN, defaultTail], [123.4, 123]] as const) {
      t.client.setReleaseDelay(asked);
      expect(t.client.snapshot().releaseDelay).toBe(kept);
    }
  });

  it('a release delay handed in at the start holds from the first release', async () => {
    const clock = new FakeClock();
    const rooms: StubRoom[] = [];
    const client = new VoiceClient({
      clock,
      mode: pushToTalk,
      random: () => 0.5,
      createSession: () => Promise.resolve(okSession()),
      report: () => Promise.resolve('ok'),
      newRoom: () => {
        const r = new StubRoom();
        rooms.push(r);
        return r;
      },
      claimShare: () => Promise.resolve(claim),
      stopShare: () => Promise.resolve(),
      gate: { tail: 40 },
    });
    expect(client.snapshot().releaseDelay).toBe(40);
    client.join('general');
    await settle();
    client.press();
    await settle();
    client.release();
    clock.advance(40);
    expect(rooms[0]?.sending).toEqual([true, false]);
  });

  it('the open microphone opens within one 10 ms read of an onset', async () => {
    const t = await joined();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    t.client.setMode('open');
    // The level is read every 10 ms from the connection; the onset lands
    // just after a read, and is heard by the next. Until issue #965 it was
    // read every 50 ms, and this onset waited 49 ms.
    t.clock.advance(1);
    room.levelNow = 0.5;
    t.clock.advance(9);
    await settle();
    expect(room.sending).toEqual([true]);
    expect(t.reports).toEqual(['started']);
  });

  it('the meter is told at most every meterEvery ms, however often the level is read', async () => {
    const t = await joined();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    let renders = 0;
    t.client.subscribe(() => {
      renders++;
    });
    for (let ms = 0; ms < 1000; ms += levelEvery) {
      room.levelNow = (ms / levelEvery) % 2 === 0 ? 0.3 : 0.6;
      t.clock.advance(levelEvery);
    }
    expect(renders).toBeLessThanOrEqual(1000 / meterEvery);
    expect(t.client.snapshot().level).toBeGreaterThan(0);
  });
});

describe('disconnects', () => {
  it('a deleted room or a removed participant asks conchd again at once', async () => {
    for (const cause of ['room_deleted', 'participant_removed'] as const) {
      const t = await joined();
      t.rooms[0]?.events?.onDisconnected(cause);
      await settle();
      expect(t.asked).toEqual(['general', 'general']);
      expect(t.rooms[0]?.closed).toBe(true);
      expect(t.client.snapshot().phase).toBe('connected');
    }
  });

  // Issue #1409: conchd's presence socket says a moderator removed this
  // person from voice only. The client stops with why, asks for no session,
  // and joins again only when told to.
  it('removed from voice stops with the reason, does not ask conchd again, and joins again on request', async () => {
    const t = await joined();
    t.client.removed('You were removed from voice');
    await settle();
    expect(t.client.snapshot().phase).toBe('stopped');
    expect(t.client.snapshot().why).toBe('You were removed from voice');
    expect(t.rooms[0]?.closed).toBe(true);
    // The room's own disconnect for the removal, arriving after, changes nothing.
    t.rooms[0]?.events?.onDisconnected('participant_removed');
    t.clock.advance(60_000);
    await settle();
    expect(t.asked).toEqual(['general']);
    expect(t.client.snapshot().phase).toBe('stopped');
    t.client.join('general');
    await settle();
    expect(t.asked).toEqual(['general', 'general']);
    expect(t.client.snapshot().phase).toBe('connected');
    expect(t.client.snapshot().why).toBeNull();
  });

  it('removed out of voice is nothing: idle and stopped stay as they are', async () => {
    const t = setup();
    t.client.removed('You were removed from voice');
    expect(t.client.snapshot().phase).toBe('idle');
    expect(t.client.snapshot().why).toBeNull();
    const u = await joined();
    u.rooms[0]?.events?.onDisconnected('duplicate_identity');
    await settle();
    u.client.removed('You were removed from voice');
    expect(u.client.snapshot().why).toBe('You joined voice on another device.');
  });

  it('a duplicate identity stops, saying the person joined on another device', async () => {
    const t = await joined();
    t.rooms[0]?.events?.onDisconnected('duplicate_identity');
    await settle();
    expect(t.client.snapshot().phase).toBe('stopped');
    expect(t.client.snapshot().why).toBe('You joined voice on another device.');
    t.clock.advance(60_000);
    await settle();
    expect(t.asked).toHaveLength(1);
  });

  it('a refused session stops with the reason', async () => {
    const t = setup([{ ok: false, failure: 'invalid', status: 404 }]);
    t.client.join('general');
    await settle();
    expect(t.client.snapshot().phase).toBe('stopped');
    expect(t.client.snapshot().why).toMatch(/not a member/);
  });

  it('a lost connection retries with backoff, asking conchd each time', async () => {
    const t = await joined();
    t.rooms[0]?.events?.onDisconnected('lost');
    expect(t.client.snapshot().phase).toBe('unavailable');
    expect(t.onlineCount()).toBe(1);
    t.clock.advance(999);
    await settle();
    expect(t.asked).toHaveLength(1);
    t.clock.advance(1);
    await settle();
    expect(t.asked).toHaveLength(2);
    expect(t.client.snapshot().phase).toBe('connected');
    expect(t.onlineCount()).toBe(0);
  });

  it('an online event during the retry wait joins at once and once only', async () => {
    const t = setup([okSession(), okSession()], [], 1);
    t.client.join('general');
    await settle();
    expect(t.client.snapshot().phase).toBe('unavailable');
    expect(t.asked).toHaveLength(1);
    expect(t.onlineCount()).toBe(1);
    t.emitOnline();
    expect(t.asked).toHaveLength(2);
    expect(t.client.snapshot().phase).toBe('connecting');
    expect(t.onlineCount()).toBe(0);
    t.emitOnline();
    expect(t.asked).toHaveLength(2);
    await settle();
    expect(t.client.snapshot().phase).toBe('connected');
    expect(t.rooms).toHaveLength(2);
  });

  it('an online event starts the waits over, for a network that carries nothing yet', async () => {
    const t = setup(Array.from({ length: 7 }, () => okSession()), [], 6);
    t.client.join('general');
    await settle();
    for (const wait of [1000, 2000, 4000]) {
      t.clock.advance(wait);
      await settle();
    }
    expect(t.asked).toHaveLength(4);
    t.emitOnline();
    await settle();
    expect(t.asked).toHaveLength(5);
    t.clock.advance(999);
    await settle();
    expect(t.asked).toHaveLength(5);
    t.clock.advance(1);
    await settle();
    expect(t.asked).toHaveLength(6);
  });

  it('an online event after Leave during the retry wait does nothing', async () => {
    const t = setup([okSession(), okSession()], [], 1);
    t.client.join('general');
    await settle();
    expect(t.onlineCount()).toBe(1);
    const leaving = t.client.leave();
    expect(t.onlineCount()).toBe(0);
    t.emitOnline();
    expect(t.asked).toHaveLength(1);
    await leaving;
    expect(t.client.snapshot().phase).toBe('idle');
    t.clock.advance(60_000);
    await settle();
    expect(t.asked).toHaveLength(1);
  });

  it('an online event while connected, reconnecting, refused or stopped does nothing', async () => {
    const t = await joined();
    expect(t.onlineCount()).toBe(0);
    t.emitOnline();
    expect(t.asked).toHaveLength(1);
    t.rooms[0]?.events?.onReconnecting();
    expect(t.onlineCount()).toBe(0);
    t.emitOnline();
    expect(t.asked).toHaveLength(1);
    t.rooms[0]?.events?.onReconnected();
    t.rooms[0]?.events?.onDisconnected('duplicate_identity');
    expect(t.client.snapshot().phase).toBe('stopped');
    t.emitOnline();
    expect(t.asked).toHaveLength(1);
    const refused = setup([{ ok: false, failure: 'invalid', status: 404 }]);
    refused.client.join('general');
    await settle();
    expect(refused.onlineCount()).toBe(0);
    refused.emitOnline();
    expect(refused.asked).toHaveLength(1);
  });

  it('an unreachable LiveKit is unavailable, and retried with a fresh session', async () => {
    const t = setup([okSession(), okSession()], [], 1);
    t.client.join('general');
    await settle();
    expect(t.client.snapshot().phase).toBe('unavailable');
    expect(t.rooms[0]?.closed).toBe(true);
    t.clock.advance(1000);
    await settle();
    expect(t.asked).toHaveLength(2);
    expect(t.client.snapshot().phase).toBe('connected');
  });

  it('the SDK may reconnect for 20 s, then the client goes back to conchd', async () => {
    const t = await joined();
    t.rooms[0]?.events?.onReconnecting();
    expect(t.client.snapshot().phase).toBe('reconnecting');
    t.client.press();
    expect(t.client.snapshot().transmitting).toBe(false);
    t.clock.advance(reconnectLimit - 1);
    await settle();
    expect(t.asked).toHaveLength(1);
    t.clock.advance(1);
    await settle();
    expect(t.asked).toHaveLength(2);
    expect(t.rooms[0]?.closed).toBe(true);
  });

  it('a second Reconnecting does not leave a timer behind that drops a connection that has recovered', async () => {
    const t = await joined();
    t.rooms[0]?.events?.onReconnecting();
    t.clock.advance(15_000);
    t.rooms[0]?.events?.onReconnecting();
    t.clock.advance(2000);
    t.rooms[0]?.events?.onReconnected();
    t.clock.advance(reconnectLimit);
    await settle();
    expect(t.asked).toHaveLength(1);
    expect(t.client.snapshot().phase).toBe('connected');
  });

  it("a Reconnecting reported by a room that then failed to connect does not stop the next attempt's give-up", async () => {
    const t = setup([okSession(), okSession(), okSession()], [], 0, false, (room, index) => {
      if (index !== 0) return;
      room.connect = (_u, _t, _n, _p, events) => {
        room.events = events;
        events.onReconnecting();
        return Promise.reject(new Error('unreachable'));
      };
    });
    t.client.join('general');
    await settle();
    expect(t.client.snapshot().phase).toBe('unavailable');
    // The retry, well before the failed room's own give-up would have fired.
    t.clock.advance(5000);
    await settle();
    expect(t.asked).toHaveLength(2);
    expect(t.client.snapshot().phase).toBe('connected');
    t.rooms[1]?.events?.onReconnecting();
    t.clock.advance(reconnectLimit - 1);
    await settle();
    expect(t.asked).toHaveLength(2);
    t.clock.advance(1);
    await settle();
    expect(t.asked).toHaveLength(3);
  });

  it('a reconnect inside the limit keeps the connection', async () => {
    const t = await joined();
    t.rooms[0]?.events?.onReconnecting();
    t.clock.advance(5000);
    t.rooms[0]?.events?.onReconnected();
    t.clock.advance(60_000);
    await settle();
    expect(t.asked).toHaveLength(1);
    expect(t.client.snapshot().phase).toBe('connected');
  });

  it('a report answered voice_no_session goes back to conchd', async () => {
    const t = setup([okSession(), okSession()], ['no_session']);
    await joined(t);
    t.client.press();
    await settle();
    await settle();
    expect(t.asked).toHaveLength(2);
  });

  it('a report given up on drops the connection', async () => {
    const t = setup([okSession(), okSession()], ['failed', 'failed', 'failed']);
    await joined(t);
    t.client.press();
    await settle();
    t.clock.advance(250);
    await settle();
    t.clock.advance(750);
    await settle();
    expect(t.asked).toHaveLength(2);
    expect(t.rooms[0]?.closed).toBe(true);
  });
});

// Issue #586: a microphone the browser refuses, or that is not there, stops
// with the reason by name; nothing tries again until the person does.
const deviceError = (name: string): Error => new DOMException('device detail that is not shown', name);

describe('a refused or missing microphone', () => {
  it.each<[string, Phase, RegExp]>([
    ['NotAllowedError', 'stopped', /Your browser blocked the microphone/],
    ['SecurityError', 'stopped', /Your browser blocked the microphone/],
    ['NotFoundError', 'stopped', /No microphone was found/],
    ['OverconstrainedError', 'stopped', /No microphone was found/],
    ['NotReadableError', 'stopped', /in use by another program/],
    ['AbortError', 'unavailable', /trying again/],
    ['Error', 'unavailable', /trying again/],
  ])('%s on Join voice -> %s', async (name, phase, why) => {
    const t = setup([okSession(), okSession()], [], 0, false, (room, i) => {
      if (i === 0) room.connectFailure = deviceError(name);
    });
    t.client.join('general');
    await settle();
    expect(t.client.snapshot().phase).toBe(phase);
    expect(t.client.snapshot().why).toMatch(why);
    expect(t.rooms[0]?.closed).toBe(true);
    if (phase === 'stopped') {
      // No retry timer is set: nothing asks conchd again by itself.
      expect(t.clock.pending).toBe(0);
      t.clock.advance(60_000);
      await settle();
      expect(t.asked).toHaveLength(1);
    } else {
      expect(t.clock.pending).toBe(1);
      t.clock.advance(1000);
      await settle();
      expect(t.asked).toHaveLength(2);
      expect(t.client.snapshot().phase).toBe('connected');
    }
  });

  // The SDK joins the room before it asks for the microphone, so the room
  // closed after the refusal says it disconnected: that is not a loss to
  // retry.
  it('a room that joined before the microphone was refused stays stopped when it is closed', async () => {
    const t = setup([okSession(), okSession()], [], 0, false, (room) => {
      room.connectFailure = deviceError('NotAllowedError');
      room.disconnectOnClose = true;
    });
    t.client.join('general');
    await settle();
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.client.snapshot().phase).toBe('stopped');
    expect(t.clock.pending).toBe(0);
    t.clock.advance(60_000);
    await settle();
    expect(t.asked).toHaveLength(1);
  });

  it('the reason names nothing of the device, the room or the token', async () => {
    for (const name of ['NotAllowedError', 'NotFoundError', 'NotReadableError']) {
      const t = setup([okSession()], [], 0, false, (room) => {
        room.connectFailure = deviceError(name);
      });
      t.client.join('general');
      await settle();
      expect(t.client.snapshot().why).not.toMatch(/device detail|secret|general/);
    }
  });

  it('after a blocked microphone, Watch only connects without it', async () => {
    const t = setup([okSession(), okSession()], [], 0, false, (room, i) => {
      if (i === 0) room.connectFailure = deviceError('NotAllowedError');
    });
    t.client.join('general');
    await settle();
    expect(t.client.snapshot().phase).toBe('stopped');
    t.client.join('general', { watchOnly: true });
    await settle();
    expect(t.rooms[1]?.connectArgs?.publish).toBe(false);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', watchOnly: true, why: null });
  });

  it('a refused Use microphone keeps the connection and watch only, and says why by name', async () => {
    const t = setup([okSession()], [], 0, false, (room) => {
      room.microphoneFailure = deviceError('NotAllowedError');
    });
    t.client.join('general', { watchOnly: true });
    await settle();
    await t.client.useMicrophone();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', watchOnly: true });
    expect(t.client.snapshot().why).toMatch(/Your browser blocked the microphone/);
    // Already watching only: not told to watch only.
    expect(t.client.snapshot().why).not.toMatch(/Watch only/);
    expect(t.rooms[0]?.closed).toBe(false);
    t.client.press();
    await settle();
    expect(t.reports).toEqual([]);
  });

  it('a Use microphone that fails for another reason says so plainly', async () => {
    const t = setup([okSession()], [], 0, false, (room) => {
      room.microphoneFailure = new Error('something else');
    });
    t.client.join('general', { watchOnly: true });
    await settle();
    await t.client.useMicrophone();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', watchOnly: true, why: 'The microphone could not be used' });
  });
});

describe('leaving', () => {
  it('shuts the gate, sends the last report, and disconnects', async () => {
    const t = await joined();
    t.client.press();
    await settle();
    await t.client.leave();
    expect(t.reports).toEqual(['started', 'stopped']);
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.client.snapshot().phase).toBe('idle');
  });

  // Issue #2681: the page knows which connection it left, so the roster can
  // drop that one listing, and no other device's, while presence lags.
  const listed = (joinedAt: string): VoicePresenceV2 => ({
    schema: 'conch.voice_presence.v2',
    channel_id: 1,
    configured: true,
    available: true,
    rooms: [{ participants: [7, 8].map((id) => ({ principal_id: id, can_publish: true, transmitting: false, joined_at: joinedAt })) }],
  });
  const at = '2026-10-16T00:00:00.400Z';
  const second = Math.floor(Date.parse(at) / 1000);
  async function listedRoom() {
    const t = await joined();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.joinedSecond = second;
    t.client.presence(listed(at), null);
    return { t, room };
  }

  it('names the listing of the connection it left, to the millisecond, and forgets it on the next join', async () => {
    const { t } = await listedRoom();
    expect(t.client.snapshot().departed).toBeNull();
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: { channel: 1, joinedAt: at }, besideOnLeave: false });
    t.client.join('general');
    expect(t.client.snapshot()).toMatchObject({ departed: null, besideOnLeave: false });
  });

  // The document that first lists the person can come while the page is
  // still connecting (LiveKit has answered, the microphone is not yet
  // published), and presence says nothing more until something changes: the
  // listing is read from it when the join becomes connected.
  it('names the listing presence gave while it was still connecting', async () => {
    const held: { release?: () => void } = {};
    const t = setup([okSession()], [], 0, false, (room) => {
      room.joinedSecond = second;
      const connect = room.connect;
      room.connect = (...args) => {
        void connect(...args);
        return new Promise<void>((resolve) => {
          held.release = resolve;
        });
      };
    });
    t.client.join('general');
    await settle();
    expect(t.client.snapshot().phase).toBe('connecting');
    t.client.presence(listed(at), null);
    if (held.release === undefined) throw new Error('the room was not connecting');
    held.release();
    await settle();
    expect(t.client.snapshot().phase).toBe('connected');
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: { channel: 1, joinedAt: at } });
  });

  // Codex's review of the fix above: the document read while connecting is
  // used only on the connection it was read on, after LiveKit answered it.
  // Rooms of these tests all join in the same second as the listing, so only
  // the connection tells them apart.
  function heldRooms(held: number[]) {
    const release = new Map<number, () => void>();
    const t = setup([okSession(), okSession(), okSession()], [], 0, false, (room, index) => {
      room.joinedSecond = second;
      if (!held.includes(index)) return;
      const connect = room.connect;
      room.connect = (...args) => {
        void connect(...args);
        return new Promise<void>((resolve) => {
          release.set(index, resolve);
        });
      };
    });
    const go = async (index: number) => {
      const r = release.get(index);
      if (r === undefined) throw new Error(`room ${String(index)} was not connecting`);
      r();
      await settle();
    };
    return { t, go };
  }
  const later = '2026-10-16T00:00:00.900Z';

  it('names none after a renewal from the document read on the room before it, and names the next one', async () => {
    const { t, go } = heldRooms([1]);
    t.client.join('general');
    await settle();
    t.client.presence(listed(at), null);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    expect(t.client.snapshot().phase).toBe('connecting');
    await go(1);
    expect(t.client.snapshot().phase).toBe('connected');
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null });

    const again = heldRooms([1]);
    again.t.client.join('general');
    await settle();
    again.t.client.presence(listed(at), null);
    again.t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    // Presence still shows the renewed room's listing, then the new one's.
    again.t.client.presence(listed(at), null);
    await again.go(1);
    again.t.client.presence(listed(later), null);
    await again.t.client.leave();
    expect(again.t.client.snapshot()).toMatchObject({ phase: 'idle', departed: { channel: 1, joinedAt: later } });
  });

  it('names none when the room reconnected while the microphone was being set up', async () => {
    const { t, go } = heldRooms([0]);
    t.client.join('general');
    await settle();
    t.client.presence(listed(at), null);
    t.rooms[0]?.events?.onReconnecting();
    t.rooms[0]?.events?.onReconnected();
    await go(0);
    expect(t.client.snapshot().phase).toBe('connected');
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null });
  });

  it('names none from the roster replayed at a quick rejoin, or from the left listing presence still shows', async () => {
    const { t } = heldRooms([]);
    t.client.join('general');
    await settle();
    t.client.presence(listed(at), null);
    await t.client.leave();
    expect(t.client.snapshot().departed).toMatchObject({ joinedAt: at });
    // The page hands the client its last roster as it joins (useVoice), before
    // LiveKit has answered; the server shows the old listing a pass longer.
    t.client.join('general');
    t.client.presence(listed(at), null);
    await settle();
    expect(t.client.snapshot().phase).toBe('connected');
    t.client.presence(listed(at), null);
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null });
  });

  it('reads the room as the leave is asked for, not after a reconnect during its drain', async () => {
    const { t, room } = await listedRoom();
    room.remotes.add('p7.view');
    const leaving = t.client.leave();
    room.events?.onReconnecting();
    room.remotes.clear();
    await leaving;
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null, besideOnLeave: true });
  });

  it.each(['p7', 'p7.view'])('names none, and says another device stays, when the room holds %s beside it', async (identity) => {
    const { t, room } = await listedRoom();
    room.remotes.add(identity);
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null, besideOnLeave: true });
  });

  it('is not put off by the companion beside it, which presence never shows as the person', async () => {
    const { t, room } = await listedRoom();
    room.remotes.add('p7.screen');
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ departed: { channel: 1, joinedAt: at }, besideOnLeave: false });
  });

  it('names none when presence never listed this connection, or listed an earlier one (a reconnect)', async () => {
    const t = await joined();
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null });
    const again = await listedRoom();
    again.room.joinedSecond = second + 3;
    await again.t.client.leave();
    expect(again.t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null });
  });

  // The review's case: Talk and Watch only joined in the same second, and a
  // full reconnect empties this room's list of other connections. Nothing
  // cached before it, or read during it, is named as departed.
  it('names none when it leaves during a reconnect, even with presence read then', async () => {
    const { t, room } = await listedRoom();
    room.remotes.add('p7');
    room.events?.onReconnecting();
    room.remotes.clear();
    t.client.presence(listed(at), null);
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null });
  });

  it('forgets the listing at a reconnect until presence lists this connection again', async () => {
    const { t, room } = await listedRoom();
    room.events?.onReconnecting();
    room.events?.onReconnected();
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null });
    const again = await listedRoom();
    again.room.events?.onReconnecting();
    again.room.events?.onReconnected();
    again.t.client.presence(listed(at), null);
    await again.t.client.leave();
    expect(again.t.client.snapshot()).toMatchObject({ phase: 'idle', departed: { channel: 1, joinedAt: at } });
  });

  // Issue #2762: LiveKit gives the page its join to the millisecond too, and
  // conchd's joined_at is that same time. Each listing below is from the
  // second this page joined in, so only the millisecond tells them apart.
  const ms = Date.parse(at);
  it.each([
    { what: 'its own connection', first: at, joined: ms, left: at },
    { what: 'a tab this page displaced', first: at, joined: ms + 500, left: later },
    { what: 'a connection newer than its own', first: later, joined: ms, left: null },
  ])('names its own join, not a listing of the same second, when presence lists $what', async ({ first, joined: own, left }) => {
    const t = setup([okSession()], [], 0, false, (room) => {
      room.joinedSecond = second;
      room.joinedMs = own;
    });
    t.client.join('general');
    await settle();
    // The page's first frame after LiveKit has answered.
    t.client.presence(listed(first), null);
    await t.client.leave();
    expect(t.client.snapshot().departed).toEqual(left === null ? null : { channel: 1, joinedAt: left, leftAt: expect.any(Number) as number });
  });

  it('names the new join after a full reconnect in the same second, when presence still lists the old one', async () => {
    const { t, room } = await listedRoom();
    room.joinedMs = ms;
    t.client.presence(listed(at), null);
    room.events?.onReconnecting();
    // The restart gives the page another participant, in the same second.
    room.joinedMs = Date.parse(later);
    room.events?.onReconnected();
    t.client.presence(listed(at), null);
    await t.client.leave();
    expect(t.client.snapshot().departed).toMatchObject({ channel: 1, joinedAt: later });
  });

  it('names the new join after a rejoin in the same second, when presence still lists the connection it left', async () => {
    const t = setup([okSession(), okSession()], [], 0, false, (room, index) => {
      room.joinedSecond = second;
      room.joinedMs = index === 0 ? ms : Date.parse(later);
    });
    for (const own of [at, later]) {
      t.client.join('general');
      expect(t.client.snapshot().departed).toBeNull();
      await settle();
      t.client.presence(listed(at), null);
      await t.client.leave();
      expect(t.client.snapshot().departed).toMatchObject({ channel: 1, joinedAt: own });
    }
  });

  it.each([
    { what: 'the room is renewed, as when the server restarts', channel: 1, move: (t: ReturnType<typeof setup>) => { t.rooms[0]?.events?.onDisconnected('room_deleted'); return Promise.resolve(); } },
    { what: 'the page moves to another channel', channel: 2, move: async (t: ReturnType<typeof setup>) => { await t.client.leave(); t.client.join('other'); } },
  ])('names the connection it is in when $what within the second', async ({ channel, move }) => {
    const t = setup([okSession(), okSession()], [], 0, false, (room, index) => {
      room.joinedSecond = second;
      room.joinedMs = index === 0 ? ms : Date.parse(later);
    });
    t.client.join('general');
    await settle();
    t.client.presence(listed(at), null);
    await move(t);
    await settle();
    expect(t.rooms).toHaveLength(2);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', departed: null });
    t.client.presence({ ...listed(later), channel_id: channel }, null);
    await t.client.leave();
    expect(t.client.snapshot().departed).toMatchObject({ channel, joinedAt: later });
  });

  it.each(['p7', 'p7.view'])('still names none by the millisecond when the room holds %s beside it', async (identity) => {
    const { t, room } = await listedRoom();
    room.joinedMs = ms;
    t.client.presence(listed(at), null);
    room.remotes.add(identity);
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null, besideOnLeave: true });
  });

  it('names none for a connection LiveKit had not answered', async () => {
    const { t, room } = await listedRoom();
    room.joinedSecond = undefined;
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null });
  });
});

// Issue #444: the share, watching and watch only, through the client.
const presenceWith = (sharing: number | null): VoicePresenceV2 => ({
  schema: 'conch.voice_presence.v2',
  channel_id: 1,
  configured: true,
  available: true,
  rooms: [
    {
      participants: [7, 8].map((id) => ({
        principal_id: id,
        can_publish: true,
        transmitting: false,
        joined_at: '2026-10-16T00:00:00.000Z',
        ...(id === sharing ? { sharing: true, share_started_at: '2026-10-16T00:00:00.000Z' } : {}),
      })),
    },
  ],
});
// Somebody else alone is in the room.
const without = (doc: VoicePresenceV2): VoicePresenceV2 => ({ ...doc, rooms: doc.rooms.map((r) => ({ ...r, participants: r.participants.filter((p) => p.principal_id !== 7) })) });
// A conchd that cannot reach LiveKit shows nobody.
const unreachable: VoicePresenceV2 = { ...presenceWith(null), available: false, rooms: [] };

it.each((['browser', 'desktop'] as const).flatMap((platform) => ([
  { platform, resolution: '480p', fallback: '720p' },
  { platform, resolution: '1440p', fallback: '1080p' },
] as const)))('keeps a saved $resolution choice across v2 and v3 on $platform', async ({ platform, resolution, fallback }) => {
  const quality: ShareQuality = { resolution, frameRate: 60 };
  // An older server's nearest at the same rate. The desktop offers 720p60
  // too (#2591), so both platforms keep the rate.
  const legacyQuality: ShareQuality = { resolution: fallback, frameRate: 60 };
  const claimShare = vi.fn(() => Promise.resolve(claim));
  const keepShareQuality = vi.fn<(quality: ShareQuality) => void>();
  const client = new VoiceClient({
    clock: new FakeClock(),
    random: () => 0.5,
    createSession: () => Promise.resolve(okSession()),
    report: () => Promise.resolve('ok'),
    newRoom: () => new StubRoom(),
    claimShare,
    stopShare: () => Promise.resolve(),
    shareQuality: quality,
    keepShareQuality,
    ...(platform === 'desktop' ? { companion: nativeCompanion([], []).env } : {}),
  });
  const v2 = presenceWith(null);
  const v3 = { ...v2, schema: 'conch.voice_presence.v3' as const };
  expect(client.snapshot().shareQuality).toEqual(legacyQuality);
  client.presence(v3, v3.schema);
  expect(client.snapshot().shareQuality).toEqual(quality);
  client.presence(v2, v2.schema);
  expect(client.snapshot().shareQuality).toEqual(legacyQuality);
  client.presence(v3, v3.schema);
  expect(client.snapshot().shareQuality).toEqual(quality);
  client.presence(v2, v2.schema);

  if (platform === 'desktop') client.startCompanionShare('general');
  else {
    client.join('general');
    await settle();
    client.startShare();
  }
  await settle();
  expect(claimShare).toHaveBeenCalledTimes(2);
  // Claimed from the page's join (issue #3879), which the companion has none of.
  const from: unknown = platform === 'desktop' ? undefined : expect.stringMatching(joinIds);
  expect(claimShare).toHaveBeenNthCalledWith(1, 'general', legacyQuality, undefined, from);
  expect(claimShare).toHaveBeenNthCalledWith(2, 'general', legacyQuality, undefined, from);
  client.presence({ ...presenceWith(7), schema: voicePresenceV3Schema }, voicePresenceV3Schema);
  expect(client.snapshot()).toMatchObject({ share: { kind: 'sharing' }, shareQualityV3: true, shareQuality: legacyQuality });
  client.stopShare();
  await settle();
  expect(client.snapshot()).toMatchObject({ share: { kind: 'idle' }, shareQualityV3: true, shareQuality: quality });
  expect(keepShareQuality).not.toHaveBeenCalled();

  const chosen = { resolution: '480p', frameRate: 15 } as const;
  await client.setShareQuality(chosen);
  expect(keepShareQuality).toHaveBeenCalledExactlyOnceWith(chosen);
  await client.leave();
  client.dispose();
});

describe('watch only', () => {
  it('connects without publishing the microphone, takes no press, and publishes it when asked', async () => {
    const t = setup();
    t.client.join('general', { watchOnly: true });
    await settle();
    expect(t.rooms[0]?.connectArgs?.publish).toBe(false);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', watchOnly: true });
    t.client.press();
    await settle();
    expect(t.reports).toEqual([]);
    expect(t.rooms[0]?.calls).toEqual([]);
    await t.client.useMicrophone();
    expect(t.rooms[0]?.calls).toEqual(['microphone']);
    expect(t.client.snapshot().watchOnly).toBe(false);
    t.client.press();
    await settle();
    expect(t.reports).toEqual(['started']);
  });

  it('stays watch only across a reconnect through conchd', async () => {
    const t = setup([okSession(), okSession()]);
    t.client.join('general', { watchOnly: true });
    await settle();
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    expect(t.rooms[1]?.connectArgs?.publish).toBe(false);
  });
});

describe('sharing through the client', () => {
  it.each(['claiming', 'picking', 'resuming'] as const)('claims v2 quality next after a v2 socket frame arrives while %s', async (phase) => {
    const t = await joined();
    const quality = { resolution: '1440p', frameRate: 60 } as const;
    const v2 = presenceWith(null);
    t.client.presence({ ...v2, schema: voicePresenceV3Schema }, voicePresenceV3Schema);
    await t.client.setShareQuality(quality);

    let closePicker: (() => void) | undefined;
    if (phase === 'claiming') {
      t.shareAnswers.push({ ok: false, failure: 'invalid', status: 409, code: 'voice_share_full' });
    } else if (phase === 'picking') {
      const room = t.rooms[0];
      if (room === undefined) throw new Error('no room');
      vi.spyOn(room, 'pickScreen').mockImplementationOnce(() => new Promise((_resolve, reject) => {
        closePicker = () => { reject(new Error('picker closed')); };
      }));
    }
    t.client.startShare();
    if (phase !== 'claiming') await settle();
    if (phase === 'resuming') {
      t.client.presence({ ...renewedPresence(true), schema: voicePresenceV3Schema }, voicePresenceV3Schema);
    }
    expect(t.client.snapshot().share.kind).toBe(phase);
    t.client.presence(v2, v2.schema);
    expect(t.client.snapshot()).toMatchObject({ share: { kind: phase }, shareQualityV3: false, shareQuality: quality });

    closePicker?.();
    if (phase === 'resuming') t.client.stopShare();
    await settle();
    expect(t.client.snapshot().share.kind).toBe('idle');

    t.client.startShare();
    await settle();
    const fallback = { resolution: '1080p', frameRate: 60 };
    const earlier = phase === 'resuming' ? [quality, quality] : [quality];
    expect(t.shareQualities).toEqual([...earlier, fallback, fallback]);
    await t.client.leave();
  });

  it('keeps v3 and the claimed quality through 1008 follow-up reads', async () => {
    const t = await joined();
    const quality = { resolution: '1440p', frameRate: 60 } as const;
    const v2 = presenceWith(7);
    const v3 = { ...v2, schema: 'conch.voice_presence.v3' as const };
    t.client.presence(v3, v3.schema);
    await t.client.setShareQuality(quality);
    t.client.startShare();
    await settle();
    t.client.presence(v3, v3.schema);
    expect(t.client.snapshot()).toMatchObject({ share: { kind: 'sharing' }, shareQualityV3: true, shareQuality: quality });

    // The one-off read after a 1008 close uses v2, which labels 1440p "source".
    const v2Read = {
      ...v2,
      rooms: v2.rooms.map((room) => ({
        ...room,
        participants: room.participants.map((p) => p.sharing === true
          ? { ...p, share_quality: { resolution: 'source' as const, frame_rate: 60 } }
          : p),
      })),
    };
    t.client.presence(v2Read, null);
    expect(t.client.snapshot()).toMatchObject({ share: { kind: 'sharing' }, shareQualityV3: true, shareQuality: quality });

    t.client.presence(presenceWith(null), null);
    expect(t.client.snapshot()).toMatchObject({ share: { kind: 'stopping' }, shareQualityV3: true, shareQuality: quality });
    await settle();
    expect(t.client.snapshot()).toMatchObject({ share: { kind: 'idle', ended: 'server' }, shareQualityV3: true, shareQuality: quality });
    await t.client.leave();
  });

  it('claims, picks, claims again and publishes on the connected room; leaving stops it and tells conchd', async () => {
    const t = await joined();
    t.client.startShare();
    await settle();
    expect(t.shares).toEqual(['claim general', 'claim general']);
    expect(t.rooms[0]?.calls).toEqual(['pick', 'publish']);
    expect(t.client.snapshot().share).toEqual({ kind: 'sharing', audio: true });
    await t.client.leave();
    expect(t.shares).toEqual(['claim general', 'claim general', 'stop general']);
    expect(t.rooms[0]?.calls).toEqual(['pick', 'publish', 'stop']);
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'left' });
  });

  it('a refused live change leaves its note, and the next change that applies clears it', async () => {
    const t = await joined();
    t.client.startShare();
    await settle();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    const kept = room.setShareQuality;
    room.setShareQuality = () => Promise.reject(new Error('the capture refused'));
    await t.client.setShareQuality({ resolution: 'source', frameRate: 60 });
    expect(t.client.snapshot().why).toBe(shareQualityRefusedNote);
    room.setShareQuality = kept;
    await t.client.setShareQuality({ resolution: '1080p', frameRate: 30 });
    expect(t.client.snapshot().why).toBeNull();
  });

  it('a quality change while live republishes the encodings, then re-POSTs; over the rate bound the sharer is told and it is sent again', async () => {
    const t = await joined();
    t.client.startShare();
    await settle();
    const changed: ShareQuality = { resolution: '720p', frameRate: 15 };
    t.shareAnswers.push({ ok: false, failure: 'invalid', status: 429, code: 'rate_limited', retryAfter: 1 });
    await t.client.setShareQuality(changed);
    expect(t.rooms[0]?.qualities.at(-1)).toEqual(changed);
    expect(t.shares).toEqual(['claim general', 'claim general', 'claim general']);
    expect(t.shareQualities.at(-1)).toEqual(changed);
    expect(t.client.snapshot().why).toBe(qualityLaterNote);
    expect(t.client.snapshot().shareQuality).toEqual(changed);
    t.clock.advance(1000);
    await settle();
    expect(t.shares).toEqual(['claim general', 'claim general', 'claim general', 'claim general']);
    expect(t.shareQualities.at(-1)).toEqual(changed);
    expect(t.client.snapshot().share).toEqual({ kind: 'sharing', audio: true });
  });

  it('a share does not outlive its connection: a reconnect through conchd ends it and tells conchd', async () => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    t.client.startShare();
    await settle();
    // Removed from the room, which goes on: not a renewal (issue #516).
    t.rooms[0]?.events?.onDisconnected('participant_removed');
    await settle();
    expect(t.shares).toEqual(['claim general', 'claim general', 'stop general']);
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'lost' });
  });

  it('an SDK reconnect claims the share again', async () => {
    const t = await joined();
    t.client.startShare();
    await settle();
    t.rooms[0]?.events?.onReconnecting();
    t.rooms[0]?.events?.onReconnected();
    await settle();
    expect(t.shares).toEqual(['claim general', 'claim general', 'claim general']);
    expect(t.client.snapshot().share.kind).toBe('sharing');
  });

  // Issue #3825: the stop is said while the SDK reconnects, and the line comes
  // back after it.
  it('an operator\'s stop during an SDK reconnect is said as that, and nothing is claimed again', async () => {
    const t = await joined();
    t.client.startShare();
    await settle();
    t.client.presence(presenceWith(7), voicePresenceV2Schema);
    t.rooms[0]?.events?.onReconnecting();
    t.clock.advance(4_000);
    t.client.presence({ ...presenceWith(null), share_ended: { reason: 'operator', started_at: '2026-10-16T00:00:00.000Z', ended_at: '2026-10-16T00:01:00.000Z' } }, voicePresenceV2Schema);
    await settle();
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'operator' });
    t.rooms[0]?.events?.onReconnected();
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', share: { kind: 'idle', ended: 'operator' } });
    expect(t.shares).toEqual(['claim general', 'claim general']);
  });

  it('presence that no longer shows this person sharing is the server ending it', async () => {
    const t = await joined();
    t.client.startShare();
    await settle();
    t.client.presence(presenceWith(7), voicePresenceV2Schema);
    t.client.presence(presenceWith(null), voicePresenceV2Schema);
    await settle();
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'server' });
    // Not asked to stop: by now the room's share may be someone else's.
    expect(t.shares).toEqual(['claim general', 'claim general']);
  });

  // Issue #3857: it shows nobody then, which is no word about the share.
  it('presence from a conchd that does not reach LiveKit leaves the share, and a Leave still ends it', async () => {
    const t = await joined();
    t.client.startShare();
    await settle();
    t.client.presence(presenceWith(7), voicePresenceV2Schema);
    t.client.presence(unreachable, voicePresenceV2Schema);
    await settle();
    expect(t.client.snapshot().share.kind).toBe('sharing');
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', share: { kind: 'idle', ended: 'left' } });
    expect(t.shares).toEqual(['claim general', 'claim general', 'stop general']);
  });

  // Issue #3876: a full reconnect takes this person's connection out of the room
  // for a moment.
  it.each([
    ['says nothing', {}, null],
    ['says an operator stopped the share', { share_ended: { reason: 'operator', started_at: '2026-10-16T00:00:00.000Z', ended_at: '2026-10-16T00:01:00.000Z' } } as const, 'operator'],
  ])('presence without this person, which %s, in a full reconnect', async (_what, words, ended) => {
    const t = await joined();
    t.client.startShare();
    await settle();
    t.client.presence(presenceWith(7), voicePresenceV2Schema);
    t.rooms[0]?.events?.onReconnecting();
    t.client.presence({ ...without(presenceWith(null)), ...words }, voicePresenceV2Schema);
    await settle();
    expect(t.client.snapshot().share).toMatchObject(ended === null ? { kind: 'sharing' } : { kind: 'idle', ended });
    // Back in the room without the share, it has ended.
    t.rooms[0]?.events?.onReconnected();
    t.client.presence(presenceWith(null), voicePresenceV2Schema);
    await settle();
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: ended ?? 'server' });
  });

  it('a connection that goes while conchd does not reach LiveKit ends the share as lost', async () => {
    const t = await joined();
    t.client.startShare();
    await settle();
    t.client.presence(presenceWith(7), voicePresenceV2Schema);
    t.client.presence(unreachable, voicePresenceV2Schema);
    t.rooms[0]?.events?.onDisconnected('lost');
    await settle();
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'lost' });
  });

  it('the room ending the published share is the browser or the server, by cause', async () => {
    const t = await joined();
    t.client.startShare();
    await settle();
    t.rooms[0]?.events?.onScreenEnded('browser');
    await settle();
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'browser' });
    expect(t.shares).toEqual(['claim general', 'claim general', 'stop general']);
  });

  it("does not ask conchd to stop a share presence shows as someone else's", async () => {
    const t = await joined();
    t.client.startShare();
    await settle();
    t.client.presence(presenceWith(7), voicePresenceV2Schema);
    // The server ended this share and principal 8 claimed the room's.
    t.client.presence(presenceWith(8), voicePresenceV2Schema);
    await settle();
    await t.client.leave();
    expect(t.shares).toEqual(['claim general', 'claim general']);
  });

  it('is not offered before the connection is up', () => {
    const t = setup();
    t.client.join('general');
    t.client.startShare();
    expect(t.shares).toEqual([]);
  });
});

// Issue #3825: what the page says of a line known to be down. The gate is not
// touched by it.
describe('a line known to be down', () => {
  const down = (t: ReturnType<typeof setup>) => t.client.snapshot().lineDown;

  it('is said once the browser has no answer from LiveKit, long before the SDK reconnects, and taken back', async () => {
    const t = await joined();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.pathNow = 'up';
    t.clock.advance(lineEvery);
    expect(down(t)).toBe(false);
    room.pathNow = 'down';
    t.clock.advance(lineEvery);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', lineDown: true });
    room.pathNow = 'up';
    t.clock.advance(lineEvery);
    expect(down(t)).toBe(false);
  });

  it('is not said of a reconnect that takes a second or two', async () => {
    const t = await joined();
    const seen: boolean[] = [];
    t.client.subscribe(() => { seen.push(down(t)); });
    t.rooms[0]?.events?.onReconnecting();
    t.clock.advance(2_000);
    t.rooms[0]?.events?.onReconnected();
    t.clock.advance(5_000);
    expect(seen).not.toContain(true);
    t.rooms[0]?.events?.onReconnecting();
    t.clock.advance(3_000);
    expect(down(t)).toBe(true);
  });

  it('leaves push-to-talk, mute and deafen as they were', async () => {
    const t = await joined();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.pathNow = 'down';
    t.clock.advance(lineEvery);
    t.client.press();
    await settle();
    expect(t.client.snapshot()).toMatchObject({ lineDown: true, talking: true, transmitting: true });
    expect(room.sending.at(-1)).toBe(true);
    t.client.setMuted(true);
    await settle();
    expect(room.sending.at(-1)).toBe(false);
    expect(t.client.snapshot()).toMatchObject({ muted: true, transmitting: false });
    t.client.setDeafened(true);
    expect(room.deafened.at(-1)).toBe(true);
  });

  it('ends with the connection, and with leaving', async () => {
    for (const end of ['leave', 'lost'] as const) {
      const t = await joined(setup([okSession(), okSession()]));
      const room = t.rooms[0];
      if (room === undefined) throw new Error('no room');
      room.pathNow = 'down';
      t.clock.advance(lineEvery);
      expect(down(t)).toBe(true);
      if (end === 'leave') await t.client.leave();
      else room.events?.onDisconnected('lost');
      await settle();
      expect(down(t), end).toBe(false);
      t.clock.advance(lineEvery * 3);
      expect(down(t), end).toBe(false);
    }
  });
});

// Issue #516: the room renewed under a share.
const renewedPresence = (endedFor7 = false): VoicePresenceV2 => ({
  ...presenceWith(null),
  // Everyone left the old room; nobody is in the new one yet.
  rooms: [{ participants: [] }],
  ...(endedFor7 ? { share_ended: { reason: 'rotated' as const, started_at: '2026-10-16T00:00:00.000Z', ended_at: '2026-10-16T00:01:00.000Z' } } : {}),
});

describe('a share across a renewed room', () => {
  it('is resumed on the new connection: claimed again and the same capture published, with no picker', async () => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    t.client.startShare();
    await settle();
    t.client.presence(presenceWith(7), voicePresenceV2Schema);
    t.client.presence(renewedPresence(true), voicePresenceV2Schema);
    expect(t.client.snapshot().share).toEqual({ kind: 'resuming' });
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    expect(t.rooms[0]?.calls).toEqual(['pick', 'publish', 'keep']);
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.rooms[1]?.calls).toEqual(['adopt', 'publish']);
    expect(t.shares).toEqual(['claim general', 'claim general', 'claim general']);
    expect(t.client.snapshot().share).toEqual({ kind: 'sharing', audio: true, resumed: true });
  });

  // Issue #2921: conchd retired the claim before it deleted the room.
  it.each([
    ['Stop sharing', (t: ReturnType<typeof setup>) => { t.client.stopShare(); }, 'self'],
    ['leaving voice', (t: ReturnType<typeof setup>) => { void t.client.leave(); }, 'left'],
  ] as const)('%s after the room was deleted releases nothing, unless presence still shows that share', async (_name, end, ended) => {
    for (const [shown, released] of [[false, []], [true, ['stop general']]] as const) {
      const t = setup([okSession(), okSession()]);
      await joined(t);
      t.client.startShare();
      await settle();
      t.client.presence(presenceWith(7), voicePresenceV2Schema);
      t.rooms[0]?.events?.onDisconnected('room_deleted');
      await settle();
      expect(t.client.snapshot().share).toEqual({ kind: 'resuming' });
      if (shown) t.client.presence(presenceWith(7), voicePresenceV2Schema);
      end(t);
      await settle();
      expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended });
      expect(t.shares, String(shown)).toEqual(['claim general', 'claim general', ...released]);
    }
  });

  it.each(['lost', 'server_shutdown', 'participant_removed'] as const)('a connection ended as %s does not say the claim is over: it is released', async (cause) => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    t.client.startShare();
    await settle();
    t.client.presence(presenceWith(7), voicePresenceV2Schema);
    t.rooms[0]?.events?.onDisconnected(cause);
    await settle();
    expect(t.shares).toEqual(['claim general', 'claim general', 'stop general']);
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'lost' });
  });

  it('a sharer who was the one removed gets no session: nothing is claimed again and the capture stops', async () => {
    const t = setup([okSession(), { ok: false, failure: 'unauthorized' }]);
    await joined(t);
    t.client.startShare();
    await settle();
    t.client.presence(presenceWith(7), voicePresenceV2Schema);
    t.client.presence(renewedPresence(true), voicePresenceV2Schema);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    expect(t.client.snapshot().phase).toBe('stopped');
    expect(t.rooms).toHaveLength(1);
    expect(t.rooms[0]?.calls).toEqual(['pick', 'publish', 'keep', 'stop kept']);
    expect(t.shares).toEqual(['claim general', 'claim general']);
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'rotated' });
  });

  it("a page watching it keeps watching while the same person's share comes back", async () => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    t.client.presence(presenceWith(8), voicePresenceV2Schema);
    t.client.watchStream(8, true);
    t.client.presence(renewedPresence(), voicePresenceV2Schema);
    expect(t.client.snapshot().watched.has(8)).toBe(true);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    // In the new room, before the share is back.
    t.client.presence(presenceWith(null), voicePresenceV2Schema);
    expect(t.client.snapshot().watched.has(8)).toBe(true);
    expect(t.rooms[1]?.watching).toEqual([true]);
    t.client.presence(presenceWith(8), voicePresenceV2Schema);
    expect(t.client.snapshot().watched.has(8)).toBe(true);
    // Back for good: a share that ends now has ended.
    t.clock.advance(resumeLimit);
    expect(t.client.snapshot().watched.has(8)).toBe(true);
    t.client.presence(presenceWith(null), voicePresenceV2Schema);
    expect(t.client.snapshot().watched.has(8)).toBe(false);
  });

  // Issue #3825: LiveKit restarted, or conchd could not reach it for a while.
  // Everyone is gone from presence, no room was deleted, and the share that
  // ended with it does not come back by itself.
  it.each([
    ['this page kept its connection', null],
    ['this page lost its connection', 'lost'],
  ] as const)('lets go as soon as this person is listed again without the share, where no room was renewed: %s', async (_what, cause) => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    t.client.presence(presenceWith(8), voicePresenceV2Schema);
    t.client.watchStream(8, true);
    t.client.presence(unreachable, voicePresenceV2Schema);
    // LiveKit is back, and nobody in it yet: still no renewal.
    t.client.presence(renewedPresence(), voicePresenceV2Schema);
    expect(t.client.snapshot().watched.has(8)).toBe(true);
    if (cause !== null) {
      t.rooms[0]?.events?.onDisconnected(cause);
      await settle();
    }
    t.client.presence(presenceWith(null), voicePresenceV2Schema);
    expect(t.client.snapshot().watched.has(8)).toBe(false);
  });

  // Issue #3857: a watched stream may go on while conchd cannot reach LiveKit.
  describe('while conchd does not reach LiveKit', () => {
    async function watched(first: VoicePresenceV2 = presenceWith(8)) {
      const t = setup([okSession(), okSession()]);
      await joined(t);
      t.client.presence(first, voicePresenceV2Schema);
      t.client.watchStream(8, true);
      return { ...t, watches: () => t.client.snapshot().watched.has(8) };
    }
    const unlisted: VoicePresenceV2 = { ...presenceWith(8), rooms: presenceWith(8).rooms.map((r) => ({ participants: r.participants.filter((p) => p.principal_id === 8) })) };

    it.each([['listed', presenceWith(8)], ['not listed yet', unlisted]] as const)('the watch goes on as long as it takes, this person %s', async (_what, first) => {
      const t = await watched(first);
      t.client.presence(unreachable, voicePresenceV2Schema);
      t.clock.advance(3 * resumeLimit);
      expect(t.watches()).toBe(true);
      t.client.presence(presenceWith(8), voicePresenceV2Schema);
      t.clock.advance(3 * resumeLimit);
      expect(t.watches()).toBe(true);
    });

    it('the next document that reaches LiveKit ends it, if the stream is gone', async () => {
      const t = await watched();
      t.client.presence(unreachable, voicePresenceV2Schema);
      t.client.presence(presenceWith(null), voicePresenceV2Schema);
      expect(t.watches()).toBe(false);
    });

    it('a wait under way stands still, and starts again with the next document', async () => {
      const t = await watched();
      t.client.presence(renewedPresence(), voicePresenceV2Schema);
      t.clock.advance(resumeLimit - 1);
      t.client.presence(unreachable, voicePresenceV2Schema);
      t.clock.advance(3 * resumeLimit);
      expect(t.watches()).toBe(true);
      t.client.presence(renewedPresence(), voicePresenceV2Schema);
      t.clock.advance(resumeLimit - 1);
      expect(t.watches()).toBe(true);
      t.clock.advance(1);
      expect(t.watches()).toBe(false);
    });

    it('the wait runs while this page\'s own connection is not up either, and stands still once it is', async () => {
      const t = await watched();
      t.client.presence(unreachable, voicePresenceV2Schema);
      t.rooms[0]?.events?.onReconnecting();
      t.clock.advance(5_000);
      t.rooms[0]?.events?.onReconnected();
      t.clock.advance(3 * resumeLimit);
      expect(t.watches()).toBe(true);
      // The line down, before the SDK says so.
      const dead = await watched();
      dead.client.presence(unreachable, voicePresenceV2Schema);
      const room = dead.rooms[0];
      if (room === undefined) throw new Error('no room');
      room.pathNow = 'down';
      dead.clock.advance(lineEvery + resumeLimit);
      expect(dead.watches()).toBe(false);
      // Gone for good: the page is connecting, and nothing tells it more.
      const gone = await watched();
      gone.client.presence(unreachable, voicePresenceV2Schema);
      gone.rooms[0]?.events?.onReconnecting();
      gone.clock.advance(resumeLimit);
      expect(gone.watches()).toBe(false);
    });
  });

  // The renewal seen in presence, this page's own end said otherwise: the
  // sharer resumes as after any renewal. In the first seconds too, before
  // presence has listed this person (issue #1930).
  it.each([
    ['listed', presenceWith(8)],
    ['not listed yet', { ...presenceWith(8), rooms: presenceWith(8).rooms.map((r) => ({ participants: r.participants.filter((p) => p.principal_id === 8) })) }],
  ] as const)('keeps watching through a renewal that ends this page\'s connection as lost: %s', async (_what, first) => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    t.client.presence(first, voicePresenceV2Schema);
    t.client.watchStream(8, true);
    t.client.presence(renewedPresence(), voicePresenceV2Schema);
    t.rooms[0]?.events?.onDisconnected('lost');
    await settle();
    t.client.presence(presenceWith(null), voicePresenceV2Schema);
    expect(t.client.snapshot().watched.has(8)).toBe(true);
    t.client.presence(presenceWith(8), voicePresenceV2Schema);
    t.clock.advance(resumeLimit);
    expect(t.client.snapshot().watched.has(8)).toBe(true);
  });

  it('lets go if the share does not come back in time, but not when someone else starts beside it', async () => {
    const late = setup([okSession(), okSession()]);
    await joined(late);
    late.client.presence(presenceWith(8), voicePresenceV2Schema);
    late.client.watchStream(8, true);
    late.client.presence(renewedPresence(), voicePresenceV2Schema);
    late.clock.advance(resumeLimit - 1);
    expect(late.client.snapshot().watched.has(8)).toBe(true);
    late.clock.advance(1);
    expect(late.client.snapshot().watched.has(8)).toBe(false);

    const other = setup([okSession(), okSession()]);
    await joined(other);
    other.client.presence(presenceWith(8), voicePresenceV2Schema);
    other.client.watchStream(8, true);
    // The room deleted before presence said anything.
    other.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    other.client.presence({
      ...presenceWith(null),
      rooms: [{ participants: [{ principal_id: 9, can_publish: true, transmitting: false, joined_at: '2026-10-16T00:00:00.000Z', sharing: true, share_started_at: '2026-10-16T00:00:00.000Z' }] }],
    }, voicePresenceV2Schema);
    expect([...other.client.snapshot().watched]).toEqual([8]);
  });
});

describe('watching', () => {
  it('subscribes when asked, keeps the choice and the view on a new connection, and lets go when the share ends', async () => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    expect(t.rooms[0]?.watching).toEqual([false]);
    const sink = { video: document.createElement('video'), audio: document.createElement('audio') };
    t.client.attachStream(8, sink);
    t.client.presence(presenceWith(8), voicePresenceV2Schema);
    t.client.watchStream(8, true);
    expect(t.rooms[0]?.watching).toEqual([false, true]);
    expect(t.rooms[0]?.sinks.at(-1)).toBe(sink);
    t.rooms[0]?.events?.onStreamTracks(8, { video: true, audio: true });
    expect(t.client.snapshot().streamTracks.get(8)).toEqual({ video: true, audio: true });
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    // The next connection is told before it connects.
    expect(t.rooms[1]?.watching).toEqual([true]);
    expect(t.rooms[1]?.sinks).toEqual([sink]);
    // Nothing has arrived on it yet.
    expect(t.client.snapshot().streamTracks.get(8)).toBeUndefined();
    t.client.presence(presenceWith(8), voicePresenceV2Schema);
    expect(t.client.snapshot().watched.has(8)).toBe(true);
    t.client.presence(presenceWith(null), voicePresenceV2Schema);
    expect(t.client.snapshot().watched.has(8)).toBe(false);
    expect(t.rooms[1]?.watching).toEqual([true, false]);
  });

  it('keeps the sharer\'s preview element for the next connection, told before it connects', async () => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    const el = document.createElement('video');
    t.client.attachShareSelf(el);
    expect(t.rooms[0]?.shareSelves.at(-1)).toBe(el);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    expect(t.rooms[1]?.shareSelves).toEqual([el]);
    t.client.attachShareSelf(null);
    expect(t.rooms[1]?.shareSelves.at(-1)).toBeNull();
  });

  it('the phone switcher stops the previous stream before watching and focusing the next, picture and sound together', async () => {
    const t = setup();
    await joined(t);
    const first = presenceWith(8);
    t.client.presence({
      ...first,
      rooms: first.rooms.map((room) => ({
        ...room,
        participants: [...room.participants, { principal_id: 9, can_publish: true, transmitting: false, joined_at: '2026-10-16T00:00:00.000Z', sharing: true, share_started_at: '2026-10-16T00:01:00.000Z' }],
      })),
    }, voicePresenceV2Schema);
    t.client.switchStream(8);
    t.client.switchStream(9);
    // One step each: the previous stream goes in the same change that
    // watches and focuses the next, so two never play at once.
    expect(t.rooms[0]?.streamWatches).toEqual([
      { watched: [], focused: null },
      { watched: [8], focused: 8 },
      { watched: [9], focused: 9 },
    ]);
    expect([...t.client.snapshot().watched]).toEqual([9]);
    expect(t.client.snapshot().focusedShare).toBe(9);
  });
});

// Two streams, 8's and 9's, beside this person (7), with whoever is listed.
const twoStreams = (listed: readonly number[] = [7, 8, 9], live: readonly number[] = [8, 9]): VoicePresenceV2 => ({
  ...presenceWith(null),
  rooms: [
    {
      participants: listed.map((id) => ({
        principal_id: id,
        can_publish: true,
        transmitting: false,
        joined_at: '2026-10-16T00:00:00.000Z',
        ...(live.includes(id) ? { sharing: true, share_started_at: `2026-10-16T00:0${String(id - 7)}:00.000Z` } : {}),
      })),
    },
  ],
});

describe('watching several streams', () => {
  it("each stream's tracks are its own: watching bob beside alice and stopping him leaves alice's picture as it was", async () => {
    const t = setup();
    await joined(t);
    t.client.presence(twoStreams(), voicePresenceV2Schema);
    t.client.watchStream(8, true);
    t.rooms[0]?.events?.onStreamTracks(8, { video: true, audio: true });
    t.client.watchStream(9, true);
    t.rooms[0]?.events?.onStreamTracks(9, { video: false, audio: true });
    expect(t.client.snapshot().streamTracks.get(8)).toEqual({ video: true, audio: true });
    t.client.watchStream(9, false);
    // The SDK lets 9's tracks go: told as nothing arrived, for 9 alone.
    t.rooms[0]?.events?.onStreamTracks(9, { video: false, audio: false });
    expect(t.client.snapshot().streamTracks.get(8)).toEqual({ video: true, audio: true });
    expect(t.client.snapshot().streamTracks.has(9)).toBe(false);
    expect([...t.client.snapshot().watched]).toEqual([8]);
  });

  it.each([
    ['back with the same stream', twoStreams(), [8, 9]],
    ['back without it', twoStreams([7, 8, 9], [9]), [9]],
    ['not back in time', null, [9]],
  ])('a sharer missing from the room for a moment is waited for: %s', async (_what, next, watched) => {
    const t = setup();
    await joined(t);
    t.client.presence(twoStreams(), voicePresenceV2Schema);
    t.client.watchStream(8, true);
    t.client.watchStream(9, true);
    t.client.presence(twoStreams([7, 9], [9]), voicePresenceV2Schema);
    t.clock.advance(handoffLimit - 1);
    // A second document without them does not begin the wait again.
    t.client.presence(twoStreams([7, 9], [9]), voicePresenceV2Schema);
    expect([...t.client.snapshot().watched]).toEqual([8, 9]);
    if (next === null) t.clock.advance(1);
    else t.client.presence(next, voicePresenceV2Schema);
    expect([...t.client.snapshot().watched]).toEqual(watched);
    t.clock.advance(resumeLimit);
    expect([...t.client.snapshot().watched]).toEqual(watched);
  });

  it('a sharer missing from the room that is then renewed is waited for as long as everyone else', async () => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    t.client.presence(twoStreams(), voicePresenceV2Schema);
    t.client.watchStream(8, true);
    t.client.presence(twoStreams([7, 9], [9]), voicePresenceV2Schema);
    t.client.presence(twoStreams([], []), voicePresenceV2Schema);
    t.clock.advance(resumeLimit - 1);
    expect([...t.client.snapshot().watched]).toEqual([8]);
    t.clock.advance(1);
    expect([...t.client.snapshot().watched]).toEqual([]);
  });

  it('a sharer who left and comes back with a new share is not watched unasked', async () => {
    const t = setup();
    await joined(t);
    t.client.presence(twoStreams(), voicePresenceV2Schema);
    t.client.watchStream(8, true);
    t.client.watchStream(9, true);
    t.client.focusShare(8);
    // 8 left voice altogether; 7 and 9 are still here.
    t.client.presence(twoStreams([7, 9], [9]), voicePresenceV2Schema);
    const again = twoStreams();
    t.client.presence({ ...again, rooms: again.rooms.map((r) => ({ participants: r.participants.map((p) => (p.principal_id === 8 ? { ...p, share_started_at: '2026-10-16T00:30:00.000Z' } : p)) })) }, voicePresenceV2Schema);
    expect([...t.client.snapshot().watched]).toEqual([9]);
    expect(t.client.snapshot().focusedShare).toBeNull();
    t.clock.advance(resumeLimit);
    expect([...t.client.snapshot().watched]).toEqual([9]);
  });

  it('a renewed room keeps every watch while this person is out of it, and a stream that is back is watched as before', async () => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    t.client.presence(twoStreams(), voicePresenceV2Schema);
    t.client.watchStream(8, true);
    t.client.watchStream(9, true);
    // Everyone left the old room: this person is not listed either.
    t.client.presence(twoStreams([], []), voicePresenceV2Schema);
    expect([...t.client.snapshot().watched]).toEqual([8, 9]);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    // In the new room before either stream is back: 8 is here, not yet
    // sharing, and still waited for.
    t.client.presence(twoStreams([7, 8], []), voicePresenceV2Schema);
    expect([...t.client.snapshot().watched]).toEqual([8, 9]);
    expect(t.rooms[1]?.streamWatches.at(-1)).toEqual({ watched: [8, 9], focused: null });
    t.client.presence(twoStreams([7, 8, 9], [8]), voicePresenceV2Schema);
    expect([...t.client.snapshot().watched]).toEqual([8, 9]);
    // 9 never comes back: that watch alone ends with the wait.
    t.clock.advance(resumeLimit);
    expect([...t.client.snapshot().watched]).toEqual([8]);
  });

  // Issue #1930: conchd lists a page only once a pass has seen it, up to
  // about 1.5 s after it connected. A stream watched and stopped in that time
  // has ended; it is not waited for as if a renewal had taken the room, so the
  // sharer's next share is not watched unasked.
  // Presence alone cannot tell that stop from a renewal, so the watch is held
  // as ending for endingLimit; this person's room staying through it is the
  // stop.
  it('a stream that ends before presence first lists this person is let go, not waited for', async () => {
    const t = setup();
    await joined(t);
    // 8 shares; this person (7) is connected but not listed yet.
    t.client.presence(twoStreams([8], [8]), voicePresenceV2Schema);
    t.client.watchStream(8, true);
    // 8 stops, and still no pass has listed 7.
    t.client.presence(twoStreams([8], []), voicePresenceV2Schema);
    t.clock.advance(endingLimit);
    expect([...t.client.snapshot().watched]).toEqual([]);
    t.client.presence(twoStreams([7, 8], []), voicePresenceV2Schema);
    // 8 shares again: Watch is offered, not pressed.
    t.client.presence(twoStreams([7, 8], [8]), voicePresenceV2Schema);
    expect([...t.client.snapshot().watched]).toEqual([]);
    t.clock.advance(resumeLimit);
    expect([...t.client.snapshot().watched]).toEqual([]);
  });

  // Issue #1930, the stop seen first in LiveKit: 8's tracks are unpublished
  // while this room stays, and 8 shares again before the ending watch has
  // run out. That is a new share, not the old one back, and is not watched
  // unasked.
  it('a stream unpublished before presence lists this person, and shared again, is not watched unasked', async () => {
    const t = setup();
    await joined(t);
    t.client.presence(twoStreams([8], [8]), voicePresenceV2Schema);
    t.client.watchStream(8, true);
    t.rooms[0]?.events?.onStreamTracks(8, { video: true, audio: true });
    // LiveKit: 8's share is unpublished; this room stays connected.
    t.rooms[0]?.events?.onStreamTracks(8, { video: false, audio: false });
    t.client.presence(twoStreams([8], []), voicePresenceV2Schema);
    // 8 shares again at once, and 7 is still not listed.
    t.client.presence(twoStreams([8], [8]), voicePresenceV2Schema);
    expect([...t.client.snapshot().watched]).toEqual([]);
    t.client.presence(twoStreams([7, 8], [8]), voicePresenceV2Schema);
    t.clock.advance(endingLimit + resumeLimit);
    expect([...t.client.snapshot().watched]).toEqual([]);
    expect(t.rooms).toHaveLength(1);
  });

  // Issue #1930, the renewal: another member's removal renews the room in the
  // first seconds, and conchd's empty presence comes before LiveKit's
  // room_deleted. The watch 7 chose is kept, and 8's stream in the new room
  // is watched as before, without another Watch.
  it('a renewal before presence lists this person keeps the watch even when the empty presence comes first', async () => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    t.client.presence(twoStreams([8], [8]), voicePresenceV2Schema);
    t.client.watchStream(8, true);
    // The old room is empty in presence; LiveKit has not said so yet.
    t.client.presence(twoStreams([], []), voicePresenceV2Schema);
    expect([...t.client.snapshot().watched]).toEqual([8]);
    t.clock.advance(endingLimit / 2);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    // The ending wait is over; the resume wait is what holds the watch now.
    t.clock.advance(endingLimit);
    expect([...t.client.snapshot().watched]).toEqual([8]);
    expect(t.rooms[1]?.streamWatches.at(-1)).toEqual({ watched: [8], focused: null });
    // The new room, 8's share resumed in it.
    t.client.presence(twoStreams([8], []), voicePresenceV2Schema);
    t.client.presence(twoStreams([7, 8], [8]), voicePresenceV2Schema);
    expect([...t.client.snapshot().watched]).toEqual([8]);
    t.clock.advance(resumeLimit);
    expect([...t.client.snapshot().watched]).toEqual([8]);
  });
});

// Issue #658: the microphone chosen, the switch, and the microphone missing.
describe('the microphone chosen', () => {
  const headset: Microphone = { id: 'mic-1', label: 'Headset' };
  const webcam: Microphone = { id: 'mic-2', label: 'Webcam' };
  const unplugged: Microphone = { id: 'unplugged', label: 'Old headset' };
  const room = (t: { rooms: StubRoom[] }, i: number): StubRoom => {
    const r = t.rooms[i];
    if (r === undefined) throw new Error(`no room ${String(i)}`);
    return r;
  };

  it('starts from the choice remembered in the tab, and the system default without one', () => {
    expect(setup([okSession()], [], 0, false, undefined, headset).client.snapshot().microphone).toEqual(headset);
    expect(setup().client.snapshot().microphone).toBeNull();
  });

  it('is handed to every new room before it connects: a new session, a renewed room, and Leave then Join', async () => {
    const t = setup([okSession(), okSession(), okSession(), okSession()], [], 0, false, undefined, headset);
    await joined(t);
    expect(room(t, 0).choices).toEqual(['mic-1']);
    expect(room(t, 0).connectArgs?.publish).toBe(true);
    // Chosen in voice: the capture moves now, and every later room has it.
    await t.client.chooseMicrophone(webcam);
    expect(room(t, 0).switches).toEqual(['mic-2']);
    room(t, 0).events?.onDisconnected('participant_removed');
    await settle();
    expect(room(t, 1).choices).toEqual(['mic-2']);
    room(t, 1).events?.onDisconnected('room_deleted');
    await settle();
    expect(room(t, 2).choices).toEqual(['mic-2']);
    await t.client.leave();
    t.client.join('general');
    await settle();
    expect(room(t, 3).choices).toEqual(['mic-2']);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', microphone: webcam, missing: false });
  });

  it('is only remembered while not in voice, and in watch only', async () => {
    const t = setup();
    await t.client.chooseMicrophone(headset);
    expect(t.client.snapshot().microphone).toEqual(headset);
    t.client.join('general', { watchOnly: true });
    await settle();
    await t.client.chooseMicrophone(webcam);
    expect(room(t, 0).switches).toEqual([]);
    expect(room(t, 0).choices).toEqual(['mic-1']);
    expect(t.client.snapshot().microphone).toEqual(webcam);
  });

  it('lists the microphones and the device in use while the microphone is used, and again when devices change', async () => {
    const t = await joined();
    expect(t.client.snapshot().microphones).toEqual(room(t, 0).list);
    expect(t.client.snapshot().inUse).toBe('default');
    room(t, 0).list = [{ id: 'mic-1', label: 'Headset' }];
    room(t, 0).inUseNow = 'mic-1';
    room(t, 0).events?.onDevicesChanged();
    await settle();
    expect(t.client.snapshot().microphones).toEqual([{ id: 'mic-1', label: 'Headset' }]);
    expect(t.client.snapshot().inUse).toBe('mic-1');
  });

  it('reads no list in watch only, and does once the microphone is used', async () => {
    const t = setup();
    t.client.join('general', { watchOnly: true });
    await settle();
    room(t, 0).events?.onDevicesChanged();
    await settle();
    expect(room(t, 0).listed).toBe(0);
    expect(t.client.snapshot().microphones).toBeNull();
    await t.client.useMicrophone();
    await settle();
    expect(room(t, 0).listed).toBe(1);
    expect(t.client.snapshot().microphones).toEqual(room(t, 0).list);
  });

  it('a switch blocks the gate: a press held across it reports stopped, and nothing is sent until a new press', async () => {
    const t = await joined();
    const r = room(t, 0);
    t.client.press();
    await settle();
    expect(r.sending).toEqual([true]);
    expect(t.reports).toEqual(['started']);
    r.holdSwitch = true;
    const switching = t.client.chooseMicrophone(webcam);
    expect(t.client.snapshot().transmitting).toBe(false);
    await settle();
    expect(r.sending).toEqual([true, false]);
    expect(t.reports).toEqual(['started', 'stopped']);
    // A press during the switch is refused.
    t.client.press();
    await settle();
    expect(t.client.snapshot().transmitting).toBe(false);
    r.heldSwitch?.();
    await switching;
    await settle();
    // The press still held does not open the gate again.
    expect(t.client.snapshot().transmitting).toBe(false);
    expect(t.client.snapshot().inUse).toBe('mic-2');
    expect(t.reports).toEqual(['started', 'stopped']);
    t.client.release();
    t.client.press();
    await settle();
    expect(t.client.snapshot().transmitting).toBe(true);
    expect(r.sending).toEqual([true, false, true]);
    expect(t.reports).toEqual(['started', 'stopped', 'started']);
  });

  it('a switch shuts the open microphone too; new speech after it opens it again', async () => {
    const t = await joined();
    const r = room(t, 0);
    t.client.setMode('open');
    r.levelNow = 0.5;
    t.clock.advance(50);
    expect(t.client.snapshot().talking).toBe(true);
    r.holdSwitch = true;
    const switching = t.client.chooseMicrophone(headset);
    expect(t.client.snapshot().transmitting).toBe(false);
    t.clock.advance(50);
    expect(t.client.snapshot().transmitting).toBe(false);
    r.heldSwitch?.();
    await switching;
    t.clock.advance(50);
    expect(t.client.snapshot().talking).toBe(true);
    await settle();
    expect(t.reports).toEqual(['started', 'stopped', 'started']);
  });

  it('a microphone lost is missing: the gate stays blocked through presses, and choosing again ends it', async () => {
    const t = await joined();
    const r = room(t, 0);
    t.client.press();
    await settle();
    r.inUseNow = null;
    r.events?.onMicrophoneLost();
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', missing: true, inUse: null, transmitting: false, why: null });
    expect(t.reports).toEqual(['started', 'stopped']);
    t.client.release();
    for (let i = 0; i < 3; i++) {
      t.client.press();
      t.client.release();
      t.clock.advance(100);
    }
    await settle();
    expect(t.reports).toEqual(['started', 'stopped']);
    expect(r.switches).toEqual([]);
    // System default counts as a choice.
    await t.client.chooseMicrophone(null);
    expect(r.switches).toEqual([null]);
    expect(t.client.snapshot()).toMatchObject({ missing: false, inUse: 'default', microphone: null });
    t.client.press();
    await settle();
    expect(t.client.snapshot().transmitting).toBe(true);
  });

  it('a microphone missing is not captured by the next connection either, until one is chosen', async () => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    room(t, 0).events?.onMicrophoneLost();
    room(t, 0).events?.onDisconnected('room_deleted');
    await settle();
    const next = room(t, 1);
    expect(next.connectArgs?.publish).toBe(false);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', missing: true, watchOnly: false });
    t.client.press();
    await settle();
    expect(t.reports).toEqual([]);
    await t.client.chooseMicrophone(headset);
    expect(next.switches).toEqual(['mic-1']);
    expect(t.client.snapshot().missing).toBe(false);
  });

  it.each<[string, RegExp]>([
    ['OverconstrainedError', /No microphone was found/],
    ['NotAllowedError', /Your browser blocked the microphone/],
    ['NotReadableError', /in use by another program/],
  ])('a switch that fails (%s) stays in voice, missing, with the reason', async (name, why) => {
    const t = await joined();
    const r = room(t, 0);
    r.switchFailure = deviceError(name);
    await t.client.chooseMicrophone(webcam);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', missing: true, inUse: null });
    expect(t.client.snapshot().why).toMatch(why);
    expect(r.closed).toBe(false);
    t.client.press();
    await settle();
    expect(t.reports).toEqual([]);
    // Choosing again, and succeeding, clears it.
    r.switchFailure = null;
    await t.client.chooseMicrophone(headset);
    expect(t.client.snapshot()).toMatchObject({ missing: false, why: null, inUse: 'mic-1' });
  });

  it('a remembered microphone missing at Join voice stops with the reason and lets the choice go', async () => {
    const t = setup([okSession(), okSession()], [], 0, false, (r, i) => {
      if (i === 0) r.connectFailure = deviceError('OverconstrainedError');
    }, unplugged);
    t.client.join('general');
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: chosenGone, microphone: null });
    expect(t.clock.pending).toBe(0);
    // The next Join voice uses the system default, because the person pressed it.
    t.client.join('general');
    await settle();
    expect(room(t, 1).choices).toEqual([null]);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', why: null });
  });

  it('the system default, refused, is the device error it always was', async () => {
    const t = setup([okSession()], [], 0, false, (r) => {
      r.connectFailure = deviceError('OverconstrainedError');
    });
    t.client.join('general');
    await settle();
    expect(t.client.snapshot().why).toMatch(/No microphone was found/);
  });

  it('a remembered microphone missing at Use microphone keeps watch only, says so, and lets the choice go', async () => {
    const t = setup([okSession()], [], 0, false, (r) => {
      r.microphoneFailure = deviceError('OverconstrainedError');
    }, unplugged);
    t.client.join('general', { watchOnly: true });
    await settle();
    await t.client.useMicrophone();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', watchOnly: true, why: chosenGone, microphone: null });
    // Handed to the room at connecting and again at Use microphone, then let go.
    expect(room(t, 0).choices).toEqual(['unplugged', 'unplugged', null]);
  });

  it('Leave ends the missing state; the choice is kept', async () => {
    const t = setup([okSession(), okSession()], [], 0, false, undefined, headset);
    await joined(t);
    room(t, 0).events?.onMicrophoneLost();
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', missing: false, microphones: null, inUse: null, microphone: headset });
  });

  // A browser may give a device a new id on a reload: the choice is found
  // again by its name, before anything is captured.
  it('finds a remembered microphone under a new id by its name, and keeps the new id', async () => {
    const t = setup([okSession()], [], 0, false, (r) => {
      r.list = [{ id: 'default', label: 'Default - Headset' }, { id: 'renamed-1', label: 'Headset' }, webcam];
    }, headset);
    await joined(t);
    expect(room(t, 0).choices).toEqual(['renamed-1']);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', microphone: { id: 'renamed-1', label: 'Headset' } });
  });

  it.each<[string, readonly Microphone[] | null]>([
    ['no device by that name', [{ id: 'default', label: 'Default' }, webcam]],
    ['two devices by that name', [{ id: 'a', label: 'Headset' }, { id: 'b', label: 'Headset' }]],
    ['a browser that names no device', null],
  ])('captures a remembered microphone by its own id when there is %s', async (_what, list) => {
    const t = setup([okSession()], [], 0, false, (r) => {
      r.list = list;
    }, headset);
    await joined(t);
    expect(room(t, 0).choices).toEqual(['mic-1']);
    expect(t.client.snapshot().microphone).toEqual(headset);
  });
});

// Issue #659: the browser's voice processing, one switch per microphone,
// kept per device with System default a device of its own.
describe('voice processing', () => {
  const headset: Microphone = { id: 'mic-1', label: 'Headset' };
  const webcam: Microphone = { id: 'mic-2', label: 'Webcam' };
  const room = (t: { rooms: StubRoom[] }, i: number): StubRoom => {
    const r = t.rooms[i];
    if (r === undefined) throw new Error(`no room ${String(i)}`);
    return r;
  };
  // A store of the choices, as the page keeps them: a device never set is on.
  const store = (entries: [string | null, boolean][] = []): ProcessingStore & { readonly kept: Map<string | null, boolean> } => {
    const kept = new Map(entries);
    return {
      kept,
      get: (device) => kept.get(device) ?? true,
      set: (device, on) => {
        kept.set(device, on);
      },
    };
  };
  const off: Processing = { echoCancellation: false, noiseSuppression: false, autoGainControl: false };
  const on: Processing = { echoCancellation: true, noiseSuppression: true, autoGainControl: true };

  it('is on for a device never set, and System default is a device of its own', () => {
    expect(setup().client.snapshot().processing).toBe(true);
    expect(setup([okSession()], [], 0, false, undefined, headset, store()).client.snapshot().processing).toBe(true);
    expect(setup([okSession()], [], 0, false, undefined, headset, store([['mic-1', false]])).client.snapshot().processing).toBe(false);
    expect(setup([okSession()], [], 0, false, undefined, null, store([['mic-1', false]])).client.snapshot().processing).toBe(true);
  });

  it("reaches every new room before it connects, as the device's own: a new session, a renewed room, and Leave then Join", async () => {
    const t = setup([okSession(), okSession(), okSession(), okSession()], [], 0, false, undefined, headset, store([['mic-1', false]]));
    await joined(t);
    expect(room(t, 0).processing).toEqual([false]);
    room(t, 0).events?.onDisconnected('participant_removed');
    await settle();
    expect(room(t, 1).processing).toEqual([false]);
    room(t, 1).events?.onDisconnected('room_deleted');
    await settle();
    expect(room(t, 2).processing).toEqual([false]);
    await t.client.leave();
    t.client.join('general');
    await settle();
    expect(room(t, 3).processing).toEqual([false]);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', processing: false, reported: off });
  });

  it('turned off in voice, captures the same device again with all three off, and says what the capture reports; on again, all three on', async () => {
    const kept = store();
    const t = await joined(setup([okSession()], [], 0, false, undefined, headset, kept));
    const r = room(t, 0);
    r.inUseNow = 'mic-1';
    await t.client.setProcessing(false);
    expect(r.switches).toEqual(['mic-1']);
    expect(r.processing).toEqual([true, false]);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', processing: false, reported: off, inUse: 'mic-1', missing: false });
    expect(kept.kept.get('mic-1')).toBe(false);
    await t.client.setProcessing(true);
    expect(r.switches).toEqual(['mic-1', 'mic-1']);
    expect(r.processing).toEqual([true, false, true]);
    expect(t.client.snapshot()).toMatchObject({ processing: true, reported: on });
    // Never another connection, never a close.
    expect(t.rooms).toHaveLength(1);
    expect(r.closed).toBe(false);
  });

  it('System default keeps its own setting, apart from every device', async () => {
    const kept = store([['mic-1', false]]);
    const t = await joined(setup([okSession()], [], 0, false, undefined, null, kept));
    await t.client.setProcessing(false);
    expect(room(t, 0).switches).toEqual([null]);
    expect(kept.kept.get(null)).toBe(false);
    expect(kept.kept.get('mic-2')).toBeUndefined();
    await t.client.chooseMicrophone(webcam);
    expect(t.client.snapshot().processing).toBe(true);
    expect(room(t, 0).processing.at(-1)).toBe(true);
  });

  it('reports what the capture says: a filter the browser kept on is on', async () => {
    const t = await joined();
    room(t, 0).kept = { noiseSuppression: true };
    await t.client.setProcessing(false);
    expect(t.client.snapshot().reported).toEqual({ echoCancellation: false, noiseSuppression: true, autoGainControl: false });
  });

  it('blocks the gate during the restart: a press held across it reports stopped, and nothing is sent until a new press', async () => {
    const t = await joined();
    const r = room(t, 0);
    t.client.press();
    await settle();
    expect(t.reports).toEqual(['started']);
    r.holdSwitch = true;
    const changing = t.client.setProcessing(false);
    expect(t.client.snapshot().transmitting).toBe(false);
    await settle();
    expect(r.sending).toEqual([true, false]);
    expect(t.reports).toEqual(['started', 'stopped']);
    // Nothing is said of the processing until the new capture says it.
    expect(t.client.snapshot().reported).toBeNull();
    t.client.press();
    await settle();
    expect(t.client.snapshot().transmitting).toBe(false);
    r.heldSwitch?.();
    await changing;
    await settle();
    // The press still held does not open the gate again.
    expect(t.client.snapshot().transmitting).toBe(false);
    expect(t.reports).toEqual(['started', 'stopped']);
    t.client.release();
    t.client.press();
    await settle();
    expect(t.client.snapshot().transmitting).toBe(true);
    expect(t.reports).toEqual(['started', 'stopped', 'started']);
  });

  it('shuts the open microphone for the restart; new speech after it opens it again, at the same threshold', async () => {
    const t = await joined();
    const r = room(t, 0);
    t.client.setMode('open');
    t.client.setThreshold(0.3);
    r.levelNow = 0.5;
    t.clock.advance(50);
    expect(t.client.snapshot().talking).toBe(true);
    r.holdSwitch = true;
    const changing = t.client.setProcessing(false);
    expect(t.client.snapshot().transmitting).toBe(false);
    r.heldSwitch?.();
    await changing;
    expect(t.client.snapshot().threshold).toBe(0.3);
    // Below the threshold it stays shut; above it, it opens.
    r.levelNow = 0.2;
    t.clock.advance(50);
    expect(t.client.snapshot().transmitting).toBe(false);
    r.levelNow = 0.5;
    t.clock.advance(50);
    expect(t.client.snapshot().talking).toBe(true);
    await settle();
    expect(t.reports).toEqual(['started', 'stopped', 'started']);
  });

  it("choosing a device captures it with that device's own setting", async () => {
    const t = await joined(setup([okSession()], [], 0, false, undefined, null, store([['mic-2', false]])));
    const r = room(t, 0);
    await t.client.chooseMicrophone(webcam);
    expect(r.processing.at(-1)).toBe(false);
    expect(t.client.snapshot()).toMatchObject({ microphone: webcam, processing: false, reported: off });
    await t.client.chooseMicrophone(headset);
    expect(r.processing.at(-1)).toBe(true);
    expect(t.client.snapshot()).toMatchObject({ microphone: headset, processing: true, reported: on });
  });

  it('is only remembered while not in voice, in watch only, or while the microphone is missing; the next capture uses it', async () => {
    const kept = store();
    const t = setup([okSession()], [], 0, false, undefined, null, kept);
    await t.client.setProcessing(false);
    expect(kept.kept.get(null)).toBe(false);
    t.client.join('general', { watchOnly: true });
    await settle();
    await t.client.setProcessing(true);
    await t.client.setProcessing(false);
    expect(room(t, 0).switches).toEqual([]);
    await t.client.useMicrophone();
    expect(room(t, 0).processing.at(-1)).toBe(false);
    expect(t.client.snapshot().reported).toEqual(off);
    // Missing: nothing is captured until a microphone is chosen.
    room(t, 0).inUseNow = null;
    room(t, 0).events?.onMicrophoneLost();
    await settle();
    expect(t.client.snapshot().reported).toBeNull();
    await t.client.setProcessing(true);
    expect(room(t, 0).switches).toEqual([]);
    await t.client.chooseMicrophone(null);
    expect(room(t, 0).switches).toEqual([null]);
    expect(room(t, 0).processing.at(-1)).toBe(true);
    expect(t.client.snapshot()).toMatchObject({ missing: false, processing: true, reported: on });
  });

  it.each<[string, RegExp]>([
    ['OverconstrainedError', /No microphone was found/],
    ['NotReadableError', /in use by another program/],
  ])('a restart that fails (%s) is the missing state, with the reason, and captures no other device', async (name, why) => {
    const t = await joined(setup([okSession()], [], 0, false, undefined, headset));
    const r = room(t, 0);
    r.switchFailure = deviceError(name);
    await t.client.setProcessing(false);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', missing: true, inUse: null, reported: null, microphone: headset });
    expect(t.client.snapshot().why).toMatch(why);
    expect(r.switches).toEqual(['mic-1']);
    t.client.press();
    await settle();
    expect(t.reports).toEqual([]);
  });

  it('a remembered microphone found under a new id keeps its setting', async () => {
    const kept = store([['mic-1', false]]);
    const t = setup([okSession()], [], 0, false, (r) => {
      r.list = [{ id: 'default', label: 'Default - Headset' }, { id: 'renamed-1', label: 'Headset' }, webcam];
    }, headset, kept);
    await joined(t);
    expect(room(t, 0).processing).toEqual([false]);
    expect(t.client.snapshot()).toMatchObject({ microphone: { id: 'renamed-1', label: 'Headset' }, processing: false });
    expect(kept.kept.get('renamed-1')).toBe(false);
  });

  it('changed while connecting, the capture is made again once connected', async () => {
    // The connection waits for the test, as a slow one does.
    let connected = (): void => undefined;
    const t = setup([okSession()], [], 0, false, (r) => {
      const connect = r.connect;
      r.connect = (...args) =>
        new Promise<void>((resolve) => {
          connected = () => {
            resolve(connect(...args));
          };
        });
    });
    t.client.join('general');
    await settle();
    const r = room(t, 0);
    expect(r.processing).toEqual([true]);
    await t.client.setProcessing(false);
    expect(r.switches).toEqual([]);
    connected();
    await settle();
    expect(r.processing).toEqual([true, false]);
    expect(r.switches).toEqual([null]);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', processing: false, reported: off });
  });
});

// Issue #669: a microphone chosen while connecting is the one captured once
// connected, as #659 does for voice processing.
describe('a microphone chosen while connecting', () => {
  const webcam: Microphone = { id: 'mic-2', label: 'Webcam' };

  // A client whose first connection waits for the test, as a slow one does.
  function slow(remembered?: Microphone) {
    let connected = (): void => undefined;
    const t = setup([okSession(), okSession()], [], 0, false, (r, i) => {
      if (i > 0) return;
      const connect = r.connect;
      r.connect = (...args) =>
        new Promise<void>((resolve) => {
          connected = () => {
            resolve(connect(...args));
          };
        });
    }, remembered);
    return {
      t,
      connect: () => {
        connected();
      },
    };
  }

  it('is captured once connected, and is the one in use', async () => {
    const { t, connect } = slow();
    t.client.join('general');
    await settle();
    const r = t.rooms[0];
    if (r === undefined) throw new Error('no room');
    expect(r.choices).toEqual([null]);
    await t.client.chooseMicrophone(webcam);
    expect(t.client.snapshot().phase).toBe('connecting');
    expect(r.switches).toEqual([]);
    connect();
    await settle();
    expect(r.switches).toEqual(['mic-2']);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', microphone: webcam, inUse: 'mic-2', missing: false });
    // The same connection moved its capture: no other room, none closed.
    expect(t.rooms).toHaveLength(1);
    expect(r.closed).toBe(false);
  });

  it('chosen back to what the room was given, nothing is captured again', async () => {
    const { t, connect } = slow();
    t.client.join('general');
    await settle();
    await t.client.chooseMicrophone(webcam);
    await t.client.chooseMicrophone(null);
    connect();
    await settle();
    expect(t.rooms[0]?.switches).toEqual([]);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', microphone: null, inUse: 'default' });
  });

  it.each([
    ['the system default', undefined],
    ['a remembered device', { id: 'unplugged', label: 'Old headset' }],
  ])('keeps the newer choice when %s, which the room was given, is gone', async (_name, given) => {
    const { t, connect } = slow(given);
    t.client.join('general');
    await settle();
    const r = t.rooms[0];
    if (r === undefined) throw new Error('no room');
    await t.client.chooseMicrophone(webcam);
    r.connectFailure = deviceError('NotFoundError');
    connect();
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: earlierGone, microphone: webcam });
    expect(t.clock.pending).toBe(0);
    // The next Join voice captures the newer choice.
    t.client.join('general');
    await settle();
    expect(t.rooms[1]?.choices).toEqual(['mic-2']);
  });

  it('lets the device go when it is the one given and still the choice', async () => {
    const { t, connect } = slow({ id: 'unplugged', label: 'Old headset' });
    t.client.join('general');
    await settle();
    const r = t.rooms[0];
    if (r === undefined) throw new Error('no room');
    r.connectFailure = deviceError('NotFoundError');
    connect();
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: chosenGone, microphone: null });
  });
});

// Issue #660: the speakers chosen, handed to every new room before it
// connects, found again by name, let go when refused or no longer listed,
// and followed when the SDK moves sound away from an output that went.
describe('the speakers chosen', () => {
  const desk: Output = { id: 'out-1', label: 'Desk speakers' };
  const headset: Output = { id: 'out-2', label: 'Headset' };
  const room = (t: { rooms: StubRoom[] }, i: number): StubRoom => {
    const r = t.rooms[i];
    if (r === undefined) throw new Error(`no room ${String(i)}`);
    return r;
  };
  const speakers = (output: Output | null = null) => ({ selection: true, output });
  const sessions = () => [okSession(), okSession(), okSession(), okSession()];

  it('is handed to every new room before it connects: a new session, a renewed room, and Leave then Join', async () => {
    const t = setup(sessions(), [], 0, false, undefined, undefined, undefined, speakers(desk));
    expect(t.client.snapshot()).toMatchObject({ outputSelection: true, output: desk });
    await joined(t);
    expect(room(t, 0).outputCalls).toEqual([{ id: 'out-1', connected: false }]);
    // Chosen in voice: every voice moves now, and every later room has it.
    await t.client.chooseOutput(headset);
    expect(room(t, 0).outputCalls.at(-1)).toEqual({ id: 'out-2', connected: true });
    room(t, 0).events?.onDisconnected('participant_removed');
    await settle();
    expect(room(t, 1).outputCalls).toEqual([{ id: 'out-2', connected: false }]);
    room(t, 1).events?.onDisconnected('room_deleted');
    await settle();
    expect(room(t, 2).outputCalls).toEqual([{ id: 'out-2', connected: false }]);
    await t.client.leave();
    t.client.join('general');
    await settle();
    expect(room(t, 3).outputCalls).toEqual([{ id: 'out-2', connected: false }]);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', output: headset, outputNote: null });
  });

  it('System default is the empty id, and a new room starts on it without being told', async () => {
    const t = await joined(setup(sessions(), [], 0, false, undefined, undefined, undefined, speakers(desk)));
    await t.client.chooseOutput(null);
    expect(room(t, 0).outputCalls.at(-1)).toEqual({ id: '', connected: true });
    room(t, 0).events?.onDisconnected('room_deleted');
    await settle();
    expect(room(t, 1).outputCalls).toEqual([]);
    expect(t.client.snapshot().output).toBeNull();
  });

  it('a choice the browser refuses keeps the output in use, and says so', async () => {
    const t = await joined(setup(sessions(), [], 0, false, undefined, undefined, undefined, speakers(desk)));
    room(t, 0).outputFailure = new DOMException('not allowed', 'NotAllowedError');
    await t.client.chooseOutput(headset);
    expect(t.client.snapshot()).toMatchObject({ output: desk, outputNote: outputRefused(headset, desk) });
    expect(t.client.snapshot().outputNote).toBe('Could not play sound on Headset; it stays on Desk speakers.');
    // A later choice the browser takes clears the note.
    room(t, 0).outputFailure = null;
    await t.client.chooseOutput(null);
    expect(t.client.snapshot()).toMatchObject({ output: null, outputNote: null });
  });

  it('a choice the browser refuses at a new room is let go for the system default, and said', async () => {
    const t = setup(sessions(), [], 0, false, (r) => {
      r.outputFailure = new DOMException('not allowed', 'NotAllowedError');
    }, undefined, undefined, speakers(desk));
    await joined(t);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', output: null, outputNote: 'Could not play sound on Desk speakers; it stays on System default.' });
  });

  it('is found by its name under a new id, and let go when it is no longer listed', async () => {
    const renamed = { id: 'out-9', label: 'Desk speakers' };
    const t = setup(sessions(), [], 0, false, (r, i) => {
      r.outputList = i === 0 ? [renamed, headset] : [headset];
    }, undefined, undefined, speakers(desk));
    await joined(t);
    expect(room(t, 0).outputCalls[0]).toEqual({ id: 'out-9', connected: false });
    expect(t.client.snapshot()).toMatchObject({ output: renamed, outputNote: null });
    room(t, 0).events?.onDisconnected('room_deleted');
    await settle();
    expect(room(t, 1).outputCalls).toEqual([]);
    expect(t.client.snapshot()).toMatchObject({ output: null, outputNote: outputRefused(renamed, null) });
  });

  it('is found again once the browser names its outputs: under a new id, or let go', async () => {
    const t = setup(sessions(), [], 0, false, (r) => {
      // Nothing named before the microphone is allowed.
      r.outputList = [];
    }, undefined, undefined, speakers(desk));
    await joined(t);
    const r = room(t, 0);
    // Not to be told: handed to the room as it is.
    expect(r.outputCalls).toEqual([{ id: 'out-1', connected: false }]);
    expect(t.client.snapshot()).toMatchObject({ outputs: [], output: desk });
    r.outputList = [{ id: 'out-7', label: 'Desk speakers' }, headset];
    r.events?.onDevicesChanged();
    await settle();
    expect(r.outputCalls.at(-1)).toEqual({ id: 'out-7', connected: true });
    expect(t.client.snapshot()).toMatchObject({ outputs: r.outputList, output: { id: 'out-7', label: 'Desk speakers' }, outputNote: null });
    r.outputList = [headset];
    r.events?.onDevicesChanged();
    await settle();
    expect(r.outputCalls.at(-1)).toEqual({ id: '', connected: true });
    expect(t.client.snapshot()).toMatchObject({ output: null, outputNote: 'Could not play sound on Desk speakers; it stays on System default.' });
  });

  it('lists the outputs in voice, in watch only too, and forgets them on leaving', async () => {
    const t = setup(sessions(), [], 0, false, undefined, undefined, undefined, speakers());
    t.client.join('general', { watchOnly: true });
    await settle();
    expect(t.client.snapshot().outputs).toEqual(room(t, 0).outputList);
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ outputs: null, outputNote: null });
  });

  it('follows the SDK when the output in use went: the one now in use, and the note', async () => {
    const t = await joined(setup(sessions(), [], 0, false, undefined, undefined, undefined, speakers(headset)));
    room(t, 0).events?.onOutputMoved('out-1');
    expect(t.client.snapshot()).toMatchObject({ output: desk, outputNote: outputMoved(desk) });
    expect(t.client.snapshot().outputNote).toBe('Your speakers were disconnected; sound now plays on Desk speakers.');
  });

  it('where the speakers cannot be chosen, nothing is asked of the room', async () => {
    const t = setup(sessions(), [], 0, false, undefined, undefined, undefined, { selection: false, output: desk });
    await joined(t);
    await t.client.chooseOutput(headset);
    expect(room(t, 0).outputCalls).toEqual([]);
    expect(room(t, 0).outputsRead).toBe(0);
    expect(t.client.snapshot()).toMatchObject({ outputSelection: false, outputs: null });
  });
});

// Issue #661: each other person's volume, on this page only. The client is told
// them all (volumes.ts, issue #3575) and hands them to every room before it
// connects, so they hold through a reconnect, a renewed room, and a Leave and a
// Join.
describe('the volume of each person', () => {
  it('is handed to the room at once, and is in the state; 100% leaves the person out', async () => {
    const t = await joined();
    t.client.setVolumes(new Map([[8, 0.4]]));
    expect(t.rooms[0]?.volumes).toEqual([{ principal: 8, volume: 0.4, connected: true }]);
    expect(t.client.snapshot().volumes).toEqual(new Map([[8, 0.4]]));
    t.client.setVolumes(new Map());
    expect(t.rooms[0]?.volumes.at(-1)).toEqual({ principal: 8, volume: 1, connected: true });
    expect(t.client.snapshot().volumes.size).toBe(0);
  });

  it('tells the room only of what changed, and nobody of a set like the last', async () => {
    const t = await joined();
    t.client.setVolumes(new Map([[8, 0], [9, 0.33]]));
    const seen = vi.fn();
    t.client.subscribe(seen);
    t.client.setVolumes(new Map([[8, 0], [9, 0.33]]));
    expect(seen).not.toHaveBeenCalled();
    t.client.setVolumes(new Map([[9, 0.33], [10, 0.5]]));
    expect(t.rooms[0]?.volumes.slice(2)).toEqual([
      { principal: 8, volume: 1, connected: true },
      { principal: 10, volume: 0.5, connected: true },
    ]);
  });

  // Issue #3575: nobody muted is heard for a moment at the start of a join.
  it('waits for the saved ones before any room is made, at a join and at a reconnect', async () => {
    let tell: () => void = () => undefined;
    const t = setup([okSession(), okSession()], [], 0, false, undefined, undefined, undefined, undefined, undefined, undefined, undefined, () => new Promise((resolve) => { tell = resolve; }));
    t.client.join('general');
    await settle();
    expect(t.rooms).toHaveLength(0);
    t.client.setVolumes(new Map([[8, 0]]));
    tell();
    await settle();
    expect(t.rooms[0]?.volumes).toEqual([{ principal: 8, volume: 0, connected: false }]);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    expect(t.rooms).toHaveLength(1);
    tell();
    await settle();
    expect(t.rooms).toHaveLength(2);
  });

  it('left while it waits for them, joins nothing', async () => {
    let tell: () => void = () => undefined;
    const t = setup([okSession(), okSession()], [], 0, false, undefined, undefined, undefined, undefined, undefined, undefined, undefined, () => new Promise((resolve) => { tell = resolve; }));
    t.client.join('general');
    await settle();
    await t.client.leave();
    tell();
    await settle();
    expect(t.rooms).toHaveLength(0);
  });

  it('set before joining is handed to the first room before it connects', async () => {
    const t = setup();
    t.client.setVolumes(new Map([[8, 0]]));
    t.client.join('general');
    await settle();
    expect(t.rooms[0]?.volumes).toEqual([{ principal: 8, volume: 0, connected: false }]);
  });

  it('is handed to every new room before it connects: a reconnect, a renewed room, and a Leave and a Join', async () => {
    const t = await joined();
    t.client.setVolumes(new Map([[8, 0], [9, 0.25]]));
    const kept = [
      { principal: 8, volume: 0, connected: false },
      { principal: 9, volume: 0.25, connected: false },
    ];
    // A connection lost, and a room renewed.
    t.rooms[0]?.events?.onDisconnected('lost');
    t.clock.advance(1000);
    await settle();
    t.rooms[1]?.events?.onDisconnected('room_deleted');
    await settle();
    // Left, and joined again.
    await t.client.leave();
    expect(t.client.snapshot().volumes).toEqual(new Map([[8, 0], [9, 0.25]]));
    t.client.join('general');
    await settle();
    expect(t.rooms).toHaveLength(4);
    for (const room of t.rooms.slice(1)) expect(room.volumes).toEqual(kept);
    expect(t.client.snapshot().phase).toBe('connected');
  });

  it('deafen is apart from it: undeafen leaves every volume as it was', async () => {
    const t = await joined();
    t.client.setVolumes(new Map([[8, 0.4]]));
    t.client.setDeafened(true);
    t.client.setDeafened(false);
    expect(t.rooms[0]?.volumes).toHaveLength(1);
    expect(t.client.snapshot().volumes).toEqual(new Map([[8, 0.4]]));
  });
});

// Issue #728: the channel voice is in is renamed. The room and the presence
// socket are the channel's by id, so nothing is left or reconnected; what is
// asked of conchd afterwards names the new name.
describe('a rename of the channel joined', () => {
  it('keeps the room and the connection, and names the new name in the next report, session request and share', async () => {
    const t = await joined();
    t.client.renamed('general', 'lounge');
    expect(t.client.snapshot().phase).toBe('connected');
    expect(t.client.snapshot().channel).toBe('lounge');
    expect(t.rooms).toHaveLength(1);
    expect(t.rooms[0]?.closed).toBe(false);
    expect(t.asked).toEqual(['general']);

    t.client.press();
    await settle();
    t.client.release();
    t.clock.advance(defaultTail);
    await settle();
    expect(t.reports).toEqual(['started', 'stopped']);
    expect(t.reportedIn).toEqual(['lounge', 'lounge']);

    t.client.startShare();
    await settle();
    expect(t.shares[0]).toBe('claim lounge');
    t.client.stopShare();
    await settle();
    expect(t.shares).toContain('stop lounge');
    expect(t.shares.filter((s) => s.endsWith('general'))).toEqual([]);

    // The room renewed: the client goes back to conchd, by the new name.
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    expect(t.asked).toEqual(['general', 'lounge']);
    expect(t.client.snapshot().phase).toBe('connected');
    expect(t.client.snapshot().channel).toBe('lounge');
  });

  it('is told by the name joined: another channel renamed, or the same name again, changes nothing', async () => {
    const t = await joined();
    const before = t.client.snapshot();
    t.client.renamed('ops', 'ops-old');
    t.client.renamed('general', 'general');
    expect(t.client.snapshot()).toBe(before);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    expect(t.asked).toEqual(['general', 'general']);
  });

  it('while not in voice changes nothing, and the next join names what it is given', async () => {
    const t = setup();
    t.client.renamed('general', 'lounge');
    expect(t.client.snapshot().channel).toBeNull();
    t.client.join('lounge');
    await settle();
    expect(t.asked).toEqual(['lounge']);
  });
});

// Issue #683: a deafened page deafens each new room before it connects, so a
// microphone attached while the room is connecting is muted from the first.
describe('deafen on a new room', () => {
  it('is handed to the room before it connects: the first room, a reconnect, a renewed room, and Leave then Join', async () => {
    const t = setup();
    t.client.setDeafened(true);
    t.client.join('general');
    await settle();
    t.rooms[0]?.events?.onDisconnected('lost');
    t.clock.advance(1000);
    await settle();
    t.rooms[1]?.events?.onDisconnected('room_deleted');
    await settle();
    await t.client.leave();
    t.client.join('general');
    await settle();
    expect(t.rooms).toHaveLength(4);
    for (const room of t.rooms) {
      expect(room.deafened[0]).toBe(true);
      expect(room.deafenedWhen[0]).toBe(false);
    }
    expect(t.client.snapshot().phase).toBe('connected');
  });

  it('undeafen still reaches the connected room', async () => {
    const t = setup();
    t.client.setDeafened(true);
    t.client.join('general');
    await settle();
    t.client.setDeafened(false);
    expect(t.rooms[0]?.deafened.at(-1)).toBe(false);
  });
});

// ---- the camera through the client (ADR-015, design §6.2, §7, §11.5)

const cameraStarted = '2026-10-16T00:00:01.000Z';
const named = `?started_at=${cameraStarted}`;

// Presence with this person (7) and another (8) in the room, whoever holds a
// camera claim, and why this person's last one ended.
const cameraPresence = (cameras: readonly number[], ended?: VoicePresenceV2['camera_ended']): VoicePresenceV2 => ({
  schema: 'conch.voice_presence.v2',
  channel_id: 1,
  configured: true,
  available: true,
  rooms: [
    {
      participants: [7, 8].map((id) => ({
        principal_id: id,
        can_publish: true,
        transmitting: false,
        joined_at: '2026-10-16T00:00:00.000Z',
        ...(cameras.includes(id) ? { camera: true } : {}),
      })),
    },
  ],
  ...(ended === undefined ? {} : { camera_ended: ended }),
});

async function cameraOn(t = setup()) {
  await joined(t);
  await t.client.startCamera();
  await settle();
  return t;
}

describe('the camera through the client', () => {
  it('joining, unmuting, deafening and sharing never call the camera', async () => {
    const t = await joined();
    t.client.setMuted(true);
    t.client.setMuted(false);
    t.client.setDeafened(true);
    t.client.setDeafened(false);
    t.client.startShare();
    await settle();
    t.client.stopShare();
    await settle();
    expect(t.camLog.filter((l) => !l.startsWith('session'))).toEqual([]);
    expect(t.client.snapshot().camera).toEqual({ kind: 'off', ended: null });
  });

  it('the button captures, claims un-named, waits for the grant and publishes; the call view opens', async () => {
    const t = await cameraOn();
    expect(t.camLog).toEqual(['session general', 'capture browser', 'POST general', 'grant', 'publish camera']);
    expect(t.client.snapshot()).toMatchObject({ camera: { kind: 'sending' }, cameraTrack: 'published', viewing: true });
    expect(t.rooms[0]?.viewings).toEqual([false, true]);
  });

  it('is not offered in Watch only or on a grant that cannot publish (O14)', async () => {
    const w = setup();
    w.client.join('general', { watchOnly: true });
    await settle();
    await w.client.startCamera();
    const l = await joined(setup([okSession(false)]));
    await l.client.startCamera();
    for (const t of [w, l]) expect(t.camLog.filter((x) => !x.startsWith('session'))).toEqual([]);
  });

  it('"Sending video" and "Camera in use" come from the local track, never from presence (S5)', async () => {
    const t = await joined();
    // Presence says this person holds a camera claim (another device's, or one
    // displaced): this page sends nothing, and says so.
    t.client.presence(cameraPresence([7, 8]), voicePresenceV2Schema);
    expect(t.client.snapshot().cameraTrack).toBe('none');
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.camState = 'captured';
    room.events?.onCameraChanged();
    expect(t.client.snapshot().cameraTrack).toBe('captured');
    room.camState = 'none';
    room.events?.onCameraChanged();
    t.client.presence(cameraPresence([7]), voicePresenceV2Schema);
    expect(t.client.snapshot().cameraTrack).toBe('none');
  });

  it('receives only the cameras of others presence shows holding a claim', async () => {
    const t = await joined();
    t.client.presence(cameraPresence([7, 8]), voicePresenceV2Schema);
    expect(t.rooms[0]?.claimedSets.at(-1)).toEqual([8]);
    t.client.presence(cameraPresence([]), voicePresenceV2Schema);
    expect(t.rooms[0]?.claimedSets.at(-1)).toEqual([]);
  });

  it('Show video and Hide video subscribe and let go; nothing opens the view by itself (O8)', async () => {
    const t = await joined();
    t.client.presence(cameraPresence([8]), voicePresenceV2Schema);
    expect(t.client.snapshot().viewing).toBe(false);
    t.client.viewVideo(true);
    t.client.viewVideo(false);
    expect(t.rooms[0]?.viewings).toEqual([false, true, false]);
  });

  it('mute, deafen and stopping a share leave the camera as it is (§7.6)', async () => {
    const t = await cameraOn();
    t.client.setMuted(true);
    t.client.setDeafened(true);
    t.client.startShare();
    await settle();
    t.client.stopShare();
    await settle();
    expect(t.camLog).not.toContain('stop camera');
    expect(t.client.snapshot()).toMatchObject({ camera: { kind: 'sending' }, cameraTrack: 'published' });
  });

  it('the button, off: the capture stops, then DELETE names the claim', async () => {
    const t = await cameraOn();
    t.camLog.length = 0;
    await t.client.stopCamera();
    expect(t.camLog).toEqual(['stop camera', `DELETE general ${named}`]);
    expect(t.client.snapshot().cameraTrack).toBe('none');
  });

  it('leaving (and so signing out) stops the capture and releases the claim before the room is closed', async () => {
    const t = await cameraOn();
    t.camLog.length = 0;
    await t.client.leave();
    expect(t.camLog).toEqual(['stop camera', `DELETE general ${named}`, 'close']);
    expect(t.client.snapshot()).toMatchObject({ viewing: false, cameraTrack: 'none' });
  });

  it('a change of channel releases the camera before the next session is asked for', async () => {
    const t = await cameraOn();
    t.camLog.length = 0;
    await t.client.leave();
    t.client.join('random');
    await settle();
    expect(t.camLog).toEqual(['stop camera', `DELETE general ${named}`, 'close', 'session random']);
    // Off on joining: nothing is captured or claimed in the new channel.
    expect(t.client.snapshot().camera).toEqual({ kind: 'off', ended: null });
  });

  it('a signed-out report stops and releases the camera with the connection', async () => {
    const t = setup([okSession()], ['unauthorized']);
    await cameraOn(t);
    t.camLog.length = 0;
    t.client.press();
    await settle();
    t.clock.advance(reportWait);
    await settle();
    expect(t.camLog.slice(0, 2)).toEqual(['stop camera', 'close']);
    expect(t.camLog).toContain(`DELETE general ${named}`);
    expect(t.client.snapshot().phase).toBe('stopped');
  });

  it.each([
    ['duplicate_identity', false],
    ['participant_removed', true],
  ] as const)('%s stops the capture before anything else (S5); released by name: %s', async (cause, released) => {
    const t = setup([okSession(), okSession()]);
    await cameraOn(t);
    t.camLog.length = 0;
    t.rooms[0]?.events?.onDisconnected(cause);
    await settle();
    t.clock.advance(1000);
    await settle();
    expect(t.camLog.slice(0, 2)).toEqual(['stop camera', 'close']);
    // Displaced, the claim is the other device's now, and ends idle there.
    expect(t.camLog.includes(`DELETE general ${named}`)).toBe(released);
    // The capture is not carried to the next connection, if there is one.
    expect(t.camLog.filter((l) => l.startsWith('POST') || l.startsWith('adopt'))).toEqual([]);
    expect(t.client.snapshot().cameraTrack).toBe('none');
  });

  it('a deleted room is the renewal once presence says rotated: the next connection adopts the capture with a POST naming the ended claim', async () => {
    const adopted: CameraClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:00:40.000Z' } };
    const t = setup([okSession(), okSession()], [], 0, false, undefined, undefined, undefined, undefined, { answers: [cameraGranted, adopted] });
    await cameraOn(t);
    t.camLog.length = 0;
    t.client.presence(cameraPresence([], { reason: 'rotated', started_at: cameraStarted, ended_at: '2026-10-16T00:00:30.000Z' }), voicePresenceV2Schema);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    expect(t.camLog).toEqual(['keep camera', 'close', 'session general', `POST general ${named}`, 'adopt camera', 'grant', 'publish camera']);
    expect(t.client.snapshot()).toMatchObject({ camera: { kind: 'sending' }, cameraTrack: 'published' });
  });

  it('a deleted room presence never says was renewed is stopped and released (S5)', async () => {
    const t = setup([okSession(), okSession()]);
    await cameraOn(t);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    t.clock.advance(5000);
    await settle();
    expect(t.camLog).toContain('stop kept camera');
    expect(t.camLog).toContain(`DELETE general ${named}`);
    expect(t.camLog.filter((l) => l.startsWith('POST'))).toEqual(['POST general']);
    expect(t.client.snapshot().cameraTrack).toBe('none');
  });

  it('a refused next session stops and releases a capture held for it (S5)', async () => {
    const t = setup([okSession(), { ok: false, failure: 'invalid', status: 404, code: 'channel_not_found' }]);
    await cameraOn(t);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    t.client.presence(cameraPresence([], { reason: 'rotated', started_at: cameraStarted, ended_at: '2026-10-16T00:00:30.000Z' }), voicePresenceV2Schema);
    await settle();
    expect(t.camLog).toContain('stop kept camera');
    expect(t.camLog.filter((l) => l.startsWith('POST'))).toEqual(['POST general']);
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', cameraTrack: 'none' });
  });

  it('a full reconnect while holding the capture names the claim; stale stops it and says so', async () => {
    const stale: CameraClaimResult = { ok: false, failure: 'invalid', status: 409, code: 'voice_camera_stale' };
    const t = setup([okSession(), okSession()], [], 0, false, undefined, undefined, undefined, undefined, { answers: [cameraGranted, stale] });
    await cameraOn(t);
    t.rooms[0]?.events?.onDisconnected('lost');
    await settle();
    t.clock.advance(2000);
    await settle();
    expect(t.camLog.filter((l) => l.startsWith('POST'))).toEqual(['POST general', `POST general ${named}`]);
    expect(t.camLog).toContain('stop kept camera');
    expect(t.client.snapshot().camera).toEqual({ kind: 'failed', reason: 'stale' });
  });

  it("the SDK's reconnect names the claim", async () => {
    const t = await cameraOn();
    t.rooms[0]?.events?.onReconnecting();
    t.rooms[0]?.events?.onReconnected();
    await settle();
    expect(t.camLog.filter((l) => l.startsWith('POST'))).toEqual(['POST general', `POST general ${named}`]);
  });

  it('camera_ended for any reason but rotated stops the capture and claims nothing again', async () => {
    const t = setup([okSession(), okSession()]);
    await cameraOn(t);
    t.client.presence(cameraPresence([], { reason: 'operator', started_at: cameraStarted, ended_at: '2026-10-16T00:00:30.000Z' }), voicePresenceV2Schema);
    await settle();
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    expect(t.camLog.filter((l) => l.startsWith('POST'))).toEqual(['POST general']);
    expect(t.client.snapshot().camera).toEqual({ kind: 'off', ended: 'operator' });
  });

  it('the room renewed while sending: "Camera in use" for as long as the capture is held, never "none" (S5)', async () => {
    const t = setup([okSession(), okSession()]);
    await cameraOn(t);
    // Every state the page is told of, not only the last.
    const seen: string[] = [];
    t.client.subscribe(() => {
      seen.push(t.client.snapshot().cameraTrack);
    });
    t.client.presence(cameraPresence([], { reason: 'rotated', started_at: cameraStarted, ended_at: '2026-10-16T00:00:30.000Z' }), voicePresenceV2Schema);
    expect(t.client.snapshot()).toMatchObject({ camera: { kind: 'resuming' }, cameraTrack: 'captured' });
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    expect(t.client.snapshot().cameraTrack).toBe('captured');
    expect(seen.length).toBeGreaterThan(0);
    expect(seen.filter((s) => s === 'none')).toEqual([]);
  });

  it('the call view opens once the capture is given, and not for a camera refused (O8)', async () => {
    const t = setup([okSession()], [], 0, false, (room) => {
      room.captureError = new DOMException('no', 'NotAllowedError');
    });
    await cameraOn(t);
    expect(t.client.snapshot()).toMatchObject({ camera: { kind: 'failed', reason: 'blocked' }, viewing: false });
    expect(t.rooms[0]?.viewings).toEqual([false]);
  });

  it('the microphone and the camera are independent: a microphone lost leaves the camera, and the camera lost leaves the microphone', async () => {
    const t = await cameraOn();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.events?.onMicrophoneLost();
    await settle();
    expect(t.client.snapshot()).toMatchObject({ missing: true, camera: { kind: 'sending' } });
    room.events?.onCameraEnded('device');
    await settle();
    expect(t.client.snapshot().camera).toEqual({ kind: 'failed', reason: 'disconnected' });
    expect(t.client.snapshot().phase).toBe('connected');
  });
});

describe('the camera chosen (N7)', () => {
  const desk: Camera = { id: 'old-id', label: 'Desk camera' };
  it('is found again by its name when exactly one camera carries it, and captured exactly', async () => {
    const t = setup([okSession()], [], 0, false, (room) => {
      room.cameraList = [{ id: 'new-id', label: 'Desk camera' }, { id: 'cam-2', label: 'Laptop camera' }];
    }, undefined, undefined, undefined, { choice: desk });
    await cameraOn(t);
    expect(t.camLog[1]).toBe('capture new-id');
    expect(t.client.snapshot().cameraChoice).toEqual({ id: 'new-id', label: 'Desk camera' });
  });

  it.each([
    ['two cameras of its name', [{ id: 'a', label: 'Desk camera' }, { id: 'b', label: 'Desk camera' }]],
    ['none', [{ id: 'default', label: 'Default camera' }, { id: 'cam-2', label: 'Laptop camera' }]],
  ])('with %s, is not connected: nothing is captured, never the default', async (_what, list) => {
    const t = setup([okSession()], [], 0, false, (room) => {
      room.cameraList = list;
    }, undefined, undefined, undefined, { choice: desk });
    await cameraOn(t);
    expect(t.camLog.filter((l) => !l.startsWith('session'))).toEqual([]);
    expect(t.client.snapshot().camera).toEqual({ kind: 'failed', reason: 'not_connected' });
  });

  it('a camera chosen while on that cannot be had stops and releases the camera, and takes no other', async () => {
    const t = await cameraOn();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.switchError = new DOMException('gone', 'OverconstrainedError');
    await t.client.chooseCamera({ id: 'cam-2', label: 'Laptop camera' });
    await settle();
    expect(t.camLog.slice(-2)).toEqual(['switch cam-2', `DELETE general ${named}`]);
    expect(t.client.snapshot().camera).toEqual({ kind: 'failed', reason: 'not_connected' });
    expect(t.camLog.filter((l) => l.startsWith('capture'))).toEqual(['capture browser']);
  });

  it('a switch that fails after the camera was turned off and on again leaves the new camera alone', async () => {
    const t = setup([okSession()], [], 0, false, undefined, undefined, undefined, undefined, { answers: [cameraGranted, { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:00:09.000Z' } }] });
    await cameraOn(t);
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.holdSwitchCamera = true;
    const choosing = t.client.chooseCamera({ id: 'cam-2', label: 'Laptop camera' });
    await settle();
    await t.client.stopCamera();
    await t.client.startCamera();
    await settle();
    expect(t.client.snapshot().camera).toEqual({ kind: 'sending' });
    t.camLog.length = 0;
    room.failHeldSwitch?.(new DOMException('superseded', 'OverconstrainedError'));
    await choosing;
    await settle();
    expect(t.client.snapshot()).toMatchObject({ camera: { kind: 'sending' }, cameraTrack: 'published' });
    expect(t.camLog).toEqual([]);
  });

  it('leaving forgets who holds a camera claim: the next connection receives nobody until presence says', async () => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    t.client.presence(cameraPresence([8]), voicePresenceV2Schema);
    await t.client.leave();
    t.client.join('general');
    await settle();
    expect(t.rooms[1]?.claimedSets[0]).toEqual([]);
  });

  it('a choice not connected is said through the camera, and joining again forgets it', async () => {
    const t = setup([okSession(), okSession()], [], 0, false, (room) => {
      room.cameraList = [{ id: 'cam-2', label: 'Laptop camera' }];
    }, undefined, undefined, undefined, { choice: desk });
    await cameraOn(t);
    expect(t.client.snapshot().camera).toEqual({ kind: 'failed', reason: 'not_connected' });
    await t.client.leave();
    t.client.join('random');
    await settle();
    expect(t.client.snapshot().camera).toEqual({ kind: 'off', ended: null });
  });

  it('is found again under a new id when the cameras are read: at a connection, and when devices change', async () => {
    let list: readonly Camera[] = [{ id: 'cam-2', label: 'Laptop camera' }];
    const t = setup([okSession()], [], 0, false, (room) => {
      room.cameras = () => Promise.resolve(list);
    }, undefined, undefined, undefined, { choice: desk });
    await joined(t);
    expect(t.client.snapshot().cameraChoice).toEqual(desk);
    expect(t.client.snapshot().cameras).toEqual(list);
    list = [...list, { id: 'plugged-in', label: 'Desk camera' }];
    t.rooms[0]?.events?.onDevicesChanged();
    await settle();
    expect(t.client.snapshot().cameras).toEqual(list);
    expect(t.client.snapshot().cameraChoice).toEqual({ id: 'plugged-in', label: 'Desk camera' });
  });

  it('cameraToUse finds the choice again before a test capture, and says false when it is not connected', async () => {
    const t = setup([okSession()], [], 0, false, (room) => {
      room.cameraList = [{ id: 'renamed', label: 'Desk camera' }];
    }, undefined, undefined, undefined, { choice: desk });
    await joined(t);
    expect(await t.client.cameraToUse()).toBe('renamed');
    const u = setup([okSession()], [], 0, false, (room) => {
      room.cameraList = [];
    }, undefined, undefined, undefined, { choice: desk });
    await joined(u);
    expect(await u.client.cameraToUse()).toBe(false);
  });

  it('a camera chosen before the camera is published is switched to once, by the start itself, before the publish', async () => {
    const t = setup([okSession(), okSession()]);
    await cameraOn(t);
    t.rooms[0]?.events?.onDisconnected('lost');
    await settle();
    expect(t.client.snapshot().camera).toEqual({ kind: 'resuming' });
    await t.client.chooseCamera({ id: 'cam-2', label: 'Laptop camera' });
    // Not switched here: nothing is captured on any room now.
    expect(t.camLog.filter((l) => l.startsWith('switch'))).toEqual([]);
    t.clock.advance(2000);
    await settle();
    const after = t.camLog.slice(t.camLog.indexOf('adopt camera'));
    expect(after).toEqual(['adopt camera', 'switch cam-2', 'grant', 'publish camera']);
  });

  it('a camera chosen while on moves the capture to it, exactly', async () => {
    const t = await cameraOn();
    await t.client.chooseCamera({ id: 'cam-2', label: 'Laptop camera' });
    expect(t.camLog.at(-1)).toBe('switch cam-2');
    expect(t.client.snapshot().cameraChoice).toEqual({ id: 'cam-2', label: 'Laptop camera' });
  });
});

// A hidden page on a phone (design §8, ADR-015 O9): the page calls pageHidden
// (useVoice.ts decides when), and the camera ends as the button ends it, from
// every step of its start.
describe('the page hidden on a phone', () => {
  type Step = 'capturing' | 'claiming' | 'granted-waiting' | 'publishing' | 'sending';
  const holds = { capturing: 'capture', 'granted-waiting': 'grant', publishing: 'publish' } as const;

  // Starts the camera and stops it at the step, with that step under way.
  async function reach(step: Step) {
    const t = setup(undefined, undefined, 0, false, undefined, undefined, undefined, undefined, { holdClaims: step === 'claiming' });
    await joined(t);
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    if (step !== 'claiming' && step !== 'sending') room.hold = holds[step];
    void t.client.startCamera('phone');
    await settle();
    expect(t.client.snapshot().camera.kind).toBe(step);
    return { t, room };
  }

  it.each(['capturing', 'claiming', 'granted-waiting', 'publishing', 'sending'] as const)('ends the start or the camera from %s: stopped, nothing published, the claim released by name', async (step) => {
    const { t, room } = await reach(step);
    const published = t.camLog.filter((l) => l === 'publish camera').length;
    t.client.pageHidden();
    // What was under way still comes, and finds the start over.
    room.letGo();
    t.claimsWaiting.shift()?.();
    await settle();
    expect(t.client.snapshot()).toMatchObject({ camera: { kind: 'off', ended: 'self' }, cameraTrack: 'none' });
    expect(room.cameraTrack()).toBe('none');
    expect(t.camLog.filter((l) => l === 'publish camera')).toHaveLength(published);
    const released = t.camLog.filter((l) => l.startsWith('DELETE'));
    // A start still asking the browser has claimed nothing: nothing to name.
    expect(released).toEqual(step === 'capturing' ? [] : [`DELETE general ${named}`]);
    expect(t.camLog.filter((l) => l.startsWith('POST'))).toHaveLength(step === 'capturing' ? 0 : 1);
    // Once the stop is over there is nothing left to stop or restart.
    t.camLog.length = 0;
    await settle();
    expect(t.camLog).toEqual([]);
  });

  it('a stop from sending is the button\'s: the capture stops, then DELETE names the claim', async () => {
    const { t } = await reach('sending');
    t.camLog.length = 0;
    t.client.pageHidden();
    await settle();
    expect(t.camLog).toEqual(['stop camera', `DELETE general ${named}`]);
  });

  it('showing the page again starts nothing: only the button does', async () => {
    const { t } = await reach('sending');
    t.client.pageHidden();
    await settle();
    t.camLog.length = 0;
    t.client.viewVideo(true);
    await settle();
    t.clock.advance(60_000);
    await settle();
    expect(t.camLog).toEqual([]);
    expect(t.client.snapshot().camera).toEqual({ kind: 'off', ended: 'self' });
  });

  it('with the camera off, does nothing', async () => {
    const t = await joined();
    t.client.pageHidden();
    await settle();
    expect(t.camLog.filter((l) => !l.startsWith('session'))).toEqual([]);
    expect(t.client.snapshot().camera).toEqual({ kind: 'off', ended: null });
  });

  it('a start that was still choosing its camera when the page was hidden captures nothing', async () => {
    const t = setup(undefined, undefined, 0, false, undefined, undefined, undefined, undefined, { choice: { id: 'cam-2', label: 'Laptop camera' } });
    await joined(t);
    // The camera chosen is looked for first (cameraToUse); hidden meanwhile.
    const starting = t.client.startCamera('phone');
    t.client.pageHidden();
    await starting;
    await settle();
    expect(t.camLog.filter((l) => !l.startsWith('session'))).toEqual([]);
    expect(t.client.snapshot().camera).toEqual({ kind: 'off', ended: null });
    // The button, pressed again, starts.
    await t.client.startCamera('phone');
    await settle();
    expect(t.client.snapshot().camera.kind).toBe('sending');
  });

  it('the camera starts with the profile the button gave, and the desktop\'s without one', async () => {
    const t = await joined();
    await t.client.startCamera('phone');
    await settle();
    expect(t.rooms[0]?.profiles).toEqual(['phone']);
    await t.client.stopCamera();
    await t.client.startCamera();
    await settle();
    expect(t.rooms[0]?.profiles).toEqual(['phone', 'desktop']);
  });
});

// The open microphone on a phone page hidden (issue #2877): muted at once,
// and muted still when the page shows again, until the person unmutes.
describe('the open microphone, the page hidden on a phone', () => {
  async function speaking(t = setup()) {
    await joined(t);
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    t.client.setMode('open');
    room.levelNow = 0.5;
    t.clock.advance(levelEvery);
    await settle();
    expect(t.client.snapshot().transmitting).toBe(true);
    return { t, room };
  }

  it('is muted, and sending stops', async () => {
    const { t, room } = await speaking();
    t.client.muteHidden();
    await settle();
    expect(t.client.snapshot()).toMatchObject({ muted: true, mutedOnHide: true, talking: false, transmitting: false });
    expect(room.sending.at(-1)).toBe(false);
    expect(t.reports).toEqual(['started', 'stopped']);
  });

  it('stays muted when the page shows again, however loud: nothing unmutes it but the person', async () => {
    const { t, room } = await speaking();
    t.client.muteHidden();
    await settle();
    // The page shows again: nothing is called, and speech opens nothing.
    room.levelNow = 1;
    t.clock.advance(60_000);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ muted: true, mutedOnHide: true, talking: false, transmitting: false });
    expect(t.reports).toEqual(['started', 'stopped']);
    // Unmute: the reason goes, and the open microphone hears again.
    t.client.setMuted(false);
    t.clock.advance(levelEvery);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ muted: false, mutedOnHide: false, transmitting: true });
  });

  it('a person who mutes again owns the mute: the reason goes', async () => {
    const { t } = await speaking();
    t.client.muteHidden();
    t.client.setMuted(true);
    expect(t.client.snapshot()).toMatchObject({ muted: true, mutedOnHide: false });
  });

  it('already muted, gives no reason: the mute was the person\'s', async () => {
    const t = await joined();
    t.client.setMode('open');
    t.client.setMuted(true);
    t.client.muteHidden();
    expect(t.client.snapshot()).toMatchObject({ muted: true, mutedOnHide: false });
  });

  it('in push to talk mutes nothing: lost shuts the gate there', async () => {
    const t = await joined();
    t.client.muteHidden();
    expect(t.client.snapshot()).toMatchObject({ mode: 'ptt', muted: false, mutedOnHide: false });
  });

  it('out of voice mutes nothing; once the page shows again, the next join is not muted', async () => {
    const t = setup();
    t.client.setMode('open');
    t.client.muteHidden();
    expect(t.client.snapshot()).toMatchObject({ muted: false, mutedOnHide: false });
    t.client.pageShown();
    t.client.join('general');
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', muted: false, mutedOnHide: false });
  });

  // Loud enough to open the gate, for long enough.
  async function loud(t: ReturnType<typeof setup>, room: StubRoom | undefined) {
    if (room === undefined) throw new Error('no room');
    room.levelNow = 1;
    t.clock.advance(levelEvery * 4);
    await settle();
  }
  const mutedNothingSent = { phase: 'connected', muted: true, mutedOnHide: true, talking: false, transmitting: false };

  it('a hide while a first join connects mutes', async () => {
    const t = setup();
    t.client.setMode('open');
    t.client.join('general');
    expect(t.client.snapshot().phase).toBe('connecting');
    t.client.muteHidden();
    await settle();
    await loud(t, t.rooms[0]);
    expect(t.client.snapshot()).toMatchObject(mutedNothingSent);
    expect(t.rooms[0]?.sending).toEqual([]);
  });

  // The security review of #2885: listenOnly was left set by the stay
  // before, until the next grant said otherwise.
  it.each([
    ['a viewer stay', (t: ReturnType<typeof setup>) => { t.client.join('general', { watchOnly: true, beside: true }); }, () => setup([okSession()])],
    ['a listen-only stay', (t: ReturnType<typeof setup>) => { t.client.join('general'); }, () => setup([okSession(false), okSession()])],
  ])('after %s, a hide while the next join connects mutes', async (_what, stay, make) => {
    const t = make();
    t.client.setMode('open');
    stay(t);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', listenOnly: true });
    await t.client.leave();
    await settle();
    t.client.join('general');
    expect(t.client.snapshot()).toMatchObject({ phase: 'connecting', listenOnly: false });
    t.client.muteHidden();
    await settle();
    await loud(t, t.rooms[1]);
    expect(t.client.snapshot()).toMatchObject(mutedNothingSent);
    expect(t.rooms[1]?.sending).toEqual([]);
  });

  it('after a viewer stay, a hide in the next join\'s retry wait mutes', async () => {
    const t = setup([okSession(), okSession()], [], 0, false, (room, index) => { room.connectError = index === 1; });
    t.client.setMode('open');
    t.client.join('general', { watchOnly: true, beside: true });
    await settle();
    await t.client.leave();
    await settle();
    t.client.join('general');
    await settle();
    expect(t.client.snapshot().phase).toBe('unavailable');
    t.client.muteHidden();
    t.clock.advance(1000);
    await settle();
    await loud(t, t.rooms[2]);
    expect(t.client.snapshot()).toMatchObject(mutedNothingSent);
    expect(t.rooms[2]?.sending).toEqual([]);
  });

  // While the page stays hidden, whatever makes the open microphone live
  // mutes it then.
  it('a join that lands while the page is hidden is muted', async () => {
    const t = setup();
    t.client.setMode('open');
    t.client.muteHidden();
    t.client.join('general');
    await settle();
    await loud(t, t.rooms[0]);
    expect(t.client.snapshot()).toMatchObject(mutedNothingSent);
    expect(t.rooms[0]?.sending).toEqual([]);
  });

  it('push to talk set to the open microphone while hidden is muted; once shown, it is not', async () => {
    const t = await joined();
    t.client.muteHidden();
    expect(t.client.snapshot()).toMatchObject({ muted: false, mutedOnHide: false });
    t.client.setMode('open');
    expect(t.client.snapshot()).toMatchObject({ muted: true, mutedOnHide: true });
    t.client.setMuted(false);
    t.client.setMode('ptt');
    t.client.pageShown();
    t.client.setMode('open');
    expect(t.client.snapshot()).toMatchObject({ muted: false, mutedOnHide: false });
  });

  // A renewal makes a new connection; the hide that is over does not mute it.
  it.each([
    ['shown, then unmuted', true],
    ['unmuted with no shown event: the click proves the page is in sight', false],
  ])('a hide that is over does not mute a new connection: %s', async (_what, shown) => {
    const { t } = await speaking(setup([okSession(), okSession()]));
    t.client.muteHidden();
    if (shown) t.client.pageShown();
    t.client.setMuted(false);
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    t.clock.advance(1000);
    await settle();
    expect(t.rooms).toHaveLength(2);
    await loud(t, t.rooms[1]);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', muted: false, mutedOnHide: false, transmitting: true });
  });

  it('Use microphone while hidden, from watch only, is muted', async () => {
    const t = setup();
    t.client.setMode('open');
    t.client.join('general', { watchOnly: true });
    await settle();
    t.client.muteHidden();
    expect(t.client.snapshot()).toMatchObject({ muted: false, watchOnly: true });
    await t.client.useMicrophone();
    await settle();
    await loud(t, t.rooms[0]);
    expect(t.client.snapshot()).toMatchObject({ ...mutedNothingSent, watchOnly: false });
    expect(t.rooms[0]?.sending).toEqual([]);
  });

  it('in the desktop app mutes nothing', async () => {
    const t = setup(undefined, undefined, 0, false, undefined, undefined, undefined, undefined, undefined, [], (order) => nativeCompanion(order).env);
    const { t: same } = await speaking(t);
    same.client.muteHidden();
    await settle();
    expect(same.client.snapshot()).toMatchObject({ muted: false, mutedOnHide: false, transmitting: true });
  });

  it('in the wait before a retry is muted, and the rejoin publishes nothing', async () => {
    const { t } = await speaking(setup([okSession(), okSession()]));
    t.rooms[0]?.events?.onDisconnected('lost');
    expect(t.client.snapshot().phase).toBe('unavailable');
    t.client.muteHidden();
    t.clock.advance(1000);
    await settle();
    const room = t.rooms[1];
    if (room === undefined) throw new Error('no second room');
    room.levelNow = 1;
    t.clock.advance(levelEvery * 4);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', muted: true, mutedOnHide: true, transmitting: false });
    expect(room.sending).toEqual([]);
  });

  it('while the SDK reconnects is muted, and stays muted once it is back', async () => {
    const { t, room } = await speaking();
    room.events?.onReconnecting();
    t.client.muteHidden();
    room.events?.onReconnected();
    room.levelNow = 1;
    t.clock.advance(levelEvery * 4);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', muted: true, mutedOnHide: true, transmitting: false });
    expect(room.sending.at(-1)).toBe(false);
  });

  it('stays muted, with its reason, through a leave and a rejoin', async () => {
    const { t } = await speaking(setup([okSession(), okSession()]));
    t.client.muteHidden();
    await t.client.leave();
    await settle();
    t.client.join('general');
    await settle();
    const room = t.rooms[1];
    if (room === undefined) throw new Error('no second room');
    room.levelNow = 1;
    t.clock.advance(levelEvery * 4);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', muted: true, mutedOnHide: true, transmitting: false });
    expect(room.sending).toEqual([]);
  });

  it.each([
    ['listen only', (t: ReturnType<typeof setup>) => { t.client.join('general'); }, () => setup([okSession(false)])],
    ['watch only', (t: ReturnType<typeof setup>) => { t.client.join('general', { watchOnly: true }); }, () => setup()],
    ['the viewer', (t: ReturnType<typeof setup>) => { t.client.join('general', { watchOnly: true, beside: true }); }, () => setup()],
  ])('%s, with no microphone, mutes nothing', async (_what, join, make) => {
    const t = make();
    t.client.setMode('open');
    join(t);
    await settle();
    expect(t.client.snapshot().phase).toBe('connected');
    t.client.muteHidden();
    expect(t.client.snapshot()).toMatchObject({ muted: false, mutedOnHide: false });
  });
});

describe('the video shown here', () => {
  it('is told to every room, and to the next connection as it was left', async () => {
    const t = setup([okSession(), okSession()]);
    await joined(t);
    expect(t.rooms[0]?.shownSets).toEqual([true]);
    t.client.showVideo(false);
    expect(t.rooms[0]?.shownSets).toEqual([true, false]);
    // The person's choice to view is untouched by it.
    t.client.viewVideo(true);
    expect(t.client.snapshot().viewing).toBe(true);
    t.rooms[0]?.events?.onDisconnected('lost');
    await settle();
    t.clock.advance(60_000);
    await settle();
    expect(t.rooms[1]?.shownSets[0]).toBe(false);
    t.client.showVideo(true);
    expect(t.rooms[1]?.shownSets.at(-1)).toBe(true);
    expect(t.client.snapshot().viewing).toBe(true);
  });

  it('leaves the person\'s own camera sending', async () => {
    const t = await cameraOn();
    t.camLog.length = 0;
    t.client.showVideo(false);
    await settle();
    expect(t.camLog).toEqual([]);
    expect(t.client.snapshot()).toMatchObject({ camera: { kind: 'sending' }, cameraTrack: 'published' });
  });
});

// Issue #936: Watch only beside the person's own voice in another client
// (the helper, the TUI) connects as the viewer, p<id>.view, and never asks
// for the person's own session, which would displace that client (unless
// conchd says that voice is gone: issue #1340).
describe('watching beside voice in another client', () => {
  it('asks for the viewer grant, never the session, and connects with the viewer token and no publish', async () => {
    const t = setup();
    t.client.join('general', { watchOnly: true, beside: true });
    await settle();
    expect(t.viewerLog).toEqual(['POST general publish=none']);
    expect(t.asked).toEqual([]);
    expect(t.rooms[0]?.connectArgs).toEqual({ url: 'wss://lk.example', token: viewerToken, roomName, publish: false });
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', watchOnly: true, viewer: true, listenOnly: true });
  });

  it('keeps the token and the room name out of its state', async () => {
    const t = setup();
    t.client.join('general', { watchOnly: true, beside: true });
    await settle();
    expect(JSON.stringify({ ...t.client.snapshot(), speaking: [...t.client.snapshot().speaking] })).not.toMatch(/secret/);
  });

  it('leaving removes the viewer with DELETE ?publish=none and closes the room', async () => {
    const t = setup();
    t.client.join('general', { watchOnly: true, beside: true });
    await settle();
    await t.client.leave();
    expect(t.viewerLog).toEqual(['POST general publish=none', 'DELETE general publish=none']);
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.client.snapshot().phase).toBe('idle');
  });

  it('Use microphone does nothing: a viewer publishes nothing', async () => {
    const t = setup();
    t.client.join('general', { watchOnly: true, beside: true });
    await settle();
    await t.client.useMicrophone();
    expect(t.rooms[0]?.calls).not.toContain('microphone');
    expect(t.client.snapshot()).toMatchObject({ watchOnly: true, viewer: true });
  });

  it('watch only without a voice elsewhere is the person’s own session, unchanged', async () => {
    const t = setup();
    t.client.join('general', { watchOnly: true });
    await settle();
    expect(t.asked).toEqual(['general']);
    expect(t.viewerLog).toEqual([]);
    expect(t.client.snapshot().viewer).toBe(false);
    await t.client.leave();
    expect(t.viewerLog).toEqual([]);
  });

  it('a full join is the person’s own session, unchanged, even if beside is passed', async () => {
    const t = setup();
    t.client.join('general', { beside: true });
    await settle();
    expect(t.asked).toEqual(['general']);
    expect(t.viewerLog).toEqual([]);
    expect(t.rooms[0]?.connectArgs?.publish).toBe(true);
  });

  const refused = (status: number, code?: string): VoiceViewerResult => ({ ok: false, failure: 'invalid', status, ...(code === undefined ? {} : { code }) });
  it.each([
    ['404 is a channel you are not in', refused(404, 'channel_not_found'), 'You are not a member of this channel'],
    ['503 voice_unavailable is voice that cannot be reached', refused(503, 'voice_unavailable'), 'Voice is unavailable right now. Try again in a moment.'],
    ['voice_not_configured', refused(503, 'voice_not_configured'), 'Voice is not set up on this server'],
    ['a 500', refused(500), 'The server would not let you watch. Try again in a moment.'],
  ])('%s: stops, says so in plain words, and asks once', async (_name, answer, why) => {
    const t = setup([], [], 0, false, undefined, undefined, undefined, undefined, undefined, [answer]);
    t.client.join('general', { watchOnly: true, beside: true });
    await settle();
    t.clock.advance(120_000);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why });
    expect(t.viewerLog).toEqual(['POST general publish=none']);
    expect(t.asked).toEqual([]);
    expect(t.rooms).toHaveLength(0);
  });

  // Issue #1340: presence lingers after a page closed, so the viewer grant can
  // find no voice of the person's. Then it is a plain Watch only.
  it('voice_no_session on the viewer grant falls back to a plain Watch only, once', async () => {
    const t = setup([okSession()], [], 0, false, undefined, undefined, undefined, undefined, undefined, [refused(409, 'voice_no_session')]);
    t.client.join('general', { watchOnly: true, beside: true });
    await settle();
    expect(t.viewerLog).toEqual(['POST general publish=none']);
    expect(t.asked).toEqual(['general']);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', watchOnly: true, viewer: false });
    expect(t.rooms[0]?.connectArgs?.publish).toBe(false);
  });

  it('any other viewer refusal never falls back to the person’s own session', async () => {
    const t = setup([okSession()], [], 0, false, undefined, undefined, undefined, undefined, undefined, [refused(503, 'voice_unavailable')]);
    t.client.join('general', { watchOnly: true, beside: true });
    await settle();
    t.clock.advance(120_000);
    await settle();
    expect(t.asked).toEqual([]);
  });

  it('an answer that never came is retried, as a session’s is', async () => {
    const t = setup([], [], 0, false, undefined, undefined, undefined, undefined, undefined, [{ ok: false, failure: 'network' }]);
    t.client.join('general', { watchOnly: true, beside: true });
    await settle();
    expect(t.client.snapshot().phase).toBe('unavailable');
    t.clock.advance(60_000);
    await settle();
    expect(t.client.snapshot().phase).toBe('connected');
    expect(t.viewerLog).toEqual(['POST general publish=none', 'POST general publish=none']);
    expect(t.asked).toEqual([]);
  });
});

// ---- the desktop's screen companion (issue #1581, D4-04 of #772)

const companionToken = 'companion-token-secret-value';
const grantOk: CompanionGrantResult = {
  ok: true,
  grant: { livekitUrl: 'wss://lk.example', token: companionToken, identity: 'p7.screen', expiresAt: '2026-10-16T00:00:15.000Z' },
};

// The native voice's companion, recorded: what main was asked, in order with
// the room's and conchd's, main's end, and the helper's deafen.
function nativeCompanion(order: string[], answers: CompanionGrantResult[] = []) {
  const ends = new Set<(reason: CompanionEndReason) => void>();
  const captureStops = new Set<() => void>();
  const deafs = new Set<() => void>();
  // held is main's record of a grant: like the real main, it refuses another
  // grant (elsewhere) until end clears it.
  const state = { deaf: false, grants: [] as string[], calls: [] as string[], arms: 0, armRejects: false, endCalls: 0, held: false, whys: [] as (CompanionPageEnd | undefined)[] };
  const env: CompanionEnv = {
    arm: () => {
      state.arms++;
      state.calls.push('arm');
      return state.armRejects ? Promise.reject(new Error('refused')) : Promise.resolve(true);
    },
    grant: (channel) => {
      state.calls.push('grant');
      order.push(`grant ${channel}`);
      state.grants.push(channel);
      if (state.held) return Promise.resolve({ ok: false, error: 'elsewhere' });
      const answer = answers.shift() ?? grantOk;
      if (answer.ok) state.held = true;
      return Promise.resolve(answer);
    },
    end: (why) => {
      order.push('end');
      state.endCalls++;
      state.whys.push(why);
      state.held = false;
      return Promise.resolve(true);
    },
    onEnd: (listener) => {
      ends.add(listener);
      return () => {
        ends.delete(listener);
      };
    },
    onStopCapture: (listener) => {
      captureStops.add(listener);
      return () => {
        captureStops.delete(listener);
      };
    },
    deafened: () => state.deaf,
    onDeafened: (listener) => {
      deafs.add(listener);
      return () => {
        deafs.delete(listener);
      };
    },
  };
  return {
    env,
    state,
    end: (reason: CompanionEndReason) => {
      for (const l of [...ends]) l(reason);
    },
    stopCapture: () => {
      for (const l of [...captureStops]) l();
    },
    deafen: (on: boolean) => {
      state.deaf = on;
      for (const l of [...deafs]) l();
    },
    listening: () => ends.size + captureStops.size + deafs.size,
  };
}

function companionSetup(answers: CompanionGrantResult[] = [], prepare?: (room: StubRoom) => void) {
  const made: ReturnType<typeof nativeCompanion>[] = [];
  const t = setup([], [], 0, false, prepare === undefined ? undefined : (room) => { prepare(room); }, undefined, undefined, undefined, undefined, [], (order) => {
    const native = nativeCompanion(order, answers);
    made.push(native);
    return native.env;
  });
  const native = made[0];
  if (native === undefined) throw new Error('no companion');
  return { ...t, native };
}

describe('the screen companion', () => {
  // Issue #1992: the companion's own end was invisible outside the page (the
  // Windows VM's Watch and Share ended with nothing in main's log).
  describe('why it ends, for main’s log (issue #1992)', () => {
    it('a connection that fails tells main the error’s name and LiveKit’s reason, never its message', async () => {
      const failure = Object.assign(new Error('could not establish signal connection: wss://lk.example/rtc?access_token=secret'), { name: 'ConnectionError', reasonName: 'WebSocket' });
      const t = companionSetup([], (room) => {
        room.connectFailure = failure;
      });
      t.client.watchCompanionStream('general', 9);
      await settle();
      expect(t.native.state.whys).toEqual([{ kind: 'connect-failed', detail: 'ConnectionError:WebSocket' }]);
      expect(JSON.stringify(t.native.state.whys)).not.toContain('secret');
      expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: companionLost });
    });

    it('a connection the page’s CSP refused says so, by directive and scheme alone, even when LiveKit reports the disconnect first', async () => {
      const t = companionSetup([], (room) => {
        const connect = room.connect;
        room.connect = (url, token, roomName, publish, events, audio) => {
          const refused = Object.assign(new Event('securitypolicyviolation'), { effectiveDirective: 'connect-src', blockedURI: 'ws://127.0.0.1:27880/rtc?access_token=secret' });
          document.dispatchEvent(refused);
          events.onDisconnected('lost');
          room.connectError = true;
          return connect(url, token, roomName, publish, events, audio);
        };
      });
      t.client.watchCompanionStream('general', 9);
      await settle();
      expect(t.native.state.whys).toEqual([{ kind: 'insecure-address', detail: 'csp:connect-src:ws' }]);
      expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: companionInsecure });
      // Once the connection has failed, a refusal elsewhere in the page is not
      // the companion's.
      document.dispatchEvent(Object.assign(new Event('securitypolicyviolation'), { effectiveDirective: 'img-src', blockedURI: 'https://x.example' }));
      expect(t.native.state.whys).toHaveLength(1);
    });

    it('an error name main would refuse is left out, so the end itself still reaches main', async () => {
      for (const name of ['My$Error', 'Dotted.Error', 'x'.repeat(70)]) {
        const t = companionSetup([], (room) => {
          room.connectFailure = Object.assign(new Error('boom'), { name });
        });
        t.client.watchCompanionStream('general', 9);
        await settle();
        expect(t.native.state.whys).toEqual([{ kind: 'connect-failed' }]);
      }
    });

    it('only a connect-src refusal is blamed, and one before a connection that was made is forgotten', async () => {
      const t = companionSetup([], (room) => {
        const connect = room.connect;
        room.connect = (url, token, roomName, publish, events, audio) => {
          document.dispatchEvent(Object.assign(new Event('securitypolicyviolation'), { effectiveDirective: 'img-src', blockedURI: 'https://x.example/a.png' }));
          document.dispatchEvent(Object.assign(new Event('securitypolicyviolation'), { effectiveDirective: 'connect-src', blockedURI: 'wss://other.example/' }));
          return connect(url, token, roomName, publish, events, audio);
        };
      });
      t.client.startCompanionShare('general');
      await settle();
      t.rooms[0]?.events?.onDisconnected('lost');
      await settle();
      expect(t.native.state.whys).toEqual([{ kind: 'disconnected', detail: 'lost' }]);
    });

    it('a connection LiveKit ends says the cause, and a Stop with nothing left says left', async () => {
      const t = companionSetup();
      t.client.startCompanionShare('general');
      await settle();
      t.rooms[0]?.events?.onDisconnected('lost');
      await settle();
      expect(t.native.state.whys).toEqual([{ kind: 'disconnected', detail: 'lost' }]);
      t.client.watchCompanionStream('general', 9);
      await settle();
      t.client.watchStream(9, false);
      await settle();
      expect(t.native.state.whys.at(-1)).toEqual({ kind: 'left' });
    });
  });

  // Issue #1992: a dev stack's ws:// LiveKit is refused by the desktop CSP
  // before any request leaves the window, so the Watch tile waited for ever.
  // The CSP is the judge: the refusal is said in words, whether the connect
  // throws first or LiveKit reports a disconnect first.
  it.each([['ws', false], ['http', false], ['ws', true]] as const)('a companion connection the CSP refuses as %s (disconnect reported first: %s) says the address is not secure, and tells main', async (scheme, disconnectFirst) => {
    const t = companionSetup([], (room) => {
      const connect = room.connect;
      room.connect = (url, token, roomName, publish, events, audio) => {
        document.dispatchEvent(Object.assign(new Event('securitypolicyviolation'), { effectiveDirective: 'connect-src', blockedURI: `${scheme}://127.0.0.1:27880/rtc?access_token=secret` }));
        if (disconnectFirst) events.onDisconnected('lost');
        room.connectError = true;
        return connect(url, token, roomName, publish, events, audio);
      };
    });
    t.client.watchCompanionStream('general', 9);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: companionInsecure, watched: new Set() });
    expect(t.native.state.whys).toEqual([{ kind: 'insecure-address', detail: `csp:connect-src:${scheme}` }]);
    expect(JSON.stringify(t.native.state.whys)).not.toContain('secret');
  });

  it('a page outside the desktop CSP connects to a ws:// LiveKit as before (the live tests, a browser)', async () => {
    const t = companionSetup([{ ...grantOk, grant: { ...grantOk.grant, livekitUrl: 'ws://127.0.0.1:27880' } }]);
    t.client.watchCompanionStream('general', 9);
    await settle();
    expect(t.rooms).toHaveLength(1);
    expect(t.native.state.whys).toEqual([]);
  });

  it('a Watch on a companion that stops shows the stream with Watch again, not a picture it will never get (issue #1992)', async () => {
    const t = companionSetup();
    t.client.watchCompanionStream('general', 9);
    await settle();
    expect(t.client.snapshot().watched).toEqual(new Set([9]));
    t.rooms[0]?.events?.onDisconnected('lost');
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: companionLost, watched: new Set(), focusedShare: null, streamTracks: new Map() });
  });

  // Issue #1992: on Windows the grant says capture-unsupported; the Share
  // connected anyway, and its failure's words overtook the right ones.
  it('a Share on a desktop that cannot capture joins no room, says so, and tells main why', async () => {
    const t = companionSetup([{ ...grantOk, grant: { ...grantOk.grant, livekitUrl: 'ws://127.0.0.1:27880' }, shareUnavailable: 'capture-unsupported' }]);
    t.client.startCompanionShare('general');
    await settle();
    await settle();
    expect(t.rooms).toHaveLength(0);
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', why: null, companion: false, companionShareUnavailable: 'capture-unsupported', share: { kind: 'idle' } });
    expect(t.native.state.whys).toEqual([{ kind: 'cannot-share', detail: 'capture-unsupported' }]);
  });

  describe('out of voice (issue #1992)', () => {
    it('a notice from before the leave goes: a lost companion, and a desktop that cannot share', async () => {
      const t = companionSetup([grantOk, { ...grantOk, shareUnavailable: 'capture-unsupported' }]);
      t.client.watchCompanionStream('general', 9);
      await settle();
      t.rooms[0]?.events?.onDisconnected('lost');
      await settle();
      expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: companionLost });
      t.client.outOfVoice();
      expect(t.client.snapshot()).toMatchObject({ phase: 'idle', why: null, companion: false });
      t.client.startCompanionShare('general');
      await settle();
      await settle();
      expect(t.client.snapshot().companionShareUnavailable).toBe('capture-unsupported');
      t.client.outOfVoice();
      expect(t.client.snapshot()).toMatchObject({ phase: 'idle', why: null, companionShareUnavailable: null });
    });

    it('keeps the words main gave for the leave itself, and leaves a live companion to main', async () => {
      const t = companionSetup();
      t.client.watchCompanionStream('general', 9);
      await settle();
      t.client.outOfVoice();
      expect(t.client.snapshot()).toMatchObject({ phase: 'connected', companion: true });
      t.native.end('leave');
      await settle();
      expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: companionLeftWatching });
      t.client.outOfVoice();
      expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: companionLeftWatching });
    });
  });

  it('connects only with the grant main returned, after a Share, never asking for the person’s own session', async () => {
    const t = companionSetup();
    expect(t.native.state.grants).toEqual([]);
    expect(t.rooms).toHaveLength(0);
    t.client.startCompanionShare('general');
    expect(t.native.state.grants).toEqual(['general']);
    await settle();
    expect(t.asked).toEqual([]);
    expect(t.viewerLog).toEqual([]);
    expect(t.rooms[0]?.connectArgs).toEqual({ url: 'wss://lk.example', token: companionToken, roomName: '', publish: false });
    expect(t.rooms[0]?.companion).toBe(true);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', companion: true, watchOnly: true, viewer: false });
  });

  it('names no departure when the companion leaves: presence never shows it as the person (#2681)', async () => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    await settle();
    // Presence lists the person in the very second the companion joined.
    const joinedAt = new Date(1_792_000_000 * 1000).toISOString();
    t.client.presence({ ...presenceWith(null), rooms: [{ participants: [{ principal_id: 7, can_publish: true, transmitting: false, joined_at: joinedAt }] }] }, null);
    await t.client.leave();
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', departed: null, besideOnLeave: false });
  });

  it('restarts with a fresh picker, arming synchronously and keeping the companion joined between shares', async () => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    await settle();
    expect(t.client.snapshot().share.kind).toBe('sharing');
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.calls.length = 0;
    const restart = t.client.restartShare();
    expect(t.native.state.arms).toBe(2);
    await restart;
    await settle();
    expect(room.calls).toEqual(['stop', 'pick', 'publish']);
    expect(t.native.state.endCalls).toBe(0);
    expect(t.native.state.grants).toEqual(['general']);
    expect(t.client.snapshot().share.kind).toBe('sharing');
  });

  it('arms the share allowance first, synchronously in the Share click, before the grant (B1)', async () => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    // Nothing has been awaited: the arm is already out, and ahead of the grant.
    expect(t.native.state.calls).toEqual(['arm', 'grant']);
    await settle();
    expect(t.native.state.arms).toBe(1);
  });

  it('arms again for a retry: each click is its own arm, and a rejected arm does not stop the share', async () => {
    const t = companionSetup([{ ok: false, error: 'failed' }]);
    t.native.state.armRejects = true;
    t.client.startCompanionShare('general');
    await settle();
    expect(t.native.state.calls.slice(0, 2)).toEqual(['arm', 'grant']);
    t.client.startCompanionShare('general');
    expect(t.native.state.calls.filter((c) => c === 'arm')).toHaveLength(2);
  });

  it.each(['no-portal', 'not-wayland'] as const)('a desktop with no screen-cast portal (%s) opens no picker, joins no room (issue #1992), says so, and lets the companion go when nothing is watched', async (shareUnavailable) => {
    const t = companionSetup([{ ...grantOk, shareUnavailable }]);
    t.client.startCompanionShare('general');
    await settle();
    await settle();
    expect(t.rooms).toHaveLength(0);
    expect(t.shares).toEqual([]);
    expect(t.client.snapshot()).toMatchObject({ companionShareUnavailable: shareUnavailable, share: { kind: 'idle' } });
    expect(t.native.state.endCalls).toBe(1);
  });

  it('a Watch alone on a desktop that cannot share says nothing of it, and the companion stays', async () => {
    const t = companionSetup([{ ...grantOk, shareUnavailable: 'no-portal' }]);
    t.client.watchCompanionStream('general', 9);
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', companion: true, companionShareUnavailable: null });
    expect(t.native.state.endCalls).toBe(0);
  });

  it('a Share from a Watch-joined companion tries the pick, and says the words only when the pick is refused', async () => {
    const t = companionSetup([{ ...grantOk, shareUnavailable: 'no-portal' }]);
    t.client.watchCompanionStream('general', 9);
    await settle();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.pickFails = true;
    room.pickError = Object.assign(new Error('refused'), { name: 'NotAllowedError' });
    t.client.startCompanionShare('general');
    await settle();
    await settle();
    expect(room.calls).toContain('pick');
    expect(t.client.snapshot()).toMatchObject({ companionShareUnavailable: 'no-portal', share: { kind: 'idle', cause: 'denied' } });
  });

  it('a portal started since the Watch is seen: the pick goes ahead and no words are said', async () => {
    const t = companionSetup([{ ...grantOk, shareUnavailable: 'no-portal' }]);
    t.client.watchCompanionStream('general', 9);
    await settle();
    t.client.startCompanionShare('general');
    await settle();
    await settle();
    expect(t.rooms[0]?.calls).toEqual(expect.arrayContaining(['pick', 'publish']));
    expect(t.client.snapshot()).toMatchObject({ companionShareUnavailable: null, share: { kind: 'sharing' } });
  });

  it('a cancelled picker after a Watch says nothing of the portal', async () => {
    const t = companionSetup([{ ...grantOk, shareUnavailable: 'no-portal' }]);
    t.client.watchCompanionStream('general', 9);
    await settle();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.pickFails = true;
    room.pickError = Object.assign(new Error('aborted'), { name: 'AbortError' });
    t.client.startCompanionShare('general');
    await settle();
    await settle();
    expect(t.client.snapshot().companionShareUnavailable).toBeNull();
  });

  it('a lock after the note was set is said in the companion\'s end words, which the share control puts first', async () => {
    const t = companionSetup([{ ...grantOk, shareUnavailable: 'no-portal' }]);
    t.client.watchCompanionStream('general', 9);
    await settle();
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.pickFails = true;
    room.pickError = Object.assign(new Error('refused'), { name: 'NotAllowedError' });
    t.client.startCompanionShare('general');
    await settle();
    await settle();
    expect(t.client.snapshot().companionShareUnavailable).toBe('no-portal');
    t.native.end('lock');
    await settle();
    const s = t.client.snapshot();
    expect(s.phase).toBe('stopped');
    expect(s.why).toBe(companionEnds.lock);
    expect(shareNote(s.share, s.companionRefusal, s.why, s.companionShareUnavailable)).toBe(companionEnds.lock);
  });

  it('leaving voice clears the note of a desktop that cannot share', async () => {
    const t = companionSetup([{ ...grantOk, shareUnavailable: 'no-portal' }]);
    t.client.startCompanionShare('general');
    await settle();
    await settle();
    // The companion let go, the note stays to be read...
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', companionShareUnavailable: 'no-portal' });
    // ...until the person leaves voice.
    await t.client.leave();
    expect(t.client.snapshot().companionShareUnavailable).toBeNull();
  });

  it('a desktop that cannot share stays for a watch', async () => {
    const t = companionSetup([{ ...grantOk, shareUnavailable: 'no-portal' }]);
    t.client.watchCompanionStream('general', 9);
    await settle();
    t.client.startShare();
    await settle();
    expect(t.native.state.endCalls).toBe(0);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', companion: true });
  });

  it('never keeps the grant’s token in its state', async () => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    await settle();
    expect(JSON.stringify({ ...t.client.snapshot(), speaking: [...t.client.snapshot().speaking] })).not.toMatch(/secret/);
  });

  it.each([
    ['not-in-voice' as const],
    ['not-yet' as const],
    ['elsewhere' as const],
    ['ended' as const],
    ['failed' as const],
  ])('a grant refused as %s shows its typed reason and connects nothing', async (error) => {
    const t = companionSetup([{ ok: false, error }]);
    t.client.startCompanionShare('general');
    await settle();
    expect(t.rooms).toHaveLength(0);
    expect(t.shares).toEqual([]);
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', companion: true, companionRefusal: error, why: companionRefusals[error] });
    // Not tried again by itself, and main is not asked to end what it never issued.
    t.clock.advance(120_000);
    await settle();
    expect(t.native.state.grants).toEqual(['general']);
    expect(t.native.state.endCalls).toBe(0);
    expect(t.native.listening()).toBe(0);
  });

  it('a browser with no companion, or a bridge that throws, is a failed grant', async () => {
    const none = setup();
    none.client.join('general', { companion: true });
    await settle();
    expect(none.rooms).toHaveLength(0);
    expect(none.client.snapshot()).toMatchObject({ phase: 'stopped', companionRefusal: 'failed' });
    const t = companionSetup();
    const grant = t.native.env.grant;
    const throwing = setup([], [], 0, false, undefined, undefined, undefined, undefined, undefined, [], () => ({ ...t.native.env, grant: (channel) => { void grant(channel); return Promise.reject(new Error('bridge gone')); } }));
    throwing.client.join('general', { companion: true });
    await settle();
    expect(throwing.rooms).toHaveLength(0);
    expect(throwing.client.snapshot()).toMatchObject({ phase: 'stopped', companionRefusal: 'failed' });
  });

  it('never captures or publishes a microphone, camera or share sound, and subscribes to no voice', async () => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    await settle();
    await t.client.useMicrophone();
    await t.client.startCamera();
    await settle();
    expect(t.rooms[0]?.calls).toEqual(['pick', 'publish']);
    expect(t.rooms[0]?.calls).not.toContain('microphone');
    expect(t.rooms[0]?.connectArgs?.publish).toBe(false);
    expect(t.camLog.filter((l) => l.startsWith('POST'))).toEqual([]);
    expect(t.client.snapshot()).toMatchObject({ cameraTrack: 'none', watchOnly: true });
  });

  it('claims, then picks, then publishes; the connection comes before the claim', async () => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    await settle();
    expect(t.order).toEqual(['grant general', 'claim general', 'pick', 'claim general', 'publish']);
    expect(t.client.snapshot().share).toEqual({ kind: 'sharing', audio: true });
  });

  it('Stop releases the claim by started_at, unpublishes, disconnects the room and then tells main', async () => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    await settle();
    t.order.length = 0;
    t.client.stopShare();
    await settle();
    // The leave's bounded waits take a few more turns.
    await settle();
    expect(t.order).toEqual(['unpublish', 'release general 2026-10-16T00:00:00.000Z', 'close', 'end']);
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.client.snapshot()).toMatchObject({ phase: 'idle', companion: false, share: { kind: 'idle', ended: 'self' } });
    expect(t.native.listening()).toBe(0);
  });

  it('a source ended by the portal or the system ends the share with the existing words, and lets the companion go', async () => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    await settle();
    t.rooms[0]?.events?.onScreenEnded('browser');
    await settle();
    await settle();
    expect(t.client.snapshot().share).toEqual({ kind: 'idle', ended: 'browser' });
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.native.state.endCalls).toBe(1);
  });

  it('a share refused by conchd ends the companion too, with nothing watched', async () => {
    const t = companionSetup();
    t.shareAnswers.push({ ok: false, failure: 'invalid', status: 409, code: 'voice_share_full' });
    t.client.startCompanionShare('general');
    await settle();
    await settle();
    expect(t.rooms[0]?.calls).toEqual([]);
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.native.state.endCalls).toBe(1);
  });

  it('watches by publisher, never the person’s own stream, and keeps the companion while any watch lasts', async () => {
    const t = companionSetup();
    t.client.watchCompanionStream('general', 8);
    await settle();
    expect(t.rooms[0]?.streamWatches.at(-1)).toEqual({ watched: [8], focused: null });
    t.client.watchCompanionStream('general', 7);
    t.client.watchStream(9, true);
    expect(t.rooms[0]?.streamWatches.at(-1)).toEqual({ watched: [8, 9], focused: null });
    t.client.focusShare(9);
    expect(t.rooms[0]?.streamWatches.at(-1)).toEqual({ watched: [8, 9], focused: 9 });
    t.client.watchStream(8, false);
    t.client.watchStream(9, false);
    await settle();
    // Nothing left to do: the companion goes.
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.native.state.endCalls).toBe(1);
    expect(t.rooms[0]?.calls).toEqual([]);
  });

  it('a watch is carried by a connected companion without joining again', async () => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    await settle();
    t.client.watchCompanionStream('general', 8);
    expect(t.native.state.grants).toEqual(['general']);
    expect(t.client.snapshot().watched).toEqual(new Set([8]));
    t.client.stopShare();
    await settle();
    expect(t.rooms[0]?.closed).toBe(false);
    expect(t.client.snapshot().phase).toBe('connected');
  });

  it('a share asked while the voice is in the page another way does nothing', async () => {
    const t = companionSetup();
    t.client.join('general');
    await settle();
    t.client.startCompanionShare('general');
    t.client.watchCompanionStream('general', 8);
    expect(t.native.state.grants).toEqual([]);
    expect(t.client.snapshot().watched).toEqual(new Set());
  });

  it.each<[CompanionEndReason, 'left' | 'rotated' | 'lost']>([
    ['leave', 'left'],
    ['helper', 'lost'],
    ['renewal', 'rotated'],
    ['sign-out', 'lost'],
    ['switch', 'lost'],
    ['quit', 'lost'],
    ['crash', 'lost'],
    ['reload', 'lost'],
    ['lock', 'lost'],
    ['suspend', 'lost'],
  ])('main ending the companion (%s) stops the capture and leaves the room at once, in words, and never reconnects', async (reason, ended) => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    await settle();
    t.order.length = 0;
    t.native.end(reason);
    await settle();
    expect(t.order.slice(0, 2)).toEqual(['unpublish', 'close']);
    expect(t.order).not.toContain('end');
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: companionEnds[reason], share: { kind: 'idle', ended } });
    t.clock.advance(120_000);
    await settle();
    expect(t.native.state.grants).toEqual(['general']);
    expect(t.rooms).toHaveLength(1);
    expect(t.native.listening()).toBe(0);
  });

  it('leaving voice words the end for someone who only watched without saying their screen ended', async () => {
    const t = companionSetup();
    t.client.watchCompanionStream('general', 9);
    await settle();
    t.native.end('leave');
    await settle();
    expect(t.client.snapshot().why).toBe(companionLeftWatching);
    expect(companionLeftWatching).not.toMatch(/your screen/);
  });

  it('a room renewal ends the share with words and does not resume it or ask for a new grant', async () => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    await settle();
    t.rooms[0]?.events?.onDisconnected('room_deleted');
    await settle();
    t.client.presence({ ...presenceWith(null) }, voicePresenceV2Schema);
    t.clock.advance(120_000);
    await settle();
    expect(t.rooms).toHaveLength(1);
    expect(t.rooms[0]?.calls).not.toContain('keep');
    expect(t.native.state.grants).toEqual(['general']);
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: companionEnds.renewal, share: { kind: 'idle', ended: 'rotated' } });
    expect(t.native.state.endCalls).toBe(1);
  });

  it('a Share clicked while the old companion is still closing is refused, and the old tail never ends a newer companion', async () => {
    const t = companionSetup([], (room) => {
      room.holdClose = true;
    });
    t.client.startCompanionShare('general');
    await settle();
    t.client.stopShare();
    await settle();
    // Phase is idle, the room still closing, main not yet told.
    expect(t.client.snapshot().phase).toBe('idle');
    expect(t.rooms[0]?.heldClose).not.toBeNull();
    t.client.startCompanionShare('general');
    t.client.watchCompanionStream('general', 8);
    await settle();
    expect(t.native.state.grants).toEqual(['general']);
    expect(t.rooms).toHaveLength(1);
    t.rooms[0]?.heldClose?.();
    await settle();
    expect(t.native.state.endCalls).toBe(1);
    // After the tail, a new Share joins a new companion.
    t.client.startCompanionShare('general');
    await settle();
    expect(t.native.state.grants).toEqual(['general', 'general']);
  });

  // Was: a direct join got past the gate during the close and the old tail
  // left it alone. A companion join is now refused until the leave is done, so
  // the tail always ends the companion it left (the changed expectations).
  it('a companion join during a leave is refused, and the tail ends the companion it left', async () => {
    const t = companionSetup([], (room) => {
      room.holdClose = true;
    });
    t.client.startCompanionShare('general');
    await settle();
    t.client.stopShare();
    await settle();
    t.client.join('general', { companion: true });
    await settle();
    expect(t.rooms).toHaveLength(1);
    expect(t.client.snapshot().phase).toBe('idle');
    t.rooms[0]?.heldClose?.();
    await settle();
    expect(t.native.state.endCalls).toBe(1);
    expect(t.native.state.held).toBe(false);
  });

  it('a superseded leave does not reopen the gate under the leave that took over: main is always told', async () => {
    const t = companionSetup([], (room) => {
      room.holdClose = true;
    });
    t.client.startCompanionShare('general');
    await settle();
    // L1 and L2: the second takes the first's place while the room closes.
    void t.client.leave();
    await settle();
    void t.client.leave();
    await settle();
    // A Share while L2 is still closing is refused and joins nothing.
    t.client.startCompanionShare('general');
    await settle();
    expect(t.native.state.grants).toEqual(['general']);
    expect(t.rooms).toHaveLength(1);
    t.rooms[0]?.heldClose?.();
    await settle();
    expect(t.native.state.endCalls).toBe(1);
    expect(t.native.state.held).toBe(false);
    t.client.startCompanionShare('general');
    await settle();
    expect(t.native.state.grants).toEqual(['general', 'general']);
    expect(t.client.snapshot()).toMatchObject({ phase: 'connected', companion: true });
  });

  it('a room that never closes does not keep the gate shut', async () => {
    const t = companionSetup([], (room) => {
      room.holdClose = true;
    });
    t.client.startCompanionShare('general');
    await settle();
    void t.client.leave();
    await settle();
    t.client.startCompanionShare('general');
    await settle();
    expect(t.rooms).toHaveLength(1);
    t.clock.advance(5_000);
    await settle();
    expect(t.native.state.endCalls).toBe(1);
    t.client.startCompanionShare('general');
    await settle();
    expect(t.native.state.grants).toEqual(['general', 'general']);
  });

  it('a watch undone while the companion connects leaves no idle companion holding the slot', async () => {
    const t = companionSetup();
    t.client.watchCompanionStream('general', 8);
    t.client.watchStream(8, false);
    await settle();
    expect(t.rooms[0]?.closed).toBe(true);
    expect(t.native.state.endCalls).toBe(1);
    expect(t.client.snapshot().phase).toBe('idle');
  });

  it('a lost connection stops the companion and tells main, rather than retrying with a new grant', async () => {
    const t = companionSetup();
    t.client.startCompanionShare('general');
    await settle();
    t.rooms[0]?.events?.onDisconnected('lost');
    await settle();
    t.clock.advance(120_000);
    await settle();
    expect(t.native.state.grants).toEqual(['general']);
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: companionLost });
    expect(t.native.state.endCalls).toBe(1);
  });

  it('a room that will not connect is over, main is told, and nothing retries', async () => {
    const t = companionSetup([], (room) => {
      room.connectError = true;
    });
    t.client.startCompanionShare('general');
    await settle();
    t.clock.advance(120_000);
    await settle();
    expect(t.native.state.grants).toEqual(['general']);
    expect(t.native.state.endCalls).toBe(1);
    expect(t.client.snapshot().phase).toBe('stopped');
    expect(t.rooms[0]?.calls).toEqual([]);
  });

  it('follows the helper’s deafen: a watched share’s sound is muted while deafened, and back after', async () => {
    const t = companionSetup();
    t.native.state.deaf = true;
    t.client.watchCompanionStream('general', 8);
    await settle();
    // Deafened from the first, before anything is heard.
    expect(t.rooms[0]?.deafened.at(-1)).toBe(true);
    expect(t.client.snapshot().deafened).toBe(true);
    t.native.deafen(false);
    expect(t.rooms[0]?.deafened.at(-1)).toBe(false);
    expect(t.client.snapshot().deafened).toBe(false);
    t.native.deafen(true);
    expect(t.client.snapshot().deafened).toBe(true);
  });

  it('offers 15 fps for each desktop resolution and keeps the existing choices', () => {
    expect(companionDefaultQuality).toEqual({ resolution: 'source', frameRate: 60 });
    expect(companionQualities).toEqual([
      { resolution: '720p', frameRate: 15 },
      { resolution: '720p', frameRate: 30 },
      { resolution: '720p', frameRate: 60 },
      { resolution: '1080p', frameRate: 15 },
      { resolution: '1080p', frameRate: 30 },
      { resolution: '1080p', frameRate: 60 },
      { resolution: 'source', frameRate: 15 },
      { resolution: 'source', frameRate: 30 },
      { resolution: 'source', frameRate: 60 },
    ]);
  });

  it.each(companionQualities.map((q) => ({ q })))('the desktop starts at Source 60 and chooses $q.resolution at $q.frameRate fps', async ({ q }) => {
    const t = companionSetup();
    expect(t.client.snapshot().shareQuality).toEqual(companionDefaultQuality);
    await t.client.setShareQuality(q);
    expect(t.client.snapshot().shareQuality).toEqual(q);
  });

  // Issue #2591: switching to 720p from another resolution keeps 60 fps.
  it('the desktop keeps 720p at 60 fps', async () => {
    const t = companionSetup();
    await t.client.setShareQuality({ resolution: '1080p', frameRate: 60 });
    await t.client.setShareQuality({ resolution: '720p', frameRate: 60 });
    expect(t.client.snapshot().shareQuality).toEqual({ resolution: '720p', frameRate: 60 });
  });

  // Issue #1659: Auto is the browser's alone. The desktop never offers it, and
  // reads a stored one as its own default.
  it.each([
    { what: 'auto at 30', quality: { resolution: 'auto', frameRate: 30 } },
    { what: 'auto at a stray 60', quality: { resolution: 'auto', frameRate: 60 } },
  ] as const)('the desktop reads a stored $what as Source 60, and a chosen one the same', async ({ quality }) => {
    const t = setup([], [], 0, false, undefined, undefined, undefined, undefined, undefined, [], (order) => ({ ...nativeCompanion(order, []).env, shareQuality: quality }));
    expect(t.client.snapshot().shareQuality).toEqual(companionDefaultQuality);
    await t.client.setShareQuality({ resolution: '1080p', frameRate: 30 });
    await t.client.setShareQuality(quality);
    expect(t.client.snapshot().shareQuality).toEqual(companionDefaultQuality);
  });

  it.each([
    { asked: { resolution: 'auto', frameRate: 30 }, want: { resolution: 'source', frameRate: 60 } },
    { asked: { resolution: '1080p', frameRate: 30 }, want: { resolution: '1080p', frameRate: 30 } },
    { asked: { resolution: '1080p', frameRate: 60 }, want: { resolution: '1080p', frameRate: 60 } },
    { asked: { resolution: 'source', frameRate: 60 }, want: { resolution: 'source', frameRate: 60 } },
    { asked: { resolution: 'source', frameRate: 15 }, want: { resolution: 'source', frameRate: 15 } },
    { asked: { resolution: '720p', frameRate: 60 }, want: { resolution: '720p', frameRate: 60 } },
  ] as const)('the companion takes $asked.resolution at $asked.frameRate fps as $want.resolution', ({ asked, want }) => {
    expect(companionQuality(asked)).toEqual(want);
  });

  it('the browser keeps Auto at 30 fps whatever rate was left on the choice', async () => {
    const t = setup();
    await t.client.setShareQuality({ resolution: 'auto', frameRate: 60 });
    expect(t.client.snapshot().shareQuality).toEqual({ resolution: 'auto', frameRate: 30 });
  });

  it('the browser starts at 1080p 30 (issue #3127) and keeps a different choice', async () => {
    const t = setup();
    expect(t.client.snapshot().shareQuality).toEqual({ resolution: '1080p', frameRate: 30 });
    await t.client.setShareQuality({ resolution: 'source', frameRate: 60 });
    expect(t.client.snapshot().shareQuality).toEqual({ resolution: 'source', frameRate: 60 });
  });

  it('leaving removes the companion after the room is closed', async () => {
    const t = companionSetup();
    t.client.watchCompanionStream('general', 8);
    await settle();
    t.order.length = 0;
    await t.client.leave();
    expect(t.order).toEqual(['close', 'end']);
  });
});

// Issue #1794: the meter's audio context is made in the Join gesture and
// handed to every room of the stay; the client closes it, once, when the
// person leaves or a join fails for good, and a retry reuses it.
describe('the meter\'s audio context', () => {
  function fakeAudio() {
    return { state: 'running', closed: 0, close() { this.closed++; return Promise.resolve(); } };
  }
  const asContext = (a: ReturnType<typeof fakeAudio>): AudioContext => a as unknown as AudioContext;

  it('is handed to the room that connects, and closed once when the person leaves', async () => {
    const audio = fakeAudio();
    const t = setup();
    t.client.join('general', { audio: asContext(audio) });
    await settle();
    expect(t.rooms[0]?.audioArg).toBe(audio);
    expect(audio.closed).toBe(0);
    await t.client.leave();
    expect(audio.closed).toBe(1);
    // A second leave has nothing to close.
    await t.client.leave();
    expect(audio.closed).toBe(1);
  });

  it('is closed once when a join fails for good', async () => {
    const audio = fakeAudio();
    const t = setup([okSession()], [], 0, false, (room) => {
      room.connectFailure = deviceError('NotAllowedError');
    });
    t.client.join('general', { audio: asContext(audio) });
    await settle();
    expect(t.client.snapshot().phase).toBe('stopped');
    expect(audio.closed).toBe(1);
    await t.client.leave();
    expect(audio.closed).toBe(1);
  });

  it('is closed when conchd refuses the session for good', async () => {
    const audio = fakeAudio();
    const t = setup([{ ok: false, failure: 'invalid', status: 404 }]);
    t.client.join('general', { audio: asContext(audio) });
    await settle();
    expect(t.client.snapshot().phase).toBe('stopped');
    expect(audio.closed).toBe(1);
  });

  it('is kept through a drop and handed to the retry\'s room, which finds it still open', async () => {
    const audio = fakeAudio();
    const t = setup([okSession(), okSession()]);
    t.client.join('general', { audio: asContext(audio) });
    await settle();
    t.rooms[0]?.events?.onDisconnected('lost');
    expect(audio.closed).toBe(0);
    t.clock.advance(1000);
    await settle();
    expect(t.rooms).toHaveLength(2);
    expect(t.rooms[1]?.audioArg).toBe(audio);
    expect(audio.closed).toBe(0);
    await t.client.leave();
    expect(audio.closed).toBe(1);
  });

  it('is kept when an unreachable LiveKit is retried', async () => {
    const audio = fakeAudio();
    const t = setup([okSession(), okSession()], [], 1);
    t.client.join('general', { audio: asContext(audio) });
    await settle();
    expect(t.client.snapshot().phase).toBe('unavailable');
    expect(audio.closed).toBe(0);
    t.clock.advance(1000);
    await settle();
    expect(t.rooms[1]?.audioArg).toBe(audio);
    expect(t.client.snapshot().phase).toBe('connected');
  });

  it('a context that closed meanwhile is still handed over: the room falls back, not the client', async () => {
    const audio = fakeAudio();
    const t = setup([okSession(), okSession()]);
    t.client.join('general', { audio: asContext(audio) });
    await settle();
    audio.state = 'closed';
    t.rooms[0]?.events?.onDisconnected('lost');
    t.clock.advance(1000);
    await settle();
    expect(t.rooms[1]?.audioArg).toBe(audio);
    expect(t.client.snapshot().phase).toBe('connected');
  });

  it('a join with none gives the room none', async () => {
    const t = setup();
    t.client.join('general');
    await settle();
    expect(t.rooms[0]?.audioArg).toBeNull();
  });

  it('a join that is not made, because the client is already in voice, closes the one it was given', async () => {
    const first = fakeAudio();
    const second = fakeAudio();
    const t = setup();
    t.client.join('general', { audio: asContext(first) });
    await settle();
    t.client.join('general', { audio: asContext(second) });
    expect(second.closed).toBe(1);
    expect(first.closed).toBe(0);
    expect(t.rooms).toHaveLength(1);
  });

  it('Use microphone after Watch only hands the room the context made in its click, and the leave closes it once', async () => {
    const audio = fakeAudio();
    const t = setup();
    t.client.join('general', { watchOnly: true });
    await settle();
    expect(t.rooms[0]?.audioArg).toBeNull();
    await t.client.useMicrophone(asContext(audio));
    expect(t.rooms[0]?.microphoneAudio).toBe(audio);
    expect(audio.closed).toBe(0);
    await t.client.leave();
    expect(audio.closed).toBe(1);
  });

  it('Use microphone that is not made (not watching only) closes the context it was given', async () => {
    const audio = fakeAudio();
    const t = setup();
    t.client.join('general');
    await settle();
    await t.client.useMicrophone(asContext(audio));
    expect(audio.closed).toBe(1);
  });

  it('openAudio makes the context and resumes it in the same call, and says null when the browser has none', () => {
    const calls: string[] = [];
    vi.stubGlobal(
      'AudioContext',
      class {
        constructor() {
          calls.push('create');
        }
        resume() {
          calls.push('resume');
          return Promise.resolve();
        }
      },
    );
    try {
      expect(openAudio()).not.toBeNull();
      expect(calls).toEqual(['create', 'resume']);
      vi.stubGlobal('AudioContext', function AudioContext() {
        throw new DOMException('refused', 'NotSupportedError');
      });
      expect(openAudio()).toBeNull();
      vi.stubGlobal('AudioContext', undefined);
      expect(openAudio()).toBeNull();
    } finally {
      vi.unstubAllGlobals();
    }
  });
});

// Issue #3879: the person's own voice on two devices, one of which comes back
// by itself after the person has joined on the other.
describe('moving voice to another device', () => {
  const standsAs = (...answers: VoiceJoinStanding[]) => () => Promise.resolve(answers.length > 1 ? (answers.shift() ?? 'none') : (answers[0] ?? 'none'));
  const asking = (standing: () => Promise<VoiceJoinStanding>, sessions?: VoiceSessionResult[]) =>
    setup(sessions, [], 0, false, undefined, undefined, undefined, undefined, undefined, [], undefined, undefined, standing);
  const first = (t: ReturnType<typeof setup>): StubRoom => {
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    return room;
  };
  const never = () => new Promise<VoiceJoinStanding>(() => undefined);
  const movedTo = 'You joined voice on another device.';

  // restarted is a full reconnect LiveKit has taken.
  const restarted = async (t: ReturnType<typeof setup>, back = true) => {
    const { events } = first(t);
    events?.onReconnecting();
    events?.onRestarted();
    if (back) events?.onReconnected();
    await settle();
  };

  it('each press of Join is a join of its own, and a later session of it is a rejoin', async () => {
    const t = await joined(asking(standsAs('current')));
    first(t).events?.onDisconnected('room_deleted');
    await settle();
    await t.client.leave();
    t.client.join('general');
    await settle();
    const [pressed, renewed, again] = t.joins;
    expect(pressed).toEqual({ join_id: expect.stringMatching(joinIds) as string });
    expect(renewed).toEqual({ join_id: pressed?.join_id, rejoin: true });
    expect(again).toEqual({ join_id: expect.stringMatching(joinIds) as string });
    expect(again?.join_id).not.toBe(pressed?.join_id);
    expect(JSON.stringify(t.client.snapshot())).not.toContain(again?.join_id);
  });

  it('a press conchd has not answered with a session is still the press', async () => {
    const t = asking(standsAs('current'), [{ ok: false, failure: 'network' }, okSession()]);
    t.client.join('general');
    await settle();
    t.clock.advance(60_000);
    await settle();
    expect(t.joins).toHaveLength(2);
    expect(t.joins[1]).toEqual(t.joins[0]);
    expect(t.questions).toEqual([]);
  });

  it('the camera and the share are claimed from the join', async () => {
    const t = await joined(asking(standsAs('current')));
    void t.client.startCamera();
    await settle();
    t.client.startShare();
    await settle();
    expect(t.claimedFrom.length).toBeGreaterThan(1);
    expect(new Set(t.claimedFrom)).toEqual(new Set([t.joins[0]?.join_id]));
  });

  it('a rejoin refused because the person joined elsewhere stops, and Join is offered', async () => {
    const t = await joined(asking(standsAs('current'), [okSession(), { ok: false, failure: 'invalid', status: 409, code: 'voice_session_replaced' }]));
    first(t).events?.onDisconnected('room_deleted');
    await settle();
    expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: movedTo });
    expect(t.rooms).toHaveLength(1);
  });

  describe('put out by another connection', () => {
    it.each<[string, VoiceJoinStanding, boolean]>([
      ['comes back if conchd says the join is current', 'current', true],
      ['stops if the person joined elsewhere', 'replaced', false],
      ['stops if conchd cannot tell: an older one, one restarted, or voice moved to another client', 'unknown', false],
      ['stops without an answer', 'none', false],
    ])('%s', async (_what, standing, back) => {
      const t = await joined(asking(standsAs(standing)));
      first(t).events?.onDisconnected('duplicate_identity');
      await settle();
      expect(t.questions).toEqual(back ? [t.joins[0]?.join_id, t.joins[0]?.join_id] : [t.joins[0]?.join_id]);
      expect(t.client.snapshot()).toMatchObject(back ? { phase: 'connected', why: null } : { phase: 'stopped', why: movedTo });
      t.clock.advance(60_000);
      await settle();
      expect(t.asked).toHaveLength(back ? 2 : 1);
    });

    it('stops when the answer takes too long', async () => {
      const t = await joined(asking(never));
      first(t).events?.onDisconnected('duplicate_identity');
      await settle();
      t.clock.advance(standingWait);
      await settle();
      expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: movedTo });
      expect(t.asked).toHaveLength(1);
    });
  });

  describe('a connection made anew without a press', () => {
    it('a resume of the old one asks nothing', async () => {
      const t = await joined(asking(standsAs('replaced')));
      first(t).events?.onReconnecting();
      first(t).events?.onReconnected();
      await settle();
      expect(t.questions).toEqual([]);
      expect(t.client.snapshot().phase).toBe('connected');
    });

    it.each<[string, (client: VoiceClient) => void, { readonly pressed: boolean }]>([
      ['push to talk stays shut until a new press', () => undefined, { pressed: true }],
      ['a muted person stays muted', (client) => { client.setMuted(true); }, { pressed: false }],
      ['a deafened person stays deafened', (client) => { client.setDeafened(true); }, { pressed: false }],
      ['a moderator’s mute holds', (client) => { client.setServerMuted(true); }, { pressed: false }],
    ])('sends nothing until conchd answers, and then as the person had it: %s', async (_what, before, { pressed }) => {
      for (const standing of ['current', 'unknown', 'late'] as const) {
        const t = await joined(asking(standing === 'late' ? never : standsAs(standing)));
        t.client.press();
        await settle();
        before(t.client);
        await settle();
        const { events } = first(t);
        events?.onReconnecting();
        await settle();
        first(t).sending = [];
        events?.onRestarted();
        events?.onReconnected();
        t.client.press();
        expect(t.client.snapshot().phase).toBe('reconnecting');
        await settle();
        if (standing === 'late') {
          t.client.press();
          t.clock.advance(standingWait - 1);
          await settle();
          expect(t.client.snapshot().phase).toBe('reconnecting');
          t.clock.advance(1);
          await settle();
        }
        expect(t.client.snapshot().phase).toBe('connected');
        expect(first(t).sending, standing).not.toContain(true);
        t.client.press();
        await settle();
        expect(first(t).sending.includes(true), standing).toBe(pressed);
      }
    });

    it('stops if the person joined elsewhere, without a sound or a picture', async () => {
      const t = await joined(asking(standsAs('replaced')));
      void t.client.startCamera();
      await settle();
      expect(first(t).camState).toBe('published');
      first(t).events?.onReconnecting();
      first(t).events?.onRestarted();
      first(t).events?.onCameraInterrupted();
      first(t).camLog.length = 0;
      await settle();
      first(t).events?.onReconnected();
      t.client.press();
      await settle();
      expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: movedTo, camera: { kind: 'off' } });
      expect(first(t).closed).toBe(true);
      expect(first(t).sending).not.toContain(true);
      expect(t.camLog).not.toContain('publish camera');
      expect(t.camLog.filter((l) => l.startsWith('POST'))).toEqual([]);
    });

    it('goes on after a while without an answer, keeps asking, and stops on a late one', async () => {
      let answer: VoiceJoinStanding = 'none';
      const t = await joined(asking(() => Promise.resolve(answer)));
      await restarted(t);
      expect(t.client.snapshot().phase).toBe('reconnecting');
      t.clock.advance(standingWait);
      await settle();
      expect(t.client.snapshot().phase).toBe('connected');
      t.client.press();
      await settle();
      expect(first(t).sending.at(-1)).toBe(true);
      answer = 'replaced';
      t.clock.advance(standingAgain);
      await settle();
      expect(t.client.snapshot()).toMatchObject({ phase: 'stopped', why: movedTo });
      const asked = t.questions.length;
      t.clock.advance(60_000);
      await settle();
      expect(t.questions).toHaveLength(asked);
    });

    it('answered before the reconnect is over waits for the reconnect', async () => {
      const t = await joined(asking(standsAs('current')));
      await restarted(t, false);
      expect(t.client.snapshot().phase).toBe('reconnecting');
      first(t).events?.onReconnected();
      await settle();
      expect(t.client.snapshot().phase).toBe('connected');
      expect(t.questions).toHaveLength(1);
    });

    it('lost again while it waits is not up with the first answer', async () => {
      const answers: ((s: VoiceJoinStanding) => void)[] = [];
      const t = await joined(asking(() => new Promise((resolve) => { answers.push(resolve); })));
      await restarted(t);
      first(t).events?.onReconnecting();
      first(t).events?.onRestarted();
      answers[0]?.('current');
      await settle();
      expect(t.client.snapshot().phase).toBe('reconnecting');
      answers[1]?.('current');
      await settle();
      expect(t.client.snapshot().phase).toBe('reconnecting');
      first(t).events?.onReconnected();
      await settle();
      expect(t.client.snapshot().phase).toBe('connected');
    });

    it('out of voice for another reason while it waits, it is not asked about again', async () => {
      const t = await joined(asking(standsAs('none'), [okSession(), { ok: false, failure: 'invalid', status: 404 }]));
      await restarted(t);
      expect(t.questions).toHaveLength(1);
      first(t).events?.onDisconnected('room_deleted');
      await settle();
      expect(t.client.snapshot().phase).toBe('stopped');
      t.clock.advance(60_000);
      await settle();
      expect(t.questions).toHaveLength(1);
    });

    it('made by the page itself, and lost for a moment while it waits, is up only once it is back', async () => {
      const t = await joined(asking(never));
      first(t).events?.onDisconnected('room_deleted');
      await settle();
      const room = t.rooms[1];
      expect(t.questions).toHaveLength(1);
      expect(t.client.snapshot().phase).toBe('connecting');
      room?.events?.onReconnecting();
      t.clock.advance(standingWait);
      await settle();
      expect(t.client.snapshot().phase).toBe('reconnecting');
      room?.events?.onReconnected();
      await settle();
      expect(t.client.snapshot().phase).toBe('connected');
    });

    it('leaving while it waits ends the question', async () => {
      const t = await joined(asking(standsAs('none')));
      await restarted(t);
      await t.client.leave();
      const asked = t.questions.length;
      t.clock.advance(60_000);
      await settle();
      expect(t.questions).toHaveLength(asked);
      expect(t.client.snapshot()).toMatchObject({ phase: 'idle', why: null });
    });
  });

  // Two pages of one person, one conchd and one LiveKit, which has a person in
  // the room once: a connection puts the one before it out.
  const world = (conchd: 'new' | 'older') => {
    let current: string | null = null;
    let inRoom: StubRoom | null = null;
    let connections = 0;
    // Pages whose way to LiveKit is down: they are not told they were put out.
    const away = new Set<StubRoom>();
    const take = (room: StubRoom) => {
      connections++;
      const before = inRoom;
      inRoom = room;
      if (before !== null && before !== room && !away.has(before)) before.events?.onDisconnected('duplicate_identity');
    };
    const device = () => {
      const clock = new FakeClock();
      const rooms: StubRoom[] = [];
      const camLog: string[] = [];
      const standingOf = (join: string | undefined): VoiceJoinStanding => {
        if (conchd === 'older' || current === null) return 'unknown';
        return join === current ? 'current' : 'replaced';
      };
      const client = new VoiceClient({
        clock, mode: pushToTalk, random: () => 0.5,
        createSession: (_channel, { join_id, rejoin }) => {
          if (conchd === 'older') return Promise.resolve(okSession());
          if (rejoin === true && standingOf(join_id) === 'replaced') return Promise.resolve({ ok: false, failure: 'invalid', status: 409, code: 'voice_session_replaced' });
          current = join_id ?? null;
          return Promise.resolve(okSession());
        },
        joinStanding: (_channel, join) => Promise.resolve(standingOf(join)),
        report: () => Promise.resolve('ok'),
        newRoom: () => {
          const room = new StubRoom();
          room.camLog = camLog;
          const { connect, close } = room;
          room.connect = async (...args) => {
            await connect(...args);
            take(room);
          };
          room.close = () => {
            if (inRoom === room) inRoom = null;
            return close();
          };
          rooms.push(room);
          return room;
        },
        claimShare: () => Promise.resolve(claim),
        stopShare: () => Promise.resolve(),
        claimCamera: (_channel, startedAt, join) => {
          const refused = standingOf(join) === 'replaced' || (startedAt !== undefined && standingOf(join) !== 'current' && conchd === 'new');
          return Promise.resolve(refused ? { ok: false, failure: 'invalid', status: 409, code: 'voice_camera_stale' } : cameraGranted);
        },
        stopCamera: () => Promise.resolve(),
      }, () => clock.now);
      const last = () => rooms.at(-1);
      return {
        client, clock, camLog,
        inVoice: () => inRoom !== null && inRoom === last(),
        sent: () => rooms.some((r) => r.sending.at(-1) === true),
        press: async () => {
          client.join('general');
          await settle();
        },
        away: async () => {
          const room = last();
          if (room === undefined) throw new Error('no room');
          away.add(room);
          room.events?.onReconnecting();
          await settle();
        },
        // The SDK's own reconnect, LiveKit taking it at once.
        back: async () => {
          const room = last();
          if (room === undefined) throw new Error('no room');
          expect(client.snapshot().phase).toBe('reconnecting');
          away.delete(room);
          take(room);
          room.events?.onRestarted();
          room.events?.onCameraInterrupted();
          await settle();
          room.events?.onReconnected();
          await settle();
        },
        // The room this page was in is gone from LiveKit.
        gone: async (cause: 'room_deleted' | 'lost') => {
          if (inRoom === last()) inRoom = null;
          last()?.events?.onDisconnected(cause);
          await settle();
          clock.advance(60_000);
          await settle();
        },
      };
    };
    return { old: device(), fresh: device(), connections: () => connections, restart: () => { current = null; } };
  };
  type World = ReturnType<typeof world>;

  // Who is in voice at the end, and the page that is not says why.
  it.each<[string, 'new' | 'older', (w: World) => Promise<void>, 'old' | 'fresh', number]>([
    ['the old one in voice when the person joins', 'new', async ({ fresh }) => { await fresh.press(); }, 'fresh', 2],
    ['the old one back after the new one is in voice', 'new', async ({ old, fresh }) => {
      await old.away();
      await fresh.press();
      await old.back();
    }, 'fresh', 4],
    ['the old one back before the new one is in voice', 'new', async ({ old, fresh }) => {
      await old.away();
      const pressed = fresh.press();
      await old.back();
      await pressed;
    }, 'fresh', 4],
    ['the person going back to the old one', 'new', async ({ old, fresh }) => {
      await fresh.press();
      await old.press();
    }, 'old', 3],
    ['a renewed room, with the old one away', 'new', async ({ old, fresh }) => {
      await old.away();
      await fresh.press();
      await fresh.gone('room_deleted');
      await old.gone('room_deleted');
    }, 'fresh', 3],
    ['a renewed room, the old one asking first', 'new', async ({ old, fresh }) => {
      await old.away();
      await fresh.press();
      await old.gone('lost');
      await fresh.gone('room_deleted');
    }, 'fresh', 3],
    // As before this change: the two never put each other out in turn.
    ['an older conchd', 'older', async ({ old, fresh }) => {
      await old.away();
      await fresh.press();
      await old.back();
    }, 'old', 3],
    ['an older conchd, with the old one in voice', 'older', async ({ fresh }) => { await fresh.press(); }, 'fresh', 2],
    ['a conchd restarted in between', 'new', async (w) => {
      await w.old.away();
      await w.fresh.press();
      w.restart();
      await w.old.back();
    }, 'old', 3],
  ])('%s, on a %s conchd', async (_what, conchd, steps, ends, connections) => {
    const w = world(conchd);
    await w.old.press();
    void w.old.client.startCamera();
    await settle();
    expect(w.old.camLog).toContain('publish camera');
    const swaps = async () => {
      for (let i = 0; i < 4; i++) {
        w.old.clock.advance(60_000);
        w.fresh.clock.advance(60_000);
        await settle();
      }
    };
    w.old.camLog.length = 0;
    await steps(w);
    await swaps();
    const [winner, loser] = ends === 'old' ? [w.old, w.fresh] : [w.fresh, w.old];
    expect([winner.inVoice(), loser.inVoice()]).toEqual([true, false]);
    expect(winner.client.snapshot().phase).toBe('connected');
    expect(loser.client.snapshot()).toMatchObject({ phase: 'stopped', why: movedTo, camera: { kind: 'off' } });
    loser.client.press();
    await settle();
    expect(loser.sent()).toBe(false);
    if (conchd === 'new') expect(w.old.camLog).not.toContain('publish camera');
    expect(w.connections()).toBeLessThanOrEqual(connections);
  });
});
