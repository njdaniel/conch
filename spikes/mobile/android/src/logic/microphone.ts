// The microphone of one connection, from its first capture to its last, without
// the SDK (issue #3610). It does what web/src/voice/sdk.ts does since #3565:
// LiveKit can take away the permission to publish the microphone while the
// connection stays, and give it back.
//
//  - Taken away: the capture is let go of at once, so Android's microphone
//    indicator goes out, and the client is told (onClosed). That track is never
//    used again: LiveKit closed it, and unmuting it would do nothing.
//  - Given back: the microphone is captured anew and published muted, and only
//    then is the client told (onOpen). Opening the gate is the client's: it
//    takes a fresh press, or a pause and new speech.
//  - A permission written again that still allows the microphone does nothing:
//    conchd writes the whole permission at every camera and share claim.
//
// It also keeps the device recording for the open microphone (issue #3653).
// WebRTC stops the recording when the track is muted, and the level that would
// open the gate again comes from that recording. So while the open microphone
// listens to a muted track, the app holds the recording itself (keep). WebRTC
// is handed none of it: the samples go to the level alone.
//
//  - The app never holds a recording that WebRTC has too. WebRTC stopping under
//    the app's hold would crash the app: the recording thread goes on, and gives
//    one more buffer to a WebRTC that has just let go of it (150.7871.04, seen
//    on the emulator).
//  - So it is held right after a mute and let go of right after an unmute, when
//    WebRTC has taken it over without a gap (muted).
//  - A track just published is recorded by WebRTC although it is muted: it
//    starts recording once the connection can send, and looks at the mute only
//    when it is told of one (150.7871.04). So once samples come, the sender is
//    given the same track again (restate). WebRTC then looks at the mute and
//    stops (issue #3654). The track is never unmuted for it, and nobody else is
//    told anything. This is left out while the open microphone listens.
//
// Seen on livekit-client 2.22.3 with LiveKit 1.14.1: the permission's change
// comes first and the SDK takes the track down a few ms later, or the other way
// round; a publish under way as the permission goes is counted as made, or
// never answered; and a full reconnect publishes the track again and only logs
// a publish that failed.
import type { Clock } from './clock';
import { publishMicrophone, type Mutable } from './mic';

// How long a microphone LiveKit closed waits for the change of permission that
// explains it.
export const permissionWait = 2000;

// How long one look for a sample goes on until the recording of a track just
// published begins, and how long none may come for it to have stopped. The
// device gives one every 10 ms.
export const sampleLook = 5000;
export const sampleGone = 200;
// How long until a recording that did not stop is tried again.
const settleAgain = 1000;

export interface MicTrack extends Mutable {
  unmute: () => Promise<void>;
  // Stops the capture.
  stop: () => void;
}

export interface MicrophonePort<T extends MicTrack> {
  // Opens the device.
  capture: () => Promise<T>;
  publish: (track: T) => Promise<Mutable>;
  // Takes the track off the connection; nothing if it is not on it.
  unpublish: (track: T) => Promise<unknown>;
  // Whether the connection holds a publication of the track.
  published: (track: T) => boolean;
  // Connected, and not reconnecting.
  connected: () => boolean;
  // Holds the device's recording for the level, or lets go of it. It must take
  // effect in one order with the track's mutes and unmutes.
  keep: (on: boolean) => void;
  // Gives the connection the track it already has. It must take effect in one
  // order with the track's mutes and unmutes.
  restate: (track: T) => Promise<void>;
  // Whether a sample comes from the device within ms. True at the first one.
  sampled: (ms: number) => Promise<boolean>;
}

export interface MicrophoneEvents<T extends MicTrack> {
  // The track published, for the level probe, or null once it is let go of.
  onTrack: (track: T | null) => void;
  // The microphone is published, muted. Also told at a join.
  onOpen: () => void;
  // It may not be published any more, and nothing is captured.
  onClosed: () => void;
  // It is gone though it may be published: the device ended it, or it could
  // not be opened again. Nothing is tried until the permission or the
  // connection comes anew.
  onEnded: () => void;
}

