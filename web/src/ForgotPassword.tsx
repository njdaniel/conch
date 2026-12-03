import { useEffect, useId, useRef, useState, type SyntheticEvent } from 'react';
import * as api from './api';
import type { RecoveryInstructionsV1 } from './schema/generated';

export function ForgotPassword({ origin, initialName, onBack }: {
  readonly origin: string;
  readonly initialName: string;
  readonly onBack: () => void;
}) {
  const id = useId();
  const heading = useRef<HTMLHeadingElement>(null);
  const back = useRef<HTMLButtonElement>(null);
  const [instructions, setInstructions] = useState<RecoveryInstructionsV1 | null | undefined>(undefined);
  const [name, setName] = useState(initialName);
  const [state, setState] = useState<'form' | 'sending' | 'sent' | 'rate_limited' | 'failed'>('form');

  useEffect(() => {
    heading.current?.focus();
    let live = true;
    void api.recoveryInstructions().then((result) => {
      if (live) setInstructions(result.ok ? result.value : null);
    });
    return () => {
      live = false;
    };
  }, []);

  useEffect(() => {
    if (state === 'sent') back.current?.focus();
  }, [state]);

  function submit(event: SyntheticEvent) {
    event.preventDefault();
    if (state === 'sending' || name.trim() === '') return;
    setState('sending');
    void api.requestPasswordRecovery(name.trim()).then(setState);
  }

  return (
    <main className="signin">
      <h1 ref={heading} tabIndex={-1}>Forgot password?</h1>
      <p>Server: <code>{origin}</code></p>
      {instructions === null ? <p className="hint">Could not load the server’s recovery instructions.</p> : null}
      {instructions?.instructions ? <p className="recovery-instructions-text">{instructions.instructions}</p> : null}
      {instructions?.operator_help ? <p className="hint recovery-instructions-text">{instructions.operator_help}</p> : null}
      {state === 'sent' ? null : (
        <form method="post" onSubmit={submit}>
          <label htmlFor={id}>Name</label>
          <input
            id={id}
            name="username"
            autoComplete="username"
            autoCapitalize="off"
            autoCorrect="off"
            spellCheck={false}
            required
            value={name}
            onChange={(event) => {
              setName(event.currentTarget.value);
            }}
          />
          <button type="submit" disabled={state === 'sending' || name.trim() === ''}>
            {state === 'sending' ? 'Sending…' : 'Request password help'}
          </button>
        </form>
      )}
      <p role="status" className={state === 'rate_limited' || state === 'failed' ? 'notice' : undefined}>
        {state === 'sent' ? 'If the account exists, the operator has been asked.' : null}
        {state === 'rate_limited' ? 'Too many requests. Try again later.' : null}
        {state === 'failed' ? 'Could not send the request. Try again.' : null}
      </p>
      <div className="actions">
        <button ref={back} type="button" onClick={onBack}>Back to sign in</button>
      </div>
    </main>
  );
}
