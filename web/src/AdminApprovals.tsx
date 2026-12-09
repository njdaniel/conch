// The approvals of a conversation (issues #1334 and #2688; UX-20,
// docs/design/ai-administrators.md §3.5.1). The server does not post an
// approval as a message, so the page reads the open approvals (GET
// /v1/approvals, the caller's channels only) and draws every one for this
// channel as a card above the log: an AI administrator's
// conch.admin_action.v1 request as its own card, any other as an approval
// card. The list is the page's one poll of it (useOpenApprovals, issue
// #2689): asked again when the channel opens, then every few seconds.
//
// A card stays once seen, so a decision's answer is not pulled from under the
// person who made it. One the server no longer lists is read again by id (GET
// /v1/approvals/{id}) and drawn from the server's resolution: who decided,
// when, and why. The ids of the approval cards seen in a channel are kept in
// this browser, so a reload reads the decided ones again; a card is forgotten
// when dismissed. Ids only: what a card says always comes from the server.
import { useCallback, useEffect, useRef, useState } from 'react';
import { AdminActionCard } from './AdminActionCard';
import { ApprovalRequestCard, type ApprovalRecord } from './ApprovalRequestCard';
import * as api from './api';
import type { ApprovalV1 } from './schema/approval';
import { adminActionV1, adminActionV1PayloadSchema, type AdminActionV1 } from './schema/admin';
import { fromServer } from './schema/validate';
import type { Person } from './useLiveChannel';
import { currentOpenApprovals, holdOpenApprovals, listenOpenApprovals, approvalShown, approvalToShow, settledFor, type OpenApprovals } from './useOpenApprovals';

function adminActionOf(approval: ApprovalV1): AdminActionV1 | null {
  const payload = approval.payload;
  if (payload?.schema !== adminActionV1PayloadSchema || fromServer(adminActionV1)(payload.data).length > 0) return null;
  return payload.data as AdminActionV1;
}

// The ids of the approval cards seen in a channel are kept per account and
// channel (api.readApprovalCards). An AI administrator's request is not kept:
// its card ends with the page, as it always has.
const keptApprovals = (viewer: number, channelId: number): number[] => api.readApprovalCards(viewer, channelId);
const keepApprovals = (viewer: number, channelId: number, ids: readonly number[]): void => {
  api.writeApprovalCards(viewer, channelId, ids);
};

interface Held {
  readonly approval: ApprovalV1;
  readonly record: ApprovalRecord;
}

