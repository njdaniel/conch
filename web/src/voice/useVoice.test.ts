// The hook: its talk key, and the presence of the channel on screen (issue
// #585), from one socket whether or not the page is in voice, with an honest
// state when it cannot be read. The presence socket and read are fakes the
// test drives, on a fake clock. No SDK, no network.
import { act, cleanup, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { ApiResult, VoicePresenceStateAnswer } from '../api';
import type { ChannelV0 } from '../schema/channel';
import { voicePresenceV3Schema, type VoicePresenceStateV1, type VoicePresenceV2, type VoicePresenceV3 } from '../schema/voice';
import type { VoicePreferencesV1 } from '../schema/generated';
import { firstDelay, type FeedSocket, type SocketEvents } from '../state/feed';

// One presence socket the page asked for: its channel, the events it was
// given and whether the page has closed it.
interface Opened {
  readonly channel: string;
  readonly events: SocketEvents;
  closed: boolean;
}

const fake = vi.hoisted(() => ({
  opened: [] as Opened[],
  reads: [] as string[],
  // While true the ticket gets no answer, as with conchd stopped.
  down: false,
  // What a presence read answers; never, unless a test says.
  read: (): Promise<ApiResult<VoicePresenceV2>> => new Promise(() => undefined),
  // Issue #965: a session and a room for a test that talks, and what each
  // transmit report answers; by default no session, and reports answered.
  session: (): Promise<unknown> => new Promise(() => undefined),
  report: (): Promise<string> => Promise.resolve('ok'),
  reportPresence: vi.fn<(channel: string, state: VoicePresenceStateV1) => Promise<VoicePresenceStateAnswer>>(),
  room: (): unknown => ({}),
  // Issue #1244: the microphone mode kept in the browser, and what was kept.
  mode: null as 'ptt' | 'open' | null,
  kept: [] as string[],
  // Issue #3575: the saved volumes the server answers, and what was written.
  volumes: (): ApiResult<VoicePreferencesV1> => ({ ok: true, value: { volumes: [] } }),
  volumeReads: 0,
  volumeWrites: [] as VoicePreferencesV1[],
}));

vi.mock('../api', () => ({
  readVoicePreferences: () => {
    fake.volumeReads++;
    return Promise.resolve(fake.volumes());
  },
  writeVoicePreferences: (preferences: VoicePreferencesV1) => {
    fake.volumeWrites.push(preferences);
    return Promise.resolve({ ok: true, value: preferences });
  },
  createVoiceSession: () => fake.session(),
  voiceJoinStanding: () => Promise.resolve('unknown'),
  reportVoiceTransmit: () => fake.report(),
  reportVoicePresenceState: fake.reportPresence,
  getVoicePresence: (channel: string) => {
    fake.reads.push(channel);
    return fake.read();
  },
  openVoiceSocket: (channel: string, events: SocketEvents): Promise<ApiResult<FeedSocket>> => {
    const o: Opened = { channel, events, closed: fake.down };
    fake.opened.push(o);
    if (fake.down) return Promise.resolve({ ok: false, failure: 'network' });
    return Promise.resolve({
      ok: true,
      value: {
        close: () => {
          o.closed = true;
        },
      },
    });
  },
  claimVoiceShare: () => new Promise(() => undefined),
  stopVoiceShare: () => new Promise(() => undefined),
  claimVoiceCamera: () => new Promise(() => undefined),
  stopVoiceCamera: () => new Promise(() => undefined),
  createVoiceViewer: () => new Promise(() => undefined),
  removeVoiceViewer: () => new Promise(() => undefined),
  readVoiceMode: () => fake.mode,
  writeVoiceMode: (mode: 'ptt' | 'open') => {
    fake.mode = mode;
    fake.kept.push(mode);
  },
  readShareQuality: () => ({ resolution: 'source', frameRate: 60 }),
  writeShareQuality: () => undefined,
}));
vi.mock('./sdk', () => ({ newLiveKitRoom: () => fake.room(), canChooseOutput: () => true }));

import { defaultTalkKey } from './keys';
import { useVoice } from './useVoice';
import type { VolumesKept } from './volumes';

const presence = (people: number[]): VoicePresenceV2 => ({
  schema: 'conch.voice_presence.v2',
  channel_id: 1,
  configured: true,
  available: true,
  rooms: [{ participants: people.map((principal_id) => ({ principal_id, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z' })) }],
});

interface Props {
  readonly signedIn?: boolean;
  readonly channel: string | null;
  readonly voiceAllowed: boolean;
  readonly reachable: boolean;
  readonly channels?: readonly ChannelV0[];
  readonly viewer?: number | null;
  readonly volumesKept?: VolumesKept;
}

function hook(initial: Partial<Props> = {}) {
  const unauthorized = vi.fn();
  const props: Props = { channel: 'c', voiceAllowed: true, reachable: true, ...initial };
  const view = renderHook((p: Props) => useVoice({ signedIn: true, onUnauthorized: unauthorized, ...p }), { initialProps: props });
  return { ...view, unauthorized };
}

// Lets the ticket and read promises settle.
async function flush(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 10; i++) await Promise.resolve();
  });
}

// pass moves the clock on a little at a time, letting what each timer starts
// settle before the next is due.
async function pass(ms: number): Promise<void> {
  for (let t = 0; t < ms; t += 250) {
    await act(async () => {
      vi.advanceTimersByTime(Math.min(250, ms - t));
      for (let i = 0; i < 10; i++) await Promise.resolve();
    });
  }
}

function last(): Opened {
  const o = fake.opened[fake.opened.length - 1];
  if (o === undefined) throw new Error('no presence socket was opened');
  return o;
}

// open opens the newest socket and sends it a snapshot.
function open(people: number[]): void {
  const o = last();
  act(() => {
    o.events.onOpen();
    o.events.onFrame(JSON.stringify(presence(people)));
  });
}

function drop(code: number, reason?: string): void {
  const o = last();
  act(() => {
    o.events.onClose(code, reason);
  });
}

const live = () => fake.opened.filter((o) => !o.closed);

beforeEach(() => {
  vi.useFakeTimers();
  fake.opened = [];
  fake.reads = [];
  fake.down = false;
  fake.read = () => new Promise(() => undefined);
  fake.mode = null;
  fake.kept = [];
  fake.volumes = () => ({ ok: true, value: { volumes: [] } });
  fake.volumeReads = 0;
  fake.volumeWrites = [];
  fake.reportPresence.mockReset().mockResolvedValue('done');
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

// A room that records the track's mutes and answers everything else with
// nothing.
function talkingRoom(sending: boolean[], sid = 'PA_first', level: () => number = () => 0): unknown {
  const methods: Record<string, unknown> = {
    participantSid: () => sid,
    setSending: (on: boolean) => {
      sending.push(on);
      return Promise.resolve();
    },
    level,
    microphoneInUse: () => null,
    microphoneProcessing: () => null,
  };
  return new Proxy(methods, {
    get: (target, name: string) => target[name] ?? (() => Promise.resolve(undefined)),
  });
}

// joinInVoice joins the channel with a room that records the track's mutes,
// in Hold to talk with no release delay.
async function joinInVoice(sending: boolean[]) {
  fake.session = () =>
    Promise.resolve({ ok: true, value: { livekit_url: 'wss://lk.example', identity: 'p7', rooms: [{ room: 'r', token: 't', can_publish: true, expires_at: '2026-10-16T00:00:15.000Z' }] } });
  fake.room = () => talkingRoom(sending, 'PA_first');
  fake.mode = 'ptt';
  const view = hook({ channel: 'c' });
  act(() => {
    view.result.current.join();
  });
  await flush();
  expect(view.result.current.state.phase).toBe('connected');
  act(() => {
    view.result.current.client.setReleaseDelay(0);
  });
  return view;
}

describe('publishing mute and deafen', () => {
  afterEach(() => {
    fake.session = () => new Promise(() => undefined);
    fake.room = () => ({});
  });

  it('rebases the latest presence update once and ignores a conflict on an obsolete update', async () => {
    let conflict: (result: VoicePresenceStateAnswer) => void = () => { throw new Error('the initial request was never sent'); };
    fake.reportPresence.mockImplementationOnce(() => new Promise((resolve) => { conflict = resolve; }));
    const view = await joinInVoice([]);
    fake.reportPresence.mockResolvedValueOnce({ currentRevision: 12 }).mockResolvedValueOnce({ currentRevision: 13 });
    act(() => { view.result.current.client.setMuted(true); });
    await flush();
    expect(fake.reportPresence).toHaveBeenCalledTimes(1);
    conflict({ currentRevision: 20 });
    await flush();
    expect(fake.reportPresence.mock.calls).toEqual([
      ['c', { participant_sid: 'PA_first', revision: 1 }],
      ['c', { participant_sid: 'PA_first', revision: 2, muted: true }],
      ['c', { participant_sid: 'PA_first', revision: 13, muted: true }],
    ]);
  });

  it('waits for an in-flight update and then publishes only the latest controls', async () => {
    const sending: boolean[] = [];
    const view = await joinInVoice(sending);
    const client = view.result.current.client;
    const joined = { participant_sid: 'PA_first' };
    expect(fake.reportPresence).toHaveBeenLastCalledWith('c', { ...joined, revision: 1 });
    open([7]);
    await flush();
    expect(fake.reportPresence).toHaveBeenCalledTimes(1);

    act(() => { client.press(); });
    await flush();
    expect(view.result.current.state.transmitting).toBe(true);
    const replies: ((outcome: 'done') => void)[] = [];
    fake.reportPresence.mockImplementationOnce(() => new Promise((resolve) => { replies.push(resolve); }));
    act(() => { client.setMuted(true); });
    expect(view.result.current.state.transmitting).toBe(false);
    await flush();
    expect(fake.reportPresence).toHaveBeenLastCalledWith('c', { ...joined, revision: 2, muted: true });

    act(() => { client.setMuted(false); });
    await flush();
    act(() => { client.setDeafened(true); });
    await flush();
    expect(fake.reportPresence).toHaveBeenCalledTimes(2);
    for (const reply of replies) reply('done');
    await flush();
    expect(fake.reportPresence).toHaveBeenCalledTimes(3);
    expect(fake.reportPresence).toHaveBeenLastCalledWith('c', { ...joined, revision: 4, deafened: true });
  });

  it('drops a queued presence PUT as soon as leave starts', async () => {
    let finish: (result: VoicePresenceStateAnswer) => void = () => { throw new Error('the initial request was never sent'); };
    fake.reportPresence.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    const { result } = await joinInVoice([]);
    act(() => { result.current.client.setMuted(true); });
    expect(fake.reportPresence).toHaveBeenCalledTimes(1);

    // Resolve the in-flight PUT during leave's drain, before React cleans up
    // the effect that queued the mute update.
    await act(async () => {
      result.current.leave();
      expect(result.current.client.snapshot().phase).toBe('connected');
      finish('done');
      await Promise.resolve();
      expect(fake.reportPresence).toHaveBeenCalledTimes(1);
    });
    expect(result.current.state.phase).toBe('idle');
    expect(fake.reportPresence).toHaveBeenCalledTimes(1);
  });

  it('does not publish a mute and deafen reset during leave', async () => {
    const { result } = await joinInVoice([]);
    const { client } = result.current;
    act(() => {
      client.setMuted(true);
      client.setDeafened(true);
    });
    await flush();
    expect(fake.reportPresence).toHaveBeenLastCalledWith('c', {
      participant_sid: 'PA_first', revision: 2, muted: true, deafened: true,
    });

    act(() => {
      result.current.leave();
      client.setMuted(false);
      client.setDeafened(false);
    });
    expect(result.current.state).toMatchObject({ phase: 'connected', muted: false, deafened: false });
    await flush();
    expect(fake.reportPresence).toHaveBeenCalledTimes(2);
  });

  it('pauses presence retries on pagehide and resumes if the page returns to a live room', async () => {
    fake.reportPresence.mockResolvedValueOnce('retry');
    await joinInVoice([]);
    act(() => { window.dispatchEvent(new Event('pagehide')); });
    await pass(500);
    expect(fake.reportPresence).toHaveBeenCalledTimes(1);
    act(() => { window.dispatchEvent(new Event('pageshow')); });
    await flush();
    expect(fake.reportPresence).toHaveBeenLastCalledWith('c', { participant_sid: 'PA_first', revision: 2 });
  });
});

describe('the talk key', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
  });

  const fireMouse = (type: string, button: number): boolean => {
    let allowed = true;
    act(() => {
      allowed = window.dispatchEvent(new MouseEvent(type, { button, cancelable: true }));
    });
    return allowed;
  };

  it('is let go when it changes while held', () => {
    const { result } = hook({ channel: null });
    const client = result.current.client;
    const press = vi.spyOn(client, 'press');
    const release = vi.spyOn(client, 'release');
    act(() => {
      window.dispatchEvent(new KeyboardEvent('keydown', { code: defaultTalkKey }));
    });
    expect(press).toHaveBeenCalledTimes(1);
    expect(release).not.toHaveBeenCalled();
    act(() => {
      result.current.setTalkKey('KeyV');
    });
    expect(release).toHaveBeenCalled();
    // The old key's keyup is no longer the talk key's; the new key works.
    release.mockClear();
    act(() => {
      window.dispatchEvent(new KeyboardEvent('keydown', { code: 'KeyV' }));
      window.dispatchEvent(new KeyboardEvent('keyup', { code: 'KeyV' }));
    });
    expect(press).toHaveBeenCalledTimes(2);
    expect(release).toHaveBeenCalledTimes(1);
  });

  it.each([
    [3, 'Mouse4'],
    [4, 'Mouse5'],
  ])('presses and releases on mouse button %d', async (button, key) => {
    const sending: boolean[] = [];
    const { result } = await joinInVoice(sending);
    act(() => {
      result.current.setTalkKey(key);
    });
    expect(fireMouse('mousedown', button)).toBe(false);
    await flush();
    expect(sending).toEqual([true]);
    expect(fireMouse('mouseup', button)).toBe(false);
    await pass(1000);
    expect(sending).toEqual([true, false]);
  });

  it('lets go of a held mouse key on blur', async () => {
    const sending: boolean[] = [];
    const { result } = await joinInVoice(sending);
    act(() => {
      result.current.setTalkKey('Mouse4');
    });
    fireMouse('mousedown', 3);
    await flush();
    expect(sending).toEqual([true]);
    act(() => {
      window.dispatchEvent(new Event('blur'));
    });
    await flush();
    expect(sending).toEqual([true, false]);
    expect(result.current.state.transmitting).toBe(false);
  });

  it('ignores every mouse button but the chosen one', async () => {
    const sending: boolean[] = [];
    const { result } = await joinInVoice(sending);
    act(() => {
      result.current.setTalkKey('Mouse5');
    });
    for (const button of [0, 1, 2, 3]) {
      expect(fireMouse('mousedown', button)).toBe(true);
      expect(fireMouse('mouseup', button)).toBe(true);
    }
    await flush();
    expect(sending).toEqual([]);
  });

  it('prevents navigation only for the chosen mouse button, and only in voice', async () => {
    const { result } = await joinInVoice([]);
    act(() => {
      result.current.setTalkKey('Mouse4');
    });
    for (const type of ['mousedown', 'mouseup', 'auxclick']) {
      expect(fireMouse(type, 3)).toBe(false);
      expect(fireMouse(type, 4)).toBe(true);
    }
  });

  it('leaves navigation alone when the person is signed in but not in voice', () => {
    const { result } = hook({ channel: null });
    act(() => {
      result.current.setTalkKey('Mouse4');
    });
    const press = vi.spyOn(result.current.client, 'press');
    for (const type of ['mousedown', 'mouseup', 'auxclick']) expect(fireMouse(type, 3)).toBe(true);
    expect(press).not.toHaveBeenCalled();
  });

  describe('while the button is held', () => {
    afterEach(() => {
      fake.session = () => new Promise(() => undefined);
      fake.room = () => ({});
      fake.mode = null;
    });
    const keyEvent = (type: string, code: string) => {
      act(() => {
        window.dispatchEvent(new KeyboardEvent(type, { code }));
      });
    };

    it('a change to a keyboard key stops it, a stale mouse event cannot restart it, and the new key works', async () => {
      const sending: boolean[] = [];
      const { result } = await joinInVoice(sending);
      act(() => {
        result.current.setTalkKey('Mouse4');
      });
      fireMouse('mousedown', 3);
      await flush();
      expect(sending).toEqual([true]);
      act(() => {
        result.current.setTalkKey('KeyV');
      });
      await pass(1000);
      expect(sending).toEqual([true, false]);
      expect(result.current.state.transmitting).toBe(false);
      expect(fireMouse('mouseup', 3)).toBe(true);
      expect(fireMouse('mousedown', 3)).toBe(true);
      await flush();
      expect(sending).toEqual([true, false]);
      keyEvent('keydown', 'KeyV');
      await flush();
      expect(sending).toEqual([true, false, true]);
      keyEvent('keyup', 'KeyV');
      await pass(1000);
      expect(sending).toEqual([true, false, true, false]);
    });

    it('a change from a keyboard key to a mouse key stops it, a stale key event cannot restart it, and the mouse key works', async () => {
      const sending: boolean[] = [];
      const { result } = await joinInVoice(sending);
      act(() => {
        result.current.setTalkKey('KeyV');
      });
      keyEvent('keydown', 'KeyV');
      await flush();
      expect(sending).toEqual([true]);
      act(() => {
        result.current.setTalkKey('Mouse4');
      });
      await pass(1000);
      expect(sending).toEqual([true, false]);
      expect(result.current.state.transmitting).toBe(false);
      keyEvent('keyup', 'KeyV');
      keyEvent('keydown', 'KeyV');
      await flush();
      expect(sending).toEqual([true, false]);
      expect(fireMouse('mousedown', 3)).toBe(false);
      await flush();
      expect(sending).toEqual([true, false, true]);
      expect(fireMouse('mouseup', 3)).toBe(false);
      await pass(1000);
      expect(sending).toEqual([true, false, true, false]);
    });

    it('signing out stops it, a stale mouse event cannot restart it, and the key works after signing in again', async () => {
      const sending: boolean[] = [];
      const view = await joinInVoice(sending);
      act(() => {
        view.result.current.setTalkKey('Mouse4');
      });
      fireMouse('mousedown', 3);
      await flush();
      expect(sending).toEqual([true]);
      view.rerender({ channel: 'c', voiceAllowed: true, reachable: true, signedIn: false });
      await flush();
      expect(sending).toEqual([true, false]);
      expect(view.result.current.state.transmitting).toBe(false);
      expect(fireMouse('mouseup', 3)).toBe(true);
      expect(fireMouse('mousedown', 3)).toBe(true);
      await flush();
      expect(sending).toEqual([true, false]);
      view.rerender({ channel: 'c', voiceAllowed: true, reachable: true, signedIn: true });
      act(() => {
        view.result.current.join();
      });
      await flush();
      expect(view.result.current.state.phase).toBe('connected');
      act(() => {
        view.result.current.client.setReleaseDelay(0);
      });
      expect(fireMouse('mousedown', 3)).toBe(false);
      await flush();
      expect(sending).toEqual([true, false, true]);
    });

    it('leaving voice stops it, a stale mouse event cannot restart it, navigation returns, and the key works after rejoining', async () => {
      const sending: boolean[] = [];
      const view = await joinInVoice(sending);
      act(() => {
        view.result.current.setTalkKey('Mouse4');
      });
      fireMouse('mousedown', 3);
      await flush();
      expect(sending).toEqual([true]);
      await act(async () => {
        await view.result.current.client.leave();
      });
      await flush();
      expect(view.result.current.state.phase).toBe('idle');
      expect(sending).toEqual([true, false]);
      expect(view.result.current.state.transmitting).toBe(false);
      for (const type of ['mouseup', 'mousedown', 'auxclick']) expect(fireMouse(type, 3)).toBe(true);
      await flush();
      expect(sending).toEqual([true, false]);
      act(() => {
        view.result.current.join();
      });
      await flush();
      expect(view.result.current.state.phase).toBe('connected');
      act(() => {
        view.result.current.client.setReleaseDelay(0);
      });
      expect(fireMouse('mousedown', 3)).toBe(false);
      await flush();
      expect(sending).toEqual([true, false, true]);
    });
  });

  it('keeps a stored keyboard key working unchanged', () => {
    window.sessionStorage.setItem('conch.web.voice.key', 'KeyV');
    const { result } = hook({ channel: null });
    const press = vi.spyOn(result.current.client, 'press');
    const release = vi.spyOn(result.current.client, 'release');
    act(() => {
      window.dispatchEvent(new KeyboardEvent('keydown', { code: 'KeyV' }));
      window.dispatchEvent(new KeyboardEvent('keyup', { code: 'KeyV' }));
    });
    expect(press).toHaveBeenCalledTimes(1);
    expect(release).toHaveBeenCalledTimes(1);
    expect(fireMouse('mousedown', 3)).toBe(true);
    expect(press).toHaveBeenCalledTimes(1);
  });

  it('does not treat a mouse binding as a keyboard code', () => {
    const { result } = hook({ channel: null });
    act(() => {
      result.current.setTalkKey('Mouse4');
    });
    const press = vi.spyOn(result.current.client, 'press');
    act(() => {
      window.dispatchEvent(new KeyboardEvent('keydown', { code: 'Mouse4' }));
    });
    expect(press).not.toHaveBeenCalled();
  });
});

// Issue #965: the release delay lasts for the tab, as the talk key does.
describe('the release delay', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
  });

  it('is kept for the tab: the next hook starts with it', () => {
    const first = hook({ channel: null });
    expect(first.result.current.state.releaseDelay).toBe(200);
    act(() => {
      first.result.current.setReleaseDelay(700);
    });
    expect(first.result.current.state.releaseDelay).toBe(700);
    expect(window.sessionStorage.getItem('conch.web.voice.release')).toBe('700');
    first.unmount();
    const second = hook({ channel: null });
    expect(second.result.current.state.releaseDelay).toBe(700);
  });

  // F22: the slider's step is 50 ms; a stored value off that grid loads on it.
  it.each([['230', 250], ['224', 200], ['225', 250], ['2000', 2000], ['1990', 2000]])('kept as %s ms, it loads as %d', (kept, loaded) => {
    window.sessionStorage.setItem('conch.web.voice.release', kept);
    expect(hook({ channel: null }).result.current.state.releaseDelay).toBe(loaded);
  });

  it.each([['not a number', 'soon'], ['out of range', '99999'], ['negative', '-5']])('kept as %s, it is the default', (_what, kept) => {
    window.sessionStorage.setItem('conch.web.voice.release', kept);
    expect(hook({ channel: null }).result.current.state.releaseDelay).toBe(200);
  });
});

