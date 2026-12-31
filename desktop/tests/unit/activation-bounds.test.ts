// The size a profile's window hands to the next one (#3661): a switch or a
// sign-out replaces the window, and one that was full screen hands on the size
// it had before, never the screen's. No Electron: the windows are fakes.
import { EventEmitter } from 'node:events';
import { beforeEach, describe, expect, it, vi } from 'vitest';

const { createWindow } = vi.hoisted(() => ({ createWindow: vi.fn() }));
vi.mock('electron', () => ({}));
vi.mock('../../main/window.ts', () => ({ partitionFor: () => 'memory', createWindow }));

import { activationFactory, Live, type ActivationEnv } from '../../main/profiles/activation.ts';

const normal = { x: 100, y: 60, width: 800, height: 500 };
const screen = { x: 0, y: 0, width: 1600, height: 900 };

function fakeWindow(state: { readonly full: boolean; readonly maximized: boolean }) {
  const cleared = () => Promise.resolve();
  const window = Object.assign(new EventEmitter(), {
    isDestroyed: () => false,
    isFullScreen: () => state.full,
    isMaximized: () => state.maximized,
    getBounds: () => (state.full || state.maximized ? screen : normal),
    getNormalBounds: () => normal,
    destroy: () => { window.emit('closed'); },
    webContents: { session: { clearStorageData: cleared, clearCache: cleared, clearAuthCache: cleared, closeAllConnections: cleared } },
  });
  return window;
}

describe('the bounds of the next window', () => {
  beforeEach(() => { createWindow.mockReset(); });

  it.each([
    ['a plain window: its size', { full: false, maximized: false }, normal],
    ['a full-screen window: the size before', { full: true, maximized: false }, normal],
    ['a maximized window: none', { full: false, maximized: true }, undefined],
  ])('%s', async (_name, state, want) => {
    createWindow.mockImplementation(() => fakeWindow(state));
    const env = { packaged: false, appPath: '/x', manifest: {}, readUi: () => Promise.resolve(new Uint8Array()), connect: () => ({}), guard: {}, makeFiles: () => ({}), now: Date.now, log: () => undefined } as unknown as ActivationEnv;
    const open = activationFactory(env, new Live());
    const spec = { profile: null, token: null, onInvalid: () => undefined };
    const first = await open({ ...spec, generation: 1 });
    await first.destroy();
    await open({ ...spec, generation: 2 });
    expect((createWindow.mock.calls[1]?.[3] as { bounds?: unknown }).bounds).toEqual(want);
  });
});
