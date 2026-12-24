// The server rail's badges for servers that are not in force (issue #2727,
// epic #2723 decision 3). Input: the profiles the profiles service says may
// be polled (member sign-ins only: kept or held, never an operator's, a
// guest's or one for the window only, each checked with its server before its
// first poll), the app's state (the setting, the window's visibility, lock and
// sleep) and a clock. Output: per profile, whether anything is unread and how
// many approvals wait for the person's decision, or that the server could not
// be reached. Nothing else of a server's documents is kept: channel names,
// message text and approval text are reduced away here, in main, and never
// reach any renderer (the page in force is another server's).
//
// It owns: the schedule (every 60 s while a Conch window is visible, every
// 5 min while hidden or in the tray, each ±20%; at most 2 profiles in flight;
// an unreachable server backs off to 5 min), the pause on suspend and on a
// locked screen with one immediate poll on resume or unlock, and the
// per-profile state. It never holds a credential: the profiles service reads
// it for each poll, hands it to readCounts and forgets it.
//
// The requests (countsReader) are three reads of the public API, to the
// profile's own origin only, each bounded at 10 s and by the client's byte
// cap: GET /v1/read-state, GET /v1/dms and GET /v1/approvals.
//
// It also says what is new (issue #3037, badgeEdge): a poll whose answer
// went from nothing unread to unread, or whose count of decisions rose, since
// the profile's last answer. The first answer after the profile became a
// target only sets the baseline, so neither app start nor leaving a server
// notifies about what was already there. That edge, never the documents, is
// what the desktop notification of another server is made from.
import type { ListApprovalsResponseV1 } from '../../../web/src/schema/approval.ts';
import type { ListDMConversationsResponseV1 } from '../../../web/src/schema/generated.ts';
import type { ListReadStateResponseV1 } from '../../../web/src/schema/readstate.ts';
import { Client, type Exchange } from '../api/client.ts';
import { Session } from '../api/session.ts';

export const VISIBLE_EVERY_MS = 60_000;
export const HIDDEN_EVERY_MS = 300_000;
// The most an unreachable server's polls back off to, before jitter.
export const BACKOFF_MAX_MS = 300_000;
export const JITTER = 0.2;
export const MAX_IN_FLIGHT = 2;
export const REQUEST_BOUND_MS = 10_000;
// How often a paused poller looks again at whether the screen is still
// locked or the machine asleep (no request is made for it).
export const PAUSE_CHECK_MS = 5_000;

// What the renderer may know of an inactive server: exactly these two keys.
export interface BadgeCounts {
  readonly unread: boolean;
  readonly decisions: number;
}

// What the three reads came to, before the profiles service judges it.
// unauthorized: the server refused the credential (401), so the sign-in has
// ended. unreachable: no usable answer (no answer in time, a certificate,
// a redirect, a document this app does not understand, a 5xx).
export type CountsAnswer = { readonly kind: 'counts'; readonly counts: BadgeCounts } | { readonly kind: 'unauthorized' } | { readonly kind: 'unreachable' };

// What one poll of a profile came to, as the profiles service reports it.
// ended: the server ended the sign-in (it was purged; the rail says Signed
// out). ineligible: the profile may not be polled (no member sign-in, the
// compatibility gate or whoami refused it, or it became the one in force).
export type BadgePoll = { readonly kind: 'counts'; readonly counts: BadgeCounts } | { readonly kind: 'ended' } | { readonly kind: 'unreachable' } | { readonly kind: 'ineligible' };

// What the profiles service shows for one profile: its counts, if a poll has
// answered since the server was last unreachable, and whether it is.
export interface BadgeView {
  readonly counts: BadgeCounts | null;
  readonly unreachable: boolean;
}

// What a poll found new since the profile's last answer (issue #3037):
// unread, the answer went from nothing unread to unread; decisions, the count
// it rose to (0 when it did not rise).
export interface BadgeEdge {
  readonly unread: boolean;
  readonly decisions: number;
}

// badgeEdge compares one answer with the last one. Null: nothing new, or no
// answer before this one (the baseline). An unreachable poll in between is
// not an answer: the last answer stands, so a blip does not notify again.
export function badgeEdge(before: BadgeCounts | null, after: BadgeCounts): BadgeEdge | null {
  if (before === null) return null;
  const unread = after.unread && !before.unread;
  const decisions = after.decisions > before.decisions ? after.decisions : 0;
  return unread || decisions > 0 ? { unread, decisions } : null;
}

