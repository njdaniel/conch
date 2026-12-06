// Live stream previews (issue #2556; voice-multi-share.md §7.6): a small
// moving picture on each unwatched stream tile, so that the person sees what
// everyone shares before choosing one to Watch. This module is the policy:
// which streams may preview, in what form, and whether a publication offers a
// layer small enough to preview at all. The subscription itself is the
// adapter's (sdk.ts setPreviews) and the tile is StreamPreview.tsx.
//
// A preview is a picture alone. It never subscribes to a share's sound, and
// its tile has no audio element: sound plays only once the person watches.
import { useEffect, useState, type RefObject } from 'react';

// The preview layer every share of this client publishes beneath its others
// (sdk.ts shareEncodings): 320×180 at 5 fps and at most 100 kbps.
export const previewLayer = { width: 320, height: 180, maxBitrate: 100_000, maxFramerate: 5 } as const;

// At most this many previews are subscribed at once, whatever the room holds
// (it may hold six streams, voice-multi-share.md §4). Beyond it a tile shows
// the still card: LIVE, the sharer and Watch stream.
export const maxPreviews = 4;

// The largest lowest layer a preview may take, by its longer side. A
// publication whose lowest layer is larger (a share from a client without
// the preview layer, whose lowest is 720p at 2 Mbps) is not previewed: its
// tile keeps the still card.
export const previewLongestSide = 640;

// A phone's preview is a still refreshed slowly: subscribed for stillForMs,
// its last frame kept, then let go until the next refresh.
export const stillEveryMs = 30_000;
export const stillForMs = 3_000;

// How previews run here: moving, a still refreshed slowly (a phone), or not
// at all (the browser's data saver is on).
export type PreviewMode = 'live' | 'still' | 'off';

export function previewMode(phone: boolean, saveData: boolean): PreviewMode {
  if (saveData) return 'off';
  return phone ? 'still' : 'live';
}

// previewed is which streams get a preview: in the streams' order (claim
// start), never the person's own, never one watched (its tile is the player),
// never one whose publisher offers no preview layer, and at most maxPreviews.
export function previewed(streams: readonly number[], watched: ReadonlySet<number>, own: number | null, mode: PreviewMode, unavailable: ReadonlySet<number> = new Set()): ReadonlySet<number> {
  if (mode === 'off') return new Set();
  const out = new Set<number>();
  for (const principal of streams) {
    if (out.size >= maxPreviews) break;
    if (principal === own || watched.has(principal) || unavailable.has(principal)) continue;
    out.add(principal);
  }
  return out;
}

// One simulcast layer of a publication, as LiveKit lists it (TrackInfo.layers;
// quality 0 is LOW).
export interface Layer {
  readonly quality: number;
  readonly width: number;
  readonly height: number;
}

// offersPreview says whether a publication's lowest layer is a preview layer:
// it has lower layers at all, and its lowest is no larger than
// previewLongestSide. A single-layer publication never is (its only layer is
// its top, at up to 2 Mbps even for a small capture).
export function offersPreview(layers: readonly Layer[] | undefined): boolean {
  if (layers === undefined || layers.length < 2) return false;
  let lowest: Layer | undefined;
  for (const layer of layers) if (lowest === undefined || layer.quality < lowest.quality) lowest = layer;
  if (lowest === undefined) return false;
  return Math.max(lowest.width, lowest.height) <= previewLongestSide;
}

// The browser's data saver (the Network Information API's saveData), where it
// is offered: Chromium on Android and elsewhere. Absent, it is off.
interface SaveDataConnection extends EventTarget {
  readonly saveData?: boolean;
}

function connectionOf(): SaveDataConnection | undefined {
  const nav = navigator as Navigator & { readonly connection?: SaveDataConnection };
  return nav.connection;
}

export function dataSaver(): boolean {
  return connectionOf()?.saveData === true;
}

// useDataSaver follows the data saver while the page is open.
export function useDataSaver(): boolean {
  const [on, setOn] = useState(dataSaver);
  useEffect(() => {
    const connection = connectionOf();
    if (connection === undefined) return;
    const changed = () => { setOn(dataSaver()); };
    connection.addEventListener('change', changed);
    return () => { connection.removeEventListener('change', changed); };
  }, []);
  return on;
}

// usePreviewShown says whether a preview's tile can be seen: on screen (an
// IntersectionObserver, where the browser has one) and in a page that is not
// hidden. A preview is subscribed only while it is.
export function usePreviewShown(target: RefObject<Element | null>): boolean {
  const observable = typeof IntersectionObserver !== 'undefined';
  // Until the observer first answers, a tile is taken for off screen, so
  // that a tile scrolled away is never subscribed on the way in.
  const [inView, setInView] = useState(!observable);
  const [pageShown, setPageShown] = useState(() => document.visibilityState !== 'hidden');
  useEffect(() => {
    const el = target.current;
    if (!observable || el === null) return;
    const observer = new IntersectionObserver((entries) => {
      for (const entry of entries) if (entry.target === el) setInView(entry.isIntersecting);
    });
    observer.observe(el);
    return () => { observer.disconnect(); };
  }, [observable, target]);
  useEffect(() => {
    const changed = () => { setPageShown(document.visibilityState !== 'hidden'); };
    document.addEventListener('visibilitychange', changed);
    return () => { document.removeEventListener('visibilitychange', changed); };
  }, []);
  return inView && pageShown;
}
