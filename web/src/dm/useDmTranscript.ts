// The state of one open DM conversation: history oldest first, sends in
// flight, the read mark, and what the person may still do. The state is keyed
// by (scope, conversation): an answer that arrives for a key the hook has left
// is dropped by the reducer, so switching conversations, accounts or servers
// can never show another conversation's messages (no matter what is late).
import { useCallback, useEffect, useLayoutEffect, useMemo, useReducer, useRef, useState, useSyncExternalStore } from 'react';
import { credentialIsStill, credentialMark, newClientNonce, onCredentialReplacing } from '../api';
import { uploadRefusalLine, uploadWaitSeconds } from '../fileSize';
import { canRead, unreadableLine } from '../lostFiles';
import type { DMConversationV1, DMMessageV1, DMReadStateV1 } from '../schema/generated';
import type { DmApi, DmFailure, DmFrame } from './api';
import type { DmAttachment, DmDraft } from './drafts';
import { canRetrySend, canUploadAgain, filesToUpload, merge, ordered, pendingSends, revisionOf, settle, type Held, type Pending, type PendingSends } from './model';
import { findByNonce, goneFiles } from './refusedFiles';

// What the person may write while their retained history is still readable.
export type Access = 'ok' | 'unavailable' | 'off';
type EditSync = 'offline' | 'rereading' | 'ready';

export interface TranscriptState {
  readonly key: string;
  readonly status: 'loading' | 'ready' | 'metadata' | 'failed' | 'gone' | 'own_sign_in_required';
  readonly conversation: DMConversationV1 | null;
  readonly messages: Held;
  readonly older: number | null;
  readonly loadingOlder: boolean;
  readonly olderFailed: boolean;
  readonly lastRead: number;
  readonly access: Access;
  readonly editSync: EditSync;
}

const empty = (key: string): TranscriptState => ({
  key,
  status: 'loading',
  conversation: null,
  messages: new Map(),
  older: null,
  loadingOlder: false,
  olderFailed: false,
  lastRead: 0,
  access: 'ok',
  editSync: 'offline',
});

// Omit that keeps the union's members apart.
type Without<A, K extends string> = A extends unknown ? Omit<A, K> : never;

type Action = { readonly key: string } & (
  | { readonly type: 'reset' }
  | { readonly type: 'editSync'; readonly value: EditSync }
  | { readonly type: 'loaded'; readonly conversation: DMConversationV1; readonly messages: readonly DMMessageV1[]; readonly older: number | null }
  | { readonly type: 'status'; readonly status: 'loading' | 'failed' }
  | { readonly type: 'metadata'; readonly conversation: DMConversationV1 }
  | { readonly type: 'revoked'; readonly status: 'gone' | 'own_sign_in_required' }
  | { readonly type: 'olderStart' }
  | { readonly type: 'olderDone'; readonly messages: readonly DMMessageV1[]; readonly older: number | null }
  | { readonly type: 'olderFailed' }
  | { readonly type: 'merge'; readonly messages: readonly DMMessageV1[] }
  | { readonly type: 'conversation'; readonly conversation: DMConversationV1 }
  | { readonly type: 'read'; readonly lastRead: number }
  | { readonly type: 'access'; readonly access: Access }
  | { readonly type: 'clearAccess'; readonly previous: Exclude<Access, 'ok'> }
);

