// Mute and push-to-talk for a joined browser call, driven through a fake handle.
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { PrivateCallMediaHandle } from './api';
import { writeVoiceMode } from '../api';
import { BrowserCallControls, browserCallStart } from './BrowserCallControls';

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

describe('browserCallStart', () => {
  it('uses the saved microphone, and is live unless the saved mode is push-to-talk', () => {
    expect(browserCallStart()).toEqual({ microphone: null, transmit: true });
    window.sessionStorage.setItem('conch.web.voice.microphone', 'usb-mic');
    expect(browserCallStart().microphone).toBe('usb-mic');
  });
});
