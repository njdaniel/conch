import { sounds } from './sounds';
import { act, cleanup, fireEvent, render, renderHook, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Message } from './Conversation';
import { NotificationCenter } from './NotificationCenter';
import { NotificationSettings } from './NotificationSettings';
import * as api from './api';
import { mentions, useNotifications, type NotificationAlert } from './useNotifications';
import { noFrames, type Frame } from './useFrames';
import { platform } from './platform';
import { conversation as dmConversation, fake as fakeDm, fixture, later, peerMessage as dmMessage, snapshot as dmSnapshot } from './dm/testkit';
import type { DmResult } from './dm/api';
import type { DMConversationV1, DMSnapshotV1, ListPendingNotificationsResponseV2 } from './schema/generated';
import { SPOILER_FILE_PREFIX } from './schema/file';
import { forgetFileNames, rememberFileName } from './spoilerFiles';
import type { MessageV2 } from './schema/message';
import type { ReadStateV1 } from './schema/readstate';
import { useBlocks } from './blocks';
import { personHub } from './state/personHub';

const at = '2026-10-26T00:00:00Z';
const channels = [{ id: 7, name: 'general', created_at: at }];
const message = (id: number, body = 'hello', author = 3): MessageV2 => ({ schema: 'conch.message.v2', id, channel_id: 7, author_id: author, created_at: at, body });
const channelAlerts = (alerts: readonly NotificationAlert[]) => alerts.filter((alert) => 'message' in alert);
const alert = (id = 'one'): Extract<NotificationAlert, { message: MessageV2 }> => ({ id, channel: 'general', message: message(1, 'hello @ada'), mention: true });

class FakeNotification {
  static all: FakeNotification[] = [];
  static permission: NotificationPermission = 'default';
  static answer: NotificationPermission = 'granted';
  static requestPermission = vi.fn(() => Promise.resolve(FakeNotification.answer));
  readonly closed = vi.fn();
  onclick: (() => void) | null = null;
  constructor(readonly title: string, readonly options: NotificationOptions) {
    FakeNotification.all.push(this);
  }
  close(): void {
    this.closed();
  }
}

// One frame of each kind, as the events socket's batch holds it.
const arrived = (m: MessageV2): Frame => ({ kind: 'message', message: m });
const changed = (m: MessageV2): Frame => ({ kind: 'edited', message: m });
const marked = (state: ReadStateV1): Frame => ({ kind: 'readState', state });

type Props = Parameters<typeof useNotifications>[0];
const props = (): Props => ({
  signedIn: true,
  origin: 'https://one.example',
  principal: { id: 2, name: 'ada' },
  channels,
  loaded: true,
  eventsLive: true,
  // These tests exercise the general policy. Channel overrides are covered
  // in channelnotifications.test.tsx, including the initial read.
  channelSettingsAllowed: false,
  frames: noFrames,
  onOpen: vi.fn(),
});

function visibility(value: 'visible' | 'hidden') {
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => value });
}

beforeEach(() => {
  window.localStorage.clear();
  FakeNotification.all = [];
  FakeNotification.permission = 'default';
  FakeNotification.answer = 'granted';
  FakeNotification.requestPermission = vi.fn(() => Promise.resolve(FakeNotification.answer));
  vi.stubGlobal('Notification', FakeNotification);
  visibility('visible');
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  visibility('visible');
});

describe('mentions', () => {
  it.each([
    ['hello @ada', true],
    ['hello @ADA!', true],
    ['@ada, yes', true],
    ['hello @adam', false],
    ['hello @ada-more', false],
    ['hello ada', false],
    ['hello @bob', false],
  ])('%s', (body, want) => {
    expect(mentions(body, 'ada')).toBe(want);
    // The row's mark follows the same matcher, case for case (issue #1043).
    const { container } = render(
      <ol>
        <Message message={message(1, body, 3)} people={new Map([[2, { name: 'ada', kind: 'human' }], [3, { name: 'bob', kind: 'human' }]])} nets={new Map()} viewer={2} channel="general" sent={false} cont={false} />
      </ol>,
    );
    expect(container.querySelector('li.mentions-you') !== null).toBe(want);
    expect(screen.queryByText('Mentions you.') !== null).toBe(want);
  });
});

describe('notification policies and preferences', () => {
  it('holds ordinary startup alerts, allows decisions, and resumes alerts when the wait ends', () => {
    const initial = { ...props(), waitingForBlocks: true };
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: initial });
    act(() => { result.current.setPolicy('all'); });
    const decision = { ...message(2), payload: { schema: 'conch.approval.v1', data: {} } };
    rerender({ ...initial, frames: [arrived(message(1)), arrived(decision)] });
    expect(channelAlerts(result.current.alerts).map((alert) => alert.message.id)).toEqual([2]);
    rerender({ ...initial, waitingForBlocks: false, frames: [arrived(message(3))] });
    expect(channelAlerts(result.current.alerts).map((alert) => alert.message.id)).toEqual([2, 1, 3]);
    rerender({ ...initial, waitingForBlocks: false, blocked: new Set([3]) });
    expect(channelAlerts(result.current.alerts).map((alert) => alert.message.id)).toEqual([2]);
  });

  it('is off by default, honors all/mentions/mute, and caps history', () => {
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    const emit = (m: MessageV2) => {
      rerender({ ...props(), frames: [arrived(m)] });
    };
    emit(message(1));
    expect(result.current.alerts).toHaveLength(0);
    act(() => {
      result.current.setPolicy('all');
    });
    for (let id = 2; id <= 13; id++) emit(message(id));
    expect(result.current.alerts).toHaveLength(10);
    expect(channelAlerts(result.current.alerts)[0]?.message.id).toBe(4);
    act(() => {
      result.current.setPolicy('mentions');
    });
    emit(message(14, 'hello @adam'));
    expect(result.current.alerts).toHaveLength(10);
    emit(message(15, 'hello @ADA!'));
    expect(result.current.alerts).toHaveLength(10);
    expect(channelAlerts(result.current.alerts).at(-1)?.mention).toBe(true);
    act(() => {
      result.current.toggleMute(7);
    });
    expect(result.current.alerts).toHaveLength(0);
    expect(result.current.muted.has(7)).toBe(true);
    emit(message(16, 'hello @ada'));
    expect(result.current.alerts).toHaveLength(0);
    act(() => {
      result.current.toggleMute(7);
    });
    emit(message(17, 'hello @ada'));
    expect(result.current.alerts).toHaveLength(1);
  });

  it('persists by account and falls back to off for corrupt or another account', async () => {
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    act(() => {
      result.current.setPolicy('all');
    });
    act(() => {
      result.current.toggleMute(7);
    });
    await act(async () => {
      await result.current.enableNative();
    });
    const stored = window.localStorage.getItem('conch.web.notifications.v1.https://one.example.2');
    expect(stored).toContain('"policy":"all"');
    expect(stored).toContain('"native":true');
    expect(stored).toContain('"muted":[7]');
    rerender({ ...props(), principal: { id: 3, name: 'bob' } });
    expect(result.current.policy).toBe('off');
    expect(result.current.native).toBe(false);
    expect(result.current.alerts).toHaveLength(0);
    window.localStorage.setItem('conch.web.notifications.v1.https://one.example.3', '{broken');
    rerender({ ...props(), principal: { id: 3, name: 'bob' } });
    expect(result.current.policy).toBe('off');
  });

  it('merges general notification choices and accepts only this account and server’s storage changes', async () => {
    const a = renderHook(() => useNotifications(props()));
    const b = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    act(() => { a.result.current.setPolicy('mentions'); });
    await act(async () => { await b.result.current.enableNative(); });
    act(() => {
      a.result.current.toggleMute(7);
      b.result.current.toggleMute(7);
      b.result.current.toggleDmMute(12);
    });
    expect(api.readNotificationPreferences(props().origin, 2)).toEqual({
      policy: 'mentions', muted: [7], mutedDms: [12], native: true,
    });

    const write = vi.spyOn(Storage.prototype, 'setItem');
    const change = (key: string) => {
      act(() => {
        window.dispatchEvent(new StorageEvent('storage', { key, storageArea: localStorage }));
      });
    };
    change('conch.web.notifications.v1.https://two.example.2');
    change('conch.web.notifications.v1.https://one.example.3');
    expect(a.result.current.mutedDms.size).toBe(0);
    change('conch.web.notifications.v1.https://one.example.2');
    expect(a.result.current.mutedDms.has(12)).toBe(true);
    expect(a.result.current.native).toBe(true);
    expect(write).not.toHaveBeenCalled();
    b.rerender({ ...props(), signedIn: false });
    change('conch.web.notifications.v1.https://one.example.2');
    expect(b.result.current.policy).toBe('off');
    expect(b.result.current.muted.size).toBe(0);
  });

  it('keeps working in memory when browser storage is blocked', () => {
    const storage = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('Blocked', 'SecurityError');
    });
    const { result } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    act(() => {
      result.current.setPolicy('all');
    });
    expect(result.current.policy).toBe('all');
    storage.mockRestore();
  });

  it('does not alert for your own post and applies each event once', () => {
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    act(() => {
      result.current.setPolicy('all');
    });
    rerender({ ...props(), frames: [arrived(message(1, 'mine', 2))] });
    expect(result.current.alerts).toHaveLength(0);
    const frames = [arrived(message(2))];
    rerender({ ...props(), frames });
    expect(result.current.alerts).toHaveLength(1);
    rerender({ ...props(), frames });
    expect(result.current.alerts).toHaveLength(1);
  });
});

