// The chat translation client (issue #2837, docs/design/chat-translation.md
// §4.5, §6, §7): one per signed-in page, shared by the web and the desktop
// app. It owns what the page knows of translation and nothing else:
//
//   - whether the server has a provider at all (status). Until the settings
//     route answers 200, nothing is drawn and nothing else is asked
//     (ADR-002: no behaviour change without a provider);
//   - the settings, the person's preference and the provider epoch;
//   - per message, the one outstanding request (request_id, revision,
//     target) and the last answer applied to it. An answer or a frame is
//     applied only when it matches that request exactly (matches): the wrong
//     kind, conversation, message, revision, target or request_id is dropped;
//   - the resets: a translation_reset frame, an answer naming another
//     provider, or a new provider_epoch after a reconnect drops every pending
//     request and every shown translation in scope;
//   - auto mode's batching, attempts and the per-conversation banner, and the
//     re-requests of items a missed frame left pending.
//
// Input: the translation routes (TranslationApi), the per-person stream, a
// clock and the person's locale. Output: a snapshot React reads through
// useSyncExternalStore (context.tsx). It holds no DOM.
import {
  MAX_TRANSLATE_BATCH,
  TRANSLATION_AUTO_MAX_ATTEMPTS,
  TRANSLATION_REREQUEST_MAX_MS,
  TRANSLATION_REREQUEST_MIN_MS,
  type MessageTranslationV1,
  type TranslateMessagesRequestV1,
  type TranslationMode,
  type TranslationPreferencesV1,
  type TranslationResetV1,
  type TranslationSettingsV1,
} from '../schema/generated';
import type { PersonEvent, PersonHub } from '../state/personHub';
import type { TranslationApi, TranslationResult } from './api';
import { defaultTarget } from './languages';

export interface Clock {
  readonly now: () => number;
  readonly setTimeout: (run: () => void, ms: number) => unknown;
  readonly clearTimeout: (handle: unknown) => void;
}

// Where a message is: a channel, with the name or id the other channel routes
// take, or a direct conversation (issue #2838).
export type TranslationPlace =
  | { readonly kind: 'channel'; readonly channel: string; readonly channelId: number }
  | { readonly kind: 'dm'; readonly conversationId: number };

// A place as the client keys it: the kind is part of it, so a channel and a
// direct conversation sharing an id never mix, nor do their messages.
export type PlaceKey = string;
export type MessageKey = string;

export function placeKey(place: TranslationPlace): PlaceKey {
  return place.kind === 'channel' ? `channel:${String(place.channelId)}` : `dm:${String(place.conversationId)}`;
}

export function keyOf(place: TranslationPlace, messageId: number): MessageKey {
  return `${placeKey(place)}:${String(messageId)}`;
}

// itemPlace is the place an answer names, or null when it does not name
// exactly the one its kind calls for.
function itemPlace(item: MessageTranslationV1): PlaceKey | null {
  if (item.kind === 'channel') return item.channel_id === undefined || item.conversation_id !== undefined ? null : `channel:${String(item.channel_id)}`;
  return item.conversation_id === undefined || item.channel_id !== undefined ? null : `dm:${String(item.conversation_id)}`;
}

// The one request outstanding for a message (design §4.5). settled is true
// once a completion for it has been applied: a late `pending` for the same
// request (the POST's answer after the frame) is then dropped.
export interface Outstanding {
  readonly requestId: string;
  readonly revision: number;
  readonly target: string;
  readonly mode: TranslationMode;
  readonly settled: boolean;
}

export interface Entry {
  readonly key: MessageKey;
  readonly place: TranslationPlace;
  readonly messageId: number;
  // The revision of the message the entry is for: COALESCE(edited_at, created_at) in ms.
  readonly revision: number;
  readonly outstanding: Outstanding | null;
  // The last answer applied. Pending counts: it draws "Translating…".
  readonly answer: MessageTranslationV1 | null;
  // When it was applied (the clock's ms), from which retry_after_ms counts.
  readonly answeredAt: number;
  // The reader chose Show original. Per message, per page; never stored.
  readonly original: boolean;
  // How many auto requests this revision has had (design §3: at most three).
  readonly attempts: number;
  // How many re-requests a pending item has had, for the 5 s to 60 s backoff.
  readonly rerequests: number;
  // An explicit request the server refused whole, or that got no answer
  // (UX-23): said on the row, as an item's own failure would be.
  readonly local: LocalFailure | null;
}

// Why an explicit request has no answer: the network or the server failed
// (Retry), too many requests (Retry once the wait is over), or the route
// needs the person's own sign-in (no Retry: it would fail the same way).
export interface LocalFailure {
  readonly kind: 'failed' | 'rate_limited' | 'own_sign_in';
  readonly retryAfterMs: number;
}

