// What has been typed and not sent, kept for the tab across a reload (issues
// #1039 and #3813). It is in sessionStorage, per tab: a reload or a tab the
// browser restores finds it, closing the tab ends it. It holds text and ids,
// by the signed-in person's id and the channel's id (so a rename keeps it),
// an open edit by message id, and sends not confirmed yet. Uploaded file ids
// are kept, never file bytes or names. Never a credential, token or code.
//
// Every access is guarded: with storage refused the page keeps its drafts and
// pending sends in memory, as before, and says nothing.
import { MAX_POST_REQUEST_BYTES, type Audience, type Payload } from '../schema/message';
import { fileAttachmentPayloadSchema } from '../schema/file';
import { maxDraftAttachments } from './attachments';
import type { PendingSend } from './messages';

const key = 'conch.web.drafts';

export interface StoredEdit {
  readonly message: number;
  readonly text: string;
  readonly original?: string;
}

// Who the next message of a channel goes to when not the whole channel: a net,
// or the principals of a whisper (an empty list is the picker open with
// nobody chosen). Kept so a draft meant for a few is never sent to everyone.
export interface StoredTarget {
  readonly net: number | null;
  readonly whisper: readonly number[] | null;
  // Whether it had already come back once (drafts.ts Target.protected). Every
  // audience that comes back is protected whatever this says; it is kept so
  // the stored shape says so too.
  readonly protected: boolean;
}

// storedAudience is the one place a composer's choice becomes a kept
// audience, for storage and for the drafts kept across a sign-in. An open
// whisper is who the message goes to (App's audienceForTarget); the net under
// it is kept too, for the To: list and Send, and checked on its own when it
// comes back. The protection is copied, so no keep can drop it.
export function storedAudience(target: { readonly net: number | null; readonly whisper: readonly number[] | null; readonly protected?: boolean }): StoredTarget | null {
  const kept = target.protected === true;
  if (target.whisper !== null) return { net: target.net, whisper: [...target.whisper], protected: kept };
  if (target.net !== null) return { net: target.net, whisper: null, protected: kept };
  return null;
}

// A send that had not reached a server answer when the page closed. Local
// attachments become the uploaded ids in payload; an interrupted POST comes
// back unconfirmed, while a refusal already known stays failed.
export interface StoredPending {
  readonly localId: number;
  readonly channelId: number;
  readonly authorId: number;
  readonly body: string;
  readonly at: number;
  readonly outcome: 'failed' | 'unconfirmed';
  readonly audience?: Audience;
  readonly threadRootId?: number;
  readonly payload?: Payload;
  readonly reconcileAfter: number;
  readonly requestId?: string;
}

export interface Stored {
  readonly principal: number;
  // Channel id to draft.
  readonly drafts: Readonly<Record<string, string>>;
  // Channel id to its audience, when not the whole channel.
  readonly targets: Readonly<Record<string, StoredTarget>>;
  // Channel id to the edit open there.
  readonly edits: Readonly<Record<string, StoredEdit>>;
  // Channel id to its half-typed replies, by thread root's message id (issue
  // #1080). Text only: a reply goes to its root's audience, read at send time.
  readonly replies: Readonly<Record<string, Readonly<Record<string, string>>>>;
  // Channel id to its sends still needing an answer or a chosen retry.
  readonly pending: Readonly<Record<string, readonly StoredPending[]>>;
}

// The room a stored draft leaves for the rest of a post request (the
// audience, a payload, the keys): MAX_POST_REQUEST_BYTES holds the whole JSON
// request, not the text.
export const envelopeBytes = 64 * 1024;
export const draftBudgetBytes = MAX_POST_REQUEST_BYTES - envelopeBytes;
// Pending lines share the draft's text budget in total as well as per line.
// At most this many newest whole lines survive; cutting one would break the
// exact body match that stops a delivered message being posted twice.
export const pendingBudgetBytes = draftBudgetBytes;
export const maxStoredPending = 100;

// jsonBytes is what the text costs inside the request: its UTF-8 bytes once
// JSON has escaped it (quotes, backslashes and control characters grow).
function jsonBytes(text: string, encoder: TextEncoder): number {
  return encoder.encode(JSON.stringify(text)).length;
}

