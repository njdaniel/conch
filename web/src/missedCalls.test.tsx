import { act, cleanup, fireEvent, render, renderHook, screen } from '@testing-library/react';
import { useLayoutEffect } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from './api';
import type { ApiResult } from './api';
import { fake as fakeDm, fixture } from './dm/testkit';
import { MissedCallFeed, maxMissedCallPages, missedCallAlertId, missedCallTitle, useMissedCalls, type PendingRead } from './missedCalls';
import { NotificationCenter } from './NotificationCenter';
import type { ListPendingNotificationsResponseV2, MissedCallNotificationV1, PrivateCallV1 } from './schema/generated';
import { listPendingNotificationsResponseV2, privateCallStateV1Schema } from './schema/generated';
import { fromServer } from './schema/validate';
import { personHub, type PersonEvent, type PersonHub, type PersonSubscriber } from './state/personHub';
import { useNotifications } from './useNotifications';
import { noFrames } from './useFrames';

// Missed calls in the notification feed (issue #2240).

// settle lets the effects, the read and the renders they cause run out.
const settle = () => act(async () => { await new Promise((resolve) => { setTimeout(resolve, 0); }); });

const entry = (id = 'k3Vd9QmTz0Lp7XwR2aNcYb', revision = 2): MissedCallNotificationV1 => ({
  ...fixture<MissedCallNotificationV1>('missed-call-notification-v1'), call_id: id, revision,
});

const page = (calls: MissedCallNotificationV1[], cursor: string | undefined, more = false): ApiResult<ListPendingNotificationsResponseV2> => ({
  ok: true, value: { summaries: [], ...(calls.length === 0 ? {} : { missed_calls: calls }), ...(cursor === undefined ? {} : { cursor }), more },
});

// A read that answers from a list of pages, one per call, and remembers the
// cursor each was asked from.
function reads(answers: ApiResult<ListPendingNotificationsResponseV2>[]) {
  const asked: string[] = [];
  const read: PendingRead = (after) => {
    asked.push(after);
    return Promise.resolve(answers.shift() ?? page([], after === '' ? undefined : after));
  };
  return { read, asked };
}

function fakeHub() {
  const subscribers = new Set<PersonSubscriber>();
  const hub: PersonHub = {
    subscribe: (subscriber) => {
      subscribers.add(subscriber);
      return () => { subscribers.delete(subscriber); };
    },
  };
  const tell = (event: PersonEvent) => { for (const s of subscribers) s.receive(event); };
  return { hub, subscribers, tell };
}

const missedFrame = (role: PrivateCallV1['role'], state: PrivateCallV1['state'] = 'missed'): PersonEvent => ({
  connection: 1,
  frame: { kind: 'call', frame: { schema: privateCallStateV1Schema, call: { ...fixture<PrivateCallV1>('private-call-v1-missed'), role, state } } },
});

describe('the missed-call fixtures', () => {
  it('read as a page an old client also reads', () => {
    const doc = fixture<unknown>('list-pending-notifications-response-v2-missed-call');
    expect(fromServer(listPendingNotificationsResponseV2)(doc)).toEqual([]);
    // A bundle built before missed_calls drops the key it does not declare
    // and keeps every summary.
    const old = { ...(doc as Record<string, unknown>) };
    delete old.missed_calls;
    expect(fromServer(listPendingNotificationsResponseV2)(old)).toEqual([]);
  });

  it('name and title an entry', () => {
    expect(missedCallAlertId(entry('abc', 3))).toBe('call:abc:3');
    expect(missedCallTitle(entry())).toBe('Missed call from Grace');
    expect(missedCallTitle(fixture<MissedCallNotificationV1>('missed-call-notification-v1-unnamed'))).toBe('Missed call');
  });
});

