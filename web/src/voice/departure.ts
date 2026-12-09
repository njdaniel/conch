// The roster and the channel list just after this page leaves voice (issue
// #2681).
//
// conchd learns of a leave from LiveKit on its poller's next pass (at most
// voicePassGapMax, 1.5 s, apart), so for a moment after Leave voice both its
// presence and its occupancy still list the leaver. The voice client names
// the connection the page left (a Departure: the channel and that
// connection's joined_at, to the millisecond, as presence showed it), and
// only when it was the person's one connection presence could show. While
// the channel's presence on screen still shows exactly that listing, the
// strip leaves it out and the channel list takes the person off that
// channel's count. Nothing is timed, and nothing live is hidden: any other
// connection (another device, a rejoin, a Watch only viewer) has another
// joined_at, and once presence moves on the correction is over for good.
// Where presence for that channel is not on screen, the server's count is
// shown, stale for up to a pass.
import { useLayoutEffect, useSyncExternalStore } from 'react';
import type { InVoice, Voices } from './useOccupancy';

// The channels, by id, whose occupancy still counts the given principal for
// their departed connection alone. Shared because the voice strip, which knows the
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
// count in that channel's occupancy is their own departed connection and
// nothing else.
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