// Issue #965: losing focus or visibility shuts the gate at once, whatever the
// talk key is doing: while a new key is being chosen, Hold to talk still
// works, and what it opened must shut on a blur too.
describe('losing focus', () => {
  async function joinedHook(sending: boolean[]) {
    fake.session = () =>
      Promise.resolve({ ok: true, value: { livekit_url: 'wss://lk.example', identity: 'p7', rooms: [{ room: 'r', token: 't', can_publish: true, expires_at: '2026-10-16T00:00:15.000Z' }] } });
    fake.room = () => talkingRoom(sending);
    // These are of Hold to talk, which is the mode chosen.
    fake.mode = 'ptt';
    const view = hook({ channel: 'c' });
    act(() => {
      view.result.current.join();
    });
    await flush();
    expect(view.result.current.state.phase).toBe('connected');
    act(() => {
      view.result.current.client.setReleaseDelay(2000);
      // Change talk key: the talk key's listeners are off meanwhile.
      view.result.current.capture(true);
    });
    expect(view.result.current.capturing).toBe(true);
    return view;
  }

  afterEach(() => {
    fake.session = () => new Promise(() => undefined);
    fake.report = () => Promise.resolve('ok');
    fake.room = () => ({});
  });

  it.each([
    ['a blur', () => window.dispatchEvent(new Event('blur'))],
    ['a pagehide', () => window.dispatchEvent(new Event('pagehide'))],
    ['the page hidden', () => {
      Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true });
      document.dispatchEvent(new Event('visibilitychange'));
    }],
  ])('while a new talk key is chosen, %s shuts a transmission at once', async (_what, away) => {
    const sending: boolean[] = [];
    const view = await joinedHook(sending);
    const client = view.result.current.client;
    act(() => {
      client.press();
    });
    await flush();
    expect(sending).toEqual([true]);
    act(() => {
      client.release();
      away();
    });
    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true });
    expect(sending).toEqual([true, false]);
    expect(view.result.current.state.transmitting).toBe(false);
  });

  it('while a new talk key is chosen, a blur during a press waiting for its answer: the track never opens', async () => {
    const answers: ((a: string) => void)[] = [];
    fake.report = () =>
      new Promise((resolve) => {
        answers.push(resolve);
      });
    const sending: boolean[] = [];
    const view = await joinedHook(sending);
    const client = view.result.current.client;
    act(() => {
      client.press();
      client.release();
      window.dispatchEvent(new Event('blur'));
    });
    await flush();
    for (const answer of answers.splice(0)) answer('ok');
    await flush();
    for (const answer of answers.splice(0)) answer('ok');
    await flush();
    expect(sending).not.toContain(true);
    expect(view.result.current.state.talking).toBe(false);
  });
});

