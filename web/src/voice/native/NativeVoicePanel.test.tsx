// The desktop voice strip (issue #1376, D3-5 of #771), driven by a fake native
// voice and a fake presence socket: no helper, no browser engine, no network.
import { act, cleanup, createEvent, fireEvent, render, renderHook, screen, waitFor, within } from '@testing-library/react';
import { useState } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from '../../api';
import { ChannelList } from '../../ChannelList';
import { RosterInList, VoicePhase, VoiceStrip } from '../../phone';
import { setSoundAudience, sounds } from '../../sounds';
import * as desktopAccess from '../../platform/desktop/access';
import type { NativeVoiceHelper, NativeVoiceView, VoiceKeyDevicesResult, VoiceTalkBindingResult } from '../../platform/desktop/bridge';
import type { NativeVoice, NativeVoiceError, NativeVoiceOutcome } from '../../platform/types';
import type { ChannelV0 } from '../../schema/channel';
import { voicePresenceV3Schema, type VoicePresence, type VoicePresenceV2, type VoicePresenceV3 } from '../../schema/voice';
import { firstDelay, type SocketEvents } from '../../state/feed';
import type { Person } from '../../useLiveChannel';
import * as sdk from '../sdk';
import { confirmWithin, duplicateWarning, NativeVoicePanel } from './NativeVoicePanel';
import { initialVoice, type VoiceState } from '../connection';
import type { Companion, CompanionClient } from './useCompanion';
import { usePresence } from './usePresence';
import { shareDisabledWords, shareUnavailableWords, silentShareBefore, statusWords, talkKeyNotSetUp, talkKeyRefused, talkKeyUnreadable, words } from './words';

const idle: NativeVoiceView = { status: 'idle', generation: 0, channel: null, retryable: false };
const helper = (over: Partial<NativeVoiceHelper> = {}): NativeVoiceHelper => ({ version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt: 'ready', ...over });
const running = (over: Partial<NativeVoiceHelper> = {}, channel = 'general'): NativeVoiceView => ({ status: 'running', generation: 1, channel, retryable: false, helper: helper(over) });

function presence(...joins: readonly [number, string][]): VoicePresenceV2 {
  return {
    schema: 'conch.voice_presence.v2',
    channel_id: 1,
    configured: true,
    available: true,
    rooms: [{ participants: joins.map(([id, at]) => ({ principal_id: id, can_publish: true, transmitting: false, joined_at: at })) }],
  };
}

class Fake {
  view: NativeVoiceView;
  readonly calls: string[] = [];
  private readonly listeners = new Set<() => void>();
  deferred: ((out: { ok: true } | { ok: false; error: NativeVoiceError }) => void) | null = null;
  constructor(view: NativeVoiceView = idle) {
    this.view = view;
  }
  readonly callQuality = vi.fn(() => Promise.resolve({ ok: true as const, people: [{ principal: 2, lossPercent: 1.2, jitterMs: 3, rttMs: 20 }] }));
  readonly nv: NativeVoice = {
    callQuality: this.callQuality,
    snapshot: () => this.view,
    subscribe: (l) => {
      this.listeners.add(l);
      return () => {
        this.listeners.delete(l);
      };
    },
    join: (r) => {
      this.calls.push(`join ${r.channel} muted=${String(r.muted)} deafened=${String(r.deafened)}`);
      return Promise.resolve<NativeVoiceOutcome>({ ok: true, view: this.view });
    },
    leave: () => {
      this.calls.push('leave');
      return Promise.resolve<NativeVoiceOutcome>({ ok: true, view: this.view });
    },
    retry: () => {
      this.calls.push('retry');
      return Promise.resolve<NativeVoiceOutcome>({ ok: true, view: this.view });
    },
    setMute: (m) => {
      this.calls.push(`mute ${String(m)}`);
      return new Promise((resolve) => {
        this.deferred = resolve;
      });
    },
    setDeafen: (d) => {
      this.calls.push(`deafen ${String(d)}`);
      return Promise.resolve({ ok: true });
    },
    setDevices: () => Promise.resolve({ ok: true }),
    setTalkMode: () => Promise.resolve({ ok: true }),
    devices: () => Promise.resolve({ ok: false, error: 'unsupported' }),
    saveDevice: () => Promise.resolve({ ok: true }),
  };
  set(view: NativeVoiceView) {
    this.view = view;
    act(() => {
      for (const l of this.listeners) l();
    });
  }
}

// The presence socket: the test pushes frames to the page.
let sockets: { channel: string; events: SocketEvents }[] = [];
beforeEach(() => {
  sockets = [];
  vi.spyOn(api, 'openVoiceSocket').mockImplementation((channel, events) => {
    sockets.push({ channel, events });
    return Promise.resolve({ ok: true, value: { close: () => undefined } });
  });
  vi.spyOn(api, 'getVoicePresence').mockResolvedValue({ ok: false, failure: 'network' });
  vi.spyOn(api, 'reportVoicePresenceState').mockResolvedValue('done');
});
afterEach(() => {
  cleanup();
  setSoundAudience(null);
  vi.useRealTimers();
  vi.restoreAllMocks();
});

async function frame(p: VoicePresence) {
  await waitFor(() => { expect(sockets.length).toBeGreaterThan(0); });
  sendFrame(p);
}

function sendFrame(p: VoicePresence) {
  act(() => {
    const s = sockets.at(-1);
    s?.events.onOpen();
    s?.events.onFrame(JSON.stringify(p));
  });
}

async function closeSocket(code: number, reason?: string) {
  await act(async () => {
    sockets.at(-1)?.events.onClose(code, reason);
    await Promise.resolve();
  });
}

const channels: ChannelV0[] = [];
const people: ReadonlyMap<number, Person> = new Map([[2, { name: 'Ada' } as Person]]);

// binding is the talk key's name as main tells it, for this session and the next.
function strip(fake: Fake, channel: string | null = 'general', binding?: string, viewerName?: string) {
  if (binding !== undefined) fake.view = { ...fake.view, talkKey: { saved: binding, session: binding } };
  const ui = (ch: string | null, chat: boolean) => (
    <VoiceStrip.Provider value={chat ? () => undefined : null}>
      <NativeVoicePanel source={fake.nv} signedIn channel={ch} viewer={1} {...(viewerName === undefined ? {} : { viewerName })} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />
    </VoiceStrip.Provider>
  );
  const r = render(ui(channel, false));
  return { ...r, show: (ch: string | null, chat = false) => { r.rerender(ui(ch, chat)); } };
}

describe('native Voice options disclosure (#2195)', () => {
  afterEach(() => { vi.unstubAllGlobals(); });

  async function open(row = new DOMRect(300, 750, 875, 48), height = 900) {
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue(row);
    vi.spyOn(HTMLElement.prototype, 'offsetParent', 'get').mockReturnValue(document.body);
    vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(height);
    const fake = new Fake(running({ talkMode: 'push_to_talk' }));
    const { show } = strip(fake);
    const toggle = screen.getByRole('button', { name: 'Voice options' });
    toggle.focus();
    fireEvent.click(toggle, { detail: 1 });
    const retry = await screen.findByRole('button', { name: 'Try again' });
    return { fake, toggle, retry, show };
  }

  it.each(['Escape', 'Close'])('closes on %s and restores the toggle focus', async (action) => {
    const { toggle, retry } = await open();
    retry.focus();
    if (action === 'Escape') fireEvent.keyDown(retry, { key: 'Escape' });
    else fireEvent.click(screen.getByRole('button', { name: 'Close' }));
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(toggle);
  });

  it('dismisses on an outside press without preventing text selection', async () => {
    const { toggle } = await open();
    render(<p>Selectable chat text</p>);
    const text = screen.getByText('Selectable chat text');
    const press = createEvent.mouseDown(text);
    fireEvent(text, press);
    expect(press.defaultPrevented).toBe(false);
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
  });

  it('dismisses on a press that focuses an outside input and keeps focus there', async () => {
    const { toggle, retry } = await open();
    render(<input aria-label="Message" />);
    const field = screen.getByRole('textbox', { name: 'Message' });
    retry.focus();
    // jsdom needs the default mousedown focus action simulated.
    if (fireEvent.mouseDown(field)) field.focus();
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(field);
    fireEvent.mouseUp(field);
    expect(document.activeElement).toBe(field);
  });

  it('dismisses on a press on blank space and restores focus on the matching pointer release', async () => {
    const { toggle, retry } = await open();
    render(<div data-testid="blank-space" />);
    const blank = screen.getByTestId('blank-space');
    retry.focus();
    // A blank press blurs the focused control without focusing a new one.
    fireEvent.pointerDown(blank, { pointerId: 1, pointerType: 'mouse', isPrimary: true });
    act(() => {
      if (fireEvent.mouseDown(blank)) retry.blur();
    });
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    fireEvent.pointerUp(blank, { pointerId: 2, pointerType: 'touch' });
    expect(document.activeElement === document.body).toBe(true);
    fireEvent.pointerUp(blank, { pointerId: 1, pointerType: 'mouse', isPrimary: true });
    expect(document.activeElement).toBe(toggle);
  });

  it('Tabs into the panel, Shift+Tabs back, and Tabs out to Leave voice', async () => {
    const { toggle } = await open();
    expect(fireEvent.keyDown(toggle, { key: 'Tab' })).toBe(false);
    const first = screen.getByRole('button', { name: 'Close' });
    expect(document.activeElement).toBe(first);
    fireEvent.keyDown(first, { key: 'Tab', shiftKey: true });
    expect(document.activeElement).toBe(toggle);
    expect(toggle.getAttribute('aria-expanded')).toBe('true');

    const last = screen.getByRole('button', { name: 'Voice diagnostics' });
    last.focus();
    fireEvent.keyDown(last, { key: 'Tab' });
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Leave voice' }));
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
  });

  it('keeps focus in the open-microphone confirmation inside the panel', async () => {
    const { fake, toggle } = await open();
    fireEvent.click(screen.getByRole('radio', { name: 'Open microphone' }));
    const dialog = screen.getByRole('alertdialog', { name: 'Use the open microphone' });
    const confirm = within(dialog).getByRole('button', { name: 'Use open microphone' });
    expect(document.activeElement).toBe(confirm);
    fake.set(running({ talkMode: 'push_to_talk', muted: true }));
    expect(document.activeElement).toBe(confirm);
    expect(toggle.getAttribute('aria-expanded')).toBe('true');
  });

  it('closes on narrowing and returns focus to the toggle', async () => {
    vi.stubGlobal('innerWidth', 1215);
    const { toggle, retry } = await open();
    retry.focus();
    vi.stubGlobal('innerWidth', 360);
    act(() => { window.dispatchEvent(new Event('resize')); });
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(toggle);
  });

  it('focuses Close in the narrow modal sheet and clears inert on dismissal', async () => {
    vi.stubGlobal('innerWidth', 360);
    const { toggle } = await open(new DOMRect(12, 170, 336, 150), 480);
    const dialog = screen.getByRole('dialog', { name: 'Voice options' });
    const close = within(dialog).getByRole('button', { name: 'Close' });
    const bar = toggle.closest('.voice-bar');
    expect(dialog.getAttribute('aria-modal')).toBe('true');
    expect(document.activeElement).toBe(close);
    expect(bar?.hasAttribute('inert')).toBe(true);
    fireEvent.keyDown(close, { key: 'Escape' });
    expect(dialog.hasAttribute('hidden')).toBe(true);
    expect(bar?.hasAttribute('inert')).toBe(false);
    expect(document.activeElement).toBe(toggle);
  });

  it('closes when the helper leaves, with idle options still available', async () => {
    const { fake } = await open();
    fake.set(idle);
    const idleToggle = screen.getByRole('button', { name: 'Voice options' });
    expect(idleToggle.getAttribute('aria-expanded')).toBe('false');
    fireEvent.click(idleToggle);
    expect(await screen.findByRole('button', { name: 'Try again' })).toBeTruthy();
  });

  it.each(['Chat', 'Channels'])('keeps focus on %s when switching views, and stays closed on return', async (view) => {
    vi.stubGlobal('innerWidth', 360);
    const { toggle, show } = await open(new DOMRect(12, 170, 336, 150), 480);
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Close' }));
    render(<nav className="phone-nav">
      <button type="button" aria-current="page">Voice</button>
      <button type="button" onClick={() => { show('general', true); }}><span>{view}</span></button>
    </nav>);
    const destination = screen.getByRole('button', { name: view });
    const label = within(destination).getByText(view);
    // jsdom needs the browser's default mousedown focus action simulated.
    if (fireEvent.mouseDown(label)) act(() => { destination.focus(); });
    fireEvent.click(label, { detail: 1 });
    expect(document.activeElement).toBe(destination);
    expect(screen.queryByRole('dialog', { name: 'Voice options' })).toBeNull();
    show('general');
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    expect(screen.queryByRole('button', { name: 'Try again' })).toBeNull();
    expect(document.activeElement).toBe(destination);
  });
});

