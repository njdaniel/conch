// The app's API client: the one place a request is made. Every request is
// built from the list in logic/requests.ts, every answer is checked by the
// generated validators in logic/schema, and the bearer is held in this object's
// memory and nowhere else (#1109: Credential and API use; ADR-016 Decision 3).
//
// - The bearer is sent only in the Authorization header (logic/requests.ts
//   authorization). It is never in a URL, a log line or the diagnostics.
// - A 401 from an authenticated call is the credential being dead: onSignal is
//   told 'whoami_401' or 'ticket_401' so the app tears media down before it
//   shows signed out (logic/auth.ts). Session cleanup can finish after sign-out
//   and does not signal the current login.
// - Nothing here persists: no storage, no file. With notifications on, the
//   native side keeps the sign-in in Keystore-backed storage (#2866;
//   push/PushStore.kt) and the app restores it at launch (restore below).
//   React Native's HTTP client has a cache on disk, so every request says
//   no-store: without it, an answer's messages and names would be left there.
// - Direct messages and calls (#3332) are in a block of their own below. A
//   sign-in the server's DM guard refused asks for none of those routes again.
import type { ApiFailure, CameraClaimResult, TransmitAnswer, VoiceSessionResult } from '../logic/api';
import { afterAuthSignal } from '../logic/auth';
import { isDevelopmentServer } from '../logic/development';
import type { AuthSignal, AuthStep } from '../logic/auth';
import { authorization, build, type Built, type RequestName } from '../logic/requests';
import type {
  CreateSessionRequestV1,
  ListChannelMembersResponseV1,
  ListChannelsResponse,
  LoginRequestV1,
  LoginResponseV1,
  NotificationPreferencesV1,
  PushConfigV1,
  PutNotificationPreferencesRequestV1,
  RedeemSignInLinkRequestV1,
  RedeemSignInLinkResponseV1,
  SessionV1,
  VoiceTransmitReportV1,
  VoicePresenceV1,
  VoicePresenceV3,
  VoiceTransmitState,
  WhoAmIResponseV1,
} from '../logic/schema/generated';
import {
  errorV0,
  listChannelMembersResponseV1,
  listChannelsResponse,
  loginResponseV1,
  notificationPreferencesV1,
  pushConfigV1,
  redeemSignInLinkResponseV1,
  sessionV1,
  voiceCameraV1,
  voicePresenceV1,
  voicePresenceV3,
  voicePresenceV3Schema,
  voiceSessionResponseV1,
  whoAmIResponseV1,
} from '../logic/schema/generated';
import { fromServer, type Validator } from '../logic/schema/validate';
// Direct messages, blocks and calls (#3332).
import type { Clock } from '../logic/clock';
import { failureOf, type DmRefusal, type DmResult } from '../logic/dm';
import type { OpenResult, SocketEvents, SocketHandle } from '../logic/personStream';
import {
  blockV1,
  dmConversationV1,
  dmFileV1,
  dmPreferencesV1,
  dmReadStateV1,
  dmSnapshotV1,
  editDMMessageResponseV1,
  listBlocksResponseV1,
  listDMChangesResponseV1,
  listDMConversationsResponseV1,
  listDMMessagesResponseV1,
  listPrivateCallsResponseV1,
  openDMResponseV1,
  postDMMessageResponseV1,
  privateCallConflictV1,
  privateCallResponseV1,
  privateCallSessionV1,
  privateCallSnapshotV1,
  searchDMMessagesResponseV1,
  wsTicketV1,
  type BlockV1,
  type DMConversationV1,
  type DMFileV1,
  type DMMessageV1,
  type DMPreferencesV1,
  type DMReadStateV1,
  type DMSnapshotV1,
  type DMState,
  type EditDMMessageRequestV1,
  type EditDMMessageResponseV1,
  type InvitePrivateCallRequestV1,
  type ListBlocksResponseV1,
  type ListDMChangesResponseV1,
  type ListDMConversationsResponseV1,
  type ListDMMessagesResponseV1,
  type ListPrivateCallsResponseV1,
  type MarkReadRequestV1,
  type OpenDMRequestV1,
  type OpenDMResponseV1,
  type PostDMMessageRequestV1,
  type PostDMMessageResponseV1,
  type PrivateCallActionRequestV1,
  type PrivateCallConflictV1,
  type PrivateCallResponseV1,
  type PrivateCallSessionV1,
  type PrivateCallSnapshotV1,
  type PrivateCallV1,
  type SearchDMMessagesResponseV1,
  type SetDMStateRequestV1,
  type WSTicketV1,
} from '../logic/schema/generated';