describe('alerts while the first block list is pending', () => {
  const pending = fixture<ListPendingNotificationsResponseV2>('list-pending-notifications-response-v2-missed-call');
  const callId = `call:${pending.missed_calls?.[0]?.call_id ?? ''}:${String(pending.missed_calls?.[0]?.revision)}`;
  const channelId = (id: number) => `https://one.example:3:${String(id)}`;
  const dm = { ...dmMessage(), id: 4312 };
  const ids = [callId, 'dm:12:4312', channelId(2), channelId(3)];

  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  async function waiting(waitForChannelSettings = false) {
    const list = later<Awaited<ReturnType<typeof api.listBlocks>>>();
    vi.spyOn(api, 'listBlocks').mockReturnValue(list.promise);
    const settings = later<Awaited<ReturnType<typeof api.listChannelNotifications>>>();
    if (waitForChannelSettings) vi.spyOn(api, 'listChannelNotifications').mockReturnValue(settings.promise);
    vi.spyOn(api, 'guardSignIn').mockReturnValue(() => true);
    vi.spyOn(personHub, 'subscribe').mockReturnValue(() => undefined);
    vi.spyOn(api, 'pendingNotificationsV2').mockResolvedValueOnce({ ok: true, value: pending })
      .mockResolvedValue({ ok: true, value: { summaries: [], more: false } });
    vi.spyOn(api, 'serverNotificationPreferences').mockResolvedValue({
      ok: true, value: { policy: 'all', muted: [], preview: true, quiet_when_unreachable: false },
    });
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const play = vi.spyOn(sounds, 'play').mockImplementation(() => undefined);
    const row = { ...dmConversation(), last_message_id: 4311, last_read_id: 4311 };
    const direct = fakeDm({ snapshot: () => Promise.resolve({ ok: true, value: { ...dmSnapshot(), conversations: [row] } }) });
    const base: Props = { ...props(), principal: { id: 3, name: 'ada' }, dmApi: direct.api, channelSettingsAllowed: waitForChannelSettings };
    api.writeNotificationPreferences(base.origin, 3, { policy: 'all', muted: [], native: false });
    const view = renderHook((p: Props) => {
      const { blocked, waitingForBlocks } = useBlocks(p.signedIn ? String(p.principal?.id) : null, { expectsStream: false });
      return useNotifications({ ...p, blocked: p.blocked ?? blocked, waitingForBlocks });
    }, { initialProps: base });
    await act(() => Promise.resolve());
    expect(view.result.current.missedCalls.get(12)).toBe(callId);
    act(() => { direct.frames({ type: 'message', message: dm }); });
    view.rerender({ ...base, eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: true, value: [message(3, 'hi @ada', 5)] });
    view.rerender({ ...base, frames: [arrived(message(2, 'live', 5))] });
    await act(() => Promise.resolve());
    expect(history).toHaveBeenCalledTimes(2);
    expect(view.result.current.alerts).toEqual([]);
    expect(play).not.toHaveBeenCalled();
    const finish = (blocked: boolean) => act(() => {
      const blocks = blocked ? [{ principal_id: 5, name: 'Grace', kind: 'human' as const, created_at: at }] : [];
      list.resolve({ ok: true, value: { blocks, limit: 1000 } });
      return Promise.resolve();
    });
    return { ...view, base, direct, row, play, finish, settings };
  }

  it('releases a startup missed call, a DM, a channel message and a backfilled mention in order, once', async () => {
    const { base, result, rerender, finish, play, direct } = await waiting();
    await finish(false);
    expect(result.current.alerts.map((alert) => alert.id)).toEqual(ids);
    expect(channelAlerts(result.current.alerts).at(-1)?.mention).toBe(true);
    // Two live ones, one moment, one sound.
    expect(play.mock.calls).toEqual([['message']]);
    act(() => { direct.frames({ type: 'message', message: dm }); });
    rerender({ ...base, frames: [arrived(message(2, 'live', 5)), arrived(message(3, 'hi @ada', 5))] });
    expect(result.current.alerts.map((alert) => alert.id)).toEqual(ids);
    expect(play).toHaveBeenCalledTimes(1);
  });

  it('releases none of those alerts when the first list blocks their author', async () => {
    const { base, result, rerender, finish, play } = await waiting();
    rerender({ ...base, frames: [arrived(message(4, 'allowed', 6))] });
    await finish(true);
    expect(result.current.alerts.map((alert) => alert.id)).toEqual([channelId(4)]);
    rerender({ ...base, blocked: new Set(), frames: [arrived(message(2, 'live', 5))] });
    expect(result.current.alerts.map((alert) => alert.id)).toEqual([channelId(4)]);
    expect(play).toHaveBeenCalledTimes(1);
  });

  it('releases DMs and missed calls as soon as blocks are known', async () => {
    const { result, finish, settings } = await waiting(true);
    await finish(false);
    expect(result.current.alerts.map((alert) => alert.id)).toEqual(ids.slice(0, 2));
    await act(() => {
      settings.resolve({ ok: true, value: { channels: [], limit: 1000 } });
      return settings.promise;
    });
    expect(result.current.alerts.map((alert) => alert.id)).toEqual(ids);
  });

  it('rechecks reads and removals before releasing', async () => {
    const { base, result, rerender, direct, row, finish, play } = await waiting();
    act(() => { result.current.missedCallRead(12, callId); });
    vi.mocked(direct.api.get).mockResolvedValue({ ok: true, value: { ...row, last_read_id: dm.id } });
    await act(() => {
      direct.frames({ type: 'changed', conversation: 12 });
      return Promise.resolve();
    });
    rerender({ ...base, frames: [
      marked({ schema: 'conch.read_state.v1', channel_id: 7, last_read_id: 2, unread: 1 }),
      changed({ ...message(3, '', 5), removed: true }),
    ] });
    rerender({ ...base, frames: [arrived(message(4, 'still unread', 5))] });
    await finish(false);
    expect(result.current.alerts.map((alert) => alert.id)).toEqual([channelId(4)]);
    expect(play).toHaveBeenCalledTimes(1);
  });

  it('releases at two seconds even when the first read never answers', async () => {
    vi.useFakeTimers();
    const { result, play } = await waiting();
    act(() => { vi.advanceTimersByTime(1_999); });
    expect(result.current.alerts).toEqual([]);
    act(() => { vi.advanceTimersByTime(1); });
    expect(result.current.alerts.map((alert) => alert.id)).toEqual(ids);
    expect(play).toHaveBeenCalledTimes(1);
  });

  it('uses the open DM and mute settings at release', async () => {
    const { base, result, rerender, finish, play } = await waiting();
    vi.spyOn(document, 'hasFocus').mockReturnValue(true);
    act(() => { result.current.toggleMute(7); });
    rerender({ ...base, openDm: 12 });
    await finish(false);
    expect(result.current.alerts.map((alert) => alert.id)).toEqual([callId]);
    expect(play).not.toHaveBeenCalled();
  });

  // Issue #3941: behind an enlarged picture the open DM is a hidden chat.
  it('alerts for the open DM while a dialog hides its newest message', async () => {
    const { base, result, rerender, finish } = await waiting();
    vi.spyOn(document, 'hasFocus').mockReturnValue(true);
    const log = document.createElement('div');
    log.className = 'dm-log';
    const dialog = document.createElement('div');
    dialog.setAttribute('aria-modal', 'true');
    log.getBoundingClientRect = () => new DOMRect(0, 100, 400, 500);
    dialog.getBoundingClientRect = () => new DOMRect(0, 0, 400, 800);
    document.body.append(log, dialog);
    try {
      rerender({ ...base, openDm: 12 });
      await finish(false);
      expect(result.current.alerts.map((alert) => alert.id)).toEqual(ids);
    } finally {
      log.remove();
      dialog.remove();
    }
  });

  it('keeps the newest 100 candidates when the queue fills', async () => {
    const { base, result, rerender, finish, play } = await waiting();
    const burst = Array.from({ length: 101 }, (_, i) => arrived(message(i + 4, 'live', 5)));
    rerender({ ...base, frames: burst });
    await finish(false);
    expect(play).toHaveBeenCalledTimes(1);
    expect(result.current.alerts.map((alert) => alert.id)).toEqual(Array.from({ length: 10 }, (_, i) => channelId(i + 95)));
  });

  it.each(['sign-out', 'account change'] as const)('drops the queue on %s', async (change) => {
    const { base, result, rerender, finish, play } = await waiting();
    const principal = change === 'sign-out' ? { id: 3, name: 'ada' } : { id: 4, name: 'Bea' };
    if (change === 'sign-out') rerender({ ...base, signedIn: false, principal: null });
    api.writeNotificationPreferences(base.origin, principal.id, { policy: 'all', muted: [], native: false });
    rerender({ ...base, principal });
    rerender({ ...base, principal, frames: [arrived(message(4, 'new sign-in', 5))] });
    await finish(false);
    expect(channelAlerts(result.current.alerts).map((alert) => alert.message.id)).toEqual([4]);
    expect(play).toHaveBeenCalledTimes(1);
  });
});

