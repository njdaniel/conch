// The layer a share's picture is sent at, as the pinned livekit-client asks
// the server for it (issue #2556, voice-multi-share.md §7.1, §7.6): a
// preview's, always the preview layer; a watched stream's, never below the
// layer above it. The SDK here is the real one, not sdk.test.ts's stand-in:
// what is checked is the UpdateTrackSettings the publication sends, which is
// what the server chooses a layer from, against a model of that choice.
// Adaptive stream would ask for an element's size (the largest by width and
// height together) whenever it is smaller than the layer asked, and the
// server chooses by height: a preview tile over a wide share would be sent
// the layer above the preview, and a watched wide, shallow tile, or one on a
// screen gone less dense, the preview layer. So a share's picture is played
// by the page itself (ownPicture) and asks its own layer (pictureAsk,
// askPicture); these tests drive them as the adapter does (sdk.ts place). No
// network, no browser.
import { RemoteTrackPublication, RemoteVideoTrack, Track, TrackEvent, VideoQuality } from 'livekit-client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { askPicture, floorAsked, floorOf, ownPicture, pictureAsk, releasePicture, shownSize } from './sdk';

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
// A portrait share (review of #2556): the preview 180×320, the floor 270×480.
const portrait: readonly Layer[] = [
  { quality: VideoQuality.LOW, width: 180, height: 320 },
  { quality: VideoQuality.MEDIUM, width: 270, height: 480 },
  { quality: VideoQuality.HIGH, width: 1080, height: 1920 },
];
// A small share: the floor 480×270, the top 960×540.
const small: readonly Layer[] = [
  { quality: VideoQuality.LOW, width: 320, height: 180 },
  { quality: VideoQuality.MEDIUM, width: 480, height: 270 },
  { quality: VideoQuality.HIGH, width: 960, height: 540 },
];
// Layers close in height (review of #2556): the floor 336×189 is, less the
// server's tolerance, 170, which the preview layer's 180 covers; and one a
// pixel taller than the preview.
const close: readonly Layer[] = [
  { quality: VideoQuality.LOW, width: 320, height: 180 },
  { quality: VideoQuality.MEDIUM, width: 336, height: 189 },
  { quality: VideoQuality.HIGH, width: 1920, height: 1080 },
];
const near: readonly Layer[] = [
  { quality: VideoQuality.LOW, width: 320, height: 180 },
  { quality: VideoQuality.MEDIUM, width: 321, height: 181 },
  { quality: VideoQuality.HIGH, width: 1920, height: 1080 },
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
  // uint32(float32(height) * layerSelectionTolerance), in float32 as Go.
  const asked = Math.trunc(Math.fround(Math.fround(s.height) * Math.fround(0.9)));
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
    // Nine tenths, truncated: 189 is 170, which 180 covers; 203 is 182.
    expect(chosen(close, ask(336, 189))).toBe(0);
    expect(chosen(close, ask(336, 203))).toBe(1);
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

// A tile's element, sized as a phone or a strip draws one, and in view. Its
// size can change, as a window's resize does.
function tile(width: number, height: number) {
  const el = document.createElement('video');
  const size = { width, height };
  for (const [name, read] of [['clientWidth', () => size.width], ['clientHeight', () => size.height], ['offsetWidth', () => size.width], ['offsetHeight', () => size.height]] as const) {
    Object.defineProperty(el, name, { configurable: true, get: read });
  }
  document.body.append(el);
  return { el, size };
}

// Observers that the test drives: resizes are told when it says.
const resizers = new Set<() => void>();
class Observer {
  constructor(private readonly callback: () => void = () => undefined) {}
  observe(): void { resizers.add(this.callback); }
  unobserve(): void { /* not used */ }
  disconnect(): void { resizers.delete(this.callback); }
}
const resized = () => { for (const r of resizers) r(); };
// Every element is in view: the intersection observer never calls back.
class InView {
  observe(): void { /* in view */ }
  unobserve(): void { /* not used */ }
  disconnect(): void { /* not used */ }
}

// The screen's density, and the query a page follows it by.
const densityListeners = new Set<() => void>();
function setDensity(ratio: number): void {
  Object.defineProperty(window, 'devicePixelRatio', { configurable: true, value: ratio });
  for (const l of [...densityListeners]) l();
}

// A share's picture, subscribed; mark() starts the record of what is sent
// from then on.
function subscribed(layers: readonly Layer[]) {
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
  return {
    pub,
    track,
    mark: () => { sent = []; },
    // Every layer the server sent since mark().
    layers: () => sent.map((x) => chosen(layers, x)),
    last: () => sent.at(-1),
  };
}

// Every track played, to let its stand-in go after each test.
const tracks: RemoteVideoTrack[] = [];

// played is a share's picture played in a tile and asking its layer, as the
// adapter does: a preview, a watched stream held, or one sized (focused).
function played(layers: readonly Layer[], role: 'preview' | 'held' | 'sized', width: number, height: number) {
  const share = subscribed(layers);
  tracks.push(share.track);
  const shown = tile(width, height);
  const ask = () => { askPicture(share.pub, pictureAsk(role, layers, shownSize(shown.el))); };
  // As the adapter: the layer is asked as the publication is subscribed,
  // before its picture is shown, and again once it is.
  ask();
  const stop = ownPicture(share.track, shown.el, ask);
  ask();
  vi.advanceTimersByTime(1_000);
  return { ...share, ...shown, stop };
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal('MediaStream', FakeMediaStream);
  vi.stubGlobal('IntersectionObserver', InView);
  vi.stubGlobal('ResizeObserver', Observer);
  vi.stubGlobal('matchMedia', () => ({
    addEventListener: (_: string, l: () => void) => { densityListeners.add(l); },
    removeEventListener: (_: string, l: () => void) => { densityListeners.delete(l); },
  }));
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  for (const track of tracks.splice(0)) releasePicture(track);
  resizers.clear();
  Reflect.deleteProperty(document, 'visibilityState');
  Reflect.deleteProperty(document, 'pictureInPictureElement');
  densityListeners.clear();
  Reflect.deleteProperty(window, 'devicePixelRatio');
  document.body.replaceChildren();
});

