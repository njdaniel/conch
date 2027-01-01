import { useEffect, useRef } from 'react';
import * as api from './api';
import type { ApiResult } from './api';
import { missedCallNotificationV1Schema, privateCallStateV1Schema, type ListPendingNotificationsResponseV2, type MissedCallNotificationV1 } from './schema/generated';
import { personHub, type PersonEvent, type PersonHub } from './state/personHub';

// Missed calls in the notification feed (issue #2240).
//
// Input: the server's pending feed (GET /v2/notifications/pending), whose
// missed_calls list holds the callee's own missed-call entries, and the
// person stream, whose call frames say when one of this person's rings has
// just been missed. Output: each entry once, to the caller's callback.
// Owns: the walk's cursor and the (call_id, revision) of every entry given,
// so an entry is shown once per sign-in even when a walk starts again.
//
// The server decides who gets an entry (the callee alone, on their own
// sign-in, under a policy other than off) and for how long; the client keeps
// no rule of its own beyond dropping a repeat.

// The most pages one read walks. A read that stops here goes on from the
// cursor the next time.
export const maxMissedCallPages = 10;

export type PendingRead = (after: string) => Promise<ApiResult<ListPendingNotificationsResponseV2>>;

// The server's feed, through the signed-in credential. One function for the
// module, so that a hook's default does not change from render to render.
const readPending: PendingRead = (after) => api.pendingNotificationsV2(after);

// missedCallAlertId names an entry by its attempt and revision.
export function missedCallAlertId(entry: Pick<MissedCallNotificationV1, 'call_id' | 'revision'>): string {
  return `call:${entry.call_id}:${String(entry.revision)}`;
}

// missedCallTitle is the entry's line in the feed. A caller the server gave
// no name for is "someone": the id is never shown.
export function missedCallTitle(entry: Pick<MissedCallNotificationV1, 'caller_name'>): string {
  const name = entry.caller_name ?? '';
  return name === '' ? 'Missed call' : `Missed call from ${name}`;
}

// MissedCallFeed walks the pending feed from where it last stopped and
// returns the missed calls it has not returned before.
export class MissedCallFeed {
  private cursor = '';
  private readonly given = new Set<string>();

  constructor(private readonly read: PendingRead) {}

  // claim records an entry as given and reports whether it was new. A live
  // frame claims its attempt here too, so the feed never repeats it.
  claim(entry: Pick<MissedCallNotificationV1, 'call_id' | 'revision'>): boolean {
    const id = missedCallAlertId(entry);
    if (this.given.has(id)) return false;
    this.given.add(id);
    return true;
  }

  async next(): Promise<MissedCallNotificationV1[]> {
    const out: MissedCallNotificationV1[] = [];
    for (let pages = 0; pages < maxMissedCallPages; pages++) {
      const result = await this.read(this.cursor);
      if (!result.ok) {
        // A cursor from before a server restart is refused: start again from
        // the beginning; given drops what was already shown.
        if (result.status === 400 && this.cursor !== '') {
          this.cursor = '';
          continue;
        }
        break;
      }
      const page = result.value;
      for (const entry of page.missed_calls ?? []) {
        if (this.claim(entry)) out.push(entry);
      }
      const moved = page.cursor !== undefined && page.cursor !== this.cursor;
      if (page.cursor !== undefined) this.cursor = page.cursor;
      // A page that says more without moving would be asked again forever.
      if (!page.more || !moved) break;
    }
    return out;
  }
}

// missedRing is the entry a live frame stands for: the callee's own ring,
// just missed. The frame names no caller, so the entry has no caller_name;
// the receiver looks the conversation up. null for any other frame.
function missedRing(event: PersonEvent): MissedCallNotificationV1 | null {
  if (!('frame' in event) || event.frame.kind !== 'call') return null;
  const frame = event.frame.frame;
  if (frame.schema !== privateCallStateV1Schema || frame.call.state !== 'missed' || frame.call.role !== 'callee') return null;
  const { call } = frame;
  return {
    schema: missedCallNotificationV1Schema, call_id: call.id, revision: call.revision,
    conversation_id: call.conversation_id, caller_id: call.caller_id, missed_at: call.ended_at ?? new Date().toISOString(),
  };
}

// useMissedCalls reads the feed while enabled: at once, each time the person
// stream opens (a reconnect may have missed a frame), and when one of this
// person's rings is missed. Reads never overlap; one asked for during a read
// follows it. A missed ring seen live is given at once, with live true,
// whatever the feed says: the feed is gated by the server's copy of the
// policy, which a browser may never have written. Feed entries and live
// frames share one record of what was given, by (call_id, revision), so each
// attempt reaches receive once. clear is called when the stream says this
// sign-in has lost access.
export function useMissedCalls({ enabled, scope, receive, clear, read = readPending, hub = personHub }: {
  readonly enabled: boolean;
  // The person stream's account scope, `${origin}/${account}`.
  readonly scope: string;
  readonly receive: (entries: readonly MissedCallNotificationV1[], live: boolean) => void;
  readonly clear: () => void;
  readonly read?: PendingRead;
  readonly hub?: PersonHub;
}) {
  const latest = useRef({ enabled, scope, receive, clear });
  latest.current = { enabled, scope, receive, clear };
  useEffect(() => {
    if (!enabled) return;
    const feed = new MissedCallFeed(read);
    // Changed by the callbacks and the clean-up while a read is awaited, so
    // read through functions the compiler does not narrow across the await.
    const state = { active: true, running: false, again: false };
    const ended = () => !state.active || !latest.current.enabled || latest.current.scope !== scope;
    const askedAgain = () => state.again;
    const refresh = async () => {
      if (state.running) {
        state.again = true;
        return;
      }
      state.running = true;
      try {
        do {
          state.again = false;
          const entries = await feed.next();
          if (ended()) return;
          if (entries.length > 0) latest.current.receive(entries, false);
        } while (askedAgain() && !ended());
      } finally {
        state.running = false;
      }
    };
    void refresh();
    const leave = hub.subscribe({
      scope,
      receive: (event) => {
        if (ended()) return;
        if ('accessLost' in event) {
          latest.current.clear();
          return;
        }
        const ring = missedRing(event);
        if (ring !== null && feed.claim(ring)) latest.current.receive([ring], true);
        if ('open' in event || ring !== null) void refresh();
      },
    });
    return () => {
      state.active = false;
      leave();
    };
  }, [enabled, scope, read, hub]);
}
