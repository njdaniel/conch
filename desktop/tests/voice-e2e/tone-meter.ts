// The listener's tone meter (listener.ts), which runs on the audio thread of
// its page as an AudioWorklet (#3396). An analyser read from a page timer lost
// samples whenever the page's main thread stalled, although the audio went on.

// One reading of the 440 Hz tone.
export interface ToneBlock {
  // The audio clock: the frame that ends the reading's window. Consecutive
  // readings are exactly one hop apart, so a missing one is missing audio.
  readonly frame: number;
  // The wall clock (Date.now, as the virtual keyboard's key times) when the
  // audio thread had that frame. It can be late, never early: a frame cannot be
  // stamped before it is rendered.
  readonly at: number;
  readonly amplitude: number;
}

export interface ToneMeterOptions {
  readonly hz: number;
  readonly windowFrames: number;
  readonly hopFrames: number;
}

export const toneMeterName = 'voice-e2e-tone-meter';

// The parts of AudioWorkletGlobalScope used here; TypeScript's DOM types have none.
interface WorkletScope {
  readonly currentFrame: number;
  readonly sampleRate: number;
  readonly AudioWorkletProcessor: new () => { readonly port: MessagePort };
  readonly registerProcessor: (name: string, processor: unknown) => void;
}

// The worklet's module as text.
export function toneMeterModule(options: ToneMeterOptions): string {
  return `(${toneMeter.toString()})(${JSON.stringify(toneMeterName)}, ${JSON.stringify(options)});`;
}

// Runs in the worklet, from its own source text: it can use nothing outside itself.
function toneMeter(name: string, { hz, windowFrames, hopFrames }: ToneMeterOptions): void {
  const scope = globalThis as unknown as WorkletScope;
  const quantum = 128;
  const recent = new Float32Array(windowFrames);
  // The tone's amplitude at hz in the latest window (1024 frames are 21 ms), Hann windowed.
  const sine = new Float64Array(windowFrames);
  const cosine = new Float64Array(windowFrames);
  let weights = 0;
  for (let i = 0; i < windowFrames; i++) {
    const weight = 0.5 - 0.5 * Math.cos(2 * Math.PI * i / windowFrames);
    const phase = 2 * Math.PI * i * hz / scope.sampleRate;
    sine[i] = weight * Math.sin(phase);
    cosine[i] = weight * Math.cos(phase);
    weights += weight;
  }
  const amplitude = (end: number): number => {
    let sin = 0;
    let cos = 0;
    for (let i = 0; i < windowFrames; i++) {
      // The window is a ring: the frame after its end is its oldest.
      const sample = recent[(end + i) % windowFrames] ?? 0;
      sin += sample * (sine[i] ?? 0);
      cos += sample * (cosine[i] ?? 0);
    }
    return 2 * Math.hypot(sin, cos) / weights;
  };
  scope.registerProcessor(name, class extends scope.AudioWorkletProcessor {
    process(inputs: readonly (readonly Float32Array[])[]): boolean {
      const at = Date.now();
      // No channel means that nothing is connected or playing, which is silence.
      const pcm = inputs[0]?.[0];
      for (let i = 0; i < quantum; i++) {
        const frame = scope.currentFrame + i;
        recent[frame % windowFrames] = pcm?.[i] ?? 0;
        const end = frame + 1;
        if (end % hopFrames === 0) this.port.postMessage({ frame: end, at, amplitude: amplitude(end) } satisfies ToneBlock);
      }
      return true;
    }
  });
}
