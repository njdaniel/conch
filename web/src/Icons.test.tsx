import { act, cleanup, fireEvent, render, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import type { FileResult } from './api';
import { Avatar } from './Icons';
import * as image from './image';
import { AvatarUnauthorized, clearAvatars } from './useAvatar';

const fetchAvatar = vi.hoisted(() => vi.fn<(id: number, sha256: string, signal: AbortSignal) => Promise<FileResult<Blob>>>());
vi.mock('./api', () => ({ fetchAvatar }));
vi.mock('./avatarCache', async (original) => {
  const { AvatarCache } = await original<typeof import('./avatarCache')>();
  return { AvatarCache: class extends AvatarCache {
    constructor(load: ConstructorParameters<typeof AvatarCache>[0]) { super(load, 2); }
  } };
});

const revoke = vi.fn();
const avatar = (root: Element) => root.querySelector('.avatar');
const bytes = new Blob(['picture']);

beforeEach(() => {
  let next = 0;
  fetchAvatar.mockReset().mockResolvedValue({ ok: true, value: bytes });
  vi.spyOn(image, 'validateImage').mockResolvedValue({ ok: true, value: { format: 'png', width: 4, height: 4 } });
  vi.stubGlobal('URL', class extends URL {
    static override createObjectURL = () => `blob:picture-${String(++next)}`;
    static override revokeObjectURL = revoke;
  });
});

afterEach(() => {
  cleanup();
  clearAvatars();
  vi.useRealTimers();
  revoke.mockClear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('uses the same decorative circle and initial when there is no avatar', () => {
  const { container } = render(<Avatar id={1} name="Ada" />);
  expect(avatar(container)?.getAttribute('data-initial')).toBe('A');
  expect(avatar(container)?.getAttribute('aria-hidden')).toBe('true');
  expect(fetchAvatar).not.toHaveBeenCalled();
});

it('shares a validated blob URL, changes when the hash changes, and returns to the initial after removal', async () => {
  const { container, rerender } = render(<><Avatar id={1} name="Ada" avatar="a" /><Avatar id={1} name="Ada" avatar="a" /></>);
  await waitFor(() => { expect(container.querySelectorAll('img')).toHaveLength(2); });
  expect([...container.querySelectorAll('img')].map((img) => [img.src, img.alt])).toEqual([['blob:picture-1', ''], ['blob:picture-1', '']]);
  expect(fetchAvatar).toHaveBeenCalledOnce();
  rerender(<Avatar id={1} name="Ada" avatar="b" />);
  expect(avatar(container)?.getAttribute('data-initial')).toBe('A');
  await waitFor(() => { expect(container.querySelector('img')?.src).toBe('blob:picture-2'); });
  rerender(<Avatar id={1} name="Ada" avatar={null} />);
  expect(container.querySelector('img')).toBeNull();
  expect(avatar(container)?.getAttribute('data-initial')).toBe('A');
});

it.each(['unavailable', 'invalid', 'invalid bytes'] as const)('falls back quietly and remembers %s for the version', async (failure) => {
  if (failure === 'invalid bytes') vi.mocked(image.validateImage).mockResolvedValue({ ok: false, failure: 'invalid' });
  else fetchAvatar.mockResolvedValue({ ok: false, failure });
  const consoleError = vi.spyOn(console, 'error');
  const { unmount, container } = render(<Avatar id={1} name="Ada" avatar="a" />);
  await act(async () => { await Promise.resolve(); });
  expect(container.querySelector('img')).toBeNull();
  expect(avatar(container)?.getAttribute('data-initial')).toBe('A');
  unmount();
  render(<Avatar id={1} name="Ada" avatar="a" />);
  expect(fetchAvatar).toHaveBeenCalledOnce();
  expect(consoleError).not.toHaveBeenCalled();
});

it('retries a transient failure after the cooldown while the avatar stays mounted', async () => {
  vi.useFakeTimers();
  fetchAvatar.mockResolvedValueOnce({ ok: false, failure: 'network' });
  const { container } = render(<Avatar id={1} name="Ada" avatar="a" />);
  await act(async () => {});
  expect(container.querySelector('img')).toBeNull();
  await act(async () => { await vi.advanceTimersByTimeAsync(29_999); });
  expect(fetchAvatar).toHaveBeenCalledOnce();
  await act(async () => { await vi.advanceTimersByTimeAsync(1); });
  expect(fetchAvatar).toHaveBeenCalledTimes(2);
  expect(container.querySelector('img')?.getAttribute('src')).toBe('blob:picture-1');
});

it('reloads an evicted avatar that stays mounted as soon as a cache slot can be reused', async () => {
  const photos = (ids: number[]) => ids.map((id) => <Avatar key={id} id={id} name={`Person ${String(id)}`} avatar="a" />);
  const { container, rerender } = render(photos([1, 2]));
  const sources = () => [...container.querySelectorAll('img')].map((img) => img.getAttribute('src'));
  await waitFor(() => { expect(sources()).toEqual(['blob:picture-1', 'blob:picture-2']); });
  rerender(photos([1, 2, 3]));
  await waitFor(() => { expect(sources()).toEqual(['blob:picture-2', 'blob:picture-3']); });
  expect(revoke).toHaveBeenCalledExactlyOnceWith('blob:picture-1');
  expect(fetchAvatar).toHaveBeenCalledTimes(3);
  rerender(photos([1, 3]));
  await waitFor(() => { expect(sources()).toEqual(['blob:picture-4', 'blob:picture-3']); });
  expect(fetchAvatar.mock.calls.map(([id]) => id)).toEqual([1, 2, 3, 1]);
});

it('reloads an evicted mounted picture without an unmount when a cache entry is already unused', async () => {
  const photos = (ids: number[]) => ids.map((id) => <Avatar key={id} id={id} name={`Person ${String(id)}`} avatar="a" />);
  const { container, rerender } = render(photos([1, 2]));
  await waitFor(() => { expect(container.querySelectorAll('img')).toHaveLength(2); });
  rerender(photos([1, 3]));
  await waitFor(() => {
    expect([...container.querySelectorAll('img')].map((img) => img.getAttribute('src'))).toEqual(['blob:picture-4', 'blob:picture-3']);
  });
  expect(fetchAvatar.mock.calls.map(([id]) => id)).toEqual([1, 2, 3, 1]);
});

it('revokes a failed img load and shows the initial in every copy', async () => {
  const { container } = render(<><Avatar id={1} name="Ada" avatar="a" /><Avatar id={1} name="Ada" avatar="a" /></>);
  const img = await waitFor(() => {
    const found = container.querySelector('img');
    if (found === null) throw new Error('No picture');
    return found;
  });
  fireEvent.error(img);
  expect(container.querySelectorAll('img')).toHaveLength(0);
  expect(container.querySelectorAll('.avatar[data-initial="A"]')).toHaveLength(2);
  expect(revoke).toHaveBeenCalledExactlyOnceWith('blob:picture-1');
  expect(fetchAvatar).toHaveBeenCalledOnce();
});

it('reports unauthorized to the session', async () => {
  fetchAvatar.mockResolvedValue({ ok: false, failure: 'unauthorized' });
  const unauthorized = vi.fn();
  render(<AvatarUnauthorized.Provider value={unauthorized}><Avatar id={1} name="Ada" avatar="a" /></AvatarUnauthorized.Provider>);
  await waitFor(() => { expect(unauthorized).toHaveBeenCalledOnce(); });
});
