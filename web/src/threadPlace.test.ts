// A thread laid out by hand, since jsdom has no layout: each reply is a name
// line, its text wrapped at so many characters, and a space under it.
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { partsUnder, placeOffset, placeStillThere, readThreadPlace, restoreThreadPlace } from './threadPlace';

const lineHeight = 20;
const gap = 8;
const boxHeight = 60;
const viewStart = 100;

// eslint-disable-next-line @typescript-eslint/unbound-method
const elementBox = HTMLElement.prototype.getBoundingClientRect;

let columns = 10;
let nameLines = 1;
let height = 200;
let scrollTop = 0;
let scroller: HTMLElement;
let pane: HTMLElement;
let texts: Text[];

const linesOf = (text: Text) => Math.ceil(text.length / columns);
const replyHeight = (text: Text) => nameLines * lineHeight + linesOf(text) * lineHeight + gap;
const startOf = (reply: number) => texts.slice(0, reply).reduce((sum, text) => sum + replyHeight(text), 0);
const box = (top: number, tall: number) => new DOMRect(0, viewStart + top - scrollTop, 100, tall);

function boxOf(el: Element): DOMRect {
  if (el === scroller) return new DOMRect(0, viewStart, 100, height);
  if (el.matches('.messages')) return box(0, startOf(texts.length));
  if (el.matches('form')) return box(startOf(texts.length), boxHeight);
  const reply = texts.findIndex((text) => el.contains(text) || el.nextElementSibling?.contains(text) === true);
  const text = texts[reply];
  if (text === undefined) return new DOMRect();
  if (el.matches('li')) return box(startOf(reply), replyHeight(text));
  if (el.matches('.msg-head')) return box(startOf(reply), nameLines * lineHeight);
  return box(startOf(reply) + nameLines * lineHeight, linesOf(text) * lineHeight);
}

function rangeBox(range: Range): DOMRect {
  const reply = texts.findIndex((text) => text === range.startContainer || text.parentNode === range.startContainer);
  const text = texts[reply];
  if (text === undefined) return new DOMRect();
  const whole = range.startContainer !== text;
  const first = Math.floor((whole ? 0 : range.startOffset) / columns);
  const last = Math.floor(((whole ? text.length : range.endOffset) - 1) / columns);
  return box(startOf(reply) + (nameLines + first) * lineHeight, (last - first + 1) * lineHeight);
}

beforeEach(() => {
  columns = 10;
  nameLines = 1;
  height = 200;
  scrollTop = 0;
  scroller = document.createElement('div');
  pane = document.createElement('section');
  const list = document.createElement('ol');
  list.className = 'messages';
  texts = [30, 400, 10, 400, 20].map((length) => document.createTextNode('x'.repeat(length)));
  for (const text of texts) {
    const row = document.createElement('li');
    const name = document.createElement('div');
    name.className = 'msg-head';
    const body = document.createElement('div');
    body.className = 'body';
    body.append(text);
    row.append(name, body);
    list.append(row);
  }
  pane.append(list, document.createElement('form'));
  scroller.append(pane);
  document.body.append(scroller);
  Object.defineProperty(scroller, 'clientHeight', { get: () => height });
  Object.defineProperty(scroller, 'scrollTop', {
    get: () => scrollTop,
    set: (to: number) => { scrollTop = Math.max(0, Math.min(to, startOf(texts.length) + boxHeight - height)); },
  });
  HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) { return boxOf(this); };
  Range.prototype.getBoundingClientRect = function (this: Range) { return rangeBox(this); };
  Range.prototype.getClientRects = function (this: Range) { return [rangeBox(this)] as unknown as DOMRectList; };
});

afterEach(() => {
  scroller.remove();
  HTMLElement.prototype.getBoundingClientRect = elementBox;
  Reflect.deleteProperty(Range.prototype, 'getBoundingClientRect');
  Reflect.deleteProperty(Range.prototype, 'getClientRects');
});

// Read a place, wrap the thread at another width, and put the place back.
function switchFrom(at: number, to: { columns: number; nameLines?: number }) {
  scrollTop = at;
  const place = readThreadPlace(pane, scroller);
  if (place === null) throw new Error('no place in the thread');
  columns = to.columns;
  nameLines = to.nameLines ?? 1;
  restoreThreadPlace(place, scroller);
  return place;
}

