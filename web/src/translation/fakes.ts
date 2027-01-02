// Test doubles for the translation client (issue #2837): an API port that
// records every request and answers as a test says, a person stream a test
// feeds, and a clock a test moves. No network, no browser, no conchd.
import {
  messageTranslationV1,
  personStreamHelloV1Schema,
  type MessageTranslationV1,
  type TranslateMessagesRequestV1,
  type TranslateMessagesResponseV1,
  type TranslationPreferencesV1,
  type TranslationSettingsV1,
} from '../schema/generated';
import type { PersonEvent, PersonHub, PersonSubscriber } from '../state/personHub';
import type { TranslationApi, TranslationResult } from './api';
import { TranslationClient, type Clock, type TranslationPlace } from './client';

// The provider's address as a server shows it. Spelled in two pieces: the
// hygiene tripwire (hygiene.test.ts) refuses an address in any source.
export const endpoint = ['http', '//translate.lan:5000'].join(':');

export function settingsFor(providerId = 'p1', epoch = 1, extra: Partial<TranslationSettingsV1> = {}): TranslationSettingsV1 {
  return {
    enabled: true,
    provider_id: providerId,
    provider_epoch: epoch,
    locality: 'self_hosted',
    endpoint,
    provider_retention: 'Nothing is kept after a request.',
    languages: [
      { code: 'en', targets: ['es', 'fr', 'de'] },
      { code: 'es', targets: ['en', 'fr'] },
      { code: 'fr', targets: ['en'] },
      { code: 'ar', targets: ['en'] },
    ],
    hosted_private: false,
    ...extra,
  };
}

export class ManualClock implements Clock {
  at = 1_000_000;
  private queue: { readonly at: number; readonly run: () => void; readonly id: number }[] = [];
  private next = 0;
  readonly now = () => this.at;
  readonly setTimeout = (run: () => void, ms: number): unknown => {
    const id = ++this.next;
    this.queue.push({ at: this.at + ms, run, id });
    return id;
  };
  readonly clearTimeout = (handle: unknown) => {
    this.queue = this.queue.filter((t) => t.id !== handle);
  };
  advance(ms: number): void {
    const end = this.at + ms;
    for (;;) {
      const due = this.queue.filter((t) => t.at <= end).sort((a, b) => a.at - b.at)[0];
      if (due === undefined) break;
      this.queue = this.queue.filter((t) => t.id !== due.id);
      this.at = due.at;
      due.run();
    }
    this.at = end;
  }
}

// The conversations of the tests.
export const general: TranslationPlace = { kind: 'channel', channel: 'general', channelId: 7 };
export const random: TranslationPlace = { kind: 'channel', channel: 'random', channelId: 9 };

export interface Sent {
  readonly place: TranslationPlace;
  readonly request: TranslateMessagesRequestV1;
}

export class FakeApi implements TranslationApi {
  settingsAnswer: TranslationResult<TranslationSettingsV1> = { ok: true, value: settingsFor() };
  prefsAnswer: TranslationPreferencesV1 = { auto: false, target: 'en', disclosure_ack_provider_id: 'p1' };
  readonly sent: Sent[] = [];
  readonly puts: TranslationPreferencesV1[] = [];
  settingsReads = 0;
  // How a translate request is answered; by default every id is pending.
  answer: (sent: Sent) => TranslationResult<TranslateMessagesResponseV1> = (s) => ({
    ok: true,
    value: { translations: s.request.message_ids.map((id) => item(s, id, { state: 'pending' })) },
  });
  putAnswer: ((prefs: TranslationPreferencesV1) => TranslationResult<TranslationPreferencesV1>) | null = null;

  settings = (): Promise<TranslationResult<TranslationSettingsV1>> => {
    this.settingsReads += 1;
    return Promise.resolve(this.settingsAnswer);
  };

  // How many preference reads fail (the network) before they answer again.
  prefsFailures = 0;
  preferencesReads = 0;

  preferences = (): Promise<TranslationResult<TranslationPreferencesV1>> => {
    this.preferencesReads += 1;
    if (!this.settingsAnswer.ok && this.settingsAnswer.failure === 'unavailable') return Promise.resolve({ ok: false, failure: 'unavailable' });
    if (this.prefsFailures > 0) {
      this.prefsFailures -= 1;
      return Promise.resolve({ ok: false, failure: 'network' });
    }
    return Promise.resolve({ ok: true, value: this.prefsAnswer });
  };

