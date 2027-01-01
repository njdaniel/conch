import { useLayoutEffect, useRef, useState, type KeyboardEvent, type RefObject } from 'react';

export const editPausedText = 'Reconnecting. Edits cannot be saved. Your edit is kept.';
export const editWaitsText = 'Edits wait until this conversation has loaded. Your edit is kept.';

const confirmDelay = 600;

// Check the text the page holds. A fresh Save confirms only the text shown.
export function useEditConflict(
  original: string,
  current: string,
  lastSent: string | null,
  onOriginal: (body: string) => void,
  box: RefObject<HTMLTextAreaElement | null>,
) {
  const [warned, setWarned] = useState<string | null>(null);
  const confirmAfter = useRef(Infinity);
  const ownEdit = current === lastSent;
  if (warned !== null && (current !== warned || current === original || ownEdit)) setWarned(null);
  const warning = current === warned && current !== original && !ownEdit ? current : null;

  useLayoutEffect(() => {
    if (ownEdit) onOriginal(current);
  }, [current, onOriginal, ownEdit]);

  useLayoutEffect(() => {
    confirmAfter.current = warning === null ? Infinity : performance.now() + confirmDelay;
  }, [warning]);

  const tooSoon = () => warning !== null && performance.now() < confirmAfter.current;

  return {
    warnBeforeSave() {
      if (current === original || ownEdit) return false;
      if (warning !== null) return tooSoon();
      setWarned(current);
      box.current?.focus({ preventScroll: true });
      return true;
    },
    guardSaveKey: (event: KeyboardEvent<HTMLButtonElement>) => {
      if ((event.key === 'Enter' || event.key === ' ') && (event.repeat || tooSoon())) event.preventDefault();
    },
    warning,
    reset: () => { setWarned(null); },
  };
}

// Use the editor's usual nearest scroll. If it is taller than the view, the
// newer text gives up what is missing, down to two lines: it scrolls, and the
// rest doesn't. If that is not enough, show the bottom of the draft when there
// is room, with the warning and actions first.
export function revealEditor(editor: HTMLElement | null, warning: string | null) {
  if (editor === null || typeof editor.scrollIntoView !== 'function') return;
  const log = editor.closest<HTMLElement>('.log, .dm-log, .thread-page .thread-view');
  // The pixels are for the margin kept under the editor and for fractions.
  const room = Math.min(window.innerHeight, log?.clientHeight ?? Infinity) - 4;
  const quote = editor.querySelector<HTMLElement>('.edit-conflict-quote');
  if (quote !== null) {
    quote.style.maxBlockSize = '';
    const over = editor.offsetHeight - room;
    if (over > 0) quote.style.maxBlockSize = `max(2lh, ${String(quote.offsetHeight - over)}px)`;
  }
  const target = warning !== null && editor.offsetHeight > room
    ? editor.querySelector<HTMLElement>('.editor-actions') ?? editor
    : editor;
  target.scrollIntoView({ block: target === editor ? 'nearest' : 'end', behavior: 'instant' });
}

export function EditConflictNotice({ body }: { readonly body: string | null }) {
  return (
    <>
      {body === null ? null : (
        <div className="edit-conflict-quote" dir="auto" role="region" aria-label="Newer message text" aria-live="off" tabIndex={0}>
          {body}
        </div>
      )}
      <p role="status" className={body === null ? 'vh' : 'hint edit-conflict'}>
        {body === null ? null : 'This message changed while you were editing. Save again to replace it.'}
      </p>
    </>
  );
}
