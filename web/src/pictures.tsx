// The picture of a principal, for the places that know only their id: in
// voice, on a camera tile that is off, in the direct messages (issue #3763).
// There is one answer for all of them, from what the server already told the
// page: whoami for the viewer, the open channel's member list, which its
// socket keeps up to date, for its members, and the community directory for
// everybody else.
//
// The directory names exactly those the viewer may know, so nobody else has a
// picture here, and none is asked for. It is read once, as one list, when
// somebody is drawn whom the first two don't hold, and again when the server
// says that it changed (conch.directory_changed.v1), when the permissions are
// read again (each open of the events socket, #3841), or when the page has been
// cut off. Until it answers, and where it can't be read, a person has their
// initial.
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import * as api from './api';
import { Avatar } from './Icons';
import type { Person } from './useLiveChannel';

export interface PictureSource {
  // The picture's sha-256; null without one, or for somebody not known here.
  readonly of: (id: number) => string | null;
  // Whether of(id) is answered without the directory.
  readonly held: (id: number) => boolean;
  // Asks for the directory while somebody is drawn who needs it.
  readonly need: () => () => void;
}

export const Pictures = createContext<PictureSource | null>(null);

type Hashes = ReadonlyMap<number, string | null>;

export function usePictures({ viewer, avatar, people, tick, reachable, onUnauthorized }: {
  // The signed-in principal, or null; and their own picture, from whoami.
  readonly viewer: number | null;
  readonly avatar: string | null | undefined;
  // The people of the channel on screen.
  readonly people: ReadonlyMap<number, Person>;
  // Counts the server's words that the directory changed, and the reads of the
  // permissions: a signal sent between two events sockets reaches no one.
  readonly tick: number;
  readonly reachable: boolean;
  readonly onUnauthorized: () => void;
}): PictureSource {
  const [directory, setDirectory] = useState<{ readonly viewer: number; readonly byId: Hashes } | null>(null);
  const [needed, setNeeded] = useState(false);
  const drawn = useRef(0);
  // The tick the last read was made for; null when one is due.
  const asked = useRef<number | null>(null);
  const reads = useRef(0);
  const unauthorized = useRef(onUnauthorized);
  unauthorized.current = onUnauthorized;

  // Another person, or nobody, is signed in: an answer on its way is not
  // theirs. Before the read, which is the new one's.
  useEffect(() => {
    reads.current++;
    asked.current = null;
  }, [viewer]);
  useEffect(() => {
    // Whatever changed while the page is cut off, no signal says so later.
    if (!reachable) asked.current = null;
    if (viewer === null || !reachable || !needed || asked.current === tick) return;
    asked.current = tick;
    const mine = ++reads.current;
    void api.directoryMembers().then((result) => {
      if (mine !== reads.current) return;
      if (result.ok) setDirectory({ viewer, byId: new Map(result.value.members.map((m) => [m.id, m.avatar_sha256 ?? null])) });
      else {
        asked.current = null;
        if (result.failure === 'unauthorized') unauthorized.current();
      }
    });
  }, [viewer, reachable, needed, tick]);

  const need = useCallback(() => {
    drawn.current++;
    setNeeded(true);
    return () => { setNeeded(--drawn.current > 0); };
  }, []);
  return useMemo(() => {
    const known = directory !== null && directory.viewer === viewer ? directory.byId : null;
    return {
      of: (id) => {
        if (id === viewer) return avatar ?? null;
        const person = people.get(id);
        if (person !== undefined) return person.avatar ?? null;
        return known?.get(id) ?? null;
      },
      held: (id) => id === viewer || people.has(id),
      need,
    };
  }, [directory, viewer, avatar, people, need]);
}

// usePicture is the picture of principal id, for a place that has no other
// source for it.
export function usePicture(id: number): string | null {
  const pictures = useContext(Pictures);
  const need = pictures === null || id <= 0 || pictures.held(id) ? null : pictures.need;
  useEffect(() => need?.(), [need]);
  return pictures === null ? null : pictures.of(id);
}

// Face is a person's Avatar where only their id is known. It gives way to the
// pictures beside messages (avatarCache.ts).
export function Face({ id, name }: { readonly id: number; readonly name: string }) {
  return <Avatar id={id} name={name} avatar={usePicture(id)} behind />;
}
