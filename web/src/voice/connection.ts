// The voice client: asks conchd for a session before every connection attempt,
// joins the room, owns the transmit gate and the report queue, and follows the
// disconnect table of conch-voice.md section 5. It knows the SDK only through
// the Room interface below (sdk.ts is the one file that imports it), so the
// tests drive it with a stub.
//
// The join token is passed to Room.connect and dropped. It is never stored,
// logged or put in the DOM.
//
// A press opens the track at once and reports `started` in parallel (issue
// #970; before it, #495 held the track until conchd had answered, and a round
// trip of speech was lost at the start of every press). A release mutes the
// track before it reports `stopped`. If the report is late, conchd's poller
// may see the microphone first and record an unreported transmission, closed
// `reason=reported` once the report arrives (or `reason=muted`, if the release
// comes first): truthful, and rare (conch-voice.md section 6, "Client side"). Audio never depends on conchd being reachable.
//
// What the page says of a transmission is what is sent (issue #965): it says
// transmitting once the track is unmuted, not when the key goes down, and
// stops saying it when the gate shuts, as the track is muted. Between the two
// the gate is open (talking) while the press waits for its answer: nothing is
// sent yet, and the page says it is waiting. The release delay (the gate's
// tail) is the person's to set, and the open microphone's level is read
// every 10 ms, so that an onset opens the gate sooner.
//
// It also holds the screen share (issue #444): the sharer's state machine
// (share.ts), which of the others' streams this page watches and which one is
// focused (voice-multi-share.md §7.1, #1509), and the elements each watched
// stream plays into.
//
// When the room is renewed (rotated, issue #516) every page reconnects to the
// new one, and a share in progress is resumed by its sharer (share.ts). A page
// watching it keeps watching: the share went with the room, so it waits a
// while for the same person's share to come back instead of letting go.
//
// The microphone is the person's choice (issue #658), handed to every new
// room before it connects. It is kept by device id and by name: a browser
// may give a device a new id on a reload (Chromium does while the site's
// permission is not kept), and a choice whose id is no longer listed is the
// one device listed under its name, if exactly one is. A switch shuts and
// blocks the gate while the device changes, so a press held across it ends
// and nothing is sent until a new press. A microphone lost (its capture
// ended, or the device chosen is no longer listed) is missing: the gate stays
// blocked, and nothing is captured, on this connection or the next, until
// the person chooses one.
//
// The browser's voice processing (echo cancellation, noise suppression and
// automatic gain) is one switch per microphone (issue #659), on unless the
// person turned it off for that device, System default being a device of its
// own. A change in voice captures the same device again, through the same
// switch: the browser ignores a change of the filters on a live capture.
//
// The speakers are the person's choice too (issue #660), where the browser
// lets a page choose: the system default, or an output the browser lists,
// handed to every new room before it connects, so that no voice plays
// elsewhere first. Like the microphone, the choice is kept by id and by
// name. One the browser refuses, or no longer lists, is let go for the
// system default, and the page says so; one the SDK moved away from, its
// output gone, is the output it moved to.
//
// Each other person has a volume of their own here (issue #661), a mute being
// 0. What it is, and that it is saved, is volumes.ts's (issue #3575); this
// client is told the volumes, and hands them to every new room before it
// connects, so that they hold through a reconnect, a renewed room, and a Leave
// and a Join. A join waits for the saved ones first (volumesReady). Nobody
// else hears a difference.
//
// And the camera (ADR-015): the person's own (camera.ts), the camera chosen,
// kept by id and by name and re-matched by name only to exactly one camera
// (N7), and the call view, which receives the cameras of the room only while
// it is shown. Whether the page captures or sends video is read from the
// local track alone (S5). The microphone and the camera are independent:
// mute, deafen and the share leave the camera as it is.
//
// On the Linux desktop the person's own voice is the helper's, and this client
// is the screen companion (issue #1581, linux-desktop.md §6.4): a second
// participant, p<id>.screen, connected only with a grant main hands over, only
// after a Share or Watch act, publishing the screen and nothing else, and
// subscribing to no voice. It never reconnects by itself: every grant needs a
// new act, and any end (its own, main's, a lost connection, a renewed room)
// stops it and the share with it, in words.
import type { CameraClaimResult, ShareClaimResult, TransmitAnswer, VoiceJoinStanding, VoiceSessionResult, VoiceViewerResult } from '../api';
import { CallLine } from '../calls/line';
import type { CompanionEndReason, CompanionGrantError, CompanionGrantResult, CompanionPageEnd, CompanionShareUnavailable } from '../platform/desktop/bridge';
import { voicePresenceV3Schema, type VoicePresence, type VoiceSessionRequestV1, type VoiceTransmitState } from '../schema/voice';
import type { Clock } from '../state/feed';
import { OnlineTries, type whenOnline } from '../state/online';
import { CameraClient, cameraOff, cameraOn, findCamera, type Camera, type CameraLoss, type CameraProfile, type CameraRoom, type CameraState } from './camera';
import { deviceReason, errorName, findDevice, goneErrors, outputMoved, outputRefused, type Microphone, type Output } from './devices';
import { afterDisconnect, afterRefusal, afterViewerRefusal, cameraAfter, movedAway, retryDelay, type DisconnectCause, type Next } from './disconnect';
import { clampTail, defaultTail, TransmitGate, type GateMode, type GateOptions } from './gate';
import type { DiagnosticsSource } from './stats';
import { cameraHolders, occupants, personOf, principalOf, sharers } from './presence';
import { maxPreviews } from './previews';
import { ReportQueue, type ReportEvent } from './reports';
import { autoFrameRate, companionShareQuality, defaultShareQuality, extendedResolution, idleShare, qualityLaterNote, resumeLimit, ScreenShare, type ScreenEnd, type SettledQuality, type ShareDirection, type ShareQuality, type ShareRoom, type ShareSample, type ShareState } from './share';
import { record } from '../diagnostics';

export { outputMoved, outputRefused, type Microphone, type Output } from './devices';

// The names a browser gives the failures of a microphone it was asked for
// (DOMException names). Any other error of a connection is not a device's.
const deviceErrors: ReadonlySet<string> = new Set(['NotAllowedError', 'NotFoundError', 'NotReadableError', 'OverconstrainedError', 'SecurityError', 'AbortError']);

// What a join says when the microphone chosen is not there (issue #658). The
// choice is let go, so joining again uses the system default.
export const chosenGone = 'The microphone you chose is not connected. Connect it, or join again to use the system default.';

// What a join says when the device its connection was capturing is gone but
// a newer choice was made meanwhile: the choice is kept (issue #677).
export const earlierGone = 'The microphone this connection was using is not connected. Your newer choice is kept; join again to use it.';

// What a capture says of the browser's voice processing (issue #659): each
// filter on, off, or null where the browser does not say.
export interface Processing {
  readonly echoCancellation: boolean | null;
  readonly noiseSuppression: boolean | null;
  readonly autoGainControl: boolean | null;
}

// Where the voice processing chosen for each microphone is kept: by device
// id, and System default (null) as a device of its own. A device never set
// has it on.
export interface ProcessingStore {
  readonly get: (device: string | null) => boolean;
  readonly set: (device: string | null, on: boolean) => void;
}

// Where the person's choice of microphone mode is kept (issue #1244). A
// browser that has never chosen is in open microphone; a store that cannot be
// read says so by returning null.
export interface ModeStore {
  readonly get: () => GateMode | null;
  readonly set: (mode: GateMode) => void;
}

// memoryStore keeps the choices for as long as the client lasts.
function memoryStore(): ProcessingStore {
  const kept = new Map<string | null, boolean>();
  return {
    get: (device) => kept.get(device) ?? true,
    set: (device, on) => {
      kept.set(device, on);
    },
  };
}

export interface RoomEvents {
  readonly onReconnecting: () => void;
  // LiveKit has taken a connection the SDK made anew in a full reconnect. Told
  // once for each, before onReconnected and as soon as it is known; a resume
  // of the old connection is none.
  readonly onRestarted: () => void;
  readonly onReconnected: () => void;
  readonly onDisconnected: (cause: DisconnectCause) => void;
  // Principal ids of the remote active speakers, by the identity p<id>, and
  // whether the room's own local participant is among the speakers.
  readonly onSpeakers: (principals: readonly number[], local: boolean) => void;
  // This page's published share is gone (share.ts).
  readonly onScreenEnded: (cause: ScreenEnd) => void;
  // The held screen capture has been muted for 3 s or had no first frame for
  // 5 s, or has recovered.
  readonly onScreenStalled?: (stalled: boolean) => void;
  // Which of one publisher's watched or previewed stream tracks have arrived
  // (#1509, #2556).
  readonly onStreamTracks: (principal: number, tracks: ShareTracks) => void;
  // Whether a previewed publisher's stream lacks a preview layer (issue
  // #2556): told when it is first seen, and again whenever it changes.
  readonly onPreviewUnavailable?: (principal: number, unavailable: boolean) => void;
  // The microphone was lost: its capture ended, or the device chosen is no
  // longer listed. The room has stopped the capture.
  readonly onMicrophoneLost: () => void;
  // LiveKit changed whether this connection may publish the microphone
  // (issue #3565); never told of a change to anything else. On false the room
  // has let go of the capture, and nothing is captured or published until
  // publishMicrophone is asked for again, which it may be on true.
  readonly onMicrophonePermission: (allowed: boolean) => void;
  // Whether the level meter (the tap on the microphone) works. Without it
  // the open microphone cannot hear speech, so its gate stays shut.
  // When it does not, name is the browser's error name, if it gave one.
  readonly onMeter: (available: boolean, name?: string) => void;
  // Whether this page may play audio now: the room's canPlaybackAudio, and no
  // voice element the browser holds paused (#1823). Told after the join and
  // whenever it changes. A browser such as iOS Safari
  // plays nothing until the page has been tapped; Room.startAudio, called
  // from the tap, lets it.
  readonly onPlayback: (canPlay: boolean) => void;
  // The browser's devices changed: microphones came or went.
  readonly onDevicesChanged: () => void;
  // The output in use went, and the SDK moved every voice to this one.
  readonly onOutputMoved: (id: string) => void;
  // This page's camera is gone: its device ended the capture, or LiveKit
  // took the source away (camera.ts).
  readonly onCameraEnded: (cause: 'device' | 'server') => void;
  // The SDK took the share down in a full reconnect, as the camera below: a
  // capture kept (keepScreen) is kept before this returns.
  readonly onScreenInterrupted: () => void;
  // The SDK took the camera down in a full reconnect, to publish it again
  // itself: the capture is kept (keepCamera) before this returns.
  readonly onCameraInterrupted: () => void;
  // This page's own camera track changed: captured, published or stopped.
  readonly onCameraChanged: () => void;
  // Whose camera tracks have arrived, by principal.
  readonly onCameraTracks: (principals: readonly number[]) => void;
}

// What this page's own camera is, as its local track says (S5): none,
// captured but not sent ("Camera in use"), or published ("Sending video").
export type CameraTrack = 'none' | 'captured' | 'published';

export interface ShareTracks {
  readonly video: boolean;
  readonly audio: boolean;
}

// The elements a watched share plays into: its picture, and its sound, which
// has a volume and a mute of its own.
export interface ShareSink {
  readonly video: HTMLVideoElement;
  readonly audio: HTMLAudioElement;
}

// What a capture is of, as the browser reports it (displaySurface).
export type ShareSurface = 'monitor' | 'window' | 'browser';

// What the client needs of one LiveKit room connection.
export interface Room extends ShareRoom, CameraRoom {
  // The local participant's ID on this connection, assigned by LiveKit.
  participantSid?: () => string | undefined;
  // When LiveKit says this connection joined, in whole seconds since the
  // epoch, as it gives the local participant; undefined until it is joined.
  joinedAt?: () => number | undefined;
  // The same join in milliseconds, exactly as presence gives it (joined_at);
  // undefined until it is joined, or from a LiveKit too old to say it.
  joinedAtMs?: () => number | undefined;
  // The browser's own word on the way to LiveKit: down after about 5 s without
  // an answer, long before the SDK says that it reconnects; null where the
  // browser does not say, or nothing is sent or received. Absent: never said.
  path?: () => 'up' | 'down' | null;
  // Whether another connection with that LiveKit identity is in the room.
  hasRemoteParticipant?: (identity: string) => boolean;
  // The dock reads these track-scoped sources only while diagnostics is open.
  diagnosticsSources?: () => readonly DiagnosticsSource[];
  // Resolves once the room is joined and, when publish is set, the
  // microphone track is published and muted. It rejects if any of that fails
  // (a microphone refused included).
  //
  // audio is the audio context the level meter listens with (issue #1794),
  // made and resumed inside the Join gesture, which is the only place iOS
  // lets one run. The room uses it and never closes it: the client does, once,
  // when the person leaves or a join fails for good. Absent, or already
  // closed, the room makes its own.
  connect: (url: string, token: string, roomName: string, publish: boolean, events: RoomEvents, audio?: AudioContext | null) => Promise<void>;
  // Captures and publishes the microphone, muted, on a connection made
  // without it (watch only).
  // audio is the meter's context made in the click that asked for it (issue
  // #1794), as at connect.
  publishMicrophone: (audio?: AudioContext | null) => Promise<void>;
  // The microphone to capture: a device by id, captured exactly or not at
  // all, or null for the system default. Set before connecting.
  setMicrophone: (choice: string | null) => void;
  // Whether the browser's voice processing is asked for, at every capture
  // from here on: the next connection's, and a switch's.
  setProcessing: (on: boolean) => void;
  // Moves the microphone to another device, or captures the same one again,
  // keeping its publication and its mute; or captures and publishes it if
  // nothing is. It rejects, with nothing captured, if the device cannot be
  // had.
  switchMicrophone: (choice: string | null) => Promise<void>;
  // The microphones the browser lists, read without asking for any device;
  // null when it does not name them.
  microphones: () => Promise<readonly Microphone[] | null>;
  // The device the microphone is captured from, or null while none is.
  microphoneInUse: () => string | null;
  // What the capture says of its voice processing, or null while nothing is
  // captured.
  microphoneProcessing: () => Processing | null;
  // Plays every voice, and a watched share's sound, on this output ('' for
  // the system default), now and on what comes later on this connection;
  // before connecting, from the first. It rejects if the browser refuses
  // it, with sound left where it was.
  switchOutput: (id: string) => Promise<void>;
  // The outputs the browser lists and names, read without asking for any
  // device.
  outputs: () => Promise<readonly Output[]>;
  // Subscribes to each watched publisher's share, picture and sound, with the
  // focused stream sized to its tile (the top layer on a full stage, never
  // below 720p where the share has a preview layer) and every other held to 720p, above the preview layer, or to the lowest
  // where there is none; unwatched streams get nothing but a preview
  // (setPreviews; voice-multi-share.md §7.1, §7.6, §8). Microphones are
  // always subscribed.
  setWatches: (watched: ReadonlySet<number>, focused: number | null) => void;
  // Subscribes to each previewed publisher's share picture alone, never its
  // sound, held to the lowest layer, and only where that layer is a preview
  // layer (issue #2556, voice-multi-share.md §7.6); no more than
  // maxPreviews. Absent on a room that never previews.
  setPreviews?: (previewed: ReadonlySet<number>) => void;
  // Plays one previewed publisher's picture into this element, or into none.
  attachPreview?: (principal: number, el: HTMLVideoElement | null) => void;
  // Makes this connection the desktop's screen companion (issue #1581), before
  // it connects: no voice is subscribed, no microphone is captured or
  // published, and the share's capture asks for no sound. Absent on a room that
  // is never the companion.
  setCompanion?: (on: boolean) => void;
  // Plays one publisher's watched share into these elements, or into none.
  attachStream: (principal: number, sink: ShareSink | null) => void;
  // Opens or closes the track: unmute or mute. Muted again after any republish.
  setSending: (on: boolean) => Promise<void>;
  setDeafened: (on: boolean) => void;
  // Lets the browser play the room's audio. It must be called from the
  // gesture itself (a tap): the promise rejects if the browser still refuses.
  startAudio: () => Promise<void>;
  // How loud this page plays one person's microphone, by principal, 0 to 1:
  // now and whenever their microphone arrives later on this connection.
  // Deafen silences everyone whatever their volume.
  setVolume: (principal: number, volume: number) => void;
  // The microphone level, 0 to 1.
  level: () => number;
  // The camera (ADR-015): what the local track is, the device it is on, the
  // cameras the browser lists (read without asking for any; null while it
  // does not name them), a move of the capture to another camera, exactly,
  // and where the self-view plays.
  cameraTrack: () => CameraTrack;
  cameraInUse: () => string | null;
  cameras: () => Promise<readonly Camera[] | null>;
  switchCamera: (choice: string) => Promise<void>;
  attachSelf: (el: HTMLVideoElement | null) => void;
  // Plays this page's own screen picture, muted, into the sharer's preview
  // (#2197), or into none: it follows the capture, and is empty once the
  // share is stopped.
  attachShareSelf: (el: HTMLVideoElement | null) => void;
  // What the capture is of (a whole screen, a window, a tab), as the browser
  // says, or null: named in the sharer's title.
  shareSurface: () => ShareSurface | null;
  // Receiving cameras: whether the call view is open (the person's choice),
  // whether the video is shown here now (setShown: false in the phone layout
  // outside the Voice view, where no camera is received), who holds a camera
  // claim (presence), and the element each person's camera plays into.
  setViewing: (on: boolean) => void;
  setShown: (on: boolean) => void;
  setCameras: (claimed: ReadonlySet<number>) => void;
  attachCamera: (principal: number, el: HTMLVideoElement | null) => void;
  close: () => Promise<void>;
}

