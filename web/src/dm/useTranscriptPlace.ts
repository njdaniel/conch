// Where the reader is in a DM's log, kept when the log or what is in it
// changes size (issue #3781), as a channel's log does (Conversation.tsx).
//
// Input: the log, whether it is drawn, and its oldest message. Output: a way to
// its newest message. It owns the log's scroll position in two more cases. The log gets another height or width (a
// notice, a longer draft, the voice panel, the window) or a row does (a
// translation, issue #2838): a reader at the newest message stays there, one
// reading back keeps the message at the top of the view. Older messages are put
// above: the reader keeps that message too. A new message is brought into view
// for one at the newest message, and for one who has sent it, which is for the
// transcript to say. Whether a reader is still at the newest
// message, also while the wheel is about to take them away, is wheelAhead.ts's
// to say, as in a channel (issue #3867).
import { useCallback, useEffect, useLayoutEffect, useRef, type RefObject } from 'react';
import { endOfLog, nearBottom, useWheelAhead } from '../wheelAhead';

interface Place {
  // The log's end, for a reader who is at it; null for one reading back.
  readonly end: number | null;
  // The message at the top of the view, and how far below the log's top.
  readonly row: Element | null;
  readonly offset: number;
}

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

export function useTranscriptPlace(log: RefObject<HTMLElement | null>, shown: boolean, oldest: number | undefined): (own: boolean) => void {
  const place = useRef<Place>({ end: 0, row: null, offset: 0 });
  const wheel = useWheelAhead();

  // Before it is painted, so the log does not jump and come back.
  useLayoutEffect(() => {
    if (log.current !== null) putRowBack(log.current, place.current);
  }, [log, oldest]);

  // Browsers without a ResizeObserver, and jsdom, keep the scroll as it is.
  useEffect(() => {
    const el = log.current;
    const list = el?.querySelector('ol') ?? null;
    if (!shown || el === null || list === null || typeof ResizeObserver !== 'function') return;
    // A log drawn anew opens at its end.
    place.current = { end: 0, row: null, offset: 0 };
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
      if (sizesOf(el) === settled) place.current = placeOf(el);
      else noteEnd();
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
      const { end } = place.current;
      const resume = () => {
        el.scrollTop = el.scrollHeight;
        place.current = placeOf(el);
      };
      if (end === null) putRowBack(el, place.current);
      else if (fresh || wheel.follows(el, end, resume)) el.scrollTop = el.scrollHeight;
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
  }, [log, shown, wheel]);

  return useCallback((own: boolean) => {
    const el = log.current;
    if (el === null || typeof el.scrollTo !== 'function') return;
    const go = () => {
      el.scrollTo({ top: el.scrollHeight });
      // Noted here: the scroll event can come after the observer has run.
      if (el.clientHeight > 0) place.current = placeOf(el);
    };
    const { end } = place.current;
    if (!own && (end === null || !wheel.follows(el, end, go))) return;
    wheel.forget();
    go();
  }, [log, wheel]);
}