describe('browser permission and cleanup', () => {
  it('drops stale alert copies on disconnect and backfills only unseen messages', async () => {
    visibility('hidden');
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    await act(async () => {
      await Promise.resolve();
    });
    act(() => {
      result.current.setPolicy('all');
    });
    await act(async () => {
      await result.current.enableNative();
    });
    rerender({ ...props(), frames: [arrived(message(2))] });
    expect(FakeNotification.all).toHaveLength(1);
    expect(result.current.alerts).toHaveLength(1);
    rerender({ ...props(), eventsLive: false });
    expect(result.current.alerts).toHaveLength(0);
    expect(FakeNotification.all[0]?.closed).toHaveBeenCalled();
    // Message 2 came live, so the cursor is already at 2 (issue: it used to
    // stay at the first read's 1 and the reconnect re-walked the session).
    history.mockResolvedValue({ ok: true, complete: true, value: [message(3), message(4)] });
    rerender({ ...props(), eventsLive: true });
    await vi.waitFor(() => {
      expect(channelAlerts(result.current.alerts).map((item) => item.message.id)).toEqual([3, 4]);
    });
    expect(history).toHaveBeenLastCalledWith({ name: 'general', id: 7 }, 2);
    expect(FakeNotification.all).toHaveLength(3);
  });

  it('does not announce an old message when a preference changes before a reconnect', async () => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    await act(async () => {
      await Promise.resolve();
    });
    // Policy is off: these arrive live and are, rightly, not announced.
    const older = message(2, 'older @ada');
    const old = message(3, 'old @ada');
    rerender({ ...props(), frames: [arrived(older)] });
    const retained = [arrived(old)];
    rerender({ ...props(), frames: retained });
    act(() => {
      result.current.setPolicy('all');
    });
    rerender({ ...props(), frames: retained, eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: true, value: [message(4, 'new')] });
    rerender({ ...props(), frames: retained, eventsLive: true });
    await vi.waitFor(() => {
      expect(channelAlerts(result.current.alerts).map((item) => item.message.id)).toEqual([4]);
    });
    expect(history).toHaveBeenLastCalledWith({ name: 'general', id: 7 }, 3);
  });

  it('keeps the cursor where it was for a message that arrives as the socket returns', async () => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    await act(async () => {
      await Promise.resolve();
    });
    act(() => {
      result.current.setPolicy('all');
    });
    rerender({ ...props(), eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: true, value: [message(2), message(3)] });
    rerender({ ...props(), eventsLive: true, frames: [arrived(message(3))] });
    await vi.waitFor(() => {
      expect(channelAlerts(result.current.alerts).map((item) => item.message.id)).toEqual([3, 2]);
    });
    expect(history).toHaveBeenLastCalledWith({ name: 'general', id: 7 }, 1);
  });

  it('delivers what a long absence read and continues from there when the page cap is hit', async () => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    await act(async () => {
      await Promise.resolve();
    });
    act(() => {
      result.current.setPolicy('all');
    });
    rerender({ ...props(), eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: false, value: [message(2), message(3)] });
    rerender({ ...props(), eventsLive: true });
    await vi.waitFor(() => {
      expect(channelAlerts(result.current.alerts).map((item) => item.message.id)).toEqual([2, 3]);
    });
    rerender({ ...props(), eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: true, value: [message(4)] });
    rerender({ ...props(), eventsLive: true });
    await vi.waitFor(() => {
      expect(channelAlerts(result.current.alerts).map((item) => item.message.id)).toEqual([4]);
    });
    expect(history).toHaveBeenLastCalledWith({ name: 'general', id: 7 }, 3);
  });

  const baseline = async () => {
    const hook = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    await act(async () => {
      await Promise.resolve();
    });
    act(() => {
      hook.result.current.setPolicy('all');
    });
    return hook;
  };
  const ids = (alerts: readonly NotificationAlert[]) => channelAlerts(alerts).map((item) => item.message.id).sort((a, b) => a - b);

  it.each([false, true])('backfills once when channels finish loading with the reconnect: %s', async (loadedOnReconnect) => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = await baseline();
    expect(result.current.alerts).toHaveLength(0);
    rerender({ ...props(), frames: [arrived(message(2))] });
    rerender({ ...props(), eventsLive: false, loaded: false });
    history.mockClear();
    history.mockResolvedValue({ ok: true, complete: true, value: [message(3)] });
    rerender({ ...props(), eventsLive: true, loaded: loadedOnReconnect });
    if (!loadedOnReconnect) {
      expect(history).not.toHaveBeenCalled();
      // A live message while waiting must not move the cursor past the gap.
      rerender({ ...props(), loaded: false, frames: [arrived(message(4))] });
      rerender({ ...props(), loaded: true, frames: [arrived(message(4))] });
    }
    await act(async () => {
      await Promise.resolve();
    });
    expect(history).toHaveBeenCalledExactlyOnceWith({ name: 'general', id: 7 }, 2);
    expect(ids(result.current.alerts)).toEqual(loadedOnReconnect ? [3] : [3, 4]);
    // An ordinary channel-list refresh must not repeat the reconciliation.
    rerender({ ...props(), channels: [...channels] });
    expect(history).toHaveBeenCalledTimes(1);
  });

  it('keeps the cursor behind a reconnect read that failed, whatever arrives live after it', async () => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = await baseline();
    rerender({ ...props(), eventsLive: false });
    history.mockResolvedValue({ ok: false, failure: 'network' });
    rerender({ ...props(), eventsLive: true });
    await act(async () => {
      await Promise.resolve();
    });
    rerender({ ...props(), frames: [arrived(message(4))] });
    rerender({ ...props(), frames: [arrived(message(4))], eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: true, value: [message(2), message(3), message(4)] });
    rerender({ ...props(), frames: [arrived(message(4))], eventsLive: true });
    await vi.waitFor(() => {
      expect(channelAlerts(result.current.alerts).map((item) => item.message.id)).toEqual([2, 3]);
    });
    expect(history).toHaveBeenLastCalledWith({ name: 'general', id: 7 }, 1);
  });

  it('continues from the end of a capped read even when a message arrives live before the next one', async () => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = await baseline();
    rerender({ ...props(), eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: false, value: [message(2), message(3)] });
    rerender({ ...props(), eventsLive: true });
    await vi.waitFor(() => {
      expect(channelAlerts(result.current.alerts).map((item) => item.message.id)).toEqual([2, 3]);
    });
    rerender({ ...props(), frames: [arrived(message(9, 'hello', 4))] });
    rerender({ ...props(), frames: [arrived(message(9))], eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: true, value: [message(4)] });
    rerender({ ...props(), frames: [arrived(message(9))], eventsLive: true });
    await vi.waitFor(() => {
      expect(channelAlerts(result.current.alerts).map((item) => item.message.id)).toEqual([4]);
    });
    expect(history).toHaveBeenLastCalledWith({ name: 'general', id: 7 }, 3);
  });

  it('does not move the cursor for a message that arrives live while a read is in flight', async () => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = await baseline();
    rerender({ ...props(), eventsLive: false });
    let finish: (value: Awaited<ReturnType<typeof api.loadMessagesAscending>>) => void = () => undefined;
    history.mockReturnValue(new Promise((resolve) => {
      finish = resolve;
    }));
    rerender({ ...props(), eventsLive: true });
    rerender({ ...props(), frames: [arrived(message(9, 'hello', 4))] });
    await act(async () => {
      finish({ ok: true, complete: false, value: [message(2), message(3)] });
      await Promise.resolve();
    });
    rerender({ ...props(), frames: [arrived(message(9))], eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: true, value: [message(4)] });
    rerender({ ...props(), frames: [arrived(message(9))], eventsLive: true });
    await vi.waitFor(() => {
      expect(ids(result.current.alerts)).toEqual([4]);
    });
    expect(history).toHaveBeenLastCalledWith({ name: 'general', id: 7 }, 3);
  });

  it('never moves the cursor from a live message after an incomplete first read', async () => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: false, value: [message(1)] });
    const { rerender } = await baseline();
    rerender({ ...props(), frames: [arrived(message(5))] });
    rerender({ ...props(), frames: [arrived(message(5))], eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: true, value: [message(1), message(5)] });
    rerender({ ...props(), frames: [arrived(message(5))], eventsLive: true });
    await vi.waitFor(() => {
      expect(history).toHaveBeenCalledTimes(2);
    });
    expect(history).toHaveBeenLastCalledWith({ name: 'general', id: 7 }, 0);
  });

  it('keeps the cursor behind a reconnect that came while the channels were not loaded', async () => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = await baseline();
    rerender({ ...props(), eventsLive: false });
    rerender({ ...props(), eventsLive: true, loaded: false });
    expect(history).toHaveBeenCalledTimes(1);
    rerender({ ...props(), frames: [arrived(message(4))], loaded: false });
    rerender({ ...props(), frames: [arrived(message(4))], eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: true, value: [message(2), message(3), message(4)] });
    rerender({ ...props(), frames: [arrived(message(4))], eventsLive: true });
    await vi.waitFor(() => {
      expect(ids(result.current.alerts)).toEqual([2, 3]);
    });
    expect(history).toHaveBeenLastCalledWith({ name: 'general', id: 7 }, 1);
  });

  it('announces only the newest ten of a long backlog, capped or whole, and still moves the cursor over all of it', async () => {
    visibility('hidden');
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = await baseline();
    await act(async () => {
      await result.current.enableNative();
    });
    rerender({ ...props(), eventsLive: false });
    const backlog = Array.from({ length: 30 }, (_, index) => message(index + 2));
    history.mockResolvedValue({ ok: true, complete: false, value: backlog });
    rerender({ ...props(), eventsLive: true });
    await vi.waitFor(() => {
      expect(ids(result.current.alerts)).toEqual(backlog.slice(-10).map((item) => item.id));
    });
    expect(FakeNotification.all).toHaveLength(10);
    rerender({ ...props(), eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: true, value: [message(32)] });
    rerender({ ...props(), eventsLive: true });
    await vi.waitFor(() => {
      expect(history).toHaveBeenLastCalledWith({ name: 'general', id: 7 }, 31);
    });
  });

  it('picks the newest ten of the messages that would be announced, not of the whole read', async () => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = await baseline();
    act(() => {
      result.current.setPolicy('mentions');
    });
    rerender({ ...props(), eventsLive: false });
    // Two mentions early, a long run of others after them.
    const read = [message(2, 'hi @ada'), message(3, 'hi @ada'), ...Array.from({ length: 28 }, (_, index) => message(index + 4))];
    history.mockResolvedValue({ ok: true, complete: true, value: read });
    rerender({ ...props(), eventsLive: true });
    await vi.waitFor(() => {
      expect(ids(result.current.alerts)).toEqual([2, 3]);
    });
  });

  it('restarts backfill when a channel is renamed during reconciliation', async () => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    await act(async () => {
      await Promise.resolve();
    });
    act(() => {
      result.current.setPolicy('all');
    });
    rerender({ ...props(), eventsLive: false });
    history.mockReturnValueOnce(new Promise(() => undefined));
    rerender({ ...props(), eventsLive: true });
    history.mockResolvedValue({ ok: true, complete: true, value: [message(2)] });
    rerender({ ...props(), channels: [{ id: 7, name: 'renamed', created_at: at }] });
    await vi.waitFor(() => {
      expect(channelAlerts(result.current.alerts).map((item) => item.message.id)).toEqual([2]);
    });
    expect(history).toHaveBeenLastCalledWith({ name: 'renamed', id: 7 }, 1);
  });

  it('does not restore alerts from a history read that finishes after revocation', async () => {
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    await act(async () => {
      await Promise.resolve();
    });
    act(() => {
      result.current.setPolicy('all');
    });
    rerender({ ...props(), eventsLive: false });
    let finish!: (value: api.AscendingMessagesResult) => void;
    history.mockReturnValueOnce(new Promise((resolve) => {
      finish = resolve;
    }));
    rerender({ ...props(), eventsLive: true });
    rerender({ ...props(), frames: [marked({ schema: 'conch.read_state.v1', channel_id: 7, last_read_id: 0, unread: 0 })] });
    await act(async () => {
      finish({ ok: true, complete: true, value: [message(2)] });
      await Promise.resolve();
    });
    expect(result.current.alerts).toHaveLength(0);
  });

  it('closes evicted native alerts and all remaining alerts on unmount', async () => {
    visibility('hidden');
    const { result, rerender, unmount } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    act(() => {
      result.current.setPolicy('all');
    });
    await act(async () => {
      await result.current.enableNative();
    });
    for (let id = 1; id <= 11; id++) rerender({ ...props(), frames: [arrived(message(id))] });
    expect(FakeNotification.all).toHaveLength(11);
    expect(FakeNotification.all[0]?.closed).toHaveBeenCalledTimes(1);
    unmount();
    for (const notification of FakeNotification.all) expect(notification.closed).toHaveBeenCalledTimes(1);
  });

  it('opens the channel and closes the alert when a native notification is clicked', async () => {
    visibility('hidden');
    const onOpen = vi.fn();
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: { ...props(), onOpen } });
    act(() => {
      result.current.setPolicy('all');
    });
    await act(async () => {
      await result.current.enableNative();
    });
    rerender({ ...props(), onOpen, frames: [arrived(message(1))] });
    const native = FakeNotification.all[0] as unknown as Notification;
    act(() => {
      native.onclick?.call(native, new MouseEvent('click'));
    });
    expect(onOpen).toHaveBeenCalledWith('general');
    expect(result.current.alerts).toHaveLength(0);
    expect(FakeNotification.all[0]?.closed).toHaveBeenCalledTimes(1);
  });

  // Issue #1620: a native click resolves the channel by id at click time.
  it.each([
    ['no rename', [{ id: 7, name: 'general', created_at: at }], 'general'],
    ['renamed', [{ id: 7, name: 'renamed', created_at: at }], 'renamed'],
    ['removed', [], null],
    ['access lost', [{ id: 8, name: 'other', created_at: at }], null],
  ])('opens the current name on a native click: %s', async (_case, after, want) => {
    visibility('hidden');
    const onOpen = vi.fn();
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: { ...props(), onOpen } });
    act(() => {
      result.current.setPolicy('all');
    });
    await act(async () => {
      await result.current.enableNative();
    });
    rerender({ ...props(), onOpen, frames: [arrived(message(1))] });
    expect(FakeNotification.all).toHaveLength(1);
    rerender({ ...props(), onOpen, channels: after });
    const native = FakeNotification.all[0] as unknown as Notification;
    act(() => {
      native.onclick?.call(native, new MouseEvent('click'));
    });
    if (want === null) expect(onOpen).not.toHaveBeenCalled();
    else expect(onOpen).toHaveBeenCalledWith(want);
    expect(result.current.alerts).toHaveLength(0);
    expect(FakeNotification.all[0]?.closed).toHaveBeenCalled();
  });

  it('opens nothing when a native notification is clicked after its access was withdrawn', async () => {
    visibility('hidden');
    const onOpen = vi.fn();
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: { ...props(), onOpen } });
    act(() => {
      result.current.setPolicy('all');
    });
    await act(async () => {
      await result.current.enableNative();
    });
    rerender({ ...props(), onOpen, frames: [arrived(message(1))] });
    rerender({ ...props(), onOpen, frames: [marked({ schema: 'conch.read_state.v1', channel_id: 7, last_read_id: 0, unread: 0 })] });
    const native = FakeNotification.all[0] as unknown as Notification;
    act(() => {
      native.onclick?.call(native, new MouseEvent('click'));
    });
    expect(onOpen).not.toHaveBeenCalled();
  });

  it('keeps the in-app fallback when permission is denied', async () => {
    visibility('hidden');
    FakeNotification.answer = 'denied';
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    act(() => {
      result.current.setPolicy('all');
    });
    await act(async () => {
      await result.current.enableNative();
    });
    expect(result.current.browserPermission).toBe('denied');
    expect(result.current.native).toBe(false);
    rerender({ ...props(), frames: [arrived(message(1))] });
    expect(result.current.alerts).toHaveLength(1);
    expect(FakeNotification.all).toHaveLength(0);
  });

  it('clears native and in-app alerts on a zero read-state tombstone', async () => {
    visibility('hidden');
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    act(() => {
      result.current.setPolicy('all');
    });
    await act(async () => {
      await result.current.enableNative();
    });
    rerender({ ...props(), frames: [arrived(message(1))] });
    expect(result.current.alerts).toHaveLength(1);
    rerender({ ...props(), frames: [marked({ schema: 'conch.read_state.v1', channel_id: 7, last_read_id: 0, unread: 0 })] });
    expect(result.current.alerts).toHaveLength(0);
    expect(FakeNotification.all[0]?.closed).toHaveBeenCalled();
  });

  it('clears native and in-app alerts on channel removal and account switch', async () => {
    visibility('hidden');
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    act(() => {
      result.current.setPolicy('all');
    });
    await act(async () => {
      await result.current.enableNative();
    });
    rerender({ ...props(), frames: [arrived(message(1))] });
    expect(result.current.alerts).toHaveLength(1);
    rerender({ ...props(), channels: [] });
    expect(result.current.alerts).toHaveLength(0);
    expect(FakeNotification.all[0]?.closed).toHaveBeenCalled();
    rerender({ ...props(), principal: { id: 3, name: 'bob' } });
    expect(result.current.alerts).toHaveLength(0);
    expect(result.current.policy).toBe('off');
  });

  it('opens and clears alerts through the accessible center', () => {
    const onOpen = vi.fn();
    const onClear = vi.fn();
    render(<NotificationCenter alerts={[alert()]} onOpen={onOpen} onClear={onClear} />);
    fireEvent.click(screen.getByRole('button', { name: 'Notifications (1)' }));
    fireEvent.click(screen.getByRole('button', { name: /Mention in #general/ }));
    expect(onOpen).toHaveBeenCalledWith('one');
    fireEvent.click(screen.getByRole('button', { name: 'Clear all' }));
    expect(onClear).toHaveBeenCalled();
  });

  it('closes the centre on Escape and returns focus from the list', () => {
    render(<NotificationCenter alerts={[alert()]} onOpen={vi.fn()} onClear={vi.fn()} />);
    const bell = screen.getByRole('button', { name: 'Notifications (1)' });
    fireEvent.click(bell);
    const row = screen.getByRole('button', { name: /Mention in #general/ });
    row.focus();
    fireEvent.keyDown(row, { key: 'Escape', isComposing: true });
    expect(bell.getAttribute('aria-expanded')).toBe('true');
    fireEvent.keyDown(row, { key: 'Escape' });
    expect(bell.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(bell);
  });

  it.each(['Clear all', 'Mention in #general hello @ada'])('returns focus to the bell when %s disappears, and leaves focus elsewhere alone', (name) => {
    const tree = (alerts: readonly NotificationAlert[]) => <><button>Elsewhere</button><NotificationCenter alerts={alerts} onOpen={vi.fn()} onClear={vi.fn()} /></>;
    const { rerender } = render(tree([alert()]));
    fireEvent.click(screen.getByRole('button', { name: 'Notifications (1)' }));
    screen.getByRole('button', { name }).focus();
    rerender(tree([]));
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Notifications' }));
    rerender(tree([alert()]));
    screen.getByRole('button', { name }).focus();
    const elsewhere = screen.getByRole('button', { name: 'Elsewhere' });
    elsewhere.focus();
    rerender(tree([]));
    expect(document.activeElement).toBe(elsewhere);
  });

  it('reads an image-only spoiler as [spoiler] and its shown name, never the image', () => {
    const body = `${SPOILER_FILE_PREFIX}secret.png`;
    const image: NotificationAlert = {
      id: 'img',
      channel: 'general',
      message: { ...message(2, body), payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [9] } } },
      mention: false,
    };
    const { container } = render(<NotificationCenter alerts={[image]} onOpen={vi.fn()} onClear={vi.fn()} />);
    fireEvent.click(screen.getByRole('button', { name: 'Notifications (1)' }));
    const row = screen.getByRole('button', { name: /New message in #general/ });
    expect(row.getAttribute('aria-label')).toContain('[spoiler] secret.png');
    expect(row.textContent).toContain('[spoiler] secret.png');
    expect(container.textContent).not.toContain(SPOILER_FILE_PREFIX);
    expect(container.querySelector('img')).toBeNull();
  });

  it('hides the text spoiler of a caption that starts with the prefix, in the center and in the native notification', async () => {
    const body = `${SPOILER_FILE_PREFIX}note ||the secret, in full||`;
    const withFile = (id: number): MessageV2 => ({ ...message(id, body), payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [9] } } });
    const caption: NotificationAlert = { id: 'cap', channel: 'general', message: withFile(2), mention: false };
    render(<NotificationCenter alerts={[caption]} onOpen={vi.fn()} onClear={vi.fn()} />);
    fireEvent.click(screen.getByRole('button', { name: 'Notifications (1)' }));
    const row = screen.getByRole('button', { name: /New message in #general/ });
    expect(row.textContent).toContain('[spoiler]');
    expect(document.body.textContent).not.toContain('the secret');
    expect(row.getAttribute('aria-label')).not.toContain('the secret');
    cleanup();

    visibility('hidden');
    vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [] });
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    await act(async () => { await Promise.resolve(); });
    act(() => { result.current.setPolicy('all'); });
    await act(async () => { await result.current.enableNative(); });
    rerender({ ...props(), frames: [arrived(withFile(3))] });
    expect(FakeNotification.all).toHaveLength(1);
    expect(FakeNotification.all[0]?.options.body ?? '').not.toContain('the secret');
    expect(FakeNotification.all[0]?.options.body).toContain('[spoiler]');
  });

  it('previews an image-only spoiler natively as [spoiler] and the shown name', async () => {
    visibility('hidden');
    vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [] });
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    await act(async () => { await Promise.resolve(); });
    act(() => { result.current.setPolicy('all'); });
    await act(async () => { await result.current.enableNative(); });
    rerender({ ...props(), frames: [arrived({ ...message(4, `${SPOILER_FILE_PREFIX}pic.png`), payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [9] } } })] });
    expect(FakeNotification.all[0]?.options.body).toBe('[spoiler] pic.png');
  });

  it('reads image-only spoilers whose names hold ", " in the center and natively, once the names are known', async () => {
    const comma = `${SPOILER_FILE_PREFIX}trip, day 1.png`;
    const body = `${comma}, ${SPOILER_FILE_PREFIX}other.png`;
    const payload = { schema: 'conch.file_attachment.v1', data: { file_ids: [11, 12] } };
    const want = '[spoiler] trip, day 1.png, [spoiler] other.png';
    forgetFileNames();
    rememberFileName(11, comma);
    rememberFileName(12, `${SPOILER_FILE_PREFIX}other.png`);
    const image: NotificationAlert = { id: 'comma', channel: 'general', message: { ...message(2, body), payload }, mention: false };
    const { container } = render(<NotificationCenter alerts={[image]} onOpen={vi.fn()} onClear={vi.fn()} />);
    fireEvent.click(screen.getByRole('button', { name: 'Notifications (1)' }));
    const row = screen.getByRole('button', { name: /New message in #general/ });
    expect(row.getAttribute('aria-label')).toContain(want);
    expect(row.textContent).toContain(want);
    expect(container.textContent).not.toContain(SPOILER_FILE_PREFIX);
    cleanup();

    visibility('hidden');
    vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [] });
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    await act(async () => { await Promise.resolve(); });
    act(() => { result.current.setPolicy('all'); });
    await act(async () => { await result.current.enableNative(); });
    rerender({ ...props(), frames: [arrived({ ...message(5, body), payload })] });
    expect(FakeNotification.all[0]?.options.body).toBe(want);
    forgetFileNames();
  });

  it('hides a spoiler in the center, its accessible name included', () => {
    const hidden: NotificationAlert = { id: 'two', channel: 'general', message: message(2, '@ada ||the answer is X||'), mention: true };
    render(<NotificationCenter alerts={[hidden]} onOpen={vi.fn()} onClear={vi.fn()} />);
    fireEvent.click(screen.getByRole('button', { name: 'Notifications (1)' }));
    const row = screen.getByRole('button', { name: /Mention in #general/ });
    expect(row.getAttribute('aria-label')).toContain('[spoiler]');
    expect(row.textContent).toContain('[spoiler]');
    expect(document.body.textContent).not.toContain('the answer is X');
    expect(row.getAttribute('aria-label')).not.toContain('the answer is X');
  });

  it('shows denied and unsupported fallbacks in settings', () => {
    FakeNotification.permission = 'denied';
    const view = render(<NotificationSettings policy="mentions" native={false} permission={Notification.permission} supported={true} onPolicy={() => undefined} onEnable={() => undefined} />);
    expect(screen.getByLabelText('Message notifications')).toHaveProperty('value', 'mentions');
    expect(screen.getByRole('group', { name: 'Sounds' })).toBeDefined();
    expect(screen.getByLabelText('Message sound')).toBeDefined();
    expect(screen.getByLabelText('Sound volume')).toBeDefined();
    expect(screen.getByText(/Browser permission is denied/).textContent).toContain('Alerts stay here');
    expect(screen.getByText(/you can allow it in your browser settings/)).toBeDefined();
    expect(screen.queryByRole('button', { name: 'Enable browser notifications' })).toBeNull();
    view.unmount();
    render(<NotificationSettings policy="off" native={false} permission="unsupported" supported={false} onPolicy={() => undefined} onEnable={() => undefined} />);
    expect(screen.getByText(/Browser notifications are not supported/).textContent).toContain('Alerts stay here');
  });

  it('offers to enable browser notifications and removes the button after permission is granted', async () => {
    function Settings() {
      const notifications = useNotifications({ ...props(), loaded: false });
      return (
        <NotificationSettings
          policy={notifications.policy}
          native={notifications.native}
          permission={notifications.browserPermission}
          supported={notifications.browserSupported}
          onPolicy={notifications.setPolicy}
          onEnable={() => { void notifications.enableNative(); }}
        />
      );
    }

    render(<Settings />);
    fireEvent.click(screen.getByRole('button', { name: 'Enable browser notifications' }));
    expect(FakeNotification.requestPermission).toHaveBeenCalledTimes(1);
    expect(await screen.findByText(/Browser notifications are on/)).toBeDefined();
    expect(screen.queryByRole('button', { name: 'Enable browser notifications' })).toBeNull();
  });

  it('calls them desktop notifications in the desktop build', () => {
    const original = platform.name;
    Object.defineProperty(platform, 'name', { value: 'desktop', configurable: true });
    try {
      render(<NotificationSettings policy="all" native={true} permission="granted" supported={true} onPolicy={() => undefined} onEnable={() => undefined} />);
      expect(screen.getByText(/Desktop notifications are on/)).toBeDefined();
      expect(document.body.textContent).not.toContain('Browser notifications');
    } finally {
      Object.defineProperty(platform, 'name', { value: original, configurable: true });
    }
  });

  // F20: the hint follows the choice, and keeps the channel-mute sentence.
  it.each([
    ['off', 'Notifications are off.'],
    ['mentions', 'You’re alerted when someone writes your name.'],
    ['all', 'You’re alerted for every new message.'],
  ] as const)('says what the %s policy does', (policy, line) => {
    render(<NotificationSettings policy={policy} native={false} permission="default" supported={true} onPolicy={() => undefined} onEnable={() => undefined} />);
    const hint = screen.getByText(/Channel mutes hide alerts/).textContent;
    expect(hint).toBe(`${line} Channel mutes hide alerts, not unread badges.`);
    expect(document.body.textContent).not.toContain('until you choose');
  });

  it('toggles channel mutes in settings', () => {
    const onToggleMute = vi.fn();
    render(<NotificationSettings policy="all" native={false} permission="default" supported={true} channels={channels} muted={new Set()} onPolicy={() => undefined} onEnable={() => undefined} onToggleMute={onToggleMute} />);
    fireEvent.click(screen.getByText('Channel mutes', { exact: true }));
    fireEvent.click(screen.getByLabelText('Mute notifications for #general'));
    expect(onToggleMute).toHaveBeenCalledWith(7);
  });
});

