import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { microphoneAnchor, microphoneChunksDue, microphoneVerdict } from '../voice-e2e/mic-pacing.ts';
import { recordMicrophone } from '../voice-e2e/mic-recording.ts';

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

// #3419: the failure of a voice-e2e test names the side that was silent, and
// only on what was seen.
describe('the verdict on a missing microphone', () => {
  const fed = { fedBytes: 1_920_000, fedLastSecond: 96_000 };
  const written = 'and the feed has written 1920000 bytes, 96000 in the last second.';
  it.each([
    ['the source', { connected: true, bytes: 0 }, 'The virtual microphone was silent for another recording too: it connected and got nothing; '],
    ['not the source', { connected: true, bytes: 180_000 }, 'The virtual microphone was not silent: another recording of it got 180000 bytes; '],
    ['nothing', { connected: false, bytes: 0 }, 'A recording of the virtual microphone made to compare did not connect and got nothing, which proves nothing about the source; '],
  ])('blames %s', (_name, recording, words) => {
    expect(microphoneVerdict({ ...fed, recording, helperCapture: 'unavailable' })).toBe(`${words}the helper's capture was "unavailable", ${written}`);
    expect(microphoneVerdict({ ...fed, recording, helperCapture: undefined })).toBe(`${words}the helper's capture was not read, ${written}`);
  });
});

// A stand-in for parec, first on PATH: no PipeWire is needed.
describe.skipIf(process.platform === 'win32')('the recording made to compare', () => {
  let dir = '';
  beforeEach(() => { dir = mkdtempSync(join(tmpdir(), 'conch-parec-')); });
  afterEach(() => {
    vi.unstubAllEnvs();
    rmSync(dir, { recursive: true, force: true });
  });
  const parec = (script: string) => {
    writeFileSync(join(dir, 'parec'), `#!/bin/sh\n${script}\n`, { mode: 0o700 });
    vi.stubEnv('PATH', `${dir}:${process.env['PATH'] ?? ''}`);
  };
  const created = 'echo "Stream successfully created." >&2';

  it('listens from the first byte, so a recorder slow to connect is not a silent source', async () => {
    // Slower to its first byte than the whole time it is listened to.
    parec('sleep 0.6; head -c 9600 /dev/zero; exec sleep 5');
    expect(await recordMicrophone({ connectMs: 4_000, listenMs: 300 })).toEqual({ connected: true, bytes: 9_600 });
  });

  it('listens from when the stream is made', async () => {
    parec(`sleep 0.6; ${created}; sleep 0.1; head -c 9600 /dev/zero; exec sleep 5`);
    expect(await recordMicrophone({ connectMs: 4_000, listenMs: 1_000 })).toEqual({ connected: true, bytes: 9_600 });
  });

  it.each([
    ['connected and got nothing', `${created}; exec sleep 5`, true],
    ['never connected', 'echo "Opening a recording stream" >&2; exec sleep 5', false],
    ['connected and ended by itself with nothing', `${created}; exit 1`, false],
    ['did not start', 'exit 1', false],
  ])('one that %s', async (_name, script, connected) => {
    parec(script);
    expect(await recordMicrophone({ connectMs: 700, listenMs: 300 })).toEqual({ connected, bytes: 0 });
  });
});