export interface Announcement {
  readonly key: MessageKey;
  readonly line: string;
}

export type TranslationStatus = 'loading' | 'unavailable' | 'ready';

export type Sheet =
  // key, when set, is the message the sheet was opened for: focus goes back
  // to its More actions button if the control that opened the sheet went.
  | { readonly kind: 'disclosure'; readonly then: (() => void) | null; readonly key?: MessageKey }
  | { readonly kind: 'language'; readonly key: MessageKey; readonly place: TranslationPlace; readonly messageId: number; readonly revision: number };

export interface TranslationSnapshot {
  readonly status: TranslationStatus;
  readonly settings: TranslationSettingsV1 | null;
  readonly prefs: TranslationPreferencesV1 | null;
  readonly entries: ReadonlyMap<MessageKey, Entry>;
  // Places whose items answered translation_off: no menu items there.
  readonly off: ReadonlySet<PlaceKey>;
  // Places where auto mode gave up after its attempts (design §6.2): one
  // banner per conversation.
  readonly banner: ReadonlySet<PlaceKey>;
  readonly sheet: Sheet | null;
  // An explicit request's outcome, said once in the row's own polite status
  // line (design §6.4), not a live region of translation's own.
  readonly announcement: Announcement | null;
  // Bumped by every reset, so rows ask again for what they show.
  readonly generation: number;
}

// matches is the client rule of design §4.5: an answer is applied only when
// its request_id is the outstanding one and kind, conversation, message, revision
// (absent on not_found) and target all match.
export function matches(entry: Entry, item: MessageTranslationV1): boolean {
  const o = entry.outstanding;
  if (o === null || item.request_id !== o.requestId) return false;
  if (itemPlace(item) !== placeKey(entry.place)) return false;
  if (item.message_id !== entry.messageId || item.target !== o.target) return false;
  if (item.state === 'not_found') return item.revision === undefined;
  return item.revision === o.revision && o.revision === entry.revision;
}

// A completion: everything but pending.
function terminal(item: MessageTranslationV1): boolean {
  return item.state !== 'pending';
}

// Explicit outcomes that are not a translation, said once to a screen reader.
function outcomeLine(item: MessageTranslationV1): string {
  return item.state === 'translated' ? 'Translation ready' : "Couldn't translate";
}

// localFailure says why a request got no answer: the server's code where it
// gave one (a whole request refused, 400 or 403), else the network.
function localFailure(answer: { readonly failure: string; readonly code?: string; readonly retryAfterMs?: number }): LocalFailure {
  const retryAfterMs = answer.retryAfterMs ?? 0;
  if (answer.failure === 'refused' && answer.code === 'own_sign_in_required') return { kind: 'own_sign_in', retryAfterMs: 0 };
  if (answer.failure === 'refused' && answer.code === 'rate_limited') return { kind: 'rate_limited', retryAfterMs };
  return { kind: 'failed', retryAfterMs };
}

function backoff(n: number): number {
  return Math.min(TRANSLATION_REREQUEST_MAX_MS, TRANSLATION_REREQUEST_MIN_MS * 2 ** Math.max(0, n));
}

// How long a pending item waits for its frame before it is asked again, while
// the person socket is open (it is asked at once after a reconnect).
const pendingWatchMs = TRANSLATION_REREQUEST_MAX_MS;

// How long auto requests gather before they go, in one batch per place.
const gatherMs = 50;

// How long the unavailable banner stays with nothing failing since.
const bannerQuietMs = 5 * 60_000;

// How long a failed preferences read waits before it is tried again.
const prefsRetryMs = 5_000;

interface Observed {
  readonly place: TranslationPlace;
  readonly messageId: number;
  readonly revision: number;
}

export interface TranslationClientOptions {
  readonly api: TranslationApi;
  readonly hub?: PersonHub;
  readonly clock: Clock;
  readonly locale: () => readonly string[];
  readonly newRequestId?: () => string;
  // A guest keeps no preference beyond the acknowledgement (design §4.4).
  readonly guest?: boolean;
  readonly onUnauthorized?: () => void;
}

let counter = 0;
function randomRequestId(): string {
  const bytes = globalThis.crypto.getRandomValues(new Uint8Array(8));
  counter += 1;
  return `w${String(counter)}-${Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')}`;
}

