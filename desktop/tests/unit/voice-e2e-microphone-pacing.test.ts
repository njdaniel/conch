import { describe, expect, it } from 'vitest';

import { microphoneAnchor, microphoneChunksDue } from '../voice-e2e/mic-pacing.ts';

// Replays the feed under a fake clock: tick times in ms. The reader drains the
// pipe in real time, and time it finds the pipe empty is lost (zero-filled),
// not owed. Returns the longest queue seen after a tick's writes and the
// shortest before them (ticks after a stall excluded: that dip is unavoidable).
function run(ticks: readonly number[]): { maxQueued: number; minBefore: number; phase: number } {
  let chunks = 0;
  let sample = 0;
  let queued = 0;
  let maxQueued = 0;
  let minBefore = Infinity;
  let previous = 0;
  for (const t of [0, ...ticks]) {
    queued = Math.max(0, queued - (t - previous));
    if (t > 0 && t - previous <= 20) minBefore = Math.min(minBefore, queued);
    ({ chunks, sample } = microphoneAnchor(t, chunks, sample));
    for (let due = microphoneChunksDue(t, chunks); due > 0; due--) {
      chunks++;
      queued += 10;
      sample = (sample + 480) % 48_000;
    }
    maxQueued = Math.max(maxQueued, queued);
    previous = t;
  }
  return { maxQueued, minBefore, phase: sample };
}

const every = (step: number, count: number) => Array.from({ length: count }, (_, i) => (i + 1) * step);
const jitter = (count: number) => {
  let t = 0;
  return Array.from({ length: count }, (_, i) => (t += 5 + (i % 7)));
};
const stall = (count: number) => {
  let t = 0;
  return Array.from({ length: count }, (_, i) => (t += (i + 1) % 20 === 0 ? 300 : 5));
};

describe('microphone feed pacing', () => {
  it.each([
    ['steady 10 ms ticks', every(10, 500)],
    ['jittery 5-11 ms ticks', jitter(500)],
    ['a 300 ms stall every 20 ticks', stall(500)],
  ])('keeps the pipe ahead without growing: %s', (_name, ticks) => {
    const { maxQueued, minBefore } = run(ticks);
    expect(minBefore).toBeGreaterThanOrEqual(30);
    expect(maxQueued).toBeLessThanOrEqual(60);
  });

  it('keeps the tone phase on the wall clock after a stall', () => {
    const { phase } = run([10, 20, 320, 330]);
    expect(phase).toBe((Math.floor((330 * 48 + 2_400) / 480) * 480) % 48_000);
  });

  it.each([
    [0, 0, 0, 0],
    [100, 12, 0, 12],
    [300, 5, 4_800, 30],
  ])('re-anchors at %i ms from chunk %i', (ms, chunks, sample, expected) => {
    expect(microphoneAnchor(ms, chunks, sample).chunks).toBe(expected);
  });
});
