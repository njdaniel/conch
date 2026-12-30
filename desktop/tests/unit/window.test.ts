import { EventEmitter } from 'node:events';
import { BrowserWindow } from 'electron';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { DocumentGate } from '../../main/document.ts';
import type { SettingsFiles } from '../../main/settings.ts';

vi.mock('electron', () => ({ BrowserWindow: vi.fn() }));

const { createWindow, hideWindow, webPreferences, preloadPath, PARTITION, WindowMaximized } = await import('../../main/window.ts');

describe('webPreferences', () => {
  it('is exactly this object in the packaged build', () => {
    expect(webPreferences(true, '/app/out/preload/index.cjs')).toStrictEqual({
      nodeIntegration: false,
      contextIsolation: true,
      sandbox: true,
      webSecurity: true,
      webviewTag: false,
      spellcheck: false,
      navigateOnDragDrop: false,
      safeDialogs: true,
      nodeIntegrationInWorker: false,
      nodeIntegrationInSubFrames: false,
      allowRunningInsecureContent: false,
      experimentalFeatures: false,
      plugins: false,
      enableBlinkFeatures: '',
      devTools: false,
      preload: '/app/out/preload/index.cjs',
      partition: 'conch-ui',
    });
  });

  it('differs only in devTools when not packaged', () => {
    expect(webPreferences(false, '/p')).toStrictEqual({ ...webPreferences(true, '/p'), devTools: true });
  });

  it('uses an in-memory partition', () => {
    expect(PARTITION.startsWith('persist:')).toBe(false);
    expect(PARTITION).not.toBe('');
  });

  it('puts the preload inside the app path', () => {
    expect(preloadPath('/x/resources/app.asar')).toBe('/x/resources/app.asar/out/preload/index.cjs');
  });
});

it('remembers maximize across window creation and persists unmaximize across restart', async () => {
  let disk: string | undefined;
  const files: SettingsFiles = {
    read: () => Promise.resolve(disk === undefined ? { kind: 'absent' } : { kind: 'text', text: disk }),
    write: (text) => {
      disk = text;
      return Promise.resolve();
    },
  };
  const log = vi.fn();
  const open = (maximized: InstanceType<typeof WindowMaximized>) => {
    const window = Object.assign(new EventEmitter(), {
      webContents: new EventEmitter(),
      maximize: vi.fn(() => { window.emit('maximize'); }),
      show: vi.fn(),
      loadURL: vi.fn(() => Promise.resolve()),
    });
    vi.mocked(BrowserWindow).mockImplementationOnce(function () {
      return window as unknown as BrowserWindow;
    });
    createWindow(true, '/app', new DocumentGate(), { maximized });
    window.emit('ready-to-show');
    return window;
  };
  const first = new WindowMaximized(files, log);
  await first.load();
  const initial = open(first);
  expect(initial.maximize).not.toHaveBeenCalled();
  initial.emit('maximize');
  initial.emit('minimize');
  initial.emit('closed');
  expect(open(first).maximize).toHaveBeenCalledOnce();
  await first.flush();

  const restarted = new WindowMaximized(files, log);
  await restarted.load();
  const restored = open(restarted);
  expect(restored.maximize).toHaveBeenCalledOnce();
  restored.emit('unmaximize');
  await restarted.flush();

  const normal = new WindowMaximized(files, log);
  await normal.load();
  expect(open(normal).maximize).not.toHaveBeenCalled();
  expect(log).not.toHaveBeenCalled();
});

it('coalesces 100 maximize and restore transitions while a write is in flight', async () => {
  let finishFirst = () => {};
  let finishLast = () => {};
  const first = new Promise<void>((resolve) => { finishFirst = resolve; });
  const last = new Promise<void>((resolve) => { finishLast = resolve; });
  const write = vi.fn<(text: string) => Promise<void>>()
    .mockResolvedValue(undefined)
    .mockReturnValueOnce(first)
    .mockReturnValueOnce(last);
  const maximized = new WindowMaximized({ read: () => Promise.resolve({ kind: 'absent' }), write }, vi.fn());
  maximized.set(true);
  await vi.waitFor(() => {
    expect(write).toHaveBeenCalledExactlyOnceWith('true\n');
  });
  for (let i = 1; i < 100; i++) maximized.set(i % 2 === 0);
  const flushed = vi.fn();
  const done = maximized.flush().then(flushed);
  expect(maximized.value).toBe(false);
  expect(write).toHaveBeenCalledTimes(1);
  expect(flushed).not.toHaveBeenCalled();

  finishFirst();
  await vi.waitFor(() => {
    expect(write).toHaveBeenCalledTimes(2);
  });
  expect(write).toHaveBeenLastCalledWith('false\n');
  expect(flushed).not.toHaveBeenCalled();
  finishLast();
  await done;
  expect(write).toHaveBeenCalledTimes(2);
});

describe('hideWindow', () => {
  function setup(full: boolean) {
    vi.useFakeTimers();
    const calls: string[] = [];
    let destroyed = false;
    const window = Object.assign(new EventEmitter(), {
      isFullScreen: () => full,
      isDestroyed: () => destroyed,
      setFullScreen: (on: boolean) => { calls.push(`full screen ${String(on)}`); },
      hide: () => { calls.push('hide'); },
      webContents: { executeJavaScript: vi.fn<(code: string) => Promise<unknown>>().mockRejectedValue(new Error('the page is gone')) },
    });
    return { window, calls, destroy: () => { destroyed = true; }, hide: () => hideWindow(window as unknown as BrowserWindow) };
  }
  afterEach(() => { vi.useRealTimers(); });

  it('hides a window that is not full screen at once', async () => {
    const t = setup(false);
    await t.hide();
    expect(t.calls).toEqual(['hide']);
    expect(t.window.webContents.executeJavaScript).not.toHaveBeenCalled();
  });

  it('leaves full screen first, page and window, and hides once the size is back (#3661)', async () => {
    const t = setup(true);
    const hidden = t.hide();
    expect(t.calls).toEqual(['full screen false']);
    expect(t.window.webContents.executeJavaScript.mock.calls[0]?.[0]).toContain('document.exitFullscreen()');
    t.window.emit('leave-full-screen');
    await vi.advanceTimersByTimeAsync(199);
    expect(t.calls).toEqual(['full screen false']);
    await vi.advanceTimersByTimeAsync(1);
    await hidden;
    expect(t.calls).toEqual(['full screen false', 'hide']);
  });

  it('hides after a second when nothing says the window left', async () => {
    const t = setup(true);
    const hidden = t.hide();
    await vi.advanceTimersByTimeAsync(999);
    expect(t.calls).toEqual(['full screen false']);
    await vi.advanceTimersByTimeAsync(1);
    await hidden;
    expect(t.calls).toEqual(['full screen false', 'hide']);
  });

  it('touches nothing of a window destroyed meanwhile', async () => {
    const t = setup(true);
    const hidden = t.hide();
    t.destroy();
    await vi.advanceTimersByTimeAsync(1_000);
    await hidden;
    expect(t.calls).toEqual(['full screen false']);
  });
});
