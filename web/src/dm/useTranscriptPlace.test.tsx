// Where a reader of a direct message is kept as a row grows or the log gets
// taller, also right after the wheel (issue #3867). jsdom has no layout and no
// ResizeObserver: the test says how tall things are and when that is noticed.
import { useRef } from 'react';
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { JumpToLatest } from '../toLatest';
import { transcriptRows, useTranscriptPlace } from './useTranscriptPlace';

let observed: (() => void) | null = null;
class FakeObserver {
  constructor(callback: () => void) { observed = callback; }
  observe() {}
  disconnect() {}
}

let toEnd: (own: boolean) => void = () => {};
const reached = vi.fn();
// The messages end where these say, below the start of the first. The last can
// hold an editor or a question.
function Transcript({ shown = true, ends = [1000], asks }: { readonly shown?: boolean; readonly ends?: readonly number[]; readonly asks?: string | undefined }) {
  const log = useRef<HTMLDivElement>(null);
  const feed = useRef<HTMLDivElement>(null);
  const place = useTranscriptPlace({ log, feed, shown, oldest: 1, newest: ends.length, onReached: reached });
  toEnd = place.arrived;
  if (!shown) return null;
  return (
    <div ref={feed}>
      <div ref={log} role="log" tabIndex={0}>
        <ol onClickCapture={(event) => { place.clicked((event.target as Element).closest('li')); }}>
          {ends.map((end, n) => <li key={end} tabIndex={-1} className="dm-message" data-message={String(n)}>{asks !== undefined && n === ends.length - 1 ? <div className={asks} /> : 'text'}</li>)}
        </ol>
      </div>
      {place.newer === 0 ? null : <JumpToLatest newer={place.newer} onJump={place.jump} log={log} rowSelector={transcriptRows} />}
      <textarea aria-label="Write a direct message" />
    </div>
  );
}

// A log 300 tall with 1000 of rows, read at its end.
function open() {
  const view = render(<Transcript />);
  let ends = [1000];
  const log = screen.getByRole('log');
  const list = log.querySelector('ol');
  if (list === null) throw new Error('no list');
  const geo = { height: 1000, client: 300, top: 0 };
  const end = () => Math.max(0, geo.height - geo.client);
  const define = (el: HTMLElement, name: string, get: () => number, set?: (to: number) => void) => {
    Object.defineProperty(el, name, { configurable: true, get, ...(set === undefined ? {} : { set }) });
  };
  define(log, 'scrollHeight', () => geo.height);
  define(log, 'clientHeight', () => geo.client);
  // As in a browser, no further than the end.
  define(log, 'scrollTop', () => geo.top, (to) => { geo.top = Math.max(0, Math.min(to, end())); });
  define(list, 'offsetHeight', () => geo.height);
  // The last one ends with the log: it is the one that grows.
  const lay = () => {
    for (const [n, row] of screen.getAllByRole('listitem').entries()) {
      const top = () => (ends[n - 1] ?? 0) - geo.top;
      row.getBoundingClientRect = () => new DOMRect(0, top(), 200, (n === ends.length - 1 ? geo.height : ends[n] ?? 0) - geo.top - top());
    }
  };
  lay();
  log.getBoundingClientRect = () => new DOMRect(0, 0, 200, geo.client);
  // Messages in another number, the last one ending the log.
  const messages = (next: readonly number[], asks?: string) => {
    ends = [...next];
    geo.height = next.at(-1) ?? 0;
    view.rerender(<Transcript ends={next} asks={asks} />);
    lay();
  };
  Object.defineProperty(log, 'scrollTo', { configurable: true, value: ({ top }: { top: number }) => { log.scrollTop = top; } });
  const resized = () => { act(() => { observed?.(); }); };
  const scrolled = (top: number) => { geo.top = top; fireEvent.scroll(log); };
  const turn = (deltaY: number, keys = {}) => { fireEvent.wheel(list, { deltaY, ...keys }); };
  resized();
  expect(geo.top).toBe(700);
  reached.mockClear();
  return { view, messages, log, list, geo, end, resized, scrolled, turn };
}
const frames = async (count: number) => {
  for (let n = 0; n < count; n++) await new Promise((done) => { requestAnimationFrame(done); });
};

