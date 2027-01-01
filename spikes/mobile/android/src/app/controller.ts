// The voice controller: the one object that owns a phone's place in a voice
// room, built from the logic in src/logic and from three ports (the API, the
// room, the native bridge) so that a test can run it with fakes. No React and
// no SDK is imported here.
//
// What it decides (ADR-016 Decisions 3 and 5):
//  - Join: the presence check first; if the person's own principal is already
//    in the room the phone says so and waits for the person to confirm, since
//    the join displaces the other device (hand-off by explicit displacement).
//    Then the microphone permission, then the foreground service (from the
//    press, with the activity visible), then the session, then the room.
//  - Nothing opens by itself: the gate is blocked until connected, shut while
//    muted, deafened or listen-only, and the lifecycle (background, inactive,
//    lock, interruption) shuts it in both modes. Joining, reconnecting and
//    resuming never open it (the resume latch is in logic/gate.ts).
//  - A moderator's mute (#3610): LiveKit's permission closes and opens the
//    microphone, whatever presence says, and presence says why. Either may come
//    first. Being closed shuts the gate at once; being opened opens nothing.
//    The camera and what is heard are not touched.
//  - The open microphone keeps the device recording through its pauses, and
//    only while speech could open the gate (#3653, logic/openMicrophone.ts).
//    With hold to talk it records only during a press (#3654).
//  - Leave and sign-out tear the media down: the gate shuts, the room
//    disconnects, focus is abandoned and the service stops.
import type { Clock } from '../logic/clock';
import { cameraOff, type CameraRoom, type CameraState } from '../logic/camera';
import { afterDisconnect, afterRefusal, cameraAfter, retryDelay, type DisconnectCause, type Next } from '../logic/disconnect';
import { TransmitGate, phoneMax, type GateMode } from '../logic/gate';
import { Lifecycle, type AppState } from '../logic/lifecycle';
import { Transmitter } from '../logic/mic';
import { ReportQueue, type ReportEvent } from '../logic/reports';
import { OpenMicrophone } from '../logic/openMicrophone';
import type { CameraClaimResult, TransmitAnswer, VoiceSessionResult } from '../logic/api';
import type { VoicePresenceV1, VoicePresenceV3, VoiceTransmitState } from '../logic/schema/generated';
import { liftedFor, nextSays, serverMuted, type MuteSays, type VoicePerson } from '../logic/serverMute';
import type { Result } from './client';
import { CameraControls } from './camera/controls';
import { claimedIn, noCameras, type CameraWants } from './camera/policy';

export type Phase = 'idle' | 'checking' | 'confirm' | 'joining' | 'connected' | 'reconnecting';

export interface VoiceState {
  readonly phase: Phase;
  readonly channel: string | null;
  // Why the phone is not in voice, in words for the person.
  readonly why: string | null;
  // The hand-off warning, while phase is 'confirm'.
  readonly warning: string | null;
  readonly muted: boolean;
  readonly deafened: boolean;
  readonly mode: GateMode;
  // This connection may not publish the microphone: as its session said, or
  // since LiveKit took the permission away during the call.
  readonly listenOnly: boolean;
  // What the person is told of a moderator's mute (logic/serverMute.ts).
  readonly server: MuteSays;
  // Audio is being sent: the track is unmuted.
  readonly transmitting: boolean;
  // A press is held, or the open microphone has the gate open.
  readonly gateOpen: boolean;
  // The open microphone listens, and no samples come from the device.
  readonly openDead: boolean;
  // The lifecycle reasons now holding the gate shut.
  readonly blocked: readonly string[];
  readonly participants: readonly VoicePerson[];
  readonly note: string | null;
  // The phone's own camera (M4-D): the logic's state, whether the button shows
  // it on, and a word of the camera layer's own (the permission, Listen only).
  readonly camera: CameraState;
  readonly cameraOn: boolean;
  readonly cameraExtra: string | null;
  readonly route: string;
  readonly level: number;
}

// The events a room reports; the same as the browser's RoomEvents, less the
// share ones.
export interface RoomEvents {
  // LiveKit let this phone in. The microphone is published only after it, and
  // connect returns after that.
  onConnected: () => void;
  onReconnecting: () => void;
  onReconnected: () => void;
  onDisconnected: (cause: DisconnectCause) => void;
  // The microphone capture ended on its own (permission revoked, device lost).
  onMicrophoneEnded: () => void;
  // LiveKit took away the permission to publish the microphone while the
  // connection stays, and the capture is let go of.
  onMicrophoneClosed: () => void;
  // The microphone is published, muted: at a join, and once LiveKit allows it
  // again.
  onMicrophoneOpen: () => void;
  // This phone's camera is gone: the device ended the capture, or LiveKit took
  // the source away.
  onCameraEnded: (cause: 'device' | 'server') => void;
}

