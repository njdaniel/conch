import { Glyph } from '../Icons';
import { mutedByModeratorTitle } from './serverMute';

export type Silence = 'muted' | 'deafened';

// Deafening also blocks the microphone and takes precedence over mute.
export function voiceSilence({ muted, deafened }: { readonly muted?: boolean; readonly deafened?: boolean }): Silence | undefined {
  if (deafened) return 'deafened';
  if (muted) return 'muted';
  return undefined;
}

// A decorative badge says nothing to assistive technology: where the same
// state is said in words beside it (a roster chip's flag, #2692).
export function VoiceSilence({ silence, decorative = false }: { readonly silence: Silence; readonly decorative?: boolean }) {
  const label = silence === 'deafened' ? 'Deafened' : 'Muted';
  return (
    <span className={`voice-silence ${silence}`} {...(decorative ? { 'aria-hidden': true } : { role: 'img', 'aria-label': label, title: label })}>
      <Glyph name={silence === 'deafened' ? 'headphonesOff' : 'micOff'} />
    </span>
  );
}

// ServerMuted is a moderator's mute for everyone (issue #3609): a shield, in a
// square badge, where somebody's own mute is a crossed microphone in a round
// one, so the two differ by more than colour.
export function ServerMuted({ decorative = false }: { readonly decorative?: boolean }) {
  return (
    <span className="voice-silence server-muted" {...(decorative ? { 'aria-hidden': true } : { role: 'img', 'aria-label': mutedByModeratorTitle })} title={mutedByModeratorTitle}>
      <Glyph name="shieldMic" />
    </span>
  );
}
