// Live stream previews (issue #2556, voice-multi-share.md §7.6): which
// streams preview and how, and the stream tile that shows one. No SDK, no
// network, no device: the client is a recording fake, and the browser's
// IntersectionObserver and page visibility are stubbed.
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { dataSaver, maxPreviews, offersPreview, previewed, previewMode, stillEveryMs, stillForMs } from './previews';
import { StreamPreview, type PreviewClient } from './StreamPreview';

describe('which streams preview', () => {
  it('moves on a wide window, is a still on a phone, and is off under a data saver', () => {
    expect(previewMode(false, false)).toBe('live');
    expect(previewMode(true, false)).toBe('still');
    expect(previewMode(false, true)).toBe('off');
    expect(previewMode(true, true)).toBe('off');
  });

  it('takes the first maxPreviews in the streams order, never the own, a watched one or one without a preview layer', () => {
    expect(maxPreviews).toBe(4);
    expect([...previewed([8, 9, 10, 11, 12, 13], new Set(), 7, 'live')]).toEqual([8, 9, 10, 11]);
    expect([...previewed([7, 8, 9, 10, 11, 12], new Set([9]), 7, 'live')]).toEqual([8, 10, 11, 12]);
    expect([...previewed([8, 9, 10, 11, 12], new Set(), 7, 'still', new Set([8]))]).toEqual([9, 10, 11, 12]);
    expect([...previewed([8, 9], new Set(), 7, 'off')]).toEqual([]);
  });

  it('previews a publication only where its lowest layer is a preview layer', () => {
    expect(offersPreview([{ quality: 0, width: 320, height: 180 }, { quality: 2, width: 1920, height: 1080 }])).toBe(true);
    // In any order, and on end for a portrait share.
    expect(offersPreview([{ quality: 1, width: 1280, height: 720 }, { quality: 0, width: 180, height: 320 }])).toBe(true);
    // Another client's share: 720p at the bottom.
    expect(offersPreview([{ quality: 0, width: 1280, height: 720 }, { quality: 1, width: 1920, height: 1080 }])).toBe(false);
    // One layer is the top, whatever its size; none listed is none offered.
    expect(offersPreview([{ quality: 0, width: 320, height: 180 }])).toBe(false);
    expect(offersPreview([])).toBe(false);
    expect(offersPreview(undefined)).toBe(false);
  });

  it("reads the browser's data saver where it has one", () => {
    expect(dataSaver()).toBe(false);
    vi.stubGlobal('navigator', Object.assign(Object.create(navigator) as Navigator, { connection: Object.assign(new EventTarget(), { saveData: true }) }));
    expect(dataSaver()).toBe(true);
  });
});

// A client that records what the tile asks of it.
function fakeClient(cap = maxPreviews) {
  const running = new Set<number>();
  const calls: string[] = [];
  const elements = new Map<number, HTMLVideoElement | null>();
  const client: PreviewClient = {
    previewStream: (principal, on) => {
      calls.push(`${on ? 'start' : 'stop'} ${String(principal)}`);
      if (!on) {
        running.delete(principal);
        return false;
      }
      if (!running.has(principal) && running.size >= cap) return false;
      running.add(principal);
      return true;
    },
    attachPreview: (principal, el) => { elements.set(principal, el); },
  };
  return { client, running, calls, elements };
}

// An IntersectionObserver the test drives: each observed element is reported
// in or out of view when the test says.
class Observer {
  static all: Observer[] = [];
  readonly targets: Element[] = [];
  constructor(private readonly callback: IntersectionObserverCallback) {
    Observer.all.push(this);
  }
  observe(el: Element): void { this.targets.push(el); }
  unobserve(): void { /* not used */ }
  disconnect(): void { this.targets.length = 0; }
  takeRecords(): IntersectionObserverEntry[] { return []; }
  static show(visible: boolean): void {
    for (const o of Observer.all) {
      const entries = o.targets.map((target) => ({ target, isIntersecting: visible }) as IntersectionObserverEntry);
      if (entries.length > 0) act(() => { o.callback(entries, o as unknown as IntersectionObserver); });
    }
  }
}

let hidden = false;
beforeEach(() => {
  hidden = false;
  Observer.all = [];
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => (hidden ? 'hidden' : 'visible') });
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  Reflect.deleteProperty(document, 'visibilityState');
});

const setHidden = (value: boolean) => {
  hidden = value;
  act(() => { document.dispatchEvent(new Event('visibilitychange')); });
};