describe('usePresence', () => {
  const hook = () => renderHook(() => usePresence({ channel: 'general', joined: null, voiceAllowed: true, onUnauthorized: vi.fn() }));

  it('keeps the 1008 follow-up roster through the retry wait', async () => {
    vi.useFakeTimers();
    const read = presence([2, '2026-01-01T00:00:01Z']);
    vi.mocked(api.getVoicePresence).mockResolvedValueOnce({ ok: true, value: read });
    const { result } = hook();
    const initial: VoicePresenceV3 = { ...presence([1, '2026-01-01T00:00:00Z']), schema: voicePresenceV3Schema };
    sendFrame(initial);

    await closeSocket(1008);
    expect(api.getVoicePresence).toHaveBeenCalledWith('general');
    const snapshot = { kind: 'presence', presence: read, socketSchema: voicePresenceV3Schema };
    expect(result.current).toEqual(snapshot);

    act(() => { vi.advanceTimersByTime(firstDelay - 1); });
    expect(sockets).toHaveLength(1);
    expect(result.current).toEqual(snapshot);

    act(() => { vi.advanceTimersByTime(1); });
    expect(sockets).toHaveLength(2);
  });

  it('shows unreachable and retries when the 1008 follow-up read gets no answer', async () => {
    vi.useFakeTimers();
    const { result } = hook();
    sendFrame(presence([1, '2026-01-01T00:00:00Z']));

    await closeSocket(1008);
    expect(api.getVoicePresence).toHaveBeenCalledWith('general');
    expect(result.current).toEqual({ kind: 'unreachable' });
    // The feed is not left dead: it tries again after the backoff.
    act(() => { vi.advanceTimersByTime(firstDelay); });
    expect(sockets).toHaveLength(2);
  });

  it.each([
    { status: 503, refusal: 403, code: 'voice_not_allowed', kind: 'not_allowed' },
    { status: 500, refusal: 403, code: 'voice_not_allowed', kind: 'not_allowed' },
    { status: 504, refusal: 404, code: 'channel_not_found', kind: 'gone' },
    { status: 429, refusal: 404, code: 'channel_not_found', kind: 'gone' },
  ])('retries after a 1008 read with HTTP $status and stops on a later $refusal', async ({ status, refusal, code, kind }) => {
    vi.useFakeTimers();
    const read = vi.mocked(api.getVoicePresence);
    read.mockResolvedValueOnce({ ok: false, failure: 'invalid', status });
    const { result } = hook();
    sendFrame(presence([1, '2026-01-01T00:00:00Z']));

    await closeSocket(1008);
    expect(read).toHaveBeenCalledWith('general');
    expect(result.current).toEqual({ kind: 'unreachable' });
    act(() => { vi.advanceTimersByTime(firstDelay - 1); });
    expect(sockets).toHaveLength(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(sockets).toHaveLength(2);
    const roster = presence([2, '2026-01-01T00:00:01Z']);
    sendFrame(roster);
    expect(result.current).toEqual({ kind: 'presence', presence: roster, socketSchema: roster.schema });

    read.mockResolvedValueOnce({ ok: false, failure: 'invalid', status: refusal, code });
    await closeSocket(1008);
    expect(result.current).toEqual({ kind });
    act(() => { vi.advanceTimersByTime(120_000); });
    expect(sockets).toHaveLength(2);
    expect(read).toHaveBeenCalledTimes(2);
  });
});

describe('NativeVoicePanel', () => {
  it('reports its session phase to the lobby while outside the Voice view', () => {
    const fake = new Fake();
    const report = vi.fn();
    const { unmount } = render(
      <VoicePhase.Provider value={report}>
        <VoiceStrip.Provider value={() => undefined}>
          <NativeVoicePanel source={fake.nv} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />
        </VoiceStrip.Provider>
      </VoicePhase.Provider>,
    );
    expect(report).toHaveBeenLastCalledWith('idle');
    fake.set({ status: 'starting', generation: 1, channel: 'general', retryable: false });
    expect(report).toHaveBeenLastCalledWith('connecting');
    fake.set(running());
    expect(report).toHaveBeenLastCalledWith('connected');
    fake.set(running({ phase: 'reconnecting' }));
    expect(report).toHaveBeenLastCalledWith('reconnecting');
    fake.set({ status: 'failed', generation: 1, channel: 'general', retryable: true });
    expect(report).toHaveBeenLastCalledWith('unavailable');
    fake.set({ status: 'ended', generation: 1, channel: 'general', retryable: false });
    expect(report).toHaveBeenLastCalledWith('idle');
    fake.set(running());
    unmount();
    expect(report).toHaveBeenLastCalledWith('idle');
  });

  it('plays remote join, leave and share cues once, with no initial or reconnect backlog', async () => {
    const play = vi.spyOn(sounds, 'play').mockImplementation(() => undefined);
    setSoundAudience({ me: 1, allows: () => true });
    strip(new Fake(running()));
    const one = presence([1, '2026-11-17T00:00:00Z']);
    const two = presence([1, '2026-11-17T00:00:00Z'], [2, '2026-11-17T00:01:00Z']);
    const sharing: VoicePresenceV2 = { ...two, rooms: [{ participants: (two.rooms[0]?.participants ?? []).map((p) => p.principal_id === 2 ? { ...p, sharing: true, share_started_at: '2026-11-17T00:02:00Z' } : p) }] };
    await frame(one);
    expect(play).not.toHaveBeenCalled();
    await frame(two);
    await frame(sharing);
    await frame(sharing);
    await frame(one);
    expect(play.mock.calls).toEqual([['join'], ['share'], ['leave']]);
    const connections = sockets.length;
    act(() => { sockets.at(-1)?.events.onClose(1006); });
    await waitFor(() => { expect(sockets).toHaveLength(connections + 1); }, { timeout: 3000 });
    await frame(two);
    expect(play.mock.calls).toEqual([['join'], ['share'], ['leave']]);
    await frame(one);
    expect(play.mock.calls).toEqual([['join'], ['share'], ['leave'], ['leave']]);
  });

  it('keeps presence cues silent without an audience, while muted, or when only browsing', async () => {
    const play = vi.spyOn(sounds, 'play').mockImplementation(() => undefined);
    const fake = new Fake(running());
    strip(fake);
    const one = presence([1, '2026-11-17T00:00:00Z']);
    const two = presence([1, '2026-11-17T00:00:00Z'], [2, '2026-11-17T00:01:00Z']);
    await frame(one);
    await frame(two);
    setSoundAudience({ me: 1, allows: () => false });
    await frame(one);
    await frame(two);
    setSoundAudience({ me: 1, allows: () => true });
    fake.set(idle);
    await frame(one);
    await frame(two);
    expect(play).not.toHaveBeenCalled();
    // Rejoining this app resumes live cues without replacing its socket.
    fake.set(running());
    await frame(one);
    expect(play.mock.calls).toEqual([['leave']]);
  });

  it('never builds the browser engine or asks for a device', async () => {
    const room = vi.spyOn(sdk, 'newLiveKitRoom');
    const gum = vi.fn();
    const devices = vi.fn();
    Object.defineProperty(navigator, 'mediaDevices', { value: { getUserMedia: gum, enumerateDevices: devices }, configurable: true });
    const fake = new Fake(running());
    strip(fake);
    await frame(presence([1, '2026-01-01T00:00:00Z']));
    expect(room).not.toHaveBeenCalled();
    expect(gum).not.toHaveBeenCalled();
    expect(devices).not.toHaveBeenCalled();
    // Voice options is the helper's list, closed until opened.
    expect(screen.getByRole('button', { name: 'Voice options' }).getAttribute('aria-expanded')).toBe('false');
  });

  it('Join names the channel on screen and sends the last mute and deafen', async () => {
    const fake = new Fake(running({ muted: true, deafened: false }));
    const s = strip(fake);
    await frame(presence());
    fake.set(idle);
    const join = screen.getByRole('button', { name: /Join voice in #general/ });
    fireEvent.click(join);
    await waitFor(() => { expect(fake.calls).toEqual(['join general muted=true deafened=false']); });
    s.unmount();
  });

  // Issue #1457: a moderator's voice kick ends the helper with voice_removed.
  // The strip says so, never an internal error, and Join is there to go back.
  it('a voice kick says "removed from voice" and leaves Join on', async () => {
    const fake = new Fake(running());
    const s = strip(fake);
    await frame(presence([1, '2026-01-01T00:00:00Z']));
    fake.set({ status: 'ended', generation: 1, channel: 'general', retryable: false, problem: 'voice_removed', helper: helper({ phase: 'failed', reason: 'voice_removed', capture: 'off', blocked: ['not_connected'] }) });
    vi.mocked(api.getVoicePresence).mockResolvedValueOnce({ ok: true, value: presence([2, '2026-01-01T00:00:01Z']) });
    await closeSocket(1008, 'voice_removed');
    expect(screen.getByText('voice ended: you were removed from voice')).toBeTruthy();
    expect(within(screen.getByRole('list')).getByText('Ada')).toBeTruthy();
    expect(screen.getByText(/Not in voice/)).toBeTruthy();
    expect(screen.queryByText(/internal error/)).toBeNull();
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
    const join = screen.getByRole('button', { name: /Join voice in #general/ });
    expect(join).toHaveProperty('disabled', false);
    fireEvent.click(join);
    await waitFor(() => { expect(fake.calls).toEqual(['join general muted=false deafened=false']); });
    s.unmount();
  });

  it('keeps its destination when the channel on screen changes while joined', async () => {
    const fake = new Fake(running());
    const s = strip(fake, 'general');
    await frame(presence([1, '2026-01-01T00:00:00Z']));
    expect(screen.getByText(/Connected/).textContent).toContain('· #general');
    s.show('random');
    expect(screen.getByRole('button', { name: '#general' })).toBeTruthy();
    expect(fake.calls).toEqual([]);
    expect(sockets.every((k) => k.channel === 'general')).toBe(true);
  });

  it('shows muting… until the answer, then the confirmed state', async () => {
    const fake = new Fake(running());
    strip(fake);
    await frame(presence([1, '2026-01-01T00:00:00Z']));
    fireEvent.click(screen.getByRole('button', { name: 'Mute' }));
    expect(screen.getByRole('button', { name: 'muting…' })).toBeTruthy();
    expect(fake.calls).toEqual(['mute true']);
    // Not optimistic: nothing says muted yet.
    expect(screen.queryByText('muted')).toBeNull();
    fake.set(running({ muted: true }));
    await act(async () => {
      fake.deferred?.({ ok: true });
      await Promise.resolve();
    });
    expect(screen.getByRole('button', { name: 'Unmute' })).toBeTruthy();
    expect(screen.getByText('muted')).toBeTruthy();
  });

  it('deafen sends the toggle, and mute is locked while deafened', async () => {
    const fake = new Fake(running());
    strip(fake);
    await frame(presence([1, '2026-01-01T00:00:00Z']));
    fireEvent.click(screen.getByRole('button', { name: 'Deafen' }));
    await waitFor(() => { expect(fake.calls).toEqual(['deafen true']); });
    fake.set(running({ deafened: true }));
    expect(screen.getByRole('button', { name: 'Undeafen' })).toBeTruthy();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Muted by deafen' }).disabled).toBe(true);
  });

  it('lists the roster of the joined channel with names', async () => {
    const fake = new Fake(running());
    strip(fake);
    await frame(presence([1, '2026-01-01T00:00:00Z'], [2, '2026-01-01T00:00:01Z']));
    const list = screen.getByRole('list');
    expect(within(list).getByText('You')).toBeTruthy();
    expect(within(list).getByText('Ada')).toBeTruthy();
  });

  // Issue #2846: the first presence that lists the viewer comes after the
  // join. Until then the roster holds their place, unseen and unsaid, so that
  // the controls under it do not move.
  it('holds the viewer’s place in the roster from the join until presence lists them', async () => {
    const fake = new Fake();
    strip(fake);
    const held = () => document.querySelectorAll('.voice-roster li.reserved').length;
    await frame(presence());
    expect(document.querySelector('.voice-who')).toBeNull();
    fake.set({ status: 'starting', generation: 1, channel: 'general', retryable: false });
    expect(held()).toBe(1);
    expect(document.querySelector('.voice-who')?.getAttribute('aria-hidden')).toBe('true');
    expect(screen.queryByRole('list')).toBeNull();
    fake.set(running());
    expect(held()).toBe(1);
    await frame(presence([2, '2026-01-01T00:00:00Z']));
    expect(held()).toBe(1);
    expect(within(screen.getByRole('list', { name: '1 in voice' })).getAllByRole('listitem')).toHaveLength(1);
    await frame(presence([1, '2026-01-01T00:00:01Z'], [2, '2026-01-01T00:00:00Z']));
    expect(held()).toBe(0);
    expect(within(screen.getByRole('list', { name: '2 in voice' })).getAllByRole('listitem')).toHaveLength(2);
    await frame(presence());
    expect(held()).toBe(1);
    fake.set(idle);
    expect(document.querySelector('.voice-who')).toBeNull();
  });

  // Issue #3365: beside the channel list the strip has no roster; the list's
  // rows for the room say who sends, who is muted and whose camera is on, and
  // offer no menu.
  it('leaves who is in voice to the channel list where the list is beside it', async () => {
    const fake = new Fake(running({ muted: true }));
    const occupancy = new Map([[1, { count: 2, people: [1, 2] }]]);
    const general: ChannelV0[] = [{ id: 1, name: 'general', created_at: '2026-01-01T00:00:00Z' }];
    render(
      <RosterInList.Provider value>
        <ChannelList channels={general} selected="general" unread={new Map()} occupancy={occupancy} voiceNames={new Map([[1, 'nick'], [2, 'Ada']])} viewer={1} onOpen={() => undefined} />
        <NativeVoicePanel source={fake.nv} signedIn channel="general" viewer={1} viewerName="nick" people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />
      </RosterInList.Provider>,
    );
    const p = presence([1, '2026-01-01T00:00:00Z'], [2, '2026-01-01T00:00:01Z']);
    const second = p.rooms[0]?.participants[1];
    if (second !== undefined) {
      second.transmitting = true;
      second.camera = true;
    }
    await frame(p);
    const voice = within(screen.getByRole('region', { name: 'Voice' }));
    expect(voice.queryByRole('list')).toBeNull();
    const rows = within(screen.getByRole('list', { name: 'In voice in #general' }));
    // Someone else's camera is said on their row, as their chip's tag did.
    expect(rows.getByRole('button', { name: 'Ada, sending, camera' }).hasAttribute('aria-expanded')).toBe(false);
    expect(rows.getByRole('button', { name: 'nick, muted' })).toBeTruthy();
  });

  describe('the viewer in the roster (#1481)', () => {
    const roster = () => Array.from(screen.getByRole('list').querySelectorAll('.who')).map((el) => el.textContent);

    it('names the viewer by their own name when this app is in voice', async () => {
      strip(new Fake(running()), 'general', undefined, 'nick');
      await frame(presence([1, '2026-01-01T00:00:00Z'], [2, '2026-01-01T00:00:01Z']));
      expect(roster()).toEqual(['nick', 'Ada']);
    });

    // An older helper plays everyone as they send. One that can do more is in
    // NativeVolumes.test.tsx.
    it('offers no Mute for me and no volume, which a helper before v6 cannot set (#3576)', async () => {
      strip(new Fake(running({ version: 5 })), 'general', undefined, 'nick');
      await frame(presence([1, '2026-01-01T00:00:00Z'], [2, '2026-01-01T00:00:01Z']));
      fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
      expect(screen.queryByRole('button', { name: /for you$/ })).toBeNull();
      expect(screen.queryByText('Mute for me')).toBeNull();
      expect(screen.queryByRole('slider', { name: 'Volume of Ada' })).toBeNull();
    });

    it('says You while the name is not known', async () => {
      strip(new Fake(running()));
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      expect(roster()).toEqual(['You']);
    });

    it.each([
      ['Muted', { muted: true }],
      ['Deafened', { deafened: true }],
    ] as const)('shows the %s badge while presence still reports sending', async (label, state) => {
      const fake = new Fake(running({ transmitting: true }));
      strip(fake);
      const participant = { principal_id: 1, can_publish: true, transmitting: true, joined_at: '2026-01-01T00:00:00Z' };
      await frame({ ...presence(), rooms: [{ participants: [{ ...participant, transmitting: false }] }] });
      const list = within(screen.getByRole('list'));
      expect(list.getByRole('listitem').querySelector('.state.sending svg')).not.toBeNull();
      await frame({ ...presence(), rooms: [{ participants: [participant] }] });

      // The helper confirms the change before room presence catches up.
      fake.set(running(state));
      const chip = list.getByRole('listitem');
      expect(within(chip).getByRole('img', { name: label }).querySelector('svg')).not.toBeNull();
      expect(chip.querySelector('.state')).toBeNull();
      expect(chip.classList.contains('speaking')).toBe(false);
      expect(within(chip).queryByText(/^\((sending|speaking)\)$/)).toBeNull();
    });

    it.each([
      ['Muted', { muted: true }],
      ['Deafened', { deafened: true }],
    ] as const)('shows the remote %s badge from presence', async (label, controls) => {
      strip(new Fake(running()));
      const joinedAt = '2026-01-01T00:00:01Z';
      const participant = { principal_id: 2, can_publish: true, transmitting: true, joined_at: joinedAt };
      await frame({ ...presence(), rooms: [{ participants: [{ ...participant, ...controls, transmitting: false }] }] });
      const chip = screen.getByRole('listitem', { name: `Ada, ${label.toLowerCase()}` });
      expect(within(chip).getByRole('img', { name: label })).toBeTruthy();
      expect(chip.querySelector('.state')).toBeNull();
      await frame({ ...presence(), rooms: [{ participants: [{ ...participant, ...controls }] }] });
      expect(within(chip).getByRole('img', { name: label })).toBeTruthy();
      expect(chip.querySelector('.state.sending')).not.toBeNull();
      await frame({ ...presence(), rooms: [{ participants: [participant] }] });
      expect(within(chip).queryByRole('img', { name: label })).toBeNull();
      expect(chip.querySelector('.state.sending')).not.toBeNull();
    });

    it('reports controls only after the helper confirms them', async () => {
      const fake = new Fake(running({ participantSid: 'PA_first' }));
      const panel = strip(fake);
      const joinedAt = '2026-01-01T00:00:00Z';
      await frame(presence([1, joinedAt]));
      const identity = { participant_sid: 'PA_first' };
      await waitFor(() => { expect(api.reportVoicePresenceState).toHaveBeenLastCalledWith('general', { ...identity, revision: 1 }); });
      fake.set(running({ participantSid: 'PA_first', muted: true }));
      await waitFor(() => { expect(api.reportVoicePresenceState).toHaveBeenLastCalledWith('general', { ...identity, revision: 2, muted: true }); });
      fake.set(running({ participantSid: 'PA_first', deafened: true }));
      await waitFor(() => { expect(api.reportVoicePresenceState).toHaveBeenLastCalledWith('general', { ...identity, revision: 3, deafened: true }); });
      fake.set(running({ participantSid: 'PA_next', deafened: true }));
      await waitFor(() => { expect(api.reportVoicePresenceState).toHaveBeenLastCalledWith('general', { participant_sid: 'PA_next', revision: 1, deafened: true }); });
      panel.unmount();
      strip(fake);
      await waitFor(() => { expect(api.reportVoicePresenceState).toHaveBeenLastCalledWith('general', { participant_sid: 'PA_next', revision: 2, deafened: true }); });
    });

    it('recovers the revision once after a renderer restart with the same helper SID', async () => {
      const fake = new Fake(running({ participantSid: 'PA_kept', deafened: true }));
      const report = vi.mocked(api.reportVoicePresenceState);
      const renderer = strip(fake);
      const state = { participant_sid: 'PA_kept', deafened: true };
      await waitFor(() => { expect(report).toHaveBeenLastCalledWith('general', { ...state, revision: 1 }); });
      renderer.unmount();
      window.sessionStorage.clear();
      report.mockClear().mockResolvedValueOnce({ currentRevision: 42 });
      strip(fake);
      await waitFor(() => {
        expect(report.mock.calls).toEqual([
          ['general', { ...state, revision: 1 }],
          ['general', { ...state, revision: 43 }],
        ]);
      });
      fake.set(running({ participantSid: 'PA_kept', muted: true }));
      await waitFor(() => {
        expect(report).toHaveBeenLastCalledWith('general', { participant_sid: 'PA_kept', revision: 44, muted: true });
      });
    });

    it('says the name is on another device while another client holds the place', async () => {
      strip(new Fake(), 'general', undefined, 'nick');
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      expect(roster()).toEqual(['nick (on another device)']);
    });

    it('says You (on another device) when the name is not known', async () => {
      strip(new Fake());
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      expect(roster()).toEqual(['You (on another device)']);
    });

    it('does not say another device of this app’s own just-left session', async () => {
      const fake = new Fake(running());
      strip(fake, 'general', undefined, 'nick');
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      fake.set(idle);
      expect(roster()).toEqual(['nick']);
    });
  });

  it('says the person was muted at a screen lock until they unmute or leave', async () => {
    const note = 'You were muted when your screen locked';
    const fake = new Fake({ ...running({ muted: true }), mutedByLock: true });
    strip(fake);
    await frame(presence([1, '2026-01-01T00:00:00Z']));
    const bar = document.querySelector('.voice-bar');
    if (bar === null) throw new Error('no voice bar');
    expect(within(bar as HTMLElement).getByText(note)).toBeTruthy();
    // Unmuted (main drops the marker with the mute): the note is gone.
    fake.set(running({ muted: false }));
    expect(within(bar as HTMLElement).queryByText(note)).toBeNull();
    // A marker with no mute in force is not shown either.
    fake.set({ ...running({ muted: false }), mutedByLock: true });
    expect(within(bar as HTMLElement).queryByText(note)).toBeNull();
    // Left: gone.
    fake.set(idle);
    expect(within(bar as HTMLElement).queryByText(note)).toBeNull();
  });

  it('says why an unmute was refused while the screen is locked', async () => {
    const fake = new Fake({ ...running({ muted: true }), mutedByLock: true });
    strip(fake);
    await frame(presence([1, '2026-01-01T00:00:00Z']));
    fireEvent.click(screen.getByRole('button', { name: 'Unmute' }));
    expect(fake.calls).toEqual(['mute false']);
    await act(async () => {
      fake.deferred?.({ ok: false, error: 'locked' });
      await Promise.resolve();
    });
    expect(screen.getByText('Your screen is locked. Unlock it to unmute.')).toBeTruthy();
  });

  it('Leave calls leave', async () => {
    const fake = new Fake(running());
    strip(fake);
    await frame(presence([1, '2026-01-01T00:00:00Z']));
    fireEvent.click(screen.getByRole('button', { name: 'Leave voice' }));
    await waitFor(() => { expect(fake.calls).toEqual(['leave']); });
  });

  describe('the words', () => {
    const views: [string, NativeVoiceView][] = [
      ['idle', idle],
      ['unavailable', { status: 'unavailable', generation: 1, channel: null, retryable: false, problem: 'not-installed' }],
      ['starting', { status: 'starting', generation: 1, channel: 'general', retryable: false }],
      ['running', running()],
      ['stopping', { status: 'stopping', generation: 1, channel: 'general', retryable: false }],
      ['ended', { status: 'ended', generation: 1, channel: 'general', retryable: false, problem: 'left', helper: helper() }],
      ['failed', { status: 'failed', generation: 1, channel: 'general', retryable: true, problem: 'connect_failed' }],
      ['lost', { status: 'lost', generation: 1, channel: 'general', retryable: false, problem: 'owner_lost' }],
      ['reconnecting', running({ phase: 'reconnecting', reason: 'connection_lost', retryInMs: 3000 })],
      ['talking', running({ transmitting: true })],
      ['deafened', running({ deafened: true })],
    ];
    it.each(views)('says the line for %s', async (_name, view) => {
      const fake = new Fake(view);
      strip(fake, 'general', 'Right Ctrl');
      await frame(presence());
      expect(screen.getAllByText(words(view, 'Right Ctrl').text).length).toBeGreaterThan(0);
    });
    it('names a status for every state', () => {
      expect(Object.keys(statusWords)).toHaveLength(8);
    });
    it('says why voice is unavailable', () => {
      strip(new Fake({ status: 'unavailable', generation: 1, channel: null, retryable: false, problem: 'untrusted' }));
      expect(screen.getByText('The voice helper is not trusted, so it was not started.')).toBeTruthy();
      expect(screen.queryByRole('button', { name: /Join/ })).toBeNull();
    });
    it('says the folder is the problem for an untrusted helper in a writable folder (issue #1850)', () => {
      strip(new Fake({ status: 'unavailable', generation: 1, channel: null, retryable: false, problem: 'untrusted', cause: 'folder-writable' }));
      expect(screen.getByText("voice is not available here; text chat is unaffected: the voice helper's folder can be changed by other users")).toBeTruthy();
      expect(screen.getByText('The voice helper is in a folder that other users can change, so it was not started.')).toBeTruthy();
    });
    it('keeps the connection detail behind Details, as text (issue #1850)', () => {
      const detail = '<b>could not reach</b> wss://lk.example/rtc?access_token=<redacted>';
      strip(new Fake({ status: 'ended', generation: 1, channel: 'general', retryable: true, problem: 'connect_failed', helper: helper(), detail }));
      expect(screen.queryByText(detail)).toBeNull();
      const toggle = screen.getByRole('button', { name: 'Details' });
      expect(toggle.getAttribute('aria-expanded')).toBe('false');
      fireEvent.click(toggle);
      expect(screen.getByText(detail).tagName).toBe('P');
      expect(screen.getByText(detail).querySelector('b')).toBeNull();
      expect(toggle.getAttribute('aria-expanded')).toBe('true');
    });
    it('says the folder is the problem for an untrusted helper in a writable folder (issue #1850)', () => {
      strip(new Fake({ status: 'unavailable', generation: 1, channel: null, retryable: false, problem: 'untrusted', cause: 'folder-writable' }));
      expect(screen.getByText("voice is not available here; text chat is unaffected: the voice helper's folder can be changed by other users")).toBeTruthy();
      expect(screen.getByText('The voice helper is in a folder that other users can change, so it was not started.')).toBeTruthy();
    });
    it('keeps the connection detail behind Details, as text (issue #1850)', () => {
      const detail = '<b>could not reach</b> wss://lk.example/rtc?access_token=<redacted>';
      strip(new Fake({ status: 'ended', generation: 1, channel: 'general', retryable: true, problem: 'connect_failed', helper: helper(), detail }));
      expect(screen.queryByText(detail)).toBeNull();
      const toggle = screen.getByRole('button', { name: 'Details' });
      expect(toggle.getAttribute('aria-expanded')).toBe('false');
      fireEvent.click(toggle);
      expect(screen.getByText(detail).tagName).toBe('P');
      expect(screen.getByText(detail).querySelector('b')).toBeNull();
      expect(toggle.getAttribute('aria-expanded')).toBe('true');
    });
    it('says to restart after an update replaced the install, and offers neither Join nor Retry (issue #1600)', () => {
      strip(new Fake({ status: 'unavailable', generation: 1, channel: null, retryable: false, problem: 'update-pending' }));
      expect(screen.getByText('Restart Conch to finish the update.')).toBeTruthy();
      expect(screen.queryByRole('button', { name: /Join|Retry/ })).toBeNull();
    });
    it('uses the talk key name given, and the fallback otherwise', () => {
      strip(new Fake(running()), 'general', 'Right Ctrl');
      expect(screen.getByText('mic on · hold Right Ctrl to talk')).toBeTruthy();
      cleanup();
      strip(new Fake(running()));
      expect(screen.getByText('mic on · hold your talk key to talk')).toBeTruthy();
    });
  });

  describe('Retry', () => {
    it('shows for a retryable failure and calls retry', async () => {
      const fake = new Fake({ status: 'failed', generation: 1, channel: 'general', retryable: true, problem: 'connect_failed' });
      strip(fake);
      fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
      await waitFor(() => { expect(fake.calls).toEqual(['retry']); });
      expect(screen.getByRole('button', { name: 'Leave voice' })).toBeTruthy();
    });
    it('is absent when the view is not retryable', () => {
      strip(new Fake({ status: 'failed', generation: 1, channel: 'general', retryable: false, problem: 'duplicate_identity' }));
      expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
      expect(screen.getByText(/already in this call elsewhere/)).toBeTruthy();
    });
  });

  describe('duplicate identity', () => {
    it('warns, then joins only on a second Join within 10 s', async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
      const fake = new Fake();
      strip(fake);
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      const join = () => screen.getByRole('button', { name: /Join voice/ });
      fireEvent.click(join());
      expect(screen.getByText(duplicateWarning)).toBeTruthy();
      expect(fake.calls).toEqual([]);
      fireEvent.click(join());
      await vi.waitFor(() => { expect(fake.calls).toEqual(['join general muted=false deafened=false']); });
    });

    it('asks again once 10 s have passed', async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
      const fake = new Fake();
      strip(fake);
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      fireEvent.click(screen.getByRole('button', { name: /Join voice/ }));
      act(() => {
        vi.advanceTimersByTime(confirmWithin + 1);
      });
      expect(screen.queryByText(duplicateWarning)).toBeNull();
      fireEvent.click(screen.getByRole('button', { name: /Join voice/ }));
      expect(fake.calls).toEqual([]);
      expect(screen.getByText(duplicateWarning)).toBeTruthy();
    });

    it('does not warn about this app’s own just-left session', async () => {
      const fake = new Fake(running());
      strip(fake);
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      fake.set(idle);
      expect(screen.queryByText(duplicateWarning)).toBeNull();
      fireEvent.click(screen.getByRole('button', { name: /Join voice/ }));
      await waitFor(() => { expect(fake.calls).toEqual(['join general muted=false deafened=false']); });
    });

    it.each([
      { device: 'this app', joinedAt: '2026-01-01T00:00:01Z', warns: false },
      { device: 'another device', joinedAt: '2026-01-01T00:00:03Z', warns: true },
    ])('checks the first roster entry after Leave when it belongs to $device', async ({ joinedAt, warns }) => {
      const fake = new Fake();
      strip(fake, 'general', undefined, 'nick');
      await frame(presence());
      vi.useFakeTimers();
      const click = (name: string | RegExp) => act(async () => {
        fireEvent.click(screen.getByRole('button', { name }));
        await Promise.resolve();
      });
      const joinCall = 'join general muted=false deafened=false';

      vi.setSystemTime(new Date('2026-01-01T00:00:00Z'));
      await click(/Join voice/);
      expect(fake.calls).toEqual([joinCall]);
      vi.setSystemTime(new Date('2026-01-01T00:00:02Z'));
      fake.set(running());

      vi.setSystemTime(new Date('2026-01-01T00:00:04Z'));
      await click('Leave voice');
      fake.set(idle);
      sendFrame(presence([1, joinedAt]));

      expect(screen.getByText(warns ? 'nick (on another device)' : 'nick')).toBeTruthy();
      await click(/Join voice/);
      if (warns) {
        expect(screen.getByText(duplicateWarning)).toBeTruthy();
        expect(fake.calls).toEqual([joinCall, 'leave']);
        await click(/Join voice/);
      }
      expect(screen.queryByText(duplicateWarning)).toBeNull();
      expect(fake.calls).toEqual([joinCall, 'leave', joinCall]);
    });

    it('warns when presence shows a different session than the one noted', async () => {
      const fake = new Fake(running());
      strip(fake);
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      fake.set(idle);
      await frame(presence([1, '2026-01-01T00:05:00Z']));
      fireEvent.click(screen.getByRole('button', { name: /Join voice/ }));
      expect(screen.getByText(duplicateWarning)).toBeTruthy();
      expect(fake.calls).toEqual([]);
    });
  });

  it('names the talk key from main’s view, else the fallback', async () => {
    const named = new Fake(running({ ptt: 'ready' }));
    const a = strip(named, 'general', 'Mouse 4');
    expect(await screen.findByText(/hold Mouse 4 to talk/)).toBeTruthy();
    a.unmount();
    cleanup();
    strip(new Fake(running({ ptt: 'ready' })));
    expect(await screen.findByText(/hold your talk key to talk/)).toBeTruthy();
  });

  describe('share and watch (#1582)', () => {
    function companionOf(over: Partial<VoiceState> = {}) {
      const calls: string[] = [];
      const presences = vi.fn<CompanionClient['presence']>();
      const outs: number[] = [];
      const state: VoiceState = { ...initialVoice, ...over };
      const client: CompanionClient = {
        subscribe: () => () => undefined,
        snapshot: () => state,
        startCompanionShare: (c) => { calls.push(`share ${c}`); },
        watchCompanionStream: (c, p) => { calls.push(`watch ${c} ${String(p)}`); },
        stopShare: () => { calls.push('stop'); },
        restartShare: () => { calls.push('restart'); return Promise.resolve(); },
        watchStream: () => undefined,
        focusShare: () => undefined,
        setShareQuality: () => Promise.resolve(),
        presence: presences,
        attachStream: () => undefined,
        previewStream: (_principal, on) => on,
        attachPreview: () => undefined,
        readShareStats: () => Promise.resolve(null),
        diagnosticsSources: () => [],
        outOfVoice: () => { outs.push(outs.length + 1); },
        attachShareSelf: () => undefined,
        shareSurface: () => null,
      };
      const companion: Companion = { client, state };
      return { companion, calls, presences, outs };
    }
    function withCompanion(fake: Fake, companion: Companion | null, channel = 'general') {
      return render(
        <NativeVoicePanel source={fake.nv} signedIn channel={channel} viewer={1} people={people} voiceAllowed channels={channels} companion={companion} onUnauthorized={() => undefined} onOpen={() => undefined} />,
      );
    }
    const sharingPresence = (): VoicePresenceV2 => {
      const p = presence([1, '2026-01-01T00:00:00Z'], [2, '2026-01-01T00:00:01Z']);
      const second = p.rooms[0]?.participants[1];
      if (second !== undefined) Object.assign(second, { sharing: true, share_started_at: '2026-01-01T00:00:02Z' });
      return p;
    };

    it('tracks the LIVE badges in the roster and tiles on each room presence frame (#2555)', async () => {
      const { companion } = companionOf({ watched: new Set([2]) });
      withCompanion(new Fake(running()), companion);
      const room = presence([1, '2026-01-01T00:00:00Z'], [2, '2026-01-01T00:00:01Z'], [3, '2026-01-01T00:00:02Z']);
      const sharing = (...principals: number[]): VoicePresenceV2 => ({
        ...room,
        rooms: room.rooms.map((r) => ({
          ...r,
          participants: r.participants.map((p) => principals.includes(p.principal_id)
            ? { ...p, sharing: true, share_started_at: '2026-01-01T00:00:03Z' }
            : p),
        })),
      });
      await frame(room);
      const list = within(screen.getByRole('list', { name: '3 in voice' }));
      expect(screen.queryByText('LIVE')).toBeNull();

      sendFrame(sharing(2, 3));
      for (const name of ['Ada', 'Member 3']) {
        expect(within(list.getByRole('listitem', { name: `${name}, sharing their screen` })).getByText('LIVE')).toBeTruthy();
      }
      for (const name of ['Shared screen', "Member 3's stream"]) {
        const tile = within(screen.getByRole('region', { name }));
        expect(tile.getByRole('img', { name: 'sharing their screen' }).textContent).toBe('LIVE');
      }
      expect(screen.getAllByText('LIVE')).toHaveLength(4);

      sendFrame(sharing(3));
      expect(list.queryByRole('listitem', { name: 'Ada, sharing their screen' })).toBeNull();
      expect(screen.queryByRole('region', { name: 'Shared screen' })).toBeNull();
      expect(screen.getAllByText('LIVE')).toHaveLength(2);
      sendFrame(room);
      expect(screen.queryByText('LIVE')).toBeNull();
    });

    it('offers no share where the bridge has no companion', async () => {
      withCompanion(new Fake(running()), null);
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      expect(screen.queryByRole('button', { name: 'Share screen' })).toBeNull();
    });

    it('shows companion share stats beside the call quality of each other person, and asks for neither once closed', async () => {
      const c = companionOf({ phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false } });
      const getRTCStatsReport = vi.fn(() => Promise.resolve(new Map([
        ['out', { type: 'outbound-rtp', kind: 'video', frameWidth: 1280, frameHeight: 720, qualityLimitationReason: 'cpu' }],
      ])));
      const sources = vi.spyOn(c.companion.client, 'diagnosticsSources').mockReturnValue([{ kind: 'sent', track: { getRTCStatsReport } }]);
      const fake = new Fake(running());
      withCompanion(fake, c.companion);
      await frame(presence([1, '2026-01-01T00:00:00Z'], [2, '2026-01-01T00:00:01Z']));
      expect(sources).not.toHaveBeenCalled();
      expect(fake.callQuality).not.toHaveBeenCalled();
      fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
      fireEvent.click(screen.getByRole('button', { name: 'Voice diagnostics' }));
      const quality = within(screen.getByRole('region', { name: 'Call quality' }));
      await waitFor(() => { expect(quality.getByRole('listitem').textContent).toContain(' · Packet loss — · Jitter 3 ms · Server RTT 20 ms'); });
      expect(await screen.findByText(/Your share .* Resolution 1280×720 · Limit cpu/)).toBeTruthy();
      expect(getRTCStatsReport).toHaveBeenCalledTimes(1);
      expect(fake.callQuality).toHaveBeenCalledTimes(1);
      // The options closed around the open diagnostics: hidden, so not asked.
      vi.useFakeTimers();
      try {
        fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
        await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
        expect(fake.callQuality).toHaveBeenCalledTimes(1);
        expect(getRTCStatsReport).toHaveBeenCalledTimes(1);
        fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
        expect(fake.callQuality).toHaveBeenCalledTimes(2);
        await act(async () => { await vi.advanceTimersByTimeAsync(4000); });
        expect(fake.callQuality).toHaveBeenCalledTimes(4);
        expect(getRTCStatsReport).toHaveBeenCalledTimes(4);
        expect(quality.getByRole('listitem').textContent).toContain('Packet loss 1.2%');
      } finally {
        vi.useRealTimers();
      }
    });

    it('Share starts the companion in the joined channel and leaves mute and deafen alone', async () => {
      const fake = new Fake(running());
      const c = companionOf();
      withCompanion(fake, c.companion);
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      expect(screen.getByText(silentShareBefore)).toBeTruthy();
      fireEvent.click(screen.getByRole('button', { name: 'Share screen' }));
      expect(c.calls).toEqual(['share general']);
      expect(fake.calls).toEqual([]);
      expect(screen.getByRole('button', { name: 'Mute' })).toBeTruthy();
      expect(screen.getByRole('button', { name: 'Deafen' })).toBeTruthy();
    });

    it('while sharing, the indicator names the channel and Stop returns to the strip with voice untouched', async () => {
      const fake = new Fake(running({ muted: true }));
      const c = companionOf({ phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false } });
      withCompanion(fake, c.companion);
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      expect(screen.getByText('Sharing your screen in #general')).toBeTruthy();
      fireEvent.click(screen.getByRole('button', { name: 'Stop sharing' }));
      expect(c.calls).toEqual(['stop']);
      expect(fake.calls).toEqual([]);
      expect(screen.getByRole('button', { name: 'Unmute' })).toBeTruthy();
      expect(screen.getByRole('button', { name: 'Leave voice' })).toBeTruthy();
    });

    it('tells the companion when voice is left, so a notice from before the leave goes (issue #1992)', async () => {
      const fake = new Fake(running());
      const c = companionOf();
      withCompanion(fake, c.companion);
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      expect(c.outs).toEqual([]);
      act(() => {
        fake.set(idle);
      });
      expect(c.outs).toEqual([1]);
    });

    it('is disabled with its reason out of voice, and while the helper connects', async () => {
      const out = withCompanion(new Fake(idle), companionOf().companion);
      await frame(presence());
      expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Share screen' }).disabled).toBe(true);
      expect(screen.getByText(shareDisabledWords.notJoined)).toBeTruthy();
      out.unmount();
      cleanup();
      withCompanion(new Fake(running({ phase: 'connecting' })), companionOf().companion);
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Share screen' }).disabled).toBe(true);
      expect(screen.getByText(shareDisabledWords.connecting)).toBeTruthy();
    });

    it('is disabled when the channel on screen is not the one joined', async () => {
      withCompanion(new Fake(running()), companionOf().companion, 'random');
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Share screen' }).disabled).toBe(true);
    });

    it('is disabled before a press when main reports capture-unsupported, with its reason and no quality choices, but watching stays on', async () => {
      const integrations = vi.fn(() => Promise.resolve({ rows: [{ id: 'capture', state: 'unavailable', why: 'capture-unsupported' }] as const }));
      vi.spyOn(desktopAccess, 'settingsBridge').mockReturnValue({ integrations });
      const c = companionOf();
      withCompanion(new Fake(running()), c.companion);
      await frame(sharingPresence());
      const share = screen.getByRole<HTMLButtonElement>('button', { name: 'Share screen' });
      await waitFor(() => { expect(share.disabled).toBe(true); });
      expect(integrations).toHaveBeenCalledOnce();
      expect(screen.getByText(shareUnavailableWords['capture-unsupported'])).toBeTruthy();
      expect(share.getAttribute('aria-describedby')).toBe('native-share-why');
      expect(screen.queryByLabelText('Resolution')).toBeNull();
      expect(screen.queryByLabelText('Frame rate')).toBeNull();
      fireEvent.click(share);
      expect(c.calls).toEqual([]);
      fireEvent.click(within(screen.getByRole('region', { name: "Ada's stream" })).getByRole('button', { name: 'Watch stream' }));
      expect(c.calls).toEqual(['watch general 2']);
    });

    it('keeps Share as it was when main reports no-portal on Linux', async () => {
      const integrations = vi.fn(() => Promise.resolve({ rows: [{ id: 'capture', state: 'unavailable', why: 'no-portal' }] as const }));
      vi.spyOn(desktopAccess, 'settingsBridge').mockReturnValue({ integrations });
      const c = companionOf();
      withCompanion(new Fake(running()), c.companion);
      await frame(presence([1, '2026-01-01T00:00:00Z']));
      await waitFor(() => { expect(integrations).toHaveBeenCalledOnce(); });
      expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Share screen' }).disabled).toBe(false);
      expect(screen.getByLabelText('Resolution')).toBeTruthy();
      expect(screen.getByLabelText('Frame rate')).toBeTruthy();
      fireEvent.click(screen.getByRole('button', { name: 'Share screen' }));
      expect(c.calls).toEqual(['share general']);
    });

    it('gives the companion the joined channel’s presence, and tiles for the others’ streams with Watch stream', async () => {
      const c = companionOf();
      withCompanion(new Fake(running()), c.companion);
      await frame(sharingPresence());
      expect(c.presences).toHaveBeenCalled();
      fireEvent.click(within(screen.getByRole('region', { name: "Ada's stream" })).getByRole('button', { name: 'Watch stream' }));
      expect(c.calls).toEqual(['watch general 2']);
    });

    it('passes the v3 socket schema to the companion client', async () => {
      const c = companionOf();
      withCompanion(new Fake(running()), c.companion);
      const p: VoicePresenceV3 = { ...presence([1, '2026-01-01T00:00:00Z']), schema: voicePresenceV3Schema };
      await frame(p);
      expect(c.presences).toHaveBeenLastCalledWith(p, voicePresenceV3Schema);
    });

    it('draws no tiles and gives no presence out of voice', async () => {
      const c = companionOf();
      withCompanion(new Fake(idle), c.companion);
      await frame(sharingPresence());
      expect(c.presences).not.toHaveBeenCalled();
      expect(screen.queryByRole('region', { name: "Ada's stream" })).toBeNull();
    });

    // The Linux share's sound (issue #1854): main's view carries it only with
    // main's switch on.
    describe('the share’s sound', () => {
      const v3 = (audio: NonNullable<NativeVoiceHelper['shareAudio']>, over: Partial<NativeVoiceHelper> = {}): NativeVoiceHelper =>
        helper({ version: 3, playback: 'on', talkMode: 'push_to_talk', shareAudio: audio, ...over });
      const on = { state: 'on', muted: false, sources: 2 } as const;
      const sounding = (audio: NonNullable<NativeVoiceHelper['shareAudio']> = on): NativeVoiceView => ({
        status: 'running',
        generation: 1,
        channel: 'general',
        retryable: false,
        helper: v3(audio),
        shareSound: { choice: 'system_excluding_call' },
      });
      const sharing = (): Companion => companionOf({ phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false } }).companion;

      function withSource(fake: Fake, calls: string[], companion: Companion) {
        const source: NativeVoice = {
          ...fake.nv,
          shareSound: {
            start: () => {
              calls.push('start');
              return Promise.resolve({ ok: false, error: 'not-offered' });
            },
            choose: (c) => {
              calls.push(`choose ${c}`);
              return Promise.resolve({ ok: true, share: null });
            },
            mute: (m) => {
              calls.push(`share-mute ${String(m)}`);
              return Promise.resolve({ ok: true });
            },
            end: () => {
              calls.push('end');
              return Promise.resolve(true);
            },
            shareEnded: () => {
              calls.push('share ended');
              return Promise.resolve(true);
            },
          },
        };
        return render(
          <NativeVoicePanel source={source} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} companion={companion} onUnauthorized={() => undefined} onOpen={() => undefined} />,
        );
      }

      it('with the switch off (no share sound in the view): no toggle, no mute, the silent words, and nothing asked of main', async () => {
        const calls: string[] = [];
        withSource(new Fake({ status: 'running', generation: 1, channel: 'general', retryable: false, helper: v3(on) }), calls, sharing());
        await frame(presence([1, '2026-01-01T00:00:00Z']));
        expect(screen.queryByRole('checkbox', { name: 'Share with sound' })).toBeNull();
        expect(screen.queryByRole('button', { name: /share sound/ })).toBeNull();
        expect(screen.getByText('Sharing your screen in #general')).toBeTruthy();
        expect(calls).toEqual([]);
      });

      it('the mute sits beside Stop, shows the helper’s confirmed state, and is apart from the microphone’s Mute and Deafen', async () => {
        const calls: string[] = [];
        const fake = new Fake(sounding());
        withSource(fake, calls, sharing());
        await frame(presence([1, '2026-01-01T00:00:00Z']));
        const stop = screen.getByRole('button', { name: 'Stop sharing' });
        const mute = screen.getByRole('button', { name: 'Mute share sound' });
        expect(stop.nextElementSibling).toBe(mute);
        expect(mute.getAttribute('aria-pressed')).toBe('false');
        expect(screen.getByText('Sharing your screen and its sound in #general (sound from 2 apps)')).toBeTruthy();
        // The share-sound mute asks main for the share's mute and nothing of the microphone's.
        fireEvent.click(mute);
        await waitFor(() => { expect(calls).toContain('share-mute true'); });
        expect(fake.calls).toEqual([]);
        // The microphone's Mute is its own and asks for no share mute.
        calls.length = 0;
        fireEvent.click(screen.getByRole('button', { name: 'Mute' }));
        expect(fake.calls).toEqual(['mute true']);
        expect(calls.filter((c) => c.startsWith('share-mute'))).toEqual([]);
        // The helper's word moves the button, nothing else.
        fake.set(sounding({ state: 'on', muted: true, sources: 2 }));
        expect(screen.getByRole('button', { name: 'Unmute share sound' }).getAttribute('aria-pressed')).toBe('true');
      });

      it('says without sound until the helper says on, then with it', async () => {
        const fake = new Fake(sounding({ state: 'off', muted: false, sources: 0 }));
        withSource(fake, [], sharing());
        await frame(presence([1, '2026-01-01T00:00:00Z']));
        expect(screen.getByText('Sharing your screen without sound in #general')).toBeTruthy();
        expect(screen.queryByRole('button', { name: /share sound/ })).toBeNull();
        fake.set(sounding());
        expect(screen.getByText(/Sharing your screen and its sound in #general/)).toBeTruthy();
        expect(screen.getByRole('button', { name: 'Mute share sound' })).toBeTruthy();
      });

      it('asks main to add the sound when the share goes live (the end is the hook’s, tested with it)', async () => {
        const calls: string[] = [];
        const fake = new Fake(sounding({ state: 'off', muted: false, sources: 0 }));
        withSource(fake, calls, sharing());
        await frame(presence([1, '2026-01-01T00:00:00Z']));
        await waitFor(() => { expect(calls).toEqual(['start']); });
      });

      it('the toggle before the picker: on by default, and one click to “without sound”', async () => {
        const calls: string[] = [];
        const idleShare = companionOf({ phase: 'connected', channel: 'general', companion: true }).companion;
        withSource(new Fake(sounding({ state: 'off', muted: false, sources: 0 })), calls, idleShare);
        await frame(presence([1, '2026-01-01T00:00:00Z']));
        const box = screen.getByRole<HTMLInputElement>('checkbox', { name: 'Share with sound' });
        expect(box.checked).toBe(true);
        expect(screen.queryByText(silentShareBefore)).toBeNull();
        fireEvent.click(box);
        await waitFor(() => { expect(calls).toEqual(['choose none']); });
      });
    });
  });
});

function activate(button: HTMLElement, code: 'Enter' | 'Space' = 'Enter') {
  button.focus();
  const key = code === 'Space' ? ' ' : 'Enter';
  if (!fireEvent.keyDown(button, { key, code })) return;
  if (code === 'Space' && !fireEvent.keyUp(button, { key, code })) return;
  // jsdom does not synthesize the click from a button's keyboard activation.
  fireEvent.click(button, { detail: 0 });
}

function openTalkKey(keyboard = true) {
  const options = screen.getByRole('button', { name: 'Voice options' });
  if (options.getAttribute('aria-expanded') !== 'true') {
    if (keyboard) activate(options);
    else fireEvent.click(options, { detail: 1 });
  }
  const setup = screen.getByRole('button', { name: /^(?:Set|Change) talk key$/ });
  if (keyboard) activate(setup);
  else fireEvent.click(setup, { detail: 1 });
}

function keySetupSource(fake: Fake, platform: 'linux' | 'win32') {
  const saveTalkBinding = vi.fn<NonNullable<NativeVoice['saveTalkBinding']>>().mockResolvedValue({ ok: true });
  const source: NativeVoice = { ...fake.nv,
    keyDevices: () => Promise.resolve({ ok: true, platform: platform === 'win32' ? platform : undefined, devices: [{ id: 'k1', name: 'Keyboard', kind: 'keyboard', readable: true }], disclosure: [] }),
    saveTalkBinding,
  };
  return { source, saveTalkBinding };
}

it('keeps the old Linux talk key label after a save and updates it after rejoin', async () => {
  const fake = new Fake({ ...running(), keyBindings: { pending: [] }, talkKey: { saved: 'F9', session: 'F9' } });
  const { source, saveTalkBinding } = keySetupSource(fake, 'linux');
  saveTalkBinding.mockImplementationOnce(() => {
    fake.set({ ...fake.view, keyBindings: { pending: ['talk'] }, talkKey: { saved: 'F12', session: 'F9' } });
    return Promise.resolve({ ok: true });
  });
  const rejoin = vi.fn<NonNullable<NativeVoice['rejoin']>>(() => {
    const view = { ...running(), generation: 2, keyBindings: { pending: [] }, talkKey: { saved: 'F12', session: 'F12' } };
    fake.set(view);
    return Promise.resolve({ ok: true, view });
  });
  const dock = { ...source, rejoin };
  render(<NativeVoicePanel source={dock} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />);
  expect(screen.getByText(/hold F9 to talk/)).toBeTruthy();
  openTalkKey();
  const picker = await screen.findByRole('combobox', { name: 'Or pick one' });
  fireEvent.change(picker, { target: { value: 'F12' } });
  fireEvent.click(screen.getByRole('button', { name: 'Save' }));
  expect(await screen.findByText('Rejoin voice to use your new talk key')).toBeTruthy();
  await waitFor(() => { expect(screen.queryByRole('region', { name: 'Talk key' })).toBeNull(); });
  expect(screen.getByText(/hold F9 to talk/)).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: 'Rejoin' }));
  expect(rejoin).toHaveBeenCalledWith(1);
  expect(await screen.findByText(/mic on · hold F12 to talk/)).toBeTruthy();
  expect(screen.queryByRole('button', { name: 'Rejoin' })).toBeNull();
});

