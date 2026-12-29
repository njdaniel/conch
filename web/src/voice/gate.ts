// The transmit gate: the one place that decides whether the microphone track
// is sending. Microphone audio leaves the page only while the gate is open.
// It opens on a press (push-to-talk) or on speech (open microphone) and shuts
// on a release after a short tail; at once on loss of focus, or when blocked
// (muted, deafened, not connected); or when a single press has lasted too
// long.
//
// It owns no timer of its own: the host gives it the clock, so the tests drive
// it by hand.
import type { Clock } from '../state/feed';

export type GateMode = 'ptt' | 'open';

export interface GateOptions {
  // How long the gate stays open after a release, so the last syllable is not
  // cut (conch-voice.md section 3): the release delay, which the person can
  // change (setTail).
  readonly tail?: number;
  // How long the open microphone stays open after the level falls below the
  // threshold.
  readonly hang?: number;
  // The longest a single press may last; it catches a key that is stuck.
  readonly max?: number;
}

// The browser's release delay is longer than conch-voice's 100 ms (issue
// #965). conch-voice's gate drops frames at the microphone, so its tail is
// what a listener hears; the browser's is a mute of the track, which silences
// what the browser has captured and not yet sent as well. Measured against
// LiveKit (web/e2e/32-voice-onset.spec.ts), a 100 ms tail was heard as 36 to
// 51 ms after the key came up. 200 ms is heard as about 150.
export const defaultTail = 200;
// The longest release delay, as conch-voice's release_tail_ms.
export const maxTail = 2000;

// The release-delay slider moves by releaseStep ms (F22), and PageUp and
// PageDown by releasePage.
export const releaseStep = 50;
export const releasePage = 250;
export const defaultHang = 400;
export const defaultMax = 120_000;

export class TransmitGate {
  private readonly clock: Clock;
  private readonly onChange: (open: boolean) => void;
  private tail: number;
  private readonly hang: number;
  private readonly max: number;
  private isOpen = false;
  private mode: GateMode = 'ptt';
  private blocked = true;
  private threshold = 0.1;
  // Whether the open microphone waits for a pause before it may open
  // (awaitPause), and the timer of the quiet heard so far.
  private pausing = false;
  private pauseTimer: unknown = null;
  private tailTimer: unknown = null;
  private hangTimer: unknown = null;
  private maxTimer: unknown = null;

  constructor(clock: Clock, onChange: (open: boolean) => void, options: GateOptions = {}) {
    this.clock = clock;
    this.onChange = onChange;
    this.tail = clampTail(options.tail ?? defaultTail);
    this.hang = options.hang ?? defaultHang;
    this.max = options.max ?? defaultMax;
  }

  get open(): boolean {
    return this.isOpen;
  }

  // A new gate is blocked until the host says the connection is ready.
  setBlocked(blocked: boolean): void {
    this.blocked = blocked;
    if (blocked) this.shut();
  }

  // Changing the mode shuts the gate: a press or speech is judged afresh.
  setMode(mode: GateMode): void {
    if (mode === this.mode) return;
    this.mode = mode;
    this.shut();
  }

  setThreshold(level: number): void {
    this.threshold = level;
  }

  get releaseDelay(): number {
    return this.tail;
  }

  // setTail sets the release delay, from 0 to maxTail ms. A release already
  // in its tail keeps the delay it started with.
  setTail(ms: number): void {
    this.tail = clampTail(ms);
  }

  press(): void {
    if (this.mode !== 'ptt' || this.blocked) return;
    this.clear('tail');
    this.clear('max');
    this.maxTimer = this.clock.setTimeout(() => {
      this.maxTimer = null;
      this.shut();
    }, this.max);
    this.openNow();
  }

  release(): void {
    if (this.mode !== 'ptt' || !this.isOpen || this.tailTimer !== null) return;
    this.clear('max');
    this.tailTimer = this.clock.setTimeout(() => {
      this.tailTimer = null;
      this.shut();
    }, this.tail);
  }

  // lost is losing focus or visibility: in push to talk the gate shuts at
  // once, with no tail, and a held key needs a new press. The open
  // microphone does not depend on focus.
  lost(): void {
    if (this.mode === 'ptt') this.shut();
  }

  // awaitPause keeps the open microphone shut until the level has been below
  // the threshold for as long as ends a transmission (hang): speech already
  // under way opens nothing, and new speech after a pause does. Push to talk
  // needs a new press after a block anyway.
  awaitPause(): void {
    this.pausing = true;
    this.clear('pause');
  }

  // level is the microphone level, 0 to 1, in the open-microphone mode.
  level(value: number): void {
    if (this.mode !== 'open' || this.blocked) return;
    if (this.pausing) {
      if (value >= this.threshold) this.clear('pause');
      else if (this.pauseTimer === null) {
        this.pauseTimer = this.clock.setTimeout(() => {
          this.pauseTimer = null;
          this.pausing = false;
        }, this.hang);
      }
      return;
    }
    if (value >= this.threshold) {
      this.clear('hang');
      this.openNow();
    } else if (this.isOpen && this.hangTimer === null) {
      this.hangTimer = this.clock.setTimeout(() => {
        this.hangTimer = null;
        this.shut();
      }, this.hang);
    }
  }

  // shut closes the gate at once, without a tail.
  shut(): void {
    this.clear('tail');
    this.clear('hang');
    this.clear('max');
    // Nothing is heard while shut away: a pause is counted afresh.
    this.clear('pause');
    if (!this.isOpen) return;
    this.isOpen = false;
    this.onChange(false);
  }

  private openNow(): void {
    if (this.isOpen) return;
    this.isOpen = true;
    this.onChange(true);
  }

  private clear(which: 'tail' | 'hang' | 'max' | 'pause'): void {
    const handle = which === 'tail' ? this.tailTimer : which === 'hang' ? this.hangTimer : which === 'max' ? this.maxTimer : this.pauseTimer;
    if (handle !== null) this.clock.clearTimeout(handle);
    if (which === 'tail') this.tailTimer = null;
    else if (which === 'hang') this.hangTimer = null;
    else if (which === 'max') this.maxTimer = null;
    else this.pauseTimer = null;
  }
}

// clampTail keeps a release delay between 0 and maxTail ms, in whole ms; a
// value that is not a number is the default.
export function clampTail(ms: number): number {
  if (!Number.isFinite(ms)) return defaultTail;
  return Math.round(Math.min(maxTail, Math.max(0, ms)));
}

// snapTail is clampTail, rounded to the nearest releaseStep: a stored value off
// the slider's grid loads on it.
export function snapTail(ms: number): number {
  return clampTail(Math.round(clampTail(ms) / releaseStep) * releaseStep);
}
