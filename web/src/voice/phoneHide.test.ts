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
    afterEach(() => {
      Reflect.deleteProperty(navigator, 'maxTouchPoints');
    });

    it.each([
      ['a touch-only device, wide', ['(pointer: coarse) and (hover: none)'], 5, true],
      ['touch points in a narrow window that says hover and a fine pointer', ['(max-width: 699px)'], 5, true],
      ['a mouse-only narrow desktop window', ['(max-width: 699px)'], 0, false],
      ['touch points in a wide window that says hover', [], 10, false],
    ] as const)('%s: %s', (_what, matching, points, mutes) => {
      media(...matching);
      touchPoints(points);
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