export class TranslationClient {
  private readonly options: TranslationClientOptions;
  private snapshot: TranslationSnapshot = {
    status: 'loading',
    settings: null,
    prefs: null,
    entries: new Map(),
    off: new Set(),
    banner: new Set(),
    sheet: null,
    announcement: null,
    generation: 0,
  };
  private readonly listeners = new Set<() => void>();
  private readonly timers = new Map<MessageKey, unknown>();
  private gather: unknown = null;
  private readonly due = new Set<MessageKey>();
  private dueTimer: unknown = null;
  private startTimer: unknown = null;
  private languageTimer: unknown = null;
  private languageReads = 0;
  private queued = new Map<MessageKey, Observed>();
  private epoch: number | null = null;
  // Whether the person's preference has been read from the server: until it
  // has, nothing writes it (a write replaces it whole).
  private prefsKnown = false;
  private prefsTimer: unknown = null;
  private bannerTimer: unknown = null;
  private socketOpen = false;
  private leave: (() => void) | null = null;
  private stopped = false;
  // Bumped by every start and stop: a start whose run is no longer the
  // latest schedules nothing (StrictMode's first, abandoned mount).
  private runs = 0;
  // Read after an await: the client may have stopped meanwhile.
  private get live(): boolean {
    return !this.stopped;
  }

  // latest is whether the settings read numbered read is still the newest.
  private latest(read: number): boolean {
    return !this.stopped && read === this.reads;
  }
  // Bumped whenever settings are read, so an older read's answer is ignored.
  private reads = 0;

  constructor(options: TranslationClientOptions) {
    this.options = options;
  }

  // The React side (context.tsx).
  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  readonly getSnapshot = (): TranslationSnapshot => this.snapshot;

  readonly now = (): number => this.options.clock.now();

  readonly setTimer = (run: () => void, ms: number): (() => void) => {
    const handle = this.options.clock.setTimeout(run, ms);
    return () => { this.options.clock.clearTimeout(handle); };
  };

  private set(change: Partial<TranslationSnapshot>): void {
    this.snapshot = { ...this.snapshot, ...change };
    for (const listener of [...this.listeners]) listener();
  }

  private entries(): Map<MessageKey, Entry> {
    return new Map(this.snapshot.entries);
  }

  // start reads the settings. With no provider (404 translation_unavailable)
  // it stops there: no stream, no preference, nothing drawn.
  // A read with no answer is tried again later, with backoff.
  async start(tries = 0): Promise<void> {
    // A stopped client starts again (React's StrictMode mounts, unmounts and
    // mounts again): an answer to the earlier start's read is ignored.
    this.stopped = false;
    const run = ++this.runs;
    const ok = await this.readSettings();
    if (!this.live || run !== this.runs) return;
    if (!ok) {
      if (this.snapshot.status === 'loading') {
        this.startTimer = this.options.clock.setTimeout(() => { void this.start(tries + 1); }, Math.min(300_000, 15_000 * 2 ** tries));
      }
      return;
    }
    if (this.options.hub === undefined || this.leave !== null) return;
    this.leave = this.options.hub.subscribe({ receive: (event) => { this.receive(event); } });
  }

  stop(): void {
    this.stopped = true;
    this.runs += 1;
    this.leave?.();
    this.leave = null;
    for (const handle of this.timers.values()) this.options.clock.clearTimeout(handle);
    this.timers.clear();
    if (this.gather !== null) this.options.clock.clearTimeout(this.gather);
    this.gather = null;
    if (this.dueTimer !== null) this.options.clock.clearTimeout(this.dueTimer);
    this.dueTimer = null;
    this.due.clear();
    if (this.startTimer !== null) this.options.clock.clearTimeout(this.startTimer);
    this.startTimer = null;
    if (this.languageTimer !== null) this.options.clock.clearTimeout(this.languageTimer);
    this.languageTimer = null;
    if (this.prefsTimer !== null) this.options.clock.clearTimeout(this.prefsTimer);
    this.prefsTimer = null;
    if (this.bannerTimer !== null) this.options.clock.clearTimeout(this.bannerTimer);
    this.bannerTimer = null;
    // Listeners stay: React unsubscribes its own, and a restarted client
    // keeps telling the rows that are still mounted.
  }

