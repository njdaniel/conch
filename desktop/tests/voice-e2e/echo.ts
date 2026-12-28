import { execFile, spawn } from 'node:child_process';
import { closeSync, constants, openSync, writeSync } from 'node:fs';
import { writeFile } from 'node:fs/promises';
import { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';
import { expect, type Locator, type Page, type TestInfo } from '@playwright/test';

import { needed } from './harness.ts';
import { recordMicrophone } from './mic-recording.ts';
import { microphoneAnchor, microphoneChunkSamples, microphoneChunksDue, microphoneVerdict, type MicrophoneSource } from './mic-pacing.ts';

export const microphoneHz = 440;
export const patternHz = 997;
export const applicationHz = 880;
export const otherApplicationHz = 660;
const sampleRate = 48_000;
const windowSamples = 16_384;

interface Tones {
  readonly mic: number;
  readonly pattern: number;
  readonly application: number;
  readonly otherApplication: number;
}

// One window measured two ways. The tones themselves are one projection over the
// whole window, which every check that a tone is absent reads. `levels` asks how
// loud a tone that must be present was (toneLevels).
export interface ToneReading extends Tones {
  readonly levels: Tones;
}

// The watcher's counters for one inbound audio stream, for the failure
// artifact only (#2752): flat packetsReceived across a silent window means
// nothing arrived (the sharer's helper or LiveKit); rising packets with
// rising concealment means the watcher could not play what came.
interface InboundAudio {
  readonly packetsReceived: number;
  readonly packetsLost: number;
  readonly concealedSamples: number;
  readonly silentConcealedSamples: number;
  readonly totalSamplesReceived: number;
}

interface ToneWindow {
  readonly speakers: ToneReading;
  readonly share: ToneReading;
  // When the window was read, in ms of the watcher's performance clock, and
  // the watcher's inbound audio as last sampled at or before then (inboundAt,
  // same clock): the share's sound and the sharer's microphone. Sampled apart
  // from the windows (readShareTones). Diagnostics, asserted on nowhere.
  readonly at?: number;
  readonly inboundAt?: number;
  readonly inbound?: { readonly share?: InboundAudio; readonly mic?: InboundAudio };
}

// Project the decoded audio on sine and cosine at each known frequency.
// A Hann window suppresses energy from the much louder 997 Hz tone at 440 Hz
// and separates the two application tones from the returned call tone.
export function toneAmplitudes(pcm: Float32Array): ToneReading {
  return { ...projectTones(pcm), levels: toneLevels(pcm) };
}

function projectTones(pcm: Float32Array): Tones {
  const amplitude = (hz: number) => {
    let sin = 0;
    let cos = 0;
    let totalWeight = 0;
    for (let i = 0; i < pcm.length; i++) {
      const weight = 0.5 - 0.5 * Math.cos(2 * Math.PI * i / pcm.length);
      const phase = 2 * Math.PI * i * hz / sampleRate;
      const sample = (pcm[i] ?? 0) * weight;
      sin += sample * Math.sin(phase);
      cos += sample * Math.cos(phase);
      totalWeight += weight;
    }
    return totalWeight === 0 ? 0 : 2 * Math.hypot(sin, cos) / totalWeight;
  };
  return {
    mic: amplitude(microphoneHz),
    pattern: amplitude(patternHz),
    application: amplitude(applicationHz),
    otherApplication: amplitude(otherApplicationHz),
  };
}

// How loud each tone was, for checks that it was there. One projection over the
// whole window also asks that the tone keeps its phase for all of it: when a
// busy runner drops one 256-frame quantum near the middle, the halves of a
// 660 Hz tone cancel, and a tone at full level throughout read 0.013 instead of
// 0.24 (#3442). So project blocks of 85 ms and average their sizes, weighted as
// the whole window is. Silence counts as before: a tone missing for half of the
// window reads half, one missing throughout reads zero.
const levelBlock = 4_096;
export function toneLevels(pcm: Float32Array): Tones {
  const sum = { mic: 0, pattern: 0, application: 0, otherApplication: 0 };
  let total = 0;
  for (let start = 0; start + levelBlock <= pcm.length; start += levelBlock / 2) {
    const weight = 0.5 - 0.5 * Math.cos(2 * Math.PI * (start + levelBlock / 2) / pcm.length);
    const block = projectTones(pcm.subarray(start, start + levelBlock));
    sum.mic += weight * block.mic;
    sum.pattern += weight * block.pattern;
    sum.application += weight * block.application;
    sum.otherApplication += weight * block.otherApplication;
    total += weight;
  }
  if (total === 0) return sum;
  return { mic: sum.mic / total, pattern: sum.pattern / total, application: sum.application / total, otherApplication: sum.otherApplication / total };
}

// The middle one of several readings. A tone that slips in one window leaves it
// alone; a share that crackles or is off pitch in most windows does not.
export function median(values: readonly number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = sorted[Math.floor(sorted.length / 2)];
  if (middle === undefined) throw new Error('No readings to take the median of.');
  return middle;
}

const noTones: Tones = { mic: 0, pattern: 0, application: 0, otherApplication: 0 };

// The 997 Hz tone is included in both signals. Use its gain through the
// share path to estimate the fraction of the 440 Hz speaker tone that leaked.
export function returnedToneFraction({ speakers, share }: ToneWindow): number {
  return (share.mic / share.pattern) / (speakers.mic / speakers.pattern);
}

export const maxReturnedToneFraction = 0.25;

interface MicrophoneInput {
  readonly playTone: () => Promise<void>;
  // What the FIFO has taken so far, and in the last second (#3419).
  readonly fed: () => { readonly fedBytes: number; readonly fedLastSecond: number };
  readonly feedTiming: (from: number, to: number) => FeedSample[];
  readonly stop: () => void;
}

export interface FeedSample {
  readonly at: number;
  readonly fedBytes: number;
  readonly skippedChunks: number;
}

export function startMicrophoneInput(measureTiming = false): MicrophoneInput {
  const fifo = openSync(needed('CONCH_CI_MIC_FIFO'), constants.O_RDWR | constants.O_NONBLOCK);
  // PipeWire's pipe source reads the FIFO in real time. If the FIFO runs dry
  // it underruns and zero-fills about 170 ms when it resyncs (#3354), so the
  // feed must stay ahead of the reader even when the timer fires late. A
  // setInterval that writes one chunk per tick falls behind at every late
  // tick. Instead, write by elapsed wall time, keeping the pipe a fixed 50 ms
  // ahead. What bounds the lead is the re-anchor: after a stall, chunks whose
  // time has passed are skipped (microphoneAnchor), so the queue is never more
  // than the lead plus one tick, and stalls do not add up toward the FIFO's
  // size. EAGAIN on a full FIFO is only a backstop. Phase is preserved.
  const startedAt = process.hrtime.bigint();
  let chunks = 0;
  let sample = 0;
  let playing = false;
  let fedBytes = 0;
  // When each chunk of the last second was taken, oldest first.
  let recent: number[] = [];
  const timing: FeedSample[] = [];
  const pcm = Buffer.alloc(microphoneChunkSamples * 2);
  const elapsed = () => Number(process.hrtime.bigint() - startedAt) / 1e6;
  const feed = () => {
    const elapsedMs = elapsed();
    if (recent.length > 200) recent = recent.filter((at) => at > elapsedMs - 1_000);
    const previousChunks = chunks;
    ({ chunks, sample } = microphoneAnchor(elapsedMs, chunks, sample));
    const skippedChunks = chunks - previousChunks;
    for (let due = microphoneChunksDue(elapsedMs, chunks); due > 0; due--) {
      if (playing) {
        for (let i = 0; i < microphoneChunkSamples; i++) {
          pcm.writeInt16LE(Math.round(22_000 * Math.sin(2 * Math.PI * microphoneHz * (sample + i) / 48_000)), i * 2);
        }
      }
      try {
        fedBytes += writeSync(fifo, pcm);
        recent.push(elapsedMs);
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== 'EAGAIN') throw error;
        break; // The pipe is full: it is ahead enough. Retry on the next tick.
      }
      chunks++;
      sample = (sample + microphoneChunkSamples) % 48_000;
    }
    if (measureTiming) {
      timing.push({ at: Date.now(), fedBytes, skippedChunks });
      if (timing.length > 6_000) timing.splice(0, 1_000);
    }
  };
  feed();
  const timer = setInterval(feed, 5);
  return {
    playTone: async () => {
      // After entering open mic the native gate needs to hear quiet for its
      // 800 ms hang before a fresh onset can open it. Keep feeding silent PCM.
      await delay(1_200);
      playing = true;
    },
    fed: () => {
      const since = elapsed() - 1_000;
      return { fedBytes, fedLastSecond: recent.filter((at) => at > since).length * pcm.length };
    },
    feedTiming: (from, to) => timing.filter(({ at }) => at >= from && at <= to),
    stop: () => {
      clearInterval(timer);
      closeSync(fifo);
    },
  };
}

