// The messages of each channel the tab has opened: what the server has told us,
// and what this tab has sent that the server has not yet confirmed. Pure
// reducer; src/api.ts and the socket feed it through App.
import { messageV2, type Audience, type MessageV2, type Payload } from '../schema/message';
import { fileAttachmentPayloadSchema, type FileAttachmentV1 } from '../schema/file';
import { attachmentPayload, type DraftAttachment } from './attachments';
import { fromServer } from '../schema/validate';
import type { ChannelNoticeV1 } from '../schema/generated';
import { mergeNotices } from './notices';

// The most messages held per channel. Messages arriving live push the oldest
// out (a pending send of our own is kept apart and never dropped). Loading
// older history never does: it stops instead, once another page would not fit
// (canLoadOlder), so the newest are never the ones lost.
export const maxHeld = 2000;

// The size of a page of history; see api.historyLimit.
export const pageSize = 100;

// The state of one message this tab is sending. A message becomes `Sent` by
// leaving this list: the server's copy is in `byId` and its id in `sentIds`.
// Status remains the small set the conversation draws; phase also distinguishes
// checking an uncertain send from making its first POST.
export type SendStatus = 'sending' | 'failed' | 'unconfirmed';
export type SendPhase = 'posting' | 'failed' | 'unconfirmed' | 'reconciling';

export interface PendingSend {
  // A local key; the server's id is not known until the POST returns.
  readonly localId: number;
  // The channel identity is frozen so a restored send cannot follow a reused name.
  readonly channelId: number;
  // The principal who started the send; only their server copy can reconcile it.
  readonly authorId: number;
  readonly body: string;
  // When it was typed (ms since the epoch), for the time shown beside it.
  readonly at: number;
  readonly status: SendStatus;
  readonly phase: SendPhase;
  // Who it goes to when not the whole channel; kept so a Retry goes to the same.
  readonly audience?: Audience;
  readonly threadRootId?: number;
  // A frozen composer-order snapshot. Ready fileIds and payload survive a
  // failed POST and are reused by Retry; local bytes remain available too.
  readonly attachments: readonly DraftAttachment[];
  readonly payload?: Payload;
  // The uploaded ids of its files that the server no longer has (issue #3943).
  // With one, the message was never stored and its payload can never be: only
  // new uploads send it.
  readonly lost?: readonly number[];
  // The server refused its files, and a removed message may be this one.
  readonly maybeRemoved?: boolean;
  // Only a server message after this id may reconcile the send. In particular,
  // an older identical message must not resolve an unconfirmed retry.
  readonly reconcileAfter: number;
  // A caller-owned unique requestId guards async answers when reset reuses localId.
  // It is optional only for compatibility with existing text-only callers.
  readonly requestId?: string;
}

export type HistoryStatus = 'idle' | 'loading' | 'ready' | 'error';

// The state of a request for the page below the oldest message held.
export type OlderStatus = 'idle' | 'loading' | 'error';

export interface ChannelChat {
  // The id is the identity of a message: one that arrives twice is one.
  readonly byId: ReadonlyMap<number, MessageV2>;
  // Safe envelopes survive a window replacement while older reads are in flight.
  readonly removed?: ReadonlyMap<number, MessageV2>;
  readonly pending: readonly PendingSend[];
  // Messages this tab sent and the POST confirmed, shown as `Sent`.
  readonly sentIds: ReadonlySet<number>;
  readonly history: HistoryStatus;
  // Head of the initial history page for this visit, preserved across remounts.
  readonly openingHead?: number;
  readonly older: OlderStatus;
  // Whether the server has nothing below the oldest message read: a page came
  // back shorter than asked for.
  readonly exhausted: boolean;
  // Whether older messages were dropped to stay within maxHeld.
  readonly trimmed: boolean;
  // Frames that failed the schema and were not shown.
  readonly dropped: number;
  readonly nextLocalId: number;
  // The distinct edited_at values seen for each message (issue #1031): the
  // page's count of its edits, from its own saves, frames and re-reads. A page
  // opened after the edits cannot know them; the server stays the authority.
  readonly edits: ReadonlyMap<number, ReadonlySet<string>>;
  // Messages a refusal has ended (the edit limit, the window or not editable):
  // never offered Edit again for the page's life.
  readonly final: ReadonlySet<number>;
  // The channel's notices (issue #3189), by their own id: server-written
  // lines drawn between the messages, never a message. Kept across history
  // reloads, since a notice is never edited or removed. Absent until the
  // first is read or arrives.
  readonly channelNotices?: ReadonlyMap<number, ChannelNoticeV1>;
}

