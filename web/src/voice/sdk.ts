// The one file that imports the LiveKit SDK. It adapts the SDK's Room to the
// small Room interface of connection.ts, and quiets the SDK's logging.
//
// The microphone is captured here with echo cancellation, noise suppression and
// auto gain on, unless the person has turned voice processing off for it
// (issue #659), muted, published once, and muted again straight after
// publishing, as conch-voice.md section 3 does: the SDK enables a track when it
// publishes it, and again when it republishes after a long interruption, so the
// track is muted after each unless the gate is open. The client counts as
// connected only after that mute. A remote unmute (LiveKit's room API can ask
// for one) is undone the same way while the gate is shut. The mute before
// publishing is so that LiveKit never lists the microphone unmuted at a join
// (issue #501; publishMicrophone).
//
// The microphone is the person's choice (issue #658): a device by id,
// captured exactly or not at all, or the system default, which follows the
// computer's sound settings. The capture is published as a track the page
// provides, so the SDK never captures a device by itself: not the first
// device listed after a device change, not the default when a capture ends
// while the gate is open, and not on the next unmute after an end. Every
// change of device is the page's own restart of the track, which keeps the
// publication and its mute. A capture that ends, or a chosen device that is
// no longer listed, is lost: its capture is stopped and the client is told,
// and nothing is captured again until the person chooses.
//
// The permission to publish the microphone can go while the connection stays
// (issue #3565). LiveKit then closes the track, and the SDK takes it down but
// leaves its capture open: this adapter lets the capture go, so the browser's
// microphone indicator goes off, and tells the client. That track is never
// used again. When the permission is back the client asks for a new capture
// and publish, muted, as at a join. Only a change of the microphone's own
// permission does any of this: conchd writes the whole permission again at
// every camera and share claim.
//
// The speakers are the person's choice too (issue #660), where the browser
// lets a page choose them: every voice, and a watched share's sound, plays
// on the output chosen, or on the system default (the empty id). The SDK
// keeps the choice for tracks and people that come later. When the output
// in use goes, the SDK moves sound to another one by itself, and the client
// is told where; on the system default it is put back on the system default.
//
// Each other person has a volume of their own on this page (issue #661), 0
// to 1, kept by principal. It is set here on the element that plays their
// microphone, when it is attached and at every change: the SDK keeps a volume
// for an element attached later only when it is not 0, so a person turned
// right down would come back at full volume. Deafen is the element's mute,
// which is apart from its volume. Someone at 0 has both: a browser may keep an
// element at full volume whatever the page sets (iPhone and iPad do), and
// someone muted would be heard there. A share's sound has a volume of its own,
// in the watch view, and is never touched here.
//
// Leave can come at any point of a connection. Once the adapter is closed,
// every step that resumes after an await stops, and a microphone or screen
// captured or published after the close is stopped, so nothing keeps a device
// open.
//
// Screen share (issue #444). The sharer chooses the capture's caps. The
// default is 1080p at 30 fps (a saved choice is kept). The picture
// has lower simulcast layers where it is larger: 720p at up to 30 fps, and
// beneath it the preview layer, 320x180 at 5 fps (issue #2556); its sound is
// published as music. Tracks are subscribed by choice, not automatically:
// every microphone, a share's picture and sound only while this page watches
// it, and a previewed share's picture alone, at its lowest layer. Adaptive
// stream asks LiveKit for the layer the watch view's size needs (none while
// it is hidden), and dynacast lets a sharer stop encoding a layer nobody
// receives, the preview layer included.
//
// A share outlives a renewed room (issue #516): the capture is taken off the
// old connection without being stopped (keepScreen) and published on the next
// (adoptScreen), with the same options. The SDK would stop every local track
// when the server ends a connection (a deleted room does), so it is told not
// to stop a track it unpublishes: this adapter stops every track itself, on
// stopScreen and on close.
//
// A share is published only once LiveKit has told this connection that the
// claim granted its sources (issue #525): conchd's answer to the claim can be
// read first, and the SDK refuses a source its last permission does not name.
//
// A capture kept while its publish is under way (a room renewed mid-publish,
// issue #535) is blanked at once: its tracks are disabled, so the old room is
// sent black frames and silence until the capture is adopted by the next
// connection. A track whose publish was under way is taken down when that
// publish completes, and the share's other track is not published at all.
//
// The camera (ADR-015, design §7). It is captured here alone, with
// createLocalVideoTrack, and only when the person presses the camera button
// or tests the camera: the device chosen exactly, or, with none chosen, the
// browser's own choice; at 1280x720 and 30 fps as an ideal, never exact. It
// is published as a track the page provides, so the SDK never captures a
// camera by itself, not another one when the device goes. It is published
// only once LiveKit has said the claim granted the camera (#525), with
// simulcast layers of 360p and 180p below a top layer of at most 1.2 Mbps.
// Stopping stops the capture at once, so the device light goes off, and then
// unpublishes it. A capture kept for the next connection is blanked (black
// frames) and published nowhere until it is adopted.
//
// Tracks are subscribed by kind and source together (S1): a microphone only
// if it is sound, a camera only if it is a picture, from someone presence
// shows holding a camera claim, and only while the call view is shown; a
// share's picture only if it is a picture, and its sound only if it is
// sound, while the share is watched. A track whose kind disagrees with its
// source is never subscribed, so a picture published as a microphone is never
// shown, and a sound published as a camera is never played.
import {
  AudioPresets,
  ConnectionState,
  DisconnectReason,
  EngineEvent,
  LocalAudioTrack,
  LocalVideoTrack,
  LogLevel,
  LoggerNames,
  PublishTrackError,
  Room as LiveKitRoom,
  RoomEvent,
  Track,
  TrackEvent,
  VideoPreset,
  VideoQuality,
  createLocalAudioTrack,
  createLocalVideoTrack,
  getBrowser,
  getLogger,
  supportsAudioOutputSelection,
  type AudioCaptureOptions,
  type ElementInfo,
  type LocalTrack,
  type LocalTrackPublication,
  type Participant,
  type RemoteParticipant,
  type RemoteTrack,
  type RemoteTrackPublication,
  type RemoteVideoTrack,
  type RoomConnectOptions,
  type RoomOptions,
  type ScreenShareCaptureOptions,
  type TrackPublication,
  type TrackPublishOptions,
  type VideoCaptureOptions,
} from 'livekit-client';
import { platform } from '../platform';
import type { PrivateCallSessionV1 } from '../schema/generated';
import type { CallMicrophone, PrivateCallMediaHandle } from '../calls/api';
import { deviceReason, errorName, findDevice, goneErrors, outputMoved, outputRefused, type Output } from './devices';
import { CallLine } from '../calls/line';
import type { DisconnectCause } from './disconnect';
import type { Camera, CameraProfile, KeptCamera } from './camera';
import type { CameraTrack, Microphone, Processing, Room, RoomEvents, ShareSink, ShareSurface } from './connection';
import { onPhoneHide, pageHiddenOnTouchPhone } from './phoneHide';
import { personOf, principalOf, publisherOf } from './presence';
import { maxPreviews, offersPreview, previewLayer, type Layer } from './previews';
import { LogRing, Redactor } from './redact';
import { autoFrameRate, defaultShareQuality, provisionalQuality, resolveAuto, settleQuality, type Captured, type KeptScreen, type SettledQuality, type SettledResolution, type ShareDirection, type ShareQuality, type ShareSample } from './share';
import { count, shareLimitation, shareVideo, type DiagnosticsSource, type ShareStats } from './stats';

export { principalOf };
export type { ShareStats } from './stats';

// One redactor and one ring for the page: the SDK's loggers are global.
export const redactor = new Redactor();
export const sdkLog = new LogRing(redactor);

let logging = false;

// quietSdk sets every SDK logger to warn and keeps its redacted records in the
// ring. The desktop also gets a fixed diagnostic without SDK data or context.
// Install the logger at module load, before the first connection.
//
// The level is not persisted: setLevel is called with persist=false, and the
// SDK's setLogLevel is not called at all, since it persists the level through
// loglevel to localStorage, or to a cookie where that is unavailable.
export function quietSdk(): void {
  if (logging) return;
  logging = true;
  const names = Object.values(LoggerNames) as string[];
  for (const name of names) {
    const logger = getLogger(name);
    logger.methodFactory = (method) => (message: unknown, context?: unknown) => {
      const text = typeof message === 'string' ? message : '';
      sdkLog.add(method, text, context);
      const report = platform.services.reportVoiceDiagnostic;
      if (report === undefined) return;
      if (method === 'warn') {
        report(/^not able to set (offer|answer), falling back to unmodified sdp$/.test(text) ? 'sdp-retry' : 'sdk-warning');
      } else if (method === 'error') {
        if (!/^unable to set (offer|answer)$/.test(text)) {
          report('sdk-error');
          return;
        }
        // PCTransport reports the final setDescription rejection here.
        // Match a known reason and leave SDP, credentials and error text out.
        const fields = typeof context === 'object' && context !== null && 'fields' in context ? context.fields : undefined;
        const error = typeof fields === 'object' && fields !== null && 'error' in fields ? fields.error : undefined;
        report(typeof error === 'string' && /A BUNDLE group contains a codec collision between|Bundled payload type collision/.test(error)
          ? 'sdp-bundle-collision'
          : 'sdp-rejected');
      }
    };
    logger.setLevel(LogLevel.warn, false);
  }
}

quietSdk();

// listOutputs lists the browser's outputs without asking for any device:
// permission requests off, so reading the list never captures one. An
// output the browser does not name is left out.
async function listOutputs(): Promise<readonly Output[]> {
  if (!supportsAudioOutputSelection()) return [];
  const outputs = await LiveKitRoom.getLocalDevices('audiooutput', false);
  return outputs.filter((d) => d.label !== '').map((d) => ({ id: d.deviceId, label: d.label }));
}

// RoomSpeakers is the output one room plays on, in channel voice and in a
// private call.
class RoomSpeakers {
  // The output chosen: '' is the system default.
  private output = '';

  constructor(private readonly room: LiveKitRoom) {}

  // switchTo plays every voice of the room on the output given ('' for the
  // system default): those playing now, and those to come on this connection.
  // Called before connecting, it is where the first track plays. A browser
  // that cannot choose is not asked. A refusal puts sound back where it was,
  // and rejects.
  async switchTo(id: string): Promise<void> {
    if (!supportsAudioOutputSelection()) return;
    const before = this.output;
    this.output = id;
    try {
      await this.room.switchActiveDevice('audiooutput', id);
    } catch (err) {
      // Some voices may have moved before the refusal: all go back.
      if (this.output === id) {
        this.output = before;
        await this.room.switchActiveDevice('audiooutput', before).catch(() => undefined);
      }
      throw err;
    }
  }

  // changed is the room's word that a device in use changed. A switch of our
  // own names the output chosen. Any other is the SDK's, after the output in
  // use went (or, on the system default, a change of the devices listed): the
  // system default is chosen again, and any other output is told (moved).
  changed(kind: MediaDeviceKind, id: string, moved: (id: string) => void): void {
    if (kind !== 'audiooutput' || id === this.output) return;
    if (this.output === '') {
      void this.room.switchActiveDevice('audiooutput', '').catch(() => undefined);
      return;
    }
    this.output = id;
    moved(id);
  }

  // settle puts one element on the output in use. The SDK does so itself for
  // any but the system default: an element left over from an earlier voice
  // stays on that voice's speakers then (issue #3824).
  settle(element: HTMLMediaElement): void {
    if (!supportsAudioOutputSelection() || element.sinkId === this.output) return;
    void element.setSinkId(this.output).catch(() => undefined);
  }
}

// A call room carries microphone audio only. Stop local tracks immediately
// on abort or room disconnect, even if the SDK is still negotiating a room
// or a publication. The person stream decides what happens to the call.
//
// The microphone is the person's saved device, and it is published muted when
// the call starts in push-to-talk: nothing is heard before the key is held.
//
// On a touch phone (phoneHide.ts, the rule channel voice uses; issue #2869)
// the page hidden mutes the microphone wherever it would send: live at the
// hide, or going live while the page stays hidden (published by a join or an
// answer that completes then, or the mode switched to open mic). That lasts
// until the person mutes or unmutes; showing the page unmutes nothing. The
// desktop browser never gets here, and the desktop app's calls are its own.
//
// The microphone chosen is found as channel voice finds it (issue #3822): by
// its id, or by its name under a new one. Where it is not there, the call is
// joined on the system default and says which that is. A microphone that goes
// away during the call stops there and the call says so: nothing captures
// again until the person asks (openMicrophone), and what comes back keeps
// their mute, push to talk and the hidden page's mute.
export interface PrivateCallStart {
  readonly microphone: Microphone | null;
  readonly transmit: boolean;
  // The person's choice of speakers (issue #3824); absent, the system default.
  readonly speakers?: CallSpeakers;
}

// The speakers the person chose, read now and followed during the call: watch
// calls back after each new choice, until the function it returns is called.
export interface CallSpeakers {
  readonly chosen: () => Output | null;
  readonly watch: (listener: () => void) => () => void;
}

export const callMicrophoneLost = "Your microphone was disconnected. The other person can't hear you.";

export function callMicrophoneInstead(label: string): string {
  return `The microphone you chose is not connected. The call uses ${label === '' ? 'the system default' : label}.`;
}

// pathOf is the browser's own word on the way to the server, over which every
// track of a room travels, by what sends and receives them: down once it has had no answer for about 5 s, and
// null where the browser does not say.
function pathOf(ends: readonly (RTCRtpSender | RTCRtpReceiver | undefined)[]): 'up' | 'down' | null {
  // Not every browser has the transport, or its ICE transport.
  const paths = ends.map((end) => (end?.transport as { readonly iceTransport?: RTCIceTransport } | null | undefined)?.iceTransport?.state);
  if (paths.some((state) => state === 'disconnected' || state === 'failed')) return 'down';
  return paths.some((state) => state !== undefined) ? 'up' : null;
}

// soundReceived counts the sound packets of the other person, or is null while
// none are due: they are muted, or publish no microphone.
async function soundReceived(remote: ReadonlySet<RemoteTrack>): Promise<number | null> {
  let received: number | null = null;
  for (const track of remote) {
    if (track.isMuted) continue;
    const stats = await track.receiver?.getStats().catch(() => undefined);
    stats?.forEach((report: { readonly type: string; readonly packetsReceived?: number }) => {
      if (report.type === 'inbound-rtp') received = (received ?? 0) + (report.packetsReceived ?? 0);
    });
  }
  return received;
}

// disconnectForGood ends a room, and sees to it that it never comes back.
//
// livekit-client 2.22.3 can bring a room back after its disconnect, if a
// reconnect of its own was under way (issue #3858). Its next connect waits for
// the one before (SignalClient.connect, SignalClient.ts:432) without looking
// again whether the room was closed meanwhile, and a join that then succeeds
// marks the closed engine open (`_isClosed = false`, RTCEngine.ts:378), so that
// it goes on reconnecting. LiveKit holds one connection for an identity: the
// room left behind put out the page's own new one, and the person was told that
// another device had taken over.
//
// The SDK has no option or call for it, so this is the one place that reaches
// into it. connect sets its client's connectOptions between that wait and
// opening its socket (SignalClient.ts:435): on a room being ended, setting it
// throws, which fails that connect before anything reaches LiveKit. A connect
// past that point is closed by the disconnect; one that slips through, a join or
// a resume of the old session, is left and closed again as it comes up. A
// resume leaves the engine closed and only its client open, so the client is
// closed by itself too. sdkClosedRoom.test.ts runs
// the SDK itself, and fails when a new version has changed any of this.
export async function disconnectForGood(room: LiveKitRoom): Promise<void> {
  // Gone once the room is disconnected, so taken before.
  const { engine } = room as { readonly engine?: LiveKitRoom['engine'] };
  if (engine !== undefined) {
    Object.defineProperty(engine.client, 'connectOptions', {
      configurable: true,
      get: () => undefined,
      set: () => { throw new Error('voice: this room was left'); },
    });
  }
  try {
    await room.disconnect(true);
  } finally {
    if (engine !== undefined) {
      const closeAgain = () => {
        void engine.client.sendLeave().catch(() => undefined).then(() => engine.close()).then(() => engine.client.close()).catch(() => undefined);
      };
      // Listened for only now: the disconnect takes every listener off.
      engine.on(EngineEvent.SignalConnected, closeAgain).on(EngineEvent.SignalResumed, closeAgain);
      if (!engine.isClosed || !engine.client.isDisconnected) closeAgain();
    }
  }
}

// settleMicrophone makes a publication of the microphone what the gate says as
// it arrives, in channel voice and in a private call alike: muted, unless sends
// says the person may be heard, which is asked again at the last moment.
//
// The publication can arrive late. After a full reconnect the SDK publishes the
// microphone again with the mute of the moment it asked, and a change made while
// LiveKit's answer is under way reaches neither the new publication nor LiveKit:
// the SDK tells it for the old one (LocalParticipant.onTrackMuted reads the
// track's sid). Somebody who unmuted then could stay muted in LiveKit, and
// silent for everybody, until they muted and unmuted again (issue #3830). That
// is done here where LiveKit's answer says muted.
//
// It says whether the publication is one to keep: that of a track let go of
// while its publish was under way is taken down. The SDK can count that publish
// as made although LiveKit has withdrawn it (seen on LiveKit 1.14.1), and would
// publish it again after a full reconnect.
function settleMicrophone(room: LiveKitRoom, pub: LocalTrackPublication, track: LocalAudioTrack | null, sends: () => boolean): boolean {
  if (pub.track !== undefined && pub.track !== track) {
    void unpublish(room, pub.track);
    return false;
  }
  if (sends() && !pub.isMuted && pub.trackInfo?.muted !== true) return true;
  void pub.mute().then(() => (sends() ? pub.unmute() : undefined)).catch(() => undefined);
  return true;
}

// isPublished is asked after a full reconnect, in which the SDK publishes every
// track again and only logs one that failed, or that LiveKit did not answer for
// within 10 s. Channel voice and a private call then let go of the microphone
// and publish it once more, as a new capture: LiveKit knows a publication by its
// capture, so an answer that still comes for the old one is nobody's.
function isPublished(room: LiveKitRoom, track: LocalAudioTrack): boolean {
  return [...room.localParticipant.trackPublications.values()].some((p) => p.track === track);
}

// unpublish takes a track off the connection for good, and stops it. The SDK may
// have taken it down already, and then finds nothing.
async function unpublish(room: LiveKitRoom, track: LocalTrack): Promise<void> {
  await room.localParticipant.unpublishTrack(track, true).catch(() => undefined);
}

