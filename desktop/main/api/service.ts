// What the bridge's functions do, in main (linux-desktop.md §4). Input: a
// request the IPC layer has already checked (caller, shape, size, rate).
// Output: the sanitised answer the renderer may see: a server's answer already
// validated, an account, or a refusal kind; never a bearer, a challenge, a
// ticket or a proof.
//
// It owns the sign-in sequence: send the step with no credential, consume the
// token the answer holds, check it with whoami under a new identity, and hand
// back the account. A credential that cannot be checked is revoked (best
// effort) and forgotten.
import type { MainLog } from '../diagnostics.ts';
import type {
  BridgeReply,
  BridgeRequest,
  ServerAddress,
  SignInOutcome,
  SignInRefusal,
  SignOutOutcome,
} from '../../../web/src/platform/desktop/bridge.ts';
import { operations, type OperationId } from '../../../web/src/platform/operations.ts';
import type { WhoAmIResponseV1 } from '../../../web/src/schema/principal.ts';
import { whoAmIResponseV1 } from '../../../web/src/schema/principal.ts';
import { fromServer } from '../../../web/src/schema/validate.ts';
import { Client, type Exchange } from './client.ts';
import { conditional, previewable } from './target.ts';
import type { Capture, Session } from './session.ts';

export const REVOKE_TIMEOUT_MS = 5_000;

// How long a checked, pasted credential waits to be kept: long enough for a
// person to read the operator warning.
export const PASTED_TTL_MS = 10 * 60_000;

export interface ServiceDeps {
  readonly client: Client;
  readonly session: Session;
  readonly now: () => number;
  // One line; never a body, a header or a credential.
  readonly log: MainLog;
  // Told when an answer of an operation was not the document the table
  // promises (issue #946: shown as an incompatibility, not a network error).
  readonly onInvalid?: (op: OperationId) => void;
  readonly onRevokeAll?: (principal: number) => Promise<void>;
}

// The operations that give a credential, by the bridge function that sends
// them.
export type SignInStep =
  | 'login'
  | 'loginTotp'
  | 'redeemInvite'
  | 'redeemInviteGuest'
  | 'redeemSignInLink'
  | 'setupRedeem'
  | 'resetPassword'
  | 'redeemRecoveryCode'
  | 'joinGuest'
  | 'joinAccount';

// The writes that replace the credential they are sent with, by the bridge
// function that carries them (replaceCredential). reauth gives no credential,
// but carries a password and a code with the one in force, so it goes the same
// way.
export type ReplaceStep = 'changePassword' | 'setPassword' | 'convertGuest' | 'reauth';

// The operations whose answer holds a secret made for someone or something
// else (an invite's link, a sign-in link, an authenticator's seed, a script's
// credential, a hook's secret), by the bridge function that sends each (issue
// #1768). The person has to read or copy it, so unlike a bearer it goes back
// to the page once, in that call's result (Service.display).
export type DisplayStep = 'createMemberLink' | 'createSignInLink' | 'totpEnroll' | 'createPrincipalSignInLink' | 'createPrincipalCredential' | 'createHook' | 'issueRecoveryResetLink' | 'generateRecoveryCodes';

// Operations the renderer may invoke that still have their own bridge
// function, so the generic request refuses them.
const DEDICATED: ReadonlySet<OperationId> = new Set<OperationId>(['logout']);

// Operations whose answer is a stream of bytes or whose request is one: the
// bridge's generic request carries JSON only. (Attachments have their own
// functions, main/files.ts.)
const NOT_JSON: ReadonlySet<OperationId> = new Set<OperationId>(['uploadFile', 'fileBytes', 'uploadDmFile', 'dmFileBytes']);