describe('a reading place in a thread', () => {
  // At 10 columns reply 2 starts at 88 and has 40 lines from 108; reply 3
  // starts at 916, reply 4 at 964. At 25 columns reply 2 starts at 68 with 16
  // lines, reply 3 at 416, reply 4 at 464.
  it.each([
    { where: 'at the exact start of a reply', at: 88, then: 68 },
    { where: 'at the exact start of the next one', at: 916, then: 416 },
    { where: 'a pixel before a reply', at: 915, then: 415 },
    { where: 'a pixel into a reply, shown from its start', at: 917, then: 416 },
    { where: 'with a cut name line, shown from the start', at: 928, then: 416 },
    { where: 'at the first line of text', at: 108, then: 88 },
    // Characters 200 on: line 20 of 40, then line 8 of 16.
    { where: 'at a line deep in a reply', at: 108 + 20 * 20, then: 88 + 8 * 20 },
    { where: 'a few pixels into that line', at: 108 + 20 * 20 + 5, then: 88 + 8 * 20 + 5 },
  ])('$where', ({ at, then }) => {
    const place = switchFrom(at, { columns: 25 });
    expect(scrollTop).toBe(then);
    // Back at the first width the same place is where it began.
    columns = 10;
    restoreThreadPlace(place, scroller);
    expect(Math.abs(scrollTop - at)).toBeLessThan(lineHeight);
  });

  it('shows a whole name line that wraps at the new width', () => {
    switchFrom(928, { columns: 10, nameLines: 2 });
    expect(scrollTop).toBe(startOf(2));
  });

  it('goes by the edges of a reply without the text geometry', () => {
    Reflect.deleteProperty(Range.prototype, 'getBoundingClientRect');
    switchFrom(108 + 5 * 20, { columns: 25 });
    expect(scrollTop).toBe(68 + 20 + 5 * 20);
  });

  it('keeps the reply box in view for a reader at the end, in a shorter view too', () => {
    scrollTop = startOf(texts.length) + boxHeight - height;
    const place = readThreadPlace(pane, scroller);
    if (place === null) throw new Error('no place in the thread');
    expect(place.end?.matches('form')).toBe(true);
    const at = scrollTop;
    height = 120;
    restoreThreadPlace(place, scroller);
    expect(scrollTop).toBe(startOf(texts.length) + boxHeight - height);
    height = 200;
    restoreThreadPlace(place, scroller);
    expect(scrollTop).toBe(at);
  });

  it('keeps the newest reply in view when only the reply box is out of it', () => {
    scrollTop = startOf(texts.length) - height;
    const place = readThreadPlace(pane, scroller);
    if (place === null) throw new Error('no place in the thread');
    expect(place.end?.matches('.messages')).toBe(true);
    height = 120;
    restoreThreadPlace(place, scroller);
    expect(scrollTop).toBe(startOf(texts.length) - height);
  });

  // A block draws the rows of who is blocked anew: same message, new row.
  function drawAnew(reply: number, length: number) {
    const old = pane.querySelectorAll('li')[reply];
    if (old === undefined) throw new Error('no such reply');
    const row = old.cloneNode(true) as HTMLElement;
    const text = document.createTextNode('x'.repeat(length));
    row.querySelector('.body')?.replaceChildren(text);
    old.replaceWith(row);
    texts[reply] = text;
  }
  function read() {
    const place = readThreadPlace(pane, scroller);
    if (place === null) throw new Error('no place in the thread');
    return { place, seen: partsUnder(place, pane, scroller) };
  }

  it('is held by the next reply in view when its own was drawn anew', () => {
    pane.querySelectorAll('li').forEach((row, i) => { row.dataset.messageId = String(i); });
    // In the last lines of reply 1, with replies 2 and 3 below it.
    scrollTop = startOf(2) - 60;
    const { place, seen } = read();
    expect(seen[0]?.part).toBe(pane.querySelectorAll('li')[1]);
    const below = startOf(2) - scrollTop;
    // Rows above the thread may have moved it before the place is put back.
    scrollTop += 500;
    drawAnew(1, 10);
    const held = placeStillThere(place, seen, pane, scroller);
    expect(held?.part).toBe(pane.querySelectorAll('li')[2]);
    if (held !== null) restoreThreadPlace(held, scroller);
    expect(startOf(2) - scrollTop).toBe(below);
  });

  it('goes to the start of its own reply when nothing else was in view', () => {
    pane.querySelectorAll('li').forEach((row, i) => { row.dataset.messageId = String(i); });
    scrollTop = startOf(1) + 300;
    const { place, seen } = read();
    expect(seen).toHaveLength(1);
    drawAnew(1, 10);
    const held = placeStillThere(place, seen, pane, scroller);
    if (held === null) throw new Error('the place is lost');
    restoreThreadPlace(held, scroller);
    expect(scrollTop).toBe(startOf(1));
  });

  it('is not held by a day label above replies drawn anew, unless it is all there is', () => {
    const rows = pane.querySelectorAll('li');
    rows.forEach((row, i) => { if (i > 0) row.dataset.messageId = String(i); });
    // Reply 0 stands for the day label.
    rows[0]?.setAttribute('role', 'presentation');
    texts[1]?.replaceData(0, 390, '');
    height = 400;
    scrollTop = startOf(1) - 20;
    const { place, seen } = read();
    expect(place.part).toBe(rows[0]);
    const below = startOf(2) - scrollTop;
    drawAnew(1, 400);
    const held = placeStillThere(place, seen, pane, scroller);
    expect(held?.part).toBe(rows[2]);
    if (held !== null) restoreThreadPlace(held, scroller);
    expect(startOf(2) - scrollTop).toBe(below);
    expect(placeStillThere(place, seen.slice(0, 2), pane, scroller)).toBe(place);
  });

  it('stays what it was while its own reply is there', () => {
    scrollTop = startOf(2) - 60;
    const { place, seen } = read();
    drawAnew(3, 10);
    expect(placeStillThere(place, seen, pane, scroller)).toBe(place);
  });

  it('has no place in a thread that ends above the view, and loses one whose text is gone', () => {
    const place = switchFrom(108 + 5 * 20, { columns: 10 });
    expect(placeOffset(place, scroller)).toBe(0);
    texts[1]?.remove();
    expect(placeOffset(place, scroller)).toBeNull();
    scrollTop = 5000;
    expect(readThreadPlace(pane, scroller)).toBeNull();
  });
});
