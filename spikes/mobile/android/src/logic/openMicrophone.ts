// What the open microphone needs between two stretches of speech, and the
// watch on it (issue #3653), without the SDK.
//
// The level is read from the device's own recording. It must go on while the
// gate is shut, or the next speech would open nothing (logic/microphone.ts). It
// is wanted only while speech could open the gate (want), so that Android's
// indicator goes out with everything that holds the gate shut. If no samples
// come though they are wanted, the person is told: nothing else would show that
// nobody hears them.
import type { Clock } from './clock';

// How long no sample may come before the person is told. The recording and the
// level probe need a moment to start.
export const sampleWait = 3000;

export const noSamplesLine = "The open microphone isn't working: nothing comes from the microphone. Use push to talk, or leave and join again.";

export interface OpenMicrophoneOptions {
  readonly clock: Clock;
  // The level is wanted from now on, or not any more.
  readonly listen: (on: boolean) => void;
  // No samples come though they should, or they do again.
  readonly onDead: (dead: boolean) => void;
}

export class OpenMicrophone {
  private readonly o: OpenMicrophoneOptions;
  private wanted = false;
  private heard = false;
  private dead = false;
  private timer: unknown = null;

  constructor(options: OpenMicrophoneOptions) {
    this.o = options;
  }

  // want says whether speech could open the gate now.
  want(wanted: boolean): void {
    if (wanted === this.wanted) return;
    this.wanted = wanted;
    this.o.listen(wanted);
    if (wanted) {
      this.watch();
      return;
    }
    this.o.clock.clearTimeout(this.timer);
    this.tell(false);
  }

  // sample is any sample of the level, silence included.
  sample(): void {
    this.heard = true;
    this.tell(false);
  }

  private watch(): void {
    this.heard = false;
    this.timer = this.o.clock.setTimeout(() => {
      if (!this.heard) this.tell(true);
      this.watch();
    }, sampleWait);
  }

  private tell(dead: boolean): void {
    if (dead === this.dead) return;
    this.dead = dead;
    this.o.onDead(dead);
  }
}
