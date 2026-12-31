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
import type { Validator } from '../logic/schema/validate';

export interface HttpResponse {
  readonly status: number;
  json(): Promise<unknown>;
}

export interface HttpInit {
  readonly method: string;
  readonly headers: Readonly<Record<string, string>>;
  readonly body?: string;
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
}

export interface SessionRegistration {
  readonly id: number;
  readonly end: () => Promise<void>;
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
    if (next !== this.origin) this.bearer = null;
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
    this.bearer = null;
  }

  // restore takes back a sign-in the native side kept while notifications
  // were on (#2866). The caller checks it with whoami before using it.
  restore(origin: string, bearer: string): void {
    this.setServer(origin);
    this.bearer = bearer === '' ? null : bearer;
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
    if (out.ok && out.value.next === 'signed_in') this.bearer = out.value.token;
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
    if (out.ok) this.bearer = out.value.token;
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
  async presence(channel: string): Promise<Result<VoicePresenceV1 | VoicePresenceV3>> {
    const { origin } = this;
    if (this.presenceV1At !== origin) {
      const reply = await this.send('voicePresence', { channel }, { schema: voicePresenceV3Schema }, undefined, true, undefined, 'whoami_401');
      if (reply.ok) return this.read<VoicePresenceV1 | VoicePresenceV3>(reply.value, eitherPresence);
      if (reply.status !== 400 || origin !== this.origin) return reply;
    }
    const old = await this.getJson('voicePresence', { channel }, voicePresenceV1, 'whoami_401');
    if (old.ok) this.presenceV1At = origin;
    return old;
  }

  async voiceSession(channel: string): Promise<VoiceSessionResult> {
    const reply = await this.send('voiceSession', { channel }, {}, undefined, true);
    if (!reply.ok) return reply;
    return this.read(reply.value, voiceSessionResponseV1);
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

  private async getJson<T>(name: RequestName, params: Record<string, string>, check: Validator<T>, signal: AuthSignal): Promise<Result<T>> {
    const reply = await this.send(name, params, {}, undefined, true, undefined, signal);
    if (!reply.ok) return reply;
    return this.read(reply.value, check);
  }

  private async read<T>(res: HttpResponse, check: Validator<T>): Promise<Result<T>> {
    try {
      const parsed: unknown = await res.json();
      if (check(parsed).length === 0) return { ok: true, value: parsed as T };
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
  ): Promise<{ ok: true; value: HttpResponse } | { ok: false; failure: ApiFailure; status?: number; code?: string }> {
    const built: Built = build(name, params, query);
    const headers: Record<string, string> = { Accept: 'application/json' };
    const { origin, bearer } = auth;
    if (authed) {
      if (bearer === null) return { ok: false, failure: 'unauthorized' };
      Object.assign(headers, authorization(bearer));
    }
    if (body !== undefined) headers['Content-Type'] = 'application/json';
    let res: HttpResponse;
    try {
      res = await this.options.fetch(origin + built.url, {
        method: built.method,
        headers,
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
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
        this.bearer = null;
        this.options.onSignal(signal, afterAuthSignal(signal));
      }
      return { ok: false, failure: 'unauthorized', status: 401 };
    }
    const code = await refusalCode(res);
    return code === undefined ? { ok: false, failure: 'invalid', status: res.status } : { ok: false, failure: 'invalid', status: res.status, code };
  }
}

// eitherPresence checks a presence document by the version it names.
const eitherPresence: Validator<VoicePresenceV1 | VoicePresenceV3> = (value, path) =>
  (value as { schema?: unknown } | null)?.schema === voicePresenceV3Schema ? voicePresenceV3(value, path) : voicePresenceV1(value, path);

async function refusalCode(res: HttpResponse): Promise<string | undefined> {
  try {
    const body: unknown = await res.json();
    if (errorV0(body).length === 0) return (body as { code: string }).code;
  } catch {
    // No document, or not one.
  }
  return undefined;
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