export interface ChatState {
  readonly channels: Readonly<Record<string, ChannelChat>>;
}

export const initialChat: ChatState = { channels: {} };

const emptyChannel: ChannelChat = {
  byId: new Map(),
  pending: [],
  sentIds: new Set(),
  history: 'idle',
  older: 'idle',
  exhausted: false,
  trimmed: false,
  dropped: 0,
  nextLocalId: 1,
  edits: new Map(),
  final: new Set(),
};

export type ChatAction =
  | { readonly type: 'historyLoading'; readonly channel: string }
  // `more` is whether the page was full, so there may be older history.
  | { readonly type: 'historyLoaded'; readonly channel: string; readonly messages: readonly MessageV2[]; readonly more: boolean }
  | { readonly type: 'historyFailed'; readonly channel: string }
  // The window re-read after a reconnect: like historyLoaded, but a message
  // the socket delivered after the read began (an id beyond the page) is kept.
  // since is the newest id the read answers for: a held message up to it that
  // the read lacks is no longer the reader's to see (issue #3815). part is one
  // page on the way to the whole: what is held from its oldest id up to since
  // is put right by it at once, and what was missing above the oldest is added.
  | { readonly type: 'historyRefreshed'; readonly channel: string; readonly messages: readonly MessageV2[]; readonly more: boolean; readonly since?: number; readonly part?: boolean }
  // A message from the socket (already validated).
  // own: the message is the caller's, so it may stand for a pending send of
  // theirs whose POST has not answered yet (issue #490).
  | { readonly type: 'received'; readonly channel: string; readonly message: MessageV2; readonly own?: boolean }
  // An edited copy of a message the tab may hold (issue #845): the edit's own
  // answer, or the events socket's conch.message_edited.v1. Applied only to a
  // message held, under the client rule (isLater); never appended.
  | { readonly type: 'removed'; readonly channel: string; readonly message: MessageV2 }
  | { readonly type: 'edited'; readonly channel: string; readonly message: MessageV2 }
  // The server refused an edit for good (issue #1031): the limit, the window
  // closed or not editable. The message is final for the page's life.
  | { readonly type: 'editFinal'; readonly channel: string; readonly id: number }
  // A frame that was not a message of this schema or channel.
  | { readonly type: 'dropped'; readonly channel: string }
  // The channel's notices, read (GET /v1/channels/{channel}/notices) or one
  // live from the events socket (conch.channel_notice.v1). channelId is the
  // channel the read or socket is for: a notice of another channel is
  // ignored. A notice already held is ignored too.
  | { readonly type: 'noticesLoaded'; readonly channel: string; readonly channelId: number; readonly notices: readonly ChannelNoticeV1[] }
  | {
      readonly type: 'sending';
      readonly channel: string;
      readonly channelId: number;
      readonly authorId: number;
      readonly body: string;
      readonly at: number;
      readonly audience?: Audience;
      readonly threadRootId?: number;
      readonly attachments?: readonly DraftAttachment[];
      readonly payload?: Payload;
      readonly requestId?: string;
    }
  // The POST returned: the server's copy replaces the local one, by id.
  | { readonly type: 'sent'; readonly channel: string; readonly localId: number; readonly message: MessageV2; readonly requestId?: string }
  // unreadable: the lost file whose bytes the page can't read any more.
  | { readonly type: 'sendFailed'; readonly channel: string; readonly localId: number; readonly outcome: 'failed' | 'unconfirmed'; readonly requestId?: string; readonly lost?: readonly number[]; readonly unreadable?: number }
  // A lost file was uploaded again: its new id takes the old one's place.
  | { readonly type: 'uploadedAgain'; readonly channel: string; readonly localId: number; readonly requestId?: string; readonly was: number; readonly fileId: number }
  // An unconfirmed send is checked against history/live frames before a retry.
  | { readonly type: 'reconciling'; readonly channel: string; readonly localId: number; readonly requestId?: string }
  | { readonly type: 'reconciliationFailed'; readonly channel: string; readonly localId: number; readonly requestId?: string; readonly maybeRemoved?: boolean }
  // A click on Retry: the same text, files and target go out again, in the same place.
  | { readonly type: 'retrying'; readonly channel: string; readonly localId: number; readonly requestId?: string }
  | { readonly type: 'discard'; readonly channel: string; readonly localId: number; readonly requestId?: string }
  | { readonly type: 'olderLoading'; readonly channel: string }
  | { readonly type: 'olderLoaded'; readonly channel: string; readonly messages: readonly MessageV2[]; readonly more: boolean }
  | { readonly type: 'olderFailed'; readonly channel: string }
  // Channels renamed (issue #728), from the old name to the new: what is held
  // moves with each, history, pending sends and all.
  | { readonly type: 'renamed'; readonly names: ReadonlyMap<string, string> }
  // The channel held under this name was lost (issue #1027): nothing of it is
  // kept, so a later channel given the same name starts empty.
  | { readonly type: 'forget'; readonly channel: string }
  // Pending sends kept across an expired session or a reload return for the
  // same principal (issue #3813).
  | { readonly type: 'restored'; readonly pending: Readonly<Record<string, readonly PendingSend[]>> }
  | { readonly type: 'reset' };

