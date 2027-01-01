// Mute for everyone (issue #3609): who is offered it, what the muted person and
// everybody else read, and which of it an older server gets. The panels, the
// channel list and the member list are the real ones, on a fake call and a fake
// fetch: no network, no LiveKit.
import { act, cleanup, fireEvent, render, renderHook, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from '../api';
import { ChannelList } from '../ChannelList';
import { Members, type MemberControlsProps } from '../Members';
import { ModerationScope } from '../Moderation';
import { RosterInList, usePhone, VoiceStrip } from '../phone';
import { MembersPanel } from '../agents/MembersPanel';
import type { Agents } from '../agents/useAgents';
import type { NativeVoiceHelper, NativeVoiceView } from '../platform/desktop/bridge';
import type { NativeVoice } from '../platform/types';
import type { ChannelMemberV1, ChannelV0 } from '../schema/channel';
import type { WhoAmIResponseV1 } from '../schema/principal';
import type { VoicePresence, VoicePresenceV3 } from '../schema/voice';
import type { SocketEvents } from '../state/feed';
import type { Person } from '../useLiveChannel';
import { initialVoice, VoiceClient, type VoiceState } from './connection';
import { FakeClock } from './fakes';
import { NativeVoicePanel } from './native/NativeVoicePanel';
import { channelNamed, holdFor, liftedFor, liftedLine, mutedLine, returnWithin, useMuted, useReadMutes, useRoomMutes, useServerMute } from './serverMute';
import type { VoiceControl } from './useVoice';
import { saidOverFor, VoicePanel } from './VoicePanel';

vi.mock('../phone', async (original) => ({ ...await original<typeof import('../phone')>(), usePhone: vi.fn(() => false) }));

const at = '2026-12-30T10:00:00Z';
const me = 7;
const bob = 8;
const robot = 9;
type Participant = VoicePresenceV3['rooms'][number]['participants'][number];
const person = (id: number, over: Partial<Participant> = {}): Participant => ({ principal_id: id, can_publish: true, transmitting: false, joined_at: at, ...over });
const v3 = (...participants: Participant[]): VoicePresenceV3 => ({ schema: 'conch.voice_presence.v3', channel_id: 3, configured: true, available: true, rooms: [{ participants }] });
const channel = (over: Partial<ChannelV0> = {}): ChannelV0 => ({ id: 3, name: 'game night', created_at: at, ...over });
const people = new Map<number, Person>([[me, { name: 'Ana', kind: null }], [bob, { name: 'Bob', kind: null }], [robot, { name: 'Robo', kind: 'agent' }]]);

// Who the viewer is: none of the four but the last three may remove anybody
// from voice, and only the last two could lift their own mute.
type Standing = 'member' | 'restricted operator' | 'guest who manages' | 'manager' | 'operator' | 'owner';
const whoIs = (standing: Standing): WhoAmIResponseV1 => ({
  id: me, kind: 'human', name: 'Ana', role: standing.includes('operator') || standing === 'owner' ? 'operator' : 'member',
  permissions: standing === 'operator' ? ['manage_channels'] : [], ...(standing === 'owner' ? { owner: true } : {}),
});
const manages = (standing: Standing) => standing === 'manager' || standing === 'guest who manages';
const standings: readonly (readonly [Standing, boolean, boolean])[] = [
  ['member', false, false], ['restricted operator', false, false], ['guest who manages', false, false],
  ['manager', true, false], ['operator', true, true], ['owner', true, true],
];

// ---- the server

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
let calls: string[] = [];
let muted: Set<number> | 'older server';
let refusal: (() => Response | Promise<Response>) | null = null;
beforeEach(async () => {
  calls = [];
  muted = new Set();
  refusal = null;
  vi.mocked(usePhone).mockReturnValue(false);
  vi.stubGlobal('fetch', vi.fn((path: string, init?: RequestInit) => {
    const method = init?.method ?? 'GET';
    if (path === '/v1/whoami') return Promise.resolve(json({ id: me, kind: 'human', name: 'Ana', role: 'member' }));
    if (!path.includes('/voice/')) return Promise.resolve(json({}, 500));
    calls.push(`${method} ${path}${init?.body == null ? '' : ' with a body'}`);
    if (muted === 'older server') return Promise.resolve(new Response('404 page not found\n', { status: 404 }));
    const one = /participants\/(\d+)\/mute\?channel_id=3$/.exec(path);
    if (one === null) return Promise.resolve(json({ mutes: [...muted].map((id) => ({ principal_id: id, name: `n${String(id)}`, muted_by: 1, created_at: at })) }));
    if (refusal !== null) return Promise.resolve(refusal());
    if (method === 'PUT') muted.add(Number(one[1]));
    else muted.delete(Number(one[1]));
    return Promise.resolve(new Response(null, { status: 204 }));
  }));
  expect((await api.signIn('conch_mute_test')).ok).toBe(true);
  calls = [];
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  localStorage.clear();
  sessionStorage.clear();
});
const settle = () => act(async () => { for (let i = 0; i < 20; i++) await Promise.resolve(); });
// Every request says which channel it means, by its id too (issue #3736).
const listOf = 'GET /v1/channels/game%20night/voice/mutes?channel_id=3';
const muteOf = (id: number) => `PUT /v1/channels/game%20night/voice/participants/${String(id)}/mute?channel_id=3`;
const unmuteOf = (id: number) => `DELETE /v1/channels/game%20night/voice/participants/${String(id)}/mute?channel_id=3`;

// ---- the browser's call, with the channel list beside it

const connected = (over: Partial<VoiceState> = {}): VoiceState => ({ ...initialVoice, mode: 'ptt', phase: 'connected', channel: 'game night', ...over });

function call({ standing = 'member', state = connected(), presence = v3(person(me), person(bob)), phone = false, chat = false, listed = true }: {
  readonly standing?: Standing; readonly state?: VoiceState; readonly presence?: VoicePresence; readonly phone?: boolean; readonly chat?: boolean; readonly listed?: boolean;
} = {}) {
  vi.mocked(usePhone).mockReturnValue(phone);
  const client = new VoiceClient({
    clock: new FakeClock(), random: () => 0.5, createSession: () => new Promise(() => undefined), report: () => Promise.resolve('ok'),
    newRoom: () => { throw new Error('no room in this test'); }, claimShare: () => new Promise(() => undefined), stopShare: () => Promise.resolve(),
  });
  const press = vi.spyOn(client, 'press');
  const told = vi.spyOn(client, 'setServerMuted');
  const where = channel(manages(standing) ? { manages: true } : {});
  const ui = (s: VoiceState, p: VoicePresence) => {
    const voice: VoiceControl = {
      state: s, snapshot: { kind: 'presence', presence: p }, shown: s.channel, talkKey: 'Backquote', capturing: false, secure: true,
      features: { canShare: true, chromium: true, platform: 'linux' }, client, setVolume: () => undefined, setMuted: () => undefined, volumesNote: null,
      setTalkKey: () => undefined, setReleaseDelay: () => undefined, capture: () => undefined, join: () => undefined, watchOnly: () => undefined, leave: () => undefined,
    };
    const inVoice = p.rooms.flatMap((r) => r.participants.map((x) => x.principal_id));
    const members: ChannelMemberV1[] = [{ principal_id: me, kind: 'human', name: 'Ana', created_at: at, role: 'member', can_decide: false, manages: manages(standing) }];
    return (
      <VoiceStrip.Provider value={chat ? () => undefined : null}>
        <RosterInList.Provider value={!phone && listed}>
          <ChannelList channels={[where]} selected="game night" unread={new Map()} occupancy={new Map([[3, { count: inVoice.length, people: inVoice, sharing: [] }]])} voiceNames={new Map([...people].map(([id, x]) => [id, x.name]))} viewer={me} onOpen={() => undefined} />
          <ModerationScope who={whoIs(standing)} members={members} guest={standing.startsWith('guest')}>
            <VoicePanel voice={voice} viewer={me} viewerName="Ana" people={people} viewed="game night" channels={[where]} cameraAllowed onOpen={() => undefined} />
          </ModerationScope>
        </RosterInList.Provider>
      </VoiceStrip.Provider>
    );
  };
  const { rerender, unmount } = render(ui(state, presence));
  return { client, press, told, unmount, redraw: (s: VoiceState, p: VoicePresence) => { rerender(ui(s, p)); }, voice: () => screen.getByRole('region', { name: 'Voice' }) };
}
const rows = () => within(screen.getByRole('list', { name: 'In voice in #game night' }));
const openRow = async (name: RegExp) => {
  fireEvent.click(rows().getByRole('button', { name }));
  await settle();
};
const everyone = () => screen.queryByRole('button', { name: /for everyone$/ });

describe('who is offered Mute for everyone on a name in the channel list', () => {
  it.each(standings)('%s: %s, and for themselves %s', async (standing, others, own) => {
    muted = new Set([me]);
    call({ standing, presence: v3(person(me, { server_muted: true }), person(bob)) });
    await settle();
    // The list is asked for by nobody else.
    expect(calls).toEqual(others ? [listOf] : []);
    await openRow(/^Bob/);
    expect(everyone()?.textContent).toBe(others ? 'Mute for everyone' : undefined);
    // Beside Remove from voice, and never one without the other.
    expect(screen.queryByRole('button', { name: 'Remove from voice' }) !== null).toBe(others);
    await openRow(/^Ana/);
    expect(everyone()?.textContent).toBe(own ? 'Unmute for everyone' : undefined);
  });

  it('works without joining, and mutes with one press, no question, and the same back', async () => {
    call({ standing: 'manager', state: initialVoice });
    await settle();
    await openRow(/^Bob/);
    fireEvent.click(screen.getByRole('button', { name: 'Mute for everyone' }));
    await settle();
    expect(calls).toEqual([listOf, listOf, muteOf(bob)]);
    // The menu stays, with the way back, and the row says it before presence.
    const back = screen.getByRole('button', { name: 'Unmute for everyone' });
    expect(within(screen.getByRole('group', { name: 'Bob in voice' })).getByRole('status').textContent).toBe('Bob is muted for everyone in voice.');
    fireEvent.click(back);
    await settle();
    expect(calls.at(-1)).toBe(unmuteOf(bob));
    expect(screen.getByRole('button', { name: 'Mute for everyone' })).toBeTruthy();
  });

  it.each<[string, () => Response | Promise<Response>, string]>([
    ['refused', () => json({ code: 'forbidden', message: 'this person decides about the room' }, 403), 'Bob was not muted. this person decides about the room'],
    // Another channel has the name now (issue #3736): nobody there was muted.
    ['meant for a channel whose name another one took', () => json({ code: 'channel_mismatch', message: 'the channel name now resolves to another channel' }, 409), "This channel's name changed. Bob was not muted."],
    ['out of reach', () => Promise.reject(new TypeError('offline')), 'Bob was not muted. Cannot reach the server. Try again.'],
  ])('says so when it is %s, and leaves the button as it was', async (_what, answer, line) => {
    refusal = answer;
    call({ standing: 'manager' });
    await settle();
    await openRow(/^Bob/);
    fireEvent.click(screen.getByRole('button', { name: 'Mute for everyone' }));
    await settle();
    expect(within(screen.getByRole('group', { name: 'Bob in voice' })).getByRole('status').textContent).toBe(line);
    const button = screen.getByRole('button', { name: 'Mute for everyone' });
    expect(button.getAttribute('aria-disabled')).toBeNull();
    refusal = null;
    fireEvent.click(button);
    await settle();
    expect(screen.getByRole('button', { name: 'Unmute for everyone' })).toBeTruthy();
  });

  it('is offered nowhere on an older server, which is asked once', async () => {
    muted = 'older server';
    const { unmount } = call({ standing: 'owner' });
    await settle();
    await openRow(/^Bob/);
    expect(everyone()).toBeNull();
    expect(screen.getByRole('button', { name: 'Remove from voice' })).toBeTruthy();
    await openRow(/^Ana/);
    await openRow(/^Bob/);
    expect(calls).toEqual([listOf]);
    unmount();
  });

  it('goes by the newer of the list and presence', async () => {
    const free = v3(person(me), person(bob));
    const { redraw } = call({ standing: 'manager', presence: free });
    await settle();
    // Muted by somebody else a moment ago: the list read by the menu knows,
    // and presence, which says it later, changes nothing.
    muted = new Set([bob]);
    await openRow(/^Bob/);
    expect(everyone()?.textContent).toBe('Unmute for everyone');
    redraw(connected(), v3(person(me), person(bob, { server_muted: true })));
    expect(everyone()?.textContent).toBe('Unmute for everyone');
    // Lifted by somebody else with the menu open.
    redraw(connected(), free);
    expect(everyone()?.textContent).toBe('Mute for everyone');
  });

  it('is in the phone\'s menu of a person too, with Mute for me apart from it', async () => {
    call({ standing: 'manager', phone: true });
    await settle();
    fireEvent.click(within(screen.getByRole('list', { name: '2 in voice' })).getByRole('button', { name: 'Bob' }));
    await settle();
    const sheet = within(screen.getByRole('group', { name: 'Bob in voice' }));
    expect(sheet.getAllByRole('button').map((b) => b.textContent)).toEqual(['Close', 'Mute for me', 'Mute for everyone', 'Remove from voice']);
    fireEvent.click(sheet.getByRole('button', { name: 'Mute for everyone' }));
    await settle();
    expect(calls.at(-1)).toBe(muteOf(bob));
  });
});

describe('what the others see of somebody muted by a moderator', () => {
  const moderated = v3(person(me), person(bob, { server_muted: true, muted: true }));

  it('is a shield and its words on the row, beside their own mute', () => {
    call({ presence: moderated });
    const row = rows().getByRole('button', { name: 'Bob, muted, muted by a moderator' });
    expect(row.querySelectorAll('.server-muted')).toHaveLength(1);
    expect(row.querySelectorAll('.voice-silence.muted')).toHaveLength(1);
    // Two glyphs, not one in two colours.
    const drawn = [...row.querySelectorAll('.voice-silence svg')].map((svg) => svg.innerHTML);
    expect(new Set(drawn).size).toBe(2);
  });

  it('is a word and the shield on the chip, never "sending" or "speaking"', () => {
    call({ phone: true, state: connected({ speaking: new Set([bob]) }), presence: v3(person(me), person(bob, { server_muted: true, transmitting: true })) });
    const chip = screen.getByRole('listitem', { name: 'Bob, muted by a moderator' });
    expect(within(chip).getByRole('img', { name: 'Muted by a moderator' }).textContent).toBe('mod mute');
    expect(chip.querySelector('.face .server-muted')).not.toBeNull();
    expect(chip.textContent).not.toMatch(/sending|speaking/);
    expect(chip.className).not.toMatch(/sending|speaking/);
  });

  it('is the shield and its words on the tile, with the ring gone', () => {
    call({ state: connected({ viewing: true, speaking: new Set([bob]) }), presence: moderated });
    const tile = screen.getByRole('figure', { name: 'Bob, muted by a moderator' });
    expect(tile.querySelector('.call-server-muted .words')?.textContent).toBe('muted by a moderator');
    expect(tile.closest('li')?.className).not.toContain('speaking');
    expect(screen.queryByText('speaking')).toBeNull();
  });

  it('is nothing from a server whose presence cannot say it', () => {
    const of = (id: number) => ({ principal_id: id, can_publish: true, transmitting: false, joined_at: at });
    call({ presence: { schema: 'conch.voice_presence.v2', channel_id: 3, configured: true, available: true, rooms: [{ participants: [of(me), of(bob)] }] } });
    expect(document.querySelector('.server-muted')).toBeNull();
    expect(rows().getByRole('button', { name: 'Bob' })).toBeTruthy();
  });
});

describe('what the muted person reads in the browser', () => {
  const mutedMe = v3(person(me, { server_muted: true }), person(bob));
  const line = () => document.querySelector('.voice-tx')?.textContent;
  const controls = () => within(screen.getByRole('region', { name: 'Voice' })).getAllByRole('button').map((b) => b.getAttribute('aria-label') ?? b.textContent);

  it('is the line, and a talk key that sends nothing and gives it as its reason', () => {
    const { redraw, press, told } = call({ state: connected({ talking: true, transmitting: true }) });
    const before = controls();
    expect(line()).toBe('Sending');
    // LiveKit first, then presence, then nothing else.
    redraw(connected({ listenOnly: true }), v3(person(me), person(bob)));
    expect(controls(), 'the controls between LiveKit\'s word and presence\'s').toEqual(before);
    redraw(connected({ listenOnly: true }), mutedMe);
    expect(line()).toBe(mutedLine);
    expect(told).toHaveBeenLastCalledWith(true);
    expect(controls(), 'the controls, Camera and Share screen among them').toEqual(before);
    const talk = screen.getByRole('button', { name: 'Hold to talk' });
    expect(talk.getAttribute('aria-disabled')).toBe('true');
    expect((talk as HTMLButtonElement).disabled).toBe(false);
    fireEvent.keyDown(talk, { key: ' ' });
    expect(press).toHaveBeenCalled();
    expect(document.getElementById(talk.getAttribute('aria-describedby') ?? '')?.textContent).toBe(mutedLine);
    // "Talking" stays unread, keeping its room; the other two are nowhere in the strip.
    expect(talk.className).toBe('talk');
    expect(talk.getAttribute('aria-pressed')).toBe('false');
    expect(document.querySelector('.voice-bar')?.textContent).not.toMatch(/Sending\b(?! line)|Listen only/);
    expect(rows().getByRole('button', { name: 'Ana, muted by a moderator' })).toBeTruthy();
  });

  it('never says Sending, whatever the page still holds of the press', () => {
    call({ state: connected({ talking: true, transmitting: true }), presence: mutedMe });
    expect(line()).toBe(mutedLine);
    expect(screen.getByRole('region', { name: 'Voice' }).className).not.toContain('sending');
    expect(screen.getByRole('button', { name: 'Hold to talk' }).className).toBe('talk');
  });

  it('says it can be over only once both agree, then for a moment, and until they talk', () => {
    vi.useFakeTimers();
    const { redraw, told } = call({ state: connected({ listenOnly: true }), presence: mutedMe });
    const alive = () => document.querySelector('.voice-server-said')?.textContent;
    expect(alive()).toBe(mutedLine);
    const free = v3(person(me), person(bob));
    redraw(connected({ listenOnly: true }), free);
    expect(line()).toBe(mutedLine);
    redraw(connected(), free);
    expect(line()).toBe(liftedLine);
    expect(alive()).toBe(liftedLine);
    expect(told).toHaveBeenLastCalledWith(false);
    redraw(connected({ talking: true, transmitting: true }), free);
    expect(line()).toBe('Sending');
    redraw(connected(), mutedMe);
    redraw(connected(), free);
    expect(line()).toBe(liftedLine);
    act(() => { vi.advanceTimersByTime(liftedFor); });
    expect(line()).toBe('Push to talk: not sending');
    expect(alive()).toBe('');
  });

  it('stays Listen only for somebody nobody muted, whose controls then go', () => {
    vi.useFakeTimers();
    const { redraw } = call();
    const before = controls();
    redraw(connected({ listenOnly: true }), v3(person(me), person(bob)));
    expect(line()).toBe('Listen only.');
    act(() => { vi.advanceTimersByTime(holdFor); });
    expect(line()).toBe('Listen only.');
    expect(controls()).not.toEqual(before);
    expect(screen.queryByRole('button', { name: 'Camera' })).toBeNull();
  });

  it('keeps the room of their own mute\'s way out, without offering it', () => {
    const { redraw } = call({ state: connected({ muted: true }) });
    const why = () => document.getElementById('voice-talk-why');
    const words = why()?.textContent;
    expect(document.querySelector('.voice-unsaid')).toBeNull();
    redraw(connected({ muted: true, listenOnly: true }), mutedMe);
    expect(why()?.textContent).toBe(words);
    expect(document.querySelector('.voice-unsaid')?.textContent).toBe('Unmute to talk.');
    expect(line()).toBe(mutedLine);
  });

  it('is over the phone\'s strip for a moment, and again on a press of Talk', () => {
    vi.useFakeTimers();
    const { redraw } = call({ phone: true, chat: true });
    const over = () => document.querySelector('.strip-said')?.textContent;
    const state = () => screen.getByRole('button', { name: /in game night|#game night/ });
    expect(over()).toBeUndefined();
    redraw(connected({ listenOnly: true }), mutedMe);
    expect(over()).toBe(mutedLine);
    expect(state().querySelector('.voice-open-sending')?.textContent).toBe('Muted');
    act(() => { vi.advanceTimersByTime(saidOverFor); });
    expect(over()).toBeUndefined();
    fireEvent.pointerDown(Object.assign(screen.getByRole('button', { name: 'Hold to talk' }), { setPointerCapture: () => undefined }), { pointerId: 1 });
    expect(over()).toBe(mutedLine);
    redraw(connected(), v3(person(me), person(bob)));
    expect(over()).toBe(liftedLine);
    expect(state().className).not.toContain('server-muted');
  });
});

describe('the mute as the page follows it', () => {
  const start = { room: 'a' as string | null, muted: false as boolean | null | undefined, closed: false as boolean | null, talking: false };
  const says = (steps: readonly Partial<typeof start>[]) => {
    const { result, rerender } = renderHook((p: typeof start) => useServerMute(p), { initialProps: start });
    let now = start;
    return steps.map((step) => {
      now = { ...now, ...step };
      rerender(now);
      return result.current.says;
    });
  };

  it.each<[string, readonly Partial<typeof start>[], readonly ('muted' | 'lifted' | null)[]]>([
    ['presence before LiveKit, both ways', [{ muted: true }, { closed: true }, { muted: false }, { closed: false }], ['muted', 'muted', 'muted', 'lifted']],
    ['LiveKit before presence, both ways', [{ closed: true }, { muted: true }, { closed: false }, { muted: false }], [null, 'muted', 'muted', 'lifted']],
    ['a reconnect while muted', [{ muted: true, closed: true }, { closed: null, muted: null }, { closed: true, muted: true }], ['muted', 'muted', 'muted']],
    ['leaving while muted', [{ muted: true, closed: true }, { room: null, muted: null, closed: null }, { room: 'a', closed: false }], ['muted', null, null]],
    ['another channel', [{ muted: true, closed: true }, { room: 'b', muted: null, closed: false }], ['muted', null]],
    ['muted again at once', [{ muted: true }, { muted: false }, { muted: true }], ['muted', 'lifted', 'muted']],
    ['a server that cannot say', [{ muted: undefined, closed: true }, { closed: false }], [null, null]],
  ])('%s', (_what, steps, want) => { expect(says(steps)).toEqual(want); });

  it('lets go of a mute that ended while something else keeps the microphone', () => {
    vi.useFakeTimers();
    const { result, rerender } = renderHook((p: typeof start) => useServerMute(p), { initialProps: { ...start, muted: true, closed: true } });
    rerender({ ...start, muted: false, closed: true });
    expect(result.current.says).toBe('muted');
    act(() => { vi.advanceTimersByTime(returnWithin); });
    expect(result.current.says).toBeNull();
  });

  it.each([['taken away', false, undefined], ['a join without it, not listed yet', null, null]] as const)('waits a moment for presence: %s', (_what, first, listed) => {
    vi.useFakeTimers();
    const { result, rerender } = renderHook((p: typeof start) => useServerMute(p), { initialProps: { ...start, closed: first as boolean | null, muted: listed === undefined ? false : listed } });
    rerender({ ...start, closed: true, muted: listed === undefined ? false : listed });
    expect(result.current.hold).toBe(true);
    act(() => { vi.advanceTimersByTime(holdFor); });
    expect(result.current.hold).toBe(false);
  });
});

describe('the desktop app', () => {
  const helper = (over: Partial<NativeVoiceHelper> = {}): NativeVoiceView => ({ status: 'running', generation: 1, channel: 'game night', retryable: false, helper: { version: 6, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt: 'ready', ...over } });
  function app(standing: Standing = 'member') {
    let view = helper();
    let events: SocketEvents | undefined;
    const listeners = new Set<() => void>();
    vi.spyOn(api, 'openVoiceSocket').mockImplementation((_channel, e) => { events = e; return Promise.resolve({ ok: true, value: { close: () => undefined } }); });
    vi.spyOn(api, 'getVoicePresence').mockResolvedValue({ ok: false, failure: 'network' });
    vi.spyOn(api, 'reportVoicePresenceState').mockResolvedValue('done');
    const ok = () => Promise.resolve({ ok: true } as const);
    const done = () => Promise.resolve({ ok: true, view } as const);
    const source: NativeVoice = {
      snapshot: () => view, subscribe: (l) => { listeners.add(l); return () => { listeners.delete(l); }; }, join: done, leave: done, retry: done,
      setMute: ok, setDeafen: ok, setDevices: ok, setTalkMode: ok, saveDevice: ok, devices: () => Promise.resolve({ ok: false, error: 'unsupported' }),
    };
    const where = channel(manages(standing) ? { manages: true } : {});
    render(
      <RosterInList.Provider value>
        <ChannelList channels={[where]} selected="game night" unread={new Map()} occupancy={new Map([[3, { count: 2, people: [me, bob], sharing: [] }]])} voiceNames={new Map([[me, 'Ana'], [bob, 'Bob']])} viewer={me} onOpen={() => undefined} />
        <ModerationScope who={whoIs(standing)} members={[{ principal_id: me, kind: 'human', name: 'Ana', created_at: at, role: 'member', can_decide: false, manages: manages(standing) }]} guest={standing.startsWith('guest')}>
          <NativeVoicePanel source={source} signedIn channel="game night" viewer={me} viewerName="Ana" people={people} voiceAllowed channels={[where]} onUnauthorized={() => undefined} onOpen={() => undefined} />
        </ModerationScope>
      </RosterInList.Provider>,
    );
    return {
      frame: (p: VoicePresence) => { act(() => { events?.onOpen(); events?.onFrame(JSON.stringify(p)); }); },
      helper: (over: Partial<NativeVoiceHelper>) => { view = helper(over); act(() => { for (const l of listeners) l(); }); },
      line: () => document.querySelector('.voice-sub')?.textContent,
    };
  }

  it('says the browser\'s words from the helper\'s and presence\'s, and never TALKING', async () => {
    const t = app();
    await settle();
    t.frame(v3(person(me), person(bob)));
    t.helper({ transmitting: true });
    expect(t.line()).toBe('TALKING');
    t.frame(v3(person(me, { server_muted: true }), person(bob)));
    expect(t.line()).toBe(mutedLine);
    expect(screen.getByRole('region', { name: 'Voice' }).className).not.toContain('sending');
    // The helper's own word for the same would be "listen only".
    t.helper({ blocked: ['no_publish_grant'] });
    expect(t.line()).toBe(mutedLine);
    // Their own mute beside it changes nothing of the line.
    t.helper({ blocked: ['no_publish_grant', 'muted'], muted: true });
    expect(t.line()).toBe(mutedLine);
    expect(rows().getByRole('button', { name: 'Ana, muted, muted by a moderator' })).toBeTruthy();
    t.frame(v3(person(me), person(bob)));
    expect(t.line()).toBe(mutedLine);
    t.helper({ muted: true });
    expect(t.line()).toBe(`${liftedLine} Muted.`);
    t.helper({});
    expect(t.line()).toBe(liftedLine);
    t.helper({ transmitting: true });
    expect(t.line()).toBe('TALKING');
    t.helper({});
    expect(t.line()).toBe('mic on · hold your talk key to talk');
  });

  it.each(standings)('%s is offered the same as in the browser: %s, %s', async (standing, others, own) => {
    muted = new Set([me]);
    const t = app(standing);
    await settle();
    t.frame(v3(person(me, { server_muted: true }), person(bob)));
    await settle();
    await openRow(/^Bob/);
    expect(everyone()?.textContent).toBe(others ? 'Mute for everyone' : undefined);
    expect(screen.queryByRole('button', { name: 'Remove from voice' }) !== null).toBe(others);
    // A member's own row has nothing to open.
    if (!others) return;
    await openRow(/^Ana/);
    expect(everyone()?.textContent).toBe(own ? 'Unmute for everyone' : undefined);
  });
});

describe('the member list', () => {
  const member = (id: number, name: string, over: Partial<ChannelMemberV1> = {}): ChannelMemberV1 => ({ principal_id: id, kind: 'human', name, created_at: at, role: 'member', can_decide: false, ...over });
  const entry = (id: number, name: string) => ({ id, name, kind: 'human' as const, sessions: [], live: 0, state: 'offline' as const, status: 'offline' as const });
  const controls = (standing: Standing): MemberControlsProps => ({
    viewer: { ...whoIs(standing), guest: standing.startsWith('guest') }, channel: channel(manages(standing) ? { manages: true } : {}), channels: [],
    members: [member(me, 'Ana'), member(bob, 'Bob'), member(robot, 'Robo', { kind: 'agent' })], refreshMembers: () => undefined, onUnauthorized: () => undefined,
  });
  const list = (standing: Standing) => render(<Members {...controls(standing)} people={[entry(me, 'Ana'), entry(bob, 'Bob')]} />);
  const menuOf = async (name: string): Promise<readonly (string | null)[]> => {
    const open = screen.queryByRole('button', { name: `Actions for ${name}` });
    if (open === null) return [];
    fireEvent.click(open);
    await settle();
    return screen.queryAllByRole('menuitem').map((i) => i.textContent);
  };

  it.each(standings)('%s is offered it for somebody who is not in voice: %s, and for their own mute: %s', async (standing, others, own) => {
    muted = new Set([bob, me]);
    list(standing);
    await settle();
    expect(calls).toEqual(others ? [listOf] : []);
    // The mark is for whoever may mute: nobody else is told of a person outside the call.
    expect(screen.queryAllByRole('img', { name: 'Muted by a moderator' })).toHaveLength(others ? 2 : 0);
    const items = await menuOf('Bob');
    expect(items.includes('Unmute for everyone')).toBe(others);
    if (others) {
      expect(items.indexOf('Unmute for everyone')).toBe(items.indexOf('Remove from voice') + 1);
      fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });
    }
    expect((await menuOf('Ana')).includes('Unmute for everyone')).toBe(own);
  });

  it('mutes without a question, says so, and says why when it could not', async () => {
    list('manager');
    await settle();
    await menuOf('Bob');
    fireEvent.click(screen.getByRole('menuitem', { name: 'Mute for everyone' }));
    await settle();
    // Read as the list opened and again as the menu did, then the one write.
    expect(calls).toEqual([listOf, listOf, muteOf(bob)]);
    expect(screen.getByText('Bob is muted for everyone in voice.')).toBeTruthy();
    expect(screen.getAllByRole('img', { name: 'Muted by a moderator' })).toHaveLength(1);
    refusal = () => json({ code: 'voice_unavailable', message: 'voice is temporarily unavailable; retry' }, 503);
    await menuOf('Bob');
    fireEvent.click(screen.getByRole('menuitem', { name: 'Unmute for everyone' }));
    await settle();
    expect(screen.getByText('Bob was not unmuted. voice is temporarily unavailable; retry')).toBeTruthy();
    expect((await menuOf('Bob')).includes('Unmute for everyone')).toBe(true);
  });

  it('offers it for an agent, which Remove from voice is not', async () => {
    const agents = {
      members: controls('manager').members, state: { roster: [], runs: { loaded: true, loading: false, note: null, list: [] }, sessionRuns: {}, link: 'live', channelId: 3 },
      session: { phase: 'ready' }, loadRuns: () => undefined, refreshMembers: () => undefined,
    } as unknown as Agents;
    render(<MembersPanel agents={agents} now={0} approvals={undefined} lastPosts={undefined} controls={controls('manager')} />);
    await settle();
    const items = await menuOf('Robo');
    expect(items).toContain('Mute for everyone');
    expect(items).not.toContain('Remove from voice');
  });

  it('has neither button nor mark on an older server, and does not ask it again', async () => {
    muted = 'older server';
    list('owner');
    await settle();
    expect((await menuOf('Bob')).some((i) => i?.includes('for everyone') === true)).toBe(false);
    expect(document.querySelector('.server-muted')).toBeNull();
    expect(calls).toEqual([listOf]);
  });

  it('agrees with the call: presence is newer than the list, and its last word stays when they leave', async () => {
    muted = new Set([bob]);
    const t = call({ standing: 'manager', presence: v3(person(me), person(bob, { server_muted: true })) });
    list('manager');
    await settle();
    const marked = () => within(screen.getByRole('list', { name: /^Offline/ })).queryAllByRole('img', { name: 'Muted by a moderator' }).length;
    expect(marked()).toBe(1);
    t.redraw(connected(), v3(person(me), person(bob)));
    expect(marked()).toBe(0);
    t.redraw(connected(), v3(person(me), person(bob, { server_muted: true })));
    t.redraw(connected(), v3(person(me)));
    expect(marked()).toBe(1);
  });
});

describe('the list of the muted', () => {
  it('is read to its last page', async () => {
    const pages = [{ mutes: [{ principal_id: 5, name: 'a', muted_by: 1, created_at: at }], next_after: 5 }, { mutes: [{ principal_id: 6, name: 'b', muted_by: 1, created_at: at }] }];
    const asked: string[] = [];
    vi.stubGlobal('fetch', vi.fn((path: string) => { asked.push(path); return Promise.resolve(json(pages.shift())); }));
    expect(await api.listVoiceMutes('game night')).toEqual({ ok: true, value: [5, 6] });
    expect(asked).toEqual(['/v1/channels/game%20night/voice/mutes', '/v1/channels/game%20night/voice/mutes?after=5']);
    pages.push({ mutes: [{ principal_id: 5, name: 'a', muted_by: 1, created_at: at }], next_after: 5 }, { mutes: [{ principal_id: 6, name: 'b', muted_by: 1, created_at: at }] });
    asked.length = 0;
    expect(await api.listVoiceMutes({ name: 'game night', id: 3 })).toEqual({ ok: true, value: [5, 6] });
    expect(asked).toEqual(['/v1/channels/game%20night/voice/mutes?channel_id=3', '/v1/channels/game%20night/voice/mutes?after=5&channel_id=3']);
  });

  // What the page knows of one channel is never said of another that took its
  // name, and goes with the channel to its new one (issue #3736).
  const known = (first: { readonly name: string; readonly id: number | null }) => renderHook(({ name, id }) => {
    const channel = channelNamed(name, id);
    useReadMutes(channel, true);
    return useMuted(channel, bob);
  }, { initialProps: first });

  it('stays with the channel when its name goes to another one', async () => {
    const ids: Record<string, number> = { ops: 3 };
    const asked: string[] = [];
    vi.stubGlobal('fetch', vi.fn((path: string) => {
      asked.push(path);
      const [, name = '', id = ''] = /channels\/([^/]+)\/voice\/mutes\?channel_id=(\d+)$/.exec(path) ?? [];
      if (ids[name] !== Number(id)) return Promise.resolve(json({ code: 'channel_mismatch', message: 'another channel' }, 409));
      return Promise.resolve(json({ mutes: id === '3' ? [{ principal_id: bob, name: 'b', muted_by: 1, created_at: at }] : [] }));
    }));
    const { result, rerender } = known({ name: 'ops', id: 3 });
    await settle();
    expect(result.current).toBe(true);
    ids['ops'] = 4;
    ids['ops-old'] = 3;
    // The other channel, under the name: nothing is said before its own list is read.
    rerender({ name: 'ops', id: 4 });
    expect(result.current).toBeNull();
    await settle();
    expect(result.current).toBe(false);
    // The same channel, under its new name: known at once.
    rerender({ name: 'ops-old', id: 3 });
    expect(result.current).toBe(true);
    await settle();
    expect(result.current).toBe(true);
    expect(asked).toEqual([
      '/v1/channels/ops/voice/mutes?channel_id=3', '/v1/channels/ops/voice/mutes?channel_id=4', '/v1/channels/ops-old/voice/mutes?channel_id=3',
    ]);
  });

  it('is read by the new name although the read by the old one is still under way', async () => {
    const answers = new Map<string, (r: Response) => void>();
    vi.stubGlobal('fetch', vi.fn((path: string) => new Promise<Response>((resolve) => { answers.set(path, resolve); })));
    const { result, rerender } = known({ name: 'ops', id: 3 });
    await settle();
    rerender({ name: 'ops-old', id: 3 });
    await settle();
    expect([...answers.keys()]).toEqual(['/v1/channels/ops/voice/mutes?channel_id=3', '/v1/channels/ops-old/voice/mutes?channel_id=3']);
    answers.get('/v1/channels/ops-old/voice/mutes?channel_id=3')?.(json({ mutes: [{ principal_id: bob, name: 'b', muted_by: 1, created_at: at }] }));
    await settle();
    expect(result.current).toBe(true);
    answers.get('/v1/channels/ops/voice/mutes?channel_id=3')?.(json({ code: 'channel_mismatch', message: 'another channel' }, 409));
    await settle();
    expect(result.current).toBe(true);
  });

  it('offers nothing while the name is another channel\'s, or without an id, for which nothing is asked', async () => {
    const asked: string[] = [];
    vi.stubGlobal('fetch', vi.fn((path: string) => { asked.push(path); return Promise.resolve(json({ code: 'channel_mismatch', message: 'another channel' }, 409)); }));
    const { result, rerender } = known({ name: 'ops', id: null });
    await settle();
    expect(asked).toEqual([]);
    expect(result.current).toBeNull();
    rerender({ name: 'ops', id: 3 });
    await settle();
    expect(asked).toHaveLength(1);
    expect(result.current).toBeNull();
  });

  it('takes presence\'s word for the room\'s own channel only, whatever the name', async () => {
    const { result, rerender } = renderHook(({ on }) => {
      useReadMutes({ name: 'ops', id: 3 }, true);
      useReadMutes({ name: 'ops', id: 4 }, true);
      useRoomMutes(3, new Map([[bob, on]]));
      return [useMuted({ name: 'ops', id: 3 }, bob), useMuted({ name: 'ops', id: 4 }, bob)];
    }, { initialProps: { on: false } });
    await settle();
    expect(result.current).toEqual([false, false]);
    rerender({ on: true });
    expect(result.current).toEqual([true, false]);
  });
});