// The packaged helper's microphone was away for good in several CI runs
// (#3193, #3197, #3352, #3419), with the FIFO fed from before the join and
// nothing in pipewire-pulse.log to say why. The helper's capture is the
// PipeWire stream dmn.capture: keep the helper's view and the graph (its
// state, its format, its links to conch_mic), then see whether conch_mic
// gives anyone else anything. The graph is read first, since the recording
// changes it. PipeWire's graph holds no token and no room name.
async function saveMicrophoneEvidence(desktop: Page, info: TestInfo, microphone: MicrophoneInput): Promise<string> {
  const fed = microphone.fed();
  const view = await desktop.evaluate(async () => {
    const w = window as Window & { conchDesktop?: { voiceState?: () => Promise<{ readonly helper?: Record<string, unknown> }> } };
    const now = await w.conchDesktop?.voiceState?.().catch(() => undefined);
    const h = now?.helper;
    return h === undefined ? undefined : { phase: h.phase, capture: h.capture, blocked: h.blocked, talkMode: h.talkMode, muted: h.muted };
  }).catch(() => undefined);
  const save = async (file: string, command: string, args: string[]) => {
    const out = await promisify(execFile)(command, args, { timeout: 3_000, maxBuffer: 16 * 1024 * 1024 })
      .then(({ stdout }) => stdout, (error: unknown) => `${command} failed: ${String(error)}`);
    await writeFile(info.outputPath(file), out);
  };
  await save('pipewire-graph.json', 'pw-dump', []);
  await Promise.all([
    save('pulse-sources.txt', 'pactl', ['list', 'sources']),
    save('pulse-source-outputs.txt', 'pactl', ['list', 'source-outputs']),
  ]);
  // At the worst 3 s and 3 s above, then 5 s to connect and 2 s to listen:
  // within the 15 s its caller allows.
  const source: MicrophoneSource = { ...fed, recording: await recordMicrophone(), helperCapture: typeof view?.capture === 'string' ? view.capture : undefined };
  await writeFile(info.outputPath('microphone-view.json'), JSON.stringify({ view: view ?? null, source }, null, 2));
  return microphoneVerdict(source);
}

