// The editor of a message that changed meanwhile, in a log lower than it is:
// the newer text scrolls, so it gives up the height that is missing.
import { cleanup, render } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { EditConflictNotice, revealEditor } from './EditConflict';

// What of an editor isn't the newer text, and that text at its full five lines.
const rest = 190;
const full = 110;

describe('an editor taller than the log', () => {
  const scrolled = vi.fn();
  beforeEach(() => { HTMLElement.prototype.scrollIntoView = scrolled; });
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    scrolled.mockReset();
    Reflect.deleteProperty(HTMLElement.prototype, 'scrollIntoView');
  });

  function open(room: number) {
    const { container } = render(
      <div className="log">
        <div className="message-editor"><EditConflictNotice body="newer" /><div className="editor-actions" /></div>
      </div>,
    );
    const find = (selector: string) => {
      const el = container.querySelector<HTMLElement>(selector);
      if (el === null) throw new Error(`no ${selector}`);
      return el;
    };
    const [log, editor, quote] = [find('.log'), find('.message-editor'), find('.edit-conflict-quote')];
    let height = room;
    Object.defineProperty(log, 'clientHeight', { get: () => height });
    // jsdom lays nothing out: 2lh is 44 px here.
    const quoted = () => quote.style.maxBlockSize === '' ? full : Math.max(44, Number(/, (-?[\d.]+)px\)$/.exec(quote.style.maxBlockSize)?.[1]));
    Object.defineProperty(quote, 'offsetHeight', { get: quoted });
    Object.defineProperty(editor, 'offsetHeight', { get: () => rest + quoted() });
    return { editor, quoted, resize: (to: number) => { height = to; } };
  }

  it.each([
    { what: 'keeps the newer text at five lines where there is room', room: 400, quote: full, target: 'message-editor' },
    { what: 'takes what is missing from the newer text', room: 270, quote: 76, target: 'message-editor' },
    { what: 'leaves the newer text two lines, and puts the buttons first', room: 200, quote: 44, target: 'editor-actions' },
  ])('$what', ({ room, quote, target }) => {
    const { editor, quoted } = open(room);
    revealEditor(editor, 'newer');
    expect(quoted()).toBe(quote);
    expect(scrolled.mock.contexts.map((el) => (el as HTMLElement).className)).toEqual([target]);
  });

  it('gives the newer text its lines back once there is room', () => {
    const { editor, quoted, resize } = open(270);
    revealEditor(editor, 'newer');
    resize(400);
    revealEditor(editor, 'newer');
    expect(quoted()).toBe(full);
  });
});
