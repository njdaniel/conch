// A LiveKit and its SDK for the microphone's permission (#3610), under the real
// logic/microphone.ts. It does what livekit-client 2.22.3 was seen to do on
// LiveKit 1.14.1 (web/src/voice/sdk.permission.test.ts has the same stub):
//  - a withdrawal changes the permission and, just before or after it, the SDK
//    takes the track down and leaves its capture open;
//  - unmuting a track that was taken down does nothing for anyone;
//  - a publish that the permission does not allow fails; one under way as the
//    permission goes is counted as made, or never answered;
//  - a full reconnect takes the track down and publishes it again, and only
//    logs one that fails.
// And what WebRTC and its device module were seen to do with the device's
// recording (#3653): a track published is recorded although it is muted, the
// mute after an unmute stops the recording, the app can hold it on its own, and
// WebRTC stopping while the app holds it crashes the app. A muted track given to
// the sender again stops the recording too (#3654), if it has begun.
import type { CameraRoom, KeptCamera } from '../src/logic/camera';
import type { Clock } from '../src/logic/clock';
import { RoomMicrophone, type MicTrack } from '../src/logic/microphone';
import type { RoomEvents, RoomPort } from '../src/app/controller';

export class FakeTrack implements MicTrack {
  muted = false;
  capturing = true;
  unmutes = 0;
  onMuted: (muted: boolean) => void = () => undefined;
  mute = (): Promise<void> => this.set(true);
  unmute = (): Promise<void> => this.set(false);
  stop = (): void => {
    this.capturing = false;
  };

  // The SDK does nothing for a track that is so already.
  private set(muted: boolean): Promise<void> {
    if (muted !== this.muted) {
      this.muted = muted;
      if (!muted) this.unmutes++;
      this.onMuted(muted);
    }
    return Promise.resolve();
  }
}

// What survives a connection: the device, and the camera.
export class FakePhone {
  readonly captures: FakeTrack[] = [];
  readonly tracks: (FakeTrack | null)[] = [];
  refuseCapture = false;
  captureHold: Promise<void> | null = null;
  publishHold: Promise<void> | null = null;
  camera = false;
  // The track WebRTC records; the app holds the recording itself (keep).
  webrtc: FakeTrack | null = null;
  kept = false;
  crashed = false;
  // How long after a publish WebRTC begins to record.
  recordsAfter = 0;
  // The track given again changes nothing.
  refuseRestate = false;
  restates = 0;
  // The device gives no samples, whoever asks.
  deviceDead = false;
  readonly rooms: FakeLiveKit[] = [];

  // Whether anything holds the microphone, which is what Android's indicator
  // shows.
  get held(): boolean {
    return this.captures.some((t) => t.capturing);
  }

  // Whether the device records, which is what Android's indicator shows once a
  // track was muted.
  get recording(): boolean {
    return this.kept || this.webrtc !== null;
  }

  // What WebRTC begins on its own once a published track can be sent.
  publishedTrack(room: FakeLiveKit, track: FakeTrack | null, clock: Clock): void {
    if (this.recordsAfter === 0) this.webrtcRecords(track);
    else if (track !== null) clock.setTimeout(() => room.state === 'connected' && room.published.includes(track) && this.webrtcRecords(track), this.recordsAfter);
  }

  webrtcRecords(track: FakeTrack | null): void {
    if (this.webrtc !== null && track === null && this.kept) this.crashed = true;
    this.webrtc = track;
  }

  // What the others hear: a track LiveKit has, unmuted, that captures.
  get heard(): boolean {
    return this.rooms.some((r) => r.state === 'connected' && r.published.some((t) => !t.muted && t.capturing));
  }

  get room(): FakeLiveKit {
    const room = this.rooms.at(-1);
    if (room === undefined) throw new Error('no room');
    return room;
  }
}

export class FakeLiveKit implements RoomPort {
  state: 'off' | 'connected' | 'reconnecting' = 'off';
  published: FakeTrack[] = [];
  allowed = true;
  publishes = 0;
  // Run inside the connect, before it resolves.
  duringConnect: (() => void) | null = null;
  readonly log: string[] = [];
  private events: RoomEvents | null = null;
  private microphone: RoomMicrophone<FakeTrack> | null = null;
  readonly camera: CameraRoom;

  constructor(
    private readonly phone: FakePhone,
    private readonly clock: Clock,
  ) {
    phone.rooms.push(this);
    this.camera = {
      captureCamera: () => ((phone.camera = true), Promise.resolve()),
      awaitCameraGrant: () => Promise.resolve(),
      publishCamera: () => Promise.resolve(),
      stopCamera: () => ((phone.camera = false), Promise.resolve()),
      keepCamera: (): KeptCamera | null => null,
      adoptCamera: () => undefined,
      cameraInUse: () => (phone.camera ? 'front' : null),
      switchCamera: () => Promise.resolve(),
    };
  }

