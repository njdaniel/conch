// The roster and the channel list just after this page leaves voice (issue
// #2681).
//
// conchd learns of a leave from LiveKit on its poller's next pass (at most
// voicePassGapMax, 1.5 s, apart), so for a moment after Leave voice both its
// presence and its occupancy still list the leaver. The page knows which
// connection it left (a Departure: the channel and LiveKit's joined_at for
// that connection), and presence names each person with the joined_at of the
// one connection it shows for them (the microphone connection, or a Watch
// only viewer when that is all there is). So the page drops exactly its own
// departed connection while the server catches up, and never another
// device's: a second device, a Watch only viewer left behind, or a rejoin
// elsewhere is shown with a different joined_at, and stays listed.
//
// Nothing here is timed. The correction holds while the channel's presence,
// on screen, still shows the departed connection, or shows the person not at
// all while occupancy lags it; it ends when presence shows another connection
// of theirs, when the page shows another channel, or when it joins again.
import { useLayoutEffect, useSyncExternalStore } from 'react';
import type { Occupant } from './presence';
import type { InVoice, Voices } from './useOccupancy';

// isConnection says whether presence shows o for the connection LiveKit says
// joined in the second joinedAt. LiveKit gives the browser whole seconds and
// conchd milliseconds: a second connection of the same person in the same
// second (a takeover, not a Leave) is the one it cannot tell apart.
export function isConnection(o: Occupant, joinedAt: number): boolean {
  const at = Date.parse(o.joinedAt);
  return !Number.isNaN(at) && Math.floor(at / 1000) === joinedAt;
}

// The channels, by id, whose occupancy may still count the given principal's
// departed connection. Shared because the voice strip, which knows the
// departure and has the presence, is not where the channel list is drawn.
let departed: ReadonlyMap<number, number> = new Map();
const listeners = new Set<() => void>();

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

function snapshot(): ReadonlyMap<number, number> {
  return departed;
}

function mark(channel: number, principal: number, on: boolean): void {
  if ((departed.get(channel) === principal) === on) return;
  const next = new Map(departed);
  if (on) next.set(channel, principal);
  else next.delete(channel);
  departed = next;
  for (const listener of [...listeners]) listener();
}

// useDepartedOccupancy says, while channel is not null, that the viewer's
// count in that channel's occupancy is their own departed connection.
export function useDepartedOccupancy(channel: number | null, viewer: number): void {
  useLayoutEffect(() => {
    if (channel === null) return;
    mark(channel, viewer, true);
    return () => {
      mark(channel, viewer, false);
    };
  }, [channel, viewer]);
}

// useVisibleOccupancy is occupancy without the viewer where their count is
// their own departed connection. A count-only document (a conchd from before
// issue #1103) names nobody, so it cannot be told and is left as it is.
export function useVisibleOccupancy(occupancy: InVoice, viewer: number): InVoice {
  const marked = useSyncExternalStore(subscribe, snapshot);
  let visible: Map<number, Voices> | undefined;
  for (const [channel, principal] of marked) {
    const voices = occupancy.get(channel);
    if (principal !== viewer || voices?.people?.includes(viewer) !== true) continue;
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
