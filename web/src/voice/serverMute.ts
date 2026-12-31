// A moderator's mute for everyone in one channel's voice (issue #3609;
// docs/design/moderation.md §12): the words of it, which the browser and the
// desktop app share, what the muted person is shown, and who is muted.
//
// It is not Mute for me (PersonVolume.tsx), which silences somebody for the
// viewer alone, nor somebody's own mute (VoiceSilence.tsx). Each has its own
// words and its own glyph: a shield here, a crossed speaker and a crossed
// microphone there.
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react';
import * as api from '../api';
import { channelMismatch, channelMovedLine, type ChannelRef } from '../channelTarget';

// ---- the words

// What the muted person reads, while they are and once they no longer are.
// They are not told who did it.
export const mutedLine = "Muted by a moderator. Others can't hear you.";
export const liftedLine = 'You can talk again.';
// What everyone else reads of them: in full, and where there is room for one
// short word.
export const mutedByModerator = 'muted by a moderator';
export const mutedByModeratorTitle = 'Muted by a moderator';
export const mutedByModeratorShort = 'mod mute';
// The moderator's button.
export const muteForEveryoneWords = (muted: boolean): string => (muted ? 'Unmute for everyone' : 'Mute for everyone');
// What the member list says once it is done: the person may not be in voice,
// where nothing would show it.
export const muteDoneLine = (name: string, muted: boolean): string => (muted ? `${name} is muted for everyone in voice.` : `${name} is no longer muted for everyone in voice.`);

function muteFailedLine(name: string, muted: boolean, result: api.InviteRefusal): string {
  if (result.failure === 'unauthorized') return 'Your sign-in has expired. Sign in again.';
  const undone = `${name} was not ${muted ? 'muted' : 'unmuted'}.`;
  if (result.code === channelMismatch) return `${channelMovedLine} ${undone}`;
  const why = result.message ?? (result.failure === 'network' ? 'Cannot reach the server. Try again.' : 'The server refused the change.');
  return `${undone} ${why}`;
}

// ---- what the muted person is shown

// How long "You can talk again." stays, unless they talk first.
export const liftedFor = 8000;
// How long a microphone that just lost its permission waits for presence to
// say why. LiveKit and presence tell a mute within a moment of each other, in
// either order.
export const holdFor = 3000;

// How long after a lift the permission may take to come back. A pass of the
// server repairs one that a failed call left behind, seconds later.
export const returnWithin = 30_000;

export interface ServerMute {
  // Muted by a moderator, or no longer ("lifted", for a moment), else null.
  readonly says: 'muted' | 'lifted' | null;
  // The microphone has no permission, and presence may still say that this is
  // a mute: nothing is taken away from the person's controls meanwhile.
  readonly hold: boolean;
}

// useServerMute is what the viewer's own voice says of a moderator's mute.
//   - room: the channel joined, or null out of voice.
//   - muted: whether presence says the viewer is muted there; null while it
//     does not list them, and undefined where it cannot say (an older server).
//   - closed: whether the microphone has no permission: the browser's from
//     LiveKit, the desktop app's from its helper; null while not connected.
//   - talking: the viewer sends.
// The mute is over only when presence no longer says so and the permission is
// back, so the two arriving apart never say "You can talk again" too soon.
export function useServerMute({ room, muted, closed, talking }: { readonly room: string | null; readonly muted: boolean | null | undefined; readonly closed: boolean | null; readonly talking: boolean }): ServerMute {
  // had is whether the permission was there in this room, so that its loss is
  // news, and not how somebody who may only listen joined.
  const [held, setHeld] = useState<{ readonly room: string | null; readonly says: ServerMute['says']; readonly had: boolean }>({ room, says: null, had: false });
  let says = held.room === room ? held.says : null;
  if (room === null) says = null;
  else if (muted === true) says = 'muted';
  else if (says === 'muted' && closed === false) says = 'lifted';
  else if (says === 'lifted' && (talking || closed === true)) says = null;
  const had = room !== null && ((held.room === room && held.had) || closed === false);
  if (held.room !== room || held.says !== says || held.had !== had) setHeld({ room, says, had });
  useEffect(() => {
    if (says !== 'lifted') return;
    const timer = window.setTimeout(() => { setHeld((now) => (now.says === 'lifted' ? { ...now, says: null } : now)); }, liftedFor);
    return () => { window.clearTimeout(timer); };
  }, [says]);
  // No longer muted, and still without the permission: something else took it.
  // The page then says what it says of anybody who only listens.
  const other = says === 'muted' && muted === false && closed === true;
  useEffect(() => {
    if (!other) return;
    const timer = window.setTimeout(() => { setHeld((now) => (now.says === 'muted' ? { ...now, says: null } : now)); }, returnWithin);
    return () => { window.clearTimeout(timer); };
  }, [other]);
  // The hold begins with the permission's loss, or with a join without it that
  // presence has not listed yet, and ends by itself. Where presence can't say,
  // there is nothing to wait for.
  const lost = room !== null && closed === true && muted !== undefined && (had || muted === null);
  const [waited, setWaited] = useState(false);
  if (!lost && waited) setWaited(false);
  useEffect(() => {
    if (!lost) return;
    const timer = window.setTimeout(() => { setWaited(true); }, holdFor);
    return () => { window.clearTimeout(timer); };
  }, [lost]);
  return { says, hold: lost && !waited && says !== 'muted' };
}