beforeEach(() => { vi.stubGlobal('ResizeObserver', FakeObserver); });
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  observed = null;
});

describe('a row that grows', () => {
  it.each([
    { what: 'at the end', to: 960 },
    { what: 'after the wheel turned up', turns: [-120], to: 700 },
    { what: 'after small turns that add up', turns: [-10, -10, -10], to: 700 },
    { what: 'after a nudge', turns: [-3], to: 960 },
    { what: 'after the wheel turned up and down again', turns: [-120, 120], to: 960 },
    { what: 'after a zoom', turns: [-120], keys: { ctrlKey: true }, to: 960 },
    { what: 'after a turn sideways', turns: [-120], keys: { shiftKey: true }, to: 960 },
    { what: 'after a turn that moved nothing', turns: [-120], wait: 20, to: 960 },
  ])('$what leaves the log at $to', async ({ turns, keys, wait, to }) => {
    const { geo, resized, turn } = open();
    for (const deltaY of turns ?? []) turn(deltaY, keys);
    await frames(wait ?? 0);
    geo.height = 1260;
    resized();
    expect(geo.top).toBe(to);
  });

  it('before the scroll event of the wheel is told leaves the reader there', () => {
    const { geo, resized, scrolled, turn } = open();
    turn(-120);
    geo.height = 1260;
    resized();
    scrolled(580);
    geo.height = 1300;
    resized();
    expect(geo.top).toBe(580);
  });

  it('in the frame in which the reader has scrolled leaves them there', () => {
    const { geo, resized, scrolled } = open();
    geo.height = 1260;
    scrolled(580);
    resized();
    expect(geo.top).toBe(580);
  });

  it('after it was shorter for a moment keeps the end', async () => {
    const { list, geo, end, resized } = open();
    geo.height = 900;
    geo.top = end();
    await act(async () => {
      list.append(document.createComment('a change'));
      await Promise.resolve();
    });
    geo.height = 1260;
    resized();
    expect(geo.top).toBe(end());
  });
});

// A larger window, and then the box to write in, which grows with its text.
it('keeps the end when the log is taller for a moment', () => {
  const { geo, end, resized, scrolled } = open();
  geo.client = 500;
  scrolled(end());
  geo.client = 400;
  resized();
  expect(geo.top).toBe(end());
});

describe('a turn of the wheel that moves nothing', () => {
  it('is made up for when a row grew meanwhile', async () => {
    const { geo, end, resized, turn } = open();
    turn(-120);
    geo.height = 1260;
    resized();
    expect(geo.top).toBe(700);
    await frames(20);
    expect(geo.top).toBe(end());
    geo.height = 1300;
    resized();
    expect(geo.top).toBe(end());
  });

  it('does not end the following when the log gets taller', async () => {
    const { geo, end, resized, scrolled, turn } = open();
    turn(-120);
    geo.client = 400;
    scrolled(end());
    resized();
    await frames(20);
    geo.height = 1300;
    resized();
    expect(geo.top).toBe(end());
  });
});

describe('a new message', () => {
  it.each([
    { what: 'sent here right after the wheel', own: true, before: 'wheel', follows: true },
    { what: 'sent here while reading back', own: true, before: 'back', follows: true },
    { what: 'received at the end', own: false, before: 'end', follows: true },
    { what: 'received right after the wheel', own: false, before: 'wheel', follows: false },
    { what: 'received while reading back', own: false, before: 'back', follows: false },
  ])('$what: the newest message is followed is $follows', ({ own, before, follows }) => {
    const { geo, end, resized, scrolled, turn } = open();
    if (before === 'back') scrolled(200);
    if (before === 'wheel') turn(-120);
    const from = geo.top;
    geo.height = 1100;
    act(() => { toEnd(own); });
    resized();
    expect(geo.top).toBe(follows ? end() : from);
    geo.height = 1260;
    resized();
    expect(geo.top).toBe(follows ? end() : from);
  });

  it('received after a turn that moves nothing is brought into view after all', async () => {
    const { geo, end, turn } = open();
    turn(-120);
    geo.height = 1100;
    act(() => { toEnd(false); });
    expect(geo.top).toBe(700);
    await frames(20);
    expect(geo.top).toBe(end());
  });
});

