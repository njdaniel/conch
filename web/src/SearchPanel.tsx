import { busyButton } from './busyButton';
import { dismissOnEscape, focusWasLost, useRemovedFocus } from './pageModal';
import { useTombstones } from './Moderation';
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import * as api from './api';
import { channelMoved, channelRef } from './channelTarget';
import { Message } from './Conversation';
import type { MessageV2 } from './schema/message';
import type { LiveStatus, Person } from './useLiveChannel';

interface Context {
  readonly id: number;
  readonly messages: readonly MessageV2[];
  readonly error: boolean;
}

interface SearchPage {
  readonly words: string;
  readonly before?: number | undefined;
}

export function SearchPanel({ channelId, channel, live, people, nets, viewer, onClose, onMissing, onUnauthorized }: {
  readonly channelId: number;
  readonly channel: string;
  readonly live: LiveStatus;
  readonly people: ReadonlyMap<number, Person>;
  readonly nets: ReadonlyMap<number, string>;
  readonly viewer: number;
  readonly onClose: () => void;
  readonly onMissing: (channel: number) => void;
  readonly onUnauthorized?: () => void;
}) {
  const { removed, safe } = useTombstones(channelId);
  const safeNow = useRef(safe);
  safeNow.current = safe;
  useEffect(() => {
    setResults((old) => old.map((m) => removed.get(m.id) ?? m));
    setContext((old) => old === null ? null : { ...old, messages: old.messages.map((m) => removed.get(m.id) ?? m) });
  }, [removed]);
  const [draft, setDraft] = useState('');
  const [query, setQuery] = useState('');
  const [results, setResults] = useState<readonly MessageV2[]>([]);
  const [lastPageCount, setLastPageCount] = useState<number | null>(null);
  const [nextBefore, setNextBefore] = useState<number | undefined>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(false);
  const [context, setContext] = useState<Context | null>(null);
  const request = useRef(0);
  const contextRequest = useRef(0);
  const previousLive = useRef(live);
  const resultView = useRef<HTMLDivElement>(null);
  const contextView = useRef<HTMLDivElement>(null);
  const returnTo = useRef<number | null>(null);
  const contextEntry = useRef(false);
  const restoreResult = useRef(false);
  const older = useRef<HTMLButtonElement>(null);
  const pageStatus = useRef<HTMLParagraphElement>(null);
  const restorePage = useRemovedFocus(() => pageStatus.current?.focus({ preventScroll: true }));
  const closeContext = useCallback(() => {
    contextRequest.current++;
    restoreResult.current = contextView.current !== null && focusWasLost(contextView.current);
    setContext(null);
  }, []);

  const attempted = useRef<SearchPage | null>(null);
  const search = useCallback(async (words: string, before?: number) => {
    const current = ++request.current;
    attempted.current = { words, before };
    setBusy(true);
    setError(false);
    if (before === undefined) {
      setNextBefore(undefined);
      setLastPageCount(null);
    }
    const result = await api.searchMessages(channelRef(channel, channelId), words, before);
    if (current !== request.current) return;
    setBusy(false);
    if (!result.ok) {
      if (result.failure === 'unauthorized') {
        setResults([]);
        setNextBefore(undefined);
        closeContext();
        onUnauthorized?.();
        return;
      }
      setError(true);
      if (before === undefined) setResults([]);
      if (channelMoved(result.code)) {
        setResults([]);
        setNextBefore(undefined);
        closeContext();
        onMissing(channelId);
      }
      return;
    }
    // A reconnect refreshes completed searches from the first page. If a
    // page is pending or failed, it retries that page instead.
    attempted.current = { words };
    setQuery(words);
    setResults((previous) => {
      const combined = before === undefined ? result.value.messages.map(safeNow.current) : [...previous, ...result.value.messages.map(safeNow.current)];
      return [...new Map(combined.map((message) => [message.id, message])).values()].sort((a, b) => b.id - a.id);
    });
    if (before !== undefined && result.value.next_before === undefined) {
      const added = new Set(result.value.messages.filter((message) => message.id < before).map((message) => message.id));
      setLastPageCount(added.size);
    }
    setNextBefore(result.value.next_before);
  }, [channel, channelId, onMissing, onUnauthorized, closeContext]);

  useEffect(() => {
    const reconnect = previousLive.current !== 'open' && live === 'open';
    if (previousLive.current === 'open' && live !== 'open') {
      request.current++;
      closeContext();
      setBusy(false);
    }
    previousLive.current = live;
    const page = attempted.current;
    if (reconnect && page !== null) void search(page.words, page.before);
  }, [live, search, closeContext]);

  useLayoutEffect(() => {
    const view = contextView.current;
    if (context === null || view === null) return;
    const entering = contextEntry.current;
    contextEntry.current = false;
    if (!entering && document.activeElement !== view) return;
    if (entering && !focusWasLost(resultView.current)) return;
    const target = view.querySelector<HTMLElement>(`[data-message-id="${String(context.id)}"]`);
    if (target === null) {
      if (context.error) view.querySelector('button')?.focus();
      else view.focus({ preventScroll: true });
      return;
    }
    target.scrollIntoView({ block: 'center' });
    target.focus({ preventScroll: true });
  }, [context]);

  useLayoutEffect(() => {
    if (context !== null || returnTo.current === null) return;
    const id = returnTo.current;
    returnTo.current = null;
    const restore = restoreResult.current;
    restoreResult.current = false;
    if (!restore || !focusWasLost(contextView.current)) return;
    const result = resultView.current?.querySelector<HTMLElement>(`[data-message-id="${String(id)}"]`);
    (result?.querySelector<HTMLElement>('.search-open') ?? result ?? resultView.current?.querySelector('input'))?.focus();
  }, [context]);

  async function openContext(id: number) {
    const current = ++contextRequest.current;
    returnTo.current = id;
    contextEntry.current = true;
    setContext({ id, messages: [], error: false });
    const target = channelRef(channel, channelId);
    const [before, after] = await Promise.all([api.loadMessages(target, id), api.loadMessagesAfter(target, id - 1)]);
    if (current !== contextRequest.current) return;
    if (!before.ok || !after.ok) {
      const unauthorized = (!before.ok && before.failure === 'unauthorized') || (!after.ok && after.failure === 'unauthorized');
      const missing = (!before.ok && channelMoved(before.code)) || (!after.ok && channelMoved(after.code));
      if (unauthorized || missing) {
        setResults([]);
        setNextBefore(undefined);
        closeContext();
        if (unauthorized) onUnauthorized?.();
        else onMissing(channelId);
        return;
      }
      setContext({ id, messages: [], error: true });
      return;
    }
    const messages = [...new Map([...before.value, ...after.value].map((message) => [message.id, message])).values()].sort((a, b) => a.id - b.id);
    setContext({ id, messages: messages.map(safeNow.current), error: false });
  }

  const messageProps = { channel, people, nets, viewer, sent: false, cont: false, onUnauthorized };
  return (
    <section className="search-panel" aria-label={`Search #${channel}`} onKeyDown={(event) => {
      dismissOnEscape(event, context === null ? onClose : closeContext);
    }}>
      <header className="conv-head">
        <h2>Search #{channel}</h2>
        <button type="button" onClick={onClose}>Close search</button>
      </header>
      <div ref={resultView} className="search-results-view" hidden={context !== null}>
        <form className="search-form" onSubmit={(event) => {
          event.preventDefault();
          const words = draft.trim();
          if (words === '') return;
          closeContext();
          void search(words);
        }}>
          <label htmlFor="channel-search">Messages in #{channel}</label>
          <div className="search-query">
            <input id="channel-search" type="search" autoFocus value={draft} onChange={(event) => {
              setDraft(event.target.value);
            }} />
            <button type="submit" disabled={draft.trim() === ''}>Search</button>
          </div>
        </form>
        {live === 'reconnecting' ? <p className="stale banner">Reconnecting; search results may be out of date.</p> : null}
        {busy ? <p role="status">Searching…</p> : null}
        {error ? (
          <div className="banner problem" role="alert">
            <p>Cannot search this channel.</p>
            <button type="button" onClick={(event) => {
              const page = attempted.current;
              if (page === null) return;
              if (page.before !== undefined && document.activeElement === event.currentTarget) older.current?.focus({ preventScroll: true });
              void search(page.words, page.before);
            }}>Try again</button>
          </div>
        ) : null}
        {!busy && !error && query !== '' && results.length === 0 ? <p role="status">No messages match “{query}”.</p> : null}
        {results.length === 0 ? null : (
          <div className="log search-results">
            <p className="hint">Newest matches first</p>
            <ol className="messages" aria-label="Search results">
              {results.map((message) => <Message key={message.id} message={message} {...messageProps} inSearch onOpen={(id) => {
                void openContext(id);
              }} />)}
            </ol>
          </div>
        )}
        <div className="search-page-end" {...restorePage}>
          {nextBefore !== undefined ? (
            <button ref={older} type="button" {...busyButton(busy)} onClick={() => {
              if (!busy) void search(query, nextBefore);
            }}>Load older results</button>
          ) : lastPageCount === null ? null : (
            <p ref={pageStatus} role="status" tabIndex={-1}>
              {lastPageCount === 0 ? 'No more results.' : lastPageCount === 1 ? '1 older result loaded.' : `${String(lastPageCount)} older results loaded.`}
            </p>
          )}
        </div>
      </div>
      {context === null ? null : (
        <div ref={contextView} className="search-context" tabIndex={-1}>
          <button type="button" onClick={closeContext}>Back to results</button>
          <h3>Context around message #{context.id}</h3>
          {context.error ? <p role="alert">Cannot load message context.</p> : null}
          {!context.error && context.messages.length === 0 ? <p role="status">Loading context…</p> : null}
          <div className="log">
            <ol className="messages" aria-label="Message context">
              {context.messages.map((message) => <Message key={message.id} message={message} {...messageProps} inSearch />)}
            </ol>
          </div>
        </div>
      )}
    </section>
  );
}