  // readSettings reads the settings and the preference. A provider_epoch
  // other than the one remembered is a provider change missed while away:
  // the server-wide reset applies before anything is asked again.
  private async readSettings(): Promise<boolean> {
    const read = ++this.reads;
    const settings = await this.options.api.settings();
    if (!this.latest(read)) return false;
    if (!settings.ok) {
      if (settings.failure === 'unauthorized') this.options.onUnauthorized?.();
      if (settings.failure === 'unavailable') {
        this.unavailable();
      }
      return false;
    }
    const epoch = settings.value.provider_epoch ?? 0;
    const known = this.snapshot.settings;
    if ((this.epoch !== null && this.epoch !== epoch) || (known !== null && known.provider_id !== settings.value.provider_id)) {
      this.dropAll();
    }
    this.epoch = epoch;
    const prefs = await this.options.api.preferences();
    if (!this.latest(read)) return false;
    if (!prefs.ok && prefs.failure === 'unauthorized') {
      this.options.onUnauthorized?.();
      return false;
    }
    if (!prefs.ok && prefs.failure === 'unavailable') {
      this.unavailable();
      return false;
    }
    if (!prefs.ok && !this.prefsKnown) {
      // Never ready on a made-up preference: Accept would store it over the
      // real one. Read again shortly; start() backs off while still loading.
      if (this.snapshot.status === 'ready') this.retryPrefs();
      return false;
    }
    if (prefs.ok) this.prefsKnown = true;
    // A channel marked off goes with a server that is off, or comes back on:
    // the next answer for it says again if it still is.
    const wasEnabled = this.snapshot.settings?.enabled === true;
    const off = !settings.value.enabled || !wasEnabled ? new Set<PlaceKey>() : this.snapshot.off;
    // A settings read that works ends the unavailable banner (UX-23): the
    // next failures put it back.
    this.set({ status: 'ready', settings: settings.value, prefs: prefs.ok ? prefs.value : this.snapshot.prefs, off, banner: new Set() });
    // The server answers the settings without waiting for the provider's
    // language list, which it reads in the background: read again shortly.
    if ((settings.value.languages ?? []).length === 0 && this.languageReads < 5) {
      this.languageReads += 1;
      if (this.languageTimer !== null) this.options.clock.clearTimeout(this.languageTimer);
      this.languageTimer = this.options.clock.setTimeout(() => {
        this.languageTimer = null;
        void this.readSettings();
      }, 2_000 * 2 ** (this.languageReads - 1));
    } else if ((settings.value.languages ?? []).length > 0) {
      this.languageReads = 0;
    }
    return true;
  }

  // unavailable is the provider gone (404 translation_unavailable): nothing
  // is shown, and the preference read before it is forgotten, so nothing
  // writes the person's preference until it has been read again.
  private unavailable(): void {
    this.dropAll();
    this.prefsKnown = false;
    this.set({ status: 'unavailable', settings: null, prefs: null, sheet: null });
  }

  private retryPrefs(): void {
    if (this.prefsTimer !== null) return;
    this.prefsTimer = this.options.clock.setTimeout(() => {
      this.prefsTimer = null;
      void this.readSettings();
    }, prefsRetryMs);
  }

  // The stream: completions, resets, and a hello on every connection.
  private receive(event: PersonEvent): void {
    if ('open' in event) {
      this.socketOpen = true;
      return;
    }
    if ('disconnected' in event || 'accessLost' in event || 'connecting' in event) {
      this.socketOpen = false;
      return;
    }
    if (!('frame' in event)) return;
    const frame = event.frame;
    switch (frame.kind) {
      case 'hello':
        this.socketOpen = true;
        void this.afterHello();
        return;
      case 'translation_ready':
        this.apply(frame.ready.translation);
        return;
      case 'translation_reset':
        this.onReset(frame.reset);
        return;
      default:
        return;
    }
  }

  // After every hello the settings are read again (design §4.5): a changed
  // epoch resets first; then every item still without a completion is asked
  // again with a new request id, since the stream replays nothing missed.
  // Every hello counts, the first this client sees included: it may have
  // joined a connection already open, whose hello it never saw.
  private async afterHello(): Promise<void> {
    const ok = await this.readSettings();
    if (!ok) return;
    const keys: MessageKey[] = [];
    for (const entry of this.snapshot.entries.values()) {
      if (entry.outstanding !== null && !entry.outstanding.settled) keys.push(entry.key);
    }
    this.rerequest(keys);
  }

  private onReset(reset: TranslationResetV1): void {
    if (reset.scope !== 'server') {
      const place = `${reset.scope}:${String(reset.scope === 'channel' ? reset.channel_id : reset.conversation_id)}`;
      this.dropWhere((entry) => placeKey(entry.place) === place);
      const banner = new Set(this.snapshot.banner);
      const off = new Set(this.snapshot.off);
      banner.delete(place);
      off.delete(place);
      this.set({ banner, off, generation: this.snapshot.generation + 1 });
      return;
    }
    this.dropAll();
    if (reset.reason === 'provider_changed' && reset.provider_epoch !== undefined) this.epoch = reset.provider_epoch;
    void this.readSettings();
  }