// editedMs is when a copy of a message was last edited, in ms; a copy never
// edited is the earliest of all.
function editedMs(message: MessageV2): number {
  return message.edited_at === undefined ? -Infinity : Date.parse(message.edited_at);
}

// isLater is the client rule of message editing (docs/design/message-editing.md
// §7.1): a copy replaces the one held only if its edited_at is the same or
// later, absent counting as earliest. edited_at strictly increases per message,
// so a history page read before an edit but answered after its frame, two
// edit frames out of order and a replay overlap all leave the newest text.
export function isLater(incoming: MessageV2, held: MessageV2): boolean {
  if (held.removed === true) return incoming.removed === true;
  return incoming.removed === true || editedMs(incoming) >= editedMs(held);
}

// mergeMessages is the TUI's: a map by id, so a message held already is
// replaced by itself and never doubled, and never by an older copy of itself.
function merge(existing: ReadonlyMap<number, MessageV2>, incoming: readonly MessageV2[]): ReadonlyMap<number, MessageV2> {
  if (incoming.length === 0) return existing;
  const merged = new Map(existing);
  for (const message of incoming) {
    const held = merged.get(message.id);
    if (held === undefined || isLater(message, held)) merged.set(message.id, message);
  }
  return merged;
}

// newest keeps, of each message on a page, the copy held already when that one
// is the later: the page replaces what is held, but never with older text.
function newest(held: ReadonlyMap<number, MessageV2>, page: readonly MessageV2[]): readonly MessageV2[] {
  return page.map((message) => {
    const was = held.get(message.id);
    return was === undefined || isLater(message, was) ? message : was;
  });
}

