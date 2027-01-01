// The room, on @livekit/react-native 3.1.0 and livekit-client 2.22.3: the
// RoomPort of controller.ts. This is the only file that imports the SDK's room
// (and logging.ts the SDK's loggers); the logic never sees it.
//
// What it follows from the browser's web/src/voice/sdk.ts:
//  - nothing is subscribed but by choice: wanted() (logic/subscribe.ts) says
//    yes to microphones, and to a camera only from a claim holder while the
//    Voice view is open and shown (camera/policy.ts, M4-D);
//  - the microphone is muted before it is published and the publication again
//    after (logic/mic.ts publishMicrophone, #501), and a mic unmuted by anyone
//    else while the gate is shut is muted again;
//  - a deafened phone plays nothing: remote audio tracks go to volume 0;
//  - the microphone's permission can go and come back during the call
//    (logic/microphone.ts, #3610): the capture is let go of, and published anew.
// What it does differently: the SDK's audio session is told NOT to manage audio
// focus. The Kotlin module owns focus so that its loss reaches the lifecycle
// (ConchVoiceModule.kt). The SDK still sets the call audio mode and routes.
import { AudioSession, type AndroidAudioTypeOptions } from '@livekit/react-native';
import {
  ConnectionState,
  DisconnectReason,
  LocalAudioTrack,
  type Participant,
  type RemoteTrack,
  type RemoteTrackPublication,
  Room,
  RoomEvent,
  type RemoteVideoTrack,
  Track,
  TrackEvent,
  createLocalAudioTrack,
} from 'livekit-client';
import { CallAudio } from '../logic/callAudio';
import type { DisconnectCause } from '../logic/disconnect';
import type { Mutable } from '../logic/mic';
import { RoomMicrophone, type MicTrack } from '../logic/microphone';
import type { TrackKind, TrackSource } from '../logic/subscribe';
import { LiveKitCamera } from './camera/capture';
import { noCameras, principalOf, wantTrack, type CameraWants } from './camera/policy';
import type { RoomEvents, RoomPort } from './controller';
import { keepRecording, sampled } from './native';

const audioOptions: AndroidAudioTypeOptions = {
  // The Kotlin module owns focus (see the header).
  manageAudioFocus: false,
  audioMode: 'inCommunication',
  audioFocusMode: 'gain',
  audioStreamType: 'voiceCall',
  audioAttributesUsageType: 'voiceCommunication',
  audioAttributesContentType: 'speech',
  forceHandleAudioRouting: true,
};

// startAudio configures and starts the SDK's audio session: the call mode and
// the routing between earpiece, speaker, wired and Bluetooth.
export async function startAudio(): Promise<void> {
  await AudioSession.configureAudio({
    android: { preferredOutputList: ['bluetooth', 'headset', 'speaker', 'earpiece'], audioTypeOptions: audioOptions },
  });
  await AudioSession.startAudioSession();
}

export async function stopAudio(): Promise<void> {
  await AudioSession.stopAudioSession();
}

// The phone has one call audio, and connections can overlap (callAudio.ts).
const callAudio = new CallAudio({ start: startAudio, stop: stopAudio });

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

function sourceOf(source: Track.Source): TrackSource {
  switch (source) {
    case Track.Source.Microphone:
      return 'microphone';
    case Track.Source.Camera:
      return 'camera';
    case Track.Source.ScreenShare:
      return 'screen_share';
    case Track.Source.ScreenShareAudio:
      return 'screen_share_audio';
    default:
      return 'unknown';
  }
}

// LiveKit's own number for the microphone in a participant's permission
// (livekit.TrackSource.MICROPHONE in its protocol), which the SDK does not
// export.
const protoMicrophone = 2;

// A captured microphone, for logic/microphone.ts.
class Captured implements MicTrack {
  constructor(readonly raw: LocalAudioTrack) {}
  mute = async (): Promise<void> => void (await this.raw.mute());
  unmute = async (): Promise<void> => void (await this.raw.unmute());
  stop = (): void => {
    this.raw.stop();
  };
}

export interface LiveKitRoomOptions {
  // The local microphone track, when there is one, for the level probe.
  readonly onMicrophone: (track: LocalAudioTrack | null) => void;
  // The cameras received, by principal, whenever they change.
  readonly onCameras: (tracks: ReadonlyMap<number, RemoteVideoTrack>) => void;
}

