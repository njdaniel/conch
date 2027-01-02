// The DM API as the transcript, the inbox and the message action see it: a
// port (DmApi) that tests replace, and dmApi, the one that talks to conchd
// through the shared transport (the routes of pkg/schema/dm.go, the operation
// table of platform/operations.ts). Wire shapes come from web/src/schema only.
//
// Input: a conversation or message id and, for a write, the text. Output: a
// DmResult, never a thrown error, with the refusal reduced to what a person
// may be told. contact_unavailable is the one refusal of a peer who cannot be
// reached, and it carries no reason (ADR-017): there is nothing here to tell
// block from preference from switch, and nothing may be added.
import { dmRequest, dmTransport, readUploadRefusal, type DmCall } from '../api';
import { platform } from '../platform';
import { withRequestDeadline } from '../requestDeadline';
import { personHub } from '../state/personHub';
import {
  dmConversationV1,
  dmFileV1,
  dmPreferencesV1,
  dmReadStateV1,
  dmSnapshotV1,
  editDMMessageResponseV1,
  listDMChangesResponseV1,
  listDMConversationsResponseV1,
  listDMMessagesResponseV1,
  openDMResponseV1,
  postDMMessageResponseV1,
  searchDMMessagesResponseV1,
  type DMAcceptPolicy,
  type DMConversationV1,
  type DMFileV1,
  type DMMessageEditedV1,
  type DMMessageRemovedV1,
  type DMMessageV1,
  type DMPreferencesV1,
  type DMReadStateV1,
  type DMSnapshotV1,
  type DMState,
  type EditDMMessageRequestV1,
  type EditDMMessageResponseV1,
  type ListDMChangesResponseV1,
  type ListDMConversationsResponseV1,
  type ListDMMessagesResponseV1,
  type MarkReadRequestV1,
  type OpenDMRequestV1,
  type OpenDMResponseV1,
  type PostDMMessageRequestV1,
  type PostDMMessageResponseV1,
  type SearchDMMessagesResponseV1,
  type SetDMStateRequestV1,
} from '../schema/generated';
import { errorV0, type ErrorV0 } from '../schema/error';
import { fromServer, type Validator } from '../schema/validate';

export type DmAccessRefusal =
  | 'own_sign_in_required' // an act-as credential
  | 'forbidden'; // a route-level 403 outside the DM contact policy

export type DmFailure =
  | 'unauthorized' // 401: sign in again
  | 'network' // no answer, or one that cannot be trusted
  | 'unsupported' // the server has no such route
  | 'not_found' // dm_not_found, principal_not_found: one answer for gone and not yours
  | 'unavailable' // contact_unavailable: this person cannot be messaged now, never why
  | 'dms_off' // the caller's own switch or the server's
  | DmAccessRefusal
  | 'rate_limited'
  | 'file_not_attachable'
  | 'not_sent' // the request never went out (the caller gave up, or the sign-in changed while it waited)
  | 'refused'; // anything else the server said no to

export type DmResult<T> =
  | { readonly ok: true; readonly value: T }
  | { readonly ok: false; readonly failure: DmFailure; readonly code?: string; readonly message?: string; readonly retryAfter?: number };

// What a send came to. unconfirmed is no answer: the message may or may not be
// stored, and sending it again with the same nonce is safe, since the server
// answers the first copy (a replay) and never stores a second.
export type DmSendResult =
  | { readonly ok: true; readonly message: DMMessageV1 }
  | { readonly ok: false; readonly failure: DmFailure | 'unconfirmed'; readonly retryAfter?: number };

// Updates delivered to DM views, including local refresh signals. The
// message, edit, removal and snapshot payloads use the per-person stream's
// schema.
export type DmFrame =
  | { readonly type: 'snapshot'; readonly snapshot: DMSnapshotV1 }
  | { readonly type: 'message'; readonly message: DMMessageV1 }
  | { readonly type: 'edited'; readonly frame: DMMessageEditedV1 }
  | { readonly type: 'removed'; readonly frame: DMMessageRemovedV1 }
  | { readonly type: 'changed'; readonly conversation: number }
  | { readonly type: 'settings' } // DMs may have been turned on or off; the snapshot says which (#3782)
  | { readonly type: 'lost' } // the socket closed; a snapshot follows the reconnect
  | { readonly type: 'poll' }
  | { readonly type: 'access-lost' };