export function reduce(state: TranscriptState, action: Action): TranscriptState {
  if (action.type === 'reset') return state.key === action.key ? state : empty(action.key);
  if (action.key !== state.key) return state;
  switch (action.type) {
    case 'loaded': {
      const messages = merge(state.messages, action.messages);
      return {
        ...state,
        status: 'ready',
        conversation: action.conversation,
        messages,
        older: action.older,
        lastRead: Math.max(state.lastRead, action.conversation.last_read_id),
      };
    }
    case 'editSync':
      return { ...state, editSync: action.value };
    case 'status':
      return { ...state, status: action.status };
    case 'metadata':
      return { ...state, status: 'metadata', conversation: action.conversation };
    case 'revoked':
      return { ...empty(state.key), status: action.status };
    case 'olderStart':
      return { ...state, loadingOlder: true, olderFailed: false };
    case 'olderDone':
      return { ...state, loadingOlder: false, messages: merge(state.messages, action.messages), older: action.older };
    case 'olderFailed':
      return { ...state, loadingOlder: false, olderFailed: true };
    case 'merge': {
      const messages = merge(state.messages, action.messages);
      return messages === state.messages ? state : { ...state, messages };
    }
    case 'conversation':
      return { ...state, conversation: action.conversation };
    case 'read':
      return action.lastRead > state.lastRead ? { ...state, lastRead: action.lastRead } : state;
    case 'access':
      if (state.access === 'off' && action.access === 'unavailable') return state;
      return state.access === action.access ? state : { ...state, access: action.access };
    case 'clearAccess':
      return state.access === action.previous ? { ...state, access: 'ok' } : state;
  }
}

export interface Transcript {
  readonly state: TranscriptState;
  readonly messages: readonly DMMessageV1[];
  readonly pending: readonly Pending[];
  readonly canWrite: boolean;
  readonly sendPaused: boolean;
  readonly send: (body: string, files: readonly DmAttachment[]) => boolean;
  readonly retry: (nonce: string) => Promise<void>;
  readonly discard: (nonce: string) => void;
  readonly edit: (message: number, body: string) => Promise<DmFailure | null>;
  readonly remove: (message: number) => Promise<DmFailure | null>;
  readonly loadOlder: () => Promise<void>;
  // The reader has had the end of this message in view, the newest one; 0 with
  // none.
  readonly reach: (newest: number) => void;
  readonly reload: () => void;
}

