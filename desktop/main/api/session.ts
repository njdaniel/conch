// The one signed-in identity of this window, in main's memory and nowhere else
// (issue #942: session-only; the vault of #944 is wired by #945). Input: a
// server origin and, after a sign-in, a bearer credential. Output: a capture
// of the identity for each request, and a verdict, when the answer comes back,
// on whether it is still the identity that asked.
//
// The generation counts identities: it increases whenever the server address
// changes, a credential is adopted, or the credential is forgotten, and each
// increase aborts every request still in flight. A response for an older
// generation is dropped in main (linux-desktop.md §4: "every async completion
// carries a generation check").
//
// The token is a private field and has no getter that returns it other than
// capture(), which only the request executor calls, and voiceCredential(), which
// only the native voice service's Join and Retry call.
import { createHash, randomBytes, timingSafeEqual } from 'node:crypto';

export interface Capture {
  readonly generation: number;
  readonly origin: string | null;
  readonly token: string | null;
  readonly signal: AbortSignal;
}

// A pending operator sign-in: the challenge a right password earned, which the
// renderer sees only as a handle.
interface PendingChallenge {
  readonly challenge: string;
  readonly expiresAt: number;
}

const MAX_PENDING = 4;
const MAX_RETIRED = 8;
const digest = (token: string): string => createHash('sha256').update(token).digest('hex');

// A pasted credential that whoami accepted but that is not yet in force: it is
// put in force only when the page keeps it (keepCredential), which an operator's
// waits for until the person has passed the operator warning. Declined, or never
// kept, it does nothing and lapses.
interface Pasted {
  readonly handle: string;
  readonly token: string;
  readonly generation: number;
  readonly expiresAt: number;
}

export class Session {
  #generation = 0;
  #origin: string | null = null;
  #token: string | null = null;
  #controller = new AbortController();
  readonly #challenges = new Map<string, PendingChallenge>();
  #pasted: Pasted | null = null;
  // The one rotation of the current identity: the credential a write replaced
  // and the one now in force. A request sent just before the write may be
  // answered 401 for it; successor() says so. Cleared with every change of
  // identity, so it never outlives the generation and origin it was made in.
  #rotation: { readonly old: string; readonly next: string } | null = null;
  // SHA-256 digests of every credential this identity has had replaced by
  // rotate, oldest first and bounded (digests, so a heap snapshot holds no
  // extra bearer strings), so a 401 for one of them is told from a revocation of the
  // current one (superseded()). Only ever compared with, never sent. Cleared
  // with every change of identity, like #rotation.
  #retired: string[] = [];

  get generation(): number {
    return this.#generation;
  }

  get origin(): string | null {
    return this.#origin;
  }

  get signedIn(): boolean {
    return this.#token !== null;
  }