// Issue #658: the microphone chosen lasts for the tab, in sessionStorage
// beside the talk key, and nowhere else: its device id, and its name, by
// which it is found again under a new id.
// A hidden page ends the camera on a phone and changes nothing on a desktop
// (ADR-015 O9, design §6.2, §8). The rule is read when the event fires.
describe('a hidden page', () => {
  function window_(phone: boolean) {
    vi.stubGlobal(
      'matchMedia',
      vi.fn(() => ({ matches: phone, addEventListener: () => undefined, removeEventListener: () => undefined })),
    );
  }
  function visibility(value: 'visible' | 'hidden') {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => value });
    act(() => {
      document.dispatchEvent(new Event('visibilitychange'));
    });
  }
  afterEach(() => {
    vi.unstubAllGlobals();
    Reflect.deleteProperty(document, 'visibilityState');
  });

  it('on a phone stops the camera, once for each time it is hidden; showing the page again does nothing', () => {
    window_(true);
    const { result } = hook({ channel: null });
    const hidden = vi.spyOn(result.current.client, 'pageHidden');
    const start = vi.spyOn(result.current.client, 'startCamera');
    visibility('hidden');
    expect(hidden).toHaveBeenCalledTimes(1);
    visibility('visible');
    expect(hidden).toHaveBeenCalledTimes(1);
    expect(start).not.toHaveBeenCalled();
    visibility('hidden');
    expect(hidden).toHaveBeenCalledTimes(2);
  });

  it('on a desktop does nothing', () => {
    window_(false);
    const { result } = hook({ channel: null });
    const hidden = vi.spyOn(result.current.client, 'pageHidden');
    visibility('hidden');
    visibility('visible');
    expect(hidden).not.toHaveBeenCalled();
  });

  it('is read when it happens: a window that became narrow stops, one that became wide does not', () => {
    window_(false);
    const { result } = hook({ channel: null });
    const hidden = vi.spyOn(result.current.client, 'pageHidden');
    window_(true);
    visibility('hidden');
    expect(hidden).toHaveBeenCalledTimes(1);
  });

  it('asks the wider rule: a touch device is a phone however wide it is held', () => {
    const queries: string[] = [];
    vi.stubGlobal(
      'matchMedia',
      vi.fn((query: string) => {
        queries.push(query);
        return { matches: query.includes('(pointer: coarse) and (hover: none)'), addEventListener: () => undefined, removeEventListener: () => undefined };
      }),
    );
    const { result } = hook({ channel: null });
    const hidden = vi.spyOn(result.current.client, 'pageHidden');
    visibility('hidden');
    expect(hidden).toHaveBeenCalledTimes(1);
    // The camera's rule; the microphone's (issue #2877) is the touch leg alone.
    expect(queries).toContain('(max-width: 699px), (pointer: coarse) and (hover: none)');
    expect(queries).toContain('(pointer: coarse) and (hover: none)');
  });

  // Issue #2877: the open microphone, in voice, on a phone and on a desktop.
  // The room is silent until loud() makes it loud enough to open the gate.
  async function openMic() {
    const sending: boolean[] = [];
    let level = 0;
    fake.session = () =>
      Promise.resolve({ ok: true, value: { livekit_url: 'wss://lk.example', identity: 'p7', rooms: [{ room: 'r', token: 't', can_publish: true, expires_at: '2026-10-16T00:00:15.000Z' }] } });
    fake.room = () => talkingRoom(sending, 'PA_first', () => level);
    fake.mode = 'open';
    const view = hook({ channel: 'c' });
    act(() => {
      view.result.current.join();
    });
    await flush();
    expect(view.result.current.state).toMatchObject({ phase: 'connected', mode: 'open', muted: false });
    const loud = async () => {
      level = 1;
      await pass(500);
    };
    return { view, sending, loud };
  }

  describe('with the open microphone in voice', () => {
    afterEach(() => {
      fake.session = () => new Promise(() => undefined);
      fake.room = () => ({});
      fake.mode = null;
    });

    it('on a touch phone mutes it, sends nothing however loud, and showing the page again leaves it muted with the reason', async () => {
      window_(true);
      const { view, sending, loud } = await openMic();
      visibility('hidden');
      expect(view.result.current.state).toMatchObject({ muted: true, mutedOnHide: true, transmitting: false });
      await loud();
      expect(sending).toEqual([]);
      visibility('visible');
      await pass(500);
      expect(view.result.current.state).toMatchObject({ muted: true, mutedOnHide: true, transmitting: false });
      expect(sending).toEqual([]);
      // Only the person unmutes, and then the loud room is sent.
      act(() => {
        view.result.current.client.setMuted(false);
      });
      expect(view.result.current.state).toMatchObject({ muted: false, mutedOnHide: false });
      await pass(500);
      expect(sending).toContain(true);
    });

    it('on a desktop leaves it as it was: the loud room is sent', async () => {
      window_(false);
      const { view, sending, loud } = await openMic();
      visibility('hidden');
      await loud();
      visibility('visible');
      expect(view.result.current.state).toMatchObject({ muted: false, mutedOnHide: false });
      expect(sending).toContain(true);
    });

    // A phone browser that misreports hover and the pointer (security
    // review of #2885): its touch points on a small screen are enough, held
    // in landscape too.
    it('on a phone in landscape that says hover and a fine pointer mutes it', async () => {
      vi.stubGlobal(
        'matchMedia',
        vi.fn(() => ({ matches: false, addEventListener: () => undefined, removeEventListener: () => undefined })),
      );
      Object.defineProperty(navigator, 'maxTouchPoints', { configurable: true, get: () => 5 });
      Object.defineProperty(window.screen, 'width', { configurable: true, get: () => 844 });
      Object.defineProperty(window.screen, 'height', { configurable: true, get: () => 390 });
      try {
        const { view, sending, loud } = await openMic();
        visibility('hidden');
        await loud();
        expect(view.result.current.state).toMatchObject({ muted: true, mutedOnHide: true });
        expect(sending).toEqual([]);
      } finally {
        Reflect.deleteProperty(navigator, 'maxTouchPoints');
        Reflect.deleteProperty(window.screen, 'width');
        Reflect.deleteProperty(window.screen, 'height');
      }
    });

    it('tells the client when the page shows again', async () => {
      window_(true);
      const { view } = await openMic();
      const shown = vi.spyOn(view.result.current.client, 'pageShown');
      visibility('hidden');
      expect(shown).not.toHaveBeenCalled();
      visibility('visible');
      expect(shown).toHaveBeenCalledTimes(1);
    });

    // A narrow desktop window is a phone for the camera, not for the
    // microphone: it would mute on every tab switch.
    it('in a narrow desktop window with a fine pointer leaves it as it was, and still stops the camera', async () => {
      vi.stubGlobal(
        'matchMedia',
        vi.fn((query: string) => ({ matches: query.includes('max-width'), addEventListener: () => undefined, removeEventListener: () => undefined })),
      );
      const { view, sending, loud } = await openMic();
      const hidden = vi.spyOn(view.result.current.client, 'pageHidden');
      visibility('hidden');
      expect(hidden).toHaveBeenCalledTimes(1);
      await loud();
      expect(view.result.current.state).toMatchObject({ muted: false, mutedOnHide: false });
      expect(sending).toContain(true);
    });
  });

  it('stops listening when the page goes', () => {
    window_(true);
    const { result, unmount } = hook({ channel: null });
    const hidden = vi.spyOn(result.current.client, 'pageHidden');
    unmount();
    visibility('hidden');
    expect(hidden).not.toHaveBeenCalled();
  });
});

