// A preview's layer, as the pinned livekit-client asks the server for it
// (issue #2556, voice-multi-share.md §7.6). The SDK here is the real one, not
// sdk.test.ts's stand-in: what is checked is the UpdateTrackSettings the
// publication sends, which is what the server chooses a layer from, not the
// quality the adapter stored. With adaptive stream, the SDK sends an
// element's size in place of the asked quality whenever its area is the
// smaller, and the server takes the layer whose height covers the height
// asked; a preview tile of 208×117 over a wide share (a 320×80 preview layer)
// would be sent the layer above it. No network, no browser.
import { RemoteTrackPublication, RemoteVideoTrack, Track, TrackEvent, VideoQuality } from 'livekit-client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { playPreview } from './sdk';

type TrackInfo = ConstructorParameters<typeof RemoteTrackPublication>[1];

// A wide share of this client: the preview layer, 720p's width, and the top.
const layers = [
  { quality: VideoQuality.LOW, width: 320, height: 80 },
  { quality: VideoQuality.MEDIUM, width: 1280, height: 320 },
  { quality: VideoQuality.HIGH, width: 2560, height: 640 },
];

// What the server would choose for a request, as LiveKit v1.13.7 does
// (mediatrackreceiver.go GetQualityForDimension): a quality asked is that
// quality; a size asked takes the lowest layer whose height covers it.
interface Settings {
  // The protocol's VideoQuality, numbered as the SDK's.
  readonly quality?: number;
  readonly width?: number;
  readonly height?: number;
}
function chosen(s: Settings): number {
  if (s.width !== undefined && s.height !== undefined && s.width > 0 && s.height > 0) {
    for (const layer of layers) if (layer.height >= s.height) return layer.quality;
    return VideoQuality.HIGH;
  }
  return s.quality ?? VideoQuality.HIGH;
}

class FakeMediaStream {
  private readonly tracks: MediaStreamTrack[];
  constructor(tracks: MediaStreamTrack[] = []) { this.tracks = [...tracks]; }
  getTracks(): MediaStreamTrack[] { return this.tracks; }
  getVideoTracks(): MediaStreamTrack[] { return this.tracks; }
  getAudioTracks(): MediaStreamTrack[] { return []; }
  addTrack(track: MediaStreamTrack): void { this.tracks.push(track); }
  removeTrack(): void { /* not used */ }
}

// A track the SDK can hold: only what its constructor and attach() touch.
function mediaTrack(): MediaStreamTrack {
  return Object.assign(new EventTarget(), { kind: 'video', id: 'remote-video', enabled: true, muted: false, readyState: 'live', getSettings: () => ({}), getConstraints: () => ({}), stop: () => undefined }) as unknown as MediaStreamTrack;
}

// A preview tile's element, sized as a phone or a strip draws one.
function tile(width: number, height: number): HTMLVideoElement {
  const el = document.createElement('video');
  Object.defineProperty(el, 'clientWidth', { value: width });
  Object.defineProperty(el, 'clientHeight', { value: height });
  document.body.append(el);
  return el;
}

class Observer {
  observe(): void { /* every element is in view */ }
  unobserve(): void { /* not used */ }
  disconnect(): void { /* not used */ }
}

function subscribed() {
  const info = { sid: 'TR_screen', name: 'screen', source: 3, mimeType: 'video/VP8', width: 2560, height: 640, simulcast: true, layers, codecs: [{ mimeType: 'video/VP8', layers }] } as unknown as TrackInfo;
  const pub = new RemoteTrackPublication(Track.Kind.Video, info, false);
  pub.setSubscribed(true);
  const track = new RemoteVideoTrack(mediaTrack(), 'TR_screen', undefined as unknown as RTCRtpReceiver, {});
  track.source = Track.Source.ScreenShare;
  pub.setTrack(track);
  const sent: Settings[] = [];
  pub.on(TrackEvent.UpdateSettings, (s: Settings) => { sent.push({ quality: s.quality, width: s.width, height: s.height }); });
  pub.setVideoQuality(VideoQuality.LOW);
  return { pub, track, sent };
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal('MediaStream', FakeMediaStream);
  vi.stubGlobal('IntersectionObserver', Observer);
  vi.stubGlobal('ResizeObserver', Observer);
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  document.body.replaceChildren();
});

describe("a preview's layer", () => {
  it('is the preview layer whatever the size of its tile', () => {
    for (const [width, height] of [[208, 117], [390, 220], [1280, 720]] as const) {
      const { track, sent } = subscribed();
      const el = tile(width, height);
      const stop = playPreview(track, el);
      vi.advanceTimersByTime(1_000);
      expect(sent.length, 'the publication asked the server for a layer').toBeGreaterThan(0);
      expect(sent.map(chosen), `a ${String(width)}×${String(height)} tile`).toEqual(sent.map(() => VideoQuality.LOW));
      expect(el.muted).toBe(true);
      expect((el.srcObject as unknown as FakeMediaStream).getTracks()).toEqual([track.mediaStreamTrack]);
      stop();
      expect(el.srcObject).toBeNull();
    }
  });

  // The reason playPreview exists: the SDK's own attach observes the element,
  // and the tile's size then asks for more than the preview layer.
  it("would not be, through the SDK's own attach", () => {
    const { track, sent } = subscribed();
    track.attach(tile(208, 117));
    vi.advanceTimersByTime(1_000);
    expect(sent.map(chosen)).toContain(VideoQuality.MEDIUM);
  });
});