export interface HttpResponse {
  readonly status: number;
  json(): Promise<unknown>;
  // A file's bytes (dmFileContent); React Native's fetch has it.
  blob?(): Promise<Blob>;
}

export interface HttpInit {
  readonly method: string;
  readonly headers: Readonly<Record<string, string>>;
  readonly body?: string | Blob;
  readonly signal?: AbortSignal;
}

// fetch, as the client needs it. The app passes the global one.
export type Fetch = (url: string, init: HttpInit) => Promise<HttpResponse>;

export type Result<T> =
  | { readonly ok: true; readonly value: T }
  | { readonly ok: false; readonly failure: ApiFailure; readonly status?: number; readonly code?: string };

export interface ClientOptions {
  readonly fetch: Fetch;
  // Told when the credential is refused; the app runs the steps in order.
  readonly onSignal: (signal: AuthSignal, steps: readonly AuthStep[]) => void;
  // A line for the diagnostics: route name and status only, never a URL.
  readonly note?: (message: string) => void;
  // Told when the bearer is forgotten: signed out, refused with a 401, or
  // another server typed. What was read with it goes with it (#3332).
  readonly onForgotten?: () => void;
  // The clock of the requests' deadline, and what opens a socket. Without
  // them there is no deadline and no socket.
  readonly clock?: Clock;
  readonly socket?: (url: string, events: SocketEvents) => SocketHandle;
}


export interface SessionRegistration {
  readonly id: number;
  readonly end: () => Promise<void>;
}

interface DmRequest {
  readonly query?: Readonly<Record<string, string | undefined>>;
  readonly body?: unknown;
  readonly file?: { readonly name: string; readonly type: string; readonly bytes: Blob };
  // Told a file's bytes.
  readonly bytes?: (bytes: Blob) => void;
  // The caller no longer wants it.
  readonly abort?: AbortSignal;
}

interface SessionAuth {
  readonly origin: string;
  readonly bearer: string | null;
}

export class ApiClient {
  private readonly options: ClientOptions;
  private origin = '';
  private bearer: string | null = null;
  // The server that refused version 3 of the voice presence, and serves 1.
  private presenceV1At: string | null = null;

  constructor(options: ClientOptions) {
    this.options = options;
  }

  // The server the person typed. Plain HTTP is the development profile (the
  // debug build allows cleartext; the release build does not).
  // A different server is a different credential's world: the bearer held for
  // the old one is forgotten, never sent to the new one.
  setServer(origin: string): void {
    const next = origin.trim().replace(/\/+$/, '');
    if (next !== this.origin) this.forget();
    this.origin = next;
    // It may have been upgraded since.
    this.presenceV1At = null;
  }

  get server(): string {
    return this.origin;
  }

  // The address in use is plain http:// (the development profile, M-R1). Read
  // from the address itself, so the marking cannot disagree with the connection.
  get development(): boolean {
    return isDevelopmentServer(this.origin);
  }

  get signedIn(): boolean {
    return this.bearer !== null;
  }

  // The bearer, for the diagnostics' redactor to hold and for nothing else.
  get secret(): string | null {
    return this.bearer;
  }

  // signOut forgets the bearer. The caller has already torn media down.
  signOut(): void {
    this.forget();
  }

  // replace takes a new bearer, and with the old one goes what was read with
  // it: the new sign-in may be another person's.
  private replace(bearer: string | null): void {
    this.forget();
    this.bearer = bearer;
  }

  private forget(): void {
    const held = this.bearer !== null;
    this.bearer = null;
    this.dmRefused = null;
    if (held) this.options.onForgotten?.();
  }

  // restore takes back a sign-in the native side kept while notifications
  // were on (#2866). The caller checks it with whoami before using it.
  restore(origin: string, bearer: string): void {
    this.setServer(origin);
    this.replace(bearer === '' ? null : bearer);
  }

