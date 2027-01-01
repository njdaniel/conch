// The sharer's own preview is played one picture at a time (#2878). jsdom
// plays nothing, so the video here is an element whose play, pause and picture
// callbacks the test drives.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { playSelfPreview, selfPreviewEvery } from './selfPreview';

// A video that plays and pauses as a browser's does, events included.
// picture() draws one frame, if it is playing.
function screen() {
  const video = document.createElement('video');
  let paused = true;
  let id = 0;
  const waiting = new Map<number, () => void>();
  const plays = vi.fn();
  Object.defineProperty(video, 'paused', { get: () => paused });
  video.play = () => {
    plays();
    if (paused) {
      paused = false;
      video.dispatchEvent(new Event('play'));
    }
    return Promise.reject(new DOMException('cut short', 'AbortError'));
  };
  video.pause = () => {
    if (paused) return;
    paused = true;
    video.dispatchEvent(new Event('pause'));
  };
  video.requestVideoFrameCallback = (callback) => {
    waiting.set(++id, () => { callback(0, {} as VideoFrameCallbackMetadata); });
    return id;
  };
  video.cancelVideoFrameCallback = (handle) => { waiting.delete(handle); };
  const picture = () => {
    if (paused) return;
    const due = [...waiting.values()];
    waiting.clear();
    for (const callback of due) callback();
  };
  return { video, plays, picture, waiting, playing: () => !paused };
}

const inPictureInPicture = (video: Element | null) => {
  Object.defineProperty(document, 'pictureInPictureElement', { configurable: true, value: video });
};

describe('playSelfPreview', () => {
  beforeEach(() => { vi.useFakeTimers(); });
  afterEach(() => {
    vi.useRealTimers();
    Reflect.deleteProperty(document, 'pictureInPictureElement');
  });

  it('plays until a picture is drawn, then rests for a second, over and over', () => {
    const s = screen();
    playSelfPreview(s.video, true);
    for (let i = 0; i < 3; i++) {
      expect(s.playing(), 'waiting for a picture').toBe(true);
      s.picture();
      expect(s.playing(), 'a picture is drawn').toBe(false);
      vi.advanceTimersByTime(selfPreviewEvery - 1);
      expect(s.playing()).toBe(false);
      vi.advanceTimersByTime(1);
    }
    expect(s.plays).toHaveBeenCalledTimes(4);
  });

  it('waits playing for as long as no picture comes, with no timer, and shows the one that does', () => {
    const s = screen();
    playSelfPreview(s.video, true);
    vi.advanceTimersByTime(60_000);
    expect(s.playing()).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
    s.picture();
    expect(s.playing()).toBe(false);
  });

  it('tries again when the browser pauses it before a picture came', () => {
    const s = screen();
    playSelfPreview(s.video, true);
    s.video.pause();
    vi.advanceTimersByTime(selfPreviewEvery);
    expect(s.playing()).toBe(true);
    expect(s.waiting.size).toBe(1);
  });

  it('is paused with nothing running where it is not seen, and a new capture does not play there', () => {
    const s = screen();
    void s.video.play().catch(() => undefined);
    playSelfPreview(s.video, false);
    expect(s.playing()).toBe(false);
    void s.video.play().catch(() => undefined);
    expect(s.playing()).toBe(false);
    expect([vi.getTimerCount(), s.waiting.size]).toEqual([0, 0]);
  });

  it.each(['while a picture is awaited', 'while it rests'])('leaves nothing running when stopped %s', (when) => {
    const s = screen();
    const stop = playSelfPreview(s.video, true);
    if (when === 'while it rests') s.picture();
    stop();
    expect([vi.getTimerCount(), s.waiting.size]).toEqual([0, 0]);
    s.video.dispatchEvent(new Event('pause'));
    s.video.dispatchEvent(new Event('enterpictureinpicture'));
    expect([vi.getTimerCount(), s.waiting.size]).toEqual([0, 0]);
  });

  it.each([true, false])('plays every picture in Picture in Picture (tile shown: %s), and seldom again after it', (shown) => {
    const s = screen();
    playSelfPreview(s.video, shown);
    s.picture();
    inPictureInPicture(s.video);
    s.video.dispatchEvent(new Event('enterpictureinpicture'));
    for (let i = 0; i < 5; i++) s.picture();
    expect(s.playing()).toBe(true);
    expect([vi.getTimerCount(), s.waiting.size]).toEqual([0, 0]);
    inPictureInPicture(null);
    s.video.dispatchEvent(new Event('leavepictureinpicture'));
    s.picture();
    expect(s.playing()).toBe(false);
    expect(vi.getTimerCount()).toBe(shown ? 1 : 0);
  });

  it('leaves a browser without picture callbacks to its autoplay', () => {
    const s = screen();
    Reflect.deleteProperty(s.video, 'requestVideoFrameCallback');
    void s.video.play().catch(() => undefined);
    playSelfPreview(s.video, true)();
    expect(s.playing()).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
  });
});