// The key is the computer's (issue #2767): a page that never saved one, on a
// server added later or after a restart, names it from main's view.
it('names a talk key this page never saved, in the dock and in Voice options', () => {
  const fake = new Fake({ ...running(), talkKey: { saved: 'F12', session: 'Mouse 5' } });
  render(<NativeVoicePanel source={keySetupSource(fake, 'linux').source} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />);
  expect(screen.getByText('mic on · hold Mouse 5 to talk')).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
  expect(screen.getByText('Talk key: F12.')).toBeTruthy();
  // Changed outside the app, and the helper has not been asked yet.
  fake.set({ ...running(), talkKey: { session: 'Mouse 5', state: 'unknown' } });
  expect(screen.getByText('mic on · hold Mouse 5 to talk')).toBeTruthy();
  expect(screen.getByText('Your talk key isn’t known yet.')).toBeTruthy();
  fake.set({ ...running(), talkKey: { state: 'unnamed' } });
  expect(screen.getByText('mic on · hold your talk key to talk')).toBeTruthy();
  expect(screen.getByText('A talk key is set. Its name isn’t known here.')).toBeTruthy();
  expect(screen.getByRole('button', { name: 'Change talk key' })).toBeTruthy();
  fake.set({ ...running(), talkKey: { state: 'refused' } });
  expect(screen.getByText(talkKeyRefused)).toBeTruthy();
  fake.set(running());
  expect(screen.getByText('No talk key chosen.')).toBeTruthy();
  expect(screen.getByRole('button', { name: 'Set talk key' })).toBeTruthy();
});

