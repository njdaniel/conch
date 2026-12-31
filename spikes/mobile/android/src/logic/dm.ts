// Copied from web/src/dm/model.ts, web/src/dm/useDmInbox.ts, web/src/dm/api.ts
// and web/src/dm/MessageAction.tsx at aef390b9 and adapted for the phone
// (#3332): the rules of direct messages, with no React and no request in them.
//
// - A message is one id with several copies over time: its send, each edit,
//   its removal. The copy with the higher revision wins; a removed copy is
//   never replaced by one that is not. Live frames, history pages, the changes
//   route and a send's own answer all go through merge, so none can add a
//   message twice. Ids are only comparable inside one conversation.
// - An inbox row joins what the server said last about the messages and about
//   the read mark, which can arrive in either order (mergeRow).
// - A refusal is reduced to what a person may be told. contact_unavailable is
//   one answer for every reason (ADR-017 Decisions 3 and 10): nothing here can
//   tell a block from a preference, and nothing may be added that does.
import type { ChannelMemberV1, DMConversationV1, DMMessageV1, DMReadStateV1 } from './schema/generated';

// ---- answers

export type DmFailure =
  | 'unauthorized' // 401: sign in again
  | 'network' // no answer, or one that cannot be trusted
  | 'unsupported' // the server has no such route
  | 'not_found' // one answer for gone and not yours
  | 'unavailable' // contact_unavailable: this person can't be messaged now, never why
  | 'dms_off' // the person's own switch or the server's
  // The DM guard (ADR-017 Decision 7): the sign-in was made by someone else.
  // Final for this sign-in: the client asks for no DM route again.
  | 'own_sign_in_required'
  | 'forbidden' // any other 403
  | 'rate_limited'
  | 'refused'; // anything else the server said no to

export interface DmRefusal {
  readonly ok: false;
  readonly failure: DmFailure;
  readonly code?: string;
  // The refusal's document, for the one kind that says more than its code: a
  // call that has changed (app/client.ts callNow).
  readonly refused?: unknown;
}

export type DmResult<T> = { readonly ok: true; readonly value: T } | DmRefusal;

export function failureOf(status: number, code: string | undefined): DmFailure {
  if (status === 401) return 'unauthorized';
  if (status >= 500) return 'network';
  if (status === 429) return 'rate_limited';
  switch (code) {
    case 'dm_not_found':
    case 'principal_not_found':
    case 'message_not_found':
    case 'call_not_found':
      return 'not_found';
    case 'contact_unavailable':
      return 'unavailable';
    case 'dms_off':
      return 'dms_off';
    case 'own_sign_in_required':
      return 'own_sign_in_required';
  }
  if (status === 403) return 'forbidden';
  if (status === 404) return code === undefined ? 'unsupported' : 'not_found';
  return 'refused';
}

// ---- messages

export type Held = ReadonlyMap<number, DMMessageV1>;

function supersedes(held: DMMessageV1 | undefined, next: DMMessageV1): boolean {
  if (held === undefined) return true;
  if (held.removed === true) return false;
  if (next.removed === true) return true;
  return next.revision > held.revision;
}

// merge returns held with incoming applied, or held itself when nothing
// changed, so a state that did not change is not drawn again.
export function merge(held: Held, incoming: readonly DMMessageV1[]): Held {
  let next: Map<number, DMMessageV1> | null = null;
  for (const message of incoming) {
    if (!supersedes((next ?? held).get(message.id), message)) continue;
    next ??= new Map(held);
    next.set(message.id, message);
  }
  return next ?? held;
}

// Oldest first.
export const ordered = (held: Held): DMMessageV1[] => [...held.values()].sort((a, b) => a.id - b.id);

// The highest revision among messages, or floor if higher.
export const revisionOf = (messages: readonly DMMessageV1[], floor: number): number => messages.reduce((top, m) => Math.max(top, m.revision), floor);

// ---- sends

// The nonce identifies a send. Trying it again uses the same one, so the
// server stores the message once however often it is asked, and the author's
// own copy carries it back to settle the entry.
export interface Pending {
  readonly nonce: string;
  readonly at: string;
  readonly body: string;
  // unconfirmed: no answer, so the message may or may not be stored.
  readonly status: 'sending' | 'unconfirmed' | 'failed';
  readonly failure?: DmFailure;
}