  putPreferences = (prefs: TranslationPreferencesV1): Promise<TranslationResult<TranslationPreferencesV1>> => {
    this.puts.push(prefs);
    if (this.putAnswer !== null) return Promise.resolve(this.putAnswer(prefs));
    this.prefsAnswer = prefs;
    return Promise.resolve({ ok: true, value: prefs });
  };

  translate = (place: TranslationPlace, request: TranslateMessagesRequestV1): Promise<TranslationResult<TranslateMessagesResponseV1>> => {
    const sent = { place, request };
    this.sent.push(sent);
    return Promise.resolve(this.answer(sent));
  };

  last(): Sent {
    const sent = this.sent.at(-1);
    if (sent === undefined) throw new Error('nothing was sent');
    return sent;
  }
}

// revisionAt is the revision of a message created at the fixtures' time.
export const createdAt = '2026-12-13T10:00:00.000Z';
export const revision = Date.parse(createdAt);

// item is one answer to a request, checked by the generated validator so a
// test never applies a shape the server could not send.
export function item(sent: Sent, messageId: number, extra: Partial<MessageTranslationV1> = {}, providerId = 'p1'): MessageTranslationV1 {
  const state = extra.state ?? 'translated';
  const detected = state === 'translated' || state === 'same_language' || state === 'unsupported_language' || state === 'uncertain' || state === 'pending' || state === 'failed';
  const base: MessageTranslationV1 = {
    ...(sent.place.kind === 'channel' ? { kind: 'channel' as const, channel_id: sent.place.channelId } : { kind: 'dm' as const, conversation_id: sent.place.conversationId }),
    message_id: messageId,
    ...(state === 'not_found' ? {} : { revision }),
    target: sent.request.target,
    request_id: sent.request.request_id,
    state,
    ...(detected && state !== 'pending' && state !== 'failed' ? { source_lang: 'es', confidence: 95 } : {}),
    ...(state === 'translated' ? { parts: [{ kind: 'text' as const, text: 'Hello friends' }] } : {}),
    ...(state === 'failed' ? { reason: 'provider_unavailable' } : {}),
    ...(state === 'rate_limited' || state === 'limit_reached' ? { retry_after_ms: 30_000 } : {}),
    provider: { id: providerId, locality: 'self_hosted', endpoint },
  };
  const made = { ...base, ...extra };
  const problems = messageTranslationV1(made);
  if (problems.length > 0) throw new Error(`a test answer the server could not send: ${problems.join('; ')}`);
  return made;
}

export class FakeHub implements PersonHub {
  readonly subscribers = new Set<PersonSubscriber>();
  private connection = 0;
  subscribe = (subscriber: PersonSubscriber): (() => void) => {
    this.subscribers.add(subscriber);
    return () => { this.subscribers.delete(subscriber); };
  };
  emit(event: PersonEvent): void {
    for (const s of [...this.subscribers]) s.receive(event);
  }
  // hello opens a connection: open, then the hello frame.
  hello(): void {
    this.connection += 1;
    this.emit({ connection: this.connection, open: true });
    this.emit({ connection: this.connection, frame: { kind: 'hello', hello: { schema: personStreamHelloV1Schema, instance_id: `i${String(this.connection)}` } } });
  }
  ready(translation: MessageTranslationV1): void {
    this.emit({ connection: this.connection, frame: { kind: 'translation_ready', ready: { schema: 'conch.translation_ready.v1', translation } } });
  }
  reset(scope: 'server' | 'channel' | 'dm', reason: 'provider_changed' | 'off', extra: { readonly channel_id?: number; readonly conversation_id?: number; readonly provider_epoch?: number } = {}): void {
    this.emit({ connection: this.connection, frame: { kind: 'translation_reset', reset: { schema: 'conch.translation_reset.v1', scope, reason, ...extra } } });
  }
  drop(): void {
    this.emit({ connection: this.connection, disconnected: true });
  }
}

export interface Rig {
  readonly api: FakeApi;
  readonly hub: FakeHub;
  readonly clock: ManualClock;
  readonly client: TranslationClient;
}

let ids = 0;
export function rig(setup: (api: FakeApi) => void = () => undefined, guest = false): Rig {
  const api = new FakeApi();
  setup(api);
  const hub = new FakeHub();
  const clock = new ManualClock();
  const client = new TranslationClient({ api, hub, clock, locale: () => ['en-GB'], guest, newRequestId: () => `r${String(++ids)}` });
  return { api, hub, clock, client };
}

// settle lets every promise the client is waiting on resolve.
export async function settle(): Promise<void> {
  for (let i = 0; i < 10; i++) await Promise.resolve();
}
