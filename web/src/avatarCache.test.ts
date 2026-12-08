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
});
