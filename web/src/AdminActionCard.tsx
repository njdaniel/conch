// The card an AI administrator's approval is drawn as (issue #1334,
// docs/design/ai-administrators.md §3.5.1): a conch.admin_action.v1 payload on
// an approval shows the action, the route it would run, the target, the
// parameters and the agent's reason, and the two buttons. The facts are the
// server's, derived from the stored action; the reason is the agent's own
// words and is labelled so, since anything an agent read may have written it.
// Everything here is drawn as text. Choosing a button casts the viewer's
// decision on the approval; the server decides whether they may.
import { useState } from 'react';
import { personRefusal } from './admin/PersonActions';
import * as api from './api';
import { noteDecided, settledBy, type Settled } from './useOpenApprovals';
import { optionText } from './ApprovalRequestCard';
import type { AdminActionV1 } from './schema/admin';
import type { ApprovalV1 } from './schema/approval';

const paramsText = (params: unknown): string => (params === undefined || params === null ? 'none' : JSON.stringify(params, null, 2));

export function AdminActionCard({
  approval,
  action,
  requester,
  viewer,
  readOnly = false,
  closing = false,
  settled,
  onUnauthorized,
}: {
  readonly approval: ApprovalV1;
  readonly action: AdminActionV1;
  // The agent's name, as the page knows it.
  readonly requester: string;
  readonly viewer: number;
  // The viewer may see this approval but not decide it.
  readonly readOnly?: boolean;
  // The server no longer lists it as open and its record has not been read
  // yet (issue #2688): no buttons, and no state the server has not given.
  readonly closing?: boolean;
  // What the server answered this viewer's decision on it earlier in this
  // page (issue #2689): a card drawn again offers no second vote.
  readonly settled?: Settled | undefined;
  readonly onUnauthorized?: (() => void) | undefined;
}) {
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState<string | null>(null);
  const [line, setLine] = useState<string | null>(null);
  const yes = approval.options.find((o) => o.kind === 'approve');
  const no = approval.options.find((o) => o.kind === 'reject');
  const earlier = settled?.kind === 'decided' ? settled : undefined;
  const chosen = earlier?.option === undefined ? undefined : approval.options.find((o) => o.id === earlier.option);
  const doneLine = done ?? (earlier === undefined ? null : chosen === undefined ? 'You have decided this request.' : `You chose: ${optionText(chosen)}.`);
  const open = (approval.state === 'pending' || approval.state === 'escalated') && doneLine === null && !readOnly && !closing;
  const target = action.target;

  function decide(option: { readonly id: string; readonly label: string } | undefined) {
    if (option === undefined || busy) return;
    setBusy(true);
    setLine(null);
    void api.castDecision(approval.id, viewer, option.id, `Decided from the browser: ${option.label}.`).then((result) => {
      setBusy(false);
      if (result.ok) {
        setDone(`You chose: ${option.label}.`);
        // Out of the waiting count at once (issue #2689).
        noteDecided(viewer, approval.id, { kind: 'decided', option: option.id });
        return;
      }
      if (result.failure === 'unauthorized') {
        onUnauthorized?.();
        return;
      }
      const how = settledBy(result.code);
      if (how !== null) noteDecided(viewer, approval.id, how);
      setLine(personRefusal(result, 'Nothing was decided.'));
    });
  }

  return (
    <article className="approval-card admin-action-card" aria-label="AI administrator request" data-approval={approval.id} tabIndex={-1}>
      <strong>{approval.title}</strong>
      <dl>
        <dt>Requested by</dt>
        <dd>{`${requester}, an AI administrator`}</dd>
        <dt>Action</dt>
        <dd>{action.action}</dd>
        <dt>Will run</dt>
        <dd>
          <code>{action.route}</code>
        </dd>
        <dt>Target</dt>
        <dd>{target === undefined ? 'the server' : `${target.kind} #${String(target.id)}${target.name === undefined ? '' : ` "${target.name}"`}`}</dd>
        <dt>Parameters</dt>
        <dd>
          <pre>{paramsText(action.params)}</pre>
        </dd>
        <dt>The agent&apos;s own words</dt>
        <dd>{action.reason === undefined || action.reason === '' ? 'It gave no reason.' : <q>{action.reason}</q>}</dd>
      </dl>
      <div>State: {closing ? 'no longer open; reading the outcome' : approval.state}</div>
      {open ? (
        <div className="actions">
          <button
            type="button"
            disabled={busy || yes === undefined}
            onClick={() => {
              decide(yes);
            }}
          >
            Run it
          </button>
          <button
            type="button"
            disabled={busy || no === undefined}
            onClick={() => {
              decide(no);
            }}
          >
            Do not run
          </button>
        </div>
      ) : null}
      {readOnly && !closing && approval.state !== 'resolved' ? <p className="hint">You can see this request; you do not decide in this channel.</p> : null}
      {doneLine === null ? null : <p role="status">{doneLine}</p>}
      {line === null ? null : (
        <p role="status" className="notice">
          {line}
        </p>
      )}
    </article>
  );
}
