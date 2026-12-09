// The card any approval in a channel is drawn as (issue #2688, UX-20): who
// asked, what it asks, the options, the deadline and who can decide, from the
// server's own approval object (GET /v1/approvals), never from a message. A
// viewer who decides in the channel chooses an option with a reason; anyone
// else sees the same card without controls and the terminal command.
//
// Once the approval is no longer open, the card says how it ended from the
// server's resolution (GET /v1/approvals/{id}): who decided, when and why.
// Nothing an agent wrote in the channel is read for that, and the card is not
// drawn as decided until the server's record says so: a decision this page
// sent shows only that it was sent until the record comes.
//
// Everything here is drawn as text: the title, body and reasons are other
// people's words.
import { useState } from 'react';
import { personRefusal } from './admin/PersonActions';
import * as api from './api';
import { IdentityMarks } from './Identity';
import type { ApprovalResolutionV1, ApprovalV1, Option } from './schema/approval';
import { dateTimeOf, timeOf } from './time';
import type { Person } from './useLiveChannel';

// What the page knows of an approval's end: nothing yet (open), that the
// server no longer lists it but its record has not been read (closing), or
// the record itself (resolved).
export type ApprovalRecord =
  | { readonly kind: 'open' }
  | { readonly kind: 'closing' }
  | { readonly kind: 'resolved'; readonly resolution: ApprovalResolutionV1 };

const nameOf = (people: ReadonlyMap<number, Person>, id: number): string => people.get(id)?.name ?? `#${String(id)}`;

// The server decides an outcome by an option's kind, not its label, and the
// label is the requester's own words: an agent could label an approving
// option "Deny". So every option is drawn as the kind, in this client's own
// fixed words, then the label; a label with nothing visible in it, or one
// that only repeats the word, is left out.
const kindWord: Readonly<Record<Option['kind'], string>> = {
  approve: 'Approve',
  reject: 'Reject',
  custom: 'Other',
};

// Whitespace, and the characters that draw nothing: zero-width spaces and
// joiners, the word joiner, the byte-order mark, the soft hyphen and the
// bidirectional controls.
const invisible = /[\s\u00AD\u180E\u200B-\u200F\u202A-\u202E\u2060-\u2064\u2066-\u2069\uFEFF]/g;

export function optionText(option: Pick<Option, 'kind' | 'label'>): string {
  const word = kindWord[option.kind];
  const seen = option.label.replace(invisible, '');
  // Nothing visible, or the kind's own word again: the word alone.
  return seen === '' || seen.toLowerCase() === word.toLowerCase() ? word : `${word}: ${option.label.trim()}`;
}

const optionClass: Readonly<Record<Option['kind'], string | undefined>> = {
  approve: 'primary',
  reject: 'danger',
  custom: undefined,
};

const outcomeWord: Readonly<Record<ApprovalResolutionV1['outcome'], string>> = {
  approved: 'Approved',
  rejected: 'Rejected',
  custom: 'Decided',
  expired: 'Expired',
};

// resolvedLines are the server's resolution as sentences: "Approved by alice ·
// 01:37 · reason" for each decision cast, or the expiry with its time.
export function resolvedLines(resolution: ApprovalResolutionV1, options: readonly Option[], people: ReadonlyMap<number, Person>): string[] {
  if (resolution.outcome === 'expired' || resolution.decisions.length === 0) {
    return [`${outcomeWord[resolution.outcome]} · ${timeOf(resolution.resolved_at)}`];
  }
  return resolution.decisions.map((d) => {
    const option = options.find((o) => o.id === d.option_id);
    const verb = option?.kind === 'approve' ? 'Approved' : option?.kind === 'reject' ? 'Rejected' : `Chose “${option === undefined ? d.option_id : optionText(option)}”`;
    return `${verb} by ${nameOf(people, d.principal_id)} · ${timeOf(d.at)} · ${d.reason}`;
  });
}

const dataText = (data: unknown): string => (data === undefined || data === null ? 'none' : JSON.stringify(data, null, 2));

