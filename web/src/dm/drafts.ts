import { uploadRefusalLine } from '../fileSize';
import { waitWords } from '../Invite';
import { maxDraftAttachments } from '../state/attachments';
import { loadDmStored, saveDmStored } from '../state/draftStore';
import type { DMFileV1 } from '../schema/generated';
import type { DmApi, DmFailure } from './api';

// PostDMMessageRequestV1.Validate uses FileAttachmentV1 and MaxFileAttachments.
export const dmFileLimit = maxDraftAttachments;

export const unnamedFile = 'Attachment';

// Uploaded ids can be used before metadata is available again.
export type DmAttachment = Pick<DMFileV1, 'id'> & Partial<Pick<DMFileV1, 'filename' | 'size'>>;

type DraftFile = { readonly key: number } & (
  | { readonly status: 'uploading'; readonly chosen: File; readonly controller: AbortController }
  | { readonly status: 'failed'; readonly chosen: File; readonly error: string; readonly retryable: boolean }
  | { readonly status: 'cancelled'; readonly chosen: File }
  | { readonly status: 'ready' | 'refused'; readonly uploaded: DmAttachment }
);

interface Draft {
  readonly text: string;
  readonly files: readonly DraftFile[];
  readonly skipped: readonly string[];
}

export interface DmEditDraft {
  readonly id: number;
  readonly text: string;
  readonly original: string;
  readonly lastSent: string | null;
  readonly saving: boolean;
  readonly failure: DmFailure | null;
}

export function attachedFiles(draft: Draft): readonly DmAttachment[] | null {
  // A files-only message needs the names for its body, including after reload.
  const filesOnly = draft.text.trim() === '';
  const files: DmAttachment[] = [];
  for (const item of draft.files) {
    if (!('uploaded' in item) || (filesOnly && item.uploaded.filename === undefined)) return null;
    files.push(item.uploaded);
  }
  return files;
}

export interface DmDraftMemory {
  readonly principal: number;
  readonly scope: string;
}