export async function connectPrivateCall(
  grant: PrivateCallSessionV1, signal: AbortSignal, onDisconnected: () => void, start: PrivateCallStart = { microphone: null, transmit: true },
): Promise<PrivateCallMediaHandle> {
  signal.throwIfAborted();
  const room = new LiveKitRoom();
  const lifetime = new AbortController();
  const speakers = new RoomSpeakers(room);
  const remote = new Set<RemoteTrack>();
  let microphone: LocalAudioTrack | undefined;
  redactor.hold(room, grant.room, grant.token);
  const detach = (track: RemoteTrack) => {
    if (!remote.delete(track)) return;
    for (const element of track.detach()) element.remove();
  };
  room.on(RoomEvent.TrackSubscribed, (track) => {
    if (track.kind !== Track.Kind.Audio || track.source !== Track.Source.Microphone || lifetime.signal.aborted) return;
    remote.add(track);
    // livekit-client may hand back the element of an earlier voice, with the
    // volume channel voice last set on it (issue #3821). A private call has no
    // volume of its own: the other person is always played in full.
    const element = track.attach();
    element.volume = 1;
    speakers.settle(element);
  });
  room.on(RoomEvent.TrackUnsubscribed, detach);
  // The line (calls/line.ts): the SDK's word as it comes, and a look of the
  // page's own every second.
  const line = new CallLine(() => { if (!lifetime.signal.aborted) tell(); });
  room.on(RoomEvent.SignalReconnecting, () => { line.reconnect(true, Date.now()); });
  room.on(RoomEvent.Reconnecting, () => { line.reconnect(true, Date.now()); });
  room.on(RoomEvent.Reconnected, () => { reconnected(); });
  room.on(RoomEvent.ParticipantConnected, () => { line.peer(true, Date.now()); });
  room.on(RoomEvent.ParticipantDisconnected, () => { line.peer(false, Date.now()); });
  let looking = false;
  const look = async () => {
    if (looking) return;
    looking = true;
    try {
      const heard = await soundReceived(remote);
      if (!lifetime.signal.aborted) line.look({ path: pathOf([microphone?.sender, ...[...remote].map((track) => track.receiver)]), heard }, Date.now());
    } finally {
      looking = false;
    }
  };
  const close = (roomDisconnected: boolean) => {
    const alreadyClosed = lifetime.signal.aborted;
    lifetime.abort();
    // Also stop a capture that resolved after the room closed.
    microphone?.stop();
    microphone = undefined;
    if (alreadyClosed) return;
    signal.removeEventListener('abort', stop);
    for (const track of remote) detach(track);
    if (roomDisconnected) {
      redactor.release(room);
      onDisconnected();
    } else {
      void disconnectForGood(room).catch(() => undefined).finally(() => { redactor.release(room); });
    }
  };
  const stop = () => { close(false); };
  room.on(RoomEvent.Disconnected, () => { close(true); });
  signal.addEventListener('abort', stop, { once: true });
  // The track sends only while it is muted neither by the person nor for
  // the hidden page, and in push to talk only while the key is held.
  let muted = false;
  let pushToTalk = !start.transmit;
  let talking = false;
  // hidden is the latch: the page hidden on a touch phone, from the hide
  // until it shows again or the person unmutes. mutedOnHide is the mute it
  // made, until the person mutes or unmutes.
  let hidden = pageHiddenOnTouchPhone();
  let mutedOnHide = false;
  // The microphone: why there is none, or what to know of the one in use;
  // and its device id, if it was captured as the one chosen.
  let problem: string | null = null;
  let note: string | null = null;
  let device: string | null = null;
  // The one asked for last, for a capture the page makes again by itself.
  let choice = start.microphone;
  let opening = false;
  let shown: CallMicrophone = { muted, mutedOnHide, pushToTalk, problem, note };
  const listeners = new Set<() => void>();
  // changed tells every control of a new state, if it is one.
  const changed = () => {
    if (shown.muted === muted && shown.mutedOnHide === mutedOnHide && shown.pushToTalk === pushToTalk &&
      shown.problem === problem && shown.note === note) return;
    shown = { muted, mutedOnHide, pushToTalk, problem, note };
    tell();
  };
  const tell = () => { for (const listener of [...listeners]) listener(); };
  const sends = () => problem === null && !muted && !mutedOnHide && (!pushToTalk || talking);
  const apply = () => {
    const track = microphone;
    if (track === undefined || lifetime.signal.aborted) return;
    void (sends() ? track.unmute() : track.mute()).catch(() => undefined);
  };
  // muteIfHidden mutes the microphone, with the reason, if it would send
  // while the page is hidden.
  const muteIfHidden = () => {
    if (hidden && sends()) mutedOnHide = true;
  };
  const unwatch = onPhoneHide(() => {
    hidden = true;
    muteIfHidden();
    apply();
    changed();
  }, { touch: true, shown: () => { hidden = false; } });
  lifetime.signal.addEventListener('abort', unwatch, { once: true });
  // Published, and again by the SDK after a full reconnect, perhaps after the
  // person muted, unmuted or used the key meanwhile.
  room.on(RoomEvent.LocalTrackPublished, (pub: LocalTrackPublication) => {
    if (pub.source === Track.Source.Microphone) settleMicrophone(room, pub, microphone ?? null, () => sends() && pub.track === microphone && !lifetime.signal.aborted);
  });
  // Unmuted by someone else (the room API) while it should be silent: muted
  // again, as channel voice does. An unmute of our own comes while it sends.
  room.on(RoomEvent.TrackUnmuted, (pub: TrackPublication, participant: Participant) => {
    if (participant !== room.localParticipant || pub.source !== Track.Source.Microphone || sends() || lifetime.signal.aborted) return;
    void (pub as LocalTrackPublication).mute().catch(() => undefined);
  });
  const isOver = () => lifetime.signal.aborted;
  // lost stops a capture that ended or whose device went, once, and says so.
  const lost = () => {
    if (lifetime.signal.aborted || problem !== null) return;
    problem = callMicrophoneLost;
    note = null;
    device = null;
    microphone?.stop();
    apply();
    changed();
  };
  // capture captures one device (null: the system default), into the call's
  // one track. One that arrives after the call ended is stopped, and none is
  // opened after it: not the default either, for a chosen one that failed.
  const capture = async (id: string | null): Promise<void> => {
    lifetime.signal.throwIfAborted();
    let track = microphone;
    if (track === undefined) {
      track = await captureMicrophone(id);
      track.on(TrackEvent.Ended, lost);
    } else {
      await track.restartTrack(microphoneOptions(id));
    }
    if (lifetime.signal.aborted) {
      track.stop();
      lifetime.signal.throwIfAborted();
    }
    microphone = track;
    device = id;
  };
  // captureChosen captures the microphone chosen, or the system default where
  // it is not there, and returns what the person should know of it. A browser
  // that names its devices only once a microphone is allowed is asked for the
  // name again then.
  const captureChosen = async (chosen: Microphone | null): Promise<string | null> => {
    if (chosen === null) {
      await capture(null);
      return null;
    }
    const find = async () => findDevice(await testMicrophones().catch(() => null) ?? [], chosen);
    const captured = async (id: string): Promise<boolean> => {
      try {
        await capture(id);
        return true;
      } catch (error) {
        if (!goneErrors.has(errorName(error))) throw error;
        return false;
      }
    };
    const first = (await find())?.id ?? chosen.id;
    lifetime.signal.throwIfAborted();
    if (await captured(first)) return null;
    await capture(null);
    const named = await find();
    if (named !== null && named.id !== first) {
      if (await captured(named.id)) return null;
      await capture(null);
    }
    return callMicrophoneInstead(microphone?.mediaStreamTrack.label ?? '');
  };
  // publish puts the captured microphone on the connection, silent if it is not
  // to send.
  const publish = async (): Promise<void> => {
    if (microphone === undefined) throw new Error('no microphone was captured');
    // Read again: a hide whose event this page missed still counts.
    hidden ||= pageHiddenOnTouchPhone();
    muteIfHidden();
    changed();
    if (!sends()) await microphone.mute();
    lifetime.signal.throwIfAborted();
    await room.localParticipant.publishTrack(microphone, { source: Track.Source.Microphone });
    lifetime.signal.throwIfAborted();
  };
  const published = () => microphone !== undefined && isPublished(room, microphone);
  // letGo stops a capture that could not be published. The next one is new.
  const letGo = () => {
    const track = microphone;
    microphone = undefined;
    device = null;
    if (track === undefined) return;
    track.stop();
    void unpublish(room, track);
  };
  // reconnected is the connection up again. Mostly the microphone was published
  // again with it, and that is all. If not (issue #3875), it is captured and
  // published once more, and until then the line counts as interrupted: the
  // other person can't hear this one. Once for each reconnect, and the SDK waits
  // 10 s for LiveKit's answer: a second failure is a microphone lost, and
  // nothing is tried again until the person asks. Unlike in channel voice
  // (checkRepublished) no fresh press is needed: a call is not shut for a
  // reconnect, and the new publication is what the gate says by then.
  let joined = false;
  let reconnects = 0;
  let returning: Promise<void> | null = null;
  const reconnected = () => {
    reconnects++;
    if (returning !== null) return;
    if (!joined || lifetime.signal.aborted || problem !== null || published()) {
      line.reconnect(false, Date.now());
      return;
    }
    returning = publishAgain().finally(() => { returning = null; });
  };
  const publishAgain = async (): Promise<void> => {
    let seen: number;
    do {
      seen = reconnects;
      letGo();
      try {
        note = await captureChosen(choice);
        await publish();
      } catch {
        // Not published, which is asked below.
      }
      // Gone again meanwhile: left to the next reconnect.
      if (isOver() || (!published() && room.state !== ConnectionState.Connected)) return;
    } while (!published() && reconnects !== seen);
    if (!published()) {
      letGo();
      problem = callMicrophoneLost;
      note = null;
    }
    line.reconnect(false, Date.now());
    changed();
  };
  // A device chosen that is no longer listed is lost, whether or not its
  // capture has ended, as in channel voice (devicesChanged).
  room.on(RoomEvent.MediaDevicesChanged, () => {
    void findOutput();
    const used = device;
    if (used === null) return;
    void testMicrophones().then((list) => {
      if (list !== null && used === device && !list.some((d) => d.id === used)) lost();
    }, () => undefined);
  });
  // The speakers, chosen and let go as channel voice does (issue #3824): one
  // the browser refuses, or no longer lists, is let go for the system default,
  // and the call says so in the same words. output is the one in use, null
  // the system default.
  let output: Output | null = null;
  let speakersNote: string | null = null;
  let turn = 0;
  const speakersAre = (now: Output | null, said: string | null) => {
    output = now;
    if (said === speakersNote) return;
    speakersNote = said;
    tell();
  };
  const playOn = async (chosen: Output | null): Promise<void> => {
    if (!supportsAudioOutputSelection()) return;
    const mine = ++turn;
    const list = chosen === null ? [] : await listOutputs().catch(() => []);
    if (mine !== turn || isOver()) return;
    // While the browser names no output, one chosen is taken as it is.
    const found = chosen === null || list.length === 0 ? chosen : findDevice(list, chosen);
    try {
      await speakers.switchTo(found?.id ?? '');
      if (mine === turn && !isOver()) speakersAre(found, chosen !== null && found === null ? outputRefused(chosen, null) : null);
    } catch {
      if (mine === turn && !isOver()) speakersAre(output, outputRefused(found, output));
    }
  };
  // findOutput looks for the output in use again after a change of devices.
  const findOutput = async (): Promise<void> => {
    const used = output;
    if (used === null) return;
    const list = await listOutputs().catch(() => []);
    if (used !== output || isOver() || list.length === 0 || findDevice(list, used)?.id === used.id) return;
    await playOn(used);
  };
  room.on(RoomEvent.ActiveDeviceChanged, (kind: MediaDeviceKind, id: string) => {
    if (isOver()) return;
    speakers.changed(kind, id, (moved) => {
      turn++;
      const said = (now: Output | null) => { speakersAre(now, outputMoved(now)); };
      if (moved === '') {
        said(null);
        return;
      }
      const mine = turn;
      void listOutputs().catch(() => []).then((list) => {
        if (mine === turn && !isOver()) said(list.find((o) => o.id === moved) ?? { id: moved, label: 'another output' });
      });
    });
  });
  const chosenSpeakers = start.speakers;
  if (chosenSpeakers !== undefined) {
    const unfollow = chosenSpeakers.watch(() => { void playOn(chosenSpeakers.chosen()); });
    lifetime.signal.addEventListener('abort', unfollow, { once: true });
  }
  try {
    // Before connecting, so that no voice plays elsewhere first.
    const chosen = chosenSpeakers?.chosen() ?? null;
    if (chosen !== null) await playOn(chosen);
    lifetime.signal.throwIfAborted();
    await room.connect(grant.livekit_url, grant.token);
    lifetime.signal.throwIfAborted();
    note = await captureChosen(choice);
    lifetime.signal.throwIfAborted();
    // The browser may name its outputs only now, and under new ids.
    void findOutput();
    await publish();
    joined = true;
  } catch (error) {
    stop();
    throw error;
  }
  const timer = window.setInterval(() => { void look(); }, 1_000);
  lifetime.signal.addEventListener('abort', () => { window.clearInterval(timer); }, { once: true });
  return {
    setMuted: (value) => {
      // An unmute is the person's click, which proves the page is in sight:
      // the hide is over even if its shown event never came.
      if (!value) hidden = false;
      muted = value;
      mutedOnHide = false;
      apply();
      changed();
    },
    setPushToTalk: (value) => {
      pushToTalk = value;
      talking = false;
      muteIfHidden();
      apply();
      changed();
    },
    setTalking: (value) => {
      if (talking === value) return;
      talking = value;
      muteIfHidden();
      apply();
      changed();
    },
    openMicrophone: async (chosen) => {
      if (problem === null || opening || lifetime.signal.aborted) return;
      opening = true;
      try {
        await returning;
        // Silent until it is known what may be sent on the new capture.
        await microphone?.mute();
        choice = chosen;
        note = await captureChosen(chosen);
        if (!published()) await publish();
        problem = null;
      } catch (error) {
        if (published()) microphone?.stop();
        else letGo();
        problem = deviceReason(errorName(error), true, 'try again') ?? 'The microphone could not be used. Try again.';
      } finally {
        opening = false;
      }
      if (isOver()) return;
      hidden ||= pageHiddenOnTouchPhone();
      muteIfHidden();
      apply();
      changed();
      // Gone again while it was being opened.
      if (microphone?.mediaStreamTrack.readyState === 'ended') lost();
    },
    close: () => { stop(); return Promise.resolve(); },
    microphone: () => shown,
    line: line.state,
    speakers: () => speakersNote,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
}

// How the page joins a room: adaptive stream and dynacast on (a share's
// picture asks its own layer, ownPicture; issue #2556), nothing subscribed
// but by choice (wanted), and no track stopped by the SDK when it
// unpublishes one, so that a share's capture survives its room.
export const roomOptions: RoomOptions = { adaptiveStream: true, dynacast: true, stopLocalTrackOnUnpublish: false };
export const connectOptions: RoomConnectOptions = { autoSubscribe: false };

// What this page receives besides microphones (voice-multi-share.md §7.1,
// issue #1509): the watched shares by publisher and the one focused share
// sized to its tile (the top layer on a full stage; never below the layer
// above the preview, issue #2556),
// whether the call view is open (the person's choice), whether video is shown
// here now (false only in the phone layout outside the Voice view, design
// §8), and whether the publisher holds a camera claim, as presence says.
// Every other watched stream is held to the layer above the preview layer;
// a previewed one (issue #2556) gets its picture alone at the preview layer;
// any other share gets none.
export interface Wants {
  readonly watching: ReadonlySet<number>;
  // The publishers whose stream tile shows a live preview now: subscribed
  // to the picture alone, never the sound. Absent, none.
  readonly previewing?: ReadonlySet<number>;
  readonly focused: number | null;
  readonly own: number | null;
  readonly viewing: boolean;
  readonly shown: boolean;
  readonly claimed: boolean;
  // Whether people's voices (microphones) are wanted. True in the browser;
  // false for the desktop's screen companion, which never subscribes to
  // voice (linux-desktop.md §6.4, B2: the filter beside autoSubscribe off).
  readonly voice: boolean;
}

// compatible is whether a track's declared source and kind agree (S1).
export function compatible(source: Track.Source, kind: Track.Kind | undefined): boolean {
  return (source === Track.Source.Microphone || source === Track.Source.ScreenShareAudio) ? kind === Track.Kind.Audio
    : (source === Track.Source.Camera || source === Track.Source.ScreenShare) ? kind === Track.Kind.Video
      : false;
}

// wanted is the subscription choice for a remote track, by its declared source,
// kind and publisher together (S1): a microphone if it is sound and voice is
// wanted (always, but for the screen companion); a
// camera if it is a picture, from someone holding a claim, while the call view
// is open and shown here; a watched share's picture and sound, each of its own
// kind; a previewed share's picture, never its sound (issue #2556). Anything
// else, any track whose kind disagrees with its source, and this page's own
// share, never.
export function wanted(source: Track.Source, kind: Track.Kind | undefined, principal: number | null, want: Wants): boolean {
  if (!compatible(source, kind)) return false;
  switch (source) {
    case Track.Source.Microphone:
      return want.voice;
    case Track.Source.Camera:
      // The screen companion takes pictures of shares only (#1581), never a
      // camera: voice is false for it alone.
      return want.voice && want.viewing && want.shown && want.claimed;
    case Track.Source.ScreenShare:
      return principal !== null && principal !== want.own && (want.watching.has(principal) || (want.previewing?.has(principal) ?? false));
    case Track.Source.ScreenShareAudio:
      return principal !== null && principal !== want.own && want.watching.has(principal);
    default:
      return false;
  }
}

// ---- the camera

// What a capture of the camera asks for (design §7.5): the chosen device
// exactly, as an object, which the SDK leaves alone (a bare id it tries as
// exact and then again as ideal, which captures some other camera). The
// desktop asks 1280x720 at 30 fps, the phone (O11) 640x360 at 24 fps, each as
// an ideal. With none chosen, the browser chooses, and the person with it in
// its prompt; on a phone it is asked for the front camera first
// (facingMode user, which a browser takes as an ideal, never exact). A
// remembered choice is exact and carries no facingMode.
export const cameraAsk = { width: 1280, height: 720, frameRate: 30 } as const;
export const phoneCameraAsk = { width: 640, height: 360, frameRate: 24 } as const;

export function cameraOptions(choice: string | null, profile: CameraProfile = 'desktop'): VideoCaptureOptions {
  const resolution = { ...(profile === 'phone' ? phoneCameraAsk : cameraAsk) };
  if (choice !== null) return { resolution, deviceId: { exact: choice } };
  return profile === 'phone' ? { resolution, facingMode: 'user' } : { resolution };
}

// How the camera is published (design §7.5). The desktop: a top layer of at
// most 1.2 Mbps, and simulcast layers of 360p at 450 kbps and 180p at
// 150 kbps, VP8 the SDK's default. The phone (O11): a top layer of 360p at
// most 450 kbps, one simulcast layer of 180p at 150 kbps, VP8.
export function cameraPublishOptions(profile: CameraProfile = 'desktop'): TrackPublishOptions {
  if (profile === 'phone') {
    return {
      source: Track.Source.Camera,
      simulcast: true,
      videoCodec: 'vp8',
      videoEncoding: { maxBitrate: 450_000, maxFramerate: phoneCameraAsk.frameRate },
      videoSimulcastLayers: [new VideoPreset(320, 180, 150_000, 15)],
    };
  }
  return {
    source: Track.Source.Camera,
    simulcast: true,
    videoEncoding: { maxBitrate: 1_200_000, maxFramerate: cameraAsk.frameRate },
    videoSimulcastLayers: [new VideoPreset(320, 180, 150_000, 15), new VideoPreset(640, 360, 450_000, 30)],
  };
}

// The profile each capture was made with: its switches and its publish keep
// it, including a capture kept for the next connection.
const captureProfiles = new WeakMap<LocalVideoTrack, CameraProfile>();

// captureCameraTrack captures the camera and wraps it as a track the page
// provides: the SDK restarts nothing it did not capture, so a camera that
// goes is never replaced by another.
async function captureCameraTrack(choice: string | null, profile: CameraProfile): Promise<LocalVideoTrack> {
  const captured = await createLocalVideoTrack(cameraOptions(choice, profile));
  const track = new LocalVideoTrack(captured.mediaStreamTrack, captured.constraints, true);
  track.source = Track.Source.Camera;
  captureProfiles.set(track, profile);
  return track;
}

// listCameras lists the cameras without asking for any: null while the
// browser does not name them (no camera allowed yet).
async function listCameras(): Promise<readonly Camera[] | null> {
  const inputs = await LiveKitRoom.getLocalDevices('videoinput', false);
  if (inputs.some((d) => d.label === '')) return null;
  return inputs.map((d) => ({ id: d.deviceId, label: d.label }));
}

// LiveKit's own numbers for the camera and the microphone in a participant's
// permission (livekit.TrackSource.CAMERA and MICROPHONE in its protocol),
// which the SDK does not export.
const protoCamera = 1;
const protoMicrophone = 2;

// How long a microphone LiveKit closed waits for the change of permission that
// explains it. Both are sent at once, a few ms apart in either order.
export const permissionWait = 2000;

// ---- the private camera test (design §7.1)
//
// A capture that belongs to no room: nothing connects, claims, publishes or
// records. The page shows it in a local preview and stops it.

export interface CameraTestCapture {
  // Plays the preview into a video element, or into none.
  show(el: HTMLVideoElement | null): void;
  stop(): void;
}

export async function captureCameraTest(choice: string | null, profile: CameraProfile = 'desktop'): Promise<CameraTestCapture> {
  const captured = await createLocalVideoTrack(cameraOptions(choice, profile));
  let shown: HTMLVideoElement | null = null;
  return {
    show: (el) => {
      if (shown !== null) captured.detach(shown);
      shown = el;
      if (el !== null) captured.attach(el);
    },
    stop: () => {
      if (shown !== null) captured.detach(shown);
      shown = null;
      captured.stop();
    },
  };
}

export const testCameras = listCameras;

// ---- the microphone

// microphoneOptions is what a capture of the microphone asks for: the chosen
// device exactly, as an object, which the SDK leaves alone (a bare id it
// tries as exact and then again as ideal, which captures some other device);
// or, with none chosen, the system default as before. The browser's three
// voice filters are all on or all off (issue #659). A restart replaces every
// constraint with these, so each field is given every time; the SDK gives a
// restart without a device its own default-device preference, so the filters
// are asked for on the system default too.
//
// With processing off, voice isolation is asked off as well: the SDK asks for
// it on at a first capture unless told otherwise, and a filter left on is not
// a microphone sent as it is.
export function microphoneOptions(choice: string | null, processing = true): AudioCaptureOptions {
  const filters: AudioCaptureOptions = processing
    ? { echoCancellation: true, noiseSuppression: true, autoGainControl: true }
    : { echoCancellation: false, noiseSuppression: false, autoGainControl: false, voiceIsolation: false };
  return choice === null ? filters : { deviceId: { exact: choice }, ...filters };
}

// filterOf reads one filter from a capture's settings: on, off, or null where
// the browser does not say. Echo cancellation may be named by its mode
// ("all", "remote-only" or "none") rather than as a flag.
function filterOf(value: unknown): boolean | null {
  if (typeof value === 'boolean') return value;
  if (typeof value === 'string') return value !== 'none';
  return null;
}

// processingOf is what a capture says of its voice processing.
export function processingOf(settings: MediaTrackSettings): Processing {
  return {
    echoCancellation: filterOf(settings.echoCancellation),
    noiseSuppression: filterOf(settings.noiseSuppression),
    autoGainControl: filterOf(settings.autoGainControl),
  };
}

// captureMicrophone captures the microphone and wraps the capture as a track
// the page provides. The SDK manages a track it captured itself: it switches
// it to another device after a device change, restarts it on the default
// device when it ends while unmuted, and captures it again at the next unmute
// after an end. It does none of these to a track the page provides.
export async function captureMicrophone(choice: string | null, processing = true): Promise<LocalAudioTrack> {
  const captured = await createLocalAudioTrack(microphoneOptions(choice, processing));
  const track = new LocalAudioTrack(captured.mediaStreamTrack, captured.constraints, true);
  track.source = Track.Source.Microphone;
  return track;
}

// ---- the private microphone test (issue #846)
//
// A capture that belongs to no room: nothing here connects, publishes or
// records. The page's test reads the track into a local audio graph and stops
// it. It is here because this file alone reaches for the devices.

// TestCapture is a microphone captured for the test, asked for as a call asks
// for it (the same constraints), and the way to release it.
export interface TestCapture {
  readonly track: MediaStreamTrack;
  stop(): void;
}

export async function captureTest(choice: string | null, processing = true): Promise<TestCapture> {
  const captured = await createLocalAudioTrack(microphoneOptions(choice, processing));
  return {
    track: captured.mediaStreamTrack,
    stop: () => {
      captured.stop();
    },
  };
}

// testMicrophones lists the microphones without capturing any. A browser that
// has not been allowed one lists them without names: then null, as the call's
// list is.
export async function testMicrophones(): Promise<readonly Microphone[] | null> {
  const inputs = await LiveKitRoom.getLocalDevices('audioinput', false);
  if (inputs.some((d) => d.label === '')) return null;
  return inputs.map((d) => ({ id: d.deviceId, label: d.label }));
}

// watchMicrophones calls back when the browser's devices change, until the
// returned function is called, which removes exactly the listener added. It
// listens itself rather than through a room: a room that never connected
// does not remove its own listener when disconnected.
export function watchMicrophones(onChange: () => void): () => void {
  const devices = (navigator as { readonly mediaDevices?: MediaDevices }).mediaDevices;
  if (devices === undefined) return () => undefined;
  devices.addEventListener('devicechange', onChange);
  return () => {
    devices.removeEventListener('devicechange', onChange);
  };
}

// ---- the share's sizes, bitrates and stats

export interface ShareLayer {
  readonly width: number;
  readonly height: number;
  readonly maxBitrate: number;
  readonly maxFramerate: number;
}

// The captured picture's size and frame rate, as its track's settings say.
export interface CapturedVideo {
  readonly width?: number;
  readonly height?: number;
  readonly frameRate?: number;
}

const sourceAsk = { width: 3840, height: 2160, frameRate: 60 } as const;

// The SDK turns the resolution into an ideal (a maximum on Safari), never an
// exact size or a minimum, so a smaller source is not scaled up or refused.
// Auto (issue #1659) asks for the most (Source's size, at 30 fps) so that the
// capture shows how large the screen is; it is then settled by its rule
// (settleQuality) and the settled quality caps the capture and the encodings.
function shareAsk(quality: ShareQuality): { readonly width: number; readonly height: number; readonly frameRate: number } {
  if (quality.resolution === '480p') return { width: 854, height: 480, frameRate: quality.frameRate };
  if (quality.resolution === '720p') return { width: 1280, height: 720, frameRate: quality.frameRate };
  if (quality.resolution === '1080p') return { width: 1920, height: 1080, frameRate: quality.frameRate };
  if (quality.resolution === '1440p') return { width: 2560, height: 1440, frameRate: quality.frameRate };
  if (quality.resolution === 'auto') return { ...sourceAsk, frameRate: autoFrameRate };
  return { ...sourceAsk, frameRate: quality.frameRate };
}

const shareTops: readonly { readonly longest: number; readonly maxBitrate: number }[] = [
  { longest: 854, maxBitrate: 2_000_000 },
  { longest: 1920, maxBitrate: 6_000_000 },
  { longest: 2560, maxBitrate: 10_000_000 },
];
const shareTopMost = 18_000_000;

// The lower layers, smallest first (LiveKit sends at most two beneath the
// top). The preview layer (issue #2556, voice-multi-share.md §7.6) is the
// stream tiles' moving thumbnail, and nothing else's; dynacast stops it while
// nobody previews. The 720p layer keeps motion smooth on a pane-sized view and
// is what a watched, unfocused tile is held to. Neither is ever faster than
// the top. The 1080p middle layer that a capture above 1080p had before the
// preview layer is gone: two lower layers is LiveKit's most, and a stage too
// large for 720p takes the top.
const sharePreview: ShareLayer = previewLayer;
const shareLower: readonly ShareLayer[] = [
  { width: 1280, height: 720, maxBitrate: 2_000_000, maxFramerate: 30 },
];
// The SDK sends lower layers only for a picture at least this long on its
// longer side (livekit-client computeVideoEncodings).
const lowerFrom = 480;

const known = (n: number | undefined): n is number => n !== undefined && Number.isFinite(n) && n > 0;

// fitBox scales a picture down to fit, keeping its shape and standing the box
// on end for a portrait capture. It never scales up.
function fitBox(width: number, height: number, boxWidth: number, boxHeight: number): readonly [number, number] {
  const long = Math.max(width, height);
  const short = Math.min(width, height);
  const boxLong = Math.max(boxWidth, boxHeight);
  const boxShort = Math.min(boxWidth, boxHeight);
  if (long <= boxLong && short <= boxShort) return [width, height];
  const [l, s] = long * boxShort >= short * boxLong ? [boxLong, Math.floor((short * boxLong) / long)] : [Math.floor((long * boxShort) / short), boxShort];
  return height > width ? [s, l] : [l, s];
}

// shareEncodings chooses the top layer from the capture and the sharer's
// choice, and the lower layers from the top, smallest first. Auto is settled
// against the capture first.
export function shareEncodings(captured: CapturedVideo, quality: ShareQuality = defaultShareQuality): { readonly top: ShareLayer; readonly lower: readonly ShareLayer[] } {
  const ask = shareAsk(settleQuality(quality, captured));
  const [capturedWidth, capturedHeight] = known(captured.width) && known(captured.height) ? [captured.width, captured.height] : [ask.width, ask.height];
  const [width, height] = fitBox(capturedWidth, capturedHeight, ask.width, ask.height);
  // A transiently low capture reading must not become a lasting encoder cap.
  const fps = ask.frameRate;
  const long = Math.max(width, height);
  const short = Math.min(width, height);

  let maxBitrate = shareTopMost;
  for (const row of shareTops) {
    if (long <= row.longest) {
      maxBitrate = row.maxBitrate;
      break;
    }
  }

  const lower: ShareLayer[] = [];
  if (long >= lowerFrom) {
    const [w, h] = fitBox(width, height, sharePreview.width, sharePreview.height);
    lower.push({ width: w, height: h, maxBitrate: sharePreview.maxBitrate, maxFramerate: Math.min(sharePreview.maxFramerate, fps) });
  }
  for (const layer of shareLower) {
    if (long <= Math.max(layer.width, layer.height) && short <= Math.min(layer.width, layer.height)) continue;
    const [w, h] = fitBox(width, height, layer.width, layer.height);
    lower.push({ width: w, height: h, maxBitrate: layer.maxBitrate, maxFramerate: Math.min(layer.maxFramerate, fps) });
  }
  return { top: { width, height, maxBitrate, maxFramerate: fps }, lower };
}

// senderLayers is what each of a published share's encodings carries,
// smallest first, once the share has been published with count of them
// (LiveKit fixes the number at publish time, from the capture then): the top
// last; beneath it, the preview layer at the bottom and 720p between, each
// fitted to the top and never above it. A capture that has since shrunk
// below the size LiveKit layers from keeps its layers in place, the preview
// still the preview's size and rate, not a copy of the top (issue #2556).
export function senderLayers(top: ShareLayer, count: number): readonly ShareLayer[] {
  if (count <= 1) return [top];
  const under = [sharePreview, ...shareLower];
  const layers: ShareLayer[] = [];
  for (let i = 0; i < count - 1; i++) {
    const layer = under[Math.min(i, under.length - 1)] ?? sharePreview;
    const [width, height] = fitBox(top.width, top.height, layer.width, layer.height);
    layers.push({ width, height, maxBitrate: Math.min(layer.maxBitrate, top.maxBitrate), maxFramerate: Math.min(layer.maxFramerate, top.maxFramerate) });
  }
  layers.push(top);
  return layers;
}

// shareEstimateMbps is about what a share at this quality sends up, in Mbps:
// the top layer's bitrate row and the lower layers beneath it, as
// shareEncodings builds them for a capture at the size asked, summed as in
// voice-multi-share.md §8. An estimate from those rows, not a measurement
// (#1513 owes the measurement). Auto is estimated at its larger case, which is
// also 1080p's (a capture to 1920 px is shared as it is, a larger one at
// 1080p).
export function shareEstimateMbps(quality: ShareQuality): number {
  const settled: SettledQuality = quality.resolution === 'auto' ? { resolution: '1080p', frameRate: autoFrameRate } : { resolution: quality.resolution, frameRate: quality.frameRate };
  const ask = shareAsk(settled);
  const { top, lower } = shareEncodings({ width: ask.width, height: ask.height, frameRate: ask.frameRate }, settled);
  const total = top.maxBitrate + lower.reduce((sum, layer) => sum + layer.maxBitrate, 0);
  return Math.round(total / 1_000_000);
}

// A live capture can stop delivering frames without ending, or never deliver
// one. Report a sustained mute, or 5 seconds without a first frame, once, and
// clear it on recovery or when ownership of the track ends.
export function watchScreenCapture(capture: MediaStreamTrack, changed: (stalled: boolean) => void): () => void {
  let timer: ReturnType<typeof setTimeout> | null = null;
  let stalled = false;
  const clear = () => {
    if (timer !== null) clearTimeout(timer);
    timer = null;
    if (stalled) changed(false);
    stalled = false;
  };
  const stall = () => {
    // Both timers below can come due for one stall.
    if (stalled) return;
    stalled = true;
    console.warn('Screen capture is not delivering frames.');
    platform.services.reportVoiceDiagnostic?.('capture-stalled');
    changed(true);
  };
  const mute = () => {
    if (timer !== null || stalled || capture.readyState === 'ended') return;
    timer = setTimeout(() => {
      timer = null;
      if (!capture.muted || capture.readyState === 'ended') return;
      stall();
    }, 3000);
  };
  capture.addEventListener('mute', mute);
  capture.addEventListener('unmute', clear);
  capture.addEventListener('ended', clear);
  if (capture.muted) mute();
  // A capture that never had a first frame is not muted: a Linux portal can
  // grant a stream and then never start it (#3448). Chromium counts a track's
  // frames; where nothing does, only a mute is told.
  const frames = () => (capture as MediaStreamTrack & { readonly stats?: { readonly totalFrames?: number } }).stats?.totalFrames;
  let waited = 0;
  const first = frames() === undefined ? undefined : setInterval(() => {
    if ((frames() ?? 1) > 0 || capture.readyState === 'ended') {
      clearInterval(first);
      if (!capture.muted) clear();
      return;
    }
    waited += 1000;
    if (waited >= 5000) stall();
  }, 1000);
  return () => {
    clearInterval(first);
    capture.removeEventListener('mute', mute);
    capture.removeEventListener('unmute', clear);
    capture.removeEventListener('ended', clear);
    clear();
  };
}

// How often a held capture's size is read for watchShareSize.
const shareSizeEvery = 1000;

// senderHoldsShape says whether the encodings set on a share's sender stay
// as set, so that a lower choice can be left to the sender alone
// (constrainShare). Not on Firefox: there LiveKit's dynacast cannot turn a
// layer off, so it shrinks it, and when a viewer takes the layer again it
// restores the scaleResolutionDownBy and maxBitrate the layer was published
// with (livekit-client LocalVideoTrack setPublishingLayersForSender, its
// isFireFox branch), which would send above a lower choice. The same browser
// test as LiveKit's.
function senderHoldsShape(): boolean {
  return getBrowser()?.name !== 'Firefox';
}

// What the picker asks for: the chosen picture caps, unprocessed sound, the
// Conch tab left out, and the shared tab still heard by the sharer. At 15 fps
// detail keeps text sharp; at 30 and 60 motion keeps the frame rate instead.
// With sound false (the desktop's screen companion on Linux, which has no
// route for share audio, linux-desktop.md §8) the capture asks for no audio
// at all, and the system's sound is not offered.
export function captureOptions(quality: ShareQuality = defaultShareQuality, sound = true): ScreenShareCaptureOptions {
  return {
    video: true,
    audio: sound ? { echoCancellation: false, noiseSuppression: false, autoGainControl: false, channelCount: 2, restrictOwnAudio: true } : false,
    resolution: shareAsk(quality),
    contentHint: quality.frameRate === 15 ? 'detail' : 'motion',
    systemAudio: sound ? 'include' : 'exclude',
    selfBrowserSurface: 'exclude',
    surfaceSwitching: 'include',
    suppressLocalAudioPlayback: false,
  };
}

// Detail lets the encoder trade frame rate or resolution under load.
// The motion presets ask it to preserve frame rate.
function shareDegradationPreference(quality: ShareQuality): RTCDegradationPreference {
  return quality.frameRate === 15 ? 'balanced' : 'maintain-framerate';
}

// How the picture is published, from what was captured and the chosen caps.
// The codec is the SDK's default, VP8.
export function videoPublishOptions(captured: CapturedVideo, quality: ShareQuality = defaultShareQuality): TrackPublishOptions {
  const { top, lower } = shareEncodings(captured, quality);
  return {
    source: Track.Source.ScreenShare,
    simulcast: true,
    degradationPreference: shareDegradationPreference(quality),
    screenShareEncoding: new VideoPreset(top.width, top.height, top.maxBitrate, top.maxFramerate).encoding,
    screenShareSimulcastLayers: lower.map((l) => new VideoPreset(l.width, l.height, l.maxBitrate, l.maxFramerate)),
  };
}

// shareSample reads the received picture, or the largest sent simulcast layer.
// publication names the publication the stats come from, so a sample of a
// replaced publication is never compared with one of the old.
export function shareSample(stats: Iterable<ShareStats>, direction: ShareDirection, publication?: string, captured?: ShareSample['captured']): ShareSample | null {
  const all = [...stats];
  const found = shareVideo(all, direction, true);
  if (found === undefined) return null;
  const bytes = direction === 'received' ? found.bytesReceived : found.bytesSent;
  const limitation = shareLimitation(found);
  const lost = direction === 'received' ? undefined : sentLoss(all, found);
  const off = direction === 'sent' ? inactiveAbove(all, found) : 'none';
  const capture = direction === 'sent' && captured !== undefined ? capturedOf(captured) : undefined;
  const stream = found.id !== undefined || found.ssrc !== undefined ? `${found.id ?? ''}/${found.ssrc === undefined ? '' : String(found.ssrc)}` : undefined;
  return {
    width: found.frameWidth ?? 0,
    height: found.frameHeight ?? 0,
    fps: found.framesPerSecond ?? 0,
    ...(stream === undefined ? {} : { stream }),
    ...(publication === undefined ? {} : { publication }),
    ...(count(bytes) ? { bytes } : {}),
    ...(count(found.timestamp) ? { timestamp: found.timestamp } : {}),
    ...(limitation === undefined || direction === 'received' ? {} : { limitation }),
    ...(lost === undefined ? {} : { lost }),
    ...(direction === 'received' && count(found.packetsReceived) && count(found.packetsLost) ? { packetsReceived: found.packetsReceived, packetsLost: found.packetsLost } : {}),
    ...(off === 'above' ? { paused: true } : off === 'unknown' ? { layerOff: true } : {}),
    ...(capture === undefined ? {} : { captured: capture }),
  };
}

const ridRank: Readonly<Record<string, number>> = { q: 0, h: 1, f: 2 };

// inactiveAbove says whether a simulcast layer that is not being sent
// (active false) is above the one reported ('above': the top is paused, the
// sender gives viewers a lower one), only below it or the same ('none': a lower
// layer nobody takes says nothing about the top), or cannot be ranked
// ('unknown': it has no size and no rid to compare). Ranked by rid when both layers
// have a known one, else by size.
function inactiveAbove(all: readonly ShareStats[], sent: ShareStats): 'above' | 'unknown' | 'none' {
  const area = (stat: ShareStats): number | undefined => (known(stat.frameWidth) && known(stat.frameHeight) ? stat.frameWidth * stat.frameHeight : undefined);
  let result: 'above' | 'unknown' | 'none' = 'none';
  for (const stat of all) {
    if (stat === sent || stat.type !== 'outbound-rtp' || stat.kind === 'audio' || stat.mediaType === 'audio' || stat.active !== false) continue;
    const own = area(stat);
    const mine = area(sent);
    const rid = stat.rid === undefined ? undefined : ridRank[stat.rid];
    const sentRid = sent.rid === undefined ? undefined : ridRank[sent.rid];
    if (rid !== undefined && sentRid !== undefined) {
      if (rid > sentRid) return 'above';
    } else if (own !== undefined && mine !== undefined) {
      if (own > mine) return 'above';
    } else {
      result = 'unknown';
    }
  }
  return result;
}

// The lost share of what a viewer was sent over the interval between two
// samples of one stream, from inbound-rtp's counters, as the sender's loss is
// per interval too. None without a usable earlier sample or any packets.
function receivedLoss(current: ShareSample, previous: ShareSample | null | undefined): number | undefined {
  if (previous === null || previous === undefined) return undefined;
  if (previous.stream !== current.stream || previous.publication !== current.publication) return undefined;
  if (current.packetsReceived === undefined || current.packetsLost === undefined || previous.packetsReceived === undefined || previous.packetsLost === undefined) return undefined;
  const received = current.packetsReceived - previous.packetsReceived;
  const lost = current.packetsLost - previous.packetsLost;
  if (received < 0 || lost < 0 || received + lost === 0) return undefined;
  return lost / (received + lost);
}

// The sender's view of loss on the stream it sent: the remote-inbound-rtp
// that reports on this outbound-rtp (by localId, else by ssrc).
function sentLoss(all: readonly ShareStats[], sent: ShareStats): number | undefined {
  for (const stat of all) {
    if (stat.type !== 'remote-inbound-rtp' || stat.kind === 'audio' || stat.mediaType === 'audio') continue;
    const same = stat.localId !== undefined && sent.id !== undefined ? stat.localId === sent.id : stat.ssrc !== undefined && stat.ssrc === sent.ssrc;
    if (!same) continue;
    if (stat.fractionLost !== undefined && Number.isFinite(stat.fractionLost) && stat.fractionLost >= 0 && stat.fractionLost <= 1) return stat.fractionLost;
  }
  return undefined;
}

// Only the capture settings the browser gave, as real numbers.
function capturedOf(settings: NonNullable<ShareSample['captured']>): ShareSample['captured'] | undefined {
  const width = known(settings.width) ? settings.width : undefined;
  const height = known(settings.height) ? settings.height : undefined;
  const fps = known(settings.fps) ? settings.fps : undefined;
  if (width === undefined && height === undefined && fps === undefined) return undefined;
  return { ...(width === undefined ? {} : { width }), ...(height === undefined ? {} : { height }), ...(fps === undefined ? {} : { fps }) };
}

// shareReadout formats the latest sample. Bitrate needs two samples of the
// same RTP stream of the same publication, and counters that did not go back;
// zero bytes and zero fps are real readings, not missing ones.
export function shareReadout(current: ShareSample | null, previous?: ShareSample | null): string | null {
  if (current === null) return null;
  let text = `${String(current.width)}×${String(current.height)} · ${String(Math.round(current.fps))} fps`;
  const share = current.lost ?? receivedLoss(current, previous);
  const loss = share === undefined ? '' : ` · ${lossText(share)} lost`;
  if (previous?.bytes === undefined || previous.timestamp === undefined || current.bytes === undefined || current.timestamp === undefined) return text + loss;
  if (previous.stream !== current.stream || previous.publication !== current.publication) return text + loss;
  const elapsed = current.timestamp - previous.timestamp;
  const bytes = current.bytes - previous.bytes;
  if (elapsed <= 0 || bytes < 0) return text + loss;
  text += ` · ${(bytes * 8 / elapsed / 1000).toFixed(1)} Mbps`;
  return text + loss;
}

// lossText shows a 0 to 1 share as a percentage, one decimal.
function lossText(share: number): string {
  return `${(share * 100).toFixed(1)}%`;
}

// askedText says what the sharer asked for, labelled as asked: "Asked 1080p ·
// 60 fps". It is the chosen quality, never a measurement.
export function askedText(quality: SettledQuality): string {
  const size = quality.resolution === 'source' ? 'source size' : quality.resolution;
  return `Asked ${size} · ${String(quality.frameRate)} fps`;
}

// A shortfall must hold this long before it is explained, and the picture
// must stay on target this long before the explanation clears.
export const shortfallHold = 5000;
// Delivered rate under this share of the asked rate is a shortfall.
const fpsFloor = 0.8;
// Delivered or captured size within this share of the asked box counts as
// reaching it (the encoder rounds sizes).
const sizeSlack = 0.98;

// The state of the shortfall explanation: since when the picture has been
// short (or back on target), and the explanation now shown. Start from
// noShortfall; a missing sample or a changed publication starts over.
export interface ShortfallState {
  readonly publication?: string;
  readonly short: number | null;
  readonly good: number | null;
  readonly reason: string | null;
}
export const noShortfall: ShortfallState = { short: null, good: null, reason: null };

// shortfallReason names why the sent picture is short of what was asked, or
// null when it is on target or nothing can be said. The reason comes only
// from the stats and the capture's settings. An encoder that says it is not
// limited (none) is not short on rate, as a still screen sends few frames.
export function shortfallReason(sample: ShareSample, quality: SettledQuality): string | null {
  const ask = shareAsk(quality);
  const asked = quality.resolution === 'source' ? null : ask;
  const long = Math.max(sample.width, sample.height);
  const small = Math.min(sample.width, sample.height);
  const under = asked !== null && long < Math.max(asked.width, asked.height) * sizeSlack && small < Math.min(asked.width, asked.height) * sizeSlack;
  // What is captured is itself smaller than asked: a small window or screen.
  const cap = sample.captured;
  const captureSmall =
    asked !== null && cap?.width !== undefined && cap.height !== undefined &&
    Math.max(cap.width, cap.height) < Math.max(asked.width, asked.height) * sizeSlack &&
    Math.min(cap.width, cap.height) < Math.min(asked.width, asked.height) * sizeSlack;
  // A smaller picture the encoder says it is not limiting, or one whose top
  // layer is paused, is the sender doing what the viewers asked: dynacast
  // stops the layers nobody takes, and viewers who are not focused on the
  // stream take the lowest. Only a smaller capture still explains a size gap.
  // A layer off whose rank is unknown excuses the gap only when the picture is
  // smaller than the capture fitted to the ask, so a full-size top layer with
  // a lower one off is judged as ever.
  const behind = asked !== null && cap?.width !== undefined && cap.height !== undefined && (() => {
    const [w, h] = fitBox(cap.width, cap.height, asked.width, asked.height);
    return Math.max(sample.width, sample.height) < Math.max(w, h) * sizeSlack && Math.min(sample.width, sample.height) < Math.min(w, h) * sizeSlack;
  })();
  const paused = sample.paused === true || (sample.layerOff === true && behind);
  // No limitation reported at all (Firefox) is treated like none: with no
  // pause signal either, a smaller picture is not blamed, because Firefox
  // shrinks the top layer instead of setting active=false when no viewer takes
  // it, and a low rate alone never gets a reason. Only a capture smaller than
  // asked still shows.
  const unlimited = sample.limitation === 'none' || sample.limitation === undefined;
  const asRequested = paused || unlimited;
  const underSize = under && (captureSmall || !asRequested);
  const slow = !paused && !unlimited && sample.fps < ask.frameRate * fpsFloor;
  if (!underSize && !slow) return null;
  if (underSize && captureSmall) return `What you're sharing is smaller than ${quality.resolution}`;
  if (sample.limitation === 'cpu') return 'Limited by CPU';
  if (sample.limitation === 'bandwidth') return 'Limited by bandwidth';
  return "Your browser doesn't say why";
}

// nextShortfall advances the explanation by one sample at time now (ms, any
// monotonic clock): it appears once the shortfall has held shortfallHold, and
// clears shortfallHold after the picture is back on target. The reason shown
// follows the latest while short.
export function nextShortfall(state: ShortfallState, sample: ShareSample | null, quality: SettledQuality, now: number): ShortfallState {
  if (sample === null) return noShortfall;
  const base = state.publication === sample.publication ? state : noShortfall;
  const reason = shortfallReason(sample, quality);
  const publication = sample.publication === undefined ? {} : { publication: sample.publication };
  if (reason !== null) {
    const short = base.short ?? now;
    return { ...publication, short, good: null, reason: now - short >= shortfallHold ? reason : base.reason };
  }
  const good = base.good ?? now;
  return { ...publication, short: null, good, reason: base.reason !== null && now - good >= shortfallHold ? null : base.reason };
}

// The share's sound is music, not speech: no discontinuous transmission or
// redundancy, and stereo when the capture has two channels.
export function audioPublishOptions(stereo: boolean): TrackPublishOptions {
  return {
    source: Track.Source.ScreenShareAudio,
    audioPreset: stereo ? AudioPresets.musicHighQualityStereo : AudioPresets.musicHighQuality,
    dtx: false,
    red: false,
    forceStereo: stereo,
  };
}

// How long a share's publish waits for LiveKit to tell this connection that
// the claim granted the screen-share sources (issue #525). Within conchd's
// wait for a share's first track (15 s), past which the claim ends anyway.
export const grantWait = 10_000;

// unpublishWait is how long a stopped share waits for LiveKit to take its
// tracks down, in ms; the capture has stopped before it.
export const unpublishWait = 1_000;

// within reports whether done settles before ms have passed.
function within(done: Promise<void>, ms: number): Promise<boolean> {
  let timer = 0;
  const late = new Promise<boolean>((resolve) => {
    timer = window.setTimeout(() => {
      resolve(false);
    }, ms);
  });
  return Promise.race([done.then(() => true), late]).finally(() => {
    window.clearTimeout(timer);
  });
}

// Thrown by a connection step that resumes after the adapter was closed.
class ClosedError extends Error {
  constructor() {
    super('voice connection closed');
  }
}

// Thrown by a capture or publish of the microphone that LiveKit no longer
// allows (issue #3565).
class WithdrawnError extends Error {
  constructor() {
    super('voice microphone no longer allowed');
  }
}

// Thrown by a share's publish whose capture was stopped, or kept for another
// connection, while it was under way.
class TakenError extends Error {
  constructor() {
    super('voice share taken off this connection');
  }
}

function causeOf(reason: DisconnectReason | undefined): DisconnectCause {
  switch (reason) {
    case DisconnectReason.ROOM_DELETED:
      return 'room_deleted';
    case DisconnectReason.PARTICIPANT_REMOVED:
      return 'participant_removed';
    case DisconnectReason.DUPLICATE_IDENTITY:
      return 'duplicate_identity';
    case DisconnectReason.SERVER_SHUTDOWN:
      return 'server_shutdown';
    default:
      return 'lost';
  }
}

// layersOf is a publication's simulcast layers as LiveKit lists them: its
// codec's (TrackInfo.codecs), or else the track's own list, which the
// protocol deprecates for the codecs' but which the SDK itself still reads to
// name a layer by its quality (layerDimensionsFor) (issue #2556).
function layersOf(pub: RemoteTrackPublication): readonly Layer[] | undefined {
  const info = pub.trackInfo;
  if (info === undefined) return undefined;
  for (const codec of info.codecs) if (codec.layers.length > 0) return codec.layers;
  // eslint-disable-next-line @typescript-eslint/no-deprecated -- the SDK's own source for a layer's quality, still sent by the server
  return info.layers;
}

// adaptive is a picture under adaptive stream, whose elements the SDK sizes.
const adaptive = (track: RemoteTrack): track is RemoteVideoTrack => 'observeElementInfo' in track && (track as RemoteVideoTrack).isAdaptiveStream;

// A share's picture asks the server for its layer itself (issue #2556), and
// adaptive stream does not size it. Adaptive stream asks for the size of the
// largest element (by width and height together) whenever that is smaller
// than the layer asked, and the server chooses by height: a wide, shallow
// tile, or a dense screen gone less dense, would be sent the preview layer's
// 5 fps for a watched stream, or the 720p layer for a preview. So a share's
// element is never given to the SDK's attach(), which observes its size; the
// picture is played into it directly (ownPicture), and the SDK is told of a
// stand-in that is as visible as the element but larger than any layer, so
// that what is asked (askPicture) always stands. The size is never sent: the
// adapter always asks a quality or a size of its own.
const unbounded = 100_000;

// How long the page must be hidden before its pictures pause: the SDK's own
// delay for the elements it attaches (Track.ts BACKGROUND_REACTION_DELAY,
// not exported).
const backgroundDelay = 5_000;

// One element showing a share's picture, and what adaptive stream should
// know of it: whether it is in view, and whether it is in
// picture-in-picture.
interface Shown {
  intersecting: boolean;
  inPip: boolean;
}

// A share picture's one stand-in for adaptive stream (issue #2556), kept for
// as long as the track is: the elements showing the picture come and go (a
// preview's tile, then the watched tile; a tile remounted), the stand-in
// stays. Were it to go with its last element, the SDK would take the size of
// no element, 0×0, and on the next element's arrival send that, with the
// picture's re-enabling, before anything else: a width of 0 is a quality to
// the server, and the quality the SDK then names is LOW, the preview layer.
// Its size is unbounded, so the adapter's ask always stands. It is visible
// while one of its elements is in view in a page in the foreground (hidden
// for backgroundDelay, the picture pauses; shown again, it resumes at once),
// and in picture-in-picture while one is there, which the SDK counts as seen
// whatever the page: as with the SDK's own elements.
class PictureStand {
  private readonly shown = new Map<HTMLVideoElement, Shown>();
  private background = document.visibilityState === 'hidden';
  private timer: ReturnType<typeof setTimeout> | undefined;
  readonly stand: ElementInfo;

  constructor(private readonly track: RemoteVideoTrack) {
    const views = this.shown;
    const backgrounded = () => this.background;
    this.stand = {
      element: track,
      width: () => unbounded,
      height: () => unbounded,
      get visible() {
        for (const view of views.values()) if (view.intersecting && !backgrounded()) return true;
        return false;
      },
      get pictureInPicture() {
        for (const view of views.values()) if (view.inPip) return true;
        return false;
      },
      visibilityChangedAt: 0,
      observe: () => undefined,
      stopObserving: () => undefined,
    };
    document.addEventListener('visibilitychange', this.pageVisibility);
  }

  // Told of the stand-in only once it has an element, so that it is never
  // first seen invisible: that would pause the picture as it starts.
  private observed = false;

  private readonly pageVisibility = (): void => {
    clearTimeout(this.timer);
    if (document.visibilityState === 'hidden') {
      this.timer = setTimeout(() => {
        this.background = true;
        this.seen();
      }, backgroundDelay);
      return;
    }
    this.background = false;
    this.seen();
  };

  // seen tells adaptive stream that whether the picture can be seen may have
  // changed.
  seen(): void {
    this.stand.visibilityChangedAt = Date.now();
    this.stand.handleVisibilityChanged?.();
  }

  show(el: HTMLVideoElement, view: Shown): void {
    this.shown.set(el, view);
    if (this.observed) {
      this.seen();
      return;
    }
    this.observed = true;
    this.track.observeElementInfo(this.stand);
  }

  hide(el: HTMLVideoElement): void {
    if (!this.shown.delete(el)) return;
    this.seen();
  }

  release(): void {
    clearTimeout(this.timer);
    document.removeEventListener('visibilitychange', this.pageVisibility);
    if (this.observed) this.track.stopObservingElementInfo(this.stand);
    this.shown.clear();
  }
}

const stands = new WeakMap<RemoteTrack, PictureStand>();

// releasePicture lets go of a share picture's stand-in, once its track has
// ended or gone with its room.
export function releasePicture(track: RemoteTrack): void {
  stands.get(track)?.release();
  stands.delete(track);
}

// ownPicture plays a share's picture into an element of this page, and
// answers how to stop. Only the picture: the element is muted. Adaptive
// stream still pauses it while it is off screen (outside the viewport and
// not in picture-in-picture) or the page is in the background, through the
// track's stand-in (PictureStand). changed is called whenever what the
// picture should ask may have changed: the element resized, the screen's
// density changed, the picture went into or out of picture-in-picture, or
// that window resized, or it went into or out of full screen (issue #3658).
export function ownPicture(track: RemoteTrack, el: HTMLVideoElement, changed: () => void): () => void {
  el.muted = true;
  el.autoplay = true;
  el.playsInline = true;
  el.srcObject = new MediaStream([track.mediaStreamTrack]);
  let stand: PictureStand | undefined;
  if (adaptive(track)) {
    stand = stands.get(track) ?? new PictureStand(track);
    stands.set(track, stand);
  }
  let pip: PictureInPictureWindow | null = document.pictureInPictureElement === el ? pipWindows.get(el) ?? null : null;
  const view: Shown = { intersecting: true, inPip: document.pictureInPictureElement === el };
  stand?.show(el, view);
  const intersection = typeof IntersectionObserver === 'undefined' ? null : new IntersectionObserver((entries) => {
    for (const entry of entries) {
      if (entry.target !== el) continue;
      view.intersecting = entry.isIntersecting;
      stand?.seen();
    }
  });
  intersection?.observe(el);
  const resize = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(() => { changed(); });
  resize?.observe(el);
  // The density is followed by a query on the one it is now, asked anew each
  // time it changes.
  let density: MediaQueryList | null = null;
  const densityChanged = () => {
    followDensity();
    changed();
  };
  const followDensity = () => {
    density?.removeEventListener('change', densityChanged);
    density = typeof window.matchMedia === 'function' ? window.matchMedia(`(resolution: ${String(window.devicePixelRatio)}dppx)`) : null;
    density?.addEventListener('change', densityChanged);
  };
  followDensity();
  const pipResized = () => { changed(); };
  const enter = (event: Event) => {
    pip?.removeEventListener('resize', pipResized);
    pip = (event as PictureInPictureEvent).pictureInPictureWindow;
    pipWindows.set(el, pip);
    pip.addEventListener('resize', pipResized);
    view.inPip = true;
    stand?.seen();
    changed();
  };
  const leave = () => {
    pip?.removeEventListener('resize', pipResized);
    pip = null;
    pipWindows.delete(el);
    view.inPip = false;
    stand?.seen();
    changed();
  };
  el.addEventListener('enterpictureinpicture', enter);
  el.addEventListener('leavepictureinpicture', leave);
  pip?.addEventListener('resize', pipResized);
  // Any element's change is this one's to look at: whether the picture is full
  // screen is read where it is asked (inFullScreen), so leaving by Escape, by
  // the button and by the frame going are all one.
  const fullScreened = () => { changed(); };
  const appleEnter = () => {
    appleFullScreen.add(el);
    changed();
  };
  const appleLeave = () => {
    appleFullScreen.delete(el);
    changed();
  };
  // Left while no picture was played here (between two rooms), untold.
  if ((el as { webkitDisplayingFullscreen?: boolean }).webkitDisplayingFullscreen === false) appleFullScreen.delete(el);
  document.addEventListener('fullscreenchange', fullScreened);
  el.addEventListener('webkitbeginfullscreen', appleEnter);
  el.addEventListener('webkitendfullscreen', appleLeave);
  return () => {
    document.removeEventListener('fullscreenchange', fullScreened);
    el.removeEventListener('webkitbeginfullscreen', appleEnter);
    el.removeEventListener('webkitendfullscreen', appleLeave);
    stand?.hide(el);
    intersection?.disconnect();
    resize?.disconnect();
    density?.removeEventListener('change', densityChanged);
    pip?.removeEventListener('resize', pipResized);
    el.removeEventListener('enterpictureinpicture', enter);
    el.removeEventListener('leavepictureinpicture', leave);
    if (el.srcObject instanceof MediaStream && el.srcObject.getTracks().includes(track.mediaStreamTrack)) el.srcObject = null;
  };
}

// floorOf is the smallest layer a watched stream may be sent (issue #2556):
// the one above the preview layer, 720p where the share has it, else the
// top. A watched stream is never the preview layer's 5 fps, however small its
// tile. A share without a preview layer (an older client's, whose lowest is
// 720p) has no floor.
export function floorOf(layers: readonly Layer[] | undefined): Track.Dimensions | null {
  if (layers === undefined || !offersPreview(layers)) return null;
  const above = [...layers].sort((a, b) => a.quality - b.quality)[1];
  return above === undefined ? null : { width: above.width, height: above.height };
}

// The share of the height asked that LiveKit's server takes a layer to
// cover (v1.13.7, mediatrackreceiver.go layerSelectionTolerance): it takes
// the lowest layer whose height is at least uint32(float32(height) × 0.9).
const layerSelectionTolerance = 0.9;

// floorAsked is the least size a watched stream may ask (issue #2556): its
// floor layer's, but tall enough that, less the server's tolerance, it is
// taller than the preview layer, which would otherwise cover it: a preview
// of 180 and a next layer of 189 asked as 189 is 170 to the server, and the
// preview layer is chosen. The least height the server reads as above the
// preview layer, computed in float32 as the server does: one pixel more can
// skip the next layer when it is barely taller than the preview.
export function floorAsked(layers: readonly Layer[] | undefined): Track.Dimensions | null {
  const floor = floorOf(layers);
  if (layers === undefined || floor === null) return null;
  let preview = layers[0];
  for (const layer of layers) if (preview === undefined || layer.quality < preview.quality) preview = layer;
  // Of two layers of one height the server takes the higher, so a floor as
  // tall as the preview layer is chosen when asked at its own height.
  if (preview === undefined || floor.height <= preview.height) return { width: floor.width, height: floor.height };
  const above = preview.height + 1;
  const tolerance = Math.fround(layerSelectionTolerance);
  const seen = (h: number): number => Math.trunc(Math.fround(Math.fround(h) * tolerance));
  let clear = Math.max(1, Math.floor(above / layerSelectionTolerance) - 1);
  while (seen(clear) < above) clear += 1;
  return { width: floor.width, height: Math.max(floor.height, clear) };
}

// The pictures Safari on iPhone shows full screen in its own player
// (webkitEnterFullscreen, fullscreen.ts). It sets no
// document.fullscreenElement there, and tells only the video element.
const appleFullScreen = new WeakSet<HTMLVideoElement>();

// inFullScreen says whether a stream's picture is what is full screen now
// (issue #3658): the video itself, or the frame straight around it, which is
// what Full screen opens (fullscreenVideo). Not a larger part of the page,
// which can hold several streams.
function inFullScreen(el: HTMLVideoElement): boolean {
  if (appleFullScreen.has(el)) return true;
  const full = document.fullscreenElement;
  return full != null && (full === el || full === el.parentElement);
}

// shownSize is the size a watched picture is shown at, in CSS pixels: its
// picture-in-picture window's while it is in one, else its element's; null
// for none. In the iPhone's own player the element keeps its size in the
// page, so it is the screen's, lying down, as the phone may be turned.
export function shownSize(el: HTMLVideoElement | undefined): Track.Dimensions | null {
  if (el === undefined) return null;
  if (appleFullScreen.has(el)) {
    const { width, height } = window.screen;
    if (width > 0 && height > 0) return { width: Math.max(width, height), height: Math.min(width, height) };
  }
  const pip = document.pictureInPictureElement === el ? pipWindows.get(el) : undefined;
  const width = pip?.width ?? el.clientWidth;
  const height = pip?.height ?? el.clientHeight;
  return width > 0 && height > 0 ? { width, height } : null;
}

// What a share's picture asks of the server: a quality, or a size, which
// LiveKit (v1.13.7, mediatrackreceiver.go GetQualityForDimension) answers
// with the lowest layer whose height covers nine tenths of the height asked.
// A size is asked only of a picture the page has; until then, the quality.
export interface PictureAsk {
  readonly quality: VideoQuality;
  readonly size: Track.Dimensions | null;
}

// pictureAsk is what a share's picture asks (voice-multi-share.md §7.1,
// §7.6): a preview, the preview layer (LOW, as a quality: no size, so the
// server's choice by height never applies); a watched stream held (not
// focused, not in picture-in-picture, not full screen), the layer above the
// preview layer (MEDIUM), or the lowest of a share without one; a watched
// stream sized (focused, in picture-in-picture, or full screen for as long as
// it is; issue #3658), the size it is shown at in device pixels at the
// screen's density now, raised to its floor (floorAsked) in both width and
// height, so that it is never sent the preview layer.
export function pictureAsk(role: 'preview' | 'held' | 'sized', layers: readonly Layer[] | undefined, shown: Track.Dimensions | null, density: number = pixelDensity()): PictureAsk {
  if (role === 'preview') return { quality: VideoQuality.LOW, size: null };
  const held = offersPreview(layers) ? VideoQuality.MEDIUM : VideoQuality.LOW;
  if (role === 'held' || shown === null) return { quality: held, size: null };
  const want = { width: Math.ceil(shown.width * density), height: Math.ceil(shown.height * density) };
  // At or below the floor layer, ask for it by quality: a size can't reach
  // it when its height ties the layer above (the server takes the higher of
  // two of one height) or the preview layer's.
  const floorLayer = floorOf(layers);
  if (floorLayer !== null && want.height <= floorLayer.height) return { quality: VideoQuality.MEDIUM, size: null };
  const floor = floorAsked(layers);
  return {
    quality: held,
    size: {
      width: Math.max(want.width, floor?.width ?? 1),
      height: Math.max(want.height, floor?.height ?? 1),
    },
  };
}

// askPicture puts an ask on a share's publication. A size only once its
// track has arrived (the SDK keeps none before); the quality until then.
// Each is the publication's own state, and asking the same again sends
// nothing: a full reconnect gives the room new publications, asked anew.
export function askPicture(pub: RemoteTrackPublication, ask: PictureAsk): void {
  if (ask.size !== null && pub.track !== undefined) {
    pub.setVideoDimensions(ask.size);
    return;
  }
  if (pub.videoQuality !== ask.quality) pub.setVideoQuality(ask.quality);
}

// askAfresh puts an ask on a publication just subscribed, and sends it
// whether or not it is the publication's already (one kept from an earlier
// subscription is not sent again by the SDK): the server then has it with
// the subscription, never binding the picture to a layer of its own choice
// first. The SDK takes no ask before the subscription (it refuses one for a
// publication not desired), so this is the very next message.
export function askAfresh(pub: RemoteTrackPublication, ask: PictureAsk): void {
  const told = { sent: false };
  const sending = () => { told.sent = true; };
  pub.on(TrackEvent.UpdateSettings, sending);
  askPicture(pub, ask);
  pub.off(TrackEvent.UpdateSettings, sending);
  if (!told.sent) pub.emitTrackUpdate();
}

const isShare = (source: Track.Source) => source === Track.Source.ScreenShare || source === Track.Source.ScreenShareAudio;

// LiveKit 2.22.3 observes PiP visibility (including a background tab), but
// HTMLElementInfo.width/height still read clientWidth/clientHeight. Supply
// the actual PiP dimensions through the same track event the SDK observes.
// Reapply after an in-page ResizeObserver update; no private SDK fields, DOM
// sizing tricks or audio/subscription changes. A remote camera's tile is
// sized this way (playCamera, issue #1954). A share's picture is not: it asks
// for its layer itself, its PiP window's size included (ownPicture,
// pictureAsk; issue #2556).
// Both sizes are scaled as the SDK scales its own (pixelDensity), so a dense
// screen is sent the layer it would be sent for an element of that size.
// pipWindows is each element's PiP window while it is in one, for both.
const pipWindows = new WeakMap<HTMLVideoElement, PictureInPictureWindow>();

// pixelDensity is the SDK's default (roomOptions sets none): 2 on a screen
// denser than 2, else 1 (RemoteVideoTrack.getPixelDensity).
const pixelDensity = () => (window.devicePixelRatio > 2 ? 2 : 1);

export function sizePictureInPicture(video: HTMLVideoElement, track: RemoteTrack, changed: () => void): () => void {
  let pip: PictureInPictureWindow | null = document.pictureInPictureElement === video ? pipWindows.get(video) ?? null : null;
  let emitting = false;
  const emit = (width: number, height: number) => {
    const density = pixelDensity();
    track.emit(TrackEvent.VideoDimensionsChanged, { width: width * density, height: height * density });
  };
  const size = () => {
    if (pip === null || emitting) return;
    emitting = true;
    emit(pip.width, pip.height);
    emitting = false;
  };
  const leave = () => {
    pip?.removeEventListener('resize', size);
    pip = null;
    pipWindows.delete(video);
    changed();
    emit(video.clientWidth, video.clientHeight);
  };
  const enter = (event: Event) => {
    pip?.removeEventListener('resize', size);
    pip = (event as PictureInPictureEvent).pictureInPictureWindow;
    pipWindows.set(video, pip);
    pip.addEventListener('resize', size);
    changed();
    size();
  };
  video.addEventListener('enterpictureinpicture', enter);
  video.addEventListener('leavepictureinpicture', leave);
  track.on(TrackEvent.VideoDimensionsChanged, size);
  pip?.addEventListener('resize', size);
  size();
  return () => {
    pip?.removeEventListener('resize', size);
    video.removeEventListener('enterpictureinpicture', enter);
    video.removeEventListener('leavepictureinpicture', leave);
    track.off(TrackEvent.VideoDimensionsChanged, size);
  };
}

// A share's capture between two connections: still capturing, published on
// neither.
class Kept implements KeptScreen {
  readonly tracks: readonly LocalTrack[];
  readonly audio: boolean;
  // What Auto settled to for this capture, if it was chosen (issue #1659), so
  // the next connection declares and shapes the same.
  readonly resolved: SettledResolution | null;
  onEnded: (() => void) | null = null;
  // Takes down what the SDK may have published of the capture since.
  private readonly takeDown: () => void;

  constructor(tracks: readonly LocalTrack[], resolved: SettledResolution | null, takeDown: () => void) {
    this.tracks = tracks;
    this.takeDown = takeDown;
    this.resolved = resolved;
    this.audio = tracks.some((t) => t.source === Track.Source.ScreenShareAudio);
    const video = tracks.find((t) => t.source === Track.Source.ScreenShare);
    video?.mediaStreamTrack.addEventListener('ended', () => {
      const ended = this.onEnded;
      this.onEnded = null;
      ended?.();
    });
  }

  live = (): boolean => this.tracks.length > 0 && this.tracks.every((t) => t.mediaStreamTrack.readyState === 'live');

  stop = (): void => {
    for (const t of this.tracks) t.stop();
    this.takeDown();
  };
}

// A camera's capture between two connections: still capturing, blanked,
// published on neither.
class KeptCam implements KeptCamera {
  readonly track: LocalVideoTrack;
  onEnded: (() => void) | null = null;
  // Takes down what the SDK may have published of the capture since.
  private readonly takeDown: () => void;

  constructor(track: LocalVideoTrack, takeDown: () => void) {
    this.track = track;
    this.takeDown = takeDown;
    // The track's own event, which follows the capture through a switch of
    // camera (the SDK moves it to each new MediaStreamTrack).
    track.on(TrackEvent.Ended, this.ended);
  }

  private readonly ended = (): void => {
    const ended = this.onEnded;
    this.onEnded = null;
    ended?.();
  };

  live = (): boolean => this.track.mediaStreamTrack.readyState === 'live';

  stop = (): void => {
    this.forget();
    this.track.stop();
    this.takeDown();
  };

  // forget stops listening: the capture is a connection's again.
  forget = (): void => {
    this.onEnded = null;
    this.track.off(TrackEvent.Ended, this.ended);
  };
}

// How many samples the level is read from: 512, about 10 ms at 48 kHz, the
// frame conch-voice's open microphone judges (conch-voice.md section 3).
// It was 1024 until issue #965; with the level read every 10 ms, a longer
// window would let a loud onset show only once it filled more of it.
export const levelWindow = 512;

class LiveKitAdapter implements Room {
  private readonly room = new LiveKitRoom(roomOptions);
  // The output every voice plays on (issue #660).
  private readonly speakers = new RoomSpeakers(this.room);

  participantSid(): string | undefined {
    return this.room.localParticipant.sid || undefined;
  }

  // The participant's sid when a full reconnect began, until it is over.
  private reconnectSid: string | undefined;

  // checkRestarted says once that LiveKit took a connection made anew (issue
  // #3879). The SDK has no event for it, but the participant has a new sid as
  // soon as it does, up to two seconds before Reconnected. Should that
  // connection fail as well, the next one is told too.
  private checkRestarted(): void {
    const sid = this.participantSid();
    if (this.reconnectSid === undefined || sid === undefined || sid === this.reconnectSid) return;
    this.reconnectSid = sid;
    this.events?.onRestarted();
  }

  // LiveKit's joined_at for this connection, in whole seconds, as the SDK's
  // getter gives it. Before the join is answered there is no participant info,
  // and the SDK's getter would make up the current time, so the sid gates it.
  joinedAt(): number | undefined {
    const local = this.room.localParticipant;
    const at = local.sid ? local.joinedAt : undefined;
    return at === undefined ? undefined : Math.floor(at.getTime() / 1000);
  }

  // The same in milliseconds (issue #2762), from LiveKit's answer to the join:
  // the SDK's participant has no getter for it. A full reconnect is another
  // join with another answer; the sid says whose the answer is meanwhile. A
  // LiveKit from before joined_at_ms leaves it 0. The engine is the SDK's own,
  // not its API: without it there is only the second above.
  joinedAtMs(): number | undefined {
    const { engine } = this.room as { readonly engine?: LiveKitRoom['engine'] };
    const joined = engine?.latestJoinResponse?.participant;
    if (joined === undefined || joined.sid === '' || joined.sid !== this.room.localParticipant.sid) return undefined;
    return Number(joined.joinedAtMs) || undefined;
  }

  path(): 'up' | 'down' | null {
    const { localParticipant: local, remoteParticipants: others } = this.room;
    return pathOf([
      ...[...local.trackPublications.values()].map((pub) => pub.track?.sender),
      ...[...others.values()].flatMap((p) => [...p.trackPublications.values()].map((pub) => pub.track?.receiver)),
    ]);
  }

  hasRemoteParticipant(identity: string): boolean {
    return this.room.remoteParticipants.has(identity);
  }
  // Set by close(); every step after an await checks it.
  private closed = false;
  private events: RoomEvents | null = null;
  private track: LocalAudioTrack | null = null;
  private publication: LocalTrackPublication | null = null;
  // The tap on the microphone. owned is whether the tap made its context
  // (and so closes it) or was given the client's, which outlives the tap: a
  // mic switch makes a new tap on the same context (issue #1794). stop undoes
  // what the tap added to a context it does not own: the listener, and the
  // nodes.
  private tap: { readonly context: AudioContext; readonly analyser: AnalyserNode; readonly clone: MediaStreamTrack; readonly owned: boolean; readonly stop: () => void } | null = null;
  // The audio context the client made inside the Join gesture, for the meter
  // (issue #1794). Never closed here: the client does.
  private given: AudioContext | null = null;
  private wantSending = false;
  // The microphone chosen, by device id, or null for the system default; and
  // whether the capture was lost, when nothing captures until a new choice.
  private choice: string | null = null;
  private lost = false;
  // Whether the browser's voice processing is asked for (issue #659).
  private processing = true;
  // The first capture and publish of the microphone while it is under way,
  // and the switches asked for: one capture at a time (issue #669). A second
  // publish joins the one under way, and a switch waits for it and then
  // moves it, the last switch alone.
  private publishing: Promise<void> | null = null;
  private switches = 0;
  // Whether this connection may publish the microphone, as the client was
  // last told (issue #3565): allowed until LiveKit says otherwise. micTurn
  // numbers each time the microphone was let go of, so that a capture or a
  // publish begun before one is never used, and withdrawals are who waits for
  // such a publish.
  private micAllowed = true;
  private micTurn = 0;
  // The turn the capture and publish under way (publishing) was begun in.
  private publishingTurn = 0;
  private withdrawals = new Set<() => void>();
  private deafened = false;
  // The elements playing each microphone, by track sid, and whose it is; and
  // the volume of each person not at full volume, by principal (issue #661).
  // held is the element's volumechange listener, which keeps the mute on (the
  // SDK unmutes an element when it starts playback, a tap's or its own).
  private readonly elements = new Map<string, { readonly el: HTMLMediaElement; readonly track: RemoteTrack; readonly principal: number | null; readonly held: () => void }>();
  private readonly volumes = new Map<number, number>();
  private readonly buffer = new Uint8Array(levelWindow);
  // The share this page captured, until it is stopped; and whether this
  // adapter is the one taking it down, so its own unpublish is not reported.
  private screen: LocalTrack[] = [];
  private shareQuality: ShareQuality = defaultShareQuality;
  private shareQualityChange: Promise<void> = Promise.resolve();
  // What Auto settled to for the capture held (issue #1659): decided once, from
  // the capture's size before any cap, and kept while the capture is, so a later
  // change of the encodings does not read the capped size and flip it.
  private autoResolved: SettledResolution | null = null;
  // The choice the held capture was last constrained for (constrainShare), or
  // null for a capture not constrained here (just picked, or adopted). A live
  // capture lowered by a choice keeps its higher cap and the sender narrows it,
  // so this names the choice, not necessarily the cap the capture holds.
  private cappedAs: string | null = null;
  // The capture size the sender's encodings were last fitted to (shapeSender),
  // as "WxH", or null before any. A live capture is not narrowed to a lower
  // choice (constrainShare), so one that grows later is fitted again
  // (watchShareSize) rather than sent above the choice.
  private shapedSize: string | null = null;
  // Stops watchShareSize, while it runs.
  private unwatchShareSize: (() => void) | null = null;
  private stoppingScreen = false;
  private unwatchScreen: (() => void) | null = null;
  // Called at the next change of this connection's own permission, and when
  // the share is stopped, kept or closed: where a share's publish refused for
  // want of the claim's grant waits (publishGranted).
  private grantWaiters: (() => void)[] = [];
  // The browser ended the capture (its own stop control, or the shared tab
  // or window closed).
  private captureEnded = false;
  // Each watched stream by publisher, the one focused (left to adaptive
  // stream), the elements each plays into and its arrived tracks
  // (voice-multi-share.md §7.1, #1509). A publisher is the person, whether their own p<id> or their
  // desktop companion p<id>.screen publishes the stream (publisherOf).
  private watching: ReadonlySet<number> = new Set();
  private focused: number | null = null;
  private readonly streamSinks = new Map<number, ShareSink>();
  // Each previewed stream by publisher (issue #2556): the stream tiles that
  // show a live preview now, the element each plays into (a picture alone:
  // there is no element for sound), and the publishers whose stream offers no
  // preview layer, as last told.
  private previewing: ReadonlySet<number> = new Set();
  private readonly previewSinks = new Map<number, HTMLVideoElement>();
  // How to stop each preview playing into its element (ownPicture).
  private readonly previewPlaying = new Map<number, () => void>();
  // How to stop each watched stream's picture playing into its tile
  // (ownPicture).
  private readonly watchedPlaying = new Map<number, () => void>();
  // Each publisher whose share has no preview layer, by that share's
  // publication: a later share of theirs is judged afresh (previewOffer).
  private readonly noPreview = new Map<number, string>();
  private readonly remoteShares = new Map<number, { video: RemoteTrack | null; audio: RemoteTrack | null }>();
  // The camera this page captured, until it is stopped or kept; its
  // publication once published; whether this adapter is taking it down, so
  // its own unpublish is not reported; and the element of the self-view.
  private camera: LocalVideoTrack | null = null;
  private cameraPub: LocalTrackPublication | null = null;
  private stoppingCamera = false;
  // Numbers each capture of the camera, and each stop or keep: a capture
  // that completes after a newer one began, or after a stop, is stopped at
  // once and never held, so no capture is left running unreferenced.
  private cameraTurn = 0;
  // The switch of camera under way, and the number of the last one asked
  // for (switchCamera).
  private switching: Promise<void> = Promise.resolve();
  private switchTurn = 0;
  // Stops listening for the held camera's end (holdCamera).
  private forgetEnded: () => void = () => undefined;
  // The captures this connection kept for the next one: never its to stop.
  private readonly keptTracks = new WeakSet<LocalVideoTrack>();
  // The capture this connection gave up last, until it takes it back: in a
  // full reconnect the SDK publishes it here again, blanked (issue #3874).
  private keptCamera: LocalVideoTrack | null = null;
  // The same for a share's tracks (issue #3876).
  private keptScreen: readonly LocalTrack[] = [];
  // The tracks that arrived with a kind their source disagrees with (S1),
  // by sid: never subscribed again.
  private readonly refused = new Set<string>();
  private selfView: HTMLVideoElement | null = null;
  // Where the sharer's own preview plays: the local screen picture, muted, with
  // no sound of the share ever played back (#2197). It follows the current
  // capture: attached when one is held, let go when it is stopped or kept.
  private shareSelfView: HTMLVideoElement | null = null;
  // Whether the call view is shown, who presence shows holding a camera
  // claim, the camera tracks received by principal, and the element each
  // plays into.
  private viewing = false;
  private shown = true;
  private claimed: ReadonlySet<number> = new Set();
  // The desktop's screen companion (issue #1581): it publishes a screen and
  // nothing else, asks for no sound with it, and subscribes to no voice.
  private companion = false;
  // Incremented when capture stops or Leave begins. A picker or constraint
  // change that resumes from an earlier epoch may never install its tracks.
  private leaveEpoch = 0;
  private readonly remoteCameras = new Map<number, RemoteTrack>();
  private readonly cameraViews = new Map<number, HTMLVideoElement>();
  // Each played camera's PiP sizing (sizePictureInPicture, issue #1954), by
  // principal, while its track plays into its tile.
  private readonly cameraPipSizes = new Map<number, () => void>();

  async connect(url: string, token: string, roomName: string, publish: boolean, events: RoomEvents, audio?: AudioContext | null): Promise<void> {
    this.ensureOpen();
    this.events = events;
    this.given = audio ?? null;
    // Held for this adapter alone: its close() releases these and no other
    // connection's.
    redactor.hold(this, token, roomName);
    const room = this.room;
    // Select dual-PC mode at join, after all pre-connection settings. This
    // keeps the receive sections out of the companion's publisher BUNDLE,
    // where the SDK adds VP8 bitrate parameters to the send section alone.
    if (this.companion) room.options.singlePeerConnection = false;
    room
      .on(RoomEvent.Reconnecting, () => {
        this.reconnectSid = this.participantSid();
        events.onReconnecting();
      })
      // A signal-only resume (the signal socket lost, the media kept) is the
      // same Reconnecting to the person as a full restart: state changes made
      // meanwhile cannot reach the server (issue #1678). It ends in the same
      // Reconnected as a restart does: livekit-client 2.22 has no
      // SignalReconnected event.
      .on(RoomEvent.SignalReconnecting, events.onReconnecting)
      .on(RoomEvent.Reconnected, () => {
        this.checkRestarted();
        // Subscriptions are asked for again on a connection made anew.
        this.subscribeAll();
        this.checkRepublished();
        events.onReconnected();
      })
      .on(RoomEvent.Disconnected, (reason?: DisconnectReason) => {
        events.onDisconnected(causeOf(reason));
      })
      .on(RoomEvent.ActiveSpeakersChanged, (speakers: Participant[]) => {
        // The local participant is told apart from the remote ones: another
        // client of the same person (a viewer, a companion) maps to the same
        // principal and must still count as speaking.
        const local = speakers.some((p) => p === room.localParticipant);
        const ids = speakers
          .filter((p) => p !== room.localParticipant)
          .map((p) => principalOf(p.identity))
          .filter((n): n is number => n !== null);
        events.onSpeakers(ids, local);
      })
      .on(RoomEvent.TrackPublished, (pub: RemoteTrackPublication, participant: RemoteParticipant) => {
        this.subscribe(pub, participant);
      })
      .on(RoomEvent.TrackSubscribed, (track: RemoteTrack, pub: RemoteTrackPublication, participant: RemoteParticipant) => {
        // Nothing is played, or left in the page, after a close.
        if (this.closed) return;
        // Subscribed by choice alone, and the choice is made again here, on
        // what arrived: a track whose kind disagrees with its source is let
        // go, never played or shown (S1).
        const principal = isShare(track.source) ? publisherOf(participant.identity) : principalOf(participant.identity);
        if (!wanted(track.source, track.kind, principal, this.wantsOf(participant))) {
          // A kind its source disagrees with is never wanted, whatever the
          // page shows: remembered, so no later choice subscribes it again.
          if (!compatible(track.source, track.kind)) this.refused.add(pub.trackSid);
          pub.setSubscribed(false);
          return;
        }
        if (isShare(track.source)) {
          if (principal !== null) this.shared(track, principal);
          return;
        }
        if (track.source === Track.Source.Camera) {
          this.cameraArrived(track, participant);
          return;
        }
        if (track.kind !== Track.Kind.Audio) return;
        const el = track.attach();
        el.muted = this.silent(principal);
        el.volume = this.volumeOf(principal);
        this.speakers.settle(el);
        // A muted flag changed under us (the SDK's restart of playback when
        // an iOS page is visible again) is put back.
        const held = (): void => {
          if (el.muted !== this.silent(principal)) el.muted = this.silent(principal);
        };
        el.addEventListener('volumechange', held);
        // A voice the browser refused (paused) or let go of is told as the
        // page's playback, not only the room's: see playbackAllowed.
        el.addEventListener('playing', this.reportPlayback);
        el.addEventListener('pause', this.reportPlayback);
        this.elements.set(track.sid ?? '', { el, track, principal, held });
        document.body.appendChild(el);
      })
      .on(RoomEvent.TrackUnsubscribed, (track: RemoteTrack, _pub: RemoteTrackPublication, participant?: RemoteParticipant) => {
        if (isShare(track.source)) {
          const principal = participant === undefined ? [...this.remoteShares].find(([, tracks]) => tracks.video === track || tracks.audio === track)?.[0] : publisherOf(participant.identity);
          if (principal !== null && principal !== undefined) this.unshared(track, principal);
          return;
        }
        if (track.source === Track.Source.Camera) {
          this.cameraGone(track);
          return;
        }
        // livekit-client has already detached the track's elements when it
        // emits this (RemoteTrackPublication.setTrack: prevTrack.detach(), then
        // the Unsubscribed event), so detach() gives back [] here: the element
        // this adapter holds for the sid is removed as well, or it stays in
        // the page for the rest of the call.
        for (const el of track.detach()) el.remove();
        const gone = this.elements.get(track.sid ?? '');
        gone?.el.remove();
        gone?.el.removeEventListener('volumechange', gone.held);
        gone?.el.removeEventListener('playing', this.reportPlayback);
        gone?.el.removeEventListener('pause', this.reportPlayback);
        this.elements.delete(track.sid ?? '');
        this.reportPlayback();
      })
      .on(RoomEvent.LocalTrackPublished, (pub: LocalTrackPublication) => {
        if (pub.source === Track.Source.Camera) {
          // The SDK, publishing every track again after a full reconnect,
          // publishes a camera turned off in that moment too. Nobody holds
          // it, so it is taken down.
          if (pub.track !== undefined && pub.track !== this.camera && pub.track !== this.keptCamera) void unpublish(room, pub.track);
          return;
        }
        if (isShare(pub.source)) {
          // And a share stopped in that moment.
          if (pub.track !== undefined && !this.screen.includes(pub.track) && !this.keptScreen.includes(pub.track)) void unpublish(room, pub.track);
          return;
        }
        if (pub.source !== Track.Source.Microphone) return;
        // Published again by the SDK after a full reconnect: as the gate is now.
        // The SDK makes a new publication for the same track and empties the old
        // one, so it is the new one that a press unmutes from here on. One that
        // comes only after Reconnected is not kept (checkRepublished).
        const kept = settleMicrophone(room, pub, this.track, () => this.wantSending);
        if (kept && this.publication !== null && pub.track !== undefined) this.publication = pub;
      })
      .on(RoomEvent.LocalTrackUnpublished, (pub: LocalTrackPublication) => {
        // The SDK's first act on a connection made anew.
        this.checkRestarted();
        if (pub.source === Track.Source.Microphone) {
          this.microphoneUnpublished(pub);
          return;
        }
        // The camera went without this adapter taking it down: LiveKit took
        // the source away (the claim ended, or the pass withdrew it). The SDK
        // also unpublishes every track when the server ends the connection,
        // just before it says the room is disconnected, so the cause is read
        // once that is over: a connection's end is the client's to act on
        // (disconnect.ts cameraAfter), and not the server taking the camera.
        if (pub.source === Track.Source.Camera) {
          if (this.stoppingCamera || this.closed) return;
          const track = pub.track;
          if (track !== undefined && track !== this.camera) return;
          // In a full reconnect the SDK takes each track down itself, to
          // publish it again at once on the new connection (issue #3874).
          // Told now, before it does, so that what it publishes is blanked.
          if (track !== undefined && room.state === ConnectionState.Reconnecting) {
            events.onCameraInterrupted();
            return;
          }
          this.cameraPub = null;
          window.setTimeout(() => {
            if (this.closed || room.state === ConnectionState.Disconnected) return;
            if (track !== undefined && track !== this.camera) return;
            events.onCameraEnded('server');
          }, 0);
          return;
        }
        // The share's picture went without this adapter taking it down: the
        // server withdrew the share, unless the browser's own stop control
        // ended the capture. The SDK unpublishes an ended capture from inside
        // the same ended event that tells this adapter, and may do it first,
        // so the cause is read once that event is over. A track no longer
        // this connection's share (stopped, or kept for the next connection,
        // and taken down once a publish under way completed) is not reported.
        if (pub.source !== Track.Source.ScreenShare || this.stoppingScreen || this.closed) return;
        if (pub.track !== undefined && !this.screen.includes(pub.track)) return;
        // A full reconnect, as for the camera above. This comes before the SDK
        // publishes any track again, so the sound is silent from here on too.
        if (pub.track !== undefined && room.state === ConnectionState.Reconnecting) {
          events.onScreenInterrupted();
          return;
        }
        window.setTimeout(() => {
          if (!this.captureEnded && !this.closed) events.onScreenEnded('server');
        }, 0);
      })
      .on(RoomEvent.ParticipantPermissionsChanged, (_prev: unknown, participant: Participant) => {
        if (participant !== room.localParticipant) return;
        this.wakeGrant();
        this.microphonePermission();
      })
      .on(RoomEvent.AudioPlaybackStatusChanged, () => {
        // Read as the event fires, with the room's answer and every voice
        // element's (playbackAllowed): playing starts and is refused again (a
        // call, an interruption) as the browser decides.
        if (this.closed) return;
        this.keepMuted();
        events.onPlayback(this.playbackAllowed());
      })
      .on(RoomEvent.MediaDevicesChanged, () => {
        void this.devicesChanged();
      })
      .on(RoomEvent.ActiveDeviceChanged, (kind: MediaDeviceKind, id: string) => {
        if (!this.closed) this.speakers.changed(kind, id, events.onOutputMoved);
      })
      .on(RoomEvent.SignalConnected, () => {
        // The SDK sets the room's name from the join response just before this
        // event, well before connect resolves, and logs it meanwhile: held now.
        redactor.hold(this, room.name);
      })
      .on(RoomEvent.TrackUnmuted, (pub: TrackPublication, participant: Participant) => {
        // Unmuted by someone else (the room API) while the gate is shut: muted
        // again. An unmute of our own comes with the gate open.
        if (participant !== room.localParticipant || pub.source !== Track.Source.Microphone || this.wantSending) return;
        void (pub as LocalTrackPublication).mute().catch(() => undefined);
      });
    await room.connect(url, token, connectOptions);
    // The room's own name again, in case the event above came without it (a
    // repeat is harmless): the companion's grant names none (its roomName is
    // empty, and a value under 4 characters is never held), yet the SDK logs
    // the name at info and debug.
    redactor.hold(this, room.name);
    this.ensureOpen();
    // Whoever was already in the room: their tracks are subscribed by choice too.
    this.subscribeAll();
    // Whether the browser lets this page play what it just subscribed to.
    events.onPlayback(this.playbackAllowed());
    this.microphonePermission();
    if (!publish || !this.micAllowed) return;
    try {
      await this.publishMicrophone();
    } catch (err) {
      // The permission was taken back during the join: the client has been
      // told, and the connection is good without a microphone.
      if (!(err instanceof WithdrawnError)) throw err;
    }
  }

  setMicrophone(choice: string | null): void {
    this.choice = choice;
  }

  setProcessing(on: boolean): void {
    this.processing = on;
  }

  // audio is the meter's context when the capture follows a click (Use
  // microphone after Watch only, issue #1794): the tap uses it, as at a join.
  //
  // It rejects with a WithdrawnError as soon as LiveKit takes the permission
  // back, whatever step it was at, and at once while there is none.
  async publishMicrophone(audio?: AudioContext | null): Promise<void> {
    this.ensureOpen();
    if (this.companion) throw new Error('voice: a companion has no microphone');
    if (audio !== undefined) this.given = audio;
    const turn = this.micTurn;
    // A capture asked for before the microphone was last let go of only has to
    // be answered, and is then stopped: never two are asked of the browser at
    // a time.
    while (this.publishing !== null && this.publishingTurn !== turn) {
      await this.untilWithdrawn(this.publishing.catch(() => undefined));
      this.ensureMicrophone(turn);
    }
    if (!this.micAllowed) throw new WithdrawnError();
    // One under way is joined, to its end: its track is set before it is
    // published.
    if (this.publishing === null) {
      if (this.track !== null) return;
      this.publishingTurn = turn;
      const publishing = this.capturePublish(turn).finally(() => {
        if (this.publishing === publishing) this.publishing = null;
      });
      this.publishing = publishing;
    }
    await this.untilWithdrawn(this.publishing);
  }

  // untilWithdrawn settles as p does, or rejects as soon as the microphone is
  // let go of.
  private untilWithdrawn(p: Promise<void>): Promise<void> {
    return new Promise<void>((resolve, reject) => {
      const withdrawn = (): void => {
        reject(new WithdrawnError());
      };
      this.withdrawals.add(withdrawn);
      p.then(resolve, reject).finally(() => {
        this.withdrawals.delete(withdrawn);
      });
    });
  }

  private async capturePublish(turn: number): Promise<void> {
    const room = this.room;
    const track = await captureMicrophone(this.choice, this.processing);
    // From here the microphone is open: any failure, or a close or a
    // withdrawal that came while a step was pending, stops it before the
    // error goes on.
    try {
      this.ensureMicrophone(turn);
      this.track = track;
      this.lost = false;
      track.on(TrackEvent.Ended, () => {
        this.microphoneLost(track);
      });
      // Muted before it is published, so that LiveKit lists it muted from the
      // first: published unmuted and muted after, it was listed unmuted for
      // about 5 ms of every join (measured on the pinned LiveKit), and a pass
      // of conchd's poller landing there recorded a transmission nobody had
      // made (issue #501). The mute after publishing stays, as the second
      // layer.
      await track.mute();
      this.ensureMicrophone(turn);
      const publication = await room.localParticipant.publishTrack(track, { source: Track.Source.Microphone });
      this.ensureMicrophone(turn);
      this.publication = publication;
      await publication.mute();
      this.ensureMicrophone(turn);
    } catch (err) {
      track.stop();
      // Let go of meanwhile, and perhaps captured anew: not this one's to clear.
      if (turn === this.micTurn) {
        this.track = null;
        this.publication = null;
      }
      throw err;
    }
    this.listen(track);
  }

  // switchMicrophone moves the published microphone to another device, or
  // captures the same one again with voice processing as now set (issue #659:
  // the browser ignores a change of the filters on a live capture): the
  // track is restarted on it, which keeps its publication and its mute (the
  // client has shut the gate for the switch). With nothing published yet (the
  // microphone was missing when this connection was made) it is captured and
  // published as at a join. A capture that fails leaves nothing captured: the
  // SDK stops the old capture before it asks for the new one.
  //
  // A switch while the first capture is under way waits for it, and fails
  // with it, rather than capture beside it: a second capture would never be
  // published and would keep its device open until Leave (issue #669). Only
  // the last switch waiting moves the capture, to the choice as it is then.
  async switchMicrophone(choice: string | null): Promise<void> {
    this.ensureOpen();
    if (this.companion) throw new Error('voice: a companion has no microphone');
    this.choice = choice;
    const turn = ++this.switches;
    if (this.publishing !== null) {
      await this.publishMicrophone();
      this.ensureOpen();
      if (turn !== this.switches) return;
    }
    const track = this.track;
    if (track === null) {
      await this.publishMicrophone();
      return;
    }
    // The tap's clone keeps the old device open: it goes first.
    await this.untap();
    try {
      await track.restartTrack(microphoneOptions(choice, this.processing));
    } catch (err) {
      if (track === this.track) this.lost = true;
      track.stop();
      throw err;
    }
    // Closed, or the permission taken back, while the device was being
    // opened: the track was stopped before the restart had its new capture,
    // so it is stopped again here.
    if (this.closed || track !== this.track) {
      track.stop();
      throw new ClosedError();
    }
    this.lost = false;
    this.listen(track);
  }

  // microphones lists the browser's microphones without asking for any:
  // permission requests off, so reading the list never captures a device.
  // A browser that has not been allowed a microphone lists them without
  // names, and then there is no list to choose from (null).
  async microphones(): Promise<readonly Microphone[] | null> {
    const inputs = await LiveKitRoom.getLocalDevices('audioinput', false);
    if (inputs.some((d) => d.label === '')) return null;
    return inputs.map((d) => ({ id: d.deviceId, label: d.label }));
  }

  // microphoneInUse is the device the capture is on, as the capture itself
  // says. Not the SDK's own reading, which lists the devices with permission
  // requests on.
  microphoneInUse(): string | null {
    const track = this.track;
    if (track === null || this.lost) return null;
    const capture = track.mediaStreamTrack;
    if (capture.readyState !== 'live') return null;
    return capture.getSettings().deviceId ?? null;
  }

  // microphoneProcessing is what the capture says of its voice processing,
  // which may not be what was asked: a browser can keep a filter on.
  microphoneProcessing(): Processing | null {
    const track = this.track;
    if (track === null || this.lost) return null;
    const capture = track.mediaStreamTrack;
    if (capture.readyState !== 'live') return null;
    return processingOf(capture.getSettings());
  }

  // devicesChanged follows the browser's devices. A chosen device no longer
  // listed is lost, whether or not its capture has ended: on Linux the sound
  // server may move a stream whose device has gone to another device rather
  // than end it.
  private async devicesChanged(): Promise<void> {
    const track = this.track;
    const choice = this.choice;
    if (track !== null && choice !== null && !this.lost && !this.closed) {
      const inputs = await LiveKitRoom.getLocalDevices('audioinput', false).catch(() => null);
      if (inputs !== null && !inputs.some((d) => d.deviceId === choice) && choice === this.choice) this.microphoneLost(track);
    }
    if (!this.closed) this.events?.onDevicesChanged();
  }

  // microphoneLost stops a capture that ended or whose device went, once,
  // and tells the client. Nothing captures again until the person chooses.
  private microphoneLost(track: LocalAudioTrack): void {
    if (this.closed || track !== this.track || this.lost) return;
    this.lost = true;
    track.stop();
    void this.untap();
    this.events?.onMicrophoneLost();
  }

  // microphonePermission acts on LiveKit's last word on this connection's
  // permission, if it changed whether the microphone may be published, and on
  // nothing else (issue #3565). LiveKit tells the change first and closes the
  // track a moment later, so the capture is let go of here, not then.
  private microphonePermission(): void {
    if (this.closed || this.companion || this.room.localParticipant.permissions === undefined) return;
    const allowed = this.sourceGranted(protoMicrophone);
    if (allowed === this.micAllowed) return;
    this.micAllowed = allowed;
    if (!allowed) this.letGoMicrophone();
    this.events?.onMicrophonePermission(allowed);
  }

  // checkRepublished is for a full reconnect, in which the SDK publishes every
  // track again and only logs one that failed. A microphone left without a
  // publication is let go of, and the client told as for a permission that
  // went and came back: it publishes once more.
  private checkRepublished(): void {
    const track = this.track;
    if (this.closed || track === null || this.publication === null || isPublished(this.room, track)) return;
    this.letGoMicrophone();
    this.events?.onMicrophonePermission(false);
    if (this.micAllowed) this.events?.onMicrophonePermission(true);
  }

  // microphoneUnpublished is the SDK having taken the microphone down because
  // LiveKit closed it. A full reconnect publishes it again (checkRepublished),
  // and a connection that ended is the client's to act on: the SDK says so
  // just after this, so the cause is read once that is over.
  //
  // Mostly the permission's change came first and the track is let go of by
  // now. It can come just after instead (seen on LiveKit 1.14.1), so nothing is
  // sent from here on and the change is waited for. If none comes the
  // permission stands with no track to send on: that is a microphone lost, and
  // nothing is tried again until the person chooses one.
  private microphoneUnpublished(pub: LocalTrackPublication): void {
    const track = this.track;
    if (track === null || pub.track !== track) return;
    window.setTimeout(() => {
      if (this.closed || track !== this.track || this.room.state !== ConnectionState.Connected || isPublished(this.room, track)) return;
      this.letGoMicrophone();
      const turn = this.micTurn;
      this.events?.onMicrophonePermission(false);
      window.setTimeout(() => {
        if (this.closed || turn !== this.micTurn) return;
        this.events?.onMicrophoneLost();
        this.events?.onMicrophonePermission(true);
      }, permissionWait);
    }, 0);
  }

  // letGoMicrophone stops the capture and the tap's, so that nothing of this
  // page holds the device, and takes the track off the connection for good. A
  // capture or publish still under way ends as withdrawn.
  private letGoMicrophone(): void {
    const track = this.track;
    this.micTurn++;
    this.track = null;
    this.publication = null;
    this.lost = false;
    void this.untap();
    if (track !== null) {
      track.stop();
      // A publish LiveKit refused is not answered, and the SDK waits 10 s for
      // it: the next one does not.
      this.publishing = null;
      void unpublish(this.room, track);
    }
    for (const withdrawn of [...this.withdrawals]) withdrawn();
  }

  private ensureOpen(): void {
    if (this.closed) throw new ClosedError();
  }

  // ensureMicrophone also stops a step of a capture or publish begun before
  // the microphone was let go of.
  private ensureMicrophone(turn: number): void {
    this.ensureOpen();
    if (turn !== this.micTurn) throw new WithdrawnError();
  }

  // listen taps a clone of the microphone for the level meter and the voice
  // detection: the published track is muted while the gate is shut, and a
  // muted track carries silence.
  //
  // It listens with the audio context the client made in the Join gesture
  // (issue #1794), while that is open: iOS leaves a context made later
  // suspended, and a suspended one reads silence. A mic switch comes here too,
  // outside any gesture, and reuses it; it never makes one while there is one
  // to use. Without one (a watch only joined, a browser without) or with one
  // closed, it makes its own, as before. The meter is reported working only
  // once the context runs, and follows its state from then on: a context that
  // is not running when the tap is made is reported as no meter (silently, no
  // name) until it runs. A context interrupted (a call, the screen locked) is
  // resumed when the page is visible again.
  private listen(track: LocalAudioTrack): void {
    if (this.closed) return;
    // A tap left from an earlier capture is let go: one device open at a time.
    void this.untap();
    let clone: MediaStreamTrack | null = null;
    let context: AudioContext | null = null;
    const given = this.given !== null && this.given.state !== 'closed' ? this.given : null;
    try {
      clone = track.mediaStreamTrack.clone();
      // A clone copies the track's enabled flag, and the track was muted just
      // before this: the tap must hear the room whatever the published track does.
      clone.enabled = true;
      const ctx = given ?? new AudioContext();
      context = ctx;
      const analyser = ctx.createAnalyser();
      analyser.fftSize = levelWindow;
      const src = ctx.createMediaStreamSource(new MediaStream([clone]));
      src.connect(analyser);
      // The meter works exactly while the context runs: a suspended or
      // interrupted one (a call, the screen locked) reads nothing, or its last
      // buffer. A change reaches the client, and an open microphone's gate is
      // shut by the client when it hears the meter is gone.
      const resumeIfVisible = (): void => {
        if (ctx.state !== 'running' && ctx.state !== 'closed' && document.visibilityState === 'visible') void ctx.resume().catch(() => undefined);
      };
      const changed = (): void => {
        this.events?.onMeter(ctx.state === 'running');
        // Nothing else brings back a context an interruption suspended.
        if (ctx.state === 'suspended') resumeIfVisible();
      };
      ctx.addEventListener('statechange', changed);
      document.addEventListener('visibilitychange', resumeIfVisible);
      this.tap = {
        context: ctx,
        analyser,
        clone,
        owned: given === null,
        stop: () => {
          ctx.removeEventListener('statechange', changed);
          document.removeEventListener('visibilitychange', resumeIfVisible);
          // The nodes of a context that stays are let go; a context closed
          // goes with its own. A node already gone is not news.
          try {
            src.disconnect();
            analyser.disconnect();
          } catch {
            // nothing to disconnect
          }
        },
      };
    } catch (err: unknown) {
      // The tap only feeds the level meter and the open microphone's voice
      // detection (a browser may refuse the audio context, or run out of
      // them). The connection and the published track are good without it:
      // what was made is let go, and the client is told there is no meter. A
      // context that was given is the client's to close.
      clone?.stop();
      if (given === null) void context?.close().catch(() => undefined);
      // Said by the error's name alone.
      const name = typeof err === 'object' && err !== null && 'name' in err && typeof err.name === 'string' ? err.name : undefined;
      this.events?.onMeter(false, name);
      return;
    }
    if (context.state === 'running') {
      this.events?.onMeter(true);
      return;
    }
    // Not running yet (a context made here, or one the browser has not
    // started): reported as no meter, with no name (nothing for the
    // diagnostics), until it runs, so a context that never does is not taken
    // for a working meter. The resume or the statechange listener says true.
    const waiting = context;
    this.events?.onMeter(false);
    waiting.resume().then(
      () => {
        if (this.tap?.context === waiting) this.events?.onMeter(waiting.state === 'running');
      },
      () => {
        if (this.tap?.context === waiting) this.events?.onMeter(waiting.state === 'running');
      },
    );
  }

  // untap stops the tap's clone and, when the tap made its context, closes it.
  // A context the client gave stays open for the next tap.
  private async untap(): Promise<void> {
    const tap = this.tap;
    this.tap = null;
    if (tap === null) return;
    tap.clone.stop();
    tap.stop();
    if (tap.owned) await tap.context.close().catch(() => undefined);
  }

  async setSending(on: boolean): Promise<void> {
    this.wantSending = on;
    const pub = this.publication;
    if (pub === null) return;
    if (on) await pub.unmute();
    else await pub.mute();
  }

  // Called from the tap, with nothing awaited before the SDK's own call: the
  // browser counts only a call made inside the gesture.
  startAudio(): Promise<void> {
    const started = this.room.startAudio();
    // The SDK unmutes every attached element, synchronously, before its first
    // await: deafen, and the mute of someone at 0, are put back at once.
    this.keepMuted();
    return started;
  }

  // The room's canPlaybackAudio goes true as soon as any one element plays,
  // while an element the browser refused earlier stays paused: that voice is
  // silent and the tap that would start it is gone. Playback is allowed only
  // when the room says so and no voice element is paused (#1793).
  private playbackAllowed(): boolean {
    if (!this.room.canPlaybackAudio) return false;
    for (const { el } of this.elements.values()) if (el.paused) return false;
    return true;
  }

  private readonly reportPlayback = (): void => {
    if (this.closed) return;
    this.events?.onPlayback(this.playbackAllowed());
  };

  // A voice element is muted exactly when the person is deafened or has turned
  // that voice to 0.
  private silent(principal: number | null): boolean {
    return this.deafened || this.volumeOf(principal) === 0;
  }

  private keepMuted(): void {
    for (const { el, principal } of this.elements.values()) el.muted = this.silent(principal);
  }

  setDeafened(on: boolean): void {
    this.deafened = on;
    this.keepMuted();
  }

  // setVolume sets how loud this page plays one person's microphone, 0 to
  // 1: now, and on every element attached for them later.
  setVolume(principal: number, volume: number): void {
    if (volume >= 1) this.volumes.delete(principal);
    else this.volumes.set(principal, volume);
    for (const entry of this.elements.values()) {
      if (entry.principal === principal) entry.el.volume = this.volumeOf(principal);
    }
    this.keepMuted();
  }

  private volumeOf(principal: number | null): number {
    return principal === null ? 1 : (this.volumes.get(principal) ?? 1);
  }

  level(): number {
    const tap = this.tap;
    // A context that does not run (suspended, interrupted) may hold the last
    // buffer it had; if that was speech the open microphone's gate would stay
    // open on it (issue #1794).
    if (tap === null || tap.context.state !== 'running') return 0;
    tap.analyser.getByteTimeDomainData(this.buffer);
    let sum = 0;
    for (const v of this.buffer) {
      const x = (v - 128) / 128;
      sum += x * x;
    }
    // RMS, scaled so ordinary speech reads well above a quiet room.
    return Math.min(1, Math.sqrt(sum / this.buffer.length) * 4);
  }

  // ---- the speakers

  // switchOutput plays every voice, and a watched share's sound, on the
  // output given (RoomSpeakers).
  switchOutput(id: string): Promise<void> {
    return this.speakers.switchTo(id);
  }

  outputs(): Promise<readonly Output[]> {
    return listOutputs();
  }

  // ---- sharing

  async pickScreen(quality: ShareQuality = defaultShareQuality): Promise<Captured> {
    this.ensureOpen();
    this.shareQuality = quality;
    await this.stopScreen();
    this.ensureOpen();
    const epoch = this.leaveEpoch;
    this.autoResolved = null;
    this.cappedAs = null;
    const made = await this.room.localParticipant.createScreenTracks(captureOptions(quality, !this.companion));
    // The companion has no sound to share on Linux: whatever the portal gave
    // beyond the picture is stopped and never held or published.
    const tracks = this.companion ? made.filter((t) => t.source === Track.Source.ScreenShare) : made;
    if (this.companion) for (const t of made) if (!tracks.includes(t)) t.stop();
    if (this.closed || epoch !== this.leaveEpoch) {
      for (const t of tracks) t.stop();
      throw new ClosedError();
    }
    // The size asked for is an ideal, which a browser may exceed: hold the
    // chosen cap on the capture before anything is published from it.
    const video = tracks.find((t): t is LocalVideoTrack => t.source === Track.Source.ScreenShare);
    if (video !== undefined) {
      try {
        // The choice as it is now: one changed while the picker was open is the
        // one the capture is settled and capped to. Auto is read from the
        // capture as it came only if it was asked for at Auto's size.
        await this.constrainShare(video, await this.settleShare(video, this.shareQuality, quality.resolution === 'auto'));
        this.ensureOpen();
        if (epoch !== this.leaveEpoch) throw new ClosedError();
      } catch (err) {
        for (const t of tracks) t.stop();
        throw err;
      }
    }
    if (epoch !== this.leaveEpoch) {
      for (const t of tracks) t.stop();
      throw new ClosedError();
    }
    this.holdScreen(tracks);
    return { audio: tracks.some((t) => t.source === Track.Source.ScreenShareAudio) };
  }

  // settled is the quality as it applies to the capture held: Auto as it was
  // settled for it, anything else as it is; before a capture, the provisional
  // value (provisionalQuality).
  settled(quality: ShareQuality): SettledQuality {
    if (quality.resolution === 'auto' && this.autoResolved !== null) return { resolution: this.autoResolved, frameRate: autoFrameRate };
    return provisionalQuality(quality);
  }

  // settleShare decides what Auto comes to for a capture, once. A capture just
  // picked (fresh) is read as it came. One already capped by an earlier choice
  // has the cap lifted to Auto's ask first, so the size read is the screen's
  // and not a smaller one.
  private async settleShare(track: LocalVideoTrack, quality: ShareQuality, fresh = false, live = false): Promise<SettledQuality> {
    if (quality.resolution !== 'auto') {
      this.autoResolved = null;
      return this.settled(quality);
    }
    if (this.autoResolved === null) {
      if (!fresh) await this.constrainShare(track, quality, live);
      this.autoResolved = resolveAuto(track.mediaStreamTrack.getSettings());
    }
    return this.settled(quality);
  }

  setShareQuality(quality: ShareQuality): Promise<void> {
    this.shareQuality = quality;
    // setParameters must follow the sender's latest parameters. Queue changes
    // made quickly one after another, rather than letting an older one win.
    const change = this.shareQualityChange.then(() => this.applyShareQuality());
    this.shareQualityChange = change.catch(() => undefined);
    return change;
  }

  private async applyShareQuality(): Promise<void> {
    const track = this.screen.find((t): t is LocalVideoTrack => t.source === Track.Source.ScreenShare);
    if (track === undefined) return;
    const epoch = this.leaveEpoch;
    // A published capture's caps only rise (constrainShare). Whether it is
    // published is read at each constraint, as it may be published meanwhile.
    const settled = await this.settleShare(track, this.shareQuality, false, true);
    if (epoch !== this.leaveEpoch || !this.screen.includes(track)) return;
    await this.constrainShare(track, settled, true);
    this.ensureOpen();
    if (epoch !== this.leaveEpoch || !this.screen.includes(track)) return;
    await this.shapeSender(track, settled);
    // Followed only while the capture may be larger than the choice: its
    // size cap is above the ask, or it has none.
    const { width, height } = track.mediaStreamTrack.getConstraints();
    const ask = shareAsk(settled);
    const above = (constraint: ConstrainULong | undefined, target: number): boolean =>
      typeof constraint !== 'object' || typeof constraint.max !== 'number' || constraint.max > target;
    this.unwatchShareSize?.();
    this.unwatchShareSize = above(width, ask.width) || above(height, ask.height) ? this.watchShareSize(track) : null;
  }

  // constrainShare applies the chosen caps unless the current constraints
  // already have those exact maxima. Settings can reflect a static or smaller
  // source and do not tell us whether the capture is capped.
  //
  // With whenSent, a capture that is being sent at the moment of the call
  // (it has a sender) is only ever raised: each cap it holds becomes the larger
  // of that cap and the ask, a dimension it holds no cap on stays uncapped as
  // it is, and nothing is applied when no cap rises. Chromium meets
  // applyConstraints on a portal (PipeWire) capture by closing it and opening
  // a new portal session and stream, and frames stop meanwhile: going to 30
  // fps and back to 60 restarted the capture twice and a watcher decoded
  // nothing for 2.1 s (#2752). A lower choice is the sender's alone
  // (shapeSender: maxFramerate and scaleResolutionDownBy from the size
  // captured, fitted again if the capture grows: watchShareSize), so it costs
  // the watchers nothing; the capture keeps its higher cap until the share is
  // picked again. Not on Firefox (senderHoldsShape): there the capture is
  // capped to the choice as before.
  private async constrainShare(track: LocalVideoTrack, quality: ShareQuality, whenSent = false): Promise<void> {
    const capture = track.mediaStreamTrack;
    const ask = shareAsk(quality);
    capture.contentHint = quality.frameRate === 15 ? 'detail' : 'motion';
    const previous = capture.getConstraints();
    const held = (constraint: ConstrainULong | ConstrainDouble | undefined): number | undefined =>
      typeof constraint === 'object' && typeof constraint.max === 'number' ? constraint.max : undefined;
    if (whenSent && track.sender !== undefined && senderHoldsShape()) {
      const raise = (constraint: ConstrainULong | ConstrainDouble | undefined, target: number): ConstrainULong | ConstrainDouble | undefined => {
        const cap = held(constraint);
        return cap === undefined || cap >= target ? constraint : { max: target };
      };
      const next = { width: raise(previous.width, ask.width), height: raise(previous.height, ask.height), frameRate: raise(previous.frameRate, ask.frameRate) };
      if (next.width !== previous.width || next.height !== previous.height || next.frameRate !== previous.frameRate) {
        // The constraints held are kept whole; only the raised caps change.
        const constraints: MediaTrackConstraints = { ...previous };
        if (next.width !== undefined) constraints.width = next.width;
        if (next.height !== undefined) constraints.height = next.height;
        if (next.frameRate !== undefined) constraints.frameRate = next.frameRate;
        await capture.applyConstraints(constraints);
      }
    } else {
      const matches = (constraint: ConstrainULong | ConstrainDouble | undefined, target: number): boolean => held(constraint) === target;
      if (!matches(previous.width, ask.width) || !matches(previous.height, ask.height) || !matches(previous.frameRate, ask.frameRate)) {
        await capture.applyConstraints({ width: { max: ask.width }, height: { max: ask.height }, frameRate: { max: ask.frameRate } });
      }
    }
    this.cappedAs = `${quality.resolution}/${String(quality.frameRate)}`;
  }

  // shapeSender sets the published encodings by position: the highest carries
  // the chosen top layer against the size actually captured, and those below
  // it the lower layers, smallest first (senderLayers). LiveKit names
  // encodings by how many there are (q; q,h; q,h,f) and fixes that number at
  // publish time, so the names say nothing about which layer one carries. The
  // bottom one is always the preview layer, whatever the capture has become
  // since, and no layer is above the top.
  private async shapeSender(track: LocalVideoTrack, quality: ShareQuality): Promise<void> {
    const settings = track.mediaStreamTrack.getSettings();
    track.publishOptions = videoPublishOptions(settings, quality);
    const sender = track.sender;
    if (sender === undefined) return;
    const { top } = shareEncodings(settings, quality);
    // A hint only: a browser that refuses it must not cost the encodings below.
    await track.setDegradationPreference(shareDegradationPreference(quality)).catch(() => undefined);
    const parameters = sender.getParameters();
    const layers = senderLayers(top, parameters.encodings.length);
    // Smallest first: the order LiveKit builds them in.
    parameters.encodings = parameters.encodings.map((encoding, index) => {
      const layer = layers[index] ?? top;
      const scale = known(settings.width) ? Math.max(1, settings.width / layer.width) : 1;
      return { ...encoding, maxBitrate: layer.maxBitrate, maxFramerate: layer.maxFramerate, scaleResolutionDownBy: scale };
    });
    await sender.setParameters(parameters);
    this.shapedSize = `${String(settings.width)}x${String(settings.height)}`;
  }

  // watchShareSize fits the sender again when the held capture's size changes
  // after it was shaped: a window shared live at a lower choice than its cap
  // that grows must not be sent above the choice (#2752). Settings carry no
  // change event, so they are read every shareSizeEvery, only while a live
  // choice is below the capture's cap (applyShareQuality) and the capture is
  // held. Returns the stop.
  private watchShareSize(track: LocalVideoTrack): () => void {
    const timer = setInterval(() => {
      if (!this.screen.includes(track) || track.mediaStreamTrack.readyState === 'ended') {
        clearInterval(timer);
        return;
      }
      if (track.sender === undefined || this.shapedSize === null) return;
      const { width, height } = track.mediaStreamTrack.getSettings();
      if (`${String(width)}x${String(height)}` === this.shapedSize) return;
      // Queued behind any quality change, so setParameters follows the latest.
      this.shareQualityChange = this.shareQualityChange.then(async () => {
        if (this.closed || !this.screen.includes(track)) return;
        await this.shapeSender(track, this.settled(this.shareQuality));
      }).catch(() => undefined);
    }, shareSizeEvery);
    return () => { clearInterval(timer); };
  }

  // Track-scoped reports keep each participant's mic and each screen separate.
  // The companion subscribes to screens only; its call audio lives in the helper.
  diagnosticsSources(): DiagnosticsSource[] {
    if (this.closed) return [];
    const sources: DiagnosticsSource[] = [];
    for (const { principal, track } of this.elements.values()) {
      if (principal !== null) sources.push({ kind: 'audio', principal, track });
    }
    const screen = this.screen.find((track) => track.source === Track.Source.ScreenShare);
    if (screen !== undefined) sources.push({ kind: 'sent', track: screen });
    for (const principal of this.watching) {
      const track = this.remoteShares.get(principal)?.video;
      if (track != null) sources.push({ kind: 'received', principal, track, video: this.streamSinks.get(principal)?.video });
    }
    return sources;
  }

  async readShareStats(direction: ShareDirection, principal?: number): Promise<ShareSample | null> {
    const track = direction === 'sent' ? this.screen.find((t) => t.source === Track.Source.ScreenShare) : principal === undefined ? null : (this.remoteShares.get(principal)?.video ?? null);
    const report = await track?.getRTCStatsReport();
    if (report === undefined) return null;
    const stats: ShareStats[] = [];
    report.forEach((stat) => {
      stats.push(stat as ShareStats);
    });
    const settings = direction === 'sent' ? track?.mediaStreamTrack.getSettings() : undefined;
    const captured = settings === undefined ? undefined : { width: settings.width, height: settings.height, fps: settings.frameRate };
    return shareSample(stats, direction, track?.sid, captured);
  }

  // letGoShareSelf takes the current capture off the sharer's preview, so no
  // last frame stays on it once the share is stopped, kept or replaced.
  private letGoShareSelf(): void {
    if (this.shareSelfView !== null) this.shareSelfView.srcObject = null;
  }

  // showShareSelf plays the raw capture into the preview. It never goes through
  // the SDK's attach() on the screen track: that registers the SDK's visibility
  // handler, which on a phone restarts a muted or ended track with the camera
  // (a camera request), swapping it into the share.
  private showShareSelf(track: LocalTrack): void {
    if (this.shareSelfView !== null) this.shareSelfView.srcObject = new MediaStream([track.mediaStreamTrack]);
  }

  // shareSurface is what the capture is of, as the browser reports it: a
  // whole screen, a window or a tab; null when it is not known.
  shareSurface(): ShareSurface | null {
    const track = this.screen.find((t) => t.source === Track.Source.ScreenShare);
    const surface = track?.mediaStreamTrack.getSettings().displaySurface;
    return surface === 'monitor' || surface === 'window' || surface === 'browser' ? surface : null;
  }

  // attachShareSelf plays this page's own screen picture, muted, into the
  // sharer's preview (#2197), and into none with null. Called before or after
  // the share starts: the capture is attached when there is one.
  attachShareSelf(el: HTMLVideoElement | null): void {
    this.letGoShareSelf();
    this.shareSelfView = el;
    if (el === null) return;
    const track = this.screen.find((t) => t.source === Track.Source.ScreenShare);
    if (track !== undefined) this.showShareSelf(track);
  }

  // holdScreen makes a capture this connection's share, picked here or kept
  // from an earlier connection.
  private holdScreen(tracks: LocalTrack[]): void {
    this.unwatchScreen?.();
    this.unwatchScreen = null;
    this.letGoShareSelf();
    this.screen = tracks;
    this.captureEnded = false;
    const video = tracks.find((t) => t.source === Track.Source.ScreenShare);
    if (video === undefined) return;
    this.showShareSelf(video);
    this.shapedSize = null;
    const unwatchCapture = watchScreenCapture(video.mediaStreamTrack, (stalled) => {
      this.events?.onScreenStalled?.(stalled);
    });
    this.unwatchScreen = () => {
      unwatchCapture();
      this.unwatchShareSize?.();
      this.unwatchShareSize = null;
    };
    video.mediaStreamTrack.addEventListener('ended', () => {
      // Kept for another connection since: not this one's to report.
      if (!this.screen.includes(video)) return;
      this.unwatchScreen?.();
      this.unwatchScreen = null;
      // A track stopped by script fires no ended event: this is the browser.
      this.captureEnded = true;
      if (!this.stoppingScreen && !this.closed) this.events?.onScreenEnded('browser');
    });
  }

  keepScreen(): KeptScreen | null {
    this.unwatchScreen?.();
    this.unwatchScreen = null;
    this.letGoShareSelf();
    const tracks = this.screen;
    this.screen = [];
    this.wakeGrant();
    if (tracks.length === 0) return null;
    // Blanked at once: a publish still under way here completes before it
    // can be taken down, and sends only black frames and silence meanwhile.
    for (const track of tracks) track.mediaStreamTrack.enabled = false;
    // Unpublished, if the room still has them, without being stopped: a
    // connection closed with them published would stop them. This is not
    // the server withdrawing the share, so it is not reported. In a full
    // reconnect the SDK takes them down itself: one taken down here in the
    // middle of that makes it fail, and not wait for the microphone either.
    if (this.room.state !== ConnectionState.Reconnecting) {
      this.stoppingScreen = true;
      try {
        for (const track of tracks) void this.room.localParticipant.unpublishTrack(track, false).catch(() => undefined);
      } finally {
        this.stoppingScreen = false;
      }
    }
    const resolved = this.autoResolved;
    this.autoResolved = null;
    this.keptScreen = tracks;
    return new Kept(tracks, resolved, () => {
      if (this.keptScreen === tracks) this.keptScreen = [];
      for (const track of tracks) void unpublish(this.room, track);
    });
  }

  adoptScreen(kept: KeptScreen): void {
    this.ensureOpen();
    if (!(kept instanceof Kept)) throw new Error('voice: not a capture this page kept');
    this.keptScreen = [];
    // Sent again as captured, from this connection's publish on.
    for (const track of kept.tracks) track.mediaStreamTrack.enabled = true;
    this.autoResolved = kept.resolved;
    this.cappedAs = null;
    this.holdScreen([...kept.tracks]);
  }

  async publishScreen(): Promise<void> {
    this.ensureOpen();
    // One bound for the whole share, on the monotonic clock: a grant comes
    // for every source at once, and a clock set back must not stretch it.
    const deadline = performance.now() + grantWait;
    for (const track of this.screen) {
      // Read at each publish, so a capture adopted from an earlier connection
      // is published at the size it has now.
      const settings = track.mediaStreamTrack.getSettings();
      // The companion publishes the picture alone, whatever was captured.
      if (this.companion && track.source !== Track.Source.ScreenShare) continue;
      // The picture is settled and capped to the choice as it is now before it
      // is published: it may have changed while the share was being claimed or
      // resumed, when nothing held a capture to apply it to (issue #1659).
      let options: TrackPublishOptions;
      if (track.source === Track.Source.ScreenShareAudio) {
        options = audioPublishOptions((settings.channelCount ?? 1) >= 2);
      } else {
        const video = track as LocalVideoTrack;
        const quality = await this.settleShare(video, this.shareQuality).catch(() => this.settled(this.shareQuality));
        this.ensureOpen();
        if (this.cappedAs !== `${quality.resolution}/${String(quality.frameRate)}`) await this.constrainShare(video, quality).catch(() => undefined);
        options = videoPublishOptions(video.mediaStreamTrack.getSettings(), quality);
      }
      await this.publishGranted(track, options, deadline);
      this.ensureOpen();
      // LiveKit builds the top layer from the real capture size: hold the cap
      // on it. A refusal leaves the share as published.
      if (track.source === Track.Source.ScreenShare) await this.shapeSender(track as LocalVideoTrack, this.settled(this.shareQuality)).catch(() => undefined);
    }
  }

  // publishGranted publishes a share's track once this connection may
  // (issue #525). conchd answers a claim once LiveKit has granted the share's
  // sources, but LiveKit tells this connection on its own socket, which the
  // page can read after conchd's answer. The SDK refuses at once (403) a
  // source that the permission it was last told does not name, so a refusal
  // waits for this connection's permission to change and tries again, until
  // the share's deadline (grantWait). This is the SDK's own check, made
  // early: LiveKit checks every publish against the grant whatever the page
  // does.
  private async publishGranted(track: LocalTrack, options: TrackPublishOptions, deadline: number, held: () => boolean = () => this.screen.includes(track)): Promise<LocalTrackPublication> {
    for (;;) {
      // Stopped or kept for another connection while an earlier track was
      // published: not to publish here.
      if (!held()) throw new TakenError();
      // Listened for before publishing: the grant may come while the SDK is
      // getting there.
      const changed = new Promise<void>((resolve) => {
        this.grantWaiters.push(resolve);
      });
      let publication: LocalTrackPublication;
      try {
        publication = await this.room.localParticipant.publishTrack(track, options);
      } catch (err) {
        if (!(err instanceof PublishTrackError) || err.status !== 403) throw err;
        const left = deadline - performance.now();
        if (left <= 0 || !(await within(changed, left))) throw err;
        this.ensureOpen();
        // Stopped or kept for another connection meanwhile: not to publish.
        if (!held()) throw err;
        continue;
      }
      // Taken while the publish was on its way: taken down here. The
      // unpublish that took it does so too if the SDK had the publish as
      // pending by then, but finds nothing if it came before (the SDK
      // registers a publish only after waiting out a reconnect), and the
      // room conchd retired may live on for a while. A 403 publishes
      // nothing, so the retry above has nothing to take down.
      if (!held()) {
        await this.room.localParticipant.unpublishTrack(track, false).catch(() => undefined);
        throw new TakenError();
      }
      return publication;
    }
  }

  private wakeGrant(): void {
    const waiters = this.grantWaiters;
    this.grantWaiters = [];
    for (const wake of waiters) wake();
  }

  async stopScreen(): Promise<void> {
    this.leaveEpoch++;
    this.unwatchScreen?.();
    this.unwatchScreen = null;
    this.letGoShareSelf();
    const tracks = this.screen;
    this.screen = [];
    this.wakeGrant();
    if (tracks.length === 0) return;
    this.stoppingScreen = true;
    // The capture stops first, at once: the browser's sharing indicator goes
    // out even if the signalling connection hangs and the unpublish below
    // never answers.
    for (const track of tracks) track.stop();
    try {
      // The SDK lets go of each at once, and then waits for LiveKit's answer.
      // That can take as long as its own limits (15 s) from a LiveKit that is
      // away, and a Stop sharing or a Leave is not held up by it (issue #3857).
      const unpublished = Promise.all(tracks.map((track) => this.room.localParticipant.unpublishTrack(track, true).catch(() => undefined)));
      await within(unpublished.then(() => undefined), unpublishWait);
    } finally {
      this.stoppingScreen = false;
    }
  }

  // ---- watching

  // setCompanion makes this connection the desktop's screen companion
  // (issue #1581): before connecting, so that no voice is subscribed from the
  // first track. It cannot be undone on this room.
  setCompanion(on: boolean): void {
    this.companion = on;
  }

  setWatches(watched: ReadonlySet<number>, focused: number | null): void {
    this.watching = new Set(watched);
    this.focused = focused;
    this.subscribeAll();
  }

  // setPreviews sets which publishers' stream tiles show a live preview now
  // (issue #2556): each is subscribed to its picture alone, held to its
  // lowest layer, and let go when it leaves the set. No more than
  // maxPreviews are taken, the first in the order given.
  setPreviews(previewed: ReadonlySet<number>): void {
    this.previewing = new Set([...previewed].slice(0, maxPreviews));
    this.subscribeAll();
  }

  // attachPreview plays one previewed publisher's picture into its tile's
  // element, or into none. Only the picture: a preview has no sound, and its
  // element never raises the layer (ownPicture).
  attachPreview(principal: number, el: HTMLVideoElement | null): void {
    this.stopPreview(principal);
    if (el === null) {
      this.previewSinks.delete(principal);
      return;
    }
    this.previewSinks.set(principal, el);
    const video = this.remoteShares.get(principal)?.video;
    if (video != null) this.previewPlaying.set(principal, ownPicture(video, el, () => undefined));
  }

  private stopPreview(principal: number): void {
    this.previewPlaying.get(principal)?.();
    this.previewPlaying.delete(principal);
  }

  // attachStream plays one watched publisher into its tile: the sound
  // through the SDK, the picture as the page's own (ownPicture), which asks
  // for its layer from the tile's size (place).
  attachStream(principal: number, sink: ShareSink | null): void {
    const old = this.streamSinks.get(principal);
    const tracks = this.remoteShares.get(principal);
    if (old !== undefined) tracks?.audio?.detach(old.audio);
    this.stopWatched(principal);
    if (sink === null) this.streamSinks.delete(principal);
    else this.streamSinks.set(principal, sink);
    if (sink !== null) {
      if (tracks?.video != null) this.playWatched(principal, sink.video, tracks.video);
      tracks?.audio?.attach(sink.audio);
      if (tracks?.audio != null) this.speakers.settle(sink.audio);
    }
  }

  // wantsOf is what this page wants of a participant's tracks. A camera is
  // the person's own p<id>'s alone (principalOf); a share is keyed by its
  // publisher, the person or their companion (publisherOf); and own is the
  // person this page's connection stands for, whatever its identity
  // (personOf), so their stream is never watched here.
  private wantsOf(participant: Participant | undefined): Wants {
    const principal = participant === undefined ? null : principalOf(participant.identity);
    return { watching: this.watching, previewing: this.previewing, focused: this.focused, own: personOf(this.room.localParticipant.identity), viewing: this.viewing, shown: this.shown, claimed: principal !== null && this.claimed.has(principal), voice: !this.companion };
  }

  private subscribe(pub: RemoteTrackPublication, participant: RemoteParticipant | undefined): void {
    if (this.closed) return;
    const principal = participant === undefined ? null : isShare(pub.source) ? publisherOf(participant.identity) : principalOf(participant.identity);
    const wants = this.wantsOf(participant);
    let want = !this.refused.has(pub.trackSid) && wanted(pub.source, pub.kind, principal, wants);
    const screen = pub.source === Track.Source.ScreenShare && principal !== null;
    // A preview alone (the stream is not watched) is taken only from a
    // publication whose lowest layer is a preview layer (issue #2556): the
    // lowest layer of a share from a client without one is 720p at 2 Mbps,
    // which is no preview. Its tile is told, and keeps the still card. Every
    // share is judged, previewed or not, each time it is looked at: the
    // panel previews no publisher it was told has none, so a new share of
    // theirs is judged here, on its publication, and not on that word.
    const offered = offersPreview(layersOf(pub));
    if (screen && principal !== wants.own) this.previewOffer(principal, pub.trackSid, offered);
    if (want && screen && !wants.watching.has(principal) && !offered) want = false;
    // What was asked, not what has arrived: a subscription on its way is not
    // asked for again, nor one refused asked back.
    const fresh = want && !pub.isDesired;
    if (pub.isDesired !== want) pub.setSubscribed(want);
    // The focused stream asks for the size its tile is shown at: the top
    // layer on a full stage, less on a phone, never below the layer above the
    // preview layer. So does one that is full screen (#3658). Every other
    // watched stream is held to that layer where its publication has one
    // (720p), else to its lowest (voice-multi-share.md §8). A preview is held
    // to the lowest, the preview layer (place).
    if (want && screen) this.place(pub, principal, fresh);
  }

  // place asks for a share's layer (pictureAsk): a preview's; a watched
  // stream's held, or, focused, in picture-in-picture or full screen (#3658),
  // sized from where it is shown, never below its floor. Just subscribed, the
  // ask is sent with the subscription whatever the publication held before
  // (askAfresh).
  private place(pub: RemoteTrackPublication, principal: number, fresh = false): void {
    const el = this.streamSinks.get(principal)?.video;
    const pip = el !== undefined && document.pictureInPictureElement != null && document.pictureInPictureElement === el;
    const full = el !== undefined && inFullScreen(el);
    const role = !this.watching.has(principal) ? 'preview' : this.focused === principal || pip || full ? 'sized' : 'held';
    const ask = pictureAsk(role, layersOf(pub), shownSize(el));
    if (fresh) askAfresh(pub, ask);
    else askPicture(pub, ask);
  }

  // placeShare asks again for one watched publisher's picture, once what it
  // is shown at has changed (ownPicture).
  private placeShare(principal: number): void {
    if (this.closed) return;
    const track = this.remoteShares.get(principal)?.video;
    const pub = track == null ? undefined : this.publicationOf(track);
    if (pub !== undefined) this.place(pub, principal);
  }

  // previewOffer tells the client, once per change, whether a publisher's
  // share offers a preview layer, judged by its publication (sid): a
  // publisher's new share with one makes their preview available again.
  private previewOffer(principal: number, sid: string, offered: boolean): void {
    const without = this.noPreview.get(principal);
    if (offered) {
      if (without === undefined) return;
      this.noPreview.delete(principal);
    } else {
      if (without === sid) return;
      this.noPreview.set(principal, sid);
      if (without !== undefined) return;
    }
    this.events?.onPreviewUnavailable?.(principal, !offered);
  }

  private subscribeAll(): void {
    this.room.remoteParticipants.forEach((p: RemoteParticipant) => {
      p.trackPublications.forEach((pub) => {
        this.subscribe(pub, p);
      });
    });
  }

  // shared is a watched stream's track arriving: kept under its publisher,
  // played into that publisher's tile if it has one, and told.
  private shared(track: RemoteTrack, principal: number): void {
    const current = this.remoteShares.get(principal) ?? { video: null, audio: null };
    const video = track.source === Track.Source.ScreenShare;
    const before = video ? current.video : current.audio;
    if (before !== null && before !== track) {
      before.detach();
      if (video) releasePicture(before);
    }
    if (video) current.video = track;
    else current.audio = track;
    this.remoteShares.set(principal, current);
    // A preview's element takes the picture, never the sound.
    const preview = video ? this.previewSinks.get(principal) : undefined;
    if (preview !== undefined) {
      this.stopPreview(principal);
      this.previewPlaying.set(principal, ownPicture(track, preview, () => undefined));
    }
    const sink = this.streamSinks.get(principal);
    if (sink !== undefined) {
      if (video) this.playWatched(principal, sink.video, track);
      else {
        track.attach(sink.audio);
        this.speakers.settle(sink.audio);
      }
    }
    this.events?.onStreamTracks(principal, { video: current.video !== null, audio: current.audio !== null });
  }

  // playWatched plays a watched stream's picture into its tile, and asks for
  // its layer now and whenever where it is shown changes (issue #2556). Into
  // or out of picture-in-picture or full screen, every stream is placed
  // again: the one popped out or full screen is sized, the one back in its
  // tile held again.
  private playWatched(principal: number, el: HTMLVideoElement, track: RemoteTrack): void {
    this.stopWatched(principal);
    this.watchedPlaying.set(principal, ownPicture(track, el, () => {
      if (this.closed) return;
      this.subscribeAll();
    }));
    this.placeShare(principal);
  }

  private stopWatched(principal: number): void {
    this.watchedPlaying.get(principal)?.();
    this.watchedPlaying.delete(principal);
  }

  // publicationOf is the remote publication a track arrived on.
  private publicationOf(track: RemoteTrack): RemoteTrackPublication | undefined {
    for (const participant of this.room.remoteParticipants.values()) {
      for (const pub of participant.trackPublications.values()) if (pub.track === track) return pub;
    }
    return undefined;
  }

  private unshared(track: RemoteTrack, principal: number): void {
    if (track.source === Track.Source.ScreenShare && this.remoteShares.get(principal)?.video === track) {
      this.stopWatched(principal);
      this.stopPreview(principal);
    }
    if (track.source === Track.Source.ScreenShare) releasePicture(track);
    track.detach();
    const current = this.remoteShares.get(principal);
    if (current === undefined) return;
    if (track === current.video) current.video = null;
    if (track === current.audio) current.audio = null;
    if (current.video === null && current.audio === null) this.remoteShares.delete(principal);
    this.events?.onStreamTracks(principal, { video: current.video !== null, audio: current.audio !== null });
  }

  // ---- the camera

  async captureCamera(choice: string | null, profile: CameraProfile = 'desktop'): Promise<void> {
    this.ensureOpen();
    // One capture at a time: one held is stopped first.
    await this.stopCamera();
    this.ensureOpen();
    const turn = ++this.cameraTurn;
    const track = await captureCameraTrack(choice, profile);
    if (this.closed) {
      track.stop();
      throw new ClosedError();
    }
    // A newer capture, a stop or a kept capture came while the browser was
    // asked: this one is not the camera.
    if (turn !== this.cameraTurn || this.camera !== null) {
      track.stop();
      throw new TakenError();
    }
    this.holdCamera(track);
  }

  // holdCamera makes a capture this connection's camera, captured here or
  // kept from an earlier connection.
  private holdCamera(track: LocalVideoTrack): void {
    // Never two captures: one held is stopped before another takes its place.
    const before = this.camera;
    if (before !== null && before !== track) {
      before.stop();
      if (this.selfView !== null) before.detach(this.selfView);
    }
    this.camera = track;
    this.cameraPub = null;
    // The track's own event, not its MediaStreamTrack's: a switch of camera
    // replaces the MediaStreamTrack, and the SDK moves its listener to each.
    this.forgetEnded();
    const ended = () => {
      // Kept for another connection since, or stopped by this adapter (a
      // track stopped by script fires no ended event): not this one's.
      if (this.camera !== track || this.stoppingCamera || this.closed) return;
      this.events?.onCameraEnded('device');
    };
    track.on(TrackEvent.Ended, ended);
    this.forgetEnded = () => {
      track.off(TrackEvent.Ended, ended);
      this.forgetEnded = () => undefined;
    };
    if (this.selfView !== null) track.attach(this.selfView);
    this.events?.onCameraChanged();
  }

  // sourceGranted reports whether LiveKit's last word on this connection's
  // permission lets it publish a source, by LiveKit's number for it: an empty
  // list of sources is every source.
  private sourceGranted(source: number): boolean {
    const p = this.room.localParticipant.permissions;
    if (p === undefined || !p.canPublish) return false;
    const sources: readonly number[] = p.canPublishSources;
    return sources.length === 0 || sources.includes(source);
  }

  async awaitCameraGrant(): Promise<void> {
    this.ensureOpen();
    const track = this.camera;
    const deadline = performance.now() + grantWait;
    for (;;) {
      if (track === null || this.camera !== track) throw new TakenError();
      if (this.sourceGranted(protoCamera)) return;
      const changed = new Promise<void>((resolve) => {
        this.grantWaiters.push(resolve);
      });
      const left = deadline - performance.now();
      if (left <= 0 || !(await within(changed, left))) throw new Error('voice: the camera was not granted in time');
      this.ensureOpen();
    }
  }

  async publishCamera(): Promise<void> {
    this.ensureOpen();
    const track = this.camera;
    if (track === null) throw new TakenError();
    track.mediaStreamTrack.enabled = true;
    // One the SDK published again itself is not published twice: it answers
    // with the publication it has.
    const publication = await this.publishGranted(track, cameraPublishOptions(captureProfiles.get(track)), performance.now() + grantWait, () => this.camera === track);
    this.ensureOpen();
    this.cameraPub = publication;
    this.events?.onCameraChanged();
  }

  // switchCamera moves the capture to another camera, exactly, keeping its
  // publication. On the latest switch's failure the capture is stopped, but
  // its wrapper and publication stay held: the caller must switch it again or
  // call stopCamera.
  //
  // Switches run one after another, and only the last one asked for runs: one
  // overtaken while it waited does nothing, so an earlier switch's failure
  // can never stop a capture a later one made.
  async switchCamera(choice: string): Promise<void> {
    this.ensureOpen();
    const turn = ++this.switchTurn;
    const before = this.switching;
    let finished: () => void = () => undefined;
    this.switching = new Promise<void>((resolve) => {
      finished = resolve;
    });
    try {
      await before;
      if (turn !== this.switchTurn) return;
      this.ensureOpen();
      const track = this.camera;
      if (track === null) return;
      // The capture this switch moves: a stop, a keep or a new capture since
      // moves cameraTurn on, and the switch then answers for nothing held.
      const owned = this.cameraTurn;
      const ours = () => owned === this.cameraTurn && this.camera === track;
      // What the switch leaves behind once the track is not this
      // connection's: stopped, unless it was kept for the next connection,
      // which holds it now.
      const letGo = () => {
        if (!this.keptTracks.has(track)) track.stop();
      };
      try {
        await track.restartTrack(cameraOptions(choice, captureProfiles.get(track)));
      } catch (err) {
        // Only the last switch asked for, on the capture this connection
        // still holds, may stop it: one overtaken while the browser was
        // asked leaves it to the later one.
        if (ours()) {
          // Keep the stopped wrapper for a newer choice to restart while the
          // camera is starting; its caller stops and releases if none is left.
          if (turn === this.switchTurn) track.stop();
        } else if (this.camera !== track) letGo();
        throw err;
      }
      if (this.closed || !ours()) {
        if (this.camera !== track) letGo();
        throw new ClosedError();
      }
      this.events?.onCameraChanged();
    } finally {
      finished();
    }
  }

  async stopCamera(): Promise<void> {
    // A capture still being asked for is not to be held once it comes.
    this.cameraTurn++;
    const track = this.camera;
    this.camera = null;
    this.cameraPub = null;
    this.wakeGrant();
    this.forgetEnded();
    if (track === null) return;
    this.stoppingCamera = true;
    // The capture stops first, at once: the device light goes off even if
    // the signalling connection hangs and the unpublish never answers.
    track.stop();
    if (this.selfView !== null) track.detach(this.selfView);
    this.events?.onCameraChanged();
    try {
      await this.room.localParticipant.unpublishTrack(track, true).catch(() => undefined);
    } finally {
      this.stoppingCamera = false;
    }
  }

  keepCamera(): KeptCamera | null {
    this.cameraTurn++;
    const track = this.camera;
    this.camera = null;
    this.cameraPub = null;
    this.wakeGrant();
    this.forgetEnded();
    if (track === null) return null;
    this.keptTracks.add(track);
    this.keptCamera = track;
    // Blanked at once: black frames until a connection publishes it again.
    track.mediaStreamTrack.enabled = false;
    if (this.selfView !== null) track.detach(this.selfView);
    this.stoppingCamera = true;
    try {
      void this.room.localParticipant.unpublishTrack(track, false).catch(() => undefined);
    } finally {
      this.stoppingCamera = false;
    }
    this.events?.onCameraChanged();
    return new KeptCam(track, () => {
      if (this.keptCamera === track) this.keptCamera = null;
      void unpublish(this.room, track);
    });
  }

  adoptCamera(kept: KeptCamera): void {
    this.ensureOpen();
    this.cameraTurn++;
    if (!(kept instanceof KeptCam)) throw new Error('voice: not a camera this page kept');
    kept.forget();
    // Blanked until publishCamera: after a full reconnect it is published
    // here already, and it may first move to another camera.
    this.keptCamera = null;
    this.holdCamera(kept.track);
  }

  // cameraTrack says what this page's own camera is, from the local track
  // alone: none, captured and not published, or published.
  cameraTrack(): CameraTrack {
    const track = this.camera;
    if (track === null || track.mediaStreamTrack.readyState !== 'live') return 'none';
    return this.cameraPub === null ? 'captured' : 'published';
  }

  cameraInUse(): string | null {
    const track = this.camera;
    if (track === null || track.mediaStreamTrack.readyState !== 'live') return null;
    return track.mediaStreamTrack.getSettings().deviceId ?? null;
  }

  cameras(): Promise<readonly Camera[] | null> {
    return listCameras();
  }

  attachSelf(el: HTMLVideoElement | null): void {
    const old = this.selfView;
    if (old !== null) this.camera?.detach(old);
    this.selfView = el;
    if (el !== null) this.camera?.attach(el);
  }

  // setViewing subscribes the cameras of the people who hold a claim while
  // the call view is shown, and lets every camera go, explicitly, when it
  // closes.
  setViewing(on: boolean): void {
    this.viewing = on;
    this.subscribeAll();
  }

  // setShown is whether the video is shown here now: false in the phone
  // layout outside the Voice view, where every camera is let go, explicitly,
  // and none is received. The person's own choice (setViewing) is kept, so
  // that the cameras come back with the Voice view and need no tap (O8).
  setShown(on: boolean): void {
    this.shown = on;
    this.subscribeAll();
  }

  // setCameras is who presence shows holding a camera claim: a camera from
  // anyone else is not subscribed, and one subscribed is let go.
  setCameras(claimed: ReadonlySet<number>): void {
    this.claimed = new Set(claimed);
    this.subscribeAll();
  }

  attachCamera(principal: number, el: HTMLVideoElement | null): void {
    this.unsizeCamera(principal);
    const old = this.cameraViews.get(principal);
    const track = this.remoteCameras.get(principal);
    if (old !== undefined) track?.detach(old);
    if (el === null) this.cameraViews.delete(principal);
    else {
      this.cameraViews.set(principal, el);
      if (track !== undefined) this.playCamera(principal, track, el);
    }
  }

  private cameraArrived(track: RemoteTrack, participant: RemoteParticipant): void {
    const principal = principalOf(participant.identity);
    if (principal === null) return;
    const before = this.remoteCameras.get(principal);
    if (before !== undefined && before !== track) {
      this.unsizeCamera(principal);
      before.detach();
    }
    this.remoteCameras.set(principal, track);
    const el = this.cameraViews.get(principal);
    if (el !== undefined) this.playCamera(principal, track, el);
    this.events?.onCameraTracks([...this.remoteCameras.keys()]);
  }

  private cameraGone(track: RemoteTrack): void {
    track.detach();
    for (const [principal, t] of this.remoteCameras) {
      if (t !== track) continue;
      this.unsizeCamera(principal);
      this.remoteCameras.delete(principal);
    }
    this.events?.onCameraTracks([...this.remoteCameras.keys()]);
  }

  // playCamera plays a camera into its tile, its PiP window's size given to
  // adaptive stream (issue #1954). A camera's layer is
  // never capped (hold is a share's), so nothing is asked again on enter or
  // leave: adaptive stream follows the size given.
  private playCamera(principal: number, track: RemoteTrack, el: HTMLVideoElement): void {
    track.attach(el);
    this.unsizeCamera(principal);
    this.cameraPipSizes.set(principal, sizePictureInPicture(el, track, () => undefined));
  }

  private unsizeCamera(principal: number): void {
    this.cameraPipSizes.get(principal)?.();
    this.cameraPipSizes.delete(principal);
  }

  async close(): Promise<void> {
    if (this.closed) return;
    this.closed = true;
    this.leaveEpoch++;
    this.wantSending = false;
    // A share's or a camera's publish waiting for a grant stops waiting.
    this.wakeGrant();
    for (const { el, held } of this.elements.values()) {
      el.removeEventListener('volumechange', held);
      // livekit keeps a detached element for its next attach: nothing of
      // this closed room may stay on it.
      el.removeEventListener('playing', this.reportPlayback);
      el.removeEventListener('pause', this.reportPlayback);
      el.remove();
    }
    this.elements.clear();
    for (const principal of [...this.streamSinks.keys()]) this.attachStream(principal, null);
    for (const principal of [...this.previewSinks.keys()]) this.attachPreview(principal, null);
    for (const tracks of this.remoteShares.values()) {
      tracks.video?.detach();
      if (tracks.video != null) releasePicture(tracks.video);
      tracks.audio?.detach();
    }
    this.remoteShares.clear();
    for (const principal of [...this.cameraPipSizes.keys()]) this.unsizeCamera(principal);
    for (const t of this.remoteCameras.values()) t.detach();
    this.remoteCameras.clear();
    this.cameraViews.clear();
    // The camera stops with the connection, unless it was kept for the next.
    const camera = this.camera;
    this.camera = null;
    this.cameraPub = null;
    camera?.stop();
    // Leaving stops what is published, and the SDK may have published the kept
    // one again: taken off first, it goes on capturing.
    const kept = this.keptCamera;
    this.keptCamera = null;
    if (kept !== null) void this.room.localParticipant.unpublishTrack(kept, false).catch(() => undefined);
    for (const track of this.keptScreen) void this.room.localParticipant.unpublishTrack(track, false).catch(() => undefined);
    this.keptScreen = [];
    this.selfView = null;
    const untapped = this.untap();
    const track = this.track;
    this.track = null;
    this.publication = null;
    // disconnect(true) stops published tracks; these may not have been
    // published yet.
    track?.stop();
    this.unwatchScreen?.();
    this.unwatchScreen = null;
    this.letGoShareSelf();
    this.shareSelfView = null;
    for (const t of this.screen) t.stop();
    this.screen = [];
    // The leave starts at once, not after the untap (issue #1764): closing the
    // AudioContext can take long under load, and a page closed meanwhile never
    // sent its leave, so LiveKit listed the person until it timed the dead
    // connection out. The two run side by side; a failed untap was never
    // thrown (untap swallows it), and a failed disconnect still is.
    const disconnected = disconnectForGood(this.room);
    try {
      const [, left] = await Promise.allSettled([untapped, disconnected]);
      if (left.status === 'rejected') throw left.reason;
    } finally {
      redactor.release(this);
    }
  }
}

// canChooseOutput is whether this browser lets a page choose the output it
// plays on (issue #660): not Safari.
export function canChooseOutput(): boolean {
  return supportsAudioOutputSelection();
}

export function newLiveKitRoom(): Room {
  return new LiveKitAdapter();
}