// track counts each distinct edited_at seen on the incoming copies, whether or
// not the copy replaces the one held: an older copy is still a real edit.
function track(c: ChannelChat, incoming: readonly MessageV2[]): ChannelChat {
  let edits: Map<number, ReadonlySet<string>> | null = null;
  for (const message of incoming) {
    const at = message.edited_at;
    if (at === undefined || (edits ?? c.edits).get(message.id)?.has(at) === true) continue;
    edits ??= new Map(c.edits);
    edits.set(message.id, new Set(edits.get(message.id)).add(at));
  }
  return edits === null ? c : { ...c, edits };
}

// editsKnown is how many edits of a message the page has seen.
export function editsKnown(chat: ChannelChat, id: number): number {
  return chat.edits.get(id)?.size ?? 0;
}

// hold merges and keeps only the newest maxHeld.
function remember(base: ChannelChat, incoming: readonly MessageV2[]) {
  const removed = new Map(base.removed);
  for (const message of incoming) if (message.removed === true) removed.set(message.id, message);
  const messages = incoming.map((message) => removed.get(message.id) ?? message);
  return { channel: { ...base, removed }, messages };
}
function hold(base: ChannelChat, incoming: readonly MessageV2[]): ChannelChat {
  const safe = remember(base, incoming);
  const c = track(safe.channel, safe.messages);
  const merged = merge(c.byId, safe.messages);
  if (merged.size <= maxHeld) return merged === c.byId ? c : { ...c, byId: merged };
  const newest = [...merged.keys()].sort((a, b) => a - b).slice(merged.size - maxHeld);
  const keep = new Set(newest);
  return prune({ ...c, byId: new Map([...merged].filter(([id]) => keep.has(id))), trimmed: true });
}

// holdUnlessOld holds a message, but not the removal of one below the loaded
// window: that one is no neighbour of the oldest message held. Only the removal
// is remembered, so Load older goes on where it did, and a stale older page
// that arrives later shows the message as removed (issue #3855).
function holdUnlessOld(c: ChannelChat, message: MessageV2): ChannelChat {
  if (message.removed === true && !c.byId.has(message.id) && c.byId.size > 0 && message.id < oldestId(c)) return remember(c, [message]).channel;
  return hold(c, [message]);
}

// putRight drops or replaces what is held in the ids one page answers for: up
// to `since`, down to the page's oldest, or to the start with no more below.
// What the page has above the oldest held one and is not held is added: a send
// started next is then reconciled only with what comes after it. A page that
// says nothing new changes nothing, so nothing is drawn again.
function putRight(base: ChannelChat, page: readonly MessageV2[], more: boolean, since: number): ChannelChat {
  const { channel, messages } = remember(base, page);
  // Not from since: a page of newer messages alone says nothing about those
  // held, the newest of them included.
  const from = more ? messages.reduce((low, message) => Math.min(low, message.id), Infinity) : 0;
  const answered = new Map(newest(base.byId, messages).map((message) => [message.id, message]));
  const byId = new Map(base.byId);
  const oldest = Math.min(...base.byId.keys());
  let changed = false;
  for (const [id, message] of base.byId) {
    if (id < from || id > since) continue;
    const now = answered.get(id);
    if (now !== undefined && now.edited_at === message.edited_at && now.removed === message.removed) continue;
    changed = true;
    if (now === undefined) byId.delete(id);
    else byId.set(id, now);
  }
  for (const [id, message] of answered) {
    const held = base.byId.get(id);
    if (message === held || (held === undefined ? id < oldest : id <= since)) continue;
    changed = true;
    byId.set(id, message);
  }
  return changed ? reconcile(prune({ ...track(channel, messages), byId }), messages) : base;
}

// prune drops the edit counts and final marks of messages no longer held, so
// a long-lived channel does not grow without bound. A message evicted and
// later loaded again (Load older) may undercount and offer Edit until the
// server refuses: the server stays the authority.
function prune(c: ChannelChat): ChannelChat {
  const edits = [...c.edits].filter(([id]) => c.byId.has(id));
  const final = [...c.final].filter((id) => c.byId.has(id));
  if (edits.length === c.edits.size && final.length === c.final.size) return c;
  return { ...c, edits: new Map(edits), final: new Set(final) };
}

