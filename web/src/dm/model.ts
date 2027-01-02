// The merge rules of a DM transcript, with no React in them, so that live
// frames, history pages, the changes route and a send's own answer all land in
// one place and cannot disagree (pkg/schema/dm.go, DMMessageV1.Revision).
//
// A message is one id with several copies over time: its send, each edit, its
// removal. The copy with the higher Revision wins; a removed copy is never
// replaced by one that is not (the tombstone is final, and it is what a
// reconnect shows). Messages of one conversation are ordered by id, oldest
// first. Ids are only comparable inside one conversation.
import { credentialIsStill, credentialMark } from '../api';
import type { DMConversationV1, DMMessageV1 } from '../schema/generated';
import { loadDmStored, saveDmStored, type StoredDmPending } from '../state/draftStore';
import { createSendLanes } from '../state/sendLane';
import type { DmFailure } from './api';
import type { DmAttachment, DmDraftMemory } from './drafts';

export const removedBody = 'This message was removed by its author.';

export const peerName = (conversation: DMConversationV1): string => conversation.peer_name?.trim() ? conversation.peer_name : 'Former member';

// conversation with the peer's name as row has it, none included.
export const withNameOf = (conversation: DMConversationV1, row: DMConversationV1): DMConversationV1 =>
  row.peer_name === conversation.peer_name ? conversation
    : { ...conversation, peer_name: row.peer_name ?? '' };

export type Held = ReadonlyMap<number, DMMessageV1>;

// supersedes says whether next should replace held (undefined: nothing held).
export function supersedes(held: DMMessageV1 | undefined, next: DMMessageV1): boolean {
  if (held === undefined) return true;
  if (held.removed === true) return false;
  if (next.removed === true) return true;
  return next.revision > held.revision;
}

// merge returns held with incoming applied, or held itself when nothing changed,
// so a state that did not change is not re-rendered.
export function merge(held: Held, incoming: readonly DMMessageV1[]): Held {
  let next: Map<number, DMMessageV1> | null = null;
  for (const message of incoming) {
    const current = (next ?? held).get(message.id);
    if (!supersedes(current, message)) continue;
    next ??= new Map(held);
    next.set(message.id, message);
  }
  return next ?? held;
}

export const ordered = (held: Held): DMMessageV1[] => [...held.values()].sort((a, b) => a.id - b.id);

// The highest Revision among messages, or floor if higher.
export const revisionOf = (messages: readonly DMMessageV1[], floor: number): number => messages.reduce((top, m) => Math.max(top, m.revision), floor);

// The nonce identifies a pending send. Retrying an unconfirmed send reuses it,
// and the author's own copy of the stored message carries it back to settle the entry.
export interface Pending {
  readonly nonce: string;
  readonly at: string;
  readonly body: string;
  readonly draftText: string;
  readonly files: readonly DmAttachment[];
  readonly status: 'queued' | 'sending' | 'failed' | 'unconfirmed';
  readonly failure?: DmFailure | 'unconfirmed';
  readonly restored?: boolean;
  // The newest message the page had when it was sent: the stored copy is newer.
  readonly after?: number;
  // An earlier try ended with no answer, so the message may be stored.
  readonly uncertain?: boolean;
  // The files the server no longer has (issue #3943), none when it can't be
  // told which file was refused. By their place in files, not their id: a new
  // upload can get the id of one that is gone.
  readonly lost?: readonly number[];
  // Why uploading them again failed.
  readonly uploadError?: string;
}

// filesToUpload is the files of a refused send that need a new upload.
export const filesToUpload = (send: Pending): readonly DmAttachment[] =>
  (send.lost ?? []).length === 0 ? send.files : send.files.filter((_, at) => send.lost?.includes(at));

// canUploadAgain says whether this page still has all of those.
export const canUploadAgain = (send: Pending): boolean =>
  send.status === 'failed' && send.failure === 'file_not_attachable' && filesToUpload(send).every((file) => file.chosen !== undefined);

export function canRetrySend(send: Pending): boolean {
  if (send.status === 'failed' && send.failure === 'file_not_attachable') return canUploadAgain(send) || (send.restored === true && send.lost === undefined);
  // not_sent never went out, so it is as safe to send again as a refused-for-rate one.
  return send.status === 'unconfirmed' || (send.status === 'failed' && (send.restored === true || send.failure === 'rate_limited' || send.failure === 'not_sent'));
}

