// Settings → Permission history (Permissions V2 B7a-7, issue #3256;
// docs/design/permissions-v2/03-design.md §7 item 7, §3.2 Q11): the audit
// trail's permission changes, by category, newest first, from GET
// /v1/audit/permissions (issue #3253), for a holder of read_audit_log.
//
// It reads nothing until it is opened: every read is itself recorded
// (permission_audit_viewed), and anyone but an owner proves who they are
// first, as for the export. Show older pages through the category with the
// server's cursor. Each row is in words (auditWords.ts); an action this page
// does not know is shown by its name. The rows are the server's as stored:
// nothing is hidden or added here.
import { useCallback, useEffect, useId, useRef, useState } from 'react';
import * as api from '../api';
import { busyButton } from '../busyButton';
import type { AuditEventV1, KnownPermissionAuditCategory } from '../schema/generated';
import { dateTimeOf } from '../time';
import { actionLine, actorWords, auditCategories, knowsAction, subjectWords, type AuditNames } from './auditWords';

const refusals: Readonly<Record<string, string>> = {
  forbidden: 'Permission history is not open to you on this server.',
  permission_denied: 'Permission history is not open to you on this server.',
  reauth_required: 'Confirm it is you to read the permission history.',
  invalid_request: 'The server does not know that category.',
  rate_limited: 'Too many reads. Try again in a moment.',
};

function refusalOf(result: api.InviteRefusal): string {
  if (result.failure === 'network') return 'Cannot reach the server. Try again.';
  return (result.code === undefined ? undefined : refusals[result.code]) ?? 'Could not read the permission history.';
}

// Where the read of the next page is: none asked, one on the way, or the
// words of its refusal.
type More = { readonly state: 'idle' } | { readonly state: 'loading' } | { readonly state: 'failed'; readonly line: string };

type History =
  | { readonly state: 'idle' }
  | { readonly state: 'loading' }
  | { readonly state: 'failed'; readonly line: string }
  | { readonly state: 'shown'; readonly events: readonly AuditEventV1[]; readonly next?: number; readonly more: More };