function update(state: ChatState, channel: string, change: (c: ChannelChat) => ChannelChat): ChatState {
  const current = state.channels[channel] ?? emptyChannel;
  return { channels: { ...state.channels, [channel]: change(current) } };
}

// known runs a change only on a channel that has an entry: a late answer for a
// channel the tab has since reset is dropped.
function known(state: ChatState, channel: string, change: (c: ChannelChat) => ChannelChat): ChatState {
  return state.channels[channel] === undefined ? state : update(state, channel, change);
}

function ownsSend(pending: PendingSend, action: { readonly localId: number; readonly requestId?: string }): boolean {
  return pending.localId === action.localId && (pending.requestId === undefined || pending.requestId === action.requestId);
}

function canReconcile(pending: PendingSend, message: MessageV2, sentIds: ReadonlySet<number>): boolean {
  return !sentIds.has(message.id) && pending.phase !== 'failed' && pending.channelId === message.channel_id && pending.authorId === message.author_id &&
    message.id > pending.reconcileAfter && sameSend(pending, message);
}

// Reconcile a page or live frame against each pending send at most once. This
// covers both the live-frame-before-POST race and a later history read used to
// settle an unconfirmed send. A server id already used for a send is never
// consumed again, including when history repeats it.
function reconcile(c: ChannelChat, incoming: readonly MessageV2[]): ChannelChat {
  let pending = c.pending;
  let sentIds = c.sentIds;
  for (const message of incoming) {
    const twin = pending.find((p) => canReconcile(p, message, sentIds));
    if (twin === undefined) continue;
    pending = pending.filter((p) => p.localId !== twin.localId);
    sentIds = new Set(sentIds).add(message.id);
  }
  return pending === c.pending && sentIds === c.sentIds ? c : { ...c, pending, sentIds };
}