// missedCall names the conversation's pending missed-call entry (issue
// #2881), or is null when it has none; onMissedCallRead is told the entry a
// read mark has ended.
export function useDmTranscript(api: DmApi, scope: string, conversation: number, viewing: boolean, enabled: boolean, blocked: ReadonlySet<number>, onRead?: (state: DMReadStateV1) => void, kept?: PendingSends, snapshotVersion = 0, missedCall: string | null = null, onMissedCallRead?: (entry: string) => void, draft?: DmDraft): Transcript {
  const key = `${scope}/${String(conversation)}`;
  const local = useMemo(() => pendingSends(), [key]);
  const sends = kept ?? local;
  const pending = useSyncExternalStore(sends.subscribe, sends.get);
  useLayoutEffect(() => {
    if (kept !== undefined) return;
    local.start();
    return local.stop;
  }, [kept, local]);
  const recovery = useMemo(() => ({
    after: null as number | null,
    editSync: 'offline',
    connection: 0,
    // Nothing but the poll brings changes until the stream says it is open.
    polling: true,
    running: false,
    requested: false,
    active: false,
    revoked: false,
    load: 0,
    retryLoad: false,
    contactRefusal: 0,
    timer: null as number | null,
    sync: null as (() => void) | null,
  }), [api, key]);
  const [raw, dispatch] = useReducer(reduce, key, empty);
  const [visible, setVisible] = useState(() => document.visibilityState !== 'hidden');
  const [focused, setFocused] = useState(() => document.hasFocus());
  const [readPoll, setReadPoll] = useState(0);
  // Until the reset effect has run for a new key, show an empty state for it:
  // a render never shows the previous key's messages.
  const state = raw.key === key ? raw : empty(key);
  const live = useRef(state);
  live.current = state;
  const reading = useMemo(() => ({ id: 0, retry: false }), [api, key]);
  // The missed-call entry this open has sent its mark for (issue #2881).
  const missedMark = useMemo(() => ({ entry: null as string | null, retry: false }), [api, key]);
  const read = useRef(onRead);
  read.current = onRead;
  const missed = useRef({ entry: missedCall, done: onMissedCallRead });
  missed.current = { entry: missedCall, done: onMissedCallRead };

  const act = useCallback((action: Without<Action, 'key'>) => {
    if ('messages' in action) sends.update((held) => settle(held, action.messages));
    if (!recovery.active || (recovery.revoked && action.type !== 'revoked')) return;
    if (action.type === 'access') sends.cancelWaiting();
    dispatch({ ...action, key });
  }, [key, sends, recovery]);

  // With the person stream connected nothing polls, so a read that failed
  // (a changes page, the history, a read mark) is tried again by itself.
  const retrySoon = useCallback(() => {
    if (recovery.timer !== null || !recovery.active || recovery.revoked) return;
    recovery.timer = window.setTimeout(() => {
      recovery.timer = null;
      recovery.sync?.();
    }, 5_000);
  }, [recovery]);

  const fail = useCallback((failure: DmFailure) => {
    if (failure === 'not_found' || failure === 'unauthorized' || failure === 'forbidden' || failure === 'own_sign_in_required') {
      sends.cancelWaiting();
      if (!recovery.active) return true;
      recovery.revoked = true;
      recovery.after = null;
      if (failure !== 'unauthorized' && failure !== 'forbidden') {
        sends.update((held) => held.length === 0 ? held : []);
        draft?.forget();
      }
      act({ type: 'revoked', status: failure === 'own_sign_in_required' ? failure : 'gone' });
      return true;
    }
    if (!recovery.active && (failure === 'dms_off' || failure === 'unavailable')) sends.cancelWaiting();
    if (failure === 'dms_off') act({ type: 'access', access: 'off' });
    else if (failure === 'unavailable') {
      recovery.contactRefusal++;
      act({ type: 'access', access: 'unavailable' });
    }
    return false;
  }, [act, draft, recovery, sends]);

  const setEditSync = useCallback((value: EditSync) => {
    recovery.editSync = value;
    if (value !== 'ready' && recovery.connection > 0) sends.cancelWaiting();
    act({ type: 'editSync', value });
  }, [act, recovery, sends]);

  // Only history's baseline and successful changes pages advance this
  // cursor. A write reply or live frame can arrive ahead of unseen changes.
  const catchUp = useCallback(async () => {
    const active = () => recovery.active && !recovery.revoked;
    if (!active()) return;
    recovery.requested = true;
    if (recovery.running || recovery.after === null) return;
    recovery.running = true;
    try {
      while (recovery.requested) {
        recovery.requested = false;
        if (reading.retry || missedMark.retry) setReadPoll((poll) => poll + 1);
        const after: number = recovery.after;
        const connection = recovery.connection;
        const contactRefusal = recovery.contactRefusal;
        const result = await api.changes(conversation, after);
        if (!active()) return;
        if (!result.ok) {
          // Without the stream, edits are safe only while the polls succeed.
          if (recovery.polling && recovery.editSync === 'ready') setEditSync('offline');
          // A poll or focus event queued during a timeout can retry this cursor.
          if (result.failure === 'network') {
            retrySoon();
            continue;
          }
          fail(result.failure);
          if (result.failure === 'rate_limited') retrySoon();
          return;
        }
        const { messages, next_after: next } = result.value;
        act({ type: 'merge', messages });
        // Reads do not expose peer contact policy. After a fresh read the
        // viewer can try a new write, which the server checks again.
        if (contactRefusal !== 0 && contactRefusal === recovery.contactRefusal) {
          recovery.contactRefusal = 0;
          act({ type: 'clearAccess', previous: 'unavailable' });
        }
        recovery.after = revisionOf(messages, after);
        if (next === recovery.after && next > after) recovery.requested = true;
        // Only the last changes page from this connection makes edits safe. So
        // does a poll's while the stream is down: sending works then as well.
        if (!recovery.requested && recovery.editSync !== 'ready' && connection === recovery.connection) {
          setEditSync('ready');
        }
      }
    } finally {
      recovery.running = false;
    }
  }, [api, conversation, act, fail, reading, missedMark, recovery, retrySoon, setEditSync]);

  const load = useCallback(async () => {
    // Read the baseline before history so changes concurrent with history
    // never fall below the recovery cursor.
    const request = ++recovery.load;
    recovery.retryLoad = false;
    const current = () => recovery.active && !recovery.revoked && recovery.load === request;
    const info = await api.get(conversation);
    if (!current()) return;
    if (!info.ok) {
      recovery.retryLoad = info.failure === 'network';
      if (!fail(info.failure)) act({ type: 'status', status: 'failed' });
      if (recovery.retryLoad) retrySoon();
      return;
    }
    const page = await api.history(conversation, { order: 'desc' });
    if (!current()) return;
    if (!page.ok) {
      recovery.retryLoad = page.failure === 'network';
      if (page.failure === 'unsupported') {
        act({ type: 'metadata', conversation: info.value });
      } else if (!fail(page.failure)) act({ type: 'status', status: 'failed' });
      if (recovery.retryLoad) retrySoon();
      return;
    }
    recovery.after = info.value.revision;
    act({ type: 'loaded', conversation: info.value, messages: [...page.value.messages].reverse(), older: page.value.next_before ?? null });
    if (recovery.requested || revisionOf(page.value.messages, recovery.after) > recovery.after) void catchUp();
  }, [api, conversation, act, fail, recovery, catchUp, retrySoon]);

  useEffect(() => {
    dispatch({ type: 'reset', key });
    recovery.active = true;
    const sync = () => {
      if (!recovery.active || recovery.revoked) return;
      if (recovery.retryLoad) void load();
      else void catchUp();
    };
    recovery.sync = sync;
    // A frame for this conversation; other conversations are the inbox's.
    const stop = api.live((frame: DmFrame) => {
      switch (frame.type) {
        case 'message':
        case 'edited':
        case 'removed': {
          const message = frame.type === 'message' ? frame.message : frame.frame.message;
          if (message.conversation_id !== conversation) return;
          act({ type: 'merge', messages: [message] });
          if (recovery.after === null || message.revision > recovery.after + 1) void catchUp();
          return;
        }
        case 'changed':
          if (frame.conversation === conversation) void catchUp();
          return;
        case 'snapshot': {
          if (frame.snapshot.dms_enabled) act({ type: 'clearAccess', previous: 'off' });
          else act({ type: 'access', access: 'off' });
          const mine = frame.snapshot.conversations.find((c) => c.id === conversation);
          if (mine === undefined) return;
          act({ type: 'conversation', conversation: mine });
          if (recovery.after === null || mine.revision > recovery.after) void catchUp();
          return;
        }
        case 'settings':
          // The inbox reads the snapshot; what it finds arrives as `enabled`.
          return;
        case 'poll':
        case 'access-lost':
        case 'lost':
          sync();
          return;
      }
    }, (open) => {
      recovery.connection++;
      recovery.polling = !open;
      if (!open) setEditSync('offline');
      // A transcript joining an open stream starts with a fresh history read.
      else if (recovery.load === 0) setEditSync('ready');
      else {
        setEditSync('rereading');
        sync();
      }
    });
    void load();
    const onFocus = () => {
      const visibleNow = document.visibilityState !== 'hidden';
      setVisible(visibleNow);
      setFocused(document.hasFocus());
      if (visibleNow) sync();
    };
    // A hidden page isn't polled: what it holds can be hours old. Nor does a
    // poll count that was asked for before the page was hidden or shown: it can
    // be answered after, with what was so then.
    const onVisibility = () => {
      if (recovery.polling) {
        recovery.connection++;
        setEditSync('offline');
      }
      onFocus();
    };
    const onBlur = () => { setFocused(document.hasFocus()); };
    const onOffline = () => { sends.cancelWaiting(); };
    // A credential replaced: a retry waiting on its timer was meant for the
    // old one; drop it and read again under the new.
    const stopReplacing = onCredentialReplacing((event) => {
      if (event.phase !== 'end' || !event.rotated) return;
      if (recovery.timer !== null) window.clearTimeout(recovery.timer);
      recovery.timer = null;
      sync();
    });
    document.addEventListener('visibilitychange', onVisibility);
    window.addEventListener('focus', onFocus);
    window.addEventListener('blur', onBlur);
    window.addEventListener('offline', onOffline);
    return () => {
      stopReplacing();
      recovery.active = false;
      if (recovery.timer !== null) window.clearTimeout(recovery.timer);
      recovery.timer = null;
      recovery.sync = null;
      stop();
      document.removeEventListener('visibilitychange', onVisibility);
      window.removeEventListener('focus', onFocus);
      window.removeEventListener('blur', onBlur);
      window.removeEventListener('offline', onOffline);
    };
  }, [api, key, conversation, load, catchUp, act, recovery, setEditSync, sends]);

  // A new inbox snapshot can confirm DMs are on even if it missed the time
  // between the write refusal and the operator turning them back on.
  useEffect(() => {
    if (enabled) act({ type: 'clearAccess', previous: 'off' });
  }, [act, enabled, snapshotVersion]);

  // The read mark follows the newest message whose end the person has had in
  // view: one that comes in below the view waits (issue #3878). Null
  // until the log is drawn.
  const messages = useMemo(() => ordered(state.messages), [state.messages]);
  const [reached, setReached] = useState<{ readonly key: string; readonly id: number } | null>(null);
  const reach = useCallback((id: number) => {
    setReached((old) => old?.key === key && old.id >= id ? old : { key, id });
  }, [key]);
  const newest = reached?.key === key ? reached.id : null;
  useEffect(() => {
    if (newest === null || state.status !== 'ready' || !viewing || !visible || newest <= state.lastRead) return;
    if (reading.id >= newest && !reading.retry) return;
    reading.id = newest;
    reading.retry = false;
    // The server ends a missed-call entry at any mark, this one included.
    const entry = missed.current.entry;
    void api.markRead(conversation, newest).then((result) => {
      if (!recovery.active || recovery.revoked) return;
      if (!result.ok) {
        if (reading.id === newest) reading.retry = result.failure === 'network' || result.failure === 'rate_limited';
        fail(result.failure);
        if (reading.retry) retrySoon();
        return;
      }
      act({ type: 'read', lastRead: result.value.last_read_id });
      read.current?.(result.value);
      if (entry !== null) {
        missedMark.entry = entry;
        missed.current.done?.(entry);
      }
    });
  }, [api, conversation, state.status, state.lastRead, newest, visible, viewing, act, fail, reading, missedMark, readPoll, recovery, retrySoon]);

  // A pending missed-call entry ends only at a read mark (issue #2881). With
  // no newer message to mark, the person seeing the conversation sends one
  // anyway, at the current mark (0 when the conversation is empty), once per
  // open and only while it is shown, visible and focused. The mark moves
  // nothing, so the unread counts stay as they are.
  useEffect(() => {
    if (newest === null || missedCall === null || state.status !== 'ready' || !viewing || !visible || !focused || newest > state.lastRead) return;
    if (missedMark.entry === missedCall) return;
    missedMark.entry = missedCall;
    missedMark.retry = false;
    const at = state.lastRead;
    void api.markRead(conversation, at).then((result) => {
      if (!recovery.active || recovery.revoked) return;
      if (!result.ok) {
        if (missedMark.entry === missedCall && (result.failure === 'network' || result.failure === 'rate_limited')) {
          missedMark.entry = null;
          missedMark.retry = true;
        }
        fail(result.failure);
        if (missedMark.retry) retrySoon();
        return;
      }
      act({ type: 'read', lastRead: result.value.last_read_id });
      read.current?.(result.value);
      missed.current.done?.(missedCall);
    });
  }, [api, conversation, missedCall, state.status, state.lastRead, newest, visible, focused, viewing, act, fail, missedMark, readPoll, recovery, retrySoon]);

  const canWrite = enabled && state.status === 'ready' && state.access === 'ok' &&
    state.conversation !== null && !blocked.has(state.conversation.peer_id);
  const writePolicy = useRef({ enabled, blocked });
  useLayoutEffect(() => {
    writePolicy.current = { enabled, blocked };
    sends.cancelWaiting(enabled ? blocked : undefined);
  }, [enabled, blocked, sends]);
  // A fresh REST read suffices before the stream first opens. After a break,
  // wait for the same catch-up that lets edits resume, over the stream or polling.
  const sendingPaused = useCallback(() => recovery.connection > 0 && recovery.editSync !== 'ready', [recovery]);

  const discard = useCallback((nonce: string) => {
    sends.update((held) => held.filter((p) => p.nonce !== nonce));
  }, [sends]);

  const change = useCallback((nonce: string, to: Partial<Pending>) => {
    sends.update((held) => held.some((p) => p.nonce === nonce) ? held.map((p) => p.nonce === nonce ? { ...p, ...to } : p) : held);
  }, [sends]);

  const transmit = useCallback(async (send: Pending) => {
    const { nonce, body, files } = send;
    const fileIds = files.map((file) => file.id);
    const result = await api.send(conversation, { body, ...(fileIds.length === 0 ? {} : { file_ids: [...fileIds] }), client_nonce: nonce });
    if (result.ok) {
      act({ type: 'merge', messages: [result.message] });
      discard(nonce);
      if (recovery.after !== null && result.message.revision > recovery.after + 1) void catchUp();
      return;
    }
    if (result.failure === 'file_not_attachable' && files.length > 0) {
      // Only a send that is not in the conversation was refused (issue #3943).
      const stored = send.uncertain === true ? await findByNonce(api, conversation, nonce, send.after) : null;
      if (stored === undefined) {
        change(nonce, { status: 'unconfirmed', failure: 'unconfirmed', restored: false });
        return;
      }
      if (stored !== null) {
        sends.update((held) => settle(held, [stored]));
        return;
      }
      const lost = await goneFiles(api, conversation, live.current.conversation?.peer_id, files);
      if (send.restored !== true && sends.get().some((item) => item.nonce === nonce) && draft?.restoreRefused(send.draftText, files, lost)) {
        discard(nonce);
        return;
      }
      change(nonce, { status: 'failed', failure: result.failure, restored: false, uncertain: false, lost });
      return;
    }
    const status = result.failure === 'unconfirmed' || result.failure === 'network' ? 'unconfirmed' : 'failed';
    change(nonce, { status, failure: result.failure, restored: false });
    if (result.failure !== 'unconfirmed') fail(result.failure);
  }, [api, conversation, act, change, discard, recovery, catchUp, sends, fail, draft]);

  const queue = useCallback((send: Pending) => {
    const peer = live.current.conversation?.peer_id;
    if (peer === undefined) return Promise.resolve();
    return sends.enqueue(send, peer, () => {
      const { enabled, blocked } = writePolicy.current;
      return navigator.onLine && enabled && !blocked.has(peer) && live.current.access === 'ok' && !recovery.revoked && !sendingPaused();
    }, transmit);
  }, [recovery, sends, sendingPaused, transmit]);

  const send = useCallback((draftText: string, files: readonly DmAttachment[]): boolean => {
    if (!canWrite || recovery.revoked || sendingPaused()) return false;
    const filesOnly = draftText.trim() === '';
    if (filesOnly && files.some((file) => file.filename === undefined)) return false;
    const body = filesOnly ? files.map((file) => file.filename).join(', ') : draftText;
    if (body.trim() === '') return false;
    const nonce = newClientNonce();
    const after = Math.max(0, ...live.current.messages.keys());
    void queue({ nonce, at: new Date().toISOString(), body, draftText, files, status: 'queued', ...(after === 0 ? {} : { after }) });
    return true;
  }, [canWrite, recovery, sendingPaused, queue]);

  // Uploads the refused files again, then sends the message. It never was
  // stored, so it keeps its nonce. Each new id is kept as it comes.
  const sendWithNewFiles = useCallback(async (send: Pending) => {
    const { nonce } = send;
    const credential = credentialMark();
    const again = filesToUpload(send);
    let current: Pending = { ...send, status: 'sending', uploadError: undefined };
    change(nonce, current);
    for (const [index, file] of send.files.entries()) {
      const { chosen } = file;
      if (chosen === undefined || !again.includes(file)) continue;
      const result = await api.uploadFile(conversation, chosen.name, chosen.type || 'application/octet-stream', chosen, new AbortController().signal);
      const unreadable = !result.ok && !await canRead(chosen);
      if (!sends.get().some((p) => p.nonce === nonce)) return;
      if (unreadable) {
        const files = current.files.map((was, at) => at === index ? { ...was, chosen: undefined } : was);
        change(nonce, { ...current, files, status: 'failed', uploadError: unreadableLine(chosen.name) });
        return;
      }
      if (!result.ok || (credential !== null && !credentialIsStill(credential))) {
        const uploadError = result.ok ? undefined
          : uploadRefusalLine(chosen.name, result.code ?? result.failure, result.message ?? `${chosen.name}: Upload failed. Try again.`, uploadWaitSeconds(result.retryAfter));
        change(nonce, { ...current, status: 'failed', uploadError });
        if (!result.ok) fail(result.failure);
        return;
      }
      current = {
        ...current,
        files: current.files.map((was, at) => at === index ? { ...result.value, chosen } : was),
        lost: current.lost?.filter((at) => at !== index),
      };
      change(nonce, current);
    }
    await queue({ ...current, failure: undefined, lost: undefined });
  }, [api, conversation, change, fail, queue, sends]);

  const retry = useCallback(async (nonce: string) => {
    const send = sends.get().find((p) => p.nonce === nonce);
    if (!canWrite || recovery.revoked || sendingPaused() || send === undefined || !canRetrySend(send)) return;
    if (canUploadAgain(send)) await sendWithNewFiles(send);
    else await queue({ ...send, failure: undefined, uncertain: send.uncertain === true || send.status === 'unconfirmed' || send.restored === true });
  }, [canWrite, recovery, sendingPaused, sends, queue, sendWithNewFiles]);

  // File names are not stored. After a reload the server is asked for them while
  // it still has the uploads, to name the one to choose again later.
  const named = useRef(new Set<string>());
  useEffect(() => {
    if (state.status !== 'ready') return;
    for (const { nonce, files, restored, lost } of pending) {
      if (restored !== true || named.current.has(nonce)) continue;
      named.current.add(nonce);
      for (const [index, { id, filename }] of files.entries()) {
        // The id of a file that is gone may be another file's by now.
        if (filename !== undefined || lost?.includes(index) === true) continue;
        void api.fileMeta(conversation, id).then((result) => {
          if (!result.ok || result.value.uploader_id === live.current.conversation?.peer_id) return;
          sends.update((held) => held.map((p) => p.nonce !== nonce ? p
            : { ...p, files: p.files.map((file, at) => at === index && file.id === id && file.filename === undefined ? { ...file, filename: result.value.filename } : file) }));
        });
      }
    }
  }, [api, conversation, pending, sends, state.status]);

  const edit = useCallback(async (message: number, body: string): Promise<DmFailure | null> => {
    if (!canWrite || recovery.editSync !== 'ready') return 'unavailable';
    const result = await api.edit(conversation, message, body);
    // The draft still needs the answer if the writer switched conversations.
    if (!recovery.active || recovery.revoked) return result.ok ? null : result.failure;
    if (result.ok) {
      act({ type: 'merge', messages: [result.value] });
      if (recovery.after !== null && result.value.revision > recovery.after + 1) void catchUp();
      return null;
    }
    fail(result.failure);
    return result.failure;
  }, [api, canWrite, conversation, act, fail, recovery, catchUp]);

  const remove = useCallback(async (message: number): Promise<DmFailure | null> => {
    const active = () => recovery.active && !recovery.revoked;
    const result = await api.remove(conversation, message);
    if (!active()) return null;
    if (!result.ok) {
      fail(result.failure);
      return result.failure;
    }
    await catchUp();
    return null;
  }, [api, conversation, catchUp, fail, recovery]);

  const loadOlder = useCallback(async () => {
    const before = live.current.older;
    if (before === null || live.current.loadingOlder) return;
    act({ type: 'olderStart' });
    const result = await api.history(conversation, { order: 'desc', before });
    if (!recovery.active || recovery.revoked) return;
    if (!result.ok) {
      if (!fail(result.failure)) act({ type: 'olderFailed' });
      return;
    }
    act({ type: 'olderDone', messages: result.value.messages, older: result.value.next_before ?? null });
  }, [api, conversation, act, fail, recovery]);

  return {
    state,
    pending,
    messages,
    canWrite,
    sendPaused: sendingPaused(),
    send,
    retry,
    discard,
    edit,
    remove,
    loadOlder,
    reach,
    reload: useCallback(() => {
      act({ type: 'status', status: 'loading' });
      void load();
    }, [act, load]),
  };
}
