import { useEffect, useId, useRef, useState, type SyntheticEvent } from 'react';
import * as api from './api';
import { passwordProblem } from './CreateAccount';
import { waitWords } from './Invite';
import { NewPassword } from './Settings';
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
  const [usingCode, setUsingCode] = useState(false);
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
      {usingCode ? (
        <RecoveryCodeForm name={name} onName={setName} />
      ) : state === 'sent' ? null : (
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
      {usingCode ? null : <p role="status" className={state === 'rate_limited' || state === 'failed' ? 'notice' : undefined}>
        {state === 'sent' ? 'If the account exists, the operator has been asked.' : null}
        {state === 'rate_limited' ? 'Too many requests. Try again later.' : null}
        {state === 'failed' ? 'Could not send the request. Try again.' : null}
      </p>}
      <div className="actions">
        <button type="button" onClick={() => { setUsingCode(!usingCode); }} disabled={state === 'sending'}>
          {usingCode ? 'Request help from an operator' : 'Use a recovery code'}
        </button>
        <button ref={back} type="button" onClick={onBack}>Back to sign in</button>
      </div>
    </main>
  );
}

function RecoveryCodeForm({ name, onName }: { readonly name: string; readonly onName: (name: string) => void }) {
  const id = useId();
  const nameField = useRef<HTMLInputElement>(null);
  const recoveryCode = useRef<HTMLInputElement>(null);
  const totp = useRef<HTMLInputElement>(null);
  const chosen = useRef<HTMLInputElement>(null);
  const again = useRef<HTMLInputElement>(null);
  const success = useRef<HTMLHeadingElement>(null);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);

  useEffect(() => { nameField.current?.focus(); }, []);
  useEffect(() => { if (done) success.current?.focus(); }, [done]);

  function submit(event: SyntheticEvent) {
    event.preventDefault();
    if (busy || name.trim() === '') return;
    const password = chosen.current?.value ?? '';
    const mismatch = passwordProblem(password, again.current?.value ?? '');
    setProblem(mismatch);
    if (mismatch !== null) {
      chosen.current?.focus();
      return;
    }
    const code = recoveryCode.current?.value.trim() ?? '';
    const authenticator = totp.current?.value.trim() ?? '';
    for (const field of [recoveryCode, totp, chosen, again]) {
      if (field.current !== null) field.current.value = '';
    }
    // Only the new password was refused: the code is still good, and long to
    // type, so it comes back to its field (issue #3932). The authenticator's
    // code does not: the next try needs the one it shows then.
    const passwordRefused = (line: string) => {
      if (recoveryCode.current?.value === '') recoveryCode.current.value = code;
      setProblem(line);
      chosen.current?.focus();
    };
    setBusy(true);
    void api.redeemRecoveryCode({
      name: name.trim(), code, password, ...(authenticator === '' ? {} : { totp: authenticator }),
    }).then((result) => {
      setBusy(false);
      if (result.ok) {
        setDone(true);
      } else if (result.code === 'rate_limited') {
        setProblem(`Too many tries. Try again in ${waitWords(result.retryAfter)}.`);
      } else if (result.code === 'password_unacceptable') {
        passwordRefused('Choose a less common password that does not contain your name.');
      } else if (result.code === 'invalid_request' && /password/i.test(result.message ?? '')) {
        passwordRefused('That password cannot be used. Choose another.');
      } else if (result.failure === 'network') {
        setProblem('Could not confirm the reset. Try signing in with your new password.');
      } else {
        setProblem('The recovery details are invalid.');
      }
    });
  }

  if (done) {
    return <><h2 ref={success} tabIndex={-1}>Password reset</h2><p>Sign in with your new password.</p></>;
  }
  return (
    <form aria-label="Reset with a recovery code" method="post" onSubmit={submit}>
      <label htmlFor={`${id}-name`}>Name</label>
      <input id={`${id}-name`} ref={nameField} autoComplete="username" autoCapitalize="off"
        autoCorrect="off" spellCheck={false} required value={name} onChange={(event) => { onName(event.currentTarget.value); }} />
      <label htmlFor={`${id}-recovery`}>Recovery code</label>
      <input id={`${id}-recovery`} ref={recoveryCode} type="password" autoComplete="off" required />
      <label htmlFor={`${id}-totp`}>Authenticator code (operators only)</label>
      <input id={`${id}-totp`} ref={totp} type="text" inputMode="numeric" autoComplete="one-time-code" />
      <NewPassword chosen={chosen} again={again} />
      <button type="submit" disabled={busy}>{busy ? 'Resetting…' : 'Reset password'}</button>
      {problem === null ? null : <p className="notice" role="status">{problem}</p>}
    </form>
  );
}
