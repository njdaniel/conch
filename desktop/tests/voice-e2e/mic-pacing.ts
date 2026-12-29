// Pacing of the test microphone's FIFO feed (#3354), and what its failure says (#3419). Pure and free of any
// browser or Playwright type, so that a unit test can replay it on a fake clock.

// How far ahead of real time the feed keeps the pipe, in samples (50 ms).
const microphoneLeadSamples = 2_400;
export const microphoneChunkSamples = 480;
export const microphoneHz = 440;
export const microphoneToneThreshold = 0.05;
const sampleRate = 48_000;

// Where the feed stands after a possible stall. Chunks whose time has already
// passed are skipped, not written: the reader has zero-filled that time, so
// writing it late would only leave stale audio queued ahead of the lead. The
// tone's phase advances by the skipped samples (a second holds a whole number
// of cycles of the 440 Hz tone, so wrapping at 48 000 is exact).
export function microphoneAnchor(elapsedMs: number, chunks: number, sample: number): { readonly chunks: number; readonly sample: number } {
  const now = Math.floor(elapsedMs * sampleRate / 1000 / microphoneChunkSamples);
  if (chunks >= now) return { chunks, sample };
  return { chunks: now, sample: (sample + (now - chunks) * microphoneChunkSamples) % sampleRate };
}

// The whole 10 ms chunks to write now, after microphoneAnchor: those that
// bring the pipe to real time plus a fixed lead. Pure, for a fake clock.
export function microphoneChunksDue(elapsedMs: number, chunksWritten: number): number {
  const target = Math.floor((elapsedMs * sampleRate / 1000 + microphoneLeadSamples) / microphoneChunkSamples);
  return Math.max(0, target - chunksWritten);
}

// What was seen of the virtual microphone when the helper did not have it.
export interface MicrophoneSource {
  // Bytes the FIFO took from the feed, and in the last second: 96000 when the
  // source reads in real time, next to none when it reads nothing and the FIFO
  // is full.
  readonly fedBytes: number;
  readonly fedLastSecond: number;
  // What a recording of conch_mic made then came to (mic-recording.ts).
  readonly recording: { readonly connected: boolean; readonly bytes: number };
  // The helper's own word on its capture when the wait ended, if it was read.
  readonly helperCapture: string | undefined;
}

// Whose fault a missing microphone is, as far as was seen, for the failure:
// the source's if it gives another recording nothing either, the helper's side
// if it does give it something (#3419). A recording that never connected says
// nothing about the source. The helper's tries are in desktop-output.log.
export function microphoneVerdict({ fedBytes, fedLastSecond, recording, helperCapture }: MicrophoneSource): string {
  const seen = `the helper's capture was ${helperCapture === undefined ? 'not read' : `"${helperCapture}"`}, and the feed has written ${String(fedBytes)} bytes, ${String(fedLastSecond)} in the last second`;
  if (!recording.connected) return `A recording of the virtual microphone made to compare did not connect and got nothing, which proves nothing about the source; ${seen}.`;
  if (recording.bytes === 0) return `The virtual microphone was silent for another recording too: it connected and got nothing; ${seen}.`;
  return `The virtual microphone was not silent: another recording of it got ${String(recording.bytes)} bytes; ${seen}.`;
}