export function chatReducer(state: ChatState, action: ChatAction): ChatState {
  switch (action.type) {
    case 'historyLoading':
      return update(state, action.channel, (c) => ({ ...c, history: 'loading' }));
    case 'historyLoaded':
      // The page replaces what was held: held messages from an earlier open may
      // be far below it, and keeping them would hide a gap. Older history is
      // reached again with Load older. A matching page can settle an uncertain
      // send; all other pending sends and sentIds stay.
      return update(state, action.channel, (c) =>
        reconcile(
          {
            ...prune(hold(track({ ...c, byId: new Map() }, action.messages), newest(c.byId, action.messages))),
            history: 'ready',
            openingHead: action.messages.reduce((head, message) => Math.max(head, message.id), 0),
            older: 'idle',
            trimmed: false,
            exhausted: !action.more,
          },
          action.messages,
        ),
      );
    case 'historyRefreshed':
      if (action.part === true) return known(state, action.channel, (c) => putRight(c, action.messages, action.more, action.since ?? 0));
      return update(state, action.channel, (c) => {
        const top = action.messages.reduce((m, x) => Math.max(m, x.id), action.since ?? 0);
        const after = [...c.byId.values()].filter((x) => x.id > top);
        return reconcile(
          {
            ...prune(hold(track({ ...c, byId: new Map() }, action.messages), [...newest(c.byId, action.messages), ...after])),
            history: 'ready',
            older: 'idle',
            trimmed: false,
            exhausted: !action.more,
          },
          action.messages,
        );
      });
    case 'historyFailed':
      return update(state, action.channel, (c) => ({ ...c, history: 'error' }));
    case 'received':
      return update(state, action.channel, (c) => {
        const message = action.message;
        if (message.edited_at !== undefined) {
          // An edit frame (issue #845) of a message not held is not a new
          // message: it is dropped, never appended. One newer than anything
          // held is a message the socket is sending for the first time that
          // was edited before it was sent (a replay after a reconnect), and
          // is shown. An edit never stands for a pending send.
          if (!c.byId.has(message.id) && message.id <= lastId(c)) return c;
          return hold(c, [message]);
        }
        // Only one's own frames may stand for a pending send. The oldest match
        // wins, so identical sends never show twice (issue #490).
        const held = holdUnlessOld(c, message);
        return action.own === true ? reconcile(held, [message]) : held;
      });
    case 'removed':
      return known(state, action.channel, (c) => holdUnlessOld(c, action.message));
    case 'edited':
      return known(state, action.channel, (c) => (c.byId.has(action.message.id) ? hold(c, [action.message]) : c));
    case 'editFinal':
      return known(state, action.channel, (c) => (c.final.has(action.id) ? c : { ...c, final: new Set(c.final).add(action.id) }));
    case 'dropped':
      return update(state, action.channel, (c) => ({ ...c, dropped: c.dropped + 1 }));
    case 'noticesLoaded': {
      const mine = action.notices.filter((notice) => notice.channel_id === action.channelId);
      const held = state.channels[action.channel]?.channelNotices;
      const channelNotices = mergeNotices(held, mine);
      if (mine.length === 0 || channelNotices === held) return state;
      return update(state, action.channel, (c) => ({ ...c, channelNotices: mergeNotices(c.channelNotices, mine) }));
    }
    case 'sending':
      return update(state, action.channel, (c) => {
        const attachments = action.attachments ?? [];
        const payload = action.attachments === undefined ? action.payload : attachmentPayload(attachments);
        return {
          ...c,
          pending: [
            ...c.pending,
            {
              localId: c.nextLocalId,
              channelId: action.channelId,
              authorId: action.authorId,
              body: action.body,
              at: action.at,
              status: 'sending',
              phase: 'posting',
              attachments,
              reconcileAfter: lastId(c),
              ...(payload === undefined ? {} : { payload }),
              ...(action.audience === undefined ? {} : { audience: action.audience }),
              ...(action.threadRootId === undefined ? {} : { threadRootId: action.threadRootId }),
              ...(action.requestId === undefined ? {} : { requestId: action.requestId }),
            },
          ],
          nextLocalId: c.nextLocalId + 1,
        };
      });
    case 'sent':
      return known(state, action.channel, (c) => {
        const pending = c.pending.find((p) => ownsSend(p, action));
        if (pending === undefined || pending.channelId !== action.message.channel_id || c.sentIds.has(action.message.id)) return c;
        return {
          ...hold(c, [action.message]),
          pending: c.pending.filter((p) => !ownsSend(p, action)),
          sentIds: new Set(c.sentIds).add(action.message.id),
        };
      });
    case 'sendFailed':
      return known(state, action.channel, (c) => ({
        ...c,
        pending: c.pending.map((p) => (ownsSend(p, action) ? { ...p, status: action.outcome, phase: action.outcome, ...(action.lost === undefined ? {} : { lost: action.lost }), ...(action.unreadable === undefined ? {} : { attachments: p.attachments.filter((a) => a.fileId !== action.unreadable) }) } : p)),
      }));
    case 'uploadedAgain':
      return known(state, action.channel, (c) => ({
        ...c,
        pending: c.pending.map((p) => {
          if (!ownsSend(p, action)) return p;
          const attachments = p.attachments.map((a) => (a.fileId === action.was ? { ...a, fileId: action.fileId } : a));
          return { ...p, attachments, payload: attachmentPayload(attachments), lost: p.lost?.filter((id) => id !== action.was) };
        }),
      }));
    case 'reconciling':
      return known(state, action.channel, (c) => ({
        ...c,
        pending: c.pending.map((p) =>
          ownsSend(p, action) && p.phase === 'unconfirmed' ? { ...p, status: 'sending', phase: 'reconciling' } : p,
        ),
      }));
    case 'reconciliationFailed':
      return known(state, action.channel, (c) => ({
        ...c,
        pending: c.pending.map((p) =>
          ownsSend(p, action) && p.phase === 'reconciling' ? { ...p, status: 'unconfirmed', phase: 'unconfirmed', ...(action.maybeRemoved === true ? { maybeRemoved: true } : {}) } : p,
        ),
      }));
    case 'retrying':
      return known(state, action.channel, (c) => ({
        ...c,
        pending: c.pending.map((p) =>
          ownsSend(p, action) && p.status !== 'sending'
            ? { ...p, status: 'sending', phase: 'posting', reconcileAfter: p.phase === 'unconfirmed' ? p.reconcileAfter : lastId(c) }
            : p,
        ),
      }));
    case 'discard':
      return known(state, action.channel, (c) => ({
        ...c,
        pending: c.pending.filter((p) => !ownsSend(p, action)),
      }));
    case 'olderLoading':
      return known(state, action.channel, (c) => ({ ...c, older: 'loading' }));
    case 'olderLoaded':
      // Merged without hold's trim: canLoadOlder kept this page within maxHeld.
      return known(state, action.channel, (c) => {
        const safe = remember(c, action.messages);
        return {
          ...track(safe.channel, safe.messages),
          byId: merge(c.byId, safe.messages),
          older: 'idle',
          exhausted: !action.more,
        };
      });
    case 'olderFailed':
      return known(state, action.channel, (c) => ({ ...c, older: 'error' }));
    case 'renamed':
      return { channels: rekey(state.channels, action.names) };
    case 'forget':
      return Object.hasOwn(state.channels, action.channel) ? { channels: without(state.channels, action.channel) } : state;
    case 'restored':
      return Object.entries(action.pending).reduce(
        (restored, [channel, pending]) =>
          update(restored, channel, (c) => ({
            ...c,
            pending,
            nextLocalId: Math.max(c.nextLocalId, ...pending.map((p) => p.localId + 1)),
          })),
        state,
      );
    case 'reset':
      return initialChat;
  }
}

