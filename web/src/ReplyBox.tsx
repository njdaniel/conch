// A thread's reply box (issue #3123): the same text controls as the channel
// composer where a reply can use them. Formatting and emoji only edit the
// draft text, so they work the same here. Attach is not offered: a reply goes
// out as text (App's reply send carries a body, a root and an audience, no
// files), and the channel's file draft belongs to the channel composer. Input
// is the draft and its setter; output is the box, its tools and Send reply;
// it owns the caret, the emoji picker and nothing about sending.
import { useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react';
import { FormatBar, formattingControls } from './Composer';
import { EmojiPicker } from './EmojiPicker';
import { insertAt, type Emoji } from './emoji/emoji';
import { formatText, type FormatKind } from './formatting';
import { Glyph } from './Icons';
import { matchesShortcut } from './KeyboardShortcuts';

export function ReplyBox({ id, draft, enabled, onDraft, onSend, onEditLast }: {
  readonly id: string;
  readonly draft: string;
  readonly enabled: boolean;
  readonly onDraft: (text: string) => void;
  // Enter and the button both ask this; the caller says whether it went.
  readonly onSend: () => void;
  // True when an editor opened for the person's newest message.
  readonly onEditLast: (box: HTMLTextAreaElement) => boolean;
}) {
  const box = useRef<HTMLTextAreaElement>(null);
  const emojiButton = useRef<HTMLButtonElement>(null);
  const [emojiOpen, setEmojiOpen] = useState(false);
  const composing = useRef(false);
  // Where the selection goes once the draft shows the change just made.
  const selectionAfter = useRef<{ readonly start: number; readonly end: number } | null>(null);
  const [changes, setChanges] = useState(0);
  const canSend = enabled && draft.trim() !== '';

  useLayoutEffect(() => {
    const range = selectionAfter.current;
    const el = box.current;
    if (range === null || el === null) return;
    selectionAfter.current = null;
    el.focus();
    el.setSelectionRange(range.start, range.end);
  }, [changes]);

  function format(kind: FormatKind): void {
    if (!enabled) return;
    const el = box.current;
    const done = formatText(draft, el?.selectionStart ?? draft.length, el?.selectionEnd ?? draft.length, kind);
    selectionAfter.current = { start: done.start, end: done.end };
    onDraft(done.text);
    setChanges((n) => n + 1);
  }

  function pick(emoji: Emoji): void {
    setEmojiOpen(false);
    if (!enabled) return;
    const el = box.current;
    const done = insertAt(draft, el?.selectionStart ?? draft.length, el?.selectionEnd ?? draft.length, emoji.key);
    selectionAfter.current = { start: done.caret, end: done.caret };
    onDraft(done.text);
    setChanges((n) => n + 1);
  }

  function key(event: KeyboardEvent<HTMLTextAreaElement>): void {
    const busy = event.nativeEvent.isComposing || composing.current;
    if (enabled && !busy) {
      const control = formattingControls.find(({ shortcut }) => shortcut !== undefined && matchesShortcut(event, shortcut));
      if (control !== undefined) {
        event.preventDefault();
        format(control.kind);
        return;
      }
    }
    if (event.key === 'ArrowUp' && draft === '' && !busy && !event.shiftKey && !event.ctrlKey && !event.altKey && !event.metaKey && onEditLast(event.currentTarget)) {
      event.preventDefault();
      return;
    }
    if (event.key !== 'Enter' || event.shiftKey || event.nativeEvent.isComposing) return;
    event.preventDefault();
    if (canSend) onSend();
  }

  return (
    <>
      {emojiOpen && enabled ? <EmojiPicker onPick={pick} onClose={() => { setEmojiOpen(false); emojiButton.current?.focus(); }} /> : null}
      <div className="reply-box">
        <textarea
          ref={box}
          id={id}
          rows={2}
          value={draft}
          disabled={!enabled}
          onChange={(event) => { onDraft(event.target.value); }}
          onCompositionStart={() => { composing.current = true; }}
          onCompositionEnd={() => { composing.current = false; }}
          onKeyDown={key}
        />
        <FormatBar label="Reply formatting" editable={enabled} onFormat={format} onClosed={() => { box.current?.focus(); }} />
        <button ref={emojiButton} type="button" className="attach-image emoji-trigger" aria-label="Add emoji to reply" aria-haspopup="dialog" aria-expanded={emojiOpen && enabled} disabled={!enabled} onClick={() => { setEmojiOpen(!emojiOpen); }}>
          <Glyph name="smile" />
          <span className="label">Add emoji</span>
        </button>
        <button type="submit" disabled={!canSend}>Send reply</button>
      </div>
    </>
  );
}