  // logout revokes the credential on the server (DELETE
  // /v1/credentials/current). Best effort: the caller forgets the bearer
  // whatever the answer. A 401 here signals nothing: it is already gone.
  async logout(): Promise<Result<null>> {
    const reply = await this.send('logout', {}, {}, undefined, true, undefined, null);
    return reply.ok ? { ok: true, value: null } : reply;
  }

  async pushConfig(): Promise<Result<PushConfigV1>> {
    return this.getJson('pushConfig', {}, pushConfigV1, 'whoami_401');
  }

  async notificationPreferences(): Promise<Result<NotificationPreferencesV1>> {
    return this.getJson('notificationPreferences', {}, notificationPreferencesV1, 'whoami_401');
  }

  async putNotificationPreferences(body: PutNotificationPreferencesRequestV1): Promise<Result<NotificationPreferencesV1>> {
    const reply = await this.send('putNotificationPreferences', {}, {}, body, true, undefined, 'whoami_401');
    return reply.ok ? this.read(reply.value, notificationPreferencesV1) : reply;
  }

  async login(name: string, password: string): Promise<Result<LoginResponseV1>> {
    const body: LoginRequestV1 = { name, password };
    const reply = await this.send('login', {}, {}, body, false);
    if (!reply.ok) return reply;
    const out = await this.read(reply.value, loginResponseV1);
    if (out.ok && out.value.next === 'signed_in') this.replace(out.value.token);
    return out;
  }

  // redeemSignInLink spends a one-use code. The link may be pasted whole
  // (<origin>/app/#/signin/<code>) or as the bare code.
  async redeemSignInLink(codeOrLink: string): Promise<Result<RedeemSignInLinkResponseV1>> {
    const target = signInTarget(codeOrLink, this.origin);
    if (!target.ok) return { ok: false, failure: 'invalid', code: target.code };
    const body: RedeemSignInLinkRequestV1 = { code: target.code };
    const reply = await this.send('redeemSignInLink', {}, {}, body, false);
    if (!reply.ok) return reply;
    const out = await this.read(reply.value, redeemSignInLinkResponseV1);
    if (out.ok) this.replace(out.value.token);
    return out;
  }

  async whoami(): Promise<Result<WhoAmIResponseV1>> {
    return this.getJson('whoami', {}, whoAmIResponseV1, 'whoami_401');
  }

  async channels(): Promise<Result<ListChannelsResponse>> {
    return this.getJson('listChannels', {}, listChannelsResponse, 'whoami_401');
  }

  async members(channel: string): Promise<Result<ListChannelMembersResponseV1>> {
    return this.getJson('listMembers', { channel }, listChannelMembersResponseV1, 'whoami_401');
  }

  async createSession(): Promise<Result<SessionRegistration>> {
    // The server may commit before sign-out. Keep reading the reply and bind
    // cleanup to this request's server and bearer, even after another login.
    const auth = { origin: this.origin, bearer: this.bearer };
    const body: CreateSessionRequestV1 = { client: 'android' };
    const reply = await this.send('createSession', {}, {}, body, true, undefined, 'whoami_401', auth);
    if (!reply.ok) return reply;
    const session = await this.read(reply.value, sessionV1);
    if (!session.ok) return session;
    const { id } = session.value;
    return { ok: true, value: { id, end: () => this.endSession(id, auth) } };
  }

  async heartbeatSession(id: number, signal: AbortSignal): Promise<Result<SessionV1>> {
    const reply = await this.send('heartbeatSession', { id: String(id) }, {}, undefined, true, signal, 'whoami_401');
    return reply.ok ? this.read(reply.value, sessionV1) : reply;
  }

  private async endSession(id: number, auth: SessionAuth): Promise<void> {
    await this.send('endSession', { id: String(id) }, {}, undefined, true, undefined, null, auth);
  }

  // presence asks for version 3, the one that says who a moderator muted
  // (#3610). Every older server still works: one that knows no versions ignores
  // the question and answers version 1, and one that knows others refuses it
  // with a 400. That one is asked for version 1 instead, and from then on only
  // for that, so it costs one request more in all.
  presence(channel: string): Promise<Result<VoicePresenceV1 | VoicePresenceV3>> {
    return withDeadline<Result<VoicePresenceV1 | VoicePresenceV3>>(this.options.clock, (abort) => this.presenceNow(channel, abort), { ok: false, failure: 'network' }, requestDeadline);
  }