describe('the microphone chosen', () => {
  const key = 'conch.web.voice.microphone';
  const nameKey = 'conch.web.voice.microphone.name';
  const webcam = { id: 'mic-2', label: 'Webcam' };

  afterEach(() => {
    vi.restoreAllMocks();
    window.sessionStorage.clear();
  });

  it('is restored from the tab when the page loads, and is the system default without one', () => {
    expect(hook({ channel: null }).result.current.state.microphone).toBeNull();
    window.sessionStorage.setItem(key, 'mic-1');
    window.sessionStorage.setItem(nameKey, 'Headset');
    expect(hook({ channel: null }).result.current.state.microphone).toEqual({ id: 'mic-1', label: 'Headset' });
  });

  it('is stored when chosen, and the system default stores nothing', async () => {
    const { result } = hook({ channel: null });
    await act(async () => {
      await result.current.client.chooseMicrophone(webcam);
    });
    expect(window.sessionStorage.getItem(key)).toBe('mic-2');
    expect(window.sessionStorage.getItem(nameKey)).toBe('Webcam');
    expect(window.localStorage.length).toBe(0);
    await act(async () => {
      await result.current.client.chooseMicrophone(null);
    });
    expect(window.sessionStorage.length).toBe(0);
  });

  it('works without storage: a storage that throws is tolerated, and the choice lasts until a reload', async () => {
    const refuse = () => {
      throw new DOMException('storage is off', 'SecurityError');
    };
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(refuse);
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(refuse);
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(refuse);
    const { result } = hook({ channel: null });
    expect(result.current.state.microphone).toBeNull();
    await act(async () => {
      await result.current.client.chooseMicrophone(webcam);
    });
    expect(result.current.state.microphone).toEqual(webcam);
  });
});

