// When a dialog hides a log from its reader (issue #3941): the decision alone,
// over a made-up page. jsdom lays nothing out, so every box is given.
import { afterEach, describe, expect, it } from 'vitest';
import { hiddenByDialog } from './useReadState';

type Rect = readonly [left: number, top: number, width: number, height: number];

const page: Rect = [0, 0, 400, 800];
const view = { left: 0, top: 100, right: 400, bottom: 700 };
const older: Rect = [0, 300, 400, 100];
const newest: Rect = [0, 650, 400, 40];

function box(el: HTMLElement, [left, top, width, height]: Rect): HTMLElement {
  el.getBoundingClientRect = () => new DOMRect(left, top, width, height);
  return el;
}

function add(parent: HTMLElement, rect: Rect, attributes: Record<string, string> = {}, tag = 'div'): HTMLElement {
  const el = document.createElement(tag);
  for (const [name, value] of Object.entries(attributes)) el.setAttribute(name, value);
  parent.append(box(el, rect));
  return el;
}

const modal = { role: 'dialog', 'aria-modal': 'true' };
const dim = (alpha: number) => ({ style: `position: fixed; background-color: rgba(0, 0, 0, ${String(alpha)})` });

describe('a dialog hides a log', () => {
  afterEach(() => {
    document.body.replaceChildren();
  });

  // Each case draws its dialog on a page that has a log of two messages.
  const cases: [string, boolean, (body: HTMLElement) => void, Rect?][] = [
    ['with no dialog', false, () => undefined],
    ['by a small box over a backdrop too dark to read through, as an enlarged picture', true, (body) => {
      add(body, page, dim(0.75));
      add(body, [10, 200, 380, 300], modal);
    }],
    ['by such a backdrop around the dialog', true, (body) => {
      add(add(body, page, dim(0.75)), [10, 200, 380, 300], modal);
    }],
    ['not by a small dialog over a backdrop that leaves it readable', false, (body) => {
      add(body, page, dim(0.55));
      add(body, [10, 200, 380, 300], modal);
    }],
    ['not by a small dialog with no backdrop', false, (body) => {
      add(body, [10, 200, 380, 300], modal);
    }],
    ['by a box over all of the newest message, as a sheet from the foot', true, (body) => {
      add(body, [0, 500, 400, 300], modal);
    }],
    ['not by a box over older messages only', false, (body) => {
      add(body, [0, 0, 400, 500], modal);
    }],
    ['not by a box over a part of the newest message', false, (body) => {
      add(body, [100, 500, 300, 300], modal);
    }],
    ['not by a dark layer whose dialog is gone', false, (body) => {
      add(body, page, dim(0.75));
    }],
    ['not by a hidden dialog', false, (body) => {
      add(body, page, { ...modal, style: 'visibility: hidden' });
    }],
  ];

  it.each(cases)('%s', (_name, hidden, draw) => {
    const log = add(document.body, [0, 100, 400, 600], { role: 'log' });
    add(log, older, { 'data-message-id': '1' });
    add(log, newest, { 'data-message-id': '2' });
    draw(document.body);
    expect(hiddenByDialog(log, view)).toBe(hidden);
  });

  // With no message drawn, or the newest out of view, the whole view counts.
  it.each([
    ['no message', []],
    ['the newest below the view', [[0, 900, 400, 40] as Rect]],
  ])('only by covering the whole view with %s', (_name, rows) => {
    const log = add(document.body, [0, 100, 400, 600], { role: 'log' });
    for (const row of rows) add(log, row, { 'data-message': 'dm:1:1' }, 'li');
    const dialog = add(document.body, [0, 500, 400, 300], modal);
    expect(hiddenByDialog(log, view)).toBe(false);
    box(dialog, page);
    expect(hiddenByDialog(log, view)).toBe(true);
  });
});
