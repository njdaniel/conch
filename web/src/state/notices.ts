// Channel notices (issue #3189): lines the server writes into a channel's
// timeline, such as a bot joining or its disclosure changing. A notice is not a
// message: it has no author, is never edited or removed, takes no part in
// unread counts, notifications, read state, search or threads, and has an id
// sequence of its own. The conversation draws each one between the messages
// whose times surround it. Pure functions; the reducer in state/messages.ts
// holds them per channel.
import type { ChannelNoticeV1 } from '../schema/generated';
import type { MessageV2 } from '../schema/message';

// One row of the conversation's timeline: a message, or a notice between them.
export type TimelineItem =
  | { readonly kind: 'message'; readonly message: MessageV2 }
  | { readonly kind: 'notice'; readonly notice: ChannelNoticeV1 };

// mergeNotices adds notices to those held, by id: one that arrives twice (a
// live frame and a read that also holds it) is one. A notice is never edited,
// so the copy held stays.
export function mergeNotices(held: ReadonlyMap<number, ChannelNoticeV1> | undefined, incoming: readonly ChannelNoticeV1[]): ReadonlyMap<number, ChannelNoticeV1> {
  const base = held ?? new Map<number, ChannelNoticeV1>();
  let merged: Map<number, ChannelNoticeV1> | null = null;
  for (const notice of incoming) {
    if ((merged ?? base).has(notice.id)) continue;
    merged ??= new Map(base);
    merged.set(notice.id, notice);
  }
  return merged ?? base;
}

function timeOf(at: string): number {
  const ms = Date.parse(at);
  return Number.isNaN(ms) ? 0 : ms;
}

// byTime orders notices by created_at, then by id.
function byTime(a: ChannelNoticeV1, b: ChannelNoticeV1): number {
  return timeOf(a.created_at) - timeOf(b.created_at) || a.id - b.id;
}

// noticesInWindow is the notices to draw beside the messages loaded: each at
// or after the oldest message held. When the whole history is loaded
// (complete), or there is no message at all, every notice is drawn: nothing
// older is waiting to be read. Otherwise a notice older than the oldest
// message held waits for Load older, so it never shows above a gap. The
// result is deduplicated by id and in time order.
export function noticesInWindow(notices: Iterable<ChannelNoticeV1>, messages: readonly MessageV2[], complete: boolean): ChannelNoticeV1[] {
  const unique = new Map<number, ChannelNoticeV1>();
  for (const notice of notices) if (!unique.has(notice.id)) unique.set(notice.id, notice);
  const all = [...unique.values()].sort(byTime);
  if (complete || messages.length === 0) return all;
  let oldest = Infinity;
  for (const message of messages) oldest = Math.min(oldest, timeOf(message.created_at));
  return all.filter((notice) => timeOf(notice.created_at) >= oldest);
}

// timeline interleaves notices with messages by created_at. The messages keep
// their own (id) order; each notice goes before the first message later than
// it, so a notice and a message at the same instant read message, then notice.
// Notices after every message come last.
export function timeline(messages: readonly MessageV2[], notices: readonly ChannelNoticeV1[]): TimelineItem[] {
  const queue = [...notices].sort(byTime);
  const items: TimelineItem[] = [];
  let next = 0;
  for (const message of messages) {
    const at = timeOf(message.created_at);
    while (next < queue.length) {
      const notice = queue[next];
      if (notice === undefined || timeOf(notice.created_at) >= at) break;
      items.push({ kind: 'notice', notice });
      next++;
    }
    items.push({ kind: 'message', message });
  }
  for (; next < queue.length; next++) {
    const notice = queue[next];
    if (notice !== undefined) items.push({ kind: 'notice', notice });
  }
  return items;
}