  // dropAll is the server-wide reset: every pending request and every shown
  // translation goes; the originals show.
  private dropAll(): void {
    this.dropWhere(() => true);
    if (this.gather !== null) this.options.clock.clearTimeout(this.gather);
    this.gather = null;
    this.queued = new Map();
    this.set({ off: new Set(), banner: new Set(), generation: this.snapshot.generation + 1 });
  }

  private dropWhere(drop: (entry: Entry) => boolean): void {
    const entries = this.entries();
    for (const [key, entry] of entries) {
      if (!drop(entry)) continue;
      entries.delete(key);
      this.clearTimer(key);
      this.queued.delete(key);
    }
    this.set({ entries });
  }

  private clearTimer(key: MessageKey): void {
    const handle = this.timers.get(key);
    if (handle === undefined) return;
    this.options.clock.clearTimeout(handle);
    this.timers.delete(key);
  }

  private timer(key: MessageKey, ms: number, run: () => void): void {
    this.clearTimer(key);
    this.timers.set(key, this.options.clock.setTimeout(() => {
      this.timers.delete(key);
      if (!this.stopped) run();
    }, ms));
  }

  // What the page may offer at all: a provider, the switch on.
  get enabled(): boolean {
    const { status, settings } = this.snapshot;
    return status === 'ready' && settings !== null && settings.enabled;
  }

  get consented(): boolean {
    const { settings, prefs } = this.snapshot;
    return settings !== null && prefs?.disclosure_ack_provider_id === settings.provider_id;
  }

  // The language a plain Translate asks for: the preference, else the
  // reader's locale among the provider's targets.
  get target(): string | null {
    const { settings, prefs } = this.snapshot;
    if (settings === null) return null;
    return prefs?.target ?? defaultTarget(settings, this.options.locale());
  }

  // Auto mode runs with the preference on, the current provider accepted and
  // a target saved.
  autoOn(place: PlaceKey): boolean {
    const prefs = this.snapshot.prefs;
    return this.enabled && this.consented && prefs?.auto === true && prefs.target !== undefined && !this.snapshot.off.has(place);
  }

  // observe is a row in or near the viewport, in auto mode. It gathers for a
  // moment and asks in batches of at most MAX_TRANSLATE_BATCH per place.
  observe(place: TranslationPlace, messageId: number, revision: number): void {
    if (!this.autoOn(placeKey(place))) return;
    const key = keyOf(place, messageId);
    const entry = this.snapshot.entries.get(key);
    if (entry !== undefined && entry.revision === revision) return;
    if (entry !== undefined) this.forget(key);
    this.queued.set(key, { place, messageId, revision });
    if (this.gather !== null) return;
    this.gather = this.options.clock.setTimeout(() => {
      this.gather = null;
      this.flush();
    }, gatherMs);
  }

  // forget drops one message's entry: an edit replaced it, or it was removed.
  forget(key: MessageKey): void {
    if (!this.snapshot.entries.has(key)) return;
    const entries = this.entries();
    entries.delete(key);
    this.clearTimer(key);
    this.queued.delete(key);
    this.set({ entries });
  }

  // directOff is direct messages turned off for the reader or the server: a
  // conversation marked off meanwhile was, for that alone. The next answer
  // for it says again if it still is.
  directOff(): void {
    const off = new Set([...this.snapshot.off].filter((place) => !place.startsWith('dm:')));
    if (off.size !== this.snapshot.off.size) this.set({ off });
  }

  private flush(): void {
    const target = this.snapshot.prefs?.target;
    if (target === undefined) return;
    const byPlace = new Map<PlaceKey, Observed[]>();
    for (const item of this.queued.values()) {
      const place = placeKey(item.place);
      if (!this.autoOn(place)) continue;
      const list = byPlace.get(place) ?? [];
      list.push(item);
      byPlace.set(place, list);
    }
    this.queued = new Map();
    for (const list of byPlace.values()) {
      for (let at = 0; at < list.length; at += MAX_TRANSLATE_BATCH) {
        this.send(list.slice(at, at + MAX_TRANSLATE_BATCH), target, 'auto', false);
      }
    }
  }

  // translate is the per-message action: Translate, Translate to… and Retry.
  // Before the first translation with a provider, the disclosure is shown,
  // and the request goes once it is accepted.
  translate(place: TranslationPlace, messageId: number, revision: number, target?: string, retry = false): void {
    if (!this.enabled) return;
    const to = target ?? this.target;
    if (to === null) return;
    const go = () => {
      const key = keyOf(place, messageId);
      const entry = this.snapshot.entries.get(key);
      if (entry?.original === true && entry.answer?.state === 'translated' && entry.answer.target === to && entry.revision === revision) {
        this.showOriginal(key, false);
        return;
      }
      this.send([{ place, messageId, revision }], to, 'explicit', retry);
    };
    if (!this.consented) {
      this.set({ sheet: { kind: 'disclosure', then: go, key: keyOf(place, messageId) } });
      return;
    }
    go();
  }