export class RoomMicrophone<T extends MicTrack> {
  private readonly port: MicrophonePort<T>;
  private readonly events: MicrophoneEvents<T>;
  private readonly clock: Clock;
  // Whether the microphone may be published, as LiveKit last said.
  private allowed: boolean;
  // The connection is up, so a capture may be published.
  private ready = false;
  private closed = false;
  private lost = false;
  private sending = false;
  // The open microphone wants the level (listen), WebRTC records the track, and
  // the app holds the recording.
  private listening = false;
  private preparing = false;
  private recorded = false;
  private kept = false;
  // Numbers what changed whether WebRTC records: each publish, mute and unmute.
  private change = 0;
  private settling = false;
  private track: T | null = null;
  // Numbers each time the microphone was let go of: a capture or a publish
  // begun before one is never used. opening is the turn of the one under way.
  private turn = 0;
  private opening: number | null = null;
  // Numbers the connections, the SDK's own reconnects included.
  private link = 0;
  private withdraw: () => void = () => undefined;
  private wait: unknown = null;

  // allowed is what the session's grant says.
  constructor(port: MicrophonePort<T>, events: MicrophoneEvents<T>, clock: Clock, allowed: boolean) {
    this.port = port;
    this.events = events;
    this.clock = clock;
    this.allowed = allowed;
  }

  // start is the connection being up. It publishes the microphone, if that is
  // allowed, and rejects if it can't. One taken away meanwhile is no failure:
  // the connection is good without it.
  async start(): Promise<void> {
    this.ready = true;
    if (this.allowed) await this.open();
  }

  // permission is LiveKit's word on this connection. Only a change of the
  // microphone's does anything.
  permission(allowed: boolean): void {
    if (this.closed || allowed === this.allowed) return;
    this.allowed = allowed;
    this.clearWait();
    if (allowed) {
      this.lost = false;
      void this.reopen();
      return;
    }
    this.letGo();
    this.events.onClosed();
  }

  // unpublished is the SDK having taken the track down. Mostly the permission
  // went first and the track is let go of by now. Otherwise nothing is sent
  // from here on and the change is waited for: without one the microphone is
  // gone. The connection may be ending, or publishing it again (reconnected),
  // and the SDK says so just after this. is says whether a track is the one.
  unpublished(is: (track: T) => boolean): void {
    const track = this.track;
    if (this.closed || track === null || !is(track)) return;
    // Published again, it is recorded again.
    this.records(true);
    this.clock.setTimeout(() => {
      if (this.closed || track !== this.track || !this.port.connected() || this.port.published(track)) return;
      this.letGo();
      this.events.onClosed();
      this.wait = this.clock.setTimeout(() => {
        this.wait = null;
        this.end();
      }, permissionWait);
    }, 0);
  }

  // reconnected is the connection being back, the SDK's own reconnect. A track
  // it could not publish again is let go of and captured anew; one it could is
  // muted again, unless the gate is open.
  reconnected(): void {
    if (this.closed) return;
    this.link++;
    const track = this.track;
    if (track !== null && this.opening === null) {
      if (this.port.published(track)) {
        this.hush();
        return;
      }
      this.letGo();
      this.events.onClosed();
    }
    void this.reopen();
  }

  // ended is the capture having ended on its own (the device lost, the app's
  // permission revoked).
  ended(track: T): void {
    if (this.closed || track !== this.track) return;
    this.letGo();
    this.end();
  }

  async setSending(sending: boolean): Promise<void> {
    this.sending = sending;
    const track = this.track;
    if (track === null) return;
    if (sending) await track.unmute();
    else await track.mute();
  }

  // listen says whether the open microphone wants the level of a muted track.
  listen(listening: boolean): void {
    this.listening = listening;
    this.hold();
    void this.settle();
  }

  // prepare starts the recording as the gate opens, before the unmute, which
  // waits for the server to hear of it. The device needs a moment to begin, and
  // the first words of a press would be lost to it.
  prepare(preparing: boolean): void {
    this.preparing = preparing;
    this.hold();
    void this.settle();
  }

  // muted is the track having been muted or unmuted, by anyone. It must come
  // within the call that did it, before any other mute or unmute can start.
  muted(track: T, muted: boolean): void {
    if (track !== this.track) return;
    this.records(!muted);
  }