export function AdminApprovals({
  channelId,
  viewer,
  people,
  onUnauthorized,
}: {
  readonly channelId: number | undefined;
  readonly viewer: number;
  // The channel's members, by id: names, the Agent mark and who decides.
  readonly people: ReadonlyMap<number, Person>;
  readonly onUnauthorized?: (() => void) | undefined;
}) {
  const [held, setHeld] = useState<ReadonlyMap<number, Held>>(new Map());
  const [readOnly, setReadOnly] = useState<ReadonlySet<number>>(new Set());
  const unauthorized = useRef(onUnauthorized);
  unauthorized.current = onUnauthorized;
  // What is drawn, kept beside the state so a poll's answer is compared with
  // it at once rather than inside a deferred updater.
  const now = useRef<ReadonlyMap<number, Held>>(new Map());
  // Read one approval by id, and forget one; set by the effect for the
  // channel open now, so a dismissed id leaves the effect's own list too.
  const readOne = useRef<(id: number) => void>(() => undefined);
  const forgetOne = useRef<(id: number) => void>(() => undefined);

  const commit = useCallback((next: ReadonlyMap<number, Held>) => {
    now.current = next;
    setHeld(next);
  }, []);

  useEffect(() => {
    commit(new Map());
    if (channelId === undefined) return;
    let live = true;
    const reading = new Set<number>();
    let kept = keptApprovals(viewer, channelId);

    const drop = (id: number) => {
      kept = kept.filter((k) => k !== id);
      keepApprovals(viewer, channelId, kept);
      if (!now.current.has(id)) return;
      const next = new Map(now.current);
      next.delete(id);
      commit(next);
    };

    // byId reads an approval the open list no longer has, for the server's
    // record of how it ended. Until that answer comes it stays as it was.
    const byId = (id: number) => {
      if (reading.has(id)) return;
      reading.add(id);
      void api.approvalById(id).then((result) => {
        reading.delete(id);
        if (!live) return;
        if (!result.ok) {
          if (result.failure === 'unauthorized') unauthorized.current?.();
          // Gone, or no longer the viewer's to see (not found, or refused):
          // forget it.
          if (result.failure === 'invalid' && (result.status === 404 || result.status === 403)) drop(id);
          return;
        }
        const { approval, resolution } = result.value;
        if (approval.channel_id !== channelId) {
          drop(id);
          return;
        }
        // Still open: the open list draws it.
        if (resolution === undefined) return;
        commit(new Map(now.current).set(id, { approval, record: { kind: 'resolved', resolution } }));
      });
    };
    readOne.current = byId;
    forgetOne.current = drop;

    const read = (list: OpenApprovals, first: boolean) => {
      const open = new Map<number, ApprovalV1>();
      for (const a of list.approvals) if (a.channel_id === channelId) open.set(a.id, a);
      setReadOnly(list.readOnly);

      const fresh = [...open.values()].filter((a) => adminActionOf(a) === null && !kept.includes(a.id)).map((a) => a.id);
      if (fresh.length > 0) {
        kept = [...kept, ...fresh];
        keepApprovals(viewer, channelId, kept);
      }

      const closing: number[] = [];
      const next = new Map<number, Held>();
      for (const [id, h] of now.current) {
        const a = open.get(id);
        // A resolution is final: an answer read before it cannot undo it.
        if (h.record.kind === 'resolved') next.set(id, h);
        else if (a !== undefined) next.set(id, { approval: a, record: { kind: 'open' } });
        else {
          next.set(id, h.record.kind === 'open' ? { ...h, record: { kind: 'closing' } } : h);
          closing.push(id);
        }
      }
      for (const [id, a] of open) if (!next.has(id)) next.set(id, { approval: a, record: { kind: 'open' } });
      commit(next);
      // After a reload: the cards seen here before that are no longer open.
      if (first) for (const id of kept) if (!open.has(id)) closing.push(id);
      for (const id of new Set(closing)) byId(id);
    };
    // The page's one poll (useOpenApprovals): what it has now is drawn at
    // once, and every answer after it. Holding it asks again, so a channel
    // just opened is drawn from the list as it is now.
    let first = true;
    const take = () => {
      const list = currentOpenApprovals();
      if (!live || list === null || list.viewer !== viewer) return;
      read(list, first);
      first = false;
    };
    const unlisten = listenOpenApprovals(take);
    const release = holdOpenApprovals(viewer, () => {
      unauthorized.current?.();
    });
    take();
    return () => {
      live = false;
      readOne.current = () => undefined;
      forgetOne.current = () => undefined;
      unlisten();
      release();
    };
  }, [channelId, viewer, commit]);

  // "Needs your decision" opened this channel for one approval (issue
  // #2689): focus its card once it is drawn and can take focus (nothing over
  // it hides or disables it), so the decision is where the person is. The ask
  // is done only once focus is there; otherwise the next draw tries again.
  const section = useRef<HTMLElement>(null);
  useEffect(() => {
    const id = approvalToShow();
    if (id === null || !held.has(id)) return;
    const el = section.current?.querySelector<HTMLElement>(`[data-approval="${String(id)}"]`);
    if (el === null || el === undefined || el.closest('[hidden], [inert]') !== null) return;
    // jsdom has no scrollIntoView.
    if (typeof el.scrollIntoView === 'function') el.scrollIntoView({ block: 'nearest' });
    el.focus();
    if (document.activeElement === el) approvalShown(id);
  }, [held]);

  const dismiss = useCallback((id: number) => {
    forgetOne.current(id);
  }, []);

  if (held.size === 0) return null;
  const waiting = [...held.values()].filter((h) => h.record.kind === 'open' && !readOnly.has(h.approval.id)).length;
  return (
    <section ref={section} aria-label="Approvals" className="admin-approvals">
      <p role="status" className="vh">
        {waiting === 0 ? '' : waiting === 1 ? 'An approval waits for your decision.' : `${String(waiting)} approvals wait for your decision.`}
      </p>
      {[...held.values()].map(({ approval, record }) => {
        const action = adminActionOf(approval);
        if (action !== null) {
          // An AI administrator's request keeps its own card (issue #1334).
          return (
            <AdminActionCard
              key={approval.id}
              approval={approval}
              closing={record.kind === 'closing'}
              action={action}
              requester={people.get(approval.requester_id)?.name ?? `#${String(approval.requester_id)}`}
              viewer={viewer}
              readOnly={readOnly.has(approval.id)}
              settled={settledFor(viewer, approval.id)}
              onUnauthorized={onUnauthorized}
            />
          );
        }
        return (
          <ApprovalRequestCard
            key={approval.id}
            approval={approval}
            record={record}
            people={people}
            viewer={viewer}
            readOnly={readOnly.has(approval.id)}
            settled={settledFor(viewer, approval.id)}
            onSent={(id) => {
              readOne.current(id);
            }}
            onDismiss={dismiss}
            onUnauthorized={onUnauthorized}
          />
        );
      })}
    </section>
  );
}
