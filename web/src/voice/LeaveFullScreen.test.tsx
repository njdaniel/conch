// The way out of full screen inside the frame (#3661), without a browser: the
// document's full-screen element and exit are set by the test.
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { useRef } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { LeaveFullScreen, leaveIdleMs } from './LeaveFullScreen';

function Frame() {
  const frame = useRef<HTMLDivElement>(null);
  return <div ref={frame} data-testid="frame"><LeaveFullScreen frame={frame} /></div>;
}

const exit = vi.fn(() => Promise.resolve());
const full = (el: Element | null) => {
  Object.defineProperty(document, 'fullscreenElement', { value: el, configurable: true });
  act(() => { document.dispatchEvent(new Event('fullscreenchange')); });
};
const button = () => screen.queryByRole('button', { name: 'Leave full screen (Esc)' });

describe('the button that leaves full screen', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    exit.mockClear();
    Object.defineProperty(document, 'exitFullscreen', { value: exit, configurable: true });
  });
  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    Reflect.deleteProperty(document, 'fullscreenElement');
    Reflect.deleteProperty(document, 'exitFullscreen');
  });

  it('is there only while its own frame is full screen, and leaves it', () => {
    render(<Frame />);
    expect(button()).toBeNull();
    full(document.body);
    expect(button()).toBeNull();
    full(screen.getByTestId('frame'));
    const leave = button();
    if (leave === null) throw new Error('no button');
    fireEvent.click(leave);
    expect(exit).toHaveBeenCalledTimes(1);
    full(null);
    expect(button()).toBeNull();
  });

  it.each(['pointerMove', 'pointerDown', 'keyDown'] as const)('fades after a while, and comes back on %s', (event) => {
    render(<Frame />);
    full(screen.getByTestId('frame'));
    act(() => { vi.advanceTimersByTime(leaveIdleMs - 1); });
    expect(button()?.classList.contains('idle')).toBe(false);
    act(() => { vi.advanceTimersByTime(1); });
    expect(button()?.classList.contains('idle')).toBe(true);
    fireEvent[event](document.body);
    expect(button()?.classList.contains('idle')).toBe(false);
  });
});