  async connect(_url: string, _token: string, publish: boolean, events: RoomEvents): Promise<void> {
    this.events = events;
    this.allowed = publish;
    const { phone } = this;
    const microphone = new RoomMicrophone<FakeTrack>(
      {
        capture: async () => {
          await phone.captureHold;
          if (phone.refuseCapture) throw new Error('NotReadableError');
          const track = new FakeTrack();
          phone.captures.push(track);
          track.onMuted = (muted) => {
            if (this.published.includes(track)) phone.webrtcRecords(muted ? null : track);
            this.microphone?.muted(track, muted);
          };
          return track;
        },
        publish: async (track) => {
          this.publishes++;
          if (!this.allowed) throw new Error('insufficient permissions');
          await phone.publishHold;
          this.published.push(track);
          phone.publishedTrack(this, track, this.clock);
          return track;
        },
        unpublish: (track) => {
          this.takeDown(track);
          return Promise.resolve();
        },
        published: (track) => this.published.includes(track),
        connected: () => this.state === 'connected',
        keep: (on) => {
          phone.kept = on;
        },
        restate: (track) => {
          phone.restates++;
          if (!phone.refuseRestate && track.muted && phone.webrtc === track) phone.webrtcRecords(null);
          return Promise.resolve();
        },
        // The device gives a sample every 10 ms.
        sampled: (ms) =>
          new Promise((resolve) => {
            const look = (left: number): void => {
              this.clock.setTimeout(() => {
                if (phone.recording && !phone.deviceDead) resolve(true);
                else if (left <= 10) resolve(false);
                else look(left - 10);
              }, 10);
            };
            look(ms);
          }),
      },
      { onTrack: (t) => phone.tracks.push(t), onOpen: events.onMicrophoneOpen, onClosed: events.onMicrophoneClosed, onEnded: events.onMicrophoneEnded },
      this.clock,
      publish,
    );
    this.microphone = microphone;
    this.state = 'connected';
    events.onConnected();
    this.duringConnect?.();
    await microphone.start();
  }

  setSending(sending: boolean): Promise<void> {
    this.log.push(sending ? 'unmute' : 'mute');
    return this.microphone?.setSending(sending) ?? Promise.resolve();
  }
  listen(listening: boolean): void {
    this.microphone?.listen(listening);
  }
  prepare(preparing: boolean): void {
    this.microphone?.prepare(preparing);
  }
  setDeafened(): void {}
  watchCameras(): void {}
  disconnect(): Promise<void> {
    this.state = 'off';
    this.microphone?.close()?.stop();
    this.phone.webrtcRecords(null);
    return Promise.resolve();
  }

  // permit is LiveKit's word on this connection's permission. A microphone no
  // longer allowed is taken down just after it, or just before.
  permit(allowed: boolean, down: 'after' | 'before' | 'never' = 'after'): void {
    this.allowed = allowed;
    const close = (): void => {
      if (!allowed) for (const t of [...this.published]) this.takeDown(t);
    };
    if (down === 'before') close();
    this.microphone?.permission(allowed);
    if (down === 'after') close();
  }

  // closeOnly is the track taken down with no change of the permission.
  closeOnly(): void {
    for (const t of [...this.published]) this.takeDown(t);
  }

  endCapture(): void {
    for (const t of this.phone.captures) {
      if (!t.capturing) continue;
      t.capturing = false;
      this.microphone?.ended(t);
    }
  }

  // reconnect is a full one. failing leaves the microphone out.
  reconnect({ during, failing = false }: { during?: () => void; failing?: boolean } = {}): void {
    this.state = 'reconnecting';
    this.events?.onReconnecting();
    const before = [...this.published];
    for (const t of before) this.takeDown(t);
    during?.();
    if (!failing && this.allowed) {
      this.published.push(...before);
      this.phone.publishedTrack(this, before[0] ?? null, this.clock);
    }
    this.state = 'connected';
    this.events?.onReconnected();
    this.microphone?.permission(this.allowed);
    this.microphone?.reconnected();
  }

  private takeDown(track: FakeTrack): void {
    if (!this.published.includes(track)) return;
    this.published = this.published.filter((t) => t !== track);
    if (this.phone.webrtc === track) this.phone.webrtcRecords(null);
    this.microphone?.unpublished((t) => t === track);
  }
}
