// A moderator's mute for everyone, as the phone tells it (issue #3610;
// docs/design/moderation.md section 12.5): the words, and which of them holds.
// SDK-free and React-free.
//
// Two things tell a mute, in either order, and one can be missing:
//  - LiveKit's permission opens and closes the microphone (logic/microphone.ts);
//  - version 3 of the voice presence says why: `server_muted`. An older server
//    never says it.
// A moderator is named only on presence's word. The person isn't told who.
import type { VoiceParticipant, VoiceParticipantV3 } from './schema/generated';

export const mutedLine = "Muted by a moderator. Others can't hear you.";
export const liftedLine = 'You can talk again.';
// The microphone was closed during the call, and nothing says by whom.
export const closedLine = "Your microphone is closed. Others can't hear you.";
// On the talk control and in the lists.
export const mutedShort = 'Muted by a moderator';
export const closedShort = 'Microphone closed';

// How long "You can talk again." stays, unless the person talks first.
export const liftedFor = 8000;

export type MuteSays = 'muted' | 'closed' | 'lifted' | null;

export interface MuteFacts {
  // Presence says that a moderator muted this person.
  readonly muted: boolean;
  // This connection may not publish the microphone.
  readonly away: boolean;
  // It could, earlier in this call: its loss is news, and not how somebody
  // who may only listen joined.
  readonly had: boolean;
}

// nextSays is what the person is told, from what they were told before.
export function nextSays(before: MuteSays, { muted, away, had }: MuteFacts): MuteSays {
  if (muted) return 'muted';
  if (away) return had || before !== null ? 'closed' : null;
  return before === null ? null : 'lifted';
}

// sayLine is the sentence. The person's own mute or deafen is still theirs to
// end, so it is said with the lift.
export function sayLine(says: MuteSays, own: { readonly muted: boolean; readonly deafened: boolean }): string | null {
  switch (says) {
    case 'muted':
      return mutedLine;
    case 'closed':
      return closedLine;
    case 'lifted':
      return liftedLine + (own.deafened ? ' You are still deafened.' : own.muted ? ' You are still muted.' : '');
    case null:
      return null;
  }
}

// A participant of either presence version the app reads.
export type VoicePerson = VoiceParticipant | VoiceParticipantV3;

export function serverMuted(p: VoicePerson): boolean {
  return 'server_muted' in p && p.server_muted === true;
}

// The mark on a person: a moderator's mute before their own, since nothing
// they do ends it.
export type Mark = 'moderator' | 'own' | null;

export function markOf(p: VoicePerson): Mark {
  if (serverMuted(p)) return 'moderator';
  // Deafened shuts the microphone too.
  return ('muted' in p && p.muted === true) || ('deafened' in p && p.deafened === true) ? 'own' : null;
}

// personWords is what the list says after a name: words beside the mark, so
// that neither its shape nor its colour has to be known. A muted person is
// never said to be transmitting.
export function personWords(p: VoicePerson): string {
  const mark = markOf(p);
  if (mark === 'moderator') return 'muted by a moderator';
  return [mark === 'own' ? 'muted' : p.transmitting ? 'transmitting' : '', p.can_publish ? '' : 'listening'].filter((w) => w !== '').join(', ');
}
