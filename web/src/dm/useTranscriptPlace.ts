// Where the reader is in a DM's log, kept when the log or what is in it
// changes size (issue #3781), as a channel's log does (Conversation.tsx).
//
// Input: the log, whether it is drawn, and its oldest message. It owns the
// log's scroll position in two cases. The log gets another height or width (a
// notice, a longer draft, the voice panel, the window) or a row does (a
// translation, issue #2838): a reader at the newest message stays there, one
// reading back keeps the message at the top of the view. Older messages are put
// above: the reader keeps that message too. A new message is the transcript's
// own effect.
import { useEffect, useLayoutEffect, useRef, type RefObject } from 'react';

// How close to the bottom still counts as being at it, in pixels.
const nearEnd = 24;

interface Place {
  readonly end: boolean;
  // The message at the top of the view, and how far below the log's top.
  readonly row: Element | null;
  readonly offset: number;
}

function placeOf(log: HTMLElement): Place {
  const top = log.getBoundingClientRect().top;
  const row = Array.from(log.querySelectorAll('ol > .dm-message')).find((el) => el.getBoundingClientRect().bottom > top) ?? null;
  return {
    end: log.scrollHeight - log.clientHeight - log.scrollTop <= nearEnd,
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

export function useTranscriptPlace(log: RefObject<HTMLElement | null>, shown: boolean, oldest: number | undefined): void {
  const place = useRef<Place>({ end: true, row: null, offset: 0 });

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
    const note = () => {
      // A new size can move the scroll itself, and says so before the observer
      // runs: that is not the reader's move, nor is a hidden log being at 0.
      if (sizesOf(el) === settled) place.current = placeOf(el);
    };
    const watch = new ResizeObserver(() => {
      if (el.clientHeight === 0) return;
      if (el.contains(document.activeElement?.closest('.message-editor:has(.edit-conflict)') ?? null)) { settled = sizesOf(el); note(); return; }
      if (place.current.end) el.scrollTop = el.scrollHeight;
      else putRowBack(el, place.current);
      settled = sizesOf(el);
      note();
    });
    el.addEventListener('scroll', note, { passive: true });
    watch.observe(el);
    watch.observe(list);
    return () => {
      el.removeEventListener('scroll', note);
      watch.disconnect();
    };
  }, [log, shown]);
}
