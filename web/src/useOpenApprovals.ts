// The open approvals in the viewer's channels, read once for the whole page
// (issues #2688 and #2689; UX-20). One poll of GET /v1/approvals, every few
// seconds, serves every part of the page that needs it: the approval cards of
// the open channel (AdminApprovals), the count on the Notifications button,
// and the badge on each channel's row. The server's list is already only the
// caller's channels, and read_only names the ones the caller may see but not
// decide; nothing here widens that.
//
// The poll runs while anything holds it (holdOpenApprovals): the first hold
// asks at once, and each answer schedules the next read one interval after
// it lands, so there is exactly one request per interval however slow the
// server is, and never two at once. A later hold (a channel just opened)
// takes the list already read, or the read already out, and asks nothing
// more. The last release stops the poll and forgets what it read.
//
// What the list cannot say: it marks an approval read_only by channel (the
// right to decide there), not by this viewer's standing on that approval.
// The server answers only at the decision itself whether the viewer has
// already voted (quorum above one) or lacks the permission a gated action
// needs. So the count leaves out what the page knows for certain: an approval
// the viewer requested (the server never lets them decide it), and one the
// server has answered this viewer's decision on, accepted or refused as
// already decided or not theirs to decide (noteDecided). After a reload that
// last part is lost until the server lists it per viewer.
import { useEffect, useRef, useSyncExternalStore } from 'react';
import * as api from './api';
import type { ApprovalV1 } from './schema/approval';
import { publishDecisions } from './state/unread';

export const openApprovalsEveryMs = 4000;

// What the last good read said, for one signed-in viewer.
export interface OpenApprovals {
  readonly viewer: number;
  readonly approvals: readonly ApprovalV1[];
  // The ids the viewer may see but not decide.
  readonly readOnly: ReadonlySet<number>;
  // The ids the server has answered this viewer's decision on, in this page.
  readonly settled: ReadonlyMap<number, Settled>;
}

// What the server answered this viewer's decision on an approval: taken (the
// option, when this page sent it), or refused as not theirs to decide.
export type Settled = { readonly kind: 'decided'; readonly option?: string } | { readonly kind: 'refused' };

// The approvals that wait for the viewer's decision: the open ones, less
// those the server lists as read_only for them, those they requested, and
// those the server has already answered their decision on.
export function waitingForDecision(open: OpenApprovals | null): ApprovalV1[] {
  if (open === null) return [];
  return open.approvals.filter((a) => !open.readOnly.has(a.id) && a.requester_id !== open.viewer && !open.settled.has(a.id));
}

// The words for a count of them, wherever it is shown: never a colour alone.
export function decisionsText(count: number): string {
  return count === 1 ? '1 approval waits for your decision' : `${String(count)} approvals wait for your decision`;
}

// How many wait for the viewer's decision in each channel, by channel id; a
// channel with none has no entry.
export function waitingByChannel(open: OpenApprovals | null): ReadonlyMap<number, number> {
  const counts = new Map<number, number>();
  for (const a of waitingForDecision(open)) counts.set(a.channel_id, (counts.get(a.channel_id) ?? 0) + 1);
  return counts;
}

interface Hold {
  readonly onUnauthorized: (() => void) | undefined;
}

let viewerNow: number | null = null;
let holds = new Set<Hold>();
// The next read, one interval after the last answer. An interval cleared at
// its first tick, so it is a one-shot (and the tests' fake interval drives it).
let timer: ReturnType<typeof setInterval> | undefined;
let snapshot: OpenApprovals | null = null;
let reading = false;
// A guest is refused every time: once refused, nobody asks again until every
// hold is released (a new sign-in starts over).
let refused = false;
// Bumped on every reset, so an answer for an earlier viewer is dropped.
let generation = 0;
// By viewer and approval ("viewer:id"): a reply that lands after the account
// changed is for the other account, and is dropped (noteDecided).
let settled = new Map<string, Settled>();
const settleKey = (viewer: number, id: number) => `${String(viewer)}:${String(id)}`;

function settledOf(viewer: number): Map<number, Settled> {
  const mine = new Map<number, Settled>();
  const prefix = `${String(viewer)}:`;
  for (const [key, value] of settled) if (key.startsWith(prefix)) mine.set(Number(key.slice(prefix.length)), value);
  return mine;
}

function republish() {
  if (snapshot !== null) snapshot = { ...snapshot, settled: settledOf(snapshot.viewer) };
  emit();
}
const listeners = new Set<() => void>();

function emit() {
  // For the desktop app's inbox row of this server (issue #3037): the count
  // only, never which approvals.
  publishDecisions(snapshot === null ? null : waitingForDecision(snapshot).length);
  for (const listener of [...listeners]) listener();
}

function stop() {
  if (timer !== undefined) clearInterval(timer);
  timer = undefined;
}

function schedule() {
  stop();
  if (refused || holds.size === 0) return;
  timer = setInterval(() => {
    stop();
    read();
  }, openApprovalsEveryMs);
}