// reduceCounts is the whole of what crosses from a server's documents:
// unread when any channel or DM says unread > 0; decisions are the open
// approvals the person may decide, by the web client's rule (#2689,
// waitingForDecision in web/src/useOpenApprovals.ts): the list less those in
// read_only and those the person requested.
export function reduceCounts(readState: ListReadStateResponseV1, dms: ListDMConversationsResponseV1, approvals: ListApprovalsResponseV1, viewer: number): BadgeCounts {
  const unread = readState.read_state.some((r) => r.unread > 0) || dms.conversations.some((c) => c.unread > 0);
  const readOnly = new Set(approvals.read_only ?? []);
  const decisions = approvals.approvals.filter((a) => !readOnly.has(a.id) && a.requester_id !== viewer).length;
  return { unread, decisions };
}

function answered(exchange: Exchange): exchange is Extract<Exchange, { kind: 'answer' }> & { readonly body: unknown } {
  return exchange.kind === 'answer' && exchange.ok && exchange.body !== undefined;
}

// countsReader asks one server for the three documents, with a credential
// the profiles service hands it for this call only, in a session of its own
// that is forgotten after (as verifier and revoker do). Each request goes to
// that origin and nowhere else, through main's one client (no redirect, TLS
// never relaxed, the answer validated and read up to the byte cap), bounded
// at REQUEST_BOUND_MS. It never raises and never logs the credential. An
// aborted signal (the poll is no longer wanted) sends nothing, aborts the
// reads out, and answers unreachable whatever came back, never unauthorized.
export function countsReader(options: { readonly fetch?: typeof globalThis.fetch; readonly timeoutMs?: number } = {}): (origin: string, token: string, viewer: number, signal?: AbortSignal) => Promise<CountsAnswer> {
  return async (origin, token, viewer, signal) => {
    // Asked again after each await: the signal may be aborted meanwhile.
    const unwanted = (): boolean => signal?.aborted === true;
    if (unwanted()) return { kind: 'unreachable' };
    const session = new Session();
    session.setOrigin(origin);
    session.adopt(token);
    const client = new Client({ fetch: options.fetch ?? globalThis.fetch, session, timeoutMs: options.timeoutMs ?? REQUEST_BOUND_MS });
    const bounded = signal === undefined ? {} : { signal };
    try {
      const [readState, dms, approvals] = await Promise.all([
        client.send({ op: 'listReadState', ...bounded }),
        client.send({ op: 'listDms', ...bounded }),
        client.send({ op: 'listApprovals', ...bounded }),
      ]);
      if (unwanted()) return { kind: 'unreachable' };
      // A 401 on any of them ends the sign-in (the client forgets the
      // session at the first, so the others may answer stale).
      if ([readState, dms, approvals].some((e) => e.kind === 'unauthorized')) return { kind: 'unauthorized' };
      if (!answered(readState) || !answered(dms)) return { kind: 'unreachable' };
      // The approvals list is for people with a member's or an operator's
      // role; a refusal of it leaves nothing to decide, and is not silence.
      let list: ListApprovalsResponseV1 = { approvals: [] };
      if (answered(approvals)) list = approvals.body as ListApprovalsResponseV1;
      else if (approvals.kind !== 'answer' || approvals.status >= 500 || approvals.status === 429) return { kind: 'unreachable' };
      // Each body was validated by the client as the operation's response.
      return { kind: 'counts', counts: reduceCounts(readState.body as ListReadStateResponseV1, dms.body as ListDMConversationsResponseV1, list, viewer) };
    } catch {
      return { kind: 'unreachable' };
    } finally {
      session.forget();
    }
  };
}

export interface BadgePollerDeps {
  // The inactive profiles that may be polled now (ProfilesService.badgeTargets).
  readonly targets: () => readonly string[];
  // One poll (ProfilesService.badgePoll): the gate, the reads and the 401
  // rule. The signal is aborted when the poll is no longer wanted (the
  // setting off, a switch to the profile, a stop): it then asks nothing more.
  readonly poll: (id: string, signal: AbortSignal) => Promise<BadgePoll>;
  // The setting "Check my other servers for new messages".
  readonly enabled: () => boolean;
  // Whether a Conch window is visible (not hidden, in the tray or minimised).
  readonly visible: () => boolean;
  // Whether the lifecycle rules say the screen is locked or the machine
  // asleep (lifecycle.ts), for the signals that do not reach this module.
  readonly paused?: () => boolean;
  // Told when a profile's badge changes (nothing needs it but tests: the
  // rail asks for the view).
  readonly changed?: () => void;
  // Told when a poll finds something new since the profile's last answer
  // (issue #3037): the desktop notification of another server.
  readonly arrived?: (id: string, edge: BadgeEdge) => void;
  // Told when a profile stops being polled and its state is forgotten (the
  // one in force, signed out, ended, removed, the setting off, a stop): a
  // notification about it is closed.
  readonly forgotten?: (id: string) => void;
  readonly now: () => number;
  readonly random: () => number;
  // A timer; the returned function cancels it.
  readonly after: (fn: () => void, ms: number) => () => void;
  readonly visibleEveryMs?: number;
  readonly hiddenEveryMs?: number;
  readonly backoffMaxMs?: number;
  readonly maxInFlight?: number;
  readonly pauseCheckMs?: number;
}

