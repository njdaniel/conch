// Where a reader is in an open thread (issue #3134). A thread is scrolled by
// the channel's log, or on a phone by its own view, and a window crossing the
// breakpoint moves it from one to the other. By the time the page hears of
// that the browser has laid the thread out at the new width and moved the
// scroll, so the place is read while the reader scrolls and only put back then.

// A character of a reply's text. It names a line at any width, where a
// distance from the reply's top does not once the lines above wrap anew.
type Line = { readonly text: Text; readonly index: number };

export type ThreadPlace = {
  // The first part of the thread in view: a reply, a day label, the reply box.
  readonly part: HTMLElement;
  // What is held of it: a line of its text, or one of its edges.
  readonly hold: Line | 'top' | 'bottom';
  // How far below the top of the view that belongs.
  readonly offset: number;
  // The lowest part below which nothing of the thread was out of view, from
  // the newest reply down, for a reader who has scrolled there; else null.
  readonly end: HTMLElement | null;
};

// Where a thread's scroller starts showing content: below the phone view's
// sticky header, which covers what scrolls under it.
function viewTop(scroller: HTMLElement): number {
  const top = scroller.getBoundingClientRect().top + scroller.clientTop;
  const head = scroller.closest('.thread-page') === null ? null : scroller.querySelector<HTMLElement>(':scope > .thread-head');
  return head === null ? top : Math.max(top, head.getBoundingClientRect().bottom);
}

function viewBottom(scroller: HTMLElement): number {
  return scroller.getBoundingClientRect().top + scroller.clientTop + scroller.clientHeight;
}

// The first line of a reply's text that reaches below top. jsdom's Range has
// no geometry; there no line is found and the reply's edges serve.
function lineBelow(body: HTMLElement, top: number): Line | null {
  const range = document.createRange();
  if (typeof range.getBoundingClientRect !== 'function') return null;
  const below = () => range.getClientRects().length > 0 && range.getBoundingClientRect().bottom - top >= 1;
  const texts = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
  while (texts.nextNode() !== null) {
    const text = texts.currentNode;
    if (!(text instanceof Text)) continue;
    range.selectNodeContents(text);
    if (!below()) continue;
    // The text up to a character reaches lower the later the character is, so
    // a binary search finds the first one of the line.
    let lo = 0;
    let hi = text.length - 1;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      range.setStart(text, 0);
      range.setEnd(text, mid + 1);
      if (below()) hi = mid;
      else lo = mid + 1;
    }
    return { text, index: lo };
  }
  return null;
}

function lineBox(line: Line): DOMRect | null {
  if (!line.text.isConnected || line.index >= line.text.length) return null;
  const range = document.createRange();
  range.setStart(line.text, line.index);
  range.setEnd(line.text, line.index + 1);
  return Array.from(range.getClientRects()).at(-1) ?? null;
}

// readThreadPlace reads the first part of a thread that reaches into its
// scroller's view; null when the thread ends above it. The header is left
// out: on a phone it sticks to the top. A reply whose name line is cut off
// counts as read from its start: a name line that wraps at the new width
// would otherwise end up hidden (seen with the wider DejaVu Sans; #2743).
export function readThreadPlace(pane: HTMLElement, scroller: HTMLElement): ThreadPlace | null {
  const top = viewTop(scroller);
  const parts = Array.from(pane.querySelectorAll<HTMLElement>(':scope > .messages > li, :scope > :not(.thread-head, .messages)'));
  // Less than a pixel of a part is not in view.
  const part = parts.find((p) => p.getBoundingClientRect().bottom - top >= 1);
  if (part === undefined) return null;
  let end: HTMLElement | null = null;
  if ((parts[0]?.getBoundingClientRect().top ?? top) < top) {
    const bottom = viewBottom(scroller);
    for (const p of Array.from(pane.querySelectorAll<HTMLElement>(':scope > .messages, :scope > .messages ~ *'))) {
      if (p.getBoundingClientRect().bottom - bottom >= 1) break;
      end = p;
    }
  }
  const box = part.getBoundingClientRect();
  if (box.top >= top) return { part, hold: 'top', offset: box.top - top, end };
  const name = part.querySelector<HTMLElement>('.msg-head');
  if (name !== null && name.getBoundingClientRect().bottom - top >= 1) return { part, hold: 'top', offset: 0, end };
  const body = part.querySelector<HTMLElement>('.body');
  const line = body === null ? null : lineBelow(body, top);
  const at = line === null ? null : lineBox(line);
  // Text further down than the next line is not what the reader is at: a
  // picture is, or the space under the reply.
  if (line !== null && at !== null && at.top - top <= at.height) return { part, hold: line, offset: at.top - top, end };
  return top - box.top < box.bottom - top
    ? { part, hold: 'top', offset: box.top - top, end }
    : { part, hold: 'bottom', offset: box.bottom - top, end };
}

// placeOffset says how far below the top of the view a place is now; null
// when what it holds is gone (another thread, a text drawn anew).
export function placeOffset(place: ThreadPlace, scroller: HTMLElement): number | null {
  if (!scroller.contains(place.part)) return null;
  const box = typeof place.hold === 'string' ? place.part.getBoundingClientRect() : lineBox(place.hold);
  if (box === null) return null;
  return (place.hold === 'bottom' ? box.bottom : box.top) - viewTop(scroller);
}

// restoreThreadPlace puts a place back at the top of the view. A reader at
// the newest reply, or at the reply box under it, still sees it afterwards,
// also in a view too short to show their first line as well.
export function restoreThreadPlace(place: ThreadPlace, scroller: HTMLElement) {
  const now = placeOffset(place, scroller);
  if (now !== null) scroller.scrollTop += now - place.offset;
  if (place.end === null || !scroller.contains(place.end)) return;
  const hidden = place.end.getBoundingClientRect().bottom - viewBottom(scroller);
  if (hidden > 0) scroller.scrollTop += Math.ceil(hidden);
}
