import { useEffect, useRef, useState } from 'react';
import * as api from './api';
import { busyButton } from './busyButton';

export function RecoveryCodes({ onUnauthorized }: { readonly onUnauthorized: () => void }) {
  const lifecycle = useRef<AbortController | null>(null);
  const [remaining, setRemaining] = useState<number | null>(null);
  const [statusProblem, setStatusProblem] = useState<string | null>(null);
  const [reads, setReads] = useState(0);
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
      else setStatusProblem(result.failure === 'network' ? 'Cannot reach the server.' : 'Could not read your recovery codes.');
    });
    return () => { controller.abort(); };
  }, [onUnauthorized, reads]);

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

  if (remaining === null) {
    if (statusProblem === null) return <p className="empty" role="status">Loading recovery codes…</p>;
    return (
      <>
        <p className="notice" role="alert">{statusProblem}</p>
        <button type="button" onClick={() => {
          setStatusProblem(null);
          setReads((n) => n + 1);
        }}>Retry</button>
      </>
    );
  }
  return (
    <>
      {remaining === 0 ? (
        <p className="notice" role="alert">
          You have no recovery codes. Without them, you cannot get back in if you lose your password. Make new ones now.
        </p>
      ) : (
        <p className={remaining <= 2 ? 'caution' : undefined}>
          {remaining === 1 ? '1 recovery code remaining.' : `${String(remaining)} recovery codes remaining.`}
          {remaining <= 2 ? ' Running low: make new ones soon.' : ''}
        </p>
      )}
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
          <button type="button" onClick={generate} {...busyButton(busy)}>Replace recovery codes</button>
          <button type="button" onClick={() => { setConfirm(false); }} disabled={busy}>Cancel</button>
        </div>
      ) : (
        <button type="button" {...busyButton(busy)} onClick={remaining > 0 ? () => { setConfirm(true); } : generate}>
          {remaining > 0 ? 'Generate new recovery codes' : 'Generate recovery codes'}
        </button>
      )}
      {problem === '' ? null : <p className="notice" role="status">{problem}</p>}
    </>
  );
}
