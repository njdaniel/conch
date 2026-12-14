// Mute and push-to-talk for a joined browser call, driven through a fake handle.
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { PrivateCallMediaHandle } from './api';
import { writeVoiceMode } from '../api';
import { BrowserCallControls, browserCallStart, keepPageOpenNote } from './BrowserCallControls';
import { hiddenMuteNote } from '../voice/phoneHide';

const handle = () => ({ setMuted: vi.fn(), setTransmitting: vi.fn(), close: vi.fn(() => Promise.resolve()) }) satisfies PrivateCallMediaHandle;

afterEach(() => {
  cleanup();
  window.sessionStorage.clear();
  writeVoiceMode('open');
});

describe('browser call controls', () => {
  it('starts live in open mic and mutes and unmutes the track', () => {
    const h = handle();
    render(<BrowserCallControls call="c1" handle={h} />);
    expect(h.setTransmitting).toHaveBeenLastCalledWith(true);
    fireEvent.click(screen.getByRole('button', { name: 'Mute' }));
    expect(h.setMuted).toHaveBeenLastCalledWith(true);
    fireEvent.click(screen.getByRole('button', { name: 'Unmute' }));
    expect(h.setMuted).toHaveBeenLastCalledWith(false);
    expect(screen.queryByRole('button', { name: /camera|screen|share/i })).toBeNull();
  });

  it('in push-to-talk transmits only while the key is held, and not after the window blurs', () => {
    const h = handle();
    render(<BrowserCallControls call="c1" handle={h} />);
    fireEvent.click(screen.getByRole('button', { name: 'Use push-to-talk' }));
    expect(h.setTransmitting).toHaveBeenLastCalledWith(false);
    act(() => { fireEvent.keyDown(window, { code: 'Backquote' }); });
    expect(h.setTransmitting).toHaveBeenLastCalledWith(true);
    act(() => { fireEvent.keyUp(window, { code: 'Backquote' }); });
    expect(h.setTransmitting).toHaveBeenLastCalledWith(false);
    act(() => { fireEvent.keyDown(window, { code: 'Backquote' }); });
    act(() => { fireEvent.blur(window); });
    expect(h.setTransmitting).toHaveBeenLastCalledWith(false);
  });

  it('ignores the talk key while typing in a field', () => {
    const h = handle();
    render(<><input aria-label="Message" /><BrowserCallControls call="c1" handle={h} /></>);
    fireEvent.click(screen.getByRole('button', { name: 'Use push-to-talk' }));
    fireEvent.keyDown(screen.getByLabelText('Message'), { code: 'Backquote' });
    expect(h.setTransmitting).toHaveBeenLastCalledWith(false);
  });

  it('draws nothing without a handle', () => {
    render(<BrowserCallControls call="c1" />);
    expect(screen.queryByRole('button')).toBeNull();
  });
});

// A handle whose page mutes itself (issue #2869), as connectPrivateCall's
// does on a touch phone: hide() is the page hidden with the microphone live.
function hidingHandle() {
  let mutedOnHide = false;
  const listeners = new Set<() => void>();
  const tell = () => { for (const l of [...listeners]) l(); };
  const h = {
    setMuted: vi.fn(() => { if (mutedOnHide) { mutedOnHide = false; tell(); } }),
    setTransmitting: vi.fn(),
    close: vi.fn(() => Promise.resolve()),
    hiddenMute: {
      muted: () => mutedOnHide,
      subscribe: (l: () => void) => { listeners.add(l); return () => { listeners.delete(l); }; },
    },
  } satisfies PrivateCallMediaHandle;
  return { h, hide: () => { act(() => { mutedOnHide = true; tell(); }); } };
}

describe('browser call controls on a hidden phone page', () => {
  function visibility(value: 'visible' | 'hidden') {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => value });
    act(() => { document.dispatchEvent(new Event('visibilitychange')); });
  }
  afterEach(() => {
    vi.unstubAllGlobals();
    Reflect.deleteProperty(document, 'visibilityState');
  });

  it('shows the page\'s mute and why, unmutes nothing on show, and only Unmute ends it', () => {
    const { h, hide } = hidingHandle();
    render(<BrowserCallControls call="c1" handle={h} />);
    hide();
    visibility('visible');
    expect(screen.getByRole('button', { name: 'Unmute' }).getAttribute('aria-pressed')).toBe('true');
    expect(screen.getByRole('status').textContent).toBe(hiddenMuteNote);
    expect(h.setMuted).not.toHaveBeenCalledWith(false);
    fireEvent.click(screen.getByRole('button', { name: 'Unmute' }));
    expect(h.setMuted).toHaveBeenLastCalledWith(false);
    expect(screen.getByRole('button', { name: 'Mute' }).getAttribute('aria-pressed')).toBe('false');
    expect(screen.queryByText(hiddenMuteNote)).toBeNull();
  });

  it('shows the page\'s mute when the call was joined while hidden', () => {
    const { h, hide } = hidingHandle();
    hide();
    render(<BrowserCallControls call="c1" handle={h} />);
    expect(screen.getByRole('button', { name: 'Unmute' })).toBeTruthy();
    expect(screen.getByText(hiddenMuteNote)).toBeTruthy();
    expect(h.setMuted).not.toHaveBeenCalled();
  });

  it('lets go of a held talk key when the page is hidden', () => {
    const h = handle();
    render(<BrowserCallControls call="c1" handle={h} />);
    fireEvent.click(screen.getByRole('button', { name: 'Use push-to-talk' }));
    act(() => { fireEvent.keyDown(window, { code: 'Backquote' }); });
    expect(h.setTransmitting).toHaveBeenLastCalledWith(true);
    visibility('hidden');
    expect(h.setTransmitting).toHaveBeenLastCalledWith(false);
  });

  it('says on a touch phone, and only there, that the microphone mutes if the page is left', () => {
    const { h } = hidingHandle();
    render(<BrowserCallControls call="c1" handle={h} />);
    expect(screen.queryByText(keepPageOpenNote)).toBeNull();
    cleanup();
    vi.stubGlobal('matchMedia', vi.fn((query: string) => ({ matches: query === '(pointer: coarse) and (hover: none)', addEventListener: () => undefined, removeEventListener: () => undefined })));
    const { h: phone, hide } = hidingHandle();
    render(<BrowserCallControls call="c1" handle={phone} />);
    expect(screen.getByText(keepPageOpenNote)).toBeTruthy();
    hide();
    expect(screen.queryByText(keepPageOpenNote)).toBeNull();
    expect(screen.getByText(hiddenMuteNote)).toBeTruthy();
  });
});

describe('browserCallStart', () => {
  it('uses the saved microphone, and is live unless the saved mode is push-to-talk', () => {
    expect(browserCallStart()).toEqual({ microphone: null, transmit: true });
    window.sessionStorage.setItem('conch.web.voice.microphone', 'usb-mic');
    expect(browserCallStart().microphone).toBe('usb-mic');
  });
});
