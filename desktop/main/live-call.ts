// What call is live, as a display name for the person (issue #2726): the
// question a profile switch asks before it ends one. Input: the voice view
// and the live share's channel, both main's own records. Output: "#lounge",
// "a private call", "#lounge (sharing your screen)", or null when none is
// live. It owns nothing and never returns a credential or an id.
import type { NativeVoiceView } from '../../web/src/platform/desktop/bridge.ts';

const hash = (channel: string): string => (channel.startsWith('#') ? channel : `#${channel}`);

export interface LiveCall {
  readonly name: string;
  // True when only a screen share is live, with no voice: the words differ.
  readonly sharing?: true;
}

export function liveCallName(voice: Pick<NativeVoiceView, 'status' | 'call' | 'channel'>, shareChannel: string | null): LiveCall | null {
  // In voice, talking or not: a join under way counts, as it ends with the switch.
  if (voice.status === 'starting' || voice.status === 'running') {
    if (voice.call !== undefined) return { name: 'a private call' };
    if (voice.channel !== null) return { name: hash(voice.channel) };
  }
  if (shareChannel !== null) return { name: hash(shareChannel), sharing: true };
  return null;
}