// settle drops the sends whose stored message has arrived.
export function settle(pending: readonly Pending[], arrived: readonly DMMessageV1[]): readonly Pending[] {
  const nonces = new Set(arrived.flatMap((m) => (m.client_nonce === undefined ? [] : [m.client_nonce])));
  const kept = pending.filter((p) => !nonces.has(p.nonce));
  return kept.length === pending.length ? pending : kept;
}

// Another try can end differently, except where the server refused the text
// itself or this sign-in.
export function canRetry(send: Pending): boolean {
  if (send.status === 'unconfirmed') return true;
  return send.status === 'failed' && (send.failure === 'unavailable' || send.failure === 'dms_off' || send.failure === 'rate_limited');
}

// ---- the inbox

export const peerName = (c: DMConversationV1): string => (c.peer_name?.trim() ? c.peer_name : 'Former member');

const recent = (c: DMConversationV1): number => Date.parse(c.last_message_at ?? '') || 0;
// The newest message first. An empty conversation comes after those that have one.
export const byRecent = (a: DMConversationV1, b: DMConversationV1): number => recent(b) - recent(a) || b.id - a.id;

// How a live message moves the row it belongs to: 'next' is the one revision
// after the row's and applies; at or below it is a duplicate; anything further
// ahead leaves a gap, and the inbox asks the server what the row is.
export type FrameFit = 'next' | 'duplicate' | 'gap';
export function fitOf(held: DMConversationV1 | undefined, message: DMMessageV1): FrameFit {
  if (held === undefined) return 'gap';
  if (message.revision <= held.revision) return 'duplicate';
  return message.revision === held.revision + 1 ? 'next' : 'gap';
}

// A new message from the other person: not an edit, a removal or one's own.
export const peerMessage = (c: DMConversationV1, m: DMMessageV1): boolean => m.author_id === c.peer_id && m.edited_at === undefined && m.removed !== true;

// advance applies the one step the app takes by itself: the other person's new
// message, at exactly the next revision, in a conversation the inbox holds.
// Everything else is the server's to say. It answers null when it does not apply.
export function advance(rows: readonly DMConversationV1[], message: DMMessageV1): readonly DMConversationV1[] | null {
  const row = rows.find((c) => c.id === message.conversation_id);
  if (row === undefined || row.state !== 'open' || fitOf(row, message) !== 'next' || !peerMessage(row, message)) return null;
  const next: DMConversationV1 = {
    ...row,
    revision: message.revision,
    last_message_id: Math.max(row.last_message_id, message.id),
    last_message_at: message.created_at,
    unread: message.id > row.last_read_id ? row.unread + 1 : row.unread,
  };
  return rows.map((c) => (c.id === row.id ? next : c)).sort(byRecent);
}

// mergeRow joins the row held with the server's copy of the same conversation.
// The message fields follow the higher revision; the read fields are the held
// row's when it has the higher mark, or the same mark and the higher revision;
// state and name are always the server's.
export function mergeRow(held: DMConversationV1 | undefined, incoming: DMConversationV1): DMConversationV1 {
  if (held === undefined) return incoming;
  const keepRead = held.last_read_id > incoming.last_read_id || (held.last_read_id === incoming.last_read_id && held.revision > incoming.revision);
  const base: DMConversationV1 =
    held.revision > incoming.revision
      ? { ...incoming, revision: held.revision, last_message_id: held.last_message_id, ...(held.last_message_at === undefined ? {} : { last_message_at: held.last_message_at }) }
      : incoming;
  return keepRead ? { ...base, last_read_id: held.last_read_id, unread: held.unread } : base;
}

// The held row is ahead on one axis and behind on the other: neither copy is
// the server's latest word, so it is asked again.
export const mixedAxes = (held: DMConversationV1 | undefined, incoming: DMConversationV1): boolean =>
  held !== undefined &&
  ((held.revision > incoming.revision && incoming.last_read_id > held.last_read_id) || (incoming.revision > held.revision && held.last_read_id > incoming.last_read_id));