// Waits for the packaged sharer's microphone (`ready` is its line in the Voice
// panel). A failure says whether the virtual microphone was silent for another
// recording too, if that could be seen. That never changes what is asserted, and
// never hides or delays the real failure: it gets 15 s, and any error of its
// own is dropped.
export async function microphoneReady({ desktop, info, microphone, ready, message }: { desktop: Page; info: TestInfo; microphone: MicrophoneInput; ready: Locator; message: string }): Promise<void> {
  try {
    await expect(ready, message).toBeVisible({ timeout: 20_000 });
  } catch (error) {
    let bounded: ReturnType<typeof setTimeout> | undefined;
    const verdict = await Promise.race([
      saveMicrophoneEvidence(desktop, info, microphone).catch(() => undefined),
      new Promise<undefined>((resolve) => { bounded = setTimeout(() => { resolve(undefined); }, 15_000); }),
    ]);
    clearTimeout(bounded);
    if (verdict !== undefined) throw new Error(`${message}: it did not. ${verdict} The helper's tries at it are in desktop-output.log.`, { cause: error });
    throw error;
  }
}

interface PlaybackTone {
  readonly check: () => void;
  readonly stop: () => Promise<void>;
}

// Play a continuous tone through the real PipeWire sink, optionally as a named app.
function startPlaybackTone(hz: number, level: number, applicationName?: string): PlaybackTone {
  const properties = applicationName === undefined ? [] : [`--property=application.name=${applicationName}`];
  const player = spawn('pacat', ['--playback', '--raw', '--device=conch_output', '--format=s16le', '--rate=48000', '--channels=1', ...properties], { stdio: ['pipe', 'ignore', 'inherit'] });
  const what = applicationName === undefined ? 'the test tone' : `application ${applicationName}`;
  const second = Buffer.alloc(48_000 * 2);
  for (let i = 0; i < 48_000; i++) {
    second.writeInt16LE(Math.round(level * Math.sin(2 * Math.PI * hz * i / 48_000)), i * 2);
  }
  const pcm = new Readable({ read() { this.push(second); } });
  let error: Error | undefined;
  player.on('error', (cause) => { error = cause; });
  const closed = new Promise<void>((resolve) => { player.once('close', () => { resolve(); }); });
  const writing = pipeline(pcm, player.stdin).catch((cause: unknown) => {
    error ??= new Error('Could not write PCM to pacat', { cause });
  });
  return {
    check: () => {
      if (error !== undefined) throw new Error(`Could not play ${what} on conch_output`, { cause: error });
      if (player.exitCode !== null || player.signalCode !== null) throw new Error(`pacat stopped while playing ${what} (${String(player.exitCode ?? player.signalCode)})`);
    },
    stop: async () => {
      player.kill('SIGTERM');
      await Promise.all([closed, writing]);
    },
  };
}

