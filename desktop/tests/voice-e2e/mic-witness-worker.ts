import { spawn } from 'node:child_process';
import { parentPort } from 'node:worker_threads';

import type { WitnessReport, WitnessSample } from './mic-recording.ts';

const port = parentPort;
if (port === null) throw new Error('The microphone witness needs a worker thread');

// Follow the synthetic source with a passive stream at the helper's requested
// latency. Unbuffer stdout so arrival times are measured at graph cadence.
const recorder = spawn('stdbuf', ['-o0', 'pw-record', '--target=conch_mic', '--raw',
  '--rate=48000', '--channels=1', '--format=s16', '--latency=480', '--properties=node.passive=true', '-'],
{ stdio: ['ignore', 'pipe', 'ignore'] });
let samples: WitnessSample[] = [];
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
});

// Show whether the recorder's reader ran even if PipeWire gave it no PCM.
let ticks: WitnessReport['ticks'] = [];
const heartbeat = setInterval(() => { ticks.push({ at: Date.now() }); }, 10);
const reports = setInterval(() => {
  port.postMessage({ samples, ticks } satisfies WitnessReport);
  samples = [];
  ticks = [];
}, 100);

recorder.once('close', (code, signal) => {
  clearInterval(heartbeat);
  clearInterval(reports);
  port.close();
  if (signal !== 'SIGKILL') throw new Error(`pw-record exited with ${String(code ?? signal)}`);
});
port.once('message', () => { recorder.kill('SIGKILL'); });