  private async presenceNow(channel: string, abort: AbortSignal): Promise<Result<VoicePresenceV1 | VoicePresenceV3>> {
    const { origin } = this;
    if (this.presenceV1At !== origin) {
      const reply = await this.send('voicePresence', { channel }, { schema: voicePresenceV3Schema }, undefined, true, abort, 'whoami_401');
      if (reply.ok) return this.read<VoicePresenceV1 | VoicePresenceV3>(reply.value, eitherPresence);
      if (reply.status !== 400 || origin !== this.origin) return reply;
    }
    const old = await this.getJson('voicePresence', { channel }, voicePresenceV1, 'whoami_401', abort);
    if (old.ok) this.presenceV1At = origin;
    return old;
  }

  voiceSession(channel: string): Promise<VoiceSessionResult> {
    const ask = async (abort: AbortSignal): Promise<VoiceSessionResult> => {
      const reply = await this.send('voiceSession', { channel }, {}, undefined, true, abort);
      if (!reply.ok) return reply;
      return this.read(reply.value, voiceSessionResponseV1);
    };
    return withDeadline<VoiceSessionResult>(this.options.clock, ask, { ok: false, failure: 'network' }, requestDeadline);
  }

  // reportTransmit is one transmit report; the ReportQueue calls it.
  async reportTransmit(channel: string, state: VoiceTransmitState, signal: AbortSignal): Promise<TransmitAnswer> {
    const body: VoiceTransmitReportV1 = { state };
    const reply = await this.send('voiceTransmit', { channel }, {}, body, true, signal);
    if (!reply.ok) {
      if (reply.failure === 'unauthorized') return 'unauthorized';
      return reply.failure === 'network' ? 'failed' : reply.status !== undefined && reply.status >= 500 ? 'failed' : reply.status === 429 ? 'rate_limited' : 'no_session';
    }
    return 'ok';
  }

  // claimCamera claims the camera: without startedAt it starts a claim (the
  // camera button alone); with it, it names the claim it continues. Only
  // `started_at` is ever sent as a query: never `participant=`.
  async claimCamera(channel: string, startedAt?: string): Promise<CameraClaimResult> {
    const reply = await this.send('claimCamera', { channel }, { started_at: startedAt }, undefined, true, undefined, 'whoami_401');
    if (!reply.ok) return reply;
    return this.read(reply.value, voiceCameraV1);
  }

  // releaseCamera ends the claim whose started_at it names, and no other.
  async releaseCamera(channel: string, startedAt: string): Promise<Result<null>> {
    const reply = await this.send('stopCamera', { channel }, { started_at: startedAt }, undefined, true, undefined, 'whoami_401');
    return reply.ok ? { ok: true, value: null } : reply;
  }

  // ---- internals

  private async getJson<T>(name: RequestName, params: Record<string, string>, check: Validator<T>, signal: AuthSignal, abort?: AbortSignal): Promise<Result<T>> {
    const reply = await this.send(name, params, {}, undefined, true, abort, signal);
    if (!reply.ok) return reply;
    return this.read(reply.value, check);
  }

  // read is the one reader of an answer. A newer server may add a field, and an
  // installed app must not lose the whole answer over it (#3798), so this goes
  // through fromServer: what the type lacks is dropped, what it names is
  // checked.
  private async read<T>(res: HttpResponse, check: Validator<T>): Promise<Result<T>> {
    try {
      const parsed: unknown = await res.json();
      if (fromServer(check)(parsed).length === 0) return { ok: true, value: parsed as T };
    } catch {
      // Fall through: not a document of the shape.
    }
    return { ok: false, failure: 'invalid' };
  }