// One owner per conversation. Only the owner starts and cancels requests,
// even when two mounted views refer to the same draft.
export function dmDraft(api: DmApi | null, conversation: number, text = '', memory?: DmDraftMemory) {
  let draft: Draft = { text, files: [], skipped: [] };
  let edit: DmEditDraft | null = null;
  let nextKey = 0;
  let active = true;
  const listeners = new Set<() => void>();
  const editListeners = new Set<() => void>();
  const retryTimers = new Map<number, number>();
  const metadata = new Set<number>();

  function restore() {
    if (memory === undefined) return;
    const kept = loadDmStored(memory.principal, memory.scope)?.drafts[String(conversation)];
    if (kept === undefined) return;
    update({ text: kept.text, files: kept.fileIds.map((id) => ({ key: ++nextKey, status: 'ready', uploaded: { id } })), skipped: [] }, false);
    const saved = kept.edit;
    if (saved !== undefined) updateEdit({ id: saved.message, text: saved.text, original: saved.original, saving: false, lastSent: null, failure: null }, false);
  }

  function remember() {
    if (!active || memory === undefined) return;
    const fileIds = draft.files.flatMap((item) => 'uploaded' in item ? [item.uploaded.id] : []);
    saveDmStored(memory.principal, memory.scope, conversation, {
      draft: { text: draft.text, fileIds, ...(edit === null ? {} : { edit: { message: edit.id, text: edit.text, original: edit.original } }) },
    });
  }

  function update(next: Draft, keep = true) {
    draft = next;
    if (keep) remember();
    for (const listener of listeners) listener();
  }

  function updateEdit(next: DmEditDraft | null, keep = true) {
    if (edit === next) return;
    const changed = edit?.id !== next?.id || edit?.text !== next?.text || edit?.original !== next?.original;
    edit = next;
    if (keep && changed) remember();
    for (const listener of editListeners) listener();
  }

  function replaceFile(key: number, next: DraftFile) {
    update({ ...draft, files: draft.files.map((item) => item.key === key ? next : item) });
  }

  function resolveFiles() {
    if (api === null || !active) return;
    for (const item of draft.files) {
      if (!('uploaded' in item) || item.uploaded.filename !== undefined || metadata.has(item.key)) continue;
      metadata.add(item.key);
      void api.fileMeta(conversation, item.uploaded.id).then((result) => {
        metadata.delete(item.key);
        if (!active || !draft.files.includes(item)) return;
        // No answer, or asked too often: the name is still to be had.
        if (!result.ok && (result.failure === 'network' || result.failure === 'rate_limited' || result.failure === 'not_sent')) {
          retryTimers.set(item.key, window.setTimeout(() => {
            retryTimers.delete(item.key);
            resolveFiles();
          }, 5_000));
          return;
        }
        // Refused, it gets a name of its own, or a files-only message could
        // never be sent. The server says on Send if the file is gone.
        const found = result.ok && result.value.id === item.uploaded.id;
        const uploaded = found ? result.value : { ...item.uploaded, filename: unnamedFile };
        update({ ...draft, files: draft.files.map((file) => file === item ? { ...item, uploaded } : file) }, false);
      });
    }
  }

  async function upload(key: number, chosen: File) {
    if (api === null || !active) return;
    const controller = new AbortController();
    const item: DraftFile = { key, status: 'uploading', chosen, controller };
    if (draft.files.some((file) => file.key === key)) replaceFile(key, item);
    else update({ ...draft, files: [...draft.files, item] });

    const result = await api.uploadFile(conversation, chosen.name, chosen.type || 'application/octet-stream', chosen, controller.signal);
    if (controller.signal.aborted) return;
    if (result.ok) {
      replaceFile(key, { key, status: 'ready', uploaded: result.value });
    } else if (result.code === 'file_too_large') {
      const error = uploadRefusalLine(chosen.name, result.code, result.message ?? '');
      replaceFile(key, { key, status: 'failed', chosen, error, retryable: false });
    } else if (result.code === 'uploads_disabled') {
      const error = `${chosen.name}: File uploads are disabled on this server.`;
      replaceFile(key, { key, status: 'failed', chosen, error, retryable: false });
    } else if (result.failure === 'rate_limited') {
      // A DM upload budget refills over 40 seconds. Use that wait if the
      // refusal supplied no delay.
      const wait = Math.min(Math.max(1, result.retryAfter ?? 40), 2_147_483);
      const error = `${chosen.name}: Too many uploads. Try again in ${waitWords(wait)}.`;
      replaceFile(key, { key, status: 'failed', chosen, error, retryable: false });
      retryTimers.set(key, window.setTimeout(() => {
        retryTimers.delete(key);
        replaceFile(key, { key, status: 'failed', chosen, error: `${chosen.name}: Too many uploads. You can try again now.`, retryable: true });
      }, wait * 1000));
    } else {
      const error = `${chosen.name}: Upload failed. Try again.`;
      replaceFile(key, { key, status: 'failed', chosen, error, retryable: true });
    }
  }

  function stop() {
    active = false;
    for (const item of draft.files) {
      if (item.status === 'uploading') item.controller.abort();
    }
    for (const timer of retryTimers.values()) window.clearTimeout(timer);
    retryTimers.clear();
    update({ text: '', files: [], skipped: [] }, false);
    updateEdit(null, false);
  }

  restore();
  return {
    get: () => draft,
    subscribe: (listener: () => void) => {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
    setText: (next: string) => {
      if (active && draft.text !== next) update({ ...draft, text: next });
    },
    // Typing here needn't redraw the composer. A late reply can only change
    // the edit that made the request.
    getEdit: () => edit,
    subscribeEdit: (listener: () => void) => {
      editListeners.add(listener);
      return () => { editListeners.delete(listener); };
    },
    setEdit: (held: DmEditDraft | null, next: DmEditDraft | null) => {
      if (active && edit === held) updateEdit(next);
    },
    add: (files: readonly File[]) => {
      if (!active || files.length === 0) return;
      const slots = dmFileLimit - draft.files.length;
      const skipped = files.slice(slots).map((file) => file.name);
      if (skipped.length > 0 || draft.skipped.length > 0) update({ ...draft, skipped });
      for (const file of files.slice(0, slots)) void upload(++nextKey, file);
    },
    cancel: (key: number) => {
      const item = draft.files.find((file) => file.key === key);
      if (item?.status !== 'uploading') return;
      item.controller.abort();
      replaceFile(key, { key, status: 'cancelled', chosen: item.chosen });
    },
    retry: (key: number) => {
      const item = draft.files.find((file) => file.key === key);
      if (item?.status === 'cancelled' || (item?.status === 'failed' && item.retryable)) void upload(key, item.chosen);
    },
    remove: (key: number) => {
      const item = draft.files.find((file) => file.key === key);
      if (item?.status === 'uploading') item.controller.abort();
      window.clearTimeout(retryTimers.get(key));
      retryTimers.delete(key);
      update({ ...draft, files: draft.files.filter((file) => file.key !== key) });
    },
    cancelUploads: () => {
      if (!draft.files.some((item) => item.status === 'uploading')) return;
      const files = draft.files.map((item): DraftFile => {
        if (item.status !== 'uploading') return item;
        item.controller.abort();
        return { key: item.key, status: 'cancelled', chosen: item.chosen };
      });
      update({ ...draft, files });
    },
    sent: () => { update({ text: '', files: [], skipped: [] }); },
    resolveFiles,
    restoreRefused: (text: string, files: readonly DmAttachment[]): boolean => {
      if (!active || draft.text !== '' || draft.files.length > 0) return false;
      update({ ...draft, text, files: files.map((uploaded) => ({ key: ++nextKey, status: 'refused', uploaded })) });
      resolveFiles();
      return true;
    },
    start: () => {
      if (active) return;
      active = true;
      restore();
    },
    stop,
    forget: () => {
      if (!active) return;
      stop();
      active = true;
      remember();
    },
  };
}

export type DmDraft = ReturnType<typeof dmDraft>;

export function dmDrafts(api: DmApi | null, memory?: DmDraftMemory) {
  const held = new Map<number, DmDraft>();
  return {
    forConversation: (conversation: number): DmDraft => {
      const existing = held.get(conversation);
      if (existing !== undefined) return existing;
      const draft = dmDraft(api, conversation, '', memory);
      held.set(conversation, draft);
      return draft;
    },
    cancelUploads: () => {
      for (const draft of held.values()) draft.cancelUploads();
    },
    start: () => {
      for (const draft of held.values()) draft.start();
    },
    stop: () => {
      for (const draft of held.values()) draft.stop();
    },
  };
}

export type DmDrafts = ReturnType<typeof dmDrafts>;