describe('the stream tile', () => {
  it('shows LIVE, the sharer and the declared quality (never worded as requested), a muted preview and Watch stream, with no audio element', () => {
    const t = fakeClient();
    const watch = vi.fn();
    render(<StreamPreview client={t.client} principal={8} name="bea" quality="1080p · 30 fps" preview onWatch={watch} />);
    const tile = screen.getByRole('region', { name: "bea's stream" });
    expect(tile.textContent).toContain('bea · LIVE · 1080p · 30 fps');
    expect(tile.textContent).not.toContain('Requested');
    const video = within(tile).getByLabelText<HTMLVideoElement>("Preview of bea's screen");
    expect(video.muted).toBe(true);
    expect(tile.querySelector('audio')).toBeNull();
    expect(t.calls).toEqual(['start 8']);
    expect(t.elements.get(8)).toBe(video);
    fireEvent.click(within(tile).getByRole('button', { name: 'Watch stream' }));
    expect(watch).toHaveBeenCalledTimes(1);
  });

  it('is the still card without a preview: no picture, nothing subscribed, and Watch stream', () => {
    const t = fakeClient();
    render(<StreamPreview client={t.client} principal={8} name="bea" quality={null} preview={false} onWatch={() => undefined} />);
    const tile = screen.getByRole('region', { name: "bea's stream" });
    expect(tile.querySelector('video')).toBeNull();
    expect(within(tile).getByRole('button', { name: 'Watch stream' })).toBeTruthy();
    expect(t.calls).toEqual([]);
  });

  it('stops while the page is hidden and starts again when it is shown', () => {
    const t = fakeClient();
    render(<StreamPreview client={t.client} principal={8} name="bea" quality={null} preview onWatch={() => undefined} />);
    expect([...t.running]).toEqual([8]);
    setHidden(true);
    expect([...t.running]).toEqual([]);
    expect(t.elements.get(8)).toBeNull();
    setHidden(false);
    expect([...t.running]).toEqual([8]);
    expect(t.calls).toEqual(['start 8', 'stop 8', 'start 8']);
  });

  it('keeps the last decoded frame on its canvas when it stops, so the tile does not go black', () => {
    const drawImage = vi.fn();
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({ drawImage } as unknown as CanvasRenderingContext2D);
    const t = fakeClient();
    render(<StreamPreview client={t.client} principal={8} name="bea" quality={null} preview picture onWatch={() => undefined} />);
    const tile = screen.getByRole('region', { name: "bea's stream" });
    const video = within(tile).getByLabelText<HTMLVideoElement>("Preview of bea's screen");
    const canvas = tile.querySelector('canvas');
    expect(canvas?.classList.contains('empty')).toBe(true);
    Object.defineProperty(video, 'videoWidth', { configurable: true, value: 320 });
    Object.defineProperty(video, 'videoHeight', { configurable: true, value: 180 });
    setHidden(true);
    expect(drawImage).toHaveBeenCalledWith(video, 0, 0);
    expect([canvas?.width, canvas?.height]).toEqual([320, 180]);
    expect(canvas?.classList.contains('empty')).toBe(false);
  });

  it('keeps nothing from a preview that never decoded a frame', () => {
    const drawImage = vi.fn();
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({ drawImage } as unknown as CanvasRenderingContext2D);
    const t = fakeClient();
    render(<StreamPreview client={t.client} principal={8} name="bea" quality={null} preview onWatch={() => undefined} />);
    setHidden(true);
    expect(drawImage).not.toHaveBeenCalled();
    expect(screen.getByRole('region', { name: "bea's stream" }).querySelector('canvas')?.classList.contains('empty')).toBe(true);
  });

  it('starts only once on screen, and stops when scrolled away', () => {
    vi.stubGlobal('IntersectionObserver', Observer);
    const t = fakeClient();
    render(<StreamPreview client={t.client} principal={8} name="bea" quality={null} preview onWatch={() => undefined} />);
    expect(t.calls).toEqual([]);
    Observer.show(true);
    expect([...t.running]).toEqual([8]);
    Observer.show(false);
    expect([...t.running]).toEqual([]);
    expect(t.calls).toEqual(['start 8', 'stop 8']);
  });

  it('on a phone is a still: subscribed for a moment, then let go until the next refresh', () => {
    vi.useFakeTimers();
    const t = fakeClient();
    render(<StreamPreview client={t.client} principal={8} name="bea" quality={null} preview still onWatch={() => undefined} />);
    expect([...t.running]).toEqual([8]);
    act(() => { vi.advanceTimersByTime(stillForMs); });
    expect([...t.running]).toEqual([]);
    act(() => { vi.advanceTimersByTime(stillEveryMs - stillForMs - 1); });
    expect([...t.running]).toEqual([]);
    act(() => { vi.advanceTimersByTime(1); });
    expect([...t.running]).toEqual([8]);
    expect(t.calls).toEqual(['start 8', 'stop 8', 'start 8']);
  });

  it('attaches nothing when the client refuses a preview beyond its cap', () => {
    const t = fakeClient(0);
    render(<StreamPreview client={t.client} principal={8} name="bea" quality={null} preview onWatch={() => undefined} />);
    expect(t.calls).toEqual(['start 8']);
    expect(t.elements.has(8)).toBe(false);
  });

  it('lets the preview go when the tile goes', () => {
    const t = fakeClient();
    const { unmount } = render(<StreamPreview client={t.client} principal={8} name="bea" quality={null} preview onWatch={() => undefined} />);
    unmount();
    expect(t.calls).toEqual(['start 8', 'stop 8']);
    expect(t.elements.get(8)).toBeNull();
  });
});