it('names the saved mute key through a reconnect and clears the notice on leave', () => {
  const fake = new Fake({ ...running(), keyBindings: { pending: ['mute'] } });
  const rejoin = vi.fn<NonNullable<NativeVoice['rejoin']>>();
  render(<NativeVoicePanel source={{ ...fake.nv, rejoin }} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />);
  expect(screen.getByText('Rejoin voice to use your new mute key').getAttribute('role')).toBe('status');
  fake.set({ ...running({ phase: 'reconnecting' }), keyBindings: { pending: ['mute'] } });
  expect(screen.getByRole('button', { name: 'Rejoin' })).toBeTruthy();
  fake.set(idle);
  expect(screen.queryByRole('button', { name: 'Rejoin' })).toBeNull();
  fake.set({ ...running(), generation: 2, keyBindings: { pending: [] } });
  expect(screen.queryByRole('button', { name: 'Rejoin' })).toBeNull();
});

it.each([true, false])('shows no Rejoin notice without a pending binding (save success: %s)', async (ok) => {
  const fake = new Fake({ ...running(), keyBindings: { pending: [] } });
  const { source, saveTalkBinding } = keySetupSource(fake, 'linux');
  saveTalkBinding.mockResolvedValueOnce(ok ? { ok: true } : { ok: false, error: 'failed' });
  render(<NativeVoicePanel source={{ ...source, rejoin: vi.fn() }} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />);
  openTalkKey();
  fireEvent.change(await screen.findByRole('combobox', { name: 'Or pick one' }), { target: { value: 'F12' } });
  fireEvent.click(screen.getByRole('button', { name: 'Save' }));
  await screen.findByText(ok ? /Saved: hold F12/ : /Nothing was saved/);
  expect(screen.queryByRole('button', { name: 'Rejoin' })).toBeNull();
});