  // send makes one request from the list. It answers the response on a 2xx and
  // a failure otherwise. A 401 raises the auth signal for the current login.
  private async send(
    name: RequestName,
    params: Record<string, string>,
    query: Record<string, string | undefined>,
    body: unknown,
    authed: boolean,
    abort?: AbortSignal,
    signal: AuthSignal | null = 'ticket_401',
    auth: SessionAuth = { origin: this.origin, bearer: this.bearer },
    file?: { readonly name: string; readonly type: string; readonly bytes: Blob },
  ): Promise<{ ok: true; value: HttpResponse } | { ok: false; failure: ApiFailure; status?: number; code?: string; refused?: unknown; said?: string }> {
    const built: Built = build(name, params, query);
    const headers: Record<string, string> = { Accept: 'application/json', 'Cache-Control': 'no-store' };
    const { origin, bearer } = auth;
    if (authed) {
      if (bearer === null) return { ok: false, failure: 'unauthorized' };
      Object.assign(headers, authorization(bearer));
    }
    if (body !== undefined) headers['Content-Type'] = 'application/json';
    if (file !== undefined) {
      headers['Content-Type'] = file.type;
      // Another app chose the name, and half a surrogate pair in it would make
      // encodeURIComponent throw.
      headers[fileNameHeader] = encodeURIComponent(file.name.replace(/[\ud800-\udfff]/gu, '\ufffd'));
      // The server says yes before the bytes go out. Without this, one that
      // refuses (too large, switched off) answers and closes the connection
      // while the phone still sends, and the phone never sees the answer.
      headers.Expect = '100-continue';
    }
    let res: HttpResponse;
    try {
      res = await this.options.fetch(origin + built.url, {
        method: built.method,
        headers,
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
        ...(file === undefined ? {} : { body: file.bytes }),
        ...(abort === undefined ? {} : { signal: abort }),
      });
    } catch {
      this.options.note?.(`${name}: no answer`);
      return { ok: false, failure: 'network' };
    }
    this.options.note?.(`${name}: ${res.status}`);
    if (res.status >= 200 && res.status < 300) return { ok: true, value: res };
    if (res.status === 401 && authed) {
      // The credential is dead: forget it, then let the app tear media down and
      // show signed out (auth.ts gives the order).
      if (signal !== null && !abort?.aborted && bearer === this.bearer && origin === this.origin) {
        this.forget();
        this.options.onSignal(signal, afterAuthSignal(signal));
      }
      return { ok: false, failure: 'unauthorized', status: 401 };
    }
    const { code, refused, said } = await refusalOf(res);
    return { ok: false, failure: 'invalid', status: res.status, ...(code === undefined ? {} : { code }), refused, ...(said === undefined ? {} : { said }) };
  }

  // ---- direct messages, blocks and calls (#3332)

  // The bearer the server's DM guard refused (ADR-017 Decision 7: a sign-in
  // made by someone else). The refusal is final for that sign-in, so none of
  // the routes below is asked again while it is the one in use.
  private dmRefused: string | null = null;

  // dm makes one request of this block: the answer checked by its validator,
  // the whole of it (body included) within the deadline, and a refusal reduced
  // to what the app may act on (logic/dm.ts failureOf).
  private async dm<T>(name: RequestName, params: Record<string, string | number>, check: Validator<T> | null, more: DmRequest = {}): Promise<DmResult<T>> {
    const { bearer } = this;
    if (bearer !== null && bearer === this.dmRefused) return { ok: false, failure: 'own_sign_in_required' };
    const path = Object.fromEntries(Object.entries(params).map(([key, value]) => [key, String(value)]));
    const run = async (abort: AbortSignal): Promise<DmResult<T>> => {
      const reply = await this.send(name, path, more.query ?? {}, more.body, true, abort, name === 'wsTicket' ? 'ticket_401' : 'whoami_401', { origin: this.origin, bearer }, more.file);
      if (reply.ok) {
        if (more.bytes !== undefined) {
          const bytes = await reply.value.blob?.().catch(() => undefined);
          if (bytes !== undefined) more.bytes(bytes);
        }
        if (check === null) return { ok: true, value: null as T };
        const value = await this.read(reply.value, check);
        // Cut off, or not the document asked for: it says nothing.
        return value.ok ? value : { ok: false, failure: 'network' };
      }
      const failure = reply.failure === 'unauthorized' ? 'unauthorized' : reply.status === undefined ? 'network' : failureOf(reply.status, reply.code);
      if (failure === 'own_sign_in_required' && bearer !== null && bearer === this.bearer) this.dmRefused = bearer;
      return { ok: false, failure, ...(reply.code === undefined ? {} : { code: reply.code }), ...(reply.refused === undefined ? {} : { refused: reply.refused }), ...(reply.said === undefined ? {} : { said: reply.said }) };
    };
    return withDeadline(this.options.clock, run, { ok: false, failure: 'network' }, more.file === undefined && more.bytes === undefined ? requestDeadline : fileDeadline, more.abort);
  }