const tiles = [[208, 117], [625, 200], [390, 220], [1280, 720], [2560, 1440]] as const;
const shapes = [wide, hd, two, level, portrait, small, close, near];
const named = (layers: readonly Layer[]) => `${String(layers.at(-1)?.width)}×${String(layers.at(-1)?.height)}`;

describe("a preview's layer", () => {
  it('is the preview layer whatever the size of its tile and the heights of the layers, and flows', () => {
    for (const layers of shapes) {
      for (const [width, height] of tiles) {
        const share = played(layers, 'preview', width, height);
        const told = `a ${String(width)}×${String(height)} tile over ${named(layers)}`;
        expect(share.layers().length, 'the publication asked the server for a layer').toBeGreaterThan(0);
        expect(share.layers(), told).toEqual(share.layers().map(() => VideoQuality.LOW));
        expect(share.last()?.disabled, told).toBe(false);
        expect(share.el.muted).toBe(true);
        expect((share.el.srcObject as unknown as FakeMediaStream).getTracks()).toEqual([share.track.mediaStreamTrack]);
        share.stop();
        expect(share.el.srcObject).toBeNull();
      }
    }
  });

  // Why a share's picture is not the SDK's to size: its own attach observes
  // the element, and the tile's size then asks for more than the preview.
  it("would not be, through the SDK's own attach", () => {
    const share = subscribed(wide);
    share.pub.setVideoQuality(VideoQuality.LOW);
    share.track.attach(tile(208, 117).el);
    vi.advanceTimersByTime(1_000);
    expect(share.layers()).toContain(VideoQuality.MEDIUM);
  });
});

