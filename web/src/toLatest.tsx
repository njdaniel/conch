// The way back to the newest message for somebody who reads further up, in a
// channel and, since issue #3878, in a direct message: the cue under the log,
// what it counts and where it goes. Also the row a click has just made taller,
// which a log at its end doesn't push out of view (issue #3848).
//
// Input: the log and its messages' rows. Output: the cue and how many messages
// it counts. It owns that count, the focus handoff and the note of the last
// click. The log owns its scroll position and whether it follows its end.
import { useCallback, useEffect, useRef, useState, type RefObject } from 'react';

// How many messages start below the view, or 1 if the newest has started and
// ends below it: endOfNewest says where on screen it ends, or null for one that
// doesn't count. The rows are in document order, so a binary search finds the
// first one.
export function messagesBelow(log: HTMLElement, rows: NodeListOf<HTMLElement>, endOfNewest: (newest: HTMLElement) => number | null): number {
  const bottom = log.getBoundingClientRect().top + log.clientTop + log.clientHeight;
  let lo = 0;
  let hi = rows.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if ((rows[mid]?.getBoundingClientRect().top ?? 0) < bottom) lo = mid + 1;
    else hi = mid;
  }
  const below = rows.length - lo;
  if (below > 0) return below;
  // The newest message can start on screen but extend well below it.
  const newest = rows[rows.length - 1];
  const end = newest === undefined ? null : endOfNewest(newest);
  return end !== null && end > bottom + 1 ? 1 : 0;
}

// To the end of the log, unless a tall pending send after the newest message
// would leave that message above the view: then its end, where endOfNewest
// finds it on screen, is put on the bottom edge. Says whether the log is at its
// end.
export function toNewest(log: HTMLElement, endOfNewest: (log: HTMLElement) => number | null): boolean {
  log.scrollTop = log.scrollHeight;
  const end = endOfNewest(log);
  const top = log.getBoundingClientRect().top + log.clientTop;
  if (end === null || end >= top) return true;
  log.scrollTop -= top + log.clientHeight - end;
  return false;
}

// The count for the cue, a way to count again and one to set it.
// The cue takes its own space below the log, so taking it away moves the
// rows. While any press is down in the feed (the log, the cue and an
// inline thread) it stays, and goes once the last of them, and the click it
// makes, is over: reaching the bottom in the same frame as a press, as a
// scroll into view before a tap does, must not move the pressed control out
// from under it. Presses are counted by pointer, so a release elsewhere
// ends none of them; leaving the page ends them all.
export function useNewer(log: RefObject<HTMLElement | null>, feed: RefObject<HTMLElement | null>, count: (log: HTMLElement) => number) {
  const [newer, setNewer] = useState(0);
  const presses = useRef(new Set<number>());
  const heldCue = useRef(false);
  const update = useCallback((el: HTMLElement) => {
    const next = el.clientHeight === 0 ? 0 : count(el);
    heldCue.current = next === 0 && presses.current.size > 0;
    if (!heldCue.current) setNewer(next);
  }, [count]);
  useEffect(() => {
    const settle = () => {
      if (presses.current.size > 0 || !heldCue.current) return;
      window.setTimeout(() => {
        if (log.current !== null) update(log.current);
      }, 0);
    };
    // Captured at the document: an inline thread is a portal, outside the
    // feed's React tree though inside its DOM.
    const down = (event: PointerEvent) => {
      if (event.target instanceof Node && feed.current?.contains(event.target) === true) presses.current.add(event.pointerId);
    };
    const end = (event: PointerEvent) => {
      if (presses.current.delete(event.pointerId)) settle();
    };
    const release = () => {
      presses.current.clear();
      settle();
    };
    const hidden = () => {
      if (document.visibilityState === 'hidden') release();
    };
    document.addEventListener('pointerdown', down, true);
    window.addEventListener('pointerup', end, true);
    window.addEventListener('pointercancel', end, true);
    document.addEventListener('lostpointercapture', end, true);
    window.addEventListener('blur', release);
    document.addEventListener('visibilitychange', hidden);
    return () => {
      document.removeEventListener('pointerdown', down, true);
      window.removeEventListener('pointerup', end, true);
      window.removeEventListener('pointercancel', end, true);
      document.removeEventListener('lostpointercapture', end, true);
      window.removeEventListener('blur', release);
      document.removeEventListener('visibilitychange', hidden);
    };
  }, [feed, log, update]);
  return [newer, update, setNewer] as const;
}

export function JumpToLatest({ newer, onJump, log, rowSelector }: {
  readonly newer: number;
  readonly onJump: () => void;
  readonly log: RefObject<HTMLElement | null>;
  readonly rowSelector: string;
}) {
  const cue = useCallback((button: HTMLButtonElement | null) => {
    if (button === null) return;
    return () => {
      const doc = button.ownerDocument;
      const el = log.current;
      if (doc.activeElement !== button || el === null) return;
      // Check focus before React removes the button, then use the rows from
      // the finished update. An editor or dialog can take focus meanwhile.
      queueMicrotask(() => {
        if (button.isConnected || !el.isConnected || doc.activeElement !== doc.body) return;
        const rows = el.querySelectorAll<HTMLElement>(rowSelector);
        (rows[rows.length - 1] ?? el).focus({ preventScroll: true });
      });
    };
  }, [log, rowSelector]);
  return (
    <button ref={cue} type="button" className="jump primary" onClick={onJump}>
      Jump to latest ({newer} newer {newer === 1 ? 'message' : 'messages'})
    </button>
  );
}

interface ClickedRow {
  readonly id: string;
  readonly height: number;
}

// The message the reader clicked in, until the frame after has been drawn.
// The click can replace the row, so its id and height are kept from before it.
export function useClickedRow() {
  const clicked = useRef<ClickedRow | null>(null);
  const note = useCallback((row: HTMLElement | null, id: string | undefined) => {
    const click = row === null || id === undefined ? null : { id, height: row.getBoundingClientRect().height };
    clicked.current = click;
    if (click === null) return;
    requestAnimationFrame(() => {
      requestAnimationFrame(() => {
        if (clicked.current === click) clicked.current = null;
      });
    });
  }, []);
  return [clicked, note] as const;
}

// Whether the clicked row has grown so that going to the end of the log, below
// pixels further on, would take its start out of view.
export function clickHoldsView(log: HTMLElement, click: ClickedRow | null, rowOf: (id: string) => HTMLElement | null, below: number): boolean {
  const row = click === null ? null : rowOf(click.id);
  if (click === null || row === null) return false;
  const { top, height } = row.getBoundingClientRect();
  const start = top - log.getBoundingClientRect().top;
  return height > click.height && start >= 0 && start < below;
}