it('shows the usual connection error if Rejoin fails', async () => {
  const fake = new Fake({ ...running(), keyBindings: { pending: ['talk'] } });
  const rejoin: NonNullable<NativeVoice['rejoin']> = () => {
    const view = { status: 'ended', channel: 'general', generation: 2, problem: 'connect_failed', retryable: true } as const;
    fake.set(view);
    return Promise.resolve({ ok: true, view });
  };
  render(<NativeVoicePanel source={{ ...fake.nv, rejoin }} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />);
  fireEvent.click(screen.getByRole('button', { name: 'Rejoin' }));
  expect(await screen.findByText('voice ended: could not connect')).toBeTruthy();
  expect(screen.queryByRole('button', { name: 'Rejoin' })).toBeNull();
});

it.each(['linux', 'win32'] as const)('keeps letters in the composer during %s discovery and capture', async (platform) => {
  const fake = new Fake(running());
  const { source } = keySetupSource(fake, platform);
  const devices = await source.keyDevices?.();
  let resolve!: (result: VoiceKeyDevicesResult) => void;
  const listing = new Promise<VoiceKeyDevicesResult>((done) => { resolve = done; });
  const keyDevices = () => listing;
  render(<>
    <input aria-label="Chat message" />
    <NativeVoicePanel source={{ ...source, keyDevices }} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />
  </>);
  openTalkKey();
  expect(screen.getByText('Reading what is available…')).toBeTruthy();
  const chat = screen.getByRole<HTMLInputElement>('textbox', { name: 'Chat message' });
  const clickChat = () => {
    if (fireEvent.mouseDown(chat)) chat.focus();
    fireEvent.mouseUp(chat);
    fireEvent.click(chat);
  };
  const typeLetter = (key: 'a' | 'b') => {
    const target = document.activeElement ?? document.body;
    // jsdom does not insert the character after an uncancelled keydown.
    if (fireEvent.keyDown(target, { key, code: `Key${key.toUpperCase()}` }) && target === chat) {
      fireEvent.input(chat, { target: { value: chat.value + key } });
    }
  };
  clickChat();
  if (devices === undefined) throw new Error('missing device listing');
  await act(async () => {
    resolve(devices);
    await listing;
  });
  const picker = screen.getByRole<HTMLSelectElement>('combobox', { name: 'Or pick one' });
  typeLetter('a');
  expect(document.activeElement).toBe(chat);
  expect(chat.value).toBe('a');
  expect(picker.value).toBe('');

  if (platform === 'win32') {
    activate(screen.getByRole('button', { name: 'Set talk key' }));
    expect(screen.getByRole('button', { name: 'Cancel' })).toBe(document.activeElement);
    clickChat();
  }
  typeLetter('b');
  expect(document.activeElement).toBe(chat);
  expect(chat.value).toBe('ab');
  expect(fireEvent.mouseDown(chat, { button: 3 })).toBe(true);
  expect(picker.value).toBe('');

  // Re-entering the setup lets the pending capture take a binding.
  const capture = platform === 'linux' ? screen.getByText(/Press the key/) : screen.getByRole('button', { name: 'Cancel' });
  capture.focus();
  expect(fireEvent.keyDown(chat, { key: 'c', code: 'KeyC' })).toBe(true);
  expect(fireEvent.keyDown(capture, { key: 'F12', code: 'F12' })).toBe(false);
  expect(picker.value).toBe('F12');
});

