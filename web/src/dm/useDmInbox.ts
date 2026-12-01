// The DM inbox: the person's conversations, unread counts, and the choice of
// which one is open. State is keyed by scope (origin and account): a scope
// change drops everything and ignores any answer still on its way, because ids
// of one server mean nothing on another.
//
// The snapshot carries the inbox rows and whether DMs are enabled for the
// viewer. Use the list route when the snapshot reaches its row limit.
import { useCallback, useEffect, useMemo, useReducer, useRef } from 'react';
import type { DMConversationV1, DMMessageV1, DMReadStateV1, DMSnapshotV1, DMState } from '../schema/generated';
import type { DmApi, DmFailure, DmFrame, DmResult } from './api';

export type InboxStatus = 'loading' | 'ready' | 'failed' | 'unsupported' | 'own_sign_in_required' | 'revoked';

export interface InboxState {
  readonly scope: string;
  readonly status: InboxStatus;
  readonly conversations: readonly DMConversationV1[];
  readonly enabled: boolean;
  readonly snapshotVersion: number;
  readonly selected: number | null;
}

const start = (scope: string): InboxState => ({ scope, status: 'loading', conversations: [], enabled: true, snapshotVersion: 0, selected: null });

// Omit that keeps the union's members apart.
type Without<A, K extends string> = A extends unknown ? Omit<A, K> : never;

type Action = { readonly scope: string } & (
  | { readonly type: 'reset' }
  | { readonly type: 'rows'; readonly conversations: readonly DMConversationV1[] }
  | { readonly type: 'enabled'; readonly enabled: boolean }
  | { readonly type: 'status'; readonly status: InboxStatus }
  | { readonly type: 'upsert'; readonly conversation: DMConversationV1 }
  | { readonly type: 'read'; readonly state: DMReadStateV1 }
  | { readonly type: 'advance'; readonly message: DMMessageV1 }
  | { readonly type: 'select'; readonly id: number | null }
  | { readonly type: 'drop'; readonly id: number }
);

// Most recent message first. Empty opens come after conversations with messages.
const recent = (c: DMConversationV1): number => Date.parse(c.last_message_at ?? '') || 0;
const byRecent = (a: DMConversationV1, b: DMConversationV1): number => recent(b) - recent(a) || b.id - a.id;

// A copy of a conversation with a lower revision never replaces a higher one.
function put(list: readonly DMConversationV1[], next: DMConversationV1): readonly DMConversationV1[] {
  const held = list.find((c) => c.id === next.id);
  if (held !== undefined && held.revision > next.revision) return list;
  return [...list.filter((c) => c.id !== next.id), next].sort(byRecent);
}

// How a stream frame for a held conversation moves it: 'next' is the one
// revision after the held one and applies; at or below it is a duplicate; any
// further ahead leaves a gap, and the inbox reads the snapshot instead. A new
// message in a conversation that is not open, and one in an unknown
// conversation, is read the same way: the client shows only what the server
// says about the row.
export type FrameFit = 'next' | 'duplicate' | 'gap';
export function fitOf(held: DMConversationV1 | undefined, message: DMMessageV1): FrameFit {
  if (held === undefined) return 'gap';
  if (message.revision <= held.revision) return 'duplicate';
  return message.revision === held.revision + 1 ? 'next' : 'gap';
}

// mergeRow joins a row held with the same conversation from a snapshot, each
// field by its own recency. The message fields follow the higher revision; the
// read fields follow the higher read mark (the snapshot wins a tie, as the
// server's word); everything else (state, names) is the snapshot's, since a
// local change of those is answered by the server's row and cancels any
// snapshot older than it. A read mark moves without moving the revision, which
// is why one rule for the whole row would lose one or the other.
export function mergeRow(held: DMConversationV1 | undefined, incoming: DMConversationV1): DMConversationV1 {
  if (held === undefined) return incoming;
  const ahead = held.revision > incoming.revision;
  const readNewer = held.last_read_id > incoming.last_read_id;
  const base = ahead ? { ...incoming, revision: held.revision, last_message_id: held.last_message_id, last_message_at: held.last_message_at } : incoming;
  if (readNewer) return { ...base, last_read_id: held.last_read_id, unread: held.unread };
  // The snapshot's read mark with the changes that came after it by stream.
  return ahead ? { ...base, unread: incoming.unread + (held.revision - incoming.revision) } : base;
}

// A snapshot behind the row held on messages and ahead of it on the read mark:
// the merge is an estimate, and one more read settles it.
export const staleMix = (held: DMConversationV1 | undefined, incoming: DMConversationV1): boolean =>
  held !== undefined && held.revision > incoming.revision && incoming.last_read_id > held.last_read_id;