  // hush mutes the microphone again if anyone else unmuted it while the gate is
  // shut.
  hush(): void {
    if (!this.sending) void this.track?.mute().catch(() => undefined);
  }

  // close ends it with the connection and gives back the track, whose capture
  // the caller stops once the room is gone.
  close(): T | null {
    const track = this.track;
    this.closed = true;
    this.turn++;
    this.clearWait();
    this.track = null;
    this.hold();
    this.withdraw();
    if (track !== null) this.events.onTrack(null);
    return track;
  }

  private async reopen(): Promise<void> {
    if (this.closed || !this.ready || !this.allowed || this.lost || this.track !== null || this.opening === this.turn || !this.port.connected()) return;
    this.clearWait();
    const { turn, link } = this;
    try {
      await this.open();
    } catch {
      if (this.closed || turn !== this.turn) return;
      // Failed across a reconnect: begun again if the connection is already
      // back, else once it is (reconnected).
      if (link !== this.link) void this.reopen();
      else if (this.port.connected()) this.end();
    }
  }

  // open captures and publishes the microphone, muted. It resolves as soon as
  // the microphone is let go of, whatever step it was at.
  private async open(): Promise<void> {
    const turn = this.turn;
    this.opening = turn;
    const withdrawn = new Promise<void>((resolve) => {
      this.withdraw = resolve;
    });
    try {
      await Promise.race([this.capturePublish(turn), withdrawn]);
    } finally {
      if (this.opening === turn) this.opening = null;
    }
    if (this.closed) throw new Error('closed');
    if (turn !== this.turn || this.track === null) return;
    this.events.onTrack(this.track);
    this.events.onOpen();
  }

  private async capturePublish(turn: number): Promise<void> {
    const track = await this.port.capture();
    if (turn !== this.turn) {
      track.stop();
      return;
    }
    this.track = track;
    try {
      await publishMicrophone(track, {
        publish: () => {
          if (turn === this.turn) this.records(true);
          return this.port.publish(track);
        },
      });
    } catch (e) {
      track.stop();
      if (turn !== this.turn) return;
      this.track = null;
      this.hold();
      throw e;
    }
    // Counted as made although it was let go of meanwhile.
    if (turn !== this.turn) this.drop(track);
  }

  private letGo(): void {
    const track = this.track;
    this.turn++;
    this.track = null;
    this.clearWait();
    this.hold();
    if (track !== null) {
      this.drop(track);
      this.events.onTrack(null);
    }
    this.withdraw();
  }

  // hold holds the recording if it is wanted and WebRTC doesn't record.
  private hold(): void {
    const keep = (this.listening || this.preparing) && !this.closed && this.track !== null && !this.recorded;
    if (keep === this.kept) return;
    this.kept = keep;
    this.port.keep(keep);
  }

  private records(recorded: boolean): void {
    this.change++;
    this.recorded = recorded;
    this.hold();
    void this.settle();
  }

  // needless is WebRTC recording though nothing is sent or listened to. Given
  // again while it is still unmuted, the track goes on as it is.
  private needless(): boolean {
    return this.recorded && !this.listening && !this.preparing && !this.closed && this.track !== null;
  }

  // settle ends a needless recording. WebRTC is taken to have stopped only when
  // the samples have: it may not have begun as this starts.
  private async settle(): Promise<void> {
    if (this.settling) return;
    this.settling = true;
    while (this.needless()) {
      const { track, change } = this;
      const begun = await this.port.sampled(sampleLook);
      if (!begun || track === null || change !== this.change || !this.needless()) continue;
      await this.port.restate(track).catch(() => undefined);
      if (change !== this.change) continue;
      const goesOn = await this.port.sampled(sampleGone);
      if (change !== this.change) continue;
      if (goesOn) await new Promise<void>((resolve) => this.clock.setTimeout(resolve, settleAgain));
      else this.records(false);
    }
    this.settling = false;
  }

  private drop(track: T): void {
    track.stop();
    void this.port.unpublish(track).catch(() => undefined);
  }

  private end(): void {
    this.lost = true;
    this.events.onEnded();
  }

  private clearWait(): void {
    if (this.wait !== null) this.clock.clearTimeout(this.wait);
    this.wait = null;
  }
}