// without is held less what is kept under one channel name (issue #1027).
export function without<T>(held: Readonly<Record<string, T>>, name: string): Readonly<Record<string, T>> {
  if (!Object.hasOwn(held, name)) return held;
  const next: Record<string, T> = {};
  for (const [key, value] of Object.entries(held)) if (key !== name) next[key] = value;
  return next;
}

// rekey moves what is held under channel names to their new ones (issue #728),
// all at once: a name may go from one channel to another, or two channels swap
// theirs (issue #3723). Names are unique, so nothing else is held under a new
// one; should anything be, the renamed channel's own replaces it. Nothing held
// under an old name, nothing changes.
export function rekey<T>(held: Readonly<Record<string, T>>, names: ReadonlyMap<string, string>): Readonly<Record<string, T>> {
  const moves = (name: string) => (names.get(name) ?? name) !== name;
  const all = Object.entries(held);
  const moved = all.filter(([name]) => moves(name));
  if (moved.length === 0) return held;
  return Object.fromEntries([...all.filter(([name]) => !moves(name)), ...moved.map(([name, value]): [string, T] => [names.get(name) ?? name, value])]);
}

export function chatFor(state: ChatState, channel: string | null): ChannelChat {
  return (channel === null ? undefined : state.channels[channel]) ?? emptyChannel;
}

// ordered is every message held, in id order.
export function ordered(chat: ChannelChat): MessageV2[] {
  return [...chat.byId.values()].sort((a, b) => a.id - b.id);
}

// oldestId is the smallest id held, 0 for none: where the next older page ends.
export function oldestId(chat: ChannelChat): number {
  let oldest = 0;
  for (const id of chat.byId.keys()) if (oldest === 0 || id < oldest) oldest = id;
  return oldest;
}

// canLoadOlder says whether another page of older history fits within maxHeld.
export function canLoadOlder(chat: ChannelChat): boolean {
  return !chat.exhausted && chat.byId.size > 0 && chat.byId.size + pageSize <= maxHeld;
}