  // bump ends the current identity: in-flight requests are aborted and the
  // challenges and the pasted credential of the old one are forgotten.
  #bump(): void {
    this.#generation++;
    this.#controller.abort();
    this.#controller = new AbortController();
    this.#challenges.clear();
    this.#pasted = null;
    this.#rotation = null;
    this.#retired = [];
  }

  // setOrigin selects the server. Changing it is a change of identity; setting
  // the same one again is not.
  setOrigin(origin: string): void {
    if (origin === this.#origin) return;
    this.#bump();
    this.#origin = origin;
    this.#token = null;
  }

  // adopt keeps the credential a sign-in gave, as a new identity.
  adopt(token: string): void {
    this.#bump();
    this.#token = token;
  }

  // rotate puts next in the place of the credential a write has just replaced
  // at the server (a password change gives the same session a new token). It is
  // the same identity: the generation does not move and nothing in flight is
  // aborted, which is why it is not adopt. It does nothing, and says so, unless
  // old is the credential in force now, so a sign-out, an account switch or
  // another rotation in between is never undone by a late answer.
  rotate(old: string, next: string): boolean {
    if (this.#token === null || old !== this.#token) return false;
    this.#token = next;
    this.#rotation = { old, next };
    this.#retired = [...this.#retired, digest(old)].slice(-MAX_RETIRED);
    return true;
  }

  // successor is the credential now in force, when token is the one rotate
  // just replaced and capture is still this identity; else null. It is how a
  // request that was sent with the replaced credential, and refused for that,
  // is told from a credential that was really revoked.
  successor(capture: Capture, token: string): string | null {
    const rotation = this.#rotation;
    if (rotation === null || !this.current(capture) || token !== rotation.old || this.#token !== rotation.next) return null;
    return rotation.next;
  }

  // superseded says whether token is a credential this identity once had and
  // rotate has since replaced, while capture is still this identity and token
  // is not the one in force. A 401 for it is the request's own staleness, not
  // a revocation of the credential in force: the caller answers stale and does
  // not sign out. It never yields a token to send.
  superseded(capture: Capture, token: string): boolean {
    return this.current(capture) && this.#token !== null && token !== this.#token && this.#retired.includes(digest(token));
  }

  // forget drops the credential and ends everything in flight. It returns the
  // credential it dropped, for the one revocation sign-out sends.
  forget(): string | null {
    const token = this.#token;
    this.#bump();
    this.#token = null;
    return token;
  }

  // holdPasted sets a checked, pasted credential aside, not in force, and
  // returns the one-time handle the renderer gets in its place: after this the
  // page never passes the credential to main again. The handle is bound to the
  // identity in force now. A later paste replaces it.
  holdPasted(token: string, expiresAt: number): string {
    const handle = `paste-${randomBytes(16).toString('hex')}`;
    this.#pasted = { handle, token, generation: this.#generation, expiresAt };
    return handle;
  }

  // takePasted is the credential set aside under handle, when the handle is the
  // one issued, still within its time and for the identity still in force. It
  // consumes the handle whenever it matches, so a handle is used once. The
  // caller adopts the credential.
  takePasted(handle: string, now: number): string | null {
    const pasted = this.#pasted;
    if (pasted === null) return null;
    const a = Buffer.from(pasted.handle);
    const b = Buffer.from(handle);
    if (a.length !== b.length || !timingSafeEqual(a, b)) return null;
    this.#pasted = null;
    return now < pasted.expiresAt && pasted.generation === this.#generation ? pasted.token : null;
  }

  capture(): Capture {
    return { generation: this.#generation, origin: this.#origin, token: this.#token, signal: this.#controller.signal };
  }

  // voiceCredential is the second reader of the token, beside capture(): for
  // the native voice service's start (issue #1373), at Join time only. The
  // helper asks conchd for the person's own voice session with it
  // (CONCH_TOKEN in the helper's environment, never argv); the caller passes
  // it on at once and keeps no copy. The generation is the identity the credential belongs to: the caller
  // fences on it. Null when signed out or no server is set.
  voiceCredential(): { readonly origin: string; readonly token: string; readonly generation: number } | null {
    return this.#origin === null || this.#token === null ? null : { origin: this.#origin, token: this.#token, generation: this.#generation };
  }

  // current says whether a capture is still the identity in force.
  current(capture: Capture): boolean {
    return capture.generation === this.#generation;
  }

  // keepChallenge holds a challenge and returns the handle the renderer
  // gets in its place.
  keepChallenge(challenge: string, expiresAt: number): string {
    while (this.#challenges.size >= MAX_PENDING) {
      const oldest = this.#challenges.keys().next();
      if (oldest.done === true) break;
      this.#challenges.delete(oldest.value);
    }
    const handle = `challenge-${randomBytes(16).toString('hex')}`;
    this.#challenges.set(handle, { challenge, expiresAt });
    return handle;
  }

  // challenge is the real challenge for a handle, while it lasts.
  challenge(handle: string, now: number): string | null {
    const pending = this.#challenges.get(handle);
    if (pending === undefined) return null;
    if (now >= pending.expiresAt) {
      this.#challenges.delete(handle);
      return null;
    }
    return pending.challenge;
  }

  dropChallenge(handle: string): void {
    this.#challenges.delete(handle);
  }
}
