// One message's translation, as its row draws it (design §6.2-§6.4), in a
// channel or a direct conversation (issue #2838):
// the body to show in place of the original, the one-line indicator under it,
// the menu items, and what Copy text copies. With no provider, the switch
// off, a removed message, a typed payload or a file, it is nothing at all and
// the row is drawn exactly as before (ADR-002).
//
// The original is always shown on arrival; a translation never delays it
// (UX-06, UX-07). Reply and quote use the original whatever is shown.
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from 'react';
import type { MenuItem } from '../MessageMenu';
import type { MessageTranslationV1 } from '../schema/generated';
import { AboutTranslation, TranslationSettingsLink } from './About';
import { keyOf, placeKey, type Entry, type LocalFailure, type TranslationClient, type TranslationPlace } from './client';
import { useTranslationRow } from './context';
import { languageName } from './languages';
import { TranslationParts, partsText } from './parts';

export interface MessageTranslation {
  // The translated body, in place of the original; null shows the original.
  readonly body: ReactNode | null;
  // The language the shown original is in, when detected (lang on its wrapper).
  readonly originalLang: string | undefined;
  readonly indicator: ReactNode | null;
  readonly items: readonly MenuItem[];
  // What Copy text copies: the translation while it is shown.
  readonly shownText: string | null;
  // An explicit request's outcome, for the row's own polite status line.
  readonly announcement: string;
}

const none: MessageTranslation = { body: null, originalLang: undefined, indicator: null, items: [], shownText: null, announcement: '' };

// What a channel message and a direct message have in common here. A direct
// message has no typed payload.
export interface TranslatableMessage {
  readonly id: number;
  readonly author_id: number;
  readonly body: string;
  readonly created_at: string;
  readonly edited_at?: string;
  readonly removed?: boolean;
  readonly payload?: unknown;
}

// revisionOf is the message's revision as the server keys it:
// COALESCE(edited_at, created_at) in milliseconds (design §4.1).
export function revisionOf(message: TranslatableMessage): number {
  return Date.parse(message.edited_at ?? message.created_at);
}

// A message the reader may ask about: not removed, with text, and no typed
// payload at all (an approval, an admin action or a file: the server never
// sends one to the provider, so Translate would only ever fail).
function translatable(message: TranslatableMessage): boolean {
  return message.removed !== true && message.payload === undefined && message.body.trim() !== '';
}

function clockAt(ms: number): string {
  const at = new Date(ms);
  return `${String(at.getHours()).padStart(2, '0')}:${String(at.getMinutes()).padStart(2, '0')}`;
}

