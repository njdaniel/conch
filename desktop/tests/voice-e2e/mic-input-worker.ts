import { closeSync, constants, openSync, writeSync } from 'node:fs';
import { parentPort, workerData } from 'node:worker_threads';

import type { FeedReport, FeedSample } from './mic-input.ts';
import { microphoneAnchor, microphoneChunkSamples, microphoneChunksDue, microphoneHz } from './mic-pacing.ts';

const port = parentPort;
if (port === null) throw new Error('The microphone feeder needs a worker thread');
const { path, measureTiming } = workerData as { path: string; measureTiming: boolean };
const fifo = openSync(path, constants.O_RDWR | constants.O_NONBLOCK);

// PipeWire reads the FIFO in real time. If it runs dry, PipeWire underruns
// and zero-fills about 170 ms when it resyncs (#3354). A setInterval that
// writes one chunk per tick falls behind at every late tick. Use elapsed time
// to hold a 50 ms lead. After a stall, microphoneAnchor skips chunks whose time
// passed and advances the tone's phase by the same amount. Late ticks never
// add to the lead. EAGAIN on a full FIFO is only a backstop.
const sampleRate = 48_000;
const chunkBytes = microphoneChunkSamples * 2;
const tone = Buffer.alloc(sampleRate * 2);
for (let i = 0; i < sampleRate; i++) {
  tone.writeInt16LE(Math.round(22_000 * Math.sin(2 * Math.PI * microphoneHz * i / sampleRate)), i * 2);
}
const quiet = Buffer.alloc(chunkBytes);
const startedAt = process.hrtime.bigint();
let chunks = 0;
let sample = 0;
let playing = false;
let fedBytes = 0;
// When each chunk of the last second was taken, oldest first.
let recent: number[] = [];
let timing: FeedSample[] = [];

const feed = () => {
  const at = Date.now();
  const elapsedMs = Number(process.hrtime.bigint() - startedAt) / 1e6;
  if (recent.length > 200) recent = recent.filter((at) => at > elapsedMs - 1_000);
  const previousChunks = chunks;
  ({ chunks, sample } = microphoneAnchor(elapsedMs, chunks, sample));
  const skippedChunks = chunks - previousChunks;
  for (let due = microphoneChunksDue(elapsedMs, chunks); due > 0; due--) {
    const pcm = playing ? tone.subarray(sample * 2, sample * 2 + chunkBytes) : quiet;
    try {
      fedBytes += writeSync(fifo, pcm);
      recent.push(elapsedMs);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== 'EAGAIN') throw error;
      break; // The pipe is full: it is ahead enough. Retry on the next tick.
    }
    chunks++;
    sample = (sample + microphoneChunkSamples) % sampleRate;
  }
  if (measureTiming) timing.push({ at, fedBytes, skippedChunks });
};

const report = () => {
  const since = Number(process.hrtime.bigint() - startedAt) / 1e6 - 1_000;
  const fedLastSecond = recent.filter((at) => at > since).length * chunkBytes;
  port.postMessage({ fedBytes, fedLastSecond, timing } satisfies FeedReport);
  timing = [];
};

feed();
report();
const feeder = setInterval(feed, 5);
const reporter = setInterval(report, 100);
port.on('message', (command: 'play' | 'stop') => {
  if (command === 'play') {
    playing = true;
  } else {
    clearInterval(feeder);
    clearInterval(reporter);
    closeSync(fifo);
    port.close();
  }
});
