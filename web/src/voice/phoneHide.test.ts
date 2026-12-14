import { afterEach, describe, expect, it, vi } from 'vitest';
import { onPhoneHide } from './phoneHide';

// The shared rule for a microphone out of sight on a phone (issue #2877; #2869
// reuses it for private calls): read when the page is hidden, never when it
// shows again, and never on a desktop.
describe('onPhoneHide', () => {
  function window_(phone: boolean) {
    vi.stubGlobal('matchMedia', vi.fn(() => ({ matches: phone, addEventListener: () => undefined, removeEventListener: () => undefined })));
  }
  function visibility(value: 'visible' | 'hidden') {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => value });
    document.dispatchEvent(new Event('visibilitychange'));
  }
  afterEach(() => {
    vi.unstubAllGlobals();
    Reflect.deleteProperty(document, 'visibilityState');
  });

  it('on a phone calls once for each hide, and nothing when the page shows again', () => {
    window_(true);
    const hidden = vi.fn();
    const stop = onPhoneHide(hidden);
    visibility('hidden');
    visibility('visible');
    expect(hidden).toHaveBeenCalledTimes(1);
    visibility('hidden');
    expect(hidden).toHaveBeenCalledTimes(2);
    stop();
  });

  it('on a desktop calls nothing', () => {
    window_(false);
    const hidden = vi.fn();
    const stop = onPhoneHide(hidden);
    visibility('hidden');
    expect(hidden).not.toHaveBeenCalled();
    stop();
  });

  // The microphone's rule (issue #2877, security review of #2885).
  describe('with the microphone\'s rule', () => {
    // matchMedia answering only the queries named.
    function media(...matching: string[]) {
      vi.stubGlobal('matchMedia', vi.fn((query: string) => ({ matches: matching.includes(query), addEventListener: () => undefined, removeEventListener: () => undefined })));
    }
    function touchPoints(n: number) {
      Object.defineProperty(navigator, 'maxTouchPoints', { configurable: true, get: () => n });
    }
    // The screen, width by height, as the device is held.
    function screenOf(width: number, height: number) {
      Object.defineProperty(window.screen, 'width', { configurable: true, get: () => width });
      Object.defineProperty(window.screen, 'height', { configurable: true, get: () => height });
    }
    afterEach(() => {
      Reflect.deleteProperty(navigator, 'maxTouchPoints');
      Reflect.deleteProperty(window.screen, 'width');
      Reflect.deleteProperty(window.screen, 'height');
    });

    // Each row: what matchMedia matches, touch points, the screen, whether it mutes.
    it.each([
      ['a touch-only device on a tablet screen', ['(pointer: coarse) and (hover: none)'], 5, [1024, 1366], true],
      ['a phone that says hover and a fine pointer, upright', [], 5, [390, 844], true],
      ['a phone that says hover and a fine pointer, in landscape', [], 5, [844, 390], true],
      ['a phone asking for the desktop site (a wide window)', ['(min-width: 980px)'], 5, [412, 915], true],
      ['a mouse-only narrow desktop window', ['(max-width: 699px)'], 0, [1920, 1080], false],
      ['a mouse-only small screen', [], 0, [390, 844], false],
      ['a touch laptop that says hover, in a narrow window', ['(max-width: 699px)'], 10, [1920, 1080], false],
    ] as const)('%s', (_what, matching, points, [width, height], mutes) => {
      media(...matching);
      touchPoints(points);
      screenOf(width, height);
      const hidden = vi.fn();
      const stop = onPhoneHide(hidden, { touch: true });
      visibility('hidden');
      expect(hidden).toHaveBeenCalledTimes(mutes ? 1 : 0);
      stop();
    });

    it('says when the page shows again', () => {
      media('(pointer: coarse) and (hover: none)');
      const hidden = vi.fn();
      const shown = vi.fn();
      const stop = onPhoneHide(hidden, { touch: true, shown });
      visibility('hidden');
      expect(shown).not.toHaveBeenCalled();
      visibility('visible');
      expect(shown).toHaveBeenCalledTimes(1);
      expect(hidden).toHaveBeenCalledTimes(1);
      stop();
    });
  });

  it('calls nothing once stopped', () => {
    window_(true);
    const hidden = vi.fn();
    onPhoneHide(hidden)();
    visibility('hidden');
    expect(hidden).not.toHaveBeenCalled();
  });
});