export function ApprovalRequestCard({
  approval,
  record,
  people,
  viewer,
  readOnly,
  onSent,
  onDismiss,
  onUnauthorized,
}: {
  readonly approval: ApprovalV1;
  readonly record: ApprovalRecord;
  readonly people: ReadonlyMap<number, Person>;
  readonly viewer: number;
  // The viewer may see this approval but not decide it (read_only).
  readonly readOnly: boolean;
  // A decision was taken by the server: read the approval again.
  readonly onSent: (id: number) => void;
  // Forget a decided card.
  readonly onDismiss: (id: number) => void;
  readonly onUnauthorized?: (() => void) | undefined;
}) {
  const [reason, setReason] = useState('');
  const [busy, setBusy] = useState(false);
  const [sent, setSent] = useState<string | null>(null);
  const [line, setLine] = useState<string | null>(null);
  const requester = people.get(approval.requester_id);
  const me = people.get(viewer);
  // Who decides is shown to a viewer who manages the channel; anyone else
  // sees it on their own row alone (the server's rule, issue #450), so the
  // card names people only when the list says it for others too.
  const humans = [...people.entries()].filter(([, p]) => p.kind === 'human' && p.guest === undefined);
  const known = humans.some(([id, p]) => id !== viewer && p.can_decide !== undefined);
  const deciders = humans.filter(([, p]) => p.can_decide === true).map(([id, p]) => (id === viewer ? `${p.name} (you)` : p.name));
  // The viewer's own right, from their row; read_only says no while open.
  const viewerDecides = me?.can_decide === true && !readOnly;
  const whoDecides = known && deciders.length > 0 ? deciders.join(', ') : viewerDecides ? 'You, and anyone else who decides approvals in this channel' : 'People who decide approvals in this channel';
  const resolved = record.kind === 'resolved' ? record.resolution : null;
  const open = record.kind === 'open' && (approval.state === 'pending' || approval.state === 'escalated');
  const controls = open && !readOnly && sent === null;
  const reasonId = `approval-${String(approval.id)}-reason`;

  function decide(option: Option) {
    if (busy) return;
    const why = reason.trim();
    if (why === '') {
      setLine('Give a reason first: it is kept with your decision.');
      document.getElementById(reasonId)?.focus();
      return;
    }
    setBusy(true);
    setLine(null);
    void api.castDecision(approval.id, viewer, option.id, why).then((result) => {
      setBusy(false);
      if (result.ok) {
        setSent(`You chose: ${optionText(option)}. Waiting for the server's record.`);
        onSent(approval.id);
        return;
      }
      if (result.failure === 'unauthorized') {
        onUnauthorized?.();
        return;
      }
      setLine(personRefusal(result, 'Nothing was decided.'));
    });
  }

  const status = resolved !== null ? outcomeWord[resolved.outcome] : record.kind === 'closing' ? 'No longer open' : approval.state === 'escalated' ? 'Waiting · escalated' : 'Waiting for a decision';

  return (
    <article className={`approval-card approval-request${resolved === null ? '' : ` approval-${resolved.outcome}`}`} aria-label={`Approval #${String(approval.id)}`}>
      <div className="approval-head">
        <span className="approval-status" data-state={resolved?.outcome ?? record.kind}>
          {status}
        </span>
        <span className="approval-title">{approval.title}</span>
      </div>
      <dl>
        <dt>Requested by</dt>
        <dd>
          {requester === undefined ? (
            `#${String(approval.requester_id)} · no longer in this channel`
          ) : (
            <>
              {requester.name} <IdentityMarks kind={requester.kind} only={['agent']} />
            </>
          )}
        </dd>
        {approval.body === '' ? null : (
          <>
            <dt>What it asks</dt>
            <dd className="approval-body">{approval.body}</dd>
          </>
        )}
        {approval.payload === undefined ? null : (
          <>
            <dt>Action</dt>
            <dd>
              <code>{approval.payload.schema}</code>
              <details>
                <summary>Details</summary>
                <pre>{dataText(approval.payload.data)}</pre>
              </details>
            </dd>
          </>
        )}
        <dt>Options</dt>
        <dd>{approval.options.map(optionText).join(' · ')}</dd>
        <dt>Deadline</dt>
        <dd>{dateTimeOf(approval.deadline)}</dd>
        <dt>Who can decide</dt>
        <dd>
          {whoDecides}
          {approval.quorum > 1 ? ` (${String(approval.quorum)} needed)` : ''}
          {viewerDecides ? (
            <span className="approval-you">
              {' '}
              <IdentityMarks id={viewer} viewer={viewer} kind={me.kind ?? 'human'} can_decide only={['you', 'approver']} />
            </span>
          ) : null}
        </dd>
      </dl>
      {resolved === null ? null : (
        <ul className="approval-resolution" aria-label="Decision">
          {resolvedLines(resolved, approval.options, people).map((text, i) => (
            <li key={i}>{text}</li>
          ))}
        </ul>
      )}
      {controls ? (
        <div className="approval-decide">
          <label htmlFor={reasonId}>Reason</label>
          <textarea
            id={reasonId}
            rows={2}
            value={reason}
            disabled={busy}
            onChange={(event) => {
              setReason(event.currentTarget.value);
            }}
          />
          <div className="actions">
            {approval.options.map((option) => (
              <button
                key={option.id}
                type="button"
                className={optionClass[option.kind]}
                disabled={busy}
                onClick={() => {
                  decide(option);
                }}
              >
                {optionText(option)}
              </button>
            ))}
          </div>
        </div>
      ) : null}
      {open && readOnly ? (
        <p className="hint">
          You can see this request but do not decide approvals in this channel. From a terminal: <code>conch approvals</code>
        </p>
      ) : null}
      {sent === null || resolved !== null ? null : <p role="status">{sent}</p>}
      {line === null ? null : (
        <p role="status" className="notice">
          {line}
        </p>
      )}
      {resolved === null ? null : (
        <div className="actions">
          <button
            type="button"
            onClick={() => {
              onDismiss(approval.id);
            }}
          >
            Dismiss
          </button>
        </div>
      )}
    </article>
  );
}
