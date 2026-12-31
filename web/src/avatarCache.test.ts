import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { FileResult } from './api';
import { AvatarCache } from './avatarCache';
import * as image from './image';

const valid: image.ImageValidationResult = { ok: true, value: { format: 'png', width: 256, height: 256 } };
const bytes = new Blob(['image bytes'], { type: 'image/png' });
const picture: FileResult<Blob> = { ok: true, value: bytes };
const revoke = vi.fn();
const make = vi.fn();

beforeEach(() => {
  let next = 0;
  make.mockReset().mockImplementation(() => `blob:picture-${String(++next)}`);
  revoke.mockClear();
  vi.stubGlobal('URL', class extends URL {
    static override createObjectURL = make;
    static override revokeObjectURL = revoke;
  });
  vi.spyOn(image, 'validateImage').mockResolvedValue(valid);
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe('AvatarCache', () => {
  it('shares pending and completed reads and only validates a version once', async () => {
    const fetch = vi.fn().mockResolvedValue(picture);
    const cache = new AvatarCache(fetch);
    const updated = vi.fn();
    const stop = cache.subscribe('7:a', updated);
    await Promise.all([cache.request('7:a', 7, 'a', null), cache.request('7:a', 7, 'a', null)]);
    await cache.request('7:a', 7, 'a', null);
    expect(fetch).toHaveBeenCalledOnce();
    expect(image.validateImage).toHaveBeenCalledExactlyOnceWith(bytes);
    expect(cache.snapshot('7:a').url).toBe('blob:picture-1');
    expect(updated).toHaveBeenCalledOnce();
    stop();
  });

  it('revokes the least recently used URL and can load the evicted version again', async () => {
    const fetch = vi.fn().mockResolvedValue(picture);
    const cache = new AvatarCache(fetch, 2);
    await cache.request('7:a', 7, 'a', null);
    await cache.request('7:b', 7, 'b', null);
    await cache.request('7:a', 7, 'a', null);
    await cache.request('8:a', 8, 'a', null);
    expect(fetch).toHaveBeenCalledTimes(3);
    expect(revoke).toHaveBeenCalledExactlyOnceWith('blob:picture-2');
    expect(cache.snapshot('7:b').url).toBeNull();
    expect(cache.snapshot('7:a').url).toBe('blob:picture-1');
    expect(cache.snapshot('8:a').url).toBe('blob:picture-3');
    await cache.request('7:b', 7, 'b', null);
    expect(fetch).toHaveBeenCalledTimes(4);
    expect(cache.snapshot('7:b').url).toBe('blob:picture-4');
  });

  it('backs off transient failures for 30 seconds and then caps the delay at two minutes', async () => {
    vi.useFakeTimers();
    const fetch = vi.fn()
      .mockRejectedValueOnce(new TypeError('Disconnected'))
      .mockResolvedValueOnce({ ok: false, failure: 'network' })
      .mockResolvedValueOnce({ ok: false, failure: 'network' })
      .mockResolvedValue(picture);
    const cache = new AvatarCache(fetch);
    const ask = () => cache.request('7:a', 7, 'a', null);
    await ask();
    for (const [i, delay] of [30_000, 120_000, 120_000].entries()) {
      await vi.advanceTimersByTimeAsync(delay - 1);
      await ask();
      expect(fetch).toHaveBeenCalledTimes(i + 1);
      await vi.advanceTimersByTimeAsync(1);
      await Promise.all([ask(), ask()]);
      expect(fetch).toHaveBeenCalledTimes(i + 2);
    }
    expect(cache.snapshot('7:a').url).toBe('blob:picture-1');
  });

  it('on revoke-all clears pictures and aborts an in-flight read without repopulating from its late answer', async () => {
    let deliver: (result: FileResult<Blob>) => void = () => {};
    const late = new Promise<FileResult<Blob>>((resolve) => { deliver = resolve; });
    const fetch = vi.fn<(id: number, hash: string, signal: AbortSignal) => Promise<FileResult<Blob>>>()
      .mockResolvedValueOnce(picture).mockResolvedValueOnce(picture).mockReturnValueOnce(late).mockResolvedValue(picture);
    const cache = new AvatarCache(fetch);
    await cache.request('1:a', 1, 'a', null);
    await cache.request('2:b', 2, 'b', null);
    const first = cache.request('3:c', 3, 'c', null);
    cache.revokeAll();
    expect(fetch.mock.calls[2]?.[2].aborted).toBe(true);
    expect(revoke.mock.calls).toEqual([['blob:picture-1'], ['blob:picture-2']]);
    expect(cache.snapshot('1:a').url).toBeNull();
    const second = cache.request('3:c', 3, 'c', null);
    deliver(picture);
    await Promise.all([first, second]);
    expect(cache.snapshot('3:c').url).toBe('blob:picture-3');
    expect(make).toHaveBeenCalledTimes(3);
  });

  // Small faces: in voice and in the direct messages (issue #3763).
  describe('small faces', () => {
    // A cache whose loads the test answers, and what was asked for.
    const held = (capacity = 200) => {
      const waiting = new Map<number, () => void>();
      const asked: number[] = [];
      const cache = new AvatarCache((id) => {
        asked.push(id);
        return new Promise((resolve) => { waiting.set(id, () => { resolve(picture); }); });
      }, capacity);
      const show = (id: number, behind: boolean) => {
        const key = `${String(id)}:a`;
        const ask = () => { void cache.request(key, id, 'a', null, behind); };
        let generation = 0;
        // As useAvatar does: asks again when its generation moves on.
        const stop = cache.subscribe(key, () => {
          const now = cache.snapshot(key).generation;
          if (now === generation) return;
          generation = now;
          ask();
        }, behind);
        ask();
        return stop;
      };
      const settle = async () => { for (let i = 0; i < 20; i++) await Promise.resolve(); };
      const answer = async (...ids: number[]) => {
        for (const id of ids) {
          waiting.get(id)?.();
          waiting.delete(id);
        }
        await settle();
      };
      const shown = (...ids: number[]) => ids.filter((id) => cache.snapshot(`${String(id)}:a`).url !== null);
      return { cache, asked, show, answer, shown, settle };
    };

    it('load four at a time, and a message\'s picture does not wait for them', async () => {
      const { asked, show, answer, shown } = held();
      for (let id = 1; id <= 10; id++) show(id, true);
      expect(asked).toEqual([1, 2, 3, 4]);
      show(50, false);
      show(9, false);
      expect(asked).toEqual([1, 2, 3, 4, 50, 9]);
      await answer(1);
      expect(asked).toEqual([1, 2, 3, 4, 50, 9, 5]);
      await answer(2, 3, 4, 5, 9, 50);
      await answer(6, 7, 8, 10);
      expect([...asked].sort((a, b) => a - b)).toEqual([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 50]);
      expect(shown(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 50)).toHaveLength(11);
    });

    it('that are gone before their turn are not loaded', async () => {
      const { asked, show, answer } = held();
      const stops = [1, 2, 3, 4, 5, 6].map((id) => show(id, true));
      stops[4]?.();
      await answer(1, 2, 3, 4);
      expect(asked).toEqual([1, 2, 3, 4, 6]);
    });

    it('never take the place of a picture that is shown, and come in when one is free', async () => {
      const { asked, show, answer, shown } = held(2);
      const stop = show(1, false);
      show(2, false);
      await answer(1, 2);
      show(3, true);
      expect(asked).toEqual([1, 2]);
      stop();
      expect(asked).toEqual([1, 2, 3]);
      await answer(3);
      expect(shown(1, 2, 3)).toEqual([2, 3]);
    });

    it('give their place to a message\'s picture, before another message\'s', async () => {
      const { asked, show, answer, shown } = held(2);
      show(1, false);
      show(2, true);
      await answer(1, 2);
      show(3, false);
      await answer(3);
      expect(shown(1, 2, 3)).toEqual([1, 3]);
      // The face does not ask again while both places are in use.
      expect(asked).toEqual([1, 2, 3]);
    });

    it('waiting when the session ends are not loaded for the next', async () => {
      const { cache, asked, answer } = held();
      for (let id = 1; id <= 6; id++) void cache.request(`${String(id)}:a`, id, 'a', null, true);
      cache.revokeAll();
      await answer(1, 2, 3, 4);
      expect(asked).toEqual([1, 2, 3, 4]);
    });
  });
});