// ---- who is muted, for whoever may mute

// Two sources, which the channel list, the call and the member list all read
// here, so that they agree. Presence says it of everybody in the room on
// screen, as it changes. Of somebody who is not in voice only the server's
// list knows (GET …/voice/mutes). A moderator's page reads that list when the
// channel comes on screen and when a person's menu opens, and never on a
// timer; its own mutes and presence keep it current in between.
//
// That read is also what says the server can mute at all. One from before the
// mutes has no such route: nothing is offered then, and it is not asked again.
//
// What is known is kept by the channel's id, and every request names the
// channel by its id too (issue #3736): when another channel takes a name,
// neither a mute nor what is said of anybody passes to it. Without the id
// nothing is asked or offered.
interface Mutes {
  readonly lists: ReadonlyMap<number, ReadonlySet<number>>;
  readonly room: { readonly channel: number; readonly muted: ReadonlyMap<number, boolean> } | null;
}

// channelNamed is the channel called name with its id in the page's list, or
// null without either.
export function channelNamed(name: string | null | undefined, id: number | null | undefined): ChannelRef | null {
  return name === null || name === undefined || id === null || id === undefined ? null : { name, id };
}

const nothing: Mutes = { lists: new Map(), room: null };
let mutes = nothing;
let unsupported = false;
// The read under way for each channel, by its turn and the name it asked by:
// one that a mute of this page's, a reset or a new name overtook is not used.
const reads = new Map<number, { readonly turn: number; readonly name: string }>();
let turn = 0;
const listeners = new Set<() => void>();

function publish(next: Mutes): void {
  mutes = next;
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
    // Signed out, or the page is gone: the next person starts with nothing.
    if (listeners.size > 0) return;
    mutes = nothing;
    unsupported = false;
    reads.clear();
  };
}

// useKept keeps what is known while a view of the channel is there: between two
// people's menus nobody else listens.
function useKept(): void {
  useEffect(() => subscribe(() => undefined), []);
}

function withList(channel: number, list: ReadonlySet<number> | null): Mutes {
  const lists = new Map(mutes.lists);
  if (list === null) lists.delete(channel);
  else lists.set(channel, list);
  return { ...mutes, lists };
}

// readMutes reads a channel's list, unless a read of it by its name is under way.
export async function readMutes({ name, id: channel }: ChannelRef): Promise<void> {
  if (unsupported || reads.get(channel)?.name === name) return;
  const mine = ++turn;
  reads.set(channel, { turn: mine, name });
  const before = mutes.room;
  const result = await api.listVoiceMutes({ name, id: channel });
  if (reads.get(channel)?.turn !== mine) return;
  reads.delete(channel);
  if (result.ok) {
    const list = new Set(result.value);
    const { room } = mutes;
    if (room?.channel !== channel) publish(withList(channel, list));
    // The newer of the two is right: the list, unless presence said something
    // while it was read.
    else if (room === before) publish({ ...withList(channel, list), room: { channel, muted: new Map([...room.muted.keys()].map((id) => [id, list.has(id)])) } });
    else publish(withList(channel, list));
  }
  else if (result.status === 404 && result.code === undefined) {
    unsupported = true;
    publish({ ...mutes, lists: new Map() });
  } else if (result.status === 403 || result.status === 404 || result.code === channelMismatch) publish(withList(channel, null));
  // Out of reach, or busy: what is known stays, and the next menu asks again.
}