  chooseLanguage(place: TranslationPlace, messageId: number, revision: number): void {
    if (!this.enabled) return;
    const open = () => {
      this.set({ sheet: { kind: 'language', key: keyOf(place, messageId), place, messageId, revision } });
    };
    if (!this.consented) {
      this.set({ sheet: { kind: 'disclosure', then: open, key: keyOf(place, messageId) } });
      return;
    }
    open();
  }

  closeSheet(): void {
    this.set({ sheet: null });
  }

  // reviewDisclosure opens the disclosure with nothing to do after it: the
  // banner's Review and the settings section's Accept.
  reviewDisclosure(): void {
    this.set({ sheet: { kind: 'disclosure', then: null } });
  }

  // reviewDisclosureThen runs then once the disclosure is accepted: turning
  // automatic translation on is a first translation too.
  reviewDisclosureThen(then: () => void): void {
    this.set({ sheet: { kind: 'disclosure', then } });
  }

  showOriginal(key: MessageKey, original: boolean): void {
    const entry = this.snapshot.entries.get(key);
    if (entry === undefined || entry.original === original) return;
    const entries = this.entries();
    entries.set(key, { ...entry, original });
    this.set({ entries });
  }

  // acceptDisclosure stores the acknowledgement of the current provider. A
  // 409 means the provider changed meanwhile: the settings are read again and
  // the new disclosure shown.
  async acceptDisclosure(): Promise<'ok' | 'changed' | 'failed'> {
    const { settings, prefs, sheet } = this.snapshot;
    if (settings === null || !this.prefsKnown) return 'failed';
    const next: TranslationPreferencesV1 = this.options.guest === true
      ? { auto: false, disclosure_ack_provider_id: settings.provider_id }
      : { ...(prefs ?? { auto: false }), disclosure_ack_provider_id: settings.provider_id };
    const saved = await this.options.api.putPreferences(next);
    if (!this.live) return 'failed';
    if (saved.ok) {
      this.set({ prefs: saved.value, sheet: null });
      if (sheet?.kind === 'disclosure') sheet.then?.();
      return 'ok';
    }
    if (saved.failure === 'unauthorized') this.options.onUnauthorized?.();
    if (saved.failure === 'disclosure') {
      await this.readSettings();
      return 'changed';
    }
    if (saved.failure === 'unavailable') this.set({ sheet: null });
    return 'failed';
  }

  // savePreferences replaces the person's preference whole, keeping the
  // acknowledgement they gave.
  async savePreferences(change: Omit<TranslationPreferencesV1, 'disclosure_ack_provider_id' | 'hosted_opt_in_provider_id'>): Promise<TranslationResult<TranslationPreferencesV1>> {
    const prefs = this.snapshot.prefs;
    if (!this.prefsKnown) return { ok: false, failure: 'network' };
    const next: TranslationPreferencesV1 = {
      ...change,
      ...(prefs?.disclosure_ack_provider_id === undefined ? {} : { disclosure_ack_provider_id: prefs.disclosure_ack_provider_id }),
      ...(prefs?.hosted_opt_in_provider_id === undefined ? {} : { hosted_opt_in_provider_id: prefs.hosted_opt_in_provider_id }),
    };
    const saved = await this.options.api.putPreferences(next);
    if (!this.live) return saved;
    if (saved.ok) {
      const wasAuto = prefs?.auto === true;
      this.set({ prefs: saved.value, generation: saved.value.auto && !wasAuto ? this.snapshot.generation + 1 : this.snapshot.generation });
    } else if (saved.failure === 'unauthorized') {
      this.options.onUnauthorized?.();
    } else if (saved.failure === 'disclosure') {
      await this.readSettings();
    }
    return saved;
  }