describe('MissedCallFeed', () => {
  it('walks the pages from its cursor and gives each attempt once', async () => {
    const { read, asked } = reads([
      page([entry('a')], 'c1', true),
      page([entry('b')], 'c2'),
      page([entry('b'), entry('c')], 'c3'),
    ]);
    const feed = new MissedCallFeed(read);
    expect((await feed.next()).map((e) => e.call_id)).toEqual(['a', 'b']);
    expect((await feed.next()).map((e) => e.call_id)).toEqual(['c']);
    expect(asked).toEqual(['', 'c1', 'c2']);
  });

  it('treats a new revision of an attempt as a new entry', async () => {
    const { read } = reads([page([entry('a', 2), entry('a', 2), entry('a', 3)], 'c1')]);
    expect((await new MissedCallFeed(read).next()).map(missedCallAlertId)).toEqual(['call:a:2', 'call:a:3']);
  });

  it('starts again after a refused cursor, without repeating', async () => {
    const { read, asked } = reads([
      page([entry('a')], 'c1'),
      { ok: false, failure: 'invalid', status: 400, code: 'invalid_request' },
      page([entry('a'), entry('b')], 'd1'),
    ]);
    const feed = new MissedCallFeed(read);
    await feed.next();
    expect((await feed.next()).map((e) => e.call_id)).toEqual(['b']);
    expect(asked).toEqual(['', 'c1', '']);
  });

  it('stops on a failure, a stalled cursor and the page bound', async () => {
    const failed = reads([{ ok: false, failure: 'network' }]);
    expect(await new MissedCallFeed(failed.read).next()).toEqual([]);
    const stalled = reads([page([], 'c1', true), page([], 'c1', true)]);
    await new MissedCallFeed(stalled.read).next();
    expect(stalled.asked).toEqual(['', 'c1']);
    let n = 0;
    const endless: PendingRead = () => Promise.resolve(page([], `c${String(++n)}`, true));
    const spy = vi.fn(endless);
    await new MissedCallFeed(spy).next();
    expect(spy).toHaveBeenCalledTimes(maxMissedCallPages);
  });
});

describe('useMissedCalls', () => {
  afterEach(cleanup);

  it('ignores an old account’s live frames before its subscription cleans up', () => {
    const { hub, tell } = fakeHub();
    const { read } = reads([]);
    const first = vi.fn();
    const second = vi.fn();
    const view = renderHook(({ scope }) => {
      useMissedCalls({ enabled: true, scope, receive: scope === 'first' ? first : second, clear: vi.fn(), read, hub });
      useLayoutEffect(() => {
        if (scope === 'second') tell(missedFrame('callee'));
      }, [scope]);
    }, { initialProps: { scope: 'first' } });
    view.rerender({ scope: 'second' });
    expect(first).not.toHaveBeenCalled();
    expect(second).not.toHaveBeenCalled();
  });

  it('reads at once, on each open and on the callee\'s missed ring, and clears on access loss', async () => {
    const { hub, tell, subscribers } = fakeHub();
    const { read, asked } = reads([page([entry('a')], 'c1'), page([], 'c1'), page([entry('b')], 'c2')]);
    const receive = vi.fn();
    const clear = vi.fn();
    const view = renderHook(() => { useMissedCalls({ enabled: true, scope: 'https://x/3', receive, clear, read, hub }); });
    await act(() => Promise.resolve());
    expect(receive).toHaveBeenLastCalledWith([entry('a')], false);
    await act(() => { tell({ connection: 2, open: true }); return Promise.resolve(); });
    expect(asked).toEqual(['', 'c1']);
    // A frame of the caller's side, or of another state, reads nothing.
    await act(() => { tell(missedFrame('caller')); tell(missedFrame('callee', 'declined')); return Promise.resolve(); });
    expect(asked).toHaveLength(2);
    expect(receive).toHaveBeenCalledTimes(1);
    // The callee's missed ring is given at once, then the feed is read.
    await act(() => { tell(missedFrame('callee')); return Promise.resolve(); });
    expect(receive).toHaveBeenNthCalledWith(2, [expect.objectContaining({ call_id: 'c4Kq9ZxT2mWb7LpR1vNs3A', revision: 2, conversation_id: 12, caller_id: 3 })], true);
    expect(receive).toHaveBeenLastCalledWith([entry('b')], false);
    expect(receive).toHaveBeenCalledTimes(3);
    // The same frame again gives nothing new.
    await act(() => { tell(missedFrame('callee')); return Promise.resolve(); });
    expect(receive).toHaveBeenCalledTimes(3);
    act(() => { tell({ connection: 2, accessLost: true }); });
    expect(clear).toHaveBeenCalledOnce();
    view.unmount();
    expect(subscribers.size).toBe(0);
  });

  it('does nothing while disabled', async () => {
    const { hub, subscribers } = fakeHub();
    const read = vi.fn<PendingRead>();
    renderHook(() => { useMissedCalls({ enabled: false, scope: 'https://x/3', receive: vi.fn(), clear: vi.fn(), read, hub }); });
    await act(() => Promise.resolve());
    expect(read).not.toHaveBeenCalled();
    expect(subscribers.size).toBe(0);
  });
});

