// Channel notices (issue #3189): held by id, drawn between the messages by
// time, and only within the window of messages loaded.
import { describe, expect, it } from 'vitest';
import { parseEventFrame } from '../agents/frames';
import type { ChannelNoticeV1 } from '../schema/generated';
import type { MessageV2 } from '../schema/message';
import { chatFor, chatReducer, initialChat, type ChatState } from './messages';
import { mergeNotices, noticesInWindow, timeline, type TimelineItem } from './notices';

const notice = (id: number, at: string, extra: Partial<ChannelNoticeV1> = {}): ChannelNoticeV1 => ({
  schema: 'conch.channel_notice.v1',
  id,
  channel_id: 7,
  kind: 'bot_joined',
  created_at: at,
  body: `notice ${String(id)}`,
  ...extra,
});
const message = (id: number, at: string): MessageV2 => ({ schema: 'conch.message.v2', id, channel_id: 7, author_id: 2, created_at: at, body: `message ${String(id)}` });
const rows = (items: readonly TimelineItem[]) => items.map((item) => (item.kind === 'message' ? `m${String(item.message.id)}` : `n${String(item.notice.id)}`));

const t1 = '2026-12-20T10:00:00.000Z';
const t2 = '2026-12-20T10:05:00.000Z';
const t3 = '2026-12-20T10:10:00.000Z';
const t4 = '2026-12-20T10:15:00.000Z';

describe('timeline', () => {
  it('puts each notice between the messages around it in time', () => {
    expect(rows(timeline([message(1, t1), message(2, t3)], [notice(1, t2), notice(2, t4)]))).toEqual(['m1', 'n1', 'm2', 'n2']);
  });

  it('puts a notice at the same instant as a message after the message', () => {
    expect(rows(timeline([message(1, t1), message(2, t2)], [notice(1, t1), notice(2, t2)]))).toEqual(['m1', 'n1', 'm2', 'n2']);
  });

  it('orders notices at the same instant by id, and one before every message first', () => {
    expect(rows(timeline([message(5, t3)], [notice(3, t2), notice(2, t2), notice(1, t1)]))).toEqual(['n1', 'n2', 'n3', 'm5']);
  });

  it('keeps the messages in the order given', () => {
    expect(rows(timeline([message(1, t1), message(2, t2), message(3, t3)], []))).toEqual(['m1', 'm2', 'm3']);
    expect(rows(timeline([], [notice(2, t2), notice(1, t1)]))).toEqual(['n1', 'n2']);
  });
});

describe('noticesInWindow', () => {
  const notices = [notice(1, t1), notice(2, t2), notice(3, t3), notice(4, t4)];

  it('leaves out notices older than the oldest message loaded while older history is not', () => {
    expect(noticesInWindow(notices, [message(10, t2), message(11, t3)], false).map((n) => n.id)).toEqual([2, 3, 4]);
  });

  it('shows every notice when the whole history is loaded', () => {
    expect(noticesInWindow(notices, [message(10, t2)], true).map((n) => n.id)).toEqual([1, 2, 3, 4]);
  });

  it('shows every notice when the channel has no messages', () => {
    expect(noticesInWindow(notices, [], false).map((n) => n.id)).toEqual([1, 2, 3, 4]);
  });

  it('dedupes by id and sorts by time', () => {
    const shown = noticesInWindow([notice(3, t3), notice(1, t1), notice(3, t3), notice(2, t1)], [], true);
    expect(shown.map((n) => n.id)).toEqual([1, 2, 3]);
  });
});

describe('mergeNotices', () => {
  it('keeps one copy of a notice that arrives twice, and returns the map held when nothing is new', () => {
    const held = mergeNotices(undefined, [notice(1, t1)]);
    expect([...held.keys()]).toEqual([1]);
    expect(mergeNotices(held, [notice(1, t1, { body: 'again' })])).toBe(held);
    expect(mergeNotices(held, [notice(1, t1, { body: 'again' })]).get(1)?.body).toBe('notice 1');
    expect([...mergeNotices(held, [notice(2, t2), notice(2, t2)]).keys()]).toEqual([1, 2]);
  });
});

describe('a notice reaching the chat (noticesLoaded)', () => {
  const loaded = (state: ChatState, notices: readonly ChannelNoticeV1[], channelId = 7) =>
    chatReducer(state, { type: 'noticesLoaded', channel: 'general', channelId, notices });
  const held = (state: ChatState) => [...(chatFor(state, 'general').channelNotices?.keys() ?? [])];
  const opened = chatReducer(chatReducer(initialChat, { type: 'historyLoading', channel: 'general' }), { type: 'historyLoaded', channel: 'general', messages: [message(1, t1)], more: false });

  it('adds a notice of the channel', () => {
    expect(held(loaded(opened, [notice(1, t2)]))).toEqual([1]);
  });

  it('ignores a notice of another channel', () => {
    const state = loaded(opened, [notice(1, t2, { channel_id: 8 })]);
    expect(state).toBe(opened);
    expect(held(state)).toEqual([]);
  });

  it('ignores a duplicate id, changing nothing', () => {
    const once = loaded(opened, [notice(1, t2)]);
    expect(loaded(once, [notice(1, t2)])).toBe(once);
    expect(held(loaded(once, [notice(1, t2), notice(2, t3)]))).toEqual([1, 2]);
  });

  it('keeps the notices across a history reload, and leaves the messages alone', () => {
    const once = loaded(opened, [notice(1, t2)]);
    const again = chatReducer(once, { type: 'historyLoaded', channel: 'general', messages: [message(1, t1), message(2, t3)], more: false });
    expect(held(again)).toEqual([1]);
    expect(chatFor(once, 'general').byId.size).toBe(1);
  });
});

describe('the events socket frame', () => {
  it('reads a conch.channel_notice.v1 document as a channel notice', () => {
    const frame = parseEventFrame(JSON.stringify(notice(4, t1, { kind: 'bot_policy_changed', bots: 'self_hosted_only' })));
    expect(frame).toEqual({ kind: 'channelNotice', notice: notice(4, t1, { kind: 'bot_policy_changed', bots: 'self_hosted_only' }) });
  });

  it('keeps a notice of a kind this client does not know', () => {
    const frame = parseEventFrame(JSON.stringify(notice(5, t1, { kind: 'something_later' })));
    expect(frame?.kind).toBe('channelNotice');
  });

  it('drops a notice that does not validate', () => {
    expect(parseEventFrame(JSON.stringify({ ...notice(6, t1), body: 3 }))).toBeNull();
  });
});
