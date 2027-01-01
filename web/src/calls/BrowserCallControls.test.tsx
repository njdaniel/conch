// Mute and push-to-talk for a joined browser call, driven through a fake handle
// that holds the microphone's state as connectPrivateCall's does.
import { act, cleanup, fireEvent, render, renderHook, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { CallMicrophone, PrivateCallMediaHandle } from './api';
import type { LineState } from './line';
import { readVoiceMode, writeVoiceMode } from '../api';
import { BrowserCallControls, browserCallStart, CallLineNote, CallSpeech, keepPageOpenNote } from './BrowserCallControls';
import { hiddenMuteNote } from '../voice/phoneHide';
import { useVoice } from '../voice/useVoice';

// fakeHandle holds the state as the real handle does: the person's mute and
// the mode, and the page's own mute, which hide() makes as a hidden phone
// page would with the microphone sending. sends() is whether the room hears
// the page.
function fakeHandle(start: { readonly pushToTalk?: boolean } = {}) {
  let mic: CallMicrophone = { muted: false, mutedOnHide: false, pushToTalk: start.pushToTalk === true, problem: null, note: null };
  let talking = false;
  let line: LineState = 'up';
  let speakers: string | null = null;
  const listeners = new Set<() => void>();
  const set = (next: Partial<CallMicrophone>) => {
    mic = { ...mic, ...next };
    for (const l of [...listeners]) l();
  };
  const sends = () => mic.problem === null && !mic.muted && !mic.mutedOnHide && (!mic.pushToTalk || talking);
  const h = {
    setMuted: vi.fn((muted: boolean) => { set({ muted, mutedOnHide: false }); }),
    setPushToTalk: vi.fn((pushToTalk: boolean) => { talking = false; set({ pushToTalk }); }),
    setTalking: vi.fn((value: boolean) => { talking = value; }),
    openMicrophone: vi.fn(() => { set({ problem: null }); return Promise.resolve(); }),
    close: vi.fn(() => Promise.resolve()),
    microphone: () => mic,
    line: () => line,
    speakers: () => speakers,
    subscribe: (l: () => void) => { listeners.add(l); return () => { listeners.delete(l); }; },
  } satisfies PrivateCallMediaHandle;
  const setLine = (next: LineState) => { act(() => { line = next; for (const l of [...listeners]) l(); }); };
  const setSpeakers = (next: string | null) => { act(() => { speakers = next; for (const l of [...listeners]) l(); }); };
  return { h, sends, setLine, setSpeakers, set: (next: Partial<CallMicrophone>) => { act(() => { set(next); }); }, hide: () => { act(() => { if (sends()) set({ mutedOnHide: true }); }); } };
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

// A microphone lost in a call (issue #3822): said in every place the controls
// are drawn and spoken once, and opened again only by a click.
describe('a call microphone that went away', () => {
  it('is said in words, and is opened again as the one chosen by the button alone', () => {
    const { h, set } = fakeHandle();
    render(<><BrowserCallControls call="c1" handle={h} /><CallSpeech text="" checking={false} handle={h} /></>);
    expect(screen.getByRole('status').textContent).toBe('');
    set({ problem: 'Your microphone was disconnected.' });
    expect(screen.getAllByText('Your microphone was disconnected.')).toHaveLength(2);
    expect(screen.getByRole('status').textContent).toBe('Your microphone was disconnected.');
    expect(h.openMicrophone).not.toHaveBeenCalled();
    window.sessionStorage.setItem('conch.web.voice.microphone', 'usb');
    window.sessionStorage.setItem('conch.web.voice.microphone.name', 'USB');
    fireEvent.click(screen.getByRole('button', { name: 'Use a microphone' }));
    expect(h.openMicrophone).toHaveBeenCalledExactlyOnceWith({ id: 'usb', label: 'USB' });
    expect(screen.queryByRole('button', { name: 'Use a microphone' })).toBeNull();
    set({ note: 'The call uses Built-in.' });
    expect(screen.getByRole('status').textContent).toBe('The call uses Built-in.');
  });

  // The button goes once it has worked, and the focus must not go with it.
  it.each<{ name: string; mouse?: boolean; meanwhile?: string; opens: boolean; focus: string | null }>([
    { name: 'goes to Mute once it worked', opens: true, focus: 'Mute' },
    { name: 'stays for another try when it did not', opens: false, focus: 'Use a microphone' },
    { name: 'is left where the person put it meanwhile', meanwhile: 'Use push-to-talk', opens: true, focus: 'Use push-to-talk' },
    // Safari gives a button clicked with the mouse no focus.
    { name: 'is not given where there was none', mouse: true, opens: true, focus: null },
  ])('keeps the keyboard focus: it $name', async ({ mouse = false, meanwhile, opens, focus }) => {
    const { h, set } = fakeHandle();
    const control = (name: string) => within(screen.getByTestId('second')).getByRole('button', { name });
    // Drawn twice: the focus stays with the one used.
    render(<><BrowserCallControls call="c1" handle={h} /><div data-testid="second"><BrowserCallControls call="c1" handle={h} /></div></>);
    set({ problem: 'Your microphone was disconnected.' });
    let opened: () => void = () => undefined;
    h.openMicrophone.mockImplementationOnce(() => new Promise<void>((resolve) => { opened = resolve; }));
    if (!mouse) control('Use a microphone').focus();
    fireEvent.click(control('Use a microphone'));
    if (meanwhile !== undefined) control(meanwhile).focus();
    set({ problem: opens ? null : 'No microphone was found.' });
    await act(async () => { opened(); await Promise.resolve(); });
    expect(document.activeElement).toBe(focus === null ? document.body : control(focus));
  });

  it('is spoken once with the controls drawn twice', () => {
    const { h, set } = fakeHandle();
    render(<><BrowserCallControls call="c1" handle={h} /><BrowserCallControls call="c1" handle={h} /><CallSpeech text="" checking={false} handle={h} /></>);
    set({ problem: 'Your microphone was disconnected.' });
    expect(screen.getAllByRole('status').filter((region) => region.textContent !== '')).toHaveLength(1);
    expect(screen.queryByRole('alert')).toBeNull();
  });
});

// The line of a call (issue #3823): in words where the call is drawn, spoken
// once, and before what the microphone has to say.
describe('the words of a call line', () => {
  const own = 'Your connection was interrupted. Reconnecting…';
  const peer = "The other person's connection was interrupted. Waiting for them to come back…";
  const spoken = () => screen.getAllByRole('status').map((region) => region.textContent).filter((said) => said !== '');

  it.each<{ line: LineState; checking: boolean; reconnecting: boolean; words: string[] }>([
    { line: 'up', checking: false, reconnecting: false, words: [] },
    { line: 'own', checking: false, reconnecting: false, words: [own] },
    { line: 'peer', checking: false, reconnecting: false, words: [peer] },
    { line: 'up', checking: false, reconnecting: true, words: ['Reconnecting…'] },
    { line: 'own', checking: false, reconnecting: true, words: [own] },
    { line: 'up', checking: true, reconnecting: true, words: [own] },
  ])('line $line, checking $checking, person stream reconnecting $reconnecting', ({ line, checking, reconnecting, words }) => {
    const { h, setLine } = fakeHandle();
    const note = <CallLineNote checking={checking} reconnecting={reconnecting} handle={h} />;
    render(<>{note}<div data-testid="twice">{note}</div><CallSpeech text="" checking={checking} handle={h} /></>);
    setLine(line);
    const seen = within(screen.getByTestId('twice'));
    for (const said of words) expect(seen.getByText(said)).toBeTruthy();
    // The words of the line are spoken from one place alone.
    expect(spoken().filter((said) => said === own || said === peer)).toEqual(words.filter((said) => said === own || said === peer));
    setLine('up');
    if (!checking) expect(seen.queryByText(own)).toBeNull();
  });

  it('speaks an incoming call first, then the line, then the microphone', () => {
    const { h, set, setLine } = fakeHandle();
    const { rerender } = render(<CallSpeech text="Incoming private call" checking={false} handle={h} />);
    set({ problem: 'No microphone.' });
    setLine('peer');
    expect(spoken()).toEqual(['Incoming private call']);
    rerender(<CallSpeech text="" checking={false} handle={h} />);
    expect(spoken()).toEqual([peer]);
    setLine('up');
    expect(spoken()).toEqual(['No microphone.']);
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

it('says what became of the speakers, in sight and once to a screen reader', () => {
  const { h, setSpeakers } = fakeHandle();
  render(<><BrowserCallControls call="c1" handle={h} /><BrowserCallControls call="c1" handle={h} /><CallSpeech text="" checking={false} handle={h} /></>);
  setSpeakers('Your speakers were disconnected.');
  expect(screen.getAllByText('Your speakers were disconnected.')).toHaveLength(3);
  expect(screen.getAllByRole('status').filter((region) => region.textContent !== '')).toHaveLength(1);
  setSpeakers(null);
  expect(screen.queryByText('Your speakers were disconnected.')).toBeNull();
});

describe('browserCallStart', () => {
  // The choice is made in Voice options, which knows nothing of the call.
  it('gives the speakers chosen for voice, and follows them', () => {
    const signedIn = { signedIn: true, channel: 'general', voiceAllowed: true, reachable: false, onUnauthorized: () => undefined };
    const voice = renderHook(() => useVoice(signedIn));
    const { speakers } = browserCallStart();
    const told = vi.fn(() => speakers?.chosen());
    const stop = speakers?.watch(told);
    expect(speakers?.chosen()).toBeNull();
    act(() => { void voice.result.current.client.chooseOutput({ id: 'desk', label: 'Desk speakers' }); });
    expect(told).toHaveBeenCalledTimes(1);
    expect(told).toHaveLastReturnedWith({ id: 'desk', label: 'Desk speakers' });
    stop?.();
    act(() => { void voice.result.current.client.chooseOutput(null); });
    expect(told).toHaveBeenCalledTimes(1);
    voice.unmount();
  });

  it('uses the saved microphone, and is live unless the saved mode is push-to-talk', () => {
    expect(browserCallStart()).toMatchObject({ microphone: null, transmit: true });
    window.sessionStorage.setItem('conch.web.voice.microphone', 'usb-mic');
    window.sessionStorage.setItem('conch.web.voice.microphone.name', 'USB');
    expect(browserCallStart().microphone).toEqual({ id: 'usb-mic', label: 'USB' });
  });
});
