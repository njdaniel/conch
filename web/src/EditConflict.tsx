import { useState, type RefObject } from 'react';

// Check the text the page holds. A second Save confirms only the text shown.
export function useEditConflict(original: string, current: string, box: RefObject<HTMLTextAreaElement | null>) {
  const [warned, setWarned] = useState<string | null>(null);
  return {
    warnBeforeSave() {
      if (current === original || current === warned) return false;
      setWarned(current);
      box.current?.focus({ preventScroll: true });
      return true;
    },
    warning: current === warned && current !== original ? current : null,
    reset: () => { setWarned(null); },
  };
}

export function EditConflictNotice({ body }: { readonly body: string | null }) {
  return (
    <>
      <p role="status" className={body === null ? 'vh' : 'hint'}>
        {body === null ? null : 'This message changed while you were editing. Save again to replace it.'}
      </p>
      {body === null ? null : <q className="body" dir="auto" aria-live="off">{body}</q>}
    </>
  );
}
