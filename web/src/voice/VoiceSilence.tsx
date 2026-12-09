import { Glyph } from '../Icons';

export type Silence = 'muted' | 'deafened';

// Deafening also blocks the microphone and takes precedence over mute.
export function voiceSilence({ muted, deafened }: { readonly muted?: boolean; readonly deafened?: boolean }): Silence | undefined {
  if (deafened) return 'deafened';
  if (muted) return 'muted';
  return undefined;
}

export function VoiceSilence({ silence }: { readonly silence: Silence }) {
  const label = silence === 'deafened' ? 'Deafened' : 'Muted';
  return (
    <span className={`voice-silence ${silence}`} role="img" aria-label={label} title={label}>
      <Glyph name={silence === 'deafened' ? 'headphonesOff' : 'micOff'} />
    </span>
  );
}