export class LiveKitRoom implements RoomPort {
  private readonly room = new Room({ adaptiveStream: true, dynacast: true });
  private readonly options: LiveKitRoomOptions;
  private microphone: RoomMicrophone<Captured> | null = null;
  private deafened = false;
  private closed = false;
  private events: RoomEvents | null = null;
  readonly camera: LiveKitCamera;
  private wants: CameraWants = noCameras;
  private readonly cameras = new Map<number, RemoteVideoTrack>();

  constructor(options: LiveKitRoomOptions) {
    this.options = options;
    this.camera = new LiveKitCamera(this.room, () => this.events);
  }

  async connect(url: string, token: string, publish: boolean, events: RoomEvents): Promise<void> {
    this.events = events;
    // Left while the audio was starting: nobody is to be let in (#3711).
    if (!(await callAudio.start(this))) throw new Error('closed');
    const room = this.room;
    const microphone = this.newMicrophone(publish, events);
    this.microphone = microphone;
    room
      .on(RoomEvent.Connected, events.onConnected)
      .on(RoomEvent.Reconnecting, events.onReconnecting)
      .on(RoomEvent.Reconnected, () => {
        this.subscribeAll();
        events.onReconnected();
        this.microphonePermission();
        microphone.reconnected();
      })
      .on(RoomEvent.ParticipantPermissionsChanged, (_before: unknown, participant: Participant) => {
        if (participant === room.localParticipant) this.microphonePermission();
      })
      .on(RoomEvent.LocalTrackUnpublished, (pub: { track?: unknown }) => {
        microphone.unpublished((track) => track.raw === pub.track);
      })
      .on(RoomEvent.Disconnected, (reason?: DisconnectReason) => {
        events.onDisconnected(causeOf(reason));
      })
      .on(RoomEvent.TrackPublished, (pub: RemoteTrackPublication, participant: Participant) => {
        this.choose(pub, participant.identity);
      })
      .on(RoomEvent.TrackSubscribed, (track: RemoteTrack, pub: RemoteTrackPublication, participant: Participant) => {
        if (track.kind === Track.Kind.Audio) this.volume(track);
        else if (pub.source === Track.Source.Camera) this.cameraIn(track, participant.identity);
      })
      .on(RoomEvent.TrackUnsubscribed, (track: RemoteTrack, _pub: RemoteTrackPublication, participant: Participant) => {
        this.cameraOut(track, participant.identity);
      })
      .on(RoomEvent.TrackUnmuted, (pub: { source: Track.Source }, participant: Participant) => {
        // Unmuted by someone else (the room API) while the gate is shut: muted
        // again. An unmute of our own comes with the gate open.
        if (participant === room.localParticipant && pub.source === Track.Source.Microphone) microphone.hush();
      });
    // Autosubscribe is off: tracks are asked for by wanted().
    await room.connect(url, token, { autoSubscribe: false });
    if (this.closed) return;
    this.subscribeAll();
    this.microphonePermission();
    await microphone.start();
  }

  private newMicrophone(allowed: boolean, events: RoomEvents): RoomMicrophone<Captured> {
    const room = this.room;
    return new RoomMicrophone<Captured>(
      {
        capture: async () => {
          const captured = await createLocalAudioTrack({ echoCancellation: true, noiseSuppression: true, autoGainControl: true });
          // A track the page provides: the SDK does not restart or recapture it
          // behind the gate's back.
          const track = new Captured(new LocalAudioTrack(captured.mediaStreamTrack, captured.constraints, true));
          track.raw.source = Track.Source.Microphone;
          track.raw.on(TrackEvent.Ended, () => {
            this.microphone?.ended(track);
          });
          // Told by the SDK in the same call that sets the track's enabled.
          track.raw.on(TrackEvent.Muted, () => {
            this.microphone?.muted(track, true);
          });
          track.raw.on(TrackEvent.Unmuted, () => {
            this.microphone?.muted(track, false);
          });
          return track;
        },
        publish: async (track): Promise<Mutable> => {
          const pub = await room.localParticipant.publishTrack(track.raw, { source: Track.Source.Microphone });
          return { mute: async () => void (await pub.mute()) };
        },
        unpublish: (track) => room.localParticipant.unpublishTrack(track.raw, true),
        published: (track) => [...room.localParticipant.trackPublications.values()].some((p) => p.track === track.raw),
        connected: () => room.state === ConnectionState.Connected,
        keep: keepRecording,
        restate: async (track) => {
          await track.raw.sender?.replaceTrack(track.raw.mediaStreamTrack);
        },
        sampled,
      },
      {
        onTrack: (track) => {
          this.options.onMicrophone(track === null ? null : track.raw);
        },
        onOpen: events.onMicrophoneOpen,
        onClosed: events.onMicrophoneClosed,
        onEnded: events.onMicrophoneEnded,
      },
      { setTimeout: (run, ms) => setTimeout(run, ms), clearTimeout: (handle) => { clearTimeout(handle as ReturnType<typeof setTimeout>); } },
      allowed,
    );
  }