// lastId is the newest id held, 0 for none: where the socket resumes from.
export function lastId(chat: ChannelChat): number {
  let last = 0;
  for (const id of chat.byId.keys()) if (id > last) last = id;
  return last;
}

// parseFrame reads one socket frame. A frame that is not JSON, or not a v2
// message, or is for another channel, is null: it is counted, never drawn.
export function parseFrame(data: unknown, channelId: number): MessageV2 | null {
  if (typeof data !== 'string') return null;
  let body: unknown;
  try {
    body = JSON.parse(data);
  } catch {
    return null;
  }
  if (fromServer(messageV2)(body).length > 0) return null;
  const message = body as MessageV2;
  return message.channel_id === channelId ? message : null;
}

// sameSend says whether message is what pending sent: the same body and payload
// to the same audience (the whole channel, a net, or the same people in any
// order). Payload array order is significant, including attachment file_ids.
export function sameSend(pending: PendingSend, message: MessageV2): boolean {
  // A file is attached to one message only, so the message with these files is
  // this send, also after its text was edited (issue #3943).
  if (attachedIds(pending.payload).length > 0) return samePayload(pending.payload, message.payload);
  if (pending.body !== message.body || !samePayload(pending.payload, message.payload)) return false;
  return sameTarget(pending, message);
}

// mayBeRemovedSend says whether message could be what pending sent, removed
// since: a removed message keeps who wrote it and who it went to, and nothing
// else to know it by.
export function mayBeRemovedSend(pending: PendingSend, message: MessageV2): boolean {
  return message.removed === true && message.author_id === pending.authorId && message.channel_id === pending.channelId &&
    message.id > pending.reconcileAfter && sameTarget(pending, message);
}

// attachedIds is the uploaded files a payload attaches, none for any other.
export function attachedIds(payload: Payload | undefined): readonly number[] {
  return payload?.schema === fileAttachmentPayloadSchema ? (payload.data as FileAttachmentV1).file_ids : [];
}

// canUploadAgain says whether this page still has every lost file of a send.
export function canUploadAgain(pending: PendingSend): boolean {
  return (pending.lost ?? []).every((id) => pending.attachments.some((a) => a.fileId === id));
}

function sameTarget(pending: PendingSend, message: MessageV2): boolean {
  if ((pending.threadRootId ?? 0) !== (message.thread_root_id ?? 0)) return false;
  // A reply's audience is the root's, narrowed by the server to whoever is still
  // entitled (a whisper recipient who left, a net member taken off): it may be
  // smaller than what the pending send held, so it is not compared.
  if (pending.threadRootId !== undefined) return true;
  const a = pending.audience;
  const b = message.audience;
  if (a === undefined || b === undefined) return a === b;
  if (a.kind === 'net' && b.kind === 'net') return a.net_id === b.net_id;
  if (a.kind === 'principals' && b.kind === 'principals') {
    const x = [...a.principal_ids].sort((m, n) => m - n);
    const y = [...b.principal_ids].sort((m, n) => m - n);
    return x.length === y.length && x.every((v, i) => v === y[i]);
  }
  return false;
}

function samePayload(a: Payload | undefined, b: Payload | undefined): boolean {
  if (a === undefined || b === undefined) return a === b;
  return a.schema === b.schema && sameJson(a.data, b.data);
}

function sameJson(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  if (Array.isArray(a) || Array.isArray(b)) {
    return Array.isArray(a) && Array.isArray(b) && a.length === b.length && a.every((value, index) => sameJson(value, b[index]));
  }
  if (typeof a !== 'object' || a === null || typeof b !== 'object' || b === null) return false;
  const x = a as Readonly<Record<string, unknown>>;
  const y = b as Readonly<Record<string, unknown>>;
  const xKeys = Object.keys(x);
  const yKeys = Object.keys(y);
  return xKeys.length === yKeys.length && xKeys.every((key) => Object.hasOwn(y, key) && sameJson(x[key], y[key]));
}
