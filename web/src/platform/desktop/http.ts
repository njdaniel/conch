// The desktop's HttpTransport: every method is a call of window.conchDesktop
// (./bridge), answered by main, which makes the request, holds the bearer and
// validates the answer. This module turns main's answers back into the
// Response the client reads, so the client's own code runs unchanged.
//
// It never sees a credential. The `token` the client passes is the stand-in of
// ./credentials (or a pasted credential on its way to main); the transport
// ignores it, and main sends the real bearer. A response that carries a token
// is rebuilt with the stand-in in the token's place.
import type { CreateHookRequest } from '../../schema/admin';
import type { LoginRequestV1, RedeemSetupTokenRequestV1, ResetPasswordRequestV1, TOTPLoginRequestV1 } from '../../schema/auth';
import type { JoinAccountRequestV1, JoinGuestRequestV1 } from '../../schema/guest';
import type { CreateInviteRequestV2, RedeemInviteGuestRequestV1, RedeemInviteRequestV2 } from '../../schema/invite';
import type { CreateCredentialRequestV1 } from '../../schema/credential';
import type { CreateDeviceLinkRequestV1, CreateSignInLinkRequestV1, RedeemSignInLinkRequestV1 } from '../../schema/signin';
import type { RedeemRecoveryCodeRequestV1 } from '../../schema/generated';
import { AVATAR_MEDIA_TYPE, MAX_AVATAR_UPLOAD_BYTES } from '../../schema/principal';
import { DESKTOP_UNAVAILABLE, DESKTOP_UPLOAD_MAX_BYTES } from '../../appLimit';
import { ifMatchOf, operations, type Call, type OperationId } from '../operations';
import type { HttpTransport } from '../types';
import type { BridgeReply, BridgeRequest, ConchDesktopBridge, NoAnswerReason, ReplaceCredentialRequest, SignInOutcome } from './bridge';
import { bridge } from './access';
import { holdHandle, isSessionToken, kept, STAND_IN } from './credentials';

const json = 'application/json';

const reasons: Readonly<Record<NoAnswerReason, string>> = {
  certificate: 'the server’s certificate is not trusted by this computer',
  redirect: 'the server tried to redirect the request',
  oversize: 'the server’s answer was too large',
  invalid: 'incompatible: the server’s answer was not what this app version expects',
  stale: 'the answer was for a sign-in that has ended',
  unsupported: 'the desktop app cannot do this yet',
  'no-server': 'no server address has been set',
  incompatible: 'this server’s version has not been tested with this app',
};

// What the page is told of an operation that main refused to make for it: not
// a network failure, which "Cannot reach the server" would call it, but a
// refusal of this app's, with a code of its own. The server was never asked.
const UNAVAILABLE = { code: DESKTOP_UNAVAILABLE, message: 'The desktop app does not do this.' } as const;

function unavailable(): Promise<Response> {
  return Promise.resolve(jsonResponse(501, UNAVAILABLE));
}

// noAnswer is "no answer at all", as fetch rejects: the client reports it as
// a network failure.
function noAnswer(reason?: NoAnswerReason): Promise<never> {
  return Promise.reject(new TypeError(reason === undefined ? 'the server did not answer' : reasons[reason]));
}

function jsonResponse(status: number, body: unknown, extra?: Readonly<Record<string, string>>): Response {
  const headers = new Headers(extra);
  const empty = body === undefined || status === 204 || status === 205 || status === 304;
  if (!empty) headers.set('Content-Type', json);
  return new Response(empty ? null : JSON.stringify(body), { status, headers });
}

function fromReply(reply: BridgeReply): Promise<Response> {
  switch (reply.kind) {
    case 'none':
      // Main refused the operation: the server was not asked, and it did not
      // fail to answer.
      return reply.reason === 'unsupported' ? unavailable() : noAnswer(reply.reason);
    case 'unauthorized':
      return Promise.resolve(jsonResponse(401, { code: 'unauthorized', message: 'The sign-in has ended.' }));
    case 'reply':
      return Promise.resolve(
        jsonResponse(reply.status, reply.body, {
          ...(reply.retryAfter === undefined ? {} : { 'Retry-After': String(reply.retryAfter) }),
          ...(reply.requestId === undefined ? {} : { 'X-Request-Id': reply.requestId }),
          ...(reply.etag === undefined ? {} : { ETag: reply.etag }),
        }),
      );
  }
}