  // microphonePermission passes on LiveKit's last word on this connection's
  // permission: an empty list of sources allows them all.
  private microphonePermission(): void {
    const p = this.room.localParticipant.permissions;
    if (p === undefined) return;
    const sources: readonly number[] = p.canPublishSources;
    this.microphone?.permission(p.canPublish && (sources.length === 0 || sources.includes(protoMicrophone)));
  }

  async setSending(sending: boolean): Promise<void> {
    await this.microphone?.setSending(sending);
  }

  listen(listening: boolean): void {
    this.microphone?.listen(listening);
  }

  prepare(preparing: boolean): void {
    this.microphone?.prepare(preparing);
  }

  setDeafened(deafened: boolean): void {
    this.deafened = deafened;
    for (const p of this.room.remoteParticipants.values()) {
      for (const pub of p.audioTrackPublications.values()) {
        if (pub.track !== undefined) this.volume(pub.track);
      }
    }
  }

  async disconnect(): Promise<void> {
    this.closed = true;
    this.camera.close();
    this.cameras.clear();
    this.options.onCameras(new Map());
    this.options.onMicrophone(null);
    const track = this.microphone?.close() ?? null;
    try {
      await this.room.disconnect(true);
    } finally {
      track?.stop();
      await callAudio.letGo(this).catch(() => undefined);
    }
  }

  private volume(track: RemoteTrack): void {
    if (track.kind !== Track.Kind.Audio) return;
    (track as unknown as { setVolume: (v: number) => void }).setVolume(this.deafened ? 0 : 1);
  }

  private subscribeAll(): void {
    if (this.room.state === ConnectionState.Disconnected) return;
    for (const p of this.room.remoteParticipants.values()) {
      for (const pub of p.trackPublications.values()) this.choose(pub, p.identity);
    }
  }

  // watchCameras sets which cameras to receive and applies it to every track
  // already published: a camera no longer wanted is unsubscribed at once.
  watchCameras(wants: CameraWants): void {
    this.wants = wants;
    this.subscribeAll();
  }

  private cameraIn(track: RemoteTrack, identity: string): void {
    const principal = principalOf(identity);
    // Chosen again on what arrived: a track the policy no longer wants is let go.
    if (principal === null || track.kind !== Track.Kind.Video || !wantTrack('camera', 'video', identity, this.wants)) return;
    this.cameras.set(principal, track as RemoteVideoTrack);
    this.options.onCameras(new Map(this.cameras));
  }

  private cameraOut(track: RemoteTrack, identity: string): void {
    const principal = principalOf(identity);
    if (principal === null || this.cameras.get(principal) !== track) return;
    this.cameras.delete(principal);
    this.options.onCameras(new Map(this.cameras));
  }

  // choose subscribes to a remote track only if wanted: by its declared
  // source, its kind and its publisher together (camera/policy.ts).
  private choose(pub: RemoteTrackPublication, identity: string): void {
    const kind: TrackKind | undefined = pub.kind === Track.Kind.Audio ? 'audio' : pub.kind === Track.Kind.Video ? 'video' : undefined;
    const want = wantTrack(sourceOf(pub.source), kind, identity, this.wants);
    if (want !== pub.isSubscribed) pub.setSubscribed(want);
  }
}