export function reduceInbox(state: InboxState, action: Action): InboxState {
  if (action.type === 'reset') return start(action.scope);
  if (action.scope !== state.scope) return state;
  switch (action.type) {
    case 'rows':
      return {
        ...state,
        status: 'ready',
        conversations: action.conversations.map((c) => mergeRow(state.conversations.find((h) => h.id === c.id), c)).sort(byRecent),
      };
    case 'enabled':
      return { ...state, enabled: action.enabled, snapshotVersion: state.snapshotVersion + 1 };
    case 'status':
      return { ...(action.status === 'failed' ? state : start(state.scope)), status: action.status };
    case 'upsert':
      return { ...state, conversations: put(state.conversations, action.conversation) };
    case 'read':
      return {
        ...state,
        conversations: state.conversations.map((c) => (c.id === action.state.conversation_id && action.state.last_read_id >= c.last_read_id ? { ...c, last_read_id: action.state.last_read_id, unread: action.state.unread } : c)),
      };
    case 'advance': {
      const { message } = action;
      return {
        ...state,
        conversations: state.conversations.map((c) => {
          if (c.id !== message.conversation_id || fitOf(c, message) !== 'next') return c;
          if (message.edited_at !== undefined || message.removed === true) return { ...c, revision: message.revision };
          const incoming = message.author_id === c.peer_id && message.id > c.last_read_id;
          return {
            ...c,
            revision: message.revision,
            last_message_id: Math.max(c.last_message_id, message.id),
            last_message_at: message.created_at,
            unread: incoming ? c.unread + 1 : c.unread,
          };
        }).sort(byRecent),
      };
    }
    case 'select':
      return state.selected === action.id ? state : { ...state, selected: action.id };
    case 'drop':
      return { ...state, conversations: state.conversations.filter((c) => c.id !== action.id), selected: state.selected === action.id ? null : state.selected };
  }
}

export interface Inbox {
  readonly state: InboxState;
  readonly unread: number;
  readonly open: (peer: number, show?: () => boolean) => Promise<DmResult<DMConversationV1>>;
  readonly select: (id: number | null) => void;
  readonly refresh: () => Promise<void>;
  readonly setState: (conversation: DMConversationV1, state: DMState) => Promise<DmFailure | null>;
  readonly read: (state: DMReadStateV1) => void;
}

