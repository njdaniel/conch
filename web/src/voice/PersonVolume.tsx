import { useBlocksContext } from '../blocks';
import { Glyph } from '../Icons';
import type { SetMuted, SetVolume } from './volumes';

// One person's volume and mute for the viewer alone (issues #661, #3575): the
// slider and Mute for me that Voice options lists for each other person in
// voice, and that a channel list occupant row's menu holds (issue #3365), and
// the words and the button their tile shares. All set the same thing, through
// the same calls (volumes.ts); nobody else hears a difference or is told.

// percent is a volume as the page shows it: 0.4 is 40.
export const percent = (volume: number): number => Math.round(volume * 100);

// What is said of someone the viewer muted. Never "Muted" alone, nor its crossed
// microphone: that is someone's own muted microphone (VoiceSilence).
export const mutedByYou = 'muted by you';

// mutedForYou is whether a volume is a mute.
export const mutedForYou = (volume: number | undefined): boolean => volume !== undefined && percent(volume) === 0;

// volumeWords says that this page plays someone at other than full volume, or
// not at all: why they may sound quiet. Null at full volume, or while none is
// set.
export function volumeWords(volume: number | undefined): string | null {
  if (volume === undefined || percent(volume) === 100) return null;
  return mutedForYou(volume) ? mutedByYou : `volume ${String(percent(volume))}%`;
}

// The names of the button that mutes someone for the viewer, or unmutes them.
export const muteName = (name: string, muted: boolean): string => (muted ? `Unmute ${name}` : `Mute ${name} for you`);
export const muteWords = (muted: boolean): string => (muted ? 'Unmute' : 'Mute for me');

// PersonVolume is the slider, 0 to 100% in steps of 5%, with its label and
// value, and the mute. sharing says they share a screen, whose sound is not
// theirs to be muted here: it has a volume and a mute of its own (ShareView).
export function PersonVolume({ id, principal, name, volume, sharing = false, onVolume, onMute }: {
  readonly id: string;
  readonly principal: number;
  readonly name: string;
  readonly volume: number | undefined;
  readonly sharing?: boolean;
  readonly onVolume: SetVolume;
  readonly onMute: SetMuted;
}) {
  const { blocked } = useBlocksContext();
  const value = percent(volume ?? 1);
  const muted = mutedForYou(volume);
  const hint = !muted ? null : blocked.has(principal) ? 'You blocked them, so they are muted here.' : sharing ? 'Only their voice. Their stream has its own Mute share.' : null;
  return (
    <div className="voice-volume">
      <label htmlFor={id}>Volume of {name}</label>
      <input
        id={id}
        type="range"
        min={0}
        max={100}
        step={5}
        value={value}
        aria-valuetext={muted ? mutedByYou : `${String(value)}%`}
        onChange={(e) => {
          onVolume(principal, Number(e.target.value) / 100);
        }}
      />
      <span className="voice-volume-value" aria-hidden="true">
        {value}%
      </span>
      <button type="button" className="voice-volume-mute" aria-label={muteName(name, muted)} onClick={() => { onMute(principal, !muted); }}>
        <Glyph name={muted ? 'speakerOff' : 'speaker'} />
        {muteWords(muted)}
      </button>
      {hint === null ? null : <p className="hint">{hint}</p>}
    </div>
  );
}