export function useMessageTranslation({ message, place: given, viewer, who, row, offered = true }: {
  readonly message: TranslatableMessage;
  readonly place: TranslationPlace;
  readonly viewer: number;
  // "ada's message, 21:38", for the names of the controls.
  readonly who: string;
  // The row, watched for being in or near the view in auto mode.
  readonly row: RefObject<HTMLElement | null>;
  // False where this message takes no translation now: nothing is asked or
  // shown, and an answer still on its way is dropped.
  readonly offered?: boolean;
}): MessageTranslation {
  // One place while it names the same conversation, whatever object the row
  // passes on each draw.
  const at = placeKey(given);
  const place = useMemo(() => given, [at, given.kind === 'channel' ? given.channel : '']);
  const key = keyOf(place, message.id);
  const state = useTranslationRow(at, key);
  const { client } = state;
  const revision = revisionOf(message);
  const can = client !== null && offered && state.enabled && translatable(message) && !state.off;
  const auto = can && state.auto && message.author_id !== viewer;
  const entry: Entry | undefined = state.entry;
  const current = entry !== undefined && entry.revision === revision ? entry : undefined;

  // An edit replaces the message (message-editing §7.1): a translation of the
  // old text is dropped, and asked again for in the mode it was asked in.
  const stale = entry !== undefined && entry.revision !== revision;
  const staleMode = stale ? entry.outstanding?.mode : undefined;
  const staleTarget = stale ? entry.outstanding?.target : undefined;
  useEffect(() => {
    if (client === null || !stale) return;
    client.forget(key);
    if (staleMode === 'explicit' && staleTarget !== undefined && message.removed !== true && offered) client.translate(place, message.id, revision, staleTarget);
  }, [client, stale, staleMode, staleTarget, key, place, message.id, message.removed, revision, offered]);

  // A removed message keeps nothing (design §4.3).
  useEffect(() => {
    if (client !== null && (message.removed === true || !offered)) client.forget(key);
  }, [client, message.removed, offered, key]);

  // Auto mode asks for rows in or near the view; without an observer (jsdom,
  // an old browser), for every row drawn.
  const generation = state.generation;
  useEffect(() => {
    if (client === null || !auto) return;
    const node = row.current;
    if (node === null || typeof IntersectionObserver !== 'function') {
      client.observe(place, message.id, revision);
      return;
    }
    const watch = new IntersectionObserver((seen) => {
      if (seen.some((s) => s.isIntersecting)) {
        client.observe(place, message.id, revision);
        watch.disconnect();
      }
    }, { rootMargin: '50% 0px' });
    watch.observe(node);
    return () => { watch.disconnect(); };
  }, [client, auto, place, message.id, revision, row, generation]);

  // Retry is offered once retry_after_ms has passed: this re-draws then.
  const answer = current?.answer ?? null;
  const local = current?.local ?? null;
  const waitMs = local !== null ? local.retryAfterMs : answer?.retry_after_ms;
  const retryAt = waitMs === undefined || waitMs === 0 || current === undefined ? 0 : current.answeredAt + waitMs;
  const [, redraw] = useState(0);
  useEffect(() => {
    if (client === null || retryAt === 0) return;
    const wait = retryAt - client.now();
    if (wait <= 0) return;
    return client.setTimer(() => { redraw((n) => n + 1); }, wait + 50);
  }, [client, retryAt]);

  if (client === null || !can) return none;

  const explicit = current?.outstanding?.mode === 'explicit';
  const translated = answer?.state === 'translated' && answer.parts !== undefined ? answer : null;
  // Asked and not yet answered: "Translating…", unless a translation is
  // already shown, which stays until the new one replaces it.
  const pending = current !== undefined && current.outstanding !== null && !current.outstanding.settled && translated === null;
  const showing = translated !== null && current?.original !== true;
  const sourceName = answer?.source_lang === undefined ? null : languageName(answer.source_lang);

  const translate = () => { client.translate(place, message.id, revision); };
  const translateTo = () => { client.chooseLanguage(place, message.id, revision); };
  const retry = () => { client.translate(place, message.id, revision, current?.outstanding?.target, true); };

  let body: ReactNode | null = null;
  if (showing) {
    // The group's name says it is a translation; it is not text of the
    // body, so selecting and copying the message copies only the message.
    body = (
      <div className="translated-body" role="group" aria-label={sourceName === null ? 'Translated' : `Translated from ${sourceName}`} lang={translated.target} dir="auto">
        <TranslationParts parts={translated.parts ?? []} />
      </div>
    );
  }

  const indicator = local !== null && !pending && translated === null
    ? localLine(local, who, retryAt <= client.now(), retry)
    : indicatorFor({ answer, translated, showing, pending, explicit, sourceName, who, retryReady: retryAt <= client.now(), client, entryKey: key, translateTo, retry });

  const items: MenuItem[] = [];
  if (translated !== null) {
    items.push(showing
      ? { key: 'translation-original', label: 'Show original', onSelect: () => { client.showOriginal(key, true); } }
      : { key: 'translation-show', label: 'Show translation', onSelect: () => { client.showOriginal(key, false); } });
  } else if (!pending) {
    items.push({ key: 'translate', label: 'Translate', onSelect: translate });
  }
  items.push({ key: 'translate-to', label: 'Translate to…', onSelect: translateTo });

  return {
    body,
    originalLang: !showing ? answer?.source_lang : undefined,
    indicator,
    items,
    shownText: showing ? partsText(translated.parts ?? []) : null,
    announcement: state.announcement,
  };
}

// useTranslationSwap calls keep when the shown text, or the line under it,
// changes, and so the row's height: after the DOM changed and before it is
// painted, so that the conversation can hold the reader's place.
export function useTranslationSwap(translation: MessageTranslation, keep: (() => void) | null): void {
  const swapped = `${translation.body === null ? 'o' : 't'}|${translation.indicator === null ? '' : 'i'}`;
  const last = useRef(swapped);
  useLayoutEffect(() => {
    if (last.current === swapped) return;
    last.current = swapped;
    keep?.();
  }, [swapped, keep]);
}

