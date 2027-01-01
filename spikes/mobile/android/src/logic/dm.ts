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
import type { ChannelMemberV1, DMConversationV1, DMFileV1, DMMessageV1, DMReadStateV1 } from './schema/generated';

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
  // The server's own words, for the refusals the app has none of its own for:
  // a file it does not take, an edit that comes too late (#3334).
  readonly said?: string;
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
    // A 403 about files alone (#3334): the sign-in is fine.
    case 'uploads_disabled':
      return 'refused';
  }
  if (status === 403) return 'forbidden';
  if (status === 404) return code === undefined ? 'unsupported' : 'not_found';
  // The path is there for another method, so this one is not (#3335).
  if (status === 405) return 'unsupported';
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
  // The pictures it carries, uploaded before (#3334). A retry names the same.
  readonly files?: readonly number[];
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

// ---- pictures (#3334)
//
// Adapted from web/src/dm/DmComposer.tsx: a picture is uploaded when it is
// attached, and the message then names the file ids. Until then it is the
// uploader's alone.

// One picture in the composer.
export interface Attachment {
  readonly key: string;
  readonly name: string;
  // The server's id for it, once it is uploaded.
  readonly file?: number;
  // A small copy for the composer, once it is made.
  readonly preview?: Preview;
}

// A small copy of a picture, as a data: address. It is what the app draws.
export interface Preview {
  readonly uri: string;
  readonly width: number;
  readonly height: number;
}

export interface Composing {
  readonly attached: readonly Attachment[];
  // The system's picker is up, or the chosen picture is still being read.
  readonly choosing: boolean;
  // Why the last picture was not attached.
  readonly problem: string | null;
  // The line about location data is up.
  readonly location: boolean;
}

export const nothingAttached: Composing = { attached: [], choosing: false, problem: null, location: false };

// pkg/schema/file.go MaxFileAttachments.
export const maxAttached = 10;

// The largest picture the app takes into memory, to send or to show. The
// server's own limit (10 MB unless its operator chose another) is not told to
// clients beforehand: below this, the server decides and its answer is shown.
export const maxPicture = 32 * 1024 * 1024;

export const uploading = (c: Composing): boolean => c.attached.some((a) => a.file === undefined);

// What can be sent: some text or a picture, and no upload under way.
export const canSend = (text: string, c: Composing): boolean => !uploading(c) && (text.trim() !== '' || c.attached.length > 0);

// A message always has a text on the server; without one it is the names of
// the files, as in the browser.
export const bodyOf = (text: string, c: Composing): string => (text.trim() === '' ? c.attached.map((a) => a.name).join(', ') : text);

// A picture of a message, as the transcript has it. In memory only.
export type Picture =
  | { readonly status: 'loading' | 'failed' | 'gone' }
  | { readonly status: 'shown'; readonly name: string; readonly preview: Preview }
  // Not a picture, or one this app cannot draw.
  | { readonly status: 'file' | 'unshown'; readonly name: string };

export const isPicture = (file: DMFileV1): boolean => file.media_type.startsWith('image/');

// ---- changing one's own message (#3334)

// One at a time. Adapted from web/src/dm/DmTranscript.tsx.
export interface Change {
  readonly kind: 'edit' | 'remove';
  readonly message: number;
  // The message as the person was last shown it, and as it is typed now.
  readonly was: string;
  readonly text: string;
  // The text last given to the server to save. No answer does not mean that it
  // was not saved.
  readonly sent: string | null;
  // was is newer than what the edit began with: changed on another device.
  readonly changed: boolean;
  // Why the edit cannot be saved now. What was typed can still be copied.
  readonly away: 'removed' | 'unloaded' | null;
  readonly busy: boolean;
  readonly problem: string | null;
}

export const canSave = (c: Change): boolean => !c.busy && c.away === null && c.text.trim() !== '' && c.text !== c.was;

const hasTyped = (c: Change): boolean => c.kind === 'edit' && c.text !== c.was;

// leftOf is what waits of a change whose conversation is left. One on its way
// to the server waits too: if it does not get there, nothing typed is lost.
export const leftOf = (c: Change | null): Change | null => (c !== null && hasTyped(c) ? { ...c, busy: false } : null);

// against compares an open change with the message as the app holds it now;
// undefined is one that is not loaded. An edit never goes over a newer text
// without a word. Adapted from the browser (#3873, #3882).
export function against(c: Change, now: DMMessageV1 | undefined): Change | null {
  if (c.kind === 'remove') return now?.removed === true ? null : c;
  // The answer to the save comes first.
  if (c.busy) return c;
  if (now === undefined || now.removed === true) {
    if (!hasTyped(c)) return null;
    const away = now === undefined ? 'unloaded' : 'removed';
    return c.away === away ? c : { ...c, away };
  }
  const { body } = now;
  if (body === c.was) return c.away === null ? c : { ...c, away: null };
  // Saved after all: nothing is left to do.
  if (c.sent === body && c.text === body) return null;
  // Nothing typed yet, so there is nothing to keep apart.
  if (!hasTyped(c)) return { ...c, was: body, text: body, changed: false };
  return { ...c, was: body, changed: body !== c.sent && body !== c.text, away: null };
}

// isSaved: the save that got through is all there is to this edit.
export const isSaved = (c: Change | null | undefined, saved: Change): boolean => c?.kind === 'edit' && c.message === saved.message && c.text === saved.text && c.sent === saved.text;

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
  // The words of the issue (#3334; ADR-016's amendment, item 7).
  location: 'Photos keep their location data when sent.',
  too_large: 'This picture is larger than 32 MB, the most this app can send.',
  unreadable: 'Conch could not read this picture. Choose another one.',
  no_picker: 'This phone has no app to choose a picture with.',
  // An open edit (the browser's words, #3873 and #3882).
  changed: 'This message changed while you were editing. Save to replace it.',
  editRemoved: 'The message you were editing was removed. You can still copy your edit.',
  editUnloaded: 'The message you were editing is not in the loaded history. Scroll up to find it, or copy your edit.',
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

// refusalLine is why something the person did was refused: the app's words
// where it has them, and else the server's as it gave them.
export function refusalLine(refusal: DmRefusal, otherwise: string): string {
  switch (refusal.failure) {
    case 'unavailable':
      return dmWords.unavailable;
    case 'dms_off':
      return dmWords.off;
    case 'network':
      return 'No answer from the server.';
    default:
      return refusal.said === undefined ? otherwise : `The server said: ${refusal.said}`;
  }
}

export function uploadLine(name: string, refusal: DmRefusal): string {
  return `Not attached: ${name}. ${refusalLine(refusal, refusal.failure === 'rate_limited' ? 'You are sending too fast. Wait a moment, then try again.' : 'The server refused it.')}`;
}

export function changeLine(kind: Change['kind'], refusal: DmRefusal): string {
  return `${kind === 'edit' ? 'Not changed.' : 'Not removed.'} ${refusalLine(refusal, refusal.failure === 'rate_limited' ? 'Wait a moment, then try again.' : 'The server refused that.')}`;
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
