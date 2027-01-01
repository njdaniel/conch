// Settings → Requests (Permissions V2 B7a-7, issue #3256;
// docs/design/permissions-v2/03-design.md §7 item 6): one list, newest first,
// of what waits on someone here. Link requests (B2b, GET /v2/invites/requests),
// agent scope requests (B5g, GET /v1/agents/scope-requests) and recovery
// requests (#2263, the Recovery requests section's own queue).
//
// The inbox decides nothing. Each row says who asked for what and opens the
// place where it is decided: a link or scope request its approval card, in the
// approval's channel, and a recovery request its row in Recovery requests. The
// one write here is Apply, for an approved scope request whose writer must
// apply it, as the requester claims an approved link: the approval was cast
// on its card, and Apply writes what was approved (POST .../{id}/apply, a
// recent proof for an operator).
//
// What is listed is what the server returns: every request for a holder of
// manage_members, the caller's own for anyone else. In one community there is
// nothing to change for recovery requests (04-multi-community.md §2.3).
import { useCallback, useContext, useEffect, useRef, useState } from 'react';
import * as api from '../api';
import { busyButton } from '../busyButton';
import { OpenApproval, SettingsOpen } from '../joiningSettings';
import { limitsOf } from '../MemberLinkRequests';
import type { AgentScopeRequestV1, KnownAgentScopeVoidReason, MemberLinkRequestV1, RecoveryRequestV1 } from '../schema/generated';
import type { WhoAmIResponseV1 } from '../schema/principal';
import { dateTimeOf } from '../time';
import { canDo } from './permissions';
import type { useRecoveryQueue } from './RecoveryRequests';

// A row of the inbox: one request of one kind, with the time it was asked.
export type InboxRow =
  | { readonly kind: 'link'; readonly at: string; readonly request: MemberLinkRequestV1 }
  | { readonly kind: 'scope'; readonly at: string; readonly request: AgentScopeRequestV1 }
  | { readonly kind: 'recovery'; readonly at: string; readonly request: RecoveryRequestV1 };

// Open is what is still waiting: a decision, or the claim or apply of an
// approved one. A settled request (refused, expired, claimed, applied,
// voided) is history, in Permission history.
const open = (state: string) => state === 'pending' || state === 'approved';

// inboxRows is the three lists as one, newest first. A list that is not
// there (not read, or not the caller's to read) adds nothing.
export function inboxRows(
  links: readonly MemberLinkRequestV1[],
  scopes: readonly AgentScopeRequestV1[],
  recoveries: readonly RecoveryRequestV1[],
): InboxRow[] {
  const rows: InboxRow[] = [
    ...links.filter((r) => open(r.state)).map((request) => ({ kind: 'link' as const, at: request.created_at, request })),
    ...scopes.filter((r) => open(r.state)).map((request) => ({ kind: 'scope' as const, at: request.created_at, request })),
    ...recoveries.map((request) => ({ kind: 'recovery' as const, at: request.at, request })),
  ];
  return rows.sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
}

const applyRefusals: Readonly<Record<string, string>> = {
  agent_scope_request_not_found: 'That request is gone.',
  approval_not_approved: 'That request has not been approved.',
  approval_already_run: 'That request was already applied.',
  forbidden: 'The server does not allow you to apply this request.',
  permission_denied: 'The server does not allow you to apply this request.',
  reauth_required: 'Confirm it is you, then apply the request again.',
};

// Why the server voided a scope request, and what to do next, by the request's
// void_reason (pkg/schema/agent_scope_request.go). The type check fails on a
// reason of the schema with no sentence here.
const voidSentences: Readonly<Record<KnownAgentScopeVoidReason, string>> = {
  stale: 'The agent’s access changed after the request was made. Write the access again.',
  sponsor_changed: 'The agent was moved to another sponsor after the request was made. Write the access again.',
  paused: 'The agent was paused or disabled. When it is enabled again, write the access again.',
  over_ceiling: 'It asked for more than the agent may be given. Write the access again with less. Only an owner can give voice.',
};

const isKnownVoidReason = (reason: string): reason is KnownAgentScopeVoidReason => Object.hasOwn(voidSentences, reason);