  private send(items: readonly Observed[], target: string, mode: TranslationMode, retry: boolean): void {
    if (items.length === 0) return;
    const first = items[0];
    if (first === undefined) return;
    const requestId = (this.options.newRequestId ?? randomRequestId)();
    const entries = this.entries();
    for (const item of items) {
      const key = keyOf(item.place, item.messageId);
      const before = entries.get(key);
      const same = before !== undefined && before.revision === item.revision;
      this.clearTimer(key);
      entries.set(key, {
        key,
        place: item.place,
        messageId: item.messageId,
        revision: item.revision,
        outstanding: { requestId, revision: item.revision, target, mode, settled: false },
        // An explicit request shows "Translating…" over what was there; a
        // translation already shown in this language stays until replaced.
        answer: same ? before.answer : null,
        answeredAt: same ? before.answeredAt : 0,
        original: false,
        attempts: (same ? before.attempts : 0) + (mode === 'auto' ? 1 : 0),
        rerequests: same && before.outstanding?.requestId !== undefined && !before.outstanding.settled ? before.rerequests : 0,
        local: null,
      });
      // The watchdog: an answer dropped on the way (or one for another
      // revision, which is not applied) leaves no request outstanding forever.
      this.timer(key, pendingWatchMs, () => { this.rerequestSoon(key); });
    }
    this.set({ entries });
    const request: TranslateMessagesRequestV1 = {
      request_id: requestId,
      target,
      message_ids: items.map((item) => item.messageId),
      mode,
      ...(retry ? { retry: true } : {}),
    };
    void this.options.api.translate(first.place, request).then((answer) => {
      if (!this.live) return;
      this.answered(items, requestId, answer, mode);
    });
  }

  private answered(items: readonly Observed[], requestId: string, answer: TranslationResult<{ readonly translations: readonly MessageTranslationV1[] }>, mode: TranslationMode): void {
    if (answer.ok) {
      // One provider check for the batch: an answer naming another provider
      // drops everything and reads the settings once, not once per item.
      const known = this.snapshot.settings;
      if (known !== null && answer.value.translations.some((item) => item.provider.id !== known.provider_id)) {
        this.providerChanged();
        return;
      }
      for (const item of answer.value.translations) this.apply(item);
      return;
    }
    if (answer.failure === 'unauthorized') {
      this.options.onUnauthorized?.();
      return;
    }
    if (answer.failure === 'unavailable') {
      this.unavailable();
      return;
    }
    if (answer.failure === 'disclosure') {
      // The provider changed under this page: read it again; the next
      // Translate shows the new disclosure.
      void this.readSettings();
    }
    // No answer: the request is over. An explicit one says why on its row
    // (UX-23); an auto one is tried again as a transient failure is, up to
    // its attempts, then the conversation's banner.
    const local = localFailure(answer);
    const entries = this.entries();
    const again: MessageKey[] = [];
    const banner = new Set(this.snapshot.banner);
    for (const item of items) {
      const key = keyOf(item.place, item.messageId);
      const entry = entries.get(key);
      if (entry?.outstanding?.requestId !== requestId) continue;
      this.clearTimer(key);
      const explicit = entry.outstanding.mode === 'explicit';
      entries.set(key, { ...entry, outstanding: null, answeredAt: this.options.clock.now(), local: explicit && answer.failure !== 'disclosure' ? local : null });
      if (!explicit && local.kind !== 'own_sign_in') {
        if (entry.attempts < TRANSLATION_AUTO_MAX_ATTEMPTS) again.push(key);
        else banner.add(placeKey(entry.place));
      }
    }
    const line = mode === 'explicit' && answer.failure !== 'disclosure' ? items[0] : undefined;
    this.set({ entries, banner, ...(line === undefined ? {} : { announcement: { key: keyOf(line.place, line.messageId), line: "Couldn't translate" } }) });
    if (banner.size > 0) this.bannerQuiet();
    for (const key of again) {
      const entry = entries.get(key);
      if (entry !== undefined) this.timer(key, Math.max(local.retryAfterMs, backoff(entry.attempts - 1)), () => { this.again(key); });
    }
  }

  // providerChanged is an answer from another provider than the one this
  // page knows: everything goes, and the settings are read again.
  private providerChanged(): void {
    this.dropAll();
    void this.readSettings();
  }

  // bannerQuiet takes the unavailable banner down after a while with
  // nothing failing; each failure starts the wait again.
  private bannerQuiet(): void {
    if (this.bannerTimer !== null) this.options.clock.clearTimeout(this.bannerTimer);
    this.bannerTimer = this.options.clock.setTimeout(() => {
      this.bannerTimer = null;
      if (this.snapshot.banner.size > 0) this.set({ banner: new Set() });
    }, bannerQuietMs);
  }