  // The inbox.
  dmSnapshot(): Promise<DmResult<DMSnapshotV1>> {
    return this.dm('dmSnapshot', {}, dmSnapshotV1);
  }

  listDms(state?: Exclude<DMState, 'hidden'>, cursor?: string): Promise<DmResult<ListDMConversationsResponseV1>> {
    return this.dm('listDms', {}, listDMConversationsResponseV1, { query: { state, cursor } });
  }

  async openDm(peer: number): Promise<DmResult<DMConversationV1>> {
    const body: OpenDMRequestV1 = { peer_id: peer };
    const r = await this.dm<OpenDMResponseV1>('openDm', {}, openDMResponseV1, { body });
    return r.ok ? { ok: true, value: r.value.conversation } : r;
  }

  getDm(conversation: number): Promise<DmResult<DMConversationV1>> {
    return this.dm('getDm', { conversation }, dmConversationV1);
  }

  setDmState(conversation: number, state: DMState): Promise<DmResult<DMConversationV1>> {
    const body: SetDMStateRequestV1 = { state };
    return this.dm('setDmState', { conversation }, dmConversationV1, { body });
  }

  // The messages.
  listDmMessages(conversation: number, before?: number): Promise<DmResult<ListDMMessagesResponseV1>> {
    return this.dm('listDmMessages', { conversation }, listDMMessagesResponseV1, { query: { order: 'desc', before: text(before), limit: '50' } });
  }

  listDmChanges(conversation: number, after: number): Promise<DmResult<ListDMChangesResponseV1>> {
    return this.dm('listDmChanges', { conversation }, listDMChangesResponseV1, { query: { after: String(after) } });
  }

  async postDmMessage(conversation: number, body: PostDMMessageRequestV1): Promise<DmResult<DMMessageV1>> {
    const r = await this.dm<PostDMMessageResponseV1>('postDmMessage', { conversation }, postDMMessageResponseV1, { body });
    return r.ok ? { ok: true, value: r.value.message } : r;
  }

  async editDmMessage(conversation: number, message: number, text: string): Promise<DmResult<DMMessageV1>> {
    const body: EditDMMessageRequestV1 = { body: text };
    const r = await this.dm<EditDMMessageResponseV1>('editDmMessage', { conversation, message }, editDMMessageResponseV1, { body });
    return r.ok ? { ok: true, value: r.value.message } : r;
  }

  removeDmMessage(conversation: number, message: number): Promise<DmResult<null>> {
    return this.dm('removeDmMessage', { conversation, message }, null);
  }

  markDmRead(conversation: number, lastRead: number): Promise<DmResult<DMReadStateV1>> {
    const body: MarkReadRequestV1 = { last_read_id: lastRead };
    return this.dm('markDmRead', { conversation }, dmReadStateV1, { body });
  }

  searchDmMessages(conversation: number, words: string, before?: number): Promise<DmResult<SearchDMMessagesResponseV1>> {
    return this.dm('searchDmMessages', { conversation }, searchDMMessagesResponseV1, { query: { q: words, before: text(before), limit: '50' } });
  }

  // Files.
  uploadDmFile(conversation: number, name: string, type: string, bytes: Blob, abort?: AbortSignal): Promise<DmResult<DMFileV1>> {
    return this.dm('uploadDmFile', { conversation }, dmFileV1, { file: { name, type, bytes }, ...(abort === undefined ? {} : { abort }) });
  }

  dmFile(conversation: number, file: number): Promise<DmResult<DMFileV1>> {
    return this.dm('dmFile', { conversation, file }, dmFileV1);
  }

  // dmFileContent is the one answer that is not a document: the file's bytes,
  // as the server has them.
  async dmFileContent(conversation: number, file: number): Promise<DmResult<Blob>> {
    let bytes: Blob | undefined;
    const r = await this.dm('dmFileContent', { conversation, file }, null, { bytes: (b) => (bytes = b) });
    if (!r.ok) return r;
    return bytes === undefined ? { ok: false, failure: 'network' } : { ok: true, value: bytes };
  }