// The line after an apply the server voided. It names no cause until the list,
// read again, says why, nor for a reason a newer server has and this client
// does not.
function voidedLine(refused: AgentScopeRequestV1, scopes: Listing<AgentScopeRequestV1>): string {
  const reason = scopes.state === 'shown' ? scopes.requests.find((r) => r.id === refused.id)?.void_reason : undefined;
  const next = reason !== undefined && isKnownVoidReason(reason) ? voidSentences[reason] : 'Check the agent’s access before you write it again.';
  return `The request for ${refused.agent_name} no longer applies. ${next}`;
}

function applyLine(result: api.InviteRefusal): string {
  if (result.failure === 'network') return 'Cannot reach the server. Try again.';
  return (result.code === undefined ? undefined : applyRefusals[result.code]) ?? 'The server did not apply the request.';
}

type Listing<T> = { readonly state: 'loading' } | { readonly state: 'failed' } | { readonly state: 'shown'; readonly requests: readonly T[] };

export function RequestsInbox({
  who,
  channels,
  recovery,
  onOpenRecovery,
  onUnauthorized,
}: {
  readonly who: WhoAmIResponseV1;
  // The channels the caller is in, by id: an approval's card opens only in
  // one of them.
  readonly channels: ReadonlyMap<number, string>;
  // The Recovery requests section's queue, when the caller has one.
  readonly recovery?: ReturnType<typeof useRecoveryQueue>;
  readonly onOpenRecovery?: () => void;
  readonly onUnauthorized: () => void;
}) {
  const shown = useContext(SettingsOpen);
  const openCard = useContext(OpenApproval);
  const [links, setLinks] = useState<Listing<MemberLinkRequestV1>>({ state: 'loading' });
  const [scopes, setScopes] = useState<Listing<AgentScopeRequestV1>>({ state: 'loading' });
  const [applying, setApplying] = useState<number | null>(null);
  // What the last apply came to. A voided request is kept itself: its reason
  // is in the list, which is read again after the refusal.
  const [line, setLine] = useState<string | { readonly voided: AgentScopeRequestV1 }>('');
  // Counts the reads started, so an answer to an earlier one is ignored.
  const reads = useRef(0);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  const read = useCallback(() => {
    const mine = ++reads.current;
    void api.memberLinkRequests().then((result) => {
      if (!alive.current || mine !== reads.current) return;
      if (result.ok) setLinks({ state: 'shown', requests: result.value.requests });
      else if (result.failure === 'unauthorized') onUnauthorized();
      else setLinks({ state: 'failed' });
    });
    void api.agentScopeRequests().then((result) => {
      if (!alive.current || mine !== reads.current) return;
      if (result.ok) setScopes({ state: 'shown', requests: result.value.requests });
      else if (result.failure === 'unauthorized') onUnauthorized();
      else setScopes({ state: 'failed' });
    });
  }, [onUnauthorized]);

  // Read afresh each time Settings opens.
  useEffect(() => {
    if (shown) read();
  }, [shown, read]);

  function retry() {
    setLinks({ state: 'loading' });
    setScopes({ state: 'loading' });
    read();
    if (recovery?.queue === 'failed') recovery.retry();
  }

  function apply(request: AgentScopeRequestV1) {
    if (applying !== null) return;
    setApplying(request.id);
    setLine('');
    void api.applyAgentScopeRequest(request.id).then((result) => {
      if (!alive.current) return;
      setApplying(null);
      if (result.ok) {
        setLine(`Applied: ${request.agent_name} now has the access that was approved.`);
        read();
      } else if (result.failure === 'unauthorized') onUnauthorized();
      else {
        setLine(result.failure !== 'network' && result.code === 'agent_scope_request_stale' ? { voided: request } : applyLine(result));
        read();
      }
    });
  }

  const recoveries = recovery === undefined || recovery.queue === null || recovery.queue === 'failed' ? [] : recovery.queue;
  const loading = links.state === 'loading' || scopes.state === 'loading' || (recovery !== undefined && recovery.queue === null);
  const failed = [
    links.state === 'failed' ? 'link requests' : null,
    scopes.state === 'failed' ? 'agent requests' : null,
    recovery?.queue === 'failed' ? 'recovery requests' : null,
  ].filter((what): what is string => what !== null);
  const rows = inboxRows(links.state === 'shown' ? links.requests : [], scopes.state === 'shown' ? scopes.requests : [], recoveries);
  const mayApplyAny = canDo(who, 'manage_members');

  // The button that opens an approval's card, or why there is none.
  function cardButton(approval: number, channel: number, what: string) {
    if (openCard === null) return null;
    if (!channels.has(channel)) return <p className="hint">Its approval is in a channel you are not in.</p>;
    return (
      <button
        type="button"
        aria-label={`Open the approval for ${what}`}
        onClick={() => {
          openCard(approval, channel);
        }}
      >
        Open approval
      </button>
    );
  }

  return (
    <div className="recovery-queue requests-inbox" role="group" aria-label="Open requests">
      {loading ? <p role="status">Loading requests…</p> : null}
      {failed.length > 0 ? (
        <div>
          <p role="alert">Could not load {failed.join(' or ')}.</p>
          <button type="button" onClick={retry}>
            Try again
          </button>
        </div>
      ) : null}
      {!loading && failed.length === 0 && rows.length === 0 ? <p>No open requests.</p> : null}
      {rows.length > 0 ? (
        <ul className="recovery-rows" aria-label="Requests">
          {rows.map((row) => {
            switch (row.kind) {
              case 'link': {
                const r = row.request;
                const what = `${r.requester_name}’s invite link`;
                return (
                  <li key={`link-${String(r.id)}`}>
                    <p>
                      <strong>{r.requester_name}</strong> asked for an invite link
                    </p>
                    <p className="hint">
                      {r.state === 'pending'
                        ? 'Waiting for a decision'
                        : r.state === 'approved'
                          ? `Approved: ${r.requester_name} can get the link${r.claim_by === undefined ? '' : ` until ${dateTimeOf(r.claim_by)}`}`
                          : r.state}
                      {' · '}
                      <time dateTime={r.created_at}>{dateTimeOf(r.created_at)}</time> · {limitsOf(r)}
                    </p>
                    {r.note === undefined || r.note === '' ? null : <p className="hint">{r.note}</p>}
                    {r.requester_braked === true ? (
                      <p className="hint">
                        {`${r.requester_name}’s invite permission was turned off${r.braked_by_name === undefined ? '' : ` by ${r.braked_by_name}`}${r.braked_at === undefined ? '' : ` on ${dateTimeOf(r.braked_at)}`}.`}
                      </p>
                    ) : null}
                    <div className="actions">{cardButton(r.approval_id, r.channel_id, what)}</div>
                  </li>
                );
              }
              case 'scope': {
                const r = row.request;
                const what = `${r.agent_name}’s access`;
                const mayApply = r.state === 'approved' && (mayApplyAny || r.requested_by === who.id);
                return (
                  <li key={`scope-${String(r.id)}`}>
                    <p>
                      <strong>{r.requested_by_name}</strong> asked to widen agent {r.agent_name}’s access
                    </p>
                    <p className="hint">
                      {r.state === 'pending' ? 'Waiting for a decision' : r.state === 'approved' ? 'Approved: waiting to be applied' : r.state}
                      {' · '}
                      <time dateTime={r.created_at}>{dateTimeOf(r.created_at)}</time>
                    </p>
                    <div className="actions">
                      {cardButton(r.approval_id, r.channel_id, what)}
                      {mayApply ? (
                        <button
                          type="button"
                          aria-label={`Apply the approved access for ${r.agent_name}`}
                          disabled={applying !== null && applying !== r.id}
                          {...busyButton(applying === r.id)}
                          onClick={() => {
                            apply(r);
                          }}
                        >
                          {applying === r.id ? 'Applying…' : 'Apply'}
                        </button>
                      ) : null}
                    </div>
                  </li>
                );
              }
              case 'recovery': {
                const r = row.request;
                return (
                  <li key={`recovery-${String(r.id)}`}>
                    <p>
                      <strong>{r.name}</strong> asked to recover their password
                    </p>
                    <p className="hint">
                      <time dateTime={r.at}>{dateTimeOf(r.at)}</time>
                    </p>
                    {onOpenRecovery === undefined ? null : (
                      <div className="actions">
                        <button type="button" aria-label={`Open the recovery request from ${r.name}`} onClick={onOpenRecovery}>
                          Open recovery request
                        </button>
                      </div>
                    )}
                  </li>
                );
              }
            }
          })}
        </ul>
      ) : null}
      <p role="status">{typeof line === 'string' ? line : voidedLine(line.voided, scopes)}</p>
    </div>
  );
}
