import { useEffect, useRef, useState } from 'react';
import * as api from '../api';
import { busyButton } from '../busyButton';
import { deviceLink } from '../route';
import type { RecoveryRequestV1 } from '../schema/generated';
import { dateTimeOf } from '../time';
import { LinkForm, resetLinkNote } from './PersonActions';
import { SecretPanel } from './SecretOnce';
import { refusalLine } from './permissions';

type Queue = readonly RecoveryRequestV1[] | 'failed' | null;

export function useRecoveryQueue(enabled: boolean, opened: boolean, onUnauthorized: () => void) {
  const [queue, setQueue] = useState<Queue>(null);
  const [refresh, setRefresh] = useState(0);

  useEffect(() => {
    setQueue(null);
    if (!enabled) return;
    const controller = new AbortController();
    void api.listRecoveryRequests(controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok) setQueue(result.value);
      else if (result.failure === 'unauthorized') onUnauthorized();
      else setQueue('failed');
    });
    return () => {
      controller.abort();
    };
  }, [enabled, opened, refresh, onUnauthorized]);

  return {
    queue,
    retry: () => {
      setRefresh((tick) => tick + 1);
    },
    remove: (id: number) => {
      setQueue((now) => (now === 'failed' || now === null ? now : now.filter((request) => request.id !== id)));
    },
  };
}

export function RecoveryRequests({ origin, state, onUnauthorized }: {
  readonly origin: string;
  readonly state: ReturnType<typeof useRecoveryQueue>;
  readonly onUnauthorized: () => void;
}) {
  const { queue, retry, remove } = state;
  const [target, setTarget] = useState<RecoveryRequestV1 | null>(null);
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState('');
  const [issued, setIssued] = useState<{ readonly name: string; readonly link: api.IssuedSignInLink } | null>(null);
  const group = useRef<HTMLDivElement>(null);
  const confirm = useRef<HTMLDivElement>(null);
  const secret = useRef<HTMLDivElement>(null);
  const opener = useRef<HTMLButtonElement | null>(null);
  const writing = useRef<AbortController | null>(null);

  useEffect(() => () => writing.current?.abort(), []);
  useEffect(() => {
    if (target !== null) confirm.current?.querySelector<HTMLButtonElement>('button.cancel')?.focus();
    else if (opener.current !== null) {
      opener.current.focus();
      opener.current = null;
    }
  }, [target]);
  useEffect(() => {
    if (issued !== null) secret.current?.querySelector<HTMLButtonElement>('button:not(:disabled)')?.focus();
  }, [issued]);

  async function act(request: RecoveryRequestV1, issue: boolean) {
    if (writing.current !== null) return;
    const controller = new AbortController();
    writing.current = controller;
    setBusy(true);
    setLine('');
    const result = issue
      ? await api.issueRecoveryResetLink(request.id, controller.signal)
      : await api.dismissRecoveryRequest(request.id, controller.signal);
    if (controller.signal.aborted) return;
    writing.current = null;
    setBusy(false);
    if (result.ok) {
      opener.current = null;
      setTarget(null);
      remove(request.id);
      if (result.value === null) {
        setLine(`Dismissed the request for ${request.name}.`);
      } else {
        setIssued({ name: request.name, link: result.value });
        setLine(`Reset link made. It works once and expires ${dateTimeOf(result.value.expiresAt)}.`);
      }
      group.current?.focus();
    } else if (result.failure === 'unauthorized') {
      onUnauthorized();
    } else if (result.code === 'recovery_request_not_found') {
      opener.current = null;
      setTarget(null);
      if (issue) retry();
      else remove(request.id);
      setLine(issue ? 'A reset link is no longer available for this request.' : 'This request is no longer available.');
      group.current?.focus();
    } else {
      setLine(result.code === 'rate_limited'
        ? 'Too many requests. Try again later.'
        : refusalLine(result, issue ? 'Could not confirm that a reset link was made.' : 'Could not confirm dismissal.'));
    }
  }

  return (
    <div ref={group} className="recovery-queue" role="group" aria-label="Pending recovery requests" tabIndex={-1}>
      {queue === null ? <p role="status">Loading recovery requests…</p> : null}
      {queue === 'failed' ? (
        <div>
          <p role="alert">Could not load recovery requests.</p>
          <button type="button" onClick={retry}>Try again</button>
        </div>
      ) : null}
      {queue !== null && queue !== 'failed' && queue.length === 0 ? <p>No pending recovery requests.</p> : null}
      {queue !== null && queue !== 'failed' && queue.length > 0 ? (
        <ul className="recovery-rows">
          {queue.map((request) => (
            <li key={request.id}>
              <strong>{request.name}</strong>
              <div className="hint"><time dateTime={request.at}>{dateTimeOf(request.at)}</time> · {request.address}</div>
              {target?.id === request.id ? (
                <div ref={confirm}>
                  <LinkForm
                    name={request.name}
                    busy={busy}
                    resetOnly
                    onCancel={() => {
                      setTarget(null);
                      setLine('');
                    }}
                    onSubmit={() => { void act(request, true); }}
                  />
                </div>
              ) : null}
              <div className="actions">
                <button
                  type="button"
                  aria-label={`Issue reset link for ${request.name}`}
                  disabled={busy || target !== null || issued !== null}
                  onClick={(event) => {
                    opener.current = event.currentTarget;
                    setLine('');
                    setTarget(request);
                  }}
                >
                  Issue reset link
                </button>
                <button type="button" aria-label={`Dismiss request for ${request.name}`} disabled={target !== null || issued !== null} {...busyButton(busy)} onClick={() => { void act(request, false); }}>
                  Dismiss
                </button>
              </div>
            </li>
          ))}
        </ul>
      ) : null}
      <p role="status">{line}</p>
      {issued === null ? null : (
        <div ref={secret}>
          <SecretPanel
            label={`Reset link for ${issued.name}`}
            value={deviceLink(origin, issued.link.secret)}
            note={resetLinkNote}
            onDone={() => {
              setIssued(null);
              group.current?.focus();
            }}
          />
        </div>
      )}
    </div>
  );
}