// Issue #660: the speakers chosen last for the tab, in sessionStorage beside
// the microphone, and nowhere else: the output's id and its name.
describe('the speakers chosen', () => {
  const key = 'conch.web.voice.speakers';
  const nameKey = 'conch.web.voice.speakers.name';
  const desk = { id: 'out-1', label: 'Desk speakers' };

  afterEach(() => {
    vi.restoreAllMocks();
    window.sessionStorage.clear();
  });

  it('is stored when chosen, restored when the page loads again, and the system default stores nothing', async () => {
    const first = hook({ channel: null });
    expect(first.result.current.state).toMatchObject({ outputSelection: true, output: null });
    await act(async () => {
      await first.result.current.client.chooseOutput(desk);
    });
    expect(window.sessionStorage.getItem(key)).toBe('out-1');
    expect(window.sessionStorage.getItem(nameKey)).toBe('Desk speakers');
    expect(window.localStorage.length).toBe(0);
    first.unmount();

    // The page loaded again.
    const again = hook({ channel: null });
    expect(again.result.current.state.output).toEqual(desk);
    await act(async () => {
      await again.result.current.client.chooseOutput(null);
    });
    expect(window.sessionStorage.getItem(key)).toBeNull();
    expect(window.sessionStorage.getItem(nameKey)).toBeNull();
  });

  it('works without storage: a storage that throws is tolerated, and the choice lasts until a reload', async () => {
    const refuse = () => {
      throw new DOMException('storage is off', 'SecurityError');
    };
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(refuse);
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(refuse);
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(refuse);
    const { result } = hook({ channel: null });
    expect(result.current.state.output).toBeNull();
    await act(async () => {
      await result.current.client.chooseOutput(desk);
    });
    expect(result.current.state.output).toEqual(desk);
  });
});

// Issue #659: voice processing is kept per microphone for the tab, in
// sessionStorage, System default under a key of its own; a device never set
// has it on.
describe('voice processing', () => {
  const prefix = 'conch.web.voice.processing';
  const headset = { id: 'mic-1', label: 'Headset' };
  const webcam = { id: 'mic-2', label: 'Webcam' };

  afterEach(() => {
    vi.restoreAllMocks();
    window.sessionStorage.clear();
  });

  it('round-trips per device through the tab: a reload finds each as it was left', async () => {
    const first = hook({ channel: null });
    expect(first.result.current.state.processing).toBe(true);
    await act(async () => {
      await first.result.current.client.setProcessing(false);
    });
    await act(async () => {
      await first.result.current.client.chooseMicrophone(webcam);
    });
    // A device never set is on, whatever System default is.
    expect(first.result.current.state.processing).toBe(true);
    await act(async () => {
      await first.result.current.client.chooseMicrophone(headset);
    });
    await act(async () => {
      await first.result.current.client.setProcessing(false);
    });
    expect(window.sessionStorage.getItem(`${prefix}.system`)).toBe('off');
    expect(window.sessionStorage.getItem(`${prefix}.device:mic-1`)).toBe('off');
    expect(window.sessionStorage.getItem(`${prefix}.device:mic-2`)).toBeNull();
    expect(window.localStorage.length).toBe(0);
    first.unmount();

    // The page loaded again, with Headset chosen.
    const again = hook({ channel: null });
    expect(again.result.current.state).toMatchObject({ microphone: headset, processing: false });
    await act(async () => {
      await again.result.current.client.chooseMicrophone(webcam);
    });
    expect(again.result.current.state.processing).toBe(true);
    await act(async () => {
      await again.result.current.client.chooseMicrophone(null);
    });
    expect(again.result.current.state.processing).toBe(false);
    await act(async () => {
      await again.result.current.client.setProcessing(true);
    });
    expect(window.sessionStorage.getItem(`${prefix}.system`)).toBe('on');
  });

  it('an unknown device is on', () => {
    window.sessionStorage.setItem('conch.web.voice.microphone', 'never-set');
    window.sessionStorage.setItem('conch.web.voice.microphone.name', 'Studio interface');
    expect(hook({ channel: null }).result.current.state).toMatchObject({ microphone: { id: 'never-set' }, processing: true });
  });

  it('works without storage: a storage that throws is tolerated, and the setting lasts until a reload', async () => {
    const refuse = () => {
      throw new DOMException('storage is off', 'SecurityError');
    };
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(refuse);
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(refuse);
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(refuse);
    const { result } = hook({ channel: null });
    expect(result.current.state.processing).toBe(true);
    await act(async () => {
      await result.current.client.setProcessing(false);
    });
    await act(async () => {
      await result.current.client.chooseMicrophone(webcam);
    });
    expect(result.current.state.processing).toBe(true);
    await act(async () => {
      await result.current.client.chooseMicrophone(null);
    });
    expect(result.current.state.processing).toBe(false);
  });
});