// refusePreview throws for a call that asks for a preview where none can be
// had: only a previewable read carries previewAs, so a write, an open call, an
// upload or a download can never answer as someone else. Main refuses it too.
function refusePreview(call: Call): void {
  if (call.previewAs !== undefined) throw new TypeError(reasons.unsupported);
}

function requestOf(call: Call, body?: unknown, keepalive?: boolean): BridgeRequest {
  const previewable = operations[call.op].previewable === true && operations[call.op].method === 'GET';
  if (call.previewAs !== undefined && !previewable) throw new TypeError(reasons.unsupported);
  const ifMatch = ifMatchOf(call);
  return {
    operation: call.op,
    ...(ifMatch === undefined ? {} : { ifMatch }),
    ...(call.previewAs === undefined ? {} : { previewAs: call.previewAs }),
    ...(call.params === undefined ? {} : { params: call.params }),
    ...(call.query === undefined ? {} : { query: call.query }),
    ...(body === undefined ? {} : { body }),
    ...(keepalive === undefined ? {} : { keepalive }),
  };
}

// refusal rebuilds a server's refusal of a sign-in step: its status, its error
// document and its Retry-After.
function refusal(outcome: Extract<SignInOutcome, { kind: 'unauthorized' | 'invalid' }>): Response {
  const doc = {
    code: outcome.code ?? 'refused',
    message: outcome.message ?? '',
    ...(outcome.retryAfter === undefined ? {} : { retry_after_seconds: outcome.retryAfter }),
  };
  return jsonResponse(outcome.status >= 200 && outcome.status < 600 ? outcome.status : 502, doc, {
    ...(outcome.retryAfter === undefined ? {} : { 'Retry-After': String(outcome.retryAfter) }),
    ...(outcome.requestId === undefined ? {} : { 'X-Request-Id': outcome.requestId }),
  });
}

// fromOutcome is the answer of a sign-in step as the client reads it: the
// server's own document with the stand-in where the token was.
function fromOutcome(id: OperationId, outcome: SignInOutcome): Promise<Response> {
  if (outcome.ok) {
    const holdsToken = operations[id].credentials?.includes('token') === true && outcome.who !== null;
    return Promise.resolve(jsonResponse(200, holdsToken ? { ...outcome.answer, token: STAND_IN } : outcome.answer));
  }
  switch (outcome.kind) {
    case 'challenge':
      return Promise.resolve(jsonResponse(200, { next: 'totp', challenge: outcome.challenge, challenge_expires_at: outcome.expiresAt }));
    case 'unauthorized':
    case 'invalid':
      return Promise.resolve(refusal(outcome));
    case 'network':
      return noAnswer(outcome.reason);
    case 'unkept':
      return noAnswer();
  }
}

// The steps that give a credential, by operation. Each hands its body to the
// one bridge function that is allowed to carry it.
type Step = (b: ConchDesktopBridge, body: never) => Promise<SignInOutcome>;
const steps: Partial<Record<OperationId, Step>> = {
  login: (b, body: LoginRequestV1) => b.signInWithPassword(body),
  loginTotp: (b, body: TOTPLoginRequestV1) => b.signInWithCode(body),
  redeemInvite: (b, body: RedeemInviteRequestV2) => b.redeemInvite(body),
  redeemInviteGuest: (b, body: RedeemInviteGuestRequestV1) => b.redeemInviteAsGuest(body),
  redeemSignInLink: (b, body: RedeemSignInLinkRequestV1) => b.redeemSignInLink(body),
  setupRedeem: (b, body: RedeemSetupTokenRequestV1) => b.redeemSetupToken(body),
  resetPassword: (b, body: ResetPasswordRequestV1) => b.resetPassword(body),
  redeemRecoveryCode: (b, body: RedeemRecoveryCodeRequestV1) => b.redeemRecoveryCode(body),
  joinGuest: (b, body: JoinGuestRequestV1) => b.joinAsGuest(body),
  joinAccount: (b, body: JoinAccountRequestV1) => b.createAccount(body),
};

