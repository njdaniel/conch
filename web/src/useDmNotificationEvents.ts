import { useEffect, useRef } from 'react';
import { onCredentialReplacing, serverNotificationPreferences } from './api';
import type { DmApi, DmFailure } from './dm/api';
import type { DMConversationV1, DMMessageV1, DMSnapshotV1 } from './schema/generated';

interface Callbacks {
  receive: (message: DMMessageV1, conversation: DMConversationV1, preview: boolean, live: boolean) => void;
  remove: (conversation: number, message: number) => void;
  // The person's own read mark, moved here or on another device.
  read: (conversation: number, lastRead: number) => void;
  clear: (accessLost: boolean) => void;
}

function accessLost(failure: DmFailure): boolean {
  return failure === 'unauthorized' || failure === 'own_sign_in_required' || failure === 'forbidden';
}

// Subscribe to the same person stream as the inbox. A snapshot is the initial
// baseline; later snapshots reconcile from that baseline (never from the most
// recent live frame, which might have arrived ahead of a missing one).
export function useDmNotificationEvents(api: DmApi | null, scope: string, callbacks: Callbacks) {
  const latest = useRef({ api, scope, callbacks });
  latest.current = { api, scope, callbacks };

  useEffect(() => {
    if (api === null) return;
    const rows = new Map<number, DMConversationV1>();
    const through = new Map<number, number>();
    const seen = new Map<number, Set<number>>();
    const lookups = new Map<number, ReturnType<DmApi['get']>>();
    let active = true;
    let access = true;
    let epoch = 0;
    let preview = false;
    let previewRead = 0;
    let initialized = false;
    let queued: DMSnapshotV1 | true | null = null;
    let running = false;
    let retry: number | undefined;

    const current = (version: number) => active && access && version === epoch && latest.current.api === api && latest.current.scope === scope;
    const revoke = () => {
      access = false;
      latest.current.callbacks.clear(true);
    };
    const readPreview = async () => {
      const version = ++previewRead;
      preview = false;
      const result = await serverNotificationPreferences();
      if (!current(epoch) || version !== previewRead) return;
      if (result.ok) preview = result.value.preview;
      else if (result.failure === 'unauthorized') revoke();
    };
    const messagesSeen = (conversation: number) => {
      let ids = seen.get(conversation);
      if (ids === undefined) {
        ids = new Set();
        seen.set(conversation, ids);
      }
      return ids;
    };
    const receive = (message: DMMessageV1, row: DMConversationV1, live: boolean) => {
      if (message.id <= (through.get(row.id) ?? 0) || messagesSeen(row.id).has(message.id)) return;
      messagesSeen(row.id).add(message.id);
      if (message.id > row.last_read_id && message.removed !== true) latest.current.callbacks.receive(message, row, preview, live);
    };
    // A mark only moves forward, so an older answer never takes it back. A
    // message at or before it, delivered late, is then not announced.
    const marked = (conversation: DMConversationV1) => {
      const row = rows.get(conversation.id);
      if (row !== undefined && row.last_read_id < conversation.last_read_id) rows.set(row.id, { ...row, last_read_id: conversation.last_read_id });
      latest.current.callbacks.read(conversation.id, conversation.last_read_id);
    };
    const advance = (id: number, last: number) => {
      through.set(id, last);
      const ids = seen.get(id);
      if (ids === undefined) return;
      for (const message of ids) if (message <= last) ids.delete(message);
      if (ids.size === 0) seen.delete(id);
    };

    const recover = async (row: DMConversationV1, version: number) => {
      let after = Math.max(through.get(row.id) ?? 0, row.last_read_id);
      while (after < row.last_message_id) {
        const page = await api.history(row.id, { order: 'asc', after });
        if (!current(version)) return true;
        if (!page.ok) {
          if (accessLost(page.failure)) revoke();
          return page.failure === 'not_found' || !access;
        }
        for (const message of page.value.messages) receive(message, row, false);
        const next = page.value.next_after;
        if (next === undefined) {
          advance(row.id, row.last_message_id);
          return true;
        }
        if (next <= after) return false;
        advance(row.id, next);
        after = next;
      }
      advance(row.id, after);
      return true;
    };

    const reconcile = async (source: DMSnapshotV1 | true, version: number) => {
      if (source === true) {
        const result = await api.snapshot();
        if (!current(version)) return true;
        if (!result.ok) {
          if (accessLost(result.failure)) revoke();
          return !access || result.failure === 'unsupported';
        }
        source = result.value;
      }
      const snapshot = new Map(source.conversations.map((row) => [row.id, row]));
      // The stream snapshot is capped. Use the same inbox list routes to
      // account for conversations outside it, including archived ones.
      if (source.more) {
        for (const state of ['open', 'archived'] as const) {
          let cursor: string | undefined;
          const visited = new Set<string>();
          for (;;) {
            const result = await api.list(state, cursor);
            if (!current(version)) return true;
            if (!result.ok) {
              if (accessLost(result.failure)) revoke();
              return !access;
            }
            for (const row of result.value.conversations) {
              if ((snapshot.get(row.id)?.revision ?? 0) <= row.revision) snapshot.set(row.id, row);
            }
            cursor = result.value.next_cursor;
            if (cursor === undefined) break;
            if (visited.has(cursor)) return false;
            visited.add(cursor);
          }
        }
      }
      for (const row of snapshot.values()) {
        rows.set(row.id, { ...row, last_read_id: Math.max(row.last_read_id, rows.get(row.id)?.last_read_id ?? 0) });
        marked(row);
      }
      if (!initialized) {
        initialized = true;
        for (const row of snapshot.values()) advance(row.id, row.last_message_id);
        return true;
      }
      for (const row of snapshot.values()) {
        if (!current(version) || !await recover(rows.get(row.id) ?? row, version)) return !current(version);
      }
      return true;
    };

    const takeQueued = () => {
      const next = queued;
      queued = null;
      return next;
    };
    const hasQueued = () => queued !== null;

    const sync = async (source: DMSnapshotV1 | true = true) => {
      queued = source;
      if (running || !access) return;
      running = true;
      window.clearTimeout(retry);
      try {
        while (current(epoch)) {
          const next = takeQueued();
          if (next === null) break;
          if (!await reconcile(next, epoch) && !hasQueued() && current(epoch)) {
            retry = window.setTimeout(() => { void sync(); }, 5_000);
          }
        }
      } finally {
        running = false;
      }
    };

    const liveMessage = async (message: DMMessageV1) => {
      const version = epoch;
      let row = rows.get(message.conversation_id);
      if (row === undefined) {
        const id = message.conversation_id;
        const request = lookups.get(id) ?? api.get(id);
        lookups.set(id, request);
        const result = await request;
        if (lookups.get(id) === request) lookups.delete(id);
        if (!current(version)) return;
        if (!result.ok) {
          if (accessLost(result.failure)) revoke();
          else if (result.failure !== 'not_found') void sync();
          return;
        }
        row = result.value;
        rows.set(id, row);
      }
      if (current(version)) {
        receive(message, row, true);
        // A contiguous live message may move the baseline without skipping
        // an earlier missing one. A later snapshot fills any gap.
        if (initialized && message.id === (through.get(row.id) ?? 0) + 1) advance(row.id, message.id);
      }
    };

    // The stream says only that the conversation changed; its read says how
    // far the person has read.
    const changed = async (conversation: number) => {
      const version = epoch;
      const result = await api.get(conversation);
      if (!current(version)) return;
      if (result.ok) marked(result.value);
      else if (accessLost(result.failure)) revoke();
      else if (result.failure !== 'not_found') void sync();
    };

    void readPreview();
    void sync();
    const unsubscribe = api.live((frame) => {
      if (!current(epoch)) return;
      switch (frame.type) {
        case 'snapshot':
          void sync(frame.snapshot);
          break;
        case 'poll':
          void sync();
          break;
        case 'lost':
          epoch++;
          queued = null;
          window.clearTimeout(retry);
          lookups.clear();
          latest.current.callbacks.clear(false);
          break;
        case 'changed':
          void changed(frame.conversation);
          break;
        case 'access-lost':
          revoke();
          break;
        case 'message':
          void liveMessage(frame.message);
          break;
        case 'edited':
        case 'removed': {
          const { conversation_id, id } = frame.frame.message;
          // Suppress a stale post that is replayed or still waiting on a lookup.
          if (id > (through.get(conversation_id) ?? 0)) messagesSeen(conversation_id).add(id);
          latest.current.callbacks.remove(conversation_id, id);
          break;
        }
        default:
          break;
      }
    });
    const stopReplacing = onCredentialReplacing((event) => {
      if (event.phase !== 'end' || !event.rotated) return;
      access = true;
      void readPreview();
      void sync();
    });
    const focus = () => { void readPreview(); };
    window.addEventListener('focus', focus);
    return () => {
      active = false;
      window.clearTimeout(retry);
      unsubscribe();
      stopReplacing();
      window.removeEventListener('focus', focus);
    };
  }, [api, scope]);
}