// capped is the text kept to the budget above, cut only between code points
// so an emoji is never split, and so a draft that is kept can be sent.
export function capped(text: string): string {
  const encoder = new TextEncoder();
  if (jsonBytes(text, encoder) <= draftBudgetBytes) return text;
  // The cut is moved off the middle of a surrogate pair, which keeps the size
  // growing with the cut and so makes the search sound.
  const snap = (at: number): number => {
    const before = text.charCodeAt(at - 1);
    const after = text.charCodeAt(at);
    return at > 0 && before >= 0xd800 && before <= 0xdbff && after >= 0xdc00 && after <= 0xdfff ? at - 1 : at;
  };
  let low = 0;
  let high = text.length;
  while (low < high) {
    const mid = snap(Math.ceil((low + high) / 2));
    if (mid <= low) break;
    if (jsonBytes(text.slice(0, mid), encoder) <= draftBudgetBytes) low = mid;
    else high = snap(mid - 1);
  }
  return text.slice(0, low);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function targetOf(value: unknown): StoredTarget | null {
  if (!isRecord(value)) return null;
  const net = typeof value.net === 'number' ? value.net : null;
  const whisper = Array.isArray(value.whisper) && value.whisper.every((id): id is number => typeof id === 'number') ? value.whisper : null;
  return storedAudience({ net, whisper, protected: value.protected === true });
}

function positiveId(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value > 0;
}

function audienceOf(value: unknown): Audience | null | undefined {
  if (value === undefined) return undefined;
  if (!isRecord(value)) return null;
  if (value.kind === 'net' && positiveId(value.net_id)) return { kind: 'net', net_id: value.net_id };
  if (value.kind === 'principals' && Array.isArray(value.principal_ids) && value.principal_ids.length > 0 && value.principal_ids.every(positiveId)) {
    return { kind: 'principals', principal_ids: [...value.principal_ids] };
  }
  return null;
}

function payloadOf(value: unknown): Payload | null | undefined {
  if (value === undefined) return undefined;
  if (!isRecord(value) || value.schema !== fileAttachmentPayloadSchema || !isRecord(value.data)) return null;
  const ids = value.data.file_ids;
  if (!Array.isArray(ids) || ids.length === 0 || ids.length > maxDraftAttachments || !ids.every(positiveId)) return null;
  return { schema: fileAttachmentPayloadSchema, data: { file_ids: [...ids] } };
}

function pendingOf(value: unknown, principal: number, channelId: number, encoder: TextEncoder): StoredPending | null {
  if (!isRecord(value) || !positiveId(value.localId) || value.channelId !== channelId || value.authorId !== principal) return null;
  if (typeof value.body !== 'string' || jsonBytes(value.body, encoder) > pendingBudgetBytes) return null;
  if (typeof value.at !== 'number' || !Number.isFinite(value.at) || value.at < 0) return null;
  if (value.outcome !== 'failed' && value.outcome !== 'unconfirmed') return null;
  if (typeof value.reconcileAfter !== 'number' || !Number.isSafeInteger(value.reconcileAfter) || value.reconcileAfter < 0) return null;
  if (value.requestId !== undefined && (typeof value.requestId !== 'string' || value.requestId === '' || value.requestId.length > 128)) return null;
  if (value.threadRootId !== undefined && !positiveId(value.threadRootId)) return null;
  const audience = audienceOf(value.audience);
  const payload = payloadOf(value.payload);
  if (audience === null || payload === null || (value.body === '' && payload === undefined)) return null;
  return {
    localId: value.localId,
    channelId,
    authorId: principal,
    body: value.body,
    at: value.at,
    outcome: value.outcome,
    reconcileAfter: value.reconcileAfter,
    ...(audience === undefined ? {} : { audience }),
    ...(value.threadRootId === undefined ? {} : { threadRootId: value.threadRootId }),
    ...(payload === undefined ? {} : { payload }),
    ...(value.requestId === undefined ? {} : { requestId: value.requestId }),
  };
}

interface PendingCandidate {
  readonly channelId: number;
  readonly value: unknown;
}

// boundedPending validates every line and keeps the newest whole ones within
// both budgets, whether they came from the page or from edited storage.
function boundedPending(principal: number, candidates: readonly PendingCandidate[]): Record<string, StoredPending[]> {
  const encoder = new TextEncoder();
  const valid = candidates.flatMap(({ channelId, value }) => {
    if (!positiveId(channelId)) return [];
    const send = pendingOf(value, principal, channelId, encoder);
    return send === null ? [] : [send];
  });
  valid.sort((a, b) => b.at - a.at || b.localId - a.localId);
  let bytes = 0;
  const kept: StoredPending[] = [];
  const localIds = new Set<string>();
  for (const send of valid) {
    if (kept.length >= maxStoredPending) break;
    const key = `${String(send.channelId)}:${String(send.localId)}`;
    if (localIds.has(key)) continue;
    const size = jsonBytes(send.body, encoder);
    if (bytes + size > pendingBudgetBytes) continue;
    localIds.add(key);
    bytes += size;
    kept.push(send);
  }
  kept.sort((a, b) => a.at - b.at || a.localId - b.localId);
  const pending: Record<string, StoredPending[]> = {};
  for (const send of kept) pending[String(send.channelId)] = [...(pending[String(send.channelId)] ?? []), send];
  return pending;
}

function read(): Stored | null {
  try {
    const raw = window.sessionStorage.getItem(key);
    if (raw === null) return null;
    const parsed: unknown = JSON.parse(raw);
    if (!isRecord(parsed) || typeof parsed.principal !== 'number') return null;
    const drafts: Record<string, string> = {};
    if (isRecord(parsed.drafts)) {
      for (const [id, text] of Object.entries(parsed.drafts)) if (typeof text === 'string' && text !== '') drafts[id] = text;
    }
    const targets: Record<string, StoredTarget> = {};
    if (isRecord(parsed.targets)) {
      for (const [id, value] of Object.entries(parsed.targets)) {
        const target = targetOf(value);
        if (target !== null) targets[id] = target;
      }
    }
    const edits: Record<string, StoredEdit> = {};
    if (isRecord(parsed.edits)) {
      for (const [id, edit] of Object.entries(parsed.edits)) {
        if (isRecord(edit) && typeof edit.message === 'number' && typeof edit.text === 'string') {
          edits[id] = { message: edit.message, text: edit.text, ...(typeof edit.original === 'string' ? { original: edit.original } : {}) };
        }
      }
    }
    const replies: Record<string, Record<string, string>> = {};
    if (isRecord(parsed.replies)) {
      for (const [id, roots] of Object.entries(parsed.replies)) {
        if (!isRecord(roots)) continue;
        const kept: Record<string, string> = {};
        for (const [root, text] of Object.entries(roots)) if (typeof text === 'string' && text !== '') kept[root] = text;
        if (Object.keys(kept).length > 0) replies[id] = kept;
      }
    }
    const candidates: PendingCandidate[] = [];
    if (isRecord(parsed.pending)) {
      for (const [id, sends] of Object.entries(parsed.pending)) {
        if (!Array.isArray(sends)) continue;
        for (const send of sends) candidates.push({ channelId: Number(id), value: send });
      }
    }
    return { principal: parsed.principal, drafts, targets, edits, replies, pending: boundedPending(parsed.principal, candidates) };
  } catch {
    return null;
  }
}

// write keeps the snapshot. If it cannot (refused, or the quota is full) it
// tries once without the pending sends, which can be large, so that they don't
// take the drafts with them. If that fails too the old one is removed rather
// than left: it would bring back text that has since been sent or deleted, and
// the page goes on in memory.
function write(stored: Stored): void {
  try {
    if (Object.keys(stored.drafts).length === 0 && Object.keys(stored.targets).length === 0 && Object.keys(stored.edits).length === 0 && Object.keys(stored.replies).length === 0 && Object.keys(stored.pending).length === 0) {
      window.sessionStorage.removeItem(key);
      return;
    }
    // No replies or pending sends, no key: the record stays what it was before
    // they existed.
    const snapshot: Record<string, unknown> = { ...stored };
    if (Object.keys(stored.replies).length === 0) delete snapshot.replies;
    if (Object.keys(stored.pending).length === 0) delete snapshot.pending;
    window.sessionStorage.setItem(key, JSON.stringify(snapshot));
  } catch {
    clearStored();
    if (Object.keys(stored.pending).length > 0) write({ ...stored, pending: {} });
  }
}

// clearStored removes everything kept, at sign-out and when the person signing
// in is not the one who typed it.
export function clearStored(): void {
  try {
    window.sessionStorage.removeItem(key);
  } catch {
    // Nothing stored that could be removed.
  }
}

// loadStored is what this person left in the tab. Anyone else's is removed.
export function loadStored(principal: number): Stored {
  const stored = read();
  if (stored === null || stored.principal !== principal) {
    if (stored !== null) clearStored();
    return { principal, drafts: {}, targets: {}, edits: {}, replies: {}, pending: {} };
  }
  return stored;
}

// saveDrafts replaces the kept drafts and audiences (by channel id), leaving
// open edits, replies and pending sends.
export function saveDrafts(principal: number, drafts: Readonly<Record<number, string>>, targets: Readonly<Record<number, StoredTarget>> = {}): void {
  const was = loadStored(principal);
  const nextDrafts: Record<string, string> = {};
  for (const [id, text] of Object.entries(drafts)) if (text !== '') nextDrafts[id] = capped(text);
  write({ ...was, principal, drafts: nextDrafts, targets: { ...targets } });
}

const without = <T,>(kept: Readonly<Record<string, T>>, keep: (id: string) => boolean): Record<string, T> =>
  Object.fromEntries(Object.entries(kept).filter(([id]) => keep(id)));

// saveEdit keeps the edit open in a channel, or with null forgets it.
export function saveEdit(principal: number, channelId: number, edit: StoredEdit | null): void {
  const was = loadStored(principal);
  const edits = without(was.edits, (id) => id !== String(channelId));
  if (edit !== null) edits[String(channelId)] = { ...edit, text: capped(edit.text) };
  write({ ...was, edits });
}

// saveReplies keeps the half-typed replies of a channel by thread root, each
// to the draft budget, or with none forgets them.
export function saveReplies(principal: number, channelId: number, replies: ReadonlyMap<number, string>): void {
  const was = loadStored(principal);
  const next = without(was.replies, (id) => id !== String(channelId));
  const kept: Record<string, string> = {};
  for (const [root, text] of replies) if (text !== '') kept[String(root)] = capped(text);
  if (Object.keys(kept).length > 0) next[String(channelId)] = kept;
  write({ ...was, replies: next });
}

// savePending replaces the sends kept by channel id. An interrupted send is
// stored as unconfirmed; local attachment bytes and metadata are left behind.
export function savePending(principal: number, pending: Readonly<Record<number, readonly PendingSend[]>>): void {
  const was = loadStored(principal);
  const candidates: PendingCandidate[] = [];
  for (const [id, sends] of Object.entries(pending)) {
    for (const send of sends) {
      const stored: StoredPending = {
        localId: send.localId,
        channelId: send.channelId,
        authorId: send.authorId,
        body: send.body,
        at: send.at,
        outcome: send.status === 'failed' && send.phase === 'failed' ? 'failed' : 'unconfirmed',
        reconcileAfter: send.reconcileAfter,
        ...(send.audience === undefined ? {} : { audience: send.audience }),
        ...(send.threadRootId === undefined ? {} : { threadRootId: send.threadRootId }),
        ...(send.payload === undefined ? {} : { payload: send.payload }),
        ...(send.requestId === undefined ? {} : { requestId: send.requestId }),
      };
      candidates.push({ channelId: Number(id), value: stored });
    }
  }
  write({ ...was, pending: boundedPending(principal, candidates) });
}

// forgetChannelStored drops what is kept for a channel that was lost.
export function forgetChannelStored(principal: number, channelId: number): void {
  pruneStored(principal, (id) => id !== channelId);
}

// pruneStored keeps only what belongs to channels the person can still open,
// for channels lost while the page was closed.
export function pruneStored(principal: number, keep: (channelId: number) => boolean): void {
  const was = loadStored(principal);
  const kept = (id: string) => keep(Number(id));
  write({
    ...was,
    drafts: without(was.drafts, kept),
    targets: without(was.targets, kept),
    edits: without(was.edits, kept),
    replies: without(was.replies, kept),
    pending: without(was.pending, kept),
  });
}
