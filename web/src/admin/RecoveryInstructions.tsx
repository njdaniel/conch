import { useEffect, useId, useRef, useState, type SyntheticEvent } from 'react';
import * as api from '../api';
import { busyButton } from '../busyButton';
import { lostAnswer, writeRefusalLine } from './permissions';

const maxBytes = 2048;

export function RecoveryInstructions({ onUnauthorized }: { readonly onUnauthorized: () => void }) {
  const id = useId();
  const [saved, setSaved] = useState<string | null>(null);
  const [draft, setDraft] = useState('');
  const [busy, setBusy] = useState(false);
  const status = useRef<HTMLParagraphElement>(null);
  const [line, setLine] = useState('');
  const [attempt, setAttempt] = useState(0);
  const writing = useRef<AbortController | null>(null);
  const tooLong = new TextEncoder().encode(draft).length > maxBytes;

  useEffect(() => {
    let live = true;
    void api.recoveryInstructions().then((result) => {
      if (!live) return;
      if (result.ok) {
        setSaved(result.value.instructions);
        setDraft(result.value.instructions);
      } else setLine('Could not load recovery instructions.');
    });
    return () => {
      live = false;
      writing.current?.abort();
    };
  }, [attempt]);

  async function save(event: SyntheticEvent) {
    event.preventDefault();
    if (writing.current !== null || saved === null || draft === saved || tooLong) return;
    const controller = new AbortController();
    writing.current = controller;
    setBusy(true);
    setLine('');
    const result = await api.putRecoveryInstructions(draft, controller.signal);
    if (controller.signal.aborted) return;
    writing.current = null;
    setBusy(false);
    if (result.ok) {
      setSaved(draft);
      setLine(draft === '' ? 'Recovery instructions cleared.' : 'Recovery instructions saved.');
      // Save is off again now, so the line that says so takes the focus.
      status.current?.focus();
    } else if (result.failure === 'unauthorized') onUnauthorized();
    else {
      setLine(writeRefusalLine(result, 'Could not confirm the change to recovery instructions.', 'the recovery instructions were changed'));
      if (!lostAnswer(result)) return;
      // What the server holds is read again; what was typed stays.
      const again = await api.recoveryInstructions();
      if (again.ok) setSaved(again.value.instructions);
    }
  }

  return (
    <form className="recovery-instructions-form" onSubmit={(event) => { void save(event); }}>
      <label htmlFor={id}><strong>Recovery instructions</strong></label>
      <p className="hint" id={`${id}-hint`}>Public text on the Forgot password screen. Leave it blank to clear it.</p>
      <textarea
        id={id}
        aria-describedby={tooLong ? `${id}-hint ${id}-limit` : `${id}-hint`}
        aria-invalid={tooLong}
        rows={4}
        disabled={saved === null || busy}
        value={draft}
        onChange={(event) => {
          setDraft(event.currentTarget.value);
          setLine('');
        }}
      />
      {tooLong ? <p className="notice" id={`${id}-limit`} role="status">Use at most {maxBytes} bytes.</p> : null}
      <div className="actions">
        {saved === null && line !== '' ? (
          <button type="button" onClick={() => {
            setLine('');
            setAttempt((now) => now + 1);
          }}>Try again</button>
        ) : (
          <button type="submit" disabled={saved === null || draft === saved || tooLong} {...busyButton(busy)}>{busy ? 'Saving…' : 'Save recovery instructions'}</button>
        )}
      </div>
      <p ref={status} role="status" tabIndex={-1}>{line || (saved === null ? 'Loading recovery instructions…' : '')}</p>
    </form>
  );
}