// Issue #845 (docs/design/message-editing.md §7.2): the events socket's
// conch.message_edited.v1 updates an alert's text in place. It never notifies,
// never matches a mention and never adds an alert: an edit is not a new message.
describe('an edited message', () => {
  const edited = (id: number, body: string, at: string, author = 3): MessageV2 => ({ ...message(id, body, author), edited_at: at });

  it('updates a held alert in place, and never notifies or counts', async () => {
    visibility('hidden');
    vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [] });
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    act(() => {
      result.current.setPolicy('all');
    });
    await act(async () => {
      await result.current.enableNative();
    });
    rerender({ ...props(), frames: [arrived(message(1, 'helo'))] });
    expect(result.current.alerts).toHaveLength(1);
    expect(FakeNotification.all).toHaveLength(1);
    rerender({ ...props(), frames: [arrived(message(1, 'helo')), changed(edited(1, 'hello', '2026-10-26T00:01:00Z'))] });
    expect(result.current.alerts).toHaveLength(1);
    expect(channelAlerts(result.current.alerts)[0]?.message.body).toBe('hello');
    expect(FakeNotification.all).toHaveLength(1);
    // A stale copy (an earlier edit, late) never replaces a later one.
    rerender({ ...props(), frames: [arrived(message(1, 'helo')), changed(edited(1, 'hel', '2026-10-26T00:00:30Z'))] });
    expect(channelAlerts(result.current.alerts)[0]?.message.body).toBe('hello');
  });

  it('adds nothing for a message it holds no alert of, even one that now names the viewer', () => {
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: props() });
    act(() => {
      result.current.setPolicy('mentions');
    });
    rerender({ ...props(), frames: [changed(edited(5, 'now with @ada', '2026-10-26T00:01:00Z'))] });
    expect(result.current.alerts).toHaveLength(0);
    expect(FakeNotification.all).toHaveLength(0);
  });
});