it.each(['linux', 'win32'] as const)('keeps focus on an outside input across %s setup transitions', async (platform) => {
  const fake = new Fake(running());
  const { source, saveTalkBinding } = keySetupSource(fake, platform);
  render(<>
    <input aria-label="Chat message" />
    <NativeVoicePanel source={source} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />
  </>);
  const chat = screen.getByRole('textbox', { name: 'Chat message' });
  chat.focus();
  openTalkKey(false);
  expect(document.activeElement).toBe(chat);
  const picker = await screen.findByRole('combobox', { name: 'Or pick one' });
  expect(document.activeElement).toBe(chat);

  if (platform === 'linux') fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
  fireEvent.click(screen.getByRole('button', { name: 'Set talk key' }));
  expect(document.activeElement).toBe(chat);
  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
  expect(document.activeElement).toBe(chat);

  if (platform === 'linux') {
    fireEvent.change(picker, { target: { value: 'F12' } });
    fireEvent.click(screen.getByRole('button', { name: 'Check again' }));
    expect(document.activeElement).toBe(chat);
    await screen.findByRole('combobox', { name: 'Or pick one' });
    expect(document.activeElement).toBe(chat);
  } else {
    // Ending voice also cancels a pending Windows capture.
    activate(screen.getByRole('button', { name: 'Set talk key' }));
    chat.focus();
  }
  fake.set({ ...idle, generation: 2 });
  expect(document.activeElement).toBe(chat);

  saveTalkBinding.mockResolvedValueOnce({ ok: false, error: 'failed' });
  fireEvent.change(screen.getByRole('combobox', { name: 'Or pick one' }), { target: { value: 'F12' } });
  fireEvent.click(screen.getByRole('button', { name: 'Save' }));
  expect(document.activeElement).toBe(chat);
  expect(await screen.findByText(/Nothing was saved/)).toBeTruthy();
  expect(document.activeElement).toBe(chat);

  fireEvent.click(screen.getByRole('button', { name: 'Close' }));
  expect(screen.queryByRole('region', { name: 'Talk key' })).toBeNull();
  expect(document.activeElement).toBe(chat);
});