// Departure is the connection this page last left voice from, by Leave voice
// (issue #2681): the channel's id, that connection's joined_at, and when it
// left (Date.now). Presence lists the leaver until the poller's next pass; the
// page drops that listing. There is one only when this page was the person's
// only connection that presence could show (no other p<id> or p<id>.view in
// the room), so every connection of theirs up to joinedAt has ended, and a
// listing from then or before is never another device's (issue #2762).
export interface Departure extends Listing {
  readonly leftAt: number;
}

// A connection as presence lists it: the channel's id and its joined_at.
interface Listing {
  readonly channel: number;
  readonly joinedAt: string;
}

// joinedIn says whether a joined_at from presence falls in the given whole
// second since the epoch, all that is known of a connection to a LiveKit that
// does not say its join in milliseconds.
function joinedIn(joinedAt: string, second: number): boolean {
  const at = Date.parse(joinedAt);
  return !Number.isNaN(at) && Math.floor(at / 1000) === second;
}

export type Phase = 'idle' | 'connecting' | 'connected' | 'reconnecting' | 'unavailable' | 'stopped';

export interface VoiceState {
  readonly phase: Phase;
  // The connection joined is known to be interrupted (issue #3825): the browser
  // gets no answer from LiveKit, or the SDK has been reconnecting for some
  // seconds (calls/line.ts). It is for the page's words alone: the gate and the
  // tracks do not go by it, and sound may still get through.
  readonly lineDown: boolean;
  readonly channel: string | null;
  readonly participantSid: string | undefined;
  // Why the client stopped, or what is wrong while it retries.
  readonly why: string | null;
  readonly mode: GateMode;
  readonly muted: boolean;
  // Whether the mute is the page's, not the person's: the open microphone
  // muted as the page was hidden on a touch phone (muteHidden, issue #2877). It
  // lasts until the person mutes or unmutes; the page says why meanwhile.
  readonly mutedOnHide: boolean;
  readonly deafened: boolean;
  // This connection may not publish the microphone: as its session said, or
  // since LiveKit took the permission away during the call (issue #3565).
  readonly listenOnly: boolean;
  // Joined to watch: connected without the microphone, until asked for it.
  readonly watchOnly: boolean;
  // Watch only beside the person's own voice in another client (issue #936):
  // connected as the viewer, p<id>.view, which publishes nothing and so
  // displaces nobody.
  readonly viewer: boolean;
  // The desktop's screen companion (issue #1581): connected as p<id>.screen,
  // which publishes a screen and nothing else and subscribes to no voice.
  readonly companion: boolean;
  // The connection this page last left voice from; null in voice, after any
  // other end, or when it cannot be told from another device (issue #2681).
  readonly departed: Departure | null;
  // Whether, as this page left voice, the room held another connection of
  // the person's that presence shows as them: whoever presence lists for
  // the person then is in voice on another device (issue #2681).
  readonly besideOnLeave: boolean;
  // Why the grant for it was refused, or null (the words are in why).
  readonly companionRefusal: CompanionGrantError | null;
  // Why this desktop cannot share a screen, as the grant said (issue #1580):
  // the share is not tried (no picker is opened), though watching works. Null
  // until a grant says so; the next join clears it.
  readonly companionShareUnavailable: CompanionShareUnavailable | null;
  // The gate is open: the key is held (or in its release delay), or the open
  // microphone hears speech. Nothing may be sent yet: see transmitting.
  readonly talking: boolean;
  // Audio is being sent: the gate is open and the track unmuted.
  readonly transmitting: boolean;
  // How long the gate stays open after the key comes up, in ms.
  readonly releaseDelay: number;
  readonly level: number;
  readonly threshold: number;
  readonly speaking: ReadonlySet<number>;
  readonly reportNote: 'retrying' | 'rate_limited' | null;
  readonly share: ShareState;
  // Capture starvation, independently of the connection and share sound.
  readonly shareCaptureStalled: boolean;
  // The capture and top-layer caps chosen by the sharer, kept locally.
  readonly shareQuality: ShareQuality;
  readonly shareQualityV3: boolean;
  // Which shares this page watches by publisher, which one is focused (the
  // stage's, its layer sized to its tile), and which of each watched
  // share's tracks have arrived (#1509). focusedShare is always one of
  // watched, or null.
  readonly watched: ReadonlySet<number>;
  readonly focusedShare: number | null;
  readonly streamTracks: ReadonlyMap<number, ShareTracks>;
  // The live previews (issue #2556): the publishers whose preview picture has
  // arrived, and those whose stream offers no preview layer, whose tile keeps
  // the still card.
  readonly previewPictures: ReadonlySet<number>;
  readonly previewUnavailable: ReadonlySet<number>;
  // The microphones to choose from, or null while they are not read (watch
  // only, listen only) or the browser does not name them.
  readonly microphones: readonly Microphone[] | null;
  // The microphone chosen; null is the system default.
  readonly microphone: Microphone | null;
  // The device the capture is on, by id, or null while nothing is captured.
  readonly inUse: string | null;
  // Whether voice processing is on for the microphone chosen, and what the
  // capture says of it, or null while nothing is captured.
  readonly processing: boolean;
  readonly reported: Processing | null;
  // The microphone was lost, or a switch failed: nothing is captured and the
  // gate is blocked until the person chooses a microphone.
  readonly missing: boolean;
  // Whether the microphone's level can be read: false when the browser
  // refused the audio context that reads it. The open microphone needs it;
  // push to talk does not.
  readonly meter: boolean;
  // Whether this page may play the channel's audio: false while the browser
  // holds playback back until a tap (iOS Safari). VoiceClient.startAudio
  // asks for it from the tap.
  readonly playback: boolean;
  // Whether this browser lets the page choose the speakers (issue #660);
  // the outputs it lists, or null while they are not read; the output chosen
  // and in use, null being the system default; and what the page says of a
  // refusal, or of a move by the SDK.
  readonly outputSelection: boolean;
  readonly outputs: readonly Output[] | null;
  readonly output: Output | null;
  readonly outputNote: string | null;
  // The volume of each person this page does not play at full volume, by
  // principal, 0 to 1 (issue #661). Anyone not in it is at 1.
  readonly volumes: ReadonlyMap<number, number>;
  // The person's own camera (camera.ts), and what its local track is: the
  // indicators come from that alone, never from presence (S5).
  readonly camera: CameraState;
  readonly cameraTrack: CameraTrack;
  // The cameras to choose from, or null while they are not read or the
  // browser does not name them; the camera chosen, or null for the
  // browser's own choice; and the device the capture is on.
  readonly cameras: readonly Camera[] | null;
  readonly cameraChoice: Camera | null;
  readonly cameraInUse: string | null;
  // Whether the call view is shown, and whose camera tracks have arrived.
  readonly viewing: boolean;
  readonly cameraTracks: ReadonlySet<number>;
}

// What the screen companion needs of the desktop shell: the grant main hands
// over (asked for only on the person's act), the end of the companion, main's
// word that it ended, and the native voice's deafen, which the companion's
// playback of watched shares follows (the helper owns the person's deafen).
export interface CompanionEnv {
  readonly grant: (channel: string) => Promise<CompanionGrantResult>;
  // Arms the share allowance: called synchronously at the start of the Share
  // click (issue #1580), before the grant.
  readonly arm: () => Promise<unknown>;
  // why is for main's log (issue #1992): the page's own end is otherwise
  // invisible outside the page.
  readonly end: (why?: CompanionPageEnd) => Promise<unknown>;
  readonly onEnd: (listener: (reason: CompanionEndReason) => void) => () => void;
  readonly onStopCapture: (listener: () => void) => () => void;
  readonly deafened: () => boolean;
  readonly onDeafened: (listener: () => void) => () => void;
}

export interface VoiceEnv {
  readonly clock: Clock;
  readonly random: () => number;
  // Listens for the browser coming back online; replaceable in tests.
  readonly whenOnline?: typeof whenOnline;
  // join names the press of Join the session is for (issue #3879).
  readonly createSession: (channel: string, join: VoiceSessionRequestV1) => Promise<VoiceSessionResult>;
  // Whether a join is still the person's current one in the channel. Without
  // it nothing is asked, as with a conchd that can't say.
  readonly joinStanding?: (channel: string, join: string, signal: AbortSignal) => Promise<VoiceJoinStanding>;
  // The viewer grant, and its removal (issue #936). Without them a watch
  // beside another client is refused, never made as the person's own p<id>.
  readonly createViewer?: (channel: string) => Promise<VoiceViewerResult>;
  readonly removeViewer?: (channel: string) => Promise<unknown>;
  // The desktop's screen companion (issue #1581), over the native voice
  // bridge. Absent in the browser, which never connects as the companion.
  readonly companion?: CompanionEnv;
  readonly report: (channel: string, state: VoiceTransmitState, signal: AbortSignal) => Promise<TransmitAnswer>;
  readonly newRoom: () => Room;
  // Resolves once the person's saved volumes were given to setVolumes, or soon
  // after anyway (volumes.ts): asked for at every connection, and waited for
  // before anybody can be heard. Absent, there are none to wait for.
  readonly volumesReady?: () => Promise<void>;
  readonly claimShare: (channel: string, quality?: SettledQuality, startedAt?: string, join?: string) => Promise<ShareClaimResult>;
  // Releases the share whose claim started at startedAt (issue #487).
  readonly stopShare: (channel: string, startedAt: string) => Promise<unknown>;
  // The camera's claim, un-named or naming the claim it continues, and its
  // release, naming the claim (ADR-015). Without them the camera is never
  // claimed.
  readonly claimCamera?: (channel: string, startedAt?: string, join?: string) => Promise<CameraClaimResult>;
  readonly stopCamera?: (channel: string, startedAt: string) => Promise<unknown>;
  // The camera chosen earlier in this tab, if any.
  readonly camera?: Camera | null;
  readonly gate?: GateOptions;
  // A timestamped line for each step of a press and its release, for finding
  // why a roster stayed on "transmitting" (issue #1041). Each line is an event
  // name and nothing else: no room, token or person. Absent unless asked for.
  readonly trace?: (line: string) => void;
  // The microphone chosen earlier in this tab, if any (issue #658).
  readonly microphone?: Microphone | null;
  // The voice processing chosen for each microphone (issue #659); without
  // it, the choices last as long as the client.
  readonly processing?: ProcessingStore;
  // The microphone mode chosen earlier in this browser (issue #1244); without
  // it, the mode is open microphone and lasts as long as the client.
  readonly mode?: ModeStore;
  // The share quality chosen earlier in this client, or Source at 60 fps.
  readonly shareQuality?: ShareQuality;
  // Keep a user choice even when an older server temporarily limits the UI.
  readonly keepShareQuality?: (quality: ShareQuality) => void;
  // Whether the speakers may be chosen, and the output chosen earlier in
  // this tab, if any (issue #660).
  readonly outputSelection?: boolean;
  readonly output?: Output | null;
}

// How long the SDK's own reconnect is allowed before the client goes back to
// conchd (conch-voice.md section 5).
export const reconnectLimit = 20_000;
// How long a watched stream gone before presence has listed this person is
// held before its watch ends (follow, issue #1930): a renewal of the room
// within it keeps the watch. conchd deletes a renewed room in LiveKit as it
// tells presence the room is empty, so LiveKit's room_deleted follows the
// empty presence within this, if it did not come first.
export const endingLimit = 5_000;
// handoffLimit is how long a watched stream is waited for whose sharer is not
// in the room at all (issue #3876): the 1.5 s conchd keeps their share for, and
// the 1.5 s it may take to look again.
export const handoffLimit = 3_000;
// A connection that lasted this long starts the retry wait over.
export const healthyAfter = 30_000;
// How long conchd is waited for when a connection was made anew without a
// press and it must say whether this is still the person's device in voice
// (issue #3879): past it the microphone goes on as the person had it, and the
// camera and the share stay off. And how soon it is asked again after that.
export const standingWait = 3_000;
export const standingAgain = 2_000;

// newJoinId names one press of Join: 128 random bits, in hexadecimal.
function newJoinId(): string {
  return [...crypto.getRandomValues(new Uint8Array(16))].map((b) => b.toString(16).padStart(2, '0')).join('');
}
// openAudio makes the level meter's audio context and resumes it, in this
// call, with nothing awaited before: iOS Safari starts a context suspended
// unless it was made and resumed inside a user gesture, and the meter is made
// long after the Join tap (issue #1794). Called first in the Join click. A
// browser that has none, or refuses one, gets null: the room then makes its
// own, and a refusal there is the meter note's (issue #1795).
export function openAudio(): AudioContext | null {
  if (typeof AudioContext !== 'function') return null;
  try {
    const context = new AudioContext();
    void context.resume().catch(() => undefined);
    return context;
  } catch {
    return null;
  }
}

// closeAudio lets a context go; a failure to close is not news.
function closeAudio(audio: AudioContext | null): void {
  if (audio !== null) void audio.close().catch(() => undefined);
}

// How often the microphone level is read, for the open microphone's gate, and
// how often the meter is told of it. The gate's read was every 50 ms until
// issue #965: an onset waited up to that long before the gate opened.
export const levelEvery = 10;

// How often the way to LiveKit is looked at, in ms (calls/line.ts).
export const lineEvery = 1_000;

// pictureDue is whether a watched picture that is not here is on its way: not
// while the connection is known to be interrupted, or is not up.
export function pictureDue(state: Pick<VoiceState, 'phase' | 'lineDown'>): boolean {
  return (state.phase === 'connected' || state.phase === 'reconnecting') && !state.lineDown;
}
export const meterEvery = 50;
// How long a Leave waits for the last report.
const leaveDrain = 1000;
// The longest a press waits for its track to unmute, and the longest the
// release of a press waits for the track to mute before `stopped` is
// reported.
export const reportWait = 1000;

// The desktop offers 720p, 1080p and Source at 15, 30 and 60 fps
// (#1772, #2128, #2591). #1584 still measures the real numbers and may hide
// a choice again. The sharer's Sending line (the browser's ShareReadout, fed
// from the companion's own publication stats) says what is sent. Any other
// choice is taken as the default, Source at 60 fps, including a stored Auto
// (issue #1659), which the desktop never offers. The companion captures
// and publishes through the same sdk.ts rows as the browser (shareAsk,
// shareTops, contentHint), so each choice means what it means there.
export const companionDefaultQuality = companionShareQuality;
// What a live capture that cannot take a quality change says (setShareQuality).
export const shareQualityRefusedNote = 'The share quality could not be changed on this capture.';
export const companionQualities: readonly ShareQuality[] = [
  { resolution: '720p', frameRate: 15 },
  { resolution: '720p', frameRate: 30 },
  { resolution: '720p', frameRate: 60 },
  { resolution: '1080p', frameRate: 15 },
  { resolution: '1080p', frameRate: 30 },
  { resolution: '1080p', frameRate: 60 },
  { resolution: 'source', frameRate: 15 },
  { resolution: 'source', frameRate: 30 },
  companionDefaultQuality,
];
const extendedCompanionQualities: readonly ShareQuality[] = [
  { resolution: '480p', frameRate: 15 },
  { resolution: '480p', frameRate: 30 },
  { resolution: '480p', frameRate: 60 },
  ...companionQualities,
  { resolution: '1440p', frameRate: 15 },
  { resolution: '1440p', frameRate: 30 },
  { resolution: '1440p', frameRate: 60 },
];

export function companionQualityChoices(v3: boolean): readonly ShareQuality[] {
  return v3 ? extendedCompanionQualities : companionQualities;
}

export function companionQuality(quality: ShareQuality, v3 = false): ShareQuality {
  return companionQualityChoices(v3).find((q) => q.resolution === quality.resolution && q.frameRate === quality.frameRate) ?? companionDefaultQuality;
}

// Why no grant was given, in words (CompanionGrantError). The one table: the
// strip's notes say the same words (native/words.ts).
export const companionRefusals: Readonly<Record<CompanionGrantError, string>> = {
  'not-in-voice': 'Join voice first, then share or watch a screen.',
  'not-yet': 'Voice is still connecting; try again in a moment',
  elsewhere: 'Your screen is being shared from another device of yours',
  ended: 'Voice ended before the screen could start.',
  failed: 'Screens could not start. Try again.',
};

// Why main ended the companion, in words (CompanionEndReason). A share ends
// with the same words (Q-D4-2 on #1578: a renewed room is not resumed).
export const companionEnds: Readonly<Record<CompanionEndReason, string>> = {
  leave: 'You left voice, so your screen ended.',
  helper: 'The voice connection dropped, so your screen ended. Share again if you want to.',
  renewal: 'The voice room was renewed, so your screen ended. Share again to carry on.',
  'sign-out': 'You signed out, so your screen ended.',
  switch: 'You switched accounts, so your screen ended.',
  quit: 'The app closed, so your screen ended.',
  crash: 'The page restarted, so your screen ended.',
  reload: 'The page reloaded, so your screen ended.',
  lock: 'The screen locked, so your screen ended.',
  suspend: 'The computer went to sleep, so your screen ended.',
};

// Leaving voice for someone who only watched: no screen of theirs ended.
export const companionLeftWatching = 'You left voice, so the screens you were watching ended.';

// The companion's own connection lost: it is not reconnected by itself.
export const companionLost = 'The screen connection dropped. Share or watch again if you want to.';

// The window's CSP refused the companion's connection to LiveKit (issue
// #1992): the desktop's window may reach LiveKit only over TLS (its CSP's
// connect-src is `wss: https:`, linux-desktop.md §3), and conchd named a
// plain ws or http address. The CSP is the judge, not the page: a page outside
// it (a browser, the live tests) connects as before. Voice itself (the helper)
// is unaffected.
export const companionInsecure = "Screens can't be watched or shared in the desktop app on this server: its voice address isn't secure (wss).";


// schemeOf is a URL's scheme alone, for a log line: never the rest of it.
function schemeOf(url: string): string {
  const m = /^([a-z][a-z0-9+.-]{0,15}):/i.exec(url);
  return m?.[1] === undefined ? 'none' : m[1].toLowerCase();
}

