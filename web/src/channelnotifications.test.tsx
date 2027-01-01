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

const at = '2026-12-09T12:00:00.000Z';
const channels: ChannelV0[] = [
  { id: 7, name: 'general', created_at: at },
  { id: 8, name: 'random', created_at: at },
];
const message = (id: number, body = 'hello', channel = 7, created = at): MessageV2 => ({
  schema: 'conch.message.v2', id, channel_id: channel, author_id: 3, created_at: created, body,
});
const channelAlerts = (alerts: readonly NotificationAlert[]) => alerts.filter((alert) => 'message' in alert);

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
  return vi.spyOn(api, 'listChannelNotifications').mockResolvedValue({ ok: true, value: { channels: settings, limit: 1000 } });
}

beforeEach(() => {
  window.localStorage.clear();
  vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [] });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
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
        onPolicy={() => undefined} onEnable={() => undefined} onToggleMute={() => undefined} overrides={{ settings, onClear }} />,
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
        onPolicy={() => undefined} onEnable={() => undefined} overrides={{ settings, onClear }} />,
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
        onPolicy={() => undefined} onEnable={() => undefined} overrides={{ settings, onClear }} />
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
        onPolicy={() => undefined} onEnable={() => undefined} overrides={{ settings: new Map(), onClear: () => Promise.resolve(null) }} />,
    );
    expect(screen.getByText(/No channel has its own setting/)).toBeTruthy();
  });
});