// mergeRows replaces the inbox with the server's rows. A conversation the
// server no longer lists is gone, and a hidden one is never shown.
export function mergeRows(held: readonly DMConversationV1[], incoming: readonly DMConversationV1[]): readonly DMConversationV1[] {
  return incoming
    .filter((c) => c.state !== 'hidden')
    .map((c) => mergeRow(held.find((h) => h.id === c.id), c))
    .sort(byRecent);
}

// readRow applies the server's answer to a read mark.
export function readRow(rows: readonly DMConversationV1[], mark: DMReadStateV1): readonly DMConversationV1[] {
  return rows.map((c) => (c.id === mark.conversation_id && mark.last_read_id >= c.last_read_id ? { ...c, last_read_id: mark.last_read_id, unread: mark.unread } : c));
}

// ---- people

export interface Person {
  readonly id: number;
  readonly name: string;
}

// peopleOf is who "New message" offers, by web/src/dm/MessageAction.tsx's
// rule: people with a name of their own, so no agent and no guest, and not the
// viewer. The server decides again when one is picked.
export function peopleOf(lists: readonly (readonly ChannelMemberV1[])[], viewer: number): readonly Person[] {
  const found = new Map<number, Person>();
  for (const m of lists.flat()) {
    if (m.kind !== 'human' || (m.guest !== undefined && m.guest !== null) || m.principal_id < 1 || m.principal_id === viewer) continue;
    const name = m.name?.trim();
    if (name) found.set(m.principal_id, { id: m.principal_id, name });
  }
  return [...found.values()].sort((a, b) => a.name.localeCompare(b.name) || a.id - b.id);
}

export function matching(people: readonly Person[], typed: string): readonly Person[] {
  const want = typed.trim().toLowerCase();
  return want === '' ? people : people.filter((p) => p.name.toLowerCase().includes(want));
}

// ---- words

export const dmWords = {
  // The server's own line for contact_unavailable, and the only one shown for
  // it (test/dm.test.ts compares it with the server's).
  unavailable: "This person can't be messaged right now.",
  off: 'Direct messages are turned off.',
  own_sign_in_required: 'Direct messages need your own sign-in, and this one was made for you by someone else. Sign out, then sign in yourself with your password or with a sign-in link you made.',
  forbidden: 'This sign-in cannot use direct messages.',
  unsupported: 'This server does not have direct messages.',
  gone: 'This conversation is no longer available to you.',
  blocked: 'You blocked this person, so you cannot write to them. To unblock them, go back to Messages, then Settings and Blocked people.',
  lost: 'Not connected. Newer messages may be missing until Conch reconnects.',
} as const;

// pendingLine is what stands under a message that is not stored yet.
export function pendingLine(send: Pending): string {
  if (send.status === 'sending') return 'Sending…';
  if (send.status === 'unconfirmed') return 'No answer from the server, so this may not have been sent. Trying again never sends it twice.';
  switch (send.failure) {
    case 'unavailable':
      return `Not sent. ${dmWords.unavailable}`;
    case 'dms_off':
      return `Not sent. ${dmWords.off}`;
    case 'rate_limited':
      return 'Not sent. You are sending too fast. Wait a moment, then try again.';
    default:
      return 'Not sent. The server refused this message.';
  }
}

// openLine is what the picker says when a conversation could not be opened.
export function openLine(failure: DmFailure): string {
  switch (failure) {
    case 'unavailable':
      return dmWords.unavailable;
    case 'not_found':
      return 'This person cannot be found.';
    case 'dms_off':
      return dmWords.off;
    case 'own_sign_in_required':
      return dmWords.own_sign_in_required;
    case 'rate_limited':
      return 'You have started many conversations. Try again later.';
    default:
      return 'Could not open the conversation. Try again.';
  }
}

const two = (n: number): string => String(n).padStart(2, '0');

// whenOf is a message's time on the phone's clock, with the day when it is
// not today's.
export function whenOf(at: string, now: Date): string {
  const t = new Date(at);
  const time = `${two(t.getHours())}:${two(t.getMinutes())}`;
  if (t.toDateString() === now.toDateString()) return time;
  const day = t.toLocaleDateString(undefined, { day: 'numeric', month: 'short', ...(t.getFullYear() === now.getFullYear() ? {} : { year: 'numeric' }) });
  return `${day}, ${time}`;
}