describe('presence of the channel on screen', () => {
  it('comes from its socket while not in voice, and each frame is the roster', async () => {
    const { result } = hook();
    await flush();
    expect(fake.opened.map((o) => o.channel)).toEqual(['c']);
    expect(result.current.state.phase).toBe('idle');
    // Nothing yet before the first frame.
    expect(result.current.snapshot.kind).toBe('loading');
    open([3]);
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([3]) });
    // Someone arrives, then leaves: each change is a frame.
    act(() => {
      last().events.onFrame(JSON.stringify(presence([3, 4])));
    });
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([3, 4]) });
    act(() => {
      last().events.onFrame(JSON.stringify(presence([4])));
    });
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([4]) });
    // No read is needed for any of it.
    expect(fake.reads).toEqual([]);
  });

  it('is unreachable when the socket is lost, with no roster kept, and live again when it reopens', async () => {
    const { result } = hook();
    await flush();
    open([3]);
    drop(1006);
    expect(result.current.snapshot).toEqual({ kind: 'unreachable' });
    // The next attempt, after the backoff's first second, is still out of reach.
    await pass(1000);
    expect(fake.opened).toHaveLength(2);
    expect(result.current.snapshot).toEqual({ kind: 'unreachable' });
    open([3, 4]);
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([3, 4]) });
  });

  // Issue #3825: why a share ended depends on it (share.ts).
  it('tells the voice client when the socket is lost', async () => {
    const { result } = hook();
    await flush();
    const told = vi.spyOn(result.current.client, 'presenceLost');
    open([3]);
    expect(told).not.toHaveBeenCalled();
    drop(1001);
    expect(told).toHaveBeenCalled();
  });

  it('is unreachable when the first attempt fails, as when the server was down from the start', async () => {
    const { result } = hook();
    await flush();
    drop(1006);
    expect(result.current.snapshot).toEqual({ kind: 'unreachable' });
  });

  it('tries again at once when the server is reachable again, not after the backoff', async () => {
    const { result, rerender } = hook();
    await flush();
    open([3]);
    rerender({ channel: 'c', voiceAllowed: true, reachable: false });
    // Lost, and lost again, so the backoff is at 2 s and growing.
    drop(1006);
    await pass(1000);
    drop(1006);
    expect(fake.opened).toHaveLength(2);
    expect(result.current.snapshot.kind).toBe('unreachable');
    rerender({ channel: 'c', voiceAllowed: true, reachable: true });
    await flush();
    // No time has passed: the third attempt is the restart's.
    expect(fake.opened).toHaveLength(3);
    open([3]);
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([3]) });
  });

  it('does not restart a socket that is open when the server is reachable again', async () => {
    const { rerender } = hook({ reachable: false });
    await flush();
    open([3]);
    rerender({ channel: 'c', voiceAllowed: true, reachable: true });
    await flush();
    expect(fake.opened).toHaveLength(1);
    expect(live()).toHaveLength(1);
  });

  // Issue #1794: iOS Safari runs an AudioContext only if it was made and
  // resumed inside the gesture, so the Join click makes the meter's before
  // anything is awaited, and the session is not asked for until after.
  it('the Join click makes and resumes the meter\'s audio context before any await, then asks for the session', async () => {
    const order: string[] = [];
    const made: { closed: number }[] = [];
    vi.stubGlobal(
      'AudioContext',
      class {
        closed = 0;
        constructor() {
          order.push('create');
          made.push(this);
        }
        resume() {
          order.push('resume');
          return Promise.resolve();
        }
        close() {
          this.closed++;
          return Promise.resolve();
        }
      },
    );
    try {
      fake.session = () => {
        order.push('session');
        return new Promise(() => undefined);
      };
      const { result } = hook();
      await flush();
      open([7]);
      // No await between the click and these: all of it ran in the click.
      act(() => {
        result.current.join();
      });
      expect(order).toEqual(['create', 'resume', 'session']);
      expect(made).toHaveLength(1);
      expect(result.current.state.phase).toBe('connecting');
      // Leaving closes it, once.
      await act(async () => {
        result.current.leave();
        await Promise.resolve();
        await vi.advanceTimersByTimeAsync(5000);
      });
      expect(made[0]?.closed).toBe(1);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('Watch only makes no audio context: there is no microphone to meter until Use microphone', async () => {
    let created = 0;
    vi.stubGlobal(
      'AudioContext',
      class {
        constructor() {
          created++;
        }
        resume() {
          return Promise.resolve();
        }
      },
    );
    try {
      fake.session = () => new Promise(() => undefined);
      const { result } = hook();
      await flush();
      open([7]);
      act(() => {
        result.current.watchOnly();
      });
      expect(created).toBe(0);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('after leaving voice while the server is down, is live again once it is back (F06)', async () => {
    const { result, rerender } = hook();
    await flush();
    open([7]);
    act(() => {
      result.current.join();
    });
    expect(result.current.state.phase).toBe('connecting');
    // conchd stops: the status line says Reconnecting, the socket is lost.
    rerender({ channel: 'c', voiceAllowed: true, reachable: false });
    fake.down = true;
    drop(1006);
    await pass(8000);
    // In voice, the strip keeps the roster it had, as before: the room may
    // still be connected, and a share watched stays.
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([7]) });
    act(() => {
      result.current.leave();
    });
    await flush();
    expect(result.current.state.phase).toBe('idle');
    expect(result.current.snapshot).toEqual({ kind: 'unreachable' });
    // Attempts at 1 s, then 3 s and 7 s after the loss, each refused.
    const before = fake.opened.length;
    expect(before).toBe(4);
    // conchd is back.
    fake.down = false;
    rerender({ channel: 'c', voiceAllowed: true, reachable: true });
    await flush();
    expect(fake.opened.length).toBe(before + 1);
    open([]);
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([]) });
  });

  it('is not allowed after a 1008 close when the read says voice is withdrawn, and nothing is tried again', async () => {
    fake.read = () => Promise.resolve({ ok: false, failure: 'invalid', status: 403, code: 'voice_not_allowed' });
    const { result, rerender, unauthorized } = hook();
    await flush();
    open([3]);
    drop(1008);
    await flush();
    expect(fake.reads).toEqual(['c']);
    expect(result.current.snapshot).toEqual({ kind: 'not_allowed' });
    // No loop: no more sockets or reads, through the longest backoff and a
    // return to reach.
    rerender({ channel: 'c', voiceAllowed: true, reachable: false });
    rerender({ channel: 'c', voiceAllowed: true, reachable: true });
    await pass(120_000);
    expect(fake.opened).toHaveLength(1);
    expect(fake.reads).toEqual(['c']);
    expect(unauthorized).not.toHaveBeenCalled();
  });

  it('is gone after a 1008 close for any other reason', async () => {
    fake.read = () => Promise.resolve({ ok: false, failure: 'invalid', status: 404, code: 'channel_not_found' });
    const { result } = hook();
    await flush();
    open([3]);
    drop(1008);
    await flush();
    expect(result.current.snapshot).toEqual({ kind: 'gone' });
    await pass(120_000);
    expect(fake.opened).toHaveLength(1);
    expect(fake.reads).toEqual(['c']);
  });

  // Issue #1409: a moderator's voice-only removal closes the socket 1008 with
  // the text `voice_removed`. Still a member: presence is read and shown, the
  // socket comes back through its backoff, and the channel is never gone.
  it('keeps the 1008 voice_removed follow-up roster through the retry wait while browsing', async () => {
    const read = presence([5]);
    fake.read = () => Promise.resolve({ ok: true, value: read });
    const { result } = hook();
    await flush();
    open([3]);
    drop(1008, 'voice_removed');
    await flush();
    expect(fake.reads).toEqual(['c']);
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: read });
    expect(result.current.state.phase).toBe('idle');
    expect(result.current.state.why).toBeNull();
    await pass(firstDelay - 1);
    expect(fake.opened).toHaveLength(1);
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: read });
    await pass(1);
    expect(fake.opened).toHaveLength(2);
    open([6]);
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([6]) });
  });

  it.each<{ name: string; answer: ApiResult<VoicePresenceV2> }>([
    { name: 'no answer', answer: { ok: false, failure: 'network' } },
    { name: 'HTTP 503', answer: { ok: false, failure: 'invalid', status: 503 } },
    // conchd itself answers 500 on this route; 502 and 504 come from a proxy.
    { name: 'HTTP 500', answer: { ok: false, failure: 'invalid', status: 500 } },
    { name: 'HTTP 502', answer: { ok: false, failure: 'invalid', status: 502 } },
    { name: 'HTTP 504', answer: { ok: false, failure: 'invalid', status: 504 } },
    { name: 'HTTP 429', answer: { ok: false, failure: 'invalid', status: 429, code: 'rate_limited' } },
  ])('backs off and retries when the 1008 follow-up read gets $name', async ({ answer }) => {
    fake.read = () => Promise.resolve(answer);
    const { result } = hook();
    await flush();
    open([3]);
    drop(1008);
    await flush();
    expect(fake.reads).toEqual(['c']);
    expect(result.current.snapshot).toEqual({ kind: 'unreachable' });
    await pass(firstDelay - 1);
    expect(fake.opened).toHaveLength(1);
    await pass(1);
    expect(fake.opened).toHaveLength(2);
    open([5]);
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([5]) });
  });

  describe('in voice', () => {
    function room(): unknown {
      const methods: Record<string, unknown> = { level: () => 0, microphoneInUse: () => null, microphoneProcessing: () => null };
      return new Proxy(methods, { get: (target, name: string) => target[name] ?? (() => Promise.resolve(undefined)) });
    }
    let sessions = 0;
    beforeEach(() => {
      sessions = 0;
      fake.session = () => {
        sessions++;
        return Promise.resolve({ ok: true, value: { livekit_url: 'wss://lk.example', identity: 'p7', rooms: [{ room: 'r', token: 't', can_publish: true, expires_at: '2026-10-16T00:00:15.000Z' }] } });
      };
      fake.room = room;
      fake.read = () => Promise.resolve({ ok: true, value: presence([3]) });
    });
    afterEach(() => {
      fake.session = () => new Promise(() => undefined);
      fake.room = () => ({});
    });

    it('passes the socket schema and reconciles the 1008 follow-up read with null', async () => {
      const read = presence([5, 7]);
      fake.read = () => Promise.resolve({ ok: true, value: read });
      const { result } = hook();
      const told = vi.spyOn(result.current.client, 'presence');
      await flush();
      act(() => {
        result.current.join();
      });
      await flush();
      expect(result.current.state.phase).toBe('connected');

      const frame: VoicePresenceV3 = { ...presence([3, 7]), schema: voicePresenceV3Schema };
      act(() => {
        last().events.onOpen();
        last().events.onFrame(JSON.stringify(frame));
      });
      expect(told).toHaveBeenLastCalledWith(frame, voicePresenceV3Schema);

      drop(1008);
      await flush();
      expect(told).toHaveBeenLastCalledWith(read, null);
    });

    it('a 1008 voice_removed close leaves voice saying so, does not rejoin, and a deliberate join works', async () => {
      const { result } = hook();
      await flush();
      open([3, 7]);
      act(() => {
        result.current.join();
      });
      await flush();
      expect(result.current.state.phase).toBe('connected');
      expect(sessions).toBe(1);
      drop(1008, 'voice_removed');
      await flush();
      expect(result.current.state.phase).toBe('stopped');
      expect(result.current.state.why).toBe('You were removed from voice');
      // Still a member: the roster is read, never "gone", and the socket
      // comes back through its backoff.
      expect(fake.reads).toEqual(['c']);
      expect(result.current.snapshot).not.toEqual({ kind: 'gone' });
      await pass(1000);
      expect(fake.opened).toHaveLength(2);
      open([3]);
      expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([3]) });
      // Nothing asks for the next session by itself, through the backoff.
      await pass(60_000);
      expect(sessions).toBe(1);
      expect(result.current.state.phase).toBe('stopped');
      // Joining again is the person's own choice, and is accepted at once.
      act(() => {
        result.current.join();
      });
      await flush();
      expect(result.current.state.phase).toBe('connected');
      expect(result.current.state.why).toBeNull();
      expect(sessions).toBe(2);
    });

    it('a 1008 close for membership lost is the channel gone, and voice is not stopped by the socket', async () => {
      const { result } = hook();
      await flush();
      open([3, 7]);
      act(() => {
        result.current.join();
      });
      await flush();
      expect(result.current.state.phase).toBe('connected');
      drop(1008, 'no longer a member of this channel');
      await flush();
      expect(result.current.snapshot).toEqual({ kind: 'gone' });
      // The room's own disconnect, and conchd's refusal of the next session,
      // end voice; the presence socket alone does not.
      expect(result.current.state.phase).toBe('connected');
      expect(result.current.state.why).toBeNull();
      expect(fake.reads).toEqual([]);
    });
  });

  it('signs out when the read after a 1008 close is refused with 401', async () => {
    fake.read = () => Promise.resolve({ ok: false, failure: 'unauthorized' });
    const { unauthorized } = hook();
    await flush();
    open([3]);
    drop(1008);
    await flush();
    expect(unauthorized).toHaveBeenCalledTimes(1);
  });

  it('shows what the read says after a 1008 close it answers, and tries the socket again through the backoff', async () => {
    fake.read = () => Promise.resolve({ ok: true, value: presence([5]) });
    const { result } = hook();
    await flush();
    open([3]);
    drop(1008);
    await flush();
    expect(fake.opened).toHaveLength(1);
    await pass(1000);
    expect(fake.opened).toHaveLength(2);
    open([5]);
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([5]) });
  });

  it('opens nothing and reads nothing for a person without voice', async () => {
    const { result, rerender } = hook({ voiceAllowed: false });
    await flush();
    expect(result.current.snapshot).toEqual({ kind: 'not_allowed' });
    // Not on another channel, and not when the server comes back in reach.
    rerender({ channel: 'd', voiceAllowed: false, reachable: false });
    rerender({ channel: 'd', voiceAllowed: false, reachable: true });
    await pass(120_000);
    expect(fake.opened).toEqual([]);
    expect(fake.reads).toEqual([]);
    expect(result.current.snapshot).toEqual({ kind: 'not_allowed' });
  });

  it('keeps one socket through joining and leaving in the channel on screen, and gives the client what it said', async () => {
    const { result } = hook();
    await flush();
    open([3]);
    const client = result.current.client;
    const told = vi.spyOn(client, 'presence');
    act(() => {
      result.current.join();
    });
    await flush();
    expect(result.current.state.phase).toBe('connecting');
    expect(fake.opened).toHaveLength(1);
    expect(live()).toHaveLength(1);
    // On joining, the client has the last snapshot; and every frame after.
    const before = presence([3]);
    expect(told).toHaveBeenLastCalledWith(before, before.schema);
    const after = presence([2, 3]);
    act(() => {
      last().events.onFrame(JSON.stringify(after));
    });
    expect(told).toHaveBeenLastCalledWith(after, after.schema);
    act(() => {
      result.current.leave();
    });
    await flush();
    expect(result.current.state.phase).toBe('idle');
    expect(fake.opened).toHaveLength(1);
    expect(live()).toHaveLength(1);
    // Not in voice, the client is told nothing.
    told.mockClear();
    act(() => {
      last().events.onFrame(JSON.stringify(presence([3])));
    });
    expect(told).not.toHaveBeenCalled();
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([3]) });
  });

  it('holds one socket, for the channel on screen: another channel closes it and opens its own', async () => {
    const { rerender } = hook();
    await flush();
    open([]);
    rerender({ channel: 'd', voiceAllowed: true, reachable: true });
    await flush();
    expect(fake.opened.map((o) => [o.channel, o.closed])).toEqual([
      ['c', true],
      ['d', false],
    ]);
  });
});