// cspRefusals listens, while the companion connects, for the page's CSP
// refusing a connection (issue #1992). Such a refusal never reaches main's
// request filter, so main cannot log it, and the SDK reports it as it would
// any network failure. Only connect-src counts: another directive's refusal
// at the same moment is not why a connection failed. last is the latest as
// `csp:connect-src:<scheme>`, never the address, and is forgotten once the
// connection is made, so a later disconnect is not blamed on it.
function cspRefusals(): { readonly last: () => string | null; readonly stop: () => void; readonly connected: () => void } {
  if (typeof document === 'undefined') return { last: () => null, stop: () => undefined, connected: () => undefined };
  let last: string | null = null;
  const on = (e: SecurityPolicyViolationEvent): void => {
    if (e.effectiveDirective !== 'connect-src') return;
    last = `csp:connect-src:${schemeOf(e.blockedURI)}`;
  };
  document.addEventListener('securitypolicyviolation', on);
  const stop = (): void => {
    document.removeEventListener('securitypolicyviolation', on);
  };
  return {
    last: () => last,
    stop,
    connected: () => {
      stop();
      last = null;
    },
  };
}

// refusedInsecure says whether a refusal cspRefusals recorded is the CSP
// refusing a plain ws or http connection: the LiveKit address isn't secure.
function refusedInsecure(refused: string | null): refused is string {
  return refused === 'csp:connect-src:ws' || refused === 'csp:connect-src:http';
}

// The grammar main's parseCompanionEnd accepts for a detail
// (desktop/main/ipc.ts). A detail outside it would get the whole end refused,
// and main would keep the companion: so one is sent only when it fits.
const PAGE_END_DETAIL = /^[A-Za-z][A-Za-z0-9_:-]{0,63}$/u;

// pageEndDetail is an error's name and LiveKit's reason name, for main's log
// (CompanionPageEnd.detail): never its message, and nothing main would refuse.
function pageEndDetail(err: unknown): string | undefined {
  const name = errorName(err);
  if (typeof name !== 'string') return undefined;
  const reason = typeof err === 'object' && err !== null && 'reasonName' in err ? err.reasonName : undefined;
  const detail = typeof reason === 'string' && /^[A-Za-z]{1,32}$/.test(reason) ? `${name}:${reason}` : name;
  return PAGE_END_DETAIL.test(detail) ? detail : undefined;
}

// mutesOnHide is whether a phone page going out of sight mutes the
// microphone (issue #2877): in voice with it, in the open-microphone mode, and
// not muted already. In voice includes the wait before a retry (unavailable),
// whose rejoin would otherwise publish the microphone from the hidden page.
// Push to talk shuts on lost instead, and nothing is sent without a
// microphone.
function mutesOnHide(s: VoiceState): boolean {
  const inVoice = s.phase !== 'idle' && s.phase !== 'stopped';
  return inVoice && s.mode === 'open' && !s.muted && !s.listenOnly && !s.watchOnly && !s.viewer && !s.companion;
}

export const initialVoice: VoiceState = {
  phase: 'idle',
  lineDown: false,
  channel: null,
  participantSid: undefined,
  departed: null,
  besideOnLeave: false,
  why: null,
  mode: 'open',
  muted: false,
  mutedOnHide: false,
  deafened: false,
  listenOnly: false,
  watchOnly: false,
  viewer: false,
  companion: false,
  companionRefusal: null,
  companionShareUnavailable: null,
  talking: false,
  transmitting: false,
  releaseDelay: defaultTail,
  level: 0,
  threshold: 0.1,
  speaking: new Set(),
  reportNote: null,
  share: idleShare,
  shareCaptureStalled: false,
  shareQuality: defaultShareQuality,
  shareQualityV3: false,
  watched: new Set(),
  focusedShare: null,
  streamTracks: new Map(),
  previewPictures: new Set(),
  previewUnavailable: new Set(),
  microphones: null,
  microphone: null,
  inUse: null,
  processing: true,
  reported: null,
  missing: false,
  meter: true,
  playback: true,
  outputSelection: false,
  outputs: null,
  output: null,
  outputNote: null,
  volumes: new Map(),
  camera: cameraOff,
  cameraTrack: 'none',
  cameras: null,
  cameraChoice: null,
  cameraInUse: null,
  viewing: false,
  cameraTracks: new Set(),
};

const noCameraTracks: ReadonlySet<number> = new Set();

// The camera's states before it is published, when its start applies the
// choice itself.
const beforePublish: ReadonlySet<CameraState['kind']> = new Set(['capturing', 'claiming', 'granted-waiting', 'resuming']);

// Without the camera's routes, every claim is refused.
const noCamera = (): Promise<CameraClaimResult> => Promise.resolve({ ok: false, failure: 'invalid' });

// Nothing captured: no device in use, and nothing said of its processing.
const nothingInUse = { inUse: null, reported: null } as const;

// inUseOn is what a room's capture says: its device and its processing.
function inUseOn(room: Room): Pick<VoiceState, 'inUse' | 'reported'> {
  return { inUse: room.microphoneInUse(), reported: room.microphoneProcessing() };
}

export class VoiceClient {
  private readonly env: VoiceEnv;
  private readonly gate: TransmitGate;
  private readonly reports: ReportQueue;
  private state: VoiceState = initialVoice;
  private preferredShareQuality: ShareQuality;
  private restartingShare = false;
  private listeners = new Set<() => void>();
  private room: Room | null = null;
  // The meter's audio context, made in the Join gesture (issue #1794) and
  // kept for the whole stay in voice, retries included; see releaseAudio.
  private audio: AudioContext | null = null;
  private channel: string | null = null;
  // Each attempt has a number; answers for an older one are discarded.
  private attempt = 0;
  private failures = 0;
  private retryTimer: unknown = null;
  private readonly online: OnlineTries;
  private retryOnlineOff: (() => void) | null = null;
  private reconnectTimer: unknown = null;
  private levelTimer: unknown = null;
  private lineTimer: unknown = null;
  private connectedAt = 0;
  private now: () => number;
  private readonly share: ScreenShare;
  private readonly camera: CameraClient;
  // This person, from the identity of the last session.
  private me: number | null = null;
  // The remote speakers last reported, whether the room's local participant
  // was last reported speaking, and whether this person is transmitting. The
  // local level is LiveKit's own and rises with the track muted, so it only
  // counts while transmitting; it is remembered so that an update that comes
  // just before the unmute lands is not lost.
  private remoteSpeaking: ReadonlySet<number> = new Set();
  private remoteSilenced: ReadonlySet<number> = new Set();
  private localSpeaking = false;
  private transmittingNow = false;
  // Watches and their players are keyed by publisher. awaiting holds one
  // resume timer per watched publisher whose stream went with its renewed
  // room: that watch ends if the publisher's stream is not back by then
  // (voice-multi-share.md §7.1); null while its clock stands still
  // (paceAwaiting). renewedFor is which of them, or of
  // those held as ending, went with a renewed room, as far as can be told: only
  // those can come back by themselves (follow).
  private readonly streamSinks = new Map<number, ShareSink>();
  private readonly awaiting = new Map<number, unknown>();
  // The watches whose sharer is out of the room (handoffLimit), each its timer.
  // streamStarts is when each stream last shown by presence began.
  private readonly absent = new Map<number, unknown>();
  private readonly streamStarts = new Map<number, string | undefined>();
  private readonly renewedFor = new Set<number>();
  // voiceUnreachable is the last presence document saying that conchd cannot
  // reach LiveKit (available is false).
  private voiceUnreachable = false;
  // The live previews by publisher (issue #2556): the ones running now, at
  // most maxPreviews, and the element each plays into; handed to every new
  // connection.
  private previews: ReadonlySet<number> = new Set();
  private readonly previewSinks = new Map<number, HTMLVideoElement>();
  // Whether presence has listed this person since they joined. Until it has,
  // their absence from it is conchd not having seen them yet, not a renewed
  // room, and presence alone cannot tell a stopped share from a renewal
  // (issue #1930).
  private listedSinceJoin = false;
  // This room's connection as the joined channel's presence lists it (issue
  // #2681): what a Leave voice names as departed.
  private ownListing: Listing | null = null;
  // The last presence document given on this connection after LiveKit had
  // answered its join, and that connection's number (issue #2681). Presence
  // says nothing more until something changes, so the listing is read from
  // it again when the join becomes connected. A document read before the
  // answer (the page's own replay of the roster at a join, or a frame from
  // before a quick rejoin) or on another connection (before a renewal, or
  // across a reconnect) is never this connection's.
  private lastPresence: { readonly doc: VoicePresence; readonly connection: number } | null = null;
  // Counts connections: a new room, a reconnect, a drop, a leave and a join
  // each begin another.
  private connection = 0;
  // The person's joined_at as the last document given showed it, whoever's
  // connection it was; and, to the millisecond, those of connections this
  // page has ended. A listing presence still shows from one of those is not
  // the next connection's, even in the same second.
  private seenListing: string | null = null;
  private retired: readonly string[] = [];
  // ending holds one timer per watched publisher whose stream presence showed
  // gone before it had listed this person (follow): the watch ends when the
  // timer fires, unless this person's room goes first, a renewal, when the
  // stream is waited for as any other that went with its room (drop).
  private readonly ending = new Map<number, unknown>();
  // Who else holds a camera claim, from presence, and the elements the call
  // view plays cameras into: handed to every new connection.
  private cameraClaims: ReadonlySet<number> = new Set();
  private readonly cameraViews = new Map<number, HTMLVideoElement>();
  private selfView: HTMLVideoElement | null = null;
  private shareSelfView: HTMLVideoElement | null = null;
  // Numbers the camera's operations (on, off, a switch, and every new
  // capture or stop, however it came): a switch's outcome counts only while
  // nothing newer has happened to the camera.
  private cameraOps = 0;
  // Whether the call view opens once the button's capture is given.
  private openOnCapture = false;
  // Whether the video is shown on this page now (showVideo): false in the
  // phone layout outside the Voice view.
  private videoShown = true;
  // Whether the page is hidden on a phone for the microphone (muteHidden,
  // until pageShown; issue #2877).
  private hiddenOnPhone = false;
  // Counts the page being hidden on a phone (pageHidden), so that a start
  // still choosing its camera can tell it was hidden meanwhile.
  private hides = 0;
  // The gate's changes, carried out one after another: a press's wait for its
  // answer, then a release's report. talk numbers the run of them a
  // connection makes (a drop abandons it); edge counts the gate's changes, so
  // that a press released while it waited does not open the track.
  private steps: Promise<void> = Promise.resolve();
  private talk = 0;
  private edge = 0;
  // Whether a switch of microphone is under way, and which: the gate is
  // blocked meanwhile, and only the last one's outcome counts.
  private switching = false;
  private switches = 0;
  // The permission to publish the microphone (issue #3565): whether this
  // connection has it now, and whether the microphone is away for want of it,
  // which is what the state calls listen only. The two differ while it is
  // being published again (returnMicrophone). withdrawals counts the times it
  // was taken away, and returningOn is the room it is being published on.
  private micAllowed = true;
  private micAway = false;
  private withdrawals = 0;
  private returningOn: Room | null = null;
  // Whether a moderator muted the person for everyone here (setServerMuted).
  private serverMuted = false;
  // Whether a report conchd does not take may be let go of: the press it is
  // about ended with the permission, and nothing was pressed since.
  private reportsExcused = false;
  private readonly processing: ProcessingStore;
  private readonly modes: ModeStore | null;
  // Numbers the changes of output: only the last one's refusal counts.
  private outputTurn = 0;
  // The desktop's screen companion (issue #1581): what it listens to (main's
  // end of it, the native deafen), whether it is being left by this client,
  // and the act that asked for it to be joined, carried out once connected.
  private companionOffs: (() => void)[] = [];
  // companionLeaving is the attempt number of the leave that owns the busy
  // gate, null when none does: only that leave clears it, so a superseded one
  // waking up cannot reopen the gate under the leave that took over.
  private companionLeaving: number | null = null;
  // Counts joins, so the tail of a leave ends only the companion it left, not
  // one joined while its room was closing.
  private joins = 0;
  // The join of this stay (issue #3879): the press of Join it began with, as
  // conchd knows it. admitted is whether conchd has given it a session: every
  // later request for one is a rejoin, which never takes voice from a device
  // the person joined with since. Until then the press itself is asked again.
  // displaced is whether LiveKit put this connection out for another one.
  private joinId: string | null = null;
  private admitted = false;
  private displaced = false;
  // The question whether that join is still current, while this connection
  // waits for the answer: it is made anew without a press, and sends nothing
  // yet. asking outlives the wait (standingWait).
  private unsettled: { readonly done: Promise<void>; readonly go: () => void } | null = null;
  private asking: object | null = null;
  private standingTimers: unknown[] = [];
  // Counts the times LiveKit's connection was lost for a moment.
  private outages = 0;
  private afterConnect: 'share' | null = null;
  // What the last companion grant said of sharing on this desktop. It is kept
  // here and put in the state (companionShareUnavailable) only once a Share
  // has been tried, so a Watch alone never shows the note.
  private grantUnavailable: CompanionShareUnavailable | null = null;
  // Whether this companion was joined by a Share click, so that its grant is
  // the answer to that click. A companion joined by a Watch holds a grant that
  // may be old by the time Share is clicked: a portal started since is not
  // seen in it (startShare).
  private joinedByShare = false;
  // Whether main's end of this companion was the person leaving voice, whose
  // words are about that leave and stay after it (outOfVoice).
  private endedByLeave = false;

  constructor(env: VoiceEnv, now: () => number = () => Date.now()) {
    this.env = env;
    this.now = now;
    this.online = new OnlineTries(env.whenOnline);
    this.processing = env.processing ?? memoryStore();
    this.modes = env.mode ?? null;
    this.preferredShareQuality = env.shareQuality ?? (env.companion === undefined ? defaultShareQuality : companionDefaultQuality);
    this.state = {
      ...initialVoice,
      mode: this.modes?.get() ?? initialVoice.mode,
      shareQuality: this.availableShareQuality(this.preferredShareQuality, false),
      ...this.chosen(env.microphone ?? null),
      outputSelection: env.outputSelection === true,
      output: env.output ?? null,
      releaseDelay: clampTail(env.gate?.tail ?? defaultTail),
      cameraChoice: env.camera ?? null,
    };
    this.gate = new TransmitGate(env.clock, (open) => {
      this.onGate(open);
    }, env.gate);
    this.gate.setMode(this.state.mode);
    this.share = new ScreenShare(
      { claim: (channel, quality, startedAt) => env.claimShare(channel, quality, startedAt, this.ownJoin()), release: env.stopShare },
      (share) => {
        // A socket version change during the last share applies to the next one.
        this.set({
          share,
          ...(share.kind === 'idle' ? { shareQuality: this.availableShareQuality(this.preferredShareQuality, this.state.shareQualityV3) } : {}),
          ...(share.kind === 'idle' || share.kind === 'stopping' || share.kind === 'resuming' ? { shareCaptureStalled: false } : {}),
        });
        this.settleCompanion();
      },
      env.clock,
    );
    this.camera = new CameraClient(
      { claim: (channel, startedAt) => (env.claimCamera ?? noCamera)(channel, startedAt, this.ownJoin()), release: env.stopCamera ?? (() => Promise.resolve()) },
      (camera) => {
        if (camera.kind === 'capturing' || camera.kind === 'stopping' || camera.kind === 'resuming') this.cameraOps++;
        this.set({ camera, ...this.cameraNow() });
        // The button's capture given: the call view opens. Anything else
        // that ends the start opens nothing.
        if (camera.kind !== 'capturing' && this.openOnCapture) {
          this.openOnCapture = false;
          if (camera.kind === 'claiming') this.viewVideo(true);
        }
      },
      env.clock,
      () => this.state.cameraChoice?.id ?? null,
    );
    this.reports = new ReportQueue({
      send: (state, signal) => {
        const channel = this.channel;
        return channel === null ? Promise.resolve('no_session') : env.report(channel, state, signal);
      },
      clock: env.clock,
      onEvent: (event) => {
        this.onReport(event);
      },
    });
  }