  // apply is the one way an answer reaches the page: the POST's items and
  // the frames alike.
  apply(item: MessageTranslationV1): boolean {
    const known = this.snapshot.settings;
    if (known !== null && item.provider.id !== known.provider_id) {
      this.providerChanged();
      return false;
    }
    const place = itemPlace(item);
    if (place === null) return false;
    const key = `${place}:${String(item.message_id)}`;
    const entry = this.snapshot.entries.get(key);
    if (entry === undefined || !matches(entry, item)) return false;
    const o = entry.outstanding;
    if (o === null || o.settled) return false;
    const done = terminal(item);
    const entries = this.entries();
    const next: Entry = {
      ...entry,
      outstanding: { ...o, settled: done },
      answer: item,
      answeredAt: this.options.clock.now(),
      original: false,
      local: null,
    };
    entries.set(key, next);
    const change: { -readonly [K in keyof TranslationSnapshot]?: TranslationSnapshot[K] } = { entries };
    this.clearTimer(key);
    if (item.state === 'translation_off') {
      const off = new Set(this.snapshot.off);
      off.add(place);
      change.off = off;
    }
    if (done && o.mode === 'explicit') change.announcement = { key, line: outcomeLine(item) };
    if (item.state === 'translated' && this.snapshot.banner.has(place)) {
      const banner = new Set(this.snapshot.banner);
      banner.delete(place);
      change.banner = banner;
    }
    this.set(change);
    this.followUp(next, item);
    return true;
  }

  // followUp schedules what an answer calls for next: auto's re-requests
  // after a transient failure (at most three attempts, then the banner), and
  // a pending item's re-request if no frame comes.
  private followUp(entry: Entry, item: MessageTranslationV1): void {
    const key = entry.key;
    const o = entry.outstanding;
    if (o === null) return;
    if (item.state === 'pending') {
      const wait = this.socketOpen ? pendingWatchMs : Math.max(item.retry_after_ms ?? 0, backoff(entry.rerequests));
      this.timer(key, wait, () => { this.rerequestSoon(key); });
      return;
    }
    if (o.mode !== 'auto') return;
    const transient = item.state === 'failed' || item.state === 'rate_limited';
    if (!transient) return;
    if (entry.attempts < TRANSLATION_AUTO_MAX_ATTEMPTS) {
      this.timer(key, Math.max(item.retry_after_ms ?? 0, backoff(entry.attempts - 1)), () => { this.again(key); });
      return;
    }
    if (item.state === 'failed') {
      const banner = new Set(this.snapshot.banner);
      banner.add(placeKey(entry.place));
      this.set({ banner });
      this.bannerQuiet();
    }
  }

  // again is auto's next attempt at one message.
  private again(key: MessageKey): void {
    const entry = this.snapshot.entries.get(key);
    const target = this.snapshot.prefs?.target;
    if (entry === undefined || target === undefined || !this.autoOn(placeKey(entry.place))) return;
    this.send([entry], target, 'auto', false);
  }

  // rerequestSoon gathers the re-requests whose timers fire together (every
  // item of a batch sent at once has the same watchdog) into one go.
  private rerequestSoon(key: MessageKey): void {
    this.due.add(key);
    if (this.dueTimer !== null) return;
    this.dueTimer = this.options.clock.setTimeout(() => {
      this.dueTimer = null;
      const keys = [...this.due];
      this.due.clear();
      this.rerequest(keys);
    }, gatherMs);
  }

  // rerequest asks again for items still without a completion, with new
  // request ids, so an answer to an abandoned one cannot land. They go as
  // flush() sends: one request per place, target and mode, at most
  // MAX_TRANSLATE_BATCH ids each.
  private rerequest(keys: readonly MessageKey[]): void {
    const entries = this.entries();
    const groups = new Map<string, { readonly target: string; readonly mode: TranslationMode; readonly items: Entry[] }>();
    for (const key of keys) {
      const entry = entries.get(key);
      const o = entry?.outstanding;
      if (entry === undefined || o === null || o === undefined || o.settled) continue;
      if (o.mode === 'auto' && !this.autoOn(placeKey(entry.place))) continue;
      const next = { ...entry, rerequests: entry.rerequests + 1, attempts: o.mode === 'auto' ? entry.attempts - 1 : entry.attempts };
      entries.set(key, next);
      const group = `${placeKey(entry.place)}|${o.target}|${o.mode}`;
      const held = groups.get(group) ?? { target: o.target, mode: o.mode, items: [] };
      held.items.push(next);
      groups.set(group, held);
    }
    if (groups.size === 0) return;
    this.set({ entries });
    for (const { target, mode, items } of groups.values()) {
      for (let at = 0; at < items.length; at += MAX_TRANSLATE_BATCH) this.send(items.slice(at, at + MAX_TRANSLATE_BATCH), target, mode, false);
    }
  }

  // announced empties the live region's line once it has been read out.
  announced(): void {
    if (this.snapshot.announcement !== null) this.set({ announcement: null });
  }
}
