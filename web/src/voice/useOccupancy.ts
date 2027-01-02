// Voice occupancy (issue #596, docs/design/voice-occupancy.md §6): how many
// people are in each channel's voice room, and who (issue #1103), for every
// channel the viewer may see voice in, so that "meet in voice" can be found
// from any channel. One socket per signed-in page, not one per channel.
//
// It is counts and principal ids, and who of them is sharing a screen (issue
// #2555), and nothing else: names are resolved from
// the channel's members (useOccupantNames.ts). It joins nothing: this file
// reaches neither the SDK nor the voice client, and asks for no device.
// Seeing that people are in voice somewhere only says so; opening that
// channel is the reader's choice, and joining it is the strip's Join voice,
// as everywhere.
import { useEffect, useRef, useState, type RefObject } from 'react';
import * as api from '../api';
import { voiceOccupancyV1, type VoiceOccupancyV1 } from '../schema/voice';
import { Feed, type FeedStatus } from '../state/feed';
import { fromServer } from '../schema/validate';

const realClock = {
  setTimeout: (run: () => void, ms: number) => window.setTimeout(run, ms),
  clearTimeout: (handle: unknown) => {
    window.clearTimeout(handle as number);
  },
};

// Who is in one channel's voice: how many, and, when the server states it,
// which principals, ascending by id. `people` is null for a document that
// did not state them (a conchd from before issue #1103): the count alone.
// `sharing` is who of `people` is sharing a screen (issue #2555), ascending;
// absent or empty when nobody is, or from a conchd that does not say.
export interface Voices {
  readonly count: number;
  readonly people: readonly number[] | null;
  readonly sharing?: readonly number[];
}

// Who is in each channel's voice, by channel id. A channel with nobody in
// voice, or one the viewer may not see voice in, has no entry.
export type InVoice = ReadonlyMap<number, Voices>;

export const nobody: InVoice = new Map();

// parseOccupancy reads one socket frame; null for anything that is not an
// occupancy document of this version.
export function parseOccupancy(data: unknown): VoiceOccupancyV1 | null {
  if (typeof data !== 'string') return null;
  try {
    const body: unknown = JSON.parse(data);
    return fromServer(voiceOccupancyV1)(body).length === 0 ? (body as VoiceOccupancyV1) : null;
  } catch {
    return null;
  }
}

// countsOf is what a document says, as the page shows it: the channels with
// someone in voice. Voice not set up, or LiveKit out of reach, is nobody
// anywhere: a count last seen is not shown as if it were current.
export function countsOf(doc: VoiceOccupancyV1): InVoice {
  if (!doc.configured || !doc.available) return nobody;
  const counts = new Map<number, Voices>();
  for (const c of doc.channels) {
    if (c.in_voice <= 0) continue;
    const people = c.principal_ids ?? null;
    // A share is a person's: one the row does not name is not shown.
    const sharing = people === null ? [] : (c.sharing_principal_ids ?? []).filter((id) => people.includes(id));
    counts.set(c.channel_id, sharing.length === 0 ? { count: c.in_voice, people } : { count: c.in_voice, people, sharing });
  }
  return counts;
}

// sameIds says whether two ascending id lists are the same ids.
function sameIds(a: readonly number[], b: readonly number[]): boolean {
  return a.length === b.length && a.every((id, i) => id === b[i]);
}

// sameVoices says whether two channels' voices are the same people, sharing
// the same screens.
function sameVoices(a: Voices, b: Voices): boolean {
  if (a.count !== b.count) return false;
  if (!sameIds(a.sharing ?? [], b.sharing ?? [])) return false;
  if (a.people === null || b.people === null) return a.people === b.people;
  return sameIds(a.people, b.people);
}

// same says whether two sets of voices are equal, so that a frame that
// changes nothing the page shows does not draw it again.
function same(a: InVoice, b: InVoice): boolean {
  if (a.size !== b.size) return false;
  for (const [id, v] of a) {
    const other = b.get(id);
    if (other === undefined || !sameVoices(v, other)) return false;
  }
  return true;
}

// How long after a 1008 close the read that says why is made.
export const settleDelay = 1000;

