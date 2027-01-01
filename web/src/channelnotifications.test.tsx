// A channel's own notification level and a mute that ends (issue #1831): the
// browser's rule in useNotifications, the ⋯ menu's Notifications panel in the
// channel list, and the list in Settings. The rule itself is held to the
// golden table by notificationLevels.golden.test.ts.
import { act, cleanup, fireEvent, render, renderHook, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from './api';
import { ChannelList, type ChannelNotificationControls } from './ChannelList';
import { muteEnd } from './ChannelNotificationMenu';
import { NotificationSettings } from './NotificationSettings';
import { useNotifications, type ChannelSettingsFailure, type NotificationAlert } from './useNotifications';
import { later } from './dm/testkit';
import { noFrames } from './useFrames';
import type { ChannelNotificationsV1 } from './schema/generated';
import type { ChannelV0 } from './schema/channel';
import type { MessageV2 } from './schema/message';
import { sounds } from './sounds';

const at = '2026-12-09T12:00:00.000Z';
const channels: ChannelV0[] = [
  { id: 7, name: 'general', created_at: at },
  { id: 8, name: 'random', created_at: at },
];
const message = (id: number, body = 'hello', channel = 7, created = at): MessageV2 => ({
  schema: 'conch.message.v2', id, channel_id: channel, author_id: 3, created_at: created, body,
});
const channelAlerts = (alerts: readonly NotificationAlert[]) => alerts.filter((alert) => 'message' in alert);
const quiet: ChannelNotificationsV1 = { channel_id: 7, level: 'off', muted: false };
const loud: ChannelNotificationsV1 = { channel_id: 7, level: 'all', muted: false };
const listing = (...settings: ChannelNotificationsV1[]) => ({ ok: true as const, value: { channels: settings, limit: 1000 } });

function focusPage() {
  return act(() => {
    window.dispatchEvent(new Event('focus'));
    return Promise.resolve();
  });
}

function changeVisibility() {
  return act(() => {
    document.dispatchEvent(new Event('visibilitychange'));
    return Promise.resolve();
  });
}
type ListResult = Awaited<ReturnType<typeof api.listChannelNotifications>>;

function signal(value: unknown, origin = props().origin, account = 2) {
  window.dispatchEvent(new StorageEvent('storage', {
    key: `conch.web.tab.channel-notifications.v1.${JSON.stringify([origin, account])}`,
    newValue: JSON.stringify(value), storageArea: window.localStorage,
  }));
}

type Props = Parameters<typeof useNotifications>[0];
const props = (): Props => ({
  signedIn: true,
  origin: 'https://one.example',
  principal: { id: 2, name: 'ada' },
  channels,
  loaded: true,
  eventsLive: true,
  frames: noFrames,
  onOpen: vi.fn(),
});

function listed(...settings: ChannelNotificationsV1[]) {
  return vi.spyOn(api, 'listChannelNotifications').mockResolvedValue(listing(...settings));
}

beforeEach(() => {
  window.localStorage.clear();
  vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [] });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe('the browser decides by the channel rule', () => {
  async function hook(...settings: ChannelNotificationsV1[]) {
    const list = listed(...settings);
    const view = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    await waitFor(() => { expect(list).toHaveBeenCalled(); });
    await act(async () => { await Promise.resolve(); });
    const emit = (m: MessageV2) => { view.rerender({ ...props(), frames: [{ kind: 'message', message: m }] }); };
    return { ...view, emit };
  }

  it('a channel on All alerts under a global Off, and only that channel', async () => {
    const { result, emit } = await hook({ channel_id: 7, level: 'all', muted: false });
    emit(message(1, 'hello', 8));
    expect(result.current.alerts).toHaveLength(0);
    emit(message(2, 'hello', 7));
    expect(channelAlerts(result.current.alerts).map((a) => a.message.id)).toEqual([2]);
  });

  it('a channel on None never alerts under a global All, not even for a mention', async () => {
    const { result, emit } = await hook({ channel_id: 7, level: 'off', muted: false });
    act(() => { result.current.setPolicy('all'); });
    emit(message(1, 'hello @ada', 7));
    expect(result.current.alerts).toHaveLength(0);
    emit(message(2, 'hello', 8));
    expect(result.current.alerts).toHaveLength(1);
  });

  it('a channel on Mentions alerts for a mention only', async () => {
    const { result, emit } = await hook({ channel_id: 7, level: 'mentions', muted: false });
    act(() => { result.current.setPolicy('all'); });
    emit(message(1, 'hello', 7));
    expect(result.current.alerts).toHaveLength(0);
    emit(message(2, 'hello @ada', 7));
    expect(channelAlerts(result.current.alerts).map((a) => a.mention)).toEqual([true]);
  });

  it('a timed mute is judged at the post time the server stamped, not the browser clock', async () => {
    const { result, emit } = await hook({ channel_id: 7, level: 'all', muted: true, muted_until: '2026-12-09T13:00:00.000Z' });
    emit(message(1, 'hello', 7, '2026-12-09T12:59:59.999Z'));
    expect(result.current.alerts).toHaveLength(0);
    emit(message(2, 'hello', 7, '2026-12-09T13:00:00.000Z'));
    expect(channelAlerts(result.current.alerts).map((a) => a.message.id)).toEqual([2]);
  });

  it('the legacy mute of Settings wins over a channel on All', async () => {
    const { result, emit } = await hook({ channel_id: 7, level: 'all', muted: false });
    act(() => { result.current.toggleMute(7); });
    emit(message(1, 'hello @ada', 7));
    expect(result.current.alerts).toHaveLength(0);
  });

  it('a menu choice is sent to the server and applied from its answer', async () => {
    const { result, emit } = await hook();
    const patch = vi.spyOn(api, 'patchChannelNotifications').mockResolvedValue({ ok: true, value: { channel_id: 7, level: 'all', muted: false } });
    let failure: unknown = 'unset';
    await act(async () => { failure = await result.current.setChannelLevel(7, 'all'); });
    expect(failure).toBeNull();
    expect(patch).toHaveBeenCalledWith(7, { level: 'all' });
    emit(message(1, 'hello', 7));
    expect(result.current.alerts).toHaveLength(1);
    // A mute from the menu clears what the channel already shows.
    patch.mockResolvedValue({ ok: true, value: { channel_id: 7, level: 'all', muted: true } });
    await act(async () => { await result.current.muteChannel(7, 'indefinite'); });
    expect(patch).toHaveBeenLastCalledWith(7, { mute: 'indefinite' });
    expect(result.current.alerts).toHaveLength(0);
    expect(result.current.channelSettings.get(7)?.muted).toBe(true);
    // Clearing returns it to the defaults.
    vi.spyOn(api, 'clearChannelNotifications').mockResolvedValue({ ok: true, value: null });
    await act(async () => { await result.current.clearChannelSettings(7); });
    expect(result.current.channelSettings.has(7)).toBe(false);
  });

  it('a refused write changes nothing and says why', async () => {
    const { result } = await hook();
    vi.spyOn(api, 'patchChannelNotifications').mockResolvedValue({ ok: false, failure: 'invalid', code: 'channel_notifications_limit_reached' });
    let failure: unknown = null;
    await act(async () => { failure = await result.current.setChannelLevel(7, 'all'); });
    expect(failure).toBe('limit');
    expect(result.current.channelSettings.size).toBe(0);
  });

  it('a guest or an agent reads no channel settings', async () => {
    const list = listed();
    renderHook((p: Props) => useNotifications(p), { initialProps: { ...props(), channelSettingsAllowed: false } });
    await act(async () => { await Promise.resolve(); });
    expect(list).not.toHaveBeenCalled();
  });

  function startup(overrides: Partial<Props> = {}) {
    vi.useFakeTimers();
    vi.spyOn(api, 'guardSignIn').mockReturnValue(() => true);
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
    const play = vi.spyOn(sounds, 'play').mockImplementation(() => undefined);
    const base = { ...props(), ...overrides };
    api.writeNotificationPreferences(base.origin, 2, { policy: 'mentions', muted: [], native: false });
    const view = renderHook((p: Props) => useNotifications(p), { initialProps: base });
    const emit = (...messages: MessageV2[]) => {
      view.rerender({ ...base, frames: messages.map((m) => ({ kind: 'message', message: m })) });
    };
    const ids = () => channelAlerts(view.result.current.alerts).map((a) => a.message.id);
    return { ...view, emit, ids, play };
  }

  it('honors Retry-After in the background and only alerts for the unmuted channel', async () => {
    const list = listed({ ...quiet, muted: true }).mockResolvedValueOnce({
      ok: false, failure: 'invalid', status: 429, retryAfter: 1,
    });
    const { emit, ids, play } = startup();
    emit(message(1, 'hi @ada', 8), message(2, 'hi @ada'));
    await act(() => vi.advanceTimersByTimeAsync(999));
    expect(list).toHaveBeenCalledTimes(1);
    expect(ids()).toEqual([]);
    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(list).toHaveBeenCalledTimes(2);
    expect(ids()).toEqual([1]);
    emit(message(1, 'hi @ada', 8), message(2, 'hi @ada'));
    expect(ids()).toEqual([1]);
    expect(play.mock.calls).toEqual([['message']]);
  });

  it('releases at two seconds by the general choice when the read never answers', async () => {
    listed().mockReturnValue(later<ListResult>().promise);
    const { emit, ids, rerender } = startup({ waitingForBlocks: true });
    emit(message(1, 'hi @ada'), message(2, 'plain'));
    await act(() => vi.advanceTimersByTimeAsync(1_000));
    rerender(props());
    await act(() => vi.advanceTimersByTimeAsync(999));
    expect(ids()).toEqual([]);
    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(ids()).toEqual([1]);
  });

  it('backs off after failures without a Retry-After', async () => {
    vi.spyOn(Math, 'random').mockReturnValue(0.5);
    const list = listed()
      .mockResolvedValueOnce({ ok: false, failure: 'network' })
      .mockResolvedValueOnce({ ok: false, failure: 'invalid', status: 503 });
    startup();
    await act(() => vi.advanceTimersByTimeAsync(749));
    expect(list).toHaveBeenCalledTimes(1);
    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(list).toHaveBeenCalledTimes(2);
    await act(() => vi.advanceTimersByTimeAsync(1_499));
    expect(list).toHaveBeenCalledTimes(2);
    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(list).toHaveBeenCalledTimes(3);
  });

  it.each([403, 404])('settles on the general choice after a %i without asking again', async (status) => {
    const list = listed().mockResolvedValue({ ok: false, failure: 'invalid', status });
    const { emit, ids } = startup();
    emit(message(1, 'hi @ada'));
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(ids()).toEqual([1]);
    await act(() => vi.advanceTimersByTimeAsync(60_000));
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible');
    await focusPage();
    expect(list).toHaveBeenCalledTimes(1);
  });

  it('honors a pending choice at release and clears a late mute from the alerts', async () => {
    const read = later<ListResult>();
    listed().mockReturnValue(read.promise);
    const save = later<api.InviteResult<ChannelNotificationsV1>>();
    vi.spyOn(api, 'patchChannelNotifications').mockReturnValue(save.promise);
    const { emit, ids, result } = startup();
    act(() => { void result.current.setChannelLevel(7, 'off'); });
    emit(message(1, 'hi @ada'), message(2, 'hi @ada', 8));
    await act(() => vi.advanceTimersByTimeAsync(2_000));
    expect(ids()).toEqual([2]);
    expect(result.current.isChannelSettingKnown(7)).toBe(false);
    await act(() => {
      read.resolve(listing(loud, { ...quiet, channel_id: 8 }));
      return read.promise;
    });
    expect(ids()).toEqual([]);
    expect(result.current.isChannelSettingKnown(7)).toBe(false);
    await act(() => {
      save.resolve({ ok: true, value: quiet });
      return save.promise;
    });
    expect(result.current.channelSettings.get(7)).toEqual(quiet);
  });

  it('releases a live message and mention together once with one sound', async () => {
    const read = later<ListResult>();
    listed().mockReturnValue(read.promise);
    const { emit, ids, play, result } = startup();
    act(() => { result.current.setPolicy('all'); });
    emit(message(1, 'plain'));
    emit(message(2, 'hi @ada'));
    expect(ids()).toEqual([]);
    await act(() => {
      read.resolve(listing());
      return read.promise;
    });
    expect(ids()).toEqual([1, 2]);
    emit(message(1, 'plain'), message(2, 'hi @ada'));
    expect(ids()).toEqual([1, 2]);
    expect(play.mock.calls).toEqual([['message']]);
  });

  it('refreshes only in front, with one read at a time and a pause on rate limit', async () => {
    let now = Date.now();
    vi.spyOn(Date, 'now').mockImplementation(() => now);
    const visible = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible');
    const { result, emit } = await hook(quiet);
    const list = vi.mocked(api.listChannelNotifications);
    const pending = later<ListResult>();
    list.mockReturnValueOnce(pending.promise).mockResolvedValue(listing(loud));
    act(() => { result.current.setPolicy('all'); });

    await focusPage();
    expect(list).toHaveBeenCalledTimes(1);
    now += 10_000;
    visible.mockReturnValue('hidden');
    await changeVisibility();
    expect(list).toHaveBeenCalledTimes(1);
    visible.mockReturnValue('visible');
    await changeVisibility();
    expect(list).toHaveBeenCalledTimes(2);
    now += 15_000;
    await focusPage();
    expect(list).toHaveBeenCalledTimes(2);
    await act(async () => {
      pending.resolve({ ok: false, failure: 'invalid', status: 429, retryAfter: 42 });
      await pending.promise;
    });
    emit(message(1, 'still quiet'));
    expect(result.current.alerts).toHaveLength(0);
    now += 41_000;
    await focusPage();
    expect(list).toHaveBeenCalledTimes(2);
    now += 1_000;
    await focusPage();
    expect(list).toHaveBeenCalledTimes(3);
    emit(message(2, 'now loud'));
    expect(channelAlerts(result.current.alerts).map((a) => a.message.id)).toEqual([2]);
  });

  it('keeps a channel write and a tab update ahead of an older read', async () => {
    const read = later<ListResult>();
    listed().mockReturnValueOnce(read.promise);
    const save = later<api.InviteResult<ChannelNotificationsV1>>();
    vi.spyOn(api, 'patchChannelNotifications').mockReturnValue(save.promise);
    const view = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    let written: ReturnType<typeof view.result.current.setChannelLevel>;
    act(() => {
      written = view.result.current.setChannelLevel(7, 'off');
      signal({ channel_id: 8, level: 'default', muted: false });
    });
    await act(async () => {
      read.resolve(listing(loud, { ...quiet, channel_id: 8 }));
      await read.promise;
    });
    expect(view.result.current.channelSettings.has(7)).toBe(false);
    expect(view.result.current.channelSettings.has(8)).toBe(false);
    await act(async () => {
      save.resolve({ ok: true, value: quiet });
      await written;
    });
    expect(view.result.current.channelSettings.get(7)).toEqual(quiet);
  });

  it('ignores malformed or foreign settings and drops pending answers on sign-out', async () => {
    const { result, rerender } = await hook(loud);
    act(() => {
      signal(quiet, 'https://other.example');
      signal(quiet, props().origin, 3);
      signal({ ...quiet, channel_id: 0 });
      signal({ ...quiet, muted: 'yes' });
    });
    expect(result.current.channelSettings.get(7)).toEqual(loud);
    expect(result.current.channelSettings.size).toBe(1);
    const save = later<api.InviteResult<ChannelNotificationsV1>>();
    vi.spyOn(api, 'patchChannelNotifications').mockReturnValue(save.promise);
    act(() => { void result.current.setChannelLevel(7, 'mentions'); });
    act(() => { signal(quiet); });
    expect(result.current.channelSettings.get(7)).toEqual(quiet);
    rerender({ ...props(), signedIn: false });
    await act(async () => {
      save.resolve({ ok: true, value: { ...quiet, level: 'mentions' } });
      signal(loud);
      await save.promise;
    });
    expect(result.current.channelSettings.size).toBe(0);
  });
});

describe('the ⋯ menu offers the channel’s notifications', () => {
  function controls(settings: ReadonlyMap<number, ChannelNotificationsV1>, legacy: ReadonlySet<number> = new Set()): ChannelNotificationControls & {
    onLevel: ReturnType<typeof vi.fn>;
    onMute: ReturnType<typeof vi.fn>;
  } {
    return {
      policy: 'mentions',
      legacyMuted: legacy,
      settings,
      isKnown: () => true,
      onLevel: vi.fn(() => Promise.resolve(null)),
      onMute: vi.fn(() => Promise.resolve(null)),
    };
  }

  function open(name: string) {
    fireEvent.click(screen.getByRole('button', { name: `Actions for ${name}` }));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Notifications…' }));
    return screen.getByRole('group', { name: `Notifications for ${name}` });
  }

  it('chooses a level and a mute length, and says what Default follows', async () => {
    const c = controls(new Map());
    render(<ChannelList channels={channels} selected="general" unread={new Map()} onOpen={() => undefined} notifications={c} />);
    const panel = open('general');
    const levels = within(panel).getAllByRole('radio').map((radio) => radio.closest('label')?.textContent);
    expect(levels).toEqual(['Default (mentions only)', 'All messages', 'Mentions only', 'None']);
    expect(within(panel).getByRole<HTMLInputElement>('radio', { name: 'Default (mentions only)' }).checked).toBe(true);
    expect(document.activeElement).toBe(within(panel).getByRole('radio', { name: 'Default (mentions only)' }));
    fireEvent.click(within(panel).getByRole('radio', { name: 'None' }));
    await waitFor(() => { expect(c.onLevel).toHaveBeenCalledWith(7, 'off'); });
    const lengths = within(panel).getAllByRole('button').map((b) => b.textContent);
    expect(lengths).toEqual(['For 15 minutes', 'For 1 hour', 'For 3 hours', 'For 8 hours', 'For 24 hours', 'Until I turn it back on', 'Done']);
    await waitFor(() => { expect(within(panel).getByRole<HTMLButtonElement>('button', { name: 'For 8 hours' }).disabled).toBe(false); });
    fireEvent.click(within(panel).getByRole('button', { name: 'For 8 hours' }));
    await waitFor(() => { expect(c.onMute).toHaveBeenCalledWith(7, '8h'); });
    // Escape closes it and gives focus back to the ⋯.
    fireEvent.keyDown(panel, { key: 'Escape' });
    expect(screen.queryByRole('group', { name: 'Notifications for general' })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Actions for general' }));
  });

  it('shows no saved level until the channel’s setting is known', () => {
    const c = controls(new Map());
    const view = (isKnown: () => boolean) => (
      <ChannelList channels={channels} selected="general" unread={new Map()} onOpen={() => undefined} notifications={{ ...c, isKnown }} />
    );
    const { rerender } = render(view(() => false));
    const panel = within(open('general'));
    expect(panel.queryByRole('radio', { checked: true })).toBeNull();
    expect(panel.getByText('Saved channel settings haven’t been read yet.')).toBeTruthy();
    rerender(view(() => true));
    expect(panel.getByRole('radio', { name: 'Default (mentions only)', checked: true })).toBeTruthy();
  });

  it('marks a muted channel with when the mute ends, and offers Unmute', async () => {
    const until = '2026-12-09T20:00:00.000Z';
    const c = controls(new Map([[7, { channel_id: 7, level: 'all', muted: true, muted_until: until }]]));
    render(<ChannelList channels={channels} selected="general" unread={new Map()} onOpen={() => undefined} notifications={c} />);
    const line = `Muted until ${muteEnd(until)}`;
    const mark = screen.getByRole('img', { name: line });
    // The mark describes the channel's button, as the unread count does.
    expect(screen.getByRole('button', { name: 'general' }).getAttribute('aria-describedby')).toContain(mark.id);
    expect(screen.queryAllByRole('img', { name: /^Muted/ })).toHaveLength(1);
    const panel = open('general');
    expect(within(panel).getByText(line)).toBeTruthy();
    expect(within(panel).getByRole<HTMLInputElement>('radio', { name: 'All messages' }).checked).toBe(true);
    fireEvent.click(within(panel).getByRole('button', { name: 'Unmute' }));
    await waitFor(() => { expect(c.onMute).toHaveBeenCalledWith(7, 'off'); });
  });

  it('marks a mute with no end, and one from Settings', () => {
    const c = controls(new Map([[7, { channel_id: 7, level: 'default', muted: true }]]), new Set([8]));
    render(<ChannelList channels={channels} selected="general" unread={new Map()} onOpen={() => undefined} notifications={c} />);
    expect(screen.getByRole('img', { name: 'Muted until you turn it back on' })).toBeTruthy();
    expect(screen.getByRole('img', { name: 'Muted in Settings' })).toBeTruthy();
  });

  it('says why a choice was not saved', async () => {
    const c = controls(new Map());
    c.onLevel.mockResolvedValue('limit');
    render(<ChannelList channels={channels} selected="general" unread={new Map()} onOpen={() => undefined} notifications={c} />);
    const panel = open('general');
    fireEvent.click(within(panel).getByRole('radio', { name: 'All messages' }));
    expect((await within(panel).findByRole('alert')).textContent).toContain('too many channels');
  });

  it('is not offered without the controls', () => {
    render(<ChannelList channels={channels} selected="general" unread={new Map()} onOpen={() => undefined} onLeft={() => undefined} />);
    fireEvent.click(screen.getByRole('button', { name: 'Actions for general' }));
    expect(screen.queryByRole('menuitem', { name: 'Notifications…' })).toBeNull();
  });
});

describe('Settings lists the channels with their own setting', () => {
  it('lists each, and Clear returns it to the defaults', () => {
    const onClear = vi.fn(() => Promise.resolve(null));
    const settings = new Map<number, ChannelNotificationsV1>([
      [7, { channel_id: 7, level: 'off', muted: false }],
      [8, { channel_id: 8, level: 'default', muted: true }],
    ]);
    render(
      <NotificationSettings policy="all" native={false} permission="default" supported={false} channels={channels}
        onPolicy={() => undefined} onEnable={() => undefined} onToggleMute={() => undefined} overrides={{ settings, loaded: true, onClear }} />,
    );
    const list = screen.getByRole('list', { name: 'Channels with their own notification setting' });
    expect(within(list).getAllByRole('listitem').map((li) => li.querySelector('span')?.textContent)).toEqual([
      '#general: None',
      '#random: Muted until you turn it back on',
    ]);
    fireEvent.click(within(list).getByRole('button', { name: 'Clear the notification setting of #random' }));
    expect(onClear).toHaveBeenCalledWith(8);
  });

  it('announces a failed Clear and lets the same button retry', async () => {
    const answer = later<ChannelSettingsFailure | null>();
    const onClear = vi.fn<(channel: number) => Promise<ChannelSettingsFailure | null>>()
      .mockReturnValueOnce(answer.promise)
      .mockResolvedValueOnce(null);
    const settings = new Map<number, ChannelNotificationsV1>([[7, { channel_id: 7, level: 'off', muted: false }]]);
    render(
      <NotificationSettings policy="all" native={false} permission="default" supported={false} channels={channels}
        onPolicy={() => undefined} onEnable={() => undefined} overrides={{ settings, loaded: true, onClear }} />,
    );
    fireEvent.click(screen.getByText('Channel notification settings'));
    const clear = screen.getByRole('button', { name: 'Clear the notification setting of #general' });
    fireEvent.click(clear);
    fireEvent.click(clear);
    await act(async () => { answer.resolve('network'); await answer.promise; });
    expect(screen.getByRole('alert').textContent).toBe('The server could not be reached. Nothing changed.');
    expect(screen.getByText('#general: None')).toBeTruthy();
    expect(onClear).toHaveBeenCalledTimes(1);
    await act(async () => { fireEvent.click(clear); await Promise.resolve(); });
    expect(onClear).toHaveBeenCalledTimes(2);
    expect(onClear).toHaveBeenLastCalledWith(7);
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('restores focus from a cleared row and leaves focus elsewhere alone', async () => {
    const answer = later<null>();
    const onClear = vi.fn(() => answer.promise);
    const tree = (settings: ReadonlyMap<number, ChannelNotificationsV1>) => (
      <NotificationSettings policy="all" native={false} permission="default" supported={false} channels={channels}
        onPolicy={() => undefined} onEnable={() => undefined} overrides={{ settings, loaded: true, onClear }} />
    );
    const listed = new Map<number, ChannelNotificationsV1>([[7, { channel_id: 7, level: 'off', muted: false }]]);
    const { rerender } = render(tree(listed));
    const summary = screen.getByText('Channel notification settings');
    fireEvent.click(summary);
    const clear = () => screen.getByRole('button', { name: 'Clear the notification setting of #general' });
    clear().focus();
    fireEvent.click(clear());
    await act(async () => { answer.resolve(null); await answer.promise; });
    rerender(tree(new Map()));
    expect(document.activeElement).toBe(summary);

    rerender(tree(listed));
    clear().focus();
    const policy = screen.getByLabelText('Message notifications');
    policy.focus();
    rerender(tree(new Map()));
    expect(document.activeElement).toBe(policy);
  });

  it('says how to set one when none is set', () => {
    render(
      <NotificationSettings policy="all" native={false} permission="default" supported={false} channels={channels}
        onPolicy={() => undefined} onEnable={() => undefined} overrides={{ settings: new Map(), loaded: true, onClear: () => Promise.resolve(null) }} />,
    );
    expect(screen.getByText(/No channel has its own setting/)).toBeTruthy();
  });
});
