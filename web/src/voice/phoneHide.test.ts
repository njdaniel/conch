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

  it('calls nothing once stopped', () => {
    window_(true);
    const hidden = vi.fn();
    onPhoneHide(hidden)();
    visibility('hidden');
    expect(hidden).not.toHaveBeenCalled();
  });
});