export function useOccupancy({
  signedIn,
  voiceAllowed,
  reachable,
  onUnauthorized,
  reread,
}: {
  readonly signedIn: boolean;
  // Whether the viewer may see and use voice: a human whose access includes
  // it. Without it no socket is opened and nothing is read.
  readonly voiceAllowed: boolean;
  // Whether conchd is reached: the status line's Connected.
  readonly reachable: boolean;
  readonly onUnauthorized: () => void;
  readonly reread?: RefObject<(() => void) | null>;
}): InVoice {
  const [counts, setCounts] = useState<InVoice>(nobody);
  const feedRef = useRef<Feed | null>(null);
  const feedStatus = useRef<FeedStatus | null>(null);

  useEffect(() => {
    setCounts(nobody);
    // conchd refuses a person without voice (and an agent) before the
    // upgrade, which reaches the page as a close 1006 that the feed would
    // retry for ever (#585): no socket is opened for them.
    if (!signedIn || !voiceAllowed) return;
    let live = true;
    const show = (doc: VoiceOccupancyV1) => {
      const next = countsOf(doc);
      setCounts((prev) => (same(prev, next) ? prev : next));
    };
    // Whether the counts shown are from a read made since the last attempt.
    let fresh = false;
    const feed = new Feed({
      // The socket is the viewer's, not a channel's.
      channel: '',
      clock: realClock,
      after: () => 0,
      // A frame comes only when a count changes, so the silence watchdog is
      // long: a reconnect is a fresh document.
      silence: 300_000,
      open: (_channel, _after, events) => api.openOccupancySocket(events),
      onFrame: (data) => {
        const doc = parseOccupancy(data);
        if (doc === null || !live) return;
        show(doc);
      },
      onStatus: (status: FeedStatus) => {
        if (!live) return;
        feedStatus.current = status;
        if (status === 'unauthorized') onUnauthorized();
        else if (status === 'connecting') fresh = false;
        // Out of reach, the counts from before may be wrong by now: none are
        // shown until the socket is back. A wait after a read that answered
        // keeps what the read said.
        else if (status === 'waiting' && !fresh) setCounts(nobody);
        else if (status === 'denied') settle();
      },
    });
    // A 1008 close says only that the server meant it. One read says why. A
    // refusal (voice withdrawn, say) is the answer, and nothing more is
    // asked; a read that answers, or that got no answer, sends the feed back
    // through its backoff rather than retrying at once.
    //
    // The read waits a second first. This socket is closed the moment a
    // credential is revoked, and a sign out everywhere from another tab of
    // this browser is said by that tab ("Signed out in another tab") once its
    // own answer comes: a read at once would get its 401 first and say the
    // credential stopped working instead.
    let pause: unknown = null;
    const settle = () => {
      setCounts(nobody);
      pause = realClock.setTimeout(() => {
        pause = null;
        void api.getVoiceOccupancy().then((result) => {
          if (!live) return;
          if (result.ok) {
            show(result.value);
            fresh = true;
            feed.retryLater();
          } else if (result.failure === 'unauthorized') onUnauthorized();
          else if (result.code === undefined) feed.retryLater();
        });
      }, settleDelay);
    };
    feedStatus.current = null;
    feedRef.current = feed;
    // A new connection starts with a fresh list of who is in voice.
    if (reread !== undefined) reread.current = () => {
      if (pause !== null) realClock.clearTimeout(pause);
      pause = null;
      feed.start();
    };
    feed.start();
    return () => {
      live = false;
      if (pause !== null) realClock.clearTimeout(pause);
      feed.stop();
      feedRef.current = null;
      feedStatus.current = null;
      if (reread !== undefined) reread.current = null;
    };
  }, [signedIn, voiceAllowed, onUnauthorized, reread]);

  // Back in reach (the status line says Connected): a feed waiting out its
  // backoff, up to 30 s, tries again at once.
  useEffect(() => {
    if (reachable && feedStatus.current === 'waiting') feedRef.current?.start();
  }, [reachable]);

  return signedIn && voiceAllowed ? counts : nobody;
}