const isMuted = (held: Mutes, channel: number, id: number): boolean =>
  (held.room?.channel === channel ? held.room.muted.get(id) : undefined) ?? held.lists.get(channel)?.has(id) === true;

function noted(channel: number, id: number, muted: boolean): void {
  const list = new Set(mutes.lists.get(channel));
  if (muted) list.add(id);
  else list.delete(id);
  const { room } = mutes;
  // What this page just did is newer than the last presence.
  const said = room?.channel === channel && room.muted.has(id) ? { channel, muted: new Map(room.muted).set(id, muted) } : room;
  reads.delete(channel);
  publish({ ...withList(channel, list), room: said });
}

// useRoomMutes gives presence's word on everybody in the room on screen; null
// while there is none. A moderator's list follows it, so somebody who leaves
// the call muted is still known to be.
export function useRoomMutes(channel: number | null, muted: ReadonlyMap<number, boolean> | null): void {
  useKept();
  const key = muted === null ? null : [...muted].map(([id, on]) => `${String(id)}:${on ? '1' : '0'}`).join(',');
  const latest = useRef(muted);
  latest.current = muted;
  useEffect(() => {
    const people = latest.current;
    if (channel === null || people === null) return;
    const room = { channel, muted: people };
    const list = mutes.lists.get(channel);
    if (list === undefined) publish({ ...mutes, room });
    else {
      const next = new Set(list);
      for (const [id, on] of people) {
        if (on) next.add(id);
        else next.delete(id);
      }
      publish({ ...withList(channel, next), room });
    }
  }, [channel, key]);
  const known = channel !== null && key !== null;
  useEffect(() => {
    if (!known) return;
    return () => { publish({ ...mutes, room: null }); };
  }, [channel, known]);
}

// useRead is the read of a channel's list for whoever may see it: another
// function only when the channel or its name is another.
function useRead(channel: ChannelRef | null, may: boolean): () => void {
  const name = channel?.name;
  const id = channel?.id;
  return useCallback(() => {
    if (may && name !== undefined && id !== undefined) void readMutes({ name, id });
  }, [name, id, may]);
}

// useReadMutes reads the list when a moderator's view of the channel opens. may
// is whether the viewer may remove people from the channel's voice: nobody else
// asks for it.
export function useReadMutes(channel: ChannelRef | null, may: boolean): void {
  useKept();
  const read = useRead(channel, may);
  useEffect(read, [read]);
}

// useMuted is whether one person is muted for everyone in a channel's voice,
// or null where the viewer is not told or offered anything: without the
// standing, before the list is read, and against an older server.
export function useMuted(channel: ChannelRef | null, id: number, may = true): boolean | null {
  return useSyncExternalStore(subscribe, () => (may && channel !== null && mutes.lists.has(channel.id) ? isMuted(mutes, channel.id, id) : null));
}

export interface MuteButton {
  readonly offered: boolean;
  readonly muted: boolean;
  readonly busy: boolean;
  // Why the last press did not work, and what it did when it worked.
  readonly failed: string | null;
  readonly done: boolean | null;
  readonly press: () => void;
  // Reads the list again: a menu that opens does.
  readonly read: () => void;
}

// useMuteButton is one person's Mute for everyone, or Unmute. Nothing changes
// before the server has agreed, so a refusal leaves the button as it was.
export function useMuteButton(channel: ChannelRef | null, id: number, name: string, may = true): MuteButton {
  const now = useMuted(channel, id, may);
  const [{ busy, failed, done }, setState] = useState<Pick<MuteButton, 'busy' | 'failed' | 'done'>>({ busy: false, failed: null, done: null });
  const lock = useRef(false);
  const muted = now === true;
  const channelName = channel?.name;
  const channelId = channel?.id;
  const press = useCallback(() => {
    if (channelName === undefined || channelId === undefined || lock.current) return;
    lock.current = true;
    setState({ busy: true, failed: null, done: null });
    void api.muteForEveryone({ name: channelName, id: channelId }, id, !muted).then((result) => {
      lock.current = false;
      if (result.ok) noted(channelId, id, !muted);
      setState({ busy: false, failed: result.ok ? null : muteFailedLine(name, !muted, result), done: result.ok ? !muted : null });
    });
  }, [channelName, channelId, id, name, muted]);
  const read = useRead(channel, may);
  return { offered: now !== null, muted, busy, failed, done, press, read };
}
