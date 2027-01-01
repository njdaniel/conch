// Mute for me and each person's volume in the desktop app (issue #3576): the
// strip with a fake native voice, a fake presence socket and a fake server's
// voice preferences. What main is given, and in what order, is the point: a
// helper starts only once main has every volume.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from '../../api';
import type { ApiResult } from '../../api';
import { BlocksProvider } from '../../blocks';
import { ChannelList } from '../../ChannelList';
import { RosterInList } from '../../phone';
import type { NativeVoiceHelper, NativeVoiceView, VoicePersonVolume } from '../../platform/desktop/bridge';
import type { NativeVoice, NativeVoiceOutcome } from '../../platform/types';
import type { ChannelV0 } from '../../schema/channel';
import type { VoicePreferencesV1 } from '../../schema/generated';
import type { VoicePresenceV2 } from '../../schema/voice';
import type { Clock, SocketEvents } from '../../state/feed';
import type { Person } from '../../useLiveChannel';
import { readyWait, unreadWords, type VolumesKept } from '../volumes';
import { NativeVoicePanel } from './NativeVoicePanel';
import { handRetry, handSpacing, HelperVolumes } from './useHelperVolumes';

const idle: NativeVoiceView = { status: 'idle', generation: 0, channel: null, retryable: false };
const running = (version: NativeVoiceHelper['version'] = 6, over: Partial<NativeVoiceHelper> = {}): NativeVoiceView => ({
  status: 'running', generation: 1, channel: 'general', retryable: false,
  helper: { version, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt: 'ready', shareAudio: { state: 'off', muted: false, sources: 0 }, ...over },
});

const room = (...ids: readonly number[]): VoicePresenceV2 => ({
  schema: 'conch.voice_presence.v2',
  channel_id: 1,
  configured: true,
  available: true,
  rooms: [{ participants: ids.map((id) => ({ principal_id: id, can_publish: true, transmitting: false, joined_at: `2026-01-01T00:00:0${String(id)}Z` })) }],
});
const people: ReadonlyMap<number, Person> = new Map([[2, { name: 'Ada' } as Person], [3, { name: 'Carol' } as Person]]);
const general: ChannelV0[] = [{ id: 1, name: 'general', created_at: '2026-01-01T00:00:00Z' }];

class Fake {
  // Everything main was asked, in order: a join, and each map of volumes.
  readonly calls: string[] = [];
  taken = true;
  private readonly listeners = new Set<() => void>();
  constructor(private view: NativeVoiceView) {}
  readonly nv: NativeVoice = {
    snapshot: () => this.view,
    subscribe: (l) => {
      this.listeners.add(l);
      return () => { this.listeners.delete(l); };
    },
    join: () => {
      this.calls.push('join');
      return Promise.resolve<NativeVoiceOutcome>({ ok: true, view: this.view });
    },
    leave: () => Promise.resolve<NativeVoiceOutcome>({ ok: true, view: this.view }),
    retry: () => Promise.resolve<NativeVoiceOutcome>({ ok: true, view: this.view }),
    setMute: () => Promise.resolve({ ok: true }),
    setDeafen: () => Promise.resolve({ ok: true }),
    setDevices: () => Promise.resolve({ ok: true }),
    setTalkMode: () => Promise.resolve({ ok: true }),
    setVolumes: (volumes) => {
      this.calls.push(said(volumes));
      return Promise.resolve(this.taken);
    },
    devices: () => Promise.resolve({ ok: false, error: 'unsupported' }),
    saveDevice: () => Promise.resolve({ ok: true }),
  };
  set(view: NativeVoiceView) {
    this.view = view;
    act(() => { for (const l of this.listeners) l(); });
  }
}

const said = (volumes: readonly VoicePersonVolume[]): string => `volumes ${volumes.map((v) => `${String(v.principal)}:${String(v.percent)}`).join(' ')}`;

let sockets: SocketEvents[] = [];
let answer: (result: ApiResult<VoicePreferencesV1>) => void = () => undefined;
const saved = (...volumes: readonly [number, number][]): ApiResult<VoicePreferencesV1> => ({ ok: true, value: { volumes: volumes.map(([principal_id, volume_percent]) => ({ principal_id, volume_percent })) } });

