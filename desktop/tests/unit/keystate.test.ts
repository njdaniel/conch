import { mkdir, mkdtemp, rm, utimes, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { holdsKey, KEY_BOUND_MS, KEY_EVERY_MS, KeyState, keyStateFor, WRITER_DONE_MS, type LocalState } from '../../main/keystate.ts';

const state = (key: unknown): string => JSON.stringify({ browser: {}, os_crypt: { audit_enabled: true, encrypted_key: key } });
const sealed = (text: string): string => Buffer.from(text, 'latin1').toString('base64');
const WITH_KEY = state(sealed('DPAPI\x01\x00\x00\x00blob'));

describe('holdsKey (issue #3820)', () => {
  it.each([
    ['a key sealed with DPAPI', WITH_KEY, true],
    ['no os_crypt', JSON.stringify({ browser: {} }), false],
    ['os_crypt without the key', JSON.stringify({ os_crypt: { audit_enabled: true } }), false],
    ['an empty key', state(''), false],
    ['only the prefix', state(sealed('DPAPI')), false],
    ['a key of another form', state(sealed('v10something')), false],
    ['a key that is no text', state(7), false],
    ['os_crypt that is no object', JSON.stringify({ os_crypt: null }), false],
    ['a document that is no object', 'null', false],
    ['an empty file', '', false],
    ['a file cut short', WITH_KEY.slice(0, -4), false],
  ])('%s', (_name, text, want) => {
    expect(holdsKey(text)).toBe(want);
  });
});

describe('the file in the app’s folder', () => {
  let dir = '';
  const started = Date.now();
  beforeEach(async () => {
    dir = await mkdtemp(join(tmpdir(), 'conch-keystate-'));
  });
  afterEach(async () => {
    await rm(dir, { recursive: true, force: true });
  });
  const file = (): string => join(dir, 'Local State');
  const written = async (text: string, at: number): Promise<void> => {
    await writeFile(file(), text);
    await utimes(file(), at / 1000, at / 1000);
  };

  it.each([
    ['absent', () => Promise.resolve(), 0, false],
    ['without the key', () => written(JSON.stringify({ browser: {} }), started + 10_000), 0, false],
    ['with the key, written by this run', () => written(WITH_KEY, started + 10_000), 0, true],
    ['unreadable', () => mkdir(file()).then(() => undefined), 0, false],
    ['with a key of an earlier run, which this run may be replacing', () => written(WITH_KEY, started - 60_000), 0, false],
    ['with a key of an earlier run, once the writer was due', () => written(WITH_KEY, started - 60_000), WRITER_DONE_MS, true],
  ])('%s', async (_name, arrange, later, want) => {
    await arrange();
    const key = keyStateFor('win32', dir, started, () => started + later);
    expect(key?.onDisk).toBe(false);
    expect(await key?.check()).toBe(want);
    expect(key?.onDisk).toBe(want);
  });

  it.each(['linux', 'darwin'])('is not asked on %s, whose key is never in it', (platform) => {
    expect(keyStateFor(platform, dir, started)).toBeNull();
  });
});

describe('waiting for the key', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });
  const absent = (): Promise<LocalState> => Promise.reject(new Error('ENOENT'));

  it('answers soon after the file holds the key, and asks no more after that', async () => {
    let read = absent;
    const reads = vi.fn(() => read());
    const startedAt = Date.now();
    const key = new KeyState({ read: reads, startedAt, now: Date.now });
    const answer = vi.fn();
    void key.wait().then(answer);
    void key.wait().then(answer);
    await vi.advanceTimersByTimeAsync(9_900);
    expect(answer).not.toHaveBeenCalled();
    read = () => Promise.resolve({ text: WITH_KEY, writtenAt: startedAt + 10_000 });
    await vi.advanceTimersByTimeAsync(KEY_EVERY_MS);
    expect(answer.mock.calls).toEqual([[true], [true]]);
    const asked = reads.mock.calls.length;
    expect(asked).toBeLessThanOrEqual(10_500 / KEY_EVERY_MS + 1);
    expect(await key.wait()).toBe(true);
    expect(await key.check()).toBe(true);
    expect(reads).toHaveBeenCalledTimes(asked);
  });

  it('an entry of an earlier run that was opened ends the wait', async () => {
    const key = new KeyState({ read: absent, startedAt: Date.now(), now: Date.now });
    const answer = vi.fn();
    void key.wait().then(answer);
    await vi.advanceTimersByTimeAsync(KEY_EVERY_MS);
    key.opened();
    await vi.advanceTimersByTimeAsync(KEY_EVERY_MS);
    expect(answer).toHaveBeenCalledWith(true);
  });

  it('ends at the bound without the key, and finds it later when asked again', async () => {
    let read = absent;
    const startedAt = Date.now();
    const key = new KeyState({ read: () => read(), startedAt, now: Date.now });
    const answer = vi.fn();
    void key.wait().then(answer);
    await vi.advanceTimersByTimeAsync(KEY_BOUND_MS + KEY_EVERY_MS);
    expect(answer).toHaveBeenCalledWith(false);
    expect(vi.getTimerCount()).toBe(0);
    read = () => Promise.resolve({ text: WITH_KEY, writtenAt: startedAt + 40_000 });
    expect(await key.check()).toBe(true);
  });
});