// Start a stand-in app with its own PipeWire application.name (#3178).
export function startApplicationTone(applicationName: string, hz: number): PlaybackTone {
  return startPlaybackTone(hz, 8_000, applicationName);
}

// Feed the real PipeWire sink independently of Chromium's Web Audio startup.
export function startPatternTone(): PlaybackTone {
  return startPlaybackTone(patternHz, 13_000);
}

// The browser is both the sharer's listener and the remote participant that
// sends the received mic track back into the call. This makes its tone
// actually play on the sharer's PipeWire sink, where #1999 could leak it.
export async function returnTheMicrophone(page: Page): Promise<void> {
  await expect.poll(() => page.evaluate(async () => {
    const w = window as Window & { voiceTestConnections?: RTCPeerConnection[] };
    const pcs = (w.voiceTestConnections ?? []).filter((pc) => pc.connectionState === 'connected');
    const element = document.querySelector<HTMLAudioElement>('[aria-label="Shared screen"] audio');
    const share = element?.srcObject instanceof MediaStream ? element.srcObject.getAudioTracks()[0] : undefined;
    if (share === undefined) return 'no share audio track attached to the watcher';
    const audio = pcs.flatMap((pc) => pc.getReceivers()).filter((r) =>
      r.track.kind === 'audio' && !r.track.muted && r.track.id !== share.id);
    const sending = pcs.flatMap((pc) => pc.getSenders()).filter((s) => s.track?.kind === 'audio');
    const received = audio[0]?.track;
    const sender = sending[0];
    if (received === undefined || sender === undefined || audio.length !== 1 || sending.length !== 1) {
      return `found ${String(audio.length)} unmuted inbound microphone candidates and ${String(sending.length)} outbound audio senders`;
    }
    await sender.replaceTrack(received);
    return 'returned';
  }), { timeout: 15_000, message: 'the second participant returns the sharer’s microphone track' }).toBe('returned');
}

// Verify that the microphone tone really reached the sharer's playback sink.
// Keep only the latest window, aligned with the watcher samples below.
export function monitorSpeakers(): { readonly tones: () => ToneReading; readonly stop: () => void } {
  const child = spawn('parec', ['--raw', '--device=conch_output.monitor', '--format=s16le', '--rate=48000', '--channels=1', '--latency-msec=50'], { stdio: ['ignore', 'pipe', 'inherit'] });
  let recent = Buffer.alloc(0);
  let error: Error | undefined;
  child.on('error', (cause) => { error = cause; });
  child.stdout.on('data', (chunk: Buffer) => {
    recent = Buffer.concat([recent, chunk]).subarray(-windowSamples * 2);
  });
  return {
    tones: () => {
      if (error !== undefined) throw error;
      if (child.exitCode !== null) throw new Error(`Speaker monitor exited with status ${String(child.exitCode)}`);
      if (recent.length !== windowSamples * 2) return { ...noTones, levels: noTones };
      const pcm = new Float32Array(windowSamples);
      for (let i = 0; i < pcm.length; i++) pcm[i] = recent.readInt16LE(i * 2) / 32768;
      return toneAmplitudes(pcm);
    },
    stop: () => { child.kill('SIGTERM'); },
  };
}

export async function pairSpeakerSamples(page: Page, speakerTones: () => ToneReading): Promise<void> {
  await page.exposeFunction('voiceTestMeasureWindow', (encoded: string): ToneWindow => {
    const speakers = speakerTones();
    const bytes = Buffer.from(encoded, 'base64');
    const pcm = new Float32Array(bytes.buffer, bytes.byteOffset, windowSamples);
    return { speakers, share: toneAmplitudes(pcm) };
  });
}

