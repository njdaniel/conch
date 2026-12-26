// Pacing of the test microphone's FIFO feed (#3354). Pure and free of any
// browser or Playwright type, so that a unit test can replay it on a fake clock.

// How far ahead of real time the feed keeps the pipe, in samples (50 ms).
const microphoneLeadSamples = 2_400;
export const microphoneChunkSamples = 480;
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