// A watched stream, held or sized, in a tile of any size or shape, on a
// screen of any density: never the preview layer.
describe("a watched stream's layer", () => {
  it('is never the preview layer, and flows, held or sized, whatever its tile', () => {
    for (const layers of shapes) {
      for (const role of ['held', 'sized'] as const) {
        for (const [width, height] of tiles) {
          const share = played(layers, role, width, height);
          const told = `${role} in a ${String(width)}×${String(height)} tile over ${named(layers)}`;
          expect(share.layers().length, told).toBeGreaterThan(0);
          expect(Math.min(...share.layers()), told).toBeGreaterThanOrEqual(VideoQuality.MEDIUM);
          expect(share.last()?.disabled, told).toBe(false);
        }
      }
    }
  });

  // Review of #2556: a wide, shallow player over a portrait share. Adaptive
  // stream picks it over any stand-in for its width, and the server reads
  // its height alone.
  it('in a wide, shallow tile over a portrait share, is the floor, held or sized', () => {
    expect(played(portrait, 'held', 625, 200).layers().at(-1)).toBe(VideoQuality.MEDIUM);
    const sized = played(portrait, 'sized', 625, 200);
    expect(sized.layers().at(-1)).toBe(VideoQuality.MEDIUM);
    // At or below the floor it is asked by quality, not size (width 0).
    expect([sized.last()?.width, sized.last()?.quality]).toEqual([0, VideoQuality.MEDIUM]);
  });

  // Review of #2556: heights a share can publish that tie its layers (an
  // odd capture rounded by the SDK; a three-layer share shrunk). A tile at
  // or below the floor is asked the floor by quality; by size the server
  // would take the higher of two of one height.
  it('at or below its floor, with layers of tied heights, is asked MEDIUM by quality', () => {
    const tied: readonly (readonly Layer[])[] = [
      [{ quality: VideoQuality.LOW, width: 320, height: 159 }, { quality: VideoQuality.MEDIUM, width: 1280, height: 638 }, { quality: VideoQuality.HIGH, width: 1282, height: 638 }],
      [{ quality: VideoQuality.LOW, width: 320, height: 180 }, { quality: VideoQuality.MEDIUM, width: 1280, height: 720 }, { quality: VideoQuality.HIGH, width: 1280, height: 720 }],
      [{ quality: VideoQuality.LOW, width: 320, height: 180 }, { quality: VideoQuality.MEDIUM, width: 320, height: 180 }, { quality: VideoQuality.HIGH, width: 320, height: 180 }],
    ];
    for (const layers of tied) {
      const ask = pictureAsk('sized', layers, { width: 208, height: 117 }, 1);
      expect(ask, JSON.stringify(layers)).toEqual({ quality: VideoQuality.MEDIUM, size: null });
      expect(chosen(layers, { disabled: false, quality: ask.quality, width: 0, height: 0 })).toBe(1);
    }
  });

  // Review of #2556: a screen gone from a density of 3 to 1 while watching.
  it('is asked again when the screen becomes less dense, never below its floor, and follows a resize', () => {
    setDensity(3);
    const share = played(small, 'sized', 300, 200);
    // Dense (the SDK's density, at most 2): 600×400 in device pixels.
    expect([share.last()?.width, share.last()?.height]).toEqual([600, 400]);
    expect(share.layers().at(-1)).toBe(VideoQuality.HIGH);
    setDensity(1);
    vi.advanceTimersByTime(1_000);
    // 300×200 is below the floor's 480×270: the floor, asked by quality.
    expect([share.last()?.width, share.last()?.quality]).toEqual([0, VideoQuality.MEDIUM]);
    expect(share.layers().at(-1)).toBe(VideoQuality.MEDIUM);
    // Larger, it is sized up, to the top.
    share.size.width = 960;
    share.size.height = 540;
    resized();
    vi.advanceTimersByTime(1_000);
    expect(share.layers().at(-1)).toBe(VideoQuality.HIGH);
    expect(Math.min(...share.layers())).toBeGreaterThanOrEqual(VideoQuality.MEDIUM);
    expect(share.last()?.disabled).toBe(false);
  });

  it('held, is the layer above the preview however large its tile; sized, takes the top in a tile large enough', () => {
    expect(played(hd, 'held', 2560, 1440).layers().at(-1)).toBe(VideoQuality.MEDIUM);
    expect(played(hd, 'sized', 1920, 1080).layers().at(-1)).toBe(VideoQuality.HIGH);
  });

  it('has the layer above the preview as its floor: 720p, else the top; none without a preview layer', () => {
    expect(floorOf(hd)).toEqual({ width: 1280, height: 720 });
    expect(floorOf(two)).toEqual({ width: 1280, height: 720 });
    expect(floorOf(portrait)).toEqual({ width: 270, height: 480 });
    // Asked, the floor clears the preview layer less the server's tolerance.
    expect(floorAsked(hd)).toEqual({ width: 1280, height: 720 });
    expect(floorAsked(close)).toEqual({ width: 336, height: 202 });
    expect(floorAsked(near)).toEqual({ width: 321, height: 202 });
    // The least such height: asked, each floor is the layer above the
    // preview, not the preview and not past it to the top.
    for (const layers of [hd, two, portrait, close, near, level]) {
      const asked = floorAsked(layers);
      if (asked === null) throw new Error('no floor');
      expect(chosen(layers, { disabled: false, quality: 0, ...asked }), JSON.stringify(layers)).toBe(1);
    }
    expect(floorOf([{ quality: 0, width: 1280, height: 720 }, { quality: 1, width: 1920, height: 1080 }])).toBeNull();
  });

  // Why a watched picture is not the SDK's to size: the wide, shallow tile
  // of the review, held at MEDIUM, is sent the preview layer.
  it("would be the preview layer through the SDK's own sizing", () => {
    const share = subscribed(portrait);
    share.pub.setVideoQuality(VideoQuality.MEDIUM);
    share.track.attach(tile(625, 200).el);
    vi.advanceTimersByTime(1_000);
    expect(share.layers()).toContain(VideoQuality.LOW);
  });
});

