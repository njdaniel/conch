// The desktop save of a DM file (issue #2312): the native service sends the
// request with main's own credential, so the page waits for a credential
// replacement and checks the sign-in before calling it, as every DM request does.
import { beforeEach, describe, expect, it, vi } from 'vitest';

const saveFile = vi.hoisted(() => vi.fn<(file: { conversation: number; file: number }) => Promise<'saved'>>());
const ready = vi.hoisted(() => vi.fn<(signal: AbortSignal) => Promise<'ready' | 'unauthorized' | 'stale'>>());
vi.mock('../platform', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../platform')>();
  return { ...actual, platform: { ...actual.platform, services: { ...actual.platform.services, saveFile } } };
});
vi.mock('../api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../api')>();
  return { ...actual, dmTransport: { ...actual.dmTransport, ready } };
});

import { dmApi } from './api';

beforeEach(() => {
  saveFile.mockReset();
  saveFile.mockResolvedValue('saved');
  ready.mockReset();
});

describe('dmApi.saveFile', () => {
  it('waits for a credential replacement before the native request, and then sends', async () => {
    let settle: (go: 'ready') => void = () => undefined;
    ready.mockReturnValue(new Promise((resolve) => { settle = resolve; }));
    const saving = dmApi.saveFile?.(12, 41);
    await Promise.resolve();
    expect(saveFile).not.toHaveBeenCalled();
    settle('ready');
    expect(await saving).toEqual({ ok: true, value: null });
    expect(saveFile).toHaveBeenCalledExactlyOnceWith({ conversation: 12, file: 41 });
  });

  it.each([
    { go: 'unauthorized' as const, failure: 'unauthorized' },
    { go: 'stale' as const, failure: 'network' },
  ])('never sends when the sign-in is $go', async ({ go, failure }) => {
    ready.mockResolvedValue(go);
    expect(await dmApi.saveFile?.(12, 41)).toEqual({ ok: false, failure });
    expect(saveFile).not.toHaveBeenCalled();
  });
});
