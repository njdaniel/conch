// Copying a message's text, its link or its original, for a channel's rows and
// a direct conversation's: the outcome for the row's status line, and, where
// the clipboard refuses, a field with the text selected to copy by hand.
//
// Input: whether the message is removed (then nothing of it is kept), and the
// button that has focus after a copy. It owns the request in flight: a late
// clipboard answer cannot restore content after a removal or an unmount.
import { useEffect, useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from 'react';
import { platform } from './platform';

export interface Copy {
  // copy puts value on the clipboard; done is what the row then says.
  readonly copy: (value: string, done: string) => void;
  readonly notice: string;
  readonly manual: ReactNode | null;
}

export function useCopy(removed: boolean, button: RefObject<HTMLElement | null>): Copy {
  const [notice, setNotice] = useState('');
  const [manual, setManual] = useState<string | null>(null);
  const field = useRef<HTMLTextAreaElement>(null);
  const latest = useRef(0);
  useLayoutEffect(() => {
    if (removed) {
      setManual(null);
      setNotice('');
    }
    return () => { latest.current++; };
  }, [removed]);
  useEffect(() => {
    if (manual !== null) { field.current?.focus(); field.current?.select(); }
  }, [manual]);
  function copy(value: string, done: string) {
    if (removed) return;
    const request = ++latest.current;
    setManual(null);
    button.current?.focus();
    void Promise.resolve().then(() => platform.services.copyText(value)).then(() => {
      if (request === latest.current) setNotice(done);
    }).catch(() => {
      if (request !== latest.current) return;
      setNotice('Clipboard unavailable. Copy the selected text.');
      setManual(value);
    });
  }
  return {
    copy,
    notice: removed ? '' : notice,
    manual: removed || manual === null ? null : <label>Copy manually<textarea ref={field} readOnly value={manual} onFocus={(event) => { event.currentTarget.select(); }} /></label>,
  };
}