export interface RoomPort {
  // Connects, and when publish is true captures and publishes the microphone
  // muted, in the order of logic/mic.ts publishMicrophone.
  connect(url: string, token: string, publish: boolean, events: RoomEvents): Promise<void>;
  // Unmutes (true) or mutes (false) the track and its publication.
  setSending(sending: boolean): Promise<void>;
  // Whether the open microphone wants the level while nothing is sent: the
  // device goes on recording for it, and only for it (logic/microphone.ts).
  listen(listening: boolean): void;
  // The gate opened or shut: the device records from the press on, though the
  // unmute waits for the server's answer (logic/microphone.ts).
  prepare(preparing: boolean): void;
  setDeafened(deafened: boolean): void;
  disconnect(): Promise<void>;
  // The camera of this connection (logic/camera.ts CameraRoom). Nothing is
  // captured until the camera button is pressed.
  readonly camera: CameraRoom;
  // Which remote cameras to receive: only from claim holders, only while the
  // Voice view is open and shown (app/camera/policy.ts).
  watchCameras(wants: CameraWants): void;
}

export interface NativePort {
  // The microphone permission (asked at Join, never at launch), and the
  // notification permission (asked, not required).
  ensurePermissions(): Promise<'granted' | 'microphone_denied'>;
  // The CAMERA permission: asked at the first tap of the camera button, never
  // at launch or at Join (M-C7).
  ensureCameraPermission(): Promise<boolean>;
  // start is the number of the join it is for. A stop, and a focus given back,
  // name it too and touch no other join's (#3712).
  startService(start: number): Promise<void>;
  stopService(start: number): Promise<void>;
  requestFocus(start: number): Promise<boolean>;
  abandonFocus(start: number): Promise<void>;
}

export interface VoiceApi {
  presence(channel: string): Promise<Result<VoicePresenceV1 | VoicePresenceV3>>;
  voiceSession(channel: string): Promise<VoiceSessionResult>;
  reportTransmit(channel: string, state: VoiceTransmitState, signal: AbortSignal): Promise<TransmitAnswer>;
  claimCamera(channel: string, startedAt?: string): Promise<CameraClaimResult>;
  releaseCamera(channel: string, startedAt: string): Promise<unknown>;
}

export interface ControllerOptions {
  readonly api: VoiceApi;
  readonly native: NativePort;
  readonly newRoom: () => RoomPort;
  readonly clock: Clock;
  readonly random: () => number;
  // The signed-in principal's id; the presence check compares with it.
  readonly me: () => number;
  readonly log: (message: string) => void;
  // Wall-clock milliseconds [Date.now]. Timers pause in the background, so
  // waits that must not outlive a freeze are measured with this, not ticks.
  readonly now?: () => number;
  // Registers values the diagnostics must never show from a LiveKit grant.
  readonly hold?: (...secrets: string[]) => void;
  // How often presence is read while a channel is open, in ms.
  readonly pollEvery?: number;
}

export const pollEvery = 3000;
// How long Android may take to start the service, and to answer the request for
// the focus, in ms. Android itself gives an app five seconds to show a service
// it has started. And how long leaving waits for it to take them back.
export const androidWait = 5000;
export const giveBackWait = 1500;
const noAndroid = 'Android took too long to start voice. Join again.';
const noServer = 'Could not reach the server.';
const unreachable = 'Could not connect to voice. Voice may be unavailable on this server.';
// How long conchd may go on listing this phone in a room it has left, in ms: two
// of its passes, as the browser allows for (web/src/voice/departure.ts). And how
// often a new join looks again meanwhile.
export const departureBound = 3000;
export const lookAgain = 500;
// How often a join that never worked is turned away before it ends with the
// sentence. LiveKit may have replaced the room just then, so it is more than one.
export const turnedAwayMax = 4;
const away = 'Voice ended while the app was away. Join again when you want to talk.';
const focusDenied = 'Another app has the audio (a call, perhaps), so the microphone stays shut. Come back to this screen when it is done.';
const goneLine = 'The microphone stopped. Check the app’s microphone permission, then leave and join again.';
const heldTooLong = 'The microphone shut after 30 s of one press. Release and press again.';

const initial: VoiceState = {
  phase: 'idle',
  channel: null,
  why: null,
  warning: null,
  muted: false,
  deafened: false,
  mode: 'ptt',
  listenOnly: false,
  server: null,
  transmitting: false,
  gateOpen: false,
  openDead: false,
  blocked: [],
  participants: [],
  note: null,
  camera: cameraOff,
  cameraOn: false,
  cameraExtra: null,
  route: '',
  level: 0,
};

