// The way out of full screen inside the frame (#3661), without a browser: the
// document's full-screen element and exit are set by the test.
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { useRef, useState } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { LeaveFullScreen, leaveIdleMs } from './LeaveFullScreen';

function Frame() {
  const frame = useRef<HTMLDivElement>(null);
  const back = useRef<HTMLButtonElement>(null);
  return (
    <>
      <div ref={frame} data-testid="frame"><LeaveFullScreen frame={frame} back={back} /></div>
      <button ref={back} type="button">Full screen</button>
      <button type="button">Next</button>
    </>
  );
}

const exit = vi.fn(() => Promise.resolve());
// The element is set first, and the event comes a frame later.
const element = (el: Element | null) => { Object.defineProperty(document, 'fullscreenElement', { value: el, configurable: true }); };
const changed = () => { act(() => { document.dispatchEvent(new Event('fullscreenchange')); }); };
const full = (el: Element | null) => {
  element(el);
  changed();
};
// What the browser does with a focus outside the frame, after the event.
const drop = () => { act(() => { (document.activeElement as HTMLElement).blur(); }); };
const button = () => screen.queryByRole('button', { name: 'Leave full screen (Esc)' });

// A frame with two controls before the button, of which one goes once it is
// pressed, as Tap to play sound does, and with two that are no stop.
function FrameWithTap() {
  const frame = useRef<HTMLDivElement>(null);
  const back = useRef<HTMLButtonElement>(null);
  const [tap, setTap] = useState(true);
  return (
    <>
      <div ref={frame} data-testid="frame">
        {tap ? <button type="button" onClick={() => { setTap(false); }}>Tap to play sound</button> : null}
        <button type="button">Other</button>
        <div className="gone"><button type="button">Hidden</button></div>
        <button type="button" disabled>Disabled</button>
        <LeaveFullScreen frame={frame} back={back} />
      </div>
      <button ref={back} type="button">Full screen</button>
    </>
  );
}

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

  // Tab, forwards and back, at each moment after Full screen was pressed (#3724).
  const opener = () => screen.getByRole('button', { name: 'Full screen' });
  // fireEvent is false when the key's own action was prevented.
  const tab = (shiftKey: boolean) => fireEvent.keyDown(document.activeElement ?? document.body, { key: 'Tab', shiftKey });
  describe.each([['Tab', false], ['Shift+Tab', true]] as const)('%s', (_name, shift) => {
    beforeEach(() => {
      render(<Frame />);
      opener().focus();
      fireEvent.click(opener());
    });

    it('while the request is on its way: moves on, and then to the button', () => {
      expect(tab(shift)).toBe(true);
      screen.getByRole('button', { name: 'Next' }).focus();
      full(screen.getByTestId('frame'));
      expect(document.activeElement).toBe(button());
    });

    it('in full screen, before the event says so: takes the button there at once', () => {
      element(screen.getByTestId('frame'));
      expect(button()).toBeNull();
      expect(tab(shift)).toBe(false);
      expect(button()).not.toBeNull();
      expect(document.activeElement).toBe(button());
      changed();
      expect(document.activeElement).toBe(button());
    });

    it('in full screen, later, and again: the button, when it is the only stop', () => {
      full(screen.getByTestId('frame'));
      drop();
      expect(tab(shift)).toBe(false);
      expect(document.activeElement).toBe(button());
      expect(tab(shift)).toBe(false);
      expect(document.activeElement).toBe(button());
    });
  });

  describe('with another control in the frame', () => {
    const tap = () => screen.getByRole('button', { name: 'Tap to play sound' });
    let style: HTMLStyleElement;
    beforeEach(() => {
      style = document.createElement('style');
      style.textContent = '.gone { display: none; }';
      document.head.append(style);
      render(<FrameWithTap />);
      opener().focus();
      fireEvent.click(opener());
    });
    afterEach(() => { style.remove(); });

    const other = () => screen.getByRole('button', { name: 'Other' });
    it.each([
      ['Tab', false, [button, tap, other, button, tap]],
      ['Shift+Tab', true, [button, other, tap, button, other]],
    ] as const)('%s: the button first, then round all that are shown', (_name, shift, order) => {
      full(screen.getByTestId('frame'));
      drop();
      for (const next of order) {
        expect(tab(shift)).toBe(false);
        expect(document.activeElement).toBe(next());
      }
    });

    it('before the event, from the other control too: the button, drawn for it', () => {
      tap().focus();
      element(screen.getByTestId('frame'));
      expect(tab(false)).toBe(false);
      expect(button()).not.toBeNull();
      expect(document.activeElement).toBe(button());
    });

    it('the button takes the focus when the control that had it goes', async () => {
      full(screen.getByTestId('frame'));
      tab(false);
      tab(false);
      expect(document.activeElement).toBe(tap());
      fireEvent.click(tap());
      // A MutationObserver answers after the change.
      await act(async () => { await Promise.resolve(); });
      expect(screen.queryByRole('button', { name: 'Tap to play sound' })).toBeNull();
      expect(document.activeElement).toBe(button());
    });

    it('takes nothing when a control without the focus goes', async () => {
      full(screen.getByTestId('frame'));
      act(() => { tap().focus(); });
      drop();
      await act(async () => { await Promise.resolve(); });
      fireEvent.click(tap());
      await act(async () => { await Promise.resolve(); });
      expect(document.activeElement).toBe(document.body);
    });
  });

  it('takes no focus without Tab, and leaves the browser its own keys', () => {
    render(<Frame />);
    fireEvent.keyDown(document.body, { key: 'Tab' });
    opener().focus();
    fireEvent.click(opener());
    full(screen.getByTestId('frame'));
    drop();
    expect(document.activeElement).toBe(document.body);
    for (const own of [{ ctrlKey: true }, { altKey: true }, { metaKey: true }]) expect(fireEvent.keyDown(document.body, { key: 'Tab', ...own })).toBe(true);
    expect(document.activeElement).toBe(document.body);
  });

  it.each([['from the button', true], ['with no focus at all', false]] as const)('gives the focus back to Full screen, %s', (_name, inside) => {
    render(<Frame />);
    full(screen.getByTestId('frame'));
    if (inside) tab(false);
    full(null);
    expect(document.activeElement).toBe(opener());
  });

  it('leaves the focus alone where the person has put it, and when another element was full screen', () => {
    render(<Frame />);
    const next = screen.getByRole('button', { name: 'Next' });
    full(screen.getByTestId('frame'));
    next.focus();
    full(null);
    expect(document.activeElement).toBe(next);
    next.blur();
    full(document.body);
    full(null);
    expect(document.activeElement).toBe(document.body);
  });
});