describe('message sounds', () => {
  it('keeps reconnect backlog alerts silent and resumes sounds for live delivery', async () => {
    const play = vi.spyOn(sounds, 'play').mockImplementation(() => undefined);
    const history = vi.spyOn(api, 'loadMessagesAscending').mockResolvedValue({ ok: true, complete: true, value: [message(1)] });
    const base = props();
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: base });
    await act(async () => { await Promise.resolve(); });
    act(() => { result.current.setPolicy('all'); });
    rerender({ ...base, eventsLive: false });
    history.mockResolvedValue({ ok: true, complete: true, value: Array.from({ length: 30 }, (_, i) => message(i + 2)) });
    rerender(base);
    await vi.waitFor(() => { expect(result.current.alerts).toHaveLength(10); });
    expect(play).not.toHaveBeenCalled();
    rerender({ ...base, frames: [arrived(message(32))] });
    expect(play.mock.calls).toEqual([['message']]);
    vi.restoreAllMocks();
  });

  it('sounds once for eligible live messages and excludes own, muted, off, non-mention, open focused and edits', () => {
    const play = vi.spyOn(sounds, 'play').mockImplementation(() => undefined);
    vi.spyOn(document, 'hasFocus').mockReturnValue(true);
    const base: Props = { ...props(), openChannel: 7 };
    const { result, rerender } = renderHook((p: Props) => useNotifications(p), { initialProps: base });
    act(() => { result.current.setPolicy('all'); });
    rerender({ ...base, frames: [arrived(message(1))] });
    expect(play).not.toHaveBeenCalled();
    rerender({ ...base, openChannel: null, frames: [arrived(message(2))] });
    rerender({ ...base, openChannel: null, frames: [arrived(message(2))] });
    expect(play).toHaveBeenCalledTimes(1);
    expect(play).toHaveBeenLastCalledWith('message');
    rerender({ ...base, openChannel: null, frames: [arrived(message(3, 'own', 2))] });
    act(() => { result.current.toggleMute(7); });
    rerender({ ...base, openChannel: null, frames: [arrived(message(4))] });
    act(() => { result.current.toggleMute(7); result.current.setPolicy('off'); });
    rerender({ ...base, openChannel: null, frames: [arrived(message(5))] });
    act(() => { result.current.setPolicy('mentions'); });
    rerender({ ...base, openChannel: null, frames: [arrived(message(6))] });
    rerender({ ...base, openChannel: null, frames: [changed(message(7, '@ada'))] });
    expect(play).toHaveBeenCalledTimes(1);
    rerender({ ...base, openChannel: null, frames: [arrived(message(8, '@ada'))] });
    expect(play).toHaveBeenCalledTimes(2);
    visibility('hidden');
    rerender({ ...base, frames: [arrived(message(9, '@ada'))] });
    expect(play).toHaveBeenCalledTimes(3);
    play.mockRestore();
    vi.restoreAllMocks();
  });
});

