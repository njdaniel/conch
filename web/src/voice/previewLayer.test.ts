// The layer a share's picture is sent at, as the pinned livekit-client asks
// the server for it (issue #2556, voice-multi-share.md §7.6): a preview's,
// always the preview layer; a watched stream's, never below the layer above
// it. The SDK here is the real one, not sdk.test.ts's stand-in: what is
// checked is the UpdateTrackSettings the publication sends, which is what the
// server chooses a layer from, not the quality the adapter stored. With
// adaptive stream, the SDK sends an element's size in place of the asked
// quality whenever its area is the smaller, and the server takes the layer
// whose height covers the height asked: a preview tile of 208×117 over a wide
// share (a 320×80 preview layer) would be sent the layer above it, and a
// watched tile of that size over a 16:9 share the preview layer. No network,
// no browser.
import { RemoteTrackPublication, RemoteVideoTrack, Track, TrackEvent, VideoQuality } from 'livekit-client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { floorOf, holdFloor, playPreview } from './sdk';

type TrackInfo = ConstructorParameters<typeof RemoteTrackPublication>[1];

interface Layer {
  readonly quality: VideoQuality;
  readonly width: number;
  readonly height: number;
}

// Shares of this client: a wide one (preview, 720p's width, top), a 16:9 one,
// one of 720p (preview and top alone), and one whose two lower layers are
// of one height, to hold the server's rule for equal heights.
const wide: readonly Layer[] = [
  { quality: VideoQuality.LOW, width: 320, height: 80 },
  { quality: VideoQuality.MEDIUM, width: 1280, height: 320 },
  { quality: VideoQuality.HIGH, width: 2560, height: 640 },
];
const hd: readonly Layer[] = [
  { quality: VideoQuality.LOW, width: 320, height: 180 },
  { quality: VideoQuality.MEDIUM, width: 1280, height: 720 },
  { quality: VideoQuality.HIGH, width: 1920, height: 1080 },
];
const two: readonly Layer[] = [
  { quality: VideoQuality.LOW, width: 320, height: 180 },
  { quality: VideoQuality.MEDIUM, width: 1280, height: 720 },
];
const level: readonly Layer[] = [
  { quality: VideoQuality.LOW, width: 320, height: 180 },
  { quality: VideoQuality.MEDIUM, width: 320, height: 180 },
  { quality: VideoQuality.HIGH, width: 1920, height: 1080 },
];

// What the SDK sent, as the server reads it.
interface Settings {
  readonly disabled: boolean;
  // The protocol's VideoQuality, numbered as the SDK's.
  readonly quality: number;
  readonly width: number;
  readonly height: number;
}

// What the server sends for a request, as LiveKit v1.13.7 does: a disabled
// track nothing (-1); a width of 0, the quality asked (subscribedtrack.go
// applySettings); else the layer for the height asked, less a tenth
// (mediatrackreceiver.go GetQualityForDimension): in order of height, the
// first that covers it, but of two layers of one height the higher, and the
// top when none covers it. The quality is the index in that order.
function chosen(layers: readonly Layer[], s: Settings): number {
  if (s.disabled) return -1;
  if (s.width <= 0) return s.quality;
  const sizes = layers.map((l) => l.height).sort((a, b) => a - b);
  const asked = Math.trunc(s.height * 0.9);
  for (let i = 0; i < sizes.length; i++) {
    const size = sizes[i] ?? 0;
    if (i === sizes.length - 1) return i;
    if (size >= asked && size !== sizes[i + 1]) return i;
  }
  return sizes.length - 1;
}

describe("the server's choice, as modelled here", () => {
  it('takes the quality asked for no size, the layer covering a size, and the higher of two of one height', () => {
    const ask = (width: number, height: number, quality = 0): Settings => ({ disabled: false, quality, width, height });
    expect(chosen(hd, ask(0, 0, 1))).toBe(1);
    expect(chosen(hd, ask(208, 117))).toBe(0);
    expect(chosen(hd, ask(1280, 720))).toBe(1);
    expect(chosen(hd, ask(3840, 2160))).toBe(2);
    // One pixel is no escape from equal heights: the higher is taken.
    expect(chosen(level, ask(1, 1))).toBe(1);
    expect(chosen(hd, { ...ask(0, 0), disabled: true })).toBe(-1);
  });
});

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

// A tile's element, sized as a phone or a strip draws one, and in view.
function tile(width: number, height: number): HTMLVideoElement {
  const el = document.createElement('video');
  for (const [name, value] of [['clientWidth', width], ['clientHeight', height], ['offsetWidth', width], ['offsetHeight', height]] as const) {
    Object.defineProperty(el, name, { value });
  }
  document.body.append(el);
  return el;
}

class Observer {
  observe(): void { /* every element is in view */ }
  unobserve(): void { /* not used */ }
  disconnect(): void { /* not used */ }
}

