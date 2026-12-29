import { setTimeout as delay } from 'node:timers/promises';
import { Worker } from 'node:worker_threads';

import { needed } from './harness.ts';

export interface FeedSample {
  readonly at: number;
  readonly fedBytes: number;
  readonly skippedChunks: number;
}

interface FeedCounts {
  readonly fedBytes: number;
  readonly fedLastSecond: number;
}

export interface FeedReport extends FeedCounts {
  readonly timing: FeedSample[];
}

export interface MicrophoneInput {
  // Wait for the first FIFO writes before joining voice.
  readonly ready: Promise<void>;
  readonly playTone: () => Promise<void>;
  // What the FIFO has taken so far, and in the last second (#3419).
  readonly fed: () => FeedCounts;
  readonly feedTiming: (from: number, to: number) => FeedSample[];
  readonly stop: () => void;
}

export function startMicrophoneInput(measureTiming = false): MicrophoneInput {
  const worker = new Worker(new URL('./mic-input-worker.ts', import.meta.url), {
    workerData: { path: needed('CONCH_CI_MIC_FIFO'), measureTiming },
  });
  let counts: FeedCounts = { fedBytes: 0, fedLastSecond: 0 };
  const timing: FeedSample[] = [];
  let failure: Error | undefined;
  const check = () => { if (failure !== undefined) throw failure; };
  const ready = new Promise<void>((resolve, reject) => {
    worker.once('message', () => { resolve(); });
    worker.on('error', (cause) => {
      failure = new Error('The test microphone FIFO feeder failed', { cause });
      reject(failure);
    });
  });
  // The worker timestamps each tick. A late delivery does not move the samples.
  worker.on('message', ({ timing: batch, ...next }: FeedReport) => {
    counts = next;
    timing.push(...batch);
    if (timing.length > 6_000) timing.splice(0, 1_000);
  });
  return {
    ready,
    playTone: async () => {
      await ready;
      // After entering open mic the native gate needs to hear quiet for its
      // 800 ms hang before a fresh onset can open it. Keep feeding silent PCM.
      await delay(1_200);
      check();
      worker.postMessage('play');
    },
    fed: () => { check(); return counts; },
    feedTiming: (from, to) => {
      check();
      return timing.filter(({ at }) => at >= from && at <= to);
    },
    stop: () => { worker.postMessage('stop'); },
  };
}