// localLine is an explicit request that got no answer at all (UX-23): the
// server refused it whole, or neither it nor the network answered.
function localLine(local: LocalFailure, who: string, retryReady: boolean, retry: () => void): ReactNode {
  if (local.kind === 'own_sign_in') {
    return <p className="translation-line problem">Translating needs your own sign-in. Sign in as yourself to translate.</p>;
  }
  return (
    <p className="translation-line problem">
      <span className="translation-what">{local.kind === 'rate_limited' ? 'Too many translations right now' : "Couldn't translate"}</span>
      <span aria-hidden="true"> · </span>
      <button type="button" className="link-button" aria-label={`Retry translating ${who}`} disabled={!retryReady} onClick={retry}>Retry</button>
    </p>
  );
}

function indicatorFor({ answer, translated, showing, pending, explicit, sourceName, who, retryReady, client, entryKey, translateTo, retry }: {
  readonly answer: MessageTranslationV1 | null;
  readonly translated: MessageTranslationV1 | null;
  readonly showing: boolean;
  readonly pending: boolean;
  readonly explicit: boolean;
  readonly sourceName: string | null;
  readonly who: string;
  readonly retryReady: boolean;
  readonly client: TranslationClient;
  readonly entryKey: ReturnType<typeof keyOf>;
  readonly translateTo: () => void;
  readonly retry: () => void;
}): ReactNode | null {
  if (pending) return <p className="translation-line pending">Translating…</p>;
  if (translated !== null) {
    return showing ? (
      <p className="translation-line translated">
        <span className="translation-what">{sourceName === null ? 'Translated' : `Translated from ${sourceName}`}</span>
        <AboutTranslation />
        <button type="button" className="link-button" aria-label={`Show original of ${who}`} onClick={() => { client.showOriginal(entryKey, true); }}>Show original</button>
      </p>
    ) : (
      <p className="translation-line translated">
        <span className="translation-what">{sourceName ?? 'Original'}</span>
        <AboutTranslation />
        <button type="button" className="link-button" aria-label={`Show translation of ${who}`} onClick={() => { client.showOriginal(entryKey, false); }}>Show translation</button>
      </p>
    );
  }
  // Auto mode leaves every other outcome as written, with no indicator: the
  // banner speaks for failures once per conversation.
  if (answer === null || !explicit) return null;
  switch (answer.state) {
    case 'same_language':
      return (
        <p className="translation-line">
          <span className="translation-what">Looks like it&apos;s already in {languageName(answer.target)}</span>
          <span aria-hidden="true"> · </span>
          <button type="button" className="link-button" aria-label={`Translate ${who} to another language`} onClick={translateTo}>Translate to…</button>
        </p>
      );
    case 'failed':
    case 'rate_limited':
      return (
        <p className="translation-line problem">
          <span className="translation-what">{answer.state === 'rate_limited' ? 'Too many translations right now' : "Couldn't translate"}</span>
          <span aria-hidden="true"> · </span>
          <button type="button" className="link-button" aria-label={`Retry translating ${who}`} disabled={!retryReady} onClick={retry}>Retry</button>
        </p>
      );
    case 'unsupported_language':
      return <p className="translation-line">{sourceName === null ? "Can't translate from this language" : `Can't translate from ${sourceName}`}</p>;
    case 'not_translatable':
      // Over the server's size cap, or a kind of message that is never sent.
      return <p className="translation-line">Can&apos;t translate this message</p>;
    case 'no_text':
      return <p className="translation-line">There&apos;s no text to translate</p>;
    case 'limit_reached':
      return <p className="translation-line">Translation limit reached, resets at {clockAt(client.now() + (answer.retry_after_ms ?? 0))}</p>;
    case 'remote_not_allowed':
      return (
        <p className="translation-line refused">
          <span>Translation for private conversations isn&apos;t enabled here</span>
          <TranslationSettingsLink />
        </p>
      );
    default:
      // uncertain (explicit bypasses it), not_found (the view is cleared),
      // translation_off (said once in the conversation), pending.
      return null;
  }
}
