import { execFile, spawn } from 'node:child_process';
import { writeFile } from 'node:fs/promises';
import { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { promisify } from 'node:util';
import { expect, type Locator, type Page, type TestInfo } from '@playwright/test';

import { recordMicrophone } from './mic-recording.ts';
import type { MicrophoneInput } from './mic-input.ts';
import { microphoneHz, microphoneVerdict, type MicrophoneSource } from './mic-pacing.ts';

export { startMicrophoneInput, type FeedSample } from './mic-input.ts';
export { microphoneHz } from './mic-pacing.ts';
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

// The tones themselves are one projection over the whole window. `levels`
// averages the shorter blocks, and `quietestMic` shows if the call tone dropped
// out within the window.
export interface ToneReading extends Tones {
  readonly levels: Tones;
  readonly quietestMic: number;
  // For a check that a tone is absent: what to hold against `absentBound` for a
  // tone that should not be there (unwantedLevel).
  readonly unwanted: { readonly mic: number; readonly otherApplication: number };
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
  readonly callTone?: { readonly state: MediaStreamTrackState; readonly packetsSent?: number; readonly totalAudioEnergy?: number };
}

// Project the decoded audio on sine and cosine at each known frequency.
// A Hann window suppresses energy from the much louder 997 Hz tone at 440 Hz
// and separates the two application tones from the returned call tone.
export function toneAmplitudes(pcm: Float32Array): ToneReading {
  const whole = projectTones(pcm);
  const { broken, unwanted, ...levels } = toneLevels(pcm);
  // The unselected application was held to the projection over the whole
  // window, and still is in a window without a break.
  const otherApplication = broken ? unwanted.otherApplication : Math.max(unwanted.otherApplication, whole.otherApplication);
  return { ...whole, ...levels, unwanted: { mic: unwanted.mic, otherApplication } };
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
function toneLevels(pcm: Float32Array): Pick<ToneReading, 'levels' | 'quietestMic' | 'unwanted'> & { readonly broken: boolean } {
  const sum = { mic: 0, pattern: 0, application: 0, otherApplication: 0 };
  const mic: ToneBlock[] = [];
  const otherApplication: ToneBlock[] = [];
  let total = 0;
  let quietestMic = Infinity;
  for (let start = 0; start + levelBlock <= pcm.length; start += levelBlock / 2) {
    const weight = 0.5 - 0.5 * Math.cos(2 * Math.PI * (start + levelBlock / 2) / pcm.length);
    const block = projectTones(pcm.subarray(start, start + levelBlock));
    quietestMic = Math.min(quietestMic, block.mic);
    sum.mic += weight * block.mic;
    sum.pattern += weight * block.pattern;
    sum.application += weight * block.application;
    sum.otherApplication += weight * block.otherApplication;
    total += weight;
    mic.push({ weight, tone: block.mic, control: block.pattern });
    otherApplication.push({ weight, tone: block.otherApplication, control: block.pattern });
  }
  if (total === 0) return { levels: sum, quietestMic: 0, unwanted: { mic: 0, otherApplication: 0 }, broken: false };
  return {
    levels: { mic: sum.mic / total, pattern: sum.pattern / total, application: sum.application / total, otherApplication: sum.otherApplication / total },
    quietestMic,
    unwanted: { mic: unwantedLevel(mic), otherApplication: unwantedLevel(otherApplication) },
    broken: mic.some((block) => block.control > controlFloor),
  };
}

// A tone that should be absent reads below this.
export const absentBound = 0.01;
// A block whose control reads no more than this is whole. In the run of #3914
// the windows without a break read 0.0003 and less at the control.
const controlFloor = 0.001;

interface ToneBlock {
  readonly weight: number;
  readonly tone: number;
  readonly control: number;
}

// How loud a tone that should not be there was. A break in the sound, such as a
// lost quantum, puts some of the loud application tones on every frequency near
// them for a moment, and one window of a good share read 0.0103 where the call
// tone would be (#3914). The control is the pattern's 997 Hz, which nothing
// plays in the tests that use this: what a block reads there shows how broken it
// is. The result is the highest of three readings, so that a leak is not
// excused by the breaks around it:
// - the whole blocks alone, as they are;
// - all blocks, a broken one less what its own control reads above the floor;
// - all blocks as they are, less `absentBound`: no break excuses twice the bound.
// With no broken block this is the plain level of the tone.
export function unwantedLevel(blocks: readonly ToneBlock[]): number {
  const level = (of: readonly ToneBlock[], read: (block: ToneBlock) => number) => {
    const total = of.reduce((sum, block) => sum + block.weight, 0);
    return total === 0 ? 0 : of.reduce((sum, block) => sum + block.weight * read(block), 0) / total;
  };
  return Math.max(
    level(blocks.filter((block) => block.control <= controlFloor), (block) => block.tone),
    level(blocks, (block) => Math.max(0, block.tone - Math.max(0, block.control - controlFloor))),
    level(blocks, (block) => block.tone) - absentBound,
  );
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
const noReading: ToneReading = { ...noTones, levels: noTones, quietestMic: 0, unwanted: { mic: 0, otherApplication: 0 } };

// The 997 Hz tone is included in both signals. Use its gain through the
// share path to estimate the fraction of the 440 Hz speaker tone that leaked.
export function returnedToneFraction({ speakers, share }: ToneWindow): number {
  return (share.mic / share.pattern) / (speakers.mic / speakers.pattern);
}

export const maxReturnedToneFraction = 0.25;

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

interface CallToneWindow extends Window {
  voiceTestConnections?: RTCPeerConnection[];
  voiceTestCallTone?: { readonly sender: RTCRtpSender; readonly track: MediaStreamTrack; readonly stop: () => Promise<void> };
}

// Publish a steady remote voice tone without depending on the sharer's microphone.
export async function sendCallTone(page: Page): Promise<() => Promise<void>> {
  await expect.poll(() => page.evaluate(async (hz) => {
    const w = window as CallToneWindow;
    const senders = (w.voiceTestConnections ?? []).filter((pc) => pc.connectionState === 'connected')
      .flatMap((pc) => pc.getSenders()).filter((sender) => sender.track?.kind === 'audio');
    const [sender, ...others] = senders;
    if (sender === undefined || others.length > 0) return senders.length;

    const context = new AudioContext({ sampleRate: 48_000 });
    try {
      await context.resume();
      const tone = context.createOscillator();
      tone.frequency.value = hz;
      const gain = context.createGain();
      gain.gain.value = 0.6;
      const output = context.createMediaStreamDestination();
      const [track] = output.stream.getAudioTracks();
      if (track === undefined) throw new Error('The browser tone has no audio track');
      tone.connect(gain).connect(output);
      tone.start();
      await sender.replaceTrack(track);
      w.voiceTestCallTone = { sender, track, stop: async () => { tone.stop(); track.stop(); await context.close(); } };
      return 'sending';
    } catch (error) {
      await context.close();
      throw error;
    }
  }, microphoneHz), { timeout: 15_000, message: 'the browser publishes a steady call tone' }).toBe('sending');
  return () => page.evaluate(async () => {
    const w = window as CallToneWindow;
    await w.voiceTestCallTone?.stop();
    delete w.voiceTestCallTone;
  });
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
      if (recent.length !== windowSamples * 2) return noReading;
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
      const outgoing = async (): Promise<ToneWindow['callTone']> => {
        const callTone = (window as CallToneWindow).voiceTestCallTone;
        if (callTone === undefined) return undefined;
        const stats = [...(await callTone.sender.getStats()).values()] as RTCStats[];
        const sent = stats.find((report): report is RTCOutboundRtpStreamStats => report.type === 'outbound-rtp');
        const source = stats.find((report): report is RTCStats & { totalAudioEnergy?: number } => report.type === 'media-source');
        return { state: callTone.track.readyState, packetsSent: sent?.packetsSent, totalAudioEnergy: source?.totalAudioEnergy };
      };
      // The counters are sampled on their own loop, so that a slow stats read
      // never delays a window's PCM read or its pairing with the speakers, nor
      // widens the gaps between windows. Each window is given the last sample
      // at or before it once the windows are done. A failed read is skipped.
      const samples: { readonly at: number; readonly inbound?: ToneWindow['inbound']; readonly callTone?: ToneWindow['callTone'] }[] = [];
      const control = { sampling: true };
      const sampler = (async () => {
        while (control.sampling) {
          const at = Math.round(performance.now());
          const [counters, callTone] = await Promise.all([inbound().catch(() => undefined), outgoing().catch(() => undefined)]);
          if (counters !== undefined || callTone !== undefined) samples.push({ at, inbound: counters, callTone });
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
        return sample === undefined ? w : { ...w, inboundAt: sample.at, inbound: sample.inbound, callTone: sample.callTone };
      });
    } finally {
      await context.close();
    }
  }, { duration, sampleRate, windowSamples });
}
