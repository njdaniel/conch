// Voice presence: the roster, who is transmitting, who is muted or deafened,
// who holds a camera claim and every live screen share (voice-control-plane.md §6,
// voice-multi-share.md §2, issue #1509). The socket is open for the channel
// shown whether or not the caller has joined; after the server closes it, one
// snapshot read learns why.
import { voicePresenceV2, voicePresenceV3, type VoicePresence, type VoicePresenceV1, type VoicePresenceV2, type VoicePresenceV3, type VoiceShareQualityV3 } from '../schema/voice';

type Presence = VoicePresenceV1 | VoicePresence;
import { fromServer } from '../schema/validate';

// parsePresence reads one socket frame; null for anything that is not a
// presence document of this version.
export function parsePresence(data: unknown): VoicePresence | null {
  if (typeof data !== 'string') return null;
  try {
    const body: unknown = JSON.parse(data);
    if (fromServer(voicePresenceV3)(body).length === 0) return body as VoicePresenceV3;
    return fromServer(voicePresenceV2)(body).length === 0 ? (body as VoicePresenceV2) : null;
  } catch {
    return null;
  }
}

export interface Occupant {
  readonly principal: number;
  readonly transmitting: boolean;
  readonly muted?: boolean;
  readonly deafened?: boolean;
  // Muted for everyone by a moderator (issue #3609), apart from their own mute.
  readonly serverMuted?: boolean;
  // Holds a screen share of their own (issue #444, #1509), and whether it has sound.
  readonly sharing: boolean;
  readonly sharingAudio: boolean;
  // Holds a camera claim (ADR-015): what conchd granted, not what this page
  // receives, and never how the person's own page says it sends (S5).
  readonly camera: boolean;
  // When they joined, for the call view's order.
  readonly joinedAt: string;
}

type Participant = Presence['rooms'][number]['participants'][number];

function occupant(x: Participant): Occupant {
  const muted = 'muted' in x && x.muted === true;
  const deafened = 'deafened' in x && x.deafened === true;
  const serverMuted = 'server_muted' in x && x.server_muted === true;
  return {
    principal: x.principal_id,
    transmitting: x.transmitting,
    ...(muted ? { muted } : {}),
    ...(deafened ? { deafened } : {}),
    ...(serverMuted ? { serverMuted } : {}),
    sharing: x.sharing === true,
    sharingAudio: x.sharing_audio === true,
    camera: x.camera === true,
    joinedAt: x.joined_at,
  };
}

// occupants is who is in the channel-wide room (the one with no audience).
export function occupants(p: Presence | null): Occupant[] {
  const room = p?.rooms.find((r) => r.audience === undefined);
  return (room?.participants ?? []).map(occupant);
}

// serverMutes is whom a moderator muted for everyone in the channel-wide room,
// and who there is not (issue #3609). Null where the document does not say:
// only version 3 has the field.
export function serverMutes(p: Presence | null): ReadonlyMap<number, boolean> | null {
  if (p === null || !p.available || p.schema !== 'conch.voice_presence.v3') return null;
  return new Map(occupants(p).map((o) => [o.principal, o.serverMuted === true]));
}

// serverMutedIn is whether a moderator muted one person there: null while the
// document does not list them yet, and undefined where it cannot say, as from
// a server that has no such mute.
export function serverMutedIn(p: Presence | null, principal: number): boolean | null | undefined {
  const muted = serverMutes(p);
  return muted === null ? undefined : muted.get(principal) ?? null;
}

// Sharer is one participant's live stream: its claim start and the quality the
// sharer declared, not a measurement (voice-multi-share.md §2.2, §3.2, #1509).
export interface Sharer extends Occupant {
  readonly startedAt: string;
  readonly quality: VoiceShareQualityV3 | null;
}

// qualityLabel formats a declared resolution and frame rate for a stream tile;
// null means the sharer declared none (voice-multi-share.md §3, #1509).
export function qualityLabel(quality: VoiceShareQualityV3 | null): string | null {
  if (quality === null) return null;
  const resolution = quality.resolution === 'source' ? 'Source' : quality.resolution;
  return `${resolution} · ${String(quality.frame_rate)} fps`;
}

// sharers is everyone sharing a screen in the channel-wide room, replacing the
// old at-most-one sharer read (voice-multi-share.md §2, issue #1509). Stream
// order is the claim's start time, oldest first and newest last.
export function sharers(p: VoicePresence | null): Sharer[] {
  const room = p?.rooms.find((r) => r.audience === undefined);
  return (room?.participants ?? [])
    .filter((x) => x.sharing === true && x.share_started_at !== undefined)
    .map((x) => ({
      ...occupant(x),
      startedAt: x.share_started_at ?? '',
      quality: x.share_quality ?? null,
    }))
    .sort((a, b) => {
      const at = Date.parse(a.startedAt) - Date.parse(b.startedAt);
      return Number.isNaN(at) || at === 0 ? a.principal - b.principal : at;
    });
}

// cameraHolders is who holds a camera claim in the channel-wide room.
export function cameraHolders(p: Presence | null): Set<number> {
  return new Set(occupants(p).filter((o) => o.camera).map((o) => o.principal));
}

// principalOf reads the principal id out of an identity p<id>. A suffixed
// identity (a companion or a viewer, voice-control-plane.md §13) is nobody
// here: it never speaks, and holds no camera.
export function principalOf(identity: string): number | null {
  const m = /^p(\d+)$/.exec(identity);
  return m === null || m[1] === undefined ? null : Number(m[1]);
}

// publisherOf is whose stream a remote participant's share tracks are: the
// person's own p<id>, or their desktop companion p<id>.screen, which publishes
// that person's screen (voice-control-plane.md §13, voice-multi-share.md
// §7.4). A viewer, p<id>.view, publishes nothing and is nobody's stream; so is
// any other identity.
export function publisherOf(identity: string): number | null {
  const m = /^p(\d+)(?:\.screen)?$/.exec(identity);
  return m === null || m[1] === undefined ? null : Number(m[1]);
}

// personOf is the person a connection of this page stands for: p<id>, or the
// derived identities conchd issues for that person (p<id>.screen, p<id>.view).
// It is what keeps the person's own stream, whichever participant publishes
// it, out of what this page watches.
export function personOf(identity: string): number | null {
  const m = /^p(\d+)(?:\.(?:screen|view))?$/.exec(identity);
  return m === null || m[1] === undefined ? null : Number(m[1]);
}
