import { useBlocksContext } from '../blocks';

// One person's volume on this page (issue #661): the slider Voice options
// lists for each other person in voice, and the one a channel list occupant
// row's menu holds (issue #3365). Both set the same thing, through the same
// call; only how loud this page plays them changes.

// percent is a volume as the page shows it: 0.4 is 40.
export const percent = (volume: number): number => Math.round(volume * 100);

// volumeWords says that this page plays someone at other than full volume:
// why they may sound quiet. Null at full volume, or while none is set.
export function volumeWords(volume: number | undefined): string | null {
  if (volume === undefined || percent(volume) === 100) return null;
  return `volume ${String(percent(volume))}%`;
}

// PersonVolume is the slider, 0 to 100% in steps of 5%, with its label and
// value, and for someone blocked and silenced by it the way to hear them
// again (issue #1832). The id names the slider; it is unique on the page.
export function PersonVolume({ id, principal, name, volume, onVolume }: {
  readonly id: string;
  readonly principal: number;
  readonly name: string;
  readonly volume: number | undefined;
  readonly onVolume: (principal: number, volume: number) => void;
}) {
  const { blocked } = useBlocksContext();
  const value = percent(volume ?? 1);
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
        aria-valuetext={`${String(value)}%`}
        onChange={(e) => {
          onVolume(principal, Number(e.target.value) / 100);
        }}
      />
      <span className="voice-volume-value" aria-hidden="true">
        {value}%
      </span>
      {value === 0 && blocked.has(principal) ? (
        <button
          type="button"
          className="voice-volume-unmute"
          onClick={() => {
            onVolume(principal, 1);
          }}
        >
          Unmute {name} (blocked, muted for you)
        </button>
      ) : null}
    </div>
  );
}
