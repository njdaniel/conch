import { uploadRefusalLine } from '../fileSize';
import { waitWords } from '../Invite';
import type { DMFileV1 } from '../schema/generated';
import type { DmApi, DmFailure } from './api';

// PostDMMessageRequestV1.Validate uses FileAttachmentV1 and MaxFileAttachments.
export const dmFileLimit = 10;

type DraftFile = { readonly key: number } & (
  | { readonly status: 'uploading'; readonly chosen: File; readonly controller: AbortController }
  | { readonly status: 'failed'; readonly chosen: File; readonly error: string; readonly retryable: boolean }
  | { readonly status: 'cancelled'; readonly chosen: File }
  | { readonly status: 'ready' | 'refused'; readonly uploaded: DMFileV1 }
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

export function attachedFiles(draft: Draft): readonly DMFileV1[] | null {
  const files: DMFileV1[] = [];
  for (const item of draft.files) {
    if (!('uploaded' in item)) return null;
    files.push(item.uploaded);
  }
  return files;
}

// One owner per conversation. Only the owner starts and cancels requests,
// even when two mounted views refer to the same draft.
export function dmDraft(api: DmApi | null, conversation: number, text = '') {
  let draft: Draft = { text, files: [], skipped: [] };
  let edit: DmEditDraft | null = null;
  let nextKey = 0;
  let active = true;
  const listeners = new Set<() => void>();
  const editListeners = new Set<() => void>();
  const retryTimers = new Map<number, number>();

  function update(next: Draft) {
    draft = next;
    for (const listener of listeners) listener();
  }

  function updateEdit(next: DmEditDraft | null) {
    if (edit === next) return;
    edit = next;
    for (const listener of editListeners) listener();
  }

  function replaceFile(key: number, next: DraftFile) {
    update({ ...draft, files: draft.files.map((item) => item.key === key ? next : item) });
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
    restoreRefused: (text: string, files: readonly DMFileV1[]): boolean => {
      if (!active || draft.text !== '' || draft.files.length > 0) return false;
      update({ ...draft, text, files: files.map((uploaded) => ({ key: ++nextKey, status: 'refused', uploaded })) });
      return true;
    },
    start: () => { active = true; },
    stop: () => {
      active = false;
      for (const item of draft.files) {
        if (item.status === 'uploading') item.controller.abort();
      }
      for (const timer of retryTimers.values()) window.clearTimeout(timer);
      retryTimers.clear();
      update({ text: '', files: [], skipped: [] });
      updateEdit(null);
    },
  };
}

export type DmDraft = ReturnType<typeof dmDraft>;

export function dmDrafts(api: DmApi | null) {
  const held = new Map<string, DmDraft>();
  return {
    forConversation: (conversation: number): DmDraft => {
      const key = `dm:${String(conversation)}`;
      const existing = held.get(key);
      if (existing !== undefined) return existing;
      const draft = dmDraft(api, conversation);
      held.set(key, draft);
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
