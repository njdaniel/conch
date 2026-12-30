// A recording of the test microphone made beside the helper's, to tell a silent
// source from a helper that alone gets nothing (#3419). Free of any browser or
// Playwright type, so that a unit test can run it on a stand-in for parec.
import { spawn } from 'node:child_process';
import { setTimeout as delay } from 'node:timers/promises';
import { Worker } from 'node:worker_threads';

import { microphoneToneThreshold } from './mic-pacing.ts';

export interface WitnessSample {
  readonly at: number;
  readonly frames: number;
  readonly level: number;
}

export interface WitnessReport {
  readonly samples: WitnessSample[];
  readonly ticks: { readonly at: number }[];
}

export function startMicrophoneWitness(): {
  readonly waitForTone: () => Promise<void>;
  readonly samples: (from: number, to: number) => WitnessSample[];
  readonly ticks: (from: number, to: number) => WitnessReport['ticks'];
  readonly stop: () => Promise<void>;
} {
  const worker = new Worker(new URL('./mic-witness-worker.ts', import.meta.url));
  const samples: WitnessSample[] = [];
  const ticks: WitnessReport['ticks'] = [];
  let hear: (outcome: string | null) => void = () => undefined;
  const heard = new Promise<string | null>((resolve) => { hear = resolve; });
  const closed = new Promise<void>((resolve) => {
    worker.once('exit', (code) => {
      hear(`the recorder stopped (worker exit ${String(code)})`);
      resolve();
    });
  });
  worker.on('error', (error: Error) => { hear(error.message); });
  worker.on('message', ({ samples: batch, ticks: heartbeat }: WitnessReport) => {
    if (batch.some(({ level }) => level >= microphoneToneThreshold)) hear(null);
    samples.push(...batch);
    if (samples.length > 2_000) samples.splice(0, 500);
    ticks.push(...heartbeat);
    if (ticks.length > 2_000) ticks.splice(0, 500);
  });
  return {
    waitForTone: async () => {
      const deadline = new AbortController();
      try {
        const outcome = await Promise.race([
          heard,
          delay(5_000, 'no tone within 5 seconds', { signal: deadline.signal }),
        ]);
        if (outcome !== null) throw new Error(`The PipeWire witness did not hear the 440 Hz test microphone before the first press: ${outcome}.`);
      } finally {
        deadline.abort();
      }
    },
    samples: (from, to) => samples.filter(({ at }) => at >= from && at <= to),
    ticks: (from, to) => ticks.filter(({ at }) => at >= from && at <= to),
    stop: async () => {
      worker.postMessage('stop');
      await closed;
    },
  };
}

// What a recording came to. `connected` is whether its stream was made, or
// gave anything: before that, getting nothing says nothing about the source.
export interface MicrophoneRecording {
  readonly connected: boolean;
  readonly bytes: number;
}

// What parec -v says on standard error once the server has made its stream.
const connectedLine = 'Stream successfully created';

// Records conch_mic with a stream of its own for `listenMs` from the moment it
// is connected, or from its first byte, for which it waits `connectMs`. A
// recorder that cannot start, or ends by itself with nothing, did not connect.
export async function recordMicrophone({ connectMs = 5_000, listenMs = 2_000 }: { connectMs?: number; listenMs?: number } = {}): Promise<MicrophoneRecording> {
  const recorder = spawn('parec', ['--verbose', '--device=conch_mic', '--raw', '--format=s16le', '--rate=48000', '--channels=1', '--latency-msec=50'], { stdio: ['ignore', 'pipe', 'pipe'], env: { ...process.env, LC_ALL: 'C' } });
  let bytes = 0;
  let said = '';
  let markConnected: () => void = () => undefined;
  const connected = new Promise<true>((resolve) => { markConnected = () => { resolve(true); }; });
  recorder.stdout.on('data', (chunk: Buffer) => {
    bytes += chunk.length;
    markConnected();
  });
  recorder.stderr.on('data', (chunk: Buffer) => {
    // The line is among the first; the rest is a running time.
    if (said.length < 4_096) said += chunk.toString();
    if (said.includes(connectedLine)) markConnected();
  });
  const ended = new Promise<false>((resolve) => {
    recorder.once('error', () => { resolve(false); });
    recorder.once('exit', () => { resolve(false); });
  });
  const waited = new AbortController();
  const wait = (ms: number) => delay(ms, undefined, { signal: waited.signal }).catch(() => undefined);
  try {
    if (!await Promise.race([connected, ended, wait(connectMs).then(() => false)])) return { connected: false, bytes };
    const whole = await Promise.race([wait(listenMs).then(() => true), ended]);
    return { connected: whole || bytes > 0, bytes };
  } finally {
    waited.abort();
    // Not SIGTERM: one that never connected may not act on it.
    recorder.kill('SIGKILL');
  }
}
