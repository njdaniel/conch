// The confirmation before a switch ends an operator's window-only sign-in
// (issue #2724). ADR-012 keeps such a sign-in to its window, so main refuses
// the switch until the person confirms; then it ends the sign-in and tells
// the server. The server list and the invite choice both show this.
import { useId } from 'react';

import { operatorLeave } from './text';

interface Props {
  // The active profile's host: the server whose sign-in ends.
  readonly server: string;
  // Main's help page for staying signed in (ProfilesView.keepHelp).
  readonly help: string | null;
  readonly busy: boolean;
  readonly onConfirm: () => void;
  readonly onStay: () => void;
}

export function OperatorLeave({ server, help, busy, onConfirm, onStay }: Props) {
  const id = useId();
  return (
    <div className="desktop-server-confirm" role="alertdialog" aria-label="Leave your operator sign-in" aria-describedby={id}>
      <p id={id}>{operatorLeave.line(server)}</p>
      {help === null ? null : (
        <a className="hint" href={help} target="_blank" rel="noopener noreferrer">
          {operatorLeave.help}
        </a>
      )}
      <button type="button" disabled={busy} onClick={onConfirm}>
        {operatorLeave.confirm}
      </button>
      <button type="button" onClick={onStay}>
        {operatorLeave.stay}
      </button>
    </div>
  );
}