// The operations whose answer holds a secret made for someone else (issue
// #1768), by the one bridge function that carries each. The answer is main's
// reply, the server's own validated document with the secret in it, shown and
// copied by the page and kept nowhere (not in a URL, a title or a log).
type Display = (b: ConchDesktopBridge, call: Call, body: never) => Promise<BridgeReply>;
const principalOf = (call: Call): number => {
  const id = call.params?.['id'];
  if (typeof id !== 'number') throw new TypeError(reasons.unsupported);
  return id;
};
const displayed: Partial<Record<OperationId, Display>> = {
  createMemberLink: (b, _call, body: CreateInviteRequestV2) => b.createMemberLink(body),
  createSignInLink: (b, _call, body: CreateDeviceLinkRequestV1) => b.createSignInLink(body),
  totpEnroll: (b) => b.totpEnroll(),
  generateRecoveryCodes: (b) => b.generateRecoveryCodes(),
  createPrincipalSignInLink: (b, call, body: CreateSignInLinkRequestV1) => b.createPrincipalSignInLink({ id: principalOf(call), body }),
  issueRecoveryResetLink: (b, call) => b.issueRecoveryResetLink(principalOf(call)),
  createPrincipalCredential: (b, call, body: CreateCredentialRequestV1) => b.createPrincipalCredential({ id: principalOf(call), body }),
  createHook: (b, _call, body: CreateHookRequest) => b.createHook(body),
};

const replacing: ReadonlySet<OperationId> = new Set<OperationId>(['changePassword', 'setPassword', 'convertGuest', 'reauth']);
const isReplacing = (id: OperationId): id is ReplaceCredentialRequest['operation'] => replacing.has(id);

// withSignal ends a wait when the caller's signal does, as fetch's rejection.
function withSignal<T>(wait: Promise<T>, signal: AbortSignal | undefined): Promise<T> {
  if (signal === undefined) return wait;
  if (signal.aborted) return Promise.reject(new DOMException('aborted', 'AbortError'));
  return new Promise<T>((resolve, reject) => {
    const abort = () => {
      reject(new DOMException('aborted', 'AbortError'));
    };
    signal.addEventListener('abort', abort, { once: true });
    wait.then(resolve, reject).finally(() => {
      signal.removeEventListener('abort', abort);
    });
  });
}

// need is the bridge, once a pasted credential the client just kept is in
// force in main.
async function need(): Promise<ConchDesktopBridge> {
  await kept();
  const b = bridge();
  if (b === undefined) throw new TypeError('the desktop bridge is missing');
  return b;
}

// base64 of a blob's bytes, and back: the bridge carries data, not binary
// objects.
async function toBase64(blob: Blob): Promise<string> {
  const bytes = new Uint8Array(await blob.arrayBuffer());
  let text = '';
  for (let at = 0; at < bytes.length; at += 0x8000) text += String.fromCharCode(...bytes.subarray(at, at + 0x8000));
  return btoa(text);
}

function fromBase64(data: string): Uint8Array<ArrayBuffer> {
  const text = atob(data);
  const bytes = new Uint8Array(text.length);
  for (let i = 0; i < text.length; i++) bytes[i] = text.charCodeAt(i);
  return bytes;
}

// The query value of a call, "filename" for an upload.
function filenameOf(call: Call): string | null {
  const name = new URLSearchParams(call.query ?? '').get('filename');
  return name === null || name === '' ? null : name;
}

// The id of the channel an upload is meant for, when its query gives one.
function channelIdOf(call: Call): number | null {
  const id = new URLSearchParams(call.query ?? '').get('channel_id');
  return id !== null && /^[1-9]\d{0,14}$/.test(id) ? Number(id) : null;
}

