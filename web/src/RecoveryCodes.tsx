import { useEffect, useId, useRef, useState } from 'react';
import * as api from './api';

export function RecoveryCodes({ onUnauthorized }: { readonly onUnauthorized: () => void }) {
  const id = useId();
  const lifecycle = useRef<AbortController | null>(null);
  const [remaining, setRemaining] = useState<number | null>(null);
  const [codes, setCodes] = useState<readonly string[] | null>(null);
  const [confirm, setConfirm] = useState(false);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState('');

  useEffect(() => {
    const controller = new AbortController();
    lifecycle.current = controller;
    void api.recoveryCodeStatus(controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok) setRemaining(result.value.remaining);
      else if (result.failure === 'unauthorized') onUnauthorized();
    });
    return () => { controller.abort(); };
  }, [onUnauthorized]);

  function generate() {
    const signal = lifecycle.current?.signal;
    if (signal === undefined || busy) return;
    setBusy(true);
    setProblem('');
    void api.generateRecoveryCodes(signal).then((result) => {
      if (signal.aborted) return;
      setBusy(false);
      if (result.ok) {
        setCodes(result.value.codes);
        setRemaining(result.value.codes.length);
        setConfirm(false);
      } else if (result.failure === 'unauthorized') {
        onUnauthorized();
      } else {
        setProblem(result.code === 'reauth_required' ? 'Confirm your sign-in to generate recovery codes.' : 'Could not generate recovery codes. Try again.');
        void api.recoveryCodeStatus(signal).then((status) => {
          if (!signal.aborted && status.ok) setRemaining(status.value.remaining);
        });
      }
    });
  }

  if (remaining === null) return null;
  return (
    <section aria-labelledby={id}>
      <h3 id={id}>Recovery codes</h3>
      <p>{remaining} recovery codes remaining.</p>
      {codes !== null ? (
        <div role="group" aria-label="New recovery codes">
          <p role="status">Save these codes somewhere safe. You will only see them once.</p>
          <ul>
            {codes.map((code) => <li key={code}><code>{code}</code></li>)}
          </ul>
          <button type="button" onClick={() => { setCodes(null); }}>Done</button>
        </div>
      ) : confirm ? (
        <div className="actions">
          <p>Generating new codes will invalidate your current set.</p>
          <button type="button" onClick={generate} disabled={busy}>Replace recovery codes</button>
          <button type="button" onClick={() => { setConfirm(false); }} disabled={busy}>Cancel</button>
        </div>
      ) : (
        <button type="button" disabled={busy} onClick={remaining > 0 ? () => { setConfirm(true); } : generate}>
          {remaining > 0 ? 'Generate new recovery codes' : 'Generate recovery codes'}
        </button>
      )}
      {problem === '' ? null : <p className="notice" role="status">{problem}</p>}
    </section>
  );
}
