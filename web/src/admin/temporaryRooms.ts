// What the console knows of temporary voice rooms (Permissions V2 B7b, issue
// #3258; docs/design/permissions-v2/03-design.md §6.2, §7): the settings as
// the server last said them, and whether this server has such rooms at all.
//
// `available` is the server's own word (TemporaryRoomSettingsV1): a server
// that cannot make a room yet leaves it out, whatever its switch says. The
// console then offers nothing that would do nothing: no settings screen, and
// a permission row that says the rooms are not available yet.
import { useCallback, useEffect, useRef, useState } from 'react';
import * as api from '../api';
import type { KnownPermissionLimit, TemporaryRoomSettingsV1 } from '../schema/permission';

// The four limits that bound temporary rooms (decision D-B3-2).
const roomLimits: ReadonlySet<string> = new Set<KnownPermissionLimit>([
  'temporary_rooms_owned_per_person',
  'temporary_room_creations_per_hour',
  'temporary_rooms_at_once',
  'temporary_room_max_capacity',
]);

export function isRoomLimit(limit: string): boolean {
  return roomLimits.has(limit);
}

// The disclosure of design 03 §6.2, word for word: beside the permission when
// members have it or are being given it, and on the settings screen.
export const temporaryRoomsDisclosure = 'Members who can start rooms can make them invite-only, with a chat only the people they add can read, while the room lasts.';
// What a server without temporary rooms says: whole in the permission's row,
// and in short on each limit.
export const notYet = 'Not available on this server yet.';
export const temporaryRoomsNotYet = `${notYet} A later release adds temporary voice rooms.`;

// roomsOpenLine is how many temporary rooms are open now (design §7 item 4).
export function roomsOpenLine(n: number): string {
  return n === 1 ? '1 temporary room is open.' : `${String(n)} temporary rooms are open.`;
}

export interface TemporaryRooms {
  // The settings as last read; null until then, or when they cannot be read.
  readonly settings: TemporaryRoomSettingsV1 | null;
  // Whether this server has temporary rooms; null until it is known.
  readonly available: boolean | null;
  // Reads the settings again, and answers with them, or null when it could not.
  readonly read: () => Promise<TemporaryRoomSettingsV1 | null>;
  // Takes the settings a write answered with.
  readonly take: (settings: TemporaryRoomSettingsV1) => void;
}

// useTemporaryRooms reads the settings (any operator may) while `on`: when it
// turns true, when the permissions change, and, on a server that has rooms,
// when the directory changes, as it does when a room is made or closed.
export function useTemporaryRooms(on: boolean, permissionsChanged: number, directoryChanged: number, onUnauthorized: () => void): TemporaryRooms {
  const [settings, setSettings] = useState<TemporaryRoomSettingsV1 | null>(null);
  const [available, setAvailable] = useState<boolean | null>(null);
  // Counts the reads and answers taken, so an answer to an earlier read is
  // dropped: the newest wins.
  const reads = useRef(0);
  const unauthorized = useRef(onUnauthorized);
  unauthorized.current = onUnauthorized;

  const take = useCallback((next: TemporaryRoomSettingsV1) => {
    reads.current++;
    setSettings(next);
    setAvailable(next.available === true);
  }, []);

  const read = useCallback(async () => {
    const mine = ++reads.current;
    const result = await api.temporaryRoomSettings();
    if (mine !== reads.current) return null;
    if (result.ok) {
      setSettings(result.value);
      setAvailable(result.value.available === true);
      return result.value;
    }
    if (result.failure === 'unauthorized') unauthorized.current();
    // A server from before the route has no temporary rooms.
    else if (result.status === 404) setAvailable(false);
    return null;
  }, []);

  useEffect(() => {
    if (on) void read();
    return () => {
      reads.current++;
    };
  }, [on, permissionsChanged, read]);

  const seen = useRef(directoryChanged);
  useEffect(() => {
    if (seen.current === directoryChanged) return;
    seen.current = directoryChanged;
    if (on && available === true) void read();
  }, [on, available, directoryChanged, read]);

  return { settings, available, read, take };
}