export interface HistoryQuery {
  readonly order: 'asc' | 'desc';
  readonly before?: number;
  readonly after?: number;
}

export interface DmApi {
  snapshot: () => Promise<DmResult<DMSnapshotV1>>;
  list: (state?: Exclude<DMState, 'hidden'>, cursor?: string) => Promise<DmResult<ListDMConversationsResponseV1>>;
  open: (peer: number) => Promise<DmResult<DMConversationV1>>;
  get: (conversation: number) => Promise<DmResult<DMConversationV1>>;
  history: (conversation: number, query: HistoryQuery) => Promise<DmResult<ListDMMessagesResponseV1>>;
  changes: (conversation: number, after: number) => Promise<DmResult<ListDMChangesResponseV1>>;
  send: (conversation: number, request: PostDMMessageRequestV1) => Promise<DmSendResult>;
  edit: (conversation: number, message: number, body: string) => Promise<DmResult<DMMessageV1>>;
  remove: (conversation: number, message: number) => Promise<DmResult<null>>;
  markRead: (conversation: number, lastRead: number) => Promise<DmResult<DMReadStateV1>>;
  setState: (conversation: number, state: DMState) => Promise<DmResult<DMConversationV1>>;
  search: (conversation: number, words: string, before?: number) => Promise<DmResult<SearchDMMessagesResponseV1>>;
  fileMeta: (conversation: number, file: number) => Promise<DmResult<DMFileV1>>;
  uploadFile: (conversation: number, name: string, mediaType: string, bytes: Blob, signal: AbortSignal) => Promise<DmResult<DMFileV1>>;
  fileBytes: (conversation: number, file: number) => Promise<DmResult<Blob>>;
  saveFile?: (conversation: number, file: number) => Promise<DmResult<null>>;
  preferences?: () => Promise<DmResult<DMPreferencesV1>>;
  setPreferences: (accept: DMAcceptPolicy) => Promise<DmResult<DMPreferencesV1>>;
  // A subscription to DM updates and signals to re-read. The optional callback
  // reports whether the person stream opens or closes. These are separate from
  // polling, which can fetch updates without a stream. The return unsubscribes.
  live: (listener: (frame: DmFrame) => void, onConnection?: (open: boolean) => void) => () => void;
}

// failureOf maps a refusal's code to what a client does about it.
export function failureOf(status: number | undefined, code: string | undefined): DmFailure {
  switch (code) {
    case 'unauthenticated':
      return 'unauthorized';
    case 'rate_limited':
      return 'rate_limited';
    case 'dm_not_found':
    case 'principal_not_found':
      return 'not_found';
    case 'contact_unavailable':
      return 'unavailable';
    case 'dm_file_not_attachable':
      return 'file_not_attachable';
    case 'dms_off':
      return 'dms_off';
    case 'own_sign_in_required':
      return 'own_sign_in_required';
    case 'uploads_disabled':
    case 'upload_quota_exceeded':
      return 'refused';
  }
  if (status === 401) return 'unauthorized';
  if (status === 403) return 'forbidden';
  if (status === 404) return code === undefined ? 'unsupported' : 'not_found';
  if (status === 429) return 'rate_limited';
  return 'refused';
}

async function refusal(res: Response): Promise<{ readonly code?: string; readonly message?: string; readonly retryAfter?: number }> {
  const headerWait = Number.parseInt(res.headers.get('Retry-After') ?? '', 10);
  const wait = Number.isSafeInteger(headerWait) && headerWait > 0 ? { retryAfter: headerWait } : {};
  try {
    const body: unknown = await res.json();
    if (fromServer(errorV0)(body).length === 0) {
      const doc = body as ErrorV0;
      return {
        code: doc.code,
        ...(doc.code === 'file_too_large' ? { message: doc.message } : {}),
        ...(doc.retry_after_seconds === undefined ? wait : { retryAfter: doc.retry_after_seconds }),
      };
    }
  } catch {
    // No document, or not one.
  }
  return wait;
}