// A share's picture, subscribed and asked at a quality; mark() starts the
// record of what is sent from then on.
function subscribed(layers: readonly Layer[], quality: VideoQuality) {
  const top = layers[layers.length - 1] ?? { width: 0, height: 0 };
  const info = { sid: 'TR_screen', name: 'screen', source: 3, mimeType: 'video/VP8', width: top.width, height: top.height, simulcast: true, layers, codecs: [{ mimeType: 'video/VP8', layers }] } as unknown as TrackInfo;
  const pub = new RemoteTrackPublication(Track.Kind.Video, info, false);
  pub.setSubscribed(true);
  const track = new RemoteVideoTrack(mediaTrack(), 'TR_screen', undefined as unknown as RTCRtpReceiver, {});
  track.source = Track.Source.ScreenShare;
  pub.setTrack(track);
  let sent: Settings[] = [];
  pub.on(TrackEvent.UpdateSettings, (s: { disabled: boolean; quality: number; width: number; height: number }) => {
    sent.push({ disabled: s.disabled, quality: s.quality, width: s.width, height: s.height });
  });
  pub.setVideoQuality(quality);
  return {
    pub,
    track,
    mark: () => { sent = []; },
    // Every layer the server sent since mark(), and whether the last request
    // left the picture flowing.
    layers: () => sent.map((x) => chosen(layers, x)),
    last: () => sent.at(-1),
  };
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

const tiles = [[208, 117], [390, 220], [1280, 720], [2560, 1440]] as const;

describe("a preview's layer", () => {
  it('is the preview layer whatever the size of its tile and the heights of the layers, and flows', () => {
    for (const layers of [wide, hd, two, level]) {
      for (const [width, height] of tiles) {
        const share = subscribed(layers, VideoQuality.LOW);
        share.mark();
        const el = tile(width, height);
        const stop = playPreview(share.track, el);
        vi.advanceTimersByTime(1_000);
        const told = `a ${String(width)}×${String(height)} tile over ${String(layers.at(-1)?.width)}×${String(layers.at(-1)?.height)}`;
        expect(share.layers().length, 'the publication asked the server for a layer').toBeGreaterThan(0);
        expect(share.layers(), told).toEqual(share.layers().map(() => VideoQuality.LOW));
        expect(share.last()?.disabled, told).toBe(false);
        expect(el.muted).toBe(true);
        expect((el.srcObject as unknown as FakeMediaStream).getTracks()).toEqual([share.track.mediaStreamTrack]);
        stop();
        expect(el.srcObject).toBeNull();
      }
    }
  });

  // The reason playPreview exists: the SDK's own attach observes the element,
  // and the tile's size then asks for more than the preview layer.
  it("would not be, through the SDK's own attach", () => {
    const share = subscribed(wide, VideoQuality.LOW);
    share.track.attach(tile(208, 117));
    vi.advanceTimersByTime(1_000);
    expect(share.layers()).toContain(VideoQuality.MEDIUM);
  });
});

// A watched stream, focused or not, in a tile of any size: never the preview
// layer (floorOf, holdFloor). Unfocused it is held to the layer above the
// preview; focused it is left to the tile's size, from that layer up.
describe("a watched stream's layer", () => {
  function watched(layers: readonly Layer[], focused: boolean, width: number, height: number, floor = true) {
    const share = subscribed(layers, focused ? VideoQuality.HIGH : VideoQuality.MEDIUM);
    if (focused) share.pub.setVideoDimensions({ width: 7680, height: 4320 });
    share.mark();
    share.track.attach(tile(width, height));
    if (floor) holdFloor(share.track, floorOf(layers));
    vi.advanceTimersByTime(1_000);
    return share;
  }

  it('is never the preview layer, and flows, unfocused or focused, whatever the size of its tile', () => {
    for (const layers of [wide, hd, two, level]) {
      for (const focused of [false, true]) {
        for (const [width, height] of tiles) {
          const share = watched(layers, focused, width, height);
          const told = `${focused ? 'focused' : 'unfocused'} in a ${String(width)}×${String(height)} tile over ${String(layers.at(-1)?.width)}×${String(layers.at(-1)?.height)}`;
          expect(share.layers().length, told).toBeGreaterThan(0);
          expect(Math.min(...share.layers()), told).toBeGreaterThanOrEqual(VideoQuality.MEDIUM);
          expect(share.last()?.disabled, told).toBe(false);
        }
      }
    }
  });

  it('unfocused, is held to the layer above the preview however large its tile', () => {
    expect(watched(hd, false, 2560, 1440).layers().at(-1)).toBe(VideoQuality.MEDIUM);
  });

  it('focused, still takes the top in a tile large enough for it', () => {
    expect(watched(hd, true, 1920, 1080).layers().at(-1)).toBe(VideoQuality.HIGH);
  });

  it('has the layer above the preview as its floor: 720p, else the top; none without a preview layer', () => {
    expect(floorOf(hd)).toEqual({ width: 1280, height: 720 });
    expect(floorOf(two)).toEqual({ width: 1280, height: 720 });
    expect(floorOf([{ quality: 0, width: 1280, height: 720 }, { quality: 1, width: 1920, height: 1080 }])).toBeNull();
  });

  // The reason holdFloor exists: a small watched tile alone is sent the
  // preview layer.
  it('would be the preview layer in a small tile without its floor', () => {
    expect(watched(hd, false, 208, 117, false).layers()).toContain(VideoQuality.LOW);
  });

  it('lets go of the floor: a stream no longer watched is sized by its tile alone', () => {
    const share = subscribed(hd, VideoQuality.HIGH);
    share.pub.setVideoDimensions({ width: 7680, height: 4320 });
    share.track.attach(tile(208, 117));
    const release = holdFloor(share.track, floorOf(hd));
    vi.advanceTimersByTime(1_000);
    share.mark();
    release();
    vi.advanceTimersByTime(1_000);
    expect(share.layers().at(-1)).toBe(VideoQuality.LOW);
  });
});