describe.each(['talk', 'mute'] as const)('%s key setup focus (#2220)', (binding) => {
  function open(fromOptions = true, platform: 'linux' | 'win32' = 'linux') {
    const fake = new Fake(running());
    const { source, saveTalkBinding } = keySetupSource(fake, platform);
    render(<NativeVoicePanel source={source} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />);
    const toggle = screen.getByRole('button', { name: 'Voice options' });
    if (!fromOptions) openTalkKey();
    else {
      activate(toggle);
      activate(screen.getByRole('button', { name: binding === 'talk' ? /^(?:Set|Change) talk key$/ : 'Set up mute key' }));
    }
    const setup = screen.getByRole('region', { name: binding === 'mute' ? 'Mute key' : 'Talk key' });
    return { toggle, setup, saveTalkBinding, fake };
  }

  it('focuses the first control on keyboard open', async () => {
    const { setup } = open();
    expect(document.activeElement).toBe(within(setup).getByRole('button', { name: 'Close' }));
    await within(setup).findByRole('combobox');
    expect(setup.contains(document.activeElement)).toBe(true);
  });

  it('restores the toggle after saving', async () => {
    const { setup, toggle, saveTalkBinding } = open();
    let resolve!: (result: VoiceTalkBindingResult) => void;
    saveTalkBinding.mockReturnValueOnce(new Promise((done) => { resolve = done; }));
    const picker = await within(setup).findByRole('combobox');
    fireEvent.change(picker, { target: { value: 'F13' } });
    const save = within(setup).getByRole<HTMLButtonElement>('button', { name: 'Save' });
    activate(save);
    expect(save.disabled).toBe(false);
    expect(document.activeElement).toBe(save);
    expect(within(setup).getByText('Saving…').getAttribute('role')).toBe('status');
    resolve({ ok: true });
    await waitFor(() => { expect(document.activeElement).toBe(toggle); });
    expect(saveTalkBinding).toHaveBeenCalledTimes(1);
    expect(setup.isConnected).toBe(false);
    expect(screen.getByText(/Saved: .*F13/)).toBeTruthy();
  });

  it.each(['linux', 'win32'] as const)('preserves chat focus when a pending %s save succeeds', async (platform) => {
    const { saveTalkBinding } = open(true, platform);
    render(<input aria-label="Chat message" />);
    let resolve!: (result: VoiceTalkBindingResult) => void;
    saveTalkBinding.mockReturnValueOnce(new Promise((done) => { resolve = done; }));
    const picker = await screen.findByRole('combobox', { name: 'Or pick one' });
    const setup = screen.getByRole('region', { name: binding === 'talk' ? 'Talk key' : 'Mute key' });
    fireEvent.change(picker, { target: { value: 'F12' } });
    activate(within(setup).getByRole('button', { name: 'Save' }));
    expect(within(setup).getByText('Saving…')).toBeTruthy();

    const chat = screen.getByRole('textbox', { name: 'Chat message' });
    chat.focus();
    fireEvent.change(chat, { target: { value: 'hello' } });
    resolve({ ok: true });
    expect(await screen.findByText(/Saved: .*F12/)).toBeTruthy();
    expect(setup.isConnected).toBe(false);
    expect(document.activeElement).toBe(chat);
  });

  it.each(['linux', 'win32'] as const)('keeps %s setup focused and open until a rejected save settles', async (platform) => {
    const { saveTalkBinding, fake } = open(true, platform);
    let reject!: (reason: Error) => void;
    saveTalkBinding.mockReturnValueOnce(new Promise((_done, fail) => { reject = fail; }));
    const picker = await screen.findByRole<HTMLSelectElement>('combobox', { name: 'Or pick one' });
    fireEvent.change(picker, { target: { value: 'F12' } });
    const setup = screen.getByRole('region', { name: binding === 'talk' ? 'Talk key' : 'Mute key' });
    const save = within(setup).getByRole<HTMLButtonElement>('button', { name: 'Save' });
    const close = within(setup).getByRole('button', { name: 'Close' });
    activate(save);
    expect(document.activeElement).toBe(save);
    expect(save.disabled).toBe(false);
    expect(save.getAttribute('aria-disabled')).toBe('true');
    activate(save);
    expect(saveTalkBinding).toHaveBeenCalledOnce();
    expect(close.getAttribute('aria-disabled')).toBe('true');
    const saving = within(setup).getByText('Saving…');
    expect(close.getAttribute('aria-describedby')).toBe(saving.id);
    activate(close);
    expect(setup.isConnected).toBe(true);
    expect(document.activeElement).toBe(close);
    fireEvent.keyDown(close, { key: 'Escape', code: 'Escape' });
    expect(setup.isConnected).toBe(true);
    expect(document.activeElement).toBe(close);

    if (platform === 'win32') fake.set({ ...idle, generation: 2 });
    reject(new Error('write rejected'));
    const error = await within(setup).findByText(/Nothing was saved|The key was not saved/);
    expect(error.getAttribute('role')).toBe('status');
    expect(document.activeElement).toBe(save);
    expect(picker.value).toBe('F12');
    expect(save.getAttribute('aria-disabled')).not.toBe('true');
    expect(close.getAttribute('aria-disabled')).not.toBe('true');
    if (binding === 'talk') fireEvent.keyDown(save, { key: 'Escape', code: 'Escape' });
    else activate(close);
    expect(setup.isConnected).toBe(false);
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Voice options' }));
  });

  it('focuses setup again when the same binding is opened', async () => {
    const { setup, toggle } = open();
    const picker = await within(setup).findByRole<HTMLSelectElement>('combobox');
    fireEvent.change(picker, { target: { value: 'F13' } });
    activate(toggle);
    const options = document.querySelector('#voice-options');
    if (options === null) throw new Error('no Voice options');
    activate(within(options as HTMLElement).getByRole('button', { name: binding === 'talk' ? /^(?:Set|Change) talk key$/ : 'Set up mute key' }));
    expect(document.activeElement).toBe(within(setup).getByRole('button', { name: `Set ${binding} key` }));
    expect(picker.value).toBe('F13');
  });

  it.each(['Close after Tab', 'Escape'])('restores the toggle after %s', async (action) => {
    const { setup, toggle, saveTalkBinding } = open();
    const close = within(setup).getByRole('button', { name: 'Close' });
    await within(setup).findByRole('combobox');
    close.focus();
    if (action === 'Escape') fireEvent.keyDown(close, { key: 'Escape' });
    else {
      fireEvent.keyDown(close, { key: 'Tab', code: 'Tab' });
      activate(close);
    }
    expect(document.activeElement).toBe(toggle);
    expect(setup.isConnected).toBe(false);
    expect(saveTalkBinding).not.toHaveBeenCalled();
  });

  it.each(['Enter', 'Space'] as const)('%s activates focused Close during capture without binding a key', async (key) => {
    const { setup, toggle, saveTalkBinding } = open();
    const picker = await within(setup).findByRole<HTMLSelectElement>('combobox');
    expect(within(setup).getByRole('button', { name: 'Cancel' })).toBeTruthy();
    const close = within(setup).getByRole('button', { name: 'Close' });
    activate(close, key);
    expect(setup.isConnected).toBe(false);
    expect(document.activeElement).toBe(toggle);
    expect(picker.value).toBe('');
    expect(saveTalkBinding).not.toHaveBeenCalled();
  });

  it('ignores Escape in chat and preserves its focus when setup closes', async () => {
    const { setup } = open();
    render(<input aria-label="Chat message" />);
    await within(setup).findByText(/Press the key/);
    const chat = screen.getByRole('textbox', { name: 'Chat message' });
    chat.focus();
    expect(fireEvent.keyDown(chat, { key: 'Escape', code: 'Escape' })).toBe(true);
    expect(setup.isConnected).toBe(true);
    fireEvent.click(within(setup).getByRole('button', { name: 'Close' }));
    expect(setup.isConnected).toBe(false);
    expect(document.activeElement).toBe(chat);
  });

  if (binding === 'talk') {
    it('restores Voice options after closing Talk key setup opened from its section', () => {
      const { setup } = open(false);
      activate(within(setup).getByRole('button', { name: 'Close' }));
      expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Voice options' }));
    });
  }
});

