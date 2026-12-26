// The confirmation before a switch leaves a live call (issue #2726). Main
// refuses a switch while a channel call, a private call or an own share is
// live (it is never ended silently); this asks, and the confirmation goes
// back to main with the person's own click. Stay here has the focus and is
// what Escape picks.
import { useEffect, useId, useRef, type KeyboardEvent } from 'react';

import { callLeave } from './text';

interface Props {
  // The server being switched to (its saved name).
  readonly target: string;
  // Main's display string for the call: "#lounge on Camp Conch".
  readonly where: string;
  // Only a share is live, no voice.
  readonly sharing?: boolean;
  // The active server's host, named when the switch also ends an operator's
  // window-only sign-in (one dialog asks for both).
  readonly operatorServer?: string;
  readonly busy: boolean;
  readonly onConfirm: () => void;
  readonly onStay: () => void;
}

export function CallLeave({ target, where, sharing = false, operatorServer, busy, onConfirm, onStay }: Props) {
  const id = useId();
  const stay = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    stay.current?.focus();
  }, []);
  function onKey(event: KeyboardEvent<HTMLElement>): void {
    if (event.key !== 'Escape' || event.defaultPrevented) return;
    event.preventDefault();
    onStay();
  }
  return (
    <div className="desktop-server-confirm" role="alertdialog" aria-label={callLeave.name} aria-describedby={id} onKeyDown={onKey}>
      <p id={id}>
        <strong>{callLeave.title(target)}</strong> {callLeave.line(where, sharing)}
        {operatorServer === undefined ? null : ` ${callLeave.alsoOperator(operatorServer)}`}
      </p>
      <button type="button" disabled={busy} onClick={onConfirm}>
        {callLeave.confirm}
      </button>
      <button type="button" ref={stay} onClick={onStay}>
        {callLeave.stay}
      </button>
    </div>
  );
}