export class VoiceController {
  private readonly o: ControllerOptions;
  private s: VoiceState = initial;
  private readonly listeners = new Set<() => void>();
  readonly gate: TransmitGate;
  private readonly openMic: OpenMicrophone;
  readonly lifecycle: Lifecycle;
  private readonly camera: CameraControls;
  // The Voice view is open; who holds a camera claim (presence).
  private viewing = false;
  private claimed: ReadonlySet<number> = new Set();
  private readonly reports: ReportQueue;
  private readonly transmitter: Transmitter;
  private room: RoomPort | null = null;
  // Numbers each join and each connection: a late answer from an older one
  // does nothing.
  private attempt = 0;
  private retries = 0;
  // This join got all the way once, the microphone included.
  private everConnected = false;
  // LiveKit let this join in once, whatever became of it.
  private letIn = false;
  // How often this join was turned away before it got all the way.
  private turnedAway = 0;
  // The channel whose room this phone left last, and when.
  private departed: { readonly channel: string; readonly at: number } | null = null;
  // The attempt that is asking for a lost focus again now.
  private regaining = -1;
  // The last join that asked for the service and the focus.
  private taken = 0;
  private held = false;
  // Nothing but the lifecycle holds the gate shut (applyBlock).
  private unblocked = false;
  // The device ended this connection's microphone: there is none to send.
  private micGone = false;
  private retryTimer: unknown = null;
  private pollTimer: unknown = null;
  private polling: string | null = null;
  // Numbers the chains of reads: one overtaken by readPresenceNow ends.
  private pollTurn = 0;
  // The last presence read was of a version that can say server_muted.
  private tellsMutes = false;
  // The channel whose Voice view is on screen, joined or not (watch).
  private viewedChannel: string | null = null;
  // The audio focus is gone and the OS will not give it back unasked: a
  // permanent loss, or a request that was denied. Cleared by a gain, a grant,
  // Leave and tear-down.
  private focusLost = false;
  // The microphone of this connection: whether it is away for want of the
  // permission, and whether this call had it before (its loss is then news).
  private micAway = false;
  private hadMic = false;
  // The attempt that connected: leaving ends it before the room is gone.
  private live = -1;
  // What presence last said of the person's own mute. outdated: the permission
  // came back after that, so presence is behind until it says otherwise.
  private saidMuted = false;
  private outdated = false;
  // A report conchd does not take may be let go of: the press it is about ended
  // with the permission, and nothing was pressed since.
  private reportsExcused = false;
  private liftedTimer: unknown = null;

  constructor(options: ControllerOptions) {
    this.o = options;
    this.transmitter = new Transmitter({
      clock: options.clock,
      reports: { push: (state, done) => this.reports.push(state, done) },
      setSending: (on) => this.room?.setSending(on) ?? Promise.resolve(),
      onTransmitting: (transmitting) => this.set({ transmitting }),
    });
    this.reports = new ReportQueue({
      clock: options.clock,
      send: (state, signal) => {
        const channel = this.s.channel;
        return channel === null ? Promise.resolve('no_session') : options.api.reportTransmit(channel, state, signal);
      },
      onEvent: (event) => this.onReport(event),
    });
    this.gate = new TransmitGate(
      options.clock,
      (open) => {
        // A gate that shut while the press was still held was the bound.
        if (!open && this.held) {
          this.held = false;
          this.set({ note: heldTooLong });
        }
        this.set({ gateOpen: open });
        if (open) {
          this.reportsExcused = false;
          if (this.s.server === 'lifted') this.say(null);
        }
        this.room?.prepare(open);
        this.transmitter.onGate(open);
      },
      { max: phoneMax },
    );
    this.openMic = new OpenMicrophone({
      clock: options.clock,
      listen: (on) => this.room?.listen(on),
      onDead: (openDead) => {
        if (openDead) options.log('the open microphone gets no samples');
        this.set({ openDead });
      },
    });
    this.camera = new CameraControls(
      {
        api: { claimCamera: (c, at) => options.api.claimCamera(c, at), releaseCamera: (c, at) => options.api.releaseCamera(c, at) },
        permission: () => options.native.ensureCameraPermission(),
        blocked: () => this.lifecycle.blocked,
        clock: options.clock,
        now: options.now ?? Date.now,
      },
      () => {
        this.set({ camera: this.camera.state, cameraOn: this.camera.on, cameraExtra: this.camera.extra });
      },
    );
    this.lifecycle = new Lifecycle(this.gate, this.camera.client);
  }

  // ---- state