  // The person's own settings.
  dmPreferences(): Promise<DmResult<DMPreferencesV1>> {
    return this.dm('dmPreferences', {}, dmPreferencesV1);
  }

  putDmPreferences(body: DMPreferencesV1): Promise<DmResult<DMPreferencesV1>> {
    return this.dm('putDmPreferences', {}, dmPreferencesV1, { body });
  }

  listBlocks(): Promise<DmResult<ListBlocksResponseV1>> {
    return this.dm('listBlocks', {}, listBlocksResponseV1);
  }

  putBlock(principal: number): Promise<DmResult<BlockV1>> {
    return this.dm('putBlock', { principal_id: principal }, blockV1);
  }

  deleteBlock(principal: number): Promise<DmResult<null>> {
    return this.dm('deleteBlock', { principal_id: principal }, null);
  }

  // Calls. A transition the server answers with call_state_changed carries the
  // call as it is now (callNow).
  invitePrivateCall(conversation: number, body: InvitePrivateCallRequestV1): Promise<DmResult<PrivateCallResponseV1>> {
    return this.dm('invitePrivateCall', { conversation }, privateCallResponseV1, { body });
  }

  listPrivateCalls(conversation: number, cursor?: string): Promise<DmResult<ListPrivateCallsResponseV1>> {
    return this.dm('listPrivateCalls', { conversation }, listPrivateCallsResponseV1, { query: { cursor } });
  }

  currentPrivateCall(): Promise<DmResult<PrivateCallSnapshotV1>> {
    return this.dm('currentPrivateCall', {}, privateCallSnapshotV1);
  }

  acceptPrivateCall(call: string, body: PrivateCallActionRequestV1): Promise<DmResult<PrivateCallResponseV1>> {
    return this.dm('acceptPrivateCall', { call }, privateCallResponseV1, { body });
  }

  declinePrivateCall(call: string, body: PrivateCallActionRequestV1): Promise<DmResult<PrivateCallResponseV1>> {
    return this.dm('declinePrivateCall', { call }, privateCallResponseV1, { body });
  }

  cancelPrivateCall(call: string, body: PrivateCallActionRequestV1): Promise<DmResult<PrivateCallResponseV1>> {
    return this.dm('cancelPrivateCall', { call }, privateCallResponseV1, { body });
  }

  hangupPrivateCall(call: string, body: PrivateCallActionRequestV1): Promise<DmResult<PrivateCallResponseV1>> {
    return this.dm('hangupPrivateCall', { call }, privateCallResponseV1, { body });
  }

  privateCallSession(call: string): Promise<DmResult<PrivateCallSessionV1>> {
    return this.dm('privateCallSession', { call }, privateCallSessionV1);
  }

  // openPersonSocket opens the per-person stream: a single-use ticket, then
  // the socket, whose address carries that ticket and nothing else. The
  // bearer is only in the ticket request's header.
  async openPersonSocket(events: SocketEvents): Promise<OpenResult> {
    const { origin, bearer } = this;
    const ticket = await this.dm<WSTicketV1>('wsTicket', {}, wsTicketV1);
    if (!ticket.ok) return { ok: false, final: ticket.failure === 'unauthorized' || ticket.failure === 'own_sign_in_required' };
    // Signed out, or in as someone else, while the ticket was on its way.
    if (bearer === null || bearer !== this.bearer || origin !== this.origin || this.options.socket === undefined) return { ok: false, final: true };
    try {
      const socket = this.options.socket(origin.replace(/^http/i, 'ws') + build('personSocket', {}, { ticket: ticket.value.ticket }).url, {
        onOpen: () => {
          this.options.note?.('personSocket: open');
          events.onOpen();
        },
        onFrame: events.onFrame,
        // The code only: a reason can hold the address.
        onClose: (code, reason) => {
          this.options.note?.(`personSocket: closed ${code}`);
          events.onClose(code, reason);
        },
      });
      return { ok: true, value: socket };
    } catch {
      return { ok: false, final: false };
    }
  }
}