describe('the notification feed', () => {
  const hubSubscribers = new Set<PersonSubscriber>();
  // A ring Ada (3) missed from Grace (5) in conversation 12.
  const liveCall = 'c4Kq9ZxT2mWb7LpR1vNs3A';
  const tellRing = (role: PrivateCallV1['role'] = 'callee') => act(() => {
    const event = missedFrame(role);
    if ('frame' in event && event.frame.kind === 'call' && event.frame.frame.schema === privateCallStateV1Schema) {
      event.frame.frame.call = { ...event.frame.frame.call, caller_id: 5, callee_id: 3 };
    }
    for (const s of hubSubscribers) s.receive(event);
    return Promise.resolve();
  });
  beforeEach(() => {
    vi.spyOn(api, 'serverNotificationPreferences').mockResolvedValue({
      ok: true, value: { policy: 'mentions', muted: [], preview: false, quiet_when_unreachable: false },
    });
    // The tab's person stream is not opened here: with no sign-in it would
    // say access was lost at once.
    // Frames are told to the subscribers here instead.
    hubSubscribers.clear();
    vi.spyOn(personHub, 'subscribe').mockImplementation((subscriber) => {
      hubSubscribers.add(subscriber);
      return () => { hubSubscribers.delete(subscriber); };
    });
  });
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    localStorage.clear();
  });

  const hook = (pending: PendingRead, extra: Partial<Parameters<typeof useNotifications>[0]> = {}) => {
    const origin = 'https://missed.example';
    api.writeNotificationPreferences(origin, 3, { policy: 'mentions', muted: [], native: false });
    vi.spyOn(api, 'pendingNotificationsV2').mockImplementation(pending);
    const onOpenDm = vi.fn();
    const dm = fakeDm();
    const props: Parameters<typeof useNotifications>[0] = {
      signedIn: true, origin, principal: { id: 3, name: 'Ada' }, channels: [], loaded: true, eventsLive: true,
      frames: noFrames, onOpen: vi.fn(), dmApi: dm.api, onOpenDm, ...extra,
    };
    return { onOpenDm, dm, ...renderHook((p: typeof props) => useNotifications(p), { initialProps: props }) };
  };

  it('shows a missed call once and opens its conversation', async () => {
    const pending = vi.fn<PendingRead>(() => Promise.resolve(page([entry()], 'c1')));
    const { result, onOpenDm, dm } = hook(pending);
    await settle();
    await settle();
    expect(result.current.alerts).toHaveLength(1);
    const [alert] = result.current.alerts;
    expect(alert?.id).toBe('call:k3Vd9QmTz0Lp7XwR2aNcYb:2');

    render(<NotificationCenter alerts={result.current.alerts} onOpen={result.current.openAlert} onClear={() => {}} />);
    fireEvent.click(screen.getByRole('button', { name: 'Notifications (1)' }));
    vi.mocked(dm.api.get).mockResolvedValue({ ok: true, value: { ...fixture('dm-conversation-v1'), id: 12 } });
    await act(() => { fireEvent.click(screen.getByRole('button', { name: 'Missed call from Grace' })); return Promise.resolve(); });
    await settle();
    expect(dm.api.get).toHaveBeenCalledWith(12);
    expect(onOpenDm).toHaveBeenCalledWith(12);
    expect(result.current.alerts).toHaveLength(0);
  });

  // Issue #2881: the entry stays pending for its conversation, the alert
  // opened or not, until a read mark ends it.
  it('holds each entry as pending for its conversation until its read mark', async () => {
    const pending = vi.fn<PendingRead>(() => Promise.resolve(page([entry()], 'c1')));
    const { result } = hook(pending, { blocked: new Set([5]) });
    await settle();
    await settle();
    expect(result.current.alerts).toHaveLength(0);
    expect([...result.current.missedCalls]).toEqual([[12, 'call:k3Vd9QmTz0Lp7XwR2aNcYb:2']]);
    // A mark for an older entry of the conversation leaves the newer one.
    act(() => { result.current.missedCallRead(12, 'call:k3Vd9QmTz0Lp7XwR2aNcYb:1'); });
    expect(result.current.missedCalls.size).toBe(1);
    act(() => { result.current.missedCallRead(12, 'call:k3Vd9QmTz0Lp7XwR2aNcYb:2'); });
    expect(result.current.missedCalls.size).toBe(0);
  });

  // The feed gives the entry on its first read only, so a record held after
  // a change is the old one, not a refill.
  const once = () => {
    let first = true;
    return vi.fn<PendingRead>(() => {
      const answer = first ? page([entry()], 'c1') : page([], undefined);
      first = false;
      return Promise.resolve(answer);
    });
  };

  it('drops the pending record for another account, another server, no DM API, or lost access', async () => {
    for (const o of ['https://missed.example', 'https://other.example']) for (const a of [3, 4]) api.writeNotificationPreferences(o, a, { policy: 'mentions', muted: [], native: false });
    const changes: readonly [string, (p: Parameters<typeof useNotifications>[0]) => Parameters<typeof useNotifications>[0]][] = [
      ['account', (p) => ({ ...p, principal: { id: 4, name: 'Bea' } })],
      ['origin', (p) => ({ ...p, origin: 'https://other.example' })],
      ['no DM API', (p) => ({ ...p, dmApi: null })],
    ];
    for (const [name, change] of changes) {
      const pending = once();
      const view = hook(pending);
      await settle();
      await settle();
      expect(view.result.current.missedCalls.size, name).toBe(1);
      const props: Parameters<typeof useNotifications>[0] = {
        signedIn: true, origin: 'https://missed.example', principal: { id: 3, name: 'Ada' }, channels: [], loaded: true, eventsLive: true,
        frames: noFrames, onOpen: vi.fn(), dmApi: view.dm.api, onOpenDm: view.onOpenDm,
      };
      view.rerender(change(props));
      await settle();
      await settle();
      expect(view.result.current.missedCalls.size, name).toBe(0);
      view.unmount();
    }

    const view = hook(once());
    await settle();
    await settle();
    expect(view.result.current.missedCalls.size).toBe(1);
    act(() => { for (const s of hubSubscribers) s.receive({ connection: 2, accessLost: true }); });
    expect(view.result.current.missedCalls.size).toBe(0);
    expect(view.result.current.alerts).toHaveLength(0);
  });

  it('honours a block, a DM mute and the policy off', async () => {
    const pending = vi.fn<PendingRead>(() => Promise.resolve(page([entry()], 'c1')));
    const blocked = hook(pending, { blocked: new Set([5]) });
    await settle();
    await settle();
    expect(blocked.result.current.alerts).toHaveLength(0);
    blocked.unmount();
    localStorage.clear();

    const mutedOrigin = 'https://muted.example';
    api.writeNotificationPreferences(mutedOrigin, 3, { policy: 'mentions', muted: [], mutedDms: [12], native: false });
    const muted = renderHook(() => useNotifications({
      signedIn: true, origin: mutedOrigin, principal: { id: 3, name: 'Ada' }, channels: [], loaded: true, eventsLive: true,
      frames: noFrames, onOpen: vi.fn(), dmApi: fakeDm().api,
    }));
    await settle();
    await settle();
    expect(pending).toHaveBeenCalled();
    expect(muted.result.current.alerts).toHaveLength(0);
    muted.unmount();
    localStorage.clear();

    const off = vi.fn<PendingRead>(() => Promise.resolve(page([entry()], 'c1')));
    const origin = 'https://off.example';
    api.writeNotificationPreferences(origin, 3, { policy: 'off', muted: [], native: false });
    vi.spyOn(api, 'pendingNotificationsV2').mockImplementation(off);
    const view = renderHook(() => useNotifications({
      signedIn: true, origin, principal: { id: 3, name: 'Ada' }, channels: [], loaded: true, eventsLive: true,
      frames: noFrames, onOpen: vi.fn(), dmApi: fakeDm().api,
    }));
    await settle();
    expect(off).not.toHaveBeenCalled();
    expect(view.result.current.alerts).toHaveLength(0);
    view.unmount();
  });

  it('shows a missed ring seen live when the feed has nothing (the policy off on the server)', async () => {
    const pending = vi.fn<PendingRead>((after) => Promise.resolve(page([], after === '' ? undefined : after)));
    const { result, dm } = hook(pending);
    vi.mocked(dm.api.get).mockResolvedValue({ ok: true, value: fixture('dm-conversation-v1') });
    await settle();
    expect(result.current.alerts).toHaveLength(0);
    // The caller's own side of the attempt shows nothing.
    await tellRing('caller');
    await settle();
    expect(result.current.alerts).toHaveLength(0);
    await tellRing();
    await settle();
    await settle();
    expect(dm.api.get).toHaveBeenCalledWith(12);
    expect(result.current.alerts.map((a) => [a.id, 'title' in a ? a.title : ''])).toEqual([[`call:${liveCall}:2`, 'Missed call from Grace']]);
    await tellRing();
    await settle();
    expect(result.current.alerts).toHaveLength(1);
  });

  it('shows a ring seen live and then in the feed once', async () => {
    const { read } = reads([page([], undefined), page([entry(liveCall)], 'c1')]);
    const pending = vi.fn(read);
    const { result, dm } = hook(pending);
    vi.mocked(dm.api.get).mockResolvedValue({ ok: true, value: fixture('dm-conversation-v1') });
    await settle();
    await tellRing();
    await settle();
    await settle();
    expect(pending).toHaveBeenCalledTimes(2);
    expect(result.current.alerts.map((a) => a.id)).toEqual([`call:${liveCall}:2`]);
  });

  it('honours a block and a DM mute for a ring seen live', async () => {
    const empty = vi.fn<PendingRead>(() => Promise.resolve(page([], undefined)));
    const blocked = hook(empty, { blocked: new Set([5]) });
    await settle();
    await tellRing();
    await settle();
    expect(blocked.result.current.alerts).toHaveLength(0);
    blocked.unmount();
    localStorage.clear();

    const origin = 'https://muted-live.example';
    api.writeNotificationPreferences(origin, 3, { policy: 'mentions', muted: [], mutedDms: [12], native: false });
    const muted = renderHook(() => useNotifications({
      signedIn: true, origin, principal: { id: 3, name: 'Ada' }, channels: [], loaded: true, eventsLive: true,
      frames: noFrames, onOpen: vi.fn(), dmApi: fakeDm().api,
    }));
    await settle();
    await tellRing();
    await settle();
    expect(muted.result.current.alerts).toHaveLength(0);
    muted.unmount();
  });
});