// Take overlapping windows so a brief leak cannot hide in a long average.
// Pair each decoded share sample with the concurrent PipeWire sink sample;
// both use the same duration and phase-independent amplitude measurement.
export async function readShareTones(page: Page, duration: number): Promise<ToneWindow[]> {
  return page.evaluate(async ({ duration, sampleRate, windowSamples }) => {
    const { voiceTestMeasureWindow } = window as Window & { voiceTestMeasureWindow?: (encoded: string) => Promise<ToneWindow> };
    if (voiceTestMeasureWindow === undefined) throw new Error('The PipeWire sink monitor is not attached');
    const audio = document.querySelector<HTMLAudioElement>('[aria-label="Shared screen"] audio');
    const track = audio?.srcObject instanceof MediaStream ? audio.srcObject.getAudioTracks()[0] : undefined;
    if (track === undefined) throw new Error('The watcher has no decoded share audio track');
    const { voiceTestArrivals } = window as Window & { voiceTestArrivals?: WeakMap<MediaStreamTrack, number> };
    const arrival = voiceTestArrivals?.get(track);
    const context = new AudioContext({ sampleRate });
    try {
      await context.resume();
      const analyser = context.createAnalyser();
      analyser.fftSize = windowSamples;
      context.createMediaStreamSource(new MediaStream([track])).connect(analyser);
      const pcm = new Float32Array(analyser.fftSize);
      const bytes = new Uint8Array(pcm.buffer);
      const windows: ToneWindow[] = [];
      type Inbound = RTCInboundRtpStreamStats & { concealedSamples?: number; silentConcealedSamples?: number; totalSamplesReceived?: number };
      const inbound = async (): Promise<NonNullable<ToneWindow['inbound']>> => {
        const receivers = ((window as Window & { voiceTestConnections?: RTCPeerConnection[] }).voiceTestConnections ?? [])
          .filter((pc) => pc.connectionState === 'connected')
          .flatMap((pc) => pc.getReceivers())
          .filter((r) => r.track.kind === 'audio');
        const found: { share?: InboundAudio; mic?: InboundAudio } = {};
        for (const receiver of receivers) {
          const name = receiver.track.id === track.id ? 'share' : 'mic';
          if (found[name] !== undefined) continue;
          for (const r of (await receiver.getStats()).values() as Iterable<Inbound>) {
            if (r.type !== 'inbound-rtp') continue;
            found[name] = {
              packetsReceived: r.packetsReceived ?? 0,
              packetsLost: r.packetsLost ?? 0,
              concealedSamples: r.concealedSamples ?? 0,
              silentConcealedSamples: r.silentConcealedSamples ?? 0,
              totalSamplesReceived: r.totalSamplesReceived ?? 0,
            };
            break;
          }
        }
        return found;
      };
      // The counters are sampled on their own loop, so that a slow stats read
      // never delays a window's PCM read or its pairing with the speakers, nor
      // widens the gaps between windows. Each window is given the last sample
      // at or before it once the windows are done. A failed read is skipped.
      const samples: { readonly at: number; readonly inbound: NonNullable<ToneWindow['inbound']> }[] = [];
      const control = { sampling: true };
      const sampler = (async () => {
        while (control.sampling) {
          const at = Math.round(performance.now());
          const counters = await inbound().catch(() => undefined);
          if (counters !== undefined) samples.push({ at, inbound: counters });
          await new Promise((resolve) => setTimeout(resolve, 100));
        }
      })();
      // Let the analyser fill one window before comparing it to the speakers.
      await new Promise((resolve) => setTimeout(resolve, 400));
      const end = performance.now() + duration;
      try {
        for (;;) {
          analyser.getFloatTimeDomainData(pcm);
          const at = Math.round(performance.now());
          windows.push({ ...await voiceTestMeasureWindow(btoa(String.fromCharCode(...bytes))), at });
          // A lost track reads as silence, which a check that a tone is absent
          // would take for a pass.
          if (track.readyState === 'ended' || !(audio?.srcObject instanceof MediaStream && audio.srcObject.getAudioTracks().includes(track)) || voiceTestArrivals?.get(track) !== arrival) {
            throw new Error('The share audio track went away while the watcher was measuring it');
          }
          if (performance.now() >= end) break;
          await new Promise((resolve) => setTimeout(resolve, 150));
        }
      } finally {
        control.sampling = false;
        await sampler;
      }
      return windows.map((w) => {
        const sample = samples.findLast((s) => s.at <= (w.at ?? 0));
        return sample === undefined ? w : { ...w, inboundAt: sample.at, inbound: sample.inbound };
      });
    } finally {
      await context.close();
    }
  }, { duration, sampleRate, windowSamples });
}
