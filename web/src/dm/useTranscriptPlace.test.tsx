// Where a reader of a direct message is kept as a row grows or the log gets
// taller, also right after the wheel (issue #3867). jsdom has no layout and no
// ResizeObserver: the test says how tall things are and when that is noticed.
import { useRef } from 'react';
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { useTranscriptPlace } from './useTranscriptPlace';

let observed: (() => void) | null = null;
class FakeObserver {
  constructor(callback: () => void) { observed = callback; }
  observe() {}
  disconnect() {}
}

let toEnd: (own: boolean) => void = () => {};
function Transcript({ shown = true }: { readonly shown?: boolean }) {
  const log = useRef<HTMLDivElement>(null);
  toEnd = useTranscriptPlace(log, shown, 1);
  return !shown ? null : <div ref={log} role="log"><ol><li className="dm-message">one</li></ol></div>;
}

// A log 300 tall with 1000 of rows, read at its end.
function open() {
  const view = render(<Transcript />);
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
  const row = screen.getByRole('listitem');
  row.getBoundingClientRect = () => new DOMRect(0, -geo.top, 200, geo.height);
  Object.defineProperty(log, 'scrollTo', { configurable: true, value: ({ top }: { top: number }) => { log.scrollTop = top; } });
  const resized = () => { act(() => { observed?.(); }); };
  const scrolled = (top: number) => { geo.top = top; fireEvent.scroll(log); };
  const turn = (deltaY: number, keys = {}) => { fireEvent.wheel(list, { deltaY, ...keys }); };
  resized();
  expect(geo.top).toBe(700);
  return { view, log, list, geo, end, resized, scrolled, turn };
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