export const http: HttpTransport = {
  async get(call, token, signal) {
    const b = await need();
    signal?.throwIfAborted();
    // A credential the person pasted is a candidate main has not seen: it
    // goes to main to be checked and kept there, and what comes back is the
    // account. Every other call is main's session.
    if (call.op === 'whoami' && !isSessionToken(token)) {
      const outcome = await b.signInWithCredential(token);
      holdHandle(outcome.ok ? (outcome.handle ?? null) : null);
      return outcome.ok && outcome.who !== null ? jsonResponse(200, outcome.who) : fromOutcome(call.op, outcome);
    }
    return fromReply(await withSignal(b.request(requestOf(call)), signal));
  },

  async send(call, _token, { body, keepalive, signal }) {
    refusePreview(call);
    const b = await need();
    signal?.throwIfAborted();
    if (call.op === 'logout') {
      const ended = await withSignal(b.signOut(), signal);
      if (ended === 'unsent') return noAnswer();
      return ended === 'ended' ? jsonResponse(204, undefined) : jsonResponse(502, { code: 'unconfirmed', message: 'The server did not confirm.' });
    }
    if (call.op === 'deleteAvatar') {
      const id = call.params?.['id'];
      if (typeof id !== 'number' || b.deleteAvatar === undefined) return unavailable();
      return fromReply(await withSignal(b.deleteAvatar(id), signal));
    }
    // The writes that replace the credential they are sent with go to main's
    // one function for them: it sends the write, keeps the new bearer and
    // answers the account, so the answer's token is the stand-in again.
    if (isReplacing(call.op)) {
      const check = operations[call.op].request;
      if (check === undefined || check(body).length > 0) return noAnswer();
      return withSignal(b.replaceCredential({ operation: call.op, body } as ReplaceCredentialRequest).then((outcome) => fromOutcome(call.op, outcome)), signal);
    }
    // The secrets made for someone else go to their own functions in main.
    const show = displayed[call.op];
    if (show !== undefined) {
      const check = operations[call.op].request;
      if (check !== undefined && check(body).length > 0) return noAnswer();
      return fromReply(await withSignal(show(b, call, body as never), signal));
    }
    // An operation whose answer holds a credential, a ticket or the person's
    // voice grant is main's alone: the client does not get to ask. That is a
    // refusal of the app's, not a network failure.
    if (!operations[call.op].renderer) return unavailable();
    return fromReply(await withSignal(b.request(requestOf(call, body, keepalive)), signal));
  },

  async open(call, body) {
    refusePreview(call);
    const b = await need();
    const step = steps[call.op];
    if (step === undefined) return fromReply(await b.request(requestOf(call, body)));
    const check = operations[call.op].request;
    if (check === undefined || check(body).length > 0) return noAnswer();
    return fromOutcome(call.op, await step(b, body as never));
  },

  async health(call) {
    refusePreview(call);
    return fromReply(await (await need()).request(requestOf(call)));
  },

  async upload(call, _token, mediaType, bytes, signal) {
    refusePreview(call);
    const b = await need();
    if (call.op === 'putAvatar') {
      const id = call.params?.['id'];
      if (typeof id !== 'number' || b.putAvatar === undefined) return unavailable();
      signal.throwIfAborted();
      if (bytes.size > MAX_AVATAR_UPLOAD_BYTES) {
        return jsonResponse(413, { code: 'file_too_large', message: 'The picture is too large' });
      }
      const data = await withSignal(toBase64(bytes), signal);
      return fromReply(await withSignal(b.putAvatar(id, data), signal));
    }
    const channel = call.params?.['channel'];
    const conversation = call.params?.['conversation'];
    const filename = filenameOf(call);
    const channelId = channelIdOf(call);
    const target = call.op === 'uploadFile' && typeof channel === 'string' ? { channel, ...(channelId === null ? {} : { channelId }) }
      : call.op === 'uploadDmFile' && typeof conversation === 'number' ? { conversation }
      : null;
    if (target === null || filename === null) return noAnswer('unsupported');
    signal.throwIfAborted();
    if (bytes.size > DESKTOP_UPLOAD_MAX_BYTES) {
      return jsonResponse(413, {
        code: DESKTOP_UNAVAILABLE,
        message: `The desktop app accepts files up to ${String(DESKTOP_UPLOAD_MAX_BYTES / (1024 * 1024))} MiB.`,
      });
    }
    const data = await withSignal(toBase64(bytes), signal);
    return fromReply(await withSignal(b.uploadFile({ ...target, filename, mediaType, data }), signal));
  },

  async download(call, _token, signal) {
    refusePreview(call);
    const b = await need();
    signal?.throwIfAborted();
    const id = call.params?.['id'];
    if (call.op === 'avatarBytes') {
      const v = new URLSearchParams(call.query).get('v');
      if (typeof id !== 'number' || v === null || b.avatarBytes === undefined) return unavailable();
      const reply = await withSignal(b.avatarBytes(id, v), signal);
      if (reply.kind !== 'bytes') return fromReply(reply);
      const headers = new Headers({ 'Content-Type': AVATAR_MEDIA_TYPE });
      if (reply.etag !== undefined) headers.set('ETag', reply.etag);
      return new Response(fromBase64(reply.data), { headers });
    }
    const conversation = call.params?.['conversation'];
    const file = call.params?.['file'];
    const target = call.op === 'fileBytes' && typeof id === 'number' ? id
      : call.op === 'dmFileBytes' && typeof conversation === 'number' && typeof file === 'number' ? { conversation, file }
      : null;
    if (target === null) return noAnswer('unsupported');
    const reply = await withSignal(b.downloadFile(target), signal);
    if (reply.kind === 'bytes') return new Response(fromBase64(reply.data), { status: 200, headers: { 'Content-Type': 'application/octet-stream' } });
    return fromReply(reply);
  },
};
