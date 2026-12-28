// A recording of the test microphone made beside the helper's, to tell a silent
// source from a helper that alone gets nothing (#3419). Free of any browser or
// Playwright type, so that a unit test can run it on a stand-in for parec.
import { spawn } from 'node:child_process';
import { setTimeout as delay } from 'node:timers/promises';

export interface WitnessSample {
  readonly at: number;
  readonly frames: number;
  readonly level: number;
}

// Follow the synthetic source with a passive stream at the helper's requested
// latency. Unbuffer stdout so arrival times are measured at graph cadence.
export function startMicrophoneWitness(): {
  readonly samples: (from: number, to: number) => WitnessSample[];
  readonly stop: () => Promise<void>;
} {
  const recorder = spawn('stdbuf', ['-o0', 'pw-record', '--target=conch_mic', '--raw',
    '--rate=48000', '--channels=1', '--format=s16', '--latency=480', '--properties=node.passive=true', '-'],
  { stdio: ['ignore', 'pipe', 'ignore'] });
  const closed = new Promise<void>((resolve) => {
    recorder.once('close', () => { resolve(); });
  });
  // A missing recorder leaves the trace without corroborating data.
  recorder.once('error', () => undefined);
  const samples: WitnessSample[] = [];
  let tail: Buffer = Buffer.alloc(0);
  recorder.stdout.on('data', (chunk: Buffer) => {
    const at = Date.now();
    const pcm = tail.length === 0 ? chunk : Buffer.concat([tail, chunk]);
    const frames = Math.floor(pcm.length / 2);
    tail = pcm.subarray(frames * 2);
    if (frames === 0) return;
    let energy = 0;
    for (let i = 0; i < frames; i++) energy += (pcm.readInt16LE(i * 2) / 32768) ** 2;
    samples.push({ at, frames, level: Math.sqrt(energy / frames) });
    if (samples.length > 2_000) samples.splice(0, 500);
  });
  return {
    samples: (from, to) => samples.filter(({ at }) => at >= from && at <= to),
    stop: async () => {
      recorder.kill('SIGKILL');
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