// Issue #728: the channel shown, or joined, renamed. It is the same channel by
// id: its presence socket stays open, voice stays joined, and what is asked
// next names the new name.
describe('a rename', () => {
  const named = (name: string): ChannelV0[] => [
    { id: 1, name, created_at: '2026-10-21T00:00:00Z' },
    { id: 2, name: 'd', created_at: '2026-10-21T00:00:00Z' },
  ];

  it('of the channel on screen keeps its presence socket, and the next attempt names the new name', async () => {
    const { result, rerender } = hook({ channels: named('c') });
    await flush();
    open([3]);
    rerender({ channel: 'c2', channels: named('c2'), voiceAllowed: true, reachable: true });
    await flush();
    expect(fake.opened.map((o) => [o.channel, o.closed])).toEqual([['c', false]]);
    expect(result.current.snapshot).toEqual({ kind: 'presence', presence: presence([3]) });
    expect(result.current.shown).toBe('c2');
    drop(1006);
    await pass(1000);
    expect(fake.opened.map((o) => o.channel)).toEqual(['c', 'c2']);
  });

  it('of the channel joined keeps voice joined and its socket, and the client takes the new name', async () => {
    const { result, rerender } = hook({ channels: named('c') });
    await flush();
    open([3]);
    act(() => {
      result.current.join();
    });
    await flush();
    expect(result.current.state.channel).toBe('c');
    const renamed = vi.spyOn(result.current.client, 'renamed');
    rerender({ channel: 'c2', channels: named('c2'), voiceAllowed: true, reachable: true });
    await flush();
    expect(renamed).toHaveBeenCalledExactlyOnceWith('c', 'c2');
    expect(result.current.state.phase).toBe('connecting');
    expect(result.current.state.channel).toBe('c2');
    expect(result.current.shown).toBe('c2');
    expect(fake.opened.map((o) => [o.channel, o.closed])).toEqual([['c', false]]);
  });

  it('of the channel joined while another is on screen still reaches the client', async () => {
    const { result, rerender } = hook({ channels: named('c') });
    await flush();
    open([3]);
    act(() => {
      result.current.join();
    });
    await flush();
    rerender({ channel: 'd', channels: named('c'), voiceAllowed: true, reachable: true });
    await flush();
    rerender({ channel: 'd', channels: named('c2'), voiceAllowed: true, reachable: true });
    await flush();
    expect(result.current.state.channel).toBe('c2');
    expect(live().map((o) => o.channel)).toEqual(['c']);
  });
});