function reset(viewer: number | null) {
  stop();
  generation++;
  viewerNow = viewer;
  holds = new Set();
  reading = false;
  refused = false;
  settled = new Map();
  if (snapshot !== null) {
    snapshot = null;
    emit();
  }
}

function read() {
  if (refused || reading || viewerNow === null) return;
  reading = true;
  const asked = generation;
  const viewer = viewerNow;
  void api.openApprovals().then((result) => {
    if (asked !== generation) return;
    reading = false;
    if (!result.ok) {
      if (result.failure === 'unauthorized') for (const h of [...holds]) h.onUnauthorized?.();
      // A guest: stop rather than add a refused, audited request every few
      // seconds. Anything else (a server hiccup, a network failure) is tried
      // again, so an approval is never hidden by one bad answer.
      if (result.failure === 'invalid' && result.code === 'guest_not_allowed') {
        refused = true;
        stop();
        return;
      }
      schedule();
      return;
    }
    // An id no longer open needs no remembering. A refusal is forgotten once
    // the list marks the approval read_only: the list now says it, and says
    // it no longer once the right is given back.
    const open = new Set(result.value.approvals.map((a) => a.id));
    const readOnly = new Set(result.value.readOnly);
    settled = new Map(
      [...settled].filter(([key, value]) => {
        const id = Number(key.slice(key.indexOf(':') + 1));
        return open.has(id) && !(value.kind === 'refused' && readOnly.has(id));
      }),
    );
    snapshot = { viewer, approvals: result.value.approvals, readOnly, settled: settledOf(viewer) };
    schedule();
    emit();
  });
}

// holdOpenApprovals keeps the poll running for this viewer until the returned
// release is called. The first hold asks at once; a later one takes what was
// read, or the read already out. A hold for another viewer starts over.
export function holdOpenApprovals(viewer: number, onUnauthorized?: () => void): () => void {
  if (viewerNow !== viewer) reset(viewer);
  const hold: Hold = { onUnauthorized };
  holds.add(hold);
  if (snapshot === null && !reading && timer === undefined) read();
  return () => {
    if (!holds.delete(hold)) return;
    if (holds.size === 0) reset(null);
  };
}

// noteDecided records that the server has answered this viewer's decision on
// an approval: accepted (with the option this page sent), or refused as
// already decided or not theirs to decide. It leaves the count at once, and
// the card draws it again if the channel is opened again. A reply for an
// account no longer signed in here is dropped.
export function noteDecided(viewer: number, id: number, how: Settled): void {
  if (viewer !== viewerNow) return;
  settled = new Map(settled).set(settleKey(viewer, id), how);
  republish();
}

// settledFor is what noteDecided recorded for this viewer and approval.
export function settledFor(viewer: number, id: number): Settled | undefined {
  return viewer === viewerNow ? settled.get(settleKey(viewer, id)) : undefined;
}

// forgetRefusals drops the refusals recorded for this viewer: their
// permissions changed, so the server may answer differently now.
export function forgetRefusals(viewer: number): void {
  const before = settled.size;
  settled = new Map([...settled].filter(([key, value]) => !(value.kind === 'refused' && key.startsWith(`${String(viewer)}:`))));
  if (settled.size !== before) republish();
}

// What a refusal code records: duplicate_decision is a decision already
// taken; decision_not_permitted is not theirs to decide; approval_terminal
// is over. Anything else records nothing.
export function settledBy(code: string | undefined): Settled | null {
  if (code === 'duplicate_decision' || code === 'approval_terminal') return { kind: 'decided' };
  if (code === 'decision_not_permitted') return { kind: 'refused' };
  return null;
}


// listenOpenApprovals calls back after every good read.
export function listenOpenApprovals(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function currentOpenApprovals(): OpenApprovals | null {
  return snapshot;
}

// Whether the server refused to list approvals to this viewer (a guest).
export function openApprovalsRefused(): boolean {
  return refused;
}

// The approval the viewer asked to be shown (from "Needs your decision"): the
// channel's cards focus it once it is drawn and can take focus, and only then
// is the ask done (approvalShown); until then it waits for the next draw.
let shown: number | null = null;
export function askToShowApproval(id: number): void {
  shown = id;
  // The channel may be open already: its cards look again.
  emit();
}
export function approvalToShow(): number | null {
  return shown;
}
export function approvalShown(id: number): void {
  if (shown === id) shown = null;
}

// useOpenApprovals holds the poll while the viewer is signed in (null: not)
// and hands back what it last read for them.
export function useOpenApprovals(viewer: number | null, onUnauthorized?: () => void): OpenApprovals | null {
  const unauthorized = useRef(onUnauthorized);
  unauthorized.current = onUnauthorized;
  useEffect(
    () =>
      viewer === null
        ? undefined
        : holdOpenApprovals(viewer, () => {
            unauthorized.current?.();
          }),
    [viewer],
  );
  const open = useSyncExternalStore(listenOpenApprovals, currentOpenApprovals);
  return open !== null && open.viewer === viewer ? open : null;
}
