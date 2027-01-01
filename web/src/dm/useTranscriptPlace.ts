// Where the reader is in a DM's log, kept when the log or what is in it
// changes size (issue #3781), as a channel's log does (Conversation.tsx).
//
// Input: the log and what holds it, whether it is drawn, its oldest and its
// newest message. Output: two ways to the newest message (one for a new
// message, one for the reader's own wish), how many messages wait below the
// view, the last one the reader has been at the end with, and what notes a
// click. It owns the log's scroll position. The log gets another height or width (a
// notice, a longer draft, the voice panel, the window) or a row does (a
// translation, issue #2838): a reader at the newest message stays there, one
// reading back keeps the message at the top of the view. Older messages are put
// above: the reader keeps that message too. A new message is brought into view
// for one at the newest message, and for one who has sent it, which is for the
// transcript to say. Everybody else is told how many there are, with a
// channel's cue, and only reaching the end makes them read (issue #3878).
// Whether a reader is still at the newest
// message, also while the wheel is about to take them away, is wheelAhead.ts's
// to say, as in a channel (issue #3867).
import { useCallback, useEffect, useLayoutEffect, useRef, type RefObject } from 'react';
import { clickHoldsView, messagesBelow, toNewest, useClickedRow, useNewer } from '../toLatest';
import { endOfLog, nearBottom, useWheelAhead } from '../wheelAhead';

interface Place {
  // The log's end, for a reader who is at it; null for one reading back.
  readonly end: number | null;
  // The message at the top of the view, and how far below the log's top.
  readonly row: Element | null;
  readonly offset: number;
}

// The messages of the conversation: a send under way is not one yet.
const rowsOf = (log: HTMLElement) => log.querySelectorAll<HTMLElement>('ol > [data-message]');
const newestEnd = (log: HTMLElement) => Array.from(rowsOf(log)).at(-1)?.getBoundingClientRect().bottom ?? null;
const editing = (row: HTMLElement) => row.querySelector('.message-editor') !== null;

function placeOf(log: HTMLElement): Place {
  const top = log.getBoundingClientRect().top;
  const row = Array.from(log.querySelectorAll('ol > .dm-message')).find((el) => el.getBoundingClientRect().bottom > top) ?? null;
  return {
    end: endOfLog(log) - log.scrollTop <= nearBottom ? endOfLog(log) : null,
    row,
    offset: row === null ? 0 : row.getBoundingClientRect().top - top,
  };
}

function putRowBack(log: HTMLElement, { row, offset }: Place) {
  if (row?.isConnected !== true) return;
  const shift = row.getBoundingClientRect().top - log.getBoundingClientRect().top - offset;
  if (shift !== 0) log.scrollTop += shift;
}

const sizesOf = (log: HTMLElement) => [log.offsetWidth, log.clientHeight, log.querySelector<HTMLElement>('ol')?.offsetHeight].join();

export interface TranscriptPlace {
  // A new message has come, and whether it was sent here.
  readonly arrived: (own: boolean) => void;
  // To the newest message, by the cue.
  readonly jump: () => void;
  // How many messages the cue counts; 0 while it is not shown.
  readonly newer: number;
  // Before a click in this message does its work.
  readonly clicked: (row: HTMLElement | null) => void;
}

