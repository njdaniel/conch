// The open approvals in the viewer's channels, read once for the whole page
// (issues #2688 and #2689; UX-20). One poll of GET /v1/approvals, every few
// seconds, serves every part of the page that needs it: the approval cards of
// the open channel (AdminApprovals), the count on the Notifications button,
// and the badge on each channel's row. The server's list is already only the
// caller's channels, and read_only names the ones the caller may see but not
// decide; nothing here widens that.
//
// The poll runs while anything holds it (holdOpenApprovals): the first hold
// starts it and asks at once, the last release stops it and forgets what it
// read. A hold also asks at once (a channel just opened wants the list as it
// is now), but never while a read is already out: one request at a time.
import { useEffect, useRef, useSyncExternalStore } from 'react';
import * as api from './api';
import type { ApprovalV1 } from './schema/approval';

export const openApprovalsEveryMs = 4000;

// What the last good read said, for one signed-in viewer.
export interface OpenApprovals {
  readonly viewer: number;
  readonly approvals: readonly ApprovalV1[];
  // The ids the viewer may see but not decide.
  readonly readOnly: ReadonlySet<number>;
}

// The approvals that wait for the viewer's decision: the open ones, less
// those the server lists as read_only for them.
export function waitingForDecision(open: OpenApprovals | null): ApprovalV1[] {
  if (open === null) return [];
  return open.approvals.filter((a) => !open.readOnly.has(a.id));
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
let timer: ReturnType<typeof setInterval> | undefined;
let snapshot: OpenApprovals | null = null;
let reading = false;
// A guest is refused every time: once refused, nobody asks again until every
// hold is released (a new sign-in starts over).
let refused = false;
// Bumped on every reset, so an answer for an earlier viewer is dropped.
let generation = 0;
const listeners = new Set<() => void>();

function emit() {
  for (const listener of [...listeners]) listener();
}

function stop() {
  if (timer !== undefined) clearInterval(timer);
  timer = undefined;
}

function reset(viewer: number | null) {
  stop();
  generation++;
  viewerNow = viewer;
  holds = new Set();
  reading = false;
  refused = false;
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
      }
      return;
    }
    snapshot = { viewer, approvals: result.value.approvals, readOnly: new Set(result.value.readOnly) };
    emit();
  });
}

// holdOpenApprovals keeps the poll running for this viewer until the returned
// release is called, and asks at once. A hold for another viewer starts over.
export function holdOpenApprovals(viewer: number, onUnauthorized?: () => void): () => void {
  if (viewerNow !== viewer) reset(viewer);
  const hold: Hold = { onUnauthorized };
  holds.add(hold);
  // The timer first, so a first answer that refuses can stop it.
  if (timer === undefined && !refused) timer = setInterval(read, openApprovalsEveryMs);
  read();
  return () => {
    if (!holds.delete(hold)) return;
    if (holds.size === 0) reset(null);
  };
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
// channel's cards focus it once it is drawn.
let shown: number | null = null;
export function askToShowApproval(id: number): void {
  shown = id;
  // The channel may be open already: its cards look again.
  emit();
}
export function takeApprovalToShow(id: number): boolean {
  if (shown !== id) return false;
  shown = null;
  return true;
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