async function readResult<T>(request: DmCall, check: Validator<T>, signal: AbortSignal): Promise<DmResult<T>> {
  const result = await dmTransport.read(request, check, signal);
  if (result.ok) return { ok: true, value: result.value };
  if (result.failure === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (result.failure === 'network' || result.status === undefined || result.status >= 500) return { ok: false, failure: 'network' };
  return { ok: false, failure: failureOf(result.status, result.code), ...(result.code === undefined ? {} : { code: result.code }) };
}

async function settled<T>(reply: Awaited<ReturnType<typeof dmTransport.write>>, check: Validator<unknown> | null, value: (parsed: unknown) => T, upload = false): Promise<DmResult<T>> {
  if (reply.kind === 'unsent') return { ok: false, failure: 'not_sent' };
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  const res = reply.res;
  if (!res.ok && upload) {
    const { reason, ...why } = await readUploadRefusal(res);
    if (res.status >= 500 && why.code === undefined) return { ok: false, failure: 'network' };
    // The upload reader already handles a 429 with no code.
    return { ok: false, failure: failureOf(res.status === 429 ? undefined : res.status, why.code), message: reason, ...why };
  }
  if (res.status >= 500) return { ok: false, failure: 'network' };
  if (!res.ok) {
    const why = await refusal(res);
    if (res.status === 413) return { ok: false, failure: 'refused', ...why, code: 'file_too_large' };
    return { ok: false, failure: failureOf(res.status, why.code), ...why };
  }
  if (check === null) return { ok: true, value: value(null) };
  try {
    const parsed: unknown = await res.json();
    if (fromServer(check)(parsed).length === 0) return { ok: true, value: value(parsed) };
  } catch {
    // Fall through: the body was cut off.
  }
  return { ok: false, failure: 'network' };
}

const { call, queryOf } = dmRequest;
export const isDmOperationServed = dmRequest.isOperationServed;

const pageLimit = '50';

interface DmRequestOptions {
  readonly caller?: AbortSignal;
  readonly preserveOutcome?: boolean;
  readonly checkAccess?: boolean;
}

interface DmAccess {
  readonly get: () => { readonly reason: DmAccessRefusal | null };
  readonly set: (reason: DmAccessRefusal | null) => void;
}

function createDmApi(access?: DmAccess): DmApi {
  async function withAccess<T>(run: () => Promise<DmResult<T>>, options?: DmRequestOptions): Promise<DmResult<T>> {
    const before = access?.get();
    const reason = before?.reason ?? null;
    if (reason === 'own_sign_in_required' || (reason === 'forbidden' && !options?.checkAccess)) {
      return { ok: false, failure: reason };
    }
    const result = await run();
    if (access === undefined) return result;
    if (!result.ok && result.failure === 'own_sign_in_required') {
      access.set(result.failure);
      return result;
    }
    const after = access.get();
    if (before !== after) {
      if (options?.preserveOutcome || (!result.ok && result.failure === 'unauthorized')) return result;
      return { ok: false, failure: after.reason ?? 'network' };
    }
    if (!result.ok && result.failure === 'forbidden') access.set(result.failure);
    // A read already in flight when access was denied cannot restore it.
    if (result.ok && options?.checkAccess && reason === 'forbidden') access.set(null);
    return result;
  }

  const request = <T>(run: (signal: AbortSignal) => Promise<DmResult<T>>, options?: DmRequestOptions) =>
    withAccess(() => withRequestDeadline(run, { ok: false, failure: 'network' }, options?.caller), options);
  const read = <T>(call: DmCall, check: Validator<T>, options?: DmRequestOptions) => request((signal) => readResult(call, check, signal), options);
  const write = <T>(call: DmCall, body: unknown, check: Validator<unknown> | null, value: (parsed: unknown) => T, options?: DmRequestOptions) =>
    request(async (signal) => settled(await dmTransport.write(call, body, signal), check, value), options);
  const nativeSave = platform.services.saveFile;

  return {
    snapshot: () => read(call('dmSnapshot'), dmSnapshotV1, { checkAccess: true }),
    list: (state, cursor) => read(call('listDms', undefined, queryOf({ ...(state === undefined ? {} : { state }), ...(cursor === undefined ? {} : { cursor }) })), listDMConversationsResponseV1),
    open: async (peer) => {
      const request: OpenDMRequestV1 = { peer_id: peer };
      const result = await write(call('openDm'), request, openDMResponseV1, (parsed) => (parsed as OpenDMResponseV1).conversation);
      return result;
    },
    get: (conversation) => read(call('getDm', { conversation }), dmConversationV1),
    history: (conversation, query) => {
      const values: Record<string, string> = { order: query.order, limit: pageLimit };
      if (query.before !== undefined) values['before'] = String(query.before);
      if (query.after !== undefined) values['after'] = String(query.after);
      return read(call('listDmMessages', { conversation }, queryOf(values)), listDMMessagesResponseV1);
    },
    changes: (conversation, after) => read(call('listDmChanges', { conversation }, queryOf({ after: String(after) })), listDMChangesResponseV1),
    send: async (conversation, request) => {
      // The server may store this message before another request loses access.
      const result = await write(
        call('postDmMessage', { conversation }), request, postDMMessageResponseV1,
        (parsed) => (parsed as PostDMMessageResponseV1).message, { preserveOutcome: true },
      );
      if (result.ok) return { ok: true, message: result.value };
      // A 5xx or a cut-off body may come after the server stored it.
      return { ok: false, failure: result.failure === 'network' ? 'unconfirmed' : result.failure, ...(result.retryAfter === undefined ? {} : { retryAfter: result.retryAfter }) };
    },
    edit: (conversation, message, body) => {
      const request: EditDMMessageRequestV1 = { body };
      return write(call('editDmMessage', { conversation, message }), request, editDMMessageResponseV1, (parsed) => (parsed as EditDMMessageResponseV1).message);
    },
    remove: (conversation, message) => write(call('removeDmMessage', { conversation, message }), undefined, null, () => null),
    markRead: (conversation, lastRead) => {
      const request: MarkReadRequestV1 = { last_read_id: lastRead };
      return write(call('markDmRead', { conversation }), request, dmReadStateV1, (parsed) => parsed as DMReadStateV1);
    },
    setState: (conversation, state) => {
      const request: SetDMStateRequestV1 = { state };
      return write(call('setDmState', { conversation }), request, dmConversationV1, (parsed) => parsed as DMConversationV1);
    },
    search: (conversation, words, before) => {
      const values: Record<string, string> = { q: words, limit: pageLimit };
      if (before !== undefined) values['before'] = String(before);
      return read(call('searchDmMessages', { conversation }, queryOf(values)), searchDMMessagesResponseV1);
    },
    fileMeta: (conversation, file) => read(call('dmFileMeta', { conversation, file }), dmFileV1),
    uploadFile: (conversation, name, mediaType, bytes, caller) => request(async (signal) => {
      const reply = await dmTransport.upload(call('uploadDmFile', { conversation }, `filename=${encodeURIComponent(name)}`), mediaType, bytes, signal);
      return settled(reply, dmFileV1, (parsed) => parsed as DMFileV1, true);
    }, { caller }),
    fileBytes: (conversation, file) => request(async (signal) => {
      const reply = await dmTransport.download(call('dmFileBytes', { conversation, file }), signal);
      if (reply.kind === 'none') return { ok: false, failure: 'network' };
      if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
      if (!reply.res.ok) return { ok: false, failure: failureOf(reply.res.status, (await refusal(reply.res)).code) };
      try {
        return { ok: true, value: await reply.res.blob() };
      } catch {
        return { ok: false, failure: 'network' };
      }
    }),
    ...(nativeSave === undefined ? {} : {
      // The native service owns its file requests and waits for a save dialog.
      saveFile: (conversation: number, file: number) => withAccess<null>(async () => {
        // Its file requests are the native service's; the wait for a credential
        // replacement and the check of the sign-in are done here, before them.
        const go = await dmTransport.ready(new AbortController().signal);
        if (go !== 'ready') return { ok: false, failure: go === 'unauthorized' ? 'unauthorized' : 'network' };
        const outcome = await nativeSave({ conversation, file });
        if (outcome === 'unauthorized' || outcome === 'forbidden') return { ok: false, failure: outcome };
        if (outcome === 'failed') return { ok: false, failure: 'refused' };
        return { ok: true, value: null };
      }),
    }),
    // The inbox shows the selector only when it can read the current preference.
    ...(isDmOperationServed('getDmPreferences') ? {
      preferences: () => read(call('getDmPreferences'), dmPreferencesV1),
    } : {}),
    setPreferences: (accept) => {
      const request: DMPreferencesV1 = { accept };
      return write(call('putDmPreferences'), request, dmPreferencesV1, (parsed) => parsed as DMPreferencesV1);
    },
    // The per-person stream (state/personHub.ts), shared with calls, carries
    // the inbox's and the open transcript's updates as they happen. Polling is
    // only the fallback for while that stream is not connected; the snapshot
    // that follows a reconnect resyncs unread counts and history.
    live: (listener, onConnection) => {
      let connected = false;
      const connectionChanged = (open: boolean) => {
        if (connected === open) return;
        connected = open;
        onConnection?.(open);
      };
      const stream = personHub.subscribe({
        receive: (event) => {
          if ('open' in event) {
            connectionChanged(true);
            return;
          }
          if ('frame' in event) {
            const { frame } = event;
            const reason = access?.get().reason ?? null;
            if (reason !== null) {
              if (reason === 'forbidden' && (frame.kind === 'snapshot' || frame.kind === 'dm_settings_changed')) listener({ type: 'poll' });
              return;
            }
            switch (frame.kind) {
              case 'snapshot':
                connectionChanged(true);
                listener({ type: 'snapshot', snapshot: frame.snapshot });
                return;
              case 'dm_message':
                listener({ type: 'message', message: frame.message });
                return;
              case 'dm_message_edited':
                listener({ type: 'edited', frame: frame.edited });
                return;
              case 'dm_message_removed':
                listener({ type: 'removed', frame: frame.removed });
                return;
              case 'dm_changed':
                listener({ type: 'changed', conversation: frame.changed.conversation_id });
                return;
              case 'dm_settings_changed':
                listener({ type: 'settings' });
                return;
              default:
                return;
            }
          }
          // connecting, disconnected and access lost: not connected until the
          // socket opens again, so the poll below covers the gap.
          const wasConnected = connected;
          connectionChanged(false);
          if ('accessLost' in event) listener({ type: 'access-lost' });
          else if (wasConnected) listener({ type: 'lost' });
        },
      });
      const timer = window.setInterval(() => {
        if (!connected && document.visibilityState === 'visible') listener({ type: 'poll' });
      }, 15_000);
      return () => {
        window.clearInterval(timer);
        stream();
      };
    },
  };
}

export const dmApi = createDmApi();

// Guard every DM surface immediately. Only a fresh inbox read can lift a 403.
export function createDmSession() {
  let access: { readonly reason: DmAccessRefusal | null } = { reason: null };
  const listeners = new Set<() => void>();
  const api = createDmApi({
    get: () => access,
    set: (reason) => {
      if (access.reason === reason) return;
      access = { reason };
      for (const listener of listeners) listener();
    },
  });
  return {
    api,
    refusal: () => access.reason,
    subscribe: (listener: () => void) => {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
}