it.each(['linux', 'win32'] as const)('keeps a successful %s save when the voice panel unmounts', async (platform) => {
  const fake = new Fake({ ...running(), talkKey: { saved: 'Left Ctrl', session: 'Left Ctrl' } });
  const { source, saveTalkBinding } = keySetupSource(fake, platform);
  let resolve!: (result: VoiceTalkBindingResult) => void;
  const pending = new Promise<VoiceTalkBindingResult>((done) => { resolve = done; });
  saveTalkBinding.mockReturnValueOnce(pending);
  function Dock({ open }: { readonly open: boolean }) {
    return <>
      <button type="button">Chat</button>
      {open && <NativeVoicePanel source={source} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />}
    </>;
  }
  const ui = render(<Dock open />);
  openTalkKey();
  fireEvent.change(await screen.findByRole('combobox'), { target: { value: 'F12' } });
  activate(screen.getByRole('button', { name: 'Save' }));
  const chat = screen.getByRole('button', { name: 'Chat' });
  chat.focus();
  ui.rerender(<Dock open={false} />);
  await act(async () => {
    resolve({ ok: true });
    await pending;
  });
  expect(document.activeElement).toBe(chat);
  fake.set({ ...running(), generation: 2, talkKey: { saved: 'F12', session: 'F12' } });
  ui.rerender(<Dock open />);
  expect(screen.getByText('mic on · hold F12 to talk')).toBeTruthy();
});

it('keeps the Talk key section in open mode and shows a lost key after switching', async () => {
  const lost = { ptt: 'lost', pttProblem: 'read_failed' } as const;
  const f = new Fake(running({ ...lost, talkMode: 'open' }));
  const source: NativeVoice = { ...f.nv, keyDevices: () => Promise.resolve({ ok: true, platform: 'win32', devices: [], disclosure: [] }) };
  render(<NativeVoicePanel source={source} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />);
  expect(screen.queryByRole('button', { name: 'Talk key' })).toBeNull();
  fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
  expect(screen.getByText('Open microphone needs no talk key.')).toBeTruthy();
  f.set(running({ ...lost, talkMode: 'push_to_talk', blocked: ['key_device_lost'] }));
  expect(await screen.findByRole('button', { name: talkKeyUnreadable.label })).toBeTruthy();
  expect(screen.getAllByText(talkKeyUnreadable.text).length).toBeGreaterThan(0);
});

// Push-to-talk that cannot work is never silent (issue #2632).
describe('the talk key line', () => {
  const linuxSource = (f: Fake): NativeVoice => ({ ...f.nv, keyDevices: () => Promise.resolve({ ok: true, devices: [], disclosure: [] }) });
  const panel = (source: NativeVoice) => <NativeVoicePanel source={source} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />;
  const bar = () => {
    const element = document.querySelector('.voice-bar');
    if (element === null) throw new Error('no voice bar');
    return within(element as HTMLElement);
  };

  it('says push-to-talk is not set up on join, with a Set talk key button in Voice options', async () => {
    const f = new Fake(running({ ptt: 'not_configured', talkMode: 'push_to_talk' }));
    render(panel(linuxSource(f)));
    expect(bar().getByText(talkKeyNotSetUp.text, { exact: false })).toBeTruthy();
    expect(bar().queryByRole('button', { name: 'Talk key' })).toBeNull();
    fireEvent.click(bar().getByRole('button', { name: 'Talk key options' }));
    fireEvent.click(screen.getByRole('button', { name: talkKeyNotSetUp.label }));
    expect(await screen.findByRole('heading', { name: 'Talk key' })).toBeTruthy();
    // The setup is the fix: the line steps aside while it is open.
    expect(bar().queryByText(talkKeyNotSetUp.text)).toBeNull();
  });

  it('opens the Voice view and Voice options from a warning outside that view', async () => {
    const f = new Fake(running({ ptt: 'not_configured', talkMode: 'push_to_talk' }));
    function Dock() {
      const [chat, setChat] = useState(true);
      return (
        <VoiceStrip.Provider value={chat ? () => { setChat(false); } : null}>
          {panel(linuxSource(f))}
        </VoiceStrip.Provider>
      );
    }
    render(<Dock />);
    fireEvent.click(bar().getByRole('button', { name: 'Talk key options' }));
    expect(screen.getByRole('button', { name: 'Voice options' }).getAttribute('aria-expanded')).toBe('true');
    expect(await screen.findByRole('button', { name: talkKeyNotSetUp.label })).toBeTruthy();
  });

  // #3192: the link takes the person to the section, not just the panel.
  it('Talk key options scrolls to the Talk key section and focuses its heading', async () => {
    const scroll = vi.fn();
    Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', { configurable: true, value: scroll });
    try {
      const f = new Fake(running({ ptt: 'not_configured', talkMode: 'push_to_talk' }));
      render(panel(linuxSource(f)));
      fireEvent.click(bar().getByRole('button', { name: 'Talk key options' }));
      const heading = await screen.findByRole('heading', { name: 'Talk key' });
      await waitFor(() => { expect(document.activeElement).toBe(heading); });
      expect(document.getElementById('voice-talk-key-options')?.contains(document.activeElement)).toBe(true);
      expect(scroll).toHaveBeenCalledWith({ block: 'nearest', behavior: 'auto' });
      expect(scroll.mock.contexts.at(-1)).toBe(heading);
    } finally {
      Reflect.deleteProperty(HTMLElement.prototype, 'scrollIntoView');
    }
  });

  it('opening Voice options with its own button does not jump to the Talk key section', async () => {
    const f = new Fake(running({ ptt: 'ready', talkMode: 'push_to_talk' }));
    render(panel(linuxSource(f)));
    fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
    const heading = await screen.findByRole('heading', { name: 'Talk key' });
    expect(document.activeElement).not.toBe(heading);
  });

  it('is said while muted too, when the status line says muted', () => {
    const f = new Fake(running({ ptt: 'not_configured', talkMode: 'push_to_talk', muted: true }));
    render(panel(linuxSource(f)));
    expect(screen.getByText('muted')).toBeTruthy();
    expect(bar().getByText(talkKeyNotSetUp.text, { exact: false })).toBeTruthy();
  });

  it('follows the helper live: unreadable links to Fix, ready takes the bar line away', async () => {
    const f = new Fake(running({ ptt: 'ready', talkMode: 'push_to_talk' }));
    render(panel(linuxSource(f)));
    expect(bar().queryByRole('button', { name: talkKeyUnreadable.label })).toBeNull();
    expect(bar().queryByRole('button', { name: 'Talk key' })).toBeNull();
    f.set(running({ ptt: 'unavailable', pttProblem: 'cannot_open', talkMode: 'push_to_talk' }));
    expect(await bar().findByText(talkKeyUnreadable.text, { exact: false })).toBeTruthy();
    fireEvent.click(bar().getByRole('button', { name: 'Talk key options' }));
    expect(screen.getByRole('button', { name: talkKeyUnreadable.label })).toBeTruthy();
    f.set(running({ ptt: 'ready', talkMode: 'push_to_talk' }));
    await waitFor(() => { expect(bar().queryByText(talkKeyUnreadable.text)).toBeNull(); });
    expect(screen.getByRole('button', { name: 'Set talk key' })).toBeTruthy();
  });

  it('the line is a live region already in the page before the first warning, and the button says what it fixes', async () => {
    const f = new Fake(running({ ptt: 'ready', talkMode: 'push_to_talk' }));
    render(panel(linuxSource(f)));
    const region = document.querySelector('.talk-key-status');
    expect(region?.getAttribute('role')).toBe('status');
    expect(region?.textContent).toBe('');
    f.set(running({ ptt: 'unavailable', pttProblem: 'cannot_open', talkMode: 'push_to_talk' }));
    await waitFor(() => { expect(document.querySelector('.talk-key-status')).toBe(region); });
    expect(region?.textContent).toContain(talkKeyUnreadable.text);
    fireEvent.click(bar().getByRole('button', { name: 'Talk key options' }));
    const fix = screen.getByRole('button', { name: 'Fix push-to-talk key access' });
    expect(fix.textContent).toBe('Fix');
  });

  // Review of #3188: an idle note has no link, since Voice options may not be
  // offered then. The state line is plain text, not a focus stop, so a press
  // on it closes Voice options and gives focus back to the toggle (#2195).
  it('says an idle note on the bar line with no link', async () => {
    render(panel(linuxSource(new Fake(idle))));
    await frame({ ...presence(), configured: false });
    const line = document.querySelector('.voice-bar > .voice-warning');
    expect(line?.textContent).toBe('Voice is not set up on this server');
    expect(within(line as HTMLElement).queryByRole('button')).toBeNull();
  });

  it('does not make the state line a focus stop in voice', () => {
    render(panel(linuxSource(new Fake(running({ ptt: 'ready', talkMode: 'push_to_talk' })))));
    expect(document.querySelector('.voice-state')?.hasAttribute('tabindex')).toBe(false);
  });

  it('is not said in open mic, before the helper has said, or out of voice', () => {
    const f = new Fake(running({ ptt: 'not_configured', talkMode: 'open' }));
    render(panel(linuxSource(f)));
    expect(screen.queryByText(talkKeyNotSetUp.text)).toBeNull();
    f.set(running({ ptt: 'unknown', talkMode: 'push_to_talk' }));
    expect(screen.queryByText(talkKeyNotSetUp.text)).toBeNull();
    expect(screen.queryByText(talkKeyUnreadable.text)).toBeNull();
    cleanup();
    render(panel(linuxSource(new Fake(idle))));
    expect(screen.queryByText(talkKeyNotSetUp.text)).toBeNull();
  });
});

it('keeps the active Windows binding label until a new helper generation, even when browsing text', async () => {
  const f = new Fake({ ...running(), talkKey: { saved: 'Left Ctrl', session: 'Left Ctrl' } });
  const source: NativeVoice = { ...f.nv,
    keyDevices: () => Promise.resolve({ ok: true, platform: 'win32', devices: [], disclosure: [] }),
    saveTalkBinding: () => {
      f.set({ ...f.view, talkKey: { saved: 'Mouse 5', session: 'Left Ctrl' } });
      return Promise.resolve({ ok: true });
    },
  };
  const panel = (channel = 'general') => <NativeVoicePanel source={source} signedIn channel={channel} viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />;
  const ui = render(panel());
  openTalkKey(false);
  await screen.findByText('none chosen');
  fireEvent.change(screen.getByRole('combobox', { name: 'Or pick one' }), { target: { value: 'Mouse5' } });
  fireEvent.click(screen.getByRole('button', { name: 'Save' }));
  expect(await screen.findByText(/Mouse 5/, { selector: '.hint[role=status]' })).toBeTruthy();
  ui.rerender(panel('another-text-channel'));
  expect(screen.getByText('mic on · hold Left Ctrl to talk')).toBeTruthy();
  f.set({ ...running(), generation: 2, talkKey: { saved: 'Mouse 5', session: 'Mouse 5' } });
  expect(await screen.findByText('mic on · hold Mouse 5 to talk')).toBeTruthy();
  expect(f.calls).toEqual([]);
});

it('opens the shared Windows capture from Voice options to save a mute key', async () => {
  const f = new Fake(running());
  const saveTalkBinding = vi.fn(() => Promise.resolve({ ok: true } as const));
  const source: NativeVoice = { ...f.nv,
    keyDevices: () => Promise.resolve({ ok: true, platform: 'win32', devices: [], disclosure: [] }),
    saveTalkBinding,
  };
  render(<NativeVoicePanel source={source} signedIn channel="general" viewer={1} people={people} voiceAllowed channels={channels} onUnauthorized={() => undefined} onOpen={() => undefined} />);
  fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
  const opener = screen.getByRole('button', { name: 'Set up mute key' });
  opener.focus();
  fireEvent.click(opener, { detail: 1 });
  const capture = await screen.findByRole('button', { name: 'Set mute key' });
  expect(document.activeElement).toBe(capture);
  fireEvent.click(capture);
  fireEvent.mouseDown(window, { button: 4 });
  fireEvent.click(screen.getByRole('button', { name: 'Save' }));
  await waitFor(() => {
    expect(saveTalkBinding).toHaveBeenCalledWith({ windowsCode: 'Mouse5', generation: f.nv.snapshot().generation, binding: 'mute' });
  });
  expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Voice options' }));
});
