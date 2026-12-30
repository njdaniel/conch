// How loud the desktop's voice helper plays each other person (issue #3576).
// The settings, their rule and their saving are the browser's own, unchanged
// (../volumes.ts); this hands what they come to to the helper, which plays the
// voices here, in place of the browser's voice client.
//
// Input: the native voice store, whose settings they are and where they are
// kept. Output: every volume that plays, for the page to show, and all of them
// given to main (NativeVoice.setVolumes), which holds them for the helper that
// runs and for every one it starts.
//
// Nobody muted is heard for a moment: a join waits for ready(), which gives
// main every volume once the saved ones are read, or after the browser's own
// two seconds; main writes them to the helper before it is let play anybody.
// Until they are read nothing is given either, so a page opened again during
// voice does not put everyone back to full volume while it asks the server.
import { useLayoutEffect, useMemo, useState, useSyncExternalStore } from 'react';
import { useBlocksContext } from '../../blocks';
import type { NativeVoice } from '../../platform/types';
import { MAX_VOICE_VOLUME_PERCENT } from '../../schema/generated';
import type { Clock } from '../../state/feed';
import { personVolumes, type PersonVolumes, type SetMuted, type SetVolume, type VolumesKept } from '../volumes';

// The least time between two handings over while a slider moves; main takes
// this many a minute and twice as many.
export const handSpacing = 100;
// How long before volumes main did not take are given again.
export const handRetry = 1_000;

type Give = NonNullable<NativeVoice['setVolumes']>;

const none: ReadonlyMap<number, number> = new Map();

const clock: Clock = {
  setTimeout: (run, ms) => window.setTimeout(run, ms),
  clearTimeout: (handle) => { window.clearTimeout(handle as number); },
};

// HelperVolumes holds what plays and gives main the latest of it, one call at
// a time and in order.
export class HelperVolumes {
  private wanted: ReadonlyMap<number, number> = none;
  private given: ReadonlyMap<number, number> | null = null;
  private open = false;
  private giving: Promise<void> | null = null;
  private timer: unknown = null;
  private readonly listeners = new Set<() => void>();

  constructor(private readonly give: Give | undefined, private readonly time: Clock = clock) {}

  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => { this.listeners.delete(listener); };
  };

  readonly snapshot = (): ReadonlyMap<number, number> => this.wanted;

  // apply is VolumesEnv.apply: everyone who plays at other than full volume.
  readonly apply = (volumes: ReadonlyMap<number, number>): void => {
    this.wanted = volumes;
    for (const listener of [...this.listeners]) listener();
    if (this.open && this.giving === null && this.timer === null) void this.hand();
  };

  // hold gives main nothing until flush: another person's settings are being
  // read.
  hold(): void {
    this.open = false;
    this.given = null;
    if (this.timer !== null) this.time.clearTimeout(this.timer);
    this.timer = null;
  }

  // flush gives main what plays now and resolves once it has it, or could not
  // be given it; from then on every change follows by itself.
  async flush(): Promise<void> {
    this.open = true;
    if (this.giving !== null) await this.giving;
    await this.hand();
  }

  private hand(): Promise<void> {
    if (this.timer !== null) this.time.clearTimeout(this.timer);
    this.timer = null;
    const volumes = this.wanted;
    if (this.give === undefined || !this.open || volumes === this.given) return Promise.resolve();
    const giving = this.give([...volumes].map(([principal, volume]) => ({ principal, percent: Math.round(volume * MAX_VOICE_VOLUME_PERCENT) })))
      .then((taken) => {
        this.giving = null;
        if (!this.open) return;
        this.given = taken ? volumes : null;
        this.timer = this.time.setTimeout(() => { this.timer = null; void this.hand(); }, taken ? handSpacing : handRetry);
      });
    this.giving = giving;
    return giving;
  }
}

export interface NativeVolumes {
  // Everyone who plays at other than full volume, 0 to 1, by principal.
  readonly volumes: ReadonlyMap<number, number>;
  // What the page says while they are not saved or could not be read.
  readonly note: string | null;
  readonly setVolume: SetVolume;
  readonly setMuted: SetMuted;
  // Resolves when a join may start the helper: main has every volume. It never
  // rejects, and never keeps a join longer than the browser's wait. Null where
  // main can't hold volumes, and there is nothing to wait for.
  readonly ready: (() => Promise<void>) | null;
}

// useHelperVolumes is the signed-in person's volumes for the helper of source.
// signedIn is null while nobody is, or voice is not theirs to use.
// Nor is anything read or waited for where main can't hold them.
export function useHelperVolumes(source: NativeVoice, signedIn: number | null, kept: VolumesKept): NativeVolumes {
  const holds = source.setVolumes !== undefined;
  const account = holds ? signedIn : null;
  const [{ helper, volumes }] = useState((): { readonly helper: HelperVolumes; readonly volumes: PersonVolumes } => {
    const helper = new HelperVolumes(source.setVolumes === undefined ? undefined : (all) => source.setVolumes?.(all) ?? Promise.resolve(false));
    return { helper, volumes: personVolumes(helper.apply) };
  });
  const { blocked, loaded: blocksLoaded } = useBlocksContext();
  // As the browser's (useVoice): read once the person is known, and dropped
  // when they sign out or someone else signs in.
  useLayoutEffect(() => {
    helper.hold();
    volumes.use(account, kept);
    let mine = true;
    if (account !== null) void volumes.ready().then(() => { if (mine) void helper.flush(); });
    return () => {
      mine = false;
      helper.hold();
      volumes.use(null, 'guest');
    };
  }, [helper, volumes, account, kept]);
  useLayoutEffect(() => {
    volumes.setBlocked(blocked, blocksLoaded);
  }, [volumes, account, kept, blocked, blocksLoaded]);
  const playing = useSyncExternalStore(helper.subscribe, helper.snapshot);
  const note = useSyncExternalStore(volumes.subscribe, volumes.note);
  return useMemo(() => ({
    volumes: playing,
    note,
    setVolume: volumes.setVolume,
    setMuted: volumes.setMuted,
    ready: !holds ? null : async () => {
      await volumes.ready();
      await helper.flush();
    },
  }), [playing, note, volumes, helper, holds]);
}