it('opens a log that is drawn anew at its end, wherever the last one was', () => {
  const { scrolled, view } = open();
  scrolled(200);
  view.rerender(<Transcript shown={false} />);
  view.rerender(<Transcript />);
  const log = screen.getByRole('log');
  const scrollTo = vi.fn();
  Object.defineProperty(log, 'scrollTo', { value: scrollTo });
  act(() => { toEnd(false); });
  expect(scrollTo).toHaveBeenCalledOnce();
});

it('goes to the end when it is drawn again after it was hidden', () => {
  const { geo, end, resized } = open();
  geo.client = 0;
  resized();
  geo.client = 300;
  geo.top = 0;
  resized();
  expect(geo.top).toBe(end());
});

describe('the cue for a reader further up', () => {
  const latest = /^Jump to latest/;
  const cue = () => screen.queryByRole('button', { name: latest })?.textContent;
  const lastRow = (log: HTMLElement) => {
    const row = within(log).getAllByRole('listitem').at(-1);
    if (row === undefined) throw new Error('no message row');
    return row;
  };

  it.each(['jump', 'scroll', 'write'] as const)('hands off the direct message cue focus after %s', async (way) => {
    const { log, end, messages, resized, scrolled, geo } = open();
    messages([400, 800, 1000]);
    resized();
    scrolled(100);
    const newest = lastRow(log);
    const focus = vi.spyOn(newest, 'focus');
    const jump = screen.getByRole('button', { name: latest });
    const composer = screen.getByRole('textbox', { name: 'Write a direct message' });
    jump.focus();
    if (way === 'write') composer.focus();
    expect(document.activeElement).toBe(way === 'write' ? composer : jump);

    await act(async () => {
      if (way === 'jump') fireEvent.click(jump);
      else scrolled(end());
      await Promise.resolve();
    });

    expect(cue()).toBeUndefined();
    expect(document.activeElement).toBe(way === 'write' ? composer : newest);
    expect(geo.top).toBe(end());
    if (way === 'write') expect(focus).not.toHaveBeenCalled();
    else expect(focus).toHaveBeenCalledExactlyOnceWith({ preventScroll: true });
  });

  it('focuses the log if the message row is gone with the cue', async () => {
    const { log, end, scrolled } = open();
    scrolled(100);
    const jump = screen.getByRole('button', { name: latest });
    jump.focus();

    await act(async () => {
      lastRow(log).removeAttribute('data-message');
      scrolled(end());
      await Promise.resolve();
    });

    expect(cue()).toBeUndefined();
    expect(document.activeElement).toBe(log);
  });

  it('counts what came in, leaves them in place, and goes to the newest', () => {
    const { geo, end, messages, resized, scrolled } = open();
    messages([400, 800, 1000]);
    resized();
    scrolled(100);
    expect(cue()).toBe('Jump to latest (2 newer messages)');
    reached.mockClear();
    messages([400, 800, 1000, 1100]);
    act(() => { toEnd(false); });
    resized();
    expect(geo.top).toBe(100);
    expect(cue()).toBe('Jump to latest (3 newer messages)');
    expect(reached).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button'));
    expect(geo.top).toBe(end());
    expect(cue()).toBeUndefined();
    expect(reached).toHaveBeenCalledWith(4);
    // The cue gives its room back.
    geo.client = 340;
    resized();
    expect(geo.top).toBe(end());
  });

  it('takes its room without undoing a scroll of theirs', () => {
    const { geo, messages, resized, scrolled } = open();
    messages([400, 800, 1000]);
    resized();
    scrolled(600);
    expect(cue()).toBe('Jump to latest (1 newer message)');
    geo.client = 260;
    scrolled(480);
    resized();
    expect(geo.top).toBe(480);
  });

  it('goes at the end, and a row that grows at once is followed', () => {
    const { geo, end, messages, resized, scrolled } = open();
    Object.defineProperty(geo, 'client', { configurable: true, get: () => cue() === undefined ? 340 : 300 });
    messages([400, 800, 1000]);
    resized();
    scrolled(100);
    resized();
    expect(cue()).toBe('Jump to latest (2 newer messages)');
    scrolled(700);
    expect(cue()).toBeUndefined();
    // The browser's own move, and the row, before the observer.
    geo.height = 1050;
    scrolled(660);
    resized();
    expect(geo.top).toBe(end());
  });

  it('goes on with the end when they reach it as a row grows', () => {
    const { geo, end, messages, resized, scrolled } = open();
    messages([400, 800, 1000]);
    resized();
    scrolled(100);
    geo.height = 1060;
    scrolled(end());
    geo.height = 1100;
    resized();
    expect(geo.top).toBe(end());
  });

  // Their own failed send is under it.
  it.each([
    { what: 'reached short of the end', pending: 100, top: 500, seen: true },
    { what: 'not reached with its end below the view', pending: 100, top: 480, seen: false },
    { what: 'not reached at the end, above the view', pending: 400, top: 900, seen: false },
  ])('has the newest message $what', ({ pending, top, seen }) => {
    const { geo, messages, resized, scrolled } = open();
    messages([400, 800]);
    const [, newest] = screen.getAllByRole('listitem');
    if (newest === undefined) throw new Error('no second message');
    newest.getBoundingClientRect = () => new DOMRect(0, 400 - geo.top, 200, 400);
    geo.height = 800 + pending;
    geo.top = 100;
    scrolled(100);
    resized();
    reached.mockClear();
    scrolled(top);
    expect(reached.mock.calls).toEqual(seen ? [[2]] : []);
  });

  it('comes before a message is reached in a log without a height', () => {
    const { geo, end, messages, resized } = open();
    geo.client = 0;
    resized();
    messages([1000, 1100]);
    act(() => { toEnd(false); });
    expect(reached).not.toHaveBeenCalled();
    geo.client = 300;
    resized();
    expect(geo.top).toBe(end());
    expect(reached).toHaveBeenLastCalledWith(2);
  });

  // As when the focus goes to an editor there and another one closes.
  it('leaves them at the end when they are taken there as the log changes its size', () => {
    const { geo, end, messages, resized, scrolled } = open();
    messages([400, 800, 1000]);
    resized();
    scrolled(0);
    geo.height = 960;
    scrolled(end());
    resized();
    expect(geo.top).toBe(end());
  });

  it('goes when they come to the end themselves, and only then is it read', () => {
    const { end, messages, resized, scrolled } = open();
    scrolled(100);
    messages([1000, 1100]);
    act(() => { toEnd(false); });
    resized();
    scrolled(600);
    expect(cue()).toBe('Jump to latest (1 newer message)');
    expect(reached).not.toHaveBeenCalled();
    scrolled(end());
    expect(cue()).toBeUndefined();
    expect(reached).toHaveBeenLastCalledWith(2);
  });

  it('is not there at the end, and a message there is read', () => {
    const { geo, end, messages, resized } = open();
    messages([1000, 1400]);
    act(() => { toEnd(false); });
    resized();
    expect(geo.top).toBe(end());
    expect(cue()).toBeUndefined();
    expect(reached).toHaveBeenLastCalledWith(2);
  });

  it('is not there for a message whose editor ends below the view', () => {
    const { messages, resized, scrolled } = open();
    messages([700, 1000]);
    resized();
    scrolled(600);
    expect(cue()).toBe('Jump to latest (1 newer message)');
    messages([700, 1000], 'message-editor');
    scrolled(600);
    expect(cue()).toBeUndefined();
  });
});

describe('a click that makes the newest message too tall for the view', () => {
  it.each([
    { what: 'keeps its start in view', click: true, asks: undefined, to: 700 },
    { what: 'goes to the end for an editor, where its buttons are', click: true, asks: 'message-editor', to: 1000 },
    { what: 'goes to the end for the question whether to remove it', click: true, asks: 'dm-remove-question', to: 1000 },
    { what: 'goes to the end without the click', click: false, asks: undefined, to: 1000 },
  ])('$what', ({ click, asks, to }) => {
    const { geo, messages, resized } = open();
    messages([800, 1000]);
    resized();
    expect(geo.top).toBe(700);
    if (click) fireEvent.click(screen.getAllByRole('listitem')[1] as HTMLElement);
    messages([800, 1300], asks);
    resized();
    expect(geo.top).toBe(to);
  });
});
