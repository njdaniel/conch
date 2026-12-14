// Mute and push-to-talk for a joined browser call, driven through a fake handle
// that holds the microphone's state as connectPrivateCall's does.
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { CallMicrophone, PrivateCallMediaHandle } from './api';
import { readVoiceMode, writeVoiceMode } from '../api';
import { BrowserCallControls, browserCallStart, keepPageOpenNote } from './BrowserCallControls';
import { hiddenMuteNote } from '../voice/phoneHide';

// fakeHandle holds the state as the real handle does: the person's mute and
// the mode, and the page's own mute, which hide() makes as a hidden phone
// page would with the microphone sending. sends() is whether the room hears
// the page.
function fakeHandle(start: { readonly pushToTalk?: boolean } = {}) {
  let mic: CallMicrophone = { muted: false, mutedOnHide: false, pushToTalk: start.pushToTalk === true };
  let talking = false;
  const listeners = new Set<() => void>();
  const set = (next: Partial<CallMicrophone>) => {
    mic = { ...mic, ...next };
    for (const l of [...listeners]) l();
  };
  const sends = () => !mic.muted && !mic.mutedOnHide && (!mic.pushToTalk || talking);
  const h = {
    setMuted: vi.fn((muted: boolean) => { set({ muted, mutedOnHide: false }); }),
    setPushToTalk: vi.fn((pushToTalk: boolean) => { talking = false; set({ pushToTalk }); }),
    setTalking: vi.fn((value: boolean) => { talking = value; }),
    close: vi.fn(() => Promise.resolve()),
    microphone: () => mic,
    subscribe: (l: () => void) => { listeners.add(l); return () => { listeners.delete(l); }; },
  } satisfies PrivateCallMediaHandle;
  return { h, sends, hide: () => { act(() => { if (sends()) set({ mutedOnHide: true }); }); } };
}

afterEach(() => {
  cleanup();
  window.sessionStorage.clear();
  writeVoiceMode('open');
});

