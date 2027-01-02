// The page's translation client in React (issue #2837): TranslationProvider
// makes one client per signed-in person, starts it when whoami says the
// server offers translation (capabilities.translation), and draws what belongs to
// the page rather than to one message: the disclosure and language sheets and
// the polite live region an explicit request's outcome is said in. Rows read
// it with useTranslation; with no provider, or outside a provider, every hook
// says "nothing to draw".
import { createContext, useContext, useEffect, useMemo, useRef, useSyncExternalStore, type ReactNode } from 'react';
import type { PersonHub } from '../state/personHub';
import { translationApi, type TranslationApi } from './api';
import { TranslationClient, type Clock, type Entry, type MessageKey, type PlaceKey, type TranslationSnapshot } from './client';
import { uiLocales } from './languages';
import { TranslationSheets } from './Sheets';

const TranslationContext = createContext<TranslationClient | null>(null);

const browserClock: Clock = {
  now: () => Date.now(),
  setTimeout: (run, ms) => window.setTimeout(run, ms),
  clearTimeout: (handle) => { window.clearTimeout(handle as number); },
};

export function TranslationProvider({
  children,
  hub,
  api = translationApi,
  guest = false,
  clock = browserClock,
  onUnauthorized,
  client: given,
  available = true,
}: {
  readonly children: ReactNode;
  readonly hub?: PersonHub;
  readonly api?: TranslationApi;
  readonly guest?: boolean;
  readonly clock?: Clock;
  readonly onUnauthorized?: () => void;
  // A test's own client.
  readonly client?: TranslationClient;
  // whoami's capabilities.translation: a provider configured and the switch
  // on. Without it nothing is asked; a new client starts when it turns on.
  readonly available?: boolean;
}) {
  const client = useMemo(
    () => given ?? new TranslationClient({ api, ...(hub === undefined ? {} : { hub }), clock, locale: uiLocales, guest, ...(onUnauthorized === undefined ? {} : { onUnauthorized }) }),
    // One client while translation is offered: the page keys the provider by
    // person, and a change of availability makes a fresh one.
    [given, available],
  );
  useEffect(() => {
    if (given !== undefined || !available) return;
    void client.start();
    return () => { client.stop(); };
  }, [client, given, available]);
  return (
    <TranslationContext.Provider value={client}>
      {children}
      <TranslationSheets client={client} />
    </TranslationContext.Provider>
  );
}

const nothing: TranslationSnapshot = {
  status: 'unavailable',
  settings: null,
  prefs: null,
  entries: new Map(),
  off: new Set(),
  banner: new Set(),
  sheet: null,
  announcement: null,
  generation: 0,
};

const noSubscribe = () => () => undefined;

export function useTranslationClient(): TranslationClient | null {
  return useContext(TranslationContext);
}

// useTranslation is the client and its snapshot; outside a provider, none.
export function useTranslation(): { readonly client: TranslationClient | null; readonly snapshot: TranslationSnapshot } {
  const client = useContext(TranslationContext);
  const snapshot = useSyncExternalStore(client?.subscribe ?? noSubscribe, client?.getSnapshot ?? (() => nothing), () => nothing);
  return { client, snapshot };
}

// useTranslationOffered is whether this page translates at all: a provider,
// and the server's switch on.
export function useTranslationOffered(): boolean {
  const client = useContext(TranslationContext);
  const read = () => client?.enabled ?? false;
  return useSyncExternalStore(client?.subscribe ?? noSubscribe, read, read);
}

// What one message's row reads (design §6.2): only this, so a change to
// another message's entry draws no other row again.
export interface TranslationRow {
  readonly client: TranslationClient | null;
  readonly enabled: boolean;
  // The message's place answered translation_off.
  readonly off: boolean;
  readonly auto: boolean;
  readonly entry: Entry | undefined;
  readonly generation: number;
  // The outcome to say in the row's status line, when it is this row's.
  readonly announcement: string;
}

const emptyRow: TranslationRow = { client: null, enabled: false, off: false, auto: false, entry: undefined, generation: 0, announcement: '' };

function sameRow(a: TranslationRow, b: TranslationRow): boolean {
  return a.client === b.client && a.enabled === b.enabled && a.off === b.off && a.auto === b.auto
    && a.entry === b.entry && a.generation === b.generation && a.announcement === b.announcement;
}

// useTranslationRow subscribes a row to its own message: a selector over the
// snapshot that hands back the same object while nothing it reads changed.
export function useTranslationRow(place: PlaceKey, key: MessageKey): TranslationRow {
  const client = useContext(TranslationContext);
  const cache = useRef<{ readonly snapshot: TranslationSnapshot; readonly row: TranslationRow } | null>(null);
  const read = (): TranslationRow => {
    if (client === null) return emptyRow;
    const snapshot = client.getSnapshot();
    const held = cache.current;
    if (held?.snapshot === snapshot && held.row.client === client && held.row.entry === snapshot.entries.get(key)) return held.row;
    const next: TranslationRow = {
      client,
      enabled: client.enabled,
      off: snapshot.off.has(place),
      auto: client.autoOn(place),
      entry: snapshot.entries.get(key),
      generation: snapshot.generation,
      announcement: snapshot.announcement?.key === key ? snapshot.announcement.line : '',
    };
    const row = held !== null && sameRow(held.row, next) ? held.row : next;
    cache.current = { snapshot, row };
    return row;
  };
  return useSyncExternalStore(client?.subscribe ?? noSubscribe, read, read);
}