export function settle(pending: readonly Pending[], arrived: readonly DMMessageV1[]): readonly Pending[] {
  const nonces = new Set(arrived.flatMap((m) => (m.client_nonce === undefined ? [] : [m.client_nonce])));
  if (nonces.size === 0) return pending;
  const kept = pending.filter((p) => !nonces.has(p.nonce));
  return kept.length === pending.length ? pending : kept;
}

export function pendingFromStored(stored: readonly StoredDmPending[]): Pending[] {
  return stored.map((send) => ({
    nonce: send.nonce, at: send.at, body: send.body, draftText: send.draftText ?? send.body,
    files: send.fileIds.map((id) => ({ id })), status: send.outcome, failure: send.failure, restored: true,
    ...(send.after === undefined ? {} : { after: send.after }), ...(send.lost === undefined ? {} : { lost: send.lost }),
  }));
}

// Each conversation keeps its sends across transcript mounts and reloads.
export function pendingSends(memory?: DmDraftMemory & { readonly conversation: number }) {
  const stored = memory === undefined ? undefined : loadDmStored(memory.principal, memory.scope)?.pending[String(memory.conversation)];
  let pending: readonly Pending[] = pendingFromStored(stored ?? []);
  const listeners = new Set<() => void>();
  const lane = createSendLanes();
  let active = true;
  let peer: number | undefined;
  const notSent = (send: Pending): Pending => ({ ...send, status: 'failed', failure: 'not_sent', restored: false });

  function update(apply: (held: readonly Pending[]) => readonly Pending[]) {
    if (!active) return;
    const next = apply(pending);
    if (next === pending) return;
    pending = next;
    if (memory !== undefined) {
      saveDmStored(memory.principal, memory.scope, memory.conversation, {
        pending: pending.map((send) => {
          // A reload keeps the row for Retry but ends the wait in this lane.
          // So does one whose files are being uploaded again: it was refused.
          const failed = send.status === 'failed' || send.status === 'queued' || (send.status === 'sending' && send.failure === 'file_not_attachable');
          const failure = send.status === 'queued' ? 'not_sent' : send.failure;
          return {
            nonce: send.nonce, at: send.at, body: send.body, fileIds: send.files.map((file) => file.id),
            outcome: failed ? 'failed' : 'unconfirmed',
            ...(send.draftText === send.body ? {} : { draftText: send.draftText }),
            ...(failed && (failure === 'file_not_attachable' || failure === 'not_sent') ? { failure } : {}),
            ...(send.after === undefined ? {} : { after: send.after }),
            ...(send.lost === undefined || send.lost.length === 0 ? {} : { lost: send.lost }),
          };
        }),
      });
    }
    for (const listener of listeners) listener();
  }

  function cancelWaiting(blocked?: ReadonlySet<number>) {
    if (blocked !== undefined && (peer === undefined || !blocked.has(peer))) return;
    if (!pending.some((send) => send.status === 'queued')) return;
    update((held) => held.map((send) => send.status === 'queued' ? notSent(send) : send));
  }

  return {
    get: () => pending,
    subscribe: (listener: () => void) => {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
    update,
    cancelWaiting,
    enqueue: (send: Pending, peerId: number, canStart: () => boolean, post: (send: Pending) => Promise<void>) => {
      if (!active) return Promise.resolve();
      peer = peerId;
      const credential = credentialMark();
      const waiting: Pending = { ...send, status: 'queued' };
      update((held) => [...held.filter((line) => line.nonce !== send.nonce), waiting]);
      return new Promise<void>((resolve) => {
        // This owner is already scoped to one sign-in and conversation.
        lane.enqueue(0, 0, async () => {
          try {
            // Retry can queue the same nonce again after this entry was cancelled.
            if (!active || !pending.includes(waiting)) return;
            if ((credential !== null && !credentialIsStill(credential)) || !canStart()) {
              update((held) => held.map((line) => line === waiting ? notSent(line) : line));
              return;
            }
            update((held) => held.map((line) => line === waiting ? { ...line, status: 'sending' } : line));
            await post(send);
          } finally {
            resolve();
          }
        });
      });
    },
    start: () => { active = true; },
    stop: () => {
      cancelWaiting();
      active = false;
    },
  };
}

export type PendingSends = ReturnType<typeof pendingSends>;

// What the person is told when the peer cannot be reached: one line for every
// reason, never which (ADR-017).
export const cannotMessage = "Can't send a message to this person";

export const noAccess = 'This conversation is no longer available to you.';

export const fileNotAttachable = 'The server refused an attachment.';
