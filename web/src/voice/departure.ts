// The roster and the channel list just after this page leaves voice (issue
// #2681).
//
// conchd learns of a leave from LiveKit on its poller's next pass (at most
// voicePassGapMax, 1.5 s, apart), so for a moment after Leave voice both its
// presence and its occupancy still list the leaver. The voice client names
// the connection the page left (a Departure: the channel, that connection's
// joined_at, to the millisecond, and when it left), and only when it was the
// person's one connection presence could show. While the channel's presence
// on screen still shows that listing, or one from before it (which has ended
// too, issue #2762), the strip leaves it out. The channel list takes the
// person off the occupancy document current at the leave, even if presence
// drops the listing first.
// A new listing (another device, a rejoin, a Watch only viewer) has a later
// joined_at and is shown at once. Both corrections end departureBound after
// the leave. Where presence for that channel is not on screen, the server's
// count is shown, stale for up to a pass.
import { useLayoutEffect, useSyncExternalStore } from 'react';
import type { InVoice, Voices } from './useOccupancy';

// departureBound is how long after a leave any correction may last, in ms:
// two poller passes at voicePassGapMax (1.5 s). By then the server has seen
// the leave, so whatever presence and occupancy say is shown as they say it.
// It bounds every race the checks below miss: at worst an entry is missing
// for this long, never for longer.
export const departureBound = 3000;

// A correction of one channel's occupancy: whose count to take off, and the
// occupancy document that was current at the leave. Only that document is
// corrected: any later one is the server's own, and is trusted as it is.
interface Correction {
  readonly principal: number;
  readonly occupancy: InVoice;
}

// The corrections, by channel id. Shared because the voice strip, which
// knows the departure and has the presence, is not where the channel list
// is drawn.
let departed: ReadonlyMap<number, Correction> = new Map();
const listeners = new Set<() => void>();

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

function snapshot(): ReadonlyMap<number, Correction> {
  return departed;
}

function mark(channel: number, correction: Correction | null): void {
  const was = departed.get(channel);
  if (was === correction || (was === undefined && correction === null)) return;
  if (was !== undefined && correction !== null && was.principal === correction.principal && was.occupancy === correction.occupancy) return;
  const next = new Map(departed);
  if (correction !== null) next.set(channel, correction);
  else next.delete(channel);
  departed = next;
  for (const listener of [...listeners]) listener();
}

// useDepartedOccupancy says, while channel is not null, that the viewer's
// count in that channel's occupancy document atLeave is their own departed
// connection and nothing else.
export function useDepartedOccupancy(channel: number | null, viewer: number, atLeave: InVoice): void {
  useLayoutEffect(() => {
    if (channel === null) return;
    const correction = { principal: viewer, occupancy: atLeave };
    mark(channel, correction);
    return () => {
      if (departed.get(channel) === correction) mark(channel, null);
    };
  }, [channel, viewer, atLeave]);
}

// useVisibleOccupancy is occupancy without the viewer where their count is
// their own departed connection, in the document current at the leave. A
// count-only document (a conchd from before issue #1103) names nobody, so it
// cannot be told and is left as it is.
export function useVisibleOccupancy(occupancy: InVoice, viewer: number): InVoice {
  const marked = useSyncExternalStore(subscribe, snapshot);
  let visible: Map<number, Voices> | undefined;
  for (const [channel, { principal, occupancy: atLeave }] of marked) {
    const voices = occupancy.get(channel);
    if (principal !== viewer || atLeave !== occupancy || voices?.people?.includes(viewer) !== true) continue;
    visible ??= new Map(occupancy);
    if (voices.count <= 1) {
      visible.delete(channel);
      continue;
    }
    const people = voices.people.filter((id) => id !== viewer);
    const sharing = voices.sharing?.filter((id) => id !== viewer) ?? [];
    visible.set(channel, sharing.length === 0 ? { count: voices.count - 1, people } : { count: voices.count - 1, people, sharing });
  }
  return visible ?? occupancy;
}