interface Entry {
  due: number;
  failures: number;
  counts: BadgeCounts | null;
  unreachable: boolean;
  // The last answer, kept across an unreachable poll, for badgeEdge.
  seen: BadgeCounts | null;
}

export class BadgePoller {
  readonly #deps: BadgePollerDeps;
  readonly #entries = new Map<string, Entry>();
  // The entries with a poll out, each with the controller that aborts it. A
  // poll dropped meanwhile (a switch to it, the setting off, a stop, the
  // profile no longer a target) is aborted and moved to draining: it applies
  // nothing when it lands, and still counts against the cap until it has, so
  // that turning the setting off and on cannot put more than the cap out.
  readonly #flying = new Map<Entry, AbortController>();
  readonly #draining = new Set<Entry>();
  #cancel: (() => void) | null = null;
  #started = false;
  // The first scan polls at once; a profile that becomes pollable later
  // (one just left) waits one interval.
  #first = true;
  #suspended = false;
  #locked = false;
  #wasPaused = false;

  constructor(deps: BadgePollerDeps) {
    this.#deps = deps;
  }

  start(): void {
    if (this.#started) return;
    this.#started = true;
    this.#arm(0);
  }

  // stop ends every timer and forgets every badge (the app is quitting).
  stop(): void {
    this.#started = false;
    this.#disarm();
    this.#clear();
  }

  // The badge of one profile, or null (none known, or it is the one in force).
  view(id: string): BadgeView | null {
    const entry = this.#entries.get(id);
    if (entry === undefined || (entry.counts === null && !entry.unreachable)) return null;
    return { counts: entry.counts, unreachable: entry.unreachable };
  }

  // settingsChanged: the setting may have changed. Off stops every poll at
  // once and clears every badge; on starts again with one poll.
  settingsChanged(): void {
    if (!this.#started) return;
    if (!this.#deps.enabled()) {
      this.#disarm();
      this.#clear();
      return;
    }
    this.#first = true;
    this.#arm(0);
  }

  // activated: a profile became the one in force (or none did). Its badge
  // goes at once, and a poll of it still out applies nothing; its live client
  // takes over.
  activated(id: string | null): void {
    if (id === null) return;
    const entry = this.#entries.get(id);
    if (entry === undefined) return;
    this.#entries.delete(id);
    this.#drop(entry);
    this.#deps.forgotten?.(id);
    this.#deps.changed?.();
  }

  // visibilityChanged: a window was shown or focused. Polls due later than
  // the visible cadence come sooner.
  visibilityChanged(): void {
    if (!this.#started || !this.#deps.visible()) return;
    const latest = this.#deps.now() + this.#jitter(this.#deps.visibleEveryMs ?? VISIBLE_EVERY_MS);
    for (const entry of this.#entries.values()) entry.due = Math.min(entry.due, latest);
    this.#arm(0);
  }

  // The system's suspend and resume, and the screen's lock and unlock
  // (powerMonitor). While suspended or locked nothing is polled; the end of
  // both polls every profile at once.
  suspend(): void {
    this.#suspended = true;
  }

  resume(): void {
    this.#suspended = false;
    this.#arm(0);
  }

  lock(): void {
    this.#locked = true;
  }

  unlock(): void {
    this.#locked = false;
    this.#arm(0);
  }

  // How many polls are out, wanted or not yet settled after an abort (tests).
  get inFlight(): number {
    return this.#busy();
  }

  #busy(): number {
    return this.#flying.size + this.#draining.size;
  }

  // drop aborts an entry's poll, if one is out: it asks nothing more and
  // applies nothing, and holds its slot until it settles.
  #drop(entry: Entry): void {
    const controller = this.#flying.get(entry);
    if (controller === undefined) return;
    this.#flying.delete(entry);
    this.#draining.add(entry);
    controller.abort();
  }

  #paused(): boolean {
    return this.#suspended || this.#locked || (this.#deps.paused?.() ?? false);
  }

  #interval(): number {
    return this.#deps.visible() ? (this.#deps.visibleEveryMs ?? VISIBLE_EVERY_MS) : (this.#deps.hiddenEveryMs ?? HIDDEN_EVERY_MS);
  }