beforeEach(() => {
  sockets = [];
  vi.spyOn(api, 'openVoiceSocket').mockImplementation((_channel, events) => {
    sockets.push(events);
    return Promise.resolve({ ok: true, value: { close: () => undefined } });
  });
  vi.spyOn(api, 'getVoicePresence').mockResolvedValue({ ok: false, failure: 'network' });
  vi.spyOn(api, 'reportVoicePresenceState').mockResolvedValue('done');
  vi.spyOn(api, 'readVoicePreferences').mockImplementation(() => new Promise((resolve) => { answer = resolve; }));
  vi.spyOn(api, 'writeVoicePreferences').mockImplementation((value) => Promise.resolve({ ok: true, value }));
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

async function settle(ms = 0) {
  await act(async () => {
    if (vi.isFakeTimers()) await vi.advanceTimersByTimeAsync(ms);
    else for (let i = 0; i < 10; i++) await Promise.resolve();
  });
}

async function reply(result: ApiResult<VoicePreferencesV1>) {
  answer(result);
  await settle();
}

async function open(fake: Fake, { blocked = [], list = false, kept = 'server' }: { readonly blocked?: readonly number[]; readonly list?: boolean; readonly kept?: VolumesKept } = {}) {
  const ui = (ids: readonly number[]) => (
    <BlocksProvider value={{ blocked: new Set(ids), list: [], loaded: true, block: () => Promise.resolve(true), unblock: () => Promise.resolve(true), signal: () => undefined }}>
      <RosterInList.Provider value={list}>
        {list ? <ChannelList channels={general} selected="general" unread={new Map()} occupancy={new Map([[1, { count: 3, people: [1, 2, 3] }]])} voiceNames={new Map([[1, 'nick'], [2, 'Ada'], [3, 'Carol']])} viewer={1} onOpen={() => undefined} /> : null}
        <NativeVoicePanel source={fake.nv} signedIn channel="general" viewer={1} viewerName="nick" people={people} voiceAllowed channels={general} volumesKept={kept} onUnauthorized={() => undefined} onOpen={() => undefined} />
      </RosterInList.Provider>
    </BlocksProvider>
  );
  const r = render(ui(blocked));
  await settle();
  act(() => {
    const socket = sockets.at(-1);
    socket?.onOpen();
    socket?.onFrame(JSON.stringify(fake.nv.snapshot().status === 'idle' ? room(2, 3) : room(1, 2, 3)));
  });
  await settle();
  return { block: (ids: readonly number[]) => { r.rerender(ui(ids)); } };
}

const joinVoice = () => { fireEvent.click(screen.getByRole('button', { name: /Join voice/ })); };
const options = () => { fireEvent.click(screen.getByRole('button', { name: 'Voice options' })); };

describe('a join', () => {
  it('starts no helper before main has every saved volume, people not in the room included', async () => {
    const fake = new Fake(idle);
    await open(fake);
    joinVoice();
    await settle();
    expect(fake.calls).toEqual([]);
    // One click is one join, however long it waits.
    expect(screen.getByRole<HTMLButtonElement>('button', { name: /Join voice/ }).disabled).toBe(true);
    await reply(saved([2, 0], [77, 35]));
    expect(fake.calls).toEqual(['volumes 2:0 77:35', 'join']);
  });

  it('waits for them at most as long as the browser does, and says what it could not read', async () => {
    vi.useFakeTimers();
    const fake = new Fake(idle);
    await open(fake);
    // Past the page's own wait for them, which gave main none.
    await settle(readyWait);
    fake.calls.length = 0;
    joinVoice();
    await settle(readyWait - 1);
    expect(fake.calls).not.toContain('join');
    await settle(1);
    expect(fake.calls).toContain('join');
    fake.set(running());
    expect(screen.getByText(unreadWords, { selector: '[role=status]' })).toBeTruthy();
    // The answer that comes late still mutes.
    await reply(saved([2, 0]));
    await settle(handSpacing);
    expect(fake.calls.at(-1)).toBe('volumes 2:0');
    expect(screen.queryByText(unreadWords)).toBeNull();
  });

  it('goes ahead at once when the read fails, blocked people silent, and says so', async () => {
    const fake = new Fake(idle);
    await open(fake, { blocked: [3] });
    joinVoice();
    await reply({ ok: false, failure: 'network' });
    // The failure at the join is another read's than the page's own.
    await reply({ ok: false, failure: 'network' });
    await waitFor(() => { expect(fake.calls).toContain('join'); });
    expect(fake.calls[0]).toBe('volumes 3:0');
    fake.set(running());
    expect(screen.getByText(unreadWords, { selector: '[role=status]' })).toBeTruthy();
  });

  it('is not held up where main cannot hold volumes', async () => {
    const fake = new Fake(idle);
    delete (fake.nv as { setVolumes?: unknown }).setVolumes;
    await open(fake);
    joinVoice();
    await settle();
    expect(fake.calls).toEqual(['join']);
    expect(api.readVoicePreferences).not.toHaveBeenCalled();
  });
});

describe('a page opened during voice', () => {
  it('gives main nothing until the saved volumes are read, so nobody muted is heard meanwhile', async () => {
    const fake = new Fake(running());
    await open(fake);
    expect(fake.calls).toEqual([]);
    await reply(saved([2, 0]));
    expect(fake.calls).toEqual(['volumes 2:0']);
  });
});

describe('Voice options', () => {
  it('hold the browser’s own slider and Mute for me for each other person', async () => {
    const fake = new Fake(running());
    await open(fake);
    await reply(saved([3, 40]));
    options();
    const list = within(screen.getByRole('group', { name: 'Volume of each person' }));
    expect(list.getAllByRole('slider').map((s) => s.getAttribute('aria-valuetext'))).toEqual(['100%', '40%']);
    fireEvent.click(list.getByRole('button', { name: 'Mute Ada for you' }));
    expect(list.getByRole('slider', { name: 'Volume of Ada' }).getAttribute('aria-valuetext')).toBe('muted by you');
    // Carol is as she was.
    await waitFor(() => { expect(fake.calls.at(-1)).toBe('volumes 3:40 2:0'); });
    // The roster says it, in the browser's words.
    expect(within(screen.getByRole('list')).getByText('Ada').closest('li')?.textContent).toContain('muted by you');
    fireEvent.click(list.getByRole('button', { name: 'Unmute Ada' }));
    fireEvent.change(list.getByRole('slider', { name: 'Volume of Carol' }), { target: { value: '55' } });
    await waitFor(() => { expect(fake.calls.at(-1)).toBe('volumes 3:55'); });
  });

  it('are saved to the account as the browser’s are', async () => {
    vi.useFakeTimers();
    const fake = new Fake(running());
    await open(fake);
    await reply(saved([77, 35]));
    options();
    fireEvent.click(screen.getByRole('button', { name: 'Mute Ada for you' }));
    await reply({ ok: true, value: { volumes: [{ principal_id: 77, volume_percent: 35 }] }, tag: '"read"' });
    expect(api.writeVoicePreferences).toHaveBeenCalledWith({ volumes: [{ principal_id: 77, volume_percent: 35 }, { principal_id: 2, volume_percent: 0 }] }, '"read"');
  });

  it('say that a guest’s hold on this page only', async () => {
    const fake = new Fake(running());
    await open(fake, { kept: 'guest' });
    options();
    fireEvent.click(screen.getByRole('button', { name: 'Mute Ada for you' }));
    await waitFor(() => { expect(fake.calls.at(-1)).toBe('volumes 2:0'); });
    expect(screen.getAllByText(/a guest’s mutes and volumes hold on this page only/)).not.toHaveLength(0);
  });
});

describe('a block', () => {
  it('silences whatever is saved, and lifting it gives back what was', async () => {
    const fake = new Fake(running());
    const { block } = await open(fake, { blocked: [2] });
    await reply(saved([2, 60]));
    expect(fake.calls).toEqual(['volumes 2:0']);
    options();
    expect(screen.getByText('You blocked them, so they are muted here.')).toBeTruthy();
    block([]);
    await waitFor(() => { expect(fake.calls.at(-1)).toBe('volumes 2:60'); });
  });
});

describe('the channel list’s row', () => {
  it('has the same in its menu', async () => {
    const fake = new Fake(running());
    await open(fake, { list: true });
    await reply(saved());
    fireEvent.click(screen.getByRole('button', { name: 'Ada' }));
    fireEvent.click(screen.getByRole('button', { name: 'Mute Ada for you' }));
    await waitFor(() => { expect(fake.calls.at(-1)).toBe('volumes 2:0'); });
    expect(screen.getByRole('button', { name: /^Ada.*muted by you/ })).toBeTruthy();
  });
});

describe('a helper that cannot set volumes', () => {
  it.each([1, 2, 3, 5] as const)('v%i: nothing is offered, and nothing is said of a mute or of saved volumes', async (version) => {
    const fake = new Fake(running(version));
    await open(fake, { list: true });
    await reply({ ok: false, failure: 'network' });
    options();
    expect(screen.queryByText(unreadWords)).toBeNull();
    expect(screen.queryByRole('slider')).toBeNull();
    expect(screen.queryByText('Mute for me')).toBeNull();
    expect(screen.getByRole('button', { name: 'Ada' }).hasAttribute('aria-expanded')).toBe(false);
    cleanup();

    const muted = new Fake(running(version));
    await open(muted);
    await reply(saved([2, 0]));
    // Ada is heard, so the page does not say that she is muted.
    expect(document.body.textContent).not.toContain('muted by you');
    // The helper of the next join may be one that can.
    expect(muted.calls).toEqual(['volumes 2:0']);
  });
});

describe('HelperVolumes', () => {
  function rig(taken: readonly boolean[] = []) {
    vi.useFakeTimers();
    const clock: Clock = { setTimeout: (run, ms) => window.setTimeout(run, ms), clearTimeout: (h) => { window.clearTimeout(h as number); } };
    const given: string[] = [];
    let n = 0;
    const helper = new HelperVolumes((volumes) => {
      given.push(said(volumes));
      const ok = taken[n++] ?? true;
      return new Promise((resolve) => { window.setTimeout(() => { resolve(ok); }, 10); });
    }, clock);
    return { helper, given };
  }
  const at = (volume: number): ReadonlyMap<number, number> => new Map([[2, volume]]);

  it('gives nothing until it is asked, then the latest', async () => {
    const { helper, given } = rig();
    helper.apply(at(0.5));
    helper.apply(at(0));
    await vi.advanceTimersByTimeAsync(5_000);
    expect(given).toEqual([]);
    const flushed = helper.flush();
    expect(given).toEqual(['volumes 2:0']);
    await vi.advanceTimersByTimeAsync(10);
    await flushed;
  });

  it('a slider that moves gives one at a time, ten a second at most, and ends at its last place', async () => {
    const { helper, given } = rig();
    void helper.flush();
    for (let i = 0; i <= 100; i++) {
      helper.apply(at(1 - i / 100));
      await vi.advanceTimersByTimeAsync(10);
    }
    await vi.advanceTimersByTimeAsync(2 * handSpacing);
    expect(given.length).toBeLessThanOrEqual(13);
    expect(given.at(-1)).toBe('volumes 2:0');
    const before = given.length;
    await vi.advanceTimersByTimeAsync(5_000);
    expect(given).toHaveLength(before);
  });

  it('gives again what main did not take', async () => {
    const { helper, given } = rig([false, true]);
    helper.apply(at(0));
    void helper.flush();
    await vi.advanceTimersByTimeAsync(handRetry + 20);
    expect(given).toEqual(['volumes 2:0', 'volumes 2:0']);
    await vi.advanceTimersByTimeAsync(5 * handRetry);
    expect(given).toHaveLength(2);
  });

  it('gives nothing once it is held', async () => {
    const { helper, given } = rig();
    void helper.flush();
    await vi.advanceTimersByTimeAsync(5);
    helper.hold();
    helper.apply(at(0));
    await vi.advanceTimersByTimeAsync(5_000);
    expect(given).toEqual(['volumes ']);
  });
});