export function PermissionAudit({
  heading,
  channels,
  alwaysOpen = false,
  onUnauthorized,
}: {
  // "Permission history in <server name>".
  readonly heading: string;
  // The channels the page knows, by id, to name a channel row.
  readonly channels: ReadonlyMap<number, string>;
  // On a phone the section is a page of its own, opened on purpose, under a
  // heading of the console's: it reads at once, with no disclosure or heading
  // of its own.
  readonly alwaysOpen?: boolean;
  readonly onUnauthorized: () => void;
}) {
  const id = useId();
  const [open, setOpen] = useState(alwaysOpen);
  const [category, setCategory] = useState<KnownPermissionAuditCategory>('all');
  const [history, setHistory] = useState<History>({ state: 'idle' });
  const [people, setPeople] = useState<ReadonlyMap<number, string>>(new Map());
  // Counts the reads started, so an answer to an earlier one is ignored.
  const reads = useRef(0);
  const namesRead = useRef(false);
  useEffect(
    () => () => {
      reads.current++;
    },
    [],
  );

  const first = useCallback(
    (chosen: KnownPermissionAuditCategory) => {
      const mine = ++reads.current;
      setHistory({ state: 'loading' });
      void api.permissionAudit(chosen).then((result) => {
        if (mine !== reads.current) return;
        if (result.ok) {
          setHistory({ state: 'shown', events: result.value.events, ...(result.value.next_before === undefined ? {} : { next: result.value.next_before }), more: { state: 'idle' } });
        } else if (result.failure === 'unauthorized') onUnauthorized();
        else setHistory({ state: 'failed', line: refusalOf(result) });
      });
      // The names of the people in the rows, once: a row whose person the
      // list does not name says their number.
      if (!namesRead.current) {
        namesRead.current = true;
        void api.principalNames().then((result) => {
          if (result.ok) setPeople(result.value);
          else if (result.failure === 'unauthorized') onUnauthorized();
          // Only no answer is worth asking again; a refusal (a 403) is
          // final, and the rows say numbers.
          else if (result.failure === 'network') namesRead.current = false;
        });
      }
    },
    [onUnauthorized],
  );

  useEffect(() => {
    if (open) first(category);
  }, [open, category, first]);

  function older() {
    if (history.state !== 'shown' || history.next === undefined || history.more.state === 'loading') return;
    const mine = reads.current;
    const before = history.next;
    setHistory((now) => (now.state === 'shown' ? { ...now, more: { state: 'loading' } } : now));
    void api.permissionAudit(category, before).then((result) => {
      if (mine !== reads.current) return;
      setHistory((now) => {
        if (now.state !== 'shown') return now;
        if (!result.ok) return { ...now, more: result.failure === 'unauthorized' ? { state: 'idle' } : { state: 'failed', line: refusalOf(result) } };
        const seen = new Set(now.events.map((e) => e.id));
        const events = [...now.events, ...result.value.events.filter((e) => !seen.has(e.id))];
        return { state: 'shown', events, ...(result.value.next_before === undefined ? {} : { next: result.value.next_before }), more: { state: 'idle' } };
      });
      if (!result.ok && result.failure === 'unauthorized') onUnauthorized();
    });
  }

  const names: AuditNames = { principals: people, channels };
  const chosen = auditCategories.find((c) => c.value === category);

  const body = (
    <div id={`${id}-panel`} role="region" aria-label="Permission history" className="recovery-queue permission-history">
      <label>
        Show{' '}
        <select
          value={category}
          onChange={(event) => {
            const next = auditCategories.find((c) => c.value === event.target.value);
            if (next !== undefined) setCategory(next.value);
          }}
        >
          {auditCategories.map((c) => (
            <option key={c.value} value={c.value}>
              {c.label}
            </option>
          ))}
        </select>
      </label>
      {chosen === undefined ? null : <p className="hint">{chosen.help}</p>}
      {history.state === 'loading' ? <p role="status">Loading the permission history…</p> : null}
      {history.state === 'failed' ? (
        <div>
          <p role="alert">{history.line}</p>
          <button
            type="button"
            onClick={() => {
              first(category);
            }}
          >
            Try again
          </button>
        </div>
      ) : null}
      {history.state === 'shown' && history.events.length === 0 ? <p>Nothing recorded here yet.</p> : null}
      {history.state === 'shown' && history.events.length > 0 ? (
        <ul className="recovery-rows" aria-label="Permission changes">
          {history.events.map((event) => {
            const subject = subjectWords(event, names);
            return (
              <li key={event.id}>
                <p>
                  <strong>{actionLine(event.action)}</strong>
                  {knowsAction(event.action) ? null : <span className="hint"> (an action this page has no words for)</span>}
                </p>
                <p className="hint">
                  By {actorWords(event, names)}
                  {subject === null ? null : ` · ${subject}`}
                  {' · '}
                  <time dateTime={event.created_at}>{dateTimeOf(event.created_at)}</time>
                </p>
                {event.detail === '' ? null : <p className="hint audit-detail">{event.detail}</p>}
              </li>
            );
          })}
        </ul>
      ) : null}
      {history.state === 'shown' && history.next !== undefined ? (
        <div className="actions">
          <button type="button" {...busyButton(history.more.state === 'loading')} onClick={older}>
            {history.more.state === 'loading' ? 'Loading…' : 'Show older'}
          </button>
        </div>
      ) : null}
      {history.state === 'shown' && history.more.state === 'failed' ? <p role="alert">{history.more.line}</p> : null}
    </div>
  );

  // On a phone the page's own heading is the section's title.
  if (alwaysOpen) return body;
  return (
    <>
      <h4 className="recovery-heading">
        <button
          type="button"
          className="link"
          aria-expanded={open}
          aria-controls={`${id}-panel`}
          onClick={() => {
            setOpen(!open);
          }}
        >
          {heading}
        </button>
      </h4>
      {open ? body : null}
    </>
  );
}