// Issue #1244: a browser that has never chosen is in open microphone, and the
// choice, once made, is kept and read again by the next page.
describe('the microphone mode', () => {
  it('is open microphone for a browser that never chose', () => {
    const view = hook();
    expect(view.result.current.state.mode).toBe('open');
  });

  it('is the one kept: push to talk after it was chosen', () => {
    fake.mode = 'ptt';
    const view = hook();
    expect(view.result.current.state.mode).toBe('ptt');
  });

  it('is kept when chosen, and read by the next page, either way', () => {
    const first = hook();
    act(() => {
      first.result.current.client.setMode('ptt');
    });
    expect(fake.kept).toEqual(['ptt']);
    first.unmount();
    const second = hook();
    expect(second.result.current.state.mode).toBe('ptt');
    act(() => {
      second.result.current.client.setMode('open');
    });
    second.unmount();
    expect(hook().result.current.state.mode).toBe('open');
    expect(fake.kept).toEqual(['ptt', 'open']);
  });
});

// Issue #3575: the saved volumes are the signed-in person's.
describe('the saved volumes', () => {
  const saved = (...volumes: VoicePreferencesV1['volumes']): (() => ApiResult<VoicePreferencesV1>) => () => ({ ok: true, value: { volumes } });
  const plays = (view: ReturnType<typeof hook>) => [...view.result.current.state.volumes];

  it('are read at sign-in and played, and a change is saved', async () => {
    fake.volumes = saved({ principal_id: 3, volume_percent: 0, unmute_percent: 60 });
    const view = hook({ viewer: 7 });
    await flush();
    expect(plays(view)).toEqual([[3, 0]]);
    act(() => { view.result.current.setMuted(3, false); });
    expect(plays(view)).toEqual([[3, 0.6]]);
    await flush();
    expect(fake.volumeWrites).toEqual([{ volumes: [{ principal_id: 3, volume_percent: 60 }] }]);
    expect(view.result.current.volumesNote).toBeNull();
  });

  it('of one account are not another’s, signed in on the same page', async () => {
    fake.volumes = saved({ principal_id: 3, volume_percent: 0 });
    const view = hook({ viewer: 7 });
    await flush();
    view.rerender({ channel: 'c', voiceAllowed: true, reachable: true, signedIn: false, viewer: null });
    fake.volumes = saved({ principal_id: 5, volume_percent: 25 });
    view.rerender({ channel: 'c', voiceAllowed: true, reachable: true, viewer: 11 });
    expect(plays(view)).toEqual([]);
    await flush();
    expect(plays(view)).toEqual([[5, 0.25]]);
    expect(fake.volumeWrites).toEqual([]);
  });

  it('are not asked for again once the page has let go of voice', async () => {
    fake.volumes = () => ({ ok: false, failure: 'network' });
    const view = hook({ viewer: 7 });
    await flush();
    expect(fake.volumeReads).toBe(1);
    view.unmount();
    await pass(60_000);
    expect(fake.volumeReads).toBe(1);
  });

  it.each<[string, Partial<Props>]>([
    ['a guest', { volumesKept: 'guest' }],
    ['a sign-in made by another', { volumesKept: 'own_sign_in' }],
    ['someone without voice', { voiceAllowed: false }],
    ['nobody signed in', { viewer: null }],
  ])('are not asked for by %s', async (_who, props) => {
    hook({ viewer: 7, ...props });
    await flush();
    await pass(60_000);
    expect(fake.volumeReads).toBe(0);
  });
});