export function useTranscriptPlace({ log, feed, shown, oldest, newest, onReached }: {
  readonly log: RefObject<HTMLElement | null>;
  readonly feed: RefObject<HTMLElement | null>;
  readonly shown: boolean;
  readonly oldest: number | undefined;
  readonly newest: number | undefined;
  // The reader is at the end of the log, with this as its newest message; 0
  // with none.
  readonly onReached: (newest: number) => void;
}): TranscriptPlace {
  const place = useRef<Place>({ end: 0, row: null, offset: 0 });
  const wheel = useWheelAhead();
  const [click, noteClick] = useClickedRow();
  // An editor scrolls itself into view: its growth is no newer message.
  const countNewer = useCallback((el: HTMLElement) => place.current.end !== null ? 0
    : messagesBelow(el, rowsOf(el), (row) => editing(row) ? null : row.getBoundingClientRect().bottom), []);
  const [newer, updateNewer] = useNewer(log, feed, countNewer);
  const reached = useRef(() => {});
  useLayoutEffect(() => {
    reached.current = () => { onReached(newest ?? 0); };
  }, [newest, onReached]);
  // Where the reader is now, at a size of the log that has settled.
  const settle = useCallback((el: HTMLElement) => {
    place.current = placeOf(el);
    if (place.current.end !== null) reached.current();
    updateNewer(el);
  }, [updateNewer]);
  const end = useCallback((el: HTMLElement) => {
    if (typeof el.scrollTo === 'function') el.scrollTo({ top: el.scrollHeight });
    // Noted here: the scroll event can come after the observer has run.
    if (el.clientHeight > 0) settle(el);
    // Hidden, or without a size: it is at its end when it is drawn.
    else reached.current();
  }, [settle]);

  // A log drawn anew opens at its end.
  useLayoutEffect(() => {
    place.current = { end: 0, row: null, offset: 0 };
  }, [shown]);

  // Before it is painted, so the log does not jump and come back.
  useLayoutEffect(() => {
    if (log.current !== null) putRowBack(log.current, place.current);
  }, [log, oldest]);

  // Browsers without a ResizeObserver, and jsdom, keep the scroll as it is.
  useEffect(() => {
    const el = log.current;
    const list = el?.querySelector('ol') ?? null;
    if (!shown || el === null || list === null || typeof ResizeObserver !== 'function') return;
    let settled = sizesOf(el);
    // Just drawn, or hidden until now: where the scroll is then is not the
    // reader's doing.
    let fresh = true;
    // The log or its rows can get another size more than once before the
    // observer runs, and the browser moves the scroll to the nearest end there
    // was in between. A scroll further up than that is the reader's own (issue
    // #3809).
    const noteEnd = () => {
      const { end } = place.current;
      if (end !== null) place.current = { ...place.current, end: Math.min(end, endOfLog(el)) };
    };
    const note = () => {
      // A new size can move the scroll itself, and says so before the observer
      // runs: that is not the reader's move, nor is a hidden log being at 0.
      if (sizesOf(el) === settled) settle(el);
      else if (place.current.end !== null) noteEnd();
      // Reading back, a scroll is the reader's also while the size changes, as
      // it does when the cue comes: Firefox moves the log only after the wheel
      // was told. All the browser does then is to take it to a nearer end.
      else if (!fresh && el.clientHeight > 0 && endOfLog(el) - el.scrollTop > 1) place.current = { ...placeOf(el), end: null };
    };
    const watch = new ResizeObserver(() => {
      if (el.clientHeight === 0) {
        fresh = true;
        return;
      }
      // The warning that an edit would replace newer text is in view with its
      // buttons (EditConflict.tsx): it stays where it was put (issue #3873).
      if (el.contains(document.activeElement?.closest('.message-editor:has(.edit-conflict)') ?? null)) {
        fresh = false;
        settled = sizesOf(el);
        note();
        return;
      }
      const { end: last } = place.current;
      if (last === null) putRowBack(el, place.current);
      else if (fresh || wheel.follows(el, last, () => { end(el); })) {
        // A message that a click has just made too tall to show its start at
        // the end stays where it was, as in a channel. An editor doesn't: its
        // buttons are at its end.
        const held = !fresh && clickHoldsView(el, click.current, (id) => {
          const row = Array.from(rowsOf(el)).find(({ dataset }) => dataset.message === id);
          return row === undefined || editing(row) ? null : row;
        }, endOfLog(el) - el.scrollTop);
        if (!held) el.scrollTop = el.scrollHeight;
      }
      fresh = false;
      settled = sizesOf(el);
      note();
    });
    const turned = (event: WheelEvent) => { wheel.turned(event, el, () => place.current.end); };
    el.addEventListener('wheel', turned, { passive: true });
    el.addEventListener('scroll', note, { passive: true });
    watch.observe(el);
    watch.observe(list);
    const changes = new MutationObserver(noteEnd);
    changes.observe(list, { childList: true, subtree: true, characterData: true });
    return () => {
      changes.disconnect();
      el.removeEventListener('wheel', turned);
      el.removeEventListener('scroll', note);
      watch.disconnect();
    };
  }, [click, end, log, settle, shown, wheel]);

  const arrived = useCallback((own: boolean) => {
    const el = log.current;
    if (el === null) return;
    const { end: last } = place.current;
    if (!own && (last === null || !wheel.follows(el, last, () => { end(el); }))) {
      updateNewer(el);
      return;
    }
    wheel.forget();
    end(el);
  }, [end, log, updateNewer, wheel]);

  const jump = useCallback(() => {
    const el = log.current;
    if (el === null) return;
    wheel.forget();
    toNewest(el, newestEnd);
    settle(el);
  }, [log, settle, wheel]);

  return { arrived, jump, newer, clicked: useCallback((row) => { noteClick(row, row?.dataset.message); }, [noteClick]) };
}