  get state(): VoiceState {
    return this.s;
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  private set(patch: Partial<VoiceState>): void {
    this.s = { ...this.s, ...patch };
    for (const l of [...this.listeners]) l();
  }

  // ---- join and leave

  // join starts the presence check. If the person's own principal is already
  // in the room, the phone waits in 'confirm' for confirmJoin.
  async join(channel: string): Promise<void> {
    if (this.s.phase !== 'idle') return;
    const mine = ++this.attempt;
    this.camera.reset();
    this.forgetMute();
    this.set({ ...initialFor(this.s), phase: 'checking', channel, why: null, warning: null, note: null });
    let presence = await this.o.api.presence(channel);
    // The person may be listed only because this phone was there a moment ago
    // (#3712). That is not another device, so it is given the time to go.
    while (mine === this.attempt && presence.ok && this.lists(presence.value) && this.justLeft(channel)) {
      await this.after(lookAgain);
      if (mine !== this.attempt) return;
      presence = await this.o.api.presence(channel);
    }
    if (mine !== this.attempt) return;
    if (!presence.ok) {
      this.fail(presence.failure === 'network' ? noServer : 'Could not read who is in this voice room.');
      return;
    }
    if (!presence.value.configured || !presence.value.available) {
      this.fail('Voice is not available on this server right now.');
      return;
    }
    if (this.lists(presence.value)) {
      this.set({
        phase: 'confirm',
        warning: 'You are already in this voice room on another device. Joining here takes your place: the other device will stop.',
      });
      return;
    }
    await this.start(channel, mine);
  }

  // lists says whether presence has the person in the room.
  private lists(presence: VoicePresenceV1 | VoicePresenceV3): boolean {
    const me = this.o.me();
    return presence.rooms.flatMap((r) => r.audience === undefined ? r.participants : []).some((p) => p.principal_id === me);
  }

  private justLeft(channel: string): boolean {
    if (this.departed?.channel !== channel) return false;
    const ago = this.nowMs() - this.departed.at;
    // (Less than nothing is the phone's clock set back.)
    return ago >= 0 && ago < departureBound;
  }

  private nowMs(): number {
    return (this.o.now ?? Date.now)();
  }

  // confirmJoin is the person agreeing to the displacement.
  async confirmJoin(): Promise<void> {
    const channel = this.s.channel;
    if (this.s.phase !== 'confirm' || channel === null) return;
    await this.start(channel, this.attempt);
  }

  cancelJoin(): void {
    if (this.s.phase !== 'confirm') return;
    this.attempt++;
    this.set({ phase: 'idle', warning: null });
  }

  private async start(channel: string, mine: number): Promise<void> {
    this.set({ phase: 'joining', warning: null });
    const permission = await this.o.native.ensurePermissions();
    if (mine !== this.attempt) return;
    if (permission === 'microphone_denied') {
      this.fail('Voice needs the microphone. Allow it for this app in Android settings, then join again.');
      return;
    }
    this.retries = 0;
    this.everConnected = false;
    this.letIn = false;
    this.turnedAway = 0;
    this.taken = mine;
    try {
      // From the Join press, with the activity visible (Android 14, M-P3).
      if (!(await this.answered(this.startService(mine)))) {
        this.act({ kind: 'stop', why: noAndroid }, mine);
        return;
      }
    } catch (e) {
      if (mine !== this.attempt) return;
      this.o.log(`service refused: ${errorName(e)}`);
      this.fail(`Android would not start the voice service (${errorName(e)}).`);
      return;
    }
    if (mine !== this.attempt) return;
    const focus = await this.answered(this.askFocus(mine));
    if (mine !== this.attempt) return;
    if (!focus) {
      this.act({ kind: 'stop', why: noAndroid }, mine);
      return;
    }
    this.applyFocus(focus.value);
    await this.connect(channel, mine);
  }

  // startService starts the service for a join, and askFocus asks for the audio
  // focus. Both come to an end of their own, however late: what comes after the
  // person has left, or after the wait below, is given back. It is given back by
  // its join's number, so that it takes nothing from a newer join.
  private async startService(mine: number): Promise<void> {
    await this.o.native.startService(mine);
    if (mine !== this.attempt) void this.o.native.stopService(mine).catch(() => undefined);
  }

  private async askFocus(mine: number): Promise<boolean> {
    const granted = await this.o.native.requestFocus(mine).catch(() => false);
    if (mine === this.attempt || !granted) return granted;
    void this.o.native.abandonFocus(mine).catch(() => undefined);
    return false;
  }

  // answered waits for Android's answer, up to ms. null is no answer.
  private async answered<T>(answer: Promise<T>, ms = androidWait): Promise<{ readonly value: T } | null> {
    let timer: unknown;
    const late = new Promise<null>((resolve) => {
      timer = this.o.clock.setTimeout(() => { resolve(null); }, ms);
    });
    try {
      return await Promise.race([answer.then((value) => ({ value })), late]);
    } finally {
      this.o.clock.clearTimeout(timer);
    }
  }

  // giveBack lets go of the focus and the service of the join numbered taken. An
  // answer that stays away doesn't keep the person from leaving.
  private async giveBack(taken: number): Promise<void> {
    const { native } = this.o;
    await this.answered(native.abandonFocus(taken).catch(() => undefined), giveBackWait);
    if (taken === this.taken) this.clearFocus();
    await this.answered(native.stopService(taken).catch(() => undefined), giveBackWait);
  }

  // applyFocus is the answer to a focus request: granted lifts an interruption
  // left by an earlier loss; denied holds the block and says so.
  private applyFocus(granted: boolean): void {
    this.focusLost = !granted;
    this.held = false;
    const before = this.lifecycle.reasons;
    this.lifecycle.interrupted(!granted);
    this.lifecycleChanged(before);
    if (!granted) this.set({ note: focusDenied });
  }

  // regainFocus asks for the focus again, once the app is active and connected
  // after a permanent loss. A grant only lifts the block: the gate's latch
  // stays, and talking needs a fresh press.
  private async regainFocus(): Promise<void> {
    const mine = this.attempt;
    // Not while leaving: the focus has been given back then, or will be at once,
    // and nobody would give back another.
    if (!this.focusLost || this.live !== mine || (this.s.phase !== 'connected' && this.s.phase !== 'reconnecting')) return;
    // One request at a time: a second would take the place of the first, and only
    // one of the two answers would be believed.
    if (this.regaining === mine) return;
    this.regaining = mine;
    const focus = await this.answered(this.askFocus(mine));
    if (mine !== this.attempt) return;
    this.regaining = -1;
    if (this.focusLost && focus?.value === true) this.applyFocus(true);
  }

  // clearFocus forgets the interruption after the focus was abandoned: nothing
  // will ever send the gain, so it must not outlive the room.
  private clearFocus(): void {
    this.focusLost = false;
    const before = this.lifecycle.reasons;
    this.lifecycle.interrupted(false);
    this.lifecycleChanged(before);
  }

  private async connect(channel: string, mine: number): Promise<void> {
    const session = await this.o.api.voiceSession(channel);
    if (mine !== this.attempt) return;
    if (!session.ok) {
      this.camera.refused();
      // No answer from conchd says nothing of voice. A first join says which.
      const silent = session.failure === 'network' && !this.letIn;
      this.act(silent ? { kind: 'stop', why: noServer } : afterRefusal(session), mine);
      return;
    }
    const grant = session.value.rooms.find((g) => g.audience === undefined);
    if (grant === undefined) {
      this.act({ kind: 'stop', why: 'This channel has no voice room for everyone.' }, mine);
      return;
    }
    // Register the room and credentials before the SDK can log them. The
    // grant's address, host and host:port are also held whatever shape they take.
    const target = /^[a-z][a-z0-9+.-]*:\/\/([^/?#]+)/i.exec(session.value.livekit_url)?.[1];
    this.o.hold?.(grant.room, grant.token, session.value.livekit_url, ...(target === undefined ? [] : [target, target.replace(/:\d+$/, '')]));
    const room = this.o.newRoom();
    this.room = room;
    this.transmitter.reset();
    const events: RoomEvents = {
      onConnected: () => {
        if (mine === this.attempt && room === this.room) this.letIn = true;
      },
      onReconnecting: () => {
        if (mine !== this.attempt) return;
        this.set({ phase: 'reconnecting' });
        this.applyBlock();
        this.updateWants();
        // A tap still waiting must not start a capture on this connection.
        this.camera.abandonTap();
      },
      onReconnected: () => {
        if (mine !== this.attempt) return;
        this.set({ phase: 'connected' });
        this.applyBlock();
        this.updateWants();
        // The SDK's own reconnect: the camera's claim is named again.
        void this.camera.reconnected();
      },
      onDisconnected: (cause) => {
        if (mine !== this.attempt || room !== this.room) return;
        this.o.log(`disconnected: ${cause}`);
        // The capture stops, or is held for the next connection, before
        // anything else is decided (disconnect.ts cameraAfter).
        this.camera.lost(cameraAfter(cause));
        this.act(afterDisconnect(cause), mine);
      },
      onCameraEnded: (cause) => {
        if (mine !== this.attempt || room !== this.room) return;
        this.camera.ended(cause);
      },
      onMicrophoneEnded: () => {
        if (mine !== this.attempt) return;
        // Permission revoked or the device lost (M-I3): the gate is blocked, the
        // person is told, and nothing retries.
        this.micGone = true;
        this.set({ note: goneLine, muted: true });
        this.applyBlock();
      },
      onMicrophoneClosed: () => {
        if (mine === this.attempt && room === this.room) this.microphoneClosed();
      },
      onMicrophoneOpen: () => {
        if (mine === this.attempt && room === this.room) this.microphoneOpen();
      },
    };
    // LiveKit's word on the permission is followed from here.
    this.live = mine;
    this.micAway = !grant.can_publish;
    this.outdated = false;
    this.reportsExcused = false;
    this.micGone = false;
    try {
      await room.connect(session.value.livekit_url, grant.token, grant.can_publish, events);
    } catch (e) {
      if (mine !== this.attempt || room !== this.room) return;
      this.o.log(`connect failed: ${errorName(e)}`);
      this.dropRoom();
      // With no word from the SDK before it: no connection, or no microphone.
      this.act(this.everConnected ? { kind: 'retry' } : { kind: 'stop', why: unreachable }, mine);
      return;
    }
    if (mine !== this.attempt || room !== this.room) {
      void room.disconnect();
      return;
    }
    this.everConnected = true;
    this.retries = 0;
    room.setDeafened(this.s.deafened);
    if (!this.micAway) this.hadMic = true;
    this.set({ phase: 'connected', why: null, listenOnly: this.micAway });
    this.judgeMute();
    this.camera.connected(channel, room.camera);
    this.updateWants();
    this.startPolling(channel);
    if (this.micAway) this.readPresenceNow();
  }

  // ---- a moderator's mute (#3610)

  // microphoneClosed is LiveKit having taken the permission away; the room has
  // let go of the capture. The gate shuts at once, with no tail, before the
  // person is told anything.
  private microphoneClosed(): void {
    this.o.log('microphone closed by the server');
    this.micAway = true;
    this.outdated = false;
    // Not the bound on one press.
    this.held = false;
    this.gate.setBlocked(true);
    // conchd may refuse what is still to be reported of the press just ended.
    this.reportsExcused = true;
    // While connecting nothing is shown yet: the connection says it (connect).
    if (!this.inRoom()) return;
    this.set({ listenOnly: true });
    this.judgeMute();
    this.readPresenceNow();
  }

  // microphoneOpen is the microphone published, muted. It opens nothing: the
  // gate wants a fresh press, or a pause and new speech.
  private microphoneOpen(): void {
    const back = this.micAway;
    if (back) this.o.log('microphone opened by the server');
    this.micAway = false;
    this.micGone = false;
    this.hadMic = true;
    this.outdated = this.saidMuted;
    if (!this.inRoom()) return;
    this.set({ listenOnly: false });
    this.judgeMute();
    // A read under way began before this, so its answer isn't waited for.
    if (back) this.readPresenceNow();
  }

  // judgeMute works out what the person is told, and whether the gate is held
  // shut, after a change of either word.
  private judgeMute(): void {
    const says = nextSays(this.s.server, { muted: this.saidMuted && !this.outdated, away: this.micAway, had: this.hadMic });
    if (says !== this.s.server) this.say(says);
    this.applyBlock();
  }

  private say(says: MuteSays): void {
    if (this.liftedTimer !== null) this.o.clock.clearTimeout(this.liftedTimer);
    this.liftedTimer = says !== 'lifted' ? null : this.o.clock.setTimeout(() => {
      this.liftedTimer = null;
      this.set({ server: null });
    }, liftedFor);
    this.set({ server: says });
  }

  // ownPresence is presence's word on the person. One that does not list them
  // (they have only just joined) says nothing.
  private ownPresence(participants: readonly VoicePerson[]): void {
    const own = participants.find((p) => p.principal_id === this.o.me());
    if (own === undefined || this.live !== this.attempt || !this.inRoom()) return;
    this.saidMuted = serverMuted(own);
    if (!this.saidMuted) this.outdated = false;
    this.judgeMute();
  }

  private inRoom(): boolean {
    return this.s.phase === 'connected' || this.s.phase === 'reconnecting';
  }

  private forgetMute(): void {
    if (this.liftedTimer !== null) this.o.clock.clearTimeout(this.liftedTimer);
    this.liftedTimer = null;
    this.micAway = false;
    this.hadMic = false;
    this.saidMuted = false;
    this.outdated = false;
    this.reportsExcused = false;
  }

  // act carries out the disconnect table's answer. A first connection that fails
  // is not retried in a loop: voice is unavailable (M-R4). One that LiveKit had
  // let in is retried. This is asked here, and not only where connect's error is
  // caught, because the SDK sends its Disconnected event before that error
  // (#3748). A join that is only ever turned away asks conchd again at once,
  // then with the retry's waits, and ends after turnedAwayMax.
  private act(next: Next, mine: number): void {
    if (mine !== this.attempt) return;
    switch (next.kind) {
      case 'stop':
        void this.leave(next.why, false);
        return;
      case 'new_session': {
        const turned = this.everConnected ? 0 : ++this.turnedAway;
        if (turned >= turnedAwayMax) {
          void this.leave(unreachable, false);
          return;
        }
        this.dropRoom();
        void this.afterAway(mine, turned < 2 ? 0 : retryDelay(turned - 2, this.o.random));
        return;
      }
      case 'retry': {
        if (!this.letIn) {
          void this.leave(unreachable, false);
          return;
        }
        this.dropRoom();
        void this.afterAway(mine, retryDelay(this.retries++, this.o.random));
        return;
      }
    }
  }

  // afterAway decides, after a connection ended: while the app is away the
  // phone leaves voice and says so (M-L7); in the foreground it connects again
  // through conchd, with the gate shut.
  private afterAway(mine: number, delay: number): void {
    const channel = this.s.channel;
    if (channel === null) return;
    if (this.lifecycle.blocked) {
      void this.leave(away, false);
      return;
    }
    this.set({ phase: 'reconnecting' });
    this.retryTimer = this.o.clock.setTimeout(() => {
      this.retryTimer = null;
      if (mine !== this.attempt) return;
      void this.connect(channel, mine);
    }, delay);
  }

  private dropRoom(): void {
    const room = this.room;
    this.room = null;
    this.transmitter.reset();
    this.reports.reset();
    this.applyBlock();
    if (room !== null) void room.disconnect().catch(() => undefined);
    this.claimed = new Set();
  }

  // leave is the Leave button, in voice and while joining. graceful waits
  // (briefly) for the microphone to mute and `stopped` to be reported before the
  // room goes.
  async leave(why: string | null = null, graceful = true): Promise<void> {
    if (this.s.phase === 'idle') return;
    const mine = ++this.attempt;
    const taken = this.taken;
    this.clearRetry();
    this.held = false;
    this.gate.shut();
    this.applyBlock();
    // The capture stops first, then the claim is released while the room and
    // the credential still stand.
    await this.camera.stop('left');
    if (graceful && this.room !== null) {
      await Promise.race([this.transmitter.idle(), this.after(1500)]);
      await this.reports.drain(1500);
    }
    if (mine !== this.attempt) return;
    // Also while connecting: LiveKit may have let the phone in by now.
    if (this.s.channel !== null && (this.room !== null || this.letIn)) this.departed = { channel: this.s.channel, at: this.nowMs() };
    this.letIn = false;
    this.dropRoom();
    // Once more, after the room is gone: a camera tap that was still in
    // flight when Leave began must not turn the camera on afterwards.
    await this.camera.stop('left');
    await this.giveBack(taken);
    // Left or signed out again meanwhile: that one says how it ended.
    if (mine !== this.attempt) return;
    this.forgetMute();
    this.set({ ...initialFor(this.s), phase: 'idle', channel: this.s.channel, why, warning: null, participants: [], transmitting: false, gateOpen: false });
    // Presence follows the channel on screen again.
    if (this.viewedChannel !== null) this.startPolling(this.viewedChannel);
  }

  // tearDown is the credential gone (a 401): media first, no waiting, and no
  // report is sent with a dead bearer. The app shows signed out after it.
  async tearDown(): Promise<void> {
    const mine = ++this.attempt;
    this.clearRetry();
    this.stopPolling();
    this.held = false;
    this.gate.shut();
    this.applyBlock();
    // The capture stops now (synchronously, inside stop), the room is dropped,
    // and only then is the release awaited: a claim that hangs (up to 10 s)
    // must not keep the room, the focus and the service up.
    const stopped = this.camera.stop('left');
    this.dropRoom();
    await this.giveBack(this.taken);
    await stopped;
    // A join begun meanwhile, with a new credential, is not this one's to forget.
    if (mine !== this.attempt && this.s.phase !== 'idle') return;
    this.forgetMute();
    this.set({ ...initial, camera: this.camera.state, cameraOn: this.camera.on, cameraExtra: this.camera.extra });
  }

  private fail(why: string): void {
    this.attempt++;
    this.set({ phase: 'idle', why, warning: null });
    this.o.log(`join failed: ${why}`);
  }

  private after(ms: number): Promise<void> {
    return new Promise((resolve) => {
      this.o.clock.setTimeout(resolve, ms);
    });
  }

  private clearRetry(): void {
    if (this.retryTimer !== null) this.o.clock.clearTimeout(this.retryTimer);
    this.retryTimer = null;
  }

  // ---- presence

  // watch reads the presence of the channel on screen. While the phone is in
  // voice in one channel, presence follows that one, whatever is on screen: a
  // Voice view of another channel neither replaces the joined room's
  // participants nor stops their polling.
  watch(channel: string | null): void {
    const was = this.viewedChannel;
    this.viewedChannel = channel;
    const joined = this.s.phase === 'idle' ? null : this.s.channel;
    // The joined channel's Voice view closing takes the level probe, and with
    // it the open microphone's samples, so the gate must not stay open: it
    // shuts, arms the resume latch, and a held press ends.
    if (channel === null && joined !== null && was === joined) {
      this.held = false;
      this.gate.shutAndArm();
    }
    this.listen();
    if (channel === null) {
      if (was !== null && joined !== null && was !== joined) return;
      this.stopPolling();
      return;
    }
    if (joined !== null && channel !== joined) return;
    this.startPolling(channel);
  }

  private startPolling(channel: string): void {
    if (this.polling === channel) return;
    this.stopPolling();
    this.polling = channel;
    this.poll(channel);
  }

  // readPresenceNow reads the joined channel's presence without waiting for the
  // next turn: the microphone was closed or opened, and presence may say why. A server
  // that can't say (version 1) is not asked.
  private readPresenceNow(): void {
    const channel = this.polling;
    if (channel === null || channel !== this.s.channel || !this.tellsMutes) return;
    if (this.pollTimer !== null) this.o.clock.clearTimeout(this.pollTimer);
    this.pollTimer = null;
    this.poll(channel);
  }

  private poll(channel: string): void {
    const mine = ++this.pollTurn;
    const tick = async (): Promise<void> => {
      const result = await this.o.api.presence(channel);
      if (this.polling !== channel || mine !== this.pollTurn) return;
      if (result.ok) {
        this.tellsMutes = result.value.schema === 'conch.voice_presence.v3';
        const room = result.value.rooms.find((r) => r.audience === undefined);
        this.set({ participants: room?.participants ?? [] });
        this.claimed = claimedIn(room?.participants ?? []);
        this.camera.presence(result.value.camera_ended);
        this.updateWants();
        if (channel === this.s.channel) this.ownPresence(room?.participants ?? []);
      }
      this.pollTimer = this.o.clock.setTimeout(() => void tick(), this.o.pollEvery ?? pollEvery);
    };
    void tick();
  }

  private stopPolling(): void {
    this.polling = null;
    if (this.pollTimer !== null) this.o.clock.clearTimeout(this.pollTimer);
    this.pollTimer = null;
  }

  // ---- the controls

  setMuted(muted: boolean): void {
    if (this.micGone && !muted) {
      this.set({ note: goneLine });
      return;
    }
    this.set({ muted });
    this.applyBlock();
  }

  setDeafened(deafened: boolean): void {
    this.set({ deafened });
    this.room?.setDeafened(deafened);
    this.applyBlock();
  }

  setMode(mode: GateMode): void {
    this.set({ mode });
    this.gate.setMode(mode);
    this.listen();
  }

  press(): void {
    this.held = true;
    this.set({ note: null });
    this.gate.press();
    if (!this.gate.open) this.held = false;
  }

  release(): void {
    this.held = false;
    this.gate.release();
  }

  // cancel is a touch cancel (the system took the touch).
  cancel(): void {
    this.held = false;
    this.gate.cancel();
  }

  // level is the microphone level, for the open microphone.
  level(value: number): void {
    this.openMic.sample();
    this.gate.level(value);
    if (value !== this.s.level) this.set({ level: value });
  }

  // applyBlock works out whether the gate is held shut. No connection holds it
  // shut too, and so does Leave from its first step: the room stands a little
  // longer then, until the last report is out.
  private applyBlock(): void {
    const s = this.s;
    const blocked = this.room === null || this.live !== this.attempt || s.phase !== 'connected' || s.muted || s.deafened || s.listenOnly || s.server === 'muted';
    // A press it ends is not the bound on one press.
    if (blocked) this.held = false;
    this.gate.setBlocked(blocked);
    this.unblocked = !blocked;
    this.listen();
  }

  // listen keeps the device recording while speech could open the gate, and not
  // otherwise. The Voice view of this channel has the level probe.
  private listen(): void {
    this.openMic.want(this.unblocked && this.s.mode === 'open' && !this.lifecycle.blocked && this.viewedChannel === this.s.channel);
  }

  // ---- the lifecycle: the app's bridge feeds these (lifecycle.ts)

  appState(state: AppState): void {
    this.held = false;
    const before = this.lifecycle.reasons;
    this.lifecycle.appState(state);
    this.lifecycleChanged(before);
    if (state === 'active') void this.regainFocus();
  }

  screenLocked(locked: boolean): void {
    this.held = false;
    const before = this.lifecycle.reasons;
    this.lifecycle.screenLocked(locked);
    this.lifecycleChanged(before);
  }

  // activityStopped is the activity stopped (leaving the app) or started again.
  activityStopped(stopped: boolean): void {
    this.held = false;
    const before = this.lifecycle.reasons;
    this.lifecycle.activityStopped(stopped);
    this.lifecycleChanged(before);
  }

  interrupted(interrupted: boolean, permanent = false): void {
    this.held = false;
    if (!interrupted) this.focusLost = false;
    else if (permanent) this.focusLost = true;
    const before = this.lifecycle.reasons;
    this.lifecycle.interrupted(interrupted);
    this.lifecycleChanged(before);
  }

  // lifecycleChanged publishes the reasons now holding, and tells the camera
  // when one has begun (a camera tap waiting for the foreground gives up).
  private lifecycleChanged(before: readonly string[]): void {
    const now = this.lifecycle.reasons;
    for (const r of now) if (!before.includes(r)) this.camera.blockBegan(r);
    this.set({ blocked: now });
    this.listen();
    this.updateWants();
  }

  // ---- the camera

  // cameraTap is the camera button, the only thing that turns it on.
  async cameraTap(): Promise<void> {
    const channel = this.s.channel;
    const room = this.room;
    if (channel === null || room === null || this.s.phase !== 'connected') return;
    // A moderator's mute is of the microphone alone.
    await this.camera.tap(channel, room.camera, this.s.listenOnly && this.s.server !== 'muted');
  }

  // setViewing says whether the Voice view is open: cameras are received only
  // while it is.
  setViewing(viewing: boolean): void {
    this.viewing = viewing;
    this.updateWants();
  }

  // updateWants tells the room which cameras to receive. Nothing is received
  // when the view is closed, the app is away, or the phone is not connected.
  private updateWants(): void {
    // Presence is read for the joined channel only (watch): wants built from
    // another channel's claims would name the wrong people.
    const connected = this.s.phase === 'connected' && this.room !== null && this.polling === this.s.channel;
    const wants: CameraWants = connected
      ? { viewing: this.viewing, shown: !this.lifecycle.blocked, claimed: this.claimed }
      : noCameras;
    this.room?.watchCameras(wants);
  }

  // taskRemoved is the app swiped away: voice ends with it.
  taskRemoved(): void {
    void this.tearDown();
  }

  // routeChanged is an audio device attached or detached. The microphone may
  // have switched, so a gate that is open shuts (conch-voice.md section 3) and
  // the person presses again (M-B2).
  routeChanged(route: string): void {
    this.set({ route });
    if (this.gate.open) {
      this.held = false;
      // Shut, and arm the resume latch, so the open microphone does not
      // reopen on the sound that is still there.
      this.gate.shutAndArm();
    }
  }

  private onReport(event: ReportEvent): void {
    switch (event) {
      case 'ok':
      case 'retrying':
        return;
      case 'rate_limited':
        if (this.reportsExcused) return;
        this.set({ note: 'Talking too fast for the server. Wait a moment.' });
        return;
      case 'gave_up':
      case 'no_session':
        // About the press that the closed microphone ended: nothing is sent any
        // more, so the call goes on without it.
        if (this.reportsExcused) return;
        // A report that cannot be delivered: the connection is dropped and
        // conchd decides (a late request is worse than none).
        if (this.room !== null) {
          this.camera.lost('keep');
          this.act({ kind: 'new_session' }, this.attempt);
        }
        return;
      case 'unauthorized':
        // The api client has raised the auth signal; the app tears down.
        return;
    }
  }
}

function initialFor(s: VoiceState): VoiceState {
  // What a new join keeps from the last: the person's choices.
  return { ...initial, muted: s.muted, deafened: s.deafened, mode: s.mode, route: s.route, blocked: s.blocked, camera: s.camera, cameraOn: s.cameraOn, cameraExtra: s.cameraExtra };
}

function errorName(e: unknown): string {
  if (e instanceof Error) return e.message === '' ? e.name : e.message;
  return 'unknown';
}