describe('browser call controls', () => {
  it('starts live in open mic and mutes and unmutes the track', () => {
    const { h, sends } = fakeHandle();
    render(<BrowserCallControls call="c1" handle={h} />);
    expect(sends()).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'Mute' }));
    expect(h.setMuted).toHaveBeenLastCalledWith(true);
    expect(sends()).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: 'Unmute' }));
    expect(h.setMuted).toHaveBeenLastCalledWith(false);
    expect(sends()).toBe(true);
    expect(screen.queryByRole('button', { name: /camera|screen|share/i })).toBeNull();
  });

  it('in push-to-talk transmits only while the key is held, and not after the window blurs', () => {
    const { h, sends } = fakeHandle();
    render(<BrowserCallControls call="c1" handle={h} />);
    fireEvent.click(screen.getByRole('button', { name: 'Use push-to-talk' }));
    expect(readVoiceMode()).toBe('ptt');
    expect(sends()).toBe(false);
    act(() => { fireEvent.keyDown(window, { code: 'Backquote' }); });
    expect(sends()).toBe(true);
    act(() => { fireEvent.keyUp(window, { code: 'Backquote' }); });
    expect(sends()).toBe(false);
    act(() => { fireEvent.keyDown(window, { code: 'Backquote' }); });
    act(() => { fireEvent.blur(window); });
    expect(sends()).toBe(false);
  });

  it('ignores the talk key while typing in a field', () => {
    const { h, sends } = fakeHandle({ pushToTalk: true });
    render(<><input aria-label="Message" /><BrowserCallControls call="c1" handle={h} /></>);
    fireEvent.keyDown(screen.getByLabelText('Message'), { code: 'Backquote' });
    expect(sends()).toBe(false);
  });

  it('draws nothing without a handle', () => {
    render(<BrowserCallControls call="c1" />);
    expect(screen.queryByRole('button')).toBeNull();
  });

  // The state is the handle's (issue #2869 review): drawn again, the controls
  // show it as it is.
  it('drawn again, shows the handle\'s mute and mode', () => {
    const { h, sends } = fakeHandle();
    const first = render(<BrowserCallControls call="c1" handle={h} />);
    fireEvent.click(screen.getByRole('button', { name: 'Mute' }));
    fireEvent.click(screen.getByRole('button', { name: 'Use push-to-talk' }));
    first.unmount();
    render(<BrowserCallControls call="c1" handle={h} />);
    expect(screen.getByRole('button', { name: 'Unmute' }).getAttribute('aria-pressed')).toBe('true');
    expect(screen.getByRole('button', { name: 'Use open mic' })).toBeTruthy();
    expect(sends()).toBe(false);
    // Drawing them changed nothing on the handle.
    expect(h.setMuted).toHaveBeenCalledTimes(1);
    expect(h.setPushToTalk).toHaveBeenCalledTimes(1);
  });

  // A phone's lobby keeps the DM's controls beside the banner's: both on the
  // one handle always agree with each other and with what is sent.
  it('two at once on one handle always agree', () => {
    const { h, sends, hide } = fakeHandle();
    render(<><div data-testid="dm"><BrowserCallControls call="c1" handle={h} /></div><div data-testid="banner"><BrowserCallControls call="c1" handle={h} /></div></>);
    const dm = within(screen.getByTestId('dm'));
    const banner = within(screen.getByTestId('banner'));
    const agree = (muted: boolean, ptt: boolean) => {
      for (const at of [dm, banner]) {
        expect(at.getByRole('button', { name: muted ? 'Unmute' : 'Mute' }).getAttribute('aria-pressed')).toBe(String(muted));
        expect(at.getByRole('button', { name: ptt ? 'Use open mic' : 'Use push-to-talk' })).toBeTruthy();
      }
    };
    agree(false, false);
    fireEvent.click(dm.getByRole('button', { name: 'Mute' }));
    agree(true, false);
    expect(sends()).toBe(false);
    fireEvent.click(banner.getByRole('button', { name: 'Unmute' }));
    agree(false, false);
    expect(sends()).toBe(true);
    fireEvent.click(banner.getByRole('button', { name: 'Use push-to-talk' }));
    agree(false, true);
    fireEvent.click(dm.getByRole('button', { name: 'Use open mic' }));
    agree(false, false);
    // The page's own mute shows in both, and either Unmute ends it.
    hide();
    agree(true, false);
    expect(dm.getByText(hiddenMuteNote)).toBeTruthy();
    expect(banner.getByText(hiddenMuteNote)).toBeTruthy();
    fireEvent.click(dm.getByRole('button', { name: 'Unmute' }));
    agree(false, false);
    expect(sends()).toBe(true);
    expect(screen.queryByText(hiddenMuteNote)).toBeNull();
  });
});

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
    const { h, sends, hide } = fakeHandle();
    render(<BrowserCallControls call="c1" handle={h} />);
    hide();
    visibility('visible');
    expect(sends()).toBe(false);
    expect(screen.getByRole('button', { name: 'Unmute' }).getAttribute('aria-pressed')).toBe('true');
    expect(screen.getByRole('status').textContent).toBe(hiddenMuteNote);
    expect(h.setMuted).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Unmute' }));
    expect(h.setMuted).toHaveBeenLastCalledWith(false);
    expect(sends()).toBe(true);
    expect(screen.getByRole('button', { name: 'Mute' }).getAttribute('aria-pressed')).toBe('false');
    expect(screen.queryByText(hiddenMuteNote)).toBeNull();
  });

  it('shows the page\'s mute when the call was joined while hidden, and drawing keeps it', () => {
    const { h, sends, hide } = fakeHandle();
    hide();
    render(<BrowserCallControls call="c1" handle={h} />);
    expect(screen.getByRole('button', { name: 'Unmute' })).toBeTruthy();
    expect(screen.getByText(hiddenMuteNote)).toBeTruthy();
    expect(h.setMuted).not.toHaveBeenCalled();
    expect(sends()).toBe(false);
  });

  it('lets go of a held talk key when the page is hidden', () => {
    const { h, sends } = fakeHandle({ pushToTalk: true });
    render(<BrowserCallControls call="c1" handle={h} />);
    act(() => { fireEvent.keyDown(window, { code: 'Backquote' }); });
    expect(sends()).toBe(true);
    visibility('hidden');
    expect(sends()).toBe(false);
  });

  it('says on a touch phone, and only there, that the microphone mutes if the page is left', () => {
    const { h } = fakeHandle();
    render(<BrowserCallControls call="c1" handle={h} />);
    expect(screen.queryByText(keepPageOpenNote)).toBeNull();
    cleanup();
    vi.stubGlobal('matchMedia', vi.fn((query: string) => ({ matches: query === '(pointer: coarse) and (hover: none)', addEventListener: () => undefined, removeEventListener: () => undefined })));
    const { h: phone, hide } = fakeHandle();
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
