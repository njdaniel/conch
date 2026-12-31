// A thread's reply box (issue #3123): the same text controls as the channel
// composer where a reply can use them. Formatting and emoji only edit the
// draft text, so they work the same here. Attach is not offered: a reply goes
// out as text (App's reply send carries a body, a root and an audience, no
// files), and the channel's file draft belongs to the channel composer. Input
// is the draft and its setter; output is the box, its tools and Send reply;
// it owns the caret, the emoji picker and nothing about sending.
import { useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react';
import { FormatBar, formattingControls, PausedLine, useHeldSend } from './Composer';
import { EmojiPicker } from './EmojiPicker';
import { insertAt, type Emoji } from './emoji/emoji';
import { formatText, type FormatKind } from './formatting';
import { Glyph } from './Icons';
import { matchesShortcut } from './KeyboardShortcuts';

// What the box says while the connection is being made again.
export const replyPausedText = 'Reconnecting; replies cannot be sent. Your reply is kept.';
// And once it is made, while the thread is read again or could not be.
export const replyWaitsText = 'Replies wait until this thread has loaded. Your reply is kept.';

export function ReplyBox({ id, draft, enabled, paused, pausedText, onDraft, onSend, onEditLast }: {
  readonly id: string;
  readonly draft: string;
  // Whether the box may be written in.
  readonly enabled: boolean;
  // Whether sending waits for the connection (issue #3811): writing goes on.
  readonly paused: boolean;
  // What the line under the box says while it waits.
  readonly pausedText: string;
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
  const complete = enabled && draft.trim() !== '';
  const canSend = complete && !paused;
  const held = useHeldSend(draft, id);
  const pausedId = `${id}-paused`;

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
    // A key held down asks once, also when the break ends under it.
    if (event.repeat && (paused || held.count > 0)) return;
    if (canSend) onSend();
    else if (complete) held.hold();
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
          aria-describedby={paused ? pausedId : undefined}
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
      <PausedLine id={pausedId} paused={paused} text={pausedText} held={held.count} />
    </>
  );
}