export function useDmInbox(api: DmApi | null, scope: string): Inbox {
  const [raw, dispatch] = useReducer(reduceInbox, scope, start);
  const state = raw.scope === scope ? raw : start(scope);
  const held = useRef(state);
  const act = useCallback((action: Without<Action, 'scope'>) => {
    dispatch({ ...action, scope });
    // Frames can arrive several to a tick: each one sees the last one's result.
    if (held.current.scope === scope) held.current = reduceInbox(held.current, { ...action, scope });
  }, [scope]);
  held.current = state;

  const requests = useMemo(() => ({ revision: 0, open: 0, running: null as symbol | null, requested: false, active: false, timer: null as number | null, rechecks: 0 }), [api, scope]);

  // With the stream connected nothing polls, so a read that failed, or was
  // superseded, is tried again by itself until it lands.
  const retrySoon = useCallback((refreshAgain: () => Promise<void>) => {
    if (requests.timer !== null || !requests.active) return;
    requests.timer = window.setTimeout(() => {
      requests.timer = null;
      void refreshAgain();
    }, 5_000);
  }, [requests]);
  const again = useRef<() => Promise<void>>(() => Promise.resolve());

  const fail = useCallback((failure: DmFailure) => {
    if (failure === 'unauthorized' || failure === 'own_sign_in_required' || failure === 'forbidden' || failure === 'unsupported' || failure === 'not_found') {
      requests.open++;
      requests.requested = false;
      const status = failure === 'unauthorized' ? 'revoked' : failure === 'own_sign_in_required' ? failure : 'unsupported';
      act({ type: 'status', status });
    } else {
      if (held.current.status !== 'ready') act({ type: 'status', status: 'failed' });
      retrySoon(() => again.current());
    }
  }, [act, requests, retrySoon]);

  const applyRows = useCallback(async (snapshot: DMSnapshotV1, isCurrent: () => boolean) => {
    if (api === null || !isCurrent()) return;
    act({ type: 'enabled', enabled: snapshot.dms_enabled });
    const rows = new Map(snapshot.conversations.map((c) => [c.id, c]));
    if (snapshot.more) {
      for (const state of ['open', 'archived'] as const) {
        const seen = new Set<string>();
        let cursor: string | undefined;
        for (;;) {
          const page = await api.list(state, cursor);
          if (!isCurrent()) return;
          if (!page.ok) {
            fail(page.failure);
            return;
          }
          if (page.value.next_cursor && seen.has(page.value.next_cursor)) {
            fail('network');
            return;
          }
          for (const c of page.value.conversations) {
            if ((rows.get(c.id)?.revision ?? 0) <= c.revision) rows.set(c.id, c);
          }
          cursor = page.value.next_cursor;
          if (!cursor) break;
          seen.add(cursor);
        }
      }
    }
    if (!isCurrent()) return;
    const mixed = [...rows.values()].some((c) => staleMix(held.current.conversations.find((h) => h.id === c.id), c));
    act({ type: 'rows', conversations: [...rows.values()] });
    // A snapshot older than the stream on one count: read again, a few times at most.
    if (mixed && requests.rechecks++ < 3) void again.current();
    else if (!mixed) requests.rechecks = 0;
  }, [api, act, fail, requests]);

  const refresh = useCallback(async () => {
    if (api === null || !requests.active) return;
    requests.requested = true;
    if (requests.running !== null) return;
    const run = Symbol();
    requests.running = run;
    try {
      while (requests.running === run && requests.requested) {
        requests.requested = false;
        const version = ++requests.revision;
        const isCurrent = () => version === requests.revision;
        const result = await api.snapshot();
        // A local change or a frame moved on while this was out: read again.
        if (!isCurrent()) {
          requests.requested = true;
          continue;
        }
        if (result.ok) await applyRows(result.value, isCurrent);
        else fail(result.failure);
      }
    } finally {
      if (requests.running === run) requests.running = null;
    }
  }, [api, applyRows, fail, requests]);

  again.current = refresh;

  useEffect(() => {
    dispatch({ type: 'reset', scope });
    if (api === null) return;
    requests.active = true;
    void refresh();
    const sync = () => {
      if (held.current.status === 'ready' || held.current.status === 'loading' || held.current.status === 'failed') void refresh();
    };
    const stop = api.live((frame: DmFrame) => {
      switch (frame.type) {
        case 'snapshot': {
          const version = ++requests.revision;
          void applyRows(frame.snapshot, () => version === requests.revision);
          return;
        }
        case 'message':
        case 'edited': {
          // Applied as it arrives when it is the next change of a conversation
          // held; otherwise (a new conversation, a gap, a conversation that
          // was archived) the snapshot says what the row is.
          const message = frame.type === 'message' ? frame.message : frame.frame.message;
          const row = held.current.conversations.find((c) => c.id === message.conversation_id);
          const fit = fitOf(row, message);
          if (fit === 'duplicate') return;
          if (fit === 'next' && row?.state === 'open') act({ type: 'advance', message });
          else sync();
          return;
        }
        case 'removed':
        case 'changed':
        case 'poll':
        case 'lost':
          sync();
          return;
      }
    });
    const onFocus = () => {
      if (document.visibilityState === 'visible') sync();
    };
    document.addEventListener('visibilitychange', onFocus);
    window.addEventListener('focus', onFocus);
    return () => {
      requests.active = false;
      requests.open++;
      requests.revision++;
      requests.running = null;
      requests.requested = false;
      if (requests.timer !== null) window.clearTimeout(requests.timer);
      requests.timer = null;
      stop();
      document.removeEventListener('visibilitychange', onFocus);
      window.removeEventListener('focus', onFocus);
    };
  }, [api, scope, refresh, applyRows, requests]);

  const select = useCallback((id: number | null) => {
    requests.open++;
    act({ type: 'select', id });
  }, [requests, act]);

  const open = useCallback(async (peer: number, show?: () => boolean): Promise<DmResult<DMConversationV1>> => {
    if (api === null || !requests.active) return { ok: false, failure: 'unsupported' };
    const attempt = ++requests.open;
    const result = await api.open(peer);
    if (result.ok && attempt === requests.open) {
      requests.revision++;
      act({ type: 'upsert', conversation: result.value });
      if (show?.() !== false) act({ type: 'select', id: result.value.id });
    }
    return result;
  }, [api, act, requests]);

  return {
    state,
    unread: state.conversations.reduce((sum, c) => sum + c.unread, 0),
    open,
    select,
    refresh,
    setState: useCallback(async (conversation: DMConversationV1, next: DMState): Promise<DmFailure | null> => {
      const isActive = () => requests.active;
      if (api === null || !isActive()) return 'unsupported';
      const result = await api.setState(conversation.id, next);
      if (!result.ok) return result.failure;
      if (!isActive()) return null;
      requests.revision++;
      if (next === 'hidden') act({ type: 'drop', id: conversation.id });
      else act({ type: 'upsert', conversation: result.value });
      return null;
    }, [api, act, requests]),
    read: useCallback((read: DMReadStateV1) => {
      requests.revision++;
      act({ type: 'read', state: read });
    }, [act, requests]),
  };
}