// Whether a watched picture flows: paused in a page hidden for the SDK's
// delay, as its own elements are, unless it is in picture-in-picture; and
// never, across a tile's remount, asking anything below its floor.
describe("a watched stream's flow", () => {
  let hidden = false;
  const setHidden = (value: boolean) => {
    hidden = value;
    document.dispatchEvent(new Event('visibilitychange'));
  };
  beforeEach(() => {
    hidden = false;
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => (hidden ? 'hidden' : 'visible') });
  });
  // An enabled request below the floor: what must never be sent.
  const medium: number = VideoQuality.MEDIUM;
  const belowFloor = (share: ReturnType<typeof played>) => share.layers().filter((l) => l >= 0 && l < medium);

  it('pauses in a page hidden for five seconds, and resumes at once when it is shown', () => {
    const share = played(hd, 'held', 1280, 720);
    setHidden(true);
    vi.advanceTimersByTime(4_900);
    expect(share.last()?.disabled).toBe(false);
    vi.advanceTimersByTime(300);
    expect(share.last()?.disabled).toBe(true);
    setHidden(false);
    vi.advanceTimersByTime(0);
    expect(share.last()?.disabled).toBe(false);
    expect(belowFloor(share)).toEqual([]);
  });

  it('flows on in picture-in-picture while the page is hidden', () => {
    const share = played(hd, 'sized', 1280, 720);
    const pip = Object.assign(new EventTarget(), { width: 480, height: 270 });
    Object.defineProperty(document, 'pictureInPictureElement', { configurable: true, value: share.el });
    const enter = new Event('enterpictureinpicture');
    Object.defineProperty(enter, 'pictureInPictureWindow', { value: pip });
    share.el.dispatchEvent(enter);
    setHidden(true);
    vi.advanceTimersByTime(10_000);
    expect(share.last()?.disabled).toBe(false);
    expect(belowFloor(share)).toEqual([]);
  });

  it('asks nothing below its floor when its tile is remounted, held or sized', () => {
    for (const role of ['held', 'sized'] as const) {
      const share = played(hd, role, 208, 117);
      share.stop();
      vi.advanceTimersByTime(1_000);
      expect(share.last()?.disabled, `${role}: no tile, paused`).toBe(true);
      const again = tile(208, 117);
      const ask = () => { askPicture(share.pub, pictureAsk(role, hd, shownSize(again.el))); };
      ownPicture(share.track, again.el, ask);
      ask();
      vi.advanceTimersByTime(1_000);
      expect(belowFloor(share), role).toEqual([]);
      expect(share.last()?.disabled, role).toBe(false);
      expect(share.layers().at(-1), role).toBeGreaterThanOrEqual(VideoQuality.MEDIUM);
    }
  });

  it('asks nothing below its floor going from its preview to its watched tile', () => {
    const share = played(hd, 'preview', 208, 117);
    share.mark();
    // Watch stream: the stream is held, the preview's tile goes, the watched
    // tile comes.
    askPicture(share.pub, pictureAsk('held', hd, null));
    share.stop();
    const watched = tile(208, 117);
    ownPicture(share.track, watched.el, () => undefined);
    vi.advanceTimersByTime(1_000);
    expect(belowFloor(share)).toEqual([]);
    expect(share.last()?.disabled).toBe(false);
  });
});