  // ±JITTER of ms, so that several profiles (and several installs) do not
  // keep asking at the same moments.
  #jitter(ms: number): number {
    return Math.round(ms * (1 + (this.#deps.random() * 2 - 1) * JITTER));
  }

  #clear(): void {
    const had = [...this.#entries.values()].some((e) => e.counts !== null || e.unreachable);
    for (const entry of [...this.#flying.keys()]) this.#drop(entry);
    const ids = [...this.#entries.keys()];
    this.#entries.clear();
    for (const id of ids) this.#deps.forgotten?.(id);
    this.#first = true;
    if (had) this.#deps.changed?.();
  }

  #disarm(): void {
    this.#cancel?.();
    this.#cancel = null;
  }

  #arm(ms: number): void {
    if (!this.#started) return;
    this.#disarm();
    this.#cancel = this.#deps.after(() => {
      this.#cancel = null;
      this.#tick();
    }, Math.max(0, ms));
  }

  #tick(): void {
    if (!this.#started || !this.#deps.enabled()) return;
    if (this.#paused()) {
      this.#wasPaused = true;
      this.#arm(this.#deps.pauseCheckMs ?? PAUSE_CHECK_MS);
      return;
    }
    const now = this.#deps.now();
    if (this.#wasPaused) {
      // One poll of every profile at once on resume or unlock.
      this.#wasPaused = false;
      for (const entry of this.#entries.values()) entry.due = now;
    }
    this.#sync(now);
    const max = this.#deps.maxInFlight ?? MAX_IN_FLIGHT;
    for (const [id, entry] of this.#entries) {
      if (this.#busy() >= max) break;
      if (!this.#flying.has(entry) && entry.due <= now) this.#poll(id, entry);
    }
    this.#arm(this.#nextDelay(now));
  }

  // sync follows the profiles that may be polled now: a new one is added, one
  // that may no longer be (the one in force, signed out, ended) is dropped
  // with its badge.
  #sync(now: number): void {
    const targets = new Set(this.#deps.targets());
    let dropped = false;
    for (const [id, entry] of this.#entries) {
      if (targets.has(id)) continue;
      this.#entries.delete(id);
      this.#drop(entry);
      this.#deps.forgotten?.(id);
      if (entry.counts !== null || entry.unreachable) dropped = true;
    }
    for (const id of targets) {
      if (this.#entries.has(id)) continue;
      this.#entries.set(id, { due: this.#first ? now : now + this.#jitter(this.#interval()), failures: 0, counts: null, unreachable: false, seen: null });
    }
    this.#first = false;
    if (dropped) this.#deps.changed?.();
  }

  // The next tick: the soonest due poll that is not out, and never later than
  // one interval, so that profiles that become pollable are found. With the
  // cap reached, a poll that lands arms the next tick itself.
  #nextDelay(now: number): number {
    let next = this.#interval();
    if (this.#busy() >= (this.#deps.maxInFlight ?? MAX_IN_FLIGHT)) return next;
    for (const entry of this.#entries.values()) {
      if (!this.#flying.has(entry)) next = Math.min(next, entry.due - now);
    }
    return Math.max(0, next);
  }

  #poll(id: string, entry: Entry): void {
    const controller = new AbortController();
    this.#flying.set(entry, controller);
    const settle = (result: BadgePoll): void => {
      // Dropped meanwhile (a switch to it, the setting off): nothing
      // applies, and its slot is free again.
      if (this.#draining.delete(entry)) {
        this.#arm(0);
        return;
      }
      if (!this.#flying.delete(entry) || this.#entries.get(id) !== entry) return;
      this.#apply(id, entry, result);
      this.#arm(0);
    };
    void this.#deps.poll(id, controller.signal).then(settle, () => {
      settle({ kind: 'unreachable' });
    });
  }

  #apply(id: string, entry: Entry, result: BadgePoll): void {
    const now = this.#deps.now();
    const before = JSON.stringify({ c: entry.counts, u: entry.unreachable });
    let edge: BadgeEdge | null = null;
    switch (result.kind) {
      case 'counts':
        entry.counts = { unread: result.counts.unread, decisions: result.counts.decisions };
        entry.unreachable = false;
        entry.failures = 0;
        entry.due = now + this.#jitter(this.#interval());
        edge = badgeEdge(entry.seen, entry.counts);
        entry.seen = entry.counts;
        break;
      case 'unreachable': {
        // The sign-in is kept; the badge would be stale, so it goes, and the
        // rail says the server cannot be reached. Each failure doubles the
        // wait, up to BACKOFF_MAX_MS.
        entry.counts = null;
        entry.unreachable = true;
        entry.failures++;
        const max = this.#deps.backoffMaxMs ?? BACKOFF_MAX_MS;
        entry.due = now + this.#jitter(Math.min(max, Math.max(this.#interval(), this.#interval() * 2 ** entry.failures)));
        break;
      }
      case 'ended':
      case 'ineligible':
        // Not polled again: the profiles service no longer lists it.
        this.#entries.delete(id);
        this.#deps.forgotten?.(id);
        this.#deps.changed?.();
        return;
    }
    if (JSON.stringify({ c: entry.counts, u: entry.unreachable }) !== before) this.#deps.changed?.();
    if (edge !== null) this.#deps.arrived?.(id, edge);
  }
}