describe('direct message notifications', () => {
  const row = (last = 0) => ({ ...dmConversation(), revision: last, last_message_id: last, last_read_id: 0, unread: last });
  const snapshot = (last = 0): DMSnapshotV1 => ({ ...dmSnapshot(), conversations: [row(last)] });
  const direct = (id: number) => ({ ...dmMessage(), id, revision: id, body: `private words ${String(id)}` });
  const device = (origin: string, policy: 'off' | 'mentions' | 'all' = 'mentions') => {
    const dm = fakeDm({ snapshot: () => Promise.resolve({ ok: true, value: snapshot() }) });
    api.writeNotificationPreferences(origin, 3, { policy, muted: [], native: true });
    const initial: Props = { ...props(), origin, principal: { id: 3, name: 'Ada' }, dmApi: dm.api, onOpenDm: vi.fn() };
    return { dm, initial, ...renderHook((args: Props) => useNotifications(args), { initialProps: initial }) };
  };
  beforeEach(() => {
    FakeNotification.permission = 'granted';
    vi.spyOn(api, 'serverNotificationPreferences').mockResolvedValue({
      ok: true, value: { policy: 'off', muted: [], preview: false, quiet_when_unreachable: false },
    });
  });
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it.each([
    { name: 'two enabled devices', second: 'mentions', denied: false, alerts: 1, native: 2 },
    { name: 'the second device opts out', second: 'off', denied: false, alerts: 0, native: 1 },
    { name: 'the second platform denies notification permission', second: 'all', denied: true, alerts: 1, native: 1 },
  ] as const)('$name', async ({ second, denied, alerts, native }) => {
    visibility('hidden');
    const first = device('https://first.example');
    if (denied) FakeNotification.permission = 'denied';
    const other = device('https://second.example', second);
    await act(() => Promise.resolve());
    await act(() => {
      FakeNotification.permission = 'granted';
      first.dm.frames({ type: 'message', message: direct(1) });
      first.dm.frames({ type: 'message', message: direct(1) });
      if (denied) FakeNotification.permission = 'denied';
      other.dm.frames({ type: 'message', message: direct(1) });
      return Promise.resolve();
    });
    expect(first.result.current.alerts).toHaveLength(1);
    expect(other.result.current.alerts).toHaveLength(alerts);
    expect(FakeNotification.all).toHaveLength(native);
    for (const notification of FakeNotification.all) {
      expect(notification.title).toBe('New direct message from Grace');
      expect(notification.options.body).toBe('');
    }

    render(<NotificationCenter alerts={first.result.current.alerts} onOpen={first.result.current.openAlert} onClear={() => {}} />);
    fireEvent.click(screen.getByRole('button', { name: 'Notifications (1)' }));
    expect(screen.getByRole('button', { name: 'New direct message from Grace' })).toBeDefined();
    expect(screen.queryByText(/private words/)).toBeNull();
  });

  it('previews text only with permission and applies a DM mute, own block, and focused view', async () => {
    vi.mocked(api.serverNotificationPreferences).mockResolvedValue({
      ok: true, value: { policy: 'off', muted: [], preview: true, quiet_when_unreachable: false },
    });
    visibility('hidden');
    const first = device('https://first.example');
    await act(() => Promise.resolve());
    act(() => { first.dm.frames({ type: 'message', message: direct(1) }); });
    expect(FakeNotification.all[0]?.options.body).toBe('private words 1');
    act(() => { first.result.current.toggleDmMute(row().id); });
    act(() => { first.dm.frames({ type: 'message', message: direct(2) }); });
    expect(first.result.current.alerts).toHaveLength(0);
    act(() => { first.result.current.toggleDmMute(row().id); });
    first.rerender({ ...first.initial, blocked: new Set([row().peer_id]) });
    act(() => { first.dm.frames({ type: 'message', message: direct(3) }); });
    expect(first.result.current.alerts).toHaveLength(0);

    visibility('visible');
    vi.spyOn(document, 'hasFocus').mockReturnValue(true);
    first.rerender({ ...first.initial, openDm: row().id });
    act(() => { first.dm.frames({ type: 'message', message: direct(4) }); });
    expect(first.result.current.alerts).toHaveLength(0);
    expect(FakeNotification.all).toHaveLength(1);
  });

  it('dismisses only the edited DM preview in the center and native notifications', async () => {
    vi.mocked(api.serverNotificationPreferences).mockResolvedValue({
      ok: true, value: { policy: 'all', muted: [], preview: true, quiet_when_unreachable: false },
    });
    visibility('hidden');
    const first = device('https://first.example');
    await act(() => Promise.resolve());
    const original = direct(1);
    act(() => {
      first.dm.frames({ type: 'message', message: original });
      first.dm.frames({ type: 'message', message: direct(2) });
    });
    const center = () => <NotificationCenter alerts={first.result.current.alerts} onOpen={first.result.current.openAlert} onClear={() => {}} />;
    const view = render(center());
    fireEvent.click(screen.getByRole('button', { name: 'Notifications (2)' }));
    expect(screen.getByText(original.body)).toBeDefined();
    expect(FakeNotification.all[0]?.options.body).toBe(original.body);

    act(() => {
      first.dm.frames({ type: 'edited', frame: {
        schema: 'conch.dm_message_edited.v1',
        message: { ...original, body: 'public words', edited_at: at, revision: 3 },
      } });
      first.dm.frames({ type: 'message', message: original });
    });
    view.rerender(center());
    expect(screen.queryByText(original.body)).toBeNull();
    expect(screen.getByText('private words 2')).toBeDefined();
    expect(FakeNotification.all).toHaveLength(2);
    expect(FakeNotification.all[0]?.closed).toHaveBeenCalledTimes(1);
    expect(FakeNotification.all[1]?.closed).not.toHaveBeenCalled();
  });

  it('recovers a gap after reconnect, including a new conversation, and deduplicates live replay', async () => {
    visibility('hidden');
    const first = device('https://first.example');
    const other = device('https://second.example');
    const newRow = { ...row(1), id: 13 };
    const newMessage = { ...direct(1), conversation_id: newRow.id };
    vi.mocked(first.dm.api.history).mockImplementation((conversation, { after }) => Promise.resolve({
      ok: true,
      value: { order: 'asc', messages: conversation === newRow.id ? [newMessage] : [direct(1), direct(2), direct(3)].filter((message) => message.id > (after ?? 0)) },
    }));

    await act(() => Promise.resolve());
    act(() => {
      first.dm.frames({ type: 'message', message: direct(1) });
      other.dm.frames({ type: 'message', message: direct(1) });
      first.dm.frames({ type: 'lost' });
      other.dm.frames({ type: 'message', message: direct(2) });
    });
    expect(FakeNotification.all).toHaveLength(3);
    await act(() => {
      first.dm.frames({ type: 'snapshot', snapshot: { ...snapshot(3), conversations: [row(3), newRow] } });
      first.dm.frames({ type: 'message', message: direct(3) });
      return Promise.resolve();
    });
    expect(first.dm.api.history).toHaveBeenCalledWith(row().id, { order: 'asc', after: 1 });
    expect(first.dm.api.history).toHaveBeenCalledWith(newRow.id, { order: 'asc', after: 0 });
    expect(FakeNotification.all.map((found) => found.options.tag)).toEqual([
      'dm:12:1', 'dm:12:1', 'dm:12:2', 'dm:12:3', 'dm:12:2', 'dm:13:1',
    ]);
    expect(first.result.current.alerts).toHaveLength(3);
  });

  // Reading (issue #3812). The stream says a conversation changed both for a
  // mark made on this page and for one made on another device; a snapshot, after
  // a reconnect or a poll, carries the mark too.
  const marked = (lastRead: number, last = lastRead) => ({ ...row(last), last_read_id: lastRead, unread: last - lastRead });

  it.each(['the changed signal', 'a snapshot'] as const)('clears a DM’s alerts up to the message read, on %s', async (way) => {
    visibility('hidden');
    const first = device('https://first.example', 'all');
    const otherRow = { ...row(), id: 13 };
    vi.mocked(first.dm.api.get).mockImplementation((id) => Promise.resolve({ ok: true, value: id === 13 ? otherRow : row() }));
    await act(() => Promise.resolve());
    await act(() => {
      first.dm.frames({ type: 'message', message: direct(1) });
      first.dm.frames({ type: 'message', message: direct(2) });
      first.dm.frames({ type: 'message', message: direct(3) });
      first.dm.frames({ type: 'message', message: { ...direct(1), conversation_id: 13 } });
      return Promise.resolve();
    });
    first.rerender({ ...first.initial, frames: [arrived(message(9, 'hello', 4))] });
    expect(first.result.current.alerts).toHaveLength(5);

    vi.mocked(first.dm.api.get).mockResolvedValue({ ok: true, value: marked(2, 3) });
    vi.mocked(first.dm.api.history).mockResolvedValue({ ok: true, value: { order: 'asc', messages: [] } });
    await act(() => {
      first.dm.frames(way === 'a snapshot' ? { type: 'snapshot', snapshot: { ...snapshot(), conversations: [marked(2, 3)] } } : { type: 'changed', conversation: row().id });
      return Promise.resolve();
    });
    const left = first.result.current.alerts;
    expect(left.map((a) => ('conversation' in a ? `${String(a.conversation)}:${String(a.messageId)}` : 'channel'))).toEqual(['12:3', '13:1', 'channel']);
    expect(FakeNotification.all.map((n) => n.closed.mock.calls.length)).toEqual([1, 1, 0, 0, 0]);
    // The mark is read, never written: only the reader's own device marks.
    expect(first.dm.api.markRead).not.toHaveBeenCalled();
  });

  it('counts a message that arrives while the mark is being read, and does not announce one already read', async () => {
    visibility('hidden');
    const first = device('https://first.example');
    const answer = later<DmResult<DMConversationV1>>();
    await act(() => Promise.resolve());
    await act(() => {
      first.dm.frames({ type: 'message', message: direct(1) });
      return Promise.resolve();
    });
    vi.mocked(first.dm.api.get).mockReturnValue(answer.promise);
    await act(() => {
      first.dm.frames({ type: 'changed', conversation: row().id });
      first.dm.frames({ type: 'message', message: direct(3) });
      return Promise.resolve();
    });
    await act(() => {
      answer.resolve({ ok: true, value: marked(2, 3) });
      return Promise.resolve();
    });
    // Message 2 was read before this page heard of it.
    await act(() => {
      first.dm.frames({ type: 'message', message: direct(2) });
      return Promise.resolve();
    });
    expect(first.result.current.alerts.map((a) => ('messageId' in a ? a.messageId : null))).toEqual([3]);
    expect(FakeNotification.all.map((n) => n.options.tag)).toEqual(['dm:12:1', 'dm:12:3']);
  });

  it.each(['allowed', 'revoked', 'revoked during check', 'logout during check', 'logout before click'] as const)(
    'confirms access on click with %s', async (outcome) => {
      visibility('hidden');
      vi.spyOn(window, 'focus').mockImplementation(() => undefined);
      const first = device('https://first.example');
      const other = device('https://second.example');
      const response = later<DmResult<DMConversationV1>>();
      vi.mocked(first.dm.api.get).mockReturnValue(response.promise);
      await act(() => Promise.resolve());
      act(() => {
        first.dm.frames({ type: 'message', message: direct(1) });
        other.dm.frames({ type: 'message', message: direct(1) });
      });
      expect(FakeNotification.all).toHaveLength(2);
      const click = FakeNotification.all[0]?.onclick;
      expect(click).toBeTypeOf('function');
      const logout = () => {
        first.rerender({ ...first.initial, signedIn: false, principal: null, dmApi: null });
      };
      if (outcome === 'logout before click') logout();
      act(() => { click?.(); });
      expect(first.initial.onOpenDm).not.toHaveBeenCalled();
      if (outcome === 'logout during check') logout();
      await act(() => {
        if (outcome === 'revoked during check') first.dm.frames({ type: 'access-lost' });
        response.resolve(outcome === 'revoked' ? { ok: false, failure: 'unauthorized' } : { ok: true, value: row() });
        return Promise.resolve();
      });
      expect(first.dm.api.get).toHaveBeenCalledTimes(outcome === 'logout before click' ? 0 : 1);
      if (outcome === 'allowed') expect(first.initial.onOpenDm).toHaveBeenCalledWith(row().id);
      else expect(first.initial.onOpenDm).not.toHaveBeenCalled();
      expect(other.result.current.alerts).toHaveLength(1);
    },
  );
});