export function invocable(id: OperationId): boolean {
  const op = operations[id];
  return op.renderer && op.socket !== true && !DEDICATED.has(id);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

// strip removes every credential field of the operation from an answer, and
// a field called token whatever the table says.
function strip(step: SignInStep | ReplaceStep, body: unknown): Record<string, unknown> {
  if (!isRecord(body)) return {};
  const removed = new Set<string>(['token', ...(operations[step].credentials ?? [])]);
  return Object.fromEntries(Object.entries(body).filter(([key]) => !removed.has(key)));
}

function refusalOf(exchange: Extract<Exchange, { kind: 'answer' }>): SignInRefusal {
  const doc = isRecord(exchange.body) ? exchange.body : {};
  const code = typeof doc['code'] === 'string' ? doc['code'] : undefined;
  const message = typeof doc['message'] === 'string' ? doc['message'] : undefined;
  return {
    status: exchange.status,
    ...(code === undefined ? {} : { code }),
    ...(message === undefined ? {} : { message }),
    ...(exchange.retryAfter === undefined ? {} : { retryAfter: exchange.retryAfter }),
    ...(exchange.requestId === undefined ? {} : { requestId: exchange.requestId }),
  };
}

function failed(exchange: Exchange): SignInOutcome {
  switch (exchange.kind) {
    case 'none':
      return exchange.reason === undefined ? { ok: false, kind: 'network' } : { ok: false, kind: 'network', reason: exchange.reason };
    case 'unauthorized':
      return { ok: false, kind: 'unauthorized', status: 401 };
    case 'answer':
      return { ok: false, kind: exchange.status === 401 ? 'unauthorized' : 'invalid', ...refusalOf(exchange) };
  }
}

// refused says the server answered 401 for the credential: it is already
// ended there, and revoking it again would only be refused too.
const refused = (outcome: SignInOutcome): boolean => !outcome.ok && outcome.kind === 'unauthorized';

// replyOf is what the renderer is told of an exchange: the server's answer
// already validated, or the reason there was none. Bytes never go this way.
export function replyOf(exchange: Exchange): BridgeReply {
  switch (exchange.kind) {
    case 'none':
      return exchange.reason === undefined ? { kind: 'none' } : { kind: 'none', reason: exchange.reason };
    case 'unauthorized':
      return { kind: 'unauthorized' };
    case 'answer':
      return {
        kind: 'reply',
        status: exchange.status,
        ...(exchange.body === undefined ? {} : { body: exchange.body }),
        ...(exchange.retryAfter === undefined ? {} : { retryAfter: exchange.retryAfter }),
        ...(exchange.requestId === undefined ? {} : { requestId: exchange.requestId }),
        ...(exchange.etag === undefined ? {} : { etag: exchange.etag }),
      };
  }
}

// How many ended identities Service remembers having revoked itself.
const MAX_ENDED = 8;

export class Service {
  readonly #deps: ServiceDeps;
  // The generations of the identities this service ended and revoked itself
  // (a sign-out, or a sign-in that replaced the credential), most recent last
  // and bounded: a sign-in whose check was cut short by one of them does not
  // revoke its credential a second time. Generations only, never a token.
  #ended: number[] = [];

  constructor(deps: ServiceDeps) {
    this.#deps = deps;
  }

  serverAddress(): ServerAddress {
    return { origin: this.#deps.session.origin };
  }

  async request(request: BridgeRequest): Promise<BridgeReply> {
    const id = request.operation;
    // The IPC layer has refused these already; a second check costs nothing.
    if (!invocable(id)) return { kind: 'none', reason: 'unsupported' };
    if (NOT_JSON.has(id)) return { kind: 'none', reason: 'unsupported' };
    if (request.previewAs !== undefined && !previewable(id)) return { kind: 'none', reason: 'unsupported' };
    if (request.ifMatch !== undefined && !conditional(id)) return { kind: 'none', reason: 'unsupported' };
    const capture = this.#deps.session.capture();
    const exchange = await this.#deps.client.send({
      op: id,
      capture,
      ...(request.params === undefined ? {} : { params: request.params }),
      ...(request.query === undefined ? {} : { query: request.query }),
      ...(request.body === undefined ? {} : { body: request.body }),
      ...(request.previewAs === undefined ? {} : { previewAs: request.previewAs }),
      ...(request.ifMatch === undefined ? {} : { ifMatch: request.ifMatch }),
    });
    const principal = request.params?.['principal'];
    if (id === 'revokeAll' && typeof principal === 'number' && exchange.kind === 'answer' && exchange.ok && this.#deps.session.current(capture)) {
      await this.#deps.onRevokeAll?.(principal);
    }
    if (exchange.kind === 'none') {
      this.#note(id, exchange.reason);
      // An answer of a required family that is not the document this app was
      // built for is an incompatibility, not a network error (issue #946).
      if (exchange.reason === 'invalid') this.#deps.onInvalid?.(id);
    }
    return replyOf(exchange);
  }

  // One of the operations whose answer holds a secret for someone else
  // (DisplayStep). Main makes the request with its bearer, exactly as the page
  // would, and the answer goes back to the page once, for display and copy
  // only. The request is already validated against the operation's request
  // validator. The answer lives in this call's locals alone: it is not logged
  // (a line names the operation and a reason, never a body), not stored and not
  // kept after it returns. The generic request still refuses them all
  // (invocable is unchanged): this is one function per operation, never a
  // pass-through, and it takes no URL, header or method.
  async display(step: DisplayStep, params: Readonly<Record<string, number>> | undefined, body: unknown): Promise<BridgeReply> {
    const exchange = await this.#deps.client.send({
      op: step,
      ...(params === undefined ? {} : { params }),
      ...(body === undefined ? {} : { body }),
    });
    if (exchange.kind === 'none') {
      this.#note(step, exchange.reason);
      if (exchange.reason === 'invalid') this.#deps.onInvalid?.(step);
    }
    return replyOf(exchange);
  }

  #note(id: OperationId, reason: string | undefined): void {
    if (reason === 'certificate' || reason === 'redirect' || reason === 'oversize' || reason === 'invalid') {
      this.#deps.log(`conch-desktop: ${id} had no answer: ${reason}`);
    }
  }

  // whoami with the credential now in force, or with a candidate that is not
  // yet kept.
  async #whoami(candidate?: string): Promise<{ readonly who: WhoAmIResponseV1 } | { readonly outcome: SignInOutcome }> {
    const exchange = await this.#deps.client.send({ op: 'whoami', ...(candidate === undefined ? {} : { token: candidate }) });
    if (exchange.kind === 'answer' && exchange.ok && fromServer(whoAmIResponseV1)(exchange.body).length === 0) {
      return { who: exchange.body as WhoAmIResponseV1 };
    }
    if (exchange.kind === 'none' && exchange.reason === 'invalid') this.#deps.onInvalid?.('whoami');
    return { outcome: failed(exchange) };
  }

  async restore(): Promise<SignInOutcome> {
    if (!this.#deps.session.signedIn) return { ok: false, kind: 'unauthorized', status: 401 };
    const checked = await this.#whoami();
    return 'who' in checked ? { ok: true, who: checked.who, answer: {} } : checked.outcome;
  }

  // A pasted credential: checked with whoami, then set aside in main, not in
  // force. It is put in force only by keepCredential, which the page calls
  // when it keeps the credential: at once for a member's, and for an
  // operator's only once the person has passed the operator warning. One the
  // person declines is never in force, so a reload does not find it.
  async signInWithCredential(credential: string): Promise<SignInOutcome> {
    const { session } = this.#deps;
    const capture = session.capture();
    const exchange = await this.#deps.client.send({ op: 'whoami', token: credential, capture });
    if (exchange.kind === 'none' && exchange.reason === 'invalid') this.#deps.onInvalid?.('whoami');
    if (exchange.kind !== 'answer' || !exchange.ok || fromServer(whoAmIResponseV1)(exchange.body).length > 0) return failed(exchange);
    if (!session.current(capture)) return { ok: false, kind: 'network', reason: 'stale' };
    const handle = session.holdPasted(credential, this.#deps.now() + PASTED_TTL_MS);
    return { ok: true, who: exchange.body as WhoAmIResponseV1, answer: {}, handle };
  }

  // keepCredential puts in force the credential signInWithCredential set
  // aside, named by the one-time handle it returned: the page never passes the
  // credential itself again. A handle that is not the one issued, was used,
  // has lapsed or belongs to an earlier identity is refused; nothing changes.
  keepCredential(handle: string): boolean {
    const { session } = this.#deps;
    const credential = session.takePasted(handle, this.#deps.now());
    if (credential === null) return false;
    this.#adopt(credential);
    return true;
  }

  // adopt puts token in force. A credential it replaces is revoked (best
  // effort), not left valid at the server and held nowhere.
  #adopt(token: string): void {
    const { session } = this.#deps;
    const before = session.capture();
    session.adopt(token);
    if (before.token !== null && before.token !== token) {
      this.#endedBy(before.generation);
      void this.#revoke(before.origin, before.token);
    }
  }

  #endedBy(generation: number): void {
    this.#ended = [...this.#ended, generation].slice(-MAX_ENDED);
  }

  // The steps that give a credential. request is already validated against the
  // operation's request validator.
  async signIn(step: SignInStep, request: Readonly<Record<string, unknown>>): Promise<SignInOutcome> {
    const { session, client } = this.#deps;
    const capture = session.capture();
    // The challenge of a code's step is a handle here; the server's own never
    // reached the renderer.
    let body: Readonly<Record<string, unknown>> = request;
    let handle: string | null = null;
    if (step === 'loginTotp') {
      handle = typeof request['challenge'] === 'string' ? request['challenge'] : null;
      const real = handle === null ? null : session.challenge(handle, this.#deps.now());
      if (real === null) return { ok: false, kind: 'invalid', status: 400, code: 'challenge_expired' };
      body = { ...request, challenge: real };
    }

    const exchange = await client.send({ op: step, body, capture });
    if (exchange.kind !== 'answer') return failed(exchange);
    if (!exchange.ok) {
      // The challenge stays for the next try while the server lets it.
      const keep = exchange.status === 400 || exchange.status === 401 || exchange.status === 429;
      if (handle !== null && !keep) session.dropChallenge(handle);
      return failed(exchange);
    }
    if (handle !== null) session.dropChallenge(handle);
    const answer = exchange.body;
    if (!isRecord(answer)) return { ok: false, kind: 'invalid', status: exchange.status };

    if (step === 'login' && answer['next'] === 'totp') {
      const until = typeof answer['challenge_expires_at'] === 'string' ? Date.parse(answer['challenge_expires_at']) : Number.NaN;
      if (typeof answer['challenge'] !== 'string' || Number.isNaN(until)) return { ok: false, kind: 'invalid', status: exchange.status };
      if (!session.current(capture)) return { ok: false, kind: 'network', reason: 'stale' };
      return {
        ok: false,
        kind: 'challenge',
        challenge: session.keepChallenge(answer['challenge'], until),
        expiresAt: answer['challenge_expires_at'] as string,
      };
    }

    // A reset signs nobody in, whatever the answer holds.
    if (step === 'resetPassword' || step === 'redeemRecoveryCode') return { ok: true, who: null, answer: strip(step, answer) };

    const token = answer['token'];
    if (typeof token !== 'string' || token === '') return { ok: false, kind: 'invalid', status: exchange.status };
    if (!session.current(capture)) {
      await this.#revoke(capture.origin, token);
      return { ok: false, kind: 'network', reason: 'stale' };
    }
    this.#adopt(token);
    // This sign-in's identity: a rotation keeps it, any other change ends it.
    const adopted = session.capture();
    const checked = await this.#whoami();
    if ('outcome' in checked) {
      // The credential works or it does not; either way it is not kept.
      await this.#dropFailed(adopted, checked.outcome, capture.origin, token);
      return checked.outcome;
    }
    // whoami answered, but the identity it answered for ended before this
    // ran (a profile switch, issue #3109): the account is no window's now,
    // and binding it would bind it to whichever window is in force. Nothing
    // holds the credential, so it is dropped as a failed check's is.
    if (!session.current(adopted)) return this.#dropStale(adopted, capture.origin, token);
    return { ok: true, who: checked.who, answer: strip(step, answer) };
  }

  // dropStale ends the credential of a sign-in or a replacement whose identity
  // ended after its whoami answered (issue #3109), as dropFailed ends one
  // whose check was cut short: revoked once, unless something that revokes
  // ended it, and the page is told the answer is stale.
  async #dropStale(identity: Capture, origin: string | null, token: string): Promise<SignInOutcome> {
    const stale: SignInOutcome = { ok: false, kind: 'network', reason: 'stale' };
    await this.#dropFailed(identity, stale, origin, token);
    return stale;
  }

  // The writes that replace the credential in force: a password change or
  // first password (the session is rotated), a guest's conversion (the guest
  // credential is revoked and the member's given) and a re-authentication (no
  // credential; a proof). The request is already validated against the
  // operation's request validator, and is sent and forgotten: nothing here
  // keeps a password or logs one.
  //
  // The token the answer holds never leaves main. It is put in the place of
  // the one the write was sent with (Session.rotate: the same identity, so a
  // request in flight is not aborted), and the answer goes back without it.
  async replaceCredential(step: ReplaceStep, request: Readonly<Record<string, unknown>>): Promise<SignInOutcome> {
    const { session, client } = this.#deps;
    const capture = session.capture();
    if (capture.token === null) return { ok: false, kind: 'unauthorized', status: 401 };
    const exchange = await client.send({ op: step, body: request, capture });
    if (exchange.kind !== 'answer') return failed(exchange);
    if (!exchange.ok) return failed(exchange);
    const answer = exchange.body;
    if (!isRecord(answer)) return { ok: false, kind: 'invalid', status: exchange.status };
    const token = answer['token'];
    if (token === undefined && step !== 'convertGuest') return { ok: true, who: null, answer: strip(step, answer) };
    if (typeof token !== 'string' || token === '') return { ok: false, kind: 'invalid', status: exchange.status };
    // The identity that asked has ended, or its credential was replaced
    // meanwhile: the new credential has nobody here to hold it.
    if (!session.current(capture) || !session.rotate(capture.token, token)) {
      await this.#revoke(capture.origin, token);
      return { ok: false, kind: 'network', reason: 'stale' };
    }
    // The rotated identity: a sign-in adopted while whoami runs is another
    // one, and is not forgotten for this write's failure.
    const rotated = session.capture();
    const checked = await this.#whoami();
    if ('outcome' in checked) {
      await this.#dropFailed(rotated, checked.outcome, capture.origin, token);
      return checked.outcome;
    }
    if (!session.current(rotated)) return this.#dropStale(rotated, capture.origin, token);
    return { ok: true, who: checked.who, answer: strip(step, answer) };
  }

  // dropFailed ends a credential that a sign-in or a replacement was given
  // and whose whoami check failed: it is not kept, whether it works or not.
  // identity is the one the credential was put in force as.
  //
  // While that identity is still in force (or only rotated), the credential
  // in force is forgotten and revoked. If the identity ended while whoami ran,
  // by something that does not revoke (a profile switch aborts the window's
  // requests and forgets the credential, issue #2736), nothing holds token
  // now, so it is revoked here rather than left live at the server. Not after
  // a 401 (the server already refused it), not when a sign-out, a later
  // sign-in or another failed check here ended it (they revoked it), and
  // never a credential the session holds.
  async #dropFailed(identity: Capture, outcome: SignInOutcome, origin: string | null, token: string): Promise<void> {
    const { session } = this.#deps;
    if (session.current(identity)) {
      const generation = session.generation;
      const dropped = session.forget();
      if (dropped === null) return;
      this.#endedBy(generation);
      await this.#revoke(origin, dropped);
      return;
    }
    if (refused(outcome) || session.capture().token === token || this.#ended.includes(identity.generation)) return;
    await this.#revoke(origin, token);
  }

  // Ends the sign-in: forgets the credential at once, aborting whatever was in
  // flight, then tells the server if it can.
  async signOut(): Promise<SignOutOutcome> {
    const { session } = this.#deps;
    const origin = session.origin;
    const generation = session.generation;
    const token = session.forget();
    if (token === null || origin === null) return 'ended';
    this.#endedBy(generation);
    return this.#revoke(origin, token);
  }

  async #revoke(origin: string | null, token: string): Promise<SignOutOutcome> {
    if (origin === null) return 'unsent';
    const exchange = await this.#deps.client.send({
      op: 'logout',
      token,
      detached: true,
      capture: { generation: this.#deps.session.generation, origin, token, signal: AbortSignal.timeout(REVOKE_TIMEOUT_MS) },
    });
    if (exchange.kind === 'none') return 'unsent';
    // 401: the credential was no longer valid anyway.
    if (exchange.kind === 'answer' && (exchange.ok || exchange.status === 401)) return 'ended';
    return 'unconfirmed';
  }
}