// eitherPresence checks a presence document by the version it names.
const eitherPresence: Validator<VoicePresenceV1 | VoicePresenceV3> = (value, path) =>
  (value as { schema?: unknown } | null)?.schema === voicePresenceV3Schema ? voicePresenceV3(value, path) : voicePresenceV1(value, path);

// refusalOf reads a refusal's document: its code, and the document itself for
// the one route whose refusal says more (callNow below).
async function refusalOf(res: HttpResponse): Promise<{ readonly code?: string; readonly refused?: unknown; readonly said?: string }> {
  try {
    const body: unknown = await res.json();
    if (fromServer(privateCallConflictV1)(body).length === 0) return { code: (body as PrivateCallConflictV1).code, refused: body };
    if (fromServer(errorV0)(body).length === 0) {
      const { code, message } = body as { code: string; message: string };
      // For the screen alone (logic/dm.ts refusalLine), and never for the note.
      return { code, said: message.slice(0, 300) };
    }
  } catch {
    // No document, or not one.
  }
  return {};
}

// ---- direct messages, blocks and calls (#3332)

const fileNameHeader = 'X-Conch-Filename';

const text = (n: number | undefined): string | undefined => (n === undefined ? undefined : String(n));

// callNow is the call a refused transition named: how it stands now.
export function callNow(refusal: DmRefusal): PrivateCallV1 | null {
  return refusal.code === 'call_state_changed' && refusal.refused !== undefined ? (refusal.refused as PrivateCallConflictV1).call : null;
}

// How long one of these requests may take, its body included, and the two a
// join waits for (#3712). React Native sets no limit of its own, so without one
// a server that never answers would leave "Sending…" or "Joining" up for good.
export const requestDeadline = 10_000;
// A file's bytes take longer on a phone's connection (#3334): 10 MB at
// 0.5 Mbit/s fit in this.
export const fileDeadline = 180_000;

async function withDeadline<T>(clock: Clock | undefined, run: (abort: AbortSignal) => Promise<T>, late: T, ms: number, given?: AbortSignal): Promise<T> {
  const controller = new AbortController();
  if (clock === undefined) return run(controller.signal);
  let timer: unknown;
  const over = new Promise<T>((resolve) => {
    const end = (): void => {
      resolve(late);
      controller.abort();
    };
    timer = clock.setTimeout(end, ms);
    given?.addEventListener('abort', end);
  });
  try {
    return await Promise.race([run(controller.signal), over]);
  } finally {
    clock.clearTimeout(timer);
  }
}

// Why a pasted sign-in link is refused before anything is sent. The app turns
// each code into words (ui/SignIn.tsx).
export type SignInRefusal = 'link_other_server' | 'link_malformed';

// signInTarget reads a pasted sign-in link (<origin>/app/#/signin/<code>) or a
// bare code. A link names the server it was made for; one that names another
// server than the one typed is refused, so a code is never handed to a server
// the person did not mean. A malformed percent escape is a refusal, never a
// throw.
export function signInTarget(text: string, server: string): { readonly ok: true; readonly code: string } | { readonly ok: false; readonly code: SignInRefusal } {
  const t = text.trim();
  const match = /^(https?:\/\/[^/?#\s]+)[^#\s]*#\/signin\/([^/?\s]+)/i.exec(t);
  if (match?.[1] === undefined || match[2] === undefined) {
    // No link shape: the text as typed is a bare code (a link of another shape
    // is not a code and the server refuses it).
    return /#\/signin\//.test(t) ? { ok: false, code: 'link_malformed' } : { ok: true, code: t };
  }
  const origin = (s: string): string => s.trim().replace(/\/+$/, '').toLowerCase();
  if (origin(match[1]) !== origin(server)) return { ok: false, code: 'link_other_server' };
  try {
    return { ok: true, code: decodeURIComponent(match[2]) };
  } catch {
    return { ok: false, code: 'link_malformed' };
  }
}

// signInCode is the code of a pasted sign-in link, or the text as typed. A
// malformed escape leaves the code as it is written.
export function signInCode(text: string): string {
  const t = text.trim();
  const match = /#\/signin\/([^/?\s]+)/.exec(t);
  if (match?.[1] === undefined) return t;
  try {
    return decodeURIComponent(match[1]);
  } catch {
    return match[1];
  }
}
