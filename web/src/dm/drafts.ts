import type { DMFileV1 } from '../schema/generated';
import type { DmApi } from './api';

// PostDMMessageRequestV1.Validate uses FileAttachmentV1 and MaxFileAttachments.
export const dmFileLimit = 10;

type DraftFile = { readonly key: number } & (
  | { readonly status: 'uploading'; readonly chosen: File; readonly controller: AbortController }
  | { readonly status: 'failed' | 'cancelled'; readonly chosen: File }
  | { readonly status: 'ready' | 'refused'; readonly uploaded: DMFileV1 }
);

interface Draft {
  readonly text: string;
  readonly files: readonly DraftFile[];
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
  let draft: Draft = { text, files: [] };
  let nextKey = 0;
  let active = true;
  const listeners = new Set<() => void>();

  function update(next: Draft) {
    draft = next;
    for (const listener of listeners) listener();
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
    replaceFile(key, result.ok ? { key, status: 'ready', uploaded: result.value } : { key, status: 'failed', chosen });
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
    add: (files: readonly File[]) => {
      for (const file of files.slice(0, dmFileLimit - draft.files.length)) void upload(++nextKey, file);
    },
    cancel: (key: number) => {
      const item = draft.files.find((file) => file.key === key);
      if (item?.status !== 'uploading') return;
      item.controller.abort();
      replaceFile(key, { key, status: 'cancelled', chosen: item.chosen });
    },
    retry: (key: number) => {
      const item = draft.files.find((file) => file.key === key);
      if (item?.status === 'failed' || item?.status === 'cancelled') void upload(key, item.chosen);
    },
    remove: (key: number) => {
      const item = draft.files.find((file) => file.key === key);
      if (item?.status === 'uploading') item.controller.abort();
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
    sent: () => { update({ text: '', files: [] }); },
    restoreRefused: (body: string, files: readonly DMFileV1[]): boolean => {
      if (!active || draft.text !== '' || draft.files.length > 0) return false;
      update({ text: body, files: files.map((uploaded) => ({ key: ++nextKey, status: 'refused', uploaded })) });
      return true;
    },
    start: () => { active = true; },
    stop: () => {
      active = false;
      for (const item of draft.files) {
        if (item.status === 'uploading') item.controller.abort();
      }
      update({ text: '', files: [] });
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