  // useSyncExternalStore's pair.
  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };
  snapshot = (): VoiceState => this.state;

  private set(patch: Partial<VoiceState>): void {
    // Each change of phase goes into the page's diagnostic ring (issue
    // #446): the state alone, never the channel or the reason's words.
    if (patch.phase !== undefined && patch.phase !== this.state.phase) record({ kind: 'voice_state', state: patch.phase });
    this.state = { ...this.state, ...patch };
    if (patch.phase !== undefined || patch.lineDown !== undefined) this.paceAwaiting();
    for (const l of [...this.listeners]) l();
  }

  // join connects to a channel's voice. Watch only connects without the
  // microphone: nothing is captured or published until useMicrophone.
  //
  // beside is for Watch only when the person's own voice is in another client
  // (the helper, the TUI): the page then connects as the viewer and never as
  // the person's own p<id>, which would knock that client out of the room.
  //
  // companion is for the desktop (issue #1581): the page then connects as the
  // person's screen companion, p<id>.screen, with the grant main hands over,
  // and never as the person (the helper is) or with a microphone.
  //
  // audio is the level meter's audio context (openAudio), made and resumed
  // by the caller inside the click, before anything else (issue #1794). A join
  // that is not made closes it.
  join(channel: string, options: { readonly watchOnly?: boolean; readonly beside?: boolean; readonly companion?: boolean; readonly audio?: AudioContext | null } = {}): void {
    const companion = options.companion === true;
    // A companion is not joined while the last one is still being left (its
    // room closing, main not yet told); the gate is only ever cleared by the
    // leave that owns it.
    if ((this.state.phase !== 'idle' && this.state.phase !== 'stopped') || (companion && this.companionLeaving !== null)) {
      closeAudio(options.audio ?? null);
      return;
    }
    // One from an earlier stay that nothing released is let go first.
    this.releaseAudio();
    this.audio = options.audio ?? null;
    this.channel = channel;
    this.joins++;
    this.joinId = newJoinId();
    this.admitted = false;
    this.displaced = false;
    this.share.setCompanion(companion);
    this.afterConnect = null;
    this.grantUnavailable = null;
    this.joinedByShare = false;
    this.endedByLeave = false;
    this.failures = 0;
    // The camera is off on joining (design §3.4): only its button turns it
    // on, and why the last one ended is not news here.
    this.camera.reset();
    // A new join is listed afresh (follow).
    this.listedSinceJoin = false;
    this.voiceUnreachable = false;
    this.newConnection();
    // Joining is the person's own choice: a microphone missing before is
    // asked for again, as chosen.
    this.set({
      phase: 'connecting',
      lineDown: false,
      channel,
      departed: null,
      besideOnLeave: false,
      why: null,
      reportNote: null,
      watchOnly: options.watchOnly === true || companion,
      viewer: !companion && options.watchOnly === true && options.beside === true,
      // Said again by the grant once connected (connect). A listen-only or
      // viewer stay before must not leave it set meanwhile: a page hidden
      // while connecting would then not be muted (issue #2877).
      listenOnly: false,
      companion,
      companionRefusal: null,
      companionShareUnavailable: null,
      ...(companion ? { shareQuality: companionQuality(this.state.shareQuality, this.state.shareQualityV3) } : {}),
      watched: new Set(),
      focusedShare: null,
      streamTracks: new Map(),
      previewPictures: new Set(),
      previewUnavailable: new Set(),
      missing: false,
      meter: true,
      playback: true,
    });
    this.muteIfHidden();
    if (companion) this.followCompanion();
    void this.connect();
  }

  // startCompanionShare is the desktop's Share button (issue #1581): the
  // companion is joined if it is not, then the share is claimed, picked and
  // published as for any share. The grant is asked of main in this call, so
  // that it follows the person's click. The order at conchd is the person's
  // own connection (the helper), the claim, then the companion's publish; a
  // companion that connects before the claim is parked by conchd until it.
  //
  // shareArm is called first, synchronously, before anything else (before the
  // join, the grant, any await): main takes the click for the grant and the
  // capture that follow. The allowance is spent even if the grant then fails;
  // a retry is a new click.
  startCompanionShare(channel: string): void {
    this.env.companion?.arm().catch(() => undefined);
    const joins = this.state.phase === 'idle' || this.state.phase === 'stopped';
    const state = this.companionReady(channel);
    // Joined by this click: the grant it asks for is the answer to it.
    if (joins && state === 'joining') this.joinedByShare = true;
    if (state === 'ready') this.startShare();
    else if (state === 'joining') this.afterConnect = 'share';
  }

  // watchCompanionStream is the desktop's Watch button: the companion is
  // joined if it is not, and the publisher's share is watched on it.
  watchCompanionStream(channel: string, principal: number): void {
    if (this.companionReady(channel) !== 'busy') this.watchStream(principal, true);
  }

  // companionReady joins the companion if nothing is joined, and says where it
  // is: connected, on its way, or not available (the page is in voice some
  // other way).
  private companionReady(channel: string): 'ready' | 'joining' | 'busy' {
    const { phase, companion } = this.state;
    // The last companion is still being left (its room closing, main not yet
    // told): nothing new is joined until that tail is done.
    if (this.companionLeaving !== null) return 'busy';
    if (phase === 'idle' || phase === 'stopped') {
      this.join(channel, { companion: true });
      return 'joining';
    }
    if (!companion || this.channel !== channel) return 'busy';
    return phase === 'connected' ? 'ready' : 'joining';
  }

  // followCompanion listens for main's end of the companion and for the
  // native voice's deafen, for as long as the companion is joined.
  private followCompanion(): void {
    this.unfollowCompanion();
    const c = this.env.companion;
    if (c === undefined) return;
    this.companionOffs = [
      c.onEnd((reason) => {
        this.companionEnded(reason);
      }),
      c.onStopCapture(() => {
        void this.share.stop('left');
      }),
      c.onDeafened(() => {
        this.setDeafened(c.deafened());
      }),
    ];
    this.setDeafened(c.deafened());
  }

  private unfollowCompanion(): void {
    const offs = this.companionOffs;
    this.companionOffs = [];
    for (const off of offs) off();
  }

  // companionEnded is main ending the companion (leave, helper loss, renewal,
  // lock, suspend, sign-out, crash...): capture stops and the room is left at
  // once, in words, and nothing reconnects. Main has told conchd already.
  private companionEnded(reason: CompanionEndReason): void {
    const s = this.state;
    if (!s.companion || (s.phase !== 'connecting' && s.phase !== 'connected' && s.phase !== 'reconnecting' && s.phase !== 'unavailable')) return;
    // Someone only watching had no screen of their own to end.
    const why = reason === 'leave' && s.share.kind === 'idle' ? companionLeftWatching : companionEnds[reason];
    this.endedByLeave = reason === 'leave';
    void this.share.stop(reason === 'leave' ? 'left' : reason === 'renewal' ? 'rotated' : 'lost');
    this.drop({ kind: 'stop', why }, 'stop', reason === 'renewal', true);
  }

  // endCompanion tells main the companion is over, so that conchd is asked to
  // remove it. It never rejects.
  private endCompanion(why: CompanionPageEnd = { kind: 'left' }): Promise<void> {
    const end = this.env.companion?.end;
    return end === undefined ? Promise.resolve() : end(why).then(() => undefined, () => undefined);
  }

  // settleCompanion lets the companion go once it has nothing to do: no share
  // and no watch. It is not asked for again by itself.
  private settleCompanion(): void {
    const s = this.state;
    if (this.restartingShare || !s.companion || this.companionLeaving !== null || s.phase !== 'connected' || this.afterConnect !== null) return;
    if (s.share.kind !== 'idle' || s.watched.size > 0) return;
    void this.leaveVoice(s.companionShareUnavailable !== null);
  }

  // renamed is the channel voice is in renamed (issue #728), from the name
  // it was joined by. Nothing is left or reconnected: the room and the
  // presence socket are the channel's by id. What is asked of conchd from now
  // on (the next session, a transmit report, the share) names the new name.
  renamed(from: string, to: string): void {
    if (this.channel !== from || from === to) return;
    this.channel = to;
    this.share.renamed(to);
    this.camera.renamed(to);
    if (this.state.channel === from) this.set({ channel: to });
  }

  // useMicrophone ends watch only: the microphone is captured, published and
  // muted, as on a full join, and the talk controls work from then on.
  //
  // audio is the meter's audio context (openAudio), made first in the click
  // that asked (issue #1794): the capture is made after awaits, where iOS
  // would leave a new context suspended. Not used, it is closed.
  async useMicrophone(audio: AudioContext | null = null): Promise<void> {
    const room = this.room;
    if (!this.state.watchOnly || this.state.viewer || this.state.companion || this.state.listenOnly || this.state.phase !== 'connected' || room === null) {
      closeAudio(audio);
      return;
    }
    this.releaseAudio();
    this.audio = audio;
    const mine = this.attempt;
    const withdrawals = this.withdrawals;
    this.set({ watchOnly: false });
    this.muteIfHidden();
    try {
      await this.findChosen(room);
      if (mine !== this.attempt) return;
      room.setMicrophone(this.state.microphone?.id ?? null);
      room.setProcessing(this.state.processing);
      await room.publishMicrophone(audio);
    } catch (err: unknown) {
      // Taken away meanwhile: listen only now, and the microphone asked for
      // here is published if the permission returns (returnMicrophone).
      if (mine !== this.attempt || withdrawals !== this.withdrawals) return;
      // The connection stays: the person keeps watching, told why. A chosen
      // device that is not there is let go, as at a join.
      const name = errorName(err);
      if (this.state.microphone !== null && goneErrors.has(name)) {
        room.setMicrophone(null);
        this.set({ watchOnly: true, ...this.chosen(null), why: chosenGone });
        return;
      }
      this.set({ watchOnly: true, why: deviceReason(name, true) ?? 'The microphone could not be used' });
      return;
    }
    if (mine !== this.attempt || withdrawals !== this.withdrawals) return;
    this.set(inUseOn(room));
    this.applyBlock();
    void this.readMicrophones(mine, room);
  }

  // withdrawMicrophone is LiveKit taking away the permission to publish the
  // microphone while the connection stays (issue #3565): the room has let go
  // of the capture. The gate shuts at once, as for a mute, and only then does
  // the page say listen only, so it never says both that and sending. The
  // camera, the share and what is heard are not touched.
  private withdrawMicrophone(): void {
    this.withdrawals++;
    this.micAway = true;
    // A switch under way went with the capture; its choice is kept.
    this.switches++;
    this.switching = false;
    this.gate.setBlocked(true);
    // conchd may refuse what is still to be reported of the press just ended.
    this.reportsExcused = true;
    // While connecting nothing is shown yet: the connection says it (connect).
    const { phase } = this.state;
    if (phase !== 'connected' && phase !== 'reconnecting') return;
    this.set({ listenOnly: true, microphones: null, reportNote: null, ...nothingInUse });
  }

  // returnMicrophone publishes the microphone, muted, once LiveKit allows it
  // (again) and the connection is up. Called at each of the two; it does
  // nothing unless both hold. Only once it is published does listen only end,
  // and it opens nothing by ending: a key held needs a new press, and the open
  // microphone a pause and new speech.
  //
  // It is not tried again by itself. A microphone the browser refuses, or a
  // publish that fails, is a microphone missing: the page says why, and the
  // person's next choice of one tries again. Only where the permission or the
  // connection went meanwhile is it left to their return.
  private async returnMicrophone(mine: number, room: Room): Promise<void> {
    if (mine !== this.attempt || !this.micAway || !this.micAllowed || this.state.phase !== 'connected' || this.returningOn === room) return;
    // Nothing was being used: listen only ends, and that is all.
    if (this.state.watchOnly || this.state.missing) {
      this.micAway = false;
      this.set({ listenOnly: false });
      void this.readMicrophones(mine, room);
      return;
    }
    const { withdrawals, connection } = this;
    this.returningOn = room;
    await this.findChosen(room);
    if (mine !== this.attempt) return;
    const microphone = this.state.microphone?.id ?? null;
    const processing = this.state.processing;
    room.setMicrophone(microphone);
    room.setProcessing(processing);
    let failure: { readonly err: unknown } | null = null;
    try {
      await room.publishMicrophone();
    } catch (err: unknown) {
      failure = { err };
    }
    if (mine !== this.attempt) return;
    this.returningOn = null;
    // Taken away meanwhile, or failed across a reconnect: begun again if the
    // permission and the connection are already back, else once they are.
    if (withdrawals !== this.withdrawals || (failure !== null && connection !== this.connection)) {
      void this.returnMicrophone(mine, room);
      return;
    }
    this.micAway = false;
    this.set({
      listenOnly: false,
      ...(failure === null ? inUseOn(room) : { missing: true, ...nothingInUse, why: deviceReason(errorName(failure.err)) ?? 'The microphone could not be used' }),
    });
    this.muteIfHidden();
    this.gate.awaitPause();
    this.applyBlock();
    // Chosen again meanwhile, as at a join (connect).
    const now = this.state.microphone?.id ?? null;
    if (failure === null && (now !== microphone || this.state.processing !== processing)) void this.switchTo(room, now);
    void this.readMicrophones(mine, room);
  }

  // chooseMicrophone chooses the microphone: a device listed, or null for the
  // system default. The choice is kept for every later connection. In voice
  // with the microphone, the capture moves to it at once, with the gate shut
  // and blocked until it has: a press held across the switch ends, and
  // nothing is sent until a new one. A switch that fails leaves the
  // microphone missing, with the reason. The device is captured with the
  // voice processing chosen for it. Chosen while connecting, it is captured
  // once connected (connect).
  async chooseMicrophone(choice: Microphone | null): Promise<void> {
    this.set(this.chosen(choice));
    const room = this.room;
    const s = this.state;
    if (room === null || s.watchOnly || s.listenOnly || (s.phase !== 'connected' && s.phase !== 'reconnecting')) return;
    await this.switchTo(room, choice?.id ?? null);
  }

  // setProcessing turns the browser's voice processing on or off for the
  // microphone chosen, and keeps that for the device. In voice with the
  // microphone captured, the same device is captured again at once, as by a
  // switch: the gate is shut and blocked until it has been. A microphone
  // missing is not captured: the choice is used once one is chosen.
  async setProcessing(on: boolean): Promise<void> {
    const chosen = this.state.microphone;
    this.processing.set(chosen?.id ?? null, on);
    this.set({ processing: on });
    const room = this.room;
    const s = this.state;
    if (room === null || s.watchOnly || s.listenOnly || s.missing || (s.phase !== 'connected' && s.phase !== 'reconnecting')) return;
    await this.switchTo(room, chosen?.id ?? null);
  }

  // switchTo captures the microphone again, on the device given and with the
  // voice processing chosen, with the gate shut and blocked until it has.
  // Only the last switch's outcome counts.
  private async switchTo(room: Room, choice: string | null): Promise<void> {
    const mine = this.attempt;
    const turn = ++this.switches;
    this.switching = true;
    this.applyBlock();
    // What the old capture said of its processing is not the new one's.
    this.set({ reported: null });
    room.setProcessing(this.state.processing);
    let failure: unknown = null;
    try {
      await room.switchMicrophone(choice);
    } catch (err: unknown) {
      failure = err;
    }
    if (turn !== this.switches) return;
    this.switching = false;
    if (mine !== this.attempt) return;
    if (failure === null) this.set({ missing: false, why: null, ...inUseOn(room) });
    else this.set({ missing: true, ...nothingInUse, why: deviceReason(errorName(failure)) ?? 'The microphone could not be used' });
    this.applyBlock();
    void this.readMicrophones(mine, room);
  }

  // chosen is a microphone chosen, with the voice processing chosen for it.
  private chosen(microphone: Microphone | null): Pick<VoiceState, 'microphone' | 'processing'> {
    return { microphone, processing: this.processing.get(microphone?.id ?? null) };
  }

  // findChosen finds the microphone chosen among those listed, before it is
  // captured: a choice whose id is no longer listed takes the id of the one
  // device listed under its name. With none, or more than one, it stays as
  // it is, and its capture fails. The list is read without asking for any
  // device, so a browser that does not name its devices yet finds nothing.
  private async findChosen(room: Room): Promise<void> {
    const chosen = this.state.microphone;
    if (chosen === null) return;
    const list = await room.microphones().catch(() => null);
    if (list === null || this.state.microphone !== chosen) return;
    const found = findDevice(list, chosen);
    if (found === null || found.id === chosen.id) return;
    // Its voice processing goes with it to the new id.
    this.processing.set(found.id, this.processing.get(chosen.id));
    this.set(this.chosen(found));
  }

  // readMicrophones reads the list of microphones and the device in use,
  // while this page uses its microphone: never in watch only or listen only.
  // The outputs are read at the same times, in watch only and listen only
  // too: sound plays there as well.
  private async readMicrophones(mine: number, room: Room): Promise<void> {
    void this.readOutputs(mine, room);
    if (this.state.watchOnly || this.state.listenOnly) return;
    const microphones = await room.microphones().catch(() => null);
    if (mine !== this.attempt) return;
    this.set({ microphones, ...(this.state.missing ? nothingInUse : inUseOn(room)) });
  }

  // chooseOutput chooses the speakers: an output listed, or null for the
  // system default. The choice is kept for every later connection. In voice,
  // every voice moves there at once; one the browser refuses leaves sound
  // where it was, and the page says so.
  async chooseOutput(choice: Output | null): Promise<void> {
    const before = this.state.output;
    const turn = ++this.outputTurn;
    this.set({ output: choice, outputNote: null });
    const room = this.room;
    if (room === null || !this.state.outputSelection) return;
    try {
      await room.switchOutput(choice?.id ?? '');
    } catch {
      if (turn !== this.outputTurn || room !== this.room) return;
      this.set({ output: before, outputNote: outputRefused(choice, before) });
    }
  }

  // findOutput finds the output chosen among those listed: by its id, or,
  // if that is no longer listed, the one output listed under its name. It is
  // null if neither is listed. While the browser names no output it cannot
  // be told, and is taken as it is.
  private findOutput(list: readonly Output[] | null, chosen: Output): Output | null {
    return list === null || list.length === 0 ? chosen : findDevice(list, chosen);
  }

  // applyOutput hands the output chosen to a new room before it connects,
  // found by its name if its id has changed. One not listed, or refused, is
  // let go: the room plays on the system default, and the page says so.
  private async applyOutput(room: Room): Promise<void> {
    const chosen = this.state.output;
    if (chosen === null) return;
    const found = this.findOutput(await room.outputs().catch(() => null), chosen);
    // Chosen again meanwhile: chooseOutput handed that to this room.
    if (this.state.output !== chosen) return;
    if (found !== null) {
      try {
        await room.switchOutput(found.id);
        if (this.state.output === chosen) this.set({ output: found });
        return;
      } catch {
        // Let go, below.
      }
    }
    if (this.state.output === chosen) this.set({ output: null, outputNote: outputRefused(chosen, null) });
  }

  // readOutputs reads the outputs the browser lists, and finds the output
  // chosen among them again: the browser may name its outputs only once the
  // microphone is allowed, and give them new ids then. One under a new id
  // is played on by that id; one no longer listed is let go.
  private async readOutputs(mine: number, room: Room): Promise<void> {
    if (!this.state.outputSelection) return;
    const outputs = await room.outputs().catch(() => null);
    if (mine !== this.attempt) return;
    this.set({ outputs });
    const chosen = this.state.output;
    if (chosen === null) return;
    const found = this.findOutput(outputs, chosen);
    if (found !== null && found.id === chosen.id) {
      if (found.label !== chosen.label) this.set({ output: found });
      return;
    }
    const turn = ++this.outputTurn;
    this.set(found === null ? { output: null, outputNote: outputRefused(chosen, null) } : { output: found });
    try {
      await room.switchOutput(found?.id ?? '');
    } catch {
      if (turn !== this.outputTurn || mine !== this.attempt || found === null) return;
      this.set({ output: null, outputNote: outputRefused(found, null) });
    }
  }

  // startShare shares a screen into the room this page is connected to.
  startShare(): void {
    const channel = this.channel;
    const room = this.room;
    if (this.state.phase !== 'connected' || channel === null || room === null) return;
    const unavailable = this.state.companion ? this.grantUnavailable : null;
    if (unavailable !== null && this.joinedByShare) {
      // The grant this Share asked for said this desktop cannot share: no
      // picker is opened. The companion goes if nothing is watched; the note
      // is the state's, and is said now because a Share was tried.
      this.set({ companionShareUnavailable: unavailable });
      this.settleCompanion();
      return;
    }
    if (unavailable === null) {
      void this.share.start(channel, room, this.state.shareQuality);
      return;
    }
    // The companion is live from a Watch, whose grant said this desktop cannot
    // share: that was then, and a portal started since is not seen in it. The
    // attempt goes ahead (the arm of this click is out already), and the words
    // are said only if the pick is refused; a share that starts clears them.
    void this.share.start(channel, room, this.state.shareQuality).then(() => {
      if (this.channel !== channel || this.room !== room || this.grantUnavailable !== unavailable) return;
      const share = this.state.share;
      if (share.kind === 'idle' && share.cause === 'denied') {
        this.set({ companionShareUnavailable: unavailable });
        this.settleCompanion();
      } else if (share.kind !== 'idle') this.grantUnavailable = null;
    });
  }

  private availableShareQuality(asked: ShareQuality, v3: boolean): ShareQuality {
    // Older servers have neither 480p nor 1440p. On both platforms, fall back
    // to 720p or 1080p respectively at the chosen rate, including 720p at 60
    // fps for a saved 480p at 60 fps (#2591).
    if (!v3 && extendedResolution(asked.resolution)) asked = { resolution: asked.resolution === '480p' ? '720p' : '1080p', frameRate: asked.frameRate };
    if (this.env.companion !== undefined) return companionQuality(asked, v3);
    return asked.resolution === 'auto' ? { resolution: 'auto', frameRate: autoFrameRate } : asked;
  }

  // A quality choice applies to the next picker, and to a live capture and
  // its sender without ending the publication; once the capture has it, conchd
  // is told, for the others' label (share.ts changeQuality). The local choice
  // is kept even if this browser cannot apply it to the track already open,
  // and then conchd is not told: the stream did not change.
  async setShareQuality(asked: ShareQuality): Promise<void> {
    // A new choice replaces any note an earlier choice left (it is about that
    // choice, not this one); the note comes back only if this one fails too.
    if (this.state.why === shareQualityRefusedNote || this.state.why === qualityLaterNote) this.set({ why: null });
    // The desktop uses its available choices, carrying the saved rate over
    // for a server fallback. Choices outside that list, including Auto, use
    // its default of Source at 60 fps.
    // The browser's Auto is always 30 fps (Q10 on #1614), whatever rate was
    // left on the choice.
    const quality = this.availableShareQuality(asked, this.state.shareQualityV3);
    this.preferredShareQuality = quality;
    this.env.keepShareQuality?.(quality);
    this.set({ shareQuality: quality });
    try {
      await this.room?.setShareQuality(quality);
    } catch {
      if (this.state.shareQuality === quality) this.set({ why: shareQualityRefusedNote });
      return;
    }
    const answer = await this.share.changeQuality(quality);
    if (answer === 'later' && this.state.shareQuality === quality) this.set({ why: qualityLaterNote });
  }

  diagnosticsSources(): readonly DiagnosticsSource[] {
    return this.room?.diagnosticsSources?.() ?? [];
  }

  readShareStats(direction: ShareDirection, principal?: number): Promise<ShareSample | null> {
    return this.room?.readShareStats(direction, principal).catch(() => null) ?? Promise.resolve(null);
  }

  stopShare(): void {
    void this.share.stop('self');
  }

  // The person's restart gets a fresh portal pick through the ordinary start
  // path. Keep an otherwise idle companion joined between stop and start.
  async restartShare(): Promise<void> {
    if (this.restartingShare || this.state.share.kind !== 'sharing') return;
    this.restartingShare = true;
    const room = this.room;
    const attempt = this.attempt;
    this.env.companion?.arm().catch(() => undefined);
    try {
      await this.share.stop('self');
      if (room === this.room && attempt === this.attempt) this.startShare();
    } finally {
      this.restartingShare = false;
      this.settleCompanion();
    }
  }

  // ---- the camera

  // startCamera is the camera button, and nothing else: it turns the camera
  // on in the room this page is connected to, with the microphone, and opens
  // the call view. The camera chosen is found again by its name if its id has
  // changed, and only if exactly one camera carries it; one not found is not
  // connected, and no other camera is taken.
  //
  // The profile (phone or desktop, design §7.5) is the capture's, chosen here
  // as it starts and kept for its switches and publish.
  async startCamera(profile: CameraProfile = 'desktop'): Promise<void> {
    const channel = this.channel;
    const room = this.room;
    const s = this.state;
    if (s.phase !== 'connected' || s.watchOnly || (s.listenOnly && !this.serverMuted) || channel === null || room === null) return;
    if (s.camera.kind !== 'off' && s.camera.kind !== 'failed') return;
    const mine = this.attempt;
    const hides = this.hides;
    const choice = await this.cameraToUse();
    if (mine !== this.attempt || room !== this.room) return;
    // The page was hidden on a phone while the camera was being chosen: the
    // start ends here, with nothing captured.
    if (hides !== this.hides) return;
    if (choice === false) {
      // The camera chosen is not connected: said, through the camera's own
      // state, and nothing is captured.
      this.camera.fail('not_connected');
      return;
    }
    // The call view opens once the browser gave the capture (O8): a camera
    // refused opens nothing.
    this.openOnCapture = true;
    await this.camera.start(channel, room, choice, profile);
    if (mine !== this.attempt || room !== this.room) return;
    void this.readCameras(mine, room);
  }

  // cameraToUse is the camera to capture: the one chosen, found again by its
  // name if its id has changed and exactly one camera carries it (N7); null
  // for none chosen (the browser's own choice); or false for a choice that is
  // not connected, when nothing is to be captured: never another camera.
  async cameraToUse(): Promise<string | null | false> {
    const room = this.room;
    const chosen = this.state.cameraChoice;
    if (chosen === null) return null;
    const list = room === null ? null : await room.cameras().catch(() => null);
    if (this.state.cameraChoice !== chosen) return this.state.cameraChoice?.id ?? null;
    if (list !== null) this.set({ cameras: list });
    const found = findCamera(list, chosen);
    if (found === null) return false;
    if (found.id !== chosen.id) this.set({ cameraChoice: found });
    return found.id;
  }

  // stopCamera is the camera button, off: the capture stops, and conchd is
  // told, naming the claim.
  stopCamera(): Promise<void> {
    this.cameraOps++;
    return this.camera.stop('self');
  }

  // pageHidden is the page going out of sight in the phone layout (the
  // caller decides that: phone.ts, at the moment the event fires): the camera
  // ends as the button ends it, at any step of its start, and the capture is
  // released with a DELETE naming the claim. Nothing restarts it when the
  // page shows again: only the button does. The desktop layout never calls
  // it (O9).
  pageHidden(): void {
    this.hides++;
    if (!cameraOn(this.state.camera)) return;
    void this.stopCamera();
  }

  // muteHidden is the page going out of sight on a touch phone (the caller
  // decides that: phoneHide.ts onTouchPhone, so that a mouse-only narrow
  // desktop window is not muted on every tab switch): the open microphone is muted
  // (issue #2877). A phone browser out of sight is no longer the person's to
  // watch, and push to talk already shuts on the same event (lost). It stays
  // muted when the page shows again, until the person unmutes. Push to talk
  // is left as lost leaves it. The desktop app (env.companion) is never muted
  // here: its voice is the helper's.
  //
  // The page stays hidden until pageShown: whatever makes the open
  // microphone live meanwhile (a join, its connection, Use microphone, the
  // mode set to open) mutes it then, with the reason (muteIfHidden).
  muteHidden(): void {
    this.hiddenOnPhone = true;
    this.muteIfHidden();
  }

  // pageShown is the page in sight again: nothing is unmuted, and nothing
  // later is muted for the hide.
  pageShown(): void {
    this.hiddenOnPhone = false;
  }

  // muteIfHidden mutes the open microphone, with the reason, while the page
  // is hidden on a phone (muteHidden).
  private muteIfHidden(): void {
    if (!this.hiddenOnPhone || this.env.companion !== undefined || !mutesOnHide(this.state)) return;
    this.setMuted(true);
    this.set({ mutedOnHide: true });
  }

  // chooseCamera chooses the camera, kept for every later capture. While the
  // camera is on, its capture moves to the camera chosen, exactly; a move
  // that fails stops the camera, and no other camera is taken.
  async chooseCamera(choice: Camera): Promise<void> {
    this.set({ cameraChoice: choice });
    // Until the camera is published, its own start moves the capture to the
    // choice, read afresh before the grant and before the publish
    // (camera.ts follow): a second switch here would race it.
    if (beforePublish.has(this.state.camera.kind)) return;
    const room = this.room;
    if (room === null || room.cameraTrack() === 'none') return;
    // A switch answers for the capture it moved: once the camera was turned
    // off, on again, or moved again, its outcome is not the camera's now.
    const turn = ++this.cameraOps;
    try {
      await room.switchCamera(choice.id);
    } catch {
      if (room !== this.room || turn !== this.cameraOps) return;
      // The camera chosen could not be had: stopped and released, and no
      // other camera is taken.
      this.camera.ended('not_connected');
      return;
    }
    if (room !== this.room || turn !== this.cameraOps) return;
    this.set(this.cameraNow());
  }

  // viewVideo shows the call view, or closes it: the room's cameras are
  // received only while it is shown.
  viewVideo(on: boolean): void {
    this.room?.setViewing(on);
    this.set(on ? { viewing: true } : { viewing: false, cameraTracks: noCameraTracks });
  }

  // showVideo is whether the video is shown here now: the phone layout
  // outside the Voice view shows none, and every camera is let go there
  // while the person's choice to view (viewVideo) is kept. The person's own
  // camera is not touched: it keeps sending.
  showVideo(on: boolean): void {
    this.videoShown = on;
    this.room?.setShown(on);
  }

  // attachCamera plays a person's camera into a tile, on this connection and
  // on every one after it; attachSelf plays this page's own.
  attachCamera(principal: number, el: HTMLVideoElement | null): void {
    if (el === null) this.cameraViews.delete(principal);
    else this.cameraViews.set(principal, el);
    this.room?.attachCamera(principal, el);
  }

  attachSelf(el: HTMLVideoElement | null): void {
    this.selfView = el;
    this.room?.attachSelf(el);
  }

  // shareSurface says what this page's screen capture is of, for the sharer's
  // title (#2197), or null when there is none or the browser does not say.
  shareSurface(): ShareSurface | null {
    return this.room?.shareSurface() ?? null;
  }

  // attachShareSelf plays the sharer's own screen into the preview, on this
  // connection and every one after it (#2197).
  attachShareSelf(el: HTMLVideoElement | null): void {
    this.shareSelfView = el;
    this.room?.attachShareSelf(el);
  }

  // refreshCameras reads the cameras the browser lists again: after the
  // camera test was allowed, the browser names them.
  refreshCameras(): void {
    const room = this.room;
    if (room !== null) void this.readCameras(this.attempt, room);
  }

  // readCameras reads the cameras the browser lists, and the device in use.
  // The camera chosen is found again by its name when its id is no longer
  // listed and exactly one camera carries it (N7); one not found stays
  // chosen, and the picker says it is not connected.
  private async readCameras(mine: number, room: Room): Promise<void> {
    const cameras = await room.cameras().catch(() => null);
    if (mine !== this.attempt || room !== this.room) return;
    const chosen = this.state.cameraChoice;
    const found = chosen === null || cameras === null ? null : findCamera(cameras, chosen);
    this.set({ cameras, ...(found !== null && found.id !== chosen?.id ? { cameraChoice: found } : {}), ...this.cameraNow() });
  }

  // cameraNow is what the local track says: whether it is captured or
  // published, and on which device. A capture held between connections is
  // captured.
  private cameraNow(): Pick<VoiceState, 'cameraTrack' | 'cameraInUse'> {
    const room = this.room;
    const track = room?.cameraTrack() ?? 'none';
    if (track === 'none' && this.camera.holdsKept()) return { cameraTrack: 'captured', cameraInUse: null };
    return { cameraTrack: track, cameraInUse: room?.cameraInUse() ?? null };
  }

  // watchStream subscribes to one publisher's share, picture and sound, or
  // lets it go, without changing any other watch (voice-multi-share.md §7.1,
  // #1509). This person's own stream is never watched here: they have the
  // screen.
  watchStream(principal: number, on: boolean): void {
    if (on && principal === this.me) return;
    this.endAwaiting(principal);
    const watched = new Set(this.state.watched);
    if (on) watched.add(principal);
    else watched.delete(principal);
    const focusedShare = !on && this.state.focusedShare === principal ? null : this.state.focusedShare;
    this.watches(watched, focusedShare);
  }

  // focusShare selects one watched stream for the stage, its layer sized to
  // its tile rather than held to 720p or the lowest, or clears that choice;
  // an unwatched publisher is never selected (#1509).
  focusShare(principal: number | null): void {
    const focusedShare = principal !== null && this.state.watched.has(principal) ? principal : null;
    if (focusedShare === this.state.focusedShare) return;
    this.watches(this.state.watched, focusedShare);
  }

  // switchStream is the phone's one-stream watch: every other watch ends and
  // the chosen publisher becomes watched and focused, picture and sound
  // together, in one step (voice-multi-share.md §7.1 phone layout).
  switchStream(principal: number): void {
    if (principal === this.me) return;
    for (const other of this.state.watched) if (other !== principal) this.endAwaiting(other);
    this.endAwaiting(principal);
    this.watches(new Set([principal]), principal);
  }

  // watches sets what this page watches and which stream is focused, on the
  // connection and in the state; a stream no longer watched loses its tracks.
  // A stream watched from its preview has its picture already (issue #2556):
  // the subscription is kept, so no new arrival tells it, and without one
  // its player would wait for a picture it plays. Its sound, if any, is told
  // when it arrives.
  private watches(watched: ReadonlySet<number>, focusedShare: number | null): void {
    const streamTracks = new Map([...this.state.streamTracks].filter(([principal]) => watched.has(principal)));
    for (const principal of watched) {
      if (!streamTracks.has(principal) && this.state.previewPictures.has(principal)) streamTracks.set(principal, { video: true, audio: false });
    }
    this.room?.setWatches(watched, focusedShare);
    this.set({ watched, focusedShare, streamTracks });
    this.settleCompanion();
  }

  // previewStream starts or stops one stream tile's live preview (issue
  // #2556): its picture alone, at the preview layer. It refuses a preview
  // beyond maxPreviews running at once, and this person's own stream, and
  // answers whether the preview runs. A watched stream's tile is its player,
  // not a preview; its preview is let go by the tile.
  previewStream(principal: number, on: boolean): boolean {
    if (on === this.previews.has(principal)) return on;
    if (on && (principal === this.me || this.previews.size >= maxPreviews)) return false;
    const previews = new Set(this.previews);
    if (on) previews.add(principal);
    else previews.delete(principal);
    this.previews = previews;
    this.room?.setPreviews?.(previews);
    if (!on && this.state.previewPictures.has(principal)) {
      const previewPictures = new Set(this.state.previewPictures);
      previewPictures.delete(principal);
      this.set({ previewPictures });
    }
    return on;
  }

  // attachPreview plays one previewed publisher's picture into its tile, on
  // this connection and every one after it. A preview has no sound.
  attachPreview(principal: number, el: HTMLVideoElement | null): void {
    if (el === null) this.previewSinks.delete(principal);
    else this.previewSinks.set(principal, el);
    this.room?.attachPreview?.(principal, el);
  }

  // attachStream plays one watched publisher into its tile, on this connection
  // and every one after it, independently of every other tile (#1509).
  attachStream(principal: number, sink: ShareSink | null): void {
    if (sink === null) this.streamSinks.delete(principal);
    else this.streamSinks.set(principal, sink);
    this.room?.attachStream(principal, sink);
  }

  // presence reconciles each document from the voice socket or the read
  // after a 1008 close: every live sharer,
  // whether this person still holds their own share, and, in this person's own
  // document alone, why the server ended their last share (#1509).
  // The read uses v2 even on a v3 server. Pass the socket schema for a frame
  // or when replaying the last socket version, and null to reconcile only.
  presence(p: VoicePresence, socketSchema: VoicePresence['schema'] | null): void {
    const roster = occupants(p);
    this.remoteSilenced = new Set(roster.filter((person) => !person.transmitting && (person.muted || person.deafened)).map((person) => person.principal));
    this.set({ speaking: this.speakingNow() });
    const streams = sharers(p);
    const mine = streams.find((s) => s.principal === this.me);
    // A document without this person at all is no word about their share: a full
    // reconnect takes the connection out of the room for a moment (issue #3876).
    const here = this.me === null || roster.some((o) => o.principal === this.me);
    this.share.presence(mine !== undefined ? 'me' : streams.length === 0 ? 'none' : 'other', p.share_ended, mine?.startedAt, p.available && here);

    // Keep the claimed quality during a share and record the negotiated
    // version for the next one.
    const v3 = socketSchema === voicePresenceV3Schema;
    if (socketSchema !== null && v3 !== this.state.shareQualityV3) {
      const share = this.state.share.kind;
      const active = share !== 'idle' && share !== 'stopping';
      this.set({
        shareQualityV3: v3,
        ...(active ? {} : { shareQuality: this.availableShareQuality(this.preferredShareQuality, v3) }),
      });
    }
    // Why this person's camera claim ended, if it did; and who else holds
    // one, whose cameras alone are received.
    this.camera.presence(p.camera_ended);
    const holders = cameraHolders(p);
    if (this.me !== null) holders.delete(this.me);
    this.cameraClaims = holders;
    this.room?.setCameras(holders);
    this.follow(new Map(streams.map((s) => [s.principal, s.startedAt])), new Set(roster.map((o) => o.principal)), p.available);
    const listed = this.me === null || this.state.companion ? undefined : roster.find((o) => o.principal === this.me);
    if (listed !== undefined) this.seenListing = listed.joinedAt;
    const answered = this.room?.joinedAt?.() !== undefined && this.state.phase !== 'reconnecting';
    this.lastPresence = answered ? { doc: p, connection: this.connection } : null;
    this.recordListing();
  }

  // presenceLost is the presence socket closing, conchd out of reach or
  // restarting: the share is told, for why it ends (issue #3825).
  presenceLost(): void {
    this.share.presenceLost();
  }

  // newConnection begins another connection (issue #2681): nothing read on
  // the last one is this one's listing, and the listing presence last showed
  // for the person, if it was theirs here, belongs to a connection that has
  // ended, or to another device, and is never named as this page's.
  private newConnection(): void {
    this.connection++;
    this.ownListing = null;
    this.lastPresence = null;
    if (this.seenListing !== null && !this.retired.includes(this.seenListing)) this.retired = [...this.retired, this.seenListing].slice(-8);
    this.seenListing = null;
  }

  // recordListing reads this person's listing from the last presence
  // document. Presence shows one connection per person. LiveKit gives this
  // room its own join to the millisecond, so that is what is recorded, and
  // never an older listing of the same second (issue #2762): one the page
  // reconnected from, or a tab it displaced. A newer listing is another
  // connection, and records none. From a LiveKit without the milliseconds the
  // listing is this room's when its join falls in the room's second. Checked
  // again at the leave, with the room's other connections (issue #2681). Only
  // while connected: during a reconnect the room's list of other connections is
  // empty, and its join second may be the previous connection's. The document
  // that first lists the person often comes while the page is still
  // connecting (the room is joined, the microphone not yet published), and
  // nothing follows it until something changes: so it is read again when the
  // join becomes connected. Not after a reconnect: what was read before it
  // may be the previous connection's, and the next frame records it afresh.
  private recordListing(): void {
    const kept = this.lastPresence;
    const p = kept !== null && kept.connection === this.connection ? kept.doc : null;
    const own = p === null || this.state.companion || this.me === null || this.state.phase !== 'connected' ? undefined : occupants(p).find((o) => o.principal === this.me);
    const ms = this.room?.joinedAtMs?.();
    if (ms !== undefined) {
      this.ownListing = p !== null && own !== undefined && Date.parse(own.joinedAt) <= ms ? { channel: p.channel_id, joinedAt: new Date(ms).toISOString() } : null;
      return;
    }
    const second = this.room?.joinedAt?.();
    this.ownListing = p !== null && own !== undefined && !this.retired.includes(own.joinedAt) && second !== undefined && joinedIn(own.joinedAt, second) ? { channel: p.channel_id, joinedAt: own.joinedAt } : null;
  }

  // follow keeps each watch on its publisher's stream, as the old single
  // watch did for the room's one share. A watched stream gone while this
  // person and its sharer are still listed in the room has ended, now. If its
  // sharer is not listed, they left, or a full reconnect has their connection
  // out of the room for a moment: it ends after handoffLimit if they are not
  // back with that same stream (issue #3876). One gone with this person (the
  // room was renewed, and everyone left it) is waited for: the same publisher's stream coming
  // back is watched as before. A stream that is back ends the wait for it, and
  // another publisher's never takes its place (voice-multi-share.md §7.1).
  //
  // A person not yet listed since joining is absent from presence either way
  // (issue #1930): conchd lists a page only once a pass has seen it, up to
  // about 1.5 s after it connected. So presence alone does not say whether a
  // stream gone then stopped or went with a renewed room, and LiveKit does: a
  // renewal disconnects this person's room (room_deleted), and a stop leaves
  // it connected. LiveKit's own track and participant events cannot settle it
  // at once, since a deleted room may end its publishers before this
  // person. The watch is held as ending (endingLimit): this room going within
  // that keeps it, waited for (drop); otherwise it ends. The same publisher
  // sharing again while this room stayed is a new share after a stop: the
  // watch ends then, and nothing is watched unasked. Listed meanwhile, the
  // stream still gone, the watch ends at once.
  //
  // A conchd that cannot reach LiveKit (available is false) shows nobody, which
  // is no word about a stream that may go on between LiveKit and this page
  // (issue #3857). It is waited for, and while this page's own connection is up
  // the wait has no end (paceAwaiting): the next document from a conchd that
  // reaches LiveKit decides. That wait ends the watch as soon as this person is
  // listed without the stream (issue #3825). With LiveKit reached, everyone
  // gone is a renewal, even if this page's own connection then ends as lost and
  // not as room_deleted.
  private follow(live: ReadonlyMap<number, string | undefined>, here: ReadonlySet<number>, available: boolean): void {
    const listed = this.me !== null && here.has(this.me);
    if (listed) this.listedSinceJoin = true;
    this.voiceUnreachable = !available;
    this.paceAwaiting();
    for (const principal of [...this.state.watched]) {
      if (this.ending.has(principal)) {
        if (listed || live.has(principal)) this.watchStream(principal, false);
      } else if (live.has(principal)) {
        if (this.absent.has(principal) && live.get(principal) !== this.streamStarts.get(principal)) this.watchStream(principal, false);
        else this.endAwaiting(principal);
      }
      else if (this.awaiting.has(principal)) {
        if (listed && !this.renewedFor.has(principal)) this.watchStream(principal, false);
      } else if (listed && !here.has(principal)) this.holdAbsent(principal);
      else if (listed) this.watchStream(principal, false);
      else if (!this.listedSinceJoin && !this.cannotTell()) this.holdEnding(principal, available);
      else this.awaitShare(principal, available);
    }
    for (const [principal, startedAt] of live) this.streamStarts.set(principal, startedAt);
  }

  // holdEnding ends one watch after endingLimit, unless a renewal takes this
  // person's room first (follow, drop).
  private holdEnding(principal: number, renewed: boolean): void {
    if (this.ending.has(principal)) return;
    if (renewed) this.renewedFor.add(principal);
    this.ending.set(principal, this.env.clock.setTimeout(() => {
      this.ending.delete(principal);
      this.renewedFor.delete(principal);
      this.watchStream(principal, false);
    }, endingLimit));
  }

  // holdAbsent ends one watch after handoffLimit (follow).
  private holdAbsent(principal: number): void {
    if (this.absent.has(principal)) return;
    this.absent.set(principal, this.env.clock.setTimeout(() => {
      this.watchStream(principal, false);
    }, handoffLimit));
  }

  // awaitShare waits for the same publisher's watched share that went with its
  // room; the timer ends that watch alone if it does not return (#1509).
  // renewed: LiveKit deleted the room, as conchd does when it renews one, or
  // presence showed it empty (follow).
  private awaitShare(principal: number, renewed = false): void {
    // The longer wait takes over from the short one.
    if (this.absent.has(principal)) this.endAwaiting(principal);
    if (renewed) this.renewedFor.add(principal);
    if (this.awaiting.has(principal)) return;
    this.awaiting.set(principal, this.cannotTell() ? null : this.awaitTimer(principal));
  }

  private awaitTimer(principal: number): unknown {
    return this.env.clock.setTimeout(() => {
      this.awaiting.delete(principal);
      this.renewedFor.delete(principal);
      this.watchStream(principal, false);
    }, resumeLimit);
  }

  // cannotTell is whether nothing says if a watched stream is over: conchd
  // cannot reach LiveKit, and this page's own connection to it is up.
  private cannotTell(): boolean {
    return this.voiceUnreachable && this.state.phase === 'connected' && !this.state.lineDown;
  }

  // paceAwaiting stops the clock of every wait while nothing can tell whether
  // the stream came back, and starts it again, from the beginning, once
  // something can.
  private paceAwaiting(): void {
    const still = this.cannotTell();
    for (const [principal, timer] of [...this.awaiting]) {
      if (still && timer !== null) {
        this.env.clock.clearTimeout(timer);
        this.awaiting.set(principal, null);
      } else if (!still && timer === null) this.awaiting.set(principal, this.awaitTimer(principal));
    }
  }

  // endAwaiting ends the wait for one publisher's stream, or for every one,
  // and an ending watch's timer with it (follow).
  private endAwaiting(principal?: number): void {
    if (principal === undefined) this.renewedFor.clear();
    else this.renewedFor.delete(principal);
    for (const held of [this.awaiting, this.ending, this.absent]) {
      if (principal === undefined) {
        for (const timer of held.values()) if (timer !== null) this.env.clock.clearTimeout(timer);
        held.clear();
        continue;
      }
      const timer = held.get(principal);
      if (timer != null) this.env.clock.clearTimeout(timer);
      held.delete(principal);
    }
  }

  // leave shuts the gate, lets the last report go, and disconnects.
  // removed is conchd saying, on the presence socket, that a moderator put
  // this person out of voice (close 1008 `voice_removed`, issue #1409). They
  // are still a member, so the client stops with why rather than asking for
  // the next session, which conchd would grant: nothing rejoins by itself,
  // and a deliberate join works at once. Out of voice already, nothing to do.
  removed(why: string): void {
    if (this.state.phase === 'idle' || this.state.phase === 'stopped') return;
    this.drop({ kind: 'stop', why }, 'stop');
  }

  async leave(): Promise<void> {
    return this.leaveVoice(false);
  }

  // leaveVoice is leave; keepNote is the companion settling after a Share it
  // could not make on a desktop that cannot share, whose note stays to be
  // read. A person leaving voice clears it.
  private async leaveVoice(keepNote: boolean, why: CompanionPageEnd = { kind: 'left' }): Promise<void> {
    const mine = ++this.attempt;
    // What the leave names as departed is read as it is asked for, while the
    // room is as the person saw it (issue #2681): the drain below takes the
    // connection's events no more, and a reconnect during it, which empties
    // the room's list of other connections, would go unseen. A companion is
    // never the person presence lists, so its leave names no departure.
    const leaving = this.room;
    const me = this.me;
    const besideOnLeave = !this.state.companion && me !== null && leaving !== null &&
      [`p${String(me)}`, `p${String(me)}.view`].some((identity) => leaving.hasRemoteParticipant?.(identity) === true);
    const listing = this.ownListing;
    const joinedAt = leaving?.joinedAt?.();
    // The listing is this connection's only if it still has the second
    // LiveKit gives this room: a reconnect since then is another connection.
    const departed: Listing | null = this.state.companion || besideOnLeave || this.state.phase !== 'connected' || listing === null || joinedAt === undefined || !joinedIn(listing.joinedAt, joinedAt) ? null : listing;
    // Stop reporting presence before the controls or the room are torn down.
    if (this.state.participantSid !== undefined) this.set({ participantSid: undefined });
    const companion = this.state.companion;
    if (companion) this.companionLeaving = mine;
    this.afterConnect = null;
    this.clearTimers();
    this.gate.setBlocked(true);
    // Leaving ends the camera first: the capture stops and conchd is told,
    // naming the claim, before anything else. Then the share: it is stopped
    // and conchd is told, while the connection and the credential are still
    // there.
    const camera = this.camera.stop('left');
    const sharing = this.share.stop('left');
    // The release's `stopped` is queued once its mute is done.
    await this.within(this.steps, leaveDrain);
    await this.reports.drain(leaveDrain);
    await sharing;
    await camera;
    if (mine !== this.attempt) {
      // Taken over (dropped, or left again): this tail will not run. The gate
      // is cleared only if this leave still owns it: a later leave that took
      // it over keeps it until its own tail is done.
      if (companion && this.companionLeaving === mine) this.companionLeaving = null;
      return;
    }
    this.talk++;
    this.steps = Promise.resolve();
    this.reports.reset();
    const room = this.room;
    const left = this.channel;
    const viewer = this.state.viewer;
    this.newConnection();
    this.room = null;
    this.channel = null;
    // The room's close starts here, before the page says it is out of voice,
    // so that the LiveKit leave is already on its way when "Join voice"
    // shows, and a page closed from now on still has it sent (issue #1764;
    // LiveKitVoiceRoom.close starts its disconnect at once). It is awaited,
    // bounded, below. "Join voice" still does not mean LiveKit has been told.
    const closing = room !== null ? room.close().catch(() => undefined) : null;
    // The context goes after the room's close has started: the room lets go of
    // its tap on it first.
    this.releaseAudio();
    this.endAwaiting();
    this.listedSinceJoin = false;
    this.voiceUnreachable = false;
    this.streamSinks.clear();
    // Nobody's camera is received out of voice; the next join reads presence.
    this.cameraClaims = new Set();
    this.remoteSilenced = new Set();
    this.switching = false;
    this.forgetSpeakers();
    this.set({
      phase: 'idle',
      lineDown: false,
      channel: null,
      departed: departed === null ? null : { ...departed, leftAt: this.now() },
      besideOnLeave,
      why: null,
      talking: false,
      transmitting: false,
      level: 0,
      speaking: new Set(),
      reportNote: null,
      companion: false,
      companionRefusal: null,
      ...(keepNote ? {} : { companionShareUnavailable: null }),
      watched: new Set(),
      focusedShare: null,
      streamTracks: new Map(),
      previewPictures: new Set(),
      previewUnavailable: new Set(),
      microphones: null,
      ...nothingInUse,
      missing: false,
      meter: true,
      playback: true,
      outputs: null,
      outputNote: null,
      viewing: false,
      cameraTracks: noCameraTracks,
      cameras: null,
      cameraTrack: 'none',
      cameraInUse: null,
    });
    // Bounded, so that a close that never settles cannot keep the gate shut.
    if (closing !== null) await this.within(closing, leaveDrain);
    // The viewer is removed from the room as the page goes; a refusal is not
    // news, since its token lives seconds and the room drops it anyway.
    const remove = this.env.removeViewer;
    if (viewer && left !== null && remove !== undefined) await remove(left).catch(() => undefined);
    // The room is left before main is asked to remove the companion.
    // The join gate is shut until here, so this is the companion this leave
    // ended, and main's record of it is always ended, whoever else woke up.
    if (companion) {
      this.unfollowCompanion();
      await this.within(this.endCompanion(why), leaveDrain);
      if (this.companionLeaving === mine) this.companionLeaving = null;
    }
  }

  setMode(mode: GateMode): void {
    this.gate.setMode(mode);
    this.modes?.set(mode);
    this.set({ mode });
    this.muteIfHidden();
  }

  setMuted(muted: boolean): void {
    // An unmute is the person's click, which proves the page is in sight:
    // the hide is over even if its shown event never came (issue #2877).
    if (!muted) this.hiddenOnPhone = false;
    if (muted) {
      this.localSpeaking = false;
      this.transmittingNow = false;
    }
    this.set(muted ? { muted, mutedOnHide: false, transmitting: false, speaking: this.speakingNow() } : { muted, mutedOnHide: false });
    this.applyBlock();
  }

  // setServerMuted is a moderator's mute of the person for everyone (issue
  // #3609), as the page learnt it from presence. LiveKit has shut the
  // microphone by itself (withdrawMicrophone); the gate stays shut here too, so
  // that nothing says it sends before both agree. The mute is of the microphone
  // alone, so a camera may still be turned on (startCamera). Its end opens
  // nothing: that takes a new press, or a pause and new speech.
  setServerMuted(muted: boolean): void {
    if (muted === this.serverMuted) return;
    this.serverMuted = muted;
    if (!muted) this.gate.awaitPause();
    this.applyBlock();
  }

  // startAudio is the tap on "Tap to hear the channel": the room is asked
  // synchronously, inside the click, which is the gesture the browser wants.
  // Success is told by the room's playback event (which clears the state);
  // a refusal leaves it, and is kept in the diagnostics ring by its name.
  startAudio(): void {
    const room = this.room;
    if (room === null) return;
    const mine = this.attempt;
    room.startAudio().catch((err: unknown) => {
      const name = errorName(err);
      if (mine === this.attempt && typeof name === 'string') record({ kind: 'device_error', name });
    });
  }

  setDeafened(deafened: boolean): void {
    this.room?.setDeafened(deafened);
    if (deafened) {
      this.localSpeaking = false;
      this.transmittingNow = false;
    }
    this.set(deafened ? { deafened, transmitting: false, speaking: this.speakingNow() } : { deafened });
    this.applyBlock();
  }

  // setVolumes sets how loud this page plays each person, 0 to 1, whoever is
  // not among them at 1: on this connection at once, and on every one after it.
  // volumes.ts decides them all, and nothing else calls this.
  setVolumes(volumes: ReadonlyMap<number, number>): void {
    const before = this.state.volumes;
    const changed = [...new Set([...before.keys(), ...volumes.keys()])].filter((id) => (before.get(id) ?? 1) !== (volumes.get(id) ?? 1));
    if (changed.length === 0) return;
    for (const principal of changed) this.room?.setVolume(principal, volumes.get(principal) ?? 1);
    this.set({ volumes: new Map(volumes) });
  }

  setThreshold(threshold: number): void {
    this.gate.setThreshold(threshold);
    this.set({ threshold });
  }

  // setReleaseDelay sets how long the gate stays open after the key comes
  // up, from 0 to 2 s: from the next release on.
  setReleaseDelay(ms: number): void {
    this.gate.setTail(ms);
    this.set({ releaseDelay: this.gate.releaseDelay });
  }

  press(): void {
    this.gate.press();
  }

  release(): void {
    this.gate.release();
  }

  // lost is losing focus or visibility. In push to talk it shuts the gate at
  // once, with no release delay (issue #965): the delay can be 2 s, and
  // whoever switched window is not talking to the room any more. A press
  // still waiting for its answer never opens the track. The open microphone
  // goes on, as it does in a tab out of sight, except on a touch phone,
  // where the page hidden mutes it (muteHidden, issue #2877).
  lost(): void {
    this.gate.lost();
  }

  dispose(): void {
    void this.leave();
    this.listeners.clear();
  }

  // releaseAudio closes the meter's audio context, once: the field is cleared
  // first, so a leave and a stop that both get here close it one time.
  private releaseAudio(): void {
    const audio = this.audio;
    this.audio = null;
    closeAudio(audio);
  }

  private applyBlock(): void {
    const s = this.state;
    this.gate.setBlocked(s.phase !== 'connected' || s.muted || s.deafened || this.serverMuted || s.listenOnly || s.watchOnly || s.missing || this.switching);
  }

  // ownJoin is the join a claim of this page's comes from: none for the screen
  // companion and the viewer, which are beside the person's own connection.
  private ownJoin(): string | undefined {
    return this.state.companion || this.state.viewer ? undefined : (this.joinId ?? undefined);
  }

  // question asks conchd whether this page's join is still the person's current
  // one (issue #3879), for a connection LiveKit has just taken without a press.
  // It is asked only then: whoever presses Join on another device after the
  // answer connects later still, and LiveKit puts this connection out. Until
  // it is answered (settled) the page stays as in a reconnect: the gate is
  // shut, and the camera and the share are kept blanked. Without an answer in
  // standingWait it goes on, and keeps asking; the camera and the share have
  // conchd's own word to wait for, their claims.
  private question(mine: number): void {
    const ask = this.env.joinStanding;
    const join = this.ownJoin();
    if (ask === undefined || join === undefined) return;
    this.endQuestion();
    let go: () => void = () => undefined;
    const done = new Promise<void>((resolve) => {
      go = resolve;
    });
    const unsettled = { done, go };
    this.unsettled = unsettled;
    this.asking = unsettled;
    const settle = () => {
      if (this.unsettled !== unsettled) return;
      this.unsettled = null;
      go();
    };
    this.standingTimers.push(this.env.clock.setTimeout(settle, standingWait));
    const put = async () => {
      const channel = this.channel;
      if (channel === null) return;
      const standing = await this.standing(ask, channel, join);
      if (mine !== this.attempt || this.asking !== unsettled) return;
      if (standing === 'replaced') {
        this.drop({ kind: 'stop', why: movedAway }, 'displaced');
        return;
      }
      if (standing === 'none') {
        this.standingTimers.push(this.env.clock.setTimeout(() => void put(), standingAgain));
        return;
      }
      this.asking = null;
      settle();
    };
    void put();
  }

  // standing is one question, given up after standingWait.
  private standing(ask: NonNullable<VoiceEnv['joinStanding']>, channel: string, join: string): Promise<VoiceJoinStanding> {
    return new Promise((resolve) => {
      const abort = new AbortController();
      const timer = this.env.clock.setTimeout(() => {
        abort.abort();
        resolve('none');
      }, standingWait);
      const answered = (standing: VoiceJoinStanding) => {
        this.env.clock.clearTimeout(timer);
        resolve(standing);
      };
      ask(channel, join, abort.signal).then(answered, () => {
        answered('none');
      });
    });
  }

  // settled waits for the question's answer, and for that of any newer one. It
  // says whether the connection of this attempt is still the page's.
  private async settled(mine: number): Promise<boolean> {
    while (mine === this.attempt && this.unsettled !== null) await this.unsettled.done;
    return mine === this.attempt;
  }

  private endQuestion(): void {
    for (const t of this.standingTimers) this.env.clock.clearTimeout(t);
    this.standingTimers = [];
    this.asking = null;
    const unsettled = this.unsettled;
    this.unsettled = null;
    unsettled?.go();
  }

  private clearReconnectTimer(): void {
    if (this.reconnectTimer !== null) this.env.clock.clearTimeout(this.reconnectTimer);
    this.reconnectTimer = null;
  }

  private clearRetryTimer(): void {
    if (this.retryTimer !== null) this.env.clock.clearTimeout(this.retryTimer);
    this.retryTimer = null;
    this.retryOnlineOff?.();
    this.retryOnlineOff = null;
  }

  private clearTimers(): void {
    this.clearRetryTimer();
    this.endQuestion();
    for (const t of [this.reconnectTimer, this.levelTimer, this.lineTimer]) {
      if (t !== null) this.env.clock.clearTimeout(t);
    }
    this.reconnectTimer = null;
    this.levelTimer = null;
    this.lineTimer = null;
  }

  // A trace that throws must not change what a press does: it is caught here,
  // and the line is lost.
  private trace(event: string): void {
    try {
      this.env.trace?.(`${String(this.now())} ${event}`);
    } catch {
      // The trace is diagnostic only.
    }
  }

  private onGate(open: boolean): void {
    const talk = this.talk;
    const edge = ++this.edge;
    this.trace(open ? 'gate open' : 'gate shut');
    if (open) {
      this.steps = this.steps.then(() => this.opened(talk, edge));
    } else {
      // The track is muted at once, and `stopped` reported once it is.
      const muted = (this.room?.setSending(false) ?? Promise.resolve()).catch(() => undefined);
      // Observed apart, so shut waits on the mute itself and not one step later.
      void muted.then(() => {
        this.trace('track muted');
      });
      this.steps = this.steps.then(() => this.shut(talk, muted));
    }
    // Transmitting begins once the track is unmuted (opened), and ends here,
    // with the mute.
    // Your own chip goes with it: a stale speaker set must not outlive it.
    if (!open) {
      this.localSpeaking = false;
      this.transmittingNow = false;
    }
    this.set(open ? { talking: true } : { talking: false, transmitting: false, speaking: this.speakingNow() });
  }

  // forgetSpeakers drops what the last room said about who was speaking: a
  // room left, dropped, reconnecting or replaced must not lend its speakers
  // to the next press.
  private forgetSpeakers(): void {
    this.remoteSpeaking = new Set();
    this.localSpeaking = false;
    this.transmittingNow = false;
  }

  // speakingNow uses the server's transmission decision to filter stale
  // remote speaker hints during a mute or deafen. The local participant
  // counts while sending and the room reports them speaking.
  // Not by principal: another client of the same person (a viewer, a
  // companion) is a remote participant and counts as speaking.
  private speakingNow(): ReadonlySet<number> {
    const speaking = new Set(this.remoteSpeaking);
    for (const principal of this.remoteSilenced) speaking.delete(principal);
    if (this.me !== null && this.localSpeaking && this.transmittingNow) speaking.add(this.me);
    return speaking;
  }

  // opened unmutes the track at once and queues the `started` report to go
  // in parallel (issue #970), unless the gate has changed since or the
  // connection has gone. The report's answer is not waited for: one that fails
  // for good drops the connection, which mutes the track. Once the track is
  // unmuted, if the gate has not changed meanwhile, the page says it is
  // transmitting.
  private async opened(talk: number, edge: number): Promise<void> {
    if (talk !== this.talk) return;
    // A press still held: conchd is to take its reports again (issue #3565).
    if (edge === this.edge) this.reportsExcused = false;
    // Always reported, so that the `stopped` that follows a press is never
    // alone, even for one let go before the track could open.
    this.reports.push('started');
    this.trace('started reported');
    const room = this.room;
    if (edge !== this.edge || room === null) return;
    // Said when the unmute lands, however late: past reportWait the steps go
    // on without it, but the track is open once it does. Not if the gate has
    // shut, or the connection gone, meanwhile.
    await this.within(
      room.setSending(true).then(() => {
        this.trace('track unmuted');
        if (talk === this.talk && edge === this.edge && room === this.room) {
          this.transmittingNow = true;
          this.set({ transmitting: true, speaking: this.speakingNow() });
        }
      }),
      reportWait,
    );
  }

  private async shut(talk: number, muted: Promise<void>): Promise<void> {
    await this.within(muted, reportWait);
    if (talk === this.talk) {
      this.trace('stopped reported');
      this.reports.push('stopped');
    }
  }

  // within resolves when p settles, however it settles, or after ms.
  private within(p: Promise<unknown>, ms: number): Promise<void> {
    const clock = this.env.clock;
    return new Promise((resolve) => {
      const handle = clock.setTimeout(resolve, ms);
      const done = () => {
        clock.clearTimeout(handle);
        resolve();
      };
      void p.then(done, done);
    });
  }

  private onReport(event: ReportEvent): void {
    switch (event) {
      case 'ok':
        if (this.state.reportNote !== null) this.set({ reportNote: null });
        break;
      case 'retrying':
      case 'rate_limited':
        if (!this.reportsExcused) this.set({ reportNote: event });
        break;
      case 'gave_up':
      case 'no_session':
        // About a press the lost permission ended (issue #3565): nothing is
        // sent any more, so the call goes on without it.
        if (this.reportsExcused) break;
        // Drop the connection, so nothing is delivered late, and ask conchd.
        // A camera held is claimed again by name on the next connection.
        this.drop({ kind: 'new_session' }, 'keep');
        break;
      case 'unauthorized':
        this.drop({ kind: 'stop', why: 'You are signed out' }, 'stop');
        break;
    }
  }

  // drop ends the current connection and acts on `next`. roomDeleted: LiveKit
  // deleted the room, as conchd does when it renews one. camera is what the
  // end means for the camera (disconnect.ts cameraAfter); a client that stops
  // always stops it.
  //
  // The screen companion is never reconnected by itself (every grant needs the
  // person's act, and a share is not resumed in a renewed room, Q-D4-2 on
  // #1578): any end stops it, and a renewal says so. fromMain: main ended it
  // and has told conchd, so main is not told again.
  private drop(wanted: Next, camera: CameraLoss, roomDeleted = false, fromMain = false, end: CompanionPageEnd = { kind: 'dropped' }): void {
    const companion = this.state.companion;
    const next: Next = companion && wanted.kind !== 'stop' ? { kind: 'stop', why: roomDeleted ? companionEnds.renewal : companionLost } : wanted;
    const mine = ++this.attempt;
    this.newConnection();
    if (this.state.participantSid !== undefined) this.set({ participantSid: undefined });
    // The camera first, before anything else is done (S5): stopped and
    // released, or taken off this connection for the next.
    this.camera.lost(next.kind === 'stop' && camera !== 'displaced' ? 'stop' : camera);
    this.clearTimers();
    this.gate.setBlocked(true);
    // Nothing the gate asked for on this connection is carried out from here:
    // no track opens, and no `stopped` goes behind the reset.
    this.talk++;
    this.steps = Promise.resolve();
    this.reports.reset();
    // A share does not outlive its connection: the next one starts without it,
    // unless its room was renewed, when the next connection resumes it. A
    // client that stops resumes nothing.
    if (next.kind === 'stop') void this.share.stop(companion && roomDeleted ? 'rotated' : 'lost');
    else void this.share.lost(roomDeleted);
    // Every watched share goes with a deleted room and is waited for, whether
    // presence has said so yet or not (#1509).
    // So does one held as ending (follow, issue #1930): its room went before
    // the wait ran out, so its stream went with the room rather than stopped.
    if (next.kind !== 'stop') {
      for (const principal of [...this.ending.keys()]) {
        const renewed = roomDeleted || this.renewedFor.has(principal);
        this.endAwaiting(principal);
        this.awaitShare(principal, renewed);
      }
    }
    if (roomDeleted && next.kind !== 'stop') for (const principal of this.state.watched) this.awaitShare(principal, true);
    const room = this.room;
    this.room = null;
    // A switch under way goes with its connection; its choice is kept.
    this.switching = false;
    // The meter and the playback are the next room's to say: a note or a
    // button about this one's would stay up through the retry.
    this.forgetSpeakers();
    this.set({ lineDown: false, speaking: new Set(), level: 0, talking: false, transmitting: false, meter: true, playback: true, streamTracks: new Map(), previewPictures: new Set(), cameraTracks: noCameraTracks, ...nothingInUse, ...this.cameraNow() });
    if (room !== null) void room.close().catch(() => undefined);
    if (companion && !fromMain) void this.endCompanion(end);
    this.act(next, mine);
  }

  private act(requested: Next, mine: number): void {
    const next: Next = this.state.companion && requested.kind !== 'stop' ? { kind: 'stop', why: companionLost } : requested;
    switch (next.kind) {
      case 'stop':
        this.afterConnect = null;
        this.unfollowCompanion();
        this.share.abandon();
        this.camera.abandon();
        // The stay is over (a join that failed for good, or a stop): nobody is
        // left to hear with it.
        this.releaseAudio();
        this.set({
          phase: 'stopped',
          why: next.why,
          viewing: false,
          cameraTracks: noCameraTracks,
          // A stopped companion is never reconnected by itself, so a share it
          // watched would wait for its picture for ever (issue #1992): the
          // stream offers Watch again instead.
          ...(this.state.companion ? { watched: new Set<number>(), focusedShare: null, streamTracks: new Map() } : {}),
        });
        break;
      case 'new_session':
        this.set({ phase: 'connecting', why: null });
        void this.connect(mine);
        break;
      case 'retry': {
        const wait = retryDelay(this.failures++, this.env.random);
        this.set({ phase: 'unavailable', why: 'Voice is unavailable; trying again' });
        const retry = () => {
          this.clearRetryTimer();
          if (mine !== this.attempt) return;
          this.set({ phase: 'connecting' });
          void this.connect(mine);
        };
        this.retryTimer = this.env.clock.setTimeout(retry, wait);
        // As in the feed: back online ends the wait, and the backoff starts
        // over, for a network that carries nothing yet (issue #3826).
        this.retryOnlineOff = this.online.wait(() => {
          this.failures = 0;
          retry();
        });
        break;
      }
    }
  }

  private async connect(known?: number): Promise<void> {
    const mine = known ?? ++this.attempt;
    const channel = this.channel;
    if (channel === null) return;
    // Put out of voice for another connection of the person's: only a join that
    // conchd says is current comes back. Any other answer, and none, is another
    // device's place, or may be: this page stops, as it always did.
    if (this.displaced) {
      const ask = this.env.joinStanding;
      const join = this.ownJoin();
      const standing = ask === undefined || join === undefined ? 'unknown' : await this.standing(ask, channel, join);
      if (mine !== this.attempt) return;
      if (standing !== 'current') {
        this.act({ kind: 'stop', why: movedAway }, mine);
        return;
      }
      this.displaced = false;
    }
    // Read beside the session, so that a join waits for the longer of the two.
    const volumesReady = this.env.volumesReady?.();
    let session: VoiceSessionResult;
    if (this.state.companion) {
      // Only with the grant main hands over, and never a session of the
      // person's own.
      const given = await this.companionSession(channel);
      if (mine !== this.attempt) return;
      if (given.ok) this.grantUnavailable = given.shareUnavailable ?? null;
      else {
        this.set({ companionRefusal: given.error });
        this.act({ kind: 'stop', why: companionRefusals[given.error] }, mine);
        return;
      }
      session = given.session;
    } else {
      session = this.state.viewer ? await this.viewerSession(channel) : await this.ownSession(channel);
      if (mine !== this.attempt) return;
    }
    // Presence of a page that closed without leaving lingers a few seconds and
    // reads as the person's voice in another client (issue #1340). The viewer
    // grant's 409 voice_no_session says no voice of theirs is in the room, so
    // there is nobody to knock out: this is a plain Watch only after all.
    if (this.state.viewer && !session.ok && session.code === 'voice_no_session') {
      this.set({ viewer: false });
      session = await this.ownSession(channel);
      if (mine !== this.attempt) return;
    }
    const rejoined = this.admitted;
    if (!session.ok) {
      // conchd refused the next session: a camera held for it stops (S5).
      // An answer that never came is not a refusal, and is retried.
      if (session.code === 'voice_session_replaced') this.camera.lost('displaced');
      else if (session.failure !== 'network') this.camera.refused();
      this.act(this.state.viewer ? afterViewerRefusal(session) : afterRefusal(session), mine);
      return;
    }
    this.admitted = true;
    const grant = session.value.rooms.find((g) => g.audience === undefined);
    if (grant === undefined) {
      this.act({ kind: 'stop', why: 'This channel has no voice room for everyone' }, mine);
      return;
    }
    // Someone muted is never heard for a moment first (issue #3575).
    if (volumesReady !== undefined) {
      await volumesReady;
      if (mine !== this.attempt) return;
    }
    if (this.state.companion && this.notConnectingCompanion()) return;
    // The viewer's identity is p<id>.view: the person it stands for is p<id>.
    this.me = this.state.companion ? personOf(session.value.identity) : principalOf(session.value.identity.replace(/\.view$/, ''));
    const room = this.env.newRoom();
    this.room = room;
    this.newConnection();
    // A room that failed after reporting speakers must not lend them to this one.
    this.forgetSpeakers();
    // Nor which shares had no preview layer (issue #2556): the new room judges
    // every share afresh as it sees it, and tells only of a change from what
    // it has judged, so a word kept from the last would never be taken back.
    if (this.state.previewUnavailable.size > 0) this.set({ previewUnavailable: new Set() });
    if (this.state.companion) room.setCompanion?.(true);
    // A companion's connection refused by the CSP is said as such to main
    // (issue #1992), from the connect until it is made or has failed.
    let refusals: ReturnType<typeof cspRefusals> | null = null;
    const line = new CallLine(() => {
      if (mine === this.attempt) this.set({ lineDown: line.state() === 'own' });
    });
    const events: RoomEvents = {
      // LiveKit has taken the connection the SDK made anew, which may have put
      // another device of the person's out.
      onRestarted: () => {
        if (mine === this.attempt) this.question(mine);
      },
      onReconnecting: () => {
        if (mine !== this.attempt) return;
        this.outages++;
        // Nobody is heard while reconnecting; the resumed room reports afresh.
        this.forgetSpeakers();
        // The listing recorded before is not trusted across a reconnect: the
        // next frame while connected records it afresh (issue #2681). A
        // signal resume keeps the connection's joined_at, so it is not
        // retired; a document read before or during the reconnect is not
        // used.
        this.connection++;
        this.ownListing = null;
        this.lastPresence = null;
        this.set({ phase: 'reconnecting', participantSid: undefined, speaking: new Set() });
        line.reconnect(true, this.now());
        this.applyBlock();
        // A signal-only resume that escalates to a full restart reports
        // Reconnecting again: the limit runs from the first of them.
        if (this.reconnectTimer !== null) return;
        this.reconnectTimer = this.env.clock.setTimeout(() => {
          this.reconnectTimer = null;
          if (mine !== this.attempt) return;
          // The SDK did not recover in time: close it and let conchd decide.
          this.drop({ kind: 'new_session' }, 'keep', false, false, { kind: 'dropped', detail: 'reconnect-timeout' });
        }, reconnectLimit);
      },
      onReconnected: () => {
        if (mine !== this.attempt) return;
        if (this.reconnectTimer !== null) this.env.clock.clearTimeout(this.reconnectTimer);
        this.reconnectTimer = null;
        line.reconnect(false, this.now());
        const back = () => {
          this.set({ phase: 'connected', participantSid: room.participantSid?.() });
          this.applyBlock();
          void this.returnMicrophone(mine, room);
          void this.share.reconnected();
          void this.camera.reconnected();
        };
        if (this.unsettled === null) {
          back();
          return;
        }
        const { outages } = this;
        void this.settled(mine).then((ours) => {
          if (ours && outages === this.outages) back();
        });
      },
      onDisconnected: (cause) => {
        if (mine !== this.attempt) return;
        const refused = refusals?.last() ?? null;
        if (this.state.companion && refusedInsecure(refused)) {
          this.drop({ kind: 'stop', why: companionInsecure }, cameraAfter(cause), false, false, { kind: 'insecure-address', detail: refused });
          return;
        }
        // Another connection of the person's came after this one: a device they
        // moved to, or one they left behind whose SDK reconnected. conchd knows
        // which (connect). The camera and the share stop either way.
        if (cause === 'duplicate_identity' && this.env.joinStanding !== undefined && this.ownJoin() !== undefined) {
          this.displaced = true;
          this.drop({ kind: 'new_session' }, cameraAfter(cause));
          return;
        }
        this.drop(afterDisconnect(cause), cameraAfter(cause), cause === 'room_deleted', false, { kind: 'disconnected', detail: refused ?? cause });
      },
      onSpeakers: (ids, local) => {
        if (mine !== this.attempt) return;
        // LiveKit reports the local participant from its own microphone
        // level, muted track or not: you are speaking only while sending.
        this.remoteSpeaking = new Set(ids);
        this.localSpeaking = local;
        this.set({ speaking: this.speakingNow() });
      },
      onScreenStalled: (stalled) => {
        if (mine !== this.attempt) return;
        this.set({ shareCaptureStalled: stalled });
      },
      onScreenEnded: (cause) => {
        if (mine !== this.attempt) return;
        this.share.ended(cause);
      },
      // Each stream's arrived tracks are its own tile's: one stream's never
      // stands for another's, and a stream no longer watched has none.
      onStreamTracks: (principal, tracks) => {
        if (mine !== this.attempt) return;
        const streamTracks = new Map(this.state.streamTracks);
        if (this.state.watched.has(principal)) streamTracks.set(principal, tracks);
        else streamTracks.delete(principal);
        // A preview's picture, for its tile (issue #2556).
        const previewPictures = new Set(this.state.previewPictures);
        if (this.previews.has(principal) && tracks.video) previewPictures.add(principal);
        else previewPictures.delete(principal);
        this.set({ streamTracks, previewPictures });
      },
      onPreviewUnavailable: (principal, unavailable) => {
        if (mine !== this.attempt) return;
        if (unavailable === this.state.previewUnavailable.has(principal)) return;
        const previewUnavailable = new Set(this.state.previewUnavailable);
        if (unavailable) previewUnavailable.add(principal);
        else previewUnavailable.delete(principal);
        this.set({ previewUnavailable });
      },
      onMicrophoneLost: () => {
        if (mine !== this.attempt) return;
        this.set({ missing: true, ...nothingInUse });
        this.applyBlock();
        void this.readMicrophones(mine, room);
      },
      onMicrophonePermission: (allowed) => {
        if (mine !== this.attempt || this.state.companion || this.state.viewer) return;
        this.micAllowed = allowed;
        if (allowed) void this.returnMicrophone(mine, room);
        else this.withdrawMicrophone();
      },
      onMeter: (available, name) => {
        if (mine !== this.attempt) return;
        // Said by the error's name alone, as a device's error is (record keeps
        // only a name of the shape of an error's).
        if (!available && typeof name === 'string') record({ kind: 'device_error', name });
        if (available !== this.state.meter) this.set({ meter: available });
        // Nothing feeds the gate's level once the meter is gone: an open
        // microphone that was talking would stay open. It is shut.
        if (!available && this.state.mode === 'open') this.gate.shut();
      },
      onPlayback: (canPlay) => {
        if (mine !== this.attempt) return;
        if (canPlay !== this.state.playback) this.set({ playback: canPlay });
      },
      onDevicesChanged: () => {
        if (mine !== this.attempt) return;
        void this.readMicrophones(mine, room);
        void this.readCameras(mine, room);
      },
      onOutputMoved: (id) => {
        if (mine !== this.attempt) return;
        // Named from the list read before: the output moved to was in it.
        const now = id === '' ? null : (this.state.outputs?.find((o) => o.id === id) ?? { id, label: 'another output' });
        this.outputTurn++;
        this.set({ output: now, outputNote: outputMoved(now) });
      },
      onCameraEnded: (cause) => {
        if (mine !== this.attempt) return;
        this.camera.ended(cause);
        this.set(this.cameraNow());
        void this.readCameras(mine, room);
      },
      onScreenInterrupted: () => {
        if (mine === this.attempt) this.share.reconnecting();
      },
      onCameraInterrupted: () => {
        if (mine === this.attempt) this.camera.interrupted();
      },
      onCameraChanged: () => {
        if (mine !== this.attempt) return;
        this.set(this.cameraNow());
      },
      onCameraTracks: (principals) => {
        if (mine !== this.attempt) return;
        this.set({ cameraTracks: new Set(principals) });
      },
    };
    // What a share needs is set before connecting, so that a track that
    // arrives with the connection already finds it.
    room.setWatches(this.state.watched, this.state.focusedShare);
    for (const [principal, sink] of this.streamSinks) room.attachStream(principal, sink);
    room.setPreviews?.(this.previews);
    for (const [principal, el] of this.previewSinks) room.attachPreview?.(principal, el);
    // No capture on a new room, so this only records the choice synchronously.
    void room.setShareQuality(this.state.shareQuality).catch(() => undefined);
    // So is what the call view receives, and where it plays.
    room.setCameras(this.cameraClaims);
    room.setViewing(this.state.viewing);
    room.setShown(this.videoShown);
    room.attachSelf(this.selfView);
    room.attachShareSelf(this.shareSelfView);
    for (const [principal, el] of this.cameraViews) room.attachCamera(principal, el);
    // So is each person's volume, so that nobody is heard at full volume
    // first.
    for (const [principal, volume] of this.state.volumes) room.setVolume(principal, volume);
    // So are the speakers chosen, so that no voice plays elsewhere first.
    if (this.state.outputSelection && this.state.output !== null) {
      await this.applyOutput(room);
      if (mine !== this.attempt) return;
    }
    // So is deafen, so that a voice attached while connecting is muted from
    // the first. It is not set again after the connection: a change made
    // meanwhile reaches this room through setDeafened.
    room.setDeafened(this.state.deafened);
    // So is the microphone chosen, found by its name if its id has changed.
    // A microphone missing is not captured at all: the connection is made
    // without it, until the person chooses one.
    const publish = grant.can_publish && !this.state.watchOnly;
    // From here LiveKit's word on the permission is followed (issue #3565).
    this.micAllowed = grant.can_publish;
    this.micAway = !grant.can_publish;
    this.reportsExcused = false;
    if (publish && !this.state.missing) {
      await this.findChosen(room);
      // Left or dropped meanwhile: whoever did closed this room.
      if (mine !== this.attempt) return;
    }
    const microphone = this.state.microphone?.id ?? null;
    room.setMicrophone(microphone);
    const processing = this.state.processing;
    room.setProcessing(processing);
    if (this.state.companion) refusals = cspRefusals();
    try {
      await room.connect(session.value.livekit_url, grant.token, grant.room, publish && !this.state.missing, events, this.audio);
    } catch (err: unknown) {
      const refused = refusals?.last() ?? null;
      refusals?.stop();
      // A microphone refused or missing is said by the error's name alone.
      const name = errorName(err);
      if (typeof name === 'string' && deviceErrors.has(name)) record({ kind: 'device_error', name });
      if (mine !== this.attempt) return;
      // A new attempt number first: closing a room that had joined before the
      // microphone failed fires its Disconnected, which must not act again
      // (it would turn a stop into a retry).
      const next = ++this.attempt;
      // A Reconnecting the failed room reported first armed a give-up that is
      // this attempt's no longer: left standing, it would stop the next
      // attempt's Reconnecting from arming its own.
      this.clearReconnectTimer();
      void room.close().catch(() => undefined);
      this.room = null;
      // Whoever the failed room said was speaking is not heard now.
      this.forgetSpeakers();
      this.set({ speaking: new Set() });
      // A microphone that cannot be had stops: the next attempt is the
      // person's own Join voice or Watch only. Anything else is retried. The
      // device chosen not being there is said as such, and the choice is let
      // go, so the next Join voice uses the system default. It is the device
      // the room was given that is gone: a newer choice made while
      // connecting is a different device, and is kept (issue #677).
      if (publish && this.state.microphone !== null && goneErrors.has(name)) {
        if (this.state.microphone.id !== microphone) {
          this.act({ kind: 'stop', why: earlierGone }, next);
          return;
        }
        this.set(this.chosen(null));
        this.act({ kind: 'stop', why: chosenGone }, next);
        return;
      }
      const why = deviceReason(name);
      // A companion that cannot connect is over: main is told, and the next
      // grant is the person's next act.
      if (this.state.companion && refusedInsecure(refused)) {
        void this.endCompanion({ kind: 'insecure-address', detail: refused });
        this.act({ kind: 'stop', why: companionInsecure }, next);
        return;
      }
      if (this.state.companion) {
        const detail = refused ?? pageEndDetail(err);
        void this.endCompanion(detail === undefined ? { kind: 'connect-failed' } : { kind: 'connect-failed', detail });
      }
      this.act(why === null ? { kind: 'retry' } : { kind: 'stop', why }, next);
      return;
    }
    refusals?.connected();
    if (mine !== this.attempt) {
      void room.close().catch(() => undefined);
      return;
    }
    // A rejoin is made without a press, like the SDK's own reconnect.
    if (rejoined) this.question(mine);
    if (this.unsettled !== null && !(await this.settled(mine))) return;
    this.connectedAt = this.now();
    this.set({ phase: this.reconnectTimer === null ? 'connected' : 'reconnecting', participantSid: room.participantSid?.(), why: null, listenOnly: this.micAway, ...inUseOn(room) });
    this.muteIfHidden();
    this.recordListing();
    this.applyBlock();
    // The microphone chosen, or its voice processing, changed while
    // connecting: the capture may have been made as it was, so it is made
    // again as it is now (issue #669 for the device).
    const now = this.state.microphone?.id ?? null;
    if (publish && !this.micAway && !this.state.missing && (now !== microphone || this.state.processing !== processing)) void this.switchTo(room, now);
    // Taken away and given back while connecting: published now.
    void this.returnMicrophone(mine, room);
    void this.readMicrophones(mine, room);
    // The companion never touches a camera.
    if (!this.state.companion) void this.readCameras(mine, room);
    this.watchLevel(mine, room);
    this.watchLine(mine, room, line);
    this.share.connected(channel, room);
    this.camera.connected(channel, room);
    // A companion that connected with nothing left to do (a watch undone, or a
    // share ended, while it was connecting) does not hold the slot.
    this.settleCompanion();
    // The act that joined the companion, carried out now that it is up.
    if (this.afterConnect === 'share') {
      this.afterConnect = null;
      this.startShare();
    }
    // A connection that lasts starts the retry wait over.
    this.env.clock.setTimeout(() => {
      if (mine === this.attempt && this.now() - this.connectedAt >= healthyAfter) this.failures = 0;
    }, healthyAfter);
  }

  // ownSession asks for the person's own session: for the press of Join that
  // began this stay, until conchd has given it one, and then as a rejoin.
  private ownSession(channel: string): Promise<VoiceSessionResult> {
    return this.env.createSession(channel, { ...(this.joinId === null ? {} : { join_id: this.joinId }), ...(this.admitted ? { rejoin: true } : {}) });
  }

  // viewerSession asks for the viewer grant and shapes it as a session, so
  // that connecting is one path: the same room, a token that publishes
  // nothing. The page never asks for the person's own session on this path.
  private async viewerSession(channel: string): Promise<VoiceSessionResult> {
    const ask = this.env.createViewer;
    if (ask === undefined) return { ok: false, failure: 'invalid' };
    const viewer = await ask(channel);
    if (!viewer.ok) return viewer;
    const v = viewer.value;
    return { ok: true, value: { livekit_url: v.livekit_url, identity: v.identity, rooms: [{ room: v.room, token: v.token, can_publish: false, expires_at: v.expires_at }] } };
  }

  // notConnectingCompanion stops a companion before its connection where that
  // connection could do nothing (issue #1992), and says whether it did. A
  // Share whose grant says this desktop cannot share (Windows has no capture
  // yet), with nothing watched, leaves at once with that note: no room is
  // joined only to be left, and the note is not overtaken by a connection's
  // failure. Main is told why, for its log. (A LiveKit address the window's
  // CSP refuses is said once the CSP has refused it: refusedInsecure.)
  private notConnectingCompanion(): boolean {
    const unavailable = this.grantUnavailable;
    if (unavailable !== null && this.joinedByShare && this.afterConnect === 'share' && this.state.watched.size === 0) {
      this.set({ companionShareUnavailable: unavailable });
      void this.leaveVoice(true, { kind: 'cannot-share', detail: unavailable });
      return true;
    }
    return false;
  }

  // outOfVoice is the person's voice ending (the desktop's helper left the
  // channel, issue #1992). A companion that ended before that leave has
  // nothing more to say: its words were about a voice that is over, and would
  // stay in the dock after it. The words main's end gave for the leave itself
  // are kept, and a companion still live is main's to end.
  outOfVoice(): void {
    const s = this.state;
    if ((s.phase !== 'idle' && s.phase !== 'stopped') || this.endedByLeave) return;
    this.share.forget();
    if (s.phase === 'idle' && s.why === null && s.companionRefusal === null && s.companionShareUnavailable === null) return;
    this.set({ phase: 'idle', why: null, companion: false, companionRefusal: null, companionShareUnavailable: null });
  }

  // companionSession asks main for the companion's grant and shapes it as a
  // session, so that connecting is one path. The grant names no room (main
  // does not hand it over) and the companion publishes a screen only: the
  // microphone is never asked for (join makes it watch only).
  private async companionSession(channel: string): Promise<{ readonly ok: true; readonly session: VoiceSessionResult; readonly shareUnavailable?: CompanionShareUnavailable } | { readonly ok: false; readonly error: CompanionGrantError }> {
    const ask = this.env.companion?.grant;
    if (ask === undefined) return { ok: false, error: 'failed' };
    let answer: CompanionGrantResult;
    try {
      answer = await ask(channel);
    } catch {
      return { ok: false, error: 'failed' };
    }
    if (!answer.ok) return answer;
    const g = answer.grant;
    return {
      ok: true,
      ...(answer.shareUnavailable === undefined ? {} : { shareUnavailable: answer.shareUnavailable }),
      session: { ok: true, value: { livekit_url: g.livekitUrl, identity: g.identity, rooms: [{ room: '', token: g.token, can_publish: true, expires_at: g.expiresAt }] } },
    };
  }

  // watchLine looks at the way to LiveKit once a second, as a private call
  // does (issue #3823). Nothing is asked of the other people's sound: a silent
  // room says nothing of the line.
  private watchLine(mine: number, room: Room, line: CallLine): void {
    const look = () => {
      if (mine !== this.attempt) return;
      line.look({ path: room.path?.() ?? null, heard: null }, this.now());
      this.lineTimer = this.env.clock.setTimeout(look, lineEvery);
    };
    this.lineTimer = this.env.clock.setTimeout(look, lineEvery);
  }

  private watchLevel(mine: number, room: Room): void {
    let reads = 0;
    const tick = () => {
      if (mine !== this.attempt) return;
      const raw = room.level();
      // No meter, no voice detection: the open microphone's gate stays shut
      // (push to talk does not read the level).
      if (this.state.meter) this.gate.level(raw);
      // Quantised, and told every meterEvery ms, so a meter does not
      // re-render the page at every read.
      if (++reads * levelEvery >= meterEvery) {
        reads = 0;
        const level = Math.round(raw * 20) / 20;
        if (level !== this.state.level) this.set({ level });
      }
      this.levelTimer = this.env.clock.setTimeout(tick, levelEvery);
    };
    this.levelTimer = this.env.clock.setTimeout(tick, levelEvery);
  }
}
