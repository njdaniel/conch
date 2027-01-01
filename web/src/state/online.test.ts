import { afterEach, describe, expect, it, vi } from 'vitest';
import { onlineEvery, OnlineTries, whenOnline } from './online';

function eventSource() {
  const listeners = new Set<() => void>();
  return {
    addEventListener: (type: string, listener: () => void) => {
      expect(type).toBe('online');
      listeners.add(listener);
    },
    removeEventListener: (type: string, listener: () => void) => {
      expect(type).toBe('online');
      listeners.delete(listener);
    },
    fire: () => {
      for (const listener of [...listeners]) listener();
    },
    get count() {
      return listeners.size;
    },
  };
}

describe('whenOnline', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("listens to the browser's own event by default, until it is ended", () => {
    const tryNow = vi.fn();
    const off = whenOnline(tryNow);
    window.dispatchEvent(new Event('online'));
    expect(tryNow).toHaveBeenCalledTimes(1);
    off();
    window.dispatchEvent(new Event('online'));
    expect(tryNow).toHaveBeenCalledTimes(1);
  });

  it('leaves no listener behind', () => {
    const source = eventSource();
    const tryNow = vi.fn();
    const off = whenOnline(tryNow, source);
    expect(source.count).toBe(1);
    off();
    off();
    expect(source.count).toBe(0);
    source.fire();
    expect(tryNow).not.toHaveBeenCalled();
  });

  it('does nothing without a window or online event support', () => {
    const tryNow = vi.fn();
    vi.stubGlobal('window', undefined);
    whenOnline(tryNow)();
    whenOnline(tryNow, {})();
    expect(tryNow).not.toHaveBeenCalled();
  });
});

describe('OnlineTries', () => {
  it('remembers the last try across waits: ten events in a second are one', () => {
    const source = eventSource();
    let now = 5;
    const tries = new OnlineTries((tryNow) => whenOnline(tryNow, source), () => now);
    let made = 0;
    // Each try fails at once, and the next wait begins.
    let off = (): void => undefined;
    const wait = (): void => {
      off = tries.wait(() => {
        made++;
        off();
        wait();
      });
    };
    wait();
    for (let i = 0; i < 10; i++) {
      source.fire();
      now += 100;
    }
    expect(made).toBe(1);
    expect(source.count).toBe(1);
    now = 5 + onlineEvery - 1;
    source.fire();
    expect(made).toBe(1);
    now++;
    source.fire();
    expect(made).toBe(2);
  });
});
